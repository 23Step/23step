package localserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestLocalSessionsFoldWakeupsSubagentsAndBgTasksIntoSingleSession(t *testing.T) {
	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	st := srv.Store()

	mustCreate := func(req contract.CreateRunRequest, harness, model string) RunRecord {
		t.Helper()
		r, _, err := st.CreateOrJoinRun(ctx, req)
		if err != nil {
			t.Fatalf("CreateOrJoinRun(%s): %v", req.SessionID, err)
		}
		if harness != "" || model != "" {
			if _, err := st.db.ExecContext(ctx, `UPDATE runs SET harness = ?, model = ? WHERE id = ?`, harness, model, r.ID); err != nil {
				t.Fatalf("update harness/model(%s): %v", r.ID, err)
			}
			r.Harness = harness
			r.Model = model
		}
		return r
	}
	mustFinalize := func(id string, killed bool) {
		t.Helper()
		if _, err := st.FinalizeRun(ctx, id, contract.FinalizeRequest{
			Outcome: contract.StepStatusCompleted,
			Killed:  killed,
		}); err != nil {
			t.Fatalf("FinalizeRun(%s): %v", id, err)
		}
	}

	const (
		rootSID  = "gemini-agent-3d5159d6-3dde-4568-808a-7166d26a0d9d"
		rootConv = "3d5159d6-3dde-4568-808a-7166d26a0d9d"
		title    = "Backslash Security Vs 23step"
	)

	// 1. Two foreground user turns in the main session.
	fg1 := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID,
		ConversationID: rootConv,
		SessionTitle:   title,
		Prompt:         "How is Backslash Security different to 23step?",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-pro")
	mustFinalize(fg1.ID, false)

	fg2 := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID,
		ConversationID: rootConv,
		SessionTitle:   title,
		PreviousStep:   fg1.ID,
		Prompt:         "Let's implement watchtower",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-pro")
	mustFinalize(fg2.ID, false)

	// 2. Direct wakeup turns with unique synthetic -wakeup-next-... and -wakeup-... session IDs.
	w1 := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID + "-wakeup-next-99-1796787781891259000",
		ConversationID: rootConv,
		SessionTitle:   title,
		PreviousStep:   fg2.ID,
		IsBackground:   true,
		BackgroundKind: "wakeup",
		Prompt:         "Wakeup from research subagent",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-pro")
	mustFinalize(w1.ID, false)

	w2 := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID + "-wakeup-101",
		ConversationID: rootConv,
		SessionTitle:   title,
		PreviousStep:   fg2.ID,
		IsBackground:   true,
		BackgroundKind: "wakeup",
		Prompt:         "Wakeup 101",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-pro")
	mustFinalize(w2.ID, false)

	// 3. Background command (killed) + 2-hop wakeup whose previous_run_id points to the bg command.
	bgCmd := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID + "-bg-task-42",
		ConversationID: rootConv,
		PreviousStep:   fg2.ID,
		IsBackground:   true,
		BackgroundKind: "command",
		Prompt:         "go test ./...",
		Hostname:       "dev-mac",
	}, "gemini", "")
	mustFinalize(bgCmd.ID, true)

	w2hop := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID + "-wakeup-next-150-1796789000000000000",
		ConversationID: rootConv,
		SessionTitle:   title,
		PreviousStep:   bgCmd.ID,
		IsBackground:   true,
		BackgroundKind: "wakeup",
		Prompt:         "Background command finished",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-pro")
	mustFinalize(w2hop.ID, false)

	// 4. Wakeup with a dangling previous_run_id (parent run not present in local DB) and a schedule wakeup with empty previous_run_id.
	wDangling := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID + "-wakeup-next-200-1796790000000000000",
		ConversationID: rootConv,
		SessionTitle:   title,
		PreviousStep:   "00000000-0000-0000-0000-000000000000",
		IsBackground:   true,
		BackgroundKind: "wakeup",
		Prompt:         "Dangling parent wakeup",
		Hostname:       "dev-mac",
	}, "gemini", "")
	mustFinalize(wDangling.ID, false)

	wSched := mustCreate(contract.CreateRunRequest{
		SessionID:      rootSID + "-wakeup-1",
		ConversationID: rootConv,
		SessionTitle:   title,
		IsBackground:   true,
		BackgroundKind: "schedule",
		Prompt:         "Scheduled check",
		Hostname:       "dev-mac",
	}, "gemini", "")
	mustFinalize(wSched.ID, false)

	// 5. Subagents with their own session_id and conversation_id, inheriting parent session_title, plus a 2nd turn on sub1.
	sub1 := mustCreate(contract.CreateRunRequest{
		SessionID:      "gemini-agent-fec51dad-cb31-435f-b6b2-9a7cf0a3cbdd",
		ConversationID: "fec51dad-cb31-435f-b6b2-9a7cf0a3cbdd",
		SessionTitle:   title,
		PreviousStep:   fg2.ID,
		IsBackground:   true,
		BackgroundKind: "subagent",
		AgentName:      "research",
		Prompt:         "Map desktop/",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-flash")
	mustFinalize(sub1.ID, false)

	sub1Turn2 := mustCreate(contract.CreateRunRequest{
		SessionID:      "gemini-agent-fec51dad-cb31-435f-b6b2-9a7cf0a3cbdd",
		ConversationID: "fec51dad-cb31-435f-b6b2-9a7cf0a3cbdd",
		SessionTitle:   title,
		PreviousStep:   sub1.ID,
		IsBackground:   true,
		BackgroundKind: "subagent",
		AgentName:      "research",
		Prompt:         "Follow-up map desktop/",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-flash")
	mustFinalize(sub1Turn2.ID, false)

	sub2 := mustCreate(contract.CreateRunRequest{
		SessionID:      "gemini-agent-692503f8-9314-4784-913e-c34ff7cde440",
		ConversationID: "692503f8-9314-4784-913e-c34ff7cde440",
		SessionTitle:   title,
		PreviousStep:   fg2.ID,
		IsBackground:   true,
		BackgroundKind: "subagent",
		AgentName:      "self",
		Prompt:         "Implement proxy",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-flash")
	mustFinalize(sub2.ID, false)

	// 6. A separate, unrelated foreground session that happens to have the same title.
	otherFg := mustCreate(contract.CreateRunRequest{
		SessionID:      "gemini-agent-separate-conversation-9999",
		ConversationID: "separate-conversation-9999",
		SessionTitle:   title,
		Prompt:         "Brand new conversation with same title",
		Hostname:       "dev-mac",
	}, "gemini", "gemini-2.5-pro")
	mustFinalize(otherFg.ID, false)

	getJSON := func(path string, dst any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("Accept", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, string(b))
		}
		if err := json.Unmarshal(b, dst); err != nil {
			t.Fatalf("decode %s: %v (body=%s)", path, err, string(b))
		}
	}

	// A. GET /app/sessions should collapse the 11 main+bg runs into 1 session (2 sessions total with otherFg).
	var sessList struct {
		Sessions []localListedSession `json:"sessions"`
		Total    int                  `json:"total"`
	}
	getJSON("/app/sessions", &sessList)
	if sessList.Total != 2 || len(sessList.Sessions) != 2 {
		t.Fatalf("expected 2 sessions on /app/sessions, got total=%d len=%d: %+v", sessList.Total, len(sessList.Sessions), sessList.Sessions)
	}
	var mainSess *localListedSession
	for i := range sessList.Sessions {
		if sessList.Sessions[i].SessionID == rootSID {
			mainSess = &sessList.Sessions[i]
		}
	}
	if mainSess == nil {
		t.Fatalf("root session %q not found in /app/sessions: %+v", rootSID, sessList.Sessions)
	}
	if mainSess.RunCount != 11 || mainSess.ForegroundCount != 2 || mainSess.BackgroundCount != 9 {
		t.Fatalf("unexpected run counts: run=%d fg=%d bg=%d (want 11/2/9)", mainSess.RunCount, mainSess.ForegroundCount, mainSess.BackgroundCount)
	}
	if mainSess.Title != title {
		t.Fatalf("title=%q want %q", mainSess.Title, title)
	}
	if mainSess.ConversationID != rootConv {
		t.Fatalf("conversation_id=%q want %q (must not use subagent conv)", mainSess.ConversationID, rootConv)
	}
	if mainSess.Model != "gemini-2.5-pro" {
		t.Fatalf("model=%q want gemini-2.5-pro (must not be clobbered by subagent flash)", mainSess.Model)
	}
	if mainSess.Killed {
		t.Fatalf("expected parent session not killed when only a bg command was killed")
	}
	if mainSess.LatestRunHref != "/s/"+fg2.ID {
		t.Fatalf("latest_run_href=%q want %q", mainSess.LatestRunHref, "/s/"+fg2.ID)
	}

	// B. GET /app/sessions/{rootSID} returns all 11 runs in the session.
	var detail localListedSession
	getJSON("/app/sessions/"+rootSID, &detail)
	if detail.SessionID != rootSID || detail.RunCount != 11 || detail.ForegroundCount != 2 || detail.BackgroundCount != 9 {
		t.Fatalf("unexpected session detail: sid=%q runs=%d fg=%d bg=%d", detail.SessionID, detail.RunCount, detail.ForegroundCount, detail.BackgroundCount)
	}

	// C. Opening a child wakeup or subagent session URL resolves upward to the canonical parent session.
	var fromWakeup localListedSession
	getJSON("/app/sessions/"+w1.SessionID, &fromWakeup)
	if fromWakeup.SessionID != rootSID || fromWakeup.RunCount != 11 {
		t.Fatalf("opening wakeup session did not resolve to parent: sid=%q runs=%d", fromWakeup.SessionID, fromWakeup.RunCount)
	}
	var fromSub localListedSession
	getJSON("/app/sessions/"+sub1.SessionID, &fromSub)
	if fromSub.SessionID != rootSID || fromSub.RunCount != 11 {
		t.Fatalf("opening subagent session did not resolve to parent: sid=%q runs=%d", fromSub.SessionID, fromSub.RunCount)
	}

	// D. GET /api/runs?session=<rootSID> returns all 11 runs (matches session card "View all runs").
	var apiRuns struct {
		Runs []RunRecord `json:"runs"`
	}
	getJSON("/api/runs?session="+rootSID, &apiRuns)
	if len(apiRuns.Runs) != 11 {
		t.Fatalf("GET /api/runs?session=%s got %d runs, want 11", rootSID, len(apiRuns.Runs))
	}

	// E. Step replay JSON for a subagent run includes the full 11-run session chain for Run Graph.
	var stepDoc contract.StepDocument
	getJSON("/s/"+sub1.ID+".json", &stepDoc)
	if len(stepDoc.Session) != 11 {
		t.Fatalf("step doc for subagent got %d session runs, want 11", len(stepDoc.Session))
	}

	// F. Dashboard rolls up into 2 sessions (not 11).
	var dash localDashboardDocument
	getJSON("/app/dashboard?format=json&range=all", &dash)
	if dash.Focus.TotalSessions != 2 {
		t.Fatalf("dashboard total_sessions=%d, want 2", dash.Focus.TotalSessions)
	}
	if dash.Focus.SubagentSessions != 1 {
		t.Fatalf("dashboard subagent_sessions=%d, want 1", dash.Focus.SubagentSessions)
	}

	// G. Launch context picker also folds into 2 sessions with parent's conversation_id.
	launchData, err := srv.buildLocalLaunchData(ctx, localLaunchQueryOpts{Limit: 25})
	if err != nil {
		t.Fatalf("buildLocalLaunchData: %v", err)
	}
	launchSessions, _ := launchData["sessions"].([]contract.SessionLaunchContextItem)
	if len(launchSessions) != 2 {
		t.Fatalf("launch sessions count=%d, want 2: %+v", len(launchSessions), launchSessions)
	}
	for _, ls := range launchSessions {
		if ls.SessionID == rootSID {
			if ls.RunCount != 11 || ls.ConversationID != rootConv {
				t.Fatalf("unexpected launch session item: %+v", ls)
			}
		}
	}

	// H. MCP list_sessions collapses into 2 sessions as well.
	mcpRes, err := srv.mcpListSessionsCompact(ctx, ts.URL, map[string]any{"limit": 20})
	if err != nil {
		t.Fatalf("mcpListSessionsCompact: %v", err)
	}
	sc, _ := mcpRes.StructuredContent.(map[string]any)
	mcpRows, _ := sc["sessions"].([][]any)
	if len(mcpRows) != 2 {
		t.Fatalf("mcp list_sessions returned %d rows, want 2: %+v", len(mcpRows), mcpRows)
	}
}

func TestLocalSessionsFoldOrphanedWakeupsWithoutForegroundRuns(t *testing.T) {
	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	st := srv.Store()

	const baseSID = "gemini-agent-9cd63931-f8c3-4c42-a71d-07c20c0f9a3d"
	for _, tc := range []struct {
		sid  string
		kind string
	}{
		{baseSID + "-wakeup-next-10-1796800000000000000", "wakeup"},
		{baseSID + "-wakeup-next-20-1796800001000000000", "wakeup"},
		{baseSID + "-bg-task-99", "command"},
	} {
		r, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID:      tc.sid,
			ConversationID: "9cd63931-f8c3-4c42-a71d-07c20c0f9a3d",
			SessionTitle:   "Live Widget Pop-ups Vs All",
			IsBackground:   true,
			BackgroundKind: tc.kind,
			Prompt:         "Orphaned bg run " + tc.kind,
		})
		if err != nil {
			t.Fatalf("create %s: %v", tc.sid, err)
		}
		_, _ = st.FinalizeRun(ctx, r.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions", nil)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Sessions []localListedSession `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) != 1 {
		t.Fatalf("expected 1 collapsed orphan session, got %d: %+v", len(list.Sessions), list.Sessions)
	}
	if list.Sessions[0].SessionID != baseSID || list.Sessions[0].RunCount != 3 {
		t.Fatalf("unexpected orphan session: sid=%q runs=%d", list.Sessions[0].SessionID, list.Sessions[0].RunCount)
	}

	// Opening /app/sessions/<baseSID> must succeed with all 3 orphaned background runs.
	dReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions/"+baseSID, nil)
	dReq.Header.Set("Accept", "application/json")
	dResp, err := http.DefaultClient.Do(dReq)
	if err != nil {
		t.Fatal(err)
	}
	defer dResp.Body.Close()
	if dResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/sessions/%s status=%d want 200", baseSID, dResp.StatusCode)
	}
	var det localListedSession
	if err := json.NewDecoder(dResp.Body).Decode(&det); err != nil {
		t.Fatal(err)
	}
	if det.RunCount != 3 || det.SessionID != baseSID {
		t.Fatalf("unexpected orphan detail: sid=%q runs=%d", det.SessionID, det.RunCount)
	}

	// Deleting /sessions/<baseSID> removes all 3 orphaned runs cleanly.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/sessions/"+baseSID, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /sessions/%s status=%d", baseSID, delResp.StatusCode)
	}
	rem, err := st.ListRuns(ctx, ListFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(rem) != 0 {
		t.Fatalf("expected 0 remaining runs after deleting orphan session, got %d", len(rem))
	}
}

func TestLocalDeleteSessionDownwardOnlyAndFullCleanup(t *testing.T) {
	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ctx := context.Background()
	st := srv.Store()

	fg, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "sess-del-parent",
		ConversationID: "conv-del-parent",
		Prompt:         "Parent turn",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.FinalizeRun(ctx, fg.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})

	w1, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "sess-del-parent-wakeup-1",
		ConversationID: "conv-del-parent",
		PreviousStep:   fg.ID,
		IsBackground:   true,
		BackgroundKind: "wakeup",
		Prompt:         "Wakeup",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.FinalizeRun(ctx, w1.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})

	sub1, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "sess-del-sub-1",
		ConversationID: "conv-del-sub-1",
		PreviousStep:   fg.ID,
		IsBackground:   true,
		BackgroundKind: "subagent",
		Prompt:         "Subagent 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.FinalizeRun(ctx, sub1.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})

	// 1. Explicitly deleting a child subagent session must NOT walk upward to delete its parent.
	n, err := st.DeleteSession(ctx, "sess-del-sub-1")
	if err != nil || n != 1 {
		t.Fatalf("DeleteSession(sub) n=%d err=%v, want 1, nil", n, err)
	}
	if _, err := st.GetRun(ctx, fg.ID); err != nil {
		t.Fatalf("parent run should still exist after deleting child subagent: %v", err)
	}
	if _, err := st.GetRun(ctx, w1.ID); err != nil {
		t.Fatalf("sibling wakeup should still exist after deleting child subagent: %v", err)
	}

	// 2. Add another subagent and delete the parent session -> removes parent + wakeup + subagent.
	sub2, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "sess-del-sub-2",
		ConversationID: "conv-del-sub-2",
		PreviousStep:   fg.ID,
		IsBackground:   true,
		BackgroundKind: "subagent",
		Prompt:         "Subagent 2",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.FinalizeRun(ctx, sub2.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})

	n, err = st.DeleteSession(ctx, "sess-del-parent")
	if err != nil || n != 3 {
		t.Fatalf("DeleteSession(parent) n=%d err=%v, want 3, nil", n, err)
	}
	rem, err := st.ListRuns(ctx, ListFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(rem) != 0 {
		t.Fatalf("expected 0 runs after deleting parent session, got %d", len(rem))
	}
}

