"""Antigravity PreInvocation turn-start detection and async SYSTEM_MESSAGE wakeup state machine."""
import hashlib
import os
import shutil
import time

from step23.core.markers import (
    has_turn_prompt_sent,
    mark_turn_start,
    read_active_run_id,
    read_last_run_id,
    read_turn_meta,
    read_turn_prompt_sent,
    read_turn_start_exact,
    save_turn_meta,
)
from step23.core.otlp import _stamp_span_hostname, make_span, resolve_otlp_client_from_hint
from step23.core.prompts import clean_user_prompt
from step23.core.state import daemon_state_dir, read_json_file, write_json_file_atomic
from step23.core.subagents import reconcile_parent_background_tasks
from step23.core.transcript import (
    extract_prompt_for_turn,
    read_transcript_tail,
    turn_steps_completed,
)
from step23.core.utils import first_str, parse_iso_ns, resolve_hostname, sanitize_id
from step23.harnesses.gemini.mentions import parse_system_messages, same_user_prompt_text


def _make_wakeup_summary(sys_step: dict, step_idx: int) -> tuple:
    """Parse a SYSTEM_MESSAGE step into (sender, kind, summary_text)."""
    msgs = parse_system_messages(first_str(sys_step, ("content",)))
    last_msg = msgs[-1] if msgs else {}
    sender = last_msg.get("sender") or ""
    content = (last_msg.get("content") or "").strip()
    kind = "wakeup"
    if "Timer:" in content or "Cron" in content or (not sender and content):
        kind = "schedule"
    summary = content if content else f"Background wakeup ({step_idx})"
    if len(summary) > 4000:
        summary = summary[:4000] + "…"
    return sender, kind, summary


def _build_deferred_prompt_span(
    session_id: str,
    safe_session: str,
    run_id: str,
    harness: str,
    payload: dict,
    seed: str,
    start_ns: int,
    prompt_text: str,
) -> dict:
    model = first_str(payload, ("modelName", "model_name", "model", "request_model", "requestModel"))
    span_client = resolve_otlp_client_from_hint(harness, payload=payload)
    span = make_span(
        session_id=session_id,
        raw_session=safe_session,
        run_id=run_id,
        harness=span_client,
        model=model,
        hook_event="UserPromptSubmit",
        span_seed=seed,
        start_ns=start_ns,
        extra_attrs={
            "gen_ai.operation.name": "chat",
            "gen_ai.input.messages": prompt_text,
        },
    )
    return _stamp_span_hostname([span], resolve_hostname(payload))[0]


def detect_preinvocation_turn_start(
    inv_num,
    wakeup_file: str,
    base_state_dir: str,
    api_base: str,
    existing_conv_info: dict,
    payload_user_text: str,
    last_user_text: str,
    head_user_text: str,
    cur_u_step_idx: int,
    matched_u_step_idx: int,
) -> tuple:
    """Determine (is_first_inv, inv_origin) for Antigravity PreInvocation hooks
    (handling both 0-indexed Antigravity and 1-indexed callers)."""
    if inv_num is None or inv_num <= 0:
        return True, 0
    if inv_num >= 2:
        return False, None

    # inv_num == 1: continuation if the active open turn started at 0 and the foreground prompt did not change.
    w_existing = read_json_file(wakeup_file)
    check_dir = (
        (first_str(w_existing, ("state_dir",)) or daemon_state_dir(first_str(w_existing, ("session_id",))))
        if w_existing.get("session_id")
        else base_state_dir
    )
    cur_tmeta = read_turn_meta(check_dir)
    cur_active_rid = read_active_run_id(check_dir, api_base=api_base)
    has_pending_wakeup = bool(w_existing.get("session_id") and w_existing.get("pending_after_step_idx") is not None)
    cur_turn_start = read_turn_start_exact(check_dir)
    prev_conv_updated = float(existing_conv_info.get("updated_at") or 0.0) if check_dir == base_state_dir else 0.0
    turn_started_after_finalize = bool(
        cur_tmeta.get("first_inv_num") == 0
        and cur_turn_start > 0.0
        and (time.time() - cur_turn_start) < 600.0
        and (existing_conv_info.get("finalized") is not True or cur_turn_start > prev_conv_updated)
    )
    cur_has_open_turn = bool(
        cur_active_rid
        or has_pending_wakeup
        or has_turn_prompt_sent(check_dir)
        or turn_started_after_finalize
        or (
            check_dir == base_state_dir
            and existing_conv_info.get("finalized") is False
            and bool(first_str(existing_conv_info, ("run_id",)))
        )
    )
    saved_u_idx = int(cur_tmeta.get("user_step_idx", -1)) if "user_step_idx" in cur_tmeta else -1
    fg_sent_prompt = read_turn_prompt_sent(base_state_dir) or (
        first_str(cur_tmeta, ("turn_prompt",)) if check_dir == base_state_dir else ""
    )
    fg_ref_prompt = (
        fg_sent_prompt
        or last_user_text
        or first_str(existing_conv_info, ("last_fg_prompt",))
        or head_user_text
    )
    prompt_changed = bool(
        (not has_pending_wakeup and payload_user_text and fg_ref_prompt and not same_user_prompt_text(payload_user_text, fg_ref_prompt))
        or (not has_pending_wakeup and cur_u_step_idx >= 0 and saved_u_idx >= 0 and cur_u_step_idx > saved_u_idx)
    )
    if cur_tmeta.get("first_inv_num") == 0 and cur_has_open_turn and not prompt_changed:
        if check_dir == base_state_dir and saved_u_idx < 0 and matched_u_step_idx >= 0:
            save_turn_meta(check_dir, user_step_idx=matched_u_step_idx)
        return False, None
    return True, 1


