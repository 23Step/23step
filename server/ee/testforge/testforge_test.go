//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package testforge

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

func sampleBugfixSessionSnapshot() marketplace.SessionSnapshotV1 {
	exit1 := 1
	exit0 := 0
	durFail := 1450
	durCurl := 320
	durPass := 2180

	return marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_testforge_unit",
		SessionID:       "sess-bugfix-filter",
		SessionRevision: 1,
		Title:           "Fix nil slice panic in ParseSessionFilter and verify /app/sessions UI",
		OwnerEmail:      "qa@23step.com",
		Visibility:      "org",
		Discoverability: "org",
		Harness:         "claude-code",
		Model:           "gemini-4-hydrogen",
		GitRepo:         "23Step.com",
		GitBranch:       "fix/session-filter-panic",
		Workspace:       "/Users/qa/23Step.com",
		RunCount:        2,
		StepCount:       18,
		ScreenshotCount: 1,
		ErrorCount:      1,
		DurationMS:      195000,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:      "run_tf_1",
				ShareID:    "sh_tf_1",
				Name:       "Reproduce filter panic and patch ParseSessionFilter",
				DurationMS: 120000,
				Prompt:     "Fix the panic when filtering /app/sessions with an empty tag query and verify in the browser",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "tr_1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"/Users/qa/23Step.com/web-app/internal/api/filter_parser.go","Target":"func ParseSessionFilter(raw string) Filter","Replacement":"func ParseSessionFilter(raw string) Filter {\n\tif strings.TrimSpace(raw) == \"\" {\n\t\treturn Filter{}\n\t}"}`,
					},
					{
						ID:         "tr_2",
						Kind:       "tool_result",
						ToolName:   "edit_file",
						Status:     "ok",
						Result:     "Updated filter_parser.go",
						DurationMS: 240,
					},
					{
						ID:       "tr_3",
						Kind:     "tool_call",
						ToolName: "run_command",
						Args:     `{"CommandLine":"go test ./internal/api/... -run TestParseSessionFilter"}`,
					},
					{
						ID:         "tr_4",
						Kind:       "tool_result",
						ToolName:   "run_command",
						Status:     "error",
						Result:     "--- FAIL: TestParseSessionFilter (0.01s)\npanic: runtime error: index out of range [0] with length 0 (exited with code 1)",
						DurationMS: 1450,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{
						Seq:        1,
						Command:    "go test ./internal/api/... -run TestParseSessionFilter",
						ExitCode:   &exit1,
						DurationMS: &durFail,
						Note:       "panic: index out of range [0] on whitespace-only query",
					},
					{
						Seq:        2,
						Command:    "curl -s http://127.0.0.1:8080/app/sessions?q=billing",
						ExitCode:   &exit0,
						DurationMS: &durCurl,
					},
				},
				Frames: []marketplace.SnapshotFrame{
					{
						Seq:         1,
						Trigger:     "click",
						App:         "Google Chrome",
						WindowTitle: "Sessions · 23step",
						URL:         "http://127.0.0.1:8080/app/sessions?q=billing",
						Description: "Sessions list filtered by billing query with 4 cards visible",
					},
				},
			},
			{
				RunID:      "run_tf_2",
				ShareID:    "sh_tf_2",
				Name:       "Guard whitespace token split and re-run Go tests",
				DurationMS: 75000,
				Prompt:     "Handle whitespace-only tokens in ParseSessionFilter and verify tests pass",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "tr_5",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"/Users/qa/23Step.com/web-app/internal/api/filter_parser.go","Target":"parts[0]","Replacement":"if len(parts) == 0 { return Filter{} }"}`,
					},
					{
						ID:         "tr_6",
						Kind:       "tool_result",
						ToolName:   "edit_file",
						Status:     "ok",
						Result:     "Updated filter_parser.go",
						DurationMS: 190,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{
						Seq:        1,
						Command:    "go test ./internal/api/... -run TestParseSessionFilter",
						ExitCode:   &exit0,
						DurationMS: &durPass,
					},
				},
			},
		},
		Keyframes: []marketplace.SnapshotKeyframe{
			{
				RunID:     "run_tf_1",
				ShareID:   "sh_tf_1",
				Seq:       1,
				Caption:   "Filtered Sessions feed showing 4 results",
				App:       "Google Chrome",
				Window:    "Sessions · 23step",
				URL:       "http://127.0.0.1:8080/app/sessions?q=billing",
				ThumbPath: "/s/sh_tf_1/thumb/1",
				FullPath:  "/s/sh_tf_1/frames/1",
			},
		},
	}
}

