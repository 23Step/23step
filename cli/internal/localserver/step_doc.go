package localserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
)

type localRunStats struct {
	EntryCount        int
	ErrorCount        int
	ErrorSummary      string
	ErrorDetail       string
	DurationMS        int64
	LiveStartMS       int64
	FinalizedAt       string
	UpdatedAt         string
	UpdatedUnixNano   int64
	CompletedUnixNano int64
	StepStatus        string
	StepStatusLabel   string
	StepStatusDetail  string
	Harness           string
	Model             string
	Hostname          string
}

func computeLocalRunStats(run RunRecord, frames []contract.StoredFrame, events []StoredEvent, now time.Time) localRunStats {
	var traceForStatus []contract.TraceEvent
	if len(events) > 0 {
		traceForStatus = make([]contract.TraceEvent, len(events))
		for i, ev := range events {
			evArgs := ""
			if (ev.Kind == "tool_call" && contract.IsAskUserQuestionTool(ev.ToolName)) || contract.IsWaitingForUserStatus(ev.Status) {
				evArgs = ev.Args
			}
			traceForStatus[i] = contract.TraceEvent{
				Kind:     ev.Kind,
				Ts:       ev.Ts,
				ToolName: ev.ToolName,
				Status:   ev.Status,
				Text:     ev.Text,
				Args:     evArgs,
				Result:   ev.Result,
			}
		}
	}

	var maxFrameNS int64
	spans := make([]contract.EntrySpan, 0, len(frames)+len(events))
	for _, f := range frames {
		if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok {
			spans = append(spans, sp)
			if u := sp.Start.UnixNano(); u > maxFrameNS {
				maxFrameNS = u
			}
		}
	}

	toolErrs := 0
	otherErrs := 0
	harness := run.Harness
	model := run.Model
	host := run.Hostname
	for _, ev := range events {
		if contract.IsTraceErrorStatus(ev.Status) {
			if ev.Kind == "tool_call" || ev.Kind == "tool_result" {
				toolErrs++
			} else {
				otherErrs++
			}
		}
		if sp, ok := contract.EntrySpanFromTS(ev.Ts, ev.DurationMS); ok {
			spans = append(spans, sp)
		}
		if harness == "" && ev.Harness != "" {
			harness = ev.Harness
		}
		if ev.Model != "" {
			model = ev.Model
		}
		if host == "" && ev.Hostname != "" {
			host = ev.Hostname
		}
	}
	if host == "" {
		for _, f := range frames {
			if f.Hostname != "" {
				host = f.Hostname
				break
			}
		}
	}

	outcome := firstNonEmpty(run.Outcome, run.Status)
	stepStatus, stepStatusLabel, stepStatusDetail := contract.ResolveRunStatusAt(
		run.Finalized, run.Killed, outcome, run.OutcomeDetail, traceForStatus, maxFrameNS, 0,
	)
	errorCount, _, _, _ := contract.ResolveStepErrorCounts(toolErrs, 0, otherErrs, stepStatus)
	durationMS, liveStartMS := contract.ComputeStepTiming(run.CreatedAt, run.Finalized, run.FinalizedAt, spans, now)

	updatedNano := run.UpdatedUnix
	if updatedNano <= 0 {
		updatedNano = run.CreatedUnix
	}
	for _, sp := range spans {
		if u := sp.End.UnixNano(); u > updatedNano {
			updatedNano = u
		}
	}
	updatedAt := run.CreatedAt
	if updatedNano > 0 {
		updatedAt = time.Unix(0, updatedNano).UTC().Format(time.RFC3339Nano)
	}
	var completedNano int64
	if run.Finalized {
		if t, ok := contract.ParseStepTime(run.FinalizedAt); ok {
			completedNano = t.UTC().UnixNano()
		} else {
			completedNano = updatedNano
		}
	}

	entryCount := len(frames) + len(events)
	if entryCount == 0 {
		entryCount = run.FrameCount + run.EventCount
	}

	return localRunStats{
		EntryCount:        entryCount,
		ErrorCount:        errorCount,
		ErrorSummary:      contract.FormatErrorCount(errorCount),
		ErrorDetail:       contract.FormatErrorBreakdown(toolErrs, 0, otherErrs, stepStatus),
		DurationMS:        durationMS,
		LiveStartMS:       liveStartMS,
		FinalizedAt:       run.FinalizedAt,
		UpdatedAt:         updatedAt,
		UpdatedUnixNano:   updatedNano,
		CompletedUnixNano: completedNano,
		StepStatus:        stepStatus,
		StepStatusLabel:   stepStatusLabel,
		StepStatusDetail:  stepStatusDetail,
		Harness:           harness,
		Model:             model,
		Hostname:          host,
	}
}

