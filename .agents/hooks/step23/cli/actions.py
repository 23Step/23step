"""Post-export hook actions: agent injections, artifact/screenshot uploads, and stop finalization."""
import os
import time

from step23.core.artifacts import (
    artifact_dir_for,
    upload_artifacts,
    upload_cli_screenshots,
    upload_response_images,
    upload_tool_images,
)
from step23.core.daemon import maybe_spawn_reconciler_daemon, read_daemon_run_id, stop_daemon
from step23.core.feedback import format_feedback_for_agent, poll_daemon_feedback
from step23.core.markers import (
    _turn_markers_dir,
    claim_step_link_injection,
    clear_active_run_id,
    read_last_run_id,
    read_last_step_url,
    read_turn_meta,
    read_turn_start,
    save_active_run_id,
)
from step23.core.otlp import ensure_step_url, flush_otel_batch, otel_batch_dir
from step23.core.prefs import (
    format_step_link_for_agent,
    progress_bar_enabled,
    step_link_injection_enabled,
)
from step23.core.prsync import (
    format_prsync_instruction,
    maybe_auto_attach_prsync_after_tool,
    prompt_has_prsync_intent,
)
from step23.core.session import resolve_session_meta
from step23.core.spans import finalize_from_hook
from step23.core.state import (
    load_prsync_state,
    read_json_file,
    save_conv_info,
    write_json_file_atomic,
)
from step23.core.subagents import finalize_open_subagent_hooks
from step23.core.transcript import (
    extract_prev_turn_steps,
    extract_prompt_for_turn,
    extract_tool_info,
    read_transcript_tail,
)
from step23.core.utils import first_str
from step23.core.watcher import finalize_unfinalized_turn
from step23.core.watchtower import (
    build_watchtower_eval_input,
    discover_and_report_inventory,
    eval_watchtower_event,
    format_watchtower_deny_reason,
    resolve_workspace_dir,
)
from step23.harnesses import can_inject_feedback, can_inject_step_link
from step23.harnesses.claude.agents import close_claude_agents, handle_claude_agent_result
from step23.harnesses.gemini.background import (
    flush_hydrated_posttool_backgrounds,
    handle_post_tool_background,
)


def _maybe_report_watchtower_inventory(ctx: dict) -> None:
    """Best-effort throttled passive local inventory scan on session/turn start."""
    if not ctx.get("is_turn_start_ev") and ctx.get("ev_lower") != "sessionstart":
        return
    try:
        session_meta = ctx.get("session_meta") or {}
        workspace_dir = resolve_workspace_dir(ctx.get("payload") or {}, session_meta)
        discover_and_report_inventory(
            workspace_dir,
            harness=str(ctx.get("harness") or ""),
            repo=str(session_meta.get("git_repo") or ""),
            run_id=str(ctx.get("run_id") or ""),
            api_base=str(ctx.get("api_base") or ""),
            key=str(ctx.get("key") or ""),
            state_dir=str(ctx.get("state_dir") or ""),
        )
    except Exception:
        pass


def _evaluate_watchtower_gate(ctx: dict) -> str:
    """Evaluate inline Watchtower policy; return deny reason string when blocking, else ''."""
    try:
        ev_lower = str(ctx.get("ev_lower") or "")
        eval_event = str(ctx.get("event_name") or "")
        prompt_text = ""
        if ev_lower == "preinvocation":
            if not ctx.get("is_turn_start_ev"):
                return ""
            prompt_text = str(ctx.get("payload_user_text") or ctx.get("last_user_text") or "").strip()
            if not prompt_text:
                return ""
            eval_event = "UserPromptSubmit"
        elif ev_lower in ("beforeagent", "userpromptsubmit", "beforesubmitprompt", "userpromptsubmitted", "taskstart"):
            prompt_text = str(ctx.get("payload_user_text") or "").strip()

        session_meta = ctx.get("session_meta") or {}
        eval_input, should_wait = build_watchtower_eval_input(
            event_name=eval_event,
            payload=ctx.get("payload") or {},
            harness=str(ctx.get("harness") or ""),
            session_id=str(ctx.get("session_id") or ""),
            run_id=str(ctx.get("run_id") or ""),
            repo=str(session_meta.get("git_repo") or ""),
            initial_steps=ctx.get("initial_steps") or [],
            prompt_text=prompt_text,
        )
        if not eval_input:
            return ""
        res = eval_watchtower_event(
            eval_input,
            wait=should_wait,
            create_alert=True,
            state_dir=str(ctx.get("state_dir") or ""),
        )
        if should_wait and str(res.get("decision") or "").strip().lower() == "deny":
            return format_watchtower_deny_reason(res)
    except Exception:
        pass
    return ""


