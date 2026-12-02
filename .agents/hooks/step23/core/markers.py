"""Per-turn state markers: run IDs, step URLs, prompt/thought/response/tool dedup, and cross-hook event claiming."""

import glob
import hashlib
import json
import os
import shutil
import time

from step23.core.state import (
    _endpoint_state_dir,
    _norm_api_base,
    _top_level_api_matches,
    get_active_api_base,
    write_json_file_atomic,
)
from step23.core.utils import first_str, sanitize_id


def save_last_run_id(state_dir: str, run_id: str, api_base: str = "") -> None:
    if not run_id:
        return
    eff_api = (api_base or get_active_api_base() or "").strip().rstrip("/")
    try:
        if eff_api:
            ep_dir = _endpoint_state_dir(state_dir, eff_api)
            os.makedirs(ep_dir, mode=0o700, exist_ok=True)
            with open(os.path.join(ep_dir, "last_run_id"), "w", encoding="utf-8") as f:
                f.write(run_id)
            with open(os.path.join(ep_dir, "last_api_base"), "w", encoding="utf-8") as f:
                f.write(eff_api)
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        with open(os.path.join(state_dir, "last_run_id"), "w", encoding="utf-8") as f:
            f.write(run_id)
        if eff_api:
            with open(os.path.join(state_dir, "last_api_base"), "w", encoding="utf-8") as f:
                f.write(eff_api)
    except Exception:
        pass


def read_last_run_id(state_dir: str, api_base: str = "") -> str:
    if not state_dir:
        return ""
    norm_api = _norm_api_base(api_base)
    try:
        if norm_api:
            ep_dir = _endpoint_state_dir(state_dir, norm_api)
            if os.path.isdir(ep_dir):
                ep_path = os.path.join(ep_dir, "last_run_id")
                if os.path.isfile(ep_path):
                    with open(ep_path, "r", encoding="utf-8") as f:
                        return f.read().strip()
                return ""
            if not _top_level_api_matches(state_dir, norm_api):
                return ""
        with open(os.path.join(state_dir, "last_run_id"), "r", encoding="utf-8") as f:
            return f.read().strip()
    except Exception:
        return ""


def save_active_run_id(state_dir: str, run_id: str, api_base: str = "") -> None:
    if not state_dir or not run_id:
        return
    eff_api = (api_base or get_active_api_base() or "").strip().rstrip("/")
    try:
        if eff_api:
            ep_dir = _endpoint_state_dir(state_dir, eff_api)
            os.makedirs(ep_dir, mode=0o700, exist_ok=True)
            with open(os.path.join(ep_dir, "active_run_id"), "w", encoding="utf-8") as f:
                f.write(run_id)
            with open(os.path.join(ep_dir, "last_api_base"), "w", encoding="utf-8") as f:
                f.write(eff_api)
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        with open(os.path.join(state_dir, "active_run_id"), "w", encoding="utf-8") as f:
            f.write(run_id)
        if eff_api:
            with open(os.path.join(state_dir, "last_api_base"), "w", encoding="utf-8") as f:
                f.write(eff_api)
    except Exception:
        pass


def read_active_run_id(state_dir: str, api_base: str = "") -> str:
    if not state_dir:
        return ""
    norm_api = _norm_api_base(api_base)
    try:
        if norm_api:
            ep_dir = _endpoint_state_dir(state_dir, norm_api)
            if os.path.isdir(ep_dir):
                ep_path = os.path.join(ep_dir, "active_run_id")
                if os.path.isfile(ep_path):
                    with open(ep_path, "r", encoding="utf-8") as f:
                        return f.read().strip()
                return ""
            if not _top_level_api_matches(state_dir, norm_api):
                return ""
        with open(os.path.join(state_dir, "active_run_id"), "r", encoding="utf-8") as f:
            return f.read().strip()
    except Exception:
        return ""


def clear_active_run_id(state_dir: str, api_base: str = "") -> None:
    if not state_dir:
        return
    norm_api = _norm_api_base(api_base)
    if norm_api:
        try:
            ep_dir = _endpoint_state_dir(state_dir, norm_api)
            os.makedirs(ep_dir, mode=0o700, exist_ok=True)
            try:
                os.remove(os.path.join(ep_dir, "active_run_id"))
            except Exception:
                pass
        except Exception:
            pass
    if not norm_api or _top_level_api_matches(state_dir, norm_api):
        try:
            os.remove(os.path.join(state_dir, "active_run_id"))
        except Exception:
            pass


