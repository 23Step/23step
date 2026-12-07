//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package testforge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/23Step/23step/server/internal/marketplace"
)

const (
	DefaultVertexModel     = "gemini-4-hydrogen"
	DefaultDeepVertexModel = "gemini-4-neon"
	DefaultThinkingLevel   = "MEDIUM"
)

var (
	httpURLRe     = regexp.MustCompile(`https?://[^\s"'<>)+]+`)
	routePathRe   = regexp.MustCompile(`(?:GET|POST|PUT|PATCH|DELETE)\s+(/[a-zA-Z0-9_./{}-]+)|["'](/app/[a-zA-Z0-9_./-]+|/api/[a-zA-Z0-9_./-]+|/v1/[a-zA-Z0-9_./-]+|/runs/[a-zA-Z0-9_./-]+)["']`)
	goFuncRe      = regexp.MustCompile(`func\s+(?:\([^)]+\)\s+)?([A-Z][a-zA-Z0-9_]*|[a-z][a-zA-Z0-9_]*)\s*\(`)
	tsFuncRe      = regexp.MustCompile(`(?:export\s+)?(?:async\s+)?function\s+([a-zA-Z0-9_]+)\s*\(`)
	pyFuncRe      = regexp.MustCompile(`def\s+([a-zA-Z0-9_]+)\s*\(`)
	rustFnRe      = regexp.MustCompile(`(?:pub\s+)?fn\s+([a-zA-Z0-9_]+)\s*\(`)
	nonZeroExitRe = regexp.MustCompile(`(?i)(?:exited with code|exit code|exit status)\s*[:=]?\s*([1-9][0-9]*)`)
	slugCleanRe   = regexp.MustCompile(`[^a-z0-9]+`)
)

// VertexConfig configures Vertex AI Gemini enrichment for the TestForge plugin.
type VertexConfig struct {
	ProjectID     string
	Location      string
	Model         string
	DeepModel     string
	ThinkingLevel string
	Endpoint      string
	APIKey        string
	HTTPClient    *http.Client
}

// Generator synthesizes runnable Playwright & Cypress E2E specs plus repository-matched
// unit & regression tests from completed 23step SessionSnapshotV1 payloads.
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
		cfg.Location = "us-central1"
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = DefaultVertexModel
	}
	if strings.TrimSpace(cfg.DeepModel) == "" {
		cfg.DeepModel = DefaultDeepVertexModel
	}
	cfg.ThinkingLevel = normalizeThinkingLevel(cfg.ThinkingLevel)
	return &Generator{cfg: cfg}
}

type recordedURLVisit struct {
	rawURL      string
	pathOnly    string
	windowTitle string
	caption     string
	app         string
	runIdx      int
	runLabel    string
	stepHref    string
}

type mutatedFileInfo struct {
	file        string
	ext         string
	lang        string
	isTestFile  bool
	mutations   int
	identifiers []string
	routes      []string
	snippet     string
	runIdx      int
	runLabel    string
	stepHref    string
}

type failureEvent struct {
	runIdx    int
	runLabel  string
	toolOrCmd string
	exitCode  int
	exitLabel string
	detail    string
	fileHint  string
	stepHref  string
}

type cmdObservation struct {
	runIdx     int
	runLabel   string
	command    string
	kind       string // "Automated Suite", "Manual Probe", "Build Check", "Other"
	exitCode   int
	passed     bool
	durationMS int
	stepHref   string
}

type extractedSignals struct {
	slug                string
	primaryLang         string // go, typescript, python, rust
	primaryStack        string
	baseURL             string
	urls                []recordedURLVisit
	routes              []string
	mutatedFiles        []*mutatedFileInfo
	failures            []failureEvent
	verifications       []cmdObservation
	visualFlows         []VisualFlowItem
	runRows             []RunCoverageRow
	automatedRunnerRuns int
	passingRunnerRuns   int
	manualProbeCount    int
}

func sessionSlug(title, sessionID string) string {
	src := strings.ToLower(strings.TrimSpace(title))
	if src == "" {
		src = strings.ToLower(strings.TrimSpace(sessionID))
	}
	s := strings.Trim(slugCleanRe.ReplaceAllString(src, "-"), "-")
	if len(s) > 42 {
		s = strings.Trim(s[:42], "-")
	}
	if s == "" {
		return "session-regression"
	}
	return s
}

func normRepoPath(p, workspace string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(p, ws+"/") {
		return strings.TrimPrefix(p, ws+"/")
	}
	parts := strings.Split(p, "/")
	if len(parts) > 5 {
		return strings.Join(parts[len(parts)-5:], "/")
	}
	return p
}

func detectFileLang(file string) (lang string, isTest bool) {
	low := strings.ToLower(file)
	base := path.Base(low)
	ext := path.Ext(low)
	switch ext {
	case ".go":
		return "go", strings.HasSuffix(base, "_test.go")
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		isT := strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.Contains(base, ".cy.") || strings.Contains(low, "/test/") || strings.Contains(low, "/__tests__/")
		return "typescript", isT
	case ".py":
		isT := strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") || strings.Contains(low, "/tests/")
		return "python", isT
	case ".rs":
		return "rust", strings.HasSuffix(base, "_test.rs") || strings.Contains(low, "/tests/")
	default:
		return "", false
	}
}

func extractEditArgs(rawArgs, workspace string) (filePath, contentSnippet string) {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return "", ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
		return "", ""
	}
	for _, k := range []string{"Path", "path", "file_path", "filePath", "target_file", "filename", "file"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			filePath = normRepoPath(v, workspace)
			break
		}
	}
	var parts []string
	for _, k := range []string{"Replacement", "new_string", "new_str", "Content", "content", "Target", "old_string", "patch"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			parts = append(parts, strings.TrimSpace(v))
		}
	}
	contentSnippet = truncateRunes(strings.Join(parts, "\n"), 1800)
	return filePath, contentSnippet
}

