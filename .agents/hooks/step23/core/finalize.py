"""Stop outcome classification, run finalization HTTP calls, and unfinalized turn recovery."""

import json
import time
import urllib.request

from step23.core.auth import _auth_headers
from step23.core.daemon import stop_daemon
from step23.core.markers import clear_active_run_id
from step23.core.otlp import export_spans, flush_otel_batch, make_span, resolve_otlp_client_from_hint
from step23.core.state import daemon_state_dir, save_conv_info
from step23.core.transcript import (
    collect_pending_posttool_spans,
    collect_transcript_response_spans,
    turn_steps_completed,
    turn_steps_waiting_for_user,
)
from step23.core.utils import first_str, sanitize_id


_QUOTA_CODES = {
    "quota_exceeded",
    "out_of_quota",
    "quota",
    "rate_limit",
    "rate_limited",
    "rate_limit_exceeded",
    "insufficient_quota",
    "max_token_budget_exceeded",
    "token_budget_exceeded",
    "resource_exhausted",
    "429",
}

_QUOTA_PHRASES = (
    "quota",
    "resource_exhausted",
    "resource exhausted",
    "rate limit",
    "rate_limit",
    "ratelimit",
    "too many requests",
    "max_token_budget",
    "token budget",
    "usage limit",
    "spending limit",
    "credit balance",
    "out of credits",
    "billing limit",
    "http 429",
    "status 429",
    "code 429",
    "error 429",
    ": 429",
)

_STOP_CODES = {
    "stopped_by_user",
    "user_canceled",
    "user_cancelled",
    "canceled",
    "cancelled",
    "aborted",
    "interrupted",
    "user_abort",
    "stopped",
    "sigint",
    "killed",
    "sigkill",
    "sigterm",
}

_STOP_PHRASES = (
    "stopped by user",
    "canceled by user",
    "cancelled by user",
    "user_canceled",
    "user_cancelled",
    "user canceled",
    "user cancelled",
    "user aborted",
    "aborted by user",
    "interrupted by user",
    "user interrupted",
    "stream was interrupted",
)

_ERROR_CODES = {
    "error",
    "status_code_error",
    "failed",
    "failure",
    "max_invocations",
    "max_forced_invocations",
}


def _payload_has_response(payload: dict) -> bool:
    if not isinstance(payload, dict):
        return False
    if first_str(
        payload,
        ("prompt_response", "promptResponse", "response", "output", "lastAssistantMessage", "last_assistant_message"),
    ):
        return True
    resp = payload.get("response")
    if isinstance(resp, dict) and first_str(resp, ("text", "output_text", "content")):
        return True
    llm_resp = payload.get("llm_response")
    if isinstance(llm_resp, dict) and first_str(llm_resp, ("text", "content", "response")):
        return True
    return False


