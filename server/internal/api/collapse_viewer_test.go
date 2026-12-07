package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestCollapseEventsAndSectionsInContextAndTextViews(t *testing.T) {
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

	promptMD := "# Investigation Plan\n\n## Goals\n- Inspect service health\n- Verify collapsed views"
	reqBody, _ := json.Marshal(map[string]any{
		"screen_w": 1440,
		"screen_h": 900,
		"scale":    1,
		"run_name": "Collapsible Events & Sections",
		"prompt":   promptMD,
	})
	runRes := authed(t, ts, http.MethodPost, "/runs", string(reqBody))
	var run contract.CreateRunResponse
	if err := decodeJSON(t, runRes, &run); err != nil {
		t.Fatal(err)
	}
	caller, err := srv.accounts.ResolveKey(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}

	baseTS := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	thoughtMD := "## Architecture Notes\n\nChecking primary components.\n\n### Database Layer\nConnection pool is stable.\n\n```sql\nSELECT count(*) FROM active_runs WHERE status = 'ok';\n```\n\n## Next Steps\nProceed with tool verification."

	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{
			ID:     "ev-col-thought",
			RunID:  run.RunID,
			Kind:   "thought",
			Ts:     baseTS.Add(1 * time.Second).Format(time.RFC3339),
			TsUnix: baseTS.Add(1 * time.Second).Unix(),
			Model:  "gemini-4-carbon",
			Text:   thoughtMD,
		},
		{
			ID:       "ev-col-tool-md",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(2 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(2 * time.Second).Unix(),
			ToolName: "run_diagnostics",
			Text:     "Ran full diagnostic suite across 3 regions.",
			Args:     `{"regions":["eu-west","us-east","ap-south"],"deep":true}`,
			Result:   "### Diagnostic Summary\n\nAll regions reported `0` packet loss.\n\n### Latency Breakdown\n- eu-west: 11ms\n- us-east: 19ms",
		},
		{
			ID:       "ev-col-tool-json",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(3 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(3 * time.Second).Unix(),
			ToolName: "query_metrics",
			Args:     `{"metric":"cpu_usage","window":"5m"}`,
			Result:   `{"p50":0.24,"p99":0.61,"UNIQ_COLLAPSED_TOKEN":"needle_42"}`,
		},
	}); err != nil {
		t.Fatal(err)
	}

	cmdRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/commands", `{"command":"kubectl rollout status deploy/api -n prod","shell":"zsh","exit_code":0,"duration_ms":42,"description":"Verified rollout finished cleanly","started_at":"`+baseTS.Add(4*time.Second).Format(time.RFC3339Nano)+`"}`)
	readBody(t, cmdRes)

	artUp := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: "artifact", Ts: baseTS.Add(5 * time.Second).Format(time.RFC3339),
		WindowTitle: "report.md",
		Artifact: &contract.Artifact{
			Kind: "markdown",
			Name: "report.md",
			Text: "## Final Report\n\nEverything is green.",
		},
	}, true)
	putPNG(t, artUp.UploadURL, gridLabeled(t, "Artifact Preview", 300, 200))

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	annReq, err := http.NewRequest(http.MethodPut, ts.URL+"/s/"+share.ShareID+"/commands/1/annotations", strings.NewReader(`{"seq":1,"strokes":[],"comment":"Verified rollout finished cleanly","notes":[{"id":"p1","text":"Check namespace","selected_text":"-n prod","field":"command","x":0.5,"y":0.5}]}`))
	if err != nil {
		t.Fatal(err)
	}
	annReq.Header.Set("Content-Type", "application/json")
	annReq.Header.Set("If-Match", "0")
	annReq.AddCookie(stepCookie(testOwner))
	annRes, err := http.DefaultClient.Do(annReq)
	if err != nil {
		t.Fatal(err)
	}
	readBody(t, annRes)
	if annRes.StatusCode != http.StatusOK {
		t.Fatalf("put command annotations status = %d", annRes.StatusCode)
	}

	port, ws, logBuf := launchChrome(t, devToolsLoopbackArgs()...)
	setChromeWindow(t, port, ws, 1360, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && window.__step.view === "context" && document.querySelectorAll("#contextlist .ctx-card").length === 3)`)
	evalJS(t, ws, `document.querySelector('#contextkinds [data-kind-filter="all"]').click()`)
	waitJS(t, ws, `document.querySelectorAll("#contextlist .ctx-card").length === 5`)

	// 1. Test collapsing and expanding individual sections within events in Context view:
	//    - Markdown headings & fenced code blocks inside thought card (index 0)
	//    - text, args, and markdown result sections inside multi-section tool card (index 1)
	//    - command and notes sections inside command card with agent note (index 3)
	//    - preview and content sections inside artifact card (index 4)
	secCheckJSON := evalJS(t, ws, `(function(){
		// Card 0: thought with H2 ("Architecture Notes" containing H3 "Database Layer" + SQL codeblock) and H2 ("Next Steps")
		var c0 = document.querySelector('#contextlist .ctx-card[data-index="0"]');
		var c0Code = c0.querySelector('.md-codeblock.ctx-sec');
		var c0CodeBtn = c0Code.querySelector('.ctx-code-collapse-btn');
		var c0CodePre = c0Code.querySelector('pre');
		c0CodeBtn.click();
		var codeCollapsed = c0Code.classList.contains('is-collapsed') && c0CodePre.hidden && c0CodeBtn.getAttribute('aria-expanded') === 'false';

		var h2s = c0.querySelectorAll('h2.ctx-collapsible-heading');
		var firstH2Btn = h2s[0].querySelector('.ctx-heading-toggle');
		firstH2Btn.click();
		var h2Body = c0.querySelector('[data-sec-body-for="' + h2s[0].getAttribute('data-sec-key') + '"]');
		var secondH2Body = c0.querySelector('[data-sec-body-for="' + h2s[1].getAttribute('data-sec-key') + '"]');
		var h2CollapsedIsolated = h2Body.hidden && !secondH2Body.hidden;

		// Card 1: multi-section tool_result (text + args + result)
		var c1 = document.querySelector('#contextlist .ctx-card[data-index="1"]');
		var secText = c1.querySelector('.ctx-sec[data-ctx-sec="text"]');
		var secArgs = c1.querySelector('.ctx-sec[data-ctx-sec="args"]');
		var secRes = c1.querySelector('.ctx-sec[data-ctx-sec="result"]');
		secArgs.querySelector('.ctx-code-collapse-btn').click();
		var argsCollapsedOnly = secArgs.classList.contains('is-collapsed') &&
			secArgs.querySelector('pre').hidden &&
			!secText.querySelector('.ctx-sec-body').hidden &&
			!secRes.querySelector('.ctx-sec-body').hidden &&
			secArgs.querySelector('.ctx-sec-preview').textContent.indexOf('eu-west') >= 0;

		secRes.querySelector('.ctx-sec-toggle').click();
		var resCollapsedToo = secRes.classList.contains('is-collapsed') &&
			secRes.querySelector('.ctx-sec-body').hidden &&
			!secText.querySelector('.ctx-sec-body').hidden;

		// Card 3: command with agent note -> command section + notes section
		var c3 = document.querySelector('#contextlist .ctx-card[data-index="3"]');
		var secCmd = c3.querySelector('.ctx-sec[data-ctx-sec="command"]');
		var secNotes = c3.querySelector('.ctx-sec[data-ctx-sec="notes"]');
		secNotes.querySelector('.ctx-sec-toggle').click();
		var notesCollapsedOnly = secNotes.querySelector('.ctx-sec-body').hidden && !secCmd.querySelector('.ctx-sec-body').hidden;

		// Card 4: artifact with media preview + markdown content
		var c4 = document.querySelector('#contextlist .ctx-card[data-index="4"]');
		var secMedia = c4.querySelector('.ctx-sec[data-ctx-sec="media"]');
		var secContent = c4.querySelector('.ctx-sec[data-ctx-sec="content"]');
		secMedia.querySelector('.ctx-sec-toggle').click();
		var mediaCollapsedOnly = secMedia.querySelector('.ctx-sec-body').hidden && !secContent.querySelector('.ctx-sec-body').hidden;

		return JSON.stringify({
			codeCollapsed: codeCollapsed,
			h2CollapsedIsolated: h2CollapsedIsolated,
			argsCollapsedOnly: argsCollapsedOnly,
			resCollapsedToo: resCollapsedToo,
			notesCollapsedOnly: notesCollapsedOnly,
			mediaCollapsedOnly: mediaCollapsedOnly
		});
	})()`)
	var secCheck struct {
		CodeCollapsed       bool `json:"codeCollapsed"`
		H2CollapsedIsolated bool `json:"h2CollapsedIsolated"`
		ArgsCollapsedOnly   bool `json:"argsCollapsedOnly"`
		ResCollapsedToo     bool `json:"resCollapsedToo"`
		NotesCollapsedOnly  bool `json:"notesCollapsedOnly"`
		MediaCollapsedOnly  bool `json:"mediaCollapsedOnly"`
	}
	if err := json.Unmarshal([]byte(secCheckJSON), &secCheck); err != nil {
		t.Fatal(err)
	}
	if !secCheck.CodeCollapsed || !secCheck.H2CollapsedIsolated || !secCheck.ArgsCollapsedOnly ||
		!secCheck.ResCollapsedToo || !secCheck.NotesCollapsedOnly || !secCheck.MediaCollapsedOnly {
		t.Fatalf("section collapsing in Context view failed: %+v", secCheck)
	}

	// 2. Test collapsing individual events and Collapse all / Expand all in Context view,
	//    ensuring collapsing an event does NOT hijack the active moment index, while clicking
	//    the collapsed card still seeks the player without un-collapsing it.
	ctxEventJSON := evalJS(t, ws, `(function(){
		window.__step.show(0);
		var beforeIdx = window.__step.index;
		var c2 = document.querySelector('#contextlist .ctx-card[data-index="2"]');
		var c2Btn = c2.querySelector('.ctx-collapse-btn');
		c2Btn.click();
		var idxUnchangedOnToggle = window.__step.index === beforeIdx;
		var c2Collapsed = c2.classList.contains('is-collapsed') &&
			c2.querySelector('.ctx-body').hidden &&
			c2Btn.getAttribute('aria-expanded') === 'false' &&
			!c2.querySelector('.ctx-collapsed-preview').hidden;

		// Clicking the collapsed card seeks to moment 2 while keeping it collapsed.
		c2.click();
		var seekedWhileCollapsed = window.__step.index === 2 && c2.classList.contains('is-collapsed') && c2.querySelector('.ctx-body').hidden;

		// Collapse all -> all 5 cards collapsed, button says "Expand all".
		var allBtn = document.getElementById('ctx-collapse-all');
		allBtn.click();
		var collapsedCards = document.querySelectorAll('#contextlist .ctx-card.is-collapsed').length;
		var expandAllLabel = allBtn.textContent;

		// Expand all -> 0 cards collapsed, while previously collapsed inner sections remain preserved!
		allBtn.click();
		var afterExpandCards = document.querySelectorAll('#contextlist .ctx-card.is-collapsed').length;
		var collapseAllLabel = allBtn.textContent;
		var innerSecPersisted = document.querySelector('#contextlist .ctx-card[data-index="1"] .ctx-sec[data-ctx-sec="args"]').classList.contains('is-collapsed');

		// Collapse card 2 again for cross-view & search verification.
		document.querySelector('#contextlist .ctx-card[data-index="2"] .ctx-collapse-btn').click();

		return JSON.stringify({
			idxUnchangedOnToggle: idxUnchangedOnToggle,
			c2Collapsed: c2Collapsed,
			seekedWhileCollapsed: seekedWhileCollapsed,
			collapsedCards: collapsedCards,
			expandAllLabel: expandAllLabel,
			afterExpandCards: afterExpandCards,
			collapseAllLabel: collapseAllLabel,
			innerSecPersisted: innerSecPersisted
		});
	})()`)
	var ctxEv struct {
		IdxUnchangedOnToggle bool   `json:"idxUnchangedOnToggle"`
		C2Collapsed          bool   `json:"c2Collapsed"`
		SeekedWhileCollapsed bool   `json:"seekedWhileCollapsed"`
		CollapsedCards       int    `json:"collapsedCards"`
		ExpandAllLabel       string `json:"expandAllLabel"`
		AfterExpandCards     int    `json:"afterExpandCards"`
		CollapseAllLabel     string `json:"collapseAllLabel"`
		InnerSecPersisted    bool   `json:"innerSecPersisted"`
	}
	if err := json.Unmarshal([]byte(ctxEventJSON), &ctxEv); err != nil {
		t.Fatal(err)
	}
	if !ctxEv.IdxUnchangedOnToggle || !ctxEv.C2Collapsed || !ctxEv.SeekedWhileCollapsed ||
		ctxEv.CollapsedCards != 5 || ctxEv.ExpandAllLabel != "Expand all" ||
		ctxEv.AfterExpandCards != 0 || ctxEv.CollapseAllLabel != "Collapse all" || !ctxEv.InnerSecPersisted {
		t.Fatalf("event collapsing in Context view failed: %+v", ctxEv)
	}
	evalJS(t, ws, `document.getElementById("contextview").scrollIntoView({block:"start"})`)
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		time.Sleep(200 * time.Millisecond)
		saveVerifyShot(t, ws, filepath.Join(shotDir, "collapse-context-view.png"))
	}
	time.Sleep(1000 * time.Millisecond)

	// 3. Switch to Raw view and verify collapsing individual events, Collapse all / Expand all,
	//    and "Show in context" un-collapsing the target event in Context view.
	evalJS(t, ws, `document.getElementById("mode-text").click()`)
	waitJS(t, ws, `window.__step.view === "raw" && !document.getElementById("textview").hidden && document.querySelectorAll("#textlist .text-entry").length === 5`)

	txtEventJSON := evalJS(t, ws, `(function(){
		window.__step.show(0);
		var e1 = document.querySelector('#textlist .text-entry[data-index="1"]');
		var e1Btn = e1.querySelector('.text-collapse-btn');
		e1Btn.click();
		var idxUnchanged = window.__step.index === 0;
		var e1Collapsed = e1.classList.contains('is-collapsed') &&
			e1.querySelector('.text-entry-body').hidden &&
			e1Btn.getAttribute('aria-expanded') === 'false' &&
			!e1.querySelector('.text-collapsed-preview').hidden;

		// Collapse all in Text view
		var txtAllBtn = document.getElementById('text-collapse-all');
		txtAllBtn.click();
		var allTxtCollapsed = document.querySelectorAll('#textlist .text-entry.is-collapsed').length;
		var txtExpandLbl = txtAllBtn.textContent;

		// Expand all in Text view
		txtAllBtn.click();
		var afterTxtExpand = document.querySelectorAll('#textlist .text-entry.is-collapsed').length;

		// Collapse entry 3 in Text view so we can check state persistence across view switches
		document.querySelector('#textlist .text-entry[data-index="3"] .text-collapse-btn').click();

		// Click "Show in context" on entry 2 (which we left collapsed in Context view!)
		document.querySelector('#textlist .text-entry[data-index="2"] .text-jump').click();
		var jumpedToCtx = window.__step.view === 'context' && window.__step.index === 2;
		var c2UncollapsedByJump = !document.querySelector('#contextlist .ctx-card[data-index="2"]').classList.contains('is-collapsed');

		// Switch back to Text view and confirm entry 3 is still collapsed!
		document.getElementById('mode-text').click();
		var e3StillCollapsed = document.querySelector('#textlist .text-entry[data-index="3"]').classList.contains('is-collapsed');

		return JSON.stringify({
			idxUnchanged: idxUnchanged,
			e1Collapsed: e1Collapsed,
			allTxtCollapsed: allTxtCollapsed,
			txtExpandLbl: txtExpandLbl,
			afterTxtExpand: afterTxtExpand,
			jumpedToCtx: jumpedToCtx,
			c2UncollapsedByJump: c2UncollapsedByJump,
			e3StillCollapsed: e3StillCollapsed
		});
	})()`)
	var txtEv struct {
		IdxUnchanged        bool   `json:"idxUnchanged"`
		E1Collapsed         bool   `json:"e1Collapsed"`
		AllTxtCollapsed     int    `json:"allTxtCollapsed"`
		TxtExpandLbl        string `json:"txtExpandLbl"`
		AfterTxtExpand      int    `json:"afterTxtExpand"`
		JumpedToCtx         bool   `json:"jumpedToCtx"`
		C2UncollapsedByJump bool   `json:"c2UncollapsedByJump"`
		E3StillCollapsed    bool   `json:"e3StillCollapsed"`
	}
	if err := json.Unmarshal([]byte(txtEventJSON), &txtEv); err != nil {
		t.Fatal(err)
	}
	if !txtEv.IdxUnchanged || !txtEv.E1Collapsed || txtEv.AllTxtCollapsed != 5 ||
		txtEv.TxtExpandLbl != "Expand all" || txtEv.AfterTxtExpand != 0 ||
		!txtEv.JumpedToCtx || !txtEv.C2UncollapsedByJump || !txtEv.E3StillCollapsed {
		t.Fatalf("event collapsing in Text view failed: %+v", txtEv)
	}
	evalJS(t, ws, `document.getElementById("textview").scrollIntoView({block:"start"})`)
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		time.Sleep(200 * time.Millisecond)
		saveVerifyShot(t, ws, filepath.Join(shotDir, "collapse-text-view.png"))
	}
	time.Sleep(1000 * time.Millisecond)

	// 4. Verify search jump auto-expands a collapsed event and collapsed section in Context view.
	searchAutoExpandJSON := evalJS(t, ws, `(function(){
		document.getElementById('mode-context').click();
		var c2 = document.querySelector('#contextlist .ctx-card[data-index="2"]');
		// Collapse result section of card 2 AND collapse card 2 itself.
		c2.querySelector('.ctx-sec[data-ctx-sec="result"] .ctx-code-collapse-btn').click();
		c2.querySelector('.ctx-collapse-btn').click();
		var wasCollapsed = c2.classList.contains('is-collapsed');

		window.__step.search('UNIQ_COLLAPSED_TOKEN');
		var c2After = document.querySelector('#contextlist .ctx-card[data-index="2"]');
		var resPre = c2After.querySelector('pre[data-trace-field="result"]');
		var markEl = resPre ? resPre.querySelector('mark') : null;
		return JSON.stringify({
			wasCollapsed: wasCollapsed,
			cardExpanded: !c2After.classList.contains('is-collapsed') && !c2After.querySelector('.ctx-body').hidden,
			secExpanded: !resPre.hidden,
			hasMark: !!(markEl && markEl.textContent === 'UNIQ_COLLAPSED_TOKEN')
		});
	})()`)
	var searchAuto struct {
		WasCollapsed bool `json:"wasCollapsed"`
		CardExpanded bool `json:"cardExpanded"`
		SecExpanded  bool `json:"secExpanded"`
		HasMark      bool `json:"hasMark"`
	}
	if err := json.Unmarshal([]byte(searchAutoExpandJSON), &searchAuto); err != nil {
		t.Fatal(err)
	}
	if !searchAuto.WasCollapsed || !searchAuto.CardExpanded || !searchAuto.SecExpanded || !searchAuto.HasMark {
		t.Fatalf("search auto-expand of collapsed event/section failed: %+v", searchAuto)
	}
}
