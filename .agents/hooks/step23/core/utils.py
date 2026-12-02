"""Shared pure utilities: ID/hostname sanitization, dict readers, timestamps, usage extraction, and tool/arg helpers."""

from datetime import datetime, timezone
import base64
import hashlib
import json
import os
import platform
import re
import socket
import time
import urllib.error
import urllib.parse
import urllib.request


_ASK_USER_TOOL_NAMES = {
    "askuserquestion",
    "ask_user_question",
    "ask_question",
    "askquestion",
    "ask_user",
    "askuser",
    "ask_followup_question",
    "askfollowupquestion",
    "request_user_input",
    "requestuserinput",
}


def is_ask_user_tool_name(tool_name: str) -> bool:
    s = (tool_name or "").strip().lower()
    if not s:
        return False
    for sep in (":", "__", "/", "."):
        idx = s.rfind(sep)
        if idx >= 0 and idx + len(sep) < len(s):
            s = s[idx + len(sep) :]
    return s in _ASK_USER_TOOL_NAMES


def is_waiting_notification_payload(payload: dict, ev_lower: str = "") -> bool:
    ev = (ev_lower or "").strip().lower()
    if not ev and isinstance(payload, dict):
        ev = str(payload.get("hookEventName") or payload.get("hook_event_name") or "").strip().lower()
    if ev in ("permissionrequest", "permission_request"):
        return True
    if ev != "notification" or not isinstance(payload, dict):
        return False
    ntype = str(payload.get("notification_type") or payload.get("notificationType") or payload.get("type") or "").strip().lower()
    if ntype in ("idle_prompt", "auth_success", "info", "completed", "done"):
        return False
    if ntype in (
        "toolpermission",
        "tool_permission",
        "permission_prompt",
        "permission",
        "permission_request",
        "elicitation_dialog",
        "elicitation",
        "awaiting_approval",
        "awaiting_input",
        "ask_user",
        "user_input",
        "waiting_for_user",
    ):
        return True
    if not ntype:
        return bool(isinstance(payload.get("details"), dict) or payload.get("tool_name") or payload.get("toolName"))
    return False


def sanitize_id(value: str, limit: int = 100) -> str:
    safe = []
    for ch in (value or "").strip():
        if ch.isalnum() or ch in "_-":
            safe.append(ch)
        else:
            safe.append("_")
    return "".join(safe)[:limit]


def clean_hostname(value: str, limit: int = 255) -> str:
    if not isinstance(value, str):
        return ""
    cleaned = "".join(
        " " if ch in ("\n", "\r", "\t") else ch
        for ch in value
        if (ord(ch) >= 0x20 and ord(ch) != 0x7F) or ch in ("\n", "\r", "\t")
    ).strip()
    cleaned = cleaned.rstrip(".").strip()
    if not cleaned:
        return ""
    return cleaned[:limit]


def resolve_hostname(payload: dict = None) -> str:
    env_host = clean_hostname(os.environ.get("STEP23_HOSTNAME", ""))
    if env_host:
        return env_host
    if isinstance(payload, dict):
        payload_host = clean_hostname(first_str(payload, ("hostname", "hostName", "host_name")))
        if payload_host:
            return payload_host
    for fn in (socket.gethostname, platform.node):
        try:
            cand = clean_hostname(fn() or "")
            if cand:
                return cand
        except Exception:
            continue
    return ""


def sanitize_otel_resource_value(value: str, limit: int = 255) -> str:
    cleaned = clean_hostname(value, limit)
    if not cleaned:
        return ""
    return "".join(ch for ch in cleaned if ch not in ",=;").strip()[:limit]


def first_str(data: dict, keys: tuple) -> str:
    if not isinstance(data, dict):
        return ""
    for k in keys:
        v = data.get(k)
        if isinstance(v, str) and v.strip():
            return v.strip()
    return ""


def first_int(data: dict, keys: tuple) -> int:
    if not isinstance(data, dict):
        return 0
    for k in keys:
        v = data.get(k)
        if v is None or isinstance(v, bool):
            continue
        try:
            n = int(v)
            if n > 0:
                return n
        except (TypeError, ValueError):
            try:
                f = float(v)
                if f > 0:
                    return int(f)
            except (TypeError, ValueError):
                continue
    return 0


