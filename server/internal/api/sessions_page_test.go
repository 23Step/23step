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

func TestSessionsPageGroupsRunsAndSurfacesMetadata(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner, ServeMCP: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 1. Create foreground Turn 1 in session "gemini-agent-conv-alpha"
	fg1Res := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 2,
		"session_id": "gemini-agent-conv-alpha",
		"conversation_id": "conv-alpha",
		"session_title": "Rename Moments to Steps & Add Sessions",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "feat/sessions",
		"workspace": "/Users/dev/23step.com",
		"prompt": "Audit the stop hook and rename moments to steps"
	}`)
	var fg1 contract.CreateRunResponse
	if err := decodeJSON(t, fg1Res, &fg1); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+fg1.RunID+"/commands", `{"command":"go test ./internal/...","exit_code":0,"duration_ms":420}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+fg1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 2. Create a linked subagent background run (different session_id, linked via previous_step = fg1.RunID) that gets killed!
	subRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 2,
		"session_id": "gemini-agent-sub-browser-1",
		"conversation_id": "sub-browser-1",
		"session_title": "Rename Moments to Steps & Add Sessions",
		"agent_name": "browser",
		"agent_role": "QA BrowserVerifier",
		"git_repo": "KonradJanica/23step.com",
		"git_branch": "feat/sessions",
		"is_background": true,
		"background_kind": "subagent",
		"previous_step": "`+fg1.RunID+`",
		"prompt": "[QA BrowserVerifier] Check /app/sessions layout"
	}`)
	var sub contract.CreateRunResponse
	if err := decodeJSON(t, subRes, &sub); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/commands", `{"command":"chromium --headless","exit_code":137,"duration_ms":900}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/finalize", `{"outcome":"stopped","killed":true}`).Body.Close()

	// 3. Verify StepDocument on subagent run surfaces RunURL, Killed, RunStatusLabel="Killed", AgentName, AgentRole, GitRepo, GitBranch!
	subShareRes := authed(t, ts, http.MethodPost, "/runs/"+sub.RunID+"/share", `{}`)
	var subShare contract.ShareResponse
	if err := decodeJSON(t, subShareRes, &subShare); err != nil {
		t.Fatal(err)
	}
	if subShare.RunURL == "" || subShare.RunURL != subShare.StepURL {
		t.Fatalf("expected ShareResponse.RunURL == StepURL, got %+v", subShare)
	}
	subDocRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+subShare.ShareID+".json", "", testOwner)
	var subDoc contract.StepDocument
	if err := decodeJSON(t, subDocRes, &subDoc); err != nil {
		t.Fatal(err)
	}
	if !subDoc.Killed || subDoc.StepStatusLabel != "Killed" {
		t.Fatalf("expected Killed=true and status_label=Killed, got killed=%v label=%q status=%q", subDoc.Killed, subDoc.StepStatusLabel, subDoc.StepStatus)
	}
	if subDoc.AgentName != "browser" || subDoc.AgentRole != "QA BrowserVerifier" || subDoc.SessionTitle != "Rename Moments to Steps & Add Sessions" || subDoc.GitRepo != "KonradJanica/23step.com" || subDoc.GitBranch != "feat/sessions" {
		t.Fatalf("unexpected session/agent metadata on StepDocument: %+v", subDoc)
	}

	// 4. Verify GET /app/sessions (JSON) groups fg1 + sub into a single session with RunCount=2, ForegroundCount=1, BackgroundCount=1, and subagent Killed=true.
	// Also create a second session whose foreground run was killed so top-level session Killed=true is verified too.
	fgKilledRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 2,
		"session_id": "gemini-agent-conv-killed",
		"conversation_id": "conv-killed",
		"session_title": "Aborted Investigation",
		"prompt": "Stop immediately"
	}`)
	var fgKilled contract.CreateRunResponse
	if err := decodeJSON(t, fgKilledRes, &fgKilled); err != nil {
		t.Fatal(err)
	}
	authed(t, ts, http.MethodPost, "/runs/"+fgKilled.RunID+"/commands", `{"command":"sleep 10","exit_code":130,"duration_ms":100}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+fgKilled.RunID+"/finalize", `{"outcome":"stopped","killed":true}`).Body.Close()

	jsonReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions", nil)
	jsonReq.Header.Set("Accept", "application/json")
	jsonReq.AddCookie(stepCookie(testOwner))
	jsonRes, err := http.DefaultClient.Do(jsonReq)
	if err != nil {
		t.Fatal(err)
	}
	var listPayload struct {
		Count    int             `json:"count"`
		Sessions []listedSession `json:"sessions"`
	}
	if err := decodeJSON(t, jsonRes, &listPayload); err != nil {
		t.Fatal(err)
	}
	if listPayload.Count != 2 || len(listPayload.Sessions) != 2 {
		t.Fatalf("expected 2 grouped sessions, got count=%d sessions=%+v", listPayload.Count, listPayload.Sessions)
	}
	gotKilledSess := listPayload.Sessions[0]
	gotSess := listPayload.Sessions[1]
	if gotKilledSess.SessionID != "gemini-agent-conv-killed" || !gotKilledSess.Killed || gotKilledSess.StatusLabel != "Killed" {
		t.Fatalf("expected foreground killed session to have Killed=true and StatusLabel=Killed, got %+v", gotKilledSess)
	}
	if gotSess.SessionID != "gemini-agent-conv-alpha" || gotSess.ConversationID != "conv-alpha" {
		t.Fatalf("unexpected session IDs: %+v", gotSess)
	}
	if gotSess.Title != "Rename Moments to Steps & Add Sessions" || gotSess.RunCount != 2 || gotSess.ForegroundCount != 1 || gotSess.BackgroundCount != 1 || gotSess.RepoLabel != "KonradJanica/23step.com@feat/sessions" {
		t.Fatalf("unexpected grouped session stats: %+v", gotSess)
	}
	if len(gotSess.PreviewRuns) != 2 || !gotSess.PreviewRuns[1].Killed || gotSess.PreviewRuns[1].StatusLabel != "Killed" {
		t.Fatalf("expected subagent preview run to show Killed, got %+v", gotSess.PreviewRuns)
	}

	// 5. Verify GET /app/sessions HTML renders title, repo@branch, agent pill, Killed status, and link to /app/sessions/{id}.
	htmlRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	htmlBody := readBody(t, htmlRes)
	if htmlRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/sessions status=%d", htmlRes.StatusCode)
	}
	for _, want := range []string{
		"Rename Moments to Steps &amp; Add Sessions",
		"KonradJanica/23step.com@feat/sessions",
		"QA BrowserVerifier",
		"Killed",
		"2 runs",
		"/app/sessions/gemini-agent-conv-alpha",
	} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("GET /app/sessions HTML missing %q\n%s", want, htmlBody)
		}
	}

	// 6. Verify GET /app/sessions/{id} detail page renders both runs latest-first + workspace & conversation_id.
	detailRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions/gemini-agent-conv-alpha", "", testOwner)
	detailBody := readBody(t, detailRes)
	if detailRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/sessions/{id} status=%d", detailRes.StatusCode)
	}
	for _, want := range []string{
		"Rename Moments to Steps &amp; Add Sessions",
		"conv-alpha",
		"/Users/dev/23step.com",
		"Audit the stop hook and rename moments to steps",
		"[QA BrowserVerifier] Check /app/sessions layout",
		"Subagent",
	} {
		if !strings.Contains(detailBody, want) {
			t.Fatalf("GET /app/sessions/{id} HTML missing %q", want)
		}
	}
	subIdx := strings.Index(detailBody, `data-run-id="`+sub.RunID+`"`)
	fg1Idx := strings.Index(detailBody, `data-run-id="`+fg1.RunID+`"`)
	if subIdx < 0 || fg1Idx < 0 || subIdx >= fg1Idx {
		t.Fatalf("GET /app/sessions/{id} HTML expected latest run (%s) before earlier run (%s), got indices sub=%d fg1=%d", sub.RunID, fg1.RunID, subIdx, fg1Idx)
	}
	detailJSONReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions/gemini-agent-conv-alpha", nil)
	detailJSONReq.Header.Set("Accept", "application/json")
	detailJSONReq.AddCookie(stepCookie(testOwner))
	detailJSONRes, err := http.DefaultClient.Do(detailJSONReq)
	if err != nil {
		t.Fatal(err)
	}
	var detailPayload listedSession
	if err := decodeJSON(t, detailJSONRes, &detailPayload); err != nil {
		t.Fatal(err)
	}
	if len(detailPayload.PreviewRuns) != 2 || detailPayload.PreviewRuns[0].ID != sub.RunID || detailPayload.PreviewRuns[1].ID != fg1.RunID {
		t.Fatalf("GET /app/sessions/{id} JSON expected latest-first runs [%s, %s], got %+v", sub.RunID, fg1.RunID, detailPayload.PreviewRuns)
	}

	// 7. Verify GET /app/runs and canonical MCP tools (get_run_summary with view=sessions & view=runs, inspect_step) work with runs:read!
	runsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/runs?session_id=gemini-agent-conv-alpha&kind=all", "", testOwner)
	runsBody := readBody(t, runsRes)
	if runsRes.StatusCode != http.StatusOK || !strings.Contains(runsBody, "Rename Moments to Steps &amp; Add Sessions") || !strings.Contains(runsBody, "KonradJanica/23step.com@feat/sessions") {
		t.Fatalf("GET /app/runs?session_id=... missing session metadata:\n%s", runsBody)
	}

	readKey, _, err := srv.accounts.CreateKey(context.Background(), mustPrincipal(t, srv), "runs-reader", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	mcpSessions := mcpCall(t, ts.URL, readKey, "get_run_summary", map[string]any{"view": "sessions"})
	if mcpSessions.IsError || !strings.Contains(textOfMCP(mcpSessions), "gemini-agent-conv-alpha|") || !strings.Contains(textOfMCP(mcpSessions), "|2|KonradJanica/23step.com@feat/sessions|QA BrowserVerifier|Rename Moments to Steps & Add Sessions") || !strings.Contains(textOfMCP(mcpSessions), "gemini-agent-conv-killed|killed|1|") {
		t.Fatalf("MCP get_run_summary(view=sessions) unexpected:\n%s", textOfMCP(mcpSessions))
	}
	mcpRun := mcpCall(t, ts.URL, readKey, "get_run_summary", map[string]any{"run_id": sub.RunID})
	if mcpRun.IsError || !strings.Contains(textOfMCP(mcpRun), "killed=true") || !strings.Contains(textOfMCP(mcpRun), "QA BrowserVerifier") {
		t.Fatalf("MCP get_run_summary(run_id) unexpected:\n%s", textOfMCP(mcpRun))
	}
	mcpStep := mcpCall(t, ts.URL, readKey, "inspect_step", map[string]any{"run_id": fg1.RunID, "step": 1})
	if mcpStep.IsError || !strings.Contains(textOfMCP(mcpStep), "go test ./internal/...") {
		t.Fatalf("MCP inspect_step unexpected:\n%s", textOfMCP(mcpStep))
	}
	var checkJSON map[string]any
	_ = json.Unmarshal([]byte(`{"ok":true}`), &checkJSON)
}

