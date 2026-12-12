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
    "ask_user_in_23step",
    "askuserin23step",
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


_EFFORT_KEYS = (
    "perTurnEffort",
    "per_turn_effort",
    "reasoning_effort",
    "reasoningEffort",
    "thinking_level",
    "thinkingLevel",
    "effort_level",
    "effortLevel",
    "effort",
)

_EFFORT_PARAM_IDS = frozenset(
    (
        "reasoning_effort",
        "reasoningeffort",
        "thinking_level",
        "thinkinglevel",
        "effort",
        "effort_level",
        "effortlevel",
        "per_turn_effort",
        "perturneffort",
    )
)

_BUDGET_KEYS = (
    "thinking_budget",
    "thinkingBudget",
    "budget_tokens",
    "budgetTokens",
    "maxThinkingTokens",
    "max_thinking_tokens",
)

_BUDGET_PARAM_IDS = frozenset(k.lower() for k in _BUDGET_KEYS)

_MODEL_HIGH_TOKENS = frozenset(
    (
        "xhigh",
        "xxhigh",
        "extrahigh",
        "ultrahigh",
        "veryhigh",
        "high",
        "highest",
        "max",
        "maximum",
        "ultrathink",
        "megathink",
        "deepthink",
    )
)

_MODEL_MEDIUM_TOKENS = frozenset(("medium", "med", "moderate"))

_MODEL_LOW_TOKENS = frozenset(
    (
        "xlow",
        "xxlow",
        "extralow",
        "verylow",
        "low",
        "lowest",
        "minimal",
        "none",
        "off",
        "disabled",
        "nothinking",
        "nonthinking",
    )
)

_MODEL_SELECTION_CHANGE_RE = re.compile(
    r"The user changed setting `Model Selection` from .+? to ([^.\r\n]+)",
)


def _budget_to_thinking_level(raw) -> str:
    if raw is None or isinstance(raw, bool):
        return ""
    try:
        tokens = int(raw)
    except (TypeError, ValueError):
        return ""
    if tokens < 4096:
        return "low"
    if tokens <= 12288:
        return "medium"
    return "high"


def extract_thinking_level_from_model(model: str) -> str:
    """Return 'low', 'medium', or 'high' when an explicit effort token appears in a model name."""
    s = (model or "").strip().lower()
    if not s:
        return ""
    tokens = re.findall(r"[a-z0-9]+", s)
    if len(tokens) < 2:
        return ""
    # Scan right-to-left skipping index 0 so trailing explicit qualifiers beat base tier names
    # (e.g. "gpt-5.1-codex-max-low" -> "low", "grok-4.7-xhigh-fast" -> "high") and prefixes like
    # "med-palm" or substrings like "min" inside "gemini" never misfire.
    for i in range(len(tokens) - 1, 0, -1):
        tok = tokens[i]
        if tok in ("thinking", "reasoning") and tokens[i - 1] in ("no", "non"):
            return "low"
        if tok in _MODEL_HIGH_TOKENS:
            return "high"
        if tok in _MODEL_MEDIUM_TOKENS:
            return "medium"
        if tok in _MODEL_LOW_TOKENS:
            return "low"
    return ""


def _extract_model_selection_setting_label(content: str) -> str:
    if not isinstance(content, str) or "<USER_SETTINGS_CHANGE>" not in content:
        return ""
    # Only inspect metadata outside </USER_REQUEST> so pasted text inside a prompt is ignored.
    search_text = content
    end_req = content.rfind("</USER_REQUEST>")
    if end_req >= 0:
        search_text = content[end_req:]
    idx = search_text.rfind("<USER_SETTINGS_CHANGE>")
    if idx < 0:
        return ""
    tail = search_text[idx:]
    end_idx = tail.find("</USER_SETTINGS_CHANGE>")
    block = tail[:end_idx] if end_idx >= 0 else tail
    matches = _MODEL_SELECTION_CHANGE_RE.findall(block)
    return matches[-1].strip() if matches else ""


