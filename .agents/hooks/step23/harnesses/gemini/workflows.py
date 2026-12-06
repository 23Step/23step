"""Antigravity run_workflow parallel agent discovery, parent run resolution, and subagent metadata parsing."""

import glob
import json
import os
import time

from step23.core.auth import api_base_url
from step23.core.markers import read_last_run_id
from step23.core.otlp import export_spans, make_span, resolve_otlp_client_from_hint
from step23.core.session import resolve_session_meta
from step23.core.state import (
    daemon_state_dir,
    load_conv_info,
    read_json_file,
    save_conv_info,
    state_root_dir,
)
from step23.core.utils import first_str, sanitize_id
from step23.harnesses.gemini.tools import _SUBAGENT_CREATED_RE, _WORKFLOW_AGENT_LOG_LINE_RE


def _parse_workflow_agents_from_text(text: str) -> list:
    if not text or "[agent:" not in text:
        return []
    out = []
    seen = set()
    for m in _WORKFLOW_AGENT_LOG_LINE_RE.finditer(text):
        ag_type = (m.group(1) or "").strip()
        ag_role = (m.group(2) or "").strip()
        child_conv = (m.group(3) or "").strip()
        if not child_conv or child_conv in seen:
            continue
        seen.add(child_conv)
        out.append({"conversation_id": child_conv, "agent_name": ag_type, "agent_role": ag_role})
    return out


def _resolve_parent_workflow_run_id(
    parent_cid: str,
    harness: str,
    api_base: str,
    parent_tool_id: str = "",
    parent_step_idx: int = 0,
    child_conv: str = "",
) -> str:
    if not parent_cid or parent_cid == "unknown":
        return ""
    parent_sess = f"{harness}-agent-{sanitize_id(parent_cid, 100)}"
    parent_sdir = daemon_state_dir(parent_sess)
    bg_tasks_dir = os.path.join(parent_sdir, "bg_tasks")
    want_tid = f"task-{parent_step_idx}" if parent_step_idx > 0 else ""
    fallback_wf_rid = ""
    if os.path.isdir(bg_tasks_dir):
        for bpath in sorted(glob.glob(os.path.join(bg_tasks_dir, "*.json"))):
            spec = read_json_file(bpath)
            if not spec or first_str(spec, ("bg_kind",)) != "workflow":
                continue
            bg_rid = first_str(spec, ("bg_run_id",))
            if not bg_rid:
                continue
            if parent_tool_id and first_str(spec, ("tool_use_id",)) == parent_tool_id:
                return bg_rid
            if want_tid and first_str(spec, ("safe_tid",)) == want_tid:
                return bg_rid
            lpath = first_str(spec, ("log_path",))
            if child_conv and lpath and os.path.isfile(lpath):
                try:
                    with open(lpath, "r", encoding="utf-8", errors="replace") as lf:
                        if f"({child_conv})" in lf.read(65536):
                            return bg_rid
                except Exception:
                    pass
            if not spec.get("finalized"):
                fallback_wf_rid = bg_rid
    if fallback_wf_rid:
        return fallback_wf_rid
    p_info = load_conv_info(parent_cid, api_base=api_base)
    return first_str(p_info, ("run_id",)) or read_last_run_id(parent_sdir, api_base=api_base)


def _resolve_workflow_child_from_task_logs(raw_conv: str, harness: str, api_base: str, transcript_path: str = "") -> dict:
    if not raw_conv or raw_conv == "unknown":
        return {}
    uid = os.getuid() if hasattr(os, "getuid") else 0
    pattern = os.path.join(state_root_dir(), f"s23-{uid}-conv-*.json")
    now = time.time()
    norm_api = (api_base or "").strip().rstrip("/")
    for path in glob.glob(pattern):
        try:
            if (now - os.path.getmtime(path)) > 3600.0:
                continue
            data = read_json_file(path)
            if not isinstance(data, dict):
                continue
            saved_api = str(data.get("api_base") or "").strip().rstrip("/")
            if norm_api and saved_api and saved_api != norm_api:
                continue
            p_conv = first_str(data, ("conversation_id",))
            p_sess = first_str(data, ("session_id",))
            if not p_conv or p_conv == raw_conv or not p_sess:
                continue
            bg_dir = os.path.join(daemon_state_dir(p_sess), "bg_tasks")
            if not os.path.isdir(bg_dir):
                continue
            for bpath in glob.glob(os.path.join(bg_dir, "*.json")):
                spec = read_json_file(bpath)
                if not spec or first_str(spec, ("bg_kind",)) != "workflow":
                    continue
                lpath = first_str(spec, ("log_path",))
                if not lpath or not os.path.isfile(lpath):
                    continue
                with open(lpath, "r", encoding="utf-8", errors="replace") as lf:
                    chunk = lf.read(131072)
                if f"({raw_conv})" not in chunk:
                    continue
                for item in _parse_workflow_agents_from_text(chunk):
                    if item["conversation_id"] == raw_conv:
                        return {
                            "parent_conversation_id": p_conv,
                            "parent_run_id": first_str(spec, ("bg_run_id", "parent_run_id")) or first_str(data, ("run_id",)),
                            "agent_name": item["agent_name"],
                            "agent_role": item["agent_role"],
                            "session_title": first_str(data, ("session_title",)),
                            "is_workflow_agent": True,
                        }
        except Exception:
            continue
    if transcript_path and (os.sep + "brain" + os.sep) in transcript_path:
        brain_root = transcript_path.split(os.sep + "brain" + os.sep, 1)[0] + os.sep + "brain"
        for lpath in glob.glob(os.path.join(brain_root, "*", ".system_generated", "tasks", "*.log")):
            try:
                if (now - os.path.getmtime(lpath)) > 3600.0:
                    continue
                rel = os.path.relpath(lpath, brain_root)
                p_conv = rel.split(os.sep, 1)[0]
                if not p_conv or p_conv == raw_conv:
                    continue
                with open(lpath, "r", encoding="utf-8", errors="replace") as lf:
                    chunk = lf.read(131072)
                if f"({raw_conv})" not in chunk:
                    continue
                for item in _parse_workflow_agents_from_text(chunk):
                    if item["conversation_id"] == raw_conv:
                        p_info = load_conv_info(p_conv, api_base=api_base)
                        p_rid = _resolve_parent_workflow_run_id(p_conv, harness, api_base, child_conv=raw_conv)
                        return {
                            "parent_conversation_id": p_conv,
                            "parent_run_id": p_rid or first_str(p_info, ("run_id",)),
                            "agent_name": item["agent_name"],
                            "agent_role": item["agent_role"],
                            "session_title": first_str(p_info, ("session_title",)),
                            "is_workflow_agent": True,
                        }
            except Exception:
                continue
    return {}


