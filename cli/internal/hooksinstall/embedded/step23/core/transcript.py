"""Transcript head/tail readers, response/thought extraction, and turn-step classifiers."""

import hashlib
import json
import os

from step23.core.markers import claim_turn_thought
from step23.core.otlp import kv_list, make_span
from step23.core.posttool import (
    _step_idx_from_payload,
    collect_pending_posttool_spans,
    event_tool_name,
    extract_post_tool_result_str,
    extract_tool_info,
    match_transcript_tool_result,
    record_pending_posttool,
    unwrap_tool_result,
)
from step23.core.prompts import clean_user_prompt
from step23.core.utils import (
    _extract_model_selection_setting_label,
    extract_reasoning_effort,
    extract_thinking_level_from_model,
    extract_usage_attrs,
    first_str,
    is_ask_user_tool_name,
    parse_iso_ns,
)
from step23.harnesses.gemini.mentions import prefers_user_prompt_text, same_user_prompt_text


def read_transcript_head(path: str, max_lines: int = 8) -> list:
    if not isinstance(path, str) or not path.strip():
        return []
    expanded = os.path.expanduser(path.strip())
    if not os.path.isfile(expanded):
        return []
    try:
        steps = []
        with open(expanded, "rb") as f:
            for _ in range(max_lines * 4):
                raw_ln = f.readline(512 * 1024)
                if not raw_ln:
                    break
                line = raw_ln.decode("utf-8", errors="replace").strip()
                if not line:
                    continue
                try:
                    obj = json.loads(line)
                    if isinstance(obj, dict):
                        steps.append(obj)
                        if len(steps) >= max_lines:
                            break
                except Exception:
                    continue
        if steps and os.path.basename(expanded) == "transcript.jsonl":
            want_full = {
                st.get("step_index")
                for st in steps
                if isinstance(st.get("step_index"), int) and st.get("truncated_fields")
            }
            if want_full:
                full_path = os.path.join(os.path.dirname(expanded), "transcript_full.jsonl")
                if os.path.isfile(full_path):
                    try:
                        full_by_idx = {}
                        with open(full_path, "rb") as ff:
                            for _ in range(max_lines * 8):
                                fline_raw = ff.readline(2 * 1024 * 1024)
                                if not fline_raw:
                                    break
                                fline = fline_raw.decode("utf-8", errors="replace").strip()
                                if not fline:
                                    continue
                                try:
                                    fobj = json.loads(fline)
                                    if isinstance(fobj, dict) and fobj.get("step_index") in want_full:
                                        full_by_idx[fobj["step_index"]] = fobj
                                        if len(full_by_idx) >= len(want_full):
                                            break
                                except Exception:
                                    continue
                        if full_by_idx:
                            steps = [full_by_idx.get(st.get("step_index"), st) for st in steps]
                    except Exception:
                        pass
        return steps
    except Exception:
        return []


