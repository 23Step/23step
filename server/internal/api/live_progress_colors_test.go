package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestLiveProgressDotColorGreenRunningAndBlueDone(t *testing.T) {
	for _, pct := range []int{-5, 0, 10, 50, 90, 99} {
		if got := liveProgressDotColor(pct); got != "#34d399" {
			t.Fatalf("%d%% color = %q, want #34d399", pct, got)
		}
	}
	for _, pct := range []int{100, 120} {
		if got := liveProgressDotColor(pct); got != "#38bdf8" {
			t.Fatalf("%d%% color = %q, want #38bdf8", pct, got)
		}
	}
}

func TestResolveLiveDotColorStateColorsAndRedStates(t *testing.T) {
	if got := resolveLiveDotColor("starting", contract.StepStatusRunning, false, 10); got != "#facc15" {
		t.Fatalf("starting stage color = %q, want #facc15", got)
	}

	wantMid := liveProgressDotColor(42)
	for _, stage := range []string{"planning", "thinking", "tool", "command", "capturing", "analyzing", "subagent", "responding"} {
		if got := resolveLiveDotColor(stage, contract.StepStatusRunning, false, 42); got != wantMid {
			t.Fatalf("running stage %q at 42%% = %q, want %q", stage, got, wantMid)
		}
		// Unfinalized runs must never turn blue even if progress >= 100.
		if got := resolveLiveDotColor(stage, contract.StepStatusRunning, false, 100); got != "#34d399" {
			t.Fatalf("running stage %q at 100%% = %q, want #34d399", stage, got)
		}
	}

	// Error / failed / quota states must stay red regardless of progress.
	for _, tc := range []struct {
		stage, status string
		finalized     bool
		progress      int
	}{
		{"error", contract.StepStatusError, true, 100},
		{"failed", contract.StepStatusError, true, 100},
		{"error", contract.StepStatusError, false, 35},
		{"quota", contract.StepStatusQuotaExceeded, true, 100},
	} {
		if got := resolveLiveDotColor(tc.stage, tc.status, tc.finalized, tc.progress); got != "#f87171" {
			t.Fatalf("error state (%q, %q, finalized=%v) = %q, want #f87171", tc.stage, tc.status, tc.finalized, got)
		}
	}

	// Waiting for user / waiting for question must stay red regardless of progress.
	for _, tc := range []struct {
		stage, status string
		finalized     bool
		progress      int
	}{
		{"waiting_for_user", contract.StepStatusWaitingForUser, false, 12},
		{"waiting_for_user", contract.StepStatusWaitingForUser, false, 88},
		{"waiting_for_user", contract.StepStatusWaitingForUser, true, 100},
		{"waiting_for_question", "waiting_for_question", false, 50},
	} {
		if got := resolveLiveDotColor(tc.stage, tc.status, tc.finalized, tc.progress); got != "#ef4444" {
			t.Fatalf("waiting state (%q, %q, finalized=%v) = %q, want #ef4444", tc.stage, tc.status, tc.finalized, got)
		}
	}

	if got := resolveLiveDotColor("completed", contract.StepStatusCompleted, true, 100); got != "#38bdf8" {
		t.Fatalf("completed color = %q, want #38bdf8", got)
	}
	if got := resolveLiveDotColor("stopped", contract.StepStatusStoppedByUser, true, 100); got != "#38bdf8" {
		t.Fatalf("stopped color = %q, want #38bdf8", got)
	}
	if got := resolveLiveDotColor("starting", contract.StepStatusCompleted, true, 100); got != "#38bdf8" {
		t.Fatalf("finalized starting color = %q, want #38bdf8", got)
	}
}

