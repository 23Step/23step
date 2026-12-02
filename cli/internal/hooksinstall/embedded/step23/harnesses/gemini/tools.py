"""Antigravity tool timing/envelope parsing, background-tool regex constants, and planner step matching."""

import re

from step23.core.utils import first_str, normalize_arg_map, parse_iso_ns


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
