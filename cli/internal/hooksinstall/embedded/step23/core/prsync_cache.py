"""CR Badges / PR Sync state cache synchronization and attached-PR tracking."""

import json
import os
import time
import urllib.request

from step23.core.auth import _auth_headers
from step23.core.state import (
    get_active_api_base,
    load_prsync_state,
    prsync_attached_path,
    prsync_cache_path,
    read_json_file,
    write_json_file_atomic,
)


def sync_prsync_cache_from_feedback_body(state_dir: str, api_base: str, body: dict, prsync_header: str = "") -> dict:
    if not state_dir or not isinstance(body, dict):
        return {}
    norm_api = (api_base or get_active_api_base() or "").strip().rstrip("/")
    hdr = str(prsync_header or "").strip().lower()
    now = time.time()
    ps = body.get("pr_sync")
    if isinstance(ps, dict) and ps.get("enabled"):
        st = str(ps.get("state") or hdr or "").strip().lower()
        rec = {
            "api_base": norm_api,
            "enabled": True,
            "state": st,
            "server_state": hdr or st,
            "needs_refresh": bool(hdr and hdr != "off" and st and hdr != st),
            "include_commits": bool(ps.get("include_commits")),
            "include_prs": bool(ps.get("include_prs")),
            "include_step_link": bool(ps.get("include_step_link")),
            "include_lastlook_badge": bool(ps.get("include_lastlook_badge")),
            "include_pr_previews": bool(ps.get("include_pr_previews")),
            "step_url": str(ps.get("step_url") or body.get("step_url") or "").strip(),
            "step_badge_url": str(ps.get("step_badge_url") or "").strip(),
            "lastlook_url": str(ps.get("lastlook_url") or "").strip(),
            "lastlook_badge_url": str(ps.get("lastlook_badge_url") or "").strip(),
            "plugin_badges": ps.get("plugin_badges") if isinstance(ps.get("plugin_badges"), list) else [],
            "plugin_previews": ps.get("plugin_previews") if isinstance(ps.get("plugin_previews"), list) else [],
            "server_state_at": now,
            "updated_at": now,
        }
        try:
            cache_path = prsync_cache_path(state_dir, norm_api)
            os.makedirs(os.path.dirname(cache_path), mode=0o700, exist_ok=True)
            write_json_file_atomic(cache_path, rec)
        except Exception:
            pass
        return rec

    raw_items = body.get("items")
    has_pr_item = isinstance(raw_items, list) and any(
        isinstance(it, dict) and str(it.get("frame_kind") or "").strip() in ("pr-sync", "cr-badges")
        for it in raw_items
    )
    if hdr == "off" or (isinstance(ps, dict) and not ps.get("enabled")) or (not has_pr_item and "items" in body and hdr in ("", "off")):
        rec = {
            "api_base": norm_api,
            "enabled": False,
            "state": "off",
            "server_state": "off",
            "needs_refresh": False,
            "server_state_at": now,
            "updated_at": now,
        }
        try:
            cache_path = prsync_cache_path(state_dir, norm_api)
            os.makedirs(os.path.dirname(cache_path), mode=0o700, exist_ok=True)
            write_json_file_atomic(cache_path, rec)
        except Exception:
            pass
        return rec
    return load_prsync_state(state_dir, norm_api)


def prsync_needs_refresh(state_dir: str, api_base: str) -> bool:
    if not state_dir:
        return False
    cur = load_prsync_state(state_dir, api_base)
    if not cur:
        return False
    srv = str(cur.get("server_state") or "").strip().lower()
    if srv == "off":
        return False
    if bool(cur.get("needs_refresh")):
        return True
    if srv and str(cur.get("state") or "").strip().lower() != srv:
        return True
    return False


def _load_prsync_attached_keys(state_dir: str) -> list:
    path = prsync_attached_path(state_dir)
    if not path or not os.path.isfile(path):
        return []
    obj = read_json_file(path)
    if isinstance(obj, dict) and isinstance(obj.get("attached"), list):
        return [str(x) for x in obj["attached"] if x]
    return []


def _mark_prsync_attached(state_dir: str, key: str) -> None:
    if not state_dir or not key:
        return
    keys = _load_prsync_attached_keys(state_dir)
    if key in keys:
        return
    keys.append(key)
    if len(keys) > 250:
        keys = keys[-200:]
    try:
        path = prsync_attached_path(state_dir)
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        write_json_file_atomic(path, {"attached": keys})
    except Exception:
        pass


def refresh_prsync_state_live(state_dir: str, api_base: str, key: str, run_id: str, timeout: float = 1.5) -> dict:
    """Fetch live PR Sync state from 23step API (honoring mid-session web toggles)
    without marking reviewer feedback comments as seen."""
    if api_base and key and run_id:
        try:
            req = urllib.request.Request(
                f"{api_base}/runs/{run_id}/feedback?include_session=1",
                headers=_auth_headers(key, {"User-Agent": "23step-hook"}),
                method="GET",
            )
            with urllib.request.urlopen(req, timeout=min(max(timeout, 0.3), 2.0)) as resp:
                prsync_hdr = str(resp.headers.get("X-Step23-PR-Sync") or "").strip()
                body = json.loads(resp.read().decode("utf-8", errors="replace") or "{}")
            if isinstance(body, dict):
                return sync_prsync_cache_from_feedback_body(state_dir, api_base, body, prsync_hdr)
        except Exception:
            pass
    return load_prsync_state(state_dir, api_base)