def _parse_nonneg_int(raw) -> int:
    try:
        v = int(str(raw).strip())
        return v if v >= 0 else -1
    except Exception:
        return -1


def extract_usage_attrs(data: dict) -> dict:
    if not isinstance(data, dict):
        return {}
    candidates = [data]
    for key in ("usage", "usageMetadata", "usage_metadata", "token_usage", "tokenUsage"):
        sub = data.get(key)
        if isinstance(sub, dict):
            candidates.append(sub)
    llm_resp = data.get("llm_response") or data.get("llmResponse")
    if isinstance(llm_resp, dict):
        candidates.append(llm_resp)
        for key in ("usage", "usageMetadata", "usage_metadata", "token_usage", "tokenUsage"):
            sub = llm_resp.get(key)
            if isinstance(sub, dict):
                candidates.append(sub)

    in_tok = 0
    out_tok = 0
    cache_tok = 0
    total_tok = 0
    for src in candidates:
        if not in_tok:
            in_tok = first_int(
                src,
                ("input_tokens", "prompt_tokens", "promptTokenCount", "prompt_token_count", "inputTokenCount", "inputTokens", "promptTokens"),
            )
        if not out_tok:
            out_tok = first_int(
                src,
                (
                    "output_tokens",
                    "completion_tokens",
                    "candidatesTokenCount",
                    "candidates_token_count",
                    "outputTokenCount",
                    "outputTokens",
                    "completionTokens",
                ),
            )
        if not cache_tok:
            cache_tok = first_int(
                src,
                (
                    "cache_read_tokens",
                    "cache_read_input_tokens",
                    "cached_input_tokens",
                    "cached_tokens",
                    "cachedContentTokenCount",
                    "cached_content_token_count",
                    "cachedTokens",
                    "cachedInputTokens",
                ),
            )
        if not total_tok:
            total_tok = first_int(src, ("total_tokens", "totalTokenCount", "total_token_count", "totalTokens"))

    if cache_tok > 0 and in_tok >= cache_tok and total_tok > 0 and total_tok == in_tok + out_tok:
        # OpenAI / Codex usage reports cached_input_tokens as a subset of input_tokens.
        in_tok = in_tok - cache_tok

    out = {}
    if in_tok > 0:
        out["gen_ai.usage.input_tokens"] = str(in_tok)
    if out_tok > 0:
        out["gen_ai.usage.output_tokens"] = str(out_tok)
    if cache_tok > 0:
        out["gen_ai.usage.cache_read.input_tokens"] = str(cache_tok)
    if total_tok > 0:
        out["gen_ai.usage.total_tokens"] = str(total_tok)
    return out


def _canonical_arg_value(v) -> str:
    if isinstance(v, str):
        s = v.strip()
        if s and (s[0] in ("{", "[", '"') or s in ("true", "false", "null") or re.match(r"^-?\d+(?:\.\d+)?$", s)):
            try:
                v = json.loads(s)
            except Exception:
                return v
        else:
            return v
    if isinstance(v, (dict, list)):
        try:
            return json.dumps(v, ensure_ascii=False, sort_keys=True, separators=(",", ":"))
        except Exception:
            return str(v)
    if isinstance(v, bool):
        return "true" if v else "false"
    if v is None:
        return "null"
    return str(v)


def normalize_arg_map(raw) -> dict:
    if isinstance(raw, str):
        s = raw.strip()
        if not s.startswith("{"):
            return {}
        try:
            raw = json.loads(s)
        except Exception:
            return {}
    if not isinstance(raw, dict):
        return {}
    out = {}
    for k, v in raw.items():
        out[str(k)] = _canonical_arg_value(v)
    return out


