package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/internal/authstore"
	"github.com/23Step/23step/cli/internal/localserver"
)

func TestAuthStoreResolvesKeylessLocalServer(t *testing.T) {
	srv, err := localserver.New(localserver.Config{DataDir: filepath.Join(t.TempDir(), "local"), Version: "test"})
	if err != nil {
		t.Fatalf("localserver.New: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	t.Setenv("HOME", t.TempDir())
	t.Setenv("STEP23_TOKEN", "")
	t.Setenv("STEP23_OTEL_KEY", "")
	t.Setenv("STEP23_OTEL_KEY_FILE", "")
	t.Setenv("STEP23_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials.json"))

	resolved, err := authstore.Resolve("", ts.URL)
	if err != nil {
		t.Fatalf("authstore.Resolve local server: %v", err)
	}
	if resolved.Kind != "local" {
		t.Fatalf("resolved.Kind = %q, want local", resolved.Kind)
	}
	if tok, err := resolved.Source.Token(context.Background()); err != nil || tok != "" {
		t.Fatalf("resolved.Source.Token() = (%q, %v), want (\"\", nil) for keyless local server", tok, err)
	}

	// Non-local health endpoint (without mode:"local") must still require auth.
	cloudTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer cloudTS.Close()
	if _, err := authstore.Resolve("", cloudTS.URL); err == nil {
		t.Fatalf("expected ErrNotAuthenticated for non-local health endpoint")
	}
}

func TestHooksInstallLocalServerFlag(t *testing.T) {
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	code := hooksInstallCmd([]string{"--repo", "--local-server", "--dir", repoDir, "claude"}, false)
	if code != 0 {
		t.Fatalf("hooksInstallCmd exited %d, want 0", code)
	}
	raw, err := os.ReadFile(filepath.Join(repoDir, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read .claude/settings.json: %v", err)
	}
	if !strings.Contains(string(raw), "http://127.0.0.1:8787") {
		t.Fatalf("expected local server URL in .claude/settings.json, got:\n%s", raw)
	}
}

func TestMCPInstallAndStatusAntigravityHeadlessPermission(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	code := mcpCmd([]string{"install", "--global", "--local", "--dir", homeDir, "antigravity"})
	if code != 0 {
		t.Fatalf("mcp install exited %d, want 0", code)
	}
	settingsPath := filepath.Join(homeDir, ".gemini", "antigravity-cli", "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read %s: %v", settingsPath, err)
	}
	if !strings.Contains(string(raw), `"mcp(23step-local/*)"`) {
		t.Fatalf("expected mcp(23step-local/*) allow rule in %s, got:\n%s", settingsPath, raw)
	}
	if code := mcpCmd([]string{"status", "--global", "--local", "--dir", homeDir}); code != 0 {
		t.Fatalf("mcp status exited %d, want 0", code)
	}
	if code := mcpCmd([]string{"uninstall", "--global", "--local", "--dir", homeDir, "antigravity"}); code != 0 {
		t.Fatalf("mcp uninstall exited %d, want 0", code)
	}
	after, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read %s after uninstall: %v", settingsPath, err)
	}
	if strings.Contains(string(after), `"mcp(23step-local/*)"`) {
		t.Fatalf("expected mcp(23step-local/*) removed after uninstall, got:\n%s", after)
	}
}

func TestMCPInstallAndStatusClaudeHeadlessPermission(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	code := mcpCmd([]string{"install", "--global", "--local", "--dir", homeDir, "claude"})
	if code != 0 {
		t.Fatalf("mcp install exited %d, want 0", code)
	}
	settingsPath := filepath.Join(homeDir, ".claude", "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read %s: %v", settingsPath, err)
	}
	for _, want := range []string{
		`"mcp__23step-local__get_run_summary"`,
		`"mcp__23step-local__inspect_step"`,
		`"mcp__23step-local__search_run_logs"`,
		`"mcp__23step-local__get_step_image"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("expected %s in %s, got:\n%s", want, settingsPath, raw)
		}
	}
	if strings.Contains(string(raw), "annotate_run") {
		t.Fatalf("write tool annotate_run must not be auto-allowed:\n%s", raw)
	}
	if code := mcpCmd([]string{"status", "--global", "--local", "--dir", homeDir}); code != 0 {
		t.Fatalf("mcp status exited %d, want 0", code)
	}
	if code := mcpCmd([]string{"uninstall", "--global", "--local", "--dir", homeDir, "claude"}); code != 0 {
		t.Fatalf("mcp uninstall exited %d, want 0", code)
	}
	after, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read %s after uninstall: %v", settingsPath, err)
	}
	if strings.Contains(string(after), "mcp__23step-local__") {
		t.Fatalf("expected mcp__23step-local__* rules removed after uninstall, got:\n%s", after)
	}
}

func TestParseRetentionDuration(t *testing.T) {
	d, err := parseRetentionDuration("14d")
	if err != nil || d.Hours() != 14*24 {
		t.Fatalf("14d -> (%v, %v)", d, err)
	}
	d2, err := parseRetentionDuration("48h")
	if err != nil || d2.Hours() != 48 {
		t.Fatalf("48h -> (%v, %v)", d2, err)
	}
	if _, err := parseRetentionDuration("-5d"); err == nil {
		t.Fatalf("expected error on negative duration")
	}
}
