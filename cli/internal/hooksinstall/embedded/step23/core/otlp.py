"""OTLP span construction, resource attributes, HTTP trace export, and share links."""

import gzip
import json
import os
import urllib.error
import urllib.parse
import urllib.request

from step23.core.auth import _auth_headers, api_base_url
from step23.core.markers import read_last_step_url, save_last_step_url
from step23.core.otlp_batch import (
    _batch_flock_nb,
    _batch_flock_wait,
    _batch_funlock,
    _collect_queued_batch_items,
    _spawn_otel_batch_flusher_if_needed,
    enqueue_otel_batch_spans,
    flush_otel_batch,
    otel_batch_dir,
    otel_batch_max_spans,
    otel_batch_window_sec,
    run_otel_batch_flusher,
)
from step23.core.state import (
    _EXPORTED_STEP_URLS,
    record_server_feedback_seq,
    record_server_prsync_state,
)
from step23.core.utils import b64_bytes, first_str, resolve_hostname


MAX_OTLP_ATTR_BYTES = 48 * 1024

_GEMINI_CLI_HOOK_EVENTS = frozenset(
    (
        "beforeagent",
        "afteragent",
        "beforemodel",
        "aftermodel",
        "beforetool",
        "aftertool",
        "notification",
        "sessionstart",
        "sessionend",
    )
)

_GEMINI_PROVIDER_CLIENTS = frozenset(
    (
        "gemini",
        "gemini-cli",
        "antigravity",
        "antigravity-app",
        "antigravity-ide",
        "antigravity-cli",
        "antigravity-remote",
    )
)

_ANTIGRAVITY_STORE_SEGMENTS = {
    "antigravity-cli": "antigravity-cli",
    "antigravity-ide": "antigravity-ide",
    "antigravity-app": "antigravity-app",
    "antigravity": "antigravity-app",
}

_ANTIGRAVITY_STORE_CHILDREN = frozenset(("brain", "conversations", "conversation_summaries.db"))


def _antigravity_surface_from_path(raw: str, is_app_data_dir: bool = False) -> str:
    """Return `antigravity-app`, `antigravity-ide`, or `antigravity-cli` for a store path."""
    norm = str(raw or "").replace("\\", "/").strip().lower().rstrip("/")
    if not norm:
        return ""
    parts = [seg for seg in norm.split("/") if seg]
    for i in range(len(parts) - 1, -1, -1):
        mapped = _ANTIGRAVITY_STORE_SEGMENTS.get(parts[i])
        if not mapped:
            continue
        prev = parts[i - 1] if i > 0 else ""
        nxt = parts[i + 1] if i + 1 < len(parts) else ""
        # Skip workspace paths inside ~/.gemini/antigravity/worktrees/... so opening
        # an App worktree in IDE/CLI (or running tests inside one) never mislabels the store.
        if nxt == "worktrees":
            continue
        if prev == ".gemini" or nxt in _ANTIGRAVITY_STORE_CHILDREN:
            return mapped
        if is_app_data_dir and i == len(parts) - 1:
            return mapped
    return ""


def _is_gemini_cli_store_path(raw: str) -> bool:
    norm = str(raw or "").replace("\\", "/").strip().lower().rstrip("/")
    return "/.gemini/tmp/" in norm or norm.endswith("/.gemini/tmp")


def resolve_otlp_client_name(harness: str, payload: dict = None, argv: list = None) -> str:
    """Resolve the OTLP gen_ai.client.name for a hook event.

    Preserves internal harness/session_id routing (e.g. `gemini-agent-<cid>`)
    while distinguishing Antigravity Desktop UI (`antigravity-app`), Antigravity
    IDE (`antigravity-ide`), Antigravity CLI (`antigravity-cli`), and Gemini CLI
    (`gemini-cli`) via payload paths and `ANTIGRAVITY_APP_DATA_DIR`.
    """
    h = (harness or "gemini").strip() or "gemini"
    p = payload if isinstance(payload, dict) else {}
    src = first_str(p, ("ide_name", "ideName", "client_name", "source"))
    if src:
        return src
    if h != "gemini":
        return h
    for arg in argv or ():
        low_arg = str(arg or "").strip().lower()
        if low_arg in ("--gemini-cli", "--geminicli"):
            return "gemini-cli"
    if "hook_event_name" in p and "hookEventName" not in p:
        ev = str(p.get("hook_event_name") or "").strip().lower()
        if ev in _GEMINI_CLI_HOOK_EVENTS:
            return "gemini-cli"
        return h
    tp = first_str(p, ("transcriptPath", "transcript_path"))
    art = first_str(p, ("artifactDirectoryPath", "artifact_directory_path"))
    for raw_path in (tp, art):
        if not raw_path:
            continue
        surf = _antigravity_surface_from_path(raw_path)
        if surf:
            return surf
    for raw_path in (tp, art):
        if raw_path and _is_gemini_cli_store_path(raw_path):
            return "gemini-cli"
    if tp or art:
        return h
    app_data = os.environ.get("ANTIGRAVITY_APP_DATA_DIR", "")
    surf = _antigravity_surface_from_path(app_data, is_app_data_dir=True)
    if surf:
        return surf
    return h


