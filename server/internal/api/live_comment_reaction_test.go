package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestLiveRunningAgentCommentReactionCues(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     dir,
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.EnsureUserOrg(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "pro", "active", "", ""); err != nil {
		t.Fatal(err)
	}

	ownerKey, _, err := srv.accounts.CreateKey(ctx, owner, "owner-key", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	authedOwner := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+ownerKey)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Seed one running step and one finalized step to verify /app/steps list cues.
	runningResp := authedOwner(http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Live checkout fix","prompt":"Fix the checkout button alignment and run tests."}`)
	var runningRun contract.CreateRunResponse
	if err := decodeJSON(t, runningResp, &runningRun); err != nil {
		t.Fatal(err)
	}
	upRes := authedOwner(http.MethodPost, "/runs/"+runningRun.RunID+"/frames", `{"seq":1,"trigger":"click","ts":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","x":160,"y":120,"window_title":"Checkout","app":"Chrome","url":"http://127.0.0.1:3000/checkout"}`)
	var up struct {
		UploadURL string `json:"upload_url"`
	}
	if err := decodeJSON(t, upRes, &up); err != nil {
		t.Fatal(err)
	}
	putPNG(t, up.UploadURL, gridLabeled(t, "Checkout", 160, 120))

	exitCode := 0
	dur := 85
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: runningRun.RunID, Command: "npm test -- checkout", Cwd: "/app", Shell: "zsh",
		ExitCode: &exitCode, StartedAt: time.Now().Add(200 * time.Millisecond).UTC().Format(time.RFC3339Nano), DurationMS: &dur,
	}); err != nil {
		t.Fatal(err)
	}

	shareRes := authedOwner(http.MethodPost, "/runs/"+runningRun.RunID+"/share", `{}`)
	var runningShare contract.ShareResponse
	if err := decodeJSON(t, shareRes, &runningShare); err != nil {
		t.Fatal(err)
	}
	pubRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+runningShare.ShareID, `{"visibility":"public"}`, testOwner)
	pubRes.Body.Close()
	if pubRes.StatusCode != http.StatusOK {
		t.Fatalf("publish running share %d", pubRes.StatusCode)
	}
	if _, err := srv.accounts.EnsureUserOrg(ctx, "outsider@example.com"); err != nil {
		t.Fatal(err)
	}

	doneRunID, _ := seedStep(t, ts)
	doneFin := authed(t, ts, http.MethodPost, "/runs/"+doneRunID+"/finalize", `{}`)
	if doneFin.StatusCode != http.StatusOK {
		t.Fatalf("finalize doneRun %d", doneFin.StatusCode)
	}
	doneFin.Body.Close()

	// 1. Check /app/steps HTML: running step shows the live-reaction chip, finalized step does not.
	stepsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	stepsHTML := readBody(t, stepsRes)
	if stepsRes.StatusCode != http.StatusOK {
		t.Fatalf("steps status %d", stepsRes.StatusCode)
	}
	if got := strings.Count(stepsHTML, "data-live-react-chip"); got != 1 {
		t.Fatalf("expected exactly 1 live-react chip on /app/steps (for the running step), got %d", got)
	}
	if !strings.Contains(stepsHTML, "Comments cause agent to react") {
		t.Fatalf("expected /app/steps running card to explain that comments cause the agent to react")
	}

	// 2. Verify a read-only outsider viewer on the running public step does NOT see write-only live-reaction prompts.
	t.Run("ReadOnlyOutsider", func(t *testing.T) {
		roPort, roWS, roLog := launchChrome(t, "--force-device-scale-factor=1")
		setChromeWindow(t, roPort, roWS, 1280, 800)
		cdpCall(t, roWS, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie("outsider@example.com").Value, "url": ts.URL,
		})
		cdpCall(t, roWS, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + runningShare.ShareID})
		time.Sleep(400 * time.Millisecond)
		roWS = waitPage(t, roPort, roLog)
		waitJS(t, roWS, `!!window.__step`)
		roCheck := evalJS(t, roWS, `JSON.stringify({
			bannerHidden: document.getElementById("live-react-banner").hidden,
			toolsHidden: document.querySelector(".tools").hidden,
			bodyLive: document.body.classList.contains("is-live-commentable")
		})`)
		if roCheck != `{"bannerHidden":true,"toolsHidden":true,"bodyLive":false}` {
			t.Fatalf("expected read-only viewer to hide live comment prompts, got %s", roCheck)
		}
		time.Sleep(1 * time.Second)
	})

	// 3. Open /s/{shareID} in Chrome as owner while the step is running.
	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1360, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + runningShare.ShareID})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step && !document.getElementById("live-react-banner").hidden && document.getElementById("play") && !document.getElementById("play").disabled`)

	// Verify BEFORE-commenting cues on the running step.
	beforeJSON := evalJS(t, ws, `JSON.stringify((function () {
		function vis(id) {
			var el = document.getElementById(id);
			return !!(el && !el.hidden && getComputedStyle(el).display !== "none");
		}
		return {
			bodyClass: document.body.classList.contains("is-live-commentable"),
			bannerVis: vis("live-react-banner"),
			bannerText: (document.getElementById("live-react-banner") || {}).innerText || "",
			toolsHintVis: vis("tools-live-hint"),
			agentNoteCollapsed: !(document.getElementById("agent-note-card") || {}).open,
			agentNoteReadOnly: !document.querySelector("#agent-note-card textarea, #agent-note-card input"),
			threadHeadVis: vis("thread-head-live"),
			threadLiveVis: vis("thread-live-note"),
			threadPlaceholder: (document.getElementById("threadtext") || {}).placeholder || "",
			threadBtn: (document.getElementById("threadadd") || {}).textContent || "",
			threadEmpty: (document.querySelector("#thread li.empty-row") || {}).textContent || "",
			pinsEmpty: (document.querySelector("#pinlist li.empty-row") || {}).textContent || ""
		};
	})())`)
	var before struct {
		BodyClass          bool   `json:"bodyClass"`
		BannerVis          bool   `json:"bannerVis"`
		BannerText         string `json:"bannerText"`
		ToolsHintVis       bool   `json:"toolsHintVis"`
		AgentNoteCollapsed bool   `json:"agentNoteCollapsed"`
		AgentNoteReadOnly  bool   `json:"agentNoteReadOnly"`
		ThreadHeadVis      bool   `json:"threadHeadVis"`
		ThreadLiveVis      bool   `json:"threadLiveVis"`
		ThreadPlaceholder  string `json:"threadPlaceholder"`
		ThreadBtn          string `json:"threadBtn"`
		ThreadEmpty        string `json:"threadEmpty"`
		PinsEmpty          string `json:"pinsEmpty"`
	}
	if err := json.Unmarshal([]byte(beforeJSON), &before); err != nil {
		t.Fatalf("unmarshal before state: %v (%s)", err, beforeJSON)
	}
	if !before.BodyClass || !before.BannerVis || !before.ToolsHintVis || !before.AgentNoteCollapsed || !before.AgentNoteReadOnly || !before.ThreadHeadVis || !before.ThreadLiveVis {
		t.Fatalf("expected all live before-comment cues visible on running step, got %+v", before)
	}
	if !strings.Contains(strings.ToLower(before.BannerText), "react") {
		t.Fatalf("expected live banner to mention agent reaction, got %q", before.BannerText)
	}
	if !strings.Contains(before.ThreadPlaceholder, "react") {
		t.Fatalf("expected live thread placeholder to mention agent reaction, got %q", before.ThreadPlaceholder)
	}
	if before.ThreadBtn != "Comment & notify agent" {
		t.Fatalf("expected live thread button text, got %q", before.ThreadBtn)
	}
	if !strings.Contains(before.ThreadEmpty, "react") || !strings.Contains(before.PinsEmpty, "react") {
		t.Fatalf("expected empty states to mention agent reaction, got thread=%q pins=%q", before.ThreadEmpty, before.PinsEmpty)
	}

	// Verify WHILE-adding-a-comment cues:
	// (a) Stage screenshot pin composer (#composer) + submitting via #composer-save.
	evalJS(t, ws, `(function () {
		window.__step.show(0);
		document.querySelector('[data-tool="pin"]').click();
		var ink = document.getElementById("ink");
		var r = ink.getBoundingClientRect();
		ink.dispatchEvent(new PointerEvent("pointerdown", {
			bubbles: true, clientX: r.left + r.width * 0.4, clientY: r.top + r.height * 0.45,
			pointerId: 1, buttons: 1, pointerType: "mouse"
		}));
	})()`)
	waitJS(t, ws, `!document.getElementById("composer").hidden && !document.getElementById("composer-live-note").hidden`)
	compCheck := evalJS(t, ws, `JSON.stringify({
		note: document.getElementById("composer-live-note").innerText,
		placeholder: document.getElementById("composer-text").placeholder,
		saveBtn: document.getElementById("composer-save").textContent
	})`)
	if !strings.Contains(compCheck, "Running agent will react") || !strings.Contains(compCheck, "Comment & notify agent") {
		t.Fatalf("expected stage composer live cues, got %s", compCheck)
	}
	evalJS(t, ws, `(function () {
		document.getElementById("composer-text").value = "Shift button 8px left";
		document.getElementById("composer-save").click();
	})()`)
	waitJS(t, ws, `document.getElementById("composer").hidden && window.__step.pins.length === 1`)

	// (b) Inline screenshot pin popover (.inline-pin-pop) in Text view.
	evalJS(t, ws, `(function () {
		document.getElementById("mode-text").click();
		document.querySelector('[data-tool="pin"]').click();
		var shot = document.querySelector("#textlist .entry-shot-wrap");
		var r = shot.getBoundingClientRect();
		shot.dispatchEvent(new PointerEvent("pointerdown", {
			bubbles: true, clientX: r.left + r.width * 0.5, clientY: r.top + r.height * 0.5,
			pointerId: 2, buttons: 1, pointerType: "mouse"
		}));
	})()`)
	waitJS(t, ws, `!!document.querySelector(".inline-pin-pop") && !document.querySelector(".inline-pin-pop .composer-live-note").hidden`)
	inlineCheck := evalJS(t, ws, `JSON.stringify({
		note: document.querySelector(".inline-pin-pop .composer-live-note").innerText,
		saveBtn: document.querySelector(".inline-pin-pop [data-inline-pin-save]").textContent
	})`)
	if !strings.Contains(inlineCheck, "Running agent will react") || !strings.Contains(inlineCheck, "Pin & notify agent") {
		t.Fatalf("expected inline pin popover live cues, got %s", inlineCheck)
	}
	evalJS(t, ws, `document.querySelector('[data-tool="select"]').click()`)

	// (c) Text selection trigger (before opening form) AND text selection form (while adding comment).
	evalJS(t, ws, `(function () {
		var p = document.getElementById("prompttext");
		var walker = document.createTreeWalker(p, NodeFilter.SHOW_TEXT);
		var tn = walker.nextNode();
		var rng = document.createRange();
		rng.setStart(tn, 0);
		rng.setEnd(tn, 16);
		var sel = window.getSelection();
		sel.removeAllRanges();
		sel.addRange(rng);
		document.dispatchEvent(new MouseEvent("mouseup", {bubbles: true}));
	})()`)
	waitJS(t, ws, `!document.getElementById("text-sel-pop").hidden && !document.getElementById("text-sel-trigger").hidden`)
	trigText := evalJS(t, ws, `document.getElementById("text-sel-trigger").textContent`)
	if !strings.Contains(trigText, "agent will react") {
		t.Fatalf("expected text-selection trigger to mention agent reaction before opening form, got %q", trigText)
	}
	evalJS(t, ws, `document.getElementById("text-sel-trigger").click()`)
	waitJS(t, ws, `!document.getElementById("text-sel-form").hidden && !document.getElementById("text-sel-live-note").hidden`)
	selFormCheck := evalJS(t, ws, `JSON.stringify({
		note: document.getElementById("text-sel-live-note").innerText,
		placeholder: document.getElementById("text-sel-input").placeholder,
		saveBtn: document.getElementById("text-sel-save").textContent
	})`)
	if !strings.Contains(selFormCheck, "Running agent will react") || !strings.Contains(selFormCheck, "Comment & notify agent") {
		t.Fatalf("expected text-sel form live cues, got %s", selFormCheck)
	}
	evalJS(t, ws, `document.getElementById("text-sel-cancel").click()`)

	// 4. Finalize the running step and verify the open viewer live-transitions back to post-run state!
	finRes := authedOwner(http.MethodPost, "/runs/"+runningRun.RunID+"/finalize", `{}`)
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize %d: %s", finRes.StatusCode, readBody(t, finRes))
	}
	finRes.Body.Close()

	waitJS(t, ws, `document.getElementById("live-react-banner").hidden && !document.body.classList.contains("is-live-commentable") && document.getElementById("threadadd").textContent === "Add comment"`)
	afterJSON := evalJS(t, ws, `JSON.stringify({
		toolsHintHidden: document.getElementById("tools-live-hint").hidden,
		threadLiveHidden: document.getElementById("thread-live-note").hidden,
		selTrigger: document.getElementById("text-sel-trigger").textContent,
		compPlaceholder: document.getElementById("composer-text").placeholder
	})`)
	if !strings.Contains(afterJSON, `"toolsHintHidden":true`) ||
		!strings.Contains(afterJSON, `"threadLiveHidden":true`) ||
		!strings.Contains(afterJSON, `"+ Comment on selection"`) {
		t.Fatalf("expected live cues to clear after step finalized, got %s", afterJSON)
	}

	// Keep page open ~1s per repository guidelines so any attached frame capture settles cleanly.
	time.Sleep(1 * time.Second)
}
