"""End-to-end tests for making Pull/Merge Requests with a 23step CodeStamp across all coding-agent harnesses.

Exercises the real `step23_otel.py` hook entrypoint (both modular and standalone bundle)
against a live loopback mock 23step API server and mock `gh` / `glab` CLIs:
  - All 6 hook-capable harnesses (Antigravity, Claude Code, Codex, Cursor, Gemini CLI, Copilot CLI)
  - Single `[23step CodeStamp]` injection on Turn 1 without duplicate `[23step CR Badges]` bloat
  - Multi-turn session fresh `/s/<turn_id>/codestamp.svg` pairing (no stale Turn 1 share ID)
  - `gh pr create` auto-attach via `gh pr edit --body-file -` + idempotency
  - Agent-included CodeStamp (zero redundant edits, even across turns)
  - `gh pr create --fill` carrying a bare `23step:` commit trailer still upgrades to the CodeStamp SVG card
  - Fallback PR URL lookup via `gh pr view --json url,createdAt`
  - Chained commands, path-prefixed `gh -R owner/repo pr create`, `--dry-run` / `--help` / non-PR skip
  - GitLab `glab mr create` (including subgroup paths) -> `glab mr update --description`
  - Enterprise Cloud Badge Relay `/x/<id>` URL preservation over internal step URLs
  - Mid-session server toggles (`off`, `include_prs=false`) and `STEP23_PRSYNC_AUTO_ATTACH=0`
"""

import gzip
import http.server
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import threading
import time
import unittest

sys.dont_write_bytecode = True

REPO_ROOT = pathlib.Path(__file__).resolve().parents[2]
HOOKS_DIR = REPO_ROOT / ".agents" / "hooks"
ENTRYPOINT = HOOKS_DIR / "step23_otel.py"
SYNC_SCRIPT = REPO_ROOT / "scripts" / "sync-hooks.py"

if str(HOOKS_DIR) not in sys.path:
    sys.path.insert(0, str(HOOKS_DIR))

from step23.core.prsync import (
    format_prsync_instruction,
    merge_prsync_footer_into_body,
)


CODESTAMP_MD_RE = re.compile(
    r"\[!\[23step CodeStamp\]\(([^)]+)\)\]\(([^)]+)\)"
)


MOCK_GH_SCRIPT = """#!/usr/bin/env python3
import datetime, json, os, sys

state_path = os.environ["MOCK_GH_STATE"]
args = sys.argv[1:]

def load_state():
    with open(state_path, "r", encoding="utf-8") as f:
        return json.load(f)

def save_state(obj):
    with open(state_path, "w", encoding="utf-8") as f:
        json.dump(obj, f)

# Strip optional -R / --repo flags before subcommand
clean = []
i = 0
while i < len(args):
    if args[i] in ("-R", "--repo") and i + 1 < len(args):
        i += 2
        continue
    clean.append(args[i])
    i += 1

if len(clean) >= 2 and clean[0] == "pr" and clean[1] == "view":
    st = load_state()
    if "--json" in clean and "url,createdAt" in clean:
        created = st.get("created_at") or datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        sys.stdout.write(json.dumps({"url": st["pr_url"], "createdAt": created}))
        sys.exit(0)
    pr_key = clean[2] if len(clean) >= 3 and not clean[2].startswith("-") else st["pr_url"]
    body = st["bodies"].get(pr_key, st.get("default_body", ""))
    sys.stdout.write(body)
    sys.exit(0)

if len(clean) >= 2 and clean[0] == "pr" and clean[1] == "edit":
    st = load_state()
    pr_key = clean[2] if len(clean) >= 3 and not clean[2].startswith("-") else st["pr_url"]
    new_body = sys.stdin.read()
    st["bodies"][pr_key] = new_body
    st["edit_calls"].append({"pr": pr_key, "body": new_body})
    save_state(st)
    sys.exit(0)

sys.exit(1)
"""


MOCK_GLAB_SCRIPT = """#!/usr/bin/env python3
import json, os, sys

state_path = os.environ["MOCK_GLAB_STATE"]
args = sys.argv[1:]

def load_state():
    with open(state_path, "r", encoding="utf-8") as f:
        return json.load(f)

def save_state(obj):
    with open(state_path, "w", encoding="utf-8") as f:
        json.dump(obj, f)

if len(args) >= 3 and args[0] == "mr" and args[1] == "view":
    st = load_state()
    iid = args[2]
    desc = st["descriptions"].get(iid, "")
    sys.stdout.write(json.dumps({"iid": int(iid), "description": desc}))
    sys.exit(0)

if len(args) >= 3 and args[0] == "mr" and args[1] == "update":
    st = load_state()
    iid = args[2]
    desc = ""
    if "--description" in args:
        idx = args.index("--description")
        if idx + 1 < len(args):
            desc = args[idx + 1]
    st["descriptions"][iid] = desc
    st["update_calls"].append({"iid": iid, "description": desc})
    save_state(st)
    sys.exit(0)

sys.exit(1)
"""


