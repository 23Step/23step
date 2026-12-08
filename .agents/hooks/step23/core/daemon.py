"""Headless screenshot daemon lifecycle and background reconciler spawning."""

import hashlib
import json
import os
import signal
import subprocess
import time

from step23.core.auth import LOCAL_NOAUTH_KEY
from step23.core.binary import (
    _find_existing_step23_bin,
    _is_allowed_update_url,
    build_local_step23_bin,
    dist_binary_name,
    download_step23_bin,
    file_sha256_hex,
    maybe_auto_update_step23_bin,
    resolve_step23_bin,
    supports_headless_flag,
    verify_macos_binary_codesign,
)
from step23.core.cdp import claim_cdp_port, release_cdp_ports
from step23.core.markers import save_last_step_url
from step23.core.state import (
    _release_spec_lock,
    _try_acquire_spec_lock,
    _url_origin,
    get_active_api_base,
    pid_alive,
    read_lock_pid,
)
from step23.core.utils import resolve_hostname


def read_daemon_run_id(state_dir: str, api_base: str = "") -> str:
    status_path = os.path.join(state_dir, "status.json")
    try:
        with open(status_path, "r", encoding="utf-8") as f:
            st = json.load(f)
        if not isinstance(st, dict) or st.get("state") != "running":
            return ""
        pid = int(st.get("pid") or 0)
        if not pid_alive(pid):
            return ""
        step_url = str(st.get("step_url") or "").strip()
        rid = str(st.get("run_id") or "").strip()
        eff_api = (api_base or get_active_api_base() or "").strip().rstrip("/")
        if eff_api and step_url:
            want_origin = _url_origin(eff_api)
            got_origin = _url_origin(step_url)
            if want_origin and got_origin and want_origin != got_origin:
                return ""
        if step_url:
            save_last_step_url(state_dir, step_url, run_id=rid, api_base=eff_api)
        return rid
    except Exception:
        return ""


