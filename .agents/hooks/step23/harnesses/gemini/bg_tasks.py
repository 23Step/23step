"""Antigravity & Claude/Codex background command task tracking and reconciliation."""

import glob
import os
import re
import time

from step23.core.auth import api_base_url
from step23.core.cdp import resolve_tool_cdp_url
from step23.core.daemon import ensure_daemon, stop_daemon
from step23.core.markers import (
    _turn_markers_dir,
    mark_turn_prompt_sent,
    read_last_run_id,
    save_last_run_id,
)
from step23.core.otlp import export_spans, make_span, resolve_otlp_client_from_hint
from step23.core.prompts import clean_user_prompt
from step23.core.spans import finalize_run
from step23.core.state import (
    _acquire_spec_lock,
    _release_spec_lock,
    daemon_state_dir,
    load_conv_info,
    read_json_file,
    save_conv_info,
    spawn_detached_watcher,
    write_json_file_atomic,
)
from step23.core.transcript import (
    extract_post_tool_result_str,
    extract_tool_info,
    read_transcript_tail,
)
from step23.core.utils import (
    first_str,
    normalize_arg_map,
    parse_iso_ns,
    parse_tool_args_dict,
    sanitize_id,
    uri_to_local_path,
)
from step23.harnesses.claude.tasks import _task_notes_in_step, read_task_output_tail, task_note_text
from step23.harnesses.gemini.mentions import parse_system_messages
from step23.harnesses.gemini.tools import (
    _ANTIGRAVITY_BG_TASK_RE,
    _BG_CAPABLE_TOOLS,
    _VALID_SUBAGENT_CONV_RE,
)
from step23.harnesses.gemini.workflows import _parse_created_subagent_meta, _sync_workflow_child_agents_from_spec


def _find_wakeup_message_for_sender(steps: list, target_sender: str, tool_use_id: str = "", since_ns: int = 0) -> dict:
    if not steps or not target_sender:
        return {}
    for st in reversed(steps):
        if st.get("type") != "SYSTEM_MESSAGE":
            for note in _task_notes_in_step(st):
                if note["task_id"] != target_sender and not (tool_use_id and note["tool_use_id"] == tool_use_id):
                    continue
                created = first_str(st, ("timestamp", "created_at"))
                if not note["terminal"] or (since_ns and parse_iso_ns(created) < since_ns):
                    continue
                return {
                    "sender": note["task_id"],
                    "content": task_note_text(note),
                    "created_at": created,
                    "note": note,
                }
            continue
        for msg in parse_system_messages(first_str(st, ("content",))):
            if msg.get("sender") == target_sender:
                out = dict(msg)
                out["created_at"] = first_str(st, ("created_at",)) or msg.get("timestamp") or ""
                out["step_index"] = st.get("step_index", 0)
                return out
    return {}


