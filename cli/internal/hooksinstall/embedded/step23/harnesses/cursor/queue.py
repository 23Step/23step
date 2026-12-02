"""Live Cursor FIFO event queue and detached drainer to keep hooks under Cursor's 5s timeout."""
import base64
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import time

try:
    import fcntl
except ImportError:
    fcntl = None


def cursor_queue_dir(helper, session_id: str, api_base: str) -> str:
    if helper is not None:
        try:
            sdir = helper.daemon_state_dir(session_id)
            if sdir:
                return os.path.join(sdir, "cursor_hook_q")
        except Exception:
            pass
    h = hashlib.sha256(f"{session_id}|{api_base}".encode("utf-8")).hexdigest()[:12]
    uid = os.getuid() if hasattr(os, "getuid") else 0
    return os.path.join(tempfile.gettempdir(), f"s23-curq-{uid}-{h}")


def try_flock_nb(fh) -> bool:
    if fcntl is None:
        return True
    try:
        fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        return True
    except Exception:
        return False


def flock_blocking(fh, timeout_sec: float = 4.0) -> bool:
    if fcntl is None:
        return True
    deadline = time.time() + max(0.2, timeout_sec)
    while time.time() < deadline:
        if try_flock_nb(fh):
            return True
        time.sleep(0.02)
    return False


def funlock(fh) -> None:
    if fcntl is None or fh is None:
        return
    try:
        fcntl.flock(fh.fileno(), fcntl.LOCK_UN)
    except Exception:
        pass


def drain_locked_queue_items(queue_dir: str, process_fn, default_script_path: str = "") -> None:
    while True:
        try:
            names = sorted(f for f in os.listdir(queue_dir) if f.endswith(".json"))
        except Exception:
            names = []
        if not names:
            break
        for fname in names:
            fpath = os.path.join(queue_dir, fname)
            try:
                with open(fpath, "r", encoding="utf-8") as rf:
                    item = json.load(rf)
            except Exception:
                item = None
            try:
                os.remove(fpath)
            except Exception:
                pass
            if not isinstance(item, dict):
                continue
            prev_hpid = os.environ.get("STEP23_HARNESS_PID")
            try:
                hpid = int(item.get("harness_pid") or 0)
                if hpid > 1:
                    os.environ["STEP23_HARNESS_PID"] = str(hpid)
                raw_bytes = base64.b64decode(item.get("raw_b64") or "")
                item_argv = item.get("argv") if isinstance(item.get("argv"), list) else []
                item_script = str(item.get("script_path") or "") or default_script_path
                process_fn(raw_bytes, item_argv, emit_stdout=False, script_path=item_script)
            except Exception:
                pass
            finally:
                if prev_hpid is None:
                    os.environ.pop("STEP23_HARNESS_PID", None)
                else:
                    os.environ["STEP23_HARNESS_PID"] = prev_hpid


def spawn_cursor_drainer_if_needed(queue_dir: str, script_path: str) -> None:
    if not queue_dir or not os.path.isdir(queue_dir):
        return
    try:
        if not any(f.endswith(".json") for f in os.listdir(queue_dir)):
            return
    except Exception:
        return
    lock_path = os.path.join(queue_dir, "drain.lock")
    need_spawn = True
    if fcntl is not None:
        try:
            probe_fh = open(lock_path, "a+", encoding="utf-8")
            if try_flock_nb(probe_fh):
                funlock(probe_fh)
                need_spawn = True
            else:
                need_spawn = False
            probe_fh.close()
        except Exception:
            need_spawn = True
    if need_spawn and script_path:
        try:
            subprocess.Popen(
                [sys.executable or "python3", os.path.abspath(script_path), "--drain-cursor-queue", queue_dir],
                env=os.environ.copy(),
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                close_fds=True,
                start_new_session=True,
            )
        except Exception:
            pass


def drain_cursor_queue(queue_dir: str, process_fn, blocking: bool = False, default_script_path: str = "") -> int:
    if not queue_dir or not os.path.isdir(queue_dir):
        return 0
    lock_path = os.path.join(queue_dir, "drain.lock")
    while True:
        try:
            lock_fh = open(lock_path, "a+", encoding="utf-8")
        except Exception:
            return 0
        acquired = flock_blocking(lock_fh, 4.0) if blocking else try_flock_nb(lock_fh)
        if not acquired:
            try:
                lock_fh.close()
            except Exception:
                pass
            return 0
        try:
            drain_locked_queue_items(queue_dir, process_fn, default_script_path=default_script_path)
        finally:
            funlock(lock_fh)
            try:
                lock_fh.close()
            except Exception:
                pass
        # Race-free post-unlock check: if a producer wrote an item right before unlock, re-acquire and drain it.
        try:
            rem = [f for f in os.listdir(queue_dir) if f.endswith(".json")]
        except Exception:
            rem = []
        if not rem or blocking:
            break
    return 0


def enqueue_cursor_event(queue_dir: str, raw: bytes, argv: list, script_path: str, helper=None) -> bool:
    try:
        os.makedirs(queue_dir, mode=0o700, exist_ok=True)
        h_pid = 0
        if helper is not None:
            try:
                h_pid = int(helper.resolve_harness_pid() or 0)
            except Exception:
                h_pid = 0
        seq_name = f"{time.time_ns():020d}-{os.getpid():08d}.json"
        tmp_path = os.path.join(queue_dir, f".tmp-{seq_name}")
        final_path = os.path.join(queue_dir, seq_name)
        doc = {
            "raw_b64": base64.b64encode(raw).decode("ascii"),
            "argv": list(argv or []),
            "harness_pid": h_pid,
            "script_path": os.path.abspath(script_path) if script_path else "",
        }
        fd = os.open(tmp_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as wf:
            json.dump(doc, wf)
        os.replace(tmp_path, final_path)
        spawn_cursor_drainer_if_needed(queue_dir, script_path)
        return True
    except Exception:
        return False
