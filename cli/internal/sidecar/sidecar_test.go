package sidecar

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
)

func TestInstallStatusUninstallPreservesGeminiConfig(t *testing.T) {
	home := t.TempDir()
	cfgPath := ConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{"theme":"dark","sidecars":{"other-sidecar":{"enabled":true,"projectId":"proj_1"}}}`
	if err := os.WriteFile(cfgPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Install(InstallOptions{
		HomeDir:    home,
		BinaryPath: "/usr/local/bin/23step",
		API:        "http://127.0.0.1:8787",
		Enable:     true,
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !st.Installed || !st.Enabled {
		t.Fatalf("expected installed & enabled, got %+v", st)
	}
	if st.Command != "/usr/local/bin/23step" || len(st.Args) != 4 || st.Args[0] != "sidecar" || st.Args[1] != "run" {
		t.Fatalf("unexpected manifest command/args: %+v", st)
	}

	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["theme"] != "dark" {
		t.Fatalf("config theme clobbered: %+v", cfg)
	}
	scs, _ := cfg["sidecars"].(map[string]any)
	if scs["other-sidecar"] == nil || scs[SidecarID] == nil {
		t.Fatalf("expected both other-sidecar and %s in config: %+v", SidecarID, scs)
	}

	if err := Uninstall(InstallOptions{HomeDir: home}); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	stAfter, err := Status(InstallOptions{HomeDir: home})
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.Installed || stAfter.Enabled {
		t.Fatalf("expected uninstalled after Uninstall, got %+v", stAfter)
	}
	rawCfg2, _ := os.ReadFile(cfgPath)
	var cfg2 map[string]any
	_ = json.Unmarshal(rawCfg2, &cfg2)
	scs2, _ := cfg2["sidecars"].(map[string]any)
	if scs2["other-sidecar"] == nil || scs2[SidecarID] != nil {
		t.Fatalf("expected other-sidecar preserved and %s removed: %+v", SidecarID, scs2)
	}
}

func TestDeliverJobExecutesAgentAPIDirectlyAndValidatesInputs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub")
	}
	tmp := t.TempDir()
	argsOut := filepath.Join(tmp, "args.txt")
	stub := filepath.Join(tmp, "agentapi")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsOut + "\necho delivered-ok\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var statuses []contract.UpdateSessionLaunchStatusRequest
	job := contract.SessionLaunchJob{
		ID:                   "lnch_sidecar_1",
		Harness:              "antigravity-app",
		Mode:                 contract.LaunchModeSidecar,
		ResumeSessionID:      "gemini-agent-conv-abc",
		ResumeConversationID: "conv-abc",
		Prompt:               "Add unit tests & verify $(echo pwned)",
		EffectivePrompt:      "Add unit tests & verify $(echo pwned)",
	}
	err := DeliverJob(context.Background(), job, DeliverOptions{
		LookPath: func(file string) (string, error) {
			if file == "agentapi" {
				return stub, nil
			}
			return "", os.ErrNotExist
		},
		OnStatus: func(upd contract.UpdateSessionLaunchStatusRequest) {
			statuses = append(statuses, upd)
		},
	})
	if err != nil {
		t.Fatalf("DeliverJob: %v", err)
	}
	if len(statuses) != 2 || statuses[0].Status != contract.LaunchStatusRunning || statuses[1].Status != contract.LaunchStatusCompleted {
		t.Fatalf("statuses = %+v, want [running, completed]", statuses)
	}
	gotArgsBytes, err := os.ReadFile(argsOut)
	if err != nil {
		t.Fatal(err)
	}
	gotLines := strings.Split(strings.TrimSpace(string(gotArgsBytes)), "\n")
	if len(gotLines) != 3 || gotLines[0] != "send-message" || gotLines[1] != "conv-abc" || gotLines[2] != "Add unit tests & verify $(echo pwned)" {
		t.Fatalf("unexpected argv passed to agentapi: %q", gotLines)
	}

	// Reject non-sidecar mode, non-antigravity-app harness, and unsafe flag-like conversation IDs.
	badCases := []contract.SessionLaunchJob{
		{ID: "lnch_1", Harness: "antigravity-app", Mode: contract.LaunchModeResume, ResumeConversationID: "conv-1", Prompt: "hi"},
		{ID: "lnch_2", Harness: "claude", Mode: contract.LaunchModeSidecar, ResumeConversationID: "conv-1", Prompt: "hi"},
		{ID: "lnch_3", Harness: "antigravity-app", Mode: contract.LaunchModeSidecar, ResumeConversationID: "--evil", Prompt: "hi"},
	}
	for _, bc := range badCases {
		if err := DeliverJob(context.Background(), bc, DeliverOptions{LookPath: func(string) (string, error) { return stub, nil }}); err == nil {
			t.Fatalf("expected rejection for %+v", bc)
		}
	}
}

func TestRunLoopClaimsOnlySidecarModeOnSSEWakeup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub")
	}
	tmp := t.TempDir()
	stub := filepath.Join(tmp, "agentapi")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var (
		mu             sync.Mutex
		claimedModes   [][]string
		statusUpdates  []contract.UpdateSessionLaunchStatusRequest
		sentSSE        bool
		servedJob      bool
		deliveredDone  = make(chan struct{}, 1)
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/live/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("event: snapshot\ndata: {\"reason\":\"snapshot\"}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(40 * time.Millisecond)
			mu.Lock()
			sentSSE = true
			mu.Unlock()
			_, _ = w.Write([]byte("event: update\ndata: {\"reason\":\"launch_created\"}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			<-r.Context().Done()
		case "/sessions/launches/claim":
			var req contract.ClaimSessionLaunchesRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			claimedModes = append(claimedModes, req.Modes)
			var out []contract.SessionLaunchJob
			if sentSSE && !servedJob {
				servedJob = true
				out = []contract.SessionLaunchJob{{
					ID:                   "lnch_sse_1",
					Harness:              "antigravity-app",
					Mode:                 contract.LaunchModeSidecar,
					ResumeSessionID:      "gemini-agent-sse-1",
					ResumeConversationID: "sse-1",
					Prompt:               "Follow up via SSE",
					EffectivePrompt:      "Follow up via SSE",
				}}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.ClaimSessionLaunchesResponse{OK: true, Launches: out})
		case "/sessions/launches/lnch_sse_1/status":
			var upd contract.UpdateSessionLaunchStatusRequest
			_ = json.NewDecoder(r.Body).Decode(&upd)
			mu.Lock()
			statusUpdates = append(statusUpdates, upd)
			done := upd.Status == contract.LaunchStatusCompleted
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			if done {
				select {
				case deliveredDone <- struct{}{}:
				default:
				}
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneLoop := make(chan error, 1)
	go func() {
		doneLoop <- RunLoop(ctx, client.New(ts.URL, "tok_test_1234567890"), RunOptions{
			Hostname:           "test-mac",
			StateDir:           t.TempDir(),
			SafetyPollInterval: 30 * time.Second,
			LookPath:           func(string) (string, error) { return stub, nil },
		})
	}()

	select {
	case <-deliveredDone:
		cancel()
	case <-time.After(4 * time.Second):
		cancel()
		t.Fatal("sidecar did not wake on launch_created SSE event and deliver job")
	}
	if err := <-doneLoop; err != nil {
		t.Fatalf("RunLoop error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(claimedModes) == 0 {
		t.Fatal("expected at least one claim request")
	}
	for _, m := range claimedModes {
		if len(m) != 1 || m[0] != contract.LaunchModeSidecar {
			t.Fatalf("expected claim modes=[sidecar], got %+v", m)
		}
	}
	if len(statusUpdates) < 2 || statusUpdates[len(statusUpdates)-1].Status != contract.LaunchStatusCompleted {
		t.Fatalf("expected completed status update, got %+v", statusUpdates)
	}
}
