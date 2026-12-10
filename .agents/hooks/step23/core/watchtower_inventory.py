"""Watchtower passive local inventory discovery (zero-secret, stdlib-only)."""

import glob
import hashlib
import json
import os
import re
import socket
import subprocess
import sys
import time
import urllib.parse

from step23.core.auth import _auth_headers
from step23.core.utils import first_str, resolve_hostname

DEFAULT_INVENTORY_TIMEOUT_S = 0.45
DEFAULT_INVENTORY_INTERVAL_S = 600.0
MAX_CONFIG_FILE_BYTES = 2 * 1024 * 1024
MAX_INVENTORY_ITEMS = 250
MAX_BG_POST_BYTES = 48 * 1024

_HOOK_EVENT_KEY_RE = re.compile(r"^[A-Za-z0-9_.-]{1,64}$")
_RULE_FILES_EXACT = ("AGENTS.md", "CLAUDE.md", "GEMINI.md", ".cursorrules", ".windsurfrules", ".github/copilot-instructions.md")
_DEDICATED_HOOK_FILES = (".agents/hooks.json", ".cursor/hooks.json", ".codex/hooks.json")
_SETTINGS_HOOK_FILES = (".claude/settings.json", ".gemini/settings.json")

_BG_INVENTORY_POST_CODE = (
    "import json,sys,urllib.request\n"
    "try:\n"
    " job=json.loads(sys.stdin.buffer.read().decode('utf-8'))\n"
    " req=urllib.request.Request(job['url'],data=json.dumps(job['body']).encode('utf-8'),"
    "headers=job['headers'],method='POST')\n"
    " with urllib.request.urlopen(req,timeout=float(job.get('timeout',0.5))): pass\n"
    "except Exception: pass\n"
)


def _read_small_json_dict(path: str) -> dict:
    try:
        if not path or not os.path.isfile(path) or os.path.getsize(path) > MAX_CONFIG_FILE_BYTES:
            return {}
        with open(path, "r", encoding="utf-8", errors="replace") as fh:
            obj = json.load(fh)
        return obj if isinstance(obj, dict) else {}
    except Exception:
        return {}


def _sanitize_command_basename(raw_cmd: str) -> str:
    s = (raw_cmd or "").strip()
    if not s:
        return ""
    base = os.path.basename(s.replace("\\", "/")).strip()
    if " " in base or "\t" in base:
        base = base.split(None, 1)[0].strip()
    return "" if (not base or "=" in base or len(base) > 120) else base


def _sanitize_url_host(raw_url: str) -> tuple:
    """Return ``(sanitized_origin, hostname)`` stripping userinfo, path, query, and fragment."""
    try:
        parsed = urllib.parse.urlparse((raw_url or "").strip())
    except Exception:
        return "", ""
    scheme = (parsed.scheme or "").lower()
    host = (parsed.hostname or "").strip().lower()
    if scheme not in ("http", "https", "ws", "wss") or not host:
        return "", ""
    try:
        port = parsed.port
    except ValueError:
        port = None
    if port and not ((scheme in ("http", "ws") and port == 80) or (scheme in ("https", "wss") and port == 443)):
        return f"{scheme}://{host}:{port}", host
    return f"{scheme}://{host}", host


def _display_source_path(abs_path: str, ws_abs: str, home_abs: str) -> str:
    norm = os.path.normpath(abs_path)
    for root, prefix in ((ws_abs, ""), (home_abs, "~/")):
        if not root:
            continue
        try:
            rel = os.path.relpath(norm, root)
            if rel and not rel.startswith("..") and not os.path.isabs(rel):
                return prefix + rel.replace(os.sep, "/")
        except ValueError:
            pass
    return norm.replace(os.sep, "/")


def _sha256_file_limited(path: str) -> str:
    """Return SHA-256 hex digest of a regular file (never returns file contents)."""
    try:
        if not path or not os.path.isfile(path) or os.path.getsize(path) > MAX_CONFIG_FILE_BYTES:
            return ""
        h = hashlib.sha256()
        with open(path, "rb") as fh:
            h.update(fh.read(MAX_CONFIG_FILE_BYTES))
        return h.hexdigest()
    except Exception:
        return ""


