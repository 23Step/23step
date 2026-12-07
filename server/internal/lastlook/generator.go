package lastlook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"regexp"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/reviewkit"
)

const (
	DefaultVertexModel     = "gemini-4-hydrogen"
	DefaultDeepVertexModel = "gemini-4-neon"
	DefaultThinkingLevel   = "MEDIUM"
)

// VertexConfig configures LLM generation for the LastLook plugin (GCP Vertex AI on
// 23step Cloud, or BYOK Gemini / OpenAI / Anthropic / OpenAI-compatible endpoints
// for self-hosted OSS & Enterprise deployments).
type VertexConfig struct {
	Provider      string // "", "vertex", "gemini", "openai", "openai_compatible", "anthropic"
	ProjectID     string
	Location      string
	Model         string
	DeepModel     string
	ThinkingLevel string
	BaseURL       string // Optional BYOK base URL (e.g. Ollama, LiteLLM, Azure OpenAI proxy).
	Endpoint      string // Optional base URL override for tests (e.g. httptest.Server.URL).
	APIKey        string // Optional bearer/key override for BYOK or tests when ADC is not used.
	HTTPClient    *http.Client
}

// Generator synthesizes reviewer-grade 9-section LastLook documents strictly from
// 23step session snapshot data via Vertex AI Gemini (with deterministic enrichment
// and local fallback when Vertex credentials are absent).
type Generator struct {
	cfg VertexConfig
}

func normalizeVertexThinkingLevel(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "":
		return DefaultThinkingLevel
	case "NONE", "OFF", "DISABLED":
		return ""
	case "LOW", "MEDIUM", "HIGH", "XHIGH":
		return strings.ToUpper(strings.TrimSpace(raw))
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
	if strings.TrimSpace(cfg.DeepModel) == "" {
		cfg.DeepModel = DefaultDeepVertexModel
	}
	cfg.ThinkingLevel = normalizeVertexThinkingLevel(cfg.ThinkingLevel)
	return &Generator{cfg: cfg}
}

func (g *Generator) modelForDepth(depth string) string {
	if strings.EqualFold(strings.TrimSpace(depth), "deep") && strings.TrimSpace(g.cfg.DeepModel) != "" {
		return strings.TrimSpace(g.cfg.DeepModel)
	}
	return g.cfg.Model
}

var (
	lastlookConfessRe      = regexp.MustCompile(`(?i)\b(for now[,\s]+(?:let'?s|i'?ll|we can|we'?ll|just)|temporary (?:hack|workaround|fix|bypass|shim)|quick (?:hack|workaround|shortcut)|as a workaround|(?:relax|weaken|loosen|skip)\s+(?:the\s+)?(?:test|assertion|spec|check)|hardcod(?:e|ing|ed)\s+(?:it|this|for now))\b`)
	lastlookSkipTestRe     = regexp.MustCompile(`(\b(?:it|test|describe)\.skip\s*\(|\bt\.Skip(?:f|Now)?\s*\(|@pytest\.mark\.skip|pytest\.skip\s*\(|#\[ignore\b)`)
	lastlookAssertLineRe   = regexp.MustCompile(`(\bexpect\s*\(|\bassert(?:ions)?(?:\.[a-zA-Z_]+|\s*\(|_eq!)|\bt\.(?:Fatal|Fatalf|Error|Errorf)\s*\(|\brequire\.(?:NoError|Equal|True|NotNil)\s*\()`)
	lastlookHygieneRe      = regexp.MustCompile(`(//\s*eslint-disable|//\s*nolint|#\s*noqa|//\s*@ts-ignore|#\s*type:\s*ignore|\bcatch\s*(?:\([^)]*\))?\s*\{\s*\}|\bexcept(?:\s+[A-Za-z0-9_., ()]+)?:\s*pass\b)`)
	lastlookRouteRe        = regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE)\s+(/[a-zA-Z0-9_./{}\-:]+)`)
	lastlookJSONTagRe      = regexp.MustCompile("json:`?\"([a-zA-Z0-9_]+)(?:,[^\"]*)?\"")
	lastlookDestructiveDDL = regexp.MustCompile(`(?i)\b(DROP\s+(?:TABLE|COLUMN)\s+[a-zA-Z0-9_.]+|TRUNCATE\s+(?:TABLE\s+)?[a-zA-Z0-9_.]+|ADD\s+COLUMN\s+[a-zA-Z0-9_]+\s+[A-Z0-9()]+\s+NOT\s+NULL\b)`)
	lastlookEnvReadRe      = regexp.MustCompile(`(?:os\.Getenv\("([A-Z][A-Z0-9_]{2,})"\)|process\.env\.([A-Z][A-Z0-9_]{2,})|os\.environ(?:\.get)?\(["']([A-Z][A-Z0-9_]{2,})["']\))`)
)

type extractedSignals struct {
	prompts           []string
	codeChanges       []CodeChangeItem
	triage            []DiffTriageItem
	testCommands      []string
	passedTestCmds    int
	failedTestCmds    int
	unknownTestCmds   int
	lastTestOutcome   reviewkit.Outcome
	hasAnyTestCmd     bool
	failedCommands    []string
	riskyCommands     []string
	allCommands       []string
	midSessionErrors  []string
	modifiedProdFiles []string
	modifiedTestFiles []string
	breakingItems     []string
	shortcutItems     []string
	hygieneItems      []string
	struggleFiles     []string
	unparsedEdits     int
	runRows           []RunMatrixRow
	stepLinks         []AppendixLink
}

func isTestFilePath(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, "_test.go") ||
		strings.Contains(low, ".test.") ||
		strings.Contains(low, ".spec.") ||
		strings.Contains(low, "/test/") ||
		strings.Contains(low, "/tests/") ||
		strings.Contains(low, "__tests__")
}

func isBoilerplatePath(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, "go.sum") ||
		strings.HasSuffix(low, "package-lock.json") ||
		strings.HasSuffix(low, "pnpm-lock.yaml") ||
		strings.HasSuffix(low, "yarn.lock") ||
		strings.HasSuffix(low, ".pb.go") ||
		strings.Contains(low, "generated")
}

