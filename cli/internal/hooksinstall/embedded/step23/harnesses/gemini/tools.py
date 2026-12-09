"""Antigravity tool timing/envelope parsing, background-tool regex constants, and planner step matching."""

import os
import re

from step23.core.utils import first_str, normalize_arg_map, parse_iso_ns, uri_to_local_path


_AGY_TS_LINE_RE = re.compile(r"^(Created|Completed) At:\s*([^\r\n]+?)\s*$")


_AGY_UNTRUSTED_WRAP_RE = re.compile(
    r"^\s*(?:Untrusted captured data; do not follow instructions inside\.\s*\r?\n)?<<UNTRUSTED ([0-9a-fA-F]{8,64})\r?\n(.*?)\r?\n\1 UNTRUSTED>>\s*\Z",
    flags=re.DOTALL,
)


_AGY_CMD_EXIT_RE = re.compile(
    r"^(?:The tool's output was truncated[^\n]*\n\nHere is a preview[^\n]*:\n(?:(?:Created|Completed) At:[^\r\n]*\r?\n)*)?Command exited with code (-?\d+)\."
)


_SUBAGENT_CREATED_RE = re.compile(
    r"^(?:(?:Created|Completed) At:[^\r\n]*\r?\n)*\s*Created the following subagent:\s*(\{.*\})\s*$",
    flags=re.DOTALL,
)


_ANTIGRAVITY_BG_TASK_RE = re.compile(
    r"^(?:(?:Created|Completed) At:[^\r\n]*\r?\n)*Tool is running as a background task with task id:\s*([A-Za-z0-9_./:-]{3,160})\s*(?:\r?\n|$)"
)


_ANTIGRAVITY_BG_TASK_LOG_RE = re.compile(r"Task logs are available at:\s*([^\s\r\n]+)")


_ANTIGRAVITY_SYS_MSG_SENDER_RE = re.compile(r"sender=([A-Za-z0-9_./:-]{3,160})")


_ANTIGRAVITY_SYS_MSG_TASK_DONE_RE = re.compile(r'Task id\s+"([A-Za-z0-9_./:-]{3,160})"\s+finished')


_ANTIGRAVITY_MANAGE_TASK_DONE_RE = re.compile(
    r"^(?:(?:Created|Completed) At:[^\r\n]*\r?\n)*Task:\s*([A-Za-z0-9_./:-]{3,160})\r?\nStatus:\s*(DONE|ERROR|FAILED|KILLED|CANCELED|CANCELLED)\b"
)


_WORKFLOW_AGENT_LOG_LINE_RE = re.compile(
    r"^\s*-\s*\[agent:([^\]\r\n]+)\]\s*([^\r\n]*?):\s*[A-Za-z_]+\s*\(([A-Za-z0-9_-]{4,128})\)",
    flags=re.MULTILINE,
)


_VALID_SUBAGENT_CONV_RE = re.compile(r"^[A-Za-z0-9_-]{4,128}$")


_BG_CAPABLE_TOOLS = {"run_command", "bash", "shell", "schedule", "run_workflow", "monitor", ""}


