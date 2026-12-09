"""Cross-harness session metadata resolution (conversation summary DB + payload + local git)."""

import os
import time

from step23.core.state import load_conv_info, resolve_local_git_meta
from step23.core.utils import first_str
from step23.harnesses import read_harness_conv_summary


def _db_meta_is_running(db_meta: dict, started_at: float = 0.0) -> bool:
    if not isinstance(db_meta, dict) or not (db_meta.get("status") or db_meta.get("not_fully_idle")):
        return False
    if db_meta.get("killed"):
        return False
    st = str(db_meta.get("status") or "").strip().upper()
    if (
        db_meta.get("is_running")
        or db_meta.get("not_fully_idle")
        or st in ("CASCADE_RUN_STATUS_RUNNING", "CURSOR_STATUS_RUNNING", "RUNNING")
    ):
        return True
    upd_sec = float(db_meta.get("updated_at_sec") or 0.0)
    if st.startswith("CURSOR_STATUS_") and started_at > 0 and upd_sec > 0:
        if upd_sec < (started_at - 1.0) and (time.time() - started_at) < 10.0:
            return True
    return False


def resolve_session_meta(
    raw_session: str,
    transcript_path: str = "",
    payload: dict = None,
    existing_conv_info: dict = None,
    harness: str = "",
) -> dict:
    meta = {}
    if raw_session and raw_session != "unknown":
        meta["conversation_id"] = raw_session
    if isinstance(existing_conv_info, dict):
        for k in ("session_title", "agent_name", "agent_role", "git_repo", "git_branch", "workspace", "parent_conversation_id", "parent_tool_id"):
            if existing_conv_info.get(k):
                meta[k] = str(existing_conv_info[k]).strip()
        if existing_conv_info.get("is_workflow_agent"):
            meta["is_workflow_agent"] = True
        if existing_conv_info.get("parent_step_index"):
            try:
                meta["parent_step_index"] = int(existing_conv_info["parent_step_index"])
            except Exception:
                pass
        if existing_conv_info.get("killed"):
            meta["killed"] = True
        if not harness and existing_conv_info.get("harness"):
            harness = str(existing_conv_info["harness"]).strip()

    db_meta = read_harness_conv_summary(raw_session, harness=harness, transcript_path=transcript_path)
    if db_meta:
        for k in ("conversation_id", "session_title", "agent_name", "agent_role", "git_repo", "git_branch", "workspace", "parent_conversation_id", "parent_tool_id", "status", "db_path", "model", "reasoning_effort"):
            if db_meta.get(k):
                meta[k] = db_meta[k]
        if db_meta.get("is_workflow_agent"):
            meta["is_workflow_agent"] = True
        if db_meta.get("parent_step_index"):
            meta["parent_step_index"] = int(db_meta["parent_step_index"])
        if "nesting_depth" in db_meta:
            meta["nesting_depth"] = db_meta["nesting_depth"]
        if "last_user_input_step_index" in db_meta:
            meta["last_user_input_step_index"] = db_meta["last_user_input_step_index"]
        if db_meta.get("killed"):
            meta["killed"] = True
        elif db_meta.get("status") or "killed" in db_meta:
            # The live composer row wins. A killed flag saved for the previous
            # turn must not follow into a later turn the DB does not mark killed.
            meta.pop("killed", None)
        if db_meta.get("not_fully_idle"):
            meta["not_fully_idle"] = True
        elif db_meta.get("status") or "not_fully_idle" in db_meta:
            meta.pop("not_fully_idle", None)
    parent_cid = first_str(meta, ("parent_conversation_id",))
    if parent_cid and parent_cid != raw_session and not meta.get("session_title"):
        parent_db = read_harness_conv_summary(
            parent_cid,
            harness=harness,
            transcript_path=transcript_path,
            explicit_db=db_meta.get("db_path", "") if isinstance(db_meta, dict) else "",
        )
        if parent_db.get("session_title"):
            meta["session_title"] = parent_db["session_title"]
        else:
            parent_cinfo = load_conv_info(parent_cid)
            if first_str(parent_cinfo, ("session_title",)):
                meta["session_title"] = first_str(parent_cinfo, ("session_title",))

    if isinstance(payload, dict):
        p_agent = first_str(payload, ("subagent_type", "subagentType", "agent_type", "agentType", "agent_name", "agentName"))
        if p_agent and not meta.get("agent_name"):
            meta["agent_name"] = p_agent
        p_role = first_str(payload, ("agent_role", "agentRole", "role"))
        if p_role and not meta.get("agent_role"):
            meta["agent_role"] = p_role
        p_title = first_str(payload, ("conversation_title", "conversationTitle", "session_title", "sessionTitle"))
        if p_title and not meta.get("session_title"):
            meta["session_title"] = p_title

    if not meta.get("git_repo") or not meta.get("git_branch") or not meta.get("workspace"):
        hint_dir = meta.get("workspace") or first_str(payload or {}, ("cwd", "workspace", "workspaceRoot", "projectDir"))
        if not hint_dir and isinstance(payload, dict):
            for list_key in ("workspace_roots", "workspaceRoots", "workspacePaths", "workspace_paths"):
                vals = payload.get(list_key)
                if isinstance(vals, list):
                    for item in vals:
                        if isinstance(item, str) and item.strip():
                            hint_dir = item.strip()
                            break
                if hint_dir:
                    break
        if not hint_dir:
            hint_dir = (
                os.environ.get("CURSOR_PROJECT_DIR", "").strip()
                or os.environ.get("CLAUDE_PROJECT_DIR", "").strip()
            )
        local_git = resolve_local_git_meta(hint_dir)
        for k in ("git_repo", "git_branch", "workspace"):
            if local_git.get(k) and not meta.get(k):
                meta[k] = local_git[k]
    return meta


def _infer_conv_id_from_session(session_id: str) -> str:
    s = (session_id or "").strip()
    for prefix in ("gemini-agent-", "claude-agent-", "codex-agent-", "openrouter-agent-", "cursor-agent-"):
        if s.startswith(prefix):
            return s[len(prefix) :]
    return ""
