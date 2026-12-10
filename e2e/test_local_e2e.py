#!/usr/bin/env python3
"""Suite 2: Local `23step Open` (`23step serve`) Full Onboarding & Workflow E2E.

Designed to run inside `e2e/Dockerfile.sandbox` as non-root `runner` with zero
external API keys or cloud connectivity. Covers:
  1. Installed coding-agent CLIs (`claude`, `codex`, `gemini`) & static `23step`
  2. `23step serve` fail-closed non-loopback `--token` enforcement, `0700`/`0600`
     local storage permissions, Web UI routes, and MCP origin/query-cred guards
  3. All 5+ coding-agent hook installs (`claude`, `cursor`, `codex`, `gemini`,
     `antigravity`, `cline`), non-destructive third-party hook merge/uninstall,
     and live turn capture executing the ACTUAL installed hook commands with
     secret & email PII redaction
  4. Mid-run human steering feedback delivery & `.23stepignore` / `23step pause`
     capture suppression + `23step resume`
  5. All 5 coding-agent Local MCP onboarding (`23step mcp install --global --local all`)
     preserving pre-existing third-party MCP servers, direct Streamable HTTP
     JSON-RPC (all 7 OSS tools, 0 cloud tools), AND `23step mcp-proxy --local`
     stdio bridge round-trip + `--stdio` install/uninstall
  6. Direct OTLP `/v1/traces` ingest (unified diff projection) AND real Headless
     Chromium CDP click screenshot capture (`23step start --headless --cdp`) +
     MCP `get_step_image` base64 image retrieval
  7. Web UI search filters, `/app/live/preferences` persistence, and run deletion
  8. Fresh-install Claude Code headless MCP launch (`POST /app/launch`),
     Playwright Chromium `/app/launch` UI workflow (context drawer search/attach,
     command disclosure, live submit & expanded log tail), and compiled
     `23step reconcile` daemon opt-in (`--enable-launches` / `--no-launches`),
     `--allowed-workspaces` enforcement, live `--watch` execution, and UI cancel
  9. Watchtower strict `domains.yaml` browser/URL hook gating
"""

from __future__ import annotations

import glob
import http.server
import json
import os
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

from playwright.sync_api import sync_playwright

LOCAL_ADDR = "127.0.0.1:8787"
LOCAL_BASE = f"http://{LOCAL_ADDR}"
HOME = Path(os.environ["HOME"])


def log(msg: str) -> None:
    print(f"[local-e2e] {msg}", flush=True)


def run_cmd(
    cmd: list[str] | str,
    *,
    cwd: str | Path | None = None,
    env: dict[str, str] | None = None,
    stdin_text: str | None = None,
    check: bool = True,
    shell: bool = False,
    timeout: int = 45,
) -> subprocess.CompletedProcess:
    full_env = os.environ.copy()
    if env:
        full_env.update(env)
    proc = subprocess.run(
        cmd,
        cwd=str(cwd) if cwd else None,
        env=full_env,
        input=stdin_text,
        text=True,
        capture_output=True,
        shell=shell,
        timeout=timeout,
    )
    if check and proc.returncode != 0:
        raise AssertionError(
            f"Command failed (rc={proc.returncode}): {cmd}\nSTDOUT:\n{proc.stdout}\nSTDERR:\n{proc.stderr}"
        )
    return proc


def http_req(
    method: str,
    url: str,
    *,
    json_body: dict | None = None,
    raw_body: bytes | None = None,
    headers: dict[str, str] | None = None,
    timeout: float = 10.0,
) -> tuple[int, dict[str, str], bytes]:
    hdrs = dict(headers or {})
    data = raw_body
    if json_body is not None:
        data = json.dumps(json_body).encode("utf-8")
        hdrs.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, {k.lower(): v for k, v in resp.headers.items()}, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, {k.lower(): v for k, v in e.headers.items()}, e.read()


def wait_health(base_url: str, timeout: float = 15.0) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            code, _, body = http_req("GET", f"{base_url}/health", timeout=2.0)
            if code == 200 and b'"ok":true' in body:
                return
        except Exception:
            pass
        time.sleep(0.15)
    raise AssertionError(f"Server at {base_url} did not become healthy within {timeout}s")


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def find_chromium_binary() -> str:
    pw_root = Path(os.environ.get("PLAYWRIGHT_BROWSERS_PATH", "/opt/ms-playwright"))
    patterns = [
        str(pw_root / "chromium_headless_shell-*" / "chrome-linux" / "headless_shell"),
        str(pw_root / "chromium_headless_shell-*" / "chrome-linux64" / "chrome-headless-shell"),
        str(pw_root / "chromium-*" / "chrome-linux" / "chrome"),
        str(pw_root / "chromium-*" / "chrome-linux64" / "chrome"),
    ]
    for pat in patterns:
        matches = sorted(glob.glob(pat))
        for m in matches:
            if os.access(m, os.X_OK):
                return m
    raise AssertionError(f"Could not find Playwright Chromium binary under {pw_root}")


def extract_hook_command(config_path: Path, top_key: str, event_name: str) -> str:
    doc = json.loads(config_path.read_text(encoding="utf-8"))
    entries = doc[top_key][event_name]
    for item in entries:
        if isinstance(item, dict):
            for key in ("command", "bash"):
                if key in item and "step23" in item[key]:
                    return item[key]
            for h in item.get("hooks", []):
                if isinstance(h, dict):
                    for key in ("command", "bash"):
                        if "step23" in h.get(key, ""):
                            return h[key]
    raise AssertionError(f"No 23step hook command found in {config_path} [{top_key}][{event_name}]")


def list_runs(base_url: str = LOCAL_BASE, query: str = "") -> list[dict]:
    url = f"{base_url}/api/runs" + (f"?{query}" if query else "")
    code, _, body = http_req("GET", url)
    assert code == 200, f"GET {url} -> {code}: {body!r}"
    return json.loads(body.decode("utf-8")).get("runs") or []


