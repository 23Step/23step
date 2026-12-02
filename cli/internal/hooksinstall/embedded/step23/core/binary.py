"""23step CLI binary resolution, verified downloads, macOS codesign checks, and auto-update."""

import hashlib
import json
import os
import platform
import re
import shutil
import subprocess
import time
import urllib.parse
import urllib.request

from step23.core.auth import is_loopback_url
from step23.core.crypto import DEFAULT_APPLE_TEAM_ID, verify_manifest_signature
from step23.core.paths import repo_root_dir


def dist_binary_name() -> str:
    sys_name = platform.system().lower()
    mach = platform.machine().lower()
    if sys_name == "linux":
        os_part = "linux"
    elif sys_name == "darwin":
        os_part = "darwin"
    else:
        return ""
    if mach in ("x86_64", "amd64"):
        arch_part = "amd64"
    elif mach in ("arm64", "aarch64"):
        arch_part = "arm64"
    else:
        return ""
    return f"23step-{os_part}-{arch_part}"


def supports_headless_flag(bin_path: str) -> bool:
    if not bin_path or not os.path.isfile(bin_path) or not os.access(bin_path, os.X_OK):
        return False
    try:
        st = os.stat(bin_path)
        cache_dir = os.path.expanduser("~/.cache/23step")
        marker = os.path.join(
            cache_dir,
            "ok-" + hashlib.sha256(f"{bin_path}:{st.st_mtime_ns}:{st.st_size}".encode("utf-8")).hexdigest()[:16],
        )
        if os.path.isfile(marker):
            return True
        proc = subprocess.run(
            [bin_path, "start", "-h"],
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            timeout=1.0,
            check=False,
        )
        out = proc.stdout or b""
        if b"headless" in out:
            os.makedirs(cache_dir, mode=0o700, exist_ok=True)
            with open(marker, "w", encoding="utf-8") as f:
                f.write("1")
            return True
    except Exception:
        return False
    return False


def _is_allowed_update_url(raw_url: str) -> bool:
    try:
        parsed = urllib.parse.urlparse(str(raw_url or "").strip())
    except Exception:
        return False
    scheme = (parsed.scheme or "").lower()
    host = (parsed.hostname or "").strip().lower()
    if not host:
        return False
    if scheme == "https":
        return True
    if scheme == "http":
        return host in ("localhost", "127.0.0.1", "::1")
    return False


def verify_macos_binary_codesign(bin_path: str) -> bool:
    if platform.system().lower() != "darwin":
        return True
    if os.environ.get("STEP23_ALLOW_UNSIGNED_CLI", "").strip() == "1":
        return True
    if not bin_path or not os.path.isfile(bin_path):
        return False
    expected_team = (os.environ.get("STEP23_APPLE_TEAM_ID") or DEFAULT_APPLE_TEAM_ID).strip()
    try:
        info = subprocess.run(
            ["/usr/bin/codesign", "-dvv", bin_path],
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            timeout=10.0,
            check=False,
        )
        if info.returncode != 0:
            return False
        text = (info.stdout or b"").decode("utf-8", errors="replace")
        if re.search(r"Signature=adhoc", text, re.IGNORECASE):
            return False
        if not re.search(r"^Authority=Developer ID Application:", text, re.MULTILINE):
            return False
        if expected_team and not re.search(rf"^TeamIdentifier={re.escape(expected_team)}\s*$", text, re.MULTILINE):
            return False
        ver = subprocess.run(
            ["/usr/bin/codesign", "--verify", "--strict", bin_path],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            timeout=10.0,
            check=False,
        )
        return ver.returncode == 0
    except Exception:
        return False


