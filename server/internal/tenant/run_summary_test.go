package tenant

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestRunSummaryBackfillAndDenormalizedRollups(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnsureSeed(ctx, "owner@example.com", nil); err != nil {
		t.Fatal(err)
	}

	ownerP, err := db.PrincipalForEmail(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	runID := "aaaaaaaa-bbbb-4ccc-8ddd-000000000001"
	if err := db.InsertRun(ctx, ownerP, RunMeta{
		ID:         runID,
		OwnerEmail: "owner@example.com",
		Name:       "Backfill Check",
		Visibility: contract.VisOrg,
		ScreenW:    1440,
		ScreenH:    900,
		CreatedAt:  base.Format(time.RFC3339Nano),
		Prompt:     "Verify V25 backfill",
		SessionID:  "sess-v25",
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.IndexFrame(ctx, ownerP, runID, 1, "Chrome", "https://example.com", "Docs", "Initial frame", "daemon", "", "macbook-pro"); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, ownerP, runID, contract.ArtifactSeqBase+1, "Artifact", "", "report.md", "", "daemon", "", ""); err != nil {
		t.Fatal(err)
	}
	dur := 180
	exitFail := 2
	if _, err := db.RecordCommand(ctx, ownerP, CommandInput{
		RunID:      runID,
		Command:    "go test ./...",
		StartedAt:  base.Add(3 * time.Second).Format(time.RFC3339Nano),
		DurationMS: &dur,
		ExitCode:   &exitFail,
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.InsertTraceEvents(ctx, ownerP, []TraceEvent{
		{
			ID: runID + "-hb", RunID: runID, Kind: "session",
			Ts: base.Format(time.RFC3339Nano), TsUnix: base.UnixNano(),
		},
		{
			ID: runID + "-th", RunID: runID, Kind: "thought",
			Ts: base.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: base.Add(2 * time.Second).UnixNano(),
			Harness: "antigravity", Model: "gemini-2.5-pro",
			Text: "Analyzing SQL plan", InputTokens: 1500, CacheReadTokens: 500, OutputTokens: 250, TotalTokens: 2250,
			DurationMS: 400,
		},
		{
			ID: runID + "-tc", RunID: runID, Kind: "tool_call",
			Ts: base.Add(4 * time.Second).Format(time.RFC3339Nano), TsUnix: base.Add(4 * time.Second).UnixNano(),
			Harness: "antigravity", Model: "gemini-2.5-flash",
			ToolName: "read_file", InputTokens: 200, OutputTokens: 50, TotalTokens: 250, DurationMS: 120,
		},
		{
			ID: runID + "-tr", RunID: runID, Kind: "tool_result",
			Ts: base.Add(5 * time.Second).Format(time.RFC3339Nano), TsUnix: base.Add(5 * time.Second).UnixNano(),
			ToolName: "read_file", Status: "STATUS_CODE_ERROR", Result: "permission denied", DurationMS: 120,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Reset summary_synced = 0 and wipe rollup columns to simulate a pre-V25 row,
	// then run backfillAllRunSummaries and verify exact restoration.
	if _, err := db.sql.ExecContext(ctx, `
		UPDATE runs SET
			summary_synced = 0, frame_count = 0, screenshot_count = 0,
			command_count = 0, failed_command_count = 0,
			event_count = 0, substantive_event_count = 0, empty_heartbeat_count = 0,
			tool_error_count = 0, other_error_count = 0,
			input_tokens = 0, output_tokens = 0, cache_read_tokens = 0, total_tokens = 0,
			primary_harness = '', primary_model = '', usage_summary = '{}'
		WHERE id = ?`, runID); err != nil {
		t.Fatal(err)
	}
	if err := db.backfillAllRunSummaries(ctx, db.sql); err != nil {
		t.Fatalf("backfillAllRunSummaries: %v", err)
	}

	got, err := db.GetRun(ctx, ownerP, runID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.SummarySynced || got.FrameCount != 2 || got.ScreenshotCount != 1 {
		t.Fatalf("frames mismatch: synced=%v frames=%d shots=%d", got.SummarySynced, got.FrameCount, got.ScreenshotCount)
	}
	if got.CommandCount != 1 || got.FailedCommandCount != 1 {
		t.Fatalf("commands mismatch: cmds=%d failed=%d", got.CommandCount, got.FailedCommandCount)
	}
	if got.EventCount != 4 || got.SubstantiveEvents != 3 || got.EmptyHeartbeats != 1 {
		t.Fatalf("events mismatch: total=%d sub=%d hb=%d", got.EventCount, got.SubstantiveEvents, got.EmptyHeartbeats)
	}
	if got.ToolErrorCount != 1 || got.OtherErrorCount != 0 || got.ErrorCount != 2 {
		t.Fatalf("errors mismatch: tool=%d other=%d total=%d", got.ToolErrorCount, got.OtherErrorCount, got.ErrorCount)
	}
	if got.InputTokens != 1700 || got.CacheReadTokens != 500 || got.OutputTokens != 300 || got.TotalTokens != 2500 {
		t.Fatalf("tokens mismatch: in=%d cache=%d out=%d total=%d", got.InputTokens, got.CacheReadTokens, got.OutputTokens, got.TotalTokens)
	}
	if got.Harness != "antigravity" || got.Model != "gemini-2.5-pro" || got.Hostname != "macbook-pro" {
		t.Fatalf("identity mismatch: harness=%q model=%q host=%q", got.Harness, got.Model, got.Hostname)
	}

	// Verify StepFilterOptions surfaces BOTH primary (gemini-2.5-pro) and secondary (gemini-2.5-flash) models from usage_summary.
	authors, harnesses, models, err := db.StepFilterOptions(ctx, ownerP)
	if err != nil {
		t.Fatal(err)
	}
	if len(authors) != 1 || len(harnesses) != 1 || len(models) != 2 {
		t.Fatalf("StepFilterOptions got authors=%v harnesses=%v models=%v", authors, harnesses, models)
	}

	// Verify CollectOrgUsage reads pre-aggregated runs + usage_summary accurately.
	since := base.Add(-time.Hour)
	until := base.Add(time.Hour)
	snap, err := db.CollectOrgUsage(ctx, ownerP, since.UnixNano(), since.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Runs) != 1 || snap.Runs[0].TotalTokens != 2500 || len(snap.Runs[0].Models) != 2 || snap.Runs[0].Tools["read_file"].Errors != 1 || snap.Runs[0].Apps["Chrome"] != 1 {
		t.Fatalf("CollectOrgUsage mismatch: %+v", snap.Runs)
	}
}

func TestIncrementalSummaryEquivalenceUnderMixedAppends(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnsureSeed(ctx, "owner@example.com", nil); err != nil {
		t.Fatal(err)
	}
	ownerP, err := db.PrincipalForEmail(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 11, 23, 14, 0, 0, 0, time.UTC)
	runID := "bbbbbbbb-cccc-4ddd-8eee-000000000099"
	if err := db.InsertRun(ctx, ownerP, RunMeta{
		ID:         runID,
		OwnerEmail: "owner@example.com",
		Name:       "Incremental Rollup Parity",
		Visibility: contract.VisOrg,
		ScreenW:    1920,
		ScreenH:    1080,
		CreatedAt:  base.Format(time.RFC3339Nano),
		Prompt:     "Verify incremental summary accumulators",
		SessionID:  "sess-inc-1",
	}); err != nil {
		t.Fatal(err)
	}

	// Batch 1: initial session heartbeat + user_prompt + thought.
	if err := db.InsertTraceEvents(ctx, ownerP, []TraceEvent{
		{
			ID: runID + "-e1", RunID: runID, Kind: "session",
			Ts: base.Add(100 * time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: base.Add(100 * time.Millisecond).UnixNano(),
		},
		{
			ID: runID + "-e2", RunID: runID, Kind: "user_prompt",
			Ts: base.Add(500 * time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: base.Add(500 * time.Millisecond).UnixNano(),
			Text: "Optimize run summary writes", Harness: "antigravity", Model: "gemini-2.5-pro",
		},
		{
			ID: runID + "-e3", RunID: runID, Kind: "thought",
			Ts: base.Add(1500 * time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: base.Add(1500 * time.Millisecond).UnixNano(),
			Text: "Planning incremental accumulators", Harness: "antigravity", Model: "gemini-2.5-pro",
			InputTokens: 3200, CacheReadTokens: 1200, OutputTokens: 450, TotalTokens: 4850, DurationMS: 650,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Interleave batched frame indexing (screenshots + artifact + subagent branch).
	if err := db.IndexFrames(ctx, ownerP, runID, []FrameIndexInput{
		{Seq: 1, App: "Chrome", URL: "https://app.23step.com/app/runs", WindowTitle: "Runs", Description: "Initial runs list", NoteOrigin: "daemon", Hostname: "studio-m3"},
		{Seq: 2, App: "Cursor", WindowTitle: "run_summary.go", Description: "Editing summary", NoteOrigin: "daemon", Branch: "worker-1"},
		{Seq: contract.ArtifactSeqBase + 1, App: "Artifact", WindowTitle: "plan.md", NoteOrigin: "daemon"},
	}, true); err != nil {
		t.Fatal(err)
	}

	// Interleave command recordings (passing + failing + branched).
	durOk := 240
	exitOk := 0
	if _, err := db.RecordCommand(ctx, ownerP, CommandInput{
		RunID: runID, Command: "go test ./internal/tenant/...",
		StartedAt: base.Add(2 * time.Second).Format(time.RFC3339Nano), DurationMS: &durOk, ExitCode: &exitOk,
	}); err != nil {
		t.Fatal(err)
	}
	durFail := 910
	exitFail := 1
	if _, err := db.RecordCommand(ctx, ownerP, CommandInput{
		RunID: runID, Command: "go test ./internal/api/...", Branch: "worker-2",
		StartedAt: base.Add(3 * time.Second).Format(time.RFC3339Nano), DurationMS: &durFail, ExitCode: &exitFail,
	}); err != nil {
		t.Fatal(err)
	}

	// Batch 2 & 3: tool calls, tool results (including error), subagent branch events, and final response.
	if err := db.InsertTraceEvents(ctx, ownerP, []TraceEvent{
		{
			ID: runID + "-e4", RunID: runID, Kind: "tool_call",
			Ts: base.Add(4 * time.Second).Format(time.RFC3339Nano),
			TsUnix: base.Add(4 * time.Second).UnixNano(),
			Harness: "antigravity", Model: "gemini-2.5-pro",
			ToolName: "edit_file", Args: `{"path":"run_summary.go"}`,
			InputTokens: 900, OutputTokens: 180, TotalTokens: 1080, DurationMS: 95,
		},
		{
			ID: runID + "-e5", RunID: runID, Kind: "tool_result",
			Ts: base.Add(4200 * time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: base.Add(4200 * time.Millisecond).UnixNano(),
			ToolName: "edit_file", Status: "ok", Result: "1 replacement", DurationMS: 110,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, ownerP, []TraceEvent{
		{
			ID: runID + "-e6", RunID: runID, Kind: "tool_call",
			Ts: base.Add(5 * time.Second).Format(time.RFC3339Nano),
			TsUnix: base.Add(5 * time.Second).UnixNano(),
			Harness: "antigravity", Model: "gemini-2.5-flash",
			ToolName: "run_command", Args: `{"cmd":"curl localhost"}`,
			InputTokens: 400, OutputTokens: 60, TotalTokens: 460, DurationMS: 300,
		},
		{
			ID: runID + "-e7", RunID: runID, Kind: "tool_result",
			Ts: base.Add(5400 * time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: base.Add(5400 * time.Millisecond).UnixNano(),
			ToolName: "run_command", Status: "error", Result: "connection refused", DurationMS: 320,
		},
		{
			ID: runID + "-e7s", RunID: runID, Kind: "subagent",
			Ts: base.Add(5600 * time.Millisecond).Format(time.RFC3339Nano),
			TsUnix: base.Add(5600 * time.Millisecond).UnixNano(),
			Harness: "antigravity", Model: "gemini-2.5-flash",
			Text: "Spawned Browser QA subagent", InputTokens: 150, OutputTokens: 40, TotalTokens: 190, DurationMS: 80,
		},
		{
			ID: runID + "-e8", RunID: runID, Kind: "assistant_response",
			Ts: base.Add(6 * time.Second).Format(time.RFC3339Nano),
			TsUnix: base.Add(6 * time.Second).UnixNano(),
			Harness: "antigravity", Model: "gemini-2.5-pro",
			Text: "All incremental summary paths verified.",
			InputTokens: 4100, CacheReadTokens: 2000, OutputTokens: 310, TotalTokens: 6410, DurationMS: 520,
		},
	}); err != nil {
		t.Fatal(err)
	}

	incMeta, err := db.GetRun(ctx, ownerP, runID)
	if err != nil {
		t.Fatal(err)
	}
	since := base.Add(-time.Hour)
	until := base.Add(time.Hour)
	incUsage, err := db.CollectOrgUsage(ctx, ownerP, since.UnixNano(), since.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}

	// Force a full ground-truth recompute from child tables and assert 100% parity.
	if err := db.recomputeRunSummariesTx(ctx, db.sql, ownerP.OrgID, []string{runID}); err != nil {
		t.Fatalf("recomputeRunSummariesTx: %v", err)
	}
	fullMeta, err := db.GetRun(ctx, ownerP, runID)
	if err != nil {
		t.Fatal(err)
	}
	fullUsage, err := db.CollectOrgUsage(ctx, ownerP, since.UnixNano(), since.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(incMeta, fullMeta) {
		t.Fatalf("incremental RunMeta diverged from full recompute:\ninc:  %+v\nfull: %+v", incMeta, fullMeta)
	}
	if !reflect.DeepEqual(incUsage, fullUsage) {
		t.Fatalf("incremental CollectOrgUsage diverged from full recompute:\ninc:  %+v\nfull: %+v", incUsage, fullUsage)
	}
}
