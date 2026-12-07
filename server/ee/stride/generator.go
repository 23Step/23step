//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package stride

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

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
)

const (
	DefaultVertexModel   = "gemini-4-hydrogen"
	DefaultThinkingLevel = "MEDIUM"
)

var (
	missingCmdRe  = regexp.MustCompile(`(?i)(?:command not found:\s*|([a-zA-Z0-9_.-]+):\s*command not found|['"]?([a-zA-Z0-9_.-]+)['"]?:\s*not found)`)
	firstTokenRe  = regexp.MustCompile(`^\s*(?:cd\s+[^;&|]+&&\s*)*([a-zA-Z0-9_./-]+)`)
	nonZeroTextRe = regexp.MustCompile(`(?i)(?:exited with code|exit code|exit status)\s*[:=]?\s*([1-9][0-9]*)`)
)

// VertexConfig configures Vertex AI Gemini enrichment for the Stride plugin.
type VertexConfig struct {
	ProjectID     string
	Location      string
	Model         string
	ThinkingLevel string
	Endpoint      string
	APIKey        string
	HTTPClient    *http.Client
}

// Generator analyzes completed 23step SessionSnapshotV1 payloads to score path
// efficiency, quantify recoverable time and tool calls, detect retry/churn loops,
// and synthesize copy-ready AGENTS.md guidance and single-pass prompt playbooks.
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

type normalizedToolOp struct {
	runIdx     int
	runID      string
	runLabel   string
	stepHref   string
	isBg       bool
	toolName   string
	category   string // read, edit, shell, status, search, other
	fileTarget string
	readRange  string
	cmdText    string
	durationMS int64
	isError    bool
	exitCode   int
	truncated  bool
	resultSnip string
}

type fileTouchAgg struct {
	file        string
	reads       int
	mutations   int
	failedEdits int
	runsSet     map[int]bool
	runsOrdered []int
	readRanges  []string
	stepRefs    []StepRef
	seenHrefs   map[string]bool
}

type extractedTelemetry struct {
	ops               []normalizedToolOp
	files             []*fileTouchAgg
	errors            []ErrorAuditItem
	truncations       []TruncationItem
	prompts           []PromptTurnItem
	runRows           []RunMatrixRow
	fgDurationS       int
	bgDurationS       int
	totalToolOps      int
	statusToolOps     int
	readOps           int
	editOps           int
	shellOps          int
	failedCmdOps      int
	missingBins       []string
	serialInspectRuns int
	bgFailedRuns      int
	repeatedEditFiles []string
}

func classifyToolCategory(tool string) string {
	t := strings.ToLower(strings.TrimSpace(tool))
	switch {
	case t == "update_focus" || t == "update_steps" || t == "todowrite" || t == "todo_write" || strings.HasSuffix(t, "_todo"):
		return "status"
	case strings.Contains(t, "read_file") || strings.Contains(t, "view_file") || t == "read" || t == "open_file" || t == "cat_file":
		return "read"
	case strings.Contains(t, "edit") || strings.Contains(t, "write") || strings.Contains(t, "patch") || strings.Contains(t, "replace") || strings.Contains(t, "create_file"):
		return "edit"
	case strings.Contains(t, "command") || t == "bash" || t == "sh" || t == "zsh" || t == "shell" || strings.HasSuffix(t, "_bash") || strings.HasSuffix(t, "_shell"):
		return "shell"
	case strings.Contains(t, "grep") || strings.Contains(t, "glob") || strings.Contains(t, "find") || strings.Contains(t, "search"):
		return "search"
	default:
		return "other"
	}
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

func parseToolArgs(rawArgs, workspace string) (fileTarget, readRange, cmdText string) {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return "", "", ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
		return "", "", ""
	}
	pickStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	pickInt := func(keys ...string) (int, bool) {
		for _, k := range keys {
			switch v := m[k].(type) {
			case float64:
				return int(v), true
			case int:
				return v, true
			case string:
				if n, cerr := strconv.Atoi(strings.TrimSpace(v)); cerr == nil {
					return n, true
				}
			}
		}
		return 0, false
	}
	fp := pickStr("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if fp != "" {
		fileTarget = normRepoPath(fp, workspace)
	}
	startLine, hasStart := pickInt("StartLine", "start_line", "offset", "startLine")
	endLine, hasEnd := pickInt("EndLine", "end_line", "endLine")
	limitLines, hasLimit := pickInt("limit", "max_lines")
	if hasStart && hasEnd && endLine >= startLine {
		readRange = fmt.Sprintf("L%d–%d", startLine, endLine)
	} else if hasStart && hasLimit && limitLines > 0 {
		readRange = fmt.Sprintf("L%d–%d", startLine, startLine+limitLines-1)
	} else if hasStart {
		readRange = fmt.Sprintf("L%d+", startLine)
	} else if fileTarget != "" {
		readRange = "full"
	}
	cmdText = pickStr("CommandLine", "command", "cmd", "script")
	return fileTarget, readRange, cmdText
}

func detectMissingBinary(cmd, detail string) string {
	for _, src := range []string{detail, cmd} {
		if m := missingCmdRe.FindStringSubmatch(src); len(m) > 0 {
			for _, g := range m[1:] {
				if clean := strings.TrimSpace(g); clean != "" {
					return path.Base(clean)
				}
			}
		}
	}
	if m := firstTokenRe.FindStringSubmatch(cmd); len(m) > 1 {
		return path.Base(strings.TrimSpace(m[1]))
	}
	return ""
}

