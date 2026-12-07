package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/pgtest"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStepsPageDiscoverabilityAndAnnotate(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		DatabaseURL: pgtest.RuntimeDSN(t, "step23_steps"),
		OwnerEmail:  testOwner, Team: testMember, ServeMCP: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	run := createRun(t, ts, 40, 20, 1)
	postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 1, Y: 1,
		WindowTitle: "Login", App: "Chrome", Description: "fixed <script>alert(1)</script>", NoteOrigin: "daemon",
	}, false)
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decode(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}
	ownerEarly, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := srv.accounts.GetByShare(context.Background(), ownerEarly, share.ShareID)
	if err != nil || bound.ID != run.RunID || bound.ShareID != share.ShareID {
		t.Fatalf("createShare did not bind share_id %+v %v", bound, err)
	}

	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&q=fixed", "", testOwner)
	body := readBody(t, page)
	if page.StatusCode != http.StatusOK || strings.Contains(stripKnownScripts(body), "<script") || !strings.Contains(body, "<mark>fixed</mark> &lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("steps page %d %s", page.StatusCode, body)
	}
	if !strings.Contains(body, "hidden") || !strings.Contains(body, "private") {
		t.Fatalf("badges missing %s", body)
	}
	injected := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&q=%3Cscript%3E", "", testOwner)
	injectedBody := readBody(t, injected)
	if strings.Contains(stripKnownScripts(injectedBody), "<script") || !strings.Contains(injectedBody, `value="&lt;script&gt;"`) {
		t.Fatalf("query was not escaped %s", injectedBody)
	}

	denied := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"discoverability":"team"}`, testOwner)
	if denied.StatusCode != http.StatusBadRequest {
		b := readBody(t, denied)
		t.Fatalf("team on private %d %s", denied.StatusCode, b)
	}
	ok := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"team"}`, testOwner)
	if ok.StatusCode != http.StatusOK {
		t.Fatalf("visibility %d %s", ok.StatusCode, readBody(t, ok))
	}
	ok.Body.Close()
	ok = sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"discoverability":"team"}`, testOwner)
	var patched contract.ShareResponse
	if err := decode(t, ok, &patched); err != nil || patched.Discoverability != contract.DiscTeam {
		t.Fatalf("discover %+v %v", patched, err)
	}
	teamPage := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=team", "", testOwner)
	teamBody := readBody(t, teamPage)
	if !strings.Contains(teamBody, ">harness</a>") {
		t.Fatalf("team list %s", teamBody)
	}
	bothBad := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"private","discoverability":"team"}`, testOwner)
	bothBad.Body.Close()
	if bothBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("private+team %d", bothBad.StatusCode)
	}
	stillTeam := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=team", "", testOwner)
	if !strings.Contains(readBody(t, stillTeam), ">harness</a>") {
		t.Fatal("invalid pair changed the step")
	}
	back := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"private"}`, testOwner)
	var reset contract.ShareResponse
	if err := decode(t, back, &reset); err != nil || reset.Discoverability != contract.DiscHidden {
		t.Fatalf("reset %+v %v", reset, err)
	}
	teamPage = sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=team", "", testOwner)
	if strings.Contains(readBody(t, teamPage), ">harness</a>") {
		t.Fatal("private step stayed on the team list")
	}

	note := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/frames/1/note", `{"text":"from daemon","origin":"daemon"}`)
	if note.StatusCode != http.StatusOK {
		t.Fatalf("note %d %s", note.StatusCode, readBody(t, note))
	}
	note.Body.Close()

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	readKey, _, err := srv.accounts.CreateKey(ctx, owner, "read", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	both, _, err := srv.accounts.CreateKey(ctx, owner, "both", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	other, err := srv.accounts.EnsureUserOrg(ctx, "outsider@example.com")
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _, err := srv.accounts.CreateKey(ctx, other, "other", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	pub := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"public"}`, testOwner)
	pub.Body.Close()
	if pub.StatusCode != http.StatusOK {
		t.Fatalf("public %d", pub.StatusCode)
	}
	linked, err := srv.accounts.GetByShare(ctx, other, share.ShareID)
	if err != nil || linked.ID != run.RunID {
		t.Fatalf("public share link %+v %v", linked, err)
	}
	if res := mcpCall(t, ts.URL, otherKey, "annotate_step", map[string]any{"step": run.RunID, "text": "stolen"}); !res.IsError || !strings.Contains(textOfMCP(res), "not found") {
		t.Fatalf("cross org annotate %+v", res)
	}
	if res := mcpCall(t, ts.URL, readKey, "annotate_step", map[string]any{"step": run.RunID, "text": "nope"}); !res.IsError || !strings.Contains(textOfMCP(res), "runs:write") {
		t.Fatalf("read key annotate %+v", res)
	}
	if res := mcpCall(t, ts.URL, both, "annotate_step", map[string]any{"step": run.RunID, "text": "agent <note>"}); res.IsError {
		t.Fatalf("annotate %+v %s", res, textOfMCP(res))
	}
}

func mcpCall(t *testing.T, base, key, name string, args map[string]any) rpcResultLite {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("mcp %d %s", res.StatusCode, b)
	}
	var envelope struct {
		Result rpcResultLite `json:"result"`
	}
	if err := json.Unmarshal(b, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Result
}

type rpcResultLite struct {
	Content           []map[string]any `json:"content"`
	StructuredContent map[string]any   `json:"structuredContent"`
	IsError           bool             `json:"isError"`
}

func stripKnownScripts(html string) string {
	return withoutPageScripts(html)
}

func textOfMCP(r rpcResultLite) string {
	for _, c := range r.Content {
		if c["type"] == "text" {
			s, _ := c["text"].(string)
			return s
		}
	}
	return ""
}

func TestStepsPageHarnessModelAndScreenshotFilters(t *testing.T) {
	exerciseStepsHarnessModelFilters(t, "")
}

func TestStepsPageHarnessModelAndScreenshotFiltersPostgres(t *testing.T) {
	exerciseStepsHarnessModelFilters(t, pgtest.RuntimeDSN(t, "step23_hm_filter"))
}