func TestLocalSessionsDoNotStripManuallyBackgroundedSessionID(t *testing.T) {
	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	r, _, err := srv.Store().CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "my-bg-feature",
		Prompt:         "Fix background gradient",
		IsBackground:   true,
		BackgroundKind: "background",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.Store().FinalizeRun(ctx, r.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions", nil)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Sessions []localListedSession `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) != 1 || list.Sessions[0].SessionID != "my-bg-feature" {
		t.Fatalf("expected session_id my-bg-feature preserved, got %+v", list.Sessions)
	}
}

func TestLocalSessionsSearchMatchOnWakeupResolvesParentSession(t *testing.T) {
	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	st := srv.Store()

	fg, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
		SessionID:      "sess-search-parent",
		ConversationID: "conv-search-parent",
		SessionTitle:   "Watchtower Architecture",
		Prompt:         "Design passive inventory",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.FinalizeRun(ctx, fg.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})

	for i, suffix := range []string{"-wakeup-next-1-100", "-wakeup-next-2-200"} {
		w, _, err := st.CreateOrJoinRun(ctx, contract.CreateRunRequest{
			SessionID:      "sess-search-parent" + suffix,
			ConversationID: "conv-search-parent",
			SessionTitle:   "Watchtower Architecture",
			PreviousStep:   fg.ID,
			IsBackground:   true,
			BackgroundKind: "wakeup",
			Prompt:         "Matched unique-needle-watchtower-" + string(rune('a'+i)),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = st.FinalizeRun(ctx, w.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted})
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions?q=unique-needle-watchtower", nil)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Sessions []localListedSession `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) != 1 {
		t.Fatalf("expected 1 folded session for wakeup search hits, got %d: %+v", len(list.Sessions), list.Sessions)
	}
	if list.Sessions[0].SessionID != "sess-search-parent" || !strings.HasSuffix(list.Sessions[0].Href, "/app/sessions/sess-search-parent") {
		t.Fatalf("expected canonical parent session_id sess-search-parent, got sid=%q href=%q", list.Sessions[0].SessionID, list.Sessions[0].Href)
	}
}

