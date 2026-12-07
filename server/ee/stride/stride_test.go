//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package stride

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

func sampleChurnSnapshot() marketplace.SessionSnapshotV1 {
	exit127 := 127
	exit0 := 0
	return marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_stride_test",
		SessionID:       "sess-widget-optin",
		SessionRevision: 1,
		Title:           "Live Widget Progress Bar Opt-In",
		OwnerEmail:      "dev@23step.com",
		Visibility:      "org",
		Discoverability: "org",
		Harness:         "gemini-cli",
		Model:           "gemini-4-hydrogen",
		GitRepo:         "23Step.com",
		GitBranch:       "main",
		Workspace:       "/Users/dev/23Step.com",
		RunCount:        2,
		StepCount:       24,
		DurationMS:      420000,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:      "run_1",
				Name:       "Make progress bar opt-in",
				DurationMS: 260000,
				Prompt:     "Make the live widget progress bar opt-in in desktop and web settings",
				Traces: []marketplace.SnapshotTrace{
					{Kind: "tool_call", ToolName: "run_command", Args: `{"CommandLine":"rg showProgressBar desktop/"}`},
					{Kind: "tool_result", ToolName: "run_command", Status: "error", Result: "zsh:1: command not found: rg (exited with code 127)", DurationMS: 1200},
					{Kind: "tool_call", ToolName: "read_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","StartLine":1,"EndLine":100}`},
					{Kind: "tool_result", ToolName: "read_file", Status: "ok", Result: "lines 1..100", DurationMS: 300},
					{Kind: "tool_call", ToolName: "read_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","StartLine":101,"EndLine":200}`},
					{Kind: "tool_result", ToolName: "read_file", Status: "ok", Result: "lines 101..200", DurationMS: 300},
					{Kind: "tool_call", ToolName: "read_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","StartLine":201,"EndLine":300}`},
					{Kind: "tool_result", ToolName: "read_file", Status: "ok", Result: "lines 201..300", DurationMS: 300},
					{Kind: "tool_call", ToolName: "read_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","StartLine":301,"EndLine":400}`},
					{Kind: "tool_result", ToolName: "read_file", Status: "ok", Result: "lines 301..400 …[truncated]", DurationMS: 400},
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","Target":"a","Replacement":"b"}`},
					{Kind: "tool_result", ToolName: "edit_file", Status: "ok", Result: "edited", DurationMS: 500},
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","Target":"b","Replacement":"c"}`},
					{Kind: "tool_result", ToolName: "edit_file", Status: "ok", Result: "edited", DurationMS: 500},
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","Target":"c","Replacement":"d"}`},
					{Kind: "tool_result", ToolName: "edit_file", Status: "ok", Result: "edited", DurationMS: 500},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "rg showProgressBar desktop/", ExitCode: &exit127},
				},
				Frames: []marketplace.SnapshotFrame{
					{Seq: 1, Trigger: "timer", WindowTitle: "Settings"},
				},
			},
			{
				RunID:      "run_2",
				Name:       "Also hide progress bar in collapsed mode",
				DurationMS: 160000,
				Prompt:     "Also make sure collapsed mode hides the progress bar when disabled",
				Traces: []marketplace.SnapshotTrace{
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"/Users/dev/23Step.com/desktop/src/overlay-preload.ts","Target":"d","Replacement":"e"}`},
					{Kind: "tool_result", ToolName: "edit_file", Status: "ok", Result: "edited", DurationMS: 500},
					{Kind: "tool_call", ToolName: "run_command", Args: `{"CommandLine":"npm test"}`},
					{Kind: "tool_result", ToolName: "run_command", Status: "ok", Result: "PASS", DurationMS: 4200},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "npm test", ExitCode: &exit0},
				},
			},
		},
	}
}

func TestGeneratorDetectsChurnMissingBinaryAndVertexMerge(t *testing.T) {
	snap := sampleChurnSnapshot()
	gen := NewGenerator(VertexConfig{})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	ss := res.Structured
	if ss.Score <= 0 || ss.Score >= 95 {
		t.Fatalf("expected moderate score reflecting churn, got %d", ss.Score)
	}
	if ss.Metrics.TotalToolExecutions != 10 {
		t.Fatalf("expected 10 deduplicated tool executions, got %d", ss.Metrics.TotalToolExecutions)
	}
	if ss.Metrics.ErrorCount != 1 {
		t.Fatalf("expected exactly 1 error (frame trigger must not count), got %d", ss.Metrics.ErrorCount)
	}
	if ss.Metrics.TruncationCount != 1 {
		t.Fatalf("expected 1 truncation item, got %d", ss.Metrics.TruncationCount)
	}
	if len(ss.Hotspots) != 1 || ss.Hotspots[0].File != "desktop/src/overlay-preload.ts" || ss.Hotspots[0].Reads != 4 || ss.Hotspots[0].Mutations != 4 {
		t.Fatalf("unexpected hotspots: %+v", ss.Hotspots)
	}
	if !strings.Contains(ss.CombinedAgentsMD, "rg") {
		t.Fatalf("expected AGENTS.md snippet to mention missing binary rg, got:\n%s", ss.CombinedAgentsMD)
	}
	if len(ss.PromptPlaybook.RepeatedFiles) != 1 || ss.PromptPlaybook.RepeatedFiles[0] != "desktop/src/overlay-preload.ts" {
		t.Fatalf("expected repeated file in PromptPlaybook, got %+v", ss.PromptPlaybook.RepeatedFiles)
	}
	svg := RenderDiagramSVG(ss.Diagram)
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "SHORTER PATH") {
		t.Fatalf("expected valid dual-lane SVG, got %q", svg)
	}

	mockVertex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates": [{
				"content": {
					"parts": [{
						"text": "{\"verdict_reason\":\"Refined by Gemini\",\"tldr\":\"Vertex TLDR\",\"agents_md_rules\":[{\"title\":\"Use git grep\",\"triggered_by\":\"exit 127\",\"saved_estimate\":\"~15s\",\"snippet\":\"- Always run git grep -n instead of rg.\"}],\"prompt_playbook\":{\"sharpened_prompt\":\"Unified single-pass widget prompt\",\"why_faster\":\"Saves 1 full turn\"}}"
					}]
				}
			}],
			"usageMetadata": {"promptTokenCount": 320, "candidatesTokenCount": 140}
		}`))
	}))
	defer mockVertex.Close()

	vGen := NewGenerator(VertexConfig{Endpoint: mockVertex.URL, APIKey: "test-key"})
	vRes, err := vGen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Vertex Generate: %v", err)
	}
	if vRes.Structured.Score != ss.Score || vRes.Structured.VerdictReason != "Refined by Gemini" || vRes.InputTokens != 320 {
		t.Fatalf("unexpected Vertex merged result: %+v", vRes)
	}
	if !strings.Contains(vRes.AgentsMD, "git grep -n") {
		t.Fatalf("expected merged AgentsMD from Vertex rule, got: %s", vRes.AgentsMD)
	}
}

