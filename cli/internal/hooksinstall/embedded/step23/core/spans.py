"""Hook event to OTLP span translation, decomposed cleanly by lifecycle event family."""

import hashlib
import json
import os

from step23.core.finalize import (
    _merge_session_meta_into_finalize_body,
    classify_unfinalized_turn,
    extract_stop_outcome,
    finalize_from_hook,
    finalize_run,
)
from step23.core.markers import (
    claim_turn_thought,
    consume_turn_write_file,
    has_turn_pre_tool,
    has_turn_response,
    read_turn_meta,
    read_turn_prompt_ts_exact,
    read_turn_start_exact,
    record_turn_pre_tool,
    record_turn_response,
    save_turn_meta,
)
from step23.core.otlp import _stamp_span_hostname, make_span, resolve_otlp_client_name
from step23.core.prompts import clean_user_prompt
from step23.core.transcript import (
    collect_pending_posttool_spans,
    collect_transcript_response_spans,
    event_tool_name,
    extract_tool_info,
    extract_transcript_reasoning_effort_parts,
    match_transcript_tool_result,
    read_transcript_tail,
    record_pending_posttool,
    unwrap_tool_result,
)
from step23.core.utils import (
    _parse_invocation_num,
    extract_reasoning_effort,
    extract_thinking_level_from_model,
    extract_usage_attrs,
    first_int,
    first_str,
    is_first_step_tool_call,
    is_waiting_notification_payload,
    parse_iso_ns,
    resolve_hostname,
    stringify,
)
from step23.harnesses.gemini.mentions import (
    parse_system_messages,
    prefers_user_prompt_text,
    same_user_prompt_text,
)
from step23.harnesses.gemini.tools import _parse_agy_tool_timing_ms


def build_spans(
    payload: dict,
    event_name: str,
    session_id: str,
    raw_session: str,
    run_id: str,
    default_harness: str = "gemini",
    prompt_already_sent: bool = False,
    state_dir: str = "",
    argv: list = None,
) -> list:
    spans = _build_spans_impl(
        payload,
        event_name,
        session_id,
        raw_session,
        run_id,
        default_harness=default_harness,
        prompt_already_sent=prompt_already_sent,
        state_dir=state_dir,
        argv=argv,
    )
    return _stamp_span_hostname(spans, resolve_hostname(payload))


