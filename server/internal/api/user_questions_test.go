package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func postAPIMCP(t *testing.T, url, bearer string, headers map[string]string, method string, params any, id any) (*http.Response, map[string]any) {
	t.Helper()
	payload := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"id":      id,
	}
	if params != nil {
		payload["params"] = params
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s (%s): %v", url, method, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(bytes.TrimSpace(body)) > 0 {
		_ = json.Unmarshal(body, &out)
	}
	return resp, out
}

func mcpToolNames(t *testing.T, body map[string]any) map[string]bool {
	t.Helper()
	res, ok := body["result"].(map[string]any)
	if !ok {
		t.Fatalf("missing result in MCP response: %v", body)
	}
	rawTools, ok := res["tools"].([]any)
	if !ok {
		t.Fatalf("missing tools in tools/list: %v", body)
	}
	names := map[string]bool{}
	for _, it := range rawTools {
		m, _ := it.(map[string]any)
		if name, _ := m["name"].(string); name != "" {
			names[name] = true
		}
	}
	return names
}

func TestAskUserIn23stepOptInBlockingAnswerResumeAndPrivacy(t *testing.T) {
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
		ServeMCP:   "1",
		ServeApp:   "1",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	readOnlyKey, _, err := srv.accounts.CreateKey(ctx, owner, "mcp-ro", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatalf("CreateKey read-only: %v", err)
	}
	rwKey, _, err := srv.accounts.CreateKey(ctx, owner, "mcp-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey rw: %v", err)
	}

	// Seed a second non-admin member in the same org to verify owner-only privacy.
	otherEmail := "teammate@23step.com"
	if err := srv.accounts.AddMember(ctx, owner.OrgID, otherEmail, "member"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}
	otherPrincipal, err := srv.accounts.PrincipalForEmail(ctx, otherEmail)
	if err != nil {
		t.Fatalf("PrincipalForEmail other: %v", err)
	}
	otherKey, _, err := srv.accounts.CreateKey(ctx, otherPrincipal, "other-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey other: %v", err)
	}

	// Create a run + share so the question links to a live run and step document.
	createRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 1,
		"session_id": "sess-ask-e2e",
		"prompt": "Choose implementation option"
	}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatalf("create run: %v", err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", `{}`)
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatalf("share run: %v", err)
	}

	// 1. Default tools/list must NOT advertise ask_user_in_23step (strictly opt-in).
	resp, body := postAPIMCP(t, ts.URL+"/mcp", rwKey, nil, "tools/list", nil, 1)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("default tools/list status = %d body=%v", resp.StatusCode, body)
	}
	if mcpToolNames(t, body)["ask_user_in_23step"] {
		t.Fatal("ask_user_in_23step must NOT be advertised by default")
	}

	// Calling ask_user_in_23step when not opted in must fail with an opt-in error.
	_, disabledCall := postAPIMCP(t, ts.URL+"/mcp", rwKey, nil, "tools/call", map[string]any{
		"name": "ask_user_in_23step",
		"arguments": map[string]any{
			"question": "Should this fail?",
			"options":  []string{"Yes", "No"},
		},
	}, 2)
	callRes, _ := disabledCall["result"].(map[string]any)
	if isErr, _ := callRes["isError"].(bool); !isErr {
		t.Fatalf("expected tool error when not opted in, got %v", disabledCall)
	}

	// Read-only key cannot opt in even with ?ask=1 or X-23step-Ask: 1.
	_, roBody := postAPIMCP(t, ts.URL+"/mcp?ask=1", readOnlyKey, map[string]string{"X-23step-Ask": "1"}, "tools/list", nil, 3)
	if mcpToolNames(t, roBody)["ask_user_in_23step"] {
		t.Fatal("read-only key must NOT receive ask_user_in_23step")
	}

	// 2. Opting in via X-23step-Ask: 1 or ?ask=1 advertises ask_user_in_23step.
	_, optHeaderBody := postAPIMCP(t, ts.URL+"/mcp", rwKey, map[string]string{"X-23step-Ask": "1"}, "tools/list", nil, 4)
	if !mcpToolNames(t, optHeaderBody)["ask_user_in_23step"] {
		t.Fatal("expected ask_user_in_23step when X-23step-Ask: 1 is set")
	}
	_, optQueryBody := postAPIMCP(t, ts.URL+"/mcp?ask=1", rwKey, nil, "tools/list", nil, 5)
	if !mcpToolNames(t, optQueryBody)["ask_user_in_23step"] {
		t.Fatal("expected ask_user_in_23step when ?ask=1 is set")
	}

	// 3. Opting in via POST /app/live/preferences persists ask_in_23step and advertises the tool without headers.
	prefReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/live/preferences", strings.NewReader(`{"ask_in_23step":true}`))
	prefReq.Header.Set("Authorization", "Bearer "+rwKey)
	prefReq.Header.Set("Content-Type", "application/json")
	prefResp, err := http.DefaultClient.Do(prefReq)
	if err != nil {
		t.Fatalf("POST /app/live/preferences: %v", err)
	}
	prefResp.Body.Close()
	if prefResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status = %d", prefResp.StatusCode)
	}
	_, prefListBody := postAPIMCP(t, ts.URL+"/mcp", rwKey, nil, "tools/list", nil, 6)
	if !mcpToolNames(t, prefListBody)["ask_user_in_23step"] {
		t.Fatal("expected ask_user_in_23step after enabling ask_in_23step preference")
	}

	// 4. Blocking tools/call ask_user_in_23step unblocks immediately when user answers via POST /api/questions/{id}/answer.
	type mcpResult struct {
		status int
		body   map[string]any
	}
	callCh := make(chan mcpResult, 1)
	go func() {
		r, b := postAPIMCP(t, ts.URL+"/mcp", rwKey, nil, "tools/call", map[string]any{
			"name": "ask_user_in_23step",
			"arguments": map[string]any{
				"run_id":       created.RunID,
				"title":        "Architecture choice",
				"wait_seconds": 15,
				"questions": []map[string]any{{
					"id":       "q1",
					"question": "Which option should we implement?",
					"options":  []string{"Option 1", "Option 2"},
				}},
			},
		}, 7)
		callCh <- mcpResult{status: r.StatusCode, body: b}
	}()

	// Poll /app/live/snapshot until the pending question appears.
	var pendingQ contract.UserQuestionRecord
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		snapReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/live/snapshot", nil)
		snapReq.Header.Set("Authorization", "Bearer "+rwKey)
		snapResp, err := http.DefaultClient.Do(snapReq)
		if err != nil {
			t.Fatalf("GET /app/live/snapshot: %v", err)
		}
		var snap struct {
			AskIn23step   bool                          `json:"ask_in_23step"`
			UserQuestions []contract.UserQuestionRecord `json:"user_questions"`
			Agents        []struct {
				RunID  string `json:"run_id"`
				Status string `json:"status"`
			} `json:"agents"`
		}
		_ = json.NewDecoder(snapResp.Body).Decode(&snap)
		snapResp.Body.Close()
		if len(snap.UserQuestions) > 0 {
			if !snap.AskIn23step {
				t.Fatal("expected ask_in_23step=true in live snapshot")
			}
			pendingQ = snap.UserQuestions[0]
			foundWaiting := false
			for _, ag := range snap.Agents {
				if ag.RunID == created.RunID && ag.Status == "waiting_for_user" {
					foundWaiting = true
				}
			}
			if !foundWaiting {
				t.Fatalf("expected run %s to be decorated as waiting_for_user, agents=%+v", created.RunID, snap.Agents)
			}
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if pendingQ.ID == "" {
		t.Fatal("timed out waiting for pending question to appear in /app/live/snapshot")
	}

	// Privacy check: non-admin teammate must NOT see or answer owner's question.
	otherSnapReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/live/snapshot", nil)
	otherSnapReq.Header.Set("Authorization", "Bearer "+otherKey)
	otherSnapResp, err := http.DefaultClient.Do(otherSnapReq)
	if err != nil {
		t.Fatalf("other snapshot: %v", err)
	}
	var otherSnap struct {
		UserQuestions []contract.UserQuestionRecord `json:"user_questions"`
	}
	_ = json.NewDecoder(otherSnapResp.Body).Decode(&otherSnap)
	otherSnapResp.Body.Close()
	if len(otherSnap.UserQuestions) != 0 {
		t.Fatalf("teammate should not see owner's pending questions, got %+v", otherSnap.UserQuestions)
	}
	otherAnsReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/questions/"+pendingQ.ID+"/answer", strings.NewReader(`{"answers":[{"question_id":"q1","selected":["Option 1"]}]}`))
	otherAnsReq.Header.Set("Authorization", "Bearer "+otherKey)
	otherAnsReq.Header.Set("Content-Type", "application/json")
	otherAnsResp, err := http.DefaultClient.Do(otherAnsReq)
	if err != nil {
		t.Fatalf("other answer: %v", err)
	}
	otherAnsResp.Body.Close()
	if otherAnsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("teammate answer status = %d, want 403", otherAnsResp.StatusCode)
	}

	// Owner sees the pending question in /s/{share_id}.json too.
	stepDocReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", nil)
	stepDocReq.Header.Set("Authorization", "Bearer "+rwKey)
	stepDocResp, err := http.DefaultClient.Do(stepDocReq)
	if err != nil {
		t.Fatalf("GET step json: %v", err)
	}
	var stepDoc contract.StepDocument
	_ = json.NewDecoder(stepDocResp.Body).Decode(&stepDoc)
	stepDocResp.Body.Close()
	if len(stepDoc.UserQuestions) != 1 || stepDoc.UserQuestions[0].ID != pendingQ.ID {
		t.Fatalf("step doc user_questions = %+v", stepDoc.UserQuestions)
	}

	// Owner answers Option 2 -> blocking MCP call immediately unblocks!
	ansReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/questions/"+pendingQ.ID+"/answer", strings.NewReader(`{"answers":[{"question_id":"q1","selected":["Option 2"]}]}`))
	ansReq.Header.Set("Authorization", "Bearer "+rwKey)
	ansReq.Header.Set("Content-Type", "application/json")
	ansResp, err := http.DefaultClient.Do(ansReq)
	if err != nil {
		t.Fatalf("POST answer: %v", err)
	}
	ansResp.Body.Close()
	if ansResp.StatusCode != http.StatusOK {
		t.Fatalf("POST answer status = %d, want 200", ansResp.StatusCode)
	}

	select {
	case res := <-callCh:
		if res.status != http.StatusOK {
			t.Fatalf("MCP call status = %d body=%v", res.status, res.body)
		}
		result, _ := res.body["result"].(map[string]any)
		sc, _ := result["structuredContent"].(map[string]any)
		if sc["status"] != "answered" {
			t.Fatalf("structuredContent = %+v, want status=answered", sc)
		}
		content, _ := result["content"].([]any)
		if len(content) == 0 {
			t.Fatalf("empty content in MCP result: %+v", result)
		}
		txt, _ := content[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, "Option 2") || !strings.Contains(txt, "<<UNTRUSTED ") || !strings.Contains(txt, "UNTRUSTED>>") {
			t.Fatalf("expected HMAC-fenced answer containing Option 2, got %q", txt)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("ask_user_in_23step did not unblock after POST /api/questions/{id}/answer")
	}

	// 5. Default wait timeout closes the question (status="timed_out") and returns fallback_to_harness=true.
	_, defaultTimeoutBody := postAPIMCP(t, ts.URL+"/mcp", rwKey, nil, "tools/call", map[string]any{
		"name": "ask_user_in_23step",
		"arguments": map[string]any{
			"question":     "Fallback on timeout?",
			"options":      []string{"Yes", "No"},
			"wait_seconds": 1,
		},
	}, 8)
	dtRes, _ := defaultTimeoutBody["result"].(map[string]any)
	dtSC, _ := dtRes["structuredContent"].(map[string]any)
	if dtSC["status"] != "timed_out" || dtSC["fallback_to_harness"] != true || dtSC["fallback_reason"] != "timeout" {
		t.Fatalf("expected timed_out + fallback_to_harness on default timeout, got %+v", dtSC)
	}
	if dtID, _ := dtSC["question_id"].(string); contract.ValidUserQuestionID(dtID) {
		if dtRec, gerr := srv.accounts.GetUserQuestion(ctx, owner.OrgID, dtID); gerr == nil {
			if ttl := dtRec.ExpiresUnix - dtRec.CreatedUnix; ttl < 5 || ttl > 40 {
				t.Fatalf("default keep_pending=false cloud TTL = %ds, want bounded near wait_seconds+15 (5..40s)", ttl)
			}
		}
	}
	dtContent, _ := dtRes["content"].([]any)
	dtTxt, _ := dtContent[0].(map[string]any)["text"].(string)
	if !strings.Contains(dtTxt, "Immediately re-ask") || !strings.Contains(dtTxt, "Do NOT call ask_user_in_23step again") {
		t.Fatalf("expected harness fallback instructions on timeout, got %q", dtTxt)
	}
	// Verify the closed question is no longer pending in /app/live/snapshot.
	afterToReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/live/snapshot", nil)
	afterToReq.Header.Set("Authorization", "Bearer "+rwKey)
	afterToResp, err := http.DefaultClient.Do(afterToReq)
	if err != nil {
		t.Fatalf("GET snapshot after timeout: %v", err)
	}
	var afterToSnap struct {
		UserQuestions []contract.UserQuestionRecord `json:"user_questions"`
	}
	_ = json.NewDecoder(afterToResp.Body).Decode(&afterToSnap)
	afterToResp.Body.Close()
	if len(afterToSnap.UserQuestions) != 0 {
		t.Fatalf("expected 0 pending questions after default timeout, got %+v", afterToSnap.UserQuestions)
	}

	// 6. Explicit keep_pending=true returns status="pending" + resumable question_id, and canceling returns fallback_to_harness=true.
	_, waitTimeoutBody := postAPIMCP(t, ts.URL+"/mcp", rwKey, nil, "tools/call", map[string]any{
		"name": "ask_user_in_23step",
		"arguments": map[string]any{
			"question":     "Take your time",
			"options":      []string{"A", "B"},
			"wait_seconds": 1,
			"keep_pending": true,
		},
	}, 9)
	wtRes, _ := waitTimeoutBody["result"].(map[string]any)
	wtSC, _ := wtRes["structuredContent"].(map[string]any)
	if wtSC["status"] != "pending" {
		t.Fatalf("expected pending on keep_pending timeout, got %+v", wtSC)
	}
	resumeID, _ := wtSC["question_id"].(string)
	if !contract.ValidUserQuestionID(resumeID) {
		t.Fatalf("missing valid resume question_id: %+v", wtSC)
	}
	if kpRec, gerr := srv.accounts.GetUserQuestion(ctx, owner.OrgID, resumeID); gerr != nil {
		t.Fatalf("GetUserQuestion(%s): %v", resumeID, gerr)
	} else if ttl := kpRec.ExpiresUnix - kpRec.CreatedUnix; ttl < int64(contract.DefaultUserQuestionExpirySeconds)-5 {
		t.Fatalf("keep_pending=true cloud TTL = %ds, want >= %ds", ttl, contract.DefaultUserQuestionExpirySeconds-5)
	}

	// Cancel the pending question and verify resuming with question_id returns canceled + fallback_to_harness=true.
	cancelReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/questions/"+resumeID+"/answer", strings.NewReader(`{"cancel":true}`))
	cancelReq.Header.Set("Authorization", "Bearer "+rwKey)
	cancelReq.Header.Set("Content-Type", "application/json")
	cancelResp, err := http.DefaultClient.Do(cancelReq)
	if err != nil {
		t.Fatalf("cancel question: %v", err)
	}
	cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel status = %d", cancelResp.StatusCode)
	}

	_, resumeBody := postAPIMCP(t, ts.URL+"/mcp", rwKey, nil, "tools/call", map[string]any{
		"name": "ask_user_in_23step",
		"arguments": map[string]any{
			"question_id":  resumeID,
			"wait_seconds": 2,
		},
	}, 10)
	resRes, _ := resumeBody["result"].(map[string]any)
	resSC, _ := resRes["structuredContent"].(map[string]any)
	if resSC["status"] != "canceled" || resSC["fallback_to_harness"] != true || resSC["fallback_reason"] != "dismissed" {
		t.Fatalf("expected canceled + fallback_to_harness on resume, got %+v", resSC)
	}

	// 7. Configurable askIn23stepTimeoutSec persists via /app/live/preferences and surfaces in snapshot & DB helper.
	toPrefReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/live/preferences", strings.NewReader(`{"ui_prefs":{"askIn23stepTimeoutSec":45}}`))
	toPrefReq.Header.Set("Authorization", "Bearer "+rwKey)
	toPrefReq.Header.Set("Content-Type", "application/json")
	toPrefResp, err := http.DefaultClient.Do(toPrefReq)
	if err != nil {
		t.Fatalf("POST timeout preference: %v", err)
	}
	var toPrefOut map[string]any
	_ = json.NewDecoder(toPrefResp.Body).Decode(&toPrefOut)
	toPrefResp.Body.Close()
	if toPrefResp.StatusCode != http.StatusOK || int(toPrefOut["ask_in_23step_timeout_sec"].(float64)) != 45 {
		t.Fatalf("unexpected timeout pref response: code=%d body=%+v", toPrefResp.StatusCode, toPrefOut)
	}
	if got := srv.accounts.UserAskIn23stepTimeoutSeconds(ctx, owner.OrgID, testOwner); got != 45 {
		t.Fatalf("UserAskIn23stepTimeoutSeconds = %d, want 45", got)
	}
}

