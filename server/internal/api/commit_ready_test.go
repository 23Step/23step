package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestCloudCommitReadyEndToEndSupersededAutoLaunchAndAgentsTab(t *testing.T) {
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
	aliceKey, _, err := srv.accounts.CreateKey(ctx, aliceP, "alice-daemon", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}

	postBearer := func(token, path string, payload any) *http.Response {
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
		return resp
	}
	getPage := func(path, email string) string {
		t.Helper()
		resp := sessionReq(t, http.MethodGet, ts.URL+path, "", email)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s (as %q) status=%d body=%s", path, email, resp.StatusCode, body)
		}
		return body
	}

	// 1. Seed a finalized run by Alice with [commit-ready: branch=feat/cloud-pr] via /runs/reconcile.
	sessID := "claude-agent-cloud-cr-1"
	rec1 := postBearer(aliceKey, "/runs/reconcile", contract.ReconcileRequest{
		Hostname: "alice-linux",
		Sessions: []contract.ReconcileSession{{
			Harness:           "claude-code",
			SessionID:         sessID,
			ConversationID:    "cloud-cr-1",
			SessionTitle:      "Cloud commit ready feature",
			GitBranch:         "feat/cloud-pr",
			Workspace:         "/home/alice/repo",
			Hostname:          "alice-linux",
			CreateMissingRuns: true,
			Runs: []contract.ReconcileRun{{
				Prompt:          "Add commit ready actions",
				Model:           "claude-sonnet-4-6",
				CreateIfMissing: true,
				Finalized:       true,
				Steps: []contract.ReconcileStep{{
					Key:    "ev-cloud-cr-1",
					Kind:   "assistant_response",
					Ts:     time.Now().UTC().Format(time.RFC3339Nano),
					Model:  "claude-sonnet-4-6",
					Status: "ok",
					Text:   "Clean commit created and tests pass. [commit-ready: branch=feat/cloud-pr]",
				}},
			}},
		}},
	})
	if body := readBody(t, rec1); rec1.StatusCode != http.StatusOK {
		t.Fatalf("reconcile run1 status=%d body=%s", rec1.StatusCode, body)
	}
	runs1, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, sessID)
	if err != nil || len(runs1) == 0 {
		t.Fatalf("seeded run1 missing: err=%v len=%d", err, len(runs1))
	}
	run1ID := runs1[0].ID

	var share1 contract.ShareResponse
	if err := decodeJSON(t, postBearer(aliceKey, "/runs/"+run1ID+"/share", map[string]any{
		"visibility": contract.VisPublic,
	}), &share1); err != nil {
		t.Fatalf("share run1: %v", err)
	}
	if updated, err := srv.accounts.SetSessionAccess(ctx, aliceP, sessID, contract.VisPublic, contract.DiscHidden, true, true); err != nil {
		t.Fatalf("SetSessionAccess public: %v", err)
	} else if err := srv.syncUpdatedSessionShares(ctx, aliceP, updated, true); err != nil {
		t.Fatalf("syncUpdatedSessionShares: %v", err)
	}

	// 2. Owner sees Commit Ready dropdown on sessions, session detail, runs (cards + list), replay, and live snapshot.
	for _, page := range []string{
		"/app/sessions?view=mine",
		"/app/sessions/" + sessID,
		"/app/runs",
		"/app/runs?layout=list",
		"/s/" + share1.ShareID,
	} {
		html := getPage(page, testOwner)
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
				t.Errorf("owner GET %s missing %q", page, want)
			}
		}
	}

	// Non-owner and public viewer must NOT see Commit Ready dropdown on replay or shared session.
	for _, viewer := range []string{testMember, ""} {
		replayHTML := getPage("/s/"+share1.ShareID, viewer)
		if strings.Contains(replayHTML, `data-commit-ready-menu`) {
			t.Errorf("viewer=%q unexpectedly saw Commit Ready menu on replay", viewer)
		}
	}

	snapResp := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	snapBody := readBody(t, snapResp)
	if snapResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/live/snapshot status=%d body=%s", snapResp.StatusCode, snapBody)
	}
	var snap livePayload
	if err := json.Unmarshal([]byte(snapBody), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	foundReady := false
	for _, ag := range snap.Agents {
		if ag.RunID == run1ID && ag.CommitReady && ag.CommitBranch == "feat/cloud-pr" && ag.CommitActions != nil && ag.CommitActions.Ready && len(ag.CommitActions.Options) == 3 {
			foundReady = true
		}
	}
	if !foundReady {
		t.Fatalf("expected commit_ready agent for run1 in live snapshot, got %+v", snap.Agents)
	}

	// 3. Auto-launch POST /app/launch with preset + auto_resolve_target resolves Alice's host & harness and queues job.
	launchResp := postBearer(aliceKey, "/app/launch", contract.CreateSessionLaunchRequest{
		Preset:            contract.CommitActionPushAndMerge,
		Branch:            "feat/cloud-pr",
		ContextSessions:   []string{sessID},
		AutoResolveTarget: true,
	})
	launchBody := readBody(t, launchResp)
	if launchResp.StatusCode != http.StatusCreated && launchResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/launch status=%d body=%s", launchResp.StatusCode, launchBody)
	}
	var launchOut struct {
		Job tenant.SessionLaunchJob `json:"launch"`
	}
	if err := json.Unmarshal([]byte(launchBody), &launchOut); err != nil {
		t.Fatalf("decode launch job: %v (%s)", err, launchBody)
	}
	if launchOut.Job.ID == "" || launchOut.Job.Harness != "claude" || launchOut.Job.Hostname != "alice-linux" || !strings.Contains(launchOut.Job.Prompt, "merge") || !strings.Contains(launchOut.Job.Prompt, "feat/cloud-pr") {
		t.Fatalf("unexpected auto-launched cloud job: %+v", launchOut.Job)
	}

	// 4. Newer foreground run in the same session hides Commit Ready on BOTH session and earlier run.
	time.Sleep(15 * time.Millisecond)
	var run2Resp contract.CreateRunResponse
	if err := decodeJSON(t, postBearer(aliceKey, "/runs", map[string]any{
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"hostname": "alice-linux", "workspace": "/home/alice/repo",
		"harness": "claude-code", "session_id": sessID,
		"conversation_id": "cloud-cr-1", "session_title": "Cloud commit ready feature",
		"git_branch": "feat/cloud-pr", "prompt": "Follow-up docs note",
	}), &run2Resp); err != nil {
		t.Fatalf("create run2: %v", err)
	}
	rec2 := postBearer(aliceKey, "/runs/reconcile", contract.ReconcileRequest{
		Hostname: "alice-linux",
		Sessions: []contract.ReconcileSession{{
			Harness:        "claude-code",
			SessionID:      sessID,
			ConversationID: "cloud-cr-1",
			SessionTitle:   "Cloud commit ready feature",
			GitBranch:      "feat/cloud-pr",
			Workspace:      "/home/alice/repo",
			Hostname:       "alice-linux",
			Runs: []contract.ReconcileRun{{
				RunID:     run2Resp.RunID,
				Prompt:    "Follow-up docs note",
				Model:     "claude-sonnet-4-6",
				Finalized: false,
				Steps: []contract.ReconcileStep{{
					Key:    "ev-cloud-cr-2",
					Kind:   "assistant_response",
					Ts:     time.Now().UTC().Format(time.RFC3339Nano),
					Model:  "claude-sonnet-4-6",
					Status: "ok",
					Text:   "Reviewed notes, no new commit.",
				}},
			}},
		}},
	})
	if body := readBody(t, rec2); rec2.StatusCode != http.StatusOK {
		t.Fatalf("reconcile run2 status=%d body=%s", rec2.StatusCode, body)
	}

	for _, phase := range []string{"while_run2_running", "after_run2_finalized"} {
		if phase == "after_run2_finalized" {
			f2 := postBearer(aliceKey, "/runs/"+run2Resp.RunID+"/finalize", map[string]any{"outcome": "completed"})
			if body := readBody(t, f2); f2.StatusCode != http.StatusOK {
				t.Fatalf("finalize run2 status=%d body=%s", f2.StatusCode, body)
			}
		}
		for _, page := range []string{
			"/app/sessions?view=mine",
			"/app/sessions/" + sessID,
			"/app/runs",
			"/app/runs?layout=list",
			"/s/" + share1.ShareID,
		} {
			html := getPage(page, testOwner)
			if strings.Contains(html, `data-commit-ready-menu`) {
				t.Errorf("%s: owner GET %s unexpectedly rendered Commit Ready menu after superseded run", phase, page)
			}
		}
		sr := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
		sb := readBody(t, sr)
		var snapAfter livePayload
		if err := json.Unmarshal([]byte(sb), &snapAfter); err != nil {
			t.Fatalf("%s: decode snapshot: %v", phase, err)
		}
		for _, ag := range snapAfter.Agents {
			if ag.CommitReady || ag.CommitActions != nil {
				t.Errorf("%s: live agent %s unexpectedly kept CommitReady after superseded run", phase, ag.RunID)
			}
		}
	}

	// 5. Settings Agents tab renders all 4 controls inside #overlay-panel-agents and persists commitReady + autoLaunchCommitActions.
	settingsHTML := getPage("/app/settings", testOwner)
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

	prefReq := sessionReq(t, http.MethodPost, ts.URL+"/app/live/preferences", `{"commit_ready":true,"auto_launch_commit_actions":true}`, testOwner)
	prefBody := readBody(t, prefReq)
	if prefReq.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status=%d body=%s", prefReq.StatusCode, prefBody)
	}
	snapResp2 := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	snapBody2 := readBody(t, snapResp2)
	var snap2 livePayload
	if err := json.Unmarshal([]byte(snapBody2), &snap2); err != nil {
		t.Fatalf("decode snapshot 2: %v", err)
	}
	if snap2.CommitReady == nil || !*snap2.CommitReady {
		t.Fatalf("expected cloud snapshot commit_ready=true, got %v", snap2.CommitReady)
	}
	if snap2.AutoLaunchCommitActions == nil || !*snap2.AutoLaunchCommitActions {
		t.Fatalf("expected cloud snapshot auto_launch_commit_actions=true, got %v", snap2.AutoLaunchCommitActions)
	}
}