func TestLiveSnapshotDotColorFollowsStateLifecycle(t *testing.T) {
	ts := newTestServer(t)

	// Start a bare run -> stage is "starting" -> yellow (#facc15).
	createRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Progress color run","prompt":"Build API endpoint"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatal(err)
	}

	snapOne := func(runID string) LiveAgent {
		t.Helper()
		res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
		var snap livePayload
		if err := decodeJSON(t, res, &snap); err != nil {
			t.Fatal(err)
		}
		for _, a := range snap.Agents {
			if a.RunID == runID {
				return a
			}
		}
		t.Fatalf("run %s not found in live snapshot", runID)
		return LiveAgent{}
	}

	ag1 := snapOne(created.RunID)
	if ag1.Stage != "starting" || ag1.StageColor != "#facc15" {
		t.Fatalf("initial stage=%q stage_color=%q, want starting / #facc15", ag1.Stage, ag1.StageColor)
	}

	// Emit a tool_call via OTLP (previously amber #fbbf24) with high AI plan progress (4/5 steps done -> ~80%+).
	nowNS := uint64(time.Now().UnixNano())
	otlpReq := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: created.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{2, 3, 4, 5, 6, 7, 8, 9},
					Name:              "gen_ai.client.hook.PreToolUse",
					StartTimeUnixNano: nowNS,
					EndTimeUnixNano:   nowNS + uint64(time.Second),
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "PreToolUse"}}},
						{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "TodoWrite"}}},
						{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: `{"todos":[{"content":"a","status":"completed"},{"content":"b","status":"completed"},{"content":"c","status":"completed"},{"content":"d","status":"completed"},{"content":"e","status":"in_progress"}]}`}}},
					},
				}},
			}},
		}},
	}
	rawOTLP, err := protojson.Marshal(otlpReq)
	if err != nil {
		t.Fatal(err)
	}
	otlpRes := authed(t, ts, http.MethodPost, "/v1/traces", string(rawOTLP))
	readBody(t, otlpRes)
	if otlpRes.StatusCode != http.StatusOK {
		t.Fatalf("otlp status = %d", otlpRes.StatusCode)
	}

	ag2 := snapOne(created.RunID)
	if ag2.Stage != "tool" {
		t.Fatalf("expected stage=tool, got %q", ag2.Stage)
	}
	if ag2.Progress <= ag1.Progress {
		t.Fatalf("expected progress to advance after 4/5 todos: %d -> %d", ag1.Progress, ag2.Progress)
	}
	if ag2.StageColor != liveProgressDotColor(ag2.Progress) {
		t.Fatalf("tool stage_color = %q, want progress color %q for %d%% (not stage-specific amber)", ag2.StageColor, liveProgressDotColor(ag2.Progress), ag2.Progress)
	}
	if ag2.StageColor == "#fbbf24" || ag2.StageColor == "#a78bfa" {
		t.Fatalf("tool stage must not use legacy stage color, got %q", ag2.StageColor)
	}

	// Finalize with error -> must be red (#f87171).
	finRes := authed(t, ts, http.MethodPost, fmt.Sprintf("/runs/%s/finalize", created.RunID), `{"outcome":"error","outcome_detail":"build failed"}`)
	readBody(t, finRes)
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize status = %d", finRes.StatusCode)
	}
	agErr := snapOne(created.RunID)
	if agErr.StageColor != "#f87171" {
		t.Fatalf("errored finalized run stage_color = %q, want #f87171", agErr.StageColor)
	}

	// Start a second run and finalize cleanly -> must be blue (#38bdf8).
	createRes2 := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Completed color run","prompt":"Run tests"}`)
	var created2 contract.CreateRunResponse
	if err := decodeJSON(t, createRes2, &created2); err != nil {
		t.Fatal(err)
	}
	finRes2 := authed(t, ts, http.MethodPost, fmt.Sprintf("/runs/%s/finalize", created2.RunID), `{"outcome":"completed"}`)
	readBody(t, finRes2)
	agDone := snapOne(created2.RunID)
	if agDone.StageColor != "#38bdf8" {
		t.Fatalf("completed run stage_color = %q, want #38bdf8", agDone.StageColor)
	}
}