func exerciseStepsHarnessModelFilters(t *testing.T, dbURL string) {
	t.Helper()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		DatabaseURL: dbURL,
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
	tm, err := srv.accounts.CreateTeam(ctx, owner, "Platform")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, owner, tm.ID, owner.Email); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, owner, tm.ID, member.Email); err != nil {
		t.Fatal(err)
	}
	ownerKey, _, err := srv.accounts.CreateKey(ctx, owner, "owner-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	memberKey, _, err := srv.accounts.CreateKey(ctx, member, "member-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	outsider, err := srv.accounts.EnsureUserOrg(ctx, "outsider-hm@example.com")
	if err != nil {
		t.Fatal(err)
	}
	outsiderKey, _, err := srv.accounts.CreateKey(ctx, outsider, "outsider-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	makeRunWithKey := func(key, name, prompt string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"run_name": name, "screen_w": 1280, "screen_h": 800, "scale": 1, "prompt": prompt,
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out contract.CreateRunResponse
		if err := decode(t, res, &out); err != nil {
			t.Fatal(err)
		}
		return out.RunID
	}

	postShotWithKey := func(key, runID, winTitle string) {
		t.Helper()
		raw, _ := json.Marshal(contract.Frame{
			Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-21T10:00:02Z",
			X: 120, Y: 90, WindowTitle: winTitle, App: "Chrome", URL: "http://127.0.0.1:3000",
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/frames", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var up contract.FrameUpload
		if err := decode(t, res, &up); err != nil {
			t.Fatal(err)
		}
		putPNG(t, up.UploadURL, previewColorPNG())
	}

	finalizeWithKey := func(key, runID string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/finalize", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}

	// 1. Claude Code step WITH screenshot.
	claudeRun := makeRunWithKey(ownerKey, "Claude Billing UI", "Verify billing checkout modal")
	postShotWithKey(ownerKey, claudeRun, "Billing Checkout")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "ev-c1", RunID: claudeRun, Kind: "thought", Ts: "2026-11-21T10:00:01Z", TsUnix: 100, Harness: "claude-code", Model: "claude-sonnet-4-5", Text: "Opening checkout page", InputTokens: 4000, OutputTokens: 600, TotalTokens: 4600},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeWithKey(ownerKey, claudeRun)
	time.Sleep(5 * time.Millisecond)

	// 2. Codex backend step WITHOUT screenshot.
	codexRun := makeRunWithKey(ownerKey, "Codex Migration Fix", "Fix advisory lock in migration")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "ev-x1", RunID: codexRun, Kind: "assistant_response", Ts: "2026-11-21T10:01:01Z", TsUnix: 200, Harness: "codex", Model: "gpt-5", Text: "Scoped advisory lock to connection", InputTokens: 8000, OutputTokens: 900, TotalTokens: 8900},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeWithKey(ownerKey, codexRun)
	time.Sleep(5 * time.Millisecond)

	// 3. Antigravity step with primary model + subagent model and ONLY a markdown artifact (not a screenshot).
	agyRun := makeRunWithKey(ownerKey, "Antigravity Architecture Plan", "Draft architecture plan")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "ev-a1", RunID: agyRun, Kind: "thought", Ts: "2026-11-21T10:02:01Z", TsUnix: 300, Harness: "antigravity", Model: "gemini-2.5-pro", Text: "Planning service boundaries", InputTokens: 12000, OutputTokens: 1500, TotalTokens: 13500},
		{ID: "ev-a2", RunID: agyRun, Kind: "subagent", Ts: "2026-11-21T10:02:04Z", TsUnix: 304, Harness: "antigravity", Model: "gemini-2.5-flash", Text: "Quick lookup", InputTokens: 500, OutputTokens: 100, TotalTokens: 600},
	}); err != nil {
		t.Fatal(err)
	}
	artReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+agyRun+"/artifacts", strings.NewReader(`{"name":"plan.md","kind":"markdown","text":"# Plan\n\nService architecture"}`))
	artReq.Header.Set("Authorization", "Bearer "+ownerKey)
	artReq.Header.Set("Content-Type", "application/json")
	artRes, err := http.DefaultClient.Do(artReq)
	if err != nil {
		t.Fatal(err)
	}
	artRes.Body.Close()
	if artRes.StatusCode != http.StatusOK {
		t.Fatalf("post markdown artifact = %d", artRes.StatusCode)
	}
	finalizeWithKey(ownerKey, agyRun)
	time.Sleep(5 * time.Millisecond)

	// 4. Teammate shared step WITH screenshot (Cursor) + teammate private step (secret-private-harness).
	memberTeamRun := makeRunWithKey(memberKey, "Cursor Team Dashboard", "Verify dashboard chart")
	postShotWithKey(memberKey, memberTeamRun, "Team Dashboard")
	if err := srv.accounts.InsertTraceEvents(ctx, member, []tenant.TraceEvent{
		{ID: "ev-m1", RunID: memberTeamRun, Kind: "thought", Ts: "2026-11-21T10:03:01Z", TsUnix: 400, Harness: "cursor", Model: "claude-sonnet-4-5", Text: "Checking bar chart"},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeWithKey(memberKey, memberTeamRun)
	sReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+memberTeamRun+"/share", strings.NewReader("{}"))
	sReq.Header.Set("Authorization", "Bearer "+memberKey)
	sRes, err := http.DefaultClient.Do(sReq)
	if err != nil {
		t.Fatal(err)
	}
	var memberShare contract.ShareResponse
	if err := decode(t, sRes, &memberShare); err != nil {
		t.Fatal(err)
	}
	sessionReq(t, http.MethodPatch, ts.URL+"/s/"+memberShare.ShareID, `{"visibility":"team"}`, testMember).Body.Close()
	sessionReq(t, http.MethodPatch, ts.URL+"/s/"+memberShare.ShareID, `{"discoverability":"team"}`, testMember).Body.Close()

	memberPrivRun := makeRunWithKey(memberKey, "Private Draft", "Secret experiment")
	if err := srv.accounts.InsertTraceEvents(ctx, member, []tenant.TraceEvent{
		{ID: "ev-mp", RunID: memberPrivRun, Kind: "thought", Ts: "2026-11-21T10:03:30Z", TsUnix: 430, Harness: "private-member-harness", Model: "private-member-model", Text: "Private work"},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeWithKey(memberKey, memberPrivRun)

	// 5. Cross-org outsider step (must never appear in options or results).
	outsiderRun := makeRunWithKey(outsiderKey, "Outsider Step", "Other tenant")
	if err := srv.accounts.InsertTraceEvents(ctx, outsider, []tenant.TraceEvent{
		{ID: "ev-out", RunID: outsiderRun, Kind: "thought", Ts: "2026-11-21T10:04:00Z", TsUnix: 500, Harness: "outsider-harness", Model: "outsider-model", Text: "Other org"},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeWithKey(outsiderKey, outsiderRun)

	// Verify unfiltered Mine view displays harness & model chips on every step card and populates dropdown options safely.
	allMine := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine", "", testOwner))
	for _, want := range []string{
		`data-harness="claude-code"`, `data-model="claude-sonnet-4-5"`,
		`data-harness="codex"`, `data-model="gpt-5"`,
		`data-harness="antigravity"`, `data-model="gemini-2.5-pro"`,
		`>claude-code</a>`, `>claude-sonnet-4-5</a>`,
		`>codex</a>`, `>gpt-5</a>`,
		`>antigravity</a>`, `>gemini-2.5-pro</a>`,
		`<option value="cursor">cursor</option>`, // visible via shared team step
		`id="steps-with-screenshots"`,
	} {
		if !strings.Contains(allMine, want) {
			t.Fatalf("mine steps page missing %q:\n%s", want, allMine)
		}
	}
	for _, forbidden := range []string{"private-member-harness", "private-member-model", "outsider-harness", "outsider-model"} {
		if strings.Contains(allMine, forbidden) {
			t.Fatalf("mine steps page leaked %q:\n%s", forbidden, allMine)
		}
	}

	// Filter by harness=codex -> only codexRun.
	byCodex := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&harness=codex", "", testOwner))
	if !strings.Contains(byCodex, codexRun) || strings.Contains(byCodex, claudeRun) || strings.Contains(byCodex, agyRun) {
		t.Fatalf("harness=codex filter mismatch:\n%s", byCodex)
	}

	// Filter by model=gemini-2.5-flash -> matches agyRun even though its primary displayed model is gemini-2.5-pro.
	bySubModel := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&model=gemini-2.5-flash", "", testOwner))
	if !strings.Contains(bySubModel, agyRun) || strings.Contains(bySubModel, claudeRun) || strings.Contains(bySubModel, codexRun) {
		t.Fatalf("model=gemini-2.5-flash filter mismatch:\n%s", bySubModel)
	}

	// Filter by has_screenshots=1 on Mine -> ONLY claudeRun (excludes text-only codexRun AND markdown-artifact-only agyRun!).
	byShotsMine := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&has_screenshots=1", "", testOwner))
	if !strings.Contains(byShotsMine, claudeRun) || strings.Contains(byShotsMine, codexRun) || strings.Contains(byShotsMine, agyRun) {
		t.Fatalf("has_screenshots=1 mine filter mismatch:\n%s", byShotsMine)
	}

	// Filter by view=team&has_screenshots=1&harness=cursor -> matches memberTeamRun, never memberPrivRun.
	byShotsTeam := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=team&has_screenshots=1&harness=cursor", "", testOwner))
	if !strings.Contains(byShotsTeam, memberTeamRun) || strings.Contains(byShotsTeam, memberPrivRun) || strings.Contains(byShotsTeam, claudeRun) {
		t.Fatalf("team + has_screenshots + harness=cursor mismatch:\n%s", byShotsTeam)
	}

	// Disjoint combination (harness=codex & has_screenshots=1) -> "No matching runs" + Clear link.
	emptyCombo := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&harness=codex&has_screenshots=1", "", testOwner))
	if !strings.Contains(emptyCombo, "No matching runs") || !strings.Contains(emptyCombo, ">Clear</a>") {
		t.Fatalf("expected No matching runs + Clear link on empty filtered result:\n%s", emptyCombo)
	}

	// Verify MCP list_steps exposes harness, model, has_screenshots and filters by them.
	mcpShotList := mcpCall(t, ts.URL, ownerKey, "list_steps", map[string]any{"mine": true, "has_screenshots": true})
	if mcpShotList.IsError {
		t.Fatalf("mcp list_steps(has_screenshots=true) error: %+v", mcpShotList)
	}
	rawSteps, _ := json.Marshal(mcpShotList.StructuredContent["steps"])
	if !strings.Contains(string(rawSteps), claudeRun) ||
		!strings.Contains(string(rawSteps), `"harness":"claude-code"`) ||
		!strings.Contains(string(rawSteps), `"model":"claude-sonnet-4-5"`) ||
		!strings.Contains(string(rawSteps), `"has_screenshots":true`) ||
		strings.Contains(string(rawSteps), codexRun) ||
		strings.Contains(string(rawSteps), agyRun) {
		t.Fatalf("mcp list_steps(has_screenshots=true) unexpected payload: %s", rawSteps)
	}

	mcpByModel := mcpCall(t, ts.URL, ownerKey, "list_steps", map[string]any{"mine": true, "harness": "codex", "model": "gpt-5"})
	rawByModel, _ := json.Marshal(mcpByModel.StructuredContent["steps"])
	if mcpByModel.IsError || !strings.Contains(string(rawByModel), codexRun) || strings.Contains(string(rawByModel), claudeRun) {
		t.Fatalf("mcp list_steps(harness=codex, model=gpt-5) unexpected payload: %s", rawByModel)
	}
}

func TestStepsViewHarnessModelAndScreenshotsInChrome(t *testing.T) {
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
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 21, 19, 30, 0, 0, time.UTC)

	// Step A: Claude Code + claude-sonnet-4-5 + Screenshot
	resA := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Verify Steps Filter Toolbar","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Add harness, model, and screenshot filters to the steps view"}`)
	var runA contract.CreateRunResponse
	if err := decodeJSON(t, resA, &runA); err != nil {
		t.Fatal(err)
	}
	upA := postFrame(t, ts, runA.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 280, Y: 190, WindowTitle: "Steps · 23step", App: "Chrome", URL: "http://127.0.0.1:8080/app/steps",
	}, true)
	putPNG(t, upA.UploadURL, gridLabeled(t, "Steps view live preview", 280, 190))
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ev-ca-1", RunID: runA.RunID, Kind: "thought", Ts: baseTS.Add(2 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(2 * time.Second).Unix(), Harness: "claude-code", Model: "claude-sonnet-4-5", Text: "Checking layout of harness and model filter pills across step cards.", InputTokens: 6400, OutputTokens: 820, TotalTokens: 7220},
		{ID: "ev-ca-2", RunID: runA.RunID, Kind: "tool_result", Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).Unix(), Harness: "claude-code", Model: "claude-sonnet-4-5", ToolName: "Bash", Status: "ok", Result: "PASS ok github.com/23Step/23step/server/internal/api 1.42s"},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+runA.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+runA.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Step B: Codex + gpt-5 (text-only, no screenshots)
	resB := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Optimize BatchRunSummaries SQL","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Hydrate primary harness and model in one index scan"}`)
	var runB contract.CreateRunResponse
	if err := decodeJSON(t, resB, &runB); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ev-cb-1", RunID: runB.RunID, Kind: "thought", Ts: baseTS.Add(10 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(10 * time.Second).Unix(), Harness: "codex", Model: "gpt-5", Text: "Avoiding TOAST detoast by scanning only harness, model, and token columns.", InputTokens: 9100, OutputTokens: 1100, TotalTokens: 10200},
		{ID: "ev-cb-2", RunID: runB.RunID, Kind: "assistant_response", Ts: baseTS.Add(14 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(14 * time.Second).Unix(), Harness: "codex", Model: "gpt-5", Text: "Updated hydrateRunMetas and StepFilterOptions to run inside a single RLS transaction."},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+runB.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+runB.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Step C: Antigravity + gemini-4-carbon + Screenshot
	resC := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Interactive Screenshot Filter Check","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Verify With screenshots filter alongside harness and model selectors"}`)
	var runC contract.CreateRunResponse
	if err := decodeJSON(t, resC, &runC); err != nil {
		t.Fatal(err)
	}
	upC := postFrame(t, ts, runC.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(20 * time.Second).Format(time.RFC3339),
		X: 540, Y: 310, WindowTitle: "Filtered Steps · 23step", App: "Chrome", URL: "http://127.0.0.1:8080/app/steps?has_screenshots=1",
	}, true)
	putPNG(t, upC.UploadURL, gridLabeled(t, "Filtered steps with screenshots", 540, 310))
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ev-cc-1", RunID: runC.RunID, Kind: "thought", Ts: baseTS.Add(22 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(22 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", Text: "Verifying interactive dropdown auto-submit and clickable card chips.", InputTokens: 5200, OutputTokens: 690, TotalTokens: 5890},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+runC.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+runC.RunID+"/share", "{}").Body.Close()

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1360, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. Load /app/steps and verify all 3 cards + chips + filter dropdowns + zero horizontal overflow.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card").length === 3 && document.querySelectorAll(".chip-harness").length === 3 && document.querySelectorAll(".chip-model").length === 3`)
	time.Sleep(1100 * time.Millisecond)

	initialCheck := evalJS(t, ws, `JSON.stringify({
		cards: document.querySelectorAll("li.step-card").length,
		harnessOpts: document.querySelectorAll('select[name="harness"] option').length,
		modelOpts: document.querySelectorAll('select[name="model"] option').length,
		overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1
	})`)
	if initialCheck != `{"cards":3,"harnessOpts":4,"modelOpts":4,"overflow":false}` {
		t.Fatalf("unexpected initial /app/steps state: %s", initialCheck)
	}

	// 2. Click "With screenshots" (#steps-with-screenshots) -> filters list to the 2 screenshot-bearing steps (runC & runA).
	withShotsHref := evalJS(t, ws, `document.getElementById("steps-with-screenshots").href`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": withShotsHref})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `new URLSearchParams(location.search).get("has_screenshots") === "1" && document.querySelectorAll("li.step-card").length === 2`)
	time.Sleep(1100 * time.Millisecond)

	if evalJS(t, ws, `document.getElementById("steps-with-screenshots").getAttribute("aria-pressed")`) != "true" {
		t.Fatal("expected #steps-with-screenshots aria-pressed=true when active")
	}

	// 3. Auto-submit Harness dropdown (select harness="claude-code" while With screenshots is active) -> narrows to 1 step (runA).
	evalJS(t, ws, `(function(){
		var sel = document.querySelector('select[name="harness"]');
		sel.value = "claude-code";
		sel.dispatchEvent(new Event("change", {bubbles: true}));
		return "ok";
	})()`)
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `new URLSearchParams(location.search).get("harness") === "claude-code" && new URLSearchParams(location.search).get("has_screenshots") === "1" && document.querySelectorAll("li.step-card").length === 1`)
	time.Sleep(1100 * time.Millisecond)

	if evalJS(t, ws, `document.querySelector("li.step-card").getAttribute("data-run-id")`) != runA.RunID {
		t.Fatalf("expected filtered card to be %s", runA.RunID)
	}

	// 4. Follow Clear link -> restores all 3 steps, then follow .chip-model for gpt-5 directly on Step B card -> filters to Step B!
	clearHref := evalJS(t, ws, `document.querySelector('.steps-search a.clear-all-link').href`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": clearHref})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card").length === 3`)

	modelChipHref := evalJS(t, ws, `document.querySelector('li.step-card[data-model="gpt-5"] .chip-model').href`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": modelChipHref})
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `new URLSearchParams(location.search).get("model") === "gpt-5" && document.querySelectorAll("li.step-card").length === 1`)
	time.Sleep(1100 * time.Millisecond)

	if evalJS(t, ws, `document.querySelector("li.step-card .chip-model.is-active") ? "yes" : "no"`) != "yes" {
		t.Fatal("expected active .chip-model.is-active state when filtered by model")
	}
}

func TestStepsPageErrorCounts(t *testing.T) {
	exerciseStepsPageErrorCounts(t, "")
}

func TestStepsPageErrorCountsPostgres(t *testing.T) {
	exerciseStepsPageErrorCounts(t, pgtest.RuntimeDSN(t, "step23_step_errors"))
}

func exerciseStepsPageErrorCounts(t *testing.T, dbURL string) {
	t.Helper()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		DatabaseURL: dbURL,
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
	ownerKey, _, err := srv.accounts.CreateKey(ctx, owner, "owner-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	makeStep := func(name, prompt string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"run_name": name, "screen_w": 1280, "screen_h": 800, "scale": 1, "prompt": prompt,
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+ownerKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out contract.CreateRunResponse
		if err := decode(t, res, &out); err != nil {
			t.Fatal(err)
		}
		return out.RunID
	}

	finalizeStep := func(runID, body string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/finalize", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+ownerKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}

	// 1. Zero-error step (exit 0 command + ok tool_result).
	zeroRun := makeStep("Zero Error Step", "Run clean lint check")
	exitZero := 0
	dur := 120
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: zeroRun, Command: "go vet ./...", StartedAt: "2026-11-21T12:00:01Z", DurationMS: &dur, ExitCode: &exitZero,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "ze-1", RunID: zeroRun, Kind: "tool_result", Ts: "2026-11-21T12:00:02Z", TsUnix: 100, ToolName: "Bash", Status: "ok", Result: "ok"},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeStep(zeroRun, `{}`)
	time.Sleep(5 * time.Millisecond)

	// 2. Completed step that recovered from 1 mid-step tool error.
	recoveredRun := makeStep("Recovered Tool Error Step", "Fix missing import")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "re-1", RunID: recoveredRun, Kind: "tool_result", Ts: "2026-11-21T12:01:01Z", TsUnix: 200, ToolName: "edit_file", Status: "error", Result: "target not found"},
		{ID: "re-2", RunID: recoveredRun, Kind: "assistant_response", Ts: "2026-11-21T12:01:04Z", TsUnix: 204, Status: "STATUS_CODE_UNSET", Text: "Fixed import path."},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeStep(recoveredRun, `{}`)
	time.Sleep(5 * time.Millisecond)

	// 3. Multi-error step: 2 tool errors + 1 failed command = 3 errors.
	multiRun := makeStep("Multi Error Step", "Debug failing migration")
	exitOne := 1
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: multiRun, Command: "./migrate up", StartedAt: "2026-11-21T12:02:01Z", DurationMS: &dur, ExitCode: &exitOne,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "me-1", RunID: multiRun, Kind: "tool_result", Ts: "2026-11-21T12:02:02Z", TsUnix: 300, ToolName: "Bash", Status: "STATUS_CODE_ERROR", Result: "pq: relation missing"},
		{ID: "me-2", RunID: multiRun, Kind: "tool_call", Ts: "2026-11-21T12:02:03Z", TsUnix: 301, ToolName: "drop_db", Status: "PERMISSION_DENIED", Args: "{}"},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeStep(multiRun, `{}`)
	time.Sleep(5 * time.Millisecond)

	// 4. Terminal failed step with manifest outcome="error" and only a thought moment -> 1 runtime error.
	crashRun := makeStep("Terminal Crash Step", "Run daemon stress test")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "cr-1", RunID: crashRun, Kind: "thought", Ts: "2026-11-21T12:03:01Z", TsUnix: 400, Text: "Starting stress run"},
	}); err != nil {
		t.Fatal(err)
	}
	finalizeStep(crashRun, `{"outcome":"error","reason":"worker process crashed"}`)
	time.Sleep(5 * time.Millisecond)

	// 5. Live running clean step (0 errors) vs live running step that already hit 1 command error.
	liveCleanRun := makeStep("Live Clean Step", "Stream clean logs")
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "lc-1", RunID: liveCleanRun, Kind: "thought", Ts: "2026-11-21T12:04:01Z", TsUnix: 500, Text: "Checking clean logs"},
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	liveErrRun := makeStep("Live Error Step", "Run integration suite")
	if _, err := srv.accounts.RecordCommand(ctx, owner, tenant.CommandInput{
		RunID: liveErrRun, Command: "pytest tests/e2e", StartedAt: "2026-11-21T12:05:01Z", DurationMS: &dur, ExitCode: &exitOne,
	}); err != nil {
		t.Fatal(err)
	}

	html := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine", "", testOwner))
	for _, want := range []string{
		`id="steps-with-errors"`,
		`data-run-id="` + zeroRun + `" data-error-count="0"`,
		`data-step-errors="0" title="No errors recorded in this run"><span data-step-error-label>0 errors</span>`,
		`data-run-id="` + recoveredRun + `" data-error-count="1"`,
		`class="chip chip-errors has-errors" data-step-errors="1" title="1 error in this run (1 tool error)"`,
		`<span data-step-error-label>1 error</span>`,
		`data-run-id="` + multiRun + `" data-error-count="3"`,
		`class="chip chip-errors has-errors" data-step-errors="3" title="3 errors in this run (2 tool errors · 1 failed command)"`,
		`<span data-step-error-label>3 errors</span>`,
		`data-run-id="` + crashRun + `" data-error-count="1"`,
		`title="1 error in this run (1 runtime error)"`,
		`data-run-id="` + liveErrRun + `" data-error-count="1"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("steps page missing %q:\n%s", want, html)
		}
	}

	// Verify has_errors=1 (and aliases with_errors=1, errors=1) selects all 4 error-bearing steps
	// (liveErrRun, crashRun, multiRun, recoveredRun) and excludes zeroRun & liveCleanRun.
	for _, param := range []string{"has_errors=1", "with_errors=1", "errors=1"} {
		errHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&"+param, "", testOwner))
		errIDs := extractStepRunIDsInOrder(errHTML)
		wantIDs := []string{liveErrRun, crashRun, multiRun, recoveredRun}
		if len(errIDs) != len(wantIDs) {
			t.Fatalf("%s returned %d steps (%v), want %d (%v):\n%s", param, len(errIDs), errIDs, len(wantIDs), wantIDs, errHTML)
		}
		for i, w := range wantIDs {
			if errIDs[i] != w {
				t.Fatalf("%s step[%d] = %s, want %s (full=%v)", param, i, errIDs[i], w, errIDs)
			}
		}
		for _, forbidden := range []string{zeroRun, liveCleanRun} {
			if strings.Contains(errHTML, forbidden) {
				t.Fatalf("%s leaked zero-error step %s", param, forbidden)
			}
		}
		for _, wantSub := range []string{
			`id="steps-with-errors" class="ghost btn btn-sm filter-toggle filter-toggle-errors is-on"`,
			`aria-pressed="true"`,
			`<input type="hidden" name="has_errors" value="1">`,
			`<span>With errors</span><i aria-hidden="true">×</i>`,
			`with errors in your runs`,
			`>Clear</a>`,
		} {
			if !strings.Contains(errHTML, wantSub) {
				t.Fatalf("%s missing %q:\n%s", param, wantSub, errHTML)
			}
		}
	}

	// Composing has_errors=1 with status=completed isolates completed steps that recovered from mid-step errors.
	compWithErrs := extractStepRunIDsInOrder(readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&status=completed&has_errors=1&sort=errors", "", testOwner)))
	if len(compWithErrs) != 2 || compWithErrs[0] != multiRun || compWithErrs[1] != recoveredRun {
		t.Fatalf("status=completed&has_errors=1&sort=errors got %v, want [%s, %s]", compWithErrs, multiRun, recoveredRun)
	}

	// Composing has_errors=1 with status=running isolates live steps that already hit errors.
	liveWithErrs := extractStepRunIDsInOrder(readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&status=running&has_errors=1", "", testOwner)))
	if len(liveWithErrs) != 1 || liveWithErrs[0] != liveErrRun {
		t.Fatalf("status=running&has_errors=1 got %v, want [%s]", liveWithErrs, liveErrRun)
	}

	// Concise list layout (?layout=list&has_errors=1) filters table rows and marks error chips active.
	listErrHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=mine&layout=list&has_errors=1", "", testOwner))
	listErrIDs := extractStepRunIDsInOrder(listErrHTML)
	if len(listErrIDs) != 4 || !strings.Contains(listErrHTML, `chip-errors chip-compact has-errors is-active`) {
		t.Fatalf("layout=list&has_errors=1 unexpected rows %v:\n%s", listErrIDs, listErrHTML)
	}

	// stepsLanding (/app?has_errors=1) preserves has_errors=1 across redirect.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	appReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app?has_errors=1", nil)
	appReq.AddCookie(stepCookie(testOwner))
	appRes, err := noFollow.Do(appReq)
	if err != nil {
		t.Fatal(err)
	}
	appRes.Body.Close()
	if loc := appRes.Header.Get("Location"); !strings.Contains(loc, "has_errors=1") {
		t.Fatalf("/app?has_errors=1 redirect Location = %q, want has_errors=1 preserved", loc)
	}

	mcpRes := mcpCall(t, ts.URL, ownerKey, "list_steps", map[string]any{"mine": true})
	if mcpRes.IsError {
		t.Fatalf("mcp list_steps error: %+v", mcpRes)
	}
	rawSteps, _ := json.Marshal(mcpRes.StructuredContent["steps"])
	if !strings.Contains(string(rawSteps), `"error_count":3`) || !strings.Contains(string(rawSteps), `"error_count":0`) {
		t.Fatalf("mcp list_steps missing error_count: %s", rawSteps)
	}

	mcpErrOnly := mcpCall(t, ts.URL, ownerKey, "list_steps", map[string]any{"mine": true, "has_errors": true})
	if mcpErrOnly.IsError {
		t.Fatalf("mcp list_steps(has_errors=true) error: %+v", mcpErrOnly)
	}
	rawErrSteps, _ := json.Marshal(mcpErrOnly.StructuredContent["steps"])
	for _, wantID := range []string{liveErrRun, crashRun, multiRun, recoveredRun} {
		if !strings.Contains(string(rawErrSteps), wantID) {
			t.Fatalf("mcp list_steps(has_errors=true) missing %s: %s", wantID, rawErrSteps)
		}
	}
	for _, noID := range []string{zeroRun, liveCleanRun} {
		if strings.Contains(string(rawErrSteps), noID) {
			t.Fatalf("mcp list_steps(has_errors=true) leaked clean step %s: %s", noID, rawErrSteps)
		}
	}

	mcpSumErrOnly := mcpCall(t, ts.URL, ownerKey, "get_step_summary", map[string]any{"mine": true, "has_errors": true})
	if mcpSumErrOnly.IsError {
		t.Fatalf("mcp get_step_summary(has_errors=true) error: %+v", mcpSumErrOnly)
	}
	rawSumErr, _ := json.Marshal(mcpSumErrOnly.StructuredContent["steps"])
	if !strings.Contains(string(rawSumErr), crashRun) || !strings.Contains(string(rawSumErr), multiRun) || strings.Contains(string(rawSumErr), zeroRun) {
		t.Fatalf("mcp get_step_summary(has_errors=true) unexpected payload: %s", rawSumErr)
	}
}

func TestStepsViewErrorCountsAndLiveSyncInChrome(t *testing.T) {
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
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 21, 20, 0, 0, 0, time.UTC)

	// Card 1: Finalized clean step (0 errors).
	resClean := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Clean UI Verification","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Verify header navigation links render without console errors"}`)
	var cleanRun contract.CreateRunResponse
	if err := decodeJSON(t, resClean, &cleanRun); err != nil {
		t.Fatal(err)
	}
	upClean := postFrame(t, ts, cleanRun.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 240, Y: 160, WindowTitle: "Steps · 23step", App: "Chrome", URL: "http://127.0.0.1:8080/app/steps",
	}, true)
	putPNG(t, upClean.UploadURL, gridLabeled(t, "Clean step · 0 errors", 240, 160))
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ec-clean-1", RunID: cleanRun.RunID, Kind: "tool_result", Ts: baseTS.Add(3 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(3 * time.Second).Unix(), Harness: "claude-code", Model: "claude-sonnet-4-5", ToolName: "Bash", Status: "ok", Result: "PASS ok internal/api 0.84s", InputTokens: 4200, OutputTokens: 510, TotalTokens: 4710},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+cleanRun.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+cleanRun.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Card 2: Finalized completed step that hit 3 errors (2 tool errors + 1 failed command) before succeeding.
	resErrs := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Fix Postgres Migration & Retry","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Fix RLS policy migration error and rerun test suite"}`)
	var errRun contract.CreateRunResponse
	if err := decodeJSON(t, resErrs, &errRun); err != nil {
		t.Fatal(err)
	}
	upErr := postFrame(t, ts, errRun.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(10 * time.Second).Format(time.RFC3339),
		X: 480, Y: 260, WindowTitle: "Migration Logs · 23step", App: "Chrome", URL: "http://127.0.0.1:8080/app/steps",
	}, true)
	putPNG(t, upErr.UploadURL, gridLabeled(t, "Recovered after 3 errors", 480, 260))
	exitFail := 1
	durMS := 340
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: errRun.RunID, Command: "go test ./internal/tenant -run TestPostgres", StartedAt: baseTS.Add(11 * time.Second).Format(time.RFC3339), DurationMS: &durMS, ExitCode: &exitFail,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ec-err-1", RunID: errRun.RunID, Kind: "tool_result", Ts: baseTS.Add(12 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(12 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", ToolName: "run_command", Status: "error", Result: "ERROR: new row violates row-level security policy", InputTokens: 6100, OutputTokens: 780, TotalTokens: 6880},
		{ID: "ec-err-2", RunID: errRun.RunID, Kind: "tool_result", Ts: baseTS.Add(14 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(14 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", ToolName: "edit_file", Status: "failed", Result: "Target snippet not unique"},
		{ID: "ec-err-3", RunID: errRun.RunID, Kind: "assistant_response", Ts: baseTS.Add(18 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(18 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", Status: "STATUS_CODE_UNSET", Text: "Updated policy check and verified all tests pass."},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+errRun.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+errRun.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Card 3: Live running step initially at 0 errors, then receives errors live while /app/steps is open.
	resLive := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Live E2E Test Runner","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Run browser integration checks and surface any step errors live"}`)
	var liveRun contract.CreateRunResponse
	if err := decodeJSON(t, resLive, &liveRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ec-live-0", RunID: liveRun.RunID, Kind: "thought", Ts: baseTS.Add(25 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(25 * time.Second).Unix(), Harness: "codex", Model: "gpt-5", Text: "Starting live integration test suite."},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+liveRun.RunID+"/share", "{}").Body.Close()

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	} else if ln2, lerr2 := net.Listen("tcp", "127.0.0.1:0"); lerr2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(freePort))
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1360, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card .chip-errors").length === 3`)
	time.Sleep(1100 * time.Millisecond)

	initialState := evalJS(t, ws, `(function(){
		function info(id) {
			var c = document.querySelector('li.step-card[data-run-id="' + id + '"]');
			var ch = c ? c.querySelector('.chip-errors') : null;
			return ch ? {
				cardAttr: c.getAttribute('data-error-count'),
				hasErrCls: ch.classList.contains('has-errors'),
				hasIcon: !!ch.querySelector('.chip-icon'),
				text: ch.textContent.trim(),
				title: ch.getAttribute('title')
			} : null;
		}
		return JSON.stringify({
			clean: info("`+cleanRun.RunID+`"),
			multi: info("`+errRun.RunID+`"),
			live: info("`+liveRun.RunID+`"),
			overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1
		});
	})()`)
	wantInitial := `{"clean":{"cardAttr":"0","hasErrCls":false,"hasIcon":false,"text":"0 errors","title":"No errors recorded in this run"},"multi":{"cardAttr":"3","hasErrCls":true,"hasIcon":true,"text":"3 errors","title":"3 errors in this run (2 tool errors · 1 failed command)"},"live":{"cardAttr":"0","hasErrCls":false,"hasIcon":false,"text":"0 errors","title":"No errors recorded in this run"},"overflow":false}`
	if initialState != wantInitial {
		t.Fatalf("unexpected initial error chip state:\ngot:  %s\nwant: %s", initialState, wantInitial)
	}

	// Now emit 1 failed command + 1 tool error on the running step and notify live SSE!
	exitTwo := 2
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: liveRun.RunID, Command: "npm run e2e", StartedAt: baseTS.Add(27 * time.Second).Format(time.RFC3339), DurationMS: &durMS, ExitCode: &exitTwo,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ec-live-1", RunID: liveRun.RunID, Kind: "tool_result", Ts: baseTS.Add(28 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(28 * time.Second).Unix(), Harness: "codex", Model: "gpt-5", ToolName: "Bash", Status: "STATUS_CODE_ERROR", Result: "AssertionError: button not clickable"},
	}); err != nil {
		t.Fatal(err)
	}
	srv.notifyLive(caller.OrgID, "trace", liveRun.RunID)

	waitJS(t, ws, `(function(){
		var c = document.querySelector('li.step-card[data-run-id="`+liveRun.RunID+`"]');
		var ch = c && c.querySelector('.chip-errors');
		return ch && ch.getAttribute('data-step-errors') === '2' && ch.classList.contains('has-errors');
	})()`)
	time.Sleep(1100 * time.Millisecond)

	updatedLive := evalJS(t, ws, `(function(){
		var c = document.querySelector('li.step-card[data-run-id="`+liveRun.RunID+`"]');
		var ch = c.querySelector('.chip-errors');
		return JSON.stringify({
			cardAttr: c.getAttribute('data-error-count'),
			hasErrCls: ch.classList.contains('has-errors'),
			hasIcon: !!ch.querySelector('.chip-icon'),
			text: ch.textContent.trim(),
			title: ch.getAttribute('title')
		});
	})()`)
	wantLive := `{"cardAttr":"2","hasErrCls":true,"hasIcon":true,"text":"2 errors","title":"2 errors in this run (1 tool error · 1 failed command)"}`
	if updatedLive != wantLive {
		t.Fatalf("unexpected live-updated error chip state:\ngot:  %s\nwant: %s", updatedLive, wantLive)
	}
}

func extractStepRunIDsInOrder(html string) []string {
	const needle = `data-run-id="`
	var ids []string
	rest := withoutPageScripts(html)
	for {
		i := strings.Index(rest, needle)
		if i < 0 {
			break
		}
		rest = rest[i+len(needle):]
		j := strings.IndexByte(rest, '"')
		if j < 0 {
			break
		}
		id := rest[:j]
		if contract.ValidRunID(id) {
			ids = append(ids, id)
		}
		rest = rest[j+1:]
	}
	return ids
}

func TestStepsPageVisibilityDiscoverabilityStatusAndSorts(t *testing.T) {
	exerciseStepsVisDiscStatusAndSorts(t, "")
}

func TestStepsPageVisibilityDiscoverabilityStatusAndSortsPostgres(t *testing.T) {
	exerciseStepsVisDiscStatusAndSorts(t, pgtest.RuntimeDSN(t, "step23_sort_vis"))
}

func exerciseStepsVisDiscStatusAndSorts(t *testing.T, dbURL string) {
	t.Helper()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		DatabaseURL: dbURL,
		OwnerEmail:  testOwner, Team: testMember,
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
	// Upgrade org to Enterprise so per-step retention overrides (days vs forever) apply to expiry sorting.
	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	t1 := now.Add(-60 * time.Minute) // oldest created
	t2 := now.Add(-45 * time.Minute)
	t3 := now.Add(-30 * time.Minute)
	t4 := now.Add(-15 * time.Minute)
	t5 := now.Add(-5 * time.Minute) // newest created

	days2 := 2
	days30 := 30

	seedStep := func(id, name, vis, disc string, created time.Time, finalized bool, finalizedAt, outcome, outcomeDetail string, retDays *int, retForever bool) {
		t.Helper()
		cISO := created.Format(time.RFC3339Nano)
		if err := srv.store.CreateRun(ctx, contract.Run{
			RunID: id, OrgID: owner.OrgID, ScreenW: 1280, ScreenH: 800, Scale: 1, CreatedAt: cISO,
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{
			ID: id, OwnerEmail: testOwner, Name: name,
			Visibility: vis, Discoverability: disc,
			ScreenW: 1280, ScreenH: 800, CreatedAt: cISO,
			Prompt: name + " prompt",
		}); err != nil {
			t.Fatal(err)
		}
		share, err := srv.ensureShare(ctx, id, testOwner, vis)
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.BindShare(ctx, owner, id, share.ShareID, vis); err != nil {
			t.Fatal(err)
		}
		if disc != tenant.DiscHidden {
			if _, err := srv.accounts.SetStepAccess(ctx, owner, id, vis, disc, true, true); err != nil {
				t.Fatal(err)
			}
		}
		if retForever {
			if _, err := srv.accounts.SetStepRetention(ctx, owner, id, contract.RetentionModeForever, nil); err != nil {
				t.Fatal(err)
			}
		} else if retDays != nil {
			if _, err := srv.accounts.SetStepRetention(ctx, owner, id, contract.RetentionModeDays, retDays); err != nil {
				t.Fatal(err)
			}
		}
		if finalized {
			man := contract.Manifest{
				RunID:         id,
				ScreenW:       1280,
				ScreenH:       800,
				CreatedAt:     cISO,
				Finalized:     true,
				FinalizedAt:   finalizedAt,
				Outcome:       outcome,
				OutcomeDetail: outcomeDetail,
			}
			rawMan, _ := json.Marshal(man)
			if err := srv.store.PutManifest(ctx, id, rawMan); err != nil {
				t.Fatal(err)
			}
			if err := srv.accounts.MarkFinal(ctx, owner, id); err != nil {
				t.Fatal(err)
			}
		}
	}

	idDone := "22222222-1111-4111-8111-000000000001"
	idErr := "22222222-1111-4111-8111-000000000002"
	idQuota := "22222222-1111-4111-8111-000000000003"
	idStopped := "22222222-1111-4111-8111-000000000004"
	idLive := "22222222-1111-4111-8111-000000000005"

	// 1. idDone: oldest created (t1), private/hidden, completed at t1+10s, BUT receives a very recent trace at now-1m (latest updated!), 90k tokens, 4 moments, expires in 2 days (soonest expiry!).
	seedStep(idDone, "Completed Heavy Token Step", contract.VisPrivate, tenant.DiscHidden, t1, true, t1.Add(10*time.Second).Format(time.RFC3339Nano), contract.StepStatusCompleted, "", &days2, false)
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "s1-1", RunID: idDone, Kind: "user_prompt", Ts: t1.Add(time.Second).Format(time.RFC3339Nano), TsUnix: t1.Add(time.Second).UnixNano(), Harness: "claude-code", Model: "claude-opus-4-6", Text: "Prompt 1"},
		{ID: "s1-2", RunID: idDone, Kind: "thought", Ts: t1.Add(3 * time.Second).Format(time.RFC3339Nano), TsUnix: t1.Add(3 * time.Second).UnixNano(), Harness: "claude-code", Model: "claude-opus-4-6", Text: "Deep analysis", InputTokens: 80000, OutputTokens: 10000, TotalTokens: 90000},
		{ID: "s1-3", RunID: idDone, Kind: "tool_call", Ts: t1.Add(5 * time.Second).Format(time.RFC3339Nano), TsUnix: t1.Add(5 * time.Second).UnixNano(), ToolName: "Edit", Text: "Edit"},
		{ID: "s1-4", RunID: idDone, Kind: "assistant_response", Ts: now.Add(-1 * time.Minute).Format(time.RFC3339Nano), TsUnix: now.Add(-1 * time.Minute).UnixNano(), Text: "Late followup summary"},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. idErr: created t2, team/team, error outcome, completed at t2+3m (180s duration — longest finalized!), 5k tokens, 1 moment, expires in 30 days.
	seedStep(idErr, "Failed Deploy Step", contract.VisTeam, tenant.DiscTeam, t2, true, t2.Add(180*time.Second).Format(time.RFC3339Nano), contract.StepStatusError, "Deploy script exited 1", &days30, false)
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "s2-1", RunID: idErr, Kind: "thought", Ts: t2.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: t2.Add(2 * time.Second).UnixNano(), Harness: "codex", Model: "gpt-5", Text: "Running deploy", InputTokens: 4500, OutputTokens: 500, TotalTokens: 5000},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. idQuota: created t3, public/hidden, quota_exceeded via trace, completed at t3+30s, 20k tokens, 2 moments, keep forever (no expiry!).
	seedStep(idQuota, "Public Quota Step", contract.VisPublic, tenant.DiscHidden, t3, true, t3.Add(30*time.Second).Format(time.RFC3339Nano), "", "", nil, true)
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "s3-1", RunID: idQuota, Kind: "thought", Ts: t3.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: t3.Add(2 * time.Second).UnixNano(), Harness: "gemini-cli", Model: "gemini-2.5-pro", Text: "Batching queries", InputTokens: 18000, OutputTokens: 2000, TotalTokens: 20000},
		{ID: "s3-2", RunID: idQuota, Kind: "session", Ts: t3.Add(29 * time.Second).Format(time.RFC3339Nano), TsUnix: t3.Add(29 * time.Second).UnixNano(), Status: "MAX_TOKEN_BUDGET_EXCEEDED", Text: "Quota limit hit"},
	}); err != nil {
		t.Fatal(err)
	}

	// 4. idStopped: created t4, team/hidden, stopped_by_user, completed at now-2m (most recently completed!), 1k tokens, 6 moments.
	seedStep(idStopped, "Stopped Refactor Step", contract.VisTeam, tenant.DiscHidden, t4, true, now.Add(-2*time.Minute).Format(time.RFC3339Nano), contract.StepStatusStoppedByUser, "Canceled by user", &days30, false)
	var stopEvents []tenant.TraceEvent
	for m := 1; m <= 6; m++ {
		stopEvents = append(stopEvents, tenant.TraceEvent{
			ID: "s4-" + itoa(m), RunID: idStopped, Kind: "thought",
			Ts: t4.Add(time.Duration(m) * time.Second).Format(time.RFC3339Nano), TsUnix: t4.Add(time.Duration(m) * time.Second).UnixNano(),
			Harness: "cursor", Model: "claude-sonnet-4-5", Text: "Step thought " + itoa(m), TotalTokens: int64(100 * m),
		})
	}
	if err := srv.accounts.InsertTraceEvents(ctx, owner, stopEvents); err != nil {
		t.Fatal(err)
	}

	// 5. idLive: newest created (t5), private/hidden, running (not finalized!), 2k tokens, 1 moment.
	seedStep(idLive, "Live Running Step", contract.VisPrivate, tenant.DiscHidden, t5, false, "", "", "", &days30, false)
	if err := srv.accounts.InsertTraceEvents(ctx, owner, []tenant.TraceEvent{
		{ID: "s5-1", RunID: idLive, Kind: "thought", Ts: t5.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: t5.Add(2 * time.Second).UnixNano(), Harness: "antigravity", Model: "gemini-4-carbon", Text: "Streaming live work", TotalTokens: 2000},
	}); err != nil {
		t.Fatal(err)
	}

	fetchOrder := func(query string) ([]string, string) {
		t.Helper()
		res := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?"+query, "", testOwner)
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /app/steps?%s status=%d", query, res.StatusCode)
		}
		return extractStepRunIDsInOrder(body), body
	}

	// A. Status filters
	for st, wantID := range map[string]string{
		"running":         idLive,
		"completed":       idDone,
		"error":           idErr,
		"quota_exceeded":  idQuota,
		"stopped_by_user": idStopped,
	} {
		got, _ := fetchOrder("view=mine&status=" + st)
		if len(got) != 1 || got[0] != wantID {
			t.Fatalf("status=%s got %v, want [%s]", st, got, wantID)
		}
	}

	// B. Visibility & Discoverability filters
	visPub, _ := fetchOrder("view=mine&visibility=public")
	if len(visPub) != 1 || visPub[0] != idQuota {
		t.Fatalf("visibility=public got %v, want [%s]", visPub, idQuota)
	}
	visTeamHidden, _ := fetchOrder("view=mine&visibility=team&discoverability=hidden")
	if len(visTeamHidden) != 1 || visTeamHidden[0] != idStopped {
		t.Fatalf("visibility=team&discoverability=hidden got %v, want [%s]", visTeamHidden, idStopped)
	}
	discTeam, _ := fetchOrder("view=mine&discoverability=team")
	if len(discTeam) != 1 || discTeam[0] != idErr {
		t.Fatalf("discoverability=team got %v, want [%s]", discTeam, idErr)
	}

	// C. Sort orders (tested in both Cards and List layouts!)
	createdAsc, _ := fetchOrder("view=mine&sort=created&dir=asc")
	if len(createdAsc) != 5 || createdAsc[0] != idDone || createdAsc[4] != idLive {
		t.Fatalf("sort=created&dir=asc got %v", createdAsc)
	}

	byTokens, _ := fetchOrder("view=mine&sort=tokens")
	if len(byTokens) != 5 || byTokens[0] != idDone || byTokens[1] != idQuota {
		t.Fatalf("sort=tokens got %v, want [%s, %s, ...]", byTokens, idDone, idQuota)
	}

	byMoments, _ := fetchOrder("view=mine&sort=moments")
	if len(byMoments) != 5 || byMoments[0] != idStopped || byMoments[1] != idDone {
		t.Fatalf("sort=moments got %v, want [%s, %s, ...]", byMoments, idStopped, idDone)
	}

	byCompleted, _ := fetchOrder("view=mine&sort=completed")
	// idStopped completed at now-2m (newest finalized), while unfinalized idLive must sort last!
	if len(byCompleted) != 5 || byCompleted[0] != idStopped || byCompleted[4] != idLive {
		t.Fatalf("sort=completed got %v, want first=%s last(running)=%s", byCompleted, idStopped, idLive)
	}

	byUpdated, _ := fetchOrder("view=mine&sort=updated")
	// idDone received a trace at now-1m (most recent activity across all runs!).
	if len(byUpdated) != 5 || byUpdated[0] != idDone {
		t.Fatalf("sort=updated got %v, want first=%s", byUpdated, idDone)
	}

	byDurationFin, _ := fetchOrder("view=mine&status=error&sort=duration")
	if len(byDurationFin) != 1 || byDurationFin[0] != idErr {
		t.Fatalf("status=error&sort=duration got %v", byDurationFin)
	}
	byDurationAsc, _ := fetchOrder("view=mine&sort=duration&dir=asc")
	// Duration is first event to last event, or finalize when that is later.
	// idLive is one instant event (0). idQuota is ~28s. idErr is ~178s.
	// idStopped is ~13m through finalize. idDone's late follow-up is ~59m.
	wantDur := []string{idLive, idQuota, idErr, idStopped, idDone}
	if len(byDurationAsc) != len(wantDur) {
		t.Fatalf("sort=duration&dir=asc got %v, want %v", byDurationAsc, wantDur)
	}
	for i := range wantDur {
		if byDurationAsc[i] != wantDur[i] {
			t.Fatalf("sort=duration&dir=asc got %v, want %v", byDurationAsc, wantDur)
		}
	}

	byExpiry, _ := fetchOrder("view=mine&sort=expiry")
	// idDone has 2-day retention (expiring soonest!), while idQuota is keep-forever (must sort last!).
	if len(byExpiry) != 5 || byExpiry[0] != idDone || byExpiry[4] != idQuota {
		t.Fatalf("sort=expiry got %v, want soonest=%s and forever=%s last", byExpiry, idDone, idQuota)
	}

	// D. Concise List View (?layout=list) renders table rows in exact sorted order with concise metadata & filter guide.
	listOrder, listHTML := fetchOrder("view=mine&layout=list&sort=tokens")
	if len(listOrder) != 5 || listOrder[0] != idDone {
		t.Fatalf("layout=list&sort=tokens order got %v", listOrder)
	}
	for _, want := range []string{
		`data-steps-list`,
		`class="step-row`,
		`Filter &amp; sharing guide`,
		contract.FormatTokenSummary(90000),
		`>Delete</span>`,
	} {
		if !strings.Contains(listHTML, want) {
			t.Fatalf("layout=list missing %q:\n%s", want, listHTML)
		}
	}
}

