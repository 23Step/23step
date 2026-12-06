"""Turn lifecycle helpers: context resolution, turn start, daemon launch, span export, and watcher."""
import os
import time

from step23.core.cdp import resolve_tool_cdp_url
from step23.core.daemon import ensure_daemon, read_daemon_run_id
from step23.core.markers import (
    has_turn_prompt_sent,
    mark_turn_prompt_sent,
    mark_turn_start,
    read_active_run_id,
    read_last_run_id,
    read_turn_meta,
    read_turn_prompt_sent,
    read_turn_start,
    save_active_run_id,
    save_last_run_id,
    save_turn_phase,
)
from step23.core.otlp import (
    export_spans,
    flush_otel_batch,
    otel_batch_dir,
    resolve_otlp_client_from_hint,
)
from step23.core.session import resolve_session_meta
from step23.core.spans import build_spans
from step23.core.state import (
    _endpoint_state_dir,
    daemon_state_dir,
    load_conv_info,
    read_json_file,
    save_conv_info,
    write_json_file_atomic,
)
from step23.core.transcript import (
    extract_prev_turn_steps,
    extract_prompt_for_turn,
    extract_tool_info,
    read_transcript_tail,
)
from step23.core.utils import (
    first_str,
    is_ask_user_tool_name,
    is_waiting_notification_payload,
    sanitize_id,
)
from step23.core.watcher import finalize_unfinalized_turn, spawn_turn_watcher
from step23.harnesses.claude.agents import close_claude_agents
from step23.harnesses.claude.tasks import task_note_text
from step23.harnesses.gemini.mentions import parse_system_messages, same_user_prompt_text
from step23.harnesses.gemini.workflows import (
    _resolve_parent_workflow_run_id,
    _resolve_workflow_child_from_task_logs,
)


def _resolve_subagent_and_workflow_context(ctx: dict) -> None:
    """Detect delegated subagent / run_workflow worker conversations and link previous_run_id."""
    raw_session = ctx["raw_session"]
    transcript_path = ctx["transcript_path"]
    payload = ctx["payload"]
    existing_conv_info = ctx["existing_conv_info"]
    harness = ctx["harness"]
    api_base = ctx["api_base"]
    head_steps = ctx["head_steps"]
    initial_steps = ctx["initial_steps"]

    session_meta = resolve_session_meta(
        raw_session,
        transcript_path=transcript_path,
        payload=payload,
        existing_conv_info=existing_conv_info,
        harness=harness,
    )
    ctx["session_meta"] = session_meta

    has_foreground_user_input = (
        any(st.get("type") in ("USER_INPUT", "user") for st in head_steps)
        or any(st.get("type") in ("USER_INPUT", "user") for st in initial_steps)
        or bool(first_str(payload, ("lastUserInput", "last_user_input", "prompt", "user_prompt", "userPrompt")))
    )
    par_cid = first_str(session_meta, ("parent_conversation_id",))
    if par_cid == raw_session:
        par_cid = ""
    is_linked_child_conv = bool(
        session_meta.get("is_workflow_agent")
        or int(session_meta.get("nesting_depth") or 0) > 0
        or par_cid
    )
    if (
        not is_linked_child_conv
        and not existing_conv_info.get("registered_subagent")
        and not existing_conv_info.get("is_workflow_agent")
    ):
        wf_child = _resolve_workflow_child_from_task_logs(
            raw_session, harness, api_base, transcript_path=transcript_path
        )
        if wf_child:
            for wk, wv in wf_child.items():
                if wv and not session_meta.get(wk):
                    session_meta[wk] = wv
            par_cid = first_str(session_meta, ("parent_conversation_id",))
            is_linked_child_conv = True

    if (existing_conv_info.get("registered_subagent") or existing_conv_info.get("is_workflow_agent")) and (
        not has_foreground_user_input
        or harness in ("cursor", "claude")
        or existing_conv_info.get("is_workflow_agent")
        or is_linked_child_conv
    ):
        ctx["is_bg_step"] = True
        ctx["bg_kind"] = ctx["bg_kind"] or first_str(existing_conv_info, ("background_kind",)) or "subagent"
        ctx["previous_run_id"] = ctx["previous_run_id"] or first_str(existing_conv_info, ("previous_run_id",))
        if par_cid and not ctx["previous_run_id"]:
            ctx["previous_run_id"] = _resolve_parent_workflow_run_id(
                par_cid,
                harness,
                api_base,
                parent_tool_id=first_str(session_meta, ("parent_tool_id",)),
                parent_step_idx=int(session_meta.get("parent_step_index") or 0),
                child_conv=raw_session,
            )
    elif is_linked_child_conv and (
        not has_foreground_user_input or session_meta.get("is_workflow_agent") or bool(par_cid)
    ):
        ctx["is_bg_step"] = True
        ctx["bg_kind"] = ctx["bg_kind"] or "subagent"
        if not ctx["previous_run_id"]:
            ctx["previous_run_id"] = first_str(session_meta, ("parent_run_id",))
        if par_cid and not ctx["previous_run_id"]:
            ctx["previous_run_id"] = _resolve_parent_workflow_run_id(
                par_cid,
                harness,
                api_base,
                parent_tool_id=first_str(session_meta, ("parent_tool_id",)),
                parent_step_idx=int(session_meta.get("parent_step_index") or 0),
                child_conv=raw_session,
            )
    elif head_steps and not has_foreground_user_input:
        first_st = head_steps[0]
        if first_st.get("type") == "SYSTEM_MESSAGE" and first_st.get("step_index", 0) == 0:
            parsed_msgs = parse_system_messages(first_str(first_st, ("content",)))
            if parsed_msgs:
                sender = parsed_msgs[0].get("sender") or ""
                if sender and sender != raw_session and "/" not in sender:
                    ctx["is_bg_step"] = True
                    ctx["bg_kind"] = ctx["bg_kind"] or "subagent"
                    p_info = load_conv_info(sender, api_base=api_base)
                    ctx["previous_run_id"] = ctx["previous_run_id"] or first_str(p_info, ("run_id",))


