package reconcile

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestGrokTranscriptAttachesEveryReplyToThePrecedingPrompt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	// Real Grok Bot sand-client-persistence schema:
	// - Human prompts are kind="message", role="user" (id="t<N>u", clientNonce).
	// - Bot replies are kind="send-message", message.type="text" (id="t<N>s<M>"),
	//   sharing req-1 initially and sometimes emitting follow-ups with a fresh requestId.
	// - File order may not match timestamp order.
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				{"id": "t0u", "kind": "message", "role": "user", "seq": 1, "timestampMs": int64(1_000),
					"clientNonce": "n-1", "requestId": "req-1", "content": "Fix the flaky checkout test"},
				{"id": "echo", "kind": "message", "seq": 2, "timestampMs": int64(1_005), "requestId": "req-1", "role": "user",
					"fromAgent": map[string]any{"id": "bot", "name": "Grok"},
					"content":   "Fix the flaky checkout test"},
				{"id": "t1u", "kind": "message", "role": "user", "seq": 6, "timestampMs": int64(120_000),
					"clientNonce": "n-2", "requestId": "req-2", "content": "Now ship it"},
				{"id": "t0s1", "kind": "send-message", "seq": 9, "timestampMs": int64(25_000), "requestId": "req-1b",
					"message": map[string]any{"type": "text", "content": "I queued a rerun."}},
				{"id": "t0s0", "kind": "send-message", "seq": 3, "timestampMs": int64(5_000), "requestId": "req-1",
					"message": map[string]any{"type": "text", "content": "Looking at the checkout spec."}},
				{"id": "t0s2", "kind": "send-message", "seq": 5, "timestampMs": int64(45_000), "requestId": "req-1c",
					"message": map[string]any{"type": "text", "content": "The suite is green now."}},
				{"id": "t1s0", "kind": "send-message", "seq": 7, "timestampMs": int64(126_000), "requestId": "req-2",
					"message": map[string]any{"type": "text", "content": "Shipped in PR #42."}},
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
	now := time.UnixMilli(130_000).UTC() // Only 4s after last reply -> must ALREADY be idle & finalized!
	sess, _, _, ok := parseGrokTranscriptBlob(path, "conv-1", now, grokRosterMeta{Name: "23step"}, false, now)
	if !ok {
		t.Fatal("expected a session")
	}
	if !sess.Idle {
		t.Fatalf("expected session to be idle immediately after non-streaming send-message reply")
	}
	if len(sess.Runs) != 2 {
		t.Fatalf("agent replies opened extra prompt runs: %+v", sess.Runs)
	}
	if sess.Runs[0].Prompt != "Fix the flaky checkout test" || sess.Runs[1].Prompt != "Now ship it" {
		t.Fatalf("prompts = %q / %q", sess.Runs[0].Prompt, sess.Runs[1].Prompt)
	}
	if sess.Runs[0].IsBackground || sess.Runs[1].IsBackground {
		t.Fatalf("human turns should be foreground: %+v", sess.Runs)
	}
	// First run must finalize at its own last reply (45_000ms), NOT the next prompt (120_000ms).
	if sess.Runs[0].FinalizedAt != time.UnixMilli(45_000).UTC().Format(time.RFC3339Nano) {
		t.Fatalf("run 0 finalized_at = %q, want 45s mark", sess.Runs[0].FinalizedAt)
	}
	if !sess.Runs[1].Finalized {
		t.Fatalf("latest completed turn must be finalized immediately, got %+v", sess.Runs[1])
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
}

