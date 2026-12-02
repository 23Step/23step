"""Local image discovery, PNG conversion, path normalization, and reference extraction."""

import json
import os
import re
import shutil
import subprocess
import time
import urllib.parse


ARTIFACT_IMAGE_EXTS = (".png", ".jpg", ".jpeg", ".webp", ".gif")


ARTIFACT_SKIP_DIRS = (".system_generated", "scratch", "node_modules", "__pycache__")


ARTIFACT_MAX_PER_TURN = 12


def artifact_png_bytes(path: str) -> bytes:
    """PNG bytes for an image artifact. Non-PNG files are converted via sips
    (macOS), Pillow, ImageMagick, or ffmpeg when available."""
    with open(path, "rb") as f:
        data = f.read()
    if data[:8] == b"\x89PNG\r\n\x1a\n":
        return data
    try:
        import io
        from PIL import Image  # type: ignore

        with Image.open(io.BytesIO(data)) as im:
            buf = io.BytesIO()
            im.save(buf, format="PNG")
            out = buf.getvalue()
            if out[:8] == b"\x89PNG\r\n\x1a\n":
                return out
    except Exception:
        pass

    tmp = os.path.join("/tmp", f"s23-art-{os.getpid()}-{int(time.time() * 1000)}.png")
    converters = []
    sips = shutil.which("sips")
    if sips:
        converters.append([sips, "-s", "format", "png", path, "--out", tmp])
    for magick_bin in ("magick", "convert"):
        found = shutil.which(magick_bin)
        if found:
            converters.append([found, f"{path}[0]", f"png:{tmp}"])
            break
    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg:
        converters.append([ffmpeg, "-y", "-v", "error", "-i", path, "-frames:v", "1", tmp])

    for cmd in converters:
        try:
            subprocess.run(
                cmd,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                timeout=8.0,
                check=False,
            )
            if os.path.isfile(tmp):
                with open(tmp, "rb") as f:
                    out = f.read()
                if out[:8] == b"\x89PNG\r\n\x1a\n":
                    return out
        except Exception:
            continue
        finally:
            try:
                if os.path.exists(tmp):
                    os.remove(tmp)
            except Exception:
                pass
    return b""


def normalize_local_image_path(raw_ref: str) -> str:
    if not isinstance(raw_ref, str):
        return ""
    s = raw_ref.strip().strip("'\"`<>")
    if not s:
        return ""
    low = s.lower()
    if low.startswith(("http://", "https://", "data:", "blob:", "step23-img://", "conversation://")):
        return ""
    if low.startswith("file://"):
        s = s[7:]
        if s.lower().startswith("localhost/"):
            s = s[9:]
        for sep in ("#", "?"):
            if sep in s:
                s = s.split(sep, 1)[0]
        s = urllib.parse.unquote(s)
    else:
        for sep in ("#L",):
            if sep in s:
                s = s.split(sep, 1)[0]
    s = s.rstrip(".,;:)]>'\"`")
    if not s or not s.lower().endswith(ARTIFACT_IMAGE_EXTS):
        return ""
    expanded = os.path.abspath(os.path.expanduser(s))
    parts = set(expanded.split(os.sep))
    if parts & {".git", ".system_generated", "scratch", "node_modules", "__pycache__"}:
        return ""
    if not os.path.isfile(expanded):
        return ""
    return expanded


def extract_image_refs_from_text(text: str, markdown_only: bool = False) -> list:
    if not isinstance(text, str) or not text:
        return []
    refs = []
    # Markdown image embeds: ![alt](path) or ![alt](<path>) or ![alt](path "title")
    for m in re.finditer(r"!\[[^\]]*\]\(\s*(?:<([^>\r\n]+)>|([^\s)\r\n]+))(?:\s+['\"][^'\"]*['\"])?\s*\)", text):
        cand = m.group(1) or m.group(2) or ""
        if cand:
            refs.append((cand, True))
    # HTML <img src="...">
    for m in re.finditer(r"<img\b[^>]*?\bsrc=['\"]([^'\"]+)['\"]", text, flags=re.IGNORECASE):
        refs.append((m.group(1), True))
    # Clickable markdown links pointing into Antigravity brain/ artifact folders
    for m in re.finditer(r"\[[^\]]+\]\(\s*((?:file://)?[^)\s\r\n]*?/brain/[^)\s\r\n]+?\.(?:png|jpe?g|webp|gif))(?:#[^)]*)?\s*\)", text, flags=re.IGNORECASE):
        refs.append((m.group(1), False))

    if markdown_only:
        return refs

    # Explicit tool save messages (e.g. "Generated image is saved at /path/to/img.jpg.")
    for m in re.finditer(
        r"(?:saved at|saved to|wrote|written to|generated at|created at|output(?:ted)? to)\s+['\"`]?((?:file://|~|/)[^\r\n'\"`]+?\.(?:png|jpe?g|webp|gif))(?=['\"`\s.,;:)\]>]|$)",
        text,
        flags=re.IGNORECASE,
    ):
        refs.append((m.group(1), False))
    # file:// URIs
    for m in re.finditer(r"(file:///[^\s'\"`<>()\[\]{}]+?\.(?:png|jpe?g|webp|gif))", text, flags=re.IGNORECASE):
        refs.append((m.group(1), False))
    # Quoted local image paths (supports spaces)
    for m in re.finditer(r"['\"`]((?:~|/|\./|\.\./)[^'\"`\r\n]+?\.(?:png|jpe?g|webp|gif))['\"`]", text, flags=re.IGNORECASE):
        refs.append((m.group(1), False))
    # Unquoted local image paths
    for m in re.finditer(
        r"(?<![A-Za-z0-9_:/])((?:~|/|\./)[^\s'\"`<>()\[\]{};,&|]+?\.(?:png|jpe?g|webp|gif))(?=[.,;:)\]>'\"`\s]|$)",
        text,
        flags=re.IGNORECASE,
    ):
        refs.append((m.group(1), False))
    return refs


def extract_image_refs_from_obj(obj, out: list, depth: int = 0) -> None:
    if depth > 6 or obj is None:
        return
    if isinstance(obj, dict):
        uri = obj.get("uri")
        mime = str(obj.get("mime_type") or obj.get("mimeType") or "").lower()
        if isinstance(uri, str) and (mime.startswith("image/") or uri.lower().endswith(ARTIFACT_IMAGE_EXTS)):
            out.append(uri)
        for v in obj.values():
            extract_image_refs_from_obj(v, out, depth + 1)
        return
    if isinstance(obj, list):
        for item in obj[:50]:
            extract_image_refs_from_obj(item, out, depth + 1)
        return
    if isinstance(obj, str):
        s = obj.strip()
        if not s:
            return
        if (s.startswith(("\"", "[")) and len(s) < 8192):
            try:
                decoded = json.loads(s)
                if decoded != obj:
                    extract_image_refs_from_obj(decoded, out, depth + 1)
                    return
            except Exception:
                pass
        if s.lower().endswith(ARTIFACT_IMAGE_EXTS) or s.lower().startswith("file://"):
            out.append(s)


def current_turn_steps(steps: list) -> list:
    if not steps:
        return []
    last_user_idx = -1
    for i, st in enumerate(steps):
        if st.get("type") in ("USER_INPUT", "user"):
            last_user_idx = i
    return steps[last_user_idx + 1 :] if last_user_idx >= 0 else steps[-20:]
