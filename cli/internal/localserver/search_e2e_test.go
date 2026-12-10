package localserver

import (
	"bytes"
	"encoding/json"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/coder/websocket"
)

// TestLocalSessionsRunsAndReplaysSearchE2EInChrome exercises end-to-end browser search
// across local `23step serve` Sessions (/app/sessions), Session Detail (/app/sessions/{id}),
// Runs (/app/runs in Cards & List layouts), and Replays (/s/{id}) in real headless Chrome.
func TestLocalSessionsRunsAndReplaysSearchE2EInChrome(t *testing.T) {
	chrome := findTourTestChrome()
	if chrome == "" {
		t.Skip("Chrome / chrome-headless-shell not installed")
	}

	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-search-e2e",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Mark product tour complete so the first-visit overlay never intercepts clicks.
	tourReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/tour", strings.NewReader(`{"action":"complete"}`))
	tourReq.Header.Set("Content-Type", "application/json")
	tourReq.Header.Set("Origin", ts.URL)
	tourResp, err := http.DefaultClient.Do(tourReq)
	if err != nil || tourResp.StatusCode != http.StatusOK {
		t.Fatalf("complete tour failed: err=%v resp=%v", err, tourResp)
	}
	tourResp.Body.Close()

	createRun := func(payload map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(payload)
		resp, err := http.Post(ts.URL+"/runs", "application/json", bytes.NewReader(raw))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /runs err=%v status=%v", err, resp)
		}
		var out contract.CreateRunResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode CreateRunResponse: %v", err)
		}
		resp.Body.Close()
		return out.RunID
	}

	uploadFrame := func(runID string, seq int, tsStr, title, app, rawURL, desc string, col color.RGBA) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"seq":          seq,
			"trigger":      "click",
			"ts":           tsStr,
			"x":            64,
			"y":            48,
			"width":        320,
			"height":       180,
			"window_title": title,
			"app":          app,
			"url":          rawURL,
			"description":  desc,
		})
		fResp, err := http.Post(ts.URL+"/runs/"+runID+"/frames", "application/json", bytes.NewReader(body))
		if err != nil || fResp.StatusCode != http.StatusOK {
			t.Fatalf("POST frame %d err=%v status=%v", seq, err, fResp)
		}
		var up contract.FrameUpload
		_ = json.NewDecoder(fResp.Body).Decode(&up)
		fResp.Body.Close()

		pngBytes := makeTestPNG(t, 320, 180, col)
		putReq, _ := http.NewRequest(http.MethodPut, up.UploadURL, bytes.NewReader(pngBytes))
		putReq.Header.Set("Content-Type", contract.ImageContentType)
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		putResp, err := http.DefaultClient.Do(putReq)
		if err != nil || putResp.StatusCode != http.StatusOK {
			t.Fatalf("PUT frame %d err=%v status=%v", seq, err, putResp)
		}
		putResp.Body.Close()
	}

	postOTLP := func(rawJSON string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(rawJSON))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			var body []byte
			if resp != nil {
				body, _ = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			t.Fatalf("POST /v1/traces err=%v body=%s", err, string(body))
		}
		resp.Body.Close()
	}

	recordMCPCommand := func(runID, cmdStr, cwd string, exitCode int) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "record_command",
				"arguments": map[string]any{
					"run_id":    runID,
					"command":   cmdStr,
					"cwd":       cwd,
					"shell":     "zsh",
					"exit_code": exitCode,
				},
			},
		})
		resp, err := http.Post(ts.URL+"/mcp", "application/json", bytes.NewReader(payload))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /mcp record_command err=%v status=%v", err, resp)
		}
		resp.Body.Close()
	}

	postComment := func(runID, text string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"text": text})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/s/"+runID+"/comments", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated) {
			t.Fatalf("POST /s/%s/comments err=%v status=%v", runID, err, resp)
		}
		resp.Body.Close()
	}

	finalizeRun := func(runID, body string) {
		t.Helper()
		resp, err := http.Post(ts.URL+"/runs/"+runID+"/finalize", "application/json", strings.NewReader(body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /runs/%s/finalize err=%v status=%v", runID, err, resp)
		}
		resp.Body.Close()
	}

	// --- Seed realistic multi-session, multi-run local dataset ---
	// Session A ("sess-search-checkout"):
	//   - runA1: foreground, screenshots, thought ("checkout taxation"), tool_call/tool_result (tax_rounding_spec.rb, HALF_EVEN_MATCH),
	//            command (go test ./internal/tax/...), assistant_response ("checkout tax"), comment ("QA verified rounding_drift_bug").
	//   - runA2: foreground follow-up, finalized with error outcome + failing command.
	//   - runA3: background subagent linked to runA1, finalized as killed.
	runA1 := createRun(map[string]any{
		"session_id":    "sess-search-checkout",
		"session_title": "Checkout Tax Engine",
		"run_name":      "Checkout tax turn 1",
		"prompt":        "Fix the checkout tax calculation for EU invoices",
		"hostname":      "mac-alpha",
		"git_repo":      "acme/billing",
		"git_branch":    "feat/tax-rounding",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
	})
	uploadFrame(runA1, 1, "2026-12-03T10:00:00Z", "Storefront Home", "Chrome", "http://127.0.0.1:3000/home", "Loaded storefront", color.RGBA{R: 25, G: 35, B: 55, A: 255})
	uploadFrame(runA1, 2, "2026-12-03T10:00:02Z", "Checkout Page", "Chrome", "http://127.0.0.1:3000/checkout", "Saw rounding_drift_bug on checkout screen", color.RGBA{R: 55, G: 35, B: 25, A: 255})
	// 2026-12-03T10:00:00Z = 1796292000s
	postOTLP(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "step23.session_id", "value": {"stringValue": "sess-search-checkout"}},
					{"key": "step23.run_id", "value": {"stringValue": "` + runA1 + `"}},
					{"key": "service.name", "value": {"stringValue": "claude-code"}}
				]
			},
			"scopeSpans": [{
				"spans": [
					{
						"traceId": "aa11223344556677889900aabbccd001",
						"spanId": "1111000000000001",
						"name": "generate_content claude-sonnet-4-5",
						"startTimeUnixNano": "1796292003000000000",
						"endTimeUnixNano": "1796292003500000000",
						"attributes": [
							{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
							{"key": "gen_ai.request.model", "value": {"stringValue": "claude-sonnet-4-5"}},
							{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"Comparing checkout taxation notes against EU VAT rules\"}]}]"}}
						]
					},
					{
						"traceId": "aa11223344556677889900aabbccd001",
						"spanId": "1111000000000002",
						"name": "execute_tool read_file",
						"startTimeUnixNano": "1796292004000000000",
						"endTimeUnixNano": "1796292004500000000",
						"attributes": [
							{"key": "gen_ai.operation.name", "value": {"stringValue": "execute_tool"}},
							{"key": "gen_ai.request.model", "value": {"stringValue": "claude-sonnet-4-5"}},
							{"key": "gen_ai.tool.name", "value": {"stringValue": "read_file"}},
							{"key": "gen_ai.tool.call.arguments", "value": {"stringValue": "{\"path\":\"internal/tax_rounding_spec.rb\"}"}},
							{"key": "gen_ai.tool.call.result", "value": {"stringValue": "HALF_EVEN_MATCH failed with rounding_drift_bug"}}
						]
					},
					{
						"traceId": "aa11223344556677889900aabbccd001",
						"spanId": "1111000000000003",
						"name": "generate_content claude-sonnet-4-5",
						"startTimeUnixNano": "1796292005000000000",
						"endTimeUnixNano": "1796292005500000000",
						"attributes": [
							{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
							{"key": "gen_ai.request.model", "value": {"stringValue": "claude-sonnet-4-5"}},
							{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"text\",\"content\":\"Patched tax_rounding.go to fix checkout tax calculation cleanly\"}]}]"}}
						]
					}
				]
			}]
		}]
	}`)
	recordMCPCommand(runA1, "go test ./internal/tax/... -run TestHalfEven", "/workspace/billing", 0)
	postComment(runA1, "QA verified rounding_drift_bug in staging")
	finalizeRun(runA1, `{"outcome":"completed"}`)

	runA2 := createRun(map[string]any{
		"session_id":    "sess-search-checkout",
		"session_title": "Checkout Tax Engine",
		"previous_step": runA1,
		"run_name":      "Checkout tax regression",
		"prompt":        "Run checkout tax regression suite",
		"hostname":      "mac-alpha",
		"git_repo":      "acme/billing",
		"git_branch":    "feat/tax-rounding",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
	})
	postOTLP(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "step23.session_id", "value": {"stringValue": "sess-search-checkout"}},
					{"key": "step23.run_id", "value": {"stringValue": "` + runA2 + `"}},
					{"key": "service.name", "value": {"stringValue": "claude-code"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "aa11223344556677889900aabbccd002",
					"spanId": "2222000000000001",
					"name": "generate_content claude-sonnet-4-5",
					"startTimeUnixNano": "1796292060000000000",
					"endTimeUnixNano": "1796292060500000000",
					"attributes": [
						{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
						{"key": "gen_ai.request.model", "value": {"stringValue": "claude-sonnet-4-5"}},
						{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"text\",\"content\":\"Regression suite reported exit_code: 1 on invoice_vat\"}]}]"}}
					]
				}]
			}]
		}]
	}`)
	recordMCPCommand(runA2, "go test ./internal/tax/... -run TestInvoiceVAT", "/workspace/billing", 1)
	finalizeRun(runA2, `{"outcome":"error"}`)

	runA3 := createRun(map[string]any{
		"session_id":      "sess-search-checkout-sub",
		"session_title":   "Checkout Tax Engine",
		"previous_step":   runA1,
		"run_name":        "Checkout tax snapshot verifier",
		"prompt":          "Verify checkout tax snapshot fixtures",
		"hostname":        "mac-alpha",
		"git_repo":        "acme/billing",
		"git_branch":      "feat/tax-rounding",
		"is_background":   true,
		"background_kind": "subagent",
		"agent_name":      "verifier",
		"agent_role":      "QA SpecChecker",
		"screen_w":        640,
		"screen_h":        360,
		"scale":           1,
	})
	postOTLP(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "step23.session_id", "value": {"stringValue": "sess-search-checkout-sub"}},
					{"key": "step23.run_id", "value": {"stringValue": "` + runA3 + `"}},
					{"key": "service.name", "value": {"stringValue": "claude-code"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "aa11223344556677889900aabbccd003",
					"spanId": "3333000000000001",
					"name": "generate_content claude-sonnet-4-5",
					"startTimeUnixNano": "1796292090000000000",
					"endTimeUnixNano": "1796292090500000000",
					"attributes": [
						{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
						{"key": "gen_ai.request.model", "value": {"stringValue": "claude-sonnet-4-5"}},
						{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"Scanning checkout tax snapshots\"}]}]"}}
					]
				}]
			}]
		}]
	}`)
	finalizeRun(runA3, `{"outcome":"stopped","killed":true}`)

	// Session B ("sess-search-taxation"): contains "checkout taxation" (NOT exact "checkout tax") and case-sensitive "TokenABC".
	runB1 := createRun(map[string]any{
		"session_id":    "sess-search-taxation",
		"session_title": "Taxation Docs & Deploy",
		"run_name":      "Taxation docs runbook",
		"prompt":        "Update checkout taxation documentation for deploy/eu-payments",
		"hostname":      "linux-beta",
		"git_repo":      "acme/docs",
		"git_branch":    "main",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
	})
	postOTLP(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "step23.session_id", "value": {"stringValue": "sess-search-taxation"}},
					{"key": "step23.run_id", "value": {"stringValue": "` + runB1 + `"}},
					{"key": "service.name", "value": {"stringValue": "codex"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "aa11223344556677889900aabbccd004",
					"spanId": "4444000000000001",
					"name": "generate_content gpt-5",
					"startTimeUnixNano": "1796292120000000000",
					"endTimeUnixNano": "1796292120500000000",
					"attributes": [
						{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
						{"key": "gen_ai.request.model", "value": {"stringValue": "gpt-5"}},
						{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"tool_call\",\"name\":\"write_file\",\"arguments\":{\"path\":\"docs/taxation.md\"}},{\"type\":\"text\",\"content\":\"Published taxation docs with TokenABC and lowercase tokenabc\"}]}]"}}
					]
				}]
			}]
		}]
	}`)
	finalizeRun(runB1, `{"outcome":"completed"}`)

	// Session C ("sess-search-live"): live/unfinalized run for is:running search checks.
	runC1 := createRun(map[string]any{
		"session_id":    "sess-search-live",
		"session_title": "Live Infra Monitor",
		"run_name":      "Cluster probe monitor",
		"prompt":        "Monitor cluster health probes",
		"hostname":      "mac-alpha",
		"git_repo":      "acme/infra",
		"git_branch":    "ops/probes",
		"screen_w":      640,
		"screen_h":      360,
		"scale":         1,
	})
	postOTLP(`{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "step23.session_id", "value": {"stringValue": "sess-search-live"}},
					{"key": "step23.run_id", "value": {"stringValue": "` + runC1 + `"}},
					{"key": "service.name", "value": {"stringValue": "gemini"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "aa11223344556677889900aabbccd005",
					"spanId": "5555000000000001",
					"name": "generate_content gemini-2.5-pro",
					"startTimeUnixNano": "1796292150000000000",
					"endTimeUnixNano": "1796292150500000000",
					"attributes": [
						{"key": "gen_ai.operation.name", "value": {"stringValue": "generate_content"}},
						{"key": "gen_ai.request.model", "value": {"stringValue": "gemini-2.5-pro"}},
						{"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"model\",\"parts\":[{\"type\":\"reasoning\",\"content\":\"Checking live readiness endpoints\"}]}]"}}
					]
				}]
			}]
		}]
	}`)

	ws := startAndConnectTourChrome(t, chrome, ts.URL+"/app/sessions")
	defer ws.Close(websocket.StatusNormalClosure, "")

	waitTourJS(t, ws, `document.querySelectorAll(".session-card").length === 3`)

	submitFormSearch := func(formSel, query, scope string) {
		t.Helper()
		qJSON, _ := json.Marshal(query)
		scJSON, _ := json.Marshal(scope)
		evalTourJS(t, ws, `(function(){
			var f = document.querySelector(`+jsonQuote(formSel)+`);
			if (!f) throw new Error("missing form " + `+jsonQuote(formSel)+`);
			var inp = f.querySelector('input[name="q"]');
			var sel = f.querySelector('select[name="in"]');
			inp.value = `+string(qJSON)+`;
			if (sel) sel.value = `+string(scJSON)+`;
			f.querySelector('button[type="submit"]').click();
			return "ok";
		})()`)
	}

	// =========================================================================
	// PART A: Searching Sessions (/app/sessions) interactively in Chrome
	// =========================================================================
	// 1. Exact phrase `"checkout tax"` matches ONLY Session A (excludes Session B "checkout taxation"),
	//    renders highlighted .session-search-hit, per-run .session-run-hit, and active Query pill.
	submitFormSearch("#sessions-filter-form", `"checkout tax"`, "")
	waitTourJS(t, ws, `location.pathname === "/app/sessions" && new URLSearchParams(location.search).get("q") === '"checkout tax"' && document.querySelectorAll(".session-card").length === 1`)

	sessExact := evalTourJS(t, ws, `JSON.stringify({
		ids: Array.prototype.map.call(document.querySelectorAll(".session-card"), function(el){ return el.getAttribute("data-session-id"); }),
		topMarks: Array.prototype.map.call(document.querySelectorAll(".session-search-hit mark"), function(m){ return m.textContent; }),
		runMarks: Array.prototype.map.call(document.querySelectorAll(".session-run-hit mark"), function(m){ return m.textContent; }),
		pillText: document.querySelector(".active-filter-pills") ? document.querySelector(".active-filter-pills").textContent : "",
		detailHref: document.querySelector(".session-title a") ? document.querySelector(".session-title a").getAttribute("href") : ""
	})`)
	var sessExactGot struct {
		IDs        []string `json:"ids"`
		TopMarks   []string `json:"topMarks"`
		RunMarks   []string `json:"runMarks"`
		PillText   string   `json:"pillText"`
		DetailHref string   `json:"detailHref"`
	}
	if err := json.Unmarshal([]byte(sessExact), &sessExactGot); err != nil {
		t.Fatalf("unmarshal sessExact: %v (%s)", err, sessExact)
	}
	if len(sessExactGot.IDs) != 1 || sessExactGot.IDs[0] != "sess-search-checkout" {
		t.Fatalf("expected only sess-search-checkout, got %+v", sessExactGot)
	}
	if len(sessExactGot.TopMarks) == 0 || !strings.EqualFold(sessExactGot.TopMarks[0], "checkout tax") || len(sessExactGot.RunMarks) < 2 {
		t.Fatalf("expected highlighted exact phrase on session + preview runs, got %+v", sessExactGot)
	}
	if !strings.Contains(sessExactGot.DetailHref, "/app/sessions/sess-search-checkout?q=") {
		t.Fatalf("expected session link to propagate ?q=, got %q", sessExactGot.DetailHref)
	}

	// 2. Scope `in=prompts` skips terms that only exist in frame description / tool result / comment -> empty state!
	submitFormSearch("#sessions-filter-form", "rounding_drift_bug", "prompts")
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("in") === "prompts" && document.querySelector(".empty h2") && document.querySelector(".empty h2").textContent.indexOf("No matching sessions") >= 0`)

	// Switching scope back to Everything finds Session A via its frame/tool/comment hit.
	submitFormSearch("#sessions-filter-form", "rounding_drift_bug", "")
	waitTourJS(t, ws, `(new URLSearchParams(location.search).get("in") || "") === "" && document.querySelectorAll(".session-card").length === 1 && document.querySelector(".session-search-hit mark") !== null`)

	// 3. Advanced local search syntax on /app/sessions:
	//    case-sensitive, wildcard, negation, field qualifier, status/media qualifiers.
	sessionSyntaxCases := []struct {
		query   string
		wantIDs []string
	}{
		{query: `case:"TokenABC"`, wantIDs: []string{"sess-search-taxation"}},
		{query: `case:"TOKENABC"`, wantIDs: []string{}},
		{query: `*_spec.rb`, wantIDs: []string{"sess-search-checkout"}},
		{query: `checkout -documentation`, wantIDs: []string{"sess-search-checkout"}},
		{query: `tool:write_file`, wantIDs: []string{"sess-search-taxation"}},
		{query: `has:screenshots`, wantIDs: []string{"sess-search-checkout"}},
		{query: `is:running`, wantIDs: []string{"sess-search-live"}},
		{query: `is:killed`, wantIDs: []string{"sess-search-checkout"}},
	}
	for _, tc := range sessionSyntaxCases {
		submitFormSearch("#sessions-filter-form", tc.query, "")
		wantCount := len(tc.wantIDs)
		waitTourJS(t, ws, `new URLSearchParams(location.search).get("q") === `+jsonQuote(tc.query)+` && document.querySelectorAll(".session-card").length === `+itoa(wantCount))
		gotRaw := evalTourJS(t, ws, `JSON.stringify(Array.prototype.map.call(document.querySelectorAll(".session-card"), function(el){ return el.getAttribute("data-session-id"); }))`)
		wantRaw, _ := json.Marshal(tc.wantIDs)
		if gotRaw != string(wantRaw) {
			t.Fatalf("sessions query %q: got %s, want %s", tc.query, gotRaw, string(wantRaw))
		}
	}

	// 4. Combine query ("checkout") + Harness facet auto-submit ("codex") -> only Session B;
	//    removing the Harness active-filter pill preserves q="checkout" -> both A and B; Clear restores all 3.
	submitFormSearch("#sessions-filter-form", "checkout", "")
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("q") === "checkout" && document.querySelectorAll(".session-card").length === 2`)
	evalTourJS(t, ws, `(function(){
		var sel = document.querySelector('#sessions-filter-form select[name="harness"]');
		sel.value = "codex";
		sel.dispatchEvent(new Event("change", {bubbles: true}));
		return "ok";
	})()`)
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("harness") === "codex" && document.querySelectorAll(".session-card").length === 1`)
	evalTourJS(t, ws, `(function(){
		var pills = document.querySelectorAll(".active-filter-pills a.active-pill");
		for (var i = 0; i < pills.length; i++) {
			if (pills[i].textContent.indexOf("Harness:") >= 0) { pills[i].click(); return "ok"; }
		}
		throw new Error("Harness active pill not found");
	})()`)
	waitTourJS(t, ws, `!new URLSearchParams(location.search).get("harness") && new URLSearchParams(location.search).get("q") === "checkout" && document.querySelectorAll(".session-card").length === 2`)
	evalTourJS(t, ws, `document.querySelector(".clear-all-link").click(); "ok"`)
	waitTourJS(t, ws, `!new URLSearchParams(location.search).get("q") && document.querySelectorAll(".session-card").length === 3`)

	// =========================================================================
	// PART B: Click-through Sessions search -> Session Detail -> Replay
	// =========================================================================
	submitFormSearch("#sessions-filter-form", `"checkout tax"`, "")
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("q") === '"checkout tax"' && document.querySelectorAll(".session-card").length === 1`)
	evalTourJS(t, ws, `document.querySelector(".session-title a").click(); "ok"`)
	waitTourJS(t, ws, `location.pathname === "/app/sessions/sess-search-checkout" && document.querySelector(".session-detail-query-bar") !== null && document.querySelectorAll(".step-card mark").length >= 2`)

	// Verify session detail "Open replay →" link carries ?q= and "Clear highlight" strips ?q=.
	detailReplayHref := evalTourJS(t, ws, `document.querySelector('li.step-card[data-run-id="`+runA1+`"] a[href*="/s/`+runA1+`"]').getAttribute("href")`)
	if !strings.Contains(detailReplayHref, "/s/"+runA1+"?q=") {
		t.Fatalf("expected session detail run link to carry ?q=, got %q", detailReplayHref)
	}
	evalTourJS(t, ws, `document.querySelector(".session-detail-query-bar a").click(); "ok"`)
	waitTourJS(t, ws, `location.pathname === "/app/sessions/sess-search-checkout" && !new URLSearchParams(location.search).get("q") && document.querySelector(".session-detail-query-bar") === null`)

	// =========================================================================
	// PART C: Searching Runs (/app/runs) in Cards + List + Toggles + Click-through
	// =========================================================================
	tourCDPCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs"})
	waitTourJS(t, ws, `location.pathname === "/app/runs" && document.querySelectorAll(".step-card").length === 5`)

	// 1. Exact phrase `"checkout tax"` matches the 3 runs in Session A (NOT runB1 "checkout taxation" or runC1).
	submitFormSearch("#steps-filter-form", `"checkout tax"`, "")
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("q") === '"checkout tax"' && document.querySelectorAll(".step-card").length === 3 && document.querySelectorAll(".search-hit mark").length >= 3`)

	// 2. Switch to List layout while preserving q, then filter Prompts vs Background tabs.
	evalTourJS(t, ws, `document.querySelector('.layout-seg a[href*="layout=list"]').click(); "ok"`)
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("layout") === "list" && new URLSearchParams(location.search).get("q") === '"checkout tax"' && document.querySelectorAll("tr.step-row").length === 3 && document.querySelectorAll(".list-step-sub mark").length >= 3`)

	evalTourJS(t, ws, `document.querySelector('.type-seg a[href*="kind=prompts"]').click(); "ok"`)
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("kind") === "prompts" && new URLSearchParams(location.search).get("q") === '"checkout tax"' && document.querySelectorAll("tr.step-row").length === 2`)

	evalTourJS(t, ws, `document.querySelector('.type-seg a[href*="kind=background"]').click(); "ok"`)
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("kind") === "background" && document.querySelectorAll("tr.step-row").length === 1 && document.querySelector('tr.step-row[data-run-id="`+runA3+`"]') !== null`)

	// Return to All + Cards and combine q with "With errors" and "With screenshots" quick toggles.
	evalTourJS(t, ws, `document.querySelector('.type-seg a.type-seg-btn').click(); "ok"`)
	waitTourJS(t, ws, `!new URLSearchParams(location.search).get("kind") && document.querySelectorAll("tr.step-row").length === 3`)
	evalTourJS(t, ws, `document.querySelector('.layout-seg a.layout-seg-btn').click(); "ok"`)
	waitTourJS(t, ws, `!new URLSearchParams(location.search).get("layout") && document.querySelectorAll(".step-card").length === 3`)

	evalTourJS(t, ws, `document.getElementById("steps-with-errors").click(); "ok"`)
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("has_errors") === "1" && document.querySelectorAll(".step-card").length === 1 && document.querySelector('li.step-card[data-run-id="`+runA2+`"]') !== null`)
	evalTourJS(t, ws, `document.getElementById("steps-with-errors").click(); "ok"`)
	waitTourJS(t, ws, `!new URLSearchParams(location.search).get("has_errors") && document.querySelectorAll(".step-card").length === 3`)

	evalTourJS(t, ws, `document.getElementById("steps-with-screenshots").click(); "ok"`)
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("has_screenshots") === "1" && document.querySelectorAll(".step-card").length === 1 && document.querySelector('li.step-card[data-run-id="`+runA1+`"]') !== null`)

	// 3. Clear filters -> search for "rounding_drift_bug" -> click directly into runA1 replay carrying ?q=!
	evalTourJS(t, ws, `document.querySelector(".clear-all-link").click(); "ok"`)
	waitTourJS(t, ws, `!new URLSearchParams(location.search).get("q") && document.querySelectorAll(".step-card").length === 5`)

	submitFormSearch("#steps-filter-form", "rounding_drift_bug", "prompts")
	waitTourJS(t, ws, `new URLSearchParams(location.search).get("in") === "prompts" && document.querySelector(".empty h2") && document.querySelector(".empty h2").textContent.indexOf("No matching runs") >= 0`)

	submitFormSearch("#steps-filter-form", "rounding_drift_bug", "")
	waitTourJS(t, ws, `document.querySelectorAll(".step-card").length === 1 && document.querySelector('li.step-card[data-run-id="`+runA1+`"]') !== null`)
	evalTourJS(t, ws, `document.querySelector('li.step-card[data-run-id="`+runA1+`"] .step-title a').click(); "ok"`)

	// =========================================================================
	// PART D: Searching inside Replays (/s/{runA1}) in real Chrome
	// =========================================================================
	waitTourJS(t, ws, `location.pathname === "/s/`+runA1+`" && !!window.__step && document.getElementById("stepsearch") && document.getElementById("stepsearch").value === "rounding_drift_bug" && !document.getElementById("searchcount").hidden`)

	// 1. Initial propagated search finds frame 2 note + tool_result + run comment (3 hits),
	//    marks matching timeline bars (.is-match / .is-dim), and steps next/prev with wraparound.
	initReplay := evalTourJS(t, ws, `JSON.stringify({
		count: document.getElementById("searchcount").textContent,
		matches: window.__step.matches().length,
		markerMatches: document.querySelectorAll("#markers .marker-bar.is-match").length,
		markerDims: document.querySelectorAll("#markers .marker-bar.is-dim").length,
		threadMarks: document.querySelectorAll("#thread mark").length,
		activeMarks: document.querySelectorAll("mark.is-search-active").length
	})`)
	var initReplayGot struct {
		Count         string `json:"count"`
		Matches       int    `json:"matches"`
		MarkerMatches int    `json:"markerMatches"`
		MarkerDims    int    `json:"markerDims"`
		ThreadMarks   int    `json:"threadMarks"`
		ActiveMarks   int    `json:"activeMarks"`
	}
	if err := json.Unmarshal([]byte(initReplay), &initReplayGot); err != nil {
		t.Fatalf("unmarshal initReplay: %v (%s)", err, initReplay)
	}
	if initReplayGot.Matches != 3 || initReplayGot.Count != "1 / 3" || initReplayGot.MarkerMatches != 2 || initReplayGot.MarkerDims < 3 || initReplayGot.ThreadMarks != 1 || initReplayGot.ActiveMarks < 1 {
		t.Fatalf("unexpected initial local replay search state: %+v", initReplayGot)
	}

	// Step next via #searchnext -> 2 / 3 -> Enter -> 3 / 3 (comment) -> Enter wraps to 1 / 3 -> Shift+Enter wraps back to 3 / 3.
	evalTourJS(t, ws, `document.getElementById("searchnext").click(); "ok"`)
	if c := evalTourJS(t, ws, `document.getElementById("searchcount").textContent`); c != "2 / 3" {
		t.Fatalf("after #searchnext want 2 / 3, got %q", c)
	}
	evalTourJS(t, ws, `document.getElementById("stepsearch").dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", bubbles: true, cancelable: true})); "ok"`)
	if c := evalTourJS(t, ws, `document.getElementById("searchcount").textContent + "|" + document.querySelectorAll("#thread li.is-search-focus").length`); c != "3 / 3|1" {
		t.Fatalf("after Enter to comment hit want 3 / 3|1, got %q", c)
	}
	evalTourJS(t, ws, `document.getElementById("stepsearch").dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", bubbles: true, cancelable: true})); "ok"`)
	if c := evalTourJS(t, ws, `document.getElementById("searchcount").textContent`); c != "1 / 3" {
		t.Fatalf("after Enter wrap want 1 / 3, got %q", c)
	}
	evalTourJS(t, ws, `document.getElementById("stepsearch").dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", shiftKey: true, bubbles: true, cancelable: true})); "ok"`)
	if c := evalTourJS(t, ws, `document.getElementById("searchcount").textContent`); c != "3 / 3" {
		t.Fatalf("after Shift+Enter wrap-back want 3 / 3, got %q", c)
	}

	// 2. Switch across Context view -> Raw view (#textfilter synced) -> Preview mode, verifying highlights & filtering.
	evalTourJS(t, ws, `document.getElementById("mode-text").click(); "ok"`)
	waitTourJS(t, ws, `window.__step.view === "raw" && document.getElementById("textfilter").value === "rounding_drift_bug"`)
	rawState := evalTourJS(t, ws, `JSON.stringify({
		entries: document.querySelectorAll("#textlist .text-entry").length,
		marks: document.querySelectorAll("#textlist mark").length
	})`)
	if rawState != `{"entries":2,"marks":2}` {
		t.Fatalf("unexpected raw view filtered state: %s", rawState)
	}
	// Editing #textfilter syncs back to #stepsearch and URL ?q=.
	evalTourJS(t, ws, `(function(){
		var tf = document.getElementById("textfilter");
		tf.value = "TestHalfEven";
		tf.dispatchEvent(new Event("input", {bubbles: true}));
		return "ok";
	})()`)
	waitTourJS(t, ws, `document.getElementById("stepsearch").value === "TestHalfEven" && new URLSearchParams(location.search).get("q") === "TestHalfEven" && document.querySelectorAll("#textlist .text-entry").length === 1`)

	evalTourJS(t, ws, `document.getElementById("mode-preview").click(); "ok"`)
	waitTourJS(t, ws, `window.__step.view === "preview" && document.getElementById("searchcount").textContent === "1 / 1"`)
	evalTourJS(t, ws, `document.getElementById("mode-context").click(); "ok"`)
	waitTourJS(t, ws, `window.__step.view === "context"`)

	// 3. Test full replay search syntax directly inside #stepsearch:
	//    exact phrase, case-sensitive, boolean OR + negation, wildcard, field filters, cross-field fallback, zero-match.
	setReplayQuery := func(q string) (countText string, matchCount int, markerMatches int, promptMarks int) {
		t.Helper()
		raw := evalTourJS(t, ws, `(function(){
			var inp = document.getElementById("stepsearch");
			inp.value = `+jsonQuote(q)+`;
			inp.dispatchEvent(new Event("input", {bubbles: true}));
			return JSON.stringify({
				count: document.getElementById("searchcount").textContent,
				matches: window.__step.matches().length,
				markerMatches: document.querySelectorAll("#markers .marker-bar.is-match").length,
				promptMarks: document.querySelectorAll("#prompttext mark").length
			});
		})()`)
		var out struct {
			Count         string `json:"count"`
			Matches       int    `json:"matches"`
			MarkerMatches int    `json:"markerMatches"`
			PromptMarks   int    `json:"promptMarks"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("decode replay query %q: %v (%s)", q, err, raw)
		}
		return out.Count, out.Matches, out.MarkerMatches, out.PromptMarks
	}

	// Exact phrase `"checkout tax"` matches prompt + assistant_response (2 hits), NOT thought ("checkout taxation").
	if cnt, n, mm, pm := setReplayQuery(`"checkout tax"`); n != 2 || mm != 1 || pm != 1 || cnt != "2 / 2" {
		t.Fatalf(`replay exact "checkout tax": cnt=%q n=%d mm=%d pm=%d`, cnt, n, mm, pm)
	}
	// Case-sensitive exact match vs wrong case zero-match.
	if _, n, mm, _ := setReplayQuery(`case:"HALF_EVEN_MATCH"`); n != 1 || mm != 1 {
		t.Fatalf(`replay case:"HALF_EVEN_MATCH": n=%d mm=%d`, n, mm)
	}
	if cnt, n, mm, _ := setReplayQuery(`case:"half_even_match"`); n != 0 || mm != 0 || cnt != "0 matches" {
		t.Fatalf(`replay case:"half_even_match": cnt=%q n=%d mm=%d`, cnt, n, mm)
	}
	if zCheck := evalTourJS(t, ws, `JSON.stringify({isZero: document.getElementById("searchcount").classList.contains("is-zero"), prevDis: document.getElementById("searchprev").disabled, nextDis: document.getElementById("searchnext").disabled})`); zCheck != `{"isZero":true,"prevDis":true,"nextDis":true}` {
		t.Fatalf("unexpected zero-match UI state: %s", zCheck)
	}
	// Boolean OR + exclusion: (TestHalfEven OR rounding_drift_bug) -QA matches frame 2, tool_result, command (3 moments), excluding QA comment.
	if _, n, mm, _ := setReplayQuery(`(TestHalfEven OR rounding_drift_bug) -QA`); n != 3 || mm != 3 {
		t.Fatalf("replay boolean OR + -QA: n=%d mm=%d", n, mm)
	}
	// Wildcard *_spec.rb matches tool_call/tool_result args.
	if _, n, mm, _ := setReplayQuery(`*_spec.rb`); n != 1 || mm != 1 {
		t.Fatalf("replay wildcard *_spec.rb: n=%d mm=%d", n, mm)
	}
	// Field qualifiers.
	for _, fc := range []struct {
		q      string
		wantN  int
		wantMM int
		wantPM int
	}{
		{q: "prompt:invoices", wantN: 1, wantMM: 0, wantPM: 1},
		{q: "thought:taxation", wantN: 1, wantMM: 1, wantPM: 0},
		{q: "tool:read_file", wantN: 1, wantMM: 1, wantPM: 0},
		{q: "args:tax_rounding_spec", wantN: 1, wantMM: 1, wantPM: 0},
		{q: "result:HALF_EVEN_MATCH", wantN: 1, wantMM: 1, wantPM: 0},
		{q: "response:Patched", wantN: 1, wantMM: 1, wantPM: 0},
		{q: "url:/checkout", wantN: 1, wantMM: 1, wantPM: 0},
		{q: "window:Storefront", wantN: 1, wantMM: 1, wantPM: 0},
		{q: "note:rounding_drift_bug", wantN: 1, wantMM: 1, wantPM: 0},
		// Cross-field run query fallback: combines prompt + tool living on different entries -> highlights both!
		{q: "prompt:invoices tool:read_file", wantN: 2, wantMM: 1, wantPM: 1},
	} {
		if _, n, mm, pm := setReplayQuery(fc.q); n != fc.wantN || mm != fc.wantMM || pm != fc.wantPM {
			t.Fatalf("replay field query %q: got n=%d mm=%d pm=%d, want n=%d mm=%d pm=%d", fc.q, n, mm, pm, fc.wantN, fc.wantMM, fc.wantPM)
		}
	}

	// 4. Clear button removes ?q= from URL and hides #searchcount; keyboard `/` focuses #stepsearch;
	//    Cmd+F pins search bar and Escape clears + unpins cleanly.
	evalTourJS(t, ws, `document.getElementById("searchclear").click(); "ok"`)
	cleared := evalTourJS(t, ws, `JSON.stringify({
		val: document.getElementById("stepsearch").value,
		hidden: document.getElementById("searchcount").hidden,
		urlQ: new URLSearchParams(location.search).get("q") || ""
	})`)
	if cleared != `{"val":"","hidden":true,"urlQ":""}` {
		t.Fatalf("unexpected cleared replay search state: %s", cleared)
	}

	// Blur then press '/' -> focuses #stepsearch.
	slashFocus := evalTourJS(t, ws, `(function(){
		document.getElementById("stepsearch").blur();
		document.body.dispatchEvent(new KeyboardEvent("keydown", {key: "/", bubbles: true, cancelable: true}));
		return String(document.activeElement === document.getElementById("stepsearch"));
	})()`)
	if slashFocus != "true" {
		t.Fatalf("expected '/' shortcut to focus #stepsearch, got %s", slashFocus)
	}

	// Cmd+F pins, typing sets query, Escape clears & unpins.
	pinEscape := evalTourJS(t, ws, `(function(){
		document.dispatchEvent(new KeyboardEvent("keydown", {key: "f", metaKey: true, bubbles: true, cancelable: true}));
		var pinned = document.getElementById("stepsearchbox").classList.contains("is-pinned");
		var inp = document.getElementById("stepsearch");
		inp.value = "Patched";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var countWhilePinned = document.getElementById("searchcount").textContent;
		inp.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true, cancelable: true}));
		return JSON.stringify({
			pinned: pinned,
			countWhilePinned: countWhilePinned,
			pinnedAfterEsc: document.getElementById("stepsearchbox").classList.contains("is-pinned"),
			valAfterEsc: inp.value
		});
	})()`)
	if pinEscape != `{"pinned":true,"countWhilePinned":"1 / 1","pinnedAfterEsc":false,"valAfterEsc":""}` {
		t.Fatalf("unexpected Cmd+F / Escape cycle: %s", pinEscape)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
