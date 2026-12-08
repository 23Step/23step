//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package lore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestADRWorkerIsStrictlyOnDemandAndProducesSelfContainedRecord(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "adr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	owner, err := db.EnsureUserOrg(ctx, "lead@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               owner.OrgID,
		PluginID:            tenant.PluginLore,
		Status:              "active",
		TriggerMode:         tenant.TriggerModeSmartAuto, // Ignored because ADR is on-demand only.
		IncludedMonthlyDocs: 100,
	}); err != nil {
		t.Fatal(err)
	}

	w := NewWorker(db, nil, NewGenerator(lastlook.VertexConfig{}), WorkerConfig{
		Now: func() time.Time { return now },
	})

	exitZero := 0
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           owner.OrgID,
		SessionID:       "sess_adr_1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		Title:           "Default live progress bar to opt-in",
		OwnerEmail:      owner.Email,
		Visibility:      contract.VisTeam,
		Discoverability: contract.DiscTeam,
		GitRepo:         "https://github.com/23Step/23Step.com.git",
		GitBranch:       "feat/opt-in-progress",
		RunCount:        1,
		StepCount:       6,
		ScreenshotCount: 1,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:      "run_adr_a",
				Name:       "Make progress bar opt-in",
				Prompt:     "Make the live widget progress bar opt-in instead of injecting prompt tokens by default",
				DurationMS: 42000,
				Outcome:    "completed",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:   "t1",
						Kind: "thought",
						Text: "Default showProgressBar to false instead of opt-out so zero extra prompt tokens are injected unless enabled.",
					},
					{
						ID: "t2", Kind: "tool_call", ToolName: "edit_file",
						Args: `{"Path":".agents/hooks/step23_otel.py","Target":"return True","Replacement":"// TODO: add fallback for legacy preferences schema\nreturn bool(os.environ.get('PROGRESS_BAR_ENABLED'))"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/api -run TestLive", ExitCode: &exitZero},
				},
			},
		},
		Keyframes: []marketplace.SnapshotKeyframe{
			{
				RunID:     "run_adr_a",
				Seq:       1,
				App:       "Chrome",
				Window:    "Create API key · 23step",
				Caption:   "Opt-in progress bar checkbox",
				ThumbPath: "/runs/run_adr_a/thumb/1",
				FullPath:  "/runs/run_adr_a/frames/1",
			},
		},
	}
	rawAuto, _ := json.Marshal(snap)

	// 1. Auto-completed sessions MUST be skipped (zero wiki sprawl, zero credit burn).
	resAuto, err := w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           owner.OrgID,
		SessionID:       "sess_adr_1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   rawAuto,
		Published:       true,
	})
	if err != nil {
		t.Fatalf("HandleSession auto: %v", err)
	}
	if resAuto.Processed {
		t.Fatalf("expected auto trigger to be skipped for on-demand ADR plugin")
	}
	if _, gerr := db.GetLoreSync(ctx, owner, "sess_adr_1"); gerr == nil {
		t.Fatalf("expected no ADR record created on auto trigger")
	}

	// 2. Explicit on-demand trigger synthesizes 1 self-contained ADR and costs 1 credit.
	snap.TriggerSource = marketplace.TriggerOnDemand
	rawDemand, _ := json.Marshal(snap)
	resDemand, err := w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           owner.OrgID,
		SessionID:       "sess_adr_1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerOnDemand,
		InlinePayload:   rawDemand,
		Published:       true,
	})
	if err != nil {
		t.Fatalf("HandleSession on_demand: %v", err)
	}
	if !resDemand.Processed {
		t.Fatalf("expected on_demand ADR to be processed")
	}

	doc, err := db.GetLoreSync(ctx, owner, "sess_adr_1")
	if err != nil {
		t.Fatalf("GetLoreSync: %v", err)
	}
	if doc.Status != tenant.LoreStatusReady || doc.PagesCreated != 1 || doc.PagesUpdated != 0 || doc.RepoKey != "23Step/23Step.com" {
		t.Fatalf("unexpected doc: %+v", doc)
	}
	// Verify no wiki-tree pages were written or overwritten.
	pages, err := db.ListLorePages(ctx, owner, tenant.LoreFilter{View: "all", RepoKey: "23Step/23Step.com"})
	if err != nil {
		t.Fatalf("ListLorePages: %v", err)
	}
	if len(pages) != 0 {
		t.Fatalf("expected 0 plugin_lore_pages created by ADR worker, got %d", len(pages))
	}

	var st StructuredLoreSync
	if err := json.Unmarshal([]byte(doc.SyncJSON), &st); err != nil {
		t.Fatalf("unmarshal sync_json: %v", err)
	}
	if st.ADR == nil {
		t.Fatalf("expected st.ADR to be populated")
	}
	if st.ADR.Filename != "docs/adr/2026-12-08-default-live-progress-bar-to-opt-in.md" {
		t.Fatalf("unexpected ADR filename: %q", st.ADR.Filename)
	}
	if st.ADR.Status != ADRStatusAccepted {
		t.Fatalf("expected Accepted status when test passed, got %q", st.ADR.Status)
	}
	if len(st.Evidence) == 0 || st.Evidence[0].StepHref == "" {
		t.Fatalf("expected populated grounded evidence with step links, got %+v", st.Evidence)
	}
	if len(st.ADR.Diagram.Nodes) == 0 || !strings.Contains(st.ADR.Diagram.Mermaid, "flowchart LR") {
		t.Fatalf("expected illustrative diagram with mermaid: %+v", st.ADR.Diagram)
	}
	if len(st.ADR.Options) < 2 {
		t.Fatalf("expected chosen option plus extracted alternative hint, got %+v", st.ADR.Options)
	}
	for _, want := range []string{"# ADR:", "**Status:** Accepted", "## Context & Problem Statement", "## Decision", "## Options Considered", "## Consequences", "## Grounded Evidence"} {
		if !strings.Contains(doc.Markdown, want) {
			t.Fatalf("ADR markdown missing %q:\n%s", want, doc.Markdown)
		}
	}
	for _, banned := range []string{"recorded coding run", "citation pill", "In Run 1"} {
		if strings.Contains(strings.ToLower(doc.Markdown), strings.ToLower(banned)) {
			t.Fatalf("ADR markdown should not narrate session mechanics (%q):\n%s", banned, doc.Markdown)
		}
	}

	handoff := CompileADRHandoff("23Step/23Step.com", st.ADR)
	for _, want := range []string{"# Handoff:", "## Decision Already Made", "## Rejected Alternatives", "## Entry Points & Verification"} {
		if !strings.Contains(handoff, want) {
			t.Fatalf("handoff missing %q:\n%s", want, handoff)
		}
	}
	// Verify exactly 1 AI credit was charged (not 2).
	_, used, _, _, _ := db.CheckOrgAICreditsForDepth(ctx, owner.OrgID, tenant.PluginLore, tenant.AnalysisDepthStandard, now)
	if used != 1 {
		t.Fatalf("expected 1 AI credit used for standard ADR, got %d", used)
	}
}

func TestADRVertexSynthesisGroundsCitationsAndEnforcesHonestStatus(t *testing.T) {
	var capturedBody string
	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedBody = string(raw)

		sl := StructuredLoreSync{
			Summary: "Use SELECT ... FOR UPDATE SKIP LOCKED in Postgres instead of Redis for webhook queue claims.",
			ADR: &ADRRecord{
				Slug:     "postgres-skip-locked-webhooks",
				Title:    "Use Postgres SKIP LOCKED for webhook delivery claims",
				Status:   ADRStatusAccepted, // Should be downgraded because test failed!
				TLDR:     "We claim pending webhooks with Postgres SKIP LOCKED instead of adding Redis; zero new infra, modest throughput ceiling.",
				Context:  "Concurrent webhook workers picked the same pending row during retry bursts and double-delivered events.",
				Drivers:  []string{"Zero new infrastructure dependencies", "At-least-once delivery with strict lock ownership"},
				Decision: "Wrap pending row selection in a transaction using `SELECT ... FOR UPDATE SKIP LOCKED`.",
				Invariants: []string{
					"Never hold the claim transaction open across outbound HTTP calls.",
				},
				Diagram: lastlook.DiagramSection{
					Title:   "Webhook Claim Boundary",
					Caption: "Workers claim disjoint rows atomically inside PostgreSQL.",
					Mermaid: "flowchart LR\n  api[\"HTTP API\"] -->|insert| db[\"PostgreSQL\"]\n  worker[\"Workers\"] -->|SKIP LOCKED| db",
					Nodes: []lastlook.DiagramNode{
						{ID: "api", Label: "HTTP API", Sublabel: "POST /webhooks", Kind: "actor"},
						{ID: "worker", Label: "Webhook Workers", Sublabel: "concurrent pool", Kind: "changed"},
						{ID: "db", Label: "PostgreSQL", Sublabel: "SKIP LOCKED", Kind: "service"},
					},
					Edges: []lastlook.DiagramEdge{
						{From: "api", To: "db", Label: "enqueue"},
						{From: "worker", To: "db", Label: "claim rows"},
					},
				},
				Options: []ADROption{
					{
						Name:    "Postgres SKIP LOCKED",
						Chosen:  true,
						Summary: "Row-level locking on the existing webhook_events table.",
						Pros:    []string{"Zero new operational services", "Transactional with event creation"},
						Cons:    []string{"Binds queue polling load to primary Postgres"},
						CiteIDs: []string{"E1", "E999"}, // E999 should be stripped!
					},
					{
						Name:    "Redis Streams consumer group",
						Chosen:  false,
						Summary: "Dedicated Redis broker for webhook jobs.",
						Pros:    []string{"Higher burst fan-out"},
						Cons:    []string{"Extra service to operate and dual-write consistency gap"},
						WhyNot:  "Adds Redis ops burden for <50 events/sec workload.",
					},
				},
				Consequences: ADRConsequences{
					Positive: []string{"Eliminates duplicate claims across parallel workers."},
					Negative: []string{"Requires index maintenance on (status, next_retry_at)."},
					Risks:    []string{"Dead-letter replay is not yet wired."},
				},
				OpenQuestions: []ADRQuestion{
					{
						ID:         "dlq-replay",
						Severity:   "medium",
						Title:      "Add dead-letter replay endpoint",
						Detail:     "Exhausted webhook deliveries stay marked failed with no admin retry trigger.",
						NextStep:   "Add POST /webhooks/{id}/replay.",
						TargetFile: "internal/webhooks/worker.go",
					},
				},
			},
		}
		outRaw, _ := json.Marshal(sl)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":920,"candidatesTokenCount":340}}`, string(outRaw))
	}))
	defer vertexMock.Close()

	exitFail := 1
	gen := NewGenerator(lastlook.VertexConfig{
		ProjectID: "test-proj",
		Endpoint:  vertexMock.URL,
		APIKey:    "test-key",
	})
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	res, err := gen.GenerateAt(context.Background(), marketplace.SessionSnapshotV1{
		SessionID:  "sess_wh_1",
		Title:      "Fix duplicate webhook deliveries",
		GitRepo:    "acme/api",
		GitBranch:  "fix/webhook-race",
		OwnerEmail: "eng@acme.test",
		Runs: []marketplace.SnapshotRun{
			{
				RunID:   "run_wh_1",
				Prompt:  "Fix duplicate webhook firing without introducing Redis",
				Outcome: "completed",
				Traces: []marketplace.SnapshotTrace{
					{
						ID: "t1", Kind: "tool_call", ToolName: "edit_file",
						Args: `{"Path":"internal/webhooks/worker.go","Target":"SELECT * FROM webhook_events","Replacement":"SELECT * FROM webhook_events FOR UPDATE SKIP LOCKED"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/webhooks/...", ExitCode: &exitFail},
				},
			},
		},
	}, nil, now)
	if err != nil {
		t.Fatalf("GenerateAt: %v", err)
	}
	if !strings.Contains(capturedBody, "You are 23step ADR") {
		t.Fatalf("expected ADR system prompt in Vertex payload")
	}
	if res.Structured.ADR.Status != ADRStatusNeedsVerification {
		t.Fatalf("expected failing test to force Needs Verification status, got %q", res.Structured.ADR.Status)
	}
	if len(res.Structured.ADR.Options[0].CiteIDs) != 1 || res.Structured.ADR.Options[0].CiteIDs[0] != "E1" {
		t.Fatalf("expected bogus citation E999 stripped, got %+v", res.Structured.ADR.Options[0].CiteIDs)
	}
	if !strings.Contains(res.Markdown, "Redis Streams consumer group") || !strings.Contains(res.Markdown, "Invariants to Preserve") {
		t.Fatalf("expected options and invariants in markdown:\n%s", res.Markdown)
	}
}

func TestADRVertexFailureReturnsErrorWithoutChargingCredits(t *testing.T) {
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"overloaded"}`))
	}))
	defer errSrv.Close()

	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "adr-err.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	owner, _ := db.EnsureUserOrg(ctx, "eng@acme.test")
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	_, _ = db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               owner.OrgID,
		PluginID:            tenant.PluginLore,
		Status:              "active",
		IncludedMonthlyDocs: 100,
	})
	w := NewWorker(db, nil, NewGenerator(lastlook.VertexConfig{
		ProjectID: "test-proj",
		Endpoint:  errSrv.URL,
		APIKey:    "test-key",
	}), WorkerConfig{Now: func() time.Time { return now }})

	raw, _ := json.Marshal(marketplace.SessionSnapshotV1{
		OrgID:         owner.OrgID,
		SessionID:     "sess_err_1",
		TriggerSource: marketplace.TriggerOnDemand,
		Title:         "Fail cleanly",
		OwnerEmail:    owner.Email,
	})
	_, err = w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         owner.OrgID,
		SessionID:     "sess_err_1",
		TriggerSource: marketplace.TriggerOnDemand,
		InlinePayload: raw,
		Published:     true,
	})
	if err == nil {
		t.Fatalf("expected Vertex 503 error instead of silent regex fallback")
	}
	_, used, _, _, _ := db.CheckOrgAICreditsForDepth(ctx, owner.OrgID, tenant.PluginLore, tenant.AnalysisDepthStandard, now)
	if used != 0 {
		t.Fatalf("expected 0 credits charged on Vertex error, got %d", used)
	}
	doc, gerr := db.GetLoreSync(ctx, owner, "sess_err_1")
	if gerr != nil || doc.Status != tenant.LoreStatusFailed {
		t.Fatalf("expected failed status recorded, got err=%v doc=%+v", gerr, doc)
	}
}