class _MockCodeStampServer:
    """Thread-safe loopback 23step API server simulating OTLP, /share, /feedback, and /codestamp.svg."""

    def __init__(self):
        self.lock = threading.Lock()
        self.enabled = True
        self.include_commits = True
        self.include_prs = True
        self.relay_base = ""  # When set, returns /x/<relay_id> URLs instead of /s/<share_id>
        self.active_plugins = ["lastlook"]
        self.run_shares: dict[str, str] = {}
        self.run_sessions: dict[str, str] = {}
        self.active_session_runs: dict[str, str] = {}
        self.run_counter = 0
        self.share_counter = 0
        self.traces_received: list[dict] = []
        self.feedback_calls: list[str] = []

        srv_self = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, fmt, *args):
                pass

            def _share_for_run(self, run_id: str) -> str:
                with srv_self.lock:
                    if run_id not in srv_self.run_shares:
                        srv_self.share_counter += 1
                        srv_self.run_shares[run_id] = f"sh{srv_self.share_counter:04d}"
                    return srv_self.run_shares[run_id]

            def _resolve_run_id_from_otlp(self, parsed: dict) -> str:
                req_run_id = ""
                sess_key = ""
                for rs in parsed.get("resourceSpans") or []:
                    if not isinstance(rs, dict):
                        continue
                    for kv in (rs.get("resource") or {}).get("attributes") or []:
                        if not isinstance(kv, dict):
                            continue
                        k = kv.get("key")
                        v = (kv.get("value") or {}).get("stringValue") or ""
                        if k == "step23.run_id" and v:
                            req_run_id = v
                        elif k in ("step23.session_id", "gen_ai.conversation.id") and v and not sess_key:
                            sess_key = v
                    for ss in rs.get("scopeSpans") or []:
                        for sp in ss.get("spans") or []:
                            for kv in sp.get("attributes") or []:
                                if not isinstance(kv, dict):
                                    continue
                                k = kv.get("key")
                                v = (kv.get("value") or {}).get("stringValue") or ""
                                if k == "step23.run_id" and v and not req_run_id:
                                    req_run_id = v
                                elif k in ("gen_ai.conversation.id", "step23.session_id") and v and not sess_key:
                                    sess_key = v
                with srv_self.lock:
                    if req_run_id:
                        if sess_key:
                            srv_self.active_session_runs[sess_key] = req_run_id
                            srv_self.run_sessions[req_run_id] = sess_key
                        return req_run_id
                    if sess_key and sess_key in srv_self.active_session_runs:
                        return srv_self.active_session_runs[sess_key]
                    srv_self.run_counter += 1
                    rid = f"run-{srv_self.run_counter:04d}"
                    if sess_key:
                        srv_self.active_session_runs[sess_key] = rid
                        srv_self.run_sessions[rid] = sess_key
                    return rid

            def _pr_state_token(self) -> tuple[bool, str]:
                with srv_self.lock:
                    if not srv_self.enabled or (not srv_self.include_commits and not srv_self.include_prs):
                        return False, "off"
                    flags = f"{int(srv_self.include_commits)}{int(srv_self.include_prs)}10"
                    suffix = (":" + ",".join(srv_self.active_plugins)) if srv_self.active_plugins else ""
                    return True, f"cs:{flags}{suffix}"

            def _base_url(self) -> str:
                host = self.headers.get("Host") or f"127.0.0.1:{srv_self.port}"
                return f"http://{host}"

            def _write_json(self, code: int, obj: dict, extra_headers: dict | None = None):
                raw = json.dumps(obj).encode("utf-8")
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                if extra_headers:
                    for k, v in extra_headers.items():
                        self.send_header(k, v)
                self.end_headers()
                self.wfile.write(raw)

            def do_POST(self):
                length = int(self.headers.get("Content-Length") or "0")
                raw = self.rfile.read(length) if length > 0 else b""
                if (self.headers.get("Content-Encoding") or "").lower() == "gzip" and raw:
                    raw = gzip.decompress(raw)

                if self.path.startswith("/v1/traces"):
                    try:
                        parsed = json.loads(raw.decode("utf-8", errors="replace") or "{}")
                    except Exception:
                        parsed = {}
                    run_id = self._resolve_run_id_from_otlp(parsed)
                    with srv_self.lock:
                        srv_self.traces_received.append(parsed)
                    active, state_tok = self._pr_state_token()
                    self._write_json(
                        200,
                        {"partialSuccess": {}},
                        {
                            "X-Step23-Run-Id": run_id,
                            "X-Step23-Feedback-Seq": "1" if active else "0",
                            "X-Step23-PR-Sync": state_tok,
                        },
                    )
                    return

                m_share = re.match(r"^/runs/([^/?]+)/share", self.path)
                if m_share:
                    run_id = m_share.group(1)
                    sid = self._share_for_run(run_id)
                    base = self._base_url()
                    self._write_json(200, {"share_id": sid, "step_url": f"{base}/s/{sid}", "url": f"{base}/s/{sid}"})
                    return

                m_fin = re.match(r"^/runs/([^/?]+)/finalize", self.path)
                if m_fin:
                    fin_run_id = m_fin.group(1)
                    with srv_self.lock:
                        for sk, rid in list(srv_self.active_session_runs.items()):
                            if rid == fin_run_id:
                                del srv_self.active_session_runs[sk]
                    self._write_json(200, {"ok": True})
                    return

                self._write_json(200, {"ok": True})

            def do_GET(self):
                m_fb = re.match(r"^/runs/([^/?]+)/feedback", self.path)
                if m_fb:
                    run_id = m_fb.group(1)
                    with srv_self.lock:
                        srv_self.feedback_calls.append(self.path)
                        inc_commits = srv_self.include_commits
                        inc_prs = srv_self.include_prs
                        relay_base = srv_self.relay_base
                    active, state_tok = self._pr_state_token()
                    if not active:
                        self._write_json(
                            200,
                            {"items": [], "pr_sync": {"enabled": False, "state": "off"}},
                            {"X-Step23-Feedback-Seq": "0", "X-Step23-PR-Sync": "off"},
                        )
                        return

                    sid = self._share_for_run(run_id)
                    base = self._base_url()
                    if relay_base:
                        step_url = f"{relay_base.rstrip('/')}/x/rel_{sid}"
                        badge_url = f"{relay_base.rstrip('/')}/x/rel_{sid}/badge.svg"
                    else:
                        step_url = f"{base}/s/{sid}"
                        badge_url = f"{base}/s/{sid}/codestamp.svg"

                    lines = [
                        "CodeStamp is enabled for this workspace (standing rule for this entire session — apply on this turn and all later turns)."
                    ]
                    if inc_commits:
                        lines.append(f"- Git commits (`git commit`): add this trailer at the end of the commit message:\n  23step: {step_url}")
                    if inc_prs:
                        lines.append(
                            f"- Pull / Merge Requests (`gh pr create`, `glab mr create`, or PR tools): include this single CodeStamp footer in the PR description:\n  ---\n  [![23step CodeStamp]({badge_url})]({step_url})"
                        )
                    with srv_self.lock:
                        sess_for_id = srv_self.run_sessions.get(run_id) or run_id
                    item = {
                        "id": f"prsync:{sess_for_id}:{state_tok}",
                        "kind": "plugin_instruction",
                        "frame_kind": "pr-sync",
                        "author": "23step CodeStamp",
                        "comment": "\n".join(lines),
                        "step_url": step_url,
                    }
                    body = {
                        "step_url": step_url,
                        "share_id": sid,
                        "items": [item],
                        "pr_sync": {
                            "enabled": True,
                            "state": state_tok,
                            "include_commits": inc_commits,
                            "include_prs": inc_prs,
                            "include_step_link": True,
                            "include_lastlook_badge": False,
                            "include_pr_previews": False,
                            "step_url": step_url,
                            "step_badge_url": badge_url,
                            "plugin_badges": [],
                            "plugin_previews": [],
                        },
                    }
                    self._write_json(
                        200,
                        body,
                        {"X-Step23-Feedback-Seq": "1", "X-Step23-PR-Sync": state_tok},
                    )
                    return

                m_svg = re.match(r"^/s/([^/?]+)/codestamp\.svg", self.path)
                if m_svg:
                    svg = (
                        '<svg xmlns="http://www.w3.org/2000/svg" width="820" height="92" viewBox="0 0 820 92">'
                        "<title>23step CodeStamp</title><text>23step CodeStamp · Replay Ready</text></svg>"
                    ).encode("utf-8")
                    self.send_response(200)
                    self.send_header("Content-Type", "image/svg+xml; charset=utf-8")
                    self.send_header("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
                    self.send_header("Cache-Control", "no-cache, no-store, must-revalidate, max-age=0")
                    self.send_header("ETag", f'"cs:{m_svg.group(1)}"')
                    self.send_header("Content-Length", str(len(svg)))
                    self.end_headers()
                    self.wfile.write(svg)
                    return

                self.send_response(404)
                self.end_headers()

        self.httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.port = self.httpd.server_address[1]
        self.base_url = f"http://127.0.0.1:{self.port}"
        self._thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self._thread.start()

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()


def _extract_injected_text(stdout_str: str) -> str:
    trimmed = (stdout_str or "").strip()
    if not trimmed:
        return ""
    last_line = trimmed.splitlines()[-1]
    try:
        obj = json.loads(last_line)
    except Exception:
        return trimmed
    if not isinstance(obj, dict):
        return trimmed
    parts = []
    # Antigravity
    for st in obj.get("injectSteps") or []:
        if isinstance(st, dict):
            sm = st.get("systemMessage")
            if isinstance(sm, dict) and sm.get("systemMessage"):
                parts.append(str(sm["systemMessage"]))
    # Claude Code / Codex / Gemini CLI
    hso = obj.get("hookSpecificOutput")
    if isinstance(hso, dict) and hso.get("additionalContext"):
        parts.append(str(hso["additionalContext"]))
    # Copilot CLI / generic
    if obj.get("additionalContext"):
        parts.append(str(obj["additionalContext"]))
    # Cursor beforeSubmitPrompt / additional_context
    if obj.get("additional_context"):
        parts.append(str(obj["additional_context"]))
    if obj.get("user_message"):
        parts.append(str(obj["user_message"]))
    return "\n".join(parts)


class CodeStampPRUnitEdgeCaseTests(unittest.TestCase):
    def test_merge_footer_uses_codestamp_label_and_avoids_duplicate_across_turns(self):
        # Empty PR body -> stamps single CodeStamp card with proper alt label.
        updated, changed = merge_prsync_footer_into_body(
            "## Summary\nRefactor auth flow.\n",
            step_url="https://app.23step.com/s/turn2id",
            step_badge_url="https://app.23step.com/s/turn2id/codestamp.svg",
            want_step=True,
            want_lastlook=False,
        )
        self.assertTrue(changed)
        self.assertIn(
            "---\n[![23step CodeStamp](https://app.23step.com/s/turn2id/codestamp.svg)](https://app.23step.com/s/turn2id)",
            updated,
        )
        self.assertNotIn("23step replay", updated)

        # Agent already pasted Turn 1's CodeStamp SVG -> must NOT append a second CodeStamp on Turn 2!
        existing_turn1 = (
            "## Summary\nFix bug.\n\n---\n"
            "[![23step CodeStamp](https://app.23step.com/s/turn1id/codestamp.svg)](https://app.23step.com/s/turn1id)\n"
        )
        same, changed2 = merge_prsync_footer_into_body(
            existing_turn1,
            step_url="https://app.23step.com/s/turn2id",
            step_badge_url="https://app.23step.com/s/turn2id/codestamp.svg",
            want_step=True,
            want_lastlook=False,
        )
        self.assertFalse(changed2)
        self.assertEqual(same, existing_turn1)

    def test_merge_footer_upgrades_gh_pr_create_fill_bare_commit_trailer(self):
        # `gh pr create --fill` copies commit trailer `23step: https://.../s/abc` without the SVG card.
        fill_body = "feat: tighten CSP headers\n\n23step: https://app.23step.com/s/abc123\n"
        updated, changed = merge_prsync_footer_into_body(
            fill_body,
            step_url="https://app.23step.com/s/abc123",
            step_badge_url="https://app.23step.com/s/abc123/codestamp.svg",
            want_step=True,
            want_lastlook=False,
        )
        self.assertTrue(changed)
        self.assertIn(
            "[![23step CodeStamp](https://app.23step.com/s/abc123/codestamp.svg)](https://app.23step.com/s/abc123)",
            updated,
        )
        # Second pass is idempotent.
        again, changed2 = merge_prsync_footer_into_body(
            updated,
            step_url="https://app.23step.com/s/abc123",
            step_badge_url="https://app.23step.com/s/abc123/codestamp.svg",
            want_step=True,
            want_lastlook=False,
        )
        self.assertFalse(changed2)
        self.assertEqual(again, updated)

    def test_format_instruction_updates_codestamp_svg_to_current_turn_and_preserves_relay(self):
        cfg = {
            "enabled": True,
            "state": "cs:1110:lastlook",
            "server_state": "cs:1110:lastlook",
            "include_commits": True,
            "include_prs": True,
            "include_step_link": True,
            "include_lastlook_badge": False,
            "include_pr_previews": False,
            "step_url": "https://app.23step.com/s/turn1",
            "step_badge_url": "https://app.23step.com/s/turn1/codestamp.svg",
            "plugin_badges": [],
            "plugin_previews": [],
        }
        instr = format_prsync_instruction(cfg, current_step_url="https://app.23step.com/s/turn3")
        self.assertIn("[23step CodeStamp]", instr)
        self.assertNotIn("[23step CR Badges]", instr)
        self.assertIn("23step: https://app.23step.com/s/turn3", instr)
        self.assertIn(
            "[![23step CodeStamp](https://app.23step.com/s/turn3/codestamp.svg)](https://app.23step.com/s/turn3)",
            instr,
        )
        self.assertNotIn("turn1", instr)

        # Enterprise Cloud Badge Relay URLs must stay intact even when local step URL is passed.
        relay_cfg = dict(cfg)
        relay_cfg["step_url"] = "https://app.23step.com/x/rel99"
        relay_cfg["step_badge_url"] = "https://app.23step.com/x/rel99/badge.svg"
        relay_instr = format_prsync_instruction(relay_cfg, current_step_url="https://23step.internal.corp/s/local7")
        self.assertIn("23step: https://app.23step.com/x/rel99", relay_instr)
        self.assertIn(
            "[![23step CodeStamp](https://app.23step.com/x/rel99/badge.svg)](https://app.23step.com/x/rel99)",
            relay_instr,
        )
        self.assertNotIn("23step.internal.corp", relay_instr)


class CodeStampPRMultiHarnessE2ETests(unittest.TestCase):
    def setUp(self):
        self.srv = _MockCodeStampServer()
        self.tmp = tempfile.TemporaryDirectory(prefix="step23-codestamp-e2e-")
        self.tmp_path = pathlib.Path(self.tmp.name)
        self.gh_bin = self.tmp_path / "gh"
        self.gh_bin.write_text(MOCK_GH_SCRIPT, encoding="utf-8")
        self.gh_bin.chmod(0o755)
        self.glab_bin = self.tmp_path / "glab"
        self.glab_bin.write_text(MOCK_GLAB_SCRIPT, encoding="utf-8")
        self.glab_bin.chmod(0o755)

        self.gh_state_path = self.tmp_path / "gh_state.json"
        self.glab_state_path = self.tmp_path / "glab_state.json"
        self._reset_gh_state("https://github.com/23Step/23step/pull/501", "## Summary\nAdd feature.\n")
        self._reset_glab_state("77", "## Summary\nGitLab MR description.\n")

    def tearDown(self):
        self.srv.close()
        self.tmp.cleanup()

    def _reset_gh_state(self, pr_url: str, body: str, extra_bodies: dict | None = None):
        bodies = {pr_url: body}
        if extra_bodies:
            bodies.update(extra_bodies)
        self.gh_state_path.write_text(
            json.dumps({"pr_url": pr_url, "default_body": body, "bodies": bodies, "edit_calls": []}),
            encoding="utf-8",
        )

    def _read_gh_state(self) -> dict:
        return json.loads(self.gh_state_path.read_text(encoding="utf-8"))

    def _reset_glab_state(self, iid: str, desc: str):
        self.glab_state_path.write_text(
            json.dumps({"descriptions": {iid: desc}, "update_calls": []}),
            encoding="utf-8",
        )

    def _read_glab_state(self) -> dict:
        return json.loads(self.glab_state_path.read_text(encoding="utf-8"))

    def _run_hook(
        self,
        payload: dict,
        state_dir: pathlib.Path,
        extra_args: list[str] | None = None,
        extra_env: dict[str, str] | None = None,
        script_path: pathlib.Path | None = None,
    ) -> subprocess.CompletedProcess:
        cmd = [sys.executable, "-B", str(script_path or ENTRYPOINT), "--step-link"]
        if extra_args:
            cmd.extend(extra_args)
        home_dir = state_dir / "_home"
        home_dir.mkdir(parents=True, exist_ok=True)
        env = os.environ.copy()
        env.update(
            {
                "HOME": str(home_dir),
                "TMPDIR": str(home_dir),
                "PYTHONDONTWRITEBYTECODE": "1",
                "STEP23_API": self.srv.base_url,
                "STEP23_OTEL_ENDPOINT": self.srv.base_url,
                "STEP23_OTEL_KEY": "st_test_codestamp_e2e_key",
                "STEP23_STATE_ROOT": str(state_dir),
                "STEP23_NO_DAEMON": "1",
                "STEP23_DISABLE_DAEMON": "1",
                "STEP23_NO_WATCHER": "1",
                "STEP23_SYNC_EXPORT": "1",
                "STEP23_FEEDBACK_SEQ_FRESH_SEC": "0",
                "STEP23_GH_BIN": str(self.gh_bin),
                "STEP23_GLAB_BIN": str(self.glab_bin),
                "MOCK_GH_STATE": str(self.gh_state_path),
                "MOCK_GLAB_STATE": str(self.glab_state_path),
            }
        )
        if extra_env:
            env.update(extra_env)
        proc = subprocess.run(
            cmd,
            input=json.dumps(payload),
            text=True,
            capture_output=True,
            env=env,
            timeout=15,
        )
        self.assertEqual(proc.returncode, 0, f"hook exited {proc.returncode}:\nstdout={proc.stdout}\nstderr={proc.stderr}")
        return proc

    def test_all_six_harnesses_make_pr_and_auto_attach_single_codestamp(self):
        harness_cases = [
            {
                "name": "antigravity",
                "pr_url": "https://github.com/23Step/23step/pull/601",
                "extra_args": [],
                "turn_start": {
                    "hookEventName": "PreInvocation",
                    "conversationId": "conv-cs-agy-1",
                    "invocationNum": 1,
                    "lastUserInput": "<USER_REQUEST>\nFix bug and create a PR\n</USER_REQUEST>",
                },
                "post_tool": {
                    "hookEventName": "PostToolUse",
                    "conversationId": "conv-cs-agy-1",
                    "stepIdx": 4,
                    "toolCall": {
                        "id": "tc-agy-pr",
                        "name": "run_command",
                        "args": {"CommandLine": "git push -u origin HEAD && gh pr create --title 'Fix bug' --body 'Summary.'"},
                    },
                    "toolResponse": "https://github.com/23Step/23step/pull/601\n",
                },
                "expect_prompt_injection": True,
            },
            {
                "name": "claude",
                "pr_url": "https://github.com/23Step/23step/pull/602",
                "extra_args": ["--claude"],
                "turn_start": {
                    "hook_event_name": "UserPromptSubmit",
                    "session_id": "sess-cs-claude-1",
                    "prompt": "Commit the fix and open a pull request",
                },
                "post_tool": {
                    "hook_event_name": "PostToolUse",
                    "session_id": "sess-cs-claude-1",
                    "tool_name": "Bash",
                    "tool_input": {"command": "gh pr create --title 'Fix auth' --body 'Done'"},
                    "tool_response": {
                        "stdout": "https://github.com/23Step/23step/pull/602\n",
                        "stderr": "",
                        "interrupted": False,
                    },
                },
                "expect_prompt_injection": True,
            },
            {
                "name": "codex",
                "pr_url": "https://github.com/23Step/23step/pull/603",
                "extra_args": ["--codex"],
                "turn_start": {
                    "hook_event_name": "UserPromptSubmit",
                    "session_id": "sess-cs-codex-1",
                    "prompt": "Ship this fix as a PR",
                },
                "post_tool": {
                    "hook_event_name": "PostToolUse",
                    "session_id": "sess-cs-codex-1",
                    "tool_name": "Bash",
                    "tool_input": {"command": "/opt/homebrew/bin/gh -R 23Step/23step pr create --title 'Codex fix' --body 'Details'"},
                    "tool_response": "https://github.com/23Step/23step/pull/603\n",
                },
                "expect_prompt_injection": True,
            },
            {
                "name": "cursor",
                "pr_url": "https://github.com/23Step/23step/pull/604",
                "extra_args": [],
                "turn_start": {
                    "hook_event_name": "beforeSubmitPrompt",
                    "conversation_id": "conv-cs-cursor-1",
                    "prompt": "Create a PR for this change",
                },
                "post_tool": {
                    "hook_event_name": "afterShellExecution",
                    "conversation_id": "conv-cs-cursor-1",
                    "command": "gh pr create --title 'Cursor fix' --body 'Changes'",
                    "output": "Creating pull request...\nhttps://github.com/23Step/23step/pull/604\n",
                },
                "expect_prompt_injection": False,  # Cursor hooks inject on PreToolUse/PostToolUse or rely on PostToolUse auto-attach
            },
            {
                "name": "gemini",
                "pr_url": "https://github.com/23Step/23step/pull/605",
                "extra_args": [],
                "turn_start": {
                    "hook_event_name": "BeforeAgent",
                    "session_id": "sess-cs-gemini-1",
                    "prompt": "Make a PR with these updates",
                },
                "post_tool": {
                    "hook_event_name": "AfterTool",
                    "session_id": "sess-cs-gemini-1",
                    "tool_name": "run_shell_command",
                    "tool_input": {"command": "gh pr create --title 'Gemini fix' --body 'Updates'"},
                    "tool_response": {"llmContent": "https://github.com/23Step/23step/pull/605\n"},
                },
                "expect_prompt_injection": True,
            },
            {
                "name": "copilot",
                "pr_url": "https://github.com/23Step/23step/pull/606",
                "extra_args": ["--copilot"],
                "turn_start": {
                    "hookEventName": "userPromptSubmitted",
                    "sessionId": "sess-cs-copilot-1",
                    "prompt": "Commit and open a GitHub PR",
                },
                "post_tool": {
                    "hookEventName": "postToolUse",
                    "sessionId": "sess-cs-copilot-1",
                    "toolName": "bash",
                    "toolArgs": json.dumps({"command": "gh pr create --title 'Copilot fix' --body 'Summary'"}),
                    "toolResult": {
                        "resultType": "success",
                        "textResultForLlm": "https://github.com/23Step/23step/pull/606\n",
                    },
                },
                "expect_prompt_injection": True,
            },
        ]

        for tc in harness_cases:
            with self.subTest(harness=tc["name"]):
                state_dir = self.tmp_path / f"state-{tc['name']}"
                self._reset_gh_state(tc["pr_url"], f"## Summary\nPR from {tc['name']}.\n")

                p_start = self._run_hook(tc["turn_start"], state_dir, extra_args=tc["extra_args"])
                if tc["expect_prompt_injection"]:
                    injected = _extract_injected_text(p_start.stdout)
                    self.assertIn("[23step CodeStamp]\n", injected, f"{tc['name']} missing [23step CodeStamp]: {injected!r}")
                    # Must NEVER double-inject a second [23step CR Badges] or [23step CodeStamp] block on Turn 1!
                    self.assertNotIn("[23step CR Badges]", injected, f"{tc['name']} double-injected CR Badges: {injected!r}")
                    self.assertEqual(
                        injected.count("[23step CodeStamp]\n"),
                        1,
                        f"{tc['name']} injected CodeStamp header multiple times: {injected!r}",
                    )
                    self.assertIn("/codestamp.svg", injected)

                # PostToolUse auto-attaches ONE single CodeStamp card.
                self._run_hook(tc["post_tool"], state_dir, extra_args=tc["extra_args"])
                gh_st = self._read_gh_state()
                self.assertEqual(len(gh_st["edit_calls"]), 1, f"{tc['name']} expected 1 gh pr edit, got {gh_st}")
                body = gh_st["bodies"][tc["pr_url"]]
                matches = CODESTAMP_MD_RE.findall(body)
                self.assertEqual(len(matches), 1, f"{tc['name']} expected 1 CodeStamp markdown card:\n{body}")
                svg_url, step_url = matches[0]
                self.assertTrue(svg_url.endswith("/codestamp.svg"), svg_url)
                self.assertEqual(svg_url, step_url.rstrip("/") + "/codestamp.svg")
                for legacy in ("/badge.svg", "/preview.svg", "/badge/replay.svg", "23step replay"):
                    self.assertNotIn(legacy, body)

                # Re-running the same PostToolUse event must be completely idempotent (still 1 edit).
                self._run_hook(tc["post_tool"], state_dir, extra_args=tc["extra_args"])
                gh_st2 = self._read_gh_state()
                self.assertEqual(len(gh_st2["edit_calls"]), 1, f"{tc['name']} should not double-edit on replay")

    def test_agent_already_included_codestamp_and_fill_trailer_upgrade(self):
        state_dir = self.tmp_path / "state-existing"
        conv = "conv-cs-existing"

        # Turn 1 establishes run & CodeStamp cache.
        self._run_hook(
            {
                "hookEventName": "PreInvocation",
                "conversationId": conv,
                "invocationNum": 1,
                "lastUserInput": "<USER_REQUEST>\nPrepare PR\n</USER_REQUEST>",
            },
            state_dir,
        )

        # Case A: Agent already embedded the CodeStamp card in `gh pr create --body` -> 0 gh pr edit calls!
        pr_already = "https://github.com/23Step/23step/pull/701"
        already_body = (
            "## Summary\nAlready stamped.\n\n---\n"
            f"[![23step CodeStamp]({self.srv.base_url}/s/sh0001/codestamp.svg)]({self.srv.base_url}/s/sh0001)\n"
        )
        self._reset_gh_state(pr_already, already_body)
        self._run_hook(
            {
                "hookEventName": "PostToolUse",
                "conversationId": conv,
                "stepIdx": 2,
                "toolCall": {"id": "tc-1", "name": "run_command", "args": {"CommandLine": "gh pr create --title A --body '...'"}},
                "toolResponse": pr_already + "\n",
            },
            state_dir,
        )
        self.assertEqual(len(self._read_gh_state()["edit_calls"]), 0, "must not edit PR that already has a CodeStamp card")

        # Case B: `gh pr create --fill` copied bare `23step: <url>` commit trailer -> MUST upgrade to CodeStamp card!
        pr_fill = "https://github.com/23Step/23step/pull/702"
        self._reset_gh_state(pr_fill, f"fix: harden session checks\n\n23step: {self.srv.base_url}/s/sh0001\n")
        self._run_hook(
            {
                "hookEventName": "PostToolUse",
                "conversationId": conv,
                "stepIdx": 3,
                "toolCall": {"id": "tc-2", "name": "run_command", "args": {"CommandLine": "gh pr create --fill"}},
                "toolResponse": pr_fill + "\n",
            },
            state_dir,
        )
        st_fill = self._read_gh_state()
        self.assertEqual(len(st_fill["edit_calls"]), 1)
        self.assertEqual(len(CODESTAMP_MD_RE.findall(st_fill["bodies"][pr_fill])), 1)

        # Case C: `gh pr create` stdout omitted URL -> falls back to `gh pr view --json url,createdAt`!
        pr_fallback = "https://github.com/23Step/23step/pull/703"
        self._reset_gh_state(pr_fallback, "Body without URL in stdout.\n")
        self._run_hook(
            {
                "hookEventName": "PostToolUse",
                "conversationId": conv,
                "stepIdx": 4,
                "toolCall": {"id": "tc-3", "name": "run_command", "args": {"CommandLine": "gh pr create --title Fallback --body ok"}},
                "toolResponse": "Created pull request successfully.\n",
            },
            state_dir,
        )
        st_fb = self._read_gh_state()
        self.assertEqual(len(st_fb["edit_calls"]), 1)
        self.assertEqual(len(CODESTAMP_MD_RE.findall(st_fb["bodies"][pr_fallback])), 1)

        # Case D: --dry-run, --help, and non-create `gh pr` commands must NEVER edit.
        pr_skip = "https://github.com/23Step/23step/pull/704"
        self._reset_gh_state(pr_skip, "Should remain untouched.\n")
        for idx, cmd_str in enumerate(
            (
                "gh pr create --dry-run --title Test",
                "gh pr create --help",
                "gh pr list --state open",
                "gh pr view 704",
            ),
            start=10,
        ):
            self._run_hook(
                {
                    "hookEventName": "PostToolUse",
                    "conversationId": conv,
                    "stepIdx": idx,
                    "toolCall": {"id": f"tc-skip-{idx}", "name": "run_command", "args": {"CommandLine": cmd_str}},
                    "toolResponse": pr_skip + "\n",
                },
                state_dir,
            )
        self.assertEqual(len(self._read_gh_state()["edit_calls"]), 0)

        # Case E: STEP23_PRSYNC_AUTO_ATTACH=0 suppresses edit.
        self._run_hook(
            {
                "hookEventName": "PostToolUse",
                "conversationId": conv,
                "stepIdx": 20,
                "toolCall": {"id": "tc-off", "name": "run_command", "args": {"CommandLine": "gh pr create --title Off --body ok"}},
                "toolResponse": pr_skip + "\n",
            },
            state_dir,
            extra_env={"STEP23_PRSYNC_AUTO_ATTACH": "0"},
        )
        self.assertEqual(len(self._read_gh_state()["edit_calls"]), 0)

    def test_multiturn_fresh_share_id_and_mid_session_toggles(self):
        state_dir = self.tmp_path / "state-multiturn"
        conv = "conv-cs-multi"

        # Turn 1: general task -> gets sh0001
        p1 = self._run_hook(
            {
                "hookEventName": "PreInvocation",
                "conversationId": conv,
                "invocationNum": 1,
                "lastUserInput": "<USER_REQUEST>\nRefactor parser\n</USER_REQUEST>",
            },
            state_dir,
        )
        t1 = _extract_injected_text(p1.stdout)
        self.assertIn("[23step CodeStamp]", t1)
        m1 = CODESTAMP_MD_RE.search(t1)
        self.assertIsNotNone(m1, t1)
        turn1_step_url = m1.group(2)
        self._run_hook({"hookEventName": "Stop", "conversationId": conv, "terminationReason": "NO_TOOL_CALL"}, state_dir)

        # Turn 2: non-git follow-up -> ZERO CodeStamp prompt bloat!
        p2 = self._run_hook(
            {
                "hookEventName": "PreInvocation",
                "conversationId": conv,
                "invocationNum": 1,
                "lastUserInput": "<USER_REQUEST>\nRename helper function\n</USER_REQUEST>",
            },
            state_dir,
        )
        t2 = _extract_injected_text(p2.stdout)
        self.assertIn("[23step Active Step]", t2)
        self.assertNotIn("[23step CodeStamp]", t2)
        self.assertNotIn("[23step CR Badges]", t2)
        self._run_hook({"hookEventName": "Stop", "conversationId": conv, "terminationReason": "NO_TOOL_CALL"}, state_dir)

        # Turn 3: PR intent -> injects fresh Turn 3 step URL + matching Turn 3 /codestamp.svg (NOT Turn 1!).
        p3 = self._run_hook(
            {
                "hookEventName": "PreInvocation",
                "conversationId": conv,
                "invocationNum": 1,
                "lastUserInput": "<USER_REQUEST>\nPush branch and open a pull request\n</USER_REQUEST>",
            },
            state_dir,
        )
        t3 = _extract_injected_text(p3.stdout)
        self.assertIn("[23step CodeStamp]", t3)
        m3 = CODESTAMP_MD_RE.search(t3)
        self.assertIsNotNone(m3, t3)
        turn3_svg_url, turn3_step_url = m3.group(1), m3.group(2)
        self.assertNotEqual(turn3_step_url, turn1_step_url, "Turn 3 must reference Turn 3's fresh step URL")
        self.assertEqual(turn3_svg_url, turn3_step_url.rstrip("/") + "/codestamp.svg")
        self.assertIn(f"23step: {turn3_step_url}", t3)

        # PostToolUse on Turn 3 attaches Turn 3's fresh CodeStamp SVG.
        pr_t3 = "https://github.com/23Step/23step/pull/801"
        self._reset_gh_state(pr_t3, "Turn 3 PR body.\n")
        self._run_hook(
            {
                "hookEventName": "PostToolUse",
                "conversationId": conv,
                "stepIdx": 5,
                "toolCall": {"id": "tc-t3", "name": "run_command", "args": {"CommandLine": "gh pr create --title T3 --body ok"}},
                "toolResponse": pr_t3 + "\n",
            },
            state_dir,
        )
        body_t3 = self._read_gh_state()["bodies"][pr_t3]
        self.assertIn(f"[![23step CodeStamp]({turn3_svg_url})]({turn3_step_url})", body_t3)
        self._run_hook({"hookEventName": "Stop", "conversationId": conv, "terminationReason": "NO_TOOL_CALL"}, state_dir)

        # Turn 4: Server disables include_prs (commits only) -> gh pr create must NOT edit PR!
        with self.srv.lock:
            self.srv.include_prs = False
        pr_t4 = "https://github.com/23Step/23step/pull/802"
        self._reset_gh_state(pr_t4, "Commits only PR.\n")
        self._run_hook(
            {
                "hookEventName": "PreInvocation",
                "conversationId": conv,
                "invocationNum": 1,
                "lastUserInput": "<USER_REQUEST>\nCommit and open PR\n</USER_REQUEST>",
            },
            state_dir,
        )
        self._run_hook(
            {
                "hookEventName": "PostToolUse",
                "conversationId": conv,
                "stepIdx": 8,
                "toolCall": {"id": "tc-t4", "name": "run_command", "args": {"CommandLine": "gh pr create --title T4 --body ok"}},
                "toolResponse": pr_t4 + "\n",
            },
            state_dir,
        )
        self.assertEqual(len(self._read_gh_state()["edit_calls"]), 0)
        self._run_hook({"hookEventName": "Stop", "conversationId": conv, "terminationReason": "NO_TOOL_CALL"}, state_dir)

        # Turn 5: Server turns CodeStamp completely off -> zero prompt injection and zero PR edits.
        with self.srv.lock:
            self.srv.enabled = False
        p5 = self._run_hook(
            {
                "hookEventName": "PreInvocation",
                "conversationId": conv,
                "invocationNum": 1,
                "lastUserInput": "<USER_REQUEST>\nCreate a PR now\n</USER_REQUEST>",
            },
            state_dir,
        )
        t5 = _extract_injected_text(p5.stdout)
        self.assertNotIn("[23step CodeStamp]", t5)
        self.assertNotIn("[23step CR Badges]", t5)

    def test_gitlab_mr_create_and_enterprise_cloud_badge_relay_with_standalone_bundle(self):
        # Generate the standalone single-file bundle and exercise it directly too!
        bundle_path = self.tmp_path / "step23_otel_bundle.py"
        gen = subprocess.run(
            [sys.executable, "-B", str(SYNC_SCRIPT), "--bundle-out", str(bundle_path)],
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(gen.returncode, 0, gen.stderr)

        # 1. GitLab MR create (subgroup path) -> glab mr update attaches CodeStamp!
        state_gl = self.tmp_path / "state-gitlab"
        mr_url = "https://gitlab.example.com/platform/core/service/-/merge_requests/77"
        self._reset_glab_state("77", "## Summary\nGitLab MR.\n")
        self._run_hook(
            {
                "hook_event_name": "UserPromptSubmit",
                "session_id": "sess-gl-1",
                "prompt": "Open a GitLab MR for this fix",
            },
            state_gl,
            script_path=bundle_path,
        )
        self._run_hook(
            {
                "hook_event_name": "PostToolUse",
                "session_id": "sess-gl-1",
                "tool_name": "Bash",
                "tool_input": {"command": "glab mr create --title 'Fix' --description 'GitLab MR.'"},
                "tool_response": {"stdout": f"Creating merge request...\n{mr_url}\n"},
            },
            state_gl,
            script_path=bundle_path,
        )
        gl_st = self._read_glab_state()
        self.assertEqual(len(gl_st["update_calls"]), 1, gl_st)
        matches = CODESTAMP_MD_RE.findall(gl_st["descriptions"]["77"])
        self.assertEqual(len(matches), 1, gl_st["descriptions"]["77"])
        self.assertTrue(matches[0][0].endswith("/codestamp.svg"))

        # Idempotent replay on GitLab MR
        self._run_hook(
            {
                "hook_event_name": "PostToolUse",
                "session_id": "sess-gl-1",
                "tool_name": "Bash",
                "tool_input": {"command": "glab mr create --title 'Fix' --description 'GitLab MR.'"},
                "tool_response": {"stdout": f"{mr_url}\n"},
            },
            state_gl,
            script_path=bundle_path,
        )
        self.assertEqual(len(self._read_glab_state()["update_calls"]), 1)

        # 2. Enterprise Cloud Badge Relay: PR gets relayed https://app.23step.com/x/... URLs, never internal host!
        with self.srv.lock:
            self.srv.relay_base = "https://app.23step.com"
        state_rel = self.tmp_path / "state-relay"
        pr_rel = "https://github.com/acme-corp/private-api/pull/909"
        self._reset_gh_state(pr_rel, "## Enterprise PR\nFix internal service.\n")
        self._run_hook(
            {
                "hookEventName": "PreInvocation",
                "conversationId": "conv-relay-1",
                "invocationNum": 1,
                "lastUserInput": "<USER_REQUEST>\nOpen PR for enterprise fix\n</USER_REQUEST>",
            },
            state_rel,
            script_path=bundle_path,
        )
        self._run_hook(
            {
                "hookEventName": "PostToolUse",
                "conversationId": "conv-relay-1",
                "stepIdx": 3,
                "toolCall": {"id": "tc-rel", "name": "run_command", "args": {"CommandLine": "gh pr create --title Ent --body ok"}},
                "toolResponse": pr_rel + "\n",
            },
            state_rel,
            script_path=bundle_path,
        )
        rel_body = self._read_gh_state()["bodies"][pr_rel]
        rel_matches = CODESTAMP_MD_RE.findall(rel_body)
        self.assertEqual(len(rel_matches), 1, rel_body)
        rel_svg, rel_link = rel_matches[0]
        self.assertTrue(rel_svg.startswith("https://app.23step.com/x/") and rel_svg.endswith("/badge.svg"), rel_svg)
        self.assertTrue(rel_link.startswith("https://app.23step.com/x/"), rel_link)
        self.assertNotIn(self.srv.base_url, rel_body, "internal self-host URL must never leak into relayed PR body")


if __name__ == "__main__":
    unittest.main()
