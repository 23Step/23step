package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
)

type frameDims struct {
	W int `json:"w"`
	H int `json:"h"`
}

type resolvedMoment struct {
	Moment            int
	DeltaMS           int64
	Ts                string
	Kind              string
	Status            string
	Summary           string
	HasScreenshot     bool
	Width             int
	Height            int
	PHash             string
	SHA256            string
	IdenticalToMoment int
	CanonicalMoment   int
	CanonicalSeq      int
	CanonicalBranch   string
	ScreenshotURI     string
	DOMURI            string
	DOMSummary        string
	DOMSnapshot       string

	Frame      *contract.StoredFrame
	Annotation contract.Annotation
	Command    *tenant.Command
	Trace      *tenant.TraceEvent
}

type stepTimeline struct {
	Run           tenant.RunMeta
	Manifest      contract.Manifest
	Comments      []contract.Comment
	Commands      []tenant.Command
	Traces        []tenant.TraceEvent
	Moments       []resolvedMoment
	UniqueFrames  int
	SheetCount    int
	DurationMS    int64
	StepStatus    string
	ModifiedFiles []string
	ExitSummary   *exitCodeSummary
	Annotations   []string
	RunNote       string
	TokenUsage    *contract.TokenUsage
}

type exitCodeSummary struct {
	Commands      int   `json:"commands"`
	NonZero       int   `json:"non_zero"`
	FailedMoments []int `json:"failed_moments,omitempty"`
}

type compactMomentObj struct {
	Moment            int        `json:"m"`
	DeltaMS           int64      `json:"dt_ms"`
	Kind              string     `json:"kind"`
	Status            string     `json:"status,omitempty"`
	Summary           string     `json:"summary"`
	HasScreenshot     bool       `json:"has_screenshot,omitempty"`
	Dimensions        *frameDims `json:"dimensions,omitempty"`
	DOMSummary        string     `json:"dom_summary,omitempty"`
	IdenticalToMoment int        `json:"identical_to_moment,omitempty"`
	ScreenshotURI     string     `json:"screenshot_uri,omitempty"`
}

type stepSummaryDoc struct {
	Schema         string               `json:"schema"`
	RunID          string               `json:"run_id"`
	StepID         string               `json:"step_id,omitempty"`
	ShareID        string               `json:"share_id,omitempty"`
	SessionID      string               `json:"session_id,omitempty"`
	ConversationID string               `json:"conversation_id,omitempty"`
	SessionTitle   string               `json:"session_title,omitempty"`
	AgentName      string               `json:"agent_name,omitempty"`
	AgentRole      string               `json:"agent_role,omitempty"`
	Killed         bool                 `json:"killed,omitempty"`
	GitRepo        string               `json:"git_repo,omitempty"`
	GitBranch      string               `json:"git_branch,omitempty"`
	Workspace      string               `json:"workspace,omitempty"`
	Title          string               `json:"title,omitempty"`
	Hostname       string               `json:"hostname,omitempty"`
	Status         string               `json:"status"`
	DurationMS     int64                `json:"duration_ms"`
	StepCount      int                  `json:"step_count"`
	MomentCount    int                  `json:"moment_count"`
	ShownSteps     int                  `json:"shown_steps"`
	ShownMoments   int                  `json:"shown_moments"`
	Offset         int                  `json:"offset,omitempty"`
	HasMore        bool                 `json:"has_more,omitempty"`
	NextOffset     int                  `json:"next_offset,omitempty"`
	FrameCount     int                  `json:"frame_count"`
	UniqueFrames   int                  `json:"unique_frames,omitempty"`
	SheetCount     int                  `json:"sheet_count,omitempty"`
	ExitCodes      *exitCodeSummary     `json:"exit_codes,omitempty"`
	ModifiedFiles  []string             `json:"modified_files,omitempty"`
	Annotations    []string             `json:"annotations,omitempty"`
	Tokens         *contract.TokenUsage `json:"tokens,omitempty"`
	StepColumns    []string             `json:"step_columns,omitempty"`
	MomentColumns  []string             `json:"moment_columns,omitempty"`
	Steps          any                  `json:"steps,omitempty"`
	Moments        any                  `json:"moments,omitempty"`
}

type inspectMomentDoc struct {
	RunID             string               `json:"run_id"`
	StepID            string               `json:"step_id,omitempty"`
	Step              int                  `json:"step"`
	Moment            int                  `json:"moment"`
	TotalSteps        int                  `json:"total_steps"`
	TotalMoments      int                  `json:"total_moments"`
	DeltaMS           int64                `json:"dt_ms"`
	Ts                string               `json:"ts,omitempty"`
	Kind              string               `json:"kind"`
	Status            string               `json:"status,omitempty"`
	ToolName          string               `json:"tool,omitempty"`
	Hostname          string               `json:"hostname,omitempty"`
	ModifiedFiles     []string             `json:"modified_files,omitempty"`
	IsDiff            bool                 `json:"is_diff,omitempty"`
	HasScreenshot     bool                 `json:"has_screenshot,omitempty"`
	Dimensions        *frameDims           `json:"dimensions,omitempty"`
	IdenticalToStep   int                  `json:"identical_to_step,omitempty"`
	IdenticalToMoment int                  `json:"identical_to_moment,omitempty"`
	ScreenshotURI     string               `json:"screenshot_uri,omitempty"`
	DOMSnapshot       string               `json:"dom_snapshot,omitempty"`
	Annotations       []string             `json:"annotations,omitempty"`
	Tokens            *contract.TokenUsage `json:"tokens,omitempty"`
	TotalLines        int                  `json:"total_lines"`
	Offset            int                  `json:"offset"`
	ShownLines        int                  `json:"shown_lines"`
	HasMore           bool                 `json:"has_more,omitempty"`
	NextOffset        int                  `json:"next_offset,omitempty"`
	Grep              string               `json:"grep,omitempty"`
	Content           string               `json:"content,omitempty"`
}

type logSearchMatch struct {
	Step              int    `json:"step,omitempty"`
	Moment            int    `json:"m"`
	Kind              string `json:"kind"`
	Line              int    `json:"line,omitempty"`
	Snippet           string `json:"snippet"`
	HasScreenshot     bool   `json:"has_screenshot,omitempty"`
	IdenticalToStep   int    `json:"identical_to_step,omitempty"`
	IdenticalToMoment int    `json:"identical_to_moment,omitempty"`
	ScreenshotURI     string `json:"screenshot_uri,omitempty"`
}

type stepLogSearchDoc struct {
	RunID      string           `json:"run_id"`
	StepID     string           `json:"step_id,omitempty"`
	Query      string           `json:"q"`
	Kind       string           `json:"kind,omitempty"`
	MatchCount int              `json:"match_count"`
	Truncated  bool             `json:"truncated,omitempty"`
	Matches    []logSearchMatch `json:"matches"`
}

var positionalStepCols = []string{
	"s", "dt_ms", "kind", "status", "summary", "has_screenshot", "identical_to_step", "screenshot_uri",
}

var positionalMomentCols = []string{
	"m", "dt_ms", "kind", "status", "summary", "has_screenshot", "identical_to_moment", "screenshot_uri",
}

