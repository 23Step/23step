# Automated Live Agent E2E Suite (`dev.23step.com`)

Runs end-to-end **onboarding** and **usage** tests against `https://dev.23step.com` under the dedicated **`"23step E2E"`** test organization (`e2e-bot@23step.com`, Team plan, 7-day automatic retention) for **Claude Code**, **OpenAI Codex**, **Cursor**, and **Antigravity CLI**, under **`"23step E2E GUI"`** (`e2e-gui-bot@23step.com`, Team plan, 7-day automatic retention) for the native **Antigravity Desktop App (GUI)**, and under **`"23step E2E Live Widget"`** (`e2e-live-widget-owner@23step.com`, Team plan, 7-day automatic retention, 4 members across 2 teams & 3 squads) for the **23step Overlay Electron Live Widget (GUI)**.

Every target executes inside its own fresh ephemeral container (`step23-agent-e2e:latest` for CLI harnesses, `step23-agent-e2e-gui:latest` with Xvfb + Openbox + Electron Antigravity App for `antigravity-app`, and `step23-live-widget-e2e:latest` with Xvfb + Openbox + D-Bus + Electron 35 for `live-widget`) via `docker create` + `docker cp` + `docker start -a` + `docker rm -f` on the dedicated local macOS self-hosted runner container (`step23-gh-runner-e2e`, label `step23-e2e`).

## GitHub Actions Secrets

Configure the four provider API keys as repository secrets on `23Step/23Step.com`:

```bash
gh secret set ANTHROPIC_API_KEY -R 23Step/23Step.com
gh secret set OPENAI_API_KEY    -R 23Step/23Step.com
gh secret set CURSOR_API_KEY    -R 23Step/23Step.com
gh secret set GEMINI_API_KEY    -R 23Step/23Step.com
```

### Dedicated `dev.23step.com` Test Account Keys

The workflow (`e2e-agents.yml`) automatically provisions/refreshes `"23step E2E"` (`e2e-bot@23step.com`) on `dev.23step.com` via GCP Workload Identity Federation on every run. To also persist static `st_` keys in GitHub Secrets from your terminal (after `gcloud auth login`):

```bash
./web-app/deploy/provision-dev-e2e.sh --save-gh-secrets
```

This sets `STEP23_DEV_E2E_ORG_ID`, `STEP23_DEV_E2E_WRITE_KEY` (`runs:write`), `STEP23_DEV_E2E_READ_KEY` (`runs:read`), and `STEP23_DEV_E2E_RW_KEY` (`runs:read runs:write`).

## Triggering Runs

- **Nightly:** Runs automatically at `03:17 UTC` via `.github/workflows/e2e-agents.yml`.
- **On-Demand (GitHub Actions UI or CLI):**
  ```bash
  # Run full matrix (preflight + all 4 agents, onboarding + usage)
  gh workflow run e2e-agents.yml -f agent=all -f suite=all

  # Run a single agent or slice on-demand
  gh workflow run e2e-agents.yml -f agent=claude -f suite=onboarding
  ```
- **Locally inside an ephemeral container:**
  ```bash
  ./web-app/test/e2eagents/run-ephemeral.sh preflight all
  ./web-app/test/e2eagents/run-ephemeral.sh claude all
  # Native Linux ARM64 Antigravity Desktop App inside Xvfb Docker container (uses GCP ADC):
  ./web-app/test/e2eagents/run-ephemeral.sh antigravity-app all
  # 23step Live Widget Electron GUI (multi-member team & squad notifications inside Xvfb Docker container):
  ./web-app/deploy/provision-dev-e2e.sh --mint-keys \
    --owner-email e2e-live-widget-owner@23step.com \
    --org-name "23step E2E Live Widget" \
    --topology live-widget \
    --out-file /tmp/live-widget-provision.json
  STEP23_E2E_PROVISION_FILE=/tmp/live-widget-provision.json \
    ./web-app/test/e2eagents/run-ephemeral.sh live-widget all
  ```

