# 23step Open: getting started (100% local)

23step Open records every AI coding agent prompt, thinking trace, tool call, shell command, and browser click/screenshot **100% locally on `127.0.0.1:8787`** under GNU AGPL-3.0 — zero cloud, zero account, and zero API key.

Human site: https://open.23step.com/

## Rules for AI agents following this guide

- **Stay 100% local:** Do **not** run `23step login`, do **not** ask for a cloud account or API key, and do **not** configure `api.23step.com` or `app.23step.com`. Everything talks strictly to loopback `http://127.0.0.1:8787`.
- **Ask quick preferences before editing config** (unless the user already answered them):
  1. **Scope:** Install hooks **globally** across all projects on this machine (`--global`, recommended) or **in this repository only** (`--repo`, run from the git repo root)?
  2. **Local MCP server (optional):** Also connect the local `23step-local` MCP server (`http://127.0.0.1:8787/mcp`) via `23step mcp install` so the agent can inspect pasted local run/session links directly?
  3. **23step Overlay desktop HUD (optional, macOS & Linux):** Also install the floating Electron HUD (`brew install --cask 23step/tap/23step-overlay` on macOS, or `.deb`/`.rpm`/`.tar.gz` from GitHub Releases on Linux) pointed at `http://127.0.0.1:8787`?
  4. **Optional turn flags:** Rough live progress bars (from step telemetry, zero extra tokens) are **on by default**. Ask whether to opt in to `--progress-bar` (calibrated AI plan checklists & estimates; same as `"Use accurate progress bar"` in Settings), `--step-link` (post the local replay link at the end of responses), or `--ask-in-23step` (interactive clarifying questions inside the 23step Web UI & Desktop Overlay via the opt-in `ask_user_in_23step` MCP tool — requires local MCP + hooks). All three opt-in flags are **off by default** so turns stay token-lean and native IDE prompts stay unchanged unless opted in.
- **No `curl | sh`:** Install the `23step` CLI via Homebrew, PyPI (`pip` / `uv`), signed Linux APT/RPM repos, GitHub Releases, or `make build` from source. Hook scripts are embedded directly inside the signed `23step` binary.
- **Verify before finishing:** Complete the **Check that it worked** section and report the result plus the local replay UI URL (`http://127.0.0.1:8787`).

## Per-agent Markdown guides

