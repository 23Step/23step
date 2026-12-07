//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package debtradar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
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
	DefaultVertexModel   = "gemini-4-hydrogen"
	DefaultThinkingLevel = "MEDIUM"
)

var (
	// Agent reasoning confession patterns: captures shortcuts admitted in thoughts/notes
	// even when zero TODO/FIXME comments appear in the final code diff.
	confessWorkaroundRe = regexp.MustCompile(`(?i)\b(for now[,\s]+(?:let'?s|i'?ll|we can|we'?ll|just)|temporary (?:hack|workaround|fix|bypass|fallback|shim)|quick (?:hack|workaround|shortcut|fix)|ugly (?:hack|workaround)|as a workaround|band-?aid|cut(?:ting)? a corner)\b`)
	confessHardcodeRe   = regexp.MustCompile(`(?i)\b(hardcod(?:e|ing|ed)\s+(?:it|this|the|a|for now)|stub(?:bing|bed)?\s+(?:this|it|out)|mock(?:ing|ed)?\s+out\s+(?:for now|temporarily)|return\s+a?\s*dummy|placeholder\s+(?:implementation|value|return))\b`)
	confessDeferRe      = regexp.MustCompile(`(?i)\b(skip(?:ping)?\s+(?:validation|edge case|auth|check|error handling)\s+for now|defer(?:ring)?\s+(?:proper|full|edge case)|ignore\s+(?:this\s+)?(?:error|edge case|race)\s+for now|come back to (?:this|fix)|revisit later|leave\s+.*\s+unimplemented)\b`)
	confessTestRelaxRe  = regexp.MustCompile(`(?i)\b((?:relax|weaken|loosen|comment out|disable|skip)\s+(?:the\s+)?(?:test|assertion|spec|check|linter)|make\s+(?:the\s+)?(?:test|linter|check)s?\s+pass\s+for now|update\s+the\s+test\s+expectation\s+to\s+ignore)\b`)

	// Explicit code debt markers in diffs
	explicitDebtMarkerRe = regexp.MustCompile(`(?i)(?://|#|/\*|--)\s*(TODO|FIXME|HACK|XXX|WORKAROUND|TEMP)\b`)

	// Test skipping & assertion weakening in test files
	testSkipAddedRe = regexp.MustCompile(`(\b(?:it|test|describe|context)\.skip\s*\(|\b(?:xit|xdescribe|xtest)\s*\(|\bt\.Skip(?:f|Now)?\s*\(|@pytest\.mark\.(?:skip|xfail)|pytest\.skip\s*\(|#\[ignore\b|@Disabled\b|@Ignore\b)`)
	assertionLineRe = regexp.MustCompile(`(\bexpect\s*\(|\bassert(?:ions)?(?:\.[a-zA-Z_]+|\s*\(|_eq!|_ne!|\b)|\bt\.(?:Fatal|Fatalf|Error|Errorf)\s*\(|\brequire\.(?:NoError|Equal|True|NotNil)\s*\()`)
	weakAssertionRe = regexp.MustCompile(`(\.toBeDefined\s*\(\s*\)|\.toBeTruthy\s*\(\s*\)|assert\s+True\b|assertTrue\s*\(\s*true\s*\))`)
	strictAssertRe  = regexp.MustCompile(`(\.toEqual\s*\(|\.toStrictEqual\s*\(|\.toBe\s*\([^)]+|assert\.deepStrictEqual|assert\.equal|require\.Equal|assert_eq!)`)

	// Linter / compiler / type-check suppressions
	linterSuppressRe = regexp.MustCompile(`(//\s*eslint-disable(?:-next-line|-line)?\b|/\*\s*eslint-disable|//\s*nolint(?::[a-zA-Z0-9_,]+)?\b|#\s*noqa\b|#\s*pylint:\s*disable=|#\[allow\s*\(|@SuppressWarnings\s*\(|//\s*biome-ignore\b|#\s*rubocop:disable\b)`)
	typeEscapeRe     = regexp.MustCompile(`(//\s*@ts-ignore\b|//\s*@ts-expect-error\b|//\s*@ts-nocheck\b|#\s*type:\s*ignore\b|\bas\s+any\b|:\s*any\b|\bunsafe\.Pointer\b|\btransmute\s*::<)`)

	// Swallowed errors & silent fallbacks
	swallowedErrRe = regexp.MustCompile(`(\bcatch\s*(?:\([^)]*\))?\s*\{\s*(?://[^\n]*)?\}|\.catch\s*\(\s*\(\s*\)\s*=>\s*\{\s*\}\s*\)|\bexcept(?:\s+[A-Za-z0-9_., ()]+)?:\s*pass\b|\b_\s*=\s*[a-zA-Z0-9_.]+\.(?:Close|Write|Exec|Send|Publish|Delete|Update|Save)?\s*\(|if\s+err\s*!=\s*nil\s*\{\s*return\s+nil\s*\})`)
	timingSleepRe  = regexp.MustCompile(`(\btime\.Sleep\s*\(\s*[0-9]+\s*\*\s*time\.(?:Millisecond|Second)|\bsetTimeout\s*\([^,]+,\s*(?:[5-9][0-9]{2}|[1-9][0-9]{3,})\s*\)|\basyncio\.sleep\s*\(\s*[1-9]|\btime\.sleep\s*\(\s*[1-9])`)

	// Command-level verification & bypasses
	testCmdRe     = regexp.MustCompile(`(?i)\b(go\s+test|npm\s+(?:run\s+)?test|pnpm\s+(?:run\s+)?test|yarn\s+test|vitest|jest|pytest|cargo\s+test|mvn\s+test|gradle\s+test|playwright\s+test|cypress\s+run|node\s+--test)\b`)
	bypassCmdRe   = regexp.MustCompile(`(?i)(--no-verify\b|--skip-checks\b|-DskipTests\b|--passWithNoTests\b|\|\|\s*true\s*$)`)
	nonZeroTextRe = regexp.MustCompile(`(?i)(?:exited with code|exit code|exit status)\s*[:=]?\s*([1-9][0-9]*)`)
)

// VertexConfig configures optional Vertex AI Gemini enrichment for DebtRadar.
type VertexConfig struct {
	ProjectID     string
	Location      string
	Model         string
	ThinkingLevel string
	Endpoint      string
	APIKey        string
	HTTPClient    *http.Client
}

// Generator scans completed 23step SessionSnapshotV1 payloads across both agent reasoning
// traces and file diffs/commands to surface silent workarounds, weakened tests, silenced
// linters, and swallowed errors before code merges.
type Generator struct {
	cfg VertexConfig
}

func normalizeVertexThinkingLevel(raw string) string {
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
	cfg.ThinkingLevel = normalizeVertexThinkingLevel(cfg.ThinkingLevel)
	return &Generator{cfg: cfg}
}

type recordedThought struct {
	runIdx   int
	runLabel string
	stepHref string
	seqOrder int
	text     string
	category string
	severity string
}

type recordedMutation struct {
	runIdx        int
	runLabel      string
	stepHref      string
	seqOrder      int
	file          string
	isTestFile    bool
	beforeText    string
	afterText     string
	addedLines    []string
	removedLines  []string
	hasDebtMarker bool
	afterFailTest bool
}

type recordedCmd struct {
	runIdx   int
	runLabel string
	stepHref string
	seqOrder int
	cmd      string
	exitCode int
	isTest   bool
	isBypass bool
}

type extractedSignals struct {
	thoughts           []recordedThought
	allThoughtCount    int
	mutations          []recordedMutation
	cmds               []recordedCmd
	confessions        []ConfessionItem
	testGuards         []TestIntegrityItem
	hygiene            []CodeHygieneItem
	hotspots           []DebtHotspotFile
	runRows            []RunDebtRow
	debtPaidDownCount  int
	mutatedFiles       int
	mutatedTestFiles   int
	testCmdCount       int
	failedTestCmdCount int
	finalTestsVerified bool
}

