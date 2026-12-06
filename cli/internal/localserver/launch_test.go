package localserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestLocalLaunchEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	dir := t.TempDir()
	ws := filepath.Join(dir, "repo")
	logDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	cliBrain := filepath.Join(dir, ".gemini", "antigravity-cli", "brain", "conv-cli-1")
	if err := os.MkdirAll(cliBrain, 0o755); err != nil {
		t.Fatal(err)
	}
	mockAgy := filepath.Join(dir, "mock-agy")
	if err := os.WriteFile(mockAgy, []byte("#!/bin/sh\necho \"AGY_ARGS:$*\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{DataDir: filepath.Join(dir, "data"), Version: "v0.4.5-local"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.localHostname = "my-mac.local"
	srv.launchHomeDir = dir
	srv.launchLogDir = logDir
	srv.launchLookPath = func(file string) (string, error) {
		return mockAgy, nil
	}

	ctx := context.Background()
	rCLI, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "gemini-agent-conv-cli-1",
		ConversationID: "conv-cli-1",
		Hostname:       "my-mac.local",
		Workspace:      ws,
		Prompt:         "CLI task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-cli' WHERE id = ?`, rCLI.ID)

	rApp, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "gemini-agent-conv-app-2",
		ConversationID: "conv-app-2",
		Hostname:       "my-mac",
		Workspace:      ws,
		Prompt:         "UI task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-app' WHERE id = ?`, rApp.ID)

	rRemote, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "claude-agent-rem-3",
		ConversationID: "rem-3",
		Hostname:       "remote-box",
		Workspace:      "/srv/app",
		Prompt:         "Remote task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude' WHERE id = ?`, rRemote.ID)

	// 1. Page renders and nav includes Launch tab.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/app/launch", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/app/launch" aria-current="page"`) {
		t.Fatalf("GET /app/launch status=%d body missing active nav", rec.Code)
	}

	// 2. Reject unknown host and UI-only harness.
	post := func(path string, payload any, origin string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787"+path, bytes.NewReader(b))
		r.RemoteAddr = "127.0.0.1:54321"
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}

	if w := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname: "unknown-host", Harness: "antigravity-cli", Prompt: "Hi",
	}, "http://127.0.0.1:8787"); w.Code != http.StatusForbidden {
		t.Fatalf("unknown host got %d, want 403", w.Code)
	}
	if w := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname: "my-mac", Harness: "antigravity-app", Prompt: "Hi",
	}, "http://127.0.0.1:8787"); w.Code != http.StatusBadRequest {
		t.Fatalf("antigravity-app got %d, want 400", w.Code)
	}
	if w := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname: "my-mac", Harness: "antigravity-cli", Prompt: "Hi",
	}, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin got %d, want 403", w.Code)
	}

	// 3. Single Antigravity CLI session on local host resumes immediately and completes.
	w := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname:        "my-mac",
		Harness:         "antigravity-cli",
		Prompt:          "Continue CLI work",
		ContextSessions: []string{"gemini-agent-conv-cli-1"},
	}, "http://127.0.0.1:8787")
	if w.Code != http.StatusCreated {
		t.Fatalf("local resume got %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		Launch contract.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.Launch.Mode != contract.LaunchModeResume || created.Launch.ResumeConversationID != "conv-cli-1" {
		t.Fatalf("expected resume mode conv-cli-1, got %+v", created.Launch)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := srv.store.GetSessionLaunch(ctx, created.Launch.ID)
		if err == nil && j.Status == contract.LaunchStatusCompleted {
			if !strings.Contains(j.OutputTail, "--conversation conv-cli-1 -p Continue CLI work") {
				t.Fatalf("unexpected CLI args in output: %q", j.OutputTail)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	finalJob, _ := srv.store.GetSessionLaunch(ctx, created.Launch.ID)
	if finalJob.Status != contract.LaunchStatusCompleted {
		t.Fatalf("expected completed job, got %+v", finalJob)
	}

	// 4. Remote host stays pending until daemon claims it (atomic: second claim empty).
	wRem := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname:        "remote-box",
		Harness:         "claude",
		Prompt:          "Synthesize both",
		ContextSessions: []string{"gemini-agent-conv-app-2"},
		ContextRuns:     []string{rCLI.ID},
	}, "http://127.0.0.1:8787")
	if wRem.Code != http.StatusCreated {
		t.Fatalf("remote launch got %d: %s", wRem.Code, wRem.Body.String())
	}
	var remCreated struct {
		Launch contract.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal(wRem.Body.Bytes(), &remCreated)
	if remCreated.Launch.Status != contract.LaunchStatusPending || remCreated.Launch.Mode != contract.LaunchModeMCPContext {
		t.Fatalf("expected pending mcp_context, got %+v", remCreated.Launch)
	}
	if !strings.Contains(remCreated.Launch.EffectivePrompt, "gemini-agent-conv-app-2") || !strings.Contains(remCreated.Launch.EffectivePrompt, rCLI.ID) {
		t.Fatalf("expected both context IDs in effective prompt: %s", remCreated.Launch.EffectivePrompt)
	}

	wClaim1 := post("/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{Hostname: "remote-box.local", CLIVersion: "v0.4.5"}, "")
	var c1 contract.ClaimSessionLaunchesResponse
	_ = json.Unmarshal(wClaim1.Body.Bytes(), &c1)
	if len(c1.Launches) != 1 || c1.Launches[0].ID != remCreated.Launch.ID {
		t.Fatalf("expected 1 claimed launch, got %+v", c1)
	}
	wClaim2 := post("/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{Hostname: "remote-box"}, "")
	var c2 contract.ClaimSessionLaunchesResponse
	_ = json.Unmarshal(wClaim2.Body.Bytes(), &c2)
	if len(c2.Launches) != 0 {
		t.Fatalf("expected second claim to be empty, got %+v", c2)
	}
}
