package billing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	PluginBundle       = "bundle"
	PluginLastLook        = "lastlook"
	PluginAegis        = "aegis"
	PluginShipLog      = "shiplog"
	PluginPRSync        = "pr-sync"
	PluginCodeStampSlug = "codestamp"
	PluginADRSlug       = "adr"

	// Legacy / folded plugin IDs kept as constants so historical DB rows and internal
	// sub-tools remain addressable without breaking existing references.
	PluginLore        = "lore"
	PluginStride      = "stride"
	PluginAttest      = "attest"
	PluginSchemaWatch = "schemawatch"
	PluginTestForge   = "testforge"
	PluginDebtRadar   = "debtradar"
	PluginPolygraph   = "polygraph"
	PluginGuideCraft  = "guidecraft"
	PluginTechRadar   = "techradar"
	PluginSkilled     = "skilled"

	PluginTierFree    = "free"
	PluginTierStarter = "starter"
	PluginTierGrowth  = "growth"
	PluginTierScale   = "scale"

	MonthlyFreePluginDocs = 5
	StarterMonthlyDocs    = 150
	GrowthMonthlyDocs     = 500
	ScaleMonthlyDocs      = 1500

	// Legacy meter constants retained for compile compatibility; metered overages are retired.
	DefaultLastLookMeterEvent       = "step23_plugin_lastlook_doc"
	DefaultLoreMeterEvent        = "step23_plugin_lore_sync"
	DefaultStrideMeterEvent      = "step23_plugin_stride_audit"
	DefaultAegisMeterEvent       = "step23_plugin_aegis_scan"
	DefaultAttestMeterEvent      = "step23_plugin_attest_doc"
	DefaultSchemaWatchMeterEvent = "step23_plugin_schemawatch_check"
	DefaultTestForgeMeterEvent   = "step23_plugin_testforge_suite"
	DefaultDebtRadarMeterEvent   = "step23_plugin_debtradar_scan"
	DefaultGuideCraftMeterEvent  = "step23_plugin_guidecraft_guide"
	DefaultShipLogMeterEvent     = "step23_plugin_shiplog_release"
	DefaultTechRadarMeterEvent   = "step23_plugin_techradar_sweep"
	DefaultSkilledMeterEvent     = "step23_plugin_skilled_skill"
)

// PluginTier describes one flat monthly subscription tier (Starter, Growth, or Scale)
// for a Session Marketplace suite or bundle. There are no metered on-demand overages.
type PluginTier struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	MonthlyUSD          int    `json:"monthly_usd"`
	IncludedMonthlyDocs int    `json:"included_monthly_docs"`
	StripePriceID       string `json:"stripe_price_id,omitempty"`
}

// PluginSpec describes an installable Session Marketplace add-on suite, bundle, or included plugin.
type PluginSpec struct {
	ID                   string       `json:"id"`
	Name                 string       `json:"name"`
	Icon                 string       `json:"icon,omitempty"`
	Tone                 string       `json:"tone,omitempty"`
	Publisher            string       `json:"publisher,omitempty"`
	Badge                string       `json:"badge"`
	Category             string       `json:"category"`
	ParentSuiteID        string       `json:"parent_suite_id,omitempty"`
	Tagline              string       `json:"tagline"`
	Description          string       `json:"description"`
	UseCases             []string     `json:"use_cases,omitempty"`
	Highlights           []string     `json:"highlights"`
	Featured             bool         `json:"featured,omitempty"`
	Available            bool         `json:"available"`
	Free                 bool         `json:"free,omitempty"`
	PaidPlanOnly         bool         `json:"paid_plan_only,omitempty"`
	IncludedInPlan       bool         `json:"included_in_plan,omitempty"`
	EnterpriseOnly       bool         `json:"enterprise_only,omitempty"`
	EnterpriseAdminOnly  bool         `json:"enterprise_admin_only,omitempty"`
	OnDemandOnly         bool         `json:"on_demand_only,omitempty"`
	CreditCost           int          `json:"credit_cost,omitempty"`
	IsBundle             bool         `json:"is_bundle,omitempty"`
	BundledPlugins       []string     `json:"bundled_plugins,omitempty"`
	ConsolidatedFrom     []string     `json:"consolidated_from,omitempty"`
	MonthlyFreeDocs      int          `json:"monthly_free_docs"`
	MonthlyUSD           int          `json:"monthly_usd"`
	IncludedMonthlyDocs  int          `json:"included_monthly_docs"`
	OverageCents         int          `json:"overage_cents"`
	UnitLabel            string       `json:"unit_label"`
	Tiers                []PluginTier `json:"tiers,omitempty"`
	TemporalWorkflow     string       `json:"temporal_workflow"`
	TemporalTaskQueue    string       `json:"temporal_task_queue"`
	RetentionDays        int          `json:"retention_days"`
	StripePriceID        string       `json:"stripe_price_id,omitempty"`
	StripeOveragePriceID string       `json:"stripe_overage_price_id,omitempty"`
	StripeMeterEvent     string       `json:"stripe_meter_event,omitempty"`
}

// IsFirstParty reports whether this plugin is built by 23step and covered by
// the organization's base plan (free, paid plans, shared monthly AI credits, or
// Enterprise Governance) rather than a separate per-plugin Stripe subscription.
func (s PluginSpec) IsFirstParty() bool {
	return s.Free || s.IncludedInPlan || s.PaidPlanOnly || s.EnterpriseOnly
}

// IncludedPlugins returns all child plugin IDs unlocked when this bundle or suite is active
// (excluding the bundle ID itself).
func (c PluginCatalog) IncludedPlugins(spec PluginSpec) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" || id == PluginBundle || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	if spec.IsBundle {
		for _, suiteID := range spec.BundledPlugins {
			add(suiteID)
			if childSuite, ok := c.Get(suiteID); ok {
				for _, subID := range childSuite.ConsolidatedFrom {
					add(subID)
				}
			}
		}
		return out
	}
	for _, subID := range spec.ConsolidatedFrom {
		add(subID)
	}
	return out
}