func (s *Server) buildStepDocument(ctx context.Context, baseURL, runID string) (contract.StepDocument, RunDetail, error) {
	detail, err := s.store.GetRunDetail(ctx, runID)
	if err != nil {
		return contract.StepDocument{}, RunDetail{}, err
	}
	anns, err := s.store.ListAnnotations(ctx, runID)
	if err != nil {
		anns = map[string]contract.Annotation{}
	}
	run := detail.Run
	now := time.Now().UTC()

	// Build session chain (for Run Graph #sessiongraph + prev/next buttons).
	var chain []RunRecord
	if run.SessionID != "" {
		chain, _ = s.store.ListRunsBySession(ctx, run.SessionID)
	} else {
		chain, _ = s.store.ListRunsBySession(ctx, "run:"+run.ID)
	}
	if len(chain) == 0 {
		chain = []RunRecord{run}
	}
	chainStats := make([]localRunStats, len(chain))
	for i, sr := range chain {
		if sr.ID == run.ID {
			chainStats[i] = computeLocalRunStats(sr, detail.Frames, detail.Events, now)
		} else {
			sFrames, _ := s.store.ListFrames(ctx, sr.ID)
			sEvents, _ := s.store.ListEvents(ctx, sr.ID)
			chainStats[i] = computeLocalRunStats(sr, sFrames, sEvents, now)
		}
	}
	sessionSteps, prevID, nextID, prevURL, nextURL := localSessionView(baseURL, run.ID, chain, chainStats)

	// Convert run-level comments (seq == 0 && event_id == "") to contract.Comment.
	docComments := make([]contract.Comment, 0, len(detail.Comments))
	for _, c := range detail.Comments {
		if c.Seq == 0 && c.EventID == "" {
			docComments = append(docComments, contract.Comment{
				ID:        c.ID,
				Author:    c.Author,
				Text:      c.Text,
				CreatedAt: c.CreatedAt,
			})
		}
	}

	stepURL := baseURL + "/s/" + run.ID
	askIn23step := s.localAskIn23stepEnabled(ctx)
	doc := contract.StepDocument{
		Schema:          contract.StepSchema,
		ShareID:         run.ID,
		RunURL:          stepURL,
		StepURL:         stepURL,
		RunID:           run.ID,
		RunName:         run.RunName,
		Hostname:        run.Hostname,
		ScreenW:         run.ScreenW,
		ScreenH:         run.ScreenH,
		Scale:           run.Scale,
		CreatedAt:       run.CreatedAt,
		Finalized:       run.Finalized,
		FinalizedAt:     run.FinalizedAt,
		Killed:          run.Killed,
		Source:          run.Source,
		Visibility:      contract.VisPrivate,
		Discoverability: contract.DiscHidden,
		Owner:           "local",
		Viewer:          "local",
		CanWrite:        true,
		CanManage:       false,
		Prompt:          run.Prompt,
		SessionID:       run.SessionID,
		ConversationID:  run.ConversationID,
		SessionTitle:    run.SessionTitle,
		AgentName:       run.AgentName,
		AgentRole:       run.AgentRole,
		GitRepo:         run.GitRepo,
		GitBranch:       run.GitBranch,
		Workspace:       run.Workspace,
		IsBackground:    run.IsBackground,
		BackgroundKind:  run.BackgroundKind,
		PreviousRunID:   prevID,
		NextRunID:       nextID,
		PreviousStepID:  prevID,
		NextStepID:      nextID,
		PreviousURL:     prevURL,
		NextURL:         nextURL,
		Session:         sessionSteps,
		SessionRunCount: len(chain),
		Comments:        docComments,
		UserQuestions:   s.store.ListRunUserQuestions(ctx, run.ID),
		AskIn23step:     &askIn23step,
		Frames:          make([]contract.StepFrame, 0, len(detail.Frames)),
		Commands:        make([]contract.CommandEntry, 0),
		Events:          make([]contract.TraceEvent, 0, len(detail.Events)),
	}

	for _, f := range detail.Frames {
		ann := contract.Annotation{Seq: f.Seq, Strokes: []contract.Stroke{}, Notes: []contract.Pin{}}
		if got, ok := anns[frameAnnKey(f.Seq)]; ok {
			ann = got
		}
		imageURL := baseURL + "/s/" + run.ID + "/frames/" + strconv.Itoa(f.Seq)
		thumbURL := baseURL + "/s/" + run.ID + "/thumb/" + strconv.Itoa(f.Seq)
		if f.Branch != "" && f.Branch != "main" {
			q := "?branch=" + f.Branch
			imageURL += q
			thumbURL += q
		}
		if doc.Hostname == "" && f.Hostname != "" {
			doc.Hostname = f.Hostname
		}
		doc.Frames = append(doc.Frames, contract.StepFrame{
			Seq: f.Seq, Trigger: f.Trigger, Ts: f.Ts, X: f.X, Y: f.Y,
			WindowTitle: f.WindowTitle, App: f.App, URL: f.URL, Hostname: f.Hostname,
			Button: f.Button, KeyCategory: f.KeyCategory, Source: f.Source,
			Description: f.Description,
			ImageURL:    imageURL,
			ThumbURL:    thumbURL,
			Annotations: ann,
			Branch:      f.Branch, ParentBranch: f.ParentBranch, ForkKind: f.ForkKind,
			ForkSeq: f.ForkSeq, ForkBranch: f.ForkBranch, Join: f.Join, ReceivedAt: f.ReceivedAt,
			Monitor: f.Monitor, Element: f.Element, Artifact: f.Artifact,
			Width: f.Width, Height: f.Height, SHA256: f.SHA256, PHash: f.PHash,
			IdenticalToSeq: f.IdenticalToSeq, DOMSnapshot: f.DOMSnapshot,
		})
	}

	var totalIn, totalOut, totalCache, totalAll int64
	for _, ev := range detail.Events {
		evTotal := contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
		totalIn += ev.InputTokens
		totalOut += ev.OutputTokens
		totalCache += ev.CacheReadTokens
		totalAll += evTotal
		var evAnn *contract.Annotation
		if got, ok := anns[eventAnnKey(ev.ID)]; ok {
			cp := got
			evAnn = &cp
		}
		if doc.Hostname == "" && ev.Hostname != "" {
			doc.Hostname = ev.Hostname
		}
		doc.Events = append(doc.Events, contract.TraceEvent{
			ID: ev.ID, Kind: ev.Kind, Ts: ev.Ts, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Hostname: ev.Hostname, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
			InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
			CacheReadTokens: ev.CacheReadTokens, TotalTokens: evTotal,
			Truncated: ev.Truncated, Redacted: ev.Redacted,
			Annotations: evAnn,
		})
	}
	if got, ok := anns[promptAnnKey]; ok {
		cp := got
		doc.PromptAnnotations = &cp
	}
	if totalAll == 0 {
		totalIn, totalOut, totalCache = run.InputTokens, run.OutputTokens, run.CacheReadTokens
		totalAll = contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens)
	}
	if totalAll > 0 {
		doc.TokenUsage = &contract.TokenUsage{
			InputTokens:     totalIn,
			OutputTokens:    totalOut,
			CacheReadTokens: totalCache,
			TotalTokens:     totalAll,
		}
	}

	// Build journey branches when frames carry branch metadata.
	var branchNodes []contract.BranchNode
	for _, f := range doc.Frames {
		branchNodes = append(branchNodes, contract.BranchNode{
			Kind: "frame", Branch: f.Branch, ParentBranch: f.ParentBranch,
			ForkKind: f.ForkKind, ForkBranch: f.ForkBranch, ForkSeq: f.ForkSeq, Join: f.Join,
		})
	}
	doc.Branches = contract.BuildBranches(branchNodes)

	st := computeLocalRunStats(run, detail.Frames, detail.Events, now)
	doc.Harness = st.Harness
	if doc.Hostname == "" && st.Hostname != "" {
		doc.Hostname = st.Hostname
	}
	for i, sr := range chain {
		if doc.ConversationID == "" && strings.TrimSpace(sr.ConversationID) != "" {
			doc.ConversationID = strings.TrimSpace(sr.ConversationID)
		}
		if doc.Harness == "" {
			if strings.TrimSpace(sr.Harness) != "" {
				doc.Harness = strings.TrimSpace(sr.Harness)
			} else if i < len(chainStats) && strings.TrimSpace(chainStats[i].Harness) != "" {
				doc.Harness = strings.TrimSpace(chainStats[i].Harness)
			}
		}
		if doc.Hostname == "" {
			if strings.TrimSpace(sr.Hostname) != "" {
				doc.Hostname = strings.TrimSpace(sr.Hostname)
			} else if i < len(chainStats) && strings.TrimSpace(chainStats[i].Hostname) != "" {
				doc.Hostname = strings.TrimSpace(chainStats[i].Hostname)
			}
		}
	}
	doc.Running = !doc.Finalized
	doc.StepStatus = st.StepStatus
	doc.StepStatusLabel = st.StepStatusLabel
	doc.StepStatusDetail = st.StepStatusDetail
	doc.RunStatus = st.StepStatus
	doc.RunStatusLabel = st.StepStatusLabel
	doc.DurationMS = st.DurationMS
	doc.LiveStartMS = st.LiveStartMS
	var latestFgID string
	anyRunning := false
	for _, sr := range chain {
		if !sr.Finalized {
			anyRunning = true
		}
		if !sr.IsBackground {
			latestFgID = sr.ID
		}
	}
	if !anyRunning && !run.IsBackground && run.CommitReady && run.Finalized && runStatusAllowsCommitReady(st.StepStatus, run.Killed) && (latestFgID == "" || latestFgID == run.ID) {
		doc.CommitReady = true
		doc.CommitBranch = effectiveCommitBranch(run)
	}
	doc.DurationLabel = contract.FormatStepDuration(st.DurationMS, doc.Running)

	return doc, detail, nil
}

