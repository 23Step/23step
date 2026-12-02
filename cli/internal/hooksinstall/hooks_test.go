package hooksinstall

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedHookScriptsMatchRepoSources(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		name     string
		embedded []byte
		srcPath  string
	}{
		{"step23_otel.py", Step23OtelPy, filepath.Join(repoRoot, ".agents", "hooks", "step23_otel.py")},
		{"cursor_step23_otel.py", CursorStep23OtelPy, filepath.Join(repoRoot, ".cursor", "hooks", "step23_otel.py")},
		{"23step-grokbot-turn", GrokbotTurnScript, filepath.Join(repoRoot, "integrations", "grokbot", "23step-grokbot-turn")},
	}
	for _, tc := range checks {
		want, err := os.ReadFile(tc.srcPath)
		if err != nil {
			t.Fatalf("read %s: %v", tc.srcPath, err)
		}
		if !bytes.Equal(tc.embedded, want) {
			t.Fatalf("embedded %s drifted from %s; run `make sync-hooks` to sync cli/internal/hooksinstall/embedded/", tc.name, tc.srcPath)
		}
	}
}

func TestInstallMergeStatusAndUninstallAllAgents(t *testing.T) {
	repo := t.TempDir()
	home := t.TempDir()

	// Seed an existing user hook in .claude/settings.json that must survive install AND uninstall.
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{"permissions":{"allow":["Bash(ls)"]},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo user-hook"}]}]}}`
	if err := os.WriteFile(filepath.Join(repo, ".claude", "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Install(InstallOptions{
		Agents:       []string{"all"},
		Global:       false,
		RootDir:      repo,
		HomeDir:      home,
		APIEndpoint:  "https://dev.23step.com",
		StepLinkMode: "on",
	})
	if err != nil {
		t.Fatalf("Install repo all: %v", err)
	}
	if len(res.Agents) != len(AllAgents) {
		t.Fatalf("expected %d agents, got %v", len(AllAgents), res.Agents)
	}
	// Idempotent re-run keeps exactly 2 Stop hooks (user + 1 23step).
	if _, err := Install(InstallOptions{Agents: []string{"all"}, RootDir: repo, HomeDir: home}); err != nil {
		t.Fatalf("second Install: %v", err)
	}

	claudeRaw, err := os.ReadFile(filepath.Join(repo, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var claudeDoc struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if err := json.Unmarshal(claudeRaw, &claudeDoc); err != nil {
		t.Fatal(err)
	}
	if len(claudeDoc.Hooks["Stop"]) != 2 {
		t.Fatalf("expected 2 Stop hooks (user + 23step), got %d:\n%s", len(claudeDoc.Hooks["Stop"]), claudeRaw)
	}
	if !strings.Contains(string(claudeRaw), "echo user-hook") {
		t.Fatalf("user hook lost:\n%s", claudeRaw)
	}

	st := Status(repo, repo, home, false, "", "")
	for _, a := range st.Agents {
		if !a.Configured {
			t.Fatalf("expected agent %s configured after Install all", a.Agent)
		}
	}

	// Uninstall all removes 23step entries and preserves the user hook.
	if _, err := Uninstall(InstallOptions{Agents: []string{"all"}, RootDir: repo, HomeDir: home}); err != nil {
		t.Fatalf("Uninstall all: %v", err)
	}
	afterRaw, err := os.ReadFile(filepath.Join(repo, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterRaw), "echo user-hook") || strings.Contains(string(afterRaw), "step23_otel.py") {
		t.Fatalf("unexpected claude settings after uninstall:\n%s", afterRaw)
	}
}

func TestInstallGlobalPreferencesAndGrokbot(t *testing.T) {
	home := t.TempDir()
	res, err := Install(InstallOptions{
		Agents:       []string{"claude", "grokbot"},
		Global:       true,
		RootDir:      home,
		HomeDir:      home,
		APIEndpoint:  "https://dev.23step.com",
		ProgressMode: "on",
		StepLinkMode: "off",
	})
	if err != nil {
		t.Fatalf("Install global: %v", err)
	}
	if len(res.WrittenFiles) < 4 {
		t.Fatalf("expected hook + grokbot files, got %v", res.WrittenFiles)
	}
	prefsRaw, err := os.ReadFile(filepath.Join(home, ".config", "23step", "preferences.json"))
	if err != nil {
		t.Fatalf("expected preferences.json: %v", err)
	}
	var prefs map[string]any
	if err := json.Unmarshal(prefsRaw, &prefs); err != nil {
		t.Fatal(err)
	}
	if prefs["showProgressBar"] != true || prefs["postStepLink"] != false || prefs["apiEndpoint"] != "https://dev.23step.com" {
		t.Fatalf("unexpected preferences: %v", prefs)
	}
	wrapRaw, err := os.ReadFile(filepath.Join(home, ".local", "bin", "23step-grokbot-turn"))
	if err != nil || !strings.Contains(string(wrapRaw), "https://dev.23step.com") {
		t.Fatalf("expected grokbot wrapper pointing to dev: err=%v body=%s", err, wrapRaw)
	}
}

func TestInstallOpenRouterSDKWritesOnlyEmbeddedHook(t *testing.T) {
	repo := t.TempDir()
	home := t.TempDir()

	res, err := Install(InstallOptions{
		Agents:  []string{"openrouter-sdk"},
		RootDir: repo,
		HomeDir: home,
	})
	if err != nil {
		t.Fatalf("Install openrouter-sdk: %v", err)
	}
	if len(res.Agents) != 1 || res.Agents[0] != "openrouter-sdk" {
		t.Fatalf("unexpected agents: %v", res.Agents)
	}
	hookPath := filepath.Join(repo, ".agents", "hooks", "step23_otel.py")
	got, err := os.ReadFile(hookPath)
	if err != nil || !bytes.Equal(got, Step23OtelPy) {
		t.Fatalf("expected embedded step23_otel.py at %s (err=%v)", hookPath, err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".clinerules")); !os.IsNotExist(err) {
		t.Fatalf("openrouter-sdk should not create .clinerules")
	}
}

func TestPauseResumeAnd23stepignoreSuppressHooks(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	sub := filepath.Join(repo, "services", "billing")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	if sup, _, _ := CheckSuppression(sub, home); sup {
		t.Fatal("expected unsuppressed initially")
	}

	// 1. Global pause
	if _, err := Pause(true, repo, home, "working on prod secrets"); err != nil {
		t.Fatal(err)
	}
	if sup, reason, _ := CheckSuppression(sub, home); !sup || !strings.Contains(reason, "prod secrets") {
		t.Fatalf("expected global pause suppression, got sup=%v reason=%q", sup, reason)
	}
	if _, removed, err := Resume(true, repo, home); err != nil || !removed {
		t.Fatalf("Resume global: removed=%v err=%v", removed, err)
	}
	if sup, _, _ := CheckSuppression(sub, home); sup {
		t.Fatal("expected unsuppressed after global resume")
	}

	// 2. Repo .23stepignore propagates to nested subdirectories
	if _, err := Pause(false, repo, home, "sensitive repo"); err != nil {
		t.Fatal(err)
	}
	if sup, reason, _ := CheckSuppression(sub, home); !sup || !strings.Contains(reason, ".23stepignore") {
		t.Fatalf("expected .23stepignore suppression in subdir, got sup=%v reason=%q", sup, reason)
	}

	// 3. Verify the real embedded Python hook respects .23stepignore and exits cleanly with {}
	if _, err := exec.LookPath("python3"); err == nil {
		hookPath := filepath.Join(home, ".agents", "hooks", "step23_otel.py")
		if err := writeFileAtomic(hookPath, Step23OtelPy, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("python3", hookPath, "--claude")
		cmd.Dir = sub
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=" + os.Getenv("PATH"),
			"STEP23_OTEL_KEY=st_fake_should_never_be_sent",
			"STEP23_OTEL_ENDPOINT=http://127.0.0.1:1", // unreachable — proves zero egress when ignored!
		}
		cmd.Stdin = strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"test-ignore","cwd":"` + sub + `"}`)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook under .23stepignore failed: %v\n%s", err, out)
		}
		if strings.TrimSpace(string(out)) != "{}" {
			t.Fatalf("expected {} from suppressed hook, got %q", out)
		}
	}

	if _, removed, err := Resume(false, repo, home); err != nil || !removed {
		t.Fatalf("Resume repo: removed=%v err=%v", removed, err)
	}
	if sup, _, _ := CheckSuppression(sub, home); sup {
		t.Fatal("expected unsuppressed after removing .23stepignore")
	}
}
