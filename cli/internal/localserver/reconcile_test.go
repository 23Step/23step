package localserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
)

func TestApplyReconcileDoesNotDuplicateFinalizedTurnsOrHijackOpenRun(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "local"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	const (
		sessID  = "gemini-agent-4f147329-44cc-4c2d-a240-ed4d0458523f"
		convID  = "4f147329-44cc-4c2d-a240-ed4d0458523f"
		prompt0 = "For the OSS, do we have a docker version? Do we use SQLite?"
		prompt1 = "How does grafana load the DB? Is it in the same container?"
	)

	t0Start := time.Date(2026, 12, 2, 13, 31, 43, 0, time.UTC)
	t0End := time.Date(2026, 12, 2, 13, 36, 14, 0, time.UTC)
	t1Start := time.Date(2026, 12, 2, 13, 59, 52, 0, time.UTC)
	t1End := time.Date(2026, 12, 2, 14, 1, 3, 0, time.UTC)

	// 1. Seed finalized Turn 0 from an earlier reconcile pass.
	resp0, err := store.ApplyReconcile(ctx, contract.ReconcileRequest{
		Hostname: "mac-1.home",
		Sessions: []contract.ReconcileSession{{
			Harness:        "gemini",
			SessionID:      sessID,
			ConversationID: convID,
			SessionTitle:   "Self-Hosted OSS Docker Version",
			Runs: []contract.ReconcileRun{{
				Prompt:          prompt0,
				CreatedAt:       t0Start.Format(time.RFC3339),
				Finalized:       true,
				FinalizedAt:     t0End.Format(time.RFC3339),
				Model:           "gemini-4-neon-xhigh",
				CreateIfMissing: true,
				Steps: []contract.ReconcileStep{
					{Key: "agy:1:prompt", Kind: "user_prompt", Ts: t0Start.Format(time.RFC3339), Text: prompt0},
					{Key: "agy:2:tc:0", Kind: "tool_call", Ts: t0Start.Add(2 * time.Second).Format(time.RFC3339), ToolName: "read_file", Args: `{"path":"Dockerfile"}`},
					{Key: "agy:3:resp", Kind: "assistant_response", Ts: t0End.Format(time.RFC3339), Text: "Yes, we embed SQLite."},
				},
			}},
		}},
	}, false)
	if err != nil {
		t.Fatalf("ApplyReconcile seed turn0: %v", err)
	}
	if resp0.RunsCreated != 1 || resp0.RunsFinalized != 1 {
		t.Fatalf("seed turn0 got %+v, want 1 created + 1 finalized", resp0)
	}

	// 2. Live OTLP hook starts Turn 1 (open, with random hex span_ids and token usage).
	_, liveRun1ID, err := store.StoreTraceEvents(ctx, []otelmap.Event{
		{
			SessionID:      sessID,
			ConversationID: convID,
			Harness:        "gemini",
			Model:          "gemini-4-neon-xhigh",
			Hostname:       "mac-1.home",
			Kind:           "user_prompt",
			Ts:             t1Start.Add(3 * time.Second).Format(time.RFC3339Nano),
			TsUnix:         t1Start.Add(3 * time.Second).UnixNano(),
			Text:           prompt1,
			SpanID:         "6b706bd97326e064",
		},
		{
			SessionID:       sessID,
			ConversationID:  convID,
			Harness:         "gemini",
			Model:           "gemini-4-neon-xhigh",
			Hostname:        "mac-1.home",
			Kind:            "thought",
			Ts:              t1Start.Add(4 * time.Second).Format(time.RFC3339Nano),
			TsUnix:          t1Start.Add(4 * time.Second).UnixNano(),
			Text:            "Grafana embeds SQLite directly inside the application process.",
			SpanID:          "281d2fc91ff06ebd",
			InputTokens:     1000,
			OutputTokens:    200,
			CacheReadTokens: 5000,
			TotalTokens:     6200,
		},
		{
			SessionID:      sessID,
			ConversationID: convID,
			Harness:        "gemini",
			Model:          "gemini-4-neon-xhigh",
			Hostname:       "mac-1.home",
			Kind:           "tool_call",
			Ts:             t1Start.Add(5 * time.Second).Format(time.RFC3339Nano),
			TsUnix:         t1Start.Add(5 * time.Second).UnixNano(),
			ToolName:       "read_file",
			Args:           `{"path":"store.go"}`,
			SpanID:         "aabbccddeeff0011",
		},
	}, false)
	if err != nil {
		t.Fatalf("StoreTraceEvents turn1: %v", err)
	}

	// 3. Reconciler sweeps 4 times while Turn 1 is still open, with Turn 0 (finalized,
	//    FinalizedAt = t1Start, RunID = "") listed BEFORE Turn 1 in sess.Runs, and
	//    CreateIfMissing = true on both turns (just like stampRunCreatePolicy does).
	midTurnReq := contract.ReconcileRequest{
		Hostname: "mac-1.home",
		Sessions: []contract.ReconcileSession{{
			Harness:        "gemini",
			SessionID:      sessID,
			ConversationID: convID,
			SessionTitle:   "Self-Hosted OSS Docker Version",
			Runs: []contract.ReconcileRun{
				{
					Prompt:          prompt0,
					CreatedAt:       t0Start.Format(time.RFC3339),
					Finalized:       true,
					FinalizedAt:     t1Start.Format(time.RFC3339),
					Model:           "gemini-4-neon-xhigh",
					CreateIfMissing: true,
					Steps: []contract.ReconcileStep{
						{Key: "agy:1:prompt", Kind: "user_prompt", Ts: t0Start.Format(time.RFC3339), Text: prompt0},
						{Key: "agy:2:tc:0", Kind: "tool_call", Ts: t0Start.Add(2 * time.Second).Format(time.RFC3339), ToolName: "read_file", Args: `{"path":"Dockerfile"}`},
						{Key: "agy:3:resp", Kind: "assistant_response", Ts: t0End.Format(time.RFC3339), Text: "Yes, we embed SQLite."},
					},
				},
				{
					Prompt:          prompt1,
					CreatedAt:       t1Start.Format(time.RFC3339),
					Finalized:       false,
					Model:           "gemini-4-neon-xhigh",
					CreateIfMissing: true,
					Steps: []contract.ReconcileStep{
						{Key: "agy:47:prompt", Kind: "user_prompt", Ts: t1Start.Format(time.RFC3339), Text: prompt1},
						{Key: "agy:48:thought", Kind: "thought", Ts: t1Start.Add(4 * time.Second).Format(time.RFC3339), Text: "Grafana embeds SQLite directly inside the application process.", InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 5000, TotalTokens: 6200},
						{Key: "agy:48:tc:0", Kind: "tool_call", Ts: t1Start.Add(5 * time.Second).Format(time.RFC3339), ToolName: "read_file", Args: `{"path":"store.go"}`},
					},
				},
			},
		}},
	}
	for sweep := 1; sweep <= 4; sweep++ {
		r, err := store.ApplyReconcile(ctx, midTurnReq, false)
		if err != nil {
			t.Fatalf("sweep %d: %v", sweep, err)
		}
		if r.RunsCreated != 0 {
			t.Fatalf("sweep %d created %d duplicate runs (want 0): %+v", sweep, r.RunsCreated, r)
		}
		if r.RunsFinalized != 0 {
			t.Fatalf("sweep %d prematurely finalized %d runs (want 0): %+v", sweep, r.RunsFinalized, r)
		}
	}

	// Verify live Turn 1 is STILL open, has NO Turn 0 steps, NO duplicated thought/prompt/tool, and NO double-counted tokens.
	liveRun1, err := store.GetRun(ctx, liveRun1ID)
	if err != nil {
		t.Fatalf("GetRun(liveRun1): %v", err)
	}
	if liveRun1.Finalized {
		t.Fatalf("live Turn 1 was prematurely finalized: finalized_at=%q", liveRun1.FinalizedAt)
	}
	if liveRun1.TotalTokens != 6200 {
		t.Fatalf("live Turn 1 tokens double-counted: got %d, want 6200", liveRun1.TotalTokens)
	}
	ev1, err := store.ListEvents(ctx, liveRun1ID)
	if err != nil {
		t.Fatalf("ListEvents(liveRun1): %v", err)
	}
	if len(ev1) != 3 {
		t.Fatalf("expected exactly 3 deduplicated events on live Turn 1, got %d: %+v", len(ev1), ev1)
	}

	// 4. Now Turn 1 finishes and reconciler sweeps 3 more times (all finalized, CreateIfMissing=true).
	finReq := midTurnReq
	finReq.Sessions[0].Idle = true
	finReq.Sessions[0].IdleAt = t1End.Format(time.RFC3339)
	finReq.Sessions[0].Runs[1].Finalized = true
	finReq.Sessions[0].Runs[1].FinalizedAt = t1End.Format(time.RFC3339)
	finReq.Sessions[0].Runs[1].Steps = append(finReq.Sessions[0].Runs[1].Steps, contract.ReconcileStep{
		Key: "agy:55:resp", Kind: "assistant_response", Ts: t1End.Format(time.RFC3339), Text: "Default Grafana embeds SQLite in the same container.",
	})

	for sweep := 1; sweep <= 3; sweep++ {
		r, err := store.ApplyReconcile(ctx, finReq, false)
		if err != nil {
			t.Fatalf("finalized sweep %d: %v", sweep, err)
		}
		if r.RunsCreated != 0 {
			t.Fatalf("finalized sweep %d created %d duplicate runs: %+v", sweep, r.RunsCreated, r)
		}
		if sweep == 1 && (r.RunsFinalized != 1 || r.StepsInserted != 1) {
			t.Fatalf("finalized sweep 1 got %+v, want RunsFinalized=1 StepsInserted=1", r)
		}
		if sweep > 1 && (r.RunsFinalized != 0 || r.StepsInserted != 0 || r.RunsUpdated != 0) {
			t.Fatalf("idempotent sweep %d should be no-op, got %+v", sweep, r)
		}
	}

	runs, err := store.ListRunsBySession(ctx, sessID)
	if err != nil {
		t.Fatalf("ListRunsBySession: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("expected exactly 2 runs in session (Turn 0 + Turn 1), got %d: %+v", len(runs), runs)
	}
	if runs[1].ID != liveRun1ID || !runs[1].Finalized {
		t.Fatalf("expected Turn 1 (%s) finalized, got %+v", liveRun1ID, runs[1])
	}
	if ft, ok := contract.ParseStepTime(runs[1].FinalizedAt); !ok || ft.Before(t1Start) {
		t.Fatalf("Turn 1 finalized_at %q should not be earlier than created_at %q", runs[1].FinalizedAt, runs[1].CreatedAt)
	}
}

func TestApplyReconcileStaleHintRunIDDoesNotCrossBindTurns(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "local"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	const sessID = "gemini-agent-stale-hint-1"

	// Create and finalize Turn 0.
	run0, _, err := store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID: sessID,
		Prompt:    "First question",
		Source:    "otel",
	})
	if err != nil {
		t.Fatalf("CreateOrJoinRun: %v", err)
	}
	if _, err := store.FinalizeRun(ctx, run0.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
		t.Fatalf("FinalizeRun: %v", err)
	}
	t0 := time.Unix(0, run0.CreatedUnix).UTC()
	t1 := t0.Add(2 * time.Minute)

	// Reconciler sends Turn 0 (no RunID) and Turn 1 with a STALE hintRunID pointing at run0.ID.
	resp, err := store.ApplyReconcile(ctx, contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "gemini",
			SessionID: sessID,
			Runs: []contract.ReconcileRun{
				{
					Prompt:          "First question",
					CreatedAt:       t0.Format(time.RFC3339),
					Finalized:       true,
					CreateIfMissing: true,
				},
				{
					RunID:           run0.ID, // stale hint from previous turn!
					Prompt:          "Second question",
					CreatedAt:       t1.Format(time.RFC3339),
					Finalized:       false,
					CreateIfMissing: true,
				},
			},
		}},
	}, false)
	if err != nil {
		t.Fatalf("ApplyReconcile: %v", err)
	}
	if resp.RunsCreated != 1 {
		t.Fatalf("expected 1 new run for Turn 1, got %+v", resp)
	}
	runs, err := store.ListRunsBySession(ctx, sessID)
	if err != nil {
		t.Fatalf("ListRunsBySession: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("expected 2 runs, got %d: %+v", len(runs), runs)
	}
	if runs[0].ID != run0.ID || runs[0].Prompt != "First question" {
		t.Fatalf("Turn 0 corrupted: %+v", runs[0])
	}
	if runs[1].ID == run0.ID || runs[1].Prompt != "Second question" {
		t.Fatalf("Turn 1 cross-bound: %+v", runs[1])
	}
}

