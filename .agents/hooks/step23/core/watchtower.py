"""Watchtower passive local inventory discovery and inline pre/post-execution policy gating.

Stdlib-only, zero third-party dependencies, and fail-open by default unless
`STEP23_WATCHTOWER_FAIL_CLOSED=1` or an active cached `<stateDir>/watchtower-config.json`
sets `fail_closed: true`.
"""

import hashlib
import json
import os
import re
import socket
import time
from typing import NamedTuple

from step23.core.auth import _auth_headers, is_loopback_url
from step23.core.posttool import extract_post_tool_result_str, extract_tool_info
from step23.core.state import daemon_state_dir, read_json_file
from step23.core.utils import first_str, parse_tool_args_dict, resolve_hostname, stringify
from step23.core.watchtower_inventory import (
    DEFAULT_INVENTORY_INTERVAL_S,
    DEFAULT_INVENTORY_TIMEOUT_S,
    MAX_BG_POST_BYTES,
    MAX_CONFIG_FILE_BYTES,
    MAX_INVENTORY_ITEMS,
    _send_inventory_via_socket,
    _spawn_background_inventory_post,
    _touch_stamp_file,
    discover_local_inventory,
    inventory_stamp_path,
    resolve_workspace_dir,
)

DEFAULT_EVAL_TIMEOUT_S = 125.0
DEFAULT_NOWAIT_TIMEOUT_S = 0.5
DEFAULT_REMOTE_OFF_TTL_S = 30.0
DEFAULT_UNSUPPORTED_TTL_S = 60.0
MAX_EVAL_TEXT_CHARS = 65536
MAX_EVAL_TARGET_CHARS = 512
MAX_SOCKET_READ_BYTES = 1024 * 1024

_EVAL_INPUT_KEYS = (
    "session_id", "run_id", "event_type", "tool_name", "server_name",
    "text", "target", "harness", "repo", "hostname",
)
_PROMPT_EVENTS = frozenset(("userpromptsubmit", "beforesubmitprompt", "beforeagent", "userpromptsubmitted", "taskstart"))
_THOUGHT_EVENTS = frozenset(("afteragentthought", "thought"))
_PRE_TOOL_EVENTS = frozenset(("pretooluse", "beforetool"))
_POST_TOOL_EVENTS = frozenset(("posttooluse", "aftertool", "posttoolusefailure"))

_SHELL_TOOL_RE = re.compile(
    r"^(?:bash|run_command|run_shell_command|shell_command|execute_command|exec_command|terminal|shell|local_shell|run_terminal_cmd|run_in_terminal)$",
    re.IGNORECASE,
)
_FILE_READ_TOOL_RE = re.compile(r"^(?:read|read_file|read_many_files|view_file|cat)$", re.IGNORECASE)
_FILE_EDIT_TOOL_RE = re.compile(
    r"^(?:write|edit|multiedit|replace|apply_patch|write_file|edit_file|replace_file_content|multi_replace_file_content|write_to_file)$",
    re.IGNORECASE,
)
_MCP_PREFIX_RE = re.compile(r"^mcp__([a-zA-Z0-9._-]+)__([a-zA-Z0-9._:-]+)$")
_MCP_BARE_PREFIX_RE = re.compile(r"^mcp__([a-zA-Z0-9._-]+)$")

_SERVER_KEYS = ("ServerName", "server_name", "serverName", "mcp_server", "mcpServer", "server")
_FILE_TARGET_KEYS = ("file_path", "filePath", "TargetFile", "target_file", "AbsolutePath", "absolute_path", "Path", "path")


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


def _eval_neg_cache_path(api_base: str) -> str:
    uid = os.getuid() if hasattr(os, "getuid") else 0
    norm = (api_base or "").strip().rstrip("/").lower()
    digest = hashlib.sha256(norm.encode("utf-8")).hexdigest()[:12]
    return f"/tmp/s23-{uid}-wt-eval-off-{digest}.json"


def _remote_eval_neg_cache_active(api_base: str) -> bool:
    if not api_base or is_loopback_url(api_base):
        return False
    data = read_json_file(_eval_neg_cache_path(api_base))
    if not isinstance(data, dict):
        return False
    try:
        until = float(data.get("until") or 0)
        return time.time() < until
    except (TypeError, ValueError):
        return False


