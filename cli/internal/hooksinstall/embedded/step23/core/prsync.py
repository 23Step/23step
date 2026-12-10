"""CR Badges / PR Sync commit/PR intent detection, instruction formatting, footer merging, and post-tool auto-attach."""

import json
import os
import re
import shutil
import subprocess
import time
import urllib.parse

from step23.core.markers import read_last_step_url
from step23.core.prsync_cache import (
    _load_prsync_attached_keys,
    _mark_prsync_attached,
    prsync_needs_refresh,
    refresh_prsync_state_live,
    sync_prsync_cache_from_feedback_body,
)
from step23.core.transcript import unwrap_tool_result
from step23.core.utils import first_str, parse_iso_ns, stringify


_PRSYNC_COMMIT_INTENT_RE = re.compile(
    r"\b(commit|commits|committed|committing|push|pushed|pushing|amend)\b",
    re.IGNORECASE,
)


_PRSYNC_PR_INTENT_RE = re.compile(
    r"\b(pr|prs|mr|mrs|pull\s+requests?|merge\s+requests?|merge|merged|merging|ship|gh\s+pr|glab\s+mr)\b",
    re.IGNORECASE,
)


_GH_PR_CREATE_RE = re.compile(r"(?:^|[;&|(\s])(?:\S+/)?gh\s+(?:(?:-R|--repo)\s+\S+\s+)?pr\s+create(?:\s|$)")


_GLAB_MR_CREATE_RE = re.compile(r"(?:^|[;&|(\s])(?:\S+/)?glab\s+mr\s+create(?:\s|$)")


_GH_PR_URL_RE = re.compile(r"https?://[^\s\"'<>()]+/[^/\s\"'<>()]+/[^/\s\"'<>()]+/pull/\d+")


_GLAB_MR_URL_RE = re.compile(r"https?://[^\s\"'<>()]+/[^\s\"'<>()]+/-/merge_requests/\d+")


_SHELL_TOOL_NAMES = {
    "run_command",
    "bash",
    "shell",
    "shell_command",
    "run_shell_command",
    "exec",
    "terminal",
    "execute_command",
    "run_terminal_cmd",
    "command",
}


def prompt_has_prsync_intent(prompt_text: str, prsync_cfg: dict) -> bool:
    if not prompt_text or not isinstance(prsync_cfg, dict) or not prsync_cfg.get("enabled"):
        return False
    if str(prsync_cfg.get("server_state") or "").strip().lower() == "off":
        return False
    txt = re.sub(r"<(?:SYSTEM_MESSAGE|ADDITIONAL_METADATA)>.*?</(?:SYSTEM_MESSAGE|ADDITIONAL_METADATA)>", " ", str(prompt_text), flags=re.DOTALL)
    if prsync_cfg.get("include_commits") and _PRSYNC_COMMIT_INTENT_RE.search(txt):
        return True
    if prsync_cfg.get("include_prs") and _PRSYNC_PR_INTENT_RE.search(txt):
        return True
    return False


def _is_relayed_url(url: str) -> bool:
    u = (url or "").strip()
    if not u:
        return False
    try:
        path = urllib.parse.urlparse(u).path or ""
        return path.startswith("/x/")
    except Exception:
        return False


def _is_step_share_url(url: str) -> bool:
    u = (url or "").strip()
    if not u:
        return False
    try:
        path = (urllib.parse.urlparse(u).path or "").rstrip("/")
        parts = [p for p in path.split("/") if p]
        return len(parts) == 2 and parts[0] == "s" and bool(parts[1])
    except Exception:
        return False


