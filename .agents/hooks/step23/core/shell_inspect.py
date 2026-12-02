"""Shell command parsing, read-only inspection filtering, and referenced script/Go test scanning."""

import json
import os
import re
import shlex


def _unwrap_json_str(val) -> str:
    if not isinstance(val, str):
        return ""
    s = val.strip()
    if len(s) >= 2 and s[0] == '"' and s[-1] == '"':
        try:
            inner = json.loads(s)
            if isinstance(inner, str):
                return inner.strip()
        except Exception:
            pass
    return s


def extract_command_text(payload: dict, fallback_args: str = "") -> str:
    candidates = []
    for k in ("toolCall", "tool_call", "tool_input", "toolInput", "arguments", "args"):
        obj = payload.get(k)
        if isinstance(obj, dict):
            for sub_k in ("args", "arguments", "input", "tool_input", "toolInput", "parameters"):
                sub = obj.get(sub_k)
                if isinstance(sub, dict):
                    candidates.append(sub)
                elif isinstance(sub, str) and sub.strip().startswith("{"):
                    try:
                        parsed_sub = json.loads(sub)
                        if isinstance(parsed_sub, dict):
                            candidates.append(parsed_sub)
                    except Exception:
                        pass
            candidates.append(obj)
    candidates.append(payload)
    for src in candidates:
        for key in ("CommandLine", "command_line", "command", "cmd", "script"):
            raw = src.get(key)
            if isinstance(raw, str) and raw.strip():
                return _unwrap_json_str(raw)
            if isinstance(raw, list) and raw:
                return " ".join(str(x) for x in raw if x is not None).strip()
    return fallback_args.strip()


def _split_shell_segments(cmd_text: str) -> list:
    """Split a shell command on unquoted &&, ||, ;, |, or newlines."""
    s = (cmd_text or "").strip()
    if not s:
        return []
    segments = []
    buf = []
    in_single = False
    in_double = False
    i = 0
    n = len(s)
    while i < n:
        ch = s[i]
        if in_single:
            buf.append(ch)
            if ch == "'":
                in_single = False
            i += 1
            continue
        if in_double:
            if ch == "\\" and i + 1 < n:
                buf.append(ch)
                buf.append(s[i + 1])
                i += 2
                continue
            buf.append(ch)
            if ch == '"':
                in_double = False
            i += 1
            continue
        if ch == "\\" and i + 1 < n:
            buf.append(ch)
            buf.append(s[i + 1])
            i += 2
            continue
        if ch == "'":
            in_single = True
            buf.append(ch)
            i += 1
            continue
        if ch == '"':
            in_double = True
            buf.append(ch)
            i += 1
            continue
        if ch in (";", "\n", "\r"):
            seg = "".join(buf).strip()
            if seg:
                segments.append(seg)
            buf = []
            i += 1
            continue
        if ch == "|":
            seg = "".join(buf).strip()
            if seg:
                segments.append(seg)
            buf = []
            i += 2 if (i + 1 < n and s[i + 1] == "|") else 1
            continue
        if ch == "&" and i + 1 < n and s[i + 1] == "&":
            seg = "".join(buf).strip()
            if seg:
                segments.append(seg)
            buf = []
            i += 2
            continue
        buf.append(ch)
        i += 1
    seg = "".join(buf).strip()
    if seg:
        segments.append(seg)
    return segments


_READONLY_CMD_PREFIXES = (
    "git status",
    "git diff",
    "git log",
    "git show",
    "git grep",
    "git ls-files",
    "git branch",
    "git rev-parse",
    "git remote",
    "rg ",
    "ag ",
    "grep ",
    "egrep ",
    "fgrep ",
    "cat ",
    "head ",
    "tail ",
    "wc ",
    "stat ",
    "file ",
    "which ",
    "echo ",
    "printf ",
)


_READONLY_CMD_EXACT = {"ls", "pwd", "true", "false", "git status", "git diff", "git branch"}


def _is_readonly_shell_segment(seg: str) -> bool:
    seg = (seg or "").strip()
    while True:
        m = re.match(r"^[A-Za-z_][A-Za-z0-9_]*=(?:'[^']*'|\"[^\"]*\"|\S+)\s+", seg)
        if not m:
            break
        seg = seg[m.end() :].strip()
    if not seg:
        return True
    return seg in _READONLY_CMD_EXACT or seg.startswith("ls ") or seg.startswith(_READONLY_CMD_PREFIXES)