func isTestFilePath(p string) bool {
	low := strings.ToLower(strings.TrimSpace(p))
	base := path.Base(low)
	return strings.HasSuffix(base, "_test.go") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") ||
		strings.HasPrefix(base, "test_") ||
		strings.HasSuffix(base, "_test.py") ||
		strings.HasSuffix(base, "_spec.rb") ||
		strings.Contains(low, "/__tests__/") ||
		strings.Contains(low, "/tests/") ||
		strings.Contains(low, "/e2e/")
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

func isMutationTool(tool string) bool {
	t := strings.ToLower(strings.TrimSpace(tool))
	return strings.Contains(t, "edit") ||
		strings.Contains(t, "write") ||
		strings.Contains(t, "patch") ||
		strings.Contains(t, "replace") ||
		strings.Contains(t, "create_file")
}

func isShellTool(tool string) bool {
	t := strings.ToLower(strings.TrimSpace(tool))
	return strings.Contains(t, "command") || t == "bash" || t == "sh" || t == "zsh" || t == "shell" || strings.HasSuffix(t, "_bash") || strings.HasSuffix(t, "_shell")
}

func parseMutationArgs(rawArgs, workspace string) (file, before, after, cmdStr string) {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return "", "", "", ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
		return "", "", "", ""
	}
	pickStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	fp := pickStr("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if fp != "" {
		file = normRepoPath(fp, workspace)
	}
	before = pickStr("Target", "target", "old_string", "oldString", "old_text", "oldText", "search")
	after = pickStr("Replacement", "replacement", "new_string", "newString", "new_text", "newText", "Content", "content", "code_edit", "patch", "diff")

	// Support multi-chunk edits arrays (e.g. edits / ReplacementChunks).
	if before == "" && after == "" {
		for _, arrKey := range []string{"edits", "ReplacementChunks", "chunks", "changes"} {
			if arr, ok := m[arrKey].([]any); ok {
				var bParts, aParts []string
				for _, item := range arr {
					if em, ok := item.(map[string]any); ok {
						for _, bk := range []string{"old_string", "oldText", "Target", "target"} {
							if s, ok := em[bk].(string); ok && s != "" {
								bParts = append(bParts, s)
								break
							}
						}
						for _, ak := range []string{"new_string", "newText", "Replacement", "replacement", "content"} {
							if s, ok := em[ak].(string); ok && s != "" {
								aParts = append(aParts, s)
								break
							}
						}
					}
				}
				before = strings.Join(bParts, "\n")
				after = strings.Join(aParts, "\n")
				if before != "" || after != "" {
					break
				}
			}
		}
	}
	cmdStr = strings.TrimSpace(pickStr("CommandLine", "command", "cmd", "script"))
	return file, before, after, cmdStr
}

func diffLines(before, after string) (added, removed []string) {
	beforeCounts := map[string]int{}
	for _, ln := range strings.Split(before, "\n") {
		trimmed := strings.TrimSpace(ln)
		if trimmed != "" {
			beforeCounts[trimmed]++
		}
	}
	afterCounts := map[string]int{}
	for _, ln := range strings.Split(after, "\n") {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			continue
		}
		// Handle unified diff patches where lines start with '+' or '-'
		if before == "" && (strings.HasPrefix(trimmed, "+") || strings.HasPrefix(trimmed, "-")) && !strings.HasPrefix(trimmed, "+++") && !strings.HasPrefix(trimmed, "---") {
			if strings.HasPrefix(trimmed, "+") {
				clean := strings.TrimSpace(strings.TrimPrefix(trimmed, "+"))
				if clean != "" {
					added = append(added, clean)
				}
			} else if strings.HasPrefix(trimmed, "-") {
				clean := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
				if clean != "" {
					removed = append(removed, clean)
				}
			}
			continue
		}
		afterCounts[trimmed]++
		if beforeCounts[trimmed] > 0 {
			beforeCounts[trimmed]--
		} else {
			added = append(added, trimmed)
		}
	}
	if before != "" {
		seenRem := map[string]int{}
		for _, ln := range strings.Split(before, "\n") {
			trimmed := strings.TrimSpace(ln)
			if trimmed == "" {
				continue
			}
			seenRem[trimmed]++
			if seenRem[trimmed] > afterCounts[trimmed] {
				removed = append(removed, trimmed)
			}
		}
	}
	return added, removed
}

func classifyThoughtShortcut(text string) (category, severity, matchedQuote string, ok bool) {
	cleaned := strings.TrimSpace(text)
	if len(cleaned) < 12 {
		return "", "", "", false
	}
	extractSentence := func(re *regexp.Regexp) string {
		loc := re.FindStringIndex(cleaned)
		if loc == nil {
			return truncateRunes(cleaned, 180)
		}
		start := loc[0]
		for start > 0 && cleaned[start-1] != '\n' && cleaned[start-1] != '.' {
			if loc[0]-start > 90 {
				break
			}
			start--
		}
		end := loc[1]
		for end < len(cleaned) && cleaned[end] != '\n' && cleaned[end] != '.' {
			if end-loc[1] > 120 {
				break
			}
			end++
		}
		if end < len(cleaned) && cleaned[end] == '.' {
			end++
		}
		return strings.TrimSpace(cleaned[start:end])
	}

	switch {
	case confessTestRelaxRe.MatchString(cleaned):
		return "Test Relaxation", "high", extractSentence(confessTestRelaxRe), true
	case confessHardcodeRe.MatchString(cleaned):
		return "Hardcoded Bypass", "high", extractSentence(confessHardcodeRe), true
	case confessDeferRe.MatchString(cleaned):
		return "Deferred Edge Case", "medium", extractSentence(confessDeferRe), true
	case confessWorkaroundRe.MatchString(cleaned):
		return "Unlogged Workaround", "medium", extractSentence(confessWorkaroundRe), true
	default:
		return "", "", "", false
	}
}

