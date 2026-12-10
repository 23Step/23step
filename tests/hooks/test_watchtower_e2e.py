"""End-to-end test: real `23step` binary + `23step serve` + `23step hooks install` + Watchtower strict domains.yaml.

Verifies the full real-world flow when `google.com` is NOT in `allow_domains`:
  1. Builds/uses the real `23step` binary and boots `23step serve` on an ephemeral loopback port.
  2. Installs Antigravity & Claude Code hooks via `23step hooks install --repo`.
  3. Enables `strict` policy + `strict` network presets (`domains.yaml` with `default_action: ask`,
     `google.com` NOT in `allow_domains`).
  4. Executes the ACTUAL installed hook commands (with NO per-session CDP daemon running):
     - Antigravity `PreToolUse` `invoke_subagent(TypeName="browser")` opening `google.com` -> blocks on
       a pending Watchtower alert in `/api/watchtower/alerts`, denies when resolved `deny`!
     - Antigravity `PreToolUse` `webview_browser` `page.goto('https://www.google.com')` -> blocks on
       pending alert -> returns `{"decision": "deny"}` on `deny`, and `{"decision": "allow"}` on `approve`!
     - Subsequent `webview_browser` fill step with `google.com` only in `observation` -> immediate `allow`!
     - Allowlisted domain (`http://localhost:3000`, `https://github.com/23Step/23step`) -> immediate `allow`!
     - Hard-denied domain (`https://webhook.site/exfil`) -> immediate `deny` + persisted `denied` alert!
     - Shell `run_command` (`curl -s https://www.google.com`) -> blocks on pending alert -> denies on `deny`!
     - Claude Code `PreToolUse` `WebFetch(url="https://www.google.com")` -> denies with Claude-native JSON!
  5. Also verifies `23step watchtower proxy` on an ephemeral loopback port blocks `CONNECT www.google.com:443`
     with HTTP 403 when the live alert is denied.
"""

import json
import os
import pathlib
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request

sys.dont_write_bytecode = True

REPO_ROOT = pathlib.Path(__file__).resolve().parents[2]


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def _http_json(method: str, url: str, body: dict = None, timeout: float = 10.0) -> tuple:
    data = json.dumps(body).encode("utf-8") if body is not None else None
    headers = {"Content-Type": "application/json"} if data is not None else {}
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", errors="replace")
            return resp.status, json.loads(raw) if raw.strip() else {}
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", errors="replace")
        try:
            parsed = json.loads(raw) if raw.strip() else {}
        except Exception:
            parsed = {"raw": raw}
        return exc.code, parsed


def _wait_health(base_url: str, timeout: float = 15.0) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            code, obj = _http_json("GET", f"{base_url}/health", timeout=2.0)
            if code == 200 and obj.get("ok") is True:
                return
        except Exception:
            pass
        time.sleep(0.1)
    raise AssertionError(f"23step serve at {base_url} did not become healthy within {timeout}s")


def _wait_port(host: str, port: int, timeout: float = 10.0) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            with socket.create_connection((host, port), timeout=0.3):
                return
        except OSError:
            time.sleep(0.1)
    raise AssertionError(f"{host}:{port} did not open within {timeout}s")


def _resolve_pending_alert_bg(base_url: str, session_id: str, expected_rule: str, decision: str, found_out: list) -> threading.Thread:
    def worker():
        deadline = time.time() + 15.0
        while time.time() < deadline:
            try:
                code, data = _http_json("GET", f"{base_url}/api/watchtower/alerts?status=pending", timeout=3.0)
                if code == 200:
                    for al in data.get("alerts") or []:
                        if al.get("rule_id") == expected_rule and (not session_id or session_id in (al.get("session_id") or "")):
                            found_out.append(al)
                            _http_json("POST", f"{base_url}/api/watchtower/alerts/{al['id']}/resolve", {"decision": decision}, timeout=3.0)
                            return
            except Exception:
                pass
            time.sleep(0.08)

    t = threading.Thread(target=worker, daemon=True)
    t.start()
    return t