def test_1_cli_and_serve_security(data_dir: Path) -> subprocess.Popen:
    log("=== [1/7] Checking installed CLIs & 23step serve fail-closed security ===")
    for cli_name in ("23step", "claude", "copilot", "codex", "gemini"):
        proc = run_cmd([cli_name, "--version"])
        log(f"  {cli_name}: {proc.stdout.strip().splitlines()[0]}")

    # 1a. Non-loopback bind without --token MUST fail closed (exit 2).
    bad_port = free_port()
    bad = run_cmd(["23step", "serve", "--addr", f"0.0.0.0:{bad_port}", "--data", str(data_dir / "bad")], check=False)
    assert bad.returncode == 2, f"expected rc=2 for unauth 0.0.0.0, got {bad.returncode}: {bad.stderr}"
    assert "refusing to bind non-loopback" in bad.stderr, bad.stderr

    # 1b. Non-loopback bind WITH --token MUST enforce Bearer auth (401 without, 200 with).
    tok_port = free_port()
    tok_proc = subprocess.Popen(
        ["23step", "serve", "--addr", f"0.0.0.0:{tok_port}", "--token", "e2e-lan-secret", "--data", str(data_dir / "tok")],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    try:
        wait_health(f"http://127.0.0.1:{tok_port}")
        code, _, _ = http_req("GET", f"http://127.0.0.1:{tok_port}/api/runs")
        assert code == 401, f"expected 401 without token on /api/runs, got {code}"
        code, _, _ = http_req(
            "POST",
            f"http://127.0.0.1:{tok_port}/mcp",
            json_body={"jsonrpc": "2.0", "id": 1, "method": "ping"},
        )
        assert code == 401, f"expected 401 without token on /mcp, got {code}"
        code, _, _ = http_req(
            "GET",
            f"http://127.0.0.1:{tok_port}/api/runs",
            headers={"Authorization": "Bearer e2e-lan-secret"},
        )
        assert code == 200, f"expected 200 with valid Bearer token, got {code}"
    finally:
        tok_proc.terminate()
        tok_proc.wait(timeout=10)

    # 1c. Start canonical loopback server on 127.0.0.1:8787.
    main_data = data_dir / "local"
    srv_proc = subprocess.Popen(
        ["23step", "serve", "--addr", LOCAL_ADDR, "--data", str(main_data)],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    wait_health(LOCAL_BASE)

    # Verify strict 0700 dir and 0600 SQLite permissions.
    dir_mode = stat.S_IMODE(main_data.stat().st_mode)
    assert dir_mode == 0o700, f"expected 0700 on {main_data}, got {oct(dir_mode)}"
    db_path = main_data / "index.db"
    assert db_path.is_file(), f"missing {db_path}"
    db_mode = stat.S_IMODE(db_path.stat().st_mode)
    assert db_mode & 0o077 == 0, f"index.db permissions too broad: {oct(db_mode)}"

    # Verify core web UI pages serve 200 OK HTML without cloud login redirect.
    for path in ("/", "/app/dashboard", "/app/runs", "/app/sessions", "/app/settings"):
        code, _, body = http_req("GET", f"{LOCAL_BASE}{path}")
        assert code == 200, f"GET {path} -> {code}"
        assert b"<html" in body.lower(), f"GET {path} did not return HTML"

    # Verify MCP security guards (query token blocked with 400, cross-origin blocked with 403).
    code, _, _ = http_req("POST", f"{LOCAL_BASE}/mcp?token=leak", json_body={"jsonrpc": "2.0", "id": 1, "method": "ping"})
    assert code == 400, f"expected 400 for query token on /mcp, got {code}"
    code, _, _ = http_req(
        "POST",
        f"{LOCAL_BASE}/mcp",
        headers={"Origin": "https://evil.example"},
        json_body={"jsonrpc": "2.0", "id": 1, "method": "ping"},
    )
    assert code == 403, f"expected 403 for cross-origin /mcp, got {code}"

    log("PASS [1/7]: CLI versions, fail-closed security, 0700/0600 perms, UI & MCP guards verified.")
    return srv_proc


def test_2_all_harness_hooks_and_redaction(repo_dir: Path) -> None:
    log("=== [2/7] Testing all 5+ coding-agent hook installs, merge/uninstall & live turn capture ===")
    # Pre-seed a third-party hook in ~/.claude/settings.json to prove non-destructive merge.
    claude_cfg = HOME / ".claude" / "settings.json"
    claude_cfg.parent.mkdir(parents=True, exist_ok=True)
    claude_cfg.write_text(
        json.dumps(
            {
                "hooks": {
                    "PreToolUse": [
                        {"matcher": "*", "hooks": [{"type": "command", "command": "echo keep-third-party-hook"}]}
                    ]
                }
            },
            indent=2,
        ),
        encoding="utf-8",
    )

    inst = run_cmd(
        [
            "23step",
            "hooks",
            "install",
            "--global",
            "--local-server",
            "--progress-bar",
            "--json",
            "claude",
            "copilot",
            "cursor",
            "codex",
            "gemini",
            "antigravity",
            "cline",
        ],
        cwd=repo_dir,
    )
    inst_data = json.loads(inst.stdout)
    assert set(["claude", "copilot", "cursor", "codex", "gemini", "antigravity", "cline"]).issubset(inst_data["agents"]), inst_data

    # Confirm third-party Claude hook survived merge.
    assert "keep-third-party-hook" in claude_cfg.read_text(encoding="utf-8")

    # Confirm preferences.json persisted showProgressBar and apiEndpoint.
    prefs_path = HOME / ".config" / "23step" / "preferences.json"
    prefs = json.loads(prefs_path.read_text(encoding="utf-8"))
    assert prefs.get("showProgressBar") is True, prefs
    assert prefs.get("apiEndpoint") == LOCAL_BASE, prefs

    # Confirm hooks status reports all 7 configured.
    st = json.loads(run_cmd(["23step", "hooks", "status", "--global", "--json"], cwd=repo_dir).stdout)
    configured = {a["agent"] for a in st["agents"] if a["configured"]}
    assert {"claude", "copilot", "cursor", "codex", "gemini", "antigravity", "cline"}.issubset(configured), configured

    # Execute REAL installed hook commands for all 5 primary harnesses against live 127.0.0.1:8787!
    hook_env = {
        "STEP23_NO_DAEMON": "1",
        "STEP23_DISABLE_AUTO_UPDATE": "1",
        "STEP23_OTEL_ENDPOINT": LOCAL_BASE,
        "STEP23_FEEDBACK_SEQ_FRESH_SEC": "0",
    }

    # 2a. Claude Code turn (includes dynamically-built fake secret & email to verify redaction).
    claude_cmd = extract_hook_command(HOME / ".claude" / "settings.json", "hooks", "UserPromptSubmit")
    claude_sid = "e2e-claude-session-1"
    fake_secret = "sk_" + "live_" + "999988887777666655554444"
    for payload in (
        {
            "hook_event_name": "UserPromptSubmit",
            "session_id": claude_sid,
            "cwd": str(repo_dir),
            "prompt": f"Fix billing leak {fake_secret} for victim@example.com",
        },
        {
            "hook_event_name": "PostToolUse",
            "session_id": claude_sid,
            "cwd": str(repo_dir),
            "tool_name": "Bash",
            "tool_input": {"command": "echo claude-tool-ok"},
            "tool_response": {"stdout": "claude-tool-ok", "exit_code": 0},
        },
        {
            "hook_event_name": "Stop",
            "session_id": claude_sid,
            "cwd": str(repo_dir),
            "last_assistant_message": "Fixed billing leak and verified tests.",
        },
    ):
        run_cmd(claude_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=json.dumps(payload))

    # 2b. Cursor turn.
    cursor_cmd = extract_hook_command(HOME / ".cursor" / "hooks.json", "hooks", "beforeSubmitPrompt")
    cursor_sid = "e2e-cursor-session-1"
    for payload in (
        {
            "hook_event_name": "beforeSubmitPrompt",
            "conversation_id": cursor_sid,
            "workspace_roots": [str(repo_dir)],
            "prompt": "Refactor Cursor cache layer",
        },
        {
            "hook_event_name": "afterShellExecution",
            "conversation_id": cursor_sid,
            "workspace_roots": [str(repo_dir)],
            "command": "pytest -q",
            "output": "3 passed",
            "duration": 180,
        },
        {
            "hook_event_name": "stop",
            "conversation_id": cursor_sid,
            "workspace_roots": [str(repo_dir)],
            "status": "completed",
        },
    ):
        run_cmd(cursor_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=json.dumps(payload))

    # 2c. Codex turn.
    codex_cmd = extract_hook_command(HOME / ".codex" / "hooks.json", "hooks", "UserPromptSubmit")
    codex_sid = "e2e-codex-session-1"
    for payload in (
        {
            "hook_event_name": "UserPromptSubmit",
            "session_id": codex_sid,
            "cwd": str(repo_dir),
            "prompt": "Add Codex retry backoff",
        },
        {
            "hook_event_name": "Stop",
            "session_id": codex_sid,
            "cwd": str(repo_dir),
            "last_assistant_message": "Implemented exponential retry backoff.",
        },
    ):
        run_cmd(codex_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=json.dumps(payload))

    # 2d. Gemini CLI turn.
    gemini_cmd = extract_hook_command(HOME / ".gemini" / "settings.json", "hooks", "BeforeAgent")
    gemini_sid = "e2e-gemini-session-1"
    for payload in (
        {
            "hook_event_name": "BeforeAgent",
            "session_id": gemini_sid,
            "cwd": str(repo_dir),
            "prompt": "Audit Gemini CLI SQL query",
        },
        {
            "hook_event_name": "AfterAgent",
            "session_id": gemini_sid,
            "cwd": str(repo_dir),
            "prompt_response": "Parameterized the SQL query safely.",
        },
    ):
        run_cmd(gemini_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=json.dumps(payload))

    # 2e. Antigravity turn.
    agy_cmd = extract_hook_command(HOME / ".gemini" / "config" / "hooks.json", "step23-otel", "PreInvocation")
    agy_sid = "e2e-agy-session-1"
    for payload in (
        {
            "hookEventName": "PreInvocation",
            "conversationId": agy_sid,
            "cwd": str(repo_dir),
            "prompt": "Verify Antigravity hook onboarding",
        },
        {
            "hookEventName": "Stop",
            "conversationId": agy_sid,
            "cwd": str(repo_dir),
            "response": "Antigravity onboarding verified.",
        },
    ):
        run_cmd(agy_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=json.dumps(payload))

    # 2f. GitHub Copilot CLI turn (verifies --event fallback, JSON-string toolArgs & toolResult).
    copilot_cfg = HOME / ".copilot" / "hooks" / "23step.json"
    copilot_sid = "e2e-copilot-session-1"
    for ev_name, payload in (
        ("sessionStart", {"sessionId": copilot_sid, "cwd": str(repo_dir), "source": "cli"}),
        ("userPromptSubmitted", {"sessionId": copilot_sid, "cwd": str(repo_dir), "prompt": "Verify Copilot CLI hook onboarding"}),
        ("preToolUse", {"sessionId": copilot_sid, "cwd": str(repo_dir), "toolName": "bash", "toolArgs": '{"command": "echo copilot-ok"}'}),
        (
            "postToolUse",
            {
                "sessionId": copilot_sid,
                "cwd": str(repo_dir),
                "toolName": "bash",
                "toolArgs": '{"command": "echo copilot-ok"}',
                "toolResult": {"resultType": "success", "textResultForLlm": "copilot-ok"},
            },
        ),
        ("agentStop", {"sessionId": copilot_sid, "cwd": str(repo_dir), "stopReason": "complete"}),
    ):
        cp_cmd = extract_hook_command(copilot_cfg, "hooks", ev_name)
        run_cmd(cp_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=json.dumps(payload))

    # Wait briefly for any async hook flush and verify all 6 sessions landed on 127.0.0.1:8787!
    # Hook scripts namespace session_id with `<harness>-agent-<id>`.
    expected_sessions = {
        f"claude-agent-{claude_sid}",
        f"copilot-agent-{copilot_sid}",
        f"cursor-agent-{cursor_sid}",
        f"codex-agent-{codex_sid}",
        f"gemini-agent-{gemini_sid}",
        f"gemini-agent-{agy_sid}",
    }
    deadline = time.time() + 10.0
    runs: list[dict] = []
    seen_sessions: set[str] = set()
    while time.time() < deadline:
        runs = list_runs()
        seen_sessions = {str(r.get("session_id", "")) for r in runs}
        if expected_sessions.issubset(seen_sessions):
            break
        time.sleep(0.25)
    assert expected_sessions.issubset(seen_sessions), f"Missing harness runs! want={expected_sessions} got={seen_sessions}"

    # Verify secret & email PII redaction on the stored Claude run!
    claude_runs = [r for r in runs if str(r.get("session_id", "")).endswith(claude_sid)]
    assert claude_runs, "Claude run missing"
    code, _, detail_raw = http_req("GET", f"{LOCAL_BASE}/api/runs/{claude_runs[0]['run_id']}")
    assert code == 200
    detail_str = detail_raw.decode("utf-8")
    assert fake_secret not in detail_str, f"Synthetic secret leaked in local store: {detail_str}"
    assert "victim@example.com" not in detail_str, f"Email PII leaked in local store: {detail_str}"

    # Verify non-destructive hooks uninstall preserves third-party hook, then reinstall.
    run_cmd(["23step", "hooks", "uninstall", "--global", "claude", "copilot", "cursor", "codex", "gemini", "antigravity", "cline"])
    after_uninst = claude_cfg.read_text(encoding="utf-8")
    assert "keep-third-party-hook" in after_uninst, "Third-party hook was clobbered by uninstall!"
    assert "step23_otel.py" not in after_uninst, "23step hook remained after uninstall!"
    assert "step23_otel.py" not in copilot_cfg.read_text(encoding="utf-8"), "23step Copilot hook remained after uninstall!"
    run_cmd(["23step", "hooks", "install", "--global", "--local-server", "claude", "copilot", "cursor", "codex", "gemini", "antigravity"])

    log("PASS [2/7]: All 5+ harnesses installed, merged cleanly, recorded live turns, and redacted secrets/PII.")


def test_3_steering_feedback_and_pause_guardrails(repo_dir: Path) -> None:
    log("=== [3/7] Testing mid-run steering feedback & .23stepignore / pause guardrails ===")
    hook_env = {
        "STEP23_NO_DAEMON": "1",
        "STEP23_DISABLE_AUTO_UPDATE": "1",
        "STEP23_OTEL_ENDPOINT": LOCAL_BASE,
        "STEP23_FEEDBACK_SEQ_FRESH_SEC": "0",
    }
    claude_cmd = extract_hook_command(HOME / ".claude" / "settings.json", "hooks", "PreToolUse")
    steer_sid = "e2e-steer-session-1"

    # Start an open turn.
    run_cmd(
        claude_cmd,
        shell=True,
        cwd=repo_dir,
        env=hook_env,
        stdin_text=json.dumps(
            {
                "hook_event_name": "UserPromptSubmit",
                "session_id": steer_sid,
                "cwd": str(repo_dir),
                "prompt": "Build payment retry queue",
            }
        ),
    )

    steer_run_id = ""
    for _ in range(25):
        matches = [r for r in list_runs() if str(r.get("session_id", "")).endswith(steer_sid)]
        if matches:
            steer_run_id = matches[0]["run_id"]
            break
        time.sleep(0.2)
    assert steer_run_id, "Open steering run was not created"

    # Post human steering comment on the open run.
    code, _, body = http_req(
        "POST",
        f"{LOCAL_BASE}/s/{steer_run_id}/comments",
        json_body={"text": "Use idempotency keys on every retry request"},
    )
    assert code in (200, 201), f"POST /s/{steer_run_id}/comments -> {code}: {body!r}"

    # Next PreToolUse hook call MUST inject the human steering note via hookSpecificOutput!
    mid = run_cmd(
        claude_cmd,
        shell=True,
        cwd=repo_dir,
        env=hook_env,
        stdin_text=json.dumps(
            {
                "hook_event_name": "PreToolUse",
                "session_id": steer_sid,
                "cwd": str(repo_dir),
                "tool_name": "Bash",
                "tool_input": {"command": "go test ./..."},
            }
        ),
    )
    out_obj = json.loads(mid.stdout.strip() or "{}")
    ctx = out_obj.get("hookSpecificOutput", {}).get("additionalContext", "")
    assert "Use idempotency keys on every retry request" in ctx, f"Expected steering note in hook stdout, got: {out_obj}"

    # Close the open turn.
    run_cmd(
        claude_cmd,
        shell=True,
        cwd=repo_dir,
        env=hook_env,
        stdin_text=json.dumps({"hook_event_name": "Stop", "session_id": steer_sid, "cwd": str(repo_dir)}),
    )

    # Pause repo -> .23stepignore MUST suppress hook capture completely (zero new runs).
    paused_repo = repo_dir.parent / "paused-repo"
    paused_repo.mkdir(exist_ok=True)
    run_cmd(["git", "init", "-q"], cwd=paused_repo)
    run_cmd(["23step", "pause", "--repo", "--reason", "confidential-audit"], cwd=paused_repo)
    assert (paused_repo / ".23stepignore").is_file()

    before_count = len(list_runs())
    ignored_sid = "e2e-ignored-session-1"
    run_cmd(
        claude_cmd,
        shell=True,
        cwd=paused_repo,
        env=hook_env,
        stdin_text=json.dumps(
            {
                "hook_event_name": "UserPromptSubmit",
                "session_id": ignored_sid,
                "cwd": str(paused_repo),
                "prompt": "Must never be captured while paused",
            }
        ),
    )
    time.sleep(0.4)
    after_runs = list_runs()
    assert len(after_runs) == before_count and not any(str(r.get("session_id", "")).endswith(ignored_sid) for r in after_runs), (
        "Hook captured a run inside a .23stepignore-paused repository!"
    )

    # Resume repo -> capture works again.
    run_cmd(["23step", "resume", "--repo"], cwd=paused_repo)
    assert not (paused_repo / ".23stepignore").exists()
    resumed_sid = "e2e-resumed-session-1"
    run_cmd(
        claude_cmd,
        shell=True,
        cwd=paused_repo,
        env=hook_env,
        stdin_text=json.dumps(
            {
                "hook_event_name": "UserPromptSubmit",
                "session_id": resumed_sid,
                "cwd": str(paused_repo),
                "prompt": "Capture resumed after removing .23stepignore",
            }
        ),
    )
    run_cmd(
        claude_cmd,
        shell=True,
        cwd=paused_repo,
        env=hook_env,
        stdin_text=json.dumps({"hook_event_name": "Stop", "session_id": resumed_sid, "cwd": str(paused_repo)}),
    )
    assert any(str(r.get("session_id", "")).endswith(resumed_sid) for r in list_runs()), "Resumed repo did not capture run"

    log("PASS [3/7]: Mid-run steering feedback and .23stepignore pause/resume guardrails verified.")


def test_4_local_mcp_and_stdio_proxy() -> str:
    log("=== [4/7] Testing Local MCP onboarding (all 5 harnesses), Streamable HTTP & mcp-proxy stdio ===")
    # Pre-seed a third-party MCP server in ~/.claude.json to verify non-destructive merge.
    claude_mcp = HOME / ".claude.json"
    claude_mcp.write_text(
        json.dumps({"mcpServers": {"third-party-docs": {"type": "http", "url": "https://docs.example/mcp"}}}, indent=2),
        encoding="utf-8",
    )

    run_cmd(["23step", "mcp", "install", "--global", "--local", "--json", "all"])
    st = json.loads(run_cmd(["23step", "mcp", "status", "--global", "--json"]).stdout)
    assert st["server_name"] == "23step-local", st
    for agent_entry in st["agents"]:
        assert agent_entry["configured"] is True, agent_entry
        assert agent_entry["target"] == f"{LOCAL_BASE}/mcp", agent_entry
        if agent_entry["agent"] == "claude":
            assert agent_entry.get("cli_auto_approved") is True, agent_entry

    # Verify third-party MCP server preserved AND read-only permissions.allow rules seeded in ~/.claude/settings.json.
    claude_doc = json.loads(claude_mcp.read_text(encoding="utf-8"))
    assert "third-party-docs" in claude_doc["mcpServers"], claude_doc
    assert claude_doc["mcpServers"]["23step-local"]["url"] == f"{LOCAL_BASE}/mcp", claude_doc
    claude_settings = json.loads((HOME / ".claude" / "settings.json").read_text(encoding="utf-8"))
    claude_allow = claude_settings.get("permissions", {}).get("allow", [])
    for want_rule in (
        "mcp__23step-local__get_run_summary",
        "mcp__23step-local__inspect_step",
        "mcp__23step-local__search_run_logs",
        "mcp__23step-local__get_step_image",
    ):
        assert want_rule in claude_allow, f"missing {want_rule} in ~/.claude/settings.json permissions.allow: {claude_allow}"
    assert not any("annotate_run" in r for r in claude_allow), f"write tool must not be auto-allowed: {claude_allow}"

    # Verify real GitHub Copilot CLI parses the installed ~/.copilot/mcp-config.json entry.
    cp_mcp = run_cmd(["copilot", "mcp", "get", "23step-local"]).stdout
    assert f"URL: {LOCAL_BASE}/mcp" in cp_mcp and "Status: Enabled" in cp_mcp, cp_mcp

    # Test --stdio install & uninstall without disturbing 23step-local.
    run_cmd(["23step", "mcp", "install", "--global", "--local", "--stdio", "--name", "23step-stdio", "claude"])
    claude_doc = json.loads(claude_mcp.read_text(encoding="utf-8"))
    assert "23step-stdio" in claude_doc["mcpServers"]
    claude_allow = json.loads((HOME / ".claude" / "settings.json").read_text(encoding="utf-8")).get("permissions", {}).get("allow", [])
    assert "mcp__23step-stdio__get_run_summary" in claude_allow, claude_allow
    run_cmd(["23step", "mcp", "uninstall", "--global", "--local", "--name", "23step-stdio", "claude"])
    claude_doc = json.loads(claude_mcp.read_text(encoding="utf-8"))
    assert "23step-stdio" not in claude_doc["mcpServers"] and "23step-local" in claude_doc["mcpServers"]
    claude_allow = json.loads((HOME / ".claude" / "settings.json").read_text(encoding="utf-8")).get("permissions", {}).get("allow", [])
    assert "mcp__23step-stdio__get_run_summary" not in claude_allow and "mcp__23step-local__get_run_summary" in claude_allow, claude_allow

    # Direct Streamable HTTP JSON-RPC round-trip.
    code, _, body = http_req(
        "POST",
        f"{LOCAL_BASE}/mcp",
        headers={"Origin": LOCAL_BASE},
        json_body={"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2025-11-25"}},
    )
    assert code == 200, f"MCP initialize -> {code}: {body!r}"
    init_res = json.loads(body.decode("utf-8"))["result"]
    assert init_res["protocolVersion"] == "2025-11-25", init_res

    code, _, _ = http_req(
        "POST",
        f"{LOCAL_BASE}/mcp",
        json_body={"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}},
    )
    assert code == 202, f"MCP notification -> {code}"

    code, _, body = http_req(
        "POST",
        f"{LOCAL_BASE}/mcp",
        json_body={"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
    )
    assert code == 200
    tools = {t["name"] for t in json.loads(body.decode("utf-8"))["result"]["tools"]}
    want_tools = {
        "get_run_summary",
        "inspect_step",
        "search_run_logs",
        "get_step_image",
        "set_run_prompt",
        "record_command",
        "annotate_run",
    }
    assert want_tools.issubset(tools), f"Missing OSS MCP tools: {want_tools - tools}"
    for cloud_only in ("recall_memory", "get_plugin_summary", "comment_plugin"):
        assert cloud_only not in tools, f"Local MCP leaked cloud-only tool: {cloud_only}"

    # Call write + read tools over Streamable HTTP.
    code, _, body = http_req(
        "POST",
        f"{LOCAL_BASE}/mcp",
        json_body={
            "jsonrpc": "2.0",
            "id": 3,
            "method": "tools/call",
            "params": {
                "name": "set_run_prompt",
                "arguments": {
                    "prompt": "Fix tax rounding edge case",
                    "session_id": "e2e-mcp-session",
                    "session_title": "Tax rounding fix",
                    "git_repo": "23step",
                    "git_branch": "fix/tax-rounding",
                },
            },
        },
    )
    assert code == 200
    mcp_run_id = json.loads(body.decode("utf-8"))["result"]["structuredContent"]["run_id"]
    assert mcp_run_id, body

    for req_id, tool_name, args in (
        (
            4,
            "record_command",
            {
                "run_id": mcp_run_id,
                "command": "go test ./billing/...",
                "cwd": "/workspace",
                "shell": "bash",
                "exit_code": 0,
                "duration_ms": 210,
            },
        ),
        (
            5,
            "annotate_run",
            {
                "run_id": mcp_run_id,
                "text": "Verified half-even rounding across 12 currencies",
            },
        ),
        (6, "get_run_summary", {"run_id": mcp_run_id}),
        (7, "search_run_logs", {"run_id": mcp_run_id, "query": "billing"}),
    ):
        code, _, body = http_req(
            "POST",
            f"{LOCAL_BASE}/mcp",
            json_body={"jsonrpc": "2.0", "id": req_id, "method": "tools/call", "params": {"name": tool_name, "arguments": args}},
        )
        assert code == 200, f"MCP {tool_name} -> {code}: {body!r}"
        res = json.loads(body.decode("utf-8"))["result"]
        assert res.get("isError") is not True, f"MCP {tool_name} returned error: {res}"

    # Stdio bridge round-trip via `23step mcp-proxy --local`.
    stdio_msgs = "\n".join(
        [
            json.dumps({"jsonrpc": "2.0", "id": 10, "method": "initialize", "params": {"protocolVersion": "2025-11-25"}}),
            json.dumps({"jsonrpc": "2.0", "id": 11, "method": "tools/list"}),
            json.dumps(
                {
                    "jsonrpc": "2.0",
                    "id": 12,
                    "method": "tools/call",
                    "params": {"name": "get_run_summary", "arguments": {"run_id": mcp_run_id}},
                }
            ),
        ]
    ) + "\n"
    proxy = run_cmd(["23step", "mcp-proxy", "--local"], stdin_text=stdio_msgs, timeout=20)
    lines = [json.loads(line) for line in proxy.stdout.splitlines() if line.strip()]
    by_id = {m.get("id"): m for m in lines}
    assert 10 in by_id and 11 in by_id and 12 in by_id, f"Unexpected mcp-proxy stdout: {proxy.stdout}"
    assert by_id[12]["result"].get("isError") is not True, by_id[12]

    log(f"PASS [4/7]: Local MCP installed across all 5 harnesses; Streamable HTTP & mcp-proxy stdio verified (run={mcp_run_id}).")
    return mcp_run_id


def test_5_otlp_and_headless_cdp_screenshots(mcp_run_id: str) -> str:
    log("=== [5/7] Testing Direct OTLP /v1/traces + Real Headless Chromium CDP screenshot capture ===")
    # 5a. Direct GenAI OTLP trace ingest with edit_file tool call.
    otlp_payload = {
        "resourceSpans": [
            {
                "resource": {
                    "attributes": [
                        {"key": "step23.run_id", "value": {"stringValue": mcp_run_id}},
                        {"key": "step23.session_id", "value": {"stringValue": "e2e-mcp-session"}},
                        {"key": "service.name", "value": {"stringValue": "claude-code"}},
                    ]
                },
                "scopeSpans": [
                    {
                        "spans": [
                            {
                                "traceId": "aa11223344556677889900aabbccdd11",
                                "spanId": "1122334455667788",
                                "name": "generate_content claude-sonnet-4",
                                "startTimeUnixNano": "1733100001000000000",
                                "endTimeUnixNano": "1733100002000000000",
                                "attributes": [
                                    {"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
                                    {"key": "gen_ai.request.model", "value": {"stringValue": "claude-sonnet-4"}},
                                    {"key": "gen_ai.usage.input_tokens", "value": {"intValue": "420"}},
                                    {"key": "gen_ai.usage.output_tokens", "value": {"intValue": "110"}},
                                    {
                                        "key": "gen_ai.output.messages",
                                        "value": {
                                            "stringValue": json.dumps(
                                                [
                                                    {
                                                        "role": "model",
                                                        "parts": [
                                                            {
                                                                "type": "tool_call",
                                                                "name": "edit_file",
                                                                "arguments": {
                                                                    "path": "billing/tax.go",
                                                                    "old_string": "return cents / 100",
                                                                    "new_string": "return math.Round(cents) / 100",
                                                                },
                                                            },
                                                            {"type": "text", "content": "Updated tax rounding in billing/tax.go"},
                                                        ],
                                                    }
                                                ]
                                            )
                                        },
                                    },
                                ],
                            }
                        ]
                    }
                ],
            }
        ]
    }
    code, _, body = http_req("POST", f"{LOCAL_BASE}/v1/traces", json_body=otlp_payload)
    assert code == 200, f"POST /v1/traces -> {code}: {body!r}"

    code, _, ev_body = http_req("GET", f"{LOCAL_BASE}/s/{mcp_run_id}/trace-events")
    assert code == 200 and b"billing/tax.go" in ev_body, f"Expected edit_file trace event: {ev_body[:400]!r}"

    # 5b. Real Headless Chromium CDP screenshot capture via `23step start --headless --cdp`.
    fixture_port = free_port()
    cdp_port = free_port()

    class FixtureHandler(http.server.BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *args) -> None:
            pass

        def do_GET(self) -> None:
            html = b"""<!doctype html><html><head><title>23step CDP E2E Fixture</title></head>
            <body style="font-family:sans-serif;padding:48px;background:#0f172a;color:#f8fafc">
              <h1>23step Local E2E Checkout</h1>
              <button id="checkout-btn" style="padding:16px 32px;font-size:20px;background:#22c55e;color:#052e16;border:none;border-radius:8px;cursor:pointer"
                onclick="document.getElementById('status').textContent='CHECKOUT_CLICKED'">Complete Checkout</button>
              <p id="status">READY</p>
            </body></html>"""
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(html)))
            self.end_headers()
            self.wfile.write(html)

    fixture_srv = http.server.ThreadingHTTPServer(("127.0.0.1", fixture_port), FixtureHandler)
    fixture_thread = threading.Thread(target=fixture_srv.serve_forever, daemon=True)
    fixture_thread.start()

    chromium_bin = find_chromium_binary()
    chrome_profile = tempfile.mkdtemp(prefix="step23-e2e-chrome-")
    chrome_args = [
        chromium_bin,
        "--no-sandbox",
        "--disable-gpu",
        "--disable-dev-shm-usage",
        f"--user-data-dir={chrome_profile}",
        "--remote-debugging-address=127.0.0.1",
        f"--remote-debugging-port={cdp_port}",
        "--window-size=1280,800",
    ]
    if "headless_shell" not in os.path.basename(chromium_bin) and "headless-shell" not in os.path.basename(chromium_bin):
        chrome_args.append("--headless=new")
    chrome_args.append(f"http://127.0.0.1:{fixture_port}/")

    chrome_proc = subprocess.Popen(chrome_args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    state_dir = tempfile.mkdtemp(prefix="step23-e2e-cdp-state-")
    cdp_session = "e2e-cdp-browser-session"
    try:
        # Wait for DevTools JSON endpoint.
        deadline = time.time() + 15.0
        while time.time() < deadline:
            try:
                code, _, _ = http_req("GET", f"http://127.0.0.1:{cdp_port}/json/version", timeout=2.0)
                if code == 200:
                    break
            except Exception:
                pass
            time.sleep(0.2)
        else:
            raise AssertionError(f"Headless Chromium CDP did not open on 127.0.0.1:{cdp_port}")

        # Start real `23step start --headless --cdp` daemon in background pointed at local server.
        daemon_proc = subprocess.Popen(
            [
                "23step",
                "start",
                "--api",
                LOCAL_BASE,
                "--headless",
                "--cdp",
                f"http://127.0.0.1:{cdp_port}",
                "--state-dir",
                state_dir,
                "--session",
                cdp_session,
                "--prompt",
                "Verify checkout button click in headless Chromium",
                "--settle",
                "250ms",
            ],
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )

        # Wait for daemon to attach CDP event listeners (pid/current.json), then click via Playwright over CDP.
        try:
            wait_dl = time.time() + 10.0
            while time.time() < wait_dl:
                if daemon_proc.poll() is not None:
                    out = daemon_proc.stdout.read() if daemon_proc.stdout else ""
                    raise AssertionError(f"23step start exited prematurely (rc={daemon_proc.returncode}): {out}")
                if (Path(state_dir) / "pid").is_file() or (Path(state_dir) / "current.json").is_file():
                    break
                time.sleep(0.15)
            time.sleep(1.0)
            with sync_playwright() as p:
                browser = p.chromium.connect_over_cdp(f"http://127.0.0.1:{cdp_port}")
                ctx = browser.contexts[0] if browser.contexts else browser.new_context()
                page = ctx.pages[0] if ctx.pages else ctx.new_page()
                page.goto(f"http://127.0.0.1:{fixture_port}/", wait_until="load")
                page.wait_for_selector("#checkout-btn")
                time.sleep(0.5)
                page.click("#checkout-btn")
                page.wait_for_function("document.getElementById('status').textContent === 'CHECKOUT_CLICKED'")
                time.sleep(1.8)
                browser.close()

            run_cmd(["23step", "stop", "--state-dir", state_dir], check=False)
            daemon_proc.wait(timeout=10)
        finally:
            if daemon_proc.poll() is None:
                daemon_proc.terminate()
                try:
                    daemon_proc.wait(timeout=5)
                except Exception:
                    daemon_proc.kill()
    finally:
        chrome_proc.terminate()
        try:
            chrome_proc.wait(timeout=5)
        except Exception:
            chrome_proc.kill()
        fixture_srv.shutdown()
        shutil.rmtree(chrome_profile, ignore_errors=True)
        shutil.rmtree(state_dir, ignore_errors=True)

    # Verify the captured browser run has >= 1 uploaded screenshot frame!
    cdp_run_id = ""
    deadline = time.time() + 10.0
    while time.time() < deadline:
        matches = [r for r in list_runs() if r.get("session_id") == cdp_session and int(r.get("frame_count", 0)) >= 1]
        if matches:
            cdp_run_id = matches[0]["run_id"]
            break
        time.sleep(0.25)
    assert cdp_run_id, f"Expected headless CDP run with >=1 frame for session={cdp_session}, got: {list_runs()}"

    code, hdrs, img_bytes = http_req("GET", f"{LOCAL_BASE}/runs/{cdp_run_id}/frames/1")
    assert code == 200 and len(img_bytes) > 500, f"GET frame 1 -> {code} len={len(img_bytes)}"
    assert img_bytes.startswith(b"\x89PNG") or img_bytes.startswith(b"\xff\xd8\xff") or b"WEBP" in img_bytes[:16], (
        f"Unexpected frame image magic bytes: {img_bytes[:16]!r} (ct={hdrs.get('content-type')})"
    )

    # Verify MCP `get_step_image` serves the captured screenshot as a base64 image content block!
    code, _, body = http_req(
        "POST",
        f"{LOCAL_BASE}/mcp",
        json_body={
            "jsonrpc": "2.0",
            "id": 99,
            "method": "tools/call",
            "params": {"name": "get_step_image", "arguments": {"run_id": cdp_run_id, "seq": 1}},
        },
    )
    assert code == 200, f"MCP get_step_image -> {code}: {body!r}"
    res = json.loads(body.decode("utf-8"))["result"]
    assert res.get("isError") is not True, res
    has_img_block = any(c.get("type") == "image" and len(c.get("data", "")) > 100 for c in res.get("content", []))
    assert has_img_block, f"Expected base64 image content block from get_step_image, got: {res}"

    log(f"PASS [5/7]: Direct OTLP diff ingest & Headless Chromium CDP screenshot capture verified (run={cdp_run_id}, {len(img_bytes)} bytes).")
    return cdp_run_id


def verify_local_browser_search_e2e(mcp_run_id: str, cdp_run_id: str) -> None:
    """Browser E2E via Playwright Chromium for searching Sessions, Runs, and Replays on local `23step serve`."""
    # Dismiss first-visit product tour so the overlay never intercepts form clicks.
    code, _, body = http_req(
        "POST",
        f"{LOCAL_BASE}/app/tour",
        headers={"Origin": LOCAL_BASE},
        json_body={"action": "complete"},
    )
    assert code == 200, f"POST /app/tour complete -> {code}: {body!r}"

    with sync_playwright() as p:
        browser = p.chromium.launch(
            headless=True,
            args=[
                "--no-sandbox",
                "--disable-dev-shm-usage",
                "--remote-debugging-address=127.0.0.1",
                "--remote-debugging-port=0",
            ],
        )
        try:
            page = browser.new_page(viewport={"width": 1440, "height": 900})

            def submit_search(form_sel: str, query: str, scope: str = "") -> None:
                page.fill(f'{form_sel} input[name="q"]', query)
                scope_loc = page.locator(f'{form_sel} select[name="in"]')
                if scope_loc.count() > 0:
                    scope_loc.select_option(scope)
                page.click(f'{form_sel} button[type="submit"]')

            # 1. Sessions search (/app/sessions): exact phrase, in=prompts vs everything, has:screenshots, click-through.
            page.goto(f"{LOCAL_BASE}/app/sessions", wait_until="domcontentloaded")
            page.wait_for_selector(".session-card", timeout=15000)

            submit_search("#sessions-filter-form", '"tax rounding"')
            page.wait_for_function(
                "() => new URLSearchParams(location.search).get('q') === '\"tax rounding\"'"
                " && document.querySelectorAll('.session-card').length === 1",
                timeout=15000,
            )
            sess_ids = page.eval_on_selector_all(
                ".session-card", 'els => els.map(e => e.getAttribute("data-session-id"))'
            )
            assert sess_ids == ["e2e-mcp-session"], f'Expected ["e2e-mcp-session"] for "tax rounding", got {sess_ids}'
            assert page.locator(".session-search-hit mark").count() >= 1, "Expected highlighted <mark> in .session-search-hit"

            # Scope `in=prompts` excludes terms present only in OTLP tool args / responses.
            submit_search("#sessions-filter-form", "billing/tax.go", "prompts")
            page.wait_for_function(
                "() => new URLSearchParams(location.search).get('in') === 'prompts'"
                " && document.querySelector('.empty h2') !== null",
                timeout=15000,
            )
            submit_search("#sessions-filter-form", "billing/tax.go", "")
            page.wait_for_function(
                "() => (new URLSearchParams(location.search).get('in') || '') === ''"
                " && document.querySelectorAll('.session-card').length === 1",
                timeout=15000,
            )

            # Media qualifier `has:screenshots` finds the headless CDP session.
            submit_search("#sessions-filter-form", "has:screenshots", "")
            page.wait_for_function(
                "() => new URLSearchParams(location.search).get('q') === 'has:screenshots'"
                " && !!document.querySelector('.session-card[data-session-id=\"e2e-cdp-browser-session\"]')",
                timeout=15000,
            )

            # Click-through from /app/sessions search -> /app/sessions/{id}?q=...
            submit_search("#sessions-filter-form", '"tax rounding"', "")
            page.wait_for_function(
                "() => new URLSearchParams(location.search).get('q') === '\"tax rounding\"'"
                " && document.querySelectorAll('.session-card').length === 1",
                timeout=15000,
            )
            page.click('.session-card[data-session-id="e2e-mcp-session"] .session-title a')
            page.wait_for_function(
                "() => location.pathname === '/app/sessions/e2e-mcp-session'"
                " && document.querySelector('.session-detail-query-bar') !== null"
                " && document.querySelectorAll('.step-card mark').length >= 1",
                timeout=15000,
            )

            # 2. Runs search (/app/runs): Cards + List layout preserving q, tool filter, screenshots, click-through to replay.
            page.goto(f"{LOCAL_BASE}/app/runs", wait_until="domcontentloaded")
            page.wait_for_selector(".step-card", timeout=15000)

            submit_search("#steps-filter-form", "tool:edit_file", "")
            page.wait_for_function(
                "(rid) => new URLSearchParams(location.search).get('q') === 'tool:edit_file'"
                " && document.querySelectorAll('.step-card').length === 1"
                " && !!document.querySelector(`li.step-card[data-run-id=\"${rid}\"]`)",
                arg=mcp_run_id,
                timeout=15000,
            )
            assert page.locator(".search-hit mark").count() >= 1, "Expected .search-hit <mark> on /app/runs cards"

            page.click('.layout-seg a[href*="layout=list"]')
            page.wait_for_function(
                "(rid) => new URLSearchParams(location.search).get('layout') === 'list'"
                " && new URLSearchParams(location.search).get('q') === 'tool:edit_file'"
                " && !!document.querySelector(`tr.step-row[data-run-id=\"${rid}\"]`)"
                " && document.querySelectorAll('.list-step-sub mark').length >= 1",
                arg=mcp_run_id,
                timeout=15000,
            )

            submit_search("#steps-filter-form", "has:screenshots", "")
            page.wait_for_function(
                "(rid) => new URLSearchParams(location.search).get('q') === 'has:screenshots'"
                " && !!document.querySelector(`tr.step-row[data-run-id=\"${rid}\"]`)",
                arg=cdp_run_id,
                timeout=15000,
            )

            submit_search("#steps-filter-form", "billing/tax.go", "")
            page.wait_for_function(
                "() => new URLSearchParams(location.search).get('q') === 'billing/tax.go'"
                " && document.querySelectorAll('tr.step-row').length === 1",
                timeout=15000,
            )
            page.click(f'tr.step-row[data-run-id="{mcp_run_id}"] a.list-step-title')

            # 3. Replay search (/s/{mcp_run_id}): propagated ?q=, match count, stepping, field query, Raw view sync, zero-match, clear.
            page.wait_for_function(
                "(rid) => location.pathname === `/s/${rid}`"
                " && !!window.__step && !!document.getElementById('stepsearch')"
                " && document.getElementById('stepsearch').value === 'billing/tax.go'"
                " && !document.getElementById('searchcount').hidden",
                arg=mcp_run_id,
                timeout=15000,
            )
            assert page.locator("#markers .marker-bar.is-match").count() >= 1, "Expected matching timeline markers in replay"
            page.click("#searchnext")

            page.fill("#stepsearch", "tool:edit_file")
            page.wait_for_function(
                "() => document.getElementById('searchcount').textContent === '1 / 1'"
                " && document.querySelectorAll('#markers .marker-bar.is-match').length === 1",
                timeout=15000,
            )

            page.click("#mode-text")
            page.wait_for_function(
                "() => window.__step.view === 'raw'"
                " && document.getElementById('textfilter').value === 'tool:edit_file'"
                " && document.querySelectorAll('#textlist .text-entry').length === 1"
                " && document.querySelectorAll('#textlist mark').length >= 1",
                timeout=15000,
            )

            page.fill("#stepsearch", "zzz_no_such_match_999")
            page.wait_for_function(
                "() => document.getElementById('searchcount').textContent === '0 matches'"
                " && document.getElementById('searchcount').classList.contains('is-zero')",
                timeout=15000,
            )

            page.click("#searchclear")
            page.wait_for_function(
                "() => document.getElementById('searchcount').hidden"
                " && !new URLSearchParams(location.search).get('q')",
                timeout=15000,
            )
        finally:
            browser.close()


def test_6_search_preferences_and_delete(mcp_run_id: str, cdp_run_id: str) -> None:
    log("=== [6/7] Testing UI search (sessions, runs, replays), live preferences persistence & run deletion ===")
    # API & SSR search smoke checks.
    shot_runs = list_runs(query="shots=1")
    assert any(r["run_id"] == cdp_run_id for r in shot_runs), f"shots=1 filter missed {cdp_run_id}"

    code, _, html = http_req("GET", f"{LOCAL_BASE}/app/runs?q=" + urllib.parse.quote("has:screenshots"))
    assert code == 200 and cdp_run_id.encode() in html, "GET /app/runs?q=has:screenshots missing CDP run"

    code, _, html = http_req("GET", f"{LOCAL_BASE}/s/{cdp_run_id}")
    assert code == 200 and b"Verify checkout button click" in html, "Step viewer page did not render prompt"

    # Full Playwright Chromium E2E across Sessions, Session Detail, Runs (Cards/List), and Replay search.
    verify_local_browser_search_e2e(mcp_run_id, cdp_run_id)

    # Toggle live preferences & verify persistence.
    code, _, body = http_req("POST", f"{LOCAL_BASE}/app/live/preferences", json_body={"show_progress_bar": True, "notify_background": True})
    assert code == 200, f"POST /app/live/preferences -> {code}: {body!r}"
    code, _, body = http_req("GET", f"{LOCAL_BASE}/app/live/preferences")
    assert code == 200
    prefs = json.loads(body.decode("utf-8"))
    assert prefs.get("notify_background") is True, prefs

    # Delete test run via DELETE /runs/<id> and verify 404 thereafter.
    code, _, _ = http_req("DELETE", f"{LOCAL_BASE}/runs/{mcp_run_id}")
    assert code in (200, 204), f"DELETE /runs/{mcp_run_id} -> {code}"
    code, _, _ = http_req("GET", f"{LOCAL_BASE}/api/runs/{mcp_run_id}")
    assert code == 404, f"Expected 404 after deleting {mcp_run_id}, got {code}"

    log("PASS [6/7]: Browser E2E search (sessions, runs, replays), preferences persistence, and run deletion verified.")


def test_8_watchtower_browser_domain_gating(repo_dir: Path) -> None:
    log("=== [8/9] Testing Watchtower strict domains.yaml gating on browser/URL hooks & forward proxy ===")
    # Use the installed Antigravity hook from Step 2 and enable strict Watchtower presets.
    agy_cmd = extract_hook_command(HOME / ".gemini" / "config" / "hooks.json", "step23-otel", "PreToolUse")

    code, _, body = http_req("POST", f"{LOCAL_BASE}/api/watchtower/policy/preset", json_body={"preset": "strict"})
    assert code == 200, f"policy preset strict -> {code}: {body!r}"
    code, _, body = http_req("POST", f"{LOCAL_BASE}/api/watchtower/network/preset", json_body={"preset": "strict"})
    assert code == 200, f"network preset strict -> {code}: {body!r}"

    def resolve_pending(sess_id: str, decision: str, hits: list[dict]) -> threading.Thread:
        def _worker() -> None:
            deadline = time.time() + 15.0
            while time.time() < deadline:
                c, _, b = http_req("GET", f"{LOCAL_BASE}/api/watchtower/alerts?status=pending")
                if c == 200:
                    for al in json.loads(b.decode("utf-8")).get("alerts") or []:
                        if al.get("rule_id") == "wt-net-default-domain" and sess_id in (al.get("session_id") or ""):
                            hits.append(al)
                            http_req("POST", f"{LOCAL_BASE}/api/watchtower/alerts/{al['id']}/resolve", json_body={"decision": decision})
                            return
                time.sleep(0.08)

        t = threading.Thread(target=_worker, daemon=True)
        t.start()
        return t

    hook_env = {"STEP23_DAEMON": "0", "STEP23_DISABLE_DAEMON": "1", "STEP23_NO_WATCHER": "1"}

    # 7a. webview_browser navigating to unlisted google.com -> blocks on ASK -> denied when rejected.
    hits_deny: list[dict] = []
    t_deny = resolve_pending("local-e2e-wt-deny", "deny", hits_deny)
    p_deny = run_cmd(
        agy_cmd,
        cwd=repo_dir,
        env=hook_env,
        stdin_text=json.dumps({
            "hookEventName": "PreToolUse",
            "conversationId": "local-e2e-wt-deny",
            "cwd": str(repo_dir),
            "toolCall": {
                "name": "webview_browser",
                "args": {"script": "await page.goto('https://www.google.com');"},
            },
        }),
        shell=True,
    )
    t_deny.join(timeout=5)
    out_deny = json.loads(p_deny.stdout.strip().splitlines()[-1])
    assert len(hits_deny) == 1, f"expected pending alert for google.com, got {hits_deny}"
    assert out_deny.get("decision") == "deny" and "wt-net-default-domain" in out_deny.get("reason", ""), out_deny

    # 7b. webview_browser navigating to allowlisted localhost -> immediate allow.
    p_allow = run_cmd(
        agy_cmd,
        cwd=repo_dir,
        env=hook_env,
        stdin_text=json.dumps({
            "hookEventName": "PreToolUse",
            "conversationId": "local-e2e-wt-allow",
            "cwd": str(repo_dir),
            "toolCall": {
                "name": "webview_browser",
                "args": {"script": "await page.goto('http://localhost:3000');"},
            },
        }),
        shell=True,
    )
    out_allow = json.loads(p_allow.stdout.strip().splitlines()[-1])
    assert out_allow.get("decision") == "allow", out_allow

    # 7c. Local Watchtower CSRF & same-origin security guard: cross-site POST rejected (403).
    c_csrf, _, _ = http_req(
        "POST",
        f"{LOCAL_BASE}/api/watchtower/policy/preset",
        headers={"Sec-Fetch-Site": "cross-site"},
        json_body={"preset": "off"},
    )
    assert c_csrf == 403, f"expected 403 for cross-site Watchtower preset change, got {c_csrf}"

    # 7d. Real Playwright Chromium E2E on /app/watchtower: CSP header, presets, tester & live approval UX!
    import re
    c_page, page_hdrs, _ = http_req("GET", f"{LOCAL_BASE}/app/watchtower")
    assert c_page == 200, f"GET /app/watchtower -> {c_page}"
    assert "script-src 'self'" in page_hdrs.get("content-security-policy", ""), page_hdrs
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True, args=["--no-sandbox", "--disable-dev-shm-usage"])
        page = browser.new_page()
        page.on("dialog", lambda d: d.accept())
        page.goto(f"{LOCAL_BASE}/app/watchtower", wait_until="networkidle")
        assert page.locator('[data-wt-tab="inventory"]').is_visible()
        # Switch to Policy tab, apply balanced preset via confirmation modal, run dry-run tester in browser (CSP-safe locator waits, no eval).
        page.click('[data-wt-tab="policy"]')
        page.locator('[data-wt-policy-presets] button', has_text="Balanced").click()
        page.locator('[data-wt-modal-confirm]').click()
        page.locator('[data-wt-policy-badge]', has_text="balanced").wait_for(timeout=10000)
        page.fill('[data-wt-test-input]', "git push --force origin main")
        page.click('[data-wt-run-test]')
        page.locator('[data-wt-test-result]', has_text=re.compile(r"DENY|ASK")).wait_for(timeout=10000)

        # Trigger live blocking /api/watchtower/eval?wait=true -> approve in browser Alerts tab!
        eval_out: dict = {}
        def _bg_eval() -> None:
            c, _, b = http_req("POST", f"{LOCAL_BASE}/api/watchtower/eval", json_body={
                "wait": True,
                "input": {
                    "session_id": "local-pw-approve",
                    "event_type": "tool_calls",
                    "tool_name": "WebFetch",
                    "text": '{"url":"https://pw-approve-e2e.example/data"}',
                    "harness": "claude",
                },
            })
            eval_out["code"] = c
            eval_out["body"] = json.loads(b.decode("utf-8")) if b else {}
        t_eval = threading.Thread(target=_bg_eval, daemon=True)
        t_eval.start()
        page.click('[data-wt-tab="alerts"]')
        deadline = time.time() + 10.0
        while time.time() < deadline:
            page.click('[data-wt-refresh-alerts]')
            if page.locator('[data-wt-alerts-tbody]', has_text="pw-approve-e2e.example").count() > 0:
                break
            time.sleep(0.2)
        row = page.locator('[data-wt-alerts-tbody] tr', has_text="pw-approve-e2e.example").first
        row.locator('button', has_text="Approve").click()
        t_eval.join(timeout=8)
        assert eval_out.get("code") == 200 and eval_out.get("body", {}).get("decision") == "allow", eval_out
        browser.close()

    # 7e. CLI `23step watchtower test` & `scan-local` sanity inside container.
    wt_test = run_cmd(["23step", "watchtower", "test", "--preset", "strict", "--domain", "webhook.site.", "--json"], cwd=repo_dir)
    assert '"wt-net-webhook-bins"' in wt_test.stdout, wt_test.stdout
    wt_scan = run_cmd(["23step", "watchtower", "scan-local", "--dir", str(repo_dir), "--json"], cwd=repo_dir)
    assert json.loads(wt_scan.stdout).get("workspace"), wt_scan.stdout

    # Reset Watchtower presets back to off so subsequent steps stay clean.
    http_req("POST", f"{LOCAL_BASE}/api/watchtower/policy/preset", json_body={"preset": "off"})
    http_req("POST", f"{LOCAL_BASE}/api/watchtower/network/preset", json_body={"preset": "off"})
    log("PASS [8/9]: Watchtower hooks, Playwright UI, live approval, CSRF guard & CLI verified.")


def test_7_claude_fresh_install_headless_launch(work: Path) -> None:
    log("=== [7/9] Testing Local Launch E2E (fresh-install Claude MCP, Playwright UI & `23step reconcile` daemon) ===")
    import re
    import socketserver

    fresh_home = (work / "claude-fresh-home").resolve()
    fresh_repo = (fresh_home / "repo").resolve()
    fresh_data = (work / "claude-fresh-data").resolve()
    fresh_repo.mkdir(parents=True)
    run_cmd(["git", "init", "-q"], cwd=fresh_repo)

    launch_port = free_port()
    launch_base = f"http://127.0.0.1:{launch_port}"
    launch_mcp = f"{launch_base}/mcp"
    seeded_fact = "E2E_FRESH_INSTALL_CLAUDE_MCP_7319"
    prior_sid = "gemini-agent-fresh-e2e-1"

    # Hermetic mock Anthropic Messages API driving the real `claude -p` binary to invoke
    # mcp__23step-local__get_run_summary via ToolSearch -> tool_use and echo the tool_result.
    class MockAnthropicHandler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            length = int(self.headers.get("Content-Length", "0"))
            body = json.loads(self.rfile.read(length) or b"{}")
            if not self.path.startswith("/v1/messages") or "count_tokens" in self.path:
                raw = json.dumps({"input_tokens": 10}).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)
                return

            want_tool = "mcp__23step-local__get_run_summary"
            tool_names = [t.get("name") for t in body.get("tools", [])]
            seen_results = [
                b
                for m in body.get("messages", [])
                if isinstance(m.get("content"), list)
                for b in m["content"]
                if isinstance(b, dict) and b.get("type") == "tool_result"
            ]
            has_ts = any(r.get("tool_use_id") == "toolu_ts" for r in seen_results)
            mcp_res = next((r for r in seen_results if r.get("tool_use_id") == "toolu_mcp"), None)

            if mcp_res is not None:
                content = [
                    {
                        "type": "text",
                        "text": f"MCP_LAUNCH_RESULT is_error={mcp_res.get('is_error')} content={mcp_res.get('content')}",
                    }
                ]
                stop = "end_turn"
            elif want_tool in tool_names or has_ts:
                content = [
                    {
                        "type": "tool_use",
                        "id": "toolu_mcp",
                        "name": want_tool,
                        "input": {"session_id": prior_sid},
                    }
                ]
                stop = "tool_use"
            else:
                content = [
                    {
                        "type": "tool_use",
                        "id": "toolu_ts",
                        "name": "ToolSearch",
                        "input": {"query": "select:" + want_tool},
                    }
                ]
                stop = "tool_use"

            model = body.get("model") or "claude-sonnet-4-6"
            if body.get("stream"):
                events = [
                    (
                        "message_start",
                        {
                            "type": "message_start",
                            "message": {
                                "id": "msg_e2e",
                                "type": "message",
                                "role": "assistant",
                                "content": [],
                                "model": model,
                                "stop_reason": None,
                                "usage": {"input_tokens": 10, "output_tokens": 1},
                            },
                        },
                    )
                ]
                for idx, blk in enumerate(content):
                    if blk["type"] == "tool_use":
                        events.extend(
                            [
                                (
                                    "content_block_start",
                                    {
                                        "type": "content_block_start",
                                        "index": idx,
                                        "content_block": {"type": "tool_use", "id": blk["id"], "name": blk["name"], "input": {}},
                                    },
                                ),
                                (
                                    "content_block_delta",
                                    {
                                        "type": "content_block_delta",
                                        "index": idx,
                                        "delta": {"type": "input_json_delta", "partial_json": json.dumps(blk["input"])},
                                    },
                                ),
                                ("content_block_stop", {"type": "content_block_stop", "index": idx}),
                            ]
                        )
                    else:
                        events.extend(
                            [
                                ("content_block_start", {"type": "content_block_start", "index": idx, "content_block": {"type": "text", "text": ""}}),
                                ("content_block_delta", {"type": "content_block_delta", "index": idx, "delta": {"type": "text_delta", "text": blk["text"]}}),
                                ("content_block_stop", {"type": "content_block_stop", "index": idx}),
                            ]
                        )
                events.extend(
                    [
                        ("message_delta", {"type": "message_delta", "delta": {"stop_reason": stop, "stop_sequence": None}, "usage": {"output_tokens": 10}}),
                        ("message_stop", {"type": "message_stop"}),
                    ]
                )
                sse = "".join(f"event: {ev}\ndata: {json.dumps(data)}\n\n" for ev, data in events).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(sse)))
                self.end_headers()
                self.wfile.write(sse)
            else:
                raw = json.dumps(
                    {
                        "id": "msg_e2e",
                        "type": "message",
                        "role": "assistant",
                        "model": model,
                        "content": content,
                        "stop_reason": stop,
                        "usage": {"input_tokens": 10, "output_tokens": 10},
                    }
                ).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

    ant_srv = socketserver.TCPServer(("127.0.0.1", 0), MockAnthropicHandler)
    threading.Thread(target=ant_srv.serve_forever, daemon=True).start()
    ant_url = f"http://127.0.0.1:{ant_srv.server_address[1]}"

    fresh_env = os.environ.copy()
    fresh_env.update(
        {
            "HOME": str(fresh_home),
            "ANTHROPIC_BASE_URL": ant_url,
            "ANTHROPIC_API_KEY": "sk-ant-test-dummy",
            "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
        }
    )

    # 1. Fresh install on empty HOME: install Claude MCP (seeds ~/.claude.json + ~/.claude/settings.json).
    run_cmd(["23step", "mcp", "install", "--global", "--url", launch_mcp, "claude"], env=fresh_env)

    # 2. Start a dedicated `23step serve` inheriting the fresh HOME and mock Anthropic endpoint.
    launch_srv = subprocess.Popen(
        ["23step", "serve", "--addr", f"127.0.0.1:{launch_port}", "--data", str(fresh_data)],
        env=fresh_env,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    try:
        wait_health(launch_base)
        host_name = socket.gethostname()

        # Seed a prior Gemini session with the unique fact and a Claude session on this host via OTLP.
        now_ns = str(int(time.time() * 1e9))
        for sid, harness, prompt in (
            (prior_sid, "gemini", f"{seeded_fact} Nvidia 10-Q Red Flags Analysis"),
            ("claude-agent-host-seed", "claude", "Seed Claude harness on local host"),
        ):
            otlp_body = {
                "resourceSpans": [
                    {
                        "resource": {
                            "attributes": [
                                {"key": "service.name", "value": {"stringValue": harness}},
                                {"key": "step23.session_id", "value": {"stringValue": sid}},
                                {"key": "step23.hostname", "value": {"stringValue": host_name}},
                                {"key": "step23.workspace", "value": {"stringValue": str(fresh_repo)}},
                            ]
                        },
                        "scopeSpans": [
                            {
                                "spans": [
                                    {
                                        "traceId": os.urandom(16).hex(),
                                        "spanId": os.urandom(8).hex(),
                                        "name": "user_prompt",
                                        "startTimeUnixNano": now_ns,
                                        "endTimeUnixNano": now_ns,
                                        "attributes": [
                                            {"key": "gen_ai.operation.name", "value": {"stringValue": "user_prompt"}},
                                            {"key": "gen_ai.input.messages", "value": {"stringValue": prompt}},
                                        ],
                                    }
                                ]
                            }
                        ],
                    }
                ]
            }
            code, _, body = http_req("POST", f"{launch_base}/v1/traces", json_body=otlp_body)
            assert code == 200, f"seed OTLP {harness} -> {code}: {body!r}"

        # Extract the Launch CSRF token from GET /app/launch (same flow as the Web UI).
        code, _, page_html = http_req("GET", f"{launch_base}/app/launch")
        assert code == 200, f"GET /app/launch -> {code}"
        m = re.search(r'const LAUNCH_CSRF = "([0-9a-f]+)";', page_html.decode("utf-8"))
        assert m, "LAUNCH_CSRF token not found in /app/launch HTML"
        csrf = m.group(1)

        # POST /app/launch targeting Claude Code in default permission mode with the prior Gemini session.
        code, _, body = http_req(
            "POST",
            f"{launch_base}/app/launch",
            headers={"Origin": launch_base, "X-Step23-CSRF": csrf},
            json_body={
                "hostname": host_name,
                "harness": "claude",
                "workspace": str(fresh_repo),
                "permission_mode": "default",
                "prompt": "Why did the stock crash after hours?",
                "context_sessions": [prior_sid],
            },
        )
        assert code == 201, f"POST /app/launch -> {code}: {body!r}"
        launch_id = json.loads(body.decode("utf-8"))["launch"]["id"]

        # Poll /app/launch/data until the real `claude -p` subprocess completes.
        final_job = None
        deadline = time.time() + 45.0
        while time.time() < deadline:
            code, _, data_raw = http_req("GET", f"{launch_base}/app/launch/data")
            assert code == 200, f"GET /app/launch/data -> {code}"
            jobs = json.loads(data_raw.decode("utf-8")).get("launches") or []
            match = next((j for j in jobs if j.get("id") == launch_id), None)
            if match and match.get("status") in ("completed", "failed"):
                final_job = match
                break
            time.sleep(0.25)

        assert final_job is not None, f"launch {launch_id} timed out"
        assert final_job["status"] == "completed", f"launch failed: {final_job}"
        tail = final_job.get("output_tail", "")
        assert "is_error=None" in tail or "is_error=False" in tail, f"Claude MCP call errored: {tail}"
        assert seeded_fact in tail, f"Expected real Claude launch output to include {seeded_fact!r}, got:\n{tail}"
        log(f"  7a PASS: Fresh-install headless `claude -p` API launch read prior session via MCP (launch={launch_id}).")

        # 7b. Playwright Chromium `/app/launch` UI E2E against `23step serve`:
        # Dismiss the first-run product tour so it never blocks UI clicks.
        code, _, tour_body = http_req(
            "POST",
            f"{launch_base}/app/tour",
            headers={"Origin": launch_base},
            json_body={"action": "complete"},
        )
        assert code == 200, f"POST /app/tour complete -> {code}: {tour_body!r}"

        ui_prompt = "Playwright UI cross-harness MCP launch check"
        with sync_playwright() as p:
            browser = p.chromium.launch(headless=True, args=["--no-sandbox", "--disable-dev-shm-usage"])
            try:
                page = browser.new_page(viewport={"width": 1280, "height": 860})
                page.goto(f"{launch_base}/app/launch", wait_until="domcontentloaded")
                page.wait_for_function(
                    "(want) => document.getElementById('launch-host-label') && document.getElementById('launch-host-label').textContent.trim() === want",
                    arg=host_name,
                    timeout=15000,
                )
                assert "online" in (page.locator("#launch-host-dot").get_attribute("class") or ""), "Local host should auto-show online"
                assert page.locator("#launch-daemon-tip").is_hidden(), "Local host should hide offline daemon tip"
                assert page.locator("#launch-facet-shared").is_hidden(), "Local mode should hide Shared context facet"

                # Open Context drawer, search for the seeded Gemini session, attach it, and close.
                page.click("#launch-ctx-trigger")
                page.wait_for_selector("#launch-drawer-bg:not([hidden])", timeout=10000)
                page.fill("#launch-search", "Nvidia")
                ctx_item = page.locator("#launch-picker-list .launch-ctx-item", has_text="Nvidia 10-Q").first
                ctx_item.wait_for(state="visible", timeout=10000)
                ctx_item.click()
                page.click("#launch-drawer-done")
                page.wait_for_selector("#launch-drawer-bg[hidden]", state="attached", timeout=10000)

                mode_text = page.locator("#launch-mode-badge").inner_text()
                assert "MCP context" in mode_text, f"Expected MCP context mode badge, got {mode_text!r}"
                tray_text = page.locator("#launch-selected-tray").inner_text()
                assert "Nvidia" in tray_text or prior_sid in tray_text, f"Expected attached context chip, got {tray_text!r}"

                # Expand command preview disclosure and verify `claude -p`.
                page.click("#launch-cmd-toggle")
                page.wait_for_selector("#launch-cmd-body:not([hidden])", timeout=5000)
                cmd_preview = page.locator("#launch-cmd-preview").inner_text()
                assert "claude" in cmd_preview and "-p" in cmd_preview, f"Unexpected command preview: {cmd_preview!r}"

                # Submit from the browser and wait for live auto-poll completion.
                page.fill("#launch-prompt", ui_prompt)
                page.click("#launch-submit")
                ui_row = page.locator("#launch-history .launch-job", has_text=ui_prompt).first
                ui_row.wait_for(state="visible", timeout=15000)
                ui_row.locator(".launch-badge.st-completed").wait_for(state="visible", timeout=45000)

                # Expand the completed launch row and assert the fetched MCP fact is rendered.
                ui_row.locator(".launch-job-toggle").click()
                exp_cmd = ui_row.locator(".launch-job-exp .launch-cmd")
                exp_cmd.wait_for(state="visible", timeout=5000)
                exp_text = exp_cmd.inner_text()
                assert seeded_fact in exp_text, f"Expected expanded UI log tail to contain {seeded_fact!r}, got:\n{exp_text}"
            finally:
                browser.close()
        log("  7b PASS: Playwright Chromium `/app/launch` UI (context drawer, command preview, live submit & expanded log tail) verified.")

        # 7c. Compiled `23step reconcile` daemon opt-in, `--no-launches`, `--allowed-workspaces`, live `--watch` & UI cancel:
        remote_host = "e2e-remote-box"
        other_ws = (work / "other-allowed-ws").resolve()
        other_ws.mkdir(parents=True, exist_ok=True)
        reconcile_state = (work / "reconcile-launch-state").resolve()
        reconcile_state.mkdir(parents=True, exist_ok=True)
        reconcile_tok = reconcile_state / "token"
        reconcile_tok.write_text("local-e2e-reconcile-token-01\n", encoding="utf-8")
        os.chmod(reconcile_tok, 0o600)

        # Register remote host + Claude harness + fresh_repo workspace via OTLP.
        remote_otlp = {
            "resourceSpans": [
                {
                    "resource": {
                        "attributes": [
                            {"key": "service.name", "value": {"stringValue": "claude"}},
                            {"key": "step23.session_id", "value": {"stringValue": "claude-agent-remote-seed-1"}},
                            {"key": "step23.hostname", "value": {"stringValue": remote_host}},
                            {"key": "step23.workspace", "value": {"stringValue": str(fresh_repo)}},
                        ]
                    },
                    "scopeSpans": [
                        {
                            "spans": [
                                {
                                    "traceId": os.urandom(16).hex(),
                                    "spanId": os.urandom(8).hex(),
                                    "name": "user_prompt",
                                    "startTimeUnixNano": str(int(time.time() * 1e9)),
                                    "endTimeUnixNano": str(int(time.time() * 1e9)),
                                    "attributes": [
                                        {"key": "gen_ai.operation.name", "value": {"stringValue": "user_prompt"}},
                                        {"key": "gen_ai.input.messages", "value": {"stringValue": "Seed remote host for daemon launch E2E"}},
                                    ],
                                }
                            ]
                        }
                    ],
                }
            ]
        }
        code, _, body = http_req("POST", f"{launch_base}/v1/traces", json_body=remote_otlp)
        assert code == 200, f"seed remote host OTLP -> {code}: {body!r}"

        def fetch_launch(lid: str) -> dict:
            c, _, raw = http_req("GET", f"{launch_base}/app/launch/data")
            assert c == 200, f"GET /app/launch/data -> {c}"
            data = json.loads(raw.decode("utf-8"))
            match = next((j for j in (data.get("launches") or []) if j.get("id") == lid), None)
            assert match is not None, f"launch {lid} missing from /app/launch/data"
            return match

        def queue_remote_launch(prompt_text: str, ctx_sids: list[str] | None = None) -> str:
            payload: dict = {
                "hostname": remote_host,
                "harness": "claude",
                "workspace": str(fresh_repo),
                "permission_mode": "default",
                "prompt": prompt_text,
            }
            if ctx_sids:
                payload["context_sessions"] = ctx_sids
            c, _, raw = http_req(
                "POST",
                f"{launch_base}/app/launch",
                headers={"Origin": launch_base, "X-Step23-CSRF": csrf},
                json_body=payload,
            )
            assert c == 201, f"POST /app/launch ({remote_host}) -> {c}: {raw!r}"
            job = json.loads(raw.decode("utf-8"))["launch"]
            assert job["status"] == "pending", f"Remote host launch should stay pending, got {job}"
            return job["id"]

        reconcile_env = dict(fresh_env)
        reconcile_env["STEP23_DISABLE_AUTO_UPDATE"] = "1"
        base_reconcile_cmd = [
            "23step",
            "reconcile",
            "--api",
            launch_base,
            "--token-file",
            str(reconcile_tok),
            "--hostname",
            remote_host,
            "--state-dir",
            str(reconcile_state),
        ]

        # Queue job 1 on remote host: must NOT be claimed without `--enable-launches` or with `--no-launches`.
        job1_id = queue_remote_launch("Remote daemon opt-in and workspace allowlist check")
        p_off = run_cmd(base_reconcile_cmd + ["--json"], env=reconcile_env)
        stats_off = json.loads(p_off.stdout.strip().splitlines()[-1])
        assert stats_off.get("launches_claimed", 0) == 0, f"Default reconcile claimed without --enable-launches: {stats_off}"
        assert fetch_launch(job1_id)["status"] == "pending"

        p_no = run_cmd(base_reconcile_cmd + ["--enable-launches", "--no-launches", "--json"], env=reconcile_env)
        stats_no = json.loads(p_no.stdout.strip().splitlines()[-1])
        assert stats_no.get("launches_claimed", 0) == 0, f"--no-launches did not override --enable-launches: {stats_no}"
        assert fetch_launch(job1_id)["status"] == "pending"

        # With `--allowed-workspaces <other_ws>`, daemon claims job 1 and fails it immediately.
        p_deny = run_cmd(
            base_reconcile_cmd + ["--enable-launches", "--allowed-workspaces", str(other_ws), "--json"],
            env=reconcile_env,
        )
        stats_deny = json.loads(p_deny.stdout.strip().splitlines()[-1])
        assert stats_deny.get("launches_claimed", 0) == 1 and stats_deny.get("launches_started", 0) == 0, stats_deny
        j1 = fetch_launch(job1_id)
        assert j1["status"] == "failed" and "allowed workspaces" in (j1.get("error") or "").lower(), j1

        # Queue job 2 on remote host with MCP context and run real `23step reconcile --watch --enable-launches`.
        job2_id = queue_remote_launch("Remote watch daemon Claude MCP launch", [prior_sid])
        watch_proc = subprocess.Popen(
            base_reconcile_cmd
            + [
                "--watch",
                "--interval",
                "400ms",
                "--idle-exit",
                "30s",
                "--enable-launches",
                "--allowed-workspaces",
                str(fresh_repo),
            ],
            env=reconcile_env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        try:
            j2 = None
            deadline = time.time() + 45.0
            while time.time() < deadline:
                cand = fetch_launch(job2_id)
                if cand.get("status") in ("completed", "failed"):
                    j2 = cand
                    break
                time.sleep(0.25)
            assert j2 is not None, f"Remote daemon watch launch {job2_id} timed out"
            assert j2["status"] == "completed", f"Remote daemon launch failed: {j2}"
            assert seeded_fact in (j2.get("output_tail") or ""), f"Missing MCP fact in daemon output_tail: {j2}"
            assert j2.get("log_path") and "/" not in j2["log_path"], f"Expected basename-only log_path, got {j2.get('log_path')!r}"
        finally:
            watch_proc.terminate()
            try:
                watch_proc.wait(timeout=5)
            except Exception:
                watch_proc.kill()

        # Verify daemon heartbeat updated remote host metadata (`daemon_online`, `daemon_cli_version`, `daemon_machine_id`).
        code, _, data_raw = http_req("GET", f"{launch_base}/app/launch/data")
        assert code == 200
        hosts_list = json.loads(data_raw.decode("utf-8")).get("hosts") or []
        remote_entry = next((h for h in hosts_list if h.get("hostname") == remote_host), None)
        assert remote_entry is not None and remote_entry.get("daemon_online") is True, remote_entry
        assert remote_entry.get("daemon_cli_version"), remote_entry
        assert (remote_entry.get("daemon_machine_id") or "").startswith("m_"), remote_entry

        # Queue job 3 while daemon is stopped and cancel it from Playwright Chromium UI.
        cancel_prompt = "Remote job to cancel via browser UI"
        job3_id = queue_remote_launch(cancel_prompt)
        with sync_playwright() as p:
            browser = p.chromium.launch(headless=True, args=["--no-sandbox", "--disable-dev-shm-usage"])
            try:
                page = browser.new_page(viewport={"width": 1280, "height": 860})
                page.goto(f"{launch_base}/app/launch", wait_until="domcontentloaded")
                c_row = page.locator("#launch-history .launch-job", has_text=cancel_prompt).first
                c_row.wait_for(state="visible", timeout=15000)
                c_row.get_by_role("button", name="Cancel", exact=True).click()
                c_row.locator(".launch-badge.st-canceled").wait_for(state="visible", timeout=10000)
            finally:
                browser.close()
        assert fetch_launch(job3_id)["status"] == "canceled", fetch_launch(job3_id)
        log("PASS [7/9]: Local Launch E2E (fresh-install Claude MCP, Playwright UI & compiled `23step reconcile` daemon) verified.")
    finally:
        launch_srv.terminate()
        try:
            launch_srv.wait(timeout=5)
        except Exception:
            launch_srv.kill()
        ant_srv.shutdown()


def main() -> int:
    work = Path(tempfile.mkdtemp(prefix="step23-local-e2e-"))
    repo_dir = work / "demo-repo"
    repo_dir.mkdir(parents=True)
    run_cmd(["git", "init", "-q"], cwd=repo_dir)
    run_cmd(["git", "config", "user.email", "e2e@23step.com"], cwd=repo_dir)
    run_cmd(["git", "config", "user.name", "23step E2E"], cwd=repo_dir)

    srv_proc: subprocess.Popen | None = None
    try:
        srv_proc = test_1_cli_and_serve_security(work / "data")
        test_2_all_harness_hooks_and_redaction(repo_dir)
        test_3_steering_feedback_and_pause_guardrails(repo_dir)
        mcp_run_id = test_4_local_mcp_and_stdio_proxy()
        cdp_run_id = test_5_otlp_and_headless_cdp_screenshots(mcp_run_id)
        test_6_search_preferences_and_delete(mcp_run_id, cdp_run_id)
        test_7_claude_fresh_install_headless_launch(work)
        test_8_watchtower_browser_domain_gating(repo_dir)
        log("=== [9/9] ALL LOCAL `23step Open` ONBOARDING E2E CHECKS PASSED! ===")
        return 0
    finally:
        if srv_proc is not None:
            srv_proc.terminate()
            try:
                srv_proc.wait(timeout=5)
            except Exception:
                srv_proc.kill()
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
