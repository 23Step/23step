package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestBrowserActiveTabOnlyPollingZeroSSE(t *testing.T) {
	t.Parallel()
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
	var (
		liveSSEConnects  atomic.Int64
		stepSSEConnects  atomic.Int64
		liveSnapFetches  atomic.Int64
		stepDocOrDeltas  atomic.Int64
	)
	baseHandler := srv.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/live/events":
			liveSSEConnects.Add(1)
		case strings.HasPrefix(r.URL.Path, "/s/") && strings.HasSuffix(r.URL.Path, "/events"):
			stepSSEConnects.Add(1)
		case r.URL.Path == "/app/live/snapshot":
			liveSnapFetches.Add(1)
		case strings.HasPrefix(r.URL.Path, "/s/") && strings.HasSuffix(r.URL.Path, ".json"):
			stepDocOrDeltas.Add(1)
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

	// Create a live unfinalized public run so we can test both signed-in and anonymous active/hidden tabs.
	run := createRun(t, ts, 640, 360, 1)
	now := time.Now().UTC()
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: now.Format(time.RFC3339Nano),
		X: 20, Y: 30, WindowTitle: "Active Tab Check", App: "Chrome",
		Description: "Frame 1",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))

	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{
		{
			ID: "at-1", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "user_prompt",
			Ts: now.Add(20 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: now.Add(20 * time.Millisecond).UnixNano(),
			Text: "Only update active browser tabs", Harness: "antigravity", Model: "gemini-2.5-pro",
		},
		{
			ID: "at-2", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "thought",
			Ts: now.Add(50 * time.Millisecond).Format(time.RFC3339Nano), TsUnix: now.Add(50 * time.Millisecond).UnixNano(),
			Text: "Checking visibilityState lifecycle", Harness: "antigravity", Model: "gemini-2.5-pro", TotalTokens: 120,
		},
	}); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", `{}`)
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	patchRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"public"}`, testOwner)
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("PATCH visibility status=%d body=%s", patchRes.StatusCode, readBody(t, patchRes))
	}
	_ = patchRes.Body.Close()

	// launchChrome exposes 127.0.0.1:9222 (or a free loopback port if 9222 is busy).
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 860)

	// 1. Signed-in /s/<shareID> view: waits for dock + step viewer, must open ZERO SSE streams.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23Live && !!window.__step23LiveDeltaStats && !!document.getElementById("scrub") && Number(document.getElementById("scrub").max) >= 1`)

	if liveSSEConnects.Load() != 0 || stepSSEConnects.Load() != 0 {
		t.Fatalf("browser opened SSE streams: liveSSE=%d stepSSE=%d, want 0 and 0", liveSSEConnects.Load(), stepSSEConnects.Load())
	}

	beforeScrub, _ := strconv.Atoi(evalJS(t, ws, `document.getElementById("scrub").max`))

	// 2. Background the tab (visibilityState = "hidden"): polling must stop completely while hidden.
	evalJS(t, ws, `(function(){
		Object.defineProperty(document, "visibilityState", {value: "hidden", configurable: true});
		Object.defineProperty(document, "hidden", {value: true, configurable: true});
		document.dispatchEvent(new Event("visibilitychange"));
		return document.visibilityState;
	})()`)
	time.Sleep(150 * time.Millisecond)

	snapsAtHide := liveSnapFetches.Load()
	deltasAtHide := stepDocOrDeltas.Load()

	// Append 2 trace events while the tab is hidden and wait 1.8s (> 2x active 750ms poll cadence).
	for i := 0; i < 2; i++ {
		evIdx := 3 + i
		evT := time.Now().UTC()
		if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{{
			ID: "at-" + strconv.Itoa(evIdx), OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "tool_call",
			Ts: evT.Format(time.RFC3339Nano), TsUnix: evT.UnixNano(),
			ToolName: "read_file", Args: fmt.Sprintf(`{"n":%d}`, evIdx),
			Harness: "antigravity", Model: "gemini-2.5-pro", TotalTokens: 80,
		}}); err != nil {
			t.Fatal(err)
		}
		srv.notifyLive(ownerP.OrgID, "trace", run.RunID)
	}
	time.Sleep(1800 * time.Millisecond)

	if got := liveSnapFetches.Load(); got != snapsAtHide {
		t.Fatalf("hidden signed-in tab polled /app/live/snapshot: before=%d after=%d, want 0 requests while hidden", snapsAtHide, got)
	}
	if got := stepDocOrDeltas.Load(); got != deltasAtHide {
		t.Fatalf("hidden signed-in tab polled /s/%s.json: before=%d after=%d, want 0 requests while hidden", share.ShareID, deltasAtHide, got)
	}

	// 3. Activate the tab again (visibilityState = "visible"): must immediately catch up!
	evalJS(t, ws, `(function(){
		Object.defineProperty(document, "visibilityState", {value: "visible", configurable: true});
		Object.defineProperty(document, "hidden", {value: false, configurable: true});
		document.dispatchEvent(new Event("visibilitychange"));
		return document.visibilityState;
	})()`)
	wantAfterWake := beforeScrub + 2
	waitJS(t, ws, fmt.Sprintf(`Number(document.getElementById("scrub").max) === %d && window.__step23LiveDeltaStats.deltaFetches >= 1`, wantAfterWake))

	// 4. Anonymous viewer (no window.__step23Live shared dock): also uses active-tab-only delta polling and pauses when hidden.
	cdpCall(t, ws, "Network.clearBrowserCookies", map[string]any{})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!window.__step23Live && !!window.__step23LiveDeltaStats && !!document.getElementById("scrub") && Number(document.getElementById("scrub").max) === `+strconv.Itoa(wantAfterWake))

	evalJS(t, ws, `(function(){
		Object.defineProperty(document, "visibilityState", {value: "hidden", configurable: true});
		Object.defineProperty(document, "hidden", {value: true, configurable: true});
		document.dispatchEvent(new Event("visibilitychange"));
		return "hidden";
	})()`)
	time.Sleep(150 * time.Millisecond)
	anonDeltasAtHide := stepDocOrDeltas.Load()

	evT := time.Now().UTC()
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{{
		ID: "at-anon-5", OrgID: ownerP.OrgID, RunID: run.RunID, Kind: "assistant_response",
		Ts: evT.Format(time.RFC3339Nano), TsUnix: evT.UnixNano(),
		Text: "Completed while anonymous tab was hidden", Harness: "antigravity", Model: "gemini-2.5-pro", TotalTokens: 150,
	}}); err != nil {
		t.Fatal(err)
	}
	srv.notifyLive(ownerP.OrgID, "trace", run.RunID)
	time.Sleep(2000 * time.Millisecond)

	if got := stepDocOrDeltas.Load(); got != anonDeltasAtHide {
		t.Fatalf("hidden anonymous tab polled /s/%s.json: before=%d after=%d, want 0 requests while hidden", share.ShareID, anonDeltasAtHide, got)
	}

	// Wake anonymous tab -> immediately fetches delta and reflects new entry.
	evalJS(t, ws, `(function(){
		Object.defineProperty(document, "visibilityState", {value: "visible", configurable: true});
		Object.defineProperty(document, "hidden", {value: false, configurable: true});
		document.dispatchEvent(new Event("visibilitychange"));
		return "visible";
	})()`)
	waitJS(t, ws, fmt.Sprintf(`Number(document.getElementById("scrub").max) === %d && window.__step23LiveDeltaStats.deltaFetches >= 1`, wantAfterWake+1))

	if liveSSEConnects.Load() != 0 || stepSSEConnects.Load() != 0 {
		t.Fatalf("SSE connections opened during browser session: liveSSE=%d stepSSE=%d, want 0 and 0", liveSSEConnects.Load(), stepSSEConnects.Load())
	}
}

func TestOpenStepFastRedirectZeroGCSAndFriendlyHTMLFailPage(t *testing.T) {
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
	cs := &countingStore{store: srv.store}
	srv.store = cs
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	run := createRun(t, ts, 1280, 720, 1)
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	// Redirecting /app/runs/{id} and /runs/{id}/view when ShareID is already bound must do 0 storage reads.
	cs.reset()
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req1, err := http.NewRequest(http.MethodGet, ts.URL+"/app/runs/"+run.RunID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req1.Header.Set("Accept", "text/html,application/xhtml+xml")
	req1.AddCookie(stepCookie(testOwner))
	res1, err := noRedirectClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_ = res1.Body.Close()
	if res1.StatusCode != http.StatusSeeOther || res1.Header.Get("Location") != "/s/"+share.ShareID {
		t.Fatalf("openStep got status=%d loc=%q, want 303 /s/%s", res1.StatusCode, res1.Header.Get("Location"), share.ShareID)
	}

	req2, err := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+run.RunID+"/view", nil)
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("Accept", "text/html,application/xhtml+xml")
	req2.AddCookie(stepCookie(testOwner))
	res2, err := noRedirectClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusSeeOther || !strings.HasSuffix(res2.Header.Get("Location"), "/s/"+share.ShareID) {
		t.Fatalf("view redirect got status=%d loc=%q, want 303 .../s/%s", res2.StatusCode, res2.Header.Get("Location"), share.ShareID)
	}

	if cs.getRunObj.Load() != 0 || cs.getShare.Load() != 0 || cs.listSidecars.Load() != 0 || cs.getManifest.Load() != 0 {
		t.Fatalf("fast redirect touched object storage: getRun=%d getShare=%d sidecars=%d manifest=%d",
			cs.getRunObj.Load(), cs.getShare.Load(), cs.listSidecars.Load(), cs.getManifest.Load())
	}

	// Browser HTML requests hitting failPage get a styled retryable HTML page instead of raw {"error":"internal error"} JSON.
	recHTML := httptest.NewRecorder()
	htmlReq := httptest.NewRequest(http.MethodGet, "/s/"+share.ShareID, nil)
	htmlReq.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	srv.failPage(recHTML, htmlReq, errors.New("connection pool exhausted"))
	htmlBody := recHTML.Body.String()
	if recHTML.Code != http.StatusInternalServerError || !strings.HasPrefix(recHTML.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("failPage HTML got status=%d ct=%q", recHTML.Code, recHTML.Header().Get("Content-Type"))
	}
	if strings.Contains(htmlBody, `{"error":"internal error"}`) || !strings.Contains(htmlBody, "Try again") {
		t.Fatalf("failPage HTML body unexpected: %s", htmlBody)
	}

	// JSON / API callers still receive {"error":"internal error"}.
	recJSON := httptest.NewRecorder()
	jsonReq := httptest.NewRequest(http.MethodGet, "/s/"+share.ShareID+".json", nil)
	jsonReq.Header.Set("Accept", "application/json")
	srv.failPage(recJSON, jsonReq, errors.New("connection pool exhausted"))
	if recJSON.Code != http.StatusInternalServerError || !strings.HasPrefix(recJSON.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("failPage JSON got status=%d ct=%q", recJSON.Code, recJSON.Header().Get("Content-Type"))
	}
	if strings.TrimSpace(recJSON.Body.String()) != `{"error":"internal error"}` {
		t.Fatalf("failPage JSON body = %q", recJSON.Body.String())
	}

	_ = ctx
}

func TestBatchPostFramesSingleIndexAndSidecars(t *testing.T) {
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

	run := createRun(t, ts, 1280, 720, 1)
	now := time.Now().UTC()
	batchReq := contract.BatchFrameRequest{
		Frames: []contract.Frame{
			{Seq: 1, Trigger: contract.TriggerClick, Ts: now.Format(time.RFC3339Nano), App: "Chrome", WindowTitle: "Tab 1", Hostname: "host-a"},
			{Seq: 2, Trigger: contract.TriggerClick, Ts: now.Add(50 * time.Millisecond).Format(time.RFC3339Nano), App: "Chrome", WindowTitle: "Tab 2"},
			{Seq: 3, Trigger: contract.TriggerClick, Ts: now.Add(100 * time.Millisecond).Format(time.RFC3339Nano), App: "Chrome", WindowTitle: "Tab 3", IdenticalToSeq: 2},
		},
	}
	rawBody, err := json.Marshal(batchReq)
	if err != nil {
		t.Fatal(err)
	}
	res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames", string(rawBody))
	var batchOut contract.BatchFrameResponse
	if err := decodeJSON(t, res, &batchOut); err != nil {
		t.Fatalf("batch decode: %v", err)
	}
	if len(batchOut.Frames) != 3 || batchOut.Frames[0].UploadURL == "" || batchOut.Frames[1].UploadURL == "" || !batchOut.Frames[2].Deduplicated {
		t.Fatalf("unexpected batch response: %+v", batchOut.Frames)
	}

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := srv.accounts.GetRun(ctx, ownerP, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !meta.SummarySynced || meta.FrameCount != 3 || meta.ScreenshotCount != 3 || meta.Hostname != "host-a" {
		t.Fatalf("batch frame rollup mismatch: %+v", meta)
	}
}
