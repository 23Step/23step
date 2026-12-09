package reconcile

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	agyPrompt  = `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-11-26T12:39:21Z","content":"<USER_REQUEST>\nCreate an MCP API for plugins\n</USER_REQUEST>"}`
	agyTool    = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-26T12:52:06Z","thinking":"Inspecting schema","tool_calls":[{"name":"edit_file","args":{"Path":"\"db.go\""}}]}`
	agyResult  = `{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-11-26T12:52:49Z","content":"Made 1 replacement"}`
	agyRunning = `{"step_index":2,"type":"GENERIC","status":"RUNNING","created_at":"2026-11-26T12:52:49Z","content":"Tool is running as a background task"}`
	agyBigCall = `{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-26T12:52:55Z","thinking":"Writing large pluginops module","tool_calls":[{"name":"write_file","args":{"Path":"\"pluginops.go\""}}]}`
	agyFinal   = `{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-26T13:10:00Z","content":"Implemented the Plugin MCP API across all plugins."}`
	agyCancel  = `{"step_index":4,"type":"PLANNER_RESPONSE","status":"CANCELED","created_at":"2026-11-26T13:10:00Z","content":""}`
)

func TestAgyIdleWaitsForOutstandingWork(t *testing.T) {
	cases := []struct {
		name        string
		hasDBStatus bool
		dbIdle      bool
		dbKilled    bool
		quiet       time.Duration
		lines       []string
		wantIdle    bool
		wantKilled  bool
	}{
		{
			name:        "missing_db_model_streaming_large_tool_call_6m",
			hasDBStatus: false,
			dbIdle:      false,
			quiet:       6 * time.Minute,
			lines:       []string{agyPrompt, agyTool, agyResult, agyBigCall},
			wantIdle:    false,
		},
		{
			name:        "missing_db_after_tool_result_awaiting_model_6m",
			hasDBStatus: false,
			dbIdle:      false,
			quiet:       6 * time.Minute,
			lines:       []string{agyPrompt, agyTool, agyResult},
			wantIdle:    false,
		},
		{
			name:        "missing_db_abandoned_mid_turn_31m",
			hasDBStatus: false,
			dbIdle:      false,
			quiet:       31 * time.Minute,
			lines:       []string{agyPrompt, agyTool, agyResult},
			wantIdle:    true,
		},
		{
			name:        "missing_db_completed_reply_recent_30s",
			hasDBStatus: false,
			dbIdle:      false,
			quiet:       30 * time.Second,
			lines:       []string{agyPrompt, agyTool, agyResult, agyFinal},
			wantIdle:    false,
		},
		{
			name:        "missing_db_completed_reply_3m",
			hasDBStatus: false,
			dbIdle:      false,
			quiet:       3 * time.Minute,
			lines:       []string{agyPrompt, agyTool, agyResult, agyFinal},
			wantIdle:    true,
		},
		{
			name:        "db_running_model_streaming_6m",
			hasDBStatus: true,
			dbIdle:      false,
			quiet:       6 * time.Minute,
			lines:       []string{agyPrompt, agyTool, agyResult, agyBigCall},
			wantIdle:    false,
		},
		{
			name:        "db_idle_completed_reply_immediate",
			hasDBStatus: true,
			dbIdle:      true,
			quiet:       time.Second,
			lines:       []string{agyPrompt, agyTool, agyResult, agyFinal},
			wantIdle:    true,
		},
		{
			name:        "db_idle_transient_blip_while_tool_call_just_emitted",
			hasDBStatus: true,
			dbIdle:      true,
			quiet:       15 * time.Second,
			lines:       []string{agyPrompt, agyTool},
			wantIdle:    false,
		},
		{
			name:        "db_idle_transient_blip_while_generic_running",
			hasDBStatus: true,
			dbIdle:      true,
			quiet:       5 * time.Minute,
			lines:       []string{agyPrompt, agyTool, agyRunning},
			wantIdle:    false,
		},
		{
			name:        "canceled_in_transcript",
			hasDBStatus: false,
			dbIdle:      false,
			quiet:       time.Second,
			lines:       []string{agyPrompt, agyTool, agyCancel},
			wantIdle:    true,
			wantKilled:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tp := filepath.Join(dir, "transcript.jsonl")
			if err := os.WriteFile(tp, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			mod := now.Add(-tc.quiet)
			if err := os.Chtimes(tp, mod, mod); err != nil {
				t.Fatal(err)
			}

			runs, idle, _, killed := parseAgyTranscriptRuns(tp, false, tc.hasDBStatus, tc.dbIdle, tc.dbKilled, now)
			if len(runs) != 1 {
				t.Fatalf("expected 1 run, got %d", len(runs))
			}
			if idle != tc.wantIdle || runs[0].Finalized != tc.wantIdle || killed != tc.wantKilled || runs[0].Killed != tc.wantKilled {
				t.Fatalf("got idle=%v finalized=%v killed=%v, want idle=%v killed=%v",
					idle, runs[0].Finalized, killed, tc.wantIdle, tc.wantKilled)
			}
		})
	}
}