def _finalize_interrupted_prior_turn(ctx: dict) -> None:
    if ctx["explicit_run_id"]:
        return
    wakeup_file = ctx["wakeup_file"]
    api_base = ctx["api_base"]
    endpoint = ctx["endpoint"]
    key = ctx["key"]
    harness = ctx["harness"]
    timeout = ctx["timeout"]
    transcript_path = ctx["transcript_path"]
    initial_steps = ctx["initial_steps"]
    session_meta = ctx["session_meta"]

    w_prev = read_json_file(wakeup_file)
    if w_prev.get("session_id"):
        w_prev_sess = first_str(w_prev, ("session_id",))
        w_prev_dir = first_str(w_prev, ("state_dir",)) or daemon_state_dir(w_prev_sess)
        w_prev_rid = read_active_run_id(w_prev_dir, api_base=api_base)
        if not w_prev_rid and w_prev.get("finalized") is False:
            w_prev_rid = read_last_run_id(w_prev_dir, api_base=api_base)
        if w_prev_rid:
            w_turn_steps = extract_prev_turn_steps(initial_steps, read_turn_start(w_prev_dir))
            finalize_unfinalized_turn(
                endpoint,
                api_base,
                key,
                w_prev_sess,
                "",
                w_prev_dir,
                w_prev_rid,
                w_turn_steps,
                {},
                harness,
                timeout,
                has_transcript=bool(transcript_path),
                session_meta=session_meta,
                client_name=ctx.get("otlp_client", ""),
            )
    if ctx["is_bg_step"]:
        return
    state_dir = ctx["state_dir"]
    existing_conv_info = ctx["existing_conv_info"]
    prev_active_rid = read_active_run_id(state_dir, api_base=api_base)
    if (
        not prev_active_rid
        and existing_conv_info.get("finalized") is False
        and not existing_conv_info.get("registered_subagent")
        and not existing_conv_info.get("is_background")
    ):
        prev_active_rid = first_str(existing_conv_info, ("run_id",))
    if not prev_active_rid:
        return
    prev_turn_ts = read_turn_start(state_dir)
    prev_sent_p = read_turn_prompt_sent(state_dir)
    cur_p = extract_prompt_for_turn(ctx["payload"], initial_steps)
    u_count = sum(1 for s in initial_steps if isinstance(s, dict) and s.get("type") in ("USER_INPUT", "user"))
    if (
        prev_sent_p
        and cur_p
        and same_user_prompt_text(prev_sent_p, cur_p)
        and (time.time() - prev_turn_ts) < 1.5
        and u_count <= 1
        and len(initial_steps) <= 1
    ):
        return
    prev_turn_steps = extract_prev_turn_steps(initial_steps, prev_turn_ts)
    finalize_unfinalized_turn(
        endpoint,
        api_base,
        key,
        ctx["session_id"],
        ctx["raw_session"],
        state_dir,
        prev_active_rid,
        prev_turn_steps,
        {},
        harness,
        timeout,
        has_transcript=bool(transcript_path),
        session_meta=session_meta,
        client_name=ctx.get("otlp_client", ""),
    )
    if not ctx["previous_run_id"]:
        ctx["previous_run_id"] = prev_active_rid