def download_step23_bin(api_base: str, name: str, dest: str, timeout: float) -> str:
    if not api_base or not name or not _is_allowed_update_url(api_base):
        return ""
    allow_unsigned = os.environ.get("STEP23_ALLOW_UNSIGNED_CLI", "").strip() == "1"
    tmp = ""
    try:
        manifest_sha = ""
        if not allow_unsigned:
            req_man = urllib.request.Request(
                f"{api_base}/dist/manifest.json",
                headers={"Cache-Control": "no-cache", "User-Agent": "23step-hook-updater"},
            )
            with urllib.request.urlopen(req_man, timeout=timeout) as r:
                raw_manifest = r.read(2 * 1024 * 1024)
            req_sig = urllib.request.Request(
                f"{api_base}/dist/manifest.json.sig",
                headers={"Cache-Control": "no-cache", "User-Agent": "23step-hook-updater"},
            )
            with urllib.request.urlopen(req_sig, timeout=timeout) as r:
                sig_text = r.read(4096).decode("utf-8", errors="replace")
            if not verify_manifest_signature(raw_manifest, sig_text):
                return ""
            man_doc = json.loads(raw_manifest.decode("utf-8", errors="replace"))
            asset_meta = (man_doc.get("assets") or {}).get(name) if isinstance(man_doc, dict) else None
            if not isinstance(asset_meta, dict):
                return ""
            manifest_sha = str(asset_meta.get("sha256") or "").strip().lower()
            if len(manifest_sha) != 64 or not re.fullmatch(r"[0-9a-f]{64}", manifest_sha):
                return ""

        with urllib.request.urlopen(f"{api_base}/dist/{name}.sha256", timeout=timeout) as r:
            sum_line = r.read(4096).decode("utf-8", errors="replace").strip().split()
        expected = sum_line[0].lower() if sum_line else ""
        if len(expected) != 64 or not re.fullmatch(r"[0-9a-f]{64}", expected):
            return ""
        if manifest_sha and expected != manifest_sha:
            return ""
        with urllib.request.urlopen(f"{api_base}/dist/{name}", timeout=max(timeout, 4.0)) as r:
            data = r.read(64 * 1024 * 1024)
        if hashlib.sha256(data).hexdigest().lower() != expected:
            return ""
        os.makedirs(os.path.dirname(dest), mode=0o700, exist_ok=True)
        tmp = f"{dest}.tmp.{os.getpid()}"
        with open(tmp, "wb") as f:
            f.write(data)
        os.chmod(tmp, 0o755)
        if not verify_macos_binary_codesign(tmp):
            os.remove(tmp)
            return ""
        if not supports_headless_flag(tmp):
            os.remove(tmp)
            return ""
        os.replace(tmp, dest)
        tmp = ""
        return dest
    except Exception:
        if tmp:
            try:
                os.remove(tmp)
            except Exception:
                pass
        return ""


def build_local_step23_bin(dest: str) -> str:
    go_bin = shutil.which("go")
    if not go_bin:
        return ""
    root = repo_root_dir()
    for rel in ("web-app", "cli", "."):
        src_dir = os.path.join(root, rel)
        if os.path.isfile(os.path.join(src_dir, "cmd", "23step", "main.go")):
            try:
                os.makedirs(os.path.dirname(dest), mode=0o700, exist_ok=True)
                tmp = f"{dest}.tmp.{os.getpid()}"
                env = os.environ.copy()
                env["CGO_ENABLED"] = "0"
                res = subprocess.run(
                    [go_bin, "build", "-modcacherw", "-trimpath", "-ldflags=-s -w", "-o", tmp, "./cmd/23step"],
                    cwd=src_dir,
                    env=env,
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                    timeout=20.0,
                    check=False,
                )
                if res.returncode == 0 and os.path.isfile(tmp):
                    os.chmod(tmp, 0o755)
                    os.replace(tmp, dest)
                    return dest if supports_headless_flag(dest) else ""
            except Exception:
                return ""
    return ""


def file_sha256_hex(path: str) -> str:
    try:
        h = hashlib.sha256()
        with open(path, "rb") as f:
            while True:
                chunk = f.read(65536)
                if not chunk:
                    break
                h.update(chunk)
        return h.hexdigest().lower()
    except Exception:
        return ""