def resolve_otlp_client_from_hint(
    harness: str,
    saved_client: str = "",
    paths: tuple = (),
    payload: dict = None,
    argv: list = None,
) -> str:
    """Resolve gen_ai.client.name for async watchers, subagents, and finalizers.

    Prefers explicit payload metadata, CLI flags, store paths, and persisted
    `saved_client` before falling back to `ANTIGRAVITY_APP_DATA_DIR`, and stays
    hermetic when synthetic/temp paths are supplied.
    """
    h = (harness or "gemini").strip() or "gemini"
    p = payload if isinstance(payload, dict) else {}
    src = first_str(p, ("ide_name", "ideName", "client_name", "source"))
    if src:
        return src
    if h != "gemini":
        return h
    for arg in argv or ():
        low_arg = str(arg or "").strip().lower()
        if low_arg in ("--gemini-cli", "--geminicli"):
            return "gemini-cli"
    if "hook_event_name" in p and "hookEventName" not in p:
        ev = str(p.get("hook_event_name") or "").strip().lower()
        if ev in _GEMINI_CLI_HOOK_EVENTS:
            return "gemini-cli"
        return h
    tp = first_str(p, ("transcriptPath", "transcript_path"))
    art = first_str(p, ("artifactDirectoryPath", "artifact_directory_path"))
    all_paths = tuple(x for x in (tp, art) + tuple(paths or ()) if str(x or "").strip())
    for raw_path in all_paths:
        surf = _antigravity_surface_from_path(raw_path)
        if surf:
            return surf
    for raw_path in all_paths:
        if _is_gemini_cli_store_path(raw_path):
            return "gemini-cli"
    sc = str(saved_client or "").strip()
    if sc and sc != "gemini":
        return sc
    if all_paths:
        return h
    if p:
        return resolve_otlp_client_name(h, p, argv)
    return h


def kv_list(attrs: dict) -> list:
    out = []
    for k, v in attrs.items():
        if v is None:
            continue
        s = str(v).strip()
        if not s:
            continue
        encoded = s.encode("utf-8", errors="replace")
        if len(encoded) > MAX_OTLP_ATTR_BYTES:
            s = encoded[:MAX_OTLP_ATTR_BYTES].decode("utf-8", errors="ignore")
        out.append({"key": k, "value": {"stringValue": s}})
    return out


def _resolve_launch_id() -> str:
    raw = os.environ.get("STEP23_LAUNCH_ID", "").strip()
    if len(raw) < 3 or len(raw) > 128 or raw[0] in ("-", ".") or ".." in raw:
        return ""
    for ch in raw:
        if not (ch.isalnum() or ch in ("-", "_", ".")):
            return ""
    return raw


def make_span(
    session_id: str,
    raw_session: str,
    run_id: str,
    harness: str,
    model: str,
    hook_event: str,
    span_seed: str,
    start_ns: int,
    extra_attrs: dict,
    duration_ms: int = 0,
    thinking_level: str = "",
) -> dict:
    end_ns = start_ns + max(duration_ms, 0) * 1_000_000
    client = (harness or "gemini").strip() or "gemini"
    provider = "gcp.gemini" if client in _GEMINI_PROVIDER_CLIENTS else client
    attrs = {
        "gen_ai.client.hook.event": hook_event,
        "gen_ai.client.name": client,
        "gen_ai.system": client,
        "gen_ai.provider.name": provider,
        "gen_ai.conversation.id": raw_session,
        "step23.session_id": session_id,
    }
    host = resolve_hostname()
    if host:
        attrs["host.name"] = host
        attrs["step23.hostname"] = host
    if run_id:
        attrs["step23.run_id"] = run_id
    launch_id = _resolve_launch_id()
    if launch_id:
        attrs["step23.launch_id"] = launch_id
    if model:
        attrs["gen_ai.request.model"] = model
    if thinking_level:
        attrs["gen_ai.request.reasoning_effort"] = thinking_level
    if duration_ms > 0:
        attrs["gen_ai.client.duration_ms"] = str(duration_ms)
    attrs.update(extra_attrs)
    return {
        "traceId": b64_bytes("trace:" + session_id, 16),
        "spanId": b64_bytes("span:" + session_id + ":" + span_seed, 8),
        "name": "gen_ai.client.hook." + hook_event,
        "startTimeUnixNano": str(start_ns),
        "endTimeUnixNano": str(end_ns),
        "attributes": kv_list(attrs),
    }


