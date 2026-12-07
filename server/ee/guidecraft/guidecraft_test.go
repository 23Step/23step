//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package guidecraft

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	thumb []byte
}

func (m *memObjectStore) ReadManifest(context.Context, string) (contract.Manifest, bool) {
	return contract.Manifest{}, false
}
func (m *memObjectStore) ReadThumbJPEG(context.Context, string, string, int) ([]byte, error) {
	return m.thumb, nil
}
func (m *memObjectStore) ListAnnotations(context.Context, string) (map[string][]byte, error) {
	return nil, nil
}
func (m *memObjectStore) PutOverflow(_ context.Context, key string, data []byte) error {
	if m.blobs == nil {
		m.blobs = map[string][]byte{}
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	m.blobs[key] = cp
	return nil
}
func (m *memObjectStore) GetOverflow(_ context.Context, key string) ([]byte, error) {
	b, ok := m.blobs[key]
	if !ok {
		return nil, fmt.Errorf("missing %s", key)
	}
	return b, nil
}

func sampleJPEGBase64(t *testing.T) ([]byte, string) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 320, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 18, G: 28, B: 48, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestCleanProductURLAndDeterministicSynthesis(t *testing.T) {
	if got := CleanProductURL("http://127.0.0.1:54321/app/marketplace/guidecraft?view=team"); got != "/app/marketplace/guidecraft?view=team" {
		t.Fatalf("CleanProductURL localhost got %q", got)
	}
	if got := CleanProductURL("https://app.23step.com/app/settings"); got != "https://app.23step.com/app/settings" {
		t.Fatalf("CleanProductURL prod got %q", got)
	}

	_, b64 := sampleJPEGBase64(t)
	exitZero := 0
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess-gc-det",
		SessionRevision: 1,
		Title:           "feat: Squad plugin enablement controls",
		OwnerEmail:      "owner@23step.com",
		GitRepo:         "23Step.com",
		GitBranch:       "feat/squad-controls",
		RunCount:        1,
		StepCount:       5,
		ScreenshotCount: 2,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:   "run1111111111111",
				Name:    "Verify squad toggles",
				ScreenW: 1280,
				ScreenH: 800,
				Prompt:  "Open plugin settings, toggle Squad enablement, and verify saved state",
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/api -run TestGuideCraft", ExitCode: &exitZero},
				},
			},
		},
		Keyframes: []marketplace.SnapshotKeyframe{
			{
				RunID:      "run1111111111111",
				Seq:        1,
				Trigger:    "click",
				X:          640,
				Y:          240,
				ScreenW:    1280,
				ScreenH:    800,
				Caption:    "Open Plugin Settings tab",
				App:        "Chrome",
				URL:        "http://localhost:8080/app/marketplace/guidecraft/settings",
				ThumbPath:  "/runs/run1111111111111/thumb/1",
				FullPath:   "/runs/run1111111111111/frames/1",
				JPEGBase64: b64,
			},
			{
				RunID:      "run1111111111111",
				Seq:        2,
				Trigger:    "click",
				X:          960,
				Y:          400,
				ScreenW:    1280,
				ScreenH:    800,
				Caption:    "Enable Squad switch for Core Platform",
				App:        "Chrome",
				URL:        "http://localhost:8080/app/marketplace/guidecraft/settings",
				ThumbPath:  "/runs/run1111111111111/thumb/2",
				FullPath:   "/runs/run1111111111111/frames/2",
				JPEGBase64: b64,
			},
		},
	}

	gen := NewGenerator(VertexConfig{})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Structured.Verdict != VerdictPublishReady {
		t.Fatalf("expected Publish Ready verdict, got %q", res.Structured.Verdict)
	}
	if len(res.Structured.Steps) != 2 {
		t.Fatalf("expected 2 steps, got %d", len(res.Structured.Steps))
	}
	if res.Structured.Steps[0].PageURL != "/app/marketplace/guidecraft/settings" {
		t.Fatalf("expected cleaned PageURL, got %q", res.Structured.Steps[0].PageURL)
	}
	if res.Structured.Steps[0].HotspotX != 0.5 || res.Structured.Steps[0].HotspotY != 0.3 {
		t.Fatalf("expected normalized click hotspot (0.5, 0.3), got (%.3f, %.3f)", res.Structured.Steps[0].HotspotX, res.Structured.Steps[0].HotspotY)
	}
	if !strings.Contains(res.Markdown, "## Step-by-Step Guide") || !strings.Contains(res.EmbedHTML, "data-guidecraft-embed") {
		t.Fatalf("expected Markdown and standalone Embed HTML exports")
	}
	svg := RenderFlowSVG(res.Structured.Flow)
	if !strings.Contains(svg, `class="guidecraft-diagram-svg"`) || !strings.Contains(svg, `data-guide-node="1"`) {
		t.Fatalf("expected interactive flow SVG, got %s", svg)
	}
}