def _extract_reasoning_effort_dict(obj: dict, depth: int = 0) -> str:
    if not isinstance(obj, dict) or depth > 3:
        return ""
    direct = first_str(obj, _EFFORT_KEYS)
    if direct and len(direct) <= 32:
        return direct
    params = obj.get("model_params") or obj.get("modelParams")
    if isinstance(params, list):
        budget_fb = ""
        for item in params:
            if not isinstance(item, dict):
                continue
            pid = str(item.get("id") or item.get("name") or "").strip().lower()
            if pid in _EFFORT_PARAM_IDS:
                val = str(item.get("value") or "").strip()
                if val and len(val) <= 32:
                    return val
            elif pid in _BUDGET_PARAM_IDS and not budget_fb:
                budget_fb = _budget_to_thinking_level(item.get("value"))
        if budget_fb:
            return budget_fb
    elif isinstance(params, dict):
        hit = first_str(params, _EFFORT_KEYS)
        if hit and len(hit) <= 32:
            return hit
        for bk in _BUDGET_KEYS:
            if bk in params:
                bl = _budget_to_thinking_level(params.get(bk))
                if bl:
                    return bl
    for meta_key in ("thinkingMetadata", "thinking_metadata"):
        tm = obj.get(meta_key)
        if isinstance(tm, dict):
            if tm.get("disabled") is True:
                return "none"
            lvl = first_str(tm, ("level",) + _EFFORT_KEYS)
            if lvl and len(lvl) <= 32:
                return lvl
            for bk in _BUDGET_KEYS:
                if bk in tm:
                    bl = _budget_to_thinking_level(tm.get(bk))
                    if bl:
                        return bl
    for th_key in ("thinking", "reasoning"):
        th = obj.get(th_key)
        if isinstance(th, dict):
            ttype = str(th.get("type") or "").strip().lower()
            if ttype in ("disabled", "none", "off"):
                return "none"
            lvl = first_str(th, ("effort", "level") + _EFFORT_KEYS)
            if lvl and len(lvl) <= 32:
                return lvl
            for bk in _BUDGET_KEYS:
                if bk in th:
                    bl = _budget_to_thinking_level(th.get(bk))
                    if bl:
                        return bl
    for sub_key in (
        "thinkingConfig",
        "thinking_config",
        "generationConfig",
        "generation_config",
        "model_config",
        "modelConfig",
        "collaboration_mode",
        "collaborationMode",
        "llm_request",
        "llmRequest",
        "config",
        "settings",
        "metadata",
    ):
        sub = obj.get(sub_key)
        if isinstance(sub, dict):
            hit = _extract_reasoning_effort_dict(sub, depth + 1)
            if hit:
                return hit
    for bk in _BUDGET_KEYS:
        if bk in obj:
            bl = _budget_to_thinking_level(obj.get(bk))
            if bl:
                return bl
    return ""


def extract_reasoning_effort(payload: dict, model: str = "") -> str:
    hit = _extract_reasoning_effort_dict(payload, 0) if isinstance(payload, dict) else ""
    if hit:
        return hit
    if model:
        return extract_thinking_level_from_model(model)
    return ""


def uri_to_local_path(raw_uri: str) -> str:
    s = (raw_uri or "").strip()
    if not s:
        return ""
    if s.lower().startswith("file://"):
        try:
            parsed = urllib.parse.urlparse(s)
            p = urllib.parse.unquote(parsed.path or "")
            netloc = urllib.parse.unquote(parsed.netloc or "")
            if len(netloc) == 2 and netloc[1] == ":" and netloc[0].isalpha():
                p = netloc + p
            elif len(p) >= 3 and p[0] == "/" and p[2] == ":" and p[1].isalpha():
                p = p[1:]
            return p
        except Exception:
            trimmed = s[7:]
            if len(trimmed) >= 3 and trimmed[0] == "/" and trimmed[2] == ":" and trimmed[1].isalpha():
                trimmed = trimmed[1:]
            return trimmed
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