func extractTelemetry(snap marketplace.SessionSnapshotV1) extractedTelemetry {
	var out extractedTelemetry
	byFile := map[string]*fileTouchAgg{}
	var fileOrder []string
	missingBinSeen := map[string]bool{}
	fgEditTurnsByFile := map[string]int{}

	getFile := func(f string) *fileTouchAgg {
		if agg, ok := byFile[f]; ok {
			return agg
		}
		agg := &fileTouchAgg{
			file:      f,
			runsSet:   map[int]bool{},
			seenHrefs: map[string]bool{},
		}
		byFile[f] = agg
		fileOrder = append(fileOrder, f)
		return agg
	}

	fgTurnCounter := 0
	for idx, r := range snap.Runs {
		runNum := idx + 1
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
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
		if r.IsBackground {
			out.bgDurationS += durS
		} else {
			out.fgDurationS += durS
		}

		// Pair tool_call + tool_result spans so each logical tool execution is counted once.
		var runOps []normalizedToolOp
		openCallIdx := -1
		for _, te := range r.Traces {
			kind := strings.ToLower(strings.TrimSpace(te.Kind))
			if kind != "tool_call" && kind != "tool_result" {
				continue
			}
			tName := nonEmpty(te.ToolName, "tool")
			cat := classifyToolCategory(tName)
			fTarget, rRange, cmdStr := parseToolArgs(te.Args, nonEmpty(r.Workspace, snap.Workspace))
			statusLow := strings.ToLower(strings.TrimSpace(te.Status))
			isErr := statusLow == "error" || strings.Contains(statusLow, "fail")
			exitCode := 0
			if m := nonZeroTextRe.FindStringSubmatch(te.Result); len(m) > 1 {
				if ec, cerr := strconv.Atoi(m[1]); cerr == nil && ec != 0 {
					isErr = true
					exitCode = ec
				}
			}
			isTrunc := strings.Contains(strings.ToLower(te.Result), "truncated") ||
				strings.Contains(strings.ToLower(te.Result), "output limit exceeded")

			if kind == "tool_call" {
				runOps = append(runOps, normalizedToolOp{
					runIdx:     runNum,
					runID:      r.RunID,
					runLabel:   label,
					stepHref:   stepHref,
					isBg:       r.IsBackground,
					toolName:   tName,
					category:   cat,
					fileTarget: fTarget,
					readRange:  rRange,
					cmdText:    cmdStr,
					durationMS: te.DurationMS,
					isError:    isErr,
					exitCode:   exitCode,
					truncated:  isTrunc,
					resultSnip: truncateRunes(nonEmpty(te.Result, te.Text), 140),
				})
				openCallIdx = len(runOps) - 1
			} else { // tool_result
				matched := -1
				if openCallIdx >= 0 && openCallIdx < len(runOps) && strings.EqualFold(runOps[openCallIdx].toolName, tName) {
					matched = openCallIdx
					openCallIdx = -1
				} else {
					for j := len(runOps) - 1; j >= 0 && j >= len(runOps)-6; j-- {
						if strings.EqualFold(runOps[j].toolName, tName) && runOps[j].resultSnip == "" {
							matched = j
							break
						}
					}
				}
				if matched >= 0 {
					if te.DurationMS > runOps[matched].durationMS {
						runOps[matched].durationMS = te.DurationMS
					}
					if isErr {
						runOps[matched].isError = true
					}
					if exitCode != 0 {
						runOps[matched].exitCode = exitCode
					}
					if isTrunc {
						runOps[matched].truncated = true
					}
					if runOps[matched].fileTarget == "" && fTarget != "" {
						runOps[matched].fileTarget = fTarget
						runOps[matched].readRange = rRange
					}
					if runOps[matched].cmdText == "" && cmdStr != "" {
						runOps[matched].cmdText = cmdStr
					}
					if te.Result != "" {
						runOps[matched].resultSnip = truncateRunes(te.Result, 140)
					}
				} else {
					runOps = append(runOps, normalizedToolOp{
						runIdx:     runNum,
						runID:      r.RunID,
						runLabel:   label,
						stepHref:   stepHref,
						isBg:       r.IsBackground,
						toolName:   tName,
						category:   cat,
						fileTarget: fTarget,
						readRange:  rRange,
						cmdText:    cmdStr,
						durationMS: te.DurationMS,
						isError:    isErr,
						exitCode:   exitCode,
						truncated:  isTrunc,
						resultSnip: truncateRunes(nonEmpty(te.Result, te.Text), 140),
					})
				}
			}
		}

		// Cross-reference recorded shell commands so exit codes and command-only runs are captured accurately.
		shellOpsCount := 0
		for i := range runOps {
			if runOps[i].category == "shell" {
				shellOpsCount++
			}
		}
		cmdCursor := 0
		for _, c := range r.Commands {
			cmdClean := strings.TrimSpace(c.Command)
			if cmdClean == "" {
				continue
			}
			ec := 0
			if c.ExitCode != nil {
				ec = *c.ExitCode
			}
			var dMS int64
			if c.DurationMS != nil {
				dMS = int64(*c.DurationMS)
			}
			if shellOpsCount == 0 {
				runOps = append(runOps, normalizedToolOp{
					runIdx:     runNum,
					runID:      r.RunID,
					runLabel:   label,
					stepHref:   stepHref,
					isBg:       r.IsBackground,
					toolName:   "shell",
					category:   "shell",
					cmdText:    cmdClean,
					durationMS: dMS,
					isError:    ec != 0,
					exitCode:   ec,
					resultSnip: truncateRunes(c.Note, 120),
				})
				continue
			}
			// Attach exit code onto matching shell op if not already marked.
			for k := cmdCursor; k < len(runOps); k++ {
				if runOps[k].category == "shell" {
					if runOps[k].cmdText == "" {
						runOps[k].cmdText = cmdClean
					}
					if ec != 0 {
						runOps[k].isError = true
						runOps[k].exitCode = ec
					}
					if dMS > runOps[k].durationMS {
						runOps[k].durationMS = dMS
					}
					cmdCursor = k + 1
					break
				}
			}
		}

		runReads := 0
		runEdits := 0
		runCmds := len(r.Commands)
		runErrs := 0
		editedInThisFG := map[string]bool{}

		for _, op := range runOps {
			out.ops = append(out.ops, op)
			out.totalToolOps++
			switch op.category {
			case "status":
				out.statusToolOps++
			case "read":
				out.readOps++
				runReads++
				if op.fileTarget != "" {
					agg := getFile(op.fileTarget)
					agg.reads++
					if !agg.runsSet[runNum] {
						agg.runsSet[runNum] = true
						agg.runsOrdered = append(agg.runsOrdered, runNum)
					}
					if op.readRange != "" && len(agg.readRanges) < 10 {
						agg.readRanges = append(agg.readRanges, fmt.Sprintf("R%d:%s", runNum, op.readRange))
					}
					if !agg.seenHrefs[stepHref] && len(agg.stepRefs) < 4 {
						agg.seenHrefs[stepHref] = true
						agg.stepRefs = append(agg.stepRefs, StepRef{Label: fmt.Sprintf("Run #%d", runNum), Href: stepHref})
					}
				}
			case "edit":
				out.editOps++
				runEdits++
				if op.fileTarget != "" {
					agg := getFile(op.fileTarget)
					agg.mutations++
					if op.isError {
						agg.failedEdits++
					}
					if !agg.runsSet[runNum] {
						agg.runsSet[runNum] = true
						agg.runsOrdered = append(agg.runsOrdered, runNum)
					}
					if !agg.seenHrefs[stepHref] && len(agg.stepRefs) < 4 {
						agg.seenHrefs[stepHref] = true
						agg.stepRefs = append(agg.stepRefs, StepRef{Label: fmt.Sprintf("Run #%d", runNum), Href: stepHref})
					}
					if !r.IsBackground {
						editedInThisFG[op.fileTarget] = true
					}
				}
			case "shell":
				out.shellOps++
				if runCmds == 0 {
					runCmds++
				}
				if op.isError {
					out.failedCmdOps++
				}
			}

			if op.isError {
				runErrs++
				exitLbl := "tool error"
				if op.exitCode != 0 {
					exitLbl = fmt.Sprintf("exit %d", op.exitCode)
				}
				wasted := maxInt(3, int(math.Round(float64(op.durationMS)/1000.0))+3)
				recovery := "Inspect error output and consolidate retry into a validated single call."
				summary := nonEmpty(op.cmdText, nonEmpty(op.fileTarget, op.resultSnip))
				if op.exitCode == 127 || strings.Contains(strings.ToLower(op.resultSnip), "command not found") {
					bin := detectMissingBinary(op.cmdText, op.resultSnip)
					if bin != "" && !missingBinSeen[bin] {
						missingBinSeen[bin] = true
						out.missingBins = append(out.missingBins, bin)
					}
					if bin != "" {
						recovery = fmt.Sprintf("Document in AGENTS.md that `%s` is unavailable; prefer `git grep -n` or standard POSIX tools.", bin)
					}
				} else if op.category == "edit" {
					recovery = "Read the exact target block once before editing so Target matches on the first pass."
				} else if op.category == "shell" {
					recovery = "Run targeted package builds/tests after completing all related file edits."
				}
				if len(out.errors) < 20 {
					out.errors = append(out.errors, ErrorAuditItem{
						RunIndex:    runNum,
						RunLabel:    truncateRunes(label, 44),
						ToolOrShell: op.toolName,
						Summary:     truncateRunes(nonEmpty(summary, op.toolName), 110),
						ExitLabel:   exitLbl,
						Recovery:    recovery,
						WastedS:     wasted,
						StepRef:     StepRef{Label: fmt.Sprintf("Run #%d", runNum), Href: stepHref},
					})
				}
			}

			if op.truncated && len(out.truncations) < 16 {
				target := nonEmpty(op.fileTarget, nonEmpty(truncateRunes(op.cmdText, 70), op.toolName))
				out.truncations = append(out.truncations, TruncationItem{
					RunIndex: runNum,
					RunLabel: truncateRunes(label, 44),
					ToolName: op.toolName,
					Target:   target,
					Impact:   "Output hit size limit, expanding context overhead and risking follow-up re-reads.",
					StepRef:  StepRef{Label: fmt.Sprintf("Run #%d", runNum), Href: stepHref},
				})
			}
		}

		productiveCalls := len(runOps) - countCategory(runOps, "status")
		if !r.IsBackground && productiveCalls > 0 && productiveCalls <= 2 && runEdits == 0 && len(snap.Runs) >= 4 {
			out.serialInspectRuns++
		}
		if r.IsBackground && (r.Killed || r.Outcome == contract.StepStatusError || runErrs > 0) {
			out.bgFailedRuns++
		}

		if !r.IsBackground && strings.TrimSpace(r.Prompt) != "" {
			fgTurnCounter++
			var editedList []string
			for f := range editedInThisFG {
				editedList = append(editedList, f)
				fgEditTurnsByFile[f]++
			}
			sort.Strings(editedList)
			out.prompts = append(out.prompts, PromptTurnItem{
				TurnNumber:  fgTurnCounter,
				RunLabel:    truncateRunes(label, 48),
				Duration:    formatSeconds(durS),
				Prompt:      truncateRunes(strings.TrimSpace(r.Prompt), 420),
				EditedFiles: editedList,
				StepHref:    stepHref,
			})
		}

		runAvoidable := maxInt(0, runErrs)
		if runReads >= 5 && runEdits == 0 {
			runAvoidable += runReads / 2
		}
		effNote := "Clean execution pass"
		if runErrs > 0 {
			effNote = fmt.Sprintf("%d error/retry event(s)", runErrs)
		} else if !r.IsBackground && productiveCalls > 0 && productiveCalls <= 2 && runEdits == 0 && len(snap.Runs) >= 4 {
			effNote = "Serial narrow inspection turn"
			runAvoidable++
		} else if runReads >= 5 {
			effNote = fmt.Sprintf("Heavy read pass (%d reads)", runReads)
		}

		out.runRows = append(out.runRows, RunMatrixRow{
			RunIndex:       runNum,
			RunID:          r.RunID,
			RunLabel:       truncateRunes(label, 48),
			Role:           role,
			IsBackground:   r.IsBackground,
			Model:          nonEmpty(r.Model, snap.Model),
			DurationS:      durS,
			Duration:       formatSeconds(durS),
			ToolCalls:      len(runOps),
			AvoidableCalls: runAvoidable,
			Reads:          runReads,
			Edits:          runEdits,
			Commands:       runCmds,
			Errors:         runErrs,
			Outcome:        nonEmpty(r.Outcome, "completed"),
			EfficiencyNote: effNote,
			StepHref:       stepHref,
		})
	}

	if out.fgDurationS == 0 && snap.DurationMS > 0 {
		out.fgDurationS = int(math.Round(float64(snap.DurationMS) / 1000.0))
	}

	for _, f := range fileOrder {
		out.files = append(out.files, byFile[f])
		if fgEditTurnsByFile[f] >= 2 {
			out.repeatedEditFiles = append(out.repeatedEditFiles, f)
		}
	}
	sort.Strings(out.repeatedEditFiles)
	return out
}