def _build_prompt_spans(
    ev: str,
    payload: dict,
    steps: list,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    thinking_level: str,
    gen_id: str,
    now_ns: int,
    prompt_already_sent: bool,
    state_dir: str,
) -> list:
    spans = []
    if state_dir and steps and run_id:
        spans.extend(collect_pending_posttool_spans(steps, state_dir, session_id, raw_session, run_id, harness, model))
    if prompt_already_sent or payload.get("_step23_wakeup_pending") or (ev == "beforemodel" and run_id):
        return spans

    raw_prompt = first_str(
        payload,
        ("_step23_wakeup_prompt", "prompt", "user_prompt", "userPrompt", "lastUserInput", "last_user_input", "input", "task"),
    )
    payload_prompt = clean_user_prompt(raw_prompt) if raw_prompt else ""
    user_step = None
    sys_step = None
    if not payload.get("_step23_wakeup_prompt"):
        for st in reversed(steps):
            if st.get("type") == "USER_INPUT" and user_step is None:
                user_step = st
                break
            if st.get("type") == "SYSTEM_MESSAGE" and sys_step is None:
                sys_step = st
    else:
        for st in reversed(steps):
            if st.get("type") == "SYSTEM_MESSAGE":
                sys_step = st
                break

    if payload_prompt and user_step is not None and not payload.get("_step23_wakeup_prompt"):
        step_prompt = clean_user_prompt(first_str(user_step, ("content",)))
        if not same_user_prompt_text(step_prompt, payload_prompt):
            # Transcript has not flushed the new USER_INPUT yet; do not reuse a previous turn's step/timestamp.
            user_step = None
        elif prefers_user_prompt_text(step_prompt, payload_prompt):
            payload_prompt = step_prompt

    if not raw_prompt and user_step:
        raw_prompt = first_str(user_step, ("content",))
    elif not raw_prompt and sys_step is not None and user_step is None:
        parsed_msgs = parse_system_messages(first_str(sys_step, ("content",)))
        if parsed_msgs:
            raw_prompt = parsed_msgs[-1].get("content") or ""
    prompt = payload_prompt or clean_user_prompt(raw_prompt)

    inv_num = _parse_invocation_num(payload)
    is_continuation = False
    if inv_num is not None:
        t_meta = read_turn_meta(state_dir) if state_dir else {}
        min_cont = 1 if t_meta.get("first_inv_num") == 0 else 2
        if inv_num >= min_cont and (run_id or (user_step is None and not payload.get("_step23_wakeup_prompt"))):
            is_continuation = True

    if prompt and not is_continuation:
        if user_step is not None and not payload.get("_step23_wakeup_prompt"):
            seed = f"user_input:{user_step.get('step_index', 0)}"
            ts_ns = parse_iso_ns(first_str(user_step, ("created_at",)))
            prev_max_ns = 0
            for prev_st in steps:
                if prev_st is user_step:
                    break
                p_iso = first_str(prev_st, ("created_at", "timestamp", "ts"))
                if p_iso:
                    prev_max_ns = max(prev_max_ns, parse_iso_ns(p_iso))
            if prev_max_ns > 0 and ts_ns < prev_max_ns:
                ts_ns = now_ns if now_ns >= prev_max_ns else prev_max_ns
        elif sys_step is not None and (payload.get("_step23_wakeup_prompt") or not payload_prompt):
            seed = f"sys_input:{sys_step.get('step_index', 0)}:{hashlib.sha256(prompt.encode('utf-8')).hexdigest()[:12]}"
            ts_ns = parse_iso_ns(first_str(sys_step, ("created_at",)))
        else:
            init_steps = gen_id or payload.get("initialNumSteps", payload.get("initial_num_steps", ""))
            seed = f"user_input:{init_steps}:{hashlib.sha256(prompt.encode('utf-8')).hexdigest()[:16]}"
            ts_ns = now_ns
        if state_dir:
            save_turn_meta(state_dir, model=model, thinking_level=thinking_level, generation_id=gen_id)
        spans.append(
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event="UserPromptSubmit",
                span_seed=seed,
                start_ns=ts_ns,
                thinking_level=thinking_level,
                extra_attrs={
                    "gen_ai.operation.name": "chat",
                    "gen_ai.input.messages": prompt,
                },
            )
        )
    return spans


def _build_pretool_spans(
    ev: str,
    payload: dict,
    steps: list,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    thinking_level: str,
    now_ns: int,
    state_dir: str,
) -> list:
    spans = []
    if state_dir and steps:
        spans.extend(collect_pending_posttool_spans(steps, state_dir, session_id, raw_session, run_id, harness, model))
    spans.extend(
        collect_transcript_response_spans(
            steps, session_id, raw_session, run_id, harness, model, thinking_level=thinking_level
        )
    )
    tool_name, tool_id, tool_args = extract_tool_info(payload)
    tool_name = event_tool_name(ev, tool_name) or tool_name
    if state_dir and ev in ("beforereadfile", "beforeshellexecution", "beforemcpexecution") and has_turn_pre_tool(state_dir, tool_id):
        return spans
    if state_dir and ev == "pretooluse":
        record_turn_pre_tool(state_dir, tool_id, tool_name, tool_args)
    seed = f"pretool:{tool_id or now_ns}:{tool_name}:{hashlib.sha256(tool_args.encode('utf-8')).hexdigest()[:12]}"
    pre_attrs = {
        "gen_ai.operation.name": "execute_tool",
        "gen_ai.tool.name": tool_name or "tool",
        "gen_ai.tool.call.arguments": tool_args,
    }
    pre_model = model
    payload_usage = extract_usage_attrs(payload)
    if payload_usage:
        pre_attrs.update(payload_usage)
    elif steps:
        raw_step_idx = payload.get("stepIdx", payload.get("step_idx"))
        matched_step = None
        if raw_step_idx is not None:
            try:
                want_idx = int(raw_step_idx)
                for st in reversed(steps):
                    if st.get("type") == "PLANNER_RESPONSE" and st.get("step_index") == want_idx:
                        matched_step = st
                        break
            except (TypeError, ValueError):
                matched_step = None
        if matched_step is None:
            for st in reversed(steps):
                if st.get("type") == "USER_INPUT":
                    break
                if st.get("type") == "PLANNER_RESPONSE":
                    matched_step = st
                    break
        if (
            matched_step is not None
            and not first_str(matched_step, ("thinking",))
            and not first_str(matched_step, ("content",))
            and is_first_step_tool_call(matched_step, tool_name, payload)
        ):
            pre_attrs.update(extract_usage_attrs(matched_step))
            pre_model = first_str(matched_step, ("model",)) or pre_model
    spans.append(
        make_span(
            session_id=session_id,
            raw_session=raw_session,
            run_id=run_id,
            harness=harness,
            model=pre_model,
            hook_event="PreToolUse",
            span_seed=seed,
            start_ns=now_ns,
            thinking_level=thinking_level,
            extra_attrs=pre_attrs,
        )
    )
    return spans


