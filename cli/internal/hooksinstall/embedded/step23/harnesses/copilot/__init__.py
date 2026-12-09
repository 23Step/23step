"""GitHub Copilot CLI harness adapter and payload normalizer."""
from datetime import datetime, timezone
import json

from step23.core.utils import first_str
from step23.harnesses.base import HarnessAdapter, parse_cli_flags

COPILOT_CLI_FLAGS = frozenset({"copilot", "github-copilot", "copilot-cli"})

_COPILOT_DISTINCT_EVENTS = frozenset({"userpromptsubmitted", "agentstop", "erroroccurred"})

_COPILOT_EVENT_MAP = {
    "sessionstart": "SessionStart",
    "sessionend": "SessionEnd",
    "userpromptsubmitted": "UserPromptSubmit",
    "userpromptsubmit": "UserPromptSubmit",
    "pretooluse": "PreToolUse",
    "posttooluse": "PostToolUse",
    "posttoolusefailure": "PostToolUseFailure",
    "agentstop": "Stop",
    "stop": "Stop",
    "subagentstart": "SubagentStart",
    "subagentstop": "SubagentStop",
    "erroroccurred": "ErrorOccurred",
}

_COPILOT_ERROR_RESULT_TYPES = frozenset(
    {"failure", "failed", "error", "denied", "rejected", "timeout"}
)


def is_copilot_payload(event_name: str, payload: dict = None, argv: list = None) -> bool:
    """Return True when the hook invocation originates from GitHub Copilot CLI."""
    flags = parse_cli_flags(argv)
    if flags & COPILOT_CLI_FLAGS:
        return True
    ev = (event_name or "").strip().lower()
    if ev in _COPILOT_DISTINCT_EVENTS:
        return True
    if isinstance(payload, dict):
        tp = first_str(payload, ("transcriptPath", "transcript_path")).lower()
        if "/.copilot/" in tp or "\\.copilot\\" in tp:
            return True
        src = first_str(payload, ("ide_name", "ideName", "client_name", "source")).lower()
        if "copilot" in src:
            return True
    return False


def _format_epoch_timestamp(val) -> str:
    """Convert numeric epoch milliseconds/seconds to an RFC3339 UTC timestamp string."""
    if isinstance(val, bool) or not isinstance(val, (int, float)):
        return ""
    sec = float(val)
    if sec <= 0:
        return ""
    if sec >= 1e12:
        sec /= 1000.0
    try:
        return datetime.fromtimestamp(sec, tz=timezone.utc).isoformat().replace("+00:00", "Z")
    except (OverflowError, OSError, ValueError):
        return ""


def _extract_error_text(raw_err) -> str:
    if isinstance(raw_err, str):
        return raw_err.strip()
    if isinstance(raw_err, dict):
        name = first_str(raw_err, ("name", "type", "code"))
        msg = first_str(raw_err, ("message", "detail", "error", "reason"))
        if name and msg and not msg.startswith(name):
            return f"{name}: {msg}"
        return msg or name
    return ""


def normalize_copilot_event_and_payload(event_name: str, payload: dict) -> tuple:
    """Normalize Copilot CLI hook event names and payload fields into canonical step23 form.

    Returns ``(canonical_event_name, normalized_payload_copy)`` without mutating ``payload``.
    """
    ev_low = (event_name or "").strip().lower()
    canonical = _COPILOT_EVENT_MAP.get(ev_low, event_name or "")
    out = dict(payload) if isinstance(payload, dict) else {}

    if canonical:
        out["hookEventName"] = canonical

    # Some Copilot hook surfaces emit numeric epoch-ms timestamps.
    ts_val = out.get("timestamp")
    if isinstance(ts_val, (int, float)) and not isinstance(ts_val, bool):
        iso_ts = _format_epoch_timestamp(ts_val)
        if iso_ts:
            out["timestamp"] = iso_ts

    # Copilot serializes `toolArgs` as a JSON string; parse once so tool extraction,
    # shell inspection, CDP port discovery, and artifact capture all see structured args.
    if "toolArgs" in out and out.get("toolArgs") is not None and "tool_input" not in out and "toolInput" not in out:
        raw_args = out.get("toolArgs")
        if isinstance(raw_args, str):
            stripped = raw_args.strip()
            parsed_args = None
            if stripped.startswith("{") or stripped.startswith("["):
                try:
                    parsed_args = json.loads(stripped)
                except ValueError:
                    parsed_args = None
            out["tool_input"] = parsed_args if isinstance(parsed_args, (dict, list)) else raw_args
        else:
            out["tool_input"] = raw_args

    # Copilot sends `toolResult` either as a plain string or `{resultType, textResultForLlm}`.
    has_response = any(
        k in out and out[k] is not None
        for k in ("toolResponse", "tool_response", "toolOutput", "tool_output")
    )
    if "toolResult" in out and out.get("toolResult") is not None and not has_response:
        tr = out.get("toolResult")
        if isinstance(tr, dict):
            text = first_str(tr, ("textResultForLlm", "text", "output", "result", "message", "error"))
            out["toolResponse"] = text if text else tr
            rtype = first_str(tr, ("resultType", "result_type", "status")).strip().lower()
            if rtype in _COPILOT_ERROR_RESULT_TYPES and not out.get("error") and not out.get("errorMessage"):
                out["error"] = text or rtype
        else:
            out["toolResponse"] = tr

    if canonical == "ErrorOccurred":
        err_text = _extract_error_text(out.get("error")) or first_str(
            out, ("errorMessage", "error_message", "message", "reason")
        )
        if err_text:
            out["error"] = err_text
            if not first_str(out, ("message",)):
                out["message"] = err_text
    elif canonical == "SessionEnd":
        reason = first_str(out, ("reason",)).strip().lower()
        if not first_str(out, ("status", "terminationReason", "termination_reason")):
            if reason in ("abort", "aborted", "cancel", "canceled", "cancelled"):
                out["status"] = "USER_CANCELED"
            elif reason in ("error", "failed", "failure", "timeout"):
                out["status"] = "error"
                if not out.get("error"):
                    out["error"] = reason

    return canonical, out


class CopilotHarness(HarnessAdapter):
    """Handles GitHub Copilot CLI hooks (`.github/hooks/*.json`, `~/.copilot/hooks/*.json`, plugins)."""

    name = "copilot"

    def can_inject_step_link(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        is_turn_start: bool = False,
    ) -> bool:
        return (event_name or "").strip().lower() in ("userpromptsubmit", "userpromptsubmitted")

    def can_inject_feedback(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
    ) -> bool:
        # Copilot's `preToolUse` is a fail-closed permission gate expecting `permissionDecision`;
        # deliver context injections on `userPromptSubmitted` and `postToolUse` instead.
        return (event_name or "").strip().lower() in (
            "userpromptsubmit",
            "userpromptsubmitted",
            "posttooluse",
        )

    def stdout_for_event(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        feedback_text: str = "",
    ) -> str:
        ev = (event_name or "").strip().lower()
        if feedback_text and ev != "pretooluse":
            return json.dumps({"additionalContext": feedback_text})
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
                    "permissionDecision": "deny",
                    "permissionDecisionReason": msg,
                }
            )
        return json.dumps({"continue": False, "stopReason": msg})
