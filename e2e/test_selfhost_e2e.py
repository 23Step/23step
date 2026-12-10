#!/usr/bin/env python3
"""Suite 3: Self-Hosted Docker (`23Step/23step` AGPL-3.0 OSS + Enterprise) Full Onboarding E2E.

Runs inside `e2e/Dockerfile.sandbox` attached to the isolated E2E Docker bridge
network alongside real `23step` (AGPL-3.0 OSS), `23step-ee` (Enterprise SSO), `postgres:16-alpine`, and `mock-services`
containers. Covers ALL self-hosted onboarding paths:

  Path 3A — 1-Container Embedded SQLite (zero-config `docker compose up`):
    - First-run redirect `/` -> `/auth/local`, admin creation via `POST /auth/local/setup`
    - Second `/auth/local/setup` fails closed (`403`), wrong password (`401`), valid login (`200`)
    - Non-interactive admin bootstrap (`STEP23_LOCAL_ADMIN_EMAIL`/`PASSWORD`)
    - Scoped API key minting (`POST /app/keys`)
    - OSS edition boundaries (`/app/brain` returns AGPLv3 upgrade page, `/api/support/chat` 404)
    - Real `23step` CLI hooks + real Headless Chromium CDP click screenshot -> self-hosted server
    - Authenticated Self-Hosted MCP (`401` unauth -> `200` with Bearer key)
    - Remote Launch E2E (`sessions:launch` scope isolation, compiled `23step reconcile --watch --enable-launches`
      with `--allowed-workspaces` and secret redaction, Playwright `/app/launch` UI & org-admin `launches_disabled` policy)
    - (Post-restart persistence check runs in `test_selfhost_e2e.sh` after `docker restart`)

  Path 3B — Postgres 16 + Forced Row-Level Security (`docker-compose.postgres.yml`):
    - Verified after `/migrate` init container + `postgres-init.sql` (`step23_runtime` `NOBYPASSRLS`)
    - First-run admin setup (`local_users` & `members` under forced RLS), login, API key,
      real `23step` CLI hook turn ingest, authenticated MCP read, AND full Remote Launch E2E
      (`user_host_harnesses`, `user_host_daemons`, `session_launch_requests`) under forced RLS

  Path 3C — Enterprise SSO Auth Modes:
    - Generic OIDC with real RS256 JWKS + PKCE S256 (`/auth/oidc/start` -> `/authorize` -> `/auth/oidc/callback` -> `/auth/me`)
      including `STEP23_OIDC_ALLOWED_DOMAINS` enforcement (allowed vs disallowed email)
    - Trusted Auth Proxy: untrusted CIDR spoofing rejected (`sh-proxy-untrusted`),
      trusted CIDR auto-provisioning accepted (`sh-proxy-trusted`)
      (fail-closed boot without `STEP23_AUTH_PROXY_TRUSTED_CIDRS` verified in `test_selfhost_e2e.sh`)

  Path 3D — LastLook BYOK (In-Process LLM) + Enterprise Cloud Badge Relay:
    - Enterprise account on `sh-cloud-relay` (`STEP23_EDITION=cloud`, `23step-ee`) renders Badge Relay card & mint form on `/app/account`
    - Enterprise `sh-enterprise` (`STEP23_EDITION=enterprise`, `23step-ee`) configured with mock OpenAI-compatible BYOK LLM
      and the Enterprise `sr_` relay key pinned to `https://23step.internal.corp`
    - 1-click activation of LastLook + CR Badges (`pr_sync`), recording a coding-agent session,
      triggering LastLook BYOK synthesis -> verifies mock LLM received Bearer BYOK key & LastLook doc reaches `ready`
    - Calls `GET /runs/<id>/feedback` -> confirms relayed `lastlook_badge_url` and `lastlook_url`
    - Public unauthenticated fetch of `/x/{id}/badge.svg` (200, `image/svg+xml`, sandbox CSP, ETag + `304`, score `94`)
    - Public unauthenticated click of `/x/{id}` (`302 Found`, `Referrer-Policy: no-referrer`, `Location: https://23step.internal.corp/c/<share>`)
    - Base URL update (`https://23step-v2.internal.corp`) updates historical redirects immediately
    - Open-redirect defense (`PUT /v1/relay/badges` with `https://evil.example/phish` -> `400`)
    - Key revocation (`POST /app/relay-keys/{id}/revoke`) immediately returns `404` on `/x/{id}`
"""

from __future__ import annotations

import glob
import http.server
import json
import os
import re
import shutil
import socket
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

SQLITE_URL = os.environ["SH_SQLITE_URL"].rstrip("/")
BOOTSTRAP_URL = os.environ["SH_BOOTSTRAP_URL"].rstrip("/")
PG_URL = os.environ["SH_PG_URL"].rstrip("/")
OIDC_URL = os.environ["SH_OIDC_URL"].rstrip("/")
PROXY_UNTRUSTED_URL = os.environ["SH_PROXY_UNTRUSTED_URL"].rstrip("/")
PROXY_TRUSTED_URL = os.environ["SH_PROXY_TRUSTED_URL"].rstrip("/")
CLOUD_RELAY_URL = os.environ["SH_CLOUD_RELAY_URL"].rstrip("/")
ENTERPRISE_URL = os.environ["SH_ENTERPRISE_URL"].rstrip("/")
MOCK_LLM_URL = os.environ["SH_MOCK_LLM_URL"].rstrip("/")

RELAY_COOKIE = os.environ["SH_RELAY_COOKIE"]
RELAY_KEY_ID = os.environ["SH_RELAY_KEY_ID"]
RELAY_KEY = os.environ["SH_RELAY_KEY"]
PERSIST_OUT = os.environ.get("SH_PERSIST_OUT", "")

HOME = Path(os.environ["HOME"])


def log(msg: str) -> None:
    print(f"[selfhost-e2e] {msg}", flush=True)


