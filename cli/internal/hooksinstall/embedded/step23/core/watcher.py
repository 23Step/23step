"""Detached turn watcher and cross-conversation idle sweeper."""

import glob
import os
import subprocess
import sys
import time

from step23.core.auth import api_base_url, resolve_otel_key
from step23.core.daemon import maybe_spawn_reconciler_daemon
from step23.core.finalize import extract_stop_outcome, finalize_unfinalized_turn
from step23.core.markers import (
    _turn_markers_dir,
    read_active_run_id,
    read_turn_start,
    read_turn_start_exact,
)
from step23.core.otlp import export_spans, resolve_otlp_client_from_hint
from step23.core.paths import entrypoint_script_path
from step23.core.session import (
    _db_meta_is_running,
    _infer_conv_id_from_session,
    resolve_session_meta,
)
from step23.core.state import (
    _endpoint_state_dir,
    _release_spec_lock,
    _same_dir_path,
    _try_acquire_spec_lock,
    daemon_state_dir,
    load_conv_info,
    pid_alive,
    read_json_file,
    set_active_api_base,
    state_root_dir,
    turn_idle_seconds,
    write_json_file_atomic,
)
from step23.core.transcript import (
    collect_pending_posttool_spans,
    extract_prev_turn_steps,
    read_transcript_tail,
    turn_steps_completed,
    turn_steps_waiting_for_user,
)
from step23.core.utils import first_str, sanitize_id
from step23.harnesses import read_harness_conv_summary
from step23.harnesses.gemini.background import flush_hydrated_posttool_backgrounds
from step23.harnesses.gemini.tools import extract_active_agy_bg_tasks


def spawn_turn_watcher(
    state_dir: str,
    raw_session: str,
    session_id: str,
    transcript_path: str,
    endpoint: str,
    api_base: str,
    harness: str,
    harness_pid: int,
    db_path: str = "",
    client_name: str = "",
) -> None:
    turn_dis = os.environ.get("STEP23_DISABLE_TURN_WATCHER", "").strip().lower()
    if turn_dis in ("1", "true", "yes"):
        return
    if turn_dis not in ("0", "false", "no") and os.environ.get("STEP23_DISABLE_BG_WATCHER", "").strip().lower() in (
        "1",
        "true",
        "yes",
    ):
        return
    if not state_dir or not session_id:
        return
    watch_base = _endpoint_state_dir(state_dir, api_base)
    os.makedirs(watch_base, mode=0o700, exist_ok=True)
    spec_path = os.path.join(watch_base, "turn_watch.json")
    resolved_client = resolve_otlp_client_from_hint(
        harness,
        saved_client=client_name,
        paths=(transcript_path, db_path),
    )
    write_json_file_atomic(
        spec_path,
        {
            "raw_session": raw_session,
            "session_id": session_id,
            "state_dir": state_dir,
            "transcript_path": transcript_path,
            "endpoint": endpoint,
            "api_base": api_base,
            "harness": harness,
            "client_name": resolved_client,
            "harness_pid": int(harness_pid or 0),
            "db_path": db_path,
            "started_at": time.time(),
        },
    )
    lock_path = spec_path + ".lock"
    lock_fh = _try_acquire_spec_lock(lock_path)
    if lock_fh is None and os.name != "nt":
        # Watcher already holds the lock and will pick up the refreshed turn_watch.json.
        return
    _release_spec_lock(lock_fh)
    maybe_spawn_reconciler_daemon(api_base, resolve_otel_key(["--api", api_base] if api_base else None))
    try:
        subprocess.Popen(
            [sys.executable or "python3", entrypoint_script_path(), "--watch-turn", spec_path],
            env=os.environ.copy(),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            close_fds=True,
            start_new_session=True,
        )
    except Exception:
        pass


