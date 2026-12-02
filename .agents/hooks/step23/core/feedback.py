"""Live reviewer feedback & plugin instruction polling (daemon socket, background HTTP fetcher, and formatting)."""

import hashlib
import json
import os
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

from step23.core.auth import _auth_headers, resolve_otel_key
from step23.core.paths import entrypoint_script_path
from step23.core.prsync import prsync_needs_refresh, sync_prsync_cache_from_feedback_body
from step23.core.state import (
    _LAST_EXPORT_FEEDBACK_SEQ,
    _endpoint_state_dir,
    load_feedback_seq_state,
    load_prsync_state,
    pid_alive,
    read_json_file,
    record_fetched_feedback_seq,
    record_server_prsync_state,
    set_active_api_base,
    write_json_file_atomic,
)
from step23.core.utils import _parse_nonneg_int, first_str, is_timeout_exception


def load_seen_feedback_ids(state_dir: str) -> list:
    if not state_dir:
        return []
    path = os.path.join(_endpoint_state_dir(state_dir), "feedback_seen.json")
    try:
        if os.path.isfile(path):
            with open(path, "r", encoding="utf-8") as f:
                obj = json.load(f)
            if isinstance(obj, dict) and isinstance(obj.get("seen"), list):
                return [str(x) for x in obj["seen"] if x]
    except Exception:
        pass
    return []


def save_seen_feedback_ids(state_dir: str, seen_list: list) -> None:
    if not state_dir:
        return
    try:
        base = _endpoint_state_dir(state_dir)
        os.makedirs(base, mode=0o700, exist_ok=True)
        trimmed = seen_list[-1500:] if len(seen_list) > 2000 else seen_list
        path = os.path.join(base, "feedback_seen.json")
        tmp = f"{path}.tmp.{os.getpid()}"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump({"seen": trimmed}, f)
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
    except Exception:
        pass


def fetch_feedback_via_daemon_socket(state_dir: str, timeout: float = 1.5, api_base: str = ""):
    if not state_dir or not hasattr(socket, "AF_UNIX"):
        return None
    sock_path = os.path.join(state_dir, "23step.sock")
    if len(sock_path) > 100 and not os.path.exists(sock_path):
        uid = os.getuid() if hasattr(os, "getuid") else 0
        sh = hashlib.sha256(os.path.normpath(state_dir).encode("utf-8")).hexdigest()[:12]
        sock_path = f"/tmp/s23-{uid}-{sh}.sock"
    if not os.path.exists(sock_path):
        return None
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        s.settimeout(min(max(timeout, 0.5), 2.5))
        s.connect(sock_path)
        s.sendall((json.dumps({"action": "feedback", "consume": True}) + "\n").encode("utf-8"))
        chunks = []
        while True:
            data = s.recv(16384)
            if not data:
                break
            chunks.append(data)
            if b"\n" in data:
                break
        raw = b"".join(chunks).decode("utf-8", errors="replace").strip()
        if not raw:
            return None
        parsed = json.loads(raw.splitlines()[0])
        if isinstance(parsed, dict) and parsed.get("ok"):
            ps_state = str(parsed.get("pr_sync_state") or "").strip()
            if isinstance(parsed.get("pr_sync"), dict):
                sync_prsync_cache_from_feedback_body(state_dir, api_base, parsed, ps_state)
            elif ps_state:
                record_server_prsync_state(state_dir, api_base, ps_state)
            items = parsed.get("items")
            return items if isinstance(items, list) else []
    except Exception:
        return None
    finally:
        try:
            s.close()
        except Exception:
            pass
    return None


def consume_unseen_feedback_body(state_dir: str, body: dict, skip_plugin_instructions: bool = False) -> list:
    if not isinstance(body, dict):
        return []
    raw_items = body.get("items")
    if not isinstance(raw_items, list) or not raw_items:
        return []
    seen_list = load_seen_feedback_ids(state_dir)
    seen_set = set(seen_list)
    unseen = []
    changed = False
    step_url = str(body.get("step_url") or "").strip()
    for it in raw_items:
        if not isinstance(it, dict):
            continue
        iid = str(it.get("id") or "").strip()
        cmt = str(it.get("comment") or "").strip()
        if not iid or not cmt or iid in seen_set:
            continue
        if skip_plugin_instructions and str(it.get("kind") or "").strip() == "plugin_instruction":
            continue
        cp = dict(it)
        if not cp.get("step_url") and step_url:
            cp["step_url"] = step_url
        unseen.append(cp)
        seen_set.add(iid)
        seen_list.append(iid)
        changed = True
    if changed:
        save_seen_feedback_ids(state_dir, seen_list)
    return unseen