func (s *Server) cachedFrameFingerprint(ctx context.Context, runID string, f contract.StoredFrame) contract.ImageFingerprint {
	fp := contract.ImageFingerprint{
		Width:  f.Width,
		Height: f.Height,
		SHA256: f.SHA256,
		PHash:  f.PHash,
	}
	if fp.Width <= 0 && f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
		fp.Width = f.Monitor.W
		fp.Height = f.Monitor.H
	}
	if fp.PHash != "" && fp.Width > 0 && fp.Height > 0 {
		return fp
	}
	cacheKey := runID + "\x00" + contract.NormalizeBranch(f.Branch) + "\x00" + strconv.Itoa(f.Seq)
	if cached, ok := s.fpCache.Load(cacheKey); ok {
		cfp := cached.(contract.ImageFingerprint)
		if fp.Width <= 0 {
			fp.Width = cfp.Width
			fp.Height = cfp.Height
		}
		if fp.SHA256 == "" {
			fp.SHA256 = cfp.SHA256
		}
		if fp.PHash == "" {
			fp.PHash = cfp.PHash
			fp.MeanR, fp.MeanG, fp.MeanB = cfp.MeanR, cfp.MeanG, cfp.MeanB
			fp.BlockLuma = cfp.BlockLuma
			fp.Valid = cfp.Valid
		}
		return fp
	}
	raw, err := s.Frames.Image(ctx, runID, f.Branch, f.Seq)
	if err != nil || len(raw) == 0 {
		return fp
	}
	computed, err := contract.FingerprintPNG(raw)
	if err != nil {
		if w, h, ok := contract.PNGDimensions(raw); ok && fp.Width <= 0 {
			fp.Width, fp.Height = w, h
		}
		return fp
	}
	s.fpCache.Store(cacheKey, computed)
	return computed
}

func (s *Server) resolveTimeline(ctx context.Context, p tenant.Principal, run tenant.RunMeta, branchFilter string) (stepTimeline, error) {
	man, err := s.Frames.Manifest(ctx, run.ID)
	if err != nil {
		return stepTimeline{}, err
	}
	comments, err := s.Frames.Comments(ctx, run.ID)
	if err != nil {
		return stepTimeline{}, err
	}
	orgID := runOrg(run, p)
	notes, err := s.DB.FrameNotes(ctx, orgID, run.ID)
	if err != nil {
		return stepTimeline{}, err
	}
	cmds, err := s.DB.ListCommands(ctx, orgID, run.ID)
	if err != nil {
		return stepTimeline{}, err
	}
	traces, err := s.DB.ListTraceEvents(ctx, orgID, run.ID)
	if err != nil {
		return stepTimeline{}, err
	}

	normBranch := contract.NormalizeBranch(branchFilter)
	filterByBranch := strings.TrimSpace(branchFilter) != ""
	runNote := ""
	if (!filterByBranch || normBranch == "") && notes != nil {
		if n, ok := notes[0]; ok && n.Description != "" {
			runNote = n.Description
		}
	}

	frameMap := make(map[string]contract.StoredFrame, len(man.Frames))
	frameAnns := make(map[int]contract.Annotation, len(man.Frames))
	cmdMap := make(map[string]tenant.Command, len(cmds))
	traceMap := make(map[string]tenant.TraceEvent, len(traces))

	var entries []preview.TimelineEntry
	var spans []contract.EntrySpan

	for _, f := range man.Frames {
		fb := contract.NormalizeBranch(f.Branch)
		if filterByBranch && fb != normBranch {
			continue
		}
		if fb == "" && notes != nil {
			if n, ok := notes[f.Seq]; ok && n.Description != "" {
				f.Description = n.Description
			}
		}
		ann, err := s.Frames.Annotation(ctx, run.ID, f.Seq)
		if err != nil {
			return stepTimeline{}, err
		}
		frameAnns[f.Seq] = ann
		fKey := frameMapKey(f.Branch, f.Seq)
		frameMap[fKey] = f
		if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok {
			spans = append(spans, sp)
		}
		spaceW, spaceH := man.ScreenW, man.ScreenH
		if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
			spaceW, spaceH = f.Monitor.W, f.Monitor.H
		}
		entries = append(entries, preview.TimelineEntry{
			Kind: "frame", ID: "f:" + fKey, Branch: f.Branch, Seq: f.Seq, Ts: f.Ts,
			Trigger: f.Trigger, X: f.X, Y: f.Y, ScreenW: spaceW, ScreenH: spaceH,
		})
	}

	var nonZeroCmds int
	for _, c := range cmds {
		cb := contract.NormalizeBranch(c.BranchID)
		if filterByBranch && cb != normBranch {
			continue
		}
		cKey := frameMapKey(c.BranchID, c.Seq)
		cmdMap[cKey] = c
		dur := int64(0)
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		if sp, ok := contract.EntrySpanFromTS(c.StartedAt, dur); ok {
			spans = append(spans, sp)
		}
		entries = append(entries, preview.TimelineEntry{
			Kind: "command", ID: "c:" + cKey, Branch: c.BranchID, Seq: c.Seq, Ts: c.StartedAt,
			Command: c.Command, Cwd: c.Cwd, Shell: c.Shell, ExitCode: c.ExitCode,
			DurationMS: dur, Note: c.Note, Redacted: c.Redacted, Truncated: c.Truncated,
		})
	}

	var stepIn, stepOut, stepCache, stepTotal int64
	contractTraces := make([]contract.TraceEvent, 0, len(traces))
	for _, ev := range traces {
		evTotal := contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
		stepIn += ev.InputTokens
		stepOut += ev.OutputTokens
		stepCache += ev.CacheReadTokens
		stepTotal += evTotal
		traceMap[ev.ID] = ev
		if sp, ok := contract.EntrySpanFromTS(ev.Ts, ev.DurationMS); ok {
			spans = append(spans, sp)
		}
		contractTraces = append(contractTraces, contract.TraceEvent{
			ID: ev.ID, Kind: ev.Kind, Ts: ev.Ts, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
		})
		if filterByBranch && normBranch != "" {
			continue
		}
		entries = append(entries, preview.TimelineEntry{
			Kind: ev.Kind, ID: ev.ID, Ts: ev.Ts, TsUnixNano: ev.TsUnix, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
			InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
			CacheReadTokens: ev.CacheReadTokens, TotalTokens: ev.TotalTokens,
			Redacted: ev.Redacted, Truncated: ev.Truncated,
		})
	}

	sorted := preview.SortTimeline(entries)
	var firstNano int64
	hasFirstNano := false
	if len(sorted) > 0 && sorted[0].TsUnixNano > 0 {
		firstNano = sorted[0].TsUnixNano
		hasFirstNano = true
	}

	moments := make([]resolvedMoment, len(sorted))
	seqToMoment := make(map[string]int, len(man.Frames))

	uniqueFrames := 0
	var failedMoments []int

	for idx, e := range sorted {
		mNum := idx + 1
		dtMS := int64(0)
		if hasFirstNano && e.TsUnixNano > firstNano {
			dtMS = (e.TsUnixNano - firstNano) / int64(time.Millisecond)
		}
		rm := resolvedMoment{
			Moment:  mNum,
			DeltaMS: dtMS,
			Ts:      e.Ts,
			Kind:    e.Kind,
		}

		switch e.Kind {
		case "frame":
			fKey := frameMapKey(e.Branch, e.Seq)
			sf := frameMap[fKey]
			ann := frameAnns[e.Seq]
			cp := sf
			rm.Frame = &cp
			rm.Annotation = ann
			rm.Status = sf.Trigger
			if rm.Status == "" {
				rm.Status = "frame"
			}
			rm.HasScreenshot = true
			seqToMoment[fKey] = mNum

			fp := s.cachedFrameFingerprint(ctx, run.ID, sf)
			rm.Width = fp.Width
			rm.Height = fp.Height
			if rm.Width <= 0 {
				rm.Width = man.ScreenW
				rm.Height = man.ScreenH
			}
			rm.PHash = fp.PHash
			rm.SHA256 = fp.SHA256

			dupMoment := 0
			canonSeq := sf.Seq
			canonBranch := sf.Branch
			// Trust only the daemon's identical_to_seq. Re-hashing stored
			// frames collapses typed text into an older screenshot.
			if sf.IdenticalToSeq > 0 {
				seq := sf.IdenticalToSeq
				branch := sf.Branch
				for hops := 0; hops < 8; hops++ {
					m, ok := seqToMoment[frameMapKey(branch, seq)]
					if !ok || m < 1 || m > len(moments) {
						break
					}
					dupMoment = m
					canonSeq = seq
					prev := moments[m-1].Frame
					if prev != nil && prev.Branch != "" {
						canonBranch = prev.Branch
						branch = prev.Branch
					}
					if prev == nil || prev.IdenticalToSeq <= 0 || prev.IdenticalToSeq >= seq {
						break
					}
					seq = prev.IdenticalToSeq
				}
			}

			if dupMoment > 0 {
				rm.IdenticalToMoment = dupMoment
				rm.CanonicalMoment = dupMoment
				rm.CanonicalSeq = canonSeq
				rm.CanonicalBranch = canonBranch
				rm.ScreenshotURI = fmt.Sprintf("23step://runs/%s/steps/%d/screenshot", run.ID, dupMoment)
			} else {
				uniqueFrames++
				rm.CanonicalMoment = mNum
				rm.CanonicalSeq = sf.Seq
				rm.CanonicalBranch = sf.Branch
				rm.ScreenshotURI = fmt.Sprintf("23step://runs/%s/steps/%d/screenshot", run.ID, mNum)
			}
			rm.DOMURI = fmt.Sprintf("23step://runs/%s/steps/%d/dom", run.ID, mNum)
			rm.DOMSummary, rm.DOMSnapshot = buildFrameDOMFallback(man, sf, ann, rm.Width, rm.Height, rm.IdenticalToMoment)
			rm.Summary = rm.DOMSummary

		case "command":
			cKey := frameMapKey(e.Branch, e.Seq)
			cmd := cmdMap[cKey]
			cp := cmd
			rm.Command = &cp
			rm.Status = "ok"
			if cmd.ExitCode != nil {
				if *cmd.ExitCode != 0 {
					rm.Status = "exit=" + strconv.Itoa(*cmd.ExitCode)
					nonZeroCmds++
					failedMoments = append(failedMoments, mNum)
				} else {
					rm.Status = "exit=0"
				}
			}
			oneLine := singleLine(CleanMCPText(cmd.Command), 64)
			rm.Summary = "$ " + oneLine

		default:
			ev := traceMap[e.ID]
			cp := ev
			rm.Trace = &cp
			rm.Status = compactStatus(ev.Status)
			if isTraceError(ev.Status) {
				failedMoments = append(failedMoments, mNum)
			}
			rm.Summary = summarizeTraceMoment(ev)
		}

		moments[idx] = rm
	}

	allCells := buildMCPCells(man, cmds, traces)
	sheetCount := preview.SheetCount(len(allCells))

	var maxFrameNS, maxCmdNS int64
	for _, f := range man.Frames {
		if t, ok := contract.ParseStepTime(f.Ts); ok {
			if u := t.UnixNano(); u > maxFrameNS {
				maxFrameNS = u
			}
		}
	}
	for _, c := range cmds {
		if t, ok := contract.ParseStepTime(c.StartedAt); ok {
			if u := t.UnixNano(); u > maxCmdNS {
				maxCmdNS = u
			}
		}
	}
	finalized := run.Finalized || man.Finalized
	stepStatus, _, _ := contract.ResolveRunStatusAt(finalized, run.Killed || man.Killed, man.Outcome, man.OutcomeDetail, contractTraces, maxFrameNS, maxCmdNS)

	// Same definition as the viewer: first event to last event, or to
	// finalize when that timestamp is later on the same clock.
	durationMS, _ := contract.ComputeStepTiming(firstNonEmptyStr(man.CreatedAt, run.CreatedAt), finalized, man.FinalizedAt, spans, time.Time{})

	var exitSum *exitCodeSummary
	if len(cmds) > 0 || len(failedMoments) > 0 {
		if len(failedMoments) > 10 {
			failedMoments = failedMoments[:10]
		}
		exitSum = &exitCodeSummary{
			Commands:      len(cmds),
			NonZero:       nonZeroCmds,
			FailedMoments: failedMoments,
		}
	}

	annSummaries := collectStepAnnotations(comments, runNote, moments)
	modFiles := ExtractStepModifiedFiles(man, traces)

	var tokUsage *contract.TokenUsage
	if stepTotal > 0 {
		tokUsage = &contract.TokenUsage{
			InputTokens:     stepIn,
			OutputTokens:    stepOut,
			CacheReadTokens: stepCache,
			TotalTokens:     stepTotal,
		}
	}

	return stepTimeline{
		Run:           run,
		Manifest:      man,
		Comments:      comments,
		Commands:      cmds,
		Traces:        traces,
		Moments:       moments,
		UniqueFrames:  uniqueFrames,
		SheetCount:    sheetCount,
		DurationMS:    durationMS,
		StepStatus:    stepStatus,
		ModifiedFiles: modFiles,
		ExitSummary:   exitSum,
		Annotations:   annSummaries,
		RunNote:       runNote,
		TokenUsage:    tokUsage,
	}, nil
}

