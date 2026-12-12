package contract

import (
	"reflect"
	"strings"
	"testing"
	"time"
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

	bin, args, _, err = BuildCLILaunchSpec("codex", "/repo", "o4-mini", "default", "thr-7", "-leading-dash")
	if err != nil {
		t.Fatalf("codex resume spec failed: %v", err)
	}
	wantCodex := []string{"exec", "resume", "-m", "o4-mini", "--", "thr-7", "-leading-dash"}
	if bin != "codex" || !reflect.DeepEqual(args, wantCodex) {
		t.Fatalf("got %s %v, want codex %v", bin, args, wantCodex)
	}
	// Codex must NOT silently map auto-edit to --full-auto, nor silently ignore plan on resume.
	if _, _, _, err := BuildCLILaunchSpec("codex", "/repo", "o4-mini", "auto-edit", "", "Hi"); err == nil {
		t.Fatalf("expected error for codex auto-edit")
	}
	if _, _, _, err := BuildCLILaunchSpec("codex", "/repo", "o4-mini", "auto-edit", "thr-7", "Hi"); err == nil {
		t.Fatalf("expected error for codex resume auto-edit")
	}
	if _, _, _, err := BuildCLILaunchSpec("codex", "/repo", "o4-mini", "plan", "thr-7", "Hi"); err == nil {
		t.Fatalf("expected error for codex resume plan")
	}

	// Cursor and OpenCode must insert `--` before prompt and reject unsupported permission modes.
	bin, args, _, err = BuildCLILaunchSpec("cursor", "/repo", "", "default", "", "--force")
	if err != nil {
		t.Fatalf("cursor spec failed: %v", err)
	}
	wantCursor := []string{"-p", "--output-format", "stream-json", "--workspace", "/repo", "--", "--force"}
	if bin != "cursor-agent" || !reflect.DeepEqual(args, wantCursor) {
		t.Fatalf("got %s %v, want cursor-agent %v", bin, args, wantCursor)
	}
	for _, badMode := range []string{"plan", "auto-edit"} {
		if _, _, _, err := BuildCLILaunchSpec("cursor", "/repo", "", badMode, "", "Hi"); err == nil {
			t.Fatalf("expected error for cursor %s mode", badMode)
		}
	}

	bin, args, _, err = BuildCLILaunchSpec("opencode", "/repo", "", "default", "sess-1", "-flag")
	if err != nil {
		t.Fatalf("opencode spec failed: %v", err)
	}
	wantOC := []string{"run", "--session", "sess-1", "--", "-flag"}
	if bin != "opencode" || !reflect.DeepEqual(args, wantOC) {
		t.Fatalf("got %s %v, want opencode %v", bin, args, wantOC)
	}
	for _, badMode := range []string{"plan", "auto-edit", "full-auto"} {
		if _, _, _, err := BuildCLILaunchSpec("opencode", "/repo", "", badMode, "", "Hi"); err == nil {
			t.Fatalf("expected error for opencode %s mode", badMode)
		}
	}

	// Allowed binaries allowlist returns exact 6 vetted CLIs and rejects shells/others.
	wantBins := []string{"agy", "claude", "codex", "cursor-agent", "gemini", "opencode"}
	gotBins := AllowedLaunchBinaries()
	if !reflect.DeepEqual(gotBins, wantBins) {
		t.Fatalf("AllowedLaunchBinaries = %v, want %v", gotBins, wantBins)
	}
	for _, badBin := range []string{"", "sh", "bash", "/bin/sh", "cmd.exe", "python3", "curl", "claude.cmd"} {
		if IsAllowedLaunchBinary(badBin) {
			t.Fatalf("IsAllowedLaunchBinary(%q) = true, want false", badBin)
		}
	}

	// Workspace allowlist and sensitive path guards.
	if !IsWorkspaceAllowed("/Users/dev/repo", []string{"/Users/dev/repo"}) {
		t.Fatalf("expected exact workspace match")
	}
	if !IsWorkspaceAllowed("/Users/dev/repo/sub/pkg", []string{"/Users/dev/repo"}) {
		t.Fatalf("expected subdir workspace match")
	}
	for _, badWS := range []string{"/Users/dev/repo-evil", "/Users/dev/repo/../other", "/etc", "/"} {
		if IsWorkspaceAllowed(badWS, []string{"/Users/dev/repo"}) {
			t.Fatalf("IsWorkspaceAllowed(%q) = true, want false", badWS)
		}
	}
	if IsWorkspaceAllowed("/Users/dev/repo", []string{"/"}) {
		t.Fatalf("filesystem root must never be accepted as permissive allowlist root")
	}
	for _, sens := range []string{"/", "/etc", "/etc/ssh", "/Users/dev/.ssh", "/Users/dev/.aws", "/Users/dev/.config/23step"} {
		if !IsSensitiveWorkspacePath(sens, "/Users/dev") {
			t.Fatalf("expected %q to be blocked as sensitive workspace", sens)
		}
	}
	if IsSensitiveWorkspacePath("/Users/dev/repo", "/Users/dev") {
		t.Fatalf("normal repo path marked sensitive")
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

func TestBuildLaunchResumeLink(t *testing.T) {
	t.Run("owned resumable session", func(t *testing.T) {
		got := BuildLaunchResumeLink("claude-agent-550e8400", "", "run_1", "claude-code", "Alice-Mac.local", true)
		if !got.NativeResume || got.Label != "Resume in Launch" || got.CompactLabel != "Resume" {
			t.Fatalf("unexpected native resume link: %+v", got)
		}
		if got.Href != "/app/launch?host=Alice-Mac.local&session=claude-agent-550e8400" {
			t.Fatalf("unexpected href: %q", got.Href)
		}
		if !strings.Contains(got.Title, "Claude Code") {
			t.Fatalf("expected harness label in title, got %q", got.Title)
		}
	})

	t.Run("owned raw session with distinct conversation id", func(t *testing.T) {
		got := BuildLaunchResumeLink("sess-raw-1", "conv-cli-99", "run_2", "antigravity-cli", "devbox", true)
		if !got.NativeResume || got.Href != "/app/launch?host=devbox&session=sess-raw-1" {
			t.Fatalf("unexpected raw session link: %+v", got)
		}
	})

	t.Run("owned non-resumable antigravity app uses mcp continue", func(t *testing.T) {
		got := BuildLaunchResumeLink("gemini-agent-conv-app-1", "conv-app-1", "run_3", "antigravity-app", "macbook", true)
		if got.NativeResume || got.Label != "Continue in Launch" || got.CompactLabel != "Launch" {
			t.Fatalf("unexpected antigravity-app link: %+v", got)
		}
		if got.Href != "/app/launch?host=macbook&session=gemini-agent-conv-app-1" {
			t.Fatalf("unexpected href: %q", got.Href)
		}
		if !strings.Contains(got.Title, "agy CLI") {
			t.Fatalf("unexpected title: %q", got.Title)
		}
	})

	t.Run("cloud-only conversation id falls back to mcp continue", func(t *testing.T) {
		got := BuildLaunchResumeLink("cursor-agent-bc-abc123", "", "run_4", "cursor", "macbook", true)
		if got.NativeResume || got.Label != "Continue in Launch" {
			t.Fatalf("unexpected cloud-only cursor link: %+v", got)
		}
	})

	t.Run("missing host cannot natively resume", func(t *testing.T) {
		got := BuildLaunchResumeLink("codex-agent-thr-1", "thr-1", "run_5", "codex", "", true)
		if got.NativeResume || got.Href != "/app/launch?session=codex-agent-thr-1" {
			t.Fatalf("unexpected hostless link: %+v", got)
		}
	})

	t.Run("shared teammate session omits host", func(t *testing.T) {
		got := BuildLaunchResumeLink("claude-agent-bob-1", "bob-1", "run_6", "claude", "bob-secret-laptop", false)
		if got.NativeResume || got.Label != "Continue in Launch" {
			t.Fatalf("expected non-native link for shared session: %+v", got)
		}
		if got.Href != "/app/launch?session=claude-agent-bob-1" || strings.Contains(got.Href, "bob-secret-laptop") {
			t.Fatalf("shared session leaked host in href: %q", got.Href)
		}
		if !strings.Contains(got.Title, "shared session") {
			t.Fatalf("unexpected shared title: %q", got.Title)
		}
	})

	t.Run("synthetic run session normalizes to run param", func(t *testing.T) {
		got := BuildLaunchResumeLink("run:abc12345", "", "", "claude", "macbook", true)
		if got.NativeResume || got.Href != "/app/launch?host=macbook&run=abc12345" {
			t.Fatalf("unexpected synthetic run link: %+v", got)
		}
	})

	t.Run("standalone run without session uses run param", func(t *testing.T) {
		got := BuildLaunchResumeLink("", "", "run_solo_1", "claude", "macbook", true)
		if got.NativeResume || got.Href != "/app/launch?host=macbook&run=run_solo_1" {
			t.Fatalf("unexpected standalone run link: %+v", got)
		}
	})

	t.Run("empty or control char refs return zero value", func(t *testing.T) {
		if got := BuildLaunchResumeLink("", "", "", "claude", "macbook", true); got.Href != "" {
			t.Fatalf("expected empty link, got %+v", got)
		}
		if got := BuildLaunchResumeLink("bad\nid", "", "", "claude", "macbook", true); got.Href != "" {
			t.Fatalf("expected empty link for newline id, got %+v", got)
		}
	})
}

func TestParseLaunchStepRefAndMCPPromptStepPin(t *testing.T) {
	if rid, step, ok := ParseLaunchStepRef("run_abc-123:14"); !ok || rid != "run_abc-123" || step != 14 {
		t.Fatalf("expected valid step ref, got rid=%q step=%d ok=%v", rid, step, ok)
	}
	for _, bad := range []string{"", "run_abc", ":14", "run_abc:0", "run_abc:-3", "run_abc:100001", "run_abc:abc", "../bad:2", "run abc:2"} {
		if rid, step, ok := ParseLaunchStepRef(bad); ok {
			t.Fatalf("expected invalid step ref for %q, got rid=%q step=%d", bad, rid, step)
		}
	}
	prompt := BuildMCPContextPrompt("Fix failing test", []SessionLaunchContextItem{{
		Kind:    "run",
		ID:      "run_abc-123",
		Title:   "Parallel refresh test",
		Harness: "claude",
		Step:    14,
	}})
	for _, want := range []string{"- run_id: `run_abc-123` step: `14`", "`inspect_step(run_id=\"run_abc-123\", step=14)`", "Fix failing test"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected MCP prompt to contain %q, got:\n%s", want, prompt)
		}
	}
}

func TestResolveLaunchJobLinks(t *testing.T) {
	base := int64(1760000000)
	iso := func(offsetSec int64) string {
		return time.Unix(base+offsetSec, 0).UTC().Format(time.RFC3339)
	}

	runs := []LaunchRunCandidate{
		{
			ID: "run_old_res", SessionID: "claude-agent-conv-res", ShareID: "sh_old",
			ConversationID: "conv-res", Hostname: "macbook.local", Harness: "claude-code",
			Workspace: "/repo/app", Prompt: "Earlier turn", CreatedUnix: base - 600,
		},
		{
			ID: "run_new_res", SessionID: "claude-agent-conv-res", ShareID: "sh_new_res",
			ConversationID: "conv-res", Hostname: "macbook", Harness: "claude",
			Workspace: "/repo/app", Prompt: "Continue auth refactor", CreatedUnix: base + 5,
		},
		{
			ID: "run_explicit", SessionID: "gemini-agent-exp-1", ShareID: "sh_explicit",
			Hostname: "macbook", Harness: "antigravity-cli",
			Workspace: "/repo/app", Prompt: "Unrelated sanitized text", CreatedUnix: base + 12,
		},
		{
			ID: "run_codex_log", SessionID: "codex-agent-11111111-2222-3333-4444-555555555555", ShareID: "sh_codex_log",
			Hostname: "linux-box", Harness: "codex",
			Workspace: "/srv/proj", Prompt: "Write unit tests for billing", CreatedUnix: base + 30,
		},
		{
			ID: "run_mcp_heur", SessionID: "claude-agent-heur-9", ShareID: "sh_mcp_heur",
			Hostname: "macbook", Harness: "claude",
			Workspace: "/repo/app",
			Prompt:    "Before starting the task below...\n\nUser task:\nInvestigate flaky checkout timeout on staging",
			CreatedUnix: base + 45,
		},
		{
			ID: "run_bg", SessionID: "claude-agent-heur-9", ShareID: "sh_bg",
			Hostname: "macbook", Harness: "claude",
			Workspace: "/repo/app", Prompt: "Investigate flaky checkout timeout on staging",
			CreatedUnix: base + 44, IsBackground: true,
		},
		{
			ID: "run_other_host", SessionID: "claude-agent-other", ShareID: "sh_other",
			Hostname: "other-box", Harness: "claude",
			Workspace: "/repo/app", Prompt: "Pending job prompt", CreatedUnix: base + 60,
		},
	}

	jobs := []LaunchJobLinkRef{
		{
			ID: "lnch_explicit", Status: LaunchStatusRunning, Mode: LaunchModeNew,
			HostKey: "macbook", Harness: "antigravity-cli", Prompt: "Deploy canary",
			RunID: "run_explicit", CreatedAt: iso(10), StartedAt: iso(11),
		},
		{
			ID: "lnch_resume", Status: LaunchStatusCompleted, Mode: LaunchModeResume,
			HostKey: "macbook", Harness: "claude", Prompt: "Continue auth refactor",
			ResumeSessionID: "claude-agent-conv-res", ResumeConversationID: "conv-res",
			CreatedAt: iso(0), StartedAt: iso(2), FinishedAt: iso(20),
		},
		{
			ID: "lnch_codex", Status: LaunchStatusCompleted, Mode: LaunchModeNew,
			HostKey: "linux-box", Harness: "codex", Prompt: "Write unit tests for billing",
			SessionID: "codex-agent-11111111-2222-3333-4444-555555555555",
			CreatedAt: iso(25), StartedAt: iso(26), FinishedAt: iso(40),
		},
		{
			ID: "lnch_mcp", Status: LaunchStatusCompleted, Mode: LaunchModeMCPContext,
			HostKey: "macbook", Harness: "claude", Workspace: "/repo/app",
			Prompt:          "Investigate flaky checkout timeout on staging",
			EffectivePrompt: "Before starting the task below, read context...\n\nUser task:\nInvestigate flaky checkout timeout on staging",
			CreatedAt: iso(40), StartedAt: iso(42), FinishedAt: iso(70),
		},
		{
			ID: "lnch_pending_resume", Status: LaunchStatusPending, Mode: LaunchModeResume,
			HostKey: "macbook", Harness: "claude", Prompt: "Queued resume",
			ResumeSessionID: "claude-agent-conv-res", CreatedAt: iso(55),
		},
		{
			ID: "lnch_canceled", Status: LaunchStatusCanceled, Mode: LaunchModeNew,
			HostKey: "other-box", Harness: "claude", Prompt: "Pending job prompt",
			CreatedAt: iso(58),
		},
	}

	ResolveLaunchJobLinks(jobs, runs)

	if jobs[0].RunID != "run_explicit" || jobs[0].ShareID != "sh_explicit" || jobs[0].SessionID != "gemini-agent-exp-1" {
		t.Fatalf("explicit job mismatch: %+v", jobs[0])
	}
	if jobs[1].SessionID != "claude-agent-conv-res" || jobs[1].RunID != "run_new_res" || jobs[1].ShareID != "sh_new_res" {
		t.Fatalf("resume job mismatch: %+v", jobs[1])
	}
	if jobs[2].SessionID != "codex-agent-11111111-2222-3333-4444-555555555555" || jobs[2].RunID != "run_codex_log" || jobs[2].ShareID != "sh_codex_log" {
		t.Fatalf("codex log-session job mismatch: %+v", jobs[2])
	}
	if jobs[3].RunID != "run_mcp_heur" || jobs[3].ShareID != "sh_mcp_heur" || jobs[3].SessionID != "claude-agent-heur-9" {
		t.Fatalf("mcp heuristic job mismatch: %+v", jobs[3])
	}
	if jobs[4].SessionID != "claude-agent-conv-res" || jobs[4].RunID != "" {
		t.Fatalf("pending resume should link session only without claiming a run: %+v", jobs[4])
	}
	if jobs[5].RunID != "" || jobs[5].SessionID != "" {
		t.Fatalf("canceled job must never correlate with a run: %+v", jobs[5])
	}
}
