# 23step Open (`23step-client`)

[![CI](https://github.com/23Step/23step-client/actions/workflows/ci.yml/badge.svg)](https://github.com/23Step/23step-client/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

The open-source local replay server, CLI, browser/desktop capture daemon, Desktop Overlay HUD, and coding-agent hooks for **[23step Open](https://open.23step.com)** and **[23step Cloud](https://23step.com)**.

- **100% Local Server (`23step serve`)**: Pure-Go SQLite (`~/.local/share/23step/local/index.db`) + local PNGs (`0700`/`0600`), standard OTLP `/v1/traces` & `/v1/logs`, embedded dark-mode replay UI with click reticles + DOM bounding boxes, live SSE, mid-run steering pins, secret/PII redaction, and Markdown/JSON export — **zero cloud, zero account, zero API key required**.
- **Universal GenAI / Vertex AI OTLP Mapper (`cli/pkg/otel`)**: Fans out Vertex AI (`google-genai`), OpenTelemetry GenAI, OpenLLMetry, OpenInference, and Vercel AI SDK spans into ordered `user_prompt` → `thought` → `tool_call` → `assistant_response` timelines without double-counting tokens.
- **Coding-Agent Hooks (`.agents/hooks/`, `.cursor/hooks/`, `integrations/grokbot/`)**: Embedded directly inside the signed `23step` binary (`23step hooks install --global --local-server claude codex cursor gemini antigravity cline grokbot`).
- **Hardened Desktop Overlay (`desktop/`)**: Electron floating HUD with ASAR integrity, locked Electron fuses, and OS Keychain token storage; connects to local `23step serve` on `127.0.0.1:8787` or 23step Cloud.

## Quick Start — 100% Local (Zero Account)

```bash
# macOS / Linux (Homebrew)
brew install 23step/tap/23step
brew install --cask 23step/tap/23step-overlay   # optional floating HUD on macOS

# 1. Start the local replay server on http://127.0.0.1:8787
23step serve --open

# 2. Wire your coding agents locally (no login or API key required)
23step hooks install --global --local-server claude codex cursor gemini antigravity
23step doctor
```

Direct Vertex AI / `google-genai` / OpenLLMetry / OpenInference / Vercel AI SDK agents can also export standard OTLP directly to `http://127.0.0.1:8787/v1/traces` and attach headless Chrome CDP click/screenshot capture via:

```bash
23step start --api http://127.0.0.1:8787 --headless --cdp http://127.0.0.1:9222 --join-session --session <id>
```

## Build & Hack Locally

```bash
git clone https://github.com/23Step/23step-client.git
cd 23step-client
make dev     # builds ./23step and launches ./23step serve --open
make test    # runs Go CLI, Desktop Overlay, hook, and open.23step.com tests
```

## Repository Layout

| Path | Description |
| --- | --- |
| `cli/cmd/23step/` | `23step` CLI entrypoint (`serve`, `start`, `stop`, `hooks`, `mcp-proxy`, `doctor`, `pause`, `redact`, `update`) |
| `cli/pkg/` | Public Go libraries (`contract`, `otel`, `client`, `reconcile`, `selfupdate`, `upload`) importable via `github.com/23Step/23step-client/cli/pkg/...` |
| `cli/internal/` | Client internals (`localserver`, `agent`, `authstore`, `capture`, `cdpinput`, `hooksinstall`, `tokenfile`, `urlprobe`, `x11`) |
| `desktop/` | Hardened Electron `23step Overlay` floating HUD |
| `.agents/hooks/`, `.cursor/hooks/`, `integrations/grokbot/` | Coding-agent hook scripts (run `make sync-hooks` after editing to update embedded copies) |
| `docs/` | Static site published via GitHub Pages at [open.23step.com](https://open.23step.com) |

## Contributing

Contributions are very welcome! This repository is the **upstream source of truth** for the 23step client, local server, OTLP mappers, hooks, Desktop Overlay, and `open.23step.com`. See [CONTRIBUTING.md](CONTRIBUTING.md) to get started in under a minute.

## Security

See [SECURITY.md](SECURITY.md) for vulnerability reporting and verifying official signed release binaries.
