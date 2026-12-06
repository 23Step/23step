package localserver

import (
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestLiveProgressDotColorGreenRunningAndBlueDone(t *testing.T) {
	for _, pct := range []int{-10, 0, 10, 50, 90, 99} {
		if got := liveProgressDotColor(pct); got != "#34d399" {
			t.Fatalf("%d%% color = %q, want #34d399", pct, got)
		}
	}
	for _, pct := range []int{100, 150} {
		if got := liveProgressDotColor(pct); got != "#38bdf8" {
			t.Fatalf("%d%% color = %q, want #38bdf8", pct, got)
		}
	}
}

func TestResolveLiveDotColorStateColorsAndRedStates(t *testing.T) {
	if got := resolveLiveDotColor("starting", contract.StepStatusRunning, false, 10); got != "#facc15" {
		t.Fatalf("starting stage color = %q, want #facc15", got)
	}

	wantMid := liveProgressDotColor(45)
	for _, stage := range []string{"reading_prompt", "thinking", "running_tool", "command", "capturing", "synthesizing", "responding"} {
		if got := resolveLiveDotColor(stage, contract.StepStatusRunning, false, 45); got != wantMid {
			t.Fatalf("running stage %q at 45%% = %q, want %q", stage, got, wantMid)
		}
	}

	// Error / failed / quota states must stay red regardless of progress.
	for _, tc := range []struct {
		stage, status string
		finalized     bool
		progress      int
	}{
		{"failed", contract.StepStatusError, true, 100},
		{"error", contract.StepStatusError, true, 100},
		{"error", contract.StepStatusError, false, 40},
		{"quota", contract.StepStatusQuotaExceeded, true, 100},
	} {
		if got := resolveLiveDotColor(tc.stage, tc.status, tc.finalized, tc.progress); got != "#f87171" {
			t.Fatalf("error state (%q, %q, finalized=%v) = %q, want #f87171", tc.stage, tc.status, tc.finalized, got)
		}
	}

	// Waiting for question / waiting for user must stay red regardless of progress.
	for _, tc := range []struct {
		stage, status string
		finalized     bool
		progress      int
	}{
		{"waiting_for_user", contract.StepStatusWaitingForUser, false, 15},
		{"waiting_for_user", contract.StepStatusWaitingForUser, false, 85},
		{"waiting_for_user", contract.StepStatusWaitingForUser, true, 100},
		{"waiting_for_question", "waiting_for_question", false, 50},
	} {
		if got := resolveLiveDotColor(tc.stage, tc.status, tc.finalized, tc.progress); got != "#ef4444" {
			t.Fatalf("waiting state (%q, %q, finalized=%v) = %q, want #ef4444", tc.stage, tc.status, tc.finalized, got)
		}
	}

	// Finalized normal / stopped runs transition to sky blue (100%).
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