def save_last_step_url(state_dir: str, step_url: str, run_id: str = "", api_base: str = "") -> None:
    if not state_dir or not step_url:
        return
    eff_api = (api_base or get_active_api_base() or "").strip().rstrip("/")
    try:
        meta = {"step_url": step_url.strip()}
        if run_id:
            meta["run_id"] = run_id.strip()
        if eff_api:
            meta["api_base"] = eff_api
            ep_dir = _endpoint_state_dir(state_dir, eff_api)
            os.makedirs(ep_dir, mode=0o700, exist_ok=True)
            with open(os.path.join(ep_dir, "last_step_url"), "w", encoding="utf-8") as f:
                f.write(step_url.strip())
            with open(os.path.join(ep_dir, "last_step_url_meta.json"), "w", encoding="utf-8") as mf:
                json.dump(meta, mf)
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        with open(os.path.join(state_dir, "last_step_url"), "w", encoding="utf-8") as f:
            f.write(step_url.strip())
        with open(os.path.join(state_dir, "last_step_url_meta.json"), "w", encoding="utf-8") as mf:
            json.dump(meta, mf)
    except Exception:
        pass


def read_last_step_url(state_dir: str, run_id: str = "", api_base: str = "") -> str:
    if not state_dir:
        return ""
    norm_api = _norm_api_base(api_base)
    norm_rid = (run_id or "").strip()
    try:
        if norm_api:
            ep_dir = _endpoint_state_dir(state_dir, norm_api)
            if os.path.isdir(ep_dir):
                ep_meta = os.path.join(ep_dir, "last_step_url_meta.json")
                if os.path.isfile(ep_meta):
                    with open(ep_meta, "r", encoding="utf-8") as mf:
                        meta = json.load(mf)
                    if isinstance(meta, dict):
                        saved_rid = str(meta.get("run_id") or "").strip()
                        saved_url = str(meta.get("step_url") or "").strip()
                        if saved_rid and norm_rid and saved_rid != norm_rid:
                            return ""
                        if saved_url:
                            return saved_url
                if norm_rid:
                    saved_rid = read_last_run_id(state_dir, api_base=norm_api)
                    if saved_rid and saved_rid != norm_rid:
                        return ""
                ep_url = os.path.join(ep_dir, "last_step_url")
                if os.path.isfile(ep_url):
                    with open(ep_url, "r", encoding="utf-8") as f:
                        return f.read().strip()
                return ""
        meta_path = os.path.join(state_dir, "last_step_url_meta.json")
        if os.path.isfile(meta_path):
            with open(meta_path, "r", encoding="utf-8") as mf:
                meta = json.load(mf)
            if isinstance(meta, dict):
                saved_rid = str(meta.get("run_id") or "").strip()
                saved_api = str(meta.get("api_base") or "").strip().rstrip("/").lower()
                saved_url = str(meta.get("step_url") or "").strip()
                if saved_rid and norm_rid and saved_rid != norm_rid:
                    return ""
                if saved_api and norm_api and saved_api != norm_api:
                    return ""
                if saved_url:
                    return saved_url
        if norm_api and not _top_level_api_matches(state_dir, norm_api):
            return ""
        if norm_rid:
            saved_rid = read_last_run_id(state_dir, api_base=api_base)
            if saved_rid and saved_rid != norm_rid:
                return ""
        with open(os.path.join(state_dir, "last_step_url"), "r", encoding="utf-8") as f:
            return f.read().strip()
    except Exception:
        return ""


def claim_step_link_injection(state_dir: str, run_id: str, scope: str = "preturn") -> bool:
    rid = sanitize_id(run_id, 64)
    if not state_dir or not rid:
        return True
    sc = sanitize_id(scope, 24) or "preturn"
    base = _endpoint_state_dir(state_dir)
    marker = os.path.join(base, "step_link_sent", f"{sc}-{rid}")
    return _touch_atomic_marker(marker, rid)


