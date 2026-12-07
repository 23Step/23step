package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestInitializeNegotiatesProtocolVersion(t *testing.T) {
	ts, key := protocolServer(t)
	cases := []struct {
		asked string
		want  string
	}{
		{asked: "2025-11-25", want: "2025-11-25"},
		{asked: "2025-06-18", want: "2025-06-18"},
		{asked: "2025-03-26", want: "2025-03-26"},
		{asked: "2024-11-05", want: "2024-11-05"},
		{asked: "2026-07-01", want: protocolVersion},
		{asked: "not-a-version", want: protocolVersion},
		{asked: "", want: protocolVersion},
	}
	for _, tc := range cases {
		var params any
		if tc.asked != "" {
			params = map[string]any{"protocolVersion": tc.asked}
		}
		res := postMCP(t, ts.URL+"/mcp", key, "initialize", params, "")
		if res.StatusCode != http.StatusOK {
			t.Fatalf("initialize %q status %d %s", tc.asked, res.StatusCode, res.Body)
		}
		var env struct {
			Error  *json.RawMessage `json:"error"`
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		if err := json.Unmarshal(res.Body, &env); err != nil {
			t.Fatal(err)
		}
		if env.Error != nil {
			t.Fatalf("initialize %q returned an error: %s", tc.asked, *env.Error)
		}
		if env.Result.ProtocolVersion != tc.want {
			t.Fatalf("initialize %q answered %q, want %q", tc.asked, env.Result.ProtocolVersion, tc.want)
		}
	}
}

func TestLaterRequestsTolerateProtocolHeader(t *testing.T) {
	ts, key := protocolServer(t)
	headers := []string{
		"",
		"2025-11-25",
		"2025-06-18",
		"2024-11-05",
		"2099-01-01",
		"not-a-version",
		"2025-11-25, 2025-06-18",
	}
	for _, header := range headers {
		res := postMCP(t, ts.URL+"/mcp", key, "tools/list", nil, header)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("tools/list header %q status %d %s", header, res.StatusCode, res.Body)
		}
		if bytes.Contains(res.Body, []byte(`"error"`)) {
			t.Fatalf("tools/list header %q error %s", header, res.Body)
		}
		note := postMCP(t, ts.URL+"/mcp", key, "notifications/initialized", map[string]any{}, header)
		if note.StatusCode != http.StatusAccepted {
			t.Fatalf("notification header %q status %d", header, note.StatusCode)
		}
	}
}

func TestInitializeKeepsReadFirstAndNamesWriteTools(t *testing.T) {
	ts, key := protocolServer(t)
	res := postMCP(t, ts.URL+"/mcp", key, "initialize", map[string]any{"protocolVersion": "2025-06-18"}, "")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("initialize status %d %s", res.StatusCode, res.Body)
	}
	var env struct {
		Result struct {
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.Body, &env); err != nil {
		t.Fatal(err)
	}
	text := env.Result.Instructions
	if !strings.HasPrefix(text, "Progressive disclosure:") {
		t.Fatalf("instructions lost the read-first order: %s", text)
	}
	for _, name := range []string{"get_run_summary", "inspect_step", "search_run_logs", "get_step_image", "set_run_prompt", "record_command"} {
		if !strings.Contains(text, name) {
			t.Fatalf("instructions missing %s: %s", name, text)
		}
	}
	if strings.Contains(text, "get_step_summary") || strings.Contains(text, "inspect_moment") {
		t.Fatalf("instructions advertise a legacy alias: %s", text)
	}
}

func protocolServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := db.CreateKey(ctx, owner, "mcp", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{DB: db, Frames: memFrames{}, Plans: billing.DefaultCatalog("")}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, key
}

func postMCP(t *testing.T, rawURL, key, method string, params any, protocol string) httpResult {
	t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "method": method}
	if method != "notifications/initialized" {
		body["id"] = 1
	}
	if params != nil {
		body["params"] = params
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, rawURL, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if protocol != "" {
		req.Header.Set("MCP-Protocol-Version", protocol)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return httpResult{StatusCode: resp.StatusCode, Header: resp.Header, Body: b}
}