def _wait_for_cursor_queue_drain(state_dir: str) -> bool:
    """Return True if the Cursor hook queue is still active after waiting."""
    cur_qdir = os.path.join(state_dir, "cursor_hook_q")
    wait_q_until = time.time() + 30.0
    q_still_active = False
    while time.time() < wait_q_until:
        has_q_items = False
        try:
            has_q_items = os.path.isdir(cur_qdir) and any(
                f.endswith(".json") for f in os.listdir(cur_qdir)
            )
        except Exception:
            has_q_items = False
        q_lock_busy = False
        q_lock_path = os.path.join(cur_qdir, "drain.lock")
        if os.path.isfile(q_lock_path) and os.name != "nt":
            try:
                import fcntl as _q_fcntl

                with open(q_lock_path, "a+", encoding="utf-8") as q_fh:
                    try:
                        _q_fcntl.flock(q_fh.fileno(), _q_fcntl.LOCK_EX | _q_fcntl.LOCK_NB)
                        _q_fcntl.flock(q_fh.fileno(), _q_fcntl.LOCK_UN)
                    except (BlockingIOError, OSError):
                        q_lock_busy = True
            except Exception:
                q_lock_busy = False
        q_still_active = has_q_items or q_lock_busy
        if not q_still_active:
            break
        time.sleep(0.15)
    return q_still_active


def _hydrate_live_pending_posttools(
    tp: str,
    state_dir: str,
    base_dir_for_conv: str,
    raw_session: str,
    session_id: str,
    active_rid: str,
    endpoint: str,
    api_base: str,
    key: str,
    harness: str,
    client_name: str = "",
) -> None:
    if not tp or not os.path.isfile(tp) or not base_dir_for_conv:
        return
    try:
        span_client = resolve_otlp_client_from_hint(harness, saved_client=client_name, paths=(tp,))
        t_markers = _turn_markers_dir(state_dir)
        pdir_live = os.path.join(t_markers, "pending_posttool")
        bgdir_live = os.path.join(t_markers, "hydrated_posttool_bg")
        now_live = time.time()
        has_ripe_pending = os.path.isdir(pdir_live) and any(
            (now_live - os.path.getmtime(pf)) >= 0.5
            for pf in glob.glob(os.path.join(pdir_live, "*.json"))
        )
        has_hydrated_bg = os.path.isdir(bgdir_live) and bool(
            glob.glob(os.path.join(bgdir_live, "*.json"))
        )
        if not has_ripe_pending and not has_hydrated_bg:
            return
        live_steps = read_transcript_tail(tp)
        safe_live_sess = sanitize_id(raw_session, 100) or "unknown"
        if has_ripe_pending and endpoint:
            live_pt_spans = collect_pending_posttool_spans(
                live_steps, state_dir, session_id, safe_live_sess, active_rid, span_client, ""
            )
            if live_pt_spans:
                export_spans(endpoint, key, session_id, active_rid, live_pt_spans, 2.5, span_client)
        flush_hydrated_posttool_backgrounds(
            state_dir,
            live_steps,
            endpoint,
            api_base,
            key,
            session_id,
            safe_live_sess,
            active_rid,
            base_dir_for_conv,
            harness,
            2.5,
            client_name=span_client,
        )
    except Exception:
        pass


def _transcript_deleted(tp: str) -> bool:
    """Return True when tp points to a conversation transcript whose directory or file was removed."""
    if not tp:
        return False
    exp = os.path.expanduser(tp.strip())
    if not exp or os.path.exists(exp):
        return False
    norm = os.path.normpath(exp).replace("\\", "/")
    if "/brain/" in norm:
        prefix, rest = norm.split("/brain/", 1)
        conv_seg = rest.split("/", 1)[0]
        if conv_seg:
            brain_root = prefix + "/brain"
            conv_dir = os.path.join(brain_root, conv_seg)
            if os.path.isdir(brain_root) and not os.path.exists(conv_dir):
                return True
    parent = os.path.dirname(exp)
    if parent and os.path.isdir(parent):
        return True
    return False


def _conversation_deleted(
    tp: str,
    db_path: str,
    db_meta: dict,
    saw_tp: bool,
    saw_db_row: bool,
    started_at: float,
) -> bool:
    """Detect when a conversation was deleted from both its summary DB and transcript store."""
    if db_meta:
        return False
    exp_tp = os.path.expanduser(tp.strip()) if tp else ""
    if exp_tp and os.path.isfile(exp_tp):
        return False
    if exp_tp:
        if not _transcript_deleted(exp_tp):
            return False
        if saw_tp or saw_db_row:
            return True
        norm = os.path.normpath(exp_tp).replace("\\", "/")
        if "/brain/" in norm:
            # Antigravity brain/<cid> directory existed when hooks fired; its removal is unambiguous.
            return True
        return started_at > 0 and (time.time() - started_at) >= 10.0
    return bool(saw_db_row and db_path and os.path.isfile(os.path.expanduser(db_path.strip())))


