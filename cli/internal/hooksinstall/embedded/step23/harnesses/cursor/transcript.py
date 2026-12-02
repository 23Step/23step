"""Cursor transcript prompt extraction and synthetic-continue filtering."""

from step23.core.prompts import clean_user_prompt
from step23.core.utils import first_str


def _is_cursor_synthetic_continue_prompt(text: str) -> bool:
    s = (text or "").strip().lower()
    if not s or len(s) > 300:
        return False
    return (
        "previous response was interrupted" in s
        or "continue from where you left off" in s
        or "interrupted. please continue" in s
        or "interrupted, please continue" in s
    )


def _extract_transcript_user_raw_text(st: dict) -> str:
    msg = st.get("message")
    content_val = msg.get("content") if isinstance(msg, dict) else st.get("content")
    parts = []
    if isinstance(content_val, str) and content_val.strip():
        parts.append(content_val.strip())
    elif isinstance(content_val, list):
        for item in content_val:
            if isinstance(item, str) and item.strip():
                parts.append(item.strip())
            elif isinstance(item, dict) and str(item.get("type") or "text") == "text":
                t = first_str(item, ("text", "content"))
                if t:
                    parts.append(t)
    return "\n".join(parts)


def extract_cursor_transcript_prompt(steps: list) -> str:
    """Extract the latest user prompt from a Claude or Cursor JSONL transcript."""
    has_any_user_query = False
    for st in steps or []:
        if not isinstance(st, dict):
            continue
        role = str(st.get("type") or st.get("role") or "").strip().lower()
        if role == "user" and "<user_query>" in _extract_transcript_user_raw_text(st):
            has_any_user_query = True
            break

    fallback = ""
    for st in reversed(steps or []):
        if not isinstance(st, dict):
            continue
        role = str(st.get("type") or st.get("role") or "").strip().lower()
        if role not in ("user_input", "user"):
            continue
        if role == "user_input":
            txt = clean_user_prompt(first_str(st, ("content",)))
            if txt:
                return txt
            continue
        raw_text = _extract_transcript_user_raw_text(st)
        if has_any_user_query and "<user_query>" not in raw_text:
            continue
        txt = clean_user_prompt(raw_text)
        if txt:
            if not has_any_user_query and _is_cursor_synthetic_continue_prompt(txt):
                if not fallback:
                    fallback = txt
                continue
            return txt
    return fallback
