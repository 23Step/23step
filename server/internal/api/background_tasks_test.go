package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestHookCapturesBackgroundCommandsAndSubagentsLinkedToParent(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	agentScript := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	for _, sc := range []string{agentScript, cursorScript} {
		if _, err := os.Stat(sc); err != nil {
			t.Fatal(err)
		}
	}

	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	brainRoot := filepath.Join(t.TempDir(), "brain")
	convID := "bg-parent-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	subConvID := "bg-sub-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	parentTranscript := filepath.Join(brainRoot, convID, ".system_generated", "logs", "transcript.jsonl")
	subTranscript := filepath.Join(brainRoot, subConvID, ".system_generated", "logs", "transcript.jsonl")
	taskLog := filepath.Join(brainRoot, convID, ".system_generated", "tasks", "task-10.log")
	for _, p := range []string{parentTranscript, subTranscript, taskLog} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeLines := func(path string, lines ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=10",
		"STEP23_BG_POLL_SECONDS=0.08",
		"STEP23_BG_MAX_SECONDS=15",
	}
	runHook := func(script, payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook %s failed: %v\n%s", script, err, out)
		}
	}

	// 1. Parent turn starts with a user prompt.
	pStep0 := `{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T14:00:00Z","content":"<USER_REQUEST>\nDeploy app and verify in parallel\n</USER_REQUEST>"}`
	pStep1 := `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T14:00:01Z","model":"gemini-4-carbon","input_tokens":1200,"output_tokens":150,"thinking":"Running build in background and delegating browser verification.","tool_calls":[{"name":"run_command","args":{"CommandLine":"npm run build","toolSummary":"Build frontend bundle"}},{"name":"invoke_subagent","args":{"TypeName":"browser","Role":"Frontend Verifier","Prompt":"Verify staging deployment header and console"}} ]}`
	writeLines(parentTranscript, pStep0, pStep1)
	if err := os.WriteFile(taskLog, []byte("vite v6.0 building for production...\nbuilt in 1.42s\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runHook(agentScript, `{"hookEventName":"PreInvocation","conversationId":"`+convID+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nDeploy app and verify in parallel\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(parentTranscript)+`"}`)

	// 2. Background run_command launches and backgrounds as task-10.
	taskID := convID + "/task-10"
	bgToolResp := "Created At: 2026-11-21T14:00:02Z\nTool is running as a background task with task id: " + taskID + "\nTask Description: npm run build\nTask logs are available at: file://" + filepath.ToSlash(taskLog)
	bgPostPayload, _ := json.Marshal(map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": convID,
		"stepIdx":        1,
		"transcriptPath": filepath.ToSlash(parentTranscript),
		"toolCall": map[string]any{
			"id":   "tc-bg-1",
			"name": "run_command",
			"args": map[string]any{"CommandLine": "npm run build", "toolSummary": "Build frontend bundle"},
		},
		"toolResponse": bgToolResp,
	})
	runHook(agentScript, string(bgPostPayload))

	// 3. invoke_subagent launches sandboxed subagent conversation.
	subToolResp := "Created the following subagent:\n{\n  \"conversationId\": \"" + subConvID + "\",\n  \"logAbsoluteUri\": \"file://" + filepath.ToSlash(subTranscript) + "\"\n}"
	subPostPayload, _ := json.Marshal(map[string]any{
		"hookEventName":  "PostToolUse",
		"conversationId": convID,
		"stepIdx":        1,
		"transcriptPath": filepath.ToSlash(parentTranscript),
		"toolCall": map[string]any{
			"id":   "tc-sub-1",
			"name": "invoke_subagent",
			"args": map[string]any{
				"TypeName": "browser",
				"Role":     "Frontend Verifier",
				"Prompt":   "Verify staging deployment header and console",
			},
		},
		"toolResponse": subToolResp,
	})
	runHook(agentScript, string(subPostPayload))

	// 4. Cursor/Claude subagentStart + subagentStop also creates a 3rd linked background step on the same parent.
	subHookStart, _ := json.Marshal(map[string]any{
		"hookEventName":  "subagentStart",
		"conversationId": convID,
		"subagent_id":    "lint-audit-worker",
		"subagent_type":  "Security Auditor",
		"prompt":         "Audit CSP headers on staging",
	})
	runHook(agentScript, string(subHookStart))
	subHookStop, _ := json.Marshal(map[string]any{
		"hookEventName":  "subagentStop",
		"conversationId": convID,
		"subagent_id":    "lint-audit-worker",
		"response":       "All CSP directives verified with zero unsafe-eval.",
		"output_tokens":  85,
	})
	runHook(agentScript, string(subHookStop))

	// Parent stops initial turn while background tasks complete.
	runHook(agentScript, `{"hookEventName":"Stop","conversationId":"`+convID+`","fullyIdle":false,"terminationReason":"NO_TOOL_CALL","transcriptPath":"`+filepath.ToSlash(parentTranscript)+`"}`)

	// 5. Subagent writes its transcript and finishes; background task-10 finishes and delivers SYSTEM_MESSAGE.
	writeLines(subTranscript,
		`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-21T14:00:03Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-21T14:00:03Z sender=`+convID+` priority=MESSAGE_PRIORITY_HIGH content=Verify staging deployment header and console\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T14:00:04Z","model":"gemini-4-hydrogen","input_tokens":800,"output_tokens":95,"thinking":"Checking staging DOM and console logs.","content":"Staging deployment verified cleanly with zero console errors."}`,
	)
	pStep2 := `{"step_index":2,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-21T14:00:06Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-21T14:00:05Z sender=` + taskID + ` priority=MESSAGE_PRIORITY_HIGH content=Task id \"` + taskID + `\" finished with result:\nCommand exited with code 0.\n\nCommand output:\nbuilt in 1.42s\n[Message] timestamp=2026-11-21T14:00:06Z sender=` + subConvID + ` priority=MESSAGE_PRIORITY_HIGH content=Staging deployment verified cleanly.\n</SYSTEM_MESSAGE>"}`
	writeLines(parentTranscript, pStep0, pStep1, pStep2)

	// Wait briefly for detached watchers (or wakeup reconciliation) to finalize both background steps.
	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	var allRuns []tenant.RunMeta
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		runs, lerr := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{Mine: true, IncludeEmpty: true, Limit: 50})
		if lerr == nil && len(runs) >= 4 {
			allFin := true
			for _, r := range runs {
				if !r.Finalized {
					allFin = false
					break
				}
			}
			if allFin {
				allRuns = runs
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(allRuns) < 4 {
		runs, _ := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{Mine: true, IncludeEmpty: true, Limit: 50})
		t.Fatalf("expected 1 parent + 3 finalized background steps, got %d: %+v", len(runs), runs)
	}

	var parentRun tenant.RunMeta
	var bgRuns []tenant.RunMeta
	for _, r := range allRuns {
		if r.IsBackground {
			bgRuns = append(bgRuns, r)
		} else if strings.Contains(r.Prompt, "Deploy app and verify in parallel") {
			parentRun = r
		}
	}
	if parentRun.ID == "" {
		t.Fatalf("parent run not found in %+v", allRuns)
	}
	if len(bgRuns) != 3 {
		t.Fatalf("expected 3 background runs, got %d: %+v", len(bgRuns), bgRuns)
	}
	kindsSeen := map[string]int{}
	for _, bg := range bgRuns {
		if bg.PreviousRunID != parentRun.ID {
			t.Fatalf("background run %s (%s) previous_run_id = %q, want parent %q", bg.ID, bg.Prompt, bg.PreviousRunID, parentRun.ID)
		}
		kindsSeen[bg.BackgroundKind]++
	}
	if kindsSeen["command"] != 1 || kindsSeen["subagent"] != 2 {
		t.Fatalf("unexpected background kinds %+v", kindsSeen)
	}

	// 6. A subsequent foreground user prompt in the same conversation chains to parentRun (not to a background task).
	pStep3 := `{"step_index":3,"type":"USER_INPUT","created_at":"2026-11-21T14:01:00Z","content":"<USER_REQUEST>\nNow promote staging to production\n</USER_REQUEST>"}`
	writeLines(parentTranscript, pStep0, pStep1, pStep2, pStep3)
	runHook(agentScript, `{"hookEventName":"PreInvocation","conversationId":"`+convID+`","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nNow promote staging to production\n</USER_REQUEST>","transcriptPath":"`+filepath.ToSlash(parentTranscript)+`"}`)
	runHook(agentScript, `{"hookEventName":"Stop","conversationId":"`+convID+`","fullyIdle":true,"terminationReason":"NO_TOOL_CALL","transcriptPath":"`+filepath.ToSlash(parentTranscript)+`"}`)

	fgOnly, err := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{Mine: true, Kind: "prompts", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(fgOnly) != 2 {
		t.Fatalf("expected 2 foreground prompt steps with Kind=prompts, got %d: %+v", len(fgOnly), fgOnly)
	}
	for _, fg := range fgOnly {
		if fg.IsBackground {
			t.Fatalf("Kind=prompts returned background step: %+v", fg)
		}
		if strings.Contains(fg.Prompt, "Now promote staging to production") && fg.PreviousRunID != parentRun.ID {
			t.Fatalf("second foreground prompt previous_run_id = %q, want %q", fg.PreviousRunID, parentRun.ID)
		}
	}

	bgOnly, err := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{Mine: true, Kind: "background", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(bgOnly) != 3 {
		t.Fatalf("expected 3 background steps with Kind=background, got %d: %+v", len(bgOnly), bgOnly)
	}

	// Verify HTTP /app/steps filtering HTML responses.
	bgPage := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?kind=background", "", testOwner))
	if !strings.Contains(bgPage, "Build frontend bundle") || !strings.Contains(bgPage, "Frontend Verifier") || strings.Contains(bgPage, "Now promote staging to production") {
		t.Fatalf("/app/steps?kind=background did not filter properly:\n%s", bgPage)
	}
	fgPage := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?kind=prompts", "", testOwner))
	if !strings.Contains(fgPage, "Deploy app and verify in parallel") || !strings.Contains(fgPage, "Now promote staging to production") || strings.Contains(fgPage, "Frontend Verifier") {
		t.Fatalf("/app/steps?kind=prompts did not filter properly:\n%s", fgPage)
	}
}

func TestBackgroundTaskGraphAndStepsFilterInChrome(t *testing.T) {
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

	mustCreate := func(body map[string]any, finalize bool) (string, string) {
		t.Helper()
		rawBody, _ := json.Marshal(body)
		res := postJSON(t, ts, http.MethodPost, "/runs", string(rawBody), testToken)
		raw := readBody(t, res)
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("create run %d: %s", res.StatusCode, raw)
		}
		var cr contract.CreateRunResponse
		if err := json.Unmarshal([]byte(raw), &cr); err != nil {
			t.Fatal(err)
		}
		cmdBody, _ := json.Marshal(map[string]any{
			"command":    "echo ok",
			"started_at": time.Now().UTC().Format(time.RFC3339Nano),
		})
		cmdRes := postJSON(t, ts, http.MethodPost, "/runs/"+cr.RunID+"/commands", string(cmdBody), testToken)
		cmdRes.Body.Close()
		if finalize {
			finRes := postJSON(t, ts, http.MethodPost, "/runs/"+cr.RunID+"/finalize", `{"outcome":"completed"}`, testToken)
			finRes.Body.Close()
		}
		shRes := postJSON(t, ts, http.MethodPost, "/runs/"+cr.RunID+"/share", `{}`, testToken)
		var sh contract.ShareResponse
		if err := json.Unmarshal([]byte(readBody(t, shRes)), &sh); err != nil {
			t.Fatal(err)
		}
		return cr.RunID, sh.ShareID
	}

	// 1. Linear two-prompt session WITHOUT multiple background tasks -> keeps standard prev/next prompt links.
	_, linShare1 := mustCreate(map[string]any{
		"screen_w": 800, "screen_h": 600, "scale": 1,
		"session_id": "linear-sess", "prompt": "Linear prompt one",
	}, true)
	_, _ = mustCreate(map[string]any{
		"screen_w": 800, "screen_h": 600, "scale": 1,
		"session_id": "linear-sess", "prompt": "Linear prompt two",
	}, true)

	// 2. Original step WITH multiple background tasks + a follow-up prompt -> renders top-of-page graph!
	origID, origShare := mustCreate(map[string]any{
		"screen_w": 800, "screen_h": 600, "scale": 1,
		"session_id": "graph-sess", "prompt": "Run parallel build, browser QA, and cron healthcheck",
	}, true)
	_, bgShare1 := mustCreate(map[string]any{
		"screen_w": 800, "screen_h": 600, "scale": 1,
		"session_id": "graph-sess-bg-1", "previous_step": origID,
		"is_background": true, "background_kind": "command",
		"run_name": "Build production assets", "prompt": "npm run build:prod",
	}, true)
	_, bgShare2 := mustCreate(map[string]any{
		"screen_w": 800, "screen_h": 600, "scale": 1,
		"session_id": "graph-sess-bg-2", "previous_step": origID,
		"is_background": true, "background_kind": "subagent",
		"run_name": "Browser QA subagent", "prompt": "[QA Verifier] Check checkout flow in Chrome",
	}, false) // leave running to verify live running badge in graph!
	_, _ = mustCreate(map[string]any{
		"screen_w": 800, "screen_h": 600, "scale": 1,
		"session_id": "graph-sess-bg-3", "previous_step": origID,
		"is_background": true, "background_kind": "schedule",
		"run_name": "Post-deploy canary check", "prompt": "Timer: 60s canary probe",
	}, true)
	_, _ = mustCreate(map[string]any{
		"screen_w": 800, "screen_h": 600, "scale": 1,
		"session_id": "graph-sess", "prompt": "Summarize deployment results",
	}, true)

	port, ws, logBuf := launchChrome(t)
	setChromeWindow(t, port, ws, 1280, 900)
	shotDir := strings.TrimSpace(os.Getenv("STEP23_SAVE_BG_SHOTS"))
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// Verify linear step also renders the graph UI cleanly.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + linShare1})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('promptcard') && !document.getElementById('promptcard').hidden`)
	linState := evalJS(t, ws, `JSON.stringify({
		graphHidden: document.getElementById('sessiongraph').hidden,
		nextVisible: !document.getElementById('nextprompt').hidden,
		nodeCount: document.querySelectorAll('#sessiongraph a.sg-node').length,
		edgeCount: document.querySelectorAll('#sessiongraph path.sg-edge').length,
		metaText: document.getElementById('sessiongraphmeta').textContent
	})`)
	if linState != `{"graphHidden":false,"nextVisible":false,"nodeCount":2,"edgeCount":1,"metaText":"2 runs"}` {
		t.Fatalf("unexpected linear prompt graph state: %s", linState)
	}

	// Verify original step with multiple background tasks renders the graph at the top instead of prev/next links.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + origShare})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('sessiongraph') && !document.getElementById('sessiongraph').hidden`)

	graphStateRaw := evalJS(t, ws, `(function(){
		var g = document.getElementById('sessiongraph');
		var nav = document.getElementById('sessionnav');
		var line = document.getElementById('sessionline');
		var meta = document.getElementById('sessiongraphmeta');
		var nodes = Array.prototype.slice.call(g.querySelectorAll('a.sg-node'));
		var edges = g.querySelectorAll('svg.sg-svg path.sg-edge');
		var rects = nodes.map(function(n){
			var r = n.getBoundingClientRect();
			return {
				id: n.getAttribute('data-step-id'),
				bg: n.getAttribute('data-background') === 'true',
				current: n.getAttribute('aria-current') === 'step',
				href: n.getAttribute('href'),
				kind: n.querySelector('.sg-kind') ? n.querySelector('.sg-kind').textContent : '',
				hasRunDot: !!n.querySelector('.run-dot'),
				left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height
			};
		});
		var overlaps = 0;
		for (var i = 0; i < rects.length; i++) {
			for (var j = i + 1; j < rects.length; j++) {
				var a = rects[i], b = rects[j];
				if (a.left < b.right - 1 && a.right > b.left + 1 && a.top < b.bottom - 1 && a.bottom > b.top + 1) {
					overlaps++;
				}
			}
		}
		return JSON.stringify({
			navHidden: nav.hidden,
			prevHidden: document.getElementById('prevprompt').hidden,
			nextHidden: document.getElementById('nextprompt').hidden,
			lineHidden: line.hidden,
			metaText: meta ? meta.textContent : '',
			nodeCount: nodes.length,
			edgeCount: edges.length,
			overlaps: overlaps,
			rects: rects
		});
	})()`)
	var gs struct {
		NavHidden  bool   `json:"navHidden"`
		PrevHidden bool   `json:"prevHidden"`
		NextHidden bool   `json:"nextHidden"`
		LineHidden bool   `json:"lineHidden"`
		MetaText   string `json:"metaText"`
		NodeCount  int    `json:"nodeCount"`
		EdgeCount  int    `json:"edgeCount"`
		Overlaps   int    `json:"overlaps"`
		Rects      []struct {
			ID        string  `json:"id"`
			Bg        bool    `json:"bg"`
			Current   bool    `json:"current"`
			Href      string  `json:"href"`
			Kind      string  `json:"kind"`
			HasRunDot bool    `json:"hasRunDot"`
			Width     float64 `json:"width"`
			Height    float64 `json:"height"`
		} `json:"rects"`
	}
	if err := json.Unmarshal([]byte(graphStateRaw), &gs); err != nil {
		t.Fatalf("decode graph state: %v\n%s", err, graphStateRaw)
	}
	if !gs.NavHidden || !gs.PrevHidden || !gs.NextHidden || !gs.LineHidden {
		t.Fatalf("expected prev/next prompt links and flat sessionline hidden when graph active: %+v", gs)
	}
	if gs.NodeCount != 5 || gs.EdgeCount != 4 {
		t.Fatalf("expected 5 graph nodes and 4 edges, got %d nodes, %d edges: %s", gs.NodeCount, gs.EdgeCount, graphStateRaw)
	}
	if gs.Overlaps != 0 {
		t.Fatalf("expected 0 overlapping graph nodes, got %d: %s", gs.Overlaps, graphStateRaw)
	}
	if !strings.Contains(gs.MetaText, "3 background tasks") || !strings.Contains(gs.MetaText, "1 running") {
		t.Fatalf("unexpected graph meta badge %q", gs.MetaText)
	}
	foundSubRunning := false
	foundBg1 := false
	for _, r := range gs.Rects {
		if r.Href == "/s/"+bgShare2 && r.Kind == "SUBAGENT" && r.HasRunDot {
			foundSubRunning = true
		}
		if r.Href == "/s/"+bgShare1 && r.Kind == "BG CMD" {
			foundBg1 = true
		}
	}
	if !foundSubRunning || !foundBg1 {
		t.Fatalf("missing expected background task nodes in graph: %s", graphStateRaw)
	}
	if shotDir != "" {
		writeBGShot(t, ws, filepath.Join(shotDir, "step-background-graph.png"))
	}

	// Click into the subagent node from the graph and verify navigation + heading + current highlight.
	evalJS(t, ws, `document.querySelector('a.sg-node[href="/s/`+bgShare2+`"]').click()`)
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `location.pathname === '/s/`+bgShare2+`' && document.getElementById('sessiongraph') && !document.getElementById('sessiongraph').hidden`)
	subViewState := evalJS(t, ws, `JSON.stringify({
		heading: document.getElementById('promptheading').textContent,
		currentHref: document.querySelector('a.sg-node.is-current') ? document.querySelector('a.sg-node.is-current').getAttribute('href') : ''
	})`)
	if subViewState != `{"heading":"Subagent task","currentHref":"/s/`+bgShare2+`"}` {
		t.Fatalf("unexpected subagent step graph state: %s", subViewState)
	}

	// Verify /app/steps filter buttons in Chrome.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('li.step-card').length === 7`)

	evalJS(t, ws, `document.querySelector('.type-seg a[href*="kind=background"]').click()`)
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `location.search.indexOf('kind=background') >= 0 && document.querySelectorAll('li.step-card').length === 3`)
	bgCardsCheck := evalJS(t, ws, `Array.prototype.every.call(document.querySelectorAll('li.step-card'), function(li){ return li.getAttribute('data-background') === 'true' && !!li.querySelector('.chip-bg'); })`)
	if bgCardsCheck != "true" {
		t.Fatalf("expected all filtered background cards to carry data-background=true and .chip-bg, got %s", bgCardsCheck)
	}
	if shotDir != "" {
		writeBGShot(t, ws, filepath.Join(shotDir, "steps-filter-background.png"))
	}

	evalJS(t, ws, `document.querySelector('.type-seg a[href*="kind=prompts"]').click()`)
	time.Sleep(250 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `location.search.indexOf('kind=prompts') >= 0 && document.querySelectorAll('li.step-card').length === 4`)
	fgCardsCheck := evalJS(t, ws, `Array.prototype.every.call(document.querySelectorAll('li.step-card'), function(li){ return !li.hasAttribute('data-background'); })`)
	if fgCardsCheck != "true" {
		t.Fatalf("expected prompts filter to exclude all background cards, got %s", fgCardsCheck)
	}
}

