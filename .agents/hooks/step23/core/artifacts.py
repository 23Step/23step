"""Screenshot and artifact image deduplication and upload to the active step."""

from datetime import datetime, timezone
import base64
import json
import os
import re
import time
import urllib.error
import urllib.parse
import urllib.request

from step23.core.artifact_images import (
    ARTIFACT_IMAGE_EXTS,
    ARTIFACT_MAX_PER_TURN,
    ARTIFACT_SKIP_DIRS,
    artifact_png_bytes,
    current_turn_steps,
    extract_image_refs_from_obj,
    extract_image_refs_from_text,
    normalize_local_image_path,
)
from step23.core.auth import _auth_headers
from step23.core.markers import read_session_start, read_turn_start
from step23.core.paths import repo_root_dir
from step23.core.state import _endpoint_state_dir
from step23.core.transcript import extract_tool_info
from step23.core.utils import first_str, resolve_hostname, stringify


def artifact_dir_for(payload: dict, raw_session: str) -> str:
    """Antigravity keeps artifacts in <appDataDir>/brain/<conversation-id>/."""
    tp = first_str(payload, ("transcriptPath", "transcript_path"))
    if tp:
        p = os.path.abspath(os.path.expanduser(tp))
        marker = os.sep + ".system_generated" + os.sep
        if marker in p:
            d = p.split(marker, 1)[0]
            if os.path.isdir(d):
                return d
    explicit = os.environ.get("STEP23_ARTIFACT_DIR", "").strip()
    if explicit and os.path.isdir(os.path.expanduser(explicit)):
        return os.path.expanduser(explicit)
    conv = first_str(payload, ("conversationId", "conversation_id")) or raw_session
    if conv and conv != "unknown":
        for root_name in ("antigravity", "antigravity-cli", "antigravity-ide"):
            d = os.path.expanduser(os.path.join("~", ".gemini", root_name, "brain", conv))
            if os.path.isdir(d):
                return d
    return ""


def upload_cli_screenshots(api_base: str, key: str, run_id: str, state_dir: str, tool_args: str, timeout: float) -> None:
    if not api_base or not key or not run_id or not tool_args:
        return
    matches = re.findall(r"--screenshot(?:=|\s+)['\"]?([^\s'\";&|]+\.png)['\"]?", tool_args, flags=re.IGNORECASE)
    if not matches:
        return
    seen_path = os.path.join(state_dir, "cli_shots.json")
    seen = {}
    try:
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        if os.path.isfile(seen_path):
            with open(seen_path, "r", encoding="utf-8") as f:
                loaded = json.load(f)
                if isinstance(loaded, dict):
                    seen = loaded
    except Exception:
        seen = {}
    seq = int(seen.get("_seq") or 0)
    now = time.time()
    changed = False
    for raw_path in matches[:5]:
        path = os.path.abspath(os.path.expanduser(raw_path))
        try:
            st = os.stat(path)
            if st.st_size < 64 or st.st_size > 20 * 1024 * 1024 or (now - st.st_mtime) > 120:
                continue
            sig = f"{st.st_mtime_ns}:{st.st_size}"
            if seen.get(path) == sig:
                continue
            with open(path, "rb") as f:
                png_bytes = f.read()
            if png_bytes[:8] != b"\x89PNG\r\n\x1a\n":
                continue
            seq += 1
            ts_iso = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
            frame_body = {
                "seq": seq,
                "branch": "cli",
                "trigger": "timer",
                "ts": ts_iso,
                "x": 0,
                "y": 0,
                "window_title": os.path.basename(path)[:300] or "screenshot",
                "app": "Chrome",
            }
            host = resolve_hostname()
            if host:
                frame_body["hostname"] = host
            frame_req = urllib.request.Request(
                f"{api_base}/runs/{run_id}/frames",
                data=json.dumps(frame_body).encode("utf-8"),
                headers=_auth_headers(key, {"Content-Type": "application/json"}),
                method="POST",
            )
            with urllib.request.urlopen(frame_req, timeout=timeout) as resp:
                up = json.loads(resp.read().decode("utf-8"))
            upload_url = str(up.get("upload_url") or "").strip()
            if not upload_url:
                continue
            put_req = urllib.request.Request(
                upload_url,
                data=png_bytes,
                headers={"Content-Type": "image/png", "x-goog-if-generation-match": "0"},
                method="PUT",
            )
            with urllib.request.urlopen(put_req, timeout=max(timeout, 5.0)) as resp:
                resp.read()
            seen[path] = sig
            seen["_seq"] = seq
            changed = True
        except Exception:
            continue
    if changed:
        try:
            with open(seen_path, "w", encoding="utf-8") as f:
                json.dump(seen, f)
        except Exception:
            pass