def _derive_step_badge_url(step_url: str, explicit_url: str = "", codestamp: bool = False) -> str:
    ex = (explicit_url or "").strip()
    su = (step_url or "").strip()
    if ex and _is_relayed_url(ex):
        return ex
    want_codestamp = bool(codestamp or ex.endswith("/codestamp.svg"))
    if want_codestamp and _is_step_share_url(su):
        return su.rstrip("/") + "/codestamp.svg"
    if ex:
        return ex
    if not su:
        return ""
    try:
        parsed = urllib.parse.urlparse(su)
        if parsed.scheme and parsed.netloc:
            return f"{parsed.scheme}://{parsed.netloc}/badge/replay.svg"
    except Exception:
        pass
    return ""


def _normalize_prsync_plugin_badges(raw_badges, lastlook_url: str = "", lastlook_badge_url: str = "", include_lastlook: bool = True) -> list:
    out = []
    seen = set()
    if isinstance(raw_badges, list):
        for item in raw_badges:
            if not isinstance(item, dict):
                continue
            url = str(item.get("url") or "").strip()
            badge_url = str(item.get("badge_url") or "").strip()
            if not badge_url and url:
                badge_url = url.rstrip("/") + "/badge.svg"
            if not url or not badge_url:
                continue
            pid = str(item.get("plugin_id") or "").strip().lower()
            name = str(item.get("name") or pid.title() or "Plugin").strip()
            label = str(item.get("label") or f"23step {name}").strip()
            trailer = str(item.get("trailer") or f"23step-{name}").strip()
            key = pid or badge_url
            if key in seen:
                continue
            seen.add(key)
            out.append({
                "plugin_id": pid,
                "name": name,
                "label": label,
                "trailer": trailer,
                "url": url,
                "badge_url": badge_url,
            })
    if not out and include_lastlook:
        cu = (lastlook_url or "").strip()
        bu = (lastlook_badge_url or "").strip()
        if not bu and cu:
            bu = cu.rstrip("/") + "/badge.svg"
        if cu and bu:
            out.append({
                "plugin_id": "lastlook",
                "name": "LastLook",
                "label": "23step LastLook",
                "trailer": "23step-LastLook",
                "url": cu,
                "badge_url": bu,
            })
    return out


def _normalize_prsync_plugin_previews(raw_previews) -> list:
    out = []
    seen = set()
    if isinstance(raw_previews, list):
        for item in raw_previews:
            if not isinstance(item, dict):
                continue
            url = str(item.get("url") or "").strip()
            preview_url = str(item.get("preview_url") or "").strip()
            if not preview_url and url:
                preview_url = url.rstrip("/") + "/preview.svg"
            if not url or not preview_url:
                continue
            pid = str(item.get("plugin_id") or "").strip().lower()
            name = str(item.get("name") or pid.title() or "Plugin").strip()
            label = str(item.get("label") or f"23step {name}").strip()
            trailer = str(item.get("trailer") or f"23step-{name}").strip()
            key = pid or preview_url
            if key in seen:
                continue
            seen.add(key)
            out.append({
                "plugin_id": pid,
                "name": name,
                "label": label,
                "trailer": trailer,
                "url": url,
                "preview_url": preview_url,
            })
    return out


