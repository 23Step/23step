package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestLiveSessionCompleteAndBackgroundAPI(t *testing.T) {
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

	ctx := context.Background()

	// Second org member (teammate) and a read-only API key for owner.
	teammateEmail := testMember
	readOnlyKey, _, err := srv.accounts.CreateKey(ctx, mustPrincipal(t, srv), "ro-overlay", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatalf("CreateKey read-only: %v", err)
	}

	bearerReq := func(method, path, token, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	sessionPost := func(path, email, origin, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if email != "" {
			sum := sha256.Sum256([]byte("step23-session:" + testToken))
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], email, time.Now().Add(time.Hour))})
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Create a 2-turn foreground session owned by testOwner (turn 1 completed, turn 2 running).
	c1Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-cloud-1","run_name":"Turn 1","prompt":"Build feature part one"}`)
	var c1 contract.CreateRunResponse
	if err := decodeJSON(t, c1Res, &c1); err != nil {
		t.Fatal(err)
	}
	fin1Res := authed(t, ts, http.MethodPost, "/runs/"+c1.RunID+"/finalize", `{"outcome":"completed"}`)
	readBody(t, fin1Res)
	if fin1Res.StatusCode != http.StatusOK {
		t.Fatalf("finalize c1 = %d", fin1Res.StatusCode)
	}
	c2Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-cloud-1","previous_step":"`+c1.RunID+`","run_name":"Turn 2","prompt":"Build feature part two"}`)
	var c2 contract.CreateRunResponse
	if err := decodeJSON(t, c2Res, &c2); err != nil {
		t.Fatal(err)
	}

	// Auth & security guards:
	// 1. Anonymous fails with 401.
	if res := sessionPost("/app/live/sessions/complete", "", ts.URL, `{"session_id":"sess-cloud-1"}`); res.StatusCode != http.StatusUnauthorized {
		readBody(t, res)
		t.Fatalf("anon complete = %d, want 401", res.StatusCode)
	}
	// 2. Read-only key fails with 403.
	if res := bearerReq(http.MethodPost, "/app/live/sessions/background", readOnlyKey, `{"session_id":"sess-cloud-1","background":true}`); res.StatusCode != http.StatusForbidden {
		readBody(t, res)
		t.Fatalf("read-only background = %d, want 403", res.StatusCode)
	}
	// 3. Cross-site session cookie POST fails with 403.
	if res := sessionPost("/app/live/sessions/complete", testOwner, "https://evil.example", `{"session_id":"sess-cloud-1"}`); res.StatusCode != http.StatusForbidden {
		readBody(t, res)
		t.Fatalf("cross-site complete = %d, want 403", res.StatusCode)
	}
	// 4. Teammate cannot complete or background owner's session (403).
	if res := sessionPost("/app/live/sessions/complete", teammateEmail, ts.URL, `{"session_id":"sess-cloud-1"}`); res.StatusCode != http.StatusForbidden {
		readBody(t, res)
		t.Fatalf("teammate complete = %d, want 403", res.StatusCode)
	}
	if res := sessionPost("/app/live/sessions/background", teammateEmail, ts.URL, `{"session_id":"sess-cloud-1","background":true}`); res.StatusCode != http.StatusForbidden {
		readBody(t, res)
		t.Fatalf("teammate background = %d, want 403", res.StatusCode)
	}

	// 5. Owner moves session to background via same-origin web session POST -> both turns become background.
	bgRes := sessionPost("/app/live/sessions/background", testOwner, ts.URL, `{"session_id":"sess-cloud-1","run_ids":["`+c2.RunID+`","`+c1.RunID+`"],"background":true}`)
	if bgRes.StatusCode != http.StatusOK {
		t.Fatalf("owner background = %d: %s", bgRes.StatusCode, readBody(t, bgRes))
	}
	var bgOut struct {
		OK           bool     `json:"ok"`
		IsBackground bool     `json:"is_background"`
		UpdatedRuns  int      `json:"updated_runs"`
		RunIDs       []string `json:"run_ids"`
	}
	if err := decodeJSON(t, bgRes, &bgOut); err != nil {
		t.Fatal(err)
	}
	if !bgOut.OK || !bgOut.IsBackground || bgOut.UpdatedRuns != 2 {
		t.Fatalf("unexpected background output: %+v", bgOut)
	}

	// Live snapshot reflects both runs in Background immediately.
	snapRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	foundC1, foundC2 := false, false
	for _, ag := range snap.Agents {
		if ag.RunID == c1.RunID {
			foundC1 = true
			if !ag.IsBackground || ag.BackgroundKind != "background" {
				t.Fatalf("c1 expected background, got bg=%v kind=%q", ag.IsBackground, ag.BackgroundKind)
			}
		}
		if ag.RunID == c2.RunID {
			foundC2 = true
			if !ag.IsBackground || ag.BackgroundKind != "background" || !ag.Running {
				t.Fatalf("c2 expected running background, got bg=%v kind=%q running=%v", ag.IsBackground, ag.BackgroundKind, ag.Running)
			}
		}
	}
	if !foundC1 || !foundC2 {
		t.Fatalf("snapshot missing expected runs: foundC1=%v foundC2=%v", foundC1, foundC2)
	}

	// Reconciler sync must match existing moved-to-background runs without creating duplicates.
	recPayload, _ := json.Marshal(contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{
			{
				Harness:           "claude-code",
				SessionID:         "sess-cloud-1",
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{
					{Prompt: "Build feature part one", Finalized: true},
					{
						Prompt:    "Build feature part two",
						Finalized: false,
						Steps: []contract.ReconcileStep{
							{Kind: "tool_call", ToolName: "Read", Ts: time.Now().UTC().Format(time.RFC3339Nano)},
						},
					},
				},
			},
		},
	})
	recRes := authed(t, ts, http.MethodPost, "/runs/reconcile", string(recPayload))
	var recOut contract.ReconcileResponse
	if err := decodeJSON(t, recRes, &recOut); err != nil {
		t.Fatal(err)
	}
	if recOut.RunsCreated != 0 {
		t.Fatalf("reconcile created %d duplicate runs for moved-to-background session", recOut.RunsCreated)
	}

	// 6. Owner forces session to completed via API key (Desktop Overlay path).
	compRes := authed(t, ts, http.MethodPost, "/app/live/sessions/complete", `{"session_id":"sess-cloud-1","run_ids":["`+c2.RunID+`"]}`)
	if compRes.StatusCode != http.StatusOK {
		t.Fatalf("owner complete = %d: %s", compRes.StatusCode, readBody(t, compRes))
	}
	var compOut struct {
		OK            bool     `json:"ok"`
		CompletedRuns int      `json:"completed_runs"`
		RunIDs        []string `json:"run_ids"`
	}
	if err := decodeJSON(t, compRes, &compOut); err != nil {
		t.Fatal(err)
	}
	if !compOut.OK || compOut.CompletedRuns != 1 {
		t.Fatalf("unexpected complete output: %+v", compOut)
	}

	// Reconciler & trailing OTLP tool_call must NOT reopen manually completed c2.
	recPayload2, _ := json.Marshal(contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{
			{
				Harness:   "claude-code",
				SessionID: "sess-cloud-1",
				Runs: []contract.ReconcileRun{
					{Prompt: "Build feature part one", Finalized: true},
					{
						RunID:     c2.RunID,
						Prompt:    "Build feature part two",
						Finalized: false,
						Steps: []contract.ReconcileStep{
							{Kind: "tool_call", ToolName: "Edit", Ts: time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339Nano)},
						},
					},
				},
			},
		},
	})
	recRes2 := authed(t, ts, http.MethodPost, "/runs/reconcile", string(recPayload2))
	readBody(t, recRes2)
	if recRes2.StatusCode != http.StatusOK {
		t.Fatalf("reconcile2 = %d", recRes2.StatusCode)
	}

	nowNs := uint64(time.Now().UTC().Add(3 * time.Second).UnixNano())
	otlpBytes, _ := protojson.Marshal(&colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: c2.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           []byte("1234567890123456"),
					SpanId:            []byte("12345678"),
					Name:              "tool_call",
					StartTimeUnixNano: nowNs,
					EndTimeUnixNano:   nowNs + 1000,
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "PreToolUse"}}},
						{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Bash"}}},
					},
				}},
			}},
		}},
	})
	otlpRes := authed(t, ts, http.MethodPost, "/v1/traces", string(otlpBytes))
	readBody(t, otlpRes)
	if otlpRes.StatusCode != http.StatusOK {
		t.Fatalf("otlp trailing = %d", otlpRes.StatusCode)
	}

	gotC2, err := srv.accounts.GetRun(ctx, tenant.Principal{OrgID: tenant.SeedOrgID, Email: testOwner, Scopes: map[string]bool{tenant.ScopeRead: true}}, c2.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotC2.Finalized || !isManualCompletedOutcome(gotC2.Outcome, gotC2.OutcomeDetail) {
		t.Fatalf("c2 should remain manually completed, got finalized=%v outcome=%q detail=%q", gotC2.Finalized, gotC2.Outcome, gotC2.OutcomeDetail)
	}

	// 7. New run created in the backgrounded session inherits is_background=true.
	c3Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-cloud-1","run_name":"Turn 3","prompt":"Build feature part three"}`)
	var c3 contract.CreateRunResponse
	if err := decodeJSON(t, c3Res, &c3); err != nil {
		t.Fatal(err)
	}
	gotC3, err := srv.accounts.GetRun(ctx, tenant.Principal{OrgID: tenant.SeedOrgID, Email: testOwner, Scopes: map[string]bool{tenant.ScopeRead: true}}, c3.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotC3.IsBackground || gotC3.BackgroundKind != "background" {
		t.Fatalf("c3 should inherit background from session, got bg=%v kind=%q", gotC3.IsBackground, gotC3.BackgroundKind)
	}

	// 8. Owner moves session back to foreground (background: false).
	fgRes := sessionPost("/app/live/sessions/background", testOwner, ts.URL, `{"session_id":"sess-cloud-1","background":false}`)
	if fgRes.StatusCode != http.StatusOK {
		t.Fatalf("owner foreground = %d: %s", fgRes.StatusCode, readBody(t, fgRes))
	}
	readBody(t, fgRes)
	gotC3After, err := srv.accounts.GetRun(ctx, tenant.Principal{OrgID: tenant.SeedOrgID, Email: testOwner, Scopes: map[string]bool{tenant.ScopeRead: true}}, c3.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if gotC3After.IsBackground || gotC3After.BackgroundKind != "" {
		t.Fatalf("c3 should be back in foreground, got bg=%v kind=%q", gotC3After.IsBackground, gotC3After.BackgroundKind)
	}

	// 9. Finalized waiting_for_user session (unanswered AskUserQuestion) can be forced to completed.
	cWaitRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-cloud-wait","run_name":"Ask turn","prompt":"Ask before deploy"}`)
	var cWait contract.CreateRunResponse
	if err := decodeJSON(t, cWaitRes, &cWait); err != nil {
		t.Fatal(err)
	}
	askNs := uint64(time.Now().UTC().UnixNano())
	askBytes, _ := protojson.Marshal(&colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: cWait.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           []byte("abcdef1234567890"),
					SpanId:            []byte("abcdef12"),
					Name:              "AskUserQuestion",
					StartTimeUnixNano: askNs,
					EndTimeUnixNano:   askNs + 1000,
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "PreToolUse"}}},
						{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "AskUserQuestion"}}},
						{Key: "gen_ai.tool.call.arguments", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: `{"questions":[{"question":"Deploy now?"}]}`}}},
					},
				}},
			}},
		}},
	})
	askRes := authed(t, ts, http.MethodPost, "/v1/traces", string(askBytes))
	readBody(t, askRes)
	finWaitRes := authed(t, ts, http.MethodPost, "/runs/"+cWait.RunID+"/finalize", `{"outcome":"completed"}`)
	readBody(t, finWaitRes)

	snapWaitRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snapWait livePayload
	if err := decodeJSON(t, snapWaitRes, &snapWait); err != nil {
		t.Fatal(err)
	}
	isWaitingBefore := false
	for _, ag := range snapWait.Agents {
		if ag.RunID == cWait.RunID && ag.Status == contract.StepStatusWaitingForUser {
			isWaitingBefore = true
		}
	}
	if !isWaitingBefore {
		t.Fatalf("expected cWait to be waiting_for_user before manual complete")
	}

	compWaitRes := sessionPost("/app/live/sessions/complete", testOwner, ts.URL, `{"session_id":"sess-cloud-wait","run_ids":["`+cWait.RunID+`"]}`)
	if compWaitRes.StatusCode != http.StatusOK {
		t.Fatalf("complete waiting = %d: %s", compWaitRes.StatusCode, readBody(t, compWaitRes))
	}
	readBody(t, compWaitRes)

	snapDoneRes := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
	var snapDone livePayload
	if err := decodeJSON(t, snapDoneRes, &snapDone); err != nil {
		t.Fatal(err)
	}
	for _, ag := range snapDone.Agents {
		if ag.RunID == cWait.RunID {
			if ag.Status != contract.StepStatusCompleted || ag.Stage != "completed" {
				t.Fatalf("expected cWait forced to completed, got status=%q stage=%q", ag.Status, ag.Stage)
			}
		}
	}

	// 10. Not found / bad request checks.
	if res := sessionPost("/app/live/sessions/complete", testOwner, ts.URL, `{"session_id":"does-not-exist"}`); res.StatusCode != http.StatusNotFound {
		readBody(t, res)
		t.Fatalf("unknown session complete = %d, want 404", res.StatusCode)
	}
	if res := sessionPost("/app/live/sessions/background", testOwner, ts.URL, `{}`); res.StatusCode != http.StatusBadRequest {
		readBody(t, res)
		t.Fatalf("empty payload background = %d, want 400", res.StatusCode)
	}
}

