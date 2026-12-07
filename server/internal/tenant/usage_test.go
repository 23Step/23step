package tenant

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestCollectOrgUsageIsolationAndAggregates(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "usage.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.EnsureSeed(ctx, "owner@acme.test", []string{"alice@acme.test", "bob@acme.test"}); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "owner@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := db.PrincipalForEmail(ctx, "alice@acme.test")
	if err != nil {
		t.Fatal(err)
	}

	// Separate tenant org to verify strict cross-org isolation.
	outsider, err := db.EnsureUserOrg(ctx, "outsider@other.test")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	tOld := now.Add(-45 * 24 * time.Hour).Format(time.RFC3339Nano)
	tRecent1 := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	tRecent2 := now.Add(-1 * time.Hour).Format(time.RFC3339Nano)

	// 1. Old run in owner's org (outside 30d window, inside all-time).
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run_old00001", OwnerEmail: owner.Email, Name: "Old migration",
		Source: "daemon", Visibility: "org", CreatedAt: tOld,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Recent org-discoverable run by owner + child subagent run linked via previous_run_id.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run_own00001", OwnerEmail: owner.Email, Name: "Build billing service",
		Source: "otel", Visibility: "org", CreatedAt: tRecent1, SessionID: "sess-1",
		ConversationID: "conv-bill-1", SessionTitle: "Billing architecture & tests",
		GitRepo: "23Step/23Step.com", GitBranch: "feat/billing", Workspace: "/work/23step",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetStepAccess(ctx, owner, "run_own00001", "org", "org", true, true); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run_own_bg01", OwnerEmail: owner.Email, Name: "Subagent verifier",
		Source: "otel", Visibility: "org", CreatedAt: tRecent1,
		PreviousRunID: "run_own00001", IsBackground: true, BackgroundKind: "subagent",
		AgentName: "verifier", AgentRole: "QA Verifier",
		GitRepo: "23Step/23Step.com", GitBranch: "feat/billing",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetStepAccess(ctx, owner, "run_own_bg01", "org", "org", true, true); err != nil {
		t.Fatal(err)
	}

	// 3. Recent private/hidden run by Alice.
	if err := db.InsertRun(ctx, alice, RunMeta{
		ID: "run_ali00001", OwnerEmail: alice.Email, Name: "Secret salary draft",
		Source: "otel", Visibility: "private", CreatedAt: tRecent2, SessionID: "sess-a",
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Outsider run in another org (must never appear in owner's org snapshot).
	if err := db.InsertRun(ctx, outsider, RunMeta{
		ID: "run_out00001", OwnerEmail: outsider.Email, Name: "Other org run",
		Source: "otel", Visibility: "public", CreatedAt: tRecent1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, outsider, []TraceEvent{{
		ID: "ev_out_1", RunID: "run_out00001", Kind: "assistant_response",
		Ts: tRecent1, TsUnix: now.UnixNano(), Model: "gpt-5",
		InputTokens: 999_999, OutputTokens: 111_111, TotalTokens: 1_111_110,
	}}); err != nil {
		t.Fatal(err)
	}

	// Populate trace events, commands, frames, and meters on owner's org.
	if err := db.InsertTraceEvents(ctx, owner, []TraceEvent{
		{
			ID: "ev_own_1", RunID: "run_own00001", Kind: "user_prompt",
			Ts: tRecent1, TsUnix: now.Add(-2 * time.Hour).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Text: "Build billing",
		},
		{
			ID: "ev_own_2", RunID: "run_own00001", Kind: "thought",
			Ts: tRecent1, TsUnix: now.Add(-119 * time.Minute).UnixNano(), DurationMS: 1200,
			Harness: "claude-code", Model: "claude-sonnet-4-5",
			InputTokens: 2000, CacheReadTokens: 8000, OutputTokens: 500, TotalTokens: 10500,
		},
		{
			ID: "ev_own_3", RunID: "run_own00001", Kind: "tool_call",
			Ts: tRecent1, TsUnix: now.Add(-118 * time.Minute).UnixNano(),
			ToolName: "Bash", Harness: "claude-code",
		},
		{
			ID: "ev_own_4", RunID: "run_own00001", Kind: "tool_result",
			Ts: tRecent1, TsUnix: now.Add(-118 * time.Minute).UnixNano(), DurationMS: 350,
			ToolName: "Bash", Harness: "claude-code", Status: "ok",
		},
		{
			ID: "ev_own_5", RunID: "run_own00001", Kind: "tool_call",
			Ts: tRecent1, TsUnix: now.Add(-117 * time.Minute).UnixNano(),
			ToolName: "Bash", Harness: "claude-code",
		},
		{
			ID: "ev_own_6", RunID: "run_own00001", Kind: "tool_result",
			Ts: tRecent1, TsUnix: now.Add(-117 * time.Minute).UnixNano(), DurationMS: 650,
			ToolName: "Bash", Harness: "claude-code", Status: "error",
		},
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.InsertTraceEvents(ctx, alice, []TraceEvent{
		{
			ID: "ev_ali_1", RunID: "run_ali00001", Kind: "assistant_response",
			Ts: tRecent2, TsUnix: now.Add(-59 * time.Minute).UnixNano(), DurationMS: 900,
			Harness: "codex", Model: "gpt-5",
			InputTokens: 3000, OutputTokens: 1000, TotalTokens: 0, // resolved = 4000
		},
	}); err != nil {
		t.Fatal(err)
	}

	zero := 0
	nonZero := 2
	durCmd := 420
	if _, err := db.RecordCommand(ctx, owner, CommandInput{
		RunID: "run_own00001", Command: "go test ./...", StartedAt: tRecent1,
		DurationMS: &durCmd, ExitCode: &zero, Branch: "worker-1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordCommand(ctx, alice, CommandInput{
		RunID: "run_ali00001", Command: "false", StartedAt: tRecent2,
		DurationMS: &durCmd, ExitCode: &nonZero,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, owner, "run_own00001", 1, "Google Chrome", "http://localhost:3000", "App", "", "", "main"); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, owner, "run_own00001", 1, "Terminal", "", "zsh", "", "", "worker-2"); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Allow(ctx, owner, 3, 4096, 100, 200, 1_000_000); err != nil {
		t.Fatal(err)
	}
	if err := db.Audit(ctx, owner, "list_steps", "", "ok", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.Audit(ctx, owner, "get_run_summary", "run_own00001", "ok", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.Audit(ctx, owner, "inspect_step", "run_own00001", "ok", 0); err != nil {
		t.Fatal(err)
	}

	since30d := now.Add(-30 * 24 * time.Hour)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	snap30, err := db.CollectOrgUsage(ctx, owner, since30d.UnixNano(), since30d.Format(time.RFC3339Nano), monthStart)
	if err != nil {
		t.Fatal(err)
	}

	if len(snap30.Runs) != 3 {
		t.Fatalf("expected 3 runs in 30d window, got %d", len(snap30.Runs))
	}
	if snap30.MCPRequests != 3 || snap30.MCPMediaBytes != 4096 || snap30.AuditReadOps != 3 {
		t.Fatalf("unexpected meters: %+v", snap30)
	}

	byID := map[string]UsageRunRecord{}
	for _, r := range snap30.Runs {
		byID[r.ID] = r
	}

	ownRec := byID["run_own00001"]
	if !ownRec.CallerCanView {
		t.Fatal("owner should be able to view own org-discoverable run")
	}
	if ownRec.SessionID != "sess-1" || ownRec.ConversationID != "conv-bill-1" || ownRec.SessionTitle != "Billing architecture & tests" {
		t.Fatalf("unexpected owner session metadata: %+v", ownRec)
	}
	if ownRec.GitRepo != "23Step/23Step.com" || ownRec.GitBranch != "feat/billing" || ownRec.Workspace != "/work/23step" {
		t.Fatalf("unexpected owner git/workspace metadata: %+v", ownRec)
	}
	bgRec := byID["run_own_bg01"]
	if !bgRec.IsBackground || bgRec.BackgroundKind != "subagent" || bgRec.PreviousRunID != "run_own00001" || bgRec.AgentName != "verifier" || bgRec.AgentRole != "QA Verifier" {
		t.Fatalf("unexpected background subagent metadata: %+v", bgRec)
	}
	if ownRec.TotalTokens != 10500 || ownRec.InputTokens != 2000 || ownRec.CacheReadTokens != 8000 || ownRec.OutputTokens != 500 {
		t.Fatalf("unexpected owner run tokens: %+v", ownRec)
	}
	if ownRec.ToolCallCount != 2 || ownRec.ToolErrorCount != 1 {
		t.Fatalf("expected 2 tool calls and 1 error, got calls=%d errors=%d", ownRec.ToolCallCount, ownRec.ToolErrorCount)
	}
	bashAcc := ownRec.Tools["Bash"]
	if bashAcc.Calls != 2 || bashAcc.Errors != 1 || bashAcc.DurationMS != 1000 {
		t.Fatalf("unexpected Bash tool accum (expected calls=2 errors=1 dur=1000): %+v", bashAcc)
	}
	if ownRec.SubagentBranchCount != 2 {
		t.Fatalf("expected 2 distinct non-main branches (worker-1, worker-2), got %d", ownRec.SubagentBranchCount)
	}
	if ownRec.FrameCount != 2 || ownRec.Apps["Google Chrome"] != 1 || ownRec.Apps["Terminal"] != 1 {
		t.Fatalf("unexpected frame/app counts: frames=%d apps=%v", ownRec.FrameCount, ownRec.Apps)
	}

	aliRec := byID["run_ali00001"]
	if aliRec.CallerCanView {
		t.Fatal("owner must NOT have CallerCanView on Alice's private/hidden step")
	}
	if aliRec.TotalTokens != 4000 || aliRec.CommandCount != 1 || aliRec.FailedCommandCount != 1 {
		t.Fatalf("unexpected Alice run aggregates: %+v", aliRec)
	}

	// All-time window includes the 45-day-old run too, and still excludes outsider's org.
	snapAll, err := db.CollectOrgUsage(ctx, owner, 0, "", monthStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapAll.Runs) != 4 {
		t.Fatalf("expected 4 runs in all-time window, got %d", len(snapAll.Runs))
	}
}

func TestOrgAICreditsAndMarkQueuedLastLookFailed(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "credits.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	p, err := db.EnsureUserOrg(ctx, "owner@credits.test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

	if PluginCreditCost(PluginPRSync) != 0 || PluginCreditCost(PluginLastLook) != 1 || PluginCreditCost(PluginAegis) != 2 || PluginCreditCost(PluginTestForge) != 2 {
		t.Fatalf("unexpected plugin credit costs")
	}

	// Legacy free_tier row remains active even on Free base plan (no free_blocked downgrade).
	if _, err := db.UpsertPluginSubscription(ctx, PluginSubscription{
		OrgID:               p.OrgID,
		PluginID:            PluginLastLook,
		Status:              PluginStatusFreeTier,
		IncludedMonthlyDocs: 5,
		UsedDocsMonth:       "2026-11",
		UsedDocsCount:       5,
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := db.GetPluginSubscription(ctx, p.OrgID, PluginLastLook)
	if err != nil || !sub.Active(now) {
		t.Fatalf("legacy free_tier row must stay active under unified AI credits, got %+v err=%v", sub, err)
	}

	// Free plan has 20 AI credits; at 19 used, LastLook (1) fits, Aegis (2) is exhausted, PR Sync (0) never exhausts.
	if _, _, _, err := db.RecordOrgAICreditUsage(ctx, p.OrgID, 19, now); err != nil {
		t.Fatal(err)
	}
	if ex, used, lim, cost, err := db.CheckOrgAICredits(ctx, p.OrgID, PluginLastLook, now); err != nil || ex || used != 19 || lim != 20 || cost != 1 {
		t.Fatalf("expected LastLook (1 credit) allowed at 19/20, got ex=%v used=%d lim=%d cost=%d err=%v", ex, used, lim, cost, err)
	}
	if ex, used, lim, cost, err := db.CheckOrgAICredits(ctx, p.OrgID, PluginAegis, now); err != nil || !ex || used != 19 || lim != 20 || cost != 2 {
		t.Fatalf("expected Aegis (2 credits) exhausted at 19/20, got ex=%v used=%d lim=%d cost=%d err=%v", ex, used, lim, cost, err)
	}
	if ex, _, _, cost, err := db.CheckOrgAICredits(ctx, p.OrgID, PluginPRSync, now); err != nil || ex || cost != 0 {
		t.Fatalf("expected PR Sync (0 credits) never exhausted, got ex=%v cost=%d err=%v", ex, cost, err)
	}

	// Next calendar month resets automatically.
	nextMonth := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if ex, used, lim, _, err := db.CheckOrgAICredits(ctx, p.OrgID, PluginAegis, nextMonth); err != nil || ex || used != 0 || lim != 20 {
		t.Fatalf("expected credit reset on next month, got ex=%v used=%d lim=%d err=%v", ex, used, lim, err)
	}

	// Enterprise plan has unlimited credits (limit=0 -> never exhausted).
	if err := db.SetPlan(ctx, p.OrgID, "enterprise", "active", "cus_ent", "sub_ent"); err != nil {
		t.Fatal(err)
	}
	if ex, _, lim, _, err := db.CheckOrgAICredits(ctx, p.OrgID, PluginAegis, now); err != nil || ex || lim != 0 {
		t.Fatalf("expected Enterprise unlimited credits, got ex=%v lim=%d err=%v", ex, lim, err)
	}

	// MarkQueuedLastLookFailed: no-op when row does not exist; transitions queued & processing; never clobbers ready.
	if updated, err := db.MarkQueuedLastLookFailed(ctx, p.OrgID, "sess_missing", "should not create"); err != nil || updated {
		t.Fatalf("expected no-op for missing LastLook doc, got updated=%v err=%v", updated, err)
	}
	if err := db.UpsertLastLookDocument(ctx, LastLookDocument{
		OrgID: p.OrgID, SessionID: "sess_q", Status: LastLookStatusQueued, OwnerEmail: p.Email, Visibility: "team",
	}); err != nil {
		t.Fatal(err)
	}
	if updated, err := db.MarkQueuedLastLookFailed(ctx, p.OrgID, "sess_q", "credit cap reached"); err != nil || !updated {
		t.Fatalf("expected queued doc to transition to failed, got updated=%v err=%v", updated, err)
	}
	qDoc, err := db.GetLastLookDocument(ctx, p, "sess_q")
	if err != nil || qDoc.Status != LastLookStatusFailed || qDoc.ErrorMessage != "credit cap reached" {
		t.Fatalf("unexpected failed doc: %+v err=%v", qDoc, err)
	}

	if err := db.UpsertLastLookDocument(ctx, LastLookDocument{
		OrgID: p.OrgID, SessionID: "sess_ready", Status: LastLookStatusReady, OwnerEmail: p.Email, Visibility: "team", Markdown: "# Ready",
	}); err != nil {
		t.Fatal(err)
	}
	if updated, err := db.MarkQueuedLastLookFailed(ctx, p.OrgID, "sess_ready", "must not overwrite"); err != nil || updated {
		t.Fatalf("expected ready doc NOT to be overwritten, got updated=%v err=%v", updated, err)
	}
	rDoc, err := db.GetLastLookDocument(ctx, p, "sess_ready")
	if err != nil || rDoc.Status != LastLookStatusReady || rDoc.ErrorMessage != "" {
		t.Fatalf("ready doc must remain intact: %+v err=%v", rDoc, err)
	}
}
