"""Generic subagent lifecycle hooks (subagentStart/Stop), child conversation binding, and parent background reconciler."""

import glob
import hashlib
import os
import re
import time

from step23.core.auth import api_base_url, resolve_otel_key
from step23.core.daemon import read_daemon_run_id, stop_daemon
from step23.core.markers import (
    clear_active_run_id,
    mark_turn_prompt_sent,
    read_last_run_id,
    save_active_run_id,
    save_last_run_id,
)
from step23.core.otlp import export_spans, flush_otel_batch, otel_batch_dir, resolve_otlp_client_from_hint
from step23.core.prompts import clean_user_prompt
from step23.core.session import resolve_session_meta
from step23.core.spans import build_spans, finalize_from_hook
from step23.core.state import (
    daemon_state_dir,
    load_conv_info,
    read_json_file,
    save_conv_info,
    set_active_api_base,
    state_root_dir,
    write_json_file_atomic,
)
from step23.core.transcript import read_transcript_tail
from step23.core.utils import first_str, sanitize_id
from step23.core.watcher import finalize_unfinalized_turn
from step23.harnesses.claude.agents import reconcile_claude_agent_spec
from step23.harnesses.gemini.background import reconcile_bg_task_spec, reconcile_subagent_spec


def _pending_subagent_dir() -> str:
    uid = os.getuid() if hasattr(os, "getuid") else 0
    return os.path.join(state_root_dir(), f"s23-{uid}-pending-subs")


def _norm_prompt_for_match(text: str) -> str:
    return re.sub(r"\s+", " ", clean_user_prompt(text or "")).strip().lower()


def resolve_child_subagent_binding(
    raw_conv: str,
    payload: dict,
    api_base: str,
    harness: str,
    child_state_dir: str,
) -> dict:
    """Binds a child subagent conversation (such as Cursor computerUse) onto the
    background run pre-created by the parent's subagentStart hook so tool calls
    and CDP frames land on one step and finalize cleanly on subagentStop."""
    if not raw_conv or raw_conv == "unknown":
        return {}
    existing = load_conv_info(raw_conv, api_base=api_base)
    if existing.get("registered_subagent") and existing.get("finalized") is False and first_str(existing, ("run_id",)):
        return existing

    pdir = _pending_subagent_dir()
    if not os.path.isdir(pdir):
        return {}
    now = time.time()
    norm_api = (api_base or "").strip().rstrip("/")
    child_prompt = _norm_prompt_for_match(
        first_str(payload or {}, ("prompt", "user_prompt", "userPrompt", "lastUserInput", "last_user_input", "input", "task"))
    )
    unclaimed = []
    matched_entry = None
    matched_path = ""

    for path in sorted(glob.glob(os.path.join(pdir, "*.json"))):
        entry = read_json_file(path)
        if not entry:
            continue
        started_at = float(entry.get("started_at") or 0.0)
        if started_at <= 0 or (now - started_at) > 600.0:
            try:
                os.remove(path)
            except Exception:
                pass
            continue
        if norm_api and str(entry.get("api_base") or "").strip().rstrip("/") not in ("", norm_api):
            continue
        if harness and first_str(entry, ("harness",)) not in ("", harness):
            continue
        if first_str(entry, ("parent_conv",)) == raw_conv:
            continue
        claimed = first_str(entry, ("claimed_conv",))
        if claimed == raw_conv:
            matched_entry = entry
            matched_path = path
            break
        if claimed:
            continue
        if (now - started_at) > 45.0:
            continue
        unclaimed.append((started_at, path, entry))
        p_norm = str(entry.get("prompt_norm") or "").strip()
        if child_prompt and p_norm and (child_prompt == p_norm or p_norm.endswith(child_prompt) or child_prompt.endswith(p_norm)):
            matched_entry = entry
            matched_path = path

    if matched_entry is None and len(unclaimed) == 1:
        started_at, cand_path, cand_entry = unclaimed[0]
        cand_p_norm = str(cand_entry.get("prompt_norm") or "").strip()
        if (now - started_at) <= 15.0 and (not child_prompt or not cand_p_norm):
            matched_entry = cand_entry
            matched_path = cand_path

    if matched_entry is None:
        return {}

    sub_run_id = first_str(matched_entry, ("sub_run_id",))
    sub_session_id = first_str(matched_entry, ("sub_session_id",))
    parent_run_id = first_str(matched_entry, ("parent_run_id",))
    agent_name = first_str(matched_entry, ("agent_name",))
    has_real_prompt = bool(first_str(matched_entry, ("raw_prompt",)))
    if not sub_run_id or not sub_session_id:
        return {}

    matched_entry["claimed_conv"] = raw_conv
    matched_entry["child_state_dir"] = child_state_dir
    if matched_path:
        write_json_file_atomic(matched_path, matched_entry)

    spec_path = first_str(matched_entry, ("spec_path",))
    if spec_path and os.path.isfile(spec_path):
        spec = read_json_file(spec_path)
        if spec:
            spec["claimed_conv"] = raw_conv
            spec["child_state_dir"] = child_state_dir
            write_json_file_atomic(spec_path, spec)

    sub_state_dir = daemon_state_dir(sub_session_id)
    for target_dir in (sub_state_dir, child_state_dir):
        if target_dir:
            save_last_run_id(target_dir, sub_run_id, api_base=api_base)
            save_active_run_id(target_dir, sub_run_id, api_base=api_base)
            if has_real_prompt:
                mark_turn_prompt_sent(target_dir, first_str(matched_entry, ("raw_prompt",)))

    binding = {
        "run_id": sub_run_id,
        "session_id": sub_session_id,
        "previous_run_id": parent_run_id,
        "is_background": True,
        "registered_subagent": True,
        "background_kind": "subagent",
        "agent_name": agent_name,
        "prompt_sent": has_real_prompt,
        "finalized": False,
    }
    save_conv_info(raw_conv, binding, api_base=api_base)
    return binding


