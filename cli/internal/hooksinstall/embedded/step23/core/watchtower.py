"""Watchtower passive local inventory discovery and inline pre/post-execution policy gating.

Stdlib-only, zero third-party dependencies, and fail-open by default unless
`STEP23_WATCHTOWER_FAIL_CLOSED=1` or an active cached `<stateDir>/watchtower-config.json`
sets `fail_closed: true`.
"""

import glob
import hashlib
import json
import os
import re
import socket
import subprocess
import sys
import time
from typing import NamedTuple
import urllib.parse

from step23.core.auth import _auth_headers
from step23.core.posttool import extract_post_tool_result_str, extract_tool_info
from step23.core.state import daemon_state_dir, read_json_file
from step23.core.utils import first_str, parse_tool_args_dict, resolve_hostname, stringify

DEFAULT_EVAL_TIMEOUT_S = 125.0
DEFAULT_NOWAIT_TIMEOUT_S = 0.5
DEFAULT_INVENTORY_TIMEOUT_S = 0.45
DEFAULT_INVENTORY_INTERVAL_S = 600.0
MAX_EVAL_TEXT_CHARS = 65536
MAX_EVAL_TARGET_CHARS = 512
MAX_SOCKET_READ_BYTES = 1024 * 1024
MAX_CONFIG_FILE_BYTES = 2 * 1024 * 1024
MAX_INVENTORY_ITEMS = 250
MAX_BG_POST_BYTES = 48 * 1024

_EVAL_INPUT_KEYS = (
    "session_id", "run_id", "event_type", "tool_name", "server_name",
    "text", "target", "harness", "repo", "hostname",
)
_PROMPT_EVENTS = frozenset(("userpromptsubmit", "beforesubmitprompt", "beforeagent", "userpromptsubmitted", "taskstart"))
_THOUGHT_EVENTS = frozenset(("afteragentthought", "thought"))
_PRE_TOOL_EVENTS = frozenset(("pretooluse", "beforetool"))
_POST_TOOL_EVENTS = frozenset(("posttooluse", "aftertool", "posttoolusefailure"))

_SHELL_TOOL_RE = re.compile(r"^(?:bash|run_command|execute_command|terminal|shell|run_terminal_cmd)$", re.IGNORECASE)
_FILE_READ_TOOL_RE = re.compile(r"^(?:read|read_file|view_file|cat)$", re.IGNORECASE)
_FILE_EDIT_TOOL_RE = re.compile(
    r"^(?:write|edit|multiedit|write_file|edit_file|replace_file_content|multi_replace_file_content|write_to_file)$",
    re.IGNORECASE,
)
_MCP_PREFIX_RE = re.compile(r"^mcp__([a-zA-Z0-9._-]+)__([a-zA-Z0-9._:-]+)$")
_MCP_BARE_PREFIX_RE = re.compile(r"^mcp__([a-zA-Z0-9._-]+)$")
_HOOK_EVENT_KEY_RE = re.compile(r"^[A-Za-z0-9_.-]{1,64}$")

_SERVER_KEYS = ("ServerName", "server_name", "serverName", "mcp_server", "mcpServer", "server")
_FILE_TARGET_KEYS = ("file_path", "filePath", "TargetFile", "target_file", "AbsolutePath", "absolute_path", "Path", "path")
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


class WatchtowerClassification(NamedTuple):
    """Canonical Watchtower event classification result."""

    event_type: str
    server_name: str
    wait: bool


def _env_flag_true(name: str) -> bool:
    return os.environ.get(name, "").strip().lower() in ("1", "true", "yes")


def is_watchtower_disabled() -> bool:
    return _env_flag_true("STEP23_WATCHTOWER_DISABLED")


def watchtower_socket_path(state_dir: str) -> str:
    """Resolve the daemon Unix socket path matching core/feedback.py and agent.SocketPath."""
    if not state_dir:
        return ""
    sock_path = os.path.join(state_dir, "23step.sock")
    if len(sock_path.encode("utf-8")) > 100 and not os.path.exists(sock_path):
        uid = os.getuid() if hasattr(os, "getuid") else 0
        sh = hashlib.sha256(os.path.normpath(state_dir).encode("utf-8")).hexdigest()[:12]
        sock_path = f"/tmp/s23-{uid}-{sh}.sock"
    return sock_path