func TestStepsViewListModeSortAndDeleteUXInChrome(t *testing.T) {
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
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 21, 19, 45, 0, 0, time.UTC)

	// Step 1: Completed with screenshot, 48k tokens, 12s duration
	res1 := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Redesign Steps Filter & Sort Bar","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Allow filtering on visibility, discoverability, and status, plus concise list view"}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, res1, &run1); err != nil {
		t.Fatal(err)
	}
	up1 := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 340, Y: 220, WindowTitle: "Steps · Cards & List", App: "Chrome", URL: "http://127.0.0.1:8080/app/steps",
	}, true)
	putPNG(t, up1.UploadURL, gridLabeled(t, "Steps view toolbar & list", 340, 220))
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ux-1", RunID: run1.RunID, Kind: "thought", Ts: baseTS.Add(4 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(4 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", Text: "Combining search scope, facet pills, sort controls, and list view.", InputTokens: 42000, OutputTokens: 6000, TotalTokens: 48000},
		{ID: "ux-2", RunID: run1.RunID, Kind: "assistant_response", Ts: baseTS.Add(12 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(12 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", Text: "Completed toolbar, sorting, delete pill, and concise list table."},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{}`).Body.Close()
	sh1Res := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", "{}")
	var sh1 contract.ShareResponse
	_ = decodeJSON(t, sh1Res, &sh1)
	sessionReq(t, http.MethodPatch, ts.URL+"/s/"+sh1.ShareID, `{"visibility":"team","discoverability":"team"}`, testOwner).Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Step 2: Error outcome, 9.5k tokens, 95s duration
	res2 := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Investigate Staging Webhook Timeout","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Reproduce 504 gateway timeout on Stripe webhook"}`)
	var run2 contract.CreateRunResponse
	if err := decodeJSON(t, res2, &run2); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ux-3", RunID: run2.RunID, Kind: "thought", Ts: baseTS.Add(20 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(20 * time.Second).Unix(), Harness: "claude-code", Model: "claude-sonnet-4-5", Text: "Checking upstream TLS handshake timeout.", InputTokens: 8500, OutputTokens: 1000, TotalTokens: 9500},
		{ID: "ux-4", RunID: run2.RunID, Kind: "tool_result", Ts: baseTS.Add(115 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(115 * time.Second).Unix(), Harness: "claude-code", Model: "claude-sonnet-4-5", ToolName: "Bash", Status: "error", Result: "curl: (28) Operation timed out after 30000 milliseconds"},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/finalize", `{"outcome":"error","reason":"Upstream webhook timed out"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run2.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Step 3: Live running step
	res3 := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Run Browser E2E Verification","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Verify cards view, concise list view, and delete button"}`)
	var run3 contract.CreateRunResponse
	if err := decodeJSON(t, res3, &run3); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "ux-5", RunID: run3.RunID, Kind: "thought", Ts: baseTS.Add(130 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(130 * time.Second).Unix(), Harness: "codex", Model: "gpt-5", Text: "Executing live browser checks.", InputTokens: 3100, OutputTokens: 400, TotalTokens: 3500},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+run3.RunID+"/share", "{}").Body.Close()

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1380, 940)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. Cards view + open Filter & sharing guide + select 1 step to verify upgraded bulk-delete & card delete pill UX.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card").length === 3 && !!document.querySelector(".steps-guide") && !!document.querySelector(".btn-step-delete")`)

	cardsUX := evalJS(t, ws, `(function(){
		var bulkBtn = document.querySelector("#bulk-delete button.bulk-btn");
		var initiallyDisabled = !!bulkBtn.disabled;
		document.querySelector("details.steps-guide").open = true;
		var firstBox = document.querySelector('input[type="checkbox"][form="bulk-delete"]');
		firstBox.checked = true;
		firstBox.dispatchEvent(new Event("change", {bubbles: true}));
		var enabledAfterCheck = !bulkBtn.disabled && document.getElementById("bulk-delete").getAttribute("data-selected") === "true";
		var overflow = document.documentElement.scrollWidth > document.documentElement.clientWidth + 1;
		return JSON.stringify({initiallyDisabled: initiallyDisabled, enabledAfterCheck: enabledAfterCheck, overflow: overflow});
	})()`)
	if cardsUX != `{"initiallyDisabled":true,"enabledAfterCheck":true,"overflow":false}` {
		t.Fatalf("unexpected cards UX state: %s", cardsUX)
	}
	time.Sleep(1100 * time.Millisecond)

	// 2. Switch to Concise List View (?layout=list) sorted by Tokens -> run1 (48k) first, run2 (9.5k) second, run3 (3.5k) third!
	listHref := evalJS(t, ws, `document.querySelector('.layout-seg a[href*="layout=list"]').href`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": listHref + "&sort=tokens"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("table.steps-table tbody tr.step-row").length === 3`)
	time.Sleep(1100 * time.Millisecond)

	listMetrics := evalJS(t, ws, `(function(){
		var rows = document.querySelectorAll("table.steps-table tbody tr.step-row");
		var ids = [];
		for (var i = 0; i < rows.length; i++) ids.push(rows[i].getAttribute("data-run-id"));
		return JSON.stringify({
			ids: ids,
			overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
			hasSelectAll: !!document.getElementById("list-select-all")
		});
	})()`)
	wantList := `{"ids":["` + run1.RunID + `","` + run2.RunID + `","` + run3.RunID + `"],"overflow":false,"hasSelectAll":true}`
	if listMetrics != wantList {
		t.Fatalf("unexpected list view state:\ngot:  %s\nwant: %s", listMetrics, wantList)
	}

	// 3. Filter in List View by status=error via facet dropdown -> narrows cleanly to run2 with active filter pill!
	evalJS(t, ws, `(function(){
		var sel = document.querySelector('select[name="status"]');
		sel.value = "error";
		sel.dispatchEvent(new Event("change", {bubbles: true}));
		return "ok";
	})()`)
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `new URLSearchParams(location.search).get("status") === "error" && document.querySelectorAll("tr.step-row").length === 1`)
	time.Sleep(1100 * time.Millisecond)

	if evalJS(t, ws, `document.querySelector("tr.step-row").getAttribute("data-run-id")`) != run2.RunID {
		t.Fatalf("expected status=error row to be %s", run2.RunID)
	}
}

func TestStepsViewWithErrorsFilterInChrome(t *testing.T) {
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
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatal(err)
	}
	baseTS := time.Date(2026, 11, 22, 0, 15, 0, 0, time.UTC)

	// Step 1: Clean completed step (0 errors).
	resClean := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Clean Marketing Copy Check","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Verify pricing page headings and links"}`)
	var cleanRun contract.CreateRunResponse
	if err := decodeJSON(t, resClean, &cleanRun); err != nil {
		t.Fatal(err)
	}
	upClean := postFrame(t, ts, cleanRun.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Format(time.RFC3339),
		X: 260, Y: 180, WindowTitle: "Pricing · 23step", App: "Chrome", URL: "http://127.0.0.1:8080/pricing",
	}, true)
	putPNG(t, upClean.UploadURL, gridLabeled(t, "Clean run · 0 errors", 260, 180))
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "we-clean-1", RunID: cleanRun.RunID, Kind: "tool_result", Ts: baseTS.Add(3 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(3 * time.Second).Unix(), Harness: "claude-code", Model: "claude-sonnet-4-5", ToolName: "Bash", Status: "ok", Result: "All links verified (200 OK)", InputTokens: 3200, OutputTokens: 410, TotalTokens: 3610},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+cleanRun.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+cleanRun.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Step 2: Completed step that hit 2 errors (1 failed command + 1 tool error) and recovered.
	resRecovered := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Add With Errors Step Filter","screen_w":1280,"screen_h":800,"scale":1,"prompt":"In steps list, add a filter that can select steps with errors"}`)
	var recoveredRun contract.CreateRunResponse
	if err := decodeJSON(t, resRecovered, &recoveredRun); err != nil {
		t.Fatal(err)
	}
	upRec := postFrame(t, ts, recoveredRun.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: baseTS.Add(10 * time.Second).Format(time.RFC3339),
		X: 440, Y: 240, WindowTitle: "Steps · With errors", App: "Chrome", URL: "http://127.0.0.1:8080/app/steps?has_errors=1",
	}, true)
	putPNG(t, upRec.UploadURL, gridLabeled(t, "Recovered after 2 errors", 440, 240))
	exitFail := 1
	durMS := 290
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: recoveredRun.RunID, Command: "go test ./internal/api -run TestSteps", StartedAt: baseTS.Add(12 * time.Second).Format(time.RFC3339), DurationMS: &durMS, ExitCode: &exitFail,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "we-rec-1", RunID: recoveredRun.RunID, Kind: "tool_result", Ts: baseTS.Add(13 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(13 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", ToolName: "edit_file", Status: "error", Result: "Target snippet did not match", InputTokens: 5400, OutputTokens: 690, TotalTokens: 6090},
		{ID: "we-rec-2", RunID: recoveredRun.RunID, Kind: "assistant_response", Ts: baseTS.Add(19 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(19 * time.Second).Unix(), Harness: "antigravity", Model: "gemini-4-carbon", Status: "STATUS_CODE_UNSET", Text: "Added With errors quick filter, clickable error chips, and tests."},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+recoveredRun.RunID+"/finalize", `{}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+recoveredRun.RunID+"/share", "{}").Body.Close()
	time.Sleep(15 * time.Millisecond)

	// Step 3: Failed step (outcome=error).
	resFailed := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"Staging DB Migration Dry-Run","screen_w":1280,"screen_h":800,"scale":1,"prompt":"Verify migration lock behavior under contention"}`)
	var failedRun contract.CreateRunResponse
	if err := decodeJSON(t, resFailed, &failedRun); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, caller, []tenant.TraceEvent{
		{ID: "we-fail-1", RunID: failedRun.RunID, Kind: "thought", Ts: baseTS.Add(25 * time.Second).Format(time.RFC3339), TsUnix: baseTS.Add(25 * time.Second).Unix(), Harness: "codex", Model: "gpt-5", Text: "Acquiring advisory lock 230230.", InputTokens: 2800, OutputTokens: 320, TotalTokens: 3120},
	}); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+failedRun.RunID+"/finalize", `{"outcome":"error","reason":"lock timeout exceeded"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+failedRun.RunID+"/share", "{}").Body.Close()

	var extraArgs []string
	if ln, lerr := net.Listen("tcp", "127.0.0.1:9222"); lerr == nil {
		_ = ln.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222")
	} else if ln2, lerr2 := net.Listen("tcp", "127.0.0.1:0"); lerr2 == nil {
		freePort := ln2.Addr().(*net.TCPAddr).Port
		_ = ln2.Close()
		extraArgs = append(extraArgs, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(freePort))
	}
	port, ws, logBuf := launchChrome(t, extraArgs...)
	setChromeWindow(t, port, ws, 1380, 940)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	// 1. Open /app/steps: all 3 steps visible, #steps-with-errors button rendered & aria-pressed="false".
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll("li.step-card").length === 3 && !!document.getElementById("steps-with-errors")`)
	time.Sleep(1100 * time.Millisecond)

	if evalJS(t, ws, `document.getElementById("steps-with-errors").getAttribute("aria-pressed")`) != "false" {
		t.Fatal("expected #steps-with-errors aria-pressed=false initially")
	}

	// 2. Click "With errors" (#steps-with-errors) -> narrows to the 2 error-bearing steps (both failedRun AND recoveredRun!).
	withErrorsHref := evalJS(t, ws, `document.getElementById("steps-with-errors").href`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": withErrorsHref})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `new URLSearchParams(location.search).get("has_errors") === "1" && document.querySelectorAll("li.step-card").length === 2`)
	time.Sleep(1100 * time.Millisecond)

	filteredCardsState := evalJS(t, ws, `JSON.stringify({
		pressed: document.getElementById("steps-with-errors").getAttribute("aria-pressed"),
		activePill: !!document.querySelector(".active-pill-errors"),
		activeChips: document.querySelectorAll("a.chip-errors.has-errors.is-active").length,
		overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1
	})`)
	if filteredCardsState != `{"pressed":"true","activePill":true,"activeChips":2,"overflow":false}` {
		t.Fatalf("unexpected filtered cards state: %s", filteredCardsState)
	}

	// 3. Switch to List layout while has_errors=1 is active -> preserves filter on 2 concise rows with zero overflow.
	listWithErrHref := evalJS(t, ws, `document.querySelector('.layout-seg a[href*="layout=list"]').href`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": listWithErrHref})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `new URLSearchParams(location.search).get("layout") === "list" && new URLSearchParams(location.search).get("has_errors") === "1" && document.querySelectorAll("tr.step-row").length === 2`)
	time.Sleep(1100 * time.Millisecond)

	// 4. Click an active .chip-errors on a row to toggle the error filter off -> all 3 rows appear again.
	toggleOffHref := evalJS(t, ws, `document.querySelector("tr.step-row a.chip-errors.is-active").href`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": toggleOffHref})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!new URLSearchParams(location.search).get("has_errors") && document.querySelectorAll("tr.step-row").length === 3`)
	time.Sleep(1100 * time.Millisecond)
}