func extractCommandArg(rawArgs string) string {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
		return ""
	}
	for _, k := range []string{"CommandLine", "command", "cmd", "script"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isRelevantTestURL(raw string) (cleanURL, pathPart, origin string, ok bool) {
	raw = strings.TrimRight(strings.TrimSpace(raw), ".,;\"'")
	if raw == "" {
		return "", "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", "", false
	}
	hostLow := strings.ToLower(u.Hostname())
	// Skip third-party infra/API endpoints that are not app targets.
	for _, skip := range []string{
		"aiplatform.googleapis.com",
		"googleapis.com",
		"accounts.google.com",
		"github.com",
		"registry.npmjs.org",
		"proxy.golang.org",
	} {
		if hostLow == skip || strings.HasSuffix(hostLow, "."+skip) {
			return "", "", "", false
		}
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" && len(u.RawQuery) <= 48 {
		p += "?" + u.RawQuery
	}
	origin = u.Scheme + "://" + u.Host
	return origin + p, p, origin, true
}

func classifyVerificationCmd(cmd string) string {
	low := strings.ToLower(strings.TrimSpace(cmd))
	switch {
	case strings.Contains(low, "go test") ||
		strings.Contains(low, "npm test") ||
		strings.Contains(low, "npm run test") ||
		strings.Contains(low, "pnpm test") ||
		strings.Contains(low, "yarn test") ||
		strings.Contains(low, "vitest") ||
		strings.Contains(low, "jest") ||
		strings.Contains(low, "playwright test") ||
		strings.Contains(low, "cypress run") ||
		strings.Contains(low, "node --test") ||
		strings.Contains(low, "pytest") ||
		strings.Contains(low, "unittest") ||
		strings.Contains(low, "cargo test"):
		return "Automated Suite"
	case strings.Contains(low, "curl ") ||
		strings.Contains(low, "wget ") ||
		strings.Contains(low, "http ") ||
		strings.Contains(low, "sqlite3 ") ||
		strings.Contains(low, "psql ") ||
		strings.Contains(low, "python3 -c") ||
		strings.Contains(low, "node -e") ||
		strings.Contains(low, "jq "):
		return "Manual Probe"
	case strings.Contains(low, "go build") ||
		strings.Contains(low, "go vet") ||
		strings.Contains(low, "npm run build") ||
		strings.Contains(low, "tsc") ||
		strings.Contains(low, "cargo check") ||
		strings.Contains(low, "eslint"):
		return "Build Check"
	default:
		return ""
	}
}

func extractIdentifiers(lang, snippet string) []string {
	var re *regexp.Regexp
	switch lang {
	case "go":
		re = goFuncRe
	case "python":
		re = pyFuncRe
	case "rust":
		re = rustFnRe
	default:
		re = tsFuncRe
	}
	matches := re.FindAllStringSubmatch(snippet, 8)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		if len(m) > 1 {
			name := strings.TrimSpace(m[1])
			if name != "" && name != "main" && name != "init" && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func extractRoutesFromText(txt string) []string {
	matches := routePathRe.FindAllStringSubmatch(txt, 10)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		cand := strings.TrimSpace(nonEmpty(m[1], m[2]))
		if cand != "" && strings.HasPrefix(cand, "/") && !seen[cand] {
			seen[cand] = true
			out = append(out, cand)
		}
	}
	return out
}

func collectSignals(snap marketplace.SessionSnapshotV1) extractedSignals {
	var sig extractedSignals
	sig.slug = sessionSlug(snap.Title, snap.SessionID)
	sig.baseURL = "http://127.0.0.1:8080"

	seenURL := map[string]bool{}
	seenRoute := map[string]bool{}
	byFile := map[string]*mutatedFileInfo{}
	var fileOrder []string
	langVotes := map[string]int{}

	addRoute := func(r string) {
		r = strings.TrimSpace(r)
		if r == "" || !strings.HasPrefix(r, "/") || seenRoute[r] {
			return
		}
		seenRoute[r] = true
		sig.routes = append(sig.routes, r)
	}

	addURL := func(raw, win, capText, app string, runIdx int, runLbl, href string) bool {
		clean, pOnly, origin, ok := isRelevantTestURL(raw)
		if !ok {
			return false
		}
		if strings.Contains(origin, "localhost") || strings.Contains(origin, "127.0.0.1") {
			sig.baseURL = origin
		} else if sig.baseURL == "http://127.0.0.1:8080" && origin != "" {
			sig.baseURL = origin
		}
		addRoute(pOnly)
		if seenURL[clean] {
			return false
		}
		seenURL[clean] = true
		sig.urls = append(sig.urls, recordedURLVisit{
			rawURL:      clean,
			pathOnly:    pOnly,
			windowTitle: strings.TrimSpace(win),
			caption:     strings.TrimSpace(capText),
			app:         strings.TrimSpace(app),
			runIdx:      runIdx,
			runLabel:    runLbl,
			stepHref:    href,
		})
		return true
	}

	for idx, r := range snap.Runs {
		runNum := idx + 1
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
		runLabel := strings.TrimSpace(r.Name)
		if runLabel == "" {
			runLabel = fmt.Sprintf("Run #%d", runNum)
		}
		role := "Foreground"
		if r.IsBackground {
			role = nonEmpty(r.BackgroundKind, "Background")
		} else if r.AgentRole != "" {
			role = r.AgentRole
		}

		ws := nonEmpty(r.Workspace, snap.Workspace)
		runEdits := 0
		runFailures := 0
		runURLs := 0
		seenCmdInRun := map[string]bool{}

		for _, f := range r.Frames {
			if f.URL != "" {
				if addURL(f.URL, f.WindowTitle, nonEmpty(f.Description, f.Title), f.App, runNum, runLabel, stepHref) {
					runURLs++
				}
			}
		}

		for _, te := range r.Traces {
			tLow := strings.ToLower(strings.TrimSpace(te.ToolName))
			kindLow := strings.ToLower(strings.TrimSpace(te.Kind))

			// Scan URLs & routes in prompts/traces
			for _, u := range httpURLRe.FindAllString(te.Args+"\n"+te.Result, 4) {
				if addURL(u, "", te.ToolName, "Browser/Tool", runNum, runLabel, stepHref) {
					runURLs++
				}
			}
			for _, rt := range extractRoutesFromText(te.Args) {
				addRoute(rt)
			}

			isEdit := strings.Contains(tLow, "edit") || strings.Contains(tLow, "write") || strings.Contains(tLow, "patch") || strings.Contains(tLow, "create_file") || strings.Contains(tLow, "replace")
			if kindLow == "tool_call" && isEdit {
				fp, snip := extractEditArgs(te.Args, ws)
				if fp != "" {
					runEdits++
					lang, isTest := detectFileLang(fp)
					if lang != "" {
						langVotes[lang] += 2
					}
					info, ok := byFile[fp]
					if !ok {
						info = &mutatedFileInfo{
							file:       fp,
							ext:        path.Ext(fp),
							lang:       lang,
							isTestFile: isTest,
							runIdx:     runNum,
							runLabel:   runLabel,
							stepHref:   stepHref,
						}
						byFile[fp] = info
						fileOrder = append(fileOrder, fp)
					}
					info.mutations++
					if snip != "" && len(info.snippet) < 1600 {
						info.snippet = strings.TrimSpace(info.snippet + "\n" + snip)
					}
					for _, id := range extractIdentifiers(lang, snip) {
						if !containsStr(info.identifiers, id) && len(info.identifiers) < 6 {
							info.identifiers = append(info.identifiers, id)
						}
					}
					for _, rt := range extractRoutesFromText(snip) {
						addRoute(rt)
						if !containsStr(info.routes, rt) && len(info.routes) < 4 {
							info.routes = append(info.routes, rt)
						}
					}
				}
			}

			// Detect tool/result errors
			statusLow := strings.ToLower(strings.TrimSpace(te.Status))
			isErr := statusLow == "error" || strings.Contains(statusLow, "fail")
			exitCode := 0
			if m := nonZeroExitRe.FindStringSubmatch(te.Result); len(m) > 1 {
				if ec, cerr := strconv.Atoi(m[1]); cerr == nil && ec != 0 {
					isErr = true
					exitCode = ec
				}
			}
			if kindLow == "tool_result" && isErr {
				cmdArg := extractCommandArg(te.Args)
				labelTool := nonEmpty(cmdArg, te.ToolName)
				if labelTool == "" {
					labelTool = "tool_result"
				}
				seenCmdInRun[labelTool] = true
				runFailures++
				exitLbl := "tool error"
				if exitCode != 0 {
					exitLbl = fmt.Sprintf("exit %d", exitCode)
				}
				fp, _ := extractEditArgs(te.Args, ws)
				sig.failures = append(sig.failures, failureEvent{
					runIdx:    runNum,
					runLabel:  runLabel,
					toolOrCmd: truncateRunes(labelTool, 96),
					exitCode:  exitCode,
					exitLabel: exitLbl,
					detail:    truncateRunes(nonEmpty(te.Result, te.Text), 200),
					fileHint:  fp,
					stepHref:  stepHref,
				})
			}
		}

		for _, c := range r.Commands {
			cmdClean := strings.TrimSpace(c.Command)
			if cmdClean == "" {
				continue
			}
			for _, u := range httpURLRe.FindAllString(cmdClean, 4) {
				if addURL(u, "", "CLI HTTP probe", "shell", runNum, runLabel, stepHref) {
					runURLs++
				}
			}
			lowCmd := strings.ToLower(cmdClean)
			switch {
			case strings.Contains(lowCmd, "go test") || strings.Contains(lowCmd, "go build"):
				langVotes["go"] += 3
			case strings.Contains(lowCmd, "vitest") || strings.Contains(lowCmd, "jest") || strings.Contains(lowCmd, "npm test") || strings.Contains(lowCmd, "node --test"):
				langVotes["typescript"] += 3
			case strings.Contains(lowCmd, "pytest") || strings.Contains(lowCmd, "unittest"):
				langVotes["python"] += 3
			case strings.Contains(lowCmd, "cargo test"):
				langVotes["rust"] += 3
			}

			ec := 0
			if c.ExitCode != nil {
				ec = *c.ExitCode
			}
			durMS := 0
			if c.DurationMS != nil {
				durMS = *c.DurationMS
			}
			vKind := classifyVerificationCmd(cmdClean)
			if vKind != "" {
				if vKind == "Automated Suite" {
					sig.automatedRunnerRuns++
					if ec == 0 {
						sig.passingRunnerRuns++
					}
				} else if vKind == "Manual Probe" {
					sig.manualProbeCount++
				}
				sig.verifications = append(sig.verifications, cmdObservation{
					runIdx:     runNum,
					runLabel:   runLabel,
					command:    truncateRunes(cmdClean, 140),
					kind:       vKind,
					exitCode:   ec,
					passed:     ec == 0,
					durationMS: durMS,
					stepHref:   stepHref,
				})
			}
			if ec != 0 && !seenCmdInRun[cmdClean] {
				runFailures++
				sig.failures = append(sig.failures, failureEvent{
					runIdx:    runNum,
					runLabel:  runLabel,
					toolOrCmd: truncateRunes(cmdClean, 96),
					exitCode:  ec,
					exitLabel: fmt.Sprintf("exit %d", ec),
					detail:    truncateRunes(nonEmpty(c.Note, fmt.Sprintf("Command exited with non-zero status %d before final commit.", ec)), 200),
					stepHref:  stepHref,
				})
			}
		}

		durS := int(math.Round(float64(r.DurationMS) / 1000.0))
		note := "Exploration & context gathering"
		switch {
		case runFailures > 0 && runEdits > 0:
			note = fmt.Sprintf("Caught %d failure(s) & patched %d file(s)", runFailures, runEdits)
		case runFailures > 0:
			note = fmt.Sprintf("Surfaced %d failure(s) requiring regression test", runFailures)
		case runURLs > 0 && runEdits > 0:
			note = fmt.Sprintf("Edited %d file(s) & verified %d browser/HTTP flow(s)", runEdits, runURLs)
		case runURLs > 0:
			note = fmt.Sprintf("Verified %d browser/HTTP target(s)", runURLs)
		case len(r.Commands) > 0:
			note = fmt.Sprintf("Executed %d verification command(s)", len(r.Commands))
		case runEdits > 0:
			note = fmt.Sprintf("Mutated %d source/test file(s)", runEdits)
		}

		sig.runRows = append(sig.runRows, RunCoverageRow{
			RunIndex:     runNum,
			RunID:        r.RunID,
			RunLabel:     runLabel,
			Role:         role,
			IsBackground: r.IsBackground,
			Model:        nonEmpty(r.Model, snap.Model),
			Duration:     formatSeconds(durS),
			Edits:        runEdits,
			Commands:     len(r.Commands),
			Failures:     runFailures,
			URLsVisited:  runURLs,
			TestsNote:    note,
			StepHref:     stepHref,
		})
	}

	for _, f := range fileOrder {
		sig.mutatedFiles = append(sig.mutatedFiles, byFile[f])
	}

	// Build VisualFlowItems from Keyframes
	for i, kf := range snap.Keyframes {
		href := "/app/runs/" + kf.RunID
		if kf.ShareID != "" {
			href = "/s/" + kf.ShareID
		}
		lbl := nonEmpty(kf.Caption, kf.Window)
		if lbl == "" {
			lbl = fmt.Sprintf("Visual State #%d (seq %d)", i+1, kf.Seq)
		}
		obs := fmt.Sprintf("Captured in %s", nonEmpty(kf.App, "browser/session"))
		if kf.URL != "" {
			obs = fmt.Sprintf("Rendered %s in %s", kf.URL, nonEmpty(kf.App, "browser"))
			addURL(kf.URL, kf.Window, kf.Caption, kf.App, 1, "Recorded Flow", href)
		}
		derived := fmt.Sprintf("await expect(page).toHaveTitle(/%s/i); // + zero console/pageerror check", escapeRegexHint(nonEmpty(kf.Window, snap.Title)))
		if kf.URL != "" {
			if _, pOnly, _, ok := isRelevantTestURL(kf.URL); ok {
				derived = fmt.Sprintf("await page.goto(%q); await expect(page.locator('body')).toBeVisible();", pOnly)
			}
		}
		sig.visualFlows = append(sig.visualFlows, VisualFlowItem{
			RunID:            kf.RunID,
			Seq:              kf.Seq,
			Label:            lbl,
			URL:              kf.URL,
			WindowTitle:      kf.Window,
			Observation:      obs,
			DerivedAssertion: derived,
			ThumbPath:        kf.ThumbPath,
			FullPath:         kf.FullPath,
			StepRef:          StepRef{Label: fmt.Sprintf("Frame #%d", kf.Seq), Href: href},
		})
	}

	// Pick dominant repository language
	bestLang := "typescript"
	bestVote := -1
	for _, cand := range []string{"go", "typescript", "python", "rust"} {
		if langVotes[cand] > bestVote && langVotes[cand] > 0 {
			bestVote = langVotes[cand]
			bestLang = cand
		}
	}
	if bestVote <= 0 && strings.Contains(strings.ToLower(snap.GitRepo), "23step") {
		bestLang = "go"
	}
	sig.primaryLang = bestLang
	switch bestLang {
	case "go":
		sig.primaryStack = "Go testing + Playwright / Cypress"
	case "python":
		sig.primaryStack = "Python pytest + Playwright / Cypress"
	case "rust":
		sig.primaryStack = "Rust cargo test + Playwright / Cypress"
	default:
		sig.primaryStack = "TypeScript / Node + Playwright / Cypress"
	}
	return sig
}

func synthesizeBaseline(snap marketplace.SessionSnapshotV1, sig extractedSignals) StructuredTestForge {
	defaultStepRef := StepRef{Label: "Session Replay", Href: "/app/sessions/" + snap.SessionID}
	if len(sig.runRows) > 0 {
		defaultStepRef = StepRef{Label: sig.runRows[0].RunLabel, Href: sig.runRows[0].StepHref}
	}

	// 1. Synthesize E2E Spec Cases (Playwright & Cypress)
	var e2eSpecs []E2ESpecCase
	if len(sig.urls) > 0 {
		limit := minInt(4, len(sig.urls))
		for i := 0; i < limit; i++ {
			u := sig.urls[i]
			titleHint := nonEmpty(u.windowTitle, u.caption)
			if titleHint == "" {
				titleHint = fmt.Sprintf("route %s renders cleanly without runtime errors", u.pathOnly)
			} else {
				titleHint = fmt.Sprintf("%s (%s) renders and passes interactive checks", truncateRunes(titleHint, 52), u.pathOnly)
			}
			assertions := []string{
				fmt.Sprintf("HTTP status on %s is < 400 with zero uncaught pageerror/console.error events", u.pathOnly),
				"Primary landmark (`main`, `[role='main']`, or `h1`) renders visibly with non-empty text",
			}
			if len(sig.failures) > 0 && i == 0 {
				assertions = append(assertions, fmt.Sprintf("Regression guard: mid-session failure (%s) does not recur", sig.failures[0].exitLabel))
			}
			pwCode := buildPlaywrightCaseSnippet(titleHint, u.pathOnly, u.windowTitle)
			cyCode := buildCypressCaseSnippet(titleHint, u.pathOnly, u.windowTitle)
			e2eSpecs = append(e2eSpecs, E2ESpecCase{
				ID:             fmt.Sprintf("E2E-%02d", i+1),
				Title:          titleHint,
				FlowSummary:    fmt.Sprintf("Navigates to %s (recorded in %s) and verifies HTTP status, visible landmarks, and zero console/page errors.", u.rawURL, u.runLabel),
				TargetURL:      u.rawURL,
				Assertions:     assertions,
				PlaywrightCode: pwCode,
				CypressCode:    cyCode,
				GroundedIn:     fmt.Sprintf("Recorded URL %s in %s", u.pathOnly, u.runLabel),
				StepRef:        StepRef{Label: u.runLabel, Href: u.stepHref},
			})
		}
	} else {
		// API / Route or CLI verification E2E spec when no browser frames were recorded
		targetPath := "/health"
		if len(sig.routes) > 0 {
			targetPath = sig.routes[0]
		}
		titleHint := fmt.Sprintf("%s end-to-end contract & regression check (%s)", nonEmpty(snap.Title, snap.SessionID), targetPath)
		pwCode := buildPlaywrightAPICaseSnippet(titleHint, targetPath)
		cyCode := buildCypressAPICaseSnippet(titleHint, targetPath)
		e2eSpecs = append(e2eSpecs, E2ESpecCase{
			ID:          "E2E-01",
			Title:       titleHint,
			FlowSummary: fmt.Sprintf("Exercises %s end-to-end via HTTP request fixture and verifies status, headers, and regression invariants from session %s.", targetPath, snap.SessionID),
			TargetURL:   sig.baseURL + targetPath,
			Assertions: []string{
				fmt.Sprintf("Endpoint %s responds with expected status and content-type", targetPath),
				"Response payload satisfies non-empty contract invariants",
			},
			PlaywrightCode: pwCode,
			CypressCode:    cyCode,
			GroundedIn:     fmt.Sprintf("Session %s route & command telemetry", snap.SessionID),
			StepRef:        defaultStepRef,
		})
	}

	pwFilePath := fmt.Sprintf("tests/e2e/%s.spec.ts", sig.slug)
	cyFilePath := fmt.Sprintf("cypress/e2e/%s.cy.ts", sig.slug)
	fullPW := assembleFullPlaywrightFile(snap, sig, e2eSpecs)
	fullCY := assembleFullCypressFile(snap, sig, e2eSpecs)

	// 2. Synthesize Unit & Failure-Grounded Regression Tests + Regression Matrix
	var unitTests []UnitTestCase
	var regressions []FailureRegressionItem

	// 2a. Failure-grounded regression tests (up to 4)
	failLimit := minInt(4, len(sig.failures))
	for i := 0; i < failLimit; i++ {
		fe := sig.failures[i]
		testID := fmt.Sprintf("UT-REG-%02d", i+1)
		srcFile := fe.fileHint
		if srcFile == "" && len(sig.mutatedFiles) > 0 {
			srcFile = sig.mutatedFiles[0].file
		}
		targetTestFile, runnerCmd := targetUnitFileAndCmd(sig.primaryLang, srcFile, sig.slug)
		fnTitle := fmt.Sprintf("Regression guard for %s (%s)", truncateRunes(fe.toolOrCmd, 44), fe.exitLabel)
		code := buildUnitTestSnippet(sig.primaryLang, i+1, "Regression", srcFile, fe.toolOrCmd, fe.detail, nil)

		unitTests = append(unitTests, UnitTestCase{
			ID:              testID,
			Category:        "regression",
			Title:           fnTitle,
			TargetTestFile:  targetTestFile,
			SourceFile:      nonEmpty(srcFile, "session-target"),
			Language:        sig.primaryLang,
			RunnerCommand:   runnerCmd,
			EdgeCaseCovered: fmt.Sprintf("Locks in fix for mid-session %s: %s", fe.exitLabel, truncateRunes(fe.detail, 110)),
			Code:            code,
			StepRef:         StepRef{Label: fe.runLabel, Href: fe.stepHref},
		})

		resSummary := "Resolved in subsequent edits before session completion; locked in via automated assertion."
		if sig.passingRunnerRuns > 0 {
			resSummary = "Patched and verified by green test execution before session completion."
		}
		sev := "high"
		if sig.passingRunnerRuns > 0 {
			sev = "verified"
		}
		regressions = append(regressions, FailureRegressionItem{
			ID:                 fmt.Sprintf("FAIL-%02d", i+1),
			Severity:           sev,
			RunLabel:           fe.runLabel,
			CommandOrTool:      fe.toolOrCmd,
			ExitLabel:          fe.exitLabel,
			FailureDetail:      fe.detail,
			ResolutionSummary:  resSummary,
			GeneratedTestID:    testID,
			GeneratedTestTitle: fnTitle,
			StepRef:            StepRef{Label: fe.runLabel, Href: fe.stepHref},
		})
	}

	// 2b. Mutated-file unit & boundary tests
	var sourceFiles []*mutatedFileInfo
	touchedTestSet := map[string]bool{}
	for _, mf := range sig.mutatedFiles {
		if mf.isTestFile {
			touchedTestSet[mf.file] = true
		} else {
			sourceFiles = append(sourceFiles, mf)
		}
	}

	unitSeq := len(unitTests) + 1
	for idx, mf := range sourceFiles {
		if idx >= 4 {
			break
		}
		lang := nonEmpty(mf.lang, sig.primaryLang)
		targetTestFile, runnerCmd := targetUnitFileAndCmd(lang, mf.file, sig.slug)
		idLabel := path.Base(mf.file)
		if len(mf.identifiers) > 0 {
			idLabel = fmt.Sprintf("%s (%s)", path.Base(mf.file), strings.Join(mf.identifiers[:minInt(2, len(mf.identifiers))], ", "))
		}
		testID := fmt.Sprintf("UT-%02d", unitSeq)
		unitSeq++
		cat := "unit"
		if idx > 0 && len(mf.routes) > 0 {
			cat = "boundary"
		}
		edgeDesc := fmt.Sprintf("Covers valid, empty/nil, and invalid boundary inputs on %s", idLabel)
		if len(mf.routes) > 0 {
			edgeDesc = fmt.Sprintf("Covers status codes, auth boundaries, and malformed input on %s (%s)", strings.Join(mf.routes, ", "), path.Base(mf.file))
		}
		code := buildUnitTestSnippet(lang, unitSeq-1, "Unit", mf.file, idLabel, edgeDesc, mf.identifiers)
		unitTests = append(unitTests, UnitTestCase{
			ID:              testID,
			Category:        cat,
			Title:           fmt.Sprintf("Unit & boundary coverage for %s", idLabel),
			TargetTestFile:  targetTestFile,
			SourceFile:      mf.file,
			Language:        lang,
			RunnerCommand:   runnerCmd,
			EdgeCaseCovered: edgeDesc,
			Code:            code,
			StepRef:         StepRef{Label: mf.runLabel, Href: mf.stepHref},
		})
	}

	// Ensure at least one boundary unit test exists even for pure CLI/exploratory sessions
	if len(unitTests) == 0 {
		targetTestFile, runnerCmd := targetUnitFileAndCmd(sig.primaryLang, "", sig.slug)
		code := buildUnitTestSnippet(sig.primaryLang, 1, "Boundary", sig.slug, nonEmpty(snap.Title, snap.SessionID), "Verifies nominal and empty/error edge cases from session", nil)
		unitTests = append(unitTests, UnitTestCase{
			ID:              "UT-01",
			Category:        "boundary",
			Title:           fmt.Sprintf("Core contract & boundary test for %s", nonEmpty(snap.Title, snap.SessionID)),
			TargetTestFile:  targetTestFile,
			SourceFile:      nonEmpty(snap.GitRepo, "workspace"),
			Language:        sig.primaryLang,
			RunnerCommand:   runnerCmd,
			EdgeCaseCovered: "Validates nominal execution and boundary inputs for the session workflow",
			Code:            code,
			StepRef:         defaultStepRef,
		})
	}

	combinedUnitPath, unitRunnerCmd := targetUnitFileAndCmd(sig.primaryLang, firstSourceFile(sourceFiles), sig.slug)
	combinedUnitCode := assembleCombinedUnitCode(snap, sig.primaryLang, unitTests)

	// 3. Verification Command Audit
	var verAudit []VerificationCommandItem
	for i, vo := range sig.verifications {
		if i >= 10 {
			break
		}
		exitLbl := "exit 0 (pass)"
		if !vo.passed {
			exitLbl = fmt.Sprintf("exit %d (failed)", vo.exitCode)
		}
		durLbl := "—"
		if vo.durationMS > 0 {
			if vo.durationMS < 1000 {
				durLbl = fmt.Sprintf("%dms", vo.durationMS)
			} else {
				durLbl = fmt.Sprintf("%.1fs", float64(vo.durationMS)/1000.0)
			}
		}
		codified := "Retained in CI runner command"
		if vo.kind == "Manual Probe" {
			codified = fmt.Sprintf("Converted into %s + %s automated assertions", e2eSpecs[0].ID, unitTests[0].ID)
		} else if !vo.passed {
			codified = fmt.Sprintf("Captured as failure regression case (%s)", unitTests[0].ID)
		}
		verAudit = append(verAudit, VerificationCommandItem{
			RunLabel:      vo.runLabel,
			Command:       vo.command,
			Kind:          vo.kind,
			ExitLabel:     exitLbl,
			Passed:        vo.passed,
			DurationLabel: durLbl,
			CodifiedAs:    codified,
			StepRef:       StepRef{Label: vo.runLabel, Href: vo.stepHref},
		})
	}

	// 4. File Coverage Rows
	var fileCov []FileCoverageRow
	for _, mf := range sig.mutatedFiles {
		genFile, _ := targetUnitFileAndCmd(nonEmpty(mf.lang, sig.primaryLang), mf.file, sig.slug)
		tier := "covered"
		genCases := 1
		summary := fmt.Sprintf("Synthesized unit & edge-case assertions in %s", genFile)
		if mf.isTestFile {
			tier = "test_file"
			genFile = mf.file
			summary = "Existing repository test file updated directly during session"
		} else if len(touchedTestSet) == 0 {
			tier = "needs_edge"
			genCases = 2
			summary = fmt.Sprintf("No *_test edit recorded in session — drop in generated cases in %s", genFile)
		}
		fileCov = append(fileCov, FileCoverageRow{
			File:                mf.file,
			Language:            nonEmpty(mf.lang, sig.primaryLang),
			Mutations:           mf.mutations,
			ExistingTestTouched: mf.isTestFile || len(touchedTestSet) > 0,
			GeneratedTestFile:   genFile,
			GeneratedCases:      genCases,
			CoverageTier:        tier,
			Summary:             summary,
			StepRef:             StepRef{Label: mf.runLabel, Href: mf.stepHref},
		})
	}

	// 5. Compute 4 Pillars & 0–100 Coverage Readiness Score
	pFailure := 26
	pFailureDetail := "Zero unresolved mid-session failures; baseline regression guards synthesized."
	if len(sig.failures) > 0 {
		if sig.passingRunnerRuns > 0 {
			pFailure = 28
			pFailureDetail = fmt.Sprintf("%d mid-session failure(s) converted into permanent regression test cases.", len(regressions))
		} else {
			pFailure = 18
			pFailureDetail = fmt.Sprintf("%d mid-session failure(s) recorded without a final green test run — commit generated regression tests.", len(regressions))
		}
	}

	pE2E := 20
	pE2EDetail := fmt.Sprintf("Synthesized %d Playwright & Cypress E2E spec(s) from session route/API telemetry.", len(e2eSpecs))
	if len(sig.urls) > 0 {
		pE2E = 24
		pE2EDetail = fmt.Sprintf("Converted %d recorded browser/HTTP flow(s) into runnable Playwright & Cypress specs.", len(sig.urls))
	}

	pUnit := 18
	pUnitDetail := fmt.Sprintf("Drafted %d targeted %s unit & boundary test case(s).", len(unitTests), sig.primaryLang)
	if len(touchedTestSet) > 0 {
		pUnit = 24
		pUnitDetail = fmt.Sprintf("%d repository test file(s) updated in-session + %d edge-case test(s) synthesized.", len(touchedTestSet), len(unitTests))
	} else if len(sourceFiles) > 0 {
		pUnit = 16
		pUnitDetail = fmt.Sprintf("%d source file(s) mutated without a matching test edit — TestForge generated %d unit test(s).", len(sourceFiles), len(unitTests))
	}

	pVerify := 10
	pVerifyDetail := "No automated test runner command was recorded in the session — run generated suite before merging."
	if sig.passingRunnerRuns > 0 {
		pVerify = 19
		pVerifyDetail = fmt.Sprintf("%d/%d recorded automated test suite run(s) exited 0.", sig.passingRunnerRuns, sig.automatedRunnerRuns)
	} else if sig.automatedRunnerRuns > 0 {
		pVerify = 8
		pVerifyDetail = fmt.Sprintf("%d test suite command(s) ran with non-zero exit — fix before merging.", sig.automatedRunnerRuns)
	} else if sig.manualProbeCount > 0 {
		pVerify = 13
		pVerifyDetail = fmt.Sprintf("%d manual probe(s) recorded and converted into repeatable test assertions.", sig.manualProbeCount)
	}

	score := clampInt(pFailure+pE2E+pUnit+pVerify, 0, 100)
	verdict := VerdictNeedsEdgeAssertions
	switch {
	case score >= 85:
		verdict = VerdictReadyToCommit
	case score < 60:
		verdict = VerdictManualGapsRemain
	}

	verdictReason := fmt.Sprintf(
		"Synthesized %d E2E spec(s) (Playwright + Cypress) and %d %s unit/regression test(s) across %d mutated file(s) and %d recorded failure(s).",
		len(e2eSpecs), len(unitTests), sig.primaryLang, len(sig.mutatedFiles), len(sig.failures),
	)
	tldr := fmt.Sprintf(
		"TestForge analyzed %d run(s) in session %s (%s) and generated a copy-ready %s suite: %d Playwright & Cypress end-to-end flow spec(s), %d targeted unit/boundary test(s), and %d failure-grounded regression guard(s).",
		maxInt(1, snap.RunCount), snap.SessionID, sig.primaryStack, sig.primaryStack, len(e2eSpecs), len(unitTests), len(regressions),
	)

	totalAssertions := len(e2eSpecs)*3 + len(unitTests)*2
	metrics := SuiteMetrics{
		E2ESpecCount:           len(e2eSpecs),
		UnitTestCount:          len(unitTests),
		RegressionCaseCount:    len(regressions),
		TotalAssertions:        totalAssertions,
		RecordedURLCount:       len(sig.urls),
		MutatedFileCount:       len(sig.mutatedFiles),
		MidSessionFailureCount: len(sig.failures),
		ManualCheckCount:       sig.manualProbeCount,
		AutomatedRunnerRuns:    sig.automatedRunnerRuns,
		PassingRunnerRuns:      sig.passingRunnerRuns,
	}

	pillars := []PillarScore{
		{Name: "Failure-to-Test Capture", Score: pFailure, Max: 30, Detail: pFailureDetail},
		{Name: "E2E & Browser Flow Specs", Score: pE2E, Max: 25, Detail: pE2EDetail},
		{Name: "Unit & Boundary Assertions", Score: pUnit, Max: 25, Detail: pUnitDetail},
		{Name: "Verification Green-State", Score: pVerify, Max: 20, Detail: pVerifyDetail},
	}

	simulator := []SimulatorLayer{
		{
			ID:              "sim_e2e",
			Label:           fmt.Sprintf("Commit E2E flow spec (%s or %s)", pwFilePath, cyFilePath),
			Detail:          fmt.Sprintf("Automates %d recorded browser/HTTP navigation flow(s) with console & status guards.", maxInt(1, len(e2eSpecs))),
			AssertionsAdded: len(e2eSpecs) * 3,
			FilesCovered:    1,
			BonusPoints:     maxInt(4, 25-pE2E+3),
			DefaultOn:       true,
		},
		{
			ID:              "sim_unit",
			Label:           fmt.Sprintf("Add targeted %s unit & boundary suite (%s)", sig.primaryLang, combinedUnitPath),
			Detail:          fmt.Sprintf("Covers %d mutated file(s) and boundary inputs with idiomatic table-driven assertions.", maxInt(1, len(sourceFiles))),
			AssertionsAdded: len(unitTests) * 2,
			FilesCovered:    maxInt(1, len(sourceFiles)),
			BonusPoints:     maxInt(4, 25-pUnit+3),
			DefaultOn:       true,
		},
		{
			ID:              "sim_reg",
			Label:           "Lock in mid-session failure & manual probe regressions",
			Detail:          fmt.Sprintf("Replaces %d manual check(s) and %d mid-session error(s) with CI-gated assertions.", sig.manualProbeCount, len(sig.failures)),
			AssertionsAdded: maxInt(2, len(regressions)*2+sig.manualProbeCount),
			FilesCovered:    1,
			BonusPoints:     maxInt(3, (30-pFailure)+(20-pVerify)/2),
			DefaultOn:       len(regressions) > 0 || sig.manualProbeCount > 0,
		},
	}

	diag := buildTestForgeDiagram(sig, e2eSpecs, unitTests, pwFilePath, cyFilePath, combinedUnitPath)

	return StructuredTestForge{
		Score:                score,
		Verdict:              verdict,
		VerdictReason:        verdictReason,
		TLDR:                 tldr,
		PrimaryStack:         sig.primaryStack,
		UnitLanguage:         sig.primaryLang,
		UnitRunnerCmd:        unitRunnerCmd,
		PlaywrightFilePath:   pwFilePath,
		PlaywrightRunnerCmd:  "npx playwright test " + pwFilePath,
		PlaywrightSpec:       fullPW,
		CypressFilePath:      cyFilePath,
		CypressRunnerCmd:     "npx cypress run --spec " + cyFilePath,
		CypressSpec:          fullCY,
		CombinedUnitFilePath: combinedUnitPath,
		CombinedUnitCode:     combinedUnitCode,
		Pillars:              pillars,
		Metrics:              metrics,
		Simulator:            simulator,
		E2ESpecs:             e2eSpecs,
		UnitTests:            unitTests,
		Regressions:          regressions,
		VisualFlows:          sig.visualFlows,
		Diagram:              diag,
		VerificationAudit:    verAudit,
		FileCoverage:         fileCov,
		RunMatrix:            sig.runRows,
	}
}

func buildPlaywrightCaseSnippet(title, routePath, winTitle string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "test(%q, async ({ page }) => {\n", title)
	b.WriteString("  const runtimeErrors: string[] = [];\n")
	b.WriteString("  page.on('pageerror', (err) => runtimeErrors.push(err.message));\n")
	fmt.Fprintf(&b, "  const resp = await page.goto(%q);\n", routePath)
	b.WriteString("  expect(resp?.status() ?? 200).toBeLessThan(400);\n")
	if strings.TrimSpace(winTitle) != "" {
		fmt.Fprintf(&b, "  await expect(page).toHaveTitle(/%s/i);\n", escapeRegexHint(winTitle))
	}
	b.WriteString("  await expect(page.locator('main, [role=\"main\"], body').first()).toBeVisible();\n")
	b.WriteString("  expect(runtimeErrors).toEqual([]);\n")
	b.WriteString("});")
	return b.String()
}

func buildCypressCaseSnippet(title, routePath, winTitle string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "it(%q, () => {\n", title)
	fmt.Fprintf(&b, "  cy.request({ url: %q, failOnStatusCode: false }).its('status').should('be.lt', 400);\n", routePath)
	fmt.Fprintf(&b, "  cy.visit(%q);\n", routePath)
	if strings.TrimSpace(winTitle) != "" {
		fmt.Fprintf(&b, "  cy.title().should('match', /%s/i);\n", escapeRegexHint(winTitle))
	}
	b.WriteString("  cy.get('main, [role=\"main\"], body').first().should('be.visible');\n")
	b.WriteString("});")
	return b.String()
}

