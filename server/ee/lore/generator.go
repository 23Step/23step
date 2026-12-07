//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package lore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/reviewkit"
	"github.com/23Step/23step/server/internal/tenant"
)

// Generator synthesizes simple, evergreen feature & engineering handoff docs
// (feature overview, fixes made, design diagrams, decisions, onboarding, and gaps)
// from 23step SessionSnapshotV1 payloads via Vertex AI Gemini, with a clean
// deterministic synthesizer when Vertex credentials are unconfigured.
type Generator struct {
	cfg lastlook.VertexConfig
}

func NewGenerator(cfg lastlook.VertexConfig) *Generator {
	if strings.TrimSpace(cfg.Location) == "" {
		cfg.Location = "global"
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = lastlook.DefaultVertexModel
	}
	if strings.TrimSpace(cfg.DeepModel) == "" {
		cfg.DeepModel = lastlook.DefaultDeepVertexModel
	}
	if strings.TrimSpace(cfg.ThinkingLevel) == "" {
		cfg.ThinkingLevel = lastlook.DefaultThinkingLevel
	}
	return &Generator{cfg: cfg}
}

var (
	nonSlugRe       = regexp.MustCompile(`[^a-z0-9]+`)
	envVarRe        = regexp.MustCompile(`\b(?:STEP23_[A-Z0-9_]{2,}|STRIPE_[A-Z0-9_]{2,}|DATABASE_URL|PORT|VERTEX_[A-Z0-9_]{2,}|TEMPORAL_[A-Z0-9_]{2,})\b`)
	osGetenvRe      = regexp.MustCompile(`(?:os\.Getenv\("([A-Z][A-Z0-9_]{2,})"\)|process\.env\.([A-Z][A-Z0-9_]{2,})|os\.environ(?:\.get)?\(["']([A-Z][A-Z0-9_]{2,})["']\))`)
	cliFlagRe       = regexp.MustCompile(`(?:^|[\s"'` + "`" + `])(--[a-z][a-z0-9\-]{2,})\b`)
	httpRouteRe     = regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE)\s+(/[a-zA-Z0-9_./{}\-]+)`)
	sqlDDLRe        = regexp.MustCompile(`(?i)\b(CREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?\s+[a-z0-9_]+|ALTER\s+TABLE\s+[a-z0-9_]+\s+ADD\s+COLUMN\s+[a-z0-9_]+)`)
	todoLineRe      = regexp.MustCompile(`(?i)\b(TODO|FIXME|HACK|XXX)\b[:\s-]*(.*)`)
	skipTestRe      = regexp.MustCompile(`(?i)\b(?:t\.Skip|test\.skip|it\.skip|describe\.skip|pytest\.mark\.skip|@unittest\.skip)\s*\(([^)]*)\)`)
	decisionHintRe  = regexp.MustCompile(`(?i)\b(default(?:s|ed)?\s+to|instead\s+of|rather\s+than|opt-in|trade-?off|keep\s+.*\s+simple|avoid\s+|backwards?\s+compat|decided\s+to|so\s+zero|prefer(?:s|red)?\s+|so\s+that|never\s+)\b`)
	gapThoughtRe    = regexp.MustCompile(`(?i)\b(for\s+now|follow[\s-]?up|later|not\s+yet|missing\s+test|untested|workaround|todo|limitation|still\s+needs|left\s+out|deferred|caveat)\b`)
	fixIntentRe     = regexp.MustCompile(`(?i)\b(fix(?:ed|es|ing)?|bug|broken|regression|crash|panic|race\s+condition|nil\s+pointer|failed|error|resolve[ds]?|repair|prevent)\b`)
	meaningfulCmdRe = regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:go\s+(?:test|build|run|vet)|npm\s+(?:run|test|ci|install)|pnpm\s+(?:run|test|install)|yarn\s+(?:run|test|install)|bun\s+(?:run|test|install)|npx\s+(?:jest|vitest|playwright|cypress|astro|tsc|vite)|pytest|python3?\s+-m\s+(?:pytest|unittest)|cargo\s+(?:test|build|check|run)|make\s+\S+|docker\s+(?:build|compose)|node\s+--test|./deploy/|./scripts/|sh\s+\S+\.sh|bash\s+\S+\.sh)\b`)
)

func NormalizeSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	if s == "" {
		return "overview"
	}
	return s
}

func formatDurMS(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm %02ds", sec/60, sec%60)
}

func clipRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n >= max {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

type loreSignals struct {
	repoKey          string
	prompts          []string
	assistantNotes   []string
	decisionNotes    []string
	gapNotes         []string
	comments         []string
	diffFiles        []diffSummaryRow
	prodFiles        []string
	testFiles        []string
	layers           map[string][]string
	routes           []string
	envVars          []string
	cliFlags         []string
	migrations       []string
	todoItems        []todoGapItem
	setupCommands    []string
	testCommands     []cmdSummaryRow
	passedTests      int
	failedTests      int
	failedThenPassed []string
	stillFailingCmds []cmdSummaryRow
	toolErrors       []string
	failedRuns       []string
	visualProof      []lastlook.VisualProofItem
	runs             []LoreRunSummary
	isFixFocused     bool
}

type diffSummaryRow struct {
	file    string
	action  string
	layer   string
	added   int
	removed int
	summary string
	hunk    string
}

type cmdSummaryRow struct {
	cmd     string
	exit    string
	outcome reviewkit.Outcome
	isTest  bool
}

type todoGapItem struct {
	file string
	text string
}

func classifyFileLayer(filePath string) string {
	low := strings.ToLower(strings.ReplaceAll(filePath, "\\", "/"))
	if reviewkit.IsTestPath(low) {
		return "test"
	}
	base := path.Base(low)
	ext := path.Ext(low)
	switch {
	case strings.Contains(low, "/migrations/") || strings.Contains(low, "/tenant/") || ext == ".sql" || strings.Contains(base, "schema") || strings.HasSuffix(base, "db.go") || strings.Contains(low, "/store"):
		return "data"
	case strings.HasSuffix(base, "_http.go") || strings.Contains(low, "/api/") || strings.Contains(low, "/mcp/") || strings.Contains(low, "/routes") || strings.Contains(low, "/handlers") || base == "server.go":
		if ext == ".css" || ext == ".js" || ext == ".html" {
			return "ui"
		}
		return "api"
	case ext == ".html" || ext == ".css" || ext == ".astro" || ext == ".tsx" || ext == ".jsx" || ext == ".vue" || ext == ".svelte" || strings.Contains(low, "/components/") || strings.Contains(low, "/pages/") || strings.Contains(low, "/assets/") || strings.Contains(base, "renderer") || strings.Contains(base, "settings.js"):
		return "ui"
	case strings.Contains(low, ".agents/") || strings.Contains(low, "/hooks/") || strings.Contains(low, "/cli/") || strings.Contains(low, "/desktop/") || strings.Contains(low, "/scripts/"):
		return "cli"
	case ext == ".env" || strings.HasSuffix(low, ".env") || ext == ".json" || ext == ".yaml" || ext == ".yml" || ext == ".toml" || strings.Contains(low, "/deploy/") || strings.Contains(low, ".github/") || base == "dockerfile" || base == "makefile":
		return "config"
	default:
		return "core"
	}
}

func appendUnique(dst []string, val string, max int) []string {
	val = strings.TrimSpace(val)
	if val == "" {
		return dst
	}
	if max > 0 && len(dst) >= max {
		return dst
	}
	for _, existing := range dst {
		if strings.EqualFold(existing, val) {
			return dst
		}
	}
	return append(dst, val)
}

func extractLoreSignals(snap marketplace.SessionSnapshotV1) loreSignals {
	sig := loreSignals{
		repoKey: tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace),
		layers:  make(map[string][]string),
	}

	for _, kf := range snap.Keyframes {
		if len(sig.visualProof) >= 4 {
			break
		}
		lbl := nonEmpty(kf.Caption, kf.Window, fmt.Sprintf("UI State #%d", kf.Seq))
		obs := strings.TrimSpace(kf.URL)
		if obs == "" {
			obs = nonEmpty(kf.Window, kf.App)
		}
		sig.visualProof = append(sig.visualProof, lastlook.VisualProofItem{
			RunID:       kf.RunID,
			Seq:         kf.Seq,
			ThumbPath:   kf.ThumbPath,
			FullPath:    kf.FullPath,
			Label:       clipRunes(lbl, 72),
			Observation: clipRunes(obs, 140),
		})
	}

	seenDiffFile := make(map[string]int)
	hadEarlierFailure := false
	for ri, r := range snap.Runs {
		rIdx := ri + 1
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
		sig.runs = append(sig.runs, LoreRunSummary{
			RunIndex: rIdx,
			RunID:    r.RunID,
			Title:    nonEmpty(r.Name, fmt.Sprintf("Run %d", rIdx)),
			Prompt:   clipRunes(r.Prompt, 180),
			Duration: formatDurMS(r.DurationMS),
			Steps:    len(r.Traces) + len(r.Commands) + len(r.Frames),
			Frames:   len(r.Frames),
			Outcome:  nonEmpty(r.Outcome, "completed"),
			StepHref: stepHref,
		})

		if p := strings.TrimSpace(r.Prompt); p != "" && !r.IsBackground {
			sig.prompts = appendUnique(sig.prompts, clipRunes(p, 360), 6)
		}
		if r.Killed || strings.EqualFold(r.Outcome, "error") || strings.EqualFold(r.Outcome, "failed") || strings.EqualFold(r.Outcome, "quota_exceeded") {
			detail := nonEmpty(r.OutcomeDetail, r.Outcome, "interrupted")
			sig.failedRuns = appendUnique(sig.failedRuns, fmt.Sprintf("%s (%s)", nonEmpty(r.Name, "work item"), clipRunes(detail, 120)), 4)
		}
		for _, cm := range r.Comments {
			if body := strings.TrimSpace(cm.Body); body != "" {
				sig.comments = appendUnique(sig.comments, clipRunes(body, 220), 6)
			}
		}

		for _, te := range r.Traces {
			kind := strings.ToLower(strings.TrimSpace(te.Kind))
			text := strings.TrimSpace(te.Text)
			if (kind == "thought" || kind == "reasoning" || kind == "thinking") && len(text) > 20 {
				if gapThoughtRe.MatchString(text) {
					sig.gapNotes = appendUnique(sig.gapNotes, clipRunes(text, 240), 6)
				}
				if decisionHintRe.MatchString(text) || len(sig.decisionNotes) < 4 {
					sig.decisionNotes = appendUnique(sig.decisionNotes, clipRunes(text, 240), 8)
				}
			}
			if (kind == "assistant" || kind == "text" || kind == "response" || kind == "message" || kind == "final") && len(text) > 24 {
				sig.assistantNotes = appendUnique(sig.assistantNotes, clipRunes(text, 360), 6)
			}
			if strings.EqualFold(te.Status, "error") || strings.Contains(strings.ToLower(te.Status), "fail") {
				hadEarlierFailure = true
				errMsg := clipRunes(nonEmpty(te.Result, te.Text), 140)
				if errMsg != "" {
					sig.toolErrors = appendUnique(sig.toolErrors, fmt.Sprintf("%s: %s", nonEmpty(te.ToolName, te.Kind), errMsg), 6)
				}
			}
			if filePath, action, added, removed, newStr, hunk, summary, ok := parseEditTrace(r.Workspace, te); ok {
				layer := classifyFileLayer(filePath)
				if prevIdx, exists := seenDiffFile[filePath]; exists {
					sig.diffFiles[prevIdx].added += added
					sig.diffFiles[prevIdx].removed += removed
					sig.diffFiles[prevIdx].summary = fmt.Sprintf("%s %s (+%d/-%d lines)", titleWord(sig.diffFiles[prevIdx].action), path.Base(filePath), sig.diffFiles[prevIdx].added, sig.diffFiles[prevIdx].removed)
					if len(sig.diffFiles[prevIdx].hunk) < 1200 {
						sig.diffFiles[prevIdx].hunk += "\n" + hunk
					}
				} else {
					seenDiffFile[filePath] = len(sig.diffFiles)
					sig.diffFiles = append(sig.diffFiles, diffSummaryRow{
						file:    filePath,
						action:  action,
						layer:   layer,
						added:   added,
						removed: removed,
						summary: summary,
						hunk:    hunk,
					})
					sig.layers[layer] = appendUnique(sig.layers[layer], filePath, 10)
					if layer == "test" {
						sig.testFiles = appendUnique(sig.testFiles, filePath, 16)
					} else {
						sig.prodFiles = appendUnique(sig.prodFiles, filePath, 16)
					}
				}
				extractCodeSurfaces(&sig, filePath, newStr)
			}
		}

		for _, c := range r.Commands {
			cmdStr := strings.TrimSpace(c.Command)
			if cmdStr == "" {
				continue
			}
			outcome := reviewkit.CommandOutcome(c.ExitCode)
			exitStr := reviewkit.ExitLabel(c.ExitCode)
			isTest := reviewkit.IsTestCommand(cmdStr)
			row := cmdSummaryRow{
				cmd:     clipRunes(cmdStr, 140),
				exit:    exitStr,
				outcome: outcome,
				isTest:  isTest,
			}
			if isTest {
				sig.testCommands = append(sig.testCommands, row)
				if outcome == reviewkit.OutcomePass {
					sig.passedTests++
					if hadEarlierFailure {
						sig.failedThenPassed = appendUnique(sig.failedThenPassed, row.cmd, 4)
					}
				} else if outcome == reviewkit.OutcomeFail {
					sig.failedTests++
					hadEarlierFailure = true
				}
			} else if outcome == reviewkit.OutcomeFail {
				hadEarlierFailure = true
			}
			if outcome == reviewkit.OutcomePass && meaningfulCmdRe.MatchString(cmdStr) {
				sig.setupCommands = appendUnique(sig.setupCommands, clipRunes(cmdStr, 120), 6)
			}
		}
	}

	// Track failing test/build commands that were never followed by a passing run.
	if sig.failedTests > 0 && sig.passedTests == 0 {
		for _, tc := range sig.testCommands {
			if tc.outcome == reviewkit.OutcomeFail {
				sig.stillFailingCmds = append(sig.stillFailingCmds, tc)
			}
		}
	} else if len(sig.testCommands) > 0 && sig.testCommands[len(sig.testCommands)-1].outcome == reviewkit.OutcomeFail {
		sig.stillFailingCmds = append(sig.stillFailingCmds, sig.testCommands[len(sig.testCommands)-1])
	}

	// Determine whether this work is primarily a bug fix.
	titleAndPrompts := snap.Title + " " + strings.Join(sig.prompts, " ")
	if fixIntentRe.MatchString(titleAndPrompts) && !strings.Contains(strings.ToLower(titleAndPrompts), "new feature") {
		sig.isFixFocused = strings.HasPrefix(strings.ToLower(strings.TrimSpace(snap.Title)), "fix") ||
			strings.Contains(strings.ToLower(titleAndPrompts), "bug") ||
			strings.Contains(strings.ToLower(titleAndPrompts), "regression") ||
			strings.Contains(strings.ToLower(titleAndPrompts), "fix ")
	}

	return sig
}