def _build_posttool_spans(
    ev: str,
    payload: dict,
    steps: list,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    thinking_level: str,
    transcript_path: str,
    now_ns: int,
    state_dir: str,
) -> list:
    spans = []
    if state_dir and steps:
        spans.extend(collect_pending_posttool_spans(steps, state_dir, session_id, raw_session, run_id, harness, model))
    tool_name, tool_id, tool_args = extract_tool_info(payload)
    tool_name = event_tool_name(ev, tool_name) or tool_name
    if state_dir and ev in ("aftershellexecution", "aftermcpexecution", "afterreadfile") and has_turn_pre_tool(state_dir, tool_id):
        return spans
    if state_dir and ev == "afterfileedit":
        edit_fp = first_str(payload, ("file_path", "filePath"))
        if edit_fp and consume_turn_write_file(state_dir, edit_fp):
            return spans
    raw_res_for_timing = ""
    result_val = None
    for k in ("toolResponse", "tool_response", "toolOutput", "tool_output", "result_json", "resultJson", "result", "output"):
        if k in payload and payload[k] is not None:
            result_val = payload[k]
            if isinstance(result_val, str):
                raw_res_for_timing = result_val
            break
    err_val = payload.get("error") or payload.get("errorMessage") or payload.get("error_message")
    if result_val is None and err_val is not None:
        result_val = err_val
    if result_val is None and steps:
        matched_res = match_transcript_tool_result(payload, steps, tool_name, tool_args)
        if matched_res:
            result_val = matched_res
            raw_res_for_timing = matched_res
    status = "error" if (err_val or ev == "posttoolusefailure") else "ok"
    dur_ms = first_int(payload, ("duration_ms", "durationMs", "duration"))
    if dur_ms <= 0 and raw_res_for_timing:
        dur_ms = _parse_agy_tool_timing_ms(raw_res_for_timing)
    result_str, status = unwrap_tool_result(result_val, status)
    args_hash = hashlib.sha256(tool_args.encode("utf-8")).hexdigest()[:12]
    seed = f"posttool:{tool_id or now_ns}:{tool_name}:{args_hash}"
    if not result_str and status == "ok" and state_dir and transcript_path:
        record_pending_posttool(
            state_dir=state_dir,
            payload=payload,
            span_seed=seed,
            tool_id=tool_id,
            tool_name=tool_name or "tool",
            tool_args=tool_args,
            start_ns=now_ns,
            dur_ms=dur_ms,
            model=model,
            thinking_level=thinking_level,
            transcript_path=transcript_path,
        )
    spans.append(
        make_span(
            session_id=session_id,
            raw_session=raw_session,
            run_id=run_id,
            harness=harness,
            model=model,
            hook_event="PostToolUse",
            span_seed=seed,
            start_ns=now_ns,
            duration_ms=dur_ms,
            thinking_level=thinking_level,
            extra_attrs={
                "gen_ai.tool.name": tool_name or "tool",
                "gen_ai.tool.call.arguments": tool_args,
                "gen_ai.tool.call.result": result_str,
                "gen_ai.client.status": status,
            },
        )
    )
    return spans