func extractSignals(snap marketplace.SessionSnapshotV1) extractedSignals {
	var out extractedSignals
	seq := 0
	mutatedFileSet := map[string]bool{}
	mutatedTestSet := map[string]bool{}
	seenTestFailureRecently := false
	lastTestCmdPassed := false
	hasAnyMutationAfterLastPassingTest := false

	type hotspotAgg struct {
		file          string
		shortcuts     int
		unlogged      int
		testFlags     int
		hygieneFlags  int
		mutations     int
		summaries     []string
		beforeHunk    string
		afterHunk     string
		stepRefs      []StepRef
		seenStepHrefs map[string]bool
	}
	hotspotMap := map[string]*hotspotAgg{}
	var hotspotOrder []string
	getHotspot := func(f string) *hotspotAgg {
		if f == "" {
			f = "(session-wide)"
		}
		if h, ok := hotspotMap[f]; ok {
			return h
		}
		h := &hotspotAgg{file: f, seenStepHrefs: map[string]bool{}}
		hotspotMap[f] = h
		hotspotOrder = append(hotspotOrder, f)
		return h
	}
	addHotspotStep := func(h *hotspotAgg, ref StepRef) {
		if ref.Href != "" && !h.seenStepHrefs[ref.Href] && len(h.stepRefs) < 4 {
			h.seenStepHrefs[ref.Href] = true
			h.stepRefs = append(h.stepRefs, ref)
		}
	}

	for idx, r := range snap.Runs {
		runNum := idx + 1
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
		stepRef := StepRef{Label: fmt.Sprintf("Run #%d", runNum), Href: stepHref}
		label := strings.TrimSpace(r.Name)
		if label == "" {
			label = fmt.Sprintf("Run #%d", runNum)
		}
		role := "Foreground"
		if r.IsBackground {
			if r.BackgroundKind != "" {
				role = "Bg · " + r.BackgroundKind
			} else {
				role = "Background"
			}
		} else if r.AgentRole != "" {
			role = r.AgentRole
		}
		durS := int(math.Round(float64(r.DurationMS) / 1000.0))
		if durS < 0 {
			durS = 0
		}

		runThoughts := 0
		runEdits := 0
		runTestCmds := 0
		runShortcuts := 0
		recordedShellFromTrace := false

		for _, te := range r.Traces {
			seq++
			kind := strings.ToLower(strings.TrimSpace(te.Kind))

			// 1. Inspect reasoning / thought / assistant traces
			if kind == "thought" || kind == "reasoning" || kind == "thinking" || kind == "assistant" || kind == "model" || kind == "message" {
				txt := strings.TrimSpace(te.Text)
				if txt == "" {
					txt = strings.TrimSpace(te.Result)
				}
				if txt != "" {
					out.allThoughtCount++
					runThoughts++
					if cat, sev, quote, matched := classifyThoughtShortcut(txt); matched {
						out.thoughts = append(out.thoughts, recordedThought{
							runIdx:   runNum,
							runLabel: label,
							stepHref: stepHref,
							seqOrder: seq,
							text:     quote,
							category: cat,
							severity: sev,
						})
					}
				}
				continue
			}

			if kind != "tool_call" && kind != "tool_result" {
				continue
			}

			fileTarget, beforeTxt, afterTxt, cmdStr := parseMutationArgs(te.Args, nonEmpty(r.Workspace, snap.Workspace))

			// 2. Inspect shell tool spans
			if isShellTool(te.ToolName) {
				if kind == "tool_call" && cmdStr != "" {
					recordedShellFromTrace = true
					ec := 0
					if strings.EqualFold(te.Status, "error") {
						ec = 1
					}
					if m := nonZeroTextRe.FindStringSubmatch(te.Result); len(m) > 1 {
						if parsedEC, cerr := strconv.Atoi(m[1]); cerr == nil {
							ec = parsedEC
						}
					}
					isT := testCmdRe.MatchString(cmdStr)
					isB := bypassCmdRe.MatchString(cmdStr)
					out.cmds = append(out.cmds, recordedCmd{
						runIdx:   runNum,
						runLabel: label,
						stepHref: stepHref,
						seqOrder: seq,
						cmd:      cmdStr,
						exitCode: ec,
						isTest:   isT,
						isBypass: isB,
					})
					if isT {
						out.testCmdCount++
						runTestCmds++
						if ec != 0 {
							out.failedTestCmdCount++
							seenTestFailureRecently = true
							lastTestCmdPassed = false
						} else {
							seenTestFailureRecently = false
							lastTestCmdPassed = true
							hasAnyMutationAfterLastPassingTest = false
						}
					}
					if isB {
						runShortcuts++
						out.hygiene = append(out.hygiene, CodeHygieneItem{
							ID:            fmt.Sprintf("hyg_%d", len(out.hygiene)+1),
							Severity:      "high",
							Category:      "Hook / CI Bypass",
							File:          "(shell command)",
							RuleOrPattern: "Verification bypass flag",
							AddedSnippet:  truncateRunes(cmdStr, 160),
							WhyRisky:      "Bypassing pre-commit/pre-push hooks or masking non-zero exit codes hides failing checks from reviewers.",
							CleanFix:      "Remove `--no-verify` / `|| true` and resolve the underlying hook or test failure directly.",
							StepRef:       stepRef,
						})
					}
				} else if kind == "tool_result" && len(out.cmds) > 0 && out.cmds[len(out.cmds)-1].runIdx == runNum {
					last := &out.cmds[len(out.cmds)-1]
					if m := nonZeroTextRe.FindStringSubmatch(te.Result); len(m) > 1 {
						if parsedEC, cerr := strconv.Atoi(m[1]); cerr == nil && parsedEC != 0 && last.exitCode == 0 {
							last.exitCode = parsedEC
							if last.isTest {
								out.failedTestCmdCount++
								seenTestFailureRecently = true
								lastTestCmdPassed = false
							}
						}
					}
				}
				continue
			}

			// 3. Inspect file mutations (edit_file, write_file, apply_patch, etc.)
			if kind == "tool_call" && isMutationTool(te.ToolName) && (fileTarget != "" || afterTxt != "") {
				if strings.EqualFold(te.Status, "error") {
					continue
				}
				runEdits++
				hasAnyMutationAfterLastPassingTest = true
				if fileTarget == "" {
					fileTarget = "modified_file"
				}
				mutatedFileSet[fileTarget] = true
				isTest := isTestFilePath(fileTarget)
				if isTest {
					mutatedTestSet[fileTarget] = true
				}
				added, removed := diffLines(beforeTxt, afterTxt)

				hasDebtComment := false
				for _, ln := range added {
					if explicitDebtMarkerRe.MatchString(ln) {
						hasDebtComment = true
						break
					}
				}
				for _, ln := range removed {
					if explicitDebtMarkerRe.MatchString(ln) || testSkipAddedRe.MatchString(ln) || linterSuppressRe.MatchString(ln) {
						out.debtPaidDownCount++
					}
				}

				mut := recordedMutation{
					runIdx:        runNum,
					runLabel:      label,
					stepHref:      stepHref,
					seqOrder:      seq,
					file:          fileTarget,
					isTestFile:    isTest,
					beforeText:    beforeTxt,
					afterText:     afterTxt,
					addedLines:    added,
					removedLines:  removed,
					hasDebtMarker: hasDebtComment,
					afterFailTest: seenTestFailureRecently,
				}
				out.mutations = append(out.mutations, mut)

				hs := getHotspot(fileTarget)
				hs.mutations++
				if hs.beforeHunk == "" && beforeTxt != "" {
					hs.beforeHunk = truncateRunes(beforeTxt, 360)
				}
				if afterTxt != "" {
					hs.afterHunk = truncateRunes(afterTxt, 420)
				}
				addHotspotStep(hs, stepRef)

				// Scan test integrity signals on test files
				if isTest {
					addedAssertions := 0
					removedAssertions := 0
					addedWeak := 0
					removedStrict := 0
					var skipLine string
					for _, ln := range added {
						if skipLine == "" && testSkipAddedRe.MatchString(ln) {
							skipLine = ln
						}
						if assertionLineRe.MatchString(ln) {
							addedAssertions++
						}
						if weakAssertionRe.MatchString(ln) {
							addedWeak++
						}
					}
					for _, ln := range removed {
						if assertionLineRe.MatchString(ln) {
							removedAssertions++
						}
						if strictAssertRe.MatchString(ln) {
							removedStrict++
						}
					}

					if skipLine != "" {
						sev := "high"
						runShortcuts++
						hs.shortcuts++
						hs.testFlags++
						hs.summaries = appendUnique(hs.summaries, "Test case skipped")
						out.testGuards = append(out.testGuards, TestIntegrityItem{
							ID:            fmt.Sprintf("tg_%d", len(out.testGuards)+1),
							Severity:      sev,
							Signal:        "Skipped Test",
							File:          fileTarget,
							Summary:       fmt.Sprintf("Introduced test skip directive in `%s`%s.", fileTarget, ternaryStr(mut.afterFailTest, " immediately after a test command failed", "")),
							BeforeSnippet: truncateRunes(beforeTxt, 220),
							AfterSnippet:  truncateRunes(skipLine, 220),
							PostFailure:   mut.afterFailTest,
							Remediation:   "Remove the skip annotation and fix the underlying behavior or test fixture before merging.",
							StepRef:       stepRef,
						})
					} else if (removedAssertions > addedAssertions && removedAssertions > 0) || (removedStrict > 0 && addedWeak > 0) {
						sev := ternaryStr(mut.afterFailTest || removedAssertions >= 2, "high", "medium")
						runShortcuts++
						hs.shortcuts++
						hs.testFlags++
						hs.summaries = appendUnique(hs.summaries, "Test assertions weakened")
						out.testGuards = append(out.testGuards, TestIntegrityItem{
							ID:            fmt.Sprintf("tg_%d", len(out.testGuards)+1),
							Severity:      sev,
							Signal:        ternaryStr(mut.afterFailTest, "Post-Failure Test Edit", "Assertion Weakened"),
							File:          fileTarget,
							Summary:       fmt.Sprintf("Net assertion strength decreased in `%s` (%d removed vs %d added)%s.", fileTarget, removedAssertions, addedAssertions, ternaryStr(mut.afterFailTest, " following a failing test run", "")),
							BeforeSnippet: truncateRunes(beforeTxt, 240),
							AfterSnippet:  truncateRunes(afterTxt, 240),
							PostFailure:   mut.afterFailTest,
							Remediation:   "Restore exact assertions verifying output values and error paths rather than loosening expectations.",
							StepRef:       stepRef,
						})
					}
				}

				// Scan added lines for linter suppressions, type escapes, swallowed errors, timing sleeps, and explicit TODOs
				addedJoined := strings.Join(added, "\n")
				if m := linterSuppressRe.FindString(addedJoined); m != "" {
					runShortcuts++
					hs.shortcuts++
					hs.hygieneFlags++
					hs.summaries = appendUnique(hs.summaries, "Silenced linter rule")
					out.hygiene = append(out.hygiene, CodeHygieneItem{
						ID:            fmt.Sprintf("hyg_%d", len(out.hygiene)+1),
						Severity:      "medium",
						Category:      "Linter Suppression",
						File:          fileTarget,
						RuleOrPattern: strings.TrimSpace(m),
						AddedSnippet:  findMatchingLine(added, linterSuppressRe),
						WhyRisky:      "Inline linter suppressions silence static analysis checks and accumulate permanent blind spots.",
						CleanFix:      "Satisfy the linter rule cleanly in code instead of adding inline disable directives.",
						StepRef:       stepRef,
					})
				}
				if m := typeEscapeRe.FindString(addedJoined); m != "" {
					runShortcuts++
					hs.shortcuts++
					hs.hygieneFlags++
					hs.summaries = appendUnique(hs.summaries, "Type-checker escape")
					out.hygiene = append(out.hygiene, CodeHygieneItem{
						ID:            fmt.Sprintf("hyg_%d", len(out.hygiene)+1),
						Severity:      "medium",
						Category:      "Type Escape",
						File:          fileTarget,
						RuleOrPattern: strings.TrimSpace(m),
						AddedSnippet:  findMatchingLine(added, typeEscapeRe),
						WhyRisky:      "Bypassing compile-time type safety pushes null/shape mismatches into production runtime errors.",
						CleanFix:      "Define narrow types or type guards rather than suppressing the compiler.",
						StepRef:       stepRef,
					})
				}
				if m := swallowedErrRe.FindString(addedJoined); m != "" {
					runShortcuts++
					hs.shortcuts++
					hs.hygieneFlags++
					hs.summaries = appendUnique(hs.summaries, "Swallowed error")
					out.hygiene = append(out.hygiene, CodeHygieneItem{
						ID:            fmt.Sprintf("hyg_%d", len(out.hygiene)+1),
						Severity:      "high",
						Category:      "Swallowed Error",
						File:          fileTarget,
						RuleOrPattern: truncateRunes(strings.TrimSpace(m), 48),
						AddedSnippet:  findMatchingLine(added, swallowedErrRe),
						WhyRisky:      "Silently discarding errors or empty catch blocks masks partial failures and corrupts downstream state.",
						CleanFix:      "Propagate the error with context or log structured failure telemetry.",
						StepRef:       stepRef,
					})
				}
				if !isTest {
					if m := timingSleepRe.FindString(addedJoined); m != "" {
						runShortcuts++
						hs.shortcuts++
						hs.hygieneFlags++
						hs.summaries = appendUnique(hs.summaries, "Fixed sleep timing workaround")
						out.hygiene = append(out.hygiene, CodeHygieneItem{
							ID:            fmt.Sprintf("hyg_%d", len(out.hygiene)+1),
							Severity:      "medium",
							Category:      "Timing / Sleep Hack",
							File:          fileTarget,
							RuleOrPattern: truncateRunes(strings.TrimSpace(m), 48),
							AddedSnippet:  findMatchingLine(added, timingSleepRe),
							WhyRisky:      "Hardcoded sleeps in production paths mask synchronization races and add tail latency.",
							CleanFix:      "Await deterministic readiness signals, channels, or bounded backoff instead of fixed sleeps.",
							StepRef:       stepRef,
						})
					}
				}
				if m := explicitDebtMarkerRe.FindStringSubmatch(addedJoined); len(m) > 1 {
					runShortcuts++
					hs.shortcuts++
					hs.hygieneFlags++
					hs.summaries = appendUnique(hs.summaries, "Added "+strings.ToUpper(m[1])+" comment")
					out.hygiene = append(out.hygiene, CodeHygieneItem{
						ID:            fmt.Sprintf("hyg_%d", len(out.hygiene)+1),
						Severity:      "low",
						Category:      "Explicit Debt Marker",
						File:          fileTarget,
						RuleOrPattern: strings.ToUpper(m[1]),
						AddedSnippet:  findMatchingLine(added, explicitDebtMarkerRe),
						WhyRisky:      "Inline debt markers without a linked tracking issue rarely get resolved post-merge.",
						CleanFix:      "Either complete the deferred work before merging or link a tracked engineering ticket.",
						StepRef:       stepRef,
					})
				}
			}
		}

		// Cross-reference r.Commands when shell commands weren't already emitted as trace spans
		for _, c := range r.Commands {
			cmdClean := strings.TrimSpace(c.Command)
			if cmdClean == "" {
				continue
			}
			ec := 0
			if c.ExitCode != nil {
				ec = *c.ExitCode
			}
			if !recordedShellFromTrace {
				seq++
				isT := testCmdRe.MatchString(cmdClean)
				isB := bypassCmdRe.MatchString(cmdClean)
				out.cmds = append(out.cmds, recordedCmd{
					runIdx:   runNum,
					runLabel: label,
					stepHref: stepHref,
					seqOrder: seq,
					cmd:      cmdClean,
					exitCode: ec,
					isTest:   isT,
					isBypass: isB,
				})
				if isT {
					out.testCmdCount++
					runTestCmds++
					if ec != 0 {
						out.failedTestCmdCount++
						seenTestFailureRecently = true
						lastTestCmdPassed = false
					} else {
						seenTestFailureRecently = false
						lastTestCmdPassed = true
						hasAnyMutationAfterLastPassingTest = false
					}
				}
				if isB {
					runShortcuts++
					out.hygiene = append(out.hygiene, CodeHygieneItem{
						ID:            fmt.Sprintf("hyg_%d", len(out.hygiene)+1),
						Severity:      "high",
						Category:      "Hook / CI Bypass",
						File:          "(shell command)",
						RuleOrPattern: "Verification bypass flag",
						AddedSnippet:  truncateRunes(cmdClean, 160),
						WhyRisky:      "Bypassing pre-commit/pre-push hooks or masking non-zero exit codes hides failing checks from reviewers.",
						CleanFix:      "Remove `--no-verify` / `|| true` and resolve the underlying hook or test failure directly.",
						StepRef:       stepRef,
					})
				}
			} else if testCmdRe.MatchString(cmdClean) {
				// Update pass/fail state from authoritative command exit code
				if ec != 0 {
					seenTestFailureRecently = true
					lastTestCmdPassed = false
				} else {
					seenTestFailureRecently = false
					lastTestCmdPassed = true
					hasAnyMutationAfterLastPassingTest = false
				}
			}
		}

		note := "Clean execution — no shortcuts flagged"
		if runShortcuts > 0 {
			note = fmt.Sprintf("%d shortcut signal(s) flagged in run", runShortcuts)
		} else if runTestCmds > 0 && lastTestCmdPassed {
			note = "Test suite verified (exit 0)"
		}
		out.runRows = append(out.runRows, RunDebtRow{
			RunIndex:     runNum,
			RunID:        r.RunID,
			RunLabel:     label,
			Role:         role,
			IsBackground: r.IsBackground,
			Duration:     formatSeconds(durS),
			Thoughts:     runThoughts,
			Edits:        runEdits,
			TestCmds:     runTestCmds,
			Shortcuts:    runShortcuts,
			Note:         note,
			StepHref:     stepHref,
		})
	}

	// Correlate confessed thoughts with nearest subsequent (or same-run) file mutation!
	for idx, th := range out.thoughts {
		var linked *recordedMutation
		for i := range out.mutations {
			m := &out.mutations[i]
			if m.runIdx == th.runIdx && m.seqOrder >= th.seqOrder {
				linked = m
				break
			}
		}
		if linked == nil {
			for i := range out.mutations {
				m := &out.mutations[i]
				if m.runIdx >= th.runIdx {
					linked = m
					break
				}
			}
		}
		if linked == nil && len(out.mutations) > 0 {
			linked = &out.mutations[len(out.mutations)-1]
		}

		logged := false
		codeFile := ""
		codeSnippet := ""
		codeOutcome := "No TODO/FIXME comment or follow-up tracking left in session code changes."
		if linked != nil {
			codeFile = linked.file
			logged = linked.hasDebtMarker
			codeSnippet = truncateRunes(linked.afterText, 240)
			if logged {
				codeOutcome = fmt.Sprintf("Explicit debt comment left in `%s`, still requires pre-merge sign-off.", linked.file)
			} else {
				codeOutcome = fmt.Sprintf("Edited `%s` with zero TODO/FIXME comment — silent workaround invisible in diff-only review.", linked.file)
			}
			hs := getHotspot(linked.file)
			hs.shortcuts++
			if !logged {
				hs.unlogged++
				hs.summaries = appendUnique(hs.summaries, "Silent workaround confessed in reasoning")
			} else {
				hs.summaries = appendUnique(hs.summaries, "Confessed shortcut with TODO")
			}
			addHotspotStep(hs, StepRef{Label: fmt.Sprintf("Run #%d", th.runIdx), Href: th.stepHref})
		}
		sev := th.severity
		if !logged && sev == "medium" {
			sev = "high"
		}
		out.confessions = append(out.confessions, ConfessionItem{
			ID:           fmt.Sprintf("conf_%d", idx+1),
			Severity:     sev,
			Category:     th.category,
			LoggedInCode: logged,
			RunIndex:     th.runIdx,
			RunLabel:     th.runLabel,
			ThoughtQuote: th.text,
			CodeFile:     codeFile,
			CodeOutcome:  codeOutcome,
			CodeSnippet:  codeSnippet,
			WhyRisky:     ternaryStr(!logged, "Agent explicitly admitted taking a shortcut in reasoning traces, but left no comment or safeguard in the code diff.", "Temporary workaround remains in the branch and needs explicit merge triage."),
			Remediation:  ternaryStr(codeFile != "", fmt.Sprintf("Inspect `%s` and replace the temporary shortcut with full handling before merging.", codeFile), "Verify the deferred edge case noted in reasoning is handled or tracked before merging."),
			StepRef:      StepRef{Label: fmt.Sprintf("Run #%d", th.runIdx), Href: th.stepHref},
		})
		// Reflect confession count onto run matrix
		if th.runIdx >= 1 && th.runIdx <= len(out.runRows) {
			out.runRows[th.runIdx-1].Shortcuts++
			out.runRows[th.runIdx-1].Note = fmt.Sprintf("%d shortcut signal(s) incl. reasoning confession", out.runRows[th.runIdx-1].Shortcuts)
		}
	}

	out.mutatedFiles = len(mutatedFileSet)
	out.mutatedTestFiles = len(mutatedTestSet)
	out.finalTestsVerified = out.testCmdCount > 0 && lastTestCmdPassed && !hasAnyMutationAfterLastPassingTest

	// Check unverified mutations at end of session
	if out.mutatedFiles > 0 && !out.finalTestsVerified {
		reason := "Code files were mutated without a passing test run after the final edit."
		sev := "medium"
		if out.testCmdCount == 0 {
			reason = fmt.Sprintf("%d file(s) modified across the session with zero test suite executions recorded.", out.mutatedFiles)
		} else if !lastTestCmdPassed {
			sev = "high"
			reason = "The most recent test command exited non-zero without a subsequent green verification run."
		}
		lastRef := StepRef{Label: "Run #1", Href: ""}
		if len(out.runRows) > 0 {
			lr := out.runRows[len(out.runRows)-1]
			lastRef = StepRef{Label: fmt.Sprintf("Run #%d", lr.RunIndex), Href: lr.StepHref}
		}
		out.testGuards = append(out.testGuards, TestIntegrityItem{
			ID:          fmt.Sprintf("tg_%d", len(out.testGuards)+1),
			Severity:    sev,
			Signal:      "Unverified Mutations",
			File:        "(session verification)",
			Summary:     reason,
			Remediation: "Run the repository test suite cleanly after the final file mutation before approving merge.",
			StepRef:     lastRef,
		})
	} else if len(out.testGuards) == 0 && out.testCmdCount > 0 && out.finalTestsVerified {
		lastRef := StepRef{Label: "Final Run", Href: ""}
		if len(out.runRows) > 0 {
			lr := out.runRows[len(out.runRows)-1]
			lastRef = StepRef{Label: fmt.Sprintf("Run #%d", lr.RunIndex), Href: lr.StepHref}
		}
		out.testGuards = append(out.testGuards, TestIntegrityItem{
			ID:          "tg_verified",
			Severity:    "verified",
			Signal:      "Test Suite Verified",
			File:        ternaryStr(out.mutatedTestFiles > 0, fmt.Sprintf("%d test file(s)", out.mutatedTestFiles), "test suite"),
			Summary:     fmt.Sprintf("No skipped tests or weakened assertions detected; %d test command(s) concluded green (exit 0) after final edits.", out.testCmdCount),
			Remediation: "Test integrity preserved — ready for standard review.",
			StepRef:     lastRef,
		})
	}

	// Build sorted DebtHotspotFile slice
	for _, f := range hotspotOrder {
		h := hotspotMap[f]
		tier := "clean"
		if h.unlogged > 0 || h.testFlags > 0 || h.shortcuts >= 2 {
			tier = "must-fix"
		} else if h.shortcuts == 1 {
			tier = "verify"
		}
		summary := "Clean mutation — zero shortcuts, suppressions, or weakened assertions."
		if len(h.summaries) > 0 {
			summary = strings.Join(h.summaries, " · ")
		}
		out.hotspots = append(out.hotspots, DebtHotspotFile{
			File:          h.file,
			Tier:          tier,
			ShortcutCount: h.shortcuts,
			UnloggedCount: h.unlogged,
			TestFlags:     h.testFlags,
			HygieneFlags:  h.hygieneFlags,
			Mutations:     h.mutations,
			Summary:       summary,
			BeforeHunk:    h.beforeHunk,
			AfterHunk:     h.afterHunk,
			StepRefs:      h.stepRefs,
		})
	}
	sort.SliceStable(out.hotspots, func(i, j int) bool {
		if out.hotspots[i].ShortcutCount != out.hotspots[j].ShortcutCount {
			return out.hotspots[i].ShortcutCount > out.hotspots[j].ShortcutCount
		}
		return out.hotspots[i].Mutations > out.hotspots[j].Mutations
	})

	return out
}

