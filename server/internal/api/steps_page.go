package api

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) stepsPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		next := "/app/runs"
		if r.URL != nil && r.URL.Path == "/app/steps" {
			next = "/app/steps"
		}
		if r.URL.RawQuery != "" {
			next += "?" + r.URL.RawQuery
		}
		if s.beginBrowserLogin(w, r, next) {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to see runs")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeRead) {
		writeErr(w, http.StatusForbidden, "missing scope")
		return
	}
	author := strings.TrimSpace(r.URL.Query().Get("author"))
	rawView := r.URL.Query().Get("view")
	view := rawView
	sharedAll := false
	switch view {
	case "squad", "team", "org", "mine":
	default:
		if author != "" && !strings.EqualFold(author, strings.TrimSpace(p.Email)) {
			view = "shared"
			sharedAll = true
		} else {
			view = "mine"
		}
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := r.URL.Query().Get("in")
	if scope != "prompts" {
		scope = ""
	}
	cursor := r.URL.Query().Get("cursor")
	offset := 0
	if rawOff := strings.TrimSpace(r.URL.Query().Get("offset")); rawOff != "" {
		if parsedOff, oerr := strconv.Atoi(rawOff); oerr == nil && parsedOff > 0 {
			offset = parsedOff
		}
	}
	includeEmpty := r.URL.Query().Get("empty") == "1"
	harness := strings.TrimSpace(r.URL.Query().Get("harness"))
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	hostname := strings.TrimSpace(r.URL.Query().Get("hostname"))
	visibility := normalizeStepVisibilityFilter(r.URL.Query().Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(r.URL.Query().Get("discoverability"))
	statusFilter := normalizeStepStatusFilter(r.URL.Query().Get("status"))
	sortBy, sortDir := normalizeStepSort(r.URL.Query().Get("sort"), r.URL.Query().Get("dir"))
	layout := normalizeStepLayout(r.URL.Query().Get("layout"))
	hasScreenshots := parseStepBoolParam(r.URL.Query().Get("has_screenshots")) || parseStepBoolParam(r.URL.Query().Get("with_screenshots"))
	hasErrors := parseStepBoolParam(r.URL.Query().Get("has_errors")) || parseStepBoolParam(r.URL.Query().Get("with_errors")) || parseStepBoolParam(r.URL.Query().Get("errors"))
	kind := normalizeStepListKind(r.URL.Query().Get("kind"), r.URL.Query().Get("background"))
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))

	email := strings.ToLower(strings.TrimSpace(p.Email))
	var retentionOrg tenant.Org
	hasRetention := false
	if org, err := s.accounts.Org(r.Context(), p.OrgID); err == nil {
		retentionOrg = org
		hasRetention = true
	}
	now := time.Now().UTC()
	s.scheduleStaleOrgReap(p.OrgID, now)

	needsPostProcess := statusFilter != "" || sortBy != "created" || hasErrors
	baseFilter := tenant.StepFilter{
		Mine:            view == "mine" && !sharedAll,
		Squad:           view == "squad",
		Team:            view == "team",
		Org:             view == "org",
		Author:          author,
		Harness:         harness,
		Model:           model,
		Hostname:        hostname,
		Visibility:      visibility,
		Discoverability: discoverability,
		Status:          statusFilter,
		Query:           query,
		SessionID:       sessionID,
		PromptsOnly:     scope == "prompts",
		IncludeEmpty:    includeEmpty,
		HasScreenshots:  hasScreenshots,
		Kind:            kind,
	}

	var runs []tenant.RunMeta
	var statsBatch []runStats
	next := ""
	nextOffset := 0
	totalMatched := 0

	if !needsPostProcess {
		baseFilter.Cursor = cursor
		baseFilter.Limit = 50
		if sortDir == "asc" {
			baseFilter.SortOrder = "created_asc"
		}
		var err error
		runs, err = s.accounts.ListSteps(r.Context(), p, baseFilter)
		if err != nil {
			s.failPage(w, r, err)
			return
		}
		s.backfillShares(r.Context(), p, runs)
		if len(runs) == 50 {
			last := runs[len(runs)-1]
			next = strconv.FormatInt(last.CreatedUnix, 10) + "\t" + last.ID
		}
		statsBatch = s.buildRunListStatsBatch(r.Context(), p.OrgID, runs, now)
	} else {
		baseFilter.Limit = 500
		baseFilter.MaxLimit = 500
		candidates, err := s.accounts.ListSteps(r.Context(), p, baseFilter)
		if err != nil {
			s.failPage(w, r, err)
			return
		}
		if hasErrors && len(candidates) == 500 {
			sqlErrFilter := baseFilter
			sqlErrFilter.HasErrors = true
			if extra, eerr := s.accounts.ListSteps(r.Context(), p, sqlErrFilter); eerr == nil && len(extra) > 0 {
				seenIDs := make(map[string]bool, len(candidates)+len(extra))
				for _, c := range candidates {
					seenIDs[c.ID] = true
				}
				for _, c := range extra {
					if !seenIDs[c.ID] {
						seenIDs[c.ID] = true
						candidates = append(candidates, c)
					}
				}
			}
		}
		candStats, summaries := s.buildRunListStatsBatchMode(r.Context(), p.OrgID, candidates, now, false)
		type sortableCandidate struct {
			run             tenant.RunMeta
			stats           runStats
			totalTokens     int64
			hasExpiry       bool
			expiresNano     int64
			createdSortNano int64
		}
		filtered := make([]sortableCandidate, 0, len(candidates))
		for i, run := range candidates {
			st := candStats[i]
			if statusFilter != "" && st.StepStatus != statusFilter {
				continue
			}
			if hasErrors && st.ErrorCount <= 0 {
				continue
			}
			totTok := contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens)
			var expNano int64
			hasExp := false
			if hasRetention {
				if _, expAt, _, okExp := retentionOrg.RunExpiry(run, now); okExp {
					if expT, okT := contract.ParseStepTime(expAt); okT {
						expNano = expT.UTC().UnixNano()
						hasExp = true
					}
				}
			}
			cNano := run.CreatedUnix
			if ct, okT := contract.ParseStepTime(run.CreatedAt); okT {
				cNano = ct.UTC().UnixNano()
			}
			filtered = append(filtered, sortableCandidate{
				run:             run,
				stats:           st,
				totalTokens:     totTok,
				hasExpiry:       hasExp,
				expiresNano:     expNano,
				createdSortNano: cNano,
			})
		}
		asc := sortDir == "asc"
		cmpInt64 := func(a, b int64) int {
			if a < b {
				if asc {
					return -1
				}
				return 1
			}
			if a > b {
				if asc {
					return 1
				}
				return -1
			}
			return 0
		}
		sort.SliceStable(filtered, func(i, j int) bool {
			a, b := filtered[i], filtered[j]
			var c int
			switch sortBy {
			case "updated":
				c = cmpInt64(a.stats.UpdatedUnixNano, b.stats.UpdatedUnixNano)
			case "completed":
				if a.run.Finalized != b.run.Finalized {
					return a.run.Finalized
				}
				c = cmpInt64(a.stats.CompletedUnixNano, b.stats.CompletedUnixNano)
			case "duration":
				c = cmpInt64(a.stats.DurationMS, b.stats.DurationMS)
			case "tokens":
				c = cmpInt64(a.totalTokens, b.totalTokens)
			case "steps", "moments":
				c = cmpInt64(int64(a.stats.EntryCount), int64(b.stats.EntryCount))
			case "expiry":
				if a.hasExpiry != b.hasExpiry {
					return a.hasExpiry
				}
				c = cmpInt64(a.expiresNano, b.expiresNano)
			case "errors":
				c = cmpInt64(int64(a.stats.ErrorCount), int64(b.stats.ErrorCount))
			case "screenshots":
				c = cmpInt64(int64(a.run.ScreenshotCount), int64(b.run.ScreenshotCount))
			default:
				c = cmpInt64(a.createdSortNano, b.createdSortNano)
			}
			if c != 0 {
				return c < 0
			}
			if a.createdSortNano != b.createdSortNano {
				return a.createdSortNano > b.createdSortNano
			}
			return a.run.ID > b.run.ID
		})
		totalMatched = len(filtered)
		if offset > len(filtered) {
			offset = len(filtered)
		}
		end := offset + 50
		if end > len(filtered) {
			end = len(filtered)
		} else if end < len(filtered) {
			nextOffset = end
		}
		pageSlice := filtered[offset:end]
		runs = make([]tenant.RunMeta, len(pageSlice))
		statsBatch = make([]runStats, len(pageSlice))
		for i, item := range pageSlice {
			runs[i] = item.run
			statsBatch[i] = item.stats
		}
		s.backfillShares(r.Context(), p, runs)
		s.hydratePagePreviewCards(r.Context(), p.OrgID, runs, statsBatch, summaries, now)
	}

	rows := make([]listedStep, len(runs))
	anyOwned := false
	launchesDisabled := s.accounts != nil && s.accounts.OrgLaunchesDisabled(r.Context(), p.OrgID)
	var latestFgBySess map[string]string
	if !launchesDisabled && len(runs) > 0 && s.accounts != nil {
		sids := make([]string, 0, len(runs))
		seenSID := map[string]bool{}
		for _, run := range runs {
			if sid := strings.TrimSpace(run.SessionID); sid != "" && !strings.HasPrefix(sid, "run:") && !seenSID[sid] {
				seenSID[sid] = true
				sids = append(sids, sid)
			}
		}
		if len(sids) > 0 {
			latestFgBySess = s.accounts.LatestForegroundRunIDs(r.Context(), p.OrgID, sids)
		}
	}
	commitMenuSize := "btn-xs"
	if layout == "list" {
		commitMenuSize = "btn-2xs"
	}
	for i, run := range runs {
		label := strings.TrimSpace(run.Name)
		if label == "" {
			label = contract.PromptTitle(run.Prompt)
		}
		if label == "" {
			label = run.ID
		}
		owned := email != "" && strings.EqualFold(email, run.OwnerEmail)
		if owned {
			anyOwned = true
		}
		expires := ""
		expiresShort := ""
		expiresAt := ""
		expiresTitle := ""
		if hasRetention {
			var inDays int
			var okExp bool
			expires, expiresAt, inDays, okExp = retentionOrg.RunExpiry(run, now)
			if okExp {
				switch {
				case expires == "Expired":
					expiresShort = "Expired"
				case inDays <= 0:
					expiresShort = "Today"
				default:
					expiresShort = strconv.Itoa(inDays) + "d"
				}
			}
			if !retentionOrg.Paid() {
				expiresTitle = freeRetentionReason
			} else if expiresAt != "" {
				expiresTitle = "Expires at " + expiresAt
			}
		}
		runTotalTokens := contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens)
		stats := statsBatch[i]
		if run.Harness == "" && stats.Harness != "" {
			run.Harness = stats.Harness
		}
		if run.Model == "" && stats.Model != "" {
			run.Model = stats.Model
		}
		if run.Hostname == "" && stats.Hostname != "" {
			run.Hostname = stats.Hostname
		}
		durLabel := contract.FormatStepDuration(stats.DurationMS, !run.Finalized)
		run.ErrorCount = stats.ErrorCount
		pvCap := previewCaption(run, label)
		conciseSub := pvCap
		if stats.StepStatus == contract.StepStatusWaitingForUser && stats.StepStatusDetail != "" {
			conciseSub = previewSample("Question: "+stats.StepStatusDetail, 1, 120)
		}
		if conciseSub == "" && stats.Preview.PromptSample != "" && !strings.EqualFold(squashSpace(stats.Preview.PromptSample), squashSpace(label)) {
			conciseSub = previewSample(stats.Preview.PromptSample, 1, 120)
		}
		if conciseSub == "" && strings.TrimSpace(run.Description) != "" {
			conciseSub = previewSample(run.Description, 1, 120)
		}
		if conciseSub == "" && stats.Preview.FallbackSample != "" {
			conciseSub = previewSample(stats.Preview.FallbackSample, 1, 120)
		}
		var (
			commitReady       bool
			commitBranch      string
			commitActions     contract.CommitActionLinks
			commitActionsHTML template.HTML
		)
		if !launchesDisabled && owned && !run.IsBackground && run.Finalized && cloudRunStatusAllowsCommitReady(stats.StepStatus, run.Killed) {
			if cr, cb := run.CommitReadyState(); cr {
				sid := strings.TrimSpace(run.SessionID)
				if sid == "" || strings.HasPrefix(sid, "run:") || latestFgBySess[sid] == run.ID {
					commitBranch = firstNonEmptyLaunch(cb, contract.CleanCommitBranch(run.GitBranch))
					ca := contract.BuildCommitActionLinks(true, sid, run.ID, run.Harness, run.Hostname, cleanLocalWorkspacePath(run.Workspace), commitBranch, true)
					if ca.Ready {
						commitReady = true
						commitActions = ca
						commitActionsHTML = viewer.RenderCommitReadyMenuHTML(ca, commitMenuSize)
					}
				}
			}
		}
		rows[i] = listedStep{
			RunMeta: run, Owned: owned, Label: label,
			Launch:            contract.BuildLaunchResumeLink(run.SessionID, run.ConversationID, run.ID, run.Harness, run.Hostname, owned),
			CommitReady:       commitReady,
			CommitBranch:      commitBranch,
			CommitActions:     commitActions,
			CommitActionsHTML: commitActionsHTML,
			Expires:           expires, ExpiresShort: expiresShort, ExpiresAt: expiresAt, ExpiresTitle: expiresTitle,
			PreviewText:      pvCap,
			ConciseSummary:   conciseSub,
			Preview:          stats.Preview,
			EntryCount:       stats.EntryCount,
			ErrorCount:       stats.ErrorCount,
			ErrorSummary:     stats.ErrorSummary,
			ErrorDetail:      stats.ErrorDetail,
			TotalTokensVal:   runTotalTokens,
			TokenSummary:     contract.FormatTokenSummary(runTotalTokens),
			TokenDetail:      contract.FormatTokenBreakdown(run.InputTokens, run.CacheReadTokens, run.OutputTokens, runTotalTokens),
			DurationMS:       stats.DurationMS,
			DurationLabel:    durLabel,
			LiveStartMS:      stats.LiveStartMS,
			UpdatedAt:        stats.UpdatedAt,
			FinalizedAt:      stats.FinalizedAt,
			StepStatus:       stats.StepStatus,
			StepStatusLabel:  stats.StepStatusLabel,
			StepStatusDetail: stats.StepStatusDetail,
			StepStatusTitle:  stepStatusTitle(stats.StepStatus, stats.StepStatusLabel, stats.StepStatusDetail, durLabel),
		}
	}
	var (
		hits                                  map[string]*searchHitView
		authors, harnesses, models, hostnames []string
		filterErr                             error
		loadWG                                sync.WaitGroup
	)
	loadWG.Add(2)
	go func() {
		defer loadWG.Done()
		s.populateListedStepsPlugins(r.Context(), p, rows, now, nil, true)
	}()
	go func() {
		defer loadWG.Done()
		authors, harnesses, models, hostnames, filterErr = s.accounts.StepFilterOptionsWithHosts(r.Context(), p)
	}()
	if query != "" {
		loadWG.Add(1)
		go func() {
			defer loadWG.Done()
			found, serr := s.accounts.SearchHits(r.Context(), p, runs, query, scope == "prompts")
			if serr != nil {
				log.Printf("steps search hits: %v", serr)
			}
			hmap := make(map[string]*searchHitView, len(found))
			for id, h := range found {
				if v := newSearchHitView(h, query); v != nil {
					hmap[id] = v
				}
			}
			hits = hmap
		}()
	}
	loadWG.Wait()
	if filterErr != nil {
		log.Printf("step filter options: %v", filterErr)
	}
	harnesses = ensureOptionPresent(harnesses, harness)
	models = ensureOptionPresent(models, model)
	hostnames = ensureOptionPresent(hostnames, hostname)
	filter := stepsFilterState{
		View:            view,
		Author:          author,
		Query:           query,
		Scope:           scope,
		Kind:            kind,
		SessionID:       sessionID,
		Harness:         harness,
		Model:           model,
		Hostname:        hostname,
		Visibility:      visibility,
		Discoverability: discoverability,
		Status:          statusFilter,
		Sort:            sortBy,
		Dir:             sortDir,
		Layout:          layout,
		Empty:           includeEmpty,
		HasScreenshots:  hasScreenshots,
		HasErrors:       hasErrors,
	}
	s.sweepGCBackground(p.OrgID)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", stepsPageCSP())
	compressHTML(w)
	if err := stepsPageTmpl.Execute(w, map[string]any{
		"View": view, "Author": author, "Query": query, "Scope": scope, "Kind": kind, "SessionID": sessionID,
		"Harness": harness, "Model": model, "Hostname": hostname, "Visibility": visibility, "Discoverability": discoverability,
		"Status": statusFilter, "Sort": sortBy, "SortDir": sortDir, "Layout": layout,
		"SortDirTitle": sortDirTitle(sortBy, sortDir),
		"HasScreenshots": hasScreenshots, "HasErrors": hasErrors,
		"Runs": rows, "Next": next, "Cursor": cursor, "Offset": offset, "PrevOffset": max(0, offset-50), "NextOffset": nextOffset, "TotalMatched": totalMatched,
		"RangeStart": func() int { if len(rows) == 0 { return 0 }; return offset + 1 }(),
		"RangeEnd":   offset + len(rows),
		"AnyOwned": anyOwned, "Empty": includeEmpty,
		"Hits": hits, "Authors": authors, "Harnesses": harnesses, "Models": models, "Hostnames": hostnames,
		"Filter": filter,
		"Header": s.pageHeader(r, "runs"),
	}); err != nil {
		log.Printf("steps page: %v", err)
	}
}