class NoRedirectHandler(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


NO_REDIRECT_OPENER = urllib.request.build_opener(NoRedirectHandler())


def http_req(
    method: str,
    url: str,
    *,
    json_body: dict | None = None,
    raw_body: bytes | None = None,
    headers: dict[str, str] | None = None,
    cookie: str = "",
    follow_redirects: bool = False,
    timeout: float = 15.0,
) -> tuple[int, dict[str, str], list[str], bytes]:
    hdrs = dict(headers or {})
    if cookie:
        hdrs["Cookie"] = cookie
    data = raw_body
    if json_body is not None:
        data = json.dumps(json_body).encode("utf-8")
        hdrs.setdefault("Content-Type", "application/json")
        hdrs.setdefault("Accept", "application/json")
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    opener = urllib.request.build_opener() if follow_redirects else NO_REDIRECT_OPENER
    try:
        with opener.open(req, timeout=timeout) as resp:
            set_cookies = resp.headers.get_all("Set-Cookie") or []
            return resp.status, {k.lower(): v for k, v in resp.headers.items()}, set_cookies, resp.read()
    except urllib.error.HTTPError as e:
        set_cookies = e.headers.get_all("Set-Cookie") or [] if e.headers else []
        return e.code, {k.lower(): v for k, v in (e.headers.items() if e.headers else [])}, set_cookies, e.read()


def merge_cookies(existing: str, set_cookies: list[str]) -> str:
    jar: dict[str, str] = {}
    for part in existing.split(";"):
        part = part.strip()
        if "=" in part:
            k, v = part.split("=", 1)
            jar[k.strip()] = v.strip()
    for sc in set_cookies:
        pair = sc.split(";", 1)[0].strip()
        if "=" in pair:
            k, v = pair.split("=", 1)
            jar[k.strip()] = v.strip()
    return "; ".join(f"{k}={v}" for k, v in jar.items())


def extract_cookie_header(set_cookies: list[str]) -> str:
    return merge_cookies("", set_cookies)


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


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class LoopbackTCPProxy:
    """Forwards 127.0.0.1:<local_port> -> <remote_host>:<remote_port>.

    Allows the `23step` CLI (which enforces https:// or loopback http:// for security)
    to talk to self-hosted Docker containers on the isolated bridge network without
    relaxing any CLI URL safety checks.
    """

    def __init__(self, remote_url: str) -> None:
        parsed = urllib.parse.urlparse(remote_url)
        self.remote_host = parsed.hostname or "127.0.0.1"
        self.remote_port = parsed.port or (443 if parsed.scheme == "https" else 80)
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.sock.bind(("127.0.0.1", 0))
        self.local_port = self.sock.getsockname()[1]
        self.url = f"http://127.0.0.1:{self.local_port}"
        self._stop = threading.Event()
        self.sock.listen(64)
        self.sock.settimeout(0.3)
        self._thread = threading.Thread(target=self._accept_loop, daemon=True)
        self._thread.start()

    def _pipe(self, src: socket.socket, dst: socket.socket) -> None:
        try:
            while not self._stop.is_set():
                chunk = src.recv(16384)
                if not chunk:
                    break
                dst.sendall(chunk)
        except Exception:
            pass
        finally:
            try:
                dst.shutdown(socket.SHUT_WR)
            except Exception:
                pass

    def _handle(self, client: socket.socket) -> None:
        try:
            upstream = socket.create_connection((self.remote_host, self.remote_port), timeout=5.0)
        except Exception:
            client.close()
            return
        t1 = threading.Thread(target=self._pipe, args=(client, upstream), daemon=True)
        t2 = threading.Thread(target=self._pipe, args=(upstream, client), daemon=True)
        t1.start()
        t2.start()
        t1.join()
        t2.join()
        client.close()
        upstream.close()

    def _accept_loop(self) -> None:
        while not self._stop.is_set():
            try:
                client, _ = self.sock.accept()
            except socket.timeout:
                continue
            except OSError:
                break
            threading.Thread(target=self._handle, args=(client,), daemon=True).start()

    def close(self) -> None:
        self._stop.set()
        try:
            self.sock.close()
        except Exception:
            pass


def find_chromium_binary() -> str:
    pw_root = Path(os.environ.get("PLAYWRIGHT_BROWSERS_PATH", "/opt/ms-playwright"))
    patterns = [
        str(pw_root / "chromium_headless_shell-*" / "chrome-linux" / "headless_shell"),
        str(pw_root / "chromium_headless_shell-*" / "chrome-linux64" / "chrome-headless-shell"),
        str(pw_root / "chromium-*" / "chrome-linux" / "chrome"),
        str(pw_root / "chromium-*" / "chrome-linux64" / "chrome"),
    ]
    for pat in patterns:
        for m in sorted(glob.glob(pat)):
            if os.access(m, os.X_OK):
                return m
    raise AssertionError(f"Could not find Playwright Chromium binary under {pw_root}")


def extract_claude_hook_cmd() -> str:
    cfg = json.loads((HOME / ".claude" / "settings.json").read_text(encoding="utf-8"))
    for item in cfg["hooks"]["UserPromptSubmit"]:
        for h in item.get("hooks", []):
            if "step23" in h.get("command", ""):
                return h["command"]
    raise AssertionError("Claude 23step hook command not found")


def setup_local_admin_and_mint_key(base_url: str, email: str, password: str, name: str) -> tuple[str, str]:
    """Completes first-run `/auth/local/setup`, verifies fail-closed lock, and mints a read+write API key."""
    # Visiting / redirects to /auth/local
    code, hdrs, _, _ = http_req("GET", f"{base_url}/", headers={"Accept": "text/html"})
    assert code == 302 and hdrs.get("location", "").startswith("/auth/local"), f"GET / -> {code} loc={hdrs.get('location')}"

    # GET /auth/local serves setup page
    code, _, _, body = http_req("GET", f"{base_url}/auth/local", headers={"Accept": "text/html"})
    assert code == 200 and b"/auth/local/setup" in body, f"GET /auth/local -> {code}"

    # POST /auth/local/setup creates initial admin
    code, _, set_cookies, body = http_req(
        "POST",
        f"{base_url}/auth/local/setup",
        json_body={"email": email, "password": password, "display_name": name},
    )
    assert code == 201, f"POST /auth/local/setup -> {code}: {body!r}"
    cookie = extract_cookie_header(set_cookies)
    assert cookie, "Expected session cookie from /auth/local/setup"

    # Second setup MUST fail closed with 403
    code, _, _, _ = http_req(
        "POST",
        f"{base_url}/auth/local/setup",
        json_body={"email": "attacker@evil.test", "password": "attacker-password"},
    )
    assert code == 403, f"Expected 403 on second /auth/local/setup, got {code}"

    # Wrong password MUST return 401
    code, _, _, _ = http_req(
        "POST",
        f"{base_url}/auth/local",
        json_body={"email": email, "password": "wrong-password-123"},
    )
    assert code == 401, f"Expected 401 on wrong password, got {code}"

    # Correct password login returns 200 and resolves /auth/me
    code, _, login_cookies, body = http_req(
        "POST",
        f"{base_url}/auth/local",
        json_body={"email": email, "password": password},
    )
    assert code == 200, f"POST /auth/local -> {code}: {body!r}"
    cookie = extract_cookie_header(login_cookies) or cookie

    code, _, _, me_body = http_req("GET", f"{base_url}/auth/me", cookie=cookie)
    assert code == 200 and email.encode() in me_body, f"GET /auth/me -> {code}: {me_body!r}"

    # Mint scoped read+write API key via POST /app/keys
    code, _, _, key_body = http_req(
        "POST",
        f"{base_url}/app/keys",
        cookie=cookie,
        headers={"Sec-Fetch-Site": "same-origin"},
        json_body={"name": "e2e-cli-key", "scopes": ["runs:read", "runs:write"]},
    )
    assert code == 201, f"POST /app/keys -> {code}: {key_body!r}"
    token = json.loads(key_body.decode("utf-8"))["token"]
    assert token, f"Missing token in POST /app/keys response: {key_body!r}"
    return cookie, token


def verify_authenticated_mcp(base_url: str, api_key: str, run_id: str) -> None:
    # Unauthenticated MCP MUST return 401
    code, _, _, _ = http_req(
        "POST",
        f"{base_url}/mcp",
        json_body={"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2025-11-25"}},
    )
    assert code == 401, f"Expected 401 on unauthenticated self-host /mcp, got {code}"

    auth_hdr = {"Authorization": f"Bearer {api_key}"}
    code, _, _, body = http_req(
        "POST",
        f"{base_url}/mcp",
        headers=auth_hdr,
        json_body={"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2025-11-25"}},
    )
    assert code == 200, f"MCP initialize -> {code}: {body!r}"

    code, _, _, body = http_req(
        "POST",
        f"{base_url}/mcp",
        headers=auth_hdr,
        json_body={"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
    )
    assert code == 200, f"MCP tools/list -> {code}: {body!r}"
    names = {t["name"] for t in json.loads(body.decode("utf-8"))["result"]["tools"]}
    assert {"get_run_summary", "inspect_step", "search_run_logs", "get_step_image"}.issubset(names), names

    code, _, _, body = http_req(
        "POST",
        f"{base_url}/mcp",
        headers=auth_hdr,
        json_body={
            "jsonrpc": "2.0",
            "id": 3,
            "method": "tools/call",
            "params": {"name": "get_run_summary", "arguments": {"run_id": run_id}},
        },
    )
    assert code == 200, f"MCP get_run_summary -> {code}: {body!r}"
    res = json.loads(body.decode("utf-8"))["result"]
    assert res.get("isError") is not True, f"MCP get_run_summary error: {res}"


def record_turn_via_cli_hooks(loopback_url: str, api_key: str, repo_dir: Path, session_id: str, prompt: str) -> str:
    """Runs real installed Claude Code hooks pointed at a self-hosted server and returns run_id."""
    claude_cmd = extract_claude_hook_cmd()
    hook_env = {
        "STEP23_NO_DAEMON": "1",
        "STEP23_DISABLE_AUTO_UPDATE": "1",
        "STEP23_OTEL_ENDPOINT": loopback_url,
        "STEP23_OTEL_KEY": api_key,
    }
    for payload in (
        {
            "hook_event_name": "UserPromptSubmit",
            "session_id": session_id,
            "cwd": str(repo_dir),
            "prompt": prompt,
        },
        {
            "hook_event_name": "PostToolUse",
            "session_id": session_id,
            "cwd": str(repo_dir),
            "tool_name": "Bash",
            "tool_input": {"command": "git status && pytest -q && git push origin feat/e2e"},
            "tool_response": {"stdout": "3 passed\nTo github.com:acme/app.git\n * [new branch] feat/e2e -> feat/e2e", "exit_code": 0},
        },
        {
            "hook_event_name": "Stop",
            "session_id": session_id,
            "cwd": str(repo_dir),
            "last_assistant_message": "All tests passed and pushed branch feat/e2e.",
        },
    ):
        run_cmd(claude_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=json.dumps(payload))

    # Claude hooks namespace session_id as `claude-agent-<session_id>`.
    return f"claude-agent-{session_id}"


def verify_codestamp_pr_via_cli_hooks(
    loopback_url: str,
    api_key: str,
    repo_dir: Path,
    session_id: str,
    pr_url: str,
    initial_body: str,
    expect_relayed_base: str = "",
) -> tuple[str, str, str]:
    """Exercises real installed Claude Code hooks making a PR with CodeStamp (`gh pr create --fill`)
    and verifies a single live CodeStamp card is stamped onto the PR body idempotently."""
    claude_cmd = extract_claude_hook_cmd()
    tmp_dir = Path(tempfile.mkdtemp(prefix="sh-codestamp-pr-"))
    try:
        pr_body_file = tmp_dir / "pr_body.md"
        edit_cnt_file = tmp_dir / "edit_count.txt"
        pr_body_file.write_text(initial_body, encoding="utf-8")
        edit_cnt_file.write_text("0", encoding="utf-8")

        mock_gh = tmp_dir / "gh"
        mock_gh.write_text(
            """#!/usr/bin/env python3
import os, sys
body_file = os.environ["MOCK_PR_BODY_FILE"]
cnt_file = os.environ["MOCK_EDIT_COUNT_FILE"]
args = sys.argv[1:]
if len(args) >= 2 and args[0] == "pr" and args[1] == "view":
    with open(body_file, "r", encoding="utf-8") as f:
        sys.stdout.write(f.read())
    sys.exit(0)
if len(args) >= 2 and args[0] == "pr" and args[1] == "edit":
    with open(body_file, "w", encoding="utf-8") as f:
        f.write(sys.stdin.read())
    with open(cnt_file, "r", encoding="utf-8") as f:
        c = int((f.read() or "0").strip())
    with open(cnt_file, "w", encoding="utf-8") as f:
        f.write(str(c + 1))
    sys.exit(0)
sys.exit(1)
""",
            encoding="utf-8",
        )
        os.chmod(mock_gh, 0o755)

        hook_env = {
            "STEP23_NO_DAEMON": "1",
            "STEP23_DISABLE_DAEMON": "1",
            "STEP23_NO_WATCHER": "1",
            "STEP23_DISABLE_AUTO_UPDATE": "1",
            "STEP23_SYNC_EXPORT": "1",
            "STEP23_FEEDBACK_SEQ_FRESH_SEC": "0",
            "STEP23_API": loopback_url,
            "STEP23_OTEL_ENDPOINT": loopback_url,
            "STEP23_OTEL_KEY": api_key,
            "STEP23_GH_BIN": str(mock_gh),
            "MOCK_PR_BODY_FILE": str(pr_body_file),
            "MOCK_EDIT_COUNT_FILE": str(edit_cnt_file),
        }

        turn_start_out = run_cmd(
            claude_cmd,
            shell=True,
            cwd=repo_dir,
            env=hook_env,
            stdin_text=json.dumps(
                {
                    "hook_event_name": "UserPromptSubmit",
                    "session_id": session_id,
                    "cwd": str(repo_dir),
                    "prompt": "Commit changes and create a PR with CodeStamp",
                }
            ),
        ).stdout
        assert "[23step CodeStamp]" in turn_start_out, (
            f"Expected [23step CodeStamp] instruction on UserPromptSubmit, got: {turn_start_out!r}"
        )

        post_payload = json.dumps(
            {
                "hook_event_name": "PostToolUse",
                "session_id": session_id,
                "cwd": str(repo_dir),
                "tool_name": "Bash",
                "tool_input": {"command": "gh pr create --fill"},
                "tool_response": {"stdout": pr_url + "\n", "stderr": "", "exit_code": 0},
            }
        )
        run_cmd(claude_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=post_payload)
        # Replay the same PostToolUse event -> must be strictly idempotent (1 edit total).
        run_cmd(claude_cmd, shell=True, cwd=repo_dir, env=hook_env, stdin_text=post_payload)
        run_cmd(
            claude_cmd,
            shell=True,
            cwd=repo_dir,
            env=hook_env,
            stdin_text=json.dumps(
                {
                    "hook_event_name": "Stop",
                    "session_id": session_id,
                    "cwd": str(repo_dir),
                    "last_assistant_message": f"Opened PR {pr_url}",
                }
            ),
        )

        edit_count = int(edit_cnt_file.read_text(encoding="utf-8").strip() or "0")
        pr_body = pr_body_file.read_text(encoding="utf-8")
        assert edit_count == 1, f"Expected exactly 1 idempotent gh pr edit, got {edit_count}; body:\n{pr_body}"
        matches = re.findall(r"\[!\[23step CodeStamp\]\(([^)]+)\)\]\(([^)]+)\)", pr_body)
        assert len(matches) == 1, f"Expected exactly 1 CodeStamp card in PR body, got {len(matches)}:\n{pr_body}"
        svg_url, step_url = matches[0]
        if expect_relayed_base:
            rel_base = expect_relayed_base.rstrip("/")
            assert svg_url.startswith(f"{rel_base}/x/") and svg_url.endswith("/badge.svg"), (
                f"Expected relayed badge URL on {rel_base}/x/..., got svg={svg_url!r} body:\n{pr_body}"
            )
            assert step_url.startswith(f"{rel_base}/x/"), (
                f"Expected relayed redirect URL on {rel_base}/x/..., got step={step_url!r} body:\n{pr_body}"
            )
            assert loopback_url not in pr_body, f"Internal loopback URL leaked into relayed PR body:\n{pr_body}"
        else:
            assert svg_url.endswith("/codestamp.svg"), f"Expected direct /codestamp.svg URL, got {svg_url!r}"
            assert "/badge.svg" not in pr_body and "/preview.svg" not in pr_body and "/badge/replay.svg" not in pr_body, (
                f"Unexpected legacy badge URL in CodeStamp PR body:\n{pr_body}"
            )
        return svg_url, step_url, pr_body
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)