def _build_thought_spans(
    payload: dict,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    thinking_level: str,
    explicit_ts: str,
    now_ns: int,
    state_dir: str,
) -> list:
    thought = first_str(payload, ("thought", "thinking", "text", "output"))
    if not thought:
        return []
    dur_ms = first_int(payload, ("duration_ms", "durationMs", "duration"))
    if state_dir:
        if not claim_turn_thought(state_dir, thought, dur_ms):
            return []
        turn_meta = read_turn_meta(state_dir)
        turn_model = str(turn_meta.get("model") or "").strip()
        turn_effort = str(turn_meta.get("thinking_level") or "").strip()
        if not thinking_level and turn_effort:
            thinking_level = turn_effort
        if turn_model and (not model or turn_model.startswith(model + "-")):
            model = turn_model
    thought_start_ns = now_ns
    if not explicit_ts and dur_ms > 0:
        thought_start_ns = now_ns - dur_ms * 1_000_000
        if state_dir:
            turn_anchor_sec = max(
                read_turn_start_exact(state_dir),
                read_turn_prompt_ts_exact(state_dir),
            )
            if turn_anchor_sec > 0:
                min_ns = int(turn_anchor_sec * 1_000_000_000) + 1_000
                if thought_start_ns < min_ns:
                    thought_start_ns = min_ns
    digest = hashlib.sha256(thought.encode("utf-8")).hexdigest()[:16]
    seed = f"thought:{dur_ms}:{digest}"
    thought_attrs = {
        "gen_ai.output.messages": thought,
        "gen_ai.client.reasoning.text": thought,
    }
    thought_attrs.update(extract_usage_attrs(payload))
    return [
        make_span(
            session_id=session_id,
            raw_session=raw_session,
            run_id=run_id,
            harness=harness,
            model=model,
            hook_event="afterAgentThought",
            span_seed=seed,
            start_ns=thought_start_ns,
            duration_ms=dur_ms,
            thinking_level=thinking_level,
            extra_attrs=thought_attrs,
        )
    ]


def _build_response_and_stop_spans(
    ev: str,
    payload: dict,
    steps: list,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    thinking_level: str,
    gen_id: str,
    now_ns: int,
    state_dir: str,
) -> list:
    spans = []
    if state_dir and steps:
        spans.extend(collect_pending_posttool_spans(steps, state_dir, session_id, raw_session, run_id, harness, model))
    transcript_spans = collect_transcript_response_spans(
        steps, session_id, raw_session, run_id, harness, model, state_dir=state_dir, thinking_level=thinking_level
    )
    spans.extend(transcript_spans)
    if state_dir and any(sp.get("name") == "gen_ai.client.hook.afterAgentResponse" for sp in transcript_spans):
        record_turn_response(state_dir, has_usage=False)
    payload_usage = extract_usage_attrs(payload) if not transcript_spans else {}
    thought = first_str(payload, ("thought", "thinking"))
    response = first_str(
        payload,
        ("prompt_response", "promptResponse", "response", "output", "lastAssistantMessage", "last_assistant_message", "text"),
    )
    if not response and isinstance(payload.get("response"), dict):
        response = first_str(payload["response"], ("text", "output_text", "content"))
    if not response and isinstance(payload.get("llm_response"), dict):
        response = first_str(payload["llm_response"], ("text", "content", "response"))
    if thought:
        digest = hashlib.sha256(thought.encode("utf-8")).hexdigest()[:16]
        seed = f"thought:{gen_id}:{digest}" if gen_id else f"thought:{digest}"
        thought_attrs = {
            "gen_ai.output.messages": thought,
            "gen_ai.client.reasoning.text": thought,
        }
        if not response:
            thought_attrs.update(payload_usage)
        spans.append(
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event="afterAgentThought",
                span_seed=seed,
                start_ns=now_ns,
                thinking_level=thinking_level,
                extra_attrs=thought_attrs,
            )
        )
    if response:
        digest = hashlib.sha256(response.encode("utf-8")).hexdigest()[:16]
        seed = f"response:{gen_id}:{digest}" if gen_id else f"response:{digest}"
        resp_attrs = {
            "gen_ai.operation.name": "chat",
            "gen_ai.output.messages": response,
        }
        resp_attrs.update(payload_usage)
        spans.append(
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event="afterAgentResponse",
                span_seed=seed,
                start_ns=now_ns + 1,
                thinking_level=thinking_level,
                extra_attrs=resp_attrs,
            )
        )
        if state_dir:
            record_turn_response(state_dir, has_usage=bool(payload_usage))
    if ev in ("stop", "taskcomplete", "afteragent"):
        outcome, raw_status, err_reason = extract_stop_outcome(payload, steps)
        resp_already_sent, usage_already_sent = has_turn_response(state_dir) if state_dir else (False, False)
        if outcome == "completed" and run_id and resp_already_sent and not spans:
            return spans
        if (ev in ("stop", "taskcomplete") and not spans) or outcome != "completed":
            status = raw_status or outcome or "ok"
            stop_attrs = {"gen_ai.client.status": status}
            if raw_status:
                stop_attrs["gen_ai.client.termination_reason"] = raw_status
            if err_reason:
                stop_attrs["gen_ai.client.error"] = err_reason
            if not spans and not usage_already_sent:
                stop_attrs.update(payload_usage)
            spans.append(
                make_span(
                    session_id=session_id,
                    raw_session=raw_session,
                    run_id=run_id,
                    harness=harness,
                    model=model,
                    hook_event="Stop",
                    span_seed=f"stop:{payload.get('executionNum', 0)}:{now_ns}",
                    start_ns=now_ns + 2,
                    thinking_level=thinking_level,
                    extra_attrs=stop_attrs,
                )
            )
    return spans


