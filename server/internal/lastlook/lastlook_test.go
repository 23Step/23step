package lastlook

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
	"go.temporal.io/sdk/testsuite"
)

func TestLastLookVertexGeneratorAndTemporalWorkflowEndToEnd(t *testing.T) {
	var vertexCalls atomic.Int32
	vertexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vertexCalls.Add(1)
		if !strings.Contains(r.URL.Path, "/models/gemini-4-hydrogen:generateContent") {
			t.Errorf("expected gemini-4-hydrogen model path, got: %s", r.URL.Path)
		}
		var inBody struct {
			GenerationConfig struct {
				Temperature    *float64 `json:"temperature"`
				ThinkingConfig struct {
					ThinkingLevel string `json:"thinkingLevel"`
				} `json:"thinkingConfig"`
			} `json:"generationConfig"`
		}
		_ = json.NewDecoder(r.Body).Decode(&inBody)
		if inBody.GenerationConfig.ThinkingConfig.ThinkingLevel != "MEDIUM" {
			t.Errorf("expected thinkingLevel=MEDIUM, got %q", inBody.GenerationConfig.ThinkingConfig.ThinkingLevel)
		}
		if inBody.GenerationConfig.Temperature != nil {
			t.Errorf("expected temperature omitted when thinkingConfig is active, got %v", *inBody.GenerationConfig.Temperature)
		}
		sc := StructuredLastLook{
			Verdict:       VerdictSafeToMerge,
			VerdictReason: "Go unit tests passed and diff is tightly scoped to progress bar smoothing.",
			TLDR:          "Replaced step-jump progress bar with monotonic interpolation and verified in headless Chrome.",
			WhatLastLookCaught: []FindingItem{
				{Severity: "verified", Category: "Verification", Title: "Unit tests executed and passed", Evidence: "`go test ./...` exited 0."},
				{Severity: "low", Category: "Unverified Surface", Title: "Mobile narrow viewport not captured", Evidence: "Desktop 1280x800 frame captured; 375px width not tested."},
			},
			Diagram: DiagramSection{
				Title:   "Progress Bar State Flow",
				Caption: "Telemetry -> Progress estimator -> Live dock bar",
				Mermaid: "flowchart LR\n  OTEL[\"OTLP Spans\"] -->|estimates| Bar[\"Progress Bar UI\"]\n  Bar -->|verified| Chrome[\"Chrome Keyframe\"]",
			},
			Background: "Users saw abrupt jumps on long turns.",
			Decisions: []DecisionItem{
				{Decision: "Asymptotic cap at 94% until finalize", AlternativeConsidered: "Linear timer", WhyChosen: "Never stalls at 99% or regresses backward."},
			},
		}
		scBytes, _ := json.Marshal(sc)
		resp := map[string]any{
			"candidates": []map[string]any{
				{"content": map[string]any{"parts": []map[string]any{
					{"thought": true, "text": "Checking diff hunks, shell exit codes, and keyframes..."},
					{"text": string(scBytes)},
				}}},
			},
			"usageMetadata": map[string]any{
				"promptTokenCount":     1420,
				"candidatesTokenCount": 510,
				"thoughtsTokenCount":   290,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer vertexSrv.Close()

	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "lastlook.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	p, err := db.EnsureUserOrg(ctx, "dev@23step.test")
	if err != nil {
		t.Fatal(err)
	}
	// Pre-fill 19 of the Free plan's 20 monthly AI credits so the 1st LastLook doc uses the last credit (20/20)
	// and subsequent runs hit the unified org AI credit cap.
	if _, _, _, err := db.RecordOrgAICreditUsage(ctx, p.OrgID, 19, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               p.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 1,
	}); err != nil {
		t.Fatal(err)
	}

	var overageCount atomic.Int32
	readyCh := make(chan string, 4)
	failedCh := make(chan string, 4)

	gen := NewGenerator(VertexConfig{
		ProjectID:  "step23-test",
		Location:   "us-central1",
		Endpoint:   vertexSrv.URL,
		APIKey:     "test-token",
		HTTPClient: vertexSrv.Client(),
	})
	worker := NewWorker(db, nil, gen, WorkerConfig{
		OnNotify: func(_ string, kind, sid string) {
			switch kind {
			case "lastlook_ready":
				readyCh <- sid
			case "lastlook_failed":
				failedCh <- sid
			}
		},
	})

	acts := marketplace.NewActivities(db, nil, marketplace.NewEntitlementCache(), func(_ context.Context, _ tenant.PluginSubscription, _ string, _ int) error {
		overageCount.Add(1)
		return nil
	}, time.Now)
	acts.RegisterPlugin(worker)

	runDispatch := func(s marketplace.SessionSnapshotV1) {
		t.Helper()
		raw, _ := json.Marshal(s)
		var suite testsuite.WorkflowTestSuite
		wfEnv := suite.NewTestWorkflowEnvironment()
		marketplace.RegisterWorkflows(wfEnv)
		acts.RegisterActivities(wfEnv)
		wfEnv.ExecuteWorkflow(marketplace.SessionDispatchWorkflow, marketplace.SessionEnvelope{
			OrgID:           s.OrgID,
			SessionID:       s.SessionID,
			SessionRevision: s.SessionRevision,
			TriggerSource:   s.TriggerSource,
			InlinePayload:   raw,
			Published:       true,
		})
		if !wfEnv.IsWorkflowCompleted() || wfEnv.GetWorkflowError() != nil {
			t.Fatalf("Temporal SessionDispatchWorkflow failed: %v", wfEnv.GetWorkflowError())
		}
	}

	exitZero := 0
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           p.OrgID,
		SessionID:       "sess_progress_1",
		SessionRevision: 1,
		TriggerSource:   marketplace.TriggerAutoCompleted,
		Title:           "Improve app progress bar",
		OwnerEmail:      p.Email,
		Visibility:      contract.VisTeam,
		Discoverability: tenant.DiscTeam,
		GitRepo:         "23Step.com",
		GitBranch:       "main",
		Harness:         "gemini-cli",
		Model:           "gemini-2.5-pro",
		RunCount:        1,
		StepCount:       6,
		ScreenshotCount: 1,
		TotalTokens:     24500,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:     "run_p1",
				ShareID:   "shr_p1",
				Name:      "Improve app progress bar",
				Prompt:    "Smooth the progress bar in live.go",
				Outcome:   "completed",
				CreatedAt: "2026-11-24T17:00:00Z",
				Traces: []marketplace.SnapshotTrace{
					{
						ID:       "te_1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"web-app/internal/api/live.go","Target":"pct := 50","Replacement":"pct := smoothProgress(elapsed)"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/api", ExitCode: &exitZero, StartedAt: "2026-11-24T17:02:00Z"},
				},
			},
		},
		Keyframes: []marketplace.SnapshotKeyframe{
			{RunID: "run_p1", ShareID: "shr_p1", Seq: 3, ThumbPath: "/s/shr_p1/thumb/3", FullPath: "/s/shr_p1/frames/3", Caption: "Verified smooth bar", JPEGBase64: "ZmFrZQ=="},
		},
	}

	runDispatch(snap)

	select {
	case gotID := <-readyCh:
		if gotID != "sess_progress_1" {
			t.Fatalf("unexpected ready session: %s", gotID)
		}
	default:
		t.Fatal("expected LastLook ready notification")
	}

	doc, err := db.GetLastLookDocument(ctx, p, "sess_progress_1")
	if err != nil {
		t.Fatalf("GetLastLookDocument: %v", err)
	}
	if doc.Status != tenant.LastLookStatusReady || doc.Verdict != VerdictSafeToMerge {
		t.Fatalf("unexpected doc state: %+v", doc)
	}
	if strings.Contains(doc.Markdown, "Diagram or Change Diagram") || strings.Contains(doc.Markdown, "What LastLook Caught") || strings.Contains(doc.Markdown, "Background & Decisions") {
		t.Fatalf("markdown must not contain legacy section titles: %s", doc.Markdown)
	}
	orderedHeadings := []string{
		"## 1. TLDR",
		"## 2. What LastLook Flagged",
		"## 3. Decisions",
		"## 4. Visual Proof",
		"## 5. Diagram",
		"## 6. Code Changes",
		"## 7. Background",
		"## 8. Data Table",
		"## 9. Appendix",
	}
	prevIdx := -1
	for _, heading := range orderedHeadings {
		idx := strings.Index(doc.Markdown, heading)
		if idx < 0 {
			t.Fatalf("LastLook markdown missing %q:\n%s", heading, doc.Markdown)
		}
		if idx <= prevIdx {
			t.Fatalf("LastLook markdown heading %q appeared out of order:\n%s", heading, doc.Markdown)
		}
		prevIdx = idx
	}
	for _, hunk := range []string{
		"-pct := 50",
		"+pct := smoothProgress(elapsed)",
	} {
		if !strings.Contains(doc.Markdown, hunk) {
			t.Fatalf("LastLook markdown missing %q:\n%s", hunk, doc.Markdown)
		}
	}

	var parsedSC StructuredLastLook
	if err := json.Unmarshal([]byte(doc.SectionsJSON), &parsedSC); err != nil {
		t.Fatal(err)
	}
	svg := RenderDiagramSVG(parsedSC.Diagram)
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "Progress Bar UI") {
		t.Fatalf("expected inline SVG diagram, got: %s", svg)
	}
	if overageCount.Load() != 0 {
		t.Fatalf("1st doc within quota=1 should not trigger overage, got %d", overageCount.Load())
	}

	exhausted, usedCredits, limitCredits, _, err := db.CheckOrgAICredits(ctx, p.OrgID, tenant.PluginLastLook, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !exhausted || usedCredits != 20 || limitCredits != 20 {
		t.Fatalf("expected org AI credits exhausted (20/20), got exhausted=%v used=%d limit=%d", exhausted, usedCredits, limitCredits)
	}
	snapAutoBlocked := snap
	snapAutoBlocked.SessionID = "sess_auto_after_limit"
	snapAutoBlocked.TriggerSource = marketplace.TriggerAutoCompleted
	runDispatch(snapAutoBlocked)
	if _, err := db.GetLastLookDocument(ctx, p, "sess_auto_after_limit"); err == nil {
		t.Fatal("expected auto-skipped session at AI credit limit not to create a LastLook doc row")
	}

	// Pre-queued on-demand LastLook doc at credit cap must transition to failed (never stay stuck queued!).
	snap2 := snap
	snap2.SessionID = "sess_progress_2"
	snap2.TriggerSource = marketplace.TriggerOnDemand
	if err := db.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:      p.OrgID,
		SessionID:  snap2.SessionID,
		Status:     tenant.LastLookStatusQueued,
		Title:      snap2.Title,
		OwnerEmail: p.Email,
		Visibility: contract.VisTeam,
	}); err != nil {
		t.Fatal(err)
	}
	runDispatch(snap2)
	if overageCount.Load() != 0 || vertexCalls.Load() != 1 {
		t.Fatalf("expected hard cap (overage=0, vertexCalls=1) before plan upgrade, got overage=%d vertexCalls=%d", overageCount.Load(), vertexCalls.Load())
	}
	doc2Failed, err := db.GetLastLookDocument(ctx, p, snap2.SessionID)
	if err != nil {
		t.Fatalf("GetLastLookDocument(sess_progress_2): %v", err)
	}
	if doc2Failed.Status != tenant.LastLookStatusFailed || !strings.Contains(doc2Failed.ErrorMessage, "AI credit limit") {
		t.Fatalf("expected pre-queued LastLook doc to transition to failed with credit error, got status=%q err=%q", doc2Failed.Status, doc2Failed.ErrorMessage)
	}
	select {
	case gotFailed := <-failedCh:
		if gotFailed != snap2.SessionID {
			t.Fatalf("unexpected failed notification session: %s", gotFailed)
		}
	default:
		t.Fatal("expected lastlook_failed notification when queued doc hits AI credit cap")
	}

	// Upgrading org plan (Free 20 -> Pro 150) unlocks synthesis immediately, even with a legacy free_tier sub row whose legacy per-plugin counter is full!
	if err := db.SetPlan(ctx, p.OrgID, "pro", "active", "cus_pro_lastlook", "sub_pro_lastlook"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               p.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              tenant.PluginStatusFreeTier,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 5,
		UsedDocsMonth:       time.Now().UTC().Format("2006-01"),
		UsedDocsCount:       5,
	}); err != nil {
		t.Fatal(err)
	}
	runDispatch(snap2)
	if overageCount.Load() != 0 || vertexCalls.Load() != 2 {
		t.Fatalf("expected Pro plan shared AI credits to synthesize even with legacy free_tier sub row, got overage=%d vertexCalls=%d", overageCount.Load(), vertexCalls.Load())
	}
	doc2Ready, err := db.GetLastLookDocument(ctx, p, snap2.SessionID)
	if err != nil || doc2Ready.Status != tenant.LastLookStatusReady {
		t.Fatalf("expected sess_progress_2 ready after plan upgrade, got %+v err=%v", doc2Ready, err)
	}
}