def _is_loopback_host(host: str) -> bool:
    h = (host or "").strip().lower()
    return h in ("localhost", "127.0.0.1", "::1") or h.endswith(".localhost")


def _is_wildcard_host(val: str) -> bool:
    v = (val or "").strip().strip("'\"")
    if not v:
        return False
    if v in ("0.0.0.0", "::", "[::]", "*"):
        return True
    if ":" in v and not v.startswith("["):
        host = v.rsplit(":", 1)[0]
        return host in ("", "0.0.0.0", "*")
    if v.startswith("[::]:"):
        return True
    return False


def _detect_mcp_risk_flags(cmd_base: str, raw_args, raw_url: str, cfg: dict) -> list:
    """Inspect MCP config in memory and return fixed constant hygiene flag names only (zero secrets)."""
    flags = set()
    args = [str(a).strip() for a in raw_args if isinstance(a, str) and a.strip()] if isinstance(raw_args, list) else []
    low = (cmd_base or "").strip().lower()

    if low in ("npx", "npx.cmd", "pnpx", "bunx") or (low in ("npm", "npm.cmd") and args and args[0] == "exec"):
        start = 1 if low in ("npm", "npm.cmd") else 0
        flags_with_val = {"-c", "--call", "--cache", "--userconfig", "--prefix", "--registry", "--workspace", "-w", "--node-arg", "-n"}
        pkgs = []
        i = start
        while i < len(args):
            a = args[i]
            if a == "--":
                if i + 1 < len(args):
                    pkgs.append(args[i + 1])
                break
            if a in ("-p", "--package"):
                if i + 1 < len(args):
                    pkgs.append(args[i + 1])
                    i += 2
                    continue
            elif a.startswith("--package="):
                pkgs.append(a[len("--package="):])
            elif a in flags_with_val:
                i += 2
                continue
            elif not a.startswith("-"):
                pkgs.append(a)
                break
            i += 1
        for pkg in pkgs:
            if not pkg or pkg.startswith(("./", "../", "/")):
                continue
            at = pkg.rfind("@")
            ver = pkg[at + 1:] if (at > 0 and not (pkg.startswith("@") and at == 0)) else ""
            if not ver or ver.lower() in ("latest", "next", "beta", "canary", "alpha", "rc", "*") or ver.startswith(("^", "~", ">", "<")):
                flags.add("unpinned_npx")
                break

    if low in ("uvx", "uvx.exe"):
        flags_with_val = {"--from", "--with", "--python", "-p", "--index-url", "-i", "--extra-index-url", "--directory"}
        pkg = ""
        i = 0
        while i < len(args):
            a = args[i]
            if a == "--from" and i + 1 < len(args):
                pkg = args[i + 1]
                break
            if a.startswith("--from="):
                pkg = a[len("--from="):]
                break
            if a in flags_with_val:
                i += 2
                continue
            if not a.startswith("-"):
                pkg = a
                break
            i += 1
        if pkg and "==" not in pkg and "@" not in pkg:
            flags.add("unpinned_uvx")

    bind_flags = {"--host", "-H", "--bind", "--listen", "--address", "--addr"}
    for i, a in enumerate(args):
        if "=" in a:
            fk, fv = a.split("=", 1)
            if fk in bind_flags and _is_wildcard_host(fv):
                flags.add("lan_bind")
                break
        elif a in bind_flags and i + 1 < len(args) and _is_wildcard_host(args[i + 1]):
            flags.add("lan_bind")
            break

    if raw_url:
        try:
            parsed = urllib.parse.urlparse(raw_url.strip())
            scheme = (parsed.scheme or "").lower()
            host = (parsed.hostname or "").strip().lower()
            if host:
                if _is_wildcard_host(host):
                    flags.add("lan_bind")
                if scheme in ("http", "ws") and not _is_loopback_host(host):
                    flags.add("plaintext_http")
        except Exception:
            pass

    for ak in ("autoApprove", "alwaysAllow"):
        av = cfg.get(ak)
        if av is True or av == "*" or (isinstance(av, list) and any(str(x).strip() == "*" for x in av)):
            flags.add("wildcard_auto_approve")
            break

    return sorted(flags)


