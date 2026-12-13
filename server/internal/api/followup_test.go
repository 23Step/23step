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

func TestCloudFollowUpSidecarOnlyForOwnedAntigravityAppAndModeClaimIsolation(t *testing.T) {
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
	bobP, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	bobKey, _, err := srv.accounts.CreateKey(ctx, bobP, "bob-daemon", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeLaunch})
	if err != nil {
		t.Fatal(err)
	}

	postBearer := func(token, path string, payload any) (*http.Response, string) {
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
		return resp, readBody(t, resp)
	}

	// 1. Seed three finalized runs for Alice: antigravity-app, claude-code, antigravity-ide.
	agySess := "agy-app-cloud-fu-1"
	claudeSess := "claude-cloud-fu-1"
	ideSess := "agy-ide-cloud-fu-1"
	recResp, recBody := postBearer(aliceKey, "/runs/reconcile", contract.ReconcileRequest{
		Hostname: "alice-mac",
		Sessions: []contract.ReconcileSession{
			{
				Harness:           "antigravity-app",
				SessionID:         agySess,
				ConversationID:    "conv-agy-cloud-1",
				SessionTitle:      "Antigravity App UI work",
				Workspace:         "/Users/alice/app-repo",
				Hostname:          "alice-mac",
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt:          "Build follow-up widget",
					CreateIfMissing: true,
					Finalized:       true,
					Steps: []contract.ReconcileStep{{
						Key:    "ev-agy-1",
						Kind:   "assistant_response",
						Ts:     time.Now().UTC().Format(time.RFC3339Nano),
						Status: "ok",
						Text:   "Widget built.",
					}},
				}},
			},
			{
				Harness:           "claude-code",
				SessionID:         claudeSess,
				ConversationID:    "conv-claude-cloud-1",
				SessionTitle:      "Claude Code backend work",
				Workspace:         "/Users/alice/api-repo",
				Hostname:          "alice-mac",
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt:          "Optimize queries",
					CreateIfMissing: true,
					Finalized:       true,
					Steps: []contract.ReconcileStep{{
						Key:    "ev-claude-1",
						Kind:   "assistant_response",
						Ts:     time.Now().UTC().Format(time.RFC3339Nano),
						Status: "ok",
						Text:   "Queries optimized.",
					}},
				}},
			},
			{
				Harness:           "antigravity-ide",
				SessionID:         ideSess,
				ConversationID:    "conv-ide-cloud-1",
				SessionTitle:      "Antigravity IDE session",
				Workspace:         "/Users/alice/ide-repo",
				Hostname:          "alice-mac",
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{{
					Prompt:          "Inspect IDE plugin",
					CreateIfMissing: true,
					Finalized:       true,
					Steps: []contract.ReconcileStep{{
						Key:    "ev-ide-1",
						Kind:   "assistant_response",
						Ts:     time.Now().UTC().Format(time.RFC3339Nano),
						Status: "ok",
						Text:   "Plugin checked.",
					}},
				}},
			},
		},
	})
	if recResp.StatusCode != http.StatusOK {
		t.Fatalf("reconcile status=%d body=%s", recResp.StatusCode, recBody)
	}

	agyRuns, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, agySess)
	if err != nil || len(agyRuns) == 0 {
		t.Fatalf("missing agy run: %v", err)
	}
	claudeRuns, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, claudeSess)
	if err != nil || len(claudeRuns) == 0 {
		t.Fatalf("missing claude run: %v", err)
	}
	ideRuns, err := srv.accounts.AllSessionRunsForOrg(ctx, aliceP.OrgID, ideSess)
	if err != nil || len(ideRuns) == 0 {
		t.Fatalf("missing ide run: %v", err)
	}

	// Share the Antigravity App run as public so both teammate Bob and anonymous viewer can access /s/<shareID>.
	shareResp, shareBody := postBearer(aliceKey, "/runs/"+agyRuns[0].ID+"/share", map[string]any{
		"visibility": contract.VisPublic,
	})
	if shareResp.StatusCode != http.StatusOK && shareResp.StatusCode != http.StatusCreated {
		t.Fatalf("share agy run status=%d body=%s", shareResp.StatusCode, shareBody)
	}
	var agyShare contract.ShareResponse
	if err := json.Unmarshal([]byte(shareBody), &agyShare); err != nil {
		t.Fatalf("decode share: %v", err)
	}
	if updated, err := srv.accounts.SetSessionAccess(ctx, aliceP, agySess, contract.VisPublic, contract.DiscHidden, true, true); err != nil {
		t.Fatalf("SetSessionAccess: %v", err)
	} else if err := srv.syncUpdatedSessionShares(ctx, aliceP, updated, true); err != nil {
		t.Fatalf("syncUpdatedSessionShares: %v", err)
	}

	// 2a. Before Alice's sidecar connects (and with no CLI daemon online), POST /app/launch with
	// prefer_sidecar=true returns 409 Conflict instead of silently queueing a stuck pending sidecar job,
	// and live snapshot shows Antigravity sidecar offline + install command.
	lOffResp, lOffBody := postBearer(aliceKey, "/app/launch", contract.CreateSessionLaunchRequest{
		Prompt:            "Should fail fast while sidecar offline",
		ContextSessions:   []string{agySess},
		AutoResolveTarget: true,
		PreferSidecar:     true,
	})
	if lOffResp.StatusCode != http.StatusConflict || !strings.Contains(lOffBody, "23step sidecar install") {
		t.Fatalf("expected 409 with sidecar install hint when offline, got status=%d body=%s", lOffResp.StatusCode, lOffBody)
	}
	snapOffResp := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	snapOffBody := readBody(t, snapOffResp)
	var snapOff livePayload
	if err := json.Unmarshal([]byte(snapOffBody), &snapOff); err != nil {
		t.Fatalf("decode offline snapshot: %v", err)
	}
	for _, ag := range snapOff.Agents {
		if ag.RunID == agyRuns[0].ID {
			if ag.FollowUp == nil || ag.FollowUp.SidecarOnline || ag.FollowUp.Badge != "Antigravity sidecar offline" {
				t.Fatalf("expected offline sidecar badge before heartbeat, got %+v", ag.FollowUp)
			}
		}
	}

	// Register Alice's Antigravity sidecar heartbeat (must mark SidecarOnline=true WITHOUT marking DaemonOnline=true).
	hbResp, hbBody := postBearer(aliceKey, "/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname:   "alice-mac",
		CLIVersion: "test-sidecar",
		Limit:      4,
		Modes:      []string{contract.LaunchModeSidecar},
	})
	if hbResp.StatusCode != http.StatusOK {
		t.Fatalf("sidecar heartbeat status=%d body=%s", hbResp.StatusCode, hbBody)
	}
	hostsAfterSC, err := srv.accounts.ListUserHostsWithHarnesses(ctx, aliceP, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hostsAfterSC {
		if h.HostKey == "alice-mac" {
			if !h.SidecarOnline || h.DaemonOnline {
				t.Fatalf("expected sidecar_online=true and daemon_online=false after sidecar-only claim, got %+v", h)
			}
		}
	}

	// 2b. Verify Live Snapshot follow-up transport routing for Alice now that sidecar is online.
	snapResp := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	snapBody := readBody(t, snapResp)
	if snapResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/live/snapshot status=%d body=%s", snapResp.StatusCode, snapBody)
	}
	var snap livePayload
	if err := json.Unmarshal([]byte(snapBody), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	byRun := map[string]*contract.FollowUpAction{}
	for _, ag := range snap.Agents {
		byRun[ag.RunID] = ag.FollowUp
	}
	if fu := byRun[agyRuns[0].ID]; fu == nil || !fu.Available || fu.Transport != contract.FollowUpTransportSidecar || !fu.NativeResume || !fu.SidecarOnline || fu.Badge != "Sends to Antigravity App" {
		t.Fatalf("expected online sidecar followup for owned antigravity-app, got %+v", fu)
	}
	if fu := byRun[claudeRuns[0].ID]; fu == nil || !fu.Available || fu.Transport != contract.FollowUpTransportLaunch || !fu.NativeResume {
		t.Fatalf("expected launch/resume followup for owned claude-code, got %+v", fu)
	}
	if fu := byRun[ideRuns[0].ID]; fu == nil || !fu.Available || fu.Transport != contract.FollowUpTransportLaunch || fu.NativeResume {
		t.Fatalf("expected launch/mcp_context followup for antigravity-ide (NOT sidecar), got %+v", fu)
	}

	// 3. Verify Replay UI visibility & privacy across Alice (owner), Bob (teammate), and anonymous viewer.
	extractDocFollowUp := func(email string) *contract.FollowUpAction {
		t.Helper()
		resp := sessionReq(t, http.MethodGet, ts.URL+"/s/"+agyShare.ShareID, "", email)
		html := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /s/%s (as %q) status=%d body=%s", agyShare.ShareID, email, resp.StatusCode, html)
		}
		startMarker := `<script id="step-data" type="application/json">`
		i := strings.Index(html, startMarker)
		if i < 0 {
			t.Fatalf("missing step-data script for viewer=%q", email)
		}
		rest := html[i+len(startMarker):]
		j := strings.Index(rest, `</script>`)
		if j < 0 {
			t.Fatalf("unterminated step-data script for viewer=%q", email)
		}
		var doc contract.StepDocument
		if err := json.Unmarshal([]byte(rest[:j]), &doc); err != nil {
			t.Fatalf("decode step-data for viewer=%q: %v", email, err)
		}
		return doc.FollowUp
	}

	aliceDocFu := extractDocFollowUp(testOwner)
	if aliceDocFu == nil || !aliceDocFu.Available || aliceDocFu.Transport != contract.FollowUpTransportSidecar {
		t.Fatalf("owner replay should offer sidecar followup for antigravity-app, got %+v", aliceDocFu)
	}

	bobDocFu := extractDocFollowUp(testMember)
	if bobDocFu == nil || !bobDocFu.Available || bobDocFu.Transport != contract.FollowUpTransportLaunch || bobDocFu.NativeResume {
		t.Fatalf("teammate replay must use launch/mcp_context (never sidecar), got %+v", bobDocFu)
	}
	if bobDocFu.Hostname != "" || bobDocFu.Workspace != "" {
		t.Fatalf("teammate followup leaked owner host/workspace: %+v", bobDocFu)
	}

	if anonDocFu := extractDocFollowUp(""); anonDocFu != nil {
		t.Fatalf("anonymous viewer must not receive followup metadata, got %+v", anonDocFu)
	}

	// 4. POST /app/launch with prefer_sidecar=true for Alice's antigravity-app queues a sidecar job.
	l1Resp, l1Body := postBearer(aliceKey, "/app/launch", contract.CreateSessionLaunchRequest{
		Prompt:            "Add keyboard shortcut hints",
		ContextSessions:   []string{agySess},
		AutoResolveTarget: true,
		PreferSidecar:     true,
	})
	if l1Resp.StatusCode != http.StatusCreated && l1Resp.StatusCode != http.StatusOK {
		t.Fatalf("alice sidecar launch status=%d body=%s", l1Resp.StatusCode, l1Body)
	}
	var l1Out struct {
		Launch tenant.SessionLaunchJob `json:"launch"`
	}
	if err := json.Unmarshal([]byte(l1Body), &l1Out); err != nil {
		t.Fatalf("decode l1: %v (%s)", err, l1Body)
	}
	if l1Out.Launch.Mode != contract.LaunchModeSidecar || l1Out.Launch.Harness != "antigravity-app" || l1Out.Launch.ResumeConversationID != "conv-agy-cloud-1" {
		t.Fatalf("unexpected alice sidecar job: %+v", l1Out.Launch)
	}

	// 5. Mode isolation on /sessions/launches/claim: default daemon gets 0, sidecar gets 1.
	cDefResp, cDefBody := postBearer(aliceKey, "/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname: "alice-mac",
		Limit:    5,
	})
	if cDefResp.StatusCode != http.StatusOK {
		t.Fatalf("default claim status=%d body=%s", cDefResp.StatusCode, cDefBody)
	}
	var cDef contract.ClaimSessionLaunchesResponse
	_ = json.Unmarshal([]byte(cDefBody), &cDef)
	if len(cDef.Launches) != 0 {
		t.Fatalf("default daemon claim must NOT claim sidecar jobs, got %+v", cDef.Launches)
	}

	cSideResp, cSideBody := postBearer(aliceKey, "/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname: "alice-mac",
		Limit:    5,
		Modes:    []string{contract.LaunchModeSidecar},
	})
	if cSideResp.StatusCode != http.StatusOK {
		t.Fatalf("sidecar claim status=%d body=%s", cSideResp.StatusCode, cSideBody)
	}
	var cSide contract.ClaimSessionLaunchesResponse
	_ = json.Unmarshal([]byte(cSideBody), &cSide)
	if len(cSide.Launches) != 1 || cSide.Launches[0].ID != l1Out.Launch.ID {
		t.Fatalf("sidecar claim expected job %s, got %+v", l1Out.Launch.ID, cSide.Launches)
	}

	// 6. POST /app/launch with prefer_sidecar=true on claude-code still creates mode=resume & is claimed ONLY by default daemon.
	l2Resp, l2Body := postBearer(aliceKey, "/app/launch", contract.CreateSessionLaunchRequest{
		Prompt:            "Verify indexes on Postgres",
		ContextSessions:   []string{claudeSess},
		AutoResolveTarget: true,
		PreferSidecar:     true,
	})
	if l2Resp.StatusCode != http.StatusCreated && l2Resp.StatusCode != http.StatusOK {
		t.Fatalf("alice claude launch status=%d body=%s", l2Resp.StatusCode, l2Body)
	}
	var l2Out struct {
		Launch tenant.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal([]byte(l2Body), &l2Out)
	if l2Out.Launch.Mode != contract.LaunchModeResume || l2Out.Launch.Harness != "claude" {
		t.Fatalf("expected claude resume job, got %+v", l2Out.Launch)
	}

	cSide2Resp, cSide2Body := postBearer(aliceKey, "/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname: "alice-mac",
		Limit:    5,
		Modes:    []string{contract.LaunchModeSidecar},
	})
	if cSide2Resp.StatusCode != http.StatusOK {
		t.Fatalf("sidecar claim 2 status=%d body=%s", cSide2Resp.StatusCode, cSide2Body)
	}
	var cSide2 contract.ClaimSessionLaunchesResponse
	_ = json.Unmarshal([]byte(cSide2Body), &cSide2)
	if len(cSide2.Launches) != 0 {
		t.Fatalf("sidecar claim must NOT claim claude resume job, got %+v", cSide2.Launches)
	}

	cDef2Resp, cDef2Body := postBearer(aliceKey, "/sessions/launches/claim", contract.ClaimSessionLaunchesRequest{
		Hostname: "alice-mac",
		Limit:    5,
	})
	if cDef2Resp.StatusCode != http.StatusOK {
		t.Fatalf("default claim 2 status=%d body=%s", cDef2Resp.StatusCode, cDef2Body)
	}
	var cDef2 contract.ClaimSessionLaunchesResponse
	_ = json.Unmarshal([]byte(cDef2Body), &cDef2)
	if len(cDef2.Launches) != 1 || cDef2.Launches[0].ID != l2Out.Launch.ID {
		t.Fatalf("default claim expected claude resume job %s, got %+v", l2Out.Launch.ID, cDef2.Launches)
	}

	// 7. Bob launching with prefer_sidecar=true against Alice's shared Antigravity App session MUST NOT produce a sidecar job.
	// First register bob-mac as one of Bob's own hosts.
	bobSeedResp, bobSeedBody := postBearer(bobKey, "/runs/reconcile", contract.ReconcileRequest{
		Hostname: "bob-mac",
		Sessions: []contract.ReconcileSession{{
			Harness:           "claude-code",
			SessionID:         "bob-own-sess-1",
			ConversationID:    "bob-conv-1",
			Workspace:         "/Users/bob/repo",
			Hostname:          "bob-mac",
			CreateMissingRuns: true,
			Runs: []contract.ReconcileRun{{
				Prompt:          "Seed bob host",
				CreateIfMissing: true,
				Finalized:       true,
			}},
		}},
	})
	if bobSeedResp.StatusCode != http.StatusOK {
		t.Fatalf("bob seed status=%d body=%s", bobSeedResp.StatusCode, bobSeedBody)
	}
	lBobResp, lBobBody := postBearer(bobKey, "/app/launch", contract.CreateSessionLaunchRequest{
		Hostname:        "bob-mac",
		Harness:         "claude",
		Prompt:          "Continue Alice's widget work on my machine",
		ContextSessions: []string{agySess},
		PreferSidecar:   true,
	})
	if lBobResp.StatusCode != http.StatusCreated && lBobResp.StatusCode != http.StatusOK {
		t.Fatalf("bob launch status=%d body=%s", lBobResp.StatusCode, lBobBody)
	}
	var lBobOut struct {
		Launch tenant.SessionLaunchJob `json:"launch"`
	}
	_ = json.Unmarshal([]byte(lBobBody), &lBobOut)
	if lBobOut.Launch.Mode != contract.LaunchModeMCPContext || lBobOut.Launch.Harness != "claude" {
		t.Fatalf("teammate launch on shared antigravity-app session must use mcp_context (never sidecar), got %+v", lBobOut.Launch)
	}
}
