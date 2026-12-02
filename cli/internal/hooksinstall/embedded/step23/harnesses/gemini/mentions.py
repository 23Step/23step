"""Antigravity @mention metadata parsing, user prompt cleaning, and truncated-prompt equivalence."""

import os
import re


_AGY_MENTION_HEADER_RE = re.compile(r"^@\[(.+)\]\s+is\s+an?\s+\[([^\]]+)\]\s*:\s*$")


_AGY_FALLBACK_HEADER_RE = re.compile(r"^@\[(.+)\](?:\s*\([^)]*\))?\s*:\s*$")


_AGY_META_FIELD_RE = re.compile(r"^([A-Za-z][A-Za-z0-9 _-]{0,31}):(?:\s*(.*))?$")


_AGY_MULTILINE_KEYS = {
    "description",
    "content",
    "body",
    "snippet",
    "summary",
    "text",
    "diff",
    "transcript",
    "instructions",
    "preview",
}


_UNRESOLVED_AGY_MENTION_RE = re.compile(r"@\[[^\r\n]+?\]")


_AGY_TRUNCATED_SPAN_RE = re.compile(r"\n?<truncated \d+ bytes>\n?")


def _parse_agy_mentions_from_metadata(meta: str) -> list:
    if not isinstance(meta, str) or "@[" not in meta:
        return []
    lines = meta.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    in_section = False
    out = []
    cur = None
    reading_fields = False

    def _flush():
        nonlocal cur, reading_fields
        if cur is not None and cur.get("item"):
            out.append(cur)
        cur = None
        reading_fields = False

    for raw_ln in lines:
        trimmed = raw_ln.strip()
        if "mentioned some items in the form @[ITEM]" in trimmed:
            in_section = True
            continue
        m_hdr = _AGY_MENTION_HEADER_RE.match(trimmed)
        if m_hdr:
            _flush()
            in_section = True
            cur = {"item": m_hdr.group(1), "kind": m_hdr.group(2).strip(), "url": "", "uri": "", "title": "", "path": ""}
            reading_fields = True
            continue
        if in_section:
            m_fb = _AGY_FALLBACK_HEADER_RE.match(trimmed)
            if m_fb:
                _flush()
                cur = {"item": m_fb.group(1), "kind": "", "url": "", "uri": "", "title": "", "path": ""}
                reading_fields = True
                continue
        if cur is None or not reading_fields:
            continue
        if not trimmed:
            continue
        m_field = _AGY_META_FIELD_RE.match(raw_ln)
        if not m_field:
            reading_fields = False
            continue
        k = m_field.group(1).strip().lower()
        v = (m_field.group(2) or "").strip()
        if k in _AGY_MULTILINE_KEYS:
            reading_fields = False
            continue
        if k == "url" and not cur["url"]:
            cur["url"] = v
        elif k == "uri" and not cur["uri"]:
            cur["uri"] = v
        elif k in ("title", "name", "label") and not cur["title"]:
            cur["title"] = v
        elif k in ("path", "file", "filepath", "file_path", "relative_path") and not cur["path"]:
            cur["path"] = v
    _flush()
    return out


def _is_web_or_mail_href(u: str) -> bool:
    u = (u or "").strip()
    if not u or any(ch.isspace() for ch in u):
        return False
    low = u.lower()
    return low.startswith("https://") or low.startswith("http://") or low.startswith("mailto:")


def _escape_md_link_label(label: str) -> str:
    out = []
    i = 0
    while i < len(label):
        ch = label[i]
        if ch == "\\" and i + 1 < len(label):
            out.append(ch)
            out.append(label[i + 1])
            i += 2
            continue
        if ch in ("[", "]"):
            out.append("\\")
        out.append(ch)
        i += 1
    return "".join(out)