def _handle_prompt_turn_start(ctx: dict) -> None:
    """Handle explicit turn-start hook events (BeforeAgent, UserPromptSubmit, beforeSubmitPrompt, TaskStart)."""
    existing_conv_info = ctx["existing_conv_info"]
    if (
        existing_conv_info.get("registered_subagent")
        and existing_conv_info.get("finalized") is False
        and existing_conv_info.get("prompt_sent")
    ):
        return

    _finalize_interrupted_prior_turn(ctx)
    claude_notes = ctx["claude_notes"]
    if ctx["harness"] == "claude" and not claude_notes:
        close_claude_agents(ctx["base_state_dir"], ctx["key"])
    try:
        os.remove(ctx["wakeup_file"])
    except Exception:
        pass

    if claude_notes:
        # The agent was idle and a finished task woke it: a WAKEUP run under that task.
        last_note = claude_notes[-1]
        w_parent = ctx["sender_runs"].get(last_note["task_id"]) or ctx["prev_saved_run"]
        w_session = sanitize_id(
            f"{ctx['session_id']}-wakeup-{sanitize_id(last_note['task_id'], 24)}-{time.time_ns():x}", 128
        )
        w_state_dir = daemon_state_dir(w_session)
        mark_turn_start(w_state_dir)
        w_summary = "\n\n".join(task_note_text(n) for n in claude_notes)
        if len(w_summary) > 4000:
            w_summary = w_summary[:4000] + "…"
        payload = dict(ctx["payload"])
        payload["_step23_wakeup_prompt"] = w_summary
        ctx["payload"] = payload
        ctx["session_id"] = w_session
        ctx["state_dir"] = w_state_dir
        ctx["run_id"] = ""
        ctx["is_bg_step"] = True
        ctx["bg_kind"] = "wakeup"
        ctx["previous_run_id"] = w_parent
        write_json_file_atomic(
            ctx["wakeup_file"],
            {
                "session_id": w_session,
                "state_dir": w_state_dir,
                "background_kind": "wakeup",
                "previous_run_id": w_parent,
                "started_at": time.time(),
            },
        )
        return

    prev_saved_run = ctx["prev_saved_run"]
    if not ctx["previous_run_id"] and not ctx["is_bg_step"] and prev_saved_run and not existing_conv_info.get("is_background"):
        ctx["previous_run_id"] = prev_saved_run
    fg_turn_prompt = ctx["payload_user_text"] or extract_prompt_for_turn(ctx["payload"], ctx["initial_steps"])
    mark_turn_start(
        ctx["state_dir"],
        user_step_idx=ctx["matched_u_step_idx"],
        previous_run_id=ctx["previous_run_id"] if not ctx["is_bg_step"] else "",
        turn_prompt=fg_turn_prompt if not ctx["is_bg_step"] else "",
    )