def find_run_id_for_session(base_url: str, cookie: str, session_id: str) -> tuple[str, str]:
    """Resolves (run_id, share_id) for a recorded session via `/app/sessions/<session_id>` JSON."""
    deadline = time.time() + 12.0
    last_status = 0
    while time.time() < deadline:
        code, _, _, body = http_req(
            "GET",
            f"{base_url}/app/sessions/{urllib.parse.quote(session_id)}",
            cookie=cookie,
            headers={"Accept": "application/json"},
        )
        last_status = code
        if code == 200:
            doc = json.loads(body.decode("utf-8"))
            runs = doc.get("runs") or []
            if runs:
                return str(runs[0].get("id", "")), str(runs[0].get("share_id", ""))
        time.sleep(0.3)
    raise AssertionError(f"Could not find recorded run for session {session_id} on {base_url} (last HTTP {last_status})")


def verify_selfhost_browser_search_e2e(
    base_url: str,
    cookie: str,
    *,
    label: str,
    session_id: str,
    run_id: str,
    share_id: str,
    prompt_phrase: str,
    cdp_session_id: str = "",
    cdp_run_id: str = "",
) -> None:
    """Browser E2E via Playwright Chromium for searching Sessions, Runs, and Replays on a self-hosted container."""
    # Dismiss onboarding wizard if armed for a freshly bootstrapped admin account.
    http_req(
        "POST",
        f"{base_url}/app/onboarding/wizard",
        cookie=cookie,
        headers={"Sec-Fetch-Site": "same-origin"},
        json_body={"action": "complete"},
    )

    pw_cookies = []
    for part in cookie.split(";"):
        part = part.strip()
        if "=" in part:
            k, v = part.split("=", 1)
            pw_cookies.append({"name": k.strip(), "value": v.strip(), "url": base_url})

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
            context = browser.new_context(viewport={"width": 1440, "height": 900})
            if pw_cookies:
                context.add_cookies(pw_cookies)
            page = context.new_page()

            def wait_js(fn: str, arg=None, timeout: float = 15.0) -> None:
                deadline = time.time() + timeout
                last_err: Exception | None = None
                while time.time() < deadline:
                    try:
                        if page.evaluate(fn, arg):
                            return
                        last_err = None
                    except Exception as exc:
                        last_err = exc
                    time.sleep(0.08)
                raise AssertionError(
                    f"{label}: timed out waiting for JS condition ({fn}) on {page.url!r} (last_err={last_err!r})"
                )

            def submit_search(form_sel: str, query: str, scope: str = "") -> None:
                page.fill(f'{form_sel} input[name="q"]', query)
                scope_loc = page.locator(f'{form_sel} select[name="in"]')
                if scope_loc.count() > 0:
                    scope_loc.select_option(scope)
                page.click(f'{form_sel} button[type="submit"]')

            # 1. Sessions search (/app/sessions): exact phrase, in=prompts vs everything, syntax guide, optional has:screenshots, click-through.
            page.goto(f"{base_url}/app/sessions", wait_until="domcontentloaded")
            page.wait_for_selector(".session-card", timeout=15000)

            exact_q = f'"{prompt_phrase}"'
            submit_search("#sessions-filter-form", exact_q)
            wait_js(
                "([q, sid]) => new URLSearchParams(location.search).get('q') === q"
                " && document.querySelectorAll('.session-card').length === 1"
                " && !!document.querySelector(`.session-card[data-session-id=\"${sid}\"]`)",
                [exact_q, session_id],
            )
            assert page.locator(".session-search-hit mark").count() >= 1, f"{label}: missing <mark> on /app/sessions"
            assert page.locator("details.search-syntax-pop").count() == 1, f"{label}: missing search syntax guide on /app/sessions"

            # Scope `in=prompts` skips terms present only in tool args / assistant response ("feat/e2e").
            submit_search("#sessions-filter-form", "feat/e2e", "prompts")
            wait_js(
                "() => new URLSearchParams(location.search).get('in') === 'prompts'"
                " && document.querySelector('.empty h2') !== null",
            )
            submit_search("#sessions-filter-form", "feat/e2e", "")
            wait_js(
                "(sid) => (new URLSearchParams(location.search).get('in') || '') === ''"
                " && !!document.querySelector(`.session-card[data-session-id=\"${sid}\"]`)",
                session_id,
            )

            if cdp_session_id:
                submit_search("#sessions-filter-form", "has:screenshots", "")
                wait_js(
                    "(sid) => new URLSearchParams(location.search).get('q') === 'has:screenshots'"
                    " && !!document.querySelector(`.session-card[data-session-id=\"${sid}\"]`)",
                    cdp_session_id,
                )

            # Click-through from /app/sessions search -> /app/sessions/{session_id}?q=...
            submit_search("#sessions-filter-form", exact_q, "")
            wait_js(
                "([q, sid]) => new URLSearchParams(location.search).get('q') === q"
                " && !!document.querySelector(`.session-card[data-session-id=\"${sid}\"]`)",
                [exact_q, session_id],
            )
            page.click(f'.session-card[data-session-id="{session_id}"] .session-title a')
            wait_js(
                "() => document.querySelector('.session-detail-query-bar') !== null"
                " && document.querySelectorAll('.search-hit mark').length >= 1",
            )

            # 2. Runs search (/app/runs): Cards + List layout preserving q, tool/response search, click-through to replay.
            page.goto(f"{base_url}/app/runs", wait_until="domcontentloaded")
            page.wait_for_selector(".step-card", timeout=15000)

            submit_search("#steps-filter-form", "tool:Bash", "")
            wait_js(
                "(rid) => new URLSearchParams(location.search).get('q') === 'tool:Bash'"
                " && !!document.querySelector(`li.step-card[data-run-id=\"${rid}\"]`)",
                run_id,
            )
            assert page.locator(".search-hit mark").count() >= 1, f"{label}: missing .search-hit <mark> on /app/runs cards"

            page.click('.layout-seg a[href*="layout=list"]')
            wait_js(
                "(rid) => new URLSearchParams(location.search).get('layout') === 'list'"
                " && new URLSearchParams(location.search).get('q') === 'tool:Bash'"
                " && !!document.querySelector(`tr.step-row[data-run-id=\"${rid}\"]`)"
                " && document.querySelectorAll('.list-step-sub mark').length >= 1",
                run_id,
            )

            if cdp_run_id:
                submit_search("#steps-filter-form", "has:screenshots", "")
                wait_js(
                    "(rid) => new URLSearchParams(location.search).get('q') === 'has:screenshots'"
                    " && !!document.querySelector(`tr.step-row[data-run-id=\"${rid}\"]`)",
                    cdp_run_id,
                )

            submit_search("#steps-filter-form", '"pushed branch feat/e2e"', "")
            wait_js(
                "(rid) => new URLSearchParams(location.search).get('q') === '\"pushed branch feat/e2e\"'"
                " && !!document.querySelector(`tr.step-row[data-run-id=\"${rid}\"]`)",
                run_id,
            )
            page.click(f'tr.step-row[data-run-id="{run_id}"] a.list-step-title')

            # 3. Replay search (/s/{share_id}): propagated ?q=, match counter, field syntax, Raw view sync, zero-match, clear.
            expected_path = f"/s/{share_id}" if share_id else f"/app/runs/{run_id}"
            wait_js(
                "(expPath) => (location.pathname === expPath || location.pathname.startsWith('/s/'))"
                " && !!window.__step && !!document.getElementById('stepsearch')"
                " && document.getElementById('stepsearch').value === '\"pushed branch feat/e2e\"'"
                " && !document.getElementById('searchcount').hidden",
                expected_path,
            )
            assert page.locator("#markers .marker-bar.is-match").count() >= 1, f"{label}: missing matching markers in replay"

            page.fill("#stepsearch", "tool:Bash")
            wait_js(
                "() => !document.getElementById('searchcount').hidden"
                " && document.querySelectorAll('#markers .marker-bar.is-match').length >= 1",
            )

            page.click("#mode-text")
            wait_js(
                "() => window.__step.view === 'raw'"
                " && document.getElementById('textfilter').value === 'tool:Bash'"
                " && document.querySelectorAll('#textlist .text-entry').length >= 1"
                " && document.querySelectorAll('#textlist mark').length >= 1",
            )

            page.fill("#stepsearch", "zzz_no_such_match_999")
            wait_js(
                "() => document.getElementById('searchcount').textContent === '0 matches'"
                " && document.getElementById('searchcount').classList.contains('is-zero')",
            )

            page.click("#searchclear")
            wait_js(
                "() => document.getElementById('searchcount').hidden"
                " && !new URLSearchParams(location.search).get('q')",
            )
        finally:
            browser.close()
    log(f"  Verified browser E2E search across Sessions, Runs, and Replays ({label}).")