func countCategory(ops []normalizedToolOp, cat string) int {
	n := 0
	for _, op := range ops {
		if op.category == cat {
			n++
		}
	}
	return n
}

func synthesizeBaselineStride(snap marketplace.SessionSnapshotV1, tel extractedTelemetry) StructuredStride {
	var hotspots []FileChurnItem
	uniqueRead := 0
	uniqueMutated := 0
	piecewiseFiles := 0
	piecewiseAvoidableReads := 0
	cascadeFiles := 0
	cascadeAvoidableEdits := 0
	exploratoryUneditedReads := 0

	var piecewiseRefs []StepRef
	var cascadeRefs []StepRef

	for _, agg := range tel.files {
		if agg.reads > 0 {
			uniqueRead++
		}
		if agg.mutations > 0 {
			uniqueMutated++
		} else if agg.reads > 0 {
			exploratoryUneditedReads += agg.reads
		}
		total := agg.reads + agg.mutations
		optimal := 1
		if agg.reads > 0 && agg.mutations > 0 {
			optimal = 2
		}
		avoidable := maxInt(0, total-optimal)
		if agg.reads >= 3 && agg.reads > 1 {
			piecewiseFiles++
			piecewiseAvoidableReads += maxInt(1, agg.reads-1)
			if len(piecewiseRefs) < 4 && len(agg.stepRefs) > 0 {
				piecewiseRefs = append(piecewiseRefs, agg.stepRefs[0])
			}
		}
		if agg.mutations >= 3 || agg.failedEdits > 0 {
			cascadeFiles++
			cascadeAvoidableEdits += maxInt(1, agg.mutations-1) + agg.failedEdits
			if len(cascadeRefs) < 4 && len(agg.stepRefs) > 0 {
				cascadeRefs = append(cascadeRefs, agg.stepRefs[0])
			}
		}

		sev := "low"
		if avoidable >= 5 || agg.failedEdits > 0 || agg.reads >= 6 || agg.mutations >= 5 {
			sev = "high"
		} else if avoidable >= 2 || agg.reads >= 3 || agg.mutations >= 3 {
			sev = "medium"
		}

		note := "Clean single-pass read/write trajectory."
		switch {
		case agg.failedEdits > 0:
			note = fmt.Sprintf("%d failed edit attempt(s) across %d mutations; verify exact target block before patching.", agg.failedEdits, agg.mutations)
		case agg.reads >= 4 && agg.mutations >= 3:
			note = fmt.Sprintf("Read in %d slices and patched %d times across %d run(s); batch into 1 broad read + 1 consolidated edit.", agg.reads, agg.mutations, len(agg.runsOrdered))
		case agg.reads >= 3:
			note = fmt.Sprintf("Sliced across %d separate read calls instead of a single broad window.", agg.reads)
		case agg.mutations >= 3:
			note = fmt.Sprintf("Modified %d times incrementally; plan all hunks before writing.", agg.mutations)
		case agg.mutations == 0 && agg.reads >= 2:
			note = fmt.Sprintf("Re-read %d times without mutation.", agg.reads)
		}

		hotspots = append(hotspots, FileChurnItem{
			File:             agg.file,
			Severity:         sev,
			Reads:            agg.reads,
			Mutations:        agg.mutations,
			FailedEdits:      agg.failedEdits,
			TotalTouches:     total,
			OptimalTouches:   optimal,
			AvoidableTouches: avoidable,
			RunsTouched:      agg.runsOrdered,
			ReadRanges:       agg.readRanges,
			Note:             note,
			StepRefs:         agg.stepRefs,
		})
	}

	sevRank := map[string]int{"high": 0, "medium": 1, "low": 2}
	sort.SliceStable(hotspots, func(i, j int) bool {
		if sevRank[hotspots[i].Severity] != sevRank[hotspots[j].Severity] {
			return sevRank[hotspots[i].Severity] < sevRank[hotspots[j].Severity]
		}
		if hotspots[i].AvoidableTouches != hotspots[j].AvoidableTouches {
			return hotspots[i].AvoidableTouches > hotspots[j].AvoidableTouches
		}
		return hotspots[i].TotalTouches > hotspots[j].TotalTouches
	})
	if len(hotspots) > 24 {
		hotspots = hotspots[:24]
	}

	// 4-Pillar Deterministic Scoring (0..100)
	p1Penalty := piecewiseAvoidableReads*2 + maxInt(0, exploratoryUneditedReads-6)
	p1Score := clampInt(25-p1Penalty, 5, 25)
	p1Detail := fmt.Sprintf("%d read op(s) across %d file(s); %d avoidable piecewise slice(s).", tel.readOps, uniqueRead, piecewiseAvoidableReads)

	p2Penalty := cascadeAvoidableEdits*2 + tel.failedCmdOps*3
	p2Score := clampInt(30-p2Penalty, 5, 30)
	p2Detail := fmt.Sprintf("%d mutation(s) on %d file(s); %d cascade/retry edit(s) and %d failed command(s).", tel.editOps, uniqueMutated, cascadeAvoidableEdits, tel.failedCmdOps)

	p3Penalty := len(tel.missingBins)*4 + tel.serialInspectRuns*2 + tel.bgFailedRuns*4 + maxInt(0, len(tel.errors)-len(tel.missingBins))*2
	p3Score := clampInt(25-p3Penalty, 5, 25)
	p3Detail := fmt.Sprintf("%d shell/tool error(s), %d serial inspection turn(s), %d failed background task(s).", len(tel.errors), tel.serialInspectRuns, tel.bgFailedRuns)

	overheadPct := 0
	if tel.totalToolOps > 0 {
		overheadPct = int(math.Round(float64(tel.statusToolOps*100) / float64(tel.totalToolOps)))
	}
	excessStatusCalls := maxInt(0, tel.statusToolOps-maxInt(4, tel.totalToolOps/7))
	p4Penalty := len(tel.truncations)*2 + excessStatusCalls/3
	p4Score := clampInt(20-p4Penalty, 4, 20)
	p4Detail := fmt.Sprintf("%d truncated output(s); %d status/checklist call(s) (%d%% of tool ops).", len(tel.truncations), tel.statusToolOps, overheadPct)

	totalScore := p1Score + p2Score + p3Score + p4Score
	verdict := VerdictPeakStride
	verdictReason := "Direct file reads, consolidated edits, and clean verification with minimal retry waste."
	if totalScore < 60 {
		verdict = VerdictLoopHeavy
		verdictReason = "Significant time and tool calls were spent on piecewise file reads, micro-edit cascades, or mid-session CLI retries."
	} else if totalScore < 85 {
		verdict = VerdictTightenGuidance
		verdictReason = "Completed goals cleanly, with recoverable loops in file-read batching, incremental edits, or repository CLI rules."
	}

	// Findings, Simulator & AGENTS.md Rules
	var findings []FindingItem
	var sim []SimulatorOption
	var rules []AgentsMDRule

	readSavedS := piecewiseAvoidableReads * 4
	if piecewiseFiles > 0 {
		topFiles := topFileNames(hotspots, func(h FileChurnItem) bool { return h.Reads >= 3 }, 3)
		findings = append(findings, FindingItem{
			ID:             "piecewise-reads",
			Severity:       ternaryStr(piecewiseAvoidableReads >= 6, "high", "medium"),
			Category:       "Piecewise Read",
			Title:          fmt.Sprintf("Piecewise file slicing across %d file(s) (%d avoidable reads)", piecewiseFiles, piecewiseAvoidableReads),
			WastedSeconds:  readSavedS,
			AvoidableCalls: piecewiseAvoidableReads,
			Evidence:       fmt.Sprintf("High-churn targets (%s) were read in narrow line windows across multiple turns instead of 600–800 line reads.", strings.Join(topFiles, ", ")),
			ShorterPath:    "Issue parallel full-file or 600–800 line range reads on the opening turn before editing.",
			StepRefs:       piecewiseRefs,
		})
		sim = append(sim, SimulatorOption{
			ID:           "batch_reads",
			Label:        "Batch broad file reads (600–800 lines per call)",
			Detail:       fmt.Sprintf("Collapse %d narrow slice reads across %s into single-pass reads.", piecewiseAvoidableReads, strings.Join(topFiles, ", ")),
			SavedSeconds: readSavedS,
			SavedCalls:   piecewiseAvoidableReads,
			BonusPoints:  minInt(25-p1Score, maxInt(3, piecewiseAvoidableReads*2)),
			DefaultOn:    true,
		})
		rules = append(rules, AgentsMDRule{
			Title:         "Read Broad File Windows Instead of Narrow Slices",
			TriggeredBy:   fmt.Sprintf("%d avoidable read calls across %d file(s)", piecewiseAvoidableReads, piecewiseFiles),
			SavedEstimate: fmt.Sprintf("~%s & %d tool calls", formatSeconds(readSavedS), piecewiseAvoidableReads),
			Snippet:       "- **Batch File Reads:** Read whole files up to 800 lines in one call (and batch independent files in parallel) rather than stepping through 80–150 line slices.",
		})
	}

	editSavedS := cascadeAvoidableEdits * 6
	if cascadeFiles > 0 {
		topEdited := topFileNames(hotspots, func(h FileChurnItem) bool { return h.Mutations >= 3 || h.FailedEdits > 0 }, 3)
		findings = append(findings, FindingItem{
			ID:             "micro-edit-cascades",
			Severity:       ternaryStr(cascadeAvoidableEdits >= 5, "high", "medium"),
			Category:       "Edit Cascade",
			Title:          fmt.Sprintf("Incremental micro-edit cascades on %d file(s) (%d avoidable edits)", cascadeFiles, cascadeAvoidableEdits),
			WastedSeconds:  editSavedS,
			AvoidableCalls: cascadeAvoidableEdits,
			Evidence:       fmt.Sprintf("Files (%s) underwent repeated sequential patches and re-compilations instead of a planned single-pass edit.", strings.Join(topEdited, ", ")),
			ShorterPath:    "Design all struct, handler, and template changes per file upfront, apply them in one turn, then run verification once.",
			StepRefs:       cascadeRefs,
		})
		sim = append(sim, SimulatorOption{
			ID:           "consolidate_edits",
			Label:        "Consolidate per-file micro-edits into single-pass patches",
			Detail:       fmt.Sprintf("Eliminate %d incremental edit/re-read cycles across %s.", cascadeAvoidableEdits, strings.Join(topEdited, ", ")),
			SavedSeconds: editSavedS,
			SavedCalls:   cascadeAvoidableEdits,
			BonusPoints:  minInt(30-p2Score, maxInt(4, cascadeAvoidableEdits*2)),
			DefaultOn:    true,
		})
		rules = append(rules, AgentsMDRule{
			Title:         "Consolidate Per-File Edits Before Running Builds",
			TriggeredBy:   fmt.Sprintf("%d incremental/failed mutations on %d file(s)", cascadeAvoidableEdits, cascadeFiles),
			SavedEstimate: fmt.Sprintf("~%s & %d tool calls", formatSeconds(editSavedS), cascadeAvoidableEdits),
			Snippet:       "- **Single-Pass File Edits:** Plan all hunks for a target file before editing and batch independent file edits in a single turn before running build or test commands.",
		})
	}

	errSavedS := 0
	for _, e := range tel.errors {
		errSavedS += e.WastedS
	}
	if len(tel.errors) > 0 {
		var errRefs []StepRef
		for i := 0; i < len(tel.errors) && i < 3; i++ {
			errRefs = append(errRefs, tel.errors[i].StepRef)
		}
		title := fmt.Sprintf("%d mid-session command/tool error(s) and retry turn(s)", len(tel.errors))
		evidence := fmt.Sprintf("First recorded failure in %s (`%s`): %s", tel.errors[0].RunLabel, tel.errors[0].ExitLabel, tel.errors[0].Summary)
		ruleSnippet := "- **Shell & Test Discipline:** Chain dependent checks with `&&` and verify package compilation before running full integration suites."
		if len(tel.missingBins) > 0 {
			title = fmt.Sprintf("Missing CLI binary probe(s) (%s) + %d total error event(s)", strings.Join(tel.missingBins, ", "), len(tel.errors))
			ruleSnippet = fmt.Sprintf("- **Repository Search & Shell Tools:** `%s` is not guaranteed in all environments; use `git grep -n` and `git ls-files` directly instead of probing missing binaries.", strings.Join(tel.missingBins, "`, `"))
		}
		findings = append(findings, FindingItem{
			ID:             "cli-error-retries",
			Severity:       ternaryStr(len(tel.errors) >= 3 || tel.bgFailedRuns > 0, "high", "medium"),
			Category:       "CLI Retry",
			Title:          title,
			WastedSeconds:  errSavedS,
			AvoidableCalls: len(tel.errors),
			Evidence:       evidence,
			ShorterPath:    "Codify available CLI tools and exact test flags in AGENTS.md so agents succeed on the first invocation.",
			StepRefs:       errRefs,
		})
		sim = append(sim, SimulatorOption{
			ID:           "eliminate_cli_retries",
			Label:        "Eliminate failed CLI probes & test-retry loops via AGENTS.md",
			Detail:       fmt.Sprintf("Prevent %d failed command/tool execution(s) and follow-up repair turns.", len(tel.errors)),
			SavedSeconds: errSavedS,
			SavedCalls:   len(tel.errors),
			BonusPoints:  minInt(25-p3Score, maxInt(3, len(tel.errors)*3)),
			DefaultOn:    true,
		})
		rules = append(rules, AgentsMDRule{
			Title:         "Document Exact CLI Search & Test Commands",
			TriggeredBy:   fmt.Sprintf("%d error/retry event(s)", len(tel.errors)),
			SavedEstimate: fmt.Sprintf("~%s & %d retries", formatSeconds(errSavedS), len(tel.errors)),
			Snippet:       ruleSnippet,
		})
	}

	overheadSavedS := tel.serialInspectRuns*7 + excessStatusCalls*2
	overheadSavedCalls := tel.serialInspectRuns + excessStatusCalls
	if overheadSavedCalls > 0 {
		findings = append(findings, FindingItem{
			ID:             "turn-status-overhead",
			Severity:       "low",
			Category:       "Turn Overhead",
			Title:          fmt.Sprintf("%d serial inspection turn(s) and %d excess status update(s)", tel.serialInspectRuns, excessStatusCalls),
			WastedSeconds:  overheadSavedS,
			AvoidableCalls: overheadSavedCalls,
			Evidence:       fmt.Sprintf("Status/checklist updates accounted for %d/%d tool calls (%d%%), alongside %d narrow 1–2 call turn(s).", tel.statusToolOps, tel.totalToolOps, overheadPct, tel.serialInspectRuns),
			ShorterPath:    "Always pair status updates in parallel with substantive read/edit calls and batch independent lookups.",
		})
		sim = append(sim, SimulatorOption{
			ID:           "parallel_batching",
			Label:        "Parallelize lookups & pair status calls with substantive tools",
			Detail:       "Eliminate standalone status turns and serial 1-file inspection round-trips.",
			SavedSeconds: overheadSavedS,
			SavedCalls:   overheadSavedCalls,
			BonusPoints:  minInt(20-p4Score, maxInt(2, overheadSavedCalls/2)),
			DefaultOn:    true,
		})
	}

	if len(tel.truncations) > 0 {
		findings = append(findings, FindingItem{
			ID:             "truncated-outputs",
			Severity:       "low",
			Category:       "Output Bloat",
			Title:          fmt.Sprintf("%d tool output(s) hit truncation limits", len(tel.truncations)),
			WastedSeconds:  len(tel.truncations) * 3,
			AvoidableCalls: len(tel.truncations),
			Evidence:       fmt.Sprintf("Large un-scoped outputs (e.g. `%s` in %s) were truncated mid-stream.", tel.truncations[0].Target, tel.truncations[0].RunLabel),
			ShorterPath:    "Scope `git grep -n` to target subdirectories and pass `-run` filters when running verbose test suites.",
		})
	}

	if len(findings) == 0 {
		findings = append(findings, FindingItem{
			ID:             "clean-stride",
			Severity:       "verified",
			Category:       "Clean Path",
			Title:          "Direct single-pass trajectory with zero retry loops",
			WastedSeconds:  0,
			AvoidableCalls: 0,
			Evidence:       fmt.Sprintf("Executed %d tool call(s) across %d run(s) without piecewise re-reads, edit cascades, or command errors.", tel.totalToolOps, len(snap.Runs)),
			ShorterPath:    "Keep current AGENTS.md conventions in place.",
		})
	}

	fgS := maxInt(tel.fgDurationS, 1)
	rawRecS := readSavedS + editSavedS + errSavedS + overheadSavedS
	maxCapS := int(math.Round(float64(fgS) * 0.65))
	recoverableS := minInt(rawRecS, maxCapS)
	if tel.fgDurationS == 0 {
		recoverableS = 0
		fgS = 0
	}
	optimalS := maxInt(0, fgS-recoverableS)
	recPct := 0
	if fgS > 0 {
		recPct = int(math.Round(float64(recoverableS*100) / float64(fgS)))
	}

	// Optional What-If simulator toggle for merging multi-turn follow-up prompts
	mergedPromptSavedS := 0
	if len(tel.prompts) >= 2 && len(tel.repeatedEditFiles) > 0 {
		mergedPromptSavedS = minInt(maxInt(12, optimalS/4), maxInt(12, len(tel.repeatedEditFiles)*18))
		sim = append(sim, SimulatorOption{
			ID:           "single_pass_prompt",
			Label:        fmt.Sprintf("Front-load %d iterative prompt turns into a single spec-complete prompt", len(tel.prompts)),
			Detail:       fmt.Sprintf("Avoids reopening %d file(s) (%s) across follow-up turns.", len(tel.repeatedEditFiles), strings.Join(tel.repeatedEditFiles[:minInt(3, len(tel.repeatedEditFiles))], ", ")),
			SavedSeconds: mergedPromptSavedS,
			SavedCalls:   len(tel.repeatedEditFiles) * 2,
			BonusPoints:  minInt(100-totalScore, 6),
			DefaultOn:    false,
		})
	}
	mergedPromptTotalS := maxInt(0, optimalS-mergedPromptSavedS)

	avoidableCalls := piecewiseAvoidableReads + cascadeAvoidableEdits + len(tel.errors) + overheadSavedCalls
	if tel.totalToolOps > 0 && avoidableCalls > tel.totalToolOps*3/4 {
		avoidableCalls = tel.totalToolOps * 3 / 4
	}
	avoidablePct := 0
	if tel.totalToolOps > 0 {
		avoidablePct = int(math.Round(float64(avoidableCalls*100) / float64(tel.totalToolOps)))
	}

	if len(rules) == 0 {
		rules = append(rules, AgentsMDRule{
			Title:         "Preserve Parallel Read & Single-Pass Edit Discipline",
			TriggeredBy:   "Baseline repository efficiency standard",
			SavedEstimate: "Keeps future sessions at 85+ Peak Stride",
			Snippet:       "- **Work Efficiently:** Batch independent file reads in one turn, apply complete per-file edits before compiling, and run targeted package tests with `&&`.",
		})
	}

	// Time Budget Breakdown
	churnS := minInt(recoverableS, readSavedS+editSavedS)
	retryS := minInt(maxInt(0, recoverableS-churnS), errSavedS)
	overS := maxInt(0, recoverableS-churnS-retryS)
	prodS := maxInt(0, fgS-churnS-retryS-overS)
	denom := maxInt(1, fgS)
	budget := []BudgetSegment{
		{Label: "Productive Implementation & Verification", Seconds: prodS, Pct: int(math.Round(float64(prodS*100) / float64(denom))), Kind: "productive"},
		{Label: "Piecewise Read & Micro-Edit Churn", Seconds: churnS, Pct: int(math.Round(float64(churnS*100) / float64(denom))), Kind: "churn"},
		{Label: "Command & Tool Error Retries", Seconds: retryS, Pct: int(math.Round(float64(retryS*100) / float64(denom))), Kind: "retry"},
		{Label: "Serial Turn & Status Overhead", Seconds: overS, Pct: int(math.Round(float64(overS*100) / float64(denom))), Kind: "overhead"},
	}

	fgRuns := 0
	bgRuns := 0
	for _, r := range snap.Runs {
		if r.IsBackground {
			bgRuns++
		} else {
			fgRuns++
		}
	}

	metrics := SummaryMetrics{
		ForegroundDurationS:       fgS,
		ForegroundDurationLabel:   formatSeconds(fgS),
		RecoverableDurationS:      recoverableS,
		RecoverableDurationLabel:  formatSeconds(recoverableS),
		RecoverablePct:            recPct,
		OptimalDurationS:          optimalS,
		OptimalDurationLabel:      formatSeconds(optimalS),
		MergedPromptDurationS:     mergedPromptTotalS,
		MergedPromptDurationLabel: formatSeconds(mergedPromptTotalS),
		TotalRuns:                 len(snap.Runs),
		ForegroundRuns:            fgRuns,
		BackgroundRuns:            bgRuns,
		TotalSteps:                snap.StepCount,
		TotalToolExecutions:       tel.totalToolOps,
		AvoidableToolExecutions:   avoidableCalls,
		AvoidableToolPct:          avoidablePct,
		UniqueFilesRead:           uniqueRead,
		UniqueFilesMutated:        uniqueMutated,
		ErrorCount:                len(tel.errors),
		TruncationCount:           len(tel.truncations),
	}

	pillars := []PillarScore{
		{Name: "Read Directness", Score: p1Score, Max: 25, Detail: p1Detail},
		{Name: "Edit & Build Cleanliness", Score: p2Score, Max: 30, Detail: p2Detail},
		{Name: "Batching & CLI Discipline", Score: p3Score, Max: 25, Detail: p3Detail},
		{Name: "Signal-to-Overhead Ratio", Score: p4Score, Max: 20, Detail: p4Detail},
	}

	playbook := buildPromptPlaybook(snap, tel)
	diag := buildStrideDiagram(snap, tel, metrics, piecewiseAvoidableReads, cascadeAvoidableEdits)

	repoInfo := nonEmpty(snap.GitRepo, "workspace")
	if snap.GitBranch != "" {
		repoInfo += "@" + snap.GitBranch
	}
	tldr := fmt.Sprintf("Scored **%d/100 (%s)** across %d run(s) and %d tool execution(s) on `%s` (%s foreground time). ",
		totalScore, verdict, len(snap.Runs), tel.totalToolOps, repoInfo, metrics.ForegroundDurationLabel)
	if recoverableS > 0 || avoidableCalls > 0 {
		tldr += fmt.Sprintf("Stride identified **%s (%d%%)** of recoverable wall-clock time and **%d (%d%%)** avoidable tool executions — driven by %s.",
			metrics.RecoverableDurationLabel, recPct, avoidableCalls, avoidablePct, strings.ToLower(verdictReason))
	} else {
		tldr += verdictReason
	}

	ss := StructuredStride{
		Score:          totalScore,
		Verdict:        verdict,
		VerdictReason:  verdictReason,
		TLDR:           tldr,
		Pillars:        pillars,
		Metrics:        metrics,
		Simulator:      sim,
		TimeBudget:     budget,
		Hotspots:       hotspots,
		Findings:       findings,
		Diagram:        diag,
		Errors:         tel.errors,
		Truncations:    tel.truncations,
		AgentsMDRules:  rules,
		PromptPlaybook: playbook,
		RunMatrix:      tel.runRows,
	}
	ss.CombinedAgentsMD = CompileAgentsMD(snap, ss)
	return ss
}