type stepPreviewCard struct {
	PromptSample      string
	ThoughtSample     string
	HasScreenshot     bool
	ScreenshotSeq     int
	ScreenshotBadge   string
	ScreenshotMeta    string
	ScreenshotURL     string
	ScreenshotFullURL string
	ScreenshotSrcSet  string
	ToolName          string
	ToolResultSample  string
	ToolIsError       bool
	FallbackBadge     string
	FallbackSample    string
	HasAny            bool
}

type listedStep struct {
	tenant.RunMeta
	Owned             bool
	Label             string
	Launch            contract.LaunchResumeLink  `json:"-"`
	CommitReady       bool                       `json:"commit_ready,omitempty"`
	CommitBranch      string                     `json:"commit_branch,omitempty"`
	CommitActions     contract.CommitActionLinks `json:"commit_actions,omitempty"`
	CommitActionsHTML template.HTML              `json:"-"`
	Expires          string
	ExpiresShort     string
	ExpiresAt        string
	ExpiresTitle     string
	PreviewText      string
	ConciseSummary   string
	Preview          stepPreviewCard
	EntryCount       int
	ErrorCount       int
	ErrorSummary     string
	ErrorDetail      string
	TotalTokensVal   int64
	TokenSummary     string
	TokenDetail      string
	DurationMS       int64
	DurationLabel    string
	LiveStartMS      int64
	UpdatedAt        string
	FinalizedAt      string
	StepStatus       string
	StepStatusLabel  string
	StepStatusDetail string
	StepStatusTitle  string
	LastLookSubscribed  bool
	LastLookEnabled     bool
	LastLookSessionID   string
	LastLookStatus      string
	LastLookVerdict     string
	LastLookHref        string
	StrideSubscribed bool
	StrideEnabled    bool
	StrideSessionID  string
	StrideStatus     string
	StrideScore           int
	StrideVerdict         string
	StrideHref            string
	SchemaWatchSubscribed bool
	SchemaWatchEnabled    bool
	SchemaWatchSessionID  string
	SchemaWatchStatus     string
	SchemaWatchScore      int
	SchemaWatchBreaking   int
	SchemaWatchVerdict    string
	SchemaWatchHref       string
	TestForgeSubscribed   bool
	TestForgeEnabled      bool
	TestForgeSessionID    string
	TestForgeStatus       string
	TestForgeScore        int
	TestForgeVerdict      string
	TestForgeHref         string
	DebtRadarSubscribed   bool
	DebtRadarEnabled      bool
	DebtRadarSessionID    string
	DebtRadarStatus       string
	DebtRadarScore        int
	DebtRadarShortcuts    int
	DebtRadarVerdict      string
	DebtRadarHref         string
	PolygraphSubscribed   bool
	PolygraphEnabled      bool
	PolygraphSessionID    string
	PolygraphStatus       string
	PolygraphScore        int
	PolygraphAnomalies    int
	PolygraphVerdict      string
	PolygraphHref         string
}