def finalize_open_subagent_hooks(
    parent_state_dir: str,
    endpoint: str,
    api_base: str,
    key: str,
    harness: str,
    timeout: float,
    payload: dict = None,
    client_name: str = "",
) -> None:
    """Finalizes any subagentStart hooks under parent_state_dir that never received subagentStop."""
    if not parent_state_dir or not api_base or not key:
        return
    folder = os.path.join(parent_state_dir, "subagent_hooks")
    if not os.path.isdir(folder):
        return
    for spec_path in sorted(glob.glob(os.path.join(folder, "*.json"))):
        try:
            spec = read_json_file(spec_path)
            if not spec or spec.get("finalized"):
                continue
            sub_run_id = first_str(spec, ("sub_run_id",))
            sub_session_id = first_str(spec, ("sub_session_id",))
            if not sub_run_id:
                continue
            sub_state_dir = daemon_state_dir(sub_session_id) if sub_session_id else ""
            child_state_dir = first_str(spec, ("child_state_dir",))
            for d in (sub_state_dir, child_state_dir):
                if d:
                    if endpoint and os.path.isdir(otel_batch_dir(d)):
                        try:
                            flush_otel_batch(d, endpoint, key, min(timeout, 2.0), run_id=sub_run_id)
                        except Exception:
                            pass
                    try:
                        stop_daemon(api_base, d, session_id=sub_session_id)
                    except Exception:
                        pass
                    clear_active_run_id(d)
            claimed_conv = first_str(spec, ("claimed_conv",))
            s_meta = resolve_session_meta(claimed_conv or "", payload=payload or {})
            if first_str(spec, ("agent_name",)) and not s_meta.get("agent_name"):
                s_meta["agent_name"] = first_str(spec, ("agent_name",))
            finalize_unfinalized_turn(
                endpoint,
                api_base,
                key,
                sub_session_id or "",
                claimed_conv or "",
                sub_state_dir or child_state_dir,
                sub_run_id,
                [],
                payload or {},
                harness,
                min(timeout, 2.0),
                has_transcript=False,
                session_meta=s_meta,
                client_name=first_str(spec, ("client_name",)) or client_name,
            )
            pending_path = first_str(spec, ("pending_path",))
            if pending_path and os.path.isfile(pending_path):
                try:
                    os.remove(pending_path)
                except Exception:
                    pass
            spec["finalized"] = True
            spec["finalized_at"] = time.time()
            write_json_file_atomic(spec_path, spec)
        except Exception:
            continue


