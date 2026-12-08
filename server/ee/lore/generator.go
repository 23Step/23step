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

// Generator synthesizes a concise, human-useful, illustrative Architecture
// Decision Record (ADR, MADR-light) on demand from a 23step SessionSnapshotV1
// via Vertex AI Gemini, with a deterministic baseline when Vertex is unconfigured.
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
	osGetenvRe      = regexp.MustCompile(`(?:os\.Getenv\("([A-Z][A-Z0-9_]{2,})"\)|os\.LookupEnv\("([A-Z][A-Z0-9_]{2,})"\)|process\.env\.([A-Z][A-Z0-9_]{2,})|import\.meta\.env\.([A-Z][A-Z0-9_]{2,})|os\.environ(?:\.get)?\(["']([A-Z][A-Z0-9_]{2,})["']\)|env::var\(["']([A-Z][A-Z0-9_]{2,})["']\))`)
	cliFlagRe       = regexp.MustCompile(`(?:^|[\s"'` + "`" + `])(--[a-z][a-z0-9\-]{2,})\b`)
	httpRouteRe     = regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE)\s+(/[a-zA-Z0-9_./{}\-]+)`)
	sqlDDLRe        = regexp.MustCompile(`(?i)\b(CREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?\s+[a-z0-9_]+|ALTER\s+TABLE\s+[a-z0-9_]+\s+ADD\s+COLUMN\s+[a-z0-9_]+)`)
	todoLineRe      = regexp.MustCompile(`(?i)\b(TODO|FIXME|HACK|XXX)\b[:\s-]*(.*)`)
	skipTestRe      = regexp.MustCompile(`(?i)\b(?:t\.Skip|test\.skip|it\.skip|describe\.skip|pytest\.mark\.skip|@unittest\.skip)\s*\(([^)]*)\)`)
	decisionHintRe  = regexp.MustCompile(`(?i)\b(default(?:s|ed)?\s+to|instead\s+of|rather\s+than|opt-in|trade-?off|keep\s+.*\s+simple|avoid\s+|backwards?\s+compat|decided\s+to|prefer(?:s|red)?\s+|so\s+that|never\s+|rejected|alternative|option\s+[ab12]|zero\s+migration|keep\s+compatible|don't\s+break)\b`)
	alternativeRe   = regexp.MustCompile(`(?i)\b(?:instead\s+of|rather\s+than|rejected|avoid(?:ed|ing)?|alternatively|could\s+have\s+used|switched\s+from)\b([^.;\n]{6,140})`)
	gapThoughtRe    = regexp.MustCompile(`(?i)\b(for\s+now|follow[\s-]?up|later|not\s+yet|missing\s+test|untested|workaround|todo|limitation|still\s+needs|left\s+out|deferred|caveat|open\s+question)\b`)
	meaningfulCmdRe = regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:go\s+(?:test|build|run|vet)|npm\s+(?:run|test|ci|install)|pnpm\s+(?:run|test|install)|yarn\s+(?:run|test|install)|bun\s+(?:run|test|install)|npx\s+(?:jest|vitest|playwright|cypress|astro|tsc|vite)|pytest|python3?\s+-m\s+(?:pytest|unittest)|cargo\s+(?:test|build|check|run)|make\s+\S+|docker\s+(?:build|compose)|node\s+--test|./deploy/|./scripts/|sh\s+\S+\.sh|bash\s+\S+\.sh)\b`)
)

// NormalizeSlug converts raw text into a clean kebab-case slug.
func NormalizeSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	if s == "" {
		return "decision"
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

type adrSignals struct {
	repoKey          string
	prompts          []string
	userFollowUps    []string
	assistantNotes   []string
	decisionNotes    []string
	alternativeHints []string
	gapNotes         []string
	comments         []string
	commentAuthors   []string
	diffFiles        []diffSummaryRow
	prodFiles        []string
	testFiles        []string
	layers           map[string][]string
	routes           []string
	envVars          []string
	cliFlags         []string
	migrations       []string
	todoItems        []todoGapItem
	verifyCommands   []string
	testCommands     []cmdSummaryRow
	passedTests      int
	failedTests      int
	failedThenPassed []string
	stillFailingCmds []cmdSummaryRow
	toolErrors       []string
	failedRuns       []string
	visualProof      []lastlook.VisualProofItem
	evidence         []LoreEvidenceItem
	runs             []LoreRunSummary
	totalAdded       int
	totalRemoved     int
}

type diffSummaryRow struct {
	file    string
	action  string
	layer   string
	added   int
	removed int
	summary string
	hunk    string
	runIdx  int
	runID   string
	href    string
}

type cmdSummaryRow struct {
	cmd     string
	exit    string
	outcome reviewkit.Outcome
	isTest  bool
	runIdx  int
	runID   string
	href    string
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
	case strings.HasSuffix(base, "_http.go") || strings.HasSuffix(base, "_http_ee.go") || strings.Contains(low, "/api/") || strings.Contains(low, "/mcp/") || strings.Contains(low, "/routes") || strings.Contains(low, "/handlers") || base == "server.go":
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

func extractADRSignals(snap marketplace.SessionSnapshotV1) adrSignals {
	sig := adrSignals{
		repoKey: tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace),
		layers:  make(map[string][]string),
	}

	addEvidence := func(item LoreEvidenceItem) {
		if len(sig.evidence) >= 14 {
			return
		}
		if strings.TrimSpace(item.Title) == "" && strings.TrimSpace(item.Snippet) == "" {
			return
		}
		idx := len(sig.evidence) + 1
		item.ID = fmt.Sprintf("E%d", idx)
		if item.Badge == "" {
			item.Badge = item.ID
		}
		sig.evidence = append(sig.evidence, item)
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
			Prompt:   clipRunes(r.Prompt, 200),
			Duration: formatDurMS(r.DurationMS),
			Steps:    len(r.Traces) + len(r.Commands) + len(r.Frames),
			Frames:   len(r.Frames),
			Outcome:  nonEmpty(r.Outcome, "completed"),
			StepHref: stepHref,
		})

		if p := strings.TrimSpace(r.Prompt); p != "" && !r.IsBackground {
			prevLen := len(sig.prompts)
			sig.prompts = appendUnique(sig.prompts, clipRunes(p, 560), 8)
			if len(sig.prompts) > prevLen && prevLen < 3 {
				title := "Initial prompt"
				if prevLen > 0 {
					title = "Follow-up direction"
				}
				addEvidence(LoreEvidenceItem{
					RunIndex: rIdx,
					RunID:    r.RunID,
					Kind:     "prompt",
					Title:    title,
					Meta:     fmt.Sprintf("Run %d · user prompt", rIdx),
					Snippet:  clipRunes(p, 260),
					StepHref: stepHref,
				})
			}
		}
		if r.Killed || strings.EqualFold(r.Outcome, "error") || strings.EqualFold(r.Outcome, "failed") || strings.EqualFold(r.Outcome, "quota_exceeded") {
			detail := nonEmpty(r.OutcomeDetail, r.Outcome, "interrupted")
			sig.failedRuns = appendUnique(sig.failedRuns, fmt.Sprintf("%s (%s)", nonEmpty(r.Name, "work item"), clipRunes(detail, 120)), 4)
		}
		for _, cm := range r.Comments {
			if body := strings.TrimSpace(cm.Body); body != "" {
				author := strings.TrimSpace(cm.Author)
				if author != "" {
					sig.commentAuthors = appendUnique(sig.commentAuthors, author, 6)
				}
				prevLen := len(sig.comments)
				sig.comments = appendUnique(sig.comments, clipRunes(body, 320), 8)
				if len(sig.comments) > prevLen && prevLen < 3 {
					meta := fmt.Sprintf("Run %d · comment", rIdx)
					if author != "" {
						meta = fmt.Sprintf("Run %d · %s", rIdx, author)
					}
					addEvidence(LoreEvidenceItem{
						RunIndex: rIdx,
						RunID:    r.RunID,
						Kind:     "comment",
						Title:    "Reviewer / team note",
						Meta:     meta,
						Snippet:  clipRunes(body, 260),
						StepHref: stepHref,
					})
				}
			}
		}

		for _, te := range r.Traces {
			kind := strings.ToLower(strings.TrimSpace(te.Kind))
			text := strings.TrimSpace(te.Text)
			if kind == "user_prompt" && len(text) > 10 && !r.IsBackground {
				sig.userFollowUps = appendUnique(sig.userFollowUps, clipRunes(text, 420), 8)
			}
			if (kind == "thought" || kind == "reasoning" || kind == "thinking") && len(text) > 20 {
				if gapThoughtRe.MatchString(text) {
					sig.gapNotes = appendUnique(sig.gapNotes, clipRunes(text, 320), 8)
				}
				if m := alternativeRe.FindString(text); strings.TrimSpace(m) != "" {
					sig.alternativeHints = appendUnique(sig.alternativeHints, clipRunes(strings.TrimSpace(m), 180), 6)
				}
				if decisionHintRe.MatchString(text) {
					prevLen := len(sig.decisionNotes)
					sig.decisionNotes = appendUnique(sig.decisionNotes, clipRunes(text, 360), 12)
					if len(sig.decisionNotes) > prevLen && prevLen < 3 {
						addEvidence(LoreEvidenceItem{
							RunIndex: rIdx,
							RunID:    r.RunID,
							Kind:     "thought",
							Title:    "Design rationale trace",
							Meta:     fmt.Sprintf("Run %d · reasoning", rIdx),
							Snippet:  clipRunes(text, 260),
							StepHref: stepHref,
						})
					}
				} else if len(sig.decisionNotes) < 4 {
					sig.decisionNotes = appendUnique(sig.decisionNotes, clipRunes(text, 320), 12)
				}
			}
			if (kind == "assistant" || kind == "assistant_response" || kind == "text" || kind == "response" || kind == "message" || kind == "final") && len(text) > 24 {
				sig.assistantNotes = appendUnique(sig.assistantNotes, clipRunes(text, 560), 8)
			}
			if strings.EqualFold(te.Status, "error") || strings.Contains(strings.ToLower(te.Status), "fail") {
				hadEarlierFailure = true
				errMsg := clipRunes(nonEmpty(te.Result, te.Text), 180)
				if errMsg != "" {
					sig.toolErrors = appendUnique(sig.toolErrors, fmt.Sprintf("%s: %s", nonEmpty(te.ToolName, te.Kind), errMsg), 8)
				}
			}
			if filePath, action, added, removed, newStr, hunk, summary, ok := parseEditTrace(r.Workspace, te); ok {
				sig.totalAdded += added
				sig.totalRemoved += removed
				layer := classifyFileLayer(filePath)
				if prevIdx, exists := seenDiffFile[filePath]; exists {
					sig.diffFiles[prevIdx].added += added
					sig.diffFiles[prevIdx].removed += removed
					sig.diffFiles[prevIdx].summary = fmt.Sprintf("%s %s (+%d/-%d lines)", titleWord(sig.diffFiles[prevIdx].action), path.Base(filePath), sig.diffFiles[prevIdx].added, sig.diffFiles[prevIdx].removed)
					if len(sig.diffFiles[prevIdx].hunk) < 1800 {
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
						runIdx:  rIdx,
						runID:   r.RunID,
						href:    stepHref,
					})
					sig.layers[layer] = appendUnique(sig.layers[layer], filePath, 12)
					if layer == "test" {
						sig.testFiles = appendUnique(sig.testFiles, filePath, 16)
					} else {
						sig.prodFiles = appendUnique(sig.prodFiles, filePath, 20)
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
				cmd:     clipRunes(cmdStr, 160),
				exit:    exitStr,
				outcome: outcome,
				isTest:  isTest,
				runIdx:  rIdx,
				runID:   r.RunID,
				href:    stepHref,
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
				sig.verifyCommands = appendUnique(sig.verifyCommands, clipRunes(cmdStr, 140), 6)
			}
		}
	}

	// Attach compact file-diff & verification command evidence items.
	diffEv := 0
	for _, df := range sig.diffFiles {
		if df.layer == "test" || diffEv >= 4 {
			continue
		}
		diffEv++
		addEvidence(LoreEvidenceItem{
			RunIndex: df.runIdx,
			RunID:    df.runID,
			Kind:     "diff",
			Title:    df.file,
			Meta:     fmt.Sprintf("Run %d · %s · +%d/-%d", df.runIdx, df.action, df.added, df.removed),
			Snippet:  clipRunes(df.hunk, 300),
			StepHref: df.href,
		})
	}
	cmdEv := 0
	for i := len(sig.testCommands) - 1; i >= 0 && cmdEv < 2; i-- {
		tc := sig.testCommands[i]
		cmdEv++
		addEvidence(LoreEvidenceItem{
			RunIndex: tc.runIdx,
			RunID:    tc.runID,
			Kind:     "command",
			Title:    clipRunes(tc.cmd, 72),
			Meta:     fmt.Sprintf("Run %d · %s", tc.runIdx, tc.exit),
			Snippet:  fmt.Sprintf("$ %s\n-> %s", tc.cmd, tc.exit),
			StepHref: tc.href,
		})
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

	return sig
}

func extractCodeSurfaces(sig *adrSignals, filePath, newStr string) {
	if strings.TrimSpace(newStr) == "" {
		return
	}
	for _, m := range httpRouteRe.FindAllStringSubmatch(newStr, 8) {
		if len(m) >= 3 {
			sig.routes = appendUnique(sig.routes, m[1]+" "+m[2], 12)
		}
	}
	for _, m := range osGetenvRe.FindAllStringSubmatch(newStr, 10) {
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
			if i < 20 {
				fmt.Fprintf(&b, "-%s\n", ln)
			}
		}
	}
	if newStr != "" {
		lines := strings.Split(newStr, "\n")
		for i, ln := range lines {
			added++
			if i < 28 {
				fmt.Fprintf(&b, "+%s\n", ln)
			}
		}
		if len(lines) > 28 {
			fmt.Fprintf(&b, "+… (%d more lines)\n", len(lines)-28)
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

// buildDecisionDiagram constructs a compact illustrative component flow diagram
// when Vertex does not provide one (offline deterministic mode).
func buildDecisionDiagram(title string, sig adrSignals) lastlook.DiagramSection {
	type layerSpec struct {
		key     string
		id      string
		label   string
		kind    string
		edgeOut string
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

	if len(nodes) == 1 {
		only := nodes[0]
		nodes = []lastlook.DiagramNode{
			{ID: "caller", Label: "Caller / Client", Sublabel: clipRunes(title, 26), Kind: "actor"},
			only,
		}
		edges = []lastlook.DiagramEdge{
			{From: "caller", To: only.ID, Label: "uses"},
		}
		prevID = only.ID
	}

	if len(nodes) == 0 {
		return lastlook.DiagramSection{}
	}

	if len(sig.testFiles) > 0 || len(sig.testCommands) > 0 {
		kind := "verified"
		sub := summarizeBasenames(sig.testFiles, 2)
		if sub == "" {
			sub = "automated checks"
		}
		edgeLbl := "verified by"
		if len(sig.stillFailingCmds) > 0 {
			kind = "warning"
			edgeLbl = "failing check"
		} else if sig.passedTests == 0 {
			kind = "warning"
			edgeLbl = "needs verification"
		}
		nodes = append(nodes, lastlook.DiagramNode{
			ID:       "tests",
			Label:    "Verification",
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
		Title:   "Architecture & Impact Flow",
		Caption: fmt.Sprintf("Touched component boundaries in %s", sig.repoKey),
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

func defaultADRStatus(sig adrSignals) string {
	if len(sig.stillFailingCmds) > 0 || len(sig.failedRuns) > 0 {
		return ADRStatusNeedsVerification
	}
	if sig.passedTests > 0 {
		return ADRStatusAccepted
	}
	return ADRStatusProposed
}

func synthesizeBaselineADR(snap marketplace.SessionSnapshotV1, sig adrSignals, now time.Time) StructuredLoreSync {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	dateStr := now.UTC().Format("2006-01-02")
	title := nonEmpty(snap.Title, "Architecture Decision Record")
	slug := NormalizeSlug(title)
	status := defaultADRStatus(sig)

	var deciders []string
	if owner := strings.TrimSpace(snap.OwnerEmail); owner != "" {
		deciders = appendUnique(deciders, owner, 6)
	}
	for _, ca := range sig.commentAuthors {
		deciders = appendUnique(deciders, ca, 6)
	}

	contextText := ""
	if len(sig.prompts) > 0 {
		contextText = ensureSentence(sig.prompts[0])
	} else {
		contextText = fmt.Sprintf("Change introduced in `%s`.", sig.repoKey)
	}

	decisionText := ""
	if len(sig.assistantNotes) > 0 {
		decisionText = ensureSentence(sig.assistantNotes[len(sig.assistantNotes)-1])
	} else if len(sig.decisionNotes) > 0 {
		decisionText = ensureSentence(sig.decisionNotes[0])
	} else if len(sig.prodFiles) > 0 {
		decisionText = fmt.Sprintf("Implemented the requested change directly in %s.", strings.Join(sig.prodFiles[:min(len(sig.prodFiles), 4)], ", "))
	} else {
		decisionText = contextText
	}

	tldr := clipRunes(nonEmpty(firstItem(sig.decisionNotes), decisionText), 200)

	var drivers []string
	for _, n := range sig.decisionNotes {
		if len(drivers) >= 3 {
			break
		}
		drivers = appendUnique(drivers, clipRunes(n, 130), 3)
	}
	for _, cm := range sig.comments {
		if len(drivers) >= 4 {
			break
		}
		drivers = appendUnique(drivers, clipRunes(cm, 130), 4)
	}

	var options []ADROption
	chosenOpt := ADROption{
		Name:    clipRunes(title, 64),
		Chosen:  true,
		Summary: clipRunes(decisionText, 220),
	}
	if sig.passedTests > 0 {
		chosenOpt.Pros = append(chosenOpt.Pros, fmt.Sprintf("Verified by %d passing test command(s).", sig.passedTests))
	}
	if len(sig.prodFiles) > 0 {
		chosenOpt.Pros = append(chosenOpt.Pros, fmt.Sprintf("Contained within %d production file(s).", len(sig.prodFiles)))
	}
	if len(sig.todoItems) > 0 {
		chosenOpt.Cons = append(chosenOpt.Cons, fmt.Sprintf("Leaves %d follow-up marker(s) in code.", len(sig.todoItems)))
	}
	options = append(options, chosenOpt)

	for i, alt := range sig.alternativeHints {
		if i >= 2 {
			break
		}
		options = append(options, ADROption{
			Name:    fmt.Sprintf("Rejected alternative %d", i+1),
			Chosen:  false,
			Summary: clipRunes(alt, 160),
			WhyNot:  "Deprioritized during implementation in favor of the chosen approach.",
		})
	}

	var consequences ADRConsequences
	if sig.passedTests > 0 {
		consequences.Positive = append(consequences.Positive, "Automated checks passed after applying the change.")
	}
	if len(sig.failedThenPassed) > 0 {
		consequences.Positive = append(consequences.Positive, fmt.Sprintf("Resolved failing verification (`%s`).", sig.failedThenPassed[0]))
	}
	if len(sig.prodFiles) > 0 && len(sig.testFiles) == 0 {
		consequences.Negative = append(consequences.Negative, "No dedicated test files were modified alongside production code.")
	}
	if len(sig.migrations) > 0 {
		consequences.Risks = append(consequences.Risks, fmt.Sprintf("Includes schema change (%s); confirm rollout compatibility.", sig.migrations[0]))
	}
	if len(sig.stillFailingCmds) > 0 {
		consequences.Risks = append(consequences.Risks, fmt.Sprintf("Verification still failing: `%s` (%s).", sig.stillFailingCmds[0].cmd, sig.stillFailingCmds[0].exit))
	}

	var cfgList []string
	for _, rt := range sig.routes {
		cfgList = appendUnique(cfgList, "Route: "+rt, 10)
	}
	for _, ev := range sig.envVars {
		cfgList = appendUnique(cfgList, "Env: "+ev, 10)
	}
	for _, fl := range sig.cliFlags {
		cfgList = appendUnique(cfgList, "Flag: "+fl, 8)
	}
	for _, mig := range sig.migrations {
		cfgList = appendUnique(cfgList, "Schema: "+mig, 8)
	}

	var affected []ADRAffectedFile
	for _, df := range sig.diffFiles {
		if len(affected) >= 12 {
			break
		}
		affected = append(affected, ADRAffectedFile{
			Path:   df.file,
			Layer:  titleWord(df.layer),
			Change: fmt.Sprintf("%s (+%d/-%d)", df.action, df.added, df.removed),
		})
	}

	var questions []ADRQuestion
	addQ := func(sev, qTitle, detail, nextStep, targetFile string) {
		if len(questions) >= 6 || strings.TrimSpace(qTitle) == "" {
			return
		}
		questions = append(questions, ADRQuestion{
			ID:         fmt.Sprintf("q-%d", len(questions)+1),
			Severity:   sev,
			Title:      qTitle,
			Detail:     detail,
			NextStep:   nextStep,
			TargetFile: targetFile,
		})
	}
	for _, fc := range sig.stillFailingCmds {
		addQ("high", "Failing verification command", fmt.Sprintf("`%s` exited with %s without a subsequent passing run.", fc.cmd, fc.exit), fmt.Sprintf("Fix and re-run `%s`.", fc.cmd), firstItem(sig.prodFiles))
	}
	for _, fr := range sig.failedRuns {
		addQ("high", "Interrupted implementation path", fmt.Sprintf("Work ended prematurely: %s.", fr), "Review partial edits and finish verification.", firstItem(sig.prodFiles))
	}
	for _, td := range sig.todoItems {
		addQ("medium", fmt.Sprintf("Open marker in %s", path.Base(td.file)), td.text, fmt.Sprintf("Resolve marker in `%s` or file a tracked issue.", td.file), td.file)
	}
	for _, gn := range sig.gapNotes {
		addQ("low", "Deferred follow-up", gn, "Confirm whether this needs a follow-up decision.", firstItem(sig.prodFiles))
	}

	noMajor := len(sig.alternativeHints) == 0 && len(sig.decisionNotes) == 0 && len(sig.migrations) == 0 && len(sig.routes) == 0 && len(sig.prodFiles) <= 1 && (sig.totalAdded+sig.totalRemoved) < 30
	scopeNote := ""
	if noMajor {
		scopeNote = "Small, localized change with no competing architectural alternatives recorded in this session."
	}

	diag := buildDecisionDiagram(title, sig)

	rec := &ADRRecord{
		Slug:                slug,
		Filename:            BuildADRFilename(dateStr, slug),
		Title:               title,
		Status:              status,
		Date:                dateStr,
		Branch:              strings.TrimSpace(snap.GitBranch),
		Deciders:            deciders,
		NoMajorDecision:     noMajor,
		ScopeNote:           scopeNote,
		TLDR:                tldr,
		Context:             contextText,
		Drivers:             drivers,
		Decision:            decisionText,
		Diagram:             diag,
		Options:             options,
		Consequences:        consequences,
		AffectedFiles:       affected,
		ConfigAndInterfaces: cfgList,
		VerifyCommands:      append([]string(nil), sig.verifyCommands...),
		OpenQuestions:       questions,
	}
	rec.ReadTime = estimateADRReadTime(rec)

	return StructuredLoreSync{
		RepoKey:     sig.repoKey,
		Summary:     tldr,
		ADR:         rec,
		Diagram:     diag,
		VisualProof: sig.visualProof,
		Evidence:    sig.evidence,
		Runs:        sig.runs,
	}
}

func firstItem(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}

func estimateADRReadTime(rec *ADRRecord) string {
	if rec == nil {
		return "1 min read"
	}
	words := len(strings.Fields(rec.TLDR + " " + rec.Context + " " + rec.Decision))
	for _, o := range rec.Options {
		words += len(strings.Fields(o.Summary + " " + o.WhyNot))
	}
	mins := (words + 140) / 170
	if mins < 1 {
		mins = 1
	}
	if mins > 5 {
		mins = 5
	}
	return fmt.Sprintf("%d min read", mins)
}

// Generate synthesizes a concise Architecture Decision Record from snap using the current UTC date.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1, existing []ExistingPageHint) (GenerationResult, error) {
	return g.GenerateAt(ctx, snap, existing, time.Now().UTC())
}

// GenerateAt synthesizes a concise Architecture Decision Record stamped with now.
// When Vertex credentials/endpoint are configured, LLM errors are returned directly
// instead of silently writing regex output and charging AI credits.
func (g *Generator) GenerateAt(ctx context.Context, snap marketplace.SessionSnapshotV1, _ []ExistingPageHint, now time.Time) (GenerationResult, error) {
	sig := extractADRSignals(snap)
	base := synthesizeBaselineADR(snap, sig, now)

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		vRes, err := g.callVertexGemini(ctx, snap, sig, base)
		if err != nil {
			return GenerationResult{}, err
		}
		merged := sanitizeAndGroundADR(vRes.Structured, base, sig, now)
		md := CompileADRMarkdown(merged.RepoKey, merged.ADR, merged.Evidence, merged.Runs)
		return GenerationResult{
			Structured:   merged,
			Markdown:     md,
			VertexModel:  reviewkit.ModelLabel(vRes.VertexModel, true),
			InputTokens:  vRes.InputTokens,
			OutputTokens: vRes.OutputTokens,
		}, nil
	}

	md := CompileADRMarkdown(base.RepoKey, base.ADR, base.Evidence, base.Runs)
	return GenerationResult{
		Structured:  base,
		Markdown:    md,
		VertexModel: reviewkit.HeuristicLabel,
	}, nil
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

func sanitizeStringList(items []string, max, maxRunes int) []string {
	var out []string
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if maxRunes > 0 {
			it = clipRunes(it, maxRunes)
		}
		out = appendUnique(out, it, max)
	}
	return out
}

func sanitizeAndGroundADR(cand, fallback StructuredLoreSync, sig adrSignals, now time.Time) StructuredLoreSync {
	out := fallback
	baseADR := *fallback.ADR
	rec := baseADR

	evSet := make(map[string]bool, len(sig.evidence))
	for _, ev := range sig.evidence {
		evSet[strings.ToUpper(ev.ID)] = true
	}

	c := cand.ADR
	if c == nil && len(cand.Pages) > 0 {
		// Accept legacy mock responses gracefully during transitions.
		c = ExtractEffectiveADR(cand, baseADR.Title, sig.repoKey, baseADR.Branch, firstItem(baseADR.Deciders), now.UTC().Format(time.RFC3339))
	}
	if c != nil {
		if t := strings.TrimSpace(c.Title); t != "" {
			rec.Title = clipRunes(t, 120)
		}
		rec.Slug = NormalizeSlug(nonEmpty(c.Slug, rec.Title))
		rec.Date = nonEmpty(extractISODate(c.Date), baseADR.Date)
		rec.Filename = BuildADRFilename(rec.Date, rec.Slug)
		rec.Status = NormalizeADRStatus(c.Status, baseADR.Status)
		// Never let the LLM claim Accepted when verification is actively failing.
		if len(sig.stillFailingCmds) > 0 || len(sig.failedRuns) > 0 {
			if rec.Status == ADRStatusAccepted {
				rec.Status = ADRStatusNeedsVerification
			}
		}
		rec.NoMajorDecision = c.NoMajorDecision
		rec.ScopeNote = clipRunes(c.ScopeNote, 240)
		if v := strings.TrimSpace(c.TLDR); v != "" {
			rec.TLDR = clipRunes(v, 320)
		}
		if v := strings.TrimSpace(c.Context); v != "" {
			rec.Context = clipRunes(v, 1400)
		}
		if v := strings.TrimSpace(c.Decision); v != "" {
			rec.Decision = clipRunes(v, 1600)
		}
		rec.Drivers = sanitizeStringList(c.Drivers, 6, 180)
		rec.Invariants = sanitizeStringList(c.Invariants, 6, 220)
		if dec := sanitizeStringList(c.Deciders, 6, 100); len(dec) > 0 {
			rec.Deciders = dec
		}
		if len(c.Diagram.Nodes) > 0 || strings.TrimSpace(c.Diagram.Mermaid) != "" {
			d := c.Diagram
			if strings.TrimSpace(d.Mermaid) == "" && len(d.Nodes) > 0 {
				d.Mermaid = buildMermaidFlow(d.Nodes, d.Edges)
			}
			rec.Diagram = d
		} else if len(cand.Diagram.Nodes) > 0 || strings.TrimSpace(cand.Diagram.Mermaid) != "" {
			d := cand.Diagram
			if strings.TrimSpace(d.Mermaid) == "" && len(d.Nodes) > 0 {
				d.Mermaid = buildMermaidFlow(d.Nodes, d.Edges)
			}
			rec.Diagram = d
		}

		var cleanOpts []ADROption
		for _, o := range c.Options {
			name := strings.TrimSpace(o.Name)
			sum := strings.TrimSpace(o.Summary)
			if name == "" && sum == "" {
				continue
			}
			var cites []string
			for _, cid := range o.CiteIDs {
				up := strings.ToUpper(strings.TrimSpace(cid))
				if evSet[up] {
					cites = appendUnique(cites, up, 4)
				}
			}
			cleanOpts = append(cleanOpts, ADROption{
				Name:    clipRunes(nonEmpty(name, sum), 80),
				Chosen:  o.Chosen,
				Summary: clipRunes(nonEmpty(sum, name), 280),
				Pros:    sanitizeStringList(o.Pros, 4, 160),
				Cons:    sanitizeStringList(o.Cons, 4, 160),
				WhyNot:  clipRunes(o.WhyNot, 220),
				CiteIDs: cites,
			})
			if len(cleanOpts) >= 5 {
				break
			}
		}
		if len(cleanOpts) > 0 {
			hasChosen := false
			for _, o := range cleanOpts {
				if o.Chosen {
					hasChosen = true
					break
				}
			}
			if !hasChosen {
				cleanOpts[0].Chosen = true
			}
			rec.Options = cleanOpts
		}

		rec.Consequences = ADRConsequences{
			Positive: sanitizeStringList(c.Consequences.Positive, 5, 220),
			Negative: sanitizeStringList(c.Consequences.Negative, 5, 220),
			Risks:    sanitizeStringList(c.Consequences.Risks, 5, 220),
		}
		if len(c.AffectedFiles) > 0 {
			var files []ADRAffectedFile
			for _, af := range c.AffectedFiles {
				p := strings.TrimSpace(af.Path)
				if p == "" {
					continue
				}
				files = append(files, ADRAffectedFile{
					Path:   p,
					Layer:  titleWord(af.Layer),
					Change: clipRunes(af.Change, 48),
					Role:   clipRunes(af.Role, 140),
				})
				if len(files) >= 14 {
					break
				}
			}
			if len(files) > 0 {
				rec.AffectedFiles = files
			}
		}
		if cfg := sanitizeStringList(c.ConfigAndInterfaces, 12, 160); len(cfg) > 0 {
			rec.ConfigAndInterfaces = cfg
		}
		if cmds := sanitizeStringList(c.VerifyCommands, 6, 160); len(cmds) > 0 {
			rec.VerifyCommands = cmds
		}

		var cleanQ []ADRQuestion
		seenQID := map[string]bool{}
		for qi, q := range c.OpenQuestions {
			if strings.TrimSpace(q.Title) == "" && strings.TrimSpace(q.Detail) == "" {
				continue
			}
			qid := NormalizeSlug(q.ID)
			if q.ID == "" || qid == "decision" || seenQID[qid] {
				qid = fmt.Sprintf("q-%d", qi+1)
			}
			seenQID[qid] = true
			cleanQ = append(cleanQ, ADRQuestion{
				ID:         qid,
				Severity:   normalizeGapSeverity(q.Severity),
				Title:      clipRunes(nonEmpty(q.Title, q.Detail), 120),
				Detail:     clipRunes(nonEmpty(q.Detail, q.Title), 280),
				NextStep:   clipRunes(q.NextStep, 220),
				TargetFile: strings.TrimSpace(q.TargetFile),
			})
			if len(cleanQ) >= 6 {
				break
			}
		}
		rec.OpenQuestions = cleanQ
	}

	rec.ReadTime = estimateADRReadTime(&rec)
	out.RepoKey = sig.repoKey
	out.ADR = &rec
	out.Pages = nil
	out.Diagram = rec.Diagram
	out.Summary = clipRunes(nonEmpty(strings.TrimSpace(cand.Summary), rec.TLDR, rec.Title), 260)
	out.VisualProof = sig.visualProof
	out.Evidence = sig.evidence
	out.Runs = sig.runs
	return out
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	sig adrSignals,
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

	changedFiles := make([]map[string]any, 0, min(len(sig.diffFiles), 24))
	for i, df := range sig.diffFiles {
		if i >= 24 {
			break
		}
		changedFiles = append(changedFiles, map[string]any{
			"file":    df.file,
			"layer":   df.layer,
			"action":  df.action,
			"summary": df.summary,
			"diff":    clipRunes(df.hunk, 1100),
		})
	}
	cmds := make([]map[string]any, 0, min(len(sig.testCommands)+len(sig.verifyCommands), 14))
	for _, tc := range sig.testCommands {
		cmds = append(cmds, map[string]any{"command": tc.cmd, "exit": tc.exit, "is_test": true})
	}
	for _, sc := range sig.verifyCommands {
		if len(cmds) >= 14 {
			break
		}
		cmds = append(cmds, map[string]any{"command": sc, "exit": "exit 0"})
	}
	evCatalog := make([]map[string]any, 0, len(sig.evidence))
	for _, ev := range sig.evidence {
		evCatalog = append(evCatalog, map[string]any{
			"id":      ev.ID,
			"kind":    ev.Kind,
			"title":   ev.Title,
			"meta":    ev.Meta,
			"snippet": clipRunes(ev.Snippet, 180),
		})
	}

	digestObj := map[string]any{
		"repo_key":              sig.repoKey,
		"git_branch":            snap.GitBranch,
		"owner_email":           snap.OwnerEmail,
		"date":                  baseline.ADR.Date,
		"suggested_status":      baseline.ADR.Status,
		"title":                 snap.Title,
		"goals":                 sig.prompts,
		"user_follow_ups":       sig.userFollowUps,
		"assistant_conclusions": sig.assistantNotes,
		"decision_notes":        sig.decisionNotes,
		"alternative_hints":     sig.alternativeHints,
		"reviewer_comments":     sig.comments,
		"changed_files":         changedFiles,
		"http_routes":           sig.routes,
		"env_vars":              sig.envVars,
		"cli_flags":             sig.cliFlags,
		"schema_migrations":     sig.migrations,
		"commands":              cmds,
		"errors_encountered":    sig.toolErrors,
		"failed_then_passed":    sig.failedThenPassed,
		"detected_questions":    baseline.ADR.OpenQuestions,
		"evidence_catalog":      evCatalog,
	}
	digestRaw, _ := json.Marshal(digestObj)

	sysPrompt := `You are 23step ADR, an Architecture Decision Record writer for senior engineers.
