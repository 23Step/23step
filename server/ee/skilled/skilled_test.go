//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package skilled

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

func intPtr(v int) *int { return &v }

func TestSanitizeSkillNameAndScrubbing(t *testing.T) {
	if got := SanitizeSkillName("feat: Deploy Stripe Webhooks (v2)!"); got != "deploy-stripe-webhooks-v2" {
		t.Fatalf("SanitizeSkillName = %q", got)
	}
	if got := SanitizeSkillName("   "); got != "reusable-workflow" {
		t.Fatalf("empty fallback = %q", got)
	}
	scrubbed := ScrubSkillText("Inspect /Users/alice/projects/app and key sk-proj1234567890abcdef1234567890")
	if strings.Contains(scrubbed, "/Users/alice") {
		t.Fatalf("expected personal home path stripped, got %q", scrubbed)
	}
	if strings.Contains(scrubbed, "sk-proj1234567890abcdef1234567890") {
		t.Fatalf("expected secret token scrubbed, got %q", scrubbed)
	}
}

func TestMultiSessionDistillationAndHarnessGuides(t *testing.T) {
	snaps := []marketplace.SessionSnapshotV1{
		{
			OrgID:      "org_1",
			SessionID:  "sess_a",
			Title:      "feat: Add Postgres RLS migrations",
			GitRepo:    "acme/backend",
			GitBranch:  "feat/rls-v50",
			Harness:    "cursor",
			Model:      "gemini-3-pro",
			RunCount:   2,
			StepCount:  12,
			Workspace:  "/Users/alice/code/backend",
			OwnerEmail: "alice@acme.test",
			Runs: []marketplace.SnapshotRun{
				{
					RunID:   "run_1",
					Prompt:  "Add a new Postgres RLS migration for plugin_skilled_documents",
					Harness: "cursor",
					Traces: []marketplace.SnapshotTrace{
						{ToolName: "edit_file", Args: `{"path":"/Users/alice/code/backend/internal/tenant/schema.go"}`, Status: "ok"},
						{ToolName: "edit_file", Args: `{"path":"/Users/alice/code/backend/internal/tenant/db.go"}`, Status: "ok"},
					},
					Commands: []marketplace.SnapshotCommand{
						{Seq: 1, Command: "go test ./internal/tenant/...", ExitCode: intPtr(1), Note: "missing migrator_all policy"},
						{Seq: 2, Command: "go test ./internal/tenant/...", ExitCode: intPtr(0)},
					},
				},
				{
					RunID:  "run_2",
					Prompt: "Always bump SchemaVersion and add migrator_all policy in applyV50",
				},
			},
		},
		{
			OrgID:      "org_1",
			SessionID:  "sess_b",
			Title:      "Add unit tests for RLS policy enforcement",
			GitRepo:    "acme/backend",
			GitBranch:  "feat/rls-tests",
			Harness:    "claude-code",
			Model:      "claude-sonnet-4",
			RunCount:   1,
			StepCount:  7,
			Workspace:  "/Users/bob/code/backend",
			OwnerEmail: "bob@acme.test",
			Runs: []marketplace.SnapshotRun{
				{
					RunID:   "run_3",
					Prompt:  "Verify forced RLS policies on plugin_skilled_documents with unit tests",
					Harness: "claude-code",
					Traces: []marketplace.SnapshotTrace{
						{ToolName: "write_file", Args: `{"path":"/Users/bob/code/backend/internal/tenant/skilled_test.go"}`, Status: "ok"},
					},
					Commands: []marketplace.SnapshotCommand{
						{Seq: 1, Command: "go test -race ./internal/tenant/...", ExitCode: intPtr(0)},
					},
				},
			},
		},
	}

	gen := NewGenerator(VertexConfig{})
	res, err := gen.Generate(context.Background(), snaps, GenerateOptions{
		CustomFocus: "Postgres RLS Migration Workflow",
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if res.Structured.SkillName != "postgres-rls-migration-workflow" {
		t.Fatalf("unexpected skill_name: %q", res.Structured.SkillName)
	}
	if len(res.Structured.SourceSessions) != 2 {
		t.Fatalf("expected 2 source sessions, got %d", len(res.Structured.SourceSessions))
	}
	if res.Structured.QualityScore < 85 {
		t.Fatalf("expected high hygiene score >= 85, got %d (%+v)", res.Structured.QualityScore, res.Structured.HygieneChecks)
	}
	if !strings.HasPrefix(res.Markdown, "---\nname: postgres-rls-migration-workflow\ndescription: ") {
		t.Fatalf("expected valid YAML frontmatter, got:\n%s", res.Markdown)
	}
	if strings.Contains(res.Markdown, "/Users/alice") || strings.Contains(res.Markdown, "/Users/bob") {
		t.Fatalf("markdown leaked personal home paths:\n%s", res.Markdown)
	}
	if !strings.Contains(res.Markdown, "Always bump SchemaVersion") {
		t.Fatalf("expected turn-2 user correction elevated to guardrails:\n%s", res.Markdown)
	}
	if !strings.Contains(res.Markdown, "missing migrator_all policy") {
		t.Fatalf("expected failed command distilled into troubleshooting:\n%s", res.Markdown)
	}
	if !strings.Contains(res.Markdown, "go test -race ./internal/tenant/...") {
		t.Fatalf("expected second session's passing verification command included:\n%s", res.Markdown)
	}

	guides := HarnessInstallGuides(res.Structured.SkillName, res.Structured.DetectedHarness, "https://app.23step.com/k/abc123.md")
	if len(guides) < 7 {
		t.Fatalf("expected install guides for all harnesses, got %d", len(guides))
	}
	wantHarnesses := map[string]bool{
		"claude-code":      false,
		"cursor":           false,
		"antigravity":      false,
		"codex":            false,
		"gemini-cli":       false,
		"cline":            false,
		"windsurf-copilot": false,
		"shared-repo":      false,
	}
	detectedCursor := false
	for _, g := range guides {
		if _, ok := wantHarnesses[g.ID]; ok {
			wantHarnesses[g.ID] = true
		}
		if !strings.Contains(g.ProjectPath, res.Structured.SkillName+"/SKILL.md") {
			t.Fatalf("harness %s project path missing skill slug: %q", g.ID, g.ProjectPath)
		}
		if !strings.Contains(g.GlobalPath, res.Structured.SkillName+"/SKILL.md") {
			t.Fatalf("harness %s global path missing skill slug: %q", g.ID, g.GlobalPath)
		}
		if g.CurlProjectCmd == "" {
			t.Fatalf("harness %s missing curl command when public URL provided", g.ID)
		}
		if !strings.Contains(g.CurlProjectCmd, ".md.sha256") || strings.Contains(g.CurlProjectCmd, "$((") {
			t.Fatalf("harness %s curl command should verify .md.sha256 without arithmetic expansion typo: %q", g.ID, g.CurlProjectCmd)
		}
		if g.ID == "cursor" && g.Detected {
			detectedCursor = true
		}
	}
	for id, found := range wantHarnesses {
		if !found {
			t.Fatalf("missing harness install guide %q", id)
		}
	}
	if !detectedCursor {
		t.Fatalf("expected cursor harness tab to be flagged Detected")
	}
}

func TestGeneratorUsesVertexDeepModel(t *testing.T) {
	var seenPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		aiPayload := StructuredSkill{
			SkillName:        "vertex-refined-skill",
			Title:            "Vertex Refined Skill",
			Description:      "Automates Go API endpoints with tests. Use when adding new API handlers.",
			Summary:          "Distilled golden path for adding Go API routes.",
			RecommendedScope: ScopeRepository,
			Steps: []SkillStep{
				{StepNumber: 1, Title: "Register route", Instruction: "Wire route in server.go", ExpectedResult: "Route responds 200"},
				{StepNumber: 2, Title: "Run tests", Instruction: "Run go test", Command: "go test ./...", ExpectedResult: "All green"},
			},
			Guardrails: []SkillGuardrail{
				{Title: "Validate CSRF", Rule: "Check sameSiteLogout on mutations", Severity: "high"},
			},
			Verification: []SkillVerification{
				{Check: "API tests pass", Command: "go test ./internal/api", Expected: "exit 0", Verified: true},
			},
		}
		rawSkill, _ := json.Marshal(aiPayload)
		resp := map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"parts": []any{map[string]any{"text": string(rawSkill)}},
					},
				},
			},
			"usageMetadata": map[string]any{
				"promptTokenCount":     512,
				"candidatesTokenCount": 256,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	gen := NewGenerator(VertexConfig{
		ProjectID: "test-proj",
		Location:  "global",
		Model:     "gemini-flash-test",
		DeepModel: "gemini-pro-deep-test",
		Endpoint:  ts.URL,
		APIKey:    "fake-key",
	})
	res, err := gen.Generate(context.Background(), []marketplace.SessionSnapshotV1{
		{OrgID: "org_1", SessionID: "sess_1", Title: "Add route"},
	}, GenerateOptions{AnalysisDepth: "deep"})
	if err != nil {
		t.Fatalf("Generate deep failed: %v", err)
	}
	if !strings.Contains(seenPath, "gemini-pro-deep-test:generateContent") {
		t.Fatalf("expected DeepModel endpoint, got %q", seenPath)
	}
	if res.Structured.SkillName != "vertex-refined-skill" || res.InputTokens != 512 || res.OutputTokens != 256 {
		t.Fatalf("unexpected vertex result: %+v", res)
	}
}