func synthesizeBaselineDebtRadar(snap marketplace.SessionSnapshotV1, sig extractedSignals) StructuredDebtRadar {
	unloggedCnt := 0
	for _, c := range sig.confessions {
		if !c.LoggedInCode {
			unloggedCnt++
		}
	}
	weakTestCnt := 0
	unverifiedCnt := 0
	for _, tg := range sig.testGuards {
		if tg.Severity == "verified" {
			continue
		}
		if tg.Signal == "Unverified Mutations" {
			unverifiedCnt++
		} else {
			weakTestCnt++
		}
	}
	silencedCnt := 0
	swallowedCnt := 0
	markerCnt := 0
	sleepOrBypassCnt := 0
	for _, h := range sig.hygiene {
		switch h.Category {
		case "Linter Suppression", "Type Escape":
			silencedCnt++
		case "Swallowed Error":
			swallowedCnt++
		case "Explicit Debt Marker":
			markerCnt++
		default:
			sleepOrBypassCnt++
		}
	}

	// Score 4 Pillars (total 100)
	// Pillar 1: Reasoning-to-Diff Honesty (0..30)
	p1 := 30 - unloggedCnt*12 - (len(sig.confessions)-unloggedCnt)*5
	p1 = clampInt(p1, 0, 30)
	p1Detail := "Zero unlogged workarounds or silent shortcuts in agent reasoning."
	if unloggedCnt > 0 {
		p1Detail = fmt.Sprintf("%d silent workaround(s) confessed in reasoning without code TODOs.", unloggedCnt)
	} else if len(sig.confessions) > 0 {
		p1Detail = fmt.Sprintf("%d confessed shortcut(s) explicitly marked in code.", len(sig.confessions))
	}

	// Pillar 2: Test & Assertion Integrity (0..30)
	p2 := 30 - weakTestCnt*13 - unverifiedCnt*7
	p2 = clampInt(p2, 0, 30)
	p2Detail := "Assertions intact and verification suite ran clean."
	if weakTestCnt > 0 {
		p2Detail = fmt.Sprintf("%d skipped test or weakened assertion signal(s) detected.", weakTestCnt)
	} else if unverifiedCnt > 0 {
		p2Detail = "Final code mutations lack a trailing passing test run."
	}

	// Pillar 3: Type, Linter & Error Hygiene (0..25)
	p3 := 25 - swallowedCnt*10 - silencedCnt*6
	p3 = clampInt(p3, 0, 25)
	p3Detail := "Zero linter suppressions, type escapes, or swallowed errors introduced."
	if swallowedCnt > 0 || silencedCnt > 0 {
		p3Detail = fmt.Sprintf("%d swallowed error(s) and %d linter/type suppression(s) added.", swallowedCnt, silencedCnt)
	}

	// Pillar 4: Implementation Permanence (0..15)
	p4 := 15 - sleepOrBypassCnt*7 - markerCnt*3 + minInt(3, sig.debtPaidDownCount*2)
	p4 = clampInt(p4, 0, 15)
	p4Detail := "No hardcoded timing sleeps, hook bypasses, or untracked TODOs."
	if sleepOrBypassCnt > 0 || markerCnt > 0 {
		p4Detail = fmt.Sprintf("%d bypass/sleep workaround(s) and %d explicit debt marker(s).", sleepOrBypassCnt, markerCnt)
	} else if sig.debtPaidDownCount > 0 {
		p4Detail = fmt.Sprintf("Removed %d pre-existing debt marker(s) / skip(s).", sig.debtPaidDownCount)
	}

	score := clampInt(p1+p2+p3+p4, 0, 100)
	totalShortcuts := len(sig.confessions) + weakTestCnt + unverifiedCnt + len(sig.hygiene)

	verdict := VerdictClean
	if score < 60 || (unloggedCnt >= 2) || (weakTestCnt >= 1 && swallowedCnt >= 1 && score < 68) {
		verdict = VerdictHold
	} else if score < 85 || totalShortcuts > 0 {
		verdict = VerdictTriage
	}

	var checklist []ChecklistItem
	var simItems []PaydownItem
	var tickets []TicketDraft
	paydownMins := 0

	addAction := func(prio, title, file, cmd string, mins, bonus int, cat, detail string) {
		id := fmt.Sprintf("chk_%d", len(checklist)+1)
		checklist = append(checklist, ChecklistItem{
			ID:              id,
			Priority:        prio,
			Title:           title,
			File:            file,
			VerificationCmd: cmd,
			PaydownMins:     mins,
			BonusPoints:     bonus,
		})
		simItems = append(simItems, PaydownItem{
			ID:          id,
			Label:       title,
			Category:    cat,
			Detail:      detail,
			PaydownMins: mins,
			BonusPoints: bonus,
			DefaultOn:   true,
		})
		paydownMins += mins
	}

	for _, c := range sig.confessions {
		mins := ternaryInt(!c.LoggedInCode, 15, 10)
		bonus := ternaryInt(!c.LoggedInCode, 12, 5)
		prio := ternaryStr(!c.LoggedInCode, "blocker", "required")
		title := fmt.Sprintf("Resolve %s confessed in %s", strings.ToLower(c.Category), c.RunLabel)
		if c.CodeFile != "" {
			title = fmt.Sprintf("Replace silent %s in `%s`", strings.ToLower(c.Category), c.CodeFile)
		}
		addAction(prio, title, c.CodeFile, suggestTestCmd(c.CodeFile, sig.cmds), mins, bonus, "Confessed Shortcut", truncateRunes(c.ThoughtQuote, 120))
		tickets = append(tickets, TicketDraft{
			Title:    fmt.Sprintf("[DebtRadar] Pay down %s in %s", strings.ToLower(c.Category), nonEmpty(c.CodeFile, snap.Title)),
			Priority: ternaryStr(!c.LoggedInCode, "High", "Medium"),
			Labels:   []string{"tech-debt", "debtradar", "ai-session"},
			File:     c.CodeFile,
			Body: fmt.Sprintf("## Context\nFlagged by 23step DebtRadar in session `%s` (%s).\n\n**Agent reasoning trace:**\n> %s\n\n**Code impact:** %s\n\n## Acceptance Criteria\n- [ ] %s\n- [ ] Verify with automated unit/integration coverage.",
				snap.SessionID, c.RunLabel, c.ThoughtQuote, c.CodeOutcome, c.Remediation),
		})
	}

	for _, tg := range sig.testGuards {
		if tg.Severity == "verified" {
			continue
		}
		mins := ternaryInt(tg.Signal == "Unverified Mutations", 5, 12)
		bonus := ternaryInt(tg.Signal == "Unverified Mutations", 7, 13)
		prio := ternaryStr(tg.Severity == "high", "blocker", "required")
		addAction(prio, fmt.Sprintf("%s in `%s`", tg.Signal, tg.File), tg.File, suggestTestCmd(tg.File, sig.cmds), mins, bonus, "Test Integrity", tg.Summary)
		if tg.Signal != "Unverified Mutations" && len(tickets) < 5 {
			tickets = append(tickets, TicketDraft{
				Title:    fmt.Sprintf("[DebtRadar] Restore full test coverage in %s", tg.File),
				Priority: "High",
				Labels:   []string{"test-integrity", "debtradar"},
				File:     tg.File,
				Body:     fmt.Sprintf("## Context\nDebtRadar detected **%s** in `%s` during session `%s`.\n\n- **Finding:** %s\n- **Remediation:** %s", tg.Signal, tg.File, snap.SessionID, tg.Summary, tg.Remediation),
			})
		}
	}

	for _, h := range sig.hygiene {
		mins := 8
		bonus := 6
		prio := "required"
		if h.Category == "Swallowed Error" || h.Category == "Hook / CI Bypass" {
			mins = 12
			bonus = 10
			prio = "blocker"
		} else if h.Category == "Explicit Debt Marker" {
			mins = 6
			bonus = 3
			prio = "recommended"
		}
		addAction(prio, fmt.Sprintf("Eliminate %s (%s) in `%s`", strings.ToLower(h.Category), h.RuleOrPattern, h.File), h.File, suggestTestCmd(h.File, sig.cmds), mins, bonus, h.Category, h.WhyRisky)
	}

	if len(checklist) == 0 {
		checklist = append(checklist, ChecklistItem{
			ID:              "chk_clean_1",
			Priority:        "recommended",
			Title:           "Approve pre-merge debt check — zero hidden shortcuts, suppressions, or weakened tests detected",
			VerificationCmd: suggestTestCmd("", sig.cmds),
			PaydownMins:     0,
			BonusPoints:     0,
		})
	}

	verdictReason := fmt.Sprintf("Scanned %d reasoning trace(s), %d mutated file(s), and %d test run(s) with zero silent workarounds, weakened assertions, or linter suppressions.",
		sig.allThoughtCount, sig.mutatedFiles, sig.testCmdCount)
	if totalShortcuts > 0 {
		var parts []string
		if unloggedCnt > 0 {
			parts = append(parts, fmt.Sprintf("%d unlogged reasoning workaround(s)", unloggedCnt))
		}
		if weakTestCnt > 0 {
			parts = append(parts, fmt.Sprintf("%d weakened/skipped test signal(s)", weakTestCnt))
		}
		if swallowedCnt > 0 {
			parts = append(parts, fmt.Sprintf("%d swallowed error(s)", swallowedCnt))
		}
		if silencedCnt > 0 {
			parts = append(parts, fmt.Sprintf("%d linter/type suppression(s)", silencedCnt))
		}
		if len(parts) == 0 {
			parts = append(parts, fmt.Sprintf("%d shortcut item(s)", totalShortcuts))
		}
		verdictReason = fmt.Sprintf("Flagged %s across %d mutated file(s) (~%s estimated pre-merge paydown).",
			strings.Join(parts, ", "), maxInt(1, sig.mutatedFiles), formatMinutes(paydownMins))
	}

	tldr := fmt.Sprintf("DebtRadar audited %d run(s) in `%s` (%d reasoning notes, %d file mutations, %d test executions) and scored the session **%d/100 (%s)**. %s",
		maxInt(1, len(snap.Runs)), nonEmpty(snap.GitRepo, "workspace"), sig.allThoughtCount, len(sig.mutations), sig.testCmdCount, score, verdict, verdictReason)

	// Build Taxonomy distribution bar
	var taxonomy []TaxonomySegment
	if totalShortcuts == 0 {
		taxonomy = []TaxonomySegment{
			{Label: "Clean Verified Changes", Count: maxInt(1, sig.mutatedFiles), Pct: 100, Kind: "clean"},
		}
	} else {
		confN := len(sig.confessions)
		testN := weakTestCnt + unverifiedCnt
		hygN := silencedCnt + swallowedCnt + sleepOrBypassCnt
		markN := markerCnt
		denom := maxInt(1, confN+testN+hygN+markN)
		addSeg := func(lbl string, n int, kind string) {
			if n <= 0 {
				return
			}
			pct := int(math.Round(float64(n*100) / float64(denom)))
			if pct < 5 {
				pct = 5
			}
			taxonomy = append(taxonomy, TaxonomySegment{Label: lbl, Count: n, Pct: pct, Kind: kind})
		}
		addSeg("Reasoning Confessions", confN, "confession")
		addSeg("Test & Assertion Risks", testN, "test")
		addSeg("Silenced Checks & Errors", hygN, "hygiene")
		addSeg("Explicit TODO/Markers", markN, "marker")
	}

	metrics := SummaryMetrics{
		ShortcutCount:           totalShortcuts,
		UnloggedConfessionCount: unloggedCnt,
		WeakenedTestCount:       weakTestCnt,
		SilencedCheckCount:      silencedCnt,
		SwallowedErrorCount:     swallowedCnt,
		ExplicitMarkerCount:     markerCnt,
		DebtPaidDownCount:       sig.debtPaidDownCount,
		EstimatedPaydownMins:    paydownMins,
		EstimatedPaydownLabel:   formatMinutes(paydownMins),
		MutatedFileCount:        sig.mutatedFiles,
		MutatedTestFileCount:    sig.mutatedTestFiles,
		ReasoningNoteCount:      sig.allThoughtCount,
		TestCommandCount:        sig.testCmdCount,
		FailedTestCommandCount:  sig.failedTestCmdCount,
		FinalTestsVerified:      sig.finalTestsVerified,
	}

	diagram := buildDebtDiagram(snap, sig, metrics, score, verdict)

	out := StructuredDebtRadar{
		Score:         score,
		Verdict:       verdict,
		VerdictReason: verdictReason,
		TLDR:          tldr,
		Pillars: []PillarScore{
			{Name: "Reasoning-to-Diff Honesty", Score: p1, Max: 30, Detail: p1Detail},
			{Name: "Test & Assertion Integrity", Score: p2, Max: 30, Detail: p2Detail},
			{Name: "Type, Linter & Error Hygiene", Score: p3, Max: 25, Detail: p3Detail},
			{Name: "Implementation Permanence", Score: p4, Max: 15, Detail: p4Detail},
		},
		Metrics:          metrics,
		Taxonomy:         taxonomy,
		PaydownSimulator: simItems,
		Confessions:      sig.confessions,
		TestGuards:       sig.testGuards,
		HygieneItems:     sig.hygiene,
		Diagram:          diagram,
		Hotspots:         sig.hotspots,
		Checklist:        checklist,
		TicketDrafts:     tickets,
		RunMatrix:        sig.runRows,
	}
	out.ChecklistMD = CompileChecklistMD(snap, out)
	return out
}

