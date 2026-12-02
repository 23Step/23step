"""Antigravity protobuf wire decoder and conversation_summaries.db reader."""

import json
import os
import sqlite3
import urllib.error
import urllib.parse
import urllib.request

from step23.core.utils import uri_to_local_path


def _decode_proto_map(buf: bytes, depth: int = 0) -> dict:
    """Minimal protobuf wire decoder returning {field_num: [values...]}."""
    out = {}
    if not isinstance(buf, (bytes, bytearray)) or depth > 6:
        return out
    i = 0
    n = len(buf)
    while i < n:
        tag_val = 0
        shift = 0
        while i < n:
            b = buf[i]
            i += 1
            tag_val |= (b & 0x7F) << shift
            if not (b & 0x80):
                break
            shift += 7
            if shift > 35:
                return out
        field_num = tag_val >> 3
        wire_type = tag_val & 0x7
        if field_num <= 0:
            break
        if wire_type == 0:
            v = 0
            shift = 0
            while i < n:
                b = buf[i]
                i += 1
                v |= (b & 0x7F) << shift
                if not (b & 0x80):
                    break
                shift += 7
                if shift > 70:
                    return out
            out.setdefault(field_num, []).append(v)
        elif wire_type == 2:
            ln = 0
            shift = 0
            while i < n:
                b = buf[i]
                i += 1
                ln |= (b & 0x7F) << shift
                if not (b & 0x80):
                    break
                shift += 7
                if shift > 35:
                    return out
            if ln < 0 or i + ln > n:
                break
            chunk = bytes(buf[i : i + ln])
            i += ln
            out.setdefault(field_num, []).append(chunk)
        elif wire_type == 1:
            if i + 8 > n:
                break
            i += 8
        elif wire_type == 5:
            if i + 4 > n:
                break
            i += 4
        else:
            break
    return out


def _proto_str(fmap: dict, field_num: int) -> str:
    vals = fmap.get(field_num) or []
    for v in vals:
        if isinstance(v, bytes) and v:
            try:
                s = v.decode("utf-8").strip()
                if s and all(ord(c) >= 0x20 or c in "\t\n\r" for c in s):
                    return s
            except Exception:
                continue
    return ""


def _proto_int(fmap: dict, field_num: int) -> int:
    vals = fmap.get(field_num) or []
    for v in vals:
        if isinstance(v, int) and not isinstance(v, bool) and v > 0:
            return v
    return 0


def _proto_sub(fmap: dict, field_num: int, depth: int = 0) -> dict:
    vals = fmap.get(field_num) or []
    for v in vals:
        if isinstance(v, bytes) and v:
            sub = _decode_proto_map(v, depth + 1)
            if sub:
                return sub
    return {}


def parse_agy_raw_summary(blob: bytes) -> dict:
    """Extracts git repo, git branch, workspace, subagent/workflow role, and parent/root IDs from raw_summary."""
    if not blob:
        return {}
    top = _decode_proto_map(blob, 0)
    if not top:
        return {}
    out = {}
    traj_kind = _proto_int(top, 28)
    if traj_kind > 0:
        out["trajectory_kind"] = traj_kind
    ws_msg = _proto_sub(top, 9, 1)
    if ws_msg:
        ws_uri = _proto_str(ws_msg, 1) or _proto_str(ws_msg, 2)
        if ws_uri:
            out["workspace"] = uri_to_local_path(ws_uri)
        repo_msg = _proto_sub(ws_msg, 3, 2)
        if repo_msg:
            repo_slug = _proto_str(repo_msg, 1)
            if repo_slug:
                out["git_repo"] = repo_slug
        branch = _proto_str(ws_msg, 4)
        if branch:
            out["git_branch"] = branch
    cfg_msg = _proto_sub(top, 17, 1)
    if cfg_msg:
        if not out.get("workspace"):
            ws_fb = _proto_str(cfg_msg, 7)
            if ws_fb:
                out["workspace"] = uri_to_local_path(ws_fb)
        ag_cfg = _proto_sub(cfg_msg, 4, 2)
        if ag_cfg:
            ag_fb = _proto_str(ag_cfg, 1)
            if ag_fb and not out.get("agent_name"):
                out["agent_name"] = ag_fb
        parent_cid = _proto_str(cfg_msg, 5)
        if parent_cid:
            out["parent_conversation_id"] = parent_cid
        root_cid = _proto_str(cfg_msg, 6)
        if root_cid:
            out["root_conversation_id"] = root_cid
        sub_msg = _proto_sub(cfg_msg, 8, 2)
        if sub_msg:
            ag_type = _proto_str(sub_msg, 1)
            ag_role = _proto_str(sub_msg, 2)
            if ag_type:
                out["agent_name"] = ag_type
            if ag_role:
                out["agent_role"] = ag_role
        wf_msg = _proto_sub(cfg_msg, 12, 2)
        if wf_msg:
            out["is_workflow_agent"] = True
            wf_origin = _proto_sub(wf_msg, 1, 3)
            if wf_origin:
                wf_parent = _proto_str(wf_origin, 1)
                if wf_parent and not out.get("parent_conversation_id"):
                    out["parent_conversation_id"] = wf_parent
                wf_step = _proto_int(wf_origin, 2)
                if wf_step > 0:
                    out["parent_step_index"] = wf_step
                wf_role = _proto_str(wf_origin, 4)
                if wf_role and not out.get("agent_role"):
                    out["agent_role"] = wf_role
                wf_tc = _proto_sub(wf_origin, 3, 4)
                if wf_tc:
                    wf_tid = _proto_str(wf_tc, 1)
                    if wf_tid:
                        out["parent_tool_id"] = wf_tid
    return out