def _maybe_start_daemon(ctx: dict) -> str:
    ev_lower = ctx["ev_lower"]
    state_dir = ctx["state_dir"]
    api_base = ctx["api_base"]
    daemon_rid = read_daemon_run_id(state_dir, api_base=api_base)
    if ev_lower in ("pretooluse", "beforetool", "beforeshellexecution", "beforemcpexecution"):
        need_daemon, cdp_url = resolve_tool_cdp_url(ctx["payload"])
        if need_daemon:
            steps = ctx["initial_steps"] or read_transcript_tail(ctx["transcript_path"])
            # Claude sends no prompt with a tool call; use the one this turn sent.
            prompt = (
                extract_prompt_for_turn(ctx["payload"], steps)
                or read_turn_prompt_sent(state_dir)
                or (first_str(ctx["existing_conv_info"], ("last_fg_prompt",)) if not ctx["is_bg_step"] else "")
                or (ctx["head_user_text"] if not ctx["is_bg_step"] else "")
            )
            started_rid = ensure_daemon(
                api_base,
                ctx["key"],
                ctx["session_id"],
                state_dir,
                prompt,
                ctx["timeout"],
                cdp_url=cdp_url,
                previous_run_id=ctx["previous_run_id"],
                is_background=ctx["is_bg_step"],
                background_kind=ctx["bg_kind"],
            )
            if started_rid:
                daemon_rid = started_rid
    elif os.environ.get("STEP23_EAGER_DAEMON", "").strip().lower() in ("1", "true", "yes") and ev_lower in (
        "preinvocation",
        "beforeagent",
        "userpromptsubmit",
        "beforesubmitprompt",
        "taskstart",
    ):
        steps = ctx["initial_steps"] or read_transcript_tail(ctx["transcript_path"])
        prompt = extract_prompt_for_turn(ctx["payload"], steps)
        started_rid = ensure_daemon(
            api_base,
            ctx["key"],
            ctx["session_id"],
            state_dir,
            prompt,
            ctx["timeout"],
            previous_run_id=ctx["previous_run_id"],
            is_background=ctx["is_bg_step"],
            background_kind=ctx["bg_kind"],
        )
        if started_rid:
            daemon_rid = started_rid
    return daemon_rid


def _update_turn_phase(ctx: dict) -> bool:
    """Update turn_phase.json and return whether this event transitions into/out of waiting_for_user."""
    state_dir = ctx["state_dir"]
    ev_lower = ctx["ev_lower"]
    payload = ctx["payload"]
    prev_turn_phase = str((read_json_file(os.path.join(state_dir, "turn_phase.json")) or {}).get("phase") or "")
    next_turn_phase = ""
    if ev_lower in ("pretooluse", "beforetool", "beforeshellexecution", "beforemcpexecution", "beforereadfile"):
        t_phase_name, _, _ = extract_tool_info(payload)
        next_turn_phase = "waiting_for_user" if is_ask_user_tool_name(t_phase_name) else "in_tool"
        save_turn_phase(state_dir, next_turn_phase)
    elif ev_lower in ("notification", "permissionrequest", "permission_request") and is_waiting_notification_payload(
        payload, ev_lower
    ):
        next_turn_phase = "waiting_for_user"
        save_turn_phase(state_dir, next_turn_phase)
    elif ctx["is_stop_event"]:
        next_turn_phase = "stopped"
        save_turn_phase(state_dir, next_turn_phase)
    elif ev_lower != "sessionstart":
        next_turn_phase = "between_steps"
        save_turn_phase(state_dir, next_turn_phase)
    cur_ev_tool_name, _, _ = extract_tool_info(payload)
    return (
        prev_turn_phase == "waiting_for_user"
        or next_turn_phase == "waiting_for_user"
        or is_ask_user_tool_name(cur_ev_tool_name)
    )


