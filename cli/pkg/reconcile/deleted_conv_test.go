package reconcile

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func createEmptyAgySummaryDB(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (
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
	)`); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileFinalizesDeletedAntigravityConversation(t *testing.T) {
	now := time.Now().UTC()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	brainDir := filepath.Join(dir, "brain")
	hookTmp := filepath.Join(dir, "tmp")
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(brainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hookTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	createEmptyAgySummaryDB(t, dbPath)

	const (
		host       = "mac-test.local"
		deletedCID = "289eaf95-8a5d-43f9-a086-0e51a5d475db"
		deletedSID = "gemini-agent-" + deletedCID
		deletedRID = "35faff04-d13e-45f2-8e64-7a1ef8cea4e5"
		wakeupSID  = deletedSID + "-wakeup-1"
		wakeupRID  = "45faff04-d13e-45f2-8e64-7a1ef8cea4e6"

		vanishedOldCID = "aaaaaaaa-1111-4222-8333-bbbbbbbbbbbb"
		vanishedOldSID = "gemini-agent-" + vanishedOldCID
		vanishedOldRID = "11111111-2222-4333-8444-555555555555"

		tooFreshCID = "cccccccc-1111-4222-8333-dddddddddddd"
		tooFreshSID = "gemini-agent-" + tooFreshCID
		tooFreshRID = "22222222-2222-4333-8444-555555555555"

		otherHostCID = "eeeeeeee-1111-4222-8333-ffffffffffff"
		otherHostSID = "gemini-agent-" + otherHostCID
		otherHostRID = "33333333-2222-4333-8444-555555555555"
	)

	var received []contract.ReconcileSession
	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/runs/reconcile/open":
			_ = json.NewEncoder(w).Encode(contract.OpenReconcileRunsResponse{
				Runs: []contract.OpenReconcileRun{
					{
						RunID:          deletedRID,
						SessionID:      deletedSID,
						ConversationID: deletedCID,
						Harness:        "gemini",
						Hostname:       host,
						CreatedAt:      now.Add(-25 * time.Second).Format(time.RFC3339Nano),
					},
					{
						RunID:          wakeupRID,
						SessionID:      wakeupSID,
						ConversationID: deletedCID,
						Harness:        "gemini",
						Hostname:       host,
						CreatedAt:      now.Add(-20 * time.Second).Format(time.RFC3339Nano),
						IsBackground:   true,
					},
					{
						RunID:          vanishedOldRID,
						SessionID:      vanishedOldSID,
						ConversationID: vanishedOldCID,
						Harness:        "gemini",
						Hostname:       host,
						CreatedAt:      now.Add(-3 * time.Minute).Format(time.RFC3339Nano),
					},
					{
						RunID:          tooFreshRID,
						SessionID:      tooFreshSID,
						ConversationID: tooFreshCID,
						Harness:        "gemini",
						Hostname:       host,
						CreatedAt:      now.Add(-30 * time.Second).Format(time.RFC3339Nano),
					},
					{
						RunID:          otherHostRID,
						SessionID:      otherHostSID,
						ConversationID: otherHostCID,
						Harness:        "gemini",
						Hostname:       "other-host.local",
						CreatedAt:      now.Add(-5 * time.Minute).Format(time.RFC3339Nano),
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/runs/reconcile":
			var req contract.ReconcileRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			received = append(received, req.Sessions...)
			_ = json.NewEncoder(w).Encode(contract.ReconcileResponse{OK: true, RunsFinalized: len(req.Sessions)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	// Write a local hook conv file for deletedCID with finalized=false AND a LIVE harness_pid
	// (simulating Antigravity staying open after the user deletes one conversation).
	// Its transcript_path points into brain/<deletedCID>/ which no longer exists.
	deletedTP := filepath.Join(brainDir, deletedCID, ".system_generated", "logs", "transcript_full.jsonl")
	convFile := filepath.Join(hookTmp, fmt.Sprintf("s23-%d-conv-deleted00001.json", os.Getuid()))
	convPayload, _ := json.Marshal(map[string]any{
		"run_id":          deletedRID,
		"session_id":      deletedSID,
		"conversation_id": deletedCID,
		"api_base":        serverURL,
		"transcript_path": deletedTP,
		"finalized":       false,
		"harness_pid":     os.Getpid(),
	})
	if err := os.WriteFile(convFile, convPayload, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := RunOnce(context.Background(), Options{
		API:          serverURL,
		Token:        "test-token",
		Hostname:     host,
		StateDir:     stateDir,
		Hermetic:     true,
		AgySummaryDB: dbPath,
		AgyBrainDir:  brainDir,
		HookTempDir:  hookTmp,
	})
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}

	bySess := make(map[string]contract.ReconcileSession, len(received))
	for _, s := range received {
		bySess[s.SessionID] = s
	}

	// 1. Deleted conversation with vanished transcript must be finalized immediately (even at 25s with live harness_pid).
	delSess, ok := bySess[deletedSID]
	if !ok {
		t.Fatalf("expected deleted conversation %s to be reconciled, got sessions=%v", deletedSID, bySess)
	}
	if !delSess.Idle || len(delSess.Runs) != 1 || !delSess.Runs[0].Finalized {
		t.Fatalf("expected finalized idle session for deleted conversation, got %+v", delSess)
	}
	if delSess.Runs[0].RunID != deletedRID || delSess.Runs[0].Outcome != contract.StepStatusStoppedByUser || delSess.Runs[0].Reason != "Conversation deleted" {
		t.Fatalf("unexpected deleted run payload: %+v", delSess.Runs[0])
	}

	// 2. Synthetic wakeup child of the deleted parent conversation must also be finalized immediately.
	if wSess, ok := bySess[wakeupSID]; !ok || !wSess.Idle || !wSess.IsBackground {
		t.Fatalf("expected orphaned wakeup child %s of deleted parent to be reconciled idle, got ok=%v sess=%+v", wakeupSID, ok, wSess)
	}

	// 3. Vanished conversation past the 2m grace period (even without conv file) must be finalized as Conversation deleted.
	oldSess, ok := bySess[vanishedOldSID]
	if !ok || !oldSess.Idle || len(oldSess.Runs) != 1 || oldSess.Runs[0].Outcome != contract.StepStatusStoppedByUser {
		t.Fatalf("expected 3m vanished conversation %s to finalize as stopped_by_user, got ok=%v sess=%+v", vanishedOldSID, ok, oldSess)
	}

	// 4. Fresh conversation (<2m, no deleted transcript proof) must NOT be finalized yet.
	if _, ok := bySess[tooFreshSID]; ok {
		t.Fatalf("expected 30s conversation without local deletion proof to remain open, got %+v", bySess[tooFreshSID])
	}

	// 5. Run from a different hostname must NOT be finalized by this machine.
	if _, ok := bySess[otherHostSID]; ok {
		t.Fatalf("expected foreign-host conversation %s to be ignored, got %+v", otherHostSID, bySess[otherHostSID])
	}
}

func TestReconcileSkipsDeletionWhenStoreNotPresent(t *testing.T) {
	now := time.Now().UTC()
	stateDir := filepath.Join(t.TempDir(), "state")

	var sentCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/runs/reconcile/open":
			_ = json.NewEncoder(w).Encode(contract.OpenReconcileRunsResponse{
				Runs: []contract.OpenReconcileRun{{
					RunID:          "99999999-2222-4333-8444-555555555555",
					SessionID:      "gemini-agent-no-store-conv",
					ConversationID: "no-store-conv",
					Harness:        "gemini",
					Hostname:       "mac-test.local",
					CreatedAt:      now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/runs/reconcile":
			sentCount++
			_ = json.NewEncoder(w).Encode(contract.ReconcileResponse{OK: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Hermetic with no Antigravity store configured -> storeHealthy["gemini"] is false -> must NOT finalize.
	if _, err := RunOnce(context.Background(), Options{
		API:      srv.URL,
		Token:    "test-token",
		Hostname: "mac-test.local",
		StateDir: stateDir,
		Hermetic: true,
	}); err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if sentCount != 0 {
		t.Fatalf("expected 0 reconcile posts when harness store is absent, got %d", sentCount)
	}
}

func TestReconcileDoesNotAutoFinalizeBgTaskWhileParentBusy(t *testing.T) {
	now := time.Now().UTC()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	brainDir := filepath.Join(dir, "brain")
	stateDir := filepath.Join(dir, "state")
	const (
		host      = "mac-test.local"
		parentCID = "3d5159d6-3dde-4568-808a-7166d26a0d9d"
		parentSID = "gemini-agent-" + parentCID
		bgSID     = parentSID + "-bg-task-392"
	)
	logsDir := filepath.Join(brainDir, parentCID, ".system_generated", "logs")
	tasksDir := filepath.Join(brainDir, parentCID, ".system_generated", "tasks")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskLog := filepath.Join(tasksDir, "task-392.log")
	if err := os.WriteFile(taskLog, []byte("still running...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(logsDir, "transcript.jsonl")
	lines := fmt.Sprintf(
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-09T14:45:48Z","content":"push and merge"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T14:47:58Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"gh pr checks --watch\""}}]}`+"\n"+
			`{"step_index":2,"type":"GENERIC","status":"RUNNING","created_at":"2026-12-09T14:48:06Z","content":"Tool is running as a background task with task id: %s/task-392\nTask logs are available at: file://%s\n"}`+"\n"+
			`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T14:48:13Z","content":"Watching PR checks now."}`+"\n",
		parentCID, filepath.ToSlash(taskLog),
	)
	if err := os.WriteFile(tp, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	mod12m := now.Add(-12 * time.Minute)
	_ = os.Chtimes(tp, mod12m, mod12m)

	createEmptyAgySummaryDB(t, dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, 'Busy parent', 4, ?, '[]', 'CASCADE_RUN_STATUS_IDLE', '', '', 0, 1, 0, 0, NULL)`,
		parentCID, mod12m.Format("2006-01-02 15:04:05.000000+00:00")); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	var received []contract.ReconcileSession
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/runs/reconcile/open":
			_ = json.NewEncoder(w).Encode(contract.OpenReconcileRunsResponse{
				Runs: []contract.OpenReconcileRun{
					{
						RunID:          "da6b767c-0944-4dd5-9826-41286ebac684",
						SessionID:      parentSID,
						ConversationID: parentCID,
						Harness:        "gemini",
						Hostname:       host,
						CreatedAt:      now.Add(-15 * time.Minute).Format(time.RFC3339Nano),
					},
					{
						RunID:          "da6b767c-0944-4dd5-9826-41286ebac685",
						SessionID:      bgSID,
						ConversationID: parentCID,
						Harness:        "gemini",
						Hostname:       host,
						CreatedAt:      now.Add(-14 * time.Minute).Format(time.RFC3339Nano),
						IsBackground:   true,
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/runs/reconcile":
			var req contract.ReconcileRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode reconcile: %v", err)
			}
			received = append(received, req.Sessions...)
			_ = json.NewEncoder(w).Encode(contract.ReconcileResponse{OK: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := RunOnce(context.Background(), Options{
		API:          srv.URL,
		Token:        "test-token",
		Hostname:     host,
		StateDir:     stateDir,
		Hermetic:     true,
		AgySummaryDB: dbPath,
		AgyBrainDir:  brainDir,
	}); err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}

	for _, s := range received {
		if s.SessionID == bgSID && s.Idle {
			t.Fatalf("synthetic bg-task session %s was auto-finalized at 14m while parent was still busy: %+v", bgSID, s)
		}
		if s.SessionID == parentSID && s.Idle {
			t.Fatalf("parent session %s was marked idle while background task was still running: %+v", parentSID, s)
		}
	}
}
