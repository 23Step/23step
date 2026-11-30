package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/23Step/23step-client/cli/internal/urlprobe"
)

func TestCDPScopeDynamicURLAndPortOwnership(t *testing.T) {
	ownerDir := t.TempDir()
	stateA := filepath.Join(t.TempDir(), "sess-a")
	stateB := filepath.Join(t.TempDir(), "sess-b")
	if err := os.MkdirAll(stateA, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateB, 0o700); err != nil {
		t.Fatal(err)
	}

	lockB, err := lockState(stateB)
	if err != nil {
		t.Fatal(err)
	}
	defer lockB.Close()

	scopeA := &cdpScope{
		probe:     &urlprobe.Probe{Override: "http://127.0.0.1:19222"},
		stateDir:  stateA,
		sessionID: "gemini-agent-a",
		ownerDir:  ownerDir,
	}
	scopeB := &cdpScope{
		probe:     &urlprobe.Probe{Override: "http://127.0.0.1:9222"},
		stateDir:  stateB,
		sessionID: "gemini-agent-b",
		ownerDir:  ownerDir,
	}

	if base, ok := scopeA.resolveBase(); !ok || base != "http://127.0.0.1:19222" {
		t.Fatalf("initial resolveBase = (%q, %v), want http://127.0.0.1:19222", base, ok)
	}
	if err := os.WriteFile(filepath.Join(stateA, "cdp_url"), []byte("http://127.0.0.1:9222\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if base, ok := scopeA.resolveBase(); !ok || base != "http://127.0.0.1:9222" {
		t.Fatalf("dynamic resolveBase = (%q, %v), want http://127.0.0.1:9222", base, ok)
	}

	// Unclaimed port is allowed.
	if !scopeA.allowBase("http://127.0.0.1:9222") {
		t.Fatal("expected unclaimed port 9222 to be allowed")
	}

	// Session B claims port 9222 while holding a live lock.
	claimPath := filepath.Join(ownerDir, fmt.Sprintf("s23-%d-cdp-9222.json", os.Getuid()))
	claimBytes, _ := json.Marshal(cdpPortOwner{
		SessionID: "gemini-agent-b",
		StateDir:  stateB,
		UpdatedAt: float64(time.Now().UnixMilli()) / 1000.0,
	})
	if err := os.WriteFile(claimPath, claimBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	if scopeA.allowBase("http://127.0.0.1:9222") {
		t.Fatal("expected session A to be blocked from port 9222 while session B owns it")
	}
	if !scopeB.allowBase("http://127.0.0.1:9222") {
		t.Fatal("expected session B to be allowed on its own claimed port 9222")
	}

	// Even after session B stops, session A (a hook-managed session) remains
	// fenced off from port 9222 until session A explicitly re-claims port 9222,
	// while a manual CLI run (empty sessionID) is allowed once session B exits.
	_ = lockB.Close()
	if scopeA.allowBase("http://127.0.0.1:9222") {
		t.Fatal("expected session A to stay fenced off from port 9222 until session A re-claims it")
	}
	manualScope := &cdpScope{
		probe:    &urlprobe.Probe{Override: "http://127.0.0.1:9222"},
		stateDir: filepath.Join(t.TempDir(), "manual"),
		ownerDir: ownerDir,
	}
	if !manualScope.allowBase("http://127.0.0.1:9222") {
		t.Fatal("expected manual CLI daemon (no sessionID) to be allowed once session B stopped")
	}

	// Session A re-claiming port 9222 restores access for session A and fences off session B.
	reclaimBytes, _ := json.Marshal(cdpPortOwner{
		SessionID: "gemini-agent-a",
		StateDir:  stateA,
		UpdatedAt: float64(time.Now().UnixMilli()) / 1000.0,
	})
	if err := os.WriteFile(claimPath, reclaimBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if !scopeA.allowBase("http://127.0.0.1:9222") {
		t.Fatal("expected session A to be allowed after re-claiming port 9222")
	}
	if scopeB.allowBase("http://127.0.0.1:9222") {
		t.Fatal("expected session B to be fenced off after session A re-claimed port 9222")
	}
}
