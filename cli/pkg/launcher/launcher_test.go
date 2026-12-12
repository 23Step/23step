package launcher

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestStartDetachedSuccessAndFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	home := t.TempDir()
	ws := filepath.Join(home, "repo")
	logDir := filepath.Join(home, "logs")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	cliBrain := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-cli-99")
	if err := os.MkdirAll(cliBrain, 0o755); err != nil {
		t.Fatal(err)
	}
	appBrain := filepath.Join(home, ".gemini", "antigravity", "brain", "conv-app-77")
	if err := os.MkdirAll(appBrain, 0o755); err != nil {
		t.Fatal(err)
	}

	mockBin := filepath.Join(home, "mock-agy")
	script := "#!/bin/sh\necho \"PWD=$(pwd)\"\necho \"APP_DATA=$ANTIGRAVITY_APP_DATA_DIR\"\nfor a in \"$@\"; do echo \"ARG=$a\"; done\nexit 0\n"
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(home, ".gemini", "antigravity"))

	var mu sync.Mutex
	var statuses []contract.UpdateSessionLaunchStatusRequest
	record := func(u contract.UpdateSessionLaunchStatusRequest) {
		mu.Lock()
		defer mu.Unlock()
		statuses = append(statuses, u)
	}

	job := contract.SessionLaunchJob{
		ID:                   "launch_test_001",
		Harness:              "antigravity-cli",
		Workspace:            ws,
		Model:                "gemini-3-pro",
		PermissionMode:       contract.LaunchPermAutoEdit,
		Mode:                 contract.LaunchModeResume,
		ResumeConversationID: "conv-cli-99",
		EffectivePrompt:      "Finish the task",
	}

	h, err := StartDetached(job, Options{
		HomeDir: home,
		LogDir:  logDir,
		LookPath: func(file string) (string, error) {
			if file != "agy" {
				t.Errorf("expected binary agy, got %q", file)
			}
			return mockBin, nil
		},
		OnStatus: record,
	})
	if err != nil {
		t.Fatalf("StartDetached failed: %v", err)
	}
	select {
	case <-h.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for mock CLI")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(statuses) != 2 || statuses[0].Status != contract.LaunchStatusRunning || statuses[1].Status != contract.LaunchStatusCompleted {
		t.Fatalf("unexpected statuses: %+v", statuses)
	}
	if statuses[0].PID <= 0 {
		t.Fatalf("expected positive PID, got %d", statuses[0].PID)
	}
	tail := statuses[1].OutputTail
	for _, want := range []string{"ARG=--mode", "ARG=accept-edits", "ARG=--conversation", "ARG=conv-cli-99", "ARG=-p", "ARG=Finish the task", "APP_DATA=\n"} {
		if !strings.Contains(tail+"\n", want) {
			t.Errorf("log tail missing %q:\n%s", want, tail)
		}
	}
	st, err := os.Stat(h.LogPath)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("log file mode = %o, want 0600", st.Mode().Perm())
	}

	// Reject resuming an Antigravity App UI conversation via agy.
	badResume := job
	badResume.ID = "launch_test_002"
	badResume.ResumeConversationID = "conv-app-77"
	if _, err := StartDetached(badResume, Options{
		HomeDir:  home,
		LogDir:   logDir,
		LookPath: func(string) (string, error) { return mockBin, nil },
	}); err == nil || !strings.Contains(err.Error(), "Antigravity App") {
		t.Fatalf("expected Antigravity App store rejection, got %v", err)
	}

	// Reject full-auto without AllowFullAuto.
	fullAuto := job
	fullAuto.ID = "launch_test_003"
	fullAuto.PermissionMode = contract.LaunchPermFullAuto
	if _, err := StartDetached(fullAuto, Options{
		HomeDir:       home,
		LogDir:        logDir,
		AllowFullAuto: false,
		LookPath:      func(string) (string, error) { return mockBin, nil },
	}); err == nil || !strings.Contains(err.Error(), "--allow-full-auto") {
		t.Fatalf("expected full-auto opt-in error, got %v", err)
	}

	// Non-existent workspace rejected.
	badWS := job
	badWS.ID = "launch_test_004"
	badWS.Workspace = filepath.Join(home, "does-not-exist")
	if _, err := StartDetached(badWS, Options{
		HomeDir:  home,
		LogDir:   logDir,
		LookPath: func(string) (string, error) { return mockBin, nil },
	}); err == nil {
		t.Fatalf("expected missing workspace error")
	}

	// antigravity-app new session launches agy cleanly; resume mode rejected.
	appNew := contract.SessionLaunchJob{
		ID:              "launch_test_005",
		Harness:         "antigravity-app",
		Workspace:       ws,
		PermissionMode:  contract.LaunchPermDefault,
		Mode:            contract.LaunchModeNew,
		EffectivePrompt: "Hello from app launch",
	}
	appHandle, err := StartDetached(appNew, Options{
		HomeDir:  home,
		LogDir:   logDir,
		LookPath: func(file string) (string, error) {
			if file != "agy" {
				t.Errorf("expected agy for antigravity-app, got %q", file)
			}
			return mockBin, nil
		},
	})
	if err != nil {
		t.Fatalf("antigravity-app new launch failed: %v", err)
	}
	select {
	case <-appHandle.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for antigravity-app mock CLI")
	}
	appBadResume := appNew
	appBadResume.ID = "launch_test_006"
	appBadResume.Mode = contract.LaunchModeResume
	appBadResume.ResumeConversationID = "conv-app-77"
	if _, err := StartDetached(appBadResume, Options{
		HomeDir:  home,
		LogDir:   logDir,
		LookPath: func(string) (string, error) { return mockBin, nil },
	}); err == nil {
		t.Fatalf("expected error for antigravity-app resume mode")
	}

	// Missing claude binary reports actionable UI/install guidance.
	claudeMissing := contract.SessionLaunchJob{
		ID:              "launch_test_007",
		Harness:         "claude",
		Workspace:       ws,
		PermissionMode:  contract.LaunchPermDefault,
		Mode:            contract.LaunchModeNew,
		EffectivePrompt: "Ping",
	}
	if _, err := StartDetached(claudeMissing, Options{
		HomeDir:  home,
		LogDir:   logDir,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
	}); err == nil || !strings.Contains(err.Error(), "Open in Claude UI") || !strings.Contains(err.Error(), "claude.ai/install.sh") {
		t.Fatalf("expected actionable claude missing error, got %v", err)
	}
}