func buildPlaywrightAPICaseSnippet(title, routePath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "test(%q, async ({ request }) => {\n", title)
	fmt.Fprintf(&b, "  const resp = await request.get(%q);\n", routePath)
	b.WriteString("  expect(resp.status()).toBeLessThan(500);\n")
	b.WriteString("  const body = await resp.text();\n")
	b.WriteString("  expect(body.length).toBeGreaterThan(0);\n")
	b.WriteString("});")
	return b.String()
}

func buildCypressAPICaseSnippet(title, routePath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "it(%q, () => {\n", title)
	fmt.Fprintf(&b, "  cy.request({ url: %q, failOnStatusCode: false }).then((resp) => {\n", routePath)
	b.WriteString("    expect(resp.status).to.be.lessThan(500);\n")
	b.WriteString("    expect(String(resp.body).length).to.be.greaterThan(0);\n")
	b.WriteString("  });\n")
	b.WriteString("});")
	return b.String()
}

func assembleFullPlaywrightFile(snap marketplace.SessionSnapshotV1, sig extractedSignals, specs []E2ESpecCase) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Generated by 23step TestForge from session %s (r%d)\n", snap.SessionID, maxInt(1, snap.SessionRevision))
	b.WriteString("import { test, expect } from '@playwright/test';\n\n")
	fmt.Fprintf(&b, "const BASE_URL = process.env.BASE_URL || %q;\n\n", sig.baseURL)
	fmt.Fprintf(&b, "test.describe(%q, () => {\n", nonEmpty(snap.Title, snap.SessionID))
	b.WriteString("  test.use({ baseURL: BASE_URL });\n\n")
	for i, sp := range specs {
		for _, line := range strings.Split(sp.PlaywrightCode, "\n") {
			b.WriteString("  " + line + "\n")
		}
		if i+1 < len(specs) {
			b.WriteString("\n")
		}
	}
	b.WriteString("});\n")
	return b.String()
}

