"""Cursor harness adapter (conversation summary DB + live hook runtime)."""
from step23.harnesses.base import HarnessAdapter
from step23.harnesses.cursor.summary import read_cursor_conv_summary


class CursorHarness(HarnessAdapter):
    """Handles Cursor hooks (.cursor/hooks.json -> .cursor/hooks/step23_otel.py)."""

    name = "cursor"

    def deny_stdout_for_event(
        self,
        event_name: str,
        reason: str = "",
        payload: dict = None,
        argv: list = None,
    ) -> str:
        from step23.harnesses.cursor.events import deny_stdout_for_event as cursor_deny

        return cursor_deny(event_name, reason=reason, payload=payload, argv=argv)

    def read_conv_summary(
        self,
        conv_id: str,
        transcript_path: str = "",
        explicit_db: str = "",
    ) -> dict:
        return read_cursor_conv_summary(conv_id, explicit_state_db=explicit_db)
