# 23step Desktop Overlay (macOS & Linux)

Standalone Electron floating right-edge overlay for monitoring live **cloud and local** 23step agent runs in real time.

## Why Use 23step Overlay?

- **Always-on HUD, no browser tab required:** While the web app includes a live dock inside open `app.23step.com` tabs, the Electron app stays pinned to the right edge of your screen across every macOS Space, Linux workspace, IDE, terminal, and full-screen window—click-through everywhere outside interactive pills/cards so it never steals focus.
- **Cloud, remote VM, and local runs in one stream:** Connects directly to the 23step HTTP/SSE API (`GET /app/live/events`) via OAuth 2.1 (`23step login` or **Sign in with Browser** in Settings) or an optional static `runs:read` API key—completely independent of the local `23step` capture daemon—so Cursor Cloud Agents, remote Linux VMs, OTLP-only runs, and squad/team runs appear immediately alongside local coding agents.
- **Peripheral awareness without context-switching:** Color-coded thinking-stage halos, start/completion flashes, live screenshot shutter popups with token usage, and 1-click `Open step →` links let you supervise multiple parallel agents at a glance and jump in with mid-run feedback only when needed.
- **Background local session reconciliation:** Periodically runs `23step reconcile` every 20 seconds in the background (when the `23step` CLI is installed and your key also has `runs:write`), syncing local Claude Code, Codex, Cursor, Antigravity, Gemini CLI, Cline, and Grok Bot transcripts so missed hook events, titles, git branches, and idle turns stay consistent automatically.
- **Built-in noise control, quota tracking & verified auto-updates:** Separates subagents and background commands into a **Background** tab and Session Marketplace plugins into a **Plugins** tab (both with notifications off by default), lets you mute squad or team alerts on demand, displays monthly step quota in the tray/drawer, and stages SHA-256-verified updates when idle.

## Features

- **Right-edge floating dock:** Non-activating transparent overlay pinned to the right edge of your screen (click-through outside interactive pills/cards) with a macOS Menu Bar / Linux System Tray icon.
- **Live animations:**
  - **3× yellow flash** when a new agent starts (with live token count), turning **green** once started
  - **Smooth radial-blur pulse** and conic progress ring while running (`Starting`, `Reading prompt`, `Thinking`, `Running <tool>`, `Running command`, `Capturing screen`, `Analyzing output`, `Subagent active`, `Synthesizing`)
  - **Screenshot shutter flash + expanding preview card** above the dock showing the live screenshot thumbnail, caption, step link, and **tokens used**
  - **Continuous blue blink** when an agent finishes while it lingers on the rail for 30s (turns steady blue once hovered or clicked); completed runs stay in the expanded view with a direct `Open step →` link
- **Dot highlight status overlay:** Hovering any dot opens a status card with thinking stage, thinking level, live progress bar (rough estimate by default, or accurate agent estimates when enabled), elapsed duration, tokens used, and `Open step →`.
- **Expanded drawer:** Shows active thinking stages, live progress bars, token usage, and completed runs (using rough telemetry/history estimates by default, or opt-in accurate agent estimates when enabled in Settings or during setup).
- **Settings window (`Cmd+,` / Menu Bar → `Settings…` / `⚙` in panel):**
  - **Hide overlay:** Toggle the floating dock off/on while keeping Settings accessible from the menu bar
  - **Reopen after restart:** Automatically reopen packaged 23step Overlay installs after a system restart / login (on by default via native macOS Login Items / `SMAppService` and Linux `~/.config/autostart/23step-overlay.desktop`; toggleable in Settings → General or the Menu Bar / Tray menu, and suppressible with `STEP23_NO_LOGIN_ITEM=1`)
  - **Monitor / Display:** Choose which connected monitor hosts the floating overlay (with a visual screen arrangement picker, quick "Next monitor" toggle in Settings/panel header, and a Menu Bar / Tray **Monitor** submenu; automatically falls back to Primary when unplugged and returns when reconnected)
  - **Show logo on overlay:** Toggle the stepping-stairs brand mark on the rail and `Live Agents` header
  - **Use accurate progress bar:** Off by default (uses a rough estimate based on steps, time, and run history with zero extra tokens); toggle on anytime in Settings or pass `--progress-bar` to `install.sh` to use agent-provided progress estimates (plan checklists and scope tags)
  - **Notifications, Blinking & Animations:** Quickly filter live notifications directly from the overlay's bell button or Settings with one-click presets (`All`, `Questions & Screenshots`, `Quiet`) or granular per-stage toggles for popups and blinks (Ask a question and Screenshots pop-ups are on by default; Run started and Completed pop-ups are off by default while all dot blinks stay on), plus thinking-stage radial-blur pulse & speed, glow radius, blink count (`1×–8×`), blink speed (`200ms–1200ms`), and popup duration with live preview buttons (`Test Start`, `Test Question`, `Test Blur`, `Test Shot`, `Test Done`)
  - **23step API Connection:** Configure `API URL`, `Web App URL`, and `runs:read` API key (encrypted with macOS Keychain / Linux Secret Service via Electron `safeStorage`)

## Quick Start