def handle_preinvocation_first_turn(ctx: dict, finalize_interrupted_prior_turn) -> None:
    """Handle Antigravity's first PreInvocation of a turn, distinguishing new foreground
    prompts from async SYSTEM_MESSAGE wakeups and unflushed post-completion turns."""
    base_state_dir = ctx["base_state_dir"]
    state_dir = ctx["state_dir"]
    existing_conv_info = ctx["existing_conv_info"]
    payload = ctx["payload"]
    payload_user_text = ctx["payload_user_text"]
    last_user_text = ctx["last_user_text"]
    head_user_text = ctx["head_user_text"]
    session_meta = ctx["session_meta"]
    initial_steps = ctx["initial_steps"]
    last_user_pos = ctx["last_user_pos"]
    last_sys_pos = ctx["last_sys_pos"]
    last_sys_step = ctx["last_sys_step"]
    matched_u_step_idx = ctx["matched_u_step_idx"]
    prev_saved_run = ctx["prev_saved_run"]
    wakeup_file = ctx["wakeup_file"]
    last_wakeup_done_file = ctx["last_wakeup_done_file"]
    transcript_path = ctx["transcript_path"]
    inv_origin = ctx["inv_origin"]
    key = ctx["key"]

    known_prev_fg_prompt = (
        read_turn_prompt_sent(base_state_dir)
        or last_user_text
        or first_str(existing_conv_info, ("last_fg_prompt",))
        or head_user_text
    )
    is_new_fg_prompt = bool(
        payload_user_text
        and known_prev_fg_prompt
        and not same_user_prompt_text(payload_user_text, known_prev_fg_prompt)
    )
    db_last_u_idx = (
        int(session_meta.get("last_user_input_step_index", -1))
        if "last_user_input_step_index" in session_meta
        else -1
    )
    sys_after_user = last_sys_step is not None and (
        (last_user_pos >= 0 and last_sys_pos > last_user_pos)
        or (
            last_user_pos < 0
            and not ctx["is_bg_step"]
            and bool(prev_saved_run)
            and (db_last_u_idx < 0 or int(last_sys_step.get("step_index", -1)) > db_last_u_idx)
        )
    )
    fg_tail_slice = initial_steps[last_user_pos:] if last_user_pos >= 0 else initial_steps
    fg_waiting_bg = first_str(read_json_file(os.path.join(base_state_dir, "turn_phase.json")), ("phase",)) == "waiting_bg_task"
    unflushed_after_finalized_fg = bool(
        not ctx["is_bg_step"]
        and not is_new_fg_prompt
        and not sys_after_user
        and (existing_conv_info.get("finalized") is True or fg_waiting_bg)
        and transcript_path
        and initial_steps
        and turn_steps_completed(fg_tail_slice)
    )

    if ctx["is_bg_step"] and last_user_pos < 0:
        # Subagent conversation: keep pre-created run_id if parent invoke_subagent already minted it.
        if not prev_saved_run or existing_conv_info.get("finalized"):
            mark_turn_start(state_dir, first_inv_num=inv_origin)
        else:
            save_turn_meta(state_dir, first_inv_num=inv_origin)
        return

    if not is_new_fg_prompt and (sys_after_user or unflushed_after_finalized_fg):
        # Async SYSTEM_MESSAGE wakeup or post-completion turn whose trigger step has not flushed yet.
        finalize_interrupted_prior_turn()
        prev_max_idx = max(
            (int(s.get("step_index", i)) for i, s in enumerate(initial_steps) if isinstance(s, dict)),
            default=-1,
        )
        unclaimed_sys_idx = -1
        if sys_after_user:
            w_step_idx = int(last_sys_step.get("step_index", last_sys_pos))
            last_done_wakeup = read_json_file(last_wakeup_done_file)
            done_wakeup_idx = int(last_done_wakeup.get("step_index", -1)) if last_done_wakeup else -1
            if w_step_idx > done_wakeup_idx:
                unclaimed_sys_idx = w_step_idx
            need_defer = (w_step_idx <= done_wakeup_idx) or turn_steps_completed(initial_steps[last_sys_pos:])
        else:
            w_step_idx = prev_max_idx
            need_defer = True

        resolved_to_fg = False
        if need_defer and transcript_path:
            # Transcript has not flushed the new SYSTEM_MESSAGE or queued USER_INPUT yet; poll briefly.
            for _ in range(4):
                time.sleep(0.035)
                refreshed = read_transcript_tail(transcript_path)
                newer_u_pos = -1
                newer_user = None
                newer_s_pos = -1
                newer_sys = None
                for r_i, r_st in enumerate(refreshed):
                    r_idx = int(r_st.get("step_index", r_i))
                    if r_idx <= prev_max_idx:
                        continue
                    if r_st.get("type") in ("USER_INPUT", "user"):
                        newer_u_pos = r_i
                        newer_user = r_st
                    elif r_st.get("type") == "SYSTEM_MESSAGE":
                        newer_s_pos = r_i
                        newer_sys = r_st
                if newer_user is not None:
                    ctx["initial_steps"] = refreshed
                    initial_steps = refreshed
                    ctx["last_user_pos"] = newer_u_pos
                    ctx["last_user_step"] = newer_user
                    cur_u_step_idx = int(newer_user.get("step_index", newer_u_pos))
                    ctx["cur_u_step_idx"] = cur_u_step_idx
                    last_user_text = clean_user_prompt(first_str(newer_user, ("content",)))
                    ctx["last_user_text"] = last_user_text
                    matched_u_step_idx = cur_u_step_idx
                    ctx["matched_u_step_idx"] = matched_u_step_idx
                    payload = dict(payload)
                    if last_user_text:
                        payload["prompt"] = last_user_text
                        payload_user_text = last_user_text
                        ctx["payload_user_text"] = payload_user_text
                    ctx["payload"] = payload
                    resolved_to_fg = True
                    break
                if newer_sys is not None:
                    ctx["initial_steps"] = refreshed
                    initial_steps = refreshed
                    ctx["sender_runs"] = reconcile_parent_background_tasks(base_state_dir, key, initial_steps)
                    ctx["last_sys_pos"] = newer_s_pos
                    last_sys_step = newer_sys
                    ctx["last_sys_step"] = newer_sys
                    w_step_idx = int(newer_sys.get("step_index", newer_s_pos))
                    sys_after_user = True
                    need_defer = False
                    break

        if resolved_to_fg:
            try:
                os.remove(wakeup_file)
            except Exception:
                pass
            if not ctx["previous_run_id"] and not ctx["is_bg_step"] and prev_saved_run and not existing_conv_info.get("is_background"):
                ctx["previous_run_id"] = prev_saved_run
            fg_turn_prompt = payload_user_text or extract_prompt_for_turn(payload, initial_steps)
            mark_turn_start(
                state_dir,
                first_inv_num=inv_origin,
                user_step_idx=matched_u_step_idx,
                previous_run_id=ctx["previous_run_id"] if not ctx["is_bg_step"] else "",
                turn_prompt=fg_turn_prompt if not ctx["is_bg_step"] else "",
            )
            return

        payload = dict(payload)
        if need_defer:
            # Defer prompt emission until the new SYSTEM_MESSAGE or queued USER_INPUT flushes on the next hook event.
            defer_idx = max(prev_max_idx, w_step_idx)
            w_session = sanitize_id(f"{ctx['session_id']}-wakeup-next-{defer_idx + 1}-{time.time_ns()}", 128)
            w_state_dir = daemon_state_dir(w_session)
            mark_turn_start(w_state_dir, first_inv_num=inv_origin, user_step_idx=matched_u_step_idx)
            payload["_step23_wakeup_pending"] = True
            ctx["payload"] = payload
            ctx["session_id"] = w_session
            ctx["state_dir"] = w_state_dir
            ctx["run_id"] = ""
            ctx["is_bg_step"] = True
            ctx["bg_kind"] = "wakeup"
            ctx["previous_run_id"] = prev_saved_run
            write_json_file_atomic(
                wakeup_file,
                {
                    "session_id": w_session,
                    "state_dir": w_state_dir,
                    "background_kind": "wakeup",
                    "previous_run_id": prev_saved_run,
                    "pending_after_step_idx": defer_idx,
                    "unclaimed_sys_idx": unclaimed_sys_idx,
                    "had_prior_sys": bool(sys_after_user),
                    "fallback_fg_prompt": payload_user_text,
                    "started_at": time.time(),
                },
            )
            return

        w_sender, w_kind, w_summary = _make_wakeup_summary(last_sys_step, w_step_idx)
        w_parent = ctx["sender_runs"].get(w_sender) or prev_saved_run
        w_session = sanitize_id(f"{ctx['session_id']}-wakeup-{w_step_idx}", 128)
        w_state_dir = daemon_state_dir(w_session)
        mark_turn_start(w_state_dir, first_inv_num=inv_origin, user_step_idx=matched_u_step_idx)
        payload["_step23_wakeup_prompt"] = w_summary
        ctx["payload"] = payload
        ctx["session_id"] = w_session
        ctx["state_dir"] = w_state_dir
        ctx["run_id"] = ""
        ctx["is_bg_step"] = True
        ctx["bg_kind"] = w_kind
        ctx["previous_run_id"] = w_parent
        write_json_file_atomic(
            wakeup_file,
            {
                "session_id": w_session,
                "state_dir": w_state_dir,
                "background_kind": w_kind,
                "previous_run_id": w_parent,
                "step_index": w_step_idx,
                "started_at": time.time(),
            },
        )
        return

    finalize_interrupted_prior_turn()
    try:
        os.remove(wakeup_file)
    except Exception:
        pass
    if not ctx["previous_run_id"] and not ctx["is_bg_step"] and prev_saved_run and not existing_conv_info.get("is_background"):
        ctx["previous_run_id"] = prev_saved_run
    fg_turn_prompt = payload_user_text or extract_prompt_for_turn(payload, initial_steps)
    mark_turn_start(
        state_dir,
        first_inv_num=inv_origin,
        user_step_idx=matched_u_step_idx,
        previous_run_id=ctx["previous_run_id"] if not ctx["is_bg_step"] else "",
        turn_prompt=fg_turn_prompt if not ctx["is_bg_step"] else "",
    )