func TestLocalSessionDetailSortsRunsLatestFirst(t *testing.T) {
	srv, err := New(Config{
		DataDir: filepath.Join(t.TempDir(), "local"),
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	st := srv.Store()

	const sid = "sess-local-latest-first"
	createRun := func(prompt, prevID string, isBg bool) RunRecord {
		t.Helper()
		req := contract.CreateRunRequest{
			SessionID:      sid,
			ConversationID: "conv-local-latest-first",
			SessionTitle:   "Local Session Ordering",
			Prompt:         prompt,
			PreviousStep:   prevID,
			IsBackground:   isBg,
		}
		if isBg {
			req.BackgroundKind = "subagent"
		}
		r, _, err := st.CreateOrJoinRun(ctx, req)
		if err != nil {
			t.Fatalf("CreateOrJoinRun: %v", err)
		}
		if _, err := st.FinalizeRun(ctx, r.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted}); err != nil {
			t.Fatalf("FinalizeRun: %v", err)
		}
		return r
	}

	r1 := createRun("First prompt", "", false)
	time.Sleep(2 * time.Millisecond)
	r2 := createRun("Second background task", r1.ID, true)
	time.Sleep(2 * time.Millisecond)
	r3 := createRun("Latest prompt", r1.ID, false)

	// 1. HTML detail page renders runs latest-first (r3 -> r2 -> r1).
	htmlResp, err := http.Get(ts.URL + "/app/sessions/" + sid)
	if err != nil {
		t.Fatal(err)
	}
	defer htmlResp.Body.Close()
	if htmlResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/sessions/%s HTML status=%d", sid, htmlResp.StatusCode)
	}
	bodyBytes, _ := io.ReadAll(htmlResp.Body)
	body := string(bodyBytes)
	i3 := strings.Index(body, `data-run-id="`+r3.ID+`"`)
	i2 := strings.Index(body, `data-run-id="`+r2.ID+`"`)
	i1 := strings.Index(body, `data-run-id="`+r1.ID+`"`)
	if i3 < 0 || i2 < 0 || i1 < 0 || !(i3 < i2 && i2 < i1) {
		t.Fatalf("expected HTML runs latest-first (r3 < r2 < r1), got indices r3=%d r2=%d r1=%d", i3, i2, i1)
	}

	// 2. JSON detail response returns runs latest-first as well.
	jReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/sessions/"+sid, nil)
	jReq.Header.Set("Accept", "application/json")
	jResp, err := http.DefaultClient.Do(jReq)
	if err != nil {
		t.Fatal(err)
	}
	defer jResp.Body.Close()
	var detail localListedSession
	if err := json.NewDecoder(jResp.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.PreviewRuns) != 3 || detail.PreviewRuns[0].ID != r3.ID || detail.PreviewRuns[1].ID != r2.ID || detail.PreviewRuns[2].ID != r1.ID {
		t.Fatalf("expected JSON runs latest-first [%s, %s, %s], got %+v", r3.ID, r2.ID, r1.ID, detail.PreviewRuns)
	}
	if detail.LatestRunHref != "/s/"+r3.ID {
		t.Fatalf("expected LatestRunHref=/s/%s, got %q", r3.ID, detail.LatestRunHref)
	}
}
