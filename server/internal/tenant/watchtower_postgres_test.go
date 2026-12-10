package tenant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/watchtower"
)

func TestPostgresForcedRLSWatchtowerAllSixTablesIsolation(t *testing.T) {
	db := openRuntime(t, "step23_wt_rls")
	ctx := context.Background()

	if err := db.EnsureSeed(ctx, "admin-a@wt-rls.example", nil); err != nil {
		t.Fatalf("EnsureSeed: %v", err)
	}
	orgA, err := db.PrincipalForEmail(ctx, "admin-a@wt-rls.example")
	if err != nil {
		t.Fatalf("PrincipalForEmail orgA: %v", err)
	}
	orgB, err := db.EnsureUserOrg(ctx, "admin-b@wt-rls.example")
	if err != nil {
		t.Fatalf("EnsureUserOrg orgB: %v", err)
	}
	if orgA.OrgID == orgB.OrgID {
		t.Fatalf("expected distinct org IDs, both %q", orgA.OrgID)
	}

	// Populate ALL 6 Watchtower tables for Org A under real Postgres Forced RLS (NOBYPASSRLS).
	strictPol, err := watchtower.PolicyPresetYAML(watchtower.PresetStrict)
	if err != nil {
		t.Fatalf("PolicyPresetYAML: %v", err)
	}
	if _, err := db.SaveWatchtowerPolicy(ctx, orgA, watchtower.PresetStrict, strictPol); err != nil {
		t.Fatalf("SaveWatchtowerPolicy orgA: %v", err)
	}
	if _, err := db.ApplyWatchtowerNetworkPreset(ctx, orgA, watchtower.PresetStrict); err != nil {
		t.Fatalf("ApplyWatchtowerNetworkPreset orgA: %v", err)
	}
	if _, _, err := db.UpsertWatchtowerInventory(ctx, orgA.OrgID, orgA.Email, []watchtower.InventoryReportItem{
		{Kind: watchtower.InvMCPTool, ServerName: "org-a-srv", Name: "secret_tool", SchemaHash: "h1", CallIncrement: 1},
	}); err != nil {
		t.Fatalf("UpsertWatchtowerInventory 1: %v", err)
	}
	if _, drifted, err := db.UpsertWatchtowerInventory(ctx, orgA.OrgID, orgA.Email, []watchtower.InventoryReportItem{
		{Kind: watchtower.InvMCPTool, ServerName: "org-a-srv", Name: "secret_tool", SchemaHash: "h2", CallIncrement: 1},
	}); err != nil || drifted != 1 {
		t.Fatalf("UpsertWatchtowerInventory drift: drifted=%d err=%v", drifted, err)
	}

	if err := db.InsertRun(ctx, orgA, RunMeta{
		ID: "wt-rls-run-a", ShareID: "wtrls_a", Name: "OrgA Run", Visibility: "org", CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("InsertRun orgA: %v", err)
	}
	if err := db.InsertTraceEvents(ctx, orgA, []TraceEvent{{
		ID: "wt_sg_ev_a", OrgID: orgA.OrgID, RunID: "wt-rls-run-a", Kind: "security_gate",
		Ts: time.Now().UTC().Format(time.RFC3339Nano), TsUnix: time.Now().UTC().UnixNano(),
		ToolName: "wt-rls-rule", Status: watchtower.StatusPending, Text: "OrgA pending gate",
	}}); err != nil {
		t.Fatalf("InsertTraceEvents orgA: %v", err)
	}

	alertA, err := db.CreateWatchtowerAlert(ctx, watchtower.AlertRecord{
		ID: "wta_pg_rls_1", OrgID: orgA.OrgID, RunID: "wt-rls-run-a", ShareID: "wtrls_a", TraceEventID: "wt_sg_ev_a",
		Source: watchtower.SourcePolicy, ConfigFile: "policy.yaml", RuleID: "wt-rls-rule", RuleName: "OrgA Rule",
		Action: watchtower.ActionAsk, Status: watchtower.StatusPending, EventType: watchtower.TypeShellCommands,
		UserEmail: orgA.Email, ExpiresAtUnix: time.Now().UTC().Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatalf("CreateWatchtowerAlert orgA: %v", err)
	}
	resolvedA, err := db.ResolveWatchtowerAlert(ctx, orgA, alertA.ID, "downvote")
	if err != nil || resolvedA.Status != watchtower.StatusApprovedDownvoted || resolvedA.Downvotes != 1 {
		t.Fatalf("ResolveWatchtowerAlert orgA downvote: %+v err=%v", resolvedA, err)
	}

	// Verify expired alert cannot be resurrected on Postgres either.
	expiredA, err := db.CreateWatchtowerAlert(ctx, watchtower.AlertRecord{
		ID: "wta_pg_rls_exp", OrgID: orgA.OrgID, RunID: "wt-rls-run-a", ShareID: "wtrls_a",
		Source: watchtower.SourcePolicy, ConfigFile: "policy.yaml", RuleID: "wt-rls-exp", RuleName: "Expired Rule",
		Action: watchtower.ActionAsk, Status: watchtower.StatusPending, EventType: watchtower.TypeShellCommands,
		UserEmail: orgA.Email, ExpiresAtUnix: time.Now().UTC().Add(-15 * time.Second).Unix(),
	})
	if err != nil {
		t.Fatalf("CreateWatchtowerAlert expired: %v", err)
	}
	expResolved, err := db.ResolveWatchtowerAlert(ctx, orgA, expiredA.ID, "approve")
	if err != nil || expResolved.Status != watchtower.StatusTimedOut {
		t.Fatalf("expired Postgres alert must become timed_out, got %+v err=%v", expResolved, err)
	}

	flagA, err := db.CreateWatchtowerStepFlag(ctx, orgA, watchtower.StepFlagRecord{
		ID: "wtf_pg_rls_1", OrgID: orgA.OrgID, Status: watchtower.FlagStatusOpen, Severity: watchtower.SeverityHigh,
		SuggestedAction: watchtower.ActionDeny, Reason: "OrgA secret flag", FlaggedBy: orgA.Email,
		RunID: "wt-rls-run-a", ShareID: "wtrls_a", StepIndex: 1, StepKind: "telemetry", EventKind: "tool_call",
		WatchtowerEventType: watchtower.TypeShellCommands, Command: "echo org-a-secret",
	})
	if err != nil {
		t.Fatalf("CreateWatchtowerStepFlag orgA: %v", err)
	}

	// 1. Service-layer isolation checks from Org B perspective.
	bItems, _, err := db.ListWatchtowerInventory(ctx, orgB.OrgID, WatchtowerInventoryFilter{})
	if err != nil || len(bItems) != 0 {
		t.Fatalf("Org B saw Org A inventory: len=%d err=%v", len(bItems), err)
	}
	bAlerts, err := db.ListWatchtowerAlerts(ctx, orgB.OrgID, WatchtowerAlertFilter{})
	if err != nil || len(bAlerts) != 0 {
		t.Fatalf("Org B saw Org A alerts: len=%d err=%v", len(bAlerts), err)
	}
	if _, err := db.GetWatchtowerAlert(ctx, orgB.OrgID, alertA.ID); !errors.Is(err, ErrWatchtowerNotFound) {
		t.Fatalf("Org B GetWatchtowerAlert expected ErrWatchtowerNotFound, got %v", err)
	}
	if _, err := db.ResolveWatchtowerAlert(ctx, orgB, alertA.ID, "deny"); !errors.Is(err, ErrWatchtowerNotFound) {
		t.Fatalf("Org B ResolveWatchtowerAlert expected ErrWatchtowerNotFound, got %v", err)
	}
	bVotes, err := db.ListWatchtowerRuleVotes(ctx, orgB.OrgID)
	if err != nil || len(bVotes) != 0 {
		t.Fatalf("Org B saw Org A votes: len=%d err=%v", len(bVotes), err)
	}
	bFlags, _, err := db.ListWatchtowerStepFlags(ctx, orgB.OrgID, WatchtowerFlagFilter{})
	if err != nil || len(bFlags) != 0 {
		t.Fatalf("Org B saw Org A flags: len=%d err=%v", len(bFlags), err)
	}
	if _, err := db.GetWatchtowerStepFlag(ctx, orgB.OrgID, flagA.ID); !errors.Is(err, ErrWatchtowerNotFound) {
		t.Fatalf("Org B GetWatchtowerStepFlag expected ErrWatchtowerNotFound, got %v", err)
	}

	// 2. Raw SQL Forced-RLS verification across ALL 6 Watchtower tables when app.org_id = orgB!
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.org_id', $1, true)`, orgB.OrgID); err != nil {
		t.Fatalf("set_config app.org_id: %v", err)
	}
	for _, tbl := range []string{
		"watchtower_org_configs",
		"watchtower_network_files",
		"watchtower_inventory",
		"watchtower_alerts",
		"watchtower_rule_votes",
		"watchtower_step_flags",
	} {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM `+tbl).Scan(&count); err != nil {
			t.Fatalf("query %s under Org B RLS: %v", tbl, err)
		}
		if count != 0 {
			t.Fatalf("FORCED RLS BREACH: Org B saw %d rows in %s", count, tbl)
		}
	}
	// Cross-org UPDATE on Org A's security_gate trace_event must affect 0 rows under RLS.
	res, err := tx.ExecContext(ctx, `UPDATE trace_events SET status = 'approved' WHERE id = $1`, "wt_sg_ev_a")
	if err != nil {
		t.Fatalf("cross-org security_gate update check: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 0 {
		t.Fatalf("FORCED RLS BREACH: Org B updated %d rows in Org A trace_events", n)
	}
}
