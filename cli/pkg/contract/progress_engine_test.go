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

	// 5. DisableAIEstimates falls back to rough estimate (dashboard or telemetry) and strips plan ticks.
	roughActive := ComputeLiveProgress(ProgressInput{
		Stage:              "running_tool",
		ThinkingLevel:      "medium",
		Model:              "claude-sonnet-4-6",
		Harness:            "claude-code",
		DurationMS:         35_000,
		ThoughtCount:       4,
		LogicalToolCount:   8,
		PlanTotal:          5,
		PlanDone:           4,
		PlanActive:         1,
		PlanStepTitle:      "Finish",
		HasAIEstimate:      true,
		AIEstimatePct:      88,
		AIEstimatedSteps:   10,
		LatestNote:         "[progress: 90%]",
		HasHubEstimate:     true,
		HubEstimate:        LiveRunEstimate{Pct: 91, EstSteps: 9},
		DisableAIEstimates: true,
		Calibration:        heavyHistory,
	})
	if roughActive.Source != "dashboard" || roughActive.PlanTotal != 0 || roughActive.PlanDone != 0 {
		t.Fatalf("expected rough dashboard estimate without plan ticks, got %+v", roughActive)
	}
	if roughActive.Progress >= 75 {
		t.Fatalf("expected rough active progress to ignore 88-91%% agent estimates, got %d%%", roughActive.Progress)
	}
	roughCold := ComputeLiveProgress(ProgressInput{
		Stage:              "running_tool",
		ThinkingLevel:      "medium",
		DurationMS:         12_000,
		ThoughtCount:       1,
		LogicalToolCount:   2,
		PlanTotal:          4,
		PlanDone:           3,
		HasAIEstimate:      true,
		AIEstimatePct:      82,
		DisableAIEstimates: true,
	})
	if roughCold.Source != "telemetry" || roughCold.PlanTotal != 0 || !strings.HasPrefix(roughCold.Detail, "Rough estimate from ") {
		t.Fatalf("expected rough telemetry estimate without calibration, got %+v", roughCold)
	}
	roughWaiting := ComputeLiveProgress(ProgressInput{
		Stage:              "waiting_for_user",
		ThinkingLevel:      "medium",
		DurationMS:         25_000,
		ThoughtCount:       2,
		LogicalToolCount:   4,
		PlanTotal:          4,
		PlanDone:           2,
		DisableAIEstimates: true,
	})
	if roughWaiting.Source != "telemetry" || roughWaiting.PlanTotal != 0 || roughWaiting.Label != "Waiting for your answer" {
		t.Fatalf("expected rough waiting label without step count, got %+v", roughWaiting)
	}
	roughFinal := ComputeLiveProgress(ProgressInput{
		Finalized:          true,
		PlanTotal:          4,
		HasAIEstimate:      true,
		DisableAIEstimates: true,
	})
	if roughFinal.Source != "telemetry" || roughFinal.PlanTotal != 0 || roughFinal.Progress != 100 {
		t.Fatalf("expected finalized rough estimate without ai_plan source, got %+v", roughFinal)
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

func TestNormalizeAndResolveThinkingLevelAcrossHarnesses(t *testing.T) {
	normCases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"xhigh", "high"},
		{"XHIGH", "high"},
		{"extra-high", "high"},
		{"Extra High", "high"},
		{"REASONING_EFFORT_XHIGH", "high"},
		{"max", "high"},
		{"ultrathink", "high"},
		{"high", "high"},
		{"medium", "medium"},
		{"med", "medium"},
		{"auto", "medium"},
		{"adaptive", "medium"},
		{"low", "low"},
		{"minimal", "low"},
		{"min", "low"},
		{"none", "low"},
		{"off", "low"},
		{"disabled", "low"},
		{"no-thinking", "low"},
		{"thinking_off", "low"},
		{"0", "low"},
		{"1", "low"},
		{"2", "medium"},
		{"3", "high"},
		{"4", "high"},
		// Substring trap checks: "gemini" contains "min", "allow" contains "low", "gpt-4" has version digit "4".
		{"gemini", ""},
		{"allow", ""},
		{"gpt-4", ""},
	}
	for _, tc := range normCases {
		if got := NormalizeThinkingLevel(tc.raw); got != tc.want {
			t.Errorf("NormalizeThinkingLevel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	resolveCases := []struct {
		name         string
		explicit     string
		model        string
		thoughtCount int
		thoughtRunes int
		outTokens    int64
		wantLevel    string
		wantLabel    string
	}{
		// Antigravity / Gemini
		{"agy neon xhigh", "", "gemini-4-neon-xhigh", 0, 0, 0, "high", "High"},
		{"agy neon display extra high", "", "Gemini 4 Neon Extra High", 0, 0, 0, "high", "High"},
		{"agy neon display parens xhigh", "", "Gemini 4 Neon (XHigh)", 0, 0, 0, "high", "High"},
		{"agy hydrogen tiered high", "", "gemini-4-hydrogen-tiered-high", 0, 0, 0, "high", "High"},
		{"agy carbon medium stays medium under high volume", "", "gemini-4-carbon-medium", 12, 9000, 9000, "medium", "Medium"},
		{"agy carbon low stays low under high volume", "", "gemini-4-carbon-low", 12, 9000, 9000, "low", "Low"},
		{"agy carbon minimal", "", "gemini-4-carbon-minimal", 2, 500, 300, "low", "Low"},
		{"agy carbon none", "", "gemini-4-carbon-none", 0, 0, 0, "low", "Low"},
		{"agy bare neon low volume", "", "gemini-4-neon", 0, 0, 0, "medium", "Medium"},
		{"agy bare neon higher volume", "", "gemini-4-neon", 2, 400, 600, "high", "High"},
		// Claude Code
		{"claude opus default high", "", "claude-opus-5-5", 0, 0, 0, "high", "High"},
		{"claude opus explicit medium", "medium", "claude-opus-5-5", 8, 5000, 6000, "medium", "Medium"},
		{"claude opus explicit low", "low", "claude-opus-5-5", 8, 5000, 6000, "low", "Low"},
		{"claude opus explicit max", "max", "claude-opus-5-5", 0, 0, 0, "high", "High"},
		{"claude opus slug medium overrides family", "", "claude-opus-5-5-medium", 0, 0, 0, "medium", "Medium"},
		{"claude opus slug low overrides family", "", "Claude Opus 4.6 (Low)", 0, 0, 0, "low", "Low"},
		{"claude sonnet explicit xhigh", "xhigh", "claude-sonnet-4-6", 0, 0, 0, "high", "High"},
		{"claude sonnet slug max", "", "claude-sonnet-4-6-max", 0, 0, 0, "high", "High"},
		{"claude haiku explicit high", "high", "claude-haiku-4-5", 0, 0, 0, "high", "High"},
		{"claude haiku default low", "", "claude-haiku-4-5", 1, 100, 200, "low", "Low"},
		// Codex / OpenAI
		{"codex gpt-6-luna explicit xhigh", "xhigh", "gpt-6-luna", 0, 0, 0, "high", "High"},
		{"codex gpt-6-luna explicit low", "low", "gpt-6-luna", 10, 5000, 5000, "low", "Low"},
		{"codex gpt-6-luna explicit minimal", "minimal", "gpt-6-luna", 0, 0, 0, "low", "Low"},
		{"codex gpt-6-luna explicit none", "none", "gpt-6-luna", 0, 0, 0, "low", "Low"},
		{"codex slug xhigh", "", "gpt-5.2-codex-xhigh", 0, 0, 0, "high", "High"},
		{"codex slug max", "", "gpt-5.1-codex-max", 0, 0, 0, "high", "High"},
		{"codex slug max-medium trailing wins", "", "gpt-5.1-codex-max-medium", 0, 0, 0, "medium", "Medium"},
		{"codex slug max-low trailing wins", "", "gpt-5.1-codex-max-low", 0, 0, 0, "low", "Low"},
		{"codex mini-high trailing wins", "", "gpt-5.1-codex-mini-high", 0, 0, 0, "high", "High"},
		{"o3-mini default high", "", "o3-mini", 0, 0, 0, "high", "High"},
		{"o3-mini-low overrides family", "", "o3-mini-low", 0, 0, 0, "low", "Low"},
		{"o4-mini-medium overrides family", "", "o4-mini-medium", 0, 0, 0, "medium", "Medium"},
		// Cursor / Grok / DeepSeek / prefix safety
		{"grok xhigh fast skips fast", "", "grok-4.7-xhigh-fast", 0, 0, 0, "high", "High"},
		{"cursor sonnet high thinking", "", "claude-4.5-sonnet-high-thinking", 0, 0, 0, "high", "High"},
		{"deepseek-chat not matched by deep", "", "deepseek-chat", 0, 0, 0, "medium", "Medium"},
		{"deepseek-r1 high", "", "deepseek-r1", 0, 0, 0, "high", "High"},
		{"deepseek-reasoner high", "", "deepseek-reasoner", 0, 0, 0, "high", "High"},
		{"prefix med-palm not treated as medium suffix", "", "med-palm-2", 6, 3000, 5000, "high", "High"},
		{"no-thinking suffix low", "", "qwen-3-no-thinking", 0, 0, 0, "low", "Low"},
	}
	for _, tc := range resolveCases {
		t.Run(tc.name, func(t *testing.T) {
			gotLvl, gotLbl := ResolveThinkingLevel(tc.explicit, tc.model, tc.thoughtCount, tc.thoughtRunes, tc.outTokens)
			if gotLvl != tc.wantLevel || gotLbl != tc.wantLabel {
				t.Fatalf("ResolveThinkingLevel(%q, %q, %d, %d, %d) = (%q, %q), want (%q, %q)",
					tc.explicit, tc.model, tc.thoughtCount, tc.thoughtRunes, tc.outTokens,
					gotLvl, gotLbl, tc.wantLevel, tc.wantLabel)
			}
		})
	}
}