def _waiting_idle_max_seconds(max_sec: float) -> float:
    try:
        raw = float(os.environ.get("STEP23_WAITING_IDLE_MAX_SECONDS", "1800"))
    except ValueError:
        raw = 1800.0
    if raw <= 0:
        raw = 1800.0
    return min(max(1.0, raw), max(1.0, max_sec))


def _waiting_for_user_still_pending(
    tp: str,
    state_dir: str,
    phase_obj: dict,
    started_at: float,
    max_wait_sec: float,
) -> bool:
    """Keep waiting_for_user runs live across transient DB IDLE status until answered, deleted, or timed out."""
    if first_str(phase_obj, ("phase",)) != "waiting_for_user":
        return False
    last_act = max(float(phase_obj.get("updated_at") or 0.0), started_at, read_turn_start(state_dir))
    if tp and os.path.isfile(tp):
        try:
            last_act = max(last_act, os.path.getmtime(tp))
        except Exception:
            pass
        try:
            steps = read_transcript_tail(tp)
            turn_steps = extract_prev_turn_steps(steps, read_turn_start(state_dir))
            if turn_steps:
                if turn_steps_completed(turn_steps):
                    return False
                if not turn_steps_waiting_for_user(turn_steps):
                    outcome, _, _ = extract_stop_outcome({}, turn_steps)
                    if outcome != "completed":
                        return False
        except Exception:
            pass
    if last_act > 0 and (time.time() - last_act) >= max_wait_sec:
        return False
    return True


def _bg_task_still_pending(
    tp: str,
    state_dir: str,
    phase_obj: dict,
    db_meta: dict,
    started_at: float,
    max_wait_sec: float,
) -> bool:
    """Keep waiting_bg_task runs live while an untracked background task or not_fully_idle flag is active."""
    if first_str(phase_obj, ("phase",)) != "waiting_bg_task":
        return False
    if isinstance(db_meta, dict) and db_meta.get("killed"):
        return False
    last_act = max(float(phase_obj.get("updated_at") or 0.0), started_at, read_turn_start(state_dir))
    tp_mtime = 0.0
    active_tasks = {}
    has_daemon = False
    if tp and os.path.isfile(tp):
        try:
            tp_mtime = os.path.getmtime(tp)
            last_act = max(last_act, tp_mtime)
        except Exception:
            pass
        try:
            steps = read_transcript_tail(tp)
            active_tasks, has_daemon = extract_active_agy_bg_tasks(steps, transcript_path=tp)
        except Exception:
            active_tasks, has_daemon = {}, False

    newest_log_mtime = 0.0
    for info in active_tasks.values():
        lpath = first_str(info, ("log_path",))
        if lpath and os.path.isfile(lpath):
            try:
                lm = os.path.getmtime(lpath)
                if lm > newest_log_mtime:
                    newest_log_mtime = lm
                if lm > last_act:
                    last_act = lm
            except Exception:
                pass

    now_sec = time.time()
    if last_act > 0 and (now_sec - last_act) >= max_wait_sec:
        return False

    db_has_status = bool(isinstance(db_meta, dict) and db_meta.get("status"))
    db_running = _db_meta_is_running(db_meta, started_at)
    if active_tasks:
        if db_has_status and not db_running:
            # DB explicitly says IDLE + not_fully_idle=0; hold only while the task log is actively writing.
            return bool(newest_log_mtime > tp_mtime and (now_sec - newest_log_mtime) <= 120.0)
        return True
    if isinstance(db_meta, dict) and db_meta.get("not_fully_idle") and not has_daemon:
        return True
    return False


