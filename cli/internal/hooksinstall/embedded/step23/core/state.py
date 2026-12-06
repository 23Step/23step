"""State directories, atomic JSON I/O, file locks, conversation info, cache state, and process/git helpers."""

import hashlib
import json
import os
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

try:
    import fcntl
except Exception:
    fcntl = None

from step23.core.paths import entrypoint_script_path
from step23.core.utils import _parse_nonneg_int


_EXPORTED_STEP_URLS = {}


_LAST_EXPORT_FEEDBACK_SEQ = {}


_LAST_EXPORT_PRSYNC_STATE = {}


_ACTIVE_API_BASE = ""


def get_active_api_base() -> str:
    return _ACTIVE_API_BASE


def _norm_api_base(api_base: str = "") -> str:
    raw = (api_base or _ACTIVE_API_BASE or "").strip().rstrip("/")
    return raw.lower() if raw else ""


def set_active_api_base(api_base: str) -> None:
    global _ACTIVE_API_BASE
    _ACTIVE_API_BASE = (api_base or "").strip().rstrip("/")


def _endpoint_state_dir(state_dir: str, api_base: str = "") -> str:
    """Returns an endpoint-isolated subdirectory inside state_dir so dual-configured
    hooks (e.g., workspace Cloud + global local server) never clobber each other's
    run IDs, turn markers, OTLP batch queues, or feedback caches."""
    if not state_dir:
        return ""
    norm = _norm_api_base(api_base)
    if not norm:
        return state_dir
    digest = hashlib.sha256(norm.encode("utf-8")).hexdigest()[:12]
    return os.path.join(state_dir, "ep", digest)


def _top_level_api_matches(state_dir: str, norm_api: str) -> bool:
    if not state_dir or not norm_api:
        return True
    try:
        api_path = os.path.join(state_dir, "last_api_base")
        if os.path.isfile(api_path):
            with open(api_path, "r", encoding="utf-8") as af:
                saved_api = af.read().strip().rstrip("/").lower()
            if saved_api and saved_api != norm_api:
                return False
    except Exception:
        return True
    return True


def _url_origin(url: str) -> str:
    s = (url or "").strip()
    if not s:
        return ""
    try:
        p = urllib.parse.urlparse(s)
        if p.scheme and p.netloc:
            return f"{p.scheme.lower()}://{p.netloc.lower()}"
    except Exception:
        pass
    return ""


def state_root_dir() -> str:
    custom = os.environ.get("STEP23_STATE_ROOT", "").strip()
    if custom:
        return os.path.expanduser(custom)
    return "/tmp"


def daemon_state_dir(session_id: str) -> str:
    uid = os.getuid() if hasattr(os, "getuid") else 0
    digest = hashlib.sha256(session_id.encode("utf-8")).hexdigest()[:12]
    return os.path.join(state_root_dir(), f"s23-{uid}-{digest}")


def pid_alive(pid: int) -> bool:
    if pid <= 0:
        return False
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    except Exception:
        return False


def read_lock_pid(state_dir: str) -> int:
    if not state_dir:
        return 0
    try:
        with open(os.path.join(state_dir, "23step.lock"), "r", encoding="utf-8") as f:
            return int(f.read().strip() or 0)
    except Exception:
        return 0


def _same_dir_path(a: str, b: str) -> bool:
    if not a or not b:
        return False
    try:
        ra = os.path.realpath(a)
        rb = os.path.realpath(b)
        if ra == rb:
            return True
    except Exception:
        pass
    return os.path.abspath(a) == os.path.abspath(b)


def read_json_file(path: str) -> dict:
    try:
        with open(path, "r", encoding="utf-8") as f:
            obj = json.load(f)
            return obj if isinstance(obj, dict) else {}
    except Exception:
        return {}


def write_json_file_atomic(path: str, data: dict) -> None:
    try:
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        tmp = f"{path}.{os.getpid()}.tmp"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(data, f)
        os.replace(tmp, path)
    except Exception:
        pass


