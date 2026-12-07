//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package schemawatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestGeneratorDetectsBreakingRoutesJSONMigrationsAndEnvDrift(t *testing.T) {
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_sw",
		SessionID:       "sess_breaking_1",
		SessionRevision: 2,
		Title:           "Refactor billing webhook and drop legacy column",
		OwnerEmail:      "dev@23step.com",
		GitRepo:         "23Step.com",
		GitBranch:       "feat/billing-v2",
		StepCount:       8,
		RunCount:        1,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:   "run_sw_1",
				ShareID: "shr_sw_1",
				Name:    "Update routes, types, and migration",
				Outcome: "completed",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "t1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args: `{"Path":"web-app/internal/api/server.go","Target":"mux.HandleFunc(\"POST /v1/webhooks/stripe\", s.stripeHook)\nsecret := os.Getenv(\"LEGACY_WEBHOOK_KEY\")","Replacement":"mux.HandleFunc(\"POST /v2/webhooks/stripe\", s.stripeHook)\nsecret := os.Getenv(\"STRIPE_SIGNING_V2_SECRET\")"}`,
					},
					{
						ID:       "t2",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     "{\"Path\":\"web-app/internal/contract/types.go\",\"Target\":\"type Invoice struct {\\n\\tCustomerID string `json:\\\"customer_id\\\"`\\n}\",\"Replacement\":\"type Invoice struct {\\n\\tAccountID string `json:\\\"account_id\\\"`\\n}\"}",
					},
					{
						ID:       "t3",
						Kind:     "tool_call",
						ToolName: "write_file",
						Args:     `{"Path":"web-app/migrations/033_drop_legacy.sql","Content":"ALTER TABLE invoices DROP COLUMN legacy_customer_id;"}`,
					},
				},
			},
		},
	}

	if !SessionTouchesContractPaths(snap) {
		t.Fatal("expected SessionTouchesContractPaths=true")
	}

	gen := NewGenerator(VertexConfig{})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	sw := res.Structured
	if sw.Verdict != VerdictBreakingChange {
		t.Fatalf("expected verdict %q, got %q (score=%d)", VerdictBreakingChange, sw.Verdict, sw.Score)
	}
	if sw.Metrics.BreakingChanges < 3 {
		t.Fatalf("expected at least 3 breaking changes (route + JSON rename + DROP COLUMN), got %+v", sw.Metrics)
	}
	if sw.Metrics.DestructiveMigrations != 1 {
		t.Fatalf("expected 1 destructive migration, got %d", sw.Metrics.DestructiveMigrations)
	}
	if sw.Metrics.ConfigDriftCount < 1 {
		t.Fatalf("expected env drift for STRIPE_SIGNING_V2_SECRET, got %+v", sw.DriftItems)
	}
	svg := RenderDiagramSVG(sw.Diagram)
	if !strings.Contains(svg, `class="schemawatch-diagram-svg"`) || !strings.Contains(svg, "COMPATIBILITY GATE") {
		t.Fatalf("unexpected diagram SVG: %s", svg)
	}
	if !strings.Contains(res.Markdown, "DROP COLUMN legacy_customer_id") || !strings.Contains(res.UpgradeNotes, "Breaking Changes Requiring Coordination") {
		t.Fatalf("markdown or upgrade notes missing breaking details:\n%s", res.Markdown)
	}
}