type runStats struct {
	EntryCount        int
	ErrorCount        int
	ErrorSummary      string
	ErrorDetail       string
	Preview           stepPreviewCard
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

func stepStatusClass(status string) string {
	switch status {
	case contract.StepStatusRunning:
		return "is-running"
	case contract.StepStatusWaitingForUser:
		return "is-waiting"
	case contract.StepStatusQuotaExceeded:
		return "is-quota"
	case contract.StepStatusStoppedByUser:
		return "is-stopped"
	case contract.StepStatusError:
		return "is-error"
	default:
		return "is-completed"
	}
}

func stepStatusIcon(status string) template.HTML {
	switch status {
	case contract.StepStatusRunning:
		return `<i class="run-dot" aria-hidden="true"></i>`
	case contract.StepStatusWaitingForUser:
		return `<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M6.35 6.2a1.75 1.75 0 1 1 2.55 1.55c-.55.3-.9.68-.9 1.25v.2" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/><circle cx="8" cy="11.55" r="0.85" fill="currentColor"/></svg>`
	case contract.StepStatusQuotaExceeded:
		return `<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 2.25L14.25 13H1.75L8 2.25z" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"/><path d="M8 6.25v3.1" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/><circle cx="8" cy="11.35" r="0.8" fill="currentColor"/></svg>`
	case contract.StepStatusStoppedByUser:
		return `<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><rect x="5.75" y="5.75" width="4.5" height="4.5" rx="0.9" fill="currentColor"/></svg>`
	case contract.StepStatusError:
		return `<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M5.75 5.75l4.5 4.5M10.25 5.75l-4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>`
	default:
		return `<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M5.4 8.2l1.75 1.75 3.55-3.65" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>`
	}
}

func stepErrorIcon() template.HTML {
	return `<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M8 4.85v3.6" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/><circle cx="8" cy="11.15" r="0.85" fill="currentColor"/></svg>`
}

func launchResumeIcon() template.HTML {
	return `<svg class="launch-resume-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5 3.6L12.4 8 5 12.4V3.6Z" fill="currentColor"/></svg>`
}

func stepStatusTitle(status, label, detail, durLabel string) string {
	switch status {
	case contract.StepStatusRunning:
		return "Step is running — comments inside will cause the agent to react"
	case contract.StepStatusWaitingForUser:
		if detail != "" && !strings.EqualFold(detail, label) {
			return "Waiting for user: " + detail
		}
		return "Agent asked a question and is waiting for your answer"
	case contract.StepStatusQuotaExceeded:
		if detail != "" && !strings.EqualFold(detail, label) {
			return label + ": " + detail
		}
		return "Stopped because token or API quota was exceeded"
	case contract.StepStatusStoppedByUser:
		if detail != "" && !strings.EqualFold(detail, label) {
			return label + ": " + detail
		}
		return "Stopped by user"
	case contract.StepStatusError:
		if detail != "" && !strings.EqualFold(detail, label) {
			return label + ": " + detail
		}
		return "Step ended with an error"
	default:
		if detail != "" && !strings.EqualFold(detail, label) {
			return label + ": " + detail
		}
		if durLabel != "" {
			return "Completed in " + durLabel
		}
		return "Step completed"
	}
}

func momentCountLabel(c int) string {
	if c == 1 {
		return "1 step"
	}
	return strconv.Itoa(c) + " steps"
}

func (s *Server) runListStats(ctx context.Context, orgID string, run tenant.RunMeta, now time.Time) runStats {
	var finalizedAt, outcome, outcomeDetail string
	var manKilled bool
	var storedFrames []contract.StoredFrame
	if run.Finalized {
		if raw, err := s.store.GetBytes(ctx, contract.ManifestKey(run.ID)); err == nil {
			var man contract.Manifest
			if json.Unmarshal(raw, &man) == nil {
				finalizedAt = man.FinalizedAt
				outcome = man.Outcome
				outcomeDetail = man.OutcomeDetail
				manKilled = man.Killed
				storedFrames = man.Frames
			}
		}
		if len(storedFrames) == 0 && run.FrameCount > 0 {
			if man, err := s.manifest(ctx, run.ID); err == nil {
				if finalizedAt == "" {
					finalizedAt = man.FinalizedAt
				}
				if outcome == "" {
					outcome = man.Outcome
					outcomeDetail = man.OutcomeDetail
				}
				if man.Killed {
					manKilled = true
				}
				storedFrames = man.Frames
			}
		}
	} else if run.FrameCount > 0 {
		if man, err := s.manifest(ctx, run.ID); err == nil {
			storedFrames = man.Frames
		}
	}

	var cmds []tenant.Command
	if run.CommandCount > 0 {
		cmds, _ = s.accounts.ListCommands(ctx, orgID, run.ID)
	}
	traces, _ := s.accounts.ListTraceEvents(ctx, orgID, run.ID)

	var traceForStatus []contract.TraceEvent
	if len(traces) > 0 {
		traceForStatus = make([]contract.TraceEvent, len(traces))
		for i, ev := range traces {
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
	var maxFrameNS, maxCmdNS int64
	for _, f := range storedFrames {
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
	stepStatus, stepStatusLabel, stepStatusDetail := resolveRunStatusAt(run.Finalized, run.Killed || manKilled, outcome, outcomeDetail, traceForStatus, maxFrameNS, maxCmdNS)

	spans := make([]contract.EntrySpan, 0, len(storedFrames)+len(cmds)+len(traces))
	for _, f := range storedFrames {
		if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok {
			spans = append(spans, sp)
		}
	}
	failedCmds := 0
	for _, c := range cmds {
		if c.ExitCode != nil && *c.ExitCode != 0 {
			failedCmds++
		}
		dur := int64(0)
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		if sp, ok := contract.EntrySpanFromTS(c.StartedAt, dur); ok {
			spans = append(spans, sp)
		}
	}
	toolErrs := 0
	otherTraceErrs := 0
	for _, ev := range traces {
		if contract.IsTraceErrorStatus(ev.Status) {
			if ev.Kind == "tool_call" || ev.Kind == "tool_result" {
				toolErrs++
			} else {
				otherTraceErrs++
			}
		}
		if sp, ok := contract.EntrySpanFromTS(ev.Ts, ev.DurationMS); ok {
			spans = append(spans, sp)
		}
	}
	errorCount, _, _, _ := contract.ResolveStepErrorCounts(toolErrs, failedCmds, otherTraceErrs, stepStatus)
	durationMS, liveStartMS := contract.ComputeStepTiming(run.CreatedAt, run.Finalized, finalizedAt, spans, now)
	updatedAt, updatedNano, completedNano := computeStepActivityTimes(run, finalizedAt, spans)
	harness, model := tenant.ResolveTraceHarnessAndModel(traces)
	host := run.Hostname
	if host == "" {
		for _, ev := range traces {
			if ev.Hostname != "" {
				host = ev.Hostname
				break
			}
		}
	}
	if host == "" {
		for _, f := range storedFrames {
			if f.Hostname != "" {
				host = f.Hostname
				break
			}
		}
	}
	if host == "" {
		for _, c := range cmds {
			if c.Hostname != "" {
				host = c.Hostname
				break
			}
		}
	}
	out := runStats{
		ErrorCount:        errorCount,
		ErrorSummary:      contract.FormatErrorCount(errorCount),
		ErrorDetail:       contract.FormatErrorBreakdown(toolErrs, failedCmds, otherTraceErrs, stepStatus),
		DurationMS:        durationMS,
		LiveStartMS:       liveStartMS,
		FinalizedAt:       finalizedAt,
		UpdatedAt:         updatedAt,
		UpdatedUnixNano:   updatedNano,
		CompletedUnixNano: completedNano,
		StepStatus:        stepStatus,
		StepStatusLabel:   stepStatusLabel,
		StepStatusDetail:  stepStatusDetail,
		Harness:           harness,
		Model:             model,
		Hostname:          host,
		Preview:           s.buildStepPreviewCard(ctx, run, storedFrames, cmds, traces),
	}

	frameCount := run.FrameCount
	if len(storedFrames) > frameCount {
		frameCount = len(storedFrames)
	}
	if frameCount == 0 && len(cmds) == 0 && len(traces) == 0 {
		return out
	}
	if len(cmds) == 0 && len(traces) == 0 {
		out.EntryCount = frameCount
		return out
	}
	entries := make([]preview.TimelineEntry, 0, frameCount+len(cmds)+len(traces))
	if len(storedFrames) > 0 {
		for _, f := range storedFrames {
			entries = append(entries, preview.TimelineEntry{Kind: "frame", Branch: f.Branch, Seq: f.Seq, Ts: f.Ts, Trigger: f.Trigger})
		}
	} else {
		for i := 0; i < frameCount; i++ {
			entries = append(entries, preview.TimelineEntry{Kind: "frame", Seq: i + 1})
		}
	}
	for _, c := range cmds {
		dur := int64(0)
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		entries = append(entries, preview.TimelineEntry{
			Kind: "command", Seq: c.Seq, Ts: c.StartedAt,
			Command: c.Command, Cwd: c.Cwd, Shell: c.Shell, ExitCode: c.ExitCode,
			DurationMS: dur, Note: c.Note, Redacted: c.Redacted, Truncated: c.Truncated,
		})
	}
	for _, ev := range traces {
		entries = append(entries, preview.TimelineEntry{
			Kind: ev.Kind, ID: ev.ID, Ts: ev.Ts, TsUnixNano: ev.TsUnix, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
			InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
			CacheReadTokens: ev.CacheReadTokens, TotalTokens: ev.TotalTokens,
			Redacted: ev.Redacted, Truncated: ev.Truncated,
		})
	}
	out.EntryCount = len(preview.FilterTimeline(entries))
	return out
}

func previewSample(raw string, maxLines, maxRunes int) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if s == "" {
		return ""
	}
	rawLines := strings.Split(s, "\n")
	var kept []string
	truncated := false
	for _, ln := range rawLines {
		t := strings.TrimRight(ln, " \t")
		if t == "" && len(kept) == 0 {
			continue
		}
		if len(kept) >= maxLines {
			truncated = true
			break
		}
		kept = append(kept, t)
	}
	joined := strings.TrimSpace(strings.Join(kept, "\n"))
	runes := []rune(joined)
	if len(runes) > maxRunes {
		joined = strings.TrimRight(string(runes[:maxRunes]), " \t\n") + "…"
	} else if truncated && joined != "" {
		joined += "…"
	}
	return joined
}

func (s *Server) buildStepPreviewCard(ctx context.Context, run tenant.RunMeta, storedFrames []contract.StoredFrame, cmds []tenant.Command, traces []tenant.TraceEvent) stepPreviewCard {
	var card stepPreviewCard

	promptRaw := strings.TrimSpace(run.Prompt)
	if promptRaw == "" {
		for _, ev := range traces {
			if ev.Kind == "user_prompt" && strings.TrimSpace(ev.Text) != "" {
				promptRaw = ev.Text
				break
			}
		}
	}
	card.PromptSample = previewSample(promptRaw, 3, 220)

	for _, ev := range traces {
		if ev.Kind == "thought" && strings.TrimSpace(ev.Text) != "" {
			card.ThoughtSample = previewSample(ev.Text, 3, 220)
			break
		}
	}

	if run.ShareID != "" && len(storedFrames) > 0 {
		var chosen *contract.StoredFrame
		var fallback *contract.StoredFrame
		for i := range storedFrames {
			f := &storedFrames[i]
			if !s.frameReadyResolved(ctx, run.ID, f.Branch, f.Seq) {
				continue
			}
			if fallback == nil {
				fallback = f
			}
			if (f.Branch == "" || f.Branch == "main") && (f.Trigger == contract.TriggerClick || strings.TrimSpace(f.URL) != "") {
				chosen = f
				break
			}
		}
		if chosen == nil {
			chosen = fallback
		}
		if chosen != nil {
			card.HasScreenshot = true
			card.ScreenshotSeq = chosen.Seq
			if chosen.Trigger == contract.TriggerArtifact || chosen.Artifact != nil {
				card.ScreenshotBadge = "ARTIFACT #" + strconv.Itoa(chosen.Seq)
			} else {
				card.ScreenshotBadge = "SCREENSHOT #" + strconv.Itoa(chosen.Seq)
			}
			var metaBits []string
			if chosen.Trigger != "" {
				metaBits = append(metaBits, chosen.Trigger)
			}
			if strings.TrimSpace(chosen.App) != "" {
				metaBits = append(metaBits, strings.TrimSpace(chosen.App))
			}
			if strings.TrimSpace(chosen.WindowTitle) != "" {
				metaBits = append(metaBits, strings.TrimSpace(chosen.WindowTitle))
			}
			card.ScreenshotMeta = strings.Join(metaBits, " · ")
			thumbURL := "/s/" + run.ShareID + "/thumb/" + strconv.Itoa(chosen.Seq)
			fullURL := "/s/" + run.ShareID + "/frames/" + strconv.Itoa(chosen.Seq)
			if b := contract.NormalizeBranch(chosen.Branch); b != "" && b != "main" {
				q := "?branch=" + url.QueryEscape(b)
				thumbURL += q
				fullURL += q
			}
			card.ScreenshotURL = thumbURL
			card.ScreenshotFullURL = fullURL
		}
	}

	for _, ev := range traces {
		if ev.Kind != "tool_result" {
			continue
		}
		tName := strings.TrimSpace(ev.ToolName)
		resTxt := strings.TrimSpace(ev.Result)
		if resTxt == "" {
			tx := strings.TrimSpace(ev.Text)
			if tx != tName {
				resTxt = tx
			}
		}
		if tName == "" && resTxt == "" {
			continue
		}
		card.ToolName = tName
		card.ToolResultSample = previewSample(resTxt, 3, 220)
		card.ToolIsError = contract.IsTraceErrorStatus(ev.Status)
		break
	}

	if card.ToolName == "" && card.ToolResultSample == "" {
		for i := len(traces) - 1; i >= 0; i-- {
			ev := traces[i]
			if ev.Kind == "assistant_response" && strings.TrimSpace(ev.Text) != "" {
				card.FallbackBadge = "RESPONSE"
				card.FallbackSample = previewSample(ev.Text, 3, 220)
				break
			}
		}
	}

	if card.PromptSample == "" && card.ThoughtSample == "" && !card.HasScreenshot && card.ToolName == "" && card.ToolResultSample == "" && card.FallbackSample == "" {
		if len(cmds) > 0 && strings.TrimSpace(cmds[0].Command) != "" {
			card.FallbackBadge = "SHELL COMMAND"
			card.FallbackSample = "$ " + previewSample(cmds[0].Command, 2, 180)
		} else {
			for _, ev := range traces {
				if tx := previewSample(ev.Text, 2, 180); tx != "" {
					card.FallbackBadge = strings.ToUpper(strings.ReplaceAll(ev.Kind, "_", " "))
					card.FallbackSample = tx
					break
				}
			}
		}
	}

	card.HasAny = card.PromptSample != "" || card.ThoughtSample != "" || card.HasScreenshot || card.ToolName != "" || card.ToolResultSample != "" || card.FallbackSample != ""
	return card
}

func (s *Server) backfillShares(ctx context.Context, p tenant.Principal, runs []tenant.RunMeta) {
	for i := range runs {
		if contract.ValidShareID(runs[i].ShareID) {
			continue
		}
		share, err := s.ensureShare(ctx, runs[i].ID, runs[i].OwnerEmail, runs[i].Visibility)
		if err != nil {
			log.Printf("share %s: %v", runs[i].ID, err)
			continue
		}
		vis := share.Visibility
		if vis == "" {
			vis = contract.VisPrivate
		}
		if err := s.accounts.BindShare(ctx, p, runs[i].ID, share.ShareID, vis); err != nil {
			log.Printf("bind share %s: %v", runs[i].ID, err)
			continue
		}
		runs[i].ShareID = share.ShareID
	}
}

func forwardStepViewerQuery(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	q := r.URL.Query()
	keep := url.Values{}
	for _, key := range []string{"q", "step", "frame", "index", "view", "screenshots", "interaction", "errors", "has_errors", "with_errors", "event", "event_id", "focus", "path"} {
		if vals, ok := q[key]; ok {
			var nonEmpty []string
			for _, v := range vals {
				if t := strings.TrimSpace(v); t != "" {
					nonEmpty = append(nonEmpty, t)
				}
			}
			if len(nonEmpty) > 0 {
				keep[key] = nonEmpty
			}
		}
	}
	return keep.Encode()
}

func (s *Server) openStep(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		http.NotFound(w, r)
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || p.OrgID == "" {
		nextPath := "/app/runs/" + id
		if r.URL != nil && strings.HasPrefix(r.URL.Path, "/app/steps/") {
			nextPath = "/app/steps/" + id
		}
		if qs := forwardStepViewerQuery(r); qs != "" {
			nextPath += "?" + qs
		}
		if s.beginBrowserLogin(w, r, nextPath) {
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "missing scope")
		return
	}
	readP := p
	if !readP.Session && !readP.Has(tenant.ScopeRead) {
		cp := make(map[string]bool, len(p.Scopes)+1)
		for k, v := range p.Scopes {
			cp[k] = v
		}
		cp[tenant.ScopeRead] = true
		readP.Scopes = cp
	}
	run, err := s.accounts.GetRun(r.Context(), readP, id)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.failPage(w, r, err)
		return
	}
	shareID := run.ShareID
	if !contract.ValidShareID(shareID) {
		defaultVis := run.Visibility
		if !contract.ValidVisibility(defaultVis) {
			defaultVis = s.defaultVisibility(r.Context(), p.OrgID)
		}
		share, serr := s.ensureShare(r.Context(), id, p.Email, defaultVis)
		if serr != nil {
			s.failPage(w, r, serr)
			return
		}
		vis := share.Visibility
		if vis == "" {
			vis = contract.VisPrivate
		}
		if berr := s.accounts.BindShare(r.Context(), p, id, share.ShareID, vis); berr != nil {
			s.failPage(w, r, berr)
			return
		}
		shareID = share.ShareID
	}
	dest := "/s/" + shareID
	if qs := forwardStepViewerQuery(r); qs != "" {
		dest += "?" + qs
	}
	if s.appURL != "" && !s.onAppHost(r) {
		dest = strings.TrimRight(s.appURL, "/") + dest
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func previewCaption(run tenant.RunMeta, label string) string {
	title := strings.TrimSpace(run.WindowTitle)
	app := strings.TrimSpace(run.App)
	var text string
	switch {
	case title != "" && app != "":
		text = title + " · " + app
	case title != "":
		text = title
	default:
		text = app
	}
	if text == "" {
		text = contract.PromptTitle(run.Prompt)
	}
	if text == "" || strings.EqualFold(squashSpace(text), squashSpace(label)) {
		return ""
	}
	return text
}

func squashSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func normalizeStepListKind(rawKind, rawBg string) string {
	switch strings.ToLower(strings.TrimSpace(rawKind)) {
	case "background", "bg":
		return "background"
	case "prompts", "foreground", "fg":
		return "prompts"
	case "all":
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(rawBg)) {
	case "1", "true", "only":
		return "background"
	case "0", "false", "hide":
		return "prompts"
	}
	return ""
}

func backgroundBadgeLabel(run tenant.RunMeta) string {
	if !run.IsBackground {
		return ""
	}
	base := "Background"
	switch strings.ToLower(strings.TrimSpace(run.BackgroundKind)) {
	case "subagent":
		base = "Subagent"
	case "command":
		base = "Background cmd"
	case "schedule":
		base = "Scheduled"
	case "workflow":
		base = "Workflow"
	case "swarm":
		base = "Swarm"
	case "wakeup":
		base = "Background wakeup"
	}
	if ag := strings.TrimSpace(run.AgentName); ag != "" {
		return base + " · " + ag
	}
	if role := strings.TrimSpace(run.AgentRole); role != "" {
		return base + " · " + role
	}
	return base
}

func previewPromptBadge(run tenant.RunMeta) string {
	if !run.IsBackground {
		return "USER PROMPT"
	}
	switch strings.ToLower(strings.TrimSpace(run.BackgroundKind)) {
	case "subagent":
		return "SUBAGENT TASK"
	case "command":
		return "BACKGROUND CMD"
	case "schedule":
		return "SCHEDULED TASK"
	case "workflow":
		return "WORKFLOW TASK"
	case "swarm":
		return "SWARM TASK"
	default:
		return "BACKGROUND TASK"
	}
}

func normalizeStepVisibilityFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case contract.VisPrivate, contract.VisSquad, contract.VisTeam, contract.VisOrg, contract.VisPublic:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func normalizeStepDiscoverabilityFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case tenant.DiscHidden, tenant.DiscSquad, tenant.DiscTeam, tenant.DiscOrg:
		return strings.ToLower(strings.TrimSpace(raw))
	case "unlisted":
		return tenant.DiscHidden
	default:
		return ""
	}
}

func normalizeStepStatusFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case contract.StepStatusRunning, "live":
		return contract.StepStatusRunning
	case contract.StepStatusWaitingForUser, "waiting", "question", "ask_user", "needs_input", "awaiting_input":
		return contract.StepStatusWaitingForUser
	case contract.StepStatusCompleted, "done", "ok":
		return contract.StepStatusCompleted
	case contract.StepStatusError, "failed", "err":
		return contract.StepStatusError
	case contract.StepStatusQuotaExceeded, "quota":
		return contract.StepStatusQuotaExceeded
	case contract.StepStatusStoppedByUser, "stopped", "canceled", "cancelled":
		return contract.StepStatusStoppedByUser
	default:
		return ""
	}
}

