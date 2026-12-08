package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStepDeltaDigestEndpointAndSSE(t *testing.T) {
	ctx := context.Background()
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

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	run := createRun(t, ts, 640, 360, 1)
	png := tinyPNG(t)
	t0 := time.Now().UTC().Add(-10 * time.Second)
	up1 := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 25, Y: 30, WindowTitle: "Editor — rocket 🚀", App: "Chrome",
		Description: "Initial frame — café ☕",
	}, false)
	putPNG(t, up1.UploadURL, png)

	// Seed large initial trace events (with non-ASCII text) so delta savings are clear.
	bigPayload := strings.Repeat("line of tool output — αβγ 🚀\n", 180)
	initEvents := []tenant.TraceEvent{
		{
			ID: "ev-1", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "user_prompt",
			Ts: t0.Add(100 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: t0.Add(100 * time.Millisecond).UnixNano(),
			Text: "Optimize UI snappiness — check naïve reloads", Harness: "gemini", Model: "gemini-3.1-pro",
		},
		{
			ID: "ev-2", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "tool_result",
			Ts: t0.Add(200 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: t0.Add(200 * time.Millisecond).UnixNano(),
			ToolName: "run_command", Args: `{"cmd":"git status"}`, Result: bigPayload, Status: "ok", TotalTokens: 420,
		},
	}
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, initEvents); err != nil {
		t.Fatal(err)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", `{"visibility":"public"}`)
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	patchVis := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"public"}`, testOwner)
	patchVis.Body.Close()

	// 1. Read initial full StepDocument.
	fullRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	fullRaw := readBody(t, fullRes)
	var baseDoc contract.StepDocument
	if err := json.Unmarshal([]byte(fullRaw), &baseDoc); err != nil {
		t.Fatal(err)
	}
	pdig, ok := contract.StepPrefixDigest(baseDoc, len(baseDoc.Frames), len(baseDoc.Commands), len(baseDoc.Events))
	if !ok || pdig == "" {
		t.Fatalf("StepPrefixDigest failed: ok=%v pdig=%q", ok, pdig)
	}

	// 2. Open per-step SSE stream with delta=1 before appending new events.
	sseCtx, sseCancel := context.WithCancel(ctx)
	defer sseCancel()
	sseURL := fmt.Sprintf("%s/s/%s/events?delta=1&fc=%d&cc=%d&ec=%d&pdig=%s",
		ts.URL, share.ShareID, len(baseDoc.Frames), len(baseDoc.Commands), len(baseDoc.Events), url.QueryEscape(pdig))
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, sseURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()

	type sseMsg struct {
		event string
		data  string
	}
	sseCh := make(chan sseMsg, 16)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
		var curEv, curData string
		for sc.Scan() {
			ln := sc.Text()
			if strings.HasPrefix(ln, "event: ") {
				curEv = strings.TrimSpace(strings.TrimPrefix(ln, "event: "))
			} else if strings.HasPrefix(ln, "data: ") {
				curData = strings.TrimPrefix(ln, "data: ")
			} else if ln == "" && curEv != "" {
				sseCh <- sseMsg{event: curEv, data: curData}
				curEv, curData = "", ""
			}
		}
	}()

	// Wait for initial snapshot on SSE so subscription is active.
	select {
	case m := <-sseCh:
		if m.event != "snapshot" {
			t.Fatalf("first SSE event = %q, want snapshot", m.event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE snapshot")
	}

	// 3. Append a new trace event and notify live hub.
	nextEv := tenant.TraceEvent{
		ID: "ev-3", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "assistant_response",
		Ts: t0.Add(500 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: t0.Add(500 * time.Millisecond).UnixNano(),
		Text: "Delta response arrived cleanly.", Status: "ok", TotalTokens: 180,
	}
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{nextEv}); err != nil {
		t.Fatal(err)
	}
	srv.notifyLive(ownerP.OrgID, "trace", run.RunID)

	// Verify /s/{id}.json?delta=1 returns a compact StepDelta containing ONLY ev-3!
	deltaURL := fmt.Sprintf("%s/s/%s.json?delta=1&fc=%d&cc=%d&ec=%d&pdig=%s",
		ts.URL, share.ShareID, len(baseDoc.Frames), len(baseDoc.Commands), len(baseDoc.Events), url.QueryEscape(pdig))
	deltaRes := sessionReq(t, http.MethodGet, deltaURL, "", testOwner)
	deltaRaw := readBody(t, deltaRes)
	var gotDelta contract.StepDelta
	if err := json.Unmarshal([]byte(deltaRaw), &gotDelta); err != nil {
		t.Fatalf("decode delta: %v\n%s", err, deltaRaw)
	}
	if !gotDelta.Delta {
		t.Fatalf("expected delta=true, got raw=%s", deltaRaw)
	}
	if gotDelta.BaseFrames != 1 || gotDelta.BaseEvents != 2 || len(gotDelta.AppendEvents) != 1 || gotDelta.AppendEvents[0].ID != "ev-3" {
		t.Fatalf("unexpected delta payload: %+v", gotDelta)
	}
	if len(deltaRaw)*2 >= len(fullRaw) {
		t.Fatalf("expected delta payload (%d bytes) to be <50%% of full doc (%d bytes)", len(deltaRaw), len(fullRaw))
	}

	// Verify SSE stream pushed event: step_delta directly without needing an extra HTTP fetch!
	var sawSSEDelta bool
	deadline := time.After(3 * time.Second)
	for !sawSSEDelta {
		select {
		case m := <-sseCh:
			if m.event == "step_delta" {
				var pushed contract.StepDelta
				if err := json.Unmarshal([]byte(m.data), &pushed); err != nil {
					t.Fatalf("decode SSE step_delta: %v", err)
				}
				if pushed.Delta && len(pushed.AppendEvents) == 1 && pushed.AppendEvents[0].ID == "ev-3" {
					sawSSEDelta = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for SSE step_delta event")
		}
	}

	// 4. Mutate frame 1's annotation -> old pdig must mismatch and fall back to full StepDocument!
	annReq, err := http.NewRequest(http.MethodPut, ts.URL+"/s/"+share.ShareID+"/frames/1/annotations",
		strings.NewReader(`{"seq":1,"strokes":[],"notes":[{"x":0.2,"y":0.3,"text":"Check button contrast"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	annReq.AddCookie(stepCookie(testOwner))
	annReq.Header.Set("If-Match", "0")
	annReq.Header.Set("Content-Type", "application/json")
	annRes, err := http.DefaultClient.Do(annReq)
	if err != nil {
		t.Fatal(err)
	}
	annRes.Body.Close()
	if annRes.StatusCode != http.StatusOK {
		t.Fatalf("put annotation status = %d", annRes.StatusCode)
	}

	fallbackRes := sessionReq(t, http.MethodGet, deltaURL, "", testOwner)
	fallbackRaw := readBody(t, fallbackRes)
	var fallbackMap map[string]any
	if err := json.Unmarshal([]byte(fallbackRaw), &fallbackMap); err != nil {
		t.Fatal(err)
	}
	if fallbackMap["delta"] == true {
		t.Fatalf("expected full StepDocument fallback when prefix frame annotation changed, got delta: %s", fallbackRaw)
	}
	var fallbackDoc contract.StepDocument
	if err := json.Unmarshal([]byte(fallbackRaw), &fallbackDoc); err != nil {
		t.Fatal(err)
	}
	if len(fallbackDoc.Frames) != 1 || fallbackDoc.Frames[0].Annotations.Version != 1 || len(fallbackDoc.Events) != 3 {
		t.Fatalf("unexpected fallback doc: frames=%d annVer=%d events=%d",
			len(fallbackDoc.Frames), fallbackDoc.Frames[0].Annotations.Version, len(fallbackDoc.Events))
	}
}

func TestSoftNavAndLiveStepDeltaBrowser(t *testing.T) {
	requireChrome(t)
	ctx := context.Background()
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	var liveSSEConnects atomic.Int64
	var avatarHits atomic.Int64
	baseHandler := srv.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/live/events" {
			liveSSEConnects.Add(1)
		}
		if r.URL.Path == "/app/avatar" {
			avatarHits.Add(1)
		}
		baseHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(wrapped)
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// Seed an active unfinalized run with non-ASCII text so Chrome tests both /app/* soft-nav and live /s/<id> deltas.
	run := createRun(t, ts, 640, 360, 1)
	png := tinyPNG(t)
	now := time.Now().UTC()
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: now.Format(time.RFC3339Nano),
		X: 30, Y: 40, WindowTitle: "Dashboard", App: "Chrome",
		Description: "Initial screenshot — résumé ✓",
	}, false)
	putPNG(t, up.UploadURL, png)
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{
		{
			ID: "ev-b1", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "user_prompt",
			Ts: now.Add(50 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: now.Add(50 * time.Millisecond).UnixNano(),
			Text: "Verify soft navigation and live deltas — fast → faster", Harness: "gemini", Model: "gemini-3.1-pro",
		},
		{
			ID: "ev-b2", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "thought",
			Ts: now.Add(120 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: now.Add(120 * time.Millisecond).UnixNano(),
			Text: strings.Repeat("Analyzing component tree and SSE connections. ", 40), Harness: "gemini", Model: "gemini-3.1-pro", TotalTokens: 250,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.SetStepPrompt(ctx, ownerP, tenant.PromptUpdate{
		RunID:          run.RunID,
		Prompt:         "Verify soft navigation and live deltas",
		SessionID:      "sess-softnav-1",
		ConversationID: "conv-softnav-1",
	}); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)

	// 1. Open /app/dashboard and tag persistent DOM elements (<header> and [data-agent-dock]).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23SoftNav && !!document.querySelector("header.topbar") && !!document.querySelector("[data-agent-dock]")`)
	evalJS(t, ws, `document.querySelector("header.topbar").__keepTag = "kept"; document.querySelector("[data-agent-dock]").__keepTag = "kept"; "ok"`)

	sseBefore := liveSSEConnects.Load()
	avatarBefore := avatarHits.Load()

	// 2. Click "Runs" in topbar -> soft-navigates without page reload, dynamically loads runs.js, keeps topbar + SSE!
	evalJS(t, ws, `document.querySelector('.site-nav a[href="/app/runs"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/runs" && typeof window.__step23InitRunsPage === "function" && window.__step23SoftNav.stats().swaps >= 1`)
	if kept := evalJS(t, ws, `document.querySelector("header.topbar").__keepTag + ":" + document.querySelector("[data-agent-dock]").__keepTag`); kept != "kept:kept" {
		t.Fatalf("expected topbar and live dock DOM nodes to stay mounted across soft nav, got %q", kept)
	}
	if cur := evalJS(t, ws, `document.querySelector('.site-nav a[aria-current="page"]').getAttribute("href")`); cur != "/app/runs" {
		t.Fatalf("aria-current after soft nav to Runs = %q, want /app/runs", cur)
	}

	// 3. Change an autosubmit select filter on /app/runs -> soft-submits GET form without reload!
	evalJS(t, ws, `(function(){
		var sel = document.querySelector('select[name="status"][data-autosubmit="1"]');
		if (!sel) return "missing";
		sel.value = "running";
		sel.dispatchEvent(new Event("change", {bubbles: true}));
		return "triggered";
	})()`)
	waitJS(t, ws, `location.pathname === "/app/runs" && location.search.indexOf("status=running") >= 0 && window.__step23SoftNav.stats().swaps >= 2`)
	if kept := evalJS(t, ws, `document.querySelector("header.topbar").__keepTag`); kept != "kept" {
		t.Fatalf("autosubmit filter triggered hard reload instead of soft swap: __keepTag=%q", kept)
	}

	// 4. Soft-navigate to /app/sessions and /app/settings -> verify settings live-preview controls bind dynamically!
	evalJS(t, ws, `document.querySelector('.site-nav a[href="/app/sessions"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/sessions" && window.__step23SoftNav.stats().swaps >= 3`)

	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/settings"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/settings" && !!document.getElementById("live-overlay-settings") && document.getElementById("live-overlay-settings").getAttribute("data-dock-bound") === "1"`)
	evalJS(t, ws, `document.querySelector('#live-overlay-settings [data-test="start"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("preview-caption").textContent.indexOf("Start blink") >= 0`)

	// 5. History back() -> serves /app/sessions from soft-nav route cache with zero reload!
	evalJS(t, ws, `history.back(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/sessions" && window.__step23SoftNav.stats().cacheHits >= 1`)

	if sseAfter := liveSSEConnects.Load(); sseAfter != sseBefore {
		t.Fatalf("expected 0 extra /app/live/events SSE connections across 5 soft navigations, before=%d after=%d", sseBefore, sseAfter)
	}
	if avatarAfter := avatarHits.Load(); avatarAfter != avatarBefore {
		t.Fatalf("expected 0 extra /app/avatar requests across 5 soft navigations, before=%d after=%d", avatarBefore, avatarAfter)
	}

	// 6. Navigate to /s/<shareID> (hard navigation into step player) -> verify browser caches /app/avatar AND live updates use StepDelta!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23LiveDeltaStats && !!document.getElementById("scrub") && Number(document.getElementById("scrub").max) >= 1`)
	initMaxStr := evalJS(t, ws, `document.getElementById("scrub").max`)
	initMax, _ := strconv.Atoi(initMaxStr)

	if avatarOnStep := avatarHits.Load(); avatarOnStep != avatarBefore {
		t.Fatalf("expected browser HTTP cache (Cache-Control: private, max-age=300) to serve /app/avatar on /s/%s without hitting server, before=%d after=%d", share.ShareID, avatarBefore, avatarOnStep)
	}

	// Append 2 new live trace events and notify live stream -> Chrome player must fetch ?delta=1 and merge!
	for i := 0; i < 2; i++ {
		evIdx := 3 + i
		evTime := time.Now().UTC()
		if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{{
			ID: "ev-b" + strconv.Itoa(evIdx), OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "tool_call",
			Ts: evTime.Format(time.RFC3339Nano), TsUnix: evTime.UnixNano(),
			ToolName: "read_file", Args: fmt.Sprintf(`{"path":"file_%d.go"}`, evIdx),
			Harness: "gemini", Model: "gemini-3.1-pro", TotalTokens: 90,
		}}); err != nil {
			t.Fatal(err)
		}
		srv.notifyLive(ownerP.OrgID, "trace", run.RunID)
		time.Sleep(80 * time.Millisecond)
	}

	wantMax := initMax + 2
	waitJS(t, ws, fmt.Sprintf(`Number(document.getElementById("scrub").max) === %d && window.__step23LiveDeltaStats.deltaFetches >= 1 && window.__step23LiveDeltaStats.fullFetches === 0`, wantMax))
}

func TestLiveWidgetNoRefreshAcrossAllPagesBrowser(t *testing.T) {
	requireChrome(t)
	ctx := context.Background()
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		AdminEmails:  testOwner,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	var htmlDocNavsWithoutSoftHeader atomic.Int64
	baseHandler := srv.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet &&
			strings.Contains(r.Header.Get("Accept"), "text/html") &&
			r.Header.Get("X-Step23-Soft-Nav") == "" {
			htmlDocNavsWithoutSoftHeader.Add(1)
		}
		baseHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(wrapped)
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// Seed 2 foreground runs in the same session (1 finalized, 1 live) + 1 live background subagent run.
	run1 := createRun(t, ts, 640, 360, 1)
	t0 := time.Now().UTC().Add(-20 * time.Second)
	up1 := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 24, Y: 32, WindowTitle: "Step One", App: "Chrome", Description: "First run frame",
	}, false)
	putPNG(t, up1.UploadURL, tinyPNG(t))
	if _, err := srv.accounts.SetStepPrompt(ctx, ownerP, tenant.PromptUpdate{
		RunID:          run1.RunID,
		Prompt:         "First run in session",
		SessionID:      "sess-persist-1",
		ConversationID: "conv-persist-1",
	}); err != nil {
		t.Fatal(err)
	}
	finRes := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", "{}")
	_ = finRes.Body.Close()
	var share1 contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", "{}"), &share1); err != nil {
		t.Fatal(err)
	}

	run2Res := authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{"screen_w":640,"screen_h":360,"scale":1,"previous_run_id":%q}`, run1.RunID))
	var run2 contract.CreateRunResponse
	if err := decodeJSON(t, run2Res, &run2); err != nil {
		t.Fatal(err)
	}
	up2 := postFrame(t, ts, run2.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 40, Y: 50, WindowTitle: "Step Two Live", App: "Chrome", Description: "Second run live frame",
	}, false)
	putPNG(t, up2.UploadURL, tinyPNG(t))
	if _, err := srv.accounts.SetStepPrompt(ctx, ownerP, tenant.PromptUpdate{
		RunID:          run2.RunID,
		Prompt:         "Second live run in session",
		SessionID:      "sess-persist-1",
		ConversationID: "conv-persist-1",
		PreviousRunID:  run1.RunID,
	}); err != nil {
		t.Fatal(err)
	}
	var share2 contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/share", "{}"), &share2); err != nil {
		t.Fatal(err)
	}

	bgRes := authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{"screen_w":640,"screen_h":360,"scale":1,"previous_run_id":%q,"is_background":true,"background_kind":"subagent"}`, run2.RunID))
	var bgRun contract.CreateRunResponse
	if err := decodeJSON(t, bgRes, &bgRun); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.SetStepPrompt(ctx, ownerP, tenant.PromptUpdate{
		RunID:          bgRun.RunID,
		Prompt:         "Background researcher subagent",
		SessionID:      "sess-persist-1",
		ConversationID: "conv-persist-bg",
		PreviousRunID:  run2.RunID,
		IsBackground:   true,
		BackgroundKind: "subagent",
	}); err != nil {
		t.Fatal(err)
	}

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)

	// Initial hard load of /app/dashboard.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23SoftNav && !!window.__agentDock && !!document.querySelector("[data-agent-dock]") && document.querySelectorAll("[data-rail-dots] [data-run-id]").length >= 1`)

	// Expand the live widget, switch to the Background tab, and stamp identity markers on the dock + live bus.
	evalJS(t, ws, `(function(){
		window.__agentDock.expand();
		window.__agentDock.setTab("background");
		document.querySelector("[data-agent-dock]").__dockInstance = "persist-dock-1";
		window.__step23Live.__busInstance = "persist-bus-1";
		return "ok";
	})()`)
	waitJS(t, ws, `window.__agentDock.isExpanded() === true && window.__agentDock.getTab() === "background" && document.querySelectorAll("[data-running-list] [data-agent-row]").length === 1`)

	hardLoadsBefore := htmlDocNavsWithoutSoftHeader.Load()

	assertDockIntact := func(stepDesc string) {
		t.Helper()
		state := evalJS(t, ws, `(function(){
			var dock = document.querySelector("[data-agent-dock]");
			return [
				dock ? (dock.__dockInstance || "") : "missing",
				window.__step23Live ? (window.__step23Live.__busInstance || "") : "missing",
				window.__agentDock ? String(window.__agentDock.isExpanded()) : "missing",
				window.__agentDock ? window.__agentDock.getTab() : "missing"
			].join("|");
		})()`)
		if state != "persist-dock-1|persist-bus-1|true|background" {
			t.Fatalf("after %s: live widget refreshed or lost state: got %q", stepDesc, state)
		}
	}

	// 1. Click Marketplace in profile menu -> soft-navigates to /app/marketplace (catalog view) without reload!
	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/marketplace"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/marketplace" && !!document.getElementById("plugin-lastlook")`)
	assertDockIntact("Marketplace catalog navigation")
	if cur := evalJS(t, ws, `document.querySelector('#account-menu a[aria-current="page"]').getAttribute("href")`); cur != "/app/marketplace" {
		t.Fatalf("expected Marketplace menu item active, got %q", cur)
	}

	// Open #plugin-lastlook detail panel via hash and press history.back() -> stays in-place without re-fetching!
	swapsBeforeHash := evalJS(t, ws, `String(window.__step23SoftNav.stats().swaps)`)
	evalJS(t, ws, `document.querySelector('[data-open-plugin-detail="lastlook"]').click(); "ok"`)
	waitJS(t, ws, `location.hash === "#plugin-lastlook" && document.getElementById("plugin-lastlook").classList.contains("is-open")`)
	evalJS(t, ws, `history.back(); "ok"`)
	waitJS(t, ws, `location.hash === "" && !document.getElementById("plugin-lastlook").classList.contains("is-open")`)
	if swapsAfterHash := evalJS(t, ws, `String(window.__step23SoftNav.stats().swaps)`); swapsAfterHash != swapsBeforeHash {
		t.Fatalf("in-page hash popstate unexpectedly re-swapped main: before=%s after=%s", swapsBeforeHash, swapsAfterHash)
	}
	assertDockIntact("Marketplace hash detail back")

	// 2. Click Account in profile menu -> soft-navigates to /app/account, Organization (/app/organization), Billing (/app/billing), then /app/keys/new and back!
	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/account"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/account" && !!document.querySelector('form[action="/app/keys"]')`)
	assertDockIntact("Account navigation")

	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/organization"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/organization" && !!document.getElementById("org-section") && !!document.getElementById("your-organizations") && document.querySelector('#account-menu a[href="/app/organization"]').getAttribute("aria-current") === "page"`)
	assertDockIntact("Organization navigation")

	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/billing"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/billing" && !!document.querySelector('form[action="/billing/checkout"]') && document.querySelector('#account-menu a[href="/app/billing"]').getAttribute("aria-current") === "page"`)
	assertDockIntact("Billing navigation")

	evalJS(t, ws, `window.__step23SoftNav.navigate("/app/keys/new"); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/keys/new" && !!document.getElementById("create-key-scopes")`)
	assertDockIntact("Create API key page navigation")

	evalJS(t, ws, `document.querySelector('.create-key-foot a[href="/app/account"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/account" && !!document.querySelector('form[action="/app/keys"]')`)
	assertDockIntact("Return to Account from Create API key")

	// 3. Click Runs in topbar -> soft-navigates to /app/runs, then click into Step Viewer /s/<share1>!
	evalJS(t, ws, `document.querySelector('.site-nav a[href="/app/runs"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/runs" && !!document.querySelector('li.step-card')`)
	assertDockIntact("Runs page navigation")

	evalJS(t, ws, `window.__step23SoftNav.navigate("/s/`+share1.ShareID+`"); "ok"`)
	waitJS(t, ws, `location.pathname === "/s/`+share1.ShareID+`" && !!window.__step && document.querySelector("header.topbar").classList.contains("viewer-topbar") && !!document.querySelector(".share-controls #visibility") && !!document.getElementById("text-sel-pop")`)
	assertDockIntact("Step viewer /s/" + share1.ShareID + " navigation")

	// 4. Soft-navigate via /app/runs/<run2.RunID> redirect entry -> lands on /s/<share2> without refreshing dock!
	evalJS(t, ws, `window.__step23SoftNav.navigate("/app/runs/`+run2.RunID+`"); "ok"`)
	waitJS(t, ws, `location.pathname === "/s/`+share2.ShareID+`" && !!window.__step && document.body.classList.contains("is-live-commentable")`)
	assertDockIntact("Redirect /app/runs/<id> -> /s/" + share2.ShareID + " navigation")

	// 5. Navigate from Step Viewer to /app/sessions -> verify step.js tore down cleanly (no viewer-topbar, no body class, no leaked shortcuts)!
	evalJS(t, ws, `document.querySelector('.site-nav a[href="/app/sessions"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/sessions" && window.__step === null && !document.body.classList.contains("is-live-commentable") && !document.querySelector("header.topbar").classList.contains("viewer-topbar") && !document.querySelector(".share-controls") && !document.getElementById("step-data")`)
	assertDockIntact("Sessions page navigation from Step Viewer")

	// Verify Space keydown on /app/sessions is NOT preventDefaulted by a leaked step.js listener.
	if prevented := evalJS(t, ws, `String(!document.dispatchEvent(new KeyboardEvent("keydown", {key: " ", code: "Space", bubbles: true, cancelable: true})))`); prevented != "false" {
		t.Fatalf("leaked keydown listener prevented Space on /app/sessions")
	}

	// 6. Click into Session Detail /app/sessions/sess-persist-1!
	evalJS(t, ws, `window.__step23SoftNav.navigate("/app/sessions/sess-persist-1"); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/sessions/sess-persist-1" && !!document.querySelector("[data-session-detail-hero]")`)
	assertDockIntact("Session detail navigation")

	// 7. Click the Live Widget's own Settings gear link (/app/settings#live-overlay-settings) -> preserves hash & binds settings!
	evalJS(t, ws, `document.querySelector("[data-agent-dock] [data-open-settings]").click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/settings" && location.hash === "#live-overlay-settings" && !!document.getElementById("live-overlay-settings") && document.getElementById("live-overlay-settings").getAttribute("data-dock-bound") === "1"`)
	assertDockIntact("Live widget settings gear navigation")

	// 8. Click Admin in profile menu -> soft-navigates to /app/admin and submits GET filter form without reload!
	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/admin"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/admin" && document.querySelector('#account-menu a[href="/app/admin"]').getAttribute("aria-current") === "page"`)
	assertDockIntact("Admin page navigation")

	evalJS(t, ws, `window.__step23SoftNav.navigate("/app/admin?tab=audit"); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/admin" && location.search === "?tab=audit"`)
	assertDockIntact("Admin audit tab navigation")

	if hardLoadsAfter := htmlDocNavsWithoutSoftHeader.Load(); hardLoadsAfter != hardLoadsBefore {
		t.Fatalf("expected 0 hard HTML document reloads across all page navigations, before=%d after=%d", hardLoadsBefore, hardLoadsAfter)
	}
}

