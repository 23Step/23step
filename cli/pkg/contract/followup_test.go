package contract

import (
	"strings"
	"testing"
)

func TestBuildFollowUpActionRoutesOnlyAntigravityAppToSidecar(t *testing.T) {
	// Owned Antigravity App session with valid conversation ID -> sidecar transport.
	agyApp := BuildFollowUpAction(
		"gemini-agent-e3f7f876-396c-4a86-9a29-3d48bc6a5cdc",
		"e3f7f876-396c-4a86-9a29-3d48bc6a5cdc",
		"run-1",
		"antigravity-app",
		"dev-mac.local",
		"/Users/dev/repo",
		true,
	)
	if !agyApp.Available || agyApp.Transport != FollowUpTransportSidecar || !agyApp.NativeResume {
		t.Fatalf("antigravity-app owned = %+v, want sidecar native follow-up", agyApp)
	}
	if agyApp.ConversationID != "e3f7f876-396c-4a86-9a29-3d48bc6a5cdc" || agyApp.Badge != "Sends to Antigravity App" {
		t.Fatalf("unexpected antigravity-app fields: %+v", agyApp)
	}

	// Shared teammate Antigravity App session -> Launch (MCP context), never sidecar, never leaks hostname/workspace.
	sharedAgy := BuildFollowUpAction(
		"gemini-agent-e3f7f876-396c-4a86-9a29-3d48bc6a5cdc",
		"e3f7f876-396c-4a86-9a29-3d48bc6a5cdc",
		"run-1",
		"antigravity-app",
		"teammate-mac.local",
		"/Users/teammate/secret",
		false,
	)
	if !sharedAgy.Available || sharedAgy.Transport != FollowUpTransportLaunch || sharedAgy.NativeResume {
		t.Fatalf("shared antigravity-app = %+v, want launch MCP fallback", sharedAgy)
	}
	if sharedAgy.Hostname != "" || sharedAgy.Workspace != "" || sharedAgy.ConversationID != "" {
		t.Fatalf("shared follow-up must not leak private host/workspace/conv: %+v", sharedAgy)
	}

	// Claude Code -> Launch native resume.
	claude := BuildFollowUpAction("claude-agent-abc123", "abc123", "run-2", "claude", "dev-mac", "/Users/dev/repo", true)
	if !claude.Available || claude.Transport != FollowUpTransportLaunch || !claude.NativeResume || claude.Badge != "Resumes Claude Code" {
		t.Fatalf("claude = %+v, want launch native resume", claude)
	}

	// Antigravity CLI -> Launch native resume (NOT sidecar).
	agyCLI := BuildFollowUpAction("gemini-agent-cli-999", "cli-999", "run-3", "antigravity-cli", "dev-mac", "/Users/dev/repo", true)
	if !agyCLI.Available || agyCLI.Transport != FollowUpTransportLaunch || !agyCLI.NativeResume {
		t.Fatalf("antigravity-cli = %+v, want launch native resume", agyCLI)
	}

	// Antigravity IDE -> Launch MCP context (NOT sidecar).
	agyIDE := BuildFollowUpAction("gemini-agent-ide-111", "ide-111", "run-4", "antigravity-ide", "dev-mac", "/Users/dev/repo", true)
	if !agyIDE.Available || agyIDE.Transport != FollowUpTransportLaunch || agyIDE.NativeResume {
		t.Fatalf("antigravity-ide = %+v, want launch MCP fallback", agyIDE)
	}
}

