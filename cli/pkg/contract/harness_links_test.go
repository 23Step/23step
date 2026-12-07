package contract

import (
	"strings"
	"testing"
)

func TestResolveLiveHarnessLink(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		harness   string
		sessionID string
		convID    string
		workspace string
		isMine    bool
		want      LiveHarnessLink
	}{
		{
			name:      "cursor local workspace encodes spaces and special chars",
			harness:   "cursor",
			sessionID: "cursor-agent-abc123",
			convID:    "abc123",
			workspace: "/Users/alice/My Projects/23step #1/",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "cursor",
				Label: "Cursor",
				URL:   "cursor://file/Users/alice/My%20Projects/23step%20%231",
				Scope: "local",
			},
		},
		{
			name:      "cursor cloud agent available to owner and teammates",
			harness:   "cursor",
			sessionID: "cursor-agent-bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
			convID:    "bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
			isMine:    false,
			want: LiveHarnessLink{
				ID:     "cursor",
				Label:  "Cursor",
				URL:    "cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
				WebURL: "https://cursor.com/agents/bc-e39a7c9c-5321-47a5-9440-7783e721d04f",
				Scope:  "cloud",
			},
		},
		{
			name:      "cursor local hidden for non-owner",
			harness:   "cursor",
			sessionID: "cursor-agent-local-1",
			workspace: "/Users/alice/secret-repo",
			isMine:    false,
			want:      LiveHarnessLink{},
		},
		{
			name:      "codex thread deep link plus cli resume command",
			harness:   "codex",
			sessionID: "codex-agent-019abc12-3456-7890-abcd-ef0123456789",
			convID:    "019abc12-3456-7890-abcd-ef0123456789",
			workspace: "/Users/alice/23step.com",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "codex",
				Label: "Codex",
				URL:   "codex://threads/019abc12-3456-7890-abcd-ef0123456789",
				CLI:   "cd '/Users/alice/23step.com' && codex resume 019abc12-3456-7890-abcd-ef0123456789",
				Scope: "local",
			},
		},
		{
			name:      "codex workspace without conversation id",
			harness:   "codex",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "codex",
				Label: "Codex",
				URL:   "codex://threads/new?path=%2FUsers%2Falice%2Frepo",
				CLI:   "cd '/Users/alice/repo' && codex",
				Scope: "local",
			},
		},
		{
			name:      "github copilot cli resume command",
			harness:   "copilot",
			sessionID: "copilot-agent-abc-123-def",
			convID:    "abc-123-def",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "copilot",
				Label: "GitHub Copilot CLI",
				CLI:   "cd '/Users/alice/repo' && copilot --resume abc-123-def",
				Scope: "local",
			},
		},
		{
			name:      "github copilot cli hidden for teammate",
			harness:   "copilot",
			convID:    "abc-123-def",
			workspace: "/Users/alice/repo",
			isMine:    false,
			want:      LiveHarnessLink{},
		},
		{
			name:      "claude code local desktop uri plus resume cli",
			harness:   "claude-code",
			sessionID: "claude-agent-550e8400-e29b-41d4-a716-446655440000",
			convID:    "550e8400-e29b-41d4-a716-446655440000",
			workspace: "/Users/alice/app",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "claude",
				Label: "Claude Code",
				URL:   "claude://",
				CLI:   "cd '/Users/alice/app' && claude --resume 550e8400-e29b-41d4-a716-446655440000",
				Scope: "local",
			},
		},
		{
			name:      "claude code cloud session",
			harness:   "claude",
			convID:    "session_011234abc",
			isMine:    false,
			want: LiveHarnessLink{
				ID:     "claude",
				Label:  "Claude Code",
				URL:    "claude://claude.ai/code/session_011234abc",
				WebURL: "https://claude.ai/code/session_011234abc",
				Scope:  "cloud",
			},
		},
		{
			name:      "antigravity from gemini reconciler with worktree workspace opens antigravity app session uri without broken agy cli",
			harness:   "gemini",
			sessionID: "gemini-agent-ffabf416-669b-486a-a124-b48256216a96",
			convID:    "ffabf416-669b-486a-a124-b48256216a96",
			workspace: "/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://c/ffabf416-669b-486a-a124-b48256216a96",
				Scope: "local",
			},
		},
		{
			name:      "antigravity cli uses copyable resume command without desktop uri",
			harness:   "antigravity-cli",
			convID:    "conv-cli-77",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity CLI",
				CLI:   "cd '/Users/alice/repo' && agy --conversation conv-cli-77",
				Scope: "local",
			},
		},
		{
			name:      "agy alias uses copyable resume command without desktop uri",
			harness:   "agy",
			convID:    "conv-agy-cli-88",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity CLI",
				CLI:   "cd '/Users/alice/repo' && agy --conversation conv-agy-cli-88",
				Scope: "local",
			},
		},
		{
			name:      "antigravity app prefers antigravity conversation uri without agy cli fallback",
			harness:   "antigravity-app",
			convID:    "conv-app-88",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://c/conv-app-88",
				Scope: "local",
			},
		},
		{
			name:      "antigravity ide uses exact open-conversation uri without agy cli fallback",
			harness:   "antigravity-ide",
			convID:    "conv-ide-99",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity IDE",
				URL:   "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-99&path=%2Fc%2Fconv-ide-99",
				Scope: "local",
			},
		},
		{
			name:      "explicit antigravity ide beats antigravity app worktree workspace path",
			harness:   "antigravity-ide",
			convID:    "conv-ide-wt-1",
			workspace: "/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity IDE",
				URL:   "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-wt-1&path=%2Fc%2Fconv-ide-wt-1",
				Scope: "local",
			},
		},
		{
			name:      "explicit antigravity app beats antigravity cli worktree workspace path",
			harness:   "antigravity-app",
			convID:    "conv-app-wt-2",
			workspace: "/Users/alice/.gemini/antigravity-cli/worktrees/23Step.com/feat",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://c/conv-app-wt-2",
				Scope: "local",
			},
		},
		{
			name:      "explicit antigravity cli beats antigravity app worktree workspace path",
			harness:   "antigravity-cli",
			convID:    "conv-cli-wt-3",
			workspace: "/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity CLI",
				CLI:   "cd '/Users/alice/.gemini/antigravity/worktrees/23Step.com/feat' && agy --conversation conv-cli-wt-3",
				Scope: "local",
			},
		},
		{
			name:      "antigravity ide without conversation id falls back to workspace file uri",
			harness:   "antigravity-ide",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity IDE",
				URL:   "antigravity-ide://file/Users/alice/repo",
				Scope: "local",
			},
		},
		{
			name:      "antigravity without workspace uses conversation uri without agy cli",
			harness:   "antigravity",
			convID:    "conv-agy-1",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://c/conv-agy-1",
				Scope: "local",
			},
		},
		{
			name:    "antigravity without conversation id or workspace falls back to antigravity scheme",
			harness: "antigravity",
			isMine:  true,
			want: LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity",
				URL:   "antigravity://",
				Scope: "local",
			},
		},
		{
			name:      "gemini cli uses copyable resume command",
			harness:   "gemini-cli",
			convID:    "gem-sess-42",
			workspace: "/Users/alice/cli-proj",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "gemini-cli",
				Label: "Gemini CLI",
				CLI:   "cd '/Users/alice/cli-proj' && gemini --resume gem-sess-42",
				Scope: "local",
			},
		},
		{
			name:      "grok bot desktop uri",
			harness:   "grokbot",
			sessionID: "grok-agent-conv-99",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "grokbot",
				Label: "Grok Bot",
				URL:   "grokbot://",
				Scope: "local",
			},
		},
		{
			name:      "cline opens workspace in vscode",
			harness:   "openrouter",
			sessionID: "openrouter-agent-task-1",
			workspace: "C:\\Users\\alice\\repo",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "cline",
				Label: "Cline",
				URL:   "vscode://file/C:/Users/alice/repo",
				Scope: "local",
			},
		},
		{
			name:      "windsurf opens workspace",
			harness:   "windsurf",
			workspace: "/Users/alice/ws",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "windsurf",
				Label: "Windsurf",
				URL:   "windsurf://file/Users/alice/ws",
				Scope: "local",
			},
		},
		{
			name:      "zed opens workspace",
			harness:   "zed",
			workspace: "/Users/alice/zed-proj",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "zed",
				Label: "Zed",
				URL:   "zed://file/Users/alice/zed-proj",
				Scope: "local",
			},
		},
		{
			name:      "opencode cli resume command",
			harness:   "opencode",
			workspace: "/Users/alice/oc-proj",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "opencode",
				Label: "OpenCode",
				CLI:   "cd '/Users/alice/oc-proj' && opencode",
				Scope: "local",
			},
		},
		{
			name:      "control characters in workspace are stripped safely",
			harness:   "cursor",
			workspace: "/Users/alice/bad\npath",
			isMine:    true,
			want: LiveHarnessLink{
				ID:    "cursor",
				Label: "Cursor",
				URL:   "cursor://",
				Scope: "local",
			},
		},
		{
			name:      "unknown capture source yields no harness link",
			harness:   "cdp",
			workspace: "/Users/alice/repo",
			isMine:    true,
			want:      LiveHarnessLink{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveLiveHarnessLink(tc.harness, tc.sessionID, tc.convID, tc.workspace, tc.isMine)
			if got != tc.want {
				t.Fatalf("ResolveLiveHarnessLink(%q, %q, %q, %q, %t)\ngot:  %+v\nwant: %+v",
					tc.harness, tc.sessionID, tc.convID, tc.workspace, tc.isMine, got, tc.want)
			}
		})
	}
}