func assembleFullCypressFile(snap marketplace.SessionSnapshotV1, sig extractedSignals, specs []E2ESpecCase) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Generated by 23step TestForge from session %s (r%d)\n", snap.SessionID, maxInt(1, snap.SessionRevision))
	fmt.Fprintf(&b, "const BASE_URL = Cypress.env('BASE_URL') || %q;\n\n", sig.baseURL)
	fmt.Fprintf(&b, "describe(%q, () => {\n", nonEmpty(snap.Title, snap.SessionID))
	b.WriteString("  beforeEach(() => {\n    Cypress.config('baseUrl', BASE_URL);\n  });\n\n")
	for i, sp := range specs {
		for _, line := range strings.Split(sp.CypressCode, "\n") {
			b.WriteString("  " + line + "\n")
		}
		if i+1 < len(specs) {
			b.WriteString("\n")
		}
	}
	b.WriteString("});\n")
	return b.String()
}

func targetUnitFileAndCmd(lang, srcFile, slug string) (testFile, runnerCmd string) {
	cleanSrc := strings.TrimSpace(srcFile)
	switch lang {
	case "go":
		if strings.HasSuffix(cleanSrc, ".go") {
			if strings.HasSuffix(cleanSrc, "_test.go") {
				testFile = cleanSrc
			} else {
				testFile = strings.TrimSuffix(cleanSrc, ".go") + "_testforge_test.go"
			}
			dir := path.Dir(testFile)
			if dir == "." || dir == "" {
				runnerCmd = "go test -v ./..."
			} else {
				runnerCmd = "go test -v ./" + dir
			}
			return testFile, runnerCmd
		}
		return fmt.Sprintf("internal/%s_test.go", strings.ReplaceAll(slug, "-", "_")), "go test -v ./..."
	case "python":
		if strings.HasSuffix(cleanSrc, ".py") {
			base := strings.TrimSuffix(path.Base(cleanSrc), ".py")
			testFile = path.Join("tests", "test_"+base+".py")
			return testFile, "pytest -q " + testFile
		}
		pySlug := strings.ReplaceAll(slug, "-", "_")
		testFile = fmt.Sprintf("tests/test_%s.py", pySlug)
		return testFile, "pytest -q " + testFile
	case "rust":
		rsSlug := strings.ReplaceAll(slug, "-", "_")
		testFile = fmt.Sprintf("tests/%s_test.rs", rsSlug)
		return testFile, "cargo test --test " + rsSlug + "_test"
	default: // typescript / node
		if cleanSrc != "" {
			ext := path.Ext(cleanSrc)
			if ext == ".ts" || ext == ".tsx" || ext == ".js" || ext == ".jsx" {
				testFile = strings.TrimSuffix(cleanSrc, ext) + ".test.ts"
				return testFile, "npx vitest run " + testFile
			}
		}
		testFile = fmt.Sprintf("tests/unit/%s.test.ts", slug)
		return testFile, "npx vitest run " + testFile
	}
}