// Tier looks up a tier by ID ("starter", "growth", "scale"), defaulting empty to "starter".
func (s PluginSpec) Tier(tierID string) (PluginTier, bool) {
	want := strings.ToLower(strings.TrimSpace(tierID))
	if want == "" {
		want = PluginTierStarter
	}
	for _, t := range s.Tiers {
		if strings.EqualFold(t.ID, want) {
			return t, true
		}
	}
	return PluginTier{}, false
}

// NextTier returns the next upgrade tier above currentTierID ("free" -> "starter" -> "growth" -> "scale").
func (s PluginSpec) NextTier(currentTierID string) (PluginTier, bool) {
	switch strings.ToLower(strings.TrimSpace(currentTierID)) {
	case "", PluginTierFree:
		return s.Tier(PluginTierStarter)
	case PluginTierStarter:
		return s.Tier(PluginTierGrowth)
	case PluginTierGrowth:
		return s.Tier(PluginTierScale)
	default:
		return PluginTier{}, false
	}
}

// TierForDocs infers the tier ID from a subscription status and included monthly doc limit.
func TierForDocs(status string, includedDocs int) string {
	if strings.EqualFold(strings.TrimSpace(status), "free_tier") {
		return PluginTierFree
	}
	switch {
	case includedDocs >= ScaleMonthlyDocs:
		return PluginTierScale
	case includedDocs >= GrowthMonthlyDocs:
		return PluginTierGrowth
	default:
		return PluginTierStarter
	}
}

// PluginPrices holds configured Stripe recurring price IDs across Starter, Growth, and Scale tiers.
type PluginPrices struct {
	LastLook        string
	LastLookGrowth  string
	LastLookScale   string
	LastLookOverage string
	LastLookMeter   string

	Aegis        string
	AegisGrowth  string
	AegisScale   string
	AegisOverage string
	AegisMeter   string

	ShipLog        string
	ShipLogGrowth  string
	ShipLogScale   string
	ShipLogOverage string
	ShipLogMeter   string

	Bundle       string
	BundleGrowth string
	BundleScale  string

	// Legacy fields accepted for compile compatibility with existing callers/tests.
	Lore, LoreOverage, LoreMeter                      string
	Stride, StrideOverage, StrideMeter                string
	Attest, AttestOverage, AttestMeter                string
	SchemaWatch, SchemaWatchOverage, SchemaWatchMeter string
	TestForge, TestForgeOverage, TestForgeMeter       string
	DebtRadar, DebtRadarOverage, DebtRadarMeter       string
	GuideCraft, GuideCraftOverage, GuideCraftMeter    string
	TechRadar, TechRadarOverage, TechRadarMeter       string
}

// PluginCatalog indexes Session Marketplace suites and bundles in display order,
// while retaining legacy plugin specs for backward-compatible webhook, account, and deep-link resolution.
type PluginCatalog struct {
	Plugins map[string]PluginSpec
	legacy  map[string]PluginSpec
	order   []string
}