def _read_cached_watchtower_config(state_dir: str) -> dict:
    if not state_dir:
        return {}
    cfg_path = os.path.join(state_dir, "watchtower-config.json")
    return read_json_file(cfg_path) if os.path.isfile(cfg_path) else {}


def _cached_config_is_off(cfg: dict) -> bool:
    if not isinstance(cfg, dict) or not cfg:
        return True
    if str(cfg.get("policy_preset") or "").strip().lower() == "off":
        return True
    if str(cfg.get("mode") or "").strip().lower() == "off":
        return True
    for key in ("policy", "policy_json"):
        nested = cfg.get(key)
        if isinstance(nested, dict) and str(nested.get("mode") or "").strip().lower() == "off":
            return True
    return False


def _cached_config_fail_closed(cfg: dict) -> bool:
    if not isinstance(cfg, dict) or _cached_config_is_off(cfg):
        return False
    if cfg.get("fail_closed") is True:
        return True
    return any(isinstance(cfg.get(k), dict) and cfg[k].get("fail_closed") is True for k in ("policy", "policy_json"))


def _should_fail_closed(cached_cfg: dict = None) -> bool:
    return _env_flag_true("STEP23_WATCHTOWER_FAIL_CLOSED") or _cached_config_fail_closed(cached_cfg or {})


def _fail_closed_response(reason: str) -> dict:
    msg = (reason or "Watchtower daemon unavailable (fail-closed policy active)").strip()
    return {
        "ok": False,
        "decision": "deny",
        "status": "fail_closed",
        "match": {
            "matched": True,
            "action": "deny",
            "rule_id": "watchtower-fail-closed",
            "rule_name": "Watchtower Fail-Closed",
            "message": msg,
        },
        "message": msg,
    }


def has_active_watchtower_gate(state_dir: str) -> bool:
    """Fast stat-only check for whether synchronous pre-execution gating is needed."""
    if is_watchtower_disabled():
        return False
    if _env_flag_true("STEP23_WATCHTOWER_FAIL_CLOSED"):
        return True
    if state_dir and hasattr(socket, "AF_UNIX"):
        sock_path = watchtower_socket_path(state_dir)
        if sock_path and os.path.exists(sock_path):
            return True
        if _cached_config_fail_closed(_read_cached_watchtower_config(state_dir)):
            return True
    return False


def _strip_default_api_prefix(tool_name: str) -> str:
    tn = (tool_name or "").strip()
    return tn[12:].strip() if tn.lower().startswith("default_api:") else tn


def _extract_server_name_from_payload(payload: dict) -> str:
    if not isinstance(payload, dict):
        return ""
    direct = first_str(payload, _SERVER_KEYS)
    if direct:
        return direct
    for key in ("toolCall", "tool_call"):
        tc = payload.get(key)
        if isinstance(tc, dict):
            val = first_str(tc, _SERVER_KEYS)
            if val:
                return val
    _, _, args_str = extract_tool_info(payload)
    args_dict = parse_tool_args_dict(payload, args_str)
    return first_str(args_dict, _SERVER_KEYS) if args_dict else ""


def parse_mcp_tool_info(tool_name: str, payload: dict = None) -> tuple:
    """Parse MCP tool naming conventions across harnesses -> ``(server_name, inner_tool, is_mcp)``."""
    tn = _strip_default_api_prefix(tool_name)
    if not tn:
        return "", "", False
    m = _MCP_PREFIX_RE.match(tn)
    if m:
        return m.group(1), m.group(2), True
    m_bare = _MCP_BARE_PREFIX_RE.match(tn)
    if m_bare:
        return m_bare.group(1), tn, True
    tn_low = tn.lower()
    if tn_low in ("call_mcp_tool", "mcp_call"):
        pl = payload if isinstance(payload, dict) else {}
        srv = _extract_server_name_from_payload(pl)
        _, _, args_str = extract_tool_info(pl) if pl else ("", "", "")
        args_dict = parse_tool_args_dict(pl, args_str) if pl else {}
        inner = (
            first_str(args_dict, ("ToolName", "tool_name", "toolName", "mcp_tool", "mcpTool", "tool"))
            or first_str(pl, ("mcp_tool", "mcpTool"))
        )
        return srv, inner or tn, True
    if tn_low.startswith("mcp."):
        rest = tn[4:]
        if "." in rest:
            srv, inner = rest.split(".", 1)
            if srv and inner:
                return srv, inner, True
        return rest, tn, True
    if ":" in tn and "://" not in tn:
        srv, inner = tn.split(":", 1)
        if srv and inner:
            return srv, inner, True
    return "", tn, False