def _format_agy_mention(m: dict) -> str:
    item = (m.get("item") or "").strip()
    title = (m.get("title") or "").strip()
    label = item
    if title and label.endswith(":" + title):
        prefix = label[: -len(title) - 1]
        if prefix and not prefix.endswith("/") and not prefix.endswith(" "):
            label = f"{prefix}: {title}"
    href = (m.get("url") or "").strip()
    if not _is_web_or_mail_href(href) and _is_web_or_mail_href(m.get("uri") or ""):
        href = (m.get("uri") or "").strip()
    if _is_web_or_mail_href(href):
        if not label or label == href:
            label = title or href
        safe_href = href
        if safe_href.count("(") != safe_href.count(")"):
            safe_href = safe_href.replace("(", "%28").replace(")", "%29")
        return f"[{_escape_md_link_label(label)}]({safe_href})"
    path_val = (m.get("path") or "").strip()
    uri_val = (m.get("uri") or "").strip()
    if path_val or uri_val.lower().startswith("file://"):
        if not label:
            label = title or (os.path.basename(path_val) if path_val else "")
        if label and not any(ch in label for ch in " \t\r\n`"):
            return f"`{label}`"
        return label
    return label or title


def _resolve_agy_mentions(body: str, meta: str) -> str:
    if "@[" not in body or not (meta or "").strip():
        return body
    mentions = _parse_agy_mentions_from_metadata(meta)
    if not mentions:
        return body
    queues = {}
    last_by_item = {}
    keys = []
    for m in mentions:
        it = m["item"]
        if it not in last_by_item:
            keys.append(it)
        queues.setdefault(it, []).append(m)
        last_by_item[it] = m
    keys.sort(key=len, reverse=True)
    out = []
    i = 0
    while i < len(body):
        pos = body.find("@[", i)
        if pos < 0:
            out.append(body[i:])
            break
        out.append(body[i:pos])
        rest = body[pos + 2 :]
        matched_key = ""
        for k in keys:
            if rest.startswith(k + "]"):
                matched_key = k
                break
        if not matched_key:
            out.append("@[")
            i = pos + 2
            continue
        q = queues.get(matched_key) or []
        chosen = q.pop(0) if q else last_by_item[matched_key]
        out.append(_format_agy_mention(chosen))
        i = pos + 2 + len(matched_key) + 1
    return "".join(out)


def _canonical_mention_label(s: str) -> str:
    s = s.replace("\\[", "[").replace("\\]", "]").replace("\\\\", "\\").replace(": ", ":")
    return " ".join(s.split())


def _scan_inline_md_link(s: str, bracket_idx: int):
    if bracket_idx >= len(s) or s[bracket_idx] != "[":
        return None
    depth = 0
    close_b = -1
    k = bracket_idx
    while k < len(s):
        c = s[k]
        if c == "\\":
            k += 2
            continue
        if c == "[":
            depth += 1
        elif c == "]":
            depth -= 1
            if depth == 0:
                close_b = k
                break
        k += 1
    if close_b < 0 or close_b + 1 >= len(s) or s[close_b + 1] != "(":
        return None
    p_depth = 1
    p_idx = close_b + 2
    close_p = -1
    while p_idx < len(s):
        pc = s[p_idx]
        if pc == "\\":
            p_idx += 2
            continue
        if pc == "(":
            p_depth += 1
        elif pc == ")":
            p_depth -= 1
            if p_depth == 0:
                close_p = p_idx
                break
        p_idx += 1
    if close_p < 0:
        return None
    url_part = s[close_b + 2 : close_p].strip()
    if not url_part or any(ch.isspace() for ch in url_part):
        return None
    return s[bracket_idx + 1 : close_b], close_p + 1


def _normalize_prompt_mention_surface(s: str) -> str:
    out = []
    n = len(s)
    i = 0
    while i < n:
        if s[i] == "@" and i + 1 < n and s[i + 1] == "[":
            close_idx = s.find("]", i + 2)
            if close_idx > i + 2 and "\n" not in s[i + 2 : close_idx] and "\r" not in s[i + 2 : close_idx]:
                out.append(_canonical_mention_label(s[i + 2 : close_idx]))
                i = close_idx + 1
                continue
        if s[i] == "[":
            scanned = _scan_inline_md_link(s, i)
            if scanned is not None:
                out.append(_canonical_mention_label(scanned[0]))
                i = scanned[1]
                continue
        if s[i] == "`" and (i == 0 or s[i - 1] != "`") and i + 1 < n and s[i + 1] != "`":
            close_tick = s.find("`", i + 1)
            if close_tick > i + 1 and "\n" not in s[i + 1 : close_tick] and "`" not in s[i + 1 : close_tick]:
                if close_tick + 1 >= n or s[close_tick + 1] != "`":
                    out.append(_canonical_mention_label(s[i + 1 : close_tick]))
                    i = close_tick + 1
                    continue
        out.append(s[i])
        i += 1
    return " ".join("".join(out).split())


