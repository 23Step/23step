"""Claude Code Task/Agent subagent lifecycle, transcript reconciliation, and parent-child step linking."""

import glob
import hashlib
import os
import time

from step23.core.artifacts import artifact_dir_for, upload_cli_screenshots, upload_tool_images
from step23.core.auth import api_base_url
from step23.core.cdp import resolve_tool_cdp_url
from step23.core.daemon import ensure_daemon, read_daemon_run_id, stop_daemon
from step23.core.markers import (
    clear_active_run_id,
    mark_turn_prompt_sent,
    mark_turn_start,
    read_last_run_id,
    read_turn_prompt_sent,
    save_active_run_id,
    save_last_run_id,
)
from step23.core.otlp import export_spans, make_span
from step23.core.prompts import clean_user_prompt
from step23.core.session import resolve_session_meta
from step23.core.spans import build_spans, finalize_from_hook, finalize_run
from step23.core.state import (
    _acquire_spec_lock,
    _release_spec_lock,
    daemon_state_dir,
    load_conv_info,
    read_json_file,
    write_json_file_atomic,
)
from step23.core.transcript import (
    collect_pending_posttool_spans,
    collect_transcript_response_spans,
    extract_tool_info,
    read_transcript_head,
    read_transcript_tail,
)
from step23.core.utils import first_str, parse_tool_args_dict, sanitize_id
from step23.harnesses.gemini.background import _find_wakeup_message_for_sender, handle_post_tool_background
from step23.harnesses.gemini.tools import _VALID_SUBAGENT_CONV_RE


def claude_agent_transcript_path(transcript_path: str, agent_id: str) -> str:
    """<session>.jsonl -> <session>/subagents/[subdir/]agent-<id>.jsonl"""
    if not transcript_path or not _VALID_SUBAGENT_CONV_RE.match(agent_id or ""):
        return ""
    tp = os.path.expanduser(transcript_path)
    leaf = f"agent-{agent_id}.jsonl"
    if os.path.basename(tp) == leaf:
        return tp
    root = os.path.join(os.path.splitext(tp)[0], "subagents")
    direct = os.path.join(root, leaf)
    if os.path.isfile(direct):
        return direct
    hits = glob.glob(os.path.join(glob.escape(root), "**", leaf), recursive=True)
    return hits[0] if hits else ""


def claude_agent_prompt(agent_type: str, description: str, prompt: str, agent_tp: str) -> str:
    """Prompt in the "[Role] task" shape Antigravity subagents use. The transcript
    reconciler matches runs on this text, so nothing else goes in front of the task."""
    if agent_tp and not prompt:
        # A resumed agent appends its new task, so the latest one is what it is working on.
        for st in list(reversed(read_transcript_tail(agent_tp))) + read_transcript_head(agent_tp):
            msg = st.get("message")
            if st.get("type") != "user" or st.get("isMeta") or not isinstance(msg, dict):
                continue
            raw = msg.get("content")
            if isinstance(raw, list):
                raw = "\n".join(x.get("text", "") for x in raw if isinstance(x, dict) and x.get("type") == "text")
            prompt = raw.strip() if isinstance(raw, str) else ""
            if prompt:
                break
    if agent_tp and not prompt and not description:
        description = first_str(read_json_file(agent_tp[: -len(".jsonl")] + ".meta.json"), ("description",))
    body = clean_user_prompt(prompt) or clean_user_prompt(description)
    if not body:
        return ""
    return f"[{agent_type}] {body}" if agent_type else body


def claude_agent_meta(raw_session: str, agent_id: str, agent_type: str, harness: str) -> dict:
    meta = resolve_session_meta(raw_session, harness=harness)
    meta.pop("killed", None)
    meta["conversation_id"] = f"agent-{sanitize_id(agent_id, 100)}"
    if agent_type:
        meta["agent_name"] = agent_type
    return meta


def _claude_agent_spec_path(base_state_dir: str, agent_id: str) -> str:
    return os.path.join(base_state_dir, "claude_agents", f"{sanitize_id(agent_id, 100)}.json")


