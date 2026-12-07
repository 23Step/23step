package api

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestComputeLiveProgressSignalsAndSurvivalCalibration(t *testing.T) {
	// 1. Idle run with 0 telemetry must not drift to high % from wall-clock time alone.
	idle := computeLiveProgress(progressInput{
		Stage:         "starting",
		ThinkingLevel: "medium",
		Prompt:        "Refactor the billing dashboard and add unit tests across modules",
		DurationMS:    180_000, // 3 minutes elapsed with 0 thoughts/tools
	})
	if idle.Progress > 20 {
		t.Fatalf("expected stalled 0-action run to stay <=20%%, got %d%% (%+v)", idle.Progress, idle)
	}

	// 2. Cold-start realistic pacing: 1st tool call does NOT jump to 52%.
	earlyTool := computeLiveProgress(progressInput{
		Stage:            "analyzing",
		ThinkingLevel:    "medium",
		Prompt:           "Implement multi-signal progress calibration and verify with tests",
		DurationMS:       4000,
		ThoughtCount:     1,
		LogicalToolCount: 1,
	})
	if earlyTool.Progress < 18 || earlyTool.Progress > 34 {
		t.Fatalf("expected 1st tool call to stay in realistic early range [18..34], got %d%%", earlyTool.Progress)
	}

	// 3. Dashboard calibration shifts expectations upward when org runs average ~55 steps / 3m30s,
	//    and conditional survival adapts smoothly when a marathon run passes 60 steps.
	heavyOrg := make([]tenant.ProgressSample, 0, 18)
	for i := 0; i < 18; i++ {
		heavyOrg = append(heavyOrg, tenant.ProgressSample{
			Model:      "claude-sonnet-4-6",
			Harness:    "claude-code",
			WorkSteps:  48 + (i%5)*8,       // ~48..80 steps
			DurationMS: 180_000 + int64(i)*7000,
		})
	}
	coldMid := computeLiveProgress(progressInput{
		Stage:            "tool",
		ThinkingLevel:    "medium",
		Model:            "claude-sonnet-4-6",
		Harness:          "claude-code",
		Prompt:           "Add dashboard filter",
		DurationMS:       35_000,
		ThoughtCount:     4,
		LogicalToolCount: 8, // 12 steps total
	})
	calMid := computeLiveProgress(progressInput{
		Stage:            "tool",
		ThinkingLevel:    "medium",
		Model:            "claude-sonnet-4-6",
		Harness:          "claude-code",
		Prompt:           "Add dashboard filter",
		DurationMS:       35_000,
		ThoughtCount:     4,
		LogicalToolCount: 8, // 12 steps total
		Calibration:      heavyOrg,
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

	// Conditional survival tail check: at 65 steps (above median), expected steps smoothly expands above 65!
	marathon := computeLiveProgress(progressInput{
		Stage:            "tool",
		ThinkingLevel:    "medium",
		Model:            "claude-sonnet-4-6",
		DurationMS:       220_000,
		ThoughtCount:     25,
		LogicalToolCount: 40, // 65 steps
		Calibration:      heavyOrg,
	})
	if marathon.ExpectedSteps <= 65 || marathon.Progress >= 95 {
		t.Fatalf("expected survival tail conditioning to keep headroom past 65 steps: expected=%d prog=%d%%", marathon.ExpectedSteps, marathon.Progress)
	}

	// 4. Lifecycle verification phase: passing tests after edits scores higher than failing tests.
	failingVerify := computeLiveProgress(progressInput{
		Stage:            "command",
		ThinkingLevel:    "medium",
		DurationMS:       50_000,
		ThoughtCount:     4,
		LogicalToolCount: 7,
		EditCount:        3,
		VerifyCount:      1,
		LastVerifyPassed: false,
		LastActionFailed: true,
	})
	passingVerify := computeLiveProgress(progressInput{
		Stage:            "command",
		ThinkingLevel:    "medium",
		DurationMS:       50_000,
		ThoughtCount:     4,
		LogicalToolCount: 7,
		EditCount:        3,
		VerifyCount:      1,
		LastVerifyPassed: true,
		LastActionFailed: false,
	})
	if passingVerify.Progress <= failingVerify.Progress {
		t.Fatalf("expected passing verification (%d%%) > failing verification (%d%%)", passingVerify.Progress, failingVerify.Progress)
	}

	rough := computeLiveProgress(progressInput{
		Stage:              "tool",
		ThinkingLevel:      "medium",
		DurationMS:         20_000,
		ThoughtCount:       2,
		LogicalToolCount:   3,
		PlanTotal:          5,
		PlanDone:           4,
		PlanActive:         1,
		HasAIEstimate:      true,
		AIEstimatePct:      89,
		LatestNote:         "[progress: 92%]",
		HasHubEstimate:     true,
		HubEstimate:        liveRunEstimate{Pct: 91, EstSteps: 8},
		DisableAIEstimates: true,
	})
	if rough.Source != "telemetry" || rough.PlanTotal != 0 || rough.PlanDone != 0 || rough.Progress >= 75 {
		t.Fatalf("expected DisableAIEstimates to produce rough telemetry estimate without plan ticks, got %+v", rough)
	}
	if !strings.HasPrefix(rough.Detail, "Rough estimate from ") {
		t.Fatalf("expected rough telemetry detail prefix, got %q", rough.Detail)
	}
}

func TestAIPlanAndEstimateIntegrationOverLiveSnapshotAndMCP(t *testing.T) {
	ts := newTestServer(t)

	// Seed 4 historical completed runs so dashboard calibration is active before AI plans arrive.
	for i := 0; i < 4; i++ {
		cr := authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Hist %d","prompt":"Historical task"}`, i))
		var c contract.CreateRunResponse
		if err := decodeJSON(t, cr, &c); err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 14; k++ {
			r := authed(t, ts, http.MethodPost, "/runs/"+c.RunID+"/commands", fmt.Sprintf(`{"command":"echo step %d","shell":"zsh","duration_ms":2500,"exit_code":0}`, k))
			readBody(t, r)
		}
		fin := authed(t, ts, http.MethodPost, "/runs/"+c.RunID+"/finalize", "{}")
		readBody(t, fin)
	}

	// Start a new active run.
	createRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Progress Upgrade","prompt":"Upgrade live progress bar"}`)
	var active contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &active); err != nil {
		t.Fatal(err)
	}

	// Initially calibrated from dashboard history!
	snap0Res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap0 livePayload
	if err := decodeJSON(t, snap0Res, &snap0); err != nil {
		t.Fatal(err)
	}
	var cur LiveAgent
	for _, a := range snap0.Agents {
		if a.RunID == active.RunID {
			cur = a
		}
	}
	if cur.ProgressSource != "dashboard" || cur.ExpectedSteps < 10 {
		t.Fatalf("expected initial dashboard calibration on active run, got source=%q expectedSteps=%d (%+v)", cur.ProgressSource, cur.ExpectedSteps, cur)
	}

	// Send an AI thought with [est: ~10 steps, ~50s] -> switches to ai_estimate!
	sendSpan := func(spanID byte, name, hookEvent string, kv ...*commonpb.KeyValue) {
		t.Helper()
		req := &colltrace.ExportTraceServiceRequest{
			ResourceSpans: []*tracepb.ResourceSpans{{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{
						{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: active.RunID}}},
					},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{{
						SpanId:            []byte{spanID, 1, 2, 3, 4, 5, 6, 7},
						Name:              name,
						StartTimeUnixNano: uint64(time.Now().UnixNano()),
						EndTimeUnixNano:   uint64(time.Now().Add(800 * time.Millisecond).UnixNano()),
						Attributes: append([]*commonpb.KeyValue{
							{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: hookEvent}}},
						}, kv...),
					}},
				}},
			}},
		}
		raw, err := protojson.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		res := authed(t, ts, http.MethodPost, "/v1/traces", string(raw))
		readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("otlp status %d", res.StatusCode)
		}
	}

	sendSpan(1, "gen_ai.client.hook.afterAgentThought", "afterAgentThought",
		&commonpb.KeyValue{Key: "gen_ai.output.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Planning implementation [est: ~10 steps, ~50s]"}}},
	)

	// By default (accurate progress off), snapshot keeps using the rough dashboard estimate.
	snapRoughRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snapRough livePayload
	if err := decodeJSON(t, snapRoughRes, &snapRough); err != nil {
		t.Fatal(err)
	}
	for _, a := range snapRough.Agents {
		if a.RunID == active.RunID {
			cur = a
		}
	}
	if cur.ProgressSource != "dashboard" || strings.Contains(cur.ProgressLabel, "AI est") {
		t.Fatalf("expected rough dashboard estimate when accurate progress is off, got source=%q label=%q", cur.ProgressSource, cur.ProgressLabel)
	}

	// Enable accurate progress bar -> switches to ai_estimate from thought tag!
	prefOnRes := authed(t, ts, http.MethodPost, "/app/live/preferences", `{"show_progress_bar":true}`)
	readBody(t, prefOnRes)
	if prefOnRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status = %d", prefOnRes.StatusCode)
	}

	snap1Res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap1 livePayload
	if err := decodeJSON(t, snap1Res, &snap1); err != nil {
		t.Fatal(err)
	}
	for _, a := range snap1.Agents {
		if a.RunID == active.RunID {
			cur = a
		}
	}
	if cur.ProgressSource != "ai_estimate" || !strings.Contains(cur.ProgressLabel, "AI est") {
		t.Fatalf("expected ai_estimate from thought tag, got source=%q label=%q", cur.ProgressSource, cur.ProgressLabel)
	}

	// Send an AI checklist tool call (update_steps with 4 steps: 2 done, 1 in_progress, 1 pending) -> switches to ai_plan!
	planJSON := `{"steps":[{"title":"Parse signals","status":"done"},{"title":"Calibrate dashboard","status":"done"},{"title":"Render segmented UI","status":"in_progress"},{"title":"Run tests","status":"pending"}]}`
	sendSpan(2, "gen_ai.client.hook.beforeToolUse", "beforeToolUse",
		&commonpb.KeyValue{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "default_api:update_steps"}}},
		&commonpb.KeyValue{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: planJSON}}},
	)

	snap2Res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap2 livePayload
	if err := decodeJSON(t, snap2Res, &snap2); err != nil {
		t.Fatal(err)
	}
	for _, a := range snap2.Agents {
		if a.RunID == active.RunID {
			cur = a
		}
	}
	if cur.ProgressSource != "ai_plan" || cur.PlanDone != 2 || cur.PlanTotal != 4 {
		t.Fatalf("expected ai_plan 2/4, got source=%q done=%d total=%d (%+v)", cur.ProgressSource, cur.PlanDone, cur.PlanTotal, cur)
	}
	if !strings.HasPrefix(cur.ProgressLabel, "Step 3/4") || !strings.Contains(cur.ProgressDetail, "Render segmented UI") {
		t.Fatalf("unexpected plan label/detail: label=%q detail=%q", cur.ProgressLabel, cur.ProgressDetail)
	}
	if cur.Progress < 45 || cur.Progress > 72 {
		t.Fatalf("expected 2/4 done + 1 active plan progress in [45..72], got %d%%", cur.Progress)
	}

	// Turning accurate progress back off reverts to rough dashboard estimate without plan ticks.
	prefOffRes := authed(t, ts, http.MethodPost, "/app/live/preferences", `{"show_progress_bar":false}`)
	readBody(t, prefOffRes)
	if prefOffRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences off status = %d", prefOffRes.StatusCode)
	}
	snap3Res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap3 livePayload
	if err := decodeJSON(t, snap3Res, &snap3); err != nil {
		t.Fatal(err)
	}
	for _, a := range snap3.Agents {
		if a.RunID == active.RunID {
			cur = a
		}
	}
	if cur.ProgressSource != "dashboard" || cur.PlanTotal != 0 || cur.PlanDone != 0 {
		t.Fatalf("expected rough dashboard estimate after toggling off, got source=%q done=%d total=%d (%+v)", cur.ProgressSource, cur.PlanDone, cur.PlanTotal, cur)
	}
}

func TestAdaptiveProgressBarInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)

	// Seed 3 historical completed runs so dashboard calibration badge appears first.
	for i := 0; i < 3; i++ {
		cr := authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Seed %d","prompt":"Seed dashboard history"}`, i))
		var c contract.CreateRunResponse
		if err := decodeJSON(t, cr, &c); err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 12; k++ {
			r := authed(t, ts, http.MethodPost, "/runs/"+c.RunID+"/commands", fmt.Sprintf(`{"command":"echo hist %d","shell":"zsh","duration_ms":2200,"exit_code":0}`, k))
			readBody(t, r)
		}
		fin := authed(t, ts, http.MethodPost, "/runs/"+c.RunID+"/finalize", "{}")
		readBody(t, fin)
	}

	chromeArgs := []string{"--force-device-scale-factor=1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	} else if ln2, err2 := net.Listen("tcp", "127.0.0.1:0"); err2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(freePort))
	}

	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 820)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__agentDock && document.querySelector("[data-agent-dock]"))`)

	// Start two live runs:
	// Run A: Dashboard-calibrated run
	resA := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Calibrated Build","prompt":"Audit SQL indexes against dashboard baseline"}`)
	var runA contract.CreateRunResponse
	if err := decodeJSON(t, resA, &runA); err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 4; k++ {
		r := authed(t, ts, http.MethodPost, "/runs/"+runA.RunID+"/commands", fmt.Sprintf(`{"command":"go test ./internal/tenant -run Test%d","shell":"zsh","duration_ms":1800,"exit_code":0}`, k))
		readBody(t, r)
	}

	// Run B: AI-planned 5-step run with segmented progress ticks
	resB := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Segmented Plan Agent","prompt":"Upgrade progress bar with AI plan segments and dashboard survival calibration"}`)
	var runB contract.CreateRunResponse
	if err := decodeJSON(t, resB, &runB); err != nil {
		t.Fatal(err)
	}
	planArgs := `{"todos":[{"content":"Inspect telemetry","status":"completed"},{"content":"Query dashboard runs","status":"completed"},{"content":"Compute survival curve","status":"completed"},{"content":"Render segmented bar","status":"in_progress"},{"content":"Verify in Chrome","status":"pending"}]}`
	otlpPlan := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: runB.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{7, 7, 7, 7, 1, 2, 3, 4},
					Name:              "gen_ai.client.hook.beforeToolUse",
					StartTimeUnixNano: uint64(time.Now().UnixNano()),
					EndTimeUnixNano:   uint64(time.Now().Add(2 * time.Second).UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "beforeToolUse"}}},
						{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "TodoWrite"}}},
						{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: planArgs}}},
						{Key: "gen_ai.request.thinking_level", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "high"}}},
						{Key: "gen_ai.usage.input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 22400}}},
						{Key: "gen_ai.usage.output_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 1850}}},
					},
				}},
			}},
		}},
	}
	rawPlan, err := protojson.Marshal(otlpPlan)
	if err != nil {
		t.Fatal(err)
	}
	readBody(t, authed(t, ts, http.MethodPost, "/v1/traces", string(rawPlan)))

	// Expand the live dock: by default (accurate progress off), both runs STILL show live progress bars using rough estimates (no AI plan ticks).
	evalJS(t, ws, `document.querySelector("[data-dock-toggle]").click()`)
	waitJS(t, ws, `(function(){
		var panel = document.querySelector("[data-dock-panel]");
		if (!panel || panel.hidden) return false;
		var rowA = panel.querySelector('[data-agent-row="`+runA.RunID+`"]');
		var rowB = panel.querySelector('[data-agent-row="`+runB.RunID+`"]');
		if (!rowA || !rowB) return false;
		var barA = rowA.querySelector('[role="progressbar"]');
		var barB = rowB.querySelector('[role="progressbar"]');
		var srcA = rowA.querySelector(".agent-progress-source");
		var srcB = rowB.querySelector(".agent-progress-source");
		var ticksB = rowB.querySelectorAll(".agent-progress-tick");
		return !!barA && !!barB &&
			srcA && srcA.getAttribute("data-source") === "dashboard" &&
			srcB && srcB.getAttribute("data-source") === "dashboard" &&
			ticksB.length === 0;
	})()`)

	// Opt in to accurate progress bar via POST /app/live/preferences and verify Run B upgrades to the 5-segment AI Plan bar!
	prefRes := authed(t, ts, http.MethodPost, "/app/live/preferences", `{"show_progress_bar":true}`)
	readBody(t, prefRes)
	if prefRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status = %d", prefRes.StatusCode)
	}
	evalJS(t, ws, `window.__step23Live.refresh(); "ok"`)
	waitJS(t, ws, `(function(){
		var panel = document.querySelector("[data-dock-panel]");
		if (!panel || panel.hidden) return false;
		var rowA = panel.querySelector('[data-agent-row="`+runA.RunID+`"]');
		var rowB = panel.querySelector('[data-agent-row="`+runB.RunID+`"]');
		if (!rowA || !rowB) return false;
		var srcA = rowA.querySelector(".agent-progress-source");
		var srcB = rowB.querySelector(".agent-progress-source");
		var ticksB = rowB.querySelectorAll(".agent-progress-tick");
		var lblB = rowB.querySelector(".agent-progress-label");
		return srcA && srcA.getAttribute("data-source") === "dashboard" &&
			srcB && srcB.getAttribute("data-source") === "ai_plan" &&
			ticksB.length === 4 &&
			lblB && lblB.textContent.indexOf("Step 4/5") === 0;
	})()`)
	aiPctB := evalJS(t, ws, `Number(document.querySelector('[data-agent-row="`+runB.RunID+`"] [role="progressbar"]').getAttribute("aria-valuenow"))`)
	saveShot(t, ws, "adaptive-progress-expanded.png")

	// Toggle back off and verify Run B returns to rough dashboard estimate, removes plan ticks, and re-anchors progress down.
	prefOff := authed(t, ts, http.MethodPost, "/app/live/preferences", `{"show_progress_bar":false}`)
	readBody(t, prefOff)
	if prefOff.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences off status = %d", prefOff.StatusCode)
	}
	evalJS(t, ws, `window.__step23Live.refresh(); "ok"`)
	waitJS(t, ws, `(function(){
		var rowB = document.querySelector('[data-agent-row="`+runB.RunID+`"]');
		if (!rowB) return false;
		var barB = rowB.querySelector('[role="progressbar"]');
		var srcB = rowB.querySelector(".agent-progress-source");
		var ticksB = rowB.querySelectorAll(".agent-progress-tick");
		return !!barB &&
			srcB && srcB.getAttribute("data-source") === "dashboard" &&
			ticksB.length === 0 &&
			Number(barB.getAttribute("aria-valuenow")) < `+aiPctB+`;
	})()`)
	// Hold open briefly so any attached 23step CDP daemon captures the live visual frame.
	time.Sleep(1100 * time.Millisecond)
}