def _write_remote_eval_neg_cache(api_base: str, ttl_s: float, reason: str = "") -> None:
    if not api_base or is_loopback_url(api_base) or ttl_s <= 0:
        return
    path = _eval_neg_cache_path(api_base)
    try:
        tmp = f"{path}.tmp.{os.getpid()}"
        with open(tmp, "w", encoding="utf-8") as fh:
            json.dump({"until": time.time() + float(ttl_s), "reason": reason}, fh)
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
    except Exception:
        pass


def is_watchtower_fail_closed(state_dir: str = "") -> bool:
    """Return True if Watchtower is configured fail-closed via env or local cache."""
    if is_watchtower_disabled():
        return False
    if _env_flag_true("STEP23_WATCHTOWER_FAIL_CLOSED"):
        return True
    if state_dir:
        return _cached_config_fail_closed(_read_cached_watchtower_config(state_dir))
    return False


def has_active_watchtower_gate(state_dir: str, api_base: str = "") -> bool:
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
    if api_base:
        if is_loopback_url(api_base):
            return True
        if not _remote_eval_neg_cache_active(api_base):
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
        target = (
            first_str(
                args_dict,
                ("url", "Url", "URL", "uri", "Uri", "target_url", "targetUrl", "page_url", "pageUrl", "href", "query", "file_path", "path", "Path", "command"),
            )
            or clean_tn
        )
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


def _eval_watchtower_via_http(
    api_base: str,
    key: str,
    wire_input: dict,
    wait: bool,
    create_alert: bool,
    eff_timeout: float,
    eff_state_dir: str,
) -> dict:
    """Evaluate one Watchtower event via HTTP POST /api/watchtower/eval when daemon socket is absent."""
    base = (api_base or "").strip().rstrip("/")
    if not base:
        return {"decision": "allow"}
    cached_cfg = _read_cached_watchtower_config(eff_state_dir)
    if not is_loopback_url(base) and not _should_fail_closed(cached_cfg) and _remote_eval_neg_cache_active(base):
        return {"decision": "allow"}

    import urllib.error
    import urllib.request

    url = f"{base}/api/watchtower/eval"
    body = json.dumps(
        {"input": wire_input, "wait": bool(wait), "create_alert": bool(create_alert)},
        separators=(",", ":"),
    ).encode("utf-8")
    headers = _auth_headers(key, {"Content-Type": "application/json", "User-Agent": "23step-hook"})
    req = urllib.request.Request(url, data=body, headers=headers, method="POST")
    # Never route loopback API calls through HTTP_PROXY/HTTPS_PROXY (which may be Watchtower itself).
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({})) if is_loopback_url(base) else urllib.request.build_opener()
    try:
        with opener.open(req, timeout=eff_timeout) as resp:
            raw = resp.read(MAX_SOCKET_READ_BYTES).decode("utf-8", errors="replace").strip()
        if not raw:
            return _fail_closed_response("Empty Watchtower HTTP eval response") if _should_fail_closed(cached_cfg) else {"decision": "allow"}
        parsed = json.loads(raw)
        if isinstance(parsed, dict) and not is_loopback_url(base):
            pp = str(parsed.get("policy_preset") or "").strip().lower()
            np = str(parsed.get("network_preset") or "").strip().lower()
            if pp == "off" and np == "off":
                _write_remote_eval_neg_cache(base, DEFAULT_REMOTE_OFF_TTL_S, "off")
        need_cfg = not isinstance(parsed, dict) or parsed.get("ok") is False
        return _normalize_eval_response(parsed, cached_cfg=cached_cfg if need_cfg else None)
    except urllib.error.HTTPError as exc:
        if exc.code in (404, 405, 501):
            _write_remote_eval_neg_cache(base, DEFAULT_UNSUPPORTED_TTL_S, f"http_{exc.code}")
        if _should_fail_closed(cached_cfg):
            return _fail_closed_response(f"Watchtower API eval failed (HTTP {exc.code})")
        return {"decision": "allow"}
    except Exception as exc:
        if _should_fail_closed(cached_cfg):
            return _fail_closed_response(f"Watchtower API eval failed ({type(exc).__name__})")
        return {"decision": "allow"}