def ensure_claude_agent_run(
    spec_path: str,
    agent_id: str,
    agent_type: str,
    prompt: str,
    parent_run_id: str,
    parent_session_id: str,
    raw_session: str,
    endpoint: str,
    api_base: str,
    key: str,
    harness: str,
    timeout: float,
    payload: dict,
    reopen: bool = False,
    is_async: bool = False,
    agent_tp: str = "",
) -> dict:
    """Creates (once) the SUBAGENT run for a Claude agent and returns its spec. A
    resumed agent (reopen) gets its own run instead of writing into a closed one."""
    lock_fh = _acquire_spec_lock(spec_path + ".lock")
    try:
        spec = read_json_file(spec_path)
        if spec.get("sub_run_id") and not (spec.get("finalized") and reopen):
            changed = False
            if is_async and not spec.get("is_async"):
                spec["is_async"] = changed = True
            if agent_tp and spec.get("agent_tp") != agent_tp:
                spec["agent_tp"], changed = agent_tp, True
            if changed:
                write_json_file_atomic(spec_path, spec)
            return spec
        if not prompt and not agent_type:
            return {}
        gen = int(spec.get("gen") or 0) + (1 if spec.get("sub_run_id") else 0)
        safe_agent = sanitize_id(agent_id, 48)
        # internal/reconcile/claude.go builds the same id from the agent's transcript path.
        sub_session_id = sanitize_id(f"{parent_session_id}-sub-{safe_agent}", 128)
        sub_state_dir = daemon_state_dir(sub_session_id)
        prompt = prompt or f"Subagent: {agent_type}"
        now_ns = int(time.time() * 1_000_000_000)
        meta = claude_agent_meta(raw_session, agent_id, agent_type, harness)
        exported = export_spans(
            endpoint,
            key,
            sub_session_id,
            "",
            [
                make_span(
                    session_id=sub_session_id,
                    raw_session=sanitize_id(raw_session, 100),
                    run_id="",
                    harness=harness,
                    model="",
                    hook_event="UserPromptSubmit",
                    span_seed=f"claude_agent_start:{safe_agent}:{gen}",
                    start_ns=now_ns,
                    extra_attrs={"gen_ai.operation.name": "chat", "gen_ai.input.messages": prompt},
                )
            ],
            timeout,
            harness,
            previous_run_id=parent_run_id,
            is_background=True,
            background_kind="subagent",
            session_meta=meta,
        )
        if not exported:
            return {}
        mark_turn_start(sub_state_dir)
        save_last_run_id(sub_state_dir, exported, api_base=api_base)
        save_active_run_id(sub_state_dir, exported, api_base=api_base)
        mark_turn_prompt_sent(sub_state_dir, prompt)
        spec = {
            "agent_id": agent_id,
            "agent_type": agent_type,
            "gen": gen,
            "sub_session_id": sub_session_id,
            "sub_state_dir": sub_state_dir,
            "sub_run_id": exported,
            "parent_run_id": parent_run_id,
            "parent_conv": raw_session,
            "agent_tp": agent_tp,
            "is_async": is_async,
            "endpoint": endpoint,
            "api_base": api_base,
            "harness": harness,
            "started_ns": now_ns,
            "finalized": False,
        }
        write_json_file_atomic(spec_path, spec)
        return spec
    finally:
        _release_spec_lock(lock_fh)


def finalize_claude_agent(spec_path: str, key: str, reply: str = "", outcome: str = "", payload: dict = None, timeout: float = 3.0) -> bool:
    """Sends the agent's closing reply and closes its run. Empty outcome is read from the agent's transcript."""
    lock_fh = _acquire_spec_lock(spec_path + ".lock")
    try:
        spec = read_json_file(spec_path)
        sub_run_id = first_str(spec, ("sub_run_id",))
        if not sub_run_id or spec.get("finalized") or not key:
            return True
        endpoint = first_str(spec, ("endpoint",))
        api_base = first_str(spec, ("api_base",)) or api_base_url(endpoint)
        harness = first_str(spec, ("harness",)) or "claude"
        sub_session_id = first_str(spec, ("sub_session_id",))
        sub_state_dir = first_str(spec, ("sub_state_dir",)) or daemon_state_dir(sub_session_id)
        raw_session = first_str(spec, ("parent_conv",))
        safe_session = sanitize_id(raw_session, 100)
        agent_tp = first_str(spec, ("agent_tp",))
        steps = read_transcript_tail(agent_tp) if agent_tp else []
        meta = claude_agent_meta(raw_session, first_str(spec, ("agent_id",)), first_str(spec, ("agent_type",)), harness)
        spans = collect_pending_posttool_spans(steps, sub_state_dir, sub_session_id, safe_session, sub_run_id, harness, "") if steps else []
        replies = collect_transcript_response_spans(steps, sub_session_id, safe_session, sub_run_id, harness, "")
        spans.extend(replies)
        if reply and not any(sp.get("name", "").endswith("afterAgentResponse") for sp in replies):
            spans.append(
                make_span(
                    session_id=sub_session_id,
                    raw_session=safe_session,
                    run_id=sub_run_id,
                    harness=harness,
                    model="",
                    hook_event="afterAgentResponse",
                    span_seed=f"claude_agent_reply:{hashlib.sha256(reply.encode('utf-8')).hexdigest()[:16]}",
                    start_ns=int(time.time() * 1_000_000_000),
                    extra_attrs={"gen_ai.operation.name": "chat", "gen_ai.output.messages": reply},
                )
            )
        if spans:
            try:
                export_spans(
                    endpoint,
                    key,
                    sub_session_id,
                    sub_run_id,
                    spans,
                    timeout,
                    harness,
                    previous_run_id=first_str(spec, ("parent_run_id",)),
                    is_background=True,
                    background_kind="subagent",
                    session_meta=meta,
                )
            except Exception:
                pass
        try:
            stop_daemon(api_base, sub_state_dir, session_id=sub_session_id)
        except Exception:
            pass
        clear_active_run_id(sub_state_dir)
        if outcome == "stopped_by_user":
            finalize_run(api_base, key, sub_run_id, {"outcome": outcome, "status": "KILLED", "killed": True}, timeout)
        elif outcome:
            finalize_run(api_base, key, sub_run_id, {"outcome": outcome}, timeout)
        else:
            finalize_from_hook(api_base, key, sub_run_id, payload or {}, steps, timeout, session_meta=meta)
        spec["finalized"] = True
        spec["finalized_at"] = time.time()
        write_json_file_atomic(spec_path, spec)
        return True
    finally:
        _release_spec_lock(lock_fh)


