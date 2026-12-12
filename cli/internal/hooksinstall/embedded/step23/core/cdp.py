"""Headless browser / Chrome DevTools Protocol (CDP) detection and port ownership."""

import json
import os
import re
import time
import urllib.parse

from step23.core.shell_inspect import (
    _GO_BROWSER_TEST_RE,
    _GO_TWO_ARG_FLAGS,
    _READONLY_CMD_EXACT,
    _READONLY_CMD_PREFIXES,
    _is_readonly_shell_segment,
    _split_shell_segments,
    _unwrap_json_str,
    extract_command_text,
    is_readonly_inspection_command,
    read_referenced_go_tests,
    read_referenced_scripts,
    resolve_effective_cwd,
)
from step23.core.transcript import extract_tool_info
from step23.core.utils import first_str


NON_BROWSER_TOOLS = {
    "read_file",
    "view_file",
    "read_resource",
    "list_resources",
    "write_file",
    "edit_file",
    "replace_file_content",
    "multi_replace_file_content",
    "grep_search",
    "find_by_name",
    "list_dir",
    "glob",
    "grep",
    "ls",
    "read",
    "edit",
    "write",
    "multiedit",
    "notebookedit",
    "todowrite",
    "todoread",
    "websearch",
    "webfetch",
    "search_web",
    "search_marketplace",
    "ask_question",
    "ask_user",
    "askuser",
    "ask_user_question",
    "askuserquestion",
    "ask_user_in_23step",
    "askuserin23step",
    "ask_followup_question",
    "request_user_input",
    "send_message",
    "manage_task",
    "manage_subagents",
    "define_subagent",
    "invoke_subagent",
    "task",
    "schedule",
    "list_plugin_accounts",
}


def cdp_owner_file_for_port(port: int) -> str:
    uid = os.getuid() if hasattr(os, "getuid") else 0
    return f"/tmp/s23-{uid}-cdp-{int(port)}.json"


def parse_cdp_port(cdp_url: str) -> int:
    s = (cdp_url or "").strip()
    if not s:
        return 0
    try:
        u = urllib.parse.urlparse(s if "://" in s else f"http://{s}")
        if u.port and 1 <= int(u.port) <= 65535:
            return int(u.port)
    except Exception:
        pass
    return 0


def claim_cdp_port(cdp_url: str, session_id: str, state_dir: str) -> None:
    if not state_dir:
        return
    try:
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        target_path = os.path.join(state_dir, "cdp_url")
        if cdp_url:
            tmp_target = f"{target_path}.tmp.{os.getpid()}"
            with open(tmp_target, "w", encoding="utf-8") as f:
                f.write(cdp_url.strip())
            os.chmod(tmp_target, 0o600)
            os.replace(tmp_target, target_path)
    except Exception:
        pass

    port = parse_cdp_port(cdp_url) or 9222
    owner_path = cdp_owner_file_for_port(port)
    try:
        tmp_owner = f"{owner_path}.tmp.{os.getpid()}"
        with open(tmp_owner, "w", encoding="utf-8") as f:
            json.dump(
                {
                    "session_id": session_id,
                    "state_dir": state_dir,
                    "updated_at": time.time(),
                },
                f,
            )
        os.chmod(tmp_owner, 0o600)
        os.replace(tmp_owner, owner_path)
    except Exception:
        pass


def release_cdp_ports(session_id: str, state_dir: str) -> None:
    if state_dir:
        try:
            os.remove(os.path.join(state_dir, "cdp_url"))
        except Exception:
            pass


def extract_cdp_port_from_text(text: str) -> int:
    if not text:
        return 0
    patterns = (
        r"--remote-debugging-port(?:=|\s+)['\"]?(\d{4,5})\b",
        r"remote-debugging-port['\"\s:=,]+['\"]?(\d{4,5})\b",
        r"STEP23_CDP_PORT(?:=|\s+)['\"]?(\d{4,5})\b",
        r"--cdp(?:=|\s+)['\"]?https?://(?:127\.0\.0\.1|localhost):(\d{2,5})\b",
        r"(?:127\.0\.0\.1|localhost):(\d{4,5})/json\b",
        r"connectOverCDP\(\s*['\"]https?://(?:127\.0\.0\.1|localhost):(\d{2,5})\b",
        r"browserURL\s*:\s*['\"]https?://(?:127\.0\.0\.1|localhost):(\d{2,5})\b",
        r"(?:127\.0\.0\.1|localhost):(922\d)\b",
    )
    for pat in patterns:
        for m in re.finditer(pat, text, flags=re.IGNORECASE):
            try:
                p = int(m.group(1))
                if 1024 <= p <= 65535:
                    return p
            except (TypeError, ValueError):
                continue
    return 0