def eval_watchtower_event(
    input_dict: dict,
    wait: bool = True,
    create_alert: bool = True,
    timeout_s: float = DEFAULT_EVAL_TIMEOUT_S,
    state_dir: str = "",
    socket_path: str = "",
    api_base: str = "",
    key: str = "",
) -> dict:
    """Evaluate one Watchtower policy event via daemon Unix socket or /api/watchtower/eval fallback."""
    if is_watchtower_disabled():
        return {"decision": "allow"}

    src = input_dict if isinstance(input_dict, dict) else {}
    eff_state_dir = (state_dir or str(src.get("state_dir") or "")).strip()
    if not eff_state_dir and src.get("session_id"):
        eff_state_dir = daemon_state_dir(str(src["session_id"]))

    wire_input = {}
    for k in _EVAL_INPUT_KEYS:
        sval = "" if src.get(k) is None else str(src.get(k))
        if k == "text":
            sval = sval[:MAX_EVAL_TEXT_CHARS]
        elif k == "target":
            sval = sval[:MAX_EVAL_TARGET_CHARS]
        wire_input[k] = sval

    try:
        eff_timeout = float(timeout_s)
    except (TypeError, ValueError):
        eff_timeout = DEFAULT_EVAL_TIMEOUT_S
    eff_timeout = max(eff_timeout, 0.05) if wait else min(max(eff_timeout, 0.05), DEFAULT_NOWAIT_TIMEOUT_S)

    sock_path = (socket_path or "").strip() or (watchtower_socket_path(eff_state_dir) if hasattr(socket, "AF_UNIX") else "")
    if not hasattr(socket, "AF_UNIX") or not sock_path or not os.path.exists(sock_path):
        eff_api = (api_base or "").strip()
        if eff_api:
            return _eval_watchtower_via_http(
                api_base=eff_api,
                key=key,
                wire_input=wire_input,
                wait=wait,
                create_alert=create_alert,
                eff_timeout=eff_timeout,
                eff_state_dir=eff_state_dir,
            )
        if _env_flag_true("STEP23_WATCHTOWER_FAIL_CLOSED"):
            return _fail_closed_response("Watchtower daemon socket is not running")
        cached_cfg = _read_cached_watchtower_config(eff_state_dir)
        if _cached_config_fail_closed(cached_cfg):
            return _fail_closed_response("Watchtower daemon socket is not running")
        return {"decision": "allow"}

    req_line = (
        json.dumps(
            {"action": "watchtower_eval", "input": wire_input, "wait": bool(wait), "create_alert": bool(create_alert)},
            separators=(",", ":"),
        )
        + "\n"
    ).encode("utf-8")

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
            if (api_base or "").strip():
                return _eval_watchtower_via_http(
                    api_base=api_base,
                    key=key,
                    wire_input=wire_input,
                    wait=wait,
                    create_alert=create_alert,
                    eff_timeout=eff_timeout,
                    eff_state_dir=eff_state_dir,
                )
            return _fail_closed_response("Empty response from Watchtower daemon") if _should_fail_closed(_read_cached_watchtower_config(eff_state_dir)) else {"decision": "allow"}
        parsed = json.loads(raw.splitlines()[0])
        if isinstance(parsed, dict) and parsed.get("ok") is False and (api_base or "").strip():
            return _eval_watchtower_via_http(
                api_base=api_base,
                key=key,
                wire_input=wire_input,
                wait=wait,
                create_alert=create_alert,
                eff_timeout=eff_timeout,
                eff_state_dir=eff_state_dir,
            )
        need_cfg = not isinstance(parsed, dict) or parsed.get("ok") is False
        return _normalize_eval_response(parsed, cached_cfg=_read_cached_watchtower_config(eff_state_dir) if need_cfg else None)
    except Exception as exc:
        if (api_base or "").strip():
            return _eval_watchtower_via_http(
                api_base=api_base,
                key=key,
                wire_input=wire_input,
                wait=wait,
                create_alert=create_alert,
                eff_timeout=eff_timeout,
                eff_state_dir=eff_state_dir,
            )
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
