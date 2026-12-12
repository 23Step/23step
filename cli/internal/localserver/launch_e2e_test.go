package localserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/cli/pkg/reconcile"
	"github.com/coder/websocket"
)

// TestLocalLaunchAllHarnessesDirectExecutionE2E verifies local `23step serve`
// immediate execution across all 6 allowlisted binaries (claude, codex, cursor-agent,
// gemini, agy, opencode) plus antigravity-app -> agy delegation, live local /mcp
// context & pinned-step round-trip, secret redaction on exit failure, env scrubbing,
// STEP23_LAUNCH_ALLOW_FULL_AUTO & STEP23_LAUNCH_ALLOWED_WORKSPACES enforcement
// (including symlink escape rejection), and remote-host daemon claim via reconcile.RunOnce.
func TestLocalLaunchAllHarnessesDirectExecutionE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock CLI fixtures require unix")
	}

	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil && real != "" {
		root = real
	}
	wsA := filepath.Join(root, "repo-a")
	wsB := filepath.Join(root, "repo-b")
	wsOutside := filepath.Join(root, "outside")
	homeDir := filepath.Join(root, "home")
	logDir := filepath.Join(root, "launch-logs")
	remoteStateDir := filepath.Join(root, "remote-state")
	for _, d := range []string{
		wsA, wsB, wsOutside, homeDir, logDir, remoteStateDir,
		filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", "conv-local-agy-1"),
		filepath.Join(homeDir, ".gemini", "antigravity", "brain", "conv-local-app-1"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	symEscape := filepath.Join(wsA, "escape-link")
	if err := os.Symlink(wsOutside, symEscape); err != nil {
		t.Fatal(err)
	}

	mockBinDir := filepath.Join(root, "mock-bin")
	if err := os.MkdirAll(mockBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const mockScript = `#!/bin/sh
set -eu
BIN_NAME=$(basename "$0")
echo "BIN=$BIN_NAME"
echo "PWD=$(pwd)"
echo "SCRUB_TOK=${STEP23_TOKEN:-EMPTY}"
echo "SCRUB_LTOK=${STEP23_LOCAL_TOKEN:-EMPTY}"
echo "SCRUB_CC=${CLAUDECODE:-EMPTY}"
echo "SCRUB_AGY=${ANTIGRAVITY_APP_DATA_DIR:-EMPTY}"
IDX=0
for arg in "$@"; do
  IDX=$((IDX + 1))
  printf 'ARG[%d]=%s\n' "$IDX" "$arg"
done
ALL_ARGS="$*"
case "$ALL_ARGS" in
  *LOCAL_SECRET_FAIL*)
    echo "STDERR_SECRET=${E2E_LOCAL_SECRET:-}" >&2
    exit 17
    ;;
  *LOCAL_MCP_ROUNDTRIP*)
    python3 - "$ALL_ARGS" <<'PY'
import json, os, re, sys, urllib.request
prompt = sys.argv[1]
mcp_url = os.environ["E2E_LOCAL_MCP_URL"]
sess_m = re.search(r'session_id:\s*\x60([^\x60]+)\x60', prompt)
step_m = re.search(r'inspect_step\(run_id="([^"]+)",\s*step=(\d+)\)', prompt)
assert sess_m, f"missing session_id in prompt: {prompt}"
assert step_m, f"missing inspect_step in prompt: {prompt}"
def call_mcp(req_id, name, arguments):
    body = json.dumps({"jsonrpc": "2.0", "id": req_id, "method": "tools/call", "params": {"name": name, "arguments": arguments}}).encode("utf-8")
    req = urllib.request.Request(mcp_url, data=body, headers={"Content-Type": "application/json", "Accept": "application/json"})
    with urllib.request.urlopen(req, timeout=10) as r:
        doc = json.loads(r.read().decode("utf-8"))
        assert not doc.get("result", {}).get("isError"), doc
        return doc["result"]["content"][0]["text"]
sum_txt = call_mcp(1, "get_run_summary", {"session_id": sess_m.group(1)})
step_txt = call_mcp(2, "inspect_step", {"run_id": step_m.group(1), "step": int(step_m.group(2))})
print("MCP_SUMMARY=" + sum_txt.replace("\n", " "))
print("MCP_STEP=" + step_txt.replace("\n", " "))
PY
    ;;
esac
exit 0
`
	allowedBins := contract.AllowedLaunchBinaries()
	mockPaths := make(map[string]string, len(allowedBins))
	for _, b := range allowedBins {
		p := filepath.Join(mockBinDir, b)
		if err := os.WriteFile(p, []byte(mockScript), 0o755); err != nil {
			t.Fatal(err)
		}
		mockPaths[b] = p
	}
	lookPath := func(file string) (string, error) {
		if p, ok := mockPaths[file]; ok {
			return p, nil
		}
		return "", os.ErrNotExist
	}

	srv, err := New(Config{DataDir: filepath.Join(root, "data"), RedactPII: true, Version: "v0.4.19-local-e2e"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.localHostname = "local-dev.local"
	srv.launchHomeDir = homeDir
	srv.launchLogDir = logDir
	srv.launchLookPath = lookPath

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	syntheticSecret := strings.Join([]string{"ghp", "9876543210zyxwvutsrqponmlkjihgfedcbaABCD"}, "_")
	t.Setenv("E2E_LOCAL_SECRET", syntheticSecret)
	t.Setenv("E2E_LOCAL_MCP_URL", ts.URL+"/mcp")
	t.Setenv("STEP23_TOKEN", "st_local_scrub_me")
	t.Setenv("STEP23_LOCAL_TOKEN", "local_scrub_me")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(homeDir, ".gemini", "antigravity"))
	t.Setenv("STEP23_LAUNCH_ALLOW_FULL_AUTO", "")
	t.Setenv("STEP23_LAUNCH_ALLOWED_WORKSPACES", "")

	ctx := context.Background()
	seed := func(host, harness, sid, conv, ws, prompt string) RunRecord {
		t.Helper()
		r, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID:      sid,
			ConversationID: conv,
			Hostname:       host,
			Workspace:      ws,
			Prompt:         prompt,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = ? WHERE id = ?`, harness, r.ID); err != nil {
			t.Fatal(err)
		}
		return r
	}

	rClaude := seed("local-dev.local", "claude", "claude-agent-lc-1", "lc-1", wsA, "LOCAL_FACT_SESSION_5512 Auth audit")
	// Add 2 trace events so inspect_step(run_id, step=2) returns our pinned step token!
	now := time.Now().UTC()
	if _, _, err := srv.store.StoreTraceEvents(ctx, []otelmap.Event{
		{RunID: rClaude.ID, SessionID: "claude-agent-lc-1", SpanID: "sp1", Kind: "thought", Text: "step one", Status: "ok", Ts: now.Format(time.RFC3339Nano), TsUnix: now.UnixNano()},
		{RunID: rClaude.ID, SessionID: "claude-agent-lc-1", SpanID: "sp2", Kind: "assistant_response", Text: "LOCAL_PINNED_STEP_TWO_6623", Status: "ok", Ts: now.Add(time.Second).Format(time.RFC3339Nano), TsUnix: now.Add(time.Second).UnixNano()},
	}, true); err != nil {
		t.Fatal(err)
	}
	_ = seed("local-dev.local", "codex", "codex-agent-lx-1", "lx-1", wsA, "Codex local")
	_ = seed("local-dev.local", "cursor", "cursor-agent-lu-1", "lu-1", wsA, "Cursor local")
	_ = seed("local-dev.local", "gemini-cli", "gemini-agent-lg-1", "lg-1", wsA, "Gemini local")
	_ = seed("local-dev.local", "antigravity-cli", "gemini-agent-conv-local-agy-1", "conv-local-agy-1", wsA, "Agy CLI local")
	_ = seed("local-dev.local", "antigravity-app", "gemini-agent-conv-local-app-1", "conv-local-app-1", wsA, "Agy App local")
	_ = seed("local-dev.local", "opencode", "opencode-agent-lo-1", "lo-1", wsA, "OpenCode local")
	_ = seed("local-dev.local", "claude", "claude-agent-wsb", "wsb", wsB, "Repo B local")
	_ = seed("remote-peer", "claude", "claude-agent-rem-1", "rem-1", wsA, "Remote peer task")

	postLaunch := func(t *testing.T, body contract.CreateSessionLaunchRequest) contract.SessionLaunchJob {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/app/launch", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("X-Step23-CSRF", srv.LaunchCSRFToken())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST /app/launch (%s) got %d: %s", body.Harness, resp.StatusCode, string(b))
		}
		var out struct {
			Launch contract.SessionLaunchJob `json:"launch"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out.Launch
	}

	waitDone := func(t *testing.T, id string) contract.SessionLaunchJob {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			j, err := srv.store.GetSessionLaunch(ctx, id)
			if err == nil && (j.Status == contract.LaunchStatusCompleted || j.Status == contract.LaunchStatusFailed) {
				return j
			}
			time.Sleep(30 * time.Millisecond)
		}
		j, _ := srv.store.GetSessionLaunch(ctx, id)
		t.Fatalf("launch %s did not finish: %+v", id, j)
		return contract.SessionLaunchJob{}
	}

	// 1. All 6 CLI harnesses + antigravity-app delegation execute immediately on local host.
	t.Run("AllSixHarnessesAndAntigravityApp", func(t *testing.T) {
		cases := []struct {
			name       string
			req        contract.CreateSessionLaunchRequest
			fullAuto   bool
			wantBin    string
			wantMode   string
			wantArgs   []string
			forbidArgs []string
		}{
			{
				name: "claude_plan_resume",
				req: contract.CreateSessionLaunchRequest{
					Hostname: "local-dev.local", Harness: "claude", Workspace: wsA,
					PermissionMode: "plan", Model: "claude-sonnet-4-6",
					Prompt: "Continue audit", ContextSessions: []string{"claude-agent-lc-1"},
				},
				wantBin:  "claude",
				wantMode: contract.LaunchModeResume,
				wantArgs: []string{"ARG[1]=-p", "ARG[2]=--permission-mode", "ARG[3]=plan", "ARG[4]=--model", "ARG[5]=claude-sonnet-4-6", "ARG[6]=--resume", "ARG[7]=lc-1", "ARG[8]=--", "ARG[9]=Continue audit"},
			},
			{
				name: "codex_resume",
				req: contract.CreateSessionLaunchRequest{
					Hostname: "local-dev.local", Harness: "codex", Workspace: wsA,
					Prompt: "Continue codex", ContextSessions: []string{"codex-agent-lx-1"},
				},
				wantBin:  "codex",
				wantMode: contract.LaunchModeResume,
				wantArgs: []string{"ARG[1]=exec", "ARG[2]=resume", "ARG[3]=--", "ARG[4]=lx-1", "ARG[5]=Continue codex"},
			},
			{
				name: "cursor_full_auto_enabled",
				req: contract.CreateSessionLaunchRequest{
					Hostname: "local-dev.local", Harness: "cursor", Workspace: wsA,
					PermissionMode: "full-auto", Prompt: "Fix UI", ContextSessions: []string{"cursor-agent-lu-1"},
				},
				fullAuto: true,
				wantBin:  "cursor-agent",
				wantMode: contract.LaunchModeResume,
				wantArgs: []string{"ARG[1]=-p", "ARG[2]=--output-format", "ARG[3]=stream-json", "ARG[4]=--workspace", "ARG[5]=" + wsA, "ARG[6]=--force", "ARG[7]=--resume", "ARG[8]=lu-1", "ARG[9]=--", "ARG[10]=Fix UI"},
			},
			{
				name: "gemini_cli_auto_edit_resume",
				req: contract.CreateSessionLaunchRequest{
					Hostname: "local-dev.local", Harness: "gemini-cli", Workspace: wsA,
					PermissionMode: "auto-edit", Prompt: "Run query", ContextSessions: []string{"gemini-agent-lg-1"},
				},
				wantBin:  "gemini",
				wantMode: contract.LaunchModeResume,
				wantArgs: []string{"ARG[1]=--approval-mode", "ARG[2]=auto_edit", "ARG[3]=--resume", "ARG[4]=lg-1", "ARG[5]=-p", "ARG[6]=Run query"},
			},
			{
				name: "antigravity_cli_resume",
				req: contract.CreateSessionLaunchRequest{
					Hostname: "local-dev.local", Harness: "antigravity-cli", Workspace: wsA,
					Prompt: "Continue agy", ContextSessions: []string{"gemini-agent-conv-local-agy-1"},
				},
				wantBin:  "agy",
				wantMode: contract.LaunchModeResume,
				wantArgs: []string{"ARG[1]=--conversation", "ARG[2]=conv-local-agy-1", "ARG[3]=-p", "ARG[4]=Continue agy"},
			},
			{
				name: "antigravity_app_delegates_to_agy_mcp",
				req: contract.CreateSessionLaunchRequest{
					Hostname: "local-dev.local", Harness: "antigravity-app", Workspace: wsA,
					Prompt: "Continue app", ContextSessions: []string{"gemini-agent-conv-local-app-1"},
				},
				wantBin:    "agy",
				wantMode:   contract.LaunchModeMCPContext,
				wantArgs:   []string{"ARG[1]=-p", "gemini-agent-conv-local-app-1"},
				forbidArgs: []string{"--conversation"},
			},
			{
				name: "opencode_resume",
				req: contract.CreateSessionLaunchRequest{
					Hostname: "local-dev.local", Harness: "opencode", Workspace: wsA,
					Prompt: "Continue opencode", ContextSessions: []string{"opencode-agent-lo-1"},
				},
				wantBin:  "opencode",
				wantMode: contract.LaunchModeResume,
				wantArgs: []string{"ARG[1]=run", "ARG[2]=--session", "ARG[3]=lo-1", "ARG[4]=--", "ARG[5]=Continue opencode"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if tc.fullAuto {
					t.Setenv("STEP23_LAUNCH_ALLOW_FULL_AUTO", "1")
				} else {
					t.Setenv("STEP23_LAUNCH_ALLOW_FULL_AUTO", "")
				}
				job := postLaunch(t, tc.req)
				if job.Mode != tc.wantMode {
					t.Fatalf("mode = %q, want %q", job.Mode, tc.wantMode)
				}
				done := waitDone(t, job.ID)
				if done.Status != contract.LaunchStatusCompleted {
					t.Fatalf("expected completed, got %+v", done)
				}
				if done.LogPath != job.ID+".log" {
					t.Fatalf("expected basename log_path %q, got %q", job.ID+".log", done.LogPath)
				}
				for _, want := range append([]string{
					"BIN=" + tc.wantBin,
					"PWD=" + wsA,
					"SCRUB_TOK=EMPTY\n",
					"SCRUB_LTOK=EMPTY\n",
					"SCRUB_CC=EMPTY\n",
					"SCRUB_AGY=EMPTY\n",
				}, tc.wantArgs...) {
					if !strings.Contains(done.OutputTail+"\n", want) {
						t.Errorf("output_tail missing %q:\n%s", want, done.OutputTail)
					}
				}
				for _, bad := range tc.forbidArgs {
					if strings.Contains(done.OutputTail, bad) {
						t.Errorf("output_tail unexpectedly contained %q:\n%s", bad, done.OutputTail)
					}
				}
			})
		}
	})

	// 2. Live local /mcp context + pinned replay step round-trip.
	t.Run("LocalMCPAndPinnedStepRoundTrip", func(t *testing.T) {
		job := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname:        "local-dev.local",
			Harness:         "codex",
			Workspace:       wsA,
			Prompt:          "LOCAL_MCP_ROUNDTRIP inspect prior Claude session and step 2",
			ContextSessions: []string{"claude-agent-lc-1"},
			ContextSteps:    []string{rClaude.ID + ":2"},
		})
		done := waitDone(t, job.ID)
		if done.Status != contract.LaunchStatusCompleted {
			t.Fatalf("local MCP round-trip failed: %+v", done)
		}
		for _, want := range []string{"LOCAL_FACT_SESSION_5512", "LOCAL_PINNED_STEP_TWO_6623"} {
			if !strings.Contains(done.OutputTail, want) {
				t.Fatalf("expected %q in output_tail, got:\n%s", want, done.OutputTail)
			}
		}
	})

	// 3. Failures, secret redaction, full-auto env guard, and STEP23_LAUNCH_ALLOWED_WORKSPACES + symlink escape.
	t.Run("FailuresRedactionFullAutoAndAllowedWorkspaces", func(t *testing.T) {
		failJob := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname: "local-dev.local", Harness: "claude", Workspace: wsA, Prompt: "LOCAL_SECRET_FAIL",
		})
		doneFail := waitDone(t, failJob.ID)
		if doneFail.Status != contract.LaunchStatusFailed || !strings.Contains(doneFail.Error, "17") {
			t.Fatalf("expected failed exit 17, got %+v", doneFail)
		}
		if strings.Contains(doneFail.OutputTail, syntheticSecret) {
			t.Fatalf("synthetic secret leaked in local output_tail: %q", doneFail.OutputTail)
		}

		// full-auto blocked when STEP23_LAUNCH_ALLOW_FULL_AUTO is unset.
		t.Setenv("STEP23_LAUNCH_ALLOW_FULL_AUTO", "")
		faJob := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname: "local-dev.local", Harness: "claude", Workspace: wsA, PermissionMode: "full-auto", Prompt: "Blocked full-auto",
		})
		doneFA := waitDone(t, faJob.ID)
		if doneFA.Status != contract.LaunchStatusFailed || !strings.Contains(doneFA.Error, "--allow-full-auto") {
			t.Fatalf("expected full-auto denial, got %+v", doneFA)
		}

		// STEP23_LAUNCH_ALLOWED_WORKSPACES blocks wsB and symlink escape.
		t.Setenv("STEP23_LAUNCH_ALLOWED_WORKSPACES", wsA)
		for _, badWS := range []string{wsB, symEscape} {
			j := postLaunch(t, contract.CreateSessionLaunchRequest{
				Hostname: "local-dev.local", Harness: "claude", Workspace: badWS, Prompt: "Outside allowlist",
			})
			dj := waitDone(t, j.ID)
			if dj.Status != contract.LaunchStatusFailed || !strings.Contains(dj.Error, "allowed workspaces") {
				t.Fatalf("expected allowed-workspaces failure for %q, got %+v", badWS, dj)
			}
		}
	})

	// 4. Remote host recorded in local SQLite stays pending until claimed by real reconcile.RunOnce.
	t.Run("RemoteHostClaimedAndExecutedByReconcileDaemon", func(t *testing.T) {
		t.Setenv("STEP23_LAUNCH_ALLOWED_WORKSPACES", "")
		remJob := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname: "remote-peer", Harness: "claude", Workspace: wsA, Prompt: "Execute via remote reconcile daemon",
		})
		if remJob.Status != contract.LaunchStatusPending {
			t.Fatalf("expected pending for remote-peer, got %+v", remJob)
		}
		st, err := reconcile.RunOnce(ctx, reconcile.Options{
			API:                      ts.URL,
			Token:                    "local",
			Hostname:                 "remote-peer",
			StateDir:                 remoteStateDir,
			CLIVersion:               "v0.4.19-remote",
			EnableLaunches:           true,
			AllowedWorkspaces:        []string{wsA},
			Hermetic:                 true,
			EnableLaunchesInHermetic: true,
			LaunchHomeDir:            homeDir,
			LaunchLogDir:             logDir,
			LaunchLookPath:           lookPath,
		})
		if err != nil || st.LaunchesClaimed != 1 || st.LaunchesStarted != 1 {
			t.Fatalf("remote reconcile failed: err=%v stats=%+v", err, st)
		}
		doneRem := waitDone(t, remJob.ID)
		if doneRem.Status != contract.LaunchStatusCompleted || !strings.Contains(doneRem.OutputTail, "Execute via remote reconcile daemon") {
			t.Fatalf("unexpected remote completed job: %+v", doneRem)
		}
	})
}

