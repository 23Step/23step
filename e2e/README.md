# 23step End-to-End Container Test Suites

Isolated Docker E2E test suites covering **every onboarding path** for both **Local Install (`23step Open`)** and **Self-Hosted Docker (`23Step/23step` AGPL-3.0 OSS + Enterprise)**.

All suites are self-contained, require **zero external API keys or secrets**, and run identically on **GitHub Actions (`ubuntu-latest`)** and local Linux/macOS Docker.

## Suites

| Suite | Entrypoint | What it verifies |
| --- | --- | --- |
| **1. Local Installers** | `e2e/test_local_installers.sh` | Static Go cross-compile (`amd64`/`arm64`), OpenPGP-signed APT repo on **Ubuntu 24.04** (`apt-get`, `dpkg --verify`, `gpgv` tamper check), signed RPM/DNF repo on **Fedora 41** (`dnf`, `rpm -Kv`, `rpm -V`), musl `.apk` on **Alpine 3.21**, PEP 427 binary PyPI wheel in **Python 3.12** (`pip install`, `python -m step23`), and Homebrew `Formula/step23.rb` syntax/SHA-256 checks. |
| **2. Local Onboarding (`23step serve`)** | `e2e/test_local_e2e.py` (in `e2e/Dockerfile.sandbox`) | Fail-closed non-loopback `--token` enforcement, `0700`/`0600` local data dir permissions, real agent CLIs (`claude`, `codex`, `gemini`), all 5+ coding-agent hooks (`claude`, `cursor`, `codex`, `gemini`, `antigravity`, `cline`) with non-destructive merge & live turn capture + PII/secret redaction, mid-run steering feedback, `.23stepignore` / `23step pause` / `resume`, Local MCP install/status across all 5 harnesses + Streamable HTTP & `23step mcp-proxy --local` stdio round-trips, OTLP `/v1/traces` ingest, real **Headless Chromium CDP** click screenshot capture + `get_step_image` over MCP, UI search, preferences, run deletion, **Local Launch E2E** (fresh-install `claude -p` MCP launch, Playwright `/app/launch` UI workflow, and compiled `23step reconcile --watch --enable-launches` daemon with `--allowed-workspaces`), and Watchtower strict domain gating. |
| **3. Self-Hosted Docker (`23step` + `23step-ee`)** | `e2e/test_selfhost_e2e.sh` + `e2e/test_selfhost_e2e.py` | Builds `23step:e2e` (pure AGPL-3.0 OSS) and `23step-ee:e2e` (Enterprise) directly from source (zero private-registry auth) and verifies: **(3A)** 1-container embedded SQLite zero-config startup, `/auth/local/setup` clean seed owner handoff (zero founder email leak) & fail-closed lock, **unlimited multi-user local auth** (Playwright `/invite/{token}` browser registration, duplicate-email takeover defense `409`, `max_uses` exhaustion & revocation `410`, admin direct user creation & owner-protection `403`, password rotation, logout, member disable/re-enable), private/org/public run visibility matrix, API key scope guards & instant revocation, direct **OTLP `/v1/traces`**, **Live SSE (`/app/live/events`)**, mid-run steering pins, interactive **`ask_user_in_23step`** questions, full **OAuth 2.1 MCP** (RFC 8414 discovery, RFC 7591 DCR + open-redirect block, PKCE `S256`, refresh rotation, `/oauth/revoke`) & **RFC 8628 Device Login (`23step login`)**, run deletion + media cleanup, custom retention + real `/api retain` purge, graceful `SIGTERM` exit 0 + restart persistence, non-interactive `STEP23_LOCAL_ADMIN_*` bootstrap, live `23step` CLI hooks + CDP screenshot + CodeStamp + Remote Launch + Watchtower, and `501` OSS gating; **(3A-BYOK)** pure AGPL-3.0 OSS BYOK **LastLook** + direct `/s/{id}/codestamp.svg` (zero license, zero Stripe); **(3B)** **Postgres 16 + Forced Row-Level Security** (fail-closed rejection of superuser, `BYPASSRLS` role & unmigrated schema, `postgres-init.sql`, `/migrate`, unprivileged `step23_runtime`, 10-table `relforcerowsecurity` audit, cross-tenant Org A vs Org B RLS isolation, Postgres `LISTEN/NOTIFY` Live SSE, multi-user local auth, OAuth 2.1 MCP, Remote Launch, Watchtower & `/api retain` purge); **(3C)** **Enterprise Generic OIDC** (RS256 JWKS + PKCE `S256` + allowed domains), **Trusted Auth Proxy** (fail-closed CIDRs, untrusted spoof blocked, trusted CIDR allowed), **Reverse-Proxy TLS** (`X-Forwarded-Proto: https`), **Split-Host API-only mode**, and fail-closed `STEP23_MEDIA_KEY` / `STEP23_EDITION` boot checks; **(3D)** **Enterprise Offline Ed25519 License Matrix** (unlicensed, tampered, expired past grace, active grace-period with warning log, and feature-scoped `STEP23_LICENSE_KEY_FILE`) + LastLook BYOK + **Enterprise Cloud Badge Relay**; **(3E)** real **`docker compose`** E2E against the checked-in `docker-compose.yml` (SQLite) and `docker-compose.postgres.yml` (Postgres 16 + `/migrate`). |

## Running locally

```bash
# Run all 3 suites
./e2e/run.sh all

# Run a single suite
./e2e/run.sh installers
./e2e/run.sh local
./e2e/run.sh selfhost

# Point self-host suite at a local checkout of 23Step/23step-backend
./e2e/run.sh selfhost --server-dir /path/to/23step-backend
```

## GitHub Actions

See [`.github/workflows/e2e-containers.yml`](../.github/workflows/e2e-containers.yml) — runs all 3 suites in parallel on `ubuntu-latest` on pushes to `main`, pull requests, weekly schedules, and manual `workflow_dispatch`.