func defaultSortDirForKey(sortBy string) string {
	if sortBy == "expiry" {
		return "asc"
	}
	return "desc"
}

func normalizeStepSort(rawSort, rawDir string) (sortBy, sortDir string) {
	switch strings.ToLower(strings.TrimSpace(rawSort)) {
	case "updated", "updated_at", "activity":
		sortBy = "updated"
	case "completed", "completed_at", "finalized", "finalized_at":
		sortBy = "completed"
	case "duration", "runtime":
		sortBy = "duration"
	case "tokens", "token_count":
		sortBy = "tokens"
	case "steps", "step_count", "moments", "moment_count", "entries":
		sortBy = "steps"
	case "expiry", "expires", "expires_at", "retention":
		sortBy = "expiry"
	case "errors", "error_count":
		sortBy = "errors"
	case "screenshots", "screenshot_count", "frames":
		sortBy = "screenshots"
	default:
		sortBy = "created"
	}
	switch strings.ToLower(strings.TrimSpace(rawDir)) {
	case "asc", "ascending":
		sortDir = "asc"
	case "desc", "descending":
		sortDir = "desc"
	default:
		sortDir = defaultSortDirForKey(sortBy)
	}
	return sortBy, sortDir
}

func normalizeStepLayout(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "list", "table", "compact", "concise":
		return "list"
	default:
		return ""
	}
}

func sortDirTitle(sortBy, sortDir string) string {
	asc := sortDir == "asc"
	switch sortBy {
	case "duration":
		if asc {
			return "Shortest duration first — click for longest first"
		}
		return "Longest duration first — click for shortest first"
	case "tokens":
		if asc {
			return "Fewest tokens first — click for most tokens first"
		}
		return "Most tokens first — click for fewest tokens first"
	case "steps", "moments":
		if asc {
			return "Fewest steps first — click for most steps first"
		}
		return "Most steps first — click for fewest steps first"
	case "expiry":
		if asc {
			return "Expiring soonest first — click for expiring latest first"
		}
		return "Expiring latest first — click for expiring soonest first"
	case "errors":
		if asc {
			return "Fewest errors first — click for most errors first"
		}
		return "Most errors first — click for fewest errors first"
	case "screenshots":
		if asc {
			return "Fewest screenshots first — click for most screenshots first"
		}
		return "Most screenshots first — click for fewest screenshots first"
	default:
		if asc {
			return "Oldest first — click for newest first"
		}
		return "Newest first — click for oldest first"
	}
}

func statusFilterDisplay(st string) string {
	switch st {
	case contract.StepStatusRunning:
		return "Running"
	case contract.StepStatusWaitingForUser:
		return "Waiting for user"
	case contract.StepStatusCompleted:
		return "Completed"
	case contract.StepStatusError:
		return "Error"
	case contract.StepStatusQuotaExceeded:
		return "Quota exceeded"
	case contract.StepStatusStoppedByUser:
		return "Stopped by user"
	default:
		return st
	}
}

func visibilityExplainTitle(vis string, active bool) string {
	var desc string
	switch vis {
	case contract.VisPrivate:
		desc = "Link access: private (only you can open /s/…)"
	case contract.VisSquad:
		desc = "Link access: squad (members of your squads can open)"
	case contract.VisTeam:
		desc = "Link access: team (members of your teams can open)"
	case contract.VisOrg:
		desc = "Link access: org (everyone in your organization can open)"
	case contract.VisPublic:
		desc = "Link access: public (anyone with the link can open)"
	default:
		desc = "Link access: " + vis
	}
	if active {
		return desc + " — click to clear filter"
	}
	return desc + " — click to filter"
}

func discoverabilityExplainTitle(disc string, active bool) string {
	var desc string
	switch disc {
	case tenant.DiscHidden:
		desc = "Feed listing: unlisted (only visible in Mine or via direct link)"
	case tenant.DiscSquad:
		desc = "Feed listing: listed in Squad feed & search"
	case tenant.DiscTeam:
		desc = "Feed listing: listed in Team feed & search"
	case tenant.DiscOrg:
		desc = "Feed listing: listed in Org feed & search"
	default:
		desc = "Feed listing: " + disc
	}
	if active {
		return desc + " — click to clear filter"
	}
	return desc + " — click to filter"
}

func parseStepBoolParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func ensureOptionPresent(options []string, active string) []string {
	active = strings.TrimSpace(active)
	if active == "" {
		return options
	}
	for _, opt := range options {
		if strings.EqualFold(opt, active) {
			return options
		}
	}
	out := make([]string, 0, len(options)+1)
	out = append(out, active)
	out = append(out, options...)
	return out
}

type stepsFilterState struct {
	View            string
	Author          string
	Query           string
	Scope           string
	Kind            string
	SessionID       string
	Harness         string
	Model           string
	Hostname        string
	Visibility      string
	Discoverability string
	Status          string
	Sort            string
	Dir             string
	Layout          string
	Cursor          string
	Offset          int
	Empty           bool
	HasScreenshots  bool
	HasErrors       bool
}

func (f stepsFilterState) Href() string {
	v := url.Values{}
	v.Set("view", f.View)
	if f.Author != "" {
		v.Set("author", f.Author)
	}
	if f.Query != "" {
		v.Set("q", f.Query)
		if f.Scope != "" {
			v.Set("in", f.Scope)
		}
	}
	if f.Kind != "" {
		v.Set("kind", f.Kind)
	}
	if f.SessionID != "" {
		v.Set("session_id", f.SessionID)
	}
	if f.Harness != "" {
		v.Set("harness", f.Harness)
	}
	if f.Model != "" {
		v.Set("model", f.Model)
	}
	if f.Hostname != "" {
		v.Set("hostname", f.Hostname)
	}
	if f.Visibility != "" {
		v.Set("visibility", f.Visibility)
	}
	if f.Discoverability != "" {
		v.Set("discoverability", f.Discoverability)
	}
	if f.Status != "" {
		v.Set("status", f.Status)
	}
	sortKey := f.Sort
	if sortKey == "" {
		sortKey = "created"
	}
	dirKey := f.Dir
	if dirKey == "" {
		dirKey = defaultSortDirForKey(sortKey)
	}
	if sortKey != "created" {
		v.Set("sort", sortKey)
	}
	if dirKey != defaultSortDirForKey(sortKey) || sortKey != "created" {
		if !(sortKey == "created" && dirKey == "desc") {
			v.Set("dir", dirKey)
		}
	}
	if f.Layout == "list" {
		v.Set("layout", "list")
	}
	if f.HasScreenshots {
		v.Set("has_screenshots", "1")
	}
	if f.HasErrors {
		v.Set("has_errors", "1")
	}
	if f.Cursor != "" {
		v.Set("cursor", f.Cursor)
	}
	if f.Offset > 0 {
		v.Set("offset", strconv.Itoa(f.Offset))
	}
	if f.Empty {
		v.Set("empty", "1")
	}
	return "/app/runs?" + v.Encode()
}

func (f stepsFilterState) resetPaging() stepsFilterState {
	f.Cursor = ""
	f.Offset = 0
	return f
}

func (f stepsFilterState) WithView(view string) string {
	f = f.resetPaging()
	f.View = view
	if view == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f stepsFilterState) WithKind(kind string) string {
	f = f.resetPaging()
	f.Kind = kind
	return f.Href()
}

func (f stepsFilterState) WithLayout(layout string) string {
	f.Layout = normalizeStepLayout(layout)
	return f.Href()
}

func (f stepsFilterState) ToggleScreenshots() string {
	f = f.resetPaging()
	f.HasScreenshots = !f.HasScreenshots
	return f.Href()
}

func (f stepsFilterState) ToggleErrors() string {
	f = f.resetPaging()
	f.HasErrors = !f.HasErrors
	return f.Href()
}

func (f stepsFilterState) WithHarness(harness string) string {
	f = f.resetPaging()
	if strings.EqualFold(f.Harness, harness) {
		f.Harness = ""
	} else {
		f.Harness = harness
	}
	return f.Href()
}

func (f stepsFilterState) WithModel(model string) string {
	f = f.resetPaging()
	if strings.EqualFold(f.Model, model) {
		f.Model = ""
	} else {
		f.Model = model
	}
	return f.Href()
}

func (f stepsFilterState) WithHostname(hostname string) string {
	f = f.resetPaging()
	if strings.EqualFold(f.Hostname, hostname) {
		f.Hostname = ""
	} else {
		f.Hostname = hostname
	}
	return f.Href()
}

func (f stepsFilterState) WithVisibility(vis string) string {
	f = f.resetPaging()
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f stepsFilterState) WithDiscoverability(disc string) string {
	f = f.resetPaging()
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f stepsFilterState) WithStatus(st string) string {
	f = f.resetPaging()
	if strings.EqualFold(f.Status, st) {
		f.Status = ""
	} else {
		f.Status = st
	}
	return f.Href()
}

func (f stepsFilterState) WithoutAuthor() string {
	f = f.resetPaging()
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f stepsFilterState) WithoutQuery() string {
	f = f.resetPaging()
	f.Query = ""
	f.Scope = ""
	return f.Href()
}

func (f stepsFilterState) WithoutSession() string {
	f = f.resetPaging()
	f.SessionID = ""
	return f.Href()
}

func (f stepsFilterState) ToggleSortDir() string {
	f = f.resetPaging()
	if f.Sort == "" {
		f.Sort = "created"
	}
	cur := f.Dir
	if cur == "" {
		cur = defaultSortDirForKey(f.Sort)
	}
	if cur == "asc" {
		f.Dir = "desc"
	} else {
		f.Dir = "asc"
	}
	return f.Href()
}

func (f stepsFilterState) WithColumnSort(col string) string {
	f = f.resetPaging()
	curSort := f.Sort
	if curSort == "" {
		curSort = "created"
	}
	curDir := f.Dir
	if curDir == "" {
		curDir = defaultSortDirForKey(curSort)
	}
	if curSort == col {
		if curDir == "asc" {
			f.Dir = "desc"
		} else {
			f.Dir = "asc"
		}
	} else {
		f.Sort = col
		f.Dir = defaultSortDirForKey(col)
	}
	return f.Href()
}

func (f stepsFilterState) WithCursor(cursor string) string {
	f.Cursor = cursor
	f.Offset = 0
	return f.Href()
}

func (f stepsFilterState) WithOffset(offset int) string {
	f.Cursor = ""
	f.Offset = offset
	return f.Href()
}

func (f stepsFilterState) HasActiveFilters() bool {
	return f.Author != "" || f.Query != "" || f.SessionID != "" || f.Harness != "" || f.Model != "" || f.Hostname != "" ||
		f.Visibility != "" || f.Discoverability != "" || f.Status != "" || f.HasScreenshots || f.HasErrors
}

func (f stepsFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" {
		nextView = "mine"
	}
	return (stepsFilterState{
		View:   nextView,
		Kind:   f.Kind,
		Sort:   f.Sort,
		Dir:    f.Dir,
		Layout: f.Layout,
		Empty:  f.Empty,
	}).Href()
}

func stepsNext(view, author, query, scope, kind, cursor string, includeEmpty bool) string {
	return stepsListHref(view, author, query, scope, kind, cursor, includeEmpty)
}

func stepsListHref(view, author, query, scope, kind, cursor string, includeEmpty bool) string {
	return (stepsFilterState{
		View:   view,
		Author: author,
		Query:  query,
		Scope:  scope,
		Kind:   kind,
		Cursor: cursor,
		Empty:  includeEmpty,
	}).Href()
}