def _stamp_span_hostname(spans: list, host: str) -> list:
    if not host or not spans:
        return spans
    for sp in spans:
        if not isinstance(sp, dict):
            continue
        attrs = sp.get("attributes")
        if not isinstance(attrs, list):
            continue
        filtered = [kv for kv in attrs if isinstance(kv, dict) and kv.get("key") not in ("host.name", "step23.hostname")]
        filtered.extend(
            [
                {"key": "host.name", "value": {"stringValue": host}},
                {"key": "step23.hostname", "value": {"stringValue": host}},
            ]
        )
        sp["attributes"] = filtered
    return spans


def _session_meta_res_attrs(session_meta: dict = None) -> dict:
    if not isinstance(session_meta, dict):
        return {}
    out = {}
    mapping = (
        ("conversation_id", "step23.conversation_id"),
        ("session_title", "step23.session_title"),
        ("agent_name", "step23.agent_name"),
        ("agent_role", "step23.agent_role"),
        ("git_repo", "step23.git_repo"),
        ("git_branch", "step23.git_branch"),
        ("workspace", "step23.workspace"),
    )
    for src_k, dst_k in mapping:
        val = str(session_meta.get(src_k) or "").strip()
        if val:
            out[dst_k] = val
    if session_meta.get("killed"):
        out["step23.killed"] = "true"
    return out


def _build_resource_attrs(
    session_id: str,
    run_id: str,
    client_name: str = "gemini",
    previous_run_id: str = "",
    is_background: bool = False,
    background_kind: str = "",
    session_meta: dict = None,
) -> dict:
    res_attrs = {"step23.session_id": session_id, "gen_ai.client.name": client_name or "gemini"}
    host = resolve_hostname()
    if host:
        res_attrs["host.name"] = host
        res_attrs["step23.hostname"] = host
    if run_id:
        res_attrs["step23.run_id"] = run_id
    launch_id = _resolve_launch_id()
    if launch_id:
        res_attrs["step23.launch_id"] = launch_id
    if previous_run_id:
        res_attrs["step23.previous_run_id"] = previous_run_id
    if is_background or background_kind:
        res_attrs["step23.background"] = "true"
    if background_kind:
        res_attrs["step23.background_kind"] = background_kind
    res_attrs.update(_session_meta_res_attrs(session_meta))
    return res_attrs


def _merge_resource_spans(entries: list) -> list:
    """Merge consecutive/identical resource attribute dicts into compact resourceSpans."""
    merged = []
    index_by_sig = {}
    for res_attrs, spans in entries:
        if not spans:
            continue
        sig = json.dumps(res_attrs, sort_keys=True, separators=(",", ":"))
        idx = index_by_sig.get(sig)
        if idx is None:
            index_by_sig[sig] = len(merged)
            merged.append(
                {
                    "resource": {"attributes": kv_list(res_attrs)},
                    "scopeSpans": [{"spans": list(spans)}],
                }
            )
        else:
            merged[idx]["scopeSpans"][0]["spans"].extend(spans)
    return merged