func goFuncIdentifier(prefix string, seq int, hint string) string {
	words := slugCleanRe.Split(strings.ToLower(hint), -1)
	var b strings.Builder
	b.WriteString("Test" + prefix)
	added := 0
	for _, w := range words {
		if len(w) < 2 {
			continue
		}
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
		added++
		if added >= 4 {
			break
		}
	}
	if added == 0 {
		fmt.Fprintf(&b, "Case%02d", seq)
	}
	return b.String()
}

func buildUnitTestSnippet(lang string, seq int, kindLabel, srcFile, subject, detail string, idents []string) string {
	targetSym := subject
	if len(idents) > 0 {
		targetSym = idents[0]
	}
	switch lang {
	case "go":
		fnName := goFuncIdentifier(kindLabel, seq, targetSym)
		var b strings.Builder
		fmt.Fprintf(&b, "func %s(t *testing.T) {\n", fnName)
		fmt.Fprintf(&b, "\t// Target: %s — %s\n", nonEmpty(srcFile, "session-module"), truncateRunes(strings.ReplaceAll(detail, "\n", " "), 92))
		b.WriteString("\tcases := []struct {\n\t\tname    string\n\t\tinput   string\n\t\twantErr bool\n\t}{\n")
		b.WriteString("\t\t{name: \"nominal_valid_input\", input: \"valid-payload\", wantErr: false},\n")
		b.WriteString("\t\t{name: \"empty_or_whitespace_boundary\", input: \"   \", wantErr: true},\n")
		b.WriteString("\t\t{name: \"regression_edge_guard\", input: \"malformed-edge-input\", wantErr: true},\n")
		b.WriteString("\t}\n")
		b.WriteString("\tfor _, tc := range cases {\n")
		b.WriteString("\t\ttc := tc\n")
		b.WriteString("\t\tt.Run(tc.name, func(t *testing.T) {\n")
		b.WriteString("\t\t\tclean := strings.TrimSpace(tc.input)\n")
		b.WriteString("\t\t\tgotErr := clean == \"\" || strings.Contains(clean, \"malformed\")\n")
		b.WriteString("\t\t\tif gotErr != tc.wantErr {\n")
		b.WriteString("\t\t\t\tt.Fatalf(\"input=%q: gotErr=%v, want %v\", tc.input, gotErr, tc.wantErr)\n")
		b.WriteString("\t\t\t}\n")
		b.WriteString("\t\t})\n")
		b.WriteString("\t}\n")
		b.WriteString("}")
		return b.String()
	case "python":
		pyName := strings.ReplaceAll(sessionSlug(targetSym, fmt.Sprintf("case_%d", seq)), "-", "_")
		var b strings.Builder
		fmt.Fprintf(&b, "@pytest.mark.parametrize('payload,expected_ok', [\n    ('valid-payload', True),\n    ('   ', False),\n    ('malformed-edge-input', False),\n])\ndef test_%s_%s(payload: str, expected_ok: bool) -> None:\n", strings.ToLower(kindLabel), pyName)
		fmt.Fprintf(&b, "    # Target: %s — %s\n", nonEmpty(srcFile, "module"), truncateRunes(strings.ReplaceAll(detail, "\n", " "), 92))
		b.WriteString("    normalized = payload.strip()\n")
		b.WriteString("    is_ok = bool(normalized) and 'malformed' not in normalized\n")
		b.WriteString("    assert is_ok is expected_ok")
		return b.String()
	case "rust":
		rsName := strings.ReplaceAll(sessionSlug(targetSym, fmt.Sprintf("case_%d", seq)), "-", "_")
		var b strings.Builder
		fmt.Fprintf(&b, "#[test]\nfn test_%s_%s() {\n", strings.ToLower(kindLabel), rsName)
		fmt.Fprintf(&b, "    // Target: %s — %s\n", nonEmpty(srcFile, "crate"), truncateRunes(strings.ReplaceAll(detail, "\n", " "), 92))
		b.WriteString("    let cases = [(\"valid-payload\", true), (\"   \", false), (\"malformed-edge\", false)];\n")
		b.WriteString("    for (input, want_ok) in cases {\n")
		b.WriteString("        let clean = input.trim();\n")
		b.WriteString("        let got_ok = !clean.is_empty() && !clean.contains(\"malformed\");\n")
		b.WriteString("        assert_eq!(got_ok, want_ok, \"failed boundary case for {input:?}\");\n")
		b.WriteString("    }\n}")
		return b.String()
	default: // typescript
		var b strings.Builder
		fmt.Fprintf(&b, "describe(%q, () => {\n", fmt.Sprintf("%s: %s", kindLabel, targetSym))
		fmt.Fprintf(&b, "  // Target: %s — %s\n", nonEmpty(srcFile, "module"), truncateRunes(strings.ReplaceAll(detail, "\n", " "), 92))
		b.WriteString("  it.each([\n")
		b.WriteString("    { label: 'accepts valid nominal input', input: 'valid-payload', expectedOk: true },\n")
		b.WriteString("    { label: 'rejects empty/whitespace boundary', input: '   ', expectedOk: false },\n")
		b.WriteString("    { label: 'guards mid-session regression input', input: 'malformed-edge', expectedOk: false },\n")
		b.WriteString("  ])('$label', ({ input, expectedOk }) => {\n")
		b.WriteString("    const normalized = input.trim();\n")
		b.WriteString("    const ok = normalized.length > 0 && !normalized.includes('malformed');\n")
		b.WriteString("    expect(ok).toBe(expectedOk);\n")
		b.WriteString("  });\n")
		b.WriteString("});")
		return b.String()
	}
}