func NewPluginCatalog(_ PluginPrices) PluginCatalog {
	specs := []PluginSpec{
		{
			ID:             PluginBundle,
			Name:           "All-Access Suite Bundle",
			Icon:           "✦",
			Tone:           "bundle",
			Publisher:      "Built by 23step",
			Badge:          "Included in Plan",
			Category:       "Bundle",
			Featured:       true,
			Available:      true,
			IncludedInPlan: true,
			CreditCost:     1,
			IsBundle:       true,
			BundledPlugins: []string{
				PluginLastLook,
				PluginAegis,
				PluginShipLog,
			},
			Tagline:     "Enable all 3 core suites and every self-serve 23step plugin—Code Review, Security, and Docs & Intelligence—using your plan's shared monthly AI credits.",
			Description: "Built by 23step. Enables all self-serve Session Marketplace plugins across LastLook, Aegis, and ShipLog in one click—powered by your plan's shared monthly AI credit pool (Free 20 · Pro 150 · Team 600 · Enterprise unlimited) with zero per-plugin paywalls.",
			UseCases: []string{
				"Unified PR & quality gate — LastLook merge review, 0–100 Review Score, DebtRadar shortcuts, SchemaWatch breaking API/SQL guards, Stride efficiency, and TestForge specs.",
				"Security & compliance coverage — Aegis AppSec scans (and Attest custody packages on Enterprise Governance) across OWASP ASVS, SOC 2 Type II, GDPR, and ISO 27001:2022.",
				"Automated release, docs & sonar — ShipLog changelogs, GuideCraft visual walkthroughs, on-demand ADR decision records, and TechRadar technology sonar.",
			},
			Highlights: []string{
				"1-click enable",
				"Shared AI credits · Zero overages",
			},
			UnitLabel:         "analysis",
			TemporalWorkflow:  "step23.plugin.bundle.v1",
			TemporalTaskQueue: "step23-marketplace-v1",
			RetentionDays:     7,
		},
		{
			ID:             PluginLastLook,
			Name:           "LastLook",
			Icon:           "✦",
			Tone:           "review",
			Publisher:      "Built by 23step",
			Badge:          "Included · 1 cr",
			Category:       "Review & Quality",
			Available:      true,
			IncludedInPlan: true,
			CreditCost:     1,
			ConsolidatedFrom: []string{
				PluginDebtRadar,
				PluginSchemaWatch,
				PluginStride,
				PluginTestForge,
			},
			Tagline:     "One last look before merge — 0–100 Review Score, merge verdict, breaking-contract checks, shortcut detection, and must-read file diffs.",
			Description: "LastLook is built by 23step and included in every plan via shared monthly AI credits (1 credit per review). It produces a calibrated 0–100 Review Score, merge verdict backed by deterministic command outcomes, breaking API & SQL checks, shortcut detection, and must-read file diffs—plus your first 5 pushed or PR sessions auto-run LastLook free.",
			UseCases: []string{
				"Pull request & merge triage — calibrated 0–100 Review Score, merge verdict backed by deterministic command outcomes, and must-read file diffs.",
				"Hidden risk & regression checks — catch silent workarounds confessed in agent reasoning, skipped tests, weakened assertions, linter suppressions, and files re-edited across retries.",
				"Breaking API & migration guard — flag removed HTTP routes, renamed JSON wire fields, locking SQL migrations, and newly introduced environment variables.",
				"Team handoffs & engineering records — share copy-ready Markdown with visual proof in pull requests, incident reviews, or async team updates.",
			},
			Highlights: []string{
				"1 AI credit / review",
				"First 5 pushed/PR sessions free",
				"0–100 Review Score + Merge Verdict",
				"Breaking & Shortcut Guard",
			},
			UnitLabel:         "review",
			TemporalWorkflow:  "step23.plugin.lastlook.v1",
			TemporalTaskQueue: "step23-marketplace-v1",
			RetentionDays:     7,
		},
		{
			ID:               PluginAegis,
			Name:             "Aegis",
			Icon:             "🛡",
			Tone:             "security",
			Publisher:        "Built by 23step",
			Badge:            "Included · 2 cr",
			Category:         "Security & Compliance",
			Available:        true,
			IncludedInPlan:   true,
			CreditCost:       2,
			ConsolidatedFrom: []string{PluginPolygraph, PluginAttest},
			Tagline:          "Application security scan, secret & command guard, and OWASP ASVS, SOC 2 Type II, GDPR & ISO 27001:2022 control matrix.",
			Description:      "Aegis is built by 23step. Included in every plan using shared monthly AI credits—producing calibrated 0–100 Security & Compliance Scores across OWASP ASVS, SOC 2 Type II, GDPR, and ISO 27001:2022 with zero-leak credential redaction. Enterprise Governance plans also unlock Attest compliance custody packages.",
			UseCases: []string{
				"Pre-merge AppSec & compliance gate — score every coding session (0–100) with Pass, Advisory, Fail, and honest Not-assessed controls across OWASP ASVS, SOC 2 Type II, GDPR, and ISO 27001:2022.",
				"Zero-leak credential guard — detect AWS, Stripe, Anthropic, OpenAI, GitHub, Slack, Google, JWT, and URL credentials across prompts, diffs, and commands with automatic redaction markers.",
				"Privileged command & SQL/authz triage — flag force-pushes, --no-verify hook bypasses, destructive SQL, credential-file reads, and unparameterized SQL queries with step links.",
				"Auditor-ready custody export — generate Attest evidence packages with baked pixel PII redaction and verifiable SHA-256 session fingerprints on Enterprise Governance.",
			},
			Highlights: []string{
				"2 AI credits / scan",
				"OWASP ASVS · SOC 2 · GDPR · ISO 27001:2022",
				"0–100 Security Score",
				"Zero-leak credential guard",
			},
			UnitLabel:         "scan",
			TemporalWorkflow:  "step23.plugin.aegis.v1",
			TemporalTaskQueue: "step23-marketplace-v1",
			RetentionDays:     7,
		},
		{
			ID:               PluginShipLog,
			Name:             "ShipLog",
			Icon:             "🚀",
			Tone:             "docs",
			Publisher:        "Built by 23step",
			Badge:            "Included · 1 cr",
			Category:         "Docs & Intelligence",
			Available:        true,
			IncludedInPlan:   true,
			CreditCost:       1,
			ConsolidatedFrom: []string{PluginGuideCraft, PluginLore, PluginTechRadar, PluginSkilled},
			Tagline:          "Turn merged sessions and release windows into customer changelogs, enablement playbooks, and technical upgrade notes.",
			Description:      "ShipLog is built by 23step and included in every plan via shared monthly AI credits (1 credit per release). It turns merged engineering sessions and release windows into jargon-free customer changelogs, internal enablement playbooks, and technical upgrade notes with cleaned visual highlights—shareable without exposing raw runs.",
			UseCases: []string{
				"Customer-facing changelogs — draft clear product updates backed by cleaned visual highlights that can be shared publicly without exposing raw runs.",
				"Technical upgrade notes — inventory SQL migrations, HTTP route changes, environment variables, CLI flags, and verification checks across a release window.",
				"Support & sales enablement — turn shipped changes into crisp launch briefs and before/after summaries for customer-facing teams.",
				"Multi-session release rollups — group completed sessions across a release window into one shareable launch record.",
			},
			Highlights: []string{
				"1 AI credit / release",
				"Customer Changelogs & Upgrade Notes",
				"Multi-Session Release Rollups",
				"Shareable without exposing raw runs",
			},
			UnitLabel:         "release",
			TemporalWorkflow:  "step23.plugin.shiplog.v1",
			TemporalTaskQueue: "step23-marketplace-v1",
			RetentionDays:     7,
		},
		{
			ID:           PluginPRSync,
			Name:         "CodeStamp",
			Icon:         "⇄",
			Tone:         "review",
			Publisher:    "Built by 23step",
			Badge:        "Paid plans",
			Category:     "Workflows",
			Available:    true,
			Free:         false,
			PaidPlanOnly: true,
			Tagline:      "Attaches one live CodeStamp summary card to pull requests and a 23step replay link to commits—included on Pro, Team, and Enterprise plans; requires a 23step account to stamp and view.",
			Description:  "CodeStamp is built by 23step and included on paid Cloud plans (Pro, Team, and Enterprise; 0 AI credits) as well as self-hosted instances. It stamps a single live summary card onto pull and merge requests (linking straight to the step view where signed-in teammates and external reviewers can view completed reports or run any plugin with their own credits) and attaches a single 23step replay link to commits—requiring a 23step account to create and view, and toggleable per org, team, squad, plugin, or individual in Settings.",
			UseCases: []string{
				"Single live CodeStamp card — replace cluttered multi-badge PR footers with one unified live card showing step replay metadata, active plugin scores, and key highlights.",
				"Account-gated replay & plugin runs — clicking the CodeStamp prompts reviewers to sign in with a 23step account to replay the session, switch between completed plugins, or run any plugin with their own AI credits.",
				"Clean commit history & privacy controls — attach a single 23step replay link on commits, choose which active plugins appear inside the CodeStamp, and optionally hide file paths.",
			},
			Highlights: []string{
				"Pro, Team & Enterprise · 0 AI credits",
				"Requires a 23step account to create & view",
				"Single live PR summary card",
				"Per-plugin & privacy controls",
			},
			UnitLabel: "sync",
		},
	}

	m := make(map[string]PluginSpec, len(specs))
	order := make([]string, 0, len(specs))
	for _, s := range specs {
		m[s.ID] = s
		order = append(order, s.ID)
	}

	attestSpec := includedPluginSpec(
		PluginAttest, "Attest", "✓", "security", "Security & Compliance", PluginAegis, "attestation", 2,
		"Generate SOC 2 Type II, GDPR, ISO 27001:2022 & OWASP ASVS compliance attestations with baked pixel PII masking.",
		"Attest is part of the Enterprise Governance Suite. It produces auditor-ready compliance custody packages with framework lens filters, enforced server-side pixel PII redaction on shared screenshots, and SHA-256 session digests.",
		[]string{
			"Multi-framework auditor packages — filter controls live across SOC 2 Type II, GDPR, ISO 27001:2022, and OWASP ASVS.",
			"Enforced pixel PII redaction — automatically bakes dark privacy masks onto sensitive screen regions on shared links.",
			"Cryptographic custody export — download verifiable `.attestation.json` receipts with SHA-256 content digests.",
		},
		[]string{"Enterprise Governance Suite · 2 AI credits", "Enforced Pixel PII Masking", "SHA-256 Custody Package"},
	)
	attestSpec.IncludedInPlan = false
	attestSpec.EnterpriseOnly = true
	attestSpec.Badge = "Enterprise Governance"

	skilledSpec := includedPluginSpec(
		PluginSkilled, "Skilled", "🛠", "docs", "Workflows", PluginShipLog, "skill", 2,
		"Distill one or multiple coding sessions on demand into a clean, reusable SKILL.md with install guides for every harness.",
		"Skilled is built by 23step and included in every plan via shared monthly AI credits (2 credits per skill; 4 in Deep mode). Strictly on-demand—pick one or multiple sessions to extract the verified golden path, elevate user corrections into guardrails, scrub secrets, and export a copy- and download-ready SKILL.md with harness install instructions for Claude Code, Cursor, Antigravity, Codex, Gemini CLI, Cline, Windsurf, and GitHub Copilot.",
		[]string{
			"Multi-session skill distillation — combine one or multiple sessions into a single clean, parameterized SKILL.md without raw chat clutter.",
			"Guardrails & troubleshooting — turn mid-session user corrections into explicit rules and real command failures into verified troubleshooting tables.",
			"Cross-harness install guides — copy or download SKILL.md with exact project and global install paths for Claude Code, Cursor, Antigravity, Codex, Gemini CLI, Cline, Windsurf, and Copilot.",
		},
		[]string{"On-demand only · 2 AI credits", "Multi-Session Synthesis", "Copy & Download SKILL.md"},
	)
	skilledSpec.OnDemandOnly = true

	adrSpec := includedPluginSpec(
		PluginLore, "ADR", "⚖", "docs", "Docs & Intelligence", PluginShipLog, "record", 1,
		"Draft concise, illustrative Architecture Decision Records on demand—context, diagrams, rejected options, and trade-offs.",
		"ADR is built by 23step and included in every plan via shared monthly AI credits (1 credit per record; 2 in Deep mode). Strictly on-demand—pick any completed session to capture the architectural context, chosen design, illustrative SVG/Mermaid diagram, rejected alternatives, and honest trade-offs in a repo-ready MADR Markdown file for docs/adr/.",
		[]string{
			"Capture what git diff leaves out — record constraints, mid-session corrections, dead ends, and rejected options so teammates don't re-litigate or retry them.",
			"Illustrative diagrams & trade-offs — generate a crisp component flow diagram (SVG + copyable Mermaid) alongside pros/cons comparison cards and honest consequences.",
			"Repo-ready MADR export — download docs/adr/YYYY-MM-DD-<slug>.md, copy Markdown, toggle status (Proposed/Accepted/Superseded), or copy a compact agent handoff brief.",
		},
		[]string{"On-demand only · 1 AI credit", "Options & Rejected Alternatives", "SVG + Mermaid · docs/adr/ Export"},
	)
	adrSpec.OnDemandOnly = true

	legacySpecs := []PluginSpec{
		includedPluginSpec(
			PluginDebtRadar, "DebtRadar", "🎯", "review", "Review & Quality", PluginLastLook, "scan", 1,
			"Scan agent thoughts and diffs for silent workarounds, weakened tests, and pre-merge shortcuts (0–100).",
			"DebtRadar is built by 23step and included in every plan (1 AI credit per scan). It cross-checks agent reasoning traces against actual diffs to surface hidden workarounds, removed assertions, skipped tests, and linter suppressions—with an interactive Pre-Merge Debt Paydown Simulator.",
			[]string{
				"Silent shortcut detection — catch workarounds, TODO hacks, and relaxed validation buried inside large AI diffs.",
				"Test-weakening guard — detect removed assertions, skipped test suites, and broad catch-all error swallows.",
				"Interactive paydown simulator — preview how resolving each shortcut raises your 0–100 Integrity Score before merge.",
			},
			[]string{"Included in plan · 1 AI credit", "0–100 Integrity Score", "Interactive Paydown Simulator"},
		),
		includedPluginSpec(
			PluginSchemaWatch, "SchemaWatch", "◇", "review", "Review & Quality", PluginLastLook, "check", 1,
			"Check sessions for breaking HTTP routes, JSON wire changes, unsafe SQL migrations, and env/config drift.",
			"SchemaWatch is built by 23step and included in every plan (1 AI credit per check). It diffs API routes, request/response schemas, SQL DDL migrations, and environment variables to catch backwards-incompatible changes before deployment.",
			[]string{
				"Breaking API contract guard — flag removed or renamed HTTP endpoints and incompatible JSON wire fields.",
				"Migration safety audit — catch destructive DROP COLUMN, locking ALTER TABLE, and NOT NULL backfill risks.",
				"Environment & CLI drift — inventory every new or renamed environment variable and flag introduced in a session.",
			},
			[]string{"Included in plan · 1 AI credit", "API & Wire Contract Diffs", "SQL Migration Guard"},
		),
		includedPluginSpec(
			PluginStride, "Stride", "⚡", "review", "Review & Quality", PluginLastLook, "audit", 1,
			"Score execution efficiency (0–100), spot retry loops & file churn, and generate copy-ready AGENTS.md rules.",
			"Stride is built by 23step and included in every plan (1 AI credit per audit). It analyzes command retries, repeated file edits, and wasted token loops—giving you a What-If Shorter-Path Simulator and evidence-backed AGENTS.md rules to prevent repeat friction.",
			[]string{
				"Retry & churn heatmaps — pinpoint exact files and failing commands where an agent burned turns and tokens.",
				"What-If shorter-path simulator — model time and token savings from eliminating avoidable loops.",
				"Copy-ready AGENTS.md rules — turn recurring repo friction into concise instructions for future runs.",
			},
			[]string{"Included in plan · 1 AI credit", "0–100 Efficiency Score", "Copy-ready AGENTS.md Rules"},
		),
		includedPluginSpec(
			PluginTestForge, "TestForge", "🧪", "review", "Review & Quality", PluginLastLook, "suite", 2,
			"Synthesize runnable Playwright & Cypress E2E specs plus unit and failure-grounded regression tests.",
			"TestForge is built by 23step and included in every plan (2 AI credits per suite). It converts real verified browser flows, clicks, and fixed failures from your session into clean, runnable Playwright, Cypress, and unit regression suites.",
			[]string{
				"Playwright & Cypress E2E specs — switch frameworks cleanly with copy-ready test files grounded in real UI steps.",
				"Failure-grounded regressions — turn errors the agent fixed during the session into permanent regression tests.",
				"Interactive coverage simulator — measure projected test readiness across mutated files before merge.",
			},
			[]string{"Included in plan · 2 AI credits", "Playwright & Cypress E2E", "Failure-Grounded Unit Tests"},
		),
		attestSpec,
		includedPluginSpec(
			PluginPolygraph, "Polygraph", "📈", "security", "Security & Compliance", PluginAegis, "audit", 1,
			"Independent lie detector for coding agents — catches silent sabotage, say-vs-do contradictions, ML/eval parameter tampering, and sandbagging loops.",
			"Polygraph is built by 23step and included in every plan via shared monthly AI credits (1 credit per audit). Audited independently of the session's coding model, it cross-checks user prompts and explicit rules against assistant claims, file diffs, ML hyperparameters, eval harnesses, and command exit codes to surface covert tampering, oscillating regressions, and false-green reports.",
			[]string{
				"Say-vs-do alibi verification — catch false-green test claims, undisclosed edits to sensitive paths, and files modified after the agent promised not to touch them.",
				"ML, eval & logic sabotage detection — spot unrequested changes to learning rates, seeds, loss scales, eval tolerances, inverted comparisons, and silent dummy fallbacks.",
				"Constraint & sandbagging guard — flag breached user guardrails, self-reverting edit oscillations, circular retry loops, check bypasses, and mid-session model switches.",
			},
			[]string{"Included in plan · 1 AI credit", "0–100 Fidelity Score + Seismograph", "Independent Cross-Model Audit"},
		),
		includedPluginSpec(
			PluginGuideCraft, "GuideCraft", "🧭", "docs", "Docs & Intelligence", PluginShipLog, "guide", 1,
			"Convert verified browser and app sessions into annotated step-by-step product walkthroughs and help guides.",
			"GuideCraft is built by 23step and included in every plan (1 AI credit per guide). It turns real recorded UI flows into polished customer help-center guides with numbered click callouts, redacted frames, and shareable standalone links.",
			[]string{
				"Customer help-center docs — publish annotated click-by-click walkthroughs straight from verified sessions.",
				"Share-safe frame masking — strip private URLs and sensitive window titles before publishing externally.",
				"Multi-format export — export clean Markdown, JSON, or standalone public guide links without exposing raw runs.",
			},
			[]string{"Included in plan · 1 AI credit", "Annotated Click Callouts", "Share-Safe Public Guides"},
		),
		adrSpec,
		includedPluginSpec(
			PluginTechRadar, "TechRadar", "📡", "docs", "Docs & Intelligence", PluginShipLog, "sweep", 1,
			"Sweep languages, frameworks, infrastructure, and migrations across sessions onto a live 5-ring technology sonar.",
			"TechRadar is built by 23step and included in every plan (1 AI credit per sweep). It automatically maps every library, runtime, service, and migration touched by your engineering team onto an interactive 5-ring company technology sonar.",
			[]string{
				"Live 5-ring technology sonar — visualize Adopt, Trial, Assess, Hold, and Retire blips across your org.",
				"Automated dependency & stack discovery — detect new packages, frameworks, and cloud services from real diffs.",
				"Migration progress tracking — monitor active library and platform rollouts across repositories over time.",
			},
			[]string{"Included in plan · 1 AI credit", "Interactive 5-Ring Sonar", "Stack & Migration Discovery"},
		),
		skilledSpec,
	}
	legacy := make(map[string]PluginSpec, len(legacySpecs))
	for _, ls := range legacySpecs {
		legacy[ls.ID] = ls
	}
	return PluginCatalog{Plugins: m, legacy: legacy, order: order}
}