func TestStrideWorkerEndToEndAndQuotaSwitch(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "stride.db"))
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

	now := time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	// Pre-fill 19 of 20 Free AI credits so 1st Stride run (1 credit) hits 20/20 and 2nd is capped.
	if _, _, _, err := db.RecordOrgAICreditUsage(ctx, pOwner.OrgID, 19, now); err != nil {
		t.Fatalf("RecordOrgAICreditUsage: %v", err)
	}
	_, err = db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginStride,
		Status:              "active",
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 20,
	})
	if err != nil {
		t.Fatalf("UpsertPluginSubscription: %v", err)
	}

	overageCount := 0
	worker := NewWorker(db, nil, NewGenerator(VertexConfig{}), WorkerConfig{
		Now: func() time.Time { return now },
		OnOverage: func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int) {
			overageCount++
		},
	})

	snap := sampleChurnSnapshot()
	snap.OrgID = pOwner.OrgID
	snap.OwnerEmail = pOwner.Email
	raw, _ := json.Marshal(snap)

	if _, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:           pOwner.OrgID,
		SessionID:       snap.SessionID,
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		InlinePayload:   raw,
		Published:       true,
	}); err != nil {
		t.Fatalf("HandleSession #1: %v", err)
	}

	doc, err := db.GetStrideDocument(ctx, pOwner, snap.SessionID)
	if err != nil {
		t.Fatalf("GetStrideDocument: %v", err)
	}
	if doc.Status != tenant.StrideStatusReady || doc.Score <= 0 || doc.AvoidableCalls <= 0 {
		t.Fatalf("unexpected persisted StrideDocument: %+v", doc)
	}

	snap2 := snap
	snap2.SessionID = "sess-second"
	raw2, _ := json.Marshal(snap2)
	_, _ = worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         pOwner.OrgID,
		SessionID:     snap2.SessionID,
		TriggerSource: marketplace.TriggerAutoCompleted,
		InlinePayload: raw2,
		Published:     true,
	})
	if _, err := db.GetStrideDocument(ctx, pOwner, snap2.SessionID); err == nil {
		t.Fatalf("expected auto session after quota exhaustion to be skipped until triggered on-demand")
	}

	onDemandOut, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         pOwner.OrgID,
		SessionID:     snap2.SessionID,
		TriggerSource: marketplace.TriggerOnDemand,
		InlinePayload: raw2,
		Published:     true,
	})
	if err != nil {
		t.Fatalf("HandleSession on_demand: %v", err)
	}
	if onDemandOut.Processed || overageCount != 0 {
		t.Fatalf("expected hard cap pause with 0 overage callbacks, got processed=%v overageCount=%d", onDemandOut.Processed, overageCount)
	}
}
