"""Claude Code background task notification parsing and open-turn detection."""

import html
import os
import re

from step23.core.state import read_json_file
from step23.core.utils import first_str, stringify


_TASK_NOTE_RE = re.compile(r"<task-notification>\s*(.*?)\s*</task-notification>", flags=re.DOTALL)


_TASK_NOTE_WRAPPER_RE = re.compile(r"^(?:<system-reminder>\s*)?\[SYSTEM NOTIFICATION - NOT USER INPUT\]")


_TASK_NOTE_RUNNING = ("", "running", "pending", "queued", "async_launched")


def parse_task_notifications(text: str) -> list:
    """Parses Claude Code <task-notification> blocks.

    Claude delivers these through the same channel as user prompts when a
    background command or agent ends. Only text that opens with the tag (or
    Claude's own notification wrapper) counts, so a prompt that quotes one stays
    a prompt."""
    s = (text or "").strip() if isinstance(text, str) else ""
    if not s.startswith("<task-notification>") and not _TASK_NOTE_WRAPPER_RE.match(s):
        return []
    out = []
    for body in _TASK_NOTE_RE.findall(s):
        # <result> carries free agent text that can itself contain tags.
        m_res = re.search(r"<result>\s*(.*)\s*</result>", body, flags=re.DOTALL)
        head = body[: m_res.start()] + body[m_res.end() :] if m_res else body

        def field(name: str) -> str:
            m = re.search(rf"<{name}>\s*(.*?)\s*</{name}>", head, flags=re.DOTALL)
            return html.unescape(m.group(1)).strip() if m else ""

        task_id = field("task-id")
        if not task_id:
            continue
        status = field("status").lower()
        summary = field("summary")
        outcome, span_status = "completed", "ok"
        if status in ("killed", "stopped", "cancelled", "canceled"):
            outcome, span_status = "stopped_by_user", "error"
        elif status in ("failed", "error") or re.search(r"\bexit code [1-9]\d*\)?\s*$", summary):
            outcome, span_status = "error", "error"
        out.append(
            {
                "task_id": task_id,
                "tool_use_id": field("tool-use-id"),
                "status": status,
                "terminal": status not in _TASK_NOTE_RUNNING,
                "outcome": outcome,
                "span_status": span_status,
                "summary": summary,
                "event": field("event"),
                "result": m_res.group(1).strip() if m_res else "",
                "output_file": field("output-file"),
            }
        )
    return out


def _task_notes_in_step(st: dict) -> list:
    """Notifications in one Claude transcript line. Gated on the line's own
    structure so tool output or assistant text quoting a notification is ignored."""
    stype = st.get("type")
    raw = ""
    if stype == "queue-operation":
        if st.get("operation") == "enqueue":
            raw = st.get("content")
    elif stype == "attachment":
        att = st.get("attachment")
        if isinstance(att, dict) and att.get("type") == "queued_command" and att.get("commandMode") == "task-notification":
            raw = att.get("prompt")
    elif stype == "user":
        msg = st.get("message")
        origin = st.get("origin")
        if isinstance(msg, dict) and isinstance(origin, dict) and origin.get("kind") == "task-notification":
            raw = msg.get("content")
            if isinstance(raw, list):
                raw = "\n".join(x.get("text", "") for x in raw if isinstance(x, dict) and x.get("type") == "text")
    return parse_task_notifications(raw) if isinstance(raw, str) and raw else []


def task_note_text(note: dict) -> str:
    parts = [note.get("summary") or f"Background task {note.get('task_id')} {note.get('status') or 'update'}"]
    for k in ("event", "result"):
        if note.get(k):
            parts.append(note[k])
    return "\n\n".join(parts).strip()


def read_task_output_tail(path: str, task_id: str, limit: int = 32 * 1024) -> str:
    """Tail of a Claude background command's output file. The path comes from the
    notification, so only Claude's own tasks/<task id>.output file is read."""
    if not path or not task_id:
        return ""
    if os.path.basename(path) != f"{task_id}.output" or os.path.basename(os.path.dirname(path)) != "tasks":
        return ""
    if os.path.islink(path) or not os.path.isfile(path):
        return ""
    try:
        with open(path, "rb") as fh:
            fh.seek(0, os.SEEK_END)
            fh.seek(max(0, fh.tell() - limit))
            return fh.read().decode("utf-8", errors="replace").strip()
    except Exception:
        return ""


def claude_turn_open(base_state_dir: str, conv_info: dict, steps: list) -> bool:
    """Whether a Claude turn is in progress, so a notification joins it rather than starting one."""
    wakeup = read_json_file(os.path.join(base_state_dir, "active_wakeup.json"))
    in_wakeup = bool(wakeup.get("session_id"))
    state_dir = first_str(wakeup, ("state_dir",)) if in_wakeup else base_state_dir
    phase_obj = read_json_file(os.path.join(state_dir, "turn_phase.json"))
    if first_str(phase_obj, ("phase",)) not in ("in_tool", "between_steps"):
        return False
    if not in_wakeup and conv_info.get("finalized") is True:
        # The idle watcher can close a turn without a Stop event.
        if float(conv_info.get("updated_at") or 0.0) >= float(phase_obj.get("updated_at") or 0.0):
            return False
    for st in reversed(steps or []):
        if st.get("type") == "assistant":
            break
        if st.get("type") == "user":
            return "[Request interrupted by user" not in stringify(st.get("message"))
    return True