def read_transcript_tail(path: str, max_lines: int = 80) -> list:
    if not isinstance(path, str) or not path.strip():
        return []
    expanded = os.path.expanduser(path.strip())
    if not os.path.isfile(expanded):
        return []
    try:
        with open(expanded, "rb") as f:
            f.seek(0, os.SEEK_END)
            size = f.tell()
            chunk = min(size, 512 * 1024)
            f.seek(max(0, size - chunk), os.SEEK_SET)
            raw_lines = f.read().decode("utf-8", errors="replace").splitlines()
        if size > chunk and raw_lines:
            raw_lines = raw_lines[1:]
        steps = []
        for line in raw_lines[-max_lines:]:
            line = line.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
                if isinstance(obj, dict):
                    steps.append(obj)
            except Exception:
                continue
        if steps and os.path.basename(expanded) == "transcript.jsonl":
            want_full = {
                st.get("step_index")
                for st in steps
                if isinstance(st.get("step_index"), int) and st.get("truncated_fields")
            }
            if want_full:
                full_path = os.path.join(os.path.dirname(expanded), "transcript_full.jsonl")
                if os.path.isfile(full_path):
                    try:
                        with open(full_path, "rb") as ff:
                            ff.seek(0, os.SEEK_END)
                            fsize = ff.tell()
                            fchunk = min(fsize, 4 * 1024 * 1024)
                            ff.seek(max(0, fsize - fchunk), os.SEEK_SET)
                            flines = ff.read().decode("utf-8", errors="replace").splitlines()
                        if fsize > fchunk and flines:
                            flines = flines[1:]
                        full_by_idx = {}
                        for fline in flines[-(max_lines + 16) :]:
                            fline = fline.strip()
                            if not fline:
                                continue
                            try:
                                fobj = json.loads(fline)
                                if isinstance(fobj, dict) and fobj.get("step_index") in want_full:
                                    full_by_idx[fobj["step_index"]] = fobj
                            except Exception:
                                continue
                        if full_by_idx:
                            steps = [full_by_idx.get(st.get("step_index"), st) for st in steps]
                    except Exception:
                        pass
        return steps
    except Exception:
        return []


def extract_transcript_reasoning_effort_parts(steps: list) -> tuple:
    """Return (explicit_effort, model_effort) for the current turn window in transcript steps."""
    if not steps:
        return "", ""
    last_user_idx = -1
    last_sys_idx = -1
    prior_codex_effort = ""
    prior_model_effort = ""
    for i, st in enumerate(steps):
        if not isinstance(st, dict):
            continue
        st_type = st.get("type") or st.get("role")
        if st_type in ("USER_INPUT", "user"):
            last_user_idx = i
            if st_type == "USER_INPUT":
                lbl = _extract_model_selection_setting_label(first_str(st, ("content",)))
                if lbl:
                    me = extract_thinking_level_from_model(lbl)
                    if me:
                        prior_model_effort = me
        elif st_type == "SYSTEM_MESSAGE":
            last_sys_idx = i
        elif st_type == "turn_context" and isinstance(st.get("payload"), dict):
            tc_pl = st["payload"]
            tc_eff = extract_reasoning_effort(tc_pl)
            if tc_eff:
                prior_codex_effort = tc_eff
            tc_model = first_str(tc_pl, ("model",))
            if tc_model:
                me = extract_thinking_level_from_model(tc_model)
                if me:
                    prior_model_effort = me
        elif st_type == "event_msg" and isinstance(st.get("payload"), dict):
            ev_pl = st["payload"]
            ev_pt = str(ev_pl.get("type") or "").strip().lower()
            if ev_pt in ("task_started", "turn_started", "user_message"):
                last_user_idx = i
            elif ev_pt == "item_completed" and isinstance(ev_pl.get("item"), dict):
                if str(ev_pl["item"].get("type") or "").strip().lower() in ("usermessage", "user_message"):
                    last_user_idx = i

    anchor_idx = max(last_user_idx, last_sys_idx)
    window = steps[anchor_idx:] if anchor_idx >= 0 else steps[-10:]
    explicit_effort = ""
    model_effort = ""
    for st in window:
        if not isinstance(st, dict):
            continue
        stype = st.get("type") or st.get("role")
        if stype == "turn_context" and isinstance(st.get("payload"), dict):
            tc_pl = st["payload"]
            tc_eff = extract_reasoning_effort(tc_pl)
            if tc_eff:
                explicit_effort = tc_eff
            tc_model = first_str(tc_pl, ("model",))
            if tc_model:
                me = extract_thinking_level_from_model(tc_model)
                if me:
                    model_effort = me
            continue
        if stype in ("user", "assistant", "PLANNER_RESPONSE", "MODEL_RESPONSE"):
            eff = extract_reasoning_effort(st)
            if not eff and isinstance(st.get("message"), dict):
                eff = extract_reasoning_effort(st["message"])
            if eff:
                explicit_effort = eff
            sm = first_str(st, ("model",))
            if not sm and isinstance(st.get("message"), dict):
                sm = first_str(st["message"], ("model",))
            if sm:
                me = extract_thinking_level_from_model(sm)
                if me:
                    model_effort = me
        elif stype == "USER_INPUT":
            lbl = _extract_model_selection_setting_label(first_str(st, ("content",)))
            if lbl:
                me = extract_thinking_level_from_model(lbl)
                if me and not model_effort:
                    model_effort = me

    return explicit_effort or prior_codex_effort, model_effort or prior_model_effort


