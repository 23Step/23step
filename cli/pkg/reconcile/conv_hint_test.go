package reconcile

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiscoverLocalHookConvFilesFiltersByAPIBase(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now().UTC()
	cutoff := now.Add(-10 * time.Minute)
	uid := os.Getuid()

	const (
		sessID     = "gemini-agent-dual-conv-1"
		devRunID   = "11111111-2222-4333-8444-555555555555"
		localRunID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)

	devFile := filepath.Join(tmp, fmt.Sprintf("s23-%d-conv-dev0000000000001.json", uid))
	localFile := filepath.Join(tmp, fmt.Sprintf("s23-%d-conv-loc0000000000002.json", uid))

	if err := os.WriteFile(devFile, []byte(`{"run_id":"`+devRunID+`","session_id":"`+sessID+`","conversation_id":"dual-conv-1","api_base":"https://dev.23step.com","finalized":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localFile, []byte(`{"run_id":"`+localRunID+`","session_id":"`+sessID+`","conversation_id":"dual-conv-1","api_base":"http://127.0.0.1:8787","finalized":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Local reconciler must pick localRunID and ignore devRunID.
	localHints := map[string]string{}
	discoverLocalHookConvFiles(
		Options{API: "http://127.0.0.1:8787/", HookTempDir: tmp, Hermetic: true},
		now, cutoff, map[string]bool{}, localHints, map[string]bool{}, map[string]bool{},
	)
	if got := localHints[sessID]; got != localRunID {
		t.Fatalf("local reconciler hint = %q, want %q", got, localRunID)
	}

	// 2. Dev reconciler must pick devRunID and ignore localRunID.
	devHints := map[string]string{}
	discoverLocalHookConvFiles(
		Options{API: "https://dev.23step.com", HookTempDir: tmp, Hermetic: true},
		now, cutoff, map[string]bool{}, devHints, map[string]bool{}, map[string]bool{},
	)
	if got := devHints[sessID]; got != devRunID {
		t.Fatalf("dev reconciler hint = %q, want %q", got, devRunID)
	}

	// 3. Unrelated API must receive no cross-endpoint hint.
	otherHints := map[string]string{}
	discoverLocalHookConvFiles(
		Options{API: "https://api.23step.com", HookTempDir: tmp, Hermetic: true},
		now, cutoff, map[string]bool{}, otherHints, map[string]bool{}, map[string]bool{},
	)
	if got := otherHints[sessID]; got != "" {
		t.Fatalf("unrelated API received foreign hint %q, want empty", got)
	}
}