func extractCodeSurfaces(sig *loreSignals, filePath, newStr string) {
	if strings.TrimSpace(newStr) == "" {
		return
	}
	for _, m := range httpRouteRe.FindAllStringSubmatch(newStr, 8) {
		if len(m) >= 3 {
			sig.routes = appendUnique(sig.routes, m[1]+" "+m[2], 12)
		}
	}
	for _, m := range envVarRe.FindAllString(newStr, 8) {
		sig.envVars = appendUnique(sig.envVars, m, 12)
	}
	for _, m := range osGetenvRe.FindAllStringSubmatch(newStr, 8) {
		for i := 1; i < len(m); i++ {
			if m[i] != "" {
				sig.envVars = appendUnique(sig.envVars, m[i], 12)
			}
		}
	}
	for _, m := range cliFlagRe.FindAllStringSubmatch(newStr, 8) {
		if len(m) >= 2 && len(m[1]) <= 40 {
			sig.cliFlags = appendUnique(sig.cliFlags, m[1], 10)
		}
	}
	for _, m := range sqlDDLRe.FindAllString(newStr, 6) {
		sig.migrations = appendUnique(sig.migrations, strings.Join(strings.Fields(m), " "), 8)
	}
	for _, ln := range strings.Split(newStr, "\n") {
		if len(sig.todoItems) >= 6 {
			break
		}
		if m := todoLineRe.FindStringSubmatch(ln); len(m) >= 3 {
			note := strings.TrimSpace(m[2])
			if note == "" {
				note = strings.TrimSpace(ln)
			}
			sig.todoItems = append(sig.todoItems, todoGapItem{
				file: filePath,
				text: clipRunes(strings.ToUpper(m[1])+": "+note, 160),
			})
			continue
		}
		if m := skipTestRe.FindStringSubmatch(ln); len(m) >= 1 {
			reason := strings.Trim(strings.TrimSpace(m[1]), `"'`)
			txt := "Skipped test introduced"
			if reason != "" {
				txt += ": " + reason
			}
			sig.todoItems = append(sig.todoItems, todoGapItem{
				file: filePath,
				text: clipRunes(txt, 160),
			})
		}
	}
}

