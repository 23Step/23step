package reconcile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/23Step/23step-client/cli/internal/contract"
)

func TestGrokTranscriptAttachesEveryReplyToThePrecedingPrompt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	// File order is not timestamp order. The reply stamped at 2500 is written
	// after the next prompt, and must still land on the first turn.
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				{"id": "p1", "kind": "send-message", "seq": 1, "timestampMs": int64(1_000), "requestId": "req-1",
					"message": map[string]any{"type": "text", "content": "Fix the flaky checkout test"}},
				{"id": "echo", "kind": "message", "seq": 2, "timestampMs": int64(1_005), "requestId": "req-1", "role": "user",
					"fromAgent": map[string]any{"id": "bot", "name": "Grok"},
					"content":   "Fix the flaky checkout test"},
				{"id": "p2", "kind": "send-message", "seq": 4, "timestampMs": int64(4_000), "requestId": "req-2",
					"message": map[string]any{"type": "text", "content": "Now ship it"}},
				{"id": "late-file", "kind": "message", "seq": 9, "timestampMs": int64(2_500), "role": "user",
					"fromAgent": map[string]any{"name": "Grok"},
					"content":   "I queued a rerun."},
				{"id": "a1", "kind": "message", "seq": 3, "timestampMs": int64(2_000), "role": "assistant",
					"content": "Looking at the checkout spec."},
				{"id": "bot-send", "kind": "send-message", "seq": 5, "timestampMs": int64(3_000),
					"fromAgent": map[string]any{"name": "Grok"},
					"message":   map[string]any{"type": "text", "role": "assistant", "content": "The suite is green now."}},
			},
		},
	}
	buf, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(10_000).UTC()
	sess, _, ok := parseGrokTranscriptBlob(path, "conv-1", now, grokRosterMeta{}, false, now)
	if !ok {
		t.Fatal("expected a session")
	}
	if len(sess.Runs) != 2 {
		t.Fatalf("agent replies opened extra prompt runs: %+v", sess.Runs)
	}
	if sess.Runs[0].Prompt != "Fix the flaky checkout test" || sess.Runs[1].Prompt != "Now ship it" {
		t.Fatalf("prompts = %q / %q", sess.Runs[0].Prompt, sess.Runs[1].Prompt)
	}
	var replies []string
	for _, st := range sess.Runs[0].Steps {
		if st.Kind == "assistant_response" {
			replies = append(replies, st.Text)
		}
		if st.Kind == "user_prompt" && st.Text != sess.Runs[0].Prompt {
			t.Fatalf("agent text stored as a prompt step: %+v", st)
		}
	}
	want := []string{"Looking at the checkout spec.", "I queued a rerun.", "The suite is green now."}
	if len(replies) != len(want) {
		t.Fatalf("replies = %#v", replies)
	}
	for i := range want {
		if replies[i] != want[i] {
			t.Fatalf("reply %d = %q, want %q (all %#v)", i, replies[i], want[i], replies)
		}
	}
	if len(sess.Runs[1].Steps) != 1 || sess.Runs[1].Steps[0].Kind != "user_prompt" {
		t.Fatalf("second turn picked up a reply: %+v", sess.Runs[1].Steps)
	}
}

func TestGrokTranscriptKeepsCloudAgentCards(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				{"id": "p", "kind": "send-message", "seq": 1, "timestampMs": int64(1_000),
					"message": map[string]any{"type": "text", "content": "Spawn a fixer"}},
				{"id": "c", "kind": "send-message", "seq": 2, "timestampMs": int64(2_000),
					"message": map[string]any{"type": "cursor-agent", "bcId": "bc-1", "title": "Fix flake"}},
			},
		},
	}
	buf, _ := json.Marshal(raw)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(5_000).UTC()
	sess, clouds, ok := parseGrokTranscriptBlob(path, "conv-cloud", now, grokRosterMeta{}, false, now)
	if !ok || len(clouds) != 1 || clouds[0] != "bc-1" {
		t.Fatalf("clouds = %#v ok=%v", clouds, ok)
	}
	if len(sess.Runs) != 1 || sess.Runs[0].Prompt != "Spawn a fixer" {
		t.Fatalf("run: %+v", sess.Runs)
	}
	var saw contract.ReconcileStep
	for _, st := range sess.Runs[0].Steps {
		if st.Kind == "subagent" {
			saw = st
		}
	}
	if saw.ToolName != "cursor_cloud_agent" {
		t.Fatalf("missing cloud card: %+v", sess.Runs[0].Steps)
	}
}