def _acquire_spec_lock(lock_path: str):
    try:
        import fcntl

        os.makedirs(os.path.dirname(lock_path), mode=0o700, exist_ok=True)
        fh = open(lock_path, "w", encoding="utf-8")
        fcntl.flock(fh.fileno(), fcntl.LOCK_EX)
        return fh
    except Exception:
        return None


def _try_acquire_spec_lock(lock_path: str):
    try:
        import fcntl

        os.makedirs(os.path.dirname(lock_path), mode=0o700, exist_ok=True)
        fh = open(lock_path, "w", encoding="utf-8")
        try:
            fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            return fh
        except (BlockingIOError, OSError):
            fh.close()
            return None
    except Exception:
        return None


def _release_spec_lock(fh) -> None:
    if fh is None:
        return
    try:
        import fcntl

        fcntl.flock(fh.fileno(), fcntl.LOCK_UN)
    except Exception:
        pass
    try:
        fh.close()
    except Exception:
        pass


def spawn_detached_watcher(mode_flag: str, spec_path: str) -> None:
    if os.environ.get("STEP23_DISABLE_BG_WATCHER", "").strip().lower() in ("1", "true", "yes"):
        return
    try:
        py_bin = sys.executable or shutil.which("python3") or "python3"
        script_path = entrypoint_script_path()
        subprocess.Popen(
            [py_bin, script_path, mode_flag, spec_path],
            env=os.environ.copy(),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
    except Exception:
        pass


def conv_info_path(raw_conv: str, api_base: str = "") -> str:
    uid = os.getuid() if hasattr(os, "getuid") else 0
    key = raw_conv or "unknown"
    norm_api = _norm_api_base(api_base)
    if norm_api:
        key = f"{key}|{norm_api}"
    digest = hashlib.sha256(key.encode("utf-8")).hexdigest()[:16]
    return os.path.join(state_root_dir(), f"s23-{uid}-conv-{digest}.json")


def save_conv_info(raw_conv: str, info: dict, api_base: str = "") -> None:
    if not raw_conv or raw_conv == "unknown" or not isinstance(info, dict):
        return
    eff_api = (api_base or _ACTIVE_API_BASE or "").strip().rstrip("/")
    path = conv_info_path(raw_conv, api_base=eff_api)
    merged = load_conv_info(raw_conv, api_base=eff_api)
    merged["conversation_id"] = raw_conv
    if eff_api:
        merged["api_base"] = eff_api
    for k, v in info.items():
        if k == "harness_pid" and (not isinstance(v, int) or isinstance(v, bool) or v <= 1):
            continue
        if v is not None and v != "":
            merged[k] = v
        elif k in ("is_background", "registered_subagent", "is_workflow_agent", "finalized", "prompt_sent", "killed") and isinstance(v, bool):
            merged[k] = v
        elif k == "background_kind" and v == "":
            merged[k] = ""
    merged["updated_at"] = time.time()
    tmp = f"{path}.{os.getpid()}.tmp"
    try:
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(merged, f)
        os.replace(tmp, path)
    except Exception:
        try:
            os.remove(tmp)
        except Exception:
            pass


def load_conv_info(raw_conv: str, api_base: str = "") -> dict:
    if not raw_conv or raw_conv == "unknown":
        return {}
    norm_api = _norm_api_base(api_base)
    candidates = [conv_info_path(raw_conv, api_base=norm_api)]
    if norm_api:
        uid = os.getuid() if hasattr(os, "getuid") else 0
        legacy_digest = hashlib.sha256((raw_conv or "unknown").encode("utf-8")).hexdigest()[:16]
        legacy_path = os.path.join(state_root_dir(), f"s23-{uid}-conv-{legacy_digest}.json")
        if legacy_path != candidates[0]:
            candidates.append(legacy_path)
    for path in candidates:
        try:
            with open(path, "r", encoding="utf-8") as f:
                data = json.load(f)
                if not isinstance(data, dict):
                    continue
                if norm_api:
                    saved_api = str(data.get("api_base") or "").strip().rstrip("/").lower()
                    if saved_api and saved_api != norm_api:
                        continue
                return data
        except Exception:
            continue
    return {}


def resolve_harness_pid() -> int:
    """Walks past transient shell wrappers (/bin/sh -c) to find the real harness process PID."""
    env_pid = os.environ.get("STEP23_HARNESS_PID", "").strip()
    if env_pid:
        try:
            v = int(env_pid)
            if v > 1:
                return v
        except ValueError:
            pass
    cur = os.getppid() if hasattr(os, "getppid") else 0
    shell_names = {"sh", "bash", "zsh", "dash", "ksh", "env"}
    for _ in range(4):
        if cur <= 1:
            return 0
        proc_stat = f"/proc/{cur}/stat"
        if os.path.isfile(proc_stat):
            try:
                raw = open(proc_stat, "r", encoding="utf-8", errors="replace").read()
                lp = raw.find("(")
                rp = raw.rfind(")")
                if lp >= 0 and rp > lp:
                    comm = os.path.basename(raw[lp + 1 : rp].strip()).lower()
                    rest = raw[rp + 1 :].split()
                    ppid = int(rest[1]) if len(rest) > 1 else 0
                    if comm in shell_names and ppid > 1:
                        cur = ppid
                        continue
                return cur
            except Exception:
                return cur
        try:
            res = subprocess.run(
                ["ps", "-o", "ppid=,comm=", "-p", str(cur)],
                capture_output=True,
                text=True,
                timeout=0.3,
                check=False,
            )
            line = (res.stdout or "").strip()
            if not line:
                return cur
            parts = line.split(None, 1)
            ppid = int(parts[0]) if parts else 0
            comm = os.path.basename(parts[1].strip()).lower() if len(parts) > 1 else ""
            if comm in shell_names and ppid > 1:
                cur = ppid
                continue
            return cur
        except Exception:
            return cur
    return cur if cur > 1 else 0


def turn_idle_seconds(harness: str, harness_pid: int) -> float:
    """Quiet time after which a turn with no DB status counts as abandoned.

    CLI harnesses write nothing while the model thinks, a tool runs, or the user
    is prompted, so a live CLI process gets the server's 30 minute limit instead of 90 seconds.
    """
    raw = os.environ.get("STEP23_TURN_IDLE_SECONDS", "").strip()
    if raw:
        try:
            return float(raw)
        except ValueError:
            pass
    if harness in ("claude", "gemini", "codex", "cursor", "copilot") and harness_pid > 1 and pid_alive(harness_pid):
        return 1800.0
    return 90.0


def _parse_git_remote_slug(remote_url: str) -> str:
    s = (remote_url or "").strip()
    if not s:
        return ""
    if s.endswith(".git"):
        s = s[:-4]
    if "://" in s:
        try:
            u = urllib.parse.urlparse(s)
            p = (u.path or "").strip("/")
            parts = [x for x in p.split("/") if x]
            if len(parts) >= 2:
                return "/".join(parts[-2:])
            return p
        except Exception:
            return ""
    if ":" in s and "@" in s.split(":", 1)[0]:
        p = s.split(":", 1)[1].strip("/")
        parts = [x for x in p.split("/") if x]
        if len(parts) >= 2:
            return "/".join(parts[-2:])
        return p
    return ""


def resolve_local_git_meta(start_dir: str = "") -> dict:
    """Fast zero-subprocess reader of .git/HEAD and .git/config for branch, repo, and workspace."""
    cur = os.path.abspath(os.path.expanduser((start_dir or "").strip()) or os.getcwd())
    if os.path.isfile(cur):
        cur = os.path.dirname(cur)
    for _ in range(12):
        dot_git = os.path.join(cur, ".git")
        git_dir = ""
        common_dir = ""
        if os.path.isdir(dot_git):
            git_dir = dot_git
            common_dir = dot_git
        elif os.path.isfile(dot_git):
            try:
                txt = open(dot_git, "r", encoding="utf-8", errors="replace").read().strip()
                if txt.startswith("gitdir:"):
                    raw_gd = txt[len("gitdir:") :].strip()
                    git_dir = raw_gd if os.path.isabs(raw_gd) else os.path.abspath(os.path.join(cur, raw_gd))
                    commondir_file = os.path.join(git_dir, "commondir")
                    if os.path.isfile(commondir_file):
                        cd_rel = open(commondir_file, "r", encoding="utf-8", errors="replace").read().strip()
                        common_dir = cd_rel if os.path.isabs(cd_rel) else os.path.abspath(os.path.join(git_dir, cd_rel))
                    else:
                        common_dir = git_dir
            except Exception:
                pass
        if git_dir:
            out = {"workspace": cur}
            head_file = os.path.join(git_dir, "HEAD")
            try:
                if os.path.isfile(head_file):
                    head_txt = open(head_file, "r", encoding="utf-8", errors="replace").read().strip()
                    if head_txt.startswith("ref: refs/heads/"):
                        out["git_branch"] = head_txt[len("ref: refs/heads/") :].strip()
            except Exception:
                pass
            cfg_file = os.path.join(common_dir or git_dir, "config")
            try:
                if os.path.isfile(cfg_file):
                    in_origin = False
                    first_url = ""
                    origin_url = ""
                    for raw_ln in open(cfg_file, "r", encoding="utf-8", errors="replace"):
                        ln = raw_ln.strip()
                        if ln.startswith("[") and ln.endswith("]"):
                            sec = ln[1:-1].strip().lower()
                            in_origin = sec in ('remote "origin"', "remote 'origin'")
                            continue
                        if ln.lower().startswith("url") and "=" in ln:
                            k, v = ln.split("=", 1)
                            if k.strip().lower() == "url":
                                u_val = v.strip()
                                if not first_url:
                                    first_url = u_val
                                if in_origin:
                                    origin_url = u_val
                                    break
                    slug = _parse_git_remote_slug(origin_url or first_url)
                    if slug:
                        out["git_repo"] = slug
            except Exception:
                pass
            return out
        parent = os.path.dirname(cur)
        if not parent or parent == cur:
            break
        cur = parent
    return {}


def prsync_cache_path(state_dir: str, api_base: str = "") -> str:
    base = _endpoint_state_dir(state_dir, api_base)
    return os.path.join(base, "prsync.json") if base else ""


def prsync_attached_path(state_dir: str, api_base: str = "") -> str:
    base = _endpoint_state_dir(state_dir, api_base)
    return os.path.join(base, "prsync_attached.json") if base else ""


def load_prsync_state(state_dir: str, api_base: str = "") -> dict:
    path = prsync_cache_path(state_dir, api_base)
    if not path or not os.path.isfile(path):
        legacy = os.path.join(state_dir, "prsync.json") if state_dir else ""
        if not legacy or legacy == path or not os.path.isfile(legacy):
            return {}
        path = legacy
    st = read_json_file(path)
    if not isinstance(st, dict):
        return {}
    norm_api = _norm_api_base(api_base)
    saved_api = str(st.get("api_base") or "").strip().rstrip("/").lower()
    if norm_api and saved_api and norm_api != saved_api:
        return {}
    return st


def record_server_prsync_state(state_dir: str, api_base: str, raw_header) -> str:
    if raw_header is None or not state_dir:
        return ""
    st = str(raw_header).strip().lower()
    if not st:
        return ""
    norm_api = (api_base or _ACTIVE_API_BASE or "").strip().rstrip("/")
    _LAST_EXPORT_PRSYNC_STATE[(state_dir, norm_api)] = st
    now = time.time()
    try:
        cache_path = prsync_cache_path(state_dir, norm_api)
        os.makedirs(os.path.dirname(cache_path), mode=0o700, exist_ok=True)
        if st == "off":
            write_json_file_atomic(
                cache_path,
                {
                    "api_base": norm_api,
                    "enabled": False,
                    "state": "off",
                    "server_state": "off",
                    "needs_refresh": False,
                    "server_state_at": now,
                    "updated_at": now,
                },
            )
            return "off"
        cur = load_prsync_state(state_dir, norm_api)
        cur_state = str(cur.get("state") or "").strip().lower()
        needs_refresh = (not bool(cur.get("enabled"))) or (cur_state != st)
        out = dict(cur) if isinstance(cur, dict) else {}
        out["api_base"] = norm_api
        out["server_state"] = st
        out["server_state_at"] = now
        out["needs_refresh"] = needs_refresh
        write_json_file_atomic(cache_path, out)
    except Exception:
        pass
    return st


def feedback_seq_path(state_dir: str, api_base: str = "") -> str:
    base = _endpoint_state_dir(state_dir, api_base)
    return os.path.join(base, "feedback_seq.json") if base else ""


def load_feedback_seq_state(state_dir: str, api_base: str, run_id: str) -> dict:
    path = feedback_seq_path(state_dir, api_base)
    if not path or not os.path.isfile(path):
        legacy = os.path.join(state_dir, "feedback_seq.json") if state_dir else ""
        if not legacy or legacy == path or not os.path.isfile(legacy):
            return {"server_seq": -1, "server_seq_at": 0.0, "fetched_seq": -1}
        path = legacy
    st = read_json_file(path)
    if not isinstance(st, dict):
        return {"server_seq": -1, "server_seq_at": 0.0, "fetched_seq": -1}
    if run_id and str(st.get("run_id") or "") != run_id:
        return {"server_seq": -1, "server_seq_at": 0.0, "fetched_seq": -1}
    norm_api = _norm_api_base(api_base)
    saved_api = str(st.get("api_base") or "").strip().rstrip("/").lower()
    if norm_api and saved_api and norm_api != saved_api:
        return {"server_seq": -1, "server_seq_at": 0.0, "fetched_seq": -1}
    return {
        "server_seq": _parse_nonneg_int(st.get("server_seq", -1)),
        "server_seq_at": float(st.get("server_seq_at") or 0.0),
        "fetched_seq": _parse_nonneg_int(st.get("fetched_seq", -1)),
    }


def record_server_feedback_seq(state_dir: str, api_base: str, run_id: str, raw_header) -> int:
    seq = _parse_nonneg_int(raw_header)
    if seq < 0 or not state_dir or not run_id:
        return -1
    _LAST_EXPORT_FEEDBACK_SEQ[(state_dir, run_id)] = seq
    norm_api = (api_base or _ACTIVE_API_BASE or "").strip().rstrip("/")
    cur = load_feedback_seq_state(state_dir, norm_api, run_id)
    fetched = cur["fetched_seq"]
    if fetched < 0 and seq == 0:
        # Brand new run/session with 0 feedback on the server: already caught up to 0.
        fetched = 0
    try:
        seq_path = feedback_seq_path(state_dir, norm_api)
        os.makedirs(os.path.dirname(seq_path), mode=0o700, exist_ok=True)
        write_json_file_atomic(
            seq_path,
            {
                "run_id": run_id,
                "api_base": norm_api,
                "server_seq": seq,
                "server_seq_at": time.time(),
                "fetched_seq": fetched,
            },
        )
    except Exception:
        pass
    return seq


def record_fetched_feedback_seq(state_dir: str, api_base: str, run_id: str, seq: int) -> None:
    if seq < 0 or not state_dir or not run_id:
        return
    norm_api = (api_base or _ACTIVE_API_BASE or "").strip().rstrip("/")
    cur = load_feedback_seq_state(state_dir, norm_api, run_id)
    srv_seq = max(cur["server_seq"], seq)
    fetched = max(cur["fetched_seq"], seq)
    try:
        seq_path = feedback_seq_path(state_dir, norm_api)
        os.makedirs(os.path.dirname(seq_path), mode=0o700, exist_ok=True)
        write_json_file_atomic(
            seq_path,
            {
                "run_id": run_id,
                "api_base": norm_api,
                "server_seq": srv_seq,
                "server_seq_at": time.time(),
                "fetched_seq": fetched,
            },
        )
    except Exception:
        pass