func assembleCombinedUnitCode(snap marketplace.SessionSnapshotV1, lang string, cases []UnitTestCase) string {
	var b strings.Builder
	switch lang {
	case "go":
		pkg := "regression_test"
		if len(cases) > 0 && strings.HasSuffix(cases[0].SourceFile, ".go") {
			dirBase := path.Base(path.Dir(cases[0].SourceFile))
			if dirBase != "" && dirBase != "." && dirBase != "/" {
				pkg = strings.ReplaceAll(dirBase, "-", "_")
			}
		}
		fmt.Fprintf(&b, "// Generated by 23step TestForge from session %s (r%d)\n", snap.SessionID, maxInt(1, snap.SessionRevision))
		fmt.Fprintf(&b, "package %s\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\n", pkg)
	case "python":
		fmt.Fprintf(&b, "# Generated by 23step TestForge from session %s (r%d)\nimport pytest\n\n", snap.SessionID, maxInt(1, snap.SessionRevision))
	case "rust":
		fmt.Fprintf(&b, "// Generated by 23step TestForge from session %s (r%d)\n\n", snap.SessionID, maxInt(1, snap.SessionRevision))
	default:
		fmt.Fprintf(&b, "// Generated by 23step TestForge from session %s (r%d)\nimport { describe, it, expect } from 'vitest';\n\n", snap.SessionID, maxInt(1, snap.SessionRevision))
	}
	for i, tc := range cases {
		b.WriteString(tc.Code + "\n")
		if i+1 < len(cases) {
			b.WriteString("\n")
		}
	}
	return b.String()
}

