# 23step

[![CI](https://github.com/23Step/23step/actions/workflows/ci.yml/badge.svg)](https://github.com/23Step/23step/actions/workflows/ci.yml)
[![License: AGPL v3](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Docker: GHCR](https://img.shields.io/badge/docker-ghcr.io%2F23step%2F23step-0f766e.svg)](#self-host-in-60-seconds)
[![Site](https://img.shields.io/badge/site-open.23step.com-111827.svg)](https://open.23step.com)

**Open-source visual replay platform for AI coding agents — self-hosted team server, single-binary local server, CLI, Desktop Overlay, and OpenTelemetry hooks in one repository.**

Record every prompt, thinking trace, tool call, shell command, and browser click/screenshot into a single searchable visual timeline. **Self-host a shared team server inside your own VPC with one `docker run` — unlimited users, zero per-seat fees, and zero cloud required** — or run 100% locally on your laptop with `23step serve`.

[Why Self-Host](#why-self-host-23step) · [Self-Host in 60s (Docker)](#self-host-in-60-seconds) · [Enterprise Edition](#enterprise-self-hosted) · [Compare Editions](#compare-deployment-options) · [Solo Local Binary](#solo-local-quick-start) · [Build from Source](#build-from-source)

Works with **Claude Code**, **Cursor**, **OpenAI Codex**, **GitHub Copilot**, **Gemini CLI**, **Antigravity**, **Cline**, **Grok Bot**, and any **Vertex AI / `google-genai` / OpenTelemetry GenAI / OpenLLMetry / OpenInference / Vercel AI SDK** agent.

---

## Why Self-Host 23step

Most developer tools either bury self-hosting behind four containers and a 90-line `.env` file, or cripple the open-source build with artificial seat caps. **23step Self-Hosted (`ghcr.io/23step/23step`)** gives your team the complete core replay server under **GNU AGPL-3.0** — built for day-one simplicity and real VPC hardening:

- **One Container to Start, Postgres 16 RLS When You Scale:** Boots with **zero required environment variables** — embedded SQLite (`meta.db`), local media volume (`/data`), auto-persisted secrets (`.secrets.json`), and a one-time first-run admin setup (`/auth/local/setup`, auto-locks after creation). Add `docker-compose.postgres.yml` anytime for **Postgres 16 with forced Row-Level Security**, least-privilege `step23_migrator` and `step23_runtime` roles (`NOSUPERUSER NOBYPASSRLS`), and a dedicated `/migrate` init container.
- **Unlimited Users, Zero Per-Seat Tax:** Built-in local email/password auth (salted `PBKDF2-HMAC-SHA256`, 210,000 iterations) supports **unlimited local users** free forever — no seat caps, no trial cliffs, no paywalled team sharing. Share private, org, or public replay links across laptops, remote devboxes, and CI runners.
- **Total Data Sovereignty (Air-Gap Ready):** Every prompt, thought trace, diff, command output, and browser screenshot stays inside your Docker host, VPN, or private VPC. Multi-arch (`linux/amd64`, `linux/arm64`) images run static `CGO_ENABLED=0` Go binaries on **`gcr.io/distroless/static-debian12:nonroot`**, make **zero outbound phone-home calls**, and are CI-audited (`make check-ee-boundary`) to contain zero proprietary code in the default OSS build.
- **In-Process AI PR Reviews with Your Own LLM (`LastLook` BYOK):** Automated pre-merge code reviews run directly inside the server binary — no Temporal cluster, no worker fleet, and no Cloud AI credit meter. Plug in **Gemini**, **OpenAI**, or **Anthropic**, or point at **on-prem Ollama, vLLM, or LiteLLM** so even AI reviews never leave your network.
- **OAuth 2.1 MCP Server & Live PR Badges on Your Domain:** Serves an authenticated `/mcp` endpoint (OAuth 2.1 + scoped `st_` API keys) so coding agents can inspect past runs across your team, plus native **CodeStamp** PR badges (`/s/{id}/codestamp.svg`) across GitHub, GitLab, Bitbucket, Azure DevOps, Gerrit, and self-hosted Git.
- **Same CLI, Zero Lock-In:** Solo local (`23step serve`), self-hosted Docker (`ghcr.io/23step/23step`), Enterprise (`ghcr.io/23step/23step-ee`), and [23step Cloud](https://23step.com) share the exact same signed `23step` CLI, embedded hooks, OTLP ingest, and Electron Overlay HUD. Moving between them is a two-command endpoint switch — never a workflow rewrite.

## Self-Host in 60 Seconds

### 1. Start the server (AGPL-3.0)

**Zero-config single container (embedded SQLite):**

```bash
docker run -d --name 23step \
  -p 8080:8080 \
  -v step23_data:/data \
  ghcr.io/23step/23step:latest
```

Open `http://localhost:8080` to create your first admin account (the setup form locks automatically once created). Health checks are served at `GET /health`.

**Docker Compose — SQLite or team / HA Postgres 16 with forced RLS:**

```bash
git clone https://github.com/23Step/23step.git
cd 23step
cp .env.example .env

# Option A: Single-container SQLite (persists meta.db, media & .secrets.json in /data)
docker compose up -d

# Option B: Postgres 16 + forced Row-Level Security + /migrate init container
docker compose -f docker-compose.yml -f docker-compose.postgres.yml up -d
```

> For Postgres or multi-replica deployments, replace the default passwords in [`server/postgres-init.sql`](server/postgres-init.sql) and set explicit `>= 32`-character `STEP23_MEDIA_KEY` and `STEP23_SESSION_SECRET` values in `.env` (see [`.env.example`](.env.example)). Prefer bare metal or `systemd` without Docker? Download static `23step-server_*` tarballs (`linux`/`darwin`, `amd64`/`arm64`) from [GitHub Releases](https://github.com/23Step/23step/releases).

### 2. Connect your team's CLI, hooks, MCP & Overlay

On each developer workstation (or remote devbox / CI runner):

```bash
# Install the CLI (see Solo Local Quick Start below for PyPI, APT, RPM & Windows)
brew install 23step/tap/23step

# Authenticate via OAuth 2.1 PKCE (use http://localhost:8080 for local eval; add --no-browser on headless VMs)
23step login --api https://23step.internal.corp

# Install coding-agent hooks & MCP pointed at your server
23step hooks install --global --api https://23step.internal.corp claude cursor codex copilot gemini antigravity
23step mcp install --global --url https://23step.internal.corp/mcp claude cursor codex copilot gemini antigravity
23step doctor
```

Using the optional **23step Overlay** desktop HUD (`desktop/`)? Open Settings (`Cmd+,` / `Ctrl+,`), set your self-hosted **API URL** and **Web App URL**, and paste an API key — tokens are encrypted in macOS Keychain or Linux Secret Service via Electron `safeStorage`.

### 3. Enable in-process `LastLook` PR reviews (optional · BYOK)

Add any **one** LLM provider to `.env` and restart the container — `LastLook` runs in-process with zero extra services:

```bash
# Gemini AI Studio
GEMINI_API_KEY=AIza...

# Or OpenAI
# STEP23_LLM_PROVIDER=openai
# OPENAI_API_KEY=sk-...

# Or Anthropic
# STEP23_LLM_PROVIDER=anthropic
# ANTHROPIC_API_KEY=sk-ant-...

# Or 100% on-prem Ollama / vLLM / LiteLLM (OpenAI-compatible)
# STEP23_LLM_PROVIDER=openai_compatible
# STEP23_LLM_BASE_URL=http://host.docker.internal:11434/v1
# STEP23_LLM_MODEL=qwen2.5-coder:32b
```

## Enterprise Self-Hosted

Need corporate SSO, PR badges behind a strict firewall, Shared Team Brain, or compliance governance? Switch to `ghcr.io/23step/23step-ee:latest` (`-tags ee`, [`server/ee/LICENSE`](server/ee/LICENSE)) as a drop-in Compose override — **same data volume, same Postgres schema, same CLI & hooks**:

```bash
# Add STEP23_LICENSE_KEY (or STEP23_LICENSE_KEY_FILE) to .env, then run:
docker compose -f docker-compose.yml -f docker-compose.ee.yml up -d

# Or pair Enterprise with Postgres 16 + forced Row-Level Security:
docker compose -f docker-compose.yml -f docker-compose.postgres.yml -f docker-compose.ee.yml up -d
```

### Authentication & SSO options

Configure any combination in [`.env.example`](.env.example):

| Auth Mode | Edition | Key Env Vars | Best For |
| --- | --- | --- | --- |
| **Local email + password** | **AGPL-3.0 (Free)** | `STEP23_LOCAL_AUTH=1` (optional `STEP23_LOCAL_ADMIN_EMAIL` / `_PASSWORD`) | Unlimited local users, homelabs, teams, air-gapped VPCs |
| **Generic OIDC** | Enterprise (`ee`) | `STEP23_OIDC_ISSUER`, `STEP23_OIDC_CLIENT_ID`, `STEP23_OIDC_CLIENT_SECRET` | Okta, Keycloak, Authentik, PocketID, Dex, Authelia (PKCE `S256` + `RS256`/`ES256` JWKS) |
| **Trusted Auth Proxy** | Enterprise (`ee`) | `STEP23_AUTH_PROXY_HEADER`, `STEP23_AUTH_PROXY_TRUSTED_CIDRS` | Tailscale Serve, Cloudflare Access, Pomerium, `oauth2-proxy` (fail-closed CIDR allowlist) |
| **Microsoft Entra ID** | Enterprise (`ee`) | `STEP23_MICROSOFT_CLIENT_ID`, `STEP23_MICROSOFT_CLIENT_SECRET`, `STEP23_MICROSOFT_TENANT` | Microsoft 365 / Entra ID directories |

### Additional Enterprise capabilities

- **Cloud Badge Relay for firewalled GitHub/GitLab PRs:** Image proxies like GitHub Camo cannot reach private URLs such as `https://23step.internal.corp`. Direct `/s/{id}/codestamp.svg` badges work out of the box in AGPL-3.0 when reachable; behind a firewall, pair `23step-ee` with an Enterprise `sr_` relay key from [app.23step.com/app/account#badge-relay](https://app.23step.com/app/account#badge-relay). Your server pushes only zero-PII LastLook verdict/score metadata (`Safe to merge · 94`) over outbound HTTPS — **zero inbound firewall holes and zero code, prompts, or screenshots leaving your VPC** — while clicks `302`-redirect straight to your internal VPN URL.
- **Shared Team Brain & AI Marketplace suite:** Hybrid semantic + keyword RAG recall across team sessions over MCP, plus commercial AI plugins (`Aegis`, `DebtRadar`, `SchemaWatch`, `TestForge`, `Stride`, `Polygraph`, `ShipLog`, `GuideCraft`, `Lore`, `TechRadar`, `Skilled`).
- **Attest governance & audit exports:** SOC 2 / GDPR / ISO 27001 evidence workflows, multi-org management, and retention controls.
- **Offline Ed25519 licensing — zero lock-out:** License keys (`st23lic_v1...`) verify completely offline (**zero phone-home**), include a **30-day renewal grace period**, and allow **30-day non-production evaluation** under [`server/ee/LICENSE`](server/ee/LICENSE). If a license expires, core AGPL-3.0 replay, unlimited local users, MCP, CodeStamp, and BYOK LastLook stay accessible — your session data is never locked out.

Commercial AGPL-3.0 license waivers are also available — see [COMMERCIAL_LICENSE.md](COMMERCIAL_LICENSE.md), [23step.com/pricing](https://23step.com/pricing), or email [support@23step.com](mailto:support@23step.com).

## Compare Deployment Options

Every edition runs on the same codebase, signed `23step` CLI, OTLP ingest, and Electron Overlay HUD:

| Dimension | Solo Local (`23step serve`) | Self-Hosted Core (`AGPL-3.0`) | Self-Hosted Enterprise (`23step-ee`) | 23step Cloud (Managed) |
| --- | --- | --- | --- | --- |
| **License & price** | AGPL-3.0 · Free forever | AGPL-3.0 · Free forever | Commercial (`STEP23_LICENSE_KEY`) | Managed SaaS ([pricing](https://23step.com/pricing)) |
| **Runtime & DB** | ~15 MB static Go binary · SQLite | Docker (`ghcr.io/23step/23step`) · SQLite or Postgres 16 RLS | Docker (`ghcr.io/23step/23step-ee`) · SQLite or Postgres 16 RLS | Managed Postgres RLS + encrypted GCS |
| **Data boundary** | `127.0.0.1:8787` (one laptop) | Your Docker host, VPN, or VPC | Your Docker host, VPN, or VPC | Managed cloud at `app.23step.com` |
| **Users & auth** | Single-user keyless loopback | **Unlimited** local email/password users | Unlimited local + OIDC, Entra ID & Auth Proxy SSO | Orgs, teams & squads · SSO & RBAC |
| **Sharing & CI** | Local URL + Markdown/JSON export | Private / org / public team links | Private / org / public + multi-org | Hosted team links across laptops, CI & Cloud Agents |
| **MCP server** | Keyless local HTTP (`/mcp`) | OAuth 2.1 MCP + scoped API keys | OAuth 2.1 MCP + Shared Team Brain recall | Hosted OAuth 2.1 MCP + org audit logs |
| **AI code reviews** | Replay, search & MCP only | In-process **LastLook (BYOK / Ollama)** | LastLook + full AI Marketplace plugin suite | Full AI Marketplace plugin suite |
| **Git PR badges** | — | Direct **CodeStamp** SVG badges | Direct CodeStamp + firewalled **Cloud Badge Relay** | Free CodeStamp across every Git host |
| **Governance** | Offline redaction & `.23stepignore` | Org isolation + Postgres forced RLS | + **Attest** (SOC 2 / GDPR / ISO 27001) & audit exports | FinOps analytics + Enterprise Attest |
| **Phone-home** | None | None (air-gap ready) | None — offline Ed25519 key (air-gap ready) | Managed service |

See the full side-by-side matrix at [23step.com/compare](https://23step.com/compare#cloud-vs-open).

## Solo Local Quick Start

Just want private, zero-Docker replay on a single laptop? Run `23step serve` — no account, database, or container needed:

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

# 2. Wire your coding agents & keyless local MCP (no login or API key required)
23step hooks install --global --local-server claude codex cursor copilot gemini antigravity
23step mcp install --global --local claude codex cursor copilot gemini antigravity
23step doctor
```

### Direct Vertex AI / OTLP + Browser Click Capture

Point any OpenTelemetry GenAI, Vertex AI (`google-genai`), OpenLLMetry, OpenInference, or Vercel AI SDK agent at `http://127.0.0.1:8787/v1/traces` (or `https://<your-self-hosted-server>/v1/traces`), and optionally attach headless Chrome CDP click/screenshot capture to the same session:

```bash
23step start \
  --api http://127.0.0.1:8787 \
  --headless \
  --cdp http://127.0.0.1:9222 \
  --join-session \
  --session <session-id>
```

## Workstation & Client Highlights

- **Single-Binary Local Replay Server (`23step serve`):** Pure-Go SQLite (`~/.local/share/23step/local/index.db`) + local PNGs (`0700`/`0600`), standard OTLP `/v1/traces` & `/v1/logs`, embedded dark-mode replay UI with click reticles + DOM bounding boxes, live SSE, mid-run steering pins, secret/PII redaction, and Markdown/JSON export — ~15 MB static binary, zero external databases.
- **Universal GenAI / Vertex AI OTLP Mapper (`cli/pkg/otel`):** Decodes protobuf and standard hex-encoded OTLP/JSON and fans out multi-part LLM spans into ordered `user_prompt` → `thought` → `tool_call` → `assistant_response` timelines without double-counting tokens.
- **Zero-`curl | sh` Coding-Agent Hooks:** Lifecycle hooks for Claude Code, Cursor, Codex, GitHub Copilot, Gemini CLI, Antigravity, Cline, OpenRouter SDK, and Grok Bot are embedded directly inside the signed `23step` binary.
- **Hardened Desktop Overlay (`desktop/`):** Optional Electron floating HUD with ASAR integrity, locked Electron fuses, and OS Keychain token storage — connects directly to local `23step serve` (`127.0.0.1:8787`), your self-hosted team server, or [23step Cloud](https://23step.com).
- **Privacy & Security by Default:** Local mode binds strictly to loopback `127.0.0.1:8787` (refuses non-loopback binds without `--token`), scrubs secrets/PII offline (`23step redact`), supports `.23stepignore` and `23step pause`, and verifies binary provenance with `23step doctor`.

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
| `cli/pkg/` | Public Go packages (`contract`, `otel`, `client`, `reconcile`, `selfupdate`, `upload`, `viewer`) importable via `github.com/23Step/23step/cli/pkg/...` |
| `cli/internal/` | Local server & capture internals (`localserver`, `agent`, `authstore`, `capture`, `cdpinput`, `hooksinstall`, `tokenfile`, `urlprobe`, `x11`) |
| `desktop/` | Hardened Electron `23step Overlay` floating HUD (`AGPL-3.0`) |
| `server/cmd/`, `server/internal/` | Self-hosted AGPL-3.0 team server (`23step-api`, `23step-migrate`, embedded SQLite or Postgres 16 RLS, unlimited local users, OAuth 2.1 MCP, direct CodeStamp PR badges, BYOK LastLook) |
| `server/ee/`, `**/*_ee.go` | Commercial Enterprise modules ([`server/ee/LICENSE`](server/ee/LICENSE)) — compiled only with `-tags ee` and unlocked via offline Ed25519 `STEP23_LICENSE_KEY` (OIDC, Auth Proxy, Microsoft Entra ID SSO, Cloud Badge Relay, Shared Team Brain, Attest governance, AI Marketplace plugins) |
| `e2e/`, `server/test/` | Containerized installer, local, self-hosted OSS + EE Docker, and agent harness E2E test suites |
| `.agents/hooks/`, `.cursor/hooks/`, `integrations/grokbot/` | Coding-agent hook scripts (run `make sync-hooks` after editing to update embedded copies) |
| `docs/` | Static site & hosted APT/RPM repos published at [open.23step.com](https://open.23step.com) |
| `packaging/` | Release packaging scripts (PyPI binary wheels, Homebrew formula renderer, Linux `.deb`/`.rpm`/`.apk`/Arch builders) |

## Licensing, Contributing & Security

- **Core Platform (`AGPL-3.0`):** See [`LICENSE`](LICENSE) — covers the CLI, local `23step serve`, Desktop Overlay, hooks, and self-hosted core server (`ghcr.io/23step/23step`).
- **Enterprise Edition (`LicenseRef-23step-Enterprise`):** See [`server/ee/LICENSE`](server/ee/LICENSE) and [`COMMERCIAL_LICENSE.md`](COMMERCIAL_LICENSE.md) for offline Enterprise keys and AGPL-3.0 commercial waivers.
- **Trademarks:** See [`TRADEMARK.md`](TRADEMARK.md).
- **Contributing:** PRs are welcome — see [`CONTRIBUTING.md`](CONTRIBUTING.md) for the dev loop and guidelines.
- **Security:** See [`SECURITY.md`](SECURITY.md) for vulnerability reporting and verifying signed release binaries.
- **Websites:** [open.23step.com](https://open.23step.com) · [23step.com](https://23step.com)