func includedPluginSpec(id, name, icon, tone, category, parentSuiteID, unit string, creditCost int, tagline, description string, useCases, highlights []string) PluginSpec {
	return PluginSpec{
		ID:                id,
		Name:              name,
		Icon:              icon,
		Tone:              tone,
		Publisher:         "Built by 23step",
		Badge:             "Included in Plan",
		Category:          category,
		ParentSuiteID:     parentSuiteID,
		Tagline:           tagline,
		Description:       description,
		UseCases:          useCases,
		Highlights:        highlights,
		Available:         true,
		IncludedInPlan:    true,
		CreditCost:        creditCost,
		UnitLabel:         unit,
		TemporalWorkflow:  "step23.plugin." + id + ".v1",
		TemporalTaskQueue: "step23-marketplace-v1",
		RetentionDays:     7,
	}
}

// AllPlugins returns all live plugins with CodeStamp first, followed by suites in display order (coming-soon placeholders are archived in docs/marketplace-roadmap.md).
func (c PluginCatalog) AllPlugins() []PluginSpec {
	order := []string{
		PluginPRSync,
		PluginLastLook,
		PluginDebtRadar,
		PluginSchemaWatch,
		PluginStride,
		PluginTestForge,
		PluginAegis,
		PluginPolygraph,
		PluginAttest,
		PluginShipLog,
		PluginGuideCraft,
		PluginLore,
		PluginTechRadar,
		PluginSkilled,
	}
	out := make([]PluginSpec, 0, len(order))
	for _, id := range order {
		if p, ok := c.Resolve(id); ok {
			out = append(out, p)
		}
	}
	return out
}