1. **Install the packaged, Apple Developer ID signed & notarized, auto-updating app** (`23step Overlay.app` on macOS 12+, `~/.local/opt/23step-overlay` + `~/.local/bin/23step-overlay` on Linux):

   - **macOS Homebrew (recommended):**
     ```bash
     brew install --cask 23step/tap/23step-overlay
     brew install 23step/tap/23step   # optional: signed 23step + 23step-mcp CLI for background reconcile
     open -a "23step Overlay"
     ```
   - **Linux Debian / Ubuntu (GPG-signed APT):**
     ```bash
     sudo install -m 0755 -d /usr/share/keyrings
     curl -fsSL https://api.23step.com/dist/23step.gpg | sudo tee /usr/share/keyrings/23step.gpg >/dev/null
     echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/23step.gpg] https://api.23step.com/dist/apt stable main" | sudo tee /etc/apt/sources.list.d/23step.list >/dev/null
     sudo apt-get update && sudo apt-get install -y 23step 23step-overlay
     ```
   - **Linux Fedora / RHEL / SUSE (GPG-signed RPM/DNF):**
     ```bash
     sudo tee /etc/yum.repos.d/23step.repo >/dev/null <<'EOF'
     [23step]
     name=23step
     baseurl=https://api.23step.com/dist/rpm
     enabled=1
     gpgcheck=1
     repo_gpgcheck=1
     gpgkey=https://api.23step.com/dist/23step.gpg.asc
     EOF
     sudo dnf install -y 23step 23step-overlay
     ```
   - **macOS direct download (Apple Silicon & Intel):**
     - GitHub Releases (`23Step/23step`): https://github.com/23Step/23step/releases/latest
     - Homebrew Cask (macOS 13+): `brew install --cask 23step/tap/23step-overlay`
   - **macOS & Linux one-line installer (CLI + MCP + Overlay):**
     ```bash
     curl -fsSL https://api.23step.com/install.sh | sh -s -- --overlay
     ```
     - **macOS (`arm64` & `amd64`):** Unpacks the Apple Developer ID signed & notarized `~/Applications/23step Overlay.app` (verifying its Developer ID signature and preserving it intact) and opens it in the background automatically (`STEP23_NO_LAUNCH_OVERLAY=1` skips auto-launch).
     - **Linux (`amd64` & `arm64`):** Extracts `~/.local/opt/23step-overlay` and symlinks `~/.local/bin/23step-overlay`. Start it in the background with:
       ```bash
       nohup ~/.local/bin/23step-overlay >/dev/null 2>&1 &
       ```

2. **Sign in via OAuth 2.1 (recommended) or connect a static API key:**
   - **Recommended (OAuth 2.1):** Run `23step login` in your terminal—or on first launch open **23step Overlay Settings** (`Cmd+,` / `Ctrl+,` or Menu Bar → **Settings…**) and click **Sign in with Browser (OAuth 2.1)**. Short-lived access tokens and rotating refresh tokens are saved to `~/.config/23step/credentials.json` (`0600`) and shared across the CLI, hooks, and overlay.
   - **Optional fallback (static API key in OS Keychain):** If you prefer not to sign in interactively (and your org allows static API keys), mint a key at [app.23step.com/app/account](https://app.23step.com/app/account) with `runs:read` and `runs:write`, paste it under **23step API Connection** in Settings, and click **Save Connection**—the app encrypts it via **macOS Keychain** (or **Linux Secret Service**) using Electron `safeStorage` so no plaintext token is written to `config.json`.
   - **Optional (CLI / headless key file):** The overlay also reads `~/.config/23step/credentials.json`, `~/.config/23step/token`, `~/.config/23step-otel-key`, `STEP23_TOKEN`, and `STEP23_OTEL_KEY` automatically:
     ```bash
     mkdir -p ~/.config/23step && chmod 700 ~/.config/23step
     printf '%s\n' 'st_REPLACE_WITH_YOUR_KEY' > ~/.config/23step/token
     chmod 600 ~/.config/23step/token
     ```

Or run from source during development:

```bash
cd desktop
npm install
npm start
```

### Automatic Updates

Packaged builds automatically check `https://github.com/23Step/23step/releases/latest/download/manifest.json` in the background (overridable via `STEP23_UPDATE_URL`), verify Ed25519 manifest signatures when pinned, SHA-256 digests, and Apple Developer ID code signatures on macOS (refusing downgrades to unsigned or older builds), stage full-bundle or delta updates, and apply them when idle (configurable under **Settings → Software Updates** or the tray menu's **Check for Updates…**). macOS Homebrew Cask installs (`auto_updates true`) also self-update via the signed full-bundle updater when `/Applications/23step Overlay.app` is writable, falling back to `brew update && brew upgrade --cask 23step-overlay` on read-only/MDM installs; Linux APT and RPM installs report the package-manager upgrade command instead of mutating managed files in place.

### Configuration

You can configure preferences, the API URL, and your `runs:read` API key in three ways:

1. **Settings window (recommended):** Click the tray/menu-bar icon → **Settings…** (`Cmd+,`) or the `⚙` icon in the overlay panel. Tokens are encrypted with **macOS Keychain** / **Linux Secret Service** via Electron `safeStorage` and stored as ciphertext inside mode-`0600` `config.json` in your OS user-data directory (falling back to mode-`0600` storage only in headless environments without an active OS keyring; legacy plaintext tokens in `config.json` are migrated to Keychain automatically on startup).
2. **Environment variables:**
   ```bash
   STEP23_API=https://api.23step.com STEP23_TOKEN=st_... npm start
   ```
3. **CLI flags:**
   ```bash
   npx electron . --api https://api.23step.com --token-file ~/.config/23step/token
   ```