def feedback_cache_path(state_dir: str, api_base: str = "") -> str:
    base = _endpoint_state_dir(state_dir, api_base)
    return os.path.join(base, "feedback_cache.json") if base else ""


def feedback_fetch_spec_path(state_dir: str, api_base: str = "") -> str:
    base = _endpoint_state_dir(state_dir, api_base)
    return os.path.join(base, "feedback_fetch.json") if base else ""


def is_feedback_fetch_running(state_dir: str, api_base: str = "") -> bool:
    spec_path = feedback_fetch_spec_path(state_dir, api_base)
    if not spec_path or not os.path.isfile(spec_path):
        return False
    try:
        spec = read_json_file(spec_path)
        started_at = float(spec.get("started_at") or 0)
        age = time.time() - started_at
        if age < 0 or age >= 25.0:
            return False
        pid = int(spec.get("pid") or 0)
        if pid > 0:
            return pid_alive(pid)
        return age < 2.0
    except Exception:
        return False


def spawn_background_feedback_fetch(state_dir: str, api_base: str, run_id: str) -> None:
    if not state_dir or not api_base or not run_id:
        return
    if is_feedback_fetch_running(state_dir, api_base):
        return
    try:
        spec_path = feedback_fetch_spec_path(state_dir, api_base)
        os.makedirs(os.path.dirname(spec_path), mode=0o700, exist_ok=True)
        write_json_file_atomic(
            spec_path,
            {
                "state_dir": state_dir,
                "api_base": api_base,
                "run_id": run_id,
                "started_at": time.time(),
                "pid": 0,
            },
        )
        py_bin = sys.executable or "python3"
        script_path = entrypoint_script_path()
        subprocess.Popen(
            [py_bin, script_path, "--fetch-feedback", spec_path],
            env=os.environ.copy(),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
    except Exception:
        pass


def run_feedback_fetch_worker(spec_path: str) -> int:
    if not spec_path or not os.path.isfile(spec_path):
        return 0
    my_pid = os.getpid()
    try:
        spec = read_json_file(spec_path)
        state_dir = first_str(spec, ("state_dir",))
        api_base = first_str(spec, ("api_base",))
        run_id = first_str(spec, ("run_id",))
        if not state_dir or not api_base or not run_id:
            return 0
        set_active_api_base(api_base)
        spec["pid"] = my_pid
        spec["started_at"] = time.time()
        write_json_file_atomic(spec_path, spec)
        key = resolve_otel_key(["--api", api_base])
        if not key:
            return 0
        req = urllib.request.Request(
            f"{api_base}/runs/{run_id}/feedback?include_session=1",
            headers=_auth_headers(key, {"User-Agent": "23step-hook"}),
            method="GET",
        )
        with urllib.request.urlopen(req, timeout=20.0) as resp:
            srv_seq = _parse_nonneg_int(resp.headers.get("X-Step23-Feedback-Seq", -1))
            prsync_hdr = str(resp.headers.get("X-Step23-PR-Sync") or "").strip()
            body = json.loads(resp.read().decode("utf-8", errors="replace") or "{}")
        if isinstance(body, dict):
            sync_prsync_cache_from_feedback_body(state_dir, api_base, body, prsync_hdr)
            write_json_file_atomic(
                feedback_cache_path(state_dir, api_base),
                {
                    "fetched_at": time.time(),
                    "run_id": run_id,
                    "was_slow": True,
                    "server_seq": srv_seq,
                    "prsync_header": prsync_hdr,
                    "body": body,
                },
            )
    except Exception:
        pass
    finally:
        try:
            cur = read_json_file(spec_path)
            if cur.get("pid") in (None, 0, my_pid):
                os.remove(spec_path)
        except Exception:
            pass
    return 0


def poll_daemon_feedback(
    state_dir: str,
    api_base: str,
    key: str,
    run_id: str,
    timeout: float = 2.0,
    allow_bg_spawn: bool = True,
    is_stop: bool = False,
) -> list:
    """Fetch unseen live step feedback via the local 23step daemon socket, with
    direct API fallback (sequence-gated via X-Step23-Feedback-Seq and
    non-blocking background prefetch if the API is slow)."""
    via_sock = fetch_feedback_via_daemon_socket(state_dir, timeout, api_base=api_base)
    if via_sock is not None:
        return [
            it
            for it in via_sock
            if isinstance(it, dict)
            and str(it.get("comment") or "").strip()
            and not (is_stop and str(it.get("kind") or "").strip() == "plugin_instruction")
        ]

    if not api_base or not key or not run_id:
        return []

    cache_path = feedback_cache_path(state_dir, api_base)
    if cache_path and os.path.isfile(cache_path):
        cache_obj = read_json_file(cache_path)
        if isinstance(cache_obj, dict) and isinstance(cache_obj.get("body"), dict):
            cached_seq = _parse_nonneg_int(cache_obj.get("server_seq", -1))
            sync_prsync_cache_from_feedback_body(
                state_dir, api_base, cache_obj["body"], str(cache_obj.get("prsync_header") or "")
            )
            unseen = consume_unseen_feedback_body(state_dir, cache_obj["body"], skip_plugin_instructions=is_stop)
            if cached_seq >= 0:
                record_fetched_feedback_seq(state_dir, api_base, run_id, cached_seq)
            age = time.time() - float(cache_obj.get("fetched_at") or 0)
            if unseen:
                if allow_bg_spawn and cache_obj.get("was_slow") and age >= 1.5:
                    spawn_background_feedback_fetch(state_dir, api_base, run_id)
                return unseen
            if cache_obj.get("was_slow") and 0 <= age < 60.0:
                if allow_bg_spawn and age >= 2.5:
                    spawn_background_feedback_fetch(state_dir, api_base, run_id)
                return []

    if is_feedback_fetch_running(state_dir, api_base):
        return []

    seq_state = load_feedback_seq_state(state_dir, api_base, run_id)
    fetched_seq = seq_state["fetched_seq"]
    server_seq = seq_state["server_seq"]
    server_seq_at = seq_state["server_seq_at"]
    just_exported_seq = _LAST_EXPORT_FEEDBACK_SEQ.get((state_dir, run_id))
    need_prsync_sync = prsync_needs_refresh(state_dir, api_base)
    fresh_sec = 4.0
    try:
        fresh_sec = float(os.environ.get("STEP23_FEEDBACK_SEQ_FRESH_SEC", "4.0"))
    except Exception:
        fresh_sec = 4.0

    # Fast-path skip: if a fresh X-Step23-Feedback-Seq from POST /v1/traces
    # confirms no new feedback since fetched_seq (and PR Sync config hasn't changed),
    # avoid GET /feedback altogether.
    if not need_prsync_sync and just_exported_seq is not None and fetched_seq >= 0 and just_exported_seq <= fetched_seq:
        return []
    if (
        not need_prsync_sync
        and not is_stop
        and server_seq >= 0
        and fetched_seq >= server_seq
        and fresh_sec > 0
        and 0 <= (time.time() - server_seq_at) < fresh_sec
    ):
        return []

    try:
        sync_timeout = min(max(timeout, 0.15), 2.5)
        fb_url = f"{api_base}/runs/{run_id}/feedback?include_session=1"
        if fetched_seq >= 0 and not need_prsync_sync:
            fb_url += f"&since_seq={fetched_seq}"
        cur_pr_state = str(load_prsync_state(state_dir, api_base).get("state") or "").strip()
        if cur_pr_state:
            fb_url += "&pr_sync_state=" + urllib.parse.quote(cur_pr_state, safe="")
        req = urllib.request.Request(
            fb_url,
            headers=_auth_headers(key, {"User-Agent": "23step-hook"}),
            method="GET",
        )
        with urllib.request.urlopen(req, timeout=sync_timeout) as resp:
            srv_seq = _parse_nonneg_int(resp.headers.get("X-Step23-Feedback-Seq", -1))
            prsync_hdr = str(resp.headers.get("X-Step23-PR-Sync") or "").strip()
            body = json.loads(resp.read().decode("utf-8", errors="replace") or "{}")
        if cache_path and os.path.isfile(cache_path):
            try:
                os.remove(cache_path)
            except Exception:
                pass
        sync_prsync_cache_from_feedback_body(state_dir, api_base, body, prsync_hdr)
        unseen = consume_unseen_feedback_body(state_dir, body, skip_plugin_instructions=is_stop)
        if srv_seq >= 0:
            record_fetched_feedback_seq(state_dir, api_base, run_id, srv_seq)
        return unseen
    except urllib.error.HTTPError as he:
        if he.code == 304:
            srv_seq = _parse_nonneg_int(he.headers.get("X-Step23-Feedback-Seq", -1) if he.headers else -1)
            prsync_hdr = he.headers.get("X-Step23-PR-Sync") if he.headers else None
            if prsync_hdr is not None:
                record_server_prsync_state(state_dir, api_base, prsync_hdr)
            if srv_seq >= 0:
                record_fetched_feedback_seq(state_dir, api_base, run_id, srv_seq)
            elif fetched_seq >= 0:
                record_fetched_feedback_seq(state_dir, api_base, run_id, fetched_seq)
            return []
        return []
    except Exception as exc:
        if allow_bg_spawn and is_timeout_exception(exc):
            spawn_background_feedback_fetch(state_dir, api_base, run_id)
        return []


def format_feedback_for_agent(items: list) -> str:
    if not items:
        return ""
    plugin_blocks = []
    review_items = []
    for it in items:
        if not isinstance(it, dict):
            continue
        comment = str(it.get("comment") or "").strip()
        if not comment:
            continue
        kind = str(it.get("kind") or "comment").strip()
        if kind == "plugin_instruction":
            header = str(it.get("author") or "23step Plugin").strip()
            plugin_blocks.append(f"[{header}]\n{comment}")
        else:
            review_items.append(it)

    sections = []
    if plugin_blocks:
        sections.append("\n\n".join(plugin_blocks))

    if review_items:
        lines = [
            "[23step Live Step Feedback]",
            "A reviewer added feedback on the live step view. Incorporate this feedback into your current work:",
        ]
        for idx, it in enumerate(review_items, 1):
            kind = str(it.get("kind") or "comment").strip()
            fk = str(it.get("frame_kind") or "frame").strip()
            ev_kind = str(it.get("event_kind") or "").strip()
            seq = it.get("seq", 0)
            tl_seq = it.get("timeline_seq", 0)
            comment = str(it.get("comment") or "").strip()
            author = str(it.get("author") or "").strip()
            header_parts = []
            if kind == "text_pin":
                target = f"{fk}/{ev_kind}" if ev_kind else fk
                header_parts.append(f"Text Frame Pin ({target})")
            elif kind == "image_pin":
                header_parts.append(f"Image Frame Pin ({fk})")
            elif kind == "step_comment":
                header_parts.append("Step Comment")
            else:
                target = f"{fk}/{ev_kind}" if ev_kind else fk
                header_parts.append(f"Moment Comment ({target})")
            header_parts.append(f"seq={seq}")
            if tl_seq:
                header_parts.append(f"timeline_seq={tl_seq}")
            if author:
                header_parts.append(f"author={author}")
            lines.append("")
            lines.append(f"{idx}. [{' · '.join(header_parts)}]")

            if kind == "text_pin":
                sel = str(it.get("selected_text") or "").strip()
                if sel:
                    lines.append(f"   Selected text: {json.dumps(sel, ensure_ascii=False)}")
            elif kind == "image_pin":
                x_val = it.get("x")
                y_val = it.get("y")
                if isinstance(x_val, (int, float)) and isinstance(y_val, (int, float)):
                    pos_str = f"({float(x_val):.4f}, {float(y_val):.4f})"
                    px = it.get("pixel_x")
                    py = it.get("pixel_y")
                    reg = str(it.get("region") or "").strip()
                    pos_extra = []
                    if isinstance(px, int) and isinstance(py, int):
                        pos_extra.append(f"pixel=({px}, {py})")
                    if reg:
                        pos_extra.append(f"region={reg}")
                    if pos_extra:
                        pos_str += f" [{', '.join(pos_extra)}]"
                    lines.append(f"   Position: {pos_str}")

            lines.append(f"   Comment: {json.dumps(comment, ensure_ascii=False)}")

            meta_bits = []
            for key_name, label in (
                ("field", "field"),
                ("event_id", "event_id"),
                ("tool_name", "tool"),
                ("command", "command"),
                ("cwd", "cwd"),
                ("trigger", "trigger"),
                ("app", "app"),
                ("window_title", "window"),
                ("url", "url"),
                ("artifact_name", "artifact"),
                ("model", "model"),
                ("harness", "harness"),
                ("branch", "branch"),
                ("frame_ts", "frame_ts"),
                ("created_at", "commented_at"),
                ("step_url", "step_url"),
            ):
                val = str(it.get(key_name) or "").strip()
                if val:
                    if len(val) > 180 and key_name == "command":
                        val = val[:177] + "..."
                    meta_bits.append(f"{label}={json.dumps(val, ensure_ascii=False)}")
            sel_start = it.get("selection_start")
            sel_end = it.get("selection_end")
            if kind == "text_pin" and isinstance(sel_start, int) and isinstance(sel_end, int) and sel_end > sel_start:
                meta_bits.append(f"selection_range={sel_start}..{sel_end}")
            strokes = it.get("stroke_count")
            if isinstance(strokes, int) and strokes > 0:
                meta_bits.append(f"strokes={strokes}")
            if meta_bits:
                lines.append(f"   Metadata: {', '.join(meta_bits)}")
        sections.append("\n".join(lines))

    return "\n\n".join(sections)
