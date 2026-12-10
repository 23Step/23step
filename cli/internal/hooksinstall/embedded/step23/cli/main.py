"""Main CLI router for 23step coding-agent lifecycle hooks."""
from datetime import datetime, timezone
import json
import os
import sys

from step23.cli.actions import (
    _collect_agent_injections,
    _evaluate_watchtower_gate,
    _handle_post_tool_and_artifact_actions,
    _handle_stop_finalization,
    _maybe_report_watchtower_inventory,
)
from step23.cli.turn import (
    _export_event_spans,
    _finalize_interrupted_prior_turn,
    _handle_prompt_turn_start,
    _maybe_start_daemon,
    _persist_active_conv_and_watcher,
    _resolve_subagent_and_workflow_context,
    _update_turn_phase,
)
from step23.cli.workers import _dispatch_worker_mode
from step23.core.auth import api_base_url, resolve_otel_endpoint, resolve_otel_key
from step23.core.markers import (
    claim_cross_hook_event,
    read_active_run_id,
    read_last_run_id,
    read_turn_meta,
    save_active_run_id,
    save_last_run_id,
)
from step23.core.otlp import resolve_otlp_client_from_hint, resolve_otlp_client_name
from step23.core.paths import entrypoint_script_path
from step23.core.prefs import is_capture_suppressed
from step23.core.prompts import clean_user_prompt
from step23.core.state import (
    daemon_state_dir,
    load_conv_info,
    resolve_harness_pid,
    set_active_api_base,
)
from step23.core.subagents import (
    handle_subagent_lifecycle_event,
    reconcile_parent_background_tasks,
    resolve_child_subagent_binding,
)
from step23.core.transcript import read_transcript_head, read_transcript_tail
from step23.core.utils import _parse_invocation_num, first_str, sanitize_id
from step23.core.watcher import sweep_idle_conversations
from step23.core.watchtower import build_watchtower_eval_input, is_watchtower_fail_closed
from step23.harnesses import deny_stdout_for_event, detect_harness, stdout_for_event
from step23.harnesses.claude import is_cursor_caller_in_claude_hook
from step23.harnesses.claude.agents import handle_claude_agent_event
from step23.harnesses.claude.tasks import claude_turn_open, parse_task_notifications
from step23.harnesses.copilot import is_copilot_payload, normalize_copilot_event_and_payload
from step23.harnesses.gemini.mentions import prefers_user_prompt_text, same_user_prompt_text
from step23.harnesses.gemini.wakeup import (
    detect_preinvocation_turn_start,
    handle_preinvocation_first_turn,
    resolve_active_wakeup_continuation,
)


def _extract_event_flag(argv: list) -> str:
    for idx, arg in enumerate(argv or ()):
        if arg == "--event" and idx + 1 < len(argv):
            val = str(argv[idx + 1] or "").strip()
            if val and not val.startswith("-"):
                return val
        elif isinstance(arg, str) and arg.startswith("--event="):
            val = arg.split("=", 1)[1].strip()
            if val:
                return val
    return ""


def _last_positional_arg(argv: list) -> str:
    value_flags = {"--api", "--endpoint", "--key", "--key-file", "--event", "--timeout"}
    positionals = []
    skip_next = False
    for arg in argv or ():
        if skip_next:
            skip_next = False
            continue
        if arg in value_flags:
            skip_next = True
            continue
        if isinstance(arg, str) and not arg.startswith("-"):
            positionals.append(arg)
    return positionals[-1] if positionals else ""


def _emit_stdout(out_json: str) -> int:
    sys.stdout.write(out_json + "\n")
    sys.stdout.flush()
    return 0