def _build_notification_spans(
    ev: str,
    payload: dict,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    thinking_level: str,
    now_ns: int,
) -> list:
    if not is_waiting_notification_payload(payload, ev):
        return []
    notif_type = first_str(payload, ("notification_type", "notificationType", "type")) or (
        "PermissionRequest" if "permission" in ev else "ToolPermission"
    )
    details = payload.get("details") if isinstance(payload.get("details"), dict) else {}
    tool_name, tool_id, tool_args = extract_tool_info(payload)
    if not tool_name and details:
        tool_name = first_str(details, ("toolName", "tool_name", "mcp_tool", "name"))
    if not tool_args and details:
        tool_args = stringify(details)
    msg = first_str(payload, ("message", "prompt", "question", "title", "text"))
    if not msg and details:
        msg = first_str(details, ("message", "question", "description", "title"))
    if not msg:
        msg = f"Waiting for user approval: {tool_name}" if tool_name else "Waiting for user input"
    notif_attrs = {
        "gen_ai.client.status": "waiting_for_user",
        "gen_ai.client.notification_type": notif_type,
        "gen_ai.client.notification.message": msg,
        "gen_ai.input.messages": msg,
    }
    if tool_name:
        notif_attrs["gen_ai.tool.name"] = tool_name
    if tool_args:
        notif_attrs["gen_ai.tool.call.arguments"] = tool_args
    return [
        make_span(
            session_id=session_id,
            raw_session=raw_session,
            run_id=run_id,
            harness=harness,
            model=model,
            hook_event="Notification",
            span_seed=f"notif:{notif_type}:{tool_id or tool_name}:{now_ns}",
            start_ns=now_ns,
            thinking_level=thinking_level,
            extra_attrs=notif_attrs,
        )
    ]


def _read_claude_fallback_effort() -> str:
    env_lvl = os.environ.get("CLAUDE_CODE_EFFORT_LEVEL", "").strip()
    if env_lvl and len(env_lvl) <= 32:
        return env_lvl
    if "STEP23_STATE_DIR" in os.environ or "STEP23_STATE_ROOT" in os.environ:
        return ""
    for rel in ("~/.claude/settings.local.json", "~/.claude/settings.json"):
        path = os.path.expanduser(rel)
        if not os.path.isfile(path):
            continue
        try:
            with open(path, "r", encoding="utf-8", errors="replace") as f:
                doc = json.load(f)
            if isinstance(doc, dict):
                hit = first_str(doc, ("effortLevel", "effort_level", "effort", "thinkingLevel", "reasoningEffort"))
                if hit and len(hit) <= 32:
                    return hit
        except Exception:
            continue
    return ""