### Interactive VNC Inspection (`live-widget` & `antigravity-app`)

To watch a GUI E2E test live and keep the Xvfb desktop + Electron windows open after the test finishes (whether it passes or fails), set `STEP23_E2E_VNC_HOLD=1` (local runs auto-provision `dev.23step.com` credentials automatically):

```bash
# Live Widget (4 Electron overlays tiled side-by-side once the test completes; opens Screen Sharing automatically once VNC is ready):
STEP23_E2E_VNC_HOLD=1 STEP23_E2E_VNC_OPEN=1 \
  ./web-app/test/e2eagents/run-ephemeral.sh live-widget all

# Antigravity Desktop App:
STEP23_E2E_VNC_HOLD=1 STEP23_E2E_VNC_OPEN=1 \
  ./web-app/test/e2eagents/run-ephemeral.sh antigravity-app usage

# Or connect manually from a SECOND terminal once `[vnc] Live VNC ready` prints:
open "vnc://:23step@127.0.0.1:5900"
```

Supported VNC options:
- `STEP23_E2E_VNC_HOLD=1` — publishes `127.0.0.1:5900 -> 5900`, starts `x11vnc` with classic VNC auth (`password: 23step`, compatible with macOS Screen Sharing), and pauses before teardown until you press `Ctrl-C` (or run `docker exec <container> touch /tmp/step23-vnc-release`). Pressing `Ctrl-C` once cleanly releases the hold and runs normal cleanup; pressing `Ctrl-C` a second time force-stops the container.
- `STEP23_E2E_VNC_OPEN=1` — automatically launches macOS Screen Sharing once `x11vnc` finishes starting inside the container (never opens if the test fails before VNC starts).
- `STEP23_E2E_VNC_HOLD=<seconds>` (e.g. `120`) or `STEP23_E2E_VNC_HOLD_SEC=<seconds>` — auto-releases after `<seconds>` if you don't release earlier.
- `STEP23_E2E_VNC=1` — starts `x11vnc` so you can watch live without pausing after the test finishes.
- `STEP23_E2E_VNC_PORT=<port>` — overrides the host loopback port (default `5900`).
- `STEP23_E2E_VNC_PASSWORD=<pw|none>` — overrides the VNC password (default `23step`; `none` uses `-nopw`).

### Native Antigravity App (`antigravity-app`) Authentication

Unlike `agy` CLI (which uses `GEMINI_API_KEY`), the native Antigravity Desktop App authenticates headlessly via **Google Cloud Application Default Credentials (ADC)** (`AGY_ADC_AUTH=true`):
- **Local:** Run `gcloud auth application-default login --project <your-gcp-project-id>` (with `aiplatform.googleapis.com` enabled on the project). `run-ephemeral.sh antigravity-app` automatically stages ADC into the ephemeral container.
- **GitHub Actions (WIF):** Grant `roles/aiplatform.user` on your dev GCP project to your deployer service account and run on-demand via `gh workflow run e2e-agents.yml -f agent=antigravity-app`.

## What Each Run Verifies

1. **Preflight & Browser Onboarding UI (`TestDevPlatformOnboardingPreflight`):**
   - `GET /health` and `curl -fsSL https://dev.23step.com/install.sh | sh` SHA-256-verified binary installation.
   - Strict `401`/`403` vs `200` scope enforcement for `runs:write`, `runs:read`, and `/mcp` (`tools/list`).
   - Headless Playwright browser flow on `/app/account?create=1&scopes=runs:read+runs:write&progress=1` (pre-filled form state, one-time `st_` key reveal, live API call with minted key, and key revocation).
   - **CodeStamp PR flow (`CodeStampPRFlow`, also runnable via `suite=codestamp`):** enables CodeStamp on the dev org, executes real `step23_otel.py` `PreInvocation` + `PostToolUse` (`gh pr create`) against `dev.23step.com` with a hermetic `gh` shim, asserts idempotent single-SVG `[![23step CodeStamp](.../s/<id>/codestamp.svg)](.../s/<id>)` stamping, and verifies unauthenticated `codestamp.svg` (`200`, `image/svg+xml`, `sandbox` CSP, `ETag`/`304`, zero PII) + `/s/<id>` reachability.
