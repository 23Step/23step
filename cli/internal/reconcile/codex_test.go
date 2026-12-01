package reconcile_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/23Step/23step-client/cli/internal/api"
	"github.com/23Step/23step-client/cli/internal/client"
	"github.com/23Step/23step-client/cli/internal/contract"
	otelmap "github.com/23Step/23step-client/cli/internal/otel"
	"github.com/23Step/23step-client/cli/internal/reconcile"
	"github.com/23Step/23step-client/cli/internal/tenant"
)

func TestCodexReconcilerRolloutSQLiteSubagentsAbortAndIdempotency(t *testing.T) {
	ctx := context.Background()
	localStoreDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:           recTestToken,
		MediaKey:        recTestMediaKey,
		Storage:         "local",
		LocalDir:        localStoreDir,
		OwnerEmail:      recTestOwner,
		SessionSecret:   "codex-reconcile-session-secret-0123456789",
		StaleRunTimeout: -1,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	accountsDB, err := tenant.Open("sqlite", filepath.Join(localStoreDir, "meta.db"))
	if err != nil {
		t.Fatalf("open tenant db: %v", err)
	}
	t.Cleanup(func() { _ = accountsDB.Close() })

	pAdmin := tenant.Principal{
		UserID:  "owner",
		OrgID:   tenant.SeedOrgID,
		Email:   recTestOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	writeOnlyKey, _, err := accountsDB.CreateKey(ctx, pAdmin, "codex-otel-write", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	pWrite, err := accountsDB.ResolveKey(ctx, writeOnlyKey)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	t0 := now.Add(-6 * time.Minute)

	wsDir := filepath.Join(t.TempDir(), "codex-repo")
	createFakeGitRepo(t, wsDir, "https://github.com/23Step/codex-demo.git", "feat/codex-sync")

	codexDir := filepath.Join(t.TempDir(), ".codex")
	dayDir := filepath.Join(codexDir, "sessions", "2026", "11", "26")
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(codexDir, "sqlite"), 0o755); err != nil {
		t.Fatal(err)
	}

	parentThreadID := "01a20e09-89d7-78a1-9cdf-9d8565e85195"
	abortedThreadID := "01a20e08-6a1c-7751-94bc-8ef889ae4b5f"
	subThreadID := "01a20e0a-1111-7222-8333-444455556666"
	liveThreadID := "01a20e0b-aaaa-7bbb-8ccc-ddddeeeeffff"

	// 1. session_index.jsonl provides AI-generated thread titles.
	indexLines := strings.Join([]string{
		`{"id":"` + parentThreadID + `","thread_name":"Audit migration safety","updated_at":"` + t0.Add(2*time.Minute).Format(time.RFC3339Nano) + `"}`,
		`{"id":"` + abortedThreadID + `","thread_name":"Long benchmark run","updated_at":"` + t0.Add(3*time.Minute).Format(time.RFC3339Nano) + `"}`,
		`{"id":"` + liveThreadID + `","thread_name":"Active Codex build","updated_at":"` + now.Format(time.RFC3339Nano) + `"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDir, "session_index.jsonl"), []byte(indexLines), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. state_5.sqlite holds threads + thread_spawn_edges linking subThreadID -> parentThreadID.
	stateDBPath := filepath.Join(codexDir, "state_5.sqlite")
	sdb, err := sql.Open("sqlite", stateDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sdb.Exec(`
		CREATE TABLE threads (
			id TEXT PRIMARY KEY,
			rollout_path TEXT,
			cwd TEXT,
			title TEXT,
			name TEXT,
			git_branch TEXT,
			git_origin_url TEXT,
			agent_nickname TEXT,
			agent_role TEXT,
			model TEXT,
			thread_source TEXT,
			attached_thread_parent_id TEXT
		);
		CREATE TABLE thread_spawn_edges (
			parent_thread_id TEXT,
			child_thread_id TEXT,
			status TEXT
		);
	`); err != nil {
		t.Fatal(err)
	}
	_, err = sdb.Exec(
		`INSERT INTO threads (id, cwd, title, git_branch, git_origin_url, model, thread_source) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		parentThreadID, wsDir, "Check migration advisory lock", "feat/codex-sync", "https://github.com/23Step/codex-demo.git", "gpt-6-luna", "user",
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = sdb.Exec(
		`INSERT INTO threads (id, cwd, agent_nickname, agent_role, model, thread_source) VALUES (?, ?, ?, ?, ?, ?)`,
		subThreadID, wsDir, "Schema Reviewer", "reviewer", "gpt-6-luna", "subagent",
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = sdb.Exec(`INSERT INTO thread_spawn_edges (parent_thread_id, child_thread_id, status) VALUES (?, ?, 'completed')`, parentThreadID, subThreadID)
	if err != nil {
		t.Fatal(err)
	}
	_ = sdb.Close()

	// 3. sqlite/codex.db marks liveThreadID as actively running in active_chat_turns.
	cdb, err := sql.Open("sqlite", filepath.Join(codexDir, "sqlite", "codex.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.Exec(`
		CREATE TABLE local_thread_catalog (thread_id TEXT, display_title TEXT, cwd TEXT, git_branch TEXT);
		CREATE TABLE active_chat_turns (profile TEXT, thread_id TEXT, observed_at_ms INTEGER);
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.Exec(`INSERT INTO active_chat_turns (profile, thread_id, observed_at_ms) VALUES ('default', ?, ?)`, liveThreadID, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	_ = cdb.Close()

	// 4. Parent rollout file: 2 turns.
	cl := client.New(ts.URL, writeOnlyKey)
	liveTurn1, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:  recTestHost,
		ScreenW:   1280,
		ScreenH:   720,
		Scale:     1,
		RunName:   "Check migration advisory lock",
		Prompt:    "Check migration advisory lock",
		SessionID: "codex-agent-" + parentThreadID,
		Source:    "otel",
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := accountsDB.InsertTraceEvents(ctx, pWrite, []tenant.TraceEvent{
		{
			ID:       otelmap.EventID(liveTurn1.RunID, "codex-hook-tc1", "tool_call", t0.Add(7*time.Second).Format(time.RFC3339Nano)),
			OrgID:    pWrite.OrgID,
			RunID:    liveTurn1.RunID,
			Kind:     "tool_call",
			Ts:       t0.Add(7 * time.Second).Format(time.RFC3339Nano),
			TsUnix:   t0.Add(7 * time.Second).UnixNano(),
			ToolName: "shell_command",
			Harness:  "codex",
			Hostname: recTestHost,
			Args:     `{"command":"go test ./cmd/migrate/..."}`,
			SpanID:   "codex-hook-tc1",
		},
	}); err != nil {
		t.Fatal(err)
	}

	parentRollout := filepath.Join(dayDir, "rollout-2026-11-26T17-00-00-"+parentThreadID+".jsonl")
	parentLines := []string{
		`{"timestamp":"` + t0.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + parentThreadID + `","cwd":"` + filepath.ToSlash(wsDir) + `","source":"vscode","thread_source":"user"}}`,
		`{"timestamp":"` + t0.Add(1*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}`,
		`{"timestamp":"` + t0.Add(2*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"msg-sys-1","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /repo\n\n<INSTRUCTIONS>\ndo things\n</INSTRUCTIONS>"},{"type":"input_text","text":"<environment_context>\n<cwd>/repo</cwd>\n</environment_context>"}]}}`,
		`{"timestamp":"` + t0.Add(3*time.Second).Format(time.RFC3339Nano) + `","type":"turn_context","payload":{"turn_id":"turn-1","model":"gpt-6-luna","cwd":"` + filepath.ToSlash(wsDir) + `"}}`,
		`{"timestamp":"` + t0.Add(4*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"msg-u1","role":"user","content":[{"type":"input_text","text":"Check migration advisory lock"}]}}`,
		`{"timestamp":"` + t0.Add(5*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-1","item":{"type":"UserMessage","id":"um-1","content":[{"type":"text","text":"Check migration advisory lock"}]}}}`,
		`{"timestamp":"` + t0.Add(6*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"reasoning","id":"rs-1","summary":[{"type":"summary_text","text":"Inspecting pg_advisory_xact_lock usage in migrate."}]}}`,
		`{"timestamp":"` + t0.Add(7*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"function_call","id":"fc-1","call_id":"call-1","name":"shell_command","arguments":"{\"command\":\"go test ./cmd/migrate/...\"}"}}`,
		`{"timestamp":"` + t0.Add(8*time.Second).Format(time.RFC3339Nano) + `","type":"token_usage_record","payload":{"turn_id":"turn-1","response_id":"resp-1a","usage":{"input_tokens":12000,"cached_input_tokens":10000,"cache_write_input_tokens":0,"output_tokens":150,"total_tokens":12150}}}`,
		`{"timestamp":"` + t0.Add(9*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"function_call_output","id":"fco-1","call_id":"call-1","output":"ok  cmd/migrate 0.2s"}}`,
		`{"timestamp":"` + t0.Add(10*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"msg-a1","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Advisory lock 230230 is transaction-scoped and safe."}]}}`,
		`{"timestamp":"` + t0.Add(11*time.Second).Format(time.RFC3339Nano) + `","type":"token_usage_record","payload":{"turn_id":"turn-1","response_id":"resp-1b","usage":{"input_tokens":12500,"cached_input_tokens":12000,"cache_write_input_tokens":0,"output_tokens":80,"total_tokens":12580}}}`,
		`{"timestamp":"` + t0.Add(12*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1","last_agent_message":"Advisory lock 230230 is transaction-scoped and safe."}}`,
		`{"timestamp":"` + t0.Add(30*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-2"}}`,
		`{"timestamp":"` + t0.Add(31*time.Second).Format(time.RFC3339Nano) + `","type":"turn_context","payload":{"turn_id":"turn-2","model":"gpt-6-luna"}}`,
		`{"timestamp":"` + t0.Add(32*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"msg-u2","role":"user","content":[{"type":"input_text","text":"Now verify rollback safety"}]}}`,
		`{"timestamp":"` + t0.Add(35*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"msg-a2","role":"assistant","content":[{"type":"output_text","text":"Failed DDL rolls back cleanly before recording schema version."}]}}`,
		`{"timestamp":"` + t0.Add(36*time.Second).Format(time.RFC3339Nano) + `","type":"token_usage_record","payload":{"turn_id":"turn-2","response_id":"resp-2a","usage":{"input_tokens":13000,"cached_input_tokens":12500,"cache_write_input_tokens":0,"output_tokens":70,"total_tokens":13070}}}`,
		`{"timestamp":"` + t0.Add(37*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-2"}}`,
	}
	if err := os.WriteFile(parentRollout, []byte(strings.Join(parentLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 5. Subagent rollout linked via thread_spawn_edges + session_meta.source.subagent.
	subRollout := filepath.Join(dayDir, "rollout-2026-11-26T17-01-00-"+subThreadID+".jsonl")
	subLines := []string{
		`{"timestamp":"` + t0.Add(15*time.Second).Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + subThreadID + `","cwd":"` + filepath.ToSlash(wsDir) + `","source":{"subagent":{"thread_spawn":{"parent_thread_id":"` + parentThreadID + `","agent_nickname":"Schema Reviewer","agent_role":"reviewer"}}}}}`,
		`{"timestamp":"` + t0.Add(16*time.Second).Format(time.RFC3339Nano) + `","type":"turn_context","payload":{"turn_id":"sub-t1","model":"gpt-6-luna"}}`,
		`{"timestamp":"` + t0.Add(17*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"sub-u1","role":"user","content":[{"type":"input_text","text":"Audit schema.go indexes"}]}}`,
		`{"timestamp":"` + t0.Add(19*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"sub-a1","role":"assistant","content":[{"type":"output_text","text":"All foreign-key indexes verified."}]}}`,
		`{"timestamp":"` + t0.Add(20*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"sub-t1"}}`,
	}
	if err := os.WriteFile(subRollout, []byte(strings.Join(subLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 6. Aborted rollout (Ctrl+C -> turn_aborted reason=interrupted -> Killed=true, stopped_by_user).
	abortedRollout := filepath.Join(dayDir, "rollout-2026-11-26T17-02-00-"+abortedThreadID+".jsonl")
	abortedLines := []string{
		`{"timestamp":"` + t0.Add(40*time.Second).Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + abortedThreadID + `","cwd":"` + filepath.ToSlash(wsDir) + `"}}`,
		`{"timestamp":"` + t0.Add(41*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"ab-1"}}`,
		`{"timestamp":"` + t0.Add(42*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"ab-u1","role":"user","content":[{"type":"input_text","text":"Run full benchmark suite"}]}}`,
		`{"timestamp":"` + t0.Add(55*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"ab-1","reason":"interrupted"}}`,
	}
	if err := os.WriteFile(abortedRollout, []byte(strings.Join(abortedLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 7. Live in-progress rollout (task_started without task_complete + active_chat_turns -> MUST remain unfinalized!).
	liveServerRun, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:  recTestHost,
		ScreenW:   1280,
		ScreenH:   720,
		Scale:     1,
		RunName:   "Build release artifacts",
		Prompt:    "Build release artifacts",
		SessionID: "codex-agent-" + liveThreadID,
		Source:    "otel",
	})
	if err != nil {
		t.Fatal(err)
	}
	liveRollout := filepath.Join(dayDir, "rollout-2026-11-26T17-05-00-"+liveThreadID+".jsonl")
	liveLines := []string{
		`{"timestamp":"` + now.Add(-15*time.Second).Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + liveThreadID + `","cwd":"` + filepath.ToSlash(wsDir) + `"}}`,
		`{"timestamp":"` + now.Add(-14*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"live-1"}}`,
		`{"timestamp":"` + now.Add(-13*time.Second).Format(time.RFC3339Nano) + `","type":"turn_context","payload":{"turn_id":"live-1","model":"gpt-6-luna"}}`,
		`{"timestamp":"` + now.Add(-12*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"lv-u1","role":"user","content":[{"type":"input_text","text":"Build release artifacts"}]}}`,
		`{"timestamp":"` + now.Add(-11*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"custom_tool_call","id":"ctc-lv","call_id":"call-lv","name":"exec","input":"await tools.exec_command({cmd:\"make release\"})"}}`,
	}
	if err := os.WriteFile(liveRollout, []byte(strings.Join(liveLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	opt := reconcile.Options{
		API:      ts.URL,
		Token:    writeOnlyKey,
		Hostname: recTestHost,
		StateDir: t.TempDir(),
		Lookback: 30 * time.Minute,
		Hermetic: true,
		CodexDir: codexDir,
	}

	stats1, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("RunOnce pass 1: %v", err)
	}
	if stats1.SessionsInspected != 4 || stats1.SessionsSent != 4 {
		t.Fatalf("expected 4 Codex sessions inspected & sent, got %+v", stats1)
	}
	if stats1.RunsCreated != 3 {
		t.Fatalf("expected 3 missing Codex runs backfilled, got %+v", stats1)
	}

	parentRuns, err := accountsDB.RunsForSessionOrConv(ctx, tenant.SeedOrgID, recTestOwner, "codex-agent-"+parentThreadID, parentThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(parentRuns) != 2 {
		t.Fatalf("expected exactly 2 parent runs (no AGENTS.md or UserMessage duplicates), got %d: %+v", len(parentRuns), parentRuns)
	}
	var r1 tenant.RunMeta
	for _, pr := range parentRuns {
		if pr.ID == liveTurn1.RunID {
			r1 = pr
			break
		}
	}
	if r1.ID != liveTurn1.RunID || !r1.Finalized || r1.SessionTitle != "Audit migration safety" || r1.GitRepo != "23Step/codex-demo" || r1.GitBranch != "feat/codex-sync" {
		t.Fatalf("unexpected Turn 1 reconciled metadata: %+v", r1)
	}
	r1Traces, err := accountsDB.ListTraceEvents(ctx, tenant.SeedOrgID, r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	shellCalls := 0
	var tokSum int64
	hasThought := false
	hasFinalResp := false
	for _, te := range r1Traces {
		if te.Kind == "tool_call" {
			shellCalls++
		}
		if te.Kind == "thought" && strings.Contains(te.Text, "pg_advisory_xact_lock") {
			hasThought = true
		}
		if te.Kind == "assistant_response" && strings.Contains(te.Text, "230230") {
			hasFinalResp = true
		}
		tokSum += contract.ResolveTotalTokens(te.InputTokens, te.CacheReadTokens, te.OutputTokens, te.TotalTokens)
	}
	if shellCalls != 1 {
		t.Fatalf("expected live PreToolUse(shell_command) and rollout function_call(shell_command) to deduplicate to 1 tool_call, got %d: %+v", shellCalls, r1Traces)
	}
	if !hasThought || !hasFinalResp {
		t.Fatalf("missing thought (%v) or assistant_response (%v) on Turn 1: %+v", hasThought, hasFinalResp, r1Traces)
	}
	if tokSum != 12150+12580 {
		t.Fatalf("expected Turn 1 total tokens = %d, got %d (%+v)", 12150+12580, tokSum, r1Traces)
	}

	subRuns, err := accountsDB.RunsForSessionOrConv(ctx, tenant.SeedOrgID, recTestOwner, "codex-agent-"+subThreadID, subThreadID)
	if err != nil || len(subRuns) != 1 {
		t.Fatalf("expected 1 subagent run, got %d (err=%v)", len(subRuns), err)
	}
	if !subRuns[0].IsBackground || subRuns[0].BackgroundKind != "subagent" || subRuns[0].AgentName != "Schema Reviewer" || subRuns[0].PreviousRunID == "" {
		t.Fatalf("expected subagent run linked to parent with metadata, got %+v", subRuns[0])
	}

	abRuns, err := accountsDB.RunsForSessionOrConv(ctx, tenant.SeedOrgID, recTestOwner, "codex-agent-"+abortedThreadID, abortedThreadID)
	if err != nil || len(abRuns) != 1 {
		t.Fatalf("expected 1 aborted run, got %d (err=%v)", len(abRuns), err)
	}
	if !abRuns[0].Finalized || !abRuns[0].Killed {
		t.Fatalf("expected aborted Codex turn to be Finalized & Killed, got %+v", abRuns[0])
	}

	lvRuns, err := accountsDB.RunsForSessionOrConv(ctx, tenant.SeedOrgID, recTestOwner, "codex-agent-"+liveThreadID, liveThreadID)
	if err != nil || len(lvRuns) != 1 {
		t.Fatalf("expected 1 live run, got %d (err=%v)", len(lvRuns), err)
	}
	if lvRuns[0].ID != liveServerRun.RunID || lvRuns[0].Finalized {
		t.Fatalf("expected active Codex turn to remain unfinalized, got %+v", lvRuns[0])
	}

	stats2, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("RunOnce pass 2: %v", err)
	}
	if stats2.OpenServerRuns != 1 || stats2.SessionsSent != 0 || stats2.RunsCreated != 0 || stats2.RunsFinalized != 0 || stats2.StepsInserted != 0 {
		t.Fatalf("expected pass 2 to skip unchanged sessions (including active open run), got %+v", stats2)
	}
}

func TestClineReconcilerTasksCancelAndIdempotency(t *testing.T) {
	ctx := context.Background()
	localStoreDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:           recTestToken,
		MediaKey:        recTestMediaKey,
		Storage:         "local",
		LocalDir:        localStoreDir,
		OwnerEmail:      recTestOwner,
		SessionSecret:   "cline-reconcile-session-secret-0123456789",
		StaleRunTimeout: -1,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	accountsDB, err := tenant.Open("sqlite", filepath.Join(localStoreDir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountsDB.Close() })

	now := time.Now().UTC().Truncate(time.Millisecond)
	t0 := now.Add(-5 * time.Minute)

	wsDir := filepath.Join(t.TempDir(), "cline-repo")
	createFakeGitRepo(t, wsDir, "git@github.com:23Step/cline-demo.git", "feat/cline-hooks")

	clineRoot := filepath.Join(t.TempDir(), "cline-storage")
	if err := os.MkdirAll(filepath.Join(clineRoot, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	doneTaskID := "1795710000111"
	cancelledTaskID := "1795710000222"
	for _, tid := range []string{doneTaskID, cancelledTaskID} {
		if err := os.MkdirAll(filepath.Join(clineRoot, "tasks", tid), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	taskHistory := fmt.Sprintf(`[
		{"id":%q,"task":"Refactor OAuth handler","cwdOnTaskInitialization":%q,"modelId":"anthropic/claude-sonnet-4","tokensIn":1500,"tokensOut":250,"cacheWrites":0,"cacheReads":3000},
		{"id":%q,"task":"Generate load test","cwdOnTaskInitialization":%q,"modelId":"openai/gpt-5"}
	]`, doneTaskID, wsDir, cancelledTaskID, wsDir)
	if err := os.WriteFile(filepath.Join(clineRoot, "state", "taskHistory.json"), []byte(taskHistory), 0o600); err != nil {
		t.Fatal(err)
	}

	cl := client.New(ts.URL, recTestToken)
	openHookRun, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:  recTestHost,
		ScreenW:   1280,
		ScreenH:   720,
		Scale:     1,
		RunName:   "Refactor OAuth handler",
		Prompt:    "Refactor OAuth handler",
		SessionID: "openrouter-agent-" + doneTaskID,
		Source:    "otel",
	})
	if err != nil {
		t.Fatal(err)
	}

	baseMS := t0.UnixMilli()
	doneUIMsgs := fmt.Sprintf(`[
		{"ts":%d,"type":"say","say":"task","text":"Refactor OAuth handler"},
		{"ts":%d,"type":"say","say":"api_req_started","text":"{\"tokensIn\":1500,\"tokensOut\":250,\"cacheWrites\":0,\"cacheReads\":3000}"},
		{"ts":%d,"type":"say","say":"reasoning","text":"Checking token audience verification in auth_http.go."},
		{"ts":%d,"type":"say","say":"command","text":"go test ./internal/auth/..."},
		{"ts":%d,"type":"say","say":"command_output","text":"ok  internal/auth 0.12s"},
		{"ts":%d,"type":"say","say":"completion_result","text":"Refactored OAuth audience validation and verified tests."},
		{"ts":%d,"type":"ask","ask":"completion_result","text":""}
	]`, baseMS, baseMS+500, baseMS+1000, baseMS+2000, baseMS+3000, baseMS+4000, baseMS+4100)
	if err := os.WriteFile(filepath.Join(clineRoot, "tasks", doneTaskID, "ui_messages.json"), []byte(doneUIMsgs), 0o600); err != nil {
		t.Fatal(err)
	}

	cancelUIMsgs := fmt.Sprintf(`[
		{"ts":%d,"type":"say","say":"task","text":"Generate load test"},
		{"ts":%d,"type":"say","say":"api_req_started","text":"{\"tokensIn\":800,\"tokensOut\":40,\"cancelReason\":\"user_cancelled\"}"},
		{"ts":%d,"type":"ask","ask":"resume_task","text":""}
	]`, baseMS+10000, baseMS+11000, baseMS+12000)
	if err := os.WriteFile(filepath.Join(clineRoot, "tasks", cancelledTaskID, "ui_messages.json"), []byte(cancelUIMsgs), 0o600); err != nil {
		t.Fatal(err)
	}

	opt := reconcile.Options{
		API:      ts.URL,
		Token:    recTestToken,
		Hostname: recTestHost,
		StateDir: t.TempDir(),
		Lookback: 30 * time.Minute,
		Hermetic: true,
		ClineDir: clineRoot,
	}

	stats1, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("Cline RunOnce pass 1: %v", err)
	}
	if stats1.SessionsInspected != 2 || stats1.RunsCreated != 1 || stats1.RunsFinalized != 2 {
		t.Fatalf("unexpected Cline pass 1 stats: %+v", stats1)
	}

	doneRuns, err := accountsDB.RunsForSessionOrConv(ctx, tenant.SeedOrgID, recTestOwner, "openrouter-agent-"+doneTaskID, doneTaskID)
	if err != nil || len(doneRuns) != 1 {
		t.Fatalf("expected 1 done Cline run, got %d (err=%v)", len(doneRuns), err)
	}
	if doneRuns[0].ID != openHookRun.RunID || !doneRuns[0].Finalized || doneRuns[0].GitRepo != "23Step/cline-demo" || doneRuns[0].GitBranch != "feat/cline-hooks" || doneRuns[0].TotalTokens != 4750 {
		t.Fatalf("unexpected reconciled Cline run: %+v", doneRuns[0])
	}

	cancRuns, err := accountsDB.RunsForSessionOrConv(ctx, tenant.SeedOrgID, recTestOwner, "openrouter-agent-"+cancelledTaskID, cancelledTaskID)
	if err != nil || len(cancRuns) != 1 {
		t.Fatalf("expected 1 cancelled Cline run, got %d (err=%v)", len(cancRuns), err)
	}
	if !cancRuns[0].Finalized || !cancRuns[0].Killed {
		t.Fatalf("expected cancelled Cline task to be Finalized & Killed, got %+v", cancRuns[0])
	}

	stats2, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("Cline RunOnce pass 2: %v", err)
	}
	if stats2.SessionsSent != 0 || stats2.RunsCreated != 0 {
		t.Fatalf("expected Cline pass 2 to send 0 unchanged sessions, got %+v", stats2)
	}
}