func buildFrameDOMFallback(man contract.Manifest, f contract.StoredFrame, ann contract.Annotation, w, h, dupMoment int) (summary string, snapshot string) {
	if f.Trigger == contract.TriggerArtifact && f.Artifact != nil {
		name := firstNonEmptyStr(f.Artifact.Name, f.WindowTitle, "artifact")
		sum := "artifact " + name
		if f.Artifact.Pages > 1 {
			sum += fmt.Sprintf(" (%d/%d)", f.Artifact.Page, f.Artifact.Pages)
		}
		var lines []string
		lines = append(lines, fmt.Sprintf("artifact: %s (%s, %dx%d)", name, f.Artifact.Kind, w, h))
		if dupMoment > 0 {
			lines = append(lines, fmt.Sprintf("identical_to_step: %d", dupMoment))
		}
		if txt := CleanMCPText(f.Artifact.Text); txt != "" {
			lines = append(lines, clipLines(txt, 14, 900))
		}
		return singleLine(sum, 68), strings.Join(lines, "\n")
	}

	var headParts []string
	if f.App != "" {
		headParts = append(headParts, f.App)
	}
	if f.WindowTitle != "" {
		headParts = append(headParts, singleLine(f.WindowTitle, 38))
	} else if u := compactURL(f.URL); u != "" {
		headParts = append(headParts, u)
	}
	if el := compactElementLabel(f.Element); el != "" {
		headParts = append(headParts, "["+el+"]")
	}
	if f.Description != "" {
		headParts = append(headParts, "note:"+singleLine(f.Description, 28))
	}
	sum := strings.Join(headParts, " · ")
	if sum == "" {
		sum = fmt.Sprintf("%s (%d,%d)", firstNonEmptyStr(f.Trigger, "frame"), f.X, f.Y)
	}
	if dupMoment > 0 {
		sum += fmt.Sprintf(" [=s%d]", dupMoment)
	}

	var lines []string
	trig := firstNonEmptyStr(f.Trigger, "frame")
	if f.Trigger == contract.TriggerClick || f.Trigger == contract.TriggerKey {
		trig = fmt.Sprintf("%s @ (%d,%d)", trig, f.X, f.Y)
	}
	lines = append(lines, fmt.Sprintf("screen: %dx%d | trigger: %s", w, h, trig))
	if dupMoment > 0 {
		lines = append(lines, fmt.Sprintf("identical_to_step: %d (unchanged pixels)", dupMoment))
	}
	if f.App != "" || f.WindowTitle != "" {
		lines = append(lines, fmt.Sprintf("window: %s — %s", firstNonEmptyStr(f.App, "app"), firstNonEmptyStr(f.WindowTitle, "(untitled)")))
	}
	if f.Hostname != "" {
		lines = append(lines, "host: "+f.Hostname)
	}
	if f.URL != "" {
		lines = append(lines, "url: "+f.URL)
	}
	if f.KeyCategory != "" {
		lines = append(lines, "key_category: "+f.KeyCategory)
	}
	if f.Element != nil {
		elDesc := compactElementLabel(f.Element)
		if f.Element.Rect != nil {
			elDesc += fmt.Sprintf(" rect=(%.3f,%.3f,%.3f,%.3f)", f.Element.Rect.X, f.Element.Rect.Y, f.Element.Rect.W, f.Element.Rect.H)
		}
		if elDesc != "" {
			lines = append(lines, "target_element: "+elDesc)
		}
	}
	if dom := strings.TrimSpace(f.DOMSnapshot); dom != "" {
		lines = append(lines, "dom_a11y:")
		for _, dl := range strings.Split(CleanMCPText(dom), "\n") {
			if strings.TrimSpace(dl) != "" {
				lines = append(lines, "  "+dl)
			}
		}
	}
	if f.Description != "" {
		lines = append(lines, "agent_note: "+f.Description)
	}
	if ann.Comment != "" {
		lines = append(lines, "frame_comment: "+ann.Comment)
	}
	for i, pin := range ann.Notes {
		if strings.TrimSpace(pin.Text) != "" {
			lines = append(lines, fmt.Sprintf("pin_%d@(%.2f,%.2f): %s", i+1, pin.X, pin.Y, pin.Text))
		}
	}
	for _, st := range ann.Strokes {
		if strings.TrimSpace(st.Text) != "" {
			lines = append(lines, fmt.Sprintf("stroke_label@(%.2f,%.2f): %s", st.X, st.Y, st.Text))
		}
	}
	return singleLine(sum, 68), strings.Join(lines, "\n")
}