def extract_stop_outcome(payload: dict, steps: list) -> tuple:
    ev_name = first_str(payload, ("hookEventName", "hook_event_name", "event")).strip().lower()
    raw_status = first_str(
        payload,
        ("terminationReason", "termination_reason", "status", "final_status", "finalStatus", "stopReason", "stop_reason"),
    )
    reason_keys = (
        ("error", "errorMessage", "error_message")
        if ev_name == "sessionend"
        else ("error", "errorMessage", "error_message", "reason")
    )
    reason = first_str(payload, reason_keys)
    if not reason and isinstance(payload.get("error"), dict):
        reason = first_str(payload["error"], ("message", "detail", "type", "code"))
    has_payload_response = _payload_has_response(payload)

    for st in reversed(steps or []):
        if not isinstance(st, dict):
            continue
        stype = str(st.get("type") or "")
        if stype in ("USER_INPUT", "user"):
            break
        if stype == "event_msg" and isinstance(st.get("payload"), dict):
            ev_pl = st["payload"]
            ev_pt = str(ev_pl.get("type") or "").strip().lower()
            if ev_pt in ("task_started", "turn_started", "user_message"):
                break
            if ev_pt == "turn_aborted":
                if not raw_status or raw_status.lower() in ("ok", "done", "completed", "no_tool_call"):
                    raw_status = "USER_CANCELED"
                if not reason:
                    reason = first_str(ev_pl, ("reason",))
                break
            if ev_pt in ("task_complete", "turn_complete"):
                break
        step_status = str(st.get("status") or "").strip().upper()
        if step_status in ("CANCELED", "CANCELLED"):
            if not raw_status or raw_status.lower() in ("ok", "done", "completed", "no_tool_call"):
                raw_status = "USER_CANCELED"
            break
        if stype == "ERROR_MESSAGE" or (step_status == "ERROR" and stype in ("PLANNER_RESPONSE", "MODEL_RESPONSE", "SYSTEM")):
            if not raw_status or raw_status.lower() in ("ok", "done", "completed", "no_tool_call"):
                raw_status = "ERROR"
            if not reason:
                reason = first_str(st, ("error", "content"))[:500]
            break
        if step_status in ("ERROR", "FAILED") and stype == "GENERIC" and not raw_status and not has_payload_response:
            raw_status = "ERROR"
            if not reason:
                reason = first_str(st, ("error", "content"))[:500]
            break
        if (
            stype in ("PLANNER_RESPONSE", "MODEL_RESPONSE", "assistant")
            and step_status in ("", "DONE", "OK", "COMPLETED")
            and not st.get("error")
            and (bool(first_str(st, ("content", "text")).strip()) or bool(st.get("tool_calls")))
        ):
            # A later model invocation succeeded after any earlier transient retry error;
            # do not let a recovered mid-turn ERROR_MESSAGE mark the turn as failed.
            break

    st_low = raw_status.strip().lower()
    rs_low = reason.strip().lower()

    if st_low in _QUOTA_CODES or any(p in st_low or p in rs_low for p in _QUOTA_PHRASES):
        return "quota_exceeded", raw_status, reason
    if st_low in _STOP_CODES or any(p in st_low or p in rs_low for p in _STOP_PHRASES):
        return "stopped_by_user", raw_status, reason
    if st_low == "inactive_timeout":
        return "inactive_timeout", raw_status, (reason or "Inactive timeout")
    if st_low in _ERROR_CODES or (not st_low and rs_low):
        return "error", raw_status, reason
    return "completed", raw_status, reason


def classify_unfinalized_turn(prev_turn_steps: list, payload: dict = None, has_transcript: bool = False) -> tuple:
    outcome, raw_status, reason = extract_stop_outcome(payload or {}, prev_turn_steps)
    if outcome != "completed":
        return outcome, raw_status, reason
    done_tokens = {"completed", "complete", "ok", "done", "success"}
    if str(raw_status or "").strip().lower() in done_tokens:
        return "completed", raw_status, reason
    if isinstance(payload, dict) and str(payload.get("reason") or "").strip().lower() in done_tokens:
        return "completed", raw_status, reason
    if has_transcript and prev_turn_steps and (
        turn_steps_completed(prev_turn_steps) or turn_steps_waiting_for_user(prev_turn_steps)
    ):
        return "completed", raw_status, reason
    return "stopped_by_user", (raw_status or "USER_CANCELED"), (reason or "Stopped by user")