def classify_watchtower_event(canon_event: str, tool_name: str = "", payload: dict = None) -> WatchtowerClassification:
    """Classify a hook lifecycle event into ``WatchtowerClassification(event_type, server_name, wait)``."""
    ev = (canon_event or "").strip().lower()
    pl = payload if isinstance(payload, dict) else {}
    tn = (tool_name or "").strip()
    if not tn and pl:
        tn, _, _ = extract_tool_info(pl)
    clean_tn = _strip_default_api_prefix(tn)

    if ev in _PROMPT_EVENTS:
        return WatchtowerClassification("prompts", "", True)
    if ev in _THOUGHT_EVENTS:
        return WatchtowerClassification("thoughts", "", False)
    if ev == "beforeshellexecution":
        return WatchtowerClassification("shell_commands", "", True)
    if ev == "beforemcpexecution":
        srv = parse_mcp_tool_info(clean_tn, pl)[0] or _extract_server_name_from_payload(pl)
        return WatchtowerClassification("mcp_calls", srv, True)
    if ev == "beforereadfile":
        return WatchtowerClassification("file_reads", "", True)
    if ev == "beforefileedit":
        return WatchtowerClassification("file_edits", "", True)
    if ev == "afterfileedit":
        return WatchtowerClassification("file_edits", "", False)
    if ev == "aftermcpexecution":
        srv = parse_mcp_tool_info(clean_tn, pl)[0] or _extract_server_name_from_payload(pl)
        return WatchtowerClassification("mcp_results", srv, False)
    if ev in ("aftershellexecution", "afterreadfile"):
        return WatchtowerClassification("tool_results", "", False)
    if ev in _POST_TOOL_EVENTS:
        srv, _, is_mcp = parse_mcp_tool_info(clean_tn, pl)
        return WatchtowerClassification("mcp_results" if is_mcp else "tool_results", srv if is_mcp else "", False)
    if ev in _PRE_TOOL_EVENTS or (not ev and clean_tn):
        srv, _, is_mcp = parse_mcp_tool_info(clean_tn, pl)
        if is_mcp:
            return WatchtowerClassification("mcp_calls", srv, True)
        if clean_tn and _SHELL_TOOL_RE.match(clean_tn):
            return WatchtowerClassification("shell_commands", "", True)
        if clean_tn and _FILE_READ_TOOL_RE.match(clean_tn):
            return WatchtowerClassification("file_reads", "", True)
        if clean_tn and _FILE_EDIT_TOOL_RE.match(clean_tn):
            return WatchtowerClassification("file_edits", "", True)
        return WatchtowerClassification("tool_calls", "", True)
    return WatchtowerClassification("", "", False)


