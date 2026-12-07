package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pgtest"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStepsPageSearchPerUserAndTeam(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		DatabaseURL: pgtest.RuntimeDSN(t, "step23_apifind"),
		OwnerEmail:  testOwner, Team: testMember, ServeMCP: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	member, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	tm, err := srv.accounts.CreateTeam(ctx, owner, "Core")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, owner, tm.ID, owner.Email); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, owner, tm.ID, member.Email); err != nil {
		t.Fatal(err)
	}
	ownerWrite, _, err := srv.accounts.CreateKey(ctx, owner, "owner-w", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	memberWrite, _, err := srv.accounts.CreateKey(ctx, member, "member-w", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	makeStep := func(key, name, prompt string, team bool) (string, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"run_name": name, "screen_w": 100, "screen_h": 80, "scale": 1, "prompt": prompt})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var created contract.CreateRunResponse
		if err := decode(t, res, &created); err != nil {
			t.Fatal(err)
		}
		sreq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+created.RunID+"/share", strings.NewReader("{}"))
		sreq.Header.Set("Authorization", "Bearer "+key)
		sres, err := http.DefaultClient.Do(sreq)
		if err != nil {
			t.Fatal(err)
		}
		var shared contract.ShareResponse
		if err := decode(t, sres, &shared); err != nil {
			t.Fatal(err)
		}
		if team {
			who := testOwner
			if key == memberWrite {
				who = testMember
			}
			p1 := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"visibility":"team"}`, who)
			p1.Body.Close()
			p2 := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"discoverability":"team"}`, who)
			p2.Body.Close()
		}
		return created.RunID, shared.ShareID
	}

	ownerRun, ownerShare := makeStep(ownerWrite, "Owner checkout", "Fix the checkout tax calculation", true)
	memberTeamRun, memberTeamShare := makeStep(memberWrite, "Member deploy", "Audit the staging ingress rules", true)
	memberPrivRun, memberPrivShare := makeStep(memberWrite, "Member draft", "Audit the private salary sheet", false)

	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "ev-prompt", RunID: ownerRun, Kind: "user_prompt", Ts: "2026-06-01T00:00:01Z", TsUnix: 1, Text: "Follow up on stripe_invoice_sync"},
		{ID: "ev-resp", RunID: ownerRun, Kind: "assistant_response", Ts: "2026-06-01T00:00:02Z", TsUnix: 2, Text: "Updated tax_rounding.go to round half-even"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, member, tenant.CommandInput{
		RunID: memberTeamRun, Command: "kubectl describe ingress api-gateway", Cwd: "/ops", StartedAt: "2026-06-01T00:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, member, tenant.CommandInput{
		RunID: memberPrivRun, Command: "cat /tmp/private-notes", Cwd: "/tmp", StartedAt: "2026-06-01T00:02:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	// Per-user (mine) search finds the caller's own response text and carries ?q= onto step links.
	mineResp := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&q=tax_rounding", "", testOwner)
	mineBody := readBody(t, mineResp)
	if !strings.Contains(mineBody, "/s/"+ownerShare+"?q=tax_rounding") || !strings.Contains(mineBody, "<mark>tax_rounding</mark>.go") || !strings.Contains(mineBody, "Response") {
		t.Fatalf("mine response search: %s", mineBody)
	}

	// Prompts-only skips assistant responses, while still matching both run prompts and hook user_prompt events.
	promptsSkip := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&q=tax_rounding&in=prompts", "", testOwner)
	if strings.Contains(readBody(t, promptsSkip), ownerShare) {
		t.Fatal("prompts-only matched an assistant response")
	}
	promptsHit := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&q=stripe_invoice&in=prompts", "", testOwner)
	promptsHitBody := readBody(t, promptsHit)
	if !strings.Contains(promptsHitBody, ownerShare) || !strings.Contains(promptsHitBody, "User prompt") {
		t.Fatalf("prompts-only user_prompt hit: %s", promptsHitBody)
	}

	// Team search finds both teammates' shared steps and never exposes a teammate's private step.
	teamAudit := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=team&q=Audit&in=prompts", "", testOwner)
	teamAuditBody := readBody(t, teamAudit)
	if !strings.Contains(teamAuditBody, memberTeamShare) || strings.Contains(teamAuditBody, memberPrivShare) {
		t.Fatalf("team prompt search: %s", teamAuditBody)
	}

	// Entering a teammate's email in author from default view scopes to their shared team steps.
	byTeammate := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?q=kubectl+gateway&author="+testMember, "", testOwner)
	byTeammateBody := readBody(t, byTeammate)
	if !strings.Contains(byTeammateBody, memberTeamShare) || strings.Contains(byTeammateBody, ownerShare) || strings.Contains(byTeammateBody, memberPrivShare) {
		t.Fatalf("per-teammate search: %s", byTeammateBody)
	}

	// /app/steps/{id}?q=... forwards the query to /s/{share}?q=... for in-memory viewer search.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	openReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/steps/"+ownerRun+"?q=tax_rounding", nil)
	openReq.AddCookie(stepCookie(testOwner))
	openRes, err := noFollow.Do(openReq)
	if err != nil {
		t.Fatal(err)
	}
	openRes.Body.Close()
	if loc := openRes.Header.Get("Location"); loc != "/s/"+ownerShare+"?q=tax_rounding" {
		t.Fatalf("openStep redirect %q", loc)
	}

	// MCP list_steps supports prompts_only alongside query, team, and author.
	mcpPrompts := mcpCall(t, ts.URL, ownerWrite, "list_steps", map[string]any{"team": true, "author": testMember, "query": "ingress", "prompts_only": true})
	if mcpPrompts.IsError || !strings.Contains(textOfMCP(mcpPrompts), "1 steps") {
		t.Fatalf("mcp prompts_only %+v %s", mcpPrompts, textOfMCP(mcpPrompts))
	}
	mcpCmdOnly := mcpCall(t, ts.URL, ownerWrite, "list_steps", map[string]any{"team": true, "author": testMember, "query": "kubectl", "prompts_only": true})
	if mcpCmdOnly.IsError || !strings.Contains(textOfMCP(mcpCmdOnly), "0 steps") {
		t.Fatalf("mcp prompts_only should skip command %+v %s", mcpCmdOnly, textOfMCP(mcpCmdOnly))
	}
}

func TestHighlightExcerpt(t *testing.T) {
	long := strings.Repeat("alpha ", 30) + "target_function(42) " + strings.Repeat("omega ", 40)
	segs := highlight(long, searchNeedles("target_func"))
	if len(segs) == 0 || !strings.HasPrefix(segs[0].Text, "…") {
		t.Fatalf("expected leading ellipsis: %+v", segs)
	}
	marked := ""
	for _, s := range segs {
		if s.Mark {
			marked += "[" + s.Text + "]"
		}
	}
	if !strings.Contains(marked, "[target_func]") {
		t.Fatalf("marked %q in %+v", marked, segs)
	}

	// Exact quoted word marks exact boundary only (never "taxation" or "syntax").
	exactSegs := highlight("Updated taxation and syntax for tax calculation", searchNeedles(`"tax"`))
	var exactMarked []string
	for _, s := range exactSegs {
		if s.Mark {
			exactMarked = append(exactMarked, s.Text)
		}
	}
	if len(exactMarked) != 1 || exactMarked[0] != "tax" {
		t.Fatalf("exact word highlight got %v from %+v", exactMarked, exactSegs)
	}

	// Exact quoted phrase marks one contiguous span and ignores negated terms.
	phraseSegs := highlight("Fix checkout tax calculation and skip taxation", searchNeedles(`"checkout tax" -taxation`))
	var phraseMarked []string
	for _, s := range phraseSegs {
		if s.Mark {
			phraseMarked = append(phraseMarked, s.Text)
		}
	}
	if len(phraseMarked) != 1 || phraseMarked[0] != "checkout tax" {
		t.Fatalf("exact phrase highlight got %v from %+v", phraseMarked, phraseSegs)
	}

	// Case-sensitive match highlights exact case only.
	caseSegs := highlight("error vs Error vs ERROR", searchNeedles(`case:"Error"`))
	var caseMarked []string
	for _, s := range caseSegs {
		if s.Mark {
			caseMarked = append(caseMarked, s.Text)
		}
	}
	if len(caseMarked) != 1 || caseMarked[0] != "Error" {
		t.Fatalf("case-sensitive highlight got %v from %+v", caseMarked, caseSegs)
	}

	// Field-scoped needles highlight only needles applicable to the hit's field.
	scopedView := newSearchHitView(tenant.SearchHit{Kind: "prompt", Field: "prompt", Text: "Use read_file to inspect checkout"}, `prompt:checkout tool:read_file`)
	if scopedView == nil {
		t.Fatal("expected non-nil scoped searchHitView")
	}
	var scopedMarked []string
	for _, s := range scopedView.Segs {
		if s.Mark {
			scopedMarked = append(scopedMarked, s.Text)
		}
	}
	if len(scopedMarked) != 1 || scopedMarked[0] != "checkout" {
		t.Fatalf("scoped highlight should only mark checkout in prompt hit, got %v", scopedMarked)
	}
}

func TestSessionsAndRunsSearchHighlightAndSyntax(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// Session A: two runs with distinct hits (prompt + tool/command).
	r1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"run_name": "Checkout tax turn 1",
		"session_id": "sess-tax-exact",
		"session_title": "Checkout Tax Engine",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "feat/search-syntax",
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"prompt": "Fix the checkout tax calculation for EU invoices"
	}`)
	var r1 contract.CreateRunResponse
	if err := decodeJSON(t, r1Res, &r1); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "st-1", RunID: r1.RunID, Kind: "assistant_response", Ts: "2026-07-10T00:00:01Z", TsUnix: 1, Text: "Patched tax_rounding.go with exact half-even rounding"},
		{ID: "st-2", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-07-10T00:00:02Z", TsUnix: 2, ToolName: "read_file", Args: `{"path":"internal/tax_rounding.go"}`},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	r2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"run_name": "Checkout tax turn 2",
		"session_id": "sess-tax-exact",
		"previous_step": "`+r1.RunID+`",
		"session_title": "Checkout Tax Engine",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "feat/search-syntax",
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"prompt": "Verify checkout tax unit tests"
	}`)
	var r2 contract.CreateRunResponse
	if err := decodeJSON(t, r2Res, &r2); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: r2.RunID, Command: "go test ./internal/tax/... -run TestCheckoutTax", Cwd: "/workspace", StartedAt: "2026-07-10T00:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Session B: contains "checkout taxation" (prefix match, NOT exact "checkout tax").
	r3Res := authed(t, ts, http.MethodPost, "/runs", `{
		"run_name": "Taxation docs",
		"session_id": "sess-taxation-only",
		"session_title": "Taxation Documentation",
		"git_repo": "KonradJanica/docs",
		"git_branch": "main",
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"prompt": "Update checkout taxation documentation"
	}`)
	var r3 contract.CreateRunResponse
	if err := decodeJSON(t, r3Res, &r3); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r3.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 1. /app/sessions with exact phrase `"checkout tax"` matches ONLY sess-tax-exact and highlights <mark>checkout tax</mark>!
	sessExactRes := sessionReq(t, http.MethodGet, ts.URL+`/app/sessions?q=%22checkout+tax%22`, "", testOwner)
	sessExactBody := readBody(t, sessExactRes)
	if sessExactRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/sessions status=%d", sessExactRes.StatusCode)
	}
	if !strings.Contains(sessExactBody, "sess-tax-exact") || strings.Contains(sessExactBody, "sess-taxation-only") {
		t.Fatalf("exact phrase search on /app/sessions failed:\n%s", sessExactBody)
	}
	if !strings.Contains(sessExactBody, `class="search-hit session-search-hit"`) || !strings.Contains(sessExactBody, `<mark>checkout tax</mark>`) {
		t.Fatalf("expected highlighted .search-hit with <mark>checkout tax</mark> on /app/sessions:\n%s", sessExactBody)
	}
	// Multi-run session also shows per-run .session-run-hit highlights on preview runs!
	if !strings.Contains(sessExactBody, `class="session-run-hit"`) {
		t.Fatalf("expected per-run .session-run-hit highlights for multi-run session:\n%s", sessExactBody)
	}
	// Search syntax help popover is rendered on /app/sessions.
	if !strings.Contains(sessExactBody, `class="search-syntax-pop"`) {
		t.Fatalf("expected search syntax guide on /app/sessions")
	}

	// 2. /app/sessions JSON includes search_hit when searching.
	jsonReq, _ := http.NewRequest(http.MethodGet, ts.URL+`/app/sessions?q=tool:read_file`, nil)
	jsonReq.Header.Set("Accept", "application/json")
	jsonReq.AddCookie(stepCookie(testOwner))
	jsonRes, err := http.DefaultClient.Do(jsonReq)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Count    int             `json:"count"`
		Sessions []listedSession `json:"sessions"`
	}
	if err := decodeJSON(t, jsonRes, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || payload.Sessions[0].SessionID != "sess-tax-exact" || payload.Sessions[0].SearchHit == nil {
		t.Fatalf("expected 1 session with search_hit for tool:read_file, got %+v", payload)
	}
	if payload.Sessions[0].SearchHit.Label != "Tool call · tool" {
		t.Fatalf("unexpected search_hit label: %+v", payload.Sessions[0].SearchHit)
	}

	// 3. /app/sessions supports in=prompts scope and negation (`checkout -documentation`).
	promptsSkip := sessionReq(t, http.MethodGet, ts.URL+`/app/sessions?q=tax_rounding&in=prompts`, "", testOwner)
	if strings.Contains(readBody(t, promptsSkip), "sess-tax-exact") {
		t.Fatal("/app/sessions in=prompts matched assistant response")
	}
	negRes := sessionReq(t, http.MethodGet, ts.URL+`/app/sessions?q=checkout+-documentation`, "", testOwner)
	negBody := readBody(t, negRes)
	if !strings.Contains(negBody, "sess-tax-exact") || strings.Contains(negBody, "sess-taxation-only") {
		t.Fatalf("negated query on /app/sessions failed:\n%s", negBody)
	}

	// 4. /app/runs with exact phrase `"checkout tax"` matches ONLY the 2 exact runs (not Taxation docs) and renders .search-hit + syntax guide.
	runsExactRes := sessionReq(t, http.MethodGet, ts.URL+`/app/runs?q=%22checkout+tax%22`, "", testOwner)
	runsExactBody := readBody(t, runsExactRes)
	if !strings.Contains(runsExactBody, r1.RunID) || !strings.Contains(runsExactBody, r2.RunID) || strings.Contains(runsExactBody, r3.RunID) {
		t.Fatalf("exact phrase search on /app/runs failed:\n%s", runsExactBody)
	}
	if !strings.Contains(runsExactBody, `<mark>checkout tax</mark>`) || !strings.Contains(runsExactBody, `class="search-syntax-pop"`) {
		t.Fatalf("expected <mark>checkout tax</mark> and syntax guide on /app/runs")
	}

	// 5. /app/sessions/{id}?q=... highlights matching runs on the session detail page while keeping Copy URL clean.
	detailRes := sessionReq(t, http.MethodGet, ts.URL+`/app/sessions/sess-tax-exact?q=%22checkout+tax%22`, "", testOwner)
	detailBody := readBody(t, detailRes)
	if detailRes.StatusCode != http.StatusOK {
		t.Fatalf("session detail status=%d", detailRes.StatusCode)
	}
	if !strings.Contains(detailBody, `class="session-detail-query-bar"`) || !strings.Contains(detailBody, `<mark>checkout tax</mark>`) {
		t.Fatalf("expected highlighted hits on session detail page:\n%s", detailBody)
	}
}

func TestStepViewerInMemorySearchInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	res := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Checkout timeout fix","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Investigate the needle_token timeout in checkout"}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, res, &created); err != nil {
		t.Fatal(err)
	}
	up1 := postFrame(t, ts, created.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-10T10:00:00Z",
		X: 420, Y: 260, WindowTitle: "Storefront", App: "Chrome", URL: "http://127.0.0.1/home", Button: intPtr(1),
	}, false)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Storefront", 420, 260))
	up2 := postFrame(t, ts, created.RunID, contract.Frame{
		Seq: 2, Trigger: contract.TriggerKey, Ts: "2026-11-10T10:00:02Z",
		X: 640, Y: 420, WindowTitle: "Checkout", App: "Chrome", URL: "http://127.0.0.1/checkout", Description: "saw needle_token retry",
	}, false)
	putPNG(t, up2.UploadURL, gridLabeled(t, "Checkout retry", 640, 420))

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: created.RunID, Command: "grep -rn needle_token internal/checkout", Cwd: "/workspace", StartedAt: "2026-11-10T10:00:03Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "te-thought", RunID: created.RunID, Kind: "thought", Ts: "2026-11-10T10:00:04Z", TsUnix: time.Date(2026, 11, 10, 10, 0, 4, 0, time.UTC).UnixNano(), Text: "The retry loop drops needle_token on timeout"},
	}); err != nil {
		t.Fatal(err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	p1 := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"team"}`, testOwner)
	p1.Body.Close()
	p2 := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"discoverability":"team"}`, testOwner)
	p2.Body.Close()
	cmt := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments", `{"text":"Confirmed needle_token fix in staging"}`, testOwner)
	cmt.Body.Close()

	liveCDP := os.Getenv("STEP23_CDP_DEMO") == "1"
	chromeArgs := []string{"--force-device-scale-factor=1", "--window-size=1440,920"}
	if liveCDP {
		chromeArgs = append(chromeArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	clickSel := func(sel string) {
		raw := evalJS(t, ws, `JSON.stringify((function(){ var el = document.querySelector(`+strconv.Quote(sel)+`); if (!el) return null; if (el.scrollIntoView) el.scrollIntoView({block: "center"}); var r = el.getBoundingClientRect(); return {x: Math.round(r.left + r.width/2), y: Math.round(r.top + r.height/2)}; })())`)
		var pt struct{ X, Y float64 }
		if json.Unmarshal([]byte(raw), &pt) == nil && pt.X > 0 && pt.Y > 0 {
			cdpCall(t, ws, "Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": pt.X, "y": pt.Y, "button": "left", "clickCount": 1})
			cdpCall(t, ws, "Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": pt.X, "y": pt.Y, "button": "left", "clickCount": 1})
		}
	}
	pauseShot := func(name string) {
		if liveCDP {
			time.Sleep(1100 * time.Millisecond)
		}
		saveFull(t, ws, name)
	}

	// 1. Step list search page with highlighted hit excerpt and scope selector.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps?view=team&q=needle_token"})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector(".search-hit mark") !== null`)
	pauseShot("search-steps-list.png")

	// 2. Opening viewer with ?q=needle_token highlights prompt + timeline + comments and opens on the first matching moment (#2).
	if liveCDP {
		clickSel(".sheet-card")
		time.Sleep(250 * time.Millisecond)
	} else {
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID + "?q=needle_token"})
	}
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && document.getElementById("searchcount") && !document.getElementById("searchcount").hidden`)
	pauseShot("search-viewer-grid.png")

	state := evalJS(t, ws, `JSON.stringify({
		index: window.__step.index,
		count: document.getElementById("searchcount").textContent,
		promptMarks: document.querySelectorAll("#prompttext mark").length,
		threadMarks: document.querySelectorAll("#thread mark").length,
		markerMatches: document.querySelectorAll("#markers .marker-bar.is-match").length
	})`)
	var got struct {
		Index         int    `json:"index"`
		Count         string `json:"count"`
		PromptMarks   int    `json:"promptMarks"`
		ThreadMarks   int    `json:"threadMarks"`
		MarkerMatches int    `json:"markerMatches"`
	}
	if err := json.Unmarshal([]byte(state), &got); err != nil {
		t.Fatal(err)
	}
	// Matches: prompt (1) + frame #2 (2) + command (3) + thought (4) + comment (5); opens at first matching moment (index 1 -> pos 2/5).
	if got.Index != 1 || got.Count != "2 / 5" || got.PromptMarks != 1 || got.ThreadMarks != 1 || got.MarkerMatches != 3 {
		t.Fatalf("initial viewer search state: %+v", got)
	}

	// 3. Stepping nextMatch moves to the command moment and highlights <mark> in #command.
	if liveCDP {
		clickSel("#searchnext")
		time.Sleep(150 * time.Millisecond)
	} else {
		evalJS(t, ws, `window.__step.nextMatch(); "ok"`)
	}
	cmdMark := evalJS(t, ws, `document.querySelector("#command mark") ? document.querySelector("#command mark").textContent : ""`)
	if cmdMark != "needle_token" {
		t.Fatalf("command stage highlight %q", cmdMark)
	}
	pauseShot("search-viewer-cmd.png")

	// 4. Switching to Text view filters #textlist to the 3 matching timeline moments with <mark> highlights.
	if liveCDP {
		clickSel("#mode-text")
		time.Sleep(150 * time.Millisecond)
	} else {
		evalJS(t, ws, `window.__step.setView("text"); "ok"`)
	}
	textState := evalJS(t, ws, `JSON.stringify({
		entries: document.querySelectorAll("#textlist .text-entry").length,
		marks: document.querySelectorAll("#textlist mark").length,
		filterVal: document.getElementById("textfilter").value
	})`)
	var tsGot struct {
		Entries   int    `json:"entries"`
		Marks     int    `json:"marks"`
		FilterVal string `json:"filterVal"`
	}
	if err := json.Unmarshal([]byte(textState), &tsGot); err != nil {
		t.Fatal(err)
	}
	if tsGot.Entries != 3 || tsGot.Marks < 3 || tsGot.FilterVal != "needle_token" {
		t.Fatalf("text view search state: %+v", tsGot)
	}
	pauseShot("search-viewer-text.png")

	// Clearing resets count and restores all 4 timeline moments.
	evalJS(t, ws, `document.getElementById("searchclear").click(); "ok"`)
	cleared := evalJS(t, ws, `JSON.stringify({
		hidden: document.getElementById("searchcount").hidden,
		entries: document.querySelectorAll("#textlist .text-entry").length
	})`)
	if cleared != `{"hidden":true,"entries":4}` {
		t.Fatalf("after clear: %s", cleared)
	}
}

func TestStepViewSearchGraphTagsAndNoIndexPrefixInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// Create a 2-step linear session on host alpha-mac.local and a separate run on beta-linux.local.
	res1 := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Linear turn 1","hostname":"alpha-mac.local","session_id":"sess-linear-tags","screen_w":1280,"screen_h":800,"scale":1,"prompt":"First linear prompt about billing"}`)
	var r1 contract.CreateRunResponse
	if err := decodeJSON(t, res1, &r1); err != nil {
		t.Fatal(err)
	}
	for seq := 1; seq <= 6; seq++ {
		up := postFrame(t, ts, r1.RunID, contract.Frame{
			Seq: seq, Trigger: contract.TriggerClick, Ts: time.Date(2026, 11, 20, 10, 0, seq, 0, time.UTC).Format(time.RFC3339),
			X: 400, Y: 300, WindowTitle: "Billing", App: "Chrome", Hostname: "alpha-mac.local",
		}, false)
		putPNG(t, up.UploadURL, gridLabeled(t, "Billing frame "+strconv.Itoa(seq), 400, 300))
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{
			ID: "te-lin-1", RunID: r1.RunID, Kind: "assistant_response",
			Ts: "2026-11-20T10:00:08Z", TsUnix: time.Date(2026, 11, 20, 10, 0, 8, 0, time.UTC).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "alpha-mac.local",
			Text: "Updated Stripe webhook handler with idempotency_token.",
		},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/finalize", `{}`).Body.Close()
	shRes1 := authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/share", `{}`)
	var sh1 contract.ShareResponse
	if err := decodeJSON(t, shRes1, &sh1); err != nil {
		t.Fatal(err)
	}

	res2 := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Linear turn 2","hostname":"alpha-mac.local","session_id":"sess-linear-tags","previous_step":"`+r1.RunID+`","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Second linear prompt verifying webhook"}`)
	var r2 contract.CreateRunResponse
	if err := decodeJSON(t, res2, &r2); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{
			ID: "te-lin-2", RunID: r2.RunID, Kind: "thought",
			Ts: "2026-11-20T10:01:02Z", TsUnix: time.Date(2026, 11, 20, 10, 1, 2, 0, time.UTC).UnixNano(),
			Harness: "claude-code", Model: "claude-sonnet-4-5", Hostname: "alpha-mac.local",
			Text: "Verifying linear session graph.",
		},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r2.RunID+"/finalize", `{}`).Body.Close()

	resOther := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Other host run","hostname":"beta-linux.local","session_id":"sess-other-host","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Unrelated Linux run"}`)
	var rOther contract.CreateRunResponse
	if err := decodeJSON(t, resOther, &rOther); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{
			ID: "te-other-1", RunID: rOther.RunID, Kind: "thought",
			Ts: "2026-11-20T10:02:00Z", TsUnix: time.Date(2026, 11, 20, 10, 2, 0, 0, time.UTC).UnixNano(),
			Harness: "codex", Model: "gpt-5", Hostname: "beta-linux.local",
			Text: "Linux worker run.",
		},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+rOther.RunID+"/finalize", `{}`).Body.Close()

	port, ws, logBuf := launchChrome(t, append([]string{"--force-device-scale-factor=1", "--window-size=1360,900"}, devToolsLoopbackArgs()...)...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + sh1.ShareID})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && document.getElementById("sessiongraph") && !document.getElementById("sessiongraph").hidden`)

	// 1. Verify bigger search bar, linear graph UI, clickable tags, no session visibility/discoverability pills, and no duplicate "conv:" chip in #sessioncontext.
	uiStateJSON := evalJS(t, ws, `(function(){
		var sb = document.getElementById("stepsearchbox").getBoundingClientRect();
		var visChip = document.getElementById("session-vis-chip");
		var discChip = document.getElementById("session-disc-chip");
		var ctxText = document.getElementById("sessioncontext") ? document.getElementById("sessioncontext").textContent : "";
		var metaText = document.getElementById("meta") ? document.getElementById("meta").textContent : "";
		var metaLinks = Array.prototype.map.call(document.querySelectorAll("#meta a.meta-filter-link"), function(a){ return a.getAttribute("href"); });
		var chipLinks = Array.prototype.map.call(document.querySelectorAll("#chips a.chip-tag-link"), function(a){ return a.getAttribute("href"); });
		var ctxLinks = Array.prototype.map.call(document.querySelectorAll("#sessioncontext a"), function(a){ return a.getAttribute("href"); });
		return JSON.stringify({
			searchWidth: Math.round(sb.width),
			searchHeight: Math.round(sb.height),
			graphNodes: document.querySelectorAll("#sessiongraph a.sg-node").length,
			graphEdges: document.querySelectorAll("#sessiongraph path.sg-edge").length,
			graphMeta: document.getElementById("sessiongraphmeta").textContent,
			hasVisChip: !!visChip,
			hasDiscChip: !!discChip,
			ctxText: ctxText,
			metaText: metaText,
			metaLinks: metaLinks,
			chipLinks: chipLinks,
			ctxLinks: ctxLinks
		});
	})()`)
	var uiState struct {
		SearchWidth  int      `json:"searchWidth"`
		SearchHeight int      `json:"searchHeight"`
		GraphNodes   int      `json:"graphNodes"`
		GraphEdges   int      `json:"graphEdges"`
		GraphMeta    string   `json:"graphMeta"`
		HasVisChip   bool     `json:"hasVisChip"`
		HasDiscChip  bool     `json:"hasDiscChip"`
		CtxText      string   `json:"ctxText"`
		MetaText     string   `json:"metaText"`
		MetaLinks    []string `json:"metaLinks"`
		ChipLinks    []string `json:"chipLinks"`
		CtxLinks     []string `json:"ctxLinks"`
	}
	if err := json.Unmarshal([]byte(uiStateJSON), &uiState); err != nil {
		t.Fatal(err)
	}
	if uiState.SearchWidth < 500 || uiState.SearchHeight < 42 {
		t.Fatalf("expected bigger search bar (>=500x42), got %dx%d", uiState.SearchWidth, uiState.SearchHeight)
	}
	if uiState.GraphNodes != 2 || uiState.GraphEdges != 1 || uiState.GraphMeta != "2 runs" {
		t.Fatalf("expected linear graph UI with 2 nodes, 1 edge, '2 runs', got %+v", uiState)
	}
	if uiState.HasVisChip || uiState.HasDiscChip || strings.Contains(uiState.CtxText, "session: ") {
		t.Fatalf("expected no session visibility/discoverability pills in #sessioncontext, got vis=%v disc=%v ctx=%q", uiState.HasVisChip, uiState.HasDiscChip, uiState.CtxText)
	}
	if strings.Contains(uiState.CtxText, "conv:") {
		t.Fatalf("expected #sessioncontext not to include duplicate conv: chip, got %q", uiState.CtxText)
	}

	// 2. Scroll down the page and press Cmd+F -> pins search bar to top of viewport without losing scroll position.
	pinnedJSON := evalJS(t, ws, `(function(){
		window.scrollTo(0, 500);
		var beforeY = window.scrollY;
		var ev = new KeyboardEvent("keydown", {key: "f", metaKey: true, bubbles: true, cancelable: true});
		document.dispatchEvent(ev);
		var box = document.getElementById("stepsearchbox");
		var cs = getComputedStyle(box);
		var rect = box.getBoundingClientRect();
		return JSON.stringify({
			pinnedClass: box.classList.contains("is-pinned"),
			pos: cs.position,
			top: Math.round(rect.top),
			focused: document.activeElement === document.getElementById("stepsearch"),
			closeVisible: !document.getElementById("searchclear").hidden,
			beforeY: Math.round(beforeY),
			afterY: Math.round(window.scrollY)
		});
	})()`)
	var pinned struct {
		PinnedClass  bool   `json:"pinnedClass"`
		Pos          string `json:"pos"`
		Top          int    `json:"top"`
		Focused      bool   `json:"focused"`
		CloseVisible bool   `json:"closeVisible"`
		BeforeY      int    `json:"beforeY"`
		AfterY       int    `json:"afterY"`
	}
	if err := json.Unmarshal([]byte(pinnedJSON), &pinned); err != nil {
		t.Fatal(err)
	}
	if !pinned.PinnedClass || pinned.Pos != "fixed" || pinned.Top < 8 || pinned.Top > 120 || !pinned.Focused || !pinned.CloseVisible || pinned.AfterY != pinned.BeforeY {
		t.Fatalf("Cmd+F should pin search bar to top of screen without jumping scroll: %+v", pinned)
	}
	// Escape unpins cleanly.
	unpinned := evalJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true, cancelable: true}));
		return String(!document.getElementById("stepsearchbox").classList.contains("is-pinned"));
	})()`)
	if unpinned != "true" {
		t.Fatalf("Escape did not unpin search bar: %s", unpinned)
	}

	// 3. Click "hostname" tag in #meta -> navigates to /app/runs?hostname=alpha-mac.local with only alpha-mac runs shown.
	evalJS(t, ws, `(function(){
		var a = document.querySelector('#meta a.meta-filter-link[href*="hostname=alpha-mac.local"]');
		if (a) a.click();
		return "ok";
	})()`)
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `location.pathname === "/app/runs" && location.search.indexOf("hostname=alpha-mac.local") >= 0`)
	runsFiltered := evalJS(t, ws, `JSON.stringify({
		cards: document.querySelectorAll(".step-card").length,
		titles: Array.prototype.map.call(document.querySelectorAll(".step-card .step-title"), function(el){ return el.textContent; }),
		hasIndexText: document.body.textContent.indexOf("Any feed index") >= 0
	})`)
	if runsFiltered != `{"cards":2,"titles":["Linear turn 2","Linear turn 1"],"hasIndexText":false}` {
		t.Fatalf("unexpected /app/runs?hostname=alpha-mac.local state: %s", runsFiltered)
	}

	// 4. Navigate back to step viewer and click session context hostname chip -> navigates to /app/sessions?hostname=alpha-mac.local.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + sh1.ShareID})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector('#sessioncontext a[href*="hostname=alpha-mac.local"]') !== null`)
	evalJS(t, ws, `document.querySelector('#sessioncontext a[href*="hostname=alpha-mac.local"]').click(); "ok"`)
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `location.pathname === "/app/sessions" && location.search.indexOf("hostname=alpha-mac.local") >= 0`)
	sessFiltered := evalJS(t, ws, `JSON.stringify({
		cards: document.querySelectorAll(".session-card").length,
		hasBeta: document.body.textContent.indexOf("sess-other-host") >= 0,
		hasIndexText: document.body.textContent.indexOf("Any feed index") >= 0
	})`)
	if sessFiltered != `{"cards":1,"hasBeta":false,"hasIndexText":false}` {
		t.Fatalf("unexpected /app/sessions?hostname=alpha-mac.local state: %s", sessFiltered)
	}
	time.Sleep(1100 * time.Millisecond)
}

