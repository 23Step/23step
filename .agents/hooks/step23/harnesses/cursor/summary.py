"""Cursor SQLite state database (state.vscdb / workspaceStorage) conversation summary reader."""

import json
import os
import platform

from step23.core.sqlite_ro import _query_sqlite_ro_one
from step23.core.state import read_json_file, resolve_local_git_meta
from step23.core.utils import first_str, uri_to_local_path


def _resolve_cursor_user_dir() -> str:
    sys_name = platform.system().lower()
    if sys_name == "darwin":
        return os.path.expanduser("~/Library/Application Support/Cursor/User")
    if sys_name == "windows":
        app_data = os.environ.get("APPDATA", "").strip()
        return os.path.join(app_data, "Cursor", "User") if app_data else ""
    return os.path.expanduser("~/.config/Cursor/User")


def resolve_cursor_db_paths(explicit_state_db: str = "", explicit_search_db: str = "") -> tuple:
    state_db = ""
    search_db = ""
    tracking_db = ""
    ws_storage_dir = ""

    has_explicit_env = (
        bool(explicit_state_db or explicit_search_db)
        or "STEP23_CURSOR_STATE_DB" in os.environ
        or "STEP23_CURSOR_SEARCH_DB" in os.environ
        or "STEP23_CURSOR_TRACKING_DB" in os.environ
    )
    if not has_explicit_env and ("STEP23_STATE_DIR" in os.environ or "STEP23_STATE_ROOT" in os.environ):
        return "", "", "", ""

    user_dir = _resolve_cursor_user_dir() if not has_explicit_env else ""

    if explicit_state_db:
        exp = os.path.expanduser(explicit_state_db.strip())
        if os.path.isfile(exp):
            state_db = exp
    elif "STEP23_CURSOR_STATE_DB" in os.environ:
        env_st = os.environ.get("STEP23_CURSOR_STATE_DB", "").strip()
        if env_st and env_st.lower() != "none":
            exp = os.path.expanduser(env_st)
            if os.path.isfile(exp):
                state_db = exp
    elif user_dir:
        cand = os.path.join(user_dir, "globalStorage", "state.vscdb")
        if os.path.isfile(cand):
            state_db = cand

    if explicit_search_db:
        exp = os.path.expanduser(explicit_search_db.strip())
        if os.path.isfile(exp):
            search_db = exp
    elif "STEP23_CURSOR_SEARCH_DB" in os.environ:
        env_sr = os.environ.get("STEP23_CURSOR_SEARCH_DB", "").strip()
        if env_sr and env_sr.lower() != "none":
            exp = os.path.expanduser(env_sr)
            if os.path.isfile(exp):
                search_db = exp
    elif state_db:
        cand = os.path.join(os.path.dirname(state_db), "conversation-search.db")
        if os.path.isfile(cand):
            search_db = cand
    elif user_dir:
        cand = os.path.join(user_dir, "globalStorage", "conversation-search.db")
        if os.path.isfile(cand):
            search_db = cand

    if "STEP23_CURSOR_TRACKING_DB" in os.environ:
        env_tr = os.environ.get("STEP23_CURSOR_TRACKING_DB", "").strip()
        if env_tr and env_tr.lower() != "none":
            exp = os.path.expanduser(env_tr)
            if os.path.isfile(exp):
                tracking_db = exp
    elif not has_explicit_env:
        cand = os.path.expanduser("~/.cursor/ai-tracking/ai-code-tracking.db")
        if os.path.isfile(cand):
            tracking_db = cand

    if "STEP23_CURSOR_WORKSPACE_STORAGE_DIR" in os.environ:
        env_ws = os.environ.get("STEP23_CURSOR_WORKSPACE_STORAGE_DIR", "").strip()
        if env_ws and env_ws.lower() != "none":
            exp = os.path.expanduser(env_ws)
            if os.path.isdir(exp):
                ws_storage_dir = exp
    elif state_db:
        cand = os.path.join(os.path.dirname(os.path.dirname(state_db)), "workspaceStorage")
        if os.path.isdir(cand):
            ws_storage_dir = cand
    elif user_dir:
        cand = os.path.join(user_dir, "workspaceStorage")
        if os.path.isdir(cand):
            ws_storage_dir = cand

    return state_db, search_db, tracking_db, ws_storage_dir