func TestApplyReconcileGrokBotRepeatedPromptsRespectWindow(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "local"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	const sessID = "grok-agent-b5962533-4345-4936-9ec9-da575072a389"
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(30 * time.Minute) // same prompt text, 30m later -> distinct turn

	req := contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "grokbot",
			SessionID: sessID,
			Runs: []contract.ReconcileRun{
				{
					Prompt:          "post",
					CreatedAt:       t0.Format(time.RFC3339),
					Finalized:       true,
					FinalizedAt:     t0.Add(5 * time.Second).Format(time.RFC3339),
					CreateIfMissing: true,
					Steps:           []contract.ReconcileStep{{Key: "g:1", Kind: "user_prompt", Ts: t0.Format(time.RFC3339), Text: "post"}},
				},
				{
					Prompt:          "post",
					CreatedAt:       t1.Format(time.RFC3339),
					Finalized:       true,
					FinalizedAt:     t1.Add(5 * time.Second).Format(time.RFC3339),
					CreateIfMissing: true,
					Steps:           []contract.ReconcileStep{{Key: "g:2", Kind: "user_prompt", Ts: t1.Format(time.RFC3339), Text: "post"}},
				},
			},
		}},
	}

	r1, err := store.ApplyReconcile(ctx, req, false)
	if err != nil {
		t.Fatalf("sweep 1: %v", err)
	}
	if r1.RunsCreated != 2 {
		t.Fatalf("sweep 1 want 2 created, got %+v", r1)
	}
	for i := 2; i <= 5; i++ {
		ri, err := store.ApplyReconcile(ctx, req, false)
		if err != nil {
			t.Fatalf("sweep %d: %v", i, err)
		}
		if ri.RunsCreated != 0 {
			t.Fatalf("sweep %d duplicated Grok Bot runs: %+v", i, ri)
		}
	}
	runs, err := store.ListRunsBySession(ctx, sessID)
	if err != nil {
		t.Fatalf("ListRunsBySession: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("expected 2 Grok Bot runs, got %d", len(runs))
	}
}

