package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step-client/cli/internal/authstore"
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
