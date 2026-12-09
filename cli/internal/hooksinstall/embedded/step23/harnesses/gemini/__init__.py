"""Gemini CLI and Antigravity harness adapter."""
import json

from step23.core.utils import first_int, first_str
from step23.harnesses.base import HarnessAdapter, parse_cli_flags
from step23.harnesses.gemini.summary import read_antigravity_conv_summary

_GEMINI_CLI_EVENTS = frozenset(
    (
        "beforeagent",
        "afteragent",
        "beforemodel",
        "aftermodel",
        "beforetool",
        "aftertool",
        "notification",
        "sessionstart",
        "sessionend",
    )
)

_GEMINI_CLI_SPECIFIC_EVENTS = frozenset(
    ("beforeagent", "beforemodel", "beforetool", "afteragent", "aftermodel", "aftertool")
)

_GEMINI_CANONICAL_EVENT = {
    "beforeagent": "BeforeAgent",
    "beforemodel": "BeforeModel",
    "beforetool": "BeforeTool",
}


def is_gemini_cli_payload(payload: dict, argv: list = None) -> bool:
    flags = parse_cli_flags(argv)
    if flags & {"claude", "codex", "gpt", "openai", "copilot", "github-copilot", "copilot-cli", "openrouter", "cline"}:
        return False
    if "gemini-cli" in flags or "geminicli" in flags:
        return True
    if isinstance(payload, dict) and "hook_event_name" in payload and "hookEventName" not in payload:
        tp = str(payload.get("transcriptPath") or payload.get("transcript_path") or "").lower()
        if "/.claude/" in tp or "\\.claude\\" in tp or "/.codex/" in tp or "\\.codex\\" in tp or "/.copilot/" in tp or "\\.copilot\\" in tp:
            return False
        ev = str(payload.get("hook_event_name") or "").strip().lower()
        if ev in _GEMINI_CLI_EVENTS:
            return True
    return False


def canonical_gemini_event_name(ev_lower: str, raw_event: str) -> str:
    return _GEMINI_CANONICAL_EVENT.get(ev_lower, raw_event or "BeforeModel")


class GeminiHarness(HarnessAdapter):
    """Handles both Antigravity (.agents/hooks.json) and Gemini CLI (.gemini/settings.json)."""

    name = "gemini"

    def can_inject_step_link(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        is_turn_start: bool = False,
    ) -> bool:
        ev = (event_name or "").strip().lower()
        if is_gemini_cli_payload(payload, argv) or ev in ("beforeagent", "beforemodel", "beforetool"):
            return ev == "beforeagent" or (ev == "beforemodel" and is_turn_start)
        if ev == "preinvocation":
            if isinstance(payload, dict) and payload.get("_step23_wakeup_pending"):
                return False
            return bool(is_turn_start)
        return False

    def can_inject_feedback(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
    ) -> bool:
        ev = (event_name or "").strip().lower()
        if is_gemini_cli_payload(payload, argv) or ev in ("beforeagent", "beforemodel", "beforetool"):
            return ev in ("beforeagent", "beforemodel", "beforetool")
        # Antigravity: PreInvocation fires before every model call and accepts injectSteps;
        # normal Stop (NO_TOOL_CALL) can also block stopping and continue if late feedback arrived.
        if ev == "stop" and isinstance(payload, dict) and "hookEventName" in payload:
            reason = first_str(payload, ("terminationReason", "termination_reason"))
            if (
                reason in ("", "NO_TOOL_CALL")
                and not first_str(payload, ("error",))
                and first_int(payload, ("executionNum", "execution_num")) < 10
            ):
                return True
        return ev == "preinvocation"

    def stdout_for_event(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        feedback_text: str = "",
    ) -> str:
        ev = (event_name or "").strip().lower()
        is_gemini_cli = is_gemini_cli_payload(payload, argv) or ev in _GEMINI_CLI_SPECIFIC_EVENTS

        if feedback_text:
            if is_gemini_cli:
                canon = canonical_gemini_event_name(ev, event_name)
                if ev == "beforetool":
                    return json.dumps(
                        {
                            "decision": "allow",
                            "hookSpecificOutput": {
                                "hookEventName": canon,
                                "additionalContext": feedback_text,
                            },
                        }
                    )
                return json.dumps(
                    {
                        "hookSpecificOutput": {
                            "hookEventName": canon,
                            "additionalContext": feedback_text,
                        }
                    }
                )
            if ev == "stop" and isinstance(payload, dict) and "hookEventName" in payload:
                return json.dumps({"decision": "continue", "reason": feedback_text})
            if ev == "preinvocation":
                return json.dumps(
                    {
                        "injectSteps": [
                            {
                                "systemMessage": {
                                    "systemMessage": feedback_text,
                                }
                            }
                        ]
                    }
                )

        if isinstance(payload, dict) and "hook_event_name" in payload and "hookEventName" not in payload:
            return "{}"
        if ev in ("pretooluse", "stop"):
            return '{"decision": "allow"}'
        return "{}"

    def deny_stdout_for_event(
        self,
        event_name: str,
        reason: str = "",
        payload: dict = None,
        argv: list = None,
    ) -> str:
        return json.dumps({"decision": "deny", "reason": str(reason or "").strip()})

    def read_conv_summary(
        self,
        conv_id: str,
        transcript_path: str = "",
        explicit_db: str = "",
    ) -> dict:
        return read_antigravity_conv_summary(
            conv_id,
            transcript_path=transcript_path,
            explicit_db=explicit_db,
        )
