//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package memory

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestHalfVecRoundTripAndCosine(t *testing.T) {
	v1 := LocalEmbed("fix oauth 302 redirect loop on staging callback")
	v2 := LocalEmbed("oauth redirect callback loop staging fix")
	v3 := LocalEmbed("postgresql vacuum autovacuum disk compaction")

	blob1 := tenant.EncodeHalfVec(v1)
	if len(blob1) != tenant.MemoryEmbedDim*2 {
		t.Fatalf("halfvec len = %d, want %d", len(blob1), tenant.MemoryEmbedDim*2)
	}
	dec := tenant.DecodeHalfVec(blob1)
	for i := range v1 {
		if math.Abs(float64(v1[i]-dec[i])) > 0.002 {
			t.Fatalf("dim %d drift too high: orig=%v dec=%v", i, v1[i], dec[i])
		}
	}

	simRelated := tenant.CosineSimHalfBlob(v2, blob1)
	simUnrelated := tenant.CosineSimHalfBlob(v3, blob1)
	if simRelated <= simUnrelated+0.2 {
		t.Fatalf("expected related similarity (%v) >> unrelated (%v)", simRelated, simUnrelated)
	}
	if lit := tenant.FormatPGVector(v1[:3]); !strings.HasPrefix(lit, "[") || !strings.HasSuffix(lit, "]") {
		t.Fatalf("unexpected pgvector literal: %q", lit)
	}
}

func TestSelectiveChunkingRedactsSecrets(t *testing.T) {
	exit1 := 1
	exit0 := 0
	run := tenant.RunMeta{
		ID:              "run_sec_1",
		OrgID:           "org_1",
		OwnerEmail:      "alice@example.com",
		Name:            "Fix Stripe webhook HMAC check",
		Visibility:      "org",
		Discoverability: "org",
		ShareID:         "share_sec_1",
		GitRepo:         "acme/payments",
		GitBranch:       "fix/webhook-hmac",
		Harness:         "claude-code",
		Model:           "claude-sonnet",
		Prompt:          "Fix webhook signature verification using whsec_supersecretvalue1234567890",
		CreatedAt:       "2026-11-30T10:00:00Z",
		CreatedUnix:     time.Now().UTC().UnixNano(),
	}
	events := []tenant.TraceEvent{
		{Kind: "thought", Text: "Signature tolerance was too tight; checking raw body before JSON decode."},
		{Kind: "tool_call", ToolName: "edit_file", Args: `{"path":"internal/billing/webhook.go"}`},
		{Kind: "assistant_response", Text: "Verified raw body HMAC with 5-minute tolerance and all tests pass."},
	}
	cmds := []tenant.Command{
		{Command: "go test ./internal/billing -run TestWebhook", ExitCode: &exit1},
		{Command: "go test ./internal/billing/...", ExitCode: &exit0},
	}
	notes := map[int]tenant.FrameNote{
		2: {Seq: 2, Description: "Confirmed staging webhook replay returns 200."},
	}
	comments := []contract.Comment{
		{Author: "bob@example.com", Text: "Keep the replay idempotency table check."},
	}

	chunks := BuildRunChunks(run, events, cmds, notes, comments, LocalEmbedModelLabel, true)
	if len(chunks) != 4 {
		t.Fatalf("expected 4 selective chunks (summary, errors_fixes, decisions_diffs, notes), got %d", len(chunks))
	}
	for _, c := range chunks {
		if strings.Contains(c.Content, "whsec_supersecretvalue1234567890") {
			t.Fatalf("raw secret leaked into memory chunk %s: %s", c.ChunkID, c.Content)
		}
		if c.StepHref != "/s/share_sec_1" {
			t.Fatalf("unexpected step href %q", c.StepHref)
		}
	}
}