func localSessionView(base, current string, chain []RunRecord, stats []localRunStats) (steps []contract.SessionStep, prevID, nextID, prevURL, nextURL string) {
	idxByID := make(map[string]int, len(chain))
	for i, run := range chain {
		idxByID[run.ID] = i
	}
	steps = make([]contract.SessionStep, 0, len(chain))
	at := -1
	for i, run := range chain {
		stepURL := base + "/s/" + run.ID
		parentID := ""
		if run.PreviousRunID != "" {
			if _, ok := idxByID[run.PreviousRunID]; ok {
				parentID = run.PreviousRunID
			}
		}
		stCode := ""
		stLabel := ""
		durLabel := ""
		if i < len(stats) {
			stCode = stats[i].StepStatus
			stLabel = stats[i].StepStatusLabel
			durLabel = contract.FormatStepDuration(stats[i].DurationMS, !run.Finalized)
		} else {
			stCode, stLabel, _ = contract.ResolveRunStatus(run.Finalized, run.Killed, run.Outcome, run.OutcomeDetail, nil)
		}
		steps = append(steps, contract.SessionStep{
			ID:              run.ID,
			ShareID:         run.ID,
			Name:            run.RunName,
			Hostname:        run.Hostname,
			Prompt:          run.Prompt,
			RunURL:          stepURL,
			URL:             stepURL,
			Current:         run.ID == current,
			PreviousRunID:   parentID,
			PreviousStepID:  parentID,
			IsBackground:    run.IsBackground,
			BackgroundKind:  run.BackgroundKind,
			Visibility:      contract.VisPrivate,
			Discoverability: contract.DiscHidden,
			AgentName:       run.AgentName,
			AgentRole:       run.AgentRole,
			Killed:          run.Killed,
			Finalized:       run.Finalized,
			RunStatus:       stCode,
			RunStatusLabel:  stLabel,
			StepStatus:      stCode,
			StepStatusLabel: stLabel,
			DurationLabel:   durLabel,
		})
		if run.ID == current {
			at = i
		}
	}
	if at >= 0 {
		curRun := chain[at]
		if curRun.PreviousRunID != "" {
			if pIdx, ok := idxByID[curRun.PreviousRunID]; ok {
				prevID = steps[pIdx].ID
				prevURL = steps[pIdx].URL
			}
		} else if at > 0 && !curRun.IsBackground {
			for j := at - 1; j >= 0; j-- {
				if !chain[j].IsBackground {
					prevID = steps[j].ID
					prevURL = steps[j].URL
					break
				}
			}
		}
		for j := 0; j < len(chain); j++ {
			if j != at && chain[j].PreviousRunID == current && !chain[j].IsBackground {
				nextID = steps[j].ID
				nextURL = steps[j].URL
				break
			}
		}
		if nextID == "" {
			for j := 0; j < len(chain); j++ {
				if j != at && chain[j].PreviousRunID == current {
					nextID = steps[j].ID
					nextURL = steps[j].URL
					break
				}
			}
		}
		if nextID == "" && !curRun.IsBackground {
			for j := at + 1; j < len(chain); j++ {
				if !chain[j].IsBackground && chain[j].PreviousRunID == "" {
					nextID = steps[j].ID
					nextURL = steps[j].URL
					break
				}
			}
		}
	}
	return steps, prevID, nextID, prevURL, nextURL
}

