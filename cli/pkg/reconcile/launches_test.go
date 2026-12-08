package reconcile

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

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestRunOnceClaimsAndExecutesPendingLaunch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	home := t.TempDir()
	ws := filepath.Join(home, "proj")
	logDir := filepath.Join(home, "logs")
	stateDir := filepath.Join(home, "state")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	mockClaude := filepath.Join(home, "mock-claude")
	if err := os.WriteFile(mockClaude, []byte("#!/bin/sh\necho \"STARTED:$*\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var claimReq contract.ClaimSessionLaunchesRequest
	var updates []contract.UpdateSessionLaunchStatusRequest
	claimedOnce := false
	doneCh := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/runs/reconcile/open":
			_ = json.NewEncoder(w).Encode(contract.OpenReconcileRunsResponse{})
		case r.Method == http.MethodPost && r.URL.Path == "/sessions/launches/claim":
			_ = json.NewDecoder(r.Body).Decode(&claimReq)
			mu.Lock()
			first := !claimedOnce
			claimedOnce = true
			mu.Unlock()
			var jobs []contract.SessionLaunchJob
			if first {
				jobs = []contract.SessionLaunchJob{{
					ID:              "launch_daemon_1",
					Hostname:        "devbox.local",
					Harness:         "claude",
					Workspace:       ws,
					PermissionMode:  contract.LaunchPermDefault,
					Mode:            contract.LaunchModeMCPContext,
					EffectivePrompt: "Read session_id s1 via MCP and fix tests",
				}}
			}
			_ = json.NewEncoder(w).Encode(contract.ClaimSessionLaunchesResponse{OK: true, Launches: jobs})
		case r.Method == http.MethodPost && r.URL.Path == "/sessions/launches/launch_daemon_1/status":
			var upd contract.UpdateSessionLaunchStatusRequest
			_ = json.NewDecoder(r.Body).Decode(&upd)
			mu.Lock()
			updates = append(updates, upd)
			completed := upd.Status == contract.LaunchStatusCompleted
			mu.Unlock()
			if completed {
				select {
				case <-doneCh:
				default:
					close(doneCh)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	stats, err := RunOnce(context.Background(), Options{
		API:                      srv.URL,
		Token:                    "tok-test",
		Hostname:                 "devbox.local",
		StateDir:                 stateDir,
		CLIVersion:               "v0.4.5-test",
		EnableLaunches:           true,
		Hermetic:                 true,
		EnableLaunchesInHermetic: true,
		LaunchHomeDir:            home,
		LaunchLogDir:             logDir,
		LaunchLookPath: func(file string) (string, error) {
			if file != "claude" {
				t.Errorf("unexpected binary lookup %q", file)
			}
			return mockClaude, nil
		},
	})
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if stats.LaunchesClaimed != 1 || stats.LaunchesStarted != 1 {
		t.Fatalf("expected 1 claimed / 1 started, got %+v", stats)
	}
	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for completed launch status")
	}
	mu.Lock()
	defer mu.Unlock()
	if claimReq.Hostname != "devbox.local" || claimReq.CLIVersion != "v0.4.5-test" || !strings.HasPrefix(claimReq.MachineID, "m_") {
		t.Fatalf("unexpected claim request: %+v", claimReq)
	}
	if again := LoadOrCreateMachineID(stateDir); again != claimReq.MachineID {
		t.Fatalf("expected stable persisted machine_id %q, got %q", claimReq.MachineID, again)
	}
	if len(updates) != 2 || updates[0].Status != contract.LaunchStatusRunning || updates[1].Status != contract.LaunchStatusCompleted {
		t.Fatalf("unexpected status updates: %+v", updates)
	}
	if !strings.Contains(updates[1].OutputTail, "Read session_id s1 via MCP and fix tests") {
		t.Fatalf("expected prompt echoed in output tail, got %q", updates[1].OutputTail)
	}
}

func TestRunOnceIgnoresUnsupportedLaunchEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/runs/reconcile/open" {
			_ = json.NewEncoder(w).Encode(contract.OpenReconcileRunsResponse{})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	stats, err := RunOnce(context.Background(), Options{
		API:                      srv.URL,
		Token:                    "tok-test",
		Hostname:                 "devbox",
		StateDir:                 t.TempDir(),
		EnableLaunches:           true,
		Hermetic:                 true,
		EnableLaunchesInHermetic: true,
	})
	if err != nil {
		t.Fatalf("RunOnce failed on 404 launch endpoint: %v", err)
	}
	if stats.LaunchesClaimed != 0 || stats.LaunchesStarted != 0 {
		t.Fatalf("unexpected launch stats: %+v", stats)
	}
}

func TestRunOnceRemoteLaunchesAreOptInByDefault(t *testing.T) {
	claimCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runs/reconcile/open":
			_ = json.NewEncoder(w).Encode(contract.OpenReconcileRunsResponse{})
		case "/sessions/launches/claim":
			claimCalls++
			_ = json.NewEncoder(w).Encode(contract.ClaimSessionLaunchesResponse{OK: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Default EnableLaunches=false must NOT poll /sessions/launches/claim.
	if _, err := RunOnce(context.Background(), Options{
		API:                      srv.URL,
		Token:                    "tok-test",
		Hostname:                 "devbox",
		StateDir:                 t.TempDir(),
		Hermetic:                 true,
		EnableLaunchesInHermetic: true,
	}); err != nil {
		t.Fatalf("RunOnce default failed: %v", err)
	}
	if claimCalls != 0 {
		t.Fatalf("expected 0 claim calls when EnableLaunches is false, got %d", claimCalls)
	}

	// DisableLaunches=true must override EnableLaunches=true.
	if _, err := RunOnce(context.Background(), Options{
		API:                      srv.URL,
		Token:                    "tok-test",
		Hostname:                 "devbox",
		StateDir:                 t.TempDir(),
		EnableLaunches:           true,
		DisableLaunches:          true,
		Hermetic:                 true,
		EnableLaunchesInHermetic: true,
	}); err != nil {
		t.Fatalf("RunOnce disabled failed: %v", err)
	}
	if claimCalls != 0 {
		t.Fatalf("expected 0 claim calls when DisableLaunches overrides EnableLaunches, got %d", claimCalls)
	}
}
