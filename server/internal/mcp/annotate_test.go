package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestAnnotateRunOnListedFramelessRunAndSharePath(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	rwKey, _, err := db.CreateKey(ctx, owner, "agent-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	keyPrincipal, err := db.ResolveKey(ctx, rwKey)
	if err != nil {
		t.Fatal(err)
	}

	const otelRunID = "22222222-3333-4444-8555-666666666666"
	const otelShareID = "ffffffffffffffffffffffffffffffff"
	if err := db.InsertRun(ctx, keyPrincipal, tenant.RunMeta{
		ID:         otelRunID,
		OwnerEmail: owner.Email,
		ShareID:    otelShareID,
		Name:       "Investigate annotate_run bug",
		CreatedAt:  "2026-11-24T04:00:00Z",
		Source:     "otel",
		Visibility: "private",
		Prompt:     "Fix annotate_run returning not found",
		SessionID:  "conv-annotate-fix",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, keyPrincipal, []tenant.TraceEvent{
		{
			ID:     "ev-1",
			OrgID:  owner.OrgID,
			RunID:  otelRunID,
			Kind:   "user_prompt",
			Ts:     "2026-11-24T04:00:00Z",
			TsUnix: 1795489200000000000,
			Text:   "Fix annotate_run returning not found",
		},
	}); err != nil {
		t.Fatal(err)
	}

	var notifiedRun string
	srv := &Server{
		DB:        db,
		Frames:    memFrames{man: map[string]contract.Manifest{otelRunID: {RunID: otelRunID, Source: "otel"}}},
		Plans:     billing.DefaultCatalog(""),
		PublicURL: "https://mcp.23step.com",
		AppURL:    "https://app.23step.com",
		NotifyRunUpdated: func(orgID, runID string) {
			notifiedRun = runID
		},
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. List runs via get_run_summary (no run_id) — confirms the frameless OTel run is listed.
	listed := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "get_run_summary",
		"arguments": map[string]any{},
	})
	if listed.IsError || !strings.Contains(textOf(listed), otelRunID) {
		t.Fatalf("expected listed runs to contain %s: %+v %s", otelRunID, listed, textOf(listed))
	}

	// 2. Annotating the listed frameless run by run_id succeeds (seq=0 run-level note).
	ann1 := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "annotate_run",
		"arguments": map[string]any{"run_id": otelRunID, "text": "Root cause: frameless runs had maxSeq=0"},
	})
	if ann1.IsError {
		t.Fatalf("annotate_run on listed frameless run failed: %+v (%s)", ann1, textOf(ann1))
	}
	if notifiedRun != otelRunID {
		t.Fatalf("NotifyRunUpdated got %q, want %q", notifiedRun, otelRunID)
	}
	var annDoc map[string]any
	if err := json.Unmarshal(ann1.Structured, &annDoc); err != nil {
		t.Fatal(err)
	}
	if annDoc["run_id"] != otelRunID || int(annDoc["seq"].(float64)) != 0 {
		t.Fatalf("unexpected structured output: %+v", annDoc)
	}

	// 3. Annotating via relative /s/<share_id> URL and omitting run_id (active run) both append cleanly.
	ann2 := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "annotate_run",
		"arguments": map[string]any{"run_id": "/s/" + otelShareID, "text": "Verified relative share path"},
	})
	if ann2.IsError {
		t.Fatalf("annotate_run via /s/<id> failed: %+v (%s)", ann2, textOf(ann2))
	}
	ann3 := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "annotate_run",
		"arguments": map[string]any{"text": "Verified active run fallback"},
	})
	if ann3.IsError {
		t.Fatalf("annotate_run active run fallback failed: %+v (%s)", ann3, textOf(ann3))
	}

	// 4. Explicit seq > 0 on a frameless run returns "seq is past the last frame", not "not found".
	pastSeq := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "annotate_run",
		"arguments": map[string]any{"run_id": otelRunID, "seq": 2, "text": "too far"},
	})
	if !pastSeq.IsError || !strings.Contains(textOf(pastSeq), "seq is past the last frame") {
		t.Fatalf("expected seq past last frame error, got: %+v (%s)", pastSeq, textOf(pastSeq))
	}

	// 5. Run summary, search_run_logs (per-run & cross-run), and get_step surface the note without inflating frame/screenshot counts.
	sum := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "get_run_summary",
		"arguments": map[string]any{"run_id": otelRunID},
	})
	if sum.IsError || !strings.Contains(textOf(sum), "Root cause: frameless runs") {
		t.Fatalf("get_run_summary missing run-level note: %s", textOf(sum))
	}

	perRunSearch := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "search_run_logs",
		"arguments": map[string]any{"run_id": otelRunID, "q": "relative share path"},
	})
	if perRunSearch.IsError || !strings.Contains(textOf(perRunSearch), "Verified relative share path") {
		t.Fatalf("per-run search_run_logs missed run note: %s", textOf(perRunSearch))
	}

	crossSearch := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "search_run_logs",
		"arguments": map[string]any{"q": "frameless"},
	})
	if crossSearch.IsError || !strings.Contains(textOf(crossSearch), otelRunID) {
		t.Fatalf("cross-run search_run_logs missed run note: %s", textOf(crossSearch))
	}

	stepDoc := rpc(t, ts.URL+"/mcp", rwKey, "tools/call", map[string]any{
		"name":      "get_step",
		"arguments": map[string]any{"run_id": otelRunID},
	})
	if stepDoc.IsError || !strings.Contains(string(stepDoc.Structured), `"agent_note":`) {
		t.Fatalf("get_step missing agent_note: %s", stepDoc.Structured)
	}

	meta, err := db.GetRun(ctx, owner, otelRunID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.FrameCount != 0 || meta.ScreenshotCount != 0 {
		t.Fatalf("frameless note inflated counts: frame=%d screenshot=%d", meta.FrameCount, meta.ScreenshotCount)
	}
	shots, err := db.ListSteps(ctx, owner, tenant.StepFilter{Mine: true, HasScreenshots: true, Limit: 10})
	if err != nil || len(shots) != 0 {
		t.Fatalf("frameless run leaked into HasScreenshots filter: %+v %v", shots, err)
	}
}
