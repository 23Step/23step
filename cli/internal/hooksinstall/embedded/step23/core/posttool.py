"""Tool call extraction, result envelope unwrapping, and delayed post-tool hydration."""

import glob
import hashlib
import json
import os

from step23.core.markers import _turn_markers_dir
from step23.core.otlp import make_span
from step23.core.state import read_json_file, write_json_file_atomic
from step23.core.utils import (
    first_str,
    is_ask_user_tool_name,
    parse_iso_ns,
    sanitize_id,
    stringify,
)
from step23.harnesses.gemini.tools import (
    _AGY_CMD_EXIT_RE,
    _ANTIGRAVITY_BG_TASK_RE,
    _BG_CAPABLE_TOOLS,
    _SUBAGENT_CREATED_RE,
    _clean_agy_tool_envelope,
    _match_planner_generic_step,
    _parse_agy_tool_timing_ms,
)


def _step_idx_from_payload(payload: dict):
    if not isinstance(payload, dict):
        return None
    for k in ("stepIdx", "step_idx"):
        if k in payload and payload[k] is not None and not isinstance(payload[k], bool):
            try:
                return int(payload[k])
            except (TypeError, ValueError):
                return None
    return None


def extract_tool_info(payload: dict) -> tuple:
    tc = {}
    for tc_key in ("toolCall", "tool_call", "preToolUse", "postToolUse"):
        cand = payload.get(tc_key)
        if isinstance(cand, dict):
            tc = cand
            break
    tool_name = (
        first_str(tc, ("name", "tool_name", "toolName"))
        or first_str(payload, ("tool_name", "toolName", "mcp_tool", "mcpTool", "function_name"))
    )
    step_idx = _step_idx_from_payload(payload)
    tool_id = (
        first_str(tc, ("id", "tool_use_id", "toolUseId"))
        or first_str(payload, ("tool_use_id", "toolUseId", "tool_id", "toolId"))
        or (str(step_idx) if step_idx is not None else "")
    )
    args_val = None
    for ak in ("args", "arguments", "parameters", "input", "tool_input", "toolInput"):
        if ak in tc and tc[ak] is not None:
            args_val = tc[ak]
            break
    if args_val is None:
        for k in ("tool_input", "toolInput", "toolArgs", "tool_args", "arguments", "args"):
            if k in payload and payload[k] is not None:
                args_val = payload[k]
                break
    if args_val is None and payload.get("edits") is not None:
        edits_val = payload.get("edits")
        if isinstance(edits_val, str) and edits_val.strip().startswith("["):
            try:
                parsed_edits = json.loads(edits_val)
                if isinstance(parsed_edits, list):
                    edits_val = parsed_edits
            except Exception:
                pass
        fp = first_str(payload, ("file_path", "filePath"))
        args_val = {"file_path": fp, "edits": edits_val} if fp else {"edits": edits_val}
    if args_val is None:
        for k in ("command", "file_path", "filePath"):
            if k in payload and payload[k] is not None:
                args_val = payload[k]
                break
    if isinstance(args_val, dict) and is_ask_user_tool_name(tool_name):
        unwrapped = dict(args_val)
        for qk in ("questions", "prompts", "items"):
            qv = unwrapped.get(qk)
            if isinstance(qv, str) and qv.strip().startswith(("[", "{")):
                try:
                    unwrapped[qk] = json.loads(qv)
                except Exception:
                    pass
        args_val = unwrapped
    return tool_name, tool_id, stringify(args_val)


def unwrap_tool_result(result_val, status: str) -> tuple:
    """Unwrap structured Cursor/MCP/Antigravity tool envelopes into clean text and update error status."""
    if isinstance(result_val, str) and result_val:
        result_val = _clean_agy_tool_envelope(result_val)
        m_exit = _AGY_CMD_EXIT_RE.match(result_val.lstrip())
        if m_exit:
            try:
                if int(m_exit.group(1)) != 0:
                    status = "error"
            except (TypeError, ValueError):
                pass
    obj = None
    if isinstance(result_val, dict):
        obj = result_val
    elif isinstance(result_val, str):
        trimmed = result_val.strip()
        if trimmed.startswith("{") and trimmed.endswith("}"):
            try:
                parsed = json.loads(trimmed)
                if isinstance(parsed, dict):
                    obj = parsed
            except Exception:
                obj = None
    if isinstance(obj, dict):
        if obj.get("error") or obj.get("isError") is True or obj.get("is_error") is True:
            status = "error"
        keys = set(obj.keys())
        if "output" in obj and ("exitCode" in obj or "exit_code" in obj) and isinstance(obj.get("output"), str) and keys <= {"output", "exitCode", "exit_code", "stderr", "stdout"}:
            exit_code = obj.get("exitCode") if "exitCode" in obj else obj.get("exit_code")
            if isinstance(exit_code, int) and not isinstance(exit_code, bool) and exit_code != 0:
                status = "error"
            out_text = obj.get("output") or ""
            if isinstance(obj.get("stderr"), str) and obj["stderr"].strip():
                out_text = (out_text.rstrip() + "\n" + obj["stderr"].strip()).strip()
            if isinstance(exit_code, int) and not isinstance(exit_code, bool) and exit_code != 0:
                out_text = f"{out_text.rstrip()}\n[exit_code: {exit_code}]".strip()
            elif not out_text.strip() and exit_code == 0:
                out_text = "[exit_code: 0]"
            return out_text, status
        content_list = obj.get("content")
        if isinstance(content_list, list) and content_list and keys <= {"content", "isError", "is_error", "structuredContent"}:
            text_parts = [
                item["text"]
                for item in content_list
                if isinstance(item, dict) and item.get("type") == "text" and isinstance(item.get("text"), str)
            ]
            if len(text_parts) == len(content_list) and text_parts:
                return "\n".join(text_parts), status
    return stringify(result_val), status