def _db_meta_is_running_for_turn(db_meta: dict, tp: str, state_dir: str, started_at: float = 0.0) -> bool:
    if not _db_meta_is_running(db_meta, started_at):
        return False
    st = str((db_meta or {}).get("status") or "").strip().upper()
    if db_meta.get("not_fully_idle") and st and "RUNNING" not in st and tp and os.path.isfile(tp):
        try:
            steps = read_transcript_tail(tp)
            active_tasks, has_daemon = extract_active_agy_bg_tasks(steps, transcript_path=tp)
            if has_daemon and not active_tasks:
                turn_steps = extract_prev_turn_steps(steps, read_turn_start(state_dir))
                if turn_steps_completed(turn_steps):
                    return False
        except Exception:
            pass
    return True


def watch_turn_loop(spec_path: str) -> int:
    if not spec_path or not os.path.isfile(spec_path):
        return 0
    init_spec = read_json_file(spec_path)
    init_api = first_str(init_spec, ("api_base",)) or api_base_url(first_str(init_spec, ("endpoint",)))
    if init_api:
        set_active_api_base(init_api)
    key = resolve_otel_key(["--api", init_api] if init_api else None)
    if not key:
        return 0
    lock_fh = _try_acquire_spec_lock(spec_path + ".lock")
    if lock_fh is None and os.name != "nt":
        return 0
    try:
        try:
            poll_sec = float(os.environ.get("STEP23_TURN_POLL_SECONDS", "1.0"))
        except ValueError:
            poll_sec = 1.0
        poll_sec = max(0.05, min(poll_sec, 5.0))
        try:
            max_sec = float(os.environ.get("STEP23_TURN_MAX_SECONDS", "3600"))
        except ValueError:
            max_sec = 3600.0
        waiting_max = _waiting_idle_max_seconds(max_sec)

        deadline = time.time() + max(5.0, max_sec)
        saw_tp = False
        saw_db_row = False
        while time.time() < deadline:
            spec = read_json_file(spec_path)
            state_dir = first_str(spec, ("state_dir",))
            if not state_dir or not os.path.isdir(state_dir):
                return 0
            raw_session = first_str(spec, ("raw_session",))
            session_id = first_str(spec, ("session_id",))
            endpoint = first_str(spec, ("endpoint",))
            api_base = first_str(spec, ("api_base",)) or api_base_url(endpoint)
            harness = first_str(spec, ("harness",)) or "gemini"
            tp = first_str(spec, ("transcript_path",))
            db_path = first_str(spec, ("db_path",))
            h_pid = int(spec.get("harness_pid") or 0)
            started_at = float(spec.get("started_at") or 0.0)

            cinfo = load_conv_info(raw_session, api_base=api_base) if raw_session and raw_session != "unknown" else {}
            cinfo_rid = first_str(cinfo, ("run_id",))
            base_dir_for_conv = (
                daemon_state_dir(f"{harness}-agent-{sanitize_id(raw_session, 100)}")
                if raw_session and raw_session != "unknown"
                else ""
            )
            is_fg_state = bool(base_dir_for_conv and _same_dir_path(state_dir, base_dir_for_conv))
            active_rid = read_active_run_id(state_dir, api_base=api_base)
            if not active_rid and is_fg_state and cinfo.get("finalized") is False:
                active_rid = cinfo_rid

            already_finalized = bool(active_rid and cinfo_rid == active_rid and cinfo.get("finalized") is True)
            if not active_rid or already_finalized:
                if (time.time() - started_at) >= max(2.5, poll_sec * 3):
                    return 0
                time.sleep(poll_sec)
                continue

            span_client = resolve_otlp_client_from_hint(
                harness,
                saved_client=first_str(spec, ("client_name",)) or first_str(cinfo, ("client_name",)),
                paths=(tp, db_path),
            )
            _hydrate_live_pending_posttools(
                tp,
                state_dir,
                base_dir_for_conv,
                raw_session,
                session_id,
                active_rid,
                endpoint,
                api_base,
                key,
                harness,
                client_name=span_client,
            )

            should_finalize = False
            finalize_payload = {}
            s_meta = resolve_session_meta(raw_session, transcript_path=tp, existing_conv_info=cinfo, harness=harness)
            db_meta = read_harness_conv_summary(raw_session, harness=harness, transcript_path=tp, explicit_db=db_path)
            phase_obj = read_json_file(os.path.join(state_dir, "turn_phase.json"))
            phase = first_str(phase_obj, ("phase",))
            if tp and os.path.isfile(os.path.expanduser(tp.strip())):
                saw_tp = True
            if db_meta:
                saw_db_row = True

            if db_meta.get("killed"):
                s_meta.update(db_meta)
                s_meta["killed"] = True
                should_finalize = True
            elif _conversation_deleted(tp, db_path, db_meta, saw_tp, saw_db_row, started_at):
                time.sleep(min(0.5, poll_sec * 2))
                cinfo2 = load_conv_info(raw_session, api_base=api_base) if raw_session and raw_session != "unknown" else {}
                cinfo2_rid = first_str(cinfo2, ("run_id",))
                active_rid2 = read_active_run_id(state_dir, api_base=api_base) or (
                    cinfo2_rid if (is_fg_state and cinfo2.get("finalized") is False) else ""
                )
                fin2 = bool(active_rid2 and cinfo2_rid == active_rid2 and cinfo2.get("finalized") is True)
                db_meta2 = read_harness_conv_summary(raw_session, harness=harness, transcript_path=tp, explicit_db=db_path)
                if active_rid2 and not fin2 and _conversation_deleted(tp, db_path, db_meta2, saw_tp, saw_db_row, started_at):
                    active_rid = active_rid2
                    finalize_payload = {"status": "USER_CANCELED", "reason": "Conversation deleted"}
                    should_finalize = True
            elif db_meta.get("status") and not _db_meta_is_running_for_turn(db_meta, tp, state_dir, started_at):
                if _waiting_for_user_still_pending(tp, state_dir, phase_obj, started_at, waiting_max) or _bg_task_still_pending(
                    tp, state_dir, phase_obj, db_meta, started_at, waiting_max
                ):
                    time.sleep(poll_sec)
                    continue
                if (time.time() - started_at) >= min(0.8, poll_sec * 2):
                    time.sleep(min(0.5, poll_sec * 2))
                    cinfo2 = load_conv_info(raw_session, api_base=api_base) if raw_session and raw_session != "unknown" else {}
                    cinfo2_rid = first_str(cinfo2, ("run_id",))
                    active_rid2 = read_active_run_id(state_dir, api_base=api_base) or (
                        cinfo2_rid if (is_fg_state and cinfo2.get("finalized") is False) else ""
                    )
                    fin2 = bool(active_rid2 and cinfo2_rid == active_rid2 and cinfo2.get("finalized") is True)
                    db_meta2 = read_harness_conv_summary(raw_session, harness=harness, transcript_path=tp, explicit_db=db_path)
                    phase_obj2 = read_json_file(os.path.join(state_dir, "turn_phase.json"))
                    if active_rid2 and not fin2 and not _db_meta_is_running_for_turn(db_meta2, tp, state_dir, started_at):
                        if _waiting_for_user_still_pending(
                            tp, state_dir, phase_obj2, started_at, waiting_max
                        ) or _bg_task_still_pending(tp, state_dir, phase_obj2, db_meta2, started_at, waiting_max):
                            time.sleep(poll_sec)
                            continue
                        active_rid = active_rid2
                        s_meta.update(db_meta2)
                        if db_meta2.get("killed"):
                            s_meta["killed"] = True
                        elif first_str(phase_obj2, ("phase",)) == "waiting_for_user":
                            finalize_payload = {"status": "INACTIVE_TIMEOUT", "reason": "Inactive timeout"}
                        should_finalize = True
            elif h_pid > 1 and not pid_alive(h_pid):
                if harness == "cursor" and _wait_for_cursor_queue_drain(state_dir):
                    time.sleep(poll_sec)
                    continue
                time.sleep(min(0.3, poll_sec))
                cinfo2 = load_conv_info(raw_session, api_base=api_base) if raw_session and raw_session != "unknown" else {}
                cinfo2_rid = first_str(cinfo2, ("run_id",))
                active_rid2 = read_active_run_id(state_dir, api_base=api_base) or (
                    cinfo2_rid if (is_fg_state and cinfo2.get("finalized") is False) else ""
                )
                fin2 = bool(active_rid2 and cinfo2_rid == active_rid2 and cinfo2.get("finalized") is True)
                if active_rid2 and not fin2:
                    active_rid = active_rid2
                    should_finalize = True
            elif not db_meta.get("status"):
                if phase not in ("in_tool", "waiting_for_user", "waiting_bg_task"):
                    last_act = max(float(phase_obj.get("updated_at") or 0.0), started_at, read_turn_start(state_dir))
                    if tp and os.path.isfile(tp):
                        try:
                            last_act = max(last_act, os.path.getmtime(tp))
                        except Exception:
                            pass
                    if last_act > 0 and (time.time() - last_act) >= max(5.0, turn_idle_seconds(harness, h_pid)):
                        should_finalize = True
                elif phase == "waiting_for_user" and not _waiting_for_user_still_pending(tp, state_dir, phase_obj, started_at, waiting_max):
                    finalize_payload = {"status": "INACTIVE_TIMEOUT", "reason": "Inactive timeout"}
                    should_finalize = True
                elif phase == "waiting_bg_task" and not _bg_task_still_pending(tp, state_dir, phase_obj, db_meta, started_at, waiting_max):
                    should_finalize = True

            if should_finalize and active_rid:
                steps = read_transcript_tail(tp) if tp else []
                prev_turn_steps = extract_prev_turn_steps(steps, read_turn_start(state_dir))
                if finalize_payload.get("status") == "INACTIVE_TIMEOUT" and (
                    turn_steps_completed(prev_turn_steps) or extract_stop_outcome({}, prev_turn_steps)[0] != "completed"
                ):
                    finalize_payload = {}
                finalize_unfinalized_turn(
                    endpoint,
                    api_base,
                    key,
                    session_id,
                    raw_session if is_fg_state else "",
                    state_dir,
                    active_rid,
                    prev_turn_steps,
                    finalize_payload,
                    harness,
                    3.0,
                    has_transcript=bool(tp and os.path.isfile(tp)),
                    session_meta=s_meta,
                    client_name=span_client,
                )
                if not is_fg_state and base_dir_for_conv:
                    try:
                        wf = os.path.join(base_dir_for_conv, "active_wakeup.json")
                        if first_str(read_json_file(wf), ("session_id",)) == session_id:
                            os.remove(wf)
                    except Exception:
                        pass
                return 0

            time.sleep(poll_sec)

        # Max watcher lifetime reached: finalize if the step is still orphaned and not actively running in DB.
        spec = read_json_file(spec_path)
        state_dir = first_str(spec, ("state_dir",))
        raw_session = first_str(spec, ("raw_session",))
        session_id = first_str(spec, ("session_id",))
        endpoint = first_str(spec, ("endpoint",))
        api_base = first_str(spec, ("api_base",)) or api_base_url(endpoint)
        harness = first_str(spec, ("harness",)) or "gemini"
        tp = first_str(spec, ("transcript_path",))
        db_path = first_str(spec, ("db_path",))
        started_at = float(spec.get("started_at") or 0.0)
        active_rid = read_active_run_id(state_dir, api_base=api_base) if state_dir else ""
        if active_rid:
            db_meta = read_harness_conv_summary(raw_session, harness=harness, transcript_path=tp, explicit_db=db_path)
            if not _db_meta_is_running_for_turn(db_meta, tp, state_dir, started_at):
                cinfo = load_conv_info(raw_session, api_base=api_base) if raw_session and raw_session != "unknown" else {}
                base_dir_for_conv = (
                    daemon_state_dir(f"{harness}-agent-{sanitize_id(raw_session, 100)}")
                    if raw_session and raw_session != "unknown"
                    else ""
                )
                is_fg_state = bool(base_dir_for_conv and _same_dir_path(state_dir, base_dir_for_conv))
                s_meta = resolve_session_meta(raw_session, transcript_path=tp, existing_conv_info=cinfo, harness=harness)
                steps = read_transcript_tail(tp) if tp else []
                prev_turn_steps = extract_prev_turn_steps(steps, read_turn_start(state_dir))
                end_payload = {}
                if _conversation_deleted(tp, db_path, db_meta, saw_tp, saw_db_row, started_at):
                    end_payload = {"status": "USER_CANCELED", "reason": "Conversation deleted"}
                elif not turn_steps_completed(prev_turn_steps) and extract_stop_outcome({}, prev_turn_steps)[0] == "completed":
                    end_payload = {"status": "INACTIVE_TIMEOUT", "reason": "Inactive timeout"}
                end_client = resolve_otlp_client_from_hint(
                    harness,
                    saved_client=first_str(spec, ("client_name",)) or first_str(cinfo, ("client_name",)),
                    paths=(tp, db_path, str(s_meta.get("db_path") or "")),
                )
                finalize_unfinalized_turn(
                    endpoint,
                    api_base,
                    key,
                    session_id,
                    raw_session if is_fg_state else "",
                    state_dir,
                    active_rid,
                    prev_turn_steps,
                    end_payload,
                    harness,
                    3.0,
                    has_transcript=bool(tp and os.path.isfile(tp)),
                    session_meta=s_meta,
                    client_name=end_client,
                )
        return 0
    finally:
        _release_spec_lock(lock_fh)