def is_first_step_tool_call(step_obj: dict, tool_name: str, payload: dict) -> bool:
    tcs = step_obj.get("tool_calls")
    if not isinstance(tcs, list) or len(tcs) == 0:
        return True
    first_tc = tcs[0]
    if not isinstance(first_tc, dict):
        return True
    first_name = first_str(first_tc, ("name", "tool_name", "toolName"))
    if first_name and tool_name and first_name != tool_name:
        return False
    if len(tcs) == 1:
        return True
    tc = payload.get("toolCall")
    if not isinstance(tc, dict):
        tc = payload.get("tool_call") if isinstance(payload.get("tool_call"), dict) else {}
    raw_args = tc.get("args") if "args" in tc else tc.get("arguments")
    first_args = first_tc.get("args") if "args" in first_tc else first_tc.get("arguments")
    if isinstance(raw_args, dict) and isinstance(first_args, dict):
        return normalize_arg_map(raw_args) == normalize_arg_map(first_args)
    return True


def stringify(value) -> str:
    if value is None:
        return ""
    if isinstance(value, str):
        return value
    try:
        return json.dumps(value, ensure_ascii=False, sort_keys=True)
    except Exception:
        return str(value)


def parse_iso_ns(iso_str: str) -> int:
    if not isinstance(iso_str, str) or not iso_str.strip():
        return int(time.time() * 1_000_000_000)
    s = iso_str.strip()
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    try:
        dt = datetime.fromisoformat(s)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=timezone.utc)
        return int(dt.timestamp() * 1_000_000_000)
    except Exception:
        return int(time.time() * 1_000_000_000)


def b64_bytes(seed: str, length: int) -> str:
    digest = hashlib.sha256(seed.encode("utf-8")).digest()[:length]
    return base64.b64encode(digest).decode("ascii")


def _parse_invocation_num(payload: dict):
    if not isinstance(payload, dict):
        return None
    for k in ("invocationNum", "invocation_num"):
        if k in payload and payload[k] is not None and not isinstance(payload[k], bool):
            try:
                return int(payload[k])
            except (TypeError, ValueError):
                return None
    return None


def extract_reasoning_effort(payload: dict) -> str:
    if not isinstance(payload, dict):
        return ""
    direct = first_str(payload, ("reasoning_effort", "reasoningEffort", "thinking_level", "thinkingLevel", "effort"))
    if direct:
        return direct
    params = payload.get("model_params") or payload.get("modelParams")
    if isinstance(params, list):
        for item in params:
            if not isinstance(item, dict):
                continue
            pid = str(item.get("id") or item.get("name") or "").strip().lower()
            if pid in ("reasoning_effort", "thinking_level", "effort"):
                val = str(item.get("value") or "").strip()
                if val:
                    return val
    elif isinstance(params, dict):
        return first_str(params, ("reasoning_effort", "reasoningEffort", "thinking_level", "thinkingLevel", "effort"))
    return ""


def uri_to_local_path(raw_uri: str) -> str:
    s = (raw_uri or "").strip()
    if not s:
        return ""
    if s.startswith("file://"):
        try:
            parsed = urllib.parse.urlparse(s)
            p = urllib.parse.unquote(parsed.path or "")
            if os.name == "nt" and len(p) >= 3 and p[0] == "/" and p[2] == ":":
                p = p[1:]
            return p
        except Exception:
            return s[7:]
    return os.path.expanduser(s)


def parse_tool_args_dict(payload: dict, tool_args_str: str) -> dict:
    for k in ("toolCall", "tool_call"):
        obj = payload.get(k)
        if isinstance(obj, dict):
            raw_a = obj.get("args") or obj.get("arguments") or obj.get("input")
            norm = normalize_arg_map(raw_a)
            if norm:
                return norm
    for k in ("tool_input", "toolInput", "arguments", "args"):
        norm = normalize_arg_map(payload.get(k))
        if norm:
            return norm
    return normalize_arg_map(tool_args_str)


def is_timeout_exception(exc: BaseException) -> bool:
    if isinstance(exc, (TimeoutError, socket.timeout)):
        return True
    if isinstance(exc, urllib.error.URLError):
        reason = getattr(exc, "reason", None)
        if isinstance(reason, (TimeoutError, socket.timeout)):
            return True
    return "timed out" in str(exc).lower()