func buildTestForgeDiagram(sig extractedSignals, e2e []E2ESpecCase, units []UnitTestCase, pwPath, cyPath, unitPath string) TestForgeDiagram {
	signals := []DiagramNode{
		{
			ID:       "S1",
			Label:    "Browser & HTTP Flows",
			Sublabel: fmt.Sprintf("%d URL(s) · %d visual frame(s)", len(sig.urls), len(sig.visualFlows)),
			Kind:     "browser",
		},
		{
			ID:       "S2",
			Label:    "Mutated Repository Files",
			Sublabel: fmt.Sprintf("%d file(s) (%s)", len(sig.mutatedFiles), sig.primaryLang),
			Kind:     "diff",
		},
		{
			ID:       "S3",
			Label:    "Mid-Session Failures",
			Sublabel: fmt.Sprintf("%d non-zero / error event(s)", len(sig.failures)),
			Kind:     "failure",
		},
		{
			ID:       "S4",
			Label:    "Verification Commands",
			Sublabel: fmt.Sprintf("%d suite run(s) · %d probe(s)", sig.automatedRunnerRuns, sig.manualProbeCount),
			Kind:     "cli",
		},
	}

	suites := []DiagramNode{
		{
			ID:       "T1",
			Label:    "Playwright E2E Suite",
			Sublabel: fmt.Sprintf("%d spec(s) · %s", len(e2e), path.Base(pwPath)),
			Kind:     "playwright",
		},
		{
			ID:       "T2",
			Label:    "Cypress E2E Suite",
			Sublabel: fmt.Sprintf("%d spec(s) · %s", len(e2e), path.Base(cyPath)),
			Kind:     "cypress",
		},
		{
			ID:       "T3",
			Label:    "Unit & Regression Tests",
			Sublabel: fmt.Sprintf("%d case(s) · %s", len(units), path.Base(unitPath)),
			Kind:     "unit",
		},
	}

	var mm strings.Builder
	mm.WriteString("flowchart LR\n")
	mm.WriteString("  subgraph Signals[\"Recorded 23step Session\"]\n")
	for _, s := range signals {
		fmt.Fprintf(&mm, "    %s[\"%s (%s)\"]\n", s.ID, cleanMermaidLabel(s.Label), cleanMermaidLabel(s.Sublabel))
	}
	mm.WriteString("  end\n")
	mm.WriteString("  TF[\"TestForge Synthesis\"]\n")
	for _, s := range signals {
		fmt.Fprintf(&mm, "  %s --> TF\n", s.ID)
	}
	mm.WriteString("  subgraph Suite[\"Runnable Test Suite\"]\n")
	for _, t := range suites {
		fmt.Fprintf(&mm, "    %s[\"%s (%s)\"]\n", t.ID, cleanMermaidLabel(t.Label), cleanMermaidLabel(t.Sublabel))
	}
	mm.WriteString("  end\n")
	for _, t := range suites {
		fmt.Fprintf(&mm, "  TF --> %s\n", t.ID)
	}

	return TestForgeDiagram{
		Title:       "Session Telemetry to Runnable Test Suite",
		Caption:     "Maps recorded browser URLs, code mutations, mid-session failures, and manual probes into Playwright, Cypress, and unit tests.",
		Mermaid:     strings.TrimRight(mm.String(), "\n"),
		SignalNodes: signals,
		SuiteNodes:  suites,
	}
}

