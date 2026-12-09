"""OpenAI Codex harness adapter."""
import json

from step23.harnesses.base import HarnessAdapter
from step23.harnesses.codex.summary import read_codex_conv_summary


class CodexHarness(HarnessAdapter):
    """Handles OpenAI Codex hooks (.codex/hooks.json)."""

    name = "codex"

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

    def read_conv_summary(
        self,
        conv_id: str,
        transcript_path: str = "",
        explicit_db: str = "",
    ) -> dict:
        return read_codex_conv_summary(
            conv_id,
            transcript_path=transcript_path,
            explicit_db=explicit_db,
        )
