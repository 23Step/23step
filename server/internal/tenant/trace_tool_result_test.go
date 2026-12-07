package tenant

import (
	"context"
	"testing"
)

func TestInsertTraceEventsHydratesEmptyToolResultBySpanID(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID:         "run-tr-hydrate",
		OwnerEmail: owner.Email,
		Visibility: "private",
		CreatedAt:  "2026-11-22T12:00:00Z",
		Prompt:     "Inspect MCP return values",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Initial PostToolUse arrives before transcript flush: empty Result, accurate Ts + DurationMS + Args.
	initial := []TraceEvent{
		{
			ID:         "ev-call-1",
			RunID:      "run-tr-hydrate",
			Kind:       "tool_call",
			Ts:         "2026-11-22T12:00:01Z",
			TsUnix:     1795348801_000000000,
			ToolName:   "call_mcp_tool",
			Args:       `{"Arguments":{"step_id":"abc"},"ServerName":"23step","ToolName":"get_step_summary"}`,
			SpanID:     "span-call-1",
			Status:     "ok",
			Model:      "gemini-4-carbon",
		},
		{
			ID:         "ev-res-1",
			RunID:      "run-tr-hydrate",
			Kind:       "tool_result",
			Ts:         "2026-11-22T12:00:03Z",
			TsUnix:     1795348803_000000000,
			DurationMS: 1850,
			ToolName:   "call_mcp_tool",
			Args:       `{"Arguments":{"step_id":"abc"},"ServerName":"23step","ToolName":"get_step_summary"}`,
			Result:     "",
			SpanID:     "span-res-1",
			Status:     "ok",
			Model:      "gemini-4-carbon",
		},
		{
			ID:         "ev-call-2",
			RunID:      "run-tr-hydrate",
			Kind:       "tool_call",
			Ts:         "2026-11-22T12:00:04Z",
			TsUnix:     1795348804_000000000,
			ToolName:   "read_file",
			Args:       `{"Path":"README.md"}`,
			SpanID:     "span-call-2",
			Status:     "ok",
		},
	}
	if err := db.InsertTraceEvents(ctx, owner, initial); err != nil {
		t.Fatal(err)
	}

	// 2. Hydrated PostToolUse arrives later (on PostInvocation) sharing SpanID, with populated Result.
	backfill := []TraceEvent{
		{
			ID:       "ev-res-1-hydrated",
			RunID:    "run-tr-hydrate",
			Kind:     "tool_result",
			Ts:       "2026-11-22T12:00:06Z",
			TsUnix:   1795348806_000000000,
			ToolName: "call_mcp_tool",
			Result:   "# Run Manifest\nrun: abc | status: completed | sentinel_return_payload",
			SpanID:   "span-res-1",
			Status:   "ok",
		},
	}
	if err := db.InsertTraceEvents(ctx, owner, backfill); err != nil {
		t.Fatal(err)
	}

	// 3. A late duplicate empty event with the same SpanID must NOT wipe out the hydrated Result.
	lateEmpty := []TraceEvent{
		{
			ID:       "ev-res-1-late-empty",
			RunID:    "run-tr-hydrate",
			Kind:     "tool_result",
			Ts:       "2026-11-22T12:00:07Z",
			TsUnix:   1795348807_000000000,
			ToolName: "call_mcp_tool",
			Result:   "",
			SpanID:   "span-res-1",
			Status:   "ok",
		},
	}
	if err := db.InsertTraceEvents(ctx, owner, lateEmpty); err != nil {
		t.Fatal(err)
	}

	got, err := db.ListTraceEvents(ctx, owner.OrgID, "run-tr-hydrate")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("len(events) = %d, want 3: %+v", len(got), got)
	}
	// Chronological order must remain: call 1 -> result 1 (at t=03s) -> call 2 (at t=04s).
	if got[1].ID != "ev-res-1" || got[1].Kind != "tool_result" {
		t.Fatalf("events[1] = %+v, want hydrated ev-res-1 in original chronological slot", got[1])
	}
	if got[1].Result != "# Run Manifest\nrun: abc | status: completed | sentinel_return_payload" {
		t.Fatalf("events[1].Result = %q, want hydrated return payload", got[1].Result)
	}
	if got[1].DurationMS != 1850 {
		t.Fatalf("events[1].DurationMS = %d, want preserved 1850", got[1].DurationMS)
	}

	// FTS index must also find the hydrated Result text.
	found, err := db.ListSteps(ctx, owner, StepFilter{Query: "sentinel_return_payload", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].ID != "run-tr-hydrate" {
		t.Fatalf("FTS search after tool_result hydration = %+v, want [run-tr-hydrate]", found)
	}
}