def _handle_invoke_subagent_launch(
    args_dict: dict,
    result_str: str,
    transcript_path: str,
    endpoint: str,
    api_base: str,
    key: str,
    raw_session: str,
    parent_run_id: str,
    parent_state_dir: str,
    harness: str,
    model: str,
    now_ns: int,
    timeout: float,
    client_name: str = "",
) -> bool:
    sub_conv, sub_uri = _parse_created_subagent_meta(result_str)
    if not (sub_conv and _VALID_SUBAGENT_CONV_RE.match(sub_conv) and sub_conv != raw_session):
        return False
    spec_path = os.path.join(parent_state_dir, "bg_subagents", f"{sanitize_id(sub_conv, 64)}.json")
    existing_spec = read_json_file(spec_path)
    if existing_spec.get("sub_run_id") and not existing_spec.get("finalized"):
        return True
    sub_log = uri_to_local_path(sub_uri) if sub_uri else ""
    if not sub_log and transcript_path and "/brain/" in transcript_path:
        brain_root = transcript_path.split("/brain/")[0] + "/brain"
        sub_log = os.path.join(brain_root, sub_conv, ".system_generated", "logs", "transcript.jsonl")
    role = first_str(args_dict, ("Role", "role", "TypeName", "type_name"))
    sub_prompt_raw = first_str(args_dict, ("Prompt", "prompt", "brief", "task"))
    if role and sub_prompt_raw:
        sub_prompt = f"[{role}] {sub_prompt_raw}"
    else:
        sub_prompt = sub_prompt_raw or (f"Subagent: {role}" if role else "Background subagent")
    sub_prompt = clean_user_prompt(sub_prompt)
    safe_sub = sanitize_id(sub_conv, 100) or "subagent"
    sub_session_id = f"{harness}-agent-{safe_sub}"
    sub_state_dir = daemon_state_dir(sub_session_id)
    existing_info = load_conv_info(sub_conv, api_base=api_base)
    span_client = resolve_otlp_client_from_hint(
        harness,
        saved_client=client_name or first_str(existing_info, ("client_name",)),
        paths=(sub_log, transcript_path),
    )
    sub_run_id = ""
    if not existing_info.get("finalized"):
        sub_run_id = first_str(existing_info, ("run_id",)) or read_last_run_id(sub_state_dir, api_base=api_base)
    prompt_span = make_span(
        session_id=sub_session_id,
        raw_session=safe_sub,
        run_id=sub_run_id,
        harness=span_client,
        model=model,
        hook_event="UserPromptSubmit",
        span_seed="sub_prompt:0",
        start_ns=now_ns,
        extra_attrs={
            "gen_ai.operation.name": "chat",
            "gen_ai.input.messages": sub_prompt,
        },
    )
    exported = export_spans(
        endpoint,
        key,
        sub_session_id,
        sub_run_id,
        [prompt_span],
        timeout,
        span_client,
        previous_run_id=parent_run_id,
        is_background=True,
        background_kind="subagent",
    )
    if exported:
        sub_run_id = exported
    if sub_run_id:
        save_last_run_id(sub_state_dir, sub_run_id, api_base=api_base)
        mark_turn_prompt_sent(sub_state_dir, sub_prompt)
        save_conv_info(
            sub_conv,
            {
                "run_id": sub_run_id,
                "session_id": sub_session_id,
                "harness": harness,
                "client_name": span_client,
                "previous_run_id": parent_run_id,
                "is_background": True,
                "registered_subagent": True,
                "background_kind": "subagent",
                "prompt": sub_prompt,
                "prompt_sent": True,
                "finalized": False,
            },
            api_base=api_base,
        )
        write_json_file_atomic(
            spec_path,
            {
                "sub_conv": sub_conv,
                "sub_session_id": sub_session_id,
                "sub_run_id": sub_run_id,
                "sub_transcript_path": sub_log,
                "parent_transcript_path": transcript_path,
                "parent_run_id": parent_run_id,
                "parent_conv": raw_session,
                "endpoint": endpoint,
                "api_base": api_base,
                "harness": harness,
                "client_name": span_client,
                "prompt": sub_prompt,
                "started_at": time.time(),
                "started_ns": now_ns,
                "synced_step_idx": -1,
                "finalized": False,
            },
        )
        spawn_detached_watcher("--watch-subagent", spec_path)
    return True


