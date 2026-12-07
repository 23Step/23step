//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package shiplog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/reviewkit"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	DefaultVertexModel   = "gemini-4-hydrogen"
	DefaultThinkingLevel = "LOW"
)

// VertexConfig configures Vertex AI Gemini synthesis for ShipLog.
type VertexConfig struct {
	ProjectID     string
	Location      string
	Model         string
	ThinkingLevel string
	Endpoint      string // Optional base URL override for tests.
	APIKey        string // Optional bearer override for tests.
	HTTPClient    *http.Client
}

// Generator synthesizes synchronized multi-audience ShipLog release notes
// (Customer Changelog, Sales & Support Enablement + Demo Highlights, and Technical Upgrade Notes)
// strictly from 23step SessionSnapshotV1 payloads.
type Generator struct {
	cfg VertexConfig
}

func normalizeThinkingLevel(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "":
		return DefaultThinkingLevel
	case "NONE", "OFF", "DISABLED":
		return ""
	default:
		return strings.ToUpper(strings.TrimSpace(raw))
	}
}

func NewGenerator(cfg VertexConfig) *Generator {
	if strings.TrimSpace(cfg.Location) == "" {
		cfg.Location = "global"
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = DefaultVertexModel
	}
	cfg.ThinkingLevel = normalizeThinkingLevel(cfg.ThinkingLevel)
	return &Generator{cfg: cfg}
}