def ensure_daemon(
    api_base: str,
    key: str,
    session_id: str,
    state_dir: str,
    prompt: str,
    timeout: float,
    cdp_url: str = "",
    previous_run_id: str = "",
    is_background: bool = False,
    background_kind: str = "",
    attach_run_id: str = "",
) -> str:
    effective_cdp = (cdp_url or os.environ.get("STEP23_CDP_URL", "")).strip()
    claim_cdp_port(effective_cdp, session_id, state_dir)
    existing = read_daemon_run_id(state_dir, api_base=api_base)
    if existing:
        return existing
    bin_path = resolve_step23_bin(api_base, timeout)
    if not bin_path:
        return ""
    try:
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        cmd = [
            bin_path,
            "start",
            "--headless",
            "--join-session",
            "--max-duration",
            "30m",
            "--api",
            api_base,
            "--session",
            session_id,
            "--state-dir",
            state_dir,
        ]
        if attach_run_id:
            cmd.extend(["--run-id", attach_run_id])
        if prompt:
            cmd.extend(["--prompt", prompt])
        if effective_cdp:
            cmd.extend(["--cdp", effective_cdp])
        env = os.environ.copy()
        if key and key != LOCAL_NOAUTH_KEY and not key.startswith("sto_"):
            env["STEP23_TOKEN"] = key
        elif key and (key == LOCAL_NOAUTH_KEY or key.startswith("sto_")):
            env.pop("STEP23_TOKEN", None)
        host = resolve_hostname()
        if host and not env.get("STEP23_HOSTNAME"):
            env["STEP23_HOSTNAME"] = host
        if previous_run_id:
            env["STEP23_PREVIOUS_STEP"] = previous_run_id
        if is_background or background_kind:
            env["STEP23_BACKGROUND"] = "1"
        if background_kind:
            env["STEP23_BACKGROUND_KIND"] = background_kind
        proc = subprocess.Popen(
            cmd,
            env=env,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        deadline = time.time() + min(max(timeout, 0.8), 2.5)
        while time.time() < deadline:
            rid = read_daemon_run_id(state_dir, api_base=api_base)
            if rid:
                return rid
            if proc.poll() is not None:
                break
            time.sleep(0.025)
    except Exception:
        return ""
    return read_daemon_run_id(state_dir, api_base=api_base)


def stop_daemon(api_base: str, state_dir: str, session_id: str = "") -> None:
    try:
        running_rid = read_daemon_run_id(state_dir, api_base=api_base)
        lock_pid = read_lock_pid(state_dir)
        if not running_rid and not pid_alive(lock_pid):
            return
        bin_path = resolve_step23_bin(api_base, 1.0)
        if bin_path:
            try:
                subprocess.run(
                    [bin_path, "stop", "--state-dir", state_dir],
                    stdin=subprocess.DEVNULL,
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                    timeout=6.0,
                    check=False,
                )
            except Exception:
                pass
        lock_pid = read_lock_pid(state_dir)
        if pid_alive(lock_pid):
            try:
                os.kill(lock_pid, signal.SIGTERM)
            except Exception:
                pass
        try:
            os.remove(os.path.join(state_dir, "status.json"))
        except Exception:
            pass
    finally:
        release_cdp_ports(session_id, state_dir)


def _reconcile_state_dir() -> str:
    env_dir = os.environ.get("STEP23_RECONCILE_STATE_DIR", "").strip()
    if env_dir:
        return os.path.expanduser(env_dir)
    xdg = os.environ.get("XDG_DATA_HOME", "").strip()
    if xdg:
        return os.path.join(xdg, "23step", "reconcile")
    return os.path.expanduser("~/.local/share/23step/reconcile")


def maybe_spawn_reconciler_daemon(api_base: str, key: str) -> None:
    """Spawns a singleton `23step reconcile --watch --idle-exit 15m` background process if none is active."""
    if not api_base or not key:
        return
    if os.environ.get("STEP23_DISABLE_RECONCILER", "").strip().lower() in ("1", "true", "yes"):
        return
    force_on = os.environ.get("STEP23_ENABLE_RECONCILER", "").strip().lower() in ("1", "true", "yes")
    if not force_on:
        if os.environ.get("STEP23_DISABLE_BG_WATCHER", "").strip().lower() in ("1", "true", "yes"):
            return
        if os.environ.get("STEP23_DAEMON", "").strip().lower() in ("0", "false", "no", "off"):
            return
        if "STEP23_STATE_DIR" in os.environ or "STEP23_STATE_ROOT" in os.environ:
            return
    bin_path = _find_existing_step23_bin()
    if not bin_path:
        return
    try:
        r_dir = _reconcile_state_dir()
        os.makedirs(r_dir, mode=0o700, exist_ok=True)
        norm_api = api_base.strip().rstrip("/").lower()
        ep_hash = hashlib.sha256(norm_api.encode("utf-8")).hexdigest()[:12]
        lock_path = os.path.join(r_dir, f"reconcile-{ep_hash}.lock")
        probe = _try_acquire_spec_lock(lock_path)
        if probe is None and os.name != "nt":
            return
        _release_spec_lock(probe)
        child_env = os.environ.copy()
        if key and key != LOCAL_NOAUTH_KEY and not key.startswith("sto_"):
            child_env["STEP23_TOKEN"] = key
        elif key and (key == LOCAL_NOAUTH_KEY or key.startswith("sto_")):
            child_env.pop("STEP23_TOKEN", None)
        enable_launches = os.environ.get("STEP23_ENABLE_LAUNCHES", "").strip().lower() in ("1", "true", "yes", "on")
        cmd = [bin_path, "reconcile", "--api", api_base, "--watch", "--idle-exit", "15m"]
        cmd.append("--enable-launches" if enable_launches else "--no-launches")
        subprocess.Popen(
            cmd,
            env=child_env,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            close_fds=True,
            start_new_session=True,
        )
    except Exception:
        pass


__all__ = [
    "_find_existing_step23_bin",
    "_is_allowed_update_url",
    "_reconcile_state_dir",
    "build_local_step23_bin",
    "dist_binary_name",
    "download_step23_bin",
    "ensure_daemon",
    "file_sha256_hex",
    "maybe_auto_update_step23_bin",
    "maybe_spawn_reconciler_daemon",
    "read_daemon_run_id",
    "resolve_step23_bin",
    "stop_daemon",
    "supports_headless_flag",
    "verify_macos_binary_codesign",
]
