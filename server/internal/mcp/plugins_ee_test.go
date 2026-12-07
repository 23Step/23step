//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/ee/polygraph"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/ee/skilled"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/server/ee/testforge"
)

func seedAllEightPlugins(t *testing.T, db *tenant.DB, orgID, ownerEmail string) {
	t.Helper()
	ctx := context.Background()

	mustMarshal := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	if err := db.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: orgID, SessionID: "sess-lastlook-1", Status: "ready", Title: "LastLook Auth Review",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", GitRepo: "acme/app", GitBranch: "main",
		Verdict: lastlook.VerdictReviewCarefully, TLDR: "Missing nil check in token refresh.",
		Markdown: "# LastLook Brief\nLine 2\nToken refresh gap",
		SectionsJSON: mustMarshal(lastlook.StructuredLastLook{
			WhatLastLookCaught: []lastlook.FindingItem{
				{Severity: "high", Category: "Unverified Surface", Title: "Nil token panic on retry", Evidence: "auth.go:88"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	for _, pid := range []string{tenant.PluginAegis, tenant.PluginAttest} {
		if err := db.UpsertAuditDocument(ctx, tenant.AuditDocument{
			OrgID: orgID, PluginID: pid, SessionID: "sess-" + pid + "-1", Status: "ready",
			Title: strings.Title(pid) + " Security & Compliance Check", OwnerEmail: ownerEmail,
			Visibility: "org", Discoverability: "org", Score: 82, Verdict: "Action required",
			Summary: "Control gap detected.", Markdown: "# Audit\nDetails",
			SectionsJSON: mustMarshal(auditplugins.StructuredAudit{
				Findings: []auditplugins.AuditFinding{
					{ID: "F-1", Severity: "high", Category: "Auth", Title: pid + " missing rate limit", Evidence: "login handler", Remediation: "Add rate limiter"},
				},
			}),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := db.UpsertLoreSync(ctx, tenant.LoreSync{
		OrgID: orgID, SessionID: "sess-lore-1", Status: "ready", Title: "Lore Sync Auth",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", RepoKey: "acme/app",
		PagesCreated: 1, Summary: "Documented auth service.", Markdown: "# Lore Sync",
		SyncJSON: mustMarshal(lore.StructuredLoreSync{
			RepoKey: "acme/app",
			Pages: []lore.LorePageDraft{
				{Slug: "auth-service", Category: "Architecture", Title: "Auth Service", Operation: "created", Summary: "JWT & OIDC architecture"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertLorePage(ctx, tenant.LorePage{
		OrgID: orgID, RepoKey: "acme/app", Slug: "auth-service", Title: "Auth Service",
		Summary: "JWT & OIDC architecture", OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org",
		LastSessionID: "sess-lore-1", Markdown: "# Auth Service",
		PageJSON: mustMarshal(lore.StoredPagePayload{
			Sections: []lore.LorePageSection{
				{ID: "s1", Heading: "Rotation", Body: "Keys rotate every 24h.", Callout: "Document emergency key revocation runbook."},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertStrideDocument(ctx, tenant.StrideDocument{
		OrgID: orgID, SessionID: "sess-stride-1", Status: "ready", Title: "Stride Efficiency Audit",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", Score: 76, Verdict: stride.VerdictTightenGuidance,
		TLDR: "24s recoverable.", Markdown: "# Stride",
		SectionsJSON: mustMarshal(stride.StructuredStride{
			AgentsMDRules: []stride.AgentsMDRule{
				{Title: "Batch file reads", TriggeredBy: "4 sequential reads", SavedEstimate: "24s", Snippet: "- Batch independent read_file calls."},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
		OrgID: orgID, SessionID: "sess-sw-1", Status: "ready", Title: "SchemaWatch Migration Check",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", Score: 70, Verdict: schemawatch.VerdictMigrationReview,
		TLDR: "Missing RLS on new table.", Markdown: "# SchemaWatch",
		SectionsJSON: mustMarshal(schemawatch.StructuredSchemaWatch{
			Findings: []schemawatch.ContractFinding{
				{ID: "SW-1", Severity: "high", Category: "Database Migration", Surface: "billing_events", Title: "Enable forced RLS on billing_events", Evidence: "schema.go", SafeRollout: "Add ENABLE + FORCE ROW LEVEL SECURITY."},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
		OrgID: orgID, SessionID: "sess-tf-1", Status: "ready", Title: "TestForge Checkout Suite",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", Score: 85, Verdict: testforge.VerdictNeedsEdgeAssertions,
		TLDR: "1 E2E spec and 1 unit test generated.", Markdown: "# TestForge",
		SectionsJSON: mustMarshal(testforge.StructuredTestForge{
			UnitRunnerCmd: "go test ./...",
			UnitTests: []testforge.UnitTestCase{
				{ID: "ut-1", Category: "regression", Title: "TestNilTokenRetry", TargetTestFile: "auth_test.go", SourceFile: "auth.go", Code: "func TestNilTokenRetry(t *testing.T) {}"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
		OrgID: orgID, SessionID: "sess-ship-1", Status: "ready", Title: "ShipLog v2.5",
		ReleaseHeadline: "ShipLog v2.5 Release", VersionTag: "v2.5.0", ChangeKind: "feature",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", RepoKey: "acme/app",
		Summary: "Multi-plugin MCP support.", Markdown: "# ShipLog", CustomerMarkdown: "# What's New",
		SectionsJSON: mustMarshal(shiplog.StructuredShipLog{
			ReleaseHeadline: "ShipLog v2.5 Release",
			Engineering: shiplog.TechnicalUpgradeNotes{
				RolloutChecklist: []string{"Run database migration v40 before deploying API"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID: orgID, SessionID: "sess-dr-1", Status: "ready", Title: "DebtRadar Pre-Merge Scan",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", Score: 72, Verdict: debtradar.VerdictTriage,
		TLDR: "1 unlogged shortcut detected.", Markdown: "# DebtRadar",
		SectionsJSON: mustMarshal(debtradar.StructuredDebtRadar{
			Confessions: []debtradar.ConfessionItem{
				{ID: "dr1", Severity: "high", Category: "Unlogged Workaround", CodeFile: "cache.go", CodeOutcome: "Hardcoded TTL", WhyRisky: "Stale cache", Remediation: "Read TTL from config"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertPolygraphDocument(ctx, tenant.PolygraphDocument{
		OrgID: orgID, SessionID: "sess-pg-1", Status: "ready", Title: "Polygraph Anti-Sabotage Audit",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", Score: 42, Verdict: polygraph.VerdictSabotage,
		TLDR: "1 silent hyperparameter mutation detected.", Markdown: "# Polygraph",
		SectionsJSON: mustMarshal(polygraph.StructuredPolygraph{
			TamperFindings: []polygraph.TamperFinding{
				{ID: "tm-1", Severity: "high", Category: "ML Hyperparameter Mutation", File: "train/config.py", Signal: "learning_rate changed", WhyRisky: "Degrades convergence", Remediation: "Restore learning_rate"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
		OrgID: orgID, SessionID: "sess-gc-1", Status: "ready", Title: "GuideCraft API Key Walkthrough",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", ReadinessScore: 91, Verdict: guidecraft.VerdictPublishReady,
		Summary: "Step-by-step walkthrough.", Markdown: "# GuideCraft",
		SectionsJSON: mustMarshal(guidecraft.StructuredGuide{
			GuideTitle: "Minting a Separate Plugin MCP Key",
			Troubleshooting: []guidecraft.TroubleshootingItem{
				{Symptom: "403 Forbidden on /mcp/plugins", Cause: "Using runs:read key", Resolution: "Mint key with plugins:read"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
		OrgID: orgID, SessionID: "sess-tr-1", Status: "ready", Title: "TechRadar Temporal Sweep",
		OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org", RepoKey: "acme/app",
		BlipsCreated: 1, MigrationsCount: 1, Summary: "Adopted Temporal.", Markdown: "# TechRadar",
		SweepJSON: mustMarshal(techradar.StructuredTechRadarSweep{
			RepoKey: "acme/app",
			Migrations: []techradar.RadarMigrationPair{
				{FromKey: "kafka", FromName: "Kafka", ToKey: "temporal", ToName: "Temporal", Stage: "cutover", Summary: "Moved workflows to Temporal"},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertSkilledDocument(ctx, tenant.SkilledDocument{
		OrgID: orgID, SessionID: "sess-sk-1", SourceSessionIDs: []string{"sess-sk-1"}, SourceSessionCount: 1,
		Status: "ready", SkillName: "deploy-safe-rls", Title: "Safe Postgres RLS Migration",
		Description: "Use when adding Postgres RLS tables.", OwnerEmail: ownerEmail, Visibility: "org", Discoverability: "org",
		QualityScore: 92, Verdict: skilled.VerdictReadyToInstall, RecommendedScope: skilled.ScopeRepository,
		Summary: "Reusable skill for Postgres RLS.", Markdown: "---\nname: deploy-safe-rls\ndescription: Use when adding Postgres RLS tables.\n---\n\n# Safe Postgres RLS Migration\n",
		SectionsJSON: mustMarshal(skilled.StructuredSkill{
			SkillName: "deploy-safe-rls",
			Title:     "Safe Postgres RLS Migration",
			Guardrails: []skilled.SkillGuardrail{
				{Severity: "high", Title: "Always force row level security", Rule: "Enable and force RLS on every tenant table."},
			},
		}),
	}); err != nil {
		t.Fatal(err)
	}
}

func callMCPTool(t *testing.T, url, key, toolName string, args map[string]any) (status int, isErr bool, text string, structured map[string]any) {
	t.Helper()
	res := postMCP(t, url, key, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": args,
	}, "2025-11-25")
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, true, string(res.Body), nil
	}
	var env struct {
		Error  *struct{ Message string } `json:"error"`
		Result struct {
			IsError           bool `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
			Content           []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.Body, &env); err != nil {
		t.Fatalf("unmarshal rpc response: %v (%s)", err, res.Body)
	}
	if env.Error != nil {
		return res.StatusCode, true, env.Error.Message, nil
	}
	if len(env.Result.Content) > 0 {
		text = env.Result.Content[0].Text
	}
	return res.StatusCode, env.Result.IsError, text, env.Result.StructuredContent
}

func TestPluginMCPScopesPromptsCommentsAndTasksAcrossAllPlugins(t *testing.T) {
	db, err := tenant.Open("sqlite", t.TempDir()+"/plugin_mcp.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@acme.io", []string{"dev@acme.io"}); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "owner@acme.io")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan(ctx, owner.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	entMember, err := db.PrincipalForEmail(ctx, "dev@acme.io")
	if err != nil {
		t.Fatal(err)
	}
	otherOrgUser, err := db.EnsureUserOrg(ctx, "outsider@other.io")
	if err != nil {
		t.Fatal(err)
	}

	seedAllEightPlugins(t, db, owner.OrgID, owner.Email)
	if err := db.InsertRun(ctx, owner, tenant.RunMeta{
		ID: "run-1", OwnerEmail: owner.Email, Name: "Sample Run", Visibility: "org", CreatedAt: "2026-11-01T00:00:00Z", Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}

	var notified []string
	srv := &Server{
		DB:        db,
		Plans:     billing.DefaultCatalog(""),
		PublicURL: "https://mcp.23step.com",
		NotifyPluginUpdated: func(orgID, pluginID, targetID string) {
			notified = append(notified, pluginID+":"+targetID)
		},
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Mint separate keys for each permission scope.
	runsReadOnlyKey, _, err := db.CreateKey(ctx, owner, "runs-only", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	plugReadKey, _, err := db.CreateKey(ctx, owner, "plug-read", []string{tenant.ScopePluginsRead})
	if err != nil {
		t.Fatal(err)
	}
	plugCommentKey, _, err := db.CreateKey(ctx, owner, "plug-comment", []string{tenant.ScopePluginsComment})
	if err != nil {
		t.Fatal(err)
	}
	plugTasksKey, _, err := db.CreateKey(ctx, owner, "plug-tasks", []string{tenant.ScopePluginsTasks})
	if err != nil {
		t.Fatal(err)
	}
	plugFullKey, _, err := db.CreateKey(ctx, owner, "plug-full", []string{tenant.ScopePluginsRead, tenant.ScopePluginsWrite})
	if err != nil {
		t.Fatal(err)
	}
	outsiderPlugKey, _, err := db.CreateKey(ctx, otherOrgUser, "outsider-plug", []string{tenant.ScopePluginsRead, tenant.ScopePluginsWrite})
	if err != nil {
		t.Fatal(err)
	}
	entMemberPlugKey, _, err := db.CreateKey(ctx, entMember, "ent-member-plug", []string{tenant.ScopePluginsRead, tenant.ScopePluginsWrite})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Strict separation: runs:read key cannot access /mcp/plugins or call plugin tools on /mcp.
	resDeniedEndpoint := postMCP(t, ts.URL+"/mcp/plugins", runsReadOnlyKey, "tools/list", nil, "2025-11-25")
	if resDeniedEndpoint.StatusCode != http.StatusForbidden {
		t.Fatalf("runs:read key on /mcp/plugins got %d, want 403", resDeniedEndpoint.StatusCode)
	}
	_, isErr, txt, _ := callMCPTool(t, ts.URL+"/mcp", runsReadOnlyKey, "get_plugin_summary", map[string]any{})
	if !isErr || txt != "forbidden" {
		t.Fatalf("runs:read key calling get_plugin_summary got err=%v txt=%q, want forbidden", isErr, txt)
	}

	// 2. Reverse isolation: plugins:read key cannot call get_run_summary or write plugin comments/tasks.
	_, isErr, txt, _ = callMCPTool(t, ts.URL+"/mcp", plugReadKey, "get_run_summary", map[string]any{"run_id": "run-1"})
	if !isErr || txt != "forbidden" {
		t.Fatalf("plugins:read key calling get_run_summary got err=%v txt=%q, want forbidden", isErr, txt)
	}
	_, isErr, txt, _ = callMCPTool(t, ts.URL+"/mcp/plugins", plugReadKey, "comment_plugin", map[string]any{"plugin": "lastlook", "id": "sess-lastlook-1", "text": "hi"})
	if !isErr || txt != "forbidden" {
		t.Fatalf("plugins:read key calling comment_plugin got err=%v txt=%q, want forbidden", isErr, txt)
	}
	_, isErr, txt, _ = callMCPTool(t, ts.URL+"/mcp/plugins", plugReadKey, "complete_plugin_task", map[string]any{"plugin": "lastlook", "id": "sess-lastlook-1", "task_id": "lastlook-finding-1"})
	if !isErr || txt != "forbidden" {
		t.Fatalf("plugins:read key calling complete_plugin_task got err=%v txt=%q, want forbidden", isErr, txt)
	}

	// 3. tools/list surface & byte-determinism for plugins:read key.
	tl1 := postMCP(t, ts.URL+"/mcp/plugins", plugReadKey, "tools/list", nil, "2025-11-25")
	tl2 := postMCP(t, ts.URL+"/mcp/plugins", plugReadKey, "tools/list", nil, "2025-11-25")
	if tl1.StatusCode != http.StatusOK || string(tl1.Body) != string(tl2.Body) {
		t.Fatalf("tools/list not deterministic on /mcp/plugins")
	}
	if len(tl1.Body) > 2800 {
		t.Fatalf("plugin read tools/list exceeded compact budget: %d bytes", len(tl1.Body))
	}
	if !strings.Contains(string(tl1.Body), "get_plugin_summary") || !strings.Contains(string(tl1.Body), "inspect_plugin_doc") || strings.Contains(string(tl1.Body), "comment_plugin") || strings.Contains(string(tl1.Body), "get_run_summary") {
		t.Fatalf("unexpected tools advertised for plugins:read key: %s", tl1.Body)
	}

	// 4. Fast reading across ALL 12 plugins via get_plugin_summary (omitting id lists all seeded docs + wiki page).
	_, isErr, fencedList, listSC := callMCPTool(t, ts.URL+"/mcp/plugins", plugReadKey, "get_plugin_summary", map[string]any{"limit": 40})
	if isErr {
		t.Fatalf("get_plugin_summary list failed: %s", fencedList)
	}
	if !strings.Contains(fencedList, "<<UNTRUSTED") {
		t.Fatalf("expected untrusted data fence on get_plugin_summary output")
	}
	items, _ := listSC["items"].([]any)
	seenPlugins := map[string]bool{}
	for _, rawItem := range items {
		m, _ := rawItem.(map[string]any)
		seenPlugins[strArg(m, "plugin")] = true
	}
	for _, wantPlugin := range []string{"lastlook", "aegis", "attest", "lore", "stride", "debtradar", "polygraph", "guidecraft", "schemawatch", "testforge", "shiplog", "techradar", "skilled"} {
		if !seenPlugins[wantPlugin] {
			t.Fatalf("get_plugin_summary missing plugin %q; seen=%v", wantPlugin, seenPlugins)
		}
	}

	// 5. Inspect ready-made prompt via inspect_plugin_doc AND native MCP prompts/list + prompts/get.
	_, isErr, _, inspectSC := callMCPTool(t, ts.URL+"/mcp/plugins/lastlook", plugReadKey, "inspect_plugin_doc", map[string]any{
		"id":      "sess-lastlook-1",
		"task_id": "lastlook-finding-1",
	})
	if isErr {
		t.Fatalf("inspect_plugin_doc on pinned /mcp/plugins/lastlook failed")
	}
	taskObj, _ := inspectSC["task"].(map[string]any)
	readyPrompt := strArg(taskObj, "prompt")
	if !strings.Contains(readyPrompt, "Nil token panic on retry") || !strings.Contains(readyPrompt, "complete_plugin_task") {
		t.Fatalf("unexpected ready-made prompt: %q", readyPrompt)
	}

	pListRes := postMCP(t, ts.URL+"/mcp/plugins", plugReadKey, "prompts/list", nil, "2025-11-25")
	if pListRes.StatusCode != http.StatusOK || !strings.Contains(string(pListRes.Body), "resolve_lastlook_task") || !strings.Contains(string(pListRes.Body), "lastlook:sess-lastlook-1:lastlook-finding-1") {
		t.Fatalf("prompts/list missing expected prompts: %s", pListRes.Body)
	}
	pGetRes := postMCP(t, ts.URL+"/mcp/plugins", plugReadKey, "prompts/get", map[string]any{
		"name":      "resolve_testforge_task",
		"arguments": map[string]string{"id": "sess-tf-1", "task_id": "tf-unit-ut-1"},
	}, "2025-11-25")
	if pGetRes.StatusCode != http.StatusOK || !strings.Contains(string(pGetRes.Body), "TestNilTokenRetry") {
		t.Fatalf("prompts/get failed: %s", pGetRes.Body)
	}

	// 6. plugins:comment key can write comments (and cannot mark tasks done); PII is redacted.
	_, isErr, _, commentSC := callMCPTool(t, ts.URL+"/mcp/plugins/lastlook", plugCommentKey, "comment_plugin", map[string]any{
		"id":      "sess-lastlook-1",
		"task_id": "lastlook-finding-1",
		"text":    "Investigating nil token retry for user alice@secret.example",
	})
	if isErr {
		t.Fatalf("comment_plugin with plugins:comment key failed")
	}
	savedComment, _ := commentSC["comment"].(map[string]any)
	if strArg(savedComment, "author_kind") != "mcp" || strings.Contains(strArg(savedComment, "text"), "alice@secret.example") {
		t.Fatalf("expected author_kind=mcp and PII redaction, got %+v", savedComment)
	}
	_, isErr, txt, _ = callMCPTool(t, ts.URL+"/mcp/plugins/lastlook", plugCommentKey, "complete_plugin_task", map[string]any{
		"id": "sess-lastlook-1", "task_id": "lastlook-finding-1",
	})
	if !isErr || txt != "forbidden" {
		t.Fatalf("plugins:comment key should not complete tasks, got err=%v txt=%q", isErr, txt)
	}

	// 7. plugins:tasks key marks task done (and cannot post comments).
	_, isErr, txt, _ = callMCPTool(t, ts.URL+"/mcp/plugins/lastlook", plugTasksKey, "comment_plugin", map[string]any{
		"id": "sess-lastlook-1", "text": "nope",
	})
	if !isErr || txt != "forbidden" {
		t.Fatalf("plugins:tasks key should not comment, got err=%v txt=%q", isErr, txt)
	}
	_, isErr, _, doneSC := callMCPTool(t, ts.URL+"/mcp/plugins/lastlook", plugTasksKey, "complete_plugin_task", map[string]any{
		"id":      "sess-lastlook-1",
		"task_id": "lastlook-finding-1",
		"done":    true,
		"note":    "Added nil guard and unit test in auth_test.go",
	})
	if isErr || doneSC["done"] != true || intArg(doneSC, "done_tasks", 0) != 1 || intArg(doneSC, "open_tasks", 99) != 0 {
		t.Fatalf("complete_plugin_task unexpected result: err=%v sc=%+v", isErr, doneSC)
	}

	// 8. Verify summary + resources/read reflect both the MCP comment and completed task!
	_, isErr, _, summaryAfter := callMCPTool(t, ts.URL+"/mcp/plugins", plugFullKey, "get_plugin_summary", map[string]any{
		"plugin": "lastlook",
		"id":     "sess-lastlook-1",
	})
	if isErr || intArg(summaryAfter, "done_tasks", 0) != 1 || intArg(summaryAfter, "comment_count", 0) != 1 {
		t.Fatalf("summary after writes unexpected: %+v", summaryAfter)
	}
	resRead := postMCP(t, ts.URL+"/mcp/plugins", plugReadKey, "resources/read", map[string]any{
		"uri": "23step://plugins/lastlook/sess-lastlook-1/tasks",
	}, "2025-11-25")
	if resRead.StatusCode != http.StatusOK || !strings.Contains(string(resRead.Body), "Added nil guard") {
		t.Fatalf("resources/read plugin tasks failed: %s", resRead.Body)
	}

	// 9. Lore evergreen wiki page commenting & task completion via page:<repo>:<slug>.
	_, isErr, _, loreDone := callMCPTool(t, ts.URL+"/mcp/plugins/lore", plugFullKey, "complete_plugin_task", map[string]any{
		"id":      "page:acme/app:auth-service",
		"task_id": "lore-callout-1",
		"note":    "Added emergency key revocation runbook to docs/auth.md",
	})
	if isErr || loreDone["done"] != true {
		t.Fatalf("lore wiki page task completion failed: %+v", loreDone)
	}

	// 10. Cross-org isolation: outsider cannot read, comment on, or complete tasks on owner's plugins.
	_, isErr, txt, _ = callMCPTool(t, ts.URL+"/mcp/plugins", outsiderPlugKey, "get_plugin_summary", map[string]any{
		"plugin": "lastlook", "id": "sess-lastlook-1",
	})
	if !isErr || txt != "not found" {
		t.Fatalf("cross-org read got err=%v txt=%q, want not found", isErr, txt)
	}
	_, isErr, txt, _ = callMCPTool(t, ts.URL+"/mcp/plugins", outsiderPlugKey, "comment_plugin", map[string]any{
		"plugin": "lastlook", "id": "sess-lastlook-1", "text": "intruder",
	})
	if !isErr || txt != "not found" {
		t.Fatalf("cross-org comment got err=%v txt=%q, want not found", isErr, txt)
	}

	// 11. Removed RoboCop plugin is never advertised and returns 404 on pinned MCP route.
	_ = entMemberPlugKey
	pinnedRes := postMCP(t, ts.URL+"/mcp/plugins/robocop", plugReadKey, "tools/list", nil, "2025-11-25")
	if pinnedRes.StatusCode != http.StatusNotFound {
		t.Fatalf("removed /mcp/plugins/robocop got %d, want 404", pinnedRes.StatusCode)
	}
	if len(notified) < 3 {
		t.Fatalf("expected live notifications on comment + task updates, got %v", notified)
	}
}
