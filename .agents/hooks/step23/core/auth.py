"""Endpoint resolution, OAuth 2.1 token refresh, and API key lookup."""

from datetime import datetime, timezone
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

try:
    import fcntl
except Exception:
    fcntl = None

from step23.core.crypto import DEFAULT_APPLE_TEAM_ID, DEFAULT_MANIFEST_PUBKEY
from step23.core.utils import first_str


DEFAULT_KEY_FILE = os.path.expanduser("~/.config/23step-otel-key")


DEFAULT_CREDENTIALS_FILE = os.path.expanduser("~/.config/23step/credentials.json")


DEFAULT_PREFS_FILE = os.path.expanduser("~/.config/23step/preferences.json")


LOCAL_NOAUTH_KEY = "__step23_local_noauth__"


def is_loopback_url(raw: str) -> bool:
    s = (raw or "").strip()
    if not s:
        return False
    try:
        u = urllib.parse.urlparse(s)
        host = (u.hostname or "").strip().lower()
        return u.scheme in ("http", "https") and host in ("127.0.0.1", "localhost", "::1")
    except Exception:
        return False


def _probe_local_server(api_base: str, timeout: float = 0.25) -> bool:
    if not is_loopback_url(api_base):
        return False
    url = _normalize_oauth_api_base(api_base).rstrip("/") + "/health"
    try:
        req = urllib.request.Request(url, headers={"Accept": "application/json"}, method="GET")
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            if getattr(resp, "status", 200) != 200:
                return False
            data = json.loads(resp.read(4096).decode("utf-8") or "{}")
            return isinstance(data, dict) and data.get("ok") is True and data.get("mode") == "local"
    except Exception:
        return False


def _auth_headers(key: str, extra: dict = None) -> dict:
    headers = dict(extra) if extra else {}
    if key and key != LOCAL_NOAUTH_KEY:
        headers["Authorization"] = "Bearer " + key
    return headers


def _parse_api_arg(argv: list = None) -> tuple:
    args = list(argv) if argv is not None else sys.argv[1:]
    api_url = ""
    is_dev = False
    i = 0
    while i < len(args):
        raw_arg = args[i] if isinstance(args[i], str) else ""
        a = raw_arg.strip()
        if a in ("--dev", "--dev-default"):
            is_dev = True
        elif a == "--api" and i + 1 < len(args) and isinstance(args[i + 1], str):
            api_url = args[i + 1].strip()
            i += 1
        elif a.startswith("--api="):
            api_url = a.split("=", 1)[1].strip()
        i += 1
    return api_url, is_dev


def resolve_otel_endpoint(argv: list = None) -> str:
    env_ep = os.environ.get("STEP23_OTEL_ENDPOINT", "").strip()
    if env_ep:
        return env_ep
    env_api = os.environ.get("STEP23_API", "").strip()
    if env_api:
        return env_api
    cli_api, cli_dev = _parse_api_arg(argv)
    if cli_api:
        return cli_api
    if cli_dev:
        return "https://dev.23step.com"
    prefs_path = os.path.expanduser(os.environ.get("STEP23_PREFS_FILE", "").strip()) or DEFAULT_PREFS_FILE
    try:
        if prefs_path and os.path.isfile(prefs_path):
            with open(prefs_path, "r", encoding="utf-8") as f:
                pdata = json.load(f)
            if isinstance(pdata, dict):
                pref_ep = first_str(pdata, ("apiEndpoint", "api_endpoint", "otelEndpoint", "otel_endpoint"))
                if pref_ep:
                    return pref_ep
    except Exception:
        pass
    return "https://api.23step.com"


def api_base_url(endpoint: str) -> str:
    url = (endpoint or "https://api.23step.com").strip().rstrip("/")
    for suffix in ("/v1/traces", "/v1/logs"):
        if url.endswith(suffix):
            url = url[: -len(suffix)]
            break
    return url.rstrip("/")


def _normalize_oauth_api_base(raw: str) -> str:
    s = (raw or "").strip()
    if not s:
        return "https://api.23step.com"
    try:
        u = urllib.parse.urlparse(s)
        if u.scheme and u.netloc:
            path = (u.path or "").rstrip("/")
            if path in ("/v1/traces", "/v1/logs"):
                path = ""
            return f"{u.scheme.lower()}://{u.netloc.lower()}{path}".rstrip("/")
    except Exception:
        pass
    return s.rstrip("/").lower()


