package api

import (
	"context"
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
	"github.com/23Step/23step/server/internal/tenant"
)

func TestMainWindowAndContextMarkdownWithRawTextViewInChrome(t *testing.T) {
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

	promptMD := "# Audit Checklist\n\nVerify **rate_limit_handler** and `step_html.go`:\n- [x] Raw text in Text view\n- [ ] Markdown in Context view"
	reqBody, _ := json.Marshal(map[string]any{
		"screen_w": 1440,
		"screen_h": 900,
		"scale":    1,
		"run_name": "Markdown & Pin Verification",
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

	baseTS := time.Date(2026, 11, 21, 1, 0, 0, 0, time.UTC)
	richResponseMD := "## Verification Summary\n\n" +
		"> [!NOTE]\n" +
		"> Checked `snake_case_token` with **bold**, *italic*, ~~old~~, and [Docs](https://23step.com/docs) plus [Bad](javascript:alert(1)) and <script>window.__xss=1</script>.\n\n" +
		"| Surface | Format |\n" +
		"| :--- | ---: |\n" +
		"| Main window | **Markdown** |\n" +
		"| Text view | `Raw text` |\n\n" +
		"```go\n" +
		"func check() bool { return true }\n" +
		"```"

	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{
			ID:     "ev-md-resp",
			RunID:  run.RunID,
			Kind:   "assistant_response",
			Ts:     baseTS.Add(2 * time.Second).Format(time.RFC3339),
			TsUnix: baseTS.Add(2 * time.Second).Unix(),
			Model:  "gemini-4-carbon",
			Text:   richResponseMD,
		},
		{
			ID:       "ev-md-tool",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(4 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(4 * time.Second).Unix(),
			ToolName: "inspect_config",
			Args:     `{"file_glob":"*_test.go","strict_mode":true,"retries":2}`,
			Result:   "### Tool Output\n\nAll **3 suites** passed.",
		},
		{
			ID:       "ev-json-res",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(5 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(5 * time.Second).Unix(),
			ToolName: "fetch_status",
			Args:     `{"endpoint":"/v1/health","verbose":false}`,
			Result:   `{"status":"healthy","latency_ms":14,"checks":{"db":true,"cache":null}}`,
		},
	}); err != nil {
		t.Fatal(err)
	}

	cmdRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/commands", `{"command":"curl -s --fail 'http://127.0.0.1:8080/health' -d '{\"ping\":true}'","shell":"zsh","exit_code":0,"duration_ms":18,"started_at":"`+baseTS.Add(5500*time.Millisecond).Format(time.RFC3339Nano)+`"}`)
	readBody(t, cmdRes)

	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(6 * time.Second).Format(time.RFC3339),
		X: 420, Y: 260, WindowTitle: "Step Viewer", App: "Chrome",
	}, false)
	putPNG(t, up.UploadURL, gridLabeled(t, "Frame 1", 420, 260))

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	port, ws, logBuf := launchChrome(t, devToolsLoopbackArgs()...)
	setChromeWindow(t, port, ws, 1360, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && document.getElementById("contextlist") && document.getElementById("textlist") && document.getElementById("tracecard"))`)

	// 0. Context view is the default and the leftmost button in #modeseg, and the raw mode is labeled "Raw view".
	defaultCheckJSON := evalJS(t, ws, `(function(){
		var btns = Array.prototype.slice.call(document.querySelectorAll('#modeseg button'));
		var ids = btns.map(function(b){ return b.id; }).join(',');
		var labels = btns.map(function(b){ return b.textContent.trim(); }).join(',');
		var r0 = btns[0].getBoundingClientRect(), r1 = btns[1].getBoundingClientRect(), r2 = btns[2].getBoundingClientRect();
		return JSON.stringify({
			view: window.__step.view,
			ids: ids,
			labels: labels,
			rawTitle: document.querySelector('#textview .film-title').textContent.trim(),
			rawAria: document.getElementById('textview').getAttribute('aria-label'),
			leftmost: r0.left < r1.left && r1.left < r2.left,
			ctxPressed: btns[0].getAttribute('aria-pressed') === 'true' && btns[0].classList.contains('is-on'),
			ctxVisible: !document.getElementById('contextview').hidden,
			textHidden: document.getElementById('textview').hidden
		});
	})()`)
	var defaultCheck struct {
		View       string `json:"view"`
		IDs        string `json:"ids"`
		Labels     string `json:"labels"`
		RawTitle   string `json:"rawTitle"`
		RawAria    string `json:"rawAria"`
		Leftmost   bool   `json:"leftmost"`
		CtxPressed bool   `json:"ctxPressed"`
		CtxVisible bool   `json:"ctxVisible"`
		TextHidden bool   `json:"textHidden"`
	}
	if err := json.Unmarshal([]byte(defaultCheckJSON), &defaultCheck); err != nil {
		t.Fatal(err)
	}
	if defaultCheck.View != "context" || defaultCheck.IDs != "mode-context,mode-text,mode-preview" ||
		defaultCheck.Labels != "Context view,Raw view,Preview mode" || defaultCheck.RawTitle != "Raw view" || defaultCheck.RawAria != "Raw view" ||
		!defaultCheck.Leftmost || !defaultCheck.CtxPressed || !defaultCheck.CtxVisible || !defaultCheck.TextHidden {
		t.Fatalf("expected Context view default and Raw view labels, got %+v", defaultCheck)
	}

	// 1. Switch to Raw view (and enable All events so tool_result cards are also rendered for Markdown/JSON checks):
	//    - Prompt card (#prompttext) & Main window (#stage / #tracecard) render full Markdown + highlighted code safely.
	//    - Raw view (#textview) renders strictly raw text (including literal ##, **, ```go, | Surface |).
	//    - Text drawing tool is absent; Pin tool is present.
	evalJS(t, ws, `window.__step.setEventFilter("all"); window.__step.setView("raw"); window.__step.show(0);`)
	textModeJSON := evalJS(t, ws, `(function(){
		var stageBody = document.querySelector('#tracecard .trace-body');
		var textPre = document.querySelector('#textlist .text-entry[data-index="0"] .text-pre');
		var promptEl = document.getElementById('prompttext');
		var safeLink = stageBody ? stageBody.querySelector('a.md-link[href="https://23step.com/docs"]') : null;
		var unsafeAnchors = stageBody ? stageBody.querySelectorAll('a[href^="javascript:"]').length : 99;
		var scriptTags = stageBody ? stageBody.querySelectorAll('script').length : 99;
		return JSON.stringify({
			xssTriggered: !!window.__xss,
			unsafeAnchors: unsafeAnchors,
			scriptTags: scriptTags,
			hasTextTool: !!document.querySelector('[data-tool="text"]') || !!document.getElementById('notetext'),
			tools: Array.prototype.map.call(document.querySelectorAll('.tools [data-tool]'), function(el){ return el.getAttribute('data-tool'); }).join(','),
			promptH1: !!(promptEl && promptEl.querySelector('h1')),
			promptTasks: promptEl ? promptEl.querySelectorAll('input.md-task-box').length : 0,
			promptSnakeIntact: !!(promptEl && promptEl.textContent.indexOf('rate_limit_handler') >= 0 && !promptEl.querySelector('em')),
			stageH2: !!(stageBody && stageBody.querySelector('h2')),
			stageAlert: !!(stageBody && stageBody.querySelector('blockquote.md-alert-note')),
			stageTableRows: stageBody ? stageBody.querySelectorAll('table tbody tr').length : 0,
			stageCodeLang: stageBody && stageBody.querySelector('.md-codelang') ? stageBody.querySelector('.md-codelang').textContent : '',
			stageSafeLink: !!safeLink,
			stageSnakeIntact: !!(stageBody && stageBody.textContent.indexOf('snake_case_token') >= 0),
			rawHasHashes: !!(textPre && textPre.textContent.indexOf('## Verification Summary') >= 0),
			rawHasFence: !!(textPre && textPre.textContent.indexOf('`+"```go"+`') >= 0),
			rawHasTablePipes: !!(textPre && textPre.textContent.indexOf('| Main window | **Markdown** |') >= 0),
			rawRenderedTags: textPre ? textPre.querySelectorAll('h2, strong, em, table, blockquote, a').length : 99
		});
	})()`)
	var textMode struct {
		XSSTriggered      bool   `json:"xssTriggered"`
		UnsafeAnchors     int    `json:"unsafeAnchors"`
		ScriptTags        int    `json:"scriptTags"`
		HasTextTool       bool   `json:"hasTextTool"`
		Tools             string `json:"tools"`
		PromptH1          bool   `json:"promptH1"`
		PromptTasks       int    `json:"promptTasks"`
		PromptSnakeIntact bool   `json:"promptSnakeIntact"`
		StageH2           bool   `json:"stageH2"`
		StageAlert        bool   `json:"stageAlert"`
		StageTableRows    int    `json:"stageTableRows"`
		StageCodeLang     string `json:"stageCodeLang"`
		StageSafeLink     bool   `json:"stageSafeLink"`
		StageSnakeIntact  bool   `json:"stageSnakeIntact"`
		RawHasHashes      bool   `json:"rawHasHashes"`
		RawHasFence       bool   `json:"rawHasFence"`
		RawHasTablePipes  bool   `json:"rawHasTablePipes"`
		RawRenderedTags   int    `json:"rawRenderedTags"`
	}
	if err := json.Unmarshal([]byte(textModeJSON), &textMode); err != nil {
		t.Fatal(err)
	}
	if textMode.XSSTriggered || textMode.UnsafeAnchors != 0 || textMode.ScriptTags != 0 ||
		textMode.HasTextTool || textMode.Tools != "select,pen,arrow,rect,pin" ||
		!textMode.PromptH1 || textMode.PromptTasks != 2 || !textMode.PromptSnakeIntact ||
		!textMode.StageH2 || !textMode.StageAlert || textMode.StageTableRows != 2 ||
		textMode.StageCodeLang != "go" || !textMode.StageSafeLink || !textMode.StageSnakeIntact ||
		!textMode.RawHasHashes || !textMode.RawHasFence || !textMode.RawHasTablePipes || textMode.RawRenderedTags != 0 {
		t.Fatalf("unexpected Text view + Main window state: %+v", textMode)
	}
	time.Sleep(1100 * time.Millisecond)

	// 2. Switch to Context view & verify special JSON + code formatting on BOTH Main view (#stage) and Context view (#contextview):
	//    - Context banner prompt, assistant response, and non-JSON tool result render Markdown.
	//    - Compact JSON in tool args & JSON tool results is pretty-printed (indented multi-line) and syntax-highlighted (.tok-key, .tok-str, .tok-bool, .tok-num, .tok-null) in BOTH Main view and Context view.
	//    - Go fenced code blocks and shell commands (with inline JSON) have syntax highlighting on BOTH Main view and Context view.
	evalJS(t, ws, `document.getElementById("mode-context").click(); window.__step.show(2);`)
	waitJS(t, ws, `window.__step.view === "context" && !document.getElementById("contextview").hidden && window.__step.index === 2`)
	ctxModeJSON := evalJS(t, ws, `(function(){
		var bannerMd = document.querySelector('#contextlist .ctx-banner-prompt.md-body');
		var respMd = document.querySelector('#contextlist .ctx-card[data-index="0"] .ctx-md.md-body');
		var toolCard = document.querySelector('#contextlist .ctx-card[data-index="1"]');
		var toolArgsPre = toolCard ? toolCard.querySelector('pre.ctx-code[data-trace-field="args"]') : null;
		var toolResMd = toolCard ? toolCard.querySelector('.ctx-md.md-body[data-trace-field="result"]') : null;
		var jsonCard = document.querySelector('#contextlist .ctx-card[data-index="2"]');
		var ctxJsonResPre = jsonCard ? jsonCard.querySelector('pre.ctx-code[data-trace-field="result"]') : null;
		var stageJsonArgsPre = document.querySelector('#tracecard pre.trace-code[data-trace-field="args"]');
		var stageJsonResPre = document.querySelector('#tracecard pre.trace-code[data-trace-field="result"]');
		window.__step.show(3);
		var stageCmd = document.querySelector('#command .term-cmd');
		var ctxCmd = document.querySelector('#contextlist .ctx-card[data-index="3"] pre.ctx-cmd');
		return JSON.stringify({
			bannerH1: !!(bannerMd && bannerMd.querySelector('h1')),
			respH2: !!(respMd && respMd.querySelector('h2')),
			respTable: !!(respMd && respMd.querySelector('table')),
			respCode: !!(respMd && respMd.querySelector('.md-codeblock pre code')),
			respGoKw: !!(respMd && respMd.querySelector('.md-codeblock .tok-kw')),
			argsRawGlob: !!(toolArgsPre && toolArgsPre.textContent.indexOf('*_test.go') >= 0 && !toolArgsPre.querySelector('em')),
			argsPrettyCtx: !!(toolArgsPre && toolArgsPre.textContent.indexOf('\n  "file_glob": "*_test.go"') >= 0 && toolArgsPre.querySelector('.tok-key') && toolArgsPre.querySelector('.tok-bool')),
			ctxJsonPretty: !!(ctxJsonResPre && ctxJsonResPre.textContent.indexOf('\n  "checks": {\n    "db": true') >= 0 && ctxJsonResPre.querySelector('.tok-key') && ctxJsonResPre.querySelector('.tok-null')),
			stageJsonArgsPretty: !!(stageJsonArgsPre && stageJsonArgsPre.textContent.indexOf('\n  "endpoint": "/v1/health"') >= 0 && stageJsonArgsPre.querySelector('.tok-key')),
			stageJsonResPretty: !!(stageJsonResPre && stageJsonResPre.textContent.indexOf('\n  "checks": {\n    "db": true') >= 0 && stageJsonResPre.querySelector('.tok-key') && stageJsonResPre.querySelector('.tok-num')),
			stageCmdHl: !!(stageCmd && stageCmd.querySelector('.tok-fn') && stageCmd.querySelector('.tok-attr') && stageCmd.querySelector('.tok-key')),
			ctxCmdHl: !!(ctxCmd && ctxCmd.querySelector('.tok-fn') && ctxCmd.querySelector('.tok-attr') && ctxCmd.querySelector('.tok-key')),
			resH3: !!(toolResMd && toolResMd.querySelector('h3')),
			resStrong: !!(toolResMd && toolResMd.querySelector('strong'))
		});
	})()`)
	var ctxMode struct {
		BannerH1            bool `json:"bannerH1"`
		RespH2              bool `json:"respH2"`
		RespTable           bool `json:"respTable"`
		RespCode            bool `json:"respCode"`
		RespGoKw            bool `json:"respGoKw"`
		ArgsRawGlob         bool `json:"argsRawGlob"`
		ArgsPrettyCtx       bool `json:"argsPrettyCtx"`
		CtxJsonPretty       bool `json:"ctxJsonPretty"`
		StageJsonArgsPretty bool `json:"stageJsonArgsPretty"`
		StageJsonResPretty  bool `json:"stageJsonResPretty"`
		StageCmdHl          bool `json:"stageCmdHl"`
		CtxCmdHl            bool `json:"ctxCmdHl"`
		ResH3               bool `json:"resH3"`
		ResStrong           bool `json:"resStrong"`
	}
	if err := json.Unmarshal([]byte(ctxModeJSON), &ctxMode); err != nil {
		t.Fatal(err)
	}
	if !ctxMode.BannerH1 || !ctxMode.RespH2 || !ctxMode.RespTable || !ctxMode.RespCode || !ctxMode.RespGoKw ||
		!ctxMode.ArgsRawGlob || !ctxMode.ArgsPrettyCtx || !ctxMode.CtxJsonPretty ||
		!ctxMode.StageJsonArgsPretty || !ctxMode.StageJsonResPretty || !ctxMode.StageCmdHl || !ctxMode.CtxCmdHl ||
		!ctxMode.ResH3 || !ctxMode.ResStrong {
		t.Fatalf("unexpected Context + Main view code/JSON formatting state: %+v", ctxMode)
	}
	if shotDir := os.Getenv("STEP23_VERIFY_SHOTS_DIR"); shotDir != "" {
		evalJS(t, ws, `window.__step.show(2); window.scrollTo(0, 0)`)
		time.Sleep(200 * time.Millisecond)
		saveVerifyShot(t, ws, filepath.Join(shotDir, "viewer-json-code-top.png"))
		evalJS(t, ws, `document.getElementById("contextview").scrollIntoView({block:"start"})`)
		time.Sleep(200 * time.Millisecond)
		saveVerifyShot(t, ws, filepath.Join(shotDir, "viewer-json-code-context.png"))
	}
	evalJS(t, ws, `window.__step.show(1)`)

	// Select rendered markdown text inside Context view and pin a comment.
	evalJS(t, ws, `(function(){
		document.querySelector('[data-tool="pin"]').click();
		var h3 = document.querySelector('#contextlist .ctx-card[data-index="1"] .ctx-md[data-trace-field="result"] h3');
		var tNode = h3.firstChild;
		var rng = document.createRange();
		rng.selectNodeContents(tNode);
		var sel = window.getSelection();
		sel.removeAllRanges();
		sel.addRange(rng);
		var ok = window.__step.commentSelection('Verify all 3 suites');
		if (!ok) throw new Error('commentSelection failed in Context view');
		return 'pinned';
	})()`)
	if got := evalJS(t, ws, `(async function(){ await window.__step.saved; return 'saved'; })()`); got != "saved" {
		t.Fatal(got)
	}

	// Verify the pin quote mark appears in Context view, Main window (#tracecard), AND Raw Text view (#textlist)!
	crossMarksJSON := evalJS(t, ws, `(function(){
		var ctxMark = !!document.querySelector('#contextlist .ctx-card[data-index="1"] mark.pin-quote-mark');
		var stageMark = !!document.querySelector('#tracecard mark.pin-quote-mark');
		window.__step.setView('text');
		var rawMark = !!document.querySelector('#textlist .text-entry[data-index="1"] mark.pin-quote-mark');
		window.__step.setView('context');
		window.__step.search('Verification');
		var searchCtxMark = document.querySelectorAll('#contextlist .ctx-card[data-index="0"] mark').length;
		var searchStageMark = document.querySelectorAll('#tracecard mark').length;
		return JSON.stringify({
			ctxMark: ctxMark,
			stageMark: stageMark,
			rawMark: rawMark,
			searchCtxMark: searchCtxMark,
			searchStageMark: searchStageMark
		});
	})()`)
	var crossMarks struct {
		CtxMark         bool `json:"ctxMark"`
		StageMark       bool `json:"stageMark"`
		RawMark         bool `json:"rawMark"`
		SearchCtxMark   int  `json:"searchCtxMark"`
		SearchStageMark int  `json:"searchStageMark"`
	}
	if err := json.Unmarshal([]byte(crossMarksJSON), &crossMarks); err != nil {
		t.Fatal(err)
	}
	if !crossMarks.CtxMark || !crossMarks.StageMark || !crossMarks.RawMark || crossMarks.SearchCtxMark < 1 || crossMarks.SearchStageMark < 1 {
		t.Fatalf("cross-view pin quote / search highlight mismatch: %+v", crossMarks)
	}
	shortcutJSON := evalJS(t, ws, `(function(){
		var inp = document.getElementById('stepsearch');
		function testShortcut(opts) {
			inp.blur();
			var ev = new KeyboardEvent('keydown', Object.assign({key: 'f', bubbles: true, cancelable: true}, opts));
			var notCancelled = document.dispatchEvent(ev);
			return {
				defaultPrevented: !notCancelled && ev.defaultPrevented,
				focused: document.activeElement === inp,
				selected: inp.selectionStart === 0 && inp.selectionEnd === inp.value.length
			};
		}
		return JSON.stringify({
			metaF: testShortcut({metaKey: true}),
			ctrlF: testShortcut({ctrlKey: true})
		});
	})()`)
	var shortcuts struct {
		MetaF struct {
			DefaultPrevented bool `json:"defaultPrevented"`
			Focused          bool `json:"focused"`
			Selected         bool `json:"selected"`
		} `json:"metaF"`
		CtrlF struct {
			DefaultPrevented bool `json:"defaultPrevented"`
			Focused          bool `json:"focused"`
			Selected         bool `json:"selected"`
		} `json:"ctrlF"`
	}
	if err := json.Unmarshal([]byte(shortcutJSON), &shortcuts); err != nil {
		t.Fatal(err)
	}
	if !shortcuts.MetaF.DefaultPrevented || !shortcuts.MetaF.Focused || !shortcuts.MetaF.Selected ||
		!shortcuts.CtrlF.DefaultPrevented || !shortcuts.CtrlF.Focused || !shortcuts.CtrlF.Selected {
		t.Fatalf("Cmd/Ctrl+F should hijack native find and focus/select #stepsearch: %+v", shortcuts)
	}
	time.Sleep(1100 * time.Millisecond)
}