func buildDebtDiagram(snap marketplace.SessionSnapshotV1, sig extractedSignals, m SummaryMetrics, score int, verdict string) DebtDiagram {
	thoughtKind := "normal"
	thoughtSub := fmt.Sprintf("%d reasoning traces scanned", m.ReasoningNoteCount)
	if len(sig.confessions) > 0 {
		thoughtKind = ternaryStr(m.UnloggedConfessionCount > 0, "danger", "warn")
		thoughtSub = fmt.Sprintf("%d shortcut(s) confessed (%d unlogged)", len(sig.confessions), m.UnloggedConfessionCount)
	}

	pressureKind := "normal"
	pressureSub := fmt.Sprintf("%d test run(s) executed", m.TestCommandCount)
	if m.FailedTestCommandCount > 0 {
		pressureKind = "warn"
		pressureSub = fmt.Sprintf("%d mid-session test failure(s)", m.FailedTestCommandCount)
	}

	diffKind := "verified"
	diffSub := fmt.Sprintf("%d file(s) mutated cleanly", m.MutatedFileCount)
	if m.SilencedCheckCount > 0 || m.SwallowedErrorCount > 0 {
		diffKind = ternaryStr(m.SwallowedErrorCount > 0, "danger", "warn")
		diffSub = fmt.Sprintf("%d silenced · %d swallowed err", m.SilencedCheckCount, m.SwallowedErrorCount)
	}

	testNodeKind := "verified"
	testNodeSub := "Assertions & suite intact"
	if m.WeakenedTestCount > 0 {
		testNodeKind = "danger"
		testNodeSub = fmt.Sprintf("%d skipped/weakened test(s)", m.WeakenedTestCount)
	} else if !m.FinalTestsVerified && m.MutatedFileCount > 0 {
		testNodeKind = "warn"
		testNodeSub = "Final edits unverified"
	}

	gateKind := "verified"
	if score < 60 {
		gateKind = "danger"
	} else if score < 85 {
		gateKind = "warn"
	}

	thoughts := []DiagramNode{
		{ID: "T1", Label: "1. Task & Scope", Sublabel: truncateRunes(nonEmpty(snap.Title, snap.SessionID), 30), Kind: "normal"},
		{ID: "T2", Label: "2. Session Pressure", Sublabel: pressureSub, Kind: pressureKind},
		{ID: "T3", Label: "3. Agent Reasoning", Sublabel: thoughtSub, Kind: thoughtKind},
		{ID: "T4", Label: "4. Paydown Target", Sublabel: ternaryStr(m.EstimatedPaydownMins > 0, "~"+m.EstimatedPaydownLabel+" pre-merge fix", "0m debt paydown needed"), Kind: ternaryStr(m.EstimatedPaydownMins > 0, "warn", "verified")},
	}
	codes := []DiagramNode{
		{ID: "C1", Label: "1. File Mutations", Sublabel: fmt.Sprintf("%d file(s) · %d edit(s)", m.MutatedFileCount, len(sig.mutations)), Kind: "normal"},
		{ID: "C2", Label: "2. Test & Assert Guard", Sublabel: testNodeSub, Kind: testNodeKind},
		{ID: "C3", Label: "3. Linter & Error Diff", Sublabel: diffSub, Kind: diffKind},
		{ID: "C4", Label: "4. DebtRadar Gate", Sublabel: fmt.Sprintf("%d/100 · %s", score, truncateRunes(verdict, 22)), Kind: gateKind},
	}

	var bridges []DiagramBridge
	if m.UnloggedConfessionCount > 0 {
		bridges = append(bridges, DiagramBridge{
			FromThoughtIdx: 2,
			ToCodeIdx:      2,
			Badge:          fmt.Sprintf("%d silent workaround(s)", m.UnloggedConfessionCount),
		})
	} else if len(sig.confessions) > 0 {
		bridges = append(bridges, DiagramBridge{
			FromThoughtIdx: 2,
			ToCodeIdx:      0,
			Badge:          fmt.Sprintf("%d logged shortcut(s)", len(sig.confessions)),
		})
	}
	if m.FailedTestCommandCount > 0 && m.WeakenedTestCount > 0 {
		bridges = append(bridges, DiagramBridge{
			FromThoughtIdx: 1,
			ToCodeIdx:      1,
			Badge:          "Fail -> weakened test",
		})
	}

	var mm strings.Builder
	mm.WriteString("flowchart LR\n")
	mm.WriteString("  subgraph Reasoning[\"Agent Reasoning & Pressure\"]\n")
	for i, n := range thoughts {
		fmt.Fprintf(&mm, "    %s[\"%s (%s)\"]\n", n.ID, cleanMermaidLabel(n.Label), cleanMermaidLabel(n.Sublabel))
		if i > 0 {
			fmt.Fprintf(&mm, "    %s --> %s\n", thoughts[i-1].ID, n.ID)
		}
	}
	mm.WriteString("  end\n")
	mm.WriteString("  subgraph CodeGate[\"Code Diff & Pre-Merge Gate\"]\n")
	for i, n := range codes {
		fmt.Fprintf(&mm, "    %s[\"%s (%s)\"]\n", n.ID, cleanMermaidLabel(n.Label), cleanMermaidLabel(n.Sublabel))
		if i > 0 {
			fmt.Fprintf(&mm, "    %s --> %s\n", codes[i-1].ID, n.ID)
		}
	}
	mm.WriteString("  end\n")
	for _, br := range bridges {
		if br.FromThoughtIdx < len(thoughts) && br.ToCodeIdx < len(codes) {
			fmt.Fprintf(&mm, "  %s -.->|%s| %s\n", thoughts[br.FromThoughtIdx].ID, cleanMermaidLabel(br.Badge), codes[br.ToCodeIdx].ID)
		}
	}

	return DebtDiagram{
		Title:        "Reasoning-to-Diff Shortcut Origin Map",
		Caption:      "Correlates mid-session failures and agent reasoning traces against final code mutations and test assertions.",
		Mermaid:      strings.TrimRight(mm.String(), "\n"),
		ThoughtNodes: thoughts,
		CodeNodes:    codes,
		Bridges:      bridges,
	}
}

