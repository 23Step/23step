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

func TestPlayButtonIgnoresAllFilteredFramesInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   dir,
		OwnerEmail: testOwner,
		Team:       testMember,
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
	baseTS := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	// Run 1 (finalized): 8 mixed timeline items:
	//   0: screenshot ("Home")
	//   1: command ("pytest auth", exit 0)
	//   2: thought ("Checking billing logic")                [search:"billing"]
	//   3: command ("kubectl apply", exit 2)                 [ERROR #1]
	//   4: tool_call ("read_billing_config")                 [default-excluded, search:"billing"]
	//   5: tool_result ("validate_billing", status="error")  [default-excluded, ERROR #2, search:"billing"]
	//   6: screenshot ("Billing Dashboard")                  [search:"billing"]
	//   7: assistant_response ("All done", status="ok")
	r1Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":640,"screen_h":360,"scale":1,"run_name":"Play filter matrix","prompt":"Verify payment prompt-only-token"}`)
	var r1 contract.CreateRunResponse
	if err := decodeJSON(t, r1Res, &r1); err != nil {
		t.Fatal(err)
	}
	up0 := postFrame(t, ts, r1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 40, Y: 40, WindowTitle: "Home", App: "Chrome", URL: "http://127.0.0.1/home",
	}, false)
	putPNG(t, up0.UploadURL, gridLabeled(t, "Home", 40, 40))

	exitZero := 0
	exitTwo := 2
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: r1.RunID, Command: "pytest auth", Cwd: "/repo", Shell: "zsh", ExitCode: &exitZero,
		StartedAt: baseTS.Add(1 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(context.Background(), caller, tenant.CommandInput{
		RunID: r1.RunID, Command: "kubectl apply -f broken.yaml", Cwd: "/repo", Shell: "zsh", ExitCode: &exitTwo,
		StartedAt: baseTS.Add(3 * time.Second).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{
			ID: "pf-th-2", RunID: r1.RunID, Kind: "thought",
			Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).UnixNano(),
			Text: "Checking billing logic",
		},
		{
			ID: "pf-tc-4", RunID: r1.RunID, Kind: "tool_call",
			Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).UnixNano(),
			ToolName: "read_billing_config", Args: `{"path":"billing.yaml"}`,
		},
		{
			ID: "pf-tr-5", RunID: r1.RunID, Kind: "tool_result",
			Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(5 * time.Second).UnixNano(),
			ToolName: "validate_billing", Status: "error", Result: "ERR_BILLING_SCHEMA",
		},
		{
			ID: "pf-ar-7", RunID: r1.RunID, Kind: "assistant_response",
			Ts: baseTS.Add(7 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(7 * time.Second).UnixNano(),
			Status: "ok", Text: "All done",
		},
	}); err != nil {
		t.Fatal(err)
	}
	up6 := postFrame(t, ts, r1.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerClick, Ts: baseTS.Add(6 * time.Second).Format(time.RFC3339),
		X: 80, Y: 60, WindowTitle: "Billing Dashboard", App: "Chrome", URL: "http://127.0.0.1/billing",
	}, false)
	putPNG(t, up6.UploadURL, gridLabeled(t, "Billing", 80, 60))
	authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	var sh1 contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/share", "{}"), &sh1); err != nil {
		t.Fatal(err)
	}

	// Run 2 (finalized, 0 errors): verifies Errors filter hides non-error frame on stage & disables Play.
	rNoErrRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":640,"screen_h":360,"scale":1,"run_name":"Clean run","prompt":"No errors here"}`)
	var rNoErr contract.CreateRunResponse
	if err := decodeJSON(t, rNoErrRes, &rNoErr); err != nil {
		t.Fatal(err)
	}
	upClean := postFrame(t, ts, rNoErr.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 40, Y: 40, WindowTitle: "Clean Shot", App: "Chrome",
	}, false)
	putPNG(t, upClean.UploadURL, gridLabeled(t, "Clean", 40, 40))
	authed(t, ts, http.MethodPost, "/runs/"+rNoErr.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	var shNoErr contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+rNoErr.RunID+"/share", "{}"), &shNoErr); err != nil {
		t.Fatal(err)
	}

	// Run 3 (LIVE / non-finalized): [0: screenshot, 1: thought, 2: tool_call (default-excluded tail)].
	rLiveRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":640,"screen_h":360,"scale":1,"run_name":"Live filtered tail"}`)
	var rLive contract.CreateRunResponse
	if err := decodeJSON(t, rLiveRes, &rLive); err != nil {
		t.Fatal(err)
	}
	upLive := postFrame(t, ts, rLive.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 40, Y: 40, WindowTitle: "Live Shot", App: "Chrome",
	}, false)
	putPNG(t, upLive.UploadURL, gridLabeled(t, "Live", 40, 40))
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{
			ID: "live-th-1", RunID: rLive.RunID, Kind: "thought",
			Ts: baseTS.Add(1 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(1 * time.Second).UnixNano(),
			Text: "Active thought",
		},
		{
			ID: "live-tc-2", RunID: rLive.RunID, Kind: "tool_call",
			Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).UnixNano(),
			ToolName: "tail_tool", Args: `{}`,
		},
	}); err != nil {
		t.Fatal(err)
	}
	var shLive contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+rLive.RunID+"/share", "{}"), &shLive); err != nil {
		t.Fatal(err)
	}

	// Run 4 (branched / multi): main has frame #1 (fork point), agent-a has cmd (filtered under Screenshots) + frame #2.
	rBranchRes := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":80,"screen_h":40,"scale":1,"run_name":"Branched filter"}`, testToken)
	var rBranch contract.CreateRunResponse
	if err := decodeJSON(t, rBranchRes, &rBranch); err != nil {
		t.Fatal(err)
	}
	upBMain := postFrame(t, ts, rBranch.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 10, Y: 10, WindowTitle: "Main Fork", App: "Chrome", Branch: "main",
	}, false)
	putPNG(t, upBMain.UploadURL, tinyPNG(t))
	cmdBranch := postJSON(t, ts, http.MethodPost, "/runs/"+rBranch.RunID+"/commands",
		`{"command":"go test ./branch","started_at":"`+baseTS.Add(1*time.Second).Format(time.RFC3339)+`","branch":"agent-a","parent_branch":"main","fork_kind":"frame","fork_seq":1,"fork_branch":"main"}`,
		testToken)
	if cmdBranch.StatusCode != http.StatusCreated && cmdBranch.StatusCode != http.StatusOK {
		t.Fatalf("branch cmd status=%d body=%s", cmdBranch.StatusCode, readBody(t, cmdBranch))
	}
	cmdBranch.Body.Close()
	upBForkRes := postJSON(t, ts, http.MethodPost, "/runs/"+rBranch.RunID+"/frames",
		`{"seq":1,"trigger":"click","ts":"`+baseTS.Add(2*time.Second).Format(time.RFC3339)+`","x":20,"y":20,"window_title":"Branch Shot","app":"Chrome","branch":"agent-a","parent_branch":"main","fork_kind":"frame","fork_seq":1,"fork_branch":"main"}`,
		testToken)
	var upBFork contract.FrameUpload
	if err := decodeJSON(t, upBForkRes, &upBFork); err != nil {
		t.Fatal(err)
	}
	putPNG(t, upBFork.UploadURL, tinyPNG(t))
	authed(t, ts, http.MethodPost, "/runs/"+rBranch.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	var shBranch contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+rBranch.RunID+"/share", "{}"), &shBranch); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1360, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	installPlayRecorder := `
		(function(){
			var sp = document.getElementById("speed");
			if (sp && !sp.querySelector('option[value="25"]')) {
				var opt = document.createElement("option");
				opt.value = "25";
				opt.textContent = "25x";
				sp.appendChild(opt);
			}
			if (sp) sp.value = "25";
			window.__playFromCurrent = function() {
				window.__visited = [window.__step.index];
				if (window.__playPoll) clearInterval(window.__playPoll);
				window.__playPoll = setInterval(function(){
					var cur = window.__step.index;
					if (window.__visited[window.__visited.length - 1] !== cur) {
						window.__visited.push(cur);
					}
				}, 10);
				document.getElementById("play").click();
			};
			return "ok";
		})()
	`

	// --- 1. Run 1: Search, Errors, Screenshots, and Default exclusion playback ---
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + sh1.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && document.getElementById("play") && !document.getElementById("play").disabled && document.getElementById("play").textContent === "Play"`)
	evalJS(t, ws, installPlayRecorder)

	// 1a. Default "all" filter visits all 8 moments (including tool_call 4 and tool_result 5).
	evalJS(t, ws, `window.__step.show(0); window.__playFromCurrent(); "ok"`)
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 7`)
	gotDefault := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visited.join(","); })()`)
	if gotDefault != "0,1,2,3,4,5,6,7" {
		t.Fatalf("default all-filter playback visited %q, want 0,1,2,3,4,5,6,7", gotDefault)
	}

	// 1b. Search filter ("billing") matches [2, 4, 5, 6] (including tool_call 4 & tool_result 5).
	// Play must ONLY visit 2,4,5,6 and ignore 0,1,3,7!
	searchSetup := evalJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "billing";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var state = {
			idx: window.__step.index,
			fc: document.getElementById("framecount").textContent,
			playDisabled: document.getElementById("play").disabled,
			tcFilteredOut: document.querySelectorAll("#markers .marker-bar")[4].classList.contains("is-filtered-out")
		};
		window.__playFromCurrent();
		return JSON.stringify(state);
	})()`)
	if searchSetup != `{"idx":2,"fc":"01 / 04","playDisabled":false,"tcFilteredOut":false}` {
		t.Fatalf("unexpected billing search state: %s", searchSetup)
	}
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 6`)
	gotSearch := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visited.join(","); })()`)
	if gotSearch != "2,4,5,6" {
		t.Fatalf("search-filtered playback visited %q, want 2,4,5,6", gotSearch)
	}

	// 1c. Replaying from end (index 6) wraps to first search match (2) and visits ONLY 2,4,5,6!
	evalJS(t, ws, `window.__playFromCurrent(); "ok"`)
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 6 && window.__visited.length >= 4`)
	gotSearchWrap := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visited.join(","); })()`)
	if gotSearchWrap != "6,2,4,5,6" && gotSearchWrap != "2,4,5,6" {
		t.Fatalf("search-filtered wrap replay visited %q, want 6,2,4,5,6", gotSearchWrap)
	}

	// 1d. Clicking a non-matching Context card (index 3) while searching keeps stage visible,
	//     and clicking Play skips forward to 4 -> 5 -> 6 without dwelling on non-matching frames!
	midCheck := evalJS(t, ws, `(function(){
		window.__step.show(3);
		var stageEmptyHidden = document.getElementById("stageemptyshots").hidden;
		window.__visited = [];
		if (window.__playPoll) clearInterval(window.__playPoll);
		window.__playPoll = setInterval(function(){
			var cur = window.__step.index;
			if (!window.__visited.length || window.__visited[window.__visited.length - 1] !== cur) {
				window.__visited.push(cur);
			}
		}, 10);
		document.getElementById("play").click();
		return JSON.stringify({stageEmptyHidden: stageEmptyHidden, afterClickIdx: window.__step.index});
	})()`)
	if midCheck != `{"stageEmptyHidden":true,"afterClickIdx":4}` {
		t.Fatalf("unexpected play-from-disallowed-search-frame state: %s", midCheck)
	}
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 6`)
	gotFromMid := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visited.join(","); })()`)
	if gotFromMid != "4,5,6" {
		t.Fatalf("play from disallowed frame 3 under search visited %q, want 4,5,6", gotFromMid)
	}

	// 1e. Prompt-only search ("prompt-only-token") and 0-match search ("no-match-zzz") disable Play!
	noMatchJSON := evalJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "prompt-only-token";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var promptOnlyDisabled = document.getElementById("play").disabled;
		var promptOnlyFC = document.getElementById("framecount").textContent;
		inp.value = "no-match-zzz";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var zeroDisabled = document.getElementById("play").disabled;
		// Jump to tool_call (4) via search, then clear search -> stays on tool_call (4) under default "all" filter.
		inp.value = "read_billing_config";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var onToolIdx = window.__step.index;
		inp.value = "";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		var afterClearIdx = window.__step.index;
		var afterClearDisabled = document.getElementById("play").disabled;
		var tcRestored = document.querySelectorAll("#markers .marker-bar")[4].classList.contains("is-filtered-out");
		return JSON.stringify({
			promptOnlyDisabled: promptOnlyDisabled,
			promptOnlyFC: promptOnlyFC,
			zeroDisabled: zeroDisabled,
			onToolIdx: onToolIdx,
			afterClearIdx: afterClearIdx,
			afterClearDisabled: afterClearDisabled,
			tcRestored: tcRestored
		});
	})()`)
	if noMatchJSON != `{"promptOnlyDisabled":true,"promptOnlyFC":"0 / 0","zeroDisabled":true,"onToolIdx":4,"afterClearIdx":4,"afterClearDisabled":false,"tcRestored":false}` {
		t.Fatalf("unexpected zero-match/clear search behavior: %s", noMatchJSON)
	}

	// 1f. Errors filter -> Play visits ONLY error indices [3, 5]!
	evalJS(t, ws, `document.getElementById("ctx-errors-only").click(); window.__step.show(3); window.__playFromCurrent(); "ok"`)
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 5`)
	gotErrors := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visited.join(","); })()`)
	if gotErrors != "3,5" {
		t.Fatalf("errors-filtered playback visited %q, want 3,5", gotErrors)
	}

	// 1g. Screenshots filter -> Play visits ONLY screenshot indices [0, 6]!
	evalJS(t, ws, `document.getElementById("ctx-screenshots-only").click(); window.__step.show(0); window.__playFromCurrent(); "ok"`)
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 6`)
	gotShots := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visited.join(","); })()`)
	if gotShots != "0,6" {
		t.Fatalf("screenshots-filtered playback visited %q, want 0,6", gotShots)
	}
	// Reset screenshots filter for subsequent runs.
	evalJS(t, ws, `document.getElementById("ctx-screenshots-only").click(); "ok"`)

	// --- 2. Run 2: Errors filter with 0 errors hides stage frame & disables Play ---
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shNoErr.ShareID + "?errors=1"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && window.__step.errorsOnly === true`)
	emptyErrJSON := evalJS(t, ws, `JSON.stringify({
		emptyVisible: !document.getElementById("stageemptyshots").hidden,
		emptyText: document.getElementById("stageemptyshots").textContent,
		imgHidden: document.getElementById("frame").hidden,
		playDisabled: document.getElementById("play").disabled,
		fc: document.getElementById("framecount").textContent
	})`)
	if emptyErrJSON != `{"emptyVisible":true,"emptyText":"No errors in this run","imgHidden":true,"playDisabled":true,"fc":"0 / 0"}` {
		t.Fatalf("unexpected 0-error filtered stage state: %s", emptyErrJSON)
	}

	// --- 3. Run 3 (Live): Direct ?step=3 opens unfiltered ("all"), and applying an explicit event filter that hides tail tool_call shows Play (not Live) and plays allowed frames [0, 1] -> Live ---
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shLive.ShareID + "?step=3"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && window.__step.index === 2 && window.__step.eventFilterMode === "all" && document.getElementById("play") && !document.getElementById("play").disabled`)
	evalJS(t, ws, installPlayRecorder)
	// Explicitly exclude tool_call on the live run and seek onto filtered-out tail index 2 to verify Play ignores it.
	evalJS(t, ws, `window.__step.setEventFilter("-tool_call"); window.__step.show(2); "ok"`)
	waitJS(t, ws, `document.getElementById("play") && !document.getElementById("play").disabled`)
	liveTailBefore := evalJS(t, ws, `JSON.stringify({
		text: document.getElementById("play").textContent,
		isLive: document.getElementById("play").classList.contains("is-live"),
		disabled: document.getElementById("play").disabled
	})`)
	if liveTailBefore != `{"text":"Play","isLive":false,"disabled":false}` {
		t.Fatalf("expected Play (not Live) on filtered-out tail step, got %s", liveTailBefore)
	}
	evalJS(t, ws, `
		window.__visited = [];
		window.__playPoll = setInterval(function(){
			var cur = window.__step.index;
			if (!window.__visited.length || window.__visited[window.__visited.length - 1] !== cur) {
				window.__visited.push(cur);
			}
		}, 10);
		document.getElementById("play").click();
		"ok"
	`)
	waitJS(t, ws, `!window.__step.playing && window.__step.index === 1 && document.getElementById("play").classList.contains("is-live")`)
	gotLive := evalJS(t, ws, `(function(){ clearInterval(window.__playPoll); return window.__visited.join(","); })()`)
	if gotLive != "0,1" {
		t.Fatalf("live-run playback from filtered tail visited %q, want 0,1", gotLive)
	}

	// --- 4. Run 4 (Branched): Screenshots filter skips filtered branch command on fork pick ---
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shBranch.ShareID + "?screenshots=1"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && window.__step.screenshotsOnly === true && document.getElementById("play") && !document.getElementById("play").disabled`)
	evalJS(t, ws, installPlayRecorder)
	evalJS(t, ws, `document.getElementById("play").click(); "ok"`)
	waitJS(t, ws, `!!document.querySelector("#forks button.lane-card")`)
	branchPick := evalJS(t, ws, `(function(){
		var btn = document.querySelector("#forks button.lane-card");
		btn.click();
		return JSON.stringify({idx: window.__step.index, fc: document.getElementById("framecount").textContent});
	})()`)
	// Indices in Run 4: 0=main frame, 1=agent-a cmd (filtered out!), 2=agent-a frame.
	// Picking agent-a must jump straight to index 2 (skipping filtered-out cmd at index 1)!
	var bp struct {
		Idx int    `json:"idx"`
		FC  string `json:"fc"`
	}
	if err := json.Unmarshal([]byte(branchPick), &bp); err != nil {
		t.Fatal(err)
	}
	if bp.Idx != 2 || bp.FC != "02 / 02" {
		t.Fatalf("expected fork pick under Screenshots filter to skip filtered cmd (1) and land on frame 2 (02 / 02), got %+v", bp)
	}
}