func TestWorkerVertexOverlayRedactionAndMetering(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnsureSeed(ctx, "owner@23step.com", []string{"teammate@23step.com"}); err != nil {
		t.Fatal(err)
	}

	// Pre-fill 19 of 20 Free AI credits so 1st GuideCraft run (1 credit) hits 20/20 and 2nd is capped.
	if _, _, _, err := db.RecordOrgAICreditUsage(ctx, tenant.SeedOrgID, 19, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	_, err = db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               tenant.SeedOrgID,
		PluginID:            tenant.PluginGuideCraft,
		Status:              "active",
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 20,
	})
	if err != nil {
		t.Fatal(err)
	}

	vertexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		overlay := map[string]any{
			"guide_title":     "How to Manage Squad Plugin Access",
			"summary":         "Walkthrough for enabling Session Marketplace plugins per squad.",
			"readiness_score": 96,
			"verdict":         VerdictPublishReady,
			"steps": []map[string]any{
				{
					"step_number":          1,
					"title":                "Open Plugin Settings",
					"action_type":          "click",
					"customer_instruction": "Click **Settings** in the Session Marketplace subbar.",
					"internal_note":        "Loads /app/marketplace/guidecraft/settings under org RBAC.",
					"expected_result":      "The Trigger Mode and Team/Squad cards appear.",
					"callout_label":        "Click Settings",
					"hotspot_x":            0.72,
					"hotspot_y":            0.18,
				},
			},
		}
		raw, _ := json.Marshal(overlay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":620,"candidatesTokenCount":240},"modelVersion":"gemini-4-hydrogen"}`, string(raw))
	}))
	defer vertexSrv.Close()

	rawJPEG, b64 := sampleJPEGBase64(t)
	objs := &memObjectStore{thumb: rawJPEG}
	var notified []string
	var overages int

	gen := NewGenerator(VertexConfig{Endpoint: vertexSrv.URL, ProjectID: "proj-gc", APIKey: "tok"})
	worker := NewWorker(db, objs, gen, WorkerConfig{
		OnNotify: func(_, kind, _ string) {
			notified = append(notified, kind)
		},
		OnOverage: func(context.Context, tenant.PluginSubscription, string, int) {
			overages++
		},
	})

	makeEnv := func(sid string) marketplace.SessionEnvelope {
		snap := marketplace.SessionSnapshotV1{
			SchemaVersion:   1,
			OrgID:           tenant.SeedOrgID,
			SessionID:       sid,
			SessionRevision: 1,
			TriggerSource:   marketplace.TriggerAutoCompleted,
			Title:           "Configure squad settings",
			OwnerEmail:      "owner@23step.com",
			Visibility:      "private",
			Discoverability: "hidden",
			RunCount:        1,
			StepCount:       4,
			ScreenshotCount: 1,
			Keyframes: []marketplace.SnapshotKeyframe{
				{
					RunID:      "run2222222222222",
					Seq:        1,
					Trigger:    "click",
					X:          500,
					Y:          120,
					ScreenW:    1280,
					ScreenH:    800,
					Caption:    "Settings view for owner@23step.com",
					App:        "Chrome",
					URL:        "http://127.0.0.1:8080/app/marketplace/guidecraft/settings",
					ThumbPath:  "/runs/run2222222222222/thumb/1",
					FullPath:   "/runs/run2222222222222/frames/1",
					JPEGBase64: b64,
				},
			},
		}
		env, err := marketplace.StoreSnapshotEnvelope(ctx, snap, objs, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		return env
	}

	res1, err := worker.HandleSession(ctx, makeEnv("sess-gc-1"))
	if err != nil || !res1.Processed || res1.Overage {
		t.Fatalf("first session expected included quota (no overage): res=%+v err=%v", res1, err)
	}

	pOwner, _ := db.PrincipalForEmail(ctx, "owner@23step.com")
	doc, err := db.GetGuideCraftDocument(ctx, pOwner, "sess-gc-1")
	if err != nil {
		t.Fatalf("GetGuideCraftDocument: %v", err)
	}
	if doc.Title != "How to Manage Squad Plugin Access" || doc.ReadinessScore != 96 || doc.GuideStepCount != 1 {
		t.Fatalf("unexpected persisted doc: %+v", doc)
	}
	if !strings.Contains(doc.RedactedFramesJSON, "redacted_run2222222222222") {
		t.Fatalf("expected baked redacted JPEG stored in RedactedFramesJSON, got %s", doc.RedactedFramesJSON)
	}

	// Second session via on_demand exceeds IncludedMonthlyDocs=1 -> reports overage!
	env2 := makeEnv("sess-gc-2")
	env2.TriggerSource = marketplace.TriggerOnDemand
	res2, err := worker.HandleSession(ctx, env2)
	if err != nil || res2.Processed || overages != 0 {
		t.Fatalf("expected hard monthly cap (processed=false, overages=0): res=%+v overages=%d err=%v", res2, overages, err)
	}
	if len(notified) < 1 {
		t.Fatalf("expected live notifications, got %v", notified)
	}
}
