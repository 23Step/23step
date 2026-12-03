"""Unit tests for the modular .agents/hooks/step23 package, entry shims, and sync/bundle tooling."""
import base64
from http.server import BaseHTTPRequestHandler, HTTPServer
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import threading
import unittest

sys.dont_write_bytecode = True

REPO_ROOT = Path(__file__).resolve().parent.parent.parent
AGENTS_SHIM = REPO_ROOT / ".agents" / "hooks" / "step23_otel.py"
STEP23_PKG = REPO_ROOT / ".agents" / "hooks" / "step23"
CURSOR_SHIM = REPO_ROOT / ".cursor" / "hooks" / "step23_otel.py"
SYNC_SCRIPT = REPO_ROOT / "scripts" / "sync-hooks.py"


def _load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, str(path))
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class ModularLayoutTests(unittest.TestCase):
    def test_expected_package_directories_and_readable_file_sizes(self):
        required_dirs = [
            STEP23_PKG / "core",
            STEP23_PKG / "cli",
            STEP23_PKG / "harnesses" / "gemini",
            STEP23_PKG / "harnesses" / "claude",
            STEP23_PKG / "harnesses" / "codex",
            STEP23_PKG / "harnesses" / "cursor",
            STEP23_PKG / "harnesses" / "cline",
        ]
        for d in required_dirs:
            self.assertTrue(d.is_dir(), f"missing directory: {d}")
            self.assertTrue((d / "__init__.py").is_file(), f"missing __init__.py in {d}")

        py_files = sorted(STEP23_PKG.rglob("*.py"))
        self.assertGreaterEqual(len(py_files), 40)
        for p in py_files:
            line_count = len(p.read_text(encoding="utf-8").splitlines())
            self.assertLessEqual(
                line_count,
                900,
                f"{p.relative_to(REPO_ROOT)} has {line_count} lines (should stay modular and readable)",
            )

    def test_shims_import_cleanly_without_pycache(self):
        agents_mod = _load_module("test_agents_shim", AGENTS_SHIM)
        cursor_mod = _load_module("test_cursor_shim", CURSOR_SHIM)

        self.assertTrue(callable(agents_mod.main))
        self.assertTrue(callable(agents_mod.build_spans))
        self.assertTrue(callable(agents_mod.export_spans))
        self.assertTrue(callable(cursor_mod.main))
        self.assertTrue(callable(cursor_mod.process_hook_event))
        self.assertTrue(callable(cursor_mod.drain_cursor_queue))

        pycaches = list((REPO_ROOT / ".agents" / "hooks").rglob("__pycache__")) + list(
            (REPO_ROOT / ".cursor" / "hooks").rglob("__pycache__")
        )
        self.assertEqual(pycaches, [], f"unexpected __pycache__ directories: {pycaches}")


class HarnessAdapterTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = _load_module("test_harness_mod", AGENTS_SHIM)

    def test_detect_harness_for_all_supported_agents(self):
        self.assertEqual(self.mod.detect_harness({"hook_event_name": "PreToolUse"}, ["--claude"]), "claude")
        self.assertEqual(self.mod.detect_harness({"hook_event_name": "PreToolUse"}, ["--codex"]), "codex")
        self.assertEqual(self.mod.detect_harness({"hookEventName": "TaskStart"}, ["--cline"]), "openrouter")
        self.assertEqual(self.mod.detect_harness({"hook_event_name": "BeforeAgent"}, []), "gemini")
        self.assertEqual(self.mod.detect_harness({"hookEventName": "PreInvocation"}, []), "gemini")
        self.assertEqual(self.mod.get_harness("cursor").name, "cursor")

    def test_stdout_for_event_formats_harness_specific_json(self):
        # Claude returns {} by default and wraps PreToolUse injections inside hookSpecificOutput.
        self.assertEqual(json.loads(self.mod.stdout_for_event("PreToolUse", {}, ["--claude"])), {})
        claude_inj = json.loads(
            self.mod.stdout_for_event("PreToolUse", {}, ["--claude"], "Live reviewer note")
        )
        self.assertEqual(claude_inj["hookSpecificOutput"]["hookEventName"], "PreToolUse")
        self.assertIn("Live reviewer note", claude_inj["hookSpecificOutput"]["additionalContext"])

        # Antigravity returns {"decision": "allow"} on PreToolUse/Stop, {} on PreInvocation,
        # and injectSteps on PreInvocation when feedback/step-link text is injected.
        agy_tool = json.loads(self.mod.stdout_for_event("PreToolUse", {"hookEventName": "PreToolUse"}, []))
        self.assertEqual(agy_tool, {"decision": "allow"})
        agy_inv = json.loads(self.mod.stdout_for_event("PreInvocation", {"hookEventName": "PreInvocation"}, []))
        self.assertEqual(agy_inv, {})
        agy_inj = json.loads(
            self.mod.stdout_for_event("PreInvocation", {"hookEventName": "PreInvocation"}, [], "Step link")
        )
        self.assertIn("Step link", agy_inj["injectSteps"][0]["systemMessage"]["systemMessage"])

        # Gemini CLI wraps BeforeAgent injections inside hookSpecificOutput.
        gem_inj = json.loads(
            self.mod.stdout_for_event("BeforeAgent", {"hook_event_name": "BeforeAgent"}, [], "Live note")
        )
        self.assertEqual(gem_inj["hookSpecificOutput"]["hookEventName"], "BeforeAgent")
        self.assertIn("Live note", gem_inj["hookSpecificOutput"]["additionalContext"])

        # Cline returns {"cancel": false} and adds contextModification when injecting.
        cline_plain = json.loads(self.mod.stdout_for_event("PreToolUse", {}, ["--cline"]))
        self.assertEqual(cline_plain, {"cancel": False})
        cline_inj = json.loads(self.mod.stdout_for_event("PreToolUse", {}, ["--cline"], "Note"))
        self.assertEqual(cline_inj, {"cancel": False, "contextModification": "Note"})


class AuthAndEndpointIsolationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = _load_module("test_auth_mod", AGENTS_SHIM)

    def tearDown(self):
        self.mod.set_active_api_base("")

    def test_loopback_and_auth_headers_with_local_noauth_key(self):
        self.assertTrue(self.mod.is_loopback_url("http://127.0.0.1:8787"))
        self.assertTrue(self.mod.is_loopback_url("http://localhost:8787/v1/traces"))
        self.assertTrue(self.mod.is_loopback_url("http://[::1]:8787"))
        self.assertFalse(self.mod.is_loopback_url("https://api.23step.com"))

        local_headers = self.mod._auth_headers(self.mod.LOCAL_NOAUTH_KEY, {"User-Agent": "23step-test"})
        self.assertNotIn("Authorization", local_headers)
        self.assertEqual(local_headers["User-Agent"], "23step-test")

        cloud_headers = self.mod._auth_headers("st_secret_token", {"User-Agent": "23step-test"})
        self.assertEqual(cloud_headers["Authorization"], "Bearer st_secret_token")

    def test_resolve_otel_key_probes_local_server_without_credentials(self):
        class _HealthHandler(BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path == "/health":
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.end_headers()
                    self.wfile.write(b'{"ok":true,"mode":"local"}')
                else:
                    self.send_response(404)
                    self.end_headers()

            def log_message(self, format, *args):
                pass

        srv = HTTPServer(("127.0.0.1", 0), _HealthHandler)
        port = srv.server_address[1]
        thread = threading.Thread(target=srv.serve_forever, daemon=True)
        thread.start()
        try:
            import step23.core.auth as auth_mod

            with tempfile.TemporaryDirectory() as tmp:
                saved_env = {
                    k: os.environ.get(k)
                    for k in ("STEP23_OTEL_KEY", "STEP23_OTEL_KEY_FILE", "STEP23_TOKEN", "HOME")
                }
                saved_key_file = auth_mod.DEFAULT_KEY_FILE
                saved_creds_file = auth_mod.DEFAULT_CREDENTIALS_FILE
                try:
                    os.environ["HOME"] = tmp
                    os.environ.pop("STEP23_OTEL_KEY", None)
                    os.environ.pop("STEP23_TOKEN", None)
                    os.environ["STEP23_OTEL_KEY_FILE"] = os.path.join(tmp, "missing-key")
                    auth_mod.DEFAULT_KEY_FILE = os.path.join(tmp, "missing-key")
                    auth_mod.DEFAULT_CREDENTIALS_FILE = os.path.join(tmp, "missing-creds.json")
                    got = self.mod.resolve_otel_key(["--api", f"http://127.0.0.1:{port}"])
                    self.assertEqual(got, self.mod.LOCAL_NOAUTH_KEY)
                finally:
                    auth_mod.DEFAULT_KEY_FILE = saved_key_file
                    auth_mod.DEFAULT_CREDENTIALS_FILE = saved_creds_file
                    for k, v in saved_env.items():
                        if v is None:
                            os.environ.pop(k, None)
                        else:
                            os.environ[k] = v
        finally:
            srv.shutdown()
            srv.server_close()

    def test_dynamic_active_api_base_and_dual_endpoint_marker_isolation(self):
        prod_api = "https://api.23step.com"
        dev_api = "https://dev.23step.com"

        self.mod.set_active_api_base(prod_api)
        self.assertEqual(self.mod._ACTIVE_API_BASE, prod_api)
        self.assertEqual(self.mod.get_active_api_base(), prod_api)

        self.mod.set_active_api_base(dev_api)
        self.assertEqual(self.mod._ACTIVE_API_BASE, dev_api)

        with tempfile.TemporaryDirectory() as state_dir:
            self.mod.save_active_run_id(state_dir, "run_prod_1", api_base=prod_api)
            self.mod.save_last_run_id(state_dir, "run_prod_1", api_base=prod_api)
            self.mod.save_last_step_url(state_dir, "https://23step.com/s/prod1", run_id="run_prod_1", api_base=prod_api)

            self.mod.save_active_run_id(state_dir, "run_dev_2", api_base=dev_api)
            self.mod.save_last_run_id(state_dir, "run_dev_2", api_base=dev_api)
            self.mod.save_last_step_url(state_dir, "https://dev.23step.com/s/dev2", run_id="run_dev_2", api_base=dev_api)

            self.assertEqual(self.mod.read_active_run_id(state_dir, api_base=prod_api), "run_prod_1")
            self.assertEqual(self.mod.read_active_run_id(state_dir, api_base=dev_api), "run_dev_2")
            self.assertEqual(
                self.mod.read_last_step_url(state_dir, run_id="run_prod_1", api_base=prod_api),
                "https://23step.com/s/prod1",
            )
            self.assertEqual(
                self.mod.read_last_step_url(state_dir, run_id="run_dev_2", api_base=dev_api),
                "https://dev.23step.com/s/dev2",
            )

            # Clearing one endpoint leaves the other untouched.
            self.mod.clear_active_run_id(state_dir, api_base=prod_api)
            self.assertEqual(self.mod.read_active_run_id(state_dir, api_base=prod_api), "")
            self.assertEqual(self.mod.read_active_run_id(state_dir, api_base=dev_api), "run_dev_2")


class CryptoVerificationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = _load_module("test_crypto_mod", AGENTS_SHIM)

    def test_ed25519_rfc8032_test_vector_1(self):
        # RFC 8032 Section 7.1 TEST 1 (empty message).
        pub = bytes.fromhex("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a")
        sig = bytes.fromhex(
            "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e06522490155"
            "5fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b"
        )
        self.assertTrue(self.mod._ed25519_verify(pub, b"", sig))
        self.assertFalse(self.mod._ed25519_verify(pub, b"tampered", sig))
        bad_sig = bytes([sig[0] ^ 1]) + sig[1:]
        self.assertFalse(self.mod._ed25519_verify(pub, b"", bad_sig))

    def test_verify_manifest_signature_valid_and_tampered(self):
        # RFC 8032 Section 7.1 TEST 2 (message = b"\x72").
        pub_b64 = base64.b64encode(
            bytes.fromhex("3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c")
        ).decode("ascii")
        sig_b64 = base64.b64encode(
            bytes.fromhex(
                "92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da"
                "085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00"
            )
        ).decode("ascii")
        self.assertTrue(self.mod.verify_manifest_signature(b"\x72", sig_b64, pubkey_raw=pub_b64))
        self.assertFalse(self.mod.verify_manifest_signature(b"\x73", sig_b64, pubkey_raw=pub_b64))
        self.assertFalse(self.mod.verify_manifest_signature(b"\x72", "", pubkey_raw=pub_b64))

    def test_hook_binary_updater_defaults_to_github_releases_and_extracts_targz(self):
        from step23.core import binary as bin_mod

        self.assertEqual(
            bin_mod.DEFAULT_UPDATE_URL,
            "https://github.com/23Step/23step/releases/latest/download",
        )
        feed_base, man_url, sig_url, is_legacy = bin_mod.resolve_update_feed(bin_mod.DEFAULT_UPDATE_URL)
        self.assertFalse(is_legacy)
        self.assertEqual(feed_base, bin_mod.DEFAULT_UPDATE_URL)
        self.assertEqual(man_url, f"{bin_mod.DEFAULT_UPDATE_URL}/manifest.json")
        self.assertEqual(sig_url, f"{bin_mod.DEFAULT_UPDATE_URL}/manifest.json.sig")

        legacy_base, legacy_man, _, legacy_flag = bin_mod.resolve_update_feed("https://dev.23step.com/")
        self.assertTrue(legacy_flag)
        self.assertEqual(legacy_base, "https://dev.23step.com/dist")
        self.assertEqual(legacy_man, "https://dev.23step.com/dist/manifest.json")

        # Verify tar.gz archive download + extraction with redirect chain.
        if not shutil.which("node"):
            self.skipTest("node required for Ed25519 signing fixture")

        import hashlib
        import http.server
        import io
        import threading

        key_proc = subprocess.run(
            [
                "node",
                "-e",
                (
                    "const crypto = require('crypto');"
                    "const { publicKey, privateKey } = crypto.generateKeyPairSync('ed25519');"
                    "console.log(JSON.stringify({"
                    "seed: privateKey.export({ format: 'der', type: 'pkcs8' }).subarray(-32).toString('hex'),"
                    "pub: publicKey.export({ format: 'der', type: 'spki' }).subarray(-32).toString('hex')"
                    "}));"
                ),
            ],
            check=True,
            stdout=subprocess.PIPE,
            text=True,
        )
        keys = json.loads(key_proc.stdout)

        fake_bin = b"#!/bin/sh\necho 'usage: 23step start --headless'\n"
        tar_buf = io.BytesIO()
        with tarfile.open(fileobj=tar_buf, mode="w:gz") as tf:
            ti = tarfile.TarInfo("23step")
            ti.size = len(fake_bin)
            ti.mode = 0o755
            tf.addfile(ti, io.BytesIO(fake_bin))
        tar_bytes = tar_buf.getvalue()
        bin_sha = hashlib.sha256(fake_bin).hexdigest()
        tar_sha = hashlib.sha256(tar_bytes).hexdigest()
        asset_name = bin_mod.dist_binary_name() or "23step-linux-amd64"

        requested = []

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, format, *args):
                return

            def do_GET(self):
                requested.append(self.path)
                origin = f"http://127.0.0.1:{self.server.server_port}"
                manifest_doc = {
                    "version": "0.3.3",
                    "commit": "abcdef1",
                    "assets": {
                        asset_name: {
                            "sha256": bin_sha,
                            "archive_sha256": tar_sha,
                            "size": len(tar_bytes),
                            "url": f"{origin}/23Step/23step/releases/download/v0.3.3/23step_0.3.3.tar.gz",
                        }
                    },
                }
                man_bytes = json.dumps(manifest_doc).encode("utf-8")
                sig_proc = subprocess.run(
                    [
                        "node",
                        "-e",
                        (
                            "const crypto = require('crypto');"
                            "const seed = Buffer.from(process.argv[1], 'hex');"
                            "const key = crypto.createPrivateKey({key: Buffer.concat([Buffer.from('302e020100300506032b657004220420','hex'), seed]), format:'der', type:'pkcs8'});"
                            "const data = Buffer.from(process.argv[2], 'base64');"
                            "process.stdout.write(crypto.sign(null, data, key).toString('hex'));"
                        ),
                        keys["seed"],
                        base64.b64encode(man_bytes).decode("ascii"),
                    ],
                    check=True,
                    stdout=subprocess.PIPE,
                    text=True,
                )
                sig_bytes = (sig_proc.stdout.strip() + "\n").encode("utf-8")

                if self.path == "/23Step/23step/releases/latest/download/manifest.json":
                    self.send_response(302)
                    self.send_header("Location", "/23Step/23step/releases/download/v0.3.3/manifest.json")
                    self.end_headers()
                    return
                if self.path == "/23Step/23step/releases/download/v0.3.3/manifest.json":
                    self.send_response(302)
                    self.send_header("Location", "/cdn/manifest")
                    self.end_headers()
                    return
                if self.path == "/cdn/manifest":
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(man_bytes)
                    return
                if self.path == "/23Step/23step/releases/download/v0.3.3/manifest.json.sig":
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(sig_bytes)
                    return
                if self.path == "/23Step/23step/releases/download/v0.3.3/23step_0.3.3.tar.gz":
                    self.send_response(302)
                    self.send_header("Location", "/cdn/archive")
                    self.end_headers()
                    return
                if self.path == "/cdn/archive":
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(tar_bytes)
                    return
                self.send_response(404)
                self.end_headers()

        srv = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        th = threading.Thread(target=srv.serve_forever, daemon=True)
        th.start()
        try:
            with tempfile.TemporaryDirectory() as tmp:
                dest = os.path.join(tmp, "23step")
                orig_verify = bin_mod.verify_macos_binary_codesign
                orig_pub = os.environ.get("STEP23_MANIFEST_PUBKEY")
                os.environ["STEP23_MANIFEST_PUBKEY"] = keys["pub"]
                bin_mod.verify_macos_binary_codesign = lambda _p: True
                try:
                    got = bin_mod.download_step23_bin(
                        f"http://127.0.0.1:{srv.server_port}/23Step/23step/releases/latest/download",
                        asset_name,
                        dest,
                        5.0,
                    )
                finally:
                    bin_mod.verify_macos_binary_codesign = orig_verify
                    if orig_pub is None:
                        os.environ.pop("STEP23_MANIFEST_PUBKEY", None)
                    else:
                        os.environ["STEP23_MANIFEST_PUBKEY"] = orig_pub

                self.assertEqual(got, dest)
                self.assertEqual(Path(dest).read_bytes(), fake_bin)
                self.assertIn("/23Step/23step/releases/download/v0.3.3/manifest.json.sig", requested)
                self.assertFalse(any(p.endswith(".sha256") for p in requested))
        finally:
            srv.shutdown()
            srv.server_close()


