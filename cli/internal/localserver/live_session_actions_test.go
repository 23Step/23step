package localserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
)

func TestLiveSessionCompleteAndBackground(t *testing.T) {
	srv, err := New(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	postJSON := func(path string, payload any) *http.Response {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.Post(ts.URL+path, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Create a 2-turn foreground session (turn 1 done, turn 2 running).
	r1, _, err := srv.Store().CreateOrJoinRun(context.Background(), contract.CreateRunRequest{
		SessionID: "sess-live-actions",
		Prompt:    "First turn prompt",
		RunName:   "First turn",
	})
	if err != nil {
		t.Fatalf("create r1: %v", err)
	}
	if _, err := srv.Store().FinalizeRun(context.Background(), r1.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted}); err != nil {
		t.Fatalf("finalize r1: %v", err)
	}
	r2, _, err := srv.Store().CreateOrJoinRun(context.Background(), contract.CreateRunRequest{
		SessionID:    "sess-live-actions",
		PreviousStep: r1.ID,
		Prompt:       "Second turn prompt",
		RunName:      "Second turn",
	})
	if err != nil {
		t.Fatalf("create r2: %v", err)
	}

	// 1. Move session to background -> updates BOTH r1 and r2.
	bgRes := postJSON("/app/live/sessions/background", map[string]any{
		"session_id": "sess-live-actions",
		"run_ids":    []string{r2.ID, r1.ID},
		"background": true,
	})
	defer bgRes.Body.Close()
	if bgRes.StatusCode != http.StatusOK {
		t.Fatalf("background status=%d", bgRes.StatusCode)
	}
	var bgBody struct {
		OK           bool     `json:"ok"`
		IsBackground bool     `json:"is_background"`
		UpdatedRuns  int      `json:"updated_runs"`
		RunIDs       []string `json:"run_ids"`
	}
	if err := json.NewDecoder(bgRes.Body).Decode(&bgBody); err != nil {
		t.Fatal(err)
	}
	if !bgBody.OK || !bgBody.IsBackground || bgBody.UpdatedRuns != 2 {
		t.Fatalf("unexpected background response: %+v", bgBody)
	}
	snap, err := srv.buildLiveSnapshot(context.Background(), ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, ag := range snap.Agents {
		if ag.SessionID == "sess-live-actions" {
			if !ag.IsBackground || ag.BackgroundKind != "background" {
				t.Fatalf("expected run %s to be background, got bg=%v kind=%q", ag.RunID, ag.IsBackground, ag.BackgroundKind)
			}
		}
	}

	// Reconciler sync with IsBackground=false must match the existing moved runs without duplicating.
	recRes := postJSON("/runs/reconcile", contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{
			{
				Harness:           "claude-code",
				SessionID:         "sess-live-actions",
				CreateMissingRuns: true,
				Runs: []contract.ReconcileRun{
					{Prompt: "First turn prompt", Finalized: true},
					{
						Prompt:    "Second turn prompt",
						Finalized: false,
						Steps: []contract.ReconcileStep{
							{Kind: "tool_call", ToolName: "Read", Ts: time.Now().UTC().Format(time.RFC3339Nano)},
						},
					},
				},
			},
		},
	})
	defer recRes.Body.Close()
	if recRes.StatusCode != http.StatusOK {
		t.Fatalf("reconcile status=%d", recRes.StatusCode)
	}
	var recBody contract.ReconcileResponse
	if err := json.NewDecoder(recRes.Body).Decode(&recBody); err != nil {
		t.Fatal(err)
	}
	if recBody.RunsCreated != 0 {
		t.Fatalf("reconcile created %d duplicate runs for backgrounded session", recBody.RunsCreated)
	}

	// 2. Force session to completed state -> finalizes r2 with ManualCompletedDetail.
	compRes := postJSON("/app/live/sessions/complete", map[string]any{
		"session_id": "sess-live-actions",
		"run_ids":    []string{r2.ID},
	})
	defer compRes.Body.Close()
	if compRes.StatusCode != http.StatusOK {
		t.Fatalf("complete status=%d", compRes.StatusCode)
	}
	var compBody struct {
		OK            bool     `json:"ok"`
		CompletedRuns int      `json:"completed_runs"`
		RunIDs        []string `json:"run_ids"`
	}
	if err := json.NewDecoder(compRes.Body).Decode(&compBody); err != nil {
		t.Fatal(err)
	}
	if !compBody.OK || compBody.CompletedRuns != 1 {
		t.Fatalf("unexpected complete response: %+v", compBody)
	}
	gotR2, err := srv.Store().GetRun(context.Background(), r2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotR2.Finalized || gotR2.Outcome != contract.StepStatusCompleted || gotR2.OutcomeDetail != contract.ManualCompletedDetail {
		t.Fatalf("r2 not manually completed: %+v", gotR2)
	}

	// Reconciler & trailing OTLP tool_call must NOT reopen a manually forced-completed run.
	recRes2 := postJSON("/runs/reconcile", contract.ReconcileRequest{
		Sessions: []contract.ReconcileSession{
			{
				Harness:   "claude-code",
				SessionID: "sess-live-actions",
				Runs: []contract.ReconcileRun{
					{Prompt: "First turn prompt", Finalized: true},
					{
						RunID:     r2.ID,
						Prompt:    "Second turn prompt",
						Finalized: false,
						Steps: []contract.ReconcileStep{
							{Kind: "tool_call", ToolName: "Edit", Ts: time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339Nano)},
						},
					},
				},
			},
		},
	})
	defer recRes2.Body.Close()
	if recRes2.StatusCode != http.StatusOK {
		t.Fatalf("reconcile2 status=%d", recRes2.StatusCode)
	}
	if _, _, err := srv.Store().StoreTraceEvents(context.Background(), []otelmap.Event{
		{
			RunID:     r2.ID,
			SessionID: "sess-live-actions",
			Kind:      "tool_call",
			ToolName:  "Bash",
			Ts:        time.Now().UTC().Add(3 * time.Second).Format(time.RFC3339Nano),
			TsUnix:    time.Now().UTC().Add(3 * time.Second).UnixNano(),
		},
	}, false); err != nil {
		t.Fatal(err)
	}
	gotR2After, err := srv.Store().GetRun(context.Background(), r2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotR2After.Finalized {
		t.Fatalf("manually completed run was unexpectedly reopened: %+v", gotR2After)
	}

	// 3. Subsequent new run in the moved-to-background session inherits is_background=true.
	r3, _, err := srv.Store().CreateOrJoinRun(context.Background(), contract.CreateRunRequest{
		SessionID: "sess-live-actions",
		Prompt:    "Third turn prompt",
	})
	if err != nil {
		t.Fatalf("create r3: %v", err)
	}
	if !r3.IsBackground || r3.BackgroundKind != "background" {
		t.Fatalf("expected r3 to inherit background state, got bg=%v kind=%q", r3.IsBackground, r3.BackgroundKind)
	}

	// 4. Moving session back to foreground (background: false) restores foreground state.
	fgRes := postJSON("/app/live/sessions/background", map[string]any{
		"session_id": "sess-live-actions",
		"background": false,
	})
	defer fgRes.Body.Close()
	if fgRes.StatusCode != http.StatusOK {
		t.Fatalf("foreground status=%d", fgRes.StatusCode)
	}
	gotR3, err := srv.Store().GetRun(context.Background(), r3.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotR3.IsBackground || gotR3.BackgroundKind != "" {
		t.Fatalf("expected r3 back in foreground, got bg=%v kind=%q", gotR3.IsBackground, gotR3.BackgroundKind)
	}

	// 5. Finalized waiting_for_user session (unanswered AskUserQuestion) can also be forced to completed.
	rWait, _, err := srv.Store().CreateOrJoinRun(context.Background(), contract.CreateRunRequest{
		SessionID: "sess-waiting-only",
		Prompt:    "Ask me something",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Store().StoreTraceEvents(context.Background(), []otelmap.Event{
		{
			RunID:     rWait.ID,
			SessionID: "sess-waiting-only",
			Kind:      "tool_call",
			ToolName:  "AskUserQuestion",
			Args:      `{"questions":[{"question":"Proceed?"}]}`,
			Ts:        time.Now().UTC().Format(time.RFC3339Nano),
			TsUnix:    time.Now().UTC().UnixNano(),
		},
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Store().FinalizeRun(context.Background(), rWait.ID, contract.FinalizeRequest{Outcome: contract.StepStatusCompleted}); err != nil {
		t.Fatal(err)
	}
	snapWait, err := srv.buildLiveSnapshot(context.Background(), ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	foundWaiting := false
	for _, ag := range snapWait.Agents {
		if ag.RunID == rWait.ID && ag.Status == contract.StepStatusWaitingForUser {
			foundWaiting = true
		}
	}
	if !foundWaiting {
		t.Fatalf("expected rWait to start in waiting_for_user")
	}
	compWaitRes := postJSON("/app/live/sessions/complete", map[string]any{
		"session_id": "sess-waiting-only",
		"run_ids":    []string{rWait.ID},
	})
	defer compWaitRes.Body.Close()
	if compWaitRes.StatusCode != http.StatusOK {
		t.Fatalf("complete waiting status=%d", compWaitRes.StatusCode)
	}
	snapDone, err := srv.buildLiveSnapshot(context.Background(), ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, ag := range snapDone.Agents {
		if ag.RunID == rWait.ID {
			if ag.Status != contract.StepStatusCompleted || ag.Stage != "completed" {
				t.Fatalf("expected rWait forced to completed, got status=%q stage=%q", ag.Status, ag.Stage)
			}
		}
	}

	// 6. Unknown session returns 404; empty payload returns 400.
	if res := postJSON("/app/live/sessions/complete", map[string]any{"session_id": "nonexistent"}); res.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown session, got %d", res.StatusCode)
	}
	if res := postJSON("/app/live/sessions/background", map[string]any{}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty payload, got %d", res.StatusCode)
	}
}