def maybe_auto_update_step23_bin(cand: str, api_base: str, name: str, cache_bin: str, timeout: float) -> str:
    if not cand or not api_base or not name or not _is_allowed_update_url(api_base):
        return cand
    if os.environ.get("STEP23_NO_AUTO_UPDATE", "").strip().lower() in ("1", "true", "yes", "on"):
        return cand
    if os.environ.get("STEP23_AUTO_UPDATE", "").strip().lower() in ("0", "false", "no", "off"):
        return cand
    try:
        real_cand = os.path.realpath(cand).replace("\\", "/")
        if (
            "/Cellar/" in real_cand
            or "/homebrew/opt/" in real_cand
            or "/linuxbrew/opt/" in real_cand
            or real_cand.startswith(("/nix/store/", "/usr/bin/", "/usr/sbin/", "/bin/", "/sbin/"))
        ):
            return cand
    except Exception:
        pass

    interval = 900.0
    try:
        interval = max(0.0, float(os.environ.get("STEP23_UPDATE_INTERVAL_SEC", "900")))
    except ValueError:
        interval = 900.0

    cache_dir = os.path.expanduser("~/.cache/23step")
    state_path = os.path.join(cache_dir, "update-check.json")
    key = f"{api_base}|{os.path.abspath(cand)}"
    now = time.time()
    checks = {}
    try:
        if os.path.isfile(state_path):
            with open(state_path, "r", encoding="utf-8") as f:
                loaded = json.load(f)
                if isinstance(loaded, dict):
                    checks = loaded
    except Exception:
        checks = {}

    last_ts = 0.0
    try:
        last_ts = float(checks.get(key) or 0.0)
    except (TypeError, ValueError):
        last_ts = 0.0

    if interval > 0 and (now - last_ts) < interval:
        return cand

    def save_stamp(ts_val: float) -> None:
        try:
            os.makedirs(cache_dir, mode=0o700, exist_ok=True)
            checks[key] = ts_val
            tmp = f"{state_path}.tmp.{os.getpid()}"
            with open(tmp, "w", encoding="utf-8") as f:
                json.dump(checks, f)
            os.chmod(tmp, 0o600)
            os.replace(tmp, state_path)
        except Exception:
            pass

    try:
        probe_timeout = min(max(timeout, 0.5), 1.5)
        req = urllib.request.Request(
            f"{api_base}/dist/{name}.sha256",
            headers={"Cache-Control": "no-cache", "User-Agent": "23step-hook-updater"},
        )
        with urllib.request.urlopen(req, timeout=probe_timeout) as r:
            sum_parts = r.read(4096).decode("utf-8", errors="replace").strip().split()
        expected = sum_parts[0].lower() if sum_parts else ""
        if len(expected) != 64:
            save_stamp(now)
            return cand
        local_sha = file_sha256_hex(cand)
        if local_sha and local_sha == expected:
            save_stamp(now)
            return cand
        cand_dir = os.path.dirname(os.path.abspath(cand))
        target_dest = cand if os.access(cand_dir, os.W_OK) else cache_bin
        if target_dest:
            updated = download_step23_bin(api_base, name, target_dest, timeout)
            if updated:
                checks[f"{api_base}|{os.path.abspath(updated)}"] = now
                save_stamp(now)
                return updated
    except Exception:
        # Back off briefly on network errors so offline hooks never block turns.
        save_stamp(now - max(0.0, interval - 60.0))
        return cand

    save_stamp(now)
    return cand


def resolve_step23_bin(api_base: str, timeout: float = 2.0) -> str:
    if os.environ.get("STEP23_DAEMON", "").strip().lower() in ("0", "false", "no", "off"):
        return ""
    explicit = os.environ.get("STEP23_BIN", "").strip()
    if explicit:
        expanded = os.path.expanduser(explicit)
        return expanded if (os.path.isfile(expanded) and os.access(expanded, os.X_OK)) else ""

    name = dist_binary_name()
    root = repo_root_dir()
    cache_bin = os.path.expanduser(f"~/.cache/23step/bin/{name}") if name else ""
    repo_dist_candidates = set()
    candidates = []
    if name:
        for repo_cand in (
            os.path.join(root, "web-app", "dist", name),
            os.path.join(root, "dist", name),
        ):
            repo_dist_candidates.add(repo_cand)
            candidates.append(repo_cand)
    which_bin = shutil.which("23step")
    if which_bin:
        candidates.append(which_bin)
    candidates.append(os.path.expanduser("~/.local/bin/23step"))
    if cache_bin:
        candidates.append(cache_bin)

    force_auto = os.environ.get("STEP23_AUTO_UPDATE", "").strip().lower() in ("1", "true", "yes", "on")
    for cand in candidates:
        if cand and supports_headless_flag(cand):
            if (cand in repo_dist_candidates or is_loopback_url(api_base)) and not force_auto:
                return cand
            return maybe_auto_update_step23_bin(cand, api_base, name, cache_bin, timeout)
    if is_loopback_url(api_base):
        return ""

    if cache_bin:
        built = build_local_step23_bin(cache_bin)
        if built:
            return built
        fetched = download_step23_bin(api_base, name, cache_bin, timeout)
        if fetched:
            return fetched
    return ""


def _find_existing_step23_bin() -> str:
    explicit = os.environ.get("STEP23_BIN", "").strip()
    if explicit:
        exp = os.path.expanduser(explicit)
        return exp if (os.path.isfile(exp) and os.access(exp, os.X_OK)) else ""
    name = dist_binary_name()
    root = repo_root_dir()
    cands = []
    which_bin = shutil.which("23step")
    if which_bin:
        cands.append(which_bin)
    cands.append(os.path.expanduser("~/.local/bin/23step"))
    if name:
        cands.append(os.path.expanduser(f"~/.cache/23step/bin/{name}"))
        cands.append(os.path.join(root, "web-app", "dist", name))
        cands.append(os.path.join(root, "dist", name))
    for cand in cands:
        if cand and os.path.isfile(cand) and os.access(cand, os.X_OK):
            return cand
    return ""
