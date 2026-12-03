"""23step CLI binary resolution, verified downloads, macOS codesign checks, and auto-update."""

import hashlib
import io
import json
import os
import platform
import re
import shutil
import subprocess
import tarfile
import time
import urllib.error
import urllib.parse
import urllib.request

from step23.core.auth import is_loopback_url
from step23.core.crypto import DEFAULT_APPLE_TEAM_ID, verify_manifest_signature
from step23.core.paths import repo_root_dir

DEFAULT_UPDATE_URL = "https://github.com/23Step/23step/releases/latest/download"
_GITHUB_RELEASE_PATH_RE = re.compile(r"/releases/(?:latest/download|download/[^/]+)$", re.IGNORECASE)
_MAX_REDIRECTS = 8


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


def resolve_update_base(explicit: str = "") -> str:
    for raw in (explicit, os.environ.get("STEP23_UPDATE_URL", ""), DEFAULT_UPDATE_URL):
        cand = str(raw or "").strip().rstrip("/")
        if cand and _is_allowed_update_url(cand):
            return cand
    return DEFAULT_UPDATE_URL


def resolve_update_feed(raw_base: str = "") -> tuple:
    """Return (feed_base, manifest_url, sig_url, is_legacy_dist) for an update feed."""
    base = str(raw_base or "").strip().rstrip("/") or resolve_update_base()
    lower = base.lower()
    if lower.endswith("/manifest.json"):
        feed_base = base[: -len("/manifest.json")]
        is_legacy_dist = feed_base.lower().endswith("/dist")
    elif lower.endswith("/dist"):
        feed_base = base
        is_legacy_dist = True
    elif _GITHUB_RELEASE_PATH_RE.search(base):
        feed_base = base
        is_legacy_dist = False
    else:
        feed_base = f"{base}/dist"
        is_legacy_dist = True
    return feed_base, f"{feed_base}/manifest.json", f"{feed_base}/manifest.json.sig", is_legacy_dist


class _SafeUpdateRedirectHandler(urllib.request.HTTPRedirectHandler):
    def __init__(self, track_manifest: bool = False):
        super().__init__()
        self.track_manifest = track_manifest
        self.redirect_count = 0
        self.manifest_url = ""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        self.redirect_count += 1
        if self.redirect_count > _MAX_REDIRECTS:
            raise urllib.error.URLError("too many redirects")
        resolved = urllib.parse.urljoin(req.full_url, newurl)
        if not _is_allowed_update_url(resolved):
            raise urllib.error.URLError(f"refusing insecure redirect: {resolved}")
        if self.track_manifest and urllib.parse.urlparse(resolved).path.endswith("/manifest.json"):
            self.manifest_url = resolved
        return super().redirect_request(req, fp, code, msg, headers, resolved)


def _http_get_bytes(url: str, timeout: float, max_bytes: int, track_manifest: bool = False) -> tuple:
    if not _is_allowed_update_url(url):
        raise ValueError(f"insecure update URL: {url}")
    handler = _SafeUpdateRedirectHandler(track_manifest=track_manifest)
    if track_manifest and urllib.parse.urlparse(url).path.endswith("/manifest.json"):
        handler.manifest_url = url
    opener = urllib.request.build_opener(handler)
    req = urllib.request.Request(
        url,
        headers={"Cache-Control": "no-cache", "User-Agent": "23step-hook-updater"},
    )
    with opener.open(req, timeout=timeout) as r:
        data = r.read(max_bytes + 1)
        if len(data) > max_bytes:
            raise ValueError("update payload exceeds maximum allowed size")
        return data, (handler.manifest_url or url)


