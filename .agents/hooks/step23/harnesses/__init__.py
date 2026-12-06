"""Harness registry and cross-harness dispatch helpers."""
from step23.core.prefs import progress_bar_enabled, step_link_injection_enabled
from step23.core.utils import first_str
from step23.harnesses.base import HarnessAdapter, parse_cli_flags
from step23.harnesses.claude import ClaudeHarness
from step23.harnesses.cline import ClineHarness, is_cline_payload
from step23.harnesses.codex import CodexHarness
from step23.harnesses.copilot import COPILOT_CLI_FLAGS, CopilotHarness, is_copilot_payload
from step23.harnesses.cursor import CursorHarness
from step23.harnesses.gemini import GeminiHarness, is_gemini_cli_payload

_GEMINI = GeminiHarness()
_CLAUDE = ClaudeHarness()
_CODEX = CodexHarness()
_COPILOT = CopilotHarness()
_CURSOR = CursorHarness()
_CLINE = ClineHarness()

HARNESSES = {
    "gemini": _GEMINI,
    "antigravity": _GEMINI,
    "claude": _CLAUDE,
    "codex": _CODEX,
    "copilot": _COPILOT,
    "github-copilot": _COPILOT,
    "copilot-cli": _COPILOT,
    "cursor": _CURSOR,
    "openrouter": _CLINE,
    "cline": _CLINE,
}


def get_harness(name: str) -> HarnessAdapter:
    return HARNESSES.get((name or "").strip().lower(), _GEMINI)


def detect_harness(payload: dict, argv: list) -> str:
    flags = parse_cli_flags(argv)
    if "claude" in flags:
        return "claude"
    if "codex" in flags or "gpt" in flags or "openai" in flags:
        return "codex"
    if flags & COPILOT_CLI_FLAGS:
        return "copilot"
    if "openrouter" in flags or "cline" in flags:
        return "openrouter"
    tp = first_str(payload, ("transcriptPath", "transcript_path")).lower()
    if "/.claude/" in tp or "\\.claude\\" in tp:
        return "claude"
    if "/.codex/" in tp or "\\.codex\\" in tp:
        return "codex"
    if "/.copilot/" in tp or "\\.copilot\\" in tp:
        return "copilot"
    if "clineVersion" in payload or "cline_version" in payload:
        return "openrouter"
    src = first_str(payload, ("ide_name", "ideName", "client_name", "source")).lower()
    if "claude" in src:
        return "claude"
    if "codex" in src or "openai" in src:
        return "codex"
    if "copilot" in src:
        return "copilot"
    if "openrouter" in src or "cline" in src:
        return "openrouter"
    ev = first_str(payload, ("hookEventName", "hook_event_name", "event"))
    if is_copilot_payload(ev, payload, argv):
        return "copilot"
    return "gemini"


def _resolve_adapter_for_event(
    event_name: str,
    payload: dict = None,
    harness: str = "",
    argv: list = None,
) -> HarnessAdapter:
    ev = (event_name or "").strip().lower()
    flags = parse_cli_flags(argv)
    if is_cline_payload(event_name, payload, argv) or harness == "openrouter" or "openrouter" in flags:
        return _CLINE
    if harness == "copilot" or is_copilot_payload(event_name, payload, argv):
        return _COPILOT
    if is_gemini_cli_payload(payload, argv) or ev in ("beforeagent", "beforemodel", "beforetool", "afteragent", "aftermodel", "aftertool"):
        return _GEMINI
    if harness in ("claude", "codex"):
        return get_harness(harness)
    if flags & {"claude"}:
        return _CLAUDE
    if flags & {"codex", "gpt", "openai"}:
        return _CODEX
    detected = detect_harness(payload or {}, argv or [])
    return get_harness(detected)


def can_inject_step_link(
    event_name: str,
    payload: dict = None,
    harness: str = "gemini",
    argv: list = None,
    is_turn_start: bool = False,
    is_background: bool = False,
) -> bool:
    if is_background:
        return False
    if not step_link_injection_enabled(argv) and not progress_bar_enabled(argv):
        return False
    adapter = _resolve_adapter_for_event(event_name, payload=payload, harness=harness, argv=argv)
    return adapter.can_inject_step_link(event_name, payload=payload, argv=argv, is_turn_start=is_turn_start)


def can_inject_feedback(
    event_name: str,
    payload: dict = None,
    harness: str = "gemini",
    argv: list = None,
) -> bool:
    adapter = _resolve_adapter_for_event(event_name, payload=payload, harness=harness, argv=argv)
    return adapter.can_inject_feedback(event_name, payload=payload, argv=argv)


def stdout_for_event(
    event_name: str,
    payload: dict = None,
    argv: list = None,
    feedback_text: str = "",
    harness: str = "",
) -> str:
    adapter = _resolve_adapter_for_event(event_name, payload=payload, harness=harness, argv=argv)
    return adapter.stdout_for_event(event_name, payload=payload, argv=argv, feedback_text=feedback_text)


def read_harness_conv_summary(
    conv_id: str,
    harness: str = "",
    transcript_path: str = "",
    explicit_db: str = "",
) -> dict:
    h = (harness or "").strip().lower()
    if h == "cursor":
        return _CURSOR.read_conv_summary(conv_id, transcript_path=transcript_path, explicit_db=explicit_db)
    if h == "codex":
        return _CODEX.read_conv_summary(conv_id, transcript_path=transcript_path, explicit_db=explicit_db)
    agy = _GEMINI.read_conv_summary(conv_id, transcript_path=transcript_path, explicit_db=explicit_db)
    if agy:
        return agy
    if not h:
        return _CURSOR.read_conv_summary(conv_id) or _CODEX.read_conv_summary(conv_id, transcript_path=transcript_path)
    return {}