func TestGeneratorBackwardCompatibleAdditiveChangesAndVertexEnrichment(t *testing.T) {
	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enrichment := StructuredSchemaWatch{
			VerdictReason: "Additive endpoint, RLS-protected table, and synced deploy env verified by passing tests.",
			TLDR:          "All contract additions are backward-compatible and verified by `go test ./...`.",
			UpgradeNotes:  "### SchemaWatch Checklist\n- [x] Safe zero-downtime migration verified.",
		}
		raw, _ := json.Marshal(enrichment)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":` + strconvQuote(string(raw)) + `}]}}],"usageMetadata":{"promptTokenCount":510,"candidatesTokenCount":180}}`))
	}))
	defer vertexMock.Close()

	exitZero := 0
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_sw",
		SessionID:       "sess_compat_1",
		SessionRevision: 1,
		Title:           "Add additive health v2 endpoint and RLS table",
		OwnerEmail:      "dev@23step.com",
		GitRepo:         "23Step.com",
		GitBranch:       "feat/additive",
		StepCount:       6,
		RunCount:        1,
		Runs: []marketplace.SnapshotRun{
			{
				RunID: "run_ok_1",
				Name:  "Add route, migration, deploy env, and run tests",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "t1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"web-app/internal/api/server.go","Target":"mux.HandleFunc(\"GET /health\", s.health)","Replacement":"mux.HandleFunc(\"GET /health\", s.health)\nmux.HandleFunc(\"GET /health/ready\", s.ready)\n_ = os.Getenv(\"STEP23_READY_TIMEOUT\")"}`,
					},
					{
						ID:       "t2",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"web-app/deploy/deploy-env.sh","Target":"STEP23_ENV=prod","Replacement":"STEP23_ENV=prod\nSTEP23_READY_TIMEOUT=5s"}`,
					},
					{
						ID:       "t3",
						Kind:     "tool_call",
						ToolName: "write_file",
						Args:     `{"Path":"web-app/migrations/034_ready_checks.sql","Content":"CREATE TABLE IF NOT EXISTS ready_checks (org_id TEXT NOT NULL, id TEXT PRIMARY KEY);\nALTER TABLE ready_checks ENABLE ROW LEVEL SECURITY;\nALTER TABLE ready_checks FORCE ROW LEVEL SECURITY;"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./...", ExitCode: &exitZero, StartedAt: "2026-11-25T07:00:00Z"},
				},
			},
		},
	}

	gen := NewGenerator(VertexConfig{
		ProjectID:  "step23-test",
		Endpoint:   vertexMock.URL,
		APIKey:     "test-key",
		HTTPClient: vertexMock.Client(),
	})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Structured.Verdict != VerdictBackwardCompatible || res.Structured.Score < 90 {
		t.Fatalf("expected Backward Compatible (>=90), got %s (%d): %+v", res.Structured.Verdict, res.Structured.Score, res.Structured)
	}
	if res.Structured.Metrics.RLSCoveredTables != 1 || res.Structured.Metrics.ConfigDriftCount != 0 {
		t.Fatalf("expected 1 RLS table and 0 config drift, got %+v", res.Structured.Metrics)
	}
	if res.InputTokens != 510 || res.OutputTokens != 180 {
		t.Fatalf("unexpected token counts: in=%d out=%d", res.InputTokens, res.OutputTokens)
	}
}

func TestWorkerSmartAutoSkipsNonContractSessionAndTracksOverage(t *testing.T) {
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	// Pre-fill 19 of 20 Free AI credits so 1st SchemaWatch run (1 credit) hits 20/20 and 2nd is capped.
	if _, _, _, err := db.RecordOrgAICreditUsage(ctx, tenant.SeedOrgID, 19, now); err != nil {
		t.Fatal(err)
	}
	_, err = db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               tenant.SeedOrgID,
		PluginID:            tenant.PluginSchemaWatch,
		Status:              "active",
		IncludedMonthlyDocs: 20,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		SubscribedByEmail:   "owner@23step.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	var overages int
	var signals []string
	worker := NewWorker(db, nil, NewGenerator(VertexConfig{}), WorkerConfig{
		Now: func() time.Time { return now },
		OnOverage: func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int) {
			overages++
		},
		OnNotify: func(orgID, kind, sessionID string) {
			signals = append(signals, kind)
		},
	})

	// 1. Pure CSS tweak in Smart Auto should be skipped!
	nonContractSnap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess_css_only",
		SessionRevision: 1,
		Title:           "Adjust button border radius",
		OwnerEmail:      "owner@23step.com",
		StepCount:       4,
		Runs: []marketplace.SnapshotRun{
			{
				RunID: "r_css",
				Traces: []marketplace.SnapshotTrace{
					{ID: "t_css", Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"web/styles/button.css","Target":"border-radius: 6px;","Replacement":"border-radius: 8px;"}`},
				},
			},
		},
	}
	rawCSS, _ := json.Marshal(nonContractSnap)
	resSkip, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess_css_only",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   rawCSS,
		Published:       true,
	})
	if err != nil || resSkip.Processed {
		t.Fatalf("expected non-contract session to be skipped in smart_auto, got processed=%v err=%v", resSkip.Processed, err)
	}

	// 2. Contract session in Smart Auto runs and consumes the 1 included doc.
	contractSnap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess_api_1",
		SessionRevision: 1,
		Title:           "Update API route",
		OwnerEmail:      "owner@23step.com",
		StepCount:       4,
		Runs: []marketplace.SnapshotRun{
			{
				RunID: "r_api",
				Traces: []marketplace.SnapshotTrace{
					{ID: "t_api", Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"web-app/internal/api/server.go","Target":"mux.HandleFunc(\"GET /v1/items\", s.items)","Replacement":"mux.HandleFunc(\"GET /v2/items\", s.items)"}`},
				},
			},
		},
	}
	rawAPI, _ := json.Marshal(contractSnap)
	res1, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess_api_1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   rawAPI,
		Published:       true,
	})
	if err != nil || !res1.Processed || res1.Overage {
		t.Fatalf("expected processed=true overage=false, got %+v err=%v", res1, err)
	}

	// 3. On-demand second check hits flat monthly cap (quota=1) and pauses with zero overage!
	contractSnap.SessionID = "sess_api_2"
	rawAPI2, _ := json.Marshal(contractSnap)
	res2, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess_api_2",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerOnDemand,
		InlinePayload:   rawAPI2,
		Published:       true,
	})
	if err != nil || res2.Processed || res2.Overage || overages != 0 {
		t.Fatalf("expected hard cap stop with zero overage on 2nd doc, got %+v overages=%d err=%v", res2, overages, err)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
