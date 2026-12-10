//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package support

import (
	"sort"
	"strings"
	"unicode"
)

// Article is one curated knowledge-base entry embedded in the binary so customer
// support Q&A stays fast, accurate, low-token, and zero-DB-cost on public queries.
type Article struct {
	ID       string
	Title    string
	Category string
	URL      string
	Keywords []string
	Summary  string
	Content  string
}

// Citation is a safe clickable reference link returned alongside a support reply.
type Citation struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

var knowledgeBase = []Article{
	{
		ID:       "overview",
		Title:    "23step Overview",
		Category: "Product",
		URL:      "https://23step.com",
		Keywords: []string{
			"what is 23step", "overview", "how it works", "about", "replay", "step link",
			"sessions", "runs", "steps", "timeline", "canvas", "annotations", "search",
			"cross-harness", "features", "demo", "example",
		},
		Summary: "23step records AI coding, browser, and computer-use agent runs behind one shareable step link, with automated pre-merge code review, compliance auditing, and cost analytics.",
		Content: `23step is an AI agent replay, automated AI code review, compliance, and cost-optimization platform.
- Hierarchy: Sessions group related Runs (turns), and each Run contains an ordered timeline of Steps (prompts, reasoning traces, tool calls, shell commands, exit codes, diffs, and rendered browser/desktop visual captures).
- Shareable Step Links: Every run turns into a shareable replay link (https://app.23step.com/s/<id>) with timeline playback, in-place canvas drawing, anchored text/visual comments, and mid-run steering comments delivered at the next tool boundary.
- Cross-Harness Step Search: Search individual steps across Claude Code, Cursor, Cursor Cloud Agents, Codex, Antigravity, Gemini CLI, Cline, and Grok Bot from one library at https://app.23step.com/app/runs.
- Live Public Demo (no sign-in required):
  - Example Step Replay: https://app.23step.com/s/3b4c33c358f95a0e9c2a1eb52ae046c4?event=all
  - Example Multi-Run Session: https://app.23step.com/app/sessions/gemini-agent-a3e72cd6-17fa-4030-9d0c-9ac2d2522b8c
  - Example LastLook Review Report: https://app.23step.com/c/b2f7dd99ee3e33513fa550974af66ff7`,
	},
	{
		ID:       "getting-started-cli",
		Title:    "Install CLI & Sign In",
		Category: "Setup",
		URL:      "https://23step.com/getting-started",
		Keywords: []string{
			"install", "cli", "brew", "homebrew", "apt", "rpm", "install.sh", "login", "oauth",
			"api key", "token", "st_", "credentials", "setup", "start", "doctor", "pause",
			"ignore", "23stepignore", "getting started", "macos", "linux", "windows", "wsl",
		},
		Summary: "Install the signed 23step CLI via Homebrew or GPG-signed APT/RPM packages (or standalone install.sh fallback), then run `23step login` for OAuth 2.1 authentication.",
		Content: `Installing the signed 23step CLI (native package managers recommended):
- macOS & Linux (Homebrew): ` + "`brew install 23step/tap/23step`" + ` (and ` + "`brew install --cask 23step/tap/23step-overlay`" + ` for the macOS desktop HUD)
- Debian/Ubuntu (GPG-signed APT) & Fedora/RHEL/SUSE (GPG-signed RPM): Official signed repos at https://api.23step.com/dist/apt and https://api.23step.com/dist/rpm (full setup at https://23step.com/getting-started).
- Standalone shell fallback (Ed25519 signed-manifest, SHA-256, and macOS Developer ID Team ID verified): ` + "`curl -fsSL https://api.23step.com/install.sh | sh`" + `
- Verify installation: ` + "`23step version`" + `

Authentication:
- Recommended (OAuth 2.1 PKCE): Run ` + "`23step login`" + ` (check with ` + "`23step login --status`" + `). Saves short-lived, auto-refreshing credentials (mode 0600) to ` + "`~/.config/23step/credentials.json`" + ` shared across the CLI, hooks, reconciler, and 23step Overlay.
- Optional fallback (static API key): Create an ` + "`st_...`" + ` key at https://app.23step.com/app/account (or https://app.23step.com/app/keys/new) and save it to ` + "`~/.config/23step-otel-key`" + ` or export ` + "`STEP23_OTEL_KEY`" + ` (unless disabled by your org admin).
- Diagnostics & Pausing: Run ` + "`23step doctor`" + ` to check auth, signed manifest verification, hooks, and connectivity. Exclude a sensitive repo with ` + "`23step pause --repo`" + ` (creates ` + "`.23stepignore`" + `) or pause globally with ` + "`23step pause`" + `.`,
	},
	{
		ID:       "getting-started-agents",
		Title:    "Coding Agent Hooks & Integrations",
		Category: "Setup",
		URL:      "https://23step.com/getting-started",
		Keywords: []string{
			"hooks", "claude", "claude code", "cursor", "codex", "antigravity", "gemini", "gemini cli",
			"cline", "openrouter", "grok", "grokbot", "windsurf", "devin", "openhands",
			"step-link", "progress-bar", "hooks.sh", "global", "repo", "agent", "supported agents",
		},
		Summary: "Connect Claude Code, Codex, Cursor, Antigravity, Gemini CLI, Cline, OpenRouter SDK, and Grok Bot from the signed CLI (`23step hooks install`).",
		Content: `Supported coding agents & hook setup (zero curl | sh via signed CLI):
- Out-of-the-box signed CLI hook setup supports Claude Code, Codex, Cursor, Cursor Cloud Agents, Antigravity, Gemini CLI, Cline, and OpenRouter SDK, plus the ` + "`23step-grokbot-turn`" + ` adapter for Grok Bot (Grok Bot runs in a cloud box without native lifecycle hooks; local ` + "`23step reconcile`" + ` syncs desktop chat replicas and approval/permission/cloud-agent cards automatically, while full internal cloud tool calls require running ` + "`23step-grokbot-turn`" + ` inside the Grok Bot box). Also works with Windsurf, Devin, OpenHands, and any custom framework sending OTLP/HTTP GenAI traces/logs.
- Install in one repository: ` + "`23step hooks install <agent>`" + ` (e.g. ` + "`claude`" + `, ` + "`codex`" + `, ` + "`cursor`" + `, ` + "`antigravity`" + `, ` + "`gemini`" + `, ` + "`cline`" + `, ` + "`openrouter-sdk`" + `, ` + "`grokbot`" + `).
- Install globally on your machine: ` + "`23step hooks install --global <agent>`" + `.
- Standalone fallback without CLI: ` + "`curl -fsSL https://23step.com/install/hooks.sh | sh -s -- <agent>`" + ` (add ` + "`--global`" + ` before the agent name for global install).
- Hooks merge safely without overwriting existing hooks, exit quietly when unauthenticated so they never block the agent, and deduplicate automatically.
- Opt-in extras: ` + "`--step-link`" + ` (append replay link at end of responses) and ` + "`--progress-bar`" + ` (opt-in AI progress estimates) are both OFF by default to avoid extra prompt tokens.
- Activation notes: Restart the agent after installing hooks. In Claude Code run ` + "`/hooks`" + ` to verify; in Codex open ` + "`/hooks`" + ` and trust the new hooks.`,
	},
	{
		ID:       "browser-and-desktop",
		Title:    "Browser Capture & Live Desktop Overlay",
		Category: "Features",
		URL:      "https://23step.com/getting-started#overlay",
		Keywords: []string{
			"chrome", "headless", "cdp", "playwright", "puppeteer", "9222", "screenshot", "screenshots",
			"visual", "browser", "overlay", "desktop", "electron", "hud", "linux", "vm",
			"computer-use", "live", "steer", "steering", "progress", "eta", "dock",
		},
		Summary: "Capture headless Chrome/Playwright/Puppeteer frames over loopback CDP, Linux desktop/VM sessions, and supervise parallel agents live with the macOS/Linux Overlay HUD.",
		Content: `Visual browser & desktop capture:
- Headless Chrome / Playwright / Puppeteer: Launch Chrome with ` + "`--remote-debugging-address=127.0.0.1 --remote-debugging-port=9222`" + ` (or another free loopback port). When coding agent hooks are installed, the background capture daemon attaches automatically over loopback CDP. For standalone CLI capture, run ` + "`23step start --headless --cdp http://127.0.0.1:9222`" + ` and stop with ` + "`23step stop`" + `.
- Linux desktop / VM computer-use agents: Run ` + "`23step start`" + ` to capture visual steps alongside actions; attach notes with ` + "`23step note \"...\"`" + ` and inspect status with ` + "`23step status`" + `.
- 23step Desktop Overlay (macOS & Linux Electron HUD) & Web Live Dock: Monitor every active local and cloud agent side by side with stage indicators, newly captured screenshots, and opt-in AI progress estimates (step counts & ETAs, off by default).
- Mid-run steering: Pin feedback or leave a comment on any running step in the web viewer and 23step delivers your instruction to the agent at its next tool boundary—no killing or restarting the session.`,
	},
	{
		ID:       "pricing-and-plans",
		Title:    "Pricing, Plans & AI Credit Packs",
		Category: "Billing",
		URL:      "https://23step.com/pricing",
		Keywords: []string{
			"price", "pricing", "cost", "plan", "plans", "free", "pro", "team", "enterprise",
			"credits", "credit", "pack", "top-up", "billing", "stripe", "cancel", "upgrade",
			"downgrade", "invoice", "retention", "seats", "limits", "quota", "runs", "how much",
		},
		Summary: "Free ($0/mo), Pro ($20/mo), Team ($80/mo for up to 8 seats), Enterprise (from $12K/yr), plus non-expiring extra AI credit packs. All 1st-party plugins share monthly credits with zero per-plugin paywalls.",
		Content: `23step Pricing & Plans (https://23step.com/pricing):
- Included on EVERY plan: Visual replay, shareable step links, Shared Team Brain (hybrid RAG in app & MCP), live desktop overlay, mid-run steering, MCP OAuth 2.1 + API-key server with read audit log, always-on secret scrubbing, configurable PII redaction, and shared monthly AI credits across all live 1st-party Marketplace plugins (zero per-plugin paywalls).
- Free ($0/month, no credit card required): 300 runs/month, 20 shared AI plugin credits/month, first 5 pushed/PR sessions auto-run LastLook free, 14-day visual media & 30-day text/MCP/wiki retention, 50 MB/day media, 60 req/min, 1 seat. (CodeStamp requires a paid Pro, Team, or Enterprise Cloud plan.)
- Pro ($20/month): 3,000 runs/month, 150 shared AI credits/month, CodeStamp PR cards & commit links (0 AI credits; requires a 23step account to create and view), 30-day visual media & up to 180-day text retention, 5 GB/day media, 600 req/min per key, 1 seat.
- Team ($80/month): 15,000 runs/month pooled across up to 8 seats, 600 shared AI credits/month, CodeStamp PR cards & commit links (0 AI credits; requires a 23step account to create and view), 90-day visual media & up to 365-day text retention, teams & squads, Google Workspace auto-enable, team/engineer usage & cost analytics + CSV export, 15 GB/day media.
- Enterprise (Custom, from $12K/year): Custom or unlimited runs & credits, CodeStamp + Cloud Badge Relay for firewalled VPCs, 365+ day or keep-forever retention, Enterprise Governance Suite including Attest (SOC 2 Type II, GDPR, ISO 27001), unlimited teams/squads, SSO (Okta, Entra ID, Google Workspace), SLA, audit export, 15,000 org req/min.
- Extra AI Credit Packs (one-time top-ups; monthly allowance burns first; purchased credits NEVER expire):
  - 100 AI Credits: $15 ($0.15/credit)
  - 300 AI Credits: $40 ($0.13/credit)
  - 1,000 AI Credits: $120 ($0.12/credit)
- Billing management: Upgrade, downgrade, buy credit packs, update payment methods, download invoices, or cancel renewal anytime via Stripe Billing Portal at https://app.23step.com/app/billing. For Enterprise quotes or billing questions, email support@23step.com.`,
	},
	{
		ID:       "plugins-review",
		Title:    "Automated AI Code Review & QA Plugins",
		Category: "Marketplace",
		URL:      "https://23step.com/ai-code-review",
		Keywords: []string{
			"lastlook", "codestamp", "pr sync", "cr badges", "debtradar", "schemawatch", "polygraph",
			"testforge", "code review", "pr", "pull request", "merge", "badge", "badges", "diff",
			"shortcuts", "sabotage", "lie detector", "tests", "playwright", "cypress", "migration",
			"marketplace", "plugin", "plugins",
		},
		Summary: "Execution-backed pre-merge review plugins (LastLook, CodeStamp, DebtRadar, SchemaWatch, Polygraph, TestForge) included via shared monthly AI credits.",
		Content: `AI Code Review & Quality Plugins (https://23step.com/marketplace and https://app.23step.com/app/marketplace):
Every live 1st-party plugin is 1-click enable and draws from your plan's shared monthly AI credits (typically 1 credit per run; zero per-plugin subscriptions).
- CodeStamp (Pro, Team & Enterprise plans · 0 AI credits; requires a 23step account to stamp and view): Automatically attaches a single live CodeStamp SVG card to pull/merge requests (the SVG renders directly on GitHub, GitLab, Origin, Bitbucket, Azure DevOps, Gerrit, and self-hosted Git; clicking the CodeStamp requires signing in with a 23step account to open the step replay, switch between plugins, or run any plugin with your own AI credits) and attaches a single 23step replay link to commits. Direct CodeStamp badges are also available on self-hosted AGPL-3.0 instances for signed-in accounts.
- LastLook (1 credit; first 5 pushed/PR sessions free): Automated pre-merge review producing a 0–100 Review Score, merge verdict (Safe to merge / Review carefully / Needs verification / Blocked), must-read file diff triage, breaking API & migration checks, shortcut detection, and visual proof.
- DebtRadar (1 credit): Correlates internal agent reasoning with diffs (0–100 Cleanliness Score) to surface silent workarounds, weakened assertions, skipped tests, and disabled linters.
- SchemaWatch (1 credit): Catches breaking HTTP routes, JSON wire changes, unsafe/locking SQL migrations, and configuration drift.
- Polygraph (1 credit): Independent cross-model lie detector for coding agents—audits Say-vs-Do contradictions, prompt constraint fidelity, ML/eval tampering, and edit-revert thrash.
- TestForge (1 credit): Turns verified browser flows and bug fixes from sessions into runnable Playwright/Cypress E2E specs plus unit/regression tests.`,
	},
	{
		ID:       "plugins-docs-ops",
		Title:    "Security, Compliance, FinOps & Docs Plugins",
		Category: "Marketplace",
		URL:      "https://23step.com/marketplace",
		Keywords: []string{
			"aegis", "attest", "stride", "adr", "lore", "shiplog", "guidecraft", "techradar", "skilled",
			"owasp", "soc 2", "soc2", "gdpr", "iso 27001", "compliance", "efficiency", "agents.md",
			"wiki", "changelog", "help guide", "skill.md", "cost optimization", "finops", "dashboard",
		},
		Summary: "Aegis & Attest for security/compliance, Stride & Usage Dashboard for AI FinOps, plus ADR, ShipLog, GuideCraft, TechRadar, and Skilled for engineering docs.",
		Content: `Security, FinOps & Documentation Plugins (all 1st-party plugins use shared monthly AI credits, except Attest on Enterprise Governance):
- Aegis (1 credit): Audits sessions 0–100 against OWASP ASVS, SOC 2 Type II, GDPR, and ISO 27001:2022, checks for leaked secrets and risky shell/SQL commands, and exports SHA-256 evidence packages.
- Attest (Enterprise Governance Suite): Compliance custody & audit evidence packages for Enterprise customers (contact support@23step.com).
- Stride (1 credit) + Usage Dashboard (https://app.23step.com/app/dashboard): Attributes model tokens, prompt-cache hit rates, runtime, and errors by org, team, squad, engineer, agent, and model with CSV export; Stride scores efficiency 0–100, flags retry loops and file churn, and drafts copy-ready AGENTS.md rules.
- ADR (1 credit, on-demand only): Concise, illustrative Architecture Decision Records (context, component diagram, rejected options, consequences) exportable to docs/adr/.
- ShipLog (1 credit): Generates customer-facing changelogs, enablement playbooks, and technical upgrade notes from merged sessions.
- GuideCraft (1 credit): Converts verified browser/app sessions into annotated step-by-step visual help guides.
- TechRadar (1 credit): Live 5-ring company technology sonar tracking languages, frameworks, infra, and migrations across sessions.
- Skilled (1 credit): Distills one or more completed sessions into a reusable SKILL.md with install guides for every coding agent.`,
	},
	{
		ID:       "team-brain",
		Title:    "Shared Team Brain (Hybrid RAG Memory)",
		Category: "Features",
		URL:      "https://23step.com/#team-brain",
		Keywords: []string{
			"brain", "team brain", "memory", "rag", "recall", "recall_memory", "semantic",
			"search memory", "knowledge", "reindex", "sync memory", "app/brain",
		},
		Summary: "Shared Team Brain indexes completed run summaries, error-to-fix paths, review notes, ADR records, and plugin findings for cited Q&A in the app and `recall_memory` over MCP.",
		Content: `Shared Team Brain (included on every plan at https://app.23step.com/app/brain):
- Hybrid semantic + keyword retrieval (RAG) across your workspace's completed agent history.
- Selectively indexes high-signal records—run summaries, error-to-fix paths, modified files, human review notes, ADR records, and LastLook/DebtRadar/Stride findings (never noisy raw logs).
- Ask plain-English questions in the web app (/app/brain) and get concise answers with clickable step citations, or let coding agents query past solutions via the MCP ` + "`recall_memory`" + ` tool.
- Strictly enforces Postgres Row-Level Security (RLS) and per-step visibility (private, squad, team, org) so teammates and agents only recall work they are permitted to view.`,
	},
	{
		ID:       "mcp-and-otel",
		Title:    "MCP Server, OAuth 2.1 & OpenTelemetry API",
		Category: "Developer Docs",
		URL:      "https://23step.com/docs",
		Keywords: []string{
			"mcp", "oauth", "oauth 2.1", "pkce", "cimd", "dcr", "scopes", "otel", "opentelemetry",
			"otlp", "traces", "logs", "api", "endpoints", "v1/traces", "v1/logs", "mcp.23step.com",
			"context handoff", "vscode", "chatgpt", "developer docs",
		},
		Summary: "Connect MCP clients to https://mcp.23step.com/mcp (and /mcp/plugins) with OAuth 2.1 or scoped API keys, or stream OTLP/HTTP traces/logs to https://api.23step.com.",
		Content: `MCP Server & Developer APIs (https://23step.com/docs):
- Stateless MCP Endpoints: ` + "`https://mcp.23step.com/mcp`" + ` (runs, steps, diffs, logs, ` + "`recall_memory`" + `) and ` + "`https://mcp.23step.com/mcp/plugins`" + ` (plugin reports, comments, and review tasks).
- Authentication: Supports MCP OAuth 2.1 (default for modern clients: PKCE S256, CIMD, RFC 7591 Dynamic Client Registration, short-lived ` + "`sto_`" + ` access tokens & rotating ` + "`str_`" + ` refresh tokens via auth server ` + "`https://app.23step.com`" + `) OR static Bearer API keys (` + "`Authorization: Bearer st_...`" + `). For stdio MCP clients (Antigravity, Claude Desktop, Grok Bot), run the signed ` + "`23step mcp-proxy`" + ` CLI bridge (zero ` + "`npx`" + ` dependency).
- Scopes: ` + "`runs:read`" + `, ` + "`runs:write`" + `, ` + "`plugins:read`" + `, ` + "`plugins:comment`" + `, ` + "`plugins:tasks`" + `, ` + "`plugins:write`" + `. Every MCP read is recorded in your audit log.
- Token-efficient handoffs: Compact under-400-token run summaries let follow-up agents inspect only failing steps or specific diffs without pasting raw chat transcripts.
- OpenTelemetry Ingest: Send standard OTLP/HTTP (protobuf or JSON) GenAI traces to ` + "`https://api.23step.com/v1/traces`" + ` and logs to ` + "`https://api.23step.com/v1/logs`" + ` with a ` + "`runs:write`" + ` Bearer token.`,
	},
	{
		ID:       "security-and-privacy",
		Title:    "Security, Redaction & Data Privacy",
		Category: "Security",
		URL:      "https://23step.com/security",
		Keywords: []string{
			"security", "privacy", "secret", "secrets", "redact", "redaction", "pii", "rls",
			"row-level security", "training", "train", "data ownership", "visibility", "private",
			"public", "encryption", "https", "tls", "gpg", "pgp", "checksum", "sha256",
			"disclosure", "vulnerability", "terms", "gdpr", "subprocessors",
		},
		Summary: "Pre-storage secret scrubbing, configurable PII redaction, Postgres RLS isolation, private-by-default steps, and zero training on private customer runs.",
		Content: `Security, Privacy & Governance (https://23step.com/security & https://23step.com/privacy):
- Always-on secret scrubbing: API keys, passwords, authorization headers, cookies, and private keys are automatically redacted BEFORE storage on every run.
- Configurable PII redaction: Email redaction is ON by default and configurable per org in Settings (https://app.23step.com/app/settings). Shared plugin visuals apply irreversible pixel PII masking and EXIF stripping. Desktop capture classifies typed input by broad category rather than storing raw keystrokes.
- Multi-tenant isolation & visibility: Forced Postgres Row-Level Security (RLS) on tenant tables under a non-privileged runtime role. Steps are private by default with granular visibility controls (` + "`private`" + `, ` + "`squad`" + `, ` + "`team`" + `, ` + "`org`" + `, ` + "`public`" + `).
- Data ownership: You own your content. Private agent runs are NEVER sold or used to train foundation models.
- Supply-chain security: Official CLI releases, Homebrew, APT, RPM, and hook scripts are signed and SHA-256 verified (OpenPGP release key at https://api.23step.com/dist/23step.gpg).
- Security vulnerability disclosure: See https://23step.com/security#disclosure or https://23step.com/.well-known/security.txt, or email support@23step.com.`,
	},
	{
		ID:       "accounts-teams-auth",
		Title:    "Accounts, Sign-In, Teams & Settings",
		Category: "Account",
		URL:      "https://app.23step.com/app/account",
		Keywords: []string{
			"account", "sign in", "login", "log in", "google", "microsoft", "entra", "sso",
			"team", "squad", "squads", "organization", "org", "invite", "member", "revoke",
			"key", "keys", "delete", "settings", "log out", "logout",
		},
		Summary: "Sign in with Google or Microsoft Entra ID, manage API keys and OAuth sessions in Account, and configure teams, squads, visibility, and redaction in Settings.",
		Content: `Accounts, Authentication & Teams:
- Sign in at https://app.23step.com/app using Google Sign-In or Microsoft Entra ID (SSO with Okta/Entra ID/Google Workspace is also available on Enterprise).
- API keys & OAuth sessions (https://app.23step.com/app/account): Full static API keys (` + "`st_...`" + `) are displayed once at creation and stored as SHA-256 hashes. Revoke any API key or OAuth session immediately from Account.
- Organization (https://app.23step.com/app/organization): Switch or create workspaces, manage members, domain auto-enable, shareable invite links, teams, and squads from the profile menu.
- Settings (https://app.23step.com/app/settings): Configure retention, default visibility, email PII redaction, static API key policy, live overlay/progress bar preferences, and CodeStamp/PR badge defaults.
- Deleting runs & sessions: Delete individual runs or full sessions from https://app.23step.com/app/runs or https://app.23step.com/app/sessions.`,
	},
	{
		ID:       "troubleshooting-and-support",
		Title:    "Troubleshooting, System Status & Human Support",
		Category: "Support",
		URL:      "https://app.23step.com/status",
		Keywords: []string{
			"help", "support", "contact", "email", "human", "talk to someone", "sales", "demo",
			"status", "outage", "down", "broken", "error", "bug", "not working", "not appearing",
			"missing", "0 frames", "captured", "troubleshoot", "troubleshooting", "debug", "issue",
			"refund", "out of credits", "rate limit", "401", "403", "429",
		},
		Summary: "Run `23step doctor`, check live status at app.23step.com/status, request a demo, or email support@23step.com for human help.",
		Content: `Troubleshooting & Human Support:
- Runs not appearing after hook install:
  1. Run ` + "`23step doctor`" + ` to check auth, hook config, and release connectivity.
  2. Check credentials: ` + "`23step login --status`" + ` (or verify ` + "`~/.config/23step-otel-key`" + ` holds a ` + "`runs:write`" + ` key).
  3. Confirm ` + "`python3 --version`" + ` works in the agent's shell, and restart the coding agent after installing hooks.
  4. Check for a ` + "`.23stepignore`" + ` file or global pause (` + "`23step resume`" + `).
- Headless Chrome frames stay at 0: Ensure Chrome was launched with ` + "`--remote-debugging-address=127.0.0.1 --remote-debugging-port=9222`" + ` and inspect ` + "`/tmp/23step.log`" + `.
- Out of AI credits: Check balance, upgrade your plan, or purchase a non-expiring AI Credit Pack at https://app.23step.com/app/billing.
- Live system status & uptime: Check https://app.23step.com/status (JSON feed at https://app.23step.com/status.json).
- Human support, bugs, refunds, or Enterprise inquiries: Email support@23step.com.
- Book a live demo (no sign-in required): Visit https://app.23step.com/demo to pick a time on our calendar and share your setup.`,
	},
}