def is_readonly_inspection_command(cmd_text: str) -> bool:
    segments = _split_shell_segments(cmd_text)
    if not segments:
        return True
    return all(_is_readonly_shell_segment(seg) for seg in segments)


def resolve_effective_cwd(cmd_text: str, cwd: str = "") -> str:
    base_dir = os.path.expanduser(cwd.strip()) if cwd and cwd.strip() else os.getcwd()
    for seg in re.split(r"(?:&&|;|\r?\n)+", cmd_text or ""):
        s = seg.strip()
        m_cd = re.match(r"^cd\s+(?:'([^']+)'|\"([^\"]+)\"|([^\s;&|]+))\s*$", s)
        if not m_cd:
            continue
        target = os.path.expanduser((m_cd.group(1) or m_cd.group(2) or m_cd.group(3) or "").strip())
        if target:
            cand = target if os.path.isabs(target) else os.path.join(base_dir, target)
            norm = os.path.abspath(cand)
            if os.path.isdir(norm):
                base_dir = norm
    return base_dir


def read_referenced_scripts(cmd_text: str, cwd: str = "") -> list:
    if not cmd_text:
        return []
    base_dir = resolve_effective_cwd(cmd_text, cwd)
    found = []
    seen = set()
    pattern = r"""(?:['"]([^'"\r\n]+?\.(?:mjs|cjs|js|ts|tsx|py|sh|rb))['"]|(?<![A-Za-z0-9_:/])((?:~|/|\./|\.\./|[A-Za-z0-9_.-]+/)[^\s'"`;&|()]+?\.(?:mjs|cjs|js|ts|tsx|py|sh|rb))|\b([A-Za-z0-9_.-]+\.(?:mjs|cjs|js|ts|tsx|py|sh|rb))\b)"""
    for m in re.finditer(pattern, cmd_text):
        raw_path = m.group(1) or m.group(2) or m.group(3) or ""
        if not raw_path:
            continue
        expanded = os.path.expanduser(raw_path)
        if not os.path.isabs(expanded):
            expanded = os.path.join(base_dir, expanded)
        norm = os.path.abspath(expanded)
        if norm in seen:
            continue
        seen.add(norm)
        try:
            if os.path.isfile(norm) and 0 < os.path.getsize(norm) <= 131072:
                with open(norm, "r", encoding="utf-8", errors="replace") as f:
                    found.append(f.read(131072))
        except Exception:
            continue
        if len(found) >= 4:
            break
    return found


_GO_BROWSER_TEST_RE = re.compile(
    r"\b(?:launchChrome|devToolsLoopbackArgs|chromedp|playwright|puppeteer|cdpCall|cdpResult)\s*\(|STEP23_CDP_(?:PORT|URL)",
    flags=re.IGNORECASE,
)


_GO_TWO_ARG_FLAGS = {
    "-run",
    "--run",
    "-bench",
    "--bench",
    "-skip",
    "--skip",
    "-fuzz",
    "--fuzz",
    "-timeout",
    "--timeout",
    "-count",
    "--count",
    "-parallel",
    "--parallel",
    "-cpu",
    "--cpu",
    "-tags",
    "--tags",
    "-o",
    "-coverprofile",
    "--coverprofile",
    "-coverpkg",
    "--coverpkg",
    "-covermode",
    "--covermode",
    "-memprofile",
    "-cpuprofile",
    "-outputdir",
    "-exec",
    "-vet",
    "-mod",
}


