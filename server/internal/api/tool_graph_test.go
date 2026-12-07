package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStepToolNetworkShellGraph(t *testing.T) {
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Seed a rich live run covering Shell, Network/HTTP, MCP, Files (with disambiguated basenames), and Subagents.
	reqBody, _ := json.Marshal(map[string]any{
		"screen_w":  1440,
		"screen_h":  900,
		"scale":     1,
		"run_name":  "Checkout Stripe Sync",
		"workspace": "/repo",
		"prompt":    "Audit the Stripe webhook retry handler, test against the local API, and verify checkout in Chrome.",
	})
	runRes := authed(t, ts, http.MethodPost, "/runs", string(reqBody))
	var run contract.CreateRunResponse
	if err := decodeJSON(t, runRes, &run); err != nil {
		t.Fatal(err)
	}

	baseTS := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC)

	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 480, Y: 320, WindowTitle: "Checkout — Localhost", App: "Chrome",
		URL: "http://127.0.0.1:8080/checkout",
	}, false)
	putPNG(t, up.UploadURL, gridLabeled(t, "Checkout Preview", 480, 320))

	events := []tenant.TraceEvent{
		{
			ID: "ev-tg-1", RunID: run.RunID, Kind: "thought",
			Ts: baseTS.Add(1 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(1 * time.Second).UnixNano(),
			Harness: "antigravity", Model: "gemini-4-carbon",
			Text: "Inspecting both step.go files, querying Stripe MCP docs, and running Go tests.",
		},
		// Paired Read + result on internal/api/step.go
		{
			ID: "ev-tg-2", RunID: run.RunID, Kind: "tool_call",
			Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).UnixNano(),
			ToolName: "read_file", Args: `{"Path":"/repo/internal/api/step.go"}`, Status: "ok",
		},
		{
			ID: "ev-tg-3", RunID: run.RunID, Kind: "tool_result", DurationMS: 45,
			Ts: baseTS.Add(2500 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: baseTS.Add(2500 * time.Millisecond).UnixNano(),
			ToolName: "read_file", Args: `{"Path":"/repo/internal/api/step.go"}`, Result: "package api\n...", Status: "ok",
		},
		// Edit on internal/contract/step.go (same basename step.go -> disambiguated!)
		{
			ID: "ev-tg-4", RunID: run.RunID, Kind: "tool_call",
			Ts: baseTS.Add(3 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(3 * time.Second).UnixNano(),
			ToolName: "edit_file", Args: `{"Path":"/repo/internal/contract/step.go","Target":"old","Replacement":"new"}`, Status: "ok",
		},
		{
			ID: "ev-tg-5", RunID: run.RunID, Kind: "tool_result", DurationMS: 90,
			Ts: baseTS.Add(3500 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: baseTS.Add(3500 * time.Millisecond).UnixNano(),
			ToolName: "edit_file", Result: "Made 1 replacement", Status: "ok",
		},
		// MCP call
		{
			ID: "ev-tg-6", RunID: run.RunID, Kind: "tool_call",
			Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).UnixNano(),
			ToolName: "call_mcp_tool", Args: `{"ServerName":"stripe_stripe","ToolName":"get_balance_summary","Arguments":{}}`, Status: "ok",
		},
		{
			ID: "ev-tg-7", RunID: run.RunID, Kind: "tool_result", DurationMS: 640,
			Ts: baseTS.Add(4800 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: baseTS.Add(4800 * time.Millisecond).UnixNano(),
			ToolName: "call_mcp_tool", Result: `{"available":[{"amount":42000,"currency":"usd"}]}`, Status: "ok",
		},
		// Shell curl hitting external network endpoint (couples shell:curl -> net:api.stripe.com)
		{
			ID: "ev-tg-8", RunID: run.RunID, Kind: "tool_call",
			Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(5 * time.Second).UnixNano(),
			ToolName: "run_command", Args: `{"CommandLine":"curl -sS https://api.stripe.com/v1/webhook_endpoints"}`, Status: "ok",
		},
		{
			ID: "ev-tg-9", RunID: run.RunID, Kind: "tool_result", DurationMS: 510,
			Ts: baseTS.Add(5600 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: baseTS.Add(5600 * time.Millisecond).UnixNano(),
			ToolName: "run_command", Result: `{"data":[]}`, Status: "ok",
		},
		// Second read on internal/api/step.go so we can test multi-occurrence click cycling!
		{
			ID: "ev-tg-10", RunID: run.RunID, Kind: "tool_call",
			Ts: baseTS.Add(8 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(8 * time.Second).UnixNano(),
			ToolName: "read_file", Args: `{"Path":"/repo/internal/api/step.go","StartLine":50}`, Status: "ok",
		},
		{
			ID: "ev-tg-11", RunID: run.RunID, Kind: "tool_result", DurationMS: 30,
			Ts: baseTS.Add(8300 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: baseTS.Add(8300 * time.Millisecond).UnixNano(),
			ToolName: "read_file", Result: "func stepPage...", Status: "ok",
		},
		// Subagent delegation targeting localhost
		{
			ID: "ev-tg-12", RunID: run.RunID, Kind: "tool_call",
			Ts: baseTS.Add(9 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(9 * time.Second).UnixNano(),
			ToolName: "invoke_subagent", Args: `{"TypeName":"browser","Role":"Checkout QA","Prompt":"Open http://127.0.0.1:8080/checkout and verify retry banner"}`, Status: "ok",
		},
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, events); err != nil {
		t.Fatal(err)
	}

	// Daemon shell commands: 1 failed go test, 1 passing go test
	readBody(t, authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/commands",
		`{"command":"go test ./internal/api -run TestWebhook","shell":"zsh","exit_code":1,"duration_ms":1420,"started_at":"`+baseTS.Add(6*time.Second).Format(time.RFC3339)+`"}`))
	readBody(t, authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/commands",
		`{"command":"go test ./internal/api -run TestWebhook","shell":"zsh","exit_code":0,"duration_ms":1180,"started_at":"`+baseTS.Add(7*time.Second).Format(time.RFC3339)+`"}`))

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	// Also seed a pure screenshot-only run (0 tool calls / 0 commands) to confirm graph stays hidden.
	shotOnlyRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1440,"screen_h":900,"scale":1,"prompt":"Pure screenshot run"}`)
	var shotOnly contract.CreateRunResponse
	if err := decodeJSON(t, shotOnlyRes, &shotOnly); err != nil {
		t.Fatal(err)
	}
	upOnly := postFrame(t, ts, shotOnly.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 100, Y: 100, WindowTitle: "Finder", App: "Finder",
	}, false)
	putPNG(t, upOnly.UploadURL, gridLabeled(t, "Finder", 100, 100))
	readBody(t, authed(t, ts, http.MethodPost, "/runs/"+shotOnly.RunID+"/finalize", `{}`))
	shotShareRes := authed(t, ts, http.MethodPost, "/runs/"+shotOnly.RunID+"/share", "{}")
	var shotShare contract.ShareResponse
	if err := decodeJSON(t, shotShareRes, &shotShare); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1440, 960)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
	})
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// Verify screenshot-only run hides #toolgraphsec cleanly.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shotShare.ShareID})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && typeof window.__step.toolGraph === "function"`)
	if hidden := evalJS(t, ws, `String(document.getElementById("toolgraphsec").hidden)`); hidden != "true" {
		t.Fatalf("expected #toolgraphsec hidden on screenshot-only run, got %s", hidden)
	}

	// Navigate to rich multi-surface run.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
	})
	waitJS(t, ws, `window.__step && window.__step.toolGraph && window.__step.toolGraph().visible === true`)

	// Verify placement below #threadsec inside aside.card and desktop space-filling stretch.
	layoutJSON := evalJS(t, ws, `JSON.stringify((function () {
		var aside = document.querySelector("aside.card");
		var thread = document.getElementById("threadsec");
		var tg = document.getElementById("toolgraphsec");
		var stageWrap = document.querySelector(".stage-wrap");
		var ar = aside.getBoundingClientRect();
		var tr = thread.getBoundingClientRect();
		var gr = tg.getBoundingClientRect();
		var sr = stageWrap.getBoundingClientRect();
		return {
			insideAside: aside.contains(tg),
			belowThread: gr.top >= tr.bottom - 1,
			hasFillClass: aside.classList.contains("is-fill-space"),
			asideBottomDiff: Math.abs(ar.bottom - sr.bottom),
			svgNodes: document.querySelectorAll("#toolgraph .tg-node").length,
			svgArcs: document.querySelectorAll("#toolgraph .tg-arc").length,
			svgSpokes: document.querySelectorAll("#toolgraph .tg-spoke").length,
			overflowX: document.documentElement.scrollWidth - window.innerWidth
		};
	})())`)
	var lay struct {
		InsideAside     bool    `json:"insideAside"`
		BelowThread     bool    `json:"belowThread"`
		HasFillClass    bool    `json:"hasFillClass"`
		AsideBottomDiff float64 `json:"asideBottomDiff"`
		SvgNodes        int     `json:"svgNodes"`
		SvgArcs         int     `json:"svgArcs"`
		SvgSpokes       int     `json:"svgSpokes"`
		OverflowX       int     `json:"overflowX"`
	}
	if err := json.Unmarshal([]byte(layoutJSON), &lay); err != nil {
		t.Fatalf("layout json %v: %s", err, layoutJSON)
	}
	if !lay.InsideAside || !lay.BelowThread {
		t.Fatalf("expected #toolgraphsec inside aside.card below #threadsec: %+v", lay)
	}
	if !lay.HasFillClass || lay.AsideBottomDiff > 4 {
		t.Fatalf("expected aside.card to stretch flush with .stage-wrap bottom: %+v", lay)
	}
	if lay.SvgNodes < 6 || lay.SvgSpokes != lay.SvgNodes || lay.SvgArcs < 3 {
		t.Fatalf("unexpected SVG node/spoke/arc counts: %+v", lay)
	}
	if lay.OverflowX > 0 {
		t.Fatalf("unexpected horizontal overflow: %dpx", lay.OverflowX)
	}

	// Verify surface extraction,paired call/result deduplication, basename disambiguation, and coupled network edges.
	stateJSON := evalJS(t, ws, `JSON.stringify(window.__step.toolGraph())`)
	var state struct {
		Visible     bool  `json:"visible"`
		TotalCalls  int   `json:"totalCalls"`
		TotalErrors int   `json:"totalErrors"`
		Nodes       []struct {
			Key      string `json:"key"`
			Surface  string `json:"surface"`
			Tag      string `json:"tag"`
			Label    string `json:"label"`
			Calls    int    `json:"calls"`
			ErrCount int    `json:"errCount"`
			Moments  []int  `json:"moments"`
		} `json:"nodes"`
		Edges []struct {
			From    string `json:"from"`
			To      string `json:"to"`
			Coupled bool   `json:"coupled"`
		} `json:"edges"`
	}
	if err := json.Unmarshal([]byte(stateJSON), &state); err != nil {
		t.Fatalf("toolGraph state %v: %s", err, stateJSON)
	}
	// 8 logical invocations: read(1), edit(1), mcp(1), curl(1), go test fail(1), go test pass(1), read(2), invoke_subagent(1).
	if state.TotalCalls != 8 || state.TotalErrors != 1 {
		t.Fatalf("expected 8 deduplicated calls and 1 error, got calls=%d errors=%d:\n%s", state.TotalCalls, state.TotalErrors, stateJSON)
	}

	byKey := map[string]int{}
	labels := map[string]string{}
	for _, n := range state.Nodes {
		byKey[n.Key] = n.Calls
		labels[n.Key] = n.Label
	}
	for _, wantKey := range []string{
		"shell:go test",
		"shell:curl",
		"net:api.stripe.com",
		"net:127.0.0.1:8080",
		"file:internal/api/step.go",
		"file:internal/contract/step.go",
	} {
		if byKey[wantKey] < 1 {
			t.Fatalf("missing expected node %q in %s", wantKey, stateJSON)
		}
	}
	if labels["file:internal/api/step.go"] != "api/step.go" || labels["file:internal/contract/step.go"] != "contract/step.go" {
		t.Fatalf("expected disambiguated file labels api/step.go & contract/step.go, got %q & %q",
			labels["file:internal/api/step.go"], labels["file:internal/contract/step.go"])
	}
	if byKey["file:internal/api/step.go"] != 2 || byKey["shell:go test"] != 2 {
		t.Fatalf("expected 2 calls each on api/step.go and go test, got %v", byKey)
	}

	// Clicking file:internal/api/step.go reveals tool_call (excluded by default) and cycles occurrences 1 -> 2!
	evalJS(t, ws, `document.querySelector('#toolgraph .tg-node[data-tg-key="file:internal/api/step.go"]').dispatchEvent(new MouseEvent("click", {bubbles: true}))`)
	firstIdx := evalJS(t, ws, `String(window.__step.index)`)
	stageHidden := evalJS(t, ws, `String(document.getElementById("tracecard").hidden)`)
	if stageHidden != "false" {
		t.Fatalf("clicking a tool_call node should reveal #tracecard on stage, hidden=%s", stageHidden)
	}
	evalJS(t, ws, `document.querySelector('#toolgraph .tg-node[data-tg-key="file:internal/api/step.go"]').dispatchEvent(new MouseEvent("click", {bubbles: true}))`)
	secondIdx := evalJS(t, ws, `String(window.__step.index)`)
	if firstIdx == secondIdx {
		t.Fatalf("expected second click on multi-call node to cycle timeline index, stayed at %s", firstIdx)
	}

	// Filter to Network surface pill -> shows only network/MCP nodes.
	evalJS(t, ws, `document.querySelector('#toolgraphfilters button[data-tg-filter="network"]').click()`)
	nonNet := evalJS(t, ws, `String(document.querySelectorAll('#toolgraph .tg-node:not([data-tg-surface="network"])').length)`)
	if nonNet != "0" {
		t.Fatalf("expected 0 non-network SVG nodes when filtered to network, got %s", nonNet)
	}
	// Reset filter to All for screenshot inspection
	evalJS(t, ws, `document.querySelector('#toolgraphfilters button[data-tg-filter="all"]').click()`)

	if shotDir := os.Getenv("STEP23_VISUAL_DIR"); shotDir != "" {
		_ = os.MkdirAll(shotDir, 0o755)
		t.Setenv("STEP23_ARTIFACT_DIR", shotDir)
		saveFull(t, ws, "tool-graph-desktop.png")
	}

	// Verify mobile (390x844) layout disables stretch and causes zero horizontal overflow.
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	waitJS(t, ws, `window.innerWidth <= 960`)
	evalJS(t, ws, `window.dispatchEvent(new Event("resize"))`)
	mobileCheck := evalJS(t, ws, `JSON.stringify({
		fillSpace: document.querySelector("aside.card").classList.contains("is-fill-space"),
		overflowX: Math.max(0, document.documentElement.scrollWidth - document.documentElement.clientWidth)
	})`)
	if mobileCheck != `{"fillSpace":false,"overflowX":0}` {
		t.Fatalf("unexpected mobile layout state: %s", mobileCheck)
	}
	_ = filepath.Join(dir, "done")
}