def event_tool_name(ev: str, tool_name: str) -> str:
    """Name a Cursor file or shell hook that does not carry tool_name."""
    if tool_name:
        return tool_name
    return {
        "beforereadfile": "Read",
        "afterreadfile": "Read",
        "beforefileedit": "Edit",
        "afterfileedit": "Edit",
        "beforeshellexecution": "Shell",
        "aftershellexecution": "Shell",
    }.get(ev, "")


def match_transcript_tool_result(payload: dict, steps: list, tool_name: str = "", tool_args_str: str = "") -> str:
    if not steps:
        return ""
    if not tool_name:
        tool_name, _, tool_args_str = extract_tool_info(payload)
    t_low = (tool_name or "").strip().lower()
    want_idx = _step_idx_from_payload(payload)
    matched_pos = -1
    matched_step = None

    if want_idx is not None:
        # In Antigravity, PostToolUse stepIdx is the GENERIC tool step's own step_index.
        for st in steps:
            if st.get("type") == "GENERIC" and st.get("step_index") == want_idx:
                return first_str(st, ("content", "error"))
        for pos, st in enumerate(steps):
            if st.get("type") == "PLANNER_RESPONSE" and st.get("step_index") == want_idx:
                matched_pos = pos
                matched_step = st
                break

    if matched_step is None:
        for pos in range(len(steps) - 1, -1, -1):
            st = steps[pos]
            if st.get("type") in ("USER_INPUT", "user"):
                break
            if st.get("type") == "PLANNER_RESPONSE":
                matched_pos = pos
                matched_step = st
                break
        if matched_step is not None and want_idx is not None:
            base_idx = matched_step.get("step_index")
            if isinstance(base_idx, int) and want_idx > base_idx:
                # stepIdx identifies an unflushed GENERIC step; never steal an earlier sibling's output.
                return ""

    if matched_step is not None and isinstance(matched_step.get("tool_calls"), list):
        gen_st = _match_planner_generic_step(matched_step, steps[matched_pos + 1 :], t_low, tool_args_str)
        return first_str(gen_st, ("content", "error")) if gen_st is not None else ""

    # Non-Antigravity transcript fallback when no PLANNER_RESPONSE tool_calls array exists.
    if want_idx is not None:
        return ""
    for st in reversed(steps):
        if st.get("type") == "PLANNER_RESPONSE":
            break
        if st.get("type") == "GENERIC" and first_str(st, ("content", "error")):
            return first_str(st, ("content", "error"))
    return ""


def record_pending_posttool(
    state_dir: str,
    payload: dict,
    span_seed: str,
    tool_id: str,
    tool_name: str,
    tool_args: str,
    start_ns: int,
    dur_ms: int,
    model: str,
    thinking_level: str,
    transcript_path: str,
) -> None:
    if not state_dir or not span_seed:
        return
    step_idx = _step_idx_from_payload(payload)
    tc = payload.get("toolCall") if isinstance(payload.get("toolCall"), dict) else (
        payload.get("tool_call") if isinstance(payload.get("tool_call"), dict) else {}
    )
    key_part = sanitize_id(f"{step_idx if step_idx is not None else 'na'}-{tool_id or start_ns}", 64) or "tool"
    seed_hash = hashlib.sha256(span_seed.encode("utf-8")).hexdigest()[:12]
    pdir = os.path.join(_turn_markers_dir(state_dir), "pending_posttool")
    path = os.path.join(pdir, f"{start_ns:020d}-{key_part}-{seed_hash}.json")
    write_json_file_atomic(
        path,
        {
            "step_idx": step_idx,
            "span_seed": span_seed,
            "tool_id": tool_id,
            "tool_name": tool_name,
            "tool_args": tool_args,
            "start_ns": int(start_ns or 0),
            "dur_ms": int(dur_ms or 0),
            "model": model or "",
            "thinking_level": thinking_level or "",
            "transcript_path": transcript_path or "",
            "cwd": first_str(payload, ("cwd", "working_directory", "workingDirectory")),
            "tool_call": tc,
        },
    )


