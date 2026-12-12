"""Cursor CLI flag parsing, endpoint/key resolution, otel-hook input prep, and stdout defaults."""

import json
import os
import platform
import shutil
import socket
import sys


def otel_hook_bin() -> str:
    found = shutil.which("otel-hook")
    if found:
        return found
    for cand in ("~/.local/bin/otel-hook", "~/.23step/venv/bin/otel-hook"):
        p = os.path.expanduser(cand)
        if os.path.isfile(p) and os.access(p, os.X_OK):
            return p
    return "otel-hook"


def parse_cli_flags(argv: list) -> tuple:
    is_dev = False
    cli_api = ""
    args = list(argv or [])
    i = 0
    while i < len(args):
        raw_arg = args[i] if isinstance(args[i], str) else ""
        a = raw_arg.strip()
        if a in ("--dev-default", "--dev"):
            is_dev = True
        elif a == "--api" and i + 1 < len(args) and isinstance(args[i + 1], str):
            cli_api = args[i + 1].strip()
            i += 1
        elif a.startswith("--api="):
            cli_api = a.split("=", 1)[1].strip()
        i += 1
    return is_dev, cli_api


def resolve_endpoint_and_key(helper, dev_default: bool = False, cli_api: str = "") -> tuple:
    explicit_ep = (
        os.environ.get("STEP23_OTEL_ENDPOINT", "").strip()
        or os.environ.get("STEP23_API", "").strip()
        or cli_api.strip()
    )
    if not explicit_ep and helper is not None and hasattr(helper, "resolve_otel_endpoint"):
        try:
            cand_ep = helper.resolve_otel_endpoint(["--dev"] if dev_default else [])
            if cand_ep and cand_ep != "https://api.23step.com":
                explicit_ep = cand_ep
        except Exception:
            pass
    default_ep = "https://dev.23step.com" if dev_default else "https://api.23step.com"
    resolved_ep = (explicit_ep or default_ep).rstrip("/")
    if "STEP23_OTEL_KEY" in os.environ:
        return resolved_ep, os.environ["STEP23_OTEL_KEY"].strip()
    token = os.environ.get("STEP23_TOKEN", "").strip()
    if token:
        return resolved_ep, token
    explicit_kf = os.environ.get("STEP23_OTEL_KEY_FILE", "").strip()
    if explicit_kf:
        p = os.path.expanduser(explicit_kf)
        try:
            if os.path.isfile(p):
                with open(p, "r", encoding="utf-8") as f:
                    val = f.read().strip()
                if val:
                    return resolved_ep, val
        except Exception:
            pass
    if helper is not None and hasattr(helper, "_resolve_oauth_token"):
        try:
            oauth_tok = helper._resolve_oauth_token(resolved_ep)
            if oauth_tok:
                return resolved_ep, oauth_tok
        except Exception:
            pass
    if dev_default:
        for dev_kf in ("~/.config/23step-dev-key", "~/.config/23step/otel-key-dev"):
            p = os.path.expanduser(dev_kf)
            try:
                if os.path.isfile(p):
                    with open(p, "r", encoding="utf-8") as f:
                        val = f.read().strip()
                    if val:
                        return (explicit_ep or "https://dev.23step.com").rstrip("/"), val
            except Exception:
                continue
    key_argv = ["--api", resolved_ep] if explicit_ep else (["--dev"] if dev_default else [])
    key = helper.resolve_otel_key(key_argv) if helper is not None else ""
    return resolved_ep, key


def resolve_key(helper) -> str:
    _, key = resolve_endpoint_and_key(helper, dev_default=False)
    return key


def resolve_otel_hostname(helper, payload: dict) -> str:
    if helper is not None:
        try:
            return helper.sanitize_otel_resource_value(helper.resolve_hostname(payload))
        except Exception:
            pass
    raw = os.environ.get("STEP23_HOSTNAME", "").strip()
    if not raw:
        for fn in (socket.gethostname, platform.node):
            try:
                cand = (fn() or "").strip()
                if cand:
                    raw = cand
                    break
            except Exception:
                continue
    cleaned = "".join(
        " " if ch in ("\n", "\r", "\t") else ch
        for ch in raw
        if (ord(ch) >= 0x20 and ord(ch) != 0x7F) and ch not in ",=;"
    ).strip()
    if cleaned.endswith("."):
        cleaned = cleaned[:-1].strip()
    return cleaned[:255]