def mark_turn_start(
    state_dir: str,
    first_inv_num=None,
    user_step_idx: int = -1,
    previous_run_id: str = "",
    turn_prompt: str = "",
    api_base: str = "",
) -> None:
    now = time.time()
    norm_api = _norm_api_base(api_base)
    try:
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        with open(os.path.join(state_dir, "turn_start"), "w", encoding="utf-8") as f:
            f.write(str(now))
        session_start_path = os.path.join(state_dir, "session_start")
        if not os.path.isfile(session_start_path):
            with open(session_start_path, "w", encoding="utf-8") as f:
                f.write(str(now))
    except Exception:
        pass
    stale_files = (
        "last_run_id",
        "active_run_id",
        "last_api_base",
        "turn_prompt_sent",
        "turn_prompt_ts",
        "last_step_url",
        "last_step_url_meta.json",
    )
    if norm_api:
        ep_dir = _endpoint_state_dir(state_dir, norm_api)
        try:
            os.makedirs(ep_dir, mode=0o700, exist_ok=True)
        except Exception:
            pass
        for stale_file in stale_files:
            try:
                os.remove(os.path.join(ep_dir, stale_file))
            except Exception:
                pass
        try:
            shutil.rmtree(os.path.join(ep_dir, "turn_markers"), ignore_errors=True)
        except Exception:
            pass
    if not norm_api or _top_level_api_matches(state_dir, norm_api):
        for stale_file in stale_files:
            try:
                os.remove(os.path.join(state_dir, stale_file))
            except Exception:
                pass
        try:
            shutil.rmtree(os.path.join(state_dir, "turn_markers"), ignore_errors=True)
        except Exception:
            pass
    if first_inv_num is not None or user_step_idx >= 0 or previous_run_id or turn_prompt:
        save_turn_meta(
            state_dir,
            first_inv_num=first_inv_num,
            user_step_idx=user_step_idx,
            previous_run_id=previous_run_id,
            turn_prompt=turn_prompt,
        )


def _turn_markers_dir(state_dir: str) -> str:
    return os.path.join(_endpoint_state_dir(state_dir), "turn_markers")


def _touch_atomic_marker(path: str, content: str = "1") -> bool:
    try:
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        try:
            os.write(fd, content.encode("utf-8"))
        finally:
            os.close(fd)
        return True
    except FileExistsError:
        return False
    except Exception:
        return False


def claim_cross_hook_event(
    state_dir: str,
    api_base: str,
    event_name: str,
    raw_bytes: bytes,
    script_path: str,
    ttl_sec: float = 5.0,
) -> bool:
    """Prevent duplicate exports when both user-global (~) and repository
    hook configs invoke distinct step23_otel.py scripts on the same event."""
    if not state_dir or not script_path:
        return True
    try:
        my_script = os.path.realpath(script_path)
    except Exception:
        my_script = os.path.abspath(script_path)
    origin = os.environ.get("STEP23_HOOK_ORIGIN", "").strip()
    if origin:
        my_script = origin + ":" + my_script
    now = time.time()
    inv_dir = os.path.join(state_dir, "hook_invocations")
    key_bytes = (
        (api_base or "").strip().rstrip("/")
        + "\n"
        + (event_name or "").strip().lower()
        + "\n"
    ).encode("utf-8") + (raw_bytes or b"")
    inv_hash = hashlib.sha256(key_bytes).hexdigest()[:24]
    marker = os.path.join(inv_dir, f"inv-{inv_hash}.json")
    rec_str = json.dumps({"script": my_script, "ts": now})
    if _touch_atomic_marker(marker, rec_str):
        return True
    prev_script = ""
    prev_ts = 0.0
    for _ in range(4):
        try:
            with open(marker, "r", encoding="utf-8") as f:
                raw_rec = f.read().strip()
            if raw_rec:
                parsed = json.loads(raw_rec)
                if isinstance(parsed, dict):
                    prev_script = str(parsed.get("script") or "")
                    prev_ts = float(parsed.get("ts") or 0.0)
                    break
        except Exception:
            pass
        time.sleep(0.005)
    if prev_script and prev_script != my_script and (now - prev_ts) < ttl_sec:
        return False
    try:
        tmp = f"{marker}.tmp.{os.getpid()}"
        with open(tmp, "w", encoding="utf-8") as f:
            f.write(rec_str)
        os.chmod(tmp, 0o600)
        os.replace(tmp, marker)
    except Exception:
        pass
    return True