def read_referenced_go_tests(cmd_text: str, cwd: str = "") -> list:
    if not cmd_text or not re.search(r"\bgo\s+test\b", cmd_text):
        return []
    cur_dir = os.path.expanduser(cwd.strip()) if cwd and cwd.strip() else os.getcwd()
    snippets = []
    for seg in re.split(r"(?:&&|\|\||;|\r?\n)+", cmd_text):
        s = seg.strip()
        if not s:
            continue
        m_cd = re.match(r"^cd\s+(?:'([^']+)'|\"([^\"]+)\"|([^\s;&|]+))\s*$", s)
        if m_cd:
            target = os.path.expanduser((m_cd.group(1) or m_cd.group(2) or m_cd.group(3) or "").strip())
            if target:
                cand = target if os.path.isabs(target) else os.path.join(cur_dir, target)
                norm = os.path.abspath(cand)
                if os.path.isdir(norm):
                    cur_dir = norm
            continue
        if not re.search(r"\bgo\s+test\b", s):
            continue
        try:
            tokens = shlex.split(s)
        except Exception:
            tokens = s.split()
        # Strip leading ENV=val assignments before `go test`
        idx = 0
        while idx < len(tokens) and re.match(r"^[A-Za-z_][A-Za-z0-9_]*=", tokens[idx]):
            idx += 1
        if idx + 1 >= len(tokens) or os.path.basename(tokens[idx]) != "go" or tokens[idx + 1] != "test":
            continue
        args = tokens[idx + 2 :]
        run_pat = ""
        pkg_targets = []
        ai = 0
        while ai < len(args):
            tok = args[ai]
            if tok in ("|", ">", ">>", "2>", "2>&1"):
                break
            if tok in ("-run", "--run") and ai + 1 < len(args):
                run_pat = args[ai + 1].strip()
                ai += 2
                continue
            if tok.startswith("-run=") or tok.startswith("--run="):
                run_pat = tok.split("=", 1)[1].strip()
                ai += 1
                continue
            if tok in _GO_TWO_ARG_FLAGS and ai + 1 < len(args):
                ai += 2
                continue
            if tok.startswith("-"):
                ai += 1
                continue
            pkg_targets.append(tok)
            ai += 1
        if not pkg_targets:
            pkg_targets = ["."]

        pkg_dirs = []
        seen_dirs = set()
        for pt in pkg_targets:
            if pt.endswith("/...") or pt == "...":
                prefix = "." if pt in ("...", "./...") else pt[:-4]
                root_dir = os.path.abspath(os.path.join(cur_dir, os.path.expanduser(prefix)))
                if os.path.isdir(root_dir):
                    for dirpath, dirnames, filenames in os.walk(root_dir):
                        dirnames[:] = [
                            d
                            for d in dirnames
                            if d not in (".git", "node_modules", "vendor", "dist", ".worktrees")
                        ]
                        if any(fn.endswith("_test.go") for fn in filenames):
                            nd = os.path.abspath(dirpath)
                            if nd not in seen_dirs:
                                seen_dirs.add(nd)
                                pkg_dirs.append(nd)
                            if len(pkg_dirs) >= 24:
                                break
            else:
                cand_path = os.path.abspath(os.path.join(cur_dir, os.path.expanduser(pt)))
                if os.path.isfile(cand_path) and cand_path.endswith(".go"):
                    cand_path = os.path.dirname(cand_path)
                if os.path.isdir(cand_path) and cand_path not in seen_dirs:
                    seen_dirs.add(cand_path)
                    pkg_dirs.append(cand_path)

        run_re = None
        if run_pat:
            top_pat = run_pat.split("/", 1)[0].strip()
            if top_pat:
                try:
                    run_re = re.compile(top_pat)
                except re.error:
                    run_re = None

        for pdir in pkg_dirs:
            try:
                test_files = sorted(
                    os.path.join(pdir, fn)
                    for fn in os.listdir(pdir)
                    if fn.endswith("_test.go")
                )
            except Exception:
                continue
            if not test_files:
                continue
            pkg_matched_browser = False
            helper_snippets = []
            for tf in test_files[:250]:
                try:
                    if os.path.getsize(tf) > 524288:
                        continue
                    with open(tf, "r", encoding="utf-8", errors="replace") as f:
                        src = f.read(524288)
                except Exception:
                    continue
                for hm in re.finditer(
                    r"(?m)^func\s+(?:devToolsLoopbackArgs|launchChrome\w*)\s*\(",
                    src,
                ):
                    next_fn = src.find("\nfunc ", hm.end())
                    end_idx = next_fn if next_fn > 0 else len(src)
                    helper_snippets.append(src[hm.start() : min(end_idx, hm.start() + 8192)])

                if run_re is not None:
                    for fm in re.finditer(r"(?m)^func\s+((?:Test|Benchmark|Example)\w+)\s*\(", src):
                        fn_name = fm.group(1)
                        if not run_re.search(fn_name):
                            continue
                        next_fn = src.find("\nfunc ", fm.end())
                        end_idx = next_fn if next_fn > 0 else len(src)
                        fn_body = src[fm.start() : min(end_idx, fm.start() + 98304)]
                        if _GO_BROWSER_TEST_RE.search(fn_body):
                            pkg_matched_browser = True
                            snippets.append(fn_body)
                else:
                    if _GO_BROWSER_TEST_RE.search(src):
                        pkg_matched_browser = True
                        snippets.append(src[:32768])
                if len(snippets) >= 6:
                    break
            if pkg_matched_browser and helper_snippets:
                snippets = helper_snippets[:4] + snippets
            if len(snippets) >= 8:
                break
    return snippets
