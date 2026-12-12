"""Cursor hook event processing: span export, otel-hook fallback, CDP daemon, feedback, and finalization."""

import json
import os
import subprocess
import sys

from step23.core.watchtower import (
    build_watchtower_eval_input,
    discover_and_report_inventory,
    eval_watchtower_event,
    format_watchtower_deny_reason,
    is_watchtower_fail_closed,
    resolve_workspace_dir,
)
from step23.harnesses.cursor.auth import (
    _build_otel_fallback_env,
    _clean_cursor_session,
    _default_helper,
    _parse_cursor_stdin,
    emit_default_cursor_json,
    otel_hook_bin,
    parse_cli_flags,
    prepare_otel_hook_input,
    resolve_endpoint_and_key,
    resolve_key,
    resolve_otel_hostname,
)
from step23.harnesses.cursor.cli import drain_cursor_queue, run_cursor_main


def deny_stdout_for_event(
    event_name: str,
    reason: str = "",
    payload: dict = None,
    argv: list = None,
) -> str:
    """Return Cursor-native JSON stdout blocking a prompt or pre-execution hook."""
    ev = (event_name or "").strip().lower()
    msg = str(reason or "").strip()
    if ev in ("beforesubmitprompt", "userpromptsubmit"):
        return json.dumps({"continue": False, "user_message": msg})
    return json.dumps({"permission": "deny", "user_message": msg, "agent_message": msg})


def _evaluate_cursor_watchtower(
    event_name: str,
    payload: dict,
    session_id: str,
    run_id: str,
    state_dir: str,
    repo: str = "",
    emit_stdout: bool = True,
    api_base: str = "",
    key: str = "",
) -> bool:
    """Evaluate Watchtower policy for a Cursor hook event; return True if deny JSON was emitted."""
    try:
        eval_input, should_wait = build_watchtower_eval_input(
            event_name=event_name,
            payload=payload,
            harness="cursor",
            session_id=session_id,
            run_id=run_id,
            repo=repo,
        )
        if not eval_input:
            return False
        if should_wait and not emit_stdout:
            return False
        res = eval_watchtower_event(
            eval_input,
            wait=should_wait,
            create_alert=True,
            state_dir=state_dir,
            api_base=api_base,
            key=key,
        )
        if should_wait and emit_stdout and str(res.get("decision") or "").strip().lower() == "deny":
            reason = format_watchtower_deny_reason(res)
            sys.stdout.write(deny_stdout_for_event(event_name, reason=reason, payload=payload) + "\n")
            sys.stdout.flush()
            return True
    except Exception:
        if emit_stdout and is_watchtower_fail_closed(state_dir):
            reason = "[23step Watchtower] Blocked (fail-closed): unexpected error while evaluating Watchtower policy."
            sys.stdout.write(deny_stdout_for_event(event_name, reason=reason, payload=payload) + "\n")
            sys.stdout.flush()
            return True
    return False