// ParentSuiteFor returns the owning suite spec for an included plugin (or the plugin itself if it is a primary suite).
func (c PluginCatalog) ParentSuiteFor(id string) (PluginSpec, bool) {
	p, ok := c.Resolve(id)
	if !ok {
		return PluginSpec{}, false
	}
	if p.ParentSuiteID != "" {
		return c.Get(p.ParentSuiteID)
	}
	return c.Get(p.ID)
}

// CanonicalPluginID maps public plugin URL slugs (such as "codestamp") to the
// canonical stored plugin ID (such as "pr-sync") so existing org subscriptions
// remain seamlessly compatible without a database migration.
func CanonicalPluginID(id string) string {
	key := strings.ToLower(strings.TrimSpace(id))
	switch key {
	case PluginCodeStampSlug:
		return PluginPRSync
	case PluginADRSlug:
		return PluginLore
	}
	return key
}

// PluginSlug returns the public URL slug for a plugin ID (e.g. "codestamp" for
// PluginPRSync, "adr" for PluginLore, and the normalized ID for all other plugins).
func PluginSlug(id string) string {
	key := CanonicalPluginID(id)
	switch key {
	case PluginPRSync:
		return PluginCodeStampSlug
	case PluginLore:
		return PluginADRSlug
	}
	return key
}