func TestWorkerStrictlyOnDemandOnlyAndCredits(t *testing.T) {
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@acme.test", nil); err != nil {
		t.Fatal(err)
	}
	pOwner, err := db.PrincipalForEmail(ctx, "owner@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginSkilled,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeSmartAuto, // must be clamped to on_demand
		IncludedMonthlyDocs: 20,
		SubscribedByEmail:   pOwner.Email,
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := db.GetPluginSubscription(ctx, pOwner.OrgID, tenant.PluginSkilled)
	if err != nil || sub.TriggerMode != tenant.TriggerModeOnDemand {
		t.Fatalf("expected Skilled subscription clamped to on_demand, got %+v err=%v", sub, err)
	}
	if _, err := db.SetPluginTriggerMode(ctx, pOwner.OrgID, tenant.PluginSkilled, tenant.TriggerModeAllSessions); err == nil {
		t.Fatalf("expected SetPluginTriggerMode(all_sessions) to fail for on-demand-only Skilled")
	}

	w := NewWorker(db, nil, NewGenerator(VertexConfig{}), WorkerConfig{})
	snap := marketplace.SessionSnapshotV1{
		OrgID:           pOwner.OrgID,
		SessionID:       "sess_od_1",
		SessionRevision: 1,
		Title:           "Configure Docker build cache",
		OwnerEmail:      pOwner.Email,
		Visibility:      "private",
		Discoverability: "hidden",
		GitRepo:         "acme/infra",
		Harness:         "codex",
		RunCount:        1,
		StepCount:       4,
	}
	rawSnap, _ := json.Marshal(snap)

	// 1. Auto-completed trigger must NOT execute or debit credits.
	autoRes, err := w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           pOwner.OrgID,
		SessionID:       snap.SessionID,
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   rawSnap,
		Published:       true,
	})
	if err != nil || autoRes.Processed {
		t.Fatalf("expected auto_completed to be skipped, got res=%+v err=%v", autoRes, err)
	}

	// 2. Backfill trigger must NOT execute or debit credits.
	bfRes, err := w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           pOwner.OrgID,
		SessionID:       snap.SessionID,
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerBackfill,
		InlinePayload:   rawSnap,
		Published:       true,
	})
	if err != nil || bfRes.Processed {
		t.Fatalf("expected backfill to be skipped, got res=%+v err=%v", bfRes, err)
	}

	// 3. Explicit on_demand trigger executes and debits 2 AI credits.
	odRes, err := w.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:            pOwner.OrgID,
		SessionID:        snap.SessionID,
		DocID:            "skill_multi_demo",
		SourceSessionIDs: []string{snap.SessionID},
		CustomFocus:      "Docker build cache setup",
		RequestedByEmail: pOwner.Email,
		SessionRevision:  1,
		TriggerSource:    marketplace.TriggerOnDemand,
		InlinePayload:    rawSnap,
		Published:        true,
	})
	if err != nil || !odRes.Processed {
		t.Fatalf("expected on_demand to process, got res=%+v err=%v", odRes, err)
	}
	orgAfter, _ := db.Org(ctx, pOwner.OrgID)
	if used := orgAfter.EffectiveAICreditsUsed(time.Now().UTC()); used != 2 {
		t.Fatalf("expected 2 AI credits used for standard Skilled run, got %d", used)
	}
	doc, err := db.GetSkilledDocument(ctx, pOwner, "skill_multi_demo")
	if err != nil || doc.Status != tenant.SkilledStatusReady || doc.SkillName != "docker-build-cache-setup" {
		t.Fatalf("unexpected persisted skilled doc: %+v err=%v", doc, err)
	}
}
