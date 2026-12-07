# 23step

[![CI](https://github.com/23Step/23step/actions/workflows/ci.yml/badge.svg)](https://github.com/23Step/23step/actions/workflows/ci.yml)
[![License: AGPL v3](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Site](https://img.shields.io/badge/site-open.23step.com-111827.svg)](https://open.23step.com)

**Open-source visual replay platform for AI coding agents — CLI, Desktop Overlay, OpenTelemetry hooks, and self-hosted team server in one repository.**

Record every prompt, thinking trace, tool call, shell command, and browser click/screenshot into a single visual timeline — **100% locally on your machine with zero cloud or account required**.

Works with **Claude Code**, **Cursor**, **OpenAI Codex**, **Gemini CLI**, **Antigravity**, **Cline**, **Grok Bot**, and any **Vertex AI / `google-genai` / OpenTelemetry GenAI / OpenLLMetry / OpenInference / Vercel AI SDK** agent.

---

## Why 23step

- **Single-Binary Local Replay Server (`23step serve`)**: Pure-Go SQLite (`~/.local/share/23step/local/index.db`) + local PNGs (`0700`/`0600`), standard OTLP `/v1/traces` & `/v1/logs`, embedded dark-mode replay UI with click reticles + DOM bounding boxes, live SSE, mid-run steering pins, secret/PII redaction, and Markdown/JSON export — ~15 MB static binary, zero external databases.
- **Universal GenAI / Vertex AI OTLP Mapper (`cli/pkg/otel`)**: Decodes protobuf and standard hex-encoded OTLP/JSON and fans out multi-part LLM spans into ordered `user_prompt` → `thought` → `tool_call` → `assistant_response` timelines without double-counting tokens.
- **Zero-`curl | sh` Coding-Agent Hooks**: Lifecycle hooks for Claude Code, Cursor, Codex, Gemini CLI, Antigravity, Cline, and Grok Bot are embedded directly inside the signed `23step` binary (`23step hooks install --global --local-server ...`).
- **Hardened Desktop Overlay (`desktop/`)**: Optional Electron floating HUD with ASAR integrity, locked Electron fuses, and OS Keychain token storage — connects directly to local `23step serve` (`127.0.0.1:8787`) or [23step Cloud](https://23step.com).
- **Privacy & Security by Default**: Binds strictly to loopback `127.0.0.1:8787` (refuses non-loopback binds without `--token`), scrubs secrets/PII offline (`23step redact`), supports `.23stepignore` and `23step pause`, and verifies binary provenance with `23step doctor`.

## Quick Start — 100% Local (Zero Account)

```bash
# macOS / Linux (Homebrew)
brew install 23step/tap/23step
brew install --cask 23step/tap/23step-overlay   # optional floating HUD on macOS

# Linux / macOS / Windows (PyPI — bundles native static binary, zero Go toolchain needed)
pip install 23step
# or run without installing globally:
uvx 23step serve --open
```

- **Debian / Ubuntu (APT):** hosted repo at `https://open.23step.com/apt` or download `.deb` from [GitHub Releases](https://github.com/23Step/23step/releases)
- **Fedora / RHEL / Rocky (DNF/RPM):** `sudo curl -fsSL https://open.23step.com/rpm/23step.repo -o /etc/yum.repos.d/23step.repo && sudo dnf install -y 23step`
- **Alpine / Arch / Windows:** download `.apk`, `.pkg.tar.zst`, or `windows_amd64.zip` / `windows_arm64.zip` from [GitHub Releases](https://github.com/23Step/23step/releases)

```bash
# 1. Start the local replay server (http://127.0.0.1:8787)
23step serve --open

# 2. Wire your coding agents locally (no login or API key required)
23step hooks install --global --local-server claude codex cursor gemini antigravity
23step doctor
```

### Direct Vertex AI / OTLP + Browser Click Capture

Point any OpenTelemetry GenAI, Vertex AI (`google-genai`), OpenLLMetry, OpenInference, or Vercel AI SDK agent at `http://127.0.0.1:8787/v1/traces`, and optionally attach headless Chrome CDP click/screenshot capture to the same session:

```bash
23step start \
  --api http://127.0.0.1:8787 \
  --headless \
  --cdp http://127.0.0.1:9222 \
  --join-session \
  --session <session-id>
```

## Build & Develop Locally

```bash
git clone https://github.com/23Step/23step.git
cd 23step
make dev     # builds ./23step and opens http://127.0.0.1:8787
make test    # runs Go CLI, Desktop Overlay, hook, and open.23step.com tests
```

## Repository Layout

| Path | Description |
| --- | --- |
| `cli/cmd/23step/` | `23step` CLI entrypoint (`serve`, `start`, `stop`, `hooks`, `mcp-proxy`, `doctor`, `pause`, `redact`, `update`) |
| `cli/pkg/` | Public Go packages (`contract`, `otel`, `client`, `reconcile`, `selfupdate`, `upload`, `viewer`) importable via `github.com/23Step/23step/cli/pkg/...` |
| `cli/internal/` | Local server & capture internals (`localserver`, `agent`, `authstore`, `capture`, `cdpinput`, `hooksinstall`, `tokenfile`, `urlprobe`, `x11`) |
| `desktop/` | Hardened Electron `23step Overlay` floating HUD (`AGPL-3.0`) |
| `server/cmd/`, `server/internal/` | Self-hosted AGPL-3.0 team server (`23step-api`, `23step-migrate`, embedded SQLite or Postgres 16 RLS, unlimited local users, OAuth 2.1 MCP, direct CodeStamp PR badges, BYOK LastLook) |
| `server/ee/`, `**/*_ee.go` | Commercial Enterprise modules ([`server/ee/LICENSE`](server/ee/LICENSE)) — compiled only with `-tags ee` and unlocked via offline Ed25519 `STEP23_LICENSE_KEY` (OIDC, Auth Proxy, Microsoft Entra ID SSO, Cloud Badge Relay, Shared Team Brain, Attest governance, AI Marketplace plugins) |
| `e2e/`, `server/test/` | Containerized installer, local, self-hosted OSS + EE Docker, and agent harness E2E test suites |
| `.agents/hooks/`, `.cursor/hooks/`, `integrations/grokbot/` | Coding-agent hook scripts (run `make sync-hooks` after editing to update embedded copies) |
| `docs/` | Static site & hosted APT/RPM repos published at [open.23step.com](https://open.23step.com) |
| `packaging/` | Release packaging scripts (PyPI binary wheels, Homebrew formula renderer, Linux `.deb`/`.rpm`/`.apk`/Arch builders) |

## Quick Start — Self-Hosted Team Server (Docker · AGPL-3.0)

```bash
# Single-container SQLite default (unlimited local users, zero external DB)
docker run -d --name 23step \
  -p 8080:8080 \
  -v step23_data:/data \
  ghcr.io/23step/23step:latest

# Or with Docker Compose (add -f docker-compose.postgres.yml for Postgres 16 RLS)
cp .env.example .env
docker compose up -d

# Enterprise Edition (adds OIDC/Auth Proxy/Entra ID SSO, Shared Team Brain, Attest & AI plugins)
docker compose -f docker-compose.yml -f docker-compose.ee.yml up -d
```

## Editions & Licensing

- **23step Open & Self-Hosted Core (`AGPL-3.0` — [`LICENSE`](LICENSE)):** Single-binary local server (`23step serve`), CLI, Desktop Overlay, hooks, and self-hosted Docker team server (`ghcr.io/23step/23step`) with **unlimited local email/password users**, SQLite or Postgres 16 forced RLS, OAuth 2.1 MCP, direct CodeStamp PR badges, and in-process **LastLook (BYOK)** reviews.
- **23step Enterprise Self-Hosted (`LicenseRef-23step-Enterprise` — [`server/ee/LICENSE`](server/ee/LICENSE)):** `ghcr.io/23step/23step-ee` (`-tags ee`) unlocked offline with a signed `STEP23_LICENSE_KEY` (zero phone-home). Adds Enterprise SSO (Generic OIDC, Trusted Auth Proxy, Microsoft Entra ID), Cloud Badge Relay for firewalled PRs, Shared Team Brain hybrid RAG, Attest governance (SOC 2 / GDPR / ISO 27001), and the full AI Marketplace plugin suite. Commercial AGPL-3.0 waivers are also available — see [COMMERCIAL_LICENSE.md](COMMERCIAL_LICENSE.md).
- **23step Cloud (Managed — [23step.com](https://23step.com)):** Hosted multi-tenant workspaces powered by the exact same codebase, CLI, and hooks.
- **Trademarks:** See [TRADEMARK.md](TRADEMARK.md).

## Contributing & Security

- **Contributing:** PRs are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) for the 30-second dev loop and guidelines.
- **Security:** See [SECURITY.md](SECURITY.md) for vulnerability reporting and verifying signed release binaries.
- **Website:** [open.23step.com](https://open.23step.com)