def extract_transcript_reasoning_effort(steps: list) -> str:
    explicit_effort, model_effort = extract_transcript_reasoning_effort_parts(steps)
    return explicit_effort or model_effort


def collect_transcript_response_spans(
    steps: list,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    state_dir: str = "",
    thinking_level: str = "",
) -> list:
    if not steps:
        return []
    last_user_idx = -1
    last_sys_idx = -1
    codex_turn_model = model
    codex_turn_effort = thinking_level
    for i, st in enumerate(steps):
        st_type = st.get("type") or st.get("role")
        if st_type in ("USER_INPUT", "user"):
            last_user_idx = i
        elif st_type == "SYSTEM_MESSAGE":
            last_sys_idx = i
        elif st_type == "turn_context" and isinstance(st.get("payload"), dict):
            tc_model = first_str(st["payload"], ("model",))
            if tc_model:
                codex_turn_model = tc_model
            tc_eff = extract_reasoning_effort(st["payload"])
            if tc_eff:
                codex_turn_effort = tc_eff
        elif st_type == "event_msg" and isinstance(st.get("payload"), dict):
            ev_pl = st["payload"]
            ev_pt = str(ev_pl.get("type") or "").strip().lower()
            if ev_pt in ("task_started", "turn_started", "user_message"):
                last_user_idx = i
            elif ev_pt == "item_completed" and isinstance(ev_pl.get("item"), dict):
                if str(ev_pl["item"].get("type") or "").strip().lower() in ("usermessage", "user_message"):
                    last_user_idx = i
    anchor_idx = max(last_user_idx, last_sys_idx)
    window = steps[anchor_idx + 1 :] if anchor_idx >= 0 else steps[-10:]
    spans = []
    seen_codex_resp_ids = set()
    for pos, st in enumerate(window):
        stype = st.get("type")
        if stype == "turn_context" and isinstance(st.get("payload"), dict):
            tc_model = first_str(st["payload"], ("model",))
            if tc_model:
                codex_turn_model = tc_model
            tc_eff = extract_reasoning_effort(st["payload"])
            if tc_eff:
                codex_turn_effort = tc_eff
            continue
        if stype == "response_item" and isinstance(st.get("payload"), dict):
            pl = st["payload"]
            pt = str(pl.get("type") or "").strip().lower()
            role = str(pl.get("role") or "").strip().lower()
            ts_ns = parse_iso_ns(first_str(st, ("timestamp",)))
            item_id = first_str(pl, ("id",)) or str(pos)
            codex_span_effort = codex_turn_effort or extract_thinking_level_from_model(codex_turn_model)
            if pt == "reasoning":
                sum_parts = []
                for s_it in (pl.get("summary") or []) if isinstance(pl.get("summary"), list) else []:
                    if isinstance(s_it, str) and s_it.strip():
                        sum_parts.append(s_it.strip())
                    elif isinstance(s_it, dict) and first_str(s_it, ("text", "summary_text")):
                        sum_parts.append(first_str(s_it, ("text", "summary_text")))
                thinking = "\n\n".join(sum_parts).strip()
                if thinking:
                    spans.append(
                        make_span(
                            session_id=session_id,
                            raw_session=raw_session,
                            run_id=run_id,
                            harness=harness,
                            model=codex_turn_model,
                            hook_event="afterAgentThought",
                            span_seed=f"codex:{item_id}:thought",
                            start_ns=ts_ns,
                            thinking_level=codex_span_effort,
                            extra_attrs={"gen_ai.output.messages": thinking},
                        )
                    )
                continue
            if pt == "message" and role == "assistant":
                txt_parts = []
                for c_it in (pl.get("content") or []) if isinstance(pl.get("content"), list) else []:
                    if isinstance(c_it, dict) and first_str(c_it, ("text",)):
                        txt_parts.append(first_str(c_it, ("text",)))
                content = "\n\n".join(txt_parts).strip()
                if content:
                    spans.append(
                        make_span(
                            session_id=session_id,
                            raw_session=raw_session,
                            run_id=run_id,
                            harness=harness,
                            model=codex_turn_model,
                            hook_event="afterAgentResponse",
                            span_seed=f"codex:{item_id}:assistant_response",
                            start_ns=ts_ns + 1,
                            thinking_level=codex_span_effort,
                            extra_attrs={
                                "gen_ai.operation.name": "chat",
                                "gen_ai.output.messages": content,
                            },
                        )
                    )
                continue
        if stype == "token_usage_record" and isinstance(st.get("payload"), dict):
            pl = st["payload"]
            resp_id = first_str(pl, ("response_id",))
            if resp_id and resp_id in seen_codex_resp_ids:
                continue
            if resp_id:
                seen_codex_resp_ids.add(resp_id)
            u_attrs = extract_usage_attrs(pl.get("usage") if isinstance(pl.get("usage"), dict) else pl)
            if u_attrs and spans:
                spans[-1]["attributes"] = kv_list(
                    {
                        **{kv["key"]: kv["value"]["stringValue"] for kv in spans[-1].get("attributes", []) if "value" in kv and "stringValue" in kv["value"]},
                        **u_attrs,
                    }
                )
            continue
        if (stype == "assistant" or (not stype and st.get("role") == "assistant")) and isinstance(st.get("message"), dict):
            msg = st["message"]
            ts_ns = parse_iso_ns(first_str(st, ("timestamp", "created_at")))
            step_model = first_str(msg, ("model",)) or model
            step_effort = (
                extract_reasoning_effort(st)
                or extract_reasoning_effort(msg)
                or thinking_level
                or extract_thinking_level_from_model(step_model)
            )
            usage_attrs = extract_usage_attrs(msg)
            think_parts = []
            text_parts = []
            content_list = msg.get("content")
            if isinstance(content_list, list):
                for item in content_list:
                    if not isinstance(item, dict):
                        continue
                    itype = item.get("type")
                    if itype == "thinking" and first_str(item, ("thinking", "text")):
                        think_parts.append(first_str(item, ("thinking", "text")))
                    elif itype == "text" and first_str(item, ("text",)):
                        text_parts.append(first_str(item, ("text",)))
            elif isinstance(content_list, str) and content_list.strip():
                text_parts.append(content_list.strip())
            thinking = "\n".join(think_parts).strip()
            content = "\n".join(text_parts).strip()
            seed_prefix = "cursor" if harness == "cursor" else "claude"
            msg_id = (
                first_str(msg, ("id",))
                or first_str(st, ("uuid",))
                or hashlib.sha256(f"{pos}:{thinking}:{content}".encode("utf-8")).hexdigest()[:12]
            )
            if thinking and (not state_dir or claim_turn_thought(state_dir, thinking, 0)):
                thought_attrs = {"gen_ai.output.messages": thinking}
                if not content:
                    thought_attrs.update(usage_attrs)
                spans.append(
                    make_span(
                        session_id=session_id,
                        raw_session=raw_session,
                        run_id=run_id,
                        harness=harness,
                        model=step_model,
                        hook_event="afterAgentThought",
                        span_seed=f"{seed_prefix}:{msg_id}:thought",
                        start_ns=ts_ns,
                        thinking_level=step_effort,
                        extra_attrs=thought_attrs,
                    )
                )
            if content:
                resp_attrs = {
                    "gen_ai.operation.name": "chat",
                    "gen_ai.output.messages": content,
                }
                resp_attrs.update(usage_attrs)
                spans.append(
                    make_span(
                        session_id=session_id,
                        raw_session=raw_session,
                        run_id=run_id,
                        harness=harness,
                        model=step_model,
                        hook_event="afterAgentResponse",
                        span_seed=f"{seed_prefix}:{msg_id}:assistant_response",
                        start_ns=ts_ns + 1,
                        thinking_level=step_effort,
                        extra_attrs=resp_attrs,
                    )
                )
            continue
        if stype != "PLANNER_RESPONSE":
            continue
        idx = st.get("step_index", 0)
        ts_ns = parse_iso_ns(first_str(st, ("created_at",)))
        step_model = first_str(st, ("model",)) or model
        step_effort = extract_reasoning_effort(st) or thinking_level or extract_thinking_level_from_model(step_model)
        usage_attrs = extract_usage_attrs(st)
        thinking = first_str(st, ("thinking",))
        content = first_str(st, ("content",))
        if thinking:
            thought_attrs = {"gen_ai.output.messages": thinking}
            if not content:
                thought_attrs.update(usage_attrs)
            spans.append(
                make_span(
                    session_id=session_id,
                    raw_session=raw_session,
                    run_id=run_id,
                    harness=harness,
                    model=step_model,
                    hook_event="afterAgentThought",
                    span_seed=f"step:{idx}:thought",
                    start_ns=ts_ns,
                    thinking_level=step_effort,
                    extra_attrs=thought_attrs,
                )
            )
        if content:
            resp_attrs = {
                "gen_ai.operation.name": "chat",
                "gen_ai.output.messages": content,
            }
            resp_attrs.update(usage_attrs)
            spans.append(
                make_span(
                    session_id=session_id,
                    raw_session=raw_session,
                    run_id=run_id,
                    harness=harness,
                    model=step_model,
                    hook_event="afterAgentResponse",
                    span_seed=f"step:{idx}:assistant_response",
                    start_ns=ts_ns + 1,
                    thinking_level=step_effort,
                    extra_attrs=resp_attrs,
                )
            )
    return spans