func TestCollectAntigravitySpaceTimestampAndWALRead(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	brainDir := filepath.Join(dir, "brain")

	writerDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writerDB.Close() })
	writerDB.SetMaxOpenConns(1)

	if _, err := writerDB.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;`); err != nil {
		t.Fatal(err)
	}
	if _, err := writerDB.Exec(`CREATE TABLE conversation_summaries (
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

	// Insert an active conversation whose row lives only in the uncheckpointed -wal
	// and uses Antigravity's space-separated timestamp format ("YYYY-MM-DD HH:MM:SS.ffffff+00:00").
	now := time.Now().UTC()
	spaceTS := now.Add(-1 * time.Minute).Format("2006-01-02 15:04:05.000000+00:00")
	convID := "921734bd-227f-47c2-a821-3f35732f1185"
	if _, err := writerDB.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, 152, ?, '[]', 'CASCADE_RUN_STATUS_RUNNING', '', '', 0, 1, 0, -1, NULL)`,
		convID, "MCP API for Plugin Tasks", spaceTS); err != nil {
		t.Fatal(err)
	}

	logDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(logDir, "transcript.jsonl")
	if err := os.WriteFile(tp, []byte(strings.Join([]string{agyPrompt, agyTool, agyResult, agyBigCall}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Simulate 5m40s quiet transcript while streaming 30k output tokens.
	quietMod := now.Add(-340 * time.Second)
	if err := os.Chtimes(tp, quietMod, quietMod); err != nil {
		t.Fatal(err)
	}

	cutoff := now.Add(-15 * time.Minute)
	sessions := collectAntigravitySessions(ctx, Options{
		Hermetic:     true,
		AgySummaryDB: dbPath,
		AgyBrainDir:  brainDir,
	}, cutoff, map[string]bool{}, map[string]gitMeta{})

	var got *contract.ReconcileSession
	for i := range sessions {
		if sessions[i].ConversationID == convID {
			got = &sessions[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("expected active WAL session %s to be collected, got %+v", convID, sessions)
	}
	if got.Idle {
		t.Fatalf("expected active WAL session to have Idle=false, got %+v", *got)
	}
	if got.SessionTitle != "MCP API for Plugin Tasks" {
		t.Fatalf("expected WAL row title, got %q", got.SessionTitle)
	}
	if len(got.Runs) != 1 || got.Runs[0].Finalized || got.Runs[0].Killed {
		t.Fatalf("expected single unfinalized non-killed run during 5m40s model streaming, got %+v", got.Runs)
	}
}

func TestAgyAndGeminiCLIWaitingForUserReconciliation(t *testing.T) {
	now := time.Now().UTC()
	dir := t.TempDir()

	// 1. Antigravity transcript with sibling update_focus GENERIC done, while ask_question is still unanswered.
	askCall := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-26T21:50:50Z","tool_calls":[{"name":"update_focus","args":{"focus":"\"Waiting on scope choice\""}},{"name":"ask_question","args":{"questions":"[{\"question\":\"Which environment should we target?\"}]"}}]}`
	focusGeneric := `{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-11-26T21:50:51Z","content":"Created At: 2026-11-26T21:50:50Z\nCompleted At: 2026-11-26T21:50:51Z\nOK"}`
	askAnsweredGeneric := `{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-11-26T21:54:15Z","content":"Created At: 2026-11-26T21:50:50Z\nCompleted At: 2026-11-26T21:54:15Z\nQ1: Which environment should we target?\nA1: Production"}`

	tp := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(tp, []byte(strings.Join([]string{agyPrompt, askCall, focusGeneric}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mod := now.Add(-5 * time.Minute)
	_ = os.Chtimes(tp, mod, mod)

	runs, idle, _, _ := parseAgyTranscriptRuns(tp, false, true, true, false, now)
	if idle || len(runs) != 1 || runs[0].Finalized {
		t.Fatalf("expected pending ask_question run to stay live even across DB IDLE blip at 5m, got idle=%v runs=%+v", idle, runs)
	}
	lastStep := runs[0].Steps[len(runs[0].Steps)-1]
	if lastStep.Kind != "tool_call" || lastStep.ToolName != "ask_question" {
		t.Fatalf("expected last step to be ask_question tool_call, got %+v", lastStep)
	}

	// Once the user answers ask_question (GENERIC DONE), tool_result is emitted so waiting_for_user clears.
	if err := os.WriteFile(tp, []byte(strings.Join([]string{agyPrompt, askCall, focusGeneric, askAnsweredGeneric}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runsAns, _, _, _ := parseAgyTranscriptRuns(tp, false, true, false, false, now)
	if len(runsAns) != 1 {
		t.Fatalf("expected 1 run after answer, got %d", len(runsAns))
	}
	lastAns := runsAns[0].Steps[len(runsAns[0].Steps)-1]
	if lastAns.Kind != "tool_result" || lastAns.ToolName != "ask_question" || !strings.Contains(lastAns.Result, "A1: Production") {
		t.Fatalf("expected answered GENERIC step to emit ask_question tool_result, got %+v", lastAns)
	}

	// 2. Gemini CLI session-*.json waiting on ask_user or awaiting_approval stays open past 2m and marks status.
	gcliPath := filepath.Join(dir, "session-wait.json")
	gcliPendingApproval := `{
		"sessionId": "gcli-sess-wait-1",
		"startTime": "2026-11-26T21:50:00Z",
		"lastUpdated": "2026-11-26T21:51:00Z",
		"messages": [
			{"id": "m1", "timestamp": "2026-11-26T21:50:00Z", "type": "user", "content": "Deploy staging"},
			{"id": "m2", "timestamp": "2026-11-26T21:51:00Z", "type": "gemini", "model": "gemini-2.5-pro", "toolCalls": [
				{"id": "tc1", "name": "run_shell_command", "args": {"command": "./deploy.sh"}, "status": "awaiting_approval"}
			]}
		]
	}`
	if err := os.WriteFile(gcliPath, []byte(gcliPendingApproval), 0o600); err != nil {
		t.Fatal(err)
	}
	sessWait, ok := parseGeminiCLISessionFile(gcliPath, now.Add(-5*time.Minute), nil, now.Add(-15*time.Minute), now)
	if !ok || sessWait.Idle || len(sessWait.Runs) != 1 || sessWait.Runs[0].Finalized {
		t.Fatalf("expected Gemini CLI awaiting_approval session to stay unfinalized at 5m, got ok=%v sess=%+v", ok, sessWait)
	}
	if sessWait.Harness != "gemini-cli" {
		t.Fatalf("expected Gemini CLI session Harness=%q, got %q", "gemini-cli", sessWait.Harness)
	}
	gLast := sessWait.Runs[0].Steps[len(sessWait.Runs[0].Steps)-1]
	if gLast.Kind != "tool_call" || gLast.Status != contract.StepStatusWaitingForUser || gLast.Text != "Waiting for approval: run_shell_command" {
		t.Fatalf("expected awaiting_approval tool_call to carry waiting_for_user status, got %+v", gLast)
	}
}

func TestInferAgyStoreHarness(t *testing.T) {
	cases := []struct {
		summaryDB string
		brainDir  string
		want      string
	}{
		{"/Users/alice/.gemini/antigravity/conversation_summaries.db", "/Users/alice/.gemini/antigravity/brain", "antigravity-app"},
		{"/Users/alice/.gemini/antigravity-cli/conversation_summaries.db", "/Users/alice/.gemini/antigravity-cli/brain", "antigravity-cli"},
		{"/Users/alice/.gemini/antigravity-ide/conversation_summaries.db", "/Users/alice/.gemini/antigravity-ide/brain", "antigravity-ide"},
		{"C:\\Users\\alice\\.gemini\\antigravity-cli\\conversation_summaries.db", "", "antigravity-cli"},
		{"C:\\Users\\alice\\.gemini\\antigravity\\brain", "", "antigravity-app"},
		{"/var/lib/custom/antigravity-ide/conversation_summaries.db", "", "antigravity-ide"},
		{"/Users/alice/.gemini/antigravity-backup/conversation_summaries.db", "/Users/alice/.gemini/antigravity-backup/brain", "gemini"},
		{"/Users/alice/.gemini/antigravity/worktrees/repo/tmp/conversation_summaries.db", "", "gemini"},
		{"/Users/alice/.gemini/antigravity/worktrees/repo/.gemini/antigravity-cli/brain", "", "antigravity-cli"},
		{"/tmp/test/conversation_summaries.db", "/tmp/test/brain", "gemini"},
	}
	for _, tc := range cases {
		if got := inferAgyStoreHarness(tc.summaryDB, tc.brainDir); got != tc.want {
			t.Fatalf("inferAgyStoreHarness(%q, %q) = %q, want %q", tc.summaryDB, tc.brainDir, got, tc.want)
		}
	}
}

func pathToFileURI(p string) string {
	slashed := filepath.ToSlash(p)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return "file://" + slashed
}

func TestCleanWorkspaceURIWindowsDriveForms(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"file:///Users/alice/project", filepath.Clean("/Users/alice/project")},
		{"file:///C:/Users/alice/task-392.log", filepath.Clean("C:/Users/alice/task-392.log")},
		{"file://C:/Users/alice/task-392.log", filepath.Clean("C:/Users/alice/task-392.log")},
		{"file:///c%3A/Users/alice/task-392.log", filepath.Clean("c:/Users/alice/task-392.log")},
	}
	for _, tc := range cases {
		if got := cleanWorkspaceURI(tc.raw); got != tc.want {
			t.Fatalf("cleanWorkspaceURI(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestAgyBackgroundTaskKeepsRunLivePastFiveMinutes(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	setupStore := func(t *testing.T, convID, status string, notFullyIdle int, dbModAgo, tpModAgo, logModAgo time.Duration, lines []string) (string, string, string) {
		t.Helper()
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "conversation_summaries.db")
		brainDir := filepath.Join(dir, "brain")
		logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
		tasksDir := filepath.Join(brainDir, convID, ".system_generated", "tasks")
		if err := os.MkdirAll(logsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(tasksDir, 0o755); err != nil {
			t.Fatal(err)
		}
		taskLog := filepath.Join(tasksDir, "task-392.log")
		if err := os.WriteFile(taskLog, []byte("watching PR #120 checks...\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		logMod := now.Add(-logModAgo)
		if err := os.Chtimes(taskLog, logMod, logMod); err != nil {
			t.Fatal(err)
		}

		rendered := make([]string, len(lines))
		for i, ln := range lines {
			rendered[i] = strings.ReplaceAll(ln, "__TASK_LOG_URI__", pathToFileURI(taskLog))
		}
		tp := filepath.Join(logsDir, "transcript.jsonl")
		if err := os.WriteFile(tp, []byte(strings.Join(rendered, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tpMod := now.Add(-tpModAgo)
		if err := os.Chtimes(tp, tpMod, tpMod); err != nil {
			t.Fatal(err)
		}

		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY, title TEXT, step_count INTEGER, last_modified_time TEXT,
			workspace_uris TEXT, status TEXT, agent_name TEXT, parent_conversation_id TEXT,
			nesting_depth INTEGER, not_fully_idle INTEGER, killed INTEGER,
			last_user_input_step_index INTEGER, raw_summary BLOB
		)`); err != nil {
			t.Fatal(err)
		}
		dbTS := now.Add(-dbModAgo).Format("2006-01-02 15:04:05.000000+00:00")
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, 10, ?, '[]', ?, '', '', 0, ?, 0, 0, NULL)`,
			convID, "PR CI watch", dbTS, status, notFullyIdle); err != nil {
			t.Fatal(err)
		}
		return dbPath, brainDir, taskLog
	}

	const convID = "3d5159d6-3dde-4568-808a-7166d26a0d9d"
	promptLn := `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-09T14:45:48Z","content":"<USER_REQUEST>\npush and merge and cut\n</USER_REQUEST>"}`
	callBgLn := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T14:47:58Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"gh pr checks 120 --watch\"","WaitMsBeforeAsync":"5000"}}]}`
	callDaemonLn := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T14:47:58Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"npm run dev\"","IsDaemon":"true"}}]}`
	bgRunLn := `{"step_index":2,"type":"GENERIC","status":"RUNNING","created_at":"2026-12-09T14:48:06Z","content":"Created At: 2026-12-09T15:48:06+01:00\nTool is running as a background task with task id: ` + convID + `/task-392\nTask Description: gh pr checks 120 --watch\nTask logs are available at: __TASK_LOG_URI__\n"}`
	replyWaitLn := `{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T14:48:13Z","content":"Watching PR #120 CI checks now."}`
	wakeupLn := `{"step_index":4,"type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-09T15:02:58Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-09T15:02:57Z sender=` + convID + `/task-392 priority=MESSAGE_PRIORITY_HIGH content=Task id \"` + convID + `/task-392\" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`
	finalReplyLn := `{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T15:03:20Z","content":"All checks passed and PR #120 merged."}`
	manageDoneLn := `{"step_index":4,"type":"GENERIC","status":"DONE","created_at":"2026-12-09T15:02:58Z","content":"Created At: 2026-12-09T16:02:57+01:00\nCompleted At: 2026-12-09T16:02:58+01:00\nTask: ` + convID + `/task-392\nStatus: DONE\n"}`

	// 1. Exact bug repro: transcript & DB are 12m old (>5m agyDBRunningReplyIdleAfter),
	//    status=CASCADE_RUN_STATUS_IDLE + not_fully_idle=1, task-392 is still running.
	t.Run("active_bg_task_past_5m_stays_running", func(t *testing.T) {
		dbPath, brainDir, _ := setupStore(t, convID, "CASCADE_RUN_STATUS_IDLE", 1, 12*time.Minute, 12*time.Minute, 15*time.Second,
			[]string{promptLn, callBgLn, bgRunLn, replyWaitLn})
		sessions := collectAntigravitySessions(ctx, Options{Hermetic: true, AgySummaryDB: dbPath, AgyBrainDir: brainDir},
			now.Add(-30*time.Minute), map[string]bool{convID: true}, map[string]gitMeta{})
		if len(sessions) != 1 || sessions[0].Idle || len(sessions[0].Runs) != 1 || sessions[0].Runs[0].Finalized {
			t.Fatalf("expected active bg task run to stay open at 12m, got %+v", sessions)
		}
		if sessions[0].Runs[0].LastActivityAt == "" {
			t.Fatalf("expected LastActivityAt from fresh task-392.log, got empty: %+v", sessions[0].Runs[0])
		}
	})

	// 2. Long-running background task (>30m since transcript update) stays live while task.log keeps updating.
	t.Run("active_bg_task_log_keeps_run_live_past_30m", func(t *testing.T) {
		dbPath, brainDir, _ := setupStore(t, convID, "CASCADE_RUN_STATUS_IDLE", 1, 35*time.Minute, 35*time.Minute, 20*time.Second,
			[]string{promptLn, callBgLn, bgRunLn, replyWaitLn})
		sessions := collectAntigravitySessions(ctx, Options{Hermetic: true, AgySummaryDB: dbPath, AgyBrainDir: brainDir},
			now.Add(-60*time.Minute), map[string]bool{convID: true}, map[string]gitMeta{})
		if len(sessions) != 1 || sessions[0].Idle || len(sessions[0].Runs) != 1 || sessions[0].Runs[0].Finalized {
			t.Fatalf("expected active bg task with fresh log to stay open at 35m, got %+v", sessions)
		}
	})

	// 3. Once SYSTEM_MESSAGE wakeup arrives and DB flips not_fully_idle=0, run finalizes cleanly.
	t.Run("bg_task_resolved_by_wakeup_finalizes", func(t *testing.T) {
		dbPath, brainDir, _ := setupStore(t, convID, "CASCADE_RUN_STATUS_IDLE", 0, 10*time.Second, 10*time.Second, 10*time.Second,
			[]string{promptLn, callBgLn, bgRunLn, replyWaitLn, wakeupLn, finalReplyLn})
		sessions := collectAntigravitySessions(ctx, Options{Hermetic: true, AgySummaryDB: dbPath, AgyBrainDir: brainDir},
			now.Add(-30*time.Minute), map[string]bool{convID: true}, map[string]gitMeta{})
		if len(sessions) != 1 || !sessions[0].Idle || len(sessions[0].Runs) != 1 || !sessions[0].Runs[0].Finalized {
			t.Fatalf("expected resolved bg task run to finalize, got %+v", sessions)
		}
	})

	// 4. manage_task Status: DONE also clears active bg task so run finalizes when DB is idle.
	t.Run("bg_task_resolved_by_manage_task_finalizes", func(t *testing.T) {
		dbPath, brainDir, _ := setupStore(t, convID, "CASCADE_RUN_STATUS_IDLE", 0, 10*time.Second, 10*time.Second, 10*time.Second,
			[]string{promptLn, callBgLn, bgRunLn, manageDoneLn, finalReplyLn})
		sessions := collectAntigravitySessions(ctx, Options{Hermetic: true, AgySummaryDB: dbPath, AgyBrainDir: brainDir},
			now.Add(-30*time.Minute), map[string]bool{convID: true}, map[string]gitMeta{})
		if len(sessions) != 1 || !sessions[0].Idle || len(sessions[0].Runs) != 1 || !sessions[0].Runs[0].Finalized {
			t.Fatalf("expected manage_task DONE bg task run to finalize, got %+v", sessions)
		}
	})

	// 5. IsDaemon: true dev servers must NOT keep a completed turn open forever.
	t.Run("daemon_only_bg_task_finalizes_immediately", func(t *testing.T) {
		dbPath, brainDir, _ := setupStore(t, convID, "CASCADE_RUN_STATUS_IDLE", 1, 1*time.Minute, 1*time.Minute, 5*time.Second,
			[]string{promptLn, callDaemonLn, bgRunLn, replyWaitLn})
		sessions := collectAntigravitySessions(ctx, Options{Hermetic: true, AgySummaryDB: dbPath, AgyBrainDir: brainDir},
			now.Add(-30*time.Minute), map[string]bool{convID: true}, map[string]gitMeta{})
		if len(sessions) != 1 || !sessions[0].Idle || len(sessions[0].Runs) != 1 || !sessions[0].Runs[0].Finalized {
			t.Fatalf("expected daemon-only bg task turn to finalize, got %+v", sessions)
		}
	})

	// 6. DB status=IDLE + not_fully_idle=1 with no GENERIC RUNNING line (e.g. timer/subagent) stays open past 5m.
	t.Run("db_idle_not_fully_idle_without_generic_running_stays_open_at_12m", func(t *testing.T) {
		dbPath, brainDir, _ := setupStore(t, convID, "CASCADE_RUN_STATUS_IDLE", 1, 12*time.Minute, 12*time.Minute, 12*time.Minute,
			[]string{promptLn, replyWaitLn})
		sessions := collectAntigravitySessions(ctx, Options{Hermetic: true, AgySummaryDB: dbPath, AgyBrainDir: brainDir},
			now.Add(-30*time.Minute), map[string]bool{convID: true}, map[string]gitMeta{})
		if len(sessions) != 1 || sessions[0].Idle || len(sessions[0].Runs) != 1 || sessions[0].Runs[0].Finalized {
			t.Fatalf("expected IDLE + not_fully_idle=1 turn to stay open at 12m, got %+v", sessions)
		}
	})

	// 7. Stale DB status=RUNNING (without background tasks) still closes after 5m agyDBRunningReplyIdleAfter.
	t.Run("stale_db_running_without_bg_task_closes_after_5m", func(t *testing.T) {
		dbPath, brainDir, _ := setupStore(t, convID, "CASCADE_RUN_STATUS_RUNNING", 1, 12*time.Minute, 12*time.Minute, 12*time.Minute,
			[]string{promptLn, replyWaitLn})
		sessions := collectAntigravitySessions(ctx, Options{Hermetic: true, AgySummaryDB: dbPath, AgyBrainDir: brainDir},
			now.Add(-30*time.Minute), map[string]bool{convID: true}, map[string]gitMeta{})
		if len(sessions) != 1 || !sessions[0].Idle || len(sessions[0].Runs) != 1 || !sessions[0].Runs[0].Finalized {
			t.Fatalf("expected stale DB RUNNING without bg task to close at 12m, got %+v", sessions)
		}
	})
}
