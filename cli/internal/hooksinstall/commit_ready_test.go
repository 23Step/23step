package hooksinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallHooksCommitReadyOptIn(t *testing.T) {
	home := t.TempDir()
	prefsPath := filepath.Join(home, ".config", "23step", "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsPath)

	// 1. Default install omits --commit-ready.
	if _, err := Install(InstallOptions{
		Agents:  []string{"claude"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
	}); err != nil {
		t.Fatalf("Install default: %v", err)
	}
	claudeSettings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read .claude/settings.json: %v", err)
	}
	if strings.Contains(string(claudeSettings), "--commit-ready") {
		t.Fatalf("default hooks install unexpectedly added --commit-ready: %s", claudeSettings)
	}

	// 2. Opting in passes --commit-ready and writes commitReady=true to preferences.json.
	if _, err := Install(InstallOptions{
		Agents:          []string{"claude"},
		Global:          true,
		RootDir:         home,
		HomeDir:         home,
		CommitReadyMode: "on",
	}); err != nil {
		t.Fatalf("Install opt-in: %v", err)
	}
	claudeSettings, _ = os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if !strings.Contains(string(claudeSettings), "--commit-ready") {
		t.Fatalf("expected --commit-ready in Claude hooks config, got: %s", claudeSettings)
	}
	rawPrefs, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatalf("read preferences.json: %v", err)
	}
	var prefs map[string]any
	if err := json.Unmarshal(rawPrefs, &prefs); err != nil || prefs["commitReady"] != true {
		t.Fatalf("preferences.json = %s, want commitReady=true", rawPrefs)
	}

	// 3. Opting out removes --commit-ready and persists commitReady=false.
	if _, err := Install(InstallOptions{
		Agents:          []string{"claude"},
		Global:          true,
		RootDir:         home,
		HomeDir:         home,
		CommitReadyMode: "off",
	}); err != nil {
		t.Fatalf("Install opt-out: %v", err)
	}
	claudeSettings, _ = os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if strings.Contains(string(claudeSettings), "--commit-ready") {
		t.Fatalf("expected --commit-ready removed after opt-out, got: %s", claudeSettings)
	}
	rawPrefs, _ = os.ReadFile(prefsPath)
	_ = json.Unmarshal(rawPrefs, &prefs)
	if prefs["commitReady"] != false {
		t.Fatalf("expected commitReady=false after opt-out, got: %s", rawPrefs)
	}
}