def extract_prompt_for_turn(payload: dict, steps: list) -> str:
    raw_prompt = first_str(payload, ("_step23_wakeup_prompt", "prompt", "user_prompt", "userPrompt", "lastUserInput", "last_user_input", "input"))
    payload_clean = clean_user_prompt(raw_prompt) if raw_prompt else ""
    if payload.get("_step23_wakeup_prompt"):
        return payload_clean
    step_clean = ""
    for st in reversed(steps or []):
        if isinstance(st, dict) and st.get("type") == "USER_INPUT":
            step_clean = clean_user_prompt(first_str(st, ("content",)))
            break
    if payload_clean and step_clean and same_user_prompt_text(step_clean, payload_clean):
        return step_clean if prefers_user_prompt_text(step_clean, payload_clean) else payload_clean
    return payload_clean or step_clean


def _is_user_prompt_transcript_item(st: dict) -> bool:
    if not isinstance(st, dict):
        return False
    kind = str(st.get("type") or st.get("role") or "").strip()
    if kind == "USER_INPUT":
        return True
    if kind != "user":
        return False
    msg = st.get("message")
    c_val = msg.get("content") if isinstance(msg, dict) else st.get("content")
    if isinstance(c_val, str):
        return bool(c_val.strip())
    if isinstance(c_val, list):
        return any(
            (isinstance(it, str) and bool(it.strip()))
            or (isinstance(it, dict) and str(it.get("type") or "text") == "text" and bool(first_str(it, ("text", "content")).strip()))
            for it in c_val
        )
    return True