func TestAskUserIn23stepScalabilityFixes(t *testing.T) {
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
		ServeMCP:   "1",
		ServeApp:   "1",
		Edition:    "cloud",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	if srv.maxAskWaitSeconds != 270 {
		t.Fatalf("cloud default maxAskWaitSeconds = %d, want 270", srv.maxAskWaitSeconds)
	}

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}

	now := time.Now().UTC()
	activeRec, err := srv.accounts.CreateUserQuestion(ctx, contract.UserQuestionRecord{
		OrgID:       owner.OrgID,
		RunID:       "run-active",
		UserEmail:   testOwner,
		Status:      contract.UserQuestionStatusPending,
		Title:       "Active Q",
		Questions:   []contract.UserQuestionItem{{ID: "q1", Question: "Pick one", AllowOther: true}},
		CreatedAt:   now.Format(time.RFC3339),
		CreatedUnix: now.Unix(),
		ExpiresAt:   now.Add(10 * time.Minute).Format(time.RFC3339),
		ExpiresUnix: now.Add(10 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatalf("CreateUserQuestion active: %v", err)
	}
	// Create an already-expired pending question and an old answered question to test read filtering and pruning.
	expiredRec, err := srv.accounts.CreateUserQuestion(ctx, contract.UserQuestionRecord{
		OrgID:       owner.OrgID,
		RunID:       "run-active",
		UserEmail:   testOwner,
		Status:      contract.UserQuestionStatusPending,
		Title:       "Expired Q",
		Questions:   []contract.UserQuestionItem{{ID: "q1", Question: "Expired", AllowOther: true}},
		CreatedAt:   now.Add(-40 * 24 * time.Hour).Format(time.RFC3339),
		CreatedUnix: now.Add(-40 * 24 * time.Hour).Unix(),
		ExpiresAt:   now.Add(-39 * 24 * time.Hour).Format(time.RFC3339),
		ExpiresUnix: now.Add(-39 * 24 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("CreateUserQuestion expired: %v", err)
	}

	// ListLiveUserQuestions should return only the non-expired active question without mutating expired rows on read.
	live1 := srv.collectLiveUserQuestions(ctx, owner, now)
	if len(live1) != 1 || live1[0].ID != activeRec.ID {
		t.Fatalf("collectLiveUserQuestions = %+v, want only %s", live1, activeRec.ID)
	}
	// Cache should now hold the org entry under the current liveGen.
	if cached, ok := srv.runCache.getLiveUserQuestions(owner.OrgID, srv.runCache.currentLiveGen(owner.OrgID), now); !ok || len(cached) != 1 {
		t.Fatalf("expected liveUserQuestions cache hit, ok=%v len=%d", ok, len(cached))
	}

	// ListRunUserQuestions reflects expired rows as timed_out in memory.
	runQs, err := srv.accounts.ListRunUserQuestions(ctx, owner.OrgID, "run-active")
	if err != nil {
		t.Fatalf("ListRunUserQuestions: %v", err)
	}
	foundExpiredTimedOut := false
	for _, q := range runQs {
		if q.ID == expiredRec.ID && q.Status == contract.UserQuestionStatusTimedOut {
			foundExpiredTimedOut = true
		}
	}
	if !foundExpiredTimedOut {
		t.Fatalf("expected expired question %s to surface as timed_out in ListRunUserQuestions, got %+v", expiredRec.ID, runQs)
	}

	// Targeted live notification should ignore unrelated events and different question IDs.
	rawSub, unsub := srv.live.subscribe(owner.OrgID)
	defer unsub()
	srv.notifyLive(owner.OrgID, "run_updated", "run-active")
	srv.notifyLiveTarget(owner.OrgID, "user_question_answered", "run-active", "uq_other_question")
	srv.notifyLiveTarget(owner.OrgID, "user_question_answered", "run-active", activeRec.ID)

	matchedTarget := false
	for i := 0; i < 3; i++ {
		sig := <-rawSub
		if sig.Kind == "user_question_answered" && sig.TargetID == activeRec.ID {
			matchedTarget = true
		}
	}
	if !matchedTarget {
		t.Fatal("expected targeted liveSignal with activeRec.ID")
	}

	// PruneOldUserQuestions deletes old expired row while preserving recent active pending row.
	pruned, err := srv.accounts.PruneOldUserQuestions(ctx, owner.OrgID, now.Add(-30*24*time.Hour).Unix())
	if err != nil {
		t.Fatalf("PruneOldUserQuestions: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
	if _, err := srv.accounts.GetUserQuestion(ctx, owner.OrgID, expiredRec.ID); err != tenant.ErrUserQuestionNotFound {
		t.Fatalf("expected expired question pruned, got err=%v", err)
	}
	if got, err := srv.accounts.GetUserQuestion(ctx, owner.OrgID, activeRec.ID); err != nil || got.Status != contract.UserQuestionStatusPending {
		t.Fatalf("expected active question preserved, got %+v err=%v", got, err)
	}
}