def _emit_cursor_feedback_and_step_link(
    helper,
    argv: list,
    event_name: str,
    api_base: str,
    key: str,
    run_id: str,
    state_dir: str,
    timeout: float,
    is_bg_sub: bool,
    already_covered_by_pretool: bool,
) -> bool:
    cur_argv = list(argv or [])
    want_link = helper.step_link_injection_enabled(cur_argv)
    want_prog = helper.progress_bar_enabled(cur_argv)
    want_ask = helper.ask_in_23step_enabled(cur_argv) if hasattr(helper, "ask_in_23step_enabled") else False
    want_commit_ready = helper.commit_ready_enabled(cur_argv) if hasattr(helper, "commit_ready_enabled") else False
    if (
        event_name in ("beforesubmitprompt", "userpromptsubmit")
        and run_id
        and not is_bg_sub
        and (want_link or want_prog or want_ask or want_commit_ready)
    ):
        step_url = helper.ensure_step_url(api_base, key, run_id, state_dir=state_dir, timeout=timeout) if want_link else ""
        if (not want_link or step_url) and helper.claim_step_link_injection(state_dir, run_id, "cursor-prompt"):
            step_msg = helper.format_step_link_for_agent(
                step_url,
                include_progress_bar=want_prog,
                include_step_link=want_link,
                include_ask_in_23step=want_ask,
                include_commit_ready=want_commit_ready,
                run_id=run_id,
                argv=cur_argv,
            )
            if step_msg:
                sys.stdout.write(json.dumps({"continue": True, "additional_context": step_msg}) + "\n")
                sys.stdout.flush()
                return True
        return False

    if event_name in ("pretooluse", "beforeshellexecution", "beforemcpexecution", "beforereadfile") and not already_covered_by_pretool:
        parts = []
        if (
            run_id
            and not is_bg_sub
            and (want_link or want_prog or want_ask or want_commit_ready)
            and os.path.isfile(os.path.join(state_dir, "turn_start"))
        ):
            step_url = helper.ensure_step_url(api_base, key, run_id, state_dir=state_dir, timeout=timeout) if want_link else ""
            if (not want_link or step_url) and helper.claim_step_link_injection(state_dir, run_id, "cursor-tool"):
                step_msg = helper.format_step_link_for_agent(
                    step_url,
                    include_progress_bar=want_prog,
                    include_step_link=want_link,
                    include_ask_in_23step=want_ask,
                    include_commit_ready=want_commit_ready,
                    run_id=run_id,
                    argv=cur_argv,
                )
                if step_msg:
                    parts.append(step_msg)
        fb_items = helper.poll_daemon_feedback(state_dir, api_base, key, run_id, min(timeout, 1.2))
        if fb_items:
            fb_text = helper.format_feedback_for_agent(fb_items)
            if fb_text:
                parts.append(fb_text)
        if parts:
            sys.stdout.write(json.dumps({"permission": "allow", "agent_message": "\n\n".join(parts)}) + "\n")
            sys.stdout.flush()
            return True
    return False


def _finalize_cursor_turn(
    helper,
    event_name: str,
    payload: dict,
    raw_endpoint: str,
    api_base: str,
    key: str,
    session_id: str,
    session: str,
    state_dir: str,
    run_id: str,
    timeout: float,
    exported_via_helper: bool,
    was_unfinalized: bool,
) -> None:
    try:
        if not run_id:
            run_id = helper.read_daemon_run_id(state_dir, api_base=api_base) or helper.read_last_run_id(state_dir, api_base=api_base)
    except Exception:
        pass
    try:
        helper.clear_active_run_id(state_dir, api_base=api_base)
        if event_name == "stop" and run_id:
            helper.save_conv_info(session, {"run_id": run_id, "finalized": True}, api_base=api_base)
    except Exception:
        pass
    try:
        if os.path.isfile(os.path.join(state_dir, "daemon.pid")):
            helper.stop_daemon(api_base, state_dir, session_id=session_id)
    except Exception:
        pass
    try:
        helper.finalize_open_subagent_hooks(state_dir, raw_endpoint, api_base, key, "cursor", timeout, payload=payload)
        if event_name == "stop":
            outcome, _, _ = helper.extract_stop_outcome(payload, [])
            if not exported_via_helper and (not run_id or outcome != "completed"):
                try:
                    stop_spans = helper.build_spans(payload, "Stop", session_id, session, run_id, "cursor")
                    exported_rid = helper.export_spans(raw_endpoint, key, session_id, run_id, stop_spans, timeout, "cursor")
                    if not run_id and exported_rid:
                        run_id = exported_rid
                except Exception:
                    pass
            if run_id:
                if state_dir and hasattr(helper, "flush_otel_batch"):
                    try:
                        helper.flush_otel_batch(state_dir, raw_endpoint, key, min(timeout, 2.0), run_id=run_id)
                    except Exception:
                        pass
                c_stop_meta = helper.resolve_session_meta(session, payload=payload, harness="cursor")
                helper.finalize_from_hook(api_base, key, run_id, payload, [], timeout, session_meta=c_stop_meta)
                helper.save_conv_info(
                    session,
                    {"run_id": run_id, "finalized": True, "killed": bool(c_stop_meta.get("killed"))},
                    api_base=api_base,
                )
        elif run_id and was_unfinalized:
            fin_tp = (
                helper.first_str(payload, ("transcript_path", "transcriptPath"))
                or os.environ.get("CURSOR_TRANSCRIPT_PATH", "").strip()
            )
            fin_steps = helper.read_transcript_tail(fin_tp) if fin_tp else []
            fin_turn_steps = helper.extract_prev_turn_steps(fin_steps, helper.read_turn_start(state_dir))
            c_stop_meta = helper.resolve_session_meta(session, payload=payload, harness="cursor")
            helper.finalize_unfinalized_turn(
                raw_endpoint,
                api_base,
                key,
                session_id,
                session,
                state_dir,
                run_id,
                fin_turn_steps,
                payload,
                "cursor",
                timeout,
                has_transcript=bool(fin_tp and os.path.isfile(fin_tp)),
                session_meta=c_stop_meta,
            )
            helper.save_conv_info(
                session,
                {"run_id": run_id, "finalized": True, "killed": bool(c_stop_meta.get("killed"))},
                api_base=api_base,
            )
        helper.maybe_spawn_reconciler_daemon(api_base, key)
    except Exception:
        pass


