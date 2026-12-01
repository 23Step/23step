# 23step Client (CLI, Desktop Overlay & Agent Hooks)

This repository is the open-source client mirror for **23step** (`https://23step.com`), containing everything that runs on your developer workstation:

- **`cli/`** — The `23step` Go CLI & local capture daemon (including `23step hooks install`, `23step mcp-proxy`, `23step doctor`, `23step pause`/`resume`, and `23step redact`)
- **`desktop/`** — The hardened Electron `23step Overlay` HUD (ASAR integrity, locked Electron fuses, OS keyring token storage)
- **`.agents/hooks/step23_otel.py`, `.cursor/hooks/step23_otel.py`, `integrations/grokbot/`** — Coding-agent lifecycle hooks (embedded directly inside the signed `23step` binary)

## Install Official Signed Packages

- **macOS / Linux (Homebrew):** `brew install 23step/tap/23step` (and `brew install --cask 23step/tap/23step-overlay` on macOS)
- **Debian / Ubuntu (signed APT):** see `https://23step.com/getting-started`
- **Fedora / RHEL / Rocky (signed RPM/DNF):** see `https://23step.com/getting-started`

After installing `23step`, configure hooks directly from the signed binary (no `curl | sh` needed):

```bash
23step hooks install --global claude codex cursor gemini
23step doctor
```

## Build From Source (Reproducible Flags)

```bash
make build
./23step version --json
./23step doctor --offline
```
