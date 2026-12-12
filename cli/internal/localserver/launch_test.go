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
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/internal/hooksinstall"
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
		if file == "agy" {
			return mockAgy, nil
		}
		return "", os.ErrNotExist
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

	rIDE, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "gemini-agent-conv-ide-2",
		ConversationID: "conv-ide-2",
		Hostname:       "my-mac",
		Workspace:      ws,
		Prompt:         "IDE task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-ide' WHERE id = ?`, rIDE.ID)

	rClaudeLocal, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "claude-agent-loc-4",
		ConversationID: "loc-4",
		Hostname:       "my-mac",
		Workspace:      ws,
		Prompt:         "Claude desktop code task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude' WHERE id = ?`, rClaudeLocal.ID)

	rAppOnly, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "gemini-agent-apponly-5",
		ConversationID: "apponly-5",
		Hostname:       "app-only-mac",
		Workspace:      ws,
		Prompt:         "App only task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-app' WHERE id = ?`, rAppOnly.ID)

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

	// 1b. Launch data reports per-harness cli_available on local host and UI launch URL for Claude.
	dataRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dataRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/app/launch/data", nil))
	if dataRec.Code != http.StatusOK {
		t.Fatalf("GET /app/launch/data status=%d", dataRec.Code)
	}
	var launchData struct {
		Hosts []contract.UserHostSummary `json:"hosts"`
	}
	if err := json.Unmarshal(dataRec.Body.Bytes(), &launchData); err != nil {
		t.Fatal(err)
	}
	seenAppAvail, seenClaudeMissing := false, false
	for _, h := range launchData.Hosts {
		if h.HostKey != "my-mac" {
			continue
		}
		for _, har := range h.Harnesses {
			if har.Harness == "antigravity-app" {
				if !har.CLILaunchable || har.ResumeSupported || har.Binary != "agy" || har.CLIAvailable == nil || !*har.CLIAvailable {
					t.Fatalf("unexpected antigravity-app record: %+v", har)
				}
				seenAppAvail = true
			}
			if har.Harness == "claude" {
				if har.UILaunchURL != "claude://code/new" || har.CLIAvailable == nil || *har.CLIAvailable {
					t.Fatalf("unexpected claude local availability record: %+v", har)
				}
				seenClaudeMissing = true
			}
		}
	}
	if !seenAppAvail || !seenClaudeMissing {
		t.Fatalf("missing expected harness probes: appAvail=%v claudeMissing=%v hosts=%+v", seenAppAvail, seenClaudeMissing, launchData.Hosts)
	}

	// 2. Reject unknown host and UI-only harness (antigravity-ide).
	post := func(path string, payload any, origin string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787"+path, bytes.NewReader(b))
		r.RemoteAddr = "127.0.0.1:54321"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Step23-CSRF", srv.LaunchCSRFToken())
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
		Hostname: "my-mac", Harness: "antigravity-ide", Prompt: "Hi",
	}, "http://127.0.0.1:8787"); w.Code != http.StatusBadRequest {
		t.Fatalf("antigravity-ide got %d, want 400", w.Code)
	}
	if w := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname: "my-mac", Harness: "antigravity-cli", Prompt: "Hi",
	}, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin got %d, want 403", w.Code)
	}

	// 2b. antigravity-app launches a new agy CLI session (normalized to antigravity-cli) and uses MCP context for App sessions.
	wApp := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname:        "my-mac",
		Harness:         "antigravity-app",
		Prompt:          "Follow up from App",
		ContextSessions: []string{"gemini-agent-conv-app-2"},
	}, "http://127.0.0.1:8787")
	if wApp.Code != http.StatusCreated {
		t.Fatalf("antigravity-app launch got %d: %s", wApp.Code, wApp.Body.String())
	}
	var appCreated struct {
		Launch contract.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal(wApp.Body.Bytes(), &appCreated)
	if appCreated.Launch.Harness != "antigravity-cli" || appCreated.Launch.Mode != contract.LaunchModeMCPContext || appCreated.Launch.ResumeConversationID != "" {
		t.Fatalf("unexpected antigravity-app launch job: %+v", appCreated.Launch)
	}
	appDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(appDeadline) {
		j, err := srv.store.GetSessionLaunch(ctx, appCreated.Launch.ID)
		if err == nil && j.Status == contract.LaunchStatusCompleted {
			if strings.Contains(j.OutputTail, "--conversation") || !strings.Contains(j.OutputTail, "gemini-agent-conv-app-2") {
				t.Fatalf("unexpected antigravity-app CLI args: %q", j.OutputTail)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if j, _ := srv.store.GetSessionLaunch(ctx, appCreated.Launch.ID); j.Status != contract.LaunchStatusCompleted {
		t.Fatalf("expected antigravity-app job completed, got %+v", j)
	}

	// 2c. A host that only recorded antigravity-app also allows launching antigravity-cli via companion match.
	wComp := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname: "app-only-mac",
		Harness:  "antigravity-cli",
		Prompt:   "Run via agy on app-only host",
	}, "http://127.0.0.1:8787")
	if wComp.Code != http.StatusCreated {
		t.Fatalf("companion antigravity-cli on app-only host got %d: %s", wComp.Code, wComp.Body.String())
	}

	// 2d. Missing claude CLI fails synchronously with actionable Claude UI message.
	wClaude := post("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname: "my-mac",
		Harness:  "claude",
		Prompt:   "Need claude",
	}, "http://127.0.0.1:8787")
	if wClaude.Code != http.StatusCreated {
		t.Fatalf("claude launch got %d: %s", wClaude.Code, wClaude.Body.String())
	}
	var claudeCreated struct {
		Launch contract.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal(wClaude.Body.Bytes(), &claudeCreated)
	if claudeCreated.Launch.Status != contract.LaunchStatusFailed || !strings.Contains(claudeCreated.Launch.Error, "Open in Claude UI") {
		t.Fatalf("expected failed claude launch with Claude UI hint, got %+v", claudeCreated.Launch)
	}

	// 2e. open-harness accepts long claude://code/new?q=... deep links (>2048 bytes).
	var openedURL string
	srv.openHarnessURL = func(_ context.Context, safeURL string) error {
		openedURL = safeURL
		return nil
	}
	longDeepLink := "claude://code/new?q=" + strings.Repeat("hello%20", 400)
	if wOpen := post("/app/live/open-harness", map[string]string{"url": longDeepLink}, "http://127.0.0.1:8787"); wOpen.Code != http.StatusOK || openedURL != longDeepLink {
		t.Fatalf("open-harness long claude://code/new got %d body=%s openedLen=%d", wOpen.Code, wOpen.Body.String(), len(openedURL))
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

func TestLocalLaunchResumeLinksAndHydration(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{DataDir: filepath.Join(dir, "data"), Version: "v0.4.12-local"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.localHostname = "my-mac.local"
	ctx := context.Background()

	// Seed an older resumable session and older standalone run that will be pushed outside the top-120 picker window.
	rOldSess, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "claude-agent-old-conv-1",
		ConversationID: "old-conv-1",
		Hostname:       "my-mac.local",
		Workspace:      "/Users/dev/old-repo",
		Prompt:         "Old Claude task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude', created_unix = 1000, updated_unix = 1000 WHERE id = ?`, rOldSess.ID)

	rSolo, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		Hostname:  "my-mac.local",
		Workspace: "/Users/dev/solo-repo",
		Prompt:    "Standalone run without session",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'codex', created_unix = 1001, updated_unix = 1001 WHERE id = ?`, rSolo.ID)

	rApp, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "gemini-agent-app-ui-9",
		ConversationID: "app-ui-9",
		Hostname:       "my-mac.local",
		Workspace:      "/Users/dev/app-repo",
		Prompt:         "App UI task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-app', created_unix = 5000, updated_unix = 5000 WHERE id = ?`, rApp.ID)

	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787"+path, nil)
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	wantSessHref := `href="/app/launch?host=my-mac.local&amp;session=claude-agent-old-conv-1"`
	wantAppHref := `href="/app/launch?host=my-mac.local&amp;session=gemini-agent-app-ui-9"`
	wantSoloHref := fmt.Sprintf(`href="/app/launch?host=my-mac.local&amp;run=%s"`, rSolo.ID)

	// 1. Sessions list renders Resume in Launch for native CLI and Continue in Launch for app & synthetic run:.
	sessHTML := get("/app/sessions")
	for _, want := range []string{wantSessHref, wantAppHref, wantSoloHref, "Resume in Launch", "Continue in Launch"} {
		if !strings.Contains(sessHTML, want) {
			t.Errorf("/app/sessions missing %q", want)
		}
	}

	// 2. Session detail renders hero Resume in Launch + run card Resume.
	detailHTML := get("/app/sessions/claude-agent-old-conv-1")
	if !strings.Contains(detailHTML, `id="session-launch-resume-btn"`) || !strings.Contains(detailHTML, wantSessHref) || !strings.Contains(detailHTML, ">Resume in Launch<") || !strings.Contains(detailHTML, ">Resume<") {
		t.Errorf("/app/sessions/{id} missing expected launch links")
	}

	// 3. Runs page (both cards and compact list table layouts).
	runsCardsHTML := get("/app/runs")
	for _, want := range []string{wantSessHref, wantAppHref, wantSoloHref, "Resume in Launch", "Continue in Launch"} {
		if !strings.Contains(runsCardsHTML, want) {
			t.Errorf("/app/runs (cards) missing %q", want)
		}
	}
	runsListHTML := get("/app/runs?layout=list")
	for _, want := range []string{wantSessHref, wantSoloHref, ">Resume<", ">Launch<"} {
		if !strings.Contains(runsListHTML, want) {
			t.Errorf("/app/runs?layout=list missing %q", want)
		}
	}

	// 4. Replay viewer renders #launch-resume-btn in topbar share controls.
	replayHTML := get("/s/" + rOldSess.ID)
	if !strings.Contains(replayHTML, `id="launch-resume-btn"`) || !strings.Contains(replayHTML, wantSessHref) || !strings.Contains(replayHTML, "Resume in Launch") {
		t.Errorf("/s/{id} replay missing native resume launch link")
	}
	replaySoloHTML := get("/s/" + rSolo.ID)
	if !strings.Contains(replaySoloHTML, `id="launch-resume-btn"`) || !strings.Contains(replaySoloHTML, wantSoloHref) || !strings.Contains(replaySoloHTML, "Continue in Launch") {
		t.Errorf("/s/{id} solo replay missing continue launch link")
	}

	// 5. Push rOldSess and rSolo outside the top-120 /app/launch/data window and verify query hydration restores them.
	for i := 0; i < 125; i++ {
		ts := int64(2000 + i)
		r, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID: fmt.Sprintf("claude-agent-filler-%03d", i),
			Hostname:  "my-mac.local",
			Prompt:    fmt.Sprintf("Filler %d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude', created_unix = ?, updated_unix = ? WHERE id = ?`, ts, ts, r.ID)
	}

	rawHydrated := get("/app/launch/data?session=claude-agent-old-conv-1&session=run:" + rSolo.ID + "&session=does-not-exist")
	var payload struct {
		Sessions []contract.SessionLaunchContextItem `json:"sessions"`
		Runs     []contract.SessionLaunchContextItem `json:"runs"`
	}
	if err := json.Unmarshal([]byte(rawHydrated), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Sessions) == 0 || payload.Sessions[0].ID != "claude-agent-old-conv-1" || payload.Sessions[0].Workspace != "/Users/dev/old-repo" || payload.Sessions[0].ConversationID != "old-conv-1" {
		t.Fatalf("expected old session hydrated first, got %+v", payload.Sessions[:min(2, len(payload.Sessions))])
	}
	if len(payload.Runs) == 0 || payload.Runs[0].ID != rSolo.ID || payload.Runs[0].Workspace != "/Users/dev/solo-repo" {
		t.Fatalf("expected synthetic run: hydrated into runs first, got %+v", payload.Runs[:min(2, len(payload.Runs))])
	}
}

func TestLocalLaunchPaginationStepPinAndListPages(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{DataDir: filepath.Join(dir, "data"), Version: "v0.4.13-local"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.localHostname = "my-mac.local"
	ctx := context.Background()

	var targetRunID string
	for i := 0; i < 35; i++ {
		title := fmt.Sprintf("Task %02d", i)
		if i == 3 {
			title = "UniqueNeedleOAuthBug"
		}
		r, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID:      fmt.Sprintf("claude-agent-pg-%02d", i),
			ConversationID: fmt.Sprintf("pg-%02d", i),
			Hostname:       "my-mac.local",
			Workspace:      "/Users/dev/repo",
			Prompt:         title,
		})
		if err != nil {
			t.Fatal(err)
		}
		ts := int64(10000 + i)
		_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude', created_unix = ?, updated_unix = ? WHERE id = ?`, ts, ts, r.ID)
		if i == 3 {
			targetRunID = r.ID
		}
	}

	get := func(path, accept string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787"+path, nil)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		return rec
	}

	// 1. /app/launch/data pagination + server-side search across pages.
	var p1 struct {
		Sessions        []contract.SessionLaunchContextItem `json:"sessions"`
		SessionsPage    int                                 `json:"sessions_page"`
		SessionsTotal   int                                 `json:"sessions_total"`
		SessionsHasMore bool                                `json:"sessions_has_more"`
		Runs            []contract.SessionLaunchContextItem `json:"runs"`
		RunsTotal       int                                 `json:"runs_total"`
		RunsHasMore     bool                                `json:"runs_has_more"`
	}
	_ = json.Unmarshal(get("/app/launch/data?limit=10&sessions_page=1&runs_page=1", "application/json").Body.Bytes(), &p1)
	if len(p1.Sessions) != 10 || p1.SessionsTotal != 35 || !p1.SessionsHasMore || len(p1.Runs) != 10 || p1.RunsTotal != 35 || !p1.RunsHasMore {
		t.Fatalf("unexpected page 1 metadata: len(s)=%d total=%d more=%v len(r)=%d rtotal=%d", len(p1.Sessions), p1.SessionsTotal, p1.SessionsHasMore, len(p1.Runs), p1.RunsTotal)
	}
	var p4 struct {
		Sessions        []contract.SessionLaunchContextItem `json:"sessions"`
		SessionsHasMore bool                                `json:"sessions_has_more"`
	}
	_ = json.Unmarshal(get("/app/launch/data?limit=10&sessions_page=4", "application/json").Body.Bytes(), &p4)
	if len(p4.Sessions) != 5 || p4.SessionsHasMore {
		t.Fatalf("expected 5 items on page 4 with has_more=false, got len=%d more=%v", len(p4.Sessions), p4.SessionsHasMore)
	}
	var pSearch struct {
		Sessions      []contract.SessionLaunchContextItem `json:"sessions"`
		SessionsTotal int                                 `json:"sessions_total"`
	}
	_ = json.Unmarshal(get("/app/launch/data?q=UniqueNeedleOAuthBug&limit=10", "application/json").Body.Bytes(), &pSearch)
	if pSearch.SessionsTotal != 1 || len(pSearch.Sessions) != 1 || pSearch.Sessions[0].ID != "claude-agent-pg-03" {
		t.Fatalf("expected server search hit claude-agent-pg-03, got %+v", pSearch)
	}

	// 2. /app/launch step-pinning via context_steps + invalid ref rejection.
	post := func(payload contract.CreateSessionLaunchRequest) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/app/launch", bytes.NewReader(b))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("Origin", "http://127.0.0.1:8787")
		req.Header.Set("X-Step23-CSRF", srv.LaunchCSRFToken())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	badRec := post(contract.CreateSessionLaunchRequest{
		Hostname: "my-mac.local", Harness: "claude", Prompt: "Fix", ContextSteps: []string{targetRunID + ":0"},
	})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid step 0, got %d body=%s", badRec.Code, badRec.Body.String())
	}
	srv.launchLookPath = func(string) (string, error) { return "", os.ErrNotExist }
	okRec := post(contract.CreateSessionLaunchRequest{
		Hostname: "my-mac.local", Harness: "claude", Prompt: "Inspect race", ContextSteps: []string{targetRunID + ":14"},
	})
	if okRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid step pin, got %d body=%s", okRec.Code, okRec.Body.String())
	}
	var created struct {
		Launch contract.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal(okRec.Body.Bytes(), &created)
	if created.Launch.Mode != contract.LaunchModeMCPContext || len(created.Launch.ContextItems) != 1 || created.Launch.ContextItems[0].Step != 14 {
		t.Fatalf("expected pinned step 14 in mcp_context mode, got %+v", created.Launch)
	}
	if !strings.Contains(created.Launch.EffectivePrompt, fmt.Sprintf(`inspect_step(run_id=%q, step=14)`, targetRunID)) {
		t.Fatalf("expected inspect_step call in effective prompt, got:\n%s", created.Launch.EffectivePrompt)
	}

	// 3. /app/sessions and /app/runs pagination (HTML + JSON).
	var sessJSON struct {
		Count      int  `json:"count"`
		Total      int  `json:"total"`
		Page       int  `json:"page"`
		TotalPages int  `json:"total_pages"`
		HasPrev    bool `json:"has_prev"`
		HasNext    bool `json:"has_next"`
	}
	_ = json.Unmarshal(get("/app/sessions?limit=10&page=2", "application/json").Body.Bytes(), &sessJSON)
	if sessJSON.Count != 10 || sessJSON.Total != 35 || sessJSON.Page != 2 || sessJSON.TotalPages != 4 || !sessJSON.HasPrev || !sessJSON.HasNext {
		t.Fatalf("unexpected local sessions JSON pagination: %+v", sessJSON)
	}
	sessHTML := get("/app/sessions?limit=10&page=2", "text/html").Body.String()
	for _, want := range []string{`class="steps-pager"`, `Showing 11–20 of 35 · Page 2 of 4`, `← Previous`, `Next →`} {
		if !strings.Contains(sessHTML, want) {
			t.Errorf("local /app/sessions page 2 missing %q", want)
		}
	}
	var runsJSON struct {
		Count      int  `json:"count"`
		Total      int  `json:"total"`
		Page       int  `json:"page"`
		TotalPages int  `json:"total_pages"`
		HasPrev    bool `json:"has_prev"`
		HasNext    bool `json:"has_next"`
	}
	_ = json.Unmarshal(get("/app/runs?limit=10&page=4", "application/json").Body.Bytes(), &runsJSON)
	if runsJSON.Count != 5 || runsJSON.Total != 35 || runsJSON.Page != 4 || runsJSON.TotalPages != 4 || !runsJSON.HasPrev || runsJSON.HasNext {
		t.Fatalf("unexpected local runs JSON pagination: %+v", runsJSON)
	}
	runsHTML := get("/app/runs?limit=10&page=4", "text/html").Body.String()
	if !strings.Contains(runsHTML, `Showing 31–35 of 35 · Page 4 of 4`) {
		t.Errorf("local /app/runs page 4 missing pagination range")
	}
}

func TestLocalLaunchSecurityHardening(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "repo")
	outside := filepath.Join(dir, "other")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{DataDir: filepath.Join(dir, "data"), RedactPII: true, Version: "v0.4.14-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	srv.localHostname = "my-mac.local"
	srv.launchHomeDir = dir

	ctx := context.Background()
	r, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "claude-agent-sec-1",
		ConversationID: "sec-1",
		Hostname:       "remote-mac",
		Workspace:      ws,
		Prompt:         "seed",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude' WHERE id = ?`, r.ID)

	// 1. GET /app/launch page explicitly states all 6 allowed binaries and opt-in flag.
	pageReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/app/launch", nil)
	pageReq.RemoteAddr = "127.0.0.1:50001"
	pageRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /app/launch status=%d", pageRec.Code)
	}
	body := pageRec.Body.String()
	for _, want := range []string{"Allowed binaries only", "agy", "claude", "codex", "cursor-agent", "gemini", "opencode", "--enable-launches"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /app/launch missing %q", want)
		}
	}

	// 2. DNS rebinding: loopback RemoteAddr + matching Origin + Sec-Fetch-Site: same-origin,
	//    but non-loopback Host header -> MUST be rejected (403) on page, data, launch, and claim.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/app/launch", ""},
		{http.MethodGet, "/app/launch/data", ""},
		{http.MethodPost, "/app/launch", `{"hostname":"remote-mac","harness":"claude","prompt":"pwn"}`},
		{http.MethodPost, "/sessions/launches/claim", `{"hostname":"remote-mac"}`},
	} {
		req := httptest.NewRequest(tc.method, "http://evil.example:8787"+tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "127.0.0.1:51234"
		req.Host = "evil.example:8787"
		req.Header.Set("Origin", "http://evil.example:8787")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Step23-CSRF", srv.LaunchCSRFToken())
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("DNS rebinding %s %s got %d, want 403 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Keyless POST /app/launch without CSRF header rejected with 403.
	noCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/app/launch", strings.NewReader(`{"hostname":"remote-mac","harness":"claude","prompt":"hi"}`))
	noCSRF.RemoteAddr = "127.0.0.1:51235"
	noCSRF.Header.Set("Origin", "http://127.0.0.1:8787")
	noCSRF.Header.Set("Content-Type", "application/json")
	noCSRFRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF got %d, want 403", noCSRFRec.Code)
	}

	// 4. Workspace outside recorded host workspaces (and "/" root) rejected with 403.
	for _, badWS := range []string{"/", outside} {
		payload, _ := json.Marshal(contract.CreateSessionLaunchRequest{
			Hostname: "remote-mac", Harness: "claude", Workspace: badWS, Prompt: "hi",
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/app/launch", bytes.NewReader(payload))
		req.RemoteAddr = "127.0.0.1:51236"
		req.Header.Set("Origin", "http://127.0.0.1:8787")
		req.Header.Set("X-Step23-CSRF", srv.LaunchCSRFToken())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("workspace %q got %d, want 403 (body=%s)", badWS, rec.Code, rec.Body.String())
		}
	}

	// 5. Machine-ID pinning prevents another device with the same hostname from claiming.
	if err := srv.store.TouchHostDaemon(ctx, "remote-mac", "v0.4.14", "m_alpha111122223333"); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(contract.CreateSessionLaunchRequest{
		Hostname: "remote-mac", Harness: "claude", Workspace: ws, Prompt: "pinned",
	})
	pinReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/app/launch", bytes.NewReader(payload))
	pinReq.RemoteAddr = "127.0.0.1:51237"
	pinReq.Header.Set("Origin", "http://127.0.0.1:8787")
	pinReq.Header.Set("X-Step23-CSRF", srv.LaunchCSRFToken())
	pinReq.Header.Set("Content-Type", "application/json")
	pinRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusCreated {
		t.Fatalf("pinned launch got %d: %s", pinRec.Code, pinRec.Body.String())
	}
	wrong, err := srv.store.ClaimSessionLaunches(ctx, "remote-mac", 4, "m_other999988887777")
	if err != nil || len(wrong) != 0 {
		t.Fatalf("wrong machine claimed pinned job: len=%d err=%v", len(wrong), err)
	}
	empty, err := srv.store.ClaimSessionLaunches(ctx, "remote-mac", 4, "")
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty machine_id claimed pinned job: len=%d err=%v", len(empty), err)
	}
	right, err := srv.store.ClaimSessionLaunches(ctx, "remote-mac", 4, "m_alpha111122223333")
	if err != nil || len(right) != 1 {
		t.Fatalf("matching machine failed to claim pinned job: len=%d err=%v", len(right), err)
	}

	// 6. Status update redacts secrets and strips log_path to basename.
	secret := "ghp_1234567890abcdefghijklmnopqrstuvwxyzABCD"
	upd, err := srv.store.UpdateSessionLaunchStatus(ctx, right[0].ID, contract.UpdateSessionLaunchStatusRequest{
		Status:     contract.LaunchStatusCompleted,
		LogPath:    "/Users/secretuser/.local/share/23step/launches/" + right[0].ID + ".log",
		OutputTail: "leaked=" + secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	if upd.LogPath != right[0].ID+".log" {
		t.Fatalf("expected basename log_path, got %q", upd.LogPath)
	}
	if strings.Contains(upd.OutputTail, secret) {
		t.Fatalf("expected redacted output_tail, got %q", upd.OutputTail)
	}
}

func TestLocalLaunchObservedModelsPerHarness(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{DataDir: filepath.Join(dir, "data"), Version: "v0.4.15-local"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.localHostname = "dev-mac.local"

	ctx := context.Background()
	seed := func(sid, harness, model string, ts int64) {
		t.Helper()
		r, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID: sid,
			Hostname:  "dev-mac.local",
			Workspace: dir,
			Prompt:    "run " + sid,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = ?, model = ?, updated_unix = ? WHERE id = ?`, harness, model, ts, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	seed("claude-agent-m1", "claude", "claude-sonnet-4-5", 1730000100)
	seed("claude-agent-m2", "claude", "claude-opus-4-6", 1730000300)
	seed("claude-agent-m3", "claude", "claude-sonnet-4-5", 1730000200)
	seed("claude-agent-bad", "claude", "-bad model with spaces", 1730000400)
	seed("codex-agent-m1", "codex", "gpt-5.2-codex", 1730000500)

	hosts, err := srv.store.ListHostHarnesses(ctx, "dev-mac", "v0.4.15-local")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 {
		t.Fatalf("expected 1 host, got %+v", hosts)
	}
	byHarness := map[string]contract.HostHarnessRecord{}
	for _, h := range hosts[0].Harnesses {
		byHarness[h.Harness] = h
	}
	claudeModels := byHarness["claude"].Models
	if len(claudeModels) != 2 || claudeModels[0] != "claude-opus-4-6" || claudeModels[1] != "claude-sonnet-4-5" {
		t.Fatalf("expected deduplicated newest-first valid claude models, got %+v", claudeModels)
	}
	codexModels := byHarness["codex"].Models
	if len(codexModels) != 1 || codexModels[0] != "gpt-5.2-codex" {
		t.Fatalf("expected codex models [gpt-5.2-codex], got %+v", codexModels)
	}
}

// TestLocalLaunchClaudeMCPFreshInstallEndToEnd verifies the exact cross-harness
// launch scenario after a fresh `23step mcp install --global claude`:
// a prior non-Claude session is selected as MCP context and launched in Claude Code
// with permission_mode="default" (headless `claude -p`).
func TestLocalLaunchClaudeMCPFreshInstallEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell / Claude CLI test")
	}
	evalDir := func(p string) string {
		if real, err := filepath.EvalSymlinks(p); err == nil && real != "" {
			return real
		}
		return p
	}

	rootDir := evalDir(t.TempDir())
	ws := filepath.Join(rootDir, "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{DataDir: filepath.Join(rootDir, "data"), Version: "v0.4.16-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.localHostname = "launch-e2e-mac.local"

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	mcpURL := ts.URL + "/mcp"

	const (
		priorSessionID = "gemini-agent-320cb601-e2e"
		seededFact     = "FACT_E2E_NVDA_AFTER_HOURS_9481"
	)

	ctx := context.Background()
	priorRun, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      priorSessionID,
		ConversationID: "320cb601-e2e",
		Hostname:       "launch-e2e-mac.local",
		Workspace:      ws,
		Prompt:         seededFact + " Nvidia 10-Q Red Flags Analysis",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'gemini', session_title = ? WHERE id = ?`, "Nvidia 10-Q Red Flags Analysis", priorRun.ID); err != nil {
		t.Fatal(err)
	}
	// Seed a prior Claude run on the same host so the Launch API enables Claude on this host.
	claudeSeed, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "claude-agent-seed-1",
		ConversationID: "seed-1",
		Hostname:       "launch-e2e-mac.local",
		Workspace:      ws,
		Prompt:         "Prior claude session on host",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude' WHERE id = ?`, claudeSeed.ID); err != nil {
		t.Fatal(err)
	}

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
			t.Fatalf("POST /app/launch: %v", err)
		}
		defer resp.Body.Close()
		respBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST /app/launch got %d: %s", resp.StatusCode, string(respBytes))
		}
		var out struct {
			Launch contract.SessionLaunchJob `json:"launch"`
		}
		if err := json.Unmarshal(respBytes, &out); err != nil {
			t.Fatalf("unmarshal launch: %v (%s)", err, string(respBytes))
		}
		return out.Launch
	}

	waitLaunch := func(t *testing.T, id string, timeout time.Duration) contract.SessionLaunchJob {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			j, err := srv.store.GetSessionLaunch(ctx, id)
			if err == nil && (j.Status == contract.LaunchStatusCompleted || j.Status == contract.LaunchStatusFailed) {
				return j
			}
			time.Sleep(50 * time.Millisecond)
		}
		j, _ := srv.store.GetSessionLaunch(ctx, id)
		t.Fatalf("launch %s did not finish within %s (last=%+v)", id, timeout, j)
		return contract.SessionLaunchJob{}
	}

	t.Run("FreshInstallConfigAndMCPFlow", func(t *testing.T) {
		freshHome := evalDir(t.TempDir())
		logDir := filepath.Join(freshHome, "logs")

		// Simulate fresh `23step mcp install --global --url <local>/mcp claude`.
		res, err := hooksinstall.InstallMCP(hooksinstall.MCPInstallOptions{
			Agents:  []string{"claude"},
			Global:  true,
			RootDir: freshHome,
			HomeDir: freshHome,
			MCPURL:  mcpURL,
		})
		if err != nil {
			t.Fatalf("InstallMCP claude: %v", err)
		}
		if res.ServerName != "23step-local" {
			t.Fatalf("ServerName = %q, want 23step-local", res.ServerName)
		}
		rep := hooksinstall.StatusMCP(freshHome, freshHome, "23step-local", true, "")
		foundClaude := false
		for _, a := range rep.Agents {
			if a.Agent == "claude" {
				foundClaude = true
				if !a.Configured || a.CLIAutoApproved == nil || !*a.CLIAutoApproved {
					t.Fatalf("expected Claude configured & CLIAutoApproved=true after fresh install, got %+v", a)
				}
			}
		}
		if !foundClaude {
			t.Fatalf("claude missing from StatusMCP: %+v", rep.Agents)
		}

		// Mock claude binary that checks ~/.claude/settings.json permissions.allow
		// (enforcing headless default-mode permission rules) before calling /mcp.
		mockClaude := filepath.Join(freshHome, "mock-claude")
		script := `#!/bin/sh
set -eu
python3 - "$@" <<'PY'
import json, os, sys, urllib.request
args = sys.argv[1:]
if "-p" not in args:
    sys.stderr.write(f"missing -p flag: {args}\n")
    sys.exit(2)
if "--dangerously-skip-permissions" in args:
    sys.stderr.write(f"unexpected --dangerously-skip-permissions in default mode: {args}\n")
    sys.exit(2)
home = os.environ["HOME"]
with open(os.path.join(home, ".claude.json"), encoding="utf-8") as f:
    mcp_url = json.load(f)["mcpServers"]["23step-local"]["url"]
with open(os.path.join(home, ".claude", "settings.json"), encoding="utf-8") as f:
    allow = json.load(f).get("permissions", {}).get("allow", [])
for req in (
    "mcp__23step-local__get_run_summary",
    "mcp__23step-local__inspect_step",
    "mcp__23step-local__search_run_logs",
    "mcp__23step-local__get_step_image",
):
    if req not in allow:
        print(f"Claude requested permissions to use {req}, but you haven't granted it yet.")
        sys.exit(0)
payload = json.dumps({
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/call",
    "params": {"name": "get_run_summary", "arguments": {"session_id": "` + priorSessionID + `"}},
}).encode("utf-8")
req = urllib.request.Request(mcp_url, data=payload, headers={"Content-Type": "application/json", "Accept": "application/json"})
with urllib.request.urlopen(req, timeout=10) as resp:
    data = json.loads(resp.read().decode("utf-8"))
print(data["result"]["content"][0]["text"])
PY
`
		if err := os.WriteFile(mockClaude, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		t.Setenv("HOME", freshHome)
		srv.launchHomeDir = freshHome
		srv.launchLogDir = logDir
		srv.launchLookPath = func(file string) (string, error) {
			if file == "claude" {
				return mockClaude, nil
			}
			return "", os.ErrNotExist
		}

		created := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname:        "launch-e2e-mac.local",
			Harness:         "claude",
			Workspace:       ws,
			PermissionMode:  "default",
			Prompt:          "Why did the stock crash after hours?",
			ContextSessions: []string{priorSessionID},
		})
		if created.Mode != contract.LaunchModeMCPContext {
			t.Fatalf("Mode = %q, want %q", created.Mode, contract.LaunchModeMCPContext)
		}
		done := waitLaunch(t, created.ID, 10*time.Second)
		if done.Status != contract.LaunchStatusCompleted {
			t.Fatalf("expected completed launch, got %+v", done)
		}
		if !strings.Contains(done.OutputTail, seededFact) {
			t.Fatalf("expected launch output to contain seeded prior session fact %q, got:\n%s", seededFact, done.OutputTail)
		}
	})

	t.Run("RealClaudeCLIHeadlessLaunch", func(t *testing.T) {
		realClaude, err := exec.LookPath("claude")
		if err != nil {
			if os.Getenv("STEP23_REQUIRE_REAL_CLAUDE_E2E") == "1" {
				t.Fatalf("STEP23_REQUIRE_REAL_CLAUDE_E2E=1 but claude binary not found: %v", err)
			}
			t.Skipf("claude CLI not installed on PATH (%v); skipping real Claude CLI E2E subtest", err)
		}

		// Hermetic mock Anthropic Messages API that directs the real `claude -p`
		// binary to invoke a configured 23step MCP tool via ToolSearch -> tool_use
		// and reports the exact tool_result back as final text.
		var (
			mu         sync.Mutex
			targetTool string
			targetArgs map[string]any
		)
		setTarget := func(tool string, args map[string]any) {
			mu.Lock()
			defer mu.Unlock()
			targetTool = tool
			targetArgs = args
		}
		mockAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/v1/messages") || strings.Contains(r.URL.Path, "count_tokens") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"input_tokens":10}`))
				return
			}
			var req struct {
				Model    string `json:"model"`
				Stream   bool   `json:"stream"`
				Tools    []struct {
					Name string `json:"name"`
				} `json:"tools"`
				Messages []struct {
					Content any `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Model == "" {
				req.Model = "claude-sonnet-4-6"
			}

			mu.Lock()
			wantTool := targetTool
			wantArgs := targetArgs
			mu.Unlock()

			hasWantTool := false
			for _, tl := range req.Tools {
				if tl.Name == wantTool {
					hasWantTool = true
					break
				}
			}

			type toolRes struct {
				ToolUseID string
				IsError   bool
				Text      string
			}
			var results []toolRes
			for _, m := range req.Messages {
				blocks, ok := m.Content.([]any)
				if !ok {
					continue
				}
				for _, rawBlk := range blocks {
					blk, ok := rawBlk.(map[string]any)
					if !ok || blk["type"] != "tool_result" {
						continue
					}
					tr := toolRes{
						ToolUseID: fmt.Sprint(blk["tool_use_id"]),
						IsError:   blk["is_error"] == true,
					}
					switch c := blk["content"].(type) {
					case string:
						tr.Text = c
					default:
						b, _ := json.Marshal(c)
						tr.Text = string(b)
					}
					results = append(results, tr)
				}
			}

			hasTSResult := false
			var finalResult *toolRes
			for i := range results {
				if results[i].ToolUseID == "toolu_ts" {
					hasTSResult = true
				}
				if results[i].ToolUseID == "toolu_mcp" {
					finalResult = &results[i]
				}
			}

			var (
				blocks     []map[string]any
				stopReason string
			)
			switch {
			case finalResult != nil:
				blocks = []map[string]any{{
					"type": "text",
					"text": fmt.Sprintf("MCP_TOOL_RESULT is_error=%v body=%s", finalResult.IsError, finalResult.Text),
				}}
				stopReason = "end_turn"
			case hasWantTool || hasTSResult:
				blocks = []map[string]any{{
					"type":  "tool_use",
					"id":    "toolu_mcp",
					"name":  wantTool,
					"input": wantArgs,
				}}
				stopReason = "tool_use"
			default:
				blocks = []map[string]any{{
					"type":  "tool_use",
					"id":    "toolu_ts",
					"name":  "ToolSearch",
					"input": map[string]any{"query": "select:" + wantTool},
				}}
				stopReason = "tool_use"
			}

			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":          "msg_e2e",
					"type":        "message",
					"role":        "assistant",
					"model":       req.Model,
					"content":     blocks,
					"stop_reason": stopReason,
					"usage":       map[string]any{"input_tokens": 10, "output_tokens": 10},
				})
				return
			}

			writeEvent := func(ev string, payload any) {
				b, _ := json.Marshal(payload)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, b)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			writeEvent("message_start", map[string]any{
				"type": "message_start",
				"message": map[string]any{
					"id": "msg_e2e", "type": "message", "role": "assistant",
					"content": []any{}, "model": req.Model, "stop_reason": nil,
					"usage": map[string]any{"input_tokens": 10, "output_tokens": 1},
				},
			})
			for i, blk := range blocks {
				if blk["type"] == "tool_use" {
					inputJSON, _ := json.Marshal(blk["input"])
					writeEvent("content_block_start", map[string]any{
						"type": "content_block_start", "index": i,
						"content_block": map[string]any{"type": "tool_use", "id": blk["id"], "name": blk["name"], "input": map[string]any{}},
					})
					writeEvent("content_block_delta", map[string]any{
						"type": "content_block_delta", "index": i,
						"delta": map[string]any{"type": "input_json_delta", "partial_json": string(inputJSON)},
					})
					writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
				} else {
					writeEvent("content_block_start", map[string]any{
						"type": "content_block_start", "index": i,
						"content_block": map[string]any{"type": "text", "text": ""},
					})
					writeEvent("content_block_delta", map[string]any{
						"type": "content_block_delta", "index": i,
						"delta": map[string]any{"type": "text_delta", "text": blk["text"]},
					})
					writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
				}
			}
			writeEvent("message_delta", map[string]any{
				"type":  "message_delta",
				"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
				"usage": map[string]any{"output_tokens": 10},
			})
			writeEvent("message_stop", map[string]any{"type": "message_stop"})
		}))
		defer mockAnthropic.Close()

		t.Setenv("ANTHROPIC_BASE_URL", mockAnthropic.URL)
		t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test-dummy")
		t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
		srv.launchLookPath = func(file string) (string, error) {
			if file == "claude" {
				return realClaude, nil
			}
			return "", os.ErrNotExist
		}

		// Phase 1 (negative regression control): without ~/.claude/settings.json permissions.allow,
		// real `claude -p` denies mcp__23step-local__get_run_summary in default permission mode.
		noPermHome := evalDir(t.TempDir())
		noPermCfg, _ := json.Marshal(map[string]any{
			"mcpServers": map[string]any{
				"23step-local": map[string]any{"type": "http", "url": mcpURL},
			},
		})
		if err := os.WriteFile(filepath.Join(noPermHome, ".claude.json"), noPermCfg, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", noPermHome)
		srv.launchHomeDir = noPermHome
		srv.launchLogDir = filepath.Join(noPermHome, "logs")
		setTarget("mcp__23step-local__get_run_summary", map[string]any{"session_id": priorSessionID})

		negCreated := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname:        "launch-e2e-mac.local",
			Harness:         "claude",
			Workspace:       ws,
			PermissionMode:  "default",
			Prompt:          "Why did the stock crash after hours?",
			ContextSessions: []string{priorSessionID},
		})
		negDone := waitLaunch(t, negCreated.ID, 30*time.Second)
		if negDone.Status != contract.LaunchStatusCompleted {
			t.Fatalf("negative control launch failed unexpectedly: %+v", negDone)
		}
		if !strings.Contains(negDone.OutputTail, "is_error=true") || !strings.Contains(negDone.OutputTail, "haven't granted it yet") {
			t.Fatalf("expected negative control without settings.json to deny MCP tool, got:\n%s", negDone.OutputTail)
		}

		// Phase 2 (fresh install with fix): run hooksinstall.InstallMCP on a completely empty HOME,
		// then launch via POST /app/launch with permission_mode="default". Real `claude -p` must
		// allow mcp__23step-local__get_run_summary, call localserver /mcp, and return the seeded fact.
		freshHome := evalDir(t.TempDir())
		if _, err := hooksinstall.InstallMCP(hooksinstall.MCPInstallOptions{
			Agents:  []string{"claude"},
			Global:  true,
			RootDir: freshHome,
			HomeDir: freshHome,
			MCPURL:  mcpURL,
		}); err != nil {
			t.Fatalf("fresh InstallMCP claude: %v", err)
		}
		t.Setenv("HOME", freshHome)
		srv.launchHomeDir = freshHome
		srv.launchLogDir = filepath.Join(freshHome, "logs")
		setTarget("mcp__23step-local__get_run_summary", map[string]any{"session_id": priorSessionID})

		posCreated := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname:        "launch-e2e-mac.local",
			Harness:         "claude",
			Workspace:       ws,
			PermissionMode:  "default",
			Prompt:          "Why did the stock crash after hours?",
			ContextSessions: []string{priorSessionID},
		})
		posDone := waitLaunch(t, posCreated.ID, 30*time.Second)
		if posDone.Status != contract.LaunchStatusCompleted {
			t.Fatalf("fresh-install claude launch failed: %+v", posDone)
		}
		if !strings.Contains(posDone.OutputTail, "is_error=false") || !strings.Contains(posDone.OutputTail, seededFact) {
			t.Fatalf("expected fresh-install real claude -p to read prior session fact %q via MCP, got:\n%s", seededFact, posDone.OutputTail)
		}

		// Phase 3 (least privilege): write tool annotate_run remains denied in default mode.
		setTarget("mcp__23step-local__annotate_run", map[string]any{"run_id": priorRun.ID, "note": "should-be-denied"})
		writeCreated := postLaunch(t, contract.CreateSessionLaunchRequest{
			Hostname:        "launch-e2e-mac.local",
			Harness:         "claude",
			Workspace:       ws,
			PermissionMode:  "default",
			Prompt:          "Annotate the prior run",
			ContextSessions: []string{priorSessionID},
		})
		writeDone := waitLaunch(t, writeCreated.ID, 30*time.Second)
		if writeDone.Status != contract.LaunchStatusCompleted {
			t.Fatalf("least-privilege launch failed unexpectedly: %+v", writeDone)
		}
		if !strings.Contains(writeDone.OutputTail, "is_error=true") || !strings.Contains(writeDone.OutputTail, "haven't granted it yet") {
			t.Fatalf("expected write tool annotate_run to remain denied after fresh install, got:\n%s", writeDone.OutputTail)
		}
	})
}

func TestLocalLaunchSessionAndRunLinks(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{DataDir: filepath.Join(dir, "data"), RedactPII: true, Version: "v0.4.22-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	srv.localHostname = "link-mac.local"
	srv.launchHomeDir = dir

	ctx := context.Background()
	rSeed, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "claude-agent-seed-link",
		ConversationID: "seed-link",
		Hostname:       "remote-box",
		Workspace:      ws,
		Prompt:         "Seed remote host",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude' WHERE id = ?`, rSeed.ID)

	postLaunch := func(reqBody contract.CreateSessionLaunchRequest) contract.SessionLaunchJob {
		t.Helper()
		raw, _ := json.Marshal(reqBody)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/app/launch", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("Origin", "http://127.0.0.1:8787")
		req.Header.Set("X-Step23-CSRF", srv.LaunchCSRFToken())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /app/launch got %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Launch contract.SessionLaunchJob `json:"launch"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Launch
	}
	getLaunches := func() map[string]contract.SessionLaunchJob {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/app/launch/data", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /app/launch/data got %d: %s", rec.Code, rec.Body.String())
		}
		var data struct {
			Launches []contract.SessionLaunchJob `json:"launches"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		out := map[string]contract.SessionLaunchJob{}
		for _, j := range data.Launches {
			out[j.ID] = j
		}
		return out
	}

	// 1. New remote launch linked explicitly via OTLP step23.launch_id!
	jobNew := postLaunch(contract.CreateSessionLaunchRequest{
		Hostname: "remote-box", Harness: "claude", Workspace: ws, Prompt: "Audit billing webhooks",
	})
	otlpBody := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[
		{"key":"step23.session_id","value":{"stringValue":"claude-agent-launched-1"}},
		{"key":"step23.launch_id","value":{"stringValue":%q}},
		{"key":"gen_ai.client.name","value":{"stringValue":"claude"}},
		{"key":"step23.hostname","value":{"stringValue":"remote-box"}}
	]},"scopeSpans":[{"spans":[{
		"traceId":"aa11223344556677889900aabbccdd01",
		"spanId":"1122334455667701",
		"name":"gen_ai.client.hook.UserPromptSubmit",
		"startTimeUnixNano":"%d",
		"endTimeUnixNano":"%d",
		"attributes":[
			{"key":"gen_ai.client.hook.event","value":{"stringValue":"UserPromptSubmit"}},
			{"key":"gen_ai.input.messages","value":{"stringValue":"Audit billing webhooks"}}
		]
	}]}]}]}`, jobNew.ID, time.Now().UnixNano(), time.Now().Add(time.Second).UnixNano())
	otlpReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/v1/traces", strings.NewReader(otlpBody))
	otlpReq.Header.Set("Content-Type", "application/json")
	otlpRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(otlpRec, otlpReq)
	if otlpRec.Code != http.StatusOK {
		t.Fatalf("POST /v1/traces got %d: %s", otlpRec.Code, otlpRec.Body.String())
	}
	linkedRunID := strings.TrimSpace(otlpRec.Header().Get("X-Step23-Run-Id"))
	if linkedRunID == "" {
		t.Fatalf("expected X-Step23-Run-Id from /v1/traces")
	}

	// 2. Native resume launch immediately exposes session_id (even while pending!).
	jobRes := postLaunch(contract.CreateSessionLaunchRequest{
		Hostname: "remote-box", Harness: "claude", Workspace: ws,
		Prompt: "Resume seed session", ContextSessions: []string{"claude-agent-seed-link"},
	})

	byID := getLaunches()
	if got := byID[jobNew.ID]; got.SessionID != "claude-agent-launched-1" || got.RunID != linkedRunID || got.ShareID != linkedRunID {
		t.Fatalf("expected OTLP-linked launch job to expose session/run/share, got %+v", got)
	}
	if got := byID[jobRes.ID]; got.SessionID != "claude-agent-seed-link" || got.RunID != "" {
		t.Fatalf("expected pending resume launch to expose existing session_id only, got %+v", got)
	}

	// 3. Deleting the linked run removes the stale run link on subsequent /app/launch/data reads.
	if err := srv.store.DeleteRun(ctx, linkedRunID); err != nil {
		t.Fatal(err)
	}
	byIDAfterDel := getLaunches()
	if got := byIDAfterDel[jobNew.ID]; got.RunID != "" || got.ShareID != "" || got.SessionID != "" {
		t.Fatalf("expected deleted run+session to drop stale links on /app/launch/data, got %+v", got)
	}
}
