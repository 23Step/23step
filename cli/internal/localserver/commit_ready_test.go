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
	otelmap "github.com/23Step/23step/cli/pkg/otel"
)

func TestLocalCommitReadyEndToEndSupersededAutoLaunchAndAgentsTab(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	dir := t.TempDir()
	ws := filepath.Join(dir, "repo")
	logDir := filepath.Join(dir, "logs")
	prefsFile := filepath.Join(dir, "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsFile)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	mockAgy := filepath.Join(dir, "mock-agy")
	if err := os.WriteFile(mockAgy, []byte("#!/bin/sh\necho \"MOCK_LAUNCH:$*\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{
		DataDir:   filepath.Join(dir, "data"),
		PrefsFile: prefsFile,
		Version:   "test-commit-ready",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	srv.localHostname = "dev-mac.local"
	srv.launchHomeDir = dir
	srv.launchLogDir = logDir
	srv.launchLookPath = func(file string) (string, error) {
		if file == "agy" {
			return mockAgy, nil
		}
		return "", os.ErrNotExist
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx := context.Background()
	sessID := "gemini-agent-cr-sess-1"
	r1, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      sessID,
		ConversationID: "cr-conv-1",
		Hostname:       "dev-mac.local",
		Workspace:      ws,
		GitBranch:      "feat/checkout",
		Prompt:         "Implement checkout retry",
	})
	if err != nil {
		t.Fatalf("CreateOrJoinRun r1: %v", err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-cli' WHERE id = ?`, r1.ID)

	// Record assistant_response with [commit-ready: branch=feat/checkout] and finalize.
	if _, _, err := srv.store.StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     r1.ID,
		SessionID: sessID,
		Kind:      "assistant_response",
		Ts:        time.Now().UTC().Format(time.RFC3339Nano),
		Harness:   "antigravity-cli",
		Hostname:  "dev-mac.local",
		Status:    "ok",
		Text:      "Committed clean fix on feat/checkout. [commit-ready: branch=feat/checkout]",
	}}, false); err != nil {
		t.Fatalf("StoreTraceEvents r1: %v", err)
	}
	if _, err := srv.store.FinalizeRun(ctx, r1.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
		t.Fatalf("FinalizeRun r1: %v", err)
	}

	getHTML := func(path string) string {
		t.Helper()
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body := string(readAllClose(t, resp.Body))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, body)
		}
		return body
	}

	// 1. Commit Ready dropdown appears on sessions list, session detail, runs (cards + list), replay, and live snapshot.
	for _, page := range []string{
		"/app/sessions",
		"/app/sessions/" + sessID,
		"/app/runs",
		"/app/runs?layout=list",
		"/s/" + r1.ID,
	} {
		html := getHTML(page)
		for _, want := range []string{
			`data-commit-ready-menu`,
			`data-commit-action="push_commit"`,
			`data-commit-action="create_pr"`,
			`data-commit-action="push_and_merge"`,
			`Push commit`,
			`Create PR`,
			`Push and Merge`,
			`data-commit-auto-launch`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("GET %s missing %q", page, want)
			}
		}
	}

	snapBody := getHTML("/app/live/snapshot")
	var snap LiveSnapshot
	if err := json.Unmarshal([]byte(snapBody), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.LaunchCSRF == "" {
		t.Fatalf("expected non-empty launch_csrf in local no-auth snapshot")
	}
	if len(snap.Agents) != 1 || !snap.Agents[0].CommitReady || snap.Agents[0].CommitBranch != "feat/checkout" || snap.Agents[0].CommitActions == nil || !snap.Agents[0].CommitActions.Ready || len(snap.Agents[0].CommitActions.Options) != 3 {
		t.Fatalf("expected commit_ready agent in snapshot, got %+v", snap.Agents)
	}

	// 2. Auto-launch POST /app/launch with preset + auto_resolve_target enforces CSRF and queues/executes with preset prompt.
	autoPayload, _ := json.Marshal(contract.CreateSessionLaunchRequest{
		Preset:            contract.CommitActionCreatePR,
		Branch:            "feat/checkout",
		ContextSessions:   []string{sessID},
		AutoResolveTarget: true,
	})
	noCSRFReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/launch", bytes.NewReader(autoPayload))
	noCSRFReq.Header.Set("Content-Type", "application/json")
	noCSRFResp, err := http.DefaultClient.Do(noCSRFReq)
	if err != nil {
		t.Fatalf("POST /app/launch without CSRF: %v", err)
	}
	_ = readAllClose(t, noCSRFResp.Body)
	if noCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without X-Step23-CSRF, got %d", noCSRFResp.StatusCode)
	}

	okReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/launch", bytes.NewReader(autoPayload))
	okReq.Header.Set("Content-Type", "application/json")
	okReq.Header.Set("X-Step23-CSRF", snap.LaunchCSRF)
	okResp, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatalf("POST /app/launch with CSRF: %v", err)
	}
	okBody := readAllClose(t, okResp.Body)
	if okResp.StatusCode != http.StatusCreated && okResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/launch status=%d body=%s", okResp.StatusCode, okBody)
	}
	var launchOut struct {
		Job contract.SessionLaunchJob `json:"launch"`
	}
	if err := json.Unmarshal(okBody, &launchOut); err != nil {
		t.Fatalf("decode launch response: %v (%s)", err, okBody)
	}
	if launchOut.Job.ID == "" || launchOut.Job.Harness != "antigravity-cli" || !strings.Contains(launchOut.Job.Prompt, "pull request") || !strings.Contains(launchOut.Job.Prompt, "feat/checkout") {
		t.Fatalf("unexpected auto-launched job: %+v", launchOut.Job)
	}

	// 3. Starting a newer foreground run in the same session hides Commit Ready on BOTH session and earlier run.
	time.Sleep(15 * time.Millisecond)
	r2, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      sessID,
		ConversationID: "cr-conv-1",
		Hostname:       "dev-mac.local",
		Workspace:      ws,
		GitBranch:      "feat/checkout",
		Prompt:         "Follow-up tweak without commit",
	})
	if err != nil {
		t.Fatalf("CreateOrJoinRun r2: %v", err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-cli' WHERE id = ?`, r2.ID)
	if _, _, err := srv.store.StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     r2.ID,
		SessionID: sessID,
		Kind:      "assistant_response",
		Ts:        time.Now().UTC().Format(time.RFC3339Nano),
		Harness:   "antigravity-cli",
		Hostname:  "dev-mac.local",
		Status:    "ok",
		Text:      "Checked docs, no new commit created.",
	}}, false); err != nil {
		t.Fatalf("StoreTraceEvents r2: %v", err)
	}
	// While r2 is running AND after r2 finalizes without [commit-ready], r1 and session must hide Commit Ready.
	for _, phase := range []string{"while_r2_running", "after_r2_finalized"} {
		if phase == "after_r2_finalized" {
			if _, err := srv.store.FinalizeRun(ctx, r2.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
				t.Fatalf("FinalizeRun r2: %v", err)
			}
		}
		for _, page := range []string{
			"/app/sessions",
			"/app/sessions/" + sessID,
			"/app/runs",
			"/app/runs?layout=list",
			"/s/" + r1.ID,
		} {
			html := getHTML(page)
			if strings.Contains(html, `data-commit-ready-menu`) {
				t.Errorf("%s: GET %s unexpectedly rendered Commit Ready menu after superseded run", phase, page)
			}
		}
		var snapAfter LiveSnapshot
		if err := json.Unmarshal([]byte(getHTML("/app/live/snapshot")), &snapAfter); err != nil {
			t.Fatalf("%s: decode snapshot: %v", phase, err)
		}
		for _, ag := range snapAfter.Agents {
			if ag.CommitReady || ag.CommitActions != nil {
				t.Errorf("%s: live agent %s unexpectedly kept CommitReady after superseded run", phase, ag.RunID)
			}
		}
	}

	// 4. Settings Agents tab contains all 4 agent controls and syncs commitReady + autoLaunchCommitActions.
	settingsHTML := getHTML("/app/settings")
	agentsTabIdx := strings.Index(settingsHTML, `id="overlay-panel-agents"`)
	notifTabIdx := strings.Index(settingsHTML, `id="overlay-panel-notifications"`)
	if agentsTabIdx < 0 || notifTabIdx < 0 || agentsTabIdx >= notifTabIdx {
		t.Fatalf("expected #overlay-panel-agents before #overlay-panel-notifications (agents=%d notif=%d)", agentsTabIdx, notifTabIdx)
	}
	if !strings.Contains(settingsHTML, `data-overlay-tab="agents"`) {
		t.Errorf("GET /app/settings missing Agents tab button")
	}
	for _, needle := range []string{
		`id="pref-show-progress"`,
		`id="pref-ask-in-23step"`,
		`id="pref-commit-ready"`,
		`id="pref-auto-launch-commit-actions"`,
	} {
		idx := strings.Index(settingsHTML, needle)
		if idx <= agentsTabIdx || idx >= notifTabIdx {
			t.Errorf("expected %s inside #overlay-panel-agents (agents=%d idx=%d notif=%d)", needle, agentsTabIdx, idx, notifTabIdx)
		}
	}

	prefResp, err := http.Post(ts.URL+"/app/live/preferences", "application/json", strings.NewReader(`{
		"commit_ready": true,
		"auto_launch_commit_actions": true
	}`))
	if err != nil {
		t.Fatalf("POST /app/live/preferences: %v", err)
	}
	prefBody := readAllClose(t, prefResp.Body)
	if prefResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status=%d body=%s", prefResp.StatusCode, prefBody)
	}
	var snapPrefs LiveSnapshot
	if err := json.Unmarshal([]byte(getHTML("/app/live/snapshot")), &snapPrefs); err != nil {
		t.Fatalf("decode snapshot prefs: %v", err)
	}
	if snapPrefs.CommitReady == nil || !*snapPrefs.CommitReady {
		t.Fatalf("expected snapshot commit_ready=true, got %v", snapPrefs.CommitReady)
	}
	if snapPrefs.AutoLaunchCommitActions == nil || !*snapPrefs.AutoLaunchCommitActions {
		t.Fatalf("expected snapshot auto_launch_commit_actions=true, got %v", snapPrefs.AutoLaunchCommitActions)
	}
	rawPrefsFile, err := os.ReadFile(prefsFile)
	if err != nil {
		t.Fatalf("read shared preferences.json: %v", err)
	}
	var shared map[string]any
	if err := json.Unmarshal(rawPrefsFile, &shared); err != nil {
		t.Fatalf("parse shared preferences.json: %v", err)
	}
	if shared["commitReady"] != true || shared["autoLaunchCommitActions"] != true {
		t.Fatalf("shared preferences.json = %s, want commitReady=true and autoLaunchCommitActions=true", rawPrefsFile)
	}
}
