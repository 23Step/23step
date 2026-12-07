package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/reconcile"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestAntigravityPromptMentionsAndFullTranscriptReconcile(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	stateRoot := t.TempDir()
	brainDir := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_AGY_SUMMARY_DB=none",
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=5",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_BG_WATCHER=1",
	}
	runHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}

	// 1. Live Antigravity PreInvocation where lastUserInput lacks <ADDITIONAL_METADATA>,
	// while transcript_full.jsonl has the @[ITEM] [Link] metadata block.
	convLive := "ef422af1-live-mention"
	logsLive := filepath.Join(brainDir, convLive, ".system_generated", "logs")
	if err := os.MkdirAll(logsLive, 0o755); err != nil {
		t.Fatal(err)
	}
	rawWithMeta := "<USER_REQUEST>\nReview @[23step.com#74:Add /docs developer reference and retire the setup wizard] from codex and fix tests\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-11-23T18:48:56+01:00.\n\nThe user has mentioned some items in the form @[ITEM]. Here is extra information about the items that were mentioned by the user, in the order that they appear:\n\n@[23step.com#74:Add /docs developer reference and retire the setup wizard] is a [Link]:\nURL: https://github.com/KonradJanica/23step.com/pull/74\nTitle: Add /docs developer reference and retire the setup wizard\nProvider: github\nDescription:\n## What changed\n</ADDITIONAL_METADATA>"
	step0JSON, _ := json.Marshal(map[string]any{
		"step_index": 0,
		"source":     "USER_EXPLICIT",
		"type":       "USER_INPUT",
		"status":     "DONE",
		"created_at": "2026-11-23T17:48:56Z",
		"content":    rawWithMeta,
	})
	tpLiveFull := filepath.Join(logsLive, "transcript_full.jsonl")
	if err := os.WriteFile(tpLiveFull, append(step0JSON, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsLive, "transcript.jsonl"), append(step0JSON, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	bareLastUserInput := "<USER_REQUEST>\nReview @[23step.com#74:Add /docs developer reference and retire the setup wizard] from codex and fix tests\n</USER_REQUEST>"
	runHook(`{"hookEventName":"PreInvocation","conversationId":` + strconv.Quote(convLive) + `,"invocationNum":1,"lastUserInput":` + strconv.Quote(bareLastUserInput) + `,"transcriptPath":` + strconv.Quote(filepath.ToSlash(tpLiveFull)) + `}`)
	// Second PreInvocation in same turn must not create a second run or duplicate user_prompt.
	runHook(`{"hookEventName":"PreInvocation","conversationId":` + strconv.Quote(convLive) + `,"invocationNum":2,"lastUserInput":` + strconv.Quote(bareLastUserInput) + `,"transcriptPath":` + strconv.Quote(filepath.ToSlash(tpLiveFull)) + `}`)

	wantPrompt := "Review [23step.com#74: Add /docs developer reference and retire the setup wizard](https://github.com/KonradJanica/23step.com/pull/74) from codex and fix tests"
	liveRuns, err := srv.accounts.ListSteps(ctx, ownerP, tenant.StepFilter{SessionID: "gemini-agent-" + convLive, Limit: 10})
	if err != nil || len(liveRuns) != 1 {
		t.Fatalf("liveRuns = %+v, err=%v", liveRuns, err)
	}
	if liveRuns[0].Prompt != wantPrompt {
		t.Fatalf("live run prompt =\n%s\nwant:\n%s", liveRuns[0].Prompt, wantPrompt)
	}
	if strings.Contains(liveRuns[0].Name, "@[") || strings.Contains(liveRuns[0].Name, "https://") {
		t.Fatalf("live run title should strip raw markdown link syntax, got %q", liveRuns[0].Name)
	}
	liveEvs, err := srv.accounts.ListTraceEvents(ctx, ownerP.OrgID, liveRuns[0].ID)
	if err != nil || len(liveEvs) != 1 || liveEvs[0].Text != wantPrompt {
		t.Fatalf("live trace events = %+v, err=%v", liveEvs, err)
	}

	// 2. Reconcile upgrades an older run whose hook recorded raw @[ITEM] AND reads
	// untruncated >4KB USER_INPUT content from transcript_full.jsonl when transcript.jsonl has truncated_fields.
	convLegacy := "ef422af1-legacy-upgrade"
	t0 := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	legacyPrompt := "Review @[23step.com#74:Add /docs developer reference and retire the setup wizard] from codex and fix tests"
	createRes := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"gemini-agent-`+convLegacy+`","prompt":`+strconv.Quote(legacyPrompt)+`}`, testToken)
	var created contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, createRes)), &created); err != nil || created.RunID == "" {
		t.Fatalf("create legacy run: %v", err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{{
		ID:      "ev-legacy-up",
		OrgID:   ownerP.OrgID,
		RunID:   created.RunID,
		Kind:    "user_prompt",
		Ts:      t0.Format(time.RFC3339Nano),
		TsUnix:  t0.UnixNano(),
		Text:    legacyPrompt,
		Harness: "gemini",
	}}); err != nil {
		t.Fatal(err)
	}

	logsLegacy := filepath.Join(brainDir, convLegacy, ".system_generated", "logs")
	if err := os.MkdirAll(logsLegacy, 0o755); err != nil {
		t.Fatal(err)
	}
	longDetail := strings.Repeat("Detailed stack trace line for reproduction.\n", 120)
	fullTurn2Raw := "<USER_REQUEST>\nFix deploy failure:\n" + longDetail + "Final status code: 502\n</USER_REQUEST>"
	truncTurn2Raw := "<USER_REQUEST>\nFix deploy failure:\nDetailed stack trace line for reproduction.\n<truncated 4800 bytes>\nFinal status code: 502\n</USER_REQUEST>"

	t1 := t0.Add(30 * time.Second)
	compactLines := []map[string]any{
		{"step_index": 0, "type": "USER_INPUT", "status": "DONE", "created_at": t0.Format(time.RFC3339Nano), "content": rawWithMeta},
		{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": t0.Add(2 * time.Second).Format(time.RFC3339Nano), "content": "Reviewed PR #74."},
		{"step_index": 2, "type": "USER_INPUT", "status": "DONE", "created_at": t1.Format(time.RFC3339Nano), "content": truncTurn2Raw, "truncated_fields": []string{"content"}},
		{"step_index": 3, "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": t1.Add(2 * time.Second).Format(time.RFC3339Nano), "content": "Fixed 502."},
	}
	fullLines := []map[string]any{
		compactLines[0],
		compactLines[1],
		{"step_index": 2, "type": "USER_INPUT", "status": "DONE", "created_at": t1.Format(time.RFC3339Nano), "content": fullTurn2Raw},
		compactLines[3],
	}
	writeJSONL := func(path string, rows []map[string]any) {
		var sb strings.Builder
		for _, r := range rows {
			b, _ := json.Marshal(r)
			sb.Write(b)
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSONL(filepath.Join(logsLegacy, "transcript.jsonl"), compactLines)
	writeJSONL(filepath.Join(logsLegacy, "transcript_full.jsonl"), fullLines)

	// Pre-create run 2 with the truncated prompt so reconcile exercises upgrading it from transcript_full.jsonl.
	truncClean := "Fix deploy failure:\nDetailed stack trace line for reproduction.\n<truncated 4800 bytes>\nFinal status code: 502"
	createRes2 := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"session_id":"gemini-agent-`+convLegacy+`","prompt":`+strconv.Quote(truncClean)+`}`, testToken)
	var created2 contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, createRes2)), &created2); err != nil || created2.RunID == "" {
		t.Fatalf("create truncated run: %v", err)
	}

	_, err = reconcile.RunOnce(ctx, reconcile.Options{
		API:         ts.URL,
		Token:       testToken,
		StateDir:    t.TempDir(),
		Lookback:    time.Hour,
		Hermetic:    true,
		AgyBrainDir: brainDir,
	})
	if err != nil {
		t.Fatalf("reconcile.Run failed: %v", err)
	}

	upgraded1, err := srv.accounts.GetRun(ctx, ownerP, created.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded1.Prompt != wantPrompt {
		t.Fatalf("reconcile did not upgrade @[ITEM] run prompt:\ngot:  %s\nwant: %s", upgraded1.Prompt, wantPrompt)
	}
	evs1, err := srv.accounts.ListTraceEvents(ctx, ownerP.OrgID, created.RunID)
	if err != nil {
		t.Fatal(err)
	}
	promptEvents1 := 0
	for _, ev := range evs1 {
		if ev.Kind == "user_prompt" {
			promptEvents1++
			if ev.Text != wantPrompt {
				t.Fatalf("reconcile did not upgrade user_prompt trace event:\ngot:  %s\nwant: %s", ev.Text, wantPrompt)
			}
		}
	}
	if promptEvents1 != 1 {
		t.Fatalf("expected exactly 1 user_prompt event after reconcile upgrade, got %d", promptEvents1)
	}

	upgraded2, err := srv.accounts.GetRun(ctx, ownerP, created2.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(upgraded2.Prompt, "<truncated ") || !strings.Contains(upgraded2.Prompt, longDetail) {
		t.Fatalf("expected full untruncated prompt from transcript_full.jsonl, got len=%d: %q", len(upgraded2.Prompt), upgraded2.Prompt[:120])
	}
}