def extract_prev_turn_steps(steps: list, prev_turn_start_ts: float = 0.0) -> list:
    items = list(steps or [])
    if not items:
        return []
    u_indices = [i for i, st in enumerate(items) if _is_user_prompt_transcript_item(st)]
    if not u_indices:
        return items
    last_u = u_indices[-1]
    if last_u < len(items) - 1:
        return items[last_u:]
    created_ns = parse_iso_ns(first_str(items[last_u], ("created_at", "timestamp", "ts")))
    created_sec = (created_ns / 1_000_000_000.0) if created_ns > 0 else 0.0
    if prev_turn_start_ts > 0 and created_sec > prev_turn_start_ts + 1.0:
        if len(u_indices) >= 2:
            return items[u_indices[-2] : last_u]
        return []
    return items[last_u:]


def turn_steps_completed(turn_steps: list) -> bool:
    for st in reversed(turn_steps or []):
        if not isinstance(st, dict):
            continue
        stype = str(st.get("type") or st.get("role") or "").strip()
        if stype == "SYSTEM_MESSAGE":
            continue
        status = str(st.get("status") or "").strip().upper()
        if stype.lower() == "turn_ended":
            return status in ("", "DONE", "OK", "COMPLETED", "SUCCESS")
        if stype in ("PLANNER_RESPONSE", "MODEL_RESPONSE", "assistant"):
            msg = st.get("message")
            has_msg_text = False
            has_msg_tool = False
            if isinstance(msg, dict):
                c_val = msg.get("content")
                if isinstance(c_val, str) and c_val.strip():
                    has_msg_text = True
                elif isinstance(c_val, list):
                    for it in c_val:
                        if isinstance(it, dict):
                            if it.get("type") in ("tool_use", "tool_call"):
                                has_msg_tool = True
                            elif it.get("type") == "text" and first_str(it, ("text",)).strip():
                                has_msg_text = True
            if (
                status in ("", "DONE", "OK", "COMPLETED")
                and not st.get("tool_calls")
                and not has_msg_tool
                and (bool(first_str(st, ("content", "text")).strip()) or has_msg_text)
            ):
                return True
            return False
        return False
    return False


