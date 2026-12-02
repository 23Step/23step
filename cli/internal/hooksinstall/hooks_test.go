package hooksinstall

import (
	"bytes"
	"encoding/json"
	"io/fs"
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

	// Verify the entire modular .agents/hooks/step23/ package matches Step23PkgFS with zero drift.
	srcPkgRoot := filepath.Join(repoRoot, ".agents", "hooks", "step23")
	srcFiles := map[string][]byte{}
	err = filepath.WalkDir(srcPkgRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "__pycache__" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || !strings.HasSuffix(d.Name(), ".py") {
			return nil
		}
		rel, err := filepath.Rel(srcPkgRoot, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		srcFiles[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", srcPkgRoot, err)
	}
	if len(srcFiles) == 0 {
		t.Fatalf("no Python modules found under %s", srcPkgRoot)
	}

	embeddedFiles := map[string][]byte{}
	const embedPrefix = "embedded/step23"
	err = fs.WalkDir(Step23PkgFS, embedPrefix, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, embedPrefix+"/")
		if !strings.HasSuffix(rel, ".py") {
			t.Fatalf("unexpected non-.py file in embedded/step23: %s", rel)
		}
		data, err := Step23PkgFS.ReadFile(p)
		if err != nil {
			return err
		}
		embeddedFiles[rel] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded/step23: %v", err)
	}

	for rel, want := range srcFiles {
		got, ok := embeddedFiles[rel]
		if !ok {
			t.Fatalf("embedded/step23 missing %s; run `make sync-hooks`", rel)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("embedded/step23/%s drifted from repo source; run `make sync-hooks`", rel)
		}
	}
	for rel := range embeddedFiles {
		if _, ok := srcFiles[rel]; !ok {
			t.Fatalf("stale embedded/step23/%s not present in repo source; run `make sync-hooks`", rel)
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
	if _, err := os.Stat(filepath.Join(home, ".local", "share", "23step", "hooks", "step23", "__init__.py")); err != nil {
		t.Fatalf("expected grokbot modular step23 package: %v", err)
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
	if _, err := os.Stat(filepath.Join(repo, ".agents", "hooks", "step23", "__init__.py")); err != nil {
		t.Fatalf("expected modular step23 package alongside step23_otel.py: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".clinerules")); !os.IsNotExist(err) {
		t.Fatalf("openrouter-sdk should not create .clinerules")
	}
}

func TestInstallWritesModularPackageAndPrunesStaleFiles(t *testing.T) {
	repo := t.TempDir()
	home := t.TempDir()

	if _, err := Install(InstallOptions{
		Agents:  []string{"claude", "cursor", "gemini"},
		RootDir: repo,
		HomeDir: home,
	}); err != nil {
		t.Fatalf("initial Install: %v", err)
	}

	// Verify per-harness directories and core/cli packages were written.
	for _, rel := range []string{
		"__init__.py",
		"core/__init__.py",
		"cli/__init__.py",
		"harnesses/gemini/__init__.py",
		"harnesses/claude/__init__.py",
		"harnesses/codex/__init__.py",
		"harnesses/cursor/__init__.py",
		"harnesses/cline/__init__.py",
	} {
		p := filepath.Join(repo, ".agents", "hooks", "step23", filepath.FromSlash(rel))
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected installed module %s: %v", p, err)
		}
	}

	// Plant stale files and directories; reinstalling must prune them cleanly.
	staleFile := filepath.Join(repo, ".agents", "hooks", "step23", "core", "stale_old.py")
	staleDir := filepath.Join(repo, ".agents", "hooks", "step23", "obsolete_harness")
	staleNested := filepath.Join(staleDir, "legacy.py")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleFile, []byte("# stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleNested, []byte("# stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Install(InstallOptions{
		Agents:  []string{"claude"},
		RootDir: repo,
		HomeDir: home,
	}); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale file %s to be pruned", staleFile)
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected empty stale dir %s to be pruned", staleDir)
	}

	// Execute both installed shims when python3 is available and verify zero __pycache__.
	if _, err := exec.LookPath("python3"); err == nil {
		env := []string{
			"HOME=" + home,
			"USERPROFILE=" + home,
			"PATH=" + os.Getenv("PATH"),
			"STEP23_OTEL_KEY=",
		}
		for _, k := range []string{"SYSTEMROOT", "COMSPEC", "TEMP", "TMP", "PATHEXT"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
		claudePayload, err := json.Marshal(map[string]any{
			"hook_event_name": "PreToolUse",
			"session_id":      "s1",
			"cwd":             repo,
		})
		if err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			script string
			args   []string
			stdin  string
			want   string
		}{
			{
				script: filepath.Join(repo, ".agents", "hooks", "step23_otel.py"),
				args:   []string{"--claude"},
				stdin:  string(claudePayload),
				want:   "{}",
			},
			{
				script: filepath.Join(repo, ".agents", "hooks", "step23_otel.py"),
				args:   nil,
				stdin:  `{"hookEventName":"PreToolUse","conversationId":"c1"}`,
				want:   `{"decision": "allow"}`,
			},
			{
				script: filepath.Join(repo, ".agents", "hooks", "step23_otel.py"),
				args:   nil,
				stdin:  `{"hookEventName":"PreInvocation","conversationId":"c1"}`,
				want:   `{}`,
			},
			{
				script: filepath.Join(repo, ".cursor", "hooks", "step23_otel.py"),
				args:   nil,
				stdin:  `{"hook_event_name":"beforeShellExecution","conversation_id":"cur1"}`,
				want:   "",
			},
		}
		for _, tc := range cases {
			cmd := exec.Command("python3", append([]string{tc.script}, tc.args...)...)
			cmd.Dir = repo
			cmd.Env = env
			cmd.Stdin = strings.NewReader(tc.stdin)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("exec %s %v failed: %v\n%s", tc.script, tc.args, err, out)
			}
			if strings.TrimSpace(string(out)) != tc.want {
				t.Fatalf("exec %s %v = %q, want %q", tc.script, tc.args, strings.TrimSpace(string(out)), tc.want)
			}
		}

		// Ensure sys.dont_write_bytecode prevented __pycache__ creation in the repo.
		_ = filepath.WalkDir(filepath.Join(repo, ".agents", "hooks"), func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr == nil && d.IsDir() && d.Name() == "__pycache__" {
				t.Fatalf("unexpected __pycache__ created at %s", p)
			}
			return nil
		})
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
		hooksDir := filepath.Join(home, ".agents", "hooks")
		if _, err := writeStep23Package(hooksDir, 0o755); err != nil {
			t.Fatal(err)
		}
		hookPath := filepath.Join(hooksDir, "step23_otel.py")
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
