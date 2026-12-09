"""Base interface for coding-agent harness adapters."""


def parse_cli_flags(argv: list = None) -> set:
    """Return normalized lowercase flag names stripped of leading dashes."""
    return {
        a.strip().lower().lstrip("-")
        for a in (argv or [])
        if isinstance(a, str) and a.startswith("-")
    }


class HarnessAdapter:
    """Common contract implemented by each harness directory under step23/harnesses/."""

    name: str = "unknown"

    def can_inject_step_link(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        is_turn_start: bool = False,
    ) -> bool:
        return False

    def can_inject_feedback(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
    ) -> bool:
        return False

    def stdout_for_event(
        self,
        event_name: str,
        payload: dict = None,
        argv: list = None,
        feedback_text: str = "",
    ) -> str:
        return "{}"

    def deny_stdout_for_event(
        self,
        event_name: str,
        reason: str = "",
        payload: dict = None,
        argv: list = None,
    ) -> str:
        return "{}"

    def read_conv_summary(
        self,
        conv_id: str,
        transcript_path: str = "",
        explicit_db: str = "",
    ) -> dict:
        return {}