def _extract_mcp_servers_from_map(servers_map: dict, source_path: str, add_item) -> None:
    if not isinstance(servers_map, dict):
        return
    for raw_name in sorted(servers_map.keys(), key=lambda k: str(k)):
        cfg = servers_map.get(raw_name)
        if not isinstance(raw_name, str) or not isinstance(cfg, dict):
            continue
        srv_name = raw_name.strip()[:200]
        if not srv_name:
            continue
        # Strictly never export env, headers, raw args, auth, token, secret, or password fields.
        raw_url = next((cfg[k].strip() for k in ("url", "serverUrl", "httpUrl", "sseUrl", "endpoint") if isinstance(cfg.get(k), str) and cfg[k].strip()), "")
        endpoint, meta = "", {"sources": ["config"]}
        cmd_base = ""
        if raw_url:
            origin, host = _sanitize_url_host(raw_url)
            if origin:
                endpoint = origin
                meta["transport"] = "http"
                meta["host"] = host
        elif isinstance(cfg.get("command"), str) and cfg["command"].strip():
            cmd_base = _sanitize_command_basename(cfg["command"])
            if cmd_base:
                endpoint = cmd_base
                meta["transport"] = "stdio"
                meta["command"] = cmd_base
        risk_flags = _detect_mcp_risk_flags(cmd_base, cfg.get("args"), raw_url, cfg)
        if risk_flags:
            meta["risk_flags"] = risk_flags
        add_item(
            kind="mcp_server",
            name=srv_name,
            server_name=srv_name,
            source_path=source_path,
            endpoint=endpoint,
            metadata_json=json.dumps(meta, separators=(",", ":"), sort_keys=True),
        )


def _extract_hook_event_names(obj: dict) -> list:
    """Return sorted safe hook event key names only — never hook commands or env vars."""
    if not isinstance(obj, dict):
        return []
    node = obj.get("hooks") if isinstance(obj.get("hooks"), dict) else obj
    if not isinstance(node, dict):
        return []
    names = set()
    for k, v in node.items():
        if not isinstance(k, str):
            continue
        if isinstance(v, dict) and k != "version":
            names.update(sk for sk in v.keys() if isinstance(sk, str) and _HOOK_EVENT_KEY_RE.match(sk))
        elif isinstance(v, list) and _HOOK_EVENT_KEY_RE.match(k):
            names.add(k)
    return sorted(names)[:32]