2. **Per-Agent Onboarding (`Onboarding_HooksInstaller_RepoAndGlobal` & `Onboarding_AgentDrivenPrompt`):**
   - `hooks.sh --dev` in both repository and `--global --step-link` modes (preserving existing user hooks) + live turn verification.
   - AI-driven onboarding from `/getting-started/<guide>.md` with a browser-open shim verifying the agent opens `/app/account?create=1`, writes zero secrets to git, installs the right hook config, and records its next turn on `dev.23step.com`.
3. **Per-Agent Usage (`Usage_*`):**
   - Multi-turn session chaining (`previous_run_id`), tool call & result capture, `sk_live_...` secret redaction (`[redacted]`), model attribution, and non-zero token accounting.
   - Automatic `23step --headless` attachment to headless Chrome over loopback CDP (`frames >= 1` uploaded) + mid-run reviewer comment polling.
   - **Prompt-to-live-widget latency (`Usage_LiveWidgetShowsRunQuicklyAfterPrompt`, also runnable standalone via `suite=live-widget-latency`):** subscribes to `/app/live/events` SSE before launching a real agent turn across every live harness (`claude`, `codex`, `cursor`, `antigravity`, `antigravity-app`), verifies the foreground run appears with its prompt title *while the turn is still running* within `STEP23_E2E_LIVE_WIDGET_MAX_LATENCY_SEC` (default `15s`), and confirms clean finalization.
   - **Making PRs with CodeStamp (`Usage_MakePRWithCodeStamp`, also runnable standalone via `suite=codestamp`):** initializes a git repo with a local bare remote and hermetic `gh` CLI shim, runs the real coding agent to commit, push, and execute `gh pr create`, verifies the PR body contains exactly one live `[![23step CodeStamp](.../s/<id>/codestamp.svg)](.../s/<id>)` card (zero legacy badges or duplicates), and verifies the extracted `codestamp.svg` (`200`, `image/svg+xml`, `sandbox` CSP, `ETag`/`304`, zero secret/email leaks) and `/s/<id>` step page live on `dev.23step.com`.
   - MCP server (`https://dev.23step.com/mcp`) readback via `get_run_summary` and offline missed-hook backfill via `23step reconcile`.
4. **Live Widget Electron GUI (`TestLiveWidgetElectronTeamAndSquadNotifications`):**
   - Provisions the multi-member **`"23step E2E Live Widget"`** org (`owner` + `squadmate` in Team `Core Engineering` / Squad `Checkout`, `teammate` in Team `Core Engineering` / Squad `Payments`, `orgonly` in Team `Platform` / Squad `Infra`) with scoped per-member `st_` keys and browser sessions.
   - Launches 4 concurrent real Electron `23step Overlay` GUI instances inside Xvfb + Openbox + D-Bus (`step23-live-widget-e2e:latest`) connected live over SSE to `dev.23step.com`.
   - Verifies bidirectional squad & team visibility isolation (never leaking `private`, other-squad, `org`, or `public` runs of other members), Linux window geometry resizing, authenticated `step23-img://` screenshot shutter popups, hover dot popovers, real Electron Settings window (`settings.html`) toggles for **Squad notifications** & **Team notifications** (including `config.json` persistence, Muted tab routing, muted screenshot suppression, and own-run unmuted invariant), server-side `/app/settings` SSE notification sync, live completion transitions, and **Phase 11 (`11_all_harnesses_prompt_to_live_widget_latency`)**: real hook-to-Electron-Live-Widget latency checks across Claude Code, OpenAI Codex, Cursor (live async FIFO queue), Gemini CLI, Antigravity (Turn 1 & Turn 2), Cline, and Grok Bot (`STEP23_E2E_LIVE_WIDGET_HOOK_MAX_MS`, default `8000ms`).
