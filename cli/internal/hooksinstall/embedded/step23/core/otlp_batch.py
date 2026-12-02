"""On-disk mid-turn OTLP span batch queue and background flusher worker."""

import json
import os
import subprocess
import sys
import time

try:
    import fcntl
except Exception:
    fcntl = None

from step23.core.auth import _parse_api_arg, api_base_url, resolve_otel_endpoint, resolve_otel_key
from step23.core.paths import entrypoint_script_path
from step23.core.state import (
    _endpoint_state_dir,
    get_active_api_base,
    set_active_api_base,
)


def otel_batch_dir(state_dir: str, api_base: str = "") -> str:
    base = _endpoint_state_dir(state_dir, api_base)
    return os.path.join(base, "otel_batch_q") if base else ""


def otel_batch_window_sec() -> float:
    if os.environ.get("STEP23_SYNC_EXPORT", "").strip().lower() in ("1", "true", "yes"):
        return 0.0
    raw = os.environ.get("STEP23_BATCH_WINDOW_SEC", "").strip()
    if not raw:
        return 3.0
    try:
        val = float(raw)
        return val if val > 0 else 0.0
    except Exception:
        return 3.0


def otel_batch_max_spans() -> int:
    raw = os.environ.get("STEP23_BATCH_MAX_SPANS", "").strip()
    if not raw:
        return 15
    try:
        val = int(raw)
        return max(2, min(val, 200))
    except Exception:
        return 15


def _batch_flock_nb(fh) -> bool:
    if fcntl is None:
        return True
    try:
        fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        return True
    except Exception:
        return False


def _batch_flock_wait(fh, timeout_sec: float) -> bool:
    if fcntl is None:
        return True
    deadline = time.time() + max(0.05, timeout_sec)
    while time.time() < deadline:
        if _batch_flock_nb(fh):
            return True
        time.sleep(0.02)
    return False


def _batch_funlock(fh) -> None:
    if fcntl is None or fh is None:
        return
    try:
        fcntl.flock(fh.fileno(), fcntl.LOCK_UN)
    except Exception:
        pass


def _collect_queued_batch_items(qdir: str) -> tuple:
    """Read and return (file_paths, parsed_items) sorted chronologically."""
    if not qdir or not os.path.isdir(qdir):
        return [], []
    try:
        names = sorted(f for f in os.listdir(qdir) if f.endswith(".json"))
    except Exception:
        return [], []
    paths = []
    items = []
    for name in names:
        fpath = os.path.join(qdir, name)
        try:
            with open(fpath, "r", encoding="utf-8") as rf:
                data = json.load(rf)
            if isinstance(data, dict) and isinstance(data.get("spans"), list) and data["spans"]:
                paths.append(fpath)
                items.append(data)
            else:
                os.remove(fpath)
        except Exception:
            try:
                os.remove(fpath)
            except Exception:
                pass
    return paths, items


def _spawn_otel_batch_flusher_if_needed(state_dir: str) -> None:
    qdir = otel_batch_dir(state_dir)
    if not qdir or not os.path.isdir(qdir):
        return
    lock_path = os.path.join(qdir, "flush.lock")
    need_spawn = True
    if fcntl is not None:
        try:
            probe_fh = open(lock_path, "a+", encoding="utf-8")
            if _batch_flock_nb(probe_fh):
                _batch_funlock(probe_fh)
                need_spawn = True
            else:
                need_spawn = False
            probe_fh.close()
        except Exception:
            need_spawn = True
    if need_spawn:
        try:
            cmd = [sys.executable or "python3", entrypoint_script_path(), "--flush-otel-batch", state_dir]
            explicit_api, is_dev_flag = _parse_api_arg(sys.argv[1:])
            active_api = get_active_api_base()
            if explicit_api:
                cmd.extend(["--api", explicit_api])
            elif active_api:
                cmd.extend(["--api", active_api])
            if is_dev_flag:
                cmd.append("--dev")
            subprocess.Popen(
                cmd,
                env=os.environ.copy(),
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                close_fds=True,
                start_new_session=True,
            )
        except Exception:
            pass


