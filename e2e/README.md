# 23step End-to-End Container Test Suites

Isolated Docker E2E test suites covering **every onboarding path** for both **Local Install (`23step Open`)** and **Self-Hosted Docker (`23Step/23step` AGPL-3.0 OSS + Enterprise)**.

All suites are self-contained, require **zero external API keys or secrets**, and run identically on **GitHub Actions (`ubuntu-latest`)** and local Linux/macOS Docker.

## Suites

| Suite | Entrypoint | What it verifies |
| --- | --- | --- |
| **1. Local Installers** | `e2e/test_local_installers.sh` | Static Go cross-compile (`amd64`/`arm64`), OpenPGP-signed APT repo on **Ubuntu 24.04** (`apt-get`, `dpkg --verify`, `gpgv` tamper check), signed RPM/DNF repo on **Fedora 41** (`dnf`, `rpm -Kv`, `rpm -V`), musl `.apk` on **Alpine 3.21**, PEP 427 binary PyPI wheel in **Python 3.12** (`pip install`, `python -m step23`), and Homebrew `Formula/step23.rb` syntax/SHA-256 checks. |
| **2. Local Onboarding (`23step serve`)** | `e2e/test_local_e2e.py` (in `e2e/Dockerfile.sandbox`) | Fail-closed non-loopback `--token` enforcement, `0700`/`0600` local data dir permissions, real agent CLIs (`claude`, `codex`, `gemini`), all 5+ coding-agent hooks (`claude`, `cursor`, `codex`, `gemini`, `antigravity`, `cline`) with non-destructive merge & live turn capture + PII/secret redaction, mid-run steering feedback, `.23stepignore` / `23step pause` / `resume`, Local MCP install/status across all 5 harnesses + Streamable HTTP & `23step mcp-proxy --local` stdio round-trips, OTLP `/v1/traces` ingest, real **Headless Chromium CDP** click screenshot capture + `get_step_image` over MCP, UI search, preferences, run deletion, **Local Launch E2E** (fresh-install `claude -p` MCP launch, Playwright `/app/launch` UI workflow, and compiled `23step reconcile --watch --enable-launches` daemon with `--allowed-workspaces`), and Watchtower strict domain gating. |
| **3. Self-Hosted Docker (`23step` + `23step-ee`)** | `e2e/test_selfhost_e2e.sh` + `e2e/test_selfhost_e2e.py` | Builds `23step:e2e` (pure AGPL-3.0 OSS) and `23step-ee:e2e` (Enterprise) directly from source (zero private-registry auth) and verifies: **(3A)** 1-container embedded SQLite zero-config startup, `/auth/local/setup` fail-closed lock, container restart secret/DB persistence, non-interactive `STEP23_LOCAL_ADMIN_*` bootstrap, scoped API key minting, live `23step` CLI hooks + CDP screenshot upload + authenticated MCP, **Remote Launch E2E** (`sessions:launch` scope guard, compiled `23step reconcile --watch --enable-launches` daemon with secret redaction, Playwright `/app/launch` UI & org-admin `launches_disabled` policy), and `501` OSS gating of SSO/plugins/Team Brain/Badge Relay; **(3B)** **Postgres 16 + Forced Row-Level Security** (`postgres-init.sql`, `/migrate` init container, unprivileged `step23_runtime`, `relforcerowsecurity` audit including Launch tables, plus full Remote Launch E2E under forced RLS); **(3C)** **Enterprise Generic OIDC** (RS256 JWKS + PKCE `S256` + allowed-domain enforcement) and **Trusted Auth Proxy** (fail-closed without CIDRs, untrusted IP spoofing blocked, trusted CIDR auto-provision); **(3D)** **LastLook BYOK** in-process LLM review + **Enterprise Cloud Badge Relay** (`402` on Free plan, Enterprise `/app/relay-keys` mint, zero-PII sandboxed `/x/{id}/badge.svg` + `ETag`/`304`, `302` enterprise redirect, base URL rotation, open-redirect rejection, and key revocation). |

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
