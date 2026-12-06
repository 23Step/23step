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
}