def reconcile_claude_agent_spec(spec_path: str, key: str, parent_steps: list = None, force_finalize: bool = False) -> bool:
    spec = read_json_file(spec_path)
    if not spec or spec.get("finalized"):
        return True
    wakeup = _find_wakeup_message_for_sender(
        parent_steps, first_str(spec, ("agent_id",)), since_ns=int(spec.get("started_ns") or 0)
    )
    note = wakeup.get("note") or {}
    if not note and not force_finalize:
        return False
    return finalize_claude_agent(spec_path, key, reply=note.get("result") or "", outcome=note.get("outcome") or "")


def close_claude_agents(base_state_dir: str, key: str, include_async: bool = False) -> None:
    """Closes agents whose turn is over. Background agents outlive the turn that launched them."""
    for spec_path in sorted(glob.glob(os.path.join(base_state_dir, "claude_agents", "*.json"))):
        spec = read_json_file(spec_path)
        if not spec or spec.get("finalized") or (spec.get("is_async") and not include_async):
            continue
        try:
            finalize_claude_agent(spec_path, key, outcome="stopped_by_user")
        except Exception:
            continue


def handle_claude_agent_result(
    payload: dict,
    parent_run_id: str,
    parent_session_id: str,
    raw_session: str,
    base_state_dir: str,
    endpoint: str,
    api_base: str,
    key: str,
    harness: str,
    timeout: float,
) -> None:
    """PostToolUse of Claude's Agent/Task tool: links the agent's run to the run that launched it."""
    tool_name, _, tool_args_str = extract_tool_info(payload)
    if (tool_name or "").strip().lower() not in ("agent", "task"):
        return
    res = payload.get("tool_response")
    if not isinstance(res, dict):
        return
    agent_id = first_str(res, ("agentId",))
    if not _VALID_SUBAGENT_CONV_RE.match(agent_id):
        return
    args = parse_tool_args_dict(payload, tool_args_str)
    agent_type = first_str(res, ("agentType",)) or first_str(args, ("subagent_type",)) or "general-purpose"
    agent_tp = claude_agent_transcript_path(first_str(payload, ("transcript_path", "transcriptPath")), agent_id)
    is_async = res.get("status") == "async_launched"
    spec_path = _claude_agent_spec_path(base_state_dir, agent_id)
    ensure_claude_agent_run(
        spec_path,
        agent_id,
        agent_type,
        claude_agent_prompt(agent_type, first_str(args, ("description",)), first_str(args, ("prompt",)), agent_tp),
        parent_run_id,
        parent_session_id,
        raw_session,
        endpoint,
        api_base,
        key,
        harness,
        timeout,
        payload,
        is_async=is_async,
        agent_tp=agent_tp,
    )
    if res.get("status") == "completed":
        content = res.get("content")
        if isinstance(content, list):
            content = "\n".join(x.get("text", "") for x in content if isinstance(x, dict) and x.get("type") == "text")
        finalize_claude_agent(spec_path, key, reply=content if isinstance(content, str) else "", outcome="completed", timeout=timeout)