func TestPageLoadingAnimationBetweenNavigationsBrowser(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	releaseSessions := make(chan struct{})
	releaseRuns := make(chan struct{})
	releaseSettings := make(chan struct{})
	var sessionsWait atomic.Bool
	var runsWait atomic.Bool
	var settingsWait atomic.Bool
	sessionsWait.Store(true)
	runsWait.Store(true)
	settingsWait.Store(true)

	baseHandler := srv.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/sessions":
			if sessionsWait.Swap(false) {
				select {
				case <-releaseSessions:
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Second):
				}
			}
		case "/app/runs":
			if runsWait.Swap(false) {
				select {
				case <-releaseRuns:
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Second):
				}
			}
		case "/app/settings":
			if settingsWait.Swap(false) {
				select {
				case <-releaseSettings:
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Second):
				}
			}
		}
		baseHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(wrapped)
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23SoftNav && !!window.__step23PageLoader && !!document.querySelector('.site-nav a[href="/app/sessions"]')`)

	// 1. Click Sessions while server holds response -> verify immediate progress bar, dimmed main, and delayed floating pill.
	evalJS(t, ws, `document.querySelector('.site-nav a[href="/app/sessions"]').click(); "ok"`)
	waitJS(t, ws, `
		document.body.getAttribute("data-nav-loading") === "1" &&
		document.querySelector("main").getAttribute("data-soft-loading") === "1" &&
		document.querySelector("main").getAttribute("aria-busy") === "true" &&
		document.getElementById("step23-page-loader").getAttribute("data-state") === "loading" &&
		document.getElementById("step23-page-loader-pill").getAttribute("data-visible") === "true" &&
		document.querySelector("[data-page-loader-label]").textContent === "Loading Sessions…"
	`)
	if posOK := evalJS(t, ws, `(function(){
		var hdr = document.querySelector("header.topbar").getBoundingClientRect();
		var pill = document.getElementById("step23-page-loader-pill").getBoundingClientRect();
		var bar = document.getElementById("step23-page-loader").getBoundingClientRect();
		return (bar.top === 0 && bar.height >= 2 && pill.top >= hdr.bottom && pill.width > 80) ? "ok" : (bar.top + "," + bar.height + "," + pill.top + "," + hdr.bottom);
	})()`); posOK != "ok" {
		t.Fatalf("unexpected loader geometry: %s", posOK)
	}
	assertSpinnerRotating := func(mode string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, ws, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		nextID := 1
		send := func(method string, params any) json.RawMessage {
			id := nextID
			nextID++
			payload, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
			if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
				t.Fatal(err)
			}
			for {
				_, data, err := conn.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var msg struct {
					ID     int             `json:"id"`
					Result json.RawMessage `json:"result"`
					Error  json.RawMessage `json:"error"`
				}
				if json.Unmarshal(data, &msg) != nil || msg.ID != id {
					continue
				}
				if len(msg.Error) > 0 && string(msg.Error) != "null" {
					t.Fatalf("%s (%s): %s", mode, method, msg.Error)
				}
				return msg.Result
			}
		}
		evalOnConn := func(expr string) string {
			raw := send("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
			var res struct {
				Result struct {
					Value any `json:"value"`
				} `json:"result"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				t.Fatalf("%s: unmarshal eval result: %v", mode, err)
			}
			return fmt.Sprint(res.Result.Value)
		}

		send("Emulation.setEmulatedMedia", map[string]any{
			"features": []map[string]string{{"name": "prefers-reduced-motion", "value": mode}},
		})
		t1 := evalOnConn(`(function(){
			var ring = document.querySelector("#step23-page-loader-pill .page-nav-spinner-ring");
			var core = document.querySelector("#step23-page-loader-pill .page-nav-spinner-core");
			if (!ring || !core) return "missing";
			var rs = getComputedStyle(ring);
			var cs = getComputedStyle(core);
			return JSON.stringify({
				reduced: window.matchMedia("(prefers-reduced-motion: reduce)").matches,
				ringAnim: rs.animationName,
				ringState: rs.animationPlayState,
				ringDur: parseFloat(rs.animationDuration) || 0,
				ringTransform: rs.transform,
				coreAnim: cs.animationName
			});
		})()`)
		time.Sleep(140 * time.Millisecond)
		t2 := evalOnConn(`getComputedStyle(document.querySelector("#step23-page-loader-pill .page-nav-spinner-ring")).transform`)
		var info struct {
			Reduced       bool    `json:"reduced"`
			RingAnim      string  `json:"ringAnim"`
			RingState     string  `json:"ringState"`
			RingDur       float64 `json:"ringDur"`
			RingTransform string  `json:"ringTransform"`
			CoreAnim      string  `json:"coreAnim"`
		}
		if err := json.Unmarshal([]byte(t1), &info); err != nil {
			t.Fatalf("%s: parse spinner state %q: %v", mode, t1, err)
		}
		wantReduced := mode == "reduce"
		if info.Reduced != wantReduced {
			t.Fatalf("%s: expected reduced=%v, got %+v", mode, wantReduced, info)
		}
		if info.RingAnim != "spin" || info.RingState != "running" || info.RingDur <= 0 || info.CoreAnim != "pageNavCorePulse" {
			t.Fatalf("%s: expected spinning ring and pulsing core, got %+v", mode, info)
		}
		if info.RingTransform == "" || info.RingTransform == "none" || t2 == "" || t2 == "none" || info.RingTransform == t2 {
			t.Fatalf("%s: expected spinner ring transform to rotate over time, got t1=%q t2=%q", mode, info.RingTransform, t2)
		}
	}
	assertSpinnerRotating("no-preference")
	assertSpinnerRotating("reduce")
	saveShot(t, ws, "page-loading-animation-inflight.png")

	// Release /app/sessions -> verify clean completion back to idle and no lingering loading attributes.
	close(releaseSessions)
	waitJS(t, ws, `
		location.pathname === "/app/sessions" &&
		document.body.getAttribute("data-nav-loading") === null &&
		document.querySelector("main").getAttribute("data-soft-loading") === null &&
		document.querySelector("main").getAttribute("aria-busy") === null &&
		document.getElementById("step23-page-loader-pill").getAttribute("data-visible") === "false" &&
		document.getElementById("step23-page-loader").getAttribute("data-state") === "idle" &&
		!document.querySelector("main").classList.contains("is-page-entering")
	`)

	// 2. Superseding navigation mid-flight: start slow Runs, then redirect to slow Settings -> label updates cleanly without breaking loader.
	evalJS(t, ws, `document.querySelector('.site-nav a[href="/app/runs"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("step23-page-loader-pill").getAttribute("data-visible") === "true" && document.querySelector("[data-page-loader-label]").textContent === "Loading Runs…"`)

	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/settings"]').click(); "ok"`)
	waitJS(t, ws, `document.getElementById("step23-page-loader").getAttribute("data-state") === "loading" && document.getElementById("step23-page-loader-pill").getAttribute("data-visible") === "true" && document.querySelector("[data-page-loader-label]").textContent === "Loading Settings…"`)

	close(releaseSettings)
	close(releaseRuns)
	waitJS(t, ws, `
		location.pathname === "/app/settings" &&
		document.getElementById("step23-page-loader").getAttribute("data-state") === "idle" &&
		document.getElementById("step23-page-loader-pill").getAttribute("data-visible") === "false" &&
		document.body.getAttribute("data-nav-loading") === null
	`)

	// 3. Cached navigation (history.back -> /app/sessions) pulses bar without flashing the floating pill.
	evalJS(t, ws, `history.back(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/sessions" && window.__step23SoftNav.stats().cacheHits >= 1`)
	if pillDuringCache := evalJS(t, ws, `document.getElementById("step23-page-loader-pill").getAttribute("data-visible")`); pillDuringCache != "false" {
		t.Fatalf("expected floating pill to stay hidden on cached navigation, got %q", pillDuringCache)
	}
	waitJS(t, ws, `document.getElementById("step23-page-loader").getAttribute("data-state") === "idle"`)

	// 4. In-page hash navigation on Marketplace does not activate the page loading pill.
	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/marketplace"]').click(); "ok"`)
	waitJS(t, ws, `location.pathname === "/app/marketplace" && !!document.getElementById("plugin-lastlook") && document.getElementById("step23-page-loader").getAttribute("data-state") === "idle"`)
	evalJS(t, ws, `document.querySelector('[data-open-plugin-detail="lastlook"]').click(); "ok"`)
	waitJS(t, ws, `location.hash === "#plugin-lastlook"`)
	if stateOnHash := evalJS(t, ws, `document.getElementById("step23-page-loader").getAttribute("data-state")`); stateOnHash != "idle" {
		t.Fatalf("in-page hash link should not trigger page loader, got %q", stateOnHash)
	}
}

