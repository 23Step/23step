package localserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
)

func TestLocalServerAskUserIn23stepOptInAndBlockingAnswer(t *testing.T) {
	t.Setenv("STEP23_PREFS_FILE", filepath.Join(t.TempDir(), "preferences.json"))

	srv, err := New(Config{
		DataDir:   filepath.Join(t.TempDir(), "local"),
		RedactPII: true,
		Version:   "test-local",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Create a run so we can verify LiveSnapshot & StepDocument integration.
	runPayload := bytes.NewBufferString(`{"screen_w":1280,"screen_h":800,"scale":1,"prompt":"Test local ask tool"}`)
	runResp, err := http.Post(ts.URL+"/runs", "application/json", runPayload)
	if err != nil {
		t.Fatalf("POST /runs: %v", err)
	}
	var created contract.CreateRunResponse
	_ = json.NewDecoder(runResp.Body).Decode(&created)
	runResp.Body.Close()

	shareResp, err := http.Post(ts.URL+"/runs/"+created.RunID+"/share", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST share: %v", err)
	}
	var shared contract.ShareResponse
	_ = json.NewDecoder(shareResp.Body).Decode(&shared)
	shareResp.Body.Close()

	// 1. Default tools/list must NOT advertise ask_user_in_23step (strictly opt-in).
	_, listDefault := postLocalMCP(t, ts.URL+"/mcp", "", "http://127.0.0.1:8787", "tools/list", nil, 1)
	if hasLocalTool(listDefault, "ask_user_in_23step") {
		t.Fatal("ask_user_in_23step must NOT be advertised by default")
	}

	// 2. Enabling via ?ask=1 advertises ask_user_in_23step.
	_, listQuery := postLocalMCP(t, ts.URL+"/mcp?ask=1", "", "http://127.0.0.1:8787", "tools/list", nil, 2)
	if !hasLocalTool(listQuery, "ask_user_in_23step") {
		t.Fatal("expected ask_user_in_23step when ?ask=1 is passed")
	}

	// 3. Enabling via /app/live/preferences persists askIn23step and advertises ask_user_in_23step without query/header.
	prefResp, err := http.Post(ts.URL+"/app/live/preferences", "application/json", strings.NewReader(`{"ask_in_23step":true}`))
	if err != nil {
		t.Fatalf("POST /app/live/preferences: %v", err)
	}
	prefResp.Body.Close()
	if prefResp.StatusCode != http.StatusOK {
		t.Fatalf("preferences status = %d", prefResp.StatusCode)
	}
	_, listPref := postLocalMCP(t, ts.URL+"/mcp", "", "http://127.0.0.1:8787", "tools/list", nil, 3)
	if !hasLocalTool(listPref, "ask_user_in_23step") {
		t.Fatal("expected ask_user_in_23step when askIn23step preference is enabled")
	}

	// 4. Blocking ask_user_in_23step unblocks immediately on POST /api/questions/{id}/answer.
	type resPair struct {
		code int
		body map[string]any
	}
	done := make(chan resPair, 1)
	go func() {
		r, b := postLocalMCP(t, ts.URL+"/mcp", "", "http://127.0.0.1:8787", "tools/call", map[string]any{
			"name": "ask_user_in_23step",
			"arguments": map[string]any{
				"run_id":       created.RunID,
				"title":        "Local option choice",
				"question":     "Pick one",
				"options":      []string{"Fast path", "Deep refactor"},
				"wait_seconds": 15,
			},
		}, 4)
		done <- resPair{code: r.StatusCode, body: b}
	}()

	var qid string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
		if err != nil {
			t.Fatalf("GET /app/live/snapshot: %v", err)
		}
		var snap LiveSnapshot
		_ = json.NewDecoder(snapResp.Body).Decode(&snap)
		snapResp.Body.Close()
		if len(snap.UserQuestions) > 0 {
			if snap.AskIn23step == nil || !*snap.AskIn23step {
				t.Fatal("expected AskIn23step=true in LiveSnapshot")
			}
			qid = snap.UserQuestions[0].ID
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if qid == "" {
		t.Fatal("pending question never appeared in local /app/live/snapshot")
	}

	// Step document JSON should include the pending question.
	docResp, err := http.Get(ts.URL + "/s/" + shared.ShareID + ".json")
	if err != nil {
		t.Fatalf("GET step json: %v", err)
	}
	var doc contract.StepDocument
	_ = json.NewDecoder(docResp.Body).Decode(&doc)
	docResp.Body.Close()
	if len(doc.UserQuestions) != 1 || doc.UserQuestions[0].ID != qid {
		t.Fatalf("step doc user_questions = %+v", doc.UserQuestions)
	}
	if doc.AskIn23step == nil || !*doc.AskIn23step {
		t.Fatalf("expected doc.AskIn23step=true after opting in, got %v", doc.AskIn23step)
	}

	// Answer via HTTP API.
	ansResp, err := http.Post(ts.URL+"/api/questions/"+qid+"/answer", "application/json", strings.NewReader(`{"answers":[{"question_id":"q1","selected":["Deep refactor"]}]}`))
	if err != nil {
		t.Fatalf("POST answer: %v", err)
	}
	ansResp.Body.Close()
	if ansResp.StatusCode != http.StatusOK {
		t.Fatalf("POST answer status = %d", ansResp.StatusCode)
	}

	select {
	case out := <-done:
		if out.code != http.StatusOK {
			t.Fatalf("tools/call status = %d body=%v", out.code, out.body)
		}
		res, _ := out.body["result"].(map[string]any)
		sc, _ := res["structuredContent"].(map[string]any)
		if sc["status"] != "answered" {
			t.Fatalf("structuredContent = %+v", sc)
		}
		content, _ := res["content"].([]any)
		txt, _ := content[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, "Deep refactor") {
			t.Fatalf("expected Deep refactor in answer text, got %q", txt)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("local ask_user_in_23step did not unblock after answer")
	}
}

func hasLocalTool(body map[string]any, name string) bool {
	res, _ := body["result"].(map[string]any)
	tools, _ := res["tools"].([]any)
	for _, it := range tools {
		m, _ := it.(map[string]any)
		if n, _ := m["name"].(string); n == name {
			return true
		}
	}
	return false
}

func TestLocalServerWaitingEventIDAndAskIn23stepDocFlag(t *testing.T) {
	srv, err := New(Config{
		DataDir:   t.TempDir(),
		PrefsFile: filepath.Join(t.TempDir(), "preferences.json"),
		Version:   "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	now := time.Now().UTC()
	rec, _, err := srv.store.CreateOrJoinRun(context.Background(), contract.CreateRunRequest{
		Prompt:  "Deploy staging release",
		ScreenW: 1280,
		ScreenH: 800,
		Scale:   1,
	})
	if err != nil {
		t.Fatalf("CreateOrJoinRun: %v", err)
	}
	runID := rec.ID
	if _, _, err := srv.store.StoreTraceEvents(context.Background(), []otelmap.Event{
		{
			RunID:   runID,
			Kind:    "thought",
			Ts:      now.Format(time.RFC3339),
			TsUnix:  now.UnixNano(),
			Harness: "claude-code",
			Text:    "Checking target region before deploy",
		},
		{
			RunID:    runID,
			Kind:     "tool_call",
			Ts:       now.Add(time.Second).Format(time.RFC3339),
			TsUnix:   now.Add(time.Second).UnixNano(),
			Harness:  "claude-code",
			ToolName: "AskUserQuestion",
			Status:   "waiting_for_user",
			Args:     `{"questions":[{"question":"Deploy to us-east1 or eu-west1?"}]}`,
		},
	}, false); err != nil {
		t.Fatalf("StoreTraceEvents: %v", err)
	}

	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot: %v", err)
	}
	var snap LiveSnapshot
	_ = json.NewDecoder(snapResp.Body).Decode(&snap)
	snapResp.Body.Close()

	if snap.AskIn23step != nil && *snap.AskIn23step {
		t.Fatal("expected ask_in_23step=false by default")
	}
	var found *LiveAgent
	for i := range snap.Agents {
		if snap.Agents[i].RunID == runID {
			found = &snap.Agents[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("run %s not in snapshot: %+v", runID, snap.Agents)
	}
	if found.Stage != contract.StepStatusWaitingForUser {
		t.Fatalf("stage = %q, want waiting_for_user", found.Stage)
	}
	if found.WaitingEventID == "" {
		t.Fatalf("expected non-empty waiting_event_id in LiveAgent")
	}

	docResp, err := http.Get(ts.URL + "/s/" + runID + ".json")
	if err != nil {
		t.Fatalf("GET step json: %v", err)
	}
	var doc contract.StepDocument
	_ = json.NewDecoder(docResp.Body).Decode(&doc)
	docResp.Body.Close()
	if doc.AskIn23step == nil || *doc.AskIn23step {
		t.Fatalf("expected doc.AskIn23step=false by default, got %v", doc.AskIn23step)
	}
	matchedEv := false
	for _, ev := range doc.Events {
		if ev.ID == found.WaitingEventID && ev.ToolName == "AskUserQuestion" {
			matchedEv = true
			break
		}
	}
	if !matchedEv {
		t.Fatalf("waiting_event_id %q did not match AskUserQuestion event in doc.Events: %+v", found.WaitingEventID, doc.Events)
	}
}

func TestLocalServerAskUserFallbackOnDismissTimeoutAndPrefTimeout(t *testing.T) {
	prefsPath := filepath.Join(t.TempDir(), "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsPath)

	srv, err := New(Config{
		DataDir:   filepath.Join(t.TempDir(), "local"),
		PrefsFile: prefsPath,
		RedactPII: true,
		Version:   "test-local",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Enable ask_in_23step and configure custom timeout preference (30s).
	prefResp, err := http.Post(ts.URL+"/app/live/preferences", "application/json", strings.NewReader(`{"ask_in_23step":true,"ui_prefs":{"askIn23stepTimeoutSec":30}}`))
	if err != nil {
		t.Fatalf("POST /app/live/preferences: %v", err)
	}
	var prefOut map[string]any
	_ = json.NewDecoder(prefResp.Body).Decode(&prefOut)
	prefResp.Body.Close()
	if prefResp.StatusCode != http.StatusOK {
		t.Fatalf("preferences status = %d body=%v", prefResp.StatusCode, prefOut)
	}
	if int(prefOut["ask_in_23step_timeout_sec"].(float64)) != 30 {
		t.Fatalf("ask_in_23step_timeout_sec = %v, want 30", prefOut["ask_in_23step_timeout_sec"])
	}
	if got := srv.localAskIn23stepTimeoutSeconds(context.Background()); got != 30 {
		t.Fatalf("localAskIn23stepTimeoutSeconds = %d, want 30", got)
	}
	snapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET /app/live/snapshot: %v", err)
	}
	var initSnap LiveSnapshot
	_ = json.NewDecoder(snapResp.Body).Decode(&initSnap)
	snapResp.Body.Close()
	if initSnap.AskIn23stepTimeoutSec == nil || *initSnap.AskIn23stepTimeoutSec != 30 {
		t.Fatalf("snapshot ask_in_23step_timeout_sec = %v, want 30", initSnap.AskIn23stepTimeoutSec)
	}

	// 1. Dismiss/cancel returns fallback_to_harness=true + fallback_reason="dismissed".
	type resPair struct {
		code int
		body map[string]any
	}
	dismissCh := make(chan resPair, 1)
	go func() {
		r, b := postLocalMCP(t, ts.URL+"/mcp", "", "http://127.0.0.1:8787", "tools/call", map[string]any{
			"name": "ask_user_in_23step",
			"arguments": map[string]any{
				"question":     "Dismiss to harness?",
				"options":      []string{"Yes", "No"},
				"wait_seconds": 15,
			},
		}, 10)
		dismissCh <- resPair{code: r.StatusCode, body: b}
	}()

	var dismissQID string
	var dismissQ contract.UserQuestionRecord
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		sr, _ := http.Get(ts.URL + "/app/live/snapshot")
		var s LiveSnapshot
		_ = json.NewDecoder(sr.Body).Decode(&s)
		sr.Body.Close()
		if len(s.UserQuestions) > 0 {
			dismissQ = s.UserQuestions[0]
			dismissQID = dismissQ.ID
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if dismissQID == "" {
		t.Fatal("pending dismiss question never appeared")
	}
	if ttl := dismissQ.ExpiresUnix - dismissQ.CreatedUnix; ttl < 15 || ttl > 40 {
		t.Fatalf("default keep_pending=false question TTL = %ds, want bounded near wait_seconds+15 (15..40s)", ttl)
	}

	cancelResp, err := http.Post(ts.URL+"/api/questions/"+dismissQID+"/answer", "application/json", strings.NewReader(`{"cancel":true}`))
	if err != nil {
		t.Fatalf("POST cancel: %v", err)
	}
	cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel status = %d", cancelResp.StatusCode)
	}

	select {
	case out := <-dismissCh:
		res, _ := out.body["result"].(map[string]any)
		sc, _ := res["structuredContent"].(map[string]any)
		if sc["status"] != "canceled" || sc["fallback_to_harness"] != true || sc["fallback_reason"] != "dismissed" {
			t.Fatalf("unexpected dismiss structuredContent: %+v", sc)
		}
		content, _ := res["content"].([]any)
		txt, _ := content[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, "Immediately re-ask") || !strings.Contains(txt, "Do NOT call ask_user_in_23step again") {
			t.Fatalf("expected harness fallback instructions on dismiss, got %q", txt)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("dismissed ask_user_in_23step did not unblock")
	}

	// 2. Default wait timeout closes the card (status=timed_out) and instructs harness fallback.
	_, timeoutBody := postLocalMCP(t, ts.URL+"/mcp", "", "http://127.0.0.1:8787", "tools/call", map[string]any{
		"name": "ask_user_in_23step",
		"arguments": map[string]any{
			"question":     "Timeout to harness?",
			"options":      []string{"Fast", "Slow"},
			"wait_seconds": 5,
		},
	}, 11)
	tRes, _ := timeoutBody["result"].(map[string]any)
	tSC, _ := tRes["structuredContent"].(map[string]any)
	if tSC["status"] != "timed_out" || tSC["fallback_to_harness"] != true || tSC["fallback_reason"] != "timeout" {
		t.Fatalf("unexpected timeout structuredContent: %+v", tSC)
	}
	tContent, _ := tRes["content"].([]any)
	tTxt, _ := tContent[0].(map[string]any)["text"].(string)
	if !strings.Contains(tTxt, "Timed out") || !strings.Contains(tTxt, "Do NOT call ask_user_in_23step again") {
		t.Fatalf("expected harness fallback instructions on timeout, got %q", tTxt)
	}
	// Timed-out question must be removed from live snapshot so the widget card closes.
	afterSnapResp, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatalf("GET snapshot after timeout: %v", err)
	}
	var afterSnap LiveSnapshot
	_ = json.NewDecoder(afterSnapResp.Body).Decode(&afterSnap)
	afterSnapResp.Body.Close()
	if len(afterSnap.UserQuestions) != 0 {
		t.Fatalf("expected 0 pending questions after timeout close, got %+v", afterSnap.UserQuestions)
	}

	// 3. Explicit keep_pending=true preserves the full default expiry window for later resumption.
	_, keepBody := postLocalMCP(t, ts.URL+"/mcp", "", "http://127.0.0.1:8787", "tools/call", map[string]any{
		"name": "ask_user_in_23step",
		"arguments": map[string]any{
			"question":     "Keep open for resume?",
			"options":      []string{"Yes", "No"},
			"wait_seconds": 5,
			"keep_pending": true,
		},
	}, 12)
	kRes, _ := keepBody["result"].(map[string]any)
	kSC, _ := kRes["structuredContent"].(map[string]any)
	kID, _ := kSC["question_id"].(string)
	if kSC["status"] != "pending" || !contract.ValidUserQuestionID(kID) {
		t.Fatalf("expected pending keep_pending question, got %+v", kSC)
	}
	kRec, err := srv.store.GetUserQuestion(context.Background(), kID)
	if err != nil {
		t.Fatalf("GetUserQuestion(%s): %v", kID, err)
	}
	if ttl := kRec.ExpiresUnix - kRec.CreatedUnix; ttl < int64(contract.DefaultUserQuestionExpirySeconds)-5 {
		t.Fatalf("keep_pending=true TTL = %ds, want >= %ds", ttl, contract.DefaultUserQuestionExpirySeconds-5)
	}
}
