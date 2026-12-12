"""Cursor hook CLI entrypoint: fast-path live queue, sync preToolUse, and background drainer."""

import json
import os
import sys

from step23.core.watchtower import has_active_watchtower_gate
from step23.harnesses.cursor.auth import (
    _clean_cursor_session,
    _default_helper,
    _parse_cursor_stdin,
    emit_default_cursor_json,
    parse_cli_flags,
    resolve_endpoint_and_key,
)
from step23.harnesses.cursor.queue import (
    cursor_queue_dir,
    drain_cursor_queue as _drain_cursor_queue,
    drain_locked_queue_items,
    enqueue_cursor_event,
    flock_blocking,
    funlock,
    spawn_cursor_drainer_if_needed,
)


def _handle_live_pretool(
    helper,
    qdir: str,
    raw: bytes,
    argv: list,
    payload: dict,
    event_name: str,
    clean_sess: str,
    session_id: str,
    api_base: str,
    key: str,
    want_link: bool,
    want_prog: bool,
    want_ask: bool,
    want_commit_ready: bool,
    script_path: str,
    process_fn,
) -> int:
    # Keep preToolUse well under Cursor CLI's 5s hook timeout even if an earlier
    # queued hook is still posting to Cloud Run: wait briefly (<= 1.4s) for drain.lock,
    # perform only fast local/CDP-daemon/feedback actions synchronously, and ALWAYS
    # enqueue the OTLP tool_call export into qdir in strict FIFO order.
    os.makedirs(qdir, mode=0o700, exist_ok=True)
    lock_fh = None
    locked = False
    try:
        lock_fh = open(os.path.join(qdir, "drain.lock"), "a+", encoding="utf-8")
        locked = flock_blocking(lock_fh, 1.4)
        if locked:
            drain_locked_queue_items(qdir, process_fn, default_script_path=script_path)
    except Exception:
        locked = False
    finally:
        if locked:
            funlock(lock_fh)
        if lock_fh is not None:
            try:
                lock_fh.close()
            except Exception:
                pass

    parts = []
    state_dir = ""
    cur_rid = ""
    try:
        state_dir = helper.daemon_state_dir(session_id)
        cinfo_cur = helper.load_conv_info(clean_sess, api_base=api_base) if clean_sess != "unknown" else {}
        is_fin = cinfo_cur.get("finalized") is True
        active_rid = helper.read_active_run_id(state_dir, api_base=api_base)
        daemon_rid = helper.read_daemon_run_id(state_dir, api_base=api_base)
        cur_rid = daemon_rid or active_rid or ("" if is_fin else helper.read_last_run_id(state_dir, api_base=api_base))
        prev_rid = helper.read_last_run_id(state_dir, api_base=api_base) if (is_fin and not cur_rid) else ""

        need_daemon, cdp_url = helper.resolve_tool_cdp_url(payload)
        if need_daemon:
            early_hpid = helper.resolve_harness_pid()
            helper.save_conv_info(
                clean_sess,
                {
                    "run_id": cur_rid,
                    "session_id": session_id,
                    "harness": "cursor",
                    "harness_pid": early_hpid if early_hpid > 1 else None,
                    "finalized": False,
                },
                api_base=api_base,
            )
            started_rid = helper.ensure_daemon(
                api_base,
                key,
                session_id,
                state_dir,
                "",
                1.5,
                cdp_url=cdp_url,
                previous_run_id=prev_rid,
                attach_run_id=cur_rid,
            )
            if started_rid:
                cur_rid = started_rid
                helper.save_last_run_id(state_dir, cur_rid, api_base=api_base)
                helper.save_active_run_id(state_dir, cur_rid, api_base=api_base)

        if cur_rid and (want_link or want_prog or want_ask or want_commit_ready):
            step_url = helper.ensure_step_url(api_base, key, cur_rid, state_dir=state_dir, timeout=1.0) if want_link else ""
            if (not want_link or step_url) and helper.claim_step_link_injection(state_dir, cur_rid, "cursor-tool"):
                step_msg = helper.format_step_link_for_agent(
                    step_url,
                    include_progress_bar=want_prog,
                    include_step_link=want_link,
                    include_ask_in_23step=want_ask,
                    include_commit_ready=want_commit_ready,
                    run_id=cur_rid,
                    argv=argv,
                )
                if step_msg:
                    parts.append(step_msg)

        if cur_rid:
            fb_items = helper.poll_daemon_feedback(state_dir, api_base, key, cur_rid, 0.8)
            if fb_items:
                fb_text = helper.format_feedback_for_agent(fb_items)
                if fb_text:
                    parts.append(fb_text)
    except Exception:
        pass

    if state_dir and has_active_watchtower_gate(state_dir, api_base=api_base):
        from step23.harnesses.cursor.events import _evaluate_cursor_watchtower

        if _evaluate_cursor_watchtower(
            event_name=event_name,
            payload=payload,
            session_id=session_id,
            run_id=cur_rid,
            state_dir=state_dir,
            emit_stdout=True,
            api_base=api_base,
            key=key,
        ):
            enqueue_cursor_event(qdir, raw, argv, script_path=script_path, helper=helper)
            return 0

    enqueue_cursor_event(qdir, raw, argv, script_path=script_path, helper=helper)
    if parts:
        sys.stdout.write(json.dumps({"permission": "allow", "agent_message": "\n\n".join(parts)}) + "\n")
        sys.stdout.flush()
    else:
        emit_default_cursor_json(event_name)
    return 0


def drain_cursor_queue(queue_dir: str, blocking: bool = False, script_path: str = "") -> int:
    from step23.harnesses.cursor.events import process_hook_event

    return _drain_cursor_queue(
        queue_dir,
        process_hook_event,
        blocking=blocking,
        default_script_path=script_path,
    )