def _export_event_spans(ctx: dict, is_waiting_transition: bool) -> tuple:
    """Build and export OTLP spans for this hook event; returns (prompt_already_sent, sent_prompt_in_batch)."""
    state_dir = ctx["state_dir"]
    base_state_dir = ctx["base_state_dir"]
    existing_conv_info = ctx["existing_conv_info"]
    ev_lower = ctx["ev_lower"]
    payload = ctx["payload"]

    prompt_already_sent = has_turn_prompt_sent(state_dir) or (
        ctx["is_bg_step"]
        and state_dir == base_state_dir
        and bool(existing_conv_info.get("prompt_sent"))
        and not existing_conv_info.get("finalized")
    )
    sent_prompt_in_batch = False
    span_payload = payload
    sess_effort = first_str(ctx.get("session_meta") or {}, ("reasoning_effort",))
    if sess_effort and isinstance(payload, dict) and not payload.get("_step23_fallback_effort"):
        span_payload = dict(payload)
        span_payload["_step23_fallback_effort"] = sess_effort
    otlp_client = resolve_otlp_client_from_hint(
        ctx["harness"],
        saved_client=ctx.get("otlp_client", ""),
        paths=(ctx.get("transcript_path", ""), str(ctx["session_meta"].get("db_path") or "")),
        payload=payload,
        argv=ctx["argv"],
    )
    ctx["otlp_client"] = otlp_client
    try:
        spans = build_spans(
            span_payload,
            ctx["event_name"],
            ctx["session_id"],
            ctx["safe_session"],
            ctx["run_id"],
            otlp_client,
            prompt_already_sent=prompt_already_sent,
            state_dir=state_dir,
            argv=ctx["argv"],
        )
        deferred_span = ctx.get("deferred_wakeup_prompt_span")
        if deferred_span is not None and not prompt_already_sent:
            spans = [deferred_span] + list(spans or [])
        if (
            not ctx["run_id"]
            and not prompt_already_sent
            and not ctx["is_bg_step"]
            and deferred_span is None
            and ev_lower in ("pretooluse", "beforetool", "beforeshellexecution", "beforemcpexecution", "beforereadfile", "beforefileedit")
            and spans
            and not any(sp.get("name") == "gen_ai.client.hook.UserPromptSubmit" for sp in spans)
        ):
            saved_turn_prompt = first_str(read_turn_meta(state_dir), ("turn_prompt",))
            if saved_turn_prompt:
                rec_payload = payload if ctx["payload_user_text"] else dict(payload, prompt=saved_turn_prompt)
                rec_spans = build_spans(
                    rec_payload,
                    "PreInvocation",
                    ctx["session_id"],
                    ctx["safe_session"],
                    "",
                    otlp_client,
                    prompt_already_sent=False,
                    state_dir=state_dir,
                    argv=ctx["argv"],
                )
                rec_prompts = [sp for sp in (rec_spans or []) if sp.get("name") == "gen_ai.client.hook.UserPromptSubmit"]
                if rec_prompts:
                    spans = rec_prompts + list(spans)

        has_prompt_span = bool(spans and any(sp.get("name") == "gen_ai.client.hook.UserPromptSubmit" for sp in spans))
        mid_turn_batch_ok = (
            bool(ctx["run_id"])
            and not ctx["is_turn_start_ev"]
            and not ctx["is_stop_event"]
            and not has_prompt_span
            and not is_waiting_transition
            and ev_lower
            in (
                "pretooluse",
                "posttooluse",
                "beforetool",
                "aftertool",
                "beforemodel",
                "aftermodel",
                "afteragentthought",
                "postinvocation",
                "beforeshellexecution",
                "aftershellexecution",
                "beforemcpexecution",
                "aftermcpexecution",
                "beforereadfile",
                "afterreadfile",
                "afterfileedit",
            )
        )
        if spans:
            exported_rid = export_spans(
                ctx["endpoint"],
                ctx["key"],
                ctx["session_id"],
                ctx["run_id"],
                spans,
                ctx["timeout"],
                otlp_client,
                previous_run_id=ctx["previous_run_id"],
                is_background=ctx["is_bg_step"],
                background_kind=ctx["bg_kind"],
                session_meta=ctx["session_meta"],
                state_dir=state_dir,
                batch_ok=mid_turn_batch_ok,
            )
        elif ctx["is_stop_event"] and state_dir and os.path.isdir(otel_batch_dir(state_dir)):
            exported_rid = flush_otel_batch(state_dir, ctx["endpoint"], ctx["key"], ctx["timeout"], run_id=ctx["run_id"])
        else:
            exported_rid = ""
        if has_prompt_span:
            mark_turn_prompt_sent(
                state_dir,
                extract_prompt_for_turn(payload, ctx["initial_steps"]) or first_str(read_turn_meta(state_dir), ("turn_prompt",)),
            )
            sent_prompt_in_batch = True
        if exported_rid:
            ctx["run_id"] = exported_rid
            save_last_run_id(state_dir, exported_rid, api_base=ctx["api_base"])
            if not ctx["is_stop_event"] and ev_lower != "sessionstart":
                save_active_run_id(state_dir, exported_rid, api_base=ctx["api_base"])
    except Exception:
        pass
    return prompt_already_sent, sent_prompt_in_batch


