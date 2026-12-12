package localserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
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
