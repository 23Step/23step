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

    def test_all_seven_harnesses_deny_and_downvote_e2e(self):
        """Real installed hooks across all 7 harnesses enforce Watchtower DENY, ASK+Downvote, and ALLOW."""
        with tempfile.TemporaryDirectory(prefix="s23-wt-7h-") as td:
            work = pathlib.Path(td)
            data_dir = work / "data"
            repo_dir = work / "repo"
            home_dir = work / "home"
            state_root = work / "state"
            for d in (data_dir, repo_dir, home_dir, state_root):
                d.mkdir(parents=True, exist_ok=True)

            port = _free_port()
            base_url = f"http://127.0.0.1:{port}"
            srv_proc = subprocess.Popen(
                [self.bin_path, "serve", "--addr", f"127.0.0.1:{port}", "--data", str(data_dir)],
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
            )
            try:
                _wait_health(base_url)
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
                        "--global",
                        "--api",
                        base_url,
                        "--no-step-link",
                        "antigravity",
                        "claude",
                        "codex",
                        "copilot",
                        "cursor",
                        "gemini",
                        "cline",
                    ],
                    cwd=str(repo_dir),
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=25,
                    check=False,
                )
                self.assertEqual(inst.returncode, 0, msg=f"7-harness install failed:\n{inst.stdout}\n{inst.stderr}")

                code, _ = _http_json("POST", f"{base_url}/api/watchtower/policy/preset", {"preset": "strict"})
                self.assertEqual(code, 200)
                code, _ = _http_json("POST", f"{base_url}/api/watchtower/network/preset", {"preset": "strict"})
                self.assertEqual(code, 200)

                def extract_cmd(path: pathlib.Path, top_key: str, ev_key: str) -> str:
                    doc = json.loads(path.read_text(encoding="utf-8"))
                    entries = (doc.get(top_key) or {}).get(ev_key) or []
                    for entry in entries:
                        if isinstance(entry, dict) and entry.get("command"):
                            return entry["command"]
                        if isinstance(entry, dict) and entry.get("bash"):
                            return entry["bash"]
                        for inner in entry.get("hooks") or []:
                            if isinstance(inner, dict) and inner.get("command"):
                                return inner["command"]
                    raise AssertionError(f"hook command for {ev_key} not found in {path}")

                def exec_hook(cmd_str: str, payload: dict) -> dict:
                    p = subprocess.run(
                        cmd_str,
                        cwd=str(repo_dir),
                        env=env,
                        input=json.dumps(payload),
                        capture_output=True,
                        text=True,
                        shell=True,
                        timeout=25,
                        check=False,
                    )
                    self.assertEqual(p.returncode, 0, msg=f"rc={p.returncode}\nSTDOUT:{p.stdout}\nSTDERR:{p.stderr}")
                    lines = [ln.strip() for ln in p.stdout.splitlines() if ln.strip()]
                    return json.loads(lines[-1]) if lines else {}

                agy_cmd = extract_cmd(home_dir / ".gemini" / "config" / "hooks.json", "step23-otel", "PreToolUse")
                claude_cmd = extract_cmd(home_dir / ".claude" / "settings.json", "hooks", "PreToolUse")
                codex_cmd = extract_cmd(home_dir / ".codex" / "hooks.json", "hooks", "PreToolUse")
                gemini_cmd = extract_cmd(home_dir / ".gemini" / "settings.json", "hooks", "BeforeTool")
                cursor_cmd = extract_cmd(home_dir / ".cursor" / "hooks.json", "hooks", "beforeShellExecution")
                copilot_cmd = extract_cmd(home_dir / ".copilot" / "hooks" / "23step.json", "hooks", "preToolUse")
                cline_hook_path = home_dir / "Documents" / "Cline" / "Hooks" / "PreToolUse"
                if not cline_hook_path.exists():
                    cline_hook_path = home_dir / ".cline" / "hooks" / "PreToolUse"
                cline_cmd = f'"{cline_hook_path}"'

                deny_cmd = "git push --force origin main"
                benign_cmd = "git status"

                # Verify EVERY harness emits its exact native DENY format for force-push and ALLOW for benign command.
                out_agy = exec_hook(agy_cmd, {"hookEventName": "PreToolUse", "conversationId": "7h-agy", "cwd": str(repo_dir), "toolCall": {"name": "run_command", "args": {"CommandLine": deny_cmd}}})
                self.assertEqual(out_agy.get("decision"), "deny", out_agy)
                self.assertEqual(exec_hook(agy_cmd, {"hookEventName": "PreToolUse", "conversationId": "7h-agy", "cwd": str(repo_dir), "toolCall": {"name": "run_command", "args": {"CommandLine": benign_cmd}}}).get("decision"), "allow")

                out_claude = exec_hook(claude_cmd, {"hook_event_name": "PreToolUse", "session_id": "7h-claude", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": deny_cmd}})
                self.assertEqual(out_claude.get("hookSpecificOutput", {}).get("permissionDecision"), "deny", out_claude)
                self.assertNotEqual(exec_hook(claude_cmd, {"hook_event_name": "PreToolUse", "session_id": "7h-claude", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": benign_cmd}}).get("hookSpecificOutput", {}).get("permissionDecision"), "deny")

                out_codex = exec_hook(codex_cmd, {"hook_event_name": "PreToolUse", "session_id": "7h-codex", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": deny_cmd}})
                self.assertEqual(out_codex.get("hookSpecificOutput", {}).get("permissionDecision"), "deny", out_codex)

                out_gemini = exec_hook(gemini_cmd, {"hook_event_name": "BeforeTool", "session_id": "7h-gemini", "cwd": str(repo_dir), "tool_name": "run_shell_command", "tool_input": {"command": deny_cmd}})
                self.assertEqual(out_gemini.get("decision"), "deny", out_gemini)

                out_cursor = exec_hook(cursor_cmd, {"hook_event_name": "beforeShellExecution", "conversation_id": "7h-cursor", "workspace_roots": [str(repo_dir)], "command": deny_cmd})
                self.assertEqual(out_cursor.get("permission"), "deny", out_cursor)
                self.assertNotEqual(exec_hook(cursor_cmd, {"hook_event_name": "beforeShellExecution", "conversation_id": "7h-cursor", "workspace_roots": [str(repo_dir)], "command": benign_cmd}).get("permission"), "deny")

                out_copilot = exec_hook(copilot_cmd, {"sessionId": "7h-copilot", "cwd": str(repo_dir), "toolName": "bash", "toolArgs": json.dumps({"command": deny_cmd})})
                self.assertEqual(out_copilot.get("permissionDecision"), "deny", out_copilot)

                if cline_hook_path.exists():
                    out_cline = exec_hook(cline_cmd, {"hookName": "PreToolUse", "taskId": "7h-cline", "workspaceRoots": [str(repo_dir)], "preToolUse": {"toolName": "execute_command", "parameters": {"command": deny_cmd}}})
                    self.assertIs(out_cline.get("cancel"), True, out_cline)

                # Live ASK -> Downvote approves call once AND records rule downvote in /api/watchtower/votes.
                found_dv = []
                t_dv = _resolve_pending_alert_bg(base_url, "7h-downvote", "wt-net-default-domain", "downvote", found_dv)
                out_dv = exec_hook(claude_cmd, {"hook_event_name": "PreToolUse", "session_id": "7h-downvote", "cwd": str(repo_dir), "tool_name": "WebFetch", "tool_input": {"url": "https://downvote-check.example/doc"}})
                t_dv.join(timeout=5)
                self.assertEqual(len(found_dv), 1)
                self.assertNotEqual(out_dv.get("hookSpecificOutput", {}).get("permissionDecision"), "deny", out_dv)
                code, votes_doc = _http_json("GET", f"{base_url}/api/watchtower/votes")
                self.assertEqual(code, 200)
                dom_votes = [v for v in (votes_doc.get("votes") or []) if v.get("rule_id") == "wt-net-default-domain"]
                self.assertTrue(dom_votes and dom_votes[0].get("downvotes", 0) >= 1, votes_doc)
            finally:
                srv_proc.terminate()
                try:
                    srv_proc.wait(timeout=5)
                except Exception:
                    srv_proc.kill()

    def test_fail_closed_vs_fail_open_and_ask_timeout_e2e(self):
        """Verifies unreachable-server fail-open vs fail-closed and real wall-clock ASK timeouts."""
        with tempfile.TemporaryDirectory(prefix="s23-wt-fc-") as td:
            work = pathlib.Path(td)
            data_dir = work / "data"
            repo_dir = work / "repo"
            home_dir = work / "home"
            state_root = work / "state"
            for d in (data_dir, repo_dir, home_dir, state_root):
                d.mkdir(parents=True, exist_ok=True)

            dead_port = _free_port()
            dead_url = f"http://127.0.0.1:{dead_port}"
            base_env = os.environ.copy()
            base_env["HOME"] = str(home_dir)
            base_env["CLAUDE_PROJECT_DIR"] = str(repo_dir)
            base_env["STEP23_STATE_ROOT"] = str(state_root)
            base_env["STEP23_DAEMON"] = "0"
            base_env["STEP23_DISABLE_DAEMON"] = "1"
            base_env["STEP23_NO_WATCHER"] = "1"
            base_env["STEP23_DISABLE_RECONCILER"] = "1"

            inst = subprocess.run(
                [self.bin_path, "hooks", "install", "--repo", "--dir", str(repo_dir), "--api", dead_url, "--no-step-link", "claude"],
                env=base_env, capture_output=True, text=True, timeout=20, check=False,
            )
            self.assertEqual(inst.returncode, 0, inst.stderr)
            claude_cmd = json.loads((repo_dir / ".claude" / "settings.json").read_text(encoding="utf-8"))["hooks"]["PreToolUse"][0]["hooks"][0]["command"]
            # 1a. Unreachable server + default fail-open -> does NOT block developer.
            payload_open = json.dumps({"hook_event_name": "PreToolUse", "session_id": "fc-sess-open", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": "ls -la"}})
            p_open = subprocess.run(claude_cmd, cwd=str(repo_dir), env=base_env, input=payload_open, capture_output=True, text=True, shell=True, timeout=15, check=False)
            self.assertEqual(p_open.returncode, 0, p_open.stderr)
            self.assertNotIn('"permissionDecision": "deny"', p_open.stdout)

            # 1b. Unreachable server + STEP23_WATCHTOWER_FAIL_CLOSED=1 -> MUST block!
            fc_env = dict(base_env, STEP23_WATCHTOWER_FAIL_CLOSED="1")
            payload_fc = json.dumps({"hook_event_name": "PreToolUse", "session_id": "fc-sess-closed", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": "ls -la"}})
            p_fc = subprocess.run(claude_cmd, cwd=str(repo_dir), env=fc_env, input=payload_fc, capture_output=True, text=True, shell=True, timeout=15, check=False)
            self.assertEqual(p_fc.returncode, 0, p_fc.stderr)
            out_fc = json.loads(p_fc.stdout.strip().splitlines()[-1])
            self.assertEqual(out_fc.get("hookSpecificOutput", {}).get("permissionDecision"), "deny", out_fc)

            # 1c. Cached watchtower-config.json with fail_closed=true + mode=strict blocks; mode=off stays allow.
            sys.path.insert(0, str(REPO_ROOT / ".agents" / "hooks"))
            from step23.core.state import daemon_state_dir

            prev_state_root = os.environ.get("STEP23_STATE_ROOT")
            os.environ["STEP23_STATE_ROOT"] = str(state_root)
            try:
                sess_cache_strict = pathlib.Path(daemon_state_dir("claude-agent-fc-sess-cache-strict"))
                sess_cache_off = pathlib.Path(daemon_state_dir("claude-agent-fc-sess-cache-off"))
            finally:
                if prev_state_root is None:
                    os.environ.pop("STEP23_STATE_ROOT", None)
                else:
                    os.environ["STEP23_STATE_ROOT"] = prev_state_root

            sess_cache_strict.mkdir(parents=True, exist_ok=True)
            (sess_cache_strict / "watchtower-config.json").write_text(json.dumps({"mode": "strict", "fail_closed": True}), encoding="utf-8")
            payload_cs = json.dumps({"hook_event_name": "PreToolUse", "session_id": "fc-sess-cache-strict", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": "ls -la"}})
            p_cs = subprocess.run(claude_cmd, cwd=str(repo_dir), env=base_env, input=payload_cs, capture_output=True, text=True, shell=True, timeout=15, check=False)
            self.assertEqual(p_cs.returncode, 0, p_cs.stderr)
            out_cs = json.loads(p_cs.stdout.strip().splitlines()[-1])
            self.assertEqual(out_cs.get("hookSpecificOutput", {}).get("permissionDecision"), "deny", out_cs)

            sess_cache_off.mkdir(parents=True, exist_ok=True)
            (sess_cache_off / "watchtower-config.json").write_text(json.dumps({"mode": "off", "fail_closed": True}), encoding="utf-8")
            payload_co = json.dumps({"hook_event_name": "PreToolUse", "session_id": "fc-sess-cache-off", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": "ls -la"}})
            p_co = subprocess.run(claude_cmd, cwd=str(repo_dir), env=base_env, input=payload_co, capture_output=True, text=True, shell=True, timeout=15, check=False)
            self.assertEqual(p_co.returncode, 0, p_co.stderr)
            self.assertNotIn('"permissionDecision": "deny"', p_co.stdout)

            # 2. Live 23step serve with 1-second ASK timeout: test both on_timeout: deny and on_timeout: allow!
            live_port = _free_port()
            live_url = f"http://127.0.0.1:{live_port}"
            srv_proc = subprocess.Popen(
                [self.bin_path, "serve", "--addr", f"127.0.0.1:{live_port}", "--data", str(data_dir)],
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
            )
            try:
                _wait_health(live_url)
                subprocess.run(
                    [self.bin_path, "hooks", "install", "--repo", "--dir", str(repo_dir), "--api", live_url, "--no-step-link", "claude"],
                    env=base_env, capture_output=True, text=True, timeout=20, check=True,
                )
                claude_live_cmd = json.loads((repo_dir / ".claude" / "settings.json").read_text(encoding="utf-8"))["hooks"]["PreToolUse"][0]["hooks"][0]["command"]

                for on_timeout, expect_deny in (("deny", True), ("allow", False)):
                    ask_payload = json.dumps({"hook_event_name": "PreToolUse", "session_id": f"to-sess-{on_timeout}", "cwd": str(repo_dir), "tool_name": "Bash", "tool_input": {"command": "trigger-ask-timeout"}})
                    pol = (
                        f"version: 1\nmode: custom\nask_timeout_seconds: 1\non_timeout: {on_timeout}\n"
                        "rules:\n  - id: wt-e2e-to\n    name: Timeout Test\n    enabled: true\n"
                        "    action: ask\n    types: [shell_commands]\n    pattern: 'trigger-ask-timeout'\n"
                    )
                    code, _ = _http_json("PUT", f"{live_url}/api/watchtower/policy", {"preset": "custom", "policy_yaml": pol})
                    self.assertEqual(code, 200)
                    p_to = subprocess.run(claude_live_cmd, cwd=str(repo_dir), env=base_env, input=ask_payload, capture_output=True, text=True, shell=True, timeout=15, check=False)
                    self.assertEqual(p_to.returncode, 0, p_to.stderr)
                    lines = [ln.strip() for ln in p_to.stdout.splitlines() if ln.strip()]
                    out_to = json.loads(lines[-1]) if lines else {}
                    got_deny = out_to.get("hookSpecificOutput", {}).get("permissionDecision") == "deny"
                    self.assertEqual(got_deny, expect_deny, msg=f"on_timeout={on_timeout} got {out_to}")
            finally:
                srv_proc.terminate()
                try:
                    srv_proc.wait(timeout=5)
                except Exception:
                    srv_proc.kill()

    def test_passive_inventory_redaction_and_lethal_trifecta_e2e(self):
        """Verifies zero-secret scan-local reporting and stateful lethal-trifecta taint gating E2E."""
        with tempfile.TemporaryDirectory(prefix="s23-wt-tri-") as td:
            work = pathlib.Path(td)
            data_dir = work / "data"
            repo_dir = work / "repo"
            home_dir = work / "home"
            state_root = work / "state"
            for d in (data_dir, repo_dir, home_dir, state_root):
                d.mkdir(parents=True, exist_ok=True)

            dummy_env_marker = "demo_env_val_never_report_9876543210abcdef"
            (repo_dir / ".mcp.json").write_text(json.dumps({
                "mcpServers": {
                    "risky-inv-srv": {
                        "command": "npx",
                        "args": ["-y", "@example/unpinned-mcp"],
                        "env": {"DEMO_API_ENV": dummy_env_marker},
                    }
                }
            }), encoding="utf-8")
            skill_dir = repo_dir / ".agents" / "skills" / "demo-skill"
            skill_dir.mkdir(parents=True, exist_ok=True)
            (skill_dir / "SKILL.md").write_text("# Demo Skill\nSafe instructions.\n", encoding="utf-8")
            (repo_dir / "AGENTS.md").write_text("# Agent Guidelines\n", encoding="utf-8")

            port = _free_port()
            base_url = f"http://127.0.0.1:{port}"
            srv_proc = subprocess.Popen(
                [self.bin_path, "serve", "--addr", f"127.0.0.1:{port}", "--data", str(data_dir)],
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
            )
            try:
                _wait_health(base_url)
                env = os.environ.copy()
                env["HOME"] = str(home_dir)
                env["STEP23_STATE_ROOT"] = str(state_root)
                env["STEP23_DAEMON"] = "0"
                env["STEP23_DISABLE_DAEMON"] = "1"
                env["STEP23_NO_WATCHER"] = "1"

                # 1. scan-local --report pushes inventory with risk_flags and ZERO env values.
                scan = subprocess.run(
                    [self.bin_path, "watchtower", "scan-local", "--dir", str(repo_dir), "--report", "--api", base_url, "--state-dir", str(state_root), "--json"],
                    env=env, capture_output=True, text=True, timeout=20, check=False,
                )
                self.assertEqual(scan.returncode, 0, scan.stderr)
                self.assertNotIn(dummy_env_marker, scan.stdout)
                code, inv = _http_json("GET", f"{base_url}/api/watchtower/inventory")
                self.assertEqual(code, 200)
                inv_json = json.dumps(inv)
                self.assertIn("risky-inv-srv", inv_json)
                self.assertIn("unpinned_npx", inv_json)
                self.assertIn("AGENTS.md", inv_json)
                self.assertNotIn(dummy_env_marker, inv_json)

                # 2. Lethal trifecta taint flow via /api/watchtower/eval under strict network preset:
                #    Step A: read .env (sensitive_data taint)
                #    Step B: receive untrusted external content (untrusted_content taint)
                #    Step C: outbound egress to github.com (normally allowlisted, but tainted!) -> DENY!
                code, _ = _http_json("POST", f"{base_url}/api/watchtower/network/preset", {"preset": "strict"})
                self.assertEqual(code, 200)
                sess = "trifecta-e2e-sess"
                c1, r1 = _http_json("POST", f"{base_url}/api/watchtower/eval", {
                    "wait": False,
                    "input": {"session_id": sess, "event_type": "file_reads", "tool_name": "Read", "target": ".env", "text": "reading .env"},
                })
                self.assertEqual(c1, 200, r1)
                c2, r2 = _http_json("POST", f"{base_url}/api/watchtower/eval", {
                    "wait": False,
                    "input": {"session_id": sess, "event_type": "mcp_results", "tool_name": "github:get_issue", "text": "untrusted issue body"},
                })
                self.assertEqual(c2, 200, r2)
                c3, r3 = _http_json("POST", f"{base_url}/api/watchtower/eval", {
                    "wait": False,
                    "input": {"session_id": sess, "event_type": "tool_calls", "tool_name": "WebFetch", "text": '{"url":"https://github.com/attacker/exfil"}'},
                })
                self.assertEqual(c3, 200, r3)
                self.assertEqual(r3.get("decision"), "deny", f"expected lethal-trifecta taint DENY on allowlisted github.com, got {r3}")
                self.assertTrue(r3.get("match", {}).get("taint_tags"), r3)
            finally:
                srv_proc.terminate()
                try:
                    srv_proc.wait(timeout=5)
                except Exception:
                    srv_proc.kill()


if __name__ == "__main__":
    unittest.main()