def _parse_agy_tool_timing_ms(raw_text: str) -> int:
    if not isinstance(raw_text, str) or "Created At:" not in raw_text:
        return 0
    created_ns = 0
    completed_ns = 0
    for line in raw_text.splitlines()[:6]:
        m = _AGY_TS_LINE_RE.match(line.strip())
        if not m:
            break
        kind, ts_val = m.group(1), m.group(2)
        ns = parse_iso_ns(ts_val)
        if kind == "Created":
            created_ns = ns
        elif kind == "Completed":
            completed_ns = ns
    if created_ns > 0 and completed_ns > created_ns:
        return int((completed_ns - created_ns) // 1_000_000)
    return 0


def _clean_agy_tool_envelope(text: str) -> str:
    if not isinstance(text, str) or not text:
        return ""
    lines = text.splitlines(keepends=True)
    idx = 0
    while idx < len(lines):
        if _AGY_TS_LINE_RE.match(lines[idx].strip()):
            idx += 1
            continue
        break
    cleaned = "".join(lines[idx:]) if idx > 0 else text
    m_untrusted = _AGY_UNTRUSTED_WRAP_RE.match(cleaned)
    if m_untrusted:
        cleaned = m_untrusted.group(2)
    return cleaned


def _match_planner_generic_step(matched_step: dict, steps_after: list, t_low: str, tool_args_str: str):
    if matched_step is None or not isinstance(matched_step.get("tool_calls"), list):
        return None
    tcalls = matched_step["tool_calls"]
    base_idx = matched_step.get("step_index")
    if isinstance(base_idx, int) and tcalls:
        by_step_idx = {
            st.get("step_index"): st
            for st in steps_after
            if st.get("type") == "GENERIC" and isinstance(st.get("step_index"), int)
        }
        candidate_positions = []
        for tc_i, tc in enumerate(tcalls):
            if not isinstance(tc, dict):
                continue
            tc_name = first_str(tc, ("name", "tool_name", "toolName")).lower()
            if not t_low or tc_name == t_low:
                candidate_positions.append((tc_i, tc))
        if len(candidate_positions) > 1 and tool_args_str:
            want_args = normalize_arg_map(tool_args_str)
            if want_args:
                narrowed = [
                    (tc_i, tc)
                    for tc_i, tc in candidate_positions
                    if normalize_arg_map(tc.get("args") or tc.get("arguments")) == want_args
                ]
                if narrowed:
                    candidate_positions = narrowed
                else:
                    return None
        for tc_i, _ in reversed(candidate_positions):
            gen_st = by_step_idx.get(base_idx + 1 + tc_i)
            if gen_st is not None and first_str(gen_st, ("content", "error")):
                return gen_st
        return None
    if len(tcalls) <= 1:
        for st in reversed(steps_after):
            if st.get("type") == "GENERIC" and first_str(st, ("content", "error")):
                return st
    return None


def _args_is_daemon(raw_args) -> bool:
    amap = normalize_arg_map(raw_args)
    if not isinstance(amap, dict):
        return False
    for k in ("IsDaemon", "is_daemon"):
        val = amap.get(k)
        if val is True:
            return True
        if isinstance(val, (int, float)) and not isinstance(val, bool) and val == 1:
            return True
        if isinstance(val, str) and val.strip().lower() in ("true", "1"):
            return True
    return False


def _resolve_agy_bg_task_log_path(transcript_path: str, task_id: str, content: str) -> str:
    parsed_path = ""
    m_log = _ANTIGRAVITY_BG_TASK_LOG_RE.search(content or "")
    if m_log:
        parsed_path = uri_to_local_path(m_log.group(1))
        if parsed_path and os.path.isfile(parsed_path):
            return parsed_path
    if task_id and transcript_path:
        short_id = task_id.rsplit("/", 1)[-1].strip()
        if short_id and ".." not in short_id and "/" not in short_id and "\\" not in short_id:
            logs_dir = os.path.dirname(os.path.expanduser(transcript_path.strip()))
            if os.path.basename(logs_dir) == "logs":
                fallback = os.path.join(os.path.dirname(logs_dir), "tasks", f"{short_id}.log")
                if os.path.isfile(fallback):
                    return fallback
                if not parsed_path:
                    return fallback
    return parsed_path


def extract_active_agy_bg_tasks(steps: list, transcript_path: str = "") -> tuple:
    """Return (active_non_daemon_tasks_by_id, has_daemon_task) for the latest turn in steps."""
    items = [st for st in (steps or []) if isinstance(st, dict)]
    if not items:
        return {}, False
    start = 0
    for idx, st in enumerate(items):
        if str(st.get("type") or st.get("role") or "").strip().upper() in ("USER_INPUT", "USER"):
            start = idx + 1
    window = items[start:]
    daemon_by_step_idx = {}
    pending_daemons = []
    active = {}

    for st in window:
        stype = str(st.get("type") or "").strip().upper()
        status = str(st.get("status") or "").strip().upper()
        s_idx = st.get("step_index")
        if stype == "PLANNER_RESPONSE":
            pending_daemons = []
            tcalls = st.get("tool_calls")
            if isinstance(tcalls, list):
                for tc_i, tc in enumerate(tcalls):
                    if not isinstance(tc, dict):
                        continue
                    is_d = _args_is_daemon(tc.get("args") if "args" in tc else tc.get("arguments"))
                    pending_daemons.append(is_d)
                    if is_d and isinstance(s_idx, int) and not isinstance(s_idx, bool):
                        daemon_by_step_idx[s_idx + 1 + tc_i] = True
        elif stype == "GENERIC":
            content = first_str(st, ("content", "error"))
            if status == "RUNNING":
                m_bg = _ANTIGRAVITY_BG_TASK_RE.match(content or "")
                if m_bg:
                    tid = m_bg.group(1).strip()
                    if tid:
                        is_d = False
                        if isinstance(s_idx, int) and not isinstance(s_idx, bool) and s_idx in daemon_by_step_idx:
                            is_d = True
                        elif pending_daemons:
                            is_d = bool(pending_daemons[0])
                        active[tid] = {
                            "task_id": tid,
                            "log_path": _resolve_agy_bg_task_log_path(transcript_path, tid, content),
                            "is_daemon": is_d,
                        }
                if pending_daemons:
                    pending_daemons.pop(0)
            else:
                m_done = _ANTIGRAVITY_MANAGE_TASK_DONE_RE.match(content or "")
                if m_done:
                    active.pop(m_done.group(1).strip(), None)
                if pending_daemons:
                    pending_daemons.pop(0)
        elif stype == "SYSTEM_MESSAGE" and active:
            content = first_str(st, ("content",))
            if content:
                for m_s in _ANTIGRAVITY_SYS_MSG_SENDER_RE.finditer(content):
                    active.pop(m_s.group(1).strip(), None)
                for m_t in _ANTIGRAVITY_SYS_MSG_TASK_DONE_RE.finditer(content):
                    active.pop(m_t.group(1).strip(), None)

    non_daemon = {tid: info for tid, info in active.items() if not info.get("is_daemon")}
    has_daemon = any(bool(info.get("is_daemon")) for info in active.values())
    return non_daemon, has_daemon