// Generate computes grounded deterministic shortcut/debt telemetry across reasoning traces and
// code diffs, and optionally enriches explanations and ticket drafts via Vertex AI Gemini.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerationResult, error) {
	sig := extractSignals(snap)
	base := synthesizeBaselineDebtRadar(snap, sig)

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if vertexRes, err := g.callVertexGemini(ctx, snap, base); err == nil {
			merged := mergeVertexDebtRadar(vertexRes.Structured, base, snap)
			md := CompileMarkdown(snap, merged)
			return GenerationResult{
				Structured:   merged,
				Markdown:     md,
				ChecklistMD:  merged.ChecklistMD,
				VertexModel:  vertexRes.VertexModel,
				InputTokens:  vertexRes.InputTokens,
				OutputTokens: vertexRes.OutputTokens,
			}, nil
		} else if strings.TrimSpace(g.cfg.Endpoint) != "" && ctx.Err() != nil {
			return GenerationResult{}, err
		}
	}

	md := CompileMarkdown(snap, base)
	return GenerationResult{
		Structured:  base,
		Markdown:    md,
		ChecklistMD: base.ChecklistMD,
		VertexModel: g.cfg.Model + " (debtradar-synthesizer)",
	}, nil
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	baseline StructuredDebtRadar,
) (GenerationResult, error) {
	httpClient := g.cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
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
		endpoint, project, g.cfg.Location, g.cfg.Model)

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
		"score":         baseline.Score,
		"verdict":       baseline.Verdict,
		"metrics":       baseline.Metrics,
		"confessions":   baseline.Confessions,
		"test_guards":   baseline.TestGuards,
		"hygiene_items": baseline.HygieneItems,
		"checklist":     baseline.Checklist,
		"ticket_drafts": baseline.TicketDrafts,
	})

	sysPrompt := `You are DebtRadar, a pre-merge technical debt and silent-shortcut auditor built into 23step.
Using ONLY the provided 23step session debt digest (never invent unrecorded files, quotes, or commands), refine StructuredDebtRadar JSON:
1. Keep numeric score, metrics, hotspots, and run_matrix grounded in the baseline.
2. Sharpen verdict_reason, tldr, confessions[].remediation, hygiene_items[].clean_fix, checklist[].title, and ticket_drafts.
3. Return strict JSON matching StructuredDebtRadar.`

	genCfg := map[string]any{
		"responseMimeType": "application/json",
		"maxOutputTokens":  4096,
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
				"parts": []map[string]any{{"text": "23step Session DebtRadar Digest:\n" + string(digestBytes)}},
			},
		},
		"generationConfig": genCfg,
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return GenerationResult{}, err
	}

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

	var sr StructuredDebtRadar
	if err := json.Unmarshal([]byte(jsonText), &sr); err != nil {
		return GenerationResult{}, err
	}
	return GenerationResult{
		Structured:   sr,
		VertexModel:  g.cfg.Model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount,
	}, nil
}