def resolve_agy_summary_db_path(transcript_path: str = "", explicit_db: str = "") -> str:
    if explicit_db:
        exp = os.path.expanduser(explicit_db.strip())
        return exp if os.path.isfile(exp) else ""
    if "STEP23_AGY_SUMMARY_DB" in os.environ:
        env_db = os.environ.get("STEP23_AGY_SUMMARY_DB", "").strip()
        if not env_db or env_db.lower() == "none":
            return ""
        exp = os.path.expanduser(env_db)
        return exp if os.path.isfile(exp) else ""
    if transcript_path:
        tp = os.path.expanduser(transcript_path.strip())
        marker = f"{os.sep}brain{os.sep}"
        idx = tp.find(marker)
        if idx > 0:
            cand = os.path.join(tp[:idx], "conversation_summaries.db")
            if os.path.isfile(cand):
                return cand
        return ""
    if "STEP23_STATE_DIR" in os.environ or "STEP23_STATE_ROOT" in os.environ:
        return ""
    for root_name in ("antigravity", "antigravity-cli", "antigravity-ide"):
        cand = os.path.expanduser(f"~/.gemini/{root_name}/conversation_summaries.db")
        if os.path.isfile(cand):
            return cand
    return ""


def read_antigravity_conv_summary(conv_id: str, transcript_path: str = "", explicit_db: str = "") -> dict:
    """Reads live conversation status & metadata from Antigravity's SQLite index."""
    cid = (conv_id or "").strip()
    if not cid or cid == "unknown":
        return {}
    db_path = resolve_agy_summary_db_path(transcript_path=transcript_path, explicit_db=explicit_db)
    if not db_path:
        return {}
    try:
        import sqlite3
    except Exception:
        return {}

    row = None
    for q_suffix in ("mode=ro", "immutable=1"):
        conn = None
        try:
            uri = "file:" + urllib.request.pathname2url(os.path.abspath(db_path)) + "?" + q_suffix
            conn = sqlite3.connect(uri, uri=True, timeout=0.4)
            cur = conn.cursor()
            row = cur.execute(
                "SELECT conversation_id, title, step_count, last_modified_time, workspace_uris, status, "
                "agent_name, parent_conversation_id, nesting_depth, not_fully_idle, killed, "
                "last_user_input_step_index, raw_summary "
                "FROM conversation_summaries WHERE conversation_id = ? LIMIT 1",
                (cid,),
            ).fetchone()
            conn.close()
            break
        except Exception:
            if conn is not None:
                try:
                    conn.close()
                except Exception:
                    pass
            continue

    if not row:
        return {}

    out = {
        "conversation_id": str(row[0] or cid).strip(),
        "session_title": str(row[1] or "").strip(),
        "step_count": int(row[2] or 0),
        "last_modified_time": str(row[3] or "").strip(),
        "status": str(row[5] or "").strip(),
        "agent_name": str(row[6] or "").strip(),
        "parent_conversation_id": str(row[7] or "").strip(),
        "nesting_depth": int(row[8] or 0),
        "not_fully_idle": bool(row[9]),
        "killed": bool(row[10]),
        "last_user_input_step_index": int(row[11]) if row[11] is not None else -1,
        "db_path": db_path,
    }
    raw_ws = str(row[4] or "").strip()
    if raw_ws.startswith("["):
        try:
            ws_list = json.loads(raw_ws)
            if isinstance(ws_list, list) and ws_list:
                first_ws = uri_to_local_path(str(ws_list[0] or ""))
                if first_ws:
                    out["workspace"] = first_ws
        except Exception:
            pass
    if isinstance(row[12], (bytes, bytearray)) and row[12]:
        proto_meta = parse_agy_raw_summary(bytes(row[12]))
        for k in ("git_repo", "git_branch", "workspace", "agent_role", "root_conversation_id", "parent_tool_id"):
            if proto_meta.get(k) and not out.get(k):
                out[k] = proto_meta[k]
        for k_int in ("parent_step_index", "trajectory_kind"):
            if proto_meta.get(k_int):
                out[k_int] = int(proto_meta[k_int])
        if proto_meta.get("is_workflow_agent"):
            out["is_workflow_agent"] = True
        if proto_meta.get("agent_name") and not out.get("agent_name"):
            out["agent_name"] = proto_meta["agent_name"]
        if proto_meta.get("parent_conversation_id") and not out.get("parent_conversation_id"):
            out["parent_conversation_id"] = proto_meta["parent_conversation_id"]
        if (
            not out.get("parent_conversation_id")
            and out.get("root_conversation_id")
            and out["root_conversation_id"] != out["conversation_id"]
            and (out.get("agent_name") or out.get("is_workflow_agent") or out.get("trajectory_kind") == 8)
        ):
            out["parent_conversation_id"] = out["root_conversation_id"]
    return out