func compactElementLabel(el *contract.Element) string {
	if el == nil {
		return ""
	}
	kind := firstNonEmptyStr(el.Role, el.Tag)
	if el.Type != "" && (el.Tag == "input" || el.Tag == "select" || el.Tag == "textarea") {
		kind += ":" + el.Type
	}
	if el.Name != "" {
		if kind != "" {
			return kind + " \"" + singleLine(el.Name, 28) + "\""
		}
		return "\"" + singleLine(el.Name, 28) + "\""
	}
	return kind
}

func compactURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return singleLine(raw, 36)
	}
	p := u.Host + u.Path
	return singleLine(p, 36)
}

func collectStepAnnotations(comments []contract.Comment, runNote string, moments []resolvedMoment) []string {
	var out []string
	for _, c := range comments {
		if txt := singleLine(c.Text, 80); txt != "" {
			out = append(out, "comment: "+txt)
		}
		if len(out) >= 8 {
			return out
		}
	}
	if txt := singleLine(runNote, 70); txt != "" {
		out = append(out, "note: "+txt)
		if len(out) >= 8 {
			return out
		}
	}
	for _, m := range moments {
		if m.Frame == nil {
			continue
		}
		if m.Frame.Description != "" {
			out = append(out, fmt.Sprintf("s%d note: %s", m.Moment, singleLine(m.Frame.Description, 70)))
		}
		if m.Annotation.Comment != "" {
			out = append(out, fmt.Sprintf("s%d comment: %s", m.Moment, singleLine(m.Annotation.Comment, 70)))
		}
		for _, p := range m.Annotation.Notes {
			if txt := singleLine(p.Text, 70); txt != "" {
				out = append(out, fmt.Sprintf("s%d pin: %s", m.Moment, txt))
			}
		}
		if len(out) >= 8 {
			out = out[:8]
			break
		}
	}
	return out
}

func compactStatus(st string) string {
	s := strings.TrimSpace(st)
	switch strings.ToLower(s) {
	case "", "ok", "status_code_ok", "status_code_unset":
		return "ok"
	default:
		return singleLine(strings.ToLower(s), 20)
	}
}

func isTraceError(st string) bool {
	s := strings.ToLower(strings.TrimSpace(st))
	return strings.Contains(s, "err") || strings.Contains(s, "fail") || strings.Contains(s, "deny") || strings.Contains(s, "429")
}

func summarizeTraceMoment(ev tenant.TraceEvent) string {
	tool := strings.TrimSpace(ev.ToolName)
	switch ev.Kind {
	case "user_prompt":
		return singleLine(CleanMCPText(ev.Text), 64)
	case "thought":
		return singleLine(CleanMCPText(ev.Text), 64)
	case "assistant_response":
		return singleLine(CleanMCPText(ev.Text), 64)
	case "tool_call", "tool_result":
		_, files, isDiff := ProjectUnifiedDiff(tool, ev.Args, ev.Result)
		prefix := tool
		if prefix == "" {
			prefix = ev.Kind
		}
		if isDiff && len(files) > 0 {
			return singleLine(prefix+" diff "+strings.Join(files, ","), 64)
		}
		if ev.Kind == "tool_result" && ev.Result != "" {
			first := singleLine(cleanToolResultSummaryBody(CleanMCPText(ev.Result)), 46)
			if first != "" {
				return singleLine(prefix+": "+first, 64)
			}
		}
		if hint := summarizeToolArgsHint(tool, ev.Kind, ev.Args); hint != "" {
			return singleLine(prefix+" "+hint, 64)
		}
		if len(files) > 0 {
			return singleLine(prefix+" "+files[0], 64)
		}
		if ev.Args != "" {
			return singleLine(prefix+" "+singleLine(CleanMCPText(ev.Args), 46), 64)
		}
		return singleLine(prefix, 64)
	default:
		return singleLine(CleanMCPText(firstNonEmptyStr(ev.Text, ev.Result, ev.Args, ev.Kind)), 64)
	}
}

func cleanToolResultSummaryBody(s string) string {
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) {
		t := strings.TrimSpace(lines[start])
		if t == "" ||
			strings.HasPrefix(t, "Created At:") ||
			strings.HasPrefix(t, "Completed At:") ||
			strings.HasPrefix(t, "Untrusted captured data;") ||
			strings.HasPrefix(t, "<<UNTRUSTED ") {
			start++
			continue
		}
		break
	}
	end := len(lines)
	for end > start {
		t := strings.TrimSpace(lines[end-1])
		if t == "" || strings.HasSuffix(t, " UNTRUSTED>>") {
			end--
			continue
		}
		break
	}
	if start >= end {
		return s
	}
	return strings.Join(lines[start:end], "\n")
}

func summarizeToolArgsHint(tool, kind, argsJSON string) string {
	trimmed := strings.TrimSpace(argsJSON)
	if trimmed == "" || trimmed[0] != '{' {
		return ""
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return ""
	}
	tl := strings.ToLower(strings.TrimSpace(tool))
	if strings.Contains(tl, "grep") || strings.Contains(tl, "glob") {
		pat := firstMapStr(parsed, "pattern", "query", "Query")
		glob := firstMapStr(parsed, "glob", "glob_pattern", "Pattern")
		if pat != "" && glob != "" {
			return "/" + pat + "/ (" + glob + ")"
		}
		if pat != "" {
			return "/" + pat + "/"
		}
		if glob != "" {
			return glob
		}
	}
	if kind == "tool_call" {
		if cmd := firstMapStr(parsed, "command", "CommandLine", "cmd"); cmd != "" {
			return "$ " + singleLine(CleanMCPText(cmd), 46)
		}
		if tl == "call_mcp_tool" {
			mcpTool := firstMapStr(parsed, "ToolName", "tool_name", "name")
			if mcpTool != "" {
				if subArgs, ok := parsed["Arguments"]; ok && subArgs != nil {
					if rawSub, merr := json.Marshal(subArgs); merr == nil && string(rawSub) != "{}" && string(rawSub) != "null" {
						return mcpTool + " " + singleLine(string(rawSub), 34)
					}
				}
				return mcpTool
			}
		}
	}
	return ""
}

