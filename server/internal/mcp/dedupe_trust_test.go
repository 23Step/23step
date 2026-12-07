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

func TestMCPTrustsDaemonIdenticalToSeqOnly(t *testing.T) {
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
	key, _, err := db.CreateKey(ctx, owner, "reader", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	const runID = "44444444-2222-4333-8444-555555555555"
	if err := db.InsertRun(ctx, owner, tenant.RunMeta{
		ID: runID, Name: "Typed text", CreatedAt: "2026-11-22T18:00:00Z", Finalized: true, Visibility: "private",
	}); err != nil {
		t.Fatal(err)
	}
	base := renderUIFixturePNG(t, 320, 200, false, false)
	typed := renderUIFixturePNG(t, 320, 200, true, false)
	man := contract.Manifest{
		RunID: runID, ScreenW: 320, ScreenH: 200, CreatedAt: "2026-11-22T18:00:00Z",
		Finalized: true, FinalizedAt: "2026-11-22T18:00:08Z", FrameCount: 2,
		Frames: []contract.StoredFrame{
			{Frame: contract.Frame{Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-11-22T18:00:01Z", X: 10, Y: 10}},
			{Frame: contract.Frame{Seq: 2, Trigger: contract.TriggerKey, Ts: "2026-11-22T18:00:02Z", X: 12, Y: 10}},
		},
	}
	srv := &Server{
		DB: db,
		Frames: memFrames{man: map[string]contract.Manifest{runID: man}, img: map[string][]byte{
			runID + "#1": base, runID + "#2": typed,
		}},
		Plans: billing.DefaultCatalog(""), PublicURL: "https://mcp.23step.com",
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	sum := rpc(t, ts.URL+"/mcp", key, "tools/call", map[string]any{
		"name": "get_run_summary", "arguments": map[string]any{"run_id": runID},
	})
	if sum.IsError {
		t.Fatalf("summary: %s", textOf(sum))
	}
	var doc struct {
		FrameCount   int `json:"frame_count"`
		UniqueFrames int `json:"unique_frames"`
		DurationMS   int `json:"duration_ms"`
	}
	if err := json.Unmarshal(sum.Structured, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.FrameCount != 2 || doc.UniqueFrames != 2 {
		t.Fatalf("typed frames collapsed without identical_to_seq: frames=%d unique=%d\n%s", doc.FrameCount, doc.UniqueFrames, textOf(sum))
	}
	if strings.Contains(textOf(sum), "(1 uniq)") {
		t.Fatalf("summary reported one unique frame:\n%s", textOf(sum))
	}
	// First frame 18:00:01, finalize 18:00:08 on the same clock: 7s.
	if doc.DurationMS != 7000 {
		t.Fatalf("dur_ms=%d, want 7000 (first event through finalize)", doc.DurationMS)
	}
}
