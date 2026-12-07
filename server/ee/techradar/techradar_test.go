//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package techradar_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/internal/tenant"
)

func openTestDB(t *testing.T) *tenant.DB {
	t.Helper()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.EnsureSeed(context.Background(), "alice@23step.com", []string{"bob@23step.com"}); err != nil {
		t.Fatalf("ensure seed: %v", err)
	}
	return db
}

func makeEnvelope(t *testing.T, snap marketplace.SessionSnapshotV1) marketplace.SessionEnvelope {
	t.Helper()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	return marketplace.SessionEnvelope{
		OrgID:           snap.OrgID,
		SessionID:       snap.SessionID,
		SessionRevision: snap.SessionRevision,
		TriggerSource:   snap.TriggerSource,
		InlinePayload:   raw,
		Published:       true,
	}
}

func TestTechRadarAccumulatesPromotesAndDetectsMigrations(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	_, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               tenant.SeedOrgID,
		PluginID:            tenant.PluginTechRadar,
		Status:              "active",
		CurrentPeriodEnd:    now.AddDate(0, 1, 0).Format(time.RFC3339),
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 150,
		SubscribedByEmail:   "alice@23step.com",
	})
	if err != nil {
		t.Fatalf("subscribe techradar: %v", err)
	}

	gen := techradar.NewGenerator(lastlook.VertexConfig{})
	worker := techradar.NewWorker(db, nil, gen, techradar.WorkerConfig{
		Now: func() time.Time { return now },
	})

	// Session 1: Spike in prototypes/ introducing Temporal
	s1 := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess-proto-1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		Title:           "Prototype Temporal workflow runner",
		OwnerEmail:      "alice@23step.com",
		Visibility:      contract.VisOrg,
		Discoverability: contract.DiscOrg,
		GitRepo:         "https://github.com/23Step/23Step.com.git",
		GitBranch:       "spike/temporal-poc",
		RunCount:        1,
		StepCount:       4,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:  "run-p1",
				Name:   "Prototype Temporal",
				Prompt: "Build a quick prototype exploring Temporal workflows",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "t1",
						Kind:     "tool",
						ToolName: "write_file",
						Args:     `{"Path":"prototypes/temporal-poc/worker.go","Content":"package main\nimport \"go.temporal.io/sdk/client\"\nfunc main() {}"}`,
					},
				},
			},
		},
	}

	res1, err := worker.HandleSession(ctx, makeEnvelope(t, s1))
	if err != nil || !res1.Processed {
		t.Fatalf("session 1 handle failed: res=%+v err=%v", res1, err)
	}

	pAlice := tenant.Principal{
		OrgID:   tenant.SeedOrgID,
		Email:   "alice@23step.com",
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeUI: true, tenant.ScopeRead: true},
	}
	blips1, err := db.ListTechRadarBlips(ctx, pAlice, tenant.TechRadarFilter{View: "all"})
	if err != nil {
		t.Fatalf("list blips 1: %v", err)
	}
	var temporalBlip tenant.TechRadarBlip
	for _, b := range blips1 {
		if b.TechKey == "temporal" {
			temporalBlip = b
		}
	}
	if temporalBlip.TechKey == "" {
		t.Fatalf("expected temporal blip in %+v", blips1)
	}
	if temporalBlip.Ring != techradar.RingPrototyping {
		t.Fatalf("expected temporal to start in prototyping, got %q", temporalBlip.Ring)
	}

	// Session 2: Migrate from Apache Kafka to Temporal with passing Go tests!
	exitZero := 0
	s2 := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess-migrate-2",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		Title:           "Migrate marketplace from Kafka to Temporal",
		OwnerEmail:      "alice@23step.com",
		Visibility:      contract.VisOrg,
		Discoverability: contract.DiscOrg,
		GitRepo:         "https://github.com/23Step/23Step.com.git",
		GitBranch:       "feat/temporal-cutover",
		RunCount:        1,
		StepCount:       6,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:  "run-m2",
				Name:   "Switch from Apache Kafka to Temporal",
				Prompt: "Migrate the marketplace broker from Apache Kafka to Temporal and run go test",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "t1",
						Kind:     "tool",
						ToolName: "edit_file",
						Args:     `{"Path":"web-app/go.mod","Target":"require github.com/twmb/franz-go v1.18.0","Replacement":"require go.temporal.io/sdk v1.29.0"}`,
					},
					{
						ID:       "t2",
						Kind:     "tool",
						ToolName: "write_file",
						Args:     `{"Path":"web-app/internal/marketplace/engine.go","Content":"package marketplace\nimport \"go.temporal.io/sdk/worker\"\n// SignalWithStartWorkflow"}`,
					},
					{
						ID:       "t3",
						Kind:     "tool",
						ToolName: "write_file",
						Args:     `{"Path":"web-app/internal/marketplace/engine_test.go","Content":"package marketplace\nimport \"testing\"\nfunc TestEngine(t *testing.T) {}"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/marketplace/...", ExitCode: &exitZero},
				},
			},
		},
	}

	res2, err := worker.HandleSession(ctx, makeEnvelope(t, s2))
	if err != nil || !res2.Processed {
		t.Fatalf("session 2 handle failed: res=%+v err=%v", res2, err)
	}

	blips2, err := db.ListTechRadarBlips(ctx, pAlice, tenant.TechRadarFilter{View: "all"})
	if err != nil {
		t.Fatalf("list blips 2: %v", err)
	}
	byKey := map[string]tenant.TechRadarBlip{}
	for _, b := range blips2 {
		byKey[b.TechKey] = b
	}
	tb2 := byKey["temporal"]
	if tb2.SessionCount != 2 {
		t.Fatalf("expected temporal session_count=2, got %d", tb2.SessionCount)
	}
	if tb2.Ring != techradar.RingAdopted && tb2.Ring != techradar.RingTesting {
		t.Fatalf("expected temporal promoted to testing/adopted, got %q", tb2.Ring)
	}
	if tb2.Movement != "promoted" {
		t.Fatalf("expected temporal movement=promoted, got %q", tb2.Movement)
	}
	kb2, hasKafka := byKey["kafka"]
	if !hasKafka {
		t.Fatalf("expected kafka blip detected from migration")
	}
	if kb2.Ring != techradar.RingMigrating {
		t.Fatalf("expected kafka ring=migrating, got %q", kb2.Ring)
	}
	if kb2.MigratingTo != "Temporal" {
		t.Fatalf("expected kafka migrating_to=Temporal, got %q", kb2.MigratingTo)
	}

	// Render Sonar SVG and verify interactive nodes, rings, and migration arc
	var plotted []techradar.PlottedBlip
	for i, b := range blips2 {
		plotted = append(plotted, techradar.PlottedBlip{
			Index:        i + 1,
			TechKey:      b.TechKey,
			Name:         b.Name,
			Quadrant:     b.Quadrant,
			Ring:         b.Ring,
			PreviousRing: b.PreviousRing,
			Movement:     b.Movement,
			Confidence:   b.Confidence,
			MigratingTo:  b.MigratingTo,
			SessionCount: b.SessionCount,
		})
	}
	svg := techradar.RenderSonarRadarSVG(plotted, "temporal")
	for _, want := range []string{"ADOPTED", "TESTING", "PROTOTYPING", "MIGRATING", "HOLD", `data-blip-key="temporal"`, `data-tr-arc-from="kafka"`} {
		if !strings.Contains(svg, want) {
			t.Fatalf("expected rendered sonar SVG to contain %q", want)
		}
	}
}
