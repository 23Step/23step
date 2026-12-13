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

	"github.com/23Step/23step/cli/internal/sidecar"
	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/coder/websocket"
)

func TestLocalFollowUpSidecarVsLaunchAndModeClaimIsolation(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "repo")
	logDir := filepath.Join(dir, "logs")
	prefsFile := filepath.Join(dir, "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsFile)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	mockLaunched := filepath.Join(dir, "launched.txt")
	mockBin := filepath.Join(dir, "mock-claude")
	if err := os.WriteFile(mockBin, []byte("#!/bin/sh\necho \"$*\" > \""+mockLaunched+"\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{
		DataDir:   filepath.Join(dir, "data"),
		PrefsFile: prefsFile,
		Version:   "test-followup",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	srv.localHostname = "dev-mac.local"
	srv.launchHomeDir = dir
	srv.launchLogDir = logDir
	srv.launchLookPath = func(file string) (string, error) {
		if file == "claude" || file == "agy" {
			return mockBin, nil
		}
		return "", os.ErrNotExist
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx := context.Background()

	// 1. Seed a finalized Antigravity App run and a finalized Claude Code run.
	agySess := "antigravity-app-fu-sess-1"
	rAgy, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      agySess,
		ConversationID: "conv-agy-app-1",
		Hostname:       "dev-mac.local",
		Workspace:      ws,
		Prompt:         "Inspect auth flow",
	})
	if err != nil {
		t.Fatalf("CreateOrJoinRun agy: %v", err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-app' WHERE id = ?`, rAgy.ID)
	if _, _, err := srv.store.StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     rAgy.ID,
		SessionID: agySess,
		Kind:      "assistant_response",
		Ts:        time.Now().UTC().Format(time.RFC3339Nano),
		Harness:   "antigravity-app",
		Hostname:  "dev-mac.local",
		Status:    "ok",
		Text:      "Auth flow verified.",
	}}, false); err != nil {
		t.Fatalf("StoreTraceEvents agy: %v", err)
	}
	if _, err := srv.store.FinalizeRun(ctx, rAgy.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
		t.Fatalf("FinalizeRun agy: %v", err)
	}

	claudeSess := "claude-code-fu-sess-1"
	rClaude, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      claudeSess,
		ConversationID: "conv-claude-1",
		Hostname:       "dev-mac.local",
		Workspace:      ws,
		Prompt:         "Refactor billing worker",
	})
	if err != nil {
		t.Fatalf("CreateOrJoinRun claude: %v", err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude-code' WHERE id = ?`, rClaude.ID)
	if _, _, err := srv.store.StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     rClaude.ID,
		SessionID: claudeSess,
		Kind:      "assistant_response",
		Ts:        time.Now().UTC().Format(time.RFC3339Nano),
		Harness:   "claude-code",
		Hostname:  "dev-mac.local",
		Status:    "ok",
		Text:      "Billing worker refactored.",
	}}, false); err != nil {
		t.Fatalf("StoreTraceEvents claude: %v", err)
	}
	if _, err := srv.store.FinalizeRun(ctx, rClaude.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
		t.Fatalf("FinalizeRun claude: %v", err)
	}

	postJSON := func(path string, body any, csrf string) (*http.Response, []byte) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if csrf != "" {
			req.Header.Set("X-Step23-CSRF", csrf)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return resp, readAllClose(t, resp.Body)
	}

	// 2a. Before any sidecar has connected, live snapshot reports honest CLI fallback (not silent sidecar)
	// and POST /app/launch with prefer_sidecar=true + auto_resolve_target=false returns 409 instead of a stuck pending job!
	snapOffResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot (offline): %v", err)
	}
	var snapOff LiveSnapshot
	if err := json.Unmarshal(readAllClose(t, snapOffResp.Body), &snapOff); err != nil {
		t.Fatalf("decode offline snapshot: %v", err)
	}
	var agyOffFu *contract.FollowUpAction
	for _, ag := range snapOff.Agents {
		if ag.RunID == rAgy.ID {
			agyOffFu = ag.FollowUp
		}
	}
	if agyOffFu == nil || !agyOffFu.Available || agyOffFu.Transport != contract.FollowUpTransportLaunch || agyOffFu.SidecarOnline || agyOffFu.SidecarSetupCmd != "23step sidecar install --local" {
		t.Fatalf("expected honest CLI fallback + setup cmd when sidecar offline, got %+v", agyOffFu)
	}
	// Explicit sidecar-only request while sidecar offline -> 409 Conflict (never creates stuck pending job).
	offResp, offRaw := postJSON("/app/launch", contract.CreateSessionLaunchRequest{
		Hostname:        "dev-mac.local",
		Prompt:          "Should not stick in pending",
		ContextSessions: []string{agySess},
		PreferSidecar:   true,
	}, snapOff.LaunchCSRF)
	if offResp.StatusCode != http.StatusConflict || !strings.Contains(string(offRaw), "23step sidecar install --local") {
		t.Fatalf("expected 409 with local sidecar install hint, got status=%d body=%s", offResp.StatusCode, offRaw)
	}
	// Auto-resolve follow-up while sidecar offline falls back to agy + MCP and executes instead of sticking in pending.
	fbResp, fbRaw := postJSON("/app/launch", contract.CreateSessionLaunchRequest{
		Prompt:            "Fallback to agy while sidecar offline",
		ContextSessions:   []string{agySess},
		AutoResolveTarget: true,
		PreferSidecar:     true,
	}, snapOff.LaunchCSRF)
	if fbResp.StatusCode != http.StatusCreated && fbResp.StatusCode != http.StatusOK {
		t.Fatalf("offline fallback POST /app/launch status=%d body=%s", fbResp.StatusCode, fbRaw)
	}
	var fbLaunch struct {
		Launch contract.SessionLaunchJob `json:"launch"`
	}
	if err := json.Unmarshal(fbRaw, &fbLaunch); err != nil {
		t.Fatalf("decode fallback launch: %v (%s)", err, fbRaw)
	}
	if fbLaunch.Launch.Mode != contract.LaunchModeMCPContext || fbLaunch.Launch.Harness != "antigravity-cli" {
		t.Fatalf("expected offline sidecar fallback to mcp_context/antigravity-cli, got %+v", fbLaunch.Launch)
	}
	// Wait for the detached fallback CLI process to finish before clearing mockLaunched,
	// avoiding a race with step 4's assertion that sidecar launches do not run StartDetached.
	fbDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(fbDeadline) {
		if j, gerr := srv.store.GetSessionLaunch(ctx, fbLaunch.Launch.ID); gerr == nil && (j.Status == contract.LaunchStatusCompleted || j.Status == contract.LaunchStatusFailed) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = os.Remove(mockLaunched)

	// When no CLI binaries exist AND sidecar is offline, auto_resolve_target also returns 409 instead of a stuck pending job.
	origLookPath := srv.launchLookPath
	srv.launchLookPath = func(string) (string, error) { return "", os.ErrNotExist }
	noCLIResp, noCLIRaw := postJSON("/app/launch", contract.CreateSessionLaunchRequest{
		Prompt:            "No CLI and no sidecar",
		ContextSessions:   []string{agySess},
		AutoResolveTarget: true,
		PreferSidecar:     true,
	}, snapOff.LaunchCSRF)
	srv.launchLookPath = origLookPath
	if noCLIResp.StatusCode != http.StatusConflict || !strings.Contains(string(noCLIRaw), "23step sidecar install --local") {
		t.Fatalf("expected 409 when neither sidecar nor CLI is available, got status=%d body=%s", noCLIResp.StatusCode, noCLIRaw)
	}

	// 2b. Sidecar comes online via mode-isolated claim heartbeat -> live snapshot upgrades to sidecar ONLY for antigravity-app!
	hbResp, hbRaw := postJSON("/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname:   "dev-mac.local",
		CLIVersion: "test-sidecar",
		Limit:      4,
		Modes:      []string{contract.LaunchModeSidecar},
	}, snapOff.LaunchCSRF)
	if hbResp.StatusCode != http.StatusOK {
		t.Fatalf("sidecar heartbeat claim status=%d body=%s", hbResp.StatusCode, hbRaw)
	}

	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot: %v", err)
	}
	snapBody := readAllClose(t, snapResp.Body)
	var snap LiveSnapshot
	if err := json.Unmarshal(snapBody, &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	var agyFu, claudeFu *contract.FollowUpAction
	for _, ag := range snap.Agents {
		switch ag.RunID {
		case rAgy.ID:
			agyFu = ag.FollowUp
		case rClaude.ID:
			claudeFu = ag.FollowUp
		}
	}
	if agyFu == nil || !agyFu.Available || agyFu.Transport != contract.FollowUpTransportSidecar || !agyFu.NativeResume || !agyFu.SidecarOnline || agyFu.Badge != "Sends to Antigravity App" {
		t.Fatalf("expected online sidecar followup for antigravity-app, got %+v", agyFu)
	}
	if claudeFu == nil || !claudeFu.Available || claudeFu.Transport != contract.FollowUpTransportLaunch || !claudeFu.NativeResume {
		t.Fatalf("expected launch/resume followup for claude-code, got %+v", claudeFu)
	}

	// 3. Verify Replay HTML includes step-followup-wrap and followup metadata, and Launch UI prefills ?prompt=.
	for _, tc := range []struct {
		runID     string
		wantTrans string
	}{
		{rAgy.ID, `"transport":"sidecar"`},
		{rClaude.ID, `"transport":"launch"`},
	} {
		resp, err := http.Get(ts.URL + "/s/" + tc.runID)
		if err != nil {
			t.Fatalf("GET /s/%s: %v", tc.runID, err)
		}
		html := string(readAllClose(t, resp.Body))
		if !strings.Contains(html, `id="step-followup-wrap"`) {
			t.Errorf("GET /s/%s missing step-followup-wrap", tc.runID)
		}
		if !strings.Contains(html, tc.wantTrans) {
			t.Errorf("GET /s/%s missing %s in embedded doc JSON", tc.runID, tc.wantTrans)
		}
	}

	launchPageResp, err := http.Get(ts.URL + "/app/launch?prompt=Add+edge+case+tests")
	if err != nil {
		t.Fatalf("GET /app/launch: %v", err)
	}
	launchPageHTML := string(readAllClose(t, launchPageResp.Body))
	if !strings.Contains(launchPageHTML, "prefillPrompt") {
		t.Errorf("expected GET /app/launch to include client-side prefillPrompt support")
	}

	// 4. POST /app/launch with prefer_sidecar=true on antigravity-app (now that sidecar is online) queues a sidecar job without spawning local CLI.
	resp, raw := postJSON("/app/launch", contract.CreateSessionLaunchRequest{
		Prompt:            "Now add unit tests for token refresh",
		ContextSessions:   []string{agySess},
		AutoResolveTarget: true,
		PreferSidecar:     true,
	}, snap.LaunchCSRF)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/launch sidecar status=%d body=%s", resp.StatusCode, raw)
	}
	var agyLaunch struct {
		Launch contract.SessionLaunchJob `json:"launch"`
		Mode   string                    `json:"mode"`
	}
	if err := json.Unmarshal(raw, &agyLaunch); err != nil {
		t.Fatalf("decode agy launch: %v (%s)", err, raw)
	}
	if agyLaunch.Launch.Mode != contract.LaunchModeSidecar || agyLaunch.Launch.Harness != "antigravity-app" || agyLaunch.Launch.Status != contract.LaunchStatusPending {
		t.Fatalf("unexpected sidecar launch job: %+v", agyLaunch.Launch)
	}
	if agyLaunch.Launch.ResumeConversationID != "conv-agy-app-1" {
		t.Fatalf("expected resume_conversation_id=conv-agy-app-1, got %q", agyLaunch.Launch.ResumeConversationID)
	}
	// Ensure local StartDetached was NOT run for the sidecar job.
	if _, err := os.Stat(mockLaunched); err == nil {
		t.Fatalf("sidecar job must NOT execute local StartDetached launcher binary")
	}

	// 5. Mode-isolated claiming: default CLI daemon (Modes: nil) must NOT claim sidecar jobs!
	claimResp, claimRaw := postJSON("/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname: "dev-mac.local",
		Limit:    5,
	}, snap.LaunchCSRF)
	if claimResp.StatusCode != http.StatusOK {
		t.Fatalf("default claim status=%d body=%s", claimResp.StatusCode, claimRaw)
	}
	var defClaim contract.ClaimSessionLaunchesResponse
	if err := json.Unmarshal(claimRaw, &defClaim); err != nil {
		t.Fatalf("decode default claim: %v", err)
	}
	if len(defClaim.Launches) != 0 {
		t.Fatalf("default claim (modes=nil) must NOT claim sidecar jobs, got %+v", defClaim.Launches)
	}

	// Sidecar claim (Modes: ["sidecar"]) MUST claim the antigravity-app sidecar job.
	scResp, scRaw := postJSON("/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname: "dev-mac.local",
		Limit:    5,
		Modes:    []string{contract.LaunchModeSidecar},
	}, snap.LaunchCSRF)
	if scResp.StatusCode != http.StatusOK {
		t.Fatalf("sidecar claim status=%d body=%s", scResp.StatusCode, scRaw)
	}
	var scClaim contract.ClaimSessionLaunchesResponse
	if err := json.Unmarshal(scRaw, &scClaim); err != nil {
		t.Fatalf("decode sidecar claim: %v", err)
	}
	if len(scClaim.Launches) != 1 || scClaim.Launches[0].ID != agyLaunch.Launch.ID {
		t.Fatalf("expected sidecar claim to return job %s, got %+v", agyLaunch.Launch.ID, scClaim.Launches)
	}

	// 6. POST /app/launch with prefer_sidecar=true on claude-code still uses Launch (mode=resume), never sidecar.
	resp2, raw2 := postJSON("/app/launch", contract.CreateSessionLaunchRequest{
		Prompt:            "Double-check idempotency keys",
		ContextSessions:   []string{claudeSess},
		AutoResolveTarget: true,
		PreferSidecar:     true,
	}, snap.LaunchCSRF)
	if resp2.StatusCode != http.StatusCreated && resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/launch claude status=%d body=%s", resp2.StatusCode, raw2)
	}
	var claudeLaunch struct {
		Launch contract.SessionLaunchJob `json:"launch"`
	}
	if err := json.Unmarshal(raw2, &claudeLaunch); err != nil {
		t.Fatalf("decode claude launch: %v (%s)", err, raw2)
	}
	if claudeLaunch.Launch.Mode != contract.LaunchModeResume || claudeLaunch.Launch.Harness != "claude" {
		t.Fatalf("expected claude follow-up to use resume/claude, got %+v", claudeLaunch.Launch)
	}
	// Sidecar claim must NOT pick up the claude job.
	scResp2, scRaw2 := postJSON("/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname: "dev-mac.local",
		Limit:    5,
		Modes:    []string{contract.LaunchModeSidecar},
	}, snap.LaunchCSRF)
	if scResp2.StatusCode != http.StatusOK {
		t.Fatalf("second sidecar claim status=%d body=%s", scResp2.StatusCode, scRaw2)
	}
	var scClaim2 contract.ClaimSessionLaunchesResponse
	if err := json.Unmarshal(scRaw2, &scClaim2); err != nil {
		t.Fatalf("decode second sidecar claim: %v", err)
	}
	if len(scClaim2.Launches) != 0 {
		t.Fatalf("sidecar claim must NOT pick up non-sidecar claude job, got %+v", scClaim2.Launches)
	}
	// Wait for the detached mock-claude process to exit cleanly before TempDir cleanup.
	clDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(clDeadline) {
		if j, gerr := srv.store.GetSessionLaunch(ctx, claudeLaunch.Launch.ID); gerr == nil && (j.Status == contract.LaunchStatusCompleted || j.Status == contract.LaunchStatusFailed) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestLocalFollowUpBrowserEndToEnd(t *testing.T) {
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
	logDir := filepath.Join(root, "logs")
	prefsFile := filepath.Join(root, "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsFile)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	claudeOut := filepath.Join(root, "claude-called.txt")
	mockClaude := filepath.Join(root, "mock-claude")
	if err := os.WriteFile(mockClaude, []byte("#!/bin/sh\necho \"$*\" > \""+claudeOut+"\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	agentAPIOut := filepath.Join(root, "agentapi-called.txt")
	mockAgentAPI := filepath.Join(root, "mock-agentapi")
	if err := os.WriteFile(mockAgentAPI, []byte("#!/bin/sh\nprintf '%s|%s|%s|%s|%s\\n' \"$1\" \"$2\" \"$3\" \"$4\" \"$5\" > \""+agentAPIOut+"\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Config{
		DataDir:   filepath.Join(root, "data"),
		PrefsFile: prefsFile,
		Version:   "test-followup-browser",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	srv.localHostname = "br-mac.local"
	srv.launchHomeDir = root
	srv.launchLogDir = logDir
	srv.launchLookPath = func(file string) (string, error) {
		if file == "claude" {
			return mockClaude, nil
		}
		return "", os.ErrNotExist
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Mark product tour complete so its modal never covers controls.
	tourReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/tour", strings.NewReader(`{"action":"complete"}`))
	tourReq.Header.Set("Content-Type", "application/json")
	tourReq.Header.Set("Origin", ts.URL)
	if resp, err := http.DefaultClient.Do(tourReq); err != nil {
		t.Fatal(err)
	} else {
		_ = readAllClose(t, resp.Body)
	}

	ctx := context.Background()
	agySess := "antigravity-app-br-fu-1"
	rAgy, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      agySess,
		ConversationID: "conv-agy-br-1",
		Hostname:       "br-mac.local",
		Workspace:      ws,
		Prompt:         "Build Antigravity App card",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'antigravity-app' WHERE id = ?`, rAgy.ID)
	_, _, _ = srv.store.StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     rAgy.ID,
		SessionID: agySess,
		Kind:      "assistant_response",
		Ts:        time.Now().UTC().Format(time.RFC3339Nano),
		Harness:   "antigravity-app",
		Hostname:  "br-mac.local",
		Status:    "ok",
		Text:      "Antigravity App card complete.",
	}}, false)
	if _, err := srv.store.FinalizeRun(ctx, rAgy.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
		t.Fatal(err)
	}

	claudeSess := "claude-code-br-fu-1"
	rClaude, _, err := srv.store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      claudeSess,
		ConversationID: "conv-claude-br-1",
		Hostname:       "br-mac.local",
		Workspace:      ws,
		Prompt:         "Tune Postgres indexes",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.store.db.ExecContext(ctx, `UPDATE runs SET harness = 'claude-code' WHERE id = ?`, rClaude.ID)
	_, _, _ = srv.store.StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     rClaude.ID,
		SessionID: claudeSess,
		Kind:      "assistant_response",
		Ts:        time.Now().UTC().Format(time.RFC3339Nano),
		Harness:   "claude-code",
		Hostname:  "br-mac.local",
		Status:    "ok",
		Text:      "Indexes tuned.",
	}}, false)
	if _, err := srv.store.FinalizeRun(ctx, rClaude.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
		t.Fatal(err)
	}

	// 0. Before sidecar starts, seed a pre-existing stale pending sidecar job and verify /app/launch
	// renders the 'sidecar' badge and offline warning banner, and Replay UI shows the --local install hint!
	staleJob, err := srv.store.CreateSessionLaunch(ctx, contract.SessionLaunchJob{
		HostKey:              "br-mac.local",
		Hostname:             "br-mac.local",
		Harness:              "antigravity-app",
		Workspace:            ws,
		PermissionMode:       contract.LaunchPermDefault,
		Prompt:               "Stale pending sidecar prompt",
		EffectivePrompt:      "Stale pending sidecar prompt",
		Mode:                 contract.LaunchModeSidecar,
		ResumeSessionID:      agySess,
		ResumeConversationID: "conv-agy-br-1",
		SessionID:            agySess,
	})
	if err != nil {
		t.Fatal(err)
	}

	wsConn := startAndConnectTourChrome(t, chrome, ts.URL+"/app/launch?session="+agySess)
	defer wsConn.Close(websocket.StatusNormalClosure, "")
	waitTourJS(t, wsConn, `(() => {
		const badge = document.querySelector('#launch-history .launch-badge.sidecar');
		const warn = document.querySelector('#launch-history [data-sidecar-pending-warn="1"]');
		const cp = document.querySelector('#launch-history [data-copy-job-prompt="1"]');
		return !!badge && badge.textContent.trim() === "sidecar" && !!warn && warn.textContent.includes("23step sidecar install --local") && !!cp;
	})()`)
	// Verify pending job "Copy prompt" copies the stale prompt to clipboard.
	evalTourJS(t, wsConn, `(() => {
		window.__copiedTexts = [];
		Object.defineProperty(navigator, "clipboard", {
			configurable: true,
			value: { writeText: (t) => { window.__copiedTexts.push(String(t)); return Promise.resolve(); } }
		});
		document.querySelector('#launch-history [data-copy-job-prompt="1"]').click();
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `Array.isArray(window.__copiedTexts) && window.__copiedTexts.length === 1 && window.__copiedTexts[0] === "Stale pending sidecar prompt"`)
	// Cancel the stale job so the sidecar RunOnce below only delivers the live Replay follow-up.
	if _, _, err := srv.store.CancelSessionLaunch(ctx, staleJob.ID); err != nil {
		t.Fatal(err)
	}

	// Verify Replay UI shows --local setup hint while sidecar is offline.
	tourCDPCall(t, wsConn, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + rAgy.ID})
	waitTourJS(t, wsConn, `(() => {
		const wrap = document.getElementById("step-followup-wrap");
		return !!wrap && !wrap.hidden && wrap.textContent.includes("23step sidecar install --local");
	})()`)

	// Register sidecar online heartbeat (simulating running Antigravity App sidecar).
	scClient := client.New(ts.URL, "")
	if _, err := sidecar.RunOnce(ctx, scClient, sidecar.RunOptions{
		Hostname:   "br-mac.local",
		CLIVersion: "test-sidecar",
		LookPath: func(file string) (string, error) {
			if file == "agentapi" {
				return mockAgentAPI, nil
			}
			return "", os.ErrNotExist
		},
	}); err != nil {
		t.Fatalf("sidecar initial heartbeat RunOnce: %v", err)
	}

	// 1. Replay UI (/s/<rAgy.ID>): with sidecar online, always-visible Follow-Up composer -> sidecar job -> sidecar.RunOnce delivers to mock agentapi with --as-user --!
	tourCDPCall(t, wsConn, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + rAgy.ID})
	waitTourJS(t, wsConn, `(() => {
		const wrap = document.getElementById("step-followup-wrap");
		return !!wrap && !wrap.hidden && wrap.textContent.includes("Sends to Antigravity App") && !wrap.textContent.includes("23step sidecar install");
	})()`)

	evalTourJS(t, wsConn, `(() => {
		const ta = document.querySelector('[data-step-followup-input="1"]');
		ta.focus();
		ta.value = "Add keyboard shortcut tooltip";
		ta.dispatchEvent(new Event("input", { bubbles: true }));
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `(() => {
		const link = document.querySelector('#step-followup-wrap a.fu-launch-link');
		return !!link && link.getAttribute("href").includes("prompt=Add%20keyboard%20shortcut%20tooltip");
	})()`)

	evalTourJS(t, wsConn, `document.querySelector('[data-step-followup-send="1"]').click(); "ok"`)
	waitTourJS(t, wsConn, `(() => {
		const st = document.querySelector('#step-followup-wrap .fu-status.is-ok');
		return !!st && st.textContent.includes("Sent to Antigravity App");
	})()`)

	// Deliver the queued sidecar job via real sidecar.RunOnce using mock agentapi!
	stats, err := sidecar.RunOnce(ctx, scClient, sidecar.RunOptions{
		Hostname:   "br-mac.local",
		CLIVersion: "test-sidecar",
		LookPath: func(file string) (string, error) {
			if file == "agentapi" {
				return mockAgentAPI, nil
			}
			return "", os.ErrNotExist
		},
	})
	if err != nil {
		t.Fatalf("sidecar.RunOnce: %v", err)
	}
	if stats.Delivered != 1 || stats.Failed != 0 {
		t.Fatalf("expected 1 delivered sidecar job, got %+v", stats)
	}
	gotAgentAPI, err := os.ReadFile(agentAPIOut)
	if err != nil {
		t.Fatalf("expected mock agentapi invocation: %v", err)
	}
	if strings.TrimSpace(string(gotAgentAPI)) != "send-message|--as-user|--|conv-agy-br-1|Add keyboard shortcut tooltip" {
		t.Fatalf("unexpected agentapi args: %q", string(gotAgentAPI))
	}

	// 2. Web Live Widget dock on /app/sessions: Follow up button collapsed by default, expands inline on click, submits Claude Launch follow-up!
	tourCDPCall(t, wsConn, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions"})
	waitTourJS(t, wsConn, `!!document.querySelector('[data-agent-dock]')`)
	evalTourJS(t, wsConn, `(() => {
		const panel = document.querySelector('[data-agent-dock] [data-dock-panel]');
		const toggle = document.querySelector('[data-agent-dock] [data-dock-toggle]');
		if (panel && panel.hidden && toggle) toggle.click();
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `document.querySelectorAll('[data-agent-dock] button[data-followup-toggle="1"]').length >= 2 && document.querySelectorAll('[data-agent-dock] .fu-composer').length === 0`)

	// Expand Follow up on the Claude Code session card and submit.
	evalTourJS(t, wsConn, `(() => {
		const btn = document.querySelector('[data-agent-dock] [data-session-card="claude-code-br-fu-1"] button[data-followup-toggle="1"]');
		btn.click();
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `(() => {
		const card = document.querySelector('[data-agent-dock] [data-session-card="claude-code-br-fu-1"]');
		const badge = card && card.querySelector('.fu-composer .fu-badge.is-native');
		return !!badge && badge.textContent.includes("Resumes Claude Code");
	})()`)

	evalTourJS(t, wsConn, `(() => {
		const card = document.querySelector('[data-agent-dock] [data-session-card="claude-code-br-fu-1"]');
		const ta = card.querySelector('.fu-input');
		ta.value = "Verify composite index selectivity";
		ta.dispatchEvent(new Event("input", { bubbles: true }));
		card.querySelector('.fu-send-btn').click();
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `(() => {
		const card = document.querySelector('[data-agent-dock] [data-session-card="claude-code-br-fu-1"]');
		const st = card && card.querySelector('.fu-status.is-ok');
		return !!st && st.textContent.includes("Launched follow-up");
	})()`)

	// Wait briefly for detached mock-claude script to write its output file.
	deadline := time.Now().Add(5 * time.Second)
	var gotClaude string
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(claudeOut); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			gotClaude = strings.TrimSpace(string(b))
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(gotClaude, "--resume conv-claude-br-1") || !strings.Contains(gotClaude, "Verify composite index selectivity") {
		t.Fatalf("expected mock-claude launch with --resume conv-claude-br-1 and prompt, got %q", gotClaude)
	}

	// 3. Launch escape-hatch ?prompt= prefill and Copy prompt button (with MCP context, plain prompt, and empty disabled state)!
	tourCDPCall(t, wsConn, "Page.navigate", map[string]any{"url": ts.URL + "/app/launch?session=" + claudeSess + "&prompt=Prefilled%20from%20followup"})
	waitTourJS(t, wsConn, `(() => {
		const ta = document.getElementById("launch-prompt");
		const cp = document.getElementById("launch-copy-prompt");
		const tray = document.getElementById("launch-selected-tray");
		return !!ta && ta.value === "Prefilled from followup" && !!cp && !cp.disabled && !!tray && tray.textContent.includes("claude-code-br-fu-1");
	})()`)
	evalTourJS(t, wsConn, `(() => {
		window.__copiedTexts = [];
		Object.defineProperty(navigator, "clipboard", {
			configurable: true,
			value: { writeText: (t) => { window.__copiedTexts.push(String(t)); return Promise.resolve(); } }
		});
		document.getElementById("launch-copy-prompt").click();
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `(() => {
		const t = Array.isArray(window.__copiedTexts) ? window.__copiedTexts[0] : "";
		const fb = document.getElementById("launch-feedback");
		return t.includes("claude-code-br-fu-1") && t.includes("get_run_summary(session_id=") && t.includes("User task:\nPrefilled from followup") && !!fb && fb.textContent.includes("MCP context");
	})()`)

	// Clearing context switches Copy prompt to plain prompt; clearing prompt disables Copy prompt.
	evalTourJS(t, wsConn, `(() => {
		document.getElementById("launch-clear-ctx").click();
		document.getElementById("launch-copy-prompt").click();
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `Array.isArray(window.__copiedTexts) && window.__copiedTexts.length === 2 && window.__copiedTexts[1] === "Prefilled from followup"`)

	evalTourJS(t, wsConn, `(() => {
		const ta = document.getElementById("launch-prompt");
		ta.value = "";
		ta.dispatchEvent(new Event("input", { bubbles: true }));
		return "ok";
	})()`)
	waitTourJS(t, wsConn, `document.getElementById("launch-copy-prompt").disabled === true`)
}