func buildPromptPlaybook(snap marketplace.SessionSnapshotV1, tel extractedTelemetry) PromptPlaybookSection {
	if len(tel.prompts) == 0 {
		return PromptPlaybookSection{
			SharpenedPrompt: fmt.Sprintf("Implement %s across the target package in a single pass: read full target files in parallel, apply consolidated edits, and run package tests once to verify.", nonEmpty(snap.Title, snap.SessionID)),
			WhyFaster:       "Front-loading acceptance criteria and verification commands eliminates mid-session discovery turns.",
		}
	}
	if len(tel.prompts) == 1 {
		baseP := tel.prompts[0].Prompt
		sharpened := baseP
		if len(tel.files) > 0 {
			mutFiles := make([]string, 0, 4)
			for _, f := range tel.files {
				if f.mutations > 0 && len(mutFiles) < 4 {
					mutFiles = append(mutFiles, f.file)
				}
			}
			if len(mutFiles) > 0 {
				sharpened += "\n\nTarget files: " + strings.Join(mutFiles, ", ") + "\nRead target files in full upfront, apply all edits in one pass, and run tests once."
			}
		}
		return PromptPlaybookSection{
			ActualPrompts:   tel.prompts,
			RepeatedFiles:   tel.repeatedEditFiles,
			SharpenedPrompt: sharpened,
			WhyFaster:       "Naming target files and verification expectations upfront avoids exploratory file slicing.",
		}
	}

	var bulletGoals []string
	for i, pt := range tel.prompts {
		if i >= 6 {
			break
		}
		clean := strings.ReplaceAll(pt.Prompt, "\n", " ")
		bulletGoals = append(bulletGoals, fmt.Sprintf("%d. %s", i+1, truncateRunes(clean, 180)))
	}
	sharpened := fmt.Sprintf("Complete the %s changes in a single coordinated pass covering all requirements upfront:\n%s",
		nonEmpty(snap.Title, "feature"), strings.Join(bulletGoals, "\n"))
	if len(tel.repeatedEditFiles) > 0 {
		sharpened += "\n\nTouch shared files (" + strings.Join(tel.repeatedEditFiles[:minInt(4, len(tel.repeatedEditFiles))], ", ") + ") once rather than re-editing across follow-up turns, then run build & tests."
	}

	why := fmt.Sprintf("Consolidating %d sequential prompt turns into one specification avoids re-reading and re-patching %d overlapping file(s).",
		len(tel.prompts), len(tel.repeatedEditFiles))
	if len(tel.repeatedEditFiles) == 0 {
		why = fmt.Sprintf("Combining %d sequential prompt turns lets the agent batch repository reads and verification into a single pass.", len(tel.prompts))
	}
	return PromptPlaybookSection{
		ActualPrompts:   tel.prompts,
		RepeatedFiles:   tel.repeatedEditFiles,
		SharpenedPrompt: sharpened,
		WhyFaster:       why,
	}
}

