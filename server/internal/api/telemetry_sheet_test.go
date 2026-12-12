package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestTelemetryRunRendersPreviewCardAndCompactedMCPSheets(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner, ServeMCP: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	exported := postOTLP(t, ts, testToken, "application/json", traceJSON(t, "telemetry-sheet-conv", "", "Analyze raw telemetry payload UNIQUE_OTLP_BODY_42"))
	if exported.code != http.StatusOK {
		t.Fatalf("otlp export %d %s", exported.code, exported.body)
	}
	runID := runIDFromList(t, ts)
	attached := postOTLP(t, ts, testToken, "application/x-protobuf", traceProto(t, "", runID, "Checking cache invalidation path UNIQUE_THOUGHT_77"))
	if attached.code != http.StatusOK {
		t.Fatalf("otlp proto %d %s", attached.code, attached.body)
	}
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{{
		ID:       "ev-tool-res-1",
		RunID:    runID,
		Kind:     "tool_result",
		Ts:       "2026-11-19T19:00:05Z",
		TsUnix:   1795114805,
		ToolName: "run_command",
		Result:   "cache invalidated: 3 keys purged",
	}}); err != nil {
		t.Fatal(err)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", `{}`)
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	patchRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"public"}`, testOwner)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("patch visibility %d", patchRes.StatusCode)
	}

	// 1. /app/steps renders Preview mode card (prompt + thought + tool result), without "No screenshots", /context image, or removed toggles.
	listPage := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	listHTML := readBody(t, listPage)
	if strings.Contains(listHTML, "No screenshots") ||
		strings.Contains(listHTML, `/context`) ||
		strings.Contains(listHTML, `id="steps-screenshots-only"`) ||
		strings.Contains(listHTML, "Screenshots only") ||
		strings.Contains(listHTML, "Show empty runs") ||
		strings.Contains(listHTML, "Hide empty runs") ||
		!strings.Contains(listHTML, `class="sheet-card preview-card`) ||
		!strings.Contains(listHTML, "UNIQUE_OTLP_BODY_42") ||
		!strings.Contains(listHTML, "UNIQUE_THOUGHT_77") ||
		!strings.Contains(listHTML, "cache invalidated: 3 keys purged") ||
		!strings.Contains(listHTML, `>3 steps</p>`) {
		t.Fatalf("telemetry run did not render preview card on /app/steps:\n%s", listHTML)
	}

	// 2. Context image endpoints are removed (404).
	for _, ep := range []string{"/context", "/context.json"} {
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+ep, "", "")
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("expected %s to return 404, got %d", ep, res.StatusCode)
		}
	}

	// 3. HTTP /s/{id}.json keeps full events without context map; MCP get_step compacts telemetry events and get_step_context is removed.
	httpJSON := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", ""))
	if !strings.Contains(httpJSON, "UNIQUE_THOUGHT_77") || strings.Contains(httpJSON, `"context":{`) {
		t.Fatalf("http .json should retain full events without context image map: %s", httpJSON)
	}

	key, _, err := srv.accounts.CreateKey(context.Background(), mustPrincipal(t, srv), "mcp-compact", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	mcpStep := mcpCall(t, ts.URL, key, "get_step", map[string]any{"id": ts.URL + "/s/" + share.ShareID})
	if mcpStep.IsError {
		t.Fatalf("mcp get_step error: %+v", mcpStep)
	}
	mcpText := textOfMCP(mcpStep)
	if strings.Contains(mcpText, "UNIQUE_THOUGHT_77") || !strings.Contains(mcpText, `"events_compacted":true`) || strings.Contains(mcpText, `"context":{`) {
		t.Fatalf("mcp get_step did not compact telemetry events cleanly:\n%s", mcpText)
	}

	mcpFull := mcpCall(t, ts.URL, key, "get_step", map[string]any{"id": share.ShareID, "include_text": true})
	if mcpFull.IsError || !strings.Contains(textOfMCP(mcpFull), "UNIQUE_THOUGHT_77") {
		t.Fatalf("mcp get_step(include_text=true) missing raw text:\n%s", textOfMCP(mcpFull))
	}

	toolsRes := sessionReq(t, http.MethodPost, ts.URL+"/mcp", `{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{}}`, "")
	toolsRes.Body.Close()
	reqList, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{}}`))
	reqList.Header.Set("Authorization", "Bearer "+key)
	reqList.Header.Set("Content-Type", "application/json")
	listResp, err := ts.Client().Do(reqList)
	if err != nil {
		t.Fatal(err)
	}
	listRaw := readBody(t, listResp)
	if strings.Contains(listRaw, "get_step_context") {
		t.Fatalf("expected get_step_context to be absent from tools/list, got %s", listRaw)
	}
	reqCall, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"get_step_context","arguments":{"id":"`+share.ShareID+`"}}}`))
	reqCall.Header.Set("Authorization", "Bearer "+key)
	reqCall.Header.Set("Content-Type", "application/json")
	callResp, err := ts.Client().Do(reqCall)
	if err != nil {
		t.Fatal(err)
	}
	callRaw := readBody(t, callResp)
	if !strings.Contains(callRaw, `"error"`) {
		t.Fatalf("expected JSON-RPC error calling removed get_step_context, got %s", callRaw)
	}
}