def _sync_workflow_child_agents_from_spec(spec: dict, key: str, extra_text: str = "") -> None:
    if not spec or first_str(spec, ("bg_kind",)) != "workflow":
        return
    chunks = []
    lpath = first_str(spec, ("log_path",))
    if lpath and os.path.isfile(lpath):
        try:
            with open(lpath, "r", encoding="utf-8", errors="replace") as lf:
                chunks.append(lf.read(131072))
        except Exception:
            pass
    if extra_text:
        chunks.append(extra_text)
    if not chunks:
        return
    agents = _parse_workflow_agents_from_text("\n".join(chunks))
    if not agents:
        return
    parent_conv = first_str(spec, ("parent_conv",))
    link_rid = first_str(spec, ("bg_run_id",)) or first_str(spec, ("parent_run_id",))
    if not link_rid:
        return
    endpoint = first_str(spec, ("endpoint",)) or "https://api.23step.com"
    api_base = first_str(spec, ("api_base",)) or api_base_url(endpoint)
    harness = first_str(spec, ("harness",)) or "gemini"
    parent_info = load_conv_info(parent_conv, api_base=api_base) if parent_conv else {}
    parent_title = first_str(parent_info, ("session_title",))
    base_client = resolve_otlp_client_from_hint(
        harness,
        saved_client=first_str(spec, ("client_name",)) or first_str(parent_info, ("client_name",)),
        paths=(first_str(spec, ("parent_transcript_path",)), lpath),
    )
    for item in agents:
        child_conv = item["conversation_id"]
        if not child_conv or child_conv == parent_conv:
            continue
        existing = load_conv_info(child_conv, api_base=api_base)
        child_client = resolve_otlp_client_from_hint(
            harness,
            saved_client=first_str(existing, ("client_name",)) or base_client,
            paths=(first_str(existing, ("transcript_path",)), first_str(spec, ("parent_transcript_path",)), lpath),
        )
        patch = {
            "is_background": True,
            "is_workflow_agent": True,
            "background_kind": "subagent",
            "parent_conversation_id": parent_conv,
            "agent_name": item["agent_name"] or first_str(existing, ("agent_name",)),
            "agent_role": item["agent_role"] or first_str(existing, ("agent_role",)),
        }
        if child_client and child_client != "gemini" and not first_str(existing, ("client_name",)):
            patch["client_name"] = child_client
        if parent_title and not first_str(existing, ("session_title",)):
            patch["session_title"] = parent_title
        if not first_str(existing, ("previous_run_id",)):
            patch["previous_run_id"] = link_rid
        save_conv_info(child_conv, patch, api_base=api_base)
        child_rid = first_str(existing, ("run_id",))
        if child_rid and key and (not existing.get("is_background") or not first_str(existing, ("previous_run_id",))):
            child_sess = first_str(existing, ("session_id",)) or f"{harness}-agent-{sanitize_id(child_conv, 100)}"
            s_meta = resolve_session_meta(child_conv, existing_conv_info=load_conv_info(child_conv, api_base=api_base), harness=harness)
            link_span = make_span(
                session_id=child_sess,
                raw_session=sanitize_id(child_conv, 100),
                run_id=child_rid,
                harness=child_client,
                model="",
                hook_event="SessionStart",
                span_seed=f"wf_child_link:{child_conv}",
                start_ns=time.time_ns(),
                extra_attrs={"gen_ai.operation.name": "session"},
            )
            try:
                export_spans(
                    endpoint,
                    key,
                    child_sess,
                    child_rid,
                    [link_span],
                    2.0,
                    child_client,
                    previous_run_id=first_str(existing, ("previous_run_id",)) or link_rid,
                    is_background=True,
                    background_kind="subagent",
                    session_meta=s_meta,
                )
            except Exception:
                pass


def _parse_created_subagent_meta(result_str: str) -> tuple:
    m_hdr = _SUBAGENT_CREATED_RE.match(result_str or "")
    if not m_hdr:
        return "", ""
    raw_json = m_hdr.group(1).strip()
    try:
        meta = json.loads(raw_json)
        if isinstance(meta, dict):
            return first_str(meta, ("conversationId", "conversation_id")), first_str(
                meta, ("logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path")
            )
    except Exception:
        pass
    # Handle trailing system notes after the closing brace if present.
    end_brace = raw_json.find("}")
    if end_brace > 0:
        try:
            meta = json.loads(raw_json[: end_brace + 1])
            if isinstance(meta, dict):
                return first_str(meta, ("conversationId", "conversation_id")), first_str(
                    meta, ("logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path")
                )
        except Exception:
            pass
    return "", ""
