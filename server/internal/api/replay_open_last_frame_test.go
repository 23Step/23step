package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestReplayAlwaysOpensAtLastFrameInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
		Team:       testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)

	// Run 1 (finalized):
	//   0: frame seq=1 (click + URL)
	//   1: command ("go test", exit 0)
	//   2: command ("deploy", exit 2)            [ERROR #1]
	//   3: frame seq=2 (key, no URL)             [LAST SCREENSHOT]
	//   4: assistant_response (status="error")   [ERROR #2, LAST DEFAULT-ALLOWED]
	//   5: tool_call ("cleanup_tmp")             [DEFAULT-EXCLUDED, VERY LAST]
	var r1 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", `{"screen_w":640,"screen_h":360,"scale":1,"run_name":"Finalized last frame","prompt":"Ship release prompt_only_sentinel"}`), &r1); err != nil {
		t.Fatal(err)
	}
	up0 := postFrame(t, ts, r1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 40, Y: 40, WindowTitle: "Start", App: "Chrome", URL: "http://127.0.0.1/start",
	}, false)
	putPNG(t, up0.UploadURL, gridLabeled(t, "Start", 40, 40))

	exitZero, exitTwo := 0, 2
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: r1.RunID, Command: "go test ./...", Cwd: "/repo", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(1 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: r1.RunID, Command: "deploy --prod", Cwd: "/repo", Shell: "zsh", ExitCode: &exitTwo,
		StartedAt: baseTS.Add(2 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	up3 := postFrame(t, ts, r1.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerKey, Ts: baseTS.Add(3 * time.Second).Format(time.RFC3339),
		X: 80, Y: 60, WindowTitle: "Final Shot", App: "Chrome",
	}, false)
	putPNG(t, up3.UploadURL, gridLabeled(t, "Final Shot", 80, 60))
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{
			ID: "r1-resp", RunID: r1.RunID, Kind: "assistant_response", Status: "STATUS_CODE_ERROR",
			Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).Unix(),
			Text: "Deployment exited with code 2",
		},
		{
			ID: "r1-tc", RunID: r1.RunID, Kind: "tool_call", ToolName: "cleanup_tmp",
			Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(5 * time.Second).Unix(),
			Args: `{"dir":"/tmp/build"}`,
		},
	}); err != nil {
		t.Fatal(err)
	}
	fin1 := authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/finalize", `{}`)
	readBody(t, fin1)
	if fin1.StatusCode != http.StatusOK {
		t.Fatalf("finalize r1: %d", fin1.StatusCode)
	}
	var sh1 contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/share", `{}`), &sh1); err != nil {
		t.Fatal(err)
	}

	// Run 2 (live / unfinalized) ending in default-excluded tool_call:
	//   0: frame seq=1
	//   1: command ("npm run dev")
	//   2: tool_call ("poll_health") [default-excluded]
	var r2 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", `{"screen_w":640,"screen_h":360,"scale":1,"run_name":"Live tail last frame","prompt":"Start dev server"}`), &r2); err != nil {
		t.Fatal(err)
	}
	liveUp0 := postFrame(t, ts, r2.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 20, Y: 20, WindowTitle: "Boot", App: "Chrome", URL: "http://127.0.0.1/boot",
	}, false)
	putPNG(t, liveUp0.UploadURL, gridLabeled(t, "Boot", 20, 20))
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: r2.RunID, Command: "npm run dev", Cwd: "/repo", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(1 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{
			ID: "r2-tc", RunID: r2.RunID, Kind: "tool_call", ToolName: "poll_health",
			Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).Unix(),
			Args: `{"url":"http://127.0.0.1/health"}`,
		},
	}); err != nil {
		t.Fatal(err)
	}
	var sh2 contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+r2.RunID+"/share", `{}`), &sh2); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1"}, devToolsLoopbackArgs()...)...)
	setChromeWindow(t, port, ws, 1280, 840)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	navAndWait := func(rawURL, readyExpr string) {
		t.Helper()
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": rawURL})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, readyExpr)
	}

	type snap struct {
		Opening      int    `json:"opening"`
		Idx          int    `json:"idx"`
		FC           string `json:"fc"`
		Search       string `json:"search"`
		EmptyHidden  bool   `json:"emptyHidden"`
		PlayText     string `json:"playText"`
		PlayDisabled bool   `json:"playDisabled"`
		Live         bool   `json:"live"`
	}
	readSnap := func() snap {
		t.Helper()
		raw := evalJS(t, ws, `JSON.stringify({
			opening: window.__step.opening,
			idx: window.__step.index,
			fc: document.getElementById("framecount").textContent,
			search: location.search,
			emptyHidden: document.getElementById("stageemptyshots").hidden,
			playText: document.getElementById("play").textContent,
			playDisabled: document.getElementById("play").disabled,
			live: !!window.__step.live
		})`)
		var s snap
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatalf("unmarshal snap %s: %v", raw, err)
		}
		return s
	}

	// 1. Bare finalized URL opens with "all" filter on the very last frame (5 = tool_call).
	navAndWait(ts.URL+"/s/"+sh1.ShareID, `!!window.__step && document.getElementById("play") && !document.getElementById("play").disabled && document.getElementById("play").textContent === "Play"`)
	if got := readSnap(); got.Opening != 5 || got.Idx != 5 || got.FC != "06 / 06" || got.Search != "" || !got.EmptyHidden || got.Live {
		t.Fatalf("bare finalized open mismatch: %+v", got)
	}

	// Pressing Play from the last frame wraps to frame 0 and plays through [0,1,2,3,4,5].
	evalJS(t, ws, `(function(){
		var sp = document.getElementById("speed");
		var opt = document.createElement("option");
		opt.value = "25"; opt.textContent = "25x"; sp.appendChild(opt); sp.value = "25";
		window.__visited = [];
		window.__poll = setInterval(function(){
			var cur = window.__step.index;
			if (!window.__visited.length || window.__visited[window.__visited.length - 1] !== cur) window.__visited.push(cur);
		}, 10);
		document.getElementById("play").click();
	})()`)
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 5 && window.__visited.length >= 6`)
	if visited := evalJS(t, ws, `(function(){ clearInterval(window.__poll); return window.__visited.join(","); })()`); visited != "0,1,2,3,4,5" {
		t.Fatalf("Play wrap from last frame visited %q, want 0,1,2,3,4,5", visited)
	}

	// 2. ?event=all opens at very last frame (5 = tool_call).
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?event=all", `!!window.__step && document.getElementById("play") && !document.getElementById("play").disabled`)
	if got := readSnap(); got.Opening != 5 || got.Idx != 5 || got.FC != "06 / 06" || !got.EmptyHidden {
		t.Fatalf("?event=all open mismatch: %+v", got)
	}

	// 3. ?screenshots=1 opens at last screenshot (3 = seq 2 key frame).
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?screenshots=1", `!!window.__step && window.__step.screenshotsOnly === true && !document.getElementById("play").disabled`)
	if got := readSnap(); got.Opening != 3 || got.Idx != 3 || got.FC != "02 / 02" || !got.EmptyHidden {
		t.Fatalf("?screenshots=1 open mismatch: %+v", got)
	}

	// 4. ?errors=1 opens at last error (4 = assistant_response error).
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?errors=1", `!!window.__step && window.__step.errorsOnly === true && !document.getElementById("play").disabled`)
	if got := readSnap(); got.Opening != 4 || got.Idx != 4 || got.FC != "02 / 02" || !got.EmptyHidden {
		t.Fatalf("?errors=1 open mismatch: %+v", got)
	}

	// 5. ?view=preview and ?view=raw both default to "all" and open at very last frame (5).
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?view=preview", `!!window.__step && window.__step.view === "preview"`)
	if got := readSnap(); got.Opening != 5 || got.Idx != 5 || got.FC != "06 / 06" || !got.EmptyHidden {
		t.Fatalf("?view=preview open mismatch: %+v", got)
	}
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?view=raw", `!!window.__step && window.__step.view === "raw"`)
	if got := readSnap(); got.Opening != 5 || got.Idx != 5 || got.FC != "06 / 06" || !got.EmptyHidden {
		t.Fatalf("?view=raw open mismatch: %+v", got)
	}

	// 6. Explicit deep links (?step=1, ?index=1, ?frame=1) still honor target, and popstate to bare URL returns to last frame cleanly.
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?step=1&view=raw", `!!window.__step && window.__step.view === "raw" && window.__step.index === 0`)
	evalJS(t, ws, `history.pushState(null, "", "/s/`+sh1.ShareID+`"); window.dispatchEvent(new PopStateEvent("popstate"));`)
	waitJS(t, ws, `window.__step.view === "context" && window.__step.index === 5 && location.search === ""`)

	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?index=1", `!!window.__step && window.__step.index === 1`)
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?frame=1", `!!window.__step && window.__step.index === 0`)

	// 7. Prompt-only search under ?screenshots=1 falls back to last stage-allowed screenshot (3) without bogus empty-screenshots message.
	navAndWait(ts.URL+"/s/"+sh1.ShareID+"?screenshots=1&q=prompt_only_sentinel", `!!window.__step && window.__step.screenshotsOnly === true && document.getElementById("searchcount") && !document.getElementById("searchcount").hidden`)
	if got := readSnap(); got.Opening != 3 || got.Idx != 3 || got.FC != "0 / 0" || !got.EmptyHidden || !got.PlayDisabled {
		t.Fatalf("prompt-only search + ?screenshots=1 open mismatch: %+v", got)
	}

	// 8. Live (unfinalized) run ending in tool_call opens with "all" filter at last frame (2) in Live mode and auto-advances.
	navAndWait(ts.URL+"/s/"+sh2.ShareID, `!!window.__step && window.__step.live === true && document.getElementById("play").classList.contains("is-live")`)
	if got := readSnap(); got.Opening != 2 || got.Idx != 2 || got.FC != "03 / 03" || got.Search != "" || !got.EmptyHidden || got.PlayText != "Live" {
		t.Fatalf("live tail open mismatch: %+v", got)
	}
	if behind := evalJS(t, ws, `String(document.getElementById("golive").classList.contains("is-behind"))`); behind != "false" {
		t.Fatalf("expected #golive not behind on initial live open, got %s", behind)
	}
	liveUp3 := postFrame(t, ts, r2.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerClick, Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339),
		X: 120, Y: 90, WindowTitle: "Ready", App: "Chrome", URL: "http://127.0.0.1/ready",
	}, false)
	putPNG(t, liveUp3.UploadURL, gridLabeled(t, "Ready", 120, 90))
	waitJS(t, ws, `window.__step.index === 3 && document.getElementById("framecount").textContent === "04 / 04" && window.__step.live === true`)

	// 9. Opening a run from the Live Widget always defaults to "all" filter (never inheriting previous filter or stale localStorage),
	//    even when clicking "Open live ->" on a different run or re-opening the currently filtered run.
	evalJS(t, ws, `localStorage.setItem("step23_step_event_filters_v2", JSON.stringify({mode:"include",keys:["command"]}));`)
	navAndWait(ts.URL+"/s/"+sh1.ShareID, `!!window.__step && window.__step.eventFilterMode === "all" && !!window.__agentDock && window.__agentDock.isInitialized && window.__agentDock.isInitialized()`)
	evalJS(t, ws, `document.querySelector('#contextkinds [data-kind-filter="command"]').click();`)
	waitJS(t, ws, `window.__step.eventFilterMode === "include" && location.search.indexOf("event=command") >= 0`)
	// Expand Live Widget dock and click the live run's "Open live ->" link.
	evalJS(t, ws, `var tbtn = document.querySelector("[data-dock-toggle]"); if (tbtn && document.querySelector("[data-dock-panel]").hidden) tbtn.click(); "ok"`)
	waitJS(t, ws, `!!document.querySelector('[data-agent-row="`+r2.RunID+`"] .agent-step-link') || !!document.querySelector('[data-session-toggle="run:`+r2.RunID+`"]')`)
	evalJS(t, ws, `(function(){
		var row = document.querySelector('[data-agent-row="`+r2.RunID+`"] .agent-step-link');
		if (!row) {
			var st = document.querySelector('[data-session-toggle="run:`+r2.RunID+`"]');
			if (st) st.click();
		}
		return "ok";
	})()`)
	waitJS(t, ws, `!!document.querySelector('[data-agent-row="`+r2.RunID+`"] .agent-step-link')`)
	evalJS(t, ws, `document.querySelector('[data-agent-row="`+r2.RunID+`"] .agent-step-link').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/s/`+sh2.ShareID+`" && window.__step && window.__step.shareID === "`+sh2.ShareID+`" && window.__step.eventFilterMode === "all"`)
	if got := evalJS(t, ws, `JSON.stringify({mode: window.__step.eventFilterMode, active: Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(','), fc: document.getElementById("framecount").textContent, search: location.search})`); got != `{"mode":"all","active":"all","fc":"04 / 04","search":""}` {
		t.Fatalf("live widget open run filter mismatch: %s", got)
	}
	// Filter the live run to "command", then click "Open live ->" on the SAME run in the Live Widget -> resets back to "all"!
	evalJS(t, ws, `document.querySelector('#contextkinds [data-kind-filter="command"]').click();`)
	waitJS(t, ws, `window.__step.eventFilterMode === "include" && location.search.indexOf("event=command") >= 0`)
	evalJS(t, ws, `document.querySelector('[data-agent-row="`+r2.RunID+`"] .agent-step-link').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/s/`+sh2.ShareID+`" && location.search === "" && window.__step && window.__step.eventFilterMode === "all"`)
	if got := evalJS(t, ws, `JSON.stringify({mode: window.__step.eventFilterMode, active: Array.prototype.map.call(document.querySelectorAll('#contextkinds .kind-pill.is-on'), function(b){ return b.getAttribute('data-kind-filter'); }).join(','), fc: document.getElementById("framecount").textContent})`); got != `{"mode":"all","active":"all","fc":"04 / 04"}` {
		t.Fatalf("live widget re-open same run filter mismatch: %s", got)
	}
}