func TestViewerModesScreenshotsOnlyAndTextImageAnnotationsInChrome(t *testing.T) {
	t.Parallel()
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

	runRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Deploy audit","prompt":"Inspect pods and verify rollout dashboard"}`)
	var run contract.CreateRunResponse
	if err := decodeJSON(t, runRes, &run); err != nil {
		t.Fatal(err)
	}
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 19, 19, 0, 0, 0, time.UTC)
	up1 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 240, Y: 180, WindowTitle: "Cluster Overview", App: "Chrome",
	}, false)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Overview frame 1", 240, 180))

	exitZero := 0
	for i := 1; i <= 6; i++ {
		if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
			RunID:     run.RunID,
			Command:   "kubectl get pods -n stage-" + strconv.Itoa(i) + " -o wide",
			Cwd:       "/srv/deploy",
			Shell:     "zsh",
			ExitCode:  &exitZero,
			StartedAt: baseTS.Add(time.Duration(i) * time.Second).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{
			ID:     "ev-thought-rollout",
			RunID:  run.RunID,
			Kind:   "thought",
			Ts:     baseTS.Add(7 * time.Second).Format(time.RFC3339),
			TsUnix: baseTS.Add(7 * time.Second).Unix(),
			Model:  "gemini-4",
			Text:   "## Rollout Check\n\nAll staging replicas **healthy**; checking `rollout` screenshot:\n- pod-a ready\n- pod-b ready",
		},
		{
			ID:       "ev-tool-rollout",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(8 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(8 * time.Second).Unix(),
			ToolName: "kubectl_rollout",
			Result:   "deployment \"web\" **successfully** rolled out",
		},
	}); err != nil {
		t.Fatal(err)
	}
	up2 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerClick, Ts: baseTS.Add(9 * time.Second).Format(time.RFC3339),
		X: 820, Y: 520, WindowTitle: "Rollout Complete", App: "Chrome",
	}, false)
	putPNG(t, up2.UploadURL, gridLabeled(t, "Rollout frame 2", 820, 520))

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1360, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// First check /app/steps Preview mode cards and ensure the removed toggles are absent.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll(".preview-card").length === 1`)
	stepsCardJSON := evalJS(t, ws, `(function(){
		var c = document.querySelector(".preview-card");
		var blocks = c.querySelectorAll(".pv-row").length;
		var hasShot = !!c.querySelector(".pv-shot img");
		var hasRemovedToggle = !!document.getElementById("steps-screenshots-only");
		return JSON.stringify({blocks: blocks, hasShot: hasShot, hasRemovedToggle: hasRemovedToggle});
	})()`)
	var stepsCard struct {
		Blocks           int  `json:"blocks"`
		HasShot          bool `json:"hasShot"`
		HasRemovedToggle bool `json:"hasRemovedToggle"`
	}
	if err := json.Unmarshal([]byte(stepsCardJSON), &stepsCard); err != nil {
		t.Fatal(err)
	}
	if stepsCard.Blocks != 3 || !stepsCard.HasShot || stepsCard.HasRemovedToggle {
		t.Fatalf("unexpected /app/steps preview card state: %+v", stepsCard)
	}
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		saveVerifyShot(t, ws, filepath.Join(shotDir, "steps-preview-cards.png"))
	}
	time.Sleep(1000 * time.Millisecond)

	// Navigate to step viewer (/s/{id}).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.getElementById("mode-text") && document.getElementById("mode-context") && document.getElementById("mode-preview") && document.getElementById("ctx-screenshots-only") && document.getElementById("text-screenshots-only"))`)

	// 1. Default view is Context view (first selection on the left) with 9 chronological .ctx-card entries (everything on except tool_calls & tool_results).
	initJSON := evalJS(t, ws, `JSON.stringify({
		view: window.__step.view,
		modeOrder: Array.prototype.map.call(document.querySelectorAll("#modeseg button"), function(b){ return b.id; }).join(","),
		firstActive: document.querySelector("#modeseg button").id + ":" + document.querySelector("#modeseg button").getAttribute("aria-pressed"),
		screenshotsLabel: document.getElementById("ctx-screenshots-only").textContent.trim(),
		interactionLabel: document.getElementById("ctx-interaction-only").textContent.trim(),
		errorsLabel: document.getElementById("ctx-errors-only").textContent.trim(),
		textScreenshotsLabel: document.getElementById("text-screenshots-only").textContent.trim(),
		textInteractionLabel: document.getElementById("text-interaction-only").textContent.trim(),
		textErrorsLabel: document.getElementById("text-errors-only").textContent.trim(),
		inContextAndText: !!(document.querySelector("#contextview #ctx-screenshots-only") && document.querySelector("#contextview #ctx-interaction-only") && document.querySelector("#contextview #ctx-errors-only") && document.querySelector("#textview #text-screenshots-only") && document.querySelector("#textview #text-interaction-only") && document.querySelector("#textview #text-errors-only") && !document.getElementById("topfilters") && !document.getElementById("viewbarhint")),
		hasButtonTitles: !!(document.getElementById("ctx-screenshots-only").title || document.getElementById("ctx-interaction-only").title || document.getElementById("ctx-errors-only").title || document.getElementById("text-screenshots-only").title || document.getElementById("text-interaction-only").title || document.getElementById("text-errors-only").title || document.getElementById("mode-context").title || document.getElementById("mode-text").title || document.getElementById("mode-preview").title),
		hasContextImg: !!document.getElementById("contextimg"),
		stageHidden: document.getElementById("stage").hidden,
		transportHidden: document.querySelector(".transport").hidden,
		ctxVisible: !document.getElementById("contextview").hidden,
		textHidden: document.getElementById("textview").hidden,
		pvHidden: document.getElementById("previewview").hidden,
		slExclude: document.getElementById("contextview").getAttribute("data-sl") || "",
		entries: document.querySelectorAll("#contextlist .ctx-card").length,
		activeKinds: Array.prototype.map.call(document.querySelectorAll("#contextkinds .kind-pill.is-on"), function(b){ return b.getAttribute("data-kind-filter"); }).join(","),
		hasBanner: !!document.querySelector("#contextlist .ctx-banner"),
		hasText: document.getElementById("contextview").innerText.indexOf("kubectl get pods -n stage-6") >= 0
	})`)
	var initState struct {
		View                 string `json:"view"`
		ModeOrder            string `json:"modeOrder"`
		FirstActive          string `json:"firstActive"`
		ScreenshotsLabel     string `json:"screenshotsLabel"`
		InteractionLabel     string `json:"interactionLabel"`
		ErrorsLabel          string `json:"errorsLabel"`
		TextScreenshotsLabel string `json:"textScreenshotsLabel"`
		TextInteractionLabel string `json:"textInteractionLabel"`
		TextErrorsLabel      string `json:"textErrorsLabel"`
		InContextAndText     bool   `json:"inContextAndText"`
		HasButtonTitles      bool   `json:"hasButtonTitles"`
		HasContextImg        bool   `json:"hasContextImg"`
		StageHidden          bool   `json:"stageHidden"`
		TransportHidden      bool   `json:"transportHidden"`
		CtxVisible           bool   `json:"ctxVisible"`
		TextHidden           bool   `json:"textHidden"`
		PvHidden             bool   `json:"pvHidden"`
		SlExclude            string `json:"slExclude"`
		Entries              int    `json:"entries"`
		ActiveKinds          string `json:"activeKinds"`
		HasBanner            bool   `json:"hasBanner"`
		HasText              bool   `json:"hasText"`
	}
	if err := json.Unmarshal([]byte(initJSON), &initState); err != nil {
		t.Fatal(err)
	}
	if initState.View != "context" || initState.ModeOrder != "mode-context,mode-text,mode-preview" || initState.FirstActive != "mode-context:true" || initState.ScreenshotsLabel != "Screenshots (2)" || initState.InteractionLabel != "Interaction (0)" || initState.ErrorsLabel != "Errors (0)" || initState.TextScreenshotsLabel != "Screenshots (2)" || initState.TextInteractionLabel != "Interaction (0)" || initState.TextErrorsLabel != "Errors (0)" || !initState.InContextAndText || initState.HasButtonTitles || initState.HasContextImg || initState.StageHidden || initState.TransportHidden || !initState.CtxVisible || !initState.TextHidden || !initState.PvHidden || initState.SlExclude != "" || initState.Entries != 10 || initState.ActiveKinds != "all" || !initState.HasBanner || !initState.HasText {
		t.Fatalf("unexpected default context view state: %+v", initState)
	}

	// 2. Advancing player in default Context view highlights moment 9 with 0.5x embedded screenshot, scrolls into view, and clicking .ctx-card seeks player.
	evalJS(t, ws, `window.__step.show(9)`)
	waitJS(t, ws, `(function(){ var im = document.querySelector("#contextlist .ctx-card.is-active .ctx-subimage img"); return !!(im && im.complete && im.naturalWidth > 0); })()`)
	ctxSubJSON := evalJS(t, ws, `(function(){
		var sc = document.getElementById("contextscroll");
		var active = document.querySelector("#contextlist .ctx-card.is-active");
		var sub = active ? active.querySelector(".ctx-subimage") : null;
		var sr = sc.getBoundingClientRect();
		var hr = active.getBoundingClientRect();
		return JSON.stringify({
			search: location.search,
			hasBanner: !!document.querySelector("#contextlist .ctx-banner"),
			kind: active.getAttribute("data-highlight-kind"),
			idx: Number(active.getAttribute("data-index")),
			subStyleW: sub ? sub.style.width : "",
			scrollTop: Math.round(sc.scrollTop),
			visible: hr.bottom > sr.top + 8 && hr.top < sr.bottom - 8
		});
	})()`)
	var ctxSub struct {
		Search    string `json:"search"`
		HasBanner bool   `json:"hasBanner"`
		Kind      string `json:"kind"`
		Idx       int    `json:"idx"`
		SubStyleW string `json:"subStyleW"`
		ScrollTop int    `json:"scrollTop"`
		Visible   bool   `json:"visible"`
	}
	if err := json.Unmarshal([]byte(ctxSubJSON), &ctxSub); err != nil {
		t.Fatal(err)
	}
	if ctxSub.Search != "?step=10" || !ctxSub.HasBanner || ctxSub.Kind != "subimage" || ctxSub.Idx != 9 || ctxSub.SubStyleW != "764px" || ctxSub.ScrollTop <= 0 || !ctxSub.Visible {
		t.Fatalf("context view DOM subimage card mismatch: %+v", ctxSub)
	}
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		saveVerifyShot(t, ws, filepath.Join(shotDir, "viewer-context-dom.png"))
	}
	time.Sleep(1000 * time.Millisecond)

	evalJS(t, ws, `window.__step.show(2)`)
	time.Sleep(150 * time.Millisecond)
	if evalJS(t, ws, `document.querySelector("#contextlist .ctx-card.is-active").getAttribute("data-highlight-kind") + ":" + document.querySelector("#contextlist .ctx-card.is-active").getAttribute("data-index")`) != "text:2" {
		t.Fatal("seeking to command moment 2 did not highlight text ctx-card")
	}
	evalJS(t, ws, `document.querySelector('#contextlist .ctx-card[data-index="0"]').click()`)
	waitJS(t, ws, `window.__step.index === 0 && document.querySelector("#contextlist .ctx-card.is-active").getAttribute("data-index") === "0"`)

	// 3. Switch to Raw view: keeps selected ?step=1 and sets view=raw (default "all" includes all 10 entries) and advancing player scrolls #textlist to moment 9.
	evalJS(t, ws, `document.getElementById("mode-text").click()`)
	waitJS(t, ws, `window.__step.view === "raw" && location.search === "?step=1&view=raw" && !document.getElementById("textview").hidden && document.querySelectorAll("#textlist .text-entry").length === 10`)
	evalJS(t, ws, `window.__step.show(9)`)
	waitJS(t, ws, `(function(){ var im = document.querySelector("#textlist .text-entry.is-active img"); return !!(im && im.complete && im.naturalWidth > 0); })()`)
	scrollJSON := evalJS(t, ws, `(function(){
		var list = document.getElementById("textlist");
		var active = list.querySelector(".text-entry.is-active");
		var lr = list.getBoundingClientRect();
		var ar = active ? active.getBoundingClientRect() : {top: -9999, bottom: 9999};
		return JSON.stringify({
			activeIdx: active ? Number(active.getAttribute("data-index")) : -1,
			scrollTop: Math.round(list.scrollTop),
			inView: ar.top >= lr.top - 4 && ar.bottom <= lr.bottom + 4
		});
	})()`)
	var scrollState struct {
		ActiveIdx int  `json:"activeIdx"`
		ScrollTop int  `json:"scrollTop"`
		InView    bool `json:"inView"`
	}
	if err := json.Unmarshal([]byte(scrollJSON), &scrollState); err != nil {
		t.Fatal(err)
	}
	if scrollState.ActiveIdx != 9 || scrollState.ScrollTop <= 0 || !scrollState.InView {
		t.Fatalf("text view did not scroll along with player: %+v", scrollState)
	}

	// 4. Switch to Preview mode: shows ONLY initial prompt, thought sample, single screenshot, and tool result (4 cards).
	evalJS(t, ws, `document.getElementById("mode-preview").click()`)
	waitJS(t, ws, `window.__step.view === "preview" && !document.getElementById("previewview").hidden && document.querySelectorAll("#previewlist .pv-mode-card").length === 4`)
	pvKinds := evalJS(t, ws, `Array.prototype.map.call(document.querySelectorAll("#previewlist .pv-mode-card"), function(el){ return el.getAttribute("data-entry-kind"); }).join(",")`)
	if pvKinds != "user_prompt,thought,frame,tool_result" {
		t.Fatalf("preview mode cards = %q, want user_prompt,thought,frame,tool_result", pvKinds)
	}
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		saveVerifyShot(t, ws, filepath.Join(shotDir, "viewer-preview-mode.png"))
	}
	time.Sleep(1000 * time.Millisecond)

	// 5. Screenshots filter inside Context and Text views stays synced across both views (while Preview mode stays a clean 4-card summary) and preserves the default event filter when toggled back off!
	shotsAcrossModes := evalJS(t, ws, `(function(){
		document.getElementById("mode-context").click();
		document.getElementById("ctx-screenshots-only").click();
		var ctxCount = document.querySelectorAll("#contextlist .ctx-card").length;
		var ctxBanner = !!document.querySelector("#contextlist .ctx-banner");
		document.getElementById("mode-preview").click();
		var pvCount = document.querySelectorAll("#previewlist .pv-mode-card").length;
		document.getElementById("mode-text").click();
		var txtBtnOn = document.getElementById("text-screenshots-only").classList.contains("is-on");
		var txtCount = document.querySelectorAll("#textlist .text-entry").length;
		document.getElementById("text-screenshots-only").click();
		var txtDefault = document.querySelectorAll("#textlist .text-entry").length;
		return JSON.stringify({pvCount: pvCount, txtBtnOn: txtBtnOn, ctxCount: ctxCount, ctxBanner: ctxBanner, txtCount: txtCount, txtDefault: txtDefault});
	})()`)
	var shotsCheck struct {
		PvCount    int  `json:"pvCount"`
		TxtBtnOn   bool `json:"txtBtnOn"`
		CtxCount   int  `json:"ctxCount"`
		CtxBanner  bool `json:"ctxBanner"`
		TxtCount   int  `json:"txtCount"`
		TxtDefault int  `json:"txtDefault"`
	}
	if err := json.Unmarshal([]byte(shotsAcrossModes), &shotsCheck); err != nil {
		t.Fatal(err)
	}
	if shotsCheck.PvCount != 4 || !shotsCheck.TxtBtnOn || shotsCheck.CtxCount != 2 || shotsCheck.CtxBanner || shotsCheck.TxtCount != 2 || shotsCheck.TxtDefault != 10 {
		t.Fatalf("screenshots-only across modes mismatch: %+v", shotsCheck)
	}

	// Verify Markdown vs Raw Text across Main Window (#stage), Text View (#textview), and Context View (#contextview),
	// and verify the Text drawing tool is removed while Pin comments remain.
	mdCheckJSON := evalJS(t, ws, `(function(){
		var hasTextTool = !!document.querySelector('[data-tool="text"]') || !!document.getElementById('notetext') || !!document.getElementById('textnote');
		var toolNames = Array.prototype.map.call(document.querySelectorAll('.tools [data-tool]'), function(b){ return b.getAttribute('data-tool'); }).join(',');

		// Switch to Text view and show moment 7 (thought with markdown).
		document.getElementById('mode-text').click();
		window.__step.show(7);
		var stageInTextModeH2 = !!document.querySelector('#tracecard .trace-body h2');
		var stageInTextModeStrong = !!document.querySelector('#tracecard .trace-body strong');
		var stageInTextModeList = document.querySelectorAll('#tracecard .trace-body ul li').length;
		var textEntry = document.querySelector('#textlist .text-entry[data-index="7"] .text-pre');
		var textViewHasRawMd = !!textEntry && textEntry.textContent.indexOf('## Rollout Check') >= 0 && textEntry.textContent.indexOf('**healthy**') >= 0;
		var textViewHasRenderedHTML = !!textEntry && !!textEntry.querySelector('h2, strong, ul, code');

		// Switch to Context view and verify both Context view AND Main window render markdown.
		document.getElementById('mode-context').click();
		window.__step.show(7);
		var ctxCard = document.querySelector('#contextlist .ctx-card[data-index="7"] .ctx-md');
		var ctxHasH2 = !!ctxCard && !!ctxCard.querySelector('h2');
		var ctxHasStrong = !!ctxCard && !!ctxCard.querySelector('strong');
		var ctxHasCode = !!ctxCard && !!ctxCard.querySelector('code');
		var ctxListItems = ctxCard ? ctxCard.querySelectorAll('ul li').length : 0;
		var ctxRawHashes = ctxCard ? (ctxCard.textContent.indexOf('## Rollout Check') >= 0) : true;
		var stageInCtxModeH2 = !!document.querySelector('#tracecard .trace-body h2');

		// Switch back to Text view before continuing.
		document.getElementById('mode-text').click();
		return JSON.stringify({
			hasTextTool: hasTextTool,
			toolNames: toolNames,
			stageInTextModeH2: stageInTextModeH2,
			stageInTextModeStrong: stageInTextModeStrong,
			stageInTextModeList: stageInTextModeList,
			textViewHasRawMd: textViewHasRawMd,
			textViewHasRenderedHTML: textViewHasRenderedHTML,
			ctxHasH2: ctxHasH2,
			ctxHasStrong: ctxHasStrong,
			ctxHasCode: ctxHasCode,
			ctxListItems: ctxListItems,
			ctxRawHashes: ctxRawHashes,
			stageInCtxModeH2: stageInCtxModeH2
		});
	})()`)
	var mdCheck struct {
		HasTextTool             bool   `json:"hasTextTool"`
		ToolNames               string `json:"toolNames"`
		StageInTextModeH2       bool   `json:"stageInTextModeH2"`
		StageInTextModeStrong   bool   `json:"stageInTextModeStrong"`
		StageInTextModeList     int    `json:"stageInTextModeList"`
		TextViewHasRawMd        bool   `json:"textViewHasRawMd"`
		TextViewHasRenderedHTML bool   `json:"textViewHasRenderedHTML"`
		CtxHasH2                bool   `json:"ctxHasH2"`
		CtxHasStrong            bool   `json:"ctxHasStrong"`
		CtxHasCode              bool   `json:"ctxHasCode"`
		CtxListItems            int    `json:"ctxListItems"`
		CtxRawHashes            bool   `json:"ctxRawHashes"`
		StageInCtxModeH2        bool   `json:"stageInCtxModeH2"`
	}
	if err := json.Unmarshal([]byte(mdCheckJSON), &mdCheck); err != nil {
		t.Fatal(err)
	}
	if mdCheck.HasTextTool ||
		mdCheck.ToolNames != "select,pen,arrow,rect,pin" ||
		!mdCheck.StageInTextModeH2 || !mdCheck.StageInTextModeStrong || mdCheck.StageInTextModeList != 2 ||
		!mdCheck.TextViewHasRawMd || mdCheck.TextViewHasRenderedHTML ||
		!mdCheck.CtxHasH2 || !mdCheck.CtxHasStrong || !mdCheck.CtxHasCode || mdCheck.CtxListItems != 2 || mdCheck.CtxRawHashes ||
		!mdCheck.StageInCtxModeH2 {
		t.Fatalf("markdown / raw text / tool check failed: %+v", mdCheck)
	}

	// 6. Draw & pin comments on telemetry text (moment 7 = thought) AND screenshot (moment 0 = frame 1), persist across reload, select & delete via Select tool AND Moments box (#pinlist + #thread).
	evalJS(t, ws, `(function(){
		window.__step.show(7);
		document.querySelector('[data-tool=arrow]').click();
		var ink = document.getElementById('ink');
		var r = ink.getBoundingClientRect();
		function ev(type, x, y) {
			ink.dispatchEvent(new PointerEvent(type, {bubbles:true, clientX:x, clientY:y, pointerId:1, buttons:type==='pointerup'?0:1, pointerType:'mouse'}));
		}
		ev('pointerdown', r.left + r.width*0.15, r.top + r.height*0.2);
		ev('pointermove', r.left + r.width*0.55, r.top + r.height*0.45);
		ev('pointerup', r.left + r.width*0.55, r.top + r.height*0.45);

		document.querySelector('[data-tool=pin]').click();
		ev('pointerdown', r.left + r.width*0.35, r.top + r.height*0.30);
		if (!document.getElementById('composer').hidden || window.__step.pins.length !== 0) {
			throw new Error('expected text frame pin tool to require text selection');
		}
		var bodyEl = document.querySelector('#tracecard [data-trace-field]');
		var walker = document.createTreeWalker(bodyEl, NodeFilter.SHOW_TEXT);
		var tNode = walker.nextNode();
		while (tNode && !tNode.nodeValue.trim()) tNode = walker.nextNode();
		var rng = document.createRange();
		rng.setStart(tNode, 0);
		rng.setEnd(tNode, Math.min(13, tNode.nodeValue.length));
		var sel = window.getSelection();
		sel.removeAllRanges();
		sel.addRange(rng);
		bodyEl.dispatchEvent(new MouseEvent('mouseup', {bubbles:true}));
		return 'selected';
	})()`)
	waitJS(t, ws, `!document.getElementById('text-sel-pop').hidden && !document.getElementById('text-sel-form').hidden`)
	evalJS(t, ws, `(function(){
		var inp = document.getElementById('text-sel-input');
		inp.value = 'thought pin comment';
		inp.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true}));
		return 'ok';
	})()`)
	waitJS(t, ws, `window.__step.index === 7 && window.__step.strokes.length === 1 && window.__step.pins.length === 1 && !!window.__step.pins[0].selected_text`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}

	// Also draw a rect and pin a comment on screenshot moment 0, plus add a step comment in #thread.
	evalJS(t, ws, `(function(){
		window.__step.show(0);
		document.querySelector('[data-tool=rect]').click();
		var ink = document.getElementById('ink');
		var r = ink.getBoundingClientRect();
		function ev(type, x, y) {
			ink.dispatchEvent(new PointerEvent(type, {bubbles:true, clientX:x, clientY:y, pointerId:1, buttons:type==='pointerup'?0:1, pointerType:'mouse'}));
		}
		ev('pointerdown', r.left + r.width*0.2, r.top + r.height*0.2);
		ev('pointermove', r.left + r.width*0.5, r.top + r.height*0.5);
		ev('pointerup', r.left + r.width*0.5, r.top + r.height*0.5);

		document.querySelector('[data-tool=pin]').click();
		ev('pointerdown', r.left + r.width*0.65, r.top + r.height*0.35);
		var comp = document.getElementById('composer-text');
		comp.value = 'screenshot pin comment';
		comp.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true}));

		document.getElementById('threadtext').value = 'removable step comment';
		document.getElementById('threadadd').click();
		return 'ok';
	})()`)
	waitJS(t, ws, `window.__step.strokes.length === 1 && window.__step.pins.length === 1 && document.querySelectorAll('#pinlist li[data-ann-kind]').length === 4 && document.querySelectorAll('#thread .cmt-del').length === 1`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		saveVerifyShot(t, ws, filepath.Join(shotDir, "viewer-annotations-moments-box.png"))
	}

	// Reload and verify all 4 items (2 on screenshot moment 0 + 2 on telemetry thought moment 7) persisted and appear in #pinlist!
	evalJS(t, ws, `location.reload()`)
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && document.querySelectorAll('#pinlist li[data-ann-kind]').length === 4 && !!document.getElementById('ctx-interaction-only') && !!document.getElementById('text-interaction-only')`)

	// Verify event filters in Context & Text views (no screenshots filter pill, default is "all") AND top-bar Interaction filter across all views.
	filtersCheckJSON := evalJS(t, ws, `(function(){
		var ctxKinds = Array.prototype.map.call(document.querySelectorAll('#contextkinds [data-kind-filter]'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var txtKinds = Array.prototype.map.call(document.querySelectorAll('#textkinds [data-kind-filter]'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var hasFramePill = !!document.querySelector('#textkinds [data-kind-filter="frame"], #contextkinds [data-kind-filter="frame"]');
		var defaultActiveCtx = Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var defaultActiveTxt = Array.prototype.map.call(document.querySelectorAll('#textkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');

		document.getElementById('mode-context').click();
		// Clicking tool_result from default "all" isolates tool_result (1 entry); toggling it back OFF returns to clean default "all" (10 entries, no ?event= param).
		document.querySelector('#contextkinds [data-kind-filter="tool_result"]').click();
		var ctxAfterEnableRes = document.querySelectorAll('#contextlist .ctx-card').length;
		document.querySelector('#contextkinds [data-kind-filter="tool_result"]').click();
		var ctxBackToDefault = document.querySelectorAll('#contextlist .ctx-card').length;
		var defaultEventParam = new URLSearchParams(location.search).get('event') || '';

		// Click "all", then filter to "thought" in Context view and verify Text view shares the contained event filter and selecting "command" is additive.
		document.querySelector('#contextkinds [data-kind-filter="all"]').click();
		var ctxAllCount = document.querySelectorAll('#contextlist .ctx-card').length;
		document.querySelector('#contextkinds [data-kind-filter="thought"]').click();
		var ctxThoughtCount = document.querySelectorAll('#contextlist .ctx-card').length;
		var ctxBannerOnThought = !!document.querySelector('#contextlist .ctx-banner');
		document.getElementById('mode-text').click();
		var txtThoughtCount = document.querySelectorAll('#textlist .text-entry').length;
		document.querySelector('#textkinds [data-kind-filter="command"]').click();
		var txtThoughtAndCmdCount = document.querySelectorAll('#textlist .text-entry').length;
		var activeTxtKinds = Array.prototype.map.call(document.querySelectorAll('#textkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var activeCtxKinds = Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var additiveEventParam = new URLSearchParams(location.search).get('event') || '';
		document.getElementById('mode-context').click();
		var ctxThoughtAndCmdCount = document.querySelectorAll('#contextlist .ctx-card').length;
		document.getElementById('mode-text').click();
		// Toggling "thought" off leaves only "command" active; toggling "command" off returns to "all".
		document.querySelector('#textkinds [data-kind-filter="thought"]').click();
		var txtCmdCount = document.querySelectorAll('#textlist .text-entry').length;
		document.querySelector('#textkinds [data-kind-filter="command"]').click();
		var activeAfterToggleOffAll = Array.prototype.map.call(document.querySelectorAll('#textkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		// Clicking "all" also clears multiple active filters at once.
		document.querySelector('#textkinds [data-kind-filter="thought"]').click();
		document.querySelector('#textkinds [data-kind-filter="tool_result"]').click();
		var txtThoughtAndResCount = document.querySelectorAll('#textlist .text-entry').length;
		document.querySelector('#textkinds [data-kind-filter="all"]').click();

		// Turn ON Interaction filter in Text view: shows ONLY moment 0 (rect+pin), moment 7 (arrow+pin), and step comment across Text and Context views, while Preview mode keeps its 4 summary cards.
		document.getElementById('text-interaction-only').click();
		var txtIntCount = document.querySelectorAll('#textlist .text-entry').length;
		var txtIntHasStepCmt = document.getElementById('textlist').textContent.indexOf('removable step comment') >= 0;
		document.getElementById('mode-context').click();
		var ctxIntCount = document.querySelectorAll('#contextlist .ctx-card').length;
		var ctxIntBanner = !!document.querySelector('#contextlist .ctx-banner');
		var ctxIntHasDrawing = document.getElementById('contextlist').textContent.indexOf('Rectangle #1') >= 0;
		document.getElementById('mode-preview').click();
		var pvIntCount = document.querySelectorAll('#previewlist .pv-mode-card').length;

		// Combine Screenshots + Interaction in Context & Text views: shows ONLY moment 0 (annotated screenshot), hiding unannotated screenshot moment 9 and thought moment 7.
		document.getElementById('mode-context').click();
		document.getElementById('ctx-screenshots-only').click();
		var ctxShotIntCount = document.querySelectorAll('#contextlist .ctx-card').length;
		document.getElementById('mode-preview').click();
		var pvShotIntCount = document.querySelectorAll('#previewlist .pv-mode-card').length;
		document.getElementById('mode-text').click();
		var txtShotIntCount = document.querySelectorAll('#textlist .text-entry').length;

		// Turn both filters back off before continuing.
		document.getElementById('text-screenshots-only').click();
		document.getElementById('text-interaction-only').click();
		var restoredTxtCount = document.querySelectorAll('#textlist .text-entry').length;

		return JSON.stringify({
			ctxKinds: ctxKinds,
			txtKinds: txtKinds,
			hasFramePill: hasFramePill,
			defaultActiveCtx: defaultActiveCtx,
			defaultActiveTxt: defaultActiveTxt,
			ctxAfterEnableRes: ctxAfterEnableRes,
			ctxBackToDefault: ctxBackToDefault,
			defaultEventParam: defaultEventParam,
			ctxAllCount: ctxAllCount,
			ctxThoughtCount: ctxThoughtCount,
			ctxBannerOnThought: ctxBannerOnThought,
			txtThoughtCount: txtThoughtCount,
			txtThoughtAndCmdCount: txtThoughtAndCmdCount,
			ctxThoughtAndCmdCount: ctxThoughtAndCmdCount,
			activeTxtKinds: activeTxtKinds,
			activeCtxKinds: activeCtxKinds,
			additiveEventParam: additiveEventParam,
			txtCmdCount: txtCmdCount,
			activeAfterToggleOffAll: activeAfterToggleOffAll,
			txtThoughtAndResCount: txtThoughtAndResCount,
			txtIntCount: txtIntCount,
			txtIntHasStepCmt: txtIntHasStepCmt,
			ctxIntCount: ctxIntCount,
			ctxIntBanner: ctxIntBanner,
			ctxIntHasDrawing: ctxIntHasDrawing,
			pvIntCount: pvIntCount,
			pvShotIntCount: pvShotIntCount,
			ctxShotIntCount: ctxShotIntCount,
			txtShotIntCount: txtShotIntCount,
			restoredTxtCount: restoredTxtCount
		});
	})()`)
	var filtersCheck struct {
		CtxKinds                string `json:"ctxKinds"`
		TxtKinds                string `json:"txtKinds"`
		HasFramePill            bool   `json:"hasFramePill"`
		DefaultActiveCtx        string `json:"defaultActiveCtx"`
		DefaultActiveTxt        string `json:"defaultActiveTxt"`
		CtxAfterEnableRes       int    `json:"ctxAfterEnableRes"`
		CtxBackToDefault        int    `json:"ctxBackToDefault"`
		DefaultEventParam       string `json:"defaultEventParam"`
		CtxAllCount             int    `json:"ctxAllCount"`
		CtxThoughtCount         int    `json:"ctxThoughtCount"`
		CtxBannerOnThought      bool   `json:"ctxBannerOnThought"`
		TxtThoughtCount         int    `json:"txtThoughtCount"`
		TxtThoughtAndCmdCount   int    `json:"txtThoughtAndCmdCount"`
		CtxThoughtAndCmdCount   int    `json:"ctxThoughtAndCmdCount"`
		ActiveTxtKinds          string `json:"activeTxtKinds"`
		ActiveCtxKinds          string `json:"activeCtxKinds"`
		AdditiveEventParam      string `json:"additiveEventParam"`
		TxtCmdCount             int    `json:"txtCmdCount"`
		ActiveAfterToggleOffAll string `json:"activeAfterToggleOffAll"`
		TxtThoughtAndResCount   int    `json:"txtThoughtAndResCount"`
		TxtIntCount             int    `json:"txtIntCount"`
		TxtIntHasStepCmt        bool   `json:"txtIntHasStepCmt"`
		CtxIntCount             int    `json:"ctxIntCount"`
		CtxIntBanner            bool   `json:"ctxIntBanner"`
		CtxIntHasDrawing        bool   `json:"ctxIntHasDrawing"`
		PvIntCount              int    `json:"pvIntCount"`
		PvShotIntCount          int    `json:"pvShotIntCount"`
		CtxShotIntCount         int    `json:"ctxShotIntCount"`
		TxtShotIntCount         int    `json:"txtShotIntCount"`
		RestoredTxtCount        int    `json:"restoredTxtCount"`
	}
	if err := json.Unmarshal([]byte(filtersCheckJSON), &filtersCheck); err != nil {
		t.Fatal(err)
	}
	if filtersCheck.CtxKinds != "all,thought,command,tool_result" ||
		filtersCheck.TxtKinds != "all,thought,command,tool_result" ||
		filtersCheck.HasFramePill ||
		filtersCheck.DefaultActiveCtx != "all" ||
		filtersCheck.DefaultActiveTxt != "all" ||
		filtersCheck.CtxAfterEnableRes != 1 ||
		filtersCheck.CtxBackToDefault != 10 ||
		filtersCheck.DefaultEventParam != "" ||
		filtersCheck.CtxAllCount != 10 ||
		filtersCheck.CtxThoughtCount != 1 ||
		filtersCheck.CtxBannerOnThought ||
		filtersCheck.TxtThoughtCount != 1 ||
		filtersCheck.TxtThoughtAndCmdCount != 7 ||
		filtersCheck.CtxThoughtAndCmdCount != 7 ||
		filtersCheck.ActiveTxtKinds != "thought,command" ||
		filtersCheck.ActiveCtxKinds != "thought,command" ||
		filtersCheck.AdditiveEventParam != "thought,command" ||
		filtersCheck.TxtCmdCount != 6 ||
		filtersCheck.ActiveAfterToggleOffAll != "all" ||
		filtersCheck.TxtThoughtAndResCount != 2 ||
		filtersCheck.TxtIntCount != 3 ||
		!filtersCheck.TxtIntHasStepCmt ||
		filtersCheck.CtxIntCount != 3 ||
		filtersCheck.CtxIntBanner ||
		!filtersCheck.CtxIntHasDrawing ||
		filtersCheck.PvIntCount != 4 ||
		filtersCheck.PvShotIntCount != 4 ||
		filtersCheck.CtxShotIntCount != 1 ||
		filtersCheck.TxtShotIntCount != 1 ||
		filtersCheck.RestoredTxtCount != 10 {
		t.Fatalf("event & interaction filters mismatch: %+v", filtersCheck)
	}

	// Select pin comment via its bubble on #stage with Select tool and delete via #delete button.
	evalJS(t, ws, `(function(){
		window.__step.show(0);
		document.querySelector('[data-tool=select]').click();
		var bub = document.querySelector('#pinlayer .pin .bubble');
		var br = bub.getBoundingClientRect();
		var ink = document.getElementById('ink');
		ink.dispatchEvent(new PointerEvent('pointerdown', {bubbles:true, clientX: br.left + br.width/2, clientY: br.top + br.height/2, pointerId:1, buttons:1, pointerType:'mouse'}));
		ink.dispatchEvent(new PointerEvent('pointerup', {bubbles:true, clientX: br.left + br.width/2, clientY: br.top + br.height/2, pointerId:1, buttons:0, pointerType:'mouse'}));
		document.getElementById('delete').click();
		return 'deleted-pin';
	})()`)
	waitJS(t, ws, `window.__step.pins.length === 0 && document.querySelectorAll('#pinlist li[data-ann-kind]').length === 3`)

	// Delete one of moment 7's items directly from #pinlist in the Moments box while still on moment 0, and delete the step comment from #thread!
	evalJS(t, ws, `(function(){
		var m7Del = document.querySelector('#pinlist li[data-ann-moment="7"] .ann-del');
		if (m7Del) m7Del.click();
		var cmtDel = document.querySelector('#thread .cmt-del');
		if (cmtDel) cmtDel.click();
		return 'deleted-from-box';
	})()`)
	waitJS(t, ws, `document.querySelectorAll('#pinlist li[data-ann-kind]').length === 2 && document.querySelectorAll('#thread .cmt-del').length === 0 && document.getElementById('ctx-interaction-only').textContent.trim() === 'Interaction (2)' && document.getElementById('text-interaction-only').textContent.trim() === 'Interaction (2)'`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}
	time.Sleep(1000 * time.Millisecond)
}

func TestAllContainedEventKindsAndAgentNoteExclusionInChrome(t *testing.T) {
	t.Parallel()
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

	runRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Full event suite","prompt":"Audit all event kinds and user interactions"}`)
	var run contract.CreateRunResponse
	if err := decodeJSON(t, runRes, &run); err != nil {
		t.Fatal(err)
	}
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	// Frame 1 has an agent note (Description) ONLY — NOT a user interaction!
	up1 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 120, Y: 140, WindowTitle: "Agent Note Only Frame", App: "Chrome",
		Description: "daemon-added agent note",
	}, false)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Agent note frame", 120, 140))

	exitZero := 0
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID:     run.RunID,
		Command:   "go test ./...",
		Cwd:       "/repo",
		Shell:     "zsh",
		ExitCode:  &exitZero,
		StartedAt: baseTS.Add(1 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{ID: "ev-p", RunID: run.RunID, Kind: "user_prompt", Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).Unix(), Text: "Audit all event kinds and user interactions"},
		{ID: "ev-th", RunID: run.RunID, Kind: "thought", Ts: baseTS.Add(3 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(3 * time.Second).Unix(), Text: "Thinking about filters"},
		{ID: "ev-tc", RunID: run.RunID, Kind: "tool_call", Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).Unix(), ToolName: "read_file", Args: `{"path":"step_html.go"}`},
		{ID: "ev-tr", RunID: run.RunID, Kind: "tool_result", Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(5 * time.Second).Unix(), ToolName: "read_file", Result: "ok"},
		{ID: "ev-ar", RunID: run.RunID, Kind: "assistant_response", Ts: baseTS.Add(6 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(6 * time.Second).Unix(), Text: "Completed filter update"},
		{ID: "ev-sa", RunID: run.RunID, Kind: "subagent", Ts: baseTS.Add(7 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(7 * time.Second).Unix(), Text: "Delegated browser verifier"},
		{ID: "ev-sess", RunID: run.RunID, Kind: "session", Ts: baseTS.Add(9 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(9 * time.Second).Unix(), Text: "Session lifecycle checkpoint"},
		{ID: "ev-etc", RunID: run.RunID, Kind: "status_update", Ts: baseTS.Add(10 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(10 * time.Second).Unix(), Text: "Custom telemetry event"},
	}); err != nil {
		t.Fatal(err)
	}

	artRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", `{"name":"report.md","kind":"markdown","ts":"`+baseTS.Add(8*time.Second).Format(time.RFC3339)+`","text":"# Filter Report\n\nEverything passed."}`)
	artRes.Body.Close()
	if artRes.StatusCode != http.StatusOK {
		t.Fatalf("artifact post status %d", artRes.StatusCode)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1360, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.getElementById("ctx-interaction-only") && document.getElementById("text-interaction-only") && document.getElementById("contextkinds"))`)

	stateJSON := evalJS(t, ws, `(function(){
		var ctxKinds = Array.prototype.map.call(document.querySelectorAll('#contextkinds [data-kind-filter]'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var txtKinds = Array.prototype.map.call(document.querySelectorAll('#textkinds [data-kind-filter]'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var defaultCtxActive = Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var defaultTxtActive = Array.prototype.map.call(document.querySelectorAll('#textkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var defaultCtxCards = document.querySelectorAll('#contextlist .ctx-card').length;
		document.getElementById('mode-text').click();
		var defaultTxtEntries = document.querySelectorAll('#textlist .text-entry').length;
		document.getElementById('mode-context').click();
		var hasScreenshotsInEventBar = document.getElementById('textkinds').textContent.toLowerCase().indexOf('screenshot') >= 0 || document.getElementById('contextkinds').textContent.toLowerCase().indexOf('screenshot') >= 0;

		// Agent note alone is NOT shown when Interaction filter is enabled!
		document.getElementById('ctx-interaction-only').click();
		var emptyCtxCards = document.querySelectorAll('#contextlist .ctx-card').length;
		document.getElementById('mode-text').click();
		var emptyTxtEntries = document.querySelectorAll('#textlist .text-entry').length;
		document.getElementById('text-interaction-only').click();

		// Add a user prompt text comment on #prompttext, then enable Interaction filter!
		var pEl = document.getElementById('prompttext');
		var walker = document.createTreeWalker(pEl, NodeFilter.SHOW_TEXT);
		var tn = walker.nextNode();
		var rng = document.createRange();
		rng.setStart(tn, 0);
		rng.setEnd(tn, 5);
		var sel = window.getSelection();
		sel.removeAllRanges();
		sel.addRange(rng);
		window.__step.commentSelection('user prompt note');

		document.getElementById('text-interaction-only').click();
		var promptTxtEntries = document.querySelectorAll('#textlist .text-entry').length;
		var promptTxtHasNote = document.getElementById('textlist').textContent.indexOf('user prompt note') >= 0;
		document.getElementById('mode-context').click();
		var promptCtxBanner = !!document.querySelector('#contextlist .ctx-banner');
		var promptCtxCards = document.querySelectorAll('#contextlist .ctx-card').length;

		return JSON.stringify({
			ctxKinds: ctxKinds,
			txtKinds: txtKinds,
			defaultCtxActive: defaultCtxActive,
			defaultTxtActive: defaultTxtActive,
			defaultCtxCards: defaultCtxCards,
			defaultTxtEntries: defaultTxtEntries,
			hasScreenshotsInEventBar: hasScreenshotsInEventBar,
			emptyCtxCards: emptyCtxCards,
			emptyTxtEntries: emptyTxtEntries,
			promptTxtEntries: promptTxtEntries,
			promptTxtHasNote: promptTxtHasNote,
			promptCtxBanner: promptCtxBanner,
			promptCtxCards: promptCtxCards
		});
	})()`)
	var state struct {
		CtxKinds                 string `json:"ctxKinds"`
		TxtKinds                 string `json:"txtKinds"`
		DefaultCtxActive         string `json:"defaultCtxActive"`
		DefaultTxtActive         string `json:"defaultTxtActive"`
		DefaultCtxCards          int    `json:"defaultCtxCards"`
		DefaultTxtEntries        int    `json:"defaultTxtEntries"`
		HasScreenshotsInEventBar bool   `json:"hasScreenshotsInEventBar"`
		EmptyCtxCards            int    `json:"emptyCtxCards"`
		EmptyTxtEntries          int    `json:"emptyTxtEntries"`
		PromptTxtEntries         int    `json:"promptTxtEntries"`
		PromptTxtHasNote         bool   `json:"promptTxtHasNote"`
		PromptCtxBanner          bool   `json:"promptCtxBanner"`
		PromptCtxCards           int    `json:"promptCtxCards"`
	}
	if err := json.Unmarshal([]byte(stateJSON), &state); err != nil {
		t.Fatal(err)
	}
	wantKinds := "all,user_prompt,thought,command,tool_call,tool_result,assistant_response,subagent,artifact,session,status_update"
	wantDefaultActive := "all"
	if state.CtxKinds != wantKinds ||
		state.TxtKinds != wantKinds ||
		state.DefaultCtxActive != wantDefaultActive ||
		state.DefaultTxtActive != wantDefaultActive ||
		state.DefaultCtxCards != 11 ||
		state.DefaultTxtEntries != 11 ||
		state.HasScreenshotsInEventBar ||
		state.EmptyCtxCards != 0 ||
		state.EmptyTxtEntries != 0 ||
		state.PromptTxtEntries != 1 ||
		!state.PromptTxtHasNote ||
		!state.PromptCtxBanner ||
		state.PromptCtxCards != 0 {
		t.Fatalf("unexpected multi-event & interaction filter state: %+v", state)
	}

	// Verify URL persistence for additive multi-kind filters (?event=thought,subagent,artifact).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?event=thought,subagent,artifact"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.querySelectorAll('#contextkinds .kind-pill.is-on').length === 3)`)
	urlStateJSON := evalJS(t, ws, `(function(){
		var ctxActive = Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var txtActive = Array.prototype.map.call(document.querySelectorAll('#textkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var ctxCount = document.querySelectorAll('#contextlist .ctx-card').length;
		document.getElementById('mode-text').click();
		var txtCount = document.querySelectorAll('#textlist .text-entry').length;
		return JSON.stringify({ctxActive: ctxActive, txtActive: txtActive, ctxCount: ctxCount, txtCount: txtCount});
	})()`)
	var urlState struct {
		CtxActive string `json:"ctxActive"`
		TxtActive string `json:"txtActive"`
		CtxCount  int    `json:"ctxCount"`
		TxtCount  int    `json:"txtCount"`
	}
	if err := json.Unmarshal([]byte(urlStateJSON), &urlState); err != nil {
		t.Fatal(err)
	}
	if urlState.CtxActive != "thought,subagent,artifact" ||
		urlState.TxtActive != "thought,subagent,artifact" ||
		urlState.CtxCount != 3 ||
		urlState.TxtCount != 3 {
		t.Fatalf("unexpected URL additive filter state: %+v", urlState)
	}
	time.Sleep(1000 * time.Millisecond)
}

func TestMainPlayerEventFilterSkippingAndGlobalPersistenceInChrome(t *testing.T) {
	t.Parallel()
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
	baseTS := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	exitZero := 0

	// Step 1: 8 timeline entries:
	// 0: screenshot #1, 1: command #1, 2: thought #1, 3: screenshot #2,
	// 4: tool_call, 5: command #2, 6: thought #2, 7: screenshot #3
	run1Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Step 1","prompt":"First step with mixed timeline"}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, run1Res, &run1); err != nil {
		t.Fatal(err)
	}
	up1a := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 100, Y: 100, WindowTitle: "Shot 1", App: "Chrome",
	}, false)
	putPNG(t, up1a.UploadURL, gridLabeled(t, "Step1 Shot 1", 100, 100))

	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: run1.RunID, Command: "echo one", Cwd: "/repo", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(1 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	up1b := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerClick, Ts: baseTS.Add(3 * time.Second).Format(time.RFC3339),
		X: 200, Y: 200, WindowTitle: "Shot 2", App: "Chrome",
	}, false)
	putPNG(t, up1b.UploadURL, gridLabeled(t, "Step1 Shot 2", 200, 200))

	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: run1.RunID, Command: "echo two", Cwd: "/repo", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(5 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	up1c := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 3, Trigger: contract.TriggerClick, Ts: baseTS.Add(7 * time.Second).Format(time.RFC3339),
		X: 300, Y: 300, WindowTitle: "Shot 3", App: "Chrome",
	}, true)
	putPNG(t, up1c.UploadURL, gridLabeled(t, "Step1 Shot 3", 300, 300))

	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{ID: "s1-th1", RunID: run1.RunID, Kind: "thought", Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).Unix(), Text: "First thought on step 1"},
		{ID: "s1-tc1", RunID: run1.RunID, Kind: "tool_call", Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).Unix(), ToolName: "grep", Args: `{"q":"filter"}`},
		{ID: "s1-th2", RunID: run1.RunID, Kind: "thought", Ts: baseTS.Add(6 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(6 * time.Second).Unix(), Text: "Second thought on step 1"},
	}); err != nil {
		t.Fatal(err)
	}
	share1Res := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", "{}")
	var share1 contract.ShareResponse
	if err := decodeJSON(t, share1Res, &share1); err != nil {
		t.Fatal(err)
	}

	// Step 2 (linked to Step 1 via previous_step_id): has screenshot (0), tool_call (1), command (2) — NO thoughts!
	run2Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Step 2","prompt":"Second step without thoughts","previous_step_id":"`+run1.RunID+`"}`)
	var run2 contract.CreateRunResponse
	if err := decodeJSON(t, run2Res, &run2); err != nil {
		t.Fatal(err)
	}
	up2 := postFrame(t, ts, run2.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(10 * time.Second).Format(time.RFC3339),
		X: 120, Y: 120, WindowTitle: "Step 2 Shot", App: "Chrome",
	}, true)
	putPNG(t, up2.UploadURL, gridLabeled(t, "Step2 Shot", 120, 120))
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{ID: "s2-tc1", RunID: run2.RunID, Kind: "tool_call", Ts: baseTS.Add(11 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(11 * time.Second).Unix(), ToolName: "ls", Args: `{}`},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: run2.RunID, Command: "npm test", Cwd: "/repo", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(12 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	share2Res := authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/share", "{}")
	var share2 contract.ShareResponse
	if err := decodeJSON(t, share2Res, &share2); err != nil {
		t.Fatal(err)
	}

	// Step 3: screenshot-only step (0 events, 0 commands).
	run3Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Step 3","prompt":"Screenshot-only step","previous_step_id":"`+run2.RunID+`"}`)
	var run3 contract.CreateRunResponse
	if err := decodeJSON(t, run3Res, &run3); err != nil {
		t.Fatal(err)
	}
	up3 := postFrame(t, ts, run3.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(20 * time.Second).Format(time.RFC3339),
		X: 150, Y: 150, WindowTitle: "Step 3 Shot", App: "Chrome",
	}, true)
	putPNG(t, up3.UploadURL, gridLabeled(t, "Step3 Shot", 150, 150))
	share3Res := authed(t, ts, http.MethodPost, "/runs/"+run3.RunID+"/share", "{}")
	var share3 contract.ShareResponse
	if err := decodeJSON(t, share3Res, &share3); err != nil {
		t.Fatal(err)
	}

	// Step 4: has screenshot (0), thought (1), command (2) — verifies thought+command remained globally saved!
	run4Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Step 4","prompt":"Fourth step with thought and command","previous_step_id":"`+run3.RunID+`"}`)
	var run4 contract.CreateRunResponse
	if err := decodeJSON(t, run4Res, &run4); err != nil {
		t.Fatal(err)
	}
	up4 := postFrame(t, ts, run4.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(30 * time.Second).Format(time.RFC3339),
		X: 180, Y: 180, WindowTitle: "Step 4 Shot", App: "Chrome",
	}, true)
	putPNG(t, up4.UploadURL, gridLabeled(t, "Step4 Shot", 180, 180))
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{ID: "s4-th1", RunID: run4.RunID, Kind: "thought", Ts: baseTS.Add(31 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(31 * time.Second).Unix(), Text: "Thought on step 4"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: run4.RunID, Command: "go vet ./...", Cwd: "/repo", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(32 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	share4Res := authed(t, ts, http.MethodPost, "/runs/"+run4.RunID+"/share", "{}")
	var share4 contract.ShareResponse
	if err := decodeJSON(t, share4Res, &share4); err != nil {
		t.Fatal(err)
	}

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1360, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share1.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.getElementById("play") && !document.getElementById("play").disabled && document.querySelectorAll('#contextkinds [data-kind-filter]').length > 0)`)

	// 1. Default load opens with "all" filter (all 8 moments including tool_call index 4), then clicking "Thought" isolates thoughts without saving to localStorage!
	step1FilterJSON := evalJS(t, ws, `(function(){
		var initialIdx = window.__step.index;
		var defaultActive = Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		var defaultFC = document.getElementById('framecount').textContent;
		var defaultMarkers = [];
		Array.prototype.forEach.call(document.querySelectorAll('#markers .marker-bar'), function(b, idx){
			if (!b.classList.contains('is-filtered-out')) defaultMarkers.push(idx);
		});
		document.querySelector('#contextkinds [data-kind-filter="thought"]').click();
		var afterThoughtIdx = window.__step.index;
		var traceVisible = !document.getElementById('tracecard').hidden;
		var imgHidden = document.getElementById('frame').hidden;
		var cmdHidden = document.getElementById('command').hidden;
		var frameCountThought1 = document.getElementById('framecount').textContent;
		var activeMarkers = [];
		Array.prototype.forEach.call(document.querySelectorAll('#markers .marker-bar'), function(b, idx){
			if (!b.classList.contains('is-filtered-out')) activeMarkers.push(idx);
		});

		document.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowRight', code: 'ArrowRight', bubbles: true}));
		var afterRight1 = window.__step.index;
		var frameCountThought2 = document.getElementById('framecount').textContent;
		document.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowRight', code: 'ArrowRight', bubbles: true}));
		var afterRightAtEnd = window.__step.index;
		document.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowLeft', code: 'ArrowLeft', bubbles: true}));
		var afterLeft1 = window.__step.index;

		// Switch to Text view and add "command" filter -> allowed indices [1, 2, 5, 6].
		document.getElementById('mode-text').click();
		document.querySelector('#textkinds [data-kind-filter="command"]').click();
		var savedInLocalStorage = localStorage.getItem('step23_step_event_filters_v2');
		var scrub = document.getElementById('scrub');
		scrub.value = '0';
		scrub.dispatchEvent(new Event('input', {bubbles: true}));
		var scrubFromZero = window.__step.index;
		scrub.value = '4';
		scrub.dispatchEvent(new Event('input', {bubbles: true}));
		var scrubFromFour = window.__step.index;

		// Record visited indices during full Play from start!
		window.__step.show(1);
		window.__visitedPlay = [window.__step.index];
		var origShow = document.getElementById('scrub');
		var mo = new MutationObserver(function(){});
		var speedSel = document.getElementById('speed');
		speedSel.value = '4';
		window.__playPoll = setInterval(function(){
			var cur = window.__step.index;
			if (window.__visitedPlay[window.__visitedPlay.length - 1] !== cur) {
				window.__visitedPlay.push(cur);
			}
		}, 30);
		document.getElementById('play').click();

		return JSON.stringify({
			initialIdx: initialIdx,
			defaultActive: defaultActive,
			defaultFC: defaultFC,
			defaultMarkers: defaultMarkers.join(','),
			afterThoughtIdx: afterThoughtIdx,
			traceVisible: traceVisible,
			imgHidden: imgHidden,
			cmdHidden: cmdHidden,
			frameCountThought1: frameCountThought1,
			activeMarkers: activeMarkers.join(','),
			afterRight1: afterRight1,
			frameCountThought2: frameCountThought2,
			afterRightAtEnd: afterRightAtEnd,
			afterLeft1: afterLeft1,
			scrubFromZero: scrubFromZero,
			scrubFromFour: scrubFromFour,
			savedInLocalStorage: savedInLocalStorage
		});
	})()`)
	var s1 struct {
		InitialIdx          int     `json:"initialIdx"`
		DefaultActive       string  `json:"defaultActive"`
		DefaultFC           string  `json:"defaultFC"`
		DefaultMarkers      string  `json:"defaultMarkers"`
		AfterThoughtIdx     int     `json:"afterThoughtIdx"`
		TraceVisible        bool    `json:"traceVisible"`
		ImgHidden           bool    `json:"imgHidden"`
		CmdHidden           bool    `json:"cmdHidden"`
		FrameCountThought1  string  `json:"frameCountThought1"`
		ActiveMarkers       string  `json:"activeMarkers"`
		AfterRight1         int     `json:"afterRight1"`
		FrameCountThought2  string  `json:"frameCountThought2"`
		AfterRightAtEnd     int     `json:"afterRightAtEnd"`
		AfterLeft1          int     `json:"afterLeft1"`
		ScrubFromZero       int     `json:"scrubFromZero"`
		ScrubFromFour       int     `json:"scrubFromFour"`
		SavedInLocalStorage *string `json:"savedInLocalStorage"`
	}
	if err := json.Unmarshal([]byte(step1FilterJSON), &s1); err != nil {
		t.Fatal(err)
	}
	if s1.InitialIdx != 7 ||
		s1.DefaultActive != "all" ||
		s1.DefaultFC != "08 / 08" ||
		s1.DefaultMarkers != "0,1,2,3,4,5,6,7" ||
		s1.AfterThoughtIdx != 6 ||
		!s1.TraceVisible ||
		!s1.ImgHidden ||
		!s1.CmdHidden ||
		s1.FrameCountThought1 != "02 / 02" ||
		s1.ActiveMarkers != "2,6" ||
		s1.AfterRight1 != 6 ||
		s1.FrameCountThought2 != "02 / 02" ||
		s1.AfterRightAtEnd != 6 ||
		s1.AfterLeft1 != 2 ||
		s1.ScrubFromZero != 1 ||
		(s1.ScrubFromFour != 5 && s1.ScrubFromFour != 2) ||
		s1.SavedInLocalStorage != nil {
		t.Fatalf("step 1 main player filter/skip mismatch: %+v", s1)
	}

	// Wait for playback to finish at index 6, skipping 0, 3, 4, 7.
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 6`)
	visitedPlay := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visitedPlay.join(','); })()`)
	if visitedPlay != "1,2,5,6" {
		t.Fatalf("expected playback to visit only filtered moments 1,2,5,6; got %q", visitedPlay)
	}

	// 2. Navigate to Step 2 via bare URL (no ?event=): previous filter is NOT persisted; opens with "all" filter!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share2.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.querySelectorAll('#contextkinds .kind-pill.is-on').length === 1)`)
	step2State := evalJS(t, ws, `(function(){
		var active = Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		return JSON.stringify({
			active: active,
			idx: window.__step.index,
			cmdVisible: !document.getElementById('command').hidden,
			frameCount: document.getElementById('framecount').textContent,
			ctxCards: document.querySelectorAll('#contextlist .ctx-card').length,
			search: location.search
		});
	})()`)
	var s2 struct {
		Active     string `json:"active"`
		Idx        int    `json:"idx"`
		CmdVisible bool   `json:"cmdVisible"`
		FrameCount string `json:"frameCount"`
		CtxCards   int    `json:"ctxCards"`
		Search     string `json:"search"`
	}
	if err := json.Unmarshal([]byte(step2State), &s2); err != nil {
		t.Fatal(err)
	}
	if s2.Active != "all" || s2.Idx != 2 || !s2.CmdVisible || s2.FrameCount != "03 / 03" || s2.CtxCards != 3 || s2.Search != "" {
		t.Fatalf("step 2 default all filter mismatch: %+v", s2)
	}

	// 3. Even if stale localStorage filter exists from an older client, opening Step 3 (screenshot-only) ignores it and opens unfiltered!
	evalJS(t, ws, `localStorage.setItem("step23_step_event_filters_v2", JSON.stringify({mode:"include",keys:["thought"]}))`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share3.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && !document.getElementById("frame").hidden`)
	step3State := evalJS(t, ws, `(function(){
		return JSON.stringify({
			mode: window.__step.eventFilterMode,
			emptyHidden: document.getElementById('stageemptyshots').hidden,
			imgHidden: document.getElementById('frame').hidden,
			playDisabled: document.getElementById('play').disabled,
			frameCount: document.getElementById('framecount').textContent
		});
	})()`)
	var s3 struct {
		Mode         string `json:"mode"`
		EmptyHidden  bool   `json:"emptyHidden"`
		ImgHidden    bool   `json:"imgHidden"`
		PlayDisabled bool   `json:"playDisabled"`
		FrameCount   string `json:"frameCount"`
	}
	if err := json.Unmarshal([]byte(step3State), &s3); err != nil {
		t.Fatal(err)
	}
	if s3.Mode != "all" || !s3.EmptyHidden || s3.ImgHidden || s3.PlayDisabled || s3.FrameCount != "01 / 01" {
		t.Fatalf("step 3 stale localStorage ignore mismatch: %+v", s3)
	}

	// 4. Direct step link (?step=2) still jumps directly to step 2 without applying any filter (even if ?event=thought or ?errors=1 was present).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share4.ShareID + "?step=2&event=thought&errors=1"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.querySelectorAll('#contextkinds .kind-pill.is-on').length === 1)`)
	step4State := evalJS(t, ws, `(function(){
		var active = Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(',');
		return JSON.stringify({
			active: active,
			openIdx: window.__step.index,
			fc: document.getElementById('framecount').textContent,
			errorsOnly: !!window.__step.errorsOnly,
			search: location.search
		});
	})()`)
	var s4 struct {
		Active     string `json:"active"`
		OpenIdx    int    `json:"openIdx"`
		FC         string `json:"fc"`
		ErrorsOnly bool   `json:"errorsOnly"`
		Search     string `json:"search"`
	}
	if err := json.Unmarshal([]byte(step4State), &s4); err != nil {
		t.Fatal(err)
	}
	if s4.Active != "all" || s4.OpenIdx != 1 || s4.FC != "02 / 03" || s4.ErrorsOnly || s4.Search != "?step=2" {
		t.Fatalf("step 4 direct step link without filter mismatch: %+v", s4)
	}

	// 5. Filtering Step 4 and then soft-navigating to Step 1 (as Live Widget "Open run ->" does) resets cleanly to "all".
	evalJS(t, ws, `document.querySelector('#contextkinds [data-kind-filter="thought"]').click();`)
	waitJS(t, ws, `window.__step.eventFilterMode === "include"`)
	evalJS(t, ws, `window.__step23SoftNav ? window.__step23SoftNav.navigate("/s/`+share1.ShareID+`") : (location.href = "/s/`+share1.ShareID+`")`)
	waitJS(t, ws, `location.pathname === "/s/`+share1.ShareID+`" && window.__step && window.__step.shareID === "`+share1.ShareID+`" && document.querySelectorAll('#contextkinds .kind-pill.is-on').length === 1`)
	resetState := evalJS(t, ws, `JSON.stringify({active: document.querySelector('#contextkinds .kind-pill.is-on').getAttribute('data-kind-filter'), idx: window.__step.index, fc: document.getElementById('framecount').textContent, search: location.search})`)
	if resetState != `{"active":"all","idx":7,"fc":"08 / 08","search":""}` {
		t.Fatalf("expected reset all filter after soft-nav opening step 1, got %s", resetState)
	}
	time.Sleep(1000 * time.Millisecond)
}

func TestStepViewerErrorsFilterInChrome(t *testing.T) {
	t.Parallel()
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

	runRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1600,"screen_h":1000,"scale":1,"run_name":"Error filter audit","prompt":"Investigate deployment failures"}`)
	var run contract.CreateRunResponse
	if err := decodeJSON(t, runRes, &run); err != nil {
		t.Fatal(err)
	}
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 23, 18, 0, 0, 0, time.UTC)

	// Index 0: screenshot frame
	up1 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 200, Y: 160, WindowTitle: "Status Page", App: "Chrome",
	}, false)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Status frame", 200, 160))

	// Index 1: succeeded command (exit 0)
	exitZero := 0
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID:     run.RunID,
		Command:   "kubectl get nodes",
		Cwd:       "/srv",
		Shell:     "zsh",
		ExitCode:  &exitZero,
		StartedAt: baseTS.Add(1 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	// Index 2: failed command (exit 2) -> ERROR #1
	exitTwo := 2
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID:     run.RunID,
		Command:   "kubectl apply -f broken.yaml",
		Cwd:       "/srv",
		Shell:     "zsh",
		ExitCode:  &exitTwo,
		StartedAt: baseTS.Add(2 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	// Index 3..6: trace events (thought ok, tool_result ok, tool_result error -> ERROR #2, assistant_response error -> ERROR #3)
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{
			ID: "ev-th-ok", RunID: run.RunID, Kind: "thought",
			Ts: baseTS.Add(3 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(3 * time.Second).Unix(),
			Text: "Checking why apply failed",
		},
		{
			ID: "ev-tr-ok", RunID: run.RunID, Kind: "tool_result",
			Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).Unix(),
			ToolName: "read_file", Status: "ok", Result: "apiVersion: apps/v1",
		},
		{
			ID: "ev-tr-err", RunID: run.RunID, Kind: "tool_result",
			Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(5 * time.Second).Unix(),
			ToolName: "validate_manifest", Status: "error", Result: "ERR_SCHEMA_INVALID: replicas must be >= 1",
		},
		{
			ID: "ev-resp-err", RunID: run.RunID, Kind: "assistant_response",
			Ts: baseTS.Add(6 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(6 * time.Second).Unix(),
			Status: "STATUS_CODE_ERROR", Text: "Upstream model stream terminated unexpectedly",
		},
	}); err != nil {
		t.Fatal(err)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, devToolsLoopbackArgs()...)
	setChromeWindow(t, port, ws, 1360, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.getElementById("ctx-errors-only") && document.getElementById("text-errors-only"))`)

	// 1. Default "all" view shows all 7 entries (including the 2 tool_results) and Errors (3) badge with has-errors class.
	errCheckJSON := evalJS(t, ws, `(function(){
		var ctxErrBtn = document.getElementById("ctx-errors-only");
		var txtErrBtn = document.getElementById("text-errors-only");
		var initLabel = ctxErrBtn.textContent.trim();
		var txtInitLabel = txtErrBtn.textContent.trim();
		var hasErrClass = ctxErrBtn.classList.contains("has-errors") && txtErrBtn.classList.contains("has-errors");
		var defaultCtxCount = document.querySelectorAll("#contextlist .ctx-card").length;

		// Click Errors (3) in Context view: includes tool_result error despite default -tool_call,-tool_result!
		ctxErrBtn.click();
		var errParam = new URLSearchParams(location.search).get("errors") || "";
		var eventParamWhileErr = new URLSearchParams(location.search).get("event") || "";
		var ctxErrCount = document.querySelectorAll("#contextlist .ctx-card").length;
		var ctxBanner = !!document.querySelector("#contextlist .ctx-banner");
		var ctxMeta = document.getElementById("contextmeta").textContent.trim();
		var modeSummary = document.getElementById("modesummary").textContent.trim();
		var openIdxAfterClick = window.__step.index;
		var ctxHasToolErr = document.getElementById("contextlist").textContent.indexOf("ERR_SCHEMA_INVALID") >= 0;
		var ctxErrKinds = Array.prototype.map.call(document.querySelectorAll("#contextkinds [data-kind-filter]"), function(b){ return b.getAttribute("data-kind-filter") + ":" + b.textContent.trim(); }).join(",");
		var ctxActiveKind = Array.prototype.map.call(document.querySelectorAll("#contextkinds .kind-pill.is-on"), function(b){ return b.getAttribute("data-kind-filter"); }).join(",");

		// Switch to Text view: synced is-on state, 3 error entries, and Preview mode stays unaffected.
		document.getElementById("mode-text").click();
		var txtBtnOn = txtErrBtn.classList.contains("is-on") && txtErrBtn.getAttribute("aria-pressed") === "true";
		var txtErrCount = document.querySelectorAll("#textlist .text-entry").length;
		var txtMeta = document.getElementById("textmeta").textContent.trim();
		var txtHasToolErr = document.getElementById("textlist").textContent.indexOf("ERR_SCHEMA_INVALID") >= 0;
		document.getElementById("mode-preview").click();
		var pvCount = document.querySelectorAll("#previewlist .pv-mode-card").length;

		// Back in Text view, toggle Errors OFF without touching event pills -> restores clean default (5 entries, no ?event= param)!
		document.getElementById("mode-text").click();
		txtErrBtn.click();
		var restoredTxtCount = document.querySelectorAll("#textlist .text-entry").length;
		var restoredSearch = location.search;

		// Turn Errors ON again and narrow to Commands (1) via event filter pill, then click Screenshots to verify mutual exclusion.
		txtErrBtn.click();
		document.querySelector('#textkinds [data-kind-filter="command"]').click();
		var narrowedCmdErrCount = document.querySelectorAll("#textlist .text-entry").length;
		document.querySelector('#textkinds [data-kind-filter="all"]').click();
		var resetAllErrCount = document.querySelectorAll("#textlist .text-entry").length;
		document.getElementById("text-screenshots-only").click();
		var errOffWhenShotsOn = !txtErrBtn.classList.contains("is-on") && document.querySelectorAll("#textlist .text-entry").length === 1;
		document.getElementById("text-screenshots-only").click();

		return JSON.stringify({
			initLabel: initLabel,
			txtInitLabel: txtInitLabel,
			hasErrClass: hasErrClass,
			defaultCtxCount: defaultCtxCount,
			errParam: errParam,
			eventParamWhileErr: eventParamWhileErr,
			ctxErrCount: ctxErrCount,
			ctxBanner: ctxBanner,
			ctxMeta: ctxMeta,
			modeSummary: modeSummary,
			openIdxAfterClick: openIdxAfterClick,
			ctxHasToolErr: ctxHasToolErr,
			ctxErrKinds: ctxErrKinds,
			ctxActiveKind: ctxActiveKind,
			txtBtnOn: txtBtnOn,
			txtErrCount: txtErrCount,
			txtMeta: txtMeta,
			txtHasToolErr: txtHasToolErr,
			pvCount: pvCount,
			restoredTxtCount: restoredTxtCount,
			restoredSearch: restoredSearch,
			narrowedCmdErrCount: narrowedCmdErrCount,
			resetAllErrCount: resetAllErrCount,
			errOffWhenShotsOn: errOffWhenShotsOn
		});
	})()`)
	var errCheck struct {
		InitLabel           string `json:"initLabel"`
		TxtInitLabel        string `json:"txtInitLabel"`
		HasErrClass         bool   `json:"hasErrClass"`
		DefaultCtxCount     int    `json:"defaultCtxCount"`
		ErrParam            string `json:"errParam"`
		EventParamWhileErr  string `json:"eventParamWhileErr"`
		CtxErrCount         int    `json:"ctxErrCount"`
		CtxBanner           bool   `json:"ctxBanner"`
		CtxMeta             string `json:"ctxMeta"`
		ModeSummary         string `json:"modeSummary"`
		OpenIdxAfterClick   int    `json:"openIdxAfterClick"`
		CtxHasToolErr       bool   `json:"ctxHasToolErr"`
		CtxErrKinds         string `json:"ctxErrKinds"`
		CtxActiveKind       string `json:"ctxActiveKind"`
		TxtBtnOn            bool   `json:"txtBtnOn"`
		TxtErrCount         int    `json:"txtErrCount"`
		TxtMeta             string `json:"txtMeta"`
		TxtHasToolErr       bool   `json:"txtHasToolErr"`
		PvCount             int    `json:"pvCount"`
		RestoredTxtCount    int    `json:"restoredTxtCount"`
		RestoredSearch      string `json:"restoredSearch"`
		NarrowedCmdErrCount int    `json:"narrowedCmdErrCount"`
		ResetAllErrCount    int    `json:"resetAllErrCount"`
		ErrOffWhenShotsOn   bool   `json:"errOffWhenShotsOn"`
	}
	if err := json.Unmarshal([]byte(errCheckJSON), &errCheck); err != nil {
		t.Fatal(err)
	}
	if errCheck.InitLabel != "Errors (3)" ||
		errCheck.TxtInitLabel != "Errors (3)" ||
		!errCheck.HasErrClass ||
		errCheck.DefaultCtxCount != 7 ||
		errCheck.ErrParam != "1" ||
		errCheck.EventParamWhileErr != "" ||
		errCheck.CtxErrCount != 3 ||
		errCheck.CtxBanner ||
		errCheck.CtxMeta != "3 errors" ||
		errCheck.ModeSummary != "3 errors" ||
		errCheck.OpenIdxAfterClick != 6 ||
		!errCheck.CtxHasToolErr ||
		errCheck.CtxErrKinds != "all:All (3),command:Commands (1),tool_result:Tool results (1),assistant_response:Responses (1)" ||
		errCheck.CtxActiveKind != "all" ||
		!errCheck.TxtBtnOn ||
		errCheck.TxtErrCount != 3 ||
		errCheck.TxtMeta != "3 errors" ||
		!errCheck.TxtHasToolErr ||
		errCheck.PvCount != 4 ||
		errCheck.RestoredTxtCount != 7 ||
		errCheck.RestoredSearch != "?view=raw" ||
		errCheck.NarrowedCmdErrCount != 1 ||
		errCheck.ResetAllErrCount != 3 ||
		!errCheck.ErrOffWhenShotsOn {
		t.Fatalf("errors filter check mismatch: %+v", errCheck)
	}

	// 2. Deep-linking with ?errors=1 opens directly on the last error (index 6) with Errors filter active.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?errors=1"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && window.__step.errorsOnly === true)`)
	deepLinkState := evalJS(t, ws, `JSON.stringify({idx: window.__step.index, cards: document.querySelectorAll("#contextlist .ctx-card").length, btnOn: document.getElementById("ctx-errors-only").classList.contains("is-on")})`)
	if deepLinkState != `{"idx":6,"cards":3,"btnOn":true}` {
		t.Fatalf("deep-link ?errors=1 mismatch: %s", deepLinkState)
	}
	time.Sleep(1000 * time.Millisecond)
}