func TestContextViewTrailingBackslashInQuotedLineDoesNotHangInChrome(t *testing.T) {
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

	reqBody, _ := json.Marshal(map[string]any{
		"screen_w": 1280,
		"screen_h": 800,
		"scale":    1,
		"run_name": "Trailing Backslash Regression",
		"prompt":   "Inspect shell and code outputs",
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

	baseTS := time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, []tenant.TraceEvent{
		{
			ID:       "ev-sh-backslash",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(1 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(1 * time.Second).Unix(),
			ToolName: "read_file",
			Args:     `{"path":"deploy.sh"}`,
			Result:   "1: #!/usr/bin/env bash\n2:   --env=\"KEY=val \\\n3:   --flag=\"ok\" \\\n4:   && echo done",
		},
		{
			ID:       "ev-py-backslash",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(2 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(2 * time.Second).Unix(),
			ToolName: "read_file",
			Args:     `{"path":"script.py"}`,
			Result:   "def greet():\n    s = \"hello \\\nworld\"\n    return s",
		},
		{
			ID:       "ev-json-backslash",
			RunID:    run.RunID,
			Kind:     "tool_result",
			Ts:       baseTS.Add(3 * time.Second).Format(time.RFC3339),
			TsUnix:   baseTS.Add(3 * time.Second).Unix(),
			ToolName: "run_command",
			Args:     `{"command":"cat broken.json"}`,
			Result:   "{\"truncated\": \"abc\\",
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
	setChromeWindow(t, port, ws, 1280, 800)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?view=text&event=all"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && window.__step.view === "raw" && document.getElementById("textlist") && document.querySelectorAll("#textlist .text-entry").length === 3)`)

	ctxCardsJSON := evalJS(t, ws, `(function(){
		var btn = document.getElementById("mode-context");
		if (!btn) return JSON.stringify({ error: "missing #mode-context" });
		btn.click();
		return JSON.stringify({
			cards: document.querySelectorAll("#contextlist .ctx-card").length,
			codePanels: document.querySelectorAll("#contextlist .ctx-code-panel").length
		});
	})()`)
	var res struct {
		Error      string `json:"error"`
		Cards      int    `json:"cards"`
		CodePanels int    `json:"codePanels"`
	}
	if err := json.Unmarshal([]byte(ctxCardsJSON), &res); err != nil {
		t.Fatal(err)
	}
	if res.Error != "" || res.Cards != 3 || res.CodePanels < 3 {
		t.Fatalf("unexpected context render result: %+v", res)
	}
}

func TestContextViewVirtualizationOnLargeStepInChrome(t *testing.T) {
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

	reqBody, _ := json.Marshal(map[string]any{
		"screen_w": 1440,
		"screen_h": 900,
		"scale":    1,
		"run_name": "Virtualized Large Step",
		"prompt":   "# Large Step Audit\n\nInspect 150 tool & thought events efficiently.",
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

	const contextViewStepLimit = 600
	const totalEvents = contextViewStepLimit + 1
	baseTS := time.Date(2026, 11, 21, 3, 0, 0, 0, time.UTC)
	events := make([]tenant.TraceEvent, 0, totalEvents)
	codeSnippet := strings.Repeat("  fmt.Println(\"processing batch item\")\n", 12)
	for i := 0; i < totalEvents; i++ {
		tsAt := baseTS.Add(time.Duration(i+1) * time.Second)
		resBody := fmt.Sprintf("package worker\n\nfunc runStep%d() {\n%s}", i, codeSnippet)
		if i == 135 {
			resBody += "\n// NEEDLE_EVENT_135"
		}
		events = append(events, tenant.TraceEvent{
			ID:     fmt.Sprintf("ev-virt-%03d", i),
			RunID:  run.RunID,
			Kind:   "thought",
			Ts:     tsAt.Format(time.RFC3339),
			TsUnix: tsAt.Unix(),
			Model:  "gemini-4-carbon",
			Text:   "```go\n" + resBody + "\n```",
		})
	}
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, events[:contextViewStepLimit]); err != nil {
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

	// 0a. Up to 600 steps, Context view remains the default (virtualized).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && window.__step.view === "context" && !document.getElementById("contextview").hidden)`)
	atLimitJSON := evalJS(t, ws, `(function(){
		return JSON.stringify({
			view: window.__step.view,
			ctxVisible: !document.getElementById('contextview').hidden,
			textHidden: document.getElementById('textview').hidden,
			ctxPressed: document.getElementById('mode-context').getAttribute('aria-pressed') === 'true',
			virtualized: document.getElementById('contextlist').getAttribute('data-virtualized') === 'true',
			meta: document.getElementById('contextmeta').textContent,
			eagerTextEntries: document.querySelectorAll('#textlist .text-entry').length
		});
	})()`)
	var atLimit struct {
		View             string `json:"view"`
		CtxVisible       bool   `json:"ctxVisible"`
		TextHidden       bool   `json:"textHidden"`
		CtxPressed       bool   `json:"ctxPressed"`
		Virtualized      bool   `json:"virtualized"`
		Meta             string `json:"meta"`
		EagerTextEntries int    `json:"eagerTextEntries"`
	}
	if err := json.Unmarshal([]byte(atLimitJSON), &atLimit); err != nil {
		t.Fatal(err)
	}
	if atLimit.View != "context" || !atLimit.CtxVisible || !atLimit.TextHidden || !atLimit.CtxPressed ||
		!atLimit.Virtualized || atLimit.Meta != "600 steps" || atLimit.EagerTextEntries != 0 {
		t.Fatalf("expected 600-step run to default to virtualized Context view, got %+v", atLimit)
	}

	// Insert the 601st step and reload: above 600 steps, Raw view becomes the default.
	if err := srv.accounts.InsertTraceEvents(context.Background(), caller, events[contextViewStepLimit:]); err != nil {
		t.Fatal(err)
	}
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && window.__step.view === "raw" && !document.getElementById("textview").hidden)`)

	// 0b. Above 600 steps, Raw view is the default (without eagerly rendering Context view), and clicking Context view sets ?view=context.
	defaultLargeJSON := evalJS(t, ws, `(function(){
		var textVisible = !document.getElementById('textview').hidden;
		var ctxHidden = document.getElementById('contextview').hidden;
		var textPressed = document.getElementById('mode-text').getAttribute('aria-pressed') === 'true';
		var eagerCtxCards = document.querySelectorAll('#contextlist .ctx-card').length;
		document.getElementById('mode-context').click();
		return JSON.stringify({
			textVisible: textVisible,
			ctxHidden: ctxHidden,
			textPressed: textPressed,
			eagerCtxCards: eagerCtxCards,
			switchedView: window.__step.view,
			switchedSearch: location.search,
			virtualizedAfterSwitch: document.getElementById('contextlist').getAttribute('data-virtualized') === 'true'
		});
	})()`)
	var defLarge struct {
		TextVisible            bool   `json:"textVisible"`
		CtxHidden              bool   `json:"ctxHidden"`
		TextPressed            bool   `json:"textPressed"`
		EagerCtxCards          int    `json:"eagerCtxCards"`
		SwitchedView           string `json:"switchedView"`
		SwitchedSearch         string `json:"switchedSearch"`
		VirtualizedAfterSwitch bool   `json:"virtualizedAfterSwitch"`
	}
	if err := json.Unmarshal([]byte(defaultLargeJSON), &defLarge); err != nil {
		t.Fatal(err)
	}
	if !defLarge.TextVisible || !defLarge.CtxHidden || !defLarge.TextPressed || defLarge.EagerCtxCards != 0 ||
		defLarge.SwitchedView != "context" || defLarge.SwitchedSearch != "?view=context" || !defLarge.VirtualizedAfterSwitch {
		t.Fatalf("expected >600-step run to default to Raw view and switch cleanly to virtualized Context view: %+v", defLarge)
	}

	// Navigate directly to ?view=context to also verify direct Context load does not eagerly build #textlist.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?view=context"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!(window.__step && window.__step.view === "context" && document.getElementById("contextlist").getAttribute("data-virtualized") === "true")`)

	// 1. Verify initial windowed mount at the last frame (600): far fewer than 601 cards mounted, hidden Raw view not eagerly built.
	initJSON := evalJS(t, ws, `(function(){
		var st = window.__step.contextVirtualState();
		var topSp = document.querySelector('#contextlist [data-ctx-spacer="top"]');
		var botSp = document.querySelector('#contextlist [data-ctx-spacer="bottom"]');
		return JSON.stringify({
			active: st.active,
			total: st.total,
			mounted: document.querySelectorAll('#contextlist .ctx-card').length,
			meta: document.getElementById('contextmeta').textContent,
			index: window.__step.index,
			hasCard0: !!document.querySelector('#contextlist .ctx-card[data-index="0"]'),
			hasCard135: !!document.querySelector('#contextlist .ctx-card[data-index="135"]'),
			hasCardLast: !!document.querySelector('#contextlist .ctx-card[data-index="600"]'),
			topHeight: topSp ? Math.round(topSp.offsetHeight) : 0,
			botHeight: botSp ? Math.round(botSp.offsetHeight) : 0,
			eagerTextEntries: document.querySelectorAll('#textlist .text-entry').length
		});
	})()`)
	var initSt struct {
		Active           bool   `json:"active"`
		Total            int    `json:"total"`
		Mounted          int    `json:"mounted"`
		Meta             string `json:"meta"`
		Index            int    `json:"index"`
		HasCard0         bool   `json:"hasCard0"`
		HasCard135       bool   `json:"hasCard135"`
		HasCardLast      bool   `json:"hasCardLast"`
		TopHeight        int    `json:"topHeight"`
		BotHeight        int    `json:"botHeight"`
		EagerTextEntries int    `json:"eagerTextEntries"`
	}
	if err := json.Unmarshal([]byte(initJSON), &initSt); err != nil {
		t.Fatal(err)
	}
	if !initSt.Active || initSt.Total != totalEvents || initSt.Mounted < 2 || initSt.Mounted >= 40 ||
		initSt.Meta != "601 steps" || initSt.Index != 600 || initSt.HasCard0 || initSt.HasCard135 || !initSt.HasCardLast ||
		initSt.TopHeight < 2000 || initSt.BotHeight != 0 || initSt.EagerTextEntries != 0 {
		t.Fatalf("unexpected initial virtualized state: %+v", initSt)
	}

	// 2. Scroll to top and then down incrementally: overlapping DOM nodes stay mounted in-place, and scrolling further unmounts card 0 & activates top spacer.
	evalJS(t, ws, `document.getElementById('contextscroll').scrollTop = 0;`)
	waitJS(t, ws, `!!document.querySelector('#contextlist .ctx-card[data-index="0"]')`)
	evalJS(t, ws, `(function(){
		var st = window.__step.contextVirtualState();
		var keepIdx = st.end - 1;
		var keepEl = document.querySelector('#contextlist .ctx-card[data-index="' + keepIdx + '"]');
		if (keepEl) keepEl.__keptAcrossScroll = keepIdx;
		var sc = document.getElementById('contextscroll');
		sc.scrollTop = 1800;
	})()`)
	waitJS(t, ws, `(function(){
		var topSp = document.querySelector('#contextlist [data-ctx-spacer="top"]');
		return !!(topSp && !topSp.hidden && topSp.offsetHeight > 0 && !document.querySelector('#contextlist .ctx-card[data-index="0"]'));
	})()`)
	scrollCheckJSON := evalJS(t, ws, `(function(){
		var kept = 0;
		Array.prototype.forEach.call(document.querySelectorAll('#contextlist .ctx-card'), function(el){
			if (typeof el.__keptAcrossScroll === 'number') kept++;
		});
		return JSON.stringify({
			kept: kept,
			mounted: document.querySelectorAll('#contextlist .ctx-card').length
		});
	})()`)
	var scrollCheck struct {
		Kept    int `json:"kept"`
		Mounted int `json:"mounted"`
	}
	if err := json.Unmarshal([]byte(scrollCheckJSON), &scrollCheck); err != nil {
		t.Fatal(err)
	}
	if scrollCheck.Kept < 1 || scrollCheck.Mounted < 2 || scrollCheck.Mounted >= 45 {
		t.Fatalf("expected incremental scroll reuse and bounded DOM count, got %+v", scrollCheck)
	}

	// 3. Programmatic show(80), Collapse all across all 150 items, and search auto-expand jump to off-screen item 135.
	jumpAndSearchJSON := evalJS(t, ws, `(function(){
		window.__step.show(80);
		var sc = document.getElementById('contextscroll');
		var c80 = document.querySelector('#contextlist .ctx-card[data-index="80"].is-active');
		var sr = sc.getBoundingClientRect();
		var r80 = c80 ? c80.getBoundingClientRect() : null;
		var c80Visible = !!(r80 && r80.bottom > sr.top + 4 && r80.top < sr.bottom - 4);

		var allBtn = document.getElementById('ctx-collapse-all');
		allBtn.click();
		var expandLbl = allBtn.textContent;

		window.__step.search('NEEDLE_EVENT_135');
		var c135 = document.querySelector('#contextlist .ctx-card[data-index="135"].is-active');
		var mark135 = c135 ? c135.querySelector('mark') : null;
		var expanded135 = !!(c135 && !c135.classList.contains('is-collapsed') && !c135.querySelector('.ctx-body').hidden);
		return JSON.stringify({
			c80Visible: c80Visible,
			expandLbl: expandLbl,
			has135: !!c135,
			expanded135: expanded135,
			markText: mark135 ? mark135.textContent : "",
			mountedAfterSearch: document.querySelectorAll('#contextlist .ctx-card').length
		});
	})()`)
	var jsCheck struct {
		C80Visible         bool   `json:"c80Visible"`
		ExpandLbl          string `json:"expandLbl"`
		Has135             bool   `json:"has135"`
		Expanded135        bool   `json:"expanded135"`
		MarkText           string `json:"markText"`
		MountedAfterSearch int    `json:"mountedAfterSearch"`
	}
	if err := json.Unmarshal([]byte(jumpAndSearchJSON), &jsCheck); err != nil {
		t.Fatal(err)
	}
	if !jsCheck.C80Visible || jsCheck.ExpandLbl != "Expand all" || !jsCheck.Has135 ||
		!jsCheck.Expanded135 || jsCheck.MarkText != "NEEDLE_EVENT_135" || jsCheck.MountedAfterSearch >= 100 {
		t.Fatalf("virtualized jump/collapse/search failed: %+v", jsCheck)
	}
}