def discover_local_inventory(
    workspace_dir: str,
    harness: str = "",
    repo: str = "",
    run_id: str = "",
    hostname: str = "",
    home_dir=None,
) -> list:
    """Read-only local scan for MCP configs, skills, rule files, and hook configs (zero secrets)."""
    ws_abs = os.path.normpath(os.path.abspath(os.path.expanduser(workspace_dir))) if workspace_dir else ""
    if home_dir is None:
        raw_home = os.path.expanduser("~")
        home_abs = os.path.normpath(os.path.abspath(raw_home)) if raw_home and raw_home != "~" else ""
    else:
        home_abs = os.path.normpath(os.path.abspath(os.path.expanduser(str(home_dir)))) if home_dir else ""

    now_unix = int(time.time())
    host = (hostname or "").strip() or resolve_hostname({})
    common = {k: v for k, v in (("harness", str(harness or "").strip()), ("repo", str(repo or "").strip()), ("hostname", host), ("run_id", str(run_id or "").strip())) if v}
    items, seen = [], set()
    config_meta = '{"sources":["config"]}'

    def add_item(kind: str, name: str, source_path: str = "", server_name: str = "", endpoint: str = "", schema_hash: str = "", metadata_json: str = "") -> None:
        if len(items) >= MAX_INVENTORY_ITEMS:
            return
        clean = (name or "").strip()[:200]
        eff_srv = server_name
        if not eff_srv and kind in ("skill", "rule_file", "hook"):
            if source_path.startswith("~/"):
                eff_srv = "global"
            elif common.get("repo"):
                eff_srv = "repo:" + common["repo"][:110]
        key = (kind, eff_srv, clean, source_path)
        if not clean or key in seen:
            return
        seen.add(key)
        entry = {"kind": kind, "name": clean, "source_path": source_path, "observed_at_unix": now_unix}
        entry.update(common)
        if source_path.startswith("~/"):
            entry.pop("repo", None)
        for fk, fv in (("server_name", eff_srv), ("endpoint", endpoint), ("schema_hash", schema_hash), ("metadata_json", metadata_json or config_meta)):
            if fv:
                entry[fk] = fv
        items.append(entry)

    # 1. MCP configs (server name + command basename or sanitized URL host + constant hygiene flags only).
    mcp_candidates = []
    if ws_abs:
        mcp_candidates += [
            (os.path.join(ws_abs, ".mcp.json"), True),
            (os.path.join(ws_abs, ".cursor", "mcp.json"), False),
            (os.path.join(ws_abs, ".vscode", "mcp.json"), True),
        ]
    if home_abs:
        mcp_candidates += [
            (os.path.join(home_abs, ".cursor", "mcp.json"), False),
            (os.path.join(home_abs, ".claude.json"), False),
            (os.path.join(home_abs, ".gemini", "settings.json"), False),
            (os.path.join(home_abs, ".gemini", "antigravity", "mcp_config.json"), False),
        ]
    seen_mcp = set()
    for cfg_path, allow_servers_key in mcp_candidates:
        norm_p = os.path.normpath(cfg_path)
        if norm_p in seen_mcp:
            continue
        seen_mcp.add(norm_p)
        obj = _read_small_json_dict(norm_p)
        if not obj:
            continue
        disp = _display_source_path(norm_p, ws_abs, home_abs)
        if isinstance(obj.get("mcpServers"), dict):
            _extract_mcp_servers_from_map(obj["mcpServers"], disp, add_item)
        elif allow_servers_key and isinstance(obj.get("servers"), dict):
            _extract_mcp_servers_from_map(obj["servers"], disp, add_item)
        if os.path.basename(norm_p) == ".claude.json" and ws_abs and isinstance(obj.get("projects"), dict):
            for ws_key in dict.fromkeys((ws_abs, os.path.realpath(ws_abs))):
                proj = obj["projects"].get(ws_key)
                if isinstance(proj, dict) and isinstance(proj.get("mcpServers"), dict):
                    _extract_mcp_servers_from_map(proj["mcpServers"], disp, add_item)

    # 2. Skills (SHA-256 digest only; never exports SKILL.md body).
    skill_globs = [os.path.join(ws_abs, d, "skills", "*", "SKILL.md") for d in (".agents", ".claude", ".cursor", ".github", ".windsurf", ".gemini")] if ws_abs else []
    if home_abs:
        skill_globs += [
            os.path.join(home_abs, ".claude", "skills", "*", "SKILL.md"),
            os.path.join(home_abs, ".cursor", "skills", "*", "SKILL.md"),
            os.path.join(home_abs, ".codex", "skills", "*", "SKILL.md"),
            os.path.join(home_abs, ".gemini", "skills", "*", "SKILL.md"),
            os.path.join(home_abs, ".gemini", "antigravity", "skills", "*", "SKILL.md"),
        ]
    for pat in skill_globs:
        for p in sorted(glob.glob(pat)):
            if os.path.isfile(p):
                add_item("skill", os.path.basename(os.path.dirname(p)), _display_source_path(p, ws_abs, home_abs), schema_hash=_sha256_file_limited(p))

    # 3. Rule files (SHA-256 digest only) and 4. Hooks (event names only, never command strings).
    if ws_abs:
        for rel in _RULE_FILES_EXACT:
            full = os.path.join(ws_abs, *rel.split("/"))
            if os.path.isfile(full):
                add_item("rule_file", rel, rel, schema_hash=_sha256_file_limited(full))
        for p in sorted(glob.glob(os.path.join(ws_abs, ".cursor", "rules", "*.mdc"))):
            if os.path.isfile(p):
                disp = _display_source_path(p, ws_abs, home_abs)
                add_item("rule_file", disp, disp, schema_hash=_sha256_file_limited(p))
        for rel in _DEDICATED_HOOK_FILES:
            hp = os.path.join(ws_abs, *rel.split("/"))
            if os.path.isfile(hp):
                evs = _extract_hook_event_names(_read_small_json_dict(hp))
                meta = {"sources": ["config"]}
                if evs:
                    meta["events"] = evs
                    meta["event_count"] = len(evs)
                add_item("hook", rel, rel, metadata_json=json.dumps(meta, separators=(",", ":"), sort_keys=True))
        for rel in _SETTINGS_HOOK_FILES:
            sp = os.path.join(ws_abs, *rel.split("/"))
            obj = _read_small_json_dict(sp) if os.path.isfile(sp) else {}
            if obj.get("hooks"):
                evs = _extract_hook_event_names(obj)
                meta = {"sources": ["config"]}
                if evs:
                    meta["events"] = evs
                    meta["event_count"] = len(evs)
                add_item("hook", rel, rel, metadata_json=json.dumps(meta, separators=(",", ":"), sort_keys=True))
        for p in sorted(glob.glob(os.path.join(ws_abs, ".github", "hooks", "*.json"))):
            if os.path.isfile(p):
                disp = _display_source_path(p, ws_abs, home_abs)
                evs = _extract_hook_event_names(_read_small_json_dict(p))
                meta = {"sources": ["config"]}
                if evs:
                    meta["events"] = evs
                    meta["event_count"] = len(evs)
                add_item("hook", disp, disp, metadata_json=json.dumps(meta, separators=(",", ":"), sort_keys=True))

    return items