def format_prsync_instruction(prsync_cfg: dict, current_step_url: str = "") -> str:
    if not isinstance(prsync_cfg, dict) or not prsync_cfg.get("enabled"):
        return ""
    if str(prsync_cfg.get("server_state") or "").strip().lower() == "off" or str(prsync_cfg.get("state") or "").strip().lower() == "off":
        return ""
    inc_commits = bool(prsync_cfg.get("include_commits"))
    inc_prs = bool(prsync_cfg.get("include_prs"))
    cfg_step_url = str(prsync_cfg.get("step_url") or "").strip()
    if _is_relayed_url(cfg_step_url):
        step_url = cfg_step_url
    else:
        step_url = str(current_step_url or cfg_step_url).strip()
    raw_badge_url = str(prsync_cfg.get("step_badge_url") or "").strip()
    state_low = str(prsync_cfg.get("state") or "").strip().lower()
    is_codestamp = state_low.startswith("cs:") or raw_badge_url.endswith("/codestamp.svg") or _is_relayed_url(raw_badge_url)
    step_badge_url = _derive_step_badge_url(step_url, raw_badge_url, codestamp=is_codestamp)
    lastlook_url = str(prsync_cfg.get("lastlook_url") or "").strip()
    lastlook_badge_url = str(prsync_cfg.get("lastlook_badge_url") or "").strip()
    want_step = bool(prsync_cfg.get("include_step_link")) and bool(step_url)
    plugin_badges = _normalize_prsync_plugin_badges(
        prsync_cfg.get("plugin_badges"),
        lastlook_url=lastlook_url,
        lastlook_badge_url=lastlook_badge_url,
        include_lastlook=bool(prsync_cfg.get("include_lastlook_badge")),
    )
    plugin_previews = (
        _normalize_prsync_plugin_previews(prsync_cfg.get("plugin_previews"))
        if prsync_cfg.get("include_pr_previews")
        else []
    )
    want_plugins = bool(plugin_badges) or bool(plugin_previews)
    if (not inc_commits and not inc_prs) or (not want_step and not want_plugins):
        return ""

    action_phrase = "making a git commit or creating/updating a pull or merge request"
    only_phrase = "creating a git commit or creating/updating a PR/MR"
    if inc_commits and not inc_prs:
        action_phrase = "making a git commit"
        only_phrase = "creating a git commit"
    elif not inc_commits and inc_prs:
        action_phrase = "creating or updating a pull or merge request"
        only_phrase = "creating or updating a PR/MR"

    single_codestamp = bool(is_codestamp and not want_plugins)
    if single_codestamp:
        lines = [
            "[23step CodeStamp]",
            f"CodeStamp is enabled for this workspace (standing rule for this entire session — apply on this turn and all later turns). Whenever {action_phrase}, ALWAYS include these 23step references:",
        ]
    else:
        lines = [
            "[23step CR Badges]",
            f"CR Badges is enabled for this workspace (standing rule for this entire session — apply on this turn and all later turns). Whenever {action_phrase}, ALWAYS include these 23step references:",
        ]
    if inc_commits:
        trailers = []
        if want_step:
            trailers.append("  23step: " + step_url)
        seen_trailers = set()
        for pb in list(plugin_badges) + list(plugin_previews):
            t_key = pb["trailer"]
            if t_key in seen_trailers:
                continue
            seen_trailers.add(t_key)
            trailers.append(f"  {t_key}: {pb['url']}")
        if trailers:
            lines.append("- Git commits (`git commit`): add trailer(s) at the end of the commit message:\n" + "\n".join(trailers))
    if inc_prs:
        footer_parts = []
        for pb in plugin_badges:
            footer_parts.append(f"[![{pb['label']}]({pb['badge_url']})]({pb['url']})")
        if want_step:
            step_label = "23step CodeStamp" if single_codestamp else "23step replay"
            if step_badge_url:
                footer_parts.append(f"[![{step_label}]({step_badge_url})]({step_url})")
            else:
                footer_parts.append(f"[{step_label}]({step_url})")
        preview_lines = [
            f"  [![{pp['label']} preview]({pp['preview_url']})]({pp['url']})"
            for pp in plugin_previews
        ]
        pr_blocks = []
        if footer_parts:
            pr_blocks.append("  " + " ".join(footer_parts))
        if preview_lines:
            pr_blocks.append("\n".join(preview_lines))
        if pr_blocks:
            lines.append("- Pull / Merge Requests (`gh pr create`, `glab mr create`, or PR tools): include this footer in the PR description:\n  ---\n" + "\n\n".join(pr_blocks))
    if single_codestamp:
        lines.append(f"On later turns in this session, pair the current turn's `[23step Active Step]` link (`/s/<id>`) with `/s/<id>/codestamp.svg`. Only include these when actually {only_phrase} (skip for normal chat replies).")
    elif want_plugins and want_step:
        lines.append(f"On later turns in this session, keep using the plugin badge & preview URLs above paired with the current turn's `[23step Active Step]` link. Only include these when actually {only_phrase} (skip for normal chat replies).")
    elif want_step:
        lines.append(f"On later turns in this session, use the current turn's `[23step Active Step]` link. Only include these when actually {only_phrase} (skip for normal chat replies).")
    else:
        lines.append(f"Keep using the plugin badge & preview URLs above on later turns in this session. Only include these when actually {only_phrase} (skip for normal chat replies).")
    return "\n".join(lines)


