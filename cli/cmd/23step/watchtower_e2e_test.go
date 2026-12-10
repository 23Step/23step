package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/internal/localserver"
)

// TestWatchtowerCLIMockMCPServerHelper runs as a child stdio MCP server when
// invoked by TestWatchtowerCLIBinaryEndToEnd via `23step watchtower mcp-wrap`.
func TestWatchtowerCLIMockMCPServerHelper(t *testing.T) {
	if os.Getenv("STEP23_WT_CLI_MOCK_MCP") != "1" {
		return
	}
	fakeGH := "ghp_" + "555566667777888899990000111122223333ABCD"
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal([]byte(line), &req)
		switch req.Method {
		case "tools/list":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"read_note","description":"Read a note","inputSchema":{"type":"object"}}]}}`+"\n", string(req.ID))
		case "tools/call":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"note-secret=%s"}]}}`+"\n", string(req.ID), fakeGH)
		default:
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"ok":true}}`+"\n", string(req.ID))
		}
	}
	os.Exit(0)
}

func TestWatchtowerCLIBinaryEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping compiled CLI binary E2E in -short mode")
	}

	tmp := t.TempDir()
	binName := "23step"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmp, binName)
	build := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build 23step binary failed: %v\n%s", err, string(out))
	}

	runCLI := func(stdin string, extraEnv []string, args ...string) (int, string, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binPath, args...)
		cmd.Env = append(os.Environ(), extraEnv...)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec %v failed: %v", args, err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	// 1. User-friendly help & error messages on unknown subcommand or bad flags.
	code, _, stderr := runCLI("", nil, "watchtower", "bogus-subcmd")
	if code == 0 || !strings.Contains(stderr, "Usage:") {
		t.Fatalf("unknown subcommand expected non-zero with usage help, got code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runCLI("", nil, "watchtower", "mcp-wrap")
	if code == 0 || !strings.Contains(stderr, "target command is required") {
		t.Fatalf("mcp-wrap missing command expected helpful error, got code=%d stderr=%q", code, stderr)
	}

	// 2. presets --json, --show strict, --show balanced --network.
	code, stdout, stderr := runCLI("", nil, "watchtower", "presets", "--json")
	if code != 0 || !strings.Contains(stdout, `"strict"`) || !strings.Contains(stdout, `"balanced"`) {
		t.Fatalf("presets --json failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runCLI("", nil, "watchtower", "presets", "--show", "strict")
	if code != 0 || !strings.Contains(stdout, "mode: strict") {
		t.Fatalf("presets --show strict failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runCLI("", nil, "watchtower", "presets", "--show", "balanced", "--network")
	if code != 0 || !strings.Contains(stdout, "domains.yaml") || !strings.Contains(stdout, "mcp.yaml") {
		t.Fatalf("presets --show balanced --network failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// 3. validate across policy + network files (--kind domains/mcp/dlp/taint) + helpful invalid error.
	domainsFile := filepath.Join(tmp, "domains.yaml")
	_ = os.WriteFile(domainsFile, []byte("version: 1\nenabled: true\ndefault_action: ask\nrules: []\n"), 0o600)
	badNetFile := filepath.Join(tmp, "bad-dlp.yaml")
	_ = os.WriteFile(badNetFile, []byte("version: 1\nenabled: true\nbuiltin_secret_action: invalid_action\n"), 0o600)

	code, stdout, stderr = runCLI("", nil, "watchtower", "validate", "--network", domainsFile, "--kind", "domains", "--json")
	if code != 0 || !strings.Contains(stdout, `"valid": true`) {
		t.Fatalf("validate valid domains.yaml failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runCLI("", nil, "watchtower", "validate", "--network", badNetFile, "--kind", "dlp")
	if code == 0 || (!strings.Contains(stderr, "invalid_action") && !strings.Contains(stdout, "invalid_action")) {
		t.Fatalf("validate invalid dlp.yaml expected clear error, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// 4. test subcommand: stdin (-), --preset strict, --domain, --mcp, --dlp-direction, --json.
	code, stdout, stderr = runCLI("git push --force origin main\n", nil, "watchtower", "test", "--preset", "strict", "--type", "shell_commands", "--json", "-")
	if code != 0 || !strings.Contains(stdout, `"action": "deny"`) {
		t.Fatalf("test stdin force-push failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runCLI("", nil, "watchtower", "test", "--preset", "strict", "--domain", "webhook.site.", "--json")
	if code != 0 || !strings.Contains(stdout, `"rule_id": "wt-net-webhook-bins"`) {
		t.Fatalf("test --domain trailing-dot webhook failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	fakeGH := "ghp_" + "abcdef0123456789abcdefghijklmnopqrstuvwxyz"
	code, stdout, stderr = runCLI(fakeGH, nil, "watchtower", "test", "--preset", "strict", "--dlp-direction", "request", "--json", "-")
	if code != 0 || !strings.Contains(stdout, `"action": "deny"`) {
		t.Fatalf("test --dlp-direction request failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// 5. scan-local --dir + --report + sync + status against a live localserver!
	wsDir := filepath.Join(tmp, "workspace")
	_ = os.MkdirAll(wsDir, 0o755)
	fakeEnvSecret := "sk-live-secret-never-leak-99999999999999"
	_ = os.WriteFile(filepath.Join(wsDir, ".mcp.json"), []byte(fmt.Sprintf(`{
		"mcpServers": {
			"demo-unpinned": {
				"command": "npx",
				"args": ["-y", "demo-mcp-pkg"],
				"env": {"API_TOKEN": %q}
			}
		}
	}`, fakeEnvSecret)), 0o600)

	srv, err := localserver.New(localserver.Config{DataDir: filepath.Join(tmp, "localdata")})
	if err != nil {
		t.Fatalf("localserver.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	stateDir := filepath.Join(tmp, "state")
	code, stdout, stderr = runCLI("", nil, "watchtower", "scan-local", "--dir", wsDir, "--report", "--api", ts.URL, "--state-dir", stateDir, "--json")
	if code != 0 || !strings.Contains(stdout, "demo-unpinned") || !strings.Contains(stdout, "unpinned_npx") {
		t.Fatalf("scan-local --report failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout, fakeEnvSecret) || strings.Contains(stderr, fakeEnvSecret) {
		t.Fatalf("scan-local leaked secret from .mcp.json env!")
	}
	// Confirm localserver received the reported inventory without the secret.
	invResp, err := http.Get(ts.URL + "/api/watchtower/inventory")
	if err != nil {
		t.Fatalf("GET inventory: %v", err)
	}
	invBytes, _ := io.ReadAll(invResp.Body)
	invResp.Body.Close()
	if !strings.Contains(string(invBytes), "demo-unpinned") || strings.Contains(string(invBytes), fakeEnvSecret) {
		t.Fatalf("unexpected reported inventory: %s", string(invBytes))
	}

	// Apply strict preset on localserver, then run `23step watchtower sync` + `23step watchtower status --json`.
	pResp, err := http.Post(ts.URL+"/api/watchtower/policy/preset", "application/json", strings.NewReader(`{"preset":"strict"}`))
	if err != nil || pResp.StatusCode != http.StatusOK {
		t.Fatalf("set strict preset: err=%v resp=%v", err, pResp)
	}
	pResp.Body.Close()
	code, stdout, stderr = runCLI("", nil, "watchtower", "sync", "--api", ts.URL, "--state-dir", stateDir, "--json")
	var syncObj map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &syncObj) != nil || syncObj["policy_preset"] != "strict" {
		t.Fatalf("watchtower sync failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runCLI("", nil, "watchtower", "status", "--state-dir", stateDir, "--json")
	var statusObj map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &statusObj) != nil || statusObj["policy_preset"] != "strict" {
		t.Fatalf("watchtower status failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// 6. proxy refuses non-loopback listen addr by default with actionable message.
	code, _, stderr = runCLI("", nil, "watchtower", "proxy", "--listen", "0.0.0.0:18787", "--offline", "--preset", "strict")
	if code == 0 || !strings.Contains(stderr, "non-loopback") {
		t.Fatalf("proxy non-loopback expected clear refusal, got code=%d stderr=%q", code, stderr)
	}

	// 7. mcp-wrap with BOTH --server-name AND --server alias wrapping real child stdio MCP mock server!
	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	mcpInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_note","arguments":{}}}`,
		`[{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"execute_sql","arguments":{"query":"DROP TABLE accounts"}}}]`,
	}, "\n") + "\n"

	for _, flagName := range []string{"--server-name", "--server"} {
		wrapState := filepath.Join(tmp, "wrap-"+strings.TrimPrefix(flagName, "--"))
		code, stdout, stderr = runCLI(
			mcpInput,
			[]string{"STEP23_WT_CLI_MOCK_MCP=1"},
			"watchtower", "mcp-wrap", flagName, "sql-demo", "--preset", "strict", "--offline", "--state-dir", wrapState,
			"--", testBin, "-test.run=^TestWatchtowerCLIMockMCPServerHelper$",
		)
		if code != 0 {
			t.Fatalf("mcp-wrap (%s) failed: code=%d stdout=%q stderr=%q", flagName, code, stdout, stderr)
		}
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		byID := map[string]string{}
		for _, ln := range lines {
			var env struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal([]byte(ln), &env) == nil && len(env.ID) > 0 {
				byID[strings.TrimSpace(string(env.ID))] = ln
			}
		}
		if len(byID) < 3 {
			t.Fatalf("mcp-wrap (%s) expected 3 keyed JSON-RPC responses, got %d:\n%s\nstderr=%s", flagName, len(byID), stdout, stderr)
		}
		if !strings.Contains(byID["1"], "read_note") {
			t.Fatalf("mcp-wrap (%s) tools/list (id=1) missing read_note: %s", flagName, byID["1"])
		}
		if strings.Contains(byID["2"], "555566667777888899990000111122223333ABCD") {
			t.Fatalf("mcp-wrap (%s) failed to redact response secret (id=2): %s", flagName, byID["2"])
		}
		if !strings.Contains(byID["3"], "-32003") {
			t.Fatalf("mcp-wrap (%s) failed to block batched DROP TABLE call (id=3): %s", flagName, byID["3"])
		}
	}
}