def load_seen_artifacts(state_dir: str) -> dict:
    if not state_dir:
        return {}
    seen_path = os.path.join(_endpoint_state_dir(state_dir), "artifacts.json")
    try:
        if os.path.isfile(seen_path):
            with open(seen_path, "r", encoding="utf-8") as f:
                loaded = json.load(f)
                if isinstance(loaded, dict):
                    return loaded
    except Exception:
        pass
    return {}


def save_seen_artifacts(state_dir: str, seen: dict) -> None:
    if not state_dir:
        return
    try:
        base = _endpoint_state_dir(state_dir)
        os.makedirs(base, mode=0o700, exist_ok=True)
        seen_path = os.path.join(base, "artifacts.json")
        tmp = f"{seen_path}.tmp.{os.getpid()}"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(seen, f)
        os.chmod(tmp, 0o600)
        os.replace(tmp, seen_path)
    except Exception:
        pass


def artifact_display_name(path: str, art_dir: str = "") -> str:
    abs_path = os.path.abspath(path)
    if art_dir:
        try:
            abs_art = os.path.abspath(art_dir)
            if os.path.commonpath([abs_art, abs_path]) == abs_art:
                rel = os.path.relpath(abs_path, abs_art)
                if rel and rel != "." and not rel.startswith(".."):
                    return rel
        except Exception:
            pass
    try:
        root = repo_root_dir()
        if root and os.path.commonpath([root, abs_path]) == root:
            rel = os.path.relpath(abs_path, root)
            if rel and not rel.startswith("..") and not rel.startswith(".") and len(rel) <= 160:
                return rel
    except Exception:
        pass
    return os.path.basename(abs_path) or "image.png"


def post_artifact_file(
    api_base: str,
    key: str,
    run_id: str,
    path: str,
    kind: str,
    mtime: float,
    art_dir: str,
    timeout: float,
) -> bool:
    name = artifact_display_name(path, art_dir)
    ts_iso = datetime.fromtimestamp(mtime, timezone.utc).isoformat().replace("+00:00", "Z")
    body = {"name": name, "kind": kind, "ts": ts_iso}
    host = resolve_hostname()
    if host:
        body["hostname"] = host
    try:
        if kind == "markdown":
            with open(path, "r", encoding="utf-8", errors="replace") as f:
                text = f.read(256 * 1024)
            if not text.strip():
                return False
            body["text"] = text
        else:
            png_bytes = artifact_png_bytes(path)
            if not png_bytes:
                return False
            body["png"] = base64.b64encode(png_bytes).decode("ascii")
        req = urllib.request.Request(
            f"{api_base}/runs/{run_id}/artifacts",
            data=json.dumps(body).encode("utf-8"),
            headers=_auth_headers(key, {"Content-Type": "application/json"}),
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=max(timeout, 10.0)) as resp:
            resp.read()
        return True
    except Exception:
        return False


def upload_candidate_images(
    api_base: str,
    key: str,
    run_id: str,
    state_dir: str,
    art_dir: str,
    candidates: list,
    timeout: float,
) -> None:
    """Upload deduplicated (mtime, path, sig) image candidates to the active step."""
    if not api_base or not key or not run_id or not candidates:
        return
    seen = load_seen_artifacts(state_dir)
    cli_seen = {}
    try:
        cli_path = os.path.join(state_dir, "cli_shots.json")
        if os.path.isfile(cli_path):
            with open(cli_path, "r", encoding="utf-8") as f:
                loaded = json.load(f)
                if isinstance(loaded, dict):
                    cli_seen = loaded
    except Exception:
        cli_seen = {}

    changed = False
    uploaded = 0
    for mtime, path, sig in candidates:
        if uploaded >= ARTIFACT_MAX_PER_TURN:
            break
        if seen.get(path) == sig or cli_seen.get(path) == sig:
            continue
        if post_artifact_file(api_base, key, run_id, path, "image", mtime, art_dir, timeout):
            seen[path] = sig
            changed = True
            uploaded += 1
    if changed:
        save_seen_artifacts(state_dir, seen)