func TestLastLookWorkerFailsQueuedDocOnSkippedOrError(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "lastlook_fail_queued.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	p, err := db.EnsureUserOrg(ctx, "dev@23step.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:       p.OrgID,
		PluginID:    tenant.PluginLastLook,
		Status:      "active",
		TriggerMode: tenant.TriggerModeOnDemand,
	}); err != nil {
		t.Fatal(err)
	}

	var failedIDs []string
	worker := NewWorker(db, nil, NewGenerator(VertexConfig{}), WorkerConfig{
		OnNotify: func(_ string, kind, sid string) {
			if kind == "lastlook_failed" {
				failedIDs = append(failedIDs, sid)
			}
		},
	})

	// 1. Corrupt/missing payload fails a pre-queued doc instead of leaving it queued forever.
	if err := db.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:      p.OrgID,
		SessionID:  "sess_bad_payload",
		Status:     tenant.LastLookStatusQueued,
		Title:      "Bad payload",
		OwnerEmail: p.Email,
		Visibility: contract.VisTeam,
	}); err != nil {
		t.Fatal(err)
	}
	resBad, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         p.OrgID,
		SessionID:     "sess_bad_payload",
		TriggerSource: marketplace.TriggerOnDemand,
		InlinePayload: []byte("{invalid-json"),
	})
	if err != nil || resBad.Processed {
		t.Fatalf("expected corrupt envelope to complete without retry (processed=false), got res=%+v err=%v", resBad, err)
	}
	docBad, err := db.GetLastLookDocument(ctx, p, "sess_bad_payload")
	if err != nil || docBad.Status != tenant.LastLookStatusFailed || docBad.ErrorMessage == "" {
		t.Fatalf("expected bad payload queued doc to transition to failed, got %+v err=%v", docBad, err)
	}

	// 2. Inactive subscription fails a pre-queued doc cleanly.
	if _, err := db.SetPluginCancelAtPeriodEnd(ctx, p.OrgID, tenant.PluginLastLook, false, "", "canceled"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:      p.OrgID,
		SessionID:  "sess_sub_inactive",
		Status:     tenant.LastLookStatusQueued,
		Title:      "Inactive sub",
		OwnerEmail: p.Email,
		Visibility: contract.VisTeam,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.HandleSession(ctx, marketplace.SessionEnvelope{
		OrgID:         p.OrgID,
		SessionID:     "sess_sub_inactive",
		TriggerSource: marketplace.TriggerOnDemand,
	}); err != nil {
		t.Fatalf("unexpected error for inactive sub: %v", err)
	}
	docInactive, err := db.GetLastLookDocument(ctx, p, "sess_sub_inactive")
	if err != nil || docInactive.Status != tenant.LastLookStatusFailed || !strings.Contains(docInactive.ErrorMessage, "not active") {
		t.Fatalf("expected inactive sub queued doc to fail cleanly, got %+v err=%v", docInactive, err)
	}
	if len(failedIDs) < 2 {
		t.Fatalf("expected lastlook_failed notifications for both failures, got %v", failedIDs)
	}
}