func TestGrokTranscriptScheduledAutonomousBatchIsBackgroundAndNeverUserPrompt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	// Matches X Connector `tbs*` scheduled batches: all send-message entries share one requestId.
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				{"id": "tbs3280", "kind": "send-message", "seq": 3280, "timestampMs": int64(1_700_000_000_000),
					"requestId": "batch-1", "message": map[string]any{"type": "text", "content": "Drafting the 03:13 Warsaw batch now."}},
				{"id": "tbs3281", "kind": "send-message", "seq": 3281, "timestampMs": int64(1_700_000_040_000),
					"requestId": "batch-1", "message": map[string]any{"type": "text", "content": "Reply 1 to @alice"}},
				{"id": "tbs3282", "kind": "send-message", "seq": 3282, "timestampMs": int64(1_700_000_052_000),
					"requestId": "batch-1", "message": map[string]any{"type": "text", "content": "Reply 2 to @bob"}},
				// Next hourly batch under a new requestId:
				{"id": "tbs3291", "kind": "send-message", "seq": 3291, "timestampMs": int64(1_700_003_600_000),
					"requestId": "batch-2", "message": map[string]any{"type": "text", "content": "Drafting the 04:13 Warsaw batch now."}},
			},
		},
	}
	buf, _ := json.Marshal(raw)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_700_003_605_000).UTC()
	sess, _, _, ok := parseGrokTranscriptBlob(path, "x-connector", now, grokRosterMeta{Name: "X Connector"}, false, now)
	if !ok {
		t.Fatal("expected session")
	}
	if !sess.Idle {
		t.Fatalf("autonomous batch must be idle/finalized, not stuck running in live widget")
	}
	if len(sess.Runs) != 2 {
		t.Fatalf("expected 2 scheduled batch runs, got %d: %+v", len(sess.Runs), sess.Runs)
	}
	for i, rr := range sess.Runs {
		if !rr.IsBackground || rr.BackgroundKind != "schedule" {
			t.Fatalf("run %d expected background schedule, got bg=%v kind=%q", i, rr.IsBackground, rr.BackgroundKind)
		}
		if !rr.Finalized {
			t.Fatalf("run %d must be finalized", i)
		}
		for _, st := range rr.Steps {
			if st.Kind == "user_prompt" {
				t.Fatalf("autonomous bot batch must never emit fake user_prompt step: %+v", st)
			}
		}
	}
	if len(sess.Runs[0].Steps) != 3 {
		t.Fatalf("batch 1 expected all 3 assistant_response steps (none dropped), got %d: %+v", len(sess.Runs[0].Steps), sess.Runs[0].Steps)
	}
}

func TestGrokTranscriptStaleBlobMtimeDoesNotResurrectOldChat(t *testing.T) {
	baseDir := t.TempDir()
	now := time.Now().UTC()
	oldTs := now.Add(-6 * 24 * time.Hour)
	blob := map[string]any{
		"schemaVersion": 1,
		"value": map[string]any{
			"persistedAt": now.UnixMilli(), // App re-persisted blob on click/sync!
			"entries": []map[string]any{
				{"id": "t0u", "kind": "message", "role": "user", "seq": 1, "timestampMs": oldTs.UnixMilli(),
					"clientNonce": "n-old", "requestId": "req-old", "content": "Old unanswered prompt"},
			},
		},
	}
	raw, _ := json.Marshal(blob)
	key := "sand.client.slice.account.acct1.transcript.replicas.old-conv-1"
	fname := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(key))) + ".blob"
	p := filepath.Join(baseDir, fname)
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Direct parse must treat the 6-day-old entry as idle & finalized despite fresh file mtime.
	sess, _, lastEntry, ok := parseGrokTranscriptBlob(p, "old-conv-1", now, grokRosterMeta{}, true, now)
	if !ok {
		t.Fatal("expected parse ok")
	}
	if !sess.Idle || !sess.Runs[0].Finalized {
		t.Fatalf("6-day-old chat with fresh mtime must be idle & finalized, got idle=%v fin=%v", sess.Idle, sess.Runs[0].Finalized)
	}
	if lastEntry.After(now.Add(-5 * 24 * time.Hour)) {
		t.Fatalf("unexpected lastEntryTime %v", lastEntry)
	}

	// Unforced collection must skip the untouched 6-day-old blob entirely.
	list, ok := collectGrokBotSessions(context.Background(), Options{Hermetic: true, GrokBotDir: baseDir}, now.Add(-20*time.Minute), nil)
	if !ok {
		t.Fatal("expected store healthy")
	}
	if len(list) != 0 {
		t.Fatalf("expected stale untouched blob to be skipped, got %d sessions", len(list))
	}

	// Forced collection (when an open server run exists) must still emit it as idle=true to close the open run.
	forced, ok := collectGrokBotSessions(context.Background(), Options{Hermetic: true, GrokBotDir: baseDir}, now.Add(-20*time.Minute), map[string]bool{"old-conv-1": true})
	if !ok || len(forced) != 1 || !forced[0].Idle {
		t.Fatalf("forced stale conv must emit idle=true, got %+v", forced)
	}
}