def upload_tool_images(
    api_base: str,
    key: str,
    run_id: str,
    state_dir: str,
    payload: dict,
    steps: list,
    art_dir: str,
    timeout: float,
) -> None:
    """Upload images newly generated or written by a tool execution (e.g. generate_image)."""
    if not api_base or not key or not run_id:
        return
    tool_name, _, tool_args = extract_tool_info(payload)
    t_low = (tool_name or "").strip().lower()
    is_read_tool = t_low in ("read_file", "view_file", "read_resource", "afterreadfile")
    if is_read_tool:
        return

    raw_refs = []
    for k in ("toolCall", "tool_call", "tool_input", "toolInput", "toolResponse", "tool_response", "toolOutput", "tool_output", "result", "output"):
        if k in payload and payload[k] is not None:
            extract_image_refs_from_obj(payload[k], raw_refs)

    texts = [tool_args]
    has_payload_result = False
    for k in ("toolResponse", "tool_response", "toolOutput", "tool_output", "result", "output"):
        if k in payload and payload[k] is not None:
            texts.append(stringify(payload[k]))
            has_payload_result = True
            break

    window = current_turn_steps(steps)
    if not has_payload_result and window:
        for st in reversed(window):
            if st.get("type") == "GENERIC":
                if first_str(st, ("content",)):
                    texts.append(first_str(st, ("content",)))
                extract_image_refs_from_obj(st.get("media"), raw_refs)
                break

    for txt in texts:
        for ref, _ in extract_image_refs_from_text(txt, markdown_only=False):
            raw_refs.append(ref)

    if not raw_refs:
        return

    now = time.time()
    is_gen_tool = any(tag in t_low for tag in ("generate_image", "edit_image", "create_image", "image_gen"))
    min_mtime = (
        read_session_start(state_dir) - 5.0
        if is_gen_tool
        else max(read_turn_start(state_dir) - 2.0, now - 300.0)
    )

    seen_paths = set()
    candidates = []
    for raw_ref in raw_refs:
        path = normalize_local_image_path(raw_ref)
        if not path or path in seen_paths:
            continue
        seen_paths.add(path)
        try:
            st = os.stat(path)
        except Exception:
            continue
        if st.st_size < 64 or st.st_size > 30 * 1024 * 1024:
            continue
        in_brain = (os.sep + "brain" + os.sep) in path
        cutoff = (read_session_start(state_dir) - 5.0) if in_brain else min_mtime
        if st.st_mtime < cutoff:
            continue
        candidates.append((st.st_mtime, path, f"{st.st_mtime_ns}:{st.st_size}"))

    candidates.sort()
    upload_candidate_images(api_base, key, run_id, state_dir, art_dir, candidates, timeout)


