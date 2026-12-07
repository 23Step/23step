package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestStaleRunReaperPreservesDurationAndRespectsRecentActivity(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		ServeMCP:        "1",
		StaleRunTimeout: 30 * time.Minute,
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

	seedUnfinalizedRun := func(runID, name, prompt string, created time.Time, events []tenant.TraceEvent) {
		t.Helper()
		createdStr := created.UTC().Format(time.RFC3339Nano)
		if err := srv.store.CreateRun(ctx, contract.Run{
			RunID:     runID,
			RunName:   name,
			OrgID:     ownerP.OrgID,
			Scale:     1,
			CreatedAt: createdStr,
			Source:    "otel",
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
			ID:         runID,
			OwnerEmail: testOwner,
			Name:       name,
			Source:     "otel",
			Visibility: "private",
			CreatedAt:  createdStr,
			Prompt:     prompt,
		}); err != nil {
			t.Fatal(err)
		}
		if len(events) > 0 {
			for i := range events {
				events[i].OrgID = ownerP.OrgID
				events[i].RunID = runID
			}
			if err := srv.accounts.InsertTraceEvents(ctx, ownerP, events); err != nil {
				t.Fatal(err)
			}
		}
	}

	readStepDoc := func(runID string) contract.StepDocument {
		t.Helper()
		shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
		var shared contract.ShareResponse
		if err := decodeJSON(t, shareRes, &shared); err != nil {
			t.Fatal(err)
		}
		docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		var doc contract.StepDocument
		if err := decodeJSON(t, docRes, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	now := time.Now().UTC()

	// 1. 6h30m-old unfinalized tool run with 37.5s of actual work (mirrors /s/f61f08941aec44227463d91577eac50d).
	// Reaping must mark it stopped_by_user ("Inactive timeout") and clamp FinalizedAt to t0+37.5s -> DurationMS == 37500.
	t0 := now.Add(-6*time.Hour - 30*time.Minute)
	runStaleTool := "11111111-2222-4333-8444-555555555501"
	seedUnfinalizedRun(runStaleTool, "Cursor computerUse step", "Start the web app and test login", t0, []tenant.TraceEvent{
		{
			ID: "ev-tool-1", Kind: "user_prompt",
			Ts: t0.Format(time.RFC3339Nano), TsUnix: t0.UnixNano(),
			Text: "Start the web app and test login", Harness: "cursor",
		},
		{
			ID: "ev-tool-2", Kind: "tool_call",
			Ts: t0.Add(5 * time.Second).Format(time.RFC3339Nano), TsUnix: t0.Add(5 * time.Second).UnixNano(),
			ToolName: "Shell", Args: `{"command":"npm run dev"}`, Harness: "cursor",
		},
		{
			ID: "ev-tool-3", Kind: "tool_result",
			Ts: t0.Add(35 * time.Second).Format(time.RFC3339Nano), TsUnix: t0.Add(35 * time.Second).UnixNano(),
			DurationMS: 2500, ToolName: "Shell", Result: "ready on :4321", Status: "ok", Harness: "cursor",
		},
	})

	docTool := readStepDoc(runStaleTool)
	if !docTool.Finalized {
		t.Fatalf("expected 6h30m inactive run to be auto-finalized on read, got Finalized=false")
	}
	if docTool.StepStatus != contract.StepStatusStoppedByUser {
		t.Fatalf("StepStatus = %q, want %q", docTool.StepStatus, contract.StepStatusStoppedByUser)
	}
	if docTool.StepStatusDetail != "Inactive timeout" {
		t.Fatalf("StepStatusDetail = %q, want %q", docTool.StepStatusDetail, "Inactive timeout")
	}
	if docTool.DurationMS != 37500 {
		t.Fatalf("DurationMS = %d, want 37500 (must reflect actual work, not 6h30m reaper delay)", docTool.DurationMS)
	}

	// 2. 6h15m-old unfinalized run ending in a non-empty assistant_response (14s total work).
	// Reaping via MCP get_step_summary must mark it completed with DurationMS == 14000.
	t1 := now.Add(-6*time.Hour - 15*time.Minute)
	runStaleCompleted := "11111111-2222-4333-8444-555555555502"
	seedUnfinalizedRun(runStaleCompleted, "Finished response step", "Summarize deployment checks", t1, []tenant.TraceEvent{
		{
			ID: "ev-comp-1", Kind: "user_prompt",
			Ts: t1.Format(time.RFC3339Nano), TsUnix: t1.UnixNano(),
			Text: "Summarize deployment checks", Harness: "gemini",
		},
		{
			ID: "ev-comp-2", Kind: "assistant_response",
			Ts: t1.Add(12 * time.Second).Format(time.RFC3339Nano), TsUnix: t1.Add(12 * time.Second).UnixNano(),
			DurationMS: 2000, Text: "All deployment checks passed cleanly.", Status: "ok", Harness: "gemini",
		},
	})

	mcpKey, _, err := srv.accounts.CreateKey(ctx, ownerP, "stale-reaper-mcp", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	sumRes := mcpCall(t, ts.URL, mcpKey, "get_step_summary", map[string]any{"step_id": runStaleCompleted})
	if sumRes.IsError {
		t.Fatalf("get_step_summary failed: %s", textOfMCP(sumRes))
	}
	docComp := readStepDoc(runStaleCompleted)
	if !docComp.Finalized || docComp.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("expected assistant_response-terminated stale run to reap as completed, got finalized=%v status=%q", docComp.Finalized, docComp.StepStatus)
	}
	if docComp.DurationMS != 14000 {
		t.Fatalf("DurationMS = %d, want 14000", docComp.DurationMS)
	}

	// 3. 45m-old run (> 30m timeout) that received a frame 5m ago MUST remain running,
	// while a genuinely inactive 2h-old run in the same org IS reaped on /app/steps.
	tActive := now.Add(-45 * time.Minute)
	runActiveLong := "11111111-2222-4333-8444-555555555503"
	seedUnfinalizedRun(runActiveLong, "Long active run", "Run 45m benchmark", tActive, []tenant.TraceEvent{
		{
			ID: "ev-act-1", Kind: "user_prompt",
			Ts: tActive.Format(time.RFC3339Nano), TsUnix: tActive.UnixNano(),
			Text: "Run 45m benchmark", Harness: "gemini",
		},
	})
	recentFrameTime := now.Add(-5 * time.Minute).Format(time.RFC3339Nano)
	sidecarBytes, err := json.Marshal(contract.StoredFrame{
		Frame: contract.Frame{
			Seq:     1,
			Trigger: contract.TriggerTimer,
			Ts:      recentFrameTime,
		},
		Object:     contract.FramePNG(runActiveLong, "", 1),
		ReceivedAt: recentFrameTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.PutFrameSidecar(ctx, runActiveLong, "", 1, sidecarBytes); err != nil {
		t.Fatal(err)
	}

	tListStale := now.Add(-2 * time.Hour)
	runListStale := "11111111-2222-4333-8444-555555555504"
	seedUnfinalizedRun(runListStale, "Abandoned list run", "Inspect staging logs", tListStale, []tenant.TraceEvent{
		{
			ID: "ev-lst-1", Kind: "user_prompt",
			Ts: tListStale.Format(time.RFC3339Nano), TsUnix: tListStale.UnixNano(),
			Text: "Inspect staging logs", Harness: "cursor",
		},
	})

	stepsPage := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	_ = readBody(t, stepsPage)

	listReapDeadline := time.Now().Add(2 * time.Second)
	var metaListStale tenant.RunMeta
	for time.Now().Before(listReapDeadline) {
		rm, gerr := srv.accounts.GetRun(ctx, ownerP, runListStale)
		if gerr != nil {
			t.Fatal(gerr)
		}
		metaListStale = rm
		if rm.Finalized {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !metaListStale.Finalized {
		t.Fatalf("expected 2h-old inactive run to be reaped asynchronously after /app/steps read")
	}
	metaActive, err := srv.accounts.GetRun(ctx, ownerP, runActiveLong)
	if err != nil {
		t.Fatal(err)
	}
	if metaActive.Finalized {
		t.Fatalf("expected 45m-old run with 5m-old frame to stay running, but it was finalized")
	}

	// 4. Periodic background reaper sweeps stale runs even with zero HTTP/MCP reads.
	bgSrv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		StaleRunTimeout: 120 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bgSrv.Close() })

	bgOwner, err := bgSrv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	bgRunID := "11111111-2222-4333-8444-555555555505"
	bgCreated := time.Now().UTC().Add(-2 * time.Second).Format(time.RFC3339Nano)
	if err := bgSrv.store.CreateRun(ctx, contract.Run{
		RunID: bgRunID, RunName: "bg-sweep", OrgID: bgOwner.OrgID, Scale: 1, CreatedAt: bgCreated, Source: "otel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := bgSrv.accounts.InsertRun(ctx, bgOwner, tenant.RunMeta{
		ID: bgRunID, OwnerEmail: testOwner, Name: "bg-sweep", Source: "otel", Visibility: "private", CreatedAt: bgCreated, Prompt: "bg sweep test",
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var bgFinalized bool
	for time.Now().Before(deadline) {
		rm, gerr := bgSrv.accounts.GetRun(ctx, bgOwner, bgRunID)
		if gerr == nil && rm.Finalized {
			bgFinalized = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !bgFinalized {
		t.Fatalf("expected background stale-run ticker to finalize %s without HTTP reads", bgRunID)
	}
}

func TestOTLPLatePostTurnSpansDoNotCreatePhantomUnfinalizedRun(t *testing.T) {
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

	type spanSpec struct {
		spanByte byte
		hookEv   string
		text     string
		toolName string
		ts       time.Time
	}
	postBatch := func(session string, specs []spanSpec) string {
		t.Helper()
		spans := make([]*tracepb.Span, 0, len(specs))
		for _, sp := range specs {
			when := sp.ts
			if when.IsZero() {
				when = time.Now().UTC()
			}
			attrs := []*commonpb.KeyValue{
				{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: session}}},
				{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sp.hookEv}}},
				{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
			}
			if sp.text != "" {
				switch sp.hookEv {
				case "afterAgentResponse":
					attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.output.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sp.text}}})
				case "afterAgentThought":
					attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.client.reasoning.text", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sp.text}}})
				default:
					attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.input.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sp.text}}})
				}
			}
			if sp.toolName != "" {
				attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.tool.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sp.toolName}}})
			}
			spans = append(spans, &tracepb.Span{
				TraceId:           bytes.Repeat([]byte{0x42}, 16),
				SpanId:            bytes.Repeat([]byte{sp.spanByte}, 8),
				Name:              "gen_ai.client.hook." + sp.hookEv,
				StartTimeUnixNano: uint64(when.UnixNano()),
				EndTimeUnixNano:   uint64(when.Add(10 * time.Millisecond).UnixNano()),
				Attributes:        attrs,
			})
		}
		req := &colltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
		}}}
		httpReq, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", bytes.NewReader([]byte(protojson.Format(req))))
		if err != nil {
			t.Fatal(err)
		}
		httpReq.Header.Set("Authorization", "Bearer "+testToken)
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("OTLP status = %d", resp.StatusCode)
		}
		return strings.TrimSpace(resp.Header.Get("X-Step23-Run-Id"))
	}

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// Case A: Sub-second trailing response right after finalize attaches to r1 instead of creating a new run.
	sessRecent := "gemini-agent-late-recent"
	r1 := postBatch(sessRecent, []spanSpec{
		{spanByte: 0x01, hookEv: "UserPromptSubmit", text: "Deploy worker"},
		{spanByte: 0x02, hookEv: "PreToolUse", toolName: "run_command"},
	})
	if r1 == "" {
		t.Fatal("expected run_id for Turn 1")
	}
	finRes := authed(t, ts, http.MethodPost, "/runs/"+r1+"/finalize", `{"outcome":"completed"}`)
	finRes.Body.Close()

	rAttached := postBatch(sessRecent, []spanSpec{
		{spanByte: 0x03, hookEv: "afterAgentResponse", text: "Worker deployed cleanly."},
	})
	if rAttached != r1 {
		t.Fatalf("expected sub-second post-Stop response to attach to %s, got %q", r1, rAttached)
	}

	// Case B: Late trailing [thought, assistant_response] hours after a finalized session (reproduces 7abfd23f)
	// must NOT mint a phantom unfinalized run, while a genuine starter batch [thought, PreToolUse] DOES create a new run.
	sessOld := "gemini-agent-late-hours"
	oldTime := time.Now().UTC().Add(-2 * time.Hour)
	oldRunID := "22222222-3333-4444-8555-666666666601"
	oldCreated := oldTime.Format(time.RFC3339Nano)
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: oldRunID, RunName: "Prior finalized turn", OrgID: ownerP.OrgID, Scale: 1, CreatedAt: oldCreated, Source: "otel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: oldRunID, OwnerEmail: testOwner, Name: "Prior finalized turn", Source: "otel",
		Visibility: "private", CreatedAt: oldCreated, Prompt: "Prior turn", SessionID: sessOld,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertTraceEvents(ctx, ownerP, []tenant.TraceEvent{{
		ID: "ev-old-1", OrgID: ownerP.OrgID, RunID: oldRunID, Kind: "user_prompt",
		Ts: oldCreated, TsUnix: oldTime.UnixNano(), Text: "Prior turn", Harness: "gemini",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.finalizeRunWithMeta(ctx, ownerP, oldRunID, contract.FinalizeRequest{
		Outcome:     contract.StepStatusCompleted,
		FinalizedAt: oldTime.Add(5 * time.Second).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}

	lateRunID := postBatch(sessOld, []spanSpec{
		{spanByte: 0x11, hookEv: "afterAgentThought", text: "stale flushed thought"},
		{spanByte: 0x12, hookEv: "afterAgentResponse", text: "stale flushed response"},
	})
	if lateRunID != "" {
		t.Fatalf("expected late trailing post-turn spans to be dropped without creating a phantom run, got run_id=%q", lateRunID)
	}
	if openRun, err := srv.accounts.LatestSessionRun(ctx, ownerP.OrgID, testOwner, sessOld); err == nil {
		t.Fatalf("expected zero open runs on %s after late trailing spans, found %+v", sessOld, openRun)
	}

	nextTurnID := postBatch(sessOld, []spanSpec{
		{spanByte: 0x13, hookEv: "afterAgentThought", text: "starting genuine follow-up"},
		{spanByte: 0x14, hookEv: "PreToolUse", toolName: "read_file"},
	})
	if nextTurnID == "" || nextTurnID == oldRunID {
		t.Fatalf("expected genuine starter batch to create a new run != %s, got %q", oldRunID, nextTurnID)
	}
	nextMeta, err := srv.accounts.GetRun(ctx, ownerP, nextTurnID)
	if err != nil {
		t.Fatal(err)
	}
	if nextMeta.PreviousRunID != oldRunID {
		t.Fatalf("nextMeta.PreviousRunID = %q, want %q", nextMeta.PreviousRunID, oldRunID)
	}
}

func TestAntigravityZeroIndexedInvocationAndUnflushedWakeupLifecycle(t *testing.T) {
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
	dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")
	upsertStatus := func(convID, status string) {
		t.Helper()
		py := `
import sqlite3, sys
db_path, cid, status = sys.argv[1], sys.argv[2], sys.argv[3]
conn = sqlite3.connect(db_path)
conn.execute("""
CREATE TABLE IF NOT EXISTS conversation_summaries (
    conversation_id TEXT PRIMARY KEY,
    title TEXT,
    step_count INTEGER,
    last_modified_time TEXT,
    workspace_uris TEXT,
    status TEXT,
    agent_name TEXT,
    parent_conversation_id TEXT,
    nesting_depth INTEGER,
    not_fully_idle INTEGER,
    killed INTEGER,
    last_user_input_step_index INTEGER,
    raw_summary BLOB
)
""")
conn.execute("""
INSERT OR REPLACE INTO conversation_summaries
(conversation_id, title, step_count, last_modified_time, workspace_uris, status, agent_name, parent_conversation_id, nesting_depth, not_fully_idle, killed, last_user_input_step_index, raw_summary)
VALUES (?, 'Async wakeup test', 10, '2026-11-22T10:00:00Z', '[]', ?, 'self', '', 0, ?, 0, 0, X'')
""", (cid, status, 1 if status == 'CASCADE_RUN_STATUS_RUNNING' else 0))
conn.commit()
conn.close()
`
		cmd := exec.Command("python3", "-c", py, dbPath, convID, status)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("upsertStatus: %v\n%s", err, out)
		}
	}

	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"STEP23_STATE_ROOT=" + stateRoot,
		"STEP23_AGY_SUMMARY_DB=" + dbPath,
		"STEP23_OTEL_KEY=" + testToken,
		"STEP23_OTEL_ENDPOINT=" + ts.URL,
		"STEP23_OTEL_TIMEOUT=5",
		"STEP23_DAEMON=0",
		"STEP23_DISABLE_TURN_WATCHER=0",
		"STEP23_TURN_POLL_SECONDS=0.1",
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

	conv := "agy-wakeup-race-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	tpSlash := filepath.ToSlash(transcript)

	// Part A: 0-indexed foreground multi-tool turn (omitted invocationNum=0 on call #1, invocationNum=1 on call #2).
	// Must NOT split into 2 runs on invocationNum=1!
	upsertStatus(conv, "CASCADE_RUN_STATUS_RUNNING")
	lines := []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-22T10:00:00Z","content":"<USER_REQUEST>\nLaunch background build and verify\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:00:01Z","model":"gemini-3.1-pro","thinking":"Checking files first"}`,
	}
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","lastUserInput":"<USER_REQUEST>\nLaunch background build and verify\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + conv + `","stepIdx":1,"toolCall":{"id":"tc-fg-1","name":"read_file","args":{"Path":"Makefile"}},"transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":1,"toolCall":{"id":"tc-fg-1","name":"read_file","args":{"Path":"Makefile"}},"toolResponse":"all: build","transcriptPath":"` + tpSlash + `"}`)

	lines = append(lines, `{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:00:02Z","model":"gemini-3.1-pro","content":"Foreground turn done."}`)
	writeTranscript(transcript, lines)
	// Second model call in the same 0-indexed turn carries invocationNum: 1!
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nLaunch background build and verify\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","transcriptPath":"` + tpSlash + `"}`)
	upsertStatus(conv, "CASCADE_RUN_STATUS_IDLE")

	runsAfterFG, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsAfterFG) != 1 || !runsAfterFG[0].Finalized {
		t.Fatalf("expected 1 finalized foreground run (no split on invocationNum=1), got %+v", runsAfterFG)
	}

	// Part B: Wakeup 1 completes normally on step_index=3, then Wakeup 2 fires PreInvocation(0) BEFORE
	// step_index=5 SYSTEM_MESSAGE flushes to transcript.jsonl, followed by PreToolUse + PreInvocation(1) + Stop
	// AFTER step_index=5 flushes (exact reproduction of /s/27fe35fedd0c1edf0934d66d0f412939).
	upsertStatus(conv, "CASCADE_RUN_STATUS_RUNNING")
	lines = append(lines,
		`{"step_index":3,"type":"SYSTEM_MESSAGE","created_at":"2026-11-22T10:01:00Z","content":"<SYSTEM_MESSAGE>\n[Message] sender=task-1 timestamp=2026-11-22T10:01:00Z content=First background task completed\n</SYSTEM_MESSAGE>"}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","lastUserInput":"<USER_REQUEST>\nLaunch background build and verify\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	lines = append(lines,
		`{"step_index":4,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:01:02Z","model":"gemini-3.1-pro","content":"Handled wakeup 1."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","transcriptPath":"` + tpSlash + `"}`)

	// Wakeup 2 starts BEFORE step_index=5 SYSTEM_MESSAGE is written to disk!
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","lastUserInput":"<USER_REQUEST>\nLaunch background build and verify\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)

	// Now step_index=5 SYSTEM_MESSAGE flushes before PreToolUse and PreInvocation(invocationNum=1).
	lines = append(lines,
		`{"step_index":5,"type":"SYSTEM_MESSAGE","created_at":"2026-11-22T10:02:00Z","content":"<SYSTEM_MESSAGE>\n[Message] sender=task-2 timestamp=2026-11-22T10:02:00Z content=Second background task finished build\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":6,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:02:01Z","model":"gemini-3.1-pro","thinking":"Verifying build output"}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + conv + `","stepIdx":6,"toolCall":{"id":"tc-wk-2","name":"run_command","args":{"CommandLine":"ls dist"}},"transcriptPath":"` + tpSlash + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":6,"toolCall":{"id":"tc-wk-2","name":"run_command","args":{"CommandLine":"ls dist"}},"toolResponse":"app.bin","transcriptPath":"` + tpSlash + `"}`)

	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nLaunch background build and verify\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	lines = append(lines, `{"step_index":7,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:02:03Z","model":"gemini-3.1-pro","content":"Handled wakeup 2 cleanly."}`)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"Stop","conversationId":"` + conv + `","transcriptPath":"` + tpSlash + `"}`)
	upsertStatus(conv, "CASCADE_RUN_STATUS_IDLE")

	runsAfterW2, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsAfterW2) != 3 {
		t.Fatalf("expected exactly 3 runs (1 foreground + wakeup 1 + wakeup 2, zero orphan split), got %d: %+v", len(runsAfterW2), runsAfterW2)
	}
	var foundW1Prompt, foundW2Prompt bool
	for _, rm := range runsAfterW2 {
		if !rm.Finalized {
			t.Fatalf("found unfinalized run after Stop: %+v", rm)
		}
		if strings.Contains(rm.Prompt, "First background task completed") {
			foundW1Prompt = true
		}
		if strings.Contains(rm.Prompt, "Second background task finished build") {
			foundW2Prompt = true
		}
	}
	if !foundW1Prompt || !foundW2Prompt {
		t.Fatalf("expected Wakeup 1 and Wakeup 2 runs to capture their SYSTEM_MESSAGE prompts, got runs: %+v", runsAfterW2)
	}

	// Part C: Wakeup 3 starts while RUNNING and never receives Stop — transitioning DB to IDLE must auto-finalize via --watch-turn!
	upsertStatus(conv, "CASCADE_RUN_STATUS_RUNNING")
	lines = append(lines,
		`{"step_index":8,"type":"SYSTEM_MESSAGE","created_at":"2026-11-22T10:03:00Z","content":"<SYSTEM_MESSAGE>\nTimer: Check deployment health\n</SYSTEM_MESSAGE>"}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + conv + `","lastUserInput":"<USER_REQUEST>\nLaunch background build and verify\n</USER_REQUEST>","transcriptPath":"` + tpSlash + `"}`)
	lines = append(lines,
		`{"step_index":9,"type":"PLANNER_RESPONSE","created_at":"2026-11-22T10:03:01Z","model":"gemini-3.1-pro","content":"Health check green."}`,
	)
	writeTranscript(transcript, lines)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + conv + `","stepIdx":9,"toolCall":{"id":"tc-wk-3","name":"run_command","args":{"CommandLine":"echo ok"}},"toolResponse":"ok","transcriptPath":"` + tpSlash + `"}`)

	// Transition parent conversation_summaries.db to IDLE without firing Stop.
	upsertStatus(conv, "CASCADE_RUN_STATUS_IDLE")

	deadline := time.Now().Add(6 * time.Second)
	allFinalized := false
	for time.Now().Before(deadline) {
		curRuns, lerr := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
		if lerr == nil && len(curRuns) == 4 {
			openCount := 0
			for _, rm := range curRuns {
				if !rm.Finalized {
					openCount++
				}
			}
			if openCount == 0 {
				allFinalized = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !allFinalized {
		curRuns, _ := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
		t.Fatalf("expected --watch-turn to finalize Wakeup 3 when parent conversation became IDLE, got runs: %+v", curRuns)
	}
}

func TestCursorChildSubagentBindingAndIdleSweep(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	if _, err := os.Stat(cursorScript); err != nil {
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
		"STEP23_DISABLE_TURN_WATCHER=1",
		"STEP23_TURN_IDLE_SECONDS=5",
	}
	runCursorHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", cursorScript)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cursor hook failed: %v\n%s", err, out)
		}
	}

	// Part A: Parent conversation spawns computerUse subagent (subagentStart on bc-parent without task text),
	// child conversation (bc-child) runs beforeSubmitPrompt + preToolUse + postToolUse WITHOUT ever firing child stop,
	// and parent fires subagentStop + stop (reproduces /s/f61f08941aec44227463d91577eac50d).
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"bc-parent-1","prompt":"Verify the web onboarding flow"}`)
	runCursorHook(`{"hook_event_name":"subagentStart","conversation_id":"bc-parent-1","subagent_id":"sub-cu-1","subagent_type":"computerUse"}`)
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"bc-child-1","prompt":"Start the dev server and click Get Started"}`)
	runCursorHook(`{"hook_event_name":"preToolUse","conversation_id":"bc-child-1","tool_name":"Shell","tool_use_id":"cu-sh-1","tool_input":{"command":"npm run dev"}}`)
	runCursorHook(`{"hook_event_name":"postToolUse","conversation_id":"bc-child-1","tool_name":"Shell","tool_use_id":"cu-sh-1","tool_input":{"command":"npm run dev"},"tool_output":"ready on :4321"}`)
	runCursorHook(`{"hook_event_name":"subagentStop","conversation_id":"bc-parent-1","subagent_id":"sub-cu-1","subagent_type":"computerUse","result":"Onboarding flow verified."}`)
	runCursorHook(`{"hook_event_name":"stop","conversation_id":"bc-parent-1","status":"completed"}`)

	runs, err := srv.accounts.ListRuns(ctx, ownerP, "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("expected 2 runs (1 parent + 1 bound computerUse subagent, no orphan child run), got %d: %+v", len(runs), runs)
	}
	var parentMeta, subMeta tenant.RunMeta
	for _, rm := range runs {
		if !rm.Finalized {
			t.Fatalf("expected all runs to be finalized after subagentStop + parent stop, found unfinalized: %+v", rm)
		}
		if rm.IsBackground {
			subMeta = rm
		} else {
			parentMeta = rm
		}
	}
	if parentMeta.ID == "" || subMeta.ID == "" {
		t.Fatalf("expected 1 foreground run and 1 background subagent run, got %+v", runs)
	}
	if subMeta.PreviousRunID != parentMeta.ID {
		t.Fatalf("subMeta.PreviousRunID = %q, want parent %q", subMeta.PreviousRunID, parentMeta.ID)
	}
	if !strings.Contains(subMeta.Prompt, "[computerUse] Start the dev server and click Get Started") {
		t.Fatalf("subMeta.Prompt = %q, want upgraded child task prompt", subMeta.Prompt)
	}
	subEvents, err := srv.accounts.ListTraceEvents(ctx, ownerP.OrgID, subMeta.ID)
	if err != nil {
		t.Fatal(err)
	}
	hasShellCall := false
	for _, ev := range subEvents {
		if ev.Kind == "tool_call" && ev.ToolName == "Shell" {
			hasShellCall = true
		}
	}
	if !hasShellCall {
		t.Fatalf("expected child Shell tool_call on bound subagent run %s, got events: %+v", subMeta.ID, subEvents)
	}

	// Part B: Abandoned Cursor beforeReadFile conversation (reproduces 3bec754d) is swept on the next Cursor hook once idle.
	abandonedConv := "bc-abandoned-read"
	runCursorHook(`{"hook_event_name":"beforeReadFile","conversation_id":"` + abandonedConv + `","file_path":"/repo/AGENTS.md"}`)

	sum := sha256.Sum256([]byte("cursor-agent-" + abandonedConv))
	abandonedDir := filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
	ridBytes, err := os.ReadFile(filepath.Join(abandonedDir, "last_run_id"))
	if err != nil {
		t.Fatalf("read abandoned last_run_id: %v", err)
	}
	abandonedRunID := strings.TrimSpace(string(ridBytes))
	metaBefore, err := srv.accounts.GetRun(ctx, ownerP, abandonedRunID)
	if err != nil || metaBefore.Finalized {
		t.Fatalf("expected abandoned beforeReadFile run to start unfinalized, got %+v err=%v", metaBefore, err)
	}

	// Simulate the turn going idle >5s ago (phase != in_tool and stale timestamps).
	staleEpoch := time.Now().Add(-15 * time.Second).Unix()
	_ = os.WriteFile(
		filepath.Join(abandonedDir, "turn_phase.json"),
		[]byte(`{"phase":"between_steps","updated_at":`+strconv.FormatInt(staleEpoch, 10)+`}`),
		0o600,
	)
	_ = os.WriteFile(filepath.Join(abandonedDir, "turn_start"), []byte(strconv.FormatInt(staleEpoch, 10)), 0o600)
	convMatches, _ := filepath.Glob(filepath.Join(stateRoot, "s23-*-conv-*.json"))
	for _, cp := range convMatches {
		raw, rerr := os.ReadFile(cp)
		if rerr != nil || !strings.Contains(string(raw), abandonedRunID) {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil {
			obj["updated_at"] = float64(staleEpoch)
			if updated, merr := json.Marshal(obj); merr == nil {
				_ = os.WriteFile(cp, updated, 0o600)
			}
		}
	}

	// Next Cursor prompt on another conversation triggers sweep_idle_conversations -> finalizes abandonedRunID!
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"bc-fresh-2","prompt":"Check status"}`)
	runCursorHook(`{"hook_event_name":"stop","conversation_id":"bc-fresh-2","status":"completed"}`)

	metaAfter, err := srv.accounts.GetRun(ctx, ownerP, abandonedRunID)
	if err != nil {
		t.Fatal(err)
	}
	if !metaAfter.Finalized {
		t.Fatalf("expected sweep_idle_conversations to auto-finalize abandoned Cursor run %s", abandonedRunID)
	}
}

type slowReapStore struct {
	store
	slowRunID string
	delay     time.Duration
}

func (s *slowReapStore) ListSidecars(ctx context.Context, id string) ([][]byte, error) {
	if id == s.slowRunID {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.store.ListSidecars(ctx, id)
}

func TestStepsPageDoesNotBlockOnSlowStaleReap(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		StaleRunTimeout: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	staleID := "33333333-4444-4555-8666-777777777701"
	srv.store = &slowReapStore{
		store:     srv.store,
		slowRunID: staleID,
		delay:     500 * time.Millisecond,
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	oldStr := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339Nano)
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: staleID, RunName: "Slow sidecar stale run", OrgID: ownerP.OrgID, Scale: 1, CreatedAt: oldStr, Source: "otel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: staleID, OwnerEmail: testOwner, Name: "Slow sidecar stale run", Source: "otel", Visibility: "private", CreatedAt: oldStr, Prompt: "Check slow reap",
	}); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	res := sessionReq(t, http.MethodGet, ts.URL+"/app/runs", "", testOwner)
	_ = readBody(t, res)
	elapsed := time.Since(start)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/app/runs status = %d", res.StatusCode)
	}
	if elapsed >= 350*time.Millisecond {
		t.Fatalf("/app/runs blocked on stale-run reap: took %v (want < 350ms with 500ms sidecar delay)", elapsed)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rm, gerr := srv.accounts.GetRun(ctx, ownerP, staleID)
		if gerr == nil && rm.Finalized {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("expected async stale-run reap triggered by /app/runs to finalize %s in background", staleID)
}