var stepsPageTmpl = template.Must(template.New("steps").Funcs(template.FuncMap{
	"nextHref": stepsNext,
	"listHref": func(view, author, query, scope, kind string, includeEmpty bool) string {
		return stepsListHref(view, author, query, scope, kind, "", includeEmpty)
	},
	"eqFold":               strings.EqualFold,
	"backgroundBadge":      backgroundBadgeLabel,
	"previewPromptBadge":   previewPromptBadge,
	"statusFilterDisplay":  statusFilterDisplay,
	"visibilityTitle":      visibilityExplainTitle,
	"discoverabilityTitle": discoverabilityExplainTitle,
	// stepHref opens a step. A search carries over so the viewer opens with
	// the same words highlighted.
	"stepHref": func(base, query string) string {
		if query == "" {
			return base
		}
		return base + "?" + url.Values{"q": {query}}.Encode()
	},
	"snippet": func(s string) string {
		r := []rune(s)
		if len(r) > 160 {
			return string(r[:160]) + "…"
		}
		return s
	},
	"snippetShort": func(s string) string {
		r := []rune(strings.TrimSpace(s))
		if len(r) > 36 {
			return string(r[:36]) + "…"
		}
		return string(r)
	},
	"repoLabel":        formatRepoBranch,
	"momentCountLabel": momentCountLabel,
	"stepStatusClass":  stepStatusClass,
	"stepStatusIcon":   stepStatusIcon,
	"stepErrorIcon":    stepErrorIcon,
	"launchResumeIcon": launchResumeIcon,
	"sortIndicator": func(curSort, curDir, col string) string {
		if curSort == "" {
			curSort = "created"
		}
		if curSort != col {
			return "↕"
		}
		if curDir == "asc" {
			return "↑"
		}
		return "↓"
	},
	"activeTimeCol": func(curSort string) string {
		switch curSort {
		case "updated":
			return "updated"
		case "completed":
			return "completed"
		default:
			return "created"
		}
	},
	"activeTimeHeading": func(curSort string) string {
		switch curSort {
		case "updated":
			return "Updated"
		case "completed":
			return "Completed"
		default:
			return "Created"
		}
	},
	"when": func(s string) string {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			parsed, err := time.Parse(layout, s)
			if err == nil {
				return parsed.UTC().Format("2 Jan 2006, 15:04")
			}
		}
		return s
	},
}).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Runs</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
<section class="card steps-toolbar">
<div class="steps-toolbar-top">
<div class="steps-heading-group">
<div class="steps-heading"><h1>Runs</h1>{{if .TotalMatched}}<span class="count-pill" title="Matching runs">{{.TotalMatched}}</span>{{else if .Runs}}<span class="count-pill">{{len .Runs}}</span>{{end}}<div class="layout-seg" role="group" aria-label="View layout"><a class="layout-seg-btn{{if ne .Layout "list"}} is-on{{end}}" href="{{.Filter.WithLayout "cards"}}" title="Rich visual preview cards"><svg viewBox="0 0 16 16" aria-hidden="true"><rect x="2" y="2" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/><rect x="9" y="2" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/><rect x="2" y="9" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/><rect x="9" y="9" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/></svg><span>Cards</span></a><a class="layout-seg-btn{{if eq .Layout "list"}} is-on{{end}}" href="{{.Filter.WithLayout "list"}}" title="Concise high-density table view"><svg viewBox="0 0 16 16" aria-hidden="true"><path d="M2.5 4h11M2.5 8h11M2.5 12h11" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg><span>List</span></a></div></div>
<div class="steps-scope-row"><span class="steps-scope-desc">{{if eq .View "squad"}}Shared runs listed in your squads{{else if eq .View "team"}}Shared runs listed in your teams{{else if eq .View "org"}}Shared runs listed across your organization{{else if eq .View "shared"}}Shared runs recorded by {{.Author}}{{else}}Your recorded runs, including private &amp; unlisted runs{{end}}</span><details class="steps-guide"><summary>Filter &amp; sharing guide</summary><div class="steps-guide-grid"><div class="guide-item"><strong>Feed (Mine / Squad / Team / Org)</strong><span>Chooses which feed you browse. <code>Mine</code> shows everything you recorded; shared feeds show runs listed for that group.</span></div><div class="guide-item"><strong>Link access (Visibility)</strong><span>Controls who can open the <code>/s/…</code> URL if given the link: <code>private</code> (you), <code>squad</code>, <code>team</code>, <code>org</code>, or <code>public</code> (anyone).</span></div><div class="guide-item"><strong>Listed in (Discoverability)</strong><span>Controls whether a shared run appears in Squad/Team/Org feeds &amp; search, or stays <code>hidden</code> (unlisted, direct-link only).</span></div><div class="guide-item"><strong>Status, Errors &amp; Screenshots</strong><span>Filter live <code>Running</code> vs terminal outcomes, toggle <code>With errors</code> for runs with tool/command/runtime errors, or toggle <code>With screenshots</code> for captured frames.</span></div></div></details>` + searchSyntaxGuideHTML + `</div>
</div>
<nav class="steps-views" aria-label="Run filter"><div class="seg" role="group" aria-label="Feed scope"><a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}" title="All runs you recorded (including private and unlisted)">Mine</a><a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}" title="Runs shared and listed in your squads">Squad</a><a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}" title="Runs shared and listed in your teams">Team</a><a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}" title="Runs shared and listed across your organization">Org</a></div><div class="type-seg" role="group" aria-label="Run type"><a class="type-seg-btn{{if eq .Kind ""}} is-on{{end}}" href="{{.Filter.WithKind ""}}" title="Show both foreground prompts and background tasks">All</a><a class="type-seg-btn{{if eq .Kind "prompts"}} is-on{{end}}" href="{{.Filter.WithKind "prompts"}}" title="Only foreground user-prompted runs">Prompts</a><a class="type-seg-btn{{if eq .Kind "background"}} is-on{{end}}" href="{{.Filter.WithKind "background"}}" title="Only subagents, background commands, schedules, and workflows">Background</a></div><div class="sort-pill" role="group" aria-label="Sort order"><span class="facet-kicker">Sort</span><select name="sort" form="steps-filter-form" data-autosubmit="1" aria-label="Sort runs"><option value="created"{{if eq .Sort "created"}} selected{{end}}>Created time</option><option value="updated"{{if eq .Sort "updated"}} selected{{end}}>Updated time</option><option value="completed"{{if eq .Sort "completed"}} selected{{end}}>Completed time</option><option value="duration"{{if eq .Sort "duration"}} selected{{end}}>Duration</option><option value="tokens"{{if eq .Sort "tokens"}} selected{{end}}>Token count</option><option value="steps"{{if or (eq .Sort "steps") (eq .Sort "moments")}} selected{{end}}>Steps</option><option value="expiry"{{if eq .Sort "expiry"}} selected{{end}}>Expiry time</option><option value="errors"{{if eq .Sort "errors"}} selected{{end}}>Errors</option><option value="screenshots"{{if eq .Sort "screenshots"}} selected{{end}}>Screenshots</option></select><a class="sort-dir-toggle" href="{{.Filter.ToggleSortDir}}" title="{{.SortDirTitle}}" aria-label="{{.SortDirTitle}}">{{if eq .SortDir "asc"}}↑ Asc{{else}}↓ Desc{{end}}</a></div></nav>
</div>
<form id="steps-filter-form" class="steps-search" method="GET" action="/app/runs" role="search">
{{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
{{if .Kind}}<input type="hidden" name="kind" value="{{.Kind}}">{{end}}
{{if .SessionID}}<input type="hidden" name="session_id" value="{{.SessionID}}">{{end}}
{{if eq .Layout "list"}}<input type="hidden" name="layout" value="list">{{end}}
{{if ne .SortDir (or (and (eq .Sort "expiry") "asc") "desc")}}<input type="hidden" name="dir" value="{{.SortDir}}">{{else if ne .Sort "created"}}<input type="hidden" name="dir" value="{{.SortDir}}">{{end}}
{{if .HasScreenshots}}<input type="hidden" name="has_screenshots" value="1">{{end}}
{{if .HasErrors}}<input type="hidden" name="has_errors" value="1">{{end}}
{{if .Empty}}<input type="hidden" name="empty" value="1">{{end}}
<div class="steps-search-row">
<div class="search-combo">
<svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
<input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="{{if eq .View "squad"}}Search squad runs… (&quot;exact&quot;, OR, -exclude, tool:…, cmd:…){{else if eq .View "team"}}Search team runs… (&quot;exact&quot;, OR, -exclude, tool:…, cmd:…){{else if eq .View "org"}}Search org runs… (&quot;exact&quot;, OR, -exclude, tool:…, cmd:…){{else}}Search prompts, responses, tools, commands… (&quot;exact&quot;, OR, -exclude, tool:…){{end}}" autocomplete="off" aria-label="Search runs">
<select class="input-scope" name="in" aria-label="Search in" title="Choose whether text search matches all run events or prompts only"><option value=""{{if not .Scope}} selected{{end}}>in: Everything</option><option value="prompts"{{if eq .Scope "prompts"}} selected{{end}}>in: Prompts only</option></select>
<button type="submit" class="btn-search-go">Search</button>
</div>
<div class="steps-quick-toggles">
<a id="steps-with-errors" class="ghost btn btn-sm filter-toggle filter-toggle-errors{{if .HasErrors}} is-on{{end}}" href="{{.Filter.ToggleErrors}}" aria-pressed="{{if .HasErrors}}true{{else}}false{{end}}" title="Filter runs to those with at least one tool error, failed command, or error outcome">{{stepErrorIcon}}<span>With errors</span></a>
<a id="steps-with-screenshots" class="ghost btn btn-sm filter-toggle{{if .HasScreenshots}} is-on{{end}}" href="{{.Filter.ToggleScreenshots}}" aria-pressed="{{if .HasScreenshots}}true{{else}}false{{end}}" title="Filter runs to those with at least one captured screenshot">With screenshots</a>
{{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
</div>
</div>
<div class="steps-facets-row">
<label class="facet-pill{{if .Status}} is-active{{end}}" title="Execution status — live running runs vs terminal outcomes"><span class="facet-kicker">Status</span><select class="input-status" name="status" data-autosubmit="1" aria-label="Status"><option value=""{{if not .Status}} selected{{end}}>Any status</option><option value="running"{{if eq .Status "running"}} selected{{end}}>Running (live)</option><option value="waiting_for_user"{{if eq .Status "waiting_for_user"}} selected{{end}}>Waiting for user</option><option value="completed"{{if eq .Status "completed"}} selected{{end}}>Completed</option><option value="error"{{if eq .Status "error"}} selected{{end}}>Error / failed</option><option value="quota_exceeded"{{if eq .Status "quota_exceeded"}} selected{{end}}>Quota exceeded</option><option value="stopped_by_user"{{if eq .Status "stopped_by_user"}} selected{{end}}>Stopped by user</option></select></label>
<label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility) — who is allowed to open the /s/… link"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
<label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability — where this run is listed in shared feeds &amp; search"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
<label class="facet-pill{{if .Harness}} is-active{{end}}" title="Agent harness that recorded trace events"><span class="facet-kicker">Harness</span><select class="input-harness" name="harness" data-autosubmit="1" aria-label="Harness"><option value=""{{if not .Harness}} selected{{end}}>All harnesses</option>{{range .Harnesses}}<option value="{{.}}"{{if eqFold $.Harness .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Model}} is-active{{end}}" title="LLM model used during the run"><span class="facet-kicker">Model</span><select class="input-model" name="model" data-autosubmit="1" aria-label="Model"><option value=""{{if not .Model}} selected{{end}}>All models</option>{{range .Models}}<option value="{{.}}"{{if eqFold $.Model .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Hostname}} is-active{{end}}" title="Machine hostname where the run ran"><span class="facet-kicker">Host</span><select class="input-hostname" name="hostname" data-autosubmit="1" aria-label="Hostname"><option value=""{{if not .Hostname}} selected{{end}}>All hosts</option>{{range .Hostnames}}<option value="{{.}}"{{if eqFold $.Hostname .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by run owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="step-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
<datalist id="step-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
</div>
</form>
{{if or .Query .Filter.HasActiveFilters}}<div class="active-filter-strip"><p class="search-summary muted">{{if .Runs}}{{if .TotalMatched}}{{.TotalMatched}}{{else}}{{len .Runs}}{{if .Next}}+{{end}}{{end}} {{if eq (len .Runs) 1}}run{{else}}runs{{end}}{{else}}No runs{{end}}{{if .Query}} {{if eq .Scope "prompts"}}with a prompt matching{{else}}matching{{end}} <b>{{.Query}}</b>{{else if and .HasErrors .HasScreenshots}} with errors and screenshots{{else if .HasErrors}} with errors{{else if .HasScreenshots}} including screenshots{{end}} in {{if eq .View "squad"}}{{if .Author}}{{.Author}}'s squad runs{{else}}squad runs{{end}}{{else if eq .View "team"}}{{if .Author}}{{.Author}}'s team runs{{else}}team runs{{end}}{{else if eq .View "org"}}{{if .Author}}{{.Author}}'s org runs{{else}}org runs{{end}}{{else if eq .View "shared"}}{{if .Author}}{{.Author}}'s shared runs{{else}}shared runs{{end}}{{else}}your runs{{end}}</p><div class="active-filter-pills">{{if .SessionID}}<a class="active-pill" href="{{.Filter.WithoutSession}}" title="Remove session filter"><span>Session: {{.SessionID}}</span><i aria-hidden="true">×</i></a><a class="active-pill" href="/app/sessions/{{.SessionID}}"><span>Open session →</span></a>{{end}}{{if .Query}}<a class="active-pill" href="{{.Filter.WithoutQuery}}" title="Remove search query"><span>Query: {{.Query}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Status}}<a class="active-pill" href="{{.Filter.WithStatus .Status}}" title="Remove status filter"><span>Status: {{statusFilterDisplay .Status}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Visibility}}<a class="active-pill" href="{{.Filter.WithVisibility .Visibility}}" title="Remove visibility filter"><span>Access: {{.Visibility}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Discoverability}}<a class="active-pill" href="{{.Filter.WithDiscoverability .Discoverability}}" title="Remove discoverability filter"><span>Listed: {{.Discoverability}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Harness}}<a class="active-pill" href="{{.Filter.WithHarness .Harness}}" title="Remove harness filter"><span>Harness: {{.Harness}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Model}}<a class="active-pill" href="{{.Filter.WithModel .Model}}" title="Remove model filter"><span>Model: {{.Model}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Hostname}}<a class="active-pill" href="{{.Filter.WithHostname .Hostname}}" title="Remove hostname filter"><span>Host: {{.Hostname}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Author}}<a class="active-pill" href="{{.Filter.WithoutAuthor}}" title="Remove author filter"><span>Author: {{.Author}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .HasErrors}}<a class="active-pill active-pill-errors" href="{{.Filter.ToggleErrors}}" title="Show runs with or without errors"><span>With errors</span><i aria-hidden="true">×</i></a>{{end}}{{if .HasScreenshots}}<a class="active-pill" href="{{.Filter.ToggleScreenshots}}" title="Show runs with or without screenshots"><span>With screenshots</span><i aria-hidden="true">×</i></a>{{end}}</div></div>{{end}}
</section>
{{if not .Runs}}<section class="card empty"><svg viewBox="0 0 32 32" aria-hidden="true"><rect x="4" y="6" width="24" height="16" rx="3" fill="none" stroke="currentColor" stroke-width="2"/><circle cx="11" cy="14" r="2" fill="currentColor"/></svg>{{if .Filter.HasActiveFilters}}<h2>No matching runs</h2><p class="muted">Try relaxing one of the active filters{{if .Query}}, using fewer search words,{{end}} or <a href="{{.Filter.Clear}}">clearing all filters</a>.</p>{{else if eq .Kind "background"}}<h2>No background tasks yet</h2><p class="muted">Subagents, background commands, and scheduled tasks appear here when recorded.</p>{{else}}<h2>No runs yet</h2><p class="muted">When an agent records a run, it shows up here.</p>{{end}}</section>{{end}}
{{if .AnyOwned}}<form id="bulk-delete" method="POST" action="/app/runs/delete" class="bulk-bar" data-selected="false"><input type="hidden" name="return_to" value="{{.Filter.Href}}"><div class="bulk-bar-left"><button id="bulk-toggle-all" class="ghost btn-xs bulk-select-btn" type="button">Select all</button><span class="bulk-hint" data-bulk-status>Select owned runs to delete in bulk</span></div><button class="bad bulk-btn" type="submit" disabled><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete selected</span></button></form>{{end}}
{{$q := .Query}}{{$hits := .Hits}}{{$returnTo := .Filter.Href}}
{{if and .Runs (eq .Layout "list")}}
<section class="card steps-list-wrap">
<div class="steps-table-scroll">
<table class="steps-table" data-steps-list>
<thead>
<tr>
{{if .AnyOwned}}<th class="col-select"><input id="list-select-all" type="checkbox" aria-label="Select all owned runs"></th>{{end}}
<th class="col-step">Run</th>
<th class="col-status">Status</th>
<th class="col-dur"><a class="th-sort{{if eq .Sort "duration"}} is-sorted{{end}}" href="{{.Filter.WithColumnSort "duration"}}">Duration <span aria-hidden="true">{{sortIndicator .Sort .SortDir "duration"}}</span></a></th>
<th class="col-hm">Harness &amp; Model</th>
<th class="col-moments"><a class="th-sort{{if or (eq .Sort "steps") (eq .Sort "moments")}} is-sorted{{end}}" href="{{.Filter.WithColumnSort "steps"}}">Steps <span aria-hidden="true">{{sortIndicator .Sort .SortDir "steps"}}</span></a></th>
<th class="col-tokens"><a class="th-sort{{if eq .Sort "tokens"}} is-sorted{{end}}" href="{{.Filter.WithColumnSort "tokens"}}">Tokens <span aria-hidden="true">{{sortIndicator .Sort .SortDir "tokens"}}</span></a></th>
<th class="col-access"><a class="th-sort{{if eq .Sort "expiry"}} is-sorted{{end}}" href="{{.Filter.WithColumnSort "expiry"}}">Sharing &amp; Expiry <span aria-hidden="true">{{sortIndicator .Sort .SortDir "expiry"}}</span></a></th>
<th class="col-time"><a class="th-sort{{if or (eq .Sort "created") (eq .Sort "updated") (eq .Sort "completed")}} is-sorted{{end}}" href="{{.Filter.WithColumnSort (activeTimeCol .Sort)}}">{{activeTimeHeading .Sort}} <span aria-hidden="true">{{sortIndicator .Sort .SortDir (activeTimeCol .Sort)}}</span></a></th>
<th class="col-actions">Actions</th>
</tr>
</thead>
<tbody>
{{range .Runs}}
{{$cleanHref := print "/app/runs/" .ID}}{{if .ShareID}}{{$cleanHref = print "/s/" .ShareID}}{{end}}
{{$href := stepHref $cleanHref $q}}
<tr class="step-row{{if not .Finalized}} is-running{{end}}{{if eq .StepStatus "waiting_for_user"}} is-waiting{{end}}{{if .IsBackground}} is-background{{end}}" data-run-id="{{.ID}}" data-step-status="{{.StepStatus}}" data-error-count="{{.ErrorCount}}"{{if .Harness}} data-harness="{{.Harness}}"{{end}}{{if .Model}} data-model="{{.Model}}"{{end}}{{if .Hostname}} data-hostname="{{.Hostname}}"{{end}}{{if or (gt .ScreenshotCount 0) .Preview.HasScreenshot}} data-has-screenshots="true"{{end}}>
{{if $.AnyOwned}}<td class="col-select">{{if .Owned}}<label class="step-select-label" title="Select {{.Label}}"><input type="checkbox" name="id" value="{{.ID}}" form="bulk-delete" aria-label="Select {{.Label}}"><span class="step-select-indicator" aria-hidden="true"><svg viewBox="0 0 12 12"><path d="M2.3 6.2l2.4 2.4 5-5.1" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg></span></label>{{end}}</td>{{end}}
<td class="col-step">
<div class="list-step-main">
<div class="list-step-title-row"><a class="list-step-title" href="{{$href}}">{{.Label}}</a>{{if .IsBackground}}<span class="chip chip-bg chip-compact">{{backgroundBadge .RunMeta}}</span>{{end}}{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent chip-compact">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}{{if .SessionID}}<a class="chip chip-session chip-compact" href="/app/sessions/{{.SessionID}}" title="Open session{{if .SessionTitle}}: {{.SessionTitle}}{{end}}">{{if .SessionTitle}}{{snippetShort .SessionTitle}}{{else}}Session{{end}}</a>{{end}}{{if or .GitRepo .GitBranch}}<span class="chip chip-repo chip-compact">{{repoLabel .GitRepo .GitBranch}}</span>{{end}}{{if gt .ScreenshotCount 0}}<span class="list-shot-badge" title="{{.ScreenshotCount}} captured {{if eq .ScreenshotCount 1}}screenshot{{else}}screenshots{{end}}"><svg viewBox="0 0 16 16" aria-hidden="true"><rect x="1.75" y="3.25" width="12.5" height="9.5" rx="1.75" fill="none" stroke="currentColor" stroke-width="1.35"/><circle cx="8" cy="8" r="2.2" fill="none" stroke="currentColor" stroke-width="1.35"/></svg>{{.ScreenshotCount}}</span>{{end}}</div>
{{with index $hits .ID}}<p class="list-step-sub"><span class="hit-kind">{{.Label}}:</span> {{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</p>{{else}}{{if .ConciseSummary}}<p class="list-step-sub muted">{{.ConciseSummary}}</p>{{end}}{{end}}
</div>
</td>
<td class="col-status"><a class="chip chip-duration chip-compact {{if .Killed}}is-killed{{else}}{{stepStatusClass .StepStatus}}{{end}}{{if eq $.Status .StepStatus}} is-active{{end}}" href="{{$.Filter.WithStatus .StepStatus}}" data-step-status="{{.StepStatus}}" title="{{.StepStatusTitle}} — click to filter">{{stepStatusIcon .StepStatus}}<span data-step-status-label>{{.StepStatusLabel}}</span></a>{{if gt .ErrorCount 0}}<a href="{{$.Filter.ToggleErrors}}" class="chip chip-errors chip-compact has-errors{{if $.HasErrors}} is-active{{end}}" title="{{.ErrorDetail}}">{{stepErrorIcon}}{{.ErrorCount}}</a>{{end}}</td>
<td class="col-dur"><span class="mono-stat" data-step-duration{{if not .Finalized}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span></td>
<td class="col-hm"><div class="list-hm-pills">{{if .Harness}}<a class="chip chip-harness chip-compact{{if eqFold $.Harness .Harness}} is-active{{end}}" href="{{$.Filter.WithHarness .Harness}}" title="Filter by harness: {{.Harness}}">{{.Harness}}</a>{{end}}{{if .Model}}<a class="chip chip-model chip-compact{{if eqFold $.Model .Model}} is-active{{end}}" href="{{$.Filter.WithModel .Model}}" title="Filter by model: {{.Model}}">{{.Model}}</a>{{end}}{{if and (not .Harness) (not .Model)}}<span class="muted">—</span>{{end}}</div></td>
<td class="col-moments"><span class="mono-stat">{{.EntryCount}}</span></td>
<td class="col-tokens">{{if .TokenSummary}}<span class="chip chip-tokens chip-compact" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{else}}<span class="muted">—</span>{{end}}</td>
<td class="col-access">{{if and .Owned .ShareID}}<div class="list-access-pills" data-run-access="{{.ID}}"><select class="chip-access-select js-run-vis is-vis-{{.Visibility}}" data-share-id="{{.ShareID}}"{{if or .SessionID .PreviousRunID}} data-session-id="{{if .SessionID}}{{.SessionID}}{{else}}run:{{.ID}}{{end}}"{{if .SessionTitle}} data-session-title="{{.SessionTitle}}"{{end}}{{end}} aria-label="Visibility" title="Change link access (Visibility)"><option value="private"{{if eq .Visibility "private"}} selected{{end}}>private</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>squad</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>team</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>org</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>public</option></select><select class="chip-access-select js-run-disc" data-share-id="{{.ShareID}}" aria-label="Discoverability" title="Change feed listing (Discoverability)"><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>hidden</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>squad</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>team</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>org</option></select>{{if .ExpiresShort}}<span class="list-expiry{{if eq .ExpiresShort "Expired"}} is-expired{{else if eq .ExpiresShort "Today"}} is-soon{{end}}" title="{{.Expires}}{{if .ExpiresTitle}} · {{.ExpiresTitle}}{{end}}">{{.ExpiresShort}}</span>{{end}}</div>{{else}}<div class="list-access-pills"><a class="chip chip-vis chip-compact chip-vis-{{.Visibility}}{{if eq $.Visibility .Visibility}} is-active{{end}}" href="{{$.Filter.WithVisibility .Visibility}}" title="{{visibilityTitle .Visibility (eq $.Visibility .Visibility)}}">{{.Visibility}}</a><a class="chip chip-disc chip-compact{{if eq $.Discoverability .Discoverability}} is-active{{end}}" href="{{$.Filter.WithDiscoverability .Discoverability}}" title="{{discoverabilityTitle .Discoverability (eq $.Discoverability .Discoverability)}}">{{.Discoverability}}</a>{{if .ExpiresShort}}<span class="list-expiry{{if eq .ExpiresShort "Expired"}} is-expired{{else if eq .ExpiresShort "Today"}} is-soon{{end}}" title="{{.Expires}}{{if .ExpiresTitle}} · {{.ExpiresTitle}}{{end}}">{{.ExpiresShort}}</span>{{end}}</div>{{end}}</td>
<td class="col-time"><div class="list-time-cell">{{if and (eq $.Sort "updated") .UpdatedAt}}<time class="localtime" datetime="{{.UpdatedAt}}">{{when .UpdatedAt}} UTC</time>{{else if and (eq $.Sort "completed") .Finalized .FinalizedAt}}<time class="localtime" datetime="{{.FinalizedAt}}">{{when .FinalizedAt}} UTC</time>{{else}}<time class="localtime" datetime="{{.CreatedAt}}">{{when .CreatedAt}} UTC</time>{{end}}<span class="list-owner muted">{{.OwnerEmail}}{{if .Hostname}} · <a class="step-host-link{{if eqFold $.Hostname .Hostname}} is-active{{end}}" href="{{$.Filter.WithHostname .Hostname}}" title="{{if eqFold $.Hostname .Hostname}}Clear hostname filter ({{.Hostname}}){{else}}Filter by host: {{.Hostname}}{{end}}">{{.Hostname}}</a>{{end}}</span></div></td>
<td class="col-actions"><div class="row" style="justify-content:flex-end;gap:6px">{{.CommitActionsHTML}}{{if .Launch.Href}}<a class="ghost btn btn-2xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.CompactLabel}}</span></a>{{end}}<button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{$cleanHref}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button><button type="button" class="ghost btn btn-2xs share-url-btn js-share-item" data-share-kind="run" data-share-url="{{$cleanHref}}" data-share-title="{{.Label}}"{{if .ShareID}} data-share-id="{{.ShareID}}"{{end}}{{if or .SessionID .PreviousRunID}} data-session-id="{{if .SessionID}}{{.SessionID}}{{else}}run:{{.ID}}{{end}}"{{if .SessionTitle}} data-session-title="{{.SessionTitle}}"{{end}}{{end}} data-visibility="{{.Visibility}}" data-discoverability="{{.Discoverability}}" data-can-manage="{{if and .Owned .ShareID}}true{{else}}false{{end}}" aria-haspopup="dialog" title="Share run">Share</button>{{if .LastLookSubscribed}}<span class="lastlook-action-slot" data-lastlook-box="{{.LastLookSessionID}}">{{if eq .LastLookStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" data-lastlook-link href="{{.LastLookHref}}" title="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof" data-plugin-tip="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof">✦ LastLook →</a>{{else if or (eq .LastLookStatus "queued") (eq .LastLookStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" data-lastlook-pending href="{{.LastLookHref}}" title="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready" data-plugin-tip="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready">⟳ Ready soon…</a>{{else if and .LastLookEnabled .Finalized}}<form method="POST" action="/app/marketplace/lastlook/request" class="js-lastlook-request-form" data-lastlook-session-id="{{.LastLookSessionID}}" data-lastlook-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.LastLookSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this run" data-plugin-tip="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this run">✦ LastLook</button></form>{{end}}<span class="lastlook-soon-inline" data-lastlook-note hidden></span></span>{{end}}{{if .StrideSubscribed}}<span class="lastlook-action-slot stride-action-slot" data-stride-box="{{.StrideSessionID}}">{{if eq .StrideStatus "ready"}}<a class="btn btn-xs stride-brief-btn" data-stride-link href="{{.StrideHref}}" title="Stride ({{.StrideScore}}/100 · {{.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules" data-plugin-tip="Stride ({{.StrideScore}}/100 · {{.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules">⚡ Stride · {{.StrideScore}} →</a>{{else if or (eq .StrideStatus "queued") (eq .StrideStatus "processing")}}<a class="ghost btn btn-xs stride-brief-btn is-pending" data-stride-pending href="{{.StrideHref}}" title="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready" data-plugin-tip="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready">⟳ Auditing…</a>{{else if and .StrideEnabled .Finalized}}<form method="POST" action="/app/marketplace/stride/request" class="js-stride-request-form" data-stride-session-id="{{.StrideSessionID}}" data-stride-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.StrideSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs stride-trigger-btn" type="submit" title="Stride — Score execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules" data-plugin-tip="Stride — Score execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules">⚡ Stride</button></form>{{end}}<span class="lastlook-soon-inline" data-stride-note hidden></span></span>{{end}}{{if .SchemaWatchSubscribed}}<span class="lastlook-action-slot schemawatch-action-slot" data-schemawatch-box="{{.SchemaWatchSessionID}}">{{if eq .SchemaWatchStatus "ready"}}<a class="btn btn-xs schemawatch-brief-btn" data-schemawatch-link href="{{.SchemaWatchHref}}" title="SchemaWatch ({{.SchemaWatchScore}}/100 · {{.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report" data-plugin-tip="SchemaWatch ({{.SchemaWatchScore}}/100 · {{.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report">◇ SchemaWatch · {{.SchemaWatchScore}} →</a>{{else if or (eq .SchemaWatchStatus "queued") (eq .SchemaWatchStatus "processing")}}<a class="ghost btn btn-xs schemawatch-brief-btn is-pending" data-schemawatch-pending href="{{.SchemaWatchHref}}" title="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready" data-plugin-tip="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready">⟳ Checking…</a>{{else if and .SchemaWatchEnabled .Finalized}}<form method="POST" action="/app/marketplace/schemawatch/request" class="js-schemawatch-request-form" data-schemawatch-session-id="{{.SchemaWatchSessionID}}" data-schemawatch-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SchemaWatchSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs schemawatch-trigger-btn" type="submit" title="SchemaWatch — Check for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)" data-plugin-tip="SchemaWatch — Check for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)">◇ SchemaWatch</button></form>{{end}}<span class="lastlook-soon-inline" data-schemawatch-note hidden></span></span>{{end}}{{if .TestForgeSubscribed}}<span class="lastlook-action-slot testforge-action-slot" data-testforge-box="{{.TestForgeSessionID}}">{{if eq .TestForgeStatus "ready"}}<a class="btn btn-xs testforge-brief-btn" data-testforge-link href="{{.TestForgeHref}}" title="TestForge ({{.TestForgeScore}}/100 · {{.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests" data-plugin-tip="TestForge ({{.TestForgeScore}}/100 · {{.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests">🧪 TestForge · {{.TestForgeScore}} →</a>{{else if or (eq .TestForgeStatus "queued") (eq .TestForgeStatus "processing")}}<a class="ghost btn btn-xs testforge-brief-btn is-pending" data-testforge-pending href="{{.TestForgeHref}}" title="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready" data-plugin-tip="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready">⟳ Forging…</a>{{else if and .TestForgeEnabled .Finalized}}<form method="POST" action="/app/marketplace/testforge/request" class="js-testforge-request-form" data-testforge-session-id="{{.TestForgeSessionID}}" data-testforge-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.TestForgeSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs testforge-trigger-btn" type="submit" title="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)" data-plugin-tip="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)">🧪 TestForge</button></form>{{end}}<span class="lastlook-soon-inline" data-testforge-note hidden></span></span>{{end}}{{if .DebtRadarSubscribed}}<span class="lastlook-action-slot debtradar-action-slot" data-debtradar-box="{{.DebtRadarSessionID}}">{{if eq .DebtRadarStatus "ready"}}<a class="btn btn-xs debtradar-brief-btn" data-debtradar-link href="{{.DebtRadarHref}}" title="DebtRadar ({{.DebtRadarScore}}/100 · {{.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan" data-plugin-tip="DebtRadar ({{.DebtRadarScore}}/100 · {{.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan">🎯 DebtRadar · {{.DebtRadarScore}} →</a>{{else if or (eq .DebtRadarStatus "queued") (eq .DebtRadarStatus "processing")}}<a class="ghost btn btn-xs debtradar-brief-btn is-pending" data-debtradar-pending href="{{.DebtRadarHref}}" title="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready" data-plugin-tip="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready">⟳ Scanning…</a>{{else if and .DebtRadarEnabled .Finalized}}<form method="POST" action="/app/marketplace/debtradar/request" class="js-debtradar-request-form" data-debtradar-session-id="{{.DebtRadarSessionID}}" data-debtradar-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.DebtRadarSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs debtradar-trigger-btn" type="submit" title="DebtRadar — Scan for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)" data-plugin-tip="DebtRadar — Scan for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)">🎯 DebtRadar</button></form>{{end}}<span class="lastlook-soon-inline" data-debtradar-note hidden></span></span>{{end}}{{if .PolygraphSubscribed}}<span class="lastlook-action-slot polygraph-action-slot" data-polygraph-box="{{.PolygraphSessionID}}">{{if eq .PolygraphStatus "ready"}}<a class="btn btn-xs polygraph-brief-btn" data-polygraph-link href="{{.PolygraphHref}}" title="Polygraph ({{.PolygraphScore}}/100 · {{.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit" data-plugin-tip="Polygraph ({{.PolygraphScore}}/100 · {{.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit">📈 Polygraph · {{.PolygraphScore}} →</a>{{else if or (eq .PolygraphStatus "queued") (eq .PolygraphStatus "processing")}}<a class="ghost btn btn-xs polygraph-brief-btn is-pending" data-polygraph-pending href="{{.PolygraphHref}}" title="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready" data-plugin-tip="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready">⟳ Auditing…</a>{{else if and .PolygraphEnabled .Finalized}}<form method="POST" action="/app/marketplace/polygraph/request" class="js-polygraph-request-form" data-polygraph-session-id="{{.PolygraphSessionID}}" data-polygraph-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.PolygraphSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs polygraph-trigger-btn" type="submit" title="Polygraph — Independently audit for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)" data-plugin-tip="Polygraph — Independently audit for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)">📈 Polygraph</button></form>{{end}}<span class="lastlook-soon-inline" data-polygraph-note hidden></span></span>{{end}}{{if .Owned}}<form class="del-one step-del-only" method="POST" action="/app/runs/delete"><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="return_to" value="{{$returnTo}}"><button class="btn-step-delete" type="submit" title="Delete {{.Label}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button></form>{{else}}<a class="ghost btn-xs" href="{{$href}}">Open</a>{{end}}</div></td>
</tr>
{{end}}
</tbody>
</table>
</div>
</section>
{{else if .Runs}}
<ul class="steps">
{{range .Runs}}
<li class="card step-card{{if not .Finalized}} is-running{{end}}{{if eq .StepStatus "waiting_for_user"}} is-waiting{{end}}{{if .IsBackground}} is-background{{end}}" data-run-id="{{.ID}}" data-error-count="{{.ErrorCount}}"{{if .IsBackground}} data-background="true" data-background-kind="{{.BackgroundKind}}"{{end}}{{if .Harness}} data-harness="{{.Harness}}"{{end}}{{if .Model}} data-model="{{.Model}}"{{end}}{{if .Hostname}} data-hostname="{{.Hostname}}"{{end}}{{if or (gt .ScreenshotCount 0) .Preview.HasScreenshot}} data-has-screenshots="true"{{end}}>
{{$cleanCardHref := print "/app/runs/" .ID}}{{if .ShareID}}{{$cleanCardHref = print "/s/" .ShareID}}{{end}}
{{if .ShareID}}<div class="shot" data-share="{{.ShareID}}" data-entries="{{.EntryCount}}">{{if or (gt .EntryCount 0) .Preview.HasAny}}<a class="sheet-card preview-card{{if .Preview.HasScreenshot}} has-shot{{else}} no-shot{{end}}" href="{{stepHref (print "/s/" .ShareID) $q}}"><div class="pv-rows">{{if .Preview.PromptSample}}<div class="pv-row pv-prompt"><span class="pv-badge">{{previewPromptBadge .RunMeta}}</span><span class="pv-text">{{.Preview.PromptSample}}</span></div>{{end}}{{if .Preview.ThoughtSample}}<div class="pv-row pv-thought"><span class="pv-badge">THOUGHT</span><span class="pv-text">{{.Preview.ThoughtSample}}</span></div>{{end}}{{if or .Preview.ToolResultSample .Preview.ToolName}}<div class="pv-row pv-tool{{if .Preview.ToolIsError}} is-err{{end}}"><div class="pv-tool-head"><span class="pv-badge">{{if .Preview.ToolIsError}}TOOL ERROR{{else}}TOOL RESULT{{end}}</span>{{if .Preview.ToolName}}<code class="pv-pill">{{.Preview.ToolName}}</code>{{end}}</div>{{if .Preview.ToolResultSample}}<span class="pv-text">{{.Preview.ToolResultSample}}</span>{{end}}</div>{{else if .Preview.FallbackSample}}<div class="pv-row pv-fallback"><span class="pv-badge">{{.Preview.FallbackBadge}}</span><span class="pv-text">{{.Preview.FallbackSample}}</span></div>{{else if and (not .Preview.PromptSample) (not .Preview.ThoughtSample) (not .Preview.HasScreenshot)}}<div class="pv-row pv-fallback"><span class="pv-badge">RUN</span><span class="pv-text">{{momentCountLabel .EntryCount}} recorded</span></div>{{end}}</div>{{if .Preview.HasScreenshot}}<div class="pv-shot"><div class="pv-shot-head"><span class="pv-badge">{{.Preview.ScreenshotBadge}}</span>{{if .Preview.ScreenshotMeta}}<span class="pv-meta">{{.Preview.ScreenshotMeta}}</span>{{end}}</div><img alt="" loading="lazy" decoding="async" width="720" src="{{.Preview.ScreenshotURL}}" data-thumb-src="{{.Preview.ScreenshotURL}}"{{if .Preview.ScreenshotFullURL}} data-full-src="{{.Preview.ScreenshotFullURL}}"{{end}}{{if .Preview.ScreenshotSrcSet}} srcset="{{.Preview.ScreenshotSrcSet}}" sizes="(min-width: 900px) 260px, 100vw"{{end}}></div>{{else}}<div class="pv-no-shot" hidden>0 screenshots in this run</div>{{end}}</a><div class="shot-bar">{{if gt .EntryCount 0}}<p class="sheet-count">{{momentCountLabel .EntryCount}}</p>{{end}}{{if .PreviewText}}<p class="shot-caption">{{.PreviewText}}</p>{{end}}</div>{{else}}<a class="sheet-card sheet-empty" href="{{stepHref (print "/s/" .ShareID) $q}}">No screenshots</a>{{if .PreviewText}}<div class="shot-bar"><p class="shot-caption">{{.PreviewText}}</p></div>{{end}}{{end}}</div><div class="step-body"><h3 class="step-title"><a href="{{stepHref (print "/s/" .ShareID) $q}}">{{.Label}}</a></h3>{{else}}{{if eq .EntryCount 0}}<div class="shot"><a class="sheet-card sheet-empty" href="{{stepHref (print "/app/runs/" .ID) $q}}">No screenshots</a>{{if .PreviewText}}<div class="shot-bar"><p class="shot-caption">{{.PreviewText}}</p></div>{{end}}</div>{{else if .PreviewText}}<div class="shot-bar"><p class="shot-caption">{{.PreviewText}}</p></div>{{end}}<div class="step-body"><h3 class="step-title"><a href="{{stepHref (print "/app/runs/" .ID) $q}}">{{.Label}}</a></h3>{{end}}
{{with index $hits .ID}}<p class="search-hit"><span class="hit-kind">{{.Label}}</span><span class="hit-text">{{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></p>{{else}}{{if .Description}}<p class="snippet">{{snippet .Description}}</p>{{end}}{{end}}
<p class="step-byline muted"><span>{{.OwnerEmail}}</span>{{if .Hostname}}<span class="dot-sep" aria-hidden="true">·</span><a class="step-host step-host-link{{if eqFold $.Hostname .Hostname}} is-active{{end}}" href="{{$.Filter.WithHostname .Hostname}}" title="{{if eqFold $.Hostname .Hostname}}Clear hostname filter ({{.Hostname}}){{else}}Filter by host: {{.Hostname}}{{end}}">{{.Hostname}}</a>{{end}}<span class="dot-sep" aria-hidden="true">·</span><time class="localtime" datetime="{{.CreatedAt}}">{{when .CreatedAt}} UTC</time>{{if and (eq $.Sort "updated") .UpdatedAt}}<span class="dot-sep" aria-hidden="true">·</span><span title="Last updated">updated <time class="localtime" datetime="{{.UpdatedAt}}">{{when .UpdatedAt}} UTC</time></span>{{else if and (eq $.Sort "completed") .Finalized .FinalizedAt}}<span class="dot-sep" aria-hidden="true">·</span><span title="Completed at">done <time class="localtime" datetime="{{.FinalizedAt}}">{{when .FinalizedAt}} UTC</time></span>{{end}}{{if and .Finalized (eq .EntryCount 0)}}<span class="dot-sep" aria-hidden="true">·</span><span>0 frames</span>{{end}}</p>
<div class="step-foot">
<div class="chips"><a class="chip chip-duration {{if .Killed}}is-killed{{else}}{{stepStatusClass .StepStatus}}{{end}}{{if eq $.Status .StepStatus}} is-active{{end}}" href="{{$.Filter.WithStatus .StepStatus}}" data-step-status="{{.StepStatus}}"{{if not .Finalized}} role="status"{{end}} title="{{.StepStatusTitle}} — click to filter by status">{{stepStatusIcon .StepStatus}}<span data-step-status-label>{{.StepStatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span data-step-duration{{if not .Finalized}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span></a>{{if gt .ErrorCount 0}}<a href="{{$.Filter.ToggleErrors}}" class="chip chip-errors has-errors{{if $.HasErrors}} is-active{{end}}" data-step-errors="{{.ErrorCount}}" title="{{.ErrorDetail}}">{{stepErrorIcon}}<span data-step-error-label>{{.ErrorSummary}}</span></a>{{else}}<span class="chip chip-errors" data-step-errors="0" title="{{.ErrorDetail}}"><span data-step-error-label>{{.ErrorSummary}}</span></span>{{end}}{{if .IsBackground}}<span class="chip chip-bg" title="Background task{{if .PreviousRunID}} linked to previous run{{end}}">{{backgroundBadge .RunMeta}}</span>{{end}}{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}{{if .SessionID}}<a class="chip chip-session" href="/app/sessions/{{.SessionID}}" title="Open session{{if .SessionTitle}}: {{.SessionTitle}}{{end}}">Session{{if .SessionTitle}}: {{snippetShort .SessionTitle}}{{end}}</a>{{end}}{{if or .GitRepo .GitBranch}}<span class="chip chip-repo" title="Repository{{if .Workspace}} · {{.Workspace}}{{end}}">{{repoLabel .GitRepo .GitBranch}}</span>{{end}}{{if not .Finalized}}<a class="chip chip-live-react" data-live-react-chip href="{{if .ShareID}}{{stepHref (print "/s/" .ShareID) $q}}{{else}}{{stepHref (print "/app/runs/" .ID) $q}}{{end}}" title="Open this running run and leave a comment or pin — the agent will react to it live">Comments cause agent to react →</a>{{end}}{{if .Harness}}<a class="chip chip-harness{{if eqFold $.Harness .Harness}} is-active{{end}}" href="{{$.Filter.WithHarness .Harness}}" title="{{if eqFold $.Harness .Harness}}Clear harness filter ({{.Harness}}){{else}}Filter by harness: {{.Harness}}{{end}}">{{.Harness}}</a>{{end}}{{if .Model}}<a class="chip chip-model{{if eqFold $.Model .Model}} is-active{{end}}" href="{{$.Filter.WithModel .Model}}" title="{{if eqFold $.Model .Model}}Clear model filter ({{.Model}}){{else}}Filter by model: {{.Model}}{{end}}">{{.Model}}</a>{{end}}{{if and .Owned .ShareID}}<span class="run-access-inline" data-run-access="{{.ID}}"><select class="chip-access-select js-run-vis is-vis-{{.Visibility}}" data-share-id="{{.ShareID}}"{{if or .SessionID .PreviousRunID}} data-session-id="{{if .SessionID}}{{.SessionID}}{{else}}run:{{.ID}}{{end}}"{{if .SessionTitle}} data-session-title="{{.SessionTitle}}"{{end}}{{end}} aria-label="Visibility" title="Change link access (Visibility)"><option value="private"{{if eq .Visibility "private"}} selected{{end}}>private</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>squad</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>team</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>org</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>public</option></select><select class="chip-access-select js-run-disc" data-share-id="{{.ShareID}}" aria-label="Discoverability" title="Change feed listing (Discoverability)"><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>hidden</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>squad</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>team</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>org</option></select></span>{{else}}<a class="chip chip-vis chip-vis-{{.Visibility}}{{if eq $.Visibility .Visibility}} is-active{{end}}" href="{{$.Filter.WithVisibility .Visibility}}" title="{{visibilityTitle .Visibility (eq $.Visibility .Visibility)}}">{{.Visibility}}</a><a class="chip chip-disc{{if eq $.Discoverability .Discoverability}} is-active{{end}}" href="{{$.Filter.WithDiscoverability .Discoverability}}" title="{{discoverabilityTitle .Discoverability (eq $.Discoverability .Discoverability)}}">{{.Discoverability}}</a>{{end}}{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{end}}{{if .Expires}}<span class="badge"{{if .ExpiresTitle}} title="{{.ExpiresTitle}}"{{end}}>{{.Expires}}</span>{{end}}</div>
<div class="row" style="gap:6px">{{.CommitActionsHTML}}{{if .Launch.Href}}<a class="ghost btn btn-xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.Label}}</span></a>{{end}}<button type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{$cleanCardHref}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button><button type="button" class="ghost btn btn-xs share-url-btn js-share-item" data-share-kind="run" data-share-url="{{$cleanCardHref}}" data-share-title="{{.Label}}"{{if .ShareID}} data-share-id="{{.ShareID}}"{{end}}{{if or .SessionID .PreviousRunID}} data-session-id="{{if .SessionID}}{{.SessionID}}{{else}}run:{{.ID}}{{end}}"{{if .SessionTitle}} data-session-title="{{.SessionTitle}}"{{end}}{{end}} data-visibility="{{.Visibility}}" data-discoverability="{{.Discoverability}}" data-can-manage="{{if and .Owned .ShareID}}true{{else}}false{{end}}" aria-haspopup="dialog" title="Share run">Share</button>{{if .LastLookSubscribed}}<span class="lastlook-action-slot" data-lastlook-box="{{.LastLookSessionID}}">{{if eq .LastLookStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" data-lastlook-link href="{{.LastLookHref}}" title="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof" data-plugin-tip="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof">✦ LastLook →</a>{{else if or (eq .LastLookStatus "queued") (eq .LastLookStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" data-lastlook-pending href="{{.LastLookHref}}" title="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready" data-plugin-tip="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready">⟳ Ready soon…</a>{{else if and .LastLookEnabled .Finalized}}<form method="POST" action="/app/marketplace/lastlook/request" class="js-lastlook-request-form" data-lastlook-session-id="{{.LastLookSessionID}}" data-lastlook-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.LastLookSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this run" data-plugin-tip="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this run">✦ LastLook</button></form>{{end}}<span class="lastlook-soon-inline" data-lastlook-note hidden></span></span>{{end}}{{if .StrideSubscribed}}<span class="lastlook-action-slot stride-action-slot" data-stride-box="{{.StrideSessionID}}">{{if eq .StrideStatus "ready"}}<a class="btn btn-xs stride-brief-btn" data-stride-link href="{{.StrideHref}}" title="Stride ({{.StrideScore}}/100 · {{.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules" data-plugin-tip="Stride ({{.StrideScore}}/100 · {{.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules">⚡ Stride · {{.StrideScore}} →</a>{{else if or (eq .StrideStatus "queued") (eq .StrideStatus "processing")}}<a class="ghost btn btn-xs stride-brief-btn is-pending" data-stride-pending href="{{.StrideHref}}" title="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready" data-plugin-tip="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready">⟳ Auditing…</a>{{else if and .StrideEnabled .Finalized}}<form method="POST" action="/app/marketplace/stride/request" class="js-stride-request-form" data-stride-session-id="{{.StrideSessionID}}" data-stride-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.StrideSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs stride-trigger-btn" type="submit" title="Stride — Score execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules" data-plugin-tip="Stride — Score execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules">⚡ Stride</button></form>{{end}}<span class="lastlook-soon-inline" data-stride-note hidden></span></span>{{end}}{{if .SchemaWatchSubscribed}}<span class="lastlook-action-slot schemawatch-action-slot" data-schemawatch-box="{{.SchemaWatchSessionID}}">{{if eq .SchemaWatchStatus "ready"}}<a class="btn btn-xs schemawatch-brief-btn" data-schemawatch-link href="{{.SchemaWatchHref}}" title="SchemaWatch ({{.SchemaWatchScore}}/100 · {{.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report" data-plugin-tip="SchemaWatch ({{.SchemaWatchScore}}/100 · {{.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report">◇ SchemaWatch · {{.SchemaWatchScore}} →</a>{{else if or (eq .SchemaWatchStatus "queued") (eq .SchemaWatchStatus "processing")}}<a class="ghost btn btn-xs schemawatch-brief-btn is-pending" data-schemawatch-pending href="{{.SchemaWatchHref}}" title="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready" data-plugin-tip="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready">⟳ Checking…</a>{{else if and .SchemaWatchEnabled .Finalized}}<form method="POST" action="/app/marketplace/schemawatch/request" class="js-schemawatch-request-form" data-schemawatch-session-id="{{.SchemaWatchSessionID}}" data-schemawatch-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SchemaWatchSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs schemawatch-trigger-btn" type="submit" title="SchemaWatch — Check for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)" data-plugin-tip="SchemaWatch — Check for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)">◇ SchemaWatch</button></form>{{end}}<span class="lastlook-soon-inline" data-schemawatch-note hidden></span></span>{{end}}{{if .TestForgeSubscribed}}<span class="lastlook-action-slot testforge-action-slot" data-testforge-box="{{.TestForgeSessionID}}">{{if eq .TestForgeStatus "ready"}}<a class="btn btn-xs testforge-brief-btn" data-testforge-link href="{{.TestForgeHref}}" title="TestForge ({{.TestForgeScore}}/100 · {{.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests" data-plugin-tip="TestForge ({{.TestForgeScore}}/100 · {{.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests">🧪 TestForge · {{.TestForgeScore}} →</a>{{else if or (eq .TestForgeStatus "queued") (eq .TestForgeStatus "processing")}}<a class="ghost btn btn-xs testforge-brief-btn is-pending" data-testforge-pending href="{{.TestForgeHref}}" title="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready" data-plugin-tip="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready">⟳ Forging…</a>{{else if and .TestForgeEnabled .Finalized}}<form method="POST" action="/app/marketplace/testforge/request" class="js-testforge-request-form" data-testforge-session-id="{{.TestForgeSessionID}}" data-testforge-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.TestForgeSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs testforge-trigger-btn" type="submit" title="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)" data-plugin-tip="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)">🧪 TestForge</button></form>{{end}}<span class="lastlook-soon-inline" data-testforge-note hidden></span></span>{{end}}{{if .DebtRadarSubscribed}}<span class="lastlook-action-slot debtradar-action-slot" data-debtradar-box="{{.DebtRadarSessionID}}">{{if eq .DebtRadarStatus "ready"}}<a class="btn btn-xs debtradar-brief-btn" data-debtradar-link href="{{.DebtRadarHref}}" title="DebtRadar ({{.DebtRadarScore}}/100 · {{.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan" data-plugin-tip="DebtRadar ({{.DebtRadarScore}}/100 · {{.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan">🎯 DebtRadar · {{.DebtRadarScore}} →</a>{{else if or (eq .DebtRadarStatus "queued") (eq .DebtRadarStatus "processing")}}<a class="ghost btn btn-xs debtradar-brief-btn is-pending" data-debtradar-pending href="{{.DebtRadarHref}}" title="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready" data-plugin-tip="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready">⟳ Scanning…</a>{{else if and .DebtRadarEnabled .Finalized}}<form method="POST" action="/app/marketplace/debtradar/request" class="js-debtradar-request-form" data-debtradar-session-id="{{.DebtRadarSessionID}}" data-debtradar-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.DebtRadarSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs debtradar-trigger-btn" type="submit" title="DebtRadar — Scan for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)" data-plugin-tip="DebtRadar — Scan for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)">🎯 DebtRadar</button></form>{{end}}<span class="lastlook-soon-inline" data-debtradar-note hidden></span></span>{{end}}{{if .PolygraphSubscribed}}<span class="lastlook-action-slot polygraph-action-slot" data-polygraph-box="{{.PolygraphSessionID}}">{{if eq .PolygraphStatus "ready"}}<a class="btn btn-xs polygraph-brief-btn" data-polygraph-link href="{{.PolygraphHref}}" title="Polygraph ({{.PolygraphScore}}/100 · {{.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit" data-plugin-tip="Polygraph ({{.PolygraphScore}}/100 · {{.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit">📈 Polygraph · {{.PolygraphScore}} →</a>{{else if or (eq .PolygraphStatus "queued") (eq .PolygraphStatus "processing")}}<a class="ghost btn btn-xs polygraph-brief-btn is-pending" data-polygraph-pending href="{{.PolygraphHref}}" title="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready" data-plugin-tip="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready">⟳ Auditing…</a>{{else if and .PolygraphEnabled .Finalized}}<form method="POST" action="/app/marketplace/polygraph/request" class="js-polygraph-request-form" data-polygraph-session-id="{{.PolygraphSessionID}}" data-polygraph-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.PolygraphSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs polygraph-trigger-btn" type="submit" title="Polygraph — Independently audit for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)" data-plugin-tip="Polygraph — Independently audit for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)">📈 Polygraph</button></form>{{end}}<span class="lastlook-soon-inline" data-polygraph-note hidden></span></span>{{end}}{{if .Owned}}<form class="del-one step-del-group" method="POST" action="/app/runs/delete"><label class="step-select-label" title="Select {{.Label}} for bulk delete"><input type="checkbox" name="id" value="{{.ID}}" form="bulk-delete" aria-label="Select {{.Label}}"><span class="step-select-indicator" aria-hidden="true"><svg viewBox="0 0 12 12"><path d="M2.3 6.2l2.4 2.4 5-5.1" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg></span></label><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="return_to" value="{{$returnTo}}"><button class="btn-step-delete" type="submit" title="Delete run {{.Label}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button></form>{{end}}</div>
</div>
</div>
</li>
{{end}}
</ul>
{{end}}
{{if or .Next .Cursor}}<nav class="steps-pager" aria-label="Runs pagination">{{if .Cursor}}<a class="ghost btn btn-sm" href="{{.Filter.WithCursor ""}}">← First page</a>{{end}}{{if .Next}}<a class="ghost btn btn-sm" href="{{.Filter.WithCursor .Next}}">Next →</a>{{end}}</nav>{{else if or (gt .NextOffset 0) (gt .Offset 0)}}<nav class="steps-pager" aria-label="Runs pagination">{{if gt .Offset 0}}<a class="ghost btn btn-sm" href="{{.Filter.WithOffset .PrevOffset}}">← Previous</a>{{else}}<span class="ghost btn btn-sm is-disabled" aria-disabled="true">← Previous</span>{{end}}{{if gt .TotalMatched 0}}<span class="steps-pager-meta">Showing {{.RangeStart}}–{{.RangeEnd}} of {{.TotalMatched}}</span>{{end}}{{if gt .NextOffset 0}}<a class="ghost btn btn-sm" href="{{.Filter.WithOffset .NextOffset}}">Next →</a>{{else}}<span class="ghost btn btn-sm is-disabled" aria-disabled="true">Next →</span>{{end}}</nav>{{end}}
</main>
`+stepsPreviewScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