const (
	promptAnnKey              = "prompt"
	localHTMLToolDeferBytes   = 24 * 1024
	localHTMLToolPreviewBytes = 512
	localHTMLToolArgFieldMax  = 200
)

func frameAnnKey(seq int) string  { return "frame:" + strconv.Itoa(seq) }
func cmdAnnKey(seq int) string    { return "cmd:" + strconv.Itoa(seq) }
func eventAnnKey(id string) string { return "event:" + id }

func wantsJSONAccept(r *http.Request) bool {
	accept := r.Header.Get("Accept")
	j := strings.Index(accept, "application/json")
	if j < 0 {
		return false
	}
	h := strings.Index(accept, "text/html")
	return h < 0 || j < h
}

func (s *Server) handleStepPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	raw := r.PathValue("id")
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	default:
		switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format"))) {
		case "json":
			format = "json"
		case "md", "markdown":
			format = "md"
		default:
			if wantsJSONAccept(r) {
				format = "json"
			}
		}
	}
	if !contract.ValidRunID(id) {
		if format == "html" {
			http.NotFound(w, r)
		} else {
			writeJSONErr(w, http.StatusNotFound, "not found")
		}
		return
	}

	s.maybeReapStale(r.Context())
	base := s.baseURL(r)
	doc, detail, err := s.buildStepDocument(r.Context(), base, id)
	if errors.Is(err, ErrNotFound) {
		if format == "html" {
			http.NotFound(w, r)
		} else {
			writeJSONErr(w, http.StatusNotFound, "not found")
		}
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var fu contract.FollowUpAction
	if contract.CanonicalLaunchHarness(doc.Harness).ID == "antigravity-app" {
		localHostKey := contract.NormalizeHostname(s.currentLocalHostname())
		onlineSidecars := s.store.OnlineSidecarHosts(r.Context())
		var localInst, localEn, cliAvail *bool
		cliBadge := ""
		if localHostKey != "" && contract.NormalizeHostname(doc.Hostname) == localHostKey {
			localInst, localEn = s.localSidecarDiskStatus()
			av, badge := s.localCLIFallbackState(r.Context(), localHostKey)
			cliAvail = &av
			cliBadge = badge
		}
		fu = contract.BuildFollowUpActionWithOptions(
			doc.SessionID,
			doc.ConversationID,
			doc.RunID,
			doc.Harness,
			doc.Hostname,
			contract.CleanLocalWorkspacePath(doc.Workspace),
			true,
			s.localFollowUpOptionsForHost(doc.Hostname, onlineSidecars, localHostKey, localInst, localEn, cliAvail, cliBadge),
		)
	} else {
		fu = contract.BuildFollowUpAction(doc.SessionID, doc.ConversationID, doc.RunID, doc.Harness, doc.Hostname, contract.CleanLocalWorkspacePath(doc.Workspace), true)
	}
	if fu.Available {
		doc.FollowUp = &fu
	}

	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		var out any = doc
		if r.URL.Query().Get("delta") == "1" {
			pdig := strings.TrimSpace(r.URL.Query().Get("pdig"))
			fc, fcErr := strconv.Atoi(r.URL.Query().Get("fc"))
			cc, ccErr := strconv.Atoi(r.URL.Query().Get("cc"))
			ec, ecErr := strconv.Atoi(r.URL.Query().Get("ec"))
			if pdig != "" && fcErr == nil && ccErr == nil && ecErr == nil {
				if gotPdig, ok := contract.StepPrefixDigest(doc, fc, cc, ec); ok && gotPdig == pdig {
					out = contract.BuildStepDelta(doc, fc, cc, ec)
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(out)
		return

	case "md":
		md := renderMarkdownExport(detail, base)
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", "23step-"+id[:8]+".md"))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, md)
		return
	}

	htmlDoc := trimLocalStepDocForHTML(doc)
	payload, err := json.Marshal(htmlDoc)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Prevent any </script> sequence inside trace payloads from closing the JSON script tag.
	safePayload := strings.ReplaceAll(string(payload), "</", `<\/`)

	title := firstNonEmpty(doc.RunName, contract.PromptTitle(doc.Prompt), "Run "+doc.RunID[:8]) + " · 23step"
	commitControl := ""
	if doc.CommitReady {
		ca := contract.BuildCommitActionLinks(true, doc.SessionID, doc.RunID, doc.Harness, doc.Hostname, contract.CleanLocalWorkspacePath(doc.Workspace), doc.CommitBranch, true)
		if ca.Ready {
			commitControl = string(viewer.RenderCommitReadyMenuHTML(ca, "btn-sm"))
		}
	}
	launchControl := ""
	if ll := contract.BuildLaunchResumeLink(doc.SessionID, doc.ConversationID, doc.RunID, doc.Harness, doc.Hostname, true); ll.Href != "" {
		cls := "ghost btn btn-sm launch-resume-btn"
		if ll.NativeResume {
			cls += " is-native-resume"
		}
		launchControl = `<a id="launch-resume-btn" class="` + cls + `" href="` + html.EscapeString(ll.Href) + `" title="` + html.EscapeString(ll.Title) + `" data-launch-resume>` + string(localLaunchResumeIcon()) + `<span>` + html.EscapeString(ll.Label) + `</span></a>`
	}
	shareControls := `<div class="share-controls">` +
		commitControl +
		launchControl +
		`<div class="link-group">` +
		`<input id="steplink" readonly value="` + html.EscapeString(doc.StepURL) + `" aria-label="Run link">` +
		`<button id="copy" class="ghost btn-sm" type="button">Copy link</button>` +
		`</div></div>`

	headPre := ""
	if strings.TrimSpace(s.cfg.Token) == "" && s.launchCSRF != "" {
		headPre = `<meta name="step23-launch-csrf" content="` + html.EscapeString(s.launchCSRF) + `">`
	}
	localAgentInstr := viewer.LocalReplayAgentInstructions(strings.TrimRight(base, "/")+"/mcp", "run", doc.ShareID)
	page := viewer.StepPageTemplate
	page = strings.ReplaceAll(page, "__HEAD_PRE__", headPre)
	page = strings.ReplaceAll(page, "__AGENT_META__", viewer.AgentMCPMetaTag(localAgentInstr))
	page = strings.ReplaceAll(page, "__AGENT_HINT__", viewer.AgentMCPHiddenBlock(localAgentInstr))
	page = strings.ReplaceAll(page, "__PAGE_TITLE__", html.EscapeString(title))
	page = strings.ReplaceAll(page, "__SEO_HEAD__", "")
	page = strings.ReplaceAll(page, "__HEAD_LINKS__", localHeadLinks+localStepPreload)
	page = strings.ReplaceAll(page, "__HEADER_CLASS__", "")
	page = strings.ReplaceAll(page, "__BRAND__", localBrandHTML)
	page = strings.ReplaceAll(page, "__NAV__", localNavHTML(""))
	page = strings.ReplaceAll(page, "__SHARE_CONTROLS__", shareControls)
	page = strings.ReplaceAll(page, "__ACCOUNT__", s.localAccountSlotHTML(r.Context()))
	page = strings.ReplaceAll(page, "__PUBLIC_BANNER__", "")
	page = strings.ReplaceAll(page, "__SHARE_ID__", doc.ShareID)
	page = strings.ReplaceAll(page, "__PAYLOAD__", safePayload)
	page = strings.ReplaceAll(page, "__BODY_SCRIPTS__", localNavScript+localStepScript+localTourScript)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, page)
}

func trimLocalUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes || maxBytes <= 0 {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func hasLocalEventAnnotation(ann *contract.Annotation) bool {
	if ann == nil {
		return false
	}
	return strings.TrimSpace(ann.Comment) != "" || len(ann.Notes) > 0 || len(ann.Strokes) > 0
}

func trimLocalToolArgsForHTML(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil && len(obj) > 0 && len(obj) <= 32 {
			slim := make(map[string]any, len(obj))
			for k, v := range obj {
				switch val := v.(type) {
				case string:
					if len(val) > localHTMLToolArgFieldMax {
						slim[k] = trimLocalUTF8Bytes(val, 180) + "…"
					} else {
						slim[k] = val
					}
				case nil, bool, float64:
					slim[k] = val
				default:
					if sub, err := json.Marshal(val); err == nil {
						if len(sub) <= localHTMLToolArgFieldMax {
							slim[k] = val
						} else {
							slim[k] = trimLocalUTF8Bytes(string(sub), 160) + "…"
						}
					}
				}
			}
			if encoded, err := json.Marshal(slim); err == nil && len(encoded) < len(raw) && len(encoded) <= maxBytes*2 {
				return string(encoded)
			}
		}
	}
	return trimLocalUTF8Bytes(raw, maxBytes)
}

func trimLocalStepDocForHTML(doc contract.StepDocument) contract.StepDocument {
	doc.Sheets = nil
	if len(doc.Frames) > 0 {
		frames := make([]contract.StepFrame, len(doc.Frames))
		for i, f := range doc.Frames {
			f.SHA256 = ""
			f.PHash = ""
			f.DOMSnapshot = ""
			frames[i] = f
		}
		doc.Frames = frames
	}
	if len(doc.Events) == 0 {
		return doc
	}
	totalToolBytes := 0
	for _, ev := range doc.Events {
		if ev.Kind == "tool_call" || ev.Kind == "tool_result" {
			totalToolBytes += len(ev.Args) + len(ev.Result)
		}
	}
	if totalToolBytes <= localHTMLToolDeferBytes {
		return doc
	}
	events := make([]contract.TraceEvent, len(doc.Events))
	anyDeferred := false
	for i, ev := range doc.Events {
		if (ev.Kind == "tool_call" || ev.Kind == "tool_result") && !hasLocalEventAnnotation(ev.Annotations) {
			keepArgs := strings.Contains(strings.ToLower(ev.ToolName), "ask")
			if !keepArgs && len(ev.Args) > localHTMLToolPreviewBytes {
				ev.ArgsBytes = len(ev.Args)
				ev.Args = trimLocalToolArgsForHTML(ev.Args, localHTMLToolPreviewBytes)
				ev.ArgsDeferred = true
				anyDeferred = true
			}
			if len(ev.Result) > localHTMLToolPreviewBytes {
				ev.ResultBytes = len(ev.Result)
				ev.Result = trimLocalUTF8Bytes(ev.Result, localHTMLToolPreviewBytes)
				ev.ResultDeferred = true
				anyDeferred = true
			}
		}
		events[i] = ev
	}
	doc.Events = events
	doc.EventsDeferred = anyDeferred
	return doc
}

type localTracePayloadItem struct {
	ID     string `json:"id"`
	Args   string `json:"args,omitempty"`
	Result string `json:"result,omitempty"`
}

func (s *Server) handleStepTraceEvents(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.store.GetRun(r.Context(), id); errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	evs, err := s.store.ListEvents(r.Context(), id)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]localTracePayloadItem, 0, len(evs))
	for _, ev := range evs {
		if ev.Args == "" && ev.Result == "" {
			continue
		}
		items = append(items, localTracePayloadItem{ID: ev.ID, Args: ev.Args, Result: ev.Result})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Events []localTracePayloadItem `json:"events"`
	}{Events: items})
}