func TestApplyReconcileGrokBotRetiresMisfiledReplyRuns(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "local"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	const sessID = "grok-agent-1faecca4-f3a2-4f38-83c2-168a370cdbce"
	t0 := time.Date(2026, 12, 10, 1, 31, 1, 0, time.UTC)
	tReply1 := t0.Add(9 * time.Second)
	tReply2 := t0.Add(101 * time.Second)

	// Legacy broken reconcile stored both the human prompt and the bot's follow-up
	// reply as separate foreground user_prompt runs.
	legacyReq := contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "grokbot",
			SessionID: sessID,
			Idle:      true,
			Runs: []contract.ReconcileRun{
				{
					CorrelationID:   "grok-1faecca4-req1",
					Prompt:          "Post the GPS draft",
					CreatedAt:       t0.Format(time.RFC3339),
					Finalized:       true,
					FinalizedAt:     tReply1.Format(time.RFC3339),
					CreateIfMissing: true,
					Steps:           []contract.ReconcileStep{{Key: "grok:prompt:req1", Kind: "user_prompt", Ts: t0.Format(time.RFC3339), Text: "Post the GPS draft"}},
				},
				{
					CorrelationID:   "grok-1faecca4-req2",
					Prompt:          "Your GPS post is up.",
					CreatedAt:       tReply2.Format(time.RFC3339),
					Finalized:       true,
					FinalizedAt:     tReply2.Format(time.RFC3339),
					CreateIfMissing: true,
					Steps:           []contract.ReconcileStep{{Key: "grok:prompt:req2", Kind: "user_prompt", Ts: tReply2.Format(time.RFC3339), Text: "Your GPS post is up."}},
				},
			},
		}},
	}
	if _, err := store.ApplyReconcile(ctx, legacyReq, false); err != nil {
		t.Fatalf("legacy reconcile: %v", err)
	}
	before, _ := store.ListRunsBySession(ctx, sessID)
	if len(before) != 2 {
		t.Fatalf("expected 2 runs before repair, got %d", len(before))
	}

	// Repaired reconcile attaches both replies to the human turn.
	repairedReq := contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "grokbot",
			SessionID: sessID,
			Idle:      true,
			IdleAt:    tReply2.Format(time.RFC3339),
			Runs: []contract.ReconcileRun{
				{
					CorrelationID:   "grok-1faecca4-req1",
					Prompt:          "Post the GPS draft",
					CreatedAt:       t0.Format(time.RFC3339),
					Finalized:       true,
					FinalizedAt:     tReply2.Format(time.RFC3339),
					CreateIfMissing: true,
					Steps: []contract.ReconcileStep{
						{Key: "grok:prompt:req1", Kind: "user_prompt", Ts: t0.Format(time.RFC3339), Text: "Post the GPS draft"},
						{Key: "grok:resp:t8s0", Kind: "assistant_response", Ts: tReply1.Format(time.RFC3339), Text: "Posting now."},
						{Key: "grok:resp:t8s1", Kind: "assistant_response", Ts: tReply2.Format(time.RFC3339), Text: "Your GPS post is up."},
					},
				},
			},
		}},
	}
	if _, err := store.ApplyReconcile(ctx, repairedReq, false); err != nil {
		t.Fatalf("repair reconcile: %v", err)
	}
	after, err := store.ListRunsBySession(ctx, sessID)
	if err != nil {
		t.Fatalf("ListRunsBySession: %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("expected misfiled reply run to be retired (1 run remaining), got %d: %+v", len(after), after)
	}
	if after[0].Prompt != "Post the GPS draft" {
		t.Fatalf("surviving prompt = %q", after[0].Prompt)
	}
	if after[0].FinalizedAt != tReply2.Format(time.RFC3339Nano) {
		t.Fatalf("expected finalized_at extended to %s, got %s", tReply2.Format(time.RFC3339Nano), after[0].FinalizedAt)
	}
	evs, err := store.ListEvents(ctx, after[0].ID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(evs) != 3 {
		t.Fatalf("expected 3 steps (1 prompt + 2 replies), got %d: %+v", len(evs), evs)
	}

	// Second pass must be idempotent.
	res2, err := store.ApplyReconcile(ctx, repairedReq, false)
	if err != nil {
		t.Fatalf("second repair pass: %v", err)
	}
	if res2.RunsCreated != 0 || res2.StepsInserted != 0 {
		t.Fatalf("second pass was not idempotent: %+v", res2)
	}
}

func TestApplyReconcileGrokBotRepairsLegacyAutonomousPromptRun(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "local"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	const sessID = "grok-agent-26f6cfe0-fd8f-4495-87c6-636672037e92"
	t0 := time.Date(2026, 12, 10, 2, 14, 15, 0, time.UTC)

	// Legacy reconcile stored an autonomous X Connector batch as a foreground 1-step user_prompt.
	legacyReq := contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "grokbot",
			SessionID: sessID,
			Idle:      true,
			Runs: []contract.ReconcileRun{{
				CorrelationID:   "grok-26f6cfe0-batch1",
				Prompt:          "Drafting the 03:13 Warsaw batch now.",
				CreatedAt:       t0.Format(time.RFC3339),
				Finalized:       true,
				FinalizedAt:     t0.Format(time.RFC3339),
				CreateIfMissing: true,
				Steps: []contract.ReconcileStep{
					{Key: "grok:prompt:batch1", Kind: "user_prompt", Ts: t0.Format(time.RFC3339), Text: "Drafting the 03:13 Warsaw batch now."},
				},
			}},
		}},
	}
	if _, err := store.ApplyReconcile(ctx, legacyReq, false); err != nil {
		t.Fatalf("legacy reconcile: %v", err)
	}

	// Repaired reconcile upgrades it to background schedule and replaces the fake user_prompt with real bot steps.
	repairedReq := contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "grokbot",
			SessionID: sessID,
			Idle:      true,
			Runs: []contract.ReconcileRun{{
				CorrelationID:   "grok-26f6cfe0-batch1",
				Prompt:          "Drafting the 03:13 Warsaw batch now.",
				CreatedAt:       t0.Format(time.RFC3339),
				Finalized:       true,
				FinalizedAt:     t0.Add(52 * time.Second).Format(time.RFC3339),
				IsBackground:    true,
				BackgroundKind:  "schedule",
				CreateIfMissing: true,
				Steps: []contract.ReconcileStep{
					{Key: "grok:resp:tbs3280", Kind: "assistant_response", Ts: t0.Format(time.RFC3339), Text: "Drafting the 03:13 Warsaw batch now."},
					{Key: "grok:resp:tbs3281", Kind: "assistant_response", Ts: t0.Add(45 * time.Second).Format(time.RFC3339), Text: "Reply 1"},
					{Key: "grok:resp:tbs3282", Kind: "assistant_response", Ts: t0.Add(52 * time.Second).Format(time.RFC3339), Text: "Reply 2"},
				},
			}},
		}},
	}
	if _, err := store.ApplyReconcile(ctx, repairedReq, false); err != nil {
		t.Fatalf("repaired reconcile: %v", err)
	}
	runs, err := store.ListRunsBySession(ctx, sessID)
	if err != nil {
		t.Fatalf("ListRunsBySession: %v", err)
	}
	if len(runs) != 1 || !runs[0].IsBackground || runs[0].BackgroundKind != "schedule" {
		t.Fatalf("expected 1 repaired background schedule run, got %+v", runs)
	}
	evs, err := store.ListEvents(ctx, runs[0].ID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(evs) != 3 {
		t.Fatalf("expected 3 assistant_response steps (and 0 legacy user_prompt), got %d: %+v", len(evs), evs)
	}
	for _, ev := range evs {
		if ev.Kind != "assistant_response" {
			t.Fatalf("unexpected non-assistant step after repair: %+v", ev)
		}
	}
}

