//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package skilled

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
)

// VertexConfig configures Vertex AI Gemini synthesis for Skilled.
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

// Generator distills one or multiple completed 23step sessions into a clean,
// parameterized, secret-scrubbed reusable Agent Skill (SKILL.md).
type Generator struct {
	cfg VertexConfig
}

func NewGenerator(cfg VertexConfig) *Generator {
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
	nonSlugRe      = regexp.MustCompile(`[^a-z0-9]+`)
	homePathUnixRe = regexp.MustCompile(`(?:/Users/|/home/)([A-Za-z0-9._-]+)/`)
	homePathWinRe  = regexp.MustCompile(`(?i)[A-Z]:\\Users\\([^\\]+)\\`)
	secretLeakRe   = regexp.MustCompile(`(?i)\b(sk-[A-Za-z0-9]{16,}|ghp_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|st_[A-Za-z0-9_-]{16,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[A-Za-z0-9-]{12,})\b`)
	filePathArgRe  = regexp.MustCompile(`"(?:Path|path|file_path|TargetFile|target_file|filename|file)"\s*:\s*"([^"]{2,220})"`)
	branchFlagRe   = regexp.MustCompile(`(?i)(?:git\s+(?:checkout|switch)\s+(?:-b\s+)?|origin/)([A-Za-z0-9._/-]{3,80})`)
)

// SanitizeSkillName normalizes a raw skill title or slug into strict lowercase kebab-case
// matching the Agent Skills frontmatter specification ([a-z0-9-], <= 48 chars).
func SanitizeSkillName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	for _, pref := range []string{"feat:", "fix:", "chore:", "refactor:", "docs:", "test:", "skill:", "how to "} {
		s = strings.TrimPrefix(s, pref)
	}
	s = strings.TrimSpace(s)
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = strings.TrimRight(s[:48], "-")
	}
	if s == "" {
		return "reusable-workflow"
	}
	return s
}

// ScrubSkillText removes personal filesystem paths and scrubs credentials/PII so the
// exported SKILL.md is safe to commit to Git or share externally.
func ScrubSkillText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = homePathUnixRe.ReplaceAllString(s, "~/")
	s = homePathWinRe.ReplaceAllString(s, "~/")
	s = secretLeakRe.ReplaceAllString(s, "$SECRET_TOKEN")
	s = contract.CleanMultilineTextPII(s, 8000, true)
	return strings.TrimSpace(s)
}

func scrubOneLine(raw string, maxRunes int) string {
	s := ScrubSkillText(raw)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.Join(strings.Fields(s), " ")
	return clipText(s, maxRunes)
}

func clipText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

type cmdRecord struct {
	sessionID string
	command   string
	cwd       string
	exitCode  int
	hasExit   bool
	note      string
}

type skillSignals struct {
	primaryTitle     string
	goalPrompts      []string
	corrections      []string
	repos            []string
	branches         []string
	harnesses        []string
	models           []string
	editedFiles      []string
	workflowCommands []cmdRecord
	verifyCommands   []cmdRecord
	failedCommands   []cmdRecord
	toolErrors       []string
	sourceSessions   []SkillSourceSession
	totalRuns        int
	totalSteps       int
}

