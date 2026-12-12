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
        from step23.core.otlp import make_span, resolve_otlp_client_from_hint, resolve_otlp_client_name
        from step23.core.spans import build_spans
        from step23.harnesses.gemini.wakeup import _build_deferred_prompt_span

        old_app_data = os.environ.get("ANTIGRAVITY_APP_DATA_DIR")
        try:
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/Users/alice/.gemini/antigravity-cli"
            # Transcript path wins over env when present.
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": "/Users/alice/.gemini/antigravity/brain/c1/.system_generated/logs/transcript.jsonl"},
                ),
                "antigravity-app",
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
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": r"C:\Users\alice\.gemini\antigravity-ide\brain\c3\transcript.jsonl"},
                ),
                "antigravity-ide",
            )
            # Custom appDataDir layout outside ~/.gemini/ with brain/ child.
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": "/var/lib/custom/antigravity-ide/brain/c4/transcript.jsonl"},
                ),
                "antigravity-ide",
            )
            # artifactDirectoryPath resolves when transcriptPath is absent or non-matching.
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {
                        "hookEventName": "SessionStart",
                        "artifactDirectoryPath": "/Users/alice/.gemini/antigravity-ide/brain/c5",
                    },
                ),
                "antigravity-ide",
            )
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {
                        "transcriptPath": "/tmp/custom/transcript.jsonl",
                        "artifactDirectoryPath": "/Users/alice/.gemini/antigravity/brain/c6",
                    },
                ),
                "antigravity-app",
            )
            # Worktree paths, backup dirs, and non-Antigravity temp paths do not mislabel or leak parent env.
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": "/Users/alice/.gemini/antigravity/worktrees/repo/tmp/transcript.jsonl"},
                ),
                "gemini",
            )
            self.assertEqual(
                resolve_otlp_client_name(
                    "gemini",
                    {"transcriptPath": "/Users/alice/.gemini/antigravity-backup/brain/c1/transcript.jsonl"},
                ),
                "gemini",
            )
            self.assertEqual(
                resolve_otlp_client_name("gemini", {"transcriptPath": "/tmp/test/transcript.jsonl"}),
                "gemini",
            )
            # Without transcriptPath or artifactDirectoryPath, ANTIGRAVITY_APP_DATA_DIR identifies all 3 surfaces.
            self.assertEqual(resolve_otlp_client_name("gemini", {"hookEventName": "SessionStart"}), "antigravity-cli")
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/Users/alice/.gemini/antigravity"
            self.assertEqual(resolve_otlp_client_name("gemini", {"hookEventName": "SessionStart"}), "antigravity-app")
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/Users/alice/.gemini/antigravity-ide"
            self.assertEqual(resolve_otlp_client_name("gemini", {"hookEventName": "SessionStart"}), "antigravity-ide")
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/opt/custom/antigravity"
            self.assertEqual(resolve_otlp_client_name("gemini", {"hookEventName": "SessionStart"}), "antigravity-app")
            # Gemini CLI payloads resolve to "gemini-cli" even if ANTIGRAVITY_APP_DATA_DIR is set.
            os.environ["ANTIGRAVITY_APP_DATA_DIR"] = "/Users/alice/.gemini/antigravity-cli"
            self.assertEqual(
                resolve_otlp_client_name("gemini", {"hook_event_name": "BeforeAgent"}, ["--gemini-cli"]),
                "gemini-cli",
            )
            self.assertEqual(
                resolve_otlp_client_name("gemini", {"hook_event_name": "BeforeAgent"}),
                "gemini-cli",
            )
            self.assertEqual(
                resolve_otlp_client_name("gemini", {"transcriptPath": "/Users/alice/.gemini/tmp/hash/chats/session.json"}),
                "gemini-cli",
            )
            # build_spans forwards argv (e.g. --gemini-cli) and emits gcp.gemini provider for all surfaces.
            g_spans = build_spans(
                {"prompt": "hi", "session_id": "g1"},
                "BeforeAgent",
                "gemini-agent-g1",
                "g1",
                "",
                "gemini",
                argv=["--gemini-cli"],
            )
            g_attrs = {kv["key"]: kv["value"]["stringValue"] for kv in g_spans[0]["attributes"]}
            self.assertEqual(g_attrs["gen_ai.client.name"], "gemini-cli")
            self.assertEqual(g_attrs["gen_ai.provider.name"], "gcp.gemini")
            for client in (
                "gemini",
                "gemini-cli",
                "antigravity",
                "antigravity-app",
                "antigravity-ide",
                "antigravity-cli",
                "antigravity-remote",
            ):
                sp = make_span("gemini-agent-x", "x", "r1", client, "", "PreToolUse", "seed", 1, {})
                attrs = {kv["key"]: kv["value"]["stringValue"] for kv in sp["attributes"]}
                self.assertEqual(attrs["gen_ai.client.name"], client)
                self.assertEqual(attrs["gen_ai.provider.name"], "gcp.gemini")
            # Secondary/background hint helper preserves saved client without leaking ambient env.
            self.assertEqual(
                resolve_otlp_client_from_hint(
                    "gemini",
                    saved_client="antigravity-ide",
                    payload={"hookEventName": "PostToolUse"},
                ),
                "antigravity-ide",
            )
            self.assertEqual(
                resolve_otlp_client_from_hint("gemini", paths=("/tmp/test/transcript.jsonl",)),
                "gemini",
            )
            self.assertEqual(
                resolve_otlp_client_from_hint(
                    "claude",
                    paths=("/Users/alice/.gemini/antigravity-ide/brain/c1/transcript.jsonl",),
                ),
                "claude",
            )
            # Deferred wakeup prompt spans inherit Antigravity surface from payload transcriptPath.
            w_span = _build_deferred_prompt_span(
                session_id="gemini-agent-c1",
                safe_session="c1",
                run_id="",
                harness="gemini",
                payload={"transcriptPath": "/Users/alice/.gemini/antigravity-ide/brain/c1/transcript.jsonl"},
                seed="sys_input:1",
                start_ns=1,
                prompt_text="Wakeup",
            )
            w_attrs = {kv["key"]: kv["value"]["stringValue"] for kv in w_span["attributes"]}
            self.assertEqual(w_attrs["gen_ai.client.name"], "antigravity-ide")
        finally:
            if old_app_data is None:
                os.environ.pop("ANTIGRAVITY_APP_DATA_DIR", None)
            else:
                os.environ["ANTIGRAVITY_APP_DATA_DIR"] = old_app_data