func titleWord(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func parseEditTrace(workspace string, te marketplace.SnapshotTrace) (filePath, action string, added, removed int, newStr, hunk, summary string, ok bool) {
	tool := strings.ToLower(strings.TrimSpace(te.ToolName))
	if !(strings.Contains(tool, "edit") || strings.Contains(tool, "write") || strings.Contains(tool, "patch") || strings.Contains(tool, "replace") || strings.Contains(tool, "create_file")) {
		return "", "", 0, 0, "", "", "", false
	}
	if strings.TrimSpace(te.Args) == "" {
		return "", "", 0, 0, "", "", "", false
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(te.Args), &args); err != nil {
		return "", "", 0, 0, "", "", "", false
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	rawPath := pick("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if rawPath == "" {
		return "", "", 0, 0, "", "", "", false
	}
	clean := strings.ReplaceAll(rawPath, "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(clean, ws+"/") {
		clean = strings.TrimPrefix(clean, ws+"/")
	} else if parts := strings.Split(clean, "/"); len(parts) > 4 {
		clean = strings.Join(parts[len(parts)-4:], "/")
	}

	oldStr := pick("Target", "old_string", "old_str", "search", "oldText")
	newStr = pick("Replacement", "new_string", "new_str", "Content", "content", "contents", "newText", "patch")
	action = "modified"
	if (strings.Contains(tool, "write") || strings.Contains(tool, "create")) && oldStr == "" {
		action = "added"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", clean, clean)
	if oldStr != "" {
		for i, ln := range strings.Split(oldStr, "\n") {
			removed++
			if i < 12 {
				fmt.Fprintf(&b, "-%s\n", ln)
			}
		}
	}
	if newStr != "" {
		lines := strings.Split(newStr, "\n")
		for i, ln := range lines {
			added++
			if i < 16 {
				fmt.Fprintf(&b, "+%s\n", ln)
			}
		}
		if len(lines) > 16 {
			fmt.Fprintf(&b, "+… (%d more lines)\n", len(lines)-16)
		}
	}
	summary = fmt.Sprintf("%s %s (+%d/-%d lines)", titleWord(action), path.Base(clean), added, removed)
	return clean, action, added, removed, newStr, strings.TrimRight(b.String(), "\n"), summary, true
}

func nonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func summarizeBasenames(files []string, max int) string {
	if len(files) == 0 {
		return ""
	}
	names := make([]string, 0, min(len(files), max))
	for i, f := range files {
		if i >= max {
			break
		}
		names = append(names, path.Base(f))
	}
	if len(files) > max {
		return strings.Join(names, ", ") + fmt.Sprintf(" +%d", len(files)-max)
	}
	return strings.Join(names, ", ")
}

func buildMermaidFlow(nodes []lastlook.DiagramNode, edges []lastlook.DiagramEdge) string {
	if len(nodes) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("flowchart LR\n")
	for _, n := range nodes {
		lbl := n.Label
		if strings.TrimSpace(n.Sublabel) != "" {
			lbl += " (" + n.Sublabel + ")"
		}
		lbl = strings.ReplaceAll(lbl, `"`, `'`)
		fmt.Fprintf(&b, "  %s[\"%s\"]\n", n.ID, lbl)
	}
	for _, e := range edges {
		if strings.TrimSpace(e.Label) != "" {
			fmt.Fprintf(&b, "  %s -->|%s| %s\n", e.From, strings.ReplaceAll(e.Label, "|", "/"), e.To)
		} else {
			fmt.Fprintf(&b, "  %s --> %s\n", e.From, e.To)
		}
	}
	return strings.TrimSpace(b.String())
}

// buildFeatureDiagram constructs an architecture/component design diagram from
// touched architectural layers rather than a chronological session step trace.
func buildFeatureDiagram(title string, sig loreSignals) lastlook.DiagramSection {
	type layerSpec struct {
		key      string
		id       string
		label    string
		kind     string
		edgeOut  string
	}
	order := []layerSpec{
		{key: "ui", id: "ui", label: "UI / Client", kind: "actor", edgeOut: "calls"},
		{key: "cli", id: "cli", label: "CLI / Hooks", kind: "actor", edgeOut: "invokes"},
		{key: "api", id: "api", label: "HTTP / MCP API", kind: "changed", edgeOut: "delegates"},
		{key: "core", id: "core", label: "Core Logic", kind: "changed", edgeOut: "reads / writes"},
		{key: "data", id: "data", label: "Data & Schema", kind: "service", edgeOut: "persists"},
		{key: "config", id: "config", label: "Config & Env", kind: "service", edgeOut: "configures"},
	}

	var nodes []lastlook.DiagramNode
	var edges []lastlook.DiagramEdge
	var prevID, prevEdge string

	for _, sp := range order {
		files := sig.layers[sp.key]
		if len(files) == 0 {
			continue
		}
		sub := summarizeBasenames(files, 2)
		if sp.key == "api" && len(sig.routes) > 0 {
			sub = clipRunes(sig.routes[0], 30)
		} else if sp.key == "config" && len(sig.envVars) > 0 {
			sub = clipRunes(sig.envVars[0], 30)
		}
		nodes = append(nodes, lastlook.DiagramNode{
			ID:       sp.id,
			Label:    sp.label,
			Sublabel: sub,
			Kind:     sp.kind,
		})
		if prevID != "" {
			edges = append(edges, lastlook.DiagramEdge{
				From:  prevID,
				To:    sp.id,
				Label: prevEdge,
			})
		}
		prevID = sp.id
		prevEdge = sp.edgeOut
	}

	// If only one architectural layer changed, frame it with Caller -> Component -> Storage/Config or Verification.
	if len(nodes) == 1 {
		only := nodes[0]
		nodes = []lastlook.DiagramNode{
			{ID: "caller", Label: "Developer / Client", Sublabel: clipRunes(title, 26), Kind: "actor"},
			only,
		}
		edges = []lastlook.DiagramEdge{
			{From: "caller", To: only.ID, Label: "uses"},
		}
		prevID = only.ID
	}

	if len(nodes) == 0 {
		nodes = []lastlook.DiagramNode{
			{ID: "caller", Label: "Client / Caller", Sublabel: sig.repoKey, Kind: "actor"},
			{ID: "feature", Label: clipRunes(title, 26), Sublabel: "feature module", Kind: "changed"},
		}
		edges = []lastlook.DiagramEdge{
			{From: "caller", To: "feature", Label: "invokes"},
		}
		prevID = "feature"
	}

	// Attach test suite node if tests were modified or run.
	if len(sig.testFiles) > 0 || len(sig.testCommands) > 0 {
		kind := "verified"
		sub := summarizeBasenames(sig.testFiles, 2)
		if sub == "" {
			sub = "automated tests"
		}
		edgeLbl := "verified by"
		if len(sig.stillFailingCmds) > 0 {
			kind = "warning"
			edgeLbl = "failing test"
		} else if sig.passedTests == 0 {
			kind = "warning"
			edgeLbl = "needs test run"
		}
		nodes = append(nodes, lastlook.DiagramNode{
			ID:       "tests",
			Label:    "Test Suite",
			Sublabel: sub,
			Kind:     kind,
		})
		edges = append(edges, lastlook.DiagramEdge{
			From:  prevID,
			To:    "tests",
			Label: edgeLbl,
		})
	}

	return lastlook.DiagramSection{
		Title:   title + " — Design & Component Flow",
		Caption: fmt.Sprintf("Component boundaries and flow across %s", sig.repoKey),
		Mermaid: buildMermaidFlow(nodes, edges),
		Nodes:   nodes,
		Edges:   edges,
	}
}

func ensureSentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	last := s[len(s)-1]
	if last == '.' || last == '!' || last == '?' {
		return s
	}
	return s + "."
}

func synthesizeBaselineLore(snap marketplace.SessionSnapshotV1, sig loreSignals, existing []ExistingPageHint) StructuredLoreSync {
	existingBySlug := make(map[string]ExistingPageHint, len(existing))
	for _, e := range existing {
		existingBySlug[NormalizeSlug(e.Slug)] = e
	}
	opFor := func(slug string) string {
		if _, ok := existingBySlug[NormalizeSlug(slug)]; ok {
			return "updated"
		}
		return "created"
	}

	title := nonEmpty(snap.Title, "Feature Documentation")
	featureSlug := NormalizeSlug(title)
	category := "Features"
	if sig.isFixFocused {
		category = "Fixes & Runbooks"
	}

	// Build concise feature overview focused on what was built, never steps/runs.
	var overviewParts []string
	if len(sig.prompts) > 0 {
		overviewParts = append(overviewParts, ensureSentence(sig.prompts[0]))
	} else {
		overviewParts = append(overviewParts, fmt.Sprintf("Documents %s in %s.", title, sig.repoKey))
	}
	if len(sig.assistantNotes) > 0 {
		overviewParts = append(overviewParts, ensureSentence(sig.assistantNotes[len(sig.assistantNotes)-1]))
	} else if len(sig.prodFiles) > 0 {
		overviewParts = append(overviewParts, fmt.Sprintf("Primary implementation lives in %s.", strings.Join(sig.prodFiles[:min(len(sig.prodFiles), 4)], ", ")))
	}
	if len(sig.routes) > 0 {
		overviewParts = append(overviewParts, fmt.Sprintf("Exposed endpoints: %s.", strings.Join(sig.routes[:min(len(sig.routes), 4)], ", ")))
	}
	overview := strings.Join(overviewParts, " ")

	// Extract fixes made.
	var fixes []LoreFix
	if sig.isFixFocused {
		rootCause := ""
		if len(sig.toolErrors) > 0 {
			rootCause = sig.toolErrors[0]
		}
		fixDesc := nonEmpty(firstItem(sig.assistantNotes), firstItem(sig.prompts), fmt.Sprintf("Updated %s to resolve the issue.", summarizeBasenames(sig.prodFiles, 3)))
		fixes = append(fixes, LoreFix{
			Title:     title,
			RootCause: rootCause,
			Fix:       fixDesc,
			Files:     sig.prodFiles[:min(len(sig.prodFiles), 5)],
		})
	} else if len(sig.failedThenPassed) > 0 || len(sig.toolErrors) > 0 {
		rootCause := firstItem(sig.toolErrors)
		fixDesc := "Resolved errors encountered during implementation and verified with passing checks."
		if len(sig.failedThenPassed) > 0 {
			fixDesc = fmt.Sprintf("Fixed failures and confirmed passing verification via `%s`.", sig.failedThenPassed[0])
		}
		fixes = append(fixes, LoreFix{
			Title:     "Build & test failures resolved during implementation",
			RootCause: rootCause,
			Fix:       fixDesc,
			Files:     sig.prodFiles[:min(len(sig.prodFiles), 4)],
		})
	}

	// Extract engineering decisions.
	var decisions []LoreDecision
	for _, note := range sig.decisionNotes {
		if len(decisions) >= 4 {
			break
		}
		decisions = append(decisions, LoreDecision{
			Decision:  clipRunes(note, 110),
			Rationale: note,
		})
	}
	for _, cm := range sig.comments {
		if len(decisions) >= 5 {
			break
		}
		decisions = append(decisions, LoreDecision{
			Decision:  clipRunes(cm, 110),
			Rationale: cm,
		})
	}

	// Build onboarding context for the next developer or agent.
	onb := &LoreOnboarding{
		EntryPoints: append([]string(nil), sig.prodFiles[:min(len(sig.prodFiles), 8)]...),
		SetupAndRun: append([]string(nil), sig.setupCommands...),
	}
	for _, ev := range sig.envVars {
		onb.ConfigAndEnv = appendUnique(onb.ConfigAndEnv, "Env var: "+ev, 10)
	}
	for _, fl := range sig.cliFlags {
		onb.ConfigAndEnv = appendUnique(onb.ConfigAndEnv, "CLI flag: "+fl, 10)
	}
	for _, mig := range sig.migrations {
		onb.ConfigAndEnv = appendUnique(onb.ConfigAndEnv, "Schema: "+mig, 10)
	}
	for _, rt := range sig.routes {
		onb.ConfigAndEnv = appendUnique(onb.ConfigAndEnv, "Route: "+rt, 10)
	}
	if len(sig.testFiles) > 0 {
		onb.Gotchas = appendUnique(onb.Gotchas, "Related tests: "+strings.Join(sig.testFiles[:min(len(sig.testFiles), 4)], ", "), 6)
	}
	if len(snap.RedactionSources) > 0 {
		onb.Gotchas = appendUnique(onb.Gotchas, "Sensitive values were redacted during capture; check local env/secrets configuration before running.", 6)
	}

	// Build real open gaps & next steps for continuing work.
	var gaps []LoreGap
	addGap := func(sev, gTitle, detail, nextStep, targetFile string) {
		if len(gaps) >= 6 || strings.TrimSpace(gTitle) == "" {
			return
		}
		gaps = append(gaps, LoreGap{
			ID:         fmt.Sprintf("gap-%d", len(gaps)+1),
			Severity:   sev,
			Title:      gTitle,
			Detail:     detail,
			NextStep:   nextStep,
			TargetFile: targetFile,
		})
	}

	for _, fc := range sig.stillFailingCmds {
		addGap(
			"high",
			"Failing verification command needs resolution",
			fmt.Sprintf("`%s` exited with %s without a subsequent passing run.", fc.cmd, fc.exit),
			fmt.Sprintf("Re-run `%s`, fix the failing cases, and confirm exit 0.", fc.cmd),
			firstItem(sig.prodFiles),
		)
	}
	for _, fr := range sig.failedRuns {
		addGap(
			"high",
			"Incomplete or interrupted implementation path",
			fmt.Sprintf("Work ended prematurely: %s.", fr),
			"Inspect the modified entry points, complete any partial changes, and run the test suite.",
			firstItem(sig.prodFiles),
		)
	}
	if len(sig.prodFiles) > 0 && len(sig.testFiles) == 0 && sig.passedTests == 0 {
		addGap(
			"high",
			"No automated test coverage or test run recorded",
			fmt.Sprintf("Modified %d production file(s) (%s) with no updated tests or passing test command.", len(sig.prodFiles), summarizeBasenames(sig.prodFiles, 3)),
			fmt.Sprintf("Add unit/integration tests covering %s and run the test suite.", sig.prodFiles[0]),
			sig.prodFiles[0],
		)
	} else if len(sig.prodFiles) > 0 && len(sig.testFiles) == 0 {
		addGap(
			"medium",
			"Add dedicated regression tests for changed behavior",
			fmt.Sprintf("Changed %s without adding or updating test files.", summarizeBasenames(sig.prodFiles, 3)),
			fmt.Sprintf("Add focused regression tests targeting the new behavior in %s.", sig.prodFiles[0]),
			sig.prodFiles[0],
		)
	}
	for _, td := range sig.todoItems {
		addGap(
			"medium",
			fmt.Sprintf("Open marker in %s", path.Base(td.file)),
			td.text,
			fmt.Sprintf("Resolve the TODO/skip in `%s` before considering this feature complete.", td.file),
			td.file,
		)
	}
	for _, gn := range sig.gapNotes {
		addGap(
			"low",
			"Deferred follow-up noted during development",
			gn,
			"Review whether this deferred item should be addressed in the next iteration.",
			firstItem(sig.prodFiles),
		)
	}

	diag := buildFeatureDiagram(title, sig)

	// Optional concise component map section when multiple files changed.
	var extraSections []LorePageSection
	if len(sig.diffFiles) > 0 {
		var rows [][]string
		for _, df := range sig.diffFiles {
			if len(rows) >= 12 {
				break
			}
			rows = append(rows, []string{"`" + df.file + "`", titleWord(df.layer), df.action})
		}
		extraSections = append(extraSections, LorePageSection{
			ID:           "sec-components",
			Heading:      "Key Files & Ownership Map",
			Body:         fmt.Sprintf("Files implementing %s in `%s`:", title, sig.repoKey),
			TableHeaders: []string{"File", "Layer", "Change"},
			TableRows:    rows,
		})
	}

	featurePage := LorePageDraft{
		Slug:       featureSlug,
		Category:   category,
		Title:      title,
		Operation:  opFor(featureSlug),
		Summary:    clipRunes(overview, 180),
		ReadTime:   estimateReadTime(overview, len(fixes), len(decisions), len(gaps), len(extraSections)),
		Overview:   overview,
		Diagram:    diag,
		Fixes:      fixes,
		Decisions:  decisions,
		Onboarding: nonEmptyOnboarding(onb),
		Gaps:       gaps,
		Sections:   extraSections,
	}

	pages := []LorePageDraft{featurePage}

	// Maintain one clean, evolving Repository Onboarding page per repo whenever
	// setup commands, config/env, or entry points exist.
	const onboardingSlug = "onboarding-and-setup"
	if !onb.IsEmpty() && featureSlug != onboardingSlug {
		mergedOnb := &LoreOnboarding{
			EntryPoints:  append([]string(nil), onb.EntryPoints...),
			SetupAndRun:  append([]string(nil), onb.SetupAndRun...),
			ConfigAndEnv: append([]string(nil), onb.ConfigAndEnv...),
			Gotchas:      append([]string(nil), onb.Gotchas...),
		}
		if prev, ok := existingBySlug[onboardingSlug]; ok {
			for _, ep := range prev.EntryPoints {
				mergedOnb.EntryPoints = appendUnique(mergedOnb.EntryPoints, ep, 14)
			}
			for _, cmd := range prev.SetupAndRun {
				mergedOnb.SetupAndRun = appendUnique(mergedOnb.SetupAndRun, cmd, 10)
			}
			for _, cfg := range prev.ConfigAndEnv {
				mergedOnb.ConfigAndEnv = appendUnique(mergedOnb.ConfigAndEnv, cfg, 14)
			}
		}
		pages = append(pages, LorePageDraft{
			Slug:       onboardingSlug,
			Category:   "Onboarding",
			Title:      fmt.Sprintf("%s — Developer & Agent Onboarding", sig.repoKey),
			Operation:  opFor(onboardingSlug),
			Summary:    fmt.Sprintf("Entry points, run/test commands, and configuration keys for working in %s.", sig.repoKey),
			ReadTime:   "2 min read",
			Overview:   fmt.Sprintf("Quick-start reference for developers and coding agents picking up work in `%s`.", sig.repoKey),
			Onboarding: mergedOnb,
		})
	}

	syncSummary := fmt.Sprintf("Documented %s in %s", title, sig.repoKey)
	if len(gaps) > 0 {
		syncSummary += fmt.Sprintf(" (%d open gap(s) flagged for follow-up).", len(gaps))
	} else {
		syncSummary += "."
	}

	out := StructuredLoreSync{
		RepoKey:     sig.repoKey,
		Summary:     syncSummary,
		Pages:       pages,
		Diagram:     diag,
		VisualProof: sig.visualProof,
		Runs:        sig.runs,
	}
	for i := range out.Pages {
		out.Pages[i].Markdown = CompilePageMarkdown(snap, out.Pages[i], nil)
	}
	return out
}

func firstItem(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}

func nonEmptyOnboarding(o *LoreOnboarding) *LoreOnboarding {
	if o == nil || o.IsEmpty() {
		return nil
	}
	return o
}

func estimateReadTime(overview string, fixes, decisions, gaps, sections int) string {
	score := len(strings.Fields(overview))/140 + (fixes+decisions+gaps+sections)/3
	if score < 2 {
		return "2 min read"
	}
	if score > 6 {
		return "6 min read"
	}
	return fmt.Sprintf("%d min read", score)
}

// Generate synthesizes a StructuredLoreSync from snap, optionally calling Vertex AI Gemini
// while grounding every file path, command, config key, and gap strictly in snap.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1, existing []ExistingPageHint) (GenerationResult, error) {
	sig := extractLoreSignals(snap)
	base := synthesizeBaselineLore(snap, sig, existing)

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if vRes, err := g.callVertexGemini(ctx, snap, sig, existing, base); err == nil && len(vRes.Structured.Pages) > 0 {
			merged := sanitizeAndGroundLore(vRes.Structured, base, sig, existing)
			for i := range merged.Pages {
				merged.Pages[i].Markdown = CompilePageMarkdown(snap, merged.Pages[i], nil)
			}
			md := CompileSyncMarkdown(snap, merged)
			return GenerationResult{
				Structured:   merged,
				Markdown:     md,
				VertexModel:  reviewkit.ModelLabel(vRes.VertexModel, true),
				InputTokens:  vRes.InputTokens,
				OutputTokens: vRes.OutputTokens,
			}, nil
		} else if strings.TrimSpace(g.cfg.Endpoint) != "" && ctx.Err() != nil {
			return GenerationResult{}, err
		}
	}

	md := CompileSyncMarkdown(snap, base)
	return GenerationResult{
		Structured:  base,
		Markdown:    md,
		VertexModel: reviewkit.HeuristicLabel,
	}, nil
}