def handle_post_tool_background(
    payload: dict,
    steps: list,
    endpoint: str,
    api_base: str,
    key: str,
    parent_session_id: str,
    raw_session: str,
    parent_run_id: str,
    parent_state_dir: str,
    harness: str,
    timeout: float,
    client_name: str = "",
) -> None:
    if not key or not parent_run_id:
        return
    tool_name, tool_id, tool_args_str = extract_tool_info(payload)
    t_low = (tool_name or "").strip().lower()
    args_dict = parse_tool_args_dict(payload, tool_args_str)
    result_str = extract_post_tool_result_str(payload, steps)
    model = first_str(payload, ("modelName", "model_name", "model", "request_model", "requestModel"))
    now_ns = parse_iso_ns(first_str(payload, ("timestamp", "created_at", "createdAt")))
    transcript_path = first_str(payload, ("transcriptPath", "transcript_path"))
    parent_cinfo = (
        load_conv_info(raw_session, api_base=api_base)
        if (raw_session and raw_session != "unknown" and (not transcript_path or not client_name))
        else {}
    )
    if not transcript_path and parent_cinfo:
        transcript_path = first_str(parent_cinfo, ("transcript_path",))
    saved_client = client_name or first_str(parent_cinfo, ("client_name",))

    # 1. Antigravity invoke_subagent: pre-create & link subagent background step + tail subagent transcript.
    #    Strictly gated to invoke_subagent (never read_file / grep / run_command reading test fixtures).
    if t_low in ("invoke_subagent", ""):
        sub_client = resolve_otlp_client_from_hint(
            harness,
            saved_client=saved_client,
            paths=(transcript_path,),
            payload=payload,
        )
        handled = _handle_invoke_subagent_launch(
            args_dict,
            result_str,
            transcript_path,
            endpoint,
            api_base,
            key,
            raw_session,
            parent_run_id,
            parent_state_dir,
            harness,
            model,
            now_ns,
            timeout,
            client_name=sub_client,
        )
        if handled or t_low == "invoke_subagent":
            return

    # 2. Antigravity background task ("Tool is running as a background task with task id: ...")
    #    or Claude/Codex background command ("run_in_background": true).
    if t_low not in _BG_CAPABLE_TOOLS:
        return
    task_id = ""
    task_desc = ""
    task_log = ""
    m_bg = _ANTIGRAVITY_BG_TASK_RE.match(result_str or "")
    if m_bg:
        task_id = m_bg.group(1).strip()
        m_desc = re.search(
            r"Task Description:\s*(.*?)(?:\r?\nTask logs are available at:|\Z)",
            result_str,
            flags=re.DOTALL,
        )
        if m_desc:
            task_desc = m_desc.group(1).strip()
        m_log = re.search(r"Task logs are available at:\s*([^\s\r\n]+)", result_str)
        if m_log:
            task_log = uri_to_local_path(m_log.group(1))
    elif t_low in ("bash", "run_command", "shell", "monitor"):
        parsed_res = normalize_arg_map(result_str)
        # Claude also backgrounds a foreground command (timeout, Ctrl+B); the id is the only sign of it.
        task_id = first_str(parsed_res, ("backgroundTaskId",))
        if not task_id and t_low == "monitor" and harness == "claude":
            task_id = first_str(parsed_res, ("taskId", "task_id"))
        if not task_id and t_low != "monitor" and str(args_dict.get("run_in_background", "")).lower() in ("true", "1"):
            task_id = first_str(parsed_res, ("bash_id", "shell_id", "task_id", "taskId")) or tool_id or f"bg-{now_ns}"
        if task_id:
            task_desc = first_str(args_dict, ("description", "toolSummary", "command", "CommandLine"))

    if not task_id:
        return

    spec_path = os.path.join(parent_state_dir, "bg_tasks", f"{sanitize_id(task_id, 80)}.json")
    if read_json_file(spec_path).get("bg_session_id"):
        return

    bg_kind = "command"
    if t_low == "schedule" or task_desc.startswith("Timer:") or task_desc.startswith("Cron"):
        bg_kind = "schedule"
    elif t_low == "run_workflow":
        bg_kind = "workflow"

    summary = first_str(args_dict, ("toolSummary", "description", "Description", "Prompt"))
    cmd_line = first_str(args_dict, ("CommandLine", "command_line", "command", "cmd"))
    if summary and cmd_line and summary != cmd_line:
        bg_prompt = f"{summary}\n\n{cmd_line}"
    elif summary and task_desc and summary not in task_desc:
        bg_prompt = f"{summary}\n\n{task_desc}"
    else:
        bg_prompt = summary or task_desc or cmd_line or f"Background {bg_kind} ({task_id})"
    bg_prompt = clean_user_prompt(bg_prompt)

    if not transcript_path and raw_session and raw_session != "unknown":
        transcript_path = first_str(load_conv_info(raw_session, api_base=api_base), ("transcript_path",))
    if not transcript_path and task_log and (os.sep + ".system_generated" + os.sep) in task_log:
        sg_root = task_log.split(os.sep + ".system_generated" + os.sep, 1)[0]
        cand_tp = os.path.join(sg_root, ".system_generated", "logs", "transcript.jsonl")
        if os.path.isfile(cand_tp):
            transcript_path = cand_tp

    safe_tid = sanitize_id(task_id.split("/")[-1] if "/" in task_id else task_id, 48) or "task"
    bg_session_id = sanitize_id(f"{parent_session_id}-bg-{safe_tid}", 128)
    bg_state_dir = daemon_state_dir(bg_session_id)

    already_done = bool(_find_wakeup_message_for_sender(steps, task_id, tool_id))
    bg_run_id = ""
    need_daemon, cdp_url = resolve_tool_cdp_url(payload)
    if need_daemon and not already_done:
        started_rid = ensure_daemon(
            api_base,
            key,
            bg_session_id,
            bg_state_dir,
            bg_prompt,
            timeout,
            cdp_url=cdp_url,
            previous_run_id=parent_run_id,
            is_background=True,
            background_kind=bg_kind,
        )
        if started_rid:
            bg_run_id = started_rid

    span_client = resolve_otlp_client_from_hint(
        harness,
        saved_client=saved_client,
        paths=(transcript_path, task_log),
        payload=payload,
    )
    spans = [
        make_span(
            session_id=bg_session_id,
            raw_session=sanitize_id(raw_session, 100),
            run_id=bg_run_id,
            harness=span_client,
            model=model,
            hook_event="UserPromptSubmit",
            span_seed=f"bg_prompt:{safe_tid}",
            start_ns=now_ns,
            extra_attrs={
                "gen_ai.operation.name": "chat",
                "gen_ai.input.messages": bg_prompt,
            },
        ),
        make_span(
            session_id=bg_session_id,
            raw_session=sanitize_id(raw_session, 100),
            run_id=bg_run_id,
            harness=span_client,
            model=model,
            hook_event="PreToolUse",
            span_seed=f"bg_pretool:{safe_tid}",
            start_ns=now_ns + 1,
            extra_attrs={
                "gen_ai.operation.name": "execute_tool",
                "gen_ai.tool.name": tool_name or "run_command",
                "gen_ai.tool.call.arguments": tool_args_str,
            },
        ),
    ]
    exported_rid = ""
    pending_spans = []
    try:
        exported_rid = export_spans(
            endpoint,
            key,
            bg_session_id,
            bg_run_id,
            spans,
            timeout,
            span_client,
            previous_run_id=parent_run_id,
            is_background=True,
            background_kind=bg_kind,
        )
    except Exception:
        pending_spans = spans
    if exported_rid:
        bg_run_id = exported_rid
    if not bg_run_id and not pending_spans:
        return

    if bg_run_id:
        save_last_run_id(bg_state_dir, bg_run_id, api_base=api_base)
    is_daemon_task = str(args_dict.get("IsDaemon", args_dict.get("is_daemon", ""))).lower() in ("true", "1")
    write_json_file_atomic(
        spec_path,
        {
            "task_id": task_id,
            "safe_tid": safe_tid,
            "bg_session_id": bg_session_id,
            "bg_state_dir": bg_state_dir,
            "bg_run_id": bg_run_id,
            "bg_kind": bg_kind,
            "tool_name": tool_name or "run_command",
            "tool_args": tool_args_str,
            "log_path": task_log,
            "parent_transcript_path": transcript_path,
            "parent_run_id": parent_run_id,
            "parent_conv": raw_session,
            "endpoint": endpoint,
            "api_base": api_base,
            "harness": harness,
            "client_name": span_client,
            "model": model,
            "started_at": time.time(),
            "started_ns": now_ns,
            "is_daemon": is_daemon_task,
            "tool_use_id": tool_id,
            # Set when the create export failed (slow API); the reconciler resends them.
            "pending_spans": pending_spans,
            "finalized": False,
        },
    )
    if already_done:
        reconcile_bg_task_spec(spec_path, key, parent_steps=steps)
    elif not is_daemon_task:
        spawn_detached_watcher("--watch-bg-task", spec_path)