func TestRunsWithoutHumanPromptAreBackgroundTasksInViewerAndFilters(t *testing.T) {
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

	// 1. Seed a foreground prompt run ("push"), finalize it, then emit an OTel tool-call/thought/reply run
	//    with NO human prompt (reproduces /s/b44a18fd9d26034a08ad4e79a45329af?event=all), followed by a second
	//    foreground prompt run ("Create a gemini branch, push and merge") in the same session.
	fg1Res := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"session_id":"gemini-agent-4b5e319e","session_title":"Start Text View Default","prompt":"push"}`, testToken)
	var fg1 contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, fg1Res)), &fg1); err != nil {
		t.Fatal(err)
	}
	postJSON(t, ts, http.MethodPost, "/runs/"+fg1.RunID+"/commands", `{"command":"git push","started_at":"2026-11-22T22:58:14Z"}`, testToken).Body.Close()
	postJSON(t, ts, http.MethodPost, "/runs/"+fg1.RunID+"/finalize", `{"outcome":"completed"}`, testToken).Body.Close()

	// Emit OTel PreToolUse + PostToolUse + afterAgentThought + afterAgentResponse WITHOUT any UserPromptSubmit.
	otlpNoPrompt := `{"resourceSpans":[{"resource":{"attributes":[` +
		`{"key":"step23.session_id","value":{"stringValue":"gemini-agent-4b5e319e"}},` +
		`{"key":"step23.session_title","value":{"stringValue":"Start Text View Default"}},` +
		`{"key":"gen_ai.client.name","value":{"stringValue":"gemini"}}` +
		`]},"scopeSpans":[{"spans":[` +
		`{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"1111111111111111","name":"gen_ai.client.hook.PreToolUse","startTimeUnixNano":"1795388496000000000","endTimeUnixNano":"1795388496010000000","attributes":[{"key":"gen_ai.client.hook.event","value":{"stringValue":"PreToolUse"}},{"key":"gen_ai.tool.name","value":{"stringValue":"run_command"}},{"key":"gen_ai.tool.call.arguments","value":{"stringValue":"{\"CommandLine\":\"git branch -vv\"}"}}]},` +
		`{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"2222222222222222","name":"gen_ai.client.hook.PostToolUse","startTimeUnixNano":"1795388499000000000","endTimeUnixNano":"1795388500000000000","attributes":[{"key":"gen_ai.client.hook.event","value":{"stringValue":"PostToolUse"}},{"key":"gen_ai.tool.name","value":{"stringValue":"run_command"}},{"key":"gen_ai.tool.call.result","value":{"stringValue":"Command exited with code 0."}}]},` +
		`{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"3333333333333333","name":"gen_ai.client.hook.afterAgentThought","startTimeUnixNano":"1795388512000000000","endTimeUnixNano":"1795388513000000000","attributes":[{"key":"gen_ai.client.hook.event","value":{"stringValue":"afterAgentThought"}},{"key":"gen_ai.output.messages","value":{"stringValue":"Checking branch convention."}}]},` +
		`{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"4444444444444444","name":"gen_ai.client.hook.afterAgentResponse","startTimeUnixNano":"1795388560000000000","endTimeUnixNano":"1795388561000000000","attributes":[{"key":"gen_ai.client.hook.event","value":{"stringValue":"afterAgentResponse"}},{"key":"gen_ai.output.messages","value":{"stringValue":"Created, pushed, and merged branch."}}]}` +
		`]}]}]}`
	otlpRes := postOTLP(t, ts, testToken, "application/json", []byte(otlpNoPrompt))
	if otlpRes.code != http.StatusOK {
		t.Fatalf("otlp export %d: %s", otlpRes.code, otlpRes.body)
	}
	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	noPromptRun, err := srv.accounts.LatestSessionRun(ctx, ownerP.OrgID, testOwner, "gemini-agent-4b5e319e")
	if err != nil {
		t.Fatal(err)
	}
	if !noPromptRun.IsBackground || noPromptRun.Prompt != "" || noPromptRun.PreviousRunID != fg1.RunID {
		t.Fatalf("noPromptRun = %+v, want IsBackground=true, Prompt=\"\", PreviousRunID=%q", noPromptRun, fg1.RunID)
	}
	postJSON(t, ts, http.MethodPost, "/runs/"+noPromptRun.ID+"/finalize", `{"outcome":"completed"}`, testToken).Body.Close()

	// Follow-up foreground prompt in the same session links to fg1 (skipping noPromptRun).
	fg2Res := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"session_id":"gemini-agent-4b5e319e","prompt":"Create a gemini branch, push and merge"}`, testToken)
	var fg2 contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, fg2Res)), &fg2); err != nil {
		t.Fatal(err)
	}
	postJSON(t, ts, http.MethodPost, "/runs/"+fg2.RunID+"/commands", `{"command":"gh pr merge 55 --merge","started_at":"2026-11-22T23:02:24Z"}`, testToken).Body.Close()
	postJSON(t, ts, http.MethodPost, "/runs/"+fg2.RunID+"/finalize", `{"outcome":"completed"}`, testToken).Body.Close()

	fg2Meta, err := srv.accounts.GetRun(ctx, ownerP, fg2.RunID)
	if err != nil || fg2Meta.IsBackground || fg2Meta.PreviousRunID != fg1.RunID {
		t.Fatalf("fg2Meta = %+v, err=%v; want IsBackground=false, PreviousRunID=%q", fg2Meta, err, fg1.RunID)
	}

	// Verify /app/steps?kind=prompts excludes noPromptRun while /app/steps?kind=background includes it.
	fgList, err := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{Mine: true, Kind: "prompts", Limit: 20})
	if err != nil || len(fgList) != 2 {
		t.Fatalf("Kind=prompts got %d runs (%+v), want 2", len(fgList), fgList)
	}
	bgList, err := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{Mine: true, Kind: "background", Limit: 20})
	if err != nil || len(bgList) != 1 || bgList[0].ID != noPromptRun.ID {
		t.Fatalf("Kind=background got %+v, want [%s]", bgList, noPromptRun.ID)
	}

	// Verify /s/<share>.json and /s/<share>?event=all in Chrome render "Background task" heading, hide empty #prompttext, and show BG pill.
	shRes := postJSON(t, ts, http.MethodPost, "/runs/"+noPromptRun.ID+"/share", `{}`, testToken)
	var sh contract.ShareResponse
	if err := json.Unmarshal([]byte(readBody(t, shRes)), &sh); err != nil {
		t.Fatal(err)
	}
	var stepDoc contract.StepDocument
	if err := decodeJSON(t, sessionReq(t, http.MethodGet, ts.URL+"/s/"+sh.ShareID+".json", "", testOwner), &stepDoc); err != nil {
		t.Fatal(err)
	}
	if !stepDoc.IsBackground {
		t.Fatalf("expected stepDoc.IsBackground=true, got %+v", stepDoc)
	}
	chromeArgs := devToolsLoopbackArgs()
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	setChromeWindow(t, port, ws, 1280, 900)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + sh.ShareID + "?event=all"})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('promptcard') && !document.getElementById('promptcard').hidden`)

	viewState := evalJS(t, ws, `JSON.stringify({
		heading: document.getElementById('promptheading').textContent,
		promptTextHidden: document.getElementById('prompttext').hidden,
		currentBgNode: !!(document.querySelector('#sessiongraph a.sg-node.is-bg[aria-current="step"]'))
	})`)
	if viewState != `{"heading":"Background task","promptTextHidden":true,"currentBgNode":true}` {
		t.Fatalf("unexpected promptless step viewer state: %s", viewState)
	}
}

func writeBGShot(t *testing.T, wsURL, dest string) {
	t.Helper()
	raw := cdpResult(t, wsURL, "Page.captureScreenshot", map[string]any{"format": "png"})
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		t.Fatalf("screenshot %s: %s", dest, raw)
	}
	buf, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}
