"""User preferences (step link, live progress bar) and local capture suppression (.23stepignore / paused)."""

import json
import os
import sys

from step23.core.auth import DEFAULT_PREFS_FILE


def _read_bool_pref(keys: tuple) -> tuple:
    prefs_path = os.path.expanduser(os.environ.get("STEP23_PREFS_FILE", "").strip()) or DEFAULT_PREFS_FILE
    try:
        if prefs_path and os.path.isfile(prefs_path):
            with open(prefs_path, "r", encoding="utf-8") as f:
                data = json.load(f)
            if isinstance(data, dict):
                for key in keys:
                    val = data.get(key)
                    if isinstance(val, bool):
                        return True, val
    except Exception:
        pass
    return False, False


def step_link_injection_enabled(argv: list = None) -> bool:
    val = os.environ.get("STEP23_STEP_LINK", "").strip().lower()
    if val in ("1", "true", "yes", "on"):
        return True
    if val in ("0", "false", "no", "off"):
        return False
    flags = {a.strip().lower().lstrip("-") for a in (argv or []) if isinstance(a, str) and a.startswith("-")}
    if "no-step-link" in flags or "no_step_link" in flags:
        return False
    if "step-link" in flags or "step_link" in flags:
        return True
    found, pref_val = _read_bool_pref(("postStepLink", "post_step_link", "stepLink", "step_link"))
    if found:
        return pref_val
    return False


def progress_bar_enabled(argv: list = None) -> bool:
    env_val = os.environ.get("STEP23_PROGRESS_BAR", "").strip().lower()
    if env_val in ("1", "true", "yes", "on"):
        return True
    if env_val in ("0", "false", "no", "off"):
        return False
    flags = {a.strip().lower().lstrip("-") for a in (argv or []) if isinstance(a, str) and a.startswith("-")}
    if "no-progress-bar" in flags or "no_progress_bar" in flags:
        return False
    if "progress-bar" in flags or "progress_bar" in flags:
        return True
    found, pref_val = _read_bool_pref(("showProgressBar", "show_progress_bar", "progressBar", "progress_bar"))
    if found:
        return pref_val
    return False


def ask_in_23step_enabled(argv: list = None) -> bool:
    env_val = os.environ.get("STEP23_ASK_IN_23STEP", "").strip().lower()
    if env_val in ("1", "true", "yes", "on"):
        return True
    if env_val in ("0", "false", "no", "off"):
        return False
    flags = {a.strip().lower().lstrip("-") for a in (argv or []) if isinstance(a, str) and a.startswith("-")}
    if "no-ask-in-23step" in flags or "no_ask_in_23step" in flags:
        return False
    if "ask-in-23step" in flags or "ask_in_23step" in flags:
        return True
    found, pref_val = _read_bool_pref(("askIn23step", "ask_in_23step", "askUserIn23step", "ask_user_in_23step"))
    if found:
        return pref_val
    return False


def commit_ready_enabled(argv: list = None) -> bool:
    env_val = os.environ.get("STEP23_COMMIT_READY", "").strip().lower()
    if env_val in ("1", "true", "yes", "on"):
        return True
    if env_val in ("0", "false", "no", "off"):
        return False
    flags = {a.strip().lower().lstrip("-") for a in (argv or []) if isinstance(a, str) and a.startswith("-")}
    if "no-commit-ready" in flags or "no_commit_ready" in flags:
        return False
    if "commit-ready" in flags or "commit_ready" in flags:
        return True
    found, pref_val = _read_bool_pref(("commitReady", "commit_ready", "detectCommitReady", "detect_commit_ready"))
    if found:
        return pref_val
    return False


