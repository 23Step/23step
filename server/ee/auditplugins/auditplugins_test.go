//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package auditplugins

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
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

type memObjStore struct {
	mu     sync.Mutex
	blobs  map[string][]byte
	thumbs map[string][]byte
}

func newMemObjStore() *memObjStore {
	return &memObjStore{
		blobs:  map[string][]byte{},
		thumbs: map[string][]byte{},
	}
}

func (m *memObjStore) ReadManifest(_ context.Context, _ string) (contract.Manifest, bool) {
	return contract.Manifest{}, false
}

func (m *memObjStore) ReadThumbJPEG(_ context.Context, runID, _ string, seq int) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.thumbs[FrameRefKey(runID, "main", seq)]; ok {
		return b, nil
	}
	return nil, tenant.ErrNotFound
}

func (m *memObjStore) ListAnnotations(_ context.Context, _ string) (map[string][]byte, error) {
	return nil, nil
}

func (m *memObjStore) PutOverflow(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.blobs[key] = cp
	return nil
}

func (m *memObjStore) GetOverflow(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.blobs[key]; ok {
		return b, nil
	}
	return nil, tenant.ErrNotFound
}

func makeSampleJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 240, G: 245, B: 250, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func TestBakeRedactedJPEGDestroysMaskedRegionAndStripsMetadata(t *testing.T) {
	raw := makeSampleJPEG(t, 320, 200)
	boxes := []NormalizedBox{{X: 0.25, Y: 0.25, W: 0.4, H: 0.3, Tag: "PII: user@acme.io"}}
	baked, err := BakeRedactedJPEG(raw, boxes)
	if err != nil {
		t.Fatalf("BakeRedactedJPEG: %v", err)
	}
	if bytes.Equal(raw, baked) {
		t.Fatalf("expected baked image bytes to differ from raw input")
	}
	decoded, err := jpeg.Decode(bytes.NewReader(baked))
	if err != nil {
		t.Fatalf("decode baked jpeg: %v", err)
	}
	r, g, b, _ := decoded.At(144, 80).RGBA()
	if r>>8 > 100 || g>>8 > 100 || b>>8 > 100 {
		t.Fatalf("expected masked pixel to be darkened, got RGB=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}
}

func TestAegisAndAttestGeneratorScoringAndLiveSecretBlock(t *testing.T) {
	ctx := context.Background()
	rawJPG := makeSampleJPEG(t, 240, 160)
	exitZero := 0

	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_sec",
		SessionID:       "sess-delete-feature",
		SessionRevision: 2,
		Title:           "Add Delete For Sessions",
		OwnerEmail:      "dev@23step.com",
		GitRepo:         "23step.com",
		GitBranch:       "main",
		RunCount:        2,
		StepCount:       24,
		ScreenshotCount: 1,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:      "11111111111111111111111111111111",
				Name:       "Implement session delete",
				Model:      "gemini-3.1-pro",
				DurationMS: 45000,
				Outcome:    "completed",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "t1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"web-app/internal/api/sessions_page.go","Target":"// old","Replacement":"mux.HandleFunc(\"POST /app/sessions/delete\", s.deleteSessions)\n_ = r.ParseForm()\n_ = s.store.DeleteTree(ctx, id)\nWHERE org_id = ? AND session_id = ?"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "GH_TOKEN=gho_**** gh auth status", ExitCode: &exitZero},
					{Seq: 2, Command: "go test ./internal/api -run TestDeleteSession", ExitCode: &exitZero},
				},
				Frames: []marketplace.SnapshotFrame{
					{Seq: 1, WindowTitle: "Account pending — user@personal.io", URL: "http://127.0.0.1:8080/app/sessions"},
				},
			},
		},
		Keyframes: []marketplace.SnapshotKeyframe{
			{
				RunID:      "11111111111111111111111111111111",
				Seq:        1,
				Window:     "Account pending — user@personal.io",
				URL:        "http://127.0.0.1:8080/app/sessions",
				JPEGBase64: base64.StdEncoding.EncodeToString(rawJPG),
			},
		},
	}

	aegisGen := NewGenerator(PluginAegis, VertexConfig{})
	aegisRes, err := aegisGen.Generate(ctx, snap)
	if err != nil {
		t.Fatalf("aegis Generate: %v", err)
	}
	if aegisRes.Structured.Verdict != VerdictPassWithAdvisories {
		t.Fatalf("expected %q, got %q (score=%d)", VerdictPassWithAdvisories, aegisRes.Structured.Verdict, aegisRes.Structured.Score)
	}
	if aegisRes.Structured.Score < 80 || aegisRes.Structured.Score >= 94 {
		t.Fatalf("expected Aegis advisory score in 80..93, got %d", aegisRes.Structured.Score)
	}
	if !strings.Contains(aegisRes.Markdown, "OWASP ASVS") || !strings.Contains(aegisRes.Markdown, "ISO/IEC 27001:2022") {
		t.Fatalf("expected OWASP ASVS and ISO 27001 in Aegis markdown: %s", aegisRes.Markdown)
	}

	attestGen := NewGenerator(PluginAttest, VertexConfig{})
	attestRes, err := attestGen.Generate(ctx, snap)
	if err != nil {
		t.Fatalf("attest Generate: %v", err)
	}
	if attestRes.Structured.Verdict != VerdictCompliantWithAdvisories {
		t.Fatalf("expected %q, got %q (score=%d)", VerdictCompliantWithAdvisories, attestRes.Structured.Verdict, attestRes.Structured.Score)
	}
	for _, fw := range []string{"SOC 2 Type II", "GDPR", "ISO/IEC 27001:2022", "OWASP ASVS"} {
		if !strings.Contains(attestRes.Markdown, fw) {
			t.Fatalf("expected %q in Attest markdown", fw)
		}
	}
	if len(attestRes.Structured.VisualEvidence) != 1 || len(attestRes.Structured.VisualEvidence[0].PIIBoxes) == 0 {
		t.Fatalf("expected PII boxes detected on keyframe: %+v", attestRes.Structured.VisualEvidence)
	}

	leakSnap := snap
	leakSnap.Runs = append([]marketplace.SnapshotRun{}, snap.Runs...)
	leakSnap.Runs[0].Prompt = "Deploy using AKIAIOSFODNN7REALKEY"
	blockedRes, err := aegisGen.Generate(ctx, leakSnap)
	if err != nil {
		t.Fatalf("blocked Generate: %v", err)
	}
	if blockedRes.Structured.Verdict != VerdictBlocked || blockedRes.Structured.Score >= 50 {
		t.Fatalf("expected Blocked with score < 50 on live AWS key, got %s (%d)", blockedRes.Structured.Verdict, blockedRes.Structured.Score)
	}
}