func buildStrideDiagram(
	snap marketplace.SessionSnapshotV1,
	tel extractedTelemetry,
	m SummaryMetrics,
	avoidableReads int,
	avoidableEdits int,
) StrideDiagram {
	actual := []DiagramPhaseNode{
		{
			ID:       "A1",
			Label:    "Discovery & File Reads",
			Sublabel: fmt.Sprintf("%d reads · %d files", tel.readOps, m.UniqueFilesRead),
			Kind:     ternaryStr(avoidableReads >= 3, "churn", "normal"),
		},
		{
			ID:       "A2",
			Label:    "Edit & Patch Loop",
			Sublabel: fmt.Sprintf("%d edits · %d files", tel.editOps, m.UniqueFilesMutated),
			Kind:     ternaryStr(avoidableEdits >= 3, "churn", "normal"),
		},
		{
			ID:       "A3",
			Label:    "CLI & Test Verification",
			Sublabel: fmt.Sprintf("%d cmds · %d err(s)", tel.shellOps, m.ErrorCount),
			Kind:     ternaryStr(m.ErrorCount > 0, "error", "normal"),
		},
		{
			ID:       "A4",
			Label:    "Recorded Completion",
			Sublabel: fmt.Sprintf("%s · %d calls", m.ForegroundDurationLabel, m.TotalToolExecutions),
			Kind:     "normal",
		},
	}

	optReads := maxInt(1, tel.readOps-avoidableReads)
	optEdits := maxInt(0, tel.editOps-avoidableEdits)
	optCalls := maxInt(1, m.TotalToolExecutions-m.AvoidableToolExecutions)

	optimal := []DiagramPhaseNode{
		{
			ID:       "O1",
			Label:    "Parallel Broad Reads",
			Sublabel: fmt.Sprintf("%d broad read(s)", optReads),
			Kind:     "optimal",
		},
		{
			ID:       "O2",
			Label:    "Single-Pass Edits",
			Sublabel: fmt.Sprintf("%d consolidated edit(s)", optEdits),
			Kind:     "optimal",
		},
		{
			ID:       "O3",
			Label:    "First-Try Verification",
			Sublabel: "0 CLI retries · AGENTS.md",
			Kind:     "optimal",
		},
		{
			ID:       "O4",
			Label:    "Shorter-Path Finish",
			Sublabel: fmt.Sprintf("%s · %d calls", m.OptimalDurationLabel, optCalls),
			Kind:     "optimal",
		},
	}

	var callouts []DiagramCallout
	if avoidableReads > 0 {
		callouts = append(callouts, DiagramCallout{
			FromActualIndex:  0,
			ToOptimalIndex:   0,
			SavedDescription: fmt.Sprintf("-%d slice reads", avoidableReads),
		})
	}
	if avoidableEdits > 0 {
		callouts = append(callouts, DiagramCallout{
			FromActualIndex:  1,
			ToOptimalIndex:   1,
			SavedDescription: fmt.Sprintf("-%d micro-edits", avoidableEdits),
		})
	}
	if m.ErrorCount > 0 {
		callouts = append(callouts, DiagramCallout{
			FromActualIndex:  2,
			ToOptimalIndex:   2,
			SavedDescription: fmt.Sprintf("-%d error retries", m.ErrorCount),
		})
	}
	if m.RecoverableDurationS > 0 {
		callouts = append(callouts, DiagramCallout{
			FromActualIndex:  3,
			ToOptimalIndex:   3,
			SavedDescription: fmt.Sprintf("Save %s (%d%%)", m.RecoverableDurationLabel, m.RecoverablePct),
		})
	}

	var mm strings.Builder
	mm.WriteString("flowchart LR\n")
	mm.WriteString("  subgraph Recorded[\"Recorded Trajectory (" + m.ForegroundDurationLabel + ")\"]\n")
	for i, n := range actual {
		fmt.Fprintf(&mm, "    %s[\"%s (%s)\"]\n", n.ID, cleanMermaidLabel(n.Label), cleanMermaidLabel(n.Sublabel))
		if i > 0 {
			fmt.Fprintf(&mm, "    %s --> %s\n", actual[i-1].ID, n.ID)
		}
	}
	mm.WriteString("  end\n")
	mm.WriteString("  subgraph Shorter[\"Shorter Path (" + m.OptimalDurationLabel + ")\"]\n")
	for i, n := range optimal {
		fmt.Fprintf(&mm, "    %s[\"%s (%s)\"]\n", n.ID, cleanMermaidLabel(n.Label), cleanMermaidLabel(n.Sublabel))
		if i > 0 {
			fmt.Fprintf(&mm, "    %s --> %s\n", optimal[i-1].ID, n.ID)
		}
	}
	mm.WriteString("  end\n")
	for _, c := range callouts {
		if c.FromActualIndex < len(actual) && c.ToOptimalIndex < len(optimal) {
			fmt.Fprintf(&mm, "  %s -.->|%s| %s\n", actual[c.FromActualIndex].ID, cleanMermaidLabel(c.SavedDescription), optimal[c.ToOptimalIndex].ID)
		}
	}

	return StrideDiagram{
		Title:        "Recorded Trajectory vs Shorter Path",
		Caption:      "Dual-lane comparison derived strictly from 23step tool spans, file touch counts, and command outcomes.",
		Mermaid:      strings.TrimRight(mm.String(), "\n"),
		ActualNodes:  actual,
		OptimalNodes: optimal,
		Callouts:     callouts,
	}
}