def _extract_file_path_from_args(tool_args: str) -> str:
    s = (tool_args or "").strip()
    if not s:
        return ""
    if s.startswith("{"):
        try:
            obj = json.loads(s)
            if isinstance(obj, dict):
                return first_str(obj, ("file_path", "filePath", "path", "Path", "target_file"))
        except Exception:
            return ""
    return ""


def record_turn_pre_tool(state_dir: str, tool_id: str, tool_name: str = "", tool_args: str = "") -> None:
    if not state_dir:
        return
    mdir = _turn_markers_dir(state_dir)
    if tool_id:
        tid_hash = hashlib.sha256(tool_id.encode("utf-8")).hexdigest()[:24]
        _touch_atomic_marker(os.path.join(mdir, f"pre-{tid_hash}"), tool_name or "1")
    if (tool_name or "").strip().lower() == "write" and tool_args:
        fp = _extract_file_path_from_args(tool_args)
        if fp:
            norm_fp = os.path.normpath(fp)
            fp_hash = hashlib.sha256(norm_fp.encode("utf-8")).hexdigest()[:24]
            uniq = hashlib.sha256((tool_id or str(time.time_ns())).encode("utf-8")).hexdigest()[:12]
            _touch_atomic_marker(os.path.join(mdir, f"write-{fp_hash}-{uniq}"), norm_fp)


def has_turn_pre_tool(state_dir: str, tool_id: str) -> bool:
    if not state_dir or not tool_id:
        return False
    tid_hash = hashlib.sha256(tool_id.encode("utf-8")).hexdigest()[:24]
    return os.path.isfile(os.path.join(_turn_markers_dir(state_dir), f"pre-{tid_hash}"))


def consume_turn_write_file(state_dir: str, file_path: str) -> bool:
    if not state_dir or not file_path:
        return False
    norm_fp = os.path.normpath(file_path.strip())
    fp_hash = hashlib.sha256(norm_fp.encode("utf-8")).hexdigest()[:24]
    pattern = os.path.join(_turn_markers_dir(state_dir), f"write-{fp_hash}-*")
    for cand in sorted(glob.glob(pattern)):
        try:
            os.remove(cand)
            return True
        except OSError:
            continue
    return False


def save_turn_meta(
    state_dir: str,
    model: str = "",
    thinking_level: str = "",
    generation_id: str = "",
    first_inv_num=None,
    user_step_idx=None,
    previous_run_id: str = "",
    turn_prompt: str = "",
) -> None:
    if not state_dir:
        return
    try:
        mdir = _turn_markers_dir(state_dir)
        os.makedirs(mdir, mode=0o700, exist_ok=True)
        path = os.path.join(mdir, "turn_meta.json")
        merged = read_turn_meta(state_dir)
        if model and model.strip():
            merged["model"] = model.strip()
        elif "model" not in merged:
            merged["model"] = ""
        if thinking_level and thinking_level.strip():
            merged["thinking_level"] = thinking_level.strip()
        elif "thinking_level" not in merged:
            merged["thinking_level"] = ""
        if generation_id and generation_id.strip():
            merged["generation_id"] = generation_id.strip()
        elif "generation_id" not in merged:
            merged["generation_id"] = ""
        if first_inv_num is not None:
            merged["first_inv_num"] = int(first_inv_num)
        if user_step_idx is not None and int(user_step_idx) >= 0:
            merged["user_step_idx"] = int(user_step_idx)
        if previous_run_id and previous_run_id.strip():
            merged["previous_run_id"] = previous_run_id.strip()
        if turn_prompt and turn_prompt.strip():
            merged["turn_prompt"] = turn_prompt.strip()[:4096]
        tmp = f"{path}.tmp.{os.getpid()}"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(merged, f)
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
    except Exception:
        pass


def read_turn_meta(state_dir: str) -> dict:
    if not state_dir:
        return {}
    try:
        with open(os.path.join(_turn_markers_dir(state_dir), "turn_meta.json"), "r", encoding="utf-8") as f:
            obj = json.load(f)
            return obj if isinstance(obj, dict) else {}
    except Exception:
        return {}


