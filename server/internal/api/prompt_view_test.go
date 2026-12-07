package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func saveShotIfRequested(t *testing.T, wsURL, name string) {
	t.Helper()
	dir := os.Getenv("STEP23_SHOT_DIR")
	if dir == "" {
		return
	}
	raw := cdpResult(t, wsURL, "Page.captureScreenshot", map[string]any{"format": "png"})
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		t.Fatalf("screenshot %s: %s", name, raw)
	}
	buf, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunViewPromptUnderGraphUI(t *testing.T) {
	t.Parallel()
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
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	t0 := time.Now().Add(-3 * time.Minute).UTC()
	png := gridLabeled(t, "Run Viewer Stage", 200, 160)

	// 1. Multi-run session with graph: long markdown prompt, short prompt, subagent task, and promptless background task.
	longPrompt := "In the run view, make the prompt look nice under the graph and clean up redundant session action pills.\n\n### Requirements\n- Give the prompt a clean, well-structured block under the session runs graph with clear visual hierarchy.\n- Preserve Markdown rendering (`code`, **bold**, lists), search highlighting, text-selection commenting, and expand/collapse for long prompts.\n- Remove the duplicate `Copy session URL` and `Share session` pills from `#sessioncontext` because the top-right controls already cover sharing.\n\nMake sure the stage player remains comfortably visible on a 1280×800 viewport."
	var r1 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"session_id": "sess-prompt-ui",
		"conversation_id": "conv-prompt-ui",
		"session_title": "Polish run view prompt",
		"git_repo": "23Step/23Step.com",
		"git_branch": "main",
		"harness": "antigravity",
		"model": "gemini-4-neon",
		"hostname": "konrad-mbp.local",
		"prompt": %q
	}`, longPrompt)), &r1); err != nil {
		t.Fatal(err)
	}
	up1 := postFrame(t, ts, r1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 200, Y: 160, App: "Chrome", WindowTitle: "Run View", URL: "http://127.0.0.1/s/demo",
	}, false)
	putPNG(t, up1.UploadURL, png)
	authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	var r2 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"session_id": "sess-prompt-ui",
		"previous_step_id": %q,
		"git_repo": "23Step/23Step.com",
		"git_branch": "main",
		"harness": "antigravity",
		"model": "gemini-4-neon",
		"hostname": "konrad-mbp.local",
		"prompt": "In the run view, make the prompt look nice under the graph. Also remove the Copy session url and Share session pills on this page."
	}`, r1.RunID)), &r2); err != nil {
		t.Fatal(err)
	}
	up2 := postFrame(t, ts, r2.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Add(30 * time.Second).Format(time.RFC3339Nano),
		X: 240, Y: 190, App: "Chrome", WindowTitle: "Run View 2", URL: "http://127.0.0.1/s/demo2",
	}, false)
	putPNG(t, up2.UploadURL, png)
	authed(t, ts, http.MethodPost, "/runs/"+r2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	var rSub contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"session_id": "sess-prompt-ui",
		"previous_step_id": %q,
		"is_background": true,
		"background_kind": "subagent",
		"agent_name": "ui-reviewer",
		"agent_role": "Design QA",
		"prompt": "Audit visual spacing, contrast, and responsive wrapping in the run view prompt card."
	}`, r1.RunID)), &rSub); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+rSub.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	var rNoPrompt contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"session_id": "sess-prompt-ui",
		"previous_step_id": %q,
		"is_background": true
	}`, r2.RunID)), &rNoPrompt); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+rNoPrompt.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Single-run session (no graph)
	var rSingle contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"session_id": "sess-single-run",
		"session_title": "Single run check",
		"git_repo": "23Step/23Step.com",
		"git_branch": "main",
		"prompt": "Fix the button spacing in the header toolbar and verify mobile breakpoints."
	}`), &rSingle); err != nil {
		t.Fatal(err)
	}
	upS := postFrame(t, ts, rSingle.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano),
		X: 160, Y: 140, App: "Chrome", WindowTitle: "Single Run", URL: "http://127.0.0.1/s/single",
	}, false)
	putPNG(t, upS.UploadURL, png)
	authed(t, ts, http.MethodPost, "/runs/"+rSingle.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	var s1, s2, sSub, sNoPrompt, sSingle contract.ShareResponse
	for _, pair := range []struct {
		runID string
		out   *contract.ShareResponse
	}{
		{r1.RunID, &s1},
		{r2.RunID, &s2},
		{rSub.RunID, &sSub},
		{rNoPrompt.RunID, &sNoPrompt},
		{rSingle.RunID, &sSingle},
	} {
		if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+pair.runID+"/share", `{}`), pair.out); err != nil {
			t.Fatal(err)
		}
	}

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1280, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	openPage := func(urlPath string) {
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + urlPath})
		time.Sleep(250 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!window.__step && !!document.getElementById("promptcard") && !document.getElementById("promptcard").hidden`)
		time.Sleep(120 * time.Millisecond)
	}

	inspectPrompt := func() string {
		return evalJS(t, ws, `(function(){
			var card = document.getElementById("promptcard");
			var graph = document.getElementById("sessiongraphwrap");
			var box = document.getElementById("promptbox");
			var head = box ? box.querySelector(".prompt-box-head") : null;
			var lbl = document.getElementById("promptboxlabel");
			var pt = document.getElementById("prompttext");
			var tog = document.getElementById("prompttoggle");
			var ctx = document.getElementById("sessioncontext");
			var gr = graph && !graph.hidden ? graph.getBoundingClientRect() : null;
			var br = box && !box.hidden ? box.getBoundingClientRect() : null;
			var ptCS = pt ? getComputedStyle(pt) : null;
			var headCS = head ? getComputedStyle(head) : null;
			return JSON.stringify({
				hasGraph: card.classList.contains("has-graph"),
				isSubagent: card.classList.contains("is-subagent"),
				isClamped: card.classList.contains("is-clamped"),
				isOpen: card.classList.contains("open"),
				boxHidden: box.hidden,
				ptHidden: pt.hidden,
				headDisplay: headCS ? headCS.display : "",
				boxLabel: lbl ? lbl.textContent : "",
				toggleHidden: tog.hidden,
				toggleText: tog.textContent,
				toggleExpanded: tog.getAttribute("aria-expanded") || "",
				ptMask: ptCS ? (ptCS.maskImage || ptCS.webkitMaskImage || "") : "",
				boxHeight: br ? Math.round(br.height) : 0,
				belowGraph: !!(gr && br && br.top >= gr.bottom - 1),
				sessionCopyPill: !!(ctx && ctx.querySelector('[data-copy-session-url], .copy-url-btn')),
				sessionSharePill: !!(ctx && ctx.querySelector('[data-share-session-btn], .share-url-btn')),
				ctxText: ctx ? ctx.textContent : ""
			});
		})()`)
	}

	type promptState struct {
		HasGraph         bool   `json:"hasGraph"`
		IsSubagent       bool   `json:"isSubagent"`
		IsClamped        bool   `json:"isClamped"`
		IsOpen           bool   `json:"isOpen"`
		BoxHidden        bool   `json:"boxHidden"`
		PtHidden         bool   `json:"ptHidden"`
		HeadDisplay      string `json:"headDisplay"`
		BoxLabel         string `json:"boxLabel"`
		ToggleHidden     bool   `json:"toggleHidden"`
		ToggleText       string `json:"toggleText"`
		ToggleExpanded   string `json:"toggleExpanded"`
		PtMask           string `json:"ptMask"`
		BoxHeight        int    `json:"boxHeight"`
		BelowGraph       bool   `json:"belowGraph"`
		SessionCopyPill  bool   `json:"sessionCopyPill"`
		SessionSharePill bool   `json:"sessionSharePill"`
		CtxText          string `json:"ctxText"`
	}
	parseState := func(raw string) promptState {
		var s promptState
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// 1. Short prompt under session graph
	openPage("/s/" + s2.ShareID)
	saveShotIfRequested(t, ws, "graph_short_prompt.png")
	stShort := parseState(inspectPrompt())
	if !stShort.HasGraph || stShort.BoxHidden || stShort.PtHidden || !stShort.BelowGraph ||
		stShort.HeadDisplay != "flex" || stShort.BoxLabel != "Prompt" ||
		stShort.IsClamped || !stShort.ToggleHidden ||
		stShort.SessionCopyPill || stShort.SessionSharePill ||
		strings.Contains(stShort.CtxText, "Copy session URL") || strings.Contains(stShort.CtxText, "Share session") {
		t.Fatalf("unexpected short prompt under graph state: %+v", stShort)
	}

	// 2. Long markdown prompt under session graph: clamped with smooth fade, expands and collapses cleanly
	openPage("/s/" + s1.ShareID)
	saveShotIfRequested(t, ws, "graph_long_prompt_collapsed.png")
	stCollapsed := parseState(inspectPrompt())
	if !stCollapsed.HasGraph || !stCollapsed.BelowGraph || !stCollapsed.IsClamped || stCollapsed.IsOpen ||
		stCollapsed.ToggleHidden || stCollapsed.ToggleText != "Show the full prompt" || stCollapsed.ToggleExpanded != "false" ||
		!strings.Contains(stCollapsed.PtMask, "linear-gradient") {
		t.Fatalf("unexpected collapsed long prompt state: %+v", stCollapsed)
	}

	evalJS(t, ws, `document.getElementById("prompttoggle").click(); "ok"`)
	time.Sleep(120 * time.Millisecond)
	saveShotIfRequested(t, ws, "graph_long_prompt_expanded.png")
	stExpanded := parseState(inspectPrompt())
	if !stExpanded.IsOpen || stExpanded.ToggleText != "Show less" || stExpanded.ToggleExpanded != "true" ||
		stExpanded.PtMask != "none" || stExpanded.BoxHeight <= stCollapsed.BoxHeight+20 {
		t.Fatalf("unexpected expanded long prompt state: collapsed=%+v expanded=%+v", stCollapsed, stExpanded)
	}

	// 3. Subagent task under session graph
	openPage("/s/" + sSub.ShareID)
	saveShotIfRequested(t, ws, "graph_subagent_prompt.png")
	stSub := parseState(inspectPrompt())
	if !stSub.HasGraph || !stSub.IsSubagent || !stSub.BelowGraph || stSub.BoxLabel != "Subagent prompt" {
		t.Fatalf("unexpected subagent prompt state: %+v", stSub)
	}

	// 4. Promptless background run hides #promptbox and #prompttext
	openPage("/s/" + sNoPrompt.ShareID)
	stEmpty := parseState(inspectPrompt())
	if !stEmpty.HasGraph || !stEmpty.BoxHidden || !stEmpty.PtHidden {
		t.Fatalf("expected promptless run to hide #promptbox and #prompttext, got %+v", stEmpty)
	}

	// 5. Single-run view (no graph): styled box without redundant eyebrow or session pills
	openPage("/s/" + sSingle.ShareID)
	saveShotIfRequested(t, ws, "single_run_prompt.png")
	stSingle := parseState(inspectPrompt())
	if stSingle.HasGraph || stSingle.BoxHidden || stSingle.HeadDisplay != "none" ||
		stSingle.SessionCopyPill || stSingle.SessionSharePill {
		t.Fatalf("unexpected single-run prompt state: %+v", stSingle)
	}
}