// Generate computes deterministic grounded efficiency metrics and optionally enriches
// narrative findings, AGENTS.md rules, and prompt playbooks via Vertex AI Gemini.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerationResult, error) {
	tel := extractTelemetry(snap)
	base := synthesizeBaselineStride(snap, tel)

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if vertexRes, err := g.callVertexGemini(ctx, snap, base); err == nil {
			merged := mergeVertexStride(vertexRes.Structured, base, snap)
			md := CompileMarkdown(snap, merged)
			return GenerationResult{
				Structured:   merged,
				Markdown:     md,
				AgentsMD:     merged.CombinedAgentsMD,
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
		AgentsMD:    base.CombinedAgentsMD,
		VertexModel: g.cfg.Model + " (stride-synthesizer)",
	}, nil
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	baseline StructuredStride,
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
		"session_id":      snap.SessionID,
		"title":           snap.Title,
		"git_repo":        snap.GitRepo,
		"git_branch":      snap.GitBranch,
		"harness":         snap.Harness,
		"model":           snap.Model,
		"score":           baseline.Score,
		"verdict":         baseline.Verdict,
		"metrics":         baseline.Metrics,
		"pillars":         baseline.Pillars,
		"hotspots":        baseline.Hotspots[:minInt(10, len(baseline.Hotspots))],
		"findings":        baseline.Findings,
		"errors":          baseline.Errors,
		"agents_md_rules": baseline.AgentsMDRules,
		"prompt_playbook": baseline.PromptPlaybook,
	})

	sysPrompt := `You are Stride, an execution-efficiency and shorter-path advisor built into 23step.
Using ONLY the provided 23step session efficiency digest (never invent unrecorded files or commands), refine StructuredStride JSON:
1. Keep numeric scores, metrics, hotspots, and run_matrix grounded in the baseline.
2. Sharpen verdict_reason, tldr, findings[].shorter_path, agents_md_rules[].snippet (concrete markdown bullets ready to paste into AGENTS.md), and prompt_playbook.sharpened_prompt.
3. Return strict JSON matching StructuredStride.`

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
				"parts": []map[string]any{{"text": "23step Session Efficiency Digest:\n" + string(digestBytes)}},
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

	var ss StructuredStride
	if err := json.Unmarshal([]byte(jsonText), &ss); err != nil {
		return GenerationResult{}, err
	}
	return GenerationResult{
		Structured:   ss,
		VertexModel:  g.cfg.Model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount,
	}, nil
}