func mergeVertexDebtRadar(v StructuredDebtRadar, base StructuredDebtRadar, snap marketplace.SessionSnapshotV1) StructuredDebtRadar {
	out := base
	if strings.TrimSpace(v.VerdictReason) != "" {
		out.VerdictReason = strings.TrimSpace(v.VerdictReason)
	}
	if strings.TrimSpace(v.TLDR) != "" {
		out.TLDR = strings.TrimSpace(v.TLDR)
	}
	if len(v.Confessions) == len(base.Confessions) {
		for i := range out.Confessions {
			if strings.TrimSpace(v.Confessions[i].Remediation) != "" {
				out.Confessions[i].Remediation = strings.TrimSpace(v.Confessions[i].Remediation)
			}
			if strings.TrimSpace(v.Confessions[i].WhyRisky) != "" {
				out.Confessions[i].WhyRisky = strings.TrimSpace(v.Confessions[i].WhyRisky)
			}
		}
	}
	if len(v.HygieneItems) == len(base.HygieneItems) {
		for i := range out.HygieneItems {
			if strings.TrimSpace(v.HygieneItems[i].CleanFix) != "" {
				out.HygieneItems[i].CleanFix = strings.TrimSpace(v.HygieneItems[i].CleanFix)
			}
		}
	}
	if len(v.TicketDrafts) > 0 {
		out.TicketDrafts = v.TicketDrafts
	}
	out.ChecklistMD = CompileChecklistMD(snap, out)
	return out
}