def enqueue_otel_batch_spans(
    endpoint: str,
    key: str,
    session_id: str,
    run_id: str,
    spans: list,
    timeout: float,
    client_name: str = "gemini",
    previous_run_id: str = "",
    is_background: bool = False,
    background_kind: str = "",
    session_meta: dict = None,
    state_dir: str = "",
) -> str:
    from step23.core.otlp import _build_resource_attrs

    qdir = otel_batch_dir(state_dir)
    if not qdir:
        return ""
    os.makedirs(qdir, mode=0o700, exist_ok=True)
    res_attrs = _build_resource_attrs(
        session_id=session_id,
        run_id=run_id,
        client_name=client_name,
        previous_run_id=previous_run_id,
        is_background=is_background,
        background_kind=background_kind,
        session_meta=session_meta,
    )
    item = {
        "endpoint": (endpoint or "https://api.23step.com").strip().rstrip("/"),
        "run_id": run_id,
        "res_attrs": res_attrs,
        "spans": spans,
        "enqueued_at": time.time(),
    }
    fname = f"{time.time_ns():020d}-{os.getpid()}.json"
    fpath = os.path.join(qdir, fname)
    tmp = f"{fpath}.tmp"
    with open(tmp, "w", encoding="utf-8") as wf:
        json.dump(item, wf)
    os.replace(tmp, fpath)

    # Flush immediately when the pending span threshold is reached.
    try:
        _, pending = _collect_queued_batch_items(qdir)
        total_spans = sum(len(it.get("spans") or []) for it in pending)
        if total_spans >= otel_batch_max_spans():
            return flush_otel_batch(state_dir, endpoint, key, timeout)
    except Exception:
        pass
    _spawn_otel_batch_flusher_if_needed(state_dir)
    return run_id


def flush_otel_batch(
    state_dir: str,
    endpoint: str,
    key: str,
    timeout: float,
    extra_entries: list = None,
    run_id: str = "",
) -> str:
    """Synchronously drain any queued batch spans for state_dir (plus optional
    extra_entries for the current hook) in a single gzip-compressed POST."""
    from step23.core.otlp import _merge_resource_spans, _post_otlp_resource_spans

    qdir = otel_batch_dir(state_dir) if state_dir else ""
    lock_fh = None
    locked = False
    if qdir and os.path.isdir(qdir):
        try:
            lock_fh = open(os.path.join(qdir, "flush.lock"), "a+", encoding="utf-8")
            locked = _batch_flock_wait(lock_fh, min(max(timeout, 0.1), 0.5))
        except Exception:
            locked = False
    try:
        paths, items = ([], [])
        if locked and qdir:
            paths, items = _collect_queued_batch_items(qdir)
        by_endpoint = {}
        ep_order = []
        default_ep = (endpoint or "https://api.23step.com").strip().rstrip("/")
        last_rid = run_id

        def _add(ep: str, res_attrs: dict, spans: list, rid: str):
            nonlocal last_rid
            norm_ep = (ep or default_ep).strip().rstrip("/")
            if norm_ep not in by_endpoint:
                by_endpoint[norm_ep] = {"entries": [], "run_id": rid}
                ep_order.append(norm_ep)
            by_endpoint[norm_ep]["entries"].append((res_attrs, spans))
            if rid:
                by_endpoint[norm_ep]["run_id"] = rid
                if not last_rid:
                    last_rid = rid

        for it in items:
            _add(
                str(it.get("endpoint") or default_ep),
                it.get("res_attrs") if isinstance(it.get("res_attrs"), dict) else {},
                it.get("spans") if isinstance(it.get("spans"), list) else [],
                str(it.get("run_id") or ""),
            )
        for res_attrs, spans in (extra_entries or []):
            _add(default_ep, res_attrs, spans, run_id)

        if not ep_order:
            return last_rid

        # Remove claimed spool files before posting so a slow network call never causes duplicates.
        for fp in paths:
            try:
                os.remove(fp)
            except Exception:
                pass

        exported_rid = ""
        for ep in ep_order:
            rs = _merge_resource_spans(by_endpoint[ep]["entries"])
            if not rs:
                continue
            rid = _post_otlp_resource_spans(
                ep,
                key,
                rs,
                timeout,
                state_dir=state_dir,
                run_id=by_endpoint[ep]["run_id"] or run_id,
            )
            if rid:
                exported_rid = rid
        return exported_rid or last_rid
    finally:
        if locked and lock_fh is not None:
            _batch_funlock(lock_fh)
        if lock_fh is not None:
            try:
                lock_fh.close()
            except Exception:
                pass