def build_watchtower_eval_input(
    event_name: str,
    payload: dict,
    harness: str = "",
    session_id: str = "",
    run_id: str = "",
    repo: str = "",
    hostname: str = "",
    initial_steps: list = None,
    prompt_text: str = "",
) -> tuple:
    """Build ``(eval_input_dict, should_wait)`` for a hook event, or ``(None, False)`` to skip."""
    pl = payload if isinstance(payload, dict) else {}
    tool_name, _, tool_args = extract_tool_info(pl)
    classified = classify_watchtower_event(event_name, tool_name, pl)
    if not classified.event_type:
        return None, False

    ev_type, server_name = classified.event_type, classified.server_name
    clean_tn = _strip_default_api_prefix(tool_name)
    args_dict = parse_tool_args_dict(pl, tool_args)
    text, target = "", ""

    if ev_type == "prompts":
        text = (prompt_text or "").strip() or first_str(
            pl, ("prompt", "user_prompt", "userPrompt", "lastUserInput", "last_user_input", "input", "task")
        )
        if not text:
            return None, False
    elif ev_type == "thoughts":
        text = first_str(pl, ("thought", "thinking", "text", "output"))
        if not text:
            return None, False
    elif ev_type == "shell_commands":
        cmd = first_str(args_dict, ("command", "CommandLine", "command_line", "cmd", "script")) or first_str(
            pl, ("command", "CommandLine", "command_line", "cmd", "script")
        )
        text = cmd or tool_args
        target = cmd[:MAX_EVAL_TARGET_CHARS] if cmd else (first_str(args_dict, ("cwd", "Cwd")) or first_str(pl, ("cwd",)))
    elif ev_type in ("file_reads", "file_edits"):
        fp = first_str(args_dict, _FILE_TARGET_KEYS) or first_str(pl, _FILE_TARGET_KEYS)
        target = fp
        text = f"{fp}\n{tool_args}" if (tool_args and fp and fp not in tool_args) else (tool_args or fp)
    elif ev_type == "mcp_calls":
        target = f"{server_name}/{clean_tn}" if (server_name and clean_tn) else (server_name or clean_tn)
        text = tool_args or target
    elif ev_type == "tool_calls":
        target = first_str(args_dict, ("url", "Url", "uri", "query", "file_path", "path", "Path", "command")) or clean_tn
        text = tool_args or target
    elif ev_type in ("mcp_results", "tool_results"):
        text = extract_post_tool_result_str(pl, initial_steps or [])
        if not text:
            for extra_k in ("result_json", "resultJson", "stdout", "stderr", "response"):
                if pl.get(extra_k) is not None:
                    text = stringify(pl.get(extra_k))
                    if text:
                        break
        target = f"{server_name}/{clean_tn}" if (ev_type == "mcp_results" and server_name and clean_tn) else (clean_tn or server_name)

    return (
        {
            "session_id": str(session_id or "").strip(),
            "run_id": str(run_id or "").strip(),
            "event_type": ev_type,
            "tool_name": clean_tn,
            "server_name": server_name,
            "text": text[:MAX_EVAL_TEXT_CHARS],
            "target": target[:MAX_EVAL_TARGET_CHARS],
            "harness": str(harness or "").strip(),
            "repo": str(repo or "").strip(),
            "hostname": (hostname or "").strip() or resolve_hostname(pl),
        },
        classified.wait,
    )


def _normalize_eval_response(parsed, cached_cfg: dict = None) -> dict:
    if not isinstance(parsed, dict):
        return _fail_closed_response("Invalid Watchtower daemon response") if _should_fail_closed(cached_cfg) else {"decision": "allow"}
    if parsed.get("ok") is False:
        if _should_fail_closed(cached_cfg):
            return _fail_closed_response(str(parsed.get("error") or parsed.get("message") or "Watchtower evaluation failed"))
        return {"decision": "allow"}
    out = dict(parsed)
    decision = str(out.get("decision") or "").strip().lower()
    status = str(out.get("status") or "").strip().lower()
    if status in ("approved", "approved_downvoted") and decision != "deny":
        decision = "allow"
    elif decision not in ("allow", "deny", "alert"):
        decision = "deny" if status == "denied" else ("alert" if status == "alert" else "allow")
    out["decision"] = decision
    return out