func TestStoreTraceEventsDeduplicatesReconciledAndLiveEvents(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "local"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	const sessID = "gemini-agent-reverse-dedup-1"
	ts := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)

	// Reconcile creates the run and steps first.
	_, err = store.ApplyReconcile(ctx, contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "gemini",
			SessionID: sessID,
			Runs: []contract.ReconcileRun{{
				Prompt:          "Check DB mode",
				CreatedAt:       ts.Format(time.RFC3339),
				Finalized:       false,
				CreateIfMissing: true,
				Steps: []contract.ReconcileStep{
					{Key: "agy:1:prompt", Kind: "user_prompt", Ts: ts.Format(time.RFC3339), Text: "Check DB mode"},
					{Key: "agy:2:thought", Kind: "thought", Ts: ts.Add(time.Second).Format(time.RFC3339), Text: "Inspecting local store"},
					{Key: "agy:2:resp", Kind: "assistant_response", Ts: ts.Add(2 * time.Second).Format(time.RFC3339), Text: "SQLite is embedded."},
				},
			}},
		}},
	}, false)
	if err != nil {
		t.Fatalf("ApplyReconcile: %v", err)
	}

	// Delayed live OTLP spans arrive with random hex span_ids for the exact same events.
	_, rid, err := store.StoreTraceEvents(ctx, []otelmap.Event{
		{SessionID: sessID, Harness: "gemini", Kind: "user_prompt", Ts: ts.Format(time.RFC3339Nano), TsUnix: ts.UnixNano(), Text: "Check DB mode", SpanID: "1111111111111111"},
		{SessionID: sessID, Harness: "gemini", Kind: "thought", Ts: ts.Add(time.Second).Format(time.RFC3339Nano), TsUnix: ts.Add(time.Second).UnixNano(), Text: "Inspecting local store", SpanID: "2222222222222222", TotalTokens: 500},
		{SessionID: sessID, Harness: "gemini", Kind: "assistant_response", Ts: ts.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: ts.Add(2 * time.Second).UnixNano(), Text: "SQLite is embedded.", SpanID: "3333333333333333"},
	}, false)
	if err != nil {
		t.Fatalf("StoreTraceEvents: %v", err)
	}
	evs, err := store.ListEvents(ctx, rid)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(evs) != 3 {
		t.Fatalf("expected 3 deduplicated events, got %d: %+v", len(evs), evs)
	}
	if evs[1].TotalTokens != 500 {
		t.Fatalf("expected live token metadata merged onto reconciled thought, got %+v", evs[1])
	}
}