Your job is to distill a recorded coding session into ONE concise, human-useful, illustrative Architecture Decision Record (MADR style) that a teammate would actually read and commit to docs/adr/.

CRITICAL ANTI-SLOP RULES:
1. FOCUS ON WHAT git diff CANNOT TELL YOU: why this constraint existed, what alternative approaches or dead ends were considered and rejected (especially from user corrections, reasoning traces, or failed attempts), what invariants must stay true, and what negative trade-offs we accepted.
2. BE CONCISE AND SHARP: aim for a 1–2 minute read. Use crisp imperative titles (e.g. "Use Postgres advisory locks for webhook dedup" instead of "Webhook updates"). Zero marketing fluff, zero generic filler, zero repeating the same sentence across tldr/context/decision.
3. NEVER NARRATE THE SESSION: never write "In Run 1", "the agent edited", "synthesized from 3 steps", or describe tool calls chronologically.
4. HONESTY ON SMALL CHANGES: if the session is a small bug fix, copy edit, or localized tweak with no real competing architectural options, set "no_major_decision": true, explain briefly in "scope_note", include only the real approach (1 option), and NEVER fabricate fake rejected alternatives just to pad the table.
5. ILLUSTRATIVE DIAGRAM: draw a clean 3–7 node component, boundary, or data-flow diagram illustrating the architecture around the decision (actors, changed boundary, services/stores, verification). NEVER draw a session timeline. Use node kinds from: "actor", "changed", "service", "verified", "warning".
6. STRICT GROUNDING & HONEST STATUS: ground every file, route, env var, command, decision, and open question strictly in the provided data. Cite valid evidence IDs (e.g. ["E1","E3"]) from evidence_catalog where helpful. Use "Needs Verification" if checks failed or work was interrupted; never claim "Accepted" unless checks passed or no verification failed. Omit empty arrays rather than inventing filler.
7. Output valid JSON matching this exact schema:
{
  "summary": "1-sentence executive TL;DR of the decision",
  "adr": {
    "slug": "kebab-case-decision-slug",
    "title": "Imperative architectural decision title",
    "status": "Proposed | Accepted | Needs Verification",
    "no_major_decision": false,
    "scope_note": "",
    "tldr": "1–2 crisp sentences: We chose X over Y because Z; main trade-off is W.",
    "context": "2–4 concise sentences on the problem and constraints forcing a choice.",
    "drivers": ["Concrete constraint or requirement (2–5 max)"],
    "decision": "Clear, concrete statement of the chosen design and how it works.",
    "invariants": ["Rule or contract future engineers/agents must not violate"],
    "diagram": {
      "title": "Short diagram title",
      "caption": "1-line explanation of the architecture boundary or flow",
      "mermaid": "flowchart LR\n  A[\"Client\"] -->|request| B[\"Handler\"]",
      "nodes": [{"id": "client", "label": "Client", "sublabel": "browser", "kind": "actor|changed|service|verified|warning"}],
      "edges": [{"from": "client", "to": "handler", "label": "POST /..."}]
    },
    "options": [
      {
        "name": "Option name",
        "chosen": true,
        "summary": "1-sentence description of the option",
        "pros": ["Concrete advantage"],
        "cons": ["Concrete downside or cost"],
        "why_not": "For rejected options only: why this was ruled out",
        "cite_ids": ["E1"]
      }
    ],
    "consequences": {
      "positive": ["What gets better or simpler"],
      "negative": ["What gets harder, slower, or more constrained"],
      "risks": ["Operational, migration, or maintenance risk to watch"]
    },
    "affected_files": [
      {"path": "path/to/file.go", "layer": "API|Core|Data|UI|CLI|Config|Test", "change": "modified", "role": "1-line role in this decision"}
    ],
    "config_and_interfaces": ["Route/env var/flag/schema introduced or altered"],
    "verify_commands": ["Exact passing verification command from session"],
    "open_questions": [
      {"id": "short-slug", "severity": "high|medium|low", "title": "Unresolved question or gap", "detail": "Why it matters", "next_step": "Concrete follow-up", "target_file": "path/to/file.go"}
    ]
  }
}