func TestResolveSidecarFollowUpPlan(t *testing.T) {
	items := []SessionLaunchContextItem{{
		Kind:           "session",
		ID:             "gemini-agent-conv-1234",
		SessionID:      "gemini-agent-conv-1234",
		ConversationID: "conv-1234",
		Harness:        "antigravity-app",
		Hostname:       "dev-mac.local",
	}}
	plan, ok := ResolveSidecarFollowUpPlan("dev-mac", "Add tests too", items)
	if !ok || plan.Mode != LaunchModeSidecar || plan.ResumeConversationID != "conv-1234" || plan.EffectivePrompt != "Add tests too" {
		t.Fatalf("ResolveSidecarFollowUpPlan = (%+v, %v), want sidecar plan", plan, ok)
	}

	// Cross-host must reject sidecar.
	if _, ok := ResolveSidecarFollowUpPlan("other-box", "Add tests", items); ok {
		t.Fatal("expected cross-host sidecar plan to return false")
	}
	// Non-Antigravity-App harness must reject sidecar.
	cliItems := []SessionLaunchContextItem{{
		Kind: "session", ID: "claude-agent-c1", ConversationID: "c1", Harness: "claude", Hostname: "dev-mac",
	}}
	if _, ok := ResolveSidecarFollowUpPlan("dev-mac", "Add tests", cliItems); ok {
		t.Fatal("expected claude sidecar plan to return false")
	}

	prev := FormatSidecarCommandPreview("conv-1234", "Run tests")
	if !strings.Contains(prev, "agentapi send-message --as-user -- conv-1234") {
		t.Fatalf("unexpected sidecar preview: %q", prev)
	}
}

func TestBuildFollowUpActionWithOptionsOfflineAndOnlineSidecar(t *testing.T) {
	tVal := true
	fVal := false

	// 1. Sidecar online -> native sidecar transport.
	online := BuildFollowUpActionWithOptions(
		"gemini-agent-abc", "abc", "run-1", "antigravity-app", "mac-1.home", "/Users/dev/repo", true,
		FollowUpOptions{
			SidecarStatusKnown: true,
			SidecarOnline:      true,
			SidecarSetupCmd:    "23step sidecar install --local",
		},
	)
	if !online.Available || online.Transport != FollowUpTransportSidecar || !online.SidecarOnline || online.Badge != "Sends to Antigravity App" || online.SidecarSetupHint != "" {
		t.Fatalf("online sidecar = %+v", online)
	}

	// 2. Sidecar offline + CLI fallback available -> honest Launch fallback with setup cmd.
	fallback := BuildFollowUpActionWithOptions(
		"gemini-agent-abc", "abc", "run-1", "antigravity-app", "mac-1.home", "/Users/dev/repo", true,
		FollowUpOptions{
			SidecarStatusKnown:   true,
			SidecarOnline:        false,
			SidecarInstalled:     &fVal,
			SidecarEnabled:       &fVal,
			SidecarSetupCmd:      "23step sidecar install --local",
			CLIFallbackAvailable: &tVal,
			CLIFallbackBadge:     "Continues via agy + MCP",
		},
	)
	if !fallback.Available || fallback.Transport != FollowUpTransportLaunch || fallback.SidecarOnline || fallback.Badge != "Continues via agy + MCP" {
		t.Fatalf("offline sidecar with CLI fallback = %+v", fallback)
	}
	if fallback.SidecarSetupCmd != "23step sidecar install --local" || !strings.Contains(fallback.SidecarSetupHint, "23step sidecar install --local") {
		t.Fatalf("missing setup hint on fallback: %+v", fallback)
	}

	// 3. Sidecar offline + NO CLI fallback -> offline sidecar badge + restart/install guidance.
	offlineNoCLI := BuildFollowUpActionWithOptions(
		"gemini-agent-abc", "abc", "run-1", "antigravity-app", "mac-1.home", "/Users/dev/repo", true,
		FollowUpOptions{
			SidecarStatusKnown:   true,
			SidecarOnline:        false,
			SidecarInstalled:     &tVal,
			SidecarEnabled:       &tVal,
			SidecarSetupCmd:      "23step sidecar install --local",
			CLIFallbackAvailable: &fVal,
		},
	)
	if !offlineNoCLI.Available || offlineNoCLI.Transport != FollowUpTransportSidecar || offlineNoCLI.SidecarOnline || offlineNoCLI.Badge != "Antigravity sidecar offline" {
		t.Fatalf("offline sidecar without CLI = %+v", offlineNoCLI)
	}
	if !strings.Contains(offlineNoCLI.SidecarSetupHint, "restart Antigravity App") {
		t.Fatalf("expected restart hint for installed+enabled offline sidecar, got %+v", offlineNoCLI)
	}
}
