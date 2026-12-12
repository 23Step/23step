package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/internal/authstore"
)

func TestMCPStdioProxyAskIn23stepHeaderAndTimeout(t *testing.T) {
	var seenAskHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAskHeader = r.Header.Get("X-23step-Ask")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` + "\n"))
	}))
	t.Cleanup(srv.Close)

	proxy := &mcpStdioProxy{
		mcpURL:   srv.URL,
		client:   &http.Client{},
		askOptIn: true,
		resolveAuth: func() (authstore.ResolvedAuth, error) {
			return authstore.ResolvedAuth{Kind: "none"}, nil
		},
	}

	var out bytes.Buffer
	if err := proxy.run(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out); err != nil {
		t.Fatalf("proxy.run: %v", err)
	}
	if !strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("unexpected proxy output: %s", out.String())
	}
	if seenAskHeader != "1" {
		t.Fatalf("X-23step-Ask header = %q, want 1", seenAskHeader)
	}

	// Verify per-request timeout scales up for blocking ask_user_in_23step calls.
	normalDur := mcpProxyRequestTimeout([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), 60*time.Second)
	if normalDur != 60*time.Second {
		t.Fatalf("normal timeout = %v, want 60s", normalDur)
	}
	askDur := mcpProxyRequestTimeout([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask_user_in_23step","arguments":{"wait_seconds":180}}}`), 60*time.Second)
	if askDur < 200*time.Second {
		t.Fatalf("ask timeout = %v, want >= 200s", askDur)
	}
}