def _persist_active_conv_and_watcher(ctx: dict, prompt_already_sent: bool, sent_prompt_in_batch: bool) -> None:
    run_id = ctx["run_id"]
    if not run_id or ctx["is_stop_event"] or ctx["ev_lower"] == "sessionstart":
        return
    state_dir = ctx["state_dir"]
    base_state_dir = ctx["base_state_dir"]
    session_meta = ctx["session_meta"]
    existing_conv_info = ctx["existing_conv_info"]
    watch_spec_path = os.path.join(_endpoint_state_dir(state_dir, ctx["api_base"]), "turn_watch.json")

    otlp_client = resolve_otlp_client_from_hint(
        ctx["harness"],
        saved_client=ctx.get("otlp_client", ""),
        paths=(ctx["transcript_path"], str(session_meta.get("db_path") or "")),
        payload=ctx["payload"],
        argv=ctx["argv"],
    )
    ctx["otlp_client"] = otlp_client

    if state_dir == base_state_dir:
        save_conv_info(
            ctx["raw_session"],
            {
                "run_id": run_id,
                "session_id": ctx["session_id"],
                "harness": ctx["harness"],
                "client_name": otlp_client,
                "harness_pid": ctx["harness_pid"],
                "transcript_path": ctx["transcript_path"],
                "session_title": session_meta.get("session_title", ""),
                "agent_name": session_meta.get("agent_name", ""),
                "agent_role": session_meta.get("agent_role", ""),
                "parent_conversation_id": session_meta.get("parent_conversation_id", ""),
                "parent_tool_id": session_meta.get("parent_tool_id", ""),
                "parent_step_index": session_meta.get("parent_step_index") or None,
                "is_workflow_agent": True if session_meta.get("is_workflow_agent") else None,
                "git_repo": session_meta.get("git_repo", ""),
                "git_branch": session_meta.get("git_branch", ""),
                "workspace": session_meta.get("workspace", ""),
                "is_background": ctx["is_bg_step"],
                "background_kind": ctx["bg_kind"] if ctx["is_bg_step"] else "",
                "previous_run_id": ctx["previous_run_id"],
                "prompt_sent": True if (prompt_already_sent or sent_prompt_in_batch) else None,
                "last_fg_prompt": read_turn_prompt_sent(state_dir)
                if (not ctx["is_bg_step"] or session_meta.get("is_workflow_agent"))
                else None,
                "finalized": False,
            },
            api_base=ctx["api_base"],
        )
        if (not ctx["is_bg_step"] or ctx["harness"] in ("cursor", "claude", "codex", "copilot") or session_meta.get("is_workflow_agent")) and (
            ctx["is_turn_start_ev"] or not os.path.isfile(watch_spec_path)
        ):
            spawn_turn_watcher(
                state_dir=state_dir,
                raw_session=ctx["raw_session"],
                session_id=ctx["session_id"],
                transcript_path=ctx["transcript_path"],
                endpoint=ctx["endpoint"],
                api_base=ctx["api_base"],
                harness=ctx["harness"],
                harness_pid=ctx["harness_pid"] or int(existing_conv_info.get("harness_pid") or 0),
                db_path=str(session_meta.get("db_path") or ""),
                client_name=otlp_client,
            )
        return

    # Wakeup step: attach a turn watcher against the parent conversation_summaries.db so going IDLE finalizes it.
    w_cur_save = read_json_file(ctx["wakeup_file"])
    if w_cur_save.get("session_id") == ctx["session_id"]:
        w_cur_save["run_id"] = run_id
        w_cur_save["finalized"] = False
        write_json_file_atomic(ctx["wakeup_file"], w_cur_save)
    if ctx["is_turn_start_ev"] or not os.path.isfile(watch_spec_path):
        spawn_turn_watcher(
            state_dir=state_dir,
            raw_session=ctx["raw_session"],
            session_id=ctx["session_id"],
            transcript_path=ctx["transcript_path"],
            endpoint=ctx["endpoint"],
            api_base=ctx["api_base"],
            harness=ctx["harness"],
            harness_pid=ctx["harness_pid"] or int(existing_conv_info.get("harness_pid") or 0),
            db_path=str(session_meta.get("db_path") or ""),
            client_name=otlp_client,
        )