def _collect_agent_injections(ctx: dict, sent_prompt_in_batch: bool) -> str:
    """Collect step-link, progress-bar, live reviewer feedback, and CR Badges injections."""
    cli_argv = ctx["argv"]
    run_id = ctx["run_id"]
    state_dir = ctx["state_dir"]
    api_base = ctx["api_base"]
    key = ctx["key"]
    timeout = ctx["timeout"]
    ev_lower = ctx["ev_lower"]

    step_link_text = ""
    step_url = ""
    try:
        if run_id and can_inject_step_link(
            ctx["event_name"],
            ctx["payload"],
            ctx["harness"],
            cli_argv,
            is_turn_start=(ctx["is_turn_start_ev"] or sent_prompt_in_batch),
            is_background=ctx["is_bg_step"],
        ):
            want_link = step_link_injection_enabled(cli_argv)
            want_prog = progress_bar_enabled(cli_argv)
            step_url = ensure_step_url(api_base, key, run_id, state_dir=state_dir, timeout=timeout) if want_link else ""
            if (not want_link or step_url) and claim_step_link_injection(state_dir, run_id, "preturn"):
                step_link_text = format_step_link_for_agent(
                    step_url,
                    include_progress_bar=want_prog,
                    include_step_link=want_link,
                    argv=cli_argv,
                )
    except Exception:
        step_link_text = ""

    feedback_text = ""
    try:
        if can_inject_feedback(ctx["event_name"], ctx["payload"], ctx["harness"], cli_argv):
            fb_items = poll_daemon_feedback(
                state_dir,
                api_base,
                key,
                run_id,
                timeout,
                allow_bg_spawn=(ev_lower != "stop"),
                is_stop=(ev_lower == "stop"),
            )
            if fb_items:
                feedback_text = format_feedback_for_agent(fb_items)
                if ("[23step CR Badges]" in feedback_text or "[23step PR Sync]" in feedback_text) and run_id:
                    claim_step_link_injection(state_dir, run_id, "prsync_intent")
                if feedback_text and ev_lower == "stop":
                    ctx["is_stop_event"] = False
                    if run_id:
                        save_active_run_id(state_dir, run_id, api_base=api_base)
            if (
                not ctx["is_bg_step"]
                and run_id
                and ev_lower != "stop"
                and "[23step CR Badges]" not in feedback_text
                and "[23step PR Sync]" not in feedback_text
            ):
                prsync_cfg = load_prsync_state(state_dir, api_base)
                if prsync_cfg.get("enabled") and str(prsync_cfg.get("server_state") or "").strip().lower() != "off":
                    turn_prompt = (
                        extract_prompt_for_turn(ctx["payload"], ctx["initial_steps"])
                        or first_str(read_turn_meta(state_dir), ("turn_prompt",))
                    )
                    if prompt_has_prsync_intent(turn_prompt, prsync_cfg) and claim_step_link_injection(
                        state_dir, run_id, "prsync_intent"
                    ):
                        cur_pr_step = (
                            step_url
                            or read_last_step_url(state_dir, run_id=run_id, api_base=api_base)
                            or ensure_step_url(api_base, key, run_id, state_dir=state_dir, timeout=min(timeout, 1.5))
                        )
                        prsync_block = format_prsync_instruction(prsync_cfg, current_step_url=cur_pr_step)
                        if prsync_block:
                            feedback_text = "\n\n".join(p for p in (prsync_block, feedback_text) if p)
    except Exception:
        pass

    return "\n\n".join(part for part in (step_link_text, feedback_text) if part)


def _handle_post_tool_and_artifact_actions(ctx: dict) -> None:
    ev_lower = ctx["ev_lower"]
    run_id = ctx["run_id"]
    if not run_id:
        return
    state_dir = ctx["state_dir"]
    base_state_dir = ctx["base_state_dir"]
    api_base = ctx["api_base"]
    endpoint = ctx["endpoint"]
    key = ctx["key"]
    timeout = ctx["timeout"]
    payload = ctx["payload"]
    transcript_path = ctx["transcript_path"]

    try:
        if ev_lower in ("posttooluse", "aftertool", "aftershellexecution", "aftermcpexecution", "afterfileedit"):
            if ctx["harness"] == "claude":
                handle_claude_agent_result(
                    payload,
                    run_id,
                    ctx["fg_base_session_id"],
                    ctx["raw_session"],
                    base_state_dir,
                    endpoint,
                    api_base,
                    key,
                    ctx["harness"],
                    timeout,
                )
            art_dir = artifact_dir_for(payload, ctx["raw_session"])
            post_tool_name, _, tool_args = extract_tool_info(payload)
            if not ctx["is_bg_step"] and ev_lower in ("posttooluse", "aftertool", "aftershellexecution"):
                maybe_auto_attach_prsync_after_tool(
                    payload=payload,
                    tool_name=post_tool_name,
                    tool_args=tool_args,
                    state_dir=state_dir,
                    api_base=api_base,
                    key=key,
                    run_id=run_id,
                    workspace=str(ctx["session_meta"].get("workspace") or ""),
                    timeout=timeout,
                )
            upload_cli_screenshots(api_base, key, run_id, state_dir, tool_args, timeout)
            tool_steps = ctx["initial_steps"] or read_transcript_tail(transcript_path)
            upload_tool_images(api_base, key, run_id, state_dir, payload, tool_steps, art_dir, timeout)
            upload_artifacts(api_base, key, run_id, state_dir, art_dir, timeout, images_only=True)
            handle_post_tool_background(
                payload,
                tool_steps,
                endpoint,
                api_base,
                key,
                ctx["session_id"],
                ctx["raw_session"],
                run_id,
                base_state_dir,
                ctx["harness"],
                timeout,
                client_name=ctx.get("otlp_client", ""),
            )
    except Exception:
        pass

    try:
        if ev_lower != "sessionstart":
            bg_dir_check = os.path.join(_turn_markers_dir(state_dir), "hydrated_posttool_bg")
            if os.path.isdir(bg_dir_check):
                bg_steps = ctx["initial_steps"] or read_transcript_tail(transcript_path)
                flush_hydrated_posttool_backgrounds(
                    state_dir,
                    bg_steps,
                    endpoint,
                    api_base,
                    key,
                    ctx["session_id"],
                    ctx["raw_session"],
                    run_id,
                    base_state_dir,
                    ctx["harness"],
                    timeout,
                    client_name=ctx.get("otlp_client", ""),
                )
    except Exception:
        pass

    try:
        if ev_lower in ("postinvocation", "stop", "taskcomplete", "sessionend", "afteragent", "afteragentresponse"):
            art_dir = artifact_dir_for(payload, ctx["raw_session"])
            end_steps = ctx["initial_steps"] or read_transcript_tail(transcript_path)
            upload_artifacts(api_base, key, run_id, state_dir, art_dir, timeout)
            upload_response_images(api_base, key, run_id, state_dir, payload, end_steps, art_dir, timeout)
    except Exception:
        pass