def prepare_otel_hook_input(raw: bytes) -> bytes:
    """Rename Cursor fields onto the names otel-hook 0.15 copies onto a span."""
    try:
        payload = json.loads(raw.decode("utf-8") or "{}")
    except Exception:
        return raw
    if not isinstance(payload, dict):
        return raw
    changed = False
    if payload.get("duration_ms") in (None, "") and payload.get("duration") not in (None, ""):
        payload["duration_ms"] = payload["duration"]
        changed = True
    if payload.get("tool_response") is None:
        if payload.get("tool_output") is not None:
            payload["tool_response"] = payload["tool_output"]
            changed = True
        elif payload.get("result_json") is not None:
            payload["tool_response"] = payload["result_json"]
            changed = True
    if not changed:
        return raw
    return json.dumps(payload).encode("utf-8")


def emit_default_cursor_json(event_name: str) -> None:
    if event_name in ("beforesubmitprompt", "userpromptsubmit"):
        sys.stdout.write('{"continue": true}\n')
    else:
        sys.stdout.write("{}\n")
    sys.stdout.flush()


def _parse_cursor_stdin(raw: bytes) -> tuple:
    payload = {}
    event_name = ""
    session = "unknown"
    try:
        parsed = json.loads(raw.decode("utf-8") or "{}")
        if isinstance(parsed, dict):
            payload = parsed
            for field in ("conversation_id", "session_id", "generation_id"):
                value = payload.get(field)
                if isinstance(value, str) and value.strip():
                    session = value.strip()
                    break
            for ev_field in ("hook_event_name", "hookEventName", "event"):
                ev_val = payload.get(ev_field)
                if isinstance(ev_val, str) and ev_val.strip():
                    event_name = ev_val.strip().lower()
                    break
    except Exception:
        payload = {}
    return payload, event_name, session


def _clean_cursor_session(session: str) -> str:
    safe = [ch if (ch.isalnum() or ch in "_-") else "_" for ch in session]
    return ("".join(safe) or "unknown")[:100]


def _default_helper():
    import step23

    return step23


def _build_otel_fallback_env(
    raw_endpoint: str,
    key: str,
    session_id: str,
    run_id: str,
    helper,
    payload: dict,
) -> dict:
    env = os.environ.copy()
    # otel-hook 0.15.0 passes this value straight to the HTTP exporter as the
    # traces URL. The signal path is not appended, so the origin alone posts
    # to / and the API never sees the span. Logs are derived by replacing
    # this /v1/traces suffix.
    endpoint = raw_endpoint
    if not endpoint.endswith("/v1/traces") and not endpoint.endswith("/v1/logs"):
        endpoint += "/v1/traces"
    env["OTEL_EXPORTER_OTLP_ENDPOINT"] = endpoint
    env["OTEL_EXPORTER_OTLP_PROTOCOL"] = "http/protobuf"
    local_sentinel = getattr(helper, "LOCAL_NOAUTH_KEY", "__step23_local_noauth__")
    if key and key != local_sentinel:
        env["OTEL_EXPORTER_OTLP_HEADERS"] = "Authorization=Bearer " + key
    else:
        env.pop("OTEL_EXPORTER_OTLP_HEADERS", None)
    env["IDE_OTEL_CAPTURE_TEXT"] = "true"
    env["IDE_OTEL_CAPTURE_TOOL_INPUT_CONTENT"] = "true"
    if not env.get("IDE_OTEL_TEXT_MAX_CHARS", "").strip():
        env["IDE_OTEL_TEXT_MAX_CHARS"] = "32768"
    extra = "step23.session_id=" + session_id
    if run_id:
        extra += ",step23.run_id=" + run_id
    launch_id = os.environ.get("STEP23_LAUNCH_ID", "").strip()
    if (
        3 <= len(launch_id) <= 128
        and launch_id[0] not in ("-", ".")
        and ".." not in launch_id
        and all(ch.isalnum() or ch in ("-", "_", ".") for ch in launch_id)
    ):
        extra += ",step23.launch_id=" + launch_id
    otel_host = resolve_otel_hostname(helper, payload)
    if otel_host:
        extra += ",host.name=" + otel_host + ",step23.hostname=" + otel_host
    current = env.get("OTEL_RESOURCE_ATTRIBUTES", "").strip().strip(",")
    env["OTEL_RESOURCE_ATTRIBUTES"] = (current + "," + extra).strip(",")
    return env
