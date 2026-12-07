package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func seedDashboardOrg(t *testing.T) (*Server, *httptest.Server, string, string) {
	t.Helper()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "team", "active", "cus_dash", "sub_dash"); err != nil {
		t.Fatal(err)
	}

	// Add alice, bob, and charlie to the org.
	for _, em := range []string{"alice@example.com", "bob@example.com", "charlie@example.com"} {
		if err := srv.accounts.AddOrgMember(ctx, ownerP, em); err != nil {
			t.Fatal(err)
		}
	}

	// Create two teams: Platform (owner + alice) and Product (alice + bob).
	// Alice belongs to BOTH teams to verify org-level deduplication; Charlie is unassigned.
	platformTeam, err := srv.accounts.CreateTeam(ctx, ownerP, "Platform")
	if err != nil {
		t.Fatal(err)
	}
	productTeam, err := srv.accounts.CreateTeam(ctx, ownerP, "Product")
	if err != nil {
		t.Fatal(err)
	}
	for _, add := range []struct{ tid, email string }{
		{platformTeam.ID, testOwner},
		{platformTeam.ID, "alice@example.com"},
		{productTeam.ID, "alice@example.com"},
		{productTeam.ID, "bob@example.com"},
	} {
		if err := srv.accounts.AddTeamMember(ctx, ownerP, add.tid, add.email); err != nil {
			t.Fatal(err)
		}
	}

	infraSquad, err := srv.accounts.CreateSquad(ctx, ownerP, platformTeam.ID, "Infra")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{testOwner, "alice@example.com"} {
		if err := srv.accounts.AddSquadMember(ctx, ownerP, infraSquad.ID, em); err != nil {
			t.Fatal(err)
		}
	}
	growthSquad, err := srv.accounts.CreateSquad(ctx, ownerP, productTeam.ID, "Growth")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddSquadMember(ctx, ownerP, growthSquad.ID, "bob@example.com"); err != nil {
		t.Fatal(err)
	}

	aliceP, err := srv.accounts.PrincipalForEmail(ctx, "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	bobP, err := srv.accounts.PrincipalForEmail(ctx, "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	charlieP, err := srv.accounts.PrincipalForEmail(ctx, "charlie@example.com")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()

	// 1a. Owner foreground run (org-discoverable, finalized, 45s duration, 20,000 tokens, claude-sonnet-4-5, session sess-owner).
	t1Start := now.Add(-3 * time.Hour)
	t1End := t1Start.Add(45 * time.Second)
	runOwner := "run_dash_owner_01"
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: runOwner, RunName: "Implement org usage dashboard", ScreenW: 1440, ScreenH: 900, Scale: 2,
		CreatedAt: t1Start.Format(time.RFC3339Nano), Source: "daemon", OrgID: ownerP.OrgID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: runOwner, OwnerEmail: testOwner, Name: "Implement org usage dashboard",
		Source: "daemon", Visibility: "org", CreatedAt: t1Start.Format(time.RFC3339Nano),
		SessionID: "sess-owner", SessionTitle: "Usage dashboard & session analytics",
		GitRepo: "23Step/23Step.com", GitBranch: "feat/dashboard-sessions",
		Prompt: "Build the usage dashboard tab",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.SetStepAccess(ctx, ownerP, runOwner, "org", "org", true, true); err != nil {
		t.Fatal(err)
	}
	srv.attachShare(ctx, ownerP, runOwner, testOwner, "org")
	if err := srv.accounts.MarkFinal(ctx, ownerP, runOwner); err != nil {
		t.Fatal(err)
	}
	manOwner, _ := json.Marshal(contract.Manifest{
		RunID: runOwner, CreatedAt: t1Start.Format(time.RFC3339Nano),
		Finalized: true, FinalizedAt: t1End.Format(time.RFC3339Nano), Outcome: "completed",
	})
	if err := srv.store.PutManifest(ctx, runOwner, manOwner); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.IndexFrame(ctx, ownerP, runOwner, 1, "Google Chrome", "http://127.0.0.1:8080/app/dashboard", "Dashboard", "", "", "main"); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.IndexFrame(ctx, ownerP, runOwner, 2, "Google Chrome", "http://127.0.0.1:8080/app/runs", "Runs", "", "", "main"); err != nil {
		t.Fatal(err)
	}
	zero := 0
	cmdDur := 1200
	if _, err := srv.accounts.RecordCommand(ctx, ownerP, tenant.CommandInput{
		RunID: runOwner, Command: "go test ./...", StartedAt: t1Start.Add(10 * time.Second).Format(time.RFC3339Nano),
		DurationMS: &cmdDur, ExitCode: &zero,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{
		{
			ID: "ev_dash_o1", RunID: runOwner, Kind: "user_prompt",
			Ts: t1Start.Format(time.RFC3339Nano), TsUnix: t1Start.UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Text: "Build the usage dashboard tab",
		},
		{
			ID: "ev_dash_o2", RunID: runOwner, Kind: "thought",
			Ts: t1Start.Add(5 * time.Second).Format(time.RFC3339Nano), TsUnix: t1Start.Add(5 * time.Second).UnixNano(),
			DurationMS: 4000, Harness: "claude-code", Model: "claude-sonnet-4-5",
			InputTokens: 3000, CacheReadTokens: 13000, OutputTokens: 4000, TotalTokens: 20000,
		},
		{
			ID: "ev_dash_o3", RunID: runOwner, Kind: "tool_call",
			Ts: t1Start.Add(12 * time.Second).Format(time.RFC3339Nano), TsUnix: t1Start.Add(12 * time.Second).UnixNano(),
			DurationMS: 450, ToolName: "Edit", Harness: "claude-code", Status: "ok",
		},
		{
			ID: "ev_dash_o4", RunID: runOwner, Kind: "tool_call",
			Ts: t1Start.Add(20 * time.Second).Format(time.RFC3339Nano), TsUnix: t1Start.Add(20 * time.Second).UnixNano(),
			DurationMS: 1200, ToolName: "Bash", Harness: "claude-code", Status: "ok",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1b. Owner subagent background run linked to runOwner via previous_run_id (10s duration, 5,000 tokens).
	// Must group into sess-owner (making sess-owner a 2-run session with subagents, 25,000 total tokens, 55s session duration).
	t1BgStart := t1Start.Add(15 * time.Second)
	t1BgEnd := t1BgStart.Add(10 * time.Second)
	runOwnerBg := "run_dash_owner_bg"
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: runOwnerBg, RunName: "Verify mobile layout", ScreenW: 390, ScreenH: 844, Scale: 2,
		CreatedAt: t1BgStart.Format(time.RFC3339Nano), Source: "otel", OrgID: ownerP.OrgID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: runOwnerBg, OwnerEmail: testOwner, Name: "Verify mobile layout",
		Source: "otel", Visibility: "org", CreatedAt: t1BgStart.Format(time.RFC3339Nano),
		PreviousRunID: runOwner, IsBackground: true, BackgroundKind: "subagent",
		AgentName: "browser-qa", AgentRole: "QA Verifier",
		GitRepo: "23Step/23Step.com", GitBranch: "feat/dashboard-sessions",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.SetStepAccess(ctx, ownerP, runOwnerBg, "org", "org", true, true); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.MarkFinal(ctx, ownerP, runOwnerBg); err != nil {
		t.Fatal(err)
	}
	manOwnerBg, _ := json.Marshal(contract.Manifest{
		RunID: runOwnerBg, CreatedAt: t1BgStart.Format(time.RFC3339Nano),
		Finalized: true, FinalizedAt: t1BgEnd.Format(time.RFC3339Nano), Outcome: "completed",
	})
	if err := srv.store.PutManifest(ctx, runOwnerBg, manOwnerBg); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{
		{
			ID: "ev_dash_obg1", RunID: runOwnerBg, Kind: "thought",
			Ts: t1BgStart.Format(time.RFC3339Nano), TsUnix: t1BgStart.UnixNano(),
			DurationMS: 10_000, Harness: "claude-code", Model: "claude-sonnet-4-5",
			InputTokens: 1000, CacheReadTokens: 3000, OutputTokens: 1000, TotalTokens: 5000,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Alice run (PRIVATE & HIDDEN — must count in aggregates, NEVER leak in owner's NotableSessions, NotableRuns, or Repos!).
	// Duration = 110s, Tokens = 15,000, Model = gpt-5, Harness = codex.
	t2Start := now.Add(-2 * time.Hour)
	t2End := t2Start.Add(120 * time.Second)
	runAlice := "run_dash_alice_01"
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: runAlice, RunName: "Private compensation formula", ScreenW: 1280, ScreenH: 800, Scale: 1,
		CreatedAt: t2Start.Format(time.RFC3339Nano), Source: "otel", OrgID: aliceP.OrgID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, aliceP, tenant.RunMeta{
		ID: runAlice, OwnerEmail: aliceP.Email, Name: "Private compensation formula",
		Source: "otel", Visibility: "private", CreatedAt: t2Start.Format(time.RFC3339Nano),
		SessionID: "sess-alice", SessionTitle: "Confidential Q4 compensation session",
		GitRepo: "acme/secret-comp-plan", GitBranch: "main",
		Prompt: "Confidential Q4 numbers",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.MarkFinal(ctx, aliceP, runAlice); err != nil {
		t.Fatal(err)
	}
	manAlice, _ := json.Marshal(contract.Manifest{
		RunID: runAlice, CreatedAt: t2Start.Format(time.RFC3339Nano),
		Finalized: true, FinalizedAt: t2End.Format(time.RFC3339Nano), Outcome: "completed",
	})
	if err := srv.store.PutManifest(ctx, runAlice, manAlice); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, aliceP, []tenant.TraceEvent{
		{
			ID: "ev_dash_a1", RunID: runAlice, Kind: "assistant_response",
			Ts: t2Start.Add(10 * time.Second).Format(time.RFC3339Nano), TsUnix: t2Start.Add(10 * time.Second).UnixNano(),
			DurationMS: 110_000, Harness: "codex", Model: "gpt-5",
			InputTokens: 10000, CacheReadTokens: 2000, OutputTokens: 3000, TotalTokens: 15000,
		},
		{
			ID: "ev_dash_a2", RunID: runAlice, Kind: "tool_call",
			Ts: t2Start.Add(30 * time.Second).Format(time.RFC3339Nano), TsUnix: t2Start.Add(30 * time.Second).UnixNano(),
			DurationMS: 800, ToolName: "Bash", Harness: "codex", Status: "error",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Bob run (running live, 8,000 tokens, gemini-2.5-pro).
	t3Start := now.Add(-30 * time.Second)
	runBob := "run_dash_bob_0001"
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: runBob, RunName: "Optimize checkout funnel", ScreenW: 1280, ScreenH: 720, Scale: 1,
		CreatedAt: t3Start.Format(time.RFC3339Nano), Source: "otel", OrgID: bobP.OrgID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, bobP, tenant.RunMeta{
		ID: runBob, OwnerEmail: bobP.Email, Name: "Optimize checkout funnel",
		Source: "otel", Visibility: "team", CreatedAt: t3Start.Format(time.RFC3339Nano),
		SessionID: "sess-bob", Prompt: "Optimize checkout funnel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, bobP, []tenant.TraceEvent{
		{
			ID: "ev_dash_b1", RunID: runBob, Kind: "thought",
			Ts: t3Start.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: t3Start.Add(2 * time.Second).UnixNano(),
			DurationMS: 3000, Harness: "gemini-cli", Model: "gemini-2.5-pro",
			InputTokens: 6000, OutputTokens: 2000, TotalTokens: 8000,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Charlie run (unassigned to any team, quota_exceeded outcome, 2,000 tokens).
	t4Start := now.Add(-26 * time.Hour)
	t4End := t4Start.Add(15 * time.Second)
	runCharlie := "run_dash_char_001"
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: runCharlie, RunName: "Batch backfill script", ScreenW: 1280, ScreenH: 720, Scale: 1,
		CreatedAt: t4Start.Format(time.RFC3339Nano), Source: "daemon", OrgID: charlieP.OrgID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, charlieP, tenant.RunMeta{
		ID: runCharlie, OwnerEmail: charlieP.Email, Name: "Batch backfill script",
		Source: "daemon", Visibility: "org", CreatedAt: t4Start.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.MarkFinal(ctx, charlieP, runCharlie); err != nil {
		t.Fatal(err)
	}
	manChar, _ := json.Marshal(contract.Manifest{
		RunID: runCharlie, CreatedAt: t4Start.Format(time.RFC3339Nano),
		Finalized: true, FinalizedAt: t4End.Format(time.RFC3339Nano), Outcome: "quota_exceeded",
	})
	if err := srv.store.PutManifest(ctx, runCharlie, manChar); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, charlieP, []tenant.TraceEvent{
		{
			ID: "ev_dash_c1", RunID: runCharlie, Kind: "assistant_response",
			Ts: t4Start.Add(1 * time.Second).Format(time.RFC3339Nano), TsUnix: t4Start.Add(1 * time.Second).UnixNano(),
			DurationMS: 2000, Harness: "claude-code", Model: "claude-sonnet-4-5",
			InputTokens: 1500, OutputTokens: 500, TotalTokens: 2000,
		},
	}); err != nil {
		t.Fatal(err)
	}

	return srv, ts, platformTeam.ID, productTeam.ID
}

func TestDashboardOrgTeamAndIndividualUsage(t *testing.T) {
	_, ts, platformID, productID := seedDashboardOrg(t)

	// 1. Unauthenticated requests get gate (HTML) or 401 (JSON).
	anonGate := sessionReq(t, http.MethodGet, ts.URL+"/app/dashboard", "", "")
	anonHTML := readBody(t, anonGate)
	if anonGate.StatusCode != http.StatusUnauthorized || !strings.Contains(anonHTML, "Sign in to see usage") {
		t.Fatalf("anon HTML gate = %d %s", anonGate.StatusCode, anonHTML)
	}
	anonJSONReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/dashboard?format=json", nil)
	anonJSONRes, err := http.DefaultClient.Do(anonJSONReq)
	if err != nil {
		t.Fatal(err)
	}
	readBody(t, anonJSONRes)
	if anonJSONRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon JSON = %d", anonJSONRes.StatusCode)
	}

	// 2. HTML page renders Smartlook, CSP, active Dashboard nav link, sessions/runs/steps terminology, and masks sensitive content.
	htmlRes := sessionReq(t, http.MethodGet, ts.URL+"/app/dashboard", "", testOwner)
	htmlBody := readBody(t, htmlRes)
	if htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("dashboard HTML %d: %s", htmlRes.StatusCode, htmlBody)
	}
	assertSmartlookPage(t, htmlBody, htmlRes.Header.Get("Content-Security-Policy"))
	if !strings.Contains(htmlBody, `href="/app/dashboard" aria-current="page"`) {
		t.Fatal("dashboard tab was not highlighted in primary nav")
	}
	if strings.Contains(withoutPageScripts(htmlBody), "<script") {
		t.Fatal("unexpected inline script left after withoutPageScripts")
	}
	if strings.Contains(strings.ToLower(htmlBody), "moment") {
		t.Fatal("dashboard HTML still contains legacy 'moment' terminology")
	}
	for _, wantText := range []string{
		"Runs Recorded",
		"Timeline Steps",
		"Highest-Usage Sessions",
		"Highest-Usage Runs",
		"Usage dashboard &amp; session analytics",
		"23Step/23Step.com@feat/dashboard-sessions",
	} {
		if !strings.Contains(htmlBody, wantText) {
			t.Fatalf("expected dashboard HTML to contain %q", wantText)
		}
	}
	for _, secret := range []string{"Private compensation formula", "Confidential Q4 compensation session", "secret-comp-plan"} {
		if strings.Contains(htmlBody, secret) {
			t.Fatalf("dashboard leaked another member's private data (%q) in HTML", secret)
		}
	}

	// 3. Verify Org, Session, Team, Squad, Unassigned, and Individual math via JSON.
	jsonRes := sessionReq(t, http.MethodGet, ts.URL+"/app/dashboard?format=json", "", testOwner)
	var doc DashboardDocument
	if jsonRes.StatusCode != http.StatusOK || decodeJSON(t, jsonRes, &doc) != nil {
		t.Fatalf("dashboard JSON decode failed: %d", jsonRes.StatusCode)
	}

	// Org total:
	// - 4 sessions (sess-owner [2 runs: fg + bg subagent], sess-alice [1 fg run], sess-bob [1 live fg run], run:run_dash_char_001 [1 daemon bg run]).
	// - 5 runs (3 foreground + 2 background [1 subagent + 1 daemon]), 50,000 tokens (owner 20k + bg 5k + alice 15k + bob 8k + charlie 2k).
	uOrg := doc.OrgComparison.Usage
	if uOrg.TotalSessions != 4 || uOrg.MultiRunSessions != 1 || uOrg.SubagentSessions != 1 {
		t.Fatalf("unexpected org session counts: total=%d multi=%d subagent=%d",
			uOrg.TotalSessions, uOrg.MultiRunSessions, uOrg.SubagentSessions)
	}
	if uOrg.CompletedSessions != 2 || uOrg.RunningSessions != 1 || uOrg.QuotaSessions != 1 {
		t.Fatalf("unexpected org session statuses: %+v", uOrg)
	}
	if uOrg.TotalRuns != 5 || uOrg.ForegroundRuns != 3 || uOrg.BackgroundRuns != 2 {
		t.Fatalf("expected 5 org runs (3 fg, 2 bg), got total=%d fg=%d bg=%d",
			uOrg.TotalRuns, uOrg.ForegroundRuns, uOrg.BackgroundRuns)
	}
	if uOrg.TotalTokens != 50_000 {
		t.Fatalf("expected 50,000 org tokens (deduplicated), got %d", uOrg.TotalTokens)
	}
	if uOrg.CompletedRuns != 3 || uOrg.RunningRuns != 1 || uOrg.QuotaRuns != 1 {
		t.Fatalf("unexpected org run outcome counts: %+v", uOrg)
	}
	// Timeline steps: owner fg (2 frames + 1 cmd + 4 traces = 7) + owner bg (1 trace) + alice (2 traces) + bob (1 trace) + charlie (1 trace) = 12 steps.
	if uOrg.StepsCount != 12 || uOrg.ScreenshotsCount != 2 || uOrg.CommandsCount != 1 || uOrg.ToolCallsCount != 3 {
		t.Fatalf("unexpected org step/capture/tool counts: steps=%d shots=%d cmds=%d tools=%d",
			uOrg.StepsCount, uOrg.ScreenshotsCount, uOrg.CommandsCount, uOrg.ToolCallsCount)
	}

	// Verify Platform team (owner [2 runs in 1 session] + alice [1 run in 1 session] = 2 sessions, 3 runs, 40,000 tokens).
	// Duration: owner fg 45s + owner bg 10s + alice 110s = 165s.
	teamByID := map[string]TeamUsageRow{}
	for _, tr := range doc.Teams {
		teamByID[tr.ID] = tr
	}
	plat := teamByID[platformID]
	if plat.Usage.TotalSessions != 2 || plat.Usage.TotalRuns != 3 || plat.Usage.TotalTokens != 40_000 || plat.Usage.TotalDurationMS != 165_000 {
		t.Fatalf("unexpected Platform team usage: sessions=%d runs=%d tokens=%d dur=%d",
			plat.Usage.TotalSessions, plat.Usage.TotalRuns, plat.Usage.TotalTokens, plat.Usage.TotalDurationMS)
	}
	if len(plat.Squads) != 1 || plat.Squads[0].Name != "Infra" || plat.Squads[0].Usage.TotalTokens != 40_000 || plat.Squads[0].Usage.TotalSessions != 2 {
		t.Fatalf("unexpected Platform Infra squad usage: %+v", plat.Squads)
	}

	// Verify Product team (alice + bob = 2 sessions, 2 runs, 23,000 tokens).
	prod := teamByID[productID]
	if prod.Usage.TotalSessions != 2 || prod.Usage.TotalRuns != 2 || prod.Usage.TotalTokens != 23_000 {
		t.Fatalf("unexpected Product team usage: sessions=%d runs=%d tokens=%d",
			prod.Usage.TotalSessions, prod.Usage.TotalRuns, prod.Usage.TotalTokens)
	}

	// Verify Unassigned row (charlie + testMember -> charlie's 1 session, 1 run, 2,000 tokens).
	if doc.UnassignedTeam == nil || doc.UnassignedTeam.Usage.TotalSessions != 1 || doc.UnassignedTeam.Usage.TotalRuns != 1 || doc.UnassignedTeam.Usage.TotalTokens != 2_000 {
		t.Fatalf("unexpected unassigned team usage: %+v", doc.UnassignedTeam)
	}

	// Verify NotableSessions, NotableRuns, and Repos privacy: owner sees own session/runs/repo, NEVER Alice's private ones!
	if len(doc.Focus.NotableSessions) == 0 || doc.Focus.NotableSessions[0].SessionID != "sess-owner" || doc.Focus.NotableSessions[0].RunCount != 2 || doc.Focus.NotableSessions[0].BackgroundCount != 1 {
		t.Fatalf("expected owner's 2-run session first in NotableSessions, got %+v", doc.Focus.NotableSessions)
	}
	for _, ns := range doc.Focus.NotableSessions {
		if ns.SessionID == "sess-alice" || strings.Contains(strings.ToLower(ns.Title), "compensation") {
			t.Fatalf("privacy violation: Alice's private session appeared in owner's NotableSessions: %+v", ns)
		}
	}
	for _, nr := range doc.Focus.NotableRuns {
		if nr.ID == "run_dash_alice_01" || strings.Contains(nr.Title, "compensation") {
			t.Fatalf("privacy violation: Alice's private run appeared in owner's NotableRuns: %+v", nr)
		}
	}
	for _, rp := range doc.Focus.Repos {
		if strings.Contains(rp.Repo, "secret-comp-plan") {
			t.Fatalf("privacy violation: Alice's private repo appeared in owner's Repos: %+v", rp)
		}
	}

	// 4. Drill into Team scope (?scope=team&team=<productID>) -> filters Focus & Models to Product!
	prodRes := sessionReq(t, http.MethodGet, ts.URL+"/app/dashboard?scope=team&team="+productID+"&format=json", "", testOwner)
	var prodDoc DashboardDocument
	if prodRes.StatusCode != http.StatusOK || decodeJSON(t, prodRes, &prodDoc) != nil {
		t.Fatalf("product team JSON failed: %d", prodRes.StatusCode)
	}
	if prodDoc.Focus.TotalSessions != 2 || prodDoc.Focus.TotalRuns != 2 || prodDoc.Focus.TotalTokens != 23_000 {
		t.Fatalf("expected Product focus (2 sessions, 2 runs, 23k tokens), got sessions=%d runs=%d tokens=%d",
			prodDoc.Focus.TotalSessions, prodDoc.Focus.TotalRuns, prodDoc.Focus.TotalTokens)
	}
	if len(prodDoc.Focus.Models) != 2 || prodDoc.Focus.Models[0].Model != "gpt-5" || prodDoc.Focus.Models[1].Model != "gemini-2.5-pro" {
		t.Fatalf("expected Product models [gpt-5, gemini-2.5-pro], got %+v", prodDoc.Focus.Models)
	}

	// 5. Drill into Individual scope (?scope=individual&member=alice@example.com) + 24h range filter!
	aliceRes := sessionReq(t, http.MethodGet, ts.URL+"/app/dashboard?scope=individual&member=alice@example.com&range=24h&format=json", "", "alice@example.com")
	var aliceDoc DashboardDocument
	if aliceRes.StatusCode != http.StatusOK || decodeJSON(t, aliceRes, &aliceDoc) != nil {
		t.Fatalf("alice individual JSON failed: %d", aliceRes.StatusCode)
	}
	if aliceDoc.Focus.TotalSessions != 1 || aliceDoc.Focus.TotalRuns != 1 || aliceDoc.Focus.TotalTokens != 15_000 || aliceDoc.Focus.TotalDurationMS != 110_000 {
		t.Fatalf("unexpected Alice individual focus: %+v", aliceDoc.Focus)
	}
	// Alice DOES see her own private session, run, and repo in her own view!
	if len(aliceDoc.Focus.NotableSessions) != 1 || aliceDoc.Focus.NotableSessions[0].SessionID != "sess-alice" {
		t.Fatalf("Alice should see her own session in NotableSessions, got %+v", aliceDoc.Focus.NotableSessions)
	}
	if len(aliceDoc.Focus.NotableRuns) != 1 || aliceDoc.Focus.NotableRuns[0].ID != "run_dash_alice_01" {
		t.Fatalf("Alice should see her own run in NotableRuns, got %+v", aliceDoc.Focus.NotableRuns)
	}
	if len(aliceDoc.Focus.Repos) != 1 || aliceDoc.Focus.Repos[0].Repo != "acme/secret-comp-plan" {
		t.Fatalf("Alice should see her own repo in Repos, got %+v", aliceDoc.Focus.Repos)
	}
	// In 24h range, Charlie's 26h-old run is excluded from OrgComparison (leaving 3 sessions, 4 runs, 48k tokens)!
	if aliceDoc.OrgComparison.Usage.TotalSessions != 3 || aliceDoc.OrgComparison.Usage.TotalRuns != 4 || aliceDoc.OrgComparison.Usage.TotalTokens != 48_000 {
		t.Fatalf("expected 24h org rollup to exclude 26h-old run (want 3 sessions / 4 runs / 48k tokens), got sessions=%d runs=%d tokens=%d",
			aliceDoc.OrgComparison.Usage.TotalSessions, aliceDoc.OrgComparison.Usage.TotalRuns, aliceDoc.OrgComparison.Usage.TotalTokens)
	}

	// 6. Verify CSV export contains updated session/run/step columns and org, team, squad, team_unassigned, and individual rows.
	csvRes := sessionReq(t, http.MethodGet, ts.URL+"/app/dashboard?format=csv", "", testOwner)
	csvBody := readBody(t, csvRes)
	if csvRes.StatusCode != http.StatusOK || !strings.Contains(csvRes.Header.Get("Content-Type"), "text/csv") {
		t.Fatalf("CSV export failed: %d %s", csvRes.StatusCode, csvRes.Header.Get("Content-Type"))
	}
	records, err := csv.NewReader(strings.NewReader(csvBody)).ReadAll()
	if err != nil || len(records) < 8 {
		t.Fatalf("invalid CSV export (%d rows): %v\n%s", len(records), err, csvBody)
	}
	header := strings.Join(records[0], ",")
	if strings.Contains(header, "moment") || !strings.Contains(header, "sessions,multi_run_sessions,subagent_sessions") || !strings.Contains(header, ",runs,foreground_runs,background_runs,") || !strings.Contains(header, ",steps,") {
		t.Fatalf("unexpected CSV header: %s", header)
	}
	levels := map[string]bool{}
	for _, row := range records[1:] {
		levels[row[0]] = true
	}
	for _, wantLvl := range []string{"org", "team", "squad", "team_unassigned", "individual"} {
		if !levels[wantLvl] {
			t.Fatalf("CSV export missing level %q; got %v", wantLvl, levels)
		}
	}
}

func TestDashboardInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	_, ts, platformID, _ := seedDashboardOrg(t)

	port, _, logBuf := launchChrome(t)

	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1400, 960)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector("[data-trend-chart]") && !!document.querySelector('[data-tier="org"]') && !!document.querySelector('[data-kpi="sessions"]')`)

	if cur := evalJS(t, ws, `document.querySelector('.site-nav a[aria-current="page"]').textContent`); cur != "Dashboard" {
		t.Fatalf("expected Dashboard nav link active, got %q", cur)
	}
	if tiers := evalJS(t, ws, `document.querySelectorAll(".tier-card").length`); tiers != "3" {
		t.Fatalf("expected 3 scope comparison cards, got %s", tiers)
	}

	// Toggle chart metric modes (Tokens -> Sessions -> Runs -> Duration) and back to Tokens.
	evalJS(t, ws, `document.querySelector('[data-chart-mode="sessions"]').click()`)
	waitJS(t, ws, `document.querySelector("[data-trend-chart]").getAttribute("data-active-mode") === "sessions"`)
	evalJS(t, ws, `document.querySelector('[data-chart-mode="runs"]').click()`)
	waitJS(t, ws, `document.querySelector("[data-trend-chart]").getAttribute("data-active-mode") === "runs"`)
	evalJS(t, ws, `document.querySelector('[data-chart-mode="duration"]').click()`)
	waitJS(t, ws, `document.querySelector("[data-trend-chart]").getAttribute("data-active-mode") === "duration"`)
	evalJS(t, ws, `document.querySelector('[data-chart-mode="tokens"]').click()`)
	waitJS(t, ws, `document.querySelector("[data-trend-chart]").getAttribute("data-active-mode") === "tokens"`)
	saveShot(t, ws, "dashboard-overview-desktop.png")

	// Scroll to Charts + Team & Squad table + Individual table + Breakdowns + Notable Sessions/Runs.
	evalJS(t, ws, `document.querySelector(".usage-charts-grid").scrollIntoView({block:"start"})`)
	time.Sleep(250 * time.Millisecond)
	saveShot(t, ws, "dashboard-charts-teams-desktop.png")

	evalJS(t, ws, `document.getElementById("individuals-usage").scrollIntoView({block:"start"})`)
	time.Sleep(250 * time.Millisecond)
	saveShot(t, ws, "dashboard-individuals-models-desktop.png")

	evalJS(t, ws, `document.getElementById("notable-sessions").scrollIntoView({block:"start"})`)
	time.Sleep(250 * time.Millisecond)
	saveShot(t, ws, "dashboard-sessions-runs-desktop.png")

	// Navigate to Team scope.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard?scope=team&team=" + platformID})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('.tier-team.is-focused') !== null`)
	saveShot(t, ws, "dashboard-team-desktop.png")

	// Navigate to Individual scope.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard?scope=individual&member=alice@example.com"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('.tier-individual.is-focused') !== null`)
	saveShot(t, ws, "dashboard-individual-desktop.png")

	// Verify responsive mobile layout (390x844) has no horizontal viewport overflow.
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
		"screenWidth": 390, "screenHeight": 844,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector(".dash-toolbar")`)
	overflow := evalJS(t, ws, `document.documentElement.scrollWidth <= window.innerWidth + 1 ? "ok" : ("overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth)`)
	if overflow != "ok" {
		t.Fatalf("mobile dashboard overflow: %s", overflow)
	}
	saveShot(t, ws, "dashboard-mobile.png")
	time.Sleep(600 * time.Millisecond)
}
