package localserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestLiveWidgetDotBlinkStopsOnMouseOverInChrome(t *testing.T) {
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	moveMouse := func(ws *websocket.Conn, x, y float64) {
		t.Helper()
		tourCDPCall(t, ws, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseMoved",
			"x":    x,
			"y":    y,
		})
	}
	hoverCenter := func(ws *websocket.Conn, sel string) (float64, float64) {
		t.Helper()
		raw := evalTourJS(t, ws, fmt.Sprintf(`(function(){
			var el = document.querySelector(%q);
			if (!el) return "";
			var r = el.getBoundingClientRect();
			if (r.width <= 0 || r.height <= 0) return "";
			return JSON.stringify({ x: r.left + r.width / 2, y: r.top + r.height / 2 });
		})()`, sel))
		if raw == "" {
			t.Fatalf("selector %q not visible for mouse hover", sel)
		}
		var pt struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
		}
		if err := json.Unmarshal([]byte(raw), &pt); err != nil {
			t.Fatalf("parse rect for %q (%q): %v", sel, raw, err)
		}
		moveMouse(ws, pt.X, pt.Y)
		return pt.X, pt.Y
	}

	runHoverSuite := func(t *testing.T, ws *websocket.Conn, emitFn string, setSurfaceFlashFn string, setExpandedFn string) {
		t.Helper()
		moveMouse(ws, 4, 4)

		// 1. Yellow start blink stops only for the hovered rail dot; sibling keeps blinking yellow.
		evalTourJS(t, ws, emitFn+`({ reason: "snapshot", agents: [] }); `+emitFn+`({
			reason: "run_started",
			run_id: "r1",
			agents: [
				{ run_id: "r1", label: "Run One", prompt: "Start run one", visibility: "private", is_mine: true, running: true, finalized: false, stage: "starting", stage_label: "Starting", progress: 12, token_summary: "100 tokens", duration_label: "1s", step_url: "/s/r1" },
				{ run_id: "r2", label: "Run Two", prompt: "Start run two", visibility: "private", is_mine: true, running: true, finalized: false, stage: "starting", stage_label: "Starting", progress: 12, token_summary: "100 tokens", duration_label: "1s", step_url: "/s/r2" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot.is-flash-yellow') && !!document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot.is-flash-yellow')`)
		hoverCenter(ws, `[data-rail-dots] [data-run-id="r1"]`)
		waitTourJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-yellow") && document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-flash-yellow")`)
		moveMouse(ws, 4, 4)

		// 2. Screenshot blink clears immediately on rail dot mouseover.
		evalTourJS(t, ws, emitFn+`({
			reason: "screenshot",
			run_id: "r1",
			agents: [
				{ run_id: "r1", label: "Run One", prompt: "Start run one", visibility: "private", is_mine: true, running: true, finalized: false, stage: "capturing", stage_label: "Capturing screen", progress: 35, token_summary: "400 tokens", duration_label: "3s", step_url: "/s/r1", latest_shot: { seq: 1, thumb_url: "data:image/svg+xml;charset=utf-8,%3Csvg%20xmlns%3D'http%3A//www.w3.org/2000/svg'%20width%3D'60'%20height%3D'40'%3E%3Crect%20width%3D'60'%20height%3D'40'%20fill%3D'%231d4ed8'/%3E%3C/svg%3E", caption: "Home" } },
				{ run_id: "r2", label: "Run Two", prompt: "Start run two", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", progress: 30, token_summary: "300 tokens", duration_label: "3s", step_url: "/s/r2" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot.is-shot-blink')`)
		hoverCenter(ws, `[data-rail-dots] [data-run-id="r1"]`)
		waitTourJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-shot-blink")`)
		moveMouse(ws, 4, 4)

		// 3. Red waiting blink stops per-dot on mouseover, stays steady after mouseleave, and re-blinks on next waiting episode.
		evalTourJS(t, ws, setSurfaceFlashFn+`(true); `+emitFn+`({
			reason: "run_updated",
			run_id: "r1",
			agents: [
				{ run_id: "r1", label: "Run One", prompt: "Start run one", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", activity: "Approve deploy?", progress: 50, token_summary: "900 tokens", duration_label: "5s", step_url: "/s/r1" },
				{ run_id: "r2", label: "Run Two", prompt: "Start run two", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", activity: "Pick region?", progress: 45, token_summary: "800 tokens", duration_label: "5s", step_url: "/s/r2" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-flash-red") && document.querySelector("[data-dock-rail]").classList.contains("is-flash-red")`)
		hoverCenter(ws, `[data-rail-dots] [data-run-id="r1"]`)
		waitTourJS(t, ws, `(function(){
			var d1 = document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot');
			var d2 = document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot');
			var pop = document.querySelector("[data-dot-popover]");
			return d1 && !d1.classList.contains("is-flash-red") && d1.classList.contains("is-waiting") &&
				d1.getAttribute("data-dot-icon") === "waiting" && getComputedStyle(d1).animationName === "none" &&
				pop && !pop.hidden && !pop.classList.contains("is-flash-red") &&
				d2 && d2.classList.contains("is-flash-red") &&
				document.querySelector("[data-dock-rail]").classList.contains("is-flash-red");
		})()`)
		moveMouse(ws, 4, 4)
		waitTourJS(t, ws, `document.querySelector("[data-dot-popover]").hidden === true && !document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-waiting")`)

		hoverCenter(ws, `[data-rail-dots] [data-run-id="r2"]`)
		waitTourJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-waiting") && !document.querySelector("[data-dock-rail]").classList.contains("is-flash-red")`)
		moveMouse(ws, 4, 4)

		// Resume r1 and emit a new question -> red blink re-triggers cleanly.
		evalTourJS(t, ws, emitFn+`({
			reason: "run_updated",
			run_id: "r1",
			agents: [
				{ run_id: "r1", label: "Run One", prompt: "Start run one", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", progress: 65, token_summary: "1.1k tokens", duration_label: "7s", step_url: "/s/r1" },
				{ run_id: "r2", label: "Run Two", prompt: "Start run two", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", progress: 60, token_summary: "1.0k tokens", duration_label: "7s", step_url: "/s/r2" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-waiting")`)
		evalTourJS(t, ws, emitFn+`({
			reason: "run_updated",
			run_id: "r1",
			agents: [
				{ run_id: "r1", label: "Run One", prompt: "Start run one", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", activity: "Confirm cutover?", progress: 70, token_summary: "1.2k tokens", duration_label: "8s", step_url: "/s/r1" },
				{ run_id: "r2", label: "Run Two", prompt: "Start run two", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", progress: 65, token_summary: "1.1k tokens", duration_label: "8s", step_url: "/s/r2" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && !document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-dot]").classList.contains("is-flash-red")`)

		// Hovering [data-shot-dot] inside the question popup also stops the blink on both popup and rail.
		hoverCenter(ws, `[data-shot-dot]`)
		waitTourJS(t, ws, `!document.querySelector("[data-shot-dot]").classList.contains("is-flash-red") && !document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-waiting")`)
		moveMouse(ws, 4, 4)

		// 4. Blue completed blink stops per-dot on rail mouseover, stays steady blue after mouseleave, and keeps lingering.
		evalTourJS(t, ws, emitFn+`({
			reason: "run_completed",
			run_id: "r1",
			agents: [
				{ run_id: "r1", label: "Run One", prompt: "Start run one", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", progress: 100, token_summary: "1.5k tokens", duration_label: "10s", step_url: "/s/r1" },
				{ run_id: "r2", label: "Run Two", prompt: "Start run two", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", progress: 100, token_summary: "1.4k tokens", duration_label: "10s", step_url: "/s/r2" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-blue") && document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-flash-blue")`)
		hoverCenter(ws, `[data-rail-dots] [data-run-id="r1"]`)
		waitTourJS(t, ws, `(function(){
			var d1 = document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot');
			var d2 = document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot');
			var pop = document.querySelector("[data-dot-popover]");
			return d1 && d1.classList.contains("is-done") && !d1.classList.contains("is-flash-blue") &&
				d1.getAttribute("data-dot-icon") === "done" && getComputedStyle(d1).animationName === "none" &&
				pop && !pop.hidden && !pop.classList.contains("is-flash-blue") &&
				d2 && d2.classList.contains("is-flash-blue");
		})()`)
		moveMouse(ws, 4, 4)
		waitTourJS(t, ws, `document.querySelector("[data-dot-popover]").hidden === true && document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-done") && !document.querySelector('[data-rail-dots] [data-run-id="r1"] .agent-dot').classList.contains("is-flash-blue")`)

		// 5. Expanded drawer: hovering a collapsed completed session header dot and a waiting row dot stops their blinks.
		evalTourJS(t, ws, setExpandedFn+`(true); `+emitFn+`({
			reason: "run_updated",
			run_id: "r3",
			agents: [
				{ run_id: "r3", session_id: "sess-r3", session_title: "Waiting session", label: "Run Three", prompt: "Ask question in drawer", visibility: "private", is_mine: true, running: true, finalized: false, status: "waiting_for_user", stage: "waiting_for_user", stage_label: "Waiting for user", activity: "Run migrations?", progress: 40, token_summary: "600 tokens", duration_label: "4s", step_url: "/s/r3" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-done-list] [data-session-card="run:r2"] .agent-session-head .agent-dot.is-flash-blue') && !!document.querySelector('[data-running-list] [data-agent-row="r3"] .agent-dot.is-flash-red')`)
		hoverCenter(ws, `[data-done-list] [data-session-card="run:r2"] .agent-session-head .agent-dot`)
		waitTourJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-flash-blue") && document.querySelector('[data-rail-dots] [data-run-id="r2"] .agent-dot').classList.contains("is-done") && !document.querySelector('[data-done-list] [data-session-card="run:r2"] .agent-session-head .agent-dot').classList.contains("is-flash-blue")`)
		hoverCenter(ws, `[data-running-list] [data-agent-row="r3"] .agent-dot`)
		waitTourJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot').classList.contains("is-flash-red") && document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot').classList.contains("is-waiting") && !document.querySelector('[data-running-list] [data-agent-row="r3"] .agent-dot').classList.contains("is-flash-red")`)

		// 6. Cursor already resting on rail dot when run finishes -> slight mouse movement stops the new blue blink.
		evalTourJS(t, ws, setExpandedFn+`(false); `+emitFn+`({
			reason: "run_updated",
			run_id: "r3",
			agents: [
				{ run_id: "r3", session_id: "sess-r3", session_title: "Waiting session", label: "Run Three", prompt: "Ask question in drawer", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", progress: 80, token_summary: "900 tokens", duration_label: "6s", step_url: "/s/r3" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot') && !document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot').classList.contains("is-waiting")`)
		px, py := hoverCenter(ws, `[data-rail-dots] [data-run-id="r3"]`)
		evalTourJS(t, ws, emitFn+`({
			reason: "run_completed",
			run_id: "r3",
			agents: [
				{ run_id: "r3", session_id: "sess-r3", session_title: "Waiting session", label: "Run Three", prompt: "Ask question in drawer", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", progress: 100, token_summary: "1.1k tokens", duration_label: "9s", step_url: "/s/r3" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot').classList.contains("is-flash-blue")`)
		moveMouse(ws, px+1, py)
		waitTourJS(t, ws, `!document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot').classList.contains("is-flash-blue") && document.querySelector('[data-rail-dots] [data-run-id="r3"] .agent-dot').classList.contains("is-done")`)
		moveMouse(ws, 4, 4)
		time.Sleep(50 * time.Millisecond)
	}

	t.Run("web_live_widget", func(t *testing.T) {
		srv, err := New(Config{DataDir: t.TempDir(), Version: "test-hover-blink"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		if err := srv.setLocalTourDone(context.Background(), true); err != nil {
			t.Fatalf("setLocalTourDone: %v", err)
		}
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)

		ws := startAndConnectTourChrome(t, chrome, ts.URL+"/")
		defer ws.Close(websocket.StatusNormalClosure, "")
		waitTourJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized())`)
		evalTourJS(t, ws, `window.__agentDock.updatePrefs({ flashCount: 6, flashSpeedMs: 900, startFlashEnabled: true, questionFlashEnabled: true, doneFlashEnabled: true, shotBlinkEnabled: true, shotPopupEnabled: true, startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true, screenshotPopupsEnabled: true }); "ok"`)

		runHoverSuite(
			t,
			ws,
			`window.__agentDock.apply`,
			`(function(on){ window.__agentDock.updatePrefs({ questionSurfaceFlashEnabled: on, startFlashEnabled: true, questionFlashEnabled: true, doneFlashEnabled: true, shotBlinkEnabled: true, shotPopupEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true }); })`,
			`(function(on){ if (on) window.__agentDock.expand(); else window.__agentDock.collapse(); })`,
		)
	})

	t.Run("desktop_overlay", func(t *testing.T) {
		desktopDir, err := filepath.Abs(filepath.Join("..", "..", "..", "desktop"))
		if err != nil {
			t.Fatalf("abs desktop dir: %v", err)
		}
		if _, err := os.Stat(filepath.Join(desktopDir, "index.html")); err != nil {
			t.Skipf("desktop/index.html not present: %v", err)
		}
		mockBridgeJS := `
			window.__payloadListeners = [];
			window.__settingsListeners = [];
			window.__prefs = {
				startFlashEnabled: true,
				questionFlashEnabled: true,
				questionSurfaceFlashEnabled: false,
				doneFlashEnabled: true,
				shotBlinkEnabled: true,
				shotPopupEnabled: true,
				startPopupsEnabled: true,
				questionPopupsEnabled: true,
				donePopupsEnabled: true,
				screenshotPopupsEnabled: true,
				notifyPrivate: true,
				notifyTeams: true,
				notifySquads: true,
				notifyOrg: true,
				flashCount: 6,
				flashSpeedMs: 900,
				dockEdge: "right",
				dockOffsetPct: 50,
				dockLocked: false
			};
			window.__buildSnap = function() {
				return {
					connected: true,
					connectionMode: "local",
					apiUrl: "http://127.0.0.1:8787",
					preferences: Object.assign({}, window.__prefs)
				};
			};
			window.__emitPayload = function(p) {
				window.__payloadListeners.forEach(function(fn) { fn(p); });
			};
			window.__setSurfaceFlash = function(on) {
				window.__prefs.questionSurfaceFlashEnabled = !!on;
				var next = Object.assign({}, window.__prefs);
				window.__settingsListeners.forEach(function(fn) { fn(next); });
			};
			window.step23Desktop = {
				getSettings: function() { return Promise.resolve(window.__buildSnap()); },
				updateSettings: function(patch) {
					Object.assign(window.__prefs, patch || {});
					var next = Object.assign({}, window.__prefs);
					window.__settingsListeners.forEach(function(fn) { fn(next); });
					return Promise.resolve(window.__buildSnap());
				},
				updatePreferences: function(patch) {
					Object.assign(window.__prefs, patch || {});
					var next = Object.assign({}, window.__prefs);
					window.__settingsListeners.forEach(function(fn) { fn(next); });
					return Promise.resolve(window.__buildSnap());
				},
				resetBlinkSettings: function() { return Promise.resolve(window.__buildSnap()); },
				saveConnection: function() { return Promise.resolve(window.__buildSnap()); },
				openSettingsWindow: function() {},
				previewEffect: function() {},
				openExternal: function() {},
				setInteractive: function() {},
				setLayoutState: function() {},
				onPayload: function(fn) { window.__payloadListeners.push(fn); },
				onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
				onSelectTab: function() {},
				onPreviewEffect: function() {},
				onConnectionState: function() {},
				onToggleExpand: function() {}
			};
		`
		staticFS := http.FileServer(http.Dir(desktopDir))
		fsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mock-bridge.js" {
				w.Header().Set("Content-Type", "application/javascript")
				_, _ = w.Write([]byte(mockBridgeJS))
				return
			}
			if r.URL.Path == "/index.html" || r.URL.Path == "/" {
				raw, err := os.ReadFile(filepath.Join(desktopDir, "index.html"))
				if err != nil {
					http.NotFound(w, r)
					return
				}
				html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(html))
				return
			}
			staticFS.ServeHTTP(w, r)
		}))
		t.Cleanup(fsrv.Close)

		ws := startAndConnectTourChrome(t, chrome, fsrv.URL+"/index.html")
		defer ws.Close(websocket.StatusNormalClosure, "")
		waitTourJS(t, ws, `!!window.__desktopOverlay && window.__payloadListeners.length > 0`)

		runHoverSuite(
			t,
			ws,
			`window.__emitPayload`,
			`window.__setSurfaceFlash`,
			`(function(on){ if (on) window.__desktopOverlay.expand(); else window.__desktopOverlay.collapse(); })`,
		)
	})
}

func TestLiveWidgetSessionStatusConsistency(t *testing.T) {
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	runConsistencySuite := func(t *testing.T, ws *websocket.Conn, emitFn string, setExpandedFn string) {
		t.Helper()

		// 1. Session "sess-merge" has an active foreground turn ("cut release"), a prior done foreground turn,
		//    and completed background wakeups (including one whose ancestor fell out of the snapshot window),
		//    plus an unrelated completed background session ("sess-bg-only").
		evalTourJS(t, ws, setExpandedFn+`(true); `+emitFn+`({ reason: "snapshot", agents: [] }); `+emitFn+`({
			reason: "snapshot",
			agents: [
				{ run_id: "r-cut", session_id: "sess-merge", session_title: "Merging Open PRs Safely", previous_run_id: "r-prev", label: "cut release", prompt: "cut release", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "responding", stage_label: "Responding", progress: 72, token_summary: "1.1M tok", duration_label: "2m 06s", step_url: "/s/r-cut", created_unix_ms: 1796919619409 },
				{ run_id: "r-prev", session_id: "sess-merge", session_title: "Merging Open PRs Safely", label: "Get all open PRs in", prompt: "Get all open PRs in", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "1.8M tok", duration_label: "1h 13m", step_url: "/s/r-prev", created_unix_ms: 1796915609293 },
				{ run_id: "r-w1", session_id: "sess-merge-wakeup-next-120-1796919595", session_title: "Merging Open PRs Safely", previous_run_id: "r-prev", label: "Wakeup 120", prompt: "Wakeup 120", visibility: "private", is_mine: true, is_background: true, background_kind: "wakeup", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "400k tok", duration_label: "15s", step_url: "/s/r-w1", created_unix_ms: 1796919601302 },
				{ run_id: "r-w2", session_id: "sess-merge-wakeup-next-99-1796917000", session_title: "Merging Open PRs Safely", previous_run_id: "r-evicted-ancestor", label: "Wakeup 99", prompt: "Wakeup 99", visibility: "private", is_mine: true, is_background: true, background_kind: "wakeup", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "300k tok", duration_label: "33s", step_url: "/s/r-w2", created_unix_ms: 1796917600000 },
				{ run_id: "r-bg-only", session_id: "sess-bg-only", session_title: "X Connector", label: "Sync feed", prompt: "Sync feed", visibility: "private", is_mine: true, is_background: true, background_kind: "background", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "12k tok", duration_label: "33s", step_url: "/s/r-bg-only", created_unix_ms: 1796919000000 }
			]
		}); "ok"`)

		// Live tab: sess-merge is RUNNING (with "1 done" toggle), COMPLETED section is hidden,
		// and header counts must NOT report "1 done" for prior turns folded into a running session.
		waitTourJS(t, ws, `(function(){
			var runCard = document.querySelector('[data-running-list] [data-session-card="sess-merge"].is-running');
			var doneSec = document.querySelector('[data-done-section]');
			var counts = (document.querySelector('[data-panel-counts]') || {}).textContent || "";
			var badge = runCard && runCard.querySelector('[data-session-done-count]');
			return !!runCard && badge && badge.textContent === "1 done" &&
				doneSec && doneSec.hidden === true &&
				counts === "1 running";
		})()`)

		// Background tab: sess-merge must NOT appear as COMPLETED while running in Live;
		// unrelated completed background session sess-bg-only still appears.
		evalTourJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click(); "ok"`)
		waitTourJS(t, ws, `(function(){
			var mergeDone = document.querySelector('[data-done-list] [data-session-card="sess-merge"]');
			var bgOnlyDone = document.querySelector('[data-done-list] [data-session-card="sess-bg-only"].is-done');
			return !mergeDone && !!bgOnlyDone;
		})()`)

		// Clicking Clear on Background clears sess-bg-only without deleting sess-merge's hidden completed wakeups.
		evalTourJS(t, ws, `document.querySelector('[data-clear-done]').click(); "ok"`)
		waitTourJS(t, ws, `!document.querySelector('[data-done-list] [data-session-card="sess-bg-only"]') && document.querySelector('[data-done-section]').hidden === true`)

		// 2. Reverse cross-tab direction: foreground r-cut finishes while a background subagent in sess-merge is still running.
		evalTourJS(t, ws, `document.querySelector('[data-dock-tab="live"]').click(); `+emitFn+`({
			reason: "run_updated",
			run_id: "r-sub",
			agents: [
				{ run_id: "r-cut", session_id: "sess-merge", session_title: "Merging Open PRs Safely", previous_run_id: "r-prev", label: "cut release", prompt: "cut release", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "1.5M tok", duration_label: "4m 10s", step_url: "/s/r-cut", created_unix_ms: 1796919619409 },
				{ run_id: "r-prev", session_id: "sess-merge", session_title: "Merging Open PRs Safely", label: "Get all open PRs in", prompt: "Get all open PRs in", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "1.8M tok", duration_label: "1h 13m", step_url: "/s/r-prev", created_unix_ms: 1796915609293 },
				{ run_id: "r-sub", session_id: "sess-merge-bg-task-5", session_title: "Merging Open PRs Safely", previous_run_id: "r-cut", label: "Release watcher", prompt: "Release watcher", visibility: "private", is_mine: true, is_background: true, background_kind: "subagent", running: true, finalized: false, status: "running", stage: "command", stage_label: "Running command", progress: 40, token_summary: "120k tok", duration_label: "12s", step_url: "/s/r-sub", created_unix_ms: 1796919860000 },
				{ run_id: "r-w1", session_id: "sess-merge-wakeup-next-120-1796919595", session_title: "Merging Open PRs Safely", previous_run_id: "r-prev", label: "Wakeup 120", prompt: "Wakeup 120", visibility: "private", is_mine: true, is_background: true, background_kind: "wakeup", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "400k tok", duration_label: "15s", step_url: "/s/r-w1", created_unix_ms: 1796919601302 },
				{ run_id: "r-w2", session_id: "sess-merge-wakeup-next-99-1796917000", session_title: "Merging Open PRs Safely", previous_run_id: "r-evicted-ancestor", label: "Wakeup 99", prompt: "Wakeup 99", visibility: "private", is_mine: true, is_background: true, background_kind: "wakeup", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "300k tok", duration_label: "33s", step_url: "/s/r-w2", created_unix_ms: 1796917600000 }
			]
		}); "ok"`)

		// Live tab must NOT show sess-merge as COMPLETED while r-sub is running in Background;
		// header counts should say "1 bg" (not "1 bg · 2 done"), and collapsed rail done badge stays hidden.
		waitTourJS(t, ws, `(function(){
			var mergeLiveDone = document.querySelector('[data-done-list] [data-session-card="sess-merge"]');
			var counts = (document.querySelector('[data-panel-counts]') || {}).textContent || "";
			var railDone = document.querySelector('[data-rail-done-count]');
			return !mergeLiveDone && counts === "1 bg" && (!railDone || railDone.hidden === true);
		})()`)

		// 3. Once r-sub also completes, sess-merge cleanly appears as COMPLETED on Live (counting "1 done" session,
		//    not "2 done" runs) and its preserved wakeups + subagent appear as COMPLETED on Background.
		evalTourJS(t, ws, emitFn+`({
			reason: "run_completed",
			run_id: "r-sub",
			agents: [
				{ run_id: "r-cut", session_id: "sess-merge", session_title: "Merging Open PRs Safely", previous_run_id: "r-prev", label: "cut release", prompt: "cut release", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "1.5M tok", duration_label: "4m 10s", step_url: "/s/r-cut", created_unix_ms: 1796919619409 },
				{ run_id: "r-prev", session_id: "sess-merge", session_title: "Merging Open PRs Safely", label: "Get all open PRs in", prompt: "Get all open PRs in", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "1.8M tok", duration_label: "1h 13m", step_url: "/s/r-prev", created_unix_ms: 1796915609293 },
				{ run_id: "r-sub", session_id: "sess-merge-bg-task-5", session_title: "Merging Open PRs Safely", previous_run_id: "r-cut", label: "Release watcher", prompt: "Release watcher", visibility: "private", is_mine: true, is_background: true, background_kind: "subagent", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "150k tok", duration_label: "25s", step_url: "/s/r-sub", created_unix_ms: 1796919860000 },
				{ run_id: "r-w1", session_id: "sess-merge-wakeup-next-120-1796919595", session_title: "Merging Open PRs Safely", previous_run_id: "r-prev", label: "Wakeup 120", prompt: "Wakeup 120", visibility: "private", is_mine: true, is_background: true, background_kind: "wakeup", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "400k tok", duration_label: "15s", step_url: "/s/r-w1", created_unix_ms: 1796919601302 },
				{ run_id: "r-w2", session_id: "sess-merge-wakeup-next-99-1796917000", session_title: "Merging Open PRs Safely", previous_run_id: "r-evicted-ancestor", label: "Wakeup 99", prompt: "Wakeup 99", visibility: "private", is_mine: true, is_background: true, background_kind: "wakeup", running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Done", progress: 100, token_summary: "300k tok", duration_label: "33s", step_url: "/s/r-w2", created_unix_ms: 1796917600000 }
			]
		}); "ok"`)

		waitTourJS(t, ws, `(function(){
			var mergeLiveDone = document.querySelector('[data-done-list] [data-session-card="sess-merge"].is-done');
			var counts = (document.querySelector('[data-panel-counts]') || {}).textContent || "";
			var badge = mergeLiveDone && mergeLiveDone.querySelector('[data-session-done-count]');
			return !!mergeLiveDone && badge && badge.textContent === "2 runs" && counts === "1 done";
		})()`)

		evalTourJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click(); "ok"`)
		waitTourJS(t, ws, `(function(){
			var mergeBgDone = document.querySelector('[data-done-list] [data-session-card="sess-merge"].is-done');
			var badge = mergeBgDone && mergeBgDone.querySelector('[data-session-done-count]');
			return !!mergeBgDone && badge && badge.textContent === "3 runs";
		})()`)

		// 4. Collapsed rail: starting a follow-up turn in the same session immediately suppresses the prior
		//    turn's lingering blue dot and keeps only 1 blue dot when the follow-up turn completes.
		evalTourJS(t, ws, setExpandedFn+`(false); `+emitFn+`({
			reason: "run_started",
			run_id: "t1",
			agents: [
				{ run_id: "t1", session_id: "sess-rail-turn", session_title: "Follow-up rail check", label: "Turn 1", prompt: "Turn 1", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", progress: 40, token_summary: "200 tok", duration_label: "2s", step_url: "/s/t1" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="t1"]')`)

		evalTourJS(t, ws, emitFn+`({
			reason: "run_completed",
			run_id: "t1",
			agents: [
				{ run_id: "t1", session_id: "sess-rail-turn", session_title: "Follow-up rail check", label: "Turn 1", prompt: "Turn 1", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", progress: 100, token_summary: "400 tok", duration_label: "5s", step_url: "/s/t1" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="t1"] .agent-dot.is-flash-blue')`)

		// Immediately start Turn 2 in the same session while Turn 1 is still lingering -> Turn 1 blue dot vanishes!
		evalTourJS(t, ws, emitFn+`({
			reason: "run_started",
			run_id: "t2",
			agents: [
				{ run_id: "t2", session_id: "sess-rail-turn", session_title: "Follow-up rail check", previous_run_id: "t1", label: "Turn 2", prompt: "Turn 2", visibility: "private", is_mine: true, running: true, finalized: false, status: "running", stage: "thinking", stage_label: "Thinking", progress: 25, token_summary: "100 tok", duration_label: "1s", step_url: "/s/t2" },
				{ run_id: "t1", session_id: "sess-rail-turn", session_title: "Follow-up rail check", label: "Turn 1", prompt: "Turn 1", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", progress: 100, token_summary: "400 tok", duration_label: "5s", step_url: "/s/t1" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="t2"]') && !document.querySelector('[data-rail-dots] [data-run-id="t1"]')`)

		// Complete Turn 2 -> only Turn 2 lingers as blue (Turn 1 does NOT resurrect).
		evalTourJS(t, ws, emitFn+`({
			reason: "run_completed",
			run_id: "t2",
			agents: [
				{ run_id: "t2", session_id: "sess-rail-turn", session_title: "Follow-up rail check", previous_run_id: "t1", label: "Turn 2", prompt: "Turn 2", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", progress: 100, token_summary: "500 tok", duration_label: "4s", step_url: "/s/t2" },
				{ run_id: "t1", session_id: "sess-rail-turn", session_title: "Follow-up rail check", label: "Turn 1", prompt: "Turn 1", visibility: "private", is_mine: true, running: false, finalized: true, status: "completed", status_label: "Completed", stage: "completed", stage_label: "Completed", progress: 100, token_summary: "400 tok", duration_label: "5s", step_url: "/s/t1" }
			]
		}); "ok"`)
		waitTourJS(t, ws, `!!document.querySelector('[data-rail-dots] [data-run-id="t2"] .agent-dot.is-flash-blue') && !document.querySelector('[data-rail-dots] [data-run-id="t1"]')`)
	}

	t.Run("web_live_widget", func(t *testing.T) {
		srv, err := New(Config{DataDir: t.TempDir(), Version: "test-session-status"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		if err := srv.setLocalTourDone(context.Background(), true); err != nil {
			t.Fatalf("setLocalTourDone: %v", err)
		}
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)

		ws := startAndConnectTourChrome(t, chrome, ts.URL+"/")
		defer ws.Close(websocket.StatusNormalClosure, "")
		waitTourJS(t, ws, `!!(window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized())`)
		evalTourJS(t, ws, `window.__agentDock.updatePrefs({ flashCount: 6, flashSpeedMs: 900, startFlashEnabled: true, questionFlashEnabled: true, doneFlashEnabled: true, shotBlinkEnabled: true, shotPopupEnabled: false, notifyBackground: false }); "ok"`)

		runConsistencySuite(
			t,
			ws,
			`window.__agentDock.apply`,
			`(function(on){ if (on) window.__agentDock.expand(); else window.__agentDock.collapse(); })`,
		)
	})

	t.Run("desktop_overlay", func(t *testing.T) {
		desktopDir, err := filepath.Abs(filepath.Join("..", "..", "..", "desktop"))
		if err != nil {
			t.Fatalf("abs desktop dir: %v", err)
		}
		if _, err := os.Stat(filepath.Join(desktopDir, "index.html")); err != nil {
			t.Skipf("desktop/index.html not present: %v", err)
		}
		mockBridgeJS := `
			window.__payloadListeners = [];
			window.__settingsListeners = [];
			window.__prefs = {
				startFlashEnabled: true,
				questionFlashEnabled: true,
				questionSurfaceFlashEnabled: false,
				doneFlashEnabled: true,
				shotBlinkEnabled: true,
				shotPopupEnabled: false,
				notifyBackground: false,
				notifyPrivate: true,
				notifyTeams: true,
				notifySquads: true,
				notifyOrg: true,
				flashCount: 6,
				flashSpeedMs: 900,
				dockEdge: "right",
				dockOffsetPct: 50,
				dockLocked: false
			};
			window.__buildSnap = function() {
				return {
					connected: true,
					connectionMode: "local",
					apiUrl: "http://127.0.0.1:8787",
					preferences: Object.assign({}, window.__prefs)
				};
			};
			window.__emitPayload = function(p) {
				window.__payloadListeners.forEach(function(fn) { fn(p); });
			};
			window.step23Desktop = {
				getSettings: function() { return Promise.resolve(window.__buildSnap()); },
				updateSettings: function(patch) {
					Object.assign(window.__prefs, patch || {});
					var next = Object.assign({}, window.__prefs);
					window.__settingsListeners.forEach(function(fn) { fn(next); });
					return Promise.resolve(window.__buildSnap());
				},
				updatePreferences: function(patch) {
					Object.assign(window.__prefs, patch || {});
					var next = Object.assign({}, window.__prefs);
					window.__settingsListeners.forEach(function(fn) { fn(next); });
					return Promise.resolve(window.__buildSnap());
				},
				resetBlinkSettings: function() { return Promise.resolve(window.__buildSnap()); },
				saveConnection: function() { return Promise.resolve(window.__buildSnap()); },
				openSettingsWindow: function() {},
				previewEffect: function() {},
				openExternal: function() {},
				setInteractive: function() {},
				setLayoutState: function() {},
				onPayload: function(fn) { window.__payloadListeners.push(fn); },
				onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
				onSelectTab: function() {},
				onPreviewEffect: function() {},
				onConnectionState: function() {},
				onToggleExpand: function() {}
			};
		`
		staticFS := http.FileServer(http.Dir(desktopDir))
		fsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mock-bridge.js" {
				w.Header().Set("Content-Type", "application/javascript")
				_, _ = w.Write([]byte(mockBridgeJS))
				return
			}
			if r.URL.Path == "/index.html" || r.URL.Path == "/" {
				raw, err := os.ReadFile(filepath.Join(desktopDir, "index.html"))
				if err != nil {
					http.NotFound(w, r)
					return
				}
				html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(html))
				return
			}
			staticFS.ServeHTTP(w, r)
		}))
		t.Cleanup(fsrv.Close)

		ws := startAndConnectTourChrome(t, chrome, fsrv.URL+"/index.html")
		defer ws.Close(websocket.StatusNormalClosure, "")
		waitTourJS(t, ws, `!!window.__desktopOverlay && window.__payloadListeners.length > 0`)

		runConsistencySuite(
			t,
			ws,
			`window.__emitPayload`,
			`(function(on){ if (on) window.__desktopOverlay.expand(); else window.__desktopOverlay.collapse(); })`,
		)
	})
}