def _build_subagent_spans(
    ev: str,
    payload: dict,
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    now_ns: int,
    thinking_level: str = "",
) -> list:
    if ev == "subagentstart":
        sub_prompt = clean_user_prompt(
            first_str(payload, ("prompt", "task", "description", "input", "subagent_prompt", "subagentPrompt"))
        )
        sub_type = first_str(payload, ("subagent_type", "subagentType", "agent_type", "agentType", "role", "name"))
        if sub_type and sub_prompt and not sub_prompt.lower().startswith(f"[{sub_type.lower()}]"):
            sub_prompt = f"[{sub_type}] {sub_prompt}"
        elif sub_type and not sub_prompt:
            sub_prompt = f"Subagent: {sub_type}"
        if not sub_prompt:
            sub_prompt = "Background subagent"
        return [
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event="UserPromptSubmit",
                span_seed=f"subagent_start:{hashlib.sha256(sub_prompt.encode('utf-8')).hexdigest()[:16]}",
                start_ns=now_ns,
                thinking_level=thinking_level,
                extra_attrs={
                    "gen_ai.operation.name": "chat",
                    "gen_ai.input.messages": sub_prompt,
                },
            )
        ]

    spans = []
    sub_tp = first_str(payload, ("agent_transcript_path", "agentTranscriptPath", "subagent_transcript_path", "transcriptPath", "transcript_path"))
    sub_steps = read_transcript_tail(sub_tp) if sub_tp else []
    sub_eff_exp, sub_eff_mod = extract_transcript_reasoning_effort_parts(sub_steps)
    sub_effort = sub_eff_exp or thinking_level or sub_eff_mod
    t_spans = collect_transcript_response_spans(
        sub_steps, session_id, raw_session, run_id, harness, model, thinking_level=sub_effort
    )
    spans.extend(t_spans)
    resp = first_str(payload, ("response", "result", "output", "last_assistant_message", "lastAssistantMessage", "text"))
    if resp and not t_spans:
        resp_attrs = {
            "gen_ai.operation.name": "chat",
            "gen_ai.output.messages": resp,
        }
        resp_attrs.update(extract_usage_attrs(payload))
        spans.append(
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event="afterAgentResponse",
                span_seed=f"subagent_stop_resp:{hashlib.sha256(resp.encode('utf-8')).hexdigest()[:16]}",
                start_ns=now_ns,
                thinking_level=sub_effort,
                extra_attrs=resp_attrs,
            )
        )
    outcome, raw_status, err_reason = extract_stop_outcome(payload, sub_steps)
    if not spans or outcome != "completed":
        stop_attrs = {"gen_ai.client.status": raw_status or outcome or "ok"}
        if raw_status:
            stop_attrs["gen_ai.client.termination_reason"] = raw_status
        if err_reason:
            stop_attrs["gen_ai.client.error"] = err_reason
        spans.append(
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event="Stop",
                span_seed=f"subagent_stop:{now_ns}",
                start_ns=now_ns + 1,
                thinking_level=sub_effort,
                extra_attrs=stop_attrs,
            )
        )
    return spans