func TestDualEndpointHookStateIsolation(t *testing.T) {
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	hookScript, err := filepath.Abs(filepath.Join("..", "..", "..", ".agents", "hooks", "step23_otel.py"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(hookScript); err != nil {
		t.Skipf("hook script not found at %s: %v", hookScript, err)
	}

	// Spin up TWO independent local servers simulating dual-configured endpoints
	// (e.g. workspace dev.23step.com + global local http://127.0.0.1:8787).
	srvA, err := New(Config{DataDir: filepath.Join(t.TempDir(), "srvA"), Version: "test"})
	if err != nil {
		t.Fatalf("New srvA: %v", err)
	}
	defer srvA.Close()
	tsA := httptest.NewServer(srvA.Handler())
	defer tsA.Close()

	srvB, err := New(Config{DataDir: filepath.Join(t.TempDir(), "srvB"), Version: "test"})
	if err != nil {
		t.Fatalf("New srvB: %v", err)
	}
	defer srvB.Close()
	tsB := httptest.NewServer(srvB.Handler())
	defer tsB.Close()

	stateRoot := t.TempDir()
	convID := "dual-ep-conv-1234"
	sessID := "gemini-agent-" + convID

	runHook := func(apiURL, payload string) {
		t.Helper()
		cmd := exec.Command(pyBin, hookScript, "--api", apiURL)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = append(os.Environ(),
			"STEP23_STATE_ROOT="+stateRoot,
			"STEP23_SYNC_EXPORT=1",
			"STEP23_DISABLE_DAEMON=1",
			"STEP23_DISABLE_TURN_WATCHER=1",
			"STEP23_DISABLE_BG_WATCHER=1",
			"STEP23_DISABLE_RECONCILE=1",
			"STEP23_OTEL_KEY=local",
		)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("hook (%s) failed: %v\noutput: %s", apiURL, err, out.String())
		}
	}

	evStart, _ := json.Marshal(map[string]any{
		"hookEventName":  "BeforeAgent",
		"conversationId": convID,
		"prompt":         "Explain how SQLite loads",
	})
	evPreTool, _ := json.Marshal(map[string]any{
		"hookEventName":  "BeforeTool",
		"conversationId": convID,
		"toolCall":       map[string]any{"id": "tc-1", "name": "read_file", "args": map[string]any{"path": "store.go"}},
	})
	evPostTool, _ := json.Marshal(map[string]any{
		"hookEventName":  "AfterTool",
		"conversationId": convID,
		"toolCall":       map[string]any{"id": "tc-1", "name": "read_file", "args": map[string]any{"path": "store.go"}},
		"toolResponse":   "package localserver",
	})
	evStop, _ := json.Marshal(map[string]any{
		"hookEventName":  "AfterAgent",
		"conversationId": convID,
		"response":       "SQLite is opened in WAL mode.",
	})

	// Interleave EVERY hook event against both endpoints (exactly as repo + global hooks fire).
	for _, ev := range [][]byte{evStart, evPreTool, evPostTool, evStop} {
		runHook(tsA.URL, string(ev))
		runHook(tsB.URL, string(ev))
	}

	ctx := context.Background()
	for label, st := range map[string]*Store{"srvA": srvA.Store(), "srvB": srvB.Store()} {
		runs, err := st.ListRunsBySession(ctx, sessID)
		if err != nil {
			t.Fatalf("%s ListRunsBySession: %v", label, err)
		}
		if len(runs) != 1 {
			t.Fatalf("%s expected 1 run, got %d: %+v", label, len(runs), runs)
		}
		if runs[0].Prompt != "Explain how SQLite loads" || !runs[0].Finalized {
			t.Fatalf("%s unexpected run state: prompt=%q finalized=%v", label, runs[0].Prompt, runs[0].Finalized)
		}
		evs, err := st.ListEvents(ctx, runs[0].ID)
		if err != nil {
			t.Fatalf("%s ListEvents: %v", label, err)
		}
		var sawPrompt, sawToolCall, sawToolResult int
		for _, e := range evs {
			switch e.Kind {
			case "user_prompt":
				sawPrompt++
			case "tool_call":
				sawToolCall++
			case "tool_result":
				sawToolResult++
			}
		}
		if sawPrompt != 1 || sawToolCall != 1 || sawToolResult != 1 {
			t.Fatalf("%s expected 1 prompt, 1 tool_call, 1 tool_result, got prompt=%d call=%d result=%d (events=%+v)",
				label, sawPrompt, sawToolCall, sawToolResult, evs)
		}
	}

	// Verify legacy single-endpoint pre-seeded top-level last_run_id + mismatched last_api_base
	// is still ignored and replaced cleanly (preserves existing Cloud hook test contract).
	legacyConv := "legacy-foreign-conv-99"
	sum := sha256.Sum256([]byte("gemini-agent-" + legacyConv))
	uid := os.Getuid()
	if uid < 0 {
		uid = 0
	}
	legacyDir := filepath.Join(stateRoot, fmt.Sprintf("s23-%d-%s", uid, hex.EncodeToString(sum[:])[:12]))
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const staleForeignRID = "11111111-2222-4333-8444-555555555555"
	_ = os.WriteFile(filepath.Join(legacyDir, "last_run_id"), []byte(staleForeignRID), 0o600)
	_ = os.WriteFile(filepath.Join(legacyDir, "last_api_base"), []byte("http://127.0.0.1:1"), 0o600)

	evLegacy, _ := json.Marshal(map[string]any{
		"hookEventName":  "BeforeAgent",
		"conversationId": legacyConv,
		"prompt":         "Fresh turn after foreign endpoint",
	})
	runHook(tsB.URL, string(evLegacy))
	gotBytes, err := os.ReadFile(filepath.Join(legacyDir, "last_run_id"))
	if err != nil {
		t.Fatalf("read mirrored top-level last_run_id: %v", err)
	}
	gotRID := strings.TrimSpace(string(gotBytes))
	if gotRID == "" || gotRID == staleForeignRID {
		t.Fatalf("expected new run_id replacing foreign %q, got %q", staleForeignRID, gotRID)
	}
	if _, err := srvB.Store().GetRun(ctx, gotRID); err != nil {
		t.Fatalf("mirrored run_id %q not found in srvB: %v", gotRID, err)
	}
	// Quick HTTP check to ensure unused import net/http stays exercised via /runs/reconcile endpoint too.
	recBody, _ := json.Marshal(contract.ReconcileRequest{})
	hResp, err := http.Post(tsB.URL+"/runs/reconcile", "application/json", bytes.NewReader(recBody))
	if err != nil || hResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs/reconcile failed: err=%v resp=%v", err, hResp)
	}
	hResp.Body.Close()
}