def _post_otlp_resource_spans(
    endpoint: str,
    key: str,
    resource_spans: list,
    timeout: float,
    state_dir: str = "",
    run_id: str = "",
) -> str:
    if not resource_spans:
        return ""
    url = (endpoint or "https://api.23step.com").strip().rstrip("/")
    if not url.endswith("/v1/traces") and not url.endswith("/v1/logs"):
        url += "/v1/traces"
    raw_body = json.dumps({"resourceSpans": resource_spans}).encode("utf-8")
    headers = _auth_headers(key, {"Content-Type": "application/json"})
    body = raw_body
    no_gzip = os.environ.get("STEP23_OTEL_NO_GZIP", "").strip().lower() in ("1", "true", "yes")
    if not no_gzip and len(raw_body) >= 512:
        try:
            gz = gzip.compress(raw_body, compresslevel=6)
            if len(gz) < len(raw_body):
                body = gz
                headers["Content-Encoding"] = "gzip"
        except Exception:
            body = raw_body
    req = urllib.request.Request(
        url,
        data=body,
        headers=headers,
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        resp.read()
        exported_rid = str(resp.headers.get("X-Step23-Run-Id") or "").strip()
        step_url = str(resp.headers.get("X-Step23-Step-Url") or "").strip()
        fb_seq_hdr = resp.headers.get("X-Step23-Feedback-Seq")
        prsync_hdr = resp.headers.get("X-Step23-PR-Sync")
        eff_rid = exported_rid or run_id
        api_base = api_base_url(endpoint)
        if step_url and eff_rid:
            _EXPORTED_STEP_URLS[eff_rid] = step_url
            if state_dir:
                save_last_step_url(state_dir, step_url, run_id=eff_rid, api_base=api_base)
        if state_dir and eff_rid and fb_seq_hdr is not None:
            record_server_feedback_seq(state_dir, api_base, eff_rid, fb_seq_hdr)
        if state_dir and prsync_hdr is not None:
            record_server_prsync_state(state_dir, api_base, prsync_hdr)
        return exported_rid


def export_spans(
    endpoint: str,
    key: str,
    session_id: str,
    run_id: str,
    spans: list,
    timeout: float,
    client_name: str = "gemini",
    previous_run_id: str = "",
    is_background: bool = False,
    background_kind: str = "",
    session_meta: dict = None,
    state_dir: str = "",
    batch_ok: bool = False,
) -> str:
    if not spans:
        return ""
    if batch_ok and state_dir and run_id and otel_batch_window_sec() > 0:
        try:
            return enqueue_otel_batch_spans(
                endpoint=endpoint,
                key=key,
                session_id=session_id,
                run_id=run_id,
                spans=spans,
                timeout=timeout,
                client_name=client_name,
                previous_run_id=previous_run_id,
                is_background=is_background,
                background_kind=background_kind,
                session_meta=session_meta,
                state_dir=state_dir,
            )
        except Exception:
            pass
    res_attrs = _build_resource_attrs(
        session_id=session_id,
        run_id=run_id,
        client_name=client_name,
        previous_run_id=previous_run_id,
        is_background=is_background,
        background_kind=background_kind,
        session_meta=session_meta,
    )
    if state_dir and os.path.isdir(otel_batch_dir(state_dir)):
        return flush_otel_batch(
            state_dir=state_dir,
            endpoint=endpoint,
            key=key,
            timeout=timeout,
            extra_entries=[(res_attrs, spans)],
            run_id=run_id,
        )
    resource_spans = [{"resource": {"attributes": kv_list(res_attrs)}, "scopeSpans": [{"spans": spans}]}]
    return _post_otlp_resource_spans(endpoint, key, resource_spans, timeout, state_dir=state_dir, run_id=run_id)


def ensure_step_url(api_base: str, key: str, run_id: str, state_dir: str = "", timeout: float = 2.0) -> str:
    rid = (run_id or "").strip()
    if not rid:
        return ""
    cached_mem = _EXPORTED_STEP_URLS.get(rid, "").strip()
    if cached_mem:
        if state_dir:
            save_last_step_url(state_dir, cached_mem, run_id=rid, api_base=api_base)
        return cached_mem
    cached_disk = read_last_step_url(state_dir, run_id=rid, api_base=api_base)
    if cached_disk:
        return cached_disk
    base = (api_base or "").strip().rstrip("/")
    if not base or not key:
        return ""
    try:
        req = urllib.request.Request(
            f"{base}/runs/{rid}/share",
            data=b"{}",
            headers=_auth_headers(key, {"Content-Type": "application/json"}),
            method="POST",
        )
        share_timeout = min(max(timeout, 0.4), 1.5)
        with urllib.request.urlopen(req, timeout=share_timeout) as resp:
            raw = resp.read(65536).decode("utf-8", errors="replace")
        parsed = json.loads(raw or "{}")
        if isinstance(parsed, dict):
            step_url = str(parsed.get("step_url") or parsed.get("run_url") or "").strip()
            if step_url:
                _EXPORTED_STEP_URLS[rid] = step_url
                if state_dir:
                    save_last_step_url(state_dir, step_url, run_id=rid, api_base=base)
                return step_url
    except Exception:
        return ""
    return ""


__all__ = [
    "MAX_OTLP_ATTR_BYTES",
    "_batch_flock_nb",
    "_batch_flock_wait",
    "_batch_funlock",
    "_build_resource_attrs",
    "_collect_queued_batch_items",
    "_merge_resource_spans",
    "_post_otlp_resource_spans",
    "_session_meta_res_attrs",
    "_spawn_otel_batch_flusher_if_needed",
    "_stamp_span_hostname",
    "enqueue_otel_batch_spans",
    "ensure_step_url",
    "export_spans",
    "flush_otel_batch",
    "kv_list",
    "make_span",
    "otel_batch_dir",
    "otel_batch_max_spans",
    "otel_batch_window_sec",
    "resolve_otlp_client_from_hint",
    "resolve_otlp_client_name",
    "run_otel_batch_flusher",
]