func TestGeneratorSynthesizesPlaywrightCypressAndGoRegressionSuite(t *testing.T) {
	snap := sampleBugfixSessionSnapshot()
	gen := NewGenerator(VertexConfig{})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	tf := res.Structured
	if tf.Score <= 0 || tf.Score > 100 {
		t.Fatalf("expected valid coverage readiness score in 1..100, got %d", tf.Score)
	}
	if tf.UnitLanguage != "go" {
		t.Fatalf("expected detected unit language 'go', got %q", tf.UnitLanguage)
	}
	if !strings.Contains(res.PlaywrightSpec, "@playwright/test") || !strings.Contains(res.PlaywrightSpec, "/app/sessions") {
		t.Fatalf("expected Playwright spec targeting /app/sessions, got:\n%s", res.PlaywrightSpec)
	}
	if !strings.Contains(res.CypressSpec, "cy.visit(") || !strings.Contains(res.CypressSpec, "/app/sessions") {
		t.Fatalf("expected Cypress spec targeting /app/sessions, got:\n%s", res.CypressSpec)
	}
	if !strings.Contains(res.UnitTestCode, "func Test") || !strings.Contains(res.UnitTestCode, "testing.T") {
		t.Fatalf("expected runnable Go unit/regression test code, got:\n%s", res.UnitTestCode)
	}
	if len(tf.E2ESpecs) == 0 {
		t.Fatalf("expected at least 1 E2E spec case")
	}
	if len(tf.UnitTests) < 2 {
		t.Fatalf("expected unit + regression test cases, got %d", len(tf.UnitTests))
	}
	if len(tf.Regressions) == 0 {
		t.Fatalf("expected mid-session failure to produce regression entry")
	}
	if len(tf.VisualFlows) != 1 || !strings.Contains(tf.VisualFlows[0].URL, "/app/sessions") {
		t.Fatalf("expected 1 visual flow item grounded in keyframe, got %+v", tf.VisualFlows)
	}
	if len(tf.Pillars) != 4 {
		t.Fatalf("expected 4 readiness pillars, got %d", len(tf.Pillars))
	}
	if len(tf.Simulator) < 3 {
		t.Fatalf("expected interactive coverage simulator layers, got %d", len(tf.Simulator))
	}
	svg := RenderDiagramSVG(tf.Diagram)
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "SYNTHESIS ENGINE") {
		t.Fatalf("expected inline SVG diagram, got %q", svg)
	}
	if !strings.Contains(res.Markdown, "## 2. Runnable Playwright E2E Spec") || !strings.Contains(res.Markdown, "## 3. Runnable Cypress E2E Spec") {
		t.Fatalf("expected 8-section Markdown export with Playwright and Cypress sections, got:\n%s", res.Markdown)
	}

	// Verify Vertex AI Gemini enrichment merges cleanly while keeping scores/metrics grounded.
	mockVertex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates": [{
				"content": {
					"parts": [{
						"text": "{\"verdict_reason\":\"Gemini verified regression lock on ParseSessionFilter\",\"tldr\":\"Refined TestForge summary\"}"
					}]
				}
			}],
			"usageMetadata": {"promptTokenCount": 410, "candidatesTokenCount": 185}
		}`))
	}))
	defer mockVertex.Close()

	vGen := NewGenerator(VertexConfig{Endpoint: mockVertex.URL, APIKey: "test-key"})
	vRes, err := vGen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Vertex Generate: %v", err)
	}
	if vRes.Structured.Score != tf.Score || vRes.Structured.VerdictReason != "Gemini verified regression lock on ParseSessionFilter" || vRes.InputTokens != 410 || vRes.OutputTokens != 185 {
		t.Fatalf("unexpected Vertex merged result: %+v", vRes)
	}
}

func TestTestForgeWorkerLifecycleAndQuotaSwitch(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "testforge.db"))
	if err != nil {
		t.Fatalf("tenant.Open: %v", err)
	}
	defer db.Close()

	if err := db.EnsureSeed(ctx, "owner@23step.com", nil); err != nil {
		t.Fatalf("EnsureSeed: %v", err)
	}
	pOwner, err := db.PrincipalForEmail(ctx, "owner@23step.com")
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}

	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	// Pre-fill 18 of 20 Free AI credits so 1st TestForge run (2 credits) hits 20/20 and 2nd is capped.
	if _, _, _, err := db.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 18, now); err != nil {
		t.Fatalf("RecordOrgAICreditUsage: %v", err)
	}
	_, err = db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginTestForge,
		Status:              "active",
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 20,
	})
	if err != nil {
		t.Fatalf("UpsertPluginSubscription: %v", err)
	}

	overageCount := 0
	var notified []string
	worker := NewWorker(db, nil, NewGenerator(VertexConfig{}), WorkerConfig{
		Now: func() time.Time { return now },
		OnOverage: func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int) {
			overageCount++
		},
		OnNotify: func(orgID, kind, sessionID string) {
			notified = append(notified, kind)
		},
	})

	snap := sampleBugfixSessionSnapshot()
	snap.OrgID = pOwner.OrgID
	snap.OwnerEmail = pOwner.Email
	raw, _ := json.Marshal(snap)

	out1, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           pOwner.OrgID,
		SessionID:       snap.SessionID,
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   raw,
		Published:       true,
	})
	if err != nil {
		t.Fatalf("HandleSession #1: %v", err)
	}
	if !out1.Processed || out1.Overage {
		t.Fatalf("expected first suite to process within included quota, got %+v", out1)
	}

	doc, err := db.GetTestForgeDocument(ctx, pOwner, snap.SessionID)
	if err != nil {
		t.Fatalf("GetTestForgeDocument: %v", err)
	}
	if doc.Status != tenant.TestForgeStatusReady || doc.Score <= 0 || doc.E2ECount == 0 || doc.UnitCount == 0 || doc.ShareID == "" {
		t.Fatalf("unexpected persisted TestForgeDocument: %+v", doc)
	}
	if len(notified) < 2 {
		t.Fatalf("expected processing + ready live notifications, got %v", notified)
	}

	// Duplicate revision on auto trigger must be skipped.
	dupOut, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           pOwner.OrgID,
		SessionID:       snap.SessionID,
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   raw,
		Published:       true,
	})
	if err != nil || dupOut.Processed {
		t.Fatalf("expected duplicate auto revision to be deduplicated, got %+v (err=%v)", dupOut, err)
	}

	// Quota (1/1) is now exhausted: Smart Auto switches to On-Demand automatically.
	snap2 := snap
	snap2.SessionID = "sess-second-suite"
	raw2, _ := json.Marshal(snap2)
	skipOut, _ := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         pOwner.OrgID,
		SessionID:     snap2.SessionID,
		TriggerSource: marketplace.TriggerAutoCompleted,
		InlinePayload: raw2,
		Published:     true,
	})
	if skipOut.Processed {
		t.Fatalf("expected auto session after quota exhaustion to be skipped")
	}

	// Explicit on-demand request also respects the flat monthly cap with zero metered overages.
	ovOut, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         pOwner.OrgID,
		SessionID:     snap2.SessionID,
		TriggerSource: marketplace.TriggerOnDemand,
		InlinePayload: raw2,
		Published:     true,
	})
	if err != nil {
		t.Fatalf("HandleSession on_demand: %v", err)
	}
	if ovOut.Processed || ovOut.Overage || overageCount != 0 {
		t.Fatalf("expected on_demand suite to pause at cap with 0 overage, got out=%+v overageCount=%d", ovOut, overageCount)
	}
}
