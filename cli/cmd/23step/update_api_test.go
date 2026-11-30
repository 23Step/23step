package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/23Step/23step-client/cli/internal/agent"
	"github.com/23Step/23step-client/cli/internal/selfupdate"
)

func TestBackgroundUpdateUsesDaemonAPI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_DATA_HOME", home)
	t.Setenv("STEP23_UPDATE_URL", "")
	t.Setenv("STEP23_API", "https://dev.23step.com")
	t.Setenv("STEP23_OTEL_ENDPOINT", "")

	if got := backgroundUpdateAPI(nil); got != "" {
		t.Fatalf("no daemon state got %q, want empty so env still applies", got)
	}
	if got := selfupdate.ResolveAPIBase(backgroundUpdateAPI(nil)); got != "https://dev.23step.com" {
		t.Fatalf("env fallback got %s", got)
	}

	dir, err := agent.DefaultStateDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(agent.Status{State: "running", API: "https://dev.23step.com", PID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "status.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if got := backgroundUpdateAPI(nil); got != "https://dev.23step.com" {
		t.Fatalf("daemon API got %s", got)
	}
	other := t.TempDir()
	if got := backgroundUpdateAPI([]string{"--state-dir", other}); got != "" {
		t.Fatalf("empty state dir got %q", got)
	}

	args := updateArgs([]string{"--check"})
	if len(args) < 2 || args[0] != "--api" || args[1] != "https://dev.23step.com" {
		t.Fatalf("update args = %v", args)
	}
	explicit := updateArgs([]string{"--api", "https://custom.example", "--check"})
	if len(explicit) != 3 || explicit[0] != "--api" || explicit[1] != "https://custom.example" {
		t.Fatalf("explicit api was rewritten: %v", explicit)
	}
}
