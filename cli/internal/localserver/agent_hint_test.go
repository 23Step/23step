package localserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestLocalReplayUIIncludesHiddenMCPAgentInstructionsWithoutCloudLeaks(t *testing.T) {
	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-local",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	runResp, err := http.Post(ts.URL+"/runs", "application/json", bytes.NewBufferString(`{
		"screen_w": 1280,
		"screen_h": 800,
		"scale": 1,
		"session_id": "local-sess-hint-1",
		"session_title": "Local Hint Session",
		"prompt": "Check local hidden MCP instructions"
	}`))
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

	for _, tc := range []struct {
		name string
		path string
		ref  string
	}{
		{"local step replay", "/s/" + shared.ShareID, `run_id=&#34;` + shared.ShareID + `&#34;`},
		{"local session replay", "/app/sessions/local-sess-hint-1", `session_id=&#34;local-sess-hint-1&#34;`},
	} {
		resp, err := http.Get(ts.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		html := string(readAllClose(t, resp.Body))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d", tc.path, resp.StatusCode)
		}
		for _, want := range []string{
			`<meta name="ai-agent-instructions" content="`,
			`<aside class="sr-only" data-agent-instructions="mcp-oauth2">`,
			ts.URL + "/mcp",
			"OAuth 2.1",
			"get_run_summary",
			tc.ref,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("%s missing %q", tc.name, want)
			}
		}
		for _, bad := range []string{"__AGENT_META__", "__AGENT_HINT__", "mcp.23step.com", "app.23step.com"} {
			if strings.Contains(html, bad) {
				t.Errorf("%s leaked %q", tc.name, bad)
			}
		}
	}
}