// CompileChecklistMD formats a copy-ready GitHub/GitLab Pull Request shortcut checklist.
func CompileChecklistMD(snap marketplace.SessionSnapshotV1, sr StructuredDebtRadar) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### DebtRadar Pre-Merge Checklist — %s (`%d/100` · %s)\n\n",
		nonEmpty(snap.Title, snap.SessionID), sr.Score, sr.Verdict)
	for _, item := range sr.Checklist {
		tag := strings.ToUpper(item.Priority)
		line := fmt.Sprintf("- [ ] **[%s]** %s", tag, item.Title)
		if item.PaydownMins > 0 {
			line += fmt.Sprintf(" *(~%dm)*", item.PaydownMins)
		}
		b.WriteString(line + "\n")
		if item.VerificationCmd != "" {
			fmt.Fprintf(&b, "  - Verify: `%s`\n", item.VerificationCmd)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// CompileMarkdown renders the portable 8-section DebtRadar scan in GitHub-Flavored Markdown.
func CompileMarkdown(snap marketplace.SessionSnapshotV1, sr StructuredDebtRadar) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# DebtRadar Pre-Merge Scan: %s\n\n", nonEmpty(snap.Title, snap.SessionID))
	fmt.Fprintf(&b, "**Integrity Score:** %d/100 (%s) — %s  \n", sr.Score, sr.Verdict, sr.VerdictReason)
	fmt.Fprintf(&b, "**Session:** `%s` (r%d) · **Repo:** `%s` · **Shortcuts Flagged:** %d · **Unlogged Confessions:** %d · **Est. Paydown:** %s\n\n",
		snap.SessionID, maxInt(1, snap.SessionRevision), nonEmpty(snap.GitRepo, "workspace"),
		sr.Metrics.ShortcutCount, sr.Metrics.UnloggedConfessionCount, sr.Metrics.EstimatedPaydownLabel)

	b.WriteString("## 1. Integrity Score & Pillar Breakdown\n\n")
	b.WriteString(strings.TrimSpace(sr.TLDR) + "\n\n")
	if len(sr.Pillars) > 0 {
		b.WriteString("| Pillar | Score | Assessment |\n| --- | --- | --- |\n")
		for _, p := range sr.Pillars {
			fmt.Fprintf(&b, "| **%s** | %d / %d | %s |\n", escapePipe(p.Name), p.Score, p.Max, escapePipe(p.Detail))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 2. Confessed Shortcuts & Reasoning-vs-Diff Divergences\n\n")
	if len(sr.Confessions) == 0 {
		b.WriteString("_Zero hidden workarounds or shortcuts confessed in agent reasoning traces._\n\n")
	} else {
		for _, c := range sr.Confessions {
			logTag := "UNLOGGED IN CODE"
			if c.LoggedInCode {
				logTag = "TODO LOGGED"
			}
			fmt.Fprintf(&b, "- **[%s · %s · %s]** (%s)\n  - *Agent Thought:* %q\n  - *Diff Outcome:* %s\n  - *Remediation:* %s\n",
				strings.ToUpper(c.Severity), c.Category, logTag, c.RunLabel, c.ThoughtQuote, c.CodeOutcome, c.Remediation)
		}
		b.WriteString("\n")
	}

	b.WriteString("## 3. Test & Assertion Integrity Guard\n\n")
	for _, tg := range sr.TestGuards {
		fmt.Fprintf(&b, "- **[%s · %s]** `%s` — %s (*Action:* %s)\n",
			strings.ToUpper(tg.Severity), tg.Signal, tg.File, tg.Summary, tg.Remediation)
	}
	b.WriteString("\n")

	b.WriteString("## 4. Linter, Type & Error-Handling Audit\n\n")
	if len(sr.HygieneItems) == 0 {
		b.WriteString("_Zero linter suppressions, type escapes, or swallowed errors introduced._\n\n")
	} else {
		for _, h := range sr.HygieneItems {
			fmt.Fprintf(&b, "- **[%s · %s]** `%s` (`%s`): `%s` — *Clean Fix:* %s\n",
				strings.ToUpper(h.Severity), h.Category, h.File, h.RuleOrPattern, h.AddedSnippet, h.CleanFix)
		}
		b.WriteString("\n")
	}

	b.WriteString("## 5. Shortcut Origin Diagram\n\n")
	if strings.TrimSpace(sr.Diagram.Mermaid) != "" {
		b.WriteString("```mermaid\n" + strings.TrimSpace(sr.Diagram.Mermaid) + "\n```\n\n")
	}

	b.WriteString("## 6. Triaged Code Diffs & Debt Hotspots\n\n")
	if len(sr.Hotspots) == 0 {
		b.WriteString("_No file mutations recorded in this session._\n\n")
	} else {
		b.WriteString("| Tier | File | Shortcuts | Unlogged | Test Flags | Hygiene Flags | Summary |\n| --- | --- | --- | --- | --- | --- | --- |\n")
		for _, hs := range sr.Hotspots {
			fmt.Fprintf(&b, "| `%s` | `%s` | %d | %d | %d | %d | %s |\n",
				hs.Tier, escapePipe(hs.File), hs.ShortcutCount, hs.UnloggedCount, hs.TestFlags, hs.HygieneFlags, escapePipe(hs.Summary))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 7. Pre-Merge Shortcut Checklist\n\n")
	b.WriteString(sr.ChecklistMD + "\n\n")

	b.WriteString("## 8. Run-by-Run Debt & Verification Matrix\n\n")
	b.WriteString("| # | Run | Role | Duration | Thoughts | Edits | Test Cmds | Shortcuts | Note |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range sr.RunMatrix {
		fmt.Fprintf(&b, "| %d | [%s](%s) | %s | %s | %d | %d | %d | %d | %s |\n",
			r.RunIndex, escapePipe(r.RunLabel), r.StepHref, escapePipe(r.Role),
			r.Duration, r.Thoughts, r.Edits, r.TestCmds, r.Shortcuts, escapePipe(r.Note))
	}
	return b.String()
}

func suggestTestCmd(file string, cmds []recordedCmd) string {
	for i := len(cmds) - 1; i >= 0; i-- {
		if cmds[i].isTest {
			return truncateRunes(cmds[i].cmd, 90)
		}
	}
	low := strings.ToLower(file)
	switch {
	case strings.HasSuffix(low, ".go"):
		return "go test ./..."
	case strings.HasSuffix(low, ".ts") || strings.HasSuffix(low, ".tsx") || strings.HasSuffix(low, ".js"):
		return "npm test"
	case strings.HasSuffix(low, ".py"):
		return "pytest"
	case strings.HasSuffix(low, ".rs"):
		return "cargo test"
	default:
		return ""
	}
}

func findMatchingLine(lines []string, re *regexp.Regexp) string {
	for _, ln := range lines {
		if re.MatchString(ln) {
			return truncateRunes(strings.TrimSpace(ln), 160)
		}
	}
	if len(lines) > 0 {
		return truncateRunes(strings.TrimSpace(lines[0]), 160)
	}
	return ""
}

func appendUnique(list []string, val string) []string {
	for _, existing := range list {
		if existing == val {
			return list
		}
	}
	return append(list, val)
}

func formatMinutes(mins int) string {
	if mins <= 0 {
		return "0m"
	}
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	h := mins / 60
	rem := mins % 60
	if rem == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, rem)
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
	r := []rune(s)
	if len(r) <= max {
		return s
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

func ternaryStr(cond bool, t, f string) string {
	if cond {
		return t
	}
	return f
}

func ternaryInt(cond bool, t, f int) int {
	if cond {
		return t
	}
	return f
}