def merge_prsync_footer_into_body(
    body: str,
    step_url: str = "",
    lastlook_url: str = "",
    lastlook_badge_url: str = "",
    want_step: bool = True,
    want_lastlook: bool = True,
    step_badge_url: str = "",
    plugin_badges=None,
    plugin_previews=None,
) -> tuple:
    text = body if isinstance(body, str) else ""
    step_u = (step_url or "").strip()
    step_badge_u = _derive_step_badge_url(step_u, step_badge_url)
    badges = _normalize_prsync_plugin_badges(
        plugin_badges,
        lastlook_url=lastlook_url,
        lastlook_badge_url=lastlook_badge_url,
        include_lastlook=want_lastlook,
    )
    previews = _normalize_prsync_plugin_previews(plugin_previews)

    missing_badges = []
    present_badge_matches = []
    for pb in badges:
        bu = pb["badge_url"]
        cu = pb["url"]
        if bu in text or (cu.rstrip("/") + "/badge.svg") in text:
            present_badge_matches.append(pb)
        else:
            missing_badges.append(pb)

    missing_previews = []
    for pp in previews:
        pu = pp["preview_url"]
        cu = pp["url"]
        if pu not in text and (cu.rstrip("/") + "/preview.svg") not in text:
            missing_previews.append(pp)

    is_codestamp_badge = bool(
        step_badge_u
        and (
            step_badge_u.endswith("/codestamp.svg")
            or (not badges and not previews and _is_relayed_url(step_badge_u))
        )
    )
    has_step_markdown = (
        bool(step_badge_u and step_badge_u in text)
        or bool(step_u and f"]({step_u})" in text)
        or ("[![23step CodeStamp](" in text)
        or ("[23step CodeStamp](" in text)
        or ("/codestamp.svg)" in text)
        or ("[![23step replay](" in text)
        or ("[23step replay](" in text)
    )
    # When a CodeStamp badge SVG is configured, a bare commit trailer (`23step: https://.../s/...`
    # copied into the PR description by `gh pr create --fill`) must NOT suppress attaching the
    # live CodeStamp card image.
    has_step = has_step_markdown or (bool(step_u and step_u in text) and not is_codestamp_badge)
    need_step = bool(want_step and step_u and not has_step)
    if not missing_badges and not need_step and not missing_previews:
        return text, False

    missing_md_parts = [f"[![{pb['label']}]({pb['badge_url']})]({pb['url']})" for pb in missing_badges]
    missing_md = " ".join(missing_md_parts)
    step_label = "23step CodeStamp" if is_codestamp_badge else "23step replay"
    step_md = (
        f"[![{step_label}]({step_badge_u})]({step_u})"
        if (step_u and step_badge_u)
        else (f"[{step_label}]({step_u})" if step_u else "")
    )
    missing_preview_md = "\n".join(
        f"[![{pp['label']} preview]({pp['preview_url']})]({pp['url']})"
        for pp in missing_previews
    )

    updated = text
    changed = False

    if missing_md or need_step:
        merged_pills = False
        if missing_md and not need_step:
            m_badge = re.search(r"\[!\[23step replay\]\([^\)]+\)\]\([^\)]+\)", updated)
            if m_badge:
                updated = updated[: m_badge.start()] + missing_md + " " + updated[m_badge.start() :]
                merged_pills = True
                changed = True
            else:
                m_legacy = re.search(r"(?:·\s*)?\[23step replay\]\(([^\)]+)\)", updated)
                if m_legacy:
                    existing_step_u = m_legacy.group(1).strip()
                    existing_badge_u = _derive_step_badge_url(existing_step_u) or step_badge_u
                    upgraded_step = (
                        f"[![23step replay]({existing_badge_u})]({existing_step_u})"
                        if existing_badge_u
                        else f"[23step replay]({existing_step_u})"
                    )
                    updated = updated[: m_legacy.start()] + missing_md + " " + upgraded_step + updated[m_legacy.end() :]
                    merged_pills = True
                    changed = True

        if not merged_pills and present_badge_matches:
            last_end = -1
            for m in re.finditer(r"\[!\[23step [^\]]+\]\([^\)]+/badge\.svg\)\]\([^\)]+\)", updated):
                last_end = m.end()
            if last_end > 0:
                add_parts = []
                if missing_md:
                    add_parts.append(missing_md)
                if need_step and step_md:
                    add_parts.append(step_md)
                if add_parts:
                    updated = updated[:last_end] + " " + " ".join(add_parts) + updated[last_end:]
                    merged_pills = True
                    changed = True

        if not merged_pills:
            parts = []
            if missing_md:
                parts.append(missing_md)
            if need_step and step_md:
                parts.append(step_md)
            if parts:
                footer = "---\n" + " ".join(parts)
                if updated.strip():
                    updated = updated.rstrip() + "\n\n" + footer
                else:
                    updated = footer
                changed = True

    if missing_preview_md:
        has_any_footer_anchor = (
            bool(present_badge_matches)
            or bool(has_step)
            or changed
            or ("/preview.svg)" in updated)
        )
        if has_any_footer_anchor:
            updated = updated.rstrip() + "\n\n" + missing_preview_md
        elif updated.strip():
            updated = updated.rstrip() + "\n\n---\n" + missing_preview_md
        else:
            updated = "---\n" + missing_preview_md
        changed = True

    return updated, changed