func TestApplyReconcileLastActivityAtPreventsStaleReapDuringBackgroundTask(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "local"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	startedAt := now.Add(-35 * time.Minute)
	logActiveAt := now.Add(-20 * time.Second)
	const sessID = "gemini-agent-bg-long-1"

	run, _, err := store.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID: sessID,
		Prompt:    "Watch long CI checks",
		Source:    "otel",
	})
	if err != nil {
		t.Fatalf("CreateOrJoinRun: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`UPDATE runs SET created_at = ?, created_unix = ?, updated_unix = ? WHERE id = ?`,
		startedAt.Format(time.RFC3339Nano), startedAt.UnixNano(), startedAt.UnixNano(), run.ID,
	); err != nil {
		t.Fatal(err)
	}

	// Reconcile reports the run is still open with fresh LastActivityAt from the background task log.
	if _, err := store.ApplyReconcile(ctx, contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:        "antigravity-app",
			SessionID:      sessID,
			ConversationID: "bg-long-1",
			Idle:           false,
			Runs: []contract.ReconcileRun{{
				RunID:          run.ID,
				Prompt:         "Watch long CI checks",
				CreatedAt:      startedAt.Format(time.RFC3339Nano),
				Finalized:      false,
				LastActivityAt: logActiveAt.Format(time.RFC3339Nano),
			}},
		}},
	}, false); err != nil {
		t.Fatalf("ApplyReconcile: %v", err)
	}

	reaped, err := store.ReapStaleRuns(ctx, 30*time.Minute, now)
	if err != nil {
		t.Fatalf("ReapStaleRuns: %v", err)
	}
	if reaped != 0 {
		t.Fatalf("expected active background-task run not to be reaped, got reaped=%d", reaped)
	}
	got, err := store.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Finalized {
		t.Fatalf("expected run to remain unfinalized while LastActivityAt is fresh, got %+v", got)
	}
}