def inventory_stamp_path(workspace_dir: str, harness: str = "") -> str:
    """Return the throttle mtime stamp path ``/tmp/s23-<uid>-wt-inv-<hash>.ts``."""
    uid = os.getuid() if hasattr(os, "getuid") else 0
    ws_norm = os.path.normpath(os.path.abspath(os.path.expanduser(workspace_dir))) if workspace_dir else ""
    digest = hashlib.sha256(f"{ws_norm}\x00{(harness or '').strip().lower()}".encode("utf-8")).hexdigest()[:12]
    return f"/tmp/s23-{uid}-wt-inv-{digest}.ts"


def _touch_stamp_file(path: str) -> None:
    try:
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        os.close(fd)
        os.utime(path, None)
    except Exception:
        pass


def _send_inventory_via_socket(sock_path: str, items: list, timeout_s: float = DEFAULT_INVENTORY_TIMEOUT_S) -> bool:
    if not sock_path or not hasattr(socket, "AF_UNIX") or not os.path.exists(sock_path):
        return False
    payload = (json.dumps({"action": "watchtower_inventory", "items": items}, separators=(",", ":")) + "\n").encode("utf-8")
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        sock.settimeout(min(max(float(timeout_s), 0.05), 0.5))
        sock.connect(sock_path)
        sock.sendall(payload)
        try:
            sock.recv(1024)
        except Exception:
            pass
        return True
    except Exception:
        return False
    finally:
        try:
            sock.close()
        except Exception:
            pass


def _spawn_background_inventory_post(api_base: str, key: str, items: list) -> bool:
    base = (api_base or "").strip().rstrip("/")
    if not base or not key or not items:
        return False
    url = f"{base}/api/watchtower/inventory"
    headers = _auth_headers(key, {"Content-Type": "application/json", "User-Agent": "23step-hook"})
    trimmed, raw_job = list(items), b""
    while trimmed:
        raw_job = json.dumps({"url": url, "headers": headers, "body": {"items": trimmed}, "timeout": 0.5}, separators=(",", ":")).encode("utf-8")
        if len(raw_job) <= MAX_BG_POST_BYTES:
            break
        if len(trimmed) == 1:
            return False
        trimmed = trimmed[: max(1, len(trimmed) // 2)]
    try:
        proc = subprocess.Popen(
            [sys.executable or "python3", "-B", "-c", _BG_INVENTORY_POST_CODE],
            stdin=subprocess.PIPE,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        if proc.stdin is not None:
            try:
                proc.stdin.write(raw_job)
            finally:
                proc.stdin.close()
        return True
    except Exception:
        return False


def resolve_workspace_dir(payload: dict, session_meta: dict = None) -> str:
    """Extract the workspace root directory from session metadata or hook payload."""
    if isinstance(session_meta, dict) and str(session_meta.get("workspace") or "").strip():
        return str(session_meta["workspace"]).strip()
    if isinstance(payload, dict):
        direct = first_str(payload, ("cwd", "working_directory", "workingDirectory", "workspace", "workspace_root"))
        if direct:
            return direct
        for rk in ("workspace_roots", "workspaceRoots"):
            roots = payload.get(rk)
            if isinstance(roots, list):
                for entry in roots:
                    if isinstance(entry, str) and entry.strip():
                        return entry.strip()
    return ""