func TestDesktopAccurateProgressBarSettingBrowser(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(desktopDir, "settings.html")); err != nil {
		t.Skipf("client/desktop not initialized: %v", err)
	}

	const mockBridgeJS = `
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, showProgressBar: false, panelWidthPx: 400,
			dockEdge: "right", dockOffsetPct: 50, dockLocked: false, dockDisplayId: "",
			notifyPrivate: true, notifyBackground: false, notifyPlugins: false, notifySquads: true, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, questionFlashEnabled: true, questionSurfaceFlashEnabled: false, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true,
			startPopupsEnabled: true, questionPopupsEnabled: true, donePopupsEnabled: true,
			screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 4.8, donePopupSec: 12.0,
			autoUpdate: true, skippedUpdateVersion: ""
		};
		window.__payloadListeners = [];
		window.__settingsListeners = [];
		window.__buildSnap = function() {
			return {
				state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com",
				hasToken: true, tokenPreview: "st_ab…1234", preferences: Object.assign({}, window.__mockPrefs)
			};
		};
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve(window.__buildSnap()); },
			updateSettings: function(p) {
				window.__mockPrefs = Object.assign({}, window.__mockPrefs, p);
				var snap = window.__buildSnap();
				window.__settingsListeners.forEach(function(fn) {
					if (document.getElementById("pref-show-progress")) fn(snap);
					else fn(Object.assign({}, window.__mockPrefs));
				});
				return Promise.resolve(snap);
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
	fileServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(mockBridgeJS))
			return
		}
		if r.URL.Path == "/settings.html" || r.URL.Path == "/index.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, strings.TrimPrefix(r.URL.Path, "/")))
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
	t.Cleanup(fileServer.Close)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	} else if ln2, err2 := net.Listen("tcp", "127.0.0.1:0"); err2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port="+strconv.Itoa(freePort))
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	setChromeWindow(t, port, ws, 588, 740)

	// 1. Desktop Overlay Settings labels the opt-in toggle "Use accurate progress bar" (unchecked by default).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/settings.html"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-show-progress")`)
	settingsCheck := evalJS(t, ws, `(function(){
		var chk = document.getElementById("pref-show-progress");
		var row = chk.closest(".setting-row");
		var title = row ? row.querySelector(".setting-title").textContent.trim() : "";
		var desc = row ? row.querySelector(".setting-desc").textContent.trim() : "";
		return JSON.stringify({ checked: chk.checked, title: title, hasAgent: desc.indexOf("agent-provided") >= 0, hasRough: desc.indexOf("rough estimate") >= 0, hasOld: document.body.textContent.indexOf("Show live progress bar") >= 0 });
	})()`)
	if !strings.Contains(settingsCheck, `"checked":false`) || !strings.Contains(settingsCheck, `"title":"Use accurate progress bar"`) || !strings.Contains(settingsCheck, `"hasAgent":true`) || !strings.Contains(settingsCheck, `"hasRough":true`) || !strings.Contains(settingsCheck, `"hasOld":false`) {
		t.Fatalf("unexpected desktop settings toggle copy/state: %s", settingsCheck)
	}
	saveShot(t, ws, "desktop-settings-accurate-progress.png")

	// 2. Desktop Overlay index.html ALWAYS renders a rough progress bar by default (showProgressBar=false).
	setChromeWindow(t, port, ws, 480, 620)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/index.html"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__desktopOverlay && window.__payloadListeners && window.__payloadListeners.length > 0)`)

	evalJS(t, ws, `(function(){
		var now = Date.now();
		window.__payloadListeners.forEach(function(fn){
			fn({
				reason: "snapshot",
				show_progress_bar: false,
				agents: [{
					run_id: "desk-run-1",
					label: "Refine widget estimates",
					prompt: "Refine live widget progress bar estimates",
					visibility: "private",
					is_mine: true,
					running: true,
					finalized: false,
					status: "running",
					stage: "thinking",
					stage_label: "Thinking",
					thinking_level: "medium",
					thinking_label: "Medium",
					progress: 31,
					progress_ceiling: 38,
					progress_source: "telemetry",
					progress_label: "3 / ~10 steps · ~35s left",
					progress_detail: "Rough estimate from medium thinking profile · 3 of ~10 steps",
					plan_done: 0,
					plan_total: 0,
					live_start_ms: now - 15000,
					duration_ms: 15000,
					duration_label: "15s",
					token_summary: "4.2k tokens"
				}]
			});
		});
		window.__desktopOverlay.expand();
		return "ok";
	})()`)
	waitJS(t, ws, `(function(){
		var row = document.querySelector('[data-agent-row="desk-run-1"]');
		if (!row) return false;
		var bar = row.querySelector('[role="progressbar"]');
		var src = row.querySelector('.agent-progress-source');
		var ticks = row.querySelectorAll('.agent-progress-tick');
		return bar && Number(bar.getAttribute("aria-valuenow")) >= 31 &&
			src && src.getAttribute("data-source") === "telemetry" && src.textContent === "Rough est" &&
			ticks.length === 0;
	})()`)
	saveShot(t, ws, "desktop-overlay-rough-progress.png")

	// 3. Enabling accurate progress bar switches the bar to agent plan estimates (with step ticks),
	//    and toggling back off restores the rough estimate and re-anchors progress down from 74%.
	evalJS(t, ws, `(function(){
		var now = Date.now();
		window.__payloadListeners.forEach(function(fn){
			fn({
				reason: "settings_changed",
				show_progress_bar: true,
				agents: [{
					run_id: "desk-run-1",
					label: "Refine widget estimates",
					prompt: "Refine live widget progress bar estimates",
					visibility: "private",
					is_mine: true,
					running: true,
					finalized: false,
					status: "running",
					stage: "tool",
					stage_label: "Running tool",
					thinking_level: "medium",
					thinking_label: "Medium",
					progress: 74,
					progress_ceiling: 82,
					progress_source: "ai_plan",
					progress_label: "Step 4/5 · ~15s left",
					progress_detail: "AI checklist: 3 of 5 steps completed",
					plan_done: 3,
					plan_total: 5,
					live_start_ms: now - 20000,
					duration_ms: 20000,
					duration_label: "20s",
					token_summary: "6.1k tokens"
				}]
			});
		});
		return "ok";
	})()`)
	waitJS(t, ws, `(function(){
		var row = document.querySelector('[data-agent-row="desk-run-1"]');
		if (!row) return false;
		var bar = row.querySelector('[role="progressbar"]');
		var src = row.querySelector('.agent-progress-source');
		var ticks = row.querySelectorAll('.agent-progress-tick');
		return bar && Number(bar.getAttribute("aria-valuenow")) >= 74 &&
			src && src.getAttribute("data-source") === "ai_plan" && src.textContent === "AI plan" &&
			ticks.length === 4;
	})()`)
	saveShot(t, ws, "desktop-overlay-accurate-progress.png")

	evalJS(t, ws, `(function(){
		var now = Date.now();
		window.__payloadListeners.forEach(function(fn){
			fn({
				reason: "settings_changed",
				show_progress_bar: false,
				agents: [{
					run_id: "desk-run-1",
					label: "Refine widget estimates",
					prompt: "Refine live widget progress bar estimates",
					visibility: "private",
					is_mine: true,
					running: true,
					finalized: false,
					status: "running",
					stage: "tool",
					stage_label: "Running tool",
					thinking_level: "medium",
					thinking_label: "Medium",
					progress: 34,
					progress_ceiling: 41,
					progress_source: "dashboard",
					progress_label: "4 / ~12 steps · ~30s left",
					progress_detail: "Rough estimate calibrated from 5 dashboard runs · 4 of ~12 steps",
					plan_done: 0,
					plan_total: 0,
					live_start_ms: now - 21000,
					duration_ms: 21000,
					duration_label: "21s",
					token_summary: "6.2k tokens"
				}]
			});
		});
		return "ok";
	})()`)
	waitJS(t, ws, `(function(){
		var row = document.querySelector('[data-agent-row="desk-run-1"]');
		if (!row) return false;
		var bar = row.querySelector('[role="progressbar"]');
		var src = row.querySelector('.agent-progress-source');
		var ticks = row.querySelectorAll('.agent-progress-tick');
		return bar && Number(bar.getAttribute("aria-valuenow")) < 50 &&
			src && src.getAttribute("data-source") === "dashboard" && src.textContent === "Dashboard" &&
			ticks.length === 0;
	})()`)
	time.Sleep(1100 * time.Millisecond)
}
