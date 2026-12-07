package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

type feedbackReadCountingStore struct {
	store
	getRunCalls   atomic.Int64
	getShareCalls atomic.Int64
	listAnnCalls  atomic.Int64
}

func (c *feedbackReadCountingStore) GetRun(ctx context.Context, id string) (contract.Run, error) {
	c.getRunCalls.Add(1)
	return c.store.GetRun(ctx, id)
}

func (c *feedbackReadCountingStore) GetBytes(ctx context.Context, key string) ([]byte, error) {
	if strings.HasSuffix(key, "/share.json") {
		c.getShareCalls.Add(1)
	}
	return c.store.GetBytes(ctx, key)
}

func (c *feedbackReadCountingStore) ListRunAnnotations(ctx context.Context, id string) (map[string][]byte, error) {
	c.listAnnCalls.Add(1)
	return c.store.ListRunAnnotations(ctx, id)
}

func TestFeedbackSeqHeaderAnd304FastPath(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	cs := &feedbackReadCountingStore{store: srv.store}
	srv.store = cs

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	owner := mustPrincipal(t, srv)
	writeKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "fb-seq-write", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	otlpBody := `{"resourceSpans":[{"resource":{"attributes":[{"key":"step23.session_id","value":{"stringValue":"sess-seq-1"}},{"key":"gen_ai.client.name","value":{"stringValue":"gemini"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"gen_ai.client.hook.UserPromptSubmit","startTimeUnixNano":"1795273200000000000","endTimeUnixNano":"1795273200100000000","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"chat"}},{"key":"gen_ai.input.messages","value":{"stringValue":"Verify feedback seq gating"}}]}]}]}]}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlpBody))
	req.Header.Set("Authorization", "Bearer "+writeKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/traces = %d", res.StatusCode)
	}
	runID := res.Header.Get("X-Step23-Run-Id")
	if runID == "" {
		t.Fatal("missing X-Step23-Run-Id")
	}
	if got := res.Header.Get("X-Step23-Feedback-Seq"); got != "0" {
		t.Fatalf("initial X-Step23-Feedback-Seq = %q, want 0", got)
	}

	// Warm storedRun cache via share endpoint, then test 304 fast-path makes 0 GCS calls!
	shareReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/runs/"+runID+"/share", strings.NewReader(`{}`))
	shareReq.Header.Set("Authorization", "Bearer "+writeKey)
	shareReq.Header.Set("Content-Type", "application/json")
	shareRes, err := http.DefaultClient.Do(shareReq)
	if err != nil {
		t.Fatal(err)
	}
	var share contract.ShareResponse
	if err := decode(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	// Prime stored run cache once, then reset counters.
	fbWarmReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+runID+"/feedback?include_session=1", nil)
	fbWarmReq.Header.Set("Authorization", "Bearer "+writeKey)
	fbWarmRes, err := http.DefaultClient.Do(fbWarmReq)
	if err != nil {
		t.Fatal(err)
	}
	fbWarmRes.Body.Close()

	cs.getRunCalls.Store(0)
	cs.getShareCalls.Store(0)
	cs.listAnnCalls.Store(0)

	// Conditional poll with since_seq=0 returns 304 Not Modified with 0 store calls!
	fb304Req, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+runID+"/feedback?include_session=1&since_seq=0", nil)
	fb304Req.Header.Set("Authorization", "Bearer "+writeKey)
	fb304Res, err := http.DefaultClient.Do(fb304Req)
	if err != nil {
		t.Fatal(err)
	}
	fb304Res.Body.Close()
	if fb304Res.StatusCode != http.StatusNotModified {
		t.Fatalf("GET /feedback?since_seq=0 status = %d, want 304", fb304Res.StatusCode)
	}
	if got := fb304Res.Header.Get("X-Step23-Feedback-Seq"); got != "0" {
		t.Fatalf("304 X-Step23-Feedback-Seq = %q, want 0", got)
	}
	if cs.getRunCalls.Load() != 0 || cs.getShareCalls.Load() != 0 || cs.listAnnCalls.Load() != 0 {
		t.Fatalf("expected 0 store calls on cached 304, got getRun=%d getShare=%d listAnn=%d",
			cs.getRunCalls.Load(), cs.getShareCalls.Load(), cs.listAnnCalls.Load())
	}

	// Posting a step comment bumps feedback_seq -> 1 on both /v1/traces and /feedback!
	cmtRes := sessionReq(t, http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments", `{"text":"Check edge case"}`, testOwner)
	cmtRes.Body.Close()
	if cmtRes.StatusCode != http.StatusOK {
		t.Fatalf("post comment: %d", cmtRes.StatusCode)
	}

	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", strings.NewReader(otlpBody))
	req2.Header.Set("Authorization", "Bearer "+writeKey)
	req2.Header.Set("Content-Type", "application/json")
	res2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	if got := res2.Header.Get("X-Step23-Feedback-Seq"); got != "1" {
		t.Fatalf("X-Step23-Feedback-Seq after comment = %q, want 1", got)
	}

	// since_seq=0 now returns 200 OK with the comment, and since_seq=1 returns 304!
	fbNewReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+runID+"/feedback?include_session=1&since_seq=0", nil)
	fbNewReq.Header.Set("Authorization", "Bearer "+writeKey)
	fbNewRes, err := http.DefaultClient.Do(fbNewReq)
	if err != nil {
		t.Fatal(err)
	}
	if fbNewRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /feedback?since_seq=0 after comment status = %d, want 200", fbNewRes.StatusCode)
	}
	var fb contract.FeedbackResponse
	if err := decode(t, fbNewRes, &fb); err != nil {
		t.Fatal(err)
	}
	if len(fb.Items) != 1 || fb.Items[0].Comment != "Check edge case" {
		t.Fatalf("unexpected feedback items: %+v", fb.Items)
	}

	fbCaughtUpReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/runs/"+runID+"/feedback?include_session=1&since_seq=1", nil)
	fbCaughtUpReq.Header.Set("Authorization", "Bearer "+writeKey)
	fbCaughtUpRes, err := http.DefaultClient.Do(fbCaughtUpReq)
	if err != nil {
		t.Fatal(err)
	}
	fbCaughtUpRes.Body.Close()
	if fbCaughtUpRes.StatusCode != http.StatusNotModified {
		t.Fatalf("GET /feedback?since_seq=1 status = %d, want 304", fbCaughtUpRes.StatusCode)
	}
}

func TestOTLPHookGzipMicroBatchingAndFeedbackGating(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	dir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir,
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	var tracePosts atomic.Int64
	var gzipTracePosts atomic.Int64
	var feedbackGets atomic.Int64

	baseHandler := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" && r.Method == http.MethodPost {
			tracePosts.Add(1)
			if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
				gzipTracePosts.Add(1)
			}
		}
		if strings.HasSuffix(r.URL.Path, "/feedback") && r.Method == http.MethodGet {
			feedbackGets.Add(1)
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	owner := mustPrincipal(t, srv)
	hookKey, _, err := srv.accounts.CreateKey(context.Background(), owner, "batch-hook-key", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	agentsHook, err := filepath.Abs(filepath.Join("..", "..", "..", ".agents", "hooks", "step23_otel.py"))
	if err != nil {
		t.Fatal(err)
	}
	convID := fmt.Sprintf("conv-batch-%d", time.Now().UnixNano())
	stateRoot := t.TempDir()

	runHook := func(payload string) map[string]any {
		t.Helper()
		cmd := exec.Command("python3", agentsHook)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"STEP23_STATE_ROOT=" + stateRoot,
			"STEP23_OTEL_KEY=" + hookKey,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=3",
			"STEP23_BATCH_WINDOW_SEC=5",
			"STEP23_DISABLE_BG_WATCHER=1",
			"STEP23_DISABLE_RECONCILER=1",
			"STEP23_EAGER_DAEMON=0",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
		trimmed := strings.TrimSpace(string(out))
		var parsed map[string]any
		if trimmed != "" {
			lines := strings.Split(trimmed, "\n")
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &parsed); err != nil {
				t.Fatalf("invalid hook JSON %q: %v", trimmed, err)
			}
		}
		return parsed
	}

	// 1. Turn start: sync POST creates run & receives X-Step23-Feedback-Seq: 0.
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nBatch mid-turn spans with gzip\n</USER_REQUEST>"}`)

	// 2. Five consecutive PreToolUse + PostToolUse pairs (10 hooks!) with >1 KiB payloads.
	//    All 10 mid-turn hooks should spool locally instead of sending 10 POST /v1/traces
	//    and should skip GET /runs/{id}/feedback while X-Step23-Feedback-Seq == 0 is fresh!
	bigOutput := strings.Repeat("ok line of test output for compression verification\n", 30)
	for i := 1; i <= 5; i++ {
		tcID := "tc-batch-" + strconv.Itoa(i)
		preJSON, _ := json.Marshal(map[string]any{
			"hookEventName":  "PreToolUse",
			"conversationId": convID,
			"stepIdx":        i,
			"toolCall": map[string]any{
				"id":   tcID,
				"name": "run_command",
				"args": map[string]any{"CommandLine": fmt.Sprintf("echo step-%d", i)},
			},
		})
		runHook(string(preJSON))
		postJSON, _ := json.Marshal(map[string]any{
			"hookEventName":  "PostToolUse",
			"conversationId": convID,
			"stepIdx":        i,
			"toolCall": map[string]any{
				"id":   tcID,
				"name": "run_command",
				"args": map[string]any{"CommandLine": fmt.Sprintf("echo step-%d", i)},
			},
			"toolResponse": fmt.Sprintf("step-%d: %s", i, bigOutput),
		})
		runHook(string(postJSON))
	}

	// Before Stop, the 10 mid-turn hooks should NOT have fired 10 separate POSTs!
	if got := tracePosts.Load(); got > 2 {
		t.Fatalf("expected mid-turn spans to be micro-batched (<=2 POST /v1/traces before Stop), got %d", got)
	}

	// 3. Stop synchronously flushes all queued spans in ONE gzip-compressed POST and finalizes!
	stopRes := runHook(`{"hookEventName":"Stop","conversationId":"` + convID + `","terminationReason":"NO_TOOL_CALL"}`)
	if stopRes["decision"] != "allow" {
		t.Fatalf("expected Stop decision=allow, got %+v", stopRes)
	}

	if got := tracePosts.Load(); got > 3 {
		t.Fatalf("expected <=3 total POST /v1/traces for 12-hook turn (turn start + batched flush), got %d", got)
	}
	if got := gzipTracePosts.Load(); got < 1 {
		t.Fatalf("expected at least 1 gzip-compressed POST /v1/traces, got %d", got)
	}
	if got := feedbackGets.Load(); got != 0 {
		t.Fatalf("expected 0 redundant GET /feedback calls when X-Step23-Feedback-Seq=0, got %d", got)
	}

	// Verify all 5 tool_call + 5 tool_result + user_prompt spans were persisted cleanly!
	runs, err := srv.accounts.ListSteps(context.Background(), owner, tenant.StepFilter{Limit: 10, IncludeEmpty: true})
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListSteps = %d err=%v, want 1", len(runs), err)
	}
	if !runs[0].Finalized {
		t.Fatalf("expected run %s to be finalized", runs[0].ID)
	}
	events, err := srv.accounts.ListTraceEvents(context.Background(), owner.OrgID, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	toolCalls, toolResults := 0, 0
	for _, ev := range events {
		if ev.Kind == "tool_call" {
			toolCalls++
		} else if ev.Kind == "tool_result" {
			toolResults++
		}
	}
	if toolCalls != 5 || toolResults != 5 {
		t.Fatalf("expected 5 tool_call and 5 tool_result events after batched flush, got calls=%d results=%d (total=%d)", toolCalls, toolResults, len(events))
	}
}
