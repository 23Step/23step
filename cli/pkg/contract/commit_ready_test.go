package contract

import (
	"strings"
	"testing"
)

func TestParseCommitReadyText(t *testing.T) {
	cases := []struct {
		name       string
		input      string
		wantOK     bool
		wantReady  bool
		wantBranch string
	}{
		{
			name:      "bare tag",
			input:     "All tests pass and commit is clean.\n[commit-ready]",
			wantOK:    true,
			wantReady: true,
		},
		{
			name:       "tag with branch key",
			input:      "Committed cleanly [commit-ready: branch=feat/auth-flow]",
			wantOK:     true,
			wantReady:  true,
			wantBranch: "feat/auth-flow",
		},
		{
			name:       "tag with bare branch",
			input:      "[commit-ready: fix/session-timeout]",
			wantOK:     true,
			wantReady:  true,
			wantBranch: "fix/session-timeout",
		},
		{
			name:      "ready to merge alias",
			input:     "[ready-to-merge]",
			wantOK:    true,
			wantReady: true,
		},
		{
			name:      "explicit clear false",
			input:     "[commit-ready]\nActually tests failed [commit-ready: false]",
			wantOK:    true,
			wantReady: false,
		},
		{
			name:      "explicit shipped tag clears",
			input:     "[commit-ready: feat/x]\nPushed and merged [commit-merged]",
			wantOK:    true,
			wantReady: false,
		},
		{
			name:   "ignores system message instruction echo",
			input:  "<SYSTEM_MESSAGE>\n[23step Commit Ready]\nWhen ready include [commit-ready] (or [commit-ready: branch=<name>]).\n</SYSTEM_MESSAGE>",
			wantOK: false,
		},
		{
			name:   "ignores instruction line outside xml",
			input:  "When ready, include [commit-ready] (or [commit-ready: branch=<name>]) in your response.",
			wantOK: false,
		},
		{
			name:   "ignores placeholder angle brackets",
			input:  "[commit-ready: branch=<name>]",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig, ok := ParseCommitReadyText(tc.input)
			if ok != tc.wantOK {
				t.Fatalf("ParseCommitReadyText(%q) ok = %v, want %v (sig=%+v)", tc.input, ok, tc.wantOK, sig)
			}
			if !ok {
				return
			}
			if sig.Ready != tc.wantReady || sig.Branch != tc.wantBranch {
				t.Fatalf("ParseCommitReadyText(%q) = %+v, want ready=%v branch=%q", tc.input, sig, tc.wantReady, tc.wantBranch)
			}
		})
	}
}

func TestReduceCommitReadyEvents(t *testing.T) {
	evs := []TraceEvent{
		{Kind: "user_prompt", Text: "Please include [commit-ready]"},
		{Kind: "thought", Text: "Working on fix"},
	}
	if ready, _ := ReduceCommitReadyEvents(evs, ""); ready {
		t.Fatalf("user_prompt must not trigger commit_ready")
	}

	evs = append(evs, TraceEvent{Kind: "assistant_response", Text: "Done! [commit-ready: branch=feat/ready-btn]"})
	ready, branch := ReduceCommitReadyEvents(evs, "")
	if !ready || branch != "feat/ready-btn" {
		t.Fatalf("got (%v, %q), want (true, feat/ready-btn)", ready, branch)
	}

	if r2, b2 := ReduceCommitReadyEvents(evs, "[commit-shipped]"); r2 || b2 != "" {
		t.Fatalf("agentNote clear got (%v, %q), want (false, '')", r2, b2)
	}
}

func TestBuildCommitActionLinks(t *testing.T) {
	if got := BuildCommitActionLinks(false, "claude-agent-abc", "run-1", "claude", "macbook", "/repo", "feat/x", true); got.Ready || len(got.Options) != 0 {
		t.Fatalf("not ready must return empty links, got %+v", got)
	}
	if got := BuildCommitActionLinks(true, "claude-agent-abc", "run-1", "claude", "macbook", "/repo", "feat/x", false); got.Ready || len(got.Options) != 0 {
		t.Fatalf("not mine must return empty links, got %+v", got)
	}

	got := BuildCommitActionLinks(true, "claude-agent-abc", "run-1", "claude", "macbook.local", "/repo", "feat/x", true)
	if !got.Ready || got.Branch != "feat/x" || len(got.Options) != 3 {
		t.Fatalf("unexpected links: %+v", got)
	}
	wantLabels := []string{"Push commit", "Create PR", "Push and Merge"}
	wantPresets := []string{"preset=push_commit", "preset=create_pr", "preset=push_and_merge"}
	for i, opt := range got.Options {
		if opt.Label != wantLabels[i] {
			t.Fatalf("option %d label = %q, want %q", i, opt.Label, wantLabels[i])
		}
		if !strings.Contains(opt.Href, "session=claude-agent-abc") || !strings.Contains(opt.Href, wantPresets[i]) || !strings.Contains(opt.Href, "branch=feat%2Fx") {
			t.Fatalf("option %d href = %q", i, opt.Href)
		}
	}

	prompt := CommitActionPrompt(CommitActionCreatePR, "feat/x")
	if !strings.Contains(prompt, "branch feat/x") || !strings.Contains(prompt, "pull request") {
		t.Fatalf("unexpected prompt: %q", prompt)
	}
}