def sweep_idle_conversations(
    current_raw_session: str,
    endpoint: str,
    api_base: str,
    key: str,
    default_harness: str,
    timeout: float,
) -> None:
    """Sweeps unfinalized conv_info and wakeup records from other conversations whose agent has gone IDLE or exited."""
    if not api_base or not key:
        return
    try:
        max_sec = float(os.environ.get("STEP23_TURN_MAX_SECONDS", "3600"))
    except ValueError:
        max_sec = 3600.0
    uid = os.getuid() if hasattr(os, "getuid") else 0
    pattern = os.path.join(state_root_dir(), f"s23-{uid}-conv-*.json")
    now = time.time()
    norm_api = api_base.strip().rstrip("/")
    for path in glob.glob(pattern):
        try:
            data = read_json_file(path)
            if not isinstance(data, dict):
                continue
            saved_api = str(data.get("api_base") or "").strip().rstrip("/")
            if saved_api and saved_api != norm_api:
                continue
            sess_id = first_str(data, ("session_id",))
            if not sess_id:
                continue
            conv_id = first_str(data, ("conversation_id",)) or _infer_conv_id_from_session(sess_id)
            if not conv_id or conv_id == current_raw_session:
                continue
            st_dir = daemon_state_dir(sess_id)
            wakeup_path = os.path.join(st_dir, "active_wakeup.json")
            w_info = read_json_file(wakeup_path) if os.path.isfile(wakeup_path) else {}
            w_sess = first_str(w_info, ("session_id",))
            w_dir = first_str(w_info, ("state_dir",)) or (daemon_state_dir(w_sess) if w_sess else "")
            w_rid = read_active_run_id(w_dir, api_base=api_base) if w_dir else ""

            fg_unfinalized = data.get("finalized") is False and bool(first_str(data, ("run_id",)))
            if not fg_unfinalized and not w_rid:
                continue

            upd = float(data.get("updated_at") or 0.0)
            if upd > 0 and (now - upd) < 2.0 and not w_rid:
                continue
            tp = first_str(data, ("transcript_path",))
            if not tp:
                for root_name in ("antigravity", "antigravity-cli", "antigravity-ide"):
                    cand_tp = os.path.expanduser(f"~/.gemini/{root_name}/brain/{conv_id}/.system_generated/logs/transcript.jsonl")
                    if os.path.isfile(cand_tp):
                        tp = cand_tp
                        break
            conv_harness = first_str(data, ("harness",)) or default_harness
            db_meta = read_harness_conv_summary(conv_id, harness=conv_harness, transcript_path=tp)
            h_pid = int(data.get("harness_pid") or 0)

            waiting_max = _waiting_idle_max_seconds(max_sec)

            def _target_dead_reason(target_dir: str, fallback_ts: float) -> str:
                if db_meta.get("killed"):
                    return "idle"
                if _conversation_deleted(tp, "", db_meta, False, False, fallback_ts):
                    return "deleted"
                phase_obj = read_json_file(os.path.join(target_dir, "turn_phase.json"))
                phase = first_str(phase_obj, ("phase",))
                if db_meta.get("status") and not _db_meta_is_running_for_turn(db_meta, tp, target_dir, fallback_ts):
                    if _waiting_for_user_still_pending(tp, target_dir, phase_obj, fallback_ts, waiting_max) or _bg_task_still_pending(
                        tp, target_dir, phase_obj, db_meta, fallback_ts, waiting_max
                    ):
                        return ""
                    if phase == "waiting_for_user":
                        return "timeout"
                    return "idle"
                if h_pid > 1 and not pid_alive(h_pid):
                    return "idle"
                if not db_meta.get("status"):
                    last_act = max(
                        float(phase_obj.get("updated_at") or 0.0),
                        fallback_ts,
                        read_turn_start_exact(target_dir),
                    )
                    if tp and os.path.isfile(tp):
                        try:
                            last_act = max(last_act, os.path.getmtime(tp))
                        except Exception:
                            pass
                    if phase not in ("in_tool", "waiting_for_user", "waiting_bg_task") and last_act > 0 and (now - last_act) >= max(5.0, turn_idle_seconds(conv_harness, h_pid)):
                        return "idle"
                    if phase == "waiting_for_user" and not _waiting_for_user_still_pending(tp, target_dir, phase_obj, fallback_ts, waiting_max):
                        return "timeout"
                    if phase == "waiting_bg_task" and not _bg_task_still_pending(tp, target_dir, phase_obj, db_meta, fallback_ts, waiting_max):
                        return "idle"
                    if phase != "waiting_bg_task" and last_act > 0 and (now - last_act) >= max(30.0, max_sec):
                        return "timeout"
                return ""

            def _payload_for_reason(reason: str, turn_steps: list) -> dict:
                if reason == "deleted":
                    return {"status": "USER_CANCELED", "reason": "Conversation deleted"}
                if reason == "timeout" and not turn_steps_completed(turn_steps) and extract_stop_outcome({}, turn_steps)[0] == "completed":
                    return {"status": "INACTIVE_TIMEOUT", "reason": "Inactive timeout"}
                return {}

            s_meta = None
            steps = None

            conv_client = resolve_otlp_client_from_hint(
                conv_harness,
                saved_client=first_str(data, ("client_name",)),
                paths=(tp, str(db_meta.get("db_path") or "") if isinstance(db_meta, dict) else ""),
            )
            w_reason = _target_dead_reason(w_dir, float(w_info.get("started_at") or upd)) if (w_rid and w_dir) else ""
            if w_reason:
                s_meta = resolve_session_meta(conv_id, transcript_path=tp, existing_conv_info=data, harness=conv_harness)
                if db_meta:
                    s_meta.update(db_meta)
                steps = read_transcript_tail(tp) if tp else []
                w_turn_steps = extract_prev_turn_steps(steps, read_turn_start(w_dir))
                finalize_unfinalized_turn(
                    endpoint,
                    api_base,
                    key,
                    w_sess,
                    "",
                    w_dir,
                    w_rid,
                    w_turn_steps,
                    _payload_for_reason(w_reason, w_turn_steps),
                    conv_harness,
                    min(timeout, 1.5),
                    has_transcript=bool(tp and os.path.isfile(tp)),
                    session_meta=s_meta,
                    client_name=conv_client,
                )
                try:
                    os.remove(wakeup_path)
                except Exception:
                    pass

            fg_reason = _target_dead_reason(st_dir, upd) if fg_unfinalized else ""
            if fg_reason:
                rid = first_str(data, ("run_id",))
                if s_meta is None:
                    s_meta = resolve_session_meta(conv_id, transcript_path=tp, existing_conv_info=data, harness=conv_harness)
                    if db_meta:
                        s_meta.update(db_meta)
                if steps is None:
                    steps = read_transcript_tail(tp) if tp else []
                prev_turn_steps = extract_prev_turn_steps(steps, read_turn_start(st_dir))
                finalize_unfinalized_turn(
                    endpoint,
                    api_base,
                    key,
                    sess_id,
                    conv_id,
                    st_dir,
                    rid,
                    prev_turn_steps,
                    _payload_for_reason(fg_reason, prev_turn_steps),
                    conv_harness,
                    min(timeout, 1.5),
                    has_transcript=bool(tp and os.path.isfile(tp)),
                    session_meta=s_meta,
                    client_name=conv_client,
                )
        except Exception:
            continue


__all__ = [
    "finalize_unfinalized_turn",
    "spawn_turn_watcher",
    "sweep_idle_conversations",
    "watch_turn_loop",
]