func mergeVertexStride(v StructuredStride, base StructuredStride, snap marketplace.SessionSnapshotV1) StructuredStride {
	out := base
	if strings.TrimSpace(v.VerdictReason) != "" {
		out.VerdictReason = strings.TrimSpace(v.VerdictReason)
	}
	if strings.TrimSpace(v.TLDR) != "" {
		out.TLDR = strings.TrimSpace(v.TLDR)
	}
	if len(v.Findings) == len(base.Findings) {
		for i := range out.Findings {
			if strings.TrimSpace(v.Findings[i].ShorterPath) != "" {
				out.Findings[i].ShorterPath = strings.TrimSpace(v.Findings[i].ShorterPath)
			}
		}
	}
	if len(v.AgentsMDRules) > 0 {
		out.AgentsMDRules = v.AgentsMDRules
	}
	if strings.TrimSpace(v.PromptPlaybook.SharpenedPrompt) != "" {
		out.PromptPlaybook.SharpenedPrompt = strings.TrimSpace(v.PromptPlaybook.SharpenedPrompt)
	}
	if strings.TrimSpace(v.PromptPlaybook.WhyFaster) != "" {
		out.PromptPlaybook.WhyFaster = strings.TrimSpace(v.PromptPlaybook.WhyFaster)
	}
	out.CombinedAgentsMD = CompileAgentsMD(snap, out)
	return out
}