func TestSessionDetailPageSortsRunsLatestFirst(t *testing.T) {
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

	const sid = "sess-sort-latest-first"
	createRun := func(prompt, prevID string, isBg bool) string {
		t.Helper()
		payload := map[string]any{
			"screen_w":      1440,
			"screen_h":      900,
			"scale":         1,
			"session_id":    sid,
			"session_title": "Session Ordering Verification",
			"prompt":        prompt,
			"is_background": isBg,
		}
		if prevID != "" {
			payload["previous_step"] = prevID
		}
		if isBg {
			payload["background_kind"] = "subagent"
		}
		raw, _ := json.Marshal(payload)
		res := authed(t, ts, http.MethodPost, "/runs", string(raw))
		var out contract.CreateRunResponse
		if err := decodeJSON(t, res, &out); err != nil {
			t.Fatal(err)
		}
		authed(t, ts, http.MethodPost, "/runs/"+out.RunID+"/commands", `{"command":"echo ok","exit_code":0,"duration_ms":50}`).Body.Close()
		authed(t, ts, http.MethodPost, "/runs/"+out.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
		return out.RunID
	}

	r1 := createRun("", "", false)
	time.Sleep(2 * time.Millisecond)
	r2 := createRun("Second turn subagent", r1, true)
	time.Sleep(2 * time.Millisecond)
	r3 := createRun("", r1, false)

	// HTML should list r3 (latest, fallback label "Run 3"), then r2, then r1 (earliest, fallback label "Run 1").
	detailRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions/"+sid, "", testOwner)
	if detailRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/sessions/%s status=%d", sid, detailRes.StatusCode)
	}
	body := readBody(t, detailRes)
	i3 := strings.Index(body, `data-run-id="`+r3+`"`)
	i2 := strings.Index(body, `data-run-id="`+r2+`"`)
	i1 := strings.Index(body, `data-run-id="`+r1+`"`)
	if i3 < 0 || i2 < 0 || i1 < 0 || !(i3 < i2 && i2 < i1) {
		t.Fatalf("expected HTML run cards latest-first (r3 < r2 < r1), got indices r3=%d r2=%d r1=%d", i3, i2, i1)
	}
	lbl3 := strings.Index(body, ">Run 3</a>")
	lbl1 := strings.Index(body, ">Run 1</a>")
	if lbl3 < 0 || lbl1 < 0 || lbl3 >= lbl1 {
		t.Fatalf("expected chronological fallback labels rendered latest-first (Run 3 before Run 1), got lbl3=%d lbl1=%d", lbl3, lbl1)
	}

	// JSON should return runs in the same latest-first order.
	jReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions/"+sid, nil)
	jReq.Header.Set("Accept", "application/json")
	jReq.AddCookie(stepCookie(testOwner))
	jRes, err := http.DefaultClient.Do(jReq)
	if err != nil {
		t.Fatal(err)
	}
	var sessDoc listedSession
	if err := decodeJSON(t, jRes, &sessDoc); err != nil {
		t.Fatal(err)
	}
	if len(sessDoc.PreviewRuns) != 3 || sessDoc.PreviewRuns[0].ID != r3 || sessDoc.PreviewRuns[1].ID != r2 || sessDoc.PreviewRuns[2].ID != r1 {
		t.Fatalf("expected JSON runs [%s, %s, %s], got %+v", r3, r2, r1, sessDoc.PreviewRuns)
	}
}
