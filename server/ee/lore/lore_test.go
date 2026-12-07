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

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestLoreWorkerCreatesAndUpdatesLivingPagesAcrossSessions(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "lore.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	owner, err := db.EnsureUserOrg(ctx, "lead@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 25, 1, 0, 0, 0, time.UTC)
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               owner.OrgID,
		PluginID:            tenant.PluginLore,
		Status:              "active",
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 100,
	}); err != nil {
		t.Fatal(err)
	}

	w := NewWorker(db, nil, NewGenerator(lastlook.VertexConfig{}), WorkerConfig{
		Now: func() time.Time { return now },
	})

	exitZero := 0
	snap1 := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           owner.OrgID,
		SessionID:       "sess_lore_1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		Title:           "Opt-in Live Widget Progress Bar",
		OwnerEmail:      owner.Email,
		Visibility:      contract.VisTeam,
		Discoverability: contract.DiscTeam,
		GitRepo:         "https://github.com/23Step/23Step.com.git",
		GitBranch:       "main",
		RunCount:        1,
		StepCount:       6,
		ScreenshotCount: 1,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:      "run_lore_a",
				Name:       "Make progress bar opt-in",
				Prompt:     "Make the live widget progress bar opt-in during getting started",
				DurationMS: 42000,
				Outcome:    "completed",
				Traces: []marketplace.SnapshotTrace{
					{
						ID: "t1", Kind: "thought", Text: "Default showProgressBar to false so zero extra prompt tokens are injected unless opted in.",
					},
					{
						ID: "t2", Kind: "tool_call", ToolName: "edit_file",
						Args: `{"Path":".agents/hooks/step23_otel.py","Target":"return True","Replacement":"// TODO: add fallback for legacy preferences schema\nreturn bool(os.environ.get('STEP23_PROGRESS_BAR'))"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/api -run TestLive", ExitCode: &exitZero},
				},
			},
		},
		Keyframes: []marketplace.SnapshotKeyframe{
			{
				RunID:     "run_lore_a",
				Seq:       1,
				App:       "Chrome",
				Window:    "Create API key · 23step",
				Caption:   "Opt-in progress bar checkbox",
				ThumbPath: "/runs/run_lore_a/thumb/1",
				FullPath:  "/runs/run_lore_a/frames/1",
			},
		},
	}
	raw1, _ := json.Marshal(snap1)
	if _, err := w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           owner.OrgID,
		SessionID:       "sess_lore_1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   raw1,
		Published:       true,
	}); err != nil {
		t.Fatalf("HandleSession 1: %v", err)
	}

	sync1, err := db.GetLoreSync(ctx, owner, "sess_lore_1")
	if err != nil {
		t.Fatalf("GetLoreSync 1: %v", err)
	}
	if sync1.Status != tenant.LoreStatusReady || sync1.PagesCreated < 2 || sync1.RepoKey != "23Step/23Step.com" {
		t.Fatalf("unexpected sync1: %+v", sync1)
	}
	// Ensure Lore no longer narrates session steps or citation pills.
	for _, banned := range []string{"recorded coding run", "citation pill", "Step Evidence"} {
		if strings.Contains(strings.ToLower(sync1.Markdown), strings.ToLower(banned)) {
			t.Fatalf("lore markdown should not narrate steps (%q): %s", banned, sync1.Markdown)
		}
	}

	snap2 := snap1
	snap2.SessionID = "sess_lore_2"
	snap2.Title = "Also make step-link posting opt-in"
	snap2.Runs = []marketplace.SnapshotRun{
		{
			RunID:      "run_lore_b",
			Name:       "Make step-link opt-in",
			Prompt:     "Also make posting the step link at the end opt-in",
			DurationMS: 30000,
			Outcome:    "completed",
			Traces: []marketplace.SnapshotTrace{
				{
					ID: "t3", Kind: "tool_call", ToolName: "edit_file",
					Args: `{"Path":"desktop/settings.js","Target":"postStepLink: true","Replacement":"postStepLink: false"}`,
				},
			},
			Commands: []marketplace.SnapshotCommand{
				{Seq: 1, Command: "npm test", ExitCode: &exitZero},
			},
		},
	}
	raw2, _ := json.Marshal(snap2)
	if _, err := w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           owner.OrgID,
		SessionID:       "sess_lore_2",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   raw2,
		Published:       true,
	}); err != nil {
		t.Fatalf("HandleSession 2: %v", err)
	}

	sync2, err := db.GetLoreSync(ctx, owner, "sess_lore_2")
	if err != nil {
		t.Fatalf("GetLoreSync 2: %v", err)
	}
	if sync2.PagesUpdated < 1 {
		t.Fatalf("expected second session on same repo to update onboarding page, got created=%d updated=%d", sync2.PagesCreated, sync2.PagesUpdated)
	}

	pages, err := db.ListLorePages(ctx, owner, tenant.LoreFilter{View: "all", RepoKey: "23Step/23Step.com"})
	if err != nil {
		t.Fatalf("ListLorePages: %v", err)
	}
	if len(pages) < 3 {
		t.Fatalf("expected >= 3 living doc pages, got %d", len(pages))
	}

	var featurePayload, onboardPayload StoredPagePayload
	foundUpdatedOnboard := false
	for _, pg := range pages {
		var payload StoredPagePayload
		if err := json.Unmarshal([]byte(pg.PageJSON), &payload); err != nil {
			t.Fatalf("unmarshal page_json for %s: %v", pg.Slug, err)
		}
		if pg.Slug == "opt-in-live-widget-progress-bar" {
			featurePayload = payload
		}
		if pg.Slug == "onboarding-and-setup" {
			onboardPayload = payload
			if pg.Operation == "updated" && pg.Revision == 2 && pg.SessionCount == 2 {
				foundUpdatedOnboard = true
			}
		}
	}
	if !foundUpdatedOnboard {
		t.Fatalf("expected onboarding-and-setup at revision=2 session_count=2, got %+v", pages)
	}
	if featurePayload.Overview == "" || len(featurePayload.Decisions) == 0 || featurePayload.Onboarding == nil || len(featurePayload.Gaps) == 0 {
		t.Fatalf("expected overview, decisions, onboarding, and gaps on feature page: %+v", featurePayload)
	}
	if len(featurePayload.Diagram.Nodes) == 0 || !strings.Contains(featurePayload.Diagram.Mermaid, "flowchart LR") {
		t.Fatalf("expected feature design diagram with mermaid: %+v", featurePayload.Diagram)
	}
	// Onboarding page should merge entry points & commands across both sessions!
	if onboardPayload.Onboarding == nil || len(onboardPayload.Onboarding.EntryPoints) < 2 || len(onboardPayload.Onboarding.SetupAndRun) < 2 {
		t.Fatalf("expected merged onboarding entry points & commands across sessions, got %+v", onboardPayload.Onboarding)
	}

	handoff := CompileAgentHandoff("23Step/23Step.com", "Opt-in Live Widget Progress Bar", "", featurePayload)
	for _, want := range []string{"# Handoff:", "## Start Here (Onboarding)", "## Decisions Already Made", "## Design Diagram", "## Open Gaps & Next Steps"} {
		if !strings.Contains(handoff, want) {
			t.Fatalf("agent handoff missing %q:\n%s", want, handoff)
		}
	}
}

func TestLoreVertexSynthesizesSixPillarsAndPassesExistingContext(t *testing.T) {
	var capturedBody string
	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedBody = string(raw)

		sl := StructuredLoreSync{
			Summary: "Documented webhook retry handler, fixed duplicate delivery bug, and noted dead-letter queue gap.",
			Pages: []LorePageDraft{
				{
					Slug:      "webhook-delivery",
					Category:  "Features",
					Title:     "Webhook Delivery & Retries",
					Operation: "updated",
					Summary:   "Idempotent webhook dispatching with exponential backoff.",
					Overview:  "Dispatches signed webhook events with idempotency keys stored in PostgreSQL.",
					Diagram: lastlook.DiagramSection{
						Title:   "Webhook Delivery Flow",
						Caption: "API queues deliveries to worker with Postgres idempotency guard.",
						Mermaid: "flowchart LR\n  api[\"HTTP API\"] -->|enqueue| worker[\"Webhook Worker\"]\n  worker -->|dedupe| db[\"PostgreSQL\"]",
						Nodes: []lastlook.DiagramNode{
							{ID: "api", Label: "HTTP API", Sublabel: "POST /webhooks", Kind: "actor"},
							{ID: "worker", Label: "Webhook Worker", Sublabel: "backoff retries", Kind: "changed"},
							{ID: "db", Label: "PostgreSQL", Sublabel: "webhook_events", Kind: "service"},
						},
						Edges: []lastlook.DiagramEdge{
							{From: "api", To: "worker", Label: "enqueue"},
							{From: "worker", To: "db", Label: "dedupe"},
						},
					},
					Fixes: []LoreFix{
						{
							Title:     "Prevent duplicate webhook firing on retry race",
							RootCause: "Concurrent workers selected pending rows without row locking.",
							Fix:       "Switched queue claim query to SELECT ... FOR UPDATE SKIP LOCKED.",
							Files:     []string{"internal/webhooks/worker.go"},
						},
					},
					Decisions: []LoreDecision{
						{
							Decision:    "Cap exponential backoff at 15 minutes",
							Rationale:   "Prevents noisy retries while keeping recovery fast for transient outages.",
							Alternative: "Fixed 1-minute retry interval (risked thundering herd).",
						},
					},
					Onboarding: &LoreOnboarding{
						EntryPoints:  []string{"internal/webhooks/worker.go — retry loop and lock claim"},
						SetupAndRun:  []string{"go test ./internal/webhooks/..."},
						ConfigAndEnv: []string{"WEBHOOK_SIGNING_SECRET"},
						Gotchas:      []string{"Requires PostgreSQL 12+ for SKIP LOCKED behavior."},
					},
					Gaps: []LoreGap{
						{
							ID:         "dlq-replay-cli",
							Severity:   "medium",
							Title:      "No dead-letter queue replay command yet",
							Detail:     "Events exhausting max retries remain marked failed with no operator CLI to replay them.",
							NextStep:   "Add `webhooks replay --since` subcommand reading failed rows in internal/webhooks/cli.go.",
							TargetFile: "internal/webhooks/cli.go",
						},
					},
				},
			},
		}
		out, _ := json.Marshal(sl)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":320}}`, string(out))
	}))
	defer vertexMock.Close()

	gen := NewGenerator(lastlook.VertexConfig{
		ProjectID: "test-proj",
		Endpoint:  vertexMock.URL,
		APIKey:    "test-key",
	})
	exitFail, exitZero := 1, 0
	snap := marketplace.SessionSnapshotV1{
		SessionID: "sess_wh_1",
		Title:     "Fix webhook retry race",
		GitRepo:   "acme/payments",
		GitBranch: "fix/webhook-race",
		Runs: []marketplace.SnapshotRun{
			{
				RunID:  "r1",
				Prompt: "Fix duplicate webhook delivery when two workers poll simultaneously",
				Traces: []marketplace.SnapshotTrace{
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"internal/webhooks/worker.go","Target":"SELECT * FROM webhook_events","Replacement":"SELECT * FROM webhook_events FOR UPDATE SKIP LOCKED"}`},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/webhooks/...", ExitCode: &exitFail},
					{Seq: 2, Command: "go test ./internal/webhooks/...", ExitCode: &exitZero},
				},
			},
		},
	}
	existing := []ExistingPageHint{
		{
			Slug:        "webhook-delivery",
			Category:    "Features",
			Title:       "Webhook Delivery & Retries",
			Summary:     "Initial webhook queue",
			Overview:    "Delivers signed webhooks.",
			EntryPoints: []string{"internal/webhooks/worker.go"},
			OpenGaps:    []string{"Duplicate delivery under concurrency"},
		},
	}

	res, err := gen.Generate(context.Background(), snap, existing)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !strings.Contains(capturedBody, "untrusted_session_data") || !strings.Contains(capturedBody, "Duplicate delivery under concurrency") {
		t.Fatalf("expected wrapped untrusted digest and existing open gaps in Vertex payload")
	}
	if len(res.Structured.Pages) != 1 {
		t.Fatalf("expected 1 page even without legacy Sections, got %d", len(res.Structured.Pages))
	}
	pg := res.Structured.Pages[0]
	if pg.Operation != "updated" || len(pg.Fixes) != 1 || len(pg.Decisions) != 1 || pg.Onboarding == nil || len(pg.Gaps) != 1 {
		t.Fatalf("expected all 6 structured pillars on page: %+v", pg)
	}
	for _, want := range []string{"## Overview", "## Design Diagram", "## Fixes Made", "## Decisions", "## Onboarding", "## Open Gaps & Next Steps"} {
		if !strings.Contains(pg.Markdown, want) {
			t.Fatalf("page markdown missing %q:\n%s", want, pg.Markdown)
		}
	}
}