def read_cursor_conv_summary(
    conv_id: str,
    explicit_state_db: str = "",
    explicit_search_db: str = "",
) -> dict:
    """Reads live Cursor composer/cloud-agent status & metadata from state.vscdb and conversation-search.db."""
    cid = (conv_id or "").strip()
    if not cid or cid == "unknown":
        return {}
    state_db, search_db, tracking_db, ws_storage_dir = resolve_cursor_db_paths(
        explicit_state_db=explicit_state_db,
        explicit_search_db=explicit_search_db,
    )
    if not state_db and not search_db and not tracking_db:
        return {}

    out = {}
    updated_ms = 0

    if search_db:
        s_row = _query_sqlite_ro_one(
            search_db,
            "SELECT COALESCE(source, ''), COALESCE(title, ''), COALESCE(branches, ''), COALESCE(updated_at, 0) "
            "FROM conversations WHERE id = ? ORDER BY updated_at DESC LIMIT 1",
            (cid,),
        )
        if s_row:
            out["conversation_id"] = cid
            if s_row[0] == "cloud-cache" or cid.startswith("bc-"):
                out["agent_name"] = "cloud-agent"
            if str(s_row[1] or "").strip():
                out["session_title"] = str(s_row[1]).strip()
            raw_br = str(s_row[2] or "").strip()
            if raw_br:
                if raw_br.startswith("["):
                    try:
                        br_list = json.loads(raw_br)
                        if isinstance(br_list, list) and br_list and str(br_list[0]).strip():
                            out["git_branch"] = str(br_list[0]).strip()
                    except Exception:
                        pass
                else:
                    first_br = raw_br.replace(",", " ").split()
                    if first_br:
                        out["git_branch"] = first_br[0].strip()
            try:
                updated_ms = max(updated_ms, int(s_row[3] or 0))
            except Exception:
                pass

    if state_db:
        h_row = _query_sqlite_ro_one(
            state_db,
            "SELECT COALESCE(workspaceId, ''), COALESCE(lastUpdatedAt, COALESCE(createdAt, 0)), "
            "COALESCE(isSubagent, 0), COALESCE(subagentTypeName, ''), COALESCE(value, '') "
            "FROM composerHeaders WHERE composerId = ? LIMIT 1",
            (cid,),
        )
        if h_row:
            out["conversation_id"] = cid
            ws_id = str(h_row[0] or "").strip()
            if ws_id and ws_storage_dir:
                ws_json = os.path.join(ws_storage_dir, ws_id, "workspace.json")
                if os.path.isfile(ws_json):
                    ws_doc = read_json_file(ws_json)
                    ws_uri = first_str(ws_doc, ("folder", "workspace"))
                    if ws_uri:
                        out["workspace"] = uri_to_local_path(ws_uri)
            try:
                updated_ms = max(updated_ms, int(h_row[1] or 0))
            except Exception:
                pass
            if h_row[2]:
                out["is_subagent"] = True
                if not out.get("agent_name"):
                    out["agent_name"] = str(h_row[3] or "").strip() or "subagent"
            elif str(h_row[3] or "").strip():
                out["agent_name"] = str(h_row[3]).strip()
            if str(h_row[4] or "").strip():
                try:
                    hv = json.loads(h_row[4])
                    if isinstance(hv, dict):
                        if first_str(hv, ("name",)):
                            out["session_title"] = first_str(hv, ("name",))
                        if first_str(hv, ("parentComposerId",)):
                            out["parent_conversation_id"] = first_str(hv, ("parentComposerId",))
                except Exception:
                    pass

        kv_row = _query_sqlite_ro_one(
            state_db,
            "SELECT value FROM cursorDiskKV WHERE key = ? LIMIT 1",
            ("composerData:" + cid,),
        )
        if kv_row and kv_row[0]:
            try:
                raw_kv = kv_row[0].decode("utf-8", errors="replace") if isinstance(kv_row[0], (bytes, bytearray)) else str(kv_row[0])
                comp = json.loads(raw_kv)
            except Exception:
                comp = None
            if isinstance(comp, dict):
                out["conversation_id"] = cid
                if first_str(comp, ("name",)):
                    out["session_title"] = first_str(comp, ("name",))
                if first_str(comp, ("activeBranchName",)) and not out.get("git_branch"):
                    out["git_branch"] = first_str(comp, ("activeBranchName",))
                mc = comp.get("modelConfig")
                if isinstance(mc, dict) and first_str(mc, ("modelName",)):
                    out["model"] = first_str(mc, ("modelName",))
                sub_info = comp.get("subagentInfo") if isinstance(comp.get("subagentInfo"), dict) else {}
                p_cid = first_str(comp, ("parentComposerId",)) or first_str(sub_info, ("parentComposerId",))
                if p_cid:
                    out["parent_conversation_id"] = p_cid
                sub_t = first_str(sub_info, ("subagentTypeName",))
                if sub_t:
                    out["agent_name"] = sub_t
                sub_desc = first_str(sub_info, ("description",))
                if sub_desc and not out.get("agent_role"):
                    out["agent_role"] = sub_desc
                for ts_k in ("lastUpdatedAt", "createdAt"):
                    try:
                        updated_ms = max(updated_ms, int(comp.get(ts_k) or 0))
                    except Exception:
                        pass

                gen_ids = comp.get("generatingBubbleIds")
                gen_cnt = len(gen_ids) if isinstance(gen_ids, list) else 0
                raw_status = first_str(comp, ("status",)).lower()
                hdrs = comp.get("fullConversationHeadersOnly")
                last_btype = 0
                if isinstance(hdrs, list) and hdrs:
                    last_h = hdrs[-1]
                    if isinstance(last_h, dict):
                        try:
                            last_btype = int(last_h.get("type") or 0)
                        except Exception:
                            last_btype = 0
                # NAL agent turns keep status "aborted" and set unfinishedRunAt
                # for the whole turn. A real abort clears unfinishedRunAt.
                unfinished_ms = 0
                try:
                    unfinished_ms = int(comp.get("unfinishedRunAt") or 0)
                except (TypeError, ValueError):
                    unfinished_ms = 0
                abort_status = raw_status in ("aborted", "cancelled", "canceled", "killed")
                in_progress = abort_status and unfinished_ms > 0
                is_killed = abort_status and not in_progress
                is_running = (
                    gen_cnt > 0
                    or in_progress
                    or raw_status in ("running", "generating", "in_progress")
                    or (last_btype == 1 and not is_killed and raw_status not in ("aborted", "stopped", "error"))
                )
                out["is_running"] = is_running
                out["status"] = "CURSOR_STATUS_RUNNING" if is_running else ("CURSOR_STATUS_" + (raw_status.upper() or "IDLE"))
                if is_killed:
                    out["killed"] = True
                out["db_path"] = state_db

        if not out.get("status"):
            ra_row = _query_sqlite_ro_one(
                state_db,
                "SELECT COALESCE(updatedAtMs, 0), COALESCE(value, '') FROM remoteAgentHeaders WHERE sessionId = ? LIMIT 1",
                (cid,),
            )
            if ra_row:
                out["conversation_id"] = cid
                try:
                    updated_ms = max(updated_ms, int(ra_row[0] or 0))
                except Exception:
                    pass
                try:
                    rv = json.loads(str(ra_row[1] or "{}"))
                except Exception:
                    rv = {}
                if isinstance(rv, dict):
                    if first_str(rv, ("title", "name")) and not out.get("session_title"):
                        out["session_title"] = first_str(rv, ("title", "name"))
                    if first_str(rv, ("branchName",)) and not out.get("git_branch"):
                        out["git_branch"] = first_str(rv, ("branchName",))
                    ra_st = first_str(rv, ("status",)).lower()
                    if ra_st:
                        ra_run = ra_st in ("running", "starting", "in_progress", "queued")
                        out["is_running"] = ra_run
                        out["status"] = "CURSOR_STATUS_RUNNING" if ra_run else ("CURSOR_STATUS_" + ra_st.upper())
                        if ra_st in ("aborted", "stopped", "cancelled", "canceled", "killed"):
                            out["killed"] = True

    if tracking_db:
        t_row = _query_sqlite_ro_one(
            tracking_db,
            "SELECT COALESCE(title, ''), COALESCE(model, ''), COALESCE(updatedAt, 0) "
            "FROM conversation_summaries WHERE conversationId = ? LIMIT 1",
            (cid,),
        )
        if t_row:
            out["conversation_id"] = cid
            if str(t_row[0] or "").strip() and not out.get("session_title"):
                out["session_title"] = str(t_row[0]).strip()
            if str(t_row[1] or "").strip() and not out.get("model"):
                out["model"] = str(t_row[1]).strip()
            try:
                updated_ms = max(updated_ms, int(t_row[2] or 0))
            except Exception:
                pass

    if updated_ms > 0:
        out["updated_at_sec"] = updated_ms / 1000.0
    if out.get("workspace") and (not out.get("git_repo") or not out.get("git_branch")):
        gm = resolve_local_git_meta(out["workspace"])
        for gk in ("git_repo", "git_branch"):
            if gm.get(gk) and not out.get(gk):
                out[gk] = gm[gk]
    return out
