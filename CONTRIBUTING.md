# Contributing to 23step

Thank you for contributing! `23Step/23step` is the **upstream source-of-truth repository** for the `23step` CLI, local `23step serve` replay server, GenAI/OTLP mappers, coding-agent hooks, `23step Overlay` desktop app, and the [open.23step.com](https://open.23step.com) static site. Pull requests merged here ship directly in official releases.

## Prerequisites

- **Go** (version matching `cli/go.mod`)
- **Node.js 22+** (for Desktop Overlay and `docs/` tests)
- **Python 3.9+** (for coding-agent hook syntax and Grok Bot tests)

## 30-Second Local Dev Loop

```bash
git clone https://github.com/23Step/23step.git
cd 23step

# Build ./23step and start local server + replay UI at http://127.0.0.1:8787
make dev

# Run the entire test suite (Go CLI, Desktop Overlay, Hooks, Docs)
make test
```

## Working on Specific Areas

### 1. Local Server (`23step serve`) & Embedded Replay UI
- Go server & SQLite store: `cli/internal/localserver/`
- Embedded single-page UI: `cli/internal/localserver/assets/index.html`
- Tests: `cd cli && go test -v ./internal/localserver/... ./cmd/23step/...`

### 2. Universal GenAI / OTLP Mappers (`cli/pkg/otel`)
- Protobuf & hex-JSON OTLP decoding: `cli/pkg/otel/decode.go`
- Vertex AI / OpenTelemetry GenAI / OpenLLMetry / OpenInference / Vercel AI SDK fan-out: `cli/pkg/otel/genai.go` and `cli/pkg/otel/map.go`
- Tests: `cd cli && go test -v ./pkg/otel/...`
- **Binary size note:** Avoid importing `go.opentelemetry.io/proto/otlp/collector/*` (it drags in gRPC and adds ~5 MB to the static CLI binary). `decode.go` decodes `tracepb.TracesData` / `logspb.LogsData` directly (wire-identical).

### 3. Coding-Agent Hooks
- Source scripts live in a modular, zero-dependency Python 3.9+ package with thin entry shims:
  - `.agents/hooks/step23_otel.py` — thin executable shim re-exporting `step23`
  - `.agents/hooks/step23/core/` — shared auth, Ed25519 manifest verification, OTLP export/batching, transcript parsing, daemon/CDP, artifacts, feedback, PR sync, and watchers
  - `.agents/hooks/step23/cli/` — CLI router, turn lifecycle, post-export actions, and detached background workers
  - `.agents/hooks/step23/harnesses/` — per-harness directories: `gemini/` (Antigravity + Gemini CLI), `claude/`, `codex/`, `cursor/`, and `cline/`
  - `.cursor/hooks/step23_otel.py` — thin Cursor shim delegating to `step23.harnesses.cursor`
  - `integrations/grokbot/23step-grokbot-turn`
- Because `23step hooks install` embeds the entry shims and the entire `step23/` package inside the binary, **always run `make sync-hooks`** after editing any hook file! CI verifies zero drift via `scripts/sync-hooks.py --check` and `TestEmbeddedHookScriptsMatchRepoSources`.
- For standalone single-file or tarball distribution, `scripts/sync-hooks.py` also supports `--bundle-out <path>` and `--tar-out <path>`.

### 4. Desktop Overlay (`desktop/`)
- Source: `desktop/` (`main.js`, `preload.js`, `settings.html`, `settings.js`, `overlay.html`, `renderer.js`)
- Tests: `make test-desktop`
- Security invariants enforced by `desktop/test/security.test.js`: keep `contextIsolation: true`, `nodeIntegration: false`, `sandbox: true`, strict CSP, and OS keychain (`safeStorage`) token storage.

### 5. `open.23step.com` Static Site (`docs/`)
- Plain static HTML/CSS/JS served directly by GitHub Pages from `/docs`.
- Tests: `make test-docs`

## Pull Request Checklist

1. Branch off `main` (e.g. `feat/my-improvement` or `fix/my-bug`).
2. Keep changes focused and add unit tests for new behavior.
3. If you touched any hook script, run `make sync-hooks`.
4. Run `make test` and ensure every check passes cleanly.
5. Keep `cli/pkg/` API changes backwards-compatible when possible, as `github.com/23Step/23step/cli/pkg/...` is imported by downstream Go services.

## License & Contributor License Agreement (CLA)

- Core code (`cli/`, `desktop/`, `integrations/`, `packaging/`, and `server/internal/` outside `*_ee.go`) is licensed under the **[GNU Affero General Public License v3.0](LICENSE)** (`AGPL-3.0`).
- Enterprise code (`server/ee/**`, `**/*_ee.go`, `**/*_ee_test.go`) is licensed under the **[23step Enterprise License](server/ee/LICENSE)** (`LicenseRef-23step-Enterprise`). Default OSS builds never compile Enterprise code (enforced in CI via `make check-ee-boundary`).

**Contributor License Agreement:** By submitting a pull request, patch, or other contribution to this repository, you represent that you have the right to submit it and you grant **23step** a perpetual, worldwide, non-exclusive, royalty-free, irrevocable copyright and patent license to reproduce, prepare derivative works of, publicly display, publicly perform, sublicense, and distribute your contribution under the repository's applicable open-source license (`AGPL-3.0`), the `23step Enterprise License`, and any separate commercial licenses offered by 23step (including AGPL-3.0 commercial waivers; see [COMMERCIAL_LICENSE.md](COMMERCIAL_LICENSE.md)). You retain full copyright ownership of your original contribution.