func TestSessionEndsWithPushOrPRAndGroupPermissions(t *testing.T) {
	exitZero := 0
	exitOne := 1

	if SessionEndsWithPushOrPR(marketplace.SessionSnapshotV1{
		Runs: []marketplace.SnapshotRun{
			{RunID: "r1", Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: "go test ./...", ExitCode: &exitZero}}},
		},
	}) {
		t.Fatal("local test-only run should not match push_or_pr")
	}
	if SessionEndsWithPushOrPR(marketplace.SessionSnapshotV1{
		Runs: []marketplace.SnapshotRun{
			{RunID: "r1", Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: "git push --dry-run origin main", ExitCode: &exitZero}}},
		},
	}) {
		t.Fatal("git push --dry-run must not match push_or_pr")
	}
	if SessionEndsWithPushOrPR(marketplace.SessionSnapshotV1{
		Runs: []marketplace.SnapshotRun{
			{RunID: "r1", Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: "git push origin feat/x", ExitCode: &exitOne}}},
		},
	}) {
		t.Fatal("failed git push (exit 1) must not match push_or_pr")
	}
	if !SessionEndsWithPushOrPR(marketplace.SessionSnapshotV1{
		Runs: []marketplace.SnapshotRun{
			{RunID: "r1", Commands: []marketplace.SnapshotCommand{
				{Seq: 1, Command: "git push -u origin feat/lastlook && gh pr create --fill", ExitCode: &exitZero},
				{Seq: 2, Command: "git status", ExitCode: &exitZero},
			}},
		},
	}) {
		t.Fatal("concluding run with git push + gh pr create followed by git status must match push_or_pr")
	}
	if !SessionEndsWithPushOrPR(marketplace.SessionSnapshotV1{
		Runs: []marketplace.SnapshotRun{
			{RunID: "r1", Traces: []marketplace.SnapshotTrace{
				{ID: "t1", Kind: "tool_call", ToolName: "github_create_pull_request", Status: "ok", Args: `{"title":"Add LastLook"}`},
			}},
		},
	}) {
		t.Fatal("MCP github_create_pull_request tool call must match push_or_pr")
	}
	if SessionEndsWithPushOrPR(marketplace.SessionSnapshotV1{
		Runs: []marketplace.SnapshotRun{
			{RunID: "r1", Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: "git push origin main", ExitCode: &exitZero}}},
			{RunID: "r2", Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: "git log -n 3", ExitCode: &exitZero}}},
		},
	}) {
		t.Fatal("session whose final foreground run did not push or open a PR should not match push_or_pr")
	}

	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), " lastlook_rbac.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pOwner, err := db.EnsureUserOrg(ctx, "owner@23step.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan(ctx, pOwner.OrgID, "team", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddOrgMembers(ctx, pOwner, "tadmin@23step.test, dev@23step.test, other@23step.test", true); err != nil {
		t.Fatal(err)
	}
	pTeamAdmin, _ := db.PrincipalForEmail(ctx, "tadmin@23step.test")
	pMember, _ := db.PrincipalForEmail(ctx, "other@23step.test")

	teamA, err := db.CreateTeam(ctx, pOwner, "Platform")
	if err != nil {
		t.Fatal(err)
	}
	teamB, err := db.CreateTeam(ctx, pOwner, "Growth")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.AddTeamMember(ctx, pOwner, teamA.ID, "tadmin@23step.test")
	_ = db.AddTeamMember(ctx, pOwner, teamA.ID, "dev@23step.test")
	_ = db.AddTeamMember(ctx, pOwner, teamB.ID, "other@23step.test")

	squadA1, err := db.CreateSquad(ctx, pOwner, teamA.ID, "API")
	if err != nil {
		t.Fatal(err)
	}
	squadB1, err := db.CreateSquad(ctx, pOwner, teamB.ID, "Landing")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.AddSquadMember(ctx, pOwner, squadA1.ID, "dev@23step.test")
	_ = db.AddSquadMember(ctx, pOwner, squadB1.ID, "other@23step.test")

	if err := db.SetTeamMemberRole(ctx, pMember, teamA.ID, "tadmin@23step.test", "admin"); err != tenant.ErrForbidden {
		t.Fatalf("non-org-admin must not promote team admin, got %v", err)
	}
	if err := db.SetTeamMemberRole(ctx, pOwner, teamA.ID, "tadmin@23step.test", "admin"); err != nil {
		t.Fatalf("org admin SetTeamMemberRole: %v", err)
	}
	if !db.IsTeamAdmin(ctx, pOwner.OrgID, teamA.ID, "tadmin@23step.test") {
		t.Fatal("expected tadmin to be team admin of Platform")
	}
	if db.IsTeamAdmin(ctx, pOwner.OrgID, teamB.ID, "tadmin@23step.test") {
		t.Fatal("tadmin must NOT be team admin of Growth")
	}

	now := time.Now().UTC()
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:       pOwner.OrgID,
		PluginID:    tenant.PluginLastLook,
		Status:      "active",
		TriggerMode: tenant.TriggerModePushOrPR,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.SetPluginOrgEnabled(ctx, pTeamAdmin, tenant.PluginLastLook, false); err != tenant.ErrForbidden {
		t.Fatalf("team admin must not toggle org enablement, got %v", err)
	}
	if err := db.SetPluginTeamEnabled(ctx, pTeamAdmin, tenant.PluginLastLook, teamA.ID, false); err != tenant.ErrForbidden {
		t.Fatalf("team admin must not toggle team enablement, got %v", err)
	}
	if err := db.SetPluginSquadEnabled(ctx, pTeamAdmin, tenant.PluginLastLook, squadB1.ID, false); err != tenant.ErrForbidden {
		t.Fatalf("team admin must not toggle squad in another team, got %v", err)
	}
	if err := db.SetPluginSquadEnabled(ctx, pTeamAdmin, tenant.PluginLastLook, squadA1.ID, false); err != nil {
		t.Fatalf("team admin disabling own squad failed: %v", err)
	}

	if en, reason := db.IsPluginEnabledForUser(ctx, pOwner.OrgID, tenant.PluginLastLook, "dev@23step.test", now); en || !strings.Contains(reason, "API") {
		t.Fatalf("expected dev@23step.test disabled via squad API, got en=%v reason=%q", en, reason)
	}
	if en, _ := db.IsPluginEnabledForUser(ctx, pOwner.OrgID, tenant.PluginLastLook, "other@23step.test", now); !en {
		t.Fatal("other@23step.test in Growth/Landing should still be enabled")
	}

	w := NewWorker(db, nil, NewGenerator(VertexConfig{}), WorkerConfig{})

	makeEnv := func(sid, owner, trigger, cmd string) marketplace.SessionEnvelope {
		s := marketplace.SessionSnapshotV1{
			SchemaVersion:   1,
			OrgID:           pOwner.OrgID,
			SessionID:       sid,
			SessionRevision: 1,
			TriggerSource:   trigger,
			Title:           sid,
			OwnerEmail:      owner,
			Visibility:      contract.VisTeam,
			Discoverability: tenant.DiscTeam,
			RunCount:        1,
			StepCount:       4,
			TotalTokens:     2000,
			Runs: []marketplace.SnapshotRun{
				{RunID: "run_" + sid, Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: cmd, ExitCode: &exitZero}}},
			},
		}
		b, _ := json.Marshal(s)
		return marketplace.SessionEnvelope{
			OrgID:           pOwner.OrgID,
			SessionID:       sid,
			SessionRevision: 1,
			TriggerSource:   trigger,
			InlinePayload:   b,
			Published:       true,
		}
	}

	// 1) Push session from disabled squad API -> skipped!
	_, _ = w.HandleSession(ctx, makeEnv("sess_disabled_squad", "dev@23step.test", marketplace.TriggerAutoCompleted, "git push origin main"))
	if _, err := db.GetLastLookDocument(ctx, pOwner, "sess_disabled_squad"); err == nil {
		t.Fatal("disabled squad session should not synthesize LastLook")
	}

	// 2) Non-push session from enabled squad in push_or_pr mode -> skipped on auto, synthesized on TriggerOnDemand!
	_, _ = w.HandleSession(ctx, makeEnv("sess_no_push", "other@23step.test", marketplace.TriggerAutoCompleted, "go test ./..."))
	if _, err := db.GetLastLookDocument(ctx, pMember, "sess_no_push"); err == nil {
		t.Fatal("non-push session must be skipped in push_or_pr auto mode")
	}
	_, _ = w.HandleSession(ctx, makeEnv("sess_no_push", "other@23step.test", marketplace.TriggerOnDemand, "go test ./..."))
	if doc, err := db.GetLastLookDocument(ctx, pMember, "sess_no_push"); err != nil || doc.Status != tenant.LastLookStatusReady {
		t.Fatalf("expected on-demand LastLook to synthesize even in push_or_pr mode: %+v %v", doc, err)
	}

	// 3) Push session from enabled squad in push_or_pr mode -> synthesized automatically!
	_, _ = w.HandleSession(ctx, makeEnv("sess_with_push", "other@23step.test", marketplace.TriggerAutoCompleted, "git push origin feat/ok"))
	if doc, err := db.GetLastLookDocument(ctx, pMember, "sess_with_push"); err != nil || doc.Status != tenant.LastLookStatusReady {
		t.Fatalf("expected push session to auto-synthesize in push_or_pr mode: %+v %v", doc, err)
	}

	// 4) Switch to on_demand mode -> auto push session is skipped!
	_, _ = db.SetPluginTriggerMode(ctx, pOwner.OrgID, tenant.PluginLastLook, tenant.TriggerModeOnDemand)
	_, _ = w.HandleSession(ctx, makeEnv("sess_push_ondemand_only", "other@23step.test", marketplace.TriggerAutoCompleted, "gh pr create --fill"))
	if _, err := db.GetLastLookDocument(ctx, pMember, "sess_push_ondemand_only"); err == nil {
		t.Fatal("auto session must be skipped when TriggerMode is on_demand")
	}
}

