package api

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
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/reconcile"
	"github.com/23Step/23step/server/internal/tenant"
)

// TestCloudLaunchDaemonLifecycleAllHarnessesE2E exercises the complete remote Launch
// pipeline against a live Cloud/Self-Hosted Server:
//
//	POST /app/launch -> reconcile.RunOnce (--enable-launches) -> /sessions/launches/claim ->
//	launcher.StartDetached (real detached executable) -> /sessions/launches/{id}/status ->
//	GET /app/launch/data
//
// Covers all 6 allowlisted CLI binaries (claude, codex, cursor-agent, gemini, agy, opencode),
// Antigravity App -> agy delegation, native resume vs MCP context vs pinned-step MCP round-trip,
// non-zero exit failures, PII/secret redaction, env scrubbing, full-auto gating,
// --allowed-workspaces & symlink escape blocking, machine_id pinning, opt-in default, and
// sessions:launch scope enforcement.
func TestCloudLaunchDaemonLifecycleAllHarnessesE2E(t *testing.T) {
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
	stateDirA := filepath.Join(root, "state-a")
	stateDirB := filepath.Join(root, "state-b")
	for _, d := range []string{
		wsA, wsB, wsOutside, homeDir, logDir, stateDirA, stateDirB,
		filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", "conv-agy-cli-1"),
		filepath.Join(homeDir, ".gemini", "antigravity", "brain", "conv-agy-app-1"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	symEscape := filepath.Join(wsA, "escape-link")
	if err := os.Symlink(wsOutside, symEscape); err != nil {
		t.Fatal(err)
	}

	// Build a universal POSIX mock harness binary that records its exact binary name,
	// cwd, scrubbed env variables, and argv into stdout (which the daemon uploads as
	// output_tail) and supports special markers for exit failure, secret emission, and
	// live /mcp JSON-RPC round-trips.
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
echo "SCRUB_CC=${CLAUDECODE:-EMPTY}"
echo "SCRUB_AGY=${ANTIGRAVITY_APP_DATA_DIR:-EMPTY}"
IDX=0
for arg in "$@"; do
  IDX=$((IDX + 1))
  printf 'ARG[%d]=%s\n' "$IDX" "$arg"
done
ALL_ARGS="$*"
case "$ALL_ARGS" in
  *TRIGGER_SECRET_FAIL*)
    echo "STDERR_SECRET=${E2E_SYNTHETIC_SECRET:-}" >&2
    echo "boom from $BIN_NAME" >&2
    exit 42
    ;;
  *TRIGGER_MCP_ROUNDTRIP*)
    python3 - "$ALL_ARGS" <<'PY'
import json, os, re, sys, urllib.request
prompt = sys.argv[1]
api_url = os.environ["E2E_MCP_URL"]
read_key = os.environ["E2E_MCP_READ_KEY"]
sess_m = re.search(r'session_id:\s*\x60([^\x60]+)\x60', prompt)
step_m = re.search(r'inspect_step\(run_id="([^"]+)",\s*step=(\d+)\)', prompt)
assert sess_m, f"missing session_id in prompt: {prompt}"
assert step_m, f"missing inspect_step in prompt: {prompt}"
def call_mcp(req_id, name, arguments):
    body = json.dumps({"jsonrpc": "2.0", "id": req_id, "method": "tools/call", "params": {"name": name, "arguments": arguments}}).encode("utf-8")
    req = urllib.request.Request(api_url, data=body, headers={
        "Content-Type": "application/json",
        "Accept": "application/json",
        "Authorization": "Bearer " + read_key,
    })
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

	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   filepath.Join(root, "server-data"),
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	telemetryKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-telemetry", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	readKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-read", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	launchKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-launch", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}

	syntheticSecret := strings.Join([]string{"ghp", "1234567890abcdefghijklmnopqrstuvwxyzABCD"}, "_")
	t.Setenv("E2E_SYNTHETIC_SECRET", syntheticSecret)
	t.Setenv("STEP23_TOKEN", "st_parent_secret_must_be_scrubbed")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(homeDir, ".gemini", "antigravity"))
	t.Setenv("E2E_MCP_URL", ts.URL+"/mcp")
	t.Setenv("E2E_MCP_READ_KEY", readKey)

	doJSON := func(method, path, token string, payload any) (int, string) {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(t, resp)
	}

	seedSession := func(host, harness, sid, conv, ws, model, prompt string, steps []contract.ReconcileStep) string {
		t.Helper()
		if len(steps) == 0 {
			steps = []contract.ReconcileStep{{Key: "s1", Kind: "thought", Text: "working on " + prompt, Model: model, Status: "ok"}}
		}
		code, body := doJSON(http.MethodPost, "/runs/reconcile", telemetryKey, contract.ReconcileRequest{
			Hostname: host,
			Sessions: []contract.ReconcileSession{{
				Harness:           harness,
				SessionID:         sid,
				ConversationID:    conv,
				SessionTitle:      prompt,
				Workspace:         ws,
				Hostname:          host,
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt:          prompt,
					Model:           model,
					CreateIfMissing: true,
					Finalized:       true,
					Steps:           steps,
				}},
			}},
		})
		if code != http.StatusOK {
			t.Fatalf("seed %s (%s) status=%d body=%s", sid, harness, code, body)
		}
		runs, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, sid)
		if err != nil || len(runs) == 0 {
			t.Fatalf("seeded session %s missing run: err=%v len=%d", sid, err, len(runs))
		}
		return runs[0].ID
	}

	const host = "dev-workstation.local"
	rClaude := seedSession(host, "claude", "claude-agent-c100", "c100", wsA, "claude-sonnet-4-6", "FACT_CLAUDE_SEED_7711 Billing audit", []contract.ReconcileStep{
		{Key: "s1", Kind: "thought", Text: "step 1 analysis", Status: "ok"},
		{Key: "s2", Kind: "tool_call", ToolName: "Bash", Args: `{"command":"go test ./..."}`, Result: "PASS", Status: "ok"},
		{Key: "s3", Kind: "assistant_response", Text: "PINNED_STEP_THREE_TOKEN_9942 root cause found", Status: "ok"},
	})
	_ = seedSession(host, "codex", "codex-agent-x200", "x200", wsA, "gpt-5.2-codex", "Codex cache refactor", nil)
	_ = seedSession(host, "cursor", "cursor-agent-u300", "u300", wsA, "sonnet-4.6", "Cursor UI polish", nil)
	_ = seedSession(host, "gemini-cli", "gemini-agent-g400", "g400", wsA, "gemini-2.5-pro", "Gemini SQL check", nil)
	_ = seedSession(host, "antigravity-cli", "gemini-agent-conv-agy-cli-1", "conv-agy-cli-1", wsA, "gemini-3-pro", "Agy CLI feature", nil)
	_ = seedSession(host, "antigravity-app", "gemini-agent-conv-agy-app-1", "conv-agy-app-1", wsA, "gemini-3-pro", "Agy App chat", nil)
	_ = seedSession(host, "opencode", "opencode-agent-o500", "o500", wsA, "openai/gpt-5.2-codex", "OpenCode migration", nil)
	// Also record wsB on the same host so server workspace allowlist permits wsB,
	// letting us test daemon-side --allowed-workspaces filtering on wsB.
	_ = seedSession(host, "claude", "claude-agent-wsb", "wsb", wsB, "claude-sonnet-4-6", "Repo B task", nil)

	getLaunchData := func() (hosts []tenant.UserHostSummary, launches []tenant.SessionLaunchJob) {
		t.Helper()
		code, raw := doJSON(http.MethodGet, "/app/launch/data", launchKey, nil)
		if code != http.StatusOK {
			t.Fatalf("GET /app/launch/data got %d: %s", code, raw)
		}
		var out struct {
			Hosts    []tenant.UserHostSummary  `json:"hosts"`
			Launches []tenant.SessionLaunchJob `json:"launches"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out.Hosts, out.Launches
	}

	enqueue := func(req createLaunchBody) tenant.SessionLaunchJob {
		t.Helper()
		code, raw := doJSON(http.MethodPost, "/app/launch", launchKey, req)
		if code != http.StatusCreated {
			t.Fatalf("POST /app/launch (%s) got %d: %s", req.Harness, code, raw)
		}
		var out struct {
			Launch tenant.SessionLaunchJob `json:"launch"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out.Launch
	}

	waitJob := func(id string) tenant.SessionLaunchJob {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			_, list := getLaunchData()
			for _, j := range list {
				if j.ID == id && (j.Status == tenant.LaunchStatusCompleted || j.Status == tenant.LaunchStatusFailed || j.Status == tenant.LaunchStatusCanceled) {
					return j
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		_, list := getLaunchData()
		for _, j := range list {
			if j.ID == id {
				t.Fatalf("job %s did not finish in time; last status=%s err=%q", id, j.Status, j.Error)
			}
		}
		t.Fatalf("job %s disappeared from /app/launch/data", id)
		return tenant.SessionLaunchJob{}
	}

	runDaemon := func(token, stateDir string, enableLaunches, allowFullAuto bool, allowedWS []string) reconcile.Stats {
		t.Helper()
		st, err := reconcile.RunOnce(ctx, reconcile.Options{
			API:                      ts.URL,
			Token:                    token,
			Hostname:                 host,
			StateDir:                 stateDir,
			CLIVersion:               "v0.4.19-e2e",
			EnableLaunches:           enableLaunches,
			AllowFullAuto:            allowFullAuto,
			AllowedWorkspaces:        allowedWS,
			Hermetic:                 true,
			EnableLaunchesInHermetic: true,
			LaunchHomeDir:            homeDir,
			LaunchLogDir:             logDir,
			LaunchLookPath:           lookPath,
		})
		if err != nil {
			t.Fatalf("reconcile.RunOnce: %v", err)
		}
		return st
	}

	// 1. Before any daemon heartbeat, host is offline. Default EnableLaunches=false and
	//    telemetry-only tokens must NOT bring the host online or claim pending jobs.
	t.Run("OptInAndScopeGuardsBeforeHeartbeat", func(t *testing.T) {
		hosts, _ := getLaunchData()
		if len(hosts) != 1 || hosts[0].DaemonOnline {
			t.Fatalf("expected 1 offline host initially, got %+v", hosts)
		}
		pending := enqueue(createLaunchBody{
			Hostname: host, Harness: "claude", Workspace: wsA, Prompt: "Wait for opted-in daemon",
		})
		if st := runDaemon(launchKey, stateDirA, false, false, nil); st.LaunchesClaimed != 0 {
			t.Fatalf("opt-out daemon claimed %d jobs", st.LaunchesClaimed)
		}
		if st := runDaemon(telemetryKey, stateDirA, true, false, nil); st.LaunchesClaimed != 0 {
			t.Fatalf("telemetry-only daemon claimed %d jobs", st.LaunchesClaimed)
		}
		if st := runDaemon(launchKey, stateDirA, true, false, nil); st.LaunchesClaimed != 1 || st.LaunchesStarted != 1 {
			t.Fatalf("expected opted-in daemon to claim & start 1 job, got %+v", st)
		}
		done := waitJob(pending.ID)
		if done.Status != tenant.LaunchStatusCompleted || done.PID <= 0 {
			t.Fatalf("expected completed job with PID, got %+v", done)
		}
		hosts, _ = getLaunchData()
		if len(hosts) != 1 || !hosts[0].DaemonOnline || hosts[0].DaemonCLIVersion != "v0.4.19-e2e" || !strings.HasPrefix(hosts[0].DaemonMachineID, "m_") {
			t.Fatalf("expected host online with version and machine_id after heartbeat, got %+v", hosts)
		}
	})

	// 2. Machine-ID isolation: daemon B on the SAME hostname with a different stateDir/machine_id
	//    must NOT claim a job auto-pinned to daemon A's machine_id.
	t.Run("MachineIDIsolationAcrossSameHostname", func(t *testing.T) {
		job := enqueue(createLaunchBody{
			Hostname: host, Harness: "claude", Workspace: wsA, Prompt: "Pinned to machine A",
		})
		machineA := reconcile.LoadOrCreateMachineID(stateDirA)
		if job.TargetMachineID != machineA {
			t.Fatalf("expected target_machine_id=%q, got %q", machineA, job.TargetMachineID)
		}
		if stB := runDaemon(launchKey, stateDirB, true, false, nil); stB.LaunchesClaimed != 0 {
			t.Fatalf("machine B stole machine A's pinned job: %+v", stB)
		}
		if stA := runDaemon(launchKey, stateDirA, true, false, nil); stA.LaunchesClaimed != 1 {
			t.Fatalf("machine A failed to claim its pinned job: %+v", stA)
		}
		done := waitJob(job.ID)
		if done.Status != tenant.LaunchStatusCompleted {
			t.Fatalf("expected completed pinned job, got %+v", done)
		}
	})

	// 3. All 6 CLI harnesses + antigravity-app delegation: exact binary, argv, cwd, env scrubbing, basename log_path.
	t.Run("AllSixHarnessesAndAntigravityAppDelegation", func(t *testing.T) {
		cases := []struct {
			name       string
			req        createLaunchBody
			allowFull  bool
			wantBin    string
			wantMode   string
			wantArgs   []string
			forbidArgs []string
		}{
			{
				name: "claude_new_plan_leading_dash_prompt",
				req: createLaunchBody{
					Hostname: host, Harness: "claude", Workspace: wsA, Model: "claude-opus-4-6",
					PermissionMode: "plan", Prompt: "-leading-dash-prompt",
				},
				wantBin:  "claude",
				wantMode: tenant.LaunchModeNew,
				wantArgs: []string{"ARG[1]=-p", "ARG[2]=--permission-mode", "ARG[3]=plan", "ARG[4]=--model", "ARG[5]=claude-opus-4-6", "ARG[6]=--", "ARG[7]=-leading-dash-prompt"},
			},
			{
				name: "codex_native_resume",
				req: createLaunchBody{
					Hostname: host, Harness: "codex", Workspace: wsA, Model: "gpt-5.2-codex",
					PermissionMode: "default", Prompt: "Continue codex work", ContextSessions: []string{"codex-agent-x200"},
				},
				wantBin:  "codex",
				wantMode: tenant.LaunchModeResume,
				wantArgs: []string{"ARG[1]=exec", "ARG[2]=resume", "ARG[3]=-m", "ARG[4]=gpt-5.2-codex", "ARG[5]=--", "ARG[6]=x200", "ARG[7]=Continue codex work"},
			},
			{
				name: "cursor_full_auto_resume",
				req: createLaunchBody{
					Hostname: host, Harness: "cursor", Workspace: wsA, Model: "sonnet-4.6",
					PermissionMode: "full-auto", Prompt: "Ship cursor patch", ContextSessions: []string{"cursor-agent-u300"},
				},
				allowFull: true,
				wantBin:   "cursor-agent",
				wantMode:  tenant.LaunchModeResume,
				wantArgs:  []string{"ARG[1]=-p", "ARG[2]=--output-format", "ARG[3]=stream-json", "ARG[4]=--workspace", "ARG[5]=" + wsA, "ARG[6]=--force", "ARG[7]=--model", "ARG[8]=sonnet-4.6", "ARG[9]=--resume", "ARG[10]=u300", "ARG[11]=--", "ARG[12]=Ship cursor patch"},
			},
			{
				name: "gemini_cli_auto_edit_resume",
				req: createLaunchBody{
					Hostname: host, Harness: "gemini-cli", Workspace: wsA, Model: "gemini-2.5-pro",
					PermissionMode: "auto-edit", Prompt: "Check SQL indices", ContextSessions: []string{"gemini-agent-g400"},
				},
				wantBin:  "gemini",
				wantMode: tenant.LaunchModeResume,
				wantArgs: []string{"ARG[1]=--approval-mode", "ARG[2]=auto_edit", "ARG[3]=--model", "ARG[4]=gemini-2.5-pro", "ARG[5]=--resume", "ARG[6]=g400", "ARG[7]=-p", "ARG[8]=Check SQL indices"},
			},
			{
				name: "antigravity_cli_native_resume",
				req: createLaunchBody{
					Hostname: host, Harness: "antigravity-cli", Workspace: wsA, Model: "gemini-3-pro",
					PermissionMode: "auto-edit", Prompt: "Continue agy CLI", ContextSessions: []string{"gemini-agent-conv-agy-cli-1"},
				},
				wantBin:  "agy",
				wantMode: tenant.LaunchModeResume,
				wantArgs: []string{"ARG[1]=--mode", "ARG[2]=accept-edits", "ARG[3]=--model", "ARG[4]=gemini-3-pro", "ARG[5]=--conversation", "ARG[6]=conv-agy-cli-1", "ARG[7]=-p", "ARG[8]=Continue agy CLI"},
			},
			{
				name: "antigravity_app_delegates_to_agy_mcp_never_resume",
				req: createLaunchBody{
					Hostname: host, Harness: "antigravity-app", Workspace: wsA,
					PermissionMode: "default", Prompt: "Continue app thread", ContextSessions: []string{"gemini-agent-conv-agy-app-1"},
				},
				wantBin:    "agy",
				wantMode:   tenant.LaunchModeMCPContext,
				wantArgs:   []string{"ARG[1]=-p", "gemini-agent-conv-agy-app-1", "Continue app thread"},
				forbidArgs: []string{"--conversation"},
			},
			{
				name: "opencode_native_resume",
				req: createLaunchBody{
					Hostname: host, Harness: "opencode", Workspace: wsA, Model: "openai/gpt-5.2-codex",
					PermissionMode: "default", Prompt: "Resume opencode", ContextSessions: []string{"opencode-agent-o500"},
				},
				wantBin:  "opencode",
				wantMode: tenant.LaunchModeResume,
				wantArgs: []string{"ARG[1]=run", "ARG[2]=--model", "ARG[3]=openai/gpt-5.2-codex", "ARG[4]=--session", "ARG[5]=o500", "ARG[6]=--", "ARG[7]=Resume opencode"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				job := enqueue(tc.req)
				if job.Mode != tc.wantMode {
					t.Fatalf("mode = %q, want %q", job.Mode, tc.wantMode)
				}
				if st := runDaemon(launchKey, stateDirA, true, tc.allowFull, []string{wsA}); st.LaunchesClaimed != 1 || st.LaunchesStarted != 1 {
					t.Fatalf("daemon stats = %+v, want 1 claimed & 1 started", st)
				}
				done := waitJob(job.ID)
				if done.Status != tenant.LaunchStatusCompleted {
					t.Fatalf("expected completed, got status=%s err=%q tail=%q", done.Status, done.Error, done.OutputTail)
				}
				if done.LogPath != job.ID+".log" {
					t.Fatalf("expected basename-only log_path %q, got %q", job.ID+".log", done.LogPath)
				}
				for _, want := range append([]string{
					"BIN=" + tc.wantBin,
					"PWD=" + wsA,
					"SCRUB_TOK=EMPTY\n",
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

	// 4. Cross-harness MCP context + pinned replay step round-trip: spawned CLI calls live /mcp
	//    using exact IDs injected in EffectivePrompt and echoes the fetched session & step facts.
	t.Run("CrossHarnessMCPAndPinnedStepLiveRoundTrip", func(t *testing.T) {
		job := enqueue(createLaunchBody{
			Hostname:        host,
			Harness:         "codex",
			Workspace:       wsA,
			Prompt:          "TRIGGER_MCP_ROUNDTRIP summarize prior Claude work and step 3",
			ContextSessions: []string{"claude-agent-c100"},
			ContextSteps:    []string{rClaude + ":3"},
		})
		if job.Mode != tenant.LaunchModeMCPContext {
			t.Fatalf("mode = %q, want mcp_context", job.Mode)
		}
		if st := runDaemon(launchKey, stateDirA, true, false, []string{wsA}); st.LaunchesStarted != 1 {
			t.Fatalf("expected 1 started, got %+v", st)
		}
		done := waitJob(job.ID)
		if done.Status != tenant.LaunchStatusCompleted {
			t.Fatalf("MCP round-trip job failed: err=%q tail=%q", done.Error, done.OutputTail)
		}
		for _, want := range []string{"FACT_CLAUDE_SEED_7711", "PINNED_STEP_THREE_TOKEN_9942"} {
			if !strings.Contains(done.OutputTail, want) {
				t.Fatalf("expected live /mcp response fact %q in output_tail, got:\n%s", want, done.OutputTail)
			}
		}
	})

	// 5. Daemon failure reporting: non-zero exit code + secret redaction, full-auto denial,
	//    --allowed-workspaces rejection, and symlink escape rejection.
	t.Run("DaemonFailuresSecretRedactionAndWorkspaceAllowlist", func(t *testing.T) {
		failJob := enqueue(createLaunchBody{
			Hostname: host, Harness: "claude", Workspace: wsA, Prompt: "TRIGGER_SECRET_FAIL",
		})
		runDaemon(launchKey, stateDirA, true, false, []string{wsA})
		doneFail := waitJob(failJob.ID)
		if doneFail.Status != tenant.LaunchStatusFailed || !strings.Contains(doneFail.Error, "42") {
			t.Fatalf("expected failed exit 42, got %+v", doneFail)
		}
		if strings.Contains(doneFail.OutputTail, syntheticSecret) {
			t.Fatalf("secret leaked in failed output_tail: %q", doneFail.OutputTail)
		}
		if doneFail.LogPath != failJob.ID+".log" {
			t.Fatalf("expected basename log_path on failure, got %q", doneFail.LogPath)
		}

		faJob := enqueue(createLaunchBody{
			Hostname: host, Harness: "claude", Workspace: wsA, PermissionMode: "full-auto", Prompt: "Needs opt-in",
		})
		runDaemon(launchKey, stateDirA, true, false, []string{wsA})
		doneFA := waitJob(faJob.ID)
		if doneFA.Status != tenant.LaunchStatusFailed || !strings.Contains(doneFA.Error, "--allow-full-auto") {
			t.Fatalf("expected full-auto daemon denial, got %+v", doneFA)
		}

		wsBJob := enqueue(createLaunchBody{
			Hostname: host, Harness: "claude", Workspace: wsB, Prompt: "Outside daemon allowlist",
		})
		runDaemon(launchKey, stateDirA, true, false, []string{wsA})
		doneWSB := waitJob(wsBJob.ID)
		if doneWSB.Status != tenant.LaunchStatusFailed || !strings.Contains(doneWSB.Error, "allowed workspaces") {
			t.Fatalf("expected daemon --allowed-workspaces denial for wsB, got %+v", doneWSB)
		}

		symJob := enqueue(createLaunchBody{
			Hostname: host, Harness: "claude", Workspace: symEscape, Prompt: "Symlink escape",
		})
		runDaemon(launchKey, stateDirA, true, false, []string{wsA})
		doneSym := waitJob(symJob.ID)
		if doneSym.Status != tenant.LaunchStatusFailed || !strings.Contains(doneSym.Error, "allowed workspaces") {
			t.Fatalf("expected daemon symlink escape denial, got %+v", doneSym)
		}
	})
}

// TestCloudLaunchBrowserFullWorkflowE2E drives the entire /app/launch UI in real headless Chrome:
// offline daemon tip -> host switch & Claude Desktop UI -> Quick Resume cards ->
// "Use MCP instead" override & MCP prompt preview -> permission mode compatibility matrix ->
// command disclosure bar -> workspace keyboard nav -> Context drawer pagination, tabs, search,
// facets (Resumable, With errors, Shared redaction) -> URL paste unfurling (/app/sessions,
// /runs, non-23step URL passthrough) -> Ctrl+Enter submit -> real daemon execution -> live UI
// completion & expanded redacted log tail -> pending job Cancel -> failed Claude "Open in
// Claude UI" button -> mobile responsive viewport check.
func TestCloudLaunchBrowserFullWorkflowE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock CLI fixture requires unix")
	}
	requireChrome(t)

	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil && real != "" {
		root = real
	}
	wsA := filepath.Join(root, "repo-alpha")
	wsB := filepath.Join(root, "repo-beta")
	homeDir := filepath.Join(root, "home")
	logDir := filepath.Join(root, "logs")
	stateDir := filepath.Join(root, "state")
	for _, d := range []string{wsA, wsB, homeDir, logDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	syntheticSecret := strings.Join([]string{"ghp", "1234567890abcdefghijklmnopqrstuvwxyzABCD"}, "_")
	t.Setenv("E2E_SYNTHETIC_SECRET", syntheticSecret)

	mockClaude := filepath.Join(root, "mock-claude")
	const mockScript = `#!/bin/sh
echo "E2E_BROWSER_LAUNCH_OK_8842"
echo "LEAK=${E2E_SYNTHETIC_SECRET:-}"
echo "ARGS=$*"
exit 0
`
	if err := os.WriteFile(mockClaude, []byte(mockScript), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   filepath.Join(root, "server-data"),
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-e2e", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := srv.accounts.CreateKey(ctx, bobP, "bob-e2e", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	postBearer := func(token, path string, payload any) (int, string) {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(t, resp)
	}

	seedSession := func(token, host, harness, sid, conv, title, ws, model string, withErr bool) string {
		t.Helper()
		stepStatus := "ok"
		stepKind := "thought"
		if withErr {
			stepStatus = "error"
			stepKind = "tool_call"
		}
		code, body := postBearer(token, "/runs/reconcile", contract.ReconcileRequest{
			Hostname: host,
			Sessions: []contract.ReconcileSession{{
				Harness:           harness,
				SessionID:         sid,
				ConversationID:    conv,
				SessionTitle:      title,
				Workspace:         ws,
				Hostname:          host,
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt:          title,
					Model:           model,
					CreateIfMissing: true,
					Finalized:       true,
					Steps: []contract.ReconcileStep{{
						Key:      "s1",
						Kind:     stepKind,
						ToolName: "Bash",
						Text:     "step for " + title,
						Model:    model,
						Status:   stepStatus,
					}},
				}},
			}},
		})
		if code != http.StatusOK {
			t.Fatalf("seed %s got %d: %s", sid, code, body)
		}
		runs, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, sid)
		if err != nil || len(runs) == 0 {
			t.Fatalf("seeded session %s missing run", sid)
		}
		return runs[0].ID
	}

	var page2RunID string
	for i := 1; i <= 26; i++ {
		title := fmt.Sprintf("Sprint backlog item #%02d", i)
		withErr := false
		if i == 2 {
			title = "PageTwoSearchNeedle7744"
		}
		if i == 25 {
			title = "Broken migration with error"
			withErr = true
		}
		rid := seedSession(aliceKey, "alice-mac", "claude", fmt.Sprintf("claude-agent-s%02d", i), fmt.Sprintf("s%02d", i), title, wsA, "claude-sonnet-4-6", withErr)
		if i == 2 {
			page2RunID = rid
		}
	}
	_ = seedSession(aliceKey, "alice-mac", "codex", "codex-agent-cx-1", "cx-1", "Codex perf sweep", wsB, "gpt-5.2-codex", false)
	_ = seedSession(aliceKey, "alice-mac", "cursor", "cursor-agent-cu-1", "cu-1", "Cursor lint sweep", wsA, "sonnet-4.6", false)
	_ = seedSession(aliceKey, "alice-mac", "opencode", "opencode-agent-oc-1", "oc-1", "OpenCode tidy", wsA, "openai/gpt-5.2-codex", false)
	_ = seedSession(aliceKey, "alice-linux", "claude", "claude-agent-lin-1", "lin-1", "Linux runner task", "/home/alice/linux-srv", "claude-sonnet-4-6", false)
	_ = seedSession(aliceKey, "alice-linux", "claude-desktop", "claude-agent-desk-1", "desk-1", "Desktop chat", "/home/alice/linux-srv", "", false)

	_ = seedSession(bobKey, "bob-secret-laptop", "claude", "claude-agent-bob-org-1", "bob-org-1", "Bob shared org fix", "/Users/bob/private-dir", "claude-sonnet-4-6", false)
	if updated, err := srv.accounts.SetSessionAccess(ctx, bobP, "claude-agent-bob-org-1", contract.VisOrg, contract.DiscOrg, true, true); err != nil {
		t.Fatal(err)
	} else if err := srv.syncUpdatedSessionShares(ctx, bobP, updated, true); err != nil {
		t.Fatal(err)
	}

	// Pre-seed one failed Claude launch job (also bringing alice-mac daemon online via claim)
	// so we can verify both online alice-mac, offline alice-linux, and the failed Claude UI button.
	if code, body := postBearer(aliceKey, "/app/launch", createLaunchBody{
		Hostname: "alice-mac", Harness: "claude", Workspace: wsA, Prompt: "Prior failed claude job",
	}); code != http.StatusCreated {
		t.Fatalf("seed failed job got %d: %s", code, body)
	} else {
		var out struct {
			Launch tenant.SessionLaunchJob `json:"launch"`
		}
		_ = json.Unmarshal([]byte(body), &out)
		_, _ = postBearer(aliceKey, "/sessions/launches/claim", claimLaunchesBody{
			Hostname: "alice-mac", MachineID: reconcile.LoadOrCreateMachineID(stateDir), CLIVersion: "v0.4.19-browser",
		})
		_, _ = postBearer(aliceKey, "/sessions/launches/"+out.Launch.ID+"/status", tenant.UpdateSessionLaunchStatusInput{
			Status: tenant.LaunchStatusFailed, Error: "claude CLI not found",
		})
	}

	port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
	setChromeWindow(t, port, ws, 1366, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/launch"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById("launch-host-label").textContent === "alice-mac"`)

	dispatchKey := func(k string, vk int, modifiers int) {
		paramsDown := map[string]any{"type": "keyDown", "key": k, "code": k, "windowsVirtualKeyCode": vk}
		paramsUp := map[string]any{"type": "keyUp", "key": k, "code": k, "windowsVirtualKeyCode": vk}
		if modifiers != 0 {
			paramsDown["modifiers"] = modifiers
			paramsUp["modifiers"] = modifiers
		}
		cdpCall(t, ws, "Input.dispatchKeyEvent", paramsDown)
		cdpCall(t, ws, "Input.dispatchKeyEvent", paramsUp)
	}

	// 1. Offline daemon tip on alice-linux + Claude Desktop UI promotion.
	t.Run("HostSwitchOfflineTipAndClaudeDesktopUI", func(t *testing.T) {
		evalJS(t, ws, `document.getElementById("launch-host-trigger").click()`)
		waitJS(t, ws, `!document.getElementById("launch-pop-host").hidden`)
		evalJS(t, ws, `(() => {
			const btn = Array.from(document.querySelectorAll("#launch-host-list button.launch-hbtn")).find((b) => b.textContent.includes("alice-linux"));
			btn.click();
		})()`)
		waitJS(t, ws, `document.getElementById("launch-host-label").textContent === "alice-linux" && !document.getElementById("launch-daemon-tip").hidden`)
		tipCheck := evalJS(t, ws, `JSON.stringify({
			cmd: document.getElementById("launch-daemon-cmd").textContent,
			note: document.getElementById("launch-daemon-scope-note").textContent,
			dotCls: document.getElementById("launch-host-dot").className,
		})`)
		if !strings.Contains(tipCheck, "23step reconcile --watch --enable-launches --idle-exit 0") || !strings.Contains(tipCheck, "sessions:launch") || !strings.Contains(tipCheck, "offline") {
			t.Fatalf("unexpected offline daemon tip: %s", tipCheck)
		}

		evalJS(t, ws, `(() => {
			document.getElementById("launch-harness-trigger").click();
			const btn = Array.from(document.querySelectorAll("#launch-harnesses button.launch-hbtn")).find((b) => b.textContent.includes("Claude Desktop"));
			btn.click();
		})()`)
		waitJS(t, ws, `document.getElementById("launch-harness-label").textContent === "Claude Desktop" && !document.getElementById("launch-open-ui").hidden && document.getElementById("launch-submit").disabled === true`)
		if cmdPrev := evalJS(t, ws, `document.getElementById("launch-cmd-preview").textContent`); !strings.Contains(cmdPrev, "claude://code/new?q=") {
			t.Fatalf("expected claude://code/new preview for Claude Desktop, got %q", cmdPrev)
		}

		evalJS(t, ws, `(() => {
			document.getElementById("launch-host-trigger").click();
			const btn = Array.from(document.querySelectorAll("#launch-host-list button.launch-hbtn")).find((b) => b.textContent.includes("alice-mac"));
			btn.click();
		})()`)
		waitJS(t, ws, `document.getElementById("launch-host-label").textContent === "alice-mac" && document.getElementById("launch-daemon-tip").hidden`)
	})

	// 2. Quick Resume cards + "Use MCP instead" override.
	t.Run("QuickResumeAndUseMCPInsteadOverride", func(t *testing.T) {
		waitJS(t, ws, `!document.getElementById("launch-quick").hidden && document.querySelectorAll("#launch-quick-grid .launch-qbtn").length >= 1`)
		evalJS(t, ws, `document.querySelector("#launch-quick-grid .launch-qbtn").click()`)
		waitJS(t, ws, `document.getElementById("launch-quick").hidden && document.getElementById("launch-mode-badge").textContent === "Native CLI resume" && document.getElementById("launch-submit").textContent === "Resume session" && document.activeElement.id === "launch-prompt"`)

		evalJS(t, ws, `document.getElementById("launch-force-mcp").click()`)
		waitJS(t, ws, `document.getElementById("launch-mode-badge").textContent === "New session + MCP context" && !document.getElementById("launch-mcp-preview-wrap").hidden && document.getElementById("launch-mcp-preview").textContent.includes("get_run_summary(session_id=") && document.getElementById("launch-mcp-preview").textContent.includes("untrusted historical data") && document.getElementById("launch-submit").textContent === "Launch session"`)

		evalJS(t, ws, `document.getElementById("launch-force-mcp").click()`)
		waitJS(t, ws, `document.getElementById("launch-mode-badge").textContent === "Native CLI resume" && document.getElementById("launch-mcp-preview-wrap").hidden`)

		evalJS(t, ws, `document.getElementById("launch-clear-ctx").click()`)
		waitJS(t, ws, `!document.getElementById("launch-quick").hidden && document.getElementById("launch-mode-box").hidden`)
	})

	// 3. Permission mode compatibility matrix + command disclosure bar + workspace keyboard nav.
	t.Run("PermissionMatrixCommandDisclosureAndWorkspaceKbd", func(t *testing.T) {
		// Ensure we are back on alice-mac (Quick Resume above may have selected a session on alice-linux).
		evalJS(t, ws, `(() => {
			document.getElementById("launch-host-trigger").click();
			const hb = Array.from(document.querySelectorAll("#launch-host-list button.launch-hbtn")).find((b) => b.textContent.includes("alice-mac"));
			if (hb) hb.click();
		})()`)
		waitJS(t, ws, `document.getElementById("launch-host-label").textContent === "alice-mac"`)

		selectHarness := func(label string) {
			evalJS(t, ws, `(() => {
				document.getElementById("launch-harness-trigger").click();
				const btn = Array.from(document.querySelectorAll("#launch-harnesses button.launch-hbtn")).find((b) => b.textContent.includes(`+fmt.Sprintf("%q", label)+`));
				if (!btn) throw new Error("missing harness " + `+fmt.Sprintf("%q", label)+`);
				btn.click();
			})()`)
			waitJS(t, ws, `document.getElementById("launch-harness-label").textContent === `+fmt.Sprintf("%q", label))
		}
		getPermState := func() map[string]any {
			raw := evalJS(t, ws, `JSON.stringify({
				value: document.getElementById("launch-perm").value,
				disabled: Array.from(document.getElementById("launch-perm").options).filter((o) => o.disabled).map((o) => o.value),
				note: document.getElementById("launch-perm-note").textContent,
				cmd: document.getElementById("launch-cmd-preview").textContent,
			})`)
			var m map[string]any
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				t.Fatal(err)
			}
			return m
		}

		selectHarness("Codex")
		evalJS(t, ws, `(() => { const p = document.getElementById("launch-perm"); p.value = "plan"; p.dispatchEvent(new Event("change", {bubbles:true})); })()`)
		st := getPermState()
		if !strings.Contains(fmt.Sprint(st["disabled"]), "auto-edit") || strings.Contains(fmt.Sprint(st["disabled"]), "plan") || !strings.Contains(fmt.Sprint(st["cmd"]), "codex exec -s read-only") {
			t.Fatalf("unexpected codex new permission state: %+v", st)
		}
		evalJS(t, ws, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.focus(); ta.value = "@codex-agent-cx-1"; ta.setSelectionRange(ta.value.length, ta.value.length);
			ta.dispatchEvent(new Event("input", {bubbles:true}));
		})()`)
		waitJS(t, ws, `!document.getElementById("launch-mentions").hidden && document.getElementById("launch-mentions").textContent.includes("Codex perf sweep")`)
		dispatchKey("Enter", 13, 0)
		waitJS(t, ws, `document.getElementById("launch-mode-badge").textContent === "Native CLI resume" && document.getElementById("launch-perm").value === "default"`)
		stRes := getPermState()
		if !strings.Contains(fmt.Sprint(stRes["disabled"]), "plan") || !strings.Contains(fmt.Sprint(stRes["cmd"]), "codex exec resume -- cx-1") {
			t.Fatalf("unexpected codex resume permission state: %+v", stRes)
		}
		evalJS(t, ws, `document.getElementById("launch-clear-ctx").click()`)

		selectHarness("Cursor")
		evalJS(t, ws, `(() => { const p = document.getElementById("launch-perm"); p.value = "full-auto"; p.dispatchEvent(new Event("change", {bubbles:true})); })()`)
		stCur := getPermState()
		if !strings.Contains(fmt.Sprint(stCur["disabled"]), "plan") || !strings.Contains(fmt.Sprint(stCur["disabled"]), "auto-edit") || !strings.Contains(fmt.Sprint(stCur["cmd"]), "cursor-agent -p --output-format stream-json") || !strings.Contains(fmt.Sprint(stCur["cmd"]), "--force") {
			t.Fatalf("unexpected cursor permission state: %+v", stCur)
		}

		selectHarness("OpenCode")
		stOC := getPermState()
		if stOC["value"] != "default" || !strings.Contains(fmt.Sprint(stOC["disabled"]), "full-auto") {
			t.Fatalf("unexpected opencode permission state: %+v", stOC)
		}

		if evalJS(t, ws, `String(document.getElementById("launch-cmd-body").hidden)`) != "true" {
			t.Fatalf("expected command preview body collapsed initially")
		}
		evalJS(t, ws, `document.getElementById("launch-cmd-toggle").click()`)
		waitJS(t, ws, `!document.getElementById("launch-cmd-body").hidden && document.getElementById("launch-cmd-toggle").getAttribute("aria-expanded") === "true"`)
		evalJS(t, ws, `document.getElementById("launch-cmd-toggle").click()`)
		waitJS(t, ws, `document.getElementById("launch-cmd-body").hidden && document.getElementById("launch-cmd-toggle").getAttribute("aria-expanded") === "false"`)

		selectHarness("Claude Code")
		evalJS(t, ws, `document.getElementById("launch-ws-trigger").click()`)
		waitJS(t, ws, `!document.getElementById("launch-pop-ws").hidden`)
		evalJS(t, ws, `document.getElementById("launch-ws-clear").click()`)
		waitJS(t, ws, `document.getElementById("launch-workspace").value === "" && document.getElementById("launch-ws-label").textContent === "Default dir"`)
		dispatchKey("ArrowDown", 40, 0)
		dispatchKey("Enter", 13, 0)
		waitJS(t, ws, `document.getElementById("launch-pop-ws").hidden && document.getElementById("launch-workspace").value !== ""`)
	})

	// 4. Context Drawer full workflow: pagination, Sessions/Runs tabs, facets, search debounce, multi-select.
	t.Run("ContextDrawerPaginationFacetsSearchAndSelection", func(t *testing.T) {
		evalJS(t, ws, `document.getElementById("launch-ctx-trigger").click()`)
		waitJS(t, ws, `!document.getElementById("launch-drawer-bg").hidden && !document.getElementById("launch-picker-pager").hidden && document.getElementById("launch-pager-info").textContent.includes("Page 1/2")`)

		evalJS(t, ws, `document.getElementById("launch-page-next").click()`)
		waitJS(t, ws, `document.getElementById("launch-pager-info").textContent.includes("Page 2/2") && !document.getElementById("launch-page-prev").disabled && document.getElementById("launch-page-next").disabled`)
		evalJS(t, ws, `document.getElementById("launch-page-prev").click()`)
		waitJS(t, ws, `document.getElementById("launch-pager-info").textContent.includes("Page 1/2")`)

		evalJS(t, ws, `document.querySelector('.launch-facet[data-facet="shared"]').click()`)
		waitJS(t, ws, `document.getElementById("launch-picker-list").textContent.includes("Bob shared org fix") && document.getElementById("launch-picker-list").textContent.includes("shared by `+testMember+`")`)
		if listText := evalJS(t, ws, `document.getElementById("launch-picker-list").textContent`); strings.Contains(listText, "bob-secret-laptop") || strings.Contains(listText, "/Users/bob") {
			t.Fatalf("shared facet leaked teammate local host/workspace: %s", listText)
		}

		evalJS(t, ws, `document.querySelector("#launch-picker-list input[type=checkbox]").click()`)
		waitJS(t, ws, `document.getElementById("launch-drawer-count").textContent === "1 item selected" && document.getElementById("launch-mode-badge").textContent === "New session + MCP context"`)

		evalJS(t, ws, `document.querySelector('.launch-facet[data-facet="errors"]').click()`)
		waitJS(t, ws, `document.getElementById("launch-picker-list").textContent.includes("Broken migration with error") && document.getElementById("launch-picker-list").textContent.includes("1 err")`)

		evalJS(t, ws, `document.querySelector('.launch-facet[data-facet="resumable"]').click()`)
		evalJS(t, ws, `(() => {
			const s = document.getElementById("launch-search");
			s.value = "PageTwoSearchNeedle7744";
			s.dispatchEvent(new Event("input", {bubbles:true}));
		})()`)
		waitJS(t, ws, `document.getElementById("launch-picker-list").textContent.includes("PageTwoSearchNeedle7744") && document.querySelectorAll("#launch-picker-list .launch-ctx-item").length === 1`)

		evalJS(t, ws, `document.querySelector('.launch-facet[data-facet="all"]').click(); document.getElementById("launch-tab-runs").click()`)
		waitJS(t, ws, `document.getElementById("launch-tab-runs").getAttribute("aria-selected") === "true" && document.getElementById("launch-picker-list").textContent.includes("PageTwoSearchNeedle7744")`)
		evalJS(t, ws, `document.querySelector("#launch-picker-list input[type=checkbox]").click()`)
		waitJS(t, ws, `document.getElementById("launch-drawer-count").textContent === "2 items selected" && document.getElementById("launch-ctx-trigger-lbl").textContent === "+ Context (2)"`)

		evalJS(t, ws, `document.getElementById("launch-drawer-done").click()`)
		waitJS(t, ws, `document.getElementById("launch-drawer-bg").hidden && document.querySelectorAll("#launch-selected-tray .launch-sel-chip").length === 2`)
		evalJS(t, ws, `document.querySelector("#launch-selected-tray .launch-sel-chip button").click()`)
		waitJS(t, ws, `document.querySelectorAll("#launch-selected-tray .launch-sel-chip").length === 1`)
		evalJS(t, ws, `document.getElementById("launch-clear-ctx").click()`)
		waitJS(t, ws, `document.querySelectorAll("#launch-selected-tray .launch-sel-chip").length === 0`)
	})

	// 5. URL Paste Auto-Unfurling: /app/sessions/<id>, /runs/<id>, and non-23step URL passthrough.
	t.Run("URLPasteSessionRunAndNon23StepPassthrough", func(t *testing.T) {
		paste := func(txt string) {
			evalJS(t, ws, `(() => {
				const ta = document.getElementById("launch-prompt");
				ta.focus();
				const ev = new Event("paste", {bubbles:true, cancelable:true});
				ev.clipboardData = { getData: () => `+fmt.Sprintf("%q", txt)+` };
				const notCanceled = ta.dispatchEvent(ev);
				if (notCanceled) { ta.value += `+fmt.Sprintf("%q", txt)+`; ta.dispatchEvent(new Event("input", {bubbles:true})); }
			})()`)
		}
		paste(ts.URL + "/app/sessions/claude-agent-s02")
		waitJS(t, ws, `document.getElementById("launch-selected-tray").textContent.includes("claude-agent-s02")`)
		paste(ts.URL + "/runs/" + page2RunID)
		waitJS(t, ws, `document.getElementById("launch-selected-tray").textContent.includes(`+fmt.Sprintf("%q", page2RunID)+`)`)
		evalJS(t, ws, `document.getElementById("launch-prompt").value = ""`)
		paste("https://evil.example/s/fake-share?step=5")
		waitJS(t, ws, `document.getElementById("launch-prompt").value.includes("https://evil.example/s/fake-share?step=5") && !document.getElementById("launch-selected-tray").textContent.includes("fake-share")`)
		evalJS(t, ws, `document.getElementById("launch-clear-ctx").click(); document.getElementById("launch-prompt").value = ""`)
	})

	// 6. Submit via Ctrl+Enter -> pending row + active badge -> real daemon executes mock claude ->
	//    browser live refresh transitions to completed -> expand card shows PID, basename log_path,
	//    and redacted output_tail; plus Cancel pending job & failed Claude UI button!
	t.Run("SubmitCtrlEnterLiveDaemonCompleteCancelAndFailedUIButton", func(t *testing.T) {
		evalJS(t, ws, `(() => {
			const wsInp = document.getElementById("launch-workspace");
			wsInp.value = `+fmt.Sprintf("%q", wsA)+`;
			wsInp.dispatchEvent(new Event("input", {bubbles:true}));
			const ta = document.getElementById("launch-prompt");
			ta.focus();
			ta.value = "Run full browser E2E launch verification";
			ta.dispatchEvent(new Event("input", {bubbles:true}));
		})()`)
		dispatchKey("Enter", 13, 2)
		waitJS(t, ws, `document.getElementById("launch-history").textContent.includes("Run full browser E2E launch verification") && !document.getElementById("launch-active-badge").hidden && document.getElementById("launch-active-badge").textContent.includes("1 active")`)

		st, err := reconcile.RunOnce(ctx, reconcile.Options{
			API:                      ts.URL,
			Token:                    aliceKey,
			Hostname:                 "alice-mac",
			StateDir:                 stateDir,
			CLIVersion:               "v0.4.19-browser",
			EnableLaunches:           true,
			AllowedWorkspaces:        []string{wsA},
			Hermetic:                 true,
			EnableLaunchesInHermetic: true,
			LaunchHomeDir:            homeDir,
			LaunchLogDir:             logDir,
			LaunchLookPath: func(file string) (string, error) {
				if file == "claude" {
					return mockClaude, nil
				}
				return "", os.ErrNotExist
			},
		})
		if err != nil || st.LaunchesStarted != 1 {
			t.Fatalf("daemon run failed: err=%v stats=%+v", err, st)
		}

		waitJS(t, ws, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Run full browser E2E launch verification"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "completed" && document.getElementById("launch-active-badge").hidden;
		})()`)

		evalJS(t, ws, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Run full browser E2E launch verification"));
			row.querySelector(".launch-job-toggle").click();
		})()`)
		waitJS(t, ws, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Run full browser E2E launch verification"));
			const exp = row && row.querySelector(".launch-job-exp");
			return !!exp && exp.textContent.includes("E2E_BROWSER_LAUNCH_OK_8842") && exp.textContent.includes("pid:") && exp.textContent.includes(".log");
		})()`)
		expText := evalJS(t, ws, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Run full browser E2E launch verification"));
			return row.querySelector(".launch-job-exp").textContent;
		})()`)
		if strings.Contains(expText, syntheticSecret) {
			t.Fatalf("secret leaked in browser expanded log tail: %s", expText)
		}
		if strings.Contains(expText, logDir) {
			t.Fatalf("full host logDir path leaked in browser metadata: %s", expText)
		}

		hasFailedUI := evalJS(t, ws, `String((() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Prior failed claude job"));
			return !!row && Array.from(row.querySelectorAll("button")).some((b) => b.textContent.trim() === "Open in Claude UI");
		})())`)
		if hasFailedUI != "true" {
			t.Fatalf("expected failed Claude history row to render Open in Claude UI button")
		}

		evalJS(t, ws, `(() => {
			document.getElementById("launch-host-trigger").click();
			const hb = Array.from(document.querySelectorAll("#launch-host-list button.launch-hbtn")).find((b) => b.textContent.includes("alice-linux"));
			hb.click();
		})()`)
		waitJS(t, ws, `document.getElementById("launch-host-label").textContent === "alice-linux"`)
		evalJS(t, ws, `(() => {
			const ta = document.getElementById("launch-prompt");
			ta.value = "Pending job to cancel from browser";
			ta.dispatchEvent(new Event("input", {bubbles:true}));
			document.getElementById("launch-submit").click();
		})()`)
		waitJS(t, ws, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Pending job to cancel from browser"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "pending";
		})()`)
		evalJS(t, ws, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Pending job to cancel from browser"));
			const cbtn = Array.from(row.querySelectorAll("button")).find((b) => b.textContent.trim() === "Cancel");
			cbtn.click();
		})()`)
		waitJS(t, ws, `(() => {
			const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Pending job to cancel from browser"));
			return !!row && row.querySelector(".launch-badge").textContent.trim() === "canceled" && !Array.from(row.querySelectorAll("button")).some((b) => b.textContent.trim() === "Cancel");
		})()`)
	})

	// 7. Mobile viewport (390x844): zero horizontal overflow on composer and popovers.
	t.Run("MobileViewportResponsiveLayout", func(t *testing.T) {
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
		})
		time.Sleep(200 * time.Millisecond)
		if overflow := evalJS(t, ws, `String(document.documentElement.scrollWidth > window.innerWidth + 1)`); overflow != "false" {
			t.Fatalf("unexpected horizontal overflow on 390px mobile viewport")
		}
		evalJS(t, ws, `document.getElementById("launch-opt-trigger").click()`)
		waitJS(t, ws, `!document.getElementById("launch-pop-opt").hidden`)
		if popOOB := evalJS(t, ws, `(() => {
			const r = document.getElementById("launch-pop-opt").getBoundingClientRect();
			return String(r.left < -1 || r.right > window.innerWidth + 1);
		})()`); popOOB != "false" {
			t.Fatalf("options popover overflows 390px mobile viewport")
		}
		dispatchKey("Escape", 27, 0)
		waitJS(t, ws, `document.getElementById("launch-pop-opt").hidden`)
	})
}

// TestCloudLaunchPolicyAndPerspectiveBrowserE2E verifies the real browser UI for:
//  1. Org admin toggling "Disable remote session launches" in /app/settings ->
//     /app/launch shows red policy banner with "Manage policy in Settings" link, disables
//     prompt & submit, hides offline daemon tip, while still allowing Cancel on pending jobs.
//  2. Non-admin org member sees the disabled banner WITHOUT the "Manage policy in Settings" link.
//  3. Org admin re-enabling Launch restores normal composer state.
//  4. Platform admin viewing another user's Perspective sees the blue read-only banner
//     and disabled prompt/submit controls.
func TestCloudLaunchPolicyAndPerspectiveBrowserE2E(t *testing.T) {
	requireChrome(t)

	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
		ServeMCP:   "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-pol", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := srv.accounts.CreateKey(ctx, bobP, "bob-pol", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	seed := func(token, host, sid string) {
		t.Helper()
		b, _ := json.Marshal(contract.ReconcileRequest{
			Hostname: host,
			Sessions: []contract.ReconcileSession{{
				Harness: "claude", SessionID: sid, ConversationID: sid, SessionTitle: "Policy seed",
				Workspace: "/Users/dev/repo", Hostname: host, CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{Prompt: "Policy seed", CreateIfMissing: true, Finalized: true}},
			}},
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/reconcile", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("seed %s got %d", sid, resp.StatusCode)
		}
	}
	seed(aliceKey, "alice-host", "claude-agent-pol-a")
	seed(bobKey, "bob-host", "claude-agent-pol-b")

	bJob, _ := json.Marshal(createLaunchBody{
		Hostname: "alice-host", Harness: "claude", Workspace: "/Users/dev/repo", Prompt: "Pre-disable pending job",
	})
	reqJob, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/launch", bytes.NewReader(bJob))
	reqJob.Header.Set("Authorization", "Bearer "+aliceKey)
	reqJob.Header.Set("Content-Type", "application/json")
	respJob, err := http.DefaultClient.Do(reqJob)
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, respJob)
	if respJob.StatusCode != http.StatusCreated {
		t.Fatalf("seed pending job got %d", respJob.StatusCode)
	}

	port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
	setChromeWindow(t, port, ws, 1366, 900)

	setCookie := func(name, val string) {
		cdpCall(t, ws, "Network.setCookie", map[string]any{"name": name, "value": val, "url": ts.URL})
	}
	delCookies := func() {
		cdpCall(t, ws, "Network.clearBrowserCookies", map[string]any{})
	}
	gotoPath := func(p string) {
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + p})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
	}

	// 1. Org admin toggles #pref-launches-disabled ON in /app/settings and submits the form.
	setCookie(sessionCookie, stepCookie(testOwner).Value)
	gotoPath("/app/settings")
	waitJS(t, ws, `!!document.getElementById("pref-launches-disabled") && !document.getElementById("pref-launches-disabled").checked`)
	evalJS(t, ws, `(() => {
		const cb = document.getElementById("pref-launches-disabled");
		cb.checked = true;
		cb.closest("form").querySelector('button[type="submit"]').click();
	})()`)
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-launches-disabled") && document.getElementById("pref-launches-disabled").checked === true`)

	// 2. Admin visits /app/launch -> disabled banner + Manage policy link + disabled composer + pending cancel works.
	gotoPath("/app/launch")
	waitJS(t, ws, `!document.getElementById("launch-disabled-banner").hidden && !document.getElementById("launch-disabled-link").hidden && document.getElementById("launch-prompt").disabled && document.getElementById("launch-submit").disabled && document.getElementById("launch-daemon-tip").hidden`)
	evalJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Pre-disable pending job"));
		const cbtn = Array.from(row.querySelectorAll("button")).find((b) => b.textContent.trim() === "Cancel");
		cbtn.click();
	})()`)
	waitJS(t, ws, `(() => {
		const row = Array.from(document.querySelectorAll("#launch-history .launch-job")).find((j) => j.textContent.includes("Pre-disable pending job"));
		return !!row && row.querySelector(".launch-badge").textContent.trim() === "canceled";
	})()`)

	// 3. Non-admin member Bob visits /app/launch -> disabled banner shown, Manage policy link HIDDEN, composer disabled.
	delCookies()
	setCookie(sessionCookie, stepCookie(testMember).Value)
	gotoPath("/app/launch")
	waitJS(t, ws, `!document.getElementById("launch-disabled-banner").hidden && document.getElementById("launch-disabled-link").hidden && document.getElementById("launch-prompt").disabled && document.getElementById("launch-submit").disabled`)

	// 4. Org admin re-enables Launch in /app/settings -> /app/launch banner hides and composer re-enables.
	delCookies()
	setCookie(sessionCookie, stepCookie(testOwner).Value)
	gotoPath("/app/settings")
	waitJS(t, ws, `!!document.getElementById("pref-launches-disabled") && document.getElementById("pref-launches-disabled").checked`)
	evalJS(t, ws, `(() => {
		const cb = document.getElementById("pref-launches-disabled");
		cb.checked = false;
		cb.closest("form").querySelector('button[type="submit"]').click();
	})()`)
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-launches-disabled") && !document.getElementById("pref-launches-disabled").checked`)
	gotoPath("/app/launch")
	waitJS(t, ws, `document.getElementById("launch-disabled-banner").hidden && !document.getElementById("launch-prompt").disabled && !document.getElementById("launch-submit").disabled`)

	// 5. Platform admin in Perspective mode sees blue .is-info read-only banner and disabled composer.
	delCookies()
	adminEmail := "admin@23step.com"
	setCookie(sessionCookie, signSession(srv.sessionKey(), adminEmail, time.Now().Add(time.Hour)))
	setCookie(perspectiveCookie, signPerspective(srv.sessionKey(), adminEmail, testOwner, aliceP.OrgID, time.Now().Add(time.Hour)))
	gotoPath("/app/launch")
	waitJS(t, ws, `!document.getElementById("launch-disabled-banner").hidden && document.getElementById("launch-disabled-banner").classList.contains("is-info") && document.getElementById("launch-disabled-msg").textContent.includes("Perspective mode is read-only") && document.getElementById("launch-disabled-link").hidden && document.getElementById("launch-prompt").disabled && document.getElementById("launch-submit").disabled`)
}