def _extract_shell_command_and_cwd(tool_name: str, tool_args: str, payload: dict) -> tuple:
    cmd = ""
    cwd = ""
    if isinstance(payload, dict):
        cmd = first_str(payload, ("command", "commandLine", "CommandLine", "cmd"))
        cwd = first_str(payload, ("cwd", "Cwd", "workdir", "working_directory", "workingDirectory"))
        for k in ("toolCall", "tool_call", "tool_input", "toolInput", "toolArgs", "tool_args", "arguments", "args"):
            sub = payload.get(k)
            if isinstance(sub, str) and sub.strip().startswith("{"):
                try:
                    sub = json.loads(sub)
                except Exception:
                    sub = None
            if isinstance(sub, dict):
                sub_args = sub.get("args") if isinstance(sub.get("args"), dict) else sub.get("arguments") if isinstance(sub.get("arguments"), dict) else sub
                if isinstance(sub_args, dict):
                    if not cmd:
                        cmd = first_str(sub_args, ("CommandLine", "commandLine", "command", "cmd"))
                    if not cwd:
                        cwd = first_str(sub_args, ("Cwd", "cwd", "workdir", "working_directory", "workingDirectory"))
    if not cmd and tool_args:
        raw = str(tool_args).strip()
        if raw.startswith("{"):
            try:
                obj = json.loads(raw)
                if isinstance(obj, dict):
                    cmd = first_str(obj, ("CommandLine", "commandLine", "command", "cmd"))
                    if not cwd:
                        cwd = first_str(obj, ("Cwd", "cwd", "workdir", "working_directory", "workingDirectory"))
            except Exception:
                pass
        elif (tool_name or "").strip().lower() in _SHELL_TOOL_NAMES and not raw.startswith("["):
            cmd = raw
    return cmd.strip(), cwd.strip()