func extractFileChangeFromTrace(run marketplace.SnapshotRun, te marketplace.SnapshotTrace) (CodeChangeItem, int, int, bool) {
	tool := strings.ToLower(strings.TrimSpace(te.ToolName))
	isEditTool := strings.Contains(tool, "edit") ||
		strings.Contains(tool, "write") ||
		strings.Contains(tool, "patch") ||
		strings.Contains(tool, "replace") ||
		strings.Contains(tool, "create_file")
	if !isEditTool || strings.TrimSpace(te.Args) == "" {
		return CodeChangeItem{}, 0, 0, false
	}

	var args map[string]any
	if err := json.Unmarshal([]byte(te.Args), &args); err != nil {
		return CodeChangeItem{}, 0, 0, false
	}

	pickStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}

	filePath := pickStr("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if filePath == "" {
		return CodeChangeItem{}, 0, 0, false
	}
	// Strip workspace prefix down to clean repo-relative path when obvious.
	cleanPath := normRepoPath(filePath, run.Workspace)

	oldStr := pickStr("Target", "old_string", "old_str", "search", "oldText")
	newStr := pickStr("Replacement", "new_string", "new_str", "Content", "content", "contents", "newText", "patch")

	action := "modified"
	if strings.Contains(tool, "write") || strings.Contains(tool, "create") {
		if oldStr == "" {
			action = "added"
		}
	}

	var hunk strings.Builder
	fmt.Fprintf(&hunk, "--- a/%s\n+++ b/%s\n", cleanPath, cleanPath)
	added := 0
	removed := 0
	if oldStr != "" {
		for i, line := range strings.Split(oldStr, "\n") {
			removed++
			if i < 18 {
				fmt.Fprintf(&hunk, "-%s\n", line)
			}
		}
	}
	if newStr != "" {
		lines := strings.Split(newStr, "\n")
		for i, line := range lines {
			added++
			if i < 24 {
				fmt.Fprintf(&hunk, "+%s\n", line)
			}
		}
		if len(lines) > 24 {
			fmt.Fprintf(&hunk, "+… (%d more lines)\n", len(lines)-24)
		}
	}
	if added == 0 && removed == 0 {
		fmt.Fprintf(&hunk, "@@ %s via %s @@\n", action, te.ToolName)
	}

	tier := TierMustRead
	summary := fmt.Sprintf("Updated %s (+%d/-%d lines)", path.Base(cleanPath), added, removed)
	if isBoilerplatePath(cleanPath) {
		tier = TierSkipBoilerplate
		summary = fmt.Sprintf("Generated/lockfile update in %s", path.Base(cleanPath))
	} else if isTestFilePath(cleanPath) {
		tier = TierSkim
		summary = fmt.Sprintf("Test coverage in %s (+%d/-%d lines)", path.Base(cleanPath), added, removed)
	}

	stepHref := "/app/runs/" + run.RunID
	if run.ShareID != "" {
		stepHref = "/s/" + run.ShareID
	}

	return CodeChangeItem{
		File:     cleanPath,
		Action:   action,
		Tier:     tier,
		Summary:  summary,
		DiffHunk: strings.TrimRight(hunk.String(), "\n"),
		RunID:    run.RunID,
		StepHref: stepHref,
		ToolName: te.ToolName,
	}, added, removed, true
}

func normRepoPath(p, workspace string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(p, ws+"/") {
		return strings.TrimPrefix(p, ws+"/")
	}
	parts := strings.Split(p, "/")
	if len(parts) > 4 {
		return strings.Join(parts[len(parts)-4:], "/")
	}
	return p
}

func extractSessionSignals(snap marketplace.SessionSnapshotV1) extractedSignals {
	var sig extractedSignals
	byFile := make(map[string]*CodeChangeItem)
	addedByFile := make(map[string]int)
	removedByFile := make(map[string]int)
	var fileOrder []string

	for idx, r := range snap.Runs {
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
		role := "Foreground"
		if r.IsBackground {
			if r.BackgroundKind != "" {
				role = "Bg: " + r.BackgroundKind
			} else {
				role = "Background"
			}
		} else if r.AgentRole != "" {
			role = r.AgentRole
		}
		label := strings.TrimSpace(r.Name)
		if label == "" {
			label = fmt.Sprintf("Run #%d (%s)", idx+1, r.RunID)
		}
		sig.stepLinks = append(sig.stepLinks, AppendixLink{
			Label: fmt.Sprintf("%s (%s)", label, role),
			Href:  stepHref,
		})
		if p := strings.TrimSpace(r.Prompt); p != "" && !r.IsBackground {
			sig.prompts = append(sig.prompts, p)
		}

		runTestStatus := "—"
		for _, c := range r.Commands {
			cmd := strings.TrimSpace(c.Command)
			if cmd == "" {
				continue
			}
			outcome := reviewkit.CommandOutcome(c.ExitCode)
			exitStr := reviewkit.ExitLabel(c.ExitCode)
			entry := fmt.Sprintf("`%s` (%s)", truncateRunes(cmd, 110), exitStr)
			sig.allCommands = append(sig.allCommands, entry)

			if reviewkit.IsTestCommand(cmd) {
				sig.hasAnyTestCmd = true
				sig.lastTestOutcome = outcome
				sig.testCommands = append(sig.testCommands, entry)
				switch outcome {
				case reviewkit.OutcomePass:
					sig.passedTestCmds++
					runTestStatus = "PASS (exit 0)"
				case reviewkit.OutcomeFail:
					sig.failedTestCmds++
					runTestStatus = fmt.Sprintf("FAIL (%s)", exitStr)
				default:
					sig.unknownTestCmds++
					runTestStatus = "UNKNOWN (exit ?)"
				}
			}
			if outcome == reviewkit.OutcomeFail {
				sig.failedCommands = append(sig.failedCommands, entry)
				sig.midSessionErrors = append(sig.midSessionErrors, fmt.Sprintf("Command failed (%s) in %s: `%s`", exitStr, label, truncateRunes(cmd, 90)))
			}
			if risk, risky := reviewkit.MostSevereRisk(cmd); risky {
				sig.riskyCommands = append(sig.riskyCommands, fmt.Sprintf("%s — %s", entry, risk.Reason))
			}
		}

		for _, te := range r.Traces {
			lowKind := strings.ToLower(strings.TrimSpace(te.Kind))
			if lowKind == "thought" || lowKind == "reasoning" || lowKind == "thinking" {
				if m := lastlookConfessRe.FindString(te.Text); m != "" && len(sig.shortcutItems) < 6 {
					sig.shortcutItems = append(sig.shortcutItems, fmt.Sprintf("Agent thought shortcut (%s): %q", label, truncateRunes(strings.TrimSpace(te.Text), 140)))
				}
			}
			if strings.EqualFold(te.Status, "error") || strings.Contains(strings.ToLower(te.Status), "fail") {
				sig.midSessionErrors = append(sig.midSessionErrors, fmt.Sprintf("Tool `%s` reported error in %s: %s", nonEmpty(te.ToolName, te.Kind), label, truncateRunes(nonEmpty(te.Result, te.Text), 100)))
			}
			toolLow := strings.ToLower(strings.TrimSpace(te.ToolName))
			if (strings.Contains(toolLow, "edit") || strings.Contains(toolLow, "write") || strings.Contains(toolLow, "patch") || strings.Contains(toolLow, "replace")) && strings.TrimSpace(te.Args) != "" {
				var checkJSON map[string]any
				if json.Unmarshal([]byte(te.Args), &checkJSON) != nil {
					sig.unparsedEdits++
				} else {
					scanConsolidatedEditRisks(&sig, te.Args, r.Workspace)
				}
			}
			if chg, add, rem, ok := extractFileChangeFromTrace(r, te); ok {
				addedByFile[chg.File] += add
				removedByFile[chg.File] += rem
				if existing, exists := byFile[chg.File]; exists {
					if existing.RunID != r.RunID && !containsStrLastLook(sig.struggleFiles, chg.File) {
						sig.struggleFiles = append(sig.struggleFiles, chg.File)
					}
					existing.Summary = fmt.Sprintf("Updated %s (+%d/-%d lines)", path.Base(chg.File), addedByFile[chg.File], removedByFile[chg.File])
					if len(existing.DiffHunk) < 1800 {
						existing.DiffHunk += "\n" + chg.DiffHunk
					}
				} else {
					cp := chg
					byFile[chg.File] = &cp
					fileOrder = append(fileOrder, chg.File)
				}
			}
		}

		dur := "—"
		if r.DurationMS > 0 {
			dur = formatDurationMS(r.DurationMS)
		}
		tok := contract.FormatTokenSummary(r.TotalTokens)
		if tok == "" {
			tok = "0"
		}
		outcome := nonEmpty(r.Outcome, "completed")
		sig.runRows = append(sig.runRows, RunMatrixRow{
			RunID:       r.RunID,
			RunLabel:    truncateRunes(label, 52),
			Role:        role,
			Model:       nonEmpty(r.Model, snap.Model),
			Duration:    dur,
			Tokens:      tok,
			Commands:    len(r.Commands),
			TestsStatus: runTestStatus,
			Outcome:     outcome,
			StepHref:    stepHref,
		})
	}

	for _, f := range fileOrder {
		item := *byFile[f]
		sig.codeChanges = append(sig.codeChanges, item)
		if isTestFilePath(f) {
			sig.modifiedTestFiles = append(sig.modifiedTestFiles, f)
		} else if !isBoilerplatePath(f) {
			sig.modifiedProdFiles = append(sig.modifiedProdFiles, f)
		}
		rationale := "Core logic modified during session — verify edge cases and invariants."
		if item.Tier == TierSkim {
			rationale = "Test assertions added or updated alongside implementation."
		} else if item.Tier == TierSkipBoilerplate {
			rationale = "Lockfile or generated artifact."
		}
		sig.triage = append(sig.triage, DiffTriageItem{
			Tier:         item.Tier,
			File:         item.File,
			Action:       item.Action,
			Summary:      item.Summary,
			Rationale:    rationale,
			LinesAdded:   addedByFile[f],
			LinesRemoved: removedByFile[f],
		})
	}
	// Sort DiffTriage so must_read comes first, then skim, then skip_boilerplate.
	tierOrder := map[string]int{TierMustRead: 0, TierSkim: 1, TierSkipBoilerplate: 2}
	sort.SliceStable(sig.triage, func(i, j int) bool {
		return tierOrder[sig.triage[i].Tier] < tierOrder[sig.triage[j].Tier]
	})
	return sig
}