func (s *Server) getStepSummary(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	ref := firstArgStr(args, "run_id", "step_id", "id", "run", "step")
	if strings.TrimSpace(ref) == "" {
		if strings.EqualFold(strings.TrimSpace(strArg(args, "view")), "sessions") {
			return s.listSessionsCompact(ctx, p, args)
		}
		return s.listStepsCompact(ctx, p, args)
	}
	run, err := s.resolve(ctx, p, ref)
	if err != nil {
		return toolResult{}, err
	}
	tl, err := s.resolveTimeline(ctx, p, run, strArg(args, "branch"))
	if err != nil {
		return toolResult{}, err
	}

	want := parseFieldSet(args, "fields")
	includeMeta := len(want) == 0 || want["meta"]
	includeMoments := len(want) == 0 || want["steps"] || want["moments"]
	includeFiles := len(want) == 0 || want["files"]
	includeAnns := len(want) == 0 || want["annotations"]
	includeTokens := len(want) == 0 || want["tokens"]

	offset := intArg(args, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	// Default 25 steps keeps the manifest comfortably < 400 tokens while still
	// exercising compact positional serialization on 20+ step slices.
	limit := intArg(args, "limit", 25)
	if limit < 1 {
		limit = 25
	}
	if limit > 100 {
		limit = 100
	}

	totalM := len(tl.Moments)
	end := offset + limit
	if end > totalM {
		end = totalM
	}
	var slice []resolvedMoment
	if offset < totalM {
		slice = tl.Moments[offset:end]
	}

	title := strings.TrimSpace(tl.Run.Name)
	if title == "" {
		title = strings.TrimSpace(tl.Manifest.RunName)
	}
	if title == "" {
		title = contract.PromptTitle(tl.Run.Prompt)
	}

	doc := stepSummaryDoc{
		Schema:      "23step.summary/v2",
		RunID:       tl.Run.ID,
		StepID:      tl.Run.ID,
		StepCount:   totalM,
		MomentCount: totalM,
		Status:      tl.StepStatus,
	}
	if includeMeta {
		doc.ShareID = tl.Run.ShareID
		doc.SessionID = tl.Run.SessionID
		doc.ConversationID = tl.Run.ConversationID
		doc.SessionTitle = tl.Run.SessionTitle
		doc.AgentName = tl.Run.AgentName
		doc.AgentRole = tl.Run.AgentRole
		doc.Killed = tl.Run.Killed || tl.Manifest.Killed
		doc.GitRepo = tl.Run.GitRepo
		doc.GitBranch = tl.Run.GitBranch
		doc.Workspace = tl.Run.Workspace
		doc.Title = singleLine(title, 72)
		doc.Hostname = firstNonEmptyStr(tl.Run.Hostname, tl.Manifest.Hostname)
		doc.DurationMS = tl.DurationMS
		doc.FrameCount = len(tl.Manifest.Frames)
		doc.UniqueFrames = tl.UniqueFrames
		doc.SheetCount = tl.SheetCount
		doc.ExitCodes = tl.ExitSummary
	}
	if includeFiles && len(tl.ModifiedFiles) > 0 {
		doc.ModifiedFiles = tl.ModifiedFiles
	}
	if includeAnns && len(tl.Annotations) > 0 {
		doc.Annotations = tl.Annotations
	}
	if includeTokens && tl.TokenUsage != nil {
		doc.Tokens = tl.TokenUsage
	}

	if includeMoments {
		doc.ShownSteps = len(slice)
		doc.ShownMoments = len(slice)
		doc.Offset = offset
		if end < totalM {
			doc.HasMore = true
			doc.NextOffset = end
		}
		if len(slice) >= 20 {
			// Compact positional rows avoid repeating JSON keys across 20+ steps.
			doc.StepColumns = positionalStepCols
			doc.MomentColumns = positionalMomentCols
			rows := make([][]any, 0, len(slice))
			for _, m := range slice {
				rows = append(rows, []any{
					m.Moment,
					m.DeltaMS,
					m.Kind,
					m.Status,
					singleLine(m.Summary, 48),
					m.HasScreenshot,
					m.IdenticalToMoment,
					m.ScreenshotURI,
				})
			}
			doc.Steps = rows
			doc.Moments = rows
		} else {
			objs := make([]compactMomentObj, 0, len(slice))
			for _, m := range slice {
				item := compactMomentObj{
					Moment:            m.Moment,
					DeltaMS:           m.DeltaMS,
					Kind:              m.Kind,
					Status:            m.Status,
					Summary:           singleLine(m.Summary, 56),
					HasScreenshot:     m.HasScreenshot,
					IdenticalToMoment: m.IdenticalToMoment,
					ScreenshotURI:     m.ScreenshotURI,
				}
				if m.HasScreenshot && m.Width > 0 && m.Height > 0 {
					item.Dimensions = &frameDims{W: m.Width, H: m.Height}
					item.DOMSummary = singleLine(m.DOMSummary, 56)
				}
				objs = append(objs, item)
			}
			doc.Steps = objs
			doc.Moments = objs
		}
	}

	textOut := renderStepSummaryText(doc, slice, includeMoments)
	if err := s.DB.Audit(ctx, p, "get_run_summary", run.ID, "ok", len(textOut)); err != nil {
		return toolResult{}, err
	}
	fenced := s.fence("summary:"+run.ID, textOut)
	return toolResult{
		Content:           []any{map[string]any{"type": "text", "text": fenced}},
		StructuredContent: doc,
	}, nil
}

func renderStepSummaryText(doc stepSummaryDoc, slice []resolvedMoment, includeMoments bool) string {
	var b strings.Builder
	b.WriteString("# Run Manifest\n")
	b.WriteString("run: " + doc.RunID + " | status: " + doc.Status +
		" | dur_ms: " + strconv.FormatInt(doc.DurationMS, 10) +
		" | steps: " + strconv.Itoa(doc.StepCount) +
		" | frames: " + strconv.Itoa(doc.FrameCount))
	if doc.UniqueFrames > 0 && doc.UniqueFrames != doc.FrameCount {
		b.WriteString("(" + strconv.Itoa(doc.UniqueFrames) + " uniq)")
	}
	if doc.Killed {
		b.WriteString(" | killed=true")
	}
	b.WriteByte('\n')
	if doc.Title != "" {
		b.WriteString("title: " + singleLine(doc.Title, 64) + "\n")
	}
	var metaParts []string
	if sessLabel := firstNonEmptyStr(doc.SessionTitle, doc.SessionID); sessLabel != "" {
		metaParts = append(metaParts, "session: "+singleLine(sessLabel, 40))
	}
	if doc.AgentName != "" || doc.AgentRole != "" {
		ag := doc.AgentName
		if doc.AgentRole != "" {
			if ag != "" {
				ag += " (" + doc.AgentRole + ")"
			} else {
				ag = doc.AgentRole
			}
		}
		metaParts = append(metaParts, "agent: "+singleLine(ag, 36))
	}
	if doc.GitRepo != "" || doc.GitBranch != "" {
		rp := doc.GitRepo
		if doc.GitBranch != "" {
			if rp != "" {
				rp += "@" + doc.GitBranch
			} else {
				rp = doc.GitBranch
			}
		}
		metaParts = append(metaParts, "repo: "+singleLine(rp, 40))
	}
	if len(metaParts) > 0 {
		b.WriteString(strings.Join(metaParts, " | ") + "\n")
	}
	if doc.Hostname != "" {
		b.WriteString("host: " + singleLine(doc.Hostname, 64) + "\n")
	}
	if doc.ExitCodes != nil && (doc.ExitCodes.Commands > 0 || doc.ExitCodes.NonZero > 0) {
		b.WriteString(fmt.Sprintf("cmds: %d (non_zero=%d", doc.ExitCodes.Commands, doc.ExitCodes.NonZero))
		if len(doc.ExitCodes.FailedMoments) > 0 {
			b.WriteString(fmt.Sprintf(" at s=%v", doc.ExitCodes.FailedMoments))
		}
		b.WriteString(")\n")
	}
	if len(doc.ModifiedFiles) > 0 {
		maxF := len(doc.ModifiedFiles)
		if maxF > 6 {
			maxF = 6
		}
		b.WriteString("files: " + strings.Join(doc.ModifiedFiles[:maxF], ", "))
		if len(doc.ModifiedFiles) > maxF {
			b.WriteString(fmt.Sprintf(" (+%d)", len(doc.ModifiedFiles)-maxF))
		}
		b.WriteByte('\n')
	}
	if len(doc.Annotations) > 0 {
		maxA := len(doc.Annotations)
		if maxA > 3 {
			maxA = 3
		}
		b.WriteString("notes: " + strings.Join(doc.Annotations[:maxA], " | ") + "\n")
	}
	if includeMoments && len(slice) > 0 {
		sumCap := 40
		if len(slice) >= 16 {
			sumCap = 30
		}
		b.WriteString("s|dt_s|kind|st|shot|summary\n")
		for _, m := range slice {
			shotTag := "-"
			if m.HasScreenshot {
				if m.IdenticalToMoment > 0 {
					shotTag = "=s" + strconv.Itoa(m.IdenticalToMoment)
				} else if m.Width > 0 && m.Height > 0 {
					shotTag = strconv.Itoa(m.Width) + "x" + strconv.Itoa(m.Height)
				} else {
					shotTag = "img"
				}
			}
			dtSec := strings.TrimSuffix(strconv.FormatFloat(float64(m.DeltaMS)/1000.0, 'f', 1, 64), ".0")
			sum := strings.ReplaceAll(singleLine(m.Summary, sumCap), "|", "/")
			b.WriteString(strconv.Itoa(m.Moment) + "|" + dtSec + "|" + shortKind(m.Kind) + "|" + m.Status + "|" + shotTag + "|" + sum + "\n")
		}
		if doc.HasMore {
			b.WriteString(fmt.Sprintf("... next_offset=%d/%d\n", doc.NextOffset, doc.StepCount))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func shortKind(k string) string {
	switch k {
	case "user_prompt":
		return "prompt"
	case "assistant_response":
		return "reply"
	case "tool_call":
		return "call"
	case "tool_result":
		return "result"
	case "command":
		return "cmd"
	default:
		return k
	}
}

func (s *Server) listSessionsCompact(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	limit := intArg(args, "limit", 20)
	if limit < 1 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	q := firstArgStr(args, "q", "query")
	hasErrors := boolArg(args, "has_errors") || boolArg(args, "with_errors")
	runs, err := s.listStepsWithFilter(ctx, p, tenant.StepFilter{
		Source:          strArg(args, "source"),
		Limit:           150,
		MaxLimit:        200,
		Mine:            boolArg(args, "mine"),
		Squad:           boolArg(args, "squad"),
		Team:            boolArg(args, "team"),
		Org:             boolArg(args, "org"),
		Author:          strArg(args, "author"),
		Harness:         strArg(args, "harness"),
		Model:           strArg(args, "model"),
		Visibility:      strArg(args, "visibility"),
		Discoverability: strArg(args, "discoverability"),
		Status:          strArg(args, "status"),
		Query:           q,
		SessionID:       strArg(args, "session_id"),
		IncludeEmpty:    boolArg(args, "include_empty"),
		HasScreenshots:  boolArg(args, "has_screenshots") || boolArg(args, "with_screenshots"),
		Kind:            strArg(args, "kind"),
	}, hasErrors)
	if err != nil {
		return toolResult{}, err
	}
	sessions := tenant.GroupRunsIntoSessions(runs)
	if len(sessions) > limit {
		sessions = sessions[:limit]
	}
	cols := []string{"session_id", "conversation_id", "status", "run_count", "agent_names", "git_repo", "git_branch", "updated_at", "title", "visibility", "discoverability"}
	rows := make([][]any, 0, len(sessions))
	var b strings.Builder
	b.WriteString("session_id|status|runs|repo|agents|title\n")
	for _, sg := range sessions {
		st := "completed"
		switch {
		case sg.Running:
			st = "running"
		case sg.Killed:
			st = "killed"
		case sg.ErrorCount > 0:
			st = "error"
		}
		title := singleLine(sg.Title, 56)
		repo := sg.GitRepo
		if sg.GitBranch != "" {
			if repo != "" {
				repo += "@" + sg.GitBranch
			} else {
				repo = sg.GitBranch
			}
		}
		agents := strings.Join(sg.AgentNames, ",")
		vis := sg.Visibility
		if vis == "" {
			vis = contract.VisPrivate
		}
		disc := sg.Discoverability
		if disc == "" {
			disc = contract.DiscHidden
		}
		rows = append(rows, []any{sg.SessionID, sg.ConversationID, st, sg.RunCount, sg.AgentNames, sg.GitRepo, sg.GitBranch, sg.UpdatedAt, title, vis, disc})
		b.WriteString(sg.SessionID + "|" + st + "|" + strconv.Itoa(sg.RunCount) + "|" + repo + "|" + agents + "|" + strings.ReplaceAll(title, "|", "/") + "\n")
	}
	body := map[string]any{
		"columns":  cols,
		"sessions": rows,
	}
	if err := s.DB.Audit(ctx, p, "get_run_summary", "", "ok", 0); err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Content:           []any{map[string]any{"type": "text", "text": s.fence("sessions", strings.TrimRight(b.String(), "\n"))}},
		StructuredContent: body,
	}, nil
}

func (s *Server) listStepsCompact(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	limit := intArg(args, "limit", 20)
	if limit < 1 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	q := firstArgStr(args, "q", "query")
	hasErrors := boolArg(args, "has_errors") || boolArg(args, "with_errors")
	runs, err := s.listStepsWithFilter(ctx, p, tenant.StepFilter{
		Source:          strArg(args, "source"),
		Cursor:          strArg(args, "cursor"),
		Limit:           limit,
		Mine:            boolArg(args, "mine"),
		Squad:           boolArg(args, "squad"),
		Team:            boolArg(args, "team"),
		Org:             boolArg(args, "org"),
		Author:          strArg(args, "author"),
		Harness:         strArg(args, "harness"),
		Model:           strArg(args, "model"),
		Visibility:      strArg(args, "visibility"),
		Discoverability: strArg(args, "discoverability"),
		Status:          strArg(args, "status"),
		Query:           q,
		SessionID:       strArg(args, "session_id"),
		IncludeEmpty:    boolArg(args, "include_empty"),
		HasScreenshots:  boolArg(args, "has_screenshots") || boolArg(args, "with_screenshots"),
		Kind:            strArg(args, "kind"),
	}, hasErrors)
	if err != nil {
		return toolResult{}, err
	}
	cols := []string{"run_id", "share_id", "created_at", "visibility", "session_id", "agent_name", "title"}
	rows := make([][]any, 0, len(runs))
	var b strings.Builder
	b.WriteString("run_id|created_at|vis|session_id|title\n")
	var last tenant.RunMeta
	for _, r := range runs {
		title := strings.TrimSpace(r.Name)
		if title == "" {
			title = contract.PromptTitle(r.Prompt)
		}
		title = singleLine(title, 56)
		rows = append(rows, []any{r.ID, r.ShareID, r.CreatedAt, r.Visibility, r.SessionID, r.AgentName, title})
		b.WriteString(r.ID + "|" + r.CreatedAt + "|" + r.Visibility + "|" + r.SessionID + "|" + strings.ReplaceAll(title, "|", "/") + "\n")
		last = r
	}
	body := map[string]any{
		"columns": cols,
		"runs":    rows,
		"steps":   rows,
	}
	if len(runs) == limit && last.ID != "" {
		body["next_cursor"] = strconv.FormatInt(last.CreatedUnix, 10) + "\t" + last.ID
	}
	if err := s.DB.Audit(ctx, p, "get_run_summary", "", "ok", 0); err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Content:           []any{map[string]any{"type": "text", "text": s.fence("runs", strings.TrimRight(b.String(), "\n"))}},
		StructuredContent: body,
	}, nil
}

func (s *Server) inspectMoment(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	ref := firstArgStr(args, "run_id", "step_id", "id", "run")
	if ref == "" {
		if rawStep := strings.TrimSpace(strArg(args, "step")); rawStep != "" {
			if _, nerr := strconv.Atoi(rawStep); nerr != nil {
				ref = rawStep
			}
		}
	}
	run, err := s.resolve(ctx, p, ref)
	if err != nil {
		return toolResult{}, err
	}
	mIdx := intArg(args, "step", 0)
	if mIdx <= 0 {
		mIdx = intArg(args, "moment", 0)
	}
	if mIdx <= 0 {
		mIdx = intArg(args, "seq", 0)
	}
	tl, err := s.resolveTimeline(ctx, p, run, strArg(args, "branch"))
	if err != nil {
		return toolResult{}, err
	}
	if mIdx < 1 || mIdx > len(tl.Moments) {
		return toolError(fmt.Sprintf("step %d is out of range (1..%d)", mIdx, len(tl.Moments))), nil
	}
	m := tl.Moments[mIdx-1]

	offset := intArg(args, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	limit := intArg(args, "limit", 80)
	if limit < 1 {
		limit = 80
	}
	if limit > 400 {
		limit = 400
	}
	grepPat := strings.TrimSpace(strArg(args, "grep"))
	want := parseFieldSet(args, "fields")
	includeHeader := len(want) == 0 || want["header"]
	includeBody := len(want) == 0 || want["body"] || want["diff"]
	includeDOM := len(want) == 0 || want["dom"]
	includeAnns := len(want) == 0 || want["annotations"]
	includeTokens := len(want) == 0 || want["tokens"]

	rawBody, toolName, modFiles, isDiff, anns, tok := buildMomentBody(m)

	var bodyLines []string
	if rawBody != "" {
		bodyLines = strings.Split(rawBody, "\n")
	}
	if grepPat != "" && len(bodyLines) > 0 {
		matcher := compileGrep(grepPat)
		filtered := make([]string, 0, len(bodyLines))
		for i, ln := range bodyLines {
			if matcher(ln) {
				filtered = append(filtered, strconv.Itoa(i+1)+": "+ln)
			}
		}
		bodyLines = filtered
	}

	totalLines := len(bodyLines)
	end := offset + limit
	if end > totalLines {
		end = totalLines
	}
	var paged []string
	if offset < totalLines {
		paged = bodyLines[offset:end]
	}
	slicedBody := ""
	if includeBody {
		slicedBody = strings.Join(paged, "\n")
	}

	doc := inspectMomentDoc{
		RunID:        run.ID,
		StepID:       run.ID,
		Step:         m.Moment,
		Moment:       m.Moment,
		TotalSteps:   len(tl.Moments),
		TotalMoments: len(tl.Moments),
		Kind:         m.Kind,
		TotalLines:   totalLines,
		Offset:       offset,
		ShownLines:   len(paged),
		Grep:         grepPat,
		Content:      slicedBody,
	}
	if end < totalLines {
		doc.HasMore = true
		doc.NextOffset = end
	}
	if includeHeader {
		doc.DeltaMS = m.DeltaMS
		doc.Ts = m.Ts
		doc.Status = m.Status
		doc.ToolName = toolName
		if m.Frame != nil && m.Frame.Hostname != "" {
			doc.Hostname = m.Frame.Hostname
		} else if m.Command != nil && m.Command.Hostname != "" {
			doc.Hostname = m.Command.Hostname
		} else if m.Trace != nil && m.Trace.Hostname != "" {
			doc.Hostname = m.Trace.Hostname
		} else {
			doc.Hostname = firstNonEmptyStr(tl.Run.Hostname, tl.Manifest.Hostname)
		}
		doc.ModifiedFiles = modFiles
		doc.IsDiff = isDiff
		doc.HasScreenshot = m.HasScreenshot
		doc.IdenticalToStep = m.IdenticalToMoment
		doc.IdenticalToMoment = m.IdenticalToMoment
		doc.ScreenshotURI = m.ScreenshotURI
		if m.HasScreenshot && m.Width > 0 && m.Height > 0 {
			doc.Dimensions = &frameDims{W: m.Width, H: m.Height}
		}
	}
	if includeDOM && m.DOMSnapshot != "" {
		doc.DOMSnapshot = m.DOMSnapshot
	}
	if includeAnns && len(anns) > 0 {
		doc.Annotations = anns
	}
	if includeTokens && tok != nil {
		doc.Tokens = tok
	}

	var tb strings.Builder
	tb.WriteString(fmt.Sprintf("step %d/%d | kind=%s | status=%s | dt_ms=%d", m.Moment, len(tl.Moments), m.Kind, m.Status, m.DeltaMS))
	if toolName != "" {
		tb.WriteString(" | tool=" + toolName)
	}
	tb.WriteByte('\n')
	if m.HasScreenshot {
		tb.WriteString(fmt.Sprintf("screenshot: %dx%d | uri=%s", m.Width, m.Height, m.ScreenshotURI))
		if m.IdenticalToMoment > 0 {
			tb.WriteString(fmt.Sprintf(" | identical_to_step=%d", m.IdenticalToMoment))
		}
		tb.WriteByte('\n')
		if includeDOM && m.DOMSnapshot != "" {
			tb.WriteString(m.DOMSnapshot + "\n")
		}
	}
	if includeBody && slicedBody != "" {
		tb.WriteString(fmt.Sprintf("--- lines %d..%d of %d ---\n%s\n", minInt(offset+1, totalLines), offset+len(paged), totalLines, slicedBody))
		if doc.HasMore {
			tb.WriteString(fmt.Sprintf("... has_more=true next_offset=%d\n", doc.NextOffset))
		}
	}

	textPayload := strings.TrimRight(tb.String(), "\n")
	if err := s.DB.Audit(ctx, p, "inspect_step", run.ID, "ok", len(textPayload)); err != nil {
		return toolResult{}, err
	}

	contentBlocks := []any{
		map[string]any{"type": "text", "text": s.fence(fmt.Sprintf("step:%s:%d", run.ID, m.Moment), textPayload)},
	}
	if m.HasScreenshot && m.ScreenshotURI != "" {
		contentBlocks = append(contentBlocks, map[string]any{
			"type":     "resource_link",
			"uri":      m.ScreenshotURI,
			"name":     fmt.Sprintf("step-%d-screenshot", m.Moment),
			"mimeType": "image/webp",
		})
	}
	return toolResult{
		Content:           contentBlocks,
		StructuredContent: doc,
	}, nil
}

func buildMomentBody(m resolvedMoment) (body, toolName string, modFiles []string, isDiff bool, anns []string, tok *contract.TokenUsage) {
	switch {
	case m.Frame != nil:
		f := m.Frame
		if f.Description != "" {
			anns = append(anns, "agent_note: "+f.Description)
		}
		if m.Annotation.Comment != "" {
			anns = append(anns, "comment: "+m.Annotation.Comment)
		}
		for i, pin := range m.Annotation.Notes {
			if strings.TrimSpace(pin.Text) != "" {
				anns = append(anns, fmt.Sprintf("pin_%d: %s", i+1, pin.Text))
			}
		}
		if f.Trigger == contract.TriggerArtifact && f.Artifact != nil && f.Artifact.Text != "" {
			body = CleanMCPText(f.Artifact.Text)
		}
		return body, "", nil, false, anns, nil

	case m.Command != nil:
		c := m.Command
		var lines []string
		lines = append(lines, "$ "+CleanMCPText(c.Command))
		if c.Cwd != "" {
			lines = append(lines, "cwd: "+c.Cwd)
		}
		if c.Shell != "" {
			lines = append(lines, "shell: "+c.Shell)
		}
		if c.ExitCode != nil {
			lines = append(lines, "exit_code: "+strconv.Itoa(*c.ExitCode))
		}
		if c.DurationMS != nil {
			lines = append(lines, "duration_ms: "+strconv.Itoa(*c.DurationMS))
		}
		if c.Note != "" {
			anns = append(anns, c.Note)
			lines = append(lines, "note: "+CleanMCPText(c.Note))
		}
		return strings.Join(lines, "\n"), "shell", nil, false, anns, nil

	case m.Trace != nil:
		ev := m.Trace
		toolName = ev.ToolName
		tot := contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
		if tot > 0 {
			tok = &contract.TokenUsage{
				InputTokens:     ev.InputTokens,
				OutputTokens:    ev.OutputTokens,
				CacheReadTokens: ev.CacheReadTokens,
				TotalTokens:     tot,
			}
		}
		if ev.Kind == "tool_call" || ev.Kind == "tool_result" {
			diffText, files, diffOK := ProjectUnifiedDiff(ev.ToolName, ev.Args, ev.Result)
			modFiles = files
			if diffOK {
				return diffText, toolName, modFiles, true, nil, tok
			}
			var parts []string
			if a := CleanMCPText(ev.Args); a != "" {
				parts = append(parts, "args:\n"+a)
			}
			if r := CleanMCPText(ev.Result); r != "" {
				parts = append(parts, "output:\n"+r)
			} else if t := CleanMCPText(ev.Text); t != "" && t != ev.ToolName {
				parts = append(parts, t)
			}
			return strings.Join(parts, "\n\n"), toolName, modFiles, false, nil, tok
		}
		return CleanMCPText(firstNonEmptyStr(ev.Text, ev.Result, ev.Args)), toolName, nil, false, nil, tok
	}
	return "", "", nil, false, nil, nil
}

func (s *Server) searchStepLogs(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	q := strings.TrimSpace(firstArgStr(args, "q", "query"))
	ref := strings.TrimSpace(firstArgStr(args, "run_id", "step_id", "id", "run", "step"))
	sessFilter := strings.TrimSpace(strArg(args, "session_id"))
	limit := intArg(args, "limit", 20)
	if limit < 1 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	// Cross-run search when run_id is omitted.
	if ref == "" {
		if m := strings.ToLower(strings.TrimSpace(strArg(args, "mode"))); m == "hybrid" || m == "semantic" || m == "vector" {
			return s.recallMemory(ctx, p, args)
		}
		fetchLimit := limit
		if sessFilter != "" && fetchLimit < 50 {
			fetchLimit = 50
		}
		runs, err := s.DB.SearchRuns(ctx, p, q, strArg(args, "app"), strArg(args, "url"), strArg(args, "window"), fetchLimit)
		if err != nil {
			return toolResult{}, err
		}
		if sessFilter != "" {
			filtered := runs[:0]
			for _, r := range runs {
				if r.SessionID == sessFilter || r.ConversationID == sessFilter {
					filtered = append(filtered, r)
					if len(filtered) >= limit {
						break
					}
				}
			}
			runs = filtered
		}
		cols := []string{"run_id", "share_id", "created_at", "visibility", "session_id", "title"}
		rows := make([][]any, 0, len(runs))
		var tb strings.Builder
		tb.WriteString(fmt.Sprintf("%d run matches for %q\nrun_id|created_at|vis|session_id|title\n", len(runs), q))
		for _, r := range runs {
			title := singleLine(firstNonEmptyStr(r.Name, contract.PromptTitle(r.Prompt)), 56)
			rows = append(rows, []any{r.ID, r.ShareID, r.CreatedAt, r.Visibility, r.SessionID, title})
			tb.WriteString(r.ID + "|" + r.CreatedAt + "|" + r.Visibility + "|" + r.SessionID + "|" + strings.ReplaceAll(title, "|", "/") + "\n")
		}
		if err := s.DB.Audit(ctx, p, "search_run_logs", "", "ok", 0); err != nil {
			return toolResult{}, err
		}
		return toolResult{
			Content:           []any{map[string]any{"type": "text", "text": s.fence("search_runs:"+q, strings.TrimRight(tb.String(), "\n"))}},
			StructuredContent: map[string]any{"q": q, "columns": cols, "runs": rows, "steps": rows},
		}, nil
	}

	if q == "" {
		return toolError("q is required"), nil
	}
	run, err := s.resolve(ctx, p, ref)
	if err != nil {
		return toolResult{}, err
	}
	tl, err := s.resolveTimeline(ctx, p, run, strArg(args, "branch"))
	if err != nil {
		return toolResult{}, err
	}
	kindFilter := strings.ToLower(strings.TrimSpace(strArg(args, "kind")))
	matcher := compileGrep(q)

	var matches []logSearchMatch
	truncated := false

	if kindFilter == "" || kindFilter == "comment" || kindFilter == "annotation" || kindFilter == "note" {
		if tl.RunNote != "" && kindFilter != "comment" {
			for lineIdx, ln := range strings.Split(tl.RunNote, "\n") {
				if matcher(ln) {
					matches = append(matches, logSearchMatch{
						Moment:  0,
						Kind:    "note",
						Line:    lineIdx + 1,
						Snippet: singleLine(ln, 120),
					})
					if len(matches) >= limit {
						truncated = true
						break
					}
				}
			}
		}
		if !truncated && kindFilter != "note" {
			for _, c := range tl.Comments {
				if matcher(c.Text) {
					matches = append(matches, logSearchMatch{
						Moment:  0,
						Kind:    "comment",
						Snippet: singleLine(c.Text, 120),
					})
					if len(matches) >= limit {
						truncated = true
						break
					}
				}
			}
		}
	}

	for _, m := range tl.Moments {
		if len(matches) >= limit {
			truncated = true
			break
		}
		if kindFilter != "" && strings.ToLower(m.Kind) != kindFilter && shortKind(m.Kind) != kindFilter {
			continue
		}
		body, _, _, _, anns, _ := buildMomentBody(m)
		haystack := body
		if m.DOMSnapshot != "" {
			if haystack != "" {
				haystack = m.DOMSnapshot + "\n" + haystack
			} else {
				haystack = m.DOMSnapshot
			}
		}
		if len(anns) > 0 {
			haystack += "\n" + strings.Join(anns, "\n")
		}
		if haystack == "" {
			haystack = m.Summary
		}
		for lineIdx, ln := range strings.Split(haystack, "\n") {
			if !matcher(ln) {
				continue
			}
			matches = append(matches, logSearchMatch{
				Step:              m.Moment,
				Moment:            m.Moment,
				Kind:              m.Kind,
				Line:              lineIdx + 1,
				Snippet:           singleLine(ln, 120),
				HasScreenshot:     m.HasScreenshot,
				IdenticalToStep:   m.IdenticalToMoment,
				IdenticalToMoment: m.IdenticalToMoment,
				ScreenshotURI:     m.ScreenshotURI,
			})
			if len(matches) >= limit {
				truncated = true
				break
			}
		}
	}

	doc := stepLogSearchDoc{
		RunID:      run.ID,
		StepID:     run.ID,
		Query:      q,
		Kind:       kindFilter,
		MatchCount: len(matches),
		Truncated:  truncated,
		Matches:    matches,
	}
	var tb strings.Builder
	tb.WriteString(fmt.Sprintf("%d matches in %s for %q\ns|kind|line|snippet\n", len(matches), run.ID, q))
	for _, hit := range matches {
		tb.WriteString(fmt.Sprintf("%d|%s|%d|%s\n", hit.Moment, shortKind(hit.Kind), hit.Line, strings.ReplaceAll(hit.Snippet, "|", "/")))
	}
	outText := strings.TrimRight(tb.String(), "\n")
	if err := s.DB.Audit(ctx, p, "search_run_logs", run.ID, "ok", len(outText)); err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Content:           []any{map[string]any{"type": "text", "text": s.fence("search:"+run.ID+":"+q, outText)}},
		StructuredContent: doc,
	}, nil
}

func compileGrep(pattern string) func(string) bool {
	if re, err := regexp.Compile("(?i)" + pattern); err == nil {
		return re.MatchString
	}
	low := strings.ToLower(pattern)
	return func(s string) bool {
		return strings.Contains(strings.ToLower(s), low)
	}
}

func parseFieldSet(args map[string]any, key string) map[string]bool {
	out := map[string]bool{}
	switch v := args[key].(type) {
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out[strings.ToLower(strings.TrimSpace(s))] = true
			}
		}
	case []string:
		for _, s := range v {
			if strings.TrimSpace(s) != "" {
				out[strings.ToLower(strings.TrimSpace(s))] = true
			}
		}
	case string:
		for _, part := range strings.Split(v, ",") {
			if strings.TrimSpace(part) != "" {
				out[strings.ToLower(strings.TrimSpace(part))] = true
			}
		}
	}
	return out
}

func firstArgStr(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(strArg(args, k)); s != "" {
			return s
		}
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func singleLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxRunes-1]) + "…"
}

func clipLines(s string, maxLines, maxRunes int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], "…")
	}
	joined := strings.Join(lines, "\n")
	if utf8.RuneCountInString(joined) <= maxRunes {
		return joined
	}
	r := []rune(joined)
	return string(r[:maxRunes-1]) + "…"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
