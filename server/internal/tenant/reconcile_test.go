package tenant

import (
	"context"
	"path/filepath"
	"testing"
)

func runTenantReconcileSuite(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}

	if err := db.InsertRun(ctx, owner, RunMeta{
		ID:          "run-fg-1",
		OwnerEmail:  "konrad@23step.com",
		Name:        "First prompt",
		Prompt:      "First prompt",
		SessionID:   "cursor-agent-c1",
		Hostname:    "mbp-1",
		Visibility:  "private",
		CreatedAt:   "2026-11-22T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, other, RunMeta{
		ID:          "run-other-org",
		OwnerEmail:  "other@example.com",
		Name:        "Other org",
		SessionID:   "cursor-agent-c1",
		Hostname:    "mbp-1",
		Visibility:  "private",
		CreatedAt:   "2026-11-22T12:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	openRuns, err := db.OpenRunsForOwner(ctx, owner, "konrad@23step.com", "mbp-1", 50)
	if err != nil || len(openRuns) != 1 || openRuns[0].ID != "run-fg-1" {
		t.Fatalf("OpenRunsForOwner: got %+v err=%v", openRuns, err)
	}

	changed, err := db.UpdateSessionRunsMeta(ctx, owner, "konrad@23step.com", "cursor-agent-c1", "c1", RunSessionMetaUpdate{
		ConversationID: "c1",
		SessionTitle:   "Updated Reconciled Title",
		AgentName:      "composer",
		GitRepo:        "KonradJanica/23step.com",
		GitBranch:      "main",
		Workspace:      "/Users/konradjanica/23step.com",
	}, "mbp-1")
	if err != nil || len(changed) != 1 || changed[0] != "run-fg-1" {
		t.Fatalf("UpdateSessionRunsMeta pass 1: changed=%v err=%v", changed, err)
	}

	// Second call with identical metadata must perform zero updates.
	changed2, err := db.UpdateSessionRunsMeta(ctx, owner, "konrad@23step.com", "cursor-agent-c1", "c1", RunSessionMetaUpdate{
		ConversationID: "c1",
		SessionTitle:   "Updated Reconciled Title",
		AgentName:      "composer",
		GitRepo:        "KonradJanica/23step.com",
		GitBranch:      "main",
		Workspace:      "/Users/konradjanica/23step.com",
	}, "mbp-1")
	if err != nil || len(changed2) != 0 {
		t.Fatalf("UpdateSessionRunsMeta steady-state expected 0 changed, got %v err=%v", changed2, err)
	}

	par, err := db.LatestForegroundParentRun(ctx, owner.OrgID, "konrad@23step.com", "cursor-agent-c1", "c1", 0)
	if err != nil || par.ID != "run-fg-1" {
		t.Fatalf("LatestForegroundParentRun: got %+v err=%v", par, err)
	}

	if err := db.InsertTraceEvents(ctx, owner, []TraceEvent{
		{
			ID:     "ev-enrich-1",
			OrgID:  owner.OrgID,
			RunID:  "run-fg-1",
			Kind:   "assistant_response",
			Ts:     "2026-11-22T12:00:05Z",
			TsUnix: 1795348805000000000,
			Text:   "Done",
			SpanID: "sp1",
		},
	}); err != nil {
		t.Fatal(err)
	}
	enr, err := db.EnrichTraceEvent(ctx, owner, "run-fg-1", "ev-enrich-1", "claude-4.5-sonnet", "ok", 420, 500, 100, 200, 800)
	if err != nil || !enr {
		t.Fatalf("EnrichTraceEvent pass 1: enr=%v err=%v", enr, err)
	}
	enr2, err := db.EnrichTraceEvent(ctx, owner, "run-fg-1", "ev-enrich-1", "claude-4.5-sonnet", "ok", 420, 500, 100, 200, 800)
	if err != nil || enr2 {
		t.Fatalf("EnrichTraceEvent steady-state expected false, got %v err=%v", enr2, err)
	}

	killedUpd, err := db.MarkRunKilled(ctx, owner, "run-fg-1")
	if err != nil || !killedUpd {
		t.Fatalf("MarkRunKilled: upd=%v err=%v", killedUpd, err)
	}

	sessRuns, err := db.RunsForSessionOrConv(ctx, owner.OrgID, "konrad@23step.com", "", "c1")
	if err != nil || len(sessRuns) != 1 || !sessRuns[0].Killed || sessRuns[0].TotalTokens != 800 || sessRuns[0].Model != "claude-4.5-sonnet" {
		t.Fatalf("RunsForSessionOrConv: got %+v err=%v", sessRuns, err)
	}
}

func TestSQLiteReconcileHelpers(t *testing.T) {
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "rec.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	runTenantReconcileSuite(t, db)
}

func TestPostgresReconcileHelpersAndRLS(t *testing.T) {
	db := openRuntime(t, "step23_rec")
	runTenantReconcileSuite(t, db)
}