def upload_response_images(
    api_base: str,
    key: str,
    run_id: str,
    state_dir: str,
    payload: dict,
    steps: list,
    art_dir: str,
    timeout: float,
) -> None:
    """Upload local images embedded in the assistant's response or attached as fresh turn media."""
    if not api_base or not key or not run_id:
        return
    refs = []
    session_cutoff = read_session_start(state_dir) - 5.0
    window = current_turn_steps(steps)
    prev_was_read = False
    for st in window:
        stype = st.get("type")
        if stype == "PLANNER_RESPONSE":
            tcs = st.get("tool_calls") or []
            prev_was_read = bool(tcs) and all(
                first_str(tc, ("name", "tool_name", "toolName")).lower() in ("read_file", "view_file", "read_resource")
                for tc in tcs
                if isinstance(tc, dict)
            )
            content = first_str(st, ("content",))
            if content:
                refs.extend(extract_image_refs_from_text(content, markdown_only=True))
        elif stype == "assistant" and isinstance(st.get("message"), dict):
            prev_was_read = False
            content_list = st["message"].get("content")
            if isinstance(content_list, list):
                for item in content_list:
                    if isinstance(item, dict) and item.get("type") == "text" and first_str(item, ("text",)):
                        refs.extend(extract_image_refs_from_text(first_str(item, ("text",)), markdown_only=True))
            elif isinstance(content_list, str) and content_list.strip():
                refs.extend(extract_image_refs_from_text(content_list, markdown_only=True))
        elif stype == "GENERIC" and not prev_was_read:
            media_uris = []
            extract_image_refs_from_obj(st.get("media"), media_uris)
            for uri in media_uris:
                refs.append((uri, False))
            gen_text = first_str(st, ("content",))
            if gen_text and "saved at " in gen_text.lower():
                refs.extend(extract_image_refs_from_text(gen_text, markdown_only=False))

    resp_text = first_str(
        payload,
        ("prompt_response", "promptResponse", "response", "output", "lastAssistantMessage", "last_assistant_message", "text"),
    )
    if not resp_text and isinstance(payload.get("response"), dict):
        resp_text = first_str(payload["response"], ("text", "output_text", "content"))
    if not resp_text and isinstance(payload.get("llm_response"), dict):
        resp_text = first_str(payload["llm_response"], ("text", "content", "response"))
    if resp_text:
        refs.extend(extract_image_refs_from_text(resp_text, markdown_only=True))

    if not refs:
        return

    seen_paths = set()
    candidates = []
    for raw_ref, is_explicit_embed in refs:
        path = normalize_local_image_path(raw_ref)
        if not path or path in seen_paths:
            continue
        seen_paths.add(path)
        try:
            st = os.stat(path)
        except Exception:
            continue
        if st.st_size < 64 or st.st_size > 30 * 1024 * 1024:
            continue
        if not is_explicit_embed and st.st_mtime < session_cutoff:
            continue
        candidates.append((st.st_mtime, path, f"{st.st_mtime_ns}:{st.st_size}"))

    candidates.sort()
    upload_candidate_images(api_base, key, run_id, state_dir, art_dir, candidates, timeout)


def upload_artifacts(
    api_base: str,
    key: str,
    run_id: str,
    state_dir: str,
    art_dir: str,
    timeout: float,
    images_only: bool = False,
) -> None:
    """Upload markdown and image artifacts written during this session as frames.

    Each file is sent once per content version (mtime + size). Markdown is
    rendered into pages by the server; images are sent as PNG.
    """
    if not api_base or not key or not run_id or not art_dir or not os.path.isdir(art_dir):
        return
    since = read_session_start(state_dir) - 5.0
    seen = load_seen_artifacts(state_dir)
    candidates = []
    for root, dirs, files in os.walk(art_dir):
        dirs[:] = [d for d in dirs if not d.startswith(".") and d not in ARTIFACT_SKIP_DIRS]
        for name in files:
            if name.startswith("."):
                continue
            low = name.lower()
            if low.endswith(".md"):
                if images_only:
                    continue
                kind = "markdown"
            elif low.endswith(ARTIFACT_IMAGE_EXTS):
                kind = "image"
            else:
                continue
            path = os.path.abspath(os.path.join(root, name))
            try:
                st = os.stat(path)
            except Exception:
                continue
            if st.st_mtime < since or st.st_size == 0 or st.st_size > 30 * 1024 * 1024:
                continue
            sig = f"{st.st_mtime_ns}:{st.st_size}"
            if seen.get(path) == sig:
                continue
            candidates.append((st.st_mtime, path, kind, sig))
    candidates.sort()
    changed = False
    for mtime, path, kind, sig in candidates[:ARTIFACT_MAX_PER_TURN]:
        if post_artifact_file(api_base, key, run_id, path, kind, mtime, art_dir, timeout):
            seen[path] = sig
            changed = True
    if changed:
        save_seen_artifacts(state_dir, seen)


__all__ = [
    "ARTIFACT_IMAGE_EXTS",
    "ARTIFACT_MAX_PER_TURN",
    "ARTIFACT_SKIP_DIRS",
    "artifact_dir_for",
    "artifact_display_name",
    "artifact_png_bytes",
    "current_turn_steps",
    "extract_image_refs_from_obj",
    "extract_image_refs_from_text",
    "load_seen_artifacts",
    "normalize_local_image_path",
    "post_artifact_file",
    "save_seen_artifacts",
    "upload_artifacts",
    "upload_candidate_images",
    "upload_cli_screenshots",
    "upload_response_images",
    "upload_tool_images",
]