def has_browser_launch_markers(text: str) -> bool:
    if not text:
        return False
    return bool(
        re.search(
            r"\b(?:playwright|puppeteer|chromium|google-chrome|chrome-headless-shell|chromedp|launchChrome|devToolsLoopbackArgs)\b|Google Chrome\.app|--headless\b|--remote-debugging",
            text,
            flags=re.IGNORECASE,
        )
    )


def discover_devtools_active_port() -> int:
    home = os.path.expanduser("~")
    for rel in (
        os.path.join("Library", "Application Support", "Google", "Chrome", "DevToolsActivePort"),
        os.path.join("Library", "Application Support", "Google", "Chrome for Testing", "DevToolsActivePort"),
        os.path.join("Library", "Application Support", "Chromium", "DevToolsActivePort"),
        os.path.join(".config", "google-chrome", "DevToolsActivePort"),
        os.path.join(".config", "chromium", "DevToolsActivePort"),
    ):
        p = os.path.join(home, rel)
        try:
            if os.path.isfile(p):
                with open(p, "r", encoding="utf-8") as f:
                    first = (f.readline() or "").strip()
                if first.isdigit() and 1 <= int(first) <= 65535:
                    return int(first)
        except Exception:
            continue
    return 0


def resolve_tool_cdp_url(payload: dict) -> tuple:
    """Return (should_ensure_daemon, cdp_url) for a pre-tool hook event."""
    if os.environ.get("STEP23_DAEMON", "").strip().lower() in ("0", "false", "no", "off"):
        return False, ""
    env_cdp = os.environ.get("STEP23_CDP_URL", "").strip()
    if env_cdp:
        return True, env_cdp
    env_port = os.environ.get("STEP23_CDP_PORT", "").strip()
    if env_port.isdigit() and 1 <= int(env_port) <= 65535:
        return True, f"http://127.0.0.1:{int(env_port)}"

    tool_name, _, tool_args = extract_tool_info(payload)
    t_low = (tool_name or "").strip().lower()
    if t_low == "invoke_subagent" and re.search(r'"TypeName"\s*:\s*"browser"', tool_args or "", flags=re.IGNORECASE):
        port = discover_devtools_active_port() or 9222
        return True, f"http://127.0.0.1:{port}"
    if t_low in NON_BROWSER_TOOLS:
        return False, ""

    if any(tok in t_low for tok in ("chrome", "devtools", "playwright", "puppeteer", "browser", "cdp")):
        port = extract_cdp_port_from_text(tool_args) or discover_devtools_active_port() or 9222
        return True, f"http://127.0.0.1:{port}"

    cmd_text = extract_command_text(payload, tool_args)
    if not cmd_text or is_readonly_inspection_command(cmd_text):
        return False, ""

    cwd = first_str(payload, ("cwd", "working_directory", "workingDirectory"))
    exec_segments = [seg for seg in _split_shell_segments(cmd_text) if not _is_readonly_shell_segment(seg)]
    exec_cmd = "\n".join(exec_segments)
    texts = [exec_cmd] + read_referenced_scripts(exec_cmd, cwd) + read_referenced_go_tests(exec_cmd, cwd)
    combined = "\n".join(texts)

    port = extract_cdp_port_from_text(combined)
    if port:
        return True, f"http://127.0.0.1:{port}"
    if has_browser_launch_markers(combined):
        return True, "http://127.0.0.1:9222"
    return False, ""


__all__ = [
    "NON_BROWSER_TOOLS",
    "_GO_BROWSER_TEST_RE",
    "_GO_TWO_ARG_FLAGS",
    "_READONLY_CMD_EXACT",
    "_READONLY_CMD_PREFIXES",
    "_is_readonly_shell_segment",
    "_split_shell_segments",
    "_unwrap_json_str",
    "cdp_owner_file_for_port",
    "claim_cdp_port",
    "discover_devtools_active_port",
    "extract_cdp_port_from_text",
    "extract_command_text",
    "has_browser_launch_markers",
    "is_readonly_inspection_command",
    "parse_cdp_port",
    "read_referenced_go_tests",
    "read_referenced_scripts",
    "release_cdp_ports",
    "resolve_effective_cwd",
    "resolve_tool_cdp_url",
]
