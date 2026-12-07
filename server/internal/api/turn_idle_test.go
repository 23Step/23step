package api

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestTurnIdleSecondsWaitsForLiveClaude(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	hooks, err := filepath.Abs("../../../.agents/hooks")
	if err != nil {
		t.Fatal(err)
	}
	code := `import os, sys
sys.dont_write_bytecode = True
sys.path.insert(0, sys.argv[1])
import step23_otel as h
print(h.turn_idle_seconds(sys.argv[2], int(sys.argv[3])))`
	run := func(harness string, pid int, env ...string) string {
		t.Helper()
		cmd := exec.Command("python3", "-c", code, hooks, harness, strconv.Itoa(pid))
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	live := os.Getpid()
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, got, want string
	}{
		{"live claude", run("claude", live), "1800.0"},
		{"live gemini", run("gemini", live), "1800.0"},
		{"live codex", run("codex", live), "1800.0"},
		{"live cursor", run("cursor", live), "1800.0"},
		{"exited claude", run("claude", dead.Process.Pid), "90.0"},
		{"unknown pid", run("claude", 0), "90.0"},
		{"other harness", run("cline", live), "90.0"},
		{"explicit setting", run("claude", live, "STEP23_TURN_IDLE_SECONDS=5"), "5.0"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %s want %s", tc.name, tc.got, tc.want)
		}
	}
}