def handle_subagent_lifecycle_event(
    payload: dict,
    ev_lower: str,
    endpoint: str,
    api_base: str,
    key: str,
    parent_session_id: str,
    raw_session: str,
    parent_state_dir: str,
    harness: str,
    timeout: float,
    client_name: str = "",
) -> bool:
    """Handles subagentStart and subagentStop hooks (Cursor, Claude Code) as linked background steps."""
    if ev_lower not in ("subagentstart", "subagentstop"):
        return False
    sub_id = first_str(
        payload,
        ("subagent_id", "subagentId", "agent_id", "agentId", "task_id", "taskId", "tool_use_id", "toolUseId", "id"),
    )
    raw_p = clean_user_prompt(
        first_str(payload, ("prompt", "task", "description", "input", "subagent_prompt", "subagentPrompt"))
    )
    sub_type = first_str(payload, ("subagent_type", "subagentType", "agent_type", "agentType", "role", "name"))
    if not sub_id:
        sub_id = hashlib.sha256(((raw_p or sub_type) or str(time.time_ns())).encode("utf-8")).hexdigest()[:12]
    safe_sub = sanitize_id(sub_id, 48) or "subagent"
    spec_path = os.path.join(parent_state_dir, "subagent_hooks", f"{safe_sub}.json")
    parent_run_id = read_daemon_run_id(parent_state_dir) or read_last_run_id(parent_state_dir, api_base=api_base)
    if not parent_run_id:
        parent_run_id = first_str(load_conv_info(raw_session, api_base=api_base), ("run_id",))

    spec = read_json_file(spec_path)
    sub_session_id = first_str(spec, ("sub_session_id",)) or sanitize_id(f"{parent_session_id}-sub-{safe_sub}", 128)
    sub_run_id = first_str(spec, ("sub_run_id",))
    sub_meta = resolve_session_meta(raw_session, payload=payload, harness=harness)
    if sub_type:
        sub_meta["agent_name"] = sub_type
    span_client = resolve_otlp_client_from_hint(
        harness,
        saved_client=client_name or first_str(spec, ("client_name",)),
        paths=(
            first_str(payload, ("agent_transcript_path", "agentTranscriptPath", "subagent_transcript_path")),
            str(sub_meta.get("db_path") or ""),
        ),
        payload=payload,
    )

    if ev_lower == "subagentstart":
        spans = build_spans(payload, "subagentStart", sub_session_id, sanitize_id(raw_session, 100), sub_run_id, span_client)
        exported = export_spans(
            endpoint,
            key,
            sub_session_id,
            sub_run_id,
            spans,
            timeout,
            span_client,
            previous_run_id=parent_run_id,
            is_background=True,
            background_kind="subagent",
            session_meta=sub_meta,
        )
        if exported:
            sub_run_id = exported
        if sub_run_id:
            now_ts = time.time()
            sub_state_dir = daemon_state_dir(sub_session_id)
            save_last_run_id(sub_state_dir, sub_run_id, api_base=api_base)
            save_active_run_id(sub_state_dir, sub_run_id, api_base=api_base)
            if raw_p:
                mark_turn_prompt_sent(sub_state_dir, raw_p)
            pending_hash = hashlib.sha256(f"{raw_session}:{safe_sub}:{sub_run_id}".encode("utf-8")).hexdigest()[:12]
            pending_path = os.path.join(_pending_subagent_dir(), f"{safe_sub}-{pending_hash}.json")
            write_json_file_atomic(
                pending_path,
                {
                    "sub_id": sub_id,
                    "spec_path": spec_path,
                    "sub_session_id": sub_session_id,
                    "sub_run_id": sub_run_id,
                    "parent_run_id": parent_run_id,
                    "parent_conv": raw_session,
                    "api_base": api_base,
                    "harness": harness,
                    "client_name": span_client,
                    "agent_name": sub_type,
                    "raw_prompt": raw_p,
                    "prompt_norm": _norm_prompt_for_match(raw_p),
                    "started_at": now_ts,
                    "claimed_conv": "",
                },
            )
            write_json_file_atomic(
                spec_path,
                {
                    "sub_id": sub_id,
                    "sub_session_id": sub_session_id,
                    "sub_run_id": sub_run_id,
                    "parent_run_id": parent_run_id,
                    "client_name": span_client,
                    "agent_name": sub_type,
                    "pending_path": pending_path,
                    "started_at": now_ts,
                },
            )
        return True

    # subagentstop
    if not sub_run_id:
        start_spans = build_spans(payload, "subagentStart", sub_session_id, sanitize_id(raw_session, 100), "", span_client)
        sub_run_id = export_spans(
            endpoint,
            key,
            sub_session_id,
            "",
            start_spans,
            timeout,
            span_client,
            previous_run_id=parent_run_id,
            is_background=True,
            background_kind="subagent",
            session_meta=sub_meta,
        )
    sub_state_dir = daemon_state_dir(sub_session_id)
    child_state_dir = first_str(spec, ("child_state_dir",))
    if child_state_dir and child_state_dir != sub_state_dir and os.path.isdir(otel_batch_dir(child_state_dir)):
        try:
            flush_otel_batch(child_state_dir, endpoint, key, min(timeout, 2.0), run_id=sub_run_id)
        except Exception:
            pass
    stop_spans = build_spans(payload, "subagentStop", sub_session_id, sanitize_id(raw_session, 100), sub_run_id, span_client)
    if stop_spans:
        exported = export_spans(
            endpoint,
            key,
            sub_session_id,
            sub_run_id,
            stop_spans,
            timeout,
            span_client,
            previous_run_id=parent_run_id,
            is_background=True,
            background_kind="subagent",
            session_meta=sub_meta,
            state_dir=sub_state_dir,
        )
    elif sub_state_dir and os.path.isdir(otel_batch_dir(sub_state_dir)):
        exported = flush_otel_batch(sub_state_dir, endpoint, key, timeout, run_id=sub_run_id)
    else:
        exported = ""
    if exported:
        sub_run_id = exported
    for d in (sub_state_dir, child_state_dir):
        if d:
            try:
                stop_daemon(api_base, d, session_id=sub_session_id)
            except Exception:
                pass
            clear_active_run_id(d)
    claimed_conv = first_str(spec, ("claimed_conv",))
    if sub_run_id:
        sub_tp = first_str(payload, ("agent_transcript_path", "agentTranscriptPath", "subagent_transcript_path"))
        sub_steps = read_transcript_tail(sub_tp) if sub_tp else []
        finalize_from_hook(api_base, key, sub_run_id, payload, sub_steps, timeout, session_meta=sub_meta)
        if claimed_conv:
            save_conv_info(claimed_conv, {"run_id": sub_run_id, "finalized": True, "prompt_sent": False}, api_base=api_base)
        spec["sub_run_id"] = sub_run_id
        spec["finalized"] = True
        write_json_file_atomic(spec_path, spec)
    pending_path = first_str(spec, ("pending_path",))
    if pending_path and os.path.isfile(pending_path):
        try:
            os.remove(pending_path)
        except Exception:
            pass
    return True