def resolve_active_wakeup_continuation(ctx: dict) -> None:
    """Resolve continuation events when an active or deferred Antigravity wakeup is in flight."""
    wakeup_file = ctx["wakeup_file"]
    w_active = read_json_file(wakeup_file)
    if not w_active.get("session_id"):
        return

    base_state_dir = ctx["base_state_dir"]
    fg_base_session_id = ctx["fg_base_session_id"]
    prev_saved_run = ctx["prev_saved_run"]
    initial_steps = ctx["initial_steps"]
    last_sys_step = ctx["last_sys_step"]
    payload = ctx["payload"]
    payload_user_text = ctx["payload_user_text"]
    ev_lower = ctx["ev_lower"]
    is_stop_event = ctx["is_stop_event"]
    safe_session = ctx["safe_session"]
    harness = ctx["harness"]
    api_base = ctx["api_base"]
    sender_runs = ctx["sender_runs"]

    session_id = first_str(w_active, ("session_id",))
    state_dir = first_str(w_active, ("state_dir",)) or daemon_state_dir(session_id)
    bg_kind = first_str(w_active, ("background_kind",)) or "wakeup"
    previous_run_id = first_str(w_active, ("previous_run_id",))
    ctx["session_id"] = session_id
    ctx["state_dir"] = state_dir
    ctx["is_bg_step"] = True
    ctx["bg_kind"] = bg_kind
    ctx["previous_run_id"] = previous_run_id

    pending_after = w_active.get("pending_after_step_idx")
    if pending_after is None or has_turn_prompt_sent(state_dir):
        return

    newer_user = None
    newer_sys = None
    for r_i, r_st in enumerate(initial_steps):
        r_idx = int(r_st.get("step_index", r_i))
        if r_idx <= int(pending_after):
            continue
        if r_st.get("type") in ("USER_INPUT", "user"):
            newer_user = r_st
        elif r_st.get("type") == "SYSTEM_MESSAGE":
            newer_sys = r_st

    fg_fallback = first_str(w_active, ("fallback_fg_prompt",))
    payload_changed_to_fg = bool(
        ev_lower == "preinvocation"
        and payload_user_text
        and fg_fallback
        and not same_user_prompt_text(payload_user_text, fg_fallback)
    )

    if newer_user is not None or payload_changed_to_fg:
        w_temp_dir = state_dir
        try:
            os.remove(wakeup_file)
        except Exception:
            pass
        if w_temp_dir and w_temp_dir != base_state_dir:
            shutil.rmtree(w_temp_dir, ignore_errors=True)
        ctx["session_id"] = fg_base_session_id
        ctx["state_dir"] = base_state_dir
        ctx["run_id"] = ""
        ctx["is_bg_step"] = False
        ctx["bg_kind"] = ""
        ctx["previous_run_id"] = prev_saved_run
        fg_prompt = (
            clean_user_prompt(first_str(newer_user, ("content",)))
            if newer_user is not None
            else payload_user_text
        ) or payload_user_text
        u_idx = int(newer_user.get("step_index", -1)) if newer_user is not None else -1
        mark_turn_start(base_state_dir, first_inv_num=0, user_step_idx=u_idx)
        now_ev_ns = parse_iso_ns(first_str(payload, ("timestamp", "created_at", "createdAt")))
        if newer_user is not None:
            u_ts_ns = parse_iso_ns(first_str(newer_user, ("created_at",)))
            prev_max_ns = 0
            for prev_st in initial_steps:
                if prev_st is newer_user:
                    break
                p_iso = first_str(prev_st, ("created_at", "timestamp", "ts"))
                if p_iso:
                    prev_max_ns = max(prev_max_ns, parse_iso_ns(p_iso))
            if prev_max_ns > 0 and u_ts_ns < prev_max_ns:
                u_ts_ns = now_ev_ns if now_ev_ns >= prev_max_ns else prev_max_ns
            u_seed = f"user_input:{u_idx}"
        else:
            u_ts_ns = now_ev_ns
            u_seed = f"user_input::{hashlib.sha256(fg_prompt.encode('utf-8')).hexdigest()[:16]}"
        if fg_prompt:
            ctx["deferred_wakeup_prompt_span"] = _build_deferred_prompt_span(
                session_id=fg_base_session_id,
                safe_session=safe_session,
                run_id="",
                harness=ctx.get("otlp_client") or harness,
                payload=payload,
                seed=u_seed,
                start_ns=u_ts_ns,
                prompt_text=fg_prompt,
            )
        payload = dict(payload)
        if fg_prompt:
            payload["prompt"] = fg_prompt
        payload["_step23_wakeup_pending"] = True
        ctx["payload"] = payload
        return

    if newer_sys is not None:
        w_step_idx = int(newer_sys.get("step_index", 0))
        w_sender, w_kind, w_summary = _make_wakeup_summary(newer_sys, w_step_idx)
        w_parent = sender_runs.get(w_sender) or previous_run_id
        ctx["bg_kind"] = w_kind
        ctx["previous_run_id"] = w_parent
        w_active.pop("pending_after_step_idx", None)
        w_active["step_index"] = w_step_idx
        w_active["background_kind"] = w_kind
        w_active["previous_run_id"] = w_parent
        write_json_file_atomic(wakeup_file, w_active)
        if ev_lower == "preinvocation":
            payload = dict(payload)
            payload["_step23_wakeup_prompt"] = w_summary
            ctx["payload"] = payload
        else:
            w_ts_ns = parse_iso_ns(first_str(newer_sys, ("created_at",)))
            ctx["deferred_wakeup_prompt_span"] = _build_deferred_prompt_span(
                session_id=session_id,
                safe_session=safe_session,
                run_id=read_last_run_id(state_dir, api_base=api_base),
                harness=ctx.get("otlp_client") or harness,
                payload=payload,
                seed=f"sys_input:{w_step_idx}:{hashlib.sha256(w_summary.encode('utf-8')).hexdigest()[:12]}",
                start_ns=w_ts_ns,
                prompt_text=w_summary,
            )
            payload = dict(payload)
            payload["_step23_wakeup_prompt"] = w_summary
            ctx["payload"] = payload
        return

    if is_stop_event and int(w_active.get("unclaimed_sys_idx", -1)) >= 0 and last_sys_step is not None:
        w_step_idx = int(w_active.get("unclaimed_sys_idx", 0))
        w_sender, w_kind, w_summary = _make_wakeup_summary(last_sys_step, w_step_idx)
        w_parent = sender_runs.get(w_sender) or previous_run_id
        ctx["bg_kind"] = w_kind
        ctx["previous_run_id"] = w_parent
        w_active.pop("pending_after_step_idx", None)
        w_active["step_index"] = w_step_idx
        w_active["background_kind"] = w_kind
        w_active["previous_run_id"] = w_parent
        write_json_file_atomic(wakeup_file, w_active)
        w_ts_ns = parse_iso_ns(first_str(last_sys_step, ("created_at",)))
        ctx["deferred_wakeup_prompt_span"] = _build_deferred_prompt_span(
            session_id=session_id,
            safe_session=safe_session,
            run_id=read_last_run_id(state_dir, api_base=api_base),
            harness=ctx.get("otlp_client") or harness,
            payload=payload,
            seed=f"sys_input:{w_step_idx}:{hashlib.sha256(w_summary.encode('utf-8')).hexdigest()[:12]}",
            start_ns=w_ts_ns,
            prompt_text=w_summary,
        )
        payload = dict(payload)
        payload["_step23_wakeup_prompt"] = w_summary
        ctx["payload"] = payload
        return

    if is_stop_event and not w_active.get("had_prior_sys") and fg_fallback:
        w_temp_dir = state_dir
        try:
            os.remove(wakeup_file)
        except Exception:
            pass
        if w_temp_dir and w_temp_dir != base_state_dir:
            shutil.rmtree(w_temp_dir, ignore_errors=True)
        ctx["session_id"] = fg_base_session_id
        ctx["state_dir"] = base_state_dir
        ctx["run_id"] = ""
        ctx["is_bg_step"] = False
        ctx["bg_kind"] = ""
        ctx["previous_run_id"] = prev_saved_run
        mark_turn_start(base_state_dir, first_inv_num=0)
        now_ev_ns = parse_iso_ns(first_str(payload, ("timestamp", "created_at", "createdAt")))
        ctx["deferred_wakeup_prompt_span"] = _build_deferred_prompt_span(
            session_id=fg_base_session_id,
            safe_session=safe_session,
            run_id="",
            harness=ctx.get("otlp_client") or harness,
            payload=payload,
            seed=f"user_input::{hashlib.sha256(fg_fallback.encode('utf-8')).hexdigest()[:16]}",
            start_ns=now_ev_ns,
            prompt_text=fg_fallback,
        )
        payload = dict(payload)
        payload["prompt"] = fg_fallback
        payload["_step23_wakeup_pending"] = True
        ctx["payload"] = payload
        return

    if ev_lower == "preinvocation":
        payload = dict(payload)
        payload["_step23_wakeup_pending"] = True
        ctx["payload"] = payload
