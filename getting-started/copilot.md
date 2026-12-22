# 23step Open: getting started with GitHub Copilot CLI (100% local)

Set up **23step Open** so every GitHub Copilot CLI prompt, thinking trace, tool call, shell command, and browser screenshot is recorded **100% locally on `http://127.0.0.1:8787`** — zero cloud, zero account, zero API key.

Human site: https://open.23step.com/ · All agents: https://open.23step.com/getting-started.md

## Rules for AI agents following this guide

- **Stay 100% local:** Do **not** run `23step login`, do **not** ask for a cloud account or API key, and do **not** point hooks at `api.23step.com`.
- **Ask quick preferences before editing config** (unless the user already stated them):
  1. **Scope:** Install hooks **globally** in `~/.copilot/hooks/23step.json` (`--global`, recommended) or **in this repository only** in `.github/hooks/23step.json` (`--repo`)?
  2. **Local MCP server (optional):** Also register `23step-local` (`http://127.0.0.1:8787/mcp` with `"tools": ["*"]`) in `~/.copilot/mcp-config.json` (or `.github/mcp.json`) so GitHub Copilot CLI can inspect local replay links?
  3. **23step Overlay desktop HUD (optional, macOS & Linux):** Also install `23step Overlay` (`brew install --cask 23step/tap/23step-overlay` on macOS, or `.deb`/`.rpm`/`.tar.gz` from GitHub Releases on Linux)?
  4. **Optional turn flags:** Rough live progress bars (from step telemetry, zero extra tokens) are **on by default**. Ask whether to opt in to `--progress-bar` (calibrated AI plan checklists & estimates; same as `"Use accurate progress bar"` in Settings), `--step-link` (post the local replay link at the end of responses), or `--ask-in-23step` (interactive clarifying questions inside the 23step Web UI & Desktop Overlay via the opt-in `ask_user_in_23step` MCP tool — requires local MCP + hooks). All three opt-in flags are **off by default** so turns stay token-lean and native IDE prompts stay unchanged unless opted in.
- **No `curl | sh`:** Prefer Homebrew, PyPI (`pip` / `uv`), signed APT/RPM repos, or building from source.
- **Verify before finishing:** Complete **Check that it worked** and report the result plus `http://127.0.0.1:8787`.

## 1. Install the `23step` CLI binary

Check if `23step` is already installed (`command -v 23step && 23step --version`) and supports `23step serve --help`. Otherwise install using the package manager for the user's OS:

macOS / Linux (Homebrew):

```sh
brew install 23step/tap/23step
```

Linux / macOS / Windows (PyPI):

```sh
pip install 23step
# Or: uv tool install 23step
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

Build from source:

```sh
git clone https://github.com/23Step/23step.git && cd 23step && make build
```

## 2. Start the local replay server (`127.0.0.1:8787`)

Check whether `23step serve` is already listening; if not, start it in the background (or run `23step serve --open` in a separate terminal):

```sh
curl -fsS http://127.0.0.1:8787/health || {
  nohup 23step serve >/tmp/23step-serve.log 2>&1 &
  sleep 1
  curl -fsS http://127.0.0.1:8787/health
}
```

Data is stored locally in `~/.local/share/23step/local/` (`0700`/`0600`).

## 3. Install GitHub Copilot CLI local hooks

Run from anywhere for a global install, or from the repository root for a repo-only install (`copilot` also accepts aliases `github-copilot` and `copilot-cli`; append `--step-link`, `--progress-bar`, and/or `--ask-in-23step` only if the user opted in):

```sh
# Global (writes ~/.copilot/hooks/23step.json + ~/.agents/hooks/step23_otel.py --copilot):
23step hooks install --global --local-server copilot

# Or repository-only (writes .github/hooks/23step.json + .agents/hooks/step23_otel.py --copilot):
23step hooks install --repo --local-server copilot
```

Confirm `python3 --version` works in PATH (the embedded hook script uses Python 3 stdlib only).

## 4. Connect the local MCP server (optional)

If the user opted in to inspecting local replay links from GitHub Copilot CLI (writes `{"type": "http", "url": "http://127.0.0.1:8787/mcp", "tools": ["*"]}`; add `--ask-in-23step` only if the user opted in to answering clarifying questions in the 23step UI):

```sh
# Global (~/.copilot/mcp-config.json):
23step mcp install --global --local copilot

# Or repository-only (.github/mcp.json):
23step mcp install --repo --local copilot
```

## 5. Install the 23step Overlay desktop HUD (optional, macOS & Linux)

If the user wants the floating live HUD (with silent background auto-updates):

macOS (Homebrew Cask):

```sh
brew install --cask 23step/tap/23step-overlay
open -a "23step Overlay"
```

Linux: download `23step-overlay_<ver>_linux_<arch>.deb`, `.rpm`, or `.tar.gz` from https://github.com/23Step/23step/releases.

Open **Settings (`Cmd+,` on macOS / `Ctrl+,` on Linux)** and click **"Use local 23step serve (127.0.0.1:8787)"**.

## Check that it worked

```sh
curl -fsS http://127.0.0.1:8787/health
23step hooks status --global   # or --repo
23step doctor --offline
```

If MCP was installed, also run `23step mcp status --global` (or `--repo`).

Start a fresh GitHub Copilot CLI session so it loads `~/.copilot/hooks/23step.json` (or `.github/hooks/23step.json`) and any new MCP config. Send a prompt and open **http://127.0.0.1:8787** to view your local replay. Pause any sensitive repo later with `23step pause --repo`.
