"""Cross-harness user prompt cleaning (<USER_REQUEST> and <user_query> wrapper stripping)."""

import re

from step23.harnesses.gemini.mentions import _resolve_agy_mentions


_CURSOR_WRAPPER_BLOCK_RE = re.compile(
    r"<(?:timestamp|image_files|attached_files|open_files|cursor_position|ide_opened_file|ide_selection)\b[^>]*>"
    r".*?"
    r"</(?:timestamp|image_files|attached_files|open_files|cursor_position|ide_opened_file|ide_selection)>",
    flags=re.DOTALL,
)


def _is_cursor_wrapper_prefix(prefix: str) -> bool:
    s = (prefix or "").strip()
    if not s:
        return True
    s = _CURSOR_WRAPPER_BLOCK_RE.sub("", s)
    for ln in s.split("\n"):
        t = ln.strip()
        if not t or t == "[Image]":
            continue
        return False
    return True


def clean_user_prompt(text: str) -> str:
    if not isinstance(text, str):
        return ""
    s = text.strip()
    if not s:
        return ""
    if s.startswith("<USER_REQUEST>"):
        rest = s[len("<USER_REQUEST>") :]
        end = rest.find("</USER_REQUEST>")
        if end == -1:
            return rest.strip()
        body = rest[:end].strip()
        after = rest[end + len("</USER_REQUEST>") :]
        m_start = after.find("<ADDITIONAL_METADATA>")
        if m_start != -1:
            m_rest = after[m_start + len("<ADDITIONAL_METADATA>") :]
            m_end = m_rest.find("</ADDITIONAL_METADATA>")
            if m_end != -1:
                meta = m_rest[:m_end]
            else:
                s_idx = m_rest.find("<USER_SETTINGS_CHANGE>")
                meta = m_rest[:s_idx] if s_idx != -1 else m_rest
            body = _resolve_agy_mentions(body, meta)
        return body
    q_start = s.find("<user_query>")
    if q_start != -1 and _is_cursor_wrapper_prefix(s[:q_start]):
        q_rest = s[q_start + len("<user_query>") :]
        q_end = q_rest.rfind("</user_query>")
        if q_end == -1:
            return q_rest.strip()
        suffix = q_rest[q_end + len("</user_query>") :].strip()
        if not suffix or _is_cursor_wrapper_prefix(suffix):
            return q_rest[:q_end].strip()
    return s
