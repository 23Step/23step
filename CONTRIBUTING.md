# Contributing to 23step-client (`23step Open`)

Thank you for contributing! `23Step/23step-client` is the **upstream source-of-truth repository** for the `23step` CLI, local `23step serve` server, GenAI/OTLP mappers, coding-agent hooks, `23step Overlay` desktop app, and the [open.23step.com](https://open.23step.com) static site. Pull requests merged here ship directly in official releases.

## Prerequisites

- **Go** (version matching `cli/go.mod`)
- **Node.js 22+** (for Desktop Overlay and `docs/` tests)
- **Python 3.9+** (for coding-agent hook syntax and Grok Bot tests)

## 30-Second Local Dev Loop

```bash
git clone https://github.com/23Step/23step-client.git
cd 23step-client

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
- Source scripts live in:
  - `.agents/hooks/step23_otel.py`
  - `.cursor/hooks/step23_otel.py`
  - `integrations/grokbot/23step-grokbot-turn`
- Because `23step hooks install` embeds these scripts inside the binary, **always run `make sync-hooks`** after editing any hook script! CI verifies zero drift via `TestEmbeddedHookScriptsMatchRepoSources`.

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
5. Keep `cli/pkg/` API changes backwards-compatible when possible, as `cli/pkg/...` is imported by downstream Go services.

## License

By contributing, you agree that your contributions will be licensed under the [Apache License 2.0](LICENSE).