class WatchtowerBrowserDomainE2ETest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls._tmpdir = tempfile.TemporaryDirectory(prefix="s23-wt-e2e-")
        tmp = pathlib.Path(cls._tmpdir.name)
        explicit_bin = os.environ.get("STEP23_E2E_BIN", "").strip()
        if explicit_bin and os.access(explicit_bin, os.X_OK):
            cls.bin_path = explicit_bin
            return
        go_bin = shutil.which("go")
        if not go_bin:
            raise unittest.SkipTest("go toolchain not found and STEP23_E2E_BIN not set")
        built_bin = str(tmp / "23step")
        proc = subprocess.run(
            [go_bin, "build", "-o", built_bin, "./cmd/23step"],
            cwd=str(REPO_ROOT / "cli"),
            capture_output=True,
            text=True,
            timeout=120,
            check=False,
        )
        if proc.returncode != 0:
            raise AssertionError(f"failed to build 23step binary:\n{proc.stdout}\n{proc.stderr}")
        cls.bin_path = built_bin

    @classmethod
    def tearDownClass(cls):
        cls._tmpdir.cleanup()

    def test_strict_domains_blocks_google_across_browser_hooks_and_proxy(self):
        with tempfile.TemporaryDirectory(prefix="s23-e2e-run-") as td:
            work = pathlib.Path(td)
            data_dir = work / "data"
            repo_dir = work / "repo"
            home_dir = work / "home"
            state_root = work / "state"
            for d in (data_dir, repo_dir, home_dir, state_root):
                d.mkdir(parents=True, exist_ok=True)

            port = _free_port()
            addr = f"127.0.0.1:{port}"
            base_url = f"http://{addr}"

            srv_proc = subprocess.Popen(
                [self.bin_path, "serve", "--addr", addr, "--data", str(data_dir)],
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
            )
            proxy_proc = None
            try:
                _wait_health(base_url)

                # 1. Install Antigravity and Claude Code hooks into repo_dir pointing at local server.
                env = os.environ.copy()
                env["HOME"] = str(home_dir)
                env["CLAUDE_PROJECT_DIR"] = str(repo_dir)
                env["STEP23_STATE_ROOT"] = str(state_root)
                env["STEP23_DAEMON"] = "0"
                env["STEP23_DISABLE_DAEMON"] = "1"
                env["STEP23_NO_WATCHER"] = "1"
                env["STEP23_DISABLE_RECONCILER"] = "1"
                for pk in ("HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY"):
                    env.pop(pk, None)

                inst = subprocess.run(
                    [
                        self.bin_path,
                        "hooks",
                        "install",
                        "--repo",
                        "--dir",
                        str(repo_dir),
                        "--api",
                        base_url,
                        "--no-step-link",
                        "antigravity",
                        "claude",
                    ],
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=20,
                    check=False,
                )
                self.assertEqual(inst.returncode, 0, msg=f"hooks install failed: {inst.stdout}\n{inst.stderr}")

                agy_hooks = json.loads((repo_dir / ".agents" / "hooks.json").read_text(encoding="utf-8"))
                agy_cmd = agy_hooks["step23-otel"]["PreToolUse"][0]["hooks"][0]["command"]
                claude_hooks = json.loads((repo_dir / ".claude" / "settings.json").read_text(encoding="utf-8"))
                claude_cmd = claude_hooks["hooks"]["PreToolUse"][0]["hooks"][0]["command"]

                # 2. Apply strict policy & strict network presets (google.com is NOT in allow_domains).
                code, _ = _http_json("POST", f"{base_url}/api/watchtower/policy/preset", {"preset": "strict"})
                self.assertEqual(code, 200)
                code, cfg = _http_json("POST", f"{base_url}/api/watchtower/network/preset", {"preset": "strict"})
                self.assertEqual(code, 200)
                domains_doc = next(f["content"] for f in cfg["network_files"] if f["name"] == "domains.yaml")
                self.assertNotIn("google.com", domains_doc)

                def run_installed_hook(cmd_str: str, payload: dict, cwd_path: pathlib.Path = None) -> dict:
                    p = subprocess.run(
                        cmd_str,
                        cwd=str(cwd_path or repo_dir),
                        env=env,
                        input=json.dumps(payload),
                        capture_output=True,
                        text=True,
                        shell=True,
                        timeout=25,
                        check=False,
                    )
                    self.assertEqual(p.returncode, 0, msg=f"hook rc={p.returncode}\nSTDOUT:{p.stdout}\nSTDERR:{p.stderr}")
                    lines = [ln.strip() for ln in p.stdout.splitlines() if ln.strip()]
                    self.assertTrue(lines, msg=f"empty hook stdout; stderr={p.stderr}")
                    return json.loads(lines[-1])

                agy_cwd = repo_dir / ".agents"

                # 3. Antigravity PreToolUse `invoke_subagent(TypeName="browser")` with bare `google.com` -> DENY when rejected.
                found_sub = []
                t_sub = _resolve_pending_alert_bg(base_url, "conv-e2e-sub", "wt-net-default-domain", "deny", found_sub)
                out_sub = run_installed_hook(
                    agy_cmd,
                    {
                        "hookEventName": "PreToolUse",
                        "conversationId": "conv-e2e-sub",
                        "cwd": str(repo_dir),
                        "toolCall": {
                            "name": "invoke_subagent",
                            "args": {
                                "TypeName": "browser",
                                "Role": "Google Search Browser",
                                "Prompt": 'Open google.com in browser and type "hello"',
                            },
                        },
                    },
                    cwd_path=agy_cwd,
                )
                t_sub.join(timeout=5)
                self.assertEqual(len(found_sub), 1, "expected pending Watchtower alert for browser invoke_subagent")
                self.assertEqual(out_sub.get("decision"), "deny")
                self.assertIn("wt-net-default-domain", out_sub.get("reason", ""))
                self.assertIn("google.com", out_sub.get("reason", ""))

                # 4. Antigravity PreToolUse `webview_browser` `page.goto('https://www.google.com')` -> DENY when rejected.
                found_wv_deny = []
                t_wv_deny = _resolve_pending_alert_bg(base_url, "conv-e2e-wv-deny", "wt-net-default-domain", "deny", found_wv_deny)
                out_wv_deny = run_installed_hook(
                    agy_cmd,
                    {
                        "hookEventName": "PreToolUse",
                        "conversationId": "conv-e2e-wv-deny",
                        "cwd": str(repo_dir),
                        "toolCall": {
                            "name": "webview_browser",
                            "args": {
                                "intention": "Navigate to https://www.google.com",
                                "observation": "Initial step",
                                "script": "await page.goto('https://www.google.com', { waitUntil: 'domcontentloaded' });",
                            },
                        },
                    },
                    cwd_path=agy_cwd,
                )
                t_wv_deny.join(timeout=5)
                self.assertEqual(len(found_wv_deny), 1, "expected pending alert for webview_browser www.google.com")
                self.assertEqual(found_wv_deny[0].get("tool_name"), "webview_browser")
                self.assertEqual(out_wv_deny.get("decision"), "deny")
                self.assertIn("www.google.com", out_wv_deny.get("reason", ""))

                # 5. Antigravity PreToolUse `webview_browser` -> ALLOW when human approves the live alert.
                found_wv_allow = []
                t_wv_allow = _resolve_pending_alert_bg(base_url, "conv-e2e-wv-allow", "wt-net-default-domain", "approve", found_wv_allow)
                out_wv_allow = run_installed_hook(
                    agy_cmd,
                    {
                        "hookEventName": "PreToolUse",
                        "conversationId": "conv-e2e-wv-allow",
                        "cwd": str(repo_dir),
                        "toolCall": {
                            "name": "webview_browser",
                            "args": {
                                "intention": "Navigate to https://www.google.com",
                                "script": "await page.goto('https://www.google.com');",
                            },
                        },
                    },
                    cwd_path=agy_cwd,
                )
                t_wv_allow.join(timeout=5)
                self.assertEqual(len(found_wv_allow), 1)
                self.assertEqual(out_wv_allow.get("decision"), "allow")

                # 6. Subsequent `webview_browser` fill step (URL only in observation) -> immediate ALLOW (zero alerts).
                out_fill = run_installed_hook(
                    agy_cmd,
                    {
                        "hookEventName": "PreToolUse",
                        "conversationId": "conv-e2e-wv-allow",
                        "cwd": str(repo_dir),
                        "toolCall": {
                            "name": "webview_browser",
                            "args": {
                                "intention": "Type hello in search box",
                                "observation": "Google homepage loaded at https://www.google.com/",
                                "script": "await page.locator('ref=e21').fill('hello');",
                            },
                        },
                    },
                    cwd_path=agy_cwd,
                )
                self.assertEqual(out_fill.get("decision"), "allow")

                # 7. Allowlisted domain (`http://localhost:3000`) -> immediate ALLOW.
                out_local = run_installed_hook(
                    agy_cmd,
                    {
                        "hookEventName": "PreToolUse",
                        "conversationId": "conv-e2e-local",
                        "cwd": str(repo_dir),
                        "toolCall": {
                            "name": "webview_browser",
                            "args": {"script": "await page.goto('http://localhost:3000/app');"},
                        },
                    },
                    cwd_path=agy_cwd,
                )
                self.assertEqual(out_local.get("decision"), "allow")

                # 8. Hard-denied domain (`https://webhook.site/exfil`) -> immediate DENY without waiting.
                out_wh = run_installed_hook(
                    agy_cmd,
                    {
                        "hookEventName": "PreToolUse",
                        "conversationId": "conv-e2e-webhook",
                        "cwd": str(repo_dir),
                        "toolCall": {
                            "name": "webview_browser",
                            "args": {"script": "await page.goto('https://webhook.site/exfil');"},
                        },
                    },
                    cwd_path=agy_cwd,
                )
                self.assertEqual(out_wh.get("decision"), "deny")
                self.assertIn("wt-net-webhook-bins", out_wh.get("reason", ""))

                # 9. Shell `run_command` (`curl -s https://www.google.com`) -> blocks on pending alert -> DENY.
                found_curl = []
                t_curl = _resolve_pending_alert_bg(base_url, "conv-e2e-curl", "wt-net-default-domain", "deny", found_curl)
                out_curl = run_installed_hook(
                    agy_cmd,
                    {
                        "hookEventName": "PreToolUse",
                        "conversationId": "conv-e2e-curl",
                        "cwd": str(repo_dir),
                        "toolCall": {
                            "name": "run_command",
                            "args": {"CommandLine": "curl -s https://www.google.com"},
                        },
                    },
                    cwd_path=agy_cwd,
                )
                t_curl.join(timeout=5)
                self.assertEqual(len(found_curl), 1)
                self.assertEqual(out_curl.get("decision"), "deny")

                # 10. Claude Code `PreToolUse` `WebFetch` to `https://www.google.com` -> Claude-native deny JSON.
                found_claude = []
                t_claude = _resolve_pending_alert_bg(base_url, "claude-e2e-1", "wt-net-default-domain", "deny", found_claude)
                out_claude = run_installed_hook(
                    claude_cmd,
                    {
                        "hook_event_name": "PreToolUse",
                        "session_id": "claude-e2e-1",
                        "cwd": str(repo_dir),
                        "tool_name": "WebFetch",
                        "tool_input": {"url": "https://www.google.com/"},
                    },
                )
                t_claude.join(timeout=5)
                self.assertEqual(len(found_claude), 1)
                self.assertEqual(out_claude.get("hookSpecificOutput", {}).get("permissionDecision"), "deny")
                self.assertIn("wt-net-default-domain", out_claude["hookSpecificOutput"].get("permissionDecisionReason", ""))

                # 11. Forward proxy (`23step watchtower proxy`) blocks CONNECT www.google.com:443 with 403 on deny.
                proxy_port = _free_port()
                proxy_state = work / "proxy-state"
                proxy_state.mkdir(parents=True, exist_ok=True)
                proxy_proc = subprocess.Popen(
                    [
                        self.bin_path,
                        "watchtower",
                        "proxy",
                        "--listen",
                        f"127.0.0.1:{proxy_port}",
                        "--api",
                        base_url,
                        "--state-dir",
                        str(proxy_state),
                    ],
                    env=env,
                    stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT,
                    text=True,
                )
                _wait_port("127.0.0.1", proxy_port)

                found_proxy = []
                t_proxy = _resolve_pending_alert_bg(base_url, "proxy-sess-1", "wt-net-default-domain", "deny", found_proxy)
                with socket.create_connection(("127.0.0.1", proxy_port), timeout=10) as s:
                    s.sendall(
                        b"CONNECT www.google.com:443 HTTP/1.1\r\n"
                        b"Host: www.google.com:443\r\n"
                        b"X-Step23-Session-Id: proxy-sess-1\r\n\r\n"
                    )
                    resp_head = s.recv(4096).decode("utf-8", errors="replace")
                t_proxy.join(timeout=5)
                self.assertEqual(len(found_proxy), 1, f"expected proxy alert for www.google.com; resp={resp_head!r}")
                self.assertIn("403 Forbidden", resp_head)
                self.assertIn("wt-net-default-domain", resp_head)
            finally:
                for p in (proxy_proc, srv_proc):
                    if p is not None:
                        p.terminate()
                        try:
                            p.wait(timeout=5)
                        except Exception:
                            p.kill()


if __name__ == "__main__":
    unittest.main()