// AllArticles returns a copy of the curated support knowledge base.
func AllArticles() []Article {
	out := make([]Article, len(knowledgeBase))
	copy(out, knowledgeBase)
	return out
}

// SelectArticles ranks knowledge-base articles against the current question,
// recent conversation history, and optional page path so prompts stay compact
// and grounded on the most relevant documentation.
func SelectArticles(query string, history []Message, page string, limit int) []Article {
	if limit <= 0 {
		limit = 4
	}
	qTokens := tokenize(query)
	qLower := strings.ToLower(strings.TrimSpace(query))

	var histBuf strings.Builder
	for i := len(history) - 1; i >= 0 && i >= len(history)-4; i-- {
		if history[i].Role == "user" {
			histBuf.WriteString(" ")
			histBuf.WriteString(history[i].Content)
		}
	}
	hTokens := tokenize(histBuf.String())
	pTokens := tokenize(page)

	type scored struct {
		idx   int
		score float64
	}
	results := make([]scored, 0, len(knowledgeBase))
	for i, art := range knowledgeBase {
		s := scoreArticle(art, qLower, qTokens, hTokens, pTokens)
		results = append(results, scored{idx: i, score: s})
	}
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].score != results[j].score {
			return results[i].score > results[j].score
		}
		return results[i].idx < results[j].idx
	})

	picked := make([]Article, 0, limit)
	seen := make(map[string]bool, limit)
	for _, r := range results {
		if len(picked) >= limit {
			break
		}
		if r.score <= 0 && len(picked) > 0 {
			break
		}
		art := knowledgeBase[r.idx]
		if !seen[art.ID] {
			seen[art.ID] = true
			picked = append(picked, art)
		}
	}
	// Always ensure at least overview + troubleshooting when nothing strongly matched.
	if len(picked) == 0 || results[0].score < 2 {
		for _, fallbackID := range []string{"overview", "getting-started-cli", "pricing-and-plans", "troubleshooting-and-support"} {
			if len(picked) >= limit {
				break
			}
			if !seen[fallbackID] {
				if art, ok := articleByID(fallbackID); ok {
					seen[fallbackID] = true
					picked = append(picked, art)
				}
			}
		}
	}
	return picked
}