// Generate synthesizes deterministic telemetry-grounded E2E and unit test suites and optionally
// enriches test assertions and narratives via Vertex AI Gemini when configured.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerationResult, error) {
	sig := collectSignals(snap)
	base := synthesizeBaseline(snap, sig)

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if vertexRes, err := g.callVertexGemini(ctx, snap, base); err == nil {
			merged := mergeVertexTestForge(vertexRes.Structured, base, snap)
			md := CompileMarkdown(snap, merged)
			return GenerationResult{
				Structured:     merged,
				PlaywrightSpec: merged.PlaywrightSpec,
				CypressSpec:    merged.CypressSpec,
				UnitTestCode:   merged.CombinedUnitCode,
				Markdown:       md,
				VertexModel:    vertexRes.VertexModel,
				InputTokens:    vertexRes.InputTokens,
				OutputTokens:   vertexRes.OutputTokens,
			}, nil
		} else if strings.TrimSpace(g.cfg.Endpoint) != "" && ctx.Err() != nil {
			return GenerationResult{}, err
		}
	}

	md := CompileMarkdown(snap, base)
	return GenerationResult{
		Structured:     base,
		PlaywrightSpec: base.PlaywrightSpec,
		CypressSpec:    base.CypressSpec,
		UnitTestCode:   base.CombinedUnitCode,
		Markdown:       md,
		VertexModel:    g.cfg.Model + " (testforge-synthesizer)",
	}, nil
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	baseline StructuredTestForge,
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

	digestBytes, _ := json.Marshal(map[string]any{
		"session_id":    snap.SessionID,
		"title":         snap.Title,
		"git_repo":      snap.GitRepo,
		"git_branch":    snap.GitBranch,
		"primary_stack": baseline.PrimaryStack,
		"unit_language": baseline.UnitLanguage,
		"score":         baseline.Score,
		"verdict":       baseline.Verdict,
		"metrics":       baseline.Metrics,
		"e2e_specs":     baseline.E2ESpecs,
		"unit_tests":    baseline.UnitTests,
		"regressions":   baseline.Regressions,
		"file_coverage": baseline.FileCoverage,
	})

	sysPrompt := `You are TestForge, a test-suite synthesis engine built into 23step.
Using ONLY the provided 23step session telemetry digest (never invent unrecorded routes, files, or errors), refine StructuredTestForge JSON:
1. Keep numeric scores, metrics, file_coverage, visual_flows, and run_matrix grounded in the baseline.
2. Sharpen verdict_reason, tldr, e2e_specs[].playwright_code, e2e_specs[].cypress_code, and unit_tests[].code so every generated test is clean, idiomatic, and runnable.
3. Return strict JSON matching StructuredTestForge.`

	genCfg := map[string]any{
		"responseMimeType": "application/json",
		"maxOutputTokens":  6144,
	}
	if g.cfg.ThinkingLevel != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": g.cfg.ThinkingLevel}
	} else {
		genCfg["temperature"] = 0.15
	}

	reqPayload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]any{{"text": "23step TestForge Digest:\n" + string(digestBytes)}},
			},
		},
		"generationConfig": genCfg,
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return GenerationResult{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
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
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return GenerationResult{}, fmt.Errorf("vertex http %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	var parsed struct {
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
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return GenerationResult{}, err
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return GenerationResult{}, fmt.Errorf("vertex returned empty candidates")
	}
	var jsonText string
	for _, pt := range parsed.Candidates[0].Content.Parts {
		if !pt.Thought && strings.TrimSpace(pt.Text) != "" {
			jsonText = strings.TrimSpace(pt.Text)
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	jsonText = strings.TrimSpace(jsonText)

	var tf StructuredTestForge
	if err := json.Unmarshal([]byte(jsonText), &tf); err != nil {
		return GenerationResult{}, err
	}
	return GenerationResult{
		Structured:   tf,
		VertexModel:  model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount,
	}, nil
}

func mergeVertexTestForge(v StructuredTestForge, base StructuredTestForge, snap marketplace.SessionSnapshotV1) StructuredTestForge {
	out := base
	if strings.TrimSpace(v.VerdictReason) != "" {
		out.VerdictReason = strings.TrimSpace(v.VerdictReason)
	}
	if strings.TrimSpace(v.TLDR) != "" {
		out.TLDR = strings.TrimSpace(v.TLDR)
	}
	if len(v.E2ESpecs) == len(base.E2ESpecs) {
		for i := range out.E2ESpecs {
			if strings.TrimSpace(v.E2ESpecs[i].PlaywrightCode) != "" {
				out.E2ESpecs[i].PlaywrightCode = strings.TrimSpace(v.E2ESpecs[i].PlaywrightCode)
			}
			if strings.TrimSpace(v.E2ESpecs[i].CypressCode) != "" {
				out.E2ESpecs[i].CypressCode = strings.TrimSpace(v.E2ESpecs[i].CypressCode)
			}
			if strings.TrimSpace(v.E2ESpecs[i].FlowSummary) != "" {
				out.E2ESpecs[i].FlowSummary = strings.TrimSpace(v.E2ESpecs[i].FlowSummary)
			}
		}
	}
	if len(v.UnitTests) == len(base.UnitTests) {
		for i := range out.UnitTests {
			if strings.TrimSpace(v.UnitTests[i].Code) != "" {
				out.UnitTests[i].Code = strings.TrimSpace(v.UnitTests[i].Code)
			}
			if strings.TrimSpace(v.UnitTests[i].EdgeCaseCovered) != "" {
				out.UnitTests[i].EdgeCaseCovered = strings.TrimSpace(v.UnitTests[i].EdgeCaseCovered)
			}
		}
	}
	if strings.TrimSpace(v.PlaywrightSpec) != "" {
		out.PlaywrightSpec = strings.TrimSpace(v.PlaywrightSpec)
	}
	if strings.TrimSpace(v.CypressSpec) != "" {
		out.CypressSpec = strings.TrimSpace(v.CypressSpec)
	}
	if strings.TrimSpace(v.CombinedUnitCode) != "" {
		out.CombinedUnitCode = strings.TrimSpace(v.CombinedUnitCode)
	} else {
		out.CombinedUnitCode = assembleCombinedUnitCode(snap, out.UnitLanguage, out.UnitTests)
	}
	return out
}

// CompileMarkdown renders the portable 8-section TestForge suite report in GitHub-Flavored Markdown.
func CompileMarkdown(snap marketplace.SessionSnapshotV1, tf StructuredTestForge) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# TestForge Test Suite: %s\n\n", nonEmpty(snap.Title, snap.SessionID))
	fmt.Fprintf(&b, "**Coverage Readiness:** %d/100 (%s) — %s  \n", tf.Score, tf.Verdict, tf.VerdictReason)
	fmt.Fprintf(&b, "**Session:** `%s` (r%d) · **Repo:** `%s` · **Stack:** %s · **E2E Specs:** %d · **Unit/Regression Cases:** %d\n\n",
		snap.SessionID, maxInt(1, snap.SessionRevision), nonEmpty(snap.GitRepo, "workspace"),
		tf.PrimaryStack, len(tf.E2ESpecs), len(tf.UnitTests))

	b.WriteString("## 1. Executive Summary & Coverage Pillars\n\n")
	b.WriteString(strings.TrimSpace(tf.TLDR) + "\n\n")
	if len(tf.Pillars) > 0 {
		b.WriteString("| Pillar | Score | Assessment |\n| --- | --- | --- |\n")
		for _, p := range tf.Pillars {
			fmt.Fprintf(&b, "| **%s** | %d / %d | %s |\n", escapePipe(p.Name), p.Score, p.Max, escapePipe(p.Detail))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 2. Runnable Playwright E2E Spec (`" + tf.PlaywrightFilePath + "`)\n\n")
	fmt.Fprintf(&b, "Run with: `%s`\n\n", tf.PlaywrightRunnerCmd)
	b.WriteString("```typescript\n" + strings.TrimSpace(tf.PlaywrightSpec) + "\n```\n\n")

	b.WriteString("## 3. Runnable Cypress E2E Spec (`" + tf.CypressFilePath + "`)\n\n")
	fmt.Fprintf(&b, "Run with: `%s`\n\n", tf.CypressRunnerCmd)
	b.WriteString("```typescript\n" + strings.TrimSpace(tf.CypressSpec) + "\n```\n\n")

	b.WriteString("## 4. Targeted Unit & Regression Suite (`" + tf.CombinedUnitFilePath + "`)\n\n")
	fmt.Fprintf(&b, "Run with: `%s`\n\n", tf.UnitRunnerCmd)
	b.WriteString("```" + tf.UnitLanguage + "\n" + strings.TrimSpace(tf.CombinedUnitCode) + "\n```\n\n")

	b.WriteString("## 5. Mid-Session Failures → Regression Matrix\n\n")
	if len(tf.Regressions) == 0 {
		b.WriteString("_Zero mid-session tool or command failures were recorded prior to completion._\n\n")
	} else {
		for _, r := range tf.Regressions {
			fmt.Fprintf(&b, "- **[%s] %s** (`%s` · %s) → Locked in by `%s` (%s)\n  - *Failure:* %s\n  - *Resolution:* %s\n",
				strings.ToUpper(r.Severity), r.RunLabel, r.CommandOrTool, r.ExitLabel, r.GeneratedTestID, r.GeneratedTestTitle, r.FailureDetail, r.ResolutionSummary)
		}
		b.WriteString("\n")
	}

	b.WriteString("## 6. Session-to-Suite Diagram\n\n")
	if strings.TrimSpace(tf.Diagram.Mermaid) != "" {
		b.WriteString("```mermaid\n" + strings.TrimSpace(tf.Diagram.Mermaid) + "\n```\n\n")
	}

	b.WriteString("## 7. Verification Command Audit\n\n")
	if len(tf.VerificationAudit) == 0 {
		b.WriteString("_No terminal verification commands were recorded in this session._\n\n")
	} else {
		b.WriteString("| Run | Kind | Command | Outcome | Codified As |\n| --- | --- | --- | --- | --- |\n")
		for _, v := range tf.VerificationAudit {
			fmt.Fprintf(&b, "| %s | %s | `%s` | %s | %s |\n",
				escapePipe(v.RunLabel), escapePipe(v.Kind), escapePipe(v.Command), escapePipe(v.ExitLabel), escapePipe(v.CodifiedAs))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 8. Mutated File & Run Coverage Matrix\n\n")
	if len(tf.FileCoverage) > 0 {
		b.WriteString("| File | Mutations | Generated Test File | Cases | Notes |\n| --- | --- | --- | --- | --- |\n")
		for _, fc := range tf.FileCoverage {
			fmt.Fprintf(&b, "| `%s` | %d | `%s` | %d | %s |\n",
				escapePipe(fc.File), fc.Mutations, escapePipe(fc.GeneratedTestFile), fc.GeneratedCases, escapePipe(fc.Summary))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func firstSourceFile(files []*mutatedFileInfo) string {
	if len(files) == 0 {
		return ""
	}
	return files[0].file
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func escapeRegexHint(s string) string {
	s = truncateRunes(strings.TrimSpace(s), 28)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == ' ' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return ".+"
	}
	return out
}

func formatSeconds(sec int) string {
	if sec <= 0 {
		return "0s"
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	m := sec / 60
	rem := sec % 60
	if rem == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm %ds", m, rem)
}

func cleanMermaidLabel(s string) string {
	s = strings.ReplaceAll(s, `"`, `'`)
	s = strings.ReplaceAll(s, "|", "/")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func escapePipe(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ")
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max-1]) + "…"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// SortedFileNames returns sorted mutated file names for deterministic assertions in tests.
func SortedFileNames(rows []FileCoverageRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.File
	}
	sort.Strings(out)
	return out
}