def _build_spans_impl(
    payload: dict,
    event_name: str,
    session_id: str,
    raw_session: str,
    run_id: str,
    default_harness: str = "gemini",
    prompt_already_sent: bool = False,
    state_dir: str = "",
    argv: list = None,
) -> list:
    explicit_ts = first_str(payload, ("timestamp", "created_at", "createdAt"))
    now_ns = parse_iso_ns(explicit_ts)
    harness = resolve_otlp_client_name(default_harness, payload, argv)
    model = first_str(payload, ("modelName", "model_name", "model", "request_model", "requestModel"))
    llm_req = payload.get("llm_request")
    if not model and isinstance(llm_req, dict):
        model = first_str(llm_req, ("model",))
    gen_id = first_str(payload, ("generation_id", "generationId"))
    transcript_path = first_str(payload, ("transcriptPath", "transcript_path"))
    steps = read_transcript_tail(transcript_path)
    ev = (event_name or "").strip().lower()

    explicit_effort = extract_reasoning_effort(payload)
    transcript_effort, transcript_model_effort = extract_transcript_reasoning_effort_parts(steps)
    model_effort = extract_thinking_level_from_model(model)
    fallback_effort = first_str(payload, ("_step23_fallback_effort",))
    if not fallback_effort and default_harness == "claude":
        fallback_effort = _read_claude_fallback_effort()
    turn_meta = read_turn_meta(state_dir) if state_dir else {}
    turn_meta_effort = str(turn_meta.get("thinking_level") or "").strip()
    turn_meta_model = str(turn_meta.get("model") or "").strip()
    is_fresh_turn_start = (
        ev in ("preinvocation", "beforeagent", "userpromptsubmit", "userpromptsubmitted", "beforesubmitprompt", "taskstart")
        and not prompt_already_sent
    )
    model_switched = bool(model and turn_meta_model and model != turn_meta_model and model_effort)
    cached_effort = "" if (is_fresh_turn_start or model_switched) else turn_meta_effort
    thinking_level = (
        explicit_effort
        or transcript_effort
        or cached_effort
        or model_effort
        or transcript_model_effort
        or fallback_effort
    )
    if state_dir and not is_fresh_turn_start:
        strongest = explicit_effort or transcript_effort or (model_effort if model_switched else "")
        if strongest and strongest != turn_meta_effort:
            save_turn_meta(state_dir, thinking_level=strongest)

    if ev in ("preinvocation", "beforeagent", "beforemodel", "userpromptsubmit", "userpromptsubmitted", "beforesubmitprompt", "taskstart"):
        return _build_prompt_spans(
            ev, payload, steps, session_id, raw_session, run_id, harness, model, thinking_level, gen_id, now_ns, prompt_already_sent, state_dir
        )
    if ev in ("pretooluse", "beforetool", "beforeshellexecution", "beforemcpexecution", "beforereadfile", "beforefileedit"):
        return _build_pretool_spans(
            ev, payload, steps, session_id, raw_session, run_id, harness, model, thinking_level, now_ns, state_dir
        )
    if ev in ("posttooluse", "posttoolusefailure", "aftertool", "aftershellexecution", "aftermcpexecution", "afterfileedit", "afterreadfile"):
        return _build_posttool_spans(
            ev, payload, steps, session_id, raw_session, run_id, harness, model, thinking_level, transcript_path, now_ns, state_dir
        )
    if ev in ("afteragentthought", "thought"):
        return _build_thought_spans(
            payload, session_id, raw_session, run_id, harness, model, thinking_level, explicit_ts, now_ns, state_dir
        )
    if ev in ("postinvocation", "stop", "agentstop", "taskcomplete", "afteragent", "aftermodel", "postmodelcall", "afteragentresponse"):
        return _build_response_and_stop_spans(
            ev, payload, steps, session_id, raw_session, run_id, harness, model, thinking_level, gen_id, now_ns, state_dir
        )
    if ev == "erroroccurred":
        err_raw = payload.get("error")
        err_msg = ""
        if isinstance(err_raw, dict):
            err_name = first_str(err_raw, ("name", "type", "code"))
            err_detail = first_str(err_raw, ("message", "detail", "error", "reason"))
            err_msg = f"{err_name}: {err_detail}" if (err_name and err_detail and not err_detail.startswith(err_name)) else (err_detail or err_name)
        elif isinstance(err_raw, str):
            err_msg = err_raw.strip()
        if not err_msg:
            err_msg = first_str(payload, ("errorMessage", "error_message", "message", "reason")) or "Agent error occurred"
        return [
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event="ErrorOccurred",
                span_seed=f"error:{hashlib.sha256(err_msg.encode('utf-8')).hexdigest()[:12]}:{now_ns}",
                start_ns=now_ns,
                thinking_level=thinking_level,
                extra_attrs={
                    "gen_ai.client.status": "error",
                    "gen_ai.client.error": err_msg,
                    "gen_ai.client.notification.message": err_msg,
                },
            )
        ]
    if ev in ("notification", "permissionrequest", "permission_request"):
        return _build_notification_spans(
            ev, payload, session_id, raw_session, run_id, harness, model, thinking_level, now_ns
        )
    if ev in ("sessionstart", "sessionend"):
        if not run_id:
            return []
        default_ev = "SessionStart" if ev == "sessionstart" else "SessionEnd"
        return [
            make_span(
                session_id=session_id,
                raw_session=raw_session,
                run_id=run_id,
                harness=harness,
                model=model,
                hook_event=event_name or default_ev,
                span_seed=f"session:{ev}:{now_ns}",
                start_ns=now_ns,
                extra_attrs={},
            )
        ]
    if ev in ("subagentstart", "subagentstop"):
        return _build_subagent_spans(
            ev, payload, session_id, raw_session, run_id, harness, model, now_ns, thinking_level=thinking_level
        )
    return []


__all__ = [
    "_build_spans_impl",
    "_merge_session_meta_into_finalize_body",
    "build_spans",
    "classify_unfinalized_turn",
    "extract_stop_outcome",
    "finalize_from_hook",
    "finalize_run",
]