def claim_turn_thought(state_dir: str, thought: str, dur_ms: int = 0, ttl_sec: float = 15.0) -> bool:
    """Suppress Cursor's duplicate afterAgentThought callback (it fires once for the
    sub-generation '<uuid>-<idx>-<tag>' and once for the parent turn '<uuid>' with the
    identical reasoning text and duration_ms)."""
    if not state_dir or not thought:
        return True
    now = time.time()
    norm = "\n".join(line.rstrip() for line in thought.replace("\r\n", "\n").replace("\r", "\n").strip().split("\n"))
    key = hashlib.sha256(f"{int(dur_ms or 0)}\n{norm}".encode("utf-8")).hexdigest()[:24]
    marker = os.path.join(_turn_markers_dir(state_dir), f"thought-{key}")
    if _touch_atomic_marker(marker, str(now)):
        return True
    try:
        with open(marker, "r", encoding="utf-8") as f:
            prev_ts = float(f.read().strip() or 0.0)
        if prev_ts > 0 and (now - prev_ts) < ttl_sec:
            return False
    except Exception:
        return False
    try:
        tmp = f"{marker}.tmp.{os.getpid()}"
        with open(tmp, "w", encoding="utf-8") as f:
            f.write(str(now))
        os.chmod(tmp, 0o600)
        os.replace(tmp, marker)
    except Exception:
        pass
    return True


def record_turn_response(state_dir: str, has_usage: bool = False) -> None:
    if not state_dir:
        return
    mdir = _turn_markers_dir(state_dir)
    _touch_atomic_marker(os.path.join(mdir, "resp-sent"), "1")
    if has_usage:
        _touch_atomic_marker(os.path.join(mdir, "usage-sent"), "1")


def has_turn_response(state_dir: str) -> tuple:
    if not state_dir:
        return False, False
    mdir = _turn_markers_dir(state_dir)
    return (
        os.path.isfile(os.path.join(mdir, "resp-sent")),
        os.path.isfile(os.path.join(mdir, "usage-sent")),
    )


def read_turn_start_exact(state_dir: str) -> float:
    if not state_dir:
        return 0.0
    try:
        with open(os.path.join(state_dir, "turn_start"), "r", encoding="utf-8") as f:
            return float(f.read().strip() or 0.0)
    except Exception:
        return 0.0


def read_turn_prompt_ts_exact(state_dir: str) -> float:
    if not state_dir:
        return 0.0
    base = _endpoint_state_dir(state_dir)
    try:
        with open(os.path.join(base, "turn_prompt_ts"), "r", encoding="utf-8") as f:
            return float(f.read().strip() or 0.0)
    except Exception:
        return 0.0


def has_turn_prompt_sent(state_dir: str) -> bool:
    if not state_dir:
        return False
    return os.path.isfile(os.path.join(_endpoint_state_dir(state_dir), "turn_prompt_sent"))


def read_turn_prompt_sent(state_dir: str) -> str:
    if not state_dir:
        return ""
    try:
        with open(os.path.join(_endpoint_state_dir(state_dir), "turn_prompt_sent"), "r", encoding="utf-8") as f:
            val = f.read().strip()
            return "" if val == "1" else val
    except Exception:
        return ""


def mark_turn_prompt_sent(state_dir: str, prompt: str = "") -> None:
    if not state_dir:
        return
    base = _endpoint_state_dir(state_dir)
    try:
        os.makedirs(base, mode=0o700, exist_ok=True)
        with open(os.path.join(base, "turn_prompt_sent"), "w", encoding="utf-8") as f:
            f.write(prompt or "1")
        with open(os.path.join(base, "turn_prompt_ts"), "w", encoding="utf-8") as f:
            f.write(str(time.time()))
    except Exception:
        pass


def read_turn_start(state_dir: str) -> float:
    try:
        with open(os.path.join(state_dir, "turn_start"), "r", encoding="utf-8") as f:
            return float(f.read().strip() or 0)
    except Exception:
        return time.time() - 3600


def read_session_start(state_dir: str) -> float:
    for fname in ("session_start", "turn_start"):
        try:
            with open(os.path.join(state_dir, fname), "r", encoding="utf-8") as f:
                val = float(f.read().strip() or 0)
                if val > 0:
                    return val
        except Exception:
            continue
    return time.time() - 3600


def save_turn_phase(state_dir: str, phase: str) -> None:
    if not state_dir or not phase:
        return
    try:
        write_json_file_atomic(
            os.path.join(state_dir, "turn_phase.json"),
            {"phase": phase, "updated_at": time.time()},
        )
    except Exception:
        pass
