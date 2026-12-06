"""OpenAI Codex SQLite state database conversation summary reader."""

import json
import os

from step23.core.sqlite_ro import _query_sqlite_ro_all, _query_sqlite_ro_one
from step23.core.state import _parse_git_remote_slug, resolve_local_git_meta


def _find_latest_codex_state_db(codex_dir: str) -> str:
    if not codex_dir or not os.path.isdir(codex_dir):
        return ""
    best_path = ""
    best_num = -1
    try:
        for name in os.listdir(codex_dir):
            if not (name.startswith("state_") and name.endswith(".sqlite")):
                continue
            mid = name[len("state_") : -len(".sqlite")]
            try:
                num = int(mid)
            except ValueError:
                num = 0
            if num > best_num:
                best_num = num
                best_path = os.path.join(codex_dir, name)
    except Exception:
        pass
    return best_path


def read_codex_conv_summary(conv_id: str, transcript_path: str = "", explicit_db: str = "") -> dict:
    cid = (conv_id or "").strip()
    if not cid or cid == "unknown":
        return {}
    codex_dir = os.path.expanduser(
        os.environ.get("STEP23_CODEX_DIR", "").strip()
        or os.environ.get("CODEX_HOME", "").strip()
        or "~/.codex"
    )
    if transcript_path:
        tp = os.path.abspath(os.path.expanduser(transcript_path.strip()))
        marker = os.sep + "sessions" + os.sep
        if marker in tp:
            cand_root = tp.split(marker, 1)[0]
            if os.path.isdir(cand_root):
                codex_dir = cand_root
    explicit_db = os.path.expanduser(explicit_db.strip()) if explicit_db else ""
    has_explicit_db = bool(explicit_db and os.path.isfile(explicit_db))
    if not os.path.isdir(codex_dir):
        if has_explicit_db:
            codex_dir = os.path.dirname(os.path.abspath(explicit_db))
        else:
            return {}

    out = {}
    idx_path = os.path.join(codex_dir, "session_index.jsonl")
    if os.path.isfile(idx_path):
        try:
            with open(idx_path, "r", encoding="utf-8", errors="replace") as f:
                for raw_ln in f:
                    ln = raw_ln.strip()
                    if not ln or cid not in ln:
                        continue
                    try:
                        row = json.loads(ln)
                    except Exception:
                        continue
                    if isinstance(row, dict) and str(row.get("id") or "").strip() == cid:
                        tname = str(row.get("thread_name") or "").strip()
                        if tname:
                            out["conversation_id"] = cid
                            out["session_title"] = tname
        except Exception:
            pass

    state_db = explicit_db if (explicit_db and os.path.isfile(explicit_db)) else _find_latest_codex_state_db(codex_dir)
    if state_db:
        out["db_path"] = state_db
        cols_rows = _query_sqlite_ro_all(state_db, "PRAGMA table_info(threads)", ())
        col_set = {str(r[1]).lower() for r in (cols_rows or []) if len(r) > 1}
        if "id" in col_set:
            def _col(c: str) -> str:
                return f"COALESCE(CAST({c} AS TEXT), '')" if c in col_set else "''"

            q = (
                f"SELECT {_col('cwd')}, {_col('name')}, {_col('title')}, {_col('git_branch')}, "
                f"{_col('git_origin_url')}, {_col('agent_nickname')}, {_col('agent_role')}, "
                f"{_col('model')}, {_col('reasoning_effort')}, {_col('attached_thread_parent_id')} "
                "FROM threads WHERE id = ? LIMIT 1"
            )
            t_row = _query_sqlite_ro_one(state_db, q, (cid,))
            if t_row:
                out["conversation_id"] = cid
                cwd_v, name_v, title_v, branch_v, origin_v, nick_v, role_v, model_v, effort_v, parent_v = [str(x or "").strip() for x in t_row]
                if cwd_v:
                    out["workspace"] = cwd_v
                if not out.get("session_title"):
                    if name_v:
                        out["session_title"] = name_v
                    elif title_v:
                        out["session_title"] = title_v[:200]
                if branch_v:
                    out["git_branch"] = branch_v
                if origin_v:
                    slug = _parse_git_remote_slug(origin_v)
                    if slug:
                        out["git_repo"] = slug
                if nick_v:
                    out["agent_name"] = nick_v
                if role_v:
                    out["agent_role"] = role_v
                if model_v:
                    out["model"] = model_v
                if effort_v:
                    out["reasoning_effort"] = effort_v
                if parent_v and parent_v != cid:
                    out["parent_conversation_id"] = parent_v

        edge_cols = {str(r[1]).lower() for r in (_query_sqlite_ro_all(state_db, "PRAGMA table_info(thread_spawn_edges)", ()) or []) if len(r) > 1}
        if "parent_thread_id" in edge_cols and "child_thread_id" in edge_cols and not out.get("parent_conversation_id"):
            e_row = _query_sqlite_ro_one(
                state_db,
                "SELECT COALESCE(parent_thread_id, '') FROM thread_spawn_edges WHERE child_thread_id = ? LIMIT 1",
                (cid,),
            )
            if e_row and str(e_row[0] or "").strip() and str(e_row[0]).strip() != cid:
                out["parent_conversation_id"] = str(e_row[0]).strip()

    catalog_db = os.path.join(codex_dir, "sqlite", "codex.db")
    if os.path.isfile(catalog_db):
        cat_cols = {str(r[1]).lower() for r in (_query_sqlite_ro_all(catalog_db, "PRAGMA table_info(local_thread_catalog)", ()) or []) if len(r) > 1}
        if "thread_id" in cat_cols:
            c_row = _query_sqlite_ro_one(
                catalog_db,
                "SELECT COALESCE(display_title, ''), COALESCE(cwd, ''), COALESCE(git_branch, '') "
                "FROM local_thread_catalog WHERE thread_id = ? LIMIT 1",
                (cid,),
            )
            if c_row:
                d_title, d_cwd, d_branch = [str(x or "").strip() for x in c_row]
                if d_title and d_title != "None" and not out.get("session_title"):
                    out["session_title"] = d_title
                if d_cwd and d_cwd != "None" and not out.get("workspace"):
                    out["workspace"] = d_cwd
                if d_branch and d_branch != "None" and not out.get("git_branch"):
                    out["git_branch"] = d_branch
        act_cols = {str(r[1]).lower() for r in (_query_sqlite_ro_all(catalog_db, "PRAGMA table_info(active_chat_turns)", ()) or []) if len(r) > 1}
        if "thread_id" in act_cols:
            a_row = _query_sqlite_ro_one(
                catalog_db,
                "SELECT 1 FROM active_chat_turns WHERE thread_id = ? LIMIT 1",
                (cid,),
            )
            if a_row:
                out["is_running"] = True
                out["status"] = "RUNNING"

    if out.get("workspace") and (not out.get("git_repo") or not out.get("git_branch")):
        gm = resolve_local_git_meta(out["workspace"])
        for gk in ("git_repo", "git_branch"):
            if gm.get(gk) and not out.get(gk):
                out[gk] = gm[gk]
    return out