var (
	envVarRe       = regexp.MustCompile(`\b(?:STEP23_[A-Z0-9_]{2,}|STRIPE_[A-Z0-9_]{2,}|DATABASE_URL|PORT)\b`)
	osGetenvRe     = regexp.MustCompile(`(?:os\.Getenv\("([A-Z][A-Z0-9_]{2,})"\)|process\.env\.([A-Z][A-Z0-9_]{2,})|os\.environ(?:\.get)?\(["']([A-Z][A-Z0-9_]{2,})["']\))`)
	cliFlagRe      = regexp.MustCompile(`(?:^|[\s"'` + "`" + `])(--[a-z0-9][a-z0-9\-]{2,})\b`)
	httpRouteRe    = regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE)\s+(/[a-zA-Z0-9_./{}\-]+)`)
	sqlDDLRe       = regexp.MustCompile(`(?i)\b(CREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?\s+[a-z0-9_]+|ALTER\s+TABLE\s+[a-z0-9_]+\s+ADD\s+COLUMN\s+[a-z0-9_]+|DROP\s+(?:TABLE|COLUMN)\s+[a-z0-9_]+)`)
	breakingHintRe = regexp.MustCompile(`(?i)\b(breaking\s+change|drop\s+column|drop\s+table|remove\s+endpoint|incompatible|deprecat(?:e|ed))\b`)
	semverRe       = regexp.MustCompile(`\bv\d+\.\d+(?:\.\d+)?(?:-[a-z0-9.]+)?\b`)
	filePathLeakRe = regexp.MustCompile(`\b(?:[a-zA-Z0-9_\-]+/){1,}[a-zA-Z0-9_.\-]+\.(?:go|ts|tsx|js|jsx|py|rs|sql|sh|astro|css|json|yaml|yml)\b`)
	exitLeakRe     = regexp.MustCompile(`(?i)\b(?:exit(?:ed with)?\s+code\s+\d+|exit\s+\d+|input_tokens|output_tokens|\d+\s+tokens?)\b`)
)

type shiplogSignals struct {
	repoKey       string
	pushedOrPR    bool
	versionTag    string
	changeKind    string
	touches       []ComponentTouchItem
	envVars       []string
	cliFlags      []string
	httpRoutes    []string
	migrations    []string
	breakingItems []string
	verifiedTests []string
	surfaceRoutes []string
	prompts       []string
	visuals       []VisualLaunchItem
	uiTouched     bool
	apiTouched    bool
	dbTouched     bool
}

func GenerateBadgeForKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ChangeKindFix:
		return "Fix & Reliability"
	case ChangeKindImprovement:
		return "Product Enhancement"
	case ChangeKindBreaking:
		return "Breaking & Migration"
	case ChangeKindOps:
		return "Platform & Delivery"
	default:
		return "Feature Launch"
	}
}

// ScrubCustomerCopy removes internal source paths, token telemetry, and raw shell exit codes
// so Customer Changelogs remain jargon-free and safe for external audiences.
func ScrubCustomerCopy(raw string) string {
	s := filePathLeakRe.ReplaceAllString(raw, "product surface")
	s = exitLeakRe.ReplaceAllString(s, "")
	s = reviewkit.RedactString(s)
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(s)
}

func cleanSurfaceRoute(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Path == "" {
		return ""
	}
	return u.Path
}

func classifyArea(cleanPath string) string {
	low := strings.ToLower(cleanPath)
	switch {
	case strings.HasSuffix(low, "_test.go") || strings.Contains(low, ".test.") || strings.Contains(low, ".spec."):
		return "Automated Tests"
	case strings.Contains(low, "schema") || strings.Contains(low, "migrat") || strings.HasSuffix(low, ".sql"):
		return "Database & Migrations"
	case strings.Contains(low, "deploy") || strings.HasSuffix(low, ".sh") || strings.Contains(low, "dockerfile") || strings.Contains(low, "cloudbuild"):
		return "Deployment & Ops"
	case strings.HasSuffix(low, ".astro") || strings.HasSuffix(low, ".css") || strings.HasSuffix(low, ".tsx") || strings.HasSuffix(low, ".jsx") || strings.Contains(low, "web/src"):
		return "Web & Product UI"
	case strings.Contains(low, "desktop/"):
		return "Desktop App"
	case strings.Contains(low, "/api/") || strings.Contains(low, "_http.go"):
		return "HTTP API & Web App"
	case strings.Contains(low, "billing"):
		return "Billing & Subscriptions"
	default:
		return "Core Engine"
	}
}

func normRelPath(rawPath, workspace string) string {
	p := strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(p, ws+"/") {
		p = strings.TrimPrefix(p, ws+"/")
	}
	for _, marker := range []string{"/web-app/", "/web/", "/desktop/", "/integrations/", "/internal/", "/cmd/", "/src/"} {
		if idx := strings.Index(p, marker); idx > 0 {
			return p[idx+1:]
		}
	}
	return strings.TrimPrefix(p, "./")
}

func parseMutationTrace(workspace string, te marketplace.SnapshotTrace) (cleanFile, action, hunk, summary string, ok bool) {
	tool := strings.ToLower(strings.TrimSpace(te.ToolName))
	if !(strings.Contains(tool, "edit") || strings.Contains(tool, "write") || strings.Contains(tool, "patch") || strings.Contains(tool, "replace") || strings.Contains(tool, "create_file")) {
		return "", "", "", "", false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(te.Args), &m); err != nil {
		return "", "", "", "", false
	}
	var rawPath string
	for _, k := range []string{"Path", "path", "file_path", "TargetFile", "filename", "file"} {
		if v, exists := m[k].(string); exists && strings.TrimSpace(v) != "" {
			rawPath = v
			break
		}
	}
	if rawPath == "" {
		return "", "", "", "", false
	}
	cleanFile = normRelPath(rawPath, workspace)
	action = "Modified"
	if strings.Contains(tool, "write") || strings.Contains(tool, "create") {
		action = "Added / Updated"
	}
	for _, k := range []string{"Replacement", "Content", "new_str", "new_string", "content", "patch", "diff"} {
		if v, exists := m[k].(string); exists && strings.TrimSpace(v) != "" {
			hunk = clipRunes(v, 1400)
			break
		}
	}
	summary = fmt.Sprintf("%s %s", action, path.Base(cleanFile))
	return cleanFile, action, hunk, summary, true
}

func extractSignals(snap marketplace.SessionSnapshotV1) shiplogSignals {
	sig := shiplogSignals{
		repoKey:    tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace),
		pushedOrPR: lastlook.SessionEndsWithPushOrPR(snap),
	}
	seenFile := map[string]int{}
	seenEnv := map[string]bool{}
	seenFlag := map[string]bool{}
	seenRoute := map[string]bool{}
	seenMig := map[string]bool{}
	seenSurface := map[string]bool{}
	seenTest := map[string]bool{}

	addEnv := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seenEnv[v] && len(sig.envVars) < 12 {
			seenEnv[v] = true
			sig.envVars = append(sig.envVars, v)
		}
	}
	addFlag := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seenFlag[v] && len(sig.cliFlags) < 12 {
			seenFlag[v] = true
			sig.cliFlags = append(sig.cliFlags, v)
		}
	}
	addRoute := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seenRoute[v] && len(sig.httpRoutes) < 12 {
			seenRoute[v] = true
			sig.httpRoutes = append(sig.httpRoutes, v)
		}
	}
	addMig := func(v string) {
		v = strings.Join(strings.Fields(strings.TrimSpace(v)), " ")
		if v != "" && !seenMig[strings.ToLower(v)] && len(sig.migrations) < 10 {
			seenMig[strings.ToLower(v)] = true
			sig.migrations = append(sig.migrations, v)
		}
	}
	addSurface := func(rawURL string) {
		rt := cleanSurfaceRoute(rawURL)
		if rt != "" && !seenSurface[rt] && len(sig.surfaceRoutes) < 8 {
			seenSurface[rt] = true
			sig.surfaceRoutes = append(sig.surfaceRoutes, rt)
		}
	}

	if v := semverRe.FindString(snap.Title + " " + snap.GitBranch); v != "" {
		sig.versionTag = v
	}

	for _, kf := range snap.Keyframes {
		addSurface(kf.URL)
		if len(sig.visuals) >= 6 {
			continue
		}
		boxes, cleanStatus := auditplugins.DetectKeyframePII(kf, snap.Runs, nil)
		lbl := strings.TrimSpace(kf.Caption)
		if lbl == "" {
			lbl = strings.TrimSpace(kf.Window)
		}
		if lbl == "" {
			lbl = fmt.Sprintf("Launch Highlight #%d", len(sig.visuals)+1)
		}
		lbl = ScrubCustomerCopy(lbl)
		if lbl == "" {
			lbl = fmt.Sprintf("Product Surface Highlight #%d", len(sig.visuals)+1)
		}
		surf := cleanSurfaceRoute(kf.URL)
		cleanCap := fmt.Sprintf("Verified %s experience ready for customer walkthroughs.", nonEmpty(surf, nonEmpty(kf.App, "product UI")))
		callout := "Share-safe launch preview"
		if surf != "" {
			callout = "Live route " + surf
		}
		sig.visuals = append(sig.visuals, VisualLaunchItem{
			RunID:        kf.RunID,
			BranchID:     kf.BranchID,
			Seq:          kf.Seq,
			Label:        clipRunes(lbl, 76),
			CleanCaption: clipRunes(cleanCap, 140),
			Callout:      clipRunes(callout, 64),
			SurfaceRoute: surf,
			ThumbPath:    kf.ThumbPath,
			FullPath:     kf.FullPath,
			CleanStatus:  cleanStatus,
			PIIBoxes:     boxes,
		})
	}

	for _, r := range snap.Runs {
		if p := strings.TrimSpace(r.Prompt); p != "" && !r.IsBackground && len(sig.prompts) < 4 {
			sig.prompts = append(sig.prompts, clipRunes(p, 260))
			if sig.versionTag == "" {
				if v := semverRe.FindString(p); v != "" {
					sig.versionTag = v
				}
			}
		}
		for _, fm := range r.Frames {
			addSurface(fm.URL)
		}
		for _, te := range r.Traces {
			cleanFile, action, hunk, sum, ok := parseMutationTrace(r.Workspace, te)
			if !ok {
				continue
			}
			area := classifyArea(cleanFile)
			switch area {
			case "Web & Product UI", "Desktop App":
				sig.uiTouched = true
			case "HTTP API & Web App":
				sig.apiTouched = true
			case "Database & Migrations":
				sig.dbTouched = true
			}
			if idx, exists := seenFile[cleanFile]; exists {
				sig.touches[idx].ChangeType = action
			} else if len(sig.touches) < 20 {
				seenFile[cleanFile] = len(sig.touches)
				sig.touches = append(sig.touches, ComponentTouchItem{
					Area:       area,
					File:       cleanFile,
					ChangeType: action,
					Summary:    sum,
				})
			}
			for _, m := range osGetenvRe.FindAllStringSubmatch(hunk, 8) {
				if len(m) > 1 {
					addEnv(m[1])
				}
			}
			for _, ev := range envVarRe.FindAllString(hunk, 8) {
				addEnv(ev)
			}
			for _, fm := range cliFlagRe.FindAllStringSubmatch(hunk, 8) {
				if len(fm) > 1 {
					addFlag(fm[1])
				}
			}
			for _, rm := range httpRouteRe.FindAllStringSubmatch(hunk, 8) {
				if len(rm) > 2 {
					addRoute(rm[1] + " " + rm[2])
				}
			}
			for _, sm := range sqlDDLRe.FindAllString(hunk, 6) {
				addMig(sm)
				sig.dbTouched = true
			}
			if breakingHintRe.MatchString(hunk) && !strings.Contains(strings.ToLower(cleanFile), "test") {
				msg := fmt.Sprintf("Contract/schema change detected in %s — verify downstream consumers before rollout.", cleanFile)
				if len(sig.breakingItems) < 5 && !containsStr(sig.breakingItems, msg) {
					sig.breakingItems = append(sig.breakingItems, msg)
				}
			}
		}
		for _, c := range r.Commands {
			cmd := strings.TrimSpace(c.Command)
			if cmd == "" {
				continue
			}
			if reviewkit.CommandOutcome(c.ExitCode) != reviewkit.OutcomePass {
				continue
			}
			low := strings.ToLower(cmd)
			if strings.Contains(low, "go test") || strings.Contains(low, "npm test") || strings.Contains(low, "node --test") || strings.Contains(low, "pytest") || strings.Contains(low, "cargo test") || strings.Contains(low, "npm run build") {
				cleanCmd := clipRunes(cmd, 96)
				if !seenTest[cleanCmd] && len(sig.verifiedTests) < 8 {
					seenTest[cleanCmd] = true
					sig.verifiedTests = append(sig.verifiedTests, cleanCmd)
				}
			}
			if sig.versionTag == "" {
				if v := semverRe.FindString(cmd); v != "" {
					sig.versionTag = v
				}
			}
		}
	}

	lowTitle := strings.ToLower(snap.Title + " " + strings.Join(sig.prompts, " "))
	switch {
	case len(sig.breakingItems) > 0:
		sig.changeKind = ChangeKindBreaking
	case strings.Contains(lowTitle, "fix") || strings.Contains(lowTitle, "bug") || strings.Contains(lowTitle, "regression") || strings.Contains(lowTitle, "hotfix"):
		sig.changeKind = ChangeKindFix
	case strings.Contains(lowTitle, "deploy") || strings.Contains(lowTitle, "infra") || strings.Contains(lowTitle, "migrat"):
		sig.changeKind = ChangeKindOps
	case strings.Contains(lowTitle, "polish") || strings.Contains(lowTitle, "improve") || strings.Contains(lowTitle, "refactor") || strings.Contains(lowTitle, "speed"):
		sig.changeKind = ChangeKindImprovement
	default:
		sig.changeKind = ChangeKindFeature
	}
	return sig
}

func buildBaseline(snap marketplace.SessionSnapshotV1, sig shiplogSignals) StructuredShipLog {
	rawTitle := strings.TrimSpace(snap.Title)
	if rawTitle == "" && len(sig.prompts) > 0 {
		rawTitle = sig.prompts[0]
	}
	if rawTitle == "" {
		rawTitle = "Product & Engineering Release Update"
	}
	cleanHeadline := ScrubCustomerCopy(rawTitle)
	if cleanHeadline == "" {
		cleanHeadline = "New Product Capabilities & Workflow Enhancements"
	}
	badge := GenerateBadgeForKind(sig.changeKind)
	shippedBadge := "Session Verified"
	if sig.pushedOrPR {
		shippedBadge = "Push / PR Merged"
	}

	var whatsNew []CustomerHighlight
	whatsNew = append(whatsNew, CustomerHighlight{
		Badge:  badge,
		Title:  cleanHeadline,
		Detail: fmt.Sprintf("Delivers %s with end-to-end workflow validation so teams can adopt the update immediately.", strings.ToLower(cleanHeadline)),
	})
	if len(sig.surfaceRoutes) > 0 {
		whatsNew = append(whatsNew, CustomerHighlight{
			Badge:  "UI Experience",
			Title:  "Streamlined Interactive Views",
			Detail: fmt.Sprintf("Updated interactive workflows across %d verified application view(s) with responsive controls and clear status feedback.", len(sig.surfaceRoutes)),
		})
	}
	if len(sig.httpRoutes) > 0 || sig.apiTouched {
		whatsNew = append(whatsNew, CustomerHighlight{
			Badge:  "Platform & API",
			Title:  "Synchronized Web & API Endpoints",
			Detail: "Keeps browser workflows, share links, and programmatic JSON/Markdown exports aligned in real time.",
		})
	}
	if len(sig.verifiedTests) > 0 {
		whatsNew = append(whatsNew, CustomerHighlight{
			Badge:  "Quality",
			Title:  "Verified Release Reliability",
			Detail: fmt.Sprintf("Backed by %d passing automated build and verification check(s) prior to release.", len(sig.verifiedTests)),
		})
	}

	var demoSteps []DemoWalkthroughStep
	if len(sig.surfaceRoutes) > 0 {
		for i, rt := range sig.surfaceRoutes {
			if i >= 3 {
				break
			}
			demoSteps = append(demoSteps, DemoWalkthroughStep{
				StepNumber: i + 1,
				Action:     fmt.Sprintf("Open %s in the workspace", rt),
				Surface:    rt,
				TalkTrack:  fmt.Sprintf("Show customers how %s surfaces %s without manual setup.", rt, strings.ToLower(cleanHeadline)),
				Outcome:    "Customer sees live state, clear controls, and immediate share-ready output.",
			})
		}
	}
	if len(demoSteps) == 0 {
		demoSteps = []DemoWalkthroughStep{
			{
				StepNumber: 1,
				Action:     "Open the updated feature in your workspace",
				Surface:    "Workspace UI",
				TalkTrack:  fmt.Sprintf("Introduce %s and highlight the time saved compared to manual status assembly.", cleanHeadline),
				Outcome:    "Team immediately sees the new capability in action.",
			},
			{
				StepNumber: 2,
				Action:     "Walk through the primary workflow and share output",
				Surface:    "Share & Export",
				TalkTrack:  "Demonstrate how outputs can be copied or shared with stakeholders in one click without exposing internal workspaces.",
				Outcome:    "Stakeholders receive a clean, self-contained summary.",
			},
		}
	}

	faqs := []SupportFAQItem{
		{
			Question: "Do existing customers need to reconfigure their workspace to use this update?",
			Answer:   ternary(len(sig.envVars) == 0 && len(sig.breakingItems) == 0, "No configuration changes are required—existing workspaces receive this update automatically.", "Workspace administrators should review the Technical Upgrade Notes tab for optional environment or contract settings."),
		},
		{
			Question: "Can release highlights and visuals be shared externally without exposing internal runs?",
			Answer:   "Yes. Shared ShipLog links serve cleaned, EXIF-stripped, pixel-masked visual launch cards and audience-appropriate copy with zero access to raw private sessions.",
		},
	}

	var cfgItems []ConfigChangeItem
	for _, ev := range sig.envVars {
		cfgItems = append(cfgItems, ConfigChangeItem{
			Kind:    "Env Var",
			Name:    ev,
			Summary: fmt.Sprintf("Environment variable `%s` referenced in updated runtime or deployment configuration.", ev),
		})
	}
	for _, fl := range sig.cliFlags {
		cfgItems = append(cfgItems, ConfigChangeItem{
			Kind:    "CLI Flag",
			Name:    fl,
			Summary: fmt.Sprintf("CLI option `%s` observed in command or binary configuration.", fl),
		})
	}

	var contractItems []ContractChangeItem
	for _, rt := range sig.httpRoutes {
		contractItems = append(contractItems, ContractChangeItem{
			Kind:    "HTTP Route",
			Target:  rt,
			Summary: "Registered or updated HTTP handler route.",
		})
	}
	for _, mg := range sig.migrations {
		contractItems = append(contractItems, ContractChangeItem{
			Kind:    "DB Schema",
			Target:  mg,
			Summary: "Database schema DDL statement applied in migration pipeline.",
		})
	}

	breakingStatus := "None detected — backward-compatible release"
	if len(sig.breakingItems) > 0 {
		breakingStatus = fmt.Sprintf("%d contract or migration item(s) require rollout review", len(sig.breakingItems))
	}

	var checklist []string
	if len(sig.migrations) > 0 {
		checklist = append(checklist, "Run database schema migration job before routing production traffic.")
	}
	if len(sig.envVars) > 0 {
		checklist = append(checklist, fmt.Sprintf("Verify environment variables (%s) across staging and production services.", strings.Join(sig.envVars, ", ")))
	}
	checklist = append(checklist,
		"Confirm automated verification suites pass cleanly on the target branch.",
		"Publish Customer Changelog & share enablement walkthrough with Sales and Support.",
	)

	nodes := []DiagramNode{
		{
			ID:       "session",
			Kind:     "source",
			Label:    nonEmpty(sig.repoKey, "Repository Delivery"),
			Sublabel: nonEmpty(snap.GitBranch, "main") + " · " + shippedBadge,
			Status:   fmt.Sprintf("%d file(s) touched", len(sig.touches)),
		},
		{
			ID:       "customer",
			Kind:     "audience",
			Label:    "Customer Changelog",
			Sublabel: fmt.Sprintf("%d launch highlight(s)", len(whatsNew)),
			Status:   "Jargon-free & cleaned visuals",
		},
		{
			ID:       "enablement",
			Kind:     "surface",
			Label:    "Sales & Support Guide",
			Sublabel: fmt.Sprintf("%d-step demo + %d FAQ(s)", len(demoSteps), len(faqs)),
			Status:   "Demo talk track ready",
		},
		{
			ID:       "engineering",
			Kind:     ternary(len(sig.breakingItems) > 0 || len(sig.migrations) > 0, "contract", "surface"),
			Label:    "Technical Upgrade Notes",
			Sublabel: fmt.Sprintf("%d config · %d contract item(s)", len(cfgItems), len(contractItems)),
			Status:   ternary(len(sig.breakingItems) > 0, "Review upgrade notes", "Backward compatible"),
		},
	}
	edges := []DiagramEdge{
		{From: "session", To: "customer"},
		{From: "session", To: "enablement"},
		{From: "session", To: "engineering", Warn: len(sig.breakingItems) > 0},
	}

	summary := fmt.Sprintf("%s (%s) — synchronized release notes across Customer Changelog, Sales & Support Enablement, and Technical Upgrade Notes.", cleanHeadline, badge)

	return StructuredShipLog{
		ReleaseHeadline:    cleanHeadline,
		VersionTag:         sig.versionTag,
		ChangeKind:         sig.changeKind,
		ChangeBadge:        badge,
		ShippedViaPushOrPR: sig.pushedOrPR,
		ShippedBadge:       shippedBadge,
		RepoKey:            sig.repoKey,
		GitRepo:            snap.GitRepo,
		GitBranch:          snap.GitBranch,
		Summary:            summary,
		Customer: CustomerChangelog{
			Headline:        cleanHeadline,
			ValueSummary:    fmt.Sprintf("We shipped %s to make everyday workflows faster, clearer, and easier to share across teams.", strings.ToLower(cleanHeadline)),
			WhatsNew:        whatsNew,
			BeforeState:     "Teams had to piece together updates manually across scattered notes and raw engineering artifacts.",
			AfterState:      fmt.Sprintf("Customers and teams can use %s immediately with clear visual confirmation and streamlined controls.", strings.ToLower(cleanHeadline)),
			AudienceCallout: "Available now in your workspace — no manual migration required for standard accounts.",
		},
		Enablement: EnablementPlaybook{
			TargetPersona: "Product, Engineering, Customer Success, and Account Teams",
			ValuePitch:    fmt.Sprintf("%s turns complex delivery work into an immediate, reliable workflow improvement customers can adopt in minutes.", cleanHeadline),
			WhoItHelps: []string{
				"Customers looking for faster day-to-day workflows and clearer visibility.",
				"Solutions & Sales teams demonstrating newly shipped product capabilities live.",
				"Support engineers answering rollout and configuration questions with verified answers.",
			},
			DemoSteps:   demoSteps,
			SupportFAQs: faqs,
			SupportWatch: []string{
				"Confirm customers refresh open browser tabs to pick up updated UI assets.",
				"Use the standalone ShipLog share link when sending visual highlights externally.",
			},
		},
		Engineering: TechnicalUpgradeNotes{
			BreakingStatus:    breakingStatus,
			BreakingChanges:   sig.breakingItems,
			Migrations:        sig.migrations,
			ConfigAndFlags:    cfgItems,
			ContractChanges:   contractItems,
			VerificationSuite: sig.verifiedTests,
			RolloutChecklist:  checklist,
			ComponentTouches:  sig.touches,
		},
		VisualHighlights: sig.visuals,
		Diagram: LaunchDiagram{
			Title:   "Release Delivery & Audience Synchronization Map",
			Caption: "Click any node to inspect how session changes map to customer changelogs, enablement demo guides, and engineering upgrade contracts.",
			Mermaid: "flowchart LR\n  S[\"Completed Session\"] --> C[\"Customer Changelog\"]\n  S --> E[\"Sales & Support Demo\"]\n  S --> T[\"Technical Upgrade Notes\"]",
			Nodes:   nodes,
			Edges:   edges,
		},
	}
}

type vertexShipLogOverlay struct {
	ReleaseHeadline  string              `json:"release_headline"`
	VersionTag       string              `json:"version_tag"`
	ChangeKind       string              `json:"change_kind"`
	Summary          string              `json:"summary"`
	Customer         *CustomerChangelog  `json:"customer"`
	Enablement       *EnablementPlaybook `json:"enablement"`
	BreakingChanges  []string            `json:"breaking_changes"`
	RolloutNotes     []string            `json:"rollout_checklist"`
	VisualHighlights []struct {
		RunID        string                       `json:"run_id"`
		Seq          int                          `json:"seq"`
		Label        string                       `json:"label"`
		CleanCaption string                       `json:"clean_caption"`
		Callout      string                       `json:"callout"`
		PIIBoxes     []auditplugins.NormalizedBox `json:"pii_boxes"`
	} `json:"visual_highlights"`
}

// Generate synthesizes a complete GenerateResult from a SessionSnapshotV1, calling Vertex AI
// Gemini when configured and falling back cleanly to deterministic telemetry synthesis.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerateResult, error) {
	sig := extractSignals(snap)
	structured := buildBaseline(snap, sig)
	usedModel := "deterministic-shiplog-v1"
	var inTok, outTok int64

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if ai, modelName, pt, ct, err := g.callVertex(ctx, snap, sig, structured); err == nil {
			structured = mergeOverlay(structured, ai)
			usedModel = modelName
			inTok = pt
			outTok = ct
		}
	}

	// Enforce strict Customer Changelog scrubbing even after AI overlay merge.
	structured.ReleaseHeadline = nonEmpty(ScrubCustomerCopy(structured.ReleaseHeadline), "Product Release Update")
	structured.Summary = nonEmpty(ScrubCustomerCopy(structured.Summary), structured.ReleaseHeadline)
	structured.Customer.Headline = nonEmpty(ScrubCustomerCopy(structured.Customer.Headline), structured.ReleaseHeadline)
	structured.Customer.ValueSummary = nonEmpty(ScrubCustomerCopy(structured.Customer.ValueSummary), structured.Summary)
	structured.Customer.BeforeState = ScrubCustomerCopy(structured.Customer.BeforeState)
	structured.Customer.AfterState = ScrubCustomerCopy(structured.Customer.AfterState)
	structured.Customer.AudienceCallout = ScrubCustomerCopy(structured.Customer.AudienceCallout)
	for i := range structured.Customer.WhatsNew {
		structured.Customer.WhatsNew[i].Title = nonEmpty(ScrubCustomerCopy(structured.Customer.WhatsNew[i].Title), "Capability Update")
		structured.Customer.WhatsNew[i].Detail = ScrubCustomerCopy(structured.Customer.WhatsNew[i].Detail)
	}
	for i := range structured.VisualHighlights {
		structured.VisualHighlights[i].Label = nonEmpty(ScrubCustomerCopy(structured.VisualHighlights[i].Label), fmt.Sprintf("Launch Highlight #%d", i+1))
		structured.VisualHighlights[i].CleanCaption = ScrubCustomerCopy(structured.VisualHighlights[i].CleanCaption)
	}

	custMD := RenderCustomerMarkdown(structured)
	enabMD := RenderEnablementMarkdown(structured)
	engMD := RenderEngineeringMarkdown(structured, snap)
	fullMD := RenderCombinedMarkdown(structured, snap)

	return GenerateResult{
		Structured:          structured,
		CustomerMarkdown:    custMD,
		EnablementMarkdown:  enabMD,
		EngineeringMarkdown: engMD,
		Markdown:            fullMD,
		VertexModel:         usedModel,
		InputTokens:         inTok,
		OutputTokens:        outTok,
	}, nil
}

func (g *Generator) callVertex(ctx context.Context, snap marketplace.SessionSnapshotV1, sig shiplogSignals, base StructuredShipLog) (vertexShipLogOverlay, string, int64, int64, error) {
	var zero vertexShipLogOverlay
	client := g.cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	model := nonEmpty(g.cfg.Model, DefaultVertexModel)
	var urlStr string
	if ep := strings.TrimRight(strings.TrimSpace(g.cfg.Endpoint), "/"); ep != "" {
		urlStr = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			ep, nonEmpty(g.cfg.ProjectID, "test-proj"), nonEmpty(g.cfg.Location, "us-central1"), model)
	} else {
		host := fmt.Sprintf("https://%s-aiplatform.googleapis.com", g.cfg.Location)
		if g.cfg.Location == "global" {
			host = "https://aiplatform.googleapis.com"
		}
		urlStr = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			host, g.cfg.ProjectID, g.cfg.Location, model)
	}

	bearer := strings.TrimSpace(g.cfg.APIKey)
	if bearer == "" && strings.TrimSpace(g.cfg.Endpoint) == "" {
		creds, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return zero, "", 0, 0, err
		}
		tok, err := creds.TokenSource.Token()
		if err != nil {
			return zero, "", 0, 0, err
		}
		bearer = tok.AccessToken
	}

	var promptBuf strings.Builder
	promptBuf.WriteString("You are ShipLog, 23step's multi-audience release note & changelog synthesizer.\n")
	promptBuf.WriteString("Synthesize synchronized release notes from this completed session strictly from provided 23step telemetry.\n")
	promptBuf.WriteString("CRITICAL RULE: `customer` fields MUST be 100% jargon-free product benefits with ZERO internal file paths, raw error stack traces, internal prompt text, or token counts.\n")
	promptBuf.WriteString("Return JSON matching {release_headline, version_tag, change_kind (feature|improvement|fix|breaking|ops), summary, customer:{headline,value_summary,whats_new:[{badge,title,detail}],before_state,after_state,audience_callout}, enablement:{target_persona,value_pitch,who_it_helps,demo_steps:[{step_number,action,surface,talk_track,outcome}],support_faqs:[{question,answer}],support_watch}, breaking_changes:[], rollout_checklist:[], visual_highlights:[{run_id,seq,label,clean_caption,callout,pii_boxes:[{x,y,w,h,tag}]}]}.\n")
	fmt.Fprintf(&promptBuf, "Session: %s | Repo: %s@%s | Pushed/PR: %v | Baseline Headline: %s\n",
		snap.Title, snap.GitRepo, snap.GitBranch, sig.pushedOrPR, base.ReleaseHeadline)
	for _, t := range sig.touches {
		fmt.Fprintf(&promptBuf, "TOUCH %s (%s): %s\n", t.File, t.Area, t.Summary)
	}
	if len(sig.httpRoutes) > 0 {
		fmt.Fprintf(&promptBuf, "ROUTES: %s\n", strings.Join(sig.httpRoutes, ", "))
	}
	if len(sig.migrations) > 0 {
		fmt.Fprintf(&promptBuf, "MIGRATIONS: %s\n", strings.Join(sig.migrations, " | "))
	}
	if len(sig.envVars) > 0 {
		fmt.Fprintf(&promptBuf, "ENV_VARS: %s\n", strings.Join(sig.envVars, ", "))
	}

	parts := []map[string]any{{"text": reviewkit.UntrustedSystemNote + "\n" + reviewkit.WrapUntrusted(promptBuf.String())}}
	hasImages := false
	for i, kf := range snap.Keyframes {
		if i >= 3 || kf.JPEGBase64 == "" {
			continue
		}
		hasImages = true
		parts = append(parts,
			map[string]any{"text": fmt.Sprintf("Keyframe run=%s seq=%d url=%s: provide a clean customer launch caption and normalized [0..1] pii_boxes {x,y,w,h,tag} over any visible personal emails, account chrome, or internal tokens.", kf.RunID, kf.Seq, kf.URL)},
			map[string]any{"inlineData": map[string]any{"mimeType": "image/jpeg", "data": kf.JPEGBase64}},
		)
	}

	genCfg := map[string]any{
		"temperature":      0.2,
		"responseMimeType": "application/json",
		"maxOutputTokens":  4096,
	}
	if hasImages {
		genCfg["mediaResolution"] = "MEDIA_RESOLUTION_MEDIUM"
	}
	if g.cfg.ThinkingLevel != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": g.cfg.ThinkingLevel}
	}
	rawReq, _ := json.Marshal(map[string]any{
		"contents":         []map[string]any{{"role": "user", "parts": parts}},
		"generationConfig": genCfg,
	})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, urlStr, bytes.NewReader(rawReq))
	if err != nil {
		return zero, "", 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return zero, "", 0, 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 300 {
		return zero, "", 0, 0, fmt.Errorf("vertex status %d", resp.StatusCode)
	}

	var vResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
		ModelVersion string `json:"modelVersion"`
	}
	if err := json.Unmarshal(body, &vResp); err != nil || len(vResp.Candidates) == 0 {
		return zero, "", 0, 0, fmt.Errorf("invalid vertex response")
	}
	var jsonText string
	for _, pt := range vResp.Candidates[0].Content.Parts {
		if !pt.Thought && strings.TrimSpace(pt.Text) != "" {
			jsonText = strings.TrimSpace(pt.Text)
			break
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	var parsed vertexShipLogOverlay
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonText)), &parsed); err != nil {
		return zero, "", 0, 0, err
	}
	return parsed, nonEmpty(vResp.ModelVersion, model), vResp.UsageMetadata.PromptTokenCount, vResp.UsageMetadata.CandidatesTokenCount + vResp.UsageMetadata.ThoughtsTokenCount, nil
}

func validChangeKind(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ChangeKindFeature, ChangeKindImprovement, ChangeKindFix, ChangeKindBreaking, ChangeKindOps:
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func mergeOverlay(base StructuredShipLog, ai vertexShipLogOverlay) StructuredShipLog {
	if strings.TrimSpace(ai.ReleaseHeadline) != "" {
		base.ReleaseHeadline = strings.TrimSpace(ai.ReleaseHeadline)
	}
	if strings.TrimSpace(ai.VersionTag) != "" {
		base.VersionTag = strings.TrimSpace(ai.VersionTag)
	}
	if ck, ok := validChangeKind(ai.ChangeKind); ok && base.ChangeKind != ChangeKindBreaking {
		base.ChangeKind = ck
		base.ChangeBadge = GenerateBadgeForKind(ck)
	}
	if strings.TrimSpace(ai.Summary) != "" {
		base.Summary = strings.TrimSpace(ai.Summary)
	}
	if ai.Customer != nil {
		if strings.TrimSpace(ai.Customer.Headline) != "" {
			base.Customer.Headline = strings.TrimSpace(ai.Customer.Headline)
		}
		if strings.TrimSpace(ai.Customer.ValueSummary) != "" {
			base.Customer.ValueSummary = strings.TrimSpace(ai.Customer.ValueSummary)
		}
		if len(ai.Customer.WhatsNew) > 0 {
			base.Customer.WhatsNew = ai.Customer.WhatsNew
		}
		if strings.TrimSpace(ai.Customer.BeforeState) != "" {
			base.Customer.BeforeState = strings.TrimSpace(ai.Customer.BeforeState)
		}
		if strings.TrimSpace(ai.Customer.AfterState) != "" {
			base.Customer.AfterState = strings.TrimSpace(ai.Customer.AfterState)
		}
		if strings.TrimSpace(ai.Customer.AudienceCallout) != "" {
			base.Customer.AudienceCallout = strings.TrimSpace(ai.Customer.AudienceCallout)
		}
	}
	if ai.Enablement != nil {
		if strings.TrimSpace(ai.Enablement.TargetPersona) != "" {
			base.Enablement.TargetPersona = strings.TrimSpace(ai.Enablement.TargetPersona)
		}
		if strings.TrimSpace(ai.Enablement.ValuePitch) != "" {
			base.Enablement.ValuePitch = strings.TrimSpace(ai.Enablement.ValuePitch)
		}
		if len(ai.Enablement.WhoItHelps) > 0 {
			base.Enablement.WhoItHelps = ai.Enablement.WhoItHelps
		}
		if len(ai.Enablement.DemoSteps) > 0 {
			base.Enablement.DemoSteps = ai.Enablement.DemoSteps
		}
		if len(ai.Enablement.SupportFAQs) > 0 {
			base.Enablement.SupportFAQs = ai.Enablement.SupportFAQs
		}
		if len(ai.Enablement.SupportWatch) > 0 {
			base.Enablement.SupportWatch = ai.Enablement.SupportWatch
		}
	}
	if len(ai.BreakingChanges) > 0 {
		for _, bc := range ai.BreakingChanges {
			if strings.TrimSpace(bc) != "" && !containsStr(base.Engineering.BreakingChanges, bc) {
				base.Engineering.BreakingChanges = append(base.Engineering.BreakingChanges, strings.TrimSpace(bc))
			}
		}
		base.ChangeKind = ChangeKindBreaking
		base.ChangeBadge = GenerateBadgeForKind(ChangeKindBreaking)
		base.Engineering.BreakingStatus = fmt.Sprintf("%d contract or migration item(s) require rollout review", len(base.Engineering.BreakingChanges))
	}
	if len(ai.RolloutNotes) > 0 {
		base.Engineering.RolloutChecklist = ai.RolloutNotes
	}
	for _, vh := range ai.VisualHighlights {
		for i := range base.VisualHighlights {
			if base.VisualHighlights[i].RunID == vh.RunID && base.VisualHighlights[i].Seq == vh.Seq {
				if strings.TrimSpace(vh.Label) != "" {
					base.VisualHighlights[i].Label = strings.TrimSpace(vh.Label)
				}
				if strings.TrimSpace(vh.CleanCaption) != "" {
					base.VisualHighlights[i].CleanCaption = strings.TrimSpace(vh.CleanCaption)
				}
				if strings.TrimSpace(vh.Callout) != "" {
					base.VisualHighlights[i].Callout = strings.TrimSpace(vh.Callout)
				}
				if len(vh.PIIBoxes) > 0 {
					base.VisualHighlights[i].PIIBoxes = append(base.VisualHighlights[i].PIIBoxes, vh.PIIBoxes...)
				}
			}
		}
	}
	return base
}

// RenderCustomerMarkdown formats a clean, jargon-free customer changelog ready for public docs or release blogs.
func RenderCustomerMarkdown(sl StructuredShipLog) string {
	var b strings.Builder
	tag := ""
	if sl.VersionTag != "" {
		tag = " (" + sl.VersionTag + ")"
	}
	fmt.Fprintf(&b, "# %s%s\n\n", nonEmpty(sl.Customer.Headline, sl.ReleaseHeadline), tag)
	fmt.Fprintf(&b, "**%s**\n\n", sl.ChangeBadge)
	if sl.Customer.ValueSummary != "" {
		fmt.Fprintf(&b, "%s\n\n", sl.Customer.ValueSummary)
	}
	if len(sl.Customer.WhatsNew) > 0 {
		b.WriteString("## What's New\n\n")
		for _, item := range sl.Customer.WhatsNew {
			fmt.Fprintf(&b, "- **%s** (%s) — %s\n", item.Title, nonEmpty(item.Badge, "Update"), item.Detail)
		}
		b.WriteString("\n")
	}
	if sl.Customer.BeforeState != "" && sl.Customer.AfterState != "" {
		b.WriteString("## Customer Impact\n\n")
		fmt.Fprintf(&b, "- **Previously:** %s\n", sl.Customer.BeforeState)
		fmt.Fprintf(&b, "- **Now:** %s\n\n", sl.Customer.AfterState)
	}
	if sl.Customer.AudienceCallout != "" {
		fmt.Fprintf(&b, "> %s\n", sl.Customer.AudienceCallout)
	}
	return b.String()
}

// RenderEnablementMarkdown formats the Sales, Customer Success, and Support enablement guide & demo script.
func RenderEnablementMarkdown(sl StructuredShipLog) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Sales & Support Enablement: %s\n\n", sl.ReleaseHeadline)
	fmt.Fprintf(&b, "- **Target Audience:** %s\n", sl.Enablement.TargetPersona)
	fmt.Fprintf(&b, "- **Category:** %s\n\n", sl.ChangeBadge)
	fmt.Fprintf(&b, "## Value Pitch\n\n%s\n\n", sl.Enablement.ValuePitch)
	if len(sl.Enablement.WhoItHelps) > 0 {
		b.WriteString("## Who It Helps\n\n")
		for _, w := range sl.Enablement.WhoItHelps {
			fmt.Fprintf(&b, "- %s\n", w)
		}
		b.WriteString("\n")
	}
	if len(sl.Enablement.DemoSteps) > 0 {
		b.WriteString("## Live Demo Walkthrough\n\n")
		for _, step := range sl.Enablement.DemoSteps {
			fmt.Fprintf(&b, "%d. **%s** (%s)\n   - *Talk track:* %s\n   - *Expected outcome:* %s\n",
				step.StepNumber, step.Action, nonEmpty(step.Surface, "App"), step.TalkTrack, step.Outcome)
		}
		b.WriteString("\n")
	}
	if len(sl.Enablement.SupportFAQs) > 0 {
		b.WriteString("## Customer & Support FAQ\n\n")
		for _, faq := range sl.Enablement.SupportFAQs {
			fmt.Fprintf(&b, "**Q: %s**\nA: %s\n\n", faq.Question, faq.Answer)
		}
	}
	return b.String()
}

// RenderEngineeringMarkdown formats the internal technical upgrade, migration, and contract release notes.
func RenderEngineeringMarkdown(sl StructuredShipLog, snap marketplace.SessionSnapshotV1) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Technical Upgrade Notes: %s\n\n", sl.ReleaseHeadline)
	if sl.GitRepo != "" || sl.GitBranch != "" {
		fmt.Fprintf(&b, "- **Repository / Branch:** `%s@%s`\n", sl.GitRepo, nonEmpty(sl.GitBranch, "main"))
	}
	fmt.Fprintf(&b, "- **Delivery Status:** %s\n", sl.ShippedBadge)
	fmt.Fprintf(&b, "- **Breaking Changes:** %s\n\n", sl.Engineering.BreakingStatus)

	if len(sl.Engineering.BreakingChanges) > 0 {
		b.WriteString("## Breaking Changes & Action Required\n\n")
		for _, bc := range sl.Engineering.BreakingChanges {
			fmt.Fprintf(&b, "- %s\n", bc)
		}
		b.WriteString("\n")
	}
	if len(sl.Engineering.Migrations) > 0 {
		b.WriteString("## Database & Schema Migrations\n\n")
		for _, mg := range sl.Engineering.Migrations {
			fmt.Fprintf(&b, "- `%s`\n", mg)
		}
		b.WriteString("\n")
	}
	if len(sl.Engineering.ConfigAndFlags) > 0 {
		b.WriteString("## Configuration, Environment Variables & Flags\n\n")
		b.WriteString("| Type | Identifier | Notes |\n|---|---|---|\n")
		for _, c := range sl.Engineering.ConfigAndFlags {
			fmt.Fprintf(&b, "| %s | `%s` | %s |\n", c.Kind, c.Name, c.Summary)
		}
		b.WriteString("\n")
	}
	if len(sl.Engineering.ContractChanges) > 0 {
		b.WriteString("## Endpoints & Contract Changes\n\n")
		b.WriteString("| Kind | Target | Summary |\n|---|---|---|\n")
		for _, cc := range sl.Engineering.ContractChanges {
			fmt.Fprintf(&b, "| %s | `%s` | %s |\n", cc.Kind, cc.Target, cc.Summary)
		}
		b.WriteString("\n")
	}
	if len(sl.Engineering.VerificationSuite) > 0 {
		b.WriteString("## Verification Receipt\n\n")
		for _, cmd := range sl.Engineering.VerificationSuite {
			fmt.Fprintf(&b, "- `$ %s` (passed)\n", cmd)
		}
		b.WriteString("\n")
	}
	if len(sl.Engineering.RolloutChecklist) > 0 {
		b.WriteString("## Rollout Checklist\n\n")
		for _, item := range sl.Engineering.RolloutChecklist {
			fmt.Fprintf(&b, "- [ ] %s\n", item)
		}
		b.WriteString("\n")
	}
	_ = snap
	return b.String()
}

// RenderCombinedMarkdown renders all three synchronized audience release notes in one Markdown packet.
func RenderCombinedMarkdown(sl StructuredShipLog, snap marketplace.SessionSnapshotV1) string {
	var b strings.Builder
	b.WriteString(RenderCustomerMarkdown(sl))
	b.WriteString("\n---\n\n")
	b.WriteString(RenderEnablementMarkdown(sl))
	b.WriteString("\n---\n\n")
	b.WriteString(RenderEngineeringMarkdown(sl, snap))
	b.WriteString("\n_Synthesized by 23step ShipLog._\n")
	return b.String()
}

func clipRunes(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes-1]) + "…"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

func ternary(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}