def _fetch_verified_manifest(update_base: str, timeout: float, allow_unsigned: bool) -> tuple:
    feed_base, manifest_url, sig_url, is_legacy_dist = resolve_update_feed(update_base)
    raw_manifest, effective_manifest_url = _http_get_bytes(
        manifest_url, timeout=timeout, max_bytes=2 * 1024 * 1024, track_manifest=True
    )
    effective_sig_url = (
        f"{effective_manifest_url}.sig"
        if urllib.parse.urlparse(effective_manifest_url).path.endswith("/manifest.json")
        else sig_url
    )
    if not allow_unsigned:
        sig_bytes, _ = _http_get_bytes(effective_sig_url, timeout=timeout, max_bytes=4096)
        sig_text = sig_bytes.decode("utf-8", errors="replace")
        if not verify_manifest_signature(raw_manifest, sig_text):
            return None, effective_manifest_url, feed_base, is_legacy_dist
    man_doc = json.loads(raw_manifest.decode("utf-8", errors="replace"))
    if not isinstance(man_doc, dict):
        return None, effective_manifest_url, feed_base, is_legacy_dist
    return man_doc, effective_manifest_url, feed_base, is_legacy_dist


def _extract_binary_from_targz(archive_bytes: bytes, binary_name: str = "23step") -> bytes:
    with tarfile.open(fileobj=io.BytesIO(archive_bytes), mode="r:gz") as tf:
        for member in tf.getmembers():
            if not member.isfile():
                continue
            if os.path.basename(member.name) == binary_name:
                f = tf.extractfile(member)
                if f is None:
                    return b""
                data = f.read(64 * 1024 * 1024 + 1)
                if len(data) > 64 * 1024 * 1024:
                    return b""
                return data
    return b""


def download_step23_bin(api_base: str, name: str, dest: str, timeout: float) -> str:
    update_base = str(api_base or "").strip() or resolve_update_base()
    if not update_base or not name or not _is_allowed_update_url(update_base):
        return ""
    allow_unsigned = os.environ.get("STEP23_ALLOW_UNSIGNED_CLI", "").strip() == "1"
    tmp = ""
    try:
        man_doc, effective_manifest_url, feed_base, is_legacy_dist = _fetch_verified_manifest(
            update_base, timeout=timeout, allow_unsigned=allow_unsigned
        )
        asset_meta = None
        if isinstance(man_doc, dict):
            cand_meta = (man_doc.get("assets") or {}).get(name)
            if isinstance(cand_meta, dict):
                asset_meta = cand_meta
        if not allow_unsigned and not asset_meta:
            return ""

        manifest_sha = str((asset_meta or {}).get("sha256") or "").strip().lower()
        if manifest_sha and not re.fullmatch(r"[0-9a-f]{64}", manifest_sha):
            manifest_sha = ""
        if not allow_unsigned and not manifest_sha:
            return ""
        archive_sha = str((asset_meta or {}).get("archive_sha256") or "").strip().lower()
        if archive_sha and not re.fullmatch(r"[0-9a-f]{64}", archive_sha):
            archive_sha = ""

        raw_asset_url = str((asset_meta or {}).get("url") or "").strip()
        asset_url = (
            urllib.parse.urljoin(effective_manifest_url, raw_asset_url)
            if raw_asset_url
            else f"{feed_base}/{name}"
        )
        if not _is_allowed_update_url(asset_url):
            return ""

        expected = manifest_sha
        if is_legacy_dist or not expected:
            try:
                sum_bytes, _ = _http_get_bytes(f"{asset_url}.sha256", timeout=timeout, max_bytes=4096)
                sum_parts = sum_bytes.decode("utf-8", errors="replace").strip().split()
                sidecar = sum_parts[0].lower() if sum_parts else ""
                if not re.fullmatch(r"[0-9a-f]{64}", sidecar):
                    return ""
                if expected and sidecar != expected:
                    return ""
                expected = sidecar
            except Exception:
                if not expected:
                    return ""

        raw_payload, _ = _http_get_bytes(asset_url, timeout=max(timeout, 4.0), max_bytes=64 * 1024 * 1024)
        lower_path = urllib.parse.urlparse(asset_url).path.lower()
        if lower_path.endswith(".tar.gz") or lower_path.endswith(".tgz"):
            if archive_sha and hashlib.sha256(raw_payload).hexdigest().lower() != archive_sha:
                return ""
            data = _extract_binary_from_targz(raw_payload, "23step")
            if not data:
                return ""
        else:
            data = raw_payload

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


