package reconcile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step-client/cli/internal/contract"
)

const (
	clPrompt = `{"type":"user","sessionId":"s1","uuid":"u1","timestamp":"2026-11-22T20:00:00Z","message":{"role":"user","content":"Run the suite"}}`
	clTool   = `{"type":"assistant","sessionId":"s1","uuid":"a1","timestamp":"2026-11-22T20:00:02Z","message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./..."}}]}}`
	clResult = `{"type":"user","sessionId":"s1","uuid":"u2","timestamp":"2026-11-22T20:00:04Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
	clQuoted = `{"type":"user","sessionId":"s1","uuid":"u2","timestamp":"2026-11-22T20:00:04Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"if s == \"[Request interrupted by user]\" {\n\treturn\n}"}]}}`
	clEnd    = `{"type":"assistant","sessionId":"s1","uuid":"a2","timestamp":"2026-11-22T20:00:06Z","message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Done."}]}}`
	clNoStop = `{"type":"assistant","sessionId":"s1","uuid":"a2","timestamp":"2026-11-22T20:00:06Z","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"Done."}]}}`
	clStop   = `{"type":"user","sessionId":"s1","uuid":"u3","timestamp":"2026-11-22T20:00:06Z","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`
	clNext   = `{"type":"user","sessionId":"s1","uuid":"u4","timestamp":"2026-11-22T20:01:00Z","message":{"role":"user","content":"Try again"}}`
)

func parseClaudeLines(t *testing.T, quiet time.Duration, lines ...string) contract.ReconcileSession {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(path, now.Add(-quiet), now.Add(-quiet)); err != nil {
		t.Fatal(err)
	}
	sess, ok := parseClaudeSessionFile(path, dir, nil, map[string]gitMeta{}, now)
	if !ok || len(sess.Runs) == 0 {
		t.Fatalf("no session from %v", lines)
	}
	return sess
}

func TestClaudeIdleWaitsForOutstandingWork(t *testing.T) {
	cases := []struct {
		name   string
		quiet  time.Duration
		lines  []string
		idle   bool
		killed bool
	}{
		{"tool running", 10 * time.Minute, []string{clPrompt, clTool}, false, false},
		{"tool abandoned", 31 * time.Minute, []string{clPrompt, clTool}, true, false},
		{"model thinking after a result", 10 * time.Minute, []string{clPrompt, clTool, clResult}, false, false},
		{"model thinking after the prompt", 10 * time.Minute, []string{clPrompt}, false, false},
		{"turn ended", time.Second, []string{clPrompt, clTool, clResult, clEnd}, true, false},
		{"reply without a stop reason", 3 * time.Minute, []string{clPrompt, clNoStop}, true, false},
		{"reply without a stop reason, recent", time.Minute, []string{clPrompt, clNoStop}, false, false},
		{"interrupted", time.Second, []string{clPrompt, clTool, clStop}, true, true},
		{"next turn after an interrupt", time.Second, []string{clPrompt, clTool, clStop, clNext}, false, false},
		{"marker quoted in tool output", time.Second, []string{clPrompt, clTool, clQuoted}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := parseClaudeLines(t, tc.quiet, tc.lines...)
			last := sess.Runs[len(sess.Runs)-1]
			if sess.Idle != tc.idle || last.Finalized != tc.idle || last.Killed != tc.killed {
				t.Fatalf("idle=%v finalized=%v killed=%v, want idle=%v killed=%v", sess.Idle, last.Finalized, last.Killed, tc.idle, tc.killed)
			}
		})
	}
}