def eval_watchtower_event(
    input_dict: dict,
    wait: bool = True,
    create_alert: bool = True,
    timeout_s: float = DEFAULT_EVAL_TIMEOUT_S,
    state_dir: str = "",
    socket_path: str = "",
) -> dict:
    """Evaluate one Watchtower policy event against the local 23step daemon Unix socket."""
    if is_watchtower_disabled():
        return {"decision": "allow"}

    src = input_dict if isinstance(input_dict, dict) else {}
    eff_state_dir = (state_dir or str(src.get("state_dir") or "")).strip()
    if not eff_state_dir and src.get("session_id"):
        eff_state_dir = daemon_state_dir(str(src["session_id"]))

    if not hasattr(socket, "AF_UNIX"):
        return _fail_closed_response("Unix sockets unavailable") if _should_fail_closed(_read_cached_watchtower_config(eff_state_dir)) else {"decision": "allow"}

    sock_path = (socket_path or "").strip() or watchtower_socket_path(eff_state_dir)
    if not sock_path or not os.path.exists(sock_path):
        if _env_flag_true("STEP23_WATCHTOWER_FAIL_CLOSED"):
            return _fail_closed_response("Watchtower daemon socket is not running")
        cached_cfg = _read_cached_watchtower_config(eff_state_dir)
        if _cached_config_fail_closed(cached_cfg):
            return _fail_closed_response("Watchtower daemon socket is not running")
        return {"decision": "allow"}

    wire_input = {}
    for k in _EVAL_INPUT_KEYS:
        sval = "" if src.get(k) is None else str(src.get(k))
        if k == "text":
            sval = sval[:MAX_EVAL_TEXT_CHARS]
        elif k == "target":
            sval = sval[:MAX_EVAL_TARGET_CHARS]
        wire_input[k] = sval

    req_line = (
        json.dumps(
            {"action": "watchtower_eval", "input": wire_input, "wait": bool(wait), "create_alert": bool(create_alert)},
            separators=(",", ":"),
        )
        + "\n"
    ).encode("utf-8")

    try:
        eff_timeout = float(timeout_s)
    except (TypeError, ValueError):
        eff_timeout = DEFAULT_EVAL_TIMEOUT_S
    eff_timeout = max(eff_timeout, 0.05) if wait else min(max(eff_timeout, 0.05), DEFAULT_NOWAIT_TIMEOUT_S)

    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        sock.settimeout(eff_timeout)
        sock.connect(sock_path)
        sock.sendall(req_line)
        chunks, total = [], 0
        while total < MAX_SOCKET_READ_BYTES:
            data = sock.recv(16384)
            if not data:
                break
            chunks.append(data)
            total += len(data)
            if b"\n" in data:
                break
        raw = b"".join(chunks).decode("utf-8", errors="replace").strip()
        if not raw:
            return _fail_closed_response("Empty response from Watchtower daemon") if _should_fail_closed(_read_cached_watchtower_config(eff_state_dir)) else {"decision": "allow"}
        parsed = json.loads(raw.splitlines()[0])
        need_cfg = not isinstance(parsed, dict) or parsed.get("ok") is False
        return _normalize_eval_response(parsed, cached_cfg=_read_cached_watchtower_config(eff_state_dir) if need_cfg else None)
    except Exception as exc:
        if _should_fail_closed(_read_cached_watchtower_config(eff_state_dir)):
            return _fail_closed_response(f"Watchtower daemon check failed ({type(exc).__name__})")
        return {"decision": "allow"}
    finally:
        try:
            sock.close()
        except Exception:
            pass


