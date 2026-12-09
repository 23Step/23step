"""Cline and OpenRouter Agent SDK harness adapter."""
import json

from step23.harnesses.base import HarnessAdapter, parse_cli_flags


def is_cline_payload(event_name: str, payload: dict = None, argv: list = None) -> bool:
    ev = (event_name or "").strip().lower()
    flags = parse_cli_flags(argv)
    return (
        "cline" in flags
        or (isinstance(payload, dict) and ("clineVersion" in payload or "cline_version" in payload))
        or ev in ("taskstart", "taskcomplete")
    )


class ClineHarness(HarnessAdapter):
    """Handles Cline (.clinerules/hooks/*) and OpenRouter Agent SDK (--openrouter)."""

    name = "openrouter"

    def can_inject_step_link(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        is_turn_start: bool = False,
    ) -> bool:
        return (event_name or "").strip().lower() in ("taskstart", "userpromptsubmit")

    def can_inject_feedback(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
    ) -> bool:
        return (event_name or "").strip().lower() in ("taskstart", "userpromptsubmit", "pretooluse")

    def stdout_for_event(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        feedback_text: str = "",
    ) -> str:
        if is_cline_payload(event_name, payload, argv):
            if feedback_text:
                return json.dumps({"cancel": False, "contextModification": feedback_text})
            return '{"cancel": false}'
        if feedback_text:
            return json.dumps(
                {
                    "hookSpecificOutput": {
                        "hookEventName": event_name or "PreToolUse",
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
        return json.dumps({"cancel": True, "errorMessage": str(reason or "").strip()})
