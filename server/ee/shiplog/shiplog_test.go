//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package shiplog

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

type memObjectStore struct {
	blobs map[string][]byte
}

func newMemObjectStore() *memObjectStore {
	return &memObjectStore{blobs: map[string][]byte{}}
}

func (m *memObjectStore) ReadManifest(context.Context, string) (contract.Manifest, bool) {
	return contract.Manifest{}, false
}
func (m *memObjectStore) ReadThumbJPEG(_ context.Context, runID, _ string, _ int) ([]byte, error) {
	return m.blobs["thumb:"+runID], nil
}
func (m *memObjectStore) ListAnnotations(context.Context, string) (map[string][]byte, error) {
	return nil, nil
}
func (m *memObjectStore) PutOverflow(_ context.Context, key string, data []byte) error {
	m.blobs[key] = append([]byte(nil), data...)
	return nil
}
func (m *memObjectStore) GetOverflow(_ context.Context, key string) ([]byte, error) {
	return m.blobs[key], nil
}

func makeSampleJPEG(t *testing.T) (raw []byte, b64 string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			img.Set(x, y, color.RGBA{R: 28, G: 52, B: 88, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes(), base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestGeneratorScrubsCustomerCopyAndExtractsUpgradeSignals(t *testing.T) {
	_, b64 := makeSampleJPEG(t)
	exitZero := 0
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_23step",
		SessionID:       "sess_release_1",
		SessionRevision: 1,
		Title:           "Ship interactive Release Window filters v1.4.0 in web-app/internal/api/shiplog_http.go",
		OwnerEmail:      "dev@23step.com",
		GitRepo:         "https://github.com/23Step/23Step.com.git",
		GitBranch:       "main",
		RunCount:        1,
		StepCount:       6,
		ScreenshotCount: 1,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:  "run_rel_001",
				Name:   "Add release window rollup",
				Prompt: "Add interactive release window rollup and customer changelog export",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "t1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"/workspace/web-app/internal/api/shiplog_http.go","Replacement":"mux.HandleFunc(\"GET /app/marketplace/shiplog/rollup.md\", s.shiplogRollupMD)\nv := os.Getenv(\"STRIPE_PRICE_PLUGIN_SHIPLOG\")\nCREATE TABLE IF NOT EXISTS plugin_shiplog_documents"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/shiplog/...", ExitCode: &exitZero},
					{Seq: 2, Command: "git push origin main", ExitCode: &exitZero},
				},
			},
		},
		Keyframes: []marketplace.SnapshotKeyframe{
			{
				RunID:      "run_rel_001",
				Seq:        1,
				Caption:    "ShipLog dashboard viewed by dev@23step.com in web-app/internal/api/shiplog_http.go",
				App:        "Chrome",
				URL:        "https://app.23step.com/app/marketplace/shiplog",
				ThumbPath:  "/runs/run_rel_001/thumb/1",
				FullPath:   "/runs/run_rel_001/frames/1",
				JPEGBase64: b64,
			},
		},
	}

	// Mock Vertex AI returning an uncleaned file path inside Customer Changelog to verify ScrubCustomerCopy enforces External Safety!
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"modelVersion": "gemini-4-hydrogen-001",
			"usageMetadata": {"promptTokenCount": 420, "candidatesTokenCount": 210},
			"candidates": [{
				"content": {
					"parts": [{
						"text": "{\"release_headline\":\"Synchronized Release Window Changelogs\",\"version_tag\":\"v1.4.0\",\"change_kind\":\"feature\",\"summary\":\"Group completed sessions into multi-audience release packets.\",\"customer\":{\"headline\":\"Synchronized Release Window Changelogs\",\"value_summary\":\"Updated web-app/internal/api/shiplog_http.go exited with code 0 using 420 tokens so teams can publish changelogs faster.\",\"whats_new\":[{\"badge\":\"New\",\"title\":\"One-Click Release Windows\",\"detail\":\"Compile customer updates across repositories without manual copy-pasting.\"}]}}"
					}]
				}
			}]
		}`))
	}))
	defer srv.Close()

	gen := NewGenerator(VertexConfig{
		ProjectID: "proj-test",
		Endpoint:  srv.URL,
		APIKey:    "test-bearer",
	})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !res.Structured.ShippedViaPushOrPR {
		t.Fatalf("expected ShippedViaPushOrPR=true from git push command")
	}
	if res.Structured.VersionTag != "v1.4.0" {
		t.Fatalf("expected version tag v1.4.0, got %q", res.Structured.VersionTag)
	}
	if strings.Contains(res.CustomerMarkdown, "shiplog_http.go") || strings.Contains(res.CustomerMarkdown, "exited with code") || strings.Contains(res.CustomerMarkdown, "420 tokens") {
		t.Fatalf("customer markdown leaked internal file paths or telemetry: %s", res.CustomerMarkdown)
	}
	if !strings.Contains(res.EngineeringMarkdown, "STRIPE_PRICE_PLUGIN_SHIPLOG") || !strings.Contains(res.EngineeringMarkdown, "GET /app/marketplace/shiplog/rollup.md") || !strings.Contains(res.EngineeringMarkdown, "CREATE TABLE IF NOT EXISTS plugin_shiplog_documents") {
		t.Fatalf("engineering markdown missing extracted upgrade notes:\n%s", res.EngineeringMarkdown)
	}
	if svg := RenderDiagramSVG(res.Structured.Diagram); !strings.Contains(svg, "<svg") || !strings.Contains(svg, "Customer Changelog") {
		t.Fatalf("unexpected SVG diagram: %s", svg)
	}
}

func TestWorkerBakesRedactedFramesAndCompilesReleaseWindow(t *testing.T) {
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@23step.com", nil); err != nil {
		t.Fatalf("seed: %v", err)
	}
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	_, err = db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               tenant.SeedOrgID,
		PluginID:            tenant.PluginShipLog,
		Status:              "active",
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 5,
		CurrentPeriodEnd:    now.AddDate(0, 1, 0).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("subscribe shiplog: %v", err)
	}

	objs := newMemObjectStore()
	_, b64 := makeSampleJPEG(t)
	var overageCount int
	worker := NewWorker(db, objs, NewGenerator(VertexConfig{}), WorkerConfig{
		Now: func() time.Time { return now },
		OnOverage: func(_ context.Context, _ tenant.PluginSubscription, _ string, _ int) {
			overageCount++
		},
	})

	exitZero := 0
	for i, sid := range []string{"sess_ship_a", "sess_ship_b"} {
		snap := marketplace.SessionSnapshotV1{
			SchemaVersion:   1,
			OrgID:           tenant.SeedOrgID,
			SessionID:       sid,
			SessionRevision: 1,
			TriggerSource:   marketplace.TriggerOnDemand,
			Title:           []string{"Launch Customer Portal Filters", "Fix Billing Invoice CSV Export"}[i],
			OwnerEmail:      "owner@23step.com",
			Visibility:      contract.VisOrg,
			Discoverability: contract.DiscOrg,
			GitRepo:         "23Step/23Step.com",
			GitBranch:       "main",
			RunCount:        1,
			StepCount:       5,
			ScreenshotCount: 1,
			Runs: []marketplace.SnapshotRun{
				{
					RunID:    "run0000" + string(rune('1'+i)),
					Prompt:   "Ship release",
					Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: "git push origin main", ExitCode: &exitZero}},
				},
			},
			Keyframes: []marketplace.SnapshotKeyframe{
				{
					RunID:      "run0000" + string(rune('1'+i)),
					Seq:        1,
					Caption:    "Portal UI owner@23step.com",
					URL:        "https://app.23step.com/app/portal",
					ThumbPath:  "/runs/r/thumb/1",
					FullPath:   "/runs/r/frames/1",
					JPEGBase64: b64,
				},
			},
		}
		rawSnap, _ := json.Marshal(snap)
		res, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
			OrgID:           tenant.SeedOrgID,
			SessionID:       sid,
			SessionRevision: 1,
			TriggerSource:   marketplace.TriggerOnDemand,
			InlinePayload:   rawSnap,
			Published:       true,
		})
		if err != nil || !res.Processed {
			t.Fatalf("HandleSession(%s): res=%+v err=%v", sid, res, err)
		}
	}

	if overageCount != 0 {
		t.Fatalf("expected 0 overage callbacks under flat-tier billing, got %d", overageCount)
	}

	p := tenant.Principal{OrgID: tenant.SeedOrgID, Email: "owner@23step.com", Session: true, Scopes: map[string]bool{tenant.ScopeRead: true}}
	docs, err := db.ListShipLogDocuments(ctx, p, tenant.ShipLogFilter{View: "all", RepoKey: "23Step/23Step.com", PushOnly: true})
	if err != nil || len(docs) != 2 {
		t.Fatalf("ListShipLogDocuments: count=%d err=%v", len(docs), err)
	}
	if docs[0].RedactedFramesJSON == "{}" || len(objs.blobs) == 0 {
		t.Fatalf("expected baked share-safe visual launch frames in object storage, got %s", docs[0].RedactedFramesJSON)
	}

	rollup := CompileReleaseWindow(docs, RollupOptions{
		WindowLabel: "Past 7 days",
		RepoFilter:  "23Step/23Step.com",
		Branch:      "main",
		PushOnly:    true,
	})
	if rollup.TotalEntries != 2 || rollup.FeatureCount != 1 || rollup.FixCount != 1 {
		t.Fatalf("unexpected rollup counts: %+v", rollup)
	}
	if !strings.Contains(rollup.CustomerMarkdown, "Launch Customer Portal Filters") || !strings.Contains(rollup.CustomerMarkdown, "Fix Billing Invoice CSV Export") {
		t.Fatalf("unexpected rollup customer markdown:\n%s", rollup.CustomerMarkdown)
	}
}
