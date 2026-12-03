package localserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/cli/pkg/reconcile"
)

func TestLocalServerReconcileClearsDeletedWaitingForUserRun(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	srv, err := New(Config{
		DataDir:         dataDir,
		StaleRunTimeout: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	const (
		host   = "mac-local.test"
		convID = "289eaf95-8a5d-43f9-a086-0e51a5d475db"
		sessID = "gemini-agent-" + convID
	)
	created := time.Now().UTC().Add(-3 * time.Minute)
	run, _, err := srv.Store().CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      sessID,
		ConversationID: convID,
		SessionTitle:   "Interactive Question Prompting",
		Prompt:         "Ask me a question",
		Hostname:       host,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Backdate created_at past the 2m vanished-conversation grace window.
	if _, err := srv.Store().db.ExecContext(ctx,
		`UPDATE runs SET created_at = ?, created_unix = ?, updated_unix = ?, harness = 'gemini' WHERE id = ?`,
		created.Format(time.RFC3339Nano), created.UnixNano(), created.UnixNano(), run.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store().StoreTraceEvents(ctx, []otelmap.Event{
		{
			RunID:     run.ID,
			SessionID: sessID,
			Kind:      "user_prompt",
			Ts:        created.Format(time.RFC3339Nano),
			TsUnix:    created.UnixNano(),
			Harness:   "gemini",
			Hostname:  host,
			Text:      "Ask me a question",
			SpanID:    "span-prompt-1",
		},
		{
			RunID:     run.ID,
			SessionID: sessID,
			Kind:      "tool_call",
			Ts:        created.Add(10 * time.Second).Format(time.RFC3339Nano),
			TsUnix:    created.Add(10 * time.Second).UnixNano(),
			ToolName:  "ask_question",
			Harness:   "gemini",
			Hostname:  host,
			Text:      "ask_question",
			Args:      `{"questions":[{"question":"What would you like to work on today?"}]}`,
			SpanID:    "span-ask-1",
		},
	}, false); err != nil {
		t.Fatal(err)
	}

	// Verify run starts in waiting_for_user on both StepDocument and LiveSnapshot.
	docBefore, _, err := srv.buildStepDocument(ctx, ts.URL, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if docBefore.Finalized || docBefore.StepStatus != contract.StepStatusWaitingForUser {
		t.Fatalf("before reconcile: finalized=%v status=%q, want open waiting_for_user", docBefore.Finalized, docBefore.StepStatus)
	}

	// Set up an empty healthy Antigravity store (conversation was deleted from both brain/ and SQLite).
	agyRoot := t.TempDir()
	brainDir := filepath.Join(agyRoot, "brain")
	if err := os.MkdirAll(brainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY, title TEXT, step_count INTEGER, last_modified_time TEXT,
		workspace_uris TEXT, status TEXT, agent_name TEXT, parent_conversation_id TEXT,
		nesting_depth INTEGER, not_fully_idle INTEGER, killed INTEGER,
		last_user_input_step_index INTEGER, raw_summary BLOB
	)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	st, err := reconcile.RunOnce(ctx, reconcile.Options{
		API:          ts.URL,
		Token:        "local",
		Hostname:     host,
		StateDir:     filepath.Join(agyRoot, "state"),
		Hermetic:     true,
		AgySummaryDB: dbPath,
		AgyBrainDir:  brainDir,
	})
	if err != nil {
		t.Fatalf("reconcile.RunOnce failed: %v", err)
	}
	if st.RunsFinalized != 1 {
		t.Fatalf("expected 1 finalized run, got stats=%+v", st)
	}

	// StepDocument must now be finalized as stopped_by_user ("Conversation deleted"), NOT waiting_for_user.
	docAfter, _, err := srv.buildStepDocument(ctx, ts.URL, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !docAfter.Finalized || docAfter.StepStatus != contract.StepStatusStoppedByUser || docAfter.StepStatusDetail != "Conversation deleted" {
		t.Fatalf("after reconcile StepDocument = (finalized=%v status=%q detail=%q), want stopped_by_user / Conversation deleted",
			docAfter.Finalized, docAfter.StepStatus, docAfter.StepStatusDetail)
	}

	// LiveSnapshot must show stopped (not waiting_for_user and not completed/Done).
	snapRes, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	defer snapRes.Body.Close()
	var snap LiveSnapshot
	if err := json.NewDecoder(snapRes.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 agent in live snapshot, got %d", len(snap.Agents))
	}
	ag := snap.Agents[0]
	if ag.Running || !ag.Finalized || ag.Status != contract.StepStatusStoppedByUser || ag.Stage != "stopped" {
		t.Fatalf("unexpected live agent after deletion reconcile: running=%v finalized=%v status=%q stage=%q",
			ag.Running, ag.Finalized, ag.Status, ag.Stage)
	}

	// OpenReconcileRuns must now be empty.
	openRuns, err := srv.Store().OpenReconcileRuns(ctx, host)
	if err != nil {
		t.Fatal(err)
	}
	if len(openRuns) != 0 {
		t.Fatalf("expected 0 open reconcile runs after finalize, got %+v", openRuns)
	}
}

func TestLocalServerStaleRunReaperClosesAbandonedWaitingForUser(t *testing.T) {
	ctx := context.Background()
	srv, err := New(Config{
		DataDir:         t.TempDir(),
		StaleRunTimeout: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	now := time.Now().UTC()
	staleAt := now.Add(-35 * time.Minute)
	freshAt := now.Add(-5 * time.Minute)

	// 1. Abandoned waiting_for_user run (>30m inactive) -> reaped as inactive_timeout.
	waitRun, _, err := srv.Store().CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID: "gemini-agent-stale-wait",
		Prompt:    "Ask me a question",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store().StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     waitRun.ID,
		SessionID: "gemini-agent-stale-wait",
		Kind:      "tool_call",
		Ts:        staleAt.Format(time.RFC3339Nano),
		TsUnix:    staleAt.UnixNano(),
		ToolName:  "ask_question",
		Args:      `{"questions":[{"question":"Still there?"}]}`,
		SpanID:    "stale-ask-1",
	}}, false); err != nil {
		t.Fatal(err)
	}
	_, _ = srv.Store().db.ExecContext(ctx,
		`UPDATE runs SET created_at = ?, created_unix = ?, updated_unix = ? WHERE id = ?`,
		staleAt.Format(time.RFC3339Nano), staleAt.UnixNano(), staleAt.UnixNano(), waitRun.ID,
	)

	// 2. Stale run that already emitted assistant_response -> reaped as completed.
	doneRun, _, err := srv.Store().CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID: "gemini-agent-stale-done",
		Prompt:    "Say hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store().StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     doneRun.ID,
		SessionID: "gemini-agent-stale-done",
		Kind:      "assistant_response",
		Ts:        staleAt.Format(time.RFC3339Nano),
		TsUnix:    staleAt.UnixNano(),
		Text:      "Hello!",
		SpanID:    "stale-resp-1",
	}}, false); err != nil {
		t.Fatal(err)
	}
	_, _ = srv.Store().db.ExecContext(ctx,
		`UPDATE runs SET created_at = ?, created_unix = ?, updated_unix = ? WHERE id = ?`,
		staleAt.Format(time.RFC3339Nano), staleAt.UnixNano(), staleAt.UnixNano(), doneRun.ID,
	)

	// 3. Recent waiting_for_user run (5m old) -> MUST stay open.
	freshRun, _, err := srv.Store().CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID: "gemini-agent-fresh-wait",
		Prompt:    "Recent question",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store().StoreTraceEvents(ctx, []otelmap.Event{{
		RunID:     freshRun.ID,
		SessionID: "gemini-agent-fresh-wait",
		Kind:      "tool_call",
		Ts:        freshAt.Format(time.RFC3339Nano),
		TsUnix:    freshAt.UnixNano(),
		ToolName:  "ask_question",
		Args:      `{"questions":[{"question":"Proceed?"}]}`,
		SpanID:    "fresh-ask-1",
	}}, false); err != nil {
		t.Fatal(err)
	}
	_, _ = srv.Store().db.ExecContext(ctx,
		`UPDATE runs SET created_at = ?, created_unix = ?, updated_unix = ? WHERE id = ?`,
		freshAt.Format(time.RFC3339Nano), freshAt.UnixNano(), freshAt.UnixNano(), freshRun.ID,
	)

	// Trigger lazy stale reaping via /app/live/snapshot.
	res, err := http.Get(ts.URL + "/app/live/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	waitDoc, _, err := srv.buildStepDocument(ctx, ts.URL, waitRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !waitDoc.Finalized || waitDoc.StepStatus != contract.StepStatusInactive {
		t.Fatalf("stale waiting_for_user run got finalized=%v status=%q, want finalized inactive_timeout", waitDoc.Finalized, waitDoc.StepStatus)
	}

	doneDoc, _, err := srv.buildStepDocument(ctx, ts.URL, doneRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !doneDoc.Finalized || doneDoc.StepStatus != contract.StepStatusCompleted {
		t.Fatalf("stale answered run got finalized=%v status=%q, want finalized completed", doneDoc.Finalized, doneDoc.StepStatus)
	}

	freshDoc, _, err := srv.buildStepDocument(ctx, ts.URL, freshRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshDoc.Finalized || freshDoc.StepStatus != contract.StepStatusWaitingForUser {
		t.Fatalf("fresh waiting_for_user run got finalized=%v status=%q, want open waiting_for_user", freshDoc.Finalized, freshDoc.StepStatus)
	}
}

func TestReopenRunRemovesStaleManifestOnDisk(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC()
	run, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID: "gemini-agent-reopen-man",
		Prompt:    "Work on feature",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinalizeRun(ctx, run.ID, contract.FinalizeRequest{Outcome: "completed"}); err != nil {
		t.Fatal(err)
	}
	manPath := filepath.Join(dataDir, "runs", run.ID, "manifest.json")
	if _, err := os.Stat(manPath); err != nil {
		t.Fatalf("expected manifest.json after finalize: %v", err)
	}

	// Reopen via active ApplyReconcile.
	_, err = st.ApplyReconcile(ctx, contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{{
			Harness:   "gemini",
			SessionID: "gemini-agent-reopen-man",
			Idle:      false,
			Runs: []contract.ReconcileRun{{
				RunID:     run.ID,
				Prompt:    "Work on feature",
				CreatedAt: now.Format(time.RFC3339Nano),
				Finalized: false,
				Steps: []contract.ReconcileStep{{
					Key:  "agy:0:prompt",
					Kind: "user_prompt",
					Ts:   now.Format(time.RFC3339Nano),
					Text: "Work on feature",
				}},
			}},
		}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Finalized {
		t.Fatalf("expected reopened run to have finalized=false, got %+v err=%v", got, err)
	}
	if _, err := os.Stat(manPath); !os.IsNotExist(err) {
		t.Fatalf("expected stale manifest.json to be removed upon reopen, stat err=%v", err)
	}
}