def finalize_run(api_base: str, key: str, run_id: str, body: dict, timeout: float) -> None:
    if not api_base or not key or not run_id:
        return
    try:
        req = urllib.request.Request(
            f"{api_base}/runs/{run_id}/finalize",
            data=json.dumps(body or {}).encode("utf-8"),
            headers=_auth_headers(key, {"Content-Type": "application/json"}),
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            resp.read()
    except Exception:
        pass


def _merge_session_meta_into_finalize_body(body: dict, session_meta: dict = None) -> dict:
    if not isinstance(session_meta, dict):
        return body
    outcome = str(body.get("outcome") or "").strip().lower()
    # A stop hook that already reports completion is the turn result. Do not
    # rewrite it from a composer row that still says "aborted".
    if session_meta.get("killed") and outcome not in ("completed", "complete", "ok", "done", "success"):
        body["killed"] = True
        if outcome == "":
            body["outcome"] = "stopped_by_user"
        if not body.get("status"):
            body["status"] = "KILLED"
        if not body.get("reason"):
            body["reason"] = "Killed"
    for key_name in ("conversation_id", "session_title", "agent_name", "agent_role", "git_repo", "git_branch", "workspace"):
        val = str(session_meta.get(key_name) or "").strip()
        if val and not body.get(key_name):
            body[key_name] = val
    return body


def finalize_from_hook(
    api_base: str,
    key: str,
    run_id: str,
    payload: dict,
    steps: list,
    timeout: float,
    session_meta: dict = None,
) -> None:
    if not api_base or not key or not run_id:
        return
    outcome, raw_status, reason = extract_stop_outcome(payload, steps)
    body = {"outcome": outcome}
    if raw_status:
        body["status"] = raw_status
    if reason:
        body["reason"] = reason
    _merge_session_meta_into_finalize_body(body, session_meta)
    finalize_run(api_base, key, run_id, body, timeout)


def finalize_unfinalized_turn(
    endpoint: str,
    api_base: str,
    key: str,
    session_id: str,
    raw_session: str,
    state_dir: str,
    prev_run_id: str,
    prev_turn_steps: list,
    payload: dict,
    harness: str,
    timeout: float,
    has_transcript: bool = False,
    session_meta: dict = None,
    client_name: str = "",
) -> None:
    from step23.harnesses.gemini.background import flush_hydrated_posttool_backgrounds

    if not prev_run_id or not api_base or not key:
        return
    meta_db = str(session_meta.get("db_path") or "") if isinstance(session_meta, dict) else ""
    span_client = resolve_otlp_client_from_hint(
        harness,
        saved_client=client_name,
        paths=(meta_db,),
        payload=payload if isinstance(payload, dict) else None,
    )
    try:
        stop_daemon(api_base, state_dir, session_id=session_id)
    except Exception:
        pass
    outcome, raw_status, reason = classify_unfinalized_turn(prev_turn_steps, payload, has_transcript=has_transcript)
    if isinstance(session_meta, dict) and session_meta.get("killed"):
        outcome = "stopped_by_user"
        raw_status = "KILLED"
        reason = "Killed"
    if state_dir and endpoint:
        try:
            flush_otel_batch(state_dir, endpoint, key, min(timeout, 2.0))
        except Exception:
            pass
    if endpoint and prev_turn_steps:
        try:
            safe_sess = sanitize_id(raw_session, 100) or "unknown"
            resp_spans = []
            if state_dir:
                resp_spans.extend(
                    collect_pending_posttool_spans(prev_turn_steps, state_dir, session_id, safe_sess, prev_run_id, span_client, "")
                )
            resp_spans.extend(collect_transcript_response_spans(prev_turn_steps, session_id, safe_sess, prev_run_id, span_client, ""))
            if resp_spans:
                export_spans(
                    endpoint,
                    key,
                    session_id,
                    prev_run_id,
                    resp_spans,
                    timeout,
                    span_client,
                    session_meta=session_meta,
                )
            if state_dir:
                base_dir_bg = (
                    daemon_state_dir(f"{harness}-agent-{safe_sess}")
                    if safe_sess != "unknown"
                    else state_dir
                )
                flush_hydrated_posttool_backgrounds(
                    state_dir,
                    prev_turn_steps,
                    endpoint,
                    api_base,
                    key,
                    session_id,
                    safe_sess,
                    prev_run_id,
                    base_dir_bg,
                    harness,
                    timeout,
                    client_name=span_client,
                )
        except Exception:
            pass
    if outcome != "completed" and endpoint:
        try:
            now_ns = int(time.time() * 1_000_000_000)
            safe_sess = sanitize_id(raw_session, 100) or "unknown"
            stop_attrs = {"gen_ai.client.status": raw_status or outcome}
            if raw_status:
                stop_attrs["gen_ai.client.termination_reason"] = raw_status
            if reason:
                stop_attrs["gen_ai.client.error"] = reason
            if isinstance(session_meta, dict) and session_meta.get("killed"):
                stop_attrs["step23.killed"] = "true"
            stop_span = make_span(
                session_id=session_id,
                raw_session=safe_sess,
                run_id=prev_run_id,
                harness=span_client,
                model="",
                hook_event="Stop",
                span_seed=f"auto_stop:{prev_run_id}:{now_ns}",
                start_ns=now_ns,
                extra_attrs=stop_attrs,
            )
            export_spans(
                endpoint,
                key,
                session_id,
                prev_run_id,
                [stop_span],
                timeout,
                span_client,
                session_meta=session_meta,
            )
        except Exception:
            pass
    body = {"outcome": outcome}
    if raw_status:
        body["status"] = raw_status
    if reason:
        body["reason"] = reason
    _merge_session_meta_into_finalize_body(body, session_meta)
    finalize_run(api_base, key, prev_run_id, body, timeout)
    clear_active_run_id(state_dir, api_base=api_base)
    if raw_session and raw_session != "unknown":
        save_conv_info(raw_session, {"run_id": prev_run_id, "finalized": True, "prompt_sent": False}, api_base=api_base)
