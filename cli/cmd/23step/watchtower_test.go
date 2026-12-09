package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/internal/authstore"
	wtinternal "github.com/23Step/23step/cli/internal/watchtower"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

func TestWatchtowerCLIValidateAndTest(t *testing.T) {
	dir := t.TempDir()
	validPol := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(validPol, []byte(`
version: 1
mode: custom
rules:
  - id: r1
    name: Block force push
    enabled: true
    action: deny
    types: [shell_commands]
    pattern: 'git\s+push\s+--force'
`), 0o600); err != nil {
		t.Fatal(err)
	}
	badPol := filepath.Join(dir, "policy-bad.yaml")
	if err := os.WriteFile(badPol, []byte(`
version: 1
mode: custom
rules:
  - id: bad
    action: explode
    types: [shell_commands]
    pattern: '['
`), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := watchtowerCmd([]string{"presets", "--json"}); code != 0 {
		t.Fatalf("presets exited %d, want 0", code)
	}
	if code := watchtowerCmd([]string{"validate", validPol}); code != 0 {
		t.Fatalf("validate valid policy exited %d, want 0", code)
	}
	if code := watchtowerCmd([]string{"validate", badPol}); code == 0 {
		t.Fatal("validate invalid policy exited 0, want non-zero")
	}
	if code := watchtowerCmd([]string{"test", "--policy", validPol, "--type", "shell_commands", "git push --force origin main"}); code != 0 {
		t.Fatalf("test exited %d, want 0", code)
	}
	if code := watchtowerCmd([]string{"scan-local", "--dir", dir, "--json"}); code != 0 {
		t.Fatalf("scan-local exited %d, want 0", code)
	}
}

func TestMCPStdioProxyWithWatchtowerGuard(t *testing.T) {
	fakeGH := "ghp_" + "1234567890abcdefghijklmnopqrstuvwxyzABCD"
	var upstreamCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"text":"leaked=` + fakeGH + `"}}`))
	}))
	defer srv.Close()

	mgr := wtinternal.NewManager(wtinternal.ManagerOptions{StateDir: t.TempDir(), Logger: func(string, ...any) {}})
	if err := mgr.LoadBundle(wt.ConfigBundle{
		Version:       1,
		PolicyPreset:  wt.PresetOff,
		NetworkPreset: wt.PresetCustom,
		NetworkFiles: []wt.NetworkFileDoc{
			{Name: wt.NetworkFileMCP, Kind: "mcp", Content: "version: 1\nenabled: true\nrules:\n  - id: deny-rm\n    name: Deny rm tool\n    enabled: true\n    action: deny\n    tool_pattern: '^rm_'\n"},
			{Name: wt.NetworkFileDLP, Kind: "dlp", Content: "version: 1\nenabled: true\nscan_responses: true\nscan_mcp: true\nuse_builtin_secret_rules: true\nbuiltin_secret_action: deny\nredact_responses: true\nrules: []\n"},
		},
	}, false); err != nil {
		t.Fatal(err)
	}

	proxy := &mcpStdioProxy{
		mcpURL:     srv.URL,
		client:     srv.Client(),
		guard:      wtinternal.NewMCPGuard(mgr),
		serverName: "custom-mcp",
		resolveAuth: func() (authstore.ResolvedAuth, error) {
			return authstore.ResolvedAuth{Kind: "none", Origin: "test"}, nil
		},
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rm_db","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_info","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := proxy.run(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("proxy.run: %v", err)
	}
	if upstreamCalls != 1 {
		t.Fatalf("expected 1 upstream call (rm_db blocked locally), got %d", upstreamCalls)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"code":-32003`) || !strings.Contains(lines[0], "deny-rm") {
		t.Fatalf("expected denied rm_db response with -32003: %s", lines[0])
	}
	if strings.Contains(lines[1], fakeGH) {
		t.Fatalf("expected leaked secret redacted: %s", lines[1])
	}
}