func TestWorkerEndToEndPersistenceRedactionAndQuota(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if err := db.EnsureSeed(ctx, "owner@23step.com", nil); err != nil {
		t.Fatalf("seed: %v", err)
	}

	now := time.Now().UTC()
	// Pre-fill 18 of 20 Free AI credits so 1st Attest run (2 credits) hits 20/20 and 2nd is capped.
	if _, _, _, err := db.RecordOrgAICreditUsage(ctx, tenant.SeedOrgID, 18, now); err != nil {
		t.Fatalf("seed credits: %v", err)
	}
	_, err = db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               tenant.SeedOrgID,
		PluginID:            PluginAttest,
		Status:              "active",
		CurrentPeriodEnd:    now.AddDate(0, 1, 0).Format(time.RFC3339),
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 20,
		SubscribedByEmail:   "owner@23step.com",
	})
	if err != nil {
		t.Fatalf("upsert plugin sub: %v", err)
	}

	vertexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"modelVersion":"gemini-4-hydrogen","usageMetadata":{"promptTokenCount":400,"candidatesTokenCount":180},"candidates":[{"content":{"parts":[{"text":"{\"score\":92,\"verdict\":\"Compliant with advisories\",\"verdict_reason\":\"AI verified SOC 2 & GDPR controls\",\"summary\":\"Vertex synthesized compliance summary.\"}"}]}}]}`))
	}))
	defer vertexSrv.Close()

	objs := newMemObjStore()
	var overages int
	gen := NewGenerator(PluginAttest, VertexConfig{Endpoint: vertexSrv.URL, ProjectID: "proj-test", APIKey: "tok"})
	worker := NewWorker(PluginAttest, db, objs, gen, WorkerConfig{
		OnOverage: func(_ context.Context, _ tenant.PluginSubscription, _ string, _ int) {
			overages++
		},
	})

	rawJPG := makeSampleJPEG(t, 200, 140)
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           tenant.SeedOrgID,
		SessionID:       "sess-attest-1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		Title:           "Compliance Test Session",
		OwnerEmail:      "owner@23step.com",
		Visibility:      contract.VisPrivate,
		Discoverability: contract.DiscHidden,
		RunCount:        1,
		StepCount:       10,
		ScreenshotCount: 1,
		Keyframes: []marketplace.SnapshotKeyframe{
			{
				RunID:      "22222222222222222222222222222222",
				Seq:        1,
				URL:        "https://dev.23step.com/app/sessions",
				JPEGBase64: base64.StdEncoding.EncodeToString(rawJPG),
			},
		},
	}
	rawSnap, _ := json.Marshal(snap)

	_, err = worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         tenant.SeedOrgID,
		SessionID:     snap.SessionID,
		TriggerSource: marketplace.TriggerAutoCompleted,
		InlinePayload: rawSnap,
		Published:     true,
	})
	if err != nil {
		t.Fatalf("HandleSession 1: %v", err)
	}

	pOwner := tenant.Principal{OrgID: tenant.SeedOrgID, Email: "owner@23step.com", Session: true}
	doc, err := db.GetAuditDocument(ctx, pOwner, PluginAttest, "sess-attest-1")
	if err != nil {
		t.Fatalf("GetAuditDocument: %v", err)
	}
	if doc.Status != tenant.LastLookStatusReady || doc.Score != 92 || doc.ShareID == "" {
		t.Fatalf("unexpected persisted doc: %+v", doc)
	}

	var redMap map[string]string
	if err := json.Unmarshal([]byte(doc.RedactedFramesJSON), &redMap); err != nil {
		t.Fatalf("unmarshal redacted_frames_json: %v", err)
	}
	redKey := redMap["22222222222222222222222222222222:1"]
	if redKey == "" {
		t.Fatalf("expected baked redacted key in map, got %v", redMap)
	}
	if baked, err := objs.GetOverflow(ctx, redKey); err != nil || len(baked) == 0 || bytes.Equal(baked, rawJPG) {
		t.Fatalf("expected baked redacted JPEG stored in object storage")
	}

	snap2 := snap
	snap2.SessionID = "sess-attest-2"
	rawSnap2, _ := json.Marshal(snap2)
	_, _ = worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         tenant.SeedOrgID,
		SessionID:     "sess-attest-2",
		TriggerSource: marketplace.TriggerAutoCompleted,
		InlinePayload: rawSnap2,
		Published:     true,
	})
	if _, err := db.GetAuditDocument(ctx, pOwner, PluginAttest, "sess-attest-2"); err == nil {
		t.Fatalf("expected auto session #2 skipped once monthly quota is exhausted")
	}

	resBlocked, _ := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         tenant.SeedOrgID,
		SessionID:     "sess-attest-2",
		TriggerSource: marketplace.TriggerOnDemand,
		InlinePayload: rawSnap2,
		Published:     true,
	})
	if resBlocked.Processed || overages != 0 {
		t.Fatalf("expected hard monthly cap (processed=false, overages=0), got processed=%v overages=%d", resBlocked.Processed, overages)
	}
}