func articleByID(id string) (Article, bool) {
	for _, a := range knowledgeBase {
		if a.ID == id {
			return a, true
		}
	}
	return Article{}, false
}

func scoreArticle(art Article, qLower string, qTokens, hTokens, pTokens []string) float64 {
	var score float64
	titleLower := strings.ToLower(art.Title)
	catLower := strings.ToLower(art.Category)
	bodyLower := strings.ToLower(art.Summary + "\n" + art.Content)

	// Exact keyword/phrase match against full query gets a strong boost.
	for _, kw := range art.Keywords {
		kwL := strings.ToLower(kw)
		if kwL == "" {
			continue
		}
		if strings.Contains(qLower, kwL) {
			if strings.Contains(kwL, " ") {
				score += 7.0
			} else {
				score += 4.5
			}
		}
	}

	kwJoined := strings.ToLower(strings.Join(art.Keywords, " "))
	for _, tok := range qTokens {
		if len(tok) < 2 {
			continue
		}
		if strings.Contains(titleLower, tok) {
			score += 3.5
		}
		if strings.Contains(kwJoined, tok) {
			score += 2.5
		}
		if strings.Contains(catLower, tok) {
			score += 1.5
		}
		if strings.Contains(bodyLower, tok) {
			score += 0.9
		}
	}

	// Mild conversational carry-over from recent user turns.
	for _, tok := range hTokens {
		if len(tok) < 3 {
			continue
		}
		if strings.Contains(kwJoined, tok) {
			score += 0.7
		} else if strings.Contains(titleLower, tok) {
			score += 0.8
		}
	}

	// Mild page-context boost (e.g., visitor on /pricing or /app/billing).
	for _, tok := range pTokens {
		if len(tok) < 3 {
			continue
		}
		if strings.Contains(kwJoined, tok) || strings.Contains(titleLower, tok) {
			score += 0.6
		}
	}

	return score
}

