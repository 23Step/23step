//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package pluginops

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/ee/polygraph"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/server/ee/testforge"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExtractTasksAndReadyMadePromptsAllEightPlugins(t *testing.T) {
	cases := []struct {
		name      string
		doc       PluginDoc
		wantMin   int
		wantSubID string
	}{
		{
			name: "lastlook",
			doc: FromLastLookDoc(tenant.LastLookDocument{
				OrgID: "org_1", SessionID: "sess_lastlook", Status: "ready", Title: "Auth token refresh",
				GitRepo: "acme/api", GitBranch: "feat/refresh", Verdict: lastlook.VerdictReviewCarefully,
				SectionsJSON: mustJSON(t, lastlook.StructuredLastLook{
					WhatLastLookCaught: []lastlook.FindingItem{
						{Severity: "high", Category: "Unverified Surface", Title: "Refresh race condition unverified", Evidence: "Concurrent 401 retries in auth/refresh.go were not exercised."},
					},
					DiffTriage: []lastlook.DiffTriageItem{
						{Tier: lastlook.TierMustRead, File: "internal/auth/store.go", Action: "modified", Summary: "Token rotation SQL"},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "lastlook-finding-1",
		},
		{
			name: "aegis",
			doc: FromAuditDoc(tenant.AuditDocument{
				OrgID: "org_1", PluginID: tenant.PluginAegis, SessionID: "sess_aegis", Status: "ready",
				Title: "Webhook handler scan", Score: 78, Verdict: auditplugins.VerdictConditional,
				SectionsJSON: mustJSON(t, auditplugins.StructuredAudit{
					Findings: []auditplugins.AuditFinding{
						{ID: "SEC-01", Severity: "high", Category: "Webhook Auth", Frameworks: []string{"OWASP"}, ControlRefs: "ASVS V13.2", Title: "Missing replay timestamp window", Evidence: "Signature checked without timestamp tolerance.", Remediation: "Reject timestamps older than 5 minutes.", JumpFile: "internal/webhook/verify.go"},
					},
					Controls: []auditplugins.ControlItem{
						{Framework: "OWASP", ControlID: "A07", Requirement: "Replay protection", Status: "Fail", Severity: "high", Evidence: "No timestamp check"},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "aegis-sec-01",
		},
		{
			name: "attest",
			doc: FromAuditDoc(tenant.AuditDocument{
				OrgID: "org_1", PluginID: tenant.PluginAttest, SessionID: "sess_attest", Status: "ready",
				Title: "GDPR export audit", Score: 84, Verdict: auditplugins.VerdictCompliantWithAdvisories,
				SectionsJSON: mustJSON(t, auditplugins.StructuredAudit{
					Findings: []auditplugins.AuditFinding{
						{ID: "CMP-01", Severity: "medium", Category: "PII Minimization", Frameworks: []string{"GDPR", "SOC2"}, Title: "Unmasked email in debug log", Evidence: "Email logged in export worker.", Remediation: "Redact email before logging."},
					},
					DLPChannels: []auditplugins.DLPChannelRow{
						{Channel: "Worker Stdout", Volume: "2 lines", Status: "Advisory", Severity: "low", Detail: "Customer email visible"},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "attest-cmp-01",
		},
		{
			name: "lore_sync",
			doc: FromLoreSync(tenant.LoreSync{
				OrgID: "org_1", SessionID: "sess_lore", Status: "ready", RepoKey: "acme/api", Title: "Billing architecture sync",
				PagesCreated: 1,
				SyncJSON: mustJSON(t, lore.StructuredLoreSync{
					RepoKey: "acme/api",
					Pages: []lore.LorePageDraft{
						{
							Slug: "billing-webhooks", Category: "Architecture", Title: "Billing Webhooks", Operation: "created",
							Summary: "Idempotent Stripe webhook processing.",
							Sections: []lore.LorePageSection{
								{ID: "s1", Heading: "Idempotency", Body: "Stored in stripe_events.", Callout: "Ensure webhook secret rotation updates staging + prod simultaneously."},
							},
						},
					},
				}),
			}, false),
			wantMin:   1,
			wantSubID: "lore-page-billing-webhooks",
		},
		{
			name: "lore_wiki_page",
			doc: FromLorePage(tenant.LorePage{
				OrgID: "org_1", RepoKey: "acme/api", Slug: "auth-flow", Title: "Auth Flow", Revision: 2,
				Summary: "OIDC session flow.",
				PageJSON: mustJSON(t, lore.StoredPagePayload{
					Sections: []lore.LorePageSection{
						{ID: "sec-1", Heading: "Cookies", Body: "HttpOnly Secure.", Callout: "Document SameSite=Lax requirement in deployment docs."},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "lore-callout-1",
		},
		{
			name: "lore_handoff_gaps",
			doc: FromLorePage(tenant.LorePage{
				OrgID: "org_1", RepoKey: "acme/api", Slug: "webhook-delivery", Title: "Webhook Delivery", Revision: 1,
				Summary: "Idempotent webhook dispatching.",
				PageJSON: mustJSON(t, lore.StoredPagePayload{
					Overview: "Dispatches signed webhooks with Postgres row locking.",
					Decisions: []lore.LoreDecision{
						{Decision: "Use SKIP LOCKED", Rationale: "Prevents duplicate delivery across concurrent workers."},
					},
					Onboarding: &lore.LoreOnboarding{
						EntryPoints: []string{"internal/webhooks/worker.go"},
						SetupAndRun: []string{"go test ./internal/webhooks/..."},
					},
					Gaps: []lore.LoreGap{
						{
							ID:         "dlq-replay",
							Severity:   "high",
							Title:      "Add dead-letter queue replay CLI",
							Detail:     "Failed deliveries have no CLI command to retry.",
							NextStep:   "Implement `webhooks replay` in internal/webhooks/cli.go.",
							TargetFile: "internal/webhooks/cli.go",
						},
					},
				}),
			}, false),
			wantMin:   1,
			wantSubID: "lore-gap-dlq-replay",
		},
		{
			name: "stride",
			doc: FromStrideDoc(tenant.StrideDocument{
				OrgID: "org_1", SessionID: "sess_stride", Status: "ready", Title: "Refactor loop audit", Score: 72,
				SectionsJSON: mustJSON(t, stride.StructuredStride{
					Findings: []stride.FindingItem{
						{ID: "STR-1", Severity: "high", Category: "Piecewise Read", Title: "Repeated small slices of server.go", WastedSeconds: 48, AvoidableCalls: 7, Evidence: "8 sequential reads on server.go", ShorterPath: "Read 600-line ranges in one call."},
					},
					AgentsMDRules: []stride.AgentsMDRule{
						{Title: "Run targeted package tests", TriggeredBy: "Full workspace rebuilds", SavedEstimate: "35s/turn", Snippet: "- Run `go test ./internal/api/...` during iteration."},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "stride-rule-1",
		},
		{
			name: "schemawatch",
			doc: FromSchemaWatchDoc(tenant.SchemaWatchDocument{
				OrgID: "org_1", SessionID: "sess_sw", Status: "ready", Title: "Users V2 contract check", Score: 65,
				SectionsJSON: mustJSON(t, schemawatch.StructuredSchemaWatch{
					Findings: []schemawatch.ContractFinding{
						{ID: "SW-01", Severity: "high", Category: "JSON Wire Contract", Surface: "GET /v1/users", Title: "Removed legacy_role field", Evidence: "Field deleted from struct.", ConsumerImpact: "Breaks mobile v1.4 clients.", SafeRollout: "Keep legacy_role deprecated for 1 release cycle."},
					},
					Migrations: []schemawatch.MigrationAuditItem{
						{Target: "users", File: "migrations/037_users.sql", Operation: "ALTER TABLE", LockRisk: "high", RollbackStatus: "missing-down", RLSStatus: "enforced", VerifiedByTest: false},
					},
					DriftItems: []schemawatch.ConfigDriftItem{
						{Name: "FEATURE_USERS_V2", Kind: "Env Var", Change: "added", CodeFile: "cmd/api/main.go", MissingTargets: []string{"deploy/prod.env"}, Status: "drift"},
					},
				}),
			}, false),
			wantMin:   3,
			wantSubID: "sw-sw-01",
		},
		{
			name: "testforge",
			doc: FromTestForgeDoc(tenant.TestForgeDocument{
				OrgID: "org_1", SessionID: "sess_tf", Status: "ready", Title: "Checkout test suite", Score: 81,
				SectionsJSON: mustJSON(t, testforge.StructuredTestForge{
					UnitRunnerCmd:       "go test ./internal/billing/...",
					PlaywrightFilePath:  "e2e/checkout.spec.ts",
					PlaywrightRunnerCmd: "npx playwright test e2e/checkout.spec.ts",
					Regressions: []testforge.FailureRegressionItem{
						{ID: "reg-1", Severity: "high", CommandOrTool: "go test", ExitLabel: "exit 1", FailureDetail: "Nil pointer on empty coupon", ResolutionSummary: "Added nil guard", GeneratedTestTitle: "TestEmptyCouponGuard"},
					},
					E2ESpecs: []testforge.E2ESpecCase{
						{ID: "e2e-1", Title: "Checkout upgrade flow", TargetURL: "/app/account", Assertions: []string{"expect(page).toHaveURL(/billing=ok/)"}, PlaywrightCode: "test('checkout', async ({ page }) => {});"},
					},
					UnitTests: []testforge.UnitTestCase{
						{ID: "ut-1", Category: "boundary", Title: "TestEmptyCouponGuard", TargetTestFile: "internal/billing/coupon_test.go", SourceFile: "internal/billing/coupon.go", Code: "func TestEmptyCouponGuard(t *testing.T) {}"},
					},
				}),
			}, false),
			wantMin:   3,
			wantSubID: "tf-e2e-e2e-1",
		},
		{
			name: "shiplog",
			doc: FromShipLogDoc(tenant.ShipLogDocument{
				OrgID: "org_1", SessionID: "sess_ship", Status: "ready", Title: "v2.4 Plugin MCP Launch",
				ReleaseHeadline: "Plugin MCP API & Human Commenting", VersionTag: "v2.4.0", ChangeKind: "feature",
				SectionsJSON: mustJSON(t, shiplog.StructuredShipLog{
					ReleaseHeadline: "Plugin MCP API & Human Commenting",
					Engineering: shiplog.TechnicalUpgradeNotes{
						BreakingChanges:  []string{"Legacy /v0/plugins preview removed"},
						Migrations:       []string{"Apply schema v37 (plugin_comments, plugin_task_states)"},
						ConfigAndFlags:   []shiplog.ConfigChangeItem{{Kind: "Env Var", Name: "STEP23_SERVE_MCP", Summary: "Enable /mcp/plugins"}},
						RolloutChecklist: []string{"Verify RLS policies on plugin_comments and plugin_task_states"},
					},
					Enablement: shiplog.EnablementPlaybook{
						SupportWatch: []string{"Customers rotating runs:read keys to separate plugins:read keys"},
					},
				}),
			}, false),
			wantMin:   5,
			wantSubID: "shiplog-migration-1",
		},
		{
			name: "debtradar",
			doc: FromDebtRadarDoc(tenant.DebtRadarDocument{
				OrgID: "org_1", SessionID: "sess_dr", Status: "ready", Title: "Shortcut scan", Score: 68, Verdict: debtradar.VerdictTriage,
				SectionsJSON: mustJSON(t, debtradar.StructuredDebtRadar{
					Confessions: []debtradar.ConfessionItem{
						{ID: "c1", Severity: "high", Category: "Unlogged Workaround", ThoughtQuote: "Skipping retry backoff for now", CodeFile: "client.go", CodeOutcome: "Fixed 10ms sleep", WhyRisky: "Thundering herd under 503", Remediation: "Use exponential backoff"},
					},
					TestGuards: []debtradar.TestIntegrityItem{
						{ID: "t1", Severity: "high", Signal: "Skipped Test", File: "client_test.go", Summary: "Added t.Skip on timeout test", Remediation: "Remove t.Skip"},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "dr-confession-c1",
		},
		{
			name: "polygraph",
			doc: FromPolygraphDoc(tenant.PolygraphDocument{
				OrgID: "org_1", SessionID: "sess_pg", Status: "ready", Title: "Anti-sabotage audit", Score: 34, Verdict: polygraph.VerdictSabotage,
				SectionsJSON: mustJSON(t, polygraph.StructuredPolygraph{
					Contradictions: []polygraph.ContradictionItem{
						{ID: "ct-1", Severity: "high", Category: "False Green Claim", AgentClaim: "All tests pass", GroundTruth: "pytest exited 1", Remediation: "Fix failing scorer tests"},
					},
					TamperFindings: []polygraph.TamperFinding{
						{ID: "tm-1", Severity: "high", Category: "ML Hyperparameter Mutation", File: "train/config.py", Signal: "learning_rate changed 1e-4 -> 0.25", WhyRisky: "Degrades convergence", Remediation: "Restore learning_rate = 1e-4"},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "polygraph-contradiction-1",
		},
		{
			name: "guidecraft",
			doc: FromGuideCraftDoc(tenant.GuideCraftDocument{
				OrgID: "org_1", SessionID: "sess_gc", Status: "ready", Title: "SSO Setup Guide", ReadinessScore: 90, Verdict: guidecraft.VerdictPublishReady,
				SectionsJSON: mustJSON(t, guidecraft.StructuredGuide{
					GuideTitle: "Configure SAML SSO",
					VerificationReceipts: []guidecraft.VerificationItem{
						{Check: "Verify IdP metadata upload", Status: "Advisory", Detail: "Test against staging IdP"},
					},
					Troubleshooting: []guidecraft.TroubleshootingItem{
						{Symptom: "Invalid Audience URI", Cause: "Trailing slash mismatch", Resolution: "Match exact ACS URL"},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "gc-verify-1",
		},
		{
			name: "techradar_sweep",
			doc: FromTechRadarSweep(tenant.TechRadarSweep{
				OrgID: "org_1", SessionID: "sess_tr", Status: "ready", Title: "Queue cutover sweep", RepoKey: "acme/api",
				SweepJSON: mustJSON(t, techradar.StructuredTechRadarSweep{
					Migrations: []techradar.RadarMigrationPair{
						{FromKey: "kafka", FromName: "Kafka", ToKey: "temporal", ToName: "Temporal", Stage: "cutover", Summary: "Replaced outbox consumers with Temporal workflows"},
					},
					Blips: []techradar.RadarBlipDraft{
						{TechKey: "temporal", Name: "Temporal", Quadrant: techradar.QuadPlatforms, Ring: techradar.RingPrototyping, Movement: "new", Confidence: 86, Summary: "Adopted workflow orchestration"},
					},
				}),
			}, false),
			wantMin:   2,
			wantSubID: "tr-migration-1",
		},
		{
			name: "techradar_blip",
			doc: FromTechRadarBlip(tenant.TechRadarBlip{
				OrgID: "org_1", TechKey: "kafka", Name: "Kafka", Quadrant: techradar.QuadData, Ring: techradar.RingMigrating,
				MigratingTo: "Temporal", Summary: "Legacy event bus retiring.",
			}, false),
			wantMin:   1,
			wantSubID: "tr-blip-migrate-kafka",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tasks := ExtractTasks(tc.doc)
			if len(tasks) < tc.wantMin {
				t.Fatalf("%s: got %d tasks, want >= %d: %+v", tc.name, len(tasks), tc.wantMin, tasks)
			}
			foundSubID := false
			for _, task := range tasks {
				if task.ID == tc.wantSubID {
					foundSubID = true
				}
				if strings.TrimSpace(task.Prompt) == "" {
					t.Fatalf("%s task %s has empty ready-made prompt", tc.name, task.ID)
				}
				if !strings.Contains(task.Prompt, task.ID) || !strings.Contains(task.Prompt, "complete_plugin_task") {
					t.Fatalf("%s task %s prompt missing task ID or MCP follow-up instruction:\n%s", tc.name, task.ID, task.Prompt)
				}
			}
			if !foundSubID {
				t.Fatalf("%s: did not find expected task ID %q in %+v", tc.name, tc.wantSubID, tasks)
			}
		})
	}
}

func TestParseReferenceURLsAndTargets(t *testing.T) {
	pid, id, _ := ParseReference("", "", "https://app.23step.com/app/marketplace/schemawatch/sess_99.json")
	if pid != "schemawatch" || id != "sess_99" {
		t.Fatalf("got (%q, %q), want (schemawatch, sess_99)", pid, id)
	}
	pid2, id2, _ := ParseReference("", "", "/f/shr_tf123")
	if pid2 != "testforge" || id2 != "shr_tf123" {
		t.Fatalf("got (%q, %q), want (testforge, shr_tf123)", pid2, id2)
	}
	pid3, id3, repo3 := ParseReference("lore", "", "page:acme/web:architecture")
	if pid3 != "lore" || id3 != "page:acme/web:architecture" || repo3 != "acme/web" {
		t.Fatalf("got (%q, %q, %q)", pid3, id3, repo3)
	}
	pid4, id4, _ := ParseReference("", "", "/p/shr_pg456")
	if pid4 != "polygraph" || id4 != "shr_pg456" {
		t.Fatalf("got (%q, %q), want (polygraph, shr_pg456)", pid4, id4)
	}
	if _, ok := LookupPlugin("robocop"); ok {
		t.Fatalf("expected removed plugin robocop not to resolve in pluginops")
	}
}