func TestLiveWidgetSessionActionsChrome(t *testing.T) {
	if !strings.Contains(string(viewer.NavJS), "data-session-bg-btn") {
		t.Skip("shared viewer NavJS does not include session action controls yet (pending 23Step/23step bump)")
	}
	webHasCompleteBtn := strings.Contains(string(viewer.NavJS), "data-session-complete-btn")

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

	// Create 2 running sessions + 1 completed session owned by testOwner, plus 1 shared org session owned by teammate.
	c1Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-alpha","session_title":"Refactor billing webhook retries","run_name":"Add retry backoff","prompt":"Add exponential backoff to webhook retries"}`)
	var c1 contract.CreateRunResponse
	if err := decodeJSON(t, c1Res, &c1); err != nil {
		t.Fatal(err)
	}
	c2Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-beta","session_title":"Investigate checkout latency spikes","run_name":"Profile SQL queries","prompt":"Profile slow SQL queries in checkout path"}`)
	var c2 contract.CreateRunResponse
	if err := decodeJSON(t, c2Res, &c2); err != nil {
		t.Fatal(err)
	}
	c3Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-done","session_title":"Update onboarding copy","run_name":"Polish welcome card","prompt":"Polish welcome card copy"}`)
	var c3 contract.CreateRunResponse
	if err := decodeJSON(t, c3Res, &c3); err != nil {
		t.Fatal(err)
	}
	fin3 := authed(t, ts, http.MethodPost, "/runs/"+c3.RunID+"/finalize", `{"outcome":"completed"}`)
	readBody(t, fin3)

	// Put testOwner and testMember in a shared team so teammate's team-shared session appears in testOwner's Live tab.
	ownerP := mustPrincipal(t, srv)
	team, err := srv.accounts.CreateTeam(context.Background(), ownerP, "Core Eng")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(context.Background(), ownerP, team.ID, testOwner); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(context.Background(), ownerP, team.ID, testMember); err != nil {
		t.Fatal(err)
	}

	// Teammate creates a team-visible running session -> owner sees it, but MUST NOT get Bg/× buttons on it.
	mateKey, _, err := srv.accounts.CreateKey(context.Background(), tenant.Principal{OrgID: tenant.SeedOrgID, Email: testMember, Session: true, Scopes: map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true, tenant.ScopeUI: true}}, "mate-rw", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeUI})
	if err != nil {
		t.Fatal(err)
	}
	mateReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs", strings.NewReader(`{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"sess-mate","session_title":"Teammate docs cleanup","run_name":"Docs cleanup","prompt":"Update API docs"}`))
	mateReq.Header.Set("Authorization", "Bearer "+mateKey)
	mateReq.Header.Set("Content-Type", "application/json")
	mateRes, err := http.DefaultClient.Do(mateReq)
	if err != nil {
		t.Fatal(err)
	}
	var cMate contract.CreateRunResponse
	if err := decodeJSON(t, mateRes, &cMate); err != nil {
		t.Fatal(err)
	}
	shareReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+cMate.RunID+"/share", strings.NewReader(`{}`))
	shareReq.Header.Set("Authorization", "Bearer "+mateKey)
	shareReq.Header.Set("Content-Type", "application/json")
	shareRes, err := http.DefaultClient.Do(shareReq)
	if err != nil {
		t.Fatal(err)
	}
	var mateShare contract.ShareResponse
	if err := decodeJSON(t, shareRes, &mateShare); err != nil {
		t.Fatal(err)
	}
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/s/"+mateShare.ShareID, strings.NewReader(`{"visibility":"team","discoverability":"team"}`))
	patchReq.Header.Set("Authorization", "Bearer "+mateKey)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRes, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	readBody(t, patchRes)

	chromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		chromeArgs = append(chromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, chromeArgs...)
	setChromeWindow(t, port, ws, 1180, 820)

	// Authenticate browser as testOwner and open /app/steps.
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	cookieVal := signSession(sum[:], testOwner, time.Now().Add(time.Hour))
	cdpCall(t, ws, "Network.enable", map[string]any{})
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name":  sessionCookie,
		"value": cookieVal,
		"url":   ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-dock-toggle]')`)
	evalJS(t, ws, `document.querySelector('[data-dock-toggle]').click()`)

	// Wait for all sessions to appear in the expanded Live tab.
	waitJS(t, ws, `
		!!document.querySelector('[data-session-card="sess-alpha"]') &&
		!!document.querySelector('[data-session-card="sess-beta"]') &&
		!!document.querySelector('[data-session-card="sess-mate"]') &&
		!!document.querySelector('[data-session-card="sess-done"]')
	`)

	if webHasCompleteBtn {
		// Legacy pre-bump NavJS: owned running sessions have both Bg and × buttons; owned done session has Bg (no ×); teammate session has neither.
		waitJS(t, ws, `
			!!document.querySelector('[data-session-card="sess-alpha"] [data-session-bg-btn="sess-alpha"]') &&
			!!document.querySelector('[data-session-card="sess-alpha"] [data-session-complete-btn="sess-alpha"]') &&
			!!document.querySelector('[data-session-card="sess-beta"] [data-session-bg-btn="sess-beta"]') &&
			!!document.querySelector('[data-session-card="sess-beta"] [data-session-complete-btn="sess-beta"]') &&
			!!document.querySelector('[data-session-card="sess-done"] [data-session-bg-btn="sess-done"]') &&
			!document.querySelector('[data-session-card="sess-done"] [data-session-complete-btn="sess-done"]') &&
			!document.querySelector('[data-session-card="sess-mate"] [data-session-bg-btn="sess-mate"]') &&
			!document.querySelector('[data-session-card="sess-mate"] [data-session-complete-btn="sess-mate"]')
		`)
		time.Sleep(300 * time.Millisecond)
		saveShot(t, ws, "web-live-widget-expanded-initial.png")

		evalJS(t, ws, `document.querySelector('[data-session-bg-btn="sess-alpha"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-session-card="sess-alpha"]') && document.querySelector('[data-tab-bg-count]').textContent === "1"`)

		evalJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click()`)
		waitJS(t, ws, `
			!!document.querySelector('[data-session-card="sess-alpha"] [data-session-bg-btn="sess-alpha"][data-target-background="false"]') &&
			!!document.querySelector('[data-session-card="sess-alpha"] [data-session-complete-btn="sess-alpha"]')
		`)
		time.Sleep(300 * time.Millisecond)
		saveShot(t, ws, "web-live-widget-background-tab.png")

		evalJS(t, ws, `document.querySelector('[data-session-bg-btn="sess-alpha"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-session-card="sess-alpha"]') && document.querySelector('[data-tab-bg-count]').textContent === "0"`)
		evalJS(t, ws, `document.querySelector('[data-dock-tab="live"]').click()`)
		waitJS(t, ws, `!!document.querySelector('[data-session-card="sess-alpha"].is-running')`)

		evalJS(t, ws, `document.querySelector('[data-session-complete-btn="sess-beta"]').click()`)
		waitJS(t, ws, `
			!!document.querySelector('[data-session-card="sess-beta"].is-done') &&
			!document.querySelector('[data-session-card="sess-beta"] [data-session-complete-btn="sess-beta"]') &&
			document.querySelector('[data-shot-pop]').hidden === true
		`)
		time.Sleep(300 * time.Millisecond)
		saveShot(t, ws, "web-live-widget-after-force-complete.png")

		cdpCall(t, ws, "Page.reload", map[string]any{})
		time.Sleep(600 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!document.querySelector('[data-session-card="sess-beta"].is-done') && !!document.querySelector('[data-session-card="sess-alpha"].is-running')`)
	} else {
		// Updated NavJS: single cross (×) button on owned foreground sessions moves to background; no separate Bg or force-complete buttons; teammate session has none.
		waitJS(t, ws, `
			!!document.querySelector('[data-session-card="sess-alpha"] [data-session-bg-btn="sess-alpha"].is-to-bg[data-target-background="true"]') &&
			document.querySelector('[data-session-card="sess-alpha"] [data-session-bg-btn="sess-alpha"]').textContent.trim() === "" &&
			!document.querySelector('[data-session-complete-btn]') &&
			!!document.querySelector('[data-session-card="sess-beta"] [data-session-bg-btn="sess-beta"].is-to-bg[data-target-background="true"]') &&
			!!document.querySelector('[data-session-card="sess-done"] [data-session-bg-btn="sess-done"].is-to-bg[data-target-background="true"]') &&
			!document.querySelector('[data-session-card="sess-mate"] [data-session-bg-btn="sess-mate"]')
		`)
		time.Sleep(300 * time.Millisecond)
		saveShot(t, ws, "web-live-widget-expanded-initial.png")

		// 1. Click cross (×) on sess-alpha -> moves to Background tab!
		evalJS(t, ws, `document.querySelector('[data-session-bg-btn="sess-alpha"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-session-card="sess-alpha"]') && document.querySelector('[data-tab-bg-count]').textContent === "1"`)

		// Switch to Background tab -> verify sess-alpha is there with "Live" restore button (and no cross button).
		evalJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click()`)
		waitJS(t, ws, `
			!!document.querySelector('[data-session-card="sess-alpha"] [data-session-bg-btn="sess-alpha"].is-to-live[data-target-background="false"]') &&
			document.querySelector('[data-session-card="sess-alpha"] [data-session-bg-btn="sess-alpha"]').textContent.trim() === "Live" &&
			!document.querySelector('[data-session-complete-btn]')
		`)
		time.Sleep(300 * time.Millisecond)
		saveShot(t, ws, "web-live-widget-background-tab.png")

		// Click "Live" on sess-alpha -> moves back to Live tab!
		evalJS(t, ws, `document.querySelector('[data-session-bg-btn="sess-alpha"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-session-card="sess-alpha"]') && document.querySelector('[data-tab-bg-count]').textContent === "0"`)
		evalJS(t, ws, `document.querySelector('[data-dock-tab="live"]').click()`)
		waitJS(t, ws, `!!document.querySelector('[data-session-card="sess-alpha"].is-running')`)

		// 2. Click cross (×) on sess-beta -> moves to Background tab and persists across reload.
		evalJS(t, ws, `document.querySelector('[data-session-bg-btn="sess-beta"]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-session-card="sess-beta"]') && document.querySelector('[data-tab-bg-count]').textContent === "1"`)
		time.Sleep(300 * time.Millisecond)
		saveShot(t, ws, "web-live-widget-after-cross-background.png")

		cdpCall(t, ws, "Page.reload", map[string]any{})
		time.Sleep(600 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!document.querySelector('[data-session-card="sess-beta"]') && !!document.querySelector('[data-session-card="sess-alpha"].is-running') && document.querySelector('[data-tab-bg-count]').textContent === "1"`)
	}

	// 3. Also verify Desktop Overlay HTML/CSS/JS if available via STEP23_DESKTOP_DIR or client/desktop.
	desktopDir := os.Getenv("STEP23_DESKTOP_DIR")
	if desktopDir == "" {
		cand := filepath.Join("..", "..", "client", "desktop")
		if st, serr := os.Stat(filepath.Join(cand, "renderer.js")); serr == nil && !st.IsDir() {
			desktopDir = cand
		}
	}
	if desktopDir != "" {
		rawRenderer, _ := os.ReadFile(filepath.Join(desktopDir, "renderer.js"))
		if strings.Contains(string(rawRenderer), "data-session-bg-btn") {
			desktopHasCompleteBtn := strings.Contains(string(rawRenderer), "data-session-complete-btn")
			mockBridgeJS := `
				window.__mockCalls = [];
				window.__mockFailNext = "";
				window.__payloadListeners = [];
				window.step23Desktop = {
					getSettings: function() { return Promise.resolve({ preferences: { panelWidthPx: 400, donePopupSec: 12, startFlashEnabled: true, doneFlashEnabled: true, questionFlashEnabled: true, shotPopupEnabled: true, notifySquads: true, notifyTeams: true, notifyBackground: false, notifyPlugins: false } }); },
					updateSettings: function() { return Promise.resolve({}); },
					resetBlinkSettings: function() { return Promise.resolve({}); },
					saveConnection: function() { return Promise.resolve({}); },
					openSettingsWindow: function() {},
					previewEffect: function() {},
					openExternal: function() {},
					openHarness: function() { return Promise.resolve({ ok: true }); },
					completeLiveSession: function(p) { window.__mockCalls.push({ kind: "complete", payload: p }); return Promise.resolve({ ok: true, completed_runs: (p.run_ids || []).length }); },
					setLiveSessionBackground: function(p) {
						window.__mockCalls.push({ kind: "background", payload: p });
						if (window.__mockFailNext) {
							var err = window.__mockFailNext;
							window.__mockFailNext = "";
							return Promise.resolve({ ok: false, status: 404, error: err });
						}
						return Promise.resolve({ ok: true, is_background: p.background, data: { run_ids: p.run_ids } });
					},
					setInteractive: function() {},
					setLayoutState: function() {},
					onPayload: function(fn) { window.__payloadListeners.push(fn); },
					onSettingsUpdated: function() {},
					onPreviewEffect: function() {},
					onConnectionState: function() {},
					onToggleExpand: function() {},
					onUpdateState: function() {}
				};
			`
			staticFS := http.FileServer(http.Dir(desktopDir))
			deskSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mock-bridge.js" {
					w.Header().Set("Content-Type", "application/javascript")
					_, _ = w.Write([]byte(mockBridgeJS))
					return
				}
				if r.URL.Path == "/index.html" {
					raw, rerr := os.ReadFile(filepath.Join(desktopDir, "index.html"))
					if rerr != nil {
						http.NotFound(w, r)
						return
					}
					body := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					_, _ = w.Write([]byte(body))
					return
				}
				staticFS.ServeHTTP(w, r)
			}))
			t.Cleanup(deskSrv.Close)

			setChromeWindow(t, port, ws, 460, 760)
			cdpCall(t, ws, "Page.navigate", map[string]any{"url": deskSrv.URL + "/index.html"})
			time.Sleep(500 * time.Millisecond)
			ws = waitPage(t, port, logBuf)
			waitJS(t, ws, `!!window.__desktopOverlay`)
			evalJS(t, ws, `window.__desktopOverlay.expand(); window.__payloadListeners.forEach(function(fn){ fn({ reason: "snapshot", agents: [
				{ run_id: "d1", session_id: "ds-1", session_title: "Desktop Refactor Live Widget", label: "Add header buttons", prompt: "Add cross and background buttons", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", activity: "Editing renderer.js", token_summary: "4.2k tokens", duration_label: "14s" },
				{ run_id: "d2", session_id: "ds-2", session_title: "Desktop Verify Tests", label: "Run test suite", prompt: "Run all tests", visibility: "private", is_mine: true, running: true, finalized: false, stage: "working", stage_label: "Working", stage_color: "#60a5fa", activity: "Running go test", token_summary: "1.9k tokens", duration_label: "7s" }
			] }); });`)

			if desktopHasCompleteBtn {
				waitJS(t, ws, `!!document.querySelector('[data-session-bg-btn="ds-1"]') && !!document.querySelector('[data-session-complete-btn="ds-1"]')`)
				time.Sleep(300 * time.Millisecond)
				saveShot(t, ws, "desktop-live-widget-expanded-initial.png")

				evalJS(t, ws, `document.querySelector('[data-session-bg-btn="ds-1"]').click()`)
				waitJS(t, ws, `!document.querySelector('[data-session-card="ds-1"]') && document.querySelector('[data-tab-bg-count]').textContent === "1" && window.__mockCalls.some(function(c){ return c.kind === "background" && c.payload.session_id === "ds-1" && c.payload.background === true; })`)

				evalJS(t, ws, `document.querySelector('[data-session-complete-btn="ds-2"]').click()`)
				waitJS(t, ws, `!!document.querySelector('[data-session-card="ds-2"].is-done') && window.__mockCalls.some(function(c){ return c.kind === "complete" && c.payload.session_id === "ds-2"; })`)
				time.Sleep(300 * time.Millisecond)
				saveShot(t, ws, "desktop-live-widget-after-actions.png")
			} else {
				// Verify single cross button (no Bg text, no force-complete button) and custom hover tooltip.
				waitJS(t, ws, `
					!!document.querySelector('[data-session-bg-btn="ds-1"].is-to-bg[data-target-background="true"]') &&
					document.querySelector('[data-session-bg-btn="ds-1"]').textContent.trim() === "" &&
					!document.querySelector('[data-session-complete-btn]')
				`)
				evalJS(t, ws, `document.querySelector('[data-session-bg-btn="ds-1"]').dispatchEvent(new MouseEvent("mouseenter"))`)
				waitJS(t, ws, `!document.querySelector('[data-prompt-tooltip]').hidden && document.querySelector('[data-prompt-tooltip]').textContent.includes("Move session to background")`)
				time.Sleep(300 * time.Millisecond)
				saveShot(t, ws, "desktop-live-widget-expanded-initial.png")

				// Verify mid-click live SSE update does NOT tear down the cross button before click completes!
				evalJS(t, ws, `(function(){
					var btn = document.querySelector('[data-session-bg-btn="ds-1"]');
					btn.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0 }));
					window.__payloadListeners.forEach(function(fn){ fn({ reason: "snapshot", agents: [
						{ run_id: "d1", session_id: "ds-1", session_title: "Desktop Refactor Live Widget", label: "Add header buttons", prompt: "Add cross and background buttons", visibility: "private", is_mine: true, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", activity: "Live update mid-click", token_summary: "4.4k tokens", duration_label: "15s" },
						{ run_id: "d2", session_id: "ds-2", session_title: "Desktop Verify Tests", label: "Run test suite", prompt: "Run all tests", visibility: "private", is_mine: true, running: true, finalized: false, stage: "working", stage_label: "Working", stage_color: "#60a5fa", activity: "Running go test", token_summary: "1.9k tokens", duration_label: "7s" }
					] }); });
					window.__sameBtnAfterLiveUpdate = btn.isConnected && document.querySelector('[data-session-bg-btn="ds-1"]') === btn;
					btn.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, button: 0 }));
					btn.click();
				})()`)
				waitJS(t, ws, `window.__sameBtnAfterLiveUpdate === true && !document.querySelector('[data-session-card="ds-1"]') && document.querySelector('[data-tab-bg-count]').textContent === "1" && window.__mockCalls.some(function(c){ return c.kind === "background" && c.payload.session_id === "ds-1" && c.payload.background === true; })`)

				// Verify stale in-flight pre-POST snapshot cannot snap ds-1 back to Live!
				evalJS(t, ws, `window.__payloadListeners.forEach(function(fn){ fn({ reason: "snapshot", agents: [
					{ run_id: "d1", session_id: "ds-1", session_title: "Desktop Refactor Live Widget", label: "Add header buttons", prompt: "Add cross and background buttons", visibility: "private", is_mine: true, is_background: false, running: true, finalized: false, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", activity: "Stale pre-POST frame", token_summary: "4.4k tokens", duration_label: "15s" },
					{ run_id: "d2", session_id: "ds-2", session_title: "Desktop Verify Tests", label: "Run test suite", prompt: "Run all tests", visibility: "private", is_mine: true, running: true, finalized: false, stage: "working", stage_label: "Working", stage_color: "#60a5fa", activity: "Running go test", token_summary: "1.9k tokens", duration_label: "7s" }
				] }); })`)
				waitJS(t, ws, `!document.querySelector('[data-session-card="ds-1"]') && document.querySelector('[data-tab-bg-count]').textContent === "1"`)

				// Verify Background tab shows ↑ Live restore button (and restores ds-1 back to Live).
				evalJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click()`)
				waitJS(t, ws, `!!document.querySelector('[data-session-card="ds-1"] [data-session-bg-btn="ds-1"].is-to-live[data-target-background="false"]') && document.querySelector('[data-session-bg-btn="ds-1"]').textContent.trim() === "Live"`)
				evalJS(t, ws, `document.querySelector('[data-session-bg-btn="ds-1"]').click()`)
				waitJS(t, ws, `!document.querySelector('[data-session-card="ds-1"]') && document.querySelector('[data-tab-bg-count]').textContent === "0"`)

				// Verify error feedback tooltip surfaces on failure instead of failing silently.
				evalJS(t, ws, `document.querySelector('[data-dock-tab="live"]').click()`)
				waitJS(t, ws, `!!document.querySelector('[data-session-bg-btn="ds-2"]')`)
				evalJS(t, ws, `window.__mockFailNext = "Not supported by server (404)"; document.querySelector('[data-session-bg-btn="ds-2"]').click()`)
				waitJS(t, ws, `!!document.querySelector('[data-session-bg-btn="ds-2"].is-error') && !document.querySelector('[data-prompt-tooltip]').hidden && document.querySelector('[data-prompt-tooltip]').textContent.includes("404")`)
				time.Sleep(300 * time.Millisecond)
				saveShot(t, ws, "desktop-live-widget-after-actions.png")
			}
		}
	}
}
