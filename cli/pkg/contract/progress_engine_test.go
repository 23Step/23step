package contract

import (
	"strings"
	"testing"
)

func TestComputeLiveProgressSignalsAndSurvivalCalibration(t *testing.T) {
	// 1. Idle run with 0 telemetry must not drift to high % from wall-clock time alone.
	idle := ComputeLiveProgress(ProgressInput{
		Stage:         "reading_prompt",
		ThinkingLevel: "medium",
		Prompt:        "Refactor the billing dashboard and add unit tests across modules",
		DurationMS:    180_000,
	})
	if idle.Progress > 20 {
		t.Fatalf("expected stalled 0-action run to stay <=20%%, got %d%% (%+v)", idle.Progress, idle)
	}

	// 2. Cold-start realistic pacing: 1st tool call does NOT jump to 52%.
	earlyTool := ComputeLiveProgress(ProgressInput{
		Stage:            "running_tool",
		ThinkingLevel:    "medium",
		Prompt:           "Implement multi-signal progress calibration and verify with tests",
		DurationMS:       4000,
		ThoughtCount:     1,
		LogicalToolCount: 1,
	})
	if earlyTool.Progress < 18 || earlyTool.Progress > 34 {
		t.Fatalf("expected 1st tool call to stay in realistic early range [18..34], got %d%%", earlyTool.Progress)
	}

	// 3. Dashboard calibration shifts expectations upward for heavier workspaces and smoothly adapts on marathon runs.
	heavyHistory := make([]ProgressSample, 0, 16)
	for i := 0; i < 16; i++ {
		heavyHistory = append(heavyHistory, ProgressSample{
			Model:      "claude-sonnet-4-6",
			Harness:    "claude-code",
			WorkSteps:  48 + (i%5)*8,
			DurationMS: 180_000 + int64(i)*7000,
		})
	}
	coldMid := ComputeLiveProgress(ProgressInput{
		Stage:            "running_tool",
		ThinkingLevel:    "medium",
		Model:            "claude-sonnet-4-6",
		Harness:          "claude-code",
		Prompt:           "Add dashboard filter",
		DurationMS:       35_000,
		ThoughtCount:     4,
		LogicalToolCount: 8,
	})
	calMid := ComputeLiveProgress(ProgressInput{
		Stage:            "running_tool",
		ThinkingLevel:    "medium",
		Model:            "claude-sonnet-4-6",
		Harness:          "claude-code",
		Prompt:           "Add dashboard filter",
		DurationMS:       35_000,
		ThoughtCount:     4,
		LogicalToolCount: 8,
		Calibration:      heavyHistory,
	})
	if calMid.Source != "dashboard" {
		t.Fatalf("expected source=dashboard, got %q", calMid.Source)
	}
	if calMid.ExpectedSteps <= coldMid.ExpectedSteps+15 {
		t.Fatalf("expected dashboard calibration to raise ExpectedSteps substantially: cold=%d cal=%d", coldMid.ExpectedSteps, calMid.ExpectedSteps)
	}
	if calMid.Progress >= coldMid.Progress {
		t.Fatalf("expected heavy dashboard history to lower premature %% at 12 steps: cold=%d%% cal=%d%%", coldMid.Progress, calMid.Progress)
	}
	if !strings.Contains(calMid.Detail, "Claude Sonnet dashboard runs") {
		t.Fatalf("expected model-specific dashboard detail, got %q", calMid.Detail)
	}

	marathon := ComputeLiveProgress(ProgressInput{
		Stage:            "running_tool",
		ThinkingLevel:    "medium",
		Model:            "claude-sonnet-4-6",
		DurationMS:       220_000,
		ThoughtCount:     25,
		LogicalToolCount: 40,
		Calibration:      heavyHistory,
	})
	if marathon.ExpectedSteps <= 65 || marathon.Progress >= 95 {
		t.Fatalf("expected survival tail conditioning past 65 steps: expected=%d prog=%d%%", marathon.ExpectedSteps, marathon.Progress)
	}

	// 4. Waiting for user pauses ceiling and ETA.
	waiting := ComputeLiveProgress(ProgressInput{
		Stage:            "waiting_for_user",
		ThinkingLevel:    "medium",
		DurationMS:       25_000,
		ThoughtCount:     2,
		LogicalToolCount: 4,
		PlanTotal:        4,
		PlanDone:         1,
		PlanActive:       1,
	})
	if waiting.ProgressCeiling != waiting.Progress || waiting.ETASeconds != 0 || waiting.Label != "Step 2/4 · waiting for user" {
		t.Fatalf("unexpected waiting_for_user estimate: %+v", waiting)
	}
}

func TestSummarizeProgressTracesHandlesLocalCommandsAndPlans(t *testing.T) {
	sum := SummarizeProgressTraces([]TraceEvent{
		{Kind: "thought", Text: "Scoping change [est: ~10 steps, ~45s]"},
		{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"main.go"}`},
		{Kind: "tool_result", ToolName: "edit_file", Status: "ok"},
		{Kind: "command", Text: "go test ./...", Status: "exit=1"},
		{Kind: "command", Text: "go test ./...", Status: "ok"},
		{Kind: "tool_call", ToolName: "update_steps", Args: `{"steps":[{"title":"Edit","status":"done"},{"title":"Test","status":"in_progress"},{"title":"Commit","status":"pending"}]}`},
		{Kind: "assistant_response", Text: "All done."},
	}, nil)

	if sum.ThoughtCount != 1 || sum.LogicalTools != 2 || sum.CommandCount != 2 {
		t.Fatalf("unexpected counts: %+v", sum)
	}
	if sum.EditCount != 1 || sum.VerifyCount != 2 || !sum.LastVerifyPassed || sum.LastActionFailed {
		t.Fatalf("unexpected edit/verify summary: %+v", sum)
	}
	if !sum.HasAIEstimate || sum.AIEstimate.EstimatedSteps != 10 || sum.AIEstimate.EstimatedSeconds != 45 {
		t.Fatalf("unexpected AI estimate: %+v", sum.AIEstimate)
	}
	if !sum.Plan.Valid || sum.Plan.Total != 3 || sum.Plan.Done != 1 || sum.Plan.ActiveTitle != "Test" {
		t.Fatalf("unexpected plan progress: %+v", sum.Plan)
	}
	if !sum.HasResponse {
		t.Fatalf("expected HasResponse=true")
	}
}
