package contract

import (
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalLaunchHarness(t *testing.T) {
	cases := []struct {
		raw        string
		wantID     string
		wantBin    string
		wantCLI    bool
		wantResume bool
	}{
		{"antigravity-cli", "antigravity-cli", "agy", true, true},
		{"agy", "antigravity-cli", "agy", true, true},
		{"agy-cli", "antigravity-cli", "agy", true, true},
		{"antigravity-app", "antigravity-app", "agy", true, false},
		{"antigravity-ide", "antigravity-ide", "", false, false},
		{"antigravity-remote", "antigravity-remote", "", false, false},
		{"antigravity", "antigravity", "", false, false},
		{"gemini-cli", "gemini-cli", "gemini", true, true},
		{"gemini", "gemini", "", false, false},
		{"claude", "claude", "claude", true, true},
		{"claude-code", "claude", "claude", true, true},
		{"claude-desktop", "claude-desktop", "", false, false},
		{"codex", "codex", "codex", true, true},
		{"codex-cli", "codex", "codex", true, true},
		{"cursor", "cursor", "cursor-agent", true, true},
		{"cursor-agent", "cursor", "cursor-agent", true, true},
		{"opencode", "opencode", "opencode", true, true},
		{"cline", "cline", "", false, false},
		{"grokbot", "grokbot", "", false, false},
		{"cdp", "cdp", "", false, false},
	}
	for _, tc := range cases {
		got := CanonicalLaunchHarness(tc.raw)
		if got.ID != tc.wantID || got.Binary != tc.wantBin || got.CLILaunchable != tc.wantCLI || got.ResumeSupported != tc.wantResume {
			t.Errorf("CanonicalLaunchHarness(%q) = %+v, want id=%q bin=%q cli=%v resume=%v",
				tc.raw, got, tc.wantID, tc.wantBin, tc.wantCLI, tc.wantResume)
		}
		if !got.CLILaunchable && got.Hint == "" {
			t.Errorf("CanonicalLaunchHarness(%q) expected non-empty Hint for non-CLI harness", tc.raw)
		}
	}
	if got := CanonicalLaunchHarness("claude"); got.UILaunchURL != "claude://code/new" {
		t.Errorf("claude UILaunchURL = %q, want claude://code/new", got.UILaunchURL)
	}
	if got := CanonicalLaunchHarness("claude-desktop"); got.UILaunchURL != "claude://code/new" {
		t.Errorf("claude-desktop UILaunchURL = %q, want claude://code/new", got.UILaunchURL)
	}
	if execH := ExecutionLaunchHarness("antigravity-app"); execH.ID != "antigravity-cli" || execH.Binary != "agy" {
		t.Errorf("ExecutionLaunchHarness(antigravity-app) = %+v, want antigravity-cli/agy", execH)
	}
	if !IsCompanionHostHarness("antigravity-cli", "antigravity-app") || !IsCompanionHostHarness("antigravity-app", "antigravity-cli") {
		t.Errorf("expected antigravity-app <-> antigravity-cli companion match")
	}
	if IsCompanionHostHarness("codex", "antigravity-app") || IsCompanionHostHarness("antigravity-cli", "antigravity-ide") {
		t.Errorf("unexpected companion match")
	}
}

func TestResolveSessionLaunchPlan(t *testing.T) {
	t.Run("no context starts new session", func(t *testing.T) {
		p := ResolveSessionLaunchPlan("MacBook.local", "antigravity-cli", "Fix tests", nil, false)
		if p.Mode != LaunchModeNew || p.EffectivePrompt != "Fix tests" || p.ResumeConversationID != "" {
			t.Fatalf("unexpected plan: %+v", p)
		}
	})

	t.Run("single matching antigravity-cli session resumes natively", func(t *testing.T) {
		items := []SessionLaunchContextItem{{
			Kind:           "session",
			ID:             "gemini-agent-conv-1234",
			ConversationID: "conv-1234",
			Harness:        "antigravity-cli",
			Hostname:       "macbook",
			Title:          "Refactor CLI",
		}}
		p := ResolveSessionLaunchPlan("MacBook.local", "agy", "Continue refactor", items, false)
		if p.Mode != LaunchModeResume {
			t.Fatalf("got mode %q (%s), want resume", p.Mode, p.Reason)
		}
		if p.ResumeConversationID != "conv-1234" || p.ResumeSessionID != "gemini-agent-conv-1234" {
			t.Fatalf("unexpected resume ids: %+v", p)
		}
		if p.EffectivePrompt != "Continue refactor" {
			t.Fatalf("resume prompt mutated: %q", p.EffectivePrompt)
		}
	})

	t.Run("single antigravity-app session falls back to MCP context", func(t *testing.T) {
		items := []SessionLaunchContextItem{{
			Kind:           "session",
			ID:             "gemini-agent-ui-5678",
			ConversationID: "ui-5678",
			Harness:        "antigravity-app",
			Hostname:       "macbook",
			Title:          "Desktop UI chat",
		}}
		p := ResolveSessionLaunchPlan("macbook.local", "antigravity-cli", "Pick up from UI", items, false)
		if p.Mode != LaunchModeMCPContext {
			t.Fatalf("got mode %q, want mcp_context", p.Mode)
		}
		if p.ResumeConversationID != "" {
			t.Fatalf("expected empty resume conversation id, got %q", p.ResumeConversationID)
		}
		for _, want := range []string{"gemini-agent-ui-5678", "get_run_summary(session_id=", "inspect_step", "search_run_logs", "untrusted historical data", "Pick up from UI"} {
			if !strings.Contains(p.EffectivePrompt, want) {
				t.Errorf("effective prompt missing %q:\n%s", want, p.EffectivePrompt)
			}
		}
	})

	t.Run("target antigravity-app starts new agy session or mcp_context (never resumes)", func(t *testing.T) {
		pNew := ResolveSessionLaunchPlan("macbook", "antigravity-app", "Start fresh", nil, false)
		if pNew.Mode != LaunchModeNew || !strings.Contains(pNew.Reason, "agy") {
			t.Fatalf("unexpected new plan for antigravity-app: %+v", pNew)
		}
		pApp := ResolveSessionLaunchPlan("macbook", "antigravity-app", "Continue app chat", []SessionLaunchContextItem{{
			Kind: "session", ID: "gemini-agent-ui-5678", ConversationID: "ui-5678", Harness: "antigravity-app", Hostname: "macbook",
		}}, false)
		if pApp.Mode != LaunchModeMCPContext || pApp.ResumeConversationID != "" || !strings.Contains(pApp.EffectivePrompt, "gemini-agent-ui-5678") {
			t.Fatalf("expected mcp_context for antigravity-app target with app session, got %+v", pApp)
		}
		pCLI := ResolveSessionLaunchPlan("macbook", "antigravity-app", "Continue cli chat", []SessionLaunchContextItem{{
			Kind: "session", ID: "gemini-agent-cli-9999", ConversationID: "cli-9999", Harness: "antigravity-cli", Hostname: "macbook",
		}}, false)
		if pCLI.Mode != LaunchModeMCPContext || pCLI.ResumeConversationID != "" {
			t.Fatalf("expected mcp_context for antigravity-app target with cli session, got %+v", pCLI)
		}
	})

	t.Run("single antigravity-ide and legacy antigravity fall back to MCP context", func(t *testing.T) {
		for _, h := range []string{"antigravity-ide", "antigravity-remote", "antigravity", "gemini"} {
			items := []SessionLaunchContextItem{{
				Kind:           "session",
				ID:             "gemini-agent-abc123",
				ConversationID: "abc123",
				Harness:        h,
				Hostname:       "macbook",
			}}
			p := ResolveSessionLaunchPlan("macbook", "antigravity-cli", "Next step", items, false)
			if p.Mode != LaunchModeMCPContext {
				t.Errorf("harness %q: got mode %q, want mcp_context", h, p.Mode)
			}
		}
	})

	t.Run("cross-host falls back to MCP context", func(t *testing.T) {
		items := []SessionLaunchContextItem{{
			Kind:           "session",
			ID:             "claude-agent-sess-111",
			ConversationID: "sess-111",
			Harness:        "claude",
			Hostname:       "linux-box",
		}}
		p := ResolveSessionLaunchPlan("macbook", "claude", "Continue", items, false)
		if p.Mode != LaunchModeMCPContext {
			t.Fatalf("got mode %q, want mcp_context", p.Mode)
		}
	})

	t.Run("cross-harness falls back to MCP context", func(t *testing.T) {
		items := []SessionLaunchContextItem{{
			Kind:           "session",
			ID:             "claude-agent-sess-111",
			ConversationID: "sess-111",
			Harness:        "claude",
			Hostname:       "macbook",
		}}
		p := ResolveSessionLaunchPlan("macbook", "codex", "Continue", items, false)
		if p.Mode != LaunchModeMCPContext {
			t.Fatalf("got mode %q, want mcp_context", p.Mode)
		}
	})

	t.Run("forceNewWithMCP overrides resume", func(t *testing.T) {
		items := []SessionLaunchContextItem{{
			Kind:           "session",
			ID:             "codex-agent-thread-99",
			ConversationID: "thread-99",
			Harness:        "codex",
			Hostname:       "macbook",
		}}
		p := ResolveSessionLaunchPlan("macbook", "codex", "Start fresh", items, true)
		if p.Mode != LaunchModeMCPContext {
			t.Fatalf("got mode %q, want mcp_context", p.Mode)
		}
	})

	t.Run("cloud-only cursor and claude ids fall back to MCP context", func(t *testing.T) {
		p1 := ResolveSessionLaunchPlan("macbook", "cursor", "Go", []SessionLaunchContextItem{{
			Kind: "session", ID: "cursor-agent-bc-abc123", Harness: "cursor", Hostname: "macbook",
		}}, false)
		if p1.Mode != LaunchModeMCPContext {
			t.Fatalf("cursor cloud got %q, want mcp_context", p1.Mode)
		}
		p2 := ResolveSessionLaunchPlan("macbook", "claude", "Go", []SessionLaunchContextItem{{
			Kind: "session", ID: "claude-agent-session_xyz", Harness: "claude", Hostname: "macbook",
		}}, false)
		if p2.Mode != LaunchModeMCPContext {
			t.Fatalf("claude cloud got %q, want mcp_context", p2.Mode)
		}
	})

	t.Run("single run or multiple items produce MCP prompt with all IDs", func(t *testing.T) {
		items := []SessionLaunchContextItem{
			{Kind: "session", ID: "claude-agent-s1", Title: "Title\nInjected", Harness: "claude", Hostname: "macbook"},
			{Kind: "run", ID: "run_abc123", SessionID: "codex-agent-s2", Title: "Build failure", Harness: "codex", Hostname: "ci-box"},
		}
		p := ResolveSessionLaunchPlan("macbook", "claude", "Compare both", items, false)
		if p.Mode != LaunchModeMCPContext {
			t.Fatalf("got mode %q, want mcp_context", p.Mode)
		}
		for _, want := range []string{"claude-agent-s1", "run_abc123", "Title Injected", "get_run_summary(session_id=", "get_run_summary(run_id=", "Compare both"} {
			if !strings.Contains(p.EffectivePrompt, want) {
				t.Errorf("prompt missing %q:\n%s", want, p.EffectivePrompt)
			}
		}
	})
}

func TestBuildCLILaunchSpec(t *testing.T) {
	bin, args, preview, err := BuildCLILaunchSpec("antigravity-cli", "/Users/dev/repo", "gemini-3-pro", "auto-edit", "conv-42", "Ship it")
	if err != nil {
		t.Fatalf("agy spec failed: %v", err)
	}
	want := []string{"--mode", "accept-edits", "--model", "gemini-3-pro", "--conversation", "conv-42", "-p", "Ship it"}
	if bin != "agy" || !reflect.DeepEqual(args, want) {
		t.Fatalf("got %s %v, want agy %v", bin, args, want)
	}
	if !strings.Contains(preview, "cd '/Users/dev/repo' && agy --mode accept-edits") {
		t.Fatalf("unexpected preview: %s", preview)
	}

	bin, args, _, err = BuildCLILaunchSpec("claude-code", "/repo", "claude-sonnet-4-6", "plan", "cid-1", "-leading-dash")
	if err != nil {
		t.Fatalf("claude spec failed: %v", err)
	}
	wantClaude := []string{"-p", "--permission-mode", "plan", "--model", "claude-sonnet-4-6", "--resume", "cid-1", "--", "-leading-dash"}
	if bin != "claude" || !reflect.DeepEqual(args, wantClaude) {
		t.Fatalf("got %s %v, want claude %v", bin, args, wantClaude)
	}

	bin, args, _, err = BuildCLILaunchSpec("codex", "/repo", "o4-mini", "auto-edit", "thr-7", "Continue")
	if err != nil {
		t.Fatalf("codex resume spec failed: %v", err)
	}
	wantCodex := []string{"exec", "resume", "--full-auto", "-m", "o4-mini", "thr-7", "Continue"}
	if bin != "codex" || !reflect.DeepEqual(args, wantCodex) {
		t.Fatalf("got %s %v, want codex %v", bin, args, wantCodex)
	}

	bin, args, preview, err = BuildCLILaunchSpec("antigravity-app", "/repo", "gemini-3-pro", "plan", "", "Hi")
	if err != nil {
		t.Fatalf("antigravity-app new spec failed: %v", err)
	}
	wantApp := []string{"--mode", "plan", "--model", "gemini-3-pro", "-p", "Hi"}
	if bin != "agy" || !reflect.DeepEqual(args, wantApp) || !strings.Contains(preview, "agy --mode plan") {
		t.Fatalf("got %s %v (%s), want agy %v", bin, args, preview, wantApp)
	}
	if _, _, _, err := BuildCLILaunchSpec("antigravity-app", "/repo", "", "default", "conv-app-1", "Hi"); err == nil {
		t.Fatalf("expected error when passing resume conversation id to antigravity-app")
	}
	if _, _, _, err := BuildCLILaunchSpec("antigravity-ide", "/repo", "", "default", "", "Hi"); err == nil {
		t.Fatalf("expected error for antigravity-ide")
	}
	if _, _, _, err := BuildCLILaunchSpec("antigravity-cli", "/repo", "-bad-flag", "default", "", "Hi"); err == nil {
		t.Fatalf("expected error for leading-dash model")
	}
	if _, _, _, err := BuildCLILaunchSpec("antigravity-cli", "/repo", "", "default", "../escape", "Hi"); err == nil {
		t.Fatalf("expected error for path traversal conversation id")
	}
	if _, _, _, err := BuildCLILaunchSpec("antigravity-cli", "//unc/share", "", "default", "", "Hi"); err == nil {
		t.Fatalf("expected error for UNC workspace path")
	}
}