func TestHybridRecallVisibilityDeletionAndVertexMock(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()

	if err := db.EnsureSeed(ctx, "alice@23step.com", []string{"bob@23step.com"}); err != nil {
		t.Fatal(err)
	}
	alice, err := db.PrincipalForEmail(ctx, "alice@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.PrincipalForEmail(ctx, "bob@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	carol, err := db.EnsureUserOrg(ctx, "carol@other.example")
	if err != nil {
		t.Fatal(err)
	}

	var embedCalls atomic.Int32
	var askCalls atomic.Int32
	mockVertex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ":predict"):
			embedCalls.Add(1)
			var req struct {
				Instances []struct {
					Content string `json:"content"`
				} `json:"instances"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			preds := make([]map[string]any, len(req.Instances))
			for i, inst := range req.Instances {
				preds[i] = map[string]any{
					"embeddings": map[string]any{
						"values": LocalEmbed(inst.Content),
					},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"predictions": preds})
		case strings.HasSuffix(r.URL.Path, ":generateContent"):
			askCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []map[string]any{
					{
						"content": map[string]any{
							"parts": []map[string]any{
								{"text": "The staging OAuth redirect loop was fixed by normalizing the canonical resource URI and PKCE callback host [1]."},
							},
						},
					},
				},
				"usageMetadata": map[string]any{
					"promptTokenCount":     420,
					"candidatesTokenCount": 32,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockVertex.Close)

	svc := NewService(db, Config{
		Vertex: VertexConfig{
			ProjectID: "step23-test",
			Endpoint:  mockVertex.URL,
			APIKey:    "test-token",
		},
		Workers: 1,
	})
	t.Cleanup(svc.Close)

	// 1. Alice's org-discoverable run about OAuth redirect loop.
	if err := db.InsertRun(ctx, alice, tenant.RunMeta{
		ID:              "run_oauth_fix",
		OwnerEmail:      alice.Email,
		ShareID:         "sh_oauth_fix",
		Name:            "Fix OAuth redirect loop on staging",
		Prompt:          "Staging OAuth callback bounces in an infinite 302 loop when PKCE resource URI has a trailing slash.",
		Visibility:      "org",
		Discoverability: "org",
		GitRepo:         "23step/api",
		GitBranch:       "fix/oauth-redirect",
		Harness:         "cursor",
		Model:           "gemini-4-neon",
		Finalized:       true,
		CreatedAt:       "2026-11-29T12:00:00Z",
		CreatedUnix:     time.Now().UTC().Add(-2 * time.Hour).UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, alice, []tenant.TraceEvent{
		{ID: "ev_oauth_1", RunID: "run_oauth_fix", Kind: "assistant_response", Text: "Normalized canonical RFC 8707 resource URI and removed trailing slash mismatch on callback.", Ts: "2026-11-29T12:01:00Z", TsUnix: time.Now().UTC().UnixNano()},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Alice's PRIVATE run (must never leak to Bob or Carol!).
	if err := db.InsertRun(ctx, alice, tenant.RunMeta{
		ID:              "run_private_salary",
		OwnerEmail:      alice.Email,
		ShareID:         "sh_priv",
		Name:            "Confidential payroll script",
		Prompt:          "Debug private executive compensation export and OAuth token rotation.",
		Visibility:      "private",
		Discoverability: "hidden",
		GitRepo:         "23step/internal",
		Finalized:       true,
		CreatedAt:       "2026-11-29T13:00:00Z",
		CreatedUnix:     time.Now().UTC().Add(-1 * time.Hour).UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}

	n1, err := svc.IndexRun(ctx, alice.OrgID, "run_oauth_fix")
	if err != nil || n1 == 0 {
		t.Fatalf("IndexRun oauth_fix: n=%d err=%v", n1, err)
	}
	callsAfterFirst := embedCalls.Load()
	// Re-indexing unchanged run must skip Vertex embed calls via content hash!
	nAgain, err := svc.IndexRun(ctx, alice.OrgID, "run_oauth_fix")
	if err != nil || nAgain != 0 {
		t.Fatalf("expected 0 chunks re-indexed on unchanged run, got n=%d err=%v", nAgain, err)
	}
	if embedCalls.Load() != callsAfterFirst {
		t.Fatalf("expected 0 extra embed calls on unchanged run, got %d -> %d", callsAfterFirst, embedCalls.Load())
	}

	if _, err := svc.IndexRun(ctx, alice.OrgID, "run_private_salary"); err != nil {
		t.Fatal(err)
	}

	// Bob (same org) sees org-discoverable OAuth run, NEVER Alice's private run.
	bobRes, err := svc.Recall(ctx, bob, RecallRequest{Query: "how did we resolve staging OAuth callback 302 loop?", Mode: "hybrid", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(bobRes.Hits) == 0 {
		t.Fatalf("expected Bob to recall org-discoverable OAuth run")
	}
	for _, h := range bobRes.Hits {
		if h.RunID == "run_private_salary" {
			t.Fatalf("visibility leak: Bob received Alice's private run in Team Brain recall: %+v", h)
		}
	}
	if bobRes.Hits[0].RunID != "run_oauth_fix" {
		t.Fatalf("expected run_oauth_fix ranked first, got %+v", bobRes.Hits[0])
	}

	// Alice sees her own private run when searching for it.
	aliceRes, err := svc.Recall(ctx, alice, RecallRequest{Query: "confidential payroll compensation", Mode: "hybrid", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	foundPriv := false
	for _, h := range aliceRes.Hits {
		if h.RunID == "run_private_salary" {
			foundPriv = true
		}
	}
	if !foundPriv {
		t.Fatalf("expected Alice to recall her own private run, got %+v", aliceRes.Hits)
	}

	// Carol (different org) sees zero hits.
	carolRes, err := svc.Recall(ctx, carol, RecallRequest{Query: "staging OAuth callback redirect loop", Mode: "hybrid", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(carolRes.Hits) != 0 {
		t.Fatalf("cross-org isolation failure: Carol saw %d hits", len(carolRes.Hits))
	}

	// Ask Team Brain synthesizes grounded answer via Vertex mock with citations.
	askRes, err := svc.Ask(ctx, bob, AskRequest{Question: "How did we fix the staging OAuth redirect loop?"})
	if err != nil {
		t.Fatal(err)
	}
	if askCalls.Load() != 1 {
		t.Fatalf("expected 1 Vertex ask call, got %d", askCalls.Load())
	}
	if !strings.Contains(askRes.Answer, "[1]") || len(askRes.Citations) == 0 {
		t.Fatalf("unexpected ask response: %+v", askRes)
	}

	// Lowering visibility on run_oauth_fix to private hides it from Bob immediately!
	if _, err := db.SetStepAccess(ctx, alice, "run_oauth_fix", "private", "hidden", true, true); err != nil {
		t.Fatal(err)
	}
	bobAfterHide, err := svc.Recall(ctx, bob, RecallRequest{Query: "staging OAuth redirect loop", Mode: "hybrid", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(bobAfterHide.Hits) != 0 {
		t.Fatalf("expected 0 hits for Bob after run lowered to private, got %+v", bobAfterHide.Hits)
	}

	// Deleting run removes its memory chunks in the same transaction.
	runMeta, err := db.GetRun(ctx, alice, "run_oauth_fix")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRun(ctx, alice, runMeta); err != nil {
		t.Fatal(err)
	}
	aliceAfterDel, err := svc.Recall(ctx, alice, RecallRequest{Query: "staging OAuth redirect loop", Mode: "hybrid", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range aliceAfterDel.Hits {
		if h.RunID == "run_oauth_fix" {
			t.Fatalf("deleted run still returned from memory_chunks: %+v", h)
		}
	}
}