def _extract_post_tool_output_text(payload: dict) -> str:
    if not isinstance(payload, dict):
        return ""
    for k in (
        "toolResponse",
        "tool_response",
        "toolResult",
        "tool_result",
        "toolOutput",
        "tool_output",
        "result_json",
        "resultJson",
        "result",
        "output",
    ):
        if k in payload and payload[k] is not None:
            val = payload[k]
            if isinstance(val, dict):
                parts = []
                for fk in ("stdout", "output", "textResultForLlm", "llmContent", "text", "stderr"):
                    fv = val.get(fk)
                    if isinstance(fv, str) and fv.strip():
                        parts.append(fv)
                if parts:
                    return "\n".join(parts)
            res_str, _ = unwrap_tool_result(val, "ok")
            if res_str:
                return res_str
            return stringify(val)
    return ""


def maybe_auto_attach_prsync_after_tool(
    payload: dict,
    tool_name: str,
    tool_args: str,
    state_dir: str,
    api_base: str,
    key: str,
    run_id: str,
    workspace: str = "",
    timeout: float = 2.0,
) -> bool:
    if os.environ.get("STEP23_PRSYNC_AUTO_ATTACH", "1").strip().lower() in ("0", "false", "no", "off"):
        return False
    cmd, cmd_cwd = _extract_shell_command_and_cwd(tool_name, tool_args, payload)
    if not cmd:
        return False
    is_gh = bool(_GH_PR_CREATE_RE.search(cmd))
    is_glab = bool(_GLAB_MR_CREATE_RE.search(cmd))
    if not is_gh and not is_glab:
        return False
    if re.search(r"(?:^|\s)(?:--help|-h|--dry-run)(?:\s|$)", cmd):
        return False

    prsync_cfg = refresh_prsync_state_live(state_dir, api_base, key, run_id, timeout=min(timeout, 1.5))
    if not prsync_cfg or not prsync_cfg.get("enabled") or not prsync_cfg.get("include_prs"):
        return False
    if str(prsync_cfg.get("server_state") or "").strip().lower() == "off":
        return False

    cur_step_url = (
        str(prsync_cfg.get("step_url") or "").strip()
        or read_last_step_url(state_dir, run_id=run_id, api_base=api_base)
    )
    raw_badge_url = str(prsync_cfg.get("step_badge_url") or "").strip()
    state_low = str(prsync_cfg.get("state") or "").strip().lower()
    is_codestamp = state_low.startswith("cs:") or raw_badge_url.endswith("/codestamp.svg") or _is_relayed_url(raw_badge_url)
    step_badge_url = _derive_step_badge_url(cur_step_url, raw_badge_url, codestamp=is_codestamp)
    lastlook_url = str(prsync_cfg.get("lastlook_url") or "").strip()
    lastlook_badge_url = str(prsync_cfg.get("lastlook_badge_url") or "").strip()
    want_step = bool(prsync_cfg.get("include_step_link")) and bool(cur_step_url)
    plugin_badges = _normalize_prsync_plugin_badges(
        prsync_cfg.get("plugin_badges"),
        lastlook_url=lastlook_url,
        lastlook_badge_url=lastlook_badge_url,
        include_lastlook=bool(prsync_cfg.get("include_lastlook_badge")),
    )
    plugin_previews = (
        _normalize_prsync_plugin_previews(prsync_cfg.get("plugin_previews"))
        if prsync_cfg.get("include_pr_previews")
        else []
    )
    want_lastlook = bool(prsync_cfg.get("include_lastlook_badge")) and bool(lastlook_url) and bool(lastlook_badge_url)
    if not want_step and not plugin_badges and not plugin_previews:
        return False

    work_cwd = cmd_cwd or workspace or os.getcwd()
    if work_cwd and not os.path.isdir(work_cwd):
        work_cwd = os.getcwd()
    out_text = _extract_post_tool_output_text(payload)
    state_sig = str(prsync_cfg.get("state") or "on").strip().lower()

    if is_gh:
        gh_bin = os.environ.get("STEP23_GH_BIN", "").strip() or shutil.which("gh")
        if not gh_bin:
            return False
        matches = _GH_PR_URL_RE.findall(out_text)
        pr_url = matches[-1] if matches else ""
        if not pr_url:
            try:
                vr = subprocess.run(
                    [gh_bin, "pr", "view", "--json", "url,createdAt"],
                    cwd=work_cwd,
                    capture_output=True,
                    text=True,
                    timeout=2.5,
                )
                if vr.returncode == 0 and vr.stdout.strip():
                    meta = json.loads(vr.stdout)
                    cand_url = str(meta.get("url") or "").strip()
                    created_ns = parse_iso_ns(str(meta.get("createdAt") or ""))
                    if cand_url and created_ns > 0 and abs(time.time() - (created_ns / 1e9)) <= 120.0:
                        pr_url = cand_url
            except Exception:
                return False
        if not pr_url:
            return False
        attach_key = f"{pr_url}|{state_sig}"
        if attach_key in _load_prsync_attached_keys(state_dir):
            return False
        try:
            view = subprocess.run(
                [gh_bin, "pr", "view", pr_url, "--json", "body", "-q", ".body"],
                cwd=work_cwd,
                capture_output=True,
                text=True,
                timeout=5.0,
            )
            if view.returncode != 0:
                return False
            new_body, changed = merge_prsync_footer_into_body(
                view.stdout,
                step_url=cur_step_url,
                lastlook_url=lastlook_url,
                lastlook_badge_url=lastlook_badge_url,
                want_step=want_step,
                want_lastlook=want_lastlook,
                step_badge_url=step_badge_url,
                plugin_badges=plugin_badges,
                plugin_previews=plugin_previews,
            )
            if not changed:
                _mark_prsync_attached(state_dir, attach_key)
                return False
            edit = subprocess.run(
                [gh_bin, "pr", "edit", pr_url, "--body-file", "-"],
                input=new_body,
                cwd=work_cwd,
                capture_output=True,
                text=True,
                timeout=6.0,
            )
            if edit.returncode == 0:
                _mark_prsync_attached(state_dir, attach_key)
                return True
        except Exception:
            return False
        return False

    if is_glab:
        glab_bin = os.environ.get("STEP23_GLAB_BIN", "").strip() or shutil.which("glab")
        if not glab_bin:
            return False
        matches = _GLAB_MR_URL_RE.findall(out_text)
        mr_url = matches[-1] if matches else ""
        if not mr_url:
            return False
        m_iid = re.search(r"/-/merge_requests/(\d+)$", mr_url)
        if not m_iid:
            return False
        mr_iid = m_iid.group(1)
        attach_key = f"{mr_url}|{state_sig}"
        if attach_key in _load_prsync_attached_keys(state_dir):
            return False
        try:
            view = subprocess.run(
                [glab_bin, "mr", "view", mr_iid, "--output", "json"],
                cwd=work_cwd,
                capture_output=True,
                text=True,
                timeout=5.0,
            )
            if view.returncode != 0:
                return False
            mr_obj = json.loads(view.stdout or "{}")
            cur_desc = str(mr_obj.get("description") or "")
            new_body, changed = merge_prsync_footer_into_body(
                cur_desc,
                step_url=cur_step_url,
                lastlook_url=lastlook_url,
                lastlook_badge_url=lastlook_badge_url,
                want_step=want_step,
                want_lastlook=want_lastlook,
                step_badge_url=step_badge_url,
                plugin_badges=plugin_badges,
                plugin_previews=plugin_previews,
            )
            if not changed:
                _mark_prsync_attached(state_dir, attach_key)
                return False
            edit = subprocess.run(
                [glab_bin, "mr", "update", mr_iid, "--description", new_body],
                cwd=work_cwd,
                capture_output=True,
                text=True,
                timeout=6.0,
            )
            if edit.returncode == 0:
                _mark_prsync_attached(state_dir, attach_key)
                return True
        except Exception:
            return False
    return False