func TestGrokTranscriptPendingPromptBoundsLiveness(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	promptAt := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				{"id": "t0u", "kind": "message", "role": "user", "seq": 1, "timestampMs": promptAt.UnixMilli(),
					"clientNonce": "n1", "requestId": "req-live", "content": "Check deploys"},
			},
		},
	}
	buf, _ := json.Marshal(raw)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}

	// 15s after prompt -> genuinely awaiting reply (live).
	s1, _, _, ok := parseGrokTranscriptBlob(path, "conv-live", promptAt.Add(15*time.Second), grokRosterMeta{}, false, promptAt.Add(15*time.Second))
	if !ok || s1.Idle || s1.Runs[0].Finalized {
		t.Fatalf("expected live run 15s after prompt, got idle=%v fin=%v", s1.Idle, s1.Runs[0].Finalized)
	}

	// 2m after prompt with no reply and no inflight exec -> auto-finalized (never stuck 5m!).
	s2, _, _, ok := parseGrokTranscriptBlob(path, "conv-live", promptAt.Add(2*time.Minute), grokRosterMeta{}, false, promptAt.Add(2*time.Minute))
	if !ok || !s2.Idle || !s2.Runs[0].Finalized {
		t.Fatalf("expected auto-finalized after pending reply window, got idle=%v fin=%v", s2.Idle, s2.Runs[0].Finalized)
	}
}