def format_step_link_for_agent(
    step_url: str = "",
    include_progress_bar: bool = None,
    include_step_link: bool = None,
    include_ask_in_23step: bool = None,
    include_commit_ready: bool = None,
    run_id: str = "",
    argv: list = None,
) -> str:
    eff_argv = argv if argv is not None else sys.argv[1:]
    if include_progress_bar is None:
        include_progress_bar = progress_bar_enabled(eff_argv)
    if include_step_link is None:
        include_step_link = step_link_injection_enabled(eff_argv)
    if include_ask_in_23step is None:
        include_ask_in_23step = ask_in_23step_enabled(eff_argv)
    if include_commit_ready is None:
        include_commit_ready = commit_ready_enabled(eff_argv)
    url = (step_url or "").strip()
    rid = (run_id or "").strip()
    blocks = []
    if include_step_link and url:
        lines = [
            "[23step Active Step]",
            f"Current step link: {url}",
        ]
        if include_progress_bar:
            lines.append(
                "On multi-step tasks, calibrate the live progress bar via your plan/checklist tool or a brief thought tag like [est: ~8 steps, ~60s] and [progress: 60%]."
            )
        lines.append(
            f"Include this step link at the end of your final response to the user (for example: [23step]({url}))."
        )
        blocks.append("\n".join(lines))
    elif include_progress_bar:
        blocks.append(
            "[23step Live Progress]\n"
            "On multi-step tasks, calibrate the live progress bar via your plan/checklist tool or a brief thought tag like [est: ~8 steps, ~60s] and [progress: 60%]."
        )
    if include_ask_in_23step:
        ask_lines = [
            "[23step Interactive Questions]",
            "The user opted in to answering clarifying questions in the 23step Web UI and Desktop Overlay.",
        ]
        if rid:
            ask_lines.append(
                f"When you need clarifying input or an option choice from the user, first call the 23step MCP tool ask_user_in_23step(questions=[...], run_id=\"{rid}\") instead of only asking in plain chat."
            )
        else:
            ask_lines.append(
                "When you need clarifying input or an option choice from the user, first call the 23step MCP tool ask_user_in_23step(questions=[...]) instead of only asking in plain chat."
            )
        ask_lines.append(
            "If ask_user_in_23step returns fallback_to_harness=true (dismissed or timed out), immediately re-ask the exact same question in your native harness question tool (e.g. ask_question, AskUserQuestion, ask_user, ask_followup_question) or directly in chat, without calling ask_user_in_23step again."
        )
        blocks.append("\n".join(ask_lines))
    if include_commit_ready:
        blocks.append(
            "[23step Commit Ready]\n"
            "The user opted in to commit-ready actions in the 23step Web UI and Desktop Overlay.\n"
            "When you have produced a clean local git commit that is ready to push, open a PR, or merge, emit [commit-ready] (or [commit-ready: branch=<name>]) in a brief thought or your final response. Do not emit it if changes are uncommitted, failing, or already pushed/merged."
        )
    return "\n\n".join(blocks)


def _candidate_hook_dirs(payload: dict) -> list:
    dirs = []
    if isinstance(payload, dict):
        for k in ("cwd", "workingDirectory", "working_directory", "workspaceRoot", "workspace_root", "projectDir", "project_dir"):
            v = payload.get(k)
            if isinstance(v, str) and v.strip():
                dirs.append(v.strip())
        roots = payload.get("workspace_roots") or payload.get("workspaceRoots")
        if isinstance(roots, list):
            for r in roots:
                if isinstance(r, str) and r.strip():
                    dirs.append(r.strip())
    for env_k in ("CLAUDE_PROJECT_DIR", "PWD"):
        v = os.environ.get(env_k, "").strip()
        if v:
            dirs.append(v)
    try:
        dirs.append(os.getcwd())
    except Exception:
        pass
    out = []
    seen = set()
    for d in dirs:
        try:
            abs_d = os.path.realpath(os.path.expanduser(d))
        except Exception:
            abs_d = d
        if abs_d and abs_d not in seen:
            seen.add(abs_d)
            out.append(abs_d)
    return out


def is_capture_suppressed(payload: dict) -> bool:
    """Return True if local capture is paused globally or ignored via .23stepignore / ~/.config/23step/ignore."""
    if os.environ.get("STEP23_PAUSED", "").strip().lower() in ("1", "true", "yes", "on"):
        return True
    home = os.path.expanduser("~")
    if home and home != "~":
        if os.path.exists(os.path.join(home, ".config", "23step", "paused")):
            return True
    try:
        home_real = os.path.realpath(home) if home and home != "~" else ""
    except Exception:
        home_real = home or ""

    ignore_rules = []
    if home and home != "~":
        ign_path = os.path.join(home, ".config", "23step", "ignore")
        if os.path.isfile(ign_path):
            try:
                with open(ign_path, "r", encoding="utf-8") as f:
                    for raw_line in f:
                        line = raw_line.strip()
                        if line and not line.startswith("#"):
                            ignore_rules.append(os.path.realpath(os.path.expanduser(line)))
            except Exception:
                pass

    for start_dir in _candidate_hook_dirs(payload):
        cur = start_dir
        for _ in range(32):
            if os.path.exists(os.path.join(cur, ".23stepignore")):
                return True
            for rule in ignore_rules:
                if cur == rule or cur.startswith(rule.rstrip(os.sep) + os.sep):
                    return True
            if home_real and cur == home_real:
                break
            parent = os.path.dirname(cur)
            if not parent or parent == cur:
                break
            cur = parent
    return False