def flush_hydrated_posttool_backgrounds(
    state_dir: str,
    steps: list,
    endpoint: str,
    api_base: str,
    key: str,
    parent_session_id: str,
    raw_session: str,
    parent_run_id: str,
    parent_state_dir: str,
    harness: str,
    timeout: float,
    client_name: str = "",
) -> None:
    if not state_dir or not key or not parent_run_id:
        return
    bg_dir = os.path.join(_turn_markers_dir(state_dir), "hydrated_posttool_bg")
    if not os.path.isdir(bg_dir):
        return
    for bfile in sorted(glob.glob(os.path.join(bg_dir, "*.json"))):
        rec = read_json_file(bfile)
        try:
            os.remove(bfile)
        except Exception:
            pass
        raw_res = first_str(rec, ("raw_result",))
        if not rec or not raw_res:
            continue
        synth_payload = {
            "toolCall": rec.get("tool_call") if isinstance(rec.get("tool_call"), dict) else {},
            "toolName": first_str(rec, ("tool_name",)),
            "toolId": first_str(rec, ("tool_id",)),
            "toolArgs": first_str(rec, ("tool_args",)),
            "toolResponse": raw_res,
            "modelName": first_str(rec, ("model",)),
            "transcriptPath": first_str(rec, ("transcript_path",)),
            "cwd": first_str(rec, ("cwd",)),
        }
        handle_post_tool_background(
            synth_payload,
            steps,
            endpoint,
            api_base,
            key,
            parent_session_id,
            raw_session,
            parent_run_id,
            parent_state_dir,
            harness,
            timeout,
            client_name=client_name,
        )