func TestGrokTranscriptParsesAllLocalToolApprovalAndSubagentCards(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	base := int64(1_796_000_000_000)
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				{"id": "t0ua0", "kind": "user-attachment", "seq": 1, "timestampMs": base, "file_name": "screenshot.png"},
				{"id": "t0u", "kind": "message", "role": "user", "seq": 2, "timestampMs": base,
					"clientNonce": "n0", "requestId": "r0", "content": "Check MCP config and fix the release workflow"},
				{"id": "t0s0", "kind": "send-message", "seq": 3, "timestampMs": base + 2_000, "requestId": "r0",
					"message": map[string]any{
						"type": "local-tool-permission",
						"ask": map[string]any{
							"requestId": "ask-1", "action": "run-command", "target": "ls -la ~/.cursor/mcp.json", "status": "allowed",
						},
					}},
				{"id": "t0s1", "kind": "send-message", "seq": 4, "timestampMs": base + 5_000, "requestId": "r0",
					"message": map[string]any{
						"type": "auto-review-approval",
						"approval": map[string]any{
							"requestId": "ar-1", "surface": "computer", "summary": "Run script in Grok Bot browser",
							"command": "async (page) => { await page.click('button'); }", "status": "approved",
						},
					}},
				{"id": "t0s2", "kind": "send-message", "seq": 5, "timestampMs": base + 6_000, "requestId": "r0",
					"message": map[string]any{
						"type": "auto-review-approval",
						"approval": map[string]any{
							"requestId": "ar-2", "surface": "mcp", "summary": "Draft reply on X", "status": "approved",
							"summaryCopy": map[string]any{"kind": "mcp", "params": map[string]any{"serverDisplayName": "X"}},
						},
					}},
				{"id": "t0s3", "kind": "send-message", "seq": 6, "timestampMs": base + 7_000, "requestId": "r0",
					"message": map[string]any{
						"type":       "mobile-tool-permission",
						"permission": map[string]any{"toolId": "device_get_location", "machineLabel": "mac-1.home", "status": "granted"},
					}},
				{"id": "t0s4", "kind": "send-message", "seq": 7, "timestampMs": base + 8_000, "requestId": "r0",
					"respondedValue": "Use PR workflow",
					"message": map[string]any{
						"type":   "widget",
						"widget": map[string]any{"prompt": "How should releases update Homebrew?"},
					}},
				{"id": "t0s5", "kind": "send-message", "seq": 8, "timestampMs": base + 9_000, "requestId": "r0",
					"message": map[string]any{"type": "cursor-agent", "bcId": "bc-1", "title": "Fix flake"}},
				{"id": "agent-outbound-1", "kind": "message", "role": "assistant", "seq": 9, "timestampMs": base + 10_000, "requestId": "r0",
					"toAgent": map[string]any{"id": "bc-1", "name": "Release workflow fixer"},
					"content": "Update Homebrew via PR"},
				{"id": "event-1", "kind": "event", "seq": 10, "timestampMs": base + 11_000, "requestId": "r0",
					"event": map[string]any{"type": "automation-changed", "action": "created", "automationName": "Daily check"}},
				{"id": "t0s6", "kind": "send-message", "seq": 11, "timestampMs": base + 12_000, "requestId": "r0",
					"secretProvided": true,
					"message": map[string]any{
						"type":          "secret-request",
						"secretRequest": map[string]any{"label": "23step dev key", "target": map[string]any{"name": "STEP23_DEV_KEY"}},
					}},
				{"id": "t0s7", "kind": "send-message", "seq": 12, "timestampMs": base + 13_000, "requestId": "r0",
					"message": map[string]any{
						"type":  "email-draft",
						"draft": map[string]any{"to": []string{"team@example.com"}, "subject": "Release update"},
					}},
				{"id": "t0s8", "kind": "send-message", "seq": 13, "timestampMs": base + 14_000, "requestId": "r0",
					"message": map[string]any{"type": "text", "content": "All set."}},
			},
		},
	}
	buf, _ := json.Marshal(raw)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(base + 20_000).UTC()
	sess, clouds, _, ok := parseGrokTranscriptBlob(path, "conv-tools", now, grokRosterMeta{}, false, now)
	if !ok || len(clouds) != 1 || clouds[0] != "bc-1" {
		t.Fatalf("clouds=%#v ok=%v", clouds, ok)
	}
	if len(sess.Runs) != 1 {
		t.Fatalf("expected 1 run, got %d: %+v", len(sess.Runs), sess.Runs)
	}
	byTool := map[string]contract.ReconcileStep{}
	for _, st := range sess.Runs[0].Steps {
		if st.ToolName != "" {
			byTool[st.ToolName] = st
		}
	}
	checks := []struct {
		tool     string
		wantKind string
		wantArg  string
		wantRes  string
		wantSt   string
	}{
		{"user_attachment", "tool_call", "screenshot.png", "", "ok"},
		{"local_shell", "tool_call", "ls -la ~/.cursor/mcp.json", "allowed", "ok"},
		{"computer_use", "tool_call", "async (page) =>", "approved", "ok"},
		{"mcp:x", "tool_call", "Draft reply on X", "approved", "ok"},
		{"device_get_location", "tool_call", "mac-1.home", "granted", "ok"},
		{"ask_user_widget", "tool_call", "How should releases update Homebrew?", "Use PR workflow", "ok"},
		{"cursor_cloud_agent", "subagent", "bc-1", "", ""},
		{"send_agent_message", "subagent", "Release workflow fixer", "", ""},
		{"automation_changed", "tool_call", "created: Daily check", "", "ok"},
		{"secret_request", "tool_call", "23step dev key (STEP23_DEV_KEY)", "provided", "ok"},
		{"email_draft", "tool_call", "To: team@example.com | Subject: Release update", "", "ok"},
	}
	for _, c := range checks {
		st, found := byTool[c.tool]
		if !found {
			t.Fatalf("missing tool step %q in %+v", c.tool, sess.Runs[0].Steps)
		}
		if st.Kind != c.wantKind {
			t.Errorf("%s kind = %q, want %q", c.tool, st.Kind, c.wantKind)
		}
		if !strings.Contains(st.Args, c.wantArg) {
			t.Errorf("%s args = %q, want substring %q", c.tool, st.Args, c.wantArg)
		}
		if c.wantRes != "" && st.Result != c.wantRes {
			t.Errorf("%s result = %q, want %q", c.tool, st.Result, c.wantRes)
		}
		if c.wantSt != "" && st.Status != c.wantSt {
			t.Errorf("%s status = %q, want %q", c.tool, st.Status, c.wantSt)
		}
	}
}

