"""Antigravity delegated subagent transcript reconciliation and finalization."""

import hashlib
import os
import time

from step23.core.artifacts import artifact_dir_for, upload_response_images
from step23.core.auth import api_base_url
from step23.core.daemon import stop_daemon
from step23.core.otlp import export_spans, make_span, resolve_otlp_client_from_hint
from step23.core.session import resolve_session_meta
from step23.core.spans import finalize_from_hook
from step23.core.state import (
    _acquire_spec_lock,
    _release_spec_lock,
    daemon_state_dir,
    load_conv_info,
    read_json_file,
    save_conv_info,
    write_json_file_atomic,
)
from step23.core.transcript import read_transcript_tail, unwrap_tool_result
from step23.core.utils import (
    extract_reasoning_effort,
    extract_usage_attrs,
    first_str,
    parse_iso_ns,
    sanitize_id,
    stringify,
)
from step23.harnesses.gemini.bg_tasks import _find_wakeup_message_for_sender
from step23.harnesses.gemini.summary import read_antigravity_conv_summary
from step23.harnesses.gemini.tools import _parse_agy_tool_timing_ms


def reconcile_subagent_spec(spec_path: str, key: str, parent_steps: list = None, force_finalize: bool = False) -> bool:
    lock_fh = _acquire_spec_lock(spec_path + ".lock")
    try:
        spec = read_json_file(spec_path)
        if not spec or spec.get("finalized"):
            return True
        sub_run_id = first_str(spec, ("sub_run_id",))
        sub_session_id = first_str(spec, ("sub_session_id",))
        sub_conv = first_str(spec, ("sub_conv",))
        sub_tp = first_str(spec, ("sub_transcript_path",))
        endpoint = first_str(spec, ("endpoint",)) or "https://api.23step.com"
        api_base = first_str(spec, ("api_base",)) or api_base_url(endpoint)
        harness = first_str(spec, ("harness",)) or "gemini"
        span_client = resolve_otlp_client_from_hint(
            harness,
            saved_client=first_str(spec, ("client_name",)),
            paths=(sub_tp, first_str(spec, ("parent_transcript_path",))),
        )
        parent_run_id = first_str(spec, ("parent_run_id",))
        if not sub_run_id or not key:
            return True

        sub_steps = read_transcript_tail(sub_tp, max_lines=160) if sub_tp else []
        synced_idx = int(spec.get("synced_step_idx", -1))
        spans = []
        max_seen_idx = synced_idx

        for idx_pos, st in enumerate(sub_steps):
            s_idx = st.get("step_index")
            if not isinstance(s_idx, int):
                s_idx = idx_pos
            if s_idx <= synced_idx:
                continue
            if st.get("status") not in (None, "", "DONE", "ERROR", "CANCELED", "CANCELLED"):
                break
            stype = st.get("type")
            ts_ns = parse_iso_ns(first_str(st, ("created_at",)))
            if stype == "PLANNER_RESPONSE":
                step_model = first_str(st, ("model",))
                step_effort = extract_reasoning_effort(st, model=step_model)
                usage_attrs = extract_usage_attrs(st)
                thinking = first_str(st, ("thinking",))
                content = first_str(st, ("content",))
                tcalls = st.get("tool_calls") if isinstance(st.get("tool_calls"), list) else []
                if thinking:
                    t_attrs = {"gen_ai.output.messages": thinking}
                    if not content:
                        t_attrs.update(usage_attrs)
                    spans.append(
                        make_span(
                            session_id=sub_session_id,
                            raw_session=sanitize_id(sub_conv, 100),
                            run_id=sub_run_id,
                            harness=span_client,
                            model=step_model,
                            hook_event="afterAgentThought",
                            span_seed=f"step:{s_idx}:thought",
                            start_ns=ts_ns,
                            thinking_level=step_effort,
                            extra_attrs=t_attrs,
                        )
                    )
                for tc_i, tc in enumerate(tcalls):
                    if not isinstance(tc, dict):
                        continue
                    tc_name = first_str(tc, ("name",)) or "tool"
                    tc_args = stringify(tc.get("args") or tc.get("arguments") or {})
                    pre_attrs = {
                        "gen_ai.operation.name": "execute_tool",
                        "gen_ai.tool.name": tc_name,
                        "gen_ai.tool.call.arguments": tc_args,
                    }
                    if tc_i == 0 and not thinking and not content:
                        pre_attrs.update(usage_attrs)
                    spans.append(
                        make_span(
                            session_id=sub_session_id,
                            raw_session=sanitize_id(sub_conv, 100),
                            run_id=sub_run_id,
                            harness=span_client,
                            model=step_model,
                            hook_event="PreToolUse",
                            span_seed=f"step:{s_idx}:tc:{tc_i}",
                            start_ns=ts_ns + 1 + tc_i,
                            thinking_level=step_effort,
                            extra_attrs=pre_attrs,
                        )
                    )
                if content:
                    r_attrs = {
                        "gen_ai.operation.name": "chat",
                        "gen_ai.output.messages": content,
                    }
                    r_attrs.update(usage_attrs)
                    spans.append(
                        make_span(
                            session_id=sub_session_id,
                            raw_session=sanitize_id(sub_conv, 100),
                            run_id=sub_run_id,
                            harness=span_client,
                            model=step_model,
                            hook_event="afterAgentResponse",
                            span_seed=f"step:{s_idx}:assistant_response",
                            start_ns=ts_ns + 2 + len(tcalls),
                            thinking_level=step_effort,
                            extra_attrs=r_attrs,
                        )
                    )
            elif stype == "GENERIC":
                res_txt = first_str(st, ("content", "error"))
                st_err = str(st.get("status") or "").upper() == "ERROR" or bool(st.get("error"))
                if res_txt:
                    prev_tool = "tool"
                    prev_args = ""
                    for back in reversed(sub_steps[:idx_pos]):
                        if back.get("type") == "PLANNER_RESPONSE":
                            btcs = back.get("tool_calls")
                            b_idx = back.get("step_index")
                            if isinstance(btcs, list) and btcs:
                                tc_off = (s_idx - b_idx - 1) if isinstance(b_idx, int) else 0
                                if tc_off < 0 or tc_off >= len(btcs):
                                    tc_off = 0
                                chosen_tc = btcs[tc_off]
                                if isinstance(chosen_tc, dict):
                                    prev_tool = first_str(chosen_tc, ("name",)) or "tool"
                                    prev_args = stringify(chosen_tc.get("args") or chosen_tc.get("arguments") or {})
                            break
                    dur_ms = _parse_agy_tool_timing_ms(res_txt)
                    clean_res, res_status = unwrap_tool_result(res_txt, "error" if st_err else "ok")
                    if clean_res or res_status == "error":
                        spans.append(
                            make_span(
                                session_id=sub_session_id,
                                raw_session=sanitize_id(sub_conv, 100),
                                run_id=sub_run_id,
                                harness=span_client,
                                model="",
                                hook_event="PostToolUse",
                                span_seed=f"step:{s_idx}:generic_result",
                                start_ns=ts_ns,
                                duration_ms=dur_ms,
                                extra_attrs={
                                    "gen_ai.tool.name": prev_tool,
                                    "gen_ai.tool.call.arguments": prev_args,
                                    "gen_ai.tool.call.result": clean_res,
                                    "gen_ai.client.status": res_status,
                                },
                            )
                        )
            max_seen_idx = max(max_seen_idx, s_idx)

        sub_conv_info = load_conv_info(sub_conv, api_base=api_base)
        sub_s_meta = resolve_session_meta(sub_conv, transcript_path=sub_tp, existing_conv_info=sub_conv_info)

        if spans:
            try:
                export_spans(
                    endpoint,
                    key,
                    sub_session_id,
                    sub_run_id,
                    spans,
                    3.0,
                    span_client,
                    previous_run_id=parent_run_id,
                    is_background=True,
                    background_kind="subagent",
                    session_meta=sub_s_meta,
                )
                spec["synced_step_idx"] = max_seen_idx
            except Exception:
                pass

        if sub_steps:
            try:
                sub_state = daemon_state_dir(sub_session_id)
                sub_art_dir = artifact_dir_for({"transcriptPath": sub_tp}, sub_conv)
                upload_response_images(api_base, key, sub_run_id, sub_state, {}, sub_steps, sub_art_dir, 3.0)
            except Exception:
                pass

        p_steps = parent_steps
        if p_steps is None:
            ptp = first_str(spec, ("parent_transcript_path",))
            p_steps = read_transcript_tail(ptp, max_lines=120) if ptp else []
        wakeup = _find_wakeup_message_for_sender(p_steps, sub_conv)

        terminal_sub = False
        sub_db_meta = read_antigravity_conv_summary(sub_conv, transcript_path=sub_tp)
        if sub_db_meta:
            sub_s_meta.update(sub_db_meta)
        if sub_conv_info.get("finalized") and first_str(sub_conv_info, ("run_id",)) == sub_run_id:
            terminal_sub = True
        elif sub_db_meta.get("killed"):
            sub_s_meta["killed"] = True
            terminal_sub = True
        elif sub_db_meta.get("status") and sub_db_meta["status"] != "CASCADE_RUN_STATUS_RUNNING" and (sub_steps or wakeup):
            started_at_db = float(spec.get("started_at") or 0.0)
            if wakeup or force_finalize or (started_at_db > 0 and (time.time() - started_at_db) >= 0.8):
                terminal_sub = True
        elif sub_steps:
            last_st = sub_steps[-1]
            last_status = str(last_st.get("status") or "").upper()
            if (
                last_st.get("type") == "PLANNER_RESPONSE"
                and last_status in ("DONE", "ERROR", "CANCELED", "CANCELLED")
                and not last_st.get("tool_calls")
                and (last_status != "DONE" or bool(first_str(last_st, ("content", "text")).strip()))
            ):
                if wakeup or force_finalize:
                    terminal_sub = True
                elif sub_tp and os.path.isfile(sub_tp):
                    try:
                        if time.time() - os.path.getmtime(sub_tp) >= 0.8:
                            terminal_sub = True
                    except Exception:
                        pass
        elif not wakeup and (not sub_tp or not os.path.isfile(sub_tp)):
            try:
                grace_sec = float(os.environ.get("STEP23_SUBAGENT_START_GRACE_SECONDS", "90"))
            except ValueError:
                grace_sec = 90.0
            started_at = float(spec.get("started_at") or 0.0)
            if started_at > 0 and (time.time() - started_at) >= max(5.0, grace_sec):
                terminal_sub = True

        if wakeup and not sub_steps:
            reply_txt = (wakeup.get("content") or "").strip()
            if reply_txt:
                try:
                    export_spans(
                        endpoint,
                        key,
                        sub_session_id,
                        sub_run_id,
                        [
                            make_span(
                                session_id=sub_session_id,
                                raw_session=sanitize_id(sub_conv, 100),
                                run_id=sub_run_id,
                                harness=span_client,
                                model="",
                                hook_event="afterAgentResponse",
                                span_seed=f"sub_wakeup_resp:{hashlib.sha256(reply_txt.encode('utf-8')).hexdigest()[:12]}",
                                start_ns=parse_iso_ns(wakeup.get("created_at") or ""),
                                extra_attrs={
                                    "gen_ai.operation.name": "chat",
                                    "gen_ai.output.messages": reply_txt,
                                },
                            )
                        ],
                        3.0,
                        span_client,
                        previous_run_id=parent_run_id,
                        is_background=True,
                        background_kind="subagent",
                        session_meta=sub_s_meta,
                    )
                except Exception:
                    pass
            terminal_sub = True

        if not terminal_sub and not force_finalize:
            write_json_file_atomic(spec_path, spec)
            return False

        try:
            stop_daemon(api_base, daemon_state_dir(sub_session_id), session_id=sub_session_id)
        except Exception:
            pass
        try:
            finalize_from_hook(api_base, key, sub_run_id, {}, sub_steps, 3.0, session_meta=sub_s_meta)
        except Exception:
            pass
        save_conv_info(sub_conv, {"finalized": True, "prompt_sent": False, "killed": bool(sub_s_meta.get("killed"))}, api_base=api_base)
        spec["finalized"] = True
        spec["finalized_at"] = time.time()
        write_json_file_atomic(spec_path, spec)
        return True
    finally:
        _release_spec_lock(lock_fh)