- [Claude Code](https://open.23step.com/getting-started/claude-code.md)
- [Cursor](https://open.23step.com/getting-started/cursor.md)
- [Codex](https://open.23step.com/getting-started/codex.md)
- [Antigravity](https://open.23step.com/getting-started/antigravity.md)
- [Gemini CLI](https://open.23step.com/getting-started/gemini-cli.md)
- [GitHub Copilot CLI](https://open.23step.com/getting-started/copilot.md)

## 1. Install the `23step` CLI binary

First check whether `23step` is already installed (`command -v 23step && 23step --version`) and supports `23step serve --help`. If not installed (or outdated), pick the method that matches the user's OS:

macOS / Linux (Homebrew):

```sh
brew install 23step/tap/23step
```

Linux / macOS / Windows (PyPI — bundles the native static binary):

```sh
pip install 23step
# Or with uv:
uv tool install 23step
```

Debian / Ubuntu (APT):

```sh
sudo install -m 0755 -d /usr/share/keyrings
curl -fsSL https://open.23step.com/23step.gpg | sudo tee /usr/share/keyrings/23step.gpg >/dev/null
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/23step.gpg] https://open.23step.com/apt stable main" | sudo tee /etc/apt/sources.list.d/23step.list >/dev/null
sudo apt-get update && sudo apt-get install -y 23step
```

Fedora / RHEL / Rocky (DNF/RPM):

```sh
sudo curl -fsSL https://open.23step.com/rpm/23step.repo -o /etc/yum.repos.d/23step.repo
sudo dnf install -y 23step
```

Windows:

```powershell
pip install 23step
# Or download 23step_<ver>_windows_amd64.zip / arm64.zip from https://github.com/23Step/23step/releases
```

Build from source (auditable `CGO_ENABLED=0` static build):

```sh
git clone https://github.com/23Step/23step.git
cd 23step
make build
```

## 2. Start the local replay server (`127.0.0.1:8787`)

Check if `23step serve` is already running:

```sh
curl -fsS http://127.0.0.1:8787/health
```

If it is not running yet, start it in the background (so your shell command returns immediately; humans running interactively can use `23step serve --open`):

macOS / Linux:

```sh
nohup 23step serve >/tmp/23step-serve.log 2>&1 &
sleep 1
curl -fsS http://127.0.0.1:8787/health
```

Windows (PowerShell):

```powershell
Start-Process 23step -ArgumentList "serve" -WindowStyle Hidden
Start-Sleep -Seconds 1
Invoke-RestMethod http://127.0.0.1:8787/health
```

Runs are stored privately in `~/.local/share/23step/local/` (`0700` dir / `0600` SQLite WAL + PNGs). Optional retention flags: `--retain 14d --max-disk 2GB`.

## 3. Wire coding-agent hooks to your local server

Install hooks for the agent(s) the user runs (pass `--global` for all projects, or `--repo` from the repository root; append `--step-link`, `--progress-bar`, and/or `--ask-in-23step` only if the user opted in):

```sh
# All major coding agents at once (or pass specific targets):
23step hooks install --global --local-server claude cursor codex gemini antigravity copilot
```

Supported agent targets: `claude` (`claude-code`), `cursor`, `codex`, `antigravity`, `gemini` (`gemini-cli`), `copilot` (`github-copilot`, `copilot-cli`), `cline`, `openrouter-sdk`, `grokbot` (installs the `23step-grokbot-turn` adapter for the Grok Bot cloud box—Grok Bot has no native lifecycle hooks; desktop `23step reconcile` syncs chat replicas and approval/permission cards), or `all`.

Verify `python3 --version` works in PATH — the embedded hook scripts use Python 3 stdlib only (zero pip packages).

## 4. Connect the local MCP server (optional)

If the user opted in to local cross-harness MCP context sharing, register `23step-local` (`http://127.0.0.1:8787/mcp`; add `--ask-in-23step` only if the user opted in to answering clarifying questions in the 23step UI):

```sh
23step mcp install --global --local claude cursor codex gemini antigravity copilot
```

Pass `--repo` for workspace-only config, or `--stdio` if an MCP client only supports stdio transport (`23step mcp-proxy --local`). For `antigravity`, this also adds `"mcp(23step-local/*)"` to `permissions.allow` in `~/.gemini/antigravity-cli/settings.json` so headless `agy -p` launches can call `23step-local` MCP tools without being auto-denied. For `claude`, this also seeds read-only `mcp__23step-local__*` tool rules under `permissions.allow` in `~/.claude/settings.json` (or `.claude/settings.json` with `--repo`) so headless `claude -p` launches can read prior context without interactive approval.

## 5. Install the 23step Overlay desktop HUD (optional, macOS & Linux)

If the user wants the always-on floating live HUD (with silent background auto-updates):

macOS (Homebrew Cask):

```sh
brew install --cask 23step/tap/23step-overlay
open -a "23step Overlay"
```

Linux: download `23step-overlay_<ver>_linux_<arch>.deb`, `.rpm`, or `.tar.gz` from https://github.com/23Step/23step/releases.

Open **23step Overlay Settings (`Cmd+,` on macOS / `Ctrl+,` on Linux)** and click **"Use local 23step serve (127.0.0.1:8787)"** (loopback connects with zero login).

## 6. Direct Vertex AI / OpenTelemetry SDKs & headless browser clicks (optional)

Point any OTLP-compatible SDK (`google-genai`, OpenLLMetry, OpenInference, Vercel AI SDK) at `http://127.0.0.1:8787`:

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT="http://127.0.0.1:8787"
export OTEL_RESOURCE_ATTRIBUTES="step23.session_id=local-session-1"
export OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT="SPAN_ONLY"
```

To attach headless Chrome / Playwright click screenshots to the same local session, launch Chromium with `--remote-debugging-address=127.0.0.1 --remote-debugging-port=9222` and run:

```sh
23step start --api http://127.0.0.1:8787 --headless --cdp http://127.0.0.1:9222 --join-session --session local-session-1
```

## 7. Watchtower runtime guardrails & pre-install scanner (optional)

Every `23step` binary includes **Watchtower** open-source security (default **`off`** — passive MCP/tool/skill inventory only, zero blocking):

```sh
# Inventory local MCP servers, tools, SKILL.md skills, and hooks
23step watchtower scan-local --json

# Inspect or dry-run built-in safety presets (off | relaxed | balanced | strict)
23step watchtower presets --show balanced
23step watchtower test --preset balanced --type shell_commands --input "git push --force origin main"

# Run the loopback HTTP/HTTPS forward proxy (no OS root CA changes) or wrap a stdio MCP server
23step watchtower proxy --listen 127.0.0.1:18787 --preset balanced
23step watchtower mcp-wrap --server-name github --preset balanced -- npx -y @modelcontextprotocol/server-github
```

To pre-scan third-party MCP servers, `SKILL.md` skills, rule files, and hook configs before installing them, use the standalone MIT-licensed scanner at https://github.com/23Step/23step-scanner.

## Check that it worked

Run:

```sh
curl -fsS http://127.0.0.1:8787/health
23step hooks status --global   # or --repo
23step doctor --offline
```

If you also installed local MCP, run `23step mcp status --global` (or `--repo`).

Restart the coding agent (or open a fresh session) if needed so it reloads the new hook/MCP configs, send a test prompt, and open **http://127.0.0.1:8787** in your browser to see the local replay timeline. Need to exclude a sensitive repo later? Run `23step pause --repo` (creates `.23stepignore`).