def _handle_stop_finalization(ctx: dict) -> None:
    if not ctx["is_stop_event"]:
        return
    state_dir = ctx["state_dir"]
    base_state_dir = ctx["base_state_dir"]
    api_base = ctx["api_base"]
    endpoint = ctx["endpoint"]
    key = ctx["key"]
    timeout = ctx["timeout"]
    ev_lower = ctx["ev_lower"]
    payload = ctx["payload"]
    harness = ctx["harness"]
    raw_session = ctx["raw_session"]
    session_id = ctx["session_id"]

    run_id = ctx["run_id"]
    try:
        if not run_id:
            run_id = read_daemon_run_id(state_dir, api_base=api_base) or read_last_run_id(state_dir, api_base=api_base)
    except Exception:
        pass
    try:
        stop_daemon(api_base, state_dir, session_id=session_id)
    except Exception:
        pass
    try:
        clear_active_run_id(state_dir, api_base=api_base)
        otlp_client = ctx.get("otlp_client", "")
        finalize_open_subagent_hooks(
            base_state_dir, endpoint, api_base, key, harness, timeout, payload=payload, client_name=otlp_client
        )
        if harness == "claude":
            close_claude_agents(base_state_dir, key, include_async=(ev_lower == "sessionend"))
        w_done_info = read_json_file(os.path.join(base_state_dir, "active_wakeup.json"))
        if run_id:
            if state_dir and os.path.isdir(otel_batch_dir(state_dir)):
                try:
                    flush_otel_batch(state_dir, endpoint, key, min(timeout, 2.0), run_id=run_id)
                except Exception:
                    pass
            tp_end = first_str(payload, ("transcriptPath", "transcript_path"))
            stop_meta = resolve_session_meta(raw_session, transcript_path=tp_end, payload=payload, harness=harness)
            if ev_lower in ("stop", "taskcomplete", "afteragent"):
                stop_steps = read_transcript_tail(tp_end)
                finalize_from_hook(api_base, key, run_id, payload, stop_steps, timeout, session_meta=stop_meta)
                if state_dir == base_state_dir:
                    save_conv_info(
                        raw_session,
                        {"run_id": run_id, "finalized": True, "prompt_sent": False, "killed": bool(stop_meta.get("killed"))},
                        api_base=api_base,
                    )
                elif w_done_info.get("step_index") is not None:
                    write_json_file_atomic(
                        os.path.join(base_state_dir, "last_wakeup_done.json"),
                        {
                            "step_index": int(w_done_info.get("step_index", -1)),
                            "run_id": run_id,
                            "at": time.time(),
                        },
                    )
            elif ctx["was_unfinalized"]:
                stop_steps = read_transcript_tail(tp_end)
                prev_turn_steps = extract_prev_turn_steps(stop_steps, read_turn_start(state_dir))
                finalize_unfinalized_turn(
                    endpoint,
                    api_base,
                    key,
                    session_id,
                    raw_session if state_dir == base_state_dir else "",
                    state_dir,
                    run_id,
                    prev_turn_steps,
                    payload,
                    harness,
                    timeout,
                    has_transcript=bool(tp_end),
                    session_meta=stop_meta,
                    client_name=otlp_client,
                )
        try:
            os.remove(os.path.join(base_state_dir, "active_wakeup.json"))
        except Exception:
            pass
        maybe_spawn_reconciler_daemon(api_base, key)
    except Exception:
        pass