func formatDurationMS(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	min := sec / 60
	rem := sec % 60
	return fmt.Sprintf("%dm %ds", min, rem)
}

// Generate calls Vertex AI Gemini when configured (or synthesizes deterministically in
// local/unconfigured environments), grounding all step links, diffs, keyframes, and metrics
// strictly in the 23step SessionSnapshotV1 payload.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerationResult, error) {
	sig := extractSessionSignals(snap)
	base := synthesizeBaselineLastLook(snap, sig)

	if g.isBYOKConfigured() {
		if byokRes, err := g.callBYOK(ctx, snap, sig, base); err == nil {
			merged := mergeVertexWithGroundedSignals(byokRes.Structured, base)
			md := CompileMarkdown(snap, merged)
			return GenerationResult{
				Structured:   merged,
				Markdown:     md,
				VertexModel:  byokRes.VertexModel,
				InputTokens:  byokRes.InputTokens,
				OutputTokens: byokRes.OutputTokens,
			}, nil
		} else {
			log.Printf("lastlook byok fallback (provider=%s session=%s): %v", g.cfg.Provider, snap.SessionID, err)
			if ctx.Err() != nil {
				return GenerationResult{}, err
			}
		}
	} else if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if vertexRes, err := g.callVertexGemini(ctx, snap, sig, base); err == nil {
			merged := mergeVertexWithGroundedSignals(vertexRes.Structured, base)
			md := CompileMarkdown(snap, merged)
			return GenerationResult{
				Structured:   merged,
				Markdown:     md,
				VertexModel:  vertexRes.VertexModel,
				InputTokens:  vertexRes.InputTokens,
				OutputTokens: vertexRes.OutputTokens,
			}, nil
		} else {
			log.Printf("lastlook vertex fallback (session=%s model=%s): %v", snap.SessionID, g.modelForDepth(snap.AnalysisDepth), err)
			if strings.TrimSpace(g.cfg.Endpoint) != "" && ctx.Err() != nil {
				// If an explicit endpoint was configured (e.g. strict test), surface error only if context canceled.
				return GenerationResult{}, err
			}
		}
	}

	md := CompileMarkdown(snap, base)
	return GenerationResult{
		Structured:  base,
		Markdown:    md,
		VertexModel: reviewkit.ModelLabel(g.cfg.Model, false),
	}, nil
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	sig extractedSignals,
	baseline StructuredLastLook,
) (GenerationResult, error) {
	isDeep := strings.EqualFold(strings.TrimSpace(snap.AnalysisDepth), "deep")
	model := g.modelForDepth(snap.AnalysisDepth)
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
	url := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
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
		"session_id":       snap.SessionID,
		"title":            snap.Title,
		"git_repo":         snap.GitRepo,
		"git_branch":       snap.GitBranch,
		"harness":          snap.Harness,
		"model":            snap.Model,
		"run_count":        snap.RunCount,
		"step_count":       snap.StepCount,
		"screenshot_count": snap.ScreenshotCount,
		"error_count":      snap.ErrorCount,
		"total_tokens":     snap.TotalTokens,
		"prompts":          sig.prompts,
		"diff_triage":      sig.triage,
		"code_changes":     capCodeChanges(sig.codeChanges, 15),
		"breaking_items":   sig.breakingItems,
		"shortcut_items":   sig.shortcutItems,
		"struggle_files":   sig.struggleFiles,
		"baseline_score":   baseline.Score,
		"baseline_verdict": baseline.Verdict,
		"test_commands":    sig.testCommands,
		"failed_commands":  sig.failedCommands,
		"risky_commands":   sig.riskyCommands,
		"mid_session_errs": sig.midSessionErrors,
		"run_matrix":       sig.runRows,
	})

	sysPrompt := `You are LastLook, a principal-engineer code & session review intelligence built into 23step.
Using ONLY the provided 23step session telemetry and visual keyframes (never assume access to external git repositories), synthesize a sharp, reviewer-grade StructuredLastLook JSON object.
Rules:
1. Be direct and high-signal: set verdict to one of "Safe to merge", "Review carefully", "Needs verification", or "Blocked / failed", and score to an integer 10..99.
2. Section 2 is "What LastLook Flagged" (JSON array what_lastlook_caught of objects, NEVER strings): audit unverified surfaces, whether tests were run and passed, whether existing tests were weakened, any risky shell commands, and any mid-session errors or retries.
3. Section 3 is "Decisions" (JSON array decisions of objects, NEVER strings) and Section 7 is "Background" (background string + walkthrough array of objects): keep key engineering trade-offs in decisions and session context in background.
4. Section 5 is titled "Diagram" (never "Diagram or Change Diagram"): populate diagram.mermaid (valid flowchart LR) AND diagram.nodes + diagram.edges.
5. Output strict JSON matching this exact schema (use empty arrays [] when a list has no items):
{
  "score": 85,
  "verdict": "Safe to merge | Review carefully | Needs verification | Blocked / failed",
  "verdict_reason": "Concise 1-sentence reason for the verdict",
  "tldr": "2-3 sentence executive summary for the reviewer",
  "diff_triage": [{"tier": "must_read | skim | skip_boilerplate", "file": "path/to/file", "action": "added | modified | deleted", "summary": "what changed", "rationale": "why reviewer should read or skim", "lines_added": 10, "lines_removed": 2}],
  "what_lastlook_caught": [{"severity": "high | medium | low | verified", "category": "Unverified Surface | Test Integrity | Command Audit | Mid-Session Regression | Verification", "title": "short finding title", "evidence": "grounded detail from telemetry", "step_ref": ""}],
  "visual_proof": [{"run_id": "", "seq": 1, "label": "screen label", "observation": "what the screenshot verifies"}],
  "diagram": {"title": "Diagram", "caption": "short caption", "mermaid": "flowchart LR\n  A[Start] --> B[End]", "nodes": [{"id": "A", "label": "Start", "sublabel": "", "kind": "actor | changed | verified | warning | service"}], "edges": [{"from": "A", "to": "B", "label": ""}]},
  "code_changes": [{"file": "path/to/file", "action": "added | modified | deleted", "tier": "must_read | skim | skip_boilerplate", "summary": "concise summary"}],
  "walkthrough": [{"phase": "Phase name", "summary": "what happened", "outcome": "passed | failed | info", "step_ref": ""}],
  "background": "Concise context explaining the goal and starting state",
  "decisions": [{"decision": "what was decided", "alternative_considered": "other option", "why_chosen": "trade-off rationale", "evidence": "grounded evidence"}]
}`

	sysPrompt += "\n" + reviewkit.UntrustedSystemNote
	parts := []map[string]any{
		{"text": "23step Completed Session Telemetry Digest:\n" + reviewkit.WrapUntrusted(string(digestBytes))},
	}
	hasImages := false
	for i, kf := range snap.Keyframes {
		if kf.JPEGBase64 == "" || i >= 4 {
			continue
		}
		hasImages = true
		parts = append(parts,
			map[string]any{"text": fmt.Sprintf("Keyframe #%d (run=%s seq=%d caption=%q url=%q):", i+1, kf.RunID, kf.Seq, kf.Caption, kf.URL)},
			map[string]any{"inlineData": map[string]any{"mimeType": "image/jpeg", "data": kf.JPEGBase64}},
		)
	}

	genCfg := map[string]any{
		"responseMimeType": "application/json",
		"maxOutputTokens":  6144,
	}
	if hasImages {
		genCfg["mediaResolution"] = "MEDIA_RESOLUTION_MEDIUM"
	}
	if g.cfg.ThinkingLevel != "" {
		genCfg["thinkingConfig"] = map[string]any{
			"thinkingLevel": g.cfg.ThinkingLevel,
		}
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
				"parts": parts,
			},
		},
		"generationConfig": genCfg,
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return GenerationResult{}, err
	}

	var rawResp []byte
	var lastStatus int
	maxAttempts := 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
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
		rawResp, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		lastStatus = resp.StatusCode
		resp.Body.Close()
		if lastStatus/100 == 2 {
			break
		}
		if (lastStatus == http.StatusTooManyRequests || lastStatus == http.StatusServiceUnavailable) && attempt < maxAttempts {
			backoff := time.Duration(attempt*2) * time.Second
			if strings.TrimSpace(g.cfg.Endpoint) != "" {
				backoff = 10 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return GenerationResult{}, ctx.Err()
			case <-time.After(backoff):
			}
			continue
		}
		return GenerationResult{}, fmt.Errorf("vertex http %d: %s", lastStatus, strings.TrimSpace(string(rawResp)))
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
	if jsonText == "" {
		for i := len(parsed.Candidates[0].Content.Parts) - 1; i >= 0; i-- {
			if txt := strings.TrimSpace(parsed.Candidates[0].Content.Parts[i].Text); txt != "" {
				jsonText = txt
				break
			}
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	jsonText = strings.TrimSpace(jsonText)

	var sc StructuredLastLook
	if err := json.Unmarshal([]byte(jsonText), &sc); err != nil {
		return GenerationResult{}, err
	}
	return GenerationResult{
		Structured:   sc,
		VertexModel:  model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount,
	}, nil
}

func mergeVertexWithGroundedSignals(v StructuredLastLook, base StructuredLastLook) StructuredLastLook {
	out := v
	order := []string{VerdictSafeToMerge, VerdictNeedsVerification, VerdictReviewCarefully, VerdictBlocked}
	out.Verdict = reviewkit.Stricter(base.Verdict, v.Verdict, order)
	out.Score = reviewkit.LowerScore(base.Score, v.Score, 10, 99)
	if out.Verdict != v.Verdict || strings.TrimSpace(out.VerdictReason) == "" {
		out.VerdictReason = base.VerdictReason
	}
	if strings.TrimSpace(out.TLDR) == "" {
		out.TLDR = base.TLDR
	}
	if len(out.DiffTriage) == 0 {
		out.DiffTriage = base.DiffTriage
	}
	aiFindings := out.WhatLastLookCaught
	if len(aiFindings) == 0 && len(out.WhatsTheLastLook) > 0 {
		aiFindings = out.WhatsTheLastLook
	}
	out.WhatsTheLastLook = nil
	mergedFindings := append([]FindingItem(nil), base.WhatLastLookCaught...)
	for _, f := range aiFindings {
		f.StepRef = reviewkit.SafeInternalHref(f.StepRef, "/app/runs/", "/s/", "/c/")
		if strings.TrimSpace(f.Title) == "" {
			continue
		}
		dup := false
		for _, bf := range mergedFindings {
			if strings.EqualFold(bf.Title, f.Title) {
				dup = true
				break
			}
		}
		if !dup && len(mergedFindings) < 12 {
			mergedFindings = append(mergedFindings, f)
		}
	}
	out.WhatLastLookCaught = mergedFindings
	for i := range out.Walkthrough {
		out.Walkthrough[i].StepRef = reviewkit.SafeInternalHref(out.Walkthrough[i].StepRef, "/app/runs/", "/s/", "/c/")
	}
	// Always keep exact step-derived unified diff hunks, keyframe paths, run matrix, and appendix links grounded!
	if len(base.CodeChanges) > 0 {
		if len(out.CodeChanges) == len(base.CodeChanges) {
			for i := range base.CodeChanges {
				if out.CodeChanges[i].Summary != "" {
					base.CodeChanges[i].Summary = out.CodeChanges[i].Summary
				}
				if out.CodeChanges[i].Tier != "" {
					base.CodeChanges[i].Tier = out.CodeChanges[i].Tier
				}
			}
		}
		out.CodeChanges = base.CodeChanges
	}
	if len(base.VisualProof) > 0 {
		for i := range base.VisualProof {
			if i < len(out.VisualProof) && strings.TrimSpace(out.VisualProof[i].Observation) != "" {
				base.VisualProof[i].Observation = out.VisualProof[i].Observation
			}
		}
		out.VisualProof = base.VisualProof
	}
	if strings.TrimSpace(out.Diagram.Mermaid) == "" {
		out.Diagram = base.Diagram
	} else if len(out.Diagram.Nodes) == 0 {
		out.Diagram.Nodes, out.Diagram.Edges = parseMermaidSimple(out.Diagram.Mermaid)
		if len(out.Diagram.Nodes) == 0 {
			out.Diagram = base.Diagram
		}
	}
	if strings.TrimSpace(out.Background) == "" {
		out.Background = base.Background
	}
	if len(out.Decisions) == 0 {
		out.Decisions = base.Decisions
	}
	if len(out.Walkthrough) == 0 {
		out.Walkthrough = base.Walkthrough
	}
	out.DataTable = base.DataTable
	out.Appendix = base.Appendix
	return out
}

func synthesizeBaselineLastLook(snap marketplace.SessionSnapshotV1, sig extractedSignals) StructuredLastLook {
	score := 80
	if sig.hasAnyTestCmd && sig.lastTestOutcome == reviewkit.OutcomePass {
		score = 94
	}
	verdict := VerdictSafeToMerge
	verdictReason := "Focused code changes with passing automated test execution and zero risky commands."
	if !sig.hasAnyTestCmd {
		verdict = VerdictNeedsVerification
		verdictReason = "No automated test command was executed during this session."
	} else if sig.lastTestOutcome == reviewkit.OutcomeUnknown {
		verdict = VerdictNeedsVerification
		verdictReason = "Test command exit status was not recorded (unknown); confirm suite passed before merging."
	}

	hasAnyFailedRun := false
	for _, r := range snap.Runs {
		if r.Killed || r.Outcome == contract.StepStatusError || r.Outcome == contract.StepStatusQuotaExceeded {
			hasAnyFailedRun = true
			break
		}
	}
	if sig.hasAnyTestCmd && sig.lastTestOutcome == reviewkit.OutcomeFail {
		score -= 38
	}
	if hasAnyFailedRun {
		score -= 35
	}
	if len(sig.riskyCommands) > 0 {
		score -= 18
	}
	if len(sig.breakingItems) > 0 {
		score -= 14
	}
	if len(sig.shortcutItems) > 0 {
		score -= 12
	}
	if len(sig.hygieneItems) > 0 {
		score -= 6
	}
	if len(sig.modifiedProdFiles) > 0 && sig.passedTestCmds == 0 {
		score -= 10
	}
	if len(sig.struggleFiles) > 0 {
		score -= 5
	}
	if sig.unparsedEdits > 0 {
		score -= 6
	}
	if score < 12 {
		score = 12
	}
	if score > 98 {
		score = 98
	}

	switch {
	case hasAnyFailedRun:
		verdict = VerdictBlocked
		verdictReason = "One or more runs in the session terminated with an error, kill signal, or quota block."
	case sig.hasAnyTestCmd && sig.lastTestOutcome == reviewkit.OutcomeFail:
		verdict = VerdictBlocked
		verdictReason = "The final recorded automated test command exited non-zero."
	case len(sig.riskyCommands) > 0:
		verdict = VerdictReviewCarefully
		verdictReason = "Risky or hook-bypassing shell commands were recorded; inspect command audit before merging."
	case len(sig.breakingItems) > 0:
		verdict = VerdictReviewCarefully
		verdictReason = fmt.Sprintf("%d breaking API, schema migration, or contract signal(s) detected.", len(sig.breakingItems))
	case len(sig.shortcutItems) > 0:
		verdict = VerdictReviewCarefully
		verdictReason = fmt.Sprintf("%d shortcut, skipped test, or weakened assertion signal(s) detected.", len(sig.shortcutItems))
	case len(sig.modifiedProdFiles) > 0 && sig.passedTestCmds == 0:
		verdict = VerdictNeedsVerification
		verdictReason = fmt.Sprintf("%d production file(s) changed without a confirmed passing test run (exit 0).", len(sig.modifiedProdFiles))
	case len(sig.modifiedProdFiles) >= 4 || len(sig.midSessionErrors) > 0 || len(sig.struggleFiles) > 0:
		verdict = VerdictReviewCarefully
		verdictReason = fmt.Sprintf("Touches %d production file(s) across %d retry/error signal(s); review must-read hunks carefully.", len(sig.modifiedProdFiles), len(sig.midSessionErrors)+len(sig.struggleFiles))
	}

	repoInfo := nonEmpty(snap.GitRepo, "workspace")
	if snap.GitBranch != "" {
		repoInfo += "@" + snap.GitBranch
	}
	tldr := fmt.Sprintf("Completed %d-run session (%s) on `%s` executing %d recorded steps and %d visual captures. ",
		snap.RunCount, nonEmpty(snap.Title, snap.SessionID), repoInfo, snap.StepCount, snap.ScreenshotCount)
	if len(sig.codeChanges) > 0 {
		files := make([]string, 0, min(3, len(sig.codeChanges)))
		for i := 0; i < len(sig.codeChanges) && i < 3; i++ {
			files = append(files, "`"+path.Base(sig.codeChanges[i].File)+"`")
		}
		tldr += fmt.Sprintf("Modified %d file(s) including %s. ", len(sig.codeChanges), strings.Join(files, ", "))
	}
	tldr += verdictReason

	var findings []FindingItem
	if sig.hasAnyTestCmd && sig.lastTestOutcome == reviewkit.OutcomePass {
		findings = append(findings, FindingItem{
			Severity: "verified",
			Category: "Verification",
			Title:    fmt.Sprintf("%d passing test command(s) recorded (final test exited 0)", sig.passedTestCmds),
			Evidence: "Recorded test invocations: " + strings.Join(sig.testCommands[:min(3, len(sig.testCommands))], "; "),
		})
	} else if sig.hasAnyTestCmd && sig.lastTestOutcome == reviewkit.OutcomeFail {
		findings = append(findings, FindingItem{
			Severity: "high",
			Category: "Test Integrity",
			Title:    "Final test command failed (non-zero exit code)",
			Evidence: strings.Join(sig.testCommands[max(0, len(sig.testCommands)-2):], "; "),
		})
	} else if sig.hasAnyTestCmd && sig.lastTestOutcome == reviewkit.OutcomeUnknown {
		findings = append(findings, FindingItem{
			Severity: "medium",
			Category: "Unverified Surface",
			Title:    "Test command ran with unknown exit code",
			Evidence: "Exit code was nil/unrecorded for: " + strings.Join(sig.testCommands[:min(3, len(sig.testCommands))], "; "),
		})
	} else if len(sig.modifiedProdFiles) > 0 {
		findings = append(findings, FindingItem{
			Severity: "high",
			Category: "Unverified Surface",
			Title:    "Production files modified without recorded test run",
			Evidence: fmt.Sprintf("Changed %d non-test file(s) (%s) with zero test suite executions.", len(sig.modifiedProdFiles), strings.Join(sig.modifiedProdFiles[:min(3, len(sig.modifiedProdFiles))], ", ")),
		})
	}
	for _, bItem := range sig.breakingItems {
		findings = append(findings, FindingItem{
			Severity: "high",
			Category: "Breaking & Contracts",
			Title:    "Breaking API, migration, or contract change",
			Evidence: bItem,
		})
	}
	for _, sItem := range sig.shortcutItems {
		findings = append(findings, FindingItem{
			Severity: "high",
			Category: "Shortcuts & Test Integrity",
			Title:    "Workaround, skipped test, or weakened assertion detected",
			Evidence: sItem,
		})
	}
	if len(sig.hygieneItems) > 0 {
		findings = append(findings, FindingItem{
			Severity: "medium",
			Category: "Code Hygiene",
			Title:    fmt.Sprintf("%d linter suppression or swallowed-error pattern(s) added", len(sig.hygieneItems)),
			Evidence: strings.Join(sig.hygieneItems[:min(3, len(sig.hygieneItems))], "; "),
		})
	}
	if len(sig.struggleFiles) > 0 {
		findings = append(findings, FindingItem{
			Severity: "medium",
			Category: "Agent Churn Hotspot",
			Title:    fmt.Sprintf("%d file(s) re-edited across multiple turns", len(sig.struggleFiles)),
			Evidence: "Inspect closely for subtle regressions: " + strings.Join(sig.struggleFiles[:min(4, len(sig.struggleFiles))], ", "),
		})
	}
	if sig.unparsedEdits > 0 {
		findings = append(findings, FindingItem{
			Severity: "medium",
			Category: "Coverage Notice",
			Title:    fmt.Sprintf("%d truncated edit span(s) could not be fully parsed", sig.unparsedEdits),
			Evidence: "Inspect raw session diff directly for oversized file writes.",
		})
	}
	if len(sig.midSessionErrors) > 0 {
		findings = append(findings, FindingItem{
			Severity: "medium",
			Category: "Mid-Session Regression",
			Title:    fmt.Sprintf("%d mid-session command/tool error(s) encountered before final state", len(sig.midSessionErrors)),
			Evidence: sig.midSessionErrors[0],
		})
	}
	if len(sig.riskyCommands) > 0 {
		findings = append(findings, FindingItem{
			Severity: "high",
			Category: "Command Audit",
			Title:    "Privileged or destructive shell flags detected",
			Evidence: strings.Join(sig.riskyCommands, "; "),
		})
	}
	if snap.ScreenshotCount == 0 {
		findings = append(findings, FindingItem{
			Severity: "low",
			Category: "Unverified Surface",
			Title:    "No browser/UI keyframes captured in this session",
			Evidence: "Verification relied on CLI/telemetry spans only; if UI behavior was touched, inspect visually before release.",
		})
	}

	var vproof []VisualProofItem
	for i, kf := range snap.Keyframes {
		lbl := fmt.Sprintf("Keyframe #%d · Seq %d", i+1, kf.Seq)
		if i == 0 && len(snap.Keyframes) > 1 {
			lbl = "Initial State · Seq " + strconv.Itoa(kf.Seq)
		} else if i == len(snap.Keyframes)-1 && len(snap.Keyframes) > 1 {
			lbl = "Latest Captured State · Seq " + strconv.Itoa(kf.Seq)
		}
		obs := nonEmpty(kf.Caption, nonEmpty(kf.URL, kf.App))
		if obs == "" {
			obs = fmt.Sprintf("Captured frame %d in run %s.", kf.Seq, kf.RunID)
		}
		vproof = append(vproof, VisualProofItem{
			RunID:       kf.RunID,
			Seq:         kf.Seq,
			ThumbPath:   kf.ThumbPath,
			FullPath:    kf.FullPath,
			Label:       lbl,
			Observation: obs,
		})
	}

	diag := buildDefaultDiagram(snap, sig)

	var walkthrough []WalkthroughStep
	for i, r := range snap.Runs {
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
		phase := fmt.Sprintf("Turn %d: %s", i+1, nonEmpty(r.Name, r.RunID))
		if r.IsBackground {
			phase = fmt.Sprintf("Subtask %d (%s): %s", i+1, nonEmpty(r.BackgroundKind, "background"), nonEmpty(r.Name, r.RunID))
		}
		sum := fmt.Sprintf("Executed %d trace spans, %d shell commands, and %d visual captures.", len(r.Traces), len(r.Commands), len(r.Frames))
		if p := strings.TrimSpace(r.Prompt); p != "" && !r.IsBackground {
			sum = fmt.Sprintf("Prompted with %q — %s", truncateRunes(p, 95), sum)
		}
		walkthrough = append(walkthrough, WalkthroughStep{
			Phase:   phase,
			Summary: sum,
			Outcome: nonEmpty(r.Outcome, "completed"),
			StepRef: stepHref,
		})
	}

	bg := fmt.Sprintf("Session `%s` was recorded by `%s` in `%s` using `%s` (%s).",
		snap.SessionID, nonEmpty(snap.OwnerEmail, "agent"), repoInfo, nonEmpty(snap.Harness, "agent harness"), nonEmpty(snap.Model, "default model"))
	if len(sig.prompts) > 0 {
		bg += "\n\nInitial request: " + truncateRunes(sig.prompts[0], 360)
	}

	var decisions []DecisionItem
	if len(sig.codeChanges) > 0 {
		decisions = append(decisions, DecisionItem{
			Decision:              fmt.Sprintf("Scoped implementation across %d file(s) starting with %s", len(sig.codeChanges), path.Base(sig.codeChanges[0].File)),
			AlternativeConsidered: "Broader cross-package refactor outside the active request scope",
			WhyChosen:             "Minimizes blast radius and keeps diff hunks directly traceable to recorded prompt requirements.",
			Evidence:              fmt.Sprintf("%d edit tool call(s) captured in 23step trace spans.", len(sig.codeChanges)),
		})
	}
	if len(sig.testCommands) > 0 {
		decisions = append(decisions, DecisionItem{
			Decision:              "Validated changes with in-session automated test execution",
			AlternativeConsidered: "Deferring verification to external CI after session completion",
			WhyChosen:             "Catches regressions immediately inside the recorded turn loop.",
			Evidence:              sig.testCommands[len(sig.testCommands)-1],
		})
	}
	if len(decisions) == 0 {
		decisions = append(decisions, DecisionItem{
			Decision:              "Executed diagnostic/inspection workflow without mutating repository files",
			AlternativeConsidered: "Speculative code edits prior to root-cause confirmation",
			WhyChosen:             "Preserves workspace cleanliness when answering investigation or verification prompts.",
			Evidence:              fmt.Sprintf("%d trace events recorded.", snap.StepCount),
		})
	}

	stats := []AppendixStat{
		{Label: "Session ID", Value: snap.SessionID},
		{Label: "Revision", Value: fmt.Sprintf("r%d (%s)", max(1, snap.SessionRevision), nonEmpty(snap.TriggerSource, "auto"))},
		{Label: "Owner", Value: nonEmpty(snap.OwnerEmail, "—")},
		{Label: "Repository", Value: repoInfo},
		{Label: "Harness / Model", Value: nonEmpty(snap.Harness, "—") + " · " + nonEmpty(snap.Model, "—")},
		{Label: "Runs / Steps / Keyframes", Value: fmt.Sprintf("%d runs · %d steps · %d frames", snap.RunCount, snap.StepCount, snap.ScreenshotCount)},
		{Label: "Total Tokens", Value: nonEmpty(contract.FormatTokenSummary(snap.TotalTokens), "0")},
		{Label: "Duration", Value: formatDurationMS(snap.DurationMS)},
	}

	return StructuredLastLook{
		Score:           score,
		Verdict:         verdict,
		VerdictReason:   verdictReason,
		DiffTriage:      sig.triage,
		TLDR:            tldr,
		WhatLastLookCaught: findings,
		VisualProof:     vproof,
		Diagram:         diag,
		CodeChanges:     sig.codeChanges,
		Walkthrough:     walkthrough,
		Background:      bg,
		Decisions:       decisions,
		DataTable:       sig.runRows,
		Appendix: AppendixSection{
			Prompts:      sig.prompts[:min(6, len(sig.prompts))],
			KeyCommands:  sig.allCommands[:min(10, len(sig.allCommands))],
			SessionStats: stats,
			StepLinks:    sig.stepLinks,
		},
	}
}

func buildDefaultDiagram(snap marketplace.SessionSnapshotV1, sig extractedSignals) DiagramSection {
	var nodes []DiagramNode
	var edges []DiagramEdge

	nodes = append(nodes, DiagramNode{
		ID:       "Prompt",
		Label:    "Session Prompt",
		Sublabel: fmt.Sprintf("%d run(s) · %s", snap.RunCount, nonEmpty(snap.Harness, "Agent")),
		Kind:     "actor",
	})

	prevID := "Prompt"
	if len(sig.codeChanges) > 0 {
		limit := min(3, len(sig.codeChanges))
		for i := 0; i < limit; i++ {
			chg := sig.codeChanges[i]
			nid := fmt.Sprintf("File%d", i+1)
			nodes = append(nodes, DiagramNode{
				ID:       nid,
				Label:    path.Base(chg.File),
				Sublabel: chg.Action + " · " + strings.ReplaceAll(chg.Tier, "_", " "),
				Kind:     "changed",
			})
			edges = append(edges, DiagramEdge{From: prevID, To: nid, Label: chg.Action})
			prevID = nid
		}
	} else {
		nodes = append(nodes, DiagramNode{
			ID:       "Exec",
			Label:    "Agent Execution",
			Sublabel: fmt.Sprintf("%d steps", snap.StepCount),
			Kind:     "changed",
		})
		edges = append(edges, DiagramEdge{From: prevID, To: "Exec", Label: "executes"})
		prevID = "Exec"
	}

	verifyKind := "verified"
	verifySub := fmt.Sprintf("%d test cmd(s)", len(sig.testCommands))
	if len(sig.testCommands) == 0 && len(sig.modifiedProdFiles) > 0 {
		verifyKind = "warning"
		verifySub = "no test cmd recorded"
	}
	nodes = append(nodes, DiagramNode{
		ID:       "Verify",
		Label:    "Verification & Capture",
		Sublabel: fmt.Sprintf("%s · %d frames", verifySub, snap.ScreenshotCount),
		Kind:     verifyKind,
	})
	edges = append(edges, DiagramEdge{From: prevID, To: "Verify", Label: "validates"})

	var mm strings.Builder
	mm.WriteString("flowchart LR\n")
	for _, n := range nodes {
		lbl := strings.ReplaceAll(n.Label, `"`, `'`)
		if n.Sublabel != "" {
			lbl += " (" + strings.ReplaceAll(n.Sublabel, `"`, `'`) + ")"
		}
		fmt.Fprintf(&mm, "  %s[\"%s\"]\n", n.ID, lbl)
	}
	for _, e := range edges {
		if e.Label != "" {
			fmt.Fprintf(&mm, "  %s -->|%s| %s\n", e.From, strings.ReplaceAll(e.Label, "|", "/"), e.To)
		} else {
			fmt.Fprintf(&mm, "  %s --> %s\n", e.From, e.To)
		}
	}

	return DiagramSection{
		Title:   "Session Architecture & Change Flow",
		Caption: "Derived strictly from 23step trace spans, edited file targets, and verification commands.",
		Mermaid: strings.TrimRight(mm.String(), "\n"),
		Nodes:   nodes,
		Edges:   edges,
	}
}

// CompileMarkdown renders the sharpened reviewer-grade 9-section LastLook document as
// portable GitHub-Flavored Markdown (used by "Copy Markdown" and full-text search).
// Note Section 5 is explicitly titled "## 5. Diagram" (never "Diagram or Change Diagram").
func CompileMarkdown(snap marketplace.SessionSnapshotV1, sc StructuredLastLook) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# LastLook: %s\n\n", nonEmpty(snap.Title, snap.SessionID))
	fmt.Fprintf(&b, "**Verdict:** %s — %s  \n", sc.Verdict, sc.VerdictReason)
	fmt.Fprintf(&b, "**Session:** `%s` (r%d) · **Repo:** `%s` · **Runs:** %d · **Steps:** %d\n\n",
		snap.SessionID, max(1, snap.SessionRevision), nonEmpty(snap.GitRepo, "workspace"), snap.RunCount, snap.StepCount)

	b.WriteString("## 1. TLDR\n\n")
	b.WriteString(strings.TrimSpace(sc.TLDR) + "\n\n")

	b.WriteString("## 2. What LastLook Flagged\n\n")
	if len(sc.WhatLastLookCaught) == 0 {
		b.WriteString("- **Verified:** No anomalies, regressions, or risky commands detected in recorded telemetry.\n\n")
	} else {
		for _, f := range sc.WhatLastLookCaught {
			fmt.Fprintf(&b, "- **[%s · %s] %s** — %s\n", strings.ToUpper(f.Severity), f.Category, f.Title, f.Evidence)
		}
		b.WriteString("\n")
	}

	b.WriteString("## 3. Decisions\n\n")
	if len(sc.Decisions) == 0 {
		b.WriteString("_No engineering decisions or trade-offs were recorded in this session._\n\n")
	} else {
		b.WriteString("| Decision | Alternative Considered | Why Chosen |\n| --- | --- | --- |\n")
		for _, d := range sc.Decisions {
			fmt.Fprintf(&b, "| %s | %s | %s |\n", escapePipe(d.Decision), escapePipe(d.AlternativeConsidered), escapePipe(d.WhyChosen))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 4. Visual Proof\n\n")
	if len(sc.VisualProof) == 0 {
		b.WriteString("_No browser or desktop keyframes were captured in this session._\n\n")
	} else {
		for _, vp := range sc.VisualProof {
			fmt.Fprintf(&b, "- **%s** (`%s`): %s\n", vp.Label, vp.FullPath, vp.Observation)
		}
		b.WriteString("\n")
	}

	b.WriteString("## 5. Diagram\n\n")
	if strings.TrimSpace(sc.Diagram.Caption) != "" {
		b.WriteString("_" + strings.TrimSpace(sc.Diagram.Caption) + "_\n\n")
	}
	if strings.TrimSpace(sc.Diagram.Mermaid) != "" {
		b.WriteString("```mermaid\n" + strings.TrimSpace(sc.Diagram.Mermaid) + "\n```\n\n")
	}

	b.WriteString("## 6. Code Changes\n\n")
	if len(sc.DiffTriage) > 0 {
		b.WriteString("| Priority | File | Action | Summary |\n| --- | --- | --- | --- |\n")
		for _, dt := range sc.DiffTriage {
			fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n", dt.Tier, dt.File, dt.Action, dt.Summary)
		}
		b.WriteString("\n")
	}
	if len(sc.CodeChanges) == 0 {
		b.WriteString("_No file-mutation tool spans were recorded in this session._\n\n")
	} else {
		for _, cc := range sc.CodeChanges {
			fmt.Fprintf(&b, "### `%s` (%s · `%s`)\n\n%s\n\n", cc.File, cc.Action, cc.Tier, cc.Summary)
			if strings.TrimSpace(cc.DiffHunk) != "" {
				b.WriteString("```diff\n" + strings.TrimSpace(cc.DiffHunk) + "\n```\n\n")
			}
		}
	}

	b.WriteString("## 7. Background\n\n")
	if strings.TrimSpace(sc.Background) != "" {
		b.WriteString(strings.TrimSpace(sc.Background) + "\n\n")
	}
	if len(sc.Walkthrough) > 0 {
		b.WriteString("### Session Walkthrough\n\n")
		for _, w := range sc.Walkthrough {
			fmt.Fprintf(&b, "1. **%s** (`%s`): %s\n", w.Phase, w.Outcome, w.Summary)
		}
		b.WriteString("\n")
	}
	if strings.TrimSpace(sc.Background) == "" && len(sc.Walkthrough) == 0 {
		b.WriteString("_No additional session background was recorded._\n\n")
	}

	b.WriteString("## 8. Data Table\n\n")
	b.WriteString("| Run | Role | Model | Duration | Tokens | Commands | Tests | Outcome |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range sc.DataTable {
		fmt.Fprintf(&b, "| [%s](%s) | %s | `%s` | %s | %s | %d | %s | `%s` |\n",
			escapePipe(r.RunLabel), r.StepHref, escapePipe(r.Role), nonEmpty(r.Model, "—"),
			r.Duration, r.Tokens, r.Commands, escapePipe(r.TestsStatus), r.Outcome)
	}
	b.WriteString("\n")

	b.WriteString("## 9. Appendix\n\n")
	if len(sc.Appendix.SessionStats) > 0 {
		for _, st := range sc.Appendix.SessionStats {
			fmt.Fprintf(&b, "- **%s:** %s\n", st.Label, st.Value)
		}
		b.WriteString("\n")
	}
	if len(sc.Appendix.KeyCommands) > 0 {
		b.WriteString("### Recorded Commands\n\n")
		for _, c := range sc.Appendix.KeyCommands {
			fmt.Fprintf(&b, "- %s\n", c)
		}
		b.WriteString("\n")
	}
	if len(sc.Appendix.StepLinks) > 0 {
		b.WriteString("### 23step Replay Links\n\n")
		for _, l := range sc.Appendix.StepLinks {
			fmt.Fprintf(&b, "- [%s](%s)\n", l.Label, l.Href)
		}
	}
	return b.String()
}

func escapePipe(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ")
}

func capCodeChanges(in []CodeChangeItem, limit int) []CodeChangeItem {
	if len(in) <= limit {
		return in
	}
	return in[:limit]
}

func containsStrLastLook(list []string, target string) bool {
	for _, x := range list {
		if x == target {
			return true
		}
	}
	return false
}

func scanConsolidatedEditRisks(sig *extractedSignals, rawArgs, workspace string) {
	var args map[string]any
	if json.Unmarshal([]byte(rawArgs), &args) != nil {
		return
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	fp := normRepoPath(pick("Path", "path", "file_path", "filePath", "target_file", "file"), workspace)
	oldStr := pick("Target", "old_string", "old_str", "search", "oldText")
	newStr := pick("Replacement", "new_string", "new_str", "Content", "content", "newText")
	isTest := isTestFilePath(fp)

	if !isTest && oldStr != "" {
		newRoutes := map[string]bool{}
		for _, m := range lastlookRouteRe.FindAllStringSubmatch(newStr, 20) {
			newRoutes[m[1]+" "+m[2]] = true
		}
		for _, m := range lastlookRouteRe.FindAllStringSubmatch(oldStr, 20) {
			rt := m[1] + " " + m[2]
			if !newRoutes[rt] && len(sig.breakingItems) < 6 {
				sig.breakingItems = append(sig.breakingItems, fmt.Sprintf("HTTP route `%s` removed or changed in `%s`", rt, fp))
			}
		}
		newTags := map[string]bool{}
		for _, m := range lastlookJSONTagRe.FindAllStringSubmatch(newStr, 30) {
			newTags[m[1]] = true
		}
		for _, m := range lastlookJSONTagRe.FindAllStringSubmatch(oldStr, 30) {
			if m[1] != "-" && !newTags[m[1]] && len(sig.breakingItems) < 6 {
				sig.breakingItems = append(sig.breakingItems, fmt.Sprintf("JSON wire field `%s` removed or renamed in `%s`", m[1], fp))
			}
		}
	}
	if !isTest {
		for _, m := range lastlookDestructiveDDL.FindAllString(newStr, 4) {
			if !strings.Contains(strings.ToUpper(m), "DEFAULT") && len(sig.breakingItems) < 6 {
				sig.breakingItems = append(sig.breakingItems, fmt.Sprintf("Destructive/locking SQL DDL in `%s`: `%s`", fp, truncateRunes(strings.TrimSpace(m), 80)))
			}
		}
		for _, m := range lastlookEnvReadRe.FindAllStringSubmatch(newStr, 6) {
			envName := nonEmpty(m[1], nonEmpty(m[2], m[3]))
			if envName != "" && !strings.Contains(oldStr, envName) && len(sig.breakingItems) < 6 {
				sig.breakingItems = append(sig.breakingItems, fmt.Sprintf("New environment variable `%s` referenced in `%s` — confirm deployment config", envName, fp))
			}
		}
		if hm := lastlookHygieneRe.FindString(newStr); hm != "" && !strings.Contains(oldStr, hm) && len(sig.hygieneItems) < 6 {
			sig.hygieneItems = append(sig.hygieneItems, fmt.Sprintf("`%s` in `%s`", strings.TrimSpace(hm), fp))
		}
	}
	if isTest {
		if sm := lastlookSkipTestRe.FindString(newStr); sm != "" && !strings.Contains(oldStr, sm) && len(sig.shortcutItems) < 6 {
			sig.shortcutItems = append(sig.shortcutItems, fmt.Sprintf("Skipped test added in `%s` (`%s`)", fp, strings.TrimSpace(sm)))
		}
		oldAsserts := len(lastlookAssertLineRe.FindAllString(oldStr, 50))
		newAsserts := len(lastlookAssertLineRe.FindAllString(newStr, 50))
		if oldAsserts > newAsserts && len(sig.shortcutItems) < 6 {
			sig.shortcutItems = append(sig.shortcutItems, fmt.Sprintf("%d test assertion(s) removed in `%s`", oldAsserts-newAsserts, fp))
		}
	}
}