def _matches_agy_truncated_prompt(full: str, truncated: str) -> bool:
    if "<truncated " not in truncated or "<truncated " in full:
        return False
    matches = list(_AGY_TRUNCATED_SPAN_RE.finditer(truncated))
    if not matches:
        return False
    segs = []
    last = 0
    for m in matches:
        segs.append(truncated[last : m.start()])
        last = m.end()
    segs.append(truncated[last:])
    kept = sum(len(seg) for seg in segs)
    if kept < 16 or len(full) < kept:
        return False
    if not full.startswith(segs[0]) or not full.endswith(segs[-1]):
        return False
    pos = len(segs[0])
    end_limit = len(full) - len(segs[-1])
    for seg in segs[1:-1]:
        if not seg:
            continue
        idx = full.find(seg, pos, end_limit)
        if idx < 0:
            return False
        pos = idx + len(seg)
    return True


def same_user_prompt_text(a: str, b: str) -> bool:
    na = (a or "").replace("\r\n", "\n").replace("\r", "\n").strip()
    nb = (b or "").replace("\r\n", "\n").replace("\r", "\n").strip()
    if not na or not nb:
        return False
    if na == nb:
        return True
    ca = len(_UNRESOLVED_AGY_MENTION_RE.findall(na)) if "@[" in na else 0
    cb = len(_UNRESOLVED_AGY_MENTION_RE.findall(nb)) if "@[" in nb else 0
    if (ca > 0) != (cb > 0) or (ca > 0 and cb > 0 and ca != cb):
        if _normalize_prompt_mention_surface(na) == _normalize_prompt_mention_surface(nb):
            return True
    if _matches_agy_truncated_prompt(na, nb) or _matches_agy_truncated_prompt(nb, na):
        return True
    return False


def prefers_user_prompt_text(candidate: str, existing: str) -> bool:
    nc = (candidate or "").replace("\r\n", "\n").replace("\r", "\n").strip()
    ne = (existing or "").replace("\r\n", "\n").replace("\r", "\n").strip()
    if not same_user_prompt_text(nc, ne):
        return False
    if _matches_agy_truncated_prompt(nc, ne):
        return True
    if _matches_agy_truncated_prompt(ne, nc):
        return False
    cc = len(_UNRESOLVED_AGY_MENTION_RE.findall(nc)) if "@[" in nc else 0
    ce = len(_UNRESOLVED_AGY_MENTION_RE.findall(ne)) if "@[" in ne else 0
    return cc < ce


def parse_system_messages(raw_text: str) -> list:
    s = raw_text or ""
    if not s.strip():
        return []
    blocks = re.findall(r"<SYSTEM_MESSAGE>\s*(.*?)\s*</SYSTEM_MESSAGE>", s, flags=re.DOTALL)
    body = "\n".join(blocks).strip() if blocks else s.strip()
    if not body:
        return []
    parts = re.split(r"(?m)(?=^\[Message\]\s+)", body)
    out = []
    for part in parts:
        chunk = part.strip()
        if not chunk:
            continue
        if chunk.startswith("[Message]"):
            m_sender = re.search(r"\bsender=([^\s]+)", chunk)
            m_ts = re.search(r"\btimestamp=([^\s]+)", chunk)
            m_content = re.search(r"\bcontent=(.*)$", chunk, flags=re.DOTALL)
            out.append(
                {
                    "sender": m_sender.group(1).strip() if m_sender else "",
                    "timestamp": m_ts.group(1).strip() if m_ts else "",
                    "content": m_content.group(1).strip() if m_content else chunk,
                }
            )
        else:
            out.append({"sender": "", "timestamp": "", "content": chunk})
    return out