class SyncAndBundleToolTests(unittest.TestCase):
    def test_tar_and_standalone_bundle_are_deterministic_and_executable(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            tar1 = tmp_path / "hooks1.tar.gz"
            tar2 = tmp_path / "hooks2.tar.gz"
            bundle1 = tmp_path / "bundle1_step23_otel.py"
            bundle2 = tmp_path / "bundle2_step23_otel.py"

            for tar_p, bun_p in ((tar1, bundle1), (tar2, bundle2)):
                res = subprocess.run(
                    [
                        sys.executable,
                        "-B",
                        str(SYNC_SCRIPT),
                        "--tar-out",
                        str(tar_p),
                        "--bundle-out",
                        str(bun_p),
                    ],
                    capture_output=True,
                    text=True,
                    check=True,
                )
                self.assertEqual(res.returncode, 0, res.stderr)

            # Byte-for-byte reproducibility.
            self.assertEqual(tar1.read_bytes(), tar2.read_bytes())
            self.assertEqual(bundle1.read_bytes(), bundle2.read_bytes())

            # Inspect tarball structure.
            with tarfile.open(tar1, "r:gz") as tf:
                names = set(tf.getnames())
            self.assertIn("step23_otel.py", names)
            self.assertIn("step23/__init__.py", names)
            for harness in ("gemini", "claude", "codex", "cursor", "cline"):
                self.assertIn(f"step23/harnesses/{harness}/__init__.py", names)

            # Execute standalone bundle in an isolated repo containing ONLY the single file (no step23/ dir),
            # plus a copied .cursor/hooks/step23_otel.py shim to verify fallback bundle loading!
            iso_repo = tmp_path / "iso_repo"
            iso_agents = iso_repo / ".agents" / "hooks"
            iso_cursor = iso_repo / ".cursor" / "hooks"
            iso_agents.mkdir(parents=True)
            iso_cursor.mkdir(parents=True)
            iso_bundle = iso_agents / "step23_otel.py"
            shutil.copy2(bundle1, iso_bundle)
            iso_cursor_shim = iso_cursor / "step23_otel.py"
            shutil.copy2(CURSOR_SHIM, iso_cursor_shim)

            env = {
                "HOME": str(tmp_path / "empty_home"),
                "PATH": os.environ.get("PATH", ""),
                "PYTHONDONTWRITEBYTECODE": "1",
            }
            Path(env["HOME"]).mkdir()

            claude_run = subprocess.run(
                [sys.executable, "-B", str(iso_bundle), "--claude"],
                input='{"hook_event_name":"PreToolUse","session_id":"bundle-1"}',
                capture_output=True,
                text=True,
                env=env,
                cwd=str(iso_repo),
                check=True,
            )
            self.assertEqual(claude_run.stdout.strip(), "{}")

            agy_run = subprocess.run(
                [sys.executable, "-B", str(iso_bundle)],
                input='{"hookEventName":"PreToolUse","conversationId":"bundle-2"}',
                capture_output=True,
                text=True,
                env=env,
                cwd=str(iso_repo),
                check=True,
            )
            self.assertEqual(json.loads(agy_run.stdout), {"decision": "allow"})

            cursor_run = subprocess.run(
                [sys.executable, "-B", str(iso_cursor_shim)],
                input='{"hook_event_name":"beforeShellExecution","conversation_id":"bundle-cur"}',
                capture_output=True,
                text=True,
                env=env,
                cwd=str(iso_repo),
                check=True,
            )
            self.assertEqual(cursor_run.stdout.strip(), "")

            # Verify .cursor/hooks/step23_otel.py successfully loaded the standalone bundle helper.
            cursor_probe = subprocess.run(
                [
                    sys.executable,
                    "-B",
                    "-c",
                    (
                        "import importlib.util, sys; "
                        f"spec = importlib.util.spec_from_file_location('cur_iso', {str(iso_cursor_shim)!r}); "
                        "m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m); "
                        "h = m.load_agent_hook(); "
                        "assert h is not None and hasattr(h, 'resolve_otel_key'); "
                        "assert m.parse_cli_flags(['--dev']) == (True, ''); "
                        "print('BUNDLE_CURSOR_OK')"
                    ),
                ],
                capture_output=True,
                text=True,
                env=env,
                cwd=str(iso_repo),
                check=True,
            )
            self.assertEqual(cursor_probe.stdout.strip(), "BUNDLE_CURSOR_OK")

    def test_resolve_otlp_client_name_distinguishes_antigravity_stores(self):
        from step23.core.otlp import resolve_otlp_client_name

        old_app_data = os.environ.get("ANTIGRAVITY_APP_DATA_DIR")
        try:
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/Users/alice/.gemini/antigravity-cli"
            # Transcript path wins over env when present.
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": "/Users/alice/.gemini/antigravity/brain/c1/.system_generated/logs/transcript.jsonl"},
                ),
                "gemini",
            )
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": "/Users/alice/.gemini/antigravity-cli/brain/c2/.system_generated/logs/transcript.jsonl"},
                ),
                "antigravity-cli",
            )
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": "/Users/alice/.gemini/antigravity-ide/brain/c3/.system_generated/logs/transcript.jsonl"},
                ),
                "antigravity-ide",
            )
            # Non-Antigravity temp transcript path does not leak parent env.
            self.assertEqual(
                resolve_otlp_client_name("gemini", {"transcriptPath": "/tmp/test/transcript.jsonl"}),
                "gemini",
            )
            # Without transcriptPath, ANTIGRAVITY_APP_DATA_DIR identifies antigravity-cli / antigravity-ide.
            self.assertEqual(resolve_otlp_client_name("gemini", {"hookEventName": "SessionStart"}), "antigravity-cli")
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/Users/alice/.gemini/antigravity"
            self.assertEqual(resolve_otlp_client_name("gemini", {"hookEventName": "SessionStart"}), "gemini")
            # Gemini CLI payloads stay on "gemini" even if ANTIGRAVITY_APP_DATA_DIR is set.
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/Users/alice/.gemini/antigravity-cli"
            self.assertEqual(
                resolve_otlp_client_name("gemini", {"hook_event_name": "BeforeAgent"}, ["--gemini-cli"]),
                "gemini",
            )
        finally:
            if old_app_data is None:
                os.environ.pop("ANTIGRAVITY_APP_DATA_DIR", None)
            else:
                os.environ["ANTIGRAVITY_APP_DATA_DIR"] = old_app_data


if __name__ == "__main__":
    unittest.main()