func TestExtractEffectiveADRAdaptsLegacyLorePages(t *testing.T) {
	legacy := StructuredLoreSync{
		RepoKey: "acme/web",
		Summary: "Legacy summary",
		Pages: []LorePageDraft{
			{
				Slug:     "auth-cookies",
				Title:    "HttpOnly Session Cookies",
				Overview: "Store opaque tokens in HttpOnly cookies instead of localStorage.",
				Decisions: []LoreDecision{
					{Decision: "Use HttpOnly cookies", Rationale: "Prevents XSS token exfiltration.", Alternative: "localStorage JWT"},
				},
				Gaps: []LoreGap{
					{ID: "csrf-check", Severity: "medium", Title: "Add SameSite check", Detail: "Verify Origin header on mutations."},
				},
			},
		},
	}
	rec := ExtractEffectiveADR(legacy, "fallback", "acme/web", "main", "dev@acme.test", "2026-11-20T00:00:00Z")
	if rec == nil || rec.Title != "HttpOnly Session Cookies" || len(rec.Options) != 2 || len(rec.OpenQuestions) != 1 {
		t.Fatalf("unexpected adapted legacy ADR: %+v", rec)
	}
	if rec.Filename != "docs/adr/2026-11-20-auth-cookies.md" {
		t.Fatalf("unexpected filename: %q", rec.Filename)
	}
}