func TestResolveBinaryFallbackAndEnvClean(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable bit fixture")
	}
	home := t.TempDir()
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeClaude := filepath.Join(localBin, "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(home, "empty-path"))
	got, err := ResolveBinary("claude", home, nil)
	if err != nil || got != fakeClaude {
		t.Fatalf("ResolveBinary fallback = (%q, %v), want (%q, nil)", got, err, fakeClaude)
	}
	if _, err := ResolveBinary("../evil", home, nil); err == nil {
		t.Fatalf("expected disallowed binary rejection")
	}

	cleaned := cleanChildEnv([]string{
		"KEEP_ME=1",
		"CLAUDECODE=1",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		"ANTIGRAVITY_LS_ADDRESS=127.0.0.1:9999",
		"ANTIGRAVITY_CSRF_TOKEN=secret",
		"ANTIGRAVITY_CONVERSATION_ID=abc",
		"AGY_REQUIRE_AUTHENTICATED_UI_BOOTSTRAP=1",
		"STEP23_RUN_ID=r1",
		"STEP23_TOKEN=st_secret_123",
		"STEP23_LOCAL_TOKEN=local_secret",
		"STEP23_ENABLE_LAUNCHES=1",
		"STEP23_LAUNCH_ALLOW_FULL_AUTO=1",
		"STEP23_LAUNCH_ALLOWED_WORKSPACES=/tmp",
	})
	if len(cleaned) != 1 || cleaned[0] != "KEEP_ME=1" {
		t.Fatalf("unexpected cleaned env: %v", cleaned)
	}

	for _, w := range []string{`C:\npm\claude.cmd`, `C:\npm\codex.BAT`, `C:\tool\agy.ps1`} {
		if !isUnsafeWindowsWrapper(w) {
			t.Fatalf("expected %q to be flagged as unsafe Windows wrapper", w)
		}
	}
	if isUnsafeWindowsWrapper(`C:\Program Files\claude\claude.exe`) {
		t.Fatalf("native .exe flagged as unsafe wrapper")
	}

	withPath := prependPathDir([]string{"PATH=/usr/bin:/bin"}, localBin)
	if len(withPath) != 1 || withPath[0] != "PATH="+localBin+":/usr/bin:/bin" {
		t.Fatalf("unexpected prepended PATH: %v", withPath)
	}
	dedup := prependPathDir(withPath, localBin)
	if dedup[0] != withPath[0] {
		t.Fatalf("expected idempotent prependPathDir, got %v", dedup)
	}
}