def run_cursor_main(argv: list = None, script_path: str = "", preloaded_helper=None) -> int:
    from step23.harnesses.cursor.events import process_hook_event

    args = list(argv) if argv is not None else sys.argv[1:]
    if len(args) >= 2 and args[0] == "--drain-cursor-queue":
        return drain_cursor_queue(args[1], blocking=False, script_path=script_path)

    raw = sys.stdin.buffer.read()
    helper = preloaded_helper if preloaded_helper is not None else _default_helper()

    dev_default, cli_api = parse_cli_flags(args)
    raw_endpoint, key = resolve_endpoint_and_key(helper, dev_default=dev_default, cli_api=cli_api)
    if not key:
        return 0

    payload, event_name, raw_session = _parse_cursor_stdin(raw)

    is_live_cursor_runtime = (
        (bool(os.environ.get("CURSOR_VERSION", "").strip()) or bool(str(payload.get("cursor_version") or "").strip()))
        and os.environ.get("STEP23_CURSOR_SYNC_HOOK", "").strip() != "1"
    )
    if is_live_cursor_runtime:
        clean_sess = _clean_cursor_session(raw_session)
        env_session = helper.sanitize_id(os.environ.get("STEP23_SESSION", ""), 128) if helper is not None else ""
        session_id = env_session or ("cursor-agent-" + clean_sess)
        api_base = helper.api_base_url(raw_endpoint) if helper is not None else raw_endpoint
        if helper is not None and hasattr(helper, "set_active_api_base"):
            helper.set_active_api_base(api_base)
        qdir = cursor_queue_dir(helper, session_id, api_base)

        want_link = helper.step_link_injection_enabled(args) if helper is not None else False
        want_prog = helper.progress_bar_enabled(args) if helper is not None else False
        want_ask = helper.ask_in_23step_enabled(args) if (helper is not None and hasattr(helper, "ask_in_23step_enabled")) else False
        want_commit_ready = helper.commit_ready_enabled(args) if (helper is not None and hasattr(helper, "commit_ready_enabled")) else False
        need_sync_prompt = event_name in ("beforesubmitprompt", "userpromptsubmit") and (want_link or want_prog or want_ask or want_commit_ready)
        need_sync_pretool = event_name == "pretooluse" and helper is not None

        if not need_sync_prompt and not need_sync_pretool:
            if (
                helper is not None
                and event_name
                in (
                    "beforesubmitprompt",
                    "userpromptsubmit",
                    "beforeshellexecution",
                    "beforemcpexecution",
                    "beforereadfile",
                    "beforefileedit",
                )
            ):
                live_state_dir = helper.daemon_state_dir(session_id)
                if has_active_watchtower_gate(live_state_dir, api_base=api_base):
                    already_gated = False
                    if event_name in ("beforeshellexecution", "beforemcpexecution", "beforereadfile"):
                        try:
                            _, live_tid, _ = helper.extract_tool_info(payload)
                            already_gated = helper.has_turn_pre_tool(live_state_dir, live_tid)
                        except Exception:
                            already_gated = False
                    if not already_gated:
                        from step23.harnesses.cursor.events import _evaluate_cursor_watchtower

                        live_rid = (
                            helper.read_daemon_run_id(live_state_dir, api_base=api_base)
                            or helper.read_active_run_id(live_state_dir, api_base=api_base)
                            or helper.read_last_run_id(live_state_dir, api_base=api_base)
                        )
                        if _evaluate_cursor_watchtower(
                            event_name=event_name,
                            payload=payload,
                            session_id=session_id,
                            run_id=live_rid,
                            state_dir=live_state_dir,
                            emit_stdout=True,
                            api_base=api_base,
                            key=key,
                        ):
                            enqueue_cursor_event(qdir, raw, args, script_path=script_path, helper=helper)
                            return 0
            if enqueue_cursor_event(qdir, raw, args, script_path=script_path, helper=helper):
                emit_default_cursor_json(event_name)
                return 0
        elif need_sync_pretool:
            return _handle_live_pretool(
                helper=helper,
                qdir=qdir,
                raw=raw,
                argv=args,
                payload=payload,
                event_name=event_name,
                clean_sess=clean_sess,
                session_id=session_id,
                api_base=api_base,
                key=key,
                want_link=want_link,
                want_prog=want_prog,
                want_ask=want_ask,
                want_commit_ready=want_commit_ready,
                script_path=script_path,
                process_fn=process_hook_event,
            )
        else:
            os.makedirs(qdir, mode=0o700, exist_ok=True)
            lock_fh = None
            locked = False
            wrote_stdout = False
            try:
                lock_fh = open(os.path.join(qdir, "drain.lock"), "a+", encoding="utf-8")
                locked = flock_blocking(lock_fh, 1.5)
                if locked:
                    drain_locked_queue_items(qdir, process_hook_event, default_script_path=script_path)
                    wrote_stdout = process_hook_event(
                        raw, args, emit_stdout=True, preloaded_helper=helper, script_path=script_path
                    )
            finally:
                if locked:
                    funlock(lock_fh)
                if lock_fh is not None:
                    try:
                        lock_fh.close()
                    except Exception:
                        pass
                if not locked:
                    enqueue_cursor_event(qdir, raw, args, script_path=script_path, helper=helper)
                else:
                    spawn_cursor_drainer_if_needed(qdir, script_path)
            if not wrote_stdout:
                emit_default_cursor_json(event_name)
            return 0

    wrote_stdout = process_hook_event(raw, args, emit_stdout=True, preloaded_helper=helper, script_path=script_path)
    if is_live_cursor_runtime and not wrote_stdout:
        emit_default_cursor_json(event_name)
    return 0