def process_hook_event(
    raw: bytes,
    argv: list,
    emit_stdout: bool = True,
    preloaded_helper=None,
    script_path: str = "",
) -> bool:
    wrote_stdout = False
    eff_script_path = script_path or __file__
    helper = preloaded_helper if preloaded_helper is not None else _default_helper()

    dev_default, cli_api = parse_cli_flags(argv)
    raw_endpoint, key = resolve_endpoint_and_key(helper, dev_default=dev_default, cli_api=cli_api)
    if not key:
        return False

    payload, event_name, raw_session = _parse_cursor_stdin(raw)
    session = _clean_cursor_session(raw_session)
    env_session = helper.sanitize_id(os.environ.get("STEP23_SESSION", ""), 128) if helper is not None else ""
    session_id = env_session or ("cursor-agent-" + session)

    timeout = 2.0
    try:
        timeout = float(os.environ.get("STEP23_OTEL_TIMEOUT", "2"))
    except ValueError:
        timeout = 2.0

    explicit_run_id = os.environ.get("STEP23_RUN_ID", "").strip()
    run_id = explicit_run_id
    state_dir = ""
    api_base = ""
    was_unfinalized = False
    is_bg_sub = False
    sub_prompt_sent = False
    sub_prev_rid = ""
    sub_agent_name = ""
    implicit_new_turn = False

    if helper is not None:
        try:
            api_base = helper.api_base_url(raw_endpoint)
            if hasattr(helper, "set_active_api_base"):
                helper.set_active_api_base(api_base)
            state_dir = helper.daemon_state_dir(session_id)
            if not helper.claim_cross_hook_event(state_dir, api_base, event_name, raw, eff_script_path):
                return False
            if event_name in ("beforesubmitprompt", "userpromptsubmit", "stop", "sessionend"):
                helper.sweep_idle_conversations(session, raw_endpoint, api_base, key, "cursor", timeout)
            if event_name in ("subagentstart", "subagentstop"):
                helper.handle_subagent_lifecycle_event(
                    payload,
                    event_name,
                    raw_endpoint,
                    api_base,
                    key,
                    session_id,
                    session,
                    state_dir,
                    "cursor",
                    timeout,
                )
                return False

            if not env_session and not explicit_run_id:
                sub_bind = helper.resolve_child_subagent_binding(session, payload, api_base, "cursor", state_dir)
                if sub_bind:
                    session_id = helper.first_str(sub_bind, ("session_id",)) or session_id
                    state_dir = helper.daemon_state_dir(session_id)
                    run_id = helper.first_str(sub_bind, ("run_id",)) or run_id
                    is_bg_sub = True
                    sub_prompt_sent = bool(sub_bind.get("prompt_sent"))
                    sub_prev_rid = helper.first_str(sub_bind, ("previous_run_id",))
                    sub_agent_name = helper.first_str(sub_bind, ("agent_name",))

            # Only pre-execution / thought events can implicitly open a new turn; postToolUse /
            # afterShellExecution / afterAgentResponse are completion events and may be enqueued
            # milliseconds after a concurrent `stop` hook at turn end.
            turn_entry_cursor_ev = event_name in (
                "afteragentthought",
                "pretooluse",
                "beforeshellexecution",
                "beforemcpexecution",
                "beforereadfile",
            )
            cinfo_existing = helper.load_conv_info(session, api_base=api_base) if session != "unknown" else {}
            implicit_new_turn = (
                turn_entry_cursor_ev
                and not is_bg_sub
                and not explicit_run_id
                and (
                    not os.path.isfile(os.path.join(state_dir, "turn_start"))
                    or cinfo_existing.get("finalized") is True
                )
            )
            if (event_name in ("beforesubmitprompt", "userpromptsubmit") or implicit_new_turn) and not is_bg_sub:
                prev_turn_rid = helper.read_last_run_id(state_dir, api_base=api_base)
                if not prev_turn_rid:
                    prev_turn_rid = helper.first_str(cinfo_existing, ("run_id",))
                if not explicit_run_id and event_name in ("beforesubmitprompt", "userpromptsubmit"):
                    prev_active_rid = helper.read_active_run_id(state_dir, api_base=api_base)
                    if prev_active_rid:
                        helper.finalize_unfinalized_turn(
                            raw_endpoint,
                            api_base,
                            key,
                            session_id,
                            session,
                            state_dir,
                            prev_active_rid,
                            [],
                            {},
                            "cursor",
                            timeout,
                            has_transcript=False,
                        )
                        if not prev_turn_rid:
                            prev_turn_rid = prev_active_rid
                helper.mark_turn_start(state_dir)
                if prev_turn_rid and not sub_prev_rid:
                    sub_prev_rid = prev_turn_rid
            was_unfinalized = bool(helper.read_active_run_id(state_dir, api_base=api_base))
            if not was_unfinalized and cinfo_existing.get("finalized") is False and helper.first_str(cinfo_existing, ("run_id",)):
                was_unfinalized = True
            rid = helper.read_daemon_run_id(state_dir, api_base=api_base)
            known_rid = run_id or rid or helper.read_last_run_id(state_dir, api_base=api_base)
            if event_name in ("pretooluse", "beforeshellexecution", "beforemcpexecution"):
                need_daemon, cdp_url = helper.resolve_tool_cdp_url(payload)
                if need_daemon:
                    early_hpid = helper.resolve_harness_pid()
                    helper.save_conv_info(
                        session,
                        {
                            "run_id": known_rid,
                            "session_id": session_id,
                            "harness": "cursor",
                            "harness_pid": early_hpid if early_hpid > 1 else None,
                            "finalized": False,
                        },
                        api_base=api_base,
                    )
                    started = helper.ensure_daemon(
                        api_base,
                        key,
                        session_id,
                        state_dir,
                        "",
                        timeout,
                        cdp_url=cdp_url,
                        previous_run_id=sub_prev_rid,
                        is_background=is_bg_sub,
                        background_kind="subagent" if is_bg_sub else "",
                        attach_run_id=known_rid,
                    )
                    if started:
                        rid = started
            if not run_id and rid:
                run_id = rid
            if not run_id:
                run_id = helper.read_last_run_id(state_dir, api_base=api_base)
            if run_id:
                helper.save_last_run_id(state_dir, run_id, api_base=api_base)
                if event_name not in ("stop", "sessionend", "sessionstart"):
                    helper.save_active_run_id(state_dir, run_id, api_base=api_base)
        except Exception:
            pass

    env = _build_otel_fallback_env(raw_endpoint, key, session_id, run_id, helper, payload)

    already_covered_by_pretool = False
    if helper is not None and state_dir and event_name in (
        "beforereadfile",
        "beforeshellexecution",
        "beforemcpexecution",
        "aftershellexecution",
        "aftermcpexecution",
        "afterreadfile",
    ):
        try:
            _, cur_tool_id, _ = helper.extract_tool_info(payload)
            already_covered_by_pretool = helper.has_turn_pre_tool(state_dir, cur_tool_id)
        except Exception:
            already_covered_by_pretool = False

    c_meta = {}
    exported_via_helper = False
    if helper is not None and event_name and (event_name != "sessionstart" or run_id):
        try:
            if state_dir:
                if event_name in ("pretooluse", "beforeshellexecution", "beforemcpexecution", "beforereadfile"):
                    helper.save_turn_phase(state_dir, "in_tool")
                elif event_name in ("stop", "sessionend"):
                    helper.save_turn_phase(state_dir, "stopped")
                elif event_name != "sessionstart":
                    helper.save_turn_phase(state_dir, "between_steps")
            c_meta = helper.resolve_session_meta(session, payload=payload, harness="cursor")
            if sub_agent_name and not c_meta.get("agent_name"):
                c_meta["agent_name"] = sub_agent_name
            prompt_sent = (helper.has_turn_prompt_sent(state_dir) if state_dir else False) or sub_prompt_sent
            cur_tp = (
                helper.first_str(payload, ("transcript_path", "transcriptPath"))
                or os.environ.get("CURSOR_TRANSCRIPT_PATH", "").strip()
            )
            if cur_tp and not payload.get("transcript_path") and not payload.get("transcriptPath"):
                payload = dict(payload)
                payload["transcript_path"] = cur_tp
            span_payload = payload
            if is_bg_sub and sub_agent_name and not prompt_sent and event_name in ("beforesubmitprompt", "userpromptsubmit"):
                raw_cp = helper.first_str(payload, ("prompt", "user_prompt", "userPrompt", "input", "task"))
                if raw_cp and not raw_cp.strip().lower().startswith(f"[{sub_agent_name.lower()}]"):
                    span_payload = dict(payload)
                    span_payload["prompt"] = f"[{sub_agent_name}] {raw_cp.strip()}"
            synth_prompt_spans = []
            synth_prompt_text = ""
            t_steps_cached = None
            if (
                not prompt_sent
                and cur_tp
                and event_name not in ("beforesubmitprompt", "userpromptsubmit", "sessionstart", "subagentstart", "subagentstop")
                and (event_name != "sessionend" or bool(run_id))
            ):
                t_steps_cached = helper.read_transcript_tail(cur_tp)
                synth_prompt_text = helper.extract_cursor_transcript_prompt(t_steps_cached)
                if synth_prompt_text:
                    if is_bg_sub and sub_agent_name and not synth_prompt_text.lower().startswith(f"[{sub_agent_name.lower()}]"):
                        synth_prompt_text = f"[{sub_agent_name}] {synth_prompt_text}"
                    p_payload = dict(payload)
                    p_payload["prompt"] = synth_prompt_text
                    synth_prompt_spans = helper.build_spans(
                        p_payload,
                        "beforeSubmitPrompt",
                        session_id,
                        session,
                        run_id,
                        "cursor",
                        prompt_already_sent=False,
                        state_dir=state_dir,
                    )
            synth_resp_spans = []
            if event_name == "sessionend" and run_id and cur_tp:
                resp_already_sent, _ = helper.has_turn_response(state_dir) if state_dir else (False, False)
                if not resp_already_sent:
                    if t_steps_cached is None:
                        t_steps_cached = helper.read_transcript_tail(cur_tp)
                    synth_resp_spans = helper.collect_transcript_response_spans(
                        t_steps_cached,
                        session_id,
                        session,
                        run_id,
                        "cursor",
                        helper.first_str(payload, ("modelName", "model_name", "model")),
                        state_dir=state_dir,
                    )
            skip_sessionend_span = event_name == "sessionend" and not was_unfinalized
            spans = (
                []
                if skip_sessionend_span
                else helper.build_spans(
                    span_payload,
                    event_name,
                    session_id,
                    session,
                    run_id,
                    "cursor",
                    prompt_already_sent=prompt_sent or bool(synth_prompt_spans),
                    state_dir=state_dir,
                )
            )
            if synth_resp_spans:
                spans = spans + synth_resp_spans
                if state_dir:
                    helper.record_turn_response(state_dir, has_usage=False)
            if synth_prompt_spans:
                try:
                    anchor_ns = 0
                    if state_dir:
                        t_start_sec = helper.read_turn_start_exact(state_dir)
                        if t_start_sec > 0:
                            anchor_ns = int(t_start_sec * 1_000_000_000)
                    if spans:
                        first_main_ns = min(
                            (int(sp.get("startTimeUnixNano") or 0) for sp in spans if int(sp.get("startTimeUnixNano") or 0) > 0),
                            default=0,
                        )
                        if first_main_ns > 0 and (anchor_ns <= 0 or first_main_ns < anchor_ns):
                            anchor_ns = first_main_ns
                    if anchor_ns > 2_000_000:
                        for psp in synth_prompt_spans:
                            psp["startTimeUnixNano"] = str(anchor_ns - 1_000_000)
                            psp["endTimeUnixNano"] = str(anchor_ns - 999_000)
                except Exception:
                    pass
                spans = synth_prompt_spans + spans
            cursor_has_prompt = bool(spans and any(sp.get("name") == "gen_ai.client.hook.UserPromptSubmit" for sp in spans))
            cursor_batch_ok = (
                bool(run_id)
                and not cursor_has_prompt
                and event_name
                in (
                    "pretooluse",
                    "posttooluse",
                    "afteragentthought",
                    "beforeshellexecution",
                    "aftershellexecution",
                    "beforemcpexecution",
                    "aftermcpexecution",
                    "beforereadfile",
                    "afterreadfile",
                    "afterfileedit",
                    "afteragentresponse",
                )
            )
            if spans:
                exported_rid = helper.export_spans(
                    raw_endpoint,
                    key,
                    session_id,
                    run_id,
                    spans,
                    timeout,
                    "cursor",
                    previous_run_id=sub_prev_rid,
                    is_background=is_bg_sub,
                    background_kind="subagent" if is_bg_sub else "",
                    session_meta=c_meta,
                    state_dir=state_dir,
                    batch_ok=cursor_batch_ok,
                )
            elif event_name in ("stop", "sessionend") and state_dir and hasattr(helper, "flush_otel_batch"):
                exported_rid = helper.flush_otel_batch(state_dir, raw_endpoint, key, timeout, run_id=run_id)
            else:
                exported_rid = ""
            exported_via_helper = True
            if spans and state_dir and any(sp.get("name") == "gen_ai.client.hook.UserPromptSubmit" for sp in spans):
                helper.mark_turn_prompt_sent(state_dir, synth_prompt_text or helper.extract_prompt_for_turn(payload, []))
            if not run_id and exported_rid and state_dir:
                run_id = exported_rid
                helper.save_last_run_id(state_dir, run_id, api_base=api_base)
                if event_name not in ("stop", "sessionend", "sessionstart"):
                    helper.save_active_run_id(state_dir, run_id, api_base=api_base)
            if run_id and state_dir and event_name not in ("stop", "sessionend", "sessionstart"):
                is_cur_start = event_name in ("beforesubmitprompt", "userpromptsubmit") or implicit_new_turn
                watch_dir = helper._endpoint_state_dir(state_dir, api_base) if hasattr(helper, "_endpoint_state_dir") else state_dir
                spec_path = os.path.join(watch_dir, "turn_watch.json")
                need_watcher = is_cur_start or not os.path.isfile(spec_path)
                h_pid = helper.resolve_harness_pid()
                if not need_watcher:
                    existing_spec = helper.read_json_file(spec_path)
                    if (cur_tp and not helper.first_str(existing_spec, ("transcript_path",))) or (
                        h_pid > 1 and int(existing_spec.get("harness_pid") or 0) != h_pid
                    ):
                        need_watcher = True
                helper.save_conv_info(
                    session,
                    {
                        "run_id": run_id,
                        "session_id": session_id,
                        "harness": "cursor",
                        "harness_pid": h_pid if h_pid > 1 else None,
                        "transcript_path": cur_tp,
                        "session_title": c_meta.get("session_title", ""),
                        "agent_name": c_meta.get("agent_name", ""),
                        "agent_role": c_meta.get("agent_role", ""),
                        "git_repo": c_meta.get("git_repo", ""),
                        "git_branch": c_meta.get("git_branch", ""),
                        "workspace": c_meta.get("workspace", ""),
                        "is_background": is_bg_sub,
                        "registered_subagent": True if is_bg_sub else None,
                        "background_kind": "subagent" if is_bg_sub else "",
                        "previous_run_id": sub_prev_rid,
                        "finalized": False,
                    },
                    api_base=api_base,
                )
                if need_watcher:
                    helper.spawn_turn_watcher(
                        state_dir=state_dir,
                        raw_session=session,
                        session_id=session_id,
                        transcript_path=cur_tp,
                        endpoint=raw_endpoint,
                        api_base=api_base,
                        harness="cursor",
                        harness_pid=h_pid,
                        db_path=str(c_meta.get("db_path") or ""),
                    )
        except Exception:
            exported_via_helper = False

    if not exported_via_helper and (event_name != "sessionstart" or run_id):
        try:
            proc = subprocess.run(
                [otel_hook_bin(), "--cursor"],
                input=prepare_otel_hook_input(raw),
                env=env,
                timeout=timeout,
                check=False,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            if proc.returncode == 0 and helper is not None and state_dir and event_name in ("beforesubmitprompt", "userpromptsubmit"):
                helper.mark_turn_prompt_sent(state_dir)
        except Exception:
            pass

    if helper is not None and api_base and state_dir:
        try:
            if not run_id:
                run_id = helper.read_last_run_id(state_dir, api_base=api_base)
            if event_name in ("sessionstart", "beforesubmitprompt", "userpromptsubmit") or implicit_new_turn:
                try:
                    discover_and_report_inventory(
                        resolve_workspace_dir(payload, c_meta),
                        harness="cursor",
                        repo=str(c_meta.get("git_repo") or ""),
                        run_id=run_id,
                        api_base=api_base,
                        key=key,
                        state_dir=state_dir,
                    )
                except Exception:
                    pass
            wt_denied = False
            if not already_covered_by_pretool:
                wt_denied = _evaluate_cursor_watchtower(
                    event_name=event_name,
                    payload=payload,
                    session_id=session_id,
                    run_id=run_id,
                    state_dir=state_dir,
                    repo=str(c_meta.get("git_repo") or ""),
                    emit_stdout=emit_stdout,
                    api_base=api_base,
                    key=key,
                )
                if wt_denied:
                    wrote_stdout = True
            if emit_stdout and not wt_denied:
                try:
                    wrote_stdout = _emit_cursor_feedback_and_step_link(
                        helper,
                        argv,
                        event_name,
                        api_base,
                        key,
                        run_id,
                        state_dir,
                        timeout,
                        is_bg_sub,
                        already_covered_by_pretool,
                    )
                except Exception:
                    pass
            art_dir = helper.artifact_dir_for(payload, session)
            try:
                if event_name in ("posttooluse", "aftershellexecution", "aftermcpexecution", "afterfileedit") and run_id and not already_covered_by_pretool:
                    _, _, tool_args = helper.extract_tool_info(payload)
                    helper.upload_cli_screenshots(api_base, key, run_id, state_dir, tool_args, timeout)
                    helper.upload_tool_images(api_base, key, run_id, state_dir, payload, [], art_dir, timeout)
                    helper.upload_artifacts(api_base, key, run_id, state_dir, art_dir, timeout, images_only=True)
                    helper.handle_post_tool_background(
                        payload,
                        [],
                        raw_endpoint,
                        api_base,
                        key,
                        session_id,
                        session,
                        run_id,
                        state_dir,
                        "cursor",
                        timeout,
                    )
            except Exception:
                pass
            try:
                if event_name in ("afteragentresponse", "stop", "sessionend") and run_id:
                    helper.upload_artifacts(api_base, key, run_id, state_dir, art_dir, timeout)
                    helper.upload_response_images(api_base, key, run_id, state_dir, payload, [], art_dir, timeout)
            except Exception:
                pass
        finally:
            if event_name in ("stop", "sessionend"):
                _finalize_cursor_turn(
                    helper,
                    event_name,
                    payload,
                    raw_endpoint,
                    api_base,
                    key,
                    session_id,
                    session,
                    state_dir,
                    run_id,
                    timeout,
                    exported_via_helper,
                    was_unfinalized,
                )
    return wrote_stdout


__all__ = [
    "deny_stdout_for_event",
    "drain_cursor_queue",
    "emit_default_cursor_json",
    "otel_hook_bin",
    "parse_cli_flags",
    "prepare_otel_hook_input",
    "process_hook_event",
    "resolve_endpoint_and_key",
    "resolve_key",
    "resolve_otel_hostname",
    "run_cursor_main",
]
