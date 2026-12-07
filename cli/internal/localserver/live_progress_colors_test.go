package localserver

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/coder/websocket"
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

func TestBuildLiveSnapshotRetainsOpenRunBeyondRecentLimit(t *testing.T) {
	srv, err := New(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ctx := context.Background()
	openRun, _, err := srv.Store().CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID: "sess-long-running",
		Prompt:    "Long-running open task",
		RunName:   "Long-running open task",
	})
	if err != nil {
		t.Fatalf("create open run: %v", err)
	}

	// Create 35 newer finalized runs so openRun falls outside ListRuns(Limit: 30).
	for i := 0; i < 35; i++ {
		r, _, err := srv.Store().CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID: fmt.Sprintf("sess-newer-%d", i),
			Prompt:    fmt.Sprintf("Newer finished run %d", i),
			RunName:   fmt.Sprintf("Finished %d", i),
		})
		if err != nil {
			t.Fatalf("create newer run %d: %v", i, err)
		}
		if _, err := srv.Store().FinalizeRun(ctx, r.ID, contract.FinalizeRequest{
			Outcome: contract.StepStatusCompleted,
			Status:  contract.StepStatusCompleted,
		}); err != nil {
			t.Fatalf("finalize newer run %d: %v", i, err)
		}
	}

	snap, err := srv.buildLiveSnapshot(ctx, "http://127.0.0.1:8787")
	if err != nil {
		t.Fatalf("buildLiveSnapshot: %v", err)
	}
	var found *LiveAgent
	for i := range snap.Agents {
		if snap.Agents[i].RunID == openRun.ID {
			found = &snap.Agents[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected open run %s to remain in live snapshot beyond 30 newer runs (got %d agents)", openRun.ID, len(snap.Agents))
	}
	if !found.Running || found.Finalized {
		t.Fatalf("expected open run %s to be running=true finalized=false, got running=%v finalized=%v", openRun.ID, found.Running, found.Finalized)
	}
	if found.StageColor == "#38bdf8" {
		t.Fatalf("expected open run %s not to have blue done color, got %q", openRun.ID, found.StageColor)
	}
}

func TestWebLiveWidgetReopenClearsBlueStateInChrome(t *testing.T) {
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	srv, err := New(Config{DataDir: t.TempDir(), Version: "test-reopen-blue"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ws := startAndConnectTourChrome(t, chrome, ts.URL+"/")
	defer ws.Close(websocket.StatusNormalClosure, "")
	waitTourJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized())`)

	// Start run -> finalize (blinks blue + latches 100%) -> reopen (must reset to green, progress <= 96, hide done popup).
	evalTourJS(t, ws, `(function(){
		var realNow = Date.now.bind(Date);
		window.__reopenClockOffsetMs = 0;
		Date.now = function() { return realNow() + window.__reopenClockOffsetMs; };
		window.__agentDock.apply({
			reason: "run_started",
			run_id: "w-reopen",
			show_progress_bar: true,
			agents: [{
				run_id: "w-reopen",
				label: "Push and merge",
				prompt: "push and merge",
				visibility: "private",
				is_mine: true,
				running: true,
				finalized: false,
				progress: 48,
				progress_ceiling: 62,
				stage: "running_tool",
				stage_label: "Running command",
				token_summary: "1.2k tokens",
				duration_label: "90s",
				step_url: "/s/w-reopen"
			}]
		});
		window.__reopenClockOffsetMs += 2600;
		window.__agentDock.apply({
			reason: "run_completed",
			run_id: "w-reopen",
			show_progress_bar: true,
			agents: [{
				run_id: "w-reopen",
				label: "Push and merge",
				prompt: "push and merge",
				visibility: "private",
				is_mine: true,
				running: false,
				finalized: true,
				progress: 100,
				status: "completed",
				status_label: "Completed",
				stage: "completed",
				stage_label: "Completed",
				token_summary: "1.5k tokens",
				duration_label: "95s",
				step_url: "/s/w-reopen"
			}]
		});
		return "ok";
	})()`)
	waitTourJS(t, ws, `!!document.querySelector('[data-rail-section="private"] [data-run-id="w-reopen"] .agent-dot.is-flash-blue')`)

	evalTourJS(t, ws, `(function(){
		window.__agentDock.apply({
			reason: "run_updated",
			run_id: "w-reopen",
			show_progress_bar: true,
			agents: [{
				run_id: "w-reopen",
				label: "Push and merge",
				prompt: "push and merge",
				visibility: "private",
				is_mine: true,
				running: true,
				finalized: false,
				progress: 72,
				progress_ceiling: 84,
				stage: "running_tool",
				stage_label: "Running gh run view",
				token_summary: "2.1k tokens",
				duration_label: "580s",
				step_url: "/s/w-reopen"
			}]
		});
		var toggle = document.querySelector("[data-dock-toggle]");
		if (toggle && document.querySelector("[data-agent-dock]").getAttribute("data-expanded") !== "true") toggle.click();
		return "ok";
	})()`)
	waitTourJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-section="private"] [data-run-id="w-reopen"] .agent-dot');
		var row = document.querySelector('[data-agent-row="w-reopen"]');
		var pctEl = document.querySelector('[data-agent-pct="w-reopen"]');
		var pop = document.querySelector("[data-shot-pop]");
		if (!rDot || !row || !pctEl) return false;
		if (rDot.classList.contains("is-done") || rDot.classList.contains("is-flash-blue")) return false;
		if (row.classList.contains("is-flash-blue")) return false;
		if (pop && !pop.hidden && pop.getAttribute("data-flash-kind") === "done") return false;
		var pct = parseInt(pctEl.textContent, 10);
		if (!(pct >= 72 && pct <= 96)) return false;
		var m = getComputedStyle(rDot).backgroundColor.match(/\d+/g) || [];
		return Number(m[1] || 0) > Number(m[0] || 0) && Number(m[1] || 0) > Number(m[2] || 0);
	})()`)

	// Also verify synthetic disappearance -> reappearance clears blue flash and stays green.
	evalTourJS(t, ws, `window.__agentDock.apply({ reason: "poll", show_progress_bar: true, agents: [] }); "ok"`)
	waitTourJS(t, ws, `!!document.querySelector('[data-rail-section="private"] [data-run-id="w-reopen"] .agent-dot.is-flash-blue')`)
	evalTourJS(t, ws, `window.__agentDock.apply({
		reason: "poll",
		show_progress_bar: true,
		agents: [{
			run_id: "w-reopen",
			label: "Push and merge",
			prompt: "push and merge",
			visibility: "private",
			is_mine: true,
			running: true,
			finalized: false,
			progress: 80,
			progress_ceiling: 90,
			stage: "running_tool",
			stage_label: "Running gh pr merge",
			token_summary: "2.4k tokens",
			duration_label: "619s",
			step_url: "/s/w-reopen"
		}]
	}); "ok"`)
	waitTourJS(t, ws, `(function(){
		var rDot = document.querySelector('[data-rail-section="private"] [data-run-id="w-reopen"] .agent-dot');
		var pctEl = document.querySelector('[data-agent-pct="w-reopen"]');
		if (!rDot || !pctEl) return false;
		if (rDot.classList.contains("is-done") || rDot.classList.contains("is-flash-blue")) return false;
		var pct = parseInt(pctEl.textContent, 10);
		if (!(pct >= 80 && pct <= 96)) return false;
		var m = getComputedStyle(rDot).backgroundColor.match(/\d+/g) || [];
		return Number(m[1] || 0) > Number(m[0] || 0) && Number(m[1] || 0) > Number(m[2] || 0);
	})()`)
}
