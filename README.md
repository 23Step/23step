# 23step

[![CI](https://github.com/23Step/23step/actions/workflows/ci.yml/badge.svg)](https://github.com/23Step/23step/actions/workflows/ci.yml)
[![License: AGPL v3](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Docker: GHCR](https://img.shields.io/badge/docker-ghcr.io%2F23step%2F23step-0f766e.svg)](#self-hosted-server-docker)
[![open.23step.com](https://img.shields.io/badge/site-open.23step.com-0f766e.svg)](https://open.23step.com)
[![23step.com](https://img.shields.io/badge/cloud-23step.com-111827.svg)](https://23step.com)

**Open-source visual replay for AI coding agents — local single-binary server (`23step serve`), self-hosted team server (`ghcr.io/23step/23step`), CLI, Desktop Overlay, and OpenTelemetry hooks in one repository.**

23step records prompts, thinking traces, tool calls, shell commands, and browser clicks/screenshots into a searchable visual timeline. Run it locally on your machine with **23step Open**, or deploy a shared **self-hosted server** on your own infrastructure.

For full details, walkthroughs, and guides, visit **[open.23step.com](https://open.23step.com)** and **[23step.com](https://23step.com)**.

[Why Use 23step Open](#why-use-23step-open) · [Why Self-Host](#why-self-host-23step) · [Learn More](#learn-more) · [Quick Start](#quick-start) · [Build from Source](#build-from-source) · [Repository Layout](#repository-layout)

Works with **Claude Code**, **Cursor**, **OpenAI Codex**, **GitHub Copilot**, **Gemini CLI**, **Antigravity**, **Cline**, **Grok Bot**, and any **Vertex AI / `google-genai` / OpenTelemetry GenAI / OpenLLMetry / OpenInference / Vercel AI SDK** agent.

---

## Why Use 23step Open

Use **23step Open** (`23step serve`) when you want private, local-only agent replay on your own workstation:

- **Visual replay of agent runs:** Capture prompts, thinking traces, tool calls, shell commands, and browser clicks/screenshots (with click reticles and DOM bounding boxes) in an embedded replay UI.
- **Local-only storage:** Runs as a ~15 MB static Go binary bound to `127.0.0.1:8787`, storing plain SQLite (`~/.local/share/23step/local/index.db`) and PNG files on local disk (`0700`/`0600`) with no account, external database, or Docker required.
- **Search and context sharing across harnesses:** Search sessions across supported coding agents in one local index, and expose a local keyless MCP server (`http://127.0.0.1:8787/mcp`) so agents can inspect past runs and carry context between tools.
- **Live supervision & optional desktop HUD:** Watch active runs over SSE, add mid-run steering pins, enable optional prompt progress tracking, and run the optional floating **23step Overlay** app (`desktop/`).
- **Privacy controls built in:** Scrub secrets and PII offline (`23step redact`), exclude repositories with `.23stepignore`, pause recording anytime (`23step pause`), export runs as Markdown or JSON, and inspect your setup with `23step doctor`.
- **Bundled hooks & standard OTLP:** Coding-agent lifecycle hooks are embedded inside the signed `23step` binary, and `/v1/traces` and `/v1/logs` decode protobuf and hex-encoded OTLP/JSON telemetry directly.

See **[open.23step.com](https://open.23step.com)** for local feature walkthroughs, interactive demos, and per-agent setup guides.

## Why Self-Host 23step

Deploy **23step Self-Hosted** (`ghcr.io/23step/23step`, GNU AGPL-3.0) when you want a shared team server inside your own infrastructure:

- **Keep data inside your network:** Every prompt, thinking trace, diff, command output, and browser screenshot stays on your Docker host, VPN, or private VPC. The multi-arch (`linux/amd64`, `linux/arm64`) distroless container (`gcr.io/distroless/static-debian12:nonroot`) makes no outbound phone-home requests and supports air-gapped environments.
- **Simple to start, ready to scale:** Starts as a single container with no required environment variables — embedded SQLite (`meta.db`), a `/data` media volume, auto-persisted secrets (`.secrets.json`), and a first-run admin setup page (`/auth/local/setup`, auto-locked after creation). Add `docker-compose.postgres.yml` whenever you want Postgres 16 with forced Row-Level Security and a dedicated `/migrate` init container.
- **Shared team replay under AGPL-3.0:** Built-in local email/password authentication (`PBKDF2-HMAC-SHA256`) supports unlimited local users, with private, org, and public replay links shared across laptops, remote devboxes, and CI runners.
- **Authenticated MCP & PR badges on your domain:** Serves an OAuth 2.1 `/mcp` endpoint (with scoped `st_` API keys) so coding agents can read past team sessions, alongside direct **CodeStamp** SVG badges (`/s/{id}/codestamp.svg`) across GitHub, GitLab, Bitbucket, Azure DevOps, Gerrit, and self-hosted Git.
- **Bring your own LLM for `LastLook`:** Run optional in-process pre-merge code reviews using Gemini, OpenAI, Anthropic, or an OpenAI-compatible on-prem server such as Ollama, vLLM, or LiteLLM.
- **Shared client tooling:** Local `23step serve`, self-hosted core (`ghcr.io/23step/23step`), Enterprise self-hosted (`ghcr.io/23step/23step-ee`), and managed 23step Cloud all use the same signed `23step` CLI, hooks, OTLP format, and Desktop Overlay.
- **Optional Enterprise self-hosted modules:** For organizations that need SSO (Generic OIDC, Microsoft Entra ID, or Trusted Auth Proxy), Cloud Badge Relay for firewalled PRs, Shared Team Brain, Attest governance, or the commercial AI Marketplace plugins, `ghcr.io/23step/23step-ee` runs as a drop-in Compose override verified offline via a signed `STEP23_LICENSE_KEY`.

See **[open.23step.com/#self-host](https://open.23step.com/#self-host)** for self-hosting details, or visit **[23step.com](https://23step.com)** for managed hosting and Enterprise licensing.

## Learn More

- **[open.23step.com](https://open.23step.com)** — 23step Open overview, local workflows, [getting-started guides](https://open.23step.com/getting-started.md) (Claude Code, Cursor, Codex, Antigravity, Gemini CLI), and the [self-hosting guide](https://open.23step.com/#self-host).
- **[23step.com](https://23step.com)** — Full platform overview, managed 23step Cloud, [documentation](https://23step.com/docs), [security & verification](https://23step.com/security), and [pricing & Enterprise licensing](https://23step.com/pricing).

---

## Quick Start

### Local (23step Open)

Install the CLI via Homebrew or PyPI (bundles the native static binary):

```bash
# macOS / Linux (Homebrew)
brew install 23step/tap/23step
brew install --cask 23step/tap/23step-overlay   # optional floating HUD on macOS

# Linux / macOS / Windows (PyPI)
pip install 23step
# or run without installing globally:
uvx 23step serve --open
```

Linux APT (`https://open.23step.com/apt`), DNF/RPM (`https://open.23step.com/rpm/23step.repo`), Alpine `.apk`, Arch `.pkg.tar.zst`, and Windows `.zip` packages are also available — see [open.23step.com](https://open.23step.com/#quickstart) and [GitHub Releases](https://github.com/23Step/23step/releases).

Start the local replay server and wire your coding agents:

```bash
23step serve --open
23step hooks install --global --local-server claude codex cursor copilot gemini antigravity
23step mcp install --global --local claude codex cursor copilot gemini antigravity
23step doctor
```

For full per-agent instructions, see [open.23step.com/getting-started.md](https://open.23step.com/getting-started.md).

### Self-Hosted Server (Docker)

**Single container (embedded SQLite, AGPL-3.0):**

```bash
docker run -d --name 23step \
  -p 8080:8080 \
  -v step23_data:/data \
  ghcr.io/23step/23step:latest
```

Open `http://localhost:8080` to create your first admin account (the setup form locks automatically once created). Health checks are served at `GET /health`.

**Docker Compose (SQLite, Postgres 16 RLS, or Enterprise override):**

```bash
git clone https://github.com/23Step/23step.git
cd 23step
cp .env.example .env

# Embedded SQLite
docker compose up -d

# Postgres 16 + forced Row-Level Security + /migrate init container
docker compose -f docker-compose.yml -f docker-compose.postgres.yml up -d

# Enterprise Edition (requires STEP23_LICENSE_KEY or STEP23_LICENSE_KEY_FILE in .env)
docker compose -f docker-compose.yml -f docker-compose.ee.yml up -d
```

For Postgres or multi-replica deployments, update the default credentials in [`server/postgres-init.sql`](server/postgres-init.sql) and set explicit `>= 32`-character `STEP23_MEDIA_KEY` and `STEP23_SESSION_SECRET` values in `.env`. See [`.env.example`](.env.example) for BYOK `LastLook` LLM provider settings (`GEMINI_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, or `STEP23_LLM_PROVIDER=openai_compatible`), Enterprise SSO options, and Cloud Badge Relay variables. Standalone `23step-server_*` tarballs (`linux`/`darwin`, `amd64`/`arm64`) are published on [GitHub Releases](https://github.com/23Step/23step/releases).

**Connect your CLI, hooks, MCP, and optional Overlay:**

```bash
23step login --api https://23step.internal.corp
23step hooks install --global --api https://23step.internal.corp claude cursor codex copilot gemini antigravity
23step mcp install --global --url https://23step.internal.corp/mcp claude cursor codex copilot gemini antigravity
23step doctor
```

In the optional **23step Overlay** desktop app (`desktop/`), open Settings (`Cmd+,` / `Ctrl+,`), set your self-hosted **API URL** and **Web App URL**, and add an API key.

### Direct OTLP / Vertex AI & Browser Capture

Point any OpenTelemetry GenAI, Vertex AI (`google-genai`), OpenLLMetry, OpenInference, or Vercel AI SDK agent at `http://127.0.0.1:8787/v1/traces` (or `https://<your-self-hosted-server>/v1/traces`). To attach headless Chrome CDP click and screenshot capture to the same session:

```bash
23step start \
  --api http://127.0.0.1:8787 \
  --headless \
  --cdp http://127.0.0.1:9222 \
  --join-session \
  --session <session-id>
```

## Build from Source

```bash
git clone https://github.com/23Step/23step.git
cd 23step

make dev                 # builds ./23step CLI and opens local UI on http://127.0.0.1:8787
make build-server        # builds pure AGPL-3.0 ./23step-api and ./23step-migrate
make docker-build        # builds local AGPL-3.0 Docker image (23step:local)
make check-ee-boundary   # verifies default OSS build imports zero server/ee/ packages
make test                # runs EE boundary, CLI, Desktop Overlay, hook, docs & packaging tests
make test-server         # runs SQLite self-host server, LastLook & licensing tests
```

## Repository Layout

| Path | Description |
| --- | --- |
| `cli/cmd/23step/` | `23step` CLI entrypoint (`serve`, `start`, `stop`, `login`, `hooks`, `mcp`, `mcp-proxy`, `doctor`, `pause`, `redact`, `update`) |
| `cli/pkg/` | Public Go packages (`client`, `contract`, `launcher`, `otel`, `reconcile`, `selfupdate`, `upload`, `viewer`) importable via `github.com/23Step/23step/cli/pkg/...` |
| `cli/internal/` | Local server & capture internals (`agent`, `authstore`, `capture`, `cdpinput`, `hooksinstall`, `localserver`, `tokenfile`, `urlprobe`, `x11`) |
| `desktop/` | Hardened Electron `23step Overlay` floating HUD (`AGPL-3.0`) |
| `server/cmd/`, `server/internal/` | Self-hosted AGPL-3.0 team server (`23step-api`, `23step-migrate`, embedded SQLite or Postgres 16 RLS, unlimited local users, OAuth 2.1 MCP, direct CodeStamp PR badges, BYOK LastLook) |
| `server/ee/`, `**/*_ee.go` | Commercial Enterprise modules ([`server/ee/LICENSE`](server/ee/LICENSE)) — compiled only with `-tags ee` and unlocked via offline Ed25519 `STEP23_LICENSE_KEY` |
| `e2e/`, `server/test/` | Containerized installer, local, self-hosted OSS + EE Docker, and agent harness E2E test suites |
| `.agents/hooks/`, `.cursor/hooks/`, `integrations/grokbot/` | Coding-agent hook scripts (run `make sync-hooks` after editing to update embedded copies) |
| `docs/` | Static site & hosted APT/RPM repos published at [open.23step.com](https://open.23step.com) |
| `packaging/` | Release packaging scripts (PyPI binary wheels, Homebrew formula renderer, Linux `.deb`/`.rpm`/`.apk`/Arch builders) |

## Licensing, Contributing & Security

- **Core Platform (`AGPL-3.0`):** See [`LICENSE`](LICENSE) — covers the CLI, local `23step serve`, Desktop Overlay, hooks, and self-hosted core server (`ghcr.io/23step/23step`).
- **Enterprise Edition (`LicenseRef-23step-Enterprise`):** See [`server/ee/LICENSE`](server/ee/LICENSE) and [`COMMERCIAL_LICENSE.md`](COMMERCIAL_LICENSE.md) for offline Enterprise license keys and AGPL-3.0 commercial waivers.
- **Trademarks:** See [`TRADEMARK.md`](TRADEMARK.md).
- **Contributing:** PRs are welcome — see [`CONTRIBUTING.md`](CONTRIBUTING.md).
- **Security:** See [`SECURITY.md`](SECURITY.md) for vulnerability reporting and release verification.
- **Websites:** [open.23step.com](https://open.23step.com) · [23step.com](https://23step.com)