def _parse_rfc3339_unix(raw: str) -> float:
    s = (raw or "").strip()
    if not s:
        return 0.0
    try:
        if s.endswith("Z"):
            s = s[:-1] + "+00:00"
        return datetime.fromisoformat(s).timestamp()
    except Exception:
        return 0.0


def _default_oauth_auth_base(api_base: str) -> str:
    norm = _normalize_oauth_api_base(api_base)
    if norm in ("https://api.23step.com", "https://app.23step.com"):
        return "https://app.23step.com"
    return norm


def _resolve_oauth_token(api_base: str, force_refresh: bool = False, failed_token: str = "", timeout: float = 1.6) -> str:
    cred_path = os.path.expanduser(os.environ.get("STEP23_CREDENTIALS_FILE", "").strip()) or DEFAULT_CREDENTIALS_FILE
    if not cred_path or not os.path.isfile(cred_path):
        return ""
    norm_api = _normalize_oauth_api_base(api_base)
    now = time.time()

    def _read_doc():
        try:
            with open(cred_path, "r", encoding="utf-8") as f:
                data = json.load(f)
            if isinstance(data, dict):
                return data
        except Exception:
            pass
        return {}

    if not force_refresh:
        doc = _read_doc()
        profiles = doc.get("profiles") if isinstance(doc.get("profiles"), dict) else {}
        prof = profiles.get(norm_api)
        if not isinstance(prof, dict):
            return ""
        tok = str(prof.get("access_token") or "").strip()
        exp_ts = _parse_rfc3339_unix(str(prof.get("expires_at") or ""))
        if tok and exp_ts > now + 120:
            return tok
        if not str(prof.get("refresh_token") or "").strip():
            return tok if (tok and exp_ts > now) else ""

    # Slow path: acquire cross-process lock shared with Go authstore (`credentials.lock`).
    lock_path = os.path.join(os.path.dirname(cred_path), "credentials.lock")
    lock_fh = None
    locked = False
    try:
        os.makedirs(os.path.dirname(cred_path), mode=0o700, exist_ok=True)
        lock_fh = open(lock_path, "a+", encoding="utf-8")
        if fcntl is not None:
            deadline = time.time() + min(max(timeout, 0.4), 1.2)
            while time.time() < deadline:
                try:
                    fcntl.flock(lock_fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
                    locked = True
                    break
                except Exception:
                    time.sleep(0.02)
        else:
            locked = True
    except Exception:
        locked = False

    try:
        doc = _read_doc()
        profiles = doc.get("profiles") if isinstance(doc.get("profiles"), dict) else {}
        prof = profiles.get(norm_api)
        if not isinstance(prof, dict):
            return ""
        now = time.time()
        cur_tok = str(prof.get("access_token") or "").strip()
        exp_ts = _parse_rfc3339_unix(str(prof.get("expires_at") or ""))
        if failed_token:
            if cur_tok and cur_tok != failed_token and exp_ts > now + 30:
                return cur_tok
        elif cur_tok and exp_ts > now + 120:
            return cur_tok

        refresh_tok = str(prof.get("refresh_token") or "").strip()
        if not refresh_tok or not locked:
            return cur_tok if (cur_tok and exp_ts > now) else ""

        auth_base = str(prof.get("auth_base") or "").strip().rstrip("/") or _default_oauth_auth_base(norm_api)
        client_id = str(prof.get("client_id") or "").strip() or "23step-cli"
        payload = json.dumps({
            "grant_type": "refresh_token",
            "refresh_token": refresh_tok,
            "client_id": client_id,
            "resource": norm_api,
        }).encode("utf-8")
        req = urllib.request.Request(
            auth_base + "/oauth/token",
            data=payload,
            headers={"Content-Type": "application/json", "Accept": "application/json"},
            method="POST",
        )
        try:
            with urllib.request.urlopen(req, timeout=min(max(timeout, 0.5), 1.8)) as resp:
                if getattr(resp, "status", 200) != 200:
                    return cur_tok if (cur_tok and exp_ts > now) else ""
                raw_resp = resp.read(65536)
            parsed = json.loads(raw_resp.decode("utf-8"))
        except Exception:
            return cur_tok if (cur_tok and exp_ts > now) else ""

        new_access = str(parsed.get("access_token") or "").strip()
        if not new_access:
            return cur_tok if (cur_tok and exp_ts > now) else ""
        new_refresh = str(parsed.get("refresh_token") or "").strip() or refresh_tok
        try:
            ttl = int(parsed.get("expires_in") or 3600)
        except Exception:
            ttl = 3600
        if ttl <= 0:
            ttl = 3600
        now_dt = datetime.now(timezone.utc)
        exp_dt = datetime.fromtimestamp(now_dt.timestamp() + ttl, tz=timezone.utc)
        updated = dict(prof)
        updated["api_base"] = norm_api
        updated["auth_base"] = auth_base
        updated["client_id"] = client_id
        updated["access_token"] = new_access
        updated["refresh_token"] = new_refresh
        updated["expires_at"] = exp_dt.strftime("%Y-%m-%dT%H:%M:%SZ")
        if parsed.get("scope"):
            updated["scopes"] = str(parsed["scope"]).split()
        for k in ("email", "org_id", "org_name", "session_id"):
            if parsed.get(k):
                updated[k] = str(parsed[k]).strip()
        updated["updated_at"] = now_dt.strftime("%Y-%m-%dT%H:%M:%SZ")
        out_doc = dict(doc) if isinstance(doc, dict) else {}
        out_doc["version"] = out_doc.get("version") or 1
        out_profiles = dict(profiles)
        out_profiles[norm_api] = updated
        out_doc["profiles"] = out_profiles

        tmp_path = f"{cred_path}.tmp.{os.getpid()}"
        try:
            fd = os.open(tmp_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
            with os.fdopen(fd, "w", encoding="utf-8") as wf:
                json.dump(out_doc, wf, indent=2)
                wf.write("\n")
            os.chmod(tmp_path, 0o600)
            os.replace(tmp_path, cred_path)
            os.chmod(cred_path, 0o600)
        except Exception:
            try:
                os.remove(tmp_path)
            except Exception:
                pass
        return new_access
    finally:
        if locked and fcntl is not None and lock_fh is not None:
            try:
                fcntl.flock(lock_fh.fileno(), fcntl.LOCK_UN)
            except Exception:
                pass
        if lock_fh is not None:
            try:
                lock_fh.close()
            except Exception:
                pass


def resolve_otel_key(argv: list = None) -> str:
    if "STEP23_OTEL_KEY" in os.environ:
        return os.environ["STEP23_OTEL_KEY"].strip()
    token = os.environ.get("STEP23_TOKEN", "").strip()
    if token:
        return token
    explicit_file = os.path.expanduser(os.environ.get("STEP23_OTEL_KEY_FILE", "").strip())
    if explicit_file:
        try:
            if os.path.isfile(explicit_file):
                with open(explicit_file, "r", encoding="utf-8") as f:
                    val = f.read().strip()
                if val:
                    return val
        except Exception:
            pass
    # Primary path (Option 2): OAuth 2.1 credentials (~/.config/23step/credentials.json).
    oauth_tok = _resolve_oauth_token(resolve_otel_endpoint(argv))
    if oauth_tok:
        return oauth_tok
    # Optional fallback: static API key files.
    _, cli_dev = _parse_api_arg(argv)
    dev_files = (
        [os.path.expanduser("~/.config/23step-dev-key"), os.path.expanduser("~/.config/23step/otel-key-dev")]
        if cli_dev
        else []
    )
    candidates = dev_files + [DEFAULT_KEY_FILE]
    for key_file in candidates:
        try:
            if key_file and os.path.isfile(key_file):
                with open(key_file, "r", encoding="utf-8") as f:
                    val = f.read().strip()
                if val:
                    return val
        except Exception:
            continue
    ep = resolve_otel_endpoint(argv)
    if _probe_local_server(ep):
        return LOCAL_NOAUTH_KEY
    return ""
