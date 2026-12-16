package hooksinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallHooksAndMCPAskIn23stepOptIn(t *testing.T) {
	home := t.TempDir()
	prefsPath := filepath.Join(home, ".config", "23step", "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsPath)

	// 1. Default MCP install must NOT append ?ask=1 or allow ask_user_in_23step in Claude settings.
	if _, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"claude", "antigravity"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "http://127.0.0.1:8787/mcp",
	}); err != nil {
		t.Fatalf("InstallMCP default: %v", err)
	}
	claudeJSON, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatalf("read .claude.json: %v", err)
	}
	if strings.Contains(string(claudeJSON), "ask=1") {
		t.Fatalf("default MCP install unexpectedly added ask=1: %s", claudeJSON)
	}
	claudeSettings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read .claude/settings.json: %v", err)
	}
	if strings.Contains(string(claudeSettings), "ask_user_in_23step") {
		t.Fatalf("default MCP install unexpectedly allowed ask_user_in_23step: %s", claudeSettings)
	}

	// 2. Opting into --ask-in-23step (HTTP) appends ?ask=1, allows mcp__23step-local__ask_user_in_23step, and persists preferences.json.
	if _, err := InstallMCP(MCPInstallOptions{
		Agents:          []string{"claude", "antigravity"},
		Global:          true,
		RootDir:         home,
		HomeDir:         home,
		MCPURL:          "http://127.0.0.1:8787/mcp",
		AskIn23stepMode: "on",
	}); err != nil {
		t.Fatalf("InstallMCP opt-in HTTP: %v", err)
	}
	claudeJSON, _ = os.ReadFile(filepath.Join(home, ".claude.json"))
	if !strings.Contains(string(claudeJSON), "http://127.0.0.1:8787/mcp?ask=1") {
		t.Fatalf("expected ?ask=1 in .claude.json, got: %s", claudeJSON)
	}
	claudeSettings, _ = os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if !strings.Contains(string(claudeSettings), "mcp__23step-local__ask_user_in_23step") {
		t.Fatalf("expected ask_user_in_23step allow rule in .claude/settings.json, got: %s", claudeSettings)
	}
	rawPrefs, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatalf("read preferences.json: %v", err)
	}
	var prefs map[string]any
	if err := json.Unmarshal(rawPrefs, &prefs); err != nil || prefs["askIn23step"] != true {
		t.Fatalf("preferences.json = %s, want askIn23step=true", rawPrefs)
	}

	// 3. Stdio mode with --ask-in-23step passes --ask-in-23step to mcp-proxy args.
	if _, err := InstallMCP(MCPInstallOptions{
		Agents:          []string{"antigravity"},
		Global:          true,
		RootDir:         home,
		HomeDir:         home,
		MCPURL:          "https://mcp.23step.com/mcp",
		Stdio:           true,
		AskIn23stepMode: "on",
	}); err != nil {
		t.Fatalf("InstallMCP opt-in stdio: %v", err)
	}
	agyCfg, err := os.ReadFile(filepath.Join(home, ".gemini", "config", "mcp_config.json"))
	if err != nil {
		t.Fatalf("read mcp_config.json: %v", err)
	}
	if !strings.Contains(string(agyCfg), "--ask-in-23step") {
		t.Fatalf("expected --ask-in-23step in stdio mcp_config.json, got: %s", agyCfg)
	}

	// 4. Hooks install passes --ask-in-23step into hook commands only when opted in, and removes it with --no-ask-in-23step.
	if _, err := Install(InstallOptions{
		Agents:          []string{"claude"},
		Global:          true,
		RootDir:         home,
		HomeDir:         home,
		AskIn23stepMode: "on",
	}); err != nil {
		t.Fatalf("Install hooks opt-in: %v", err)
	}
	claudeSettings, _ = os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if !strings.Contains(string(claudeSettings), "--ask-in-23step") {
		t.Fatalf("expected --ask-in-23step in Claude hooks config, got: %s", claudeSettings)
	}

	if _, err := Install(InstallOptions{
		Agents:          []string{"claude"},
		Global:          true,
		RootDir:         home,
		HomeDir:         home,
		AskIn23stepMode: "off",
	}); err != nil {
		t.Fatalf("Install hooks opt-out: %v", err)
	}
	claudeSettings, _ = os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if strings.Contains(string(claudeSettings), "--ask-in-23step") {
		t.Fatalf("expected --ask-in-23step removed after opt-out, got: %s", claudeSettings)
	}
	rawPrefs, _ = os.ReadFile(prefsPath)
	_ = json.Unmarshal(rawPrefs, &prefs)
	if prefs["askIn23step"] != false {
		t.Fatalf("expected askIn23step=false after opt-out, got: %s", rawPrefs)
	}
}

func TestRefreshInstalledGlobalScriptsUpdatesStaleFilesOnly(t *testing.T) {
	home := t.TempDir()

	// 1. No-op when global hooks were never installed.
	updated, err := RefreshInstalledGlobalScripts(home)
	if err != nil {
		t.Fatalf("RefreshInstalledGlobalScripts empty home: %v", err)
	}
	if len(updated) != 0 {
		t.Fatalf("expected no updates when hooks not installed, got %v", updated)
	}

	// 2. Seed stale global hook scripts + untouched agent config.
	agentsHooksDir := filepath.Join(home, ".agents", "hooks")
	if err := os.MkdirAll(filepath.Join(agentsHooksDir, "step23", "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsHooksDir, "step23_otel.py"), []byte("# stale entry\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsHooksDir, "step23", "core", "prefs.py"), []byte("# stale prefs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const sentinelCfg = `{"custom":"preserve-me"}`
	if err := os.WriteFile(cfgPath, []byte(sentinelCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	updated, err = RefreshInstalledGlobalScripts(home)
	if err != nil {
		t.Fatalf("RefreshInstalledGlobalScripts stale: %v", err)
	}
	if len(updated) == 0 {
		t.Fatalf("expected stale global hook scripts to be refreshed")
	}
	refreshedPrefs, err := os.ReadFile(filepath.Join(agentsHooksDir, "step23", "core", "prefs.py"))
	if err != nil {
		t.Fatalf("read refreshed prefs.py: %v", err)
	}
	if !strings.Contains(string(refreshedPrefs), "fallback_to_harness") {
		t.Fatalf("expected refreshed prefs.py to contain fallback_to_harness instructions")
	}
	gotCfg, _ := os.ReadFile(cfgPath)
	if string(gotCfg) != sentinelCfg {
		t.Fatalf("RefreshInstalledGlobalScripts must not alter agent configs: got %q", gotCfg)
	}

	// 3. Second call is an idempotent no-op.
	updated2, err := RefreshInstalledGlobalScripts(home)
	if err != nil {
		t.Fatalf("RefreshInstalledGlobalScripts second pass: %v", err)
	}
	if len(updated2) != 0 {
		t.Fatalf("expected second refresh to be no-op, got %v", updated2)
	}
}