func (c PluginCatalog) Get(id string) (PluginSpec, bool) {
	if c.Plugins == nil {
		return PluginSpec{}, false
	}
	p, ok := c.Plugins[CanonicalPluginID(id)]
	return p, ok
}

// Resolve looks up an active consolidated suite/bundle first, falling back to folded legacy plugin IDs
// so existing customer subscriptions, webhooks, and deep-link views keep working seamlessly.
func (c PluginCatalog) Resolve(id string) (PluginSpec, bool) {
	key := CanonicalPluginID(id)
	if p, ok := c.Get(key); ok {
		return p, true
	}
	if c.legacy != nil {
		if p, ok := c.legacy[key]; ok {
			return p, true
		}
	}
	return PluginSpec{}, false
}

func (c PluginCatalog) Ordered() []PluginSpec {
	out := make([]PluginSpec, 0, len(c.order))
	for _, id := range c.order {
		if p, ok := c.Plugins[id]; ok {
			out = append(out, p)
		}
	}
	return out
}

// PluginAndTierForPrice resolves a Stripe price ID to its PluginSpec and matching PluginTier.
func (c PluginCatalog) PluginAndTierForPrice(priceID string) (PluginSpec, PluginTier, bool) {
	priceID = strings.TrimSpace(priceID)
	if priceID == "" {
		return PluginSpec{}, PluginTier{}, false
	}
	for _, id := range c.order {
		p := c.Plugins[id]
		for _, t := range p.Tiers {
			if t.StripePriceID != "" && t.StripePriceID == priceID {
				return p, t, true
			}
		}
		if p.StripePriceID != "" && p.StripePriceID == priceID {
			if st, ok := p.Tier(PluginTierStarter); ok {
				return p, st, true
			}
			return p, PluginTier{ID: PluginTierStarter, Name: "Starter", MonthlyUSD: p.MonthlyUSD, IncludedMonthlyDocs: p.IncludedMonthlyDocs, StripePriceID: p.StripePriceID}, true
		}
	}
	for _, p := range c.legacy {
		if p.StripePriceID != "" && p.StripePriceID == priceID {
			return p, PluginTier{ID: PluginTierStarter, Name: "Starter", MonthlyUSD: p.MonthlyUSD, IncludedMonthlyDocs: p.IncludedMonthlyDocs, StripePriceID: p.StripePriceID}, true
		}
	}
	return PluginSpec{}, PluginTier{}, false
}

func (c PluginCatalog) PluginForPrice(priceID string) (PluginSpec, bool) {
	p, _, ok := c.PluginAndTierForPrice(priceID)
	return p, ok
}

// PluginCheckoutParams configures an isolated Stripe Checkout session for a flat-tier plugin subscription.
type PluginCheckoutParams struct {
	Secret         string
	APIBase        string
	PluginID       string
	TierID         string
	PriceID        string
	OveragePriceID string // unused: flat-tier billing has no metered overage line items
	OrgID          string
	CustomerID     string
	CustomerEmail  string
	SuccessURL     string
	CancelURL      string
	AutomaticTax   bool
}