func pageHasContent(p LorePageDraft) bool {
	return strings.TrimSpace(p.Overview) != "" ||
		len(p.Fixes) > 0 ||
		len(p.Decisions) > 0 ||
		(p.Onboarding != nil && !p.Onboarding.IsEmpty()) ||
		len(p.Gaps) > 0 ||
		len(p.Sections) > 0 ||
		len(p.Diagram.Nodes) > 0 ||
		strings.TrimSpace(p.Diagram.Mermaid) != ""
}

func normalizeCategory(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(low, "onboard") || strings.Contains(low, "getting started") || strings.Contains(low, "setup"):
		return "Onboarding"
	case strings.Contains(low, "arch") || strings.Contains(low, "design") || strings.Contains(low, "system"):
		return "Architecture"
	case strings.Contains(low, "fix") || strings.Contains(low, "runbook") || strings.Contains(low, "troubleshoot") || strings.Contains(low, "ops"):
		return "Fixes & Runbooks"
	case strings.TrimSpace(raw) == "":
		return "Features"
	default:
		return strings.TrimSpace(raw)
	}
}

func normalizeGapSeverity(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "high", "critical":
		return "high"
	case "low":
		return "low"
	default:
		return "medium"
	}
}

func sanitizeAndGroundLore(cand, fallback StructuredLoreSync, sig loreSignals, existing []ExistingPageHint) StructuredLoreSync {
	existingSet := make(map[string]bool, len(existing))
	for _, e := range existing {
		existingSet[NormalizeSlug(e.Slug)] = true
	}

	out := fallback
	if strings.TrimSpace(cand.Summary) != "" {
		out.Summary = strings.TrimSpace(cand.Summary)
	}
	if len(cand.Diagram.Nodes) > 0 || strings.TrimSpace(cand.Diagram.Mermaid) != "" {
		if strings.TrimSpace(cand.Diagram.Mermaid) == "" && len(cand.Diagram.Nodes) > 0 {
			cand.Diagram.Mermaid = buildMermaidFlow(cand.Diagram.Nodes, cand.Diagram.Edges)
		}
		out.Diagram = cand.Diagram
	}

	validPages := make([]LorePageDraft, 0, len(cand.Pages))
	seenSlugs := make(map[string]bool)
	for _, p := range cand.Pages {
		slug := NormalizeSlug(nonEmpty(p.Slug, p.Title))
		if seenSlugs[slug] || strings.TrimSpace(p.Title) == "" || !pageHasContent(p) {
			continue
		}
		seenSlugs[slug] = true
		p.Slug = slug
		if existingSet[slug] {
			p.Operation = "updated"
		} else if p.Operation != "updated" {
			p.Operation = "created"
		}
		p.Category = normalizeCategory(p.Category)
		if strings.TrimSpace(p.Summary) == "" {
			p.Summary = clipRunes(nonEmpty(p.Overview, p.Title), 160)
		}
		if strings.TrimSpace(p.ReadTime) == "" {
			p.ReadTime = estimateReadTime(p.Overview, len(p.Fixes), len(p.Decisions), len(p.Gaps), len(p.Sections))
		}

		// Clean Fixes
		var cleanFixes []LoreFix
		for _, fx := range p.Fixes {
			if strings.TrimSpace(fx.Title) == "" && strings.TrimSpace(fx.Fix) == "" {
				continue
			}
			fx.Title = nonEmpty(fx.Title, clipRunes(fx.Fix, 72))
			fx.RootCause = strings.TrimSpace(fx.RootCause)
			fx.Fix = nonEmpty(fx.Fix, fx.Title)
			cleanFixes = append(cleanFixes, fx)
		}
		p.Fixes = cleanFixes

		// Clean Decisions
		var cleanDecisions []LoreDecision
		for _, dc := range p.Decisions {
			if strings.TrimSpace(dc.Decision) == "" && strings.TrimSpace(dc.Rationale) == "" {
				continue
			}
			dc.Decision = nonEmpty(dc.Decision, clipRunes(dc.Rationale, 80))
			dc.Rationale = nonEmpty(dc.Rationale, dc.Decision)
			dc.Alternative = strings.TrimSpace(dc.Alternative)
			cleanDecisions = append(cleanDecisions, dc)
		}
		p.Decisions = cleanDecisions

		// Clean Onboarding
		if p.Onboarding != nil {
			o := &LoreOnboarding{}
			for _, v := range p.Onboarding.EntryPoints {
				o.EntryPoints = appendUnique(o.EntryPoints, v, 14)
			}
			for _, v := range p.Onboarding.SetupAndRun {
				o.SetupAndRun = appendUnique(o.SetupAndRun, v, 10)
			}
			for _, v := range p.Onboarding.ConfigAndEnv {
				o.ConfigAndEnv = appendUnique(o.ConfigAndEnv, v, 14)
			}
			for _, v := range p.Onboarding.Gotchas {
				o.Gotchas = appendUnique(o.Gotchas, v, 10)
			}
			p.Onboarding = nonEmptyOnboarding(o)
		}

		// Clean Gaps
		var cleanGaps []LoreGap
		seenGapID := map[string]bool{}
		for gi, gp := range p.Gaps {
			if strings.TrimSpace(gp.Title) == "" && strings.TrimSpace(gp.Detail) == "" {
				continue
			}
			gp.Title = nonEmpty(gp.Title, clipRunes(gp.Detail, 80))
			gp.Detail = nonEmpty(gp.Detail, gp.Title)
			gp.Severity = normalizeGapSeverity(gp.Severity)
			gp.NextStep = strings.TrimSpace(gp.NextStep)
			gp.TargetFile = strings.TrimSpace(gp.TargetFile)
			gid := NormalizeSlug(gp.ID)
			if gp.ID == "" || gid == "overview" || seenGapID[gid] {
				gid = fmt.Sprintf("gap-%d", gi+1)
			}
			seenGapID[gid] = true
			gp.ID = gid
			cleanGaps = append(cleanGaps, gp)
		}
		p.Gaps = cleanGaps

		// Clean per-page diagram
		if len(p.Diagram.Nodes) > 0 && strings.TrimSpace(p.Diagram.Mermaid) == "" {
			p.Diagram.Mermaid = buildMermaidFlow(p.Diagram.Nodes, p.Diagram.Edges)
		}
		if len(p.Diagram.Nodes) == 0 && strings.TrimSpace(p.Diagram.Mermaid) == "" && len(validPages) == 0 {
			p.Diagram = out.Diagram
		}

		// Clean optional supplemental sections
		for si := range p.Sections {
			sec := &p.Sections[si]
			if strings.TrimSpace(sec.ID) == "" {
				sec.ID = fmt.Sprintf("sec-%d", si+1)
			}
		}

		validPages = append(validPages, p)
	}
	if len(validPages) > 0 {
		out.Pages = validPages
		if len(out.Diagram.Nodes) == 0 && strings.TrimSpace(out.Diagram.Mermaid) == "" {
			out.Diagram = validPages[0].Diagram
		}
	}
	out.RepoKey = sig.repoKey
	out.VisualProof = sig.visualProof
	out.Runs = sig.runs
	return out
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	sig loreSignals,
	existing []ExistingPageHint,
	baseline StructuredLoreSync,
) (GenerationResult, error) {
	isDeep := strings.EqualFold(strings.TrimSpace(snap.AnalysisDepth), "deep")
	model := g.cfg.Model
	if isDeep && strings.TrimSpace(g.cfg.DeepModel) != "" {
		model = strings.TrimSpace(g.cfg.DeepModel)
	}
	httpClient := g.cfg.HTTPClient
	if httpClient == nil {
		timeout := 60 * time.Second
		if isDeep {
			timeout = 120 * time.Second
		}
		httpClient = &http.Client{Timeout: timeout}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(g.cfg.Endpoint), "/")
	if endpoint == "" {
		if strings.EqualFold(g.cfg.Location, "global") {
			endpoint = "https://aiplatform.googleapis.com"
		} else {
			endpoint = fmt.Sprintf("https://%s-aiplatform.googleapis.com", g.cfg.Location)
		}
	}
	project := nonEmpty(g.cfg.ProjectID, "step23-local")
	targetURL := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
		endpoint, project, g.cfg.Location, model)

	authHeader := ""
	if strings.TrimSpace(g.cfg.APIKey) != "" {
		authHeader = "Bearer " + strings.TrimSpace(g.cfg.APIKey)
	} else if strings.HasPrefix(endpoint, "https://") {
		ts, err := google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return GenerationResult{}, err
		}
		tok, err := ts.Token()
		if err != nil {
			return GenerationResult{}, err
		}
		authHeader = "Bearer " + tok.AccessToken
	}

	changedFiles := make([]map[string]any, 0, min(len(sig.diffFiles), 18))
	for i, df := range sig.diffFiles {
		if i >= 18 {
			break
		}
		changedFiles = append(changedFiles, map[string]any{
			"file":    df.file,
			"layer":   df.layer,
			"action":  df.action,
			"summary": df.summary,
			"diff":    clipRunes(df.hunk, 700),
		})
	}
	cmds := make([]map[string]any, 0, min(len(sig.testCommands)+len(sig.setupCommands), 12))
	for _, tc := range sig.testCommands {
		cmds = append(cmds, map[string]any{"command": tc.cmd, "exit": tc.exit, "is_test": true})
	}
	for _, sc := range sig.setupCommands {
		if len(cmds) >= 12 {
			break
		}
		cmds = append(cmds, map[string]any{"command": sc, "exit": "exit 0"})
	}

	var detectedGaps []LoreGap
	if len(baseline.Pages) > 0 {
		detectedGaps = baseline.Pages[0].Gaps
	}

	digestObj := map[string]any{
		"repo_key":              sig.repoKey,
		"git_branch":            snap.GitBranch,
		"title":                 snap.Title,
		"goals":                 sig.prompts,
		"assistant_conclusions": sig.assistantNotes,
		"existing_pages":        existing,
		"changed_files":         changedFiles,
		"http_routes":           sig.routes,
		"env_vars":              sig.envVars,
		"cli_flags":             sig.cliFlags,
		"schema_migrations":     sig.migrations,
		"decision_notes":        sig.decisionNotes,
		"reviewer_comments":     sig.comments,
		"commands":              cmds,
		"errors_encountered":    sig.toolErrors,
		"failed_then_passed":    sig.failedThenPassed,
		"detected_gaps":         detectedGaps,
	}
	digestRaw, _ := json.Marshal(digestObj)

	sysPrompt := `You are Lore, 23step's engineering documentation writer.
Your job is to write SIMPLE, evergreen technical documentation that helps the NEXT developer or coding agent immediately understand the system and continue work.

CRITICAL RULES:
1. NEVER document the session steps, run counts, tool calls, or chronological transcript (e.g. never write "In Run 1...", "synthesized from 3 steps", "the agent edited...", or "click citation pills"). Write directly about the feature, architecture, fixes, decisions, onboarding, and gaps.
2. Keep it simple and focused: produce 1 to 2 pages (at most 3 only if genuinely distinct subsystems changed). Reuse an existing page's slug with operation="updated" when extending or fixing that topic, merging new facts with still-valid existing overview, decisions, onboarding, and open gaps (and dropping gaps that were fixed).
3. Ground every file path, route, env var, command, fix, decision, and gap strictly in the provided data. Never invent flags, routes, files, or passing tests. Omit empty fields rather than writing filler.
4. For design diagrams, draw the REAL architecture, component boundaries, or data flow of the feature (actors, UI/CLI, API, services/workers, data stores) — NEVER a session timeline like "Session -> File -> Test".
5. Categories should be one of: "Features", "Architecture", "Onboarding", "Fixes & Runbooks".
6. Output valid JSON matching this exact schema:
{
  "summary": "1-sentence summary of what changed in the repo docs",
  "pages": [
    {
      "slug": "kebab-case-evergreen-slug",
      "category": "Features | Architecture | Onboarding | Fixes & Runbooks",
      "title": "Clear feature or topic title",
      "operation": "created | updated",
      "summary": "1-2 sentence summary",
      "overview": "Concise explanation of what the feature does and how it works end-to-end.",
      "diagram": {
        "title": "Component / Data Flow title",
        "caption": "1-line explanation of the architecture flow",
        "mermaid": "flowchart LR\n  A[\"Client\"] -->|request| B[\"Handler\"]",
        "nodes": [{"id": "client", "label": "Client", "sublabel": "browser", "kind": "actor|changed|service|verified|warning"}],
        "edges": [{"from": "client", "to": "api", "label": "POST /..."}]
      },
      "fixes": [
        {"title": "Short bug/issue fixed", "root_cause": "Why it failed", "fix": "What changed to fix it", "files": ["path/to/file.go"]}
      ],
      "decisions": [
        {"decision": "Choice made", "rationale": "Why this approach was chosen", "alternative": "Alternative rejected or trade-off"}
      ],
      "onboarding": {
        "entry_points": ["path/to/main_file.go — short role"],
        "setup_and_run": ["go test ./internal/..."],
        "config_and_env": ["ENV_VAR or route or table"],
        "gotchas": ["Non-obvious invariant or trap"]
      },
      "gaps": [
        {"id": "short-slug", "severity": "high|medium|low", "title": "What is missing or unfinished", "detail": "Current state and impact", "next_step": "Concrete next step for the next developer or agent", "target_file": "path/to/file.go"}
      ],
      "sections": [
        {"id": "sec-1", "heading": "Optional focused detail heading", "body": "...", "bullets": [], "code_title": "", "code_block": "", "table_headers": [], "table_rows": []}
      ]
    }
  ]
}

` + reviewkit.UntrustedSystemNote

	genCfg := map[string]any{
		"temperature":      0.2,
		"responseMimeType": "application/json",
		"maxOutputTokens":  6144,
	}
	if lvl := strings.TrimSpace(g.cfg.ThinkingLevel); lvl != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": lvl}
	}
	reqPayload, _ := json.Marshal(map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]any{{"text": reviewkit.WrapUntrusted(string(digestRaw))}},
			},
		},
		"generationConfig": genCfg,
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(reqPayload))
	if err != nil {
		return GenerationResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return GenerationResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return GenerationResult{}, fmt.Errorf("vertex lore http %d: %s", resp.StatusCode, clipRunes(string(body), 240))
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return GenerationResult{}, err
	}
	var jsonText string
	for _, cand := range parsed.Candidates {
		for _, part := range cand.Content.Parts {
			if strings.TrimSpace(part.Text) != "" {
				jsonText = strings.TrimSpace(part.Text)
				break
			}
		}
		if jsonText != "" {
			break
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	jsonText = strings.TrimSpace(jsonText)

	var out StructuredLoreSync
	if err := json.Unmarshal([]byte(jsonText), &out); err != nil {
		return GenerationResult{}, err
	}
	if len(out.Pages) == 0 {
		out = baseline
	}
	return GenerationResult{
		Structured:   out,
		VertexModel:  model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: (parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount),
	}, nil
}

// CompilePageMarkdown renders one Lore documentation page as clean GitHub-Flavored Markdown
// ready for both developers and coding agents.
func CompilePageMarkdown(snap marketplace.SessionSnapshotV1, page LorePageDraft, _ map[string]LoreEvidenceItem) string {
	var b strings.Builder
	repo := tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace)
	fmt.Fprintf(&b, "# %s\n\n", page.Title)
	fmt.Fprintf(&b, "> **Category:** %s · **Repository:** `%s` · **Status:** %s\n\n", nonEmpty(page.Category, "Features"), repo, nonEmpty(page.Operation, "created"))
	if page.Summary != "" && !strings.EqualFold(strings.TrimSpace(page.Summary), strings.TrimSpace(page.Overview)) {
		fmt.Fprintf(&b, "%s\n\n", page.Summary)
	}
	if strings.TrimSpace(page.Overview) != "" {
		b.WriteString("## Overview\n\n")
		fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(page.Overview))
	}
	mermaid := strings.TrimSpace(page.Diagram.Mermaid)
	if mermaid == "" && len(page.Diagram.Nodes) > 0 {
		mermaid = buildMermaidFlow(page.Diagram.Nodes, page.Diagram.Edges)
	}
	if mermaid != "" {
		b.WriteString("## Design Diagram\n\n")
		if strings.TrimSpace(page.Diagram.Caption) != "" {
			fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(page.Diagram.Caption))
		}
		fence := reviewkit.MarkdownCodeFence(mermaid)
		fmt.Fprintf(&b, "%smermaid\n%s\n%s\n\n", fence, mermaid, fence)
	}
	if len(page.Fixes) > 0 {
		b.WriteString("## Fixes Made\n\n")
		for _, fx := range page.Fixes {
			fmt.Fprintf(&b, "- **%s** — %s", fx.Title, fx.Fix)
			if fx.RootCause != "" {
				fmt.Fprintf(&b, " _(Root cause: %s)_", fx.RootCause)
			}
			if len(fx.Files) > 0 {
				fmt.Fprintf(&b, " · Files: `%s`", strings.Join(fx.Files, "`, `"))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if len(page.Decisions) > 0 {
		b.WriteString("## Decisions\n\n")
		for _, dc := range page.Decisions {
			fmt.Fprintf(&b, "- **%s** — %s", dc.Decision, dc.Rationale)
			if dc.Alternative != "" {
				fmt.Fprintf(&b, " _(Alternative / trade-off: %s)_", dc.Alternative)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if page.Onboarding != nil && !page.Onboarding.IsEmpty() {
		b.WriteString("## Onboarding\n\n")
		if len(page.Onboarding.EntryPoints) > 0 {
			b.WriteString("### Entry Points\n\n")
			for _, ep := range page.Onboarding.EntryPoints {
				fmt.Fprintf(&b, "- `%s`\n", ep)
			}
			b.WriteString("\n")
		}
		if len(page.Onboarding.SetupAndRun) > 0 {
			b.WriteString("### Run & Verify\n\n")
			cmdBlock := strings.Join(page.Onboarding.SetupAndRun, "\n")
			fence := reviewkit.MarkdownCodeFence(cmdBlock)
			fmt.Fprintf(&b, "%ssh\n%s\n%s\n\n", fence, cmdBlock, fence)
		}
		if len(page.Onboarding.ConfigAndEnv) > 0 {
			b.WriteString("### Config & Interfaces\n\n")
			for _, cfg := range page.Onboarding.ConfigAndEnv {
				fmt.Fprintf(&b, "- %s\n", cfg)
			}
			b.WriteString("\n")
		}
		if len(page.Onboarding.Gotchas) > 0 {
			b.WriteString("### Gotchas\n\n")
			for _, g := range page.Onboarding.Gotchas {
				fmt.Fprintf(&b, "- %s\n", g)
			}
			b.WriteString("\n")
		}
	}
	if len(page.Gaps) > 0 {
		b.WriteString("## Open Gaps & Next Steps\n\n")
		for _, gp := range page.Gaps {
			sev := strings.ToUpper(nonEmpty(gp.Severity, "medium"))
			if gp.TargetFile != "" {
				fmt.Fprintf(&b, "- **[%s] %s** (`%s`) — %s\n", sev, gp.Title, gp.TargetFile, gp.Detail)
			} else {
				fmt.Fprintf(&b, "- **[%s] %s** — %s\n", sev, gp.Title, gp.Detail)
			}
			if gp.NextStep != "" {
				fmt.Fprintf(&b, "  - Next step: %s\n", gp.NextStep)
			}
		}
		b.WriteString("\n")
	}
	for _, sec := range page.Sections {
		fmt.Fprintf(&b, "## %s\n\n", sec.Heading)
		if sec.Body != "" {
			fmt.Fprintf(&b, "%s\n\n", sec.Body)
		}
		for _, bl := range sec.Bullets {
			fmt.Fprintf(&b, "- %s\n", bl)
		}
		if len(sec.Bullets) > 0 {
			b.WriteString("\n")
		}
		if sec.Callout != "" {
			fmt.Fprintf(&b, "> %s\n\n", sec.Callout)
		}
		if len(sec.TableHeaders) > 0 && len(sec.TableRows) > 0 {
			fmt.Fprintf(&b, "| %s |\n", strings.Join(sec.TableHeaders, " | "))
			seps := make([]string, len(sec.TableHeaders))
			for i := range seps {
				seps[i] = "---"
			}
			fmt.Fprintf(&b, "| %s |\n", strings.Join(seps, " | "))
			for _, row := range sec.TableRows {
				fmt.Fprintf(&b, "| %s |\n", strings.Join(row, " | "))
			}
			b.WriteString("\n")
		}
		if sec.CodeBlock != "" {
			fence := reviewkit.MarkdownCodeFence(sec.CodeBlock)
			fmt.Fprintf(&b, "%s\n%s\n%s\n\n", fence, sec.CodeBlock, fence)
		}
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// CompileAgentHandoff formats a StoredPagePayload into a concise, self-contained
// continuation brief ready to paste into a coding agent or hand to a teammate.
func CompileAgentHandoff(repoKey, title, summary string, payload StoredPagePayload) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Handoff: %s\n", nonEmpty(title, "Feature Documentation"))
	if repoKey != "" {
		fmt.Fprintf(&b, "Repository: `%s`\n", repoKey)
	}
	b.WriteString("\n")
	if ov := nonEmpty(payload.Overview, summary); ov != "" {
		fmt.Fprintf(&b, "## Context\n%s\n\n", ov)
	}
	if payload.Onboarding != nil && !payload.Onboarding.IsEmpty() {
		b.WriteString("## Start Here (Onboarding)\n")
		if len(payload.Onboarding.EntryPoints) > 0 {
			b.WriteString("Entry points:\n")
			for _, ep := range payload.Onboarding.EntryPoints {
				fmt.Fprintf(&b, "- %s\n", ep)
			}
		}
		if len(payload.Onboarding.SetupAndRun) > 0 {
			b.WriteString("Verify / run commands:\n")
			for _, cmd := range payload.Onboarding.SetupAndRun {
				fmt.Fprintf(&b, "- `%s`\n", cmd)
			}
		}
		if len(payload.Onboarding.ConfigAndEnv) > 0 {
			b.WriteString("Config / interfaces:\n")
			for _, cfg := range payload.Onboarding.ConfigAndEnv {
				fmt.Fprintf(&b, "- %s\n", cfg)
			}
		}
		if len(payload.Onboarding.Gotchas) > 0 {
			b.WriteString("Gotchas:\n")
			for _, g := range payload.Onboarding.Gotchas {
				fmt.Fprintf(&b, "- %s\n", g)
			}
		}
		b.WriteString("\n")
	}
	if len(payload.Decisions) > 0 {
		b.WriteString("## Decisions Already Made (Respect Unless Revisiting)\n")
		for _, dc := range payload.Decisions {
			fmt.Fprintf(&b, "- %s — %s", dc.Decision, dc.Rationale)
			if dc.Alternative != "" {
				fmt.Fprintf(&b, " (Rejected: %s)", dc.Alternative)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if len(payload.Fixes) > 0 {
		b.WriteString("## Fixes Already Applied\n")
		for _, fx := range payload.Fixes {
			fmt.Fprintf(&b, "- %s: %s\n", fx.Title, fx.Fix)
		}
		b.WriteString("\n")
	}
	if mermaid := strings.TrimSpace(payload.Diagram.Mermaid); mermaid != "" {
		fmt.Fprintf(&b, "## Design Diagram\n```mermaid\n%s\n```\n\n", mermaid)
	}
	if len(payload.Gaps) > 0 {
		b.WriteString("## Open Gaps & Next Steps\n")
		for _, gp := range payload.Gaps {
			fmt.Fprintf(&b, "- [%s] %s", strings.ToUpper(nonEmpty(gp.Severity, "medium")), gp.Title)
			if gp.TargetFile != "" {
				fmt.Fprintf(&b, " (`%s`)", gp.TargetFile)
			}
			fmt.Fprintf(&b, ": %s", gp.Detail)
			if gp.NextStep != "" {
				fmt.Fprintf(&b, " -> Next: %s", gp.NextStep)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	for _, sec := range payload.Sections {
		if strings.TrimSpace(sec.Body) == "" && len(sec.Bullets) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s\n", sec.Heading)
		if sec.Body != "" {
			fmt.Fprintf(&b, "%s\n", sec.Body)
		}
		for _, bl := range sec.Bullets {
			fmt.Fprintf(&b, "- %s\n", bl)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// CompileSyncMarkdown compiles all pages synthesized in a Lore session sync into a single Markdown bundle.
func CompileSyncMarkdown(snap marketplace.SessionSnapshotV1, sync StructuredLoreSync) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Lore — %s\n\n", nonEmpty(snap.Title, snap.SessionID))
	if sync.Summary != "" {
		fmt.Fprintf(&b, "%s\n\n", sync.Summary)
	}
	for i, p := range sync.Pages {
		if i > 0 {
			b.WriteString("\n---\n\n")
		}
		if p.Markdown != "" {
			b.WriteString(p.Markdown)
		} else {
			fmt.Fprintf(&b, "## %s (%s)\n\n%s\n", p.Title, p.Operation, p.Summary)
		}
	}
	return strings.TrimSpace(b.String()) + "\n"
}