def collect_pending_posttool_spans(
    steps: list,
    state_dir: str,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    default_model: str = "",
) -> list:
    if not state_dir or not steps:
        return []
    pdir = os.path.join(_turn_markers_dir(state_dir), "pending_posttool")
    if not os.path.isdir(pdir):
        return []
    files = sorted(glob.glob(os.path.join(pdir, "*.json")))
    if not files:
        return []
    generic_by_idx = {
        st.get("step_index"): st
        for st in steps
        if st.get("type") == "GENERIC" and isinstance(st.get("step_index"), int)
    }
    planner_by_idx = {
        st.get("step_index"): (pos, st)
        for pos, st in enumerate(steps)
        if st.get("type") == "PLANNER_RESPONSE" and isinstance(st.get("step_index"), int)
    }
    out = []
    for pfile in files:
        rec = read_json_file(pfile)
        if not rec or not first_str(rec, ("span_seed",)):
            try:
                os.remove(pfile)
            except Exception:
                pass
            continue
        step_idx = rec.get("step_idx")
        t_name = first_str(rec, ("tool_name",)) or "tool"
        t_low = t_name.lower()
        t_args = first_str(rec, ("tool_args",))
        gen_st = None
        if isinstance(step_idx, int) and not isinstance(step_idx, bool):
            gen_st = generic_by_idx.get(step_idx)
            if gen_st is None and step_idx in planner_by_idx:
                p_pos, p_st = planner_by_idx[step_idx]
                gen_st = _match_planner_generic_step(p_st, steps[p_pos + 1 :], t_low, t_args)
        else:
            for pos in range(len(steps) - 1, -1, -1):
                st = steps[pos]
                if st.get("type") in ("USER_INPUT", "user"):
                    break
                if st.get("type") == "PLANNER_RESPONSE":
                    gen_st = _match_planner_generic_step(st, steps[pos + 1 :], t_low, t_args)
                    break
        if gen_st is None:
            continue
        raw_res = first_str(gen_st, ("content", "error"))
        gen_status = str(gen_st.get("status") or "").upper()
        is_bg_launch = bool(
            raw_res and (_ANTIGRAVITY_BG_TASK_RE.match(raw_res) or _SUBAGENT_CREATED_RE.match(raw_res))
        )
        if gen_status not in ("", "DONE", "ERROR", "CANCELED", "CANCELLED") and not (
            gen_status == "RUNNING" and is_bg_launch
        ):
            continue
        st_err = gen_status == "ERROR" or bool(gen_st.get("error"))
        dur_ms = int(rec.get("dur_ms") or 0)
        if dur_ms <= 0 and raw_res:
            dur_ms = _parse_agy_tool_timing_ms(raw_res)
        res_str, status = unwrap_tool_result(raw_res, "error" if st_err else "ok")
        try:
            os.remove(pfile)
        except Exception:
            pass
        if (t_low in _BG_CAPABLE_TOOLS or t_low == "invoke_subagent") and raw_res:
            bg_dir = os.path.join(_turn_markers_dir(state_dir), "hydrated_posttool_bg")
            bg_rec = dict(rec)
            bg_rec["raw_result"] = raw_res
            write_json_file_atomic(os.path.join(bg_dir, os.path.basename(pfile)), bg_rec)
        if not res_str and status == "ok":
            continue
        out.append(
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=first_str(rec, ("model",)) or default_model,
                hook_event="PostToolUse",
                span_seed=first_str(rec, ("span_seed",)),
                start_ns=int(rec.get("start_ns") or parse_iso_ns(first_str(gen_st, ("created_at",)))),
                duration_ms=dur_ms,
                thinking_level=first_str(rec, ("thinking_level",)),
                extra_attrs={
                    "gen_ai.tool.name": t_name,
                    "gen_ai.tool.call.arguments": t_args,
                    "gen_ai.tool.call.result": res_str,
                    "gen_ai.client.status": status,
                },
            )
        )
    return out


def extract_post_tool_result_str(payload: dict, steps: list) -> str:
    result_val = None
    for k in ("toolResponse", "tool_response", "toolOutput", "tool_output", "result", "output"):
        if k in payload and payload[k] is not None:
            result_val = payload[k]
            break
    if result_val is None and steps:
        tool_name, _, tool_args_str = extract_tool_info(payload)
        matched = match_transcript_tool_result(payload, steps, tool_name, tool_args_str)
        if matched:
            result_val = matched
    return stringify(result_val)
