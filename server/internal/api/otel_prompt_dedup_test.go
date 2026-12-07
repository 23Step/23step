package api

import (
	"context"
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
)

func TestAntigravityPromptDedupAcrossMultiStepUnflushedLongWakeupAndQueuedTurns(t *testing.T) {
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
	writeTranscript := func(path string, lines []string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fetchDoc := func(runID string) contract.StepDocument {
		t.Helper()
		shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
		var sh contract.ShareResponse
		if err := decodeJSON(t, shareRes, &sh); err != nil {
			t.Fatal(err)
		}
		docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+sh.ShareID+".json", "", testOwner)
		var doc contract.StepDocument
		if err := decodeJSON(t, docRes, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	conv := "agy-prompt-dedup-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	tpSlash := filepath.ToSlash(transcript)

	prompt1 := "There are a lot of runs still going after 6h. Investigate and figure out how we should fix this."
	prompt2 := "Yes, implement all the fixes"

	// 1. Turn 1 (reproduces /s/fa1acdc2bc3c844fe94c0ce27842454f + /s/df07e7d21005edf902194d38804b7ac5):
	//    proto3 protojson omits invocationNum (0) on call #1, sends invocationNum: 1 on call #2, invocationNum: 2 on call #3.
	lines := []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-22T10:58:04Z","content":"<USER_REQUEST>\n` + prompt1 + `\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:58:07Z","model":"gemini-4-carbon-high","thinking":"Examining codebase and MCP schemas."}`,
	}
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","timestamp":"2026-11-22T10:58:06Z","lastUserInput":"<USER_REQUEST>\n` + prompt1 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + conv + `","stepIdx":1,"timestamp":"2026-11-22T10:58:13Z","toolCall":{"id":"tc-1","name":"read_file","args":{"Path":"instructions.md"}},"transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":1,"timestamp":"2026-11-22T10:58:14Z","toolCall":{"id":"tc-1","name":"read_file","args":{"Path":"instructions.md"}},"toolResponse":"ok","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostInvocation","conversationId":"` + conv + `","timestamp":"2026-11-22T10:58:18Z","lastUserInput":"<USER_REQUEST>\n` + prompt1 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	// Call #2 ~18s later with invocationNum: 1 MUST continue Run 1 (not finalize it as stopped_by_user or duplicate prompt1).
	lines = append(lines,
		`{"step_index":2,"type":"GENERIC","created_at":"2026-11-22T10:58:14Z","content":"ok"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:58:25Z","model":"gemini-4-carbon-high","thinking":"Inspecting step summaries next."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","invocationNum":1,"timestamp":"2026-11-22T10:58:24Z","lastUserInput":"<USER_REQUEST>\n` + prompt1 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + conv + `","stepIdx":3,"timestamp":"2026-11-22T10:58:31Z","toolCall":{"id":"tc-2","name":"run_command","args":{"CommandLine":"git status -s"}},"transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":3,"timestamp":"2026-11-22T10:58:33Z","toolCall":{"id":"tc-2","name":"run_command","args":{"CommandLine":"git status -s"}},"toolResponse":"clean","transcriptPath":"` + tpSlash + `"}`)

	lines = append(lines,
		`{"step_index":4,"type":"GENERIC","created_at":"2026-11-22T10:58:33Z","content":"clean"}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:58:45Z","model":"gemini-4-carbon-high","content":"Root cause identified."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","invocationNum":2,"timestamp":"2026-11-22T10:58:44Z","lastUserInput":"<USER_REQUEST>\n` + prompt1 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","timestamp":"2026-11-22T10:58:46Z","lastUserInput":"<USER_REQUEST>\n` + prompt1 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	runsT1, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsT1) != 1 || runsT1[0].Prompt != prompt1 || !runsT1[0].Finalized {
		t.Fatalf("Turn 1 expected 1 finalized run, got %d: %+v", len(runsT1), runsT1)
	}
	docT1 := fetchDoc(runsT1[0].ID)
	if docT1.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("Turn 1 StepStatus = %q, want completed", docT1.StepStatus)
	}
	promptEvents := 0
	for _, ev := range docT1.Events {
		if ev.Kind == "user_prompt" {
			promptEvents++
		}
	}
	if promptEvents != 1 {
		t.Fatalf("Turn 1 user_prompt count = %d, want 1", promptEvents)
	}

	// 2. Turn 2 with unflushed USER_INPUT on PreInvocation(0) followed by flushed USER_INPUT on PreInvocation(1):
	//    saved_u_idx must NOT capture Turn 1's step_index=0 and falsely trigger prompt_changed when step_index=6 flushes!
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","timestamp":"2026-11-22T11:19:21Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	lines = append(lines,
		`{"step_index":6,"type":"USER_INPUT","created_at":"2026-11-22T11:19:20Z","content":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>"}`,
		`{"step_index":7,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:19:23Z","model":"gemini-4-carbon-high","thinking":"Implementing fixes now."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + conv + `","stepIdx":7,"timestamp":"2026-11-22T11:19:24Z","toolCall":{"id":"tc-3","name":"read_file","args":{"Path":"otel_http.go"}},"transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":7,"timestamp":"2026-11-22T11:19:25Z","toolCall":{"id":"tc-3","name":"read_file","args":{"Path":"otel_http.go"}},"toolResponse":"package api","transcriptPath":"` + tpSlash + `"}`)

	lines = append(lines,
		`{"step_index":8,"type":"GENERIC","created_at":"2026-11-22T11:19:25Z","content":"package api"}`,
		`{"step_index":9,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:19:53Z","model":"gemini-4-carbon-high","content":"All fixes implemented."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","invocationNum":1,"timestamp":"2026-11-22T11:19:52Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","timestamp":"2026-11-22T11:19:54Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	runsT2, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsT2) != 2 {
		t.Fatalf("after Turn 2 expected 2 runs total (zero split on Turn 2 invocationNum=1), got %d: %+v", len(runsT2), runsT2)
	}

	// 3. First async SYSTEM_MESSAGE wakeup after a completed foreground turn when SYSTEM_MESSAGE has NOT flushed
	//    on PreInvocation(0) yet (reproduces d2a60fc5): must NOT duplicate prompt2 as a foreground run!
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","timestamp":"2026-11-22T11:20:30Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	lines = append(lines,
		`{"step_index":10,"type":"SYSTEM_MESSAGE","created_at":"2026-11-22T11:20:30Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-22T11:20:30Z sender=` + conv + `/task-1 content=Timer: Verify background check\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":11,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:20:32Z","model":"gemini-4-carbon-high","content":"Background check passed."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","timestamp":"2026-11-22T11:20:33Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	runsW1, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsW1) != 3 {
		t.Fatalf("after first unflushed wakeup expected 3 runs, got %d: %+v", len(runsW1), runsW1)
	}
	if !runsW1[0].IsBackground || !strings.Contains(runsW1[0].Prompt, "Timer: Verify background check") {
		t.Fatalf("expected wakeup run with timer summary (not duplicated prompt2), got: %+v", runsW1[0])
	}

	// 4. Long conversation (>80 transcript lines so USER_INPUT scrolls out of read_transcript_tail) + async wakeup
	//    (reproduces 0701ef58 / c4e032d6): must still classify as wakeup rather than duplicating prompt2!
	for i := 12; i < 105; i += 2 {
		lines = append(lines,
			`{"step_index":`+strconv.Itoa(i)+`,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:21:00Z","tool_calls":[{"name":"read_file","args":{"Path":"f.go"}}]}`,
			`{"step_index":`+strconv.Itoa(i+1)+`,"type":"GENERIC","created_at":"2026-11-22T11:21:01Z","content":"ok"}`,
		)
	}
	lines = append(lines,
		`{"step_index":106,"type":"SYSTEM_MESSAGE","created_at":"2026-11-22T11:22:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-22T11:22:00Z sender=`+conv+`/task-99 content=Long tail background task finished\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":107,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:22:02Z","model":"gemini-4-carbon-high","content":"Handled >80-line wakeup."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","timestamp":"2026-11-22T11:22:00Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","timestamp":"2026-11-22T11:22:03Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	runsW2, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsW2) != 4 {
		t.Fatalf("after >80-line wakeup expected 4 runs, got %d: %+v", len(runsW2), runsW2)
	}
	if !runsW2[0].IsBackground || !strings.Contains(runsW2[0].Prompt, "Long tail background task finished") {
		t.Fatalf("expected >80-line wakeup run (not duplicated prompt2), got: %+v", runsW2[0])
	}

	// 5. Queued user message ("push", created_at 15 minutes earlier while Turn 1 was running) dequeued after wakeup:
	//    PreInvocation(0) fires with stale lastUserInput=prompt2 before step_index=108 flushes, then step_index=108
	//    flushes before PreToolUse + PreInvocation(1) + Stop (reproduces 610297ce / 89333176).
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","timestamp":"2026-11-22T11:23:00Z","lastUserInput":"<USER_REQUEST>\n` + prompt2 + `\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	lines = append(lines,
		`{"step_index":108,"type":"USER_INPUT","created_at":"2026-11-22T11:05:00Z","content":"<USER_REQUEST>\npush\n</USER_REQUEST>"}`,
		`{"step_index":109,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:23:02Z","model":"gemini-4-carbon-high","thinking":"Checking git status before push."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + conv + `","stepIdx":109,"timestamp":"2026-11-22T11:23:03Z","toolCall":{"id":"tc-push-1","name":"run_command","args":{"CommandLine":"git push"}},"transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":109,"timestamp":"2026-11-22T11:23:05Z","toolCall":{"id":"tc-push-1","name":"run_command","args":{"CommandLine":"git push"}},"toolResponse":"Everything up-to-date","transcriptPath":"` + tpSlash + `"}`)
	lines = append(lines,
		`{"step_index":110,"type":"GENERIC","created_at":"2026-11-22T11:23:05Z","content":"Everything up-to-date"}`,
		`{"step_index":111,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:23:08Z","model":"gemini-4-carbon-high","content":"Pushed cleanly."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","invocationNum":1,"timestamp":"2026-11-22T11:23:07Z","lastUserInput":"<USER_REQUEST>\npush\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","timestamp":"2026-11-22T11:23:09Z","lastUserInput":"<USER_REQUEST>\npush\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	runsPush, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsPush) != 5 {
		t.Fatalf("after queued 'push' turn expected 5 runs (no bogus duplicate prompt2 run), got %d: %+v", len(runsPush), runsPush)
	}
	pushMeta := runsPush[0]
	if pushMeta.IsBackground || pushMeta.Prompt != "push" {
		t.Fatalf("expected foreground 'push' run, got: %+v", pushMeta)
	}
	docPush := fetchDoc(pushMeta.ID)
	if docPush.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("push StepStatus = %q, want completed", docPush.StepStatus)
	}
	if docPush.DurationMS > 30000 {
		t.Fatalf("queued push DurationMS = %d, want <= 30000 (queued created_at from 18m earlier must be clamped)", docPush.DurationMS)
	}

	// 6. 0-indexed subagent pre-created by parent invoke_subagent: subagent's PreInvocation(0) -> tool -> PreInvocation(1)
	//    must stay on the single pre-created background run without splitting or duplicating the subagent prompt.
	subConv := "agy-sub-0idx-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	subTranscript := filepath.Join(t.TempDir(), "sub_transcript.jsonl")
	subTPSlash := filepath.ToSlash(subTranscript)

	lines = append(lines,
		`{"step_index":112,"type":"USER_INPUT","created_at":"2026-11-22T11:24:00Z","content":"<USER_REQUEST>\nDelegate browser check\n</USER_REQUEST>"}`,
		`{"step_index":113,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:24:01Z","tool_calls":[{"name":"invoke_subagent","args":{"TypeName":"research","Role":"Log Inspector","Prompt":"Inspect production logs"}}]}`,
		`{"step_index":114,"type":"GENERIC","created_at":"2026-11-22T11:24:02Z","content":"Subagent started with conversationId: `+subConv+`"}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","timestamp":"2026-11-22T11:24:00Z","lastUserInput":"<USER_REQUEST>\nDelegate browser check\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":113,"timestamp":"2026-11-22T11:24:02Z","toolCall":{"id":"tc-sub-1","name":"invoke_subagent","args":{"TypeName":"research","Role":"Log Inspector","Prompt":"Inspect production logs"}},"toolResponse":"Subagent started with conversationId: ` + subConv + `","transcriptPath":"` + tpSlash + `"}`)

	subLines := []string{
		`{"step_index":0,"type":"SYSTEM_MESSAGE","created_at":"2026-11-22T11:24:02Z","content":"<SYSTEM_MESSAGE>\n[Message] sender=` + conv + ` content=Inspect production logs\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:24:03Z","model":"gemini-4-carbon-high","thinking":"Reading logs first."}`,
	}
	writeTranscript(subTranscript, subLines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + subConv + `","timestamp":"2026-11-22T11:24:02Z","transcriptPath":"` + subTPSlash + `"}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + subConv + `","stepIdx":1,"timestamp":"2026-11-22T11:24:04Z","toolCall":{"id":"sub-tc-1","name":"read_file","args":{"Path":"app.log"}},"transcriptPath":"` + subTPSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + subConv + `","stepIdx":1,"timestamp":"2026-11-22T11:24:05Z","toolCall":{"id":"sub-tc-1","name":"read_file","args":{"Path":"app.log"}},"toolResponse":"no errors","transcriptPath":"` + subTPSlash + `"}`)
	subLines = append(subLines,
		`{"step_index":2,"type":"GENERIC","created_at":"2026-11-22T11:24:05Z","content":"no errors"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T11:24:07Z","model":"gemini-4-carbon-high","content":"Logs are clean."}`,
	)
	writeTranscript(subTranscript, subLines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + subConv + `","invocationNum":1,"timestamp":"2026-11-22T11:24:06Z","transcriptPath":"` + subTPSlash + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + subConv + `","timestamp":"2026-11-22T11:24:08Z","transcriptPath":"` + subTPSlash + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","timestamp":"2026-11-22T11:24:09Z","lastUserInput":"<USER_REQUEST>\nDelegate browser check\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	runsFinal, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsFinal) != 7 {
		t.Fatalf("after parent + 0-indexed subagent expected 7 runs total, got %d: %+v", len(runsFinal), runsFinal)
	}
}