func TestSessionsAndRunsSearchSyntaxInChrome(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	r1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"run_name": "Checkout tax fix",
		"session_id": "sess-ui-exact",
		"session_title": "Checkout Tax Engine",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "feat/search-ui",
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"prompt": "Fix the checkout tax calculation without touching checkout taxation docs"
	}`)
	var r1 contract.CreateRunResponse
	if err := decodeJSON(t, r1Res, &r1); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "ui-te-1", RunID: r1.RunID, Kind: "thought", Ts: "2026-11-22T10:00:01Z", TsUnix: time.Date(2026, 11, 22, 10, 0, 1, 0, time.UTC).UnixNano(), Text: "Checking checkout taxation edge case"},
		{ID: "ui-te-2", RunID: r1.RunID, Kind: "tool_call", Ts: "2026-11-22T10:00:02Z", TsUnix: time.Date(2026, 11, 22, 10, 0, 2, 0, time.UTC).UnixNano(), ToolName: "read_file", Args: `{"path":"internal/tax_rounding.go"}`},
		{ID: "ui-te-3", RunID: r1.RunID, Kind: "assistant_response", Ts: "2026-11-22T10:00:03Z", TsUnix: time.Date(2026, 11, 22, 10, 0, 3, 0, time.UTC).UnixNano(), Text: "Updated checkout tax rounding in tax_rounding.go"},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	sh1Res := authed(t, ts, http.MethodPost, "/runs/"+r1.RunID+"/share", `{}`)
	var sh1 contract.ShareResponse
	if err := decodeJSON(t, sh1Res, &sh1); err != nil {
		t.Fatal(err)
	}

	r2Res := authed(t, ts, http.MethodPost, "/runs", `{
		"run_name": "Checkout tax tests",
		"session_id": "sess-ui-exact",
		"previous_step": "`+r1.RunID+`",
		"session_title": "Checkout Tax Engine",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "feat/search-ui",
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"prompt": "Run checkout tax regression suite"
	}`)
	var r2 contract.CreateRunResponse
	if err := decodeJSON(t, r2Res, &r2); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: r2.RunID, Command: "go test ./internal/tax/...", Cwd: "/workspace", StartedAt: "2026-11-22T10:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	r3Res := authed(t, ts, http.MethodPost, "/runs", `{
		"run_name": "Taxation docs",
		"session_id": "sess-ui-taxation",
		"session_title": "Taxation Docs",
		"screen_w": 1280, "screen_h": 800, "scale": 1,
		"prompt": "Update checkout taxation documentation"
	}`)
	var r3 contract.CreateRunResponse
	if err := decodeJSON(t, r3Res, &r3); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "ui-te-4", RunID: r3.RunID, Kind: "tool_call", Ts: "2026-11-22T10:02:01Z", TsUnix: time.Date(2026, 11, 22, 10, 2, 1, 0, time.UTC).UnixNano(), ToolName: "write_file", Args: `{"path":"docs/taxation.md"}`},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+r3.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1", "--window-size=1440,920")
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. /app/sessions?q="checkout+tax" highlights hits on session card + preview runs and excludes "checkout taxation".
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + `/app/sessions?q=%22checkout+tax%22`})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector(".session-card .search-hit mark") !== null`)
	sessJSON := evalJS(t, ws, `JSON.stringify((function(){
		var cards = document.querySelectorAll(".session-card");
		var topMarks = Array.prototype.map.call(document.querySelectorAll(".session-search-hit mark"), function(m){ return m.textContent; });
		var runMarks = Array.prototype.map.call(document.querySelectorAll(".session-run-hit mark"), function(m){ return m.textContent; });
		var markBg = getComputedStyle(document.querySelector(".session-search-hit mark")).backgroundColor;
		var runMarkBg = document.querySelector(".session-run-hit mark") ? getComputedStyle(document.querySelector(".session-run-hit mark")).backgroundColor : "";
		var syn = document.querySelector("details.search-syntax-pop");
		if (syn) syn.open = true;
		return {
			cards: cards.length,
			topMarks: topMarks,
			runMarks: runMarks,
			markBg: markBg,
			runMarkBg: runMarkBg,
			hasSyntaxPop: !!(syn && syn.open),
			overflow: document.documentElement.scrollWidth > window.innerWidth + 2
		};
	})())`)
	var sessState struct {
		Cards        int      `json:"cards"`
		TopMarks     []string `json:"topMarks"`
		RunMarks     []string `json:"runMarks"`
		MarkBg       string   `json:"markBg"`
		RunMarkBg    string   `json:"runMarkBg"`
		HasSyntaxPop bool     `json:"hasSyntaxPop"`
		Overflow     bool     `json:"overflow"`
	}
	if err := json.Unmarshal([]byte(sessJSON), &sessState); err != nil {
		t.Fatal(err)
	}
	if sessState.Cards != 1 || len(sessState.TopMarks) != 1 || sessState.TopMarks[0] != "checkout tax" || len(sessState.RunMarks) < 2 || !sessState.HasSyntaxPop || sessState.Overflow || sessState.MarkBg != sessState.RunMarkBg {
		t.Fatalf("unexpected /app/sessions exact search UI state: %+v", sessState)
	}
	time.Sleep(1050 * time.Millisecond)

	// 2. /app/runs?layout=list&q="checkout+tax" highlights hits in list table too.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + `/app/runs?layout=list&q=%22checkout+tax%22`})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelector(".list-step-sub mark") !== null`)
	runsListJSON := evalJS(t, ws, `JSON.stringify({
		rows: document.querySelectorAll("tr.step-row").length,
		marks: Array.prototype.map.call(document.querySelectorAll(".list-step-sub mark"), function(m){ return m.textContent; }),
		hasSyntaxPop: !!document.querySelector("details.search-syntax-pop")
	})`)
	var runsListState struct {
		Rows         int      `json:"rows"`
		Marks        []string `json:"marks"`
		HasSyntaxPop bool     `json:"hasSyntaxPop"`
	}
	if err := json.Unmarshal([]byte(runsListJSON), &runsListState); err != nil {
		t.Fatal(err)
	}
	if runsListState.Rows != 2 || len(runsListState.Marks) != 2 || runsListState.Marks[0] != "checkout tax" || !runsListState.HasSyntaxPop {
		t.Fatalf("unexpected /app/runs list exact search UI state: %+v", runsListState)
	}
	time.Sleep(1050 * time.Millisecond)

	// 3. Step viewer with ?q="checkout+tax" matches ONLY exact "checkout tax" steps (prompt + assistant_response, NOT thought "checkout taxation") and highlights exact phrase!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + sh1.ShareID + `?q=%22checkout+tax%22`})
	time.Sleep(400 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.__step && document.getElementById("searchcount") && !document.getElementById("searchcount").hidden`)
	viewerExactJSON := evalJS(t, ws, `JSON.stringify({
		count: document.getElementById("searchcount").textContent,
		promptMarks: Array.prototype.map.call(document.querySelectorAll("#prompttext mark"), function(m){ return m.textContent; }),
		markerMatches: document.querySelectorAll("#markers .marker-bar.is-match").length
	})`)
	var viewerExact struct {
		Count         string   `json:"count"`
		PromptMarks   []string `json:"promptMarks"`
		MarkerMatches int      `json:"markerMatches"`
	}
	if err := json.Unmarshal([]byte(viewerExactJSON), &viewerExact); err != nil {
		t.Fatal(err)
	}
	// Exact "checkout tax" hits: prompt (1) + assistant_response (2). Thought ("checkout taxation") MUST NOT match!
	if viewerExact.Count != "2 / 2" || len(viewerExact.PromptMarks) != 1 || viewerExact.PromptMarks[0] != "checkout tax" || viewerExact.MarkerMatches != 1 {
		t.Fatalf("unexpected step viewer exact phrase search state: %+v", viewerExact)
	}

	// Typing `tool:read_file` in #stepsearch narrows to ONLY the read_file tool_call step!
	viewerToolJSON := evalJS(t, ws, `(function(){
		var inp = document.getElementById("stepsearch");
		inp.value = "tool:read_file";
		inp.dispatchEvent(new Event("input", {bubbles: true}));
		return JSON.stringify({
			count: document.getElementById("searchcount").textContent,
			markerMatches: document.querySelectorAll("#markers .marker-bar.is-match").length,
			promptMarks: document.querySelectorAll("#prompttext mark").length
		});
	})()`)
	var viewerTool struct {
		Count         string `json:"count"`
		MarkerMatches int    `json:"markerMatches"`
		PromptMarks   int    `json:"promptMarks"`
	}
	if err := json.Unmarshal([]byte(viewerToolJSON), &viewerTool); err != nil {
		t.Fatal(err)
	}
	if viewerTool.Count != "1 / 1" || viewerTool.MarkerMatches != 1 || viewerTool.PromptMarks != 0 {
		t.Fatalf("unexpected step viewer tool:read_file state: %+v", viewerTool)
	}
	time.Sleep(1050 * time.Millisecond)
}