func (s *Server) handleStepTraceEventByID(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	eid := strings.TrimSpace(r.PathValue("eid"))
	if !contract.ValidRunID(id) || eid == "" {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	ev, found, err := s.store.GetEvent(r.Context(), id, eid)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	writeJSON(w, http.StatusOK, localTracePayloadItem{ID: ev.ID, Args: ev.Args, Result: ev.Result})
}

func (s *Server) handleStepPostComment(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	text := contract.CleanNote(body.Text)
	if text == "" {
		writeJSONErr(w, http.StatusBadRequest, "comment is empty")
		return
	}
	c, err := s.store.AddComment(r.Context(), id, 0, "", nil, nil, "local", text)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	all, _ := s.store.ListComments(r.Context(), id, false)
	thread := make([]contract.Comment, 0, len(all))
	for _, row := range all {
		if row.Seq == 0 && row.EventID == "" {
			thread = append(thread, contract.Comment{
				ID:        row.ID,
				Author:    row.Author,
				Text:      row.Text,
				CreatedAt: row.CreatedAt,
			})
		}
	}
	s.hub.notify()
	writeJSON(w, http.StatusOK, map[string]any{
		"comment": contract.Comment{
			ID:        c.ID,
			Author:    c.Author,
			Text:      c.Text,
			CreatedAt: c.CreatedAt,
		},
		"comments": thread,
	})
}

func (s *Server) handleStepDeleteComment(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	cid := strings.TrimSpace(r.PathValue("cid"))
	if !contract.ValidRunID(id) || cid == "" {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	remaining, err := s.store.DeleteComment(r.Context(), id, cid)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	thread := make([]contract.Comment, 0, len(remaining))
	for _, row := range remaining {
		if row.Seq == 0 && row.EventID == "" {
			thread = append(thread, contract.Comment{
				ID:        row.ID,
				Author:    row.Author,
				Text:      row.Text,
				CreatedAt: row.CreatedAt,
			})
		}
	}
	s.hub.notify()
	writeJSON(w, http.StatusOK, map[string]any{"comments": thread})
}

func parseIfMatchVersion(h string) (int, bool) {
	h = strings.TrimSpace(h)
	h = strings.Trim(h, `"`)
	if h == "" {
		return 0, false
	}
	n, err := strconv.Atoi(h)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (s *Server) writeLocalAnnotation(w http.ResponseWriter, r *http.Request, runID, annKey string, seq int, flexSeq, validateTextPins bool) {
	match, ok := parseIfMatchVersion(r.Header.Get("If-Match"))
	if !ok {
		writeJSONErr(w, http.StatusPreconditionRequired, "If-Match version is required")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, contract.MaxAnnotationBytes+1))
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, "read failed")
		return
	}
	if len(body) > contract.MaxAnnotationBytes {
		writeJSONErr(w, http.StatusRequestEntityTooLarge, "annotation is too large")
		return
	}
	var ann contract.Annotation
	if err := json.Unmarshal(body, &ann); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	expectSeq := seq
	if flexSeq {
		if ann.Seq < 0 || ann.Seq > contract.MaxSeq {
			writeJSONErr(w, http.StatusBadRequest, "seq out of range")
			return
		}
		expectSeq = ann.Seq
	}
	ann, err = contract.ValidateAnnotation(ann, expectSeq)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := s.store.PutAnnotation(r.Context(), runID, annKey, ann, match, "local", validateTextPins)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if errors.Is(err, ErrConflict) {
		writeJSON(w, http.StatusPreconditionFailed, saved)
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.hub.notify()
	w.Header().Set("ETag", strconv.Itoa(saved.Version))
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handlePutFrameAnnotations(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if !contract.ValidRunID(id) || err != nil || seq < 1 || seq > contract.MaxSeq {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	has, err := s.store.HasFrame(r.Context(), id, seq)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !has {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	s.writeLocalAnnotation(w, r, id, frameAnnKey(seq), seq, false, false)
}

func (s *Server) handlePutCommandAnnotations(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if !contract.ValidRunID(id) || err != nil || seq < 1 || seq > contract.MaxSeq {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	s.writeLocalAnnotation(w, r, id, cmdAnnKey(seq), seq, false, true)
}

func (s *Server) handlePutEventAnnotations(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	eid := strings.TrimSpace(r.PathValue("eid"))
	if !contract.ValidRunID(id) || eid == "" || len(eid) > 200 {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if _, found, err := s.store.GetEvent(r.Context(), id, eid); err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	} else if !found {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	s.writeLocalAnnotation(w, r, id, eventAnnKey(eid), 0, true, true)
}

func (s *Server) handlePutPromptAnnotations(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	s.writeLocalAnnotation(w, r, id, promptAnnKey, 0, true, true)
}