def verify_selfhost_launch_e2e(
    base_url: str,
    proxy_url: str,
    cookie: str,
    telemetry_key: str,
    repo_dir: Path,
    host_label: str,
    label: str,
) -> None:
    """Verifies Remote Launch end-to-end against a self-hosted server (SQLite or Postgres forced RLS).

    Covers `sessions:launch` scope isolation, compiled `23step reconcile` opt-in & `--allowed-workspaces`,
    live `--watch --enable-launches` execution with secret redaction & basename-only log_path,
    Playwright `/app/launch` live status & Cancel button, and org-admin `launches_disabled` policy toggle.
    """
    # 1. Seed deterministic host/harness/workspace via POST /runs/reconcile.
    reconcile_seed = {
        "hostname": host_label,
        "sessions": [
            {
                "harness": "claude",
                "session_id": f"claude-agent-sh-launch-{label}",
                "conversation_id": f"sh-launch-{label}",
                "session_title": f"Self-host launch seed ({label})",
                "workspace": str(repo_dir),
                "hostname": host_label,
                "create_missing_runs": True,
                "runs": [
                    {
                        "prompt": f"Self-host launch seed ({label})",
                        "model": "claude-sonnet-4-6",
                        "create_if_missing": True,
                        "finalized": True,
                        "steps": [
                            {"key": "s1", "kind": "thought", "text": "seed step", "status": "ok"},
                            {"key": "s2", "kind": "assistant_response", "text": f"SELFHOST_SEED_{label}", "status": "ok"},
                        ],
                    }
                ],
            }
        ],
    }
    code, _, _, body = http_req(
        "POST",
        f"{base_url}/runs/reconcile",
        headers={"Authorization": f"Bearer {telemetry_key}"},
        json_body=reconcile_seed,
    )
    assert code == 200, f"[{label}] seed /runs/reconcile -> {code}: {body!r}"

    def fetch_launch_data() -> dict:
        c, _, _, raw = http_req("GET", f"{base_url}/app/launch/data", cookie=cookie, headers={"Accept": "application/json"})
        assert c == 200, f"[{label}] GET /app/launch/data -> {c}: {raw!r}"
        return json.loads(raw.decode("utf-8"))

    init_data = fetch_launch_data()
    host_rec = next((h for h in (init_data.get("hosts") or []) if h.get("hostname") == host_label), None)
    assert host_rec is not None, f"[{label}] seeded host {host_label} missing from /app/launch/data: {init_data}"
    assert host_rec.get("daemon_online") is False, f"[{label}] expected offline host before heartbeat: {host_rec}"

    # 2. Telemetry-only key (missing `sessions:launch`) MUST be rejected with 403 on create & claim.
    code, _, _, body = http_req(
        "POST",
        f"{base_url}/app/launch",
        headers={"Authorization": f"Bearer {telemetry_key}"},
        json_body={"hostname": host_label, "harness": "claude", "workspace": str(repo_dir), "prompt": "blocked by scope"},
    )
    assert code == 403, f"[{label}] telemetry key POST /app/launch expected 403, got {code}: {body!r}"
    code, _, _, body = http_req(
        "POST",
        f"{base_url}/sessions/launches/claim",
        headers={"Authorization": f"Bearer {telemetry_key}"},
        json_body={"hostname": host_label, "machine_id": "m_scope_check_1234"},
    )
    assert code == 403, f"[{label}] telemetry key claim expected 403, got {code}: {body!r}"

    # 3. Mint a dedicated `sessions:launch`-scoped key.
    code, _, _, key_body = http_req(
        "POST",
        f"{base_url}/app/keys",
        cookie=cookie,
        headers={"Sec-Fetch-Site": "same-origin"},
        json_body={"name": f"e2e-launch-{label}", "scopes": ["runs:read", "runs:write", "sessions:launch"]},
    )
    assert code == 201, f"[{label}] POST /app/keys (sessions:launch) -> {code}: {key_body!r}"
    launch_key = json.loads(key_body.decode("utf-8"))["token"]
    assert launch_key, f"[{label}] missing launch key token"

    # 4. Stage a mock `claude` CLI binary that echoes a marker + dynamically built synthetic secret.
    launch_work = Path(tempfile.mkdtemp(prefix=f"sh-launch-{label}-"))
    try:
        mock_bin = launch_work / "bin"
        other_ws = launch_work / "other-ws"
        state_dir = launch_work / "state"
        mock_bin.mkdir(parents=True)
        other_ws.mkdir(parents=True)
        state_dir.mkdir(parents=True)

        marker = f"SELFHOST_LAUNCH_OK_{label.upper()}"
        synthetic_secret = "ghp" + "_" + "9876543210zyxwvutsrqponmlkjihgfedcbaABCD"
        mock_claude = mock_bin / "claude"
        mock_claude.write_text(
            "#!/bin/sh\n"
            "set -eu\n"
            f'echo "{marker}"\n'
            'echo "PWD=$(pwd)"\n'
            'echo "LEAK=${E2E_SYNTHETIC_SECRET:-}"\n'
            'printf "ARGS=%s\\n" "$*"\n',
            encoding="utf-8",
        )
        os.chmod(mock_claude, 0o755)

        tok_file = state_dir / "launch-key"
        tok_file.write_text(launch_key + "\n", encoding="utf-8")
        os.chmod(tok_file, 0o600)

        daemon_env = {
            "PATH": f"{mock_bin}:{os.environ.get('PATH', '')}",
            "STEP23_DISABLE_AUTO_UPDATE": "1",
            "E2E_SYNTHETIC_SECRET": synthetic_secret,
        }
        base_rec_cmd = [
            "23step",
            "reconcile",
            "--api",
            proxy_url,
            "--token-file",
            str(tok_file),
            "--hostname",
            host_label,
            "--state-dir",
            str(state_dir),
        ]

        def queue_job(prompt_text: str) -> str:
            c, _, _, raw = http_req(
                "POST",
                f"{base_url}/app/launch",
                cookie=cookie,
                headers={"Sec-Fetch-Site": "same-origin"},
                json_body={
                    "hostname": host_label,
                    "harness": "claude",
                    "workspace": str(repo_dir),
                    "permission_mode": "default",
                    "prompt": prompt_text,
                },
            )
            assert c == 201, f"[{label}] POST /app/launch -> {c}: {raw!r}"
            return json.loads(raw.decode("utf-8"))["launch"]["id"]

        def find_job(jid: str) -> dict:
            data = fetch_launch_data()
            j = next((x for x in (data.get("launches") or []) if x.get("id") == jid), None)
            assert j is not None, f"[{label}] launch {jid} missing from /app/launch/data"
            return j

        # 4a. Default reconcile (no `--enable-launches`) must claim 0 jobs.
        job1_id = queue_job(f"Allowlist guard check ({label})")
        p_off = run_cmd(base_rec_cmd + ["--json"], env=daemon_env)
        assert json.loads(p_off.stdout.strip().splitlines()[-1]).get("launches_claimed", 0) == 0
        assert find_job(job1_id)["status"] == "pending"

        # 4b. `--allowed-workspaces <other_ws>` claims job 1 and fails it immediately.
        p_deny = run_cmd(
            base_rec_cmd + ["--enable-launches", "--allowed-workspaces", str(other_ws), "--json"],
            env=daemon_env,
        )
        st_deny = json.loads(p_deny.stdout.strip().splitlines()[-1])
        assert st_deny.get("launches_claimed", 0) == 1 and st_deny.get("launches_started", 0) == 0, st_deny
        j1 = find_job(job1_id)
        assert j1["status"] == "failed" and "allowed workspaces" in (j1.get("error") or "").lower(), j1

        # 4c. Live `23step reconcile --watch --enable-launches --allowed-workspaces <repo_dir>` executes job 2!
        job2_prompt = f"Live self-host daemon execution ({label})"
        job2_id = queue_job(job2_prompt)
        watch_proc = subprocess.Popen(
            base_rec_cmd
            + [
                "--watch",
                "--interval",
                "400ms",
                "--idle-exit",
                "30s",
                "--enable-launches",
                "--allowed-workspaces",
                str(repo_dir),
            ],
            env={**os.environ, **daemon_env},
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        try:
            j2 = None
            deadline = time.time() + 25.0
            while time.time() < deadline:
                cand = find_job(job2_id)
                if cand.get("status") in ("completed", "failed"):
                    j2 = cand
                    break
                time.sleep(0.2)
            assert j2 is not None, f"[{label}] daemon watch launch {job2_id} timed out"
            assert j2["status"] == "completed", f"[{label}] launch failed: {j2}"
            tail = j2.get("output_tail") or ""
            assert marker in tail, f"[{label}] expected {marker!r} in output_tail, got:\n{tail}"
            assert str(repo_dir) in tail, f"[{label}] expected workspace cwd in output_tail, got:\n{tail}"
            assert synthetic_secret not in tail, f"[{label}] synthetic secret was NOT redacted in output_tail!"
            assert j2.get("log_path") and "/" not in j2["log_path"], f"[{label}] expected basename-only log_path, got {j2.get('log_path')!r}"
        finally:
            watch_proc.terminate()
            try:
                watch_proc.wait(timeout=5)
            except Exception:
                watch_proc.kill()

        after_data = fetch_launch_data()
        host_online = next((h for h in (after_data.get("hosts") or []) if h.get("hostname") == host_label), None)
        assert host_online is not None and host_online.get("daemon_online") is True, host_online
        assert host_online.get("daemon_cli_version"), host_online
        assert (host_online.get("daemon_machine_id") or "").startswith("m_"), host_online

        # 5. Playwright Chromium UI verification on `/app/launch` and `/app/settings` org policy toggle.
        cancel_prompt = f"Pending UI cancel check ({label})"
        job3_id = queue_job(cancel_prompt)

        pw_cookies = []
        for part in cookie.split(";"):
            part = part.strip()
            if "=" in part:
                ck_name, ck_val = part.split("=", 1)
                pw_cookies.append({"name": ck_name.strip(), "value": ck_val.strip(), "url": proxy_url})

        with sync_playwright() as p:
            browser = p.chromium.launch(headless=True, args=["--no-sandbox", "--disable-dev-shm-usage"])
            try:
                ctx = browser.new_context(viewport={"width": 1280, "height": 860})
                ctx.add_cookies(pw_cookies)
                page = ctx.new_page()

                # Verify completed job & online host, then cancel job 3 from the browser UI.
                page.goto(f"{proxy_url}/app/launch", wait_until="domcontentloaded")
                page.wait_for_function(
                    "(want) => document.getElementById('launch-host-label') && document.getElementById('launch-host-label').textContent.trim().length > 0",
                    timeout=15000,
                )
                done_row = page.locator("#launch-history .launch-job", has_text=job2_prompt).first
                done_row.wait_for(state="visible", timeout=10000)
                done_row.locator(".launch-badge.st-completed").wait_for(state="visible", timeout=5000)

                c_row = page.locator("#launch-history .launch-job", has_text=cancel_prompt).first
                c_row.wait_for(state="visible", timeout=10000)
                c_row.get_by_role("button", name="Cancel", exact=True).click()
                c_row.locator(".launch-badge.st-canceled").wait_for(state="visible", timeout=10000)
                assert find_job(job3_id)["status"] == "canceled"

                # Org admin disables Remote Launch in `/app/settings` -> verify `/app/launch` banner & 403.
                page.goto(f"{proxy_url}/app/settings", wait_until="domcontentloaded")
                page.wait_for_selector("#settings-launch-policy", timeout=10000)
                page.wait_for_selector("#pref-launches-disabled", state="attached", timeout=10000)
                with page.expect_navigation(wait_until="domcontentloaded", timeout=10000):
                    page.evaluate(
                        """() => {
                            const cb = document.getElementById('pref-launches-disabled');
                            cb.checked = true;
                            cb.closest('form').querySelector('button[type="submit"]').click();
                        }"""
                    )
                assert page.locator("#pref-launches-disabled").is_checked(), f"[{label}] checkbox did not persist checked after POST"

                page.goto(f"{proxy_url}/app/launch", wait_until="domcontentloaded")
                page.wait_for_selector("#launch-disabled-banner:not([hidden])", timeout=10000)
                assert page.locator("#launch-submit").is_disabled(), f"[{label}] submit should be disabled under org policy"

                c_blk, _, _, b_blk = http_req(
                    "POST",
                    f"{base_url}/app/launch",
                    cookie=cookie,
                    headers={"Sec-Fetch-Site": "same-origin"},
                    json_body={"hostname": host_label, "harness": "claude", "workspace": str(repo_dir), "prompt": "blocked by org policy"},
                )
                assert c_blk == 403 and b"disabled" in b_blk.lower(), f"[{label}] expected 403 disabled, got {c_blk}: {b_blk!r}"

                # Restore org policy cleanly so subsequent tests see Launches enabled.
                page.goto(f"{proxy_url}/app/settings", wait_until="domcontentloaded")
                page.wait_for_selector("#settings-launch-policy", timeout=10000)
                page.wait_for_selector("#pref-launches-disabled", state="attached", timeout=10000)
                with page.expect_navigation(wait_until="domcontentloaded", timeout=10000):
                    page.evaluate(
                        """() => {
                            const cb = document.getElementById('pref-launches-disabled');
                            cb.checked = false;
                            cb.closest('form').querySelector('button[type="submit"]').click();
                        }"""
                    )
                assert not page.locator("#pref-launches-disabled").is_checked(), f"[{label}] checkbox did not persist unchecked after POST"
            finally:
                browser.close()

        assert fetch_launch_data().get("launches_disabled") is False, f"[{label}] failed to restore launches_disabled=false"
        log(f"  Verified Remote Launch E2E on {label}: scope guard, daemon --watch, secret redaction, UI cancel & org policy.")
    finally:
        shutil.rmtree(launch_work, ignore_errors=True)


def verify_selfhost_watchtower(base_url: str, cookie: str, api_key: str, run_id: str, share_id: str, label: str) -> None:
    """Exercises Watchtower end-to-end (UI/CSP/CSRF, presets, inventory+MCP, eval+upvote, step flagging) on a self-hosted server."""
    # 1. /app/watchtower renders HTML with CSP and embedded CSRF token.
    code, hdrs, _, html = http_req("GET", f"{base_url}/app/watchtower", cookie=cookie, headers={"Accept": "text/html"})
    assert code == 200 and b"data-wt-root" in html, f"[{label}] GET /app/watchtower -> {code}"
    assert hdrs.get("content-security-policy"), f"[{label}] missing CSP on /app/watchtower"
    m = re.search(r'<script id="watchtower-bootstrap" type="application/json">(.*?)</script>', html.decode("utf-8"), re.S)
    assert m, f"[{label}] watchtower-bootstrap JSON missing"
    boot = json.loads(m.group(1).replace(r"<\/", "</"))
    csrf = boot.get("csrf", "")
    assert csrf and boot.get("can_manage") is True, f"[{label}] unexpected bootstrap: {boot}"

    # 2. Session write WITHOUT CSRF token MUST return 403!
    code, _, _, _ = http_req("POST", f"{base_url}/api/watchtower/policy/preset", cookie=cookie, json_body={"preset": "strict"})
    assert code == 403, f"[{label}] missing CSRF preset change expected 403, got {code}"

    # 3. Apply strict policy & network presets with valid CSRF.
    for ep in ("/api/watchtower/policy/preset", "/api/watchtower/network/preset"):
        code, _, _, body = http_req("POST", f"{base_url}{ep}", cookie=cookie, headers={"X-CSRF-Token": csrf}, json_body={"preset": "strict"})
        assert code == 200, f"[{label}] {ep} -> {code}: {body!r}"

    # 4. Passive inventory upsert + schema drift + read-only MCP tool `list_watchtower_inventory`.
    auth_hdr = {"Authorization": f"Bearer {api_key}"}
    for hsh in ("sha256:selfhost_v1", "sha256:selfhost_v2"):
        code, _, _, body = http_req(
            "POST",
            f"{base_url}/api/watchtower/inventory",
            headers=auth_hdr,
            json_body={"items": [{"kind": "mcp_tool", "server_name": "sh-mcp", "name": "deploy_prod", "schema_hash": hsh, "call_increment": 1}]},
        )
        assert code == 200, f"[{label}] POST inventory -> {code}: {body!r}"
    assert json.loads(body.decode("utf-8")).get("drifted") == 1, body
    code, _, _, mcp_body = http_req(
        "POST",
        f"{base_url}/mcp",
        headers=auth_hdr,
        json_body={"jsonrpc": "2.0", "id": 41, "method": "tools/call", "params": {"name": "list_watchtower_inventory", "arguments": {"drifted_only": True}}},
    )
    assert code == 200 and b"deploy_prod" in mcp_body, f"[{label}] MCP list_watchtower_inventory -> {code}: {mcp_body!r}"

    # 5. Eval triggers DENY alert -> upvote recorded cleanly.
    code, _, _, eval_body = http_req(
        "POST",
        f"{base_url}/api/watchtower/eval",
        headers=auth_hdr,
        json_body={"wait": False, "input": {"session_id": f"wt-{label}", "run_id": run_id, "event_type": "shell_commands", "tool_name": "Bash", "text": "git push --force origin main"}},
    )
    assert code == 200, f"[{label}] POST eval -> {code}: {eval_body!r}"
    eval_obj = json.loads(eval_body.decode("utf-8"))
    assert eval_obj.get("decision") == "deny" and eval_obj.get("alert_id"), eval_obj
    code, _, _, up_body = http_req(
        "POST",
        f"{base_url}/api/watchtower/alerts/{eval_obj['alert_id']}/resolve",
        cookie=cookie,
        headers={"X-CSRF-Token": csrf},
        json_body={"decision": "upvote"},
    )
    assert code == 200 and json.loads(up_body.decode("utf-8")).get("upvotes", 0) >= 1, f"[{label}] upvote -> {code}: {up_body!r}"

    # 6. Step Flagging: flag step from recorded run -> test suggested rule -> block into policy.yaml.
    if share_id:
        code, _, _, f_body = http_req(
            "POST",
            f"{base_url}/api/watchtower/flags",
            cookie=cookie,
            headers={"X-CSRF-Token": csrf},
            json_body={"share_id": share_id, "step_index": 2, "reason": f"Self-host {label} E2E review", "severity": "high", "suggested_action": "deny"},
        )
        assert code == 201, f"[{label}] POST flags -> {code}: {f_body!r}"
        flag_obj = json.loads(f_body.decode("utf-8"))
        sug = flag_obj.get("suggested_rule") or {}
        if sug.get("rule_id"):
            code, _, _, blk_body = http_req(
                "POST",
                f"{base_url}/api/watchtower/flags/{flag_obj['id']}/block",
                cookie=cookie,
                headers={"X-CSRF-Token": csrf},
                json_body={
                    "source": sug.get("source") or "policy",
                    "config_file": sug.get("config_file") or "policy.yaml",
                    "rule_id": sug["rule_id"],
                    "rule_name": sug.get("rule_name") or "Self-host E2E block",
                    "action": "deny",
                    "types": sug.get("types") or ["shell_commands"],
                    "pattern": sug.get("pattern") or "pytest",
                },
            )
            assert code == 200 and json.loads(blk_body.decode("utf-8")).get("flag", {}).get("status") == "blocked", f"[{label}] block flag -> {code}: {blk_body!r}"

    # 7. Reset presets to off so subsequent steps stay clean.
    for ep in ("/api/watchtower/policy/preset", "/api/watchtower/network/preset"):
        http_req("POST", f"{base_url}{ep}", cookie=cookie, headers={"X-CSRF-Token": csrf}, json_body={"preset": "off"})
    log(f"  Verified Watchtower E2E (CSP/CSRF, presets, inventory+MCP, eval+upvote, step flagging) on {label}.")


def test_path_3a_sqlite_and_bootstrap(repo_dir: Path) -> None:
    log("=== [Path 3A] 1-Container Embedded SQLite + Non-Interactive Admin Bootstrap + CLI/CDP/MCP ===")
    # 1. Health & edition check
    code, _, _, body = http_req("GET", f"{SQLITE_URL}/health")
    assert code == 200 and b'"ok":true' in body, f"SQLite /health -> {code}: {body!r}"

    # 2. First-run admin setup, fail-closed lock, login, API key minting
    cookie, api_key = setup_local_admin_and_mint_key(
        SQLITE_URL, "founder@acme.internal", "correct-horse-battery", "Acme Founder"
    )

    # 3. Verify OSS edition gating (commercial routes return AGPLv3 upgrade notice; support chat 404)
    code, _, _, body = http_req("GET", f"{SQLITE_URL}/app/brain", cookie=cookie, headers={"Accept": "text/html"})
    assert code == 200 and b"23step OSS (AGPLv3)" in body, f"GET /app/brain -> {code}"
    code, _, _, _ = http_req("GET", f"{SQLITE_URL}/app/brain", cookie=cookie, headers={"Accept": "application/json"})
    assert code == 501, f"GET /app/brain JSON -> {code}, want 501"
    code, _, _, _ = http_req("POST", f"{SQLITE_URL}/api/support/chat", json_body={"message": "hi"})
    assert code == 404, f"POST /api/support/chat -> {code}, want 404"

    # 4. Real 23step CLI hooks + real Headless Chromium CDP screenshot capture -> self-hosted SQLite container!
    proxy = LoopbackTCPProxy(SQLITE_URL)
    try:
        # Install Claude hook pointed at loopback proxy
        run_cmd(["23step", "hooks", "install", "--global", "--api", proxy.url, "claude"], cwd=repo_dir)
        run_cmd(["23step", "mcp", "install", "--global", "--url", f"{proxy.url}/mcp", "--name", "23step-selfhost", "claude"])

        sess_id = record_turn_via_cli_hooks(proxy.url, api_key, repo_dir, "sh-sqlite-hook-sess-1", "Verify self-hosted SQLite onboarding")
        run_id, share_id = find_run_id_for_session(SQLITE_URL, cookie, sess_id)
        log(f"  Recorded hook turn into self-hosted SQLite: run_id={run_id} share_id={share_id}")

        # Verify Authenticated MCP against self-hosted container
        verify_authenticated_mcp(SQLITE_URL, api_key, run_id)

        # Enable free CodeStamp on OSS SQLite and verify real hook PR creation (`gh pr create --fill`)
        # stamps a single live direct `/s/<id>/codestamp.svg` card onto the PR body!
        code, _, _, cs_sub = http_req(
            "POST",
            f"{SQLITE_URL}/app/marketplace/plugins/codestamp/subscribe",
            cookie=cookie,
            headers={"Sec-Fetch-Site": "same-origin", "Accept": "application/json"},
            json_body={},
        )
        assert code == 200, f"OSS subscribe codestamp -> {code}: {cs_sub!r}"
        oss_svg_url, oss_step_url, _ = verify_codestamp_pr_via_cli_hooks(
            proxy.url,
            api_key,
            repo_dir,
            "sh-sqlite-codestamp-pr-1",
            "https://github.com/acme/selfhost-oss/pull/42",
            "feat: harden SQLite self-host\n\nAdds automated checks.\n",
        )
        # Fetch the exact stamped `/s/<id>/codestamp.svg` directly from SQLITE_URL unauthenticated!
        oss_svg_path = urllib.parse.urlparse(oss_svg_url).path
        code, oss_hdrs, _, oss_svg_body = http_req("GET", f"{SQLITE_URL}{oss_svg_path}")
        assert code == 200, f"GET OSS stamped {oss_svg_path} -> {code}: {oss_svg_body!r}"
        assert "image/svg+xml" in oss_hdrs.get("content-type", ""), oss_hdrs
        assert "sandbox" in oss_hdrs.get("content-security-policy", ""), oss_hdrs
        oss_etag = oss_hdrs.get("etag", "")
        assert oss_etag and b"<svg" in oss_svg_body and b"23step CodeStamp" in oss_svg_body, (
            f"Unexpected OSS codestamp.svg: hdrs={oss_hdrs} body={oss_svg_body[:300]!r}"
        )
        assert b"founder@acme.internal" not in oss_svg_body, "Owner email leaked into OSS codestamp.svg!"
        code, _, _, _ = http_req("GET", f"{SQLITE_URL}{oss_svg_path}", headers={"If-None-Match": oss_etag})
        assert code == 304, f"Expected 304 Not Modified on OSS codestamp.svg, got {code}"
        log(f"  Direct OSS CodeStamp PR flow verified: svg={oss_svg_path} step={urllib.parse.urlparse(oss_step_url).path}")

        # Verify Watchtower end-to-end on self-hosted SQLite container
        verify_selfhost_watchtower(SQLITE_URL, cookie, api_key, run_id, share_id, "sqlite-3a")

        # Real Headless Chromium CDP screenshot upload to self-hosted Docker container!
        fixture_port = free_port()
        cdp_port = free_port()

        class FixtureHandler(http.server.BaseHTTPRequestHandler):
            def log_message(self, fmt: str, *args) -> None:
                pass

            def do_GET(self) -> None:
                html = b"""<!doctype html><html><head><title>Self-Host CDP Fixture</title></head>
                <body style="padding:40px;font-family:sans-serif;background:#1e293b;color:#fff">
                  <h1>Self-Hosted 23step Docker E2E</h1>
                  <button id="deploy-btn" style="padding:16px 28px;font-size:18px;background:#38bdf8;color:#082f49;border:none;border-radius:8px"
                    onclick="document.getElementById('msg').textContent='DEPLOYED'">Deploy Container</button>
                  <p id="msg">IDLE</p>
                </body></html>"""
                self.send_response(200)
                self.send_header("Content-Type", "text/html; charset=utf-8")
                self.send_header("Content-Length", str(len(html)))
                self.end_headers()
                self.wfile.write(html)

        fixture_srv = http.server.ThreadingHTTPServer(("127.0.0.1", fixture_port), FixtureHandler)
        threading.Thread(target=fixture_srv.serve_forever, daemon=True).start()

        chromium_bin = find_chromium_binary()
        chrome_profile = tempfile.mkdtemp(prefix="sh-cdp-chrome-")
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
        state_dir = tempfile.mkdtemp(prefix="sh-cdp-state-")
        token_file = Path(state_dir) / "api-key"
        token_file.write_text(api_key + "\n", encoding="utf-8")
        os.chmod(token_file, 0o600)
        cdp_sess = "sh-sqlite-cdp-sess-1"
        try:
            deadline = time.time() + 15.0
            while time.time() < deadline:
                try:
                    c, _, _, _ = http_req("GET", f"http://127.0.0.1:{cdp_port}/json/version", timeout=2.0)
                    if c == 200:
                        break
                except Exception:
                    pass
                time.sleep(0.2)
            else:
                raise AssertionError("Chromium CDP failed to start")

            daemon_proc = subprocess.Popen(
                [
                    "23step",
                    "start",
                    "--api",
                    proxy.url,
                    "--token-file",
                    str(token_file),
                    "--headless",
                    "--cdp",
                    f"http://127.0.0.1:{cdp_port}",
                    "--state-dir",
                    state_dir,
                    "--session",
                    cdp_sess,
                    "--prompt",
                    "Click deploy button against self-hosted Docker server",
                    "--settle",
                    "250ms",
                ],
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
            )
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
                    page.wait_for_selector("#deploy-btn")
                    time.sleep(0.4)
                    page.click("#deploy-btn")
                    page.wait_for_function("document.getElementById('msg').textContent === 'DEPLOYED'")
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

        cdp_run_id, _ = find_run_id_for_session(SQLITE_URL, cookie, cdp_sess)
        code, _, _, img_bytes = http_req(
            "GET", f"{SQLITE_URL}/runs/{cdp_run_id}/frames/1", headers={"Authorization": f"Bearer {api_key}"}
        )
        assert code == 200 and len(img_bytes) > 500, f"Self-host frame 1 -> {code} len={len(img_bytes)}"
        log(f"  Captured & uploaded CDP screenshot into self-hosted SQLite: run_id={cdp_run_id} ({len(img_bytes)} bytes)")

        # Browser E2E search across Sessions, Runs, and Replays against self-hosted SQLite container.
        verify_selfhost_browser_search_e2e(
            SQLITE_URL,
            cookie,
            label="SQLite",
            session_id=sess_id,
            run_id=run_id,
            share_id=share_id,
            prompt_phrase="self-hosted SQLite",
            cdp_session_id=cdp_sess,
            cdp_run_id=cdp_run_id,
        )

        # Verify Remote Launch E2E on 1-container SQLite OSS
        verify_selfhost_launch_e2e(SQLITE_URL, proxy.url, cookie, api_key, repo_dir, "sh-sqlite-launch-host", "sqlite")

        # Persist cookie + run_id so shell runner can test survival across `docker restart sh-sqlite`!
        if PERSIST_OUT:
            Path(PERSIST_OUT).write_text(
                json.dumps({"cookie": cookie, "api_key": api_key, "run_id": run_id, "email": "founder@acme.internal"}),
                encoding="utf-8",
            )
    finally:
        proxy.close()

    # 5. Verify non-interactive admin bootstrap container (STEP23_LOCAL_ADMIN_EMAIL / PASSWORD)
    code, _, _, _ = http_req(
        "POST",
        f"{BOOTSTRAP_URL}/auth/local/setup",
        json_body={"email": "attacker@evil.test", "password": "attacker-password"},
    )
    assert code == 403, f"Bootstrap container should lock /auth/local/setup (403), got {code}"
    code, _, set_c, body = http_req(
        "POST",
        f"{BOOTSTRAP_URL}/auth/local",
        json_body={"email": "ops@acme.internal", "password": "bootstrap-secret-pass"},
    )
    assert code == 200, f"Bootstrap container login -> {code}: {body!r}"
    b_cookie = extract_cookie_header(set_c)
    code, _, _, me_body = http_req("GET", f"{BOOTSTRAP_URL}/auth/me", cookie=b_cookie)
    assert code == 200 and b"ops@acme.internal" in me_body, f"Bootstrap /auth/me -> {code}: {me_body!r}"

    log("PASS [Path 3A]: 1-Container SQLite, non-interactive bootstrap, CLI hooks, CDP screenshot & MCP verified.")


def test_path_3b_postgres_forced_rls(repo_dir: Path) -> None:
    log("=== [Path 3B] Postgres 16 + Forced Row-Level Security (`step23_runtime` NOBYPASSRLS) ===")
    code, _, _, body = http_req("GET", f"{PG_URL}/health")
    assert code == 200 and b'"ok":true' in body, f"PG /health -> {code}: {body!r}"

    cookie, api_key = setup_local_admin_and_mint_key(
        PG_URL, "pgadmin@acme.internal", "pg-rls-secure-password", "PG Admin"
    )

    proxy = LoopbackTCPProxy(PG_URL)
    try:
        sess_id = record_turn_via_cli_hooks(proxy.url, api_key, repo_dir, "sh-pg-rls-sess-1", "Verify Postgres 16 forced RLS ingest")
        run_id, share_id = find_run_id_for_session(PG_URL, cookie, sess_id)
        verify_authenticated_mcp(PG_URL, api_key, run_id)
        verify_selfhost_browser_search_e2e(
            PG_URL,
            cookie,
            label="Postgres 16 Forced RLS",
            session_id=sess_id,
            run_id=run_id,
            share_id=share_id,
            prompt_phrase="Postgres 16 forced RLS",
        )
        verify_selfhost_launch_e2e(PG_URL, proxy.url, cookie, api_key, repo_dir, "sh-pg-launch-host", "postgres-rls")
        verify_selfhost_watchtower(PG_URL, cookie, api_key, run_id, share_id, "postgres-rls-3b")
        log(f"  Recorded run, MCP, browser search, launch & Watchtower verified over Postgres 16 forced RLS: run_id={run_id}")
    finally:
        proxy.close()

    log("PASS [Path 3B]: Postgres 16 + Forced Row-Level Security full onboarding verified.")


def test_path_3c_oidc_and_auth_proxy() -> None:
    log("=== [Path 3C] Enterprise SSO: Generic OIDC (RS256 + PKCE S256) & Trusted Auth Proxy ===")
    # 1. Generic OIDC happy path (allowed domain @corp.example)
    code, hdrs, start_cookies, body = http_req("GET", f"{OIDC_URL}/auth/oidc/start?next=/app/sessions")
    assert code == 302, f"GET /auth/oidc/start -> {code}: {body!r}"
    auth_loc = hdrs.get("location", "")
    parsed = urllib.parse.urlparse(auth_loc)
    qs = urllib.parse.parse_qs(parsed.query)
    assert qs.get("code_challenge_method") == ["S256"], f"Expected PKCE S256 in OIDC authorize URL: {auth_loc}"
    assert qs.get("nonce") and qs.get("state"), f"Missing nonce/state in {auth_loc}"
    oauth_cookie = extract_cookie_header(start_cookies)

    # Hit mock IdP /authorize with allowed @corp.example user
    code, idp_hdrs, _, idp_body = http_req("GET", f"{auth_loc}&e2e_email=dev%40corp.example&e2e_name=Corp+Dev")
    assert code == 302, f"Mock OIDC /authorize -> {code}: {idp_body!r}"
    cb_url = idp_hdrs.get("location", "")
    assert "/auth/oidc/callback" in cb_url, cb_url

    # Exchange code at 23step /auth/oidc/callback with OAuth state/PKCE cookie
    code, cb_hdrs, cb_cookies, cb_body = http_req("GET", cb_url, cookie=oauth_cookie)
    assert code == 302 and cb_hdrs.get("location") == "/app/sessions", (
        f"OIDC callback -> {code} loc={cb_hdrs.get('location')!r} body={cb_body!r}"
    )
    sess_cookie = extract_cookie_header(cb_cookies)
    assert sess_cookie, "Missing session cookie after OIDC callback"

    code, _, _, me_body = http_req("GET", f"{OIDC_URL}/auth/me", cookie=sess_cookie)
    assert code == 200 and b"dev@corp.example" in me_body, f"OIDC /auth/me -> {code}: {me_body!r}"

    # 2. Generic OIDC disallowed domain (@gmail.com MUST be rejected when STEP23_OIDC_ALLOWED_DOMAINS=@corp.example)
    code, hdrs2, start_cookies2, _ = http_req("GET", f"{OIDC_URL}/auth/oidc/start?next=/app/sessions")
    assert code == 302
    code, idp_hdrs2, _, _ = http_req("GET", f"{hdrs2['location']}&e2e_email=outsider%40gmail.com")
    assert code == 302
    code, _, cb_cookies2, cb_body2 = http_req("GET", idp_hdrs2["location"], cookie=extract_cookie_header(start_cookies2))
    assert code in (401, 403), f"Expected 401/403 for disallowed OIDC domain, got {code}: {cb_body2!r}"
    assert "step23_session=" not in " ".join(cb_cookies2), "Disallowed OIDC domain received session cookie!"

    # 3. Trusted Auth Proxy: untrusted CIDR MUST NOT authenticate spoofed header
    code, _, _, body = http_req(
        "GET",
        f"{PROXY_UNTRUSTED_URL}/auth/me",
        headers={"X-Auth-Request-Email": "spoof@corp.internal", "X-Auth-Request-Name": "Spoofer"},
    )
    assert b"spoof@corp.internal" not in body, f"Untrusted CIDR spoofed auth proxy header: {code} {body!r}"

    # 4. Trusted Auth Proxy: trusted CIDR auto-provisions & authenticates member
    code, _, _, body = http_req(
        "GET",
        f"{PROXY_TRUSTED_URL}/auth/me",
        headers={"X-Auth-Request-Email": "alice@corp.internal", "X-Auth-Request-Name": "Alice Engineer"},
    )
    assert code == 200 and b"alice@corp.internal" in body, f"Trusted Auth Proxy /auth/me -> {code}: {body!r}"

    log("PASS [Path 3C]: Generic OIDC (RS256/PKCE + domain allowlist) & Trusted Auth Proxy verified.")


def test_path_3d_lastlook_byok_and_cloud_badge_relay(repo_dir: Path) -> None:
    log("=== [Path 3D] LastLook BYOK (In-Process LLM) + Enterprise Cloud Badge Relay & 302 Enterprise Redirect ===")
    # 1. Verify Enterprise Cloud Relay account page renders Badge Relay card & creation form
    code, _, _, acc_html = http_req("GET", f"{CLOUD_RELAY_URL}/app/account", cookie=RELAY_COOKIE, headers={"Accept": "text/html"})
    assert code == 200 and b"Self-hosted badge relay" in acc_html and b'action="/app/relay-keys"' in acc_html, (
        f"Cloud /app/account missing badge relay card/form for Enterprise org (code={code})"
    )

    # 2. Setup Enterprise self-hosted admin & mint API key
    ent_cookie, ent_key = setup_local_admin_and_mint_key(
        ENTERPRISE_URL, "eng@internal.corp", "enterprise-secret-pass", "Enterprise Eng"
    )

    # 3. Enable LastLook (BYOK) & CodeStamp (`codestamp`) in 1 click (zero Stripe!)
    for plugin_id in ("lastlook", "codestamp"):
        code, _, _, body = http_req(
            "POST",
            f"{ENTERPRISE_URL}/app/marketplace/plugins/{plugin_id}/subscribe",
            cookie=ent_cookie,
            headers={"Sec-Fetch-Site": "same-origin", "Accept": "application/json"},
            json_body={},
        )
        assert code == 200, f"Subscribe {plugin_id} -> {code}: {body!r}"
        sub_obj = json.loads(body.decode("utf-8"))
        assert sub_obj.get("enabled") is True, sub_obj

    # 4. Record a realistic coding-agent session with git push into `sh-enterprise`
    proxy = LoopbackTCPProxy(ENTERPRISE_URL)
    try:
        sess_id = record_turn_via_cli_hooks(
            proxy.url,
            ent_key,
            repo_dir,
            "sh-ent-lastlook-sess-1",
            "Implement self-hosted OIDC login and run pytest before git push",
        )
        run_id, _ = find_run_id_for_session(ENTERPRISE_URL, ent_cookie, sess_id)
        log(f"  Recorded enterprise session: session_id={sess_id} run_id={run_id}")
    finally:
        proxy.close()

    # 5. Trigger LastLook BYOK synthesis in-process (`POST /app/marketplace/lastlook/<session_id>/generate`)
    code, _, _, gen_body = http_req(
        "POST",
        f"{ENTERPRISE_URL}/app/marketplace/lastlook/{urllib.parse.quote(sess_id)}/generate",
        cookie=ent_cookie,
        headers={"Sec-Fetch-Site": "same-origin", "Accept": "application/json"},
        json_body={},
    )
    assert code in (200, 202), f"POST lastlook generate -> {code}: {gen_body!r}"

    # Poll LastLook doc until status == ready (in-process BYOK worker hits mock-services:18080/v1/chat/completions)
    deadline = time.time() + 20.0
    lastlook_ready = False
    last_snippet = ""
    while time.time() < deadline:
        code, _, _, doc_html = http_req(
            "GET",
            f"{ENTERPRISE_URL}/app/marketplace/lastlook/{urllib.parse.quote(sess_id)}",
            cookie=ent_cookie,
            headers={"Accept": "text/html"},
        )
        last_snippet = doc_html[:300].decode("utf-8", errors="replace")
        if code == 200 and b"Implemented self-hosted E2E verification flow" in doc_html:
            lastlook_ready = True
            break
        time.sleep(0.35)
    assert lastlook_ready, f"LastLook BYOK document did not reach ready with mock LLM output! last code={code} snippet={last_snippet!r}"

    # Verify Mock OpenAI-compatible BYOK LLM was genuinely called with our Bearer BYOK key!
    code, _, _, stats_raw = http_req("GET", f"{MOCK_LLM_URL}/test/stats")
    assert code == 200
    stats = json.loads(stats_raw.decode("utf-8"))
    assert stats["calls"] >= 1, f"Expected mock BYOK LLM to be called, got: {stats}"
    assert stats["last_auth"] == "Bearer test-byok-key", f"Unexpected BYOK LLM auth header: {stats}"
    log(f"  BYOK LastLook synthesis completed via mock LLM: calls={stats['calls']} model={stats['last_model']}")

    # 6. Fetch `/runs/<run_id>/feedback` -> verifies CodeStamp automatically pushed & returned unified relayed Cloud URLs!
    code, _, _, fb_raw = http_req(
        "GET",
        f"{ENTERPRISE_URL}/runs/{run_id}/feedback?peek=1",
        headers={"Authorization": f"Bearer {ent_key}", "Accept": "application/json"},
    )
    assert code == 200, f"GET /runs/{run_id}/feedback -> {code}: {fb_raw!r}"
    fb = json.loads(fb_raw.decode("utf-8"))
    pr_sync = fb.get("pr_sync") or {}
    assert "lastlook" in str(pr_sync.get("state", "")), f"Expected active lastlook in CodeStamp state, got pr_sync={pr_sync}"
    badge_url = pr_sync.get("step_badge_url", "")
    redirect_url = pr_sync.get("step_url", "")
    assert badge_url.startswith(f"{CLOUD_RELAY_URL}/x/") and badge_url.endswith("/badge.svg"), (
        f"Expected relayed step_badge_url on {CLOUD_RELAY_URL}/x/..., got pr_sync={pr_sync}"
    )
    assert redirect_url.startswith(f"{CLOUD_RELAY_URL}/x/"), f"Unexpected step_url: {redirect_url}"
    log(f"  Relayed CodeStamp PR badge: svg={badge_url} redirect={redirect_url}")

    # 6b. Exercise real installed CLI hook making a PR against `sh-enterprise` -> must stamp ONLY relayed Cloud URLs!
    ent_proxy = LoopbackTCPProxy(ENTERPRISE_URL)
    try:
        rel_pr_svg, rel_pr_link, _ = verify_codestamp_pr_via_cli_hooks(
            ent_proxy.url,
            ent_key,
            repo_dir,
            "sh-ent-codestamp-pr-1",
            "https://github.com/acme-corp/internal-api/pull/303",
            "feat: enterprise OIDC rollout\n",
            expect_relayed_base=CLOUD_RELAY_URL,
        )
        code, rel_pr_hdrs, _, rel_pr_body = http_req("GET", rel_pr_svg)
        assert code == 200 and "image/svg+xml" in rel_pr_hdrs.get("content-type", "") and b"<svg" in rel_pr_body, (
            f"GET hook-stamped relayed badge {rel_pr_svg} -> {code}: {rel_pr_body[:200]!r}"
        )
        code, rel_red_hdrs, _, _ = http_req("GET", rel_pr_link)
        assert code == 302 and rel_red_hdrs.get("location", "").startswith("https://23step.internal.corp/s/"), (
            f"GET hook-stamped relayed redirect {rel_pr_link} -> {code} loc={rel_red_hdrs.get('location')!r}"
        )
        log(f"  Enterprise hook PR CodeStamp relay verified: svg={rel_pr_svg} link={rel_pr_link}")
    finally:
        ent_proxy.close()

    # 7. Public unauthenticated GitHub Camo SVG fetch -> 200, image/svg+xml, sandbox CSP, ETag + 304, zero PII!
    code, svg_hdrs, _, svg_body = http_req("GET", badge_url)
    assert code == 200, f"GET relayed badge.svg -> {code}: {svg_body!r}"
    assert "image/svg+xml" in svg_hdrs.get("content-type", ""), svg_hdrs
    assert "sandbox" in svg_hdrs.get("content-security-policy", ""), svg_hdrs
    etag = svg_hdrs.get("etag", "")
    assert etag, f"Missing ETag on relayed badge.svg: {svg_hdrs}"
    assert b"<svg" in svg_body and b"23step" in svg_body, f"Unexpected relayed SVG content: {svg_body[:300]!r}"
    assert b"eng@internal.corp" not in svg_body, "PII leaked into relayed SVG!"

    code, _, _, _ = http_req("GET", badge_url, headers={"If-None-Match": etag})
    assert code == 304, f"Expected 304 Not Modified on conditional ETag GET, got {code}"

    # 8. Public unauthenticated click on `/x/{id}` -> 302 redirect to enterprise site!
    code, red_hdrs, _, _ = http_req("GET", redirect_url)
    loc = red_hdrs.get("location", "")
    assert code == 302 and loc.startswith("https://23step.internal.corp/s/"), (
        f"Expected 302 -> https://23step.internal.corp/s/..., got {code} loc={loc!r}"
    )
    assert red_hdrs.get("referrer-policy") == "no-referrer", red_hdrs
    share_suffix = loc[len("https://23step.internal.corp"):]

    # 9. Updating enterprise base_url on Cloud Relay updates historical PR redirects immediately!
    code, _, _, upd_body = http_req(
        "POST",
        f"{CLOUD_RELAY_URL}/app/relay-keys/{RELAY_KEY_ID}/base-url",
        cookie=RELAY_COOKIE,
        headers={"Sec-Fetch-Site": "same-origin"},
        json_body={"base_url": "https://23step-v2.internal.corp"},
    )
    assert code == 200, f"Update relay base_url -> {code}: {upd_body!r}"
    code, red_hdrs2, _, _ = http_req("GET", redirect_url)
    assert code == 302 and red_hdrs2.get("location") == f"https://23step-v2.internal.corp{share_suffix}", (
        f"Expected updated 302 redirect, got {code} loc={red_hdrs2.get('location')!r}"
    )

    # 10. Open-redirect defense: pushing external URL in target_path MUST be rejected with 400!
    code, _, _, bad_body = http_req(
        "PUT",
        f"{CLOUD_RELAY_URL}/v1/relay/badges",
        headers={"Authorization": f"Bearer {RELAY_KEY}"},
        json_body={
            "kind": "lastlook",
            "external_share_id": "evil123",
            "target_path": "https://evil.example/phish",
            "status": "ready",
        },
    )
    assert code == 400, f"Expected 400 on open-redirect target_path, got {code}: {bad_body!r}"

    # 11. Revoking the relay key immediately disables both SVG and redirect (404)!
    code, _, _, rev_body = http_req(
        "POST",
        f"{CLOUD_RELAY_URL}/app/relay-keys/{RELAY_KEY_ID}/revoke",
        cookie=RELAY_COOKIE,
        headers={"Sec-Fetch-Site": "same-origin", "Accept": "application/json"},
        json_body={},
    )
    assert code == 200, f"Revoke relay key -> {code}: {rev_body!r}"
    code, _, _, _ = http_req("GET", redirect_url)
    assert code == 404, f"Expected 404 after revoking relay key, got {code}"
    code, _, _, _ = http_req("GET", badge_url)
    assert code == 404, f"Expected 404 on badge.svg after revoking relay key, got {code}"

    log("PASS [Path 3D]: LastLook BYOK + Enterprise Cloud Badge Relay (SVG/ETag/302/base-url/open-redirect/revoke) verified.")


def main() -> int:
    work = Path(tempfile.mkdtemp(prefix="step23-sh-e2e-"))
    repo_dir = work / "enterprise-repo"
    repo_dir.mkdir(parents=True)
    run_cmd(["git", "init", "-q"], cwd=repo_dir)
    run_cmd(["git", "config", "user.email", "e2e@acme.internal"], cwd=repo_dir)
    run_cmd(["git", "config", "user.name", "Acme Engineer"], cwd=repo_dir)

    try:
        test_path_3a_sqlite_and_bootstrap(repo_dir)
        test_path_3b_postgres_forced_rls(repo_dir)
        test_path_3c_oidc_and_auth_proxy()
        test_path_3d_lastlook_byok_and_cloud_badge_relay(repo_dir)
        log("=== ALL SELF-HOSTED DOCKER ONBOARDING PATHS (3A, 3B, 3C, 3D) PASSED! ===")
        return 0
    finally:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