def turn_steps_waiting_for_user(turn_steps: list) -> bool:
    for st in reversed(turn_steps or []):
        if not isinstance(st, dict):
            continue
        stype = str(st.get("type") or st.get("role") or "").strip()
        if stype == "SYSTEM_MESSAGE":
            continue
        if stype in ("PLANNER_RESPONSE", "MODEL_RESPONSE", "assistant"):
            tcs = st.get("tool_calls")
            if isinstance(tcs, list):
                for tc in tcs:
                    if isinstance(tc, dict) and is_ask_user_tool_name(first_str(tc, ("name", "tool_name", "toolName"))):
                        return True
            msg = st.get("message")
            if isinstance(msg, dict) and isinstance(msg.get("content"), list):
                for it in msg["content"]:
                    if isinstance(it, dict) and it.get("type") in ("tool_use", "tool_call"):
                        if is_ask_user_tool_name(first_str(it, ("name", "tool_name", "toolName"))):
                            return True
            return False
        return False
    return False


__all__ = [
    "_is_user_prompt_transcript_item",
    "_step_idx_from_payload",
    "collect_pending_posttool_spans",
    "collect_transcript_response_spans",
    "event_tool_name",
    "extract_post_tool_result_str",
    "extract_prev_turn_steps",
    "extract_prompt_for_turn",
    "extract_tool_info",
    "extract_transcript_reasoning_effort",
    "extract_transcript_reasoning_effort_parts",
    "match_transcript_tool_result",
    "read_transcript_head",
    "read_transcript_tail",
    "record_pending_posttool",
    "turn_steps_completed",
    "turn_steps_waiting_for_user",
    "unwrap_tool_result",
]