def reconcile_parent_background_tasks(state_dir: str, key: str, steps: list) -> dict:
    """Syncs any pending bg_tasks and bg_subagents for this conversation and returns sender->run_id map."""
    sender_runs = {}
    if not state_dir or not key:
        return sender_runs
    for subdir, fn, sender_key in (
        ("bg_tasks", reconcile_bg_task_spec, "task_id"),
        ("bg_subagents", reconcile_subagent_spec, "sub_conv"),
        ("claude_agents", reconcile_claude_agent_spec, "agent_id"),
    ):
        folder = os.path.join(state_dir, subdir)
        if not os.path.isdir(folder):
            continue
        for path in sorted(glob.glob(os.path.join(folder, "*.json"))):
            spec = read_json_file(path)
            s_id = first_str(spec, (sender_key,))
            r_id = first_str(spec, ("bg_run_id", "sub_run_id"))
            if s_id and r_id:
                sender_runs[s_id] = r_id
            if not spec.get("finalized"):
                try:
                    fn(path, key, parent_steps=steps, force_finalize=False)
                except Exception:
                    pass
    return sender_runs


def watch_bg_loop(mode: str, spec_path: str) -> int:
    if not spec_path or not os.path.isfile(spec_path):
        return 0
    init_spec = read_json_file(spec_path)
    init_api = first_str(init_spec, ("api_base",)) or api_base_url(first_str(init_spec, ("endpoint",)))
    if init_api:
        set_active_api_base(init_api)
    key = resolve_otel_key(["--api", init_api] if init_api else None)
    if not key:
        return 0
    try:
        max_sec = float(os.environ.get("STEP23_BG_MAX_SECONDS", "1800"))
    except ValueError:
        max_sec = 1800.0
    try:
        poll_sec = float(os.environ.get("STEP23_BG_POLL_SECONDS", "0.25"))
    except ValueError:
        poll_sec = 0.25
    poll_sec = max(0.05, min(poll_sec, 5.0))
    deadline = time.time() + max(5.0, max_sec)
    reconciler = reconcile_bg_task_spec if mode == "--watch-bg-task" else reconcile_subagent_spec
    while time.time() < deadline:
        try:
            if reconciler(spec_path, key, parent_steps=None, force_finalize=False):
                return 0
        except Exception:
            pass
        time.sleep(poll_sec)
    try:
        reconciler(spec_path, key, parent_steps=None, force_finalize=True)
    except Exception:
        pass
    return 0
