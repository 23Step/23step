package reconcile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClaudeReconcileExtractsThinkingLevel(t *testing.T) {
	sess := parseClaudeLines(t, time.Minute,
		`{"type":"user","sessionId":"s1","uuid":"u1","timestamp":"2026-12-06T22:00:00Z","message":{"role":"user","content":"Check auth"}}`,
		`{"type":"assistant","sessionId":"s1","uuid":"a1","timestamp":"2026-12-06T22:00:02Z","effort":"medium","perTurnEffort":"medium","message":{"id":"m1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"Done."}]}}`,
	)
	if got := sess.Runs[0].ThinkingLevel; got != "medium" {
		t.Fatalf("claude perTurnEffort: got ThinkingLevel=%q, want %q", got, "medium")
	}

	sessDisabled := parseClaudeLines(t, time.Minute,
		`{"type":"user","sessionId":"s2","uuid":"u1","timestamp":"2026-12-06T22:00:00Z","thinkingMetadata":{"disabled":true},"message":{"role":"user","content":"Quick question"}}`,
		`{"type":"assistant","sessionId":"s2","uuid":"a1","timestamp":"2026-12-06T22:00:02Z","message":{"id":"m1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"Yes."}]}}`,
	)
	if got := sessDisabled.Runs[0].ThinkingLevel; got != "low" {
		t.Fatalf("claude thinkingMetadata disabled: got ThinkingLevel=%q, want %q", got, "low")
	}

	sessBudget := parseClaudeLines(t, time.Minute,
		`{"type":"user","sessionId":"s3","uuid":"u1","timestamp":"2026-12-06T22:00:00Z","thinkingMetadata":{"maxThinkingTokens":31999},"message":{"role":"user","content":"Deep audit"}}`,
		`{"type":"assistant","sessionId":"s3","uuid":"a1","timestamp":"2026-12-06T22:00:02Z","message":{"id":"m1","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"Done."}]}}`,
	)
	if got := sessBudget.Runs[0].ThinkingLevel; got != "high" {
		t.Fatalf("claude thinkingMetadata budget: got ThinkingLevel=%q, want %q", got, "high")
	}
}

func TestCodexReconcileExtractsThinkingLevel(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	// 1. Explicit turn_context effort + collaboration_mode.settings.reasoning_effort across turns.
	rollout := filepath.Join(dir, "rollout-2026-12-06T22-00-00-01a239b2-75bc-76e1-a4b0-29b75a86cd44.jsonl")
	lines := []string{
		`{"type":"session_meta","timestamp":"2026-12-06T22:00:00Z","payload":{"id":"01a239b2-75bc-76e1-a4b0-29b75a86cd44","cwd":"/repo"}}`,
		`{"type":"turn_context","timestamp":"2026-12-06T22:00:01Z","payload":{"turn_id":"t1","model":"gpt-6-luna","collaboration_mode":{"mode":"default","settings":{"model":"gpt-6-luna","reasoning_effort":"xhigh"}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T22:00:02Z","payload":{"type":"user_message","turn_id":"t1","message":"Deep review"}}`,
		`{"type":"response_item","timestamp":"2026-12-06T22:00:04Z","payload":{"type":"message","role":"assistant","id":"m1","content":[{"type":"output_text","text":"Looks good."}]}}`,
		`{"type":"turn_context","timestamp":"2026-12-06T22:01:00Z","payload":{"turn_id":"t2","model":"gpt-6-luna","effort":"low"}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T22:01:01Z","payload":{"type":"user_message","turn_id":"t2","message":"Quick follow-up"}}`,
		`{"type":"response_item","timestamp":"2026-12-06T22:01:02Z","payload":{"type":"message","role":"assistant","id":"m2","content":[{"type":"output_text","text":"Sure."}]}}`,
	}
	if err := os.WriteFile(rollout, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess, ok := parseCodexSessionFile(rollout, nil, map[string]gitMeta{}, now)
	if !ok || len(sess.Runs) != 2 {
		t.Fatalf("expected 2 codex runs, got ok=%v len=%d", ok, len(sess.Runs))
	}
	if sess.Runs[0].ThinkingLevel != "high" {
		t.Fatalf("turn 1 ThinkingLevel=%q, want %q", sess.Runs[0].ThinkingLevel, "high")
	}
	if sess.Runs[1].ThinkingLevel != "low" {
		t.Fatalf("turn 2 ThinkingLevel=%q, want %q", sess.Runs[1].ThinkingLevel, "low")
	}

	// 2. Fallback to state_*.sqlite codexThreadMeta.ReasoningEffort when turn_context omits effort.
	rollout2 := filepath.Join(dir, "rollout-2026-12-06T22-02-00-01a239b2-75bc-76e1-a4b0-29b75a86cd55.jsonl")
	lines2 := []string{
		`{"type":"session_meta","timestamp":"2026-12-06T22:02:00Z","payload":{"id":"01a239b2-75bc-76e1-a4b0-29b75a86cd55","cwd":"/repo"}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T22:02:01Z","payload":{"type":"user_message","turn_id":"t1","message":"Early prompt"}}`,
	}
	if err := os.WriteFile(rollout2, []byte(strings.Join(lines2, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	meta := map[string]*codexThreadMeta{
		"01a239b2-75bc-76e1-a4b0-29b75a86cd55": {
			ID:              "01a239b2-75bc-76e1-a4b0-29b75a86cd55",
			Model:           "gpt-6-luna",
			ReasoningEffort: "high",
		},
	}
	sess2, ok := parseCodexSessionFile(rollout2, meta, map[string]gitMeta{}, now)
	if !ok || len(sess2.Runs) != 1 || sess2.Runs[0].ThinkingLevel != "high" {
		t.Fatalf("codex SQLite fallback: ok=%v runs=%+v", ok, sess2.Runs)
	}
}