var stopWords = map[string]bool{
	"a": true, "an": true, "the": true, "and": true, "or": true, "but": true,
	"is": true, "are": true, "was": true, "were": true, "be": true, "been": true,
	"to": true, "of": true, "in": true, "on": true, "at": true, "for": true,
	"with": true, "by": true, "from": true, "as": true, "into": true, "it": true,
	"this": true, "that": true, "my": true, "your": true, "our": true, "we": true,
	"i": true, "you": true, "me": true, "do": true, "does": true, "did": true,
	"can": true, "could": true, "would": true, "should": true, "will": true,
	"have": true, "has": true, "had": true, "what": true, "how": true, "where": true,
	"when": true, "why": true, "who": true, "if": true, "about": true, "there": true,
	"any": true, "all": true, "some": true, "just": true, "please": true, "hi": true,
	"hello": true, "hey": true, "thanks": true, "thank": true,
}

func tokenize(s string) []string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return nil
	}
	raw := strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.'
	})
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, w := range raw {
		w = strings.Trim(w, "-_.")
		if w == "" || stopWords[w] {
			continue
		}
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
		// Simple English stem normalization for common plurals/suffixes.
		if len(w) > 4 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			stem := strings.TrimSuffix(w, "s")
			if !stopWords[stem] && !seen[stem] {
				seen[stem] = true
				out = append(out, stem)
			}
		}
	}
	return out
}