func isVerificationCommand(cmd string) bool {
	low := strings.ToLower(strings.TrimSpace(cmd))
	for _, tok := range []string{
		"go test", "npm test", "npm run test", "npm run build", "npm run lint", "npm run check",
		"pnpm test", "pnpm build", "yarn test", "yarn build", "pytest", "python -m unittest",
		"cargo test", "cargo check", "cargo clippy", "mvn test", "gradle test", "rspec",
		"jest", "vitest", "playwright test", "cypress run", "tsc --noemit", "eslint", "golangci-lint",
		"ruff check", "mypy", "make test", "make check", "make build",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func isNoiseCommand(cmd string) bool {
	low := strings.ToLower(strings.TrimSpace(cmd))
	if low == "" {
		return true
	}
	for _, exact := range []string{"ls", "ls -la", "pwd", "git status", "git diff", "git log", "whoami", "env", "clear"} {
		if low == exact {
			return true
		}
	}
	return len(low) < 4
}

func isWriteTool(toolName string) bool {
	low := strings.ToLower(strings.TrimSpace(toolName))
	for _, tok := range []string{"edit", "write", "replace", "patch", "create", "multi_replace", "str_replace", "save"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func normalizeRepoRelativePath(p, workspace string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if ws := strings.TrimRight(strings.TrimSpace(workspace), "/"); ws != "" && strings.HasPrefix(p, ws+"/") {
		p = strings.TrimPrefix(p, ws+"/")
	}
	p = ScrubSkillText(p)
	if strings.HasPrefix(p, "~/") {
		parts := strings.Split(p, "/")
		if len(parts) > 3 {
			return strings.Join(parts[len(parts)-3:], "/")
		}
	}
	return strings.TrimPrefix(p, "./")
}

func parameterizeCommand(cmd string, branches []string) string {
	clean := ScrubSkillText(cmd)
	for _, br := range branches {
		br = strings.TrimSpace(br)
		if br == "" || br == "main" || br == "master" || br == "develop" || br == "HEAD" {
			continue
		}
		if strings.Contains(clean, br) {
			clean = strings.ReplaceAll(clean, br, "<branch-name>")
		}
	}
	return clipText(clean, 240)
}

func extractSkillSignals(snaps []marketplace.SessionSnapshotV1) skillSignals {
	var sig skillSignals
	seenRepo := map[string]bool{}
	seenBranch := map[string]bool{}
	seenHarness := map[string]bool{}
	seenModel := map[string]bool{}
	seenFile := map[string]bool{}
	seenVerify := map[string]bool{}
	seenWorkflow := map[string]bool{}
	seenErr := map[string]bool{}

	for _, snap := range snaps {
		if sig.primaryTitle == "" && strings.TrimSpace(snap.Title) != "" {
			sig.primaryTitle = scrubOneLine(snap.Title, 110)
		}
		if r := strings.TrimSpace(snap.GitRepo); r != "" && !seenRepo[r] {
			seenRepo[r] = true
			sig.repos = append(sig.repos, r)
		}
		if b := strings.TrimSpace(snap.GitBranch); b != "" && !seenBranch[b] {
			seenBranch[b] = true
			sig.branches = append(sig.branches, b)
		}
		if h := strings.TrimSpace(snap.Harness); h != "" && !seenHarness[strings.ToLower(h)] {
			seenHarness[strings.ToLower(h)] = true
			sig.harnesses = append(sig.harnesses, h)
		}
		if m := strings.TrimSpace(snap.Model); m != "" && !seenModel[strings.ToLower(m)] {
			seenModel[strings.ToLower(m)] = true
			sig.models = append(sig.models, m)
		}

		sig.totalRuns += snap.RunCount
		sig.totalSteps += snap.StepCount
		sig.sourceSessions = append(sig.sourceSessions, SkillSourceSession{
			SessionID:   snap.SessionID,
			Title:       nonEmpty(scrubOneLine(snap.Title, 100), snap.SessionID),
			GitRepo:     snap.GitRepo,
			GitBranch:   snap.GitBranch,
			Harness:     snap.Harness,
			Model:       snap.Model,
			RunCount:    snap.RunCount,
			StepCount:   snap.StepCount,
			SessionHref: "/app/sessions/" + snap.SessionID,
		})

		fgTurn := 0
		for _, r := range snap.Runs {
			if r.Harness != "" && !seenHarness[strings.ToLower(r.Harness)] {
				seenHarness[strings.ToLower(r.Harness)] = true
				sig.harnesses = append(sig.harnesses, r.Harness)
			}
			if r.GitRepo != "" && !seenRepo[r.GitRepo] {
				seenRepo[r.GitRepo] = true
				sig.repos = append(sig.repos, r.GitRepo)
			}
			if r.GitBranch != "" && !seenBranch[r.GitBranch] {
				seenBranch[r.GitBranch] = true
				sig.branches = append(sig.branches, r.GitBranch)
			}

			ws := nonEmpty(r.Workspace, snap.Workspace)
			if p := scrubOneLine(r.Prompt, 360); p != "" && !r.IsBackground {
				fgTurn++
				if fgTurn == 1 {
					if len(sig.goalPrompts) < 8 {
						sig.goalPrompts = append(sig.goalPrompts, p)
					}
				} else {
					if len(sig.corrections) < 12 {
						sig.corrections = append(sig.corrections, p)
					}
				}
			}

			for _, te := range r.Traces {
				if isWriteTool(te.ToolName) {
					for _, m := range filePathArgRe.FindAllStringSubmatch(te.Args, 4) {
						if len(m) > 1 {
							rel := normalizeRepoRelativePath(m[1], ws)
							if rel != "" && !seenFile[rel] && len(sig.editedFiles) < 24 {
								seenFile[rel] = true
								sig.editedFiles = append(sig.editedFiles, rel)
							}
						}
					}
				}
				if strings.EqualFold(te.Status, "error") && strings.TrimSpace(te.Result) != "" {
					errTxt := scrubOneLine(te.Result, 180)
					if errTxt != "" && !seenErr[errTxt] && len(sig.toolErrors) < 8 {
						seenErr[errTxt] = true
						sig.toolErrors = append(sig.toolErrors, errTxt)
					}
				}
			}

			for _, c := range r.Commands {
				cmd := strings.TrimSpace(c.Command)
				if isNoiseCommand(cmd) {
					continue
				}
				rec := cmdRecord{
					sessionID: snap.SessionID,
					command:   parameterizeCommand(cmd, sig.branches),
					cwd:       normalizeRepoRelativePath(c.Cwd, ws),
					note:      scrubOneLine(c.Note, 140),
				}
				if c.ExitCode != nil {
					rec.exitCode = *c.ExitCode
					rec.hasExit = true
				}
				if rec.hasExit && rec.exitCode != 0 {
					if len(sig.failedCommands) < 10 {
						sig.failedCommands = append(sig.failedCommands, rec)
					}
					continue
				}
				if isVerificationCommand(rec.command) {
					if !seenVerify[rec.command] && len(sig.verifyCommands) < 8 {
						seenVerify[rec.command] = true
						sig.verifyCommands = append(sig.verifyCommands, rec)
					}
				} else {
					if !seenWorkflow[rec.command] && len(sig.workflowCommands) < 10 {
						seenWorkflow[rec.command] = true
						sig.workflowCommands = append(sig.workflowCommands, rec)
					}
				}
			}
		}
	}
	return sig
}

func cleanSkillDisplayTitle(raw, customFocus string, sessionCount int) string {
	base := scrubOneLine(customFocus, 72)
	if base == "" {
		base = scrubOneLine(raw, 72)
	}
	if base == "" {
		if sessionCount > 1 {
			return "Combined Multi-Session Workflow Skill"
		}
		return "Reusable Session Workflow Skill"
	}
	low := strings.ToLower(base)
	for _, pref := range []string{"feat:", "fix:", "chore:", "refactor:", "docs:", "test:"} {
		if strings.HasPrefix(low, pref) {
			rest := strings.TrimSpace(base[len(pref):])
			if rest != "" {
				base = strings.ToUpper(rest[:1]) + rest[1:]
			}
			break
		}
	}
	return base
}

func commonDirectories(files []string) []string {
	dirCounts := map[string]int{}
	for _, f := range files {
		d := filepath.Dir(f)
		if d == "." || d == "/" || d == "" {
			continue
		}
		dirCounts[d]++
	}
	type kv struct {
		dir   string
		count int
	}
	var list []kv
	for d, c := range dirCounts {
		list = append(list, kv{dir: d, count: c})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].dir < list[j].dir
	})
	var out []string
	for _, item := range list {
		out = append(out, item.dir)
		if len(out) >= 4 {
			break
		}
	}
	return out
}

func buildDeterministicSkill(snaps []marketplace.SessionSnapshotV1, opts GenerateOptions) StructuredSkill {
	sig := extractSkillSignals(snaps)
	focus := scrubOneLine(opts.CustomFocus, 200)
	title := cleanSkillDisplayTitle(sig.primaryTitle, focus, len(snaps))
	skillName := SanitizeSkillName(title)

	// Decide recommended scope: repository vs global.
	scope := ScopeRepository
	scopeReason := "Tied to repository-specific files, test suites, or conventions—commit under the repo's skills folder so teammates share it via Git."
	if len(sig.editedFiles) == 0 && len(sig.repos) == 0 {
		scope = ScopeGlobal
		scopeReason = "Applies across projects without repository-specific file paths—install globally in your user skills folder."
	}

	// Craft crisp third-person trigger description for YAML frontmatter.
	var descParts []string
	if len(snaps) > 1 {
		descParts = append(descParts, fmt.Sprintf("Execute the %s workflow distilled from %d verified coding sessions", title, len(snaps)))
	} else {
		descParts = append(descParts, fmt.Sprintf("Execute the %s workflow distilled from a verified coding session", title))
	}
	if len(sig.repos) > 0 {
		descParts = append(descParts, fmt.Sprintf("in %s", strings.Join(sig.repos[:minInt(len(sig.repos), 2)], " / ")))
	}
	if len(sig.verifyCommands) > 0 {
		descParts = append(descParts, fmt.Sprintf("including verification with `%s`", clipText(sig.verifyCommands[0].command, 60)))
	}
	description := strings.Join(descParts, " ") + ". Use when repeating this task, modifying the same components, or when the user invokes /" + skillName + "."
	description = scrubOneLine(description, 320)

	summary := description
	if focus != "" {
		summary = fmt.Sprintf("Focused on %s. %s", focus, description)
	}

	// When to use + trigger phrases.
	var whenToUse []string
	for i, gp := range sig.goalPrompts {
		whenToUse = append(whenToUse, fmt.Sprintf("When running a workflow similar to: %q", clipText(gp, 130)))
		if i >= 2 {
			break
		}
	}
	if focus != "" {
		whenToUse = append([]string{"When working on: " + focus}, whenToUse...)
	}
	if len(sig.editedFiles) > 0 {
		dirs := commonDirectories(sig.editedFiles)
		if len(dirs) > 0 {
			whenToUse = append(whenToUse, fmt.Sprintf("When editing files under `%s`", strings.Join(dirs, "`, `")))
		}
	}
	if len(whenToUse) == 0 {
		whenToUse = []string{
			fmt.Sprintf("When repeating the %s procedure in this workspace", title),
			fmt.Sprintf("When the user explicitly invokes `/%s`", skillName),
		}
	}

	triggerPhrases := []string{
		"/" + skillName,
		strings.ToLower(clipText(title, 60)),
	}
	if len(sig.repos) > 0 {
		triggerPhrases = append(triggerPhrases, "repeat "+strings.ToLower(sig.repos[0])+" workflow")
	}

	// Parameterized inputs & prerequisites.
	var params []SkillParameter
	if len(sig.repos) > 0 {
		params = append(params, SkillParameter{
			Name:        "<repo-root>",
			Description: "Root directory of the target repository (" + sig.repos[0] + ")",
			Example:     "$(git rev-parse --show-toplevel)",
			Required:    true,
		})
	}
	if len(sig.branches) > 0 {
		params = append(params, SkillParameter{
			Name:        "<target-branch>",
			Description: "Working Git branch for this change (never hardcode one-off session branches)",
			Example:     "feat/<short-slug>",
			Required:    false,
		})
	}
	if len(sig.editedFiles) > 0 {
		params = append(params, SkillParameter{
			Name:        "<target-files>",
			Description: "Files or modules to update following the verified pattern below",
			Example:     sig.editedFiles[0],
			Required:    true,
		})
	}
	if len(params) == 0 {
		params = append(params, SkillParameter{
			Name:        "<workspace>",
			Description: "Target project directory where this skill runs",
			Example:     ".",
			Required:    true,
		})
	}

	// Build Golden-Path steps (imperative, concise, no retries/dead ends).
	var steps []SkillStep
	stepNum := 1

	// Step 1: Preflight / locate context.
	preflightFiles := sig.editedFiles
	if len(preflightFiles) > 5 {
		preflightFiles = preflightFiles[:5]
	}
	preflightInstr := "Confirm you are at `<repo-root>` on a clean `<target-branch>` and inspect the existing implementation before editing."
	if len(preflightFiles) > 0 {
		preflightInstr = fmt.Sprintf("Inspect the primary reference files (`%s`) before making changes so edits match existing patterns and conventions.", strings.Join(preflightFiles, "`, `"))
	}
	steps = append(steps, SkillStep{
		StepNumber:     stepNum,
		Title:          "Confirm workspace context & reference files",
		Instruction:    preflightInstr,
		Files:          preflightFiles,
		ExpectedResult: "Baseline files and conventions are verified before applying edits.",
	})
	stepNum++

	// Step(s) from workflow commands (non-test setup / generation / migration commands).
	for i, wc := range sig.workflowCommands {
		if i >= 3 {
			break
		}
		steps = append(steps, SkillStep{
			StepNumber:     stepNum,
			Title:          fmt.Sprintf("Run workflow step: %s", clipText(wc.command, 48)),
			Instruction:    "Execute the verified command from the golden path (adjusting placeholders for your task).",
			Command:        wc.command,
			ExpectedResult: "Command exits with status 0 without errors.",
			SourceSession:  wc.sessionID,
		})
		stepNum++
	}

	// Step from edited files grouped by role / directory.
	if len(sig.editedFiles) > 0 {
		var codeFiles, testFiles []string
		for _, f := range sig.editedFiles {
			low := strings.ToLower(f)
			if strings.Contains(low, "_test.") || strings.Contains(low, ".test.") || strings.Contains(low, ".spec.") || strings.Contains(low, "/test/") {
				testFiles = append(testFiles, f)
			} else {
				codeFiles = append(codeFiles, f)
			}
		}
		if len(codeFiles) > 0 {
			slice := codeFiles
			if len(slice) > 8 {
				slice = slice[:8]
			}
			steps = append(steps, SkillStep{
				StepNumber:     stepNum,
				Title:          "Apply core implementation changes",
				Instruction:    fmt.Sprintf("Update the core modules (`%s`) keeping changes scoped strictly to the requested workflow and preserving existing API/schema contracts.", strings.Join(slice, "`, `")),
				Files:          slice,
				ExpectedResult: "Implementation changes compile cleanly with no unrelated modifications.",
			})
			stepNum++
		}
		if len(testFiles) > 0 {
			slice := testFiles
			if len(slice) > 6 {
				slice = slice[:6]
			}
			steps = append(steps, SkillStep{
				StepNumber:     stepNum,
				Title:          "Add or update automated tests",
				Instruction:    fmt.Sprintf("Cover new behavior and regressions in `%s` so future runs verify the golden path deterministically.", strings.Join(slice, "`, `")),
				Files:          slice,
				ExpectedResult: "All new and existing test cases pass.",
			})
			stepNum++
		}
	}

	// Final verification step.
	if len(sig.verifyCommands) > 0 {
		var cmds []string
		for i, vc := range sig.verifyCommands {
			if i >= 3 {
				break
			}
			cmds = append(cmds, vc.command)
		}
		steps = append(steps, SkillStep{
			StepNumber:     stepNum,
			Title:          "Verify with passing build & test suite",
			Instruction:    "Run the verified validation commands below and confirm every check passes with exit code 0 before finishing.",
			Command:        strings.Join(cmds, "\n"),
			ExpectedResult: "All verification checks exit 0 with zero regressions.",
		})
		stepNum++
	} else {
		steps = append(steps, SkillStep{
			StepNumber:     stepNum,
			Title:          "Verify end-to-end outcome",
			Instruction:    "Run the project's test and build suite and inspect `git diff` to confirm all changes match requirements with no leftover debug artifacts.",
			Command:        "git status && git diff --stat",
			ExpectedResult: "Clean diff and green verification before completion.",
		})
		stepNum++
	}

	// Build Guardrails from user corrections (turns 2+) + universal hygiene guardrails.
	var guardrails []SkillGuardrail
	for i, corr := range sig.corrections {
		if i >= 5 {
			break
		}
		guardrails = append(guardrails, SkillGuardrail{
			Title:     fmt.Sprintf("Follow-up steer #%d", i+1),
			Rule:      corr,
			Rationale: "Captured directly from mid-session human guidance so future runs get this right on the first pass.",
			Severity:  "high",
			Origin:    "user_correction",
		})
	}
	guardrails = append(guardrails, SkillGuardrail{
		Title:     "Keep secrets & personal paths out of artifacts",
		Rule:      "Never hardcode API tokens, cookies, credentials, or personal home paths (`/Users/<name>/...`); always reference environment variables or `<repo-root>`.",
		Rationale: "Prevents credential leaks and ensures the skill stays portable across every developer machine and CI environment.",
		Severity:  "critical",
		Origin:    "safety",
	})
	if len(sig.verifyCommands) > 0 {
		guardrails = append(guardrails, SkillGuardrail{
			Title:     "Do not skip verification checks",
			Rule:      fmt.Sprintf("Always run `%s` and confirm exit code 0 before reporting completion.", clipText(sig.verifyCommands[0].command, 90)),
			Rationale: "Grounded in the exact command that validated the source session(s).",
			Severity:  "high",
			Origin:    "convention",
		})
	}

	// Build Troubleshooting from failed commands & tool errors paired with fixes.
	var troubleshooting []SkillTroubleshoot
	for i, fc := range sig.failedCommands {
		if i >= 5 {
			break
		}
		fix := "Inspect command output, resolve missing prerequisites or failing assertions, and re-run until exit code 0."
		if len(sig.verifyCommands) > 0 {
			fix = fmt.Sprintf("Apply the corrective edit and re-verify with `%s` (confirmed passing in the session).", clipText(sig.verifyCommands[0].command, 90))
		}
		cause := fmt.Sprintf("Command exited with code %d during session execution.", fc.exitCode)
		if fc.note != "" {
			cause = fc.note
		}
		troubleshooting = append(troubleshooting, SkillTroubleshoot{
			Symptom:    fmt.Sprintf("`%s` fails (exit %d)", clipText(fc.command, 70), fc.exitCode),
			Cause:      cause,
			Resolution: fix,
			Command:    fc.command,
		})
	}
	for i, te := range sig.toolErrors {
		if len(troubleshooting) >= 6 || i >= 3 {
			break
		}
		troubleshooting = append(troubleshooting, SkillTroubleshoot{
			Symptom:    clipText(te, 110),
			Cause:      "Encountered during tool execution in the source session(s).",
			Resolution: "Verify file paths, permissions, and preconditions before retrying the step.",
		})
	}

	// Build Verification Checklist.
	var verification []SkillVerification
	for i, vc := range sig.verifyCommands {
		if i >= 5 {
			break
		}
		verification = append(verification, SkillVerification{
			Check:    fmt.Sprintf("Verification command #%d passes", i+1),
			Command:  vc.command,
			Expected: "Exit code 0 with all checks green",
			Verified: true,
		})
	}
	if len(verification) == 0 {
		verification = append(verification, SkillVerification{
			Check:    "Review git diff and run workspace test suite",
			Command:  "git diff --stat",
			Expected: "Only intended files changed and tests pass",
			Verified: false,
		})
	}

	detectedHarness := ""
	if len(sig.harnesses) > 0 {
		detectedHarness = sig.harnesses[0]
	}

	sk := StructuredSkill{
		SkillName:        skillName,
		Title:            title,
		Description:      description,
		Summary:          summary,
		RecommendedScope: scope,
		ScopeReason:      scopeReason,
		CustomFocus:      focus,
		WhenToUse:        whenToUse,
		TriggerPhrases:   triggerPhrases,
		Parameters:       params,
		Steps:            steps,
		Guardrails:       guardrails,
		Troubleshooting:  troubleshooting,
		Verification:     verification,
		SourceSessions:   sig.sourceSessions,
		DetectedHarness:  detectedHarness,
	}
	return finalizeStructuredSkill(sk)
}

func yamlSingleLine(s string) string {
	s = scrubOneLine(s, 360)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// RenderSkillMarkdown formats StructuredSkill as a standalone, clean, valid SKILL.md
// ready to copy or download directly into any coding-agent harness.
func RenderSkillMarkdown(sk StructuredSkill) string {
	name := SanitizeSkillName(nonEmpty(sk.SkillName, sk.Title))
	desc := scrubOneLine(nonEmpty(sk.Description, sk.Summary), 360)
	if desc == "" {
		desc = "Reusable workflow skill distilled from verified 23step coding sessions."
	}

	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", name)
	fmt.Fprintf(&b, "description: %s\n", yamlSingleLine(desc))
	b.WriteString("---\n\n")

	fmt.Fprintf(&b, "# %s\n\n", nonEmpty(ScrubSkillText(sk.Title), name))
	if sum := ScrubSkillText(sk.Summary); sum != "" {
		fmt.Fprintf(&b, "%s\n\n", sum)
	}

	if len(sk.WhenToUse) > 0 {
		b.WriteString("## When to Use\n\n")
		for _, w := range sk.WhenToUse {
			if clean := ScrubSkillText(w); clean != "" {
				fmt.Fprintf(&b, "- %s\n", clean)
			}
		}
		b.WriteString("\n")
	}

	if len(sk.Parameters) > 0 {
		b.WriteString("## Prerequisites & Inputs\n\n")
		b.WriteString("| Input | Required | Description | Example |\n")
		b.WriteString("| --- | --- | --- | --- |\n")
		for _, p := range sk.Parameters {
			req := "Optional"
			if p.Required {
				req = "Required"
			}
			ex := ScrubSkillText(p.Example)
			if ex == "" {
				ex = "—"
			} else {
				ex = "`" + strings.ReplaceAll(ex, "|", "\\|") + "`"
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n",
				strings.ReplaceAll(ScrubSkillText(p.Name), "|", "\\|"),
				req,
				strings.ReplaceAll(ScrubSkillText(p.Description), "|", "\\|"),
				ex,
			)
		}
		b.WriteString("\n")
	}

	if len(sk.Steps) > 0 {
		b.WriteString("## Step-by-Step Procedure\n\n")
		for i, st := range sk.Steps {
			num := st.StepNumber
			if num <= 0 {
				num = i + 1
			}
			fmt.Fprintf(&b, "### %d. %s\n\n", num, nonEmpty(ScrubSkillText(st.Title), fmt.Sprintf("Step %d", num)))
			if instr := ScrubSkillText(st.Instruction); instr != "" {
				fmt.Fprintf(&b, "%s\n\n", instr)
			}
			if len(st.Files) > 0 {
				var cleanFiles []string
				for _, f := range st.Files {
					if cf := ScrubSkillText(f); cf != "" {
						cleanFiles = append(cleanFiles, "`"+cf+"`")
					}
				}
				if len(cleanFiles) > 0 {
					fmt.Fprintf(&b, "- **Files:** %s\n\n", strings.Join(cleanFiles, ", "))
				}
			}
			if cmd := ScrubSkillText(st.Command); cmd != "" {
				fmt.Fprintf(&b, "```bash\n%s\n```\n\n", cmd)
			}
			if exp := ScrubSkillText(st.ExpectedResult); exp != "" {
				fmt.Fprintf(&b, "> **Expected outcome:** %s\n\n", exp)
			}
		}
	}

	if len(sk.Guardrails) > 0 {
		b.WriteString("## Guardrails & Conventions\n\n")
		for _, g := range sk.Guardrails {
			title := ScrubSkillText(g.Title)
			rule := ScrubSkillText(g.Rule)
			if rule == "" {
				continue
			}
			if title != "" {
				fmt.Fprintf(&b, "- **%s:** %s", title, rule)
			} else {
				fmt.Fprintf(&b, "- %s", rule)
			}
			if rat := ScrubSkillText(g.Rationale); rat != "" {
				fmt.Fprintf(&b, " *(%s)*", rat)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	if len(sk.Troubleshooting) > 0 {
		b.WriteString("## Troubleshooting & Known Pitfalls\n\n")
		b.WriteString("| Symptom | Cause | Verified Fix |\n")
		b.WriteString("| --- | --- | --- |\n")
		for _, tr := range sk.Troubleshooting {
			fmt.Fprintf(&b, "| %s | %s | %s |\n",
				strings.ReplaceAll(ScrubSkillText(tr.Symptom), "|", "\\|"),
				strings.ReplaceAll(ScrubSkillText(tr.Cause), "|", "\\|"),
				strings.ReplaceAll(ScrubSkillText(tr.Resolution), "|", "\\|"),
			)
		}
		b.WriteString("\n")
	}

	if len(sk.Verification) > 0 {
		b.WriteString("## Verification Checklist\n\n")
		for _, v := range sk.Verification {
			line := ScrubSkillText(v.Check)
			if cmd := ScrubSkillText(v.Command); cmd != "" {
				line += fmt.Sprintf(" (`%s`)", cmd)
			}
			if exp := ScrubSkillText(v.Expected); exp != "" {
				line += " — " + exp
			}
			fmt.Fprintf(&b, "- [ ] %s\n", line)
		}
		b.WriteString("\n")
	}

	return strings.TrimSpace(b.String()) + "\n"
}

// EvaluateSkillHygiene validates frontmatter, secret/path hygiene, actionability, and
// conciseness, returning a calibrated 0-100 quality score, verdict, and checklist.
func EvaluateSkillHygiene(sk StructuredSkill, md string) (score int, verdict string, verdictReason string, checks []SkillHygieneCheck) {
	score = 50
	hasName := SanitizeSkillName(sk.SkillName) == sk.SkillName && sk.SkillName != ""
	if hasName {
		score += 10
		checks = append(checks, SkillHygieneCheck{ID: "frontmatter-name", Label: "Valid kebab-case skill name", Status: "pass", Detail: "Frontmatter name `" + sk.SkillName + "` matches cross-harness skill naming rules."})
	} else {
		checks = append(checks, SkillHygieneCheck{ID: "frontmatter-name", Label: "Valid kebab-case skill name", Status: "warn", Detail: "Skill name was normalized to kebab-case for compatibility."})
	}

	hasDesc := len(strings.TrimSpace(sk.Description)) >= 30
	if hasDesc {
		score += 10
		checks = append(checks, SkillHygieneCheck{ID: "trigger-desc", Label: "Actionable trigger description", Status: "pass", Detail: "Includes what the skill automates and when harnesses should activate it."})
	} else {
		checks = append(checks, SkillHygieneCheck{ID: "trigger-desc", Label: "Actionable trigger description", Status: "warn", Detail: "Description is short; consider adding more natural user trigger phrases."})
	}

	hasSteps := len(sk.Steps) >= 2
	if hasSteps {
		score += 10
		checks = append(checks, SkillHygieneCheck{ID: "golden-path", Label: "Imperative golden-path steps", Status: "pass", Detail: fmt.Sprintf("%d concise steps distilled without raw chat clutter.", len(sk.Steps))})
	} else {
		checks = append(checks, SkillHygieneCheck{ID: "golden-path", Label: "Imperative golden-path steps", Status: "warn", Detail: "Limited step evidence captured; review steps before installing."})
	}

	hasVerify := false
	for _, v := range sk.Verification {
		if v.Verified || strings.TrimSpace(v.Command) != "" {
			hasVerify = true
			break
		}
	}
	if hasVerify {
		score += 10
		checks = append(checks, SkillHygieneCheck{ID: "verification", Label: "Concrete verification checks", Status: "pass", Detail: fmt.Sprintf("%d verification check(s) included.", len(sk.Verification))})
	} else {
		checks = append(checks, SkillHygieneCheck{ID: "verification", Label: "Concrete verification checks", Status: "warn", Detail: "Add a repo test or lint command to verify future runs."})
	}

	noPersonalPaths := !homePathUnixRe.MatchString(md) && !homePathWinRe.MatchString(md)
	noSecrets := !secretLeakRe.MatchString(md)
	if noPersonalPaths && noSecrets {
		score += 10
		checks = append(checks, SkillHygieneCheck{ID: "hygiene", Label: "Zero secrets & personal paths", Status: "pass", Detail: "Scrubbed for tokens, credentials, and hardcoded user home paths."})
	} else {
		score -= 10
		checks = append(checks, SkillHygieneCheck{ID: "hygiene", Label: "Zero secrets & personal paths", Status: "warn", Detail: "Review exported SKILL.md for remaining path or token patterns before committing."})
	}

	lineCount := strings.Count(md, "\n") + 1
	if lineCount <= 260 {
		checks = append(checks, SkillHygieneCheck{ID: "concise", Label: "Concise progressive disclosure", Status: "pass", Detail: fmt.Sprintf("%d lines (fits comfortably under the 250-line skill budget).", lineCount)})
	} else {
		score -= 5
		checks = append(checks, SkillHygieneCheck{ID: "concise", Label: "Concise progressive disclosure", Status: "warn", Detail: fmt.Sprintf("%d lines; consider moving bulky reference tables to references/.", lineCount)})
	}

	if score > 100 {
		score = 100
	}
	if score < 25 {
		score = 25
	}

	switch {
	case score >= 85 && noSecrets && noPersonalPaths:
		verdict = VerdictReadyToInstall
		verdictReason = "Valid YAML frontmatter, distilled golden-path steps, guardrails, and verified checks—ready to drop into any harness."
	case sk.RecommendedScope == ScopeRepository && score >= 70:
		verdict = VerdictRepoScoped
		verdictReason = "Ready for repository installation (`.agents/skills/` or harness folder); verify repo-specific placeholders before committing."
	default:
		verdict = VerdictNeedsReview
		verdictReason = "Draft skill extracted—review placeholders and add a concrete verification command before sharing widely."
	}
	return score, verdict, verdictReason, checks
}

func finalizeStructuredSkill(sk StructuredSkill) StructuredSkill {
	sk.SkillName = SanitizeSkillName(nonEmpty(sk.SkillName, sk.Title))
	sk.Title = nonEmpty(ScrubSkillText(sk.Title), sk.SkillName)
	sk.Description = scrubOneLine(nonEmpty(sk.Description, sk.Summary), 360)
	sk.Summary = ScrubSkillText(nonEmpty(sk.Summary, sk.Description))
	if sk.RecommendedScope != ScopeGlobal {
		sk.RecommendedScope = ScopeRepository
	}
	for i := range sk.Steps {
		sk.Steps[i].StepNumber = i + 1
		sk.Steps[i].Title = ScrubSkillText(sk.Steps[i].Title)
		sk.Steps[i].Instruction = ScrubSkillText(sk.Steps[i].Instruction)
		sk.Steps[i].Command = ScrubSkillText(sk.Steps[i].Command)
		sk.Steps[i].ExpectedResult = ScrubSkillText(sk.Steps[i].ExpectedResult)
	}
	for i := range sk.Guardrails {
		sk.Guardrails[i].Title = ScrubSkillText(sk.Guardrails[i].Title)
		sk.Guardrails[i].Rule = ScrubSkillText(sk.Guardrails[i].Rule)
		sk.Guardrails[i].Rationale = ScrubSkillText(sk.Guardrails[i].Rationale)
	}
	for i := range sk.Troubleshooting {
		sk.Troubleshooting[i].Symptom = ScrubSkillText(sk.Troubleshooting[i].Symptom)
		sk.Troubleshooting[i].Cause = ScrubSkillText(sk.Troubleshooting[i].Cause)
		sk.Troubleshooting[i].Resolution = ScrubSkillText(sk.Troubleshooting[i].Resolution)
	}
	for i := range sk.Verification {
		sk.Verification[i].Check = ScrubSkillText(sk.Verification[i].Check)
		sk.Verification[i].Command = ScrubSkillText(sk.Verification[i].Command)
		sk.Verification[i].Expected = ScrubSkillText(sk.Verification[i].Expected)
	}

	md := RenderSkillMarkdown(sk)
	sk.LineCount = strings.Count(md, "\n") + 1
	score, verdict, reason, checks := EvaluateSkillHygiene(sk, md)
	sk.QualityScore = score
	sk.Verdict = verdict
	sk.VerdictReason = reason
	sk.HygieneChecks = checks

	sessLabel := "1 Session"
	if len(sk.SourceSessions) > 1 {
		sessLabel = fmt.Sprintf("%d Sessions", len(sk.SourceSessions))
	}
	scopeLabel := "Repository"
	if sk.RecommendedScope == ScopeGlobal {
		scopeLabel = "Global"
	}
	sk.KPIs = []SkillKPI{
		{
			Label:    "Skill Quality",
			Badge:    fmt.Sprintf("%d/100", sk.QualityScore),
			Headline: sk.Verdict,
			Detail:   fmt.Sprintf("%d lines · %s scope", sk.LineCount, scopeLabel),
			Severity: scoreSeverity(sk.QualityScore),
			JumpSec:  "sec-hygiene",
		},
		{
			Label:    "Golden Path",
			Badge:    fmt.Sprintf("%d steps", len(sk.Steps)),
			Headline: "Distilled Procedure",
			Detail:   "Synthesized from " + sessLabel,
			Severity: "verified",
			JumpSec:  "sec-steps",
		},
		{
			Label:    "Guardrails",
			Badge:    fmt.Sprintf("%d rules", len(sk.Guardrails)),
			Headline: "Steers & Safety",
			Detail:   fmt.Sprintf("%d pitfall(s) documented", len(sk.Troubleshooting)),
			Severity: "verified",
			JumpSec:  "sec-guardrails",
		},
		{
			Label:    "Verification",
			Badge:    fmt.Sprintf("%d checks", len(sk.Verification)),
			Headline: "Repeatable Proof",
			Detail:   "Installable across 8 harnesses",
			Severity: "verified",
			JumpSec:  "sec-install",
		},
	}
	return sk
}

func scoreSeverity(score int) string {
	switch {
	case score >= 85:
		return "verified"
	case score >= 65:
		return "low"
	default:
		return "medium"
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Generate synthesizes a reusable Agent Skill (StructuredSkill + standalone SKILL.md)
// from one or multiple completed 23step sessions.
func (g *Generator) Generate(ctx context.Context, snaps []marketplace.SessionSnapshotV1, opts GenerateOptions) (GenerationResult, error) {
	if len(snaps) == 0 {
		return GenerationResult{}, fmt.Errorf("at least one session snapshot is required")
	}
	if len(snaps) > MaxSourceSessions {
		snaps = snaps[:MaxSourceSessions]
	}

	baseline := buildDeterministicSkill(snaps, opts)
	baseMD := RenderSkillMarkdown(baseline)

	if strings.TrimSpace(g.cfg.ProjectID) == "" && strings.TrimSpace(g.cfg.Endpoint) == "" {
		return GenerationResult{
			Structured:  baseline,
			Markdown:    baseMD,
			VertexModel: g.cfg.Model + " (skilled-synthesizer)",
		}, nil
	}

	res, err := g.callVertexGemini(ctx, snaps, baseline, opts)
	if err != nil {
		return GenerationResult{
			Structured:  baseline,
			Markdown:    baseMD,
			VertexModel: g.cfg.Model + " (skilled-fallback)",
		}, nil
	}
	return res, nil
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snaps []marketplace.SessionSnapshotV1,
	baseline StructuredSkill,
	opts GenerateOptions,
) (GenerationResult, error) {
	isDeep := strings.EqualFold(strings.TrimSpace(opts.AnalysisDepth), "deep")
	model := g.cfg.Model
	if isDeep && strings.TrimSpace(g.cfg.DeepModel) != "" {
		model = strings.TrimSpace(g.cfg.DeepModel)
	}
	httpClient := g.cfg.HTTPClient
	if httpClient == nil {
		timeout := 75 * time.Second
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

	// Build compact cross-session evidence digest.
	type sessionDigest struct {
		SessionID string   `json:"session_id"`
		Title     string   `json:"title"`
		GitRepo   string   `json:"git_repo,omitempty"`
		Harness   string   `json:"harness,omitempty"`
		Prompts   []string `json:"prompts,omitempty"`
		Commands  []string `json:"commands,omitempty"`
		Failures  []string `json:"failures,omitempty"`
	}
	digests := make([]sessionDigest, 0, len(snaps))
	for _, sn := range snaps {
		sd := sessionDigest{
			SessionID: sn.SessionID,
			Title:     scrubOneLine(sn.Title, 100),
			GitRepo:   sn.GitRepo,
			Harness:   sn.Harness,
		}
		for _, r := range sn.Runs {
			if p := scrubOneLine(r.Prompt, 300); p != "" && !r.IsBackground && len(sd.Prompts) < 6 {
				sd.Prompts = append(sd.Prompts, p)
			}
			for _, c := range r.Commands {
				cmd := ScrubSkillText(c.Command)
				if cmd == "" {
					continue
				}
				if c.ExitCode != nil && *c.ExitCode != 0 {
					if len(sd.Failures) < 6 {
						sd.Failures = append(sd.Failures, fmt.Sprintf("[exit %d] %s", *c.ExitCode, clipText(cmd, 140)))
					}
				} else if len(sd.Commands) < 10 {
					sd.Commands = append(sd.Commands, clipText(cmd, 140))
				}
			}
		}
		digests = append(digests, sd)
	}

	payloadBytes, _ := json.Marshal(map[string]any{
		"custom_focus":  opts.CustomFocus,
		"session_count": len(snaps),
		"sessions":      digests,
		"baseline":      baseline,
	})

	sysPrompt := `You are Skilled, a reusable Agent Skill distillation engine built into 23step.
Using ONLY the provided 23step session evidence (never invent unrecorded files, flags, or commands), refine the StructuredSkill JSON into a crisp, portable, reusable Agent Skill (SKILL.md):
1. Golden Path Only: rewrite steps into imperative, clean, repeatable instructions—drop dead ends, typos, and retries.
2. Elevate Corrections & Failures: turn mid-session user corrections/preferences into explicit rules under guardrails[], and turn real failures + verified fixes into troubleshooting[].
3. Parameterize Session Specifics: replace one-off branches, ticket IDs, or personal paths with <placeholders> while keeping real invariants (flags, test commands, config paths).
4. Zero Secrets, Zero Personal Paths: never include tokens, cookies, API keys, or /Users/<name>/ paths.
5. Sharp YAML Frontmatter: skill_name MUST be strict lowercase kebab-case (<=48 chars); description MUST be third-person stating WHAT the skill does and WHEN to trigger it.
6. Keep source_sessions grounded from the baseline and return strict JSON matching StructuredSkill.`

	genCfg := map[string]any{
		"responseMimeType": "application/json",
		"maxOutputTokens":  6144,
	}
	if g.cfg.ThinkingLevel != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": g.cfg.ThinkingLevel}
	} else {
		genCfg["temperature"] = 0.2
	}

	reqPayload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]any{{"text": "23step Skilled Multi-Session Digest:\n" + string(payloadBytes)}},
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
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return GenerationResult{}, err
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return GenerationResult{}, fmt.Errorf("empty vertex response")
	}
	rawText := strings.TrimSpace(parsed.Candidates[0].Content.Parts[0].Text)
	rawText = strings.TrimPrefix(rawText, "```json")
	rawText = strings.TrimPrefix(rawText, "```")
	rawText = strings.TrimSuffix(rawText, "```")
	rawText = strings.TrimSpace(rawText)

	var aiSkill StructuredSkill
	if err := json.Unmarshal([]byte(rawText), &aiSkill); err != nil {
		return GenerationResult{}, err
	}

	// Merge AI refinements safely onto grounded baseline metadata.
	merged := baseline
	if strings.TrimSpace(aiSkill.SkillName) != "" {
		merged.SkillName = SanitizeSkillName(aiSkill.SkillName)
	}
	if strings.TrimSpace(aiSkill.Title) != "" {
		merged.Title = aiSkill.Title
	}
	if strings.TrimSpace(aiSkill.Description) != "" {
		merged.Description = aiSkill.Description
	}
	if strings.TrimSpace(aiSkill.Summary) != "" {
		merged.Summary = aiSkill.Summary
	}
	if aiSkill.RecommendedScope == ScopeGlobal || aiSkill.RecommendedScope == ScopeRepository {
		merged.RecommendedScope = aiSkill.RecommendedScope
	}
	if strings.TrimSpace(aiSkill.ScopeReason) != "" {
		merged.ScopeReason = aiSkill.ScopeReason
	}
	if len(aiSkill.WhenToUse) > 0 {
		merged.WhenToUse = aiSkill.WhenToUse
	}
	if len(aiSkill.TriggerPhrases) > 0 {
		merged.TriggerPhrases = aiSkill.TriggerPhrases
	}
	if len(aiSkill.Parameters) > 0 {
		merged.Parameters = aiSkill.Parameters
	}
	if len(aiSkill.Steps) > 0 {
		merged.Steps = aiSkill.Steps
	}
	if len(aiSkill.Guardrails) > 0 {
		merged.Guardrails = aiSkill.Guardrails
	}
	if len(aiSkill.Troubleshooting) > 0 {
		merged.Troubleshooting = aiSkill.Troubleshooting
	}
	if len(aiSkill.Verification) > 0 {
		merged.Verification = aiSkill.Verification
	}
	// Preserve deterministic ground-truth source sessions & detected harness.
	merged.SourceSessions = baseline.SourceSessions
	merged.DetectedHarness = baseline.DetectedHarness
	merged.CustomFocus = baseline.CustomFocus

	finalized := finalizeStructuredSkill(merged)
	md := RenderSkillMarkdown(finalized)
	return GenerationResult{
		Structured:   finalized,
		Markdown:     md,
		VertexModel:  model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: parsed.UsageMetadata.CandidatesTokenCount,
	}, nil
}