func TestStartDetachedSecurityGuardsAndRedaction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	home := t.TempDir()
	allowed := filepath.Join(home, "allowed")
	outside := filepath.Join(home, "outside")
	sshDir := filepath.Join(home, ".ssh")
	logDir := filepath.Join(home, "logs")
	for _, d := range []string{allowed, outside, sshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	symEscape := filepath.Join(allowed, "escape")
	if err := os.Symlink(outside, symEscape); err != nil {
		t.Fatal(err)
	}

	mockBin := filepath.Join(home, "mock-claude")
	secretToken := "ghp_1234567890abcdefghijklmnopqrstuvwxyzABCD"
	script := "#!/bin/sh\necho \"TOKEN=" + secretToken + "\"\necho \"STEP23_TOK=$STEP23_TOKEN\"\nexit 0\n"
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEP23_TOKEN", "st_should_not_leak")
	look := func(string) (string, error) { return mockBin, nil }

	// Reject sensitive ~/.ssh workspace even with no explicit allowlist.
	if _, err := StartDetached(contract.SessionLaunchJob{
		ID: "launch_sec_ssh", Harness: "claude", Workspace: sshDir, PermissionMode: "default", Mode: "new", EffectivePrompt: "hi",
	}, Options{HomeDir: home, LogDir: logDir, LookPath: look}); err == nil {
		t.Fatalf("expected ~/.ssh workspace rejection")
	}

	// Reject workspace outside AllowedWorkspaces and symlink escape pointing outside.
	for _, bad := range []string{outside, symEscape} {
		if _, err := StartDetached(contract.SessionLaunchJob{
			ID: "launch_sec_ws", Harness: "claude", Workspace: bad, PermissionMode: "default", Mode: "new", EffectivePrompt: "hi",
		}, Options{HomeDir: home, LogDir: logDir, AllowedWorkspaces: []string{allowed}, LookPath: look}); err == nil {
			t.Fatalf("expected workspace allowlist rejection for %q", bad)
		}
	}

	// Succeed inside allowed workspace, verify OutputTail redacts secret and LogPath is basename-only.
	var mu sync.Mutex
	var updates []contract.UpdateSessionLaunchStatusRequest
	h, err := StartDetached(contract.SessionLaunchJob{
		ID: "launch_sec_ok", Harness: "claude", Workspace: allowed, PermissionMode: "default", Mode: "new", EffectivePrompt: "hi",
	}, Options{
		HomeDir:           home,
		LogDir:            logDir,
		AllowedWorkspaces: []string{allowed},
		LookPath:          look,
		OnStatus: func(u contract.UpdateSessionLaunchStatusRequest) {
			mu.Lock()
			updates = append(updates, u)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartDetached allowed workspace failed: %v", err)
	}
	<-h.Done
	mu.Lock()
	defer mu.Unlock()
	if len(updates) != 2 {
		t.Fatalf("expected 2 status updates, got %d", len(updates))
	}
	if updates[0].LogPath != "launch_sec_ok.log" || updates[1].LogPath != "launch_sec_ok.log" {
		t.Fatalf("expected basename-only LogPath in status callback, got %q / %q", updates[0].LogPath, updates[1].LogPath)
	}
	if strings.Contains(updates[1].OutputTail, secretToken) {
		t.Fatalf("expected secret token redacted from OutputTail, got %q", updates[1].OutputTail)
	}
	if strings.Contains(updates[1].OutputTail, "st_should_not_leak") {
		t.Fatalf("expected STEP23_TOKEN scrubbed from child env, got %q", updates[1].OutputTail)
	}
}

func TestStartDetachedInjectsLaunchIDAndExtractsSessionID(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture requires POSIX")
	}
	home := t.TempDir()
	ws := filepath.Join(home, "repo")
	logDir := filepath.Join(home, "logs")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	// Verify parent STEP23_LAUNCH_ID is replaced with the job's own ID and Codex/Cursor logs extract session IDs.
	t.Setenv("STEP23_LAUNCH_ID", "lnch_stale_parent")

	t.Run("codex banner session id and STEP23_LAUNCH_ID env", func(t *testing.T) {
		mockCodex := filepath.Join(home, "mock-codex")
		const codexUUID = "12345678-9abc-def0-1234-56789abcdef0"
		script := "#!/bin/sh\necho \"OpenAI Codex v0.1\"\necho \"session id: " + codexUUID + "\"\necho \"LAUNCH_ENV=$STEP23_LAUNCH_ID\"\nexit 0\n"
		if err := os.WriteFile(mockCodex, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var updates []contract.UpdateSessionLaunchStatusRequest
		h, err := StartDetached(contract.SessionLaunchJob{
			ID: "lnch_codex_env_1", Harness: "codex", Workspace: ws, PermissionMode: "default", Mode: "new", EffectivePrompt: "hi",
		}, Options{
			HomeDir: home, LogDir: logDir,
			LookPath: func(string) (string, error) { return mockCodex, nil },
			OnStatus: func(u contract.UpdateSessionLaunchStatusRequest) {
				mu.Lock()
				updates = append(updates, u)
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("StartDetached codex failed: %v", err)
		}
		<-h.Done
		mu.Lock()
		defer mu.Unlock()
		if len(updates) != 2 {
			t.Fatalf("expected 2 updates, got %d", len(updates))
		}
		if !strings.Contains(updates[1].OutputTail, "LAUNCH_ENV=lnch_codex_env_1") {
			t.Fatalf("expected STEP23_LAUNCH_ID=lnch_codex_env_1 in child env, got:\n%s", updates[1].OutputTail)
		}
		wantSess := "codex-agent-" + codexUUID
		if updates[1].SessionID != wantSess {
			t.Fatalf("expected extracted SessionID %q, got %q", wantSess, updates[1].SessionID)
		}
	})

	t.Run("cursor stream-json session id extraction ignores untrusted assistant text", func(t *testing.T) {
		mockCursor := filepath.Join(home, "mock-cursor")
		script := "#!/bin/sh\necho '{\"type\":\"assistant\",\"session_id\":\"fake-from-text\"}'\necho '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"cur-real-99\"}'\nexit 0\n"
		if err := os.WriteFile(mockCursor, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var last contract.UpdateSessionLaunchStatusRequest
		h, err := StartDetached(contract.SessionLaunchJob{
			ID: "lnch_cursor_stream_1", Harness: "cursor", Workspace: ws, PermissionMode: "default", Mode: "new", EffectivePrompt: "hi",
		}, Options{
			HomeDir: home, LogDir: logDir,
			LookPath: func(string) (string, error) { return mockCursor, nil },
			OnStatus: func(u contract.UpdateSessionLaunchStatusRequest) {
				mu.Lock()
				last = u
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("StartDetached cursor failed: %v", err)
		}
		<-h.Done
		mu.Lock()
		defer mu.Unlock()
		if last.SessionID != "cursor-agent-cur-real-99" {
			t.Fatalf("expected cursor-agent-cur-real-99, got %q", last.SessionID)
		}
	})
}