def _is_package_managed_bin(cand: str) -> bool:
    try:
        real_cand = os.path.realpath(cand).replace("\\", "/")
        if (
            "/Cellar/" in real_cand
            or "/homebrew/opt/" in real_cand
            or "/linuxbrew/opt/" in real_cand
            or "/uv/tools/" in real_cand
            or "/pipx/venvs/" in real_cand
            or real_cand.startswith(("/nix/store/", "/usr/bin/", "/usr/sbin/", "/bin/", "/sbin/"))
        ):
            return True
        if os.path.isfile(os.path.join(os.path.dirname(os.path.dirname(real_cand)), "pyvenv.cfg")):
            return True
    except Exception:
        pass
    return False


def maybe_auto_update_step23_bin(cand: str, api_base: str, name: str, cache_bin: str, timeout: float) -> str:
    update_base = str(api_base or "").strip() or resolve_update_base()
    if not cand or not update_base or not name or not _is_allowed_update_url(update_base):
        return cand
    if os.environ.get("STEP23_NO_AUTO_UPDATE", "").strip().lower() in ("1", "true", "yes", "on"):
        return cand
    if os.environ.get("STEP23_AUTO_UPDATE", "").strip().lower() in ("0", "false", "no", "off"):
        return cand
    if _is_package_managed_bin(cand):
        return cand

    interval = 1800.0
    try:
        interval = max(0.0, float(os.environ.get("STEP23_UPDATE_INTERVAL_SEC", "1800")))
    except ValueError:
        interval = 1800.0

    cache_dir = os.path.expanduser("~/.cache/23step")
    state_path = os.path.join(cache_dir, "update-check.json")
    key = f"{update_base}|{os.path.abspath(cand)}"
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
        probe_timeout = min(max(timeout, 0.5), 2.0)
        allow_unsigned = os.environ.get("STEP23_ALLOW_UNSIGNED_CLI", "").strip() == "1"
        man_doc, _, _, _ = _fetch_verified_manifest(
            update_base, timeout=probe_timeout, allow_unsigned=allow_unsigned
        )
        asset_meta = (man_doc.get("assets") or {}).get(name) if isinstance(man_doc, dict) else None
        expected = str((asset_meta or {}).get("sha256") or "").strip().lower()
        if not re.fullmatch(r"[0-9a-f]{64}", expected):
            save_stamp(now)
            return cand
        local_sha = file_sha256_hex(cand)
        if local_sha and local_sha == expected:
            save_stamp(now)
            return cand
        cand_dir = os.path.dirname(os.path.abspath(cand))
        target_dest = cand if os.access(cand_dir, os.W_OK) else cache_bin
        if target_dest:
            updated = download_step23_bin(update_base, name, target_dest, timeout)
            if updated:
                checks[f"{update_base}|{os.path.abspath(updated)}"] = now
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

    update_base = resolve_update_base()
    explicit_update = bool(os.environ.get("STEP23_UPDATE_URL", "").strip())
    force_auto = os.environ.get("STEP23_AUTO_UPDATE", "").strip().lower() in ("1", "true", "yes", "on")
    for cand in candidates:
        if cand and supports_headless_flag(cand):
            if (cand in repo_dist_candidates or is_loopback_url(api_base)) and not (force_auto or explicit_update):
                return cand
            return maybe_auto_update_step23_bin(cand, update_base, name, cache_bin, timeout)
    if is_loopback_url(api_base) and not explicit_update:
        return ""

    if cache_bin:
        built = build_local_step23_bin(cache_bin)
        if built:
            return built
        fetched = download_step23_bin(update_base, name, cache_bin, timeout)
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
