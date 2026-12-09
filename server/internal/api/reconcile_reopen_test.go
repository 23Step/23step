package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestReconcileOutcomeAndReopenPrematurelyFinalizedRun(t *testing.T) {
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
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	sendRunSpan := func(sessionID, runID string, spanByte byte, tsTime time.Time, hookEv, toolName, text string) string {
		t.Helper()
		ns := uint64(tsTime.UnixNano())
		resAttrs := []*commonpb.KeyValue{
			{Key: "step23.session_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: sessionID}}},
			{Key: "gen_ai.client.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini"}}},
		}
		if runID != "" {
			resAttrs = append(resAttrs, &commonpb.KeyValue{
				Key:   "step23.run_id",
				Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: runID}},
			})
		}
		spanAttrs := []*commonpb.KeyValue{
			{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: hookEv}}},
		}
		if toolName != "" {
			spanAttrs = append(spanAttrs, &commonpb.KeyValue{
				Key:   "gen_ai.tool.name",
				Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: toolName}},
			})
		}
		if text != "" {
			attrKey := "gen_ai.input.messages"
			if hookEv == "afterAgentResponse" {
				attrKey = "gen_ai.output.messages"
			} else if hookEv == "PostToolUse" {
				attrKey = "gen_ai.tool.call.result"
			}
			spanAttrs = append(spanAttrs, &commonpb.KeyValue{
				Key:   attrKey,
				Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: text}},
			})
		}
		req := &colltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: resAttrs},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, spanByte},
					SpanId:            []byte{1, 2, 3, 4, 5, 6, 7, spanByte},
					Name:              "gen_ai.client.hook." + hookEv,
					StartTimeUnixNano: ns,
					EndTimeUnixNano:   ns + 1000,
					Attributes:        spanAttrs,
				}},
			}},
		}}}
		raw, err := protojson.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		httpReq, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/traces", bytes.NewReader(raw))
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
			t.Fatalf("post /v1/traces status = %d", resp.StatusCode)
		}
		return strings.TrimSpace(resp.Header.Get("X-Step23-Run-Id"))
	}

	now := time.Now().UTC()
	t0 := now.Add(-15 * time.Minute)
	convID := "921734bd-reopen-test"
	sessID := "gemini-agent-" + convID

	// 1. Start a live hooked run with prompt + tool_result (no assistant_response yet).
	runID := sendRunSpan(sessID, "", 1, t0, "UserPromptSubmit", "", "Create an MCP API for plugins")
	if runID == "" {
		t.Fatal("expected runID from initial UserPromptSubmit")
	}
	sendRunSpan(sessID, runID, 2, t0.Add(2*time.Minute), "PreToolUse", "read_file", "")
	sendRunSpan(sessID, runID, 3, t0.Add(2*time.Minute+5*time.Second), "PostToolUse", "read_file", "package pluginops")

	// Prematurely finalize as stopped_by_user (non-killed) at t0+3m.
	prematureFinAt := t0.Add(3 * time.Minute).Format(time.RFC3339Nano)
	finRes := postJSON(t, ts, http.MethodPost, "/runs/"+runID+"/finalize",
		`{"outcome":"stopped_by_user","finalized_at":"`+prematureFinAt+`"}`, testToken)
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("premature finalize status=%d body=%s", finRes.StatusCode, readBody(t, finRes))
	}
	_ = readBody(t, finRes)

	metaStopped, err := srv.accounts.GetRun(ctx, ownerP, runID)
	if err != nil || !metaStopped.Finalized || metaStopped.Outcome != contract.StepStatusStoppedByUser {
		t.Fatalf("expected stopped_by_user before continuation, got %+v err=%v", metaStopped, err)
	}

	// 2. Live PreToolUse continuation arrives after FinalizedAt -> run must reopen to Running!
	sendRunSpan(sessID, runID, 4, t0.Add(8*time.Minute), "PreToolUse", "update_steps", "")

	metaReopened, err := srv.accounts.GetRun(ctx, ownerP, runID)
	if err != nil {
		t.Fatal(err)
	}
	if metaReopened.Finalized || metaReopened.Outcome != "" || metaReopened.FinalizedAt != "" {
		t.Fatalf("expected live PreToolUse continuation to reopen run, got %+v", metaReopened)
	}

	manRes := authed(t, ts, http.MethodGet, "/runs/"+runID, "")
	var liveMan contract.Manifest
	if err := decodeJSON(t, manRes, &liveMan); err != nil {
		t.Fatal(err)
	}
	if liveMan.Finalized || liveMan.Outcome != "" {
		t.Fatalf("expected GET /runs/%s manifest to be unfinalized after reopen, got %+v", runID, liveMan)
	}

	var docRunning contract.StepDocument
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+metaReopened.ShareID+".json", "", testOwner)
	if err := decodeJSON(t, docRes, &docRunning); err != nil {
		t.Fatal(err)
	}
	if docRunning.Finalized || docRunning.StepStatus != contract.StepStatusRunning {
		t.Fatalf("expected viewer status running after reopen, got finalized=%v status=%q", docRunning.Finalized, docRunning.StepStatus)
	}

	// 3. Prematurely finalize again, then verify an active POST /runs/reconcile pass also reopens it.
	finRes2 := postJSON(t, ts, http.MethodPost, "/runs/"+runID+"/finalize",
		`{"outcome":"stopped_by_user","finalized_at":"`+t0.Add(9*time.Minute).Format(time.RFC3339Nano)+`"}`, testToken)
	_ = readBody(t, finRes2)

	activeRecReq := contract.ReconcileRequest{
		Hostname: "mac-1.home",
		Sessions: []contract.ReconcileSession{{
			Harness:        "gemini",
			SessionID:      sessID,
			ConversationID: convID,
			Idle:           false,
			Killed:         false,
			Runs: []contract.ReconcileRun{{
				RunID:     runID,
				Prompt:    "Create an MCP API for plugins",
				CreatedAt: t0.Format(time.RFC3339Nano),
				Finalized: false,
				Steps: []contract.ReconcileStep{{
					Key:  "agy:0:prompt",
					Kind: "user_prompt",
					Ts:   t0.Format(time.RFC3339Nano),
					Text: "Create an MCP API for plugins",
				}},
			}},
		}},
	}
	rawRecActive, _ := json.Marshal(activeRecReq)
	recRes1 := postJSON(t, ts, http.MethodPost, "/runs/reconcile", string(rawRecActive), testToken)
	if recRes1.StatusCode != http.StatusOK {
		t.Fatalf("active reconcile status=%d body=%s", recRes1.StatusCode, readBody(t, recRes1))
	}
	_ = readBody(t, recRes1)

	metaReopened2, err := srv.accounts.GetRun(ctx, ownerP, runID)
	if err != nil || metaReopened2.Finalized {
		t.Fatalf("expected active POST /runs/reconcile to reopen run, got %+v err=%v", metaReopened2, err)
	}

	// 4. Now reconcile when the non-killed turn genuinely finishes (even without trailing prose):
	//    it must finalize as "completed" (NOT "stopped_by_user") with the true final timestamp!
	trueEndAt := t0.Add(14 * time.Minute)
	doneRecReq := contract.ReconcileRequest{
		Hostname: "mac-1.home",
		Sessions: []contract.ReconcileSession{{
			Harness:        "gemini",
			SessionID:      sessID,
			ConversationID: convID,
			Idle:           true,
			IdleAt:         trueEndAt.Format(time.RFC3339Nano),
			Killed:         false,
			Runs: []contract.ReconcileRun{{
				RunID:       runID,
				Prompt:      "Create an MCP API for plugins",
				CreatedAt:   t0.Format(time.RFC3339Nano),
				Finalized:   true,
				FinalizedAt: trueEndAt.Format(time.RFC3339Nano),
				Steps: []contract.ReconcileStep{
					{Key: "agy:0:prompt", Kind: "user_prompt", Ts: t0.Format(time.RFC3339Nano), Text: "Create an MCP API for plugins"},
					{Key: "agy:3:tc:0", Kind: "tool_call", Ts: trueEndAt.Format(time.RFC3339Nano), ToolName: "write_file", Args: `{"Path":"pluginops.go"}`},
				},
			}},
		}},
	}
	rawRecDone, _ := json.Marshal(doneRecReq)
	recRes2 := postJSON(t, ts, http.MethodPost, "/runs/reconcile", string(rawRecDone), testToken)
	if recRes2.StatusCode != http.StatusOK {
		t.Fatalf("done reconcile status=%d body=%s", recRes2.StatusCode, readBody(t, recRes2))
	}
	_ = readBody(t, recRes2)

	metaDone, err := srv.accounts.GetRun(ctx, ownerP, runID)
	if err != nil {
		t.Fatal(err)
	}
	if !metaDone.Finalized || metaDone.Outcome != contract.StepStatusCompleted {
		t.Fatalf("expected non-killed reconciled run to be completed, got Finalized=%v Outcome=%q", metaDone.Finalized, metaDone.Outcome)
	}
	parsedFin, ok := contract.ParseStepTime(metaDone.FinalizedAt)
	if !ok || parsedFin.Before(trueEndAt) {
		t.Fatalf("expected FinalizedAt >= %s, got %q", trueEndAt.Format(time.RFC3339Nano), metaDone.FinalizedAt)
	}

	// 5. Verify a turn abandoned mid-tool past StaleRunTimeout (35m ago) reconciles as "inactive_timeout",
	//    while an explicitly killed turn reconciles as "stopped_by_user".
	tStale := now.Add(-35 * time.Minute)
	staleRunID := "44444444-5555-4666-8777-888888888888"
	staleCreated := tStale.Format(time.RFC3339Nano)
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: staleRunID, RunName: "Long abandoned task", OrgID: ownerP.OrgID, Scale: 1, CreatedAt: staleCreated, Source: "otel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: staleRunID, OwnerEmail: testOwner, Name: "Long abandoned task", Source: "otel",
		Visibility: "private", CreatedAt: staleCreated, Prompt: "Long abandoned task", SessionID: "gemini-agent-stale-conv",
	}); err != nil {
		t.Fatal(err)
	}
	sendRunSpan("gemini-agent-stale-conv", staleRunID, 11, tStale.Add(time.Minute), "PreToolUse", "run_command", "")

	killedRunID := sendRunSpan("gemini-agent-killed-conv", "", 20, t0, "UserPromptSubmit", "", "User canceled task")
	sendRunSpan("gemini-agent-killed-conv", killedRunID, 21, t0.Add(time.Minute), "PreToolUse", "run_command", "")

	batchReq := contract.ReconcileRequest{
		Hostname: "mac-1.home",
		Sessions: []contract.ReconcileSession{
			{
				Harness:        "gemini",
				SessionID:      "gemini-agent-stale-conv",
				ConversationID: "stale-conv",
				Idle:           true,
				IdleAt:         tStale.Add(time.Minute).Format(time.RFC3339Nano),
				Runs: []contract.ReconcileRun{{
					RunID:       staleRunID,
					Prompt:      "Long abandoned task",
					CreatedAt:   tStale.Format(time.RFC3339Nano),
					Finalized:   true,
					FinalizedAt: tStale.Add(time.Minute).Format(time.RFC3339Nano),
				}},
			},
			{
				Harness:        "gemini",
				SessionID:      "gemini-agent-killed-conv",
				ConversationID: "killed-conv",
				Idle:           true,
				Killed:         true,
				IdleAt:         t0.Add(time.Minute).Format(time.RFC3339Nano),
				Runs: []contract.ReconcileRun{{
					RunID:       killedRunID,
					Prompt:      "User canceled task",
					CreatedAt:   t0.Format(time.RFC3339Nano),
					Finalized:   true,
					Killed:      true,
					FinalizedAt: t0.Add(time.Minute).Format(time.RFC3339Nano),
				}},
			},
		},
	}
	rawBatch, _ := json.Marshal(batchReq)
	recRes3 := postJSON(t, ts, http.MethodPost, "/runs/reconcile", string(rawBatch), testToken)
	if recRes3.StatusCode != http.StatusOK {
		t.Fatalf("batch reconcile status=%d body=%s", recRes3.StatusCode, readBody(t, recRes3))
	}
	_ = readBody(t, recRes3)

	staleMeta, _ := srv.accounts.GetRun(ctx, ownerP, staleRunID)
	if !staleMeta.Finalized || staleMeta.Outcome != contract.StepStatusInactive {
		t.Fatalf("expected 35m abandoned run to reconcile as inactive_timeout, got %+v", staleMeta)
	}
	killedMeta, _ := srv.accounts.GetRun(ctx, ownerP, killedRunID)
	if !killedMeta.Finalized || killedMeta.Outcome != contract.StepStatusStoppedByUser || !killedMeta.Killed {
		t.Fatalf("expected killed run to reconcile as stopped_by_user with Killed=true, got %+v", killedMeta)
	}

	// 6. Reconciling an open run with fresh LastActivityAt (e.g. from an active background task log)
	//    advances LastActivityUnix so the stale-run reaper keeps it open past StaleRunTimeout.
	bgRunID := "55555555-6666-4777-8888-999999999999"
	bgCreated := tStale.Format(time.RFC3339Nano)
	if err := srv.store.CreateRun(ctx, contract.Run{
		RunID: bgRunID, RunName: "Watch long CI", OrgID: ownerP.OrgID, Scale: 1, CreatedAt: bgCreated, Source: "otel",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, ownerP, tenant.RunMeta{
		ID: bgRunID, OwnerEmail: testOwner, Name: "Watch long CI", Source: "otel",
		Visibility: "private", CreatedAt: bgCreated, Prompt: "Watch long CI", SessionID: "gemini-agent-bg-act-conv",
		ConversationID: "bg-act-conv",
	}); err != nil {
		t.Fatal(err)
	}
	freshAct := now.Add(-15 * time.Second).UTC()
	bgActReq := contract.ReconcileRequest{
		Hostname: "mac-1.home",
		Sessions: []contract.ReconcileSession{{
			Harness:        "gemini",
			SessionID:      "gemini-agent-bg-act-conv",
			ConversationID: "bg-act-conv",
			Idle:           false,
			Runs: []contract.ReconcileRun{{
				RunID:          bgRunID,
				Prompt:         "Watch long CI",
				CreatedAt:      bgCreated,
				Finalized:      false,
				LastActivityAt: freshAct.Format(time.RFC3339Nano),
			}},
		}},
	}
	rawBgAct, _ := json.Marshal(bgActReq)
	recRes4 := postJSON(t, ts, http.MethodPost, "/runs/reconcile", string(rawBgAct), testToken)
	if recRes4.StatusCode != http.StatusOK {
		t.Fatalf("bg activity reconcile status=%d body=%s", recRes4.StatusCode, readBody(t, recRes4))
	}
	_ = readBody(t, recRes4)

	bgMeta, err := srv.accounts.GetRun(ctx, ownerP, bgRunID)
	if err != nil {
		t.Fatal(err)
	}
	if bgMeta.Finalized {
		t.Fatalf("expected active background-task run to remain unfinalized, got %+v", bgMeta)
	}
	if bgMeta.LastActivityUnix < freshAct.Add(-time.Second).UnixNano() {
		t.Fatalf("expected LastActivityUnix >= %d, got %d", freshAct.UnixNano(), bgMeta.LastActivityUnix)
	}
}