func TestLastLookConsolidatedDetectorsAndHonesty(t *testing.T) {
	gen := NewGenerator(VertexConfig{})
	res, err := gen.Generate(context.Background(), marketplace.SessionSnapshotV1{
		SessionID: "sess_honest_1",
		Title:     "Refactor API",
		RunCount:  2,
		Runs: []marketplace.SnapshotRun{
			{
				RunID: "r1",
				Traces: []marketplace.SnapshotTrace{
					{Kind: "thought", Text: "For now, let's skip validation and relax the test so CI passes."},
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"api/routes.go","Target":"GET /v1/users","Replacement":"GET /v2/users\n_ = os.Getenv(\"NEW_AUTH_ISSUER\")"}`},
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"api/routes_test.go","Target":"t.Fatalf(\"bad\")\nt.Errorf(\"err\")","Replacement":"t.Skip(\"later\")"}`},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./...", ExitCode: nil},
				},
			},
			{
				RunID: "r2",
				Traces: []marketplace.SnapshotTrace{
					{Kind: "tool_call", ToolName: "edit_file", Args: `{"Path":"api/routes.go","Target":"v2","Replacement":"v2 //nolint"}`},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sc := res.Structured
	if sc.Verdict == VerdictSafeToMerge || sc.Score >= 90 {
		t.Fatalf("expected non-safe verdict & reduced score on unverified/shortcut/breaking session, got %s (%d)", sc.Verdict, sc.Score)
	}
	if len(sc.WhatLastLookCaught) < 3 {
		t.Fatalf("expected consolidated breaking + shortcut + churn findings, got %+v", sc.WhatLastLookCaught)
	}
	if strings.Contains(res.VertexModel, "gemini") {
		t.Fatalf("fallback must not claim Gemini model: %q", res.VertexModel)
	}
	// Verify LLM cannot downgrade Blocked to Safe to merge or inflate Score
	clamped := mergeVertexWithGroundedSignals(
		StructuredLastLook{Verdict: VerdictSafeToMerge, Score: 99},
		StructuredLastLook{Verdict: VerdictBlocked, Score: 42, VerdictReason: "Tests failed"},
	)
	if clamped.Verdict != VerdictBlocked || clamped.Score != 42 {
		t.Fatalf("LLM downgraded verdict or inflated score: %+v", clamped)
	}
}

func TestWorkerLogsAllSkipReasons(t *testing.T) {
	ctx := context.Background()
	db, err := tenant.Open("sqlite", filepath.Join(t.TempDir(), "lastlook_logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	p, err := db.EnsureUserOrg(ctx, "logger@23step.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan(ctx, p.OrgID, "team", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:       p.OrgID,
		PluginID:    tenant.PluginLastLook,
		Status:      "active",
		Enabled:     true,
		EnabledSet:  true,
		TriggerMode: tenant.TriggerModeOnDemand,
	}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	worker := NewWorker(db, nil, NewGenerator(VertexConfig{}), WorkerConfig{})
	makeEnv := func(sid string, rev int, trigger string, stepCount int, withPush bool) marketplace.SessionEnvelope {
		snap := marketplace.SessionSnapshotV1{
			SchemaVersion:   1,
			OrgID:           p.OrgID,
			SessionID:       sid,
			SessionRevision: rev,
			TriggerSource:   trigger,
			Title:           "Log test " + sid,
			OwnerEmail:      p.Email,
			Visibility:      contract.VisPrivate,
			StepCount:       stepCount,
			Runs:            []marketplace.SnapshotRun{{RunID: "r1"}},
		}
		if withPush {
			zero := 0
			snap.Runs[0].Commands = []marketplace.SnapshotCommand{{Seq: 1, Command: "git push origin main", ExitCode: &zero}}
		}
		raw, _ := json.Marshal(snap)
		return marketplace.SessionEnvelope{
			OrgID:           p.OrgID,
			SessionID:       sid,
			SessionRevision: rev,
			TriggerSource:   trigger,
			InlinePayload:   raw,
		}
	}

	// 1. on_demand trigger mode skips auto_completed and logs explicitly.
	if _, err := worker.HandleSession(ctx, makeEnv("sess_od", 1, marketplace.TriggerAutoCompleted, 5, true)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "mode=on_demand") {
		t.Fatalf("expected mode=on_demand skip log, got: %s", buf.String())
	}

	// 2. push_or_pr trigger mode skips non-push session and logs explicitly.
	buf.Reset()
	if _, err := db.SetPluginTriggerMode(ctx, p.OrgID, tenant.PluginLastLook, tenant.TriggerModePushOrPR); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.HandleSession(ctx, makeEnv("sess_nopush", 1, marketplace.TriggerAutoCompleted, 5, false)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "mode=push_or_pr") {
		t.Fatalf("expected mode=push_or_pr skip log, got: %s", buf.String())
	}

	// 3. smart_auto skips low-signal session and logs explicitly.
	buf.Reset()
	if _, err := db.SetPluginTriggerMode(ctx, p.OrgID, tenant.PluginLastLook, tenant.TriggerModeSmartAuto); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.HandleSession(ctx, makeEnv("sess_low", 1, marketplace.TriggerAutoCompleted, 1, false)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "mode=smart_auto") {
		t.Fatalf("expected mode=smart_auto skip log, got: %s", buf.String())
	}

	// 4. Valid run logs ready, and duplicate auto_completed logs already ready.
	buf.Reset()
	if _, err := worker.HandleSession(ctx, makeEnv("sess_ok", 1, marketplace.TriggerAutoCompleted, 5, true)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "lastlook worker ready") {
		t.Fatalf("expected lastlook worker ready log, got: %s", buf.String())
	}
	buf.Reset()
	if _, err := worker.HandleSession(ctx, makeEnv("sess_ok", 1, marketplace.TriggerAutoCompleted, 5, true)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "already ready") {
		t.Fatalf("expected already ready skip log, got: %s", buf.String())
	}
}

func TestLastLookVertexRetries429AndIncludesExplicitSchema(t *testing.T) {
	var attempts int
	var gotSysPrompt string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		var req struct {
			SystemInstruction struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"systemInstruction"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.SystemInstruction.Parts) > 0 {
			gotSysPrompt = req.SystemInstruction.Parts[0].Text
		}
		if attempts == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates":[{"content":{"parts":[{"text":"{\"score\":88,\"verdict\":\"Safe to merge\",\"verdict_reason\":\"Tests pass\",\"tldr\":\"All green.\",\"what_lastlook_caught\":[{\"severity\":\"verified\",\"category\":\"Verification\",\"title\":\"Unit tests pass\",\"evidence\":\"go test exited 0\"}],\"decisions\":[{\"decision\":\"Use retry\",\"alternative_considered\":\"Fail fast\",\"why_chosen\":\"Handles transient 429\"}],\"background\":\"Added health test.\"}"}]}}],
			"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":90,"thoughtsTokenCount":30}
		}`))
	}))
	defer ts.Close()

	zero := 0
	gen := NewGenerator(VertexConfig{
		ProjectID:     "test-proj",
		Location:      "global",
		Model:         DefaultVertexModel,
		ThinkingLevel: "MEDIUM",
		Endpoint:      ts.URL,
	})
	res, err := gen.Generate(context.Background(), marketplace.SessionSnapshotV1{
		SessionID: "sess-retry-429",
		Title:     "Retry test",
		RunCount:  1,
		StepCount: 1,
		Runs: []marketplace.SnapshotRun{
			{RunID: "r1", Prompt: "Test retry", Commands: []marketplace.SnapshotCommand{{Seq: 1, Command: "go test ./...", ExitCode: &zero}}},
		},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts (1 transient 429 + 1 success), got %d", attempts)
	}
	if res.VertexModel != DefaultVertexModel {
		t.Fatalf("expected model %q, got %q", DefaultVertexModel, res.VertexModel)
	}
	if res.OutputTokens != 120 {
		t.Fatalf("expected 120 output tokens (90+30), got %d", res.OutputTokens)
	}
	if !strings.Contains(gotSysPrompt, `"what_lastlook_caught": [{"severity":`) {
		t.Fatalf("expected explicit StructuredLastLook JSON schema in system prompt")
	}
}

func TestStructuredLastLookUnmarshalLegacyKeys(t *testing.T) {
	raw := `{"score":72,"verdict":"Review carefully","what_catch_caught":[{"severity":"high","category":"Test Integrity","title":"Skipped spec","evidence":"it.skip added"}]}`
	var sc StructuredLastLook
	if err := json.Unmarshal([]byte(raw), &sc); err != nil {
		t.Fatalf("unmarshal legacy what_catch_caught: %v", err)
	}
	if len(sc.WhatLastLookCaught) != 1 || sc.WhatLastLookCaught[0].Title != "Skipped spec" {
		t.Fatalf("expected legacy finding preserved, got %+v", sc.WhatLastLookCaught)
	}
	encoded, err := json.Marshal(sc)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if !strings.Contains(string(encoded), `"what_lastlook_caught"`) || strings.Contains(string(encoded), `"what_catch_caught"`) {
		t.Fatalf("expected canonical what_lastlook_caught only on marshal, got %s", string(encoded))
	}

	rawOlder := `{"score":64,"verdict":"Review carefully","whats_the_catch":[{"severity":"medium","category":"Command Audit","title":"Force flag","evidence":"git push --force"}]}`
	var scOlder StructuredLastLook
	if err := json.Unmarshal([]byte(rawOlder), &scOlder); err != nil {
		t.Fatalf("unmarshal legacy whats_the_catch: %v", err)
	}
	if len(scOlder.WhatLastLookCaught) != 1 || scOlder.WhatLastLookCaught[0].Title != "Force flag" {
		t.Fatalf("expected older legacy finding preserved, got %+v", scOlder.WhatLastLookCaught)
	}
}
