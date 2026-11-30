package agent

import (
	"strings"
	"testing"

	"github.com/23Step/23step-client/cli/internal/contract"
)

func TestPrintStepLinkHidesTheRawViewer(t *testing.T) {
	out := stepLinkText("https://app.23step.com/s/abc", contract.VisPrivate)
	if !strings.Contains(out, "step_url: https://app.23step.com/s/abc\n") || !strings.Contains(out, "sign in to view\n") {
		t.Fatalf("private link %q", out)
	}
	if strings.Contains(out, "viewer_url") || strings.Contains(out, "/runs/") {
		t.Fatalf("raw viewer presented %q", out)
	}
	if strings.Contains(stepLinkText("https://app.23step.com/s/abc", contract.VisPublic), "sign in to view") {
		t.Fatal("public link asked to sign in")
	}
}

func TestResolveHostnamePrecedence(t *testing.T) {
	t.Setenv("STEP23_HOSTNAME", "env-machine.local.")
	if got := ResolveHostname("  flag-machine.corp. "); got != "flag-machine.corp" {
		t.Fatalf("override hostname = %q, want flag-machine.corp", got)
	}
	if got := ResolveHostname(""); got != "env-machine.local" {
		t.Fatalf("env hostname = %q, want env-machine.local", got)
	}
	t.Setenv("STEP23_HOSTNAME", "")
	if got := ResolveHostname(""); got == "" {
		t.Log("os.Hostname() returned empty in test environment")
	} else if strings.HasSuffix(got, ".") {
		t.Fatalf("os hostname kept trailing dot: %q", got)
	}
}