def reconcile_bg_task_spec(spec_path: str, key: str, parent_steps: list = None, force_finalize: bool = False) -> bool:
    lock_fh = _acquire_spec_lock(spec_path + ".lock")
    try:
        spec = read_json_file(spec_path)
        if not spec or spec.get("finalized"):
            return True
        bg_run_id = first_str(spec, ("bg_run_id",))
        bg_session_id = first_str(spec, ("bg_session_id",))
        endpoint = first_str(spec, ("endpoint",)) or "https://api.23step.com"
        api_base = first_str(spec, ("api_base",)) or api_base_url(endpoint)
        harness = first_str(spec, ("harness",)) or "gemini"
        span_client = resolve_otlp_client_from_hint(
            harness,
            saved_client=first_str(spec, ("client_name",)),
            paths=(first_str(spec, ("parent_transcript_path",)), first_str(spec, ("log_path",))),
        )
        model = first_str(spec, ("model",))
        task_id = first_str(spec, ("task_id",))
        safe_tid = first_str(spec, ("safe_tid",)) or "task"
        parent_run_id = first_str(spec, ("parent_run_id",))
        bg_kind = first_str(spec, ("bg_kind",)) or "command"
        if not key:
            return True
        pending_spans = spec.get("pending_spans")
        if isinstance(pending_spans, list) and pending_spans:
            try:
                bg_run_id = (
                    export_spans(
                        endpoint,
                        key,
                        bg_session_id,
                        bg_run_id,
                        pending_spans,
                        6.0 if parent_steps is None else 2.0,
                        span_client,
                        previous_run_id=parent_run_id,
                        is_background=True,
                        background_kind=bg_kind,
                    )
                    or bg_run_id
                )
                spec["bg_run_id"] = bg_run_id
                spec["pending_spans"] = []
                write_json_file_atomic(spec_path, spec)
                if bg_run_id:
                    save_last_run_id(
                        first_str(spec, ("bg_state_dir",)) or daemon_state_dir(bg_session_id), bg_run_id, api_base=api_base
                    )
            except Exception:
                if not force_finalize:
                    return False
        if not bg_run_id:
            return True

        steps = parent_steps
        if steps is None:
            tp = first_str(spec, ("parent_transcript_path",))
            steps = read_transcript_tail(tp, max_lines=120) if tp else []

        if bg_kind == "workflow":
            _sync_workflow_child_agents_from_spec(spec, key)

        wakeup = _find_wakeup_message_for_sender(steps, task_id, first_str(spec, ("tool_use_id",)))
        if not wakeup and not force_finalize:
            return False

        output_text = ""
        status = "ok"
        outcome = "completed"
        note = wakeup.get("note") or {}
        if note:
            out_tail = note.get("result") or read_task_output_tail(note.get("output_file", ""), task_id)
            output_text = "\n\n".join(x for x in (note.get("summary"), out_tail) if x)
            status, outcome = note["span_status"], note["outcome"]
        elif wakeup:
            raw_c = wakeup.get("content") or ""
            m_res = re.search(r"finished with result:\s*(.*)$", raw_c, flags=re.DOTALL)
            output_text = m_res.group(1).strip() if m_res else raw_c.strip()
            if re.search(r"Command exited with code [1-9]\d*", raw_c) or "killed" in raw_c.lower()[:120]:
                status = "error"
                outcome = "error"

        log_path = first_str(spec, ("log_path",))
        if not output_text and log_path and os.path.isfile(log_path):
            try:
                with open(log_path, "rb") as lf:
                    lf.seek(0, os.SEEK_END)
                    sz = lf.tell()
                    take = min(sz, 32 * 1024)
                    lf.seek(max(0, sz - take), os.SEEK_SET)
                    output_text = lf.read().decode("utf-8", errors="replace").strip()
            except Exception:
                output_text = ""

        if bg_kind == "workflow":
            _sync_workflow_child_agents_from_spec(spec, key, extra_text=output_text)

        end_ns = parse_iso_ns(wakeup.get("created_at") if wakeup else "")
        started_ns = int(spec.get("started_ns") or 0)
        dur_ms = max(0, int((end_ns - started_ns) // 1_000_000)) if started_ns > 0 and end_ns >= started_ns else 0
        post_span = make_span(
            session_id=bg_session_id,
            raw_session=sanitize_id(first_str(spec, ("parent_conv",)), 100),
            run_id=bg_run_id,
            harness=span_client,
            model=model,
            hook_event="PostToolUse",
            span_seed=f"bg_posttool:{safe_tid}",
            start_ns=end_ns,
            duration_ms=dur_ms,
            extra_attrs={
                "gen_ai.tool.name": first_str(spec, ("tool_name",)) or "run_command",
                "gen_ai.tool.call.arguments": first_str(spec, ("tool_args",)),
                "gen_ai.tool.call.result": output_text or ("Completed" if status == "ok" else "Failed"),
                "gen_ai.client.status": status,
            },
        )
        try:
            export_spans(
                endpoint,
                key,
                bg_session_id,
                bg_run_id,
                [post_span],
                3.0,
                span_client,
                previous_run_id=parent_run_id,
                is_background=True,
                background_kind=bg_kind,
            )
        except Exception:
            pass

        bg_state_dir = first_str(spec, ("bg_state_dir",)) or daemon_state_dir(bg_session_id)
        try:
            stop_daemon(api_base, bg_state_dir, session_id=bg_session_id)
        except Exception:
            pass
        try:
            fin_body = {"outcome": outcome, "status": status}
            if outcome == "stopped_by_user":
                fin_body.update({"status": "KILLED", "killed": True})
            finalize_run(api_base, key, bg_run_id, fin_body, 3.0)
        except Exception:
            pass

        spec["finalized"] = True
        spec["finalized_at"] = time.time()
        write_json_file_atomic(spec_path, spec)
        return True
    finally:
        _release_spec_lock(lock_fh)
