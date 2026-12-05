package localserver

import (
	"strconv"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
)

func parseHexRGB(t *testing.T, hex string) (int, int, int) {
	t.Helper()
	s := strings.TrimPrefix(hex, "#")
	if len(s) != 6 {
		t.Fatalf("invalid hex color %q", hex)
	}
	r, err1 := strconv.ParseInt(s[0:2], 16, 64)
	g, err2 := strconv.ParseInt(s[2:4], 16, 64)
	b, err3 := strconv.ParseInt(s[4:6], 16, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatalf("failed to parse hex color %q", hex)
	}
	return int(r), int(g), int(b)
}

func TestLiveProgressDotColorBlueToGreen(t *testing.T) {
	if got := liveProgressDotColor(0); got != "#3b82f6" {
		t.Fatalf("0%% color = %q, want #3b82f6", got)
	}
	if got := liveProgressDotColor(-10); got != "#3b82f6" {
		t.Fatalf("-10%% color = %q, want #3b82f6", got)
	}
	if got := liveProgressDotColor(100); got != "#34d399" {
		t.Fatalf("100%% color = %q, want #34d399", got)
	}
	if got := liveProgressDotColor(150); got != "#34d399" {
		t.Fatalf("150%% color = %q, want #34d399", got)
	}

	c10 := liveProgressDotColor(10)
	c50 := liveProgressDotColor(50)
	c90 := liveProgressDotColor(90)
	if c10 == c50 || c50 == c90 || c10 == c90 {
		t.Fatalf("expected distinct progress colors, got 10%%=%s 50%%=%s 90%%=%s", c10, c50, c90)
	}
	_, g10, b10 := parseHexRGB(t, c10)
	_, g50, b50 := parseHexRGB(t, c50)
	_, g90, b90 := parseHexRGB(t, c90)
	if b10 <= g10 {
		t.Fatalf("10%% color %s should lean blue (b=%d > g=%d)", c10, b10, g10)
	}
	if g90 <= b90 {
		t.Fatalf("90%% color %s should lean green (g=%d > b=%d)", c90, g90, b90)
	}
	if g50 <= g10 || b50 >= b10 {
		t.Fatalf("50%% color %s should transition from blue toward green compared to 10%% %s", c50, c10)
	}
}

func TestResolveLiveDotColorIgnoresRunningStagesAndPreservesRedStates(t *testing.T) {
	wantMid := liveProgressDotColor(45)
	for _, stage := range []string{"starting", "reading_prompt", "thinking", "running_tool", "command", "capturing", "synthesizing", "responding"} {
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

	// Finalized normal / stopped runs end at emerald green (100%).
	if got := resolveLiveDotColor("completed", contract.StepStatusCompleted, true, 100); got != "#34d399" {
		t.Fatalf("completed color = %q, want #34d399", got)
	}
	if got := resolveLiveDotColor("stopped", contract.StepStatusStoppedByUser, true, 100); got != "#34d399" {
		t.Fatalf("stopped color = %q, want #34d399", got)
	}
}