// TestLocalLaunchBrowserFullWorkflowE2E drives `/app/launch` in real headless Chrome against
// a live `localserver.Server` (`23step serve`), verifying:
//   - Local host auto-online & hidden Shared facet
//   - Per-harness `cli_available` probing (`CLI + Resume` for installed agy, `UI · no CLI` +
//     `Copy CLI install` + promoted `Open in Claude UI` posting to `/app/live/open-harness`
//     when `claude` CLI is missing, and `CLI missing` for missing `codex`)
//   - Cross-harness `@mention` -> browser submit with embedded `LAUNCH_CSRF` -> immediate local
//     execution calling live local `/mcp` -> browser auto-refresh to `completed` with expanded log tail
//   - Native CLI resume from `/app/sessions`, `/app/runs`, and `/s/{id}` links -> `/app/launch`
//   - Remote host offline daemon tip, pending Cancel in browser UI, and live completion via `reconcile.RunOnce`
func TestLocalLaunchBrowserFullWorkflowE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock CLI fixtures require unix")
	}
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil && real != "" {
		root = real
	}
	ws := filepath.Join(root, "repo")
	homeDir := filepath.Join(root, "home")
	logDir := filepath.Join(root, "logs")
	remoteStateDir := filepath.Join(root, "remote-state")
	for _, d := range []string{
		ws, homeDir, logDir, remoteStateDir,
		filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", "conv-br-agy-1"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	mockAgy := filepath.Join(root, "agy")
	const mockAgyScript = `#!/bin/sh
set -eu
echo "AGY_LOCAL_BROWSER_OK_4491"
echo "ARGS=$*"
case "$*" in
  *FETCH_LOCAL_MCP*)
    python3 - "$*" <<'PY'
import json, os, re, sys, urllib.request
prompt = sys.argv[1]
m = re.search(r'session_id:\s*\x60([^\x60]+)\x60', prompt)
assert m, f"missing session_id in {prompt}"
body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "get_run_summary", "arguments": {"session_id": m.group(1)}}}).encode("utf-8")
req = urllib.request.Request(os.environ["E2E_LOCAL_BR_MCP"], data=body, headers={"Content-Type": "application/json", "Accept": "application/json"})
with urllib.request.urlopen(req, timeout=10) as r:
    doc = json.loads(r.read().decode("utf-8"))
    print("LOCAL_MCP_GOT=" + doc["result"]["content"][0]["text"].replace("\n", " "))
PY
    ;;
esac
exit 0
`
	if err := os.WriteFile(mockAgy, []byte(mockAgyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{DataDir: filepath.Join(root, "data"), RedactPII: true, Version: "v0.4.19-local-browser"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	srv.localHostname = "my-local-mac.local"
	srv.launchHomeDir = homeDir
	srv.launchLogDir = logDir
	// Only `agy` is installed locally; `claude` and `codex` are intentionally missing so we
	// verify `UI · no CLI` (Open in Claude UI) and `CLI missing` badges in real Chrome!
	srv.launchLookPath = func(file string) (string, error) {
		if file == "agy" {
			return mockAgy, nil
		}
		return "", os.ErrNotExist
	}

	var openMu sync.Mutex
	var openedURLs []string
	srv.openHarnessURL = func(_ context.Context, safeURL string) error {
		openMu.Lock()
		openedURLs = append(openedURLs, safeURL)
		openMu.Unlock()
		return nil
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Setenv("E2E_LOCAL_BR_MCP", ts.URL+"/mcp")

	// Mark local product tour complete so its spotlight modal does not intercept Launch interactions.
	tourReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/tour", strings.NewReader(`{"action":"complete"}`))
	tourReq.Header.Set("Content-Type", "application/json")
	tourReq.Header.Set("Origin", ts.URL)
	if resp, err := http.DefaultClient.Do(tourReq); err != nil {
		t.Fatal(err)
	} else {
		_ = readAllClose(t, resp.Body)
	}

	ctx := context.Background()
	seed := func(host, harness, sid, conv, title string) RunRecord {
		t.Helper()
		r, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID:      sid,
			ConversationID: conv,
			Hostname:       host,
			Workspace:      ws,
			Prompt:         title,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = ?, session_title = ? WHERE id = ?`, harness, title, r.ID); err != nil {
			t.Fatal(err)
		}
		return r
	}

	rAgy := seed("my-local-mac.local", "antigravity-cli", "gemini-agent-conv-br-agy-1", "conv-br-agy-1", "Local Agy refactor")
	_ = seed("my-local-mac.local", "gemini", "gemini-agent-prior-fact-99", "prior-fact-99", "LOCAL_BROWSER_FACT_3381 Prior Gemini note")
	_ = seed("my-local-mac.local", "claude", "claude-agent-missing-cli-1", "missing-cli-1", "Claude desktop session")
	_ = seed("my-local-mac.local", "codex", "codex-agent-missing-cli-1", "missing-cli-1", "Codex missing CLI session")
	_ = seed("remote-linux", "antigravity-cli", "gemini-agent-rem-agy-1", "rem-agy-1", "Remote Linux agy task")

	wsConn := startAndConnectTourChrome(t, chrome, ts.URL+"/app/launch")
	defer wsConn.Close(websocket.StatusNormalClosure, "")

	waitLocalJS := func(tt *testing.T, cond string) {
		tt.Helper()
		waitTourJS(tt, wsConn, cond)
	}
	evalLocalJS := func(tt *testing.T, expr string) string {
		tt.Helper()
		return evalTourJS(tt, wsConn, expr)
	}

	waitLocalJS(t, `!!document.getElementById("launch-host-label") && document.getElementById("launch-host-label").textContent === "my-local-mac.local"`)

	// 1. Local host is auto-online (no daemon tip), Shared facet is hidden in local_mode.
	t.Run("LocalHostOnlineAndSharedFacetHidden", func(t *testing.T) {
		if tipHidden := evalLocalJS(t, `String(document.getElementById("launch-daemon-tip").hidden)`); tipHidden != "true" {
			t.Fatalf("expected offline daemon tip hidden on local host, got %q", tipHidden)
		}
		if dotOnline := evalLocalJS(t, `String(document.getElementById("launch-host-dot").classList.contains("online"))`); dotOnline != "true" {
			t.Fatalf("expected local host dot online")
		}
		evalLocalJS(t, `document.getElementById("launch-ctx-trigger").click(); "ok"`)
		waitLocalJS(t, `!document.getElementById("launch-drawer-bg").hidden && document.getElementById("launch-facet-shared").hidden === true`)
		evalLocalJS(t, `document.getElementById("launch-drawer-close").click(); "ok"`)
		waitLocalJS(t, `document.getElementById("launch-drawer-bg").hidden`)
	})

	// 2. Per-harness cli_available probes: missing claude shows UI · no CLI + Copy CLI install +
	//    promoted Open in Claude UI button posting to /app/live/open-harness; missing codex shows CLI missing.
	t.Run("MissingCLIAvailabilityHintsAndOpenInClaudeUI", func(t *testing.T) {
		evalLocalJS(t, `document.getElementById("launch-harness-trigger").click(); "ok"`)
		waitLocalJS(t, `!document.getElementById("launch-pop-harness").hidden`)
		badges := evalLocalJS(t, `document.getElementById("launch-harnesses").textContent`)
		for _, want := range []string{"CLI + Resume", "UI · no CLI", "CLI missing"} {
			if !strings.Contains(badges, want) {
				t.Fatalf("harness popover missing expected availability badge %q:\n%s", want, badges)
			}
		}

		// Select Claude Code (missing CLI) -> warning hint, Copy CLI install visible, Open in Claude UI promoted.
		evalLocalJS(t, `(() => {
			const btn = Array.from(document.querySelectorAll("#launch-harnesses button.launch-hbtn")).find((b) => b.textContent.includes("Claude Code"));
			btn.click();
		})()`)
		waitLocalJS(t, `document.getElementById("launch-harness-label").textContent === "Claude Code" && !document.getElementById("launch-harness-hint").hidden && !document.getElementById("launch-copy-install").hidden && !document.getElementById("launch-open-ui").hidden && document.getElementById("launch-open-ui").classList.contains("launch-btn-claude")`)

		// Type prompt and click Open in Claude UI -> posts to /app/live/open-harness with claude://code/new?q=...
		evalLocalJS(t, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.value = "Draft local release notes";
			ta.dispatchEvent(new Event("input", {bubbles:true}));
			document.getElementById("launch-open-ui").click();
		})()`)
		waitLocalJS(t, `document.getElementById("launch-feedback").textContent.includes("Opened Claude Desktop on this machine")`)
		openMu.Lock()
		gotOpened := append([]string(nil), openedURLs...)
		openMu.Unlock()
		if len(gotOpened) != 1 || !strings.HasPrefix(gotOpened[0], "claude://code/new?q=Draft%20local%20release%20notes") {
			t.Fatalf("unexpected /app/live/open-harness URLs: %+v", gotOpened)
		}

		// Select Codex (missing CLI) -> CLI missing hint, Open in Claude UI hidden.
		evalLocalJS(t, `(() => {
			document.getElementById("launch-harness-trigger").click();
			const btn = Array.from(document.querySelectorAll("#launch-harnesses button.launch-hbtn")).find((b) => b.textContent.includes("Codex"));
			btn.click();
		})()`)
		waitLocalJS(t, `document.getElementById("launch-harness-label").textContent === "Codex" && !document.getElementById("launch-harness-hint").hidden && document.getElementById("launch-open-ui").hidden`)

		// Switch back to Antigravity CLI (installed!).
		evalLocalJS(t, `(() => {
			document.getElementById("launch-harness-trigger").click();
			const btn = Array.from(document.querySelectorAll("#launch-harnesses button.launch-hbtn")).find((b) => b.textContent.includes("Antigravity CLI"));
			btn.click();
		})()`)
		waitLocalJS(t, `document.getElementById("launch-harness-label").textContent === "Antigravity CLI"`)
	})

	// 3. Cross-harness @mention -> immediate local agy execution reading live local /mcp -> completed in UI!
	t.Run("BrowserMentionImmediateLocalMCPExecution", func(t *testing.T) {
		evalLocalJS(t, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.focus();
			ta.value = "FETCH_LOCAL_MCP @LOCAL_BROWSER_FACT_3381";
			ta.setSelectionRange(ta.value.length, ta.value.length);
			ta.dispatchEvent(new Event("input", {bubbles:true}));
		})()`)
		waitLocalJS(t, `!document.getElementById("launch-mentions").hidden && document.getElementById("launch-mentions").textContent.includes("LOCAL_BROWSER_FACT_3381")`)
		evalLocalJS(t, `document.querySelector("#launch-mentions button.launch-mention-row").click(); "ok"`)
		waitLocalJS(t, `document.getElementById("launch-selected-tray").textContent.includes("gemini-agent-prior-fact-99") && document.getElementById("launch-mode-badge").textContent === "New session + MCP context"`)

		evalLocalJS(t, `document.getElementById("launch-submit").click(); "ok"`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("FETCH_LOCAL_MCP"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "completed";
		})()`)
		evalLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("FETCH_LOCAL_MCP"));
			row.querySelector(".launch-job-toggle").click();
		})()`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("FETCH_LOCAL_MCP"));
			const exp = row && row.querySelector(".launch-job-exp");
			return !!exp && exp.textContent.includes("AGY_LOCAL_BROWSER_OK_4491") && exp.textContent.includes("LOCAL_BROWSER_FACT_3381");
		})()`)
	})

	// 4. Remote host in local SQLite: offline daemon tip with --api, Cancel in browser, and
	//    live completion of a second remote job via real reconcile.RunOnce.
	t.Run("RemoteHostCancelAndReconcileDaemonExecution", func(t *testing.T) {
		evalLocalJS(t, `document.getElementById("launch-clear-ctx").click(); "ok"`)
		evalLocalJS(t, `(() => {
			document.getElementById("launch-host-trigger").click();
			const hb = Array.from(document.querySelectorAll("#launch-host-list button.launch-hbtn")).find((b) => b.textContent.includes("remote-linux"));
			hb.click();
		})()`)
		waitLocalJS(t, `document.getElementById("launch-host-label").textContent === "remote-linux" && !document.getElementById("launch-daemon-tip").hidden && document.getElementById("launch-daemon-cmd").textContent.includes("--api ")`)

		// Queue & cancel job 1.
		evalLocalJS(t, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.value = "Remote job to cancel in local UI";
			ta.dispatchEvent(new Event("input", {bubbles:true}));
			document.getElementById("launch-submit").click();
		})()`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Remote job to cancel in local UI"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "pending";
		})()`)
		evalLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Remote job to cancel in local UI"));
			Array.from(row.querySelectorAll("button")).find((b) => b.textContent.trim() === "Cancel").click();
		})()`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Remote job to cancel in local UI"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "canceled";
		})()`)

		// Queue job 2 and execute via real reconcile.RunOnce daemon -> browser sees completed!
		evalLocalJS(t, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.value = "Remote job claimed by reconcile";
			ta.dispatchEvent(new Event("input", {bubbles:true}));
			document.getElementById("launch-submit").click();
		})()`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Remote job claimed by reconcile"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "pending";
		})()`)

		st, err := reconcile.RunOnce(ctx, reconcile.Options{
			API:                      ts.URL,
			Token:                    "local",
			Hostname:                 "remote-linux",
			StateDir:                 remoteStateDir,
			CLIVersion:               "v0.4.19-rem",
			EnableLaunches:           true,
			AllowedWorkspaces:        []string{ws},
			Hermetic:                 true,
			EnableLaunchesInHermetic: true,
			LaunchHomeDir:            homeDir,
			LaunchLogDir:             logDir,
			LaunchLookPath: func(file string) (string, error) {
				if file == "agy" {
					return mockAgy, nil
				}
				return "", os.ErrNotExist
			},
		})
		if err != nil || st.LaunchesStarted != 1 {
			t.Fatalf("remote reconcile failed: err=%v stats=%+v", err, st)
		}
		evalLocalJS(t, `document.getElementById("launch-refresh").click(); "ok"`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Remote job claimed by reconcile"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "completed";
		})()`)
	})

	// 5. Clicking Resume in Launch from /app/sessions, /app/runs, and /s/{id} navigates cleanly
	//    into /app/launch in Native CLI resume mode and executes immediately!
	t.Run("ResumeLinksFromSessionsRunsAndReplay", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			sel  string
		}{
			{"/app/sessions", `li[data-session-id="gemini-agent-conv-br-agy-1"] a[data-launch-resume]`},
			{"/app/runs", `li[data-run-id="` + rAgy.ID + `"] a[data-launch-resume]`},
			{"/s/" + rAgy.ID, `#launch-resume-btn`},
		} {
			tourCDPCall(t, wsConn, "Page.navigate", map[string]any{"url": ts.URL + tc.path})
			time.Sleep(250 * time.Millisecond)
			waitLocalJS(t, `!!document.querySelector(`+fmt.Sprintf("%q", tc.sel)+`)`)
			evalLocalJS(t, `document.querySelector(`+fmt.Sprintf("%q", tc.sel)+`).click(); "ok"`)
			waitLocalJS(t, `location.pathname === "/app/launch" && document.getElementById("launch-mode-badge") && document.getElementById("launch-mode-badge").textContent === "Native CLI resume" && document.getElementById("launch-cmd-preview").textContent.includes("--conversation conv-br-agy-1") && document.activeElement.id === "launch-prompt"`)
		}

		// Submit the natively resumed session and confirm immediate completion with --conversation flag.
		evalLocalJS(t, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.value = "Finish local agy native resume";
			ta.dispatchEvent(new Event("input", {bubbles:true}));
			document.getElementById("launch-submit").click();
		})()`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Finish local agy native resume"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "completed";
		})()`)
		evalLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Finish local agy native resume"));
			row.querySelector(".launch-job-toggle").click();
		})()`)
		waitLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Finish local agy native resume"));
			return !!row && row.querySelector(".launch-job-exp") && row.querySelector(".launch-job-exp").textContent.includes("--conversation conv-br-agy-1 -p Finish local agy native resume");
		})()`)

		// Verify the resumed launch renders clickable Session links in both collapsed row and expanded panel,
		// and clicking it navigates straight to /app/sessions/gemini-agent-conv-br-agy-1.
		linkHref := evalLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Finish local agy native resume"));
			const rowLink = row && row.querySelector('.launch-job-right a[data-launch-link="session"]');
			const expLink = row && row.querySelector('.launch-job-exp a[data-launch-link="session"]');
			if (!rowLink || !expLink) return "";
			return rowLink.getAttribute("href") + "|" + expLink.getAttribute("href");
		})()`)
		wantSessPath := "/app/sessions/gemini-agent-conv-br-agy-1"
		if linkHref != wantSessPath+"|"+wantSessPath {
			t.Fatalf("expected session links %q in row and expanded panel, got %q", wantSessPath, linkHref)
		}
		// Verify clicking the session link navigates directly to the session detail page.
		evalLocalJS(t, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Finish local agy native resume"));
			row.querySelector('.launch-job-right a[data-launch-link="session"]').click();
		})()`)
		waitLocalJS(t, `location.pathname === "/app/sessions/gemini-agent-conv-br-agy-1"`)
	})
}