def format_watchtower_deny_reason(result: dict) -> str:
    """Format a user- and agent-facing Watchtower block reason."""
    if not isinstance(result, dict):
        return "[23step Watchtower] Blocked by security policy."
    match = result.get("match") if isinstance(result.get("match"), dict) else {}
    rule_name = str(match.get("rule_name") or result.get("rule_name") or "").strip()
    rule_id = str(match.get("rule_id") or result.get("rule_id") or "").strip()
    message = str(result.get("message") or match.get("message") or "").strip()
    step_url = str(result.get("step_url") or match.get("step_url") or "").strip()

    if rule_name and rule_id:
        head = f"[23step Watchtower] Blocked by {rule_name} ({rule_id})"
    elif rule_name or rule_id:
        head = f"[23step Watchtower] Blocked by {rule_name or rule_id}"
    else:
        head = "[23step Watchtower] Blocked by security policy"
    body = f"{head}: {message}" if message else f"{head}."
    return f"{body} ({step_url})" if step_url else body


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
        # Strictly ignore env, headers, args, auth, token, secret, and password fields.
        raw_url = next((cfg[k].strip() for k in ("url", "serverUrl", "httpUrl", "sseUrl", "endpoint") if isinstance(cfg.get(k), str) and cfg[k].strip()), "")
        endpoint, meta = "", {}
        if raw_url:
            origin, host = _sanitize_url_host(raw_url)
            if origin:
                endpoint, meta = origin, {"transport": "http", "host": host}
        elif isinstance(cfg.get("command"), str) and cfg["command"].strip():
            cmd_base = _sanitize_command_basename(cfg["command"])
            if cmd_base:
                endpoint, meta = cmd_base, {"transport": "stdio", "command": cmd_base}
        add_item(
            kind="mcp_server",
            name=srv_name,
            server_name=srv_name,
            source_path=source_path,
            endpoint=endpoint,
            metadata_json=json.dumps(meta, separators=(",", ":"), sort_keys=True) if meta else "",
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

    def add_item(kind: str, name: str, source_path: str = "", server_name: str = "", endpoint: str = "", metadata_json: str = "") -> None:
        if len(items) >= MAX_INVENTORY_ITEMS:
            return
        clean = (name or "").strip()[:200]
        key = (kind, server_name, clean, source_path)
        if not clean or key in seen:
            return
        seen.add(key)
        entry = {"kind": kind, "name": clean, "source_path": source_path, "observed_at_unix": now_unix}
        entry.update(common)
        for fk, fv in (("server_name", server_name), ("endpoint", endpoint), ("metadata_json", metadata_json)):
            if fv:
                entry[fk] = fv
        items.append(entry)

    # 1. MCP configs (server name + command basename or sanitized URL host only).
    mcp_candidates = []
    if ws_abs:
        mcp_candidates += [(os.path.join(ws_abs, ".mcp.json"), True), (os.path.join(ws_abs, ".cursor", "mcp.json"), False)]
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

    # 2. Skills (stat only; never read SKILL.md body).
    skill_globs = [os.path.join(ws_abs, d, "skills", "*", "SKILL.md") for d in (".agents", ".claude", ".cursor")] if ws_abs else []
    if home_abs:
        skill_globs.append(os.path.join(home_abs, ".claude", "skills", "*", "SKILL.md"))
    for pat in skill_globs:
        for p in sorted(glob.glob(pat)):
            if os.path.isfile(p):
                add_item("skill", os.path.basename(os.path.dirname(p)), _display_source_path(p, ws_abs, home_abs))

    # 3. Rule files (stat only) and 4. Hooks (event names only, never command strings).
    if ws_abs:
        for rel in _RULE_FILES_EXACT:
            if os.path.isfile(os.path.join(ws_abs, *rel.split("/"))):
                add_item("rule_file", rel, rel)
        for p in sorted(glob.glob(os.path.join(ws_abs, ".cursor", "rules", "*.mdc"))):
            if os.path.isfile(p):
                disp = _display_source_path(p, ws_abs, home_abs)
                add_item("rule_file", disp, disp)
        for rel in _DEDICATED_HOOK_FILES:
            hp = os.path.join(ws_abs, *rel.split("/"))
            if os.path.isfile(hp):
                evs = _extract_hook_event_names(_read_small_json_dict(hp))
                add_item("hook", rel, rel, metadata_json=json.dumps({"events": evs}, separators=(",", ":")) if evs else "")
        for rel in _SETTINGS_HOOK_FILES:
            sp = os.path.join(ws_abs, *rel.split("/"))
            obj = _read_small_json_dict(sp) if os.path.isfile(sp) else {}
            if obj.get("hooks"):
                evs = _extract_hook_event_names(obj)
                add_item("hook", rel, rel, metadata_json=json.dumps({"events": evs}, separators=(",", ":")) if evs else "")
        for p in sorted(glob.glob(os.path.join(ws_abs, ".github", "hooks", "*.json"))):
            if os.path.isfile(p):
                disp = _display_source_path(p, ws_abs, home_abs)
                evs = _extract_hook_event_names(_read_small_json_dict(p))
                add_item("hook", disp, disp, metadata_json=json.dumps({"events": evs}, separators=(",", ":")) if evs else "")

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


def discover_and_report_inventory(
    workspace_dir: str,
    harness: str = "",
    repo: str = "",
    run_id: str = "",
    api_base: str = "",
    key: str = "",
    state_dir: str = "",
    hostname: str = "",
    home_dir=None,
    interval_s: float = DEFAULT_INVENTORY_INTERVAL_S,
    socket_path: str = "",
) -> bool:
    """Throttled (default once per 10 min) passive inventory scan and best-effort report."""
    if is_watchtower_disabled():
        return False
    stamp_path = inventory_stamp_path(workspace_dir, harness)
    if interval_s > 0:
        try:
            age = time.time() - os.stat(stamp_path).st_mtime
            if 0 <= age < interval_s:
                return False
        except OSError:
            pass
    _touch_stamp_file(stamp_path)
    items = discover_local_inventory(workspace_dir, harness=harness, repo=repo, run_id=run_id, hostname=hostname, home_dir=home_dir)
    if not items:
        return False
    eff_sock = (socket_path or "").strip() or (watchtower_socket_path(state_dir) if state_dir else "")
    if eff_sock and _send_inventory_via_socket(eff_sock, items):
        return True
    return _spawn_background_inventory_post(api_base, key, items) if (api_base and key) else False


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