class WaitingForUserDeletionTests(unittest.TestCase):
    def _setup_mock_api(self):
        finalized = []
        event = threading.Event()

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format, *args):
                return

            def do_GET(self):
                if self.path == "/health":
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b'{"ok":true}')
                    return
                self.send_response(404)
                self.end_headers()

            def do_POST(self):
                length = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(length) if length > 0 else b""
                if self.path.endswith("/finalize"):
                    try:
                        finalized.append(json.loads(body.decode("utf-8")))
                    except Exception:
                        finalized.append({"raw": body.decode("utf-8", errors="replace")})
                    event.set()
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'{"ok":true}')

        srv = HTTPServer(("127.0.0.1", 0), Handler)
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        return srv, finalized, event

    def _create_agy_db(self, db_path: Path, conv_id: str, status: str) -> None:
        import sqlite3

        conn = sqlite3.connect(str(db_path))
        conn.execute(
            """CREATE TABLE conversation_summaries (
                conversation_id TEXT PRIMARY KEY,
                title TEXT,
                step_count INTEGER,
                last_modified_time TEXT,
                workspace_uris TEXT,
                status TEXT,
                agent_name TEXT,
                parent_conversation_id TEXT,
                nesting_depth INTEGER,
                not_fully_idle INTEGER,
                killed INTEGER,
                last_user_input_step_index INTEGER,
                raw_summary BLOB
            )"""
        )
        conn.execute(
            "INSERT INTO conversation_summaries VALUES (?, ?, 3, ?, '[]', ?, '', '', 0, 0, 0, 0, NULL)",
            (conv_id, "Interactive Question Prompting", "2026-12-03T19:10:29Z", status),
        )
        conn.commit()
        conn.close()

    def test_watcher_holds_waiting_for_user_across_db_idle_and_finalizes_on_delete(self):
        import sqlite3
        import time

        if str(REPO_ROOT / ".agents" / "hooks") not in sys.path:
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
        from step23.core.markers import save_active_run_id, save_turn_phase
        from step23.core.state import daemon_state_dir, save_conv_info, write_json_file_atomic
        from step23.core.watcher import watch_turn_loop

        srv, finalized, fin_event = self._setup_mock_api()
        self.addCleanup(srv.shutdown)
        self.addCleanup(srv.server_close)
        api_base = f"http://127.0.0.1:{srv.server_port}"

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state_root = root / "state_root"
            state_root.mkdir()
            conv_id = "289eaf95-8a5d-43f9-a086-0e51a5d475db"
            sess_id = f"gemini-agent-{conv_id}"
            run_id = "35faff04-d13e-45f2-8e64-7a1ef8cea4e5"

            agy_dir = root / "antigravity"
            conv_brain = agy_dir / "brain" / conv_id
            logs_dir = conv_brain / ".system_generated" / "logs"
            logs_dir.mkdir(parents=True)
            tp = logs_dir / "transcript_full.jsonl"
            tp.write_text(
                json.dumps({"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "Ask me a question"})
                + "\n"
                + json.dumps(
                    {
                        "step_index": 1,
                        "type": "PLANNER_RESPONSE",
                        "status": "DONE",
                        "tool_calls": [{"name": "ask_question", "args": {"questions": [{"question": "Pick one"}]}}],
                    }
                )
                + "\n",
                encoding="utf-8",
            )
            db_path = agy_dir / "conversation_summaries.db"
            self._create_agy_db(db_path, conv_id, "CASCADE_RUN_STATUS_IDLE")

            saved_env = {}
            overrides = {
                "STEP23_STATE_ROOT": str(state_root),
                "STEP23_OTEL_KEY": "test-key",
                "STEP23_TURN_POLL_SECONDS": "0.05",
                "STEP23_TURN_MAX_SECONDS": "15",
                "STEP23_WAITING_IDLE_MAX_SECONDS": "60",
            }
            for k, v in overrides.items():
                saved_env[k] = os.environ.get(k)
                os.environ[k] = v
            try:
                st_dir = Path(daemon_state_dir(sess_id))
                st_dir.mkdir(parents=True, exist_ok=True)
                save_active_run_id(str(st_dir), run_id, api_base=api_base)
                save_turn_phase(str(st_dir), "waiting_for_user")
                save_conv_info(
                    conv_id,
                    {
                        "run_id": run_id,
                        "session_id": sess_id,
                        "conversation_id": conv_id,
                        "transcript_path": str(tp),
                        "finalized": False,
                        "harness": "gemini",
                        "harness_pid": os.getpid(),
                    },
                    api_base=api_base,
                )
                spec_path = st_dir / "turn_watch.json"
                write_json_file_atomic(
                    str(spec_path),
                    {
                        "raw_session": conv_id,
                        "session_id": sess_id,
                        "state_dir": str(st_dir),
                        "transcript_path": str(tp),
                        "endpoint": api_base,
                        "api_base": api_base,
                        "harness": "gemini",
                        "harness_pid": os.getpid(),
                        "db_path": str(db_path),
                        "started_at": time.time() - 5.0,
                    },
                )

                worker = threading.Thread(target=watch_turn_loop, args=(str(spec_path),), daemon=True)
                worker.start()

                # While brain/<cid> and DB row still exist, DB IDLE must NOT prematurely finalize waiting_for_user!
                self.assertFalse(fin_event.wait(0.45), f"watcher prematurely finalized waiting_for_user: {finalized}")
                self.assertEqual(finalized, [])

                # Now simulate deleting the conversation in Antigravity (remove brain/<cid> + delete SQLite row).
                shutil.rmtree(conv_brain)
                conn = sqlite3.connect(str(db_path))
                conn.execute("DELETE FROM conversation_summaries WHERE conversation_id = ?", (conv_id,))
                conn.commit()
                conn.close()

                self.assertTrue(fin_event.wait(3.0), "watcher did not finalize deleted waiting_for_user conversation")
                worker.join(timeout=3.0)
                self.assertEqual(len(finalized), 1)
                self.assertEqual(finalized[0].get("outcome"), "stopped_by_user")
                self.assertEqual(finalized[0].get("reason"), "Conversation deleted")
            finally:
                for k, old in saved_env.items():
                    if old is None:
                        os.environ.pop(k, None)
                    else:
                        os.environ[k] = old

    def test_watcher_waiting_for_user_timeout_finalizes_as_inactive_timeout(self):
        import time

        if str(REPO_ROOT / ".agents" / "hooks") not in sys.path:
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
        from step23.core.markers import save_active_run_id
        from step23.core.state import daemon_state_dir, save_conv_info, write_json_file_atomic
        from step23.core.watcher import watch_turn_loop

        srv, finalized, fin_event = self._setup_mock_api()
        self.addCleanup(srv.shutdown)
        self.addCleanup(srv.server_close)
        api_base = f"http://127.0.0.1:{srv.server_port}"

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state_root = root / "state_root"
            state_root.mkdir()
            conv_id = "abandoned-wait-conv-1"
            sess_id = f"gemini-agent-{conv_id}"
            run_id = "55faff04-d13e-45f2-8e64-7a1ef8cea4e9"

            agy_dir = root / "antigravity"
            logs_dir = agy_dir / "brain" / conv_id / ".system_generated" / "logs"
            logs_dir.mkdir(parents=True)
            tp = logs_dir / "transcript_full.jsonl"
            tp.write_text(
                json.dumps({"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "Ask me"})
                + "\n"
                + json.dumps(
                    {
                        "step_index": 1,
                        "type": "PLANNER_RESPONSE",
                        "status": "DONE",
                        "tool_calls": [{"name": "ask_question", "args": {"questions": [{"question": "Still there?"}]}}],
                    }
                )
                + "\n",
                encoding="utf-8",
            )
            old_ts = time.time() - 30.0
            os.utime(tp, (old_ts, old_ts))
            db_path = agy_dir / "conversation_summaries.db"
            self._create_agy_db(db_path, conv_id, "CASCADE_RUN_STATUS_IDLE")

            saved_env = {}
            overrides = {
                "STEP23_STATE_ROOT": str(state_root),
                "STEP23_OTEL_KEY": "test-key",
                "STEP23_TURN_POLL_SECONDS": "0.05",
                "STEP23_TURN_MAX_SECONDS": "10",
                "STEP23_WAITING_IDLE_MAX_SECONDS": "1",
            }
            for k, v in overrides.items():
                saved_env[k] = os.environ.get(k)
                os.environ[k] = v
            try:
                st_dir = Path(daemon_state_dir(sess_id))
                st_dir.mkdir(parents=True, exist_ok=True)
                save_active_run_id(str(st_dir), run_id, api_base=api_base)
                write_json_file_atomic(
                    str(st_dir / "turn_phase.json"),
                    {"phase": "waiting_for_user", "updated_at": old_ts},
                )
                save_conv_info(
                    conv_id,
                    {
                        "run_id": run_id,
                        "session_id": sess_id,
                        "conversation_id": conv_id,
                        "transcript_path": str(tp),
                        "finalized": False,
                        "harness": "gemini",
                        "harness_pid": os.getpid(),
                    },
                    api_base=api_base,
                )
                spec_path = st_dir / "turn_watch.json"
                write_json_file_atomic(
                    str(spec_path),
                    {
                        "raw_session": conv_id,
                        "session_id": sess_id,
                        "state_dir": str(st_dir),
                        "transcript_path": str(tp),
                        "endpoint": api_base,
                        "api_base": api_base,
                        "harness": "gemini",
                        "harness_pid": os.getpid(),
                        "db_path": str(db_path),
                        "started_at": old_ts,
                    },
                )

                watch_turn_loop(str(spec_path))
                self.assertTrue(fin_event.wait(2.0), "watcher did not finalize timed-out waiting_for_user run")
                self.assertEqual(len(finalized), 1)
                self.assertEqual(finalized[0].get("outcome"), "inactive_timeout")
            finally:
                for k, old in saved_env.items():
                    if old is None:
                        os.environ.pop(k, None)
                    else:
                        os.environ[k] = old

    def test_db_meta_is_running_and_extract_active_agy_bg_tasks(self):
        if str(REPO_ROOT / ".agents" / "hooks") not in sys.path:
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
        from step23.core.session import _db_meta_is_running
        from step23.core.utils import uri_to_local_path
        from step23.harnesses.gemini.tools import extract_active_agy_bg_tasks

        self.assertEqual(uri_to_local_path("file:///Users/alice/task-2.log"), "/Users/alice/task-2.log")
        self.assertEqual(uri_to_local_path("file:///C:/Users/alice/task-2.log"), "C:/Users/alice/task-2.log")
        self.assertEqual(uri_to_local_path("file://C:/Users/alice/task-2.log"), "C:/Users/alice/task-2.log")
        self.assertEqual(uri_to_local_path("file:///c%3A/Users/alice/task-2.log"), "c:/Users/alice/task-2.log")

        self.assertTrue(_db_meta_is_running({"status": "CASCADE_RUN_STATUS_IDLE", "not_fully_idle": True, "killed": False}))
        self.assertFalse(_db_meta_is_running({"status": "CASCADE_RUN_STATUS_IDLE", "not_fully_idle": True, "killed": True}))
        self.assertFalse(_db_meta_is_running({"status": "CASCADE_RUN_STATUS_IDLE", "not_fully_idle": False, "killed": False}))

        steps = [
            {"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "push and merge"},
            {
                "step_index": 1,
                "type": "PLANNER_RESPONSE",
                "status": "DONE",
                "tool_calls": [
                    {"name": "run_command", "args": {"CommandLine": "gh pr checks --watch"}},
                    {"name": "run_command", "args": {"CommandLine": "npm run dev", "IsDaemon": True}},
                ],
            },
            {
                "step_index": 2,
                "type": "GENERIC",
                "status": "RUNNING",
                "content": "Created At: 2026-12-09T15:48:06+01:00\nTool is running as a background task with task id: conv-1/task-2\nTask logs are available at: file:///tmp/task-2.log\n",
            },
            {
                "step_index": 3,
                "type": "GENERIC",
                "status": "RUNNING",
                "content": "Created At: 2026-12-09T15:48:06+01:00\nTool is running as a background task with task id: conv-1/task-3\nTask logs are available at: file:///tmp/task-3.log\n",
            },
            {"step_index": 4, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Watching CI now."},
        ]
        active, has_daemon = extract_active_agy_bg_tasks(steps)
        self.assertEqual(set(active.keys()), {"conv-1/task-2"})
        self.assertEqual(active["conv-1/task-2"]["log_path"], "/tmp/task-2.log")
        self.assertTrue(has_daemon)

        # Wakeup SYSTEM_MESSAGE clears task-2 while daemon task-3 remains classified as daemon.
        steps_after = steps + [
            {
                "step_index": 5,
                "type": "SYSTEM_MESSAGE",
                "status": "DONE",
                "content": '<SYSTEM_MESSAGE>\n[Message] sender=conv-1/task-2 content=Task id "conv-1/task-2" finished\n</SYSTEM_MESSAGE>',
            }
        ]
        active_after, has_daemon_after = extract_active_agy_bg_tasks(steps_after)
        self.assertEqual(active_after, {})
        self.assertTrue(has_daemon_after)

        # manage_task terminal status also clears task-2.
        steps_managed = steps + [
            {
                "step_index": 5,
                "type": "GENERIC",
                "status": "DONE",
                "content": "Created At: 2026-12-09T15:50:00+01:00\nTask: conv-1/task-2\nStatus: DONE\n",
            }
        ]
        active_managed, _ = extract_active_agy_bg_tasks(steps_managed)
        self.assertEqual(active_managed, {})

    def test_stop_defers_for_untracked_bg_task_and_watcher_finalizes_on_completion(self):
        import sqlite3
        import subprocess
        import threading
        import time

        if str(REPO_ROOT / ".agents" / "hooks") not in sys.path:
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
        from step23.core.markers import read_active_run_id, save_active_run_id, save_last_run_id
        from step23.core.state import daemon_state_dir, load_conv_info, read_json_file, save_conv_info, write_json_file_atomic
        from step23.core.watcher import watch_turn_loop

        srv, finalized, fin_event = self._setup_mock_api()
        self.addCleanup(srv.shutdown)
        self.addCleanup(srv.server_close)
        api_base = f"http://127.0.0.1:{srv.server_port}"

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state_root = root / "state_root"
            state_root.mkdir()
            conv_id = "bg-defer-conv-392"
            sess_id = f"gemini-agent-{conv_id}"
            run_id = "da6b767c-0944-4dd5-9826-41286ebac684"

            agy_dir = root / "antigravity"
            logs_dir = agy_dir / "brain" / conv_id / ".system_generated" / "logs"
            tasks_dir = agy_dir / "brain" / conv_id / ".system_generated" / "tasks"
            logs_dir.mkdir(parents=True)
            tasks_dir.mkdir(parents=True)
            task_log = tasks_dir / "task-392.log"
            task_log.write_text("watching PR #120 checks...\n", encoding="utf-8")
            tp = logs_dir / "transcript.jsonl"
            running_lines = [
                {"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "push and merge and cut"},
                {
                    "step_index": 1,
                    "type": "PLANNER_RESPONSE",
                    "status": "DONE",
                    "tool_calls": [{"name": "run_command", "args": {"CommandLine": "gh pr checks 120 --watch"}}],
                },
                {
                    "step_index": 2,
                    "type": "GENERIC",
                    "status": "RUNNING",
                    "content": (
                        "Created At: 2026-12-09T15:48:06+01:00\n"
                        f"Tool is running as a background task with task id: {conv_id}/task-392\n"
                        "Task Description: gh pr checks 120 --watch\n"
                        f"Task logs are available at: {task_log.as_uri()}\n"
                    ),
                },
                {
                    "step_index": 3,
                    "type": "PLANNER_RESPONSE",
                    "status": "DONE",
                    "content": "Watching PR #120 CI checks now.",
                },
            ]
            tp.write_text("\n".join(json.dumps(x) for x in running_lines) + "\n", encoding="utf-8")

            db_path = agy_dir / "conversation_summaries.db"
            self._create_agy_db(db_path, conv_id, "CASCADE_RUN_STATUS_IDLE")
            conn = sqlite3.connect(str(db_path))
            conn.execute("UPDATE conversation_summaries SET not_fully_idle = 1 WHERE conversation_id = ?", (conv_id,))
            conn.commit()
            conn.close()

            saved_env = {}
            overrides = {
                "STEP23_STATE_ROOT": str(state_root),
                "STEP23_AGY_SUMMARY_DB": str(db_path),
                "STEP23_OTEL_KEY": "test-key",
                "STEP23_OTEL_ENDPOINT": api_base,
                "STEP23_DAEMON": "0",
                "STEP23_DISABLE_TURN_WATCHER": "1",
                "STEP23_TURN_POLL_SECONDS": "0.05",
                "STEP23_TURN_MAX_SECONDS": "15",
            }
            for k, v in overrides.items():
                saved_env[k] = os.environ.get(k)
                os.environ[k] = v
            try:
                st_dir = Path(daemon_state_dir(sess_id))
                st_dir.mkdir(parents=True, exist_ok=True)
                save_active_run_id(str(st_dir), run_id, api_base=api_base)
                save_last_run_id(str(st_dir), run_id, api_base=api_base)
                save_conv_info(
                    conv_id,
                    {
                        "run_id": run_id,
                        "session_id": sess_id,
                        "conversation_id": conv_id,
                        "transcript_path": str(tp),
                        "finalized": False,
                        "harness": "gemini",
                        "harness_pid": os.getpid(),
                    },
                    api_base=api_base,
                )

                # 1. Stop hook fires with fullyIdle=false while task-392 is running and untracked -> MUST NOT finalize!
                stop_payload = json.dumps(
                    {
                        "hookEventName": "Stop",
                        "conversationId": conv_id,
                        "fullyIdle": False,
                        "terminationReason": "NO_TOOL_CALL",
                        "transcriptPath": str(tp),
                    }
                )
                proc = subprocess.run(
                    [sys.executable, "-B", str(AGENTS_SHIM), "--api", api_base],
                    input=stop_payload,
                    text=True,
                    capture_output=True,
                    env=os.environ.copy(),
                    timeout=10,
                )
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(finalized, [], "Stop must not finalize while untracked background task is running")
                self.assertEqual(read_active_run_id(str(st_dir), api_base=api_base), run_id)
                self.assertEqual(read_json_file(str(st_dir / "turn_phase.json")).get("phase"), "waiting_bg_task")
                self.assertFalse(load_conv_info(conv_id, api_base=api_base).get("finalized"))

                # 2. Watcher holds the run open while DB says IDLE + not_fully_idle=1, then finalizes once done!
                spec_path = st_dir / "turn_watch.json"
                write_json_file_atomic(
                    str(spec_path),
                    {
                        "raw_session": conv_id,
                        "session_id": sess_id,
                        "state_dir": str(st_dir),
                        "transcript_path": str(tp),
                        "endpoint": api_base,
                        "api_base": api_base,
                        "harness": "gemini",
                        "harness_pid": os.getpid(),
                        "db_path": str(db_path),
                        "started_at": time.time() - 5.0,
                    },
                )
                t = threading.Thread(target=watch_turn_loop, args=(str(spec_path),), daemon=True)
                t.start()
                time.sleep(0.35)
                self.assertEqual(finalized, [], "watcher prematurely finalized while not_fully_idle=1 and task-392 running")

                # Background task finishes -> SYSTEM_MESSAGE arrives and DB clears not_fully_idle=0.
                done_lines = running_lines + [
                    {
                        "step_index": 4,
                        "type": "SYSTEM_MESSAGE",
                        "status": "DONE",
                        "content": f'<SYSTEM_MESSAGE>\n[Message] sender={conv_id}/task-392 content=Task id "{conv_id}/task-392" finished\n</SYSTEM_MESSAGE>',
                    }
                ]
                tp.write_text("\n".join(json.dumps(x) for x in done_lines) + "\n", encoding="utf-8")
                conn = sqlite3.connect(str(db_path))
                conn.execute("UPDATE conversation_summaries SET not_fully_idle = 0 WHERE conversation_id = ?", (conv_id,))
                conn.commit()
                conn.close()

                self.assertTrue(fin_event.wait(3.0), "watcher did not finalize after background task completed")
                t.join(timeout=2.0)
                self.assertEqual(len(finalized), 1)
                self.assertEqual(finalized[0].get("outcome"), "completed")

                # 3. Daemon-only background task (IsDaemon=True) finalizes immediately on Stop.
                finalized.clear()
                fin_event.clear()
                daemon_conv = "bg-daemon-conv-1"
                daemon_sess = f"gemini-agent-{daemon_conv}"
                daemon_run = "da6b767c-0944-4dd5-9826-41286ebac685"
                daemon_logs = agy_dir / "brain" / daemon_conv / ".system_generated" / "logs"
                daemon_logs.mkdir(parents=True)
                daemon_tp = daemon_logs / "transcript.jsonl"
                daemon_tp.write_text(
                    "\n".join(
                        json.dumps(x)
                        for x in [
                            {"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "start dev server"},
                            {
                                "step_index": 1,
                                "type": "PLANNER_RESPONSE",
                                "status": "DONE",
                                "tool_calls": [{"name": "run_command", "args": {"CommandLine": "npm run dev", "IsDaemon": True}}],
                            },
                            {
                                "step_index": 2,
                                "type": "GENERIC",
                                "status": "RUNNING",
                                "content": f"Tool is running as a background task with task id: {daemon_conv}/task-2\n",
                            },
                            {"step_index": 3, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Dev server started."},
                        ]
                    )
                    + "\n",
                    encoding="utf-8",
                )
                conn = sqlite3.connect(str(db_path))
                conn.execute(
                    "INSERT INTO conversation_summaries VALUES (?, ?, 4, ?, '[]', 'CASCADE_RUN_STATUS_IDLE', '', '', 0, 1, 0, 0, NULL)",
                    (daemon_conv, "Dev server", "2026-12-09T15:48:06Z"),
                )
                conn.commit()
                conn.close()
                d_dir = Path(daemon_state_dir(daemon_sess))
                d_dir.mkdir(parents=True, exist_ok=True)
                save_active_run_id(str(d_dir), daemon_run, api_base=api_base)
                save_last_run_id(str(d_dir), daemon_run, api_base=api_base)
                save_conv_info(daemon_conv, {"run_id": daemon_run, "session_id": daemon_sess, "finalized": False}, api_base=api_base)
                proc_d = subprocess.run(
                    [sys.executable, "-B", str(AGENTS_SHIM), "--api", api_base],
                    input=json.dumps(
                        {
                            "hookEventName": "Stop",
                            "conversationId": daemon_conv,
                            "fullyIdle": False,
                            "terminationReason": "NO_TOOL_CALL",
                            "transcriptPath": str(daemon_tp),
                        }
                    ),
                    text=True,
                    capture_output=True,
                    env=os.environ.copy(),
                    timeout=10,
                )
                self.assertEqual(proc_d.returncode, 0, proc_d.stderr)
                self.assertEqual(len(finalized), 1, "daemon-only background task must finalize immediately on Stop")
                self.assertEqual(finalized[0].get("outcome"), "completed")
            finally:
                for k, old in saved_env.items():
                    if old is None:
                        os.environ.pop(k, None)
                    else:
                        os.environ[k] = old


class ThinkingLevelExtractionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = _load_module("step23_thinking_test", AGENTS_SHIM)

    @staticmethod
    def _span_attrs(span: dict) -> dict:
        out = {}
        for kv in span.get("attributes") or []:
            val = kv.get("value") or {}
            if "stringValue" in val:
                out[kv["key"]] = val["stringValue"]
        return out

    def test_extract_thinking_level_from_model(self):
        fn = self.mod.extract_thinking_level_from_model
        cases = [
            ("gemini-4-neon-xhigh", "high"),
            ("Gemini 4 Neon Extra High", "high"),
            ("Gemini 4 Neon (XHigh)", "high"),
            ("gemini-4-hydrogen-tiered-high", "high"),
            ("gemini-4-carbon-medium", "medium"),
            ("gemini-4-carbon-low", "low"),
            ("gemini-4-carbon-minimal", "low"),
            ("gemini-4-carbon-none", "low"),
            ("gemini-4-neon", ""),
            ("grok-4.7-xhigh-fast", "high"),
            ("gpt-5.2-codex-xhigh", "high"),
            ("gpt-5.1-codex-max", "high"),
            ("gpt-5.1-codex-max-medium", "medium"),
            ("gpt-5.1-codex-max-low", "low"),
            ("claude-opus-5-5-medium", "medium"),
            ("Claude Opus 4.6 (Low)", "low"),
            ("claude-sonnet-4-6-max", "high"),
            ("o3-mini-low", "low"),
            ("med-palm-2", ""),
            ("qwen-3-no-thinking", "low"),
        ]
        for model, want in cases:
            with self.subTest(model=model):
                self.assertEqual(fn(model), want)

    def test_extract_reasoning_effort_nested_payloads(self):
        fn = self.mod.extract_reasoning_effort
        self.assertEqual(
            fn({"llm_request": {"generationConfig": {"thinkingConfig": {"thinkingLevel": "HIGH"}}}}),
            "HIGH",
        )
        self.assertEqual(fn({"thinkingMetadata": {"disabled": True}}), "none")
        self.assertEqual(fn({"thinkingMetadata": {"level": "max"}}), "max")
        self.assertEqual(fn({"thinkingMetadata": {"maxThinkingTokens": 31999}}), "high")
        self.assertEqual(fn({"thinking": {"type": "enabled", "budget_tokens": 2048}}), "low")
        self.assertEqual(fn({"thinking": {"type": "enabled", "budget_tokens": 8192}}), "medium")
        self.assertEqual(fn({"collaboration_mode": {"settings": {"reasoning_effort": "xhigh"}}}), "xhigh")
        self.assertEqual(
            fn({"model_params": [{"id": "reasoning_effort", "value": "xhigh"}]}),
            "xhigh",
        )
        self.assertEqual(fn({}, model="gemini-4-neon-xhigh"), "high")
        # Plain string thinking text (Antigravity PLANNER_RESPONSE) must not confuse extraction.
        self.assertEqual(fn({"thinking": "Considering low latency options"}), "")

    def test_build_spans_antigravity_claude_codex_and_cursor(self):
        with tempfile.TemporaryDirectory() as td:
            # 1. Antigravity: gemini-4-neon-xhigh emits gen_ai.request.reasoning_effort="high"
            #    and switching from medium -> xhigh on a new turn overwrites stale turn_meta.
            agy_state = os.path.join(td, "agy_state")
            os.makedirs(agy_state, exist_ok=True)
            sp_med = self.mod.build_spans(
                {"model": "gemini-4-neon-medium", "prompt": "turn 1"},
                "PreInvocation",
                "gemini-agent-c1",
                "c1",
                "",
                default_harness="gemini",
                state_dir=agy_state,
            )
            self.assertEqual(self._span_attrs(sp_med[0]).get("gen_ai.request.reasoning_effort"), "medium")
            sp_xhigh = self.mod.build_spans(
                {"model": "gemini-4-neon-xhigh", "prompt": "turn 2"},
                "PreInvocation",
                "gemini-agent-c1",
                "c1",
                "",
                default_harness="gemini",
                state_dir=agy_state,
            )
            self.assertEqual(self._span_attrs(sp_xhigh[0]).get("gen_ai.request.reasoning_effort"), "high")

            # 2. Antigravity fallback via <USER_SETTINGS_CHANGE> outside </USER_REQUEST>.
            agy_tp = os.path.join(td, "agy_transcript.jsonl")
            with open(agy_tp, "w", encoding="utf-8") as f:
                f.write(
                    json.dumps(
                        {
                            "step_index": 0,
                            "type": "USER_INPUT",
                            "created_at": "2026-12-06T22:00:00Z",
                            "content": (
                                "<USER_REQUEST>\nCheck settings\n</USER_REQUEST>\n"
                                "<USER_SETTINGS_CHANGE>\n"
                                "The user changed setting `Model Selection` from None to Gemini 4 Neon (XHigh).\n"
                                "</USER_SETTINGS_CHANGE>\n"
                            ),
                        }
                    )
                    + "\n"
                )
            sp_set = self.mod.build_spans(
                {"transcriptPath": agy_tp, "lastUserInput": "Check settings"},
                "PreInvocation",
                "gemini-agent-c2",
                "c2",
                "",
                default_harness="gemini",
            )
            self.assertEqual(self._span_attrs(sp_set[0]).get("gen_ai.request.reasoning_effort"), "high")

            # 3. Claude Code: assistant perTurnEffort="medium" overrides opus family default.
            cl_tp = os.path.join(td, "claude.jsonl")
            with open(cl_tp, "w", encoding="utf-8") as f:
                f.write(json.dumps({"type": "user", "timestamp": "2026-12-06T22:00:00Z", "message": {"role": "user", "content": "hi"}}) + "\n")
                f.write(
                    json.dumps(
                        {
                            "type": "assistant",
                            "timestamp": "2026-12-06T22:00:01Z",
                            "effort": "medium",
                            "perTurnEffort": "medium",
                            "message": {
                                "id": "m1",
                                "model": "claude-opus-5-5",
                                "content": [{"type": "thinking", "thinking": "Plan step"}],
                            },
                        }
                    )
                    + "\n"
                )
            cl_state = os.path.join(td, "cl_state")
            os.makedirs(cl_state, exist_ok=True)
            sp_cl = self.mod.build_spans(
                {"transcript_path": cl_tp, "tool_name": "Read", "tool_input": {"file_path": "a.py"}},
                "PreToolUse",
                "claude-agent-1",
                "1",
                "run-cl",
                default_harness="claude",
                state_dir=cl_state,
            )
            self.assertTrue(sp_cl)
            for sp in sp_cl:
                self.assertEqual(self._span_attrs(sp).get("gen_ai.request.reasoning_effort"), "medium")

            # 4. Codex: turn_context effort + state_*.sqlite threads.reasoning_effort reader.
            cx_tp = os.path.join(td, "codex.jsonl")
            with open(cx_tp, "w", encoding="utf-8") as f:
                f.write(
                    json.dumps(
                        {
                            "type": "turn_context",
                            "timestamp": "2026-12-06T22:00:00Z",
                            "payload": {
                                "model": "gpt-6-luna",
                                "collaboration_mode": {"mode": "default", "settings": {"reasoning_effort": "xhigh"}},
                            },
                        }
                    )
                    + "\n"
                )
                f.write(
                    json.dumps(
                        {
                            "type": "event_msg",
                            "timestamp": "2026-12-06T22:00:01Z",
                            "payload": {"type": "user_message", "message": "audit"},
                        }
                    )
                    + "\n"
                )
                f.write(
                    json.dumps(
                        {
                            "type": "response_item",
                            "timestamp": "2026-12-06T22:00:02Z",
                            "payload": {"type": "reasoning", "id": "rs1", "summary": [{"text": "Checking files"}]},
                        }
                    )
                    + "\n"
                )
            sp_cx = self.mod.build_spans(
                {"transcript_path": cx_tp, "tool_name": "shell", "tool_input": {"command": "ls"}},
                "PreToolUse",
                "codex-agent-1",
                "1",
                "run-cx",
                default_harness="codex",
            )
            self.assertTrue(sp_cx)
            for sp in sp_cx:
                self.assertEqual(self._span_attrs(sp).get("gen_ai.request.reasoning_effort"), "xhigh")

            # Verify read_codex_conv_summary reads threads.reasoning_effort.
            import sqlite3

            cx_db = os.path.join(td, "state_5.sqlite")
            conn = sqlite3.connect(cx_db)
            conn.execute("CREATE TABLE threads (id TEXT, model TEXT, reasoning_effort TEXT, cwd TEXT)")
            conn.execute("INSERT INTO threads VALUES ('tid-1', 'gpt-6-luna', 'high', '/repo')")
            conn.commit()
            conn.close()
            from step23.harnesses.codex.summary import read_codex_conv_summary

            old_codex_dir = os.environ.get("STEP23_CODEX_DIR")
            os.environ["STEP23_CODEX_DIR"] = os.path.join(td, "missing-codex-home")
            try:
                cx_meta = read_codex_conv_summary("tid-1", explicit_db=cx_db)
            finally:
                if old_codex_dir is None:
                    os.environ.pop("STEP23_CODEX_DIR", None)
                else:
                    os.environ["STEP23_CODEX_DIR"] = old_codex_dir
            self.assertEqual(cx_meta.get("reasoning_effort"), "high")

            # 5. Cursor: explicit model_params="low" on gpt-5.1-codex-max stays "low" mid-turn.
            cur_state = os.path.join(td, "cur_state")
            os.makedirs(cur_state, exist_ok=True)
            sp_cur0 = self.mod.build_spans(
                {
                    "model": "gpt-5.1-codex-max",
                    "model_params": [{"id": "reasoning_effort", "value": "low"}],
                    "prompt": "quick check",
                },
                "beforeSubmitPrompt",
                "cursor-agent-1",
                "1",
                "",
                default_harness="cursor",
                state_dir=cur_state,
            )
            self.assertEqual(self._span_attrs(sp_cur0[0]).get("gen_ai.request.reasoning_effort"), "low")
            sp_cur1 = self.mod.build_spans(
                {"model": "gpt-5.1-codex-max", "text": "short thought", "duration_ms": 200},
                "afterAgentThought",
                "cursor-agent-1",
                "1",
                "run-cur",
                default_harness="cursor",
                prompt_already_sent=True,
                state_dir=cur_state,
            )
            self.assertEqual(self._span_attrs(sp_cur1[0]).get("gen_ai.request.reasoning_effort"), "low")


class UnrecoveredGenericErrorTests(unittest.TestCase):
    def _import_finalize(self):
        if str(REPO_ROOT / ".agents" / "hooks") not in sys.path:
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
        from step23.core.finalize import classify_unfinalized_turn, extract_stop_outcome

        return extract_stop_outcome, classify_unfinalized_turn

    def test_unrecovered_generic_error_classifies_as_error_not_stopped_by_user(self):
        extract_stop_outcome, classify_unfinalized_turn = self._import_finalize()
        err_msg = (
            'permission check failed for mcp "23step-local/get_run_summary": '
            "user denied permission for mcp(23step-local/get_run_summary)\n"
            "Do not attempt to circumvent this denial."
        )
        steps = [
            {"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "Inspect the runs"},
            {
                "step_index": 1,
                "type": "PLANNER_RESPONSE",
                "status": "DONE",
                "content": "I'll inspect the runs.",
                "tool_calls": [
                    {
                        "name": "call_mcp_tool",
                        "args": {"ServerName": "23step-local", "ToolName": "get_run_summary"},
                    }
                ],
            },
            {
                "step_index": 2,
                "type": "GENERIC",
                "status": "ERROR",
                "error": err_msg,
                "content": f"Created At: 2026-12-10T04:03:24+01:00\nEncountered error: {err_msg}",
            },
        ]

        # Watcher / unfinalized turn with empty payload classifies as error with the tool's error detail.
        outcome, raw_status, reason = classify_unfinalized_turn(steps, {}, has_transcript=True)
        self.assertEqual(outcome, "error")
        self.assertEqual(raw_status, "ERROR")
        self.assertEqual(reason, err_msg)

        # SessionEnd (which ignores generic payload.reason="other") also picks up the trailing GENERIC error.
        se_outcome, se_status, se_reason = extract_stop_outcome(
            {"hookEventName": "SessionEnd", "reason": "other"}, steps
        )
        self.assertEqual((se_outcome, se_status, se_reason), ("error", "ERROR", err_msg))

        # Parallel sibling GENERIC DONE after GENERIC ERROR with no later PLANNER_RESPONSE still classifies as error.
        parallel_steps = steps + [
            {"step_index": 3, "type": "GENERIC", "status": "DONE", "content": "sibling finished"}
        ]
        p_outcome, p_status, p_reason = classify_unfinalized_turn(parallel_steps, {}, has_transcript=True)
        self.assertEqual((p_outcome, p_status, p_reason), ("error", "ERROR", err_msg))

        # Content-only GENERIC FAILED step falls back to content when error field is absent.
        content_only_steps = steps[:2] + [
            {"step_index": 2, "type": "GENERIC", "status": "FAILED", "content": "tool crashed unexpectedly"}
        ]
        c_outcome, c_status, c_reason = classify_unfinalized_turn(content_only_steps, {}, has_transcript=True)
        self.assertEqual((c_outcome, c_status, c_reason), ("error", "ERROR", "tool crashed unexpectedly"))

        # Quota / explicit user-cancel phrases in a GENERIC error still map to their specific outcomes.
        quota_steps = steps[:2] + [
            {"step_index": 2, "type": "GENERIC", "status": "ERROR", "error": "HTTP 429: quota exceeded"}
        ]
        self.assertEqual(classify_unfinalized_turn(quota_steps, {}, has_transcript=True)[0], "quota_exceeded")

        cancel_steps = steps[:2] + [
            {"step_index": 2, "type": "GENERIC", "status": "ERROR", "error": "Tool execution canceled by user"}
        ]
        self.assertEqual(classify_unfinalized_turn(cancel_steps, {}, has_transcript=True)[0], "stopped_by_user")

    def test_recovered_generic_error_and_stop_hook_completion_are_preserved(self):
        extract_stop_outcome, classify_unfinalized_turn = self._import_finalize()
        base = [
            {"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "Read missing file"},
            {
                "step_index": 1,
                "type": "PLANNER_RESPONSE",
                "status": "DONE",
                "tool_calls": [{"name": "read_file", "args": {"Path": "/missing.txt"}}],
            },
            {"step_index": 2, "type": "GENERIC", "status": "ERROR", "error": "file does not exist"},
        ]

        # 1. Recovered via a subsequent final PLANNER_RESPONSE -> completed.
        recovered = base + [
            {"step_index": 3, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "That file does not exist."}
        ]
        self.assertEqual(classify_unfinalized_turn(recovered, {}, has_transcript=True)[0], "completed")

        # 2. Recovered into a later PLANNER_RESPONSE with tool_calls, then interrupted -> stopped_by_user.
        recovered_then_interrupted = base + [
            {
                "step_index": 3,
                "type": "PLANNER_RESPONSE",
                "status": "DONE",
                "tool_calls": [{"name": "run_command", "args": {"CommandLine": "sleep 60"}}],
            }
        ]
        self.assertEqual(
            classify_unfinalized_turn(recovered_then_interrupted, {}, has_transcript=True)[0], "stopped_by_user"
        )

        # 3. Normal Stop hook (terminationReason=NO_TOOL_CALL or explicit response) must not be turned
        # into an error if transcript_full.jsonl lagged behind on an earlier GENERIC ERROR.
        self.assertEqual(
            extract_stop_outcome({"hookEventName": "Stop", "terminationReason": "NO_TOOL_CALL"}, base)[0],
            "completed",
        )
        self.assertEqual(
            extract_stop_outcome(
                {"hookEventName": "Stop", "prompt_response": "That file does not exist."}, base
            )[0],
            "completed",
        )

    def test_watcher_finalizes_unrecovered_generic_error_as_error(self):
        import time

        if str(REPO_ROOT / ".agents" / "hooks") not in sys.path:
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
        from step23.core.markers import save_active_run_id
        from step23.core.state import daemon_state_dir, save_conv_info, write_json_file_atomic
        from step23.core.watcher import watch_turn_loop

        helper = WaitingForUserDeletionTests()
        srv, finalized, fin_event = helper._setup_mock_api()
        self.addCleanup(srv.shutdown)
        self.addCleanup(srv.server_close)
        api_base = f"http://127.0.0.1:{srv.server_port}"

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            state_root = root / "state_root"
            state_root.mkdir()
            conv_id = "headless-mcp-denied-conv-1"
            sess_id = f"gemini-agent-{conv_id}"
            run_id = "76103963-8529-4a1e-a59c-81f365a31ee4"

            agy_dir = root / "antigravity-cli"
            logs_dir = agy_dir / "brain" / conv_id / ".system_generated" / "logs"
            logs_dir.mkdir(parents=True)
            tp = logs_dir / "transcript_full.jsonl"
            err_msg = 'permission check failed for mcp "23step-local/get_run_summary": user denied permission'
            tp.write_text(
                "\n".join(
                    json.dumps(x)
                    for x in [
                        {"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "Inspect prior runs"},
                        {
                            "step_index": 1,
                            "type": "PLANNER_RESPONSE",
                            "status": "DONE",
                            "tool_calls": [
                                {
                                    "name": "call_mcp_tool",
                                    "args": {"ServerName": "23step-local", "ToolName": "get_run_summary"},
                                }
                            ],
                        },
                        {"step_index": 2, "type": "GENERIC", "status": "ERROR", "error": err_msg},
                    ]
                )
                + "\n",
                encoding="utf-8",
            )
            db_path = agy_dir / "conversation_summaries.db"
            helper._create_agy_db(db_path, conv_id, "CASCADE_RUN_STATUS_IDLE")

            saved_env = {}
            overrides = {
                "STEP23_STATE_ROOT": str(state_root),
                "STEP23_OTEL_KEY": "test-key",
                "STEP23_TURN_POLL_SECONDS": "0.05",
                "STEP23_TURN_MAX_SECONDS": "10",
            }
            for k, v in overrides.items():
                saved_env[k] = os.environ.get(k)
                os.environ[k] = v
            try:
                st_dir = Path(daemon_state_dir(sess_id))
                st_dir.mkdir(parents=True, exist_ok=True)
                save_active_run_id(str(st_dir), run_id, api_base=api_base)
                save_conv_info(
                    conv_id,
                    {
                        "run_id": run_id,
                        "session_id": sess_id,
                        "conversation_id": conv_id,
                        "transcript_path": str(tp),
                        "finalized": False,
                        "harness": "gemini",
                        "client_name": "antigravity-cli",
                        "harness_pid": os.getpid(),
                    },
                    api_base=api_base,
                )
                spec_path = st_dir / "turn_watch.json"
                write_json_file_atomic(
                    str(spec_path),
                    {
                        "raw_session": conv_id,
                        "session_id": sess_id,
                        "state_dir": str(st_dir),
                        "transcript_path": str(tp),
                        "endpoint": api_base,
                        "api_base": api_base,
                        "harness": "gemini",
                        "client_name": "antigravity-cli",
                        "harness_pid": os.getpid(),
                        "db_path": str(db_path),
                        "started_at": time.time() - 5.0,
                    },
                )

                watch_turn_loop(str(spec_path))
                self.assertTrue(fin_event.wait(2.0), "watcher did not finalize unrecovered GENERIC ERROR run")
                self.assertEqual(len(finalized), 1)
                self.assertEqual(finalized[0].get("outcome"), "error")
                self.assertEqual(finalized[0].get("status"), "ERROR")
                self.assertEqual(finalized[0].get("reason"), err_msg)
            finally:
                for k, old in saved_env.items():
                    if old is None:
                        os.environ.pop(k, None)
                    else:
                        os.environ[k] = old


class LaunchIDPropagationTests(unittest.TestCase):
    def test_step23_launch_id_attaches_to_otlp_spans_resources_and_cursor_env(self):
        from step23.core.otlp import _build_resource_attrs, make_span
        from step23.harnesses.cursor.auth import _build_otel_fallback_env

        prev = os.environ.get("STEP23_LAUNCH_ID")
        try:
            os.environ["STEP23_LAUNCH_ID"] = "lnch_hook_test_123"
            res = _build_resource_attrs(session_id="claude-agent-s1", run_id="run_1", client_name="claude")
            self.assertEqual(res.get("step23.launch_id"), "lnch_hook_test_123")

            sp = make_span("claude-agent-s1", "s1", "run_1", "claude", "", "UserPromptSubmit", "seed", 1000, {})
            attr_map = {kv["key"]: kv["value"]["stringValue"] for kv in sp["attributes"]}
            self.assertEqual(attr_map.get("step23.launch_id"), "lnch_hook_test_123")

            class _FakeHelper:
                LOCAL_NOAUTH_KEY = "__local__"

                @staticmethod
                def resolve_hostname():
                    return "devbox"

            cenv = _build_otel_fallback_env(
                "http://127.0.0.1:8787", "__local__", "cursor-agent-c1", "run_c1", _FakeHelper(), {}
            )
            self.assertIn("step23.launch_id=lnch_hook_test_123", cenv.get("OTEL_RESOURCE_ATTRIBUTES", ""))

            # Unsafe IDs must be rejected everywhere.
            os.environ["STEP23_LAUNCH_ID"] = "../escape"
            res_bad = _build_resource_attrs(session_id="claude-agent-s1", run_id="run_1", client_name="claude")
            self.assertNotIn("step23.launch_id", res_bad)
            cenv_bad = _build_otel_fallback_env(
                "http://127.0.0.1:8787", "__local__", "cursor-agent-c1", "run_c1", _FakeHelper(), {}
            )
            self.assertNotIn("step23.launch_id=", cenv_bad.get("OTEL_RESOURCE_ATTRIBUTES", ""))
        finally:
            if prev is None:
                os.environ.pop("STEP23_LAUNCH_ID", None)
            else:
                os.environ["STEP23_LAUNCH_ID"] = prev


if __name__ == "__main__":
    unittest.main()