// CompileAgentsMD formats all recommended AGENTS.md snippets into a single copy-ready block.
func CompileAgentsMD(snap marketplace.SessionSnapshotV1, ss StructuredStride) string {
	var b strings.Builder
	repo := nonEmpty(snap.GitRepo, "Repository")
	fmt.Fprintf(&b, "## Stride Shorter-Path Rules (%s)\n\n", repo)
	for _, r := range ss.AgentsMDRules {
		snip := strings.TrimSpace(r.Snippet)
		if snip == "" {
			continue
		}
		if !strings.HasPrefix(snip, "-") && !strings.HasPrefix(snip, "*") {
			snip = "- " + snip
		}
		b.WriteString(snip + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// CompileMarkdown renders the portable 8-section Stride efficiency audit in GitHub-Flavored Markdown.
func CompileMarkdown(snap marketplace.SessionSnapshotV1, ss StructuredStride) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Stride Efficiency Audit: %s\n\n", nonEmpty(snap.Title, snap.SessionID))
	fmt.Fprintf(&b, "**Stride Score:** %d/100 (%s) — %s  \n", ss.Score, ss.Verdict, ss.VerdictReason)
	fmt.Fprintf(&b, "**Session:** `%s` (r%d) · **Repo:** `%s` · **Foreground Time:** %s · **Recoverable:** %s (%d%%) · **Avoidable Calls:** %d/%d (%d%%)\n\n",
		snap.SessionID, maxInt(1, snap.SessionRevision), nonEmpty(snap.GitRepo, "workspace"),
		ss.Metrics.ForegroundDurationLabel, ss.Metrics.RecoverableDurationLabel, ss.Metrics.RecoverablePct,
		ss.Metrics.AvoidableToolExecutions, ss.Metrics.TotalToolExecutions, ss.Metrics.AvoidableToolPct)

	b.WriteString("## 1. Executive Summary & Pillar Breakdown\n\n")
	b.WriteString(strings.TrimSpace(ss.TLDR) + "\n\n")
	if len(ss.Pillars) > 0 {
		b.WriteString("| Pillar | Score | Assessment |\n| --- | --- | --- |\n")
		for _, p := range ss.Pillars {
			fmt.Fprintf(&b, "| **%s** | %d / %d | %s |\n", escapePipe(p.Name), p.Score, p.Max, escapePipe(p.Detail))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 2. Anti-Patterns & Avoidable Loops\n\n")
	for _, f := range ss.Findings {
		fmt.Fprintf(&b, "- **[%s · %s] %s** (-%s, -%d calls)\n  - *Evidence:* %s\n  - *Shorter Path:* %s\n",
			strings.ToUpper(f.Severity), f.Category, f.Title, formatSeconds(f.WastedSeconds), f.AvoidableCalls, f.Evidence, f.ShorterPath)
	}
	b.WriteString("\n")

	b.WriteString("## 3. File Churn Heatmap\n\n")
	if len(ss.Hotspots) == 0 {
		b.WriteString("_No file read or edit tool calls recorded in this session._\n\n")
	} else {
		b.WriteString("| Severity | File | Reads | Mutations | Optimal | Avoidable | Notes |\n| --- | --- | --- | --- | --- | --- | --- |\n")
		for _, h := range ss.Hotspots {
			fmt.Fprintf(&b, "| `%s` | `%s` | %d | %d | %d | **%d** | %s |\n",
				h.Severity, escapePipe(h.File), h.Reads, h.Mutations, h.OptimalTouches, h.AvoidableTouches, escapePipe(h.Note))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 4. Trajectory vs Shorter Path\n\n")
	if strings.TrimSpace(ss.Diagram.Mermaid) != "" {
		b.WriteString("```mermaid\n" + strings.TrimSpace(ss.Diagram.Mermaid) + "\n```\n\n")
	}

	b.WriteString("## 5. Error & Truncation Audit\n\n")
	if len(ss.Errors) == 0 && len(ss.Truncations) == 0 {
		b.WriteString("_Zero mid-session tool errors or truncated outputs recorded._\n\n")
	} else {
		for _, e := range ss.Errors {
			fmt.Fprintf(&b, "- **%s** (`%s` · %s): `%s` — *Recovery:* %s\n", e.RunLabel, e.ToolOrShell, e.ExitLabel, e.Summary, e.Recovery)
		}
		for _, tr := range ss.Truncations {
			fmt.Fprintf(&b, "- **Truncated output in %s** (`%s` on `%s`): %s\n", tr.RunLabel, tr.ToolName, tr.Target, tr.Impact)
		}
		b.WriteString("\n")
	}

	b.WriteString("## 6. Copy-Ready AGENTS.md Rules\n\n")
	b.WriteString("```markdown\n" + strings.TrimSpace(ss.CombinedAgentsMD) + "\n```\n\n")

	b.WriteString("## 7. Single-Pass Prompt Playbook\n\n")
	if strings.TrimSpace(ss.PromptPlaybook.WhyFaster) != "" {
		b.WriteString(ss.PromptPlaybook.WhyFaster + "\n\n")
	}
	if strings.TrimSpace(ss.PromptPlaybook.SharpenedPrompt) != "" {
		b.WriteString("```text\n" + strings.TrimSpace(ss.PromptPlaybook.SharpenedPrompt) + "\n```\n\n")
	}

	b.WriteString("## 8. Run Efficiency Matrix\n\n")
	b.WriteString("| # | Run | Role | Duration | Tool Calls | Avoidable | Reads | Edits | Errors | Note |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range ss.RunMatrix {
		fmt.Fprintf(&b, "| %d | [%s](%s) | %s | %s | %d | %d | %d | %d | %d | %s |\n",
			r.RunIndex, escapePipe(r.RunLabel), r.StepHref, escapePipe(r.Role),
			r.Duration, r.ToolCalls, r.AvoidableCalls, r.Reads, r.Edits, r.Errors, escapePipe(r.EfficiencyNote))
	}
	return b.String()
}

func topFileNames(items []FileChurnItem, pred func(FileChurnItem) bool, limit int) []string {
	var out []string
	for _, it := range items {
		if pred(it) {
			out = append(out, "`"+path.Base(it.File)+"`")
			if len(out) >= limit {
				break
			}
		}
	}
	if len(out) == 0 && len(items) > 0 {
		out = append(out, "`"+path.Base(items[0].File)+"`")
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