def handle_claude_agent_event(
    payload: dict,
    event_name: str,
    parent_session_id: str,
    raw_session: str,
    base_state_dir: str,
    endpoint: str,
    api_base: str,
    key: str,
    harness: str,
    timeout: float,
) -> bool:
    """Routes hook events fired inside a Claude agent to that agent's run.

    Claude reports them under the parent's session_id; agent_id is the only
    thing that tells them apart. Returns False for main-thread events."""
    agent_id = first_str(payload, ("agent_id",))
    if not agent_id:
        return False
    if not _VALID_SUBAGENT_CONV_RE.match(agent_id):
        return True
    ev = (event_name or "").strip().lower()
    agent_type = first_str(payload, ("agent_type",))
    spec_path = _claude_agent_spec_path(base_state_dir, agent_id)
    agent_tp = first_str(payload, ("agent_transcript_path",)) or claude_agent_transcript_path(
        first_str(payload, ("transcript_path", "transcriptPath")), agent_id
    )
    if ev not in ("subagentstart", "pretooluse", "posttooluse", "subagentstop"):
        return True
    existing = read_json_file(spec_path)
    if ev == "subagentstop" and (not agent_type or not (existing or os.path.isfile(agent_tp))):
        # Claude also ends internal helper forks, which never started as an agent.
        return True
    spec = existing
    if not existing.get("sub_run_id") or (existing.get("finalized") and ev in ("subagentstart", "pretooluse")):
        prompt = claude_agent_prompt(agent_type, "", "", agent_tp)
        if ev == "subagentstart" and not prompt:
            # The start event carries no prompt and the transcript may not exist yet.
            # The agent's first tool call or the launch result follows with one.
            return True
        wakeup = read_json_file(os.path.join(base_state_dir, "active_wakeup.json"))
        turn_dir = first_str(wakeup, ("state_dir",)) or base_state_dir
        parent_run_id = (
            read_daemon_run_id(turn_dir)
            or read_last_run_id(turn_dir, api_base=api_base)
            or first_str(load_conv_info(raw_session, api_base=api_base), ("run_id",))
        )
        spec = ensure_claude_agent_run(
            spec_path,
            agent_id,
            agent_type,
            prompt,
            parent_run_id,
            parent_session_id,
            raw_session,
            endpoint,
            api_base,
            key,
            harness,
            timeout,
            payload,
            reopen=True,
            agent_tp=agent_tp,
        )
    run_id = first_str(spec, ("sub_run_id",))
    if not run_id or ev == "subagentstart":
        return True
    if agent_tp and spec.get("agent_tp") != agent_tp:
        spec["agent_tp"] = agent_tp
        write_json_file_atomic(spec_path, spec)
    if ev == "subagentstop":
        finalize_claude_agent(
            spec_path, key, reply=first_str(payload, ("last_assistant_message",)), payload=payload, timeout=timeout
        )
        return True

    session_id = first_str(spec, ("sub_session_id",))
    state_dir = first_str(spec, ("sub_state_dir",))
    child_payload = dict(payload)
    # Replies and pending results must come from the agent's transcript, not the parent's.
    child_payload["transcript_path"] = agent_tp
    child_payload.pop("transcriptPath", None)
    if ev == "pretooluse":
        need_daemon, cdp_url = resolve_tool_cdp_url(payload)
        if need_daemon:
            ensure_daemon(
                api_base,
                key,
                session_id,
                state_dir,
                read_turn_prompt_sent(state_dir),
                timeout,
                cdp_url=cdp_url,
                previous_run_id=first_str(spec, ("parent_run_id",)),
                is_background=True,
                background_kind="subagent",
            )
    meta = claude_agent_meta(raw_session, agent_id, agent_type, harness)
    try:
        spans = build_spans(
            child_payload,
            event_name,
            session_id,
            sanitize_id(raw_session, 100),
            run_id,
            harness,
            prompt_already_sent=True,
            state_dir=state_dir,
        )
        export_spans(
            endpoint,
            key,
            session_id,
            run_id,
            spans,
            timeout,
            harness,
            previous_run_id=first_str(spec, ("parent_run_id",)),
            is_background=True,
            background_kind="subagent",
            session_meta=meta,
        )
    except Exception:
        pass
    if ev == "posttooluse":
        try:
            steps = read_transcript_tail(agent_tp) if agent_tp else []
            _, _, tool_args = extract_tool_info(payload)
            upload_cli_screenshots(api_base, key, run_id, state_dir, tool_args, timeout)
            upload_tool_images(api_base, key, run_id, state_dir, child_payload, steps, artifact_dir_for(child_payload, raw_session), timeout)
        except Exception:
            pass
        # Specs stay under the main session, where the completion notice arrives.
        handle_claude_agent_result(
            payload, run_id, parent_session_id, raw_session, base_state_dir, endpoint, api_base, key, harness, timeout
        )
        handle_post_tool_background(
            payload, [], endpoint, api_base, key, parent_session_id, raw_session, run_id, base_state_dir, harness, timeout
        )
    return True