def main() -> int:
    argv = sys.argv[1:]
    worker_rc = _dispatch_worker_mode(argv)
    if worker_rc is not None:
        return worker_rc

    raw = sys.stdin.buffer.read()
    payload = {}
    try:
        parsed = json.loads(raw.decode("utf-8") or "{}")
        if isinstance(parsed, dict):
            payload = parsed
    except Exception:
        payload = {}

    event_name = first_str(payload, ("hookEventName", "hook_event_name", "hookName", "event"))
    if not event_name:
        event_name = _extract_event_flag(argv) or _last_positional_arg(argv)
    harness = detect_harness(payload, argv)
    if harness == "gemini" and is_copilot_payload(event_name, payload, argv):
        harness = "copilot"
    if harness == "copilot":
        event_name, payload = normalize_copilot_event_and_payload(event_name, payload)
    out_json = stdout_for_event(event_name, payload, argv, harness=harness)

    if is_cursor_caller_in_claude_hook(payload, argv):
        return _emit_stdout(out_json)

    if is_capture_suppressed(payload):
        return _emit_stdout(out_json)

    raw_session = (
        first_str(
            payload,
            (
                "conversationId",
                "conversation_id",
                "sessionId",
                "session_id",
                "threadId",
                "thread_id",
                "taskId",
                "task_id",
                "generationId",
                "generation_id",
            ),
        )
        or "unknown"
    )
    safe_session = sanitize_id(raw_session, 100) or "unknown"
    env_session = sanitize_id(os.environ.get("STEP23_SESSION", ""), 128)
    session_id = env_session or f"{harness}-agent-{safe_session}"
    base_state_dir = daemon_state_dir(session_id)

    key = resolve_otel_key(argv)
    if not key:
        if is_watchtower_fail_closed(base_state_dir):
            try:
                eval_input, should_wait = build_watchtower_eval_input(
                    event_name=event_name,
                    payload=payload,
                    harness=harness,
                    session_id=session_id,
                )
            except Exception:
                eval_input, should_wait = {"event_type": "tool_calls"}, True
            if eval_input and should_wait:
                return _emit_stdout(
                    deny_stdout_for_event(
                        event_name,
                        reason="[23step Watchtower] Blocked (fail-closed): Watchtower server or API key is unavailable.",
                        payload=payload,
                        argv=argv,
                        harness=harness,
                    )
                )
        return _emit_stdout(out_json)

    explicit_run_id = os.environ.get("STEP23_RUN_ID", "").strip() or first_str(payload, ("runId", "run_id"))

    timeout = 4.0
    try:
        timeout = float(os.environ.get("STEP23_OTEL_TIMEOUT", "4"))
    except ValueError:
        timeout = 4.0

    endpoint = resolve_otel_endpoint(argv)
    api_base = api_base_url(endpoint)
    set_active_api_base(api_base)
    ev_lower = (event_name or "").strip().lower()

    ctx = {
        "argv": argv,
        "payload": payload,
        "event_name": event_name,
        "ev_lower": ev_lower,
        "harness": harness,
        "otlp_client": resolve_otlp_client_name(harness, payload, argv),
        "key": key,
        "endpoint": endpoint,
        "api_base": api_base,
        "timeout": timeout,
        "raw_session": raw_session,
        "safe_session": safe_session,
        "session_id": session_id,
        "fg_base_session_id": session_id,
        "explicit_run_id": explicit_run_id,
        "run_id": explicit_run_id,
        "base_state_dir": base_state_dir,
        "state_dir": base_state_dir,
        "is_stop_event": ev_lower in ("stop", "taskcomplete", "sessionend", "afteragent"),
        "is_bg_step": os.environ.get("STEP23_BACKGROUND", "").strip().lower() in ("1", "true", "yes"),
        "bg_kind": os.environ.get("STEP23_BACKGROUND_KIND", "").strip().lower(),
        "previous_run_id": os.environ.get("STEP23_PREVIOUS_STEP", "").strip(),
        "session_meta": {},
        "is_turn_start_ev": ev_lower in ("beforeagent", "userpromptsubmit", "beforesubmitprompt", "taskstart"),
        "harness_pid": 0,
        "was_unfinalized": False,
        "deferred_wakeup_prompt_span": None,
        "transcript_path": "",
        "existing_conv_info": {},
        "head_steps": [],
        "initial_steps": [],
        "claude_notes": [],
        "sender_runs": {},
        "wakeup_file": os.path.join(base_state_dir, "active_wakeup.json"),
        "last_wakeup_done_file": os.path.join(base_state_dir, "last_wakeup_done.json"),
        "prev_saved_run": "",
        "head_user_text": "",
        "last_user_pos": -1,
        "last_user_step": None,
        "last_sys_pos": -1,
        "last_sys_step": None,
        "cur_u_step_idx": -1,
        "last_user_text": "",
        "payload_user_text": "",
        "matched_u_step_idx": -1,
        "inv_origin": None,
    }

    try:
        if not claim_cross_hook_event(base_state_dir, api_base, event_name, raw, entrypoint_script_path()):
            return _emit_stdout(out_json)
    except Exception:
        pass

    try:
        if harness == "claude" and handle_claude_agent_event(
            payload, event_name, session_id, raw_session, base_state_dir, endpoint, api_base, key, harness, timeout
        ):
            return _emit_stdout(out_json)

        if ev_lower in ("subagentstart", "subagentstop"):
            handle_subagent_lifecycle_event(
                payload,
                ev_lower,
                endpoint,
                api_base,
                key,
                session_id,
                raw_session,
                base_state_dir,
                harness,
                timeout,
                client_name=ctx["otlp_client"],
            )
            return _emit_stdout(out_json)

        existing_conv_info = load_conv_info(raw_session, api_base=api_base)
        transcript_path = first_str(payload, ("transcriptPath", "transcript_path"))
        if not transcript_path and existing_conv_info:
            transcript_path = first_str(existing_conv_info, ("transcript_path",))
            if transcript_path:
                payload = dict(payload)
                payload["transcriptPath"] = transcript_path
                ctx["payload"] = payload
        ctx["existing_conv_info"] = existing_conv_info
        ctx["transcript_path"] = transcript_path
        ctx["otlp_client"] = resolve_otlp_client_from_hint(
            harness,
            saved_client=first_str(existing_conv_info, ("client_name",)),
            paths=(transcript_path,),
            payload=payload,
            argv=argv,
        )

        head_steps = read_transcript_head(transcript_path) if transcript_path else []
        initial_steps = read_transcript_tail(transcript_path) if transcript_path else []
        ctx["head_steps"] = head_steps
        ctx["initial_steps"] = initial_steps

        claude_notes = []
        if harness == "claude" and ev_lower == "userpromptsubmit":
            claude_notes = parse_task_notifications(first_str(payload, ("prompt",)))
        ctx["claude_notes"] = claude_notes

        reconcile_steps = initial_steps
        if claude_notes:
            # The hook runs before Claude writes the delivery to its transcript.
            reconcile_steps = initial_steps + [
                {
                    "type": "attachment",
                    "timestamp": datetime.now(timezone.utc).isoformat(),
                    "attachment": {
                        "type": "queued_command",
                        "commandMode": "task-notification",
                        "prompt": first_str(payload, ("prompt",)),
                    },
                }
            ]
        ctx["sender_runs"] = reconcile_parent_background_tasks(base_state_dir, key, reconcile_steps)
        if claude_notes and claude_turn_open(base_state_dir, existing_conv_info, initial_steps):
            # Delivered in the middle of a turn: the task's own run is closed above and
            # the running turn carries on. It is not a prompt.
            return _emit_stdout(out_json)

        # Bind Cursor/Claude child subagent conversations onto their parent subagentStart step if pending.
        if harness in ("cursor", "claude") and not env_session and not explicit_run_id:
            sub_bind = resolve_child_subagent_binding(raw_session, payload, api_base, harness, base_state_dir)
            if sub_bind:
                ctx["session_id"] = first_str(sub_bind, ("session_id",)) or ctx["session_id"]
                ctx["base_state_dir"] = daemon_state_dir(ctx["session_id"])
                ctx["state_dir"] = ctx["base_state_dir"]
                ctx["run_id"] = first_str(sub_bind, ("run_id",)) or ctx["run_id"]
                ctx["is_bg_step"] = True
                ctx["bg_kind"] = first_str(sub_bind, ("background_kind",)) or "subagent"
                ctx["previous_run_id"] = ctx["previous_run_id"] or first_str(sub_bind, ("previous_run_id",))
                ctx["existing_conv_info"] = load_conv_info(raw_session, api_base=api_base)

        _resolve_subagent_and_workflow_context(ctx)

        base_state_dir = ctx["base_state_dir"]
        ctx["fg_base_session_id"] = ctx["session_id"]
        ctx["wakeup_file"] = os.path.join(base_state_dir, "active_wakeup.json")
        ctx["last_wakeup_done_file"] = os.path.join(base_state_dir, "last_wakeup_done.json")
        ctx["prev_saved_run"] = read_last_run_id(base_state_dir, api_base=api_base) or first_str(
            ctx["existing_conv_info"], ("run_id",)
        )

        head_user_text = ""
        for h_st in head_steps:
            if h_st.get("type") in ("USER_INPUT", "user"):
                head_user_text = clean_user_prompt(first_str(h_st, ("content",)))
                if head_user_text:
                    break
        ctx["head_user_text"] = head_user_text

        last_user_pos = -1
        last_user_step = None
        last_sys_pos = -1
        last_sys_step = None
        for idx_i, st in enumerate(initial_steps):
            if st.get("type") in ("USER_INPUT", "user"):
                last_user_pos = idx_i
                last_user_step = st
            elif st.get("type") == "SYSTEM_MESSAGE":
                last_sys_pos = idx_i
                last_sys_step = st
        cur_u_step_idx = int(last_user_step.get("step_index", last_user_pos)) if isinstance(last_user_step, dict) else -1
        last_user_text = clean_user_prompt(first_str(last_user_step or {}, ("content",))) if last_user_step else ""
        payload_user_text = clean_user_prompt(
            first_str(ctx["payload"], ("prompt", "user_prompt", "userPrompt", "lastUserInput", "last_user_input"))
        )
        matched_u_step_idx = cur_u_step_idx
        if payload_user_text and last_user_text:
            if not same_user_prompt_text(payload_user_text, last_user_text):
                matched_u_step_idx = -1
            elif prefers_user_prompt_text(last_user_text, payload_user_text):
                payload_user_text = last_user_text
        ctx["last_user_pos"] = last_user_pos
        ctx["last_user_step"] = last_user_step
        ctx["last_sys_pos"] = last_sys_pos
        ctx["last_sys_step"] = last_sys_step
        ctx["cur_u_step_idx"] = cur_u_step_idx
        ctx["last_user_text"] = last_user_text
        ctx["payload_user_text"] = payload_user_text
        ctx["matched_u_step_idx"] = matched_u_step_idx

        is_first_inv = False
        if ev_lower == "preinvocation":
            inv_num = _parse_invocation_num(ctx["payload"])
            is_first_inv, inv_origin = detect_preinvocation_turn_start(
                inv_num=inv_num,
                wakeup_file=ctx["wakeup_file"],
                base_state_dir=base_state_dir,
                api_base=api_base,
                existing_conv_info=ctx["existing_conv_info"],
                payload_user_text=payload_user_text,
                last_user_text=last_user_text,
                head_user_text=head_user_text,
                cur_u_step_idx=cur_u_step_idx,
                matched_u_step_idx=matched_u_step_idx,
            )
            ctx["inv_origin"] = inv_origin
            ctx["is_turn_start_ev"] = is_first_inv

        if ctx["is_turn_start_ev"]:
            ctx["harness_pid"] = resolve_harness_pid()

        if ctx["is_turn_start_ev"] or ev_lower in ("sessionstart", "stop", "sessionend"):
            sweep_idle_conversations(raw_session, endpoint, api_base, key, harness, timeout)

        if ev_lower in ("beforeagent", "userpromptsubmit", "beforesubmitprompt", "taskstart"):
            _handle_prompt_turn_start(ctx)
        elif ev_lower == "preinvocation" and is_first_inv:
            handle_preinvocation_first_turn(ctx, lambda: _finalize_interrupted_prior_turn(ctx))
        else:
            resolve_active_wakeup_continuation(ctx)

        daemon_rid = _maybe_start_daemon(ctx)

        state_dir = ctx["state_dir"]
        ctx["was_unfinalized"] = bool(read_active_run_id(state_dir, api_base=api_base)) or (
            state_dir == ctx["base_state_dir"] and ctx["existing_conv_info"].get("finalized") is False
        )
        if not ctx["run_id"] and daemon_rid:
            ctx["run_id"] = daemon_rid
        if not ctx["run_id"]:
            ctx["run_id"] = read_last_run_id(state_dir, api_base=api_base)
        if (
            not ctx["run_id"]
            and ctx["is_bg_step"]
            and state_dir == ctx["base_state_dir"]
            and not ctx["existing_conv_info"].get("finalized")
        ):
            ctx["run_id"] = first_str(ctx["existing_conv_info"], ("run_id",))
        if not ctx["previous_run_id"] and not ctx["is_bg_step"] and not ctx["run_id"]:
            ctx["previous_run_id"] = first_str(read_turn_meta(state_dir), ("previous_run_id",))
        if ctx["run_id"]:
            save_last_run_id(state_dir, ctx["run_id"], api_base=api_base)
            if not ctx["is_stop_event"] and ev_lower != "sessionstart":
                save_active_run_id(state_dir, ctx["run_id"], api_base=api_base)

        is_waiting_transition = _update_turn_phase(ctx)
        prompt_already_sent, sent_prompt_in_batch = _export_event_spans(ctx, is_waiting_transition)
        _persist_active_conv_and_watcher(ctx, prompt_already_sent, sent_prompt_in_batch)

        _maybe_report_watchtower_inventory(ctx)
        deny_reason = _evaluate_watchtower_gate(ctx)
        if deny_reason:
            out_json = deny_stdout_for_event(
                event_name,
                reason=deny_reason,
                payload=ctx["payload"],
                argv=argv,
                harness=harness,
            )
        else:
            combined_inject = _collect_agent_injections(ctx, sent_prompt_in_batch)
            if combined_inject:
                out_json = stdout_for_event(event_name, ctx["payload"], argv, combined_inject, harness=harness)

        _handle_post_tool_and_artifact_actions(ctx)
    except Exception:
        pass
    finally:
        _handle_stop_finalization(ctx)

    return _emit_stdout(out_json)
