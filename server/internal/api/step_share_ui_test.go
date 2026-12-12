package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestStepQueryParamForwardingOnOpenAndView(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com",
	})
	res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":800,"screen_h":600,"scale":1,"prompt":"Test step redirect"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"/app/runs/" + created.RunID + "?step=3",
		"/app/steps/" + created.RunID + "?step=3&view=raw",
		"/runs/" + created.RunID + "/view?step=4",
	} {
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		req.AddCookie(stepCookie(testOwner))
		got, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got.Body.Close()
		loc := got.Header.Get("Location")
		if got.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s status=%d loc=%q", path, got.StatusCode, loc)
		}
		if strings.Contains(path, "view=raw") && !strings.HasSuffix(loc, "?step=3&view=raw") {
			t.Fatalf("expected ?step=3&view=raw in redirect for %s, got %q", path, loc)
		}
		if strings.HasSuffix(path, "?step=3") && !strings.HasSuffix(loc, "?step=3") {
			t.Fatalf("expected ?step=3 in redirect for %s, got %q", path, loc)
		}
		if strings.HasSuffix(path, "?step=4") && !strings.HasSuffix(loc, "?step=4") {
			t.Fatalf("expected ?step=4 in redirect for %s, got %q", path, loc)
		}
	}
}

func TestStepQueryParamAndShareUIInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Create a multi-run session with 4 steps on run1 so we can verify step query params, viewer share UI, sessions, runs, and dashboard.
	r1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 800,
		"screen_h": 600,
		"scale": 1,
		"session_id": "sess-share-e2e",
		"conversation_id": "conv-share-e2e",
		"session_title": "Share Step Query Param Session",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "feat/share-step",
		"prompt": "Add selected step query param and share buttons"
	}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, r1Res, &run1); err != nil {
		t.Fatal(err)
	}
	png := tinyPNG(t)
	up1 := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-26T10:00:00Z",
		X: 40, Y: 50, WindowTitle: "Home", App: "Chrome", URL: "http://127.0.0.1/home", Button: intPtr(1),
	}, false)
	putPNG(t, up1.UploadURL, png)
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/api","exit_code":0,"duration_ms":210,"ts":"2026-11-26T10:00:01Z"}`).Body.Close()
	up2 := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 3, Trigger: contract.TriggerClick, Ts: "2026-11-26T10:00:02Z",
		X: 120, Y: 90, WindowTitle: "Settings", App: "Chrome", URL: "http://127.0.0.1/settings", Button: intPtr(1),
	}, false)
	putPNG(t, up2.UploadURL, png)
	up3 := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 4, Trigger: contract.TriggerKey, Ts: "2026-11-26T10:00:03Z",
		X: 200, Y: 150, WindowTitle: "Done", App: "Chrome", URL: "http://127.0.0.1/done",
	}, false)
	putPNG(t, up3.UploadURL, png)
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	s1Res := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", `{}`)
	var share1 contract.ShareResponse
	if err := decodeJSON(t, s1Res, &share1); err != nil {
		t.Fatal(err)
	}

	r2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 800,
		"screen_h": 600,
		"scale": 1,
		"session_id": "sess-share-e2e",
		"conversation_id": "conv-share-e2e",
		"session_title": "Share Step Query Param Session",
		"previous_step": "`+run1.RunID+`",
		"prompt": "Follow-up verification run"
	}`)
	var run2 contract.CreateRunResponse
	if err := decodeJSON(t, r2Res, &run2); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/commands", `{"command":"echo ok","exit_code":0,"duration_ms":50,"ts":"2026-11-26T10:01:00Z"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	installClipboardSpy := func() {
		evalJS(t, ws, `(function(){
			window.__copiedList = [];
			window.__lastCopied = "";
			try {
				Object.defineProperty(navigator, "clipboard", {
					configurable: true,
					value: {
						writeText: function(txt) {
							window.__lastCopied = String(txt);
							window.__copiedList.push(String(txt));
							return Promise.resolve();
						}
					}
				});
			} catch (e) {
				if (navigator.clipboard) {
					navigator.clipboard.writeText = function(txt) {
						window.__lastCopied = String(txt);
						window.__copiedList.push(String(txt));
						return Promise.resolve();
					};
				}
			}
		})()`)
	}

	// 1. Open /s/{shareID}?step=3 directly -> opens on 0-based index 2 (step 3) and populates #steplink with ?step=3.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share1.ShareID + "?step=3"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && !!document.getElementById("play") && !document.getElementById("play").disabled`)
	installClipboardSpy()

	openStateJSON := evalJS(t, ws, `JSON.stringify({
		index: window.__step.index,
		search: location.search,
		steplink: document.getElementById("steplink").value,
		hasTopShare: !!document.getElementById("share-btn"),
		hasPromptCopy: !!document.getElementById("prompt-copy-url"),
		hasPromptShare: !!document.getElementById("prompt-share-btn"),
		hasSessionCopy: !!document.querySelector("#sessioncontext .copy-url-btn"),
		hasSessionShare: !!document.querySelector("#sessioncontext .share-url-btn"),
		hasViewbarCopy: !!document.getElementById("viewbar-copy-url"),
		hasViewbarShare: !!document.getElementById("viewbar-share-btn"),
		hasTransportCopy: !!document.getElementById("transport-copy-step"),
		hasTransportShare: !!document.getElementById("transport-share-step"),
		hasInspectorCopy: !!document.getElementById("inspector-copy-step"),
		hasInspectorShare: !!document.getElementById("inspector-share-step"),
		ctxCardBtns: document.querySelectorAll("#contextlist .ctx-card .ctx-step-actions button").length
	})`)
	var openState struct {
		Index             int    `json:"index"`
		Search            string `json:"search"`
		Steplink          string `json:"steplink"`
		HasTopShare       bool   `json:"hasTopShare"`
		HasPromptCopy     bool   `json:"hasPromptCopy"`
		HasPromptShare    bool   `json:"hasPromptShare"`
		HasSessionCopy    bool   `json:"hasSessionCopy"`
		HasSessionShare   bool   `json:"hasSessionShare"`
		HasViewbarCopy    bool   `json:"hasViewbarCopy"`
		HasViewbarShare   bool   `json:"hasViewbarShare"`
		HasTransportCopy  bool   `json:"hasTransportCopy"`
		HasTransportShare bool   `json:"hasTransportShare"`
		HasInspectorCopy  bool   `json:"hasInspectorCopy"`
		HasInspectorShare bool   `json:"hasInspectorShare"`
		CtxCardBtns       int    `json:"ctxCardBtns"`
	}
	if err := json.Unmarshal([]byte(openStateJSON), &openState); err != nil {
		t.Fatal(err)
	}
	wantStep3URL := ts.URL + "/s/" + share1.ShareID + "?step=3"
	if openState.Index != 2 || openState.Search != "?step=3" || openState.Steplink != wantStep3URL {
		t.Fatalf("expected ?step=3 -> index 2 & steplink %q, got %+v", wantStep3URL, openState)
	}
	if !openState.HasTopShare || !openState.HasPromptCopy || !openState.HasPromptShare ||
		!openState.HasTransportCopy || !openState.HasTransportShare ||
		!openState.HasInspectorCopy || !openState.HasInspectorShare || openState.CtxCardBtns < 8 {
		t.Fatalf("missing viewer copy/share controls: %+v", openState)
	}
	if openState.HasSessionCopy || openState.HasSessionShare {
		t.Fatalf("expected redundant Copy session URL / Share session pills to be removed from #sessioncontext, got %+v", openState)
	}
	if openState.HasViewbarCopy || openState.HasViewbarShare {
		t.Fatalf("expected redundant Copy URL / Share buttons to be removed from #viewbar, got %+v", openState)
	}

	// 2. Selecting step 2 via Context card updates ?step=2 and #steplink, and Copy buttons copy exact step/run URLs.
	evalJS(t, ws, `document.querySelector('#contextlist .ctx-card[data-index="1"]').click()`)
	waitJS(t, ws, `window.__step.index === 1 && location.search === "?step=2"`)
	if got := evalJS(t, ws, `document.getElementById("steplink").value`); got != ts.URL+"/s/"+share1.ShareID+"?step=2" {
		t.Fatalf("steplink after clicking step 2 = %q", got)
	}
	evalJS(t, ws, `document.getElementById("transport-copy-step").click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); got != ts.URL+"/s/"+share1.ShareID+"?step=2" {
		t.Fatalf("transport-copy-step copied %q", got)
	}
	evalJS(t, ws, `document.getElementById("prompt-copy-url").click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); got != ts.URL+"/s/"+share1.ShareID {
		t.Fatalf("prompt-copy-url copied %q", got)
	}

	// 3. Per-step Copy URL in Raw view and Preview mode (and verify active filters are never baked into copied step URLs).
	evalJS(t, ws, `document.getElementById("mode-text").click()`)
	waitJS(t, ws, `window.__step.view === "raw" && location.search === "?step=2&view=raw"`)
	evalJS(t, ws, `document.querySelector('#textlist .text-entry[data-index="3"] .copy-url-btn').click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); got != ts.URL+"/s/"+share1.ShareID+"?step=4&view=raw" {
		t.Fatalf("raw entry 4 copy-url copied %q", got)
	}
	evalJS(t, ws, `window.__step.setEventFilter("thought"); document.getElementById("transport-copy-step").click();`)
	if got := evalJS(t, ws, `window.__lastCopied`); strings.Contains(got, "event=") || !strings.Contains(got, "?step=") {
		t.Fatalf("copied step URL should omit active event filter, got %q", got)
	}
	evalJS(t, ws, `window.__step.setEventFilter("all")`)
	evalJS(t, ws, `document.getElementById("mode-preview").click()`)
	waitJS(t, ws, `window.__step.view === "preview" && document.querySelectorAll("#previewlist .pv-mode-card[data-index] .copy-url-btn").length > 0`)
	evalJS(t, ws, `document.querySelector('#previewlist .pv-mode-card[data-index] .copy-url-btn').click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); !strings.Contains(got, "/s/"+share1.ShareID+"?step=") {
		t.Fatalf("preview step card copy-url copied %q", got)
	}

	// 4. Viewer Share popover (#viewer-share-pop): scope switching (step / run / session), Markdown copy, and Visibility PATCH.
	evalJS(t, ws, `window.__step.show(1)`)
	waitJS(t, ws, `window.__step.index === 1 && location.search.indexOf("step=2") >= 0`)
	evalJS(t, ws, `document.getElementById("share-btn").click()`)
	waitJS(t, ws, `!!document.getElementById("viewer-share-pop") && !document.getElementById("viewer-share-pop").hidden`)
	if got := evalJS(t, ws, `document.querySelector("#viewer-share-pop [data-share-pop-url]").value`); !strings.Contains(got, "step=2") {
		t.Fatalf("share pop step scope url = %q", got)
	}
	evalJS(t, ws, `document.querySelector('#viewer-share-pop [data-share-scope="run"]').click()`)
	if got := evalJS(t, ws, `document.querySelector("#viewer-share-pop [data-share-pop-url]").value`); got != ts.URL+"/s/"+share1.ShareID {
		t.Fatalf("share pop run scope url = %q", got)
	}
	evalJS(t, ws, `document.querySelector('#viewer-share-pop [data-share-scope="session"]').click()`)
	if got := evalJS(t, ws, `document.querySelector("#viewer-share-pop [data-share-pop-url]").value`); got != ts.URL+"/app/sessions/sess-share-e2e" {
		t.Fatalf("share pop session scope url = %q", got)
	}
	evalJS(t, ws, `document.querySelector('#viewer-share-pop [data-share-pop-md]').click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); !strings.HasPrefix(got, "[") || !strings.HasSuffix(got, "]("+ts.URL+"/app/sessions/sess-share-e2e)") {
		t.Fatalf("share pop markdown = %q", got)
	}
	evalJS(t, ws, `document.querySelector('#viewer-share-pop [data-share-scope="run"]').click()`)
	evalJS(t, ws, `(function(){
		var sel = document.querySelector("#viewer-share-pop [data-share-pop-vis]");
		sel.value = "public";
		sel.dispatchEvent(new Event("change"));
	})()`)
	waitJS(t, ws, `document.getElementById("visibility").value === "public"`)
	time.Sleep(120 * time.Millisecond)
	docCheck := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share1.ShareID+".json", "", testOwner)
	var updatedDoc contract.StepDocument
	if err := decodeJSON(t, docCheck, &updatedDoc); err != nil {
		t.Fatal(err)
	}
	if updatedDoc.Visibility != contract.VisPublic {
		t.Fatalf("expected run visibility=public after share popover change, got %q", updatedDoc.Visibility)
	}

	// 5. Same-page popstate syncs selected step without reloading.
	evalJS(t, ws, `history.pushState(null, "", "/s/`+share1.ShareID+`?step=4"); window.dispatchEvent(new PopStateEvent("popstate"));`)
	waitJS(t, ws, `window.__step.index === 3`)

	// 6. Verify /app/sessions, /app/sessions/{id}, /app/runs (cards + list), and /app/dashboard Copy URL + Share buttons.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll(".session-card .js-copy-url").length >= 1 && document.querySelectorAll(".session-runs-mini .js-share-item").length >= 2`)
	installClipboardSpy()
	evalJS(t, ws, `document.querySelector(".session-card .js-copy-url").click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); got != ts.URL+"/app/sessions/sess-share-e2e" {
		t.Fatalf("sessions page copy-url = %q", got)
	}
	evalJS(t, ws, `document.querySelector(".session-card .js-share-item").click()`)
	waitJS(t, ws, `!!document.getElementById("step23-share-pop") && !document.getElementById("step23-share-pop").hidden`)
	if got := evalJS(t, ws, `document.querySelector("#step23-share-pop [data-sp-url]").value`); got != ts.URL+"/app/sessions/sess-share-e2e" {
		t.Fatalf("sessions share pop url = %q", got)
	}
	evalJS(t, ws, `(function(){
		var sel = document.querySelector("#step23-share-pop [data-sp-vis]");
		sel.value = "team";
		sel.dispatchEvent(new Event("change"));
	})()`)
	waitJS(t, ws, `document.querySelector(".session-card .js-session-vis").value === "team"`)

	// Session detail page
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions/sess-share-e2e"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("session-copy-url-btn") && !!document.getElementById("session-share-btn") && document.querySelectorAll("li.step-card .js-share-item").length === 2`)
	installClipboardSpy()
	evalJS(t, ws, `document.getElementById("session-copy-url-btn").click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); got != ts.URL+"/app/sessions/sess-share-e2e" {
		t.Fatalf("session detail copy-url = %q", got)
	}

	// Runs page: cards layout + list layout
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card .js-copy-url").length >= 2 && document.querySelectorAll("li.step-card .js-share-item").length >= 2`)
	installClipboardSpy()
	evalJS(t, ws, `document.querySelector('li.step-card .js-copy-url[data-copy-url="/s/`+share1.ShareID+`"]').click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); got != ts.URL+"/s/"+share1.ShareID {
		t.Fatalf("runs card copy-url = %q", got)
	}

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/runs?layout=list"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("tr.step-row .js-copy-url").length >= 2 && document.querySelectorAll("tr.step-row .js-share-item").length >= 2`)

	// Dashboard page: notable sessions + notable runs
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("#notable-sessions .js-share-item").length >= 1 && document.querySelectorAll("#notable-runs .js-share-item").length >= 1`)
	installClipboardSpy()
	evalJS(t, ws, `document.querySelector("#notable-sessions .js-copy-url").click()`)
	if got := evalJS(t, ws, `window.__lastCopied`); got != ts.URL+"/app/sessions/sess-share-e2e" {
		t.Fatalf("dashboard session copy-url = %q", got)
	}
	evalJS(t, ws, `document.querySelector("#notable-runs .js-share-item").click()`)
	waitJS(t, ws, `!!document.getElementById("step23-share-pop") && !document.getElementById("step23-share-pop").hidden`)
}