` + reviewkit.UntrustedSystemNote

	genCfg := map[string]any{
		"temperature":      0.2,
		"responseMimeType": "application/json",
		"maxOutputTokens":  4096,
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
		return GenerationResult{}, fmt.Errorf("vertex adr http %d: %s", resp.StatusCode, clipRunes(string(body), 240))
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
	if jsonText == "" {
		return GenerationResult{}, fmt.Errorf("vertex adr returned empty response")
	}

	var out StructuredLoreSync
	if err := json.Unmarshal([]byte(jsonText), &out); err != nil {
		return GenerationResult{}, fmt.Errorf("vertex adr invalid json: %w", err)
	}
	if out.ADR == nil && len(out.Pages) == 0 {
		// Support flat ADR JSON objects in case a model omits the outer wrapper.
		var flat ADRRecord
		if ferr := json.Unmarshal([]byte(jsonText), &flat); ferr == nil && (strings.TrimSpace(flat.Title) != "" || strings.TrimSpace(flat.Decision) != "") {
			out.ADR = &flat
			out.Summary = nonEmpty(flat.TLDR, flat.Title)
		} else {
			return GenerationResult{}, fmt.Errorf("vertex adr response missing adr object")
		}
	}
	return GenerationResult{
		Structured:   out,
		VertexModel:  model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount,
	}, nil
}

// CompileADRMarkdown renders a repo-ready, concise MADR-style Architecture Decision Record.
func CompileADRMarkdown(repoKey string, rec *ADRRecord, evidence []LoreEvidenceItem, runs []LoreRunSummary) string {
	if rec == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# ADR: %s\n\n", nonEmpty(rec.Title, "Architecture Decision Record"))
	var meta []string
	meta = append(meta, fmt.Sprintf("**Status:** %s", NormalizeADRStatus(rec.Status, ADRStatusProposed)))
	if rec.Date != "" {
		meta = append(meta, fmt.Sprintf("**Date:** %s", rec.Date))
	}
	if repoKey != "" {
		meta = append(meta, fmt.Sprintf("**Repository:** `%s`", repoKey))
	}
	if rec.Branch != "" {
		meta = append(meta, fmt.Sprintf("**Branch:** `%s`", rec.Branch))
	}
	if len(rec.Deciders) > 0 {
		meta = append(meta, fmt.Sprintf("**Deciders:** %s", strings.Join(rec.Deciders, ", ")))
	}
	fmt.Fprintf(&b, "> %s\n\n", strings.Join(meta, " · "))

	if rec.NoMajorDecision {
		note := nonEmpty(rec.ScopeNote, "Localized change with no major competing architectural alternatives recorded.")
		fmt.Fprintf(&b, "> **Scope note:** %s\n\n", note)
	}
	if strings.TrimSpace(rec.TLDR) != "" {
		fmt.Fprintf(&b, "**TL;DR:** %s\n\n", strings.TrimSpace(rec.TLDR))
	}
	if strings.TrimSpace(rec.Context) != "" {
		b.WriteString("## Context & Problem Statement\n\n")
		fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(rec.Context))
	}
	if len(rec.Drivers) > 0 {
		b.WriteString("## Decision Drivers\n\n")
		for _, d := range rec.Drivers {
			fmt.Fprintf(&b, "- %s\n", d)
		}
		b.WriteString("\n")
	}
	if strings.TrimSpace(rec.Decision) != "" {
		b.WriteString("## Decision\n\n")
		fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(rec.Decision))
	}
	if len(rec.Invariants) > 0 {
		b.WriteString("### Invariants to Preserve\n\n")
		for _, inv := range rec.Invariants {
			fmt.Fprintf(&b, "- %s\n", inv)
		}
		b.WriteString("\n")
	}

	mermaid := strings.TrimSpace(rec.Diagram.Mermaid)
	if mermaid == "" && len(rec.Diagram.Nodes) > 0 {
		mermaid = buildMermaidFlow(rec.Diagram.Nodes, rec.Diagram.Edges)
	}
	if mermaid != "" {
		heading := nonEmpty(rec.Diagram.Title, "Architecture Diagram")
		fmt.Fprintf(&b, "## %s\n\n", heading)
		if strings.TrimSpace(rec.Diagram.Caption) != "" {
			fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(rec.Diagram.Caption))
		}
		fence := reviewkit.MarkdownCodeFence(mermaid)
		fmt.Fprintf(&b, "%smermaid\n%s\n%s\n\n", fence, mermaid, fence)
	}

	if len(rec.Options) > 0 {
		b.WriteString("## Options Considered\n\n")
		b.WriteString("| Option | Outcome | Summary | Key Trade-off |\n")
		b.WriteString("| --- | --- | --- | --- |\n")
		for _, o := range rec.Options {
			outcome := "Rejected"
			if o.Chosen {
				outcome = "**Chosen**"
			}
			trade := nonEmpty(o.WhyNot, firstItem(o.Cons), firstItem(o.Pros), "—")
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n",
				escapeMDCell(o.Name), outcome, escapeMDCell(o.Summary), escapeMDCell(trade))
		}
		b.WriteString("\n")
		for _, o := range rec.Options {
			tag := "Rejected"
			if o.Chosen {
				tag = "Chosen"
			}
			fmt.Fprintf(&b, "### %s (%s)\n\n", o.Name, tag)
			if o.Summary != "" {
				fmt.Fprintf(&b, "%s\n\n", o.Summary)
			}
			for _, p := range o.Pros {
				fmt.Fprintf(&b, "- Good, because %s\n", lowerLead(p))
			}
			for _, c := range o.Cons {
				fmt.Fprintf(&b, "- Bad, because %s\n", lowerLead(c))
			}
			if !o.Chosen && o.WhyNot != "" {
				fmt.Fprintf(&b, "- **Why rejected:** %s\n", o.WhyNot)
			}
			b.WriteString("\n")
		}
	}

	if !rec.Consequences.IsEmpty() {
		b.WriteString("## Consequences\n\n")
		if len(rec.Consequences.Positive) > 0 {
			b.WriteString("**Positive**\n")
			for _, p := range rec.Consequences.Positive {
				fmt.Fprintf(&b, "- %s\n", p)
			}
			b.WriteString("\n")
		}
		if len(rec.Consequences.Negative) > 0 {
			b.WriteString("**Negative / Trade-offs**\n")
			for _, n := range rec.Consequences.Negative {
				fmt.Fprintf(&b, "- %s\n", n)
			}
			b.WriteString("\n")
		}
		if len(rec.Consequences.Risks) > 0 {
			b.WriteString("**Risks & Watch Items**\n")
			for _, rk := range rec.Consequences.Risks {
				fmt.Fprintf(&b, "- %s\n", rk)
			}
			b.WriteString("\n")
		}
	}

	if len(rec.AffectedFiles) > 0 {
		b.WriteString("## Key Files\n\n")
		b.WriteString("| File | Layer | Change | Role |\n")
		b.WriteString("| --- | --- | --- | --- |\n")
		for _, af := range rec.AffectedFiles {
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n",
				escapeMDCell(af.Path), escapeMDCell(nonEmpty(af.Layer, "—")), escapeMDCell(nonEmpty(af.Change, "—")), escapeMDCell(nonEmpty(af.Role, "—")))
		}
		b.WriteString("\n")
	}

	if len(rec.ConfigAndInterfaces) > 0 || len(rec.VerifyCommands) > 0 {
		b.WriteString("## Interfaces & Verification\n\n")
		for _, cfg := range rec.ConfigAndInterfaces {
			fmt.Fprintf(&b, "- %s\n", cfg)
		}
		if len(rec.ConfigAndInterfaces) > 0 {
			b.WriteString("\n")
		}
		if len(rec.VerifyCommands) > 0 {
			cmdBlock := strings.Join(rec.VerifyCommands, "\n")
			fence := reviewkit.MarkdownCodeFence(cmdBlock)
			fmt.Fprintf(&b, "%ssh\n%s\n%s\n\n", fence, cmdBlock, fence)
		}
	}

	if len(rec.OpenQuestions) > 0 {
		b.WriteString("## Open Questions & Follow-ups\n\n")
		for _, q := range rec.OpenQuestions {
			sev := strings.ToUpper(nonEmpty(q.Severity, "medium"))
			if q.TargetFile != "" {
				fmt.Fprintf(&b, "- **[%s] %s** (`%s`) — %s\n", sev, q.Title, q.TargetFile, q.Detail)
			} else {
				fmt.Fprintf(&b, "- **[%s] %s** — %s\n", sev, q.Title, q.Detail)
			}
			if q.NextStep != "" {
				fmt.Fprintf(&b, "  - Next step: %s\n", q.NextStep)
			}
		}
		b.WriteString("\n")
	}

	if len(evidence) > 0 {
		b.WriteString("## Grounded Evidence\n\n")
		for _, ev := range evidence {
			if ev.StepHref != "" {
				fmt.Fprintf(&b, "- **%s** (%s) — [%s](%s) · _%s_\n", ev.ID, ev.Kind, escapeMDCell(ev.Title), ev.StepHref, ev.Meta)
			} else {
				fmt.Fprintf(&b, "- **%s** (%s) — %s · _%s_\n", ev.ID, ev.Kind, ev.Title, ev.Meta)
			}
		}
		b.WriteString("\n")
	} else if len(runs) > 0 {
		b.WriteString("## Source Sessions\n\n")
		for _, r := range runs {
			fmt.Fprintf(&b, "- [%s](%s) (%s, %s)\n", r.Title, r.StepHref, r.Outcome, r.Duration)
		}
		b.WriteString("\n")
	}

	return strings.TrimSpace(b.String()) + "\n"
}

// CompileADRHandoff formats a compact continuation brief ready to paste into a
// coding agent or share with a teammate picking up the branch.
func CompileADRHandoff(repoKey string, rec *ADRRecord) string {
	if rec == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Handoff: %s\n", nonEmpty(rec.Title, "Architecture Decision Record"))
	if repoKey != "" {
		fmt.Fprintf(&b, "Repository: `%s` · Status: %s", repoKey, NormalizeADRStatus(rec.Status, ADRStatusProposed))
		if rec.Branch != "" {
			fmt.Fprintf(&b, " · Branch: `%s`", rec.Branch)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
	if rec.TLDR != "" {
		fmt.Fprintf(&b, "## TL;DR\n%s\n\n", rec.TLDR)
	}
	if rec.Decision != "" {
		fmt.Fprintf(&b, "## Decision Already Made\n%s\n\n", rec.Decision)
	}
	if len(rec.Invariants) > 0 {
		b.WriteString("## Invariants (Do Not Break)\n")
		for _, inv := range rec.Invariants {
			fmt.Fprintf(&b, "- %s\n", inv)
		}
		b.WriteString("\n")
	}
	var rejected []ADROption
	for _, o := range rec.Options {
		if !o.Chosen {
			rejected = append(rejected, o)
		}
	}
	if len(rejected) > 0 {
		b.WriteString("## Rejected Alternatives (Do Not Retry Without New Context)\n")
		for _, o := range rejected {
			fmt.Fprintf(&b, "- **%s** — %s", o.Name, nonEmpty(o.WhyNot, o.Summary))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if len(rec.AffectedFiles) > 0 || len(rec.VerifyCommands) > 0 {
		b.WriteString("## Entry Points & Verification\n")
		for _, af := range rec.AffectedFiles {
			if af.Role != "" {
				fmt.Fprintf(&b, "- `%s` — %s\n", af.Path, af.Role)
			} else {
				fmt.Fprintf(&b, "- `%s`\n", af.Path)
			}
		}
		for _, cmd := range rec.VerifyCommands {
			fmt.Fprintf(&b, "- Verify: `%s`\n", cmd)
		}
		b.WriteString("\n")
	}
	if len(rec.OpenQuestions) > 0 {
		b.WriteString("## Open Questions & Next Steps\n")
		for _, q := range rec.OpenQuestions {
			fmt.Fprintf(&b, "- [%s] %s", strings.ToUpper(nonEmpty(q.Severity, "medium")), q.Title)
			if q.TargetFile != "" {
				fmt.Fprintf(&b, " (`%s`)", q.TargetFile)
			}
			fmt.Fprintf(&b, ": %s", q.Detail)
			if q.NextStep != "" {
				fmt.Fprintf(&b, " -> %s", q.NextStep)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()) + "\n"
}

func escapeMDCell(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	s = strings.ReplaceAll(s, "|", "\\|")
	return s
}

func lowerLead(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 2 {
		return s
	}
	if s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'a' && s[1] <= 'z' {
		return strings.ToLower(s[:1]) + s[1:]
	}
	return s
}

// CompilePageMarkdown renders a legacy Lore documentation page as Markdown.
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
		b.WriteString("## Architecture Diagram\n\n")
		if strings.TrimSpace(page.Diagram.Caption) != "" {
			fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(page.Diagram.Caption))
		}
		fence := reviewkit.MarkdownCodeFence(mermaid)
		fmt.Fprintf(&b, "%smermaid\n%s\n%s\n\n", fence, mermaid, fence)
	}
	if len(page.Decisions) > 0 {
		b.WriteString("## Decisions\n\n")
		for _, dc := range page.Decisions {
			fmt.Fprintf(&b, "- **%s** — %s", dc.Decision, dc.Rationale)
			if dc.Alternative != "" {
				fmt.Fprintf(&b, " _(Alternative: %s)_", dc.Alternative)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if len(page.Gaps) > 0 {
		b.WriteString("## Open Questions & Next Steps\n\n")
		for _, gp := range page.Gaps {
			sev := strings.ToUpper(nonEmpty(gp.Severity, "medium"))
			fmt.Fprintf(&b, "- **[%s] %s** — %s\n", sev, gp.Title, gp.Detail)
			if gp.NextStep != "" {
				fmt.Fprintf(&b, "  - Next step: %s\n", gp.NextStep)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// CompileAgentHandoff formats a legacy StoredPagePayload as a continuation brief.
func CompileAgentHandoff(repoKey, title, summary string, payload StoredPagePayload) string {
	sl := StructuredLoreSync{
		RepoKey: repoKey,
		Summary: summary,
		Diagram: payload.Diagram,
		Pages: []LorePageDraft{
			{
				Title:      title,
				Summary:    summary,
				Overview:   payload.Overview,
				Diagram:    payload.Diagram,
				Fixes:      payload.Fixes,
				Decisions:  payload.Decisions,
				Onboarding: payload.Onboarding,
				Gaps:       payload.Gaps,
				Sections:   payload.Sections,
			},
		},
	}
	return CompileADRHandoff(repoKey, ExtractEffectiveADR(sl, title, repoKey, "", "", ""))
}

// CompileSyncMarkdown renders an ADR (or legacy Lore sync) into Markdown.
func CompileSyncMarkdown(snap marketplace.SessionSnapshotV1, sync StructuredLoreSync) string {
	if sync.ADR != nil {
		return CompileADRMarkdown(nonEmpty(sync.RepoKey, tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace)), sync.ADR, sync.Evidence, sync.Runs)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# ADR — %s\n\n", nonEmpty(snap.Title, snap.SessionID))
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
			fmt.Fprintf(&b, "## %s\n\n%s\n", p.Title, p.Summary)
		}
	}
	return strings.TrimSpace(b.String()) + "\n"
}