func TestNormalizeHostname(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, want string
	}{
		{"Konrads-MacBook-Pro.local", "konrads-macbook-pro"},
		{"  MyHost.LOCAL. ", "myhost"},
		{"dev-box-01", "dev-box-01"},
		{"bad\nhost", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeHostname(tc.in); got != tc.want {
			t.Fatalf("NormalizeHostname(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsAllowedHarnessURL(t *testing.T) {
	t.Parallel()
	allowed := []string{
		"cursor://file/Users/alice/repo",
		"codex://threads/019abc-123",
		"claude://",
		"antigravity://",
		"antigravity://c/conv-app-1",
		"antigravity-ide://file/Users/alice/repo",
		"antigravity-ide://google.google-antigravity/open-conversation?cascadeId=conv-ide-1&path=%2Fc%2Fconv-ide-1",
		"grokbot://",
		"vscode://file/Users/alice/repo",
		"windsurf://file/Users/alice/repo",
		"zed://file/Users/alice/repo",
		"https://cursor.com/agents/bc-123",
		"https://claude.ai/code/session_01abc",
	}
	for _, u := range allowed {
		if got := IsAllowedHarnessURL(u); got != u {
			t.Fatalf("IsAllowedHarnessURL(%q) = %q, want %q", u, got, u)
		}
	}
	blocked := []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"http://cursor.com/agents/bc-123",
		"https://evil.example.com/agents/bc-123",
		"https://cursor.com/billing",
		"ssh://evil.example.com",
		"cursor://file/Users/alice\n/evil",
	}
	for _, u := range blocked {
		if got := IsAllowedHarnessURL(u); got != "" {
			t.Fatalf("IsAllowedHarnessURL(%q) = %q, want empty", u, got)
		}
	}

	longPrompt := strings.Repeat("a", 3000)
	if got := IsAllowedHarnessURL("claude://code/new?q=" + longPrompt); got == "" {
		t.Fatalf("expected prompt-bearing claude://code/new URL (>2048 bytes) to be allowed")
	}
	if got := IsAllowedHarnessURL("claude-cli://open?q=" + longPrompt); got == "" {
		t.Fatalf("expected prompt-bearing claude-cli://open URL (>2048 bytes) to be allowed")
	}
	if got := IsAllowedHarnessURL("claude://code/new?q=" + strings.Repeat("a", MaxPromptHarnessURLBytes)); got != "" {
		t.Fatalf("expected oversized claude://code/new URL (>%d bytes) to be rejected", MaxPromptHarnessURLBytes)
	}
	if got := IsAllowedHarnessURL("cursor://file/" + longPrompt); got != "" {
		t.Fatalf("expected non-prompt cursor:// URL (>2048 bytes) to be rejected")
	}
	if got := IsAllowedHarnessURL("claude://claude.ai/code/" + longPrompt); got != "" {
		t.Fatalf("expected non-prompt claude://claude.ai/code URL (>2048 bytes) to be rejected")
	}
}

func TestBuildClaudeDesktopLaunchURL(t *testing.T) {
	t.Parallel()
	u, tooLong := BuildClaudeDesktopLaunchURL("   ")
	if u != "claude://code/new" || tooLong {
		t.Fatalf("empty prompt = (%q, %v), want (claude://code/new, false)", u, tooLong)
	}
	u, tooLong = BuildClaudeDesktopLaunchURL("Fix tests\r\nCheck logs\x00 now")
	if tooLong || u != "claude://code/new?q=Fix%20tests%0ACheck%20logs%20now" {
		t.Fatalf("multiline prompt = (%q, %v)", u, tooLong)
	}
	if strings.Contains(u, "+") {
		t.Fatalf("expected %%20 spaces instead of '+': %q", u)
	}
	u, tooLong = BuildClaudeDesktopLaunchURL(strings.Repeat("word ", 1500))
	if !tooLong || u != "claude://code/new" {
		t.Fatalf("oversized prompt = (%q, %v), want (claude://code/new, true)", u, tooLong)
	}
}
