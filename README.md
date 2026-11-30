# 23step Client (CLI, Desktop Overlay & Agent Hooks)

This repository is the open-source client mirror for **[23step](https://23step.com)**, containing 100% of the code that runs on your developer workstation:

- **`cli/`** — The `23step` Go CLI & local capture daemon (`23step hooks install`, `23step doctor`, `23step pause`/`resume`, `23step redact`, `23step reconcile`)
- **`desktop/`** — The hardened Electron **23step Overlay** HUD (ASAR integrity, locked Electron fuses, macOS Keychain / Linux Secret Service token storage)
- **`.agents/hooks/step23_otel.py`, `.cursor/hooks/step23_otel.py`, `integrations/grokbot/`** — Coding-agent lifecycle hooks (embedded directly inside the signed `23step` binary)

*(Hosted MCP runs at `https://mcp.23step.com/mcp` with OAuth 2.1 — no local MCP server binary is required.)*

## Install Official Signed Packages

- **macOS / Linux (Homebrew):**
  ```bash
  brew install 23step/tap/23step
  brew install --cask 23step/tap/23step-overlay  # macOS Desktop Overlay
  ```
- **Debian / Ubuntu (GPG-signed APT):** see [23step.com/getting-started](https://23step.com/getting-started)
- **Fedora / RHEL / Rocky / SUSE (GPG-signed RPM/DNF):** see [23step.com/getting-started](https://23step.com/getting-started)

After installing `23step`, configure coding-agent hooks directly from the signed binary (no `curl | sh` needed):

```bash
23step hooks install --global claude codex cursor gemini
23step doctor
```

## Build & Test From Source (Reproducible Flags)

```bash
make build
./23step version --json
./23step doctor --offline
make test
```

## Security & Provenance

See [`SECURITY.md`](SECURITY.md) and [23step.com/security](https://23step.com/security#client-security) for signing key fingerprints (Apple Developer ID, OpenPGP RSA-4096, pinned Ed25519 manifests, Sigstore Cosign bundles, and SPDX 2.3 SBOMs).