def run_otel_batch_flusher(state_dir: str) -> int:
    from step23.core.otlp import _merge_resource_spans, _post_otlp_resource_spans

    set_active_api_base(api_base_url(resolve_otel_endpoint(sys.argv[1:])))
    qdir = otel_batch_dir(state_dir)
    if not qdir or not os.path.isdir(qdir):
        return 0
    key = resolve_otel_key(sys.argv[1:])
    if not key:
        return 0
    window = otel_batch_window_sec()
    if window <= 0:
        window = 0.05
    max_spans = otel_batch_max_spans()
    timeout = 4.0
    try:
        timeout = max(2.0, min(float(os.environ.get("STEP23_OTEL_TIMEOUT", "4")), 10.0))
    except Exception:
        timeout = 4.0

    lock_path = os.path.join(qdir, "flush.lock")
    while True:
        try:
            lock_fh = open(lock_path, "a+", encoding="utf-8")
        except Exception:
            return 0
        if not _batch_flock_nb(lock_fh):
            try:
                lock_fh.close()
            except Exception:
                pass
            return 0
        try:
            while True:
                paths, items = _collect_queued_batch_items(qdir)
                if not paths:
                    break
                oldest = min((float(it.get("enqueued_at") or 0.0) for it in items), default=0.0)
                total_spans = sum(len(it.get("spans") or []) for it in items)
                wait_rem = (oldest + window) - time.time() if oldest > 0 else 0.0
                if total_spans < max_spans and wait_rem > 0:
                    # Release lock briefly so synchronous Stop/turn-start flushes don't wait on us!
                    _batch_funlock(lock_fh)
                    time.sleep(min(0.15, wait_rem))
                    if not _batch_flock_nb(lock_fh):
                        return 0
                    continue
                by_endpoint = {}
                ep_order = []
                for it in items:
                    ep = str(it.get("endpoint") or "https://api.23step.com").strip().rstrip("/")
                    if ep not in by_endpoint:
                        by_endpoint[ep] = {"entries": [], "run_id": str(it.get("run_id") or "")}
                        ep_order.append(ep)
                    by_endpoint[ep]["entries"].append(
                        (it.get("res_attrs") if isinstance(it.get("res_attrs"), dict) else {}, it.get("spans") or [])
                    )
                    if it.get("run_id"):
                        by_endpoint[ep]["run_id"] = str(it.get("run_id"))
                for fp in paths:
                    try:
                        os.remove(fp)
                    except Exception:
                        pass
                for ep in ep_order:
                    rs = _merge_resource_spans(by_endpoint[ep]["entries"])
                    if not rs:
                        continue
                    try:
                        _post_otlp_resource_spans(
                            ep,
                            key,
                            rs,
                            timeout,
                            state_dir=state_dir,
                            run_id=by_endpoint[ep]["run_id"],
                        )
                    except Exception:
                        pass
                time.sleep(0.1)
        finally:
            _batch_funlock(lock_fh)
            try:
                lock_fh.close()
            except Exception:
                pass
        # Race-free post-unlock check for any spans enqueued right before unlock.
        try:
            rem = [f for f in os.listdir(qdir) if f.endswith(".json")]
        except Exception:
            rem = []
        if not rem:
            break
    return 0