func TestGrokTranscriptHourlyAutomationAfterHumanTurnSeparatesIntoBackground(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	t0 := time.Date(2026, 12, 9, 0, 17, 21, 0, time.UTC).UnixMilli()
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				{"id": "t144u", "kind": "message", "role": "user", "seq": 1, "timestampMs": t0,
					"clientNonce": "n1", "requestId": "req-human", "content": "Send it"},
				{"id": "t144s1217", "kind": "send-message", "seq": 2, "timestampMs": t0 + 5_000,
					"requestId": "req-human", "message": map[string]any{"type": "text", "content": "Sending it now."}},
				{"id": "t144s1219", "kind": "send-message", "seq": 3, "timestampMs": t0 + 39_000,
					"requestId": "req-followup", "message": map[string]any{"type": "text", "content": "Your reply went out."}},
				// 45 minutes later: hourly automation posts a comment (approval card + reply across requestIds)
				{"id": "ar-abc", "kind": "send-message", "seq": 4, "timestampMs": t0 + 45*60*1000,
					"requestId": "req-ar", "message": map[string]any{
						"type":     "auto-review-approval",
						"approval": map[string]any{"surface": "computer", "summary": "Post LinkedIn comment", "status": "approved"},
					}},
				{"id": "t144s1220", "kind": "send-message", "seq": 5, "timestampMs": t0 + 45*60*1000 + 30_000,
					"requestId": "req-cron", "message": map[string]any{"type": "text", "content": "Your LinkedIn comment went up."}},
			},
		},
	}
	buf, _ := json.Marshal(raw)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(t0 + 46*60*1000).UTC()
	sess, _, _, ok := parseGrokTranscriptBlob(path, "cmo", now, grokRosterMeta{Name: "CMO"}, false, now)
	if !ok {
		t.Fatal("expected session")
	}
	if len(sess.Runs) != 2 {
		t.Fatalf("expected 2 runs (1 human + 1 scheduled automation), got %d: %+v", len(sess.Runs), sess.Runs)
	}
	if sess.Runs[0].IsBackground || sess.Runs[0].Prompt != "Send it" || len(sess.Runs[0].Steps) != 3 {
		t.Fatalf("human turn mismatch: %+v", sess.Runs[0])
	}
	if !sess.Runs[1].IsBackground || len(sess.Runs[1].Steps) != 2 {
		t.Fatalf("cron turn should combine approval card + reply in 1 background run: %+v", sess.Runs[1])
	}
	if sess.Runs[1].Steps[0].Kind != "tool_call" || sess.Runs[1].Steps[1].Kind != "assistant_response" {
		t.Fatalf("unexpected cron turn steps: %+v", sess.Runs[1].Steps)
	}
}

func TestGrokTranscriptToleratesObjectCloudAgentWakeStringSuppressedAndMalformedEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	t0 := time.Date(2026, 12, 10, 1, 54, 2, 0, time.UTC).UnixMilli()
	raw := map[string]any{
		"value": map[string]any{
			"entries": []map[string]any{
				// Malformed seq type on one entry must not drop the conversation.
				{"id": "bad", "kind": "notice", "seq": "not-an-int", "timestampMs": t0 - 10_000},
				// Real Grok Bot schema: cloudAgentWake is a dict and suppressed is a string!
				{"id": "agent-inbound-1", "kind": "message", "role": "user", "seq": 282, "timestampMs": t0,
					"requestId": "req-wake", "fromAgent": map[string]any{"id": "bc-1", "name": "Release PR"},
					"cloudAgentWake": map[string]any{"bcId": "bc-1", "reason": "ci_passed"},
					"suppressed":     "none",
					"content":        "All 16 checks on PR #128 passed."},
				{"id": "t47s6", "kind": "send-message", "seq": 284, "timestampMs": t0 + 10_000,
					"requestId": "req-wake", "message": map[string]any{"type": "text", "content": "All 16 checks passed and PR #128 is ready."}},
			},
		},
	}
	buf, _ := json.Marshal(raw)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(t0 + 20_000).UTC()
	sess, _, _, ok := parseGrokTranscriptBlob(path, "23step-bot", now, grokRosterMeta{Name: "23step"}, false, now)
	if !ok {
		t.Fatal("expected transcript with object cloudAgentWake & string suppressed to parse")
	}
	if len(sess.Runs) != 1 || !sess.Runs[0].IsBackground || sess.Runs[0].BackgroundKind != "subagent" {
		t.Fatalf("unexpected runs: %+v", sess.Runs)
	}
	if len(sess.Runs[0].Steps) != 2 || sess.Runs[0].Steps[0].ToolName != "cloud_agent_wakeup" || sess.Runs[0].Steps[1].Kind != "assistant_response" {
		t.Fatalf("unexpected steps: %+v", sess.Runs[0].Steps)
	}
}
