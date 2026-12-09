"""Claude Code harness adapter and Cursor third-party Claude-compat guard."""
import json
import os

from step23.core.state import daemon_state_dir
from step23.core.utils import first_str, sanitize_id
from step23.harnesses.base import HarnessAdapter, parse_cli_flags


def is_cursor_caller_in_claude_hook(payload: dict, argv: list = None, env: dict = None) -> bool:
    """Return True when Cursor's third-party Claude-compat hook runner invokes
    a `--claude` hook (`.claude/settings.json` / `~/.claude/settings.json`),
    so native Cursor hooks handle the turn without creating a duplicate
    `claude-agent-*` run."""
    flags = parse_cli_flags(argv)
    if "claude" not in flags:
        return False
    environ = env if env is not None else os.environ
    if str(environ.get("CLAUDECODE") or "").strip() == "1" or str(environ.get("CLAUDE_CODE_ENTRYPOINT") or "").strip():
        return False
    if isinstance(payload, dict):
        tp = first_str(payload, ("transcriptPath", "transcript_path")).lower()
        if "/.claude/" in tp or "\\.claude\\" in tp:
            return False
        if first_str(payload, ("cursor_version", "cursorVersion")):
            return True
        if first_str(payload, ("generation_id", "generationId")):
            return True
        if isinstance(payload.get("workspace_roots"), list) or isinstance(payload.get("workspaceRoots"), list):
            return True
        if first_str(payload, ("conversation_id", "conversationId")) and not tp:
            return True
        ide = first_str(payload, ("ide_name", "ideName", "client_name")).lower()
        if "cursor" in ide:
            return True
        if not tp and not str(environ.get("STEP23_SESSION") or "").strip():
            raw_sess = first_str(payload, ("sessionId", "session_id"))
            safe_sess = sanitize_id(raw_sess, 100) if raw_sess else ""
            if safe_sess and os.path.isdir(daemon_state_dir(f"cursor-agent-{safe_sess}")):
                return True
    if not str(environ.get("STEP23_SESSION") or "").strip() and str(environ.get("CURSOR_PROJECT_DIR") or "").strip():
        return True
    return False


class ClaudeHarness(HarnessAdapter):
    """Handles Claude Code hooks (.claude/settings.json)."""

    name = "claude"

    def can_inject_step_link(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        is_turn_start: bool = False,
    ) -> bool:
        return (event_name or "").strip().lower() == "userpromptsubmit"

    def can_inject_feedback(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
    ) -> bool:
        return (event_name or "").strip().lower() in ("userpromptsubmit", "pretooluse")

    def stdout_for_event(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        feedback_text: str = "",
    ) -> str:
        ev = (event_name or "").strip().lower()
        if feedback_text:
            if ev == "pretooluse":
                return json.dumps(
                    {
                        "hookSpecificOutput": {
                            "hookEventName": "PreToolUse",
                            "permissionDecision": "allow",
                            "additionalContext": feedback_text,
                        }
                    }
                )
            return json.dumps(
                {
                    "hookSpecificOutput": {
                        "hookEventName": event_name or "UserPromptSubmit",
                        "additionalContext": feedback_text,
                    }
                }
            )
        return "{}"

    def deny_stdout_for_event(
        self,
        event_name: str,
        reason: str = "",
        payload: dict = None,
        argv: list = None,
    ) -> str:
        ev = (event_name or "").strip().lower()
        msg = str(reason or "").strip()
        if ev == "pretooluse":
            return json.dumps(
                {
                    "hookSpecificOutput": {
                        "hookEventName": "PreToolUse",
                        "permissionDecision": "deny",
                        "permissionDecisionReason": msg,
                    }
                }
            )
        return json.dumps({"decision": "block", "reason": msg})
