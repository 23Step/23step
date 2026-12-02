package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/internal/authstore"
	"github.com/23Step/23step/cli/internal/localserver"
)

type stubRefreshSource struct {
	tok       string
	refreshed string
	calls     int
}

func (s *stubRefreshSource) Token(_ context.Context) (string, error) {
	return s.tok, nil
}

func (s *stubRefreshSource) ForceRefresh(_ context.Context, _ string) (string, error) {
	s.calls++
	s.tok = s.refreshed
	return s.refreshed, nil
}

func TestMCPStdioProxyForwardsJSONSSERefreshAndNotifications(t *testing.T) {
	var seenSessions []string
	var seenAuths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuths = append(seenAuths, r.Header.Get("Authorization"))
		seenSessions = append(seenSessions, r.Header.Get("MCP-Session-Id"))
		if r.Header.Get("Authorization") == "Bearer expired_tok" {
			http.Error(w, "expired", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("MCP-Session-Id", "sess_42")
			_, _ = w.Write([]byte("{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"result\": {\"ok\": true}\n}\n"))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[\"get_run_summary\"]}}\n\n"))
		default:
			http.Error(w, "unknown", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	src := &stubRefreshSource{tok: "expired_tok", refreshed: "fresh_oauth_tok"}
	proxy := &mcpStdioProxy{
		mcpURL: srv.URL,
		client: srv.Client(),
		resolveAuth: func() (authstore.ResolvedAuth, error) {
			return authstore.ResolvedAuth{Source: src, Kind: "oauth", Origin: "test"}, nil
		},
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := proxy.run(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("proxy.run: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSON-RPC reply lines (notification suppressed), got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"id":1`) || !strings.Contains(lines[0], `"ok":true`) {
		t.Fatalf("unexpected initialize reply: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"id":2`) || !strings.Contains(lines[1], `get_run_summary`) {
		t.Fatalf("unexpected SSE tools/list reply: %s", lines[1])
	}
	if src.calls != 1 {
		t.Fatalf("expected 1 OAuth ForceRefresh call on 401, got %d", src.calls)
	}
	if len(seenSessions) < 4 || seenSessions[2] != "sess_42" || seenSessions[3] != "sess_42" {
		t.Fatalf("expected MCP-Session-Id forwarded after initialize, got %v", seenSessions)
	}
}

func TestMCPProxyURLAndMissingAuth(t *testing.T) {
	if !allowedMCPProxyURL("https://mcp.23step.com/mcp") {
		t.Fatal("expected https URL allowed")
	}
	if !allowedMCPProxyURL("http://127.0.0.1:8080/mcp") {
		t.Fatal("expected loopback http allowed")
	}
	if allowedMCPProxyURL("http://mcp.23step.com/mcp") {
		t.Fatal("expected non-loopback plaintext http rejected")
	}
	if got := apiBaseForMCPURL("https://mcp.23step.com/mcp"); got != "https://api.23step.com" {
		t.Fatalf("apiBaseForMCPURL(prod) = %q, want https://api.23step.com", got)
	}
	if got := apiBaseForMCPURL("https://dev.23step.com/mcp"); got != "https://dev.23step.com" {
		t.Fatalf("apiBaseForMCPURL(dev) = %q, want https://dev.23step.com", got)
	}

	proxy := &mcpStdioProxy{
		mcpURL: "https://mcp.23step.com/mcp",
		client: http.DefaultClient,
		resolveAuth: func() (authstore.ResolvedAuth, error) {
			return authstore.ResolvedAuth{}, authstore.ErrNotAuthenticated
		},
	}
	var out bytes.Buffer
	if err := proxy.run(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n"), &out); err != nil {
		t.Fatalf("proxy.run: %v", err)
	}
	if !strings.Contains(out.String(), `"code":-32001`) || !strings.Contains(out.String(), `"id":7`) {
		t.Fatalf("expected JSON-RPC -32001 error for missing auth, got: %s", out.String())
	}
}

func TestMCPProxyLocalResolutionAndKeylessEndToEnd(t *testing.T) {
	t.Setenv("STEP23_LOCAL_ADDR", "")
	t.Setenv("STEP23_MCP_URL", "")
	t.Setenv("STEP23_LOCAL_TOKEN", "")
	t.Setenv("STEP23_TOKEN", "")
	t.Setenv("STEP23_OTEL_KEY", "")
	t.Setenv("STEP23_MCP_KEY", "")

	if got := resolveMCPProxyURL("", false, true); got != "http://127.0.0.1:8787/mcp" {
		t.Fatalf("resolveMCPProxyURL(--local) = %q, want http://127.0.0.1:8787/mcp", got)
	}
	t.Setenv("STEP23_LOCAL_ADDR", "127.0.0.1:9191")
	if got := resolveMCPProxyURL("", false, true); got != "http://127.0.0.1:9191/mcp" {
		t.Fatalf("resolveMCPProxyURL(--local with STEP23_LOCAL_ADDR) = %q", got)
	}
	if got := resolveMCPProxyURL("http://127.0.0.1:9999/mcp", false, true); got != "http://127.0.0.1:9999/mcp" {
		t.Fatalf("explicit url should win, got %q", got)
	}
	if got := resolveMCPProxyURL("", true, false); got != defaultDevMCPURL {
		t.Fatalf("resolveMCPProxyURL(--dev) = %q, want %q", got, defaultDevMCPURL)
	}

	// Spin up a real localserver and exercise mcpStdioProxy keyless against POST /mcp.
	ls, err := localserver.New(localserver.Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test",
	})
	if err != nil {
		t.Fatalf("localserver.New: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })
	ts := httptest.NewServer(ls.Handler())
	t.Cleanup(ts.Close)

	mcpURL := ts.URL + "/mcp"
	proxy := &mcpStdioProxy{
		mcpURL: mcpURL,
		client: ts.Client(),
		resolveAuth: func() (authstore.ResolvedAuth, error) {
			return resolveMCPProxyAuth("", mcpURL)
		},
	}

	// 1. Initialize, list tools, create a run via set_run_prompt, and fetch its manifest via full local URL.
	initAndCreate := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"set_run_prompt","arguments":{"prompt":"Verify local MCP stdio bridge"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := proxy.run(context.Background(), strings.NewReader(initAndCreate), &out); err != nil {
		t.Fatalf("proxy.run: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC replies, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"23step-local"`) {
		t.Fatalf("expected 23step-local serverInfo in initialize reply: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"get_run_summary"`) || !strings.Contains(lines[1], `"inspect_step"`) {
		t.Fatalf("expected core tools in tools/list reply: %s", lines[1])
	}
	if !strings.Contains(lines[2], `"id":3`) || strings.Contains(lines[2], `"isError":true`) {
		t.Fatalf("set_run_prompt failed: %s", lines[2])
	}

	// Extract the created run ID from set_run_prompt reply text and pass it back as a shared /s/<id> link.
	var createResp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &createResp); err != nil || len(createResp.Result.Content) == 0 {
		t.Fatalf("parse createResp: %v (%s)", err, lines[2])
	}
	var runID string
	for _, field := range strings.Fields(createResp.Result.Content[0].Text) {
		if strings.HasPrefix(field, "run_id=") {
			runID = strings.TrimSpace(strings.TrimPrefix(field, "run_id="))
			break
		}
		if strings.Contains(field, "/s/") {
			parts := strings.Split(field, "/s/")
			runID = strings.Trim(parts[len(parts)-1], "`.,)")
			break
		}
	}
	if runID == "" {
		t.Fatalf("could not locate run_id in set_run_prompt output: %s", createResp.Result.Content[0].Text)
	}

	summaryCall := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_run_summary","arguments":{"run_id":"` + ts.URL + `/s/` + runID + `"}}}` + "\n"
	out.Reset()
	if err := proxy.run(context.Background(), strings.NewReader(summaryCall), &out); err != nil {
		t.Fatalf("proxy.run summary: %v", err)
	}
	if !strings.Contains(out.String(), "Verify local MCP stdio bridge") || strings.Contains(out.String(), `"isError":true`) {
		t.Fatalf("unexpected get_run_summary reply: %s", out.String())
	}
}