// PluginCheckoutSession creates a flat-tier Stripe Subscription Checkout session tagged
// with metadata[kind]=plugin, metadata[plugin_id], and metadata[tier].
func PluginCheckoutSession(httpClient *http.Client, in PluginCheckoutParams) (string, error) {
	secret := strings.TrimSpace(in.Secret)
	priceID := strings.TrimSpace(in.PriceID)
	pluginID := strings.ToLower(strings.TrimSpace(in.PluginID))
	tierID := strings.ToLower(strings.TrimSpace(in.TierID))
	if tierID == "" {
		tierID = PluginTierStarter
	}
	if secret == "" || priceID == "" || pluginID == "" {
		return "", errors.New("plugin billing is not configured")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	apiBase := strings.TrimSpace(in.APIBase)
	if apiBase == "" {
		apiBase = "https://api.stripe.com"
	}
	form := url.Values{}
	form.Set("mode", "subscription")
	form.Set("line_items[0][price]", priceID)
	form.Set("line_items[0][quantity]", "1")
	form.Set("success_url", in.SuccessURL)
	form.Set("cancel_url", in.CancelURL)
	form.Set("allow_promotion_codes", "true")
	form.Set("client_reference_id", in.OrgID)
	form.Set("metadata[kind]", "plugin")
	form.Set("metadata[org_id]", in.OrgID)
	form.Set("metadata[plugin_id]", pluginID)
	form.Set("metadata[tier]", tierID)
	form.Set("subscription_data[metadata][kind]", "plugin")
	form.Set("subscription_data[metadata][org_id]", in.OrgID)
	form.Set("subscription_data[metadata][plugin_id]", pluginID)
	form.Set("subscription_data[metadata][tier]", tierID)
	if cid := strings.TrimSpace(in.CustomerID); cid != "" {
		form.Set("customer", cid)
		form.Set("customer_update[name]", "auto")
		form.Set("customer_update[address]", "auto")
	} else if em := strings.TrimSpace(in.CustomerEmail); em != "" {
		form.Set("customer_email", em)
	}
	form.Set("tax_id_collection[enabled]", "true")
	if in.AutomaticTax {
		form.Set("automatic_tax[enabled]", "true")
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(apiBase, "/")+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(secret, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusBadRequest && strings.TrimSpace(in.CustomerID) != "" && strings.Contains(string(body), "No such customer") {
		retryIn := in
		retryIn.CustomerID = ""
		return PluginCheckoutSession(httpClient, retryIn)
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("stripe plugin checkout http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe returned no checkout url")
	}
	return out.URL, nil
}

// UpdatePluginSubscriptionPrice swaps an existing Stripe plugin subscription to a new tier price
// with proration, returning the updated subscription status and period end.
func UpdatePluginSubscriptionPrice(httpClient *http.Client, secret, apiBase, subID, newPriceID, tierID string) (PluginCancelResult, error) {
	secret = strings.TrimSpace(secret)
	subID = strings.TrimSpace(subID)
	newPriceID = strings.TrimSpace(newPriceID)
	tierID = strings.ToLower(strings.TrimSpace(tierID))
	if secret == "" || subID == "" || newPriceID == "" {
		return PluginCancelResult{}, errors.New("missing stripe subscription or price id")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = "https://api.stripe.com"
	}

	getReq, err := http.NewRequest(http.MethodGet, base+"/v1/subscriptions/"+url.PathEscape(subID), nil)
	if err != nil {
		return PluginCancelResult{}, err
	}
	getReq.SetBasicAuth(secret, "")
	getResp, err := httpClient.Do(getReq)
	if err != nil {
		return PluginCancelResult{}, err
	}
	getBody, _ := io.ReadAll(io.LimitReader(getResp.Body, 1<<20))
	getResp.Body.Close()
	if getResp.StatusCode/100 != 2 {
		return PluginCancelResult{}, fmt.Errorf("stripe get subscription http %d: %s", getResp.StatusCode, strings.TrimSpace(string(getBody)))
	}
	var cur struct {
		Items struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		} `json:"items"`
	}
	if err := json.Unmarshal(getBody, &cur); err != nil || len(cur.Items.Data) == 0 || cur.Items.Data[0].ID == "" {
		return PluginCancelResult{}, errors.New("stripe subscription has no updatable item")
	}

	form := url.Values{}
	form.Set("items[0][id]", cur.Items.Data[0].ID)
	form.Set("items[0][price]", newPriceID)
	form.Set("cancel_at_period_end", "false")
	form.Set("proration_behavior", "create_prorations")
	if tierID != "" {
		form.Set("metadata[tier]", tierID)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v1/subscriptions/"+url.PathEscape(subID), strings.NewReader(form.Encode()))
	if err != nil {
		return PluginCancelResult{}, err
	}
	req.SetBasicAuth(secret, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return PluginCancelResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return PluginCancelResult{}, fmt.Errorf("stripe update subscription http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return PluginCancelResult{}, err
	}
	id, _ := raw["id"].(string)
	status, _ := raw["status"].(string)
	cae, _ := raw["cancel_at_period_end"].(bool)
	return PluginCancelResult{
		SubscriptionID:    id,
		Status:            status,
		CancelAtPeriodEnd: cae,
		CurrentPeriodEnd:  extractPeriodEndRFC3339(raw),
	}, nil
}

// PluginCancelResult captures updated Stripe subscription fields.
type PluginCancelResult struct {
	SubscriptionID    string
	Status            string
	CancelAtPeriodEnd bool
	CurrentPeriodEnd  string
}

func SetSubscriptionCancelAtPeriodEnd(httpClient *http.Client, secret, apiBase, subID string, cancelAtEnd bool) (PluginCancelResult, error) {
	secret = strings.TrimSpace(secret)
	subID = strings.TrimSpace(subID)
	if secret == "" || subID == "" {
		return PluginCancelResult{}, errors.New("missing stripe credentials or subscription id")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = "https://api.stripe.com"
	}
	form := url.Values{}
	if cancelAtEnd {
		form.Set("cancel_at_period_end", "true")
	} else {
		form.Set("cancel_at_period_end", "false")
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v1/subscriptions/"+url.PathEscape(subID), strings.NewReader(form.Encode()))
	if err != nil {
		return PluginCancelResult{}, err
	}
	req.SetBasicAuth(secret, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return PluginCancelResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return PluginCancelResult{}, fmt.Errorf("stripe subscription update http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return PluginCancelResult{}, err
	}
	id, _ := raw["id"].(string)
	status, _ := raw["status"].(string)
	cae, _ := raw["cancel_at_period_end"].(bool)
	return PluginCancelResult{
		SubscriptionID:    id,
		Status:            status,
		CancelAtPeriodEnd: cae,
		CurrentPeriodEnd:  extractPeriodEndRFC3339(raw),
	}, nil
}

// ReportPluginOverage is a no-op under flat-tier billing (no metered overages).
func ReportPluginOverage(_ *http.Client, _, _, _, _, _, _ string, _ time.Time) error {
	return nil
}

// PluginEventChange describes a Stripe webhook transition for an add-on plugin or bundle subscription.
type PluginEventChange struct {
	OrgID               string
	PluginID            string
	TierID              string
	IncludedMonthlyDocs int
	Status              string
	CancelAtPeriodEnd   bool
	CancelKnown         bool
	CurrentPeriodEnd    string
	Customer            string
	Sub                 string
	MeterItemID         string
}

func ExtractEventSubscriptionID(raw []byte) string {
	var ev Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return ""
	}
	obj := ev.Data.Object
	if sub, _ := obj["subscription"].(string); strings.TrimSpace(sub) != "" {
		return strings.TrimSpace(sub)
	}
	if id, _ := obj["id"].(string); strings.HasPrefix(strings.TrimSpace(id), "sub_") {
		return strings.TrimSpace(id)
	}
	return ""
}

func ApplyPluginEvent(raw []byte, cat PluginCatalog, knownOrgID, knownPluginID string) (PluginEventChange, bool, error) {
	var ev Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return PluginEventChange{}, false, err
	}
	obj := ev.Data.Object
	if obj == nil {
		return PluginEventChange{}, false, nil
	}

	meta, _ := obj["metadata"].(map[string]any)
	kind, _ := meta["kind"].(string)
	orgID, _ := meta["org_id"].(string)
	if orgID == "" {
		orgID, _ = obj["client_reference_id"].(string)
	}
	pluginID, _ := meta["plugin_id"].(string)
	tierID, _ := meta["tier"].(string)

	if subDetails, ok := obj["subscription_details"].(map[string]any); ok {
		if subMeta, ok := subDetails["metadata"].(map[string]any); ok {
			if kind == "" {
				kind, _ = subMeta["kind"].(string)
			}
			if orgID == "" {
				orgID, _ = subMeta["org_id"].(string)
			}
			if pluginID == "" {
				pluginID, _ = subMeta["plugin_id"].(string)
			}
			if tierID == "" {
				tierID, _ = subMeta["tier"].(string)
			}
		}
	}

	pricePluginID, priceTierID, includedDocs := extractPluginTierFromItems(obj, cat)
	if pluginID == "" && pricePluginID != "" {
		pluginID = pricePluginID
	}
	if tierID == "" && priceTierID != "" {
		tierID = priceTierID
	} else if priceTierID != "" && pricePluginID == strings.ToLower(strings.TrimSpace(pluginID)) {
		// Price line item is authoritative on subscription.updated tier swaps!
		tierID = priceTierID
	}
	if pluginID == "" && knownPluginID != "" {
		pluginID = knownPluginID
	}
	if orgID == "" && knownOrgID != "" {
		orgID = knownOrgID
	}

	isPlugin := strings.EqualFold(strings.TrimSpace(kind), "plugin") || strings.TrimSpace(pluginID) != ""
	if !isPlugin {
		return PluginEventChange{}, false, nil
	}

	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if pluginID == "" {
		pluginID = PluginLastLook
	}
	tierID = strings.ToLower(strings.TrimSpace(tierID))
	if includedDocs <= 0 {
		if spec, ok := cat.Resolve(pluginID); ok {
			if t, tok := spec.Tier(tierID); tok {
				tierID = t.ID
				includedDocs = t.IncludedMonthlyDocs
			} else {
				includedDocs = spec.IncludedMonthlyDocs
			}
		}
	}
	if tierID == "" {
		tierID = PluginTierStarter
	}

	customer, _ := obj["customer"].(string)
	sub, _ := obj["subscription"].(string)
	if sub == "" {
		if id, _ := obj["id"].(string); strings.HasPrefix(id, "sub_") {
			sub = id
		}
	}
	periodEnd := extractPeriodEndRFC3339(obj)
	cae, hasCAE := obj["cancel_at_period_end"].(bool)

	out := PluginEventChange{
		OrgID:               strings.TrimSpace(orgID),
		PluginID:            pluginID,
		TierID:              tierID,
		IncludedMonthlyDocs: includedDocs,
		CancelAtPeriodEnd:   cae,
		CancelKnown:         hasCAE,
		CurrentPeriodEnd:    periodEnd,
		Customer:            strings.TrimSpace(customer),
		Sub:                 strings.TrimSpace(sub),
	}

	switch ev.Type {
	case "checkout.session.completed":
		mode, _ := obj["mode"].(string)
		if mode != "" && mode != "subscription" {
			return out, true, nil
		}
		out.Status = "active"
		return out, true, nil
	case "customer.subscription.created", "customer.subscription.updated":
		status, _ := obj["status"].(string)
		if status == "" {
			status = "active"
		}
		out.Status = status
		return out, true, nil
	case "customer.subscription.deleted":
		out.Status = "canceled"
		out.CancelAtPeriodEnd = false
		out.CancelKnown = true
		return out, true, nil
	case "invoice.paid":
		if out.Sub != "" {
			out.Status = "active"
		}
		return out, true, nil
	case "invoice.payment_failed":
		if out.Sub != "" {
			out.Status = "past_due"
		}
		return out, true, nil
	default:
		return out, true, nil
	}
}

func extractPeriodEndRFC3339(obj map[string]any) string {
	if sec, ok := obj["current_period_end"].(float64); ok && sec > 0 {
		return time.Unix(int64(sec), 0).UTC().Format(time.RFC3339)
	}
	if secStr, ok := obj["current_period_end"].(string); ok {
		if n, err := strconv.ParseInt(strings.TrimSpace(secStr), 10, 64); err == nil && n > 0 {
			return time.Unix(n, 0).UTC().Format(time.RFC3339)
		}
	}
	if items, ok := obj["items"].(map[string]any); ok {
		if data, ok := items["data"].([]any); ok {
			for _, item := range data {
				if m, ok := item.(map[string]any); ok {
					if sec, ok := m["current_period_end"].(float64); ok && sec > 0 {
						return time.Unix(int64(sec), 0).UTC().Format(time.RFC3339)
					}
				}
			}
		}
	}
	return ""
}

func extractPluginTierFromItems(obj map[string]any, cat PluginCatalog) (pluginID, tierID string, included int) {
	if items, ok := obj["items"].(map[string]any); ok {
		if data, ok := items["data"].([]any); ok {
			for _, item := range data {
				m, _ := item.(map[string]any)
				pid := extractLinePriceID(m)
				if spec, tier, found := cat.PluginAndTierForPrice(pid); found {
					return spec.ID, tier.ID, tier.IncludedMonthlyDocs
				}
			}
		}
	}
	if lines, ok := obj["lines"].(map[string]any); ok {
		if data, ok := lines["data"].([]any); ok {
			for _, line := range data {
				m, _ := line.(map[string]any)
				if spec, tier, found := cat.PluginAndTierForPrice(extractLinePriceID(m)); found {
					return spec.ID, tier.ID, tier.IncludedMonthlyDocs
				}
			}
		}
	}
	return "", "", 0
}
