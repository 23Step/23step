#!/usr/bin/env python3
"""Unit & integration tests for 23step release packaging scripts."""

from __future__ import annotations

import base64
import csv
import hashlib
import importlib.util
import io
import json
import os
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

PACKAGING_DIR = Path(__file__).resolve().parent
REPO_ROOT = PACKAGING_DIR.parent


def _load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


wheels_mod = _load_module("build_pypi_wheels", PACKAGING_DIR / "build-pypi-wheels.py")
brew_mod = _load_module("render_homebrew_formula", PACKAGING_DIR / "render-homebrew-formula.py")


class TestPyPIWheels(unittest.TestCase):
    def test_pep440_version_normalization(self) -> None:
        self.assertEqual(wheels_mod.normalize_pep440_version("v0.3.0"), "0.3.0")
        self.assertEqual(wheels_mod.normalize_pep440_version("0.3.0"), "0.3.0")
        self.assertEqual(wheels_mod.normalize_pep440_version("v0.3.0-rc.1"), "0.3.0rc1")
        self.assertEqual(wheels_mod.normalize_pep440_version("v0.3.0-alpha.2"), "0.3.0a2")
        self.assertEqual(wheels_mod.normalize_pep440_version("v0.3.0-beta.4"), "0.3.0b4")
        self.assertEqual(wheels_mod.normalize_pep440_version("v0.3.0+abc1234"), "0.3.0")
        with self.assertRaises(ValueError):
            wheels_mod.normalize_pep440_version("not-a-version")

    def test_build_all_six_platform_wheels_and_verify_records(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            bin_dir = tmp_path / "bins"
            out_dir = tmp_path / "wheels"
            bin_dir.mkdir()

            for target, (_, bin_name) in wheels_mod.TARGET_MAP.items():
                goos, goarch = target.split("_", 1)
                ext = ".exe" if goos == "windows" else ""
                p = bin_dir / f"23step-{goos}-{goarch}{ext}"
                p.write_bytes(b"#!/bin/sh\necho 23step 0.3.0\n" if ext == "" else b"MZfakepe")
                p.chmod(0o755)

            rc = wheels_mod.main([
                "--version", "v0.3.0",
                "--bin-dir", str(bin_dir),
                "--out-dir", str(out_dir),
                "--readme", str(REPO_ROOT / "README.md"),
                "--license", str(REPO_ROOT / "LICENSE"),
                "--require-all",
            ])
            self.assertEqual(rc, 0)

            whls = sorted(out_dir.glob("*.whl"))
            self.assertEqual(len(whls), 6)

            for whl in whls:
                with zipfile.ZipFile(whl, "r") as zf:
                    names = set(zf.namelist())
                    self.assertIn("23step-0.3.0.dist-info/METADATA", names)
                    self.assertIn("23step-0.3.0.dist-info/WHEEL", names)
                    self.assertIn("23step-0.3.0.dist-info/RECORD", names)
                    self.assertIn("23step-0.3.0.dist-info/LICENSE", names)
                    self.assertIn("step23/__init__.py", names)
                    self.assertIn("step23/__main__.py", names)

                    is_win = "win_" in whl.name
                    expected_script = "23step-0.3.0.data/scripts/" + ("23step.exe" if is_win else "23step")
                    self.assertIn(expected_script, names)
                    script_info = zf.getinfo(expected_script)
                    self.assertEqual((script_info.external_attr >> 16) & 0o777, 0o755)

                    # Verify METADATA includes the valid PyPI Trove license classifier (no "(AGPLv3)" suffix)
                    pkg_meta = zf.read("23step-0.3.0.dist-info/METADATA").decode("utf-8")
                    meta_lines = pkg_meta.split("\n\n", 1)[0].splitlines()
                    self.assertIn(
                        "Classifier: License :: OSI Approved :: GNU Affero General Public License v3",
                        meta_lines,
                    )
                    self.assertNotIn("(AGPLv3)", pkg_meta.split("\n\n", 1)[0])
                    try:
                        from trove_classifiers import classifiers as valid_trove  # type: ignore
                    except ImportError:
                        valid_trove = None
                    if valid_trove is not None:
                        for line in meta_lines:
                            if line.startswith("Classifier: "):
                                clf = line.split("Classifier: ", 1)[1]
                                self.assertIn(clf, valid_trove, f"invalid PyPI Trove classifier: {clf!r}")

                    # Verify every WHEEL Tag line matches the wheel filename platform tag set
                    wheel_meta = zf.read("23step-0.3.0.dist-info/WHEEL").decode("utf-8")
                    self.assertIn("Root-Is-Purelib: false", wheel_meta)
                    plat_part = whl.stem.split("-")[-1]
                    for single_plat in plat_part.split("."):
                        self.assertIn(f"Tag: py3-none-{single_plat}", wheel_meta)

                    # Verify RECORD digests & sizes match zip contents
                    record_raw = zf.read("23step-0.3.0.dist-info/RECORD").decode("utf-8")
                    rows = list(csv.reader(io.StringIO(record_raw)))
                    recorded_names = set()
                    for path_entry, hash_entry, size_entry in rows:
                        recorded_names.add(path_entry)
                        if path_entry == "23step-0.3.0.dist-info/RECORD":
                            self.assertEqual(hash_entry, "")
                            self.assertEqual(size_entry, "")
                            continue
                        payload = zf.read(path_entry)
                        expected_hash = "sha256=" + base64.urlsafe_b64encode(
                            hashlib.sha256(payload).digest()
                        ).rstrip(b"=").decode("ascii")
                        self.assertEqual(hash_entry, expected_hash)
                        self.assertEqual(size_entry, str(len(payload)))
                    self.assertEqual(recorded_names, names)

    def test_wheel_installs_into_real_venv_and_executes(self) -> None:
        if os.name == "nt":
            self.skipTest("Unix shell stub execution test")
        # Determine matching local target
        machine = os.uname().machine.lower()
        goarch = "arm64" if machine in ("arm64", "aarch64") else "amd64"
        goos = "darwin" if sys.platform == "darwin" else "linux"
        target = f"{goos}_{goarch}"

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            stub_bin = tmp_path / f"23step-{goos}-{goarch}"
            stub_bin.write_text("#!/bin/sh\necho '23step 0.3.0-test'\n", encoding="utf-8")
            stub_bin.chmod(0o755)

            out_dir = tmp_path / "wheels"
            whl = wheels_mod.build_wheel(
                version="v0.3.0",
                target=target,
                binary_path=stub_bin,
                out_dir=out_dir,
                readme_text="# 23step\n",
                license_bytes=b"AGPL-3.0-only\n",
            )

            venv_dir = tmp_path / "venv"
            subprocess.run([sys.executable, "-m", "venv", str(venv_dir)], check=True)
            venv_python = venv_dir / "bin" / "python"
            venv_pip = venv_dir / "bin" / "pip"
            if not venv_pip.exists():
                self.skipTest("pip not present in venv")

            subprocess.run(
                [str(venv_pip), "install", "--no-deps", "--no-index", str(whl)],
                check=True,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
            )

            installed_bin = venv_dir / "bin" / "23step"
            self.assertTrue(installed_bin.is_file())
            self.assertTrue(bool(installed_bin.stat().st_mode & stat.S_IXUSR))

            direct = subprocess.run([str(installed_bin), "--version"], check=True, capture_output=True, text=True)
            self.assertEqual(direct.stdout.strip(), "23step 0.3.0-test")

            via_mod = subprocess.run([str(venv_python), "-m", "step23", "--version"], check=True, capture_output=True, text=True)
            self.assertEqual(via_mod.stdout.strip(), "23step 0.3.0-test")


class TestHomebrewFormula(unittest.TestCase):
    def test_render_formula_and_alias(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            sums = tmp_path / "SHA256SUMS"
            sums.write_text(
                "\n".join([
                    f"{'a' * 64}  23step_0.3.0_darwin_arm64.tar.gz",
                    f"{'b' * 64}  23step_0.3.0_darwin_amd64.tar.gz",
                    f"{'c' * 64}  23step_0.3.0_linux_arm64.tar.gz",
                    f"{'d' * 64}  23step_0.3.0_linux_amd64.tar.gz",
                ]) + "\n",
                encoding="utf-8",
            )
            out_dir = tmp_path / "tap"
            rc = brew_mod.main([
                "--version", "0.3.0",
                "--checksums", str(sums),
                "--out-dir", str(out_dir),
            ])
            self.assertEqual(rc, 0)

            formula = (out_dir / "Formula" / "step23.rb").read_text(encoding="utf-8")
            self.assertIn("class Step23 < Formula", formula)
            self.assertIn('license "AGPL-3.0-only"', formula)
            self.assertIn("https://github.com/23Step/23step/releases/download/v0.3.0/23step_0.3.0_darwin_arm64.tar.gz", formula)
            self.assertIn("https://github.com/23Step/23step/releases/download/v0.3.0/23step_0.3.0_linux_amd64.tar.gz", formula)
            self.assertIn(f'sha256 "{"a" * 64}"', formula)
            self.assertIn(f'sha256 "{"d" * 64}"', formula)
            self.assertNotIn("  version ", formula)

            alias_path = out_dir / "Aliases" / "23step"
            self.assertTrue(alias_path.is_symlink())
            self.assertEqual(os.readlink(alias_path), "../Formula/step23.rb")
            self.assertFalse((out_dir / "Casks" / "23step-overlay.rb").exists())

            if shutil.which("ruby"):
                subprocess.run(["ruby", "-c", str(out_dir / "Formula" / "step23.rb")], check=True, stdout=subprocess.PIPE)

    def test_render_cask_with_overlay_checksums(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            sums = tmp_path / "SHA256SUMS"
            sums.write_text(
                "\n".join([
                    f"{'a' * 64}  23step_0.3.2_darwin_arm64.tar.gz",
                    f"{'b' * 64}  23step_0.3.2_darwin_amd64.tar.gz",
                    f"{'c' * 64}  23step_0.3.2_linux_arm64.tar.gz",
                    f"{'d' * 64}  23step_0.3.2_linux_amd64.tar.gz",
                    f"{'e' * 64}  23step-overlay_0.3.2_darwin_arm64.zip",
                    f"{'f' * 64}  23step-overlay_0.3.2_darwin_amd64.zip",
                ]) + "\n",
                encoding="utf-8",
            )
            out_dir = tmp_path / "tap"
            rc = brew_mod.main([
                "--version", "0.3.2",
                "--checksums", str(sums),
                "--out-dir", str(out_dir),
                "--require-cask",
            ])
            self.assertEqual(rc, 0)

            cask_path = out_dir / "Casks" / "23step-overlay.rb"
            self.assertTrue(cask_path.is_file())
            cask = cask_path.read_text(encoding="utf-8")
            self.assertIn('cask "23step-overlay" do', cask)
            self.assertIn('version "0.3.2"', cask)
            self.assertIn(f'sha256 arm:   "{"e" * 64}",', cask)
            self.assertIn(f'       intel: "{"f" * 64}"', cask)
            self.assertIn(
                'url "https://github.com/23Step/23step/releases/download/v#{version}/23step-overlay_#{version}_darwin_#{arch}.zip",',
                cask,
            )
            self.assertIn('verified: "github.com/23Step/23step/"', cask)
            self.assertIn('homepage "https://open.23step.com/"', cask)
            self.assertIn("strategy :github_latest", cask)
            self.assertIn("auto_updates true", cask)
            self.assertIn("depends_on macos: :ventura", cask)
            self.assertIn('app "23step Overlay.app"', cask)

            if shutil.which("ruby"):
                subprocess.run(["ruby", "-c", str(cask_path)], check=True, stdout=subprocess.PIPE)

    def test_require_cask_fails_when_overlay_checksums_missing(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            sums = tmp_path / "SHA256SUMS"
            sums.write_text(
                "\n".join([
                    f"{'a' * 64}  23step_0.3.2_darwin_arm64.tar.gz",
                    f"{'b' * 64}  23step_0.3.2_darwin_amd64.tar.gz",
                    f"{'c' * 64}  23step_0.3.2_linux_arm64.tar.gz",
                    f"{'d' * 64}  23step_0.3.2_linux_amd64.tar.gz",
                ]) + "\n",
                encoding="utf-8",
            )
            out_dir = tmp_path / "tap"
            with self.assertRaises(ValueError):
                brew_mod.main([
                    "--version", "0.3.2",
                    "--checksums", str(sums),
                    "--out-dir", str(out_dir),
                    "--require-cask",
                ])


class TestReleaseManifest(unittest.TestCase):
    def test_build_and_ed25519_sign_release_manifest(self) -> None:
        if not shutil.which("node"):
            self.skipTest("node not installed")

        # Generate an Ed25519 seed + public key pair via Node crypto.
        key_proc = subprocess.run(
            [
                "node",
                "-e",
                (
                    "const crypto = require('crypto');"
                    "const { publicKey, privateKey } = crypto.generateKeyPairSync('ed25519');"
                    "const seed = privateKey.export({ format: 'der', type: 'pkcs8' }).subarray(-32).toString('hex');"
                    "const pub = publicKey.export({ format: 'der', type: 'spki' }).subarray(-32).toString('hex');"
                    "console.log(JSON.stringify({ seed, pub }));"
                ),
            ],
            check=True,
            stdout=subprocess.PIPE,
            text=True,
        )
        keys = json.loads(key_proc.stdout)

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            assets_dir = tmp_path / "assets"
            bins_dir = tmp_path / "bins"
            out_dir = tmp_path / "out"
            assets_dir.mkdir()
            bins_dir.mkdir()

            # Build fake macOS arm64 CLI binary & tarball
            cli_bytes = b"\xcf\xfa\xed\xfe" + b"fake-darwin-arm64-cli" * 16
            (bins_dir / "23step-darwin-arm64").write_bytes(cli_bytes)
            (bins_dir / ".macos-signed").write_text("true\n", encoding="utf-8")
            cli_tar = assets_dir / "23step_0.3.3_darwin_arm64.tar.gz"
            with tarfile.open(cli_tar, "w:gz") as tf:
                ti = tarfile.TarInfo("23step")
                ti.size = len(cli_bytes)
                ti.mode = 0o755
                tf.addfile(ti, io.BytesIO(cli_bytes))

            # Build fake overlay delta & macOS/Linux bundles
            app_delta = assets_dir / "23step-overlay_0.3.3_app.tar.gz"
            app_delta.write_bytes(b"fake-overlay-app-delta")
            mac_zip = assets_dir / "23step-overlay_0.3.3_darwin_arm64.zip"
            mac_zip.write_bytes(b"PK\x03\x04fake-mac-overlay-zip")
            linux_tar = assets_dir / "23step-overlay_0.3.3_linux_amd64.tar.gz"
            linux_tar.write_bytes(b"fake-linux-overlay-tar")

            env = os.environ.copy()
            env["STEP23_MANIFEST_SIGNING_KEY"] = keys["seed"]
            env["STEP23_MANIFEST_PUBKEY"] = keys["pub"]

            subprocess.run(
                [
                    "node",
                    str(PACKAGING_DIR / "build-release-manifest.js"),
                    "--assets-dir", str(assets_dir),
                    "--bins-dir", str(bins_dir),
                    "--out-dir", str(out_dir),
                    "--version", "0.3.3",
                    "--tag", "v0.3.3",
                    "--commit", "1234567",
                    "--published-at", "2026-12-03T01:00:00Z",
                    "--electron-version", "45.5.0",
                    "--macos-overlay-signed", "true",
                    "--require-signature",
                ],
                check=True,
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
            )

            man_bytes = (out_dir / "manifest.json").read_bytes()
            sig_text = (out_dir / "manifest.json.sig").read_text(encoding="utf-8")
            man = json.loads(man_bytes.decode("utf-8"))

            self.assertEqual(man["version"], "0.3.3")
            self.assertEqual(man["commit"], "1234567")
            self.assertEqual(man["electron_version"], "45.5.0")

            cli_meta = man["assets"]["23step-darwin-arm64"]
            self.assertEqual(cli_meta["sha256"], hashlib.sha256(cli_bytes).hexdigest())
            self.assertEqual(cli_meta["archive_sha256"], hashlib.sha256(cli_tar.read_bytes()).hexdigest())
            self.assertEqual(
                cli_meta["url"],
                "https://github.com/23Step/23step/releases/download/v0.3.3/23step_0.3.3_darwin_arm64.tar.gz",
            )
            self.assertTrue(cli_meta["signed"])
            self.assertTrue(cli_meta["notarized"])

            ov_app = man["assets"]["23step-overlay-app.tar.gz"]
            self.assertEqual(ov_app["sha256"], hashlib.sha256(app_delta.read_bytes()).hexdigest())
            self.assertEqual(
                ov_app["url"],
                "https://github.com/23Step/23step/releases/download/v0.3.3/23step-overlay_0.3.3_app.tar.gz",
            )

            ov_mac = man["assets"]["23step-overlay-darwin-arm64.zip"]
            self.assertTrue(ov_mac["signed"])
            self.assertTrue(ov_mac["notarized"])
            self.assertEqual(
                ov_mac["url"],
                "https://github.com/23Step/23step/releases/download/v0.3.3/23step-overlay_0.3.3_darwin_arm64.zip",
            )

            # Cross-verify signature with pure-Python hook verifier.
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
            try:
                from step23.core.crypto import verify_manifest_signature

                self.assertTrue(verify_manifest_signature(man_bytes, sig_text, keys["pub"]))
                self.assertFalse(verify_manifest_signature(man_bytes + b" ", sig_text, keys["pub"]))
            finally:
                sys.path.pop(0)

            # Fail closed when --require-signature is set without a signing key.
            env_unsigned = os.environ.copy()
            env_unsigned.pop("STEP23_MANIFEST_SIGNING_KEY", None)
            env_unsigned.pop("STEP23_MANIFEST_SIGNING_KEY_FILE", None)
            bad = subprocess.run(
                [
                    "node",
                    str(PACKAGING_DIR / "build-release-manifest.js"),
                    "--assets-dir", str(assets_dir),
                    "--out-dir", str(tmp_path / "out-unsigned"),
                    "--version", "0.3.3",
                    "--commit", "1234567",
                    "--require-signature",
                ],
                env=env_unsigned,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
            )
            self.assertNotEqual(bad.returncode, 0)


if __name__ == "__main__":
    unittest.main()
