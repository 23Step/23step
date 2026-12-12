package localserver

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
)

const (
	localBrandHTML    = `<a class="brand" href="/app/dashboard" aria-label="23step"><img class="mark" src="/app/mark.png" width="32" height="32" alt="23step"></a>`
	localModePillHTML = `<span class="chip chip-compact" title="Local mode — traces and screenshots stay on this machine">Local</span>`
)

func localNavHTML(active string) string {
	if active == "steps" {
		active = "runs"
	}
	var b strings.Builder
	b.WriteString(`<nav class="site-nav" aria-label="Primary">`)
	items := []struct{ id, href, label string }{
		{"dashboard", "/app/dashboard", "Dashboard"},
		{"sessions", "/app/sessions", "Sessions"},
		{"runs", "/app/runs", "Runs"},
		{"launch", "/app/launch", "Launch"},
		{"watchtower", "/app/watchtower", "Watchtower"},
		{"plugins", "/app/plugins", "Plugins"},
		{"settings", "/app/settings", "Settings"},
	}
	for _, it := range items {
		if it.id == active {
			b.WriteString(`<a href="` + it.href + `" aria-current="page">` + it.label + `</a>`)
		} else {
			b.WriteString(`<a href="` + it.href + `">` + it.label + `</a>`)
		}
	}
	b.WriteString(`</nav>`)
	return b.String()
}

func (s *Server) localAccountSlotHTML(ctx context.Context) string {
	autoAttr := ""
	if s.shouldAutoStartTour(ctx) {
		autoAttr = ` data-tour-auto="1"`
	}
	return `<div id="account" class="account local-topbar-actions" data-local-tour="1"` + autoAttr + `>` +
		`<button type="button" class="ghost btn btn-xs local-tour-btn" data-start-tour>Product tour</button>` +
		localModePillHTML +
		`</div>`
}

func (s *Server) localPageHeader(ctx context.Context, active string) template.HTML {
	csrfAttr := ""
	if strings.TrimSpace(s.cfg.Token) == "" && s.launchCSRF != "" {
		csrfAttr = ` data-launch-csrf="` + template.HTMLEscapeString(s.launchCSRF) + `"`
	}
	return template.HTML(`<header class="topbar"` + csrfAttr + `>` + localBrandHTML + localNavHTML(active) + s.localAccountSlotHTML(ctx) + `</header>` + localNavScript + localTourScript)
}

type localPreviewCard struct {
	PromptSample      string
	ThoughtSample     string
	HasScreenshot     bool
	ScreenshotSeq     int
	ScreenshotBadge   string
	ScreenshotMeta    string
	ScreenshotURL     string
	ScreenshotFullURL string
	ToolName          string
	ToolResultSample  string
	ToolIsError       bool
	FallbackBadge     string
	FallbackSample    string
	HasAny            bool
}

type localListedRun struct {
	RunRecord
	Label            string
	Href             string
	LaunchHref        string                     `json:"launch_href,omitempty"`
	Launch            contract.LaunchResumeLink  `json:"-"`
	CommitActions     contract.CommitActionLinks `json:"commit_actions,omitempty"`
	CommitActionsHTML template.HTML              `json:"-"`
	PreviewText      string
	ConciseSummary   string
	Preview          localPreviewCard
	EntryCount       int
	ScreenshotCount  int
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
	UpdatedUnixNano  int64
	CompletedUnix    int64
	StepStatus       string
	StepStatusLabel  string
	StepStatusDetail string
	StepStatusTitle  string
	BackgroundBadge  string
	SearchHit        *localSearchHit `json:"search_hit,omitempty"`
}

type localSessionRunMini struct {
	ID              string          `json:"id"`
	Href            string          `json:"href"`
	CleanHref       string          `json:"-"`
	Label           string          `json:"label"`
	IsBackground    bool            `json:"is_background,omitempty"`
	BackgroundBadge string          `json:"background_badge,omitempty"`
	AgentName       string          `json:"agent_name,omitempty"`
	AgentRole       string          `json:"agent_role,omitempty"`
	Killed          bool            `json:"killed,omitempty"`
	Finalized       bool            `json:"finalized"`
	Status          string          `json:"status"`
	StatusLabel     string          `json:"status_label"`
	DurationLabel   string          `json:"duration_label,omitempty"`
	StepCount       int             `json:"step_count"`
	ErrorCount      int             `json:"error_count,omitempty"`
	CreatedAt       string          `json:"created_at"`
	SearchHit       *localSearchHit `json:"search_hit,omitempty"`
}

type localListedSession struct {
	SessionID       string                `json:"session_id"`
	ConversationID  string                `json:"conversation_id,omitempty"`
	HasDistinctConv bool                  `json:"-"`
	Title           string                `json:"title"`
	Href            string                    `json:"href"`
	RunsFilterHref  string                    `json:"runs_filter_href"`
	LatestRunHref   string                    `json:"latest_run_href"`
	LaunchHref        string                     `json:"launch_href,omitempty"`
	Launch            contract.LaunchResumeLink  `json:"-"`
	CommitReady       bool                       `json:"commit_ready,omitempty"`
	CommitBranch      string                     `json:"commit_branch,omitempty"`
	CommitActions     contract.CommitActionLinks `json:"commit_actions,omitempty"`
	CommitActionsHTML template.HTML              `json:"-"`
	LatestFgRunID     string                     `json:"-"`
	Hostname        string                    `json:"hostname,omitempty"`
	Harness         string                `json:"harness,omitempty"`
	Model           string                `json:"model,omitempty"`
	GitRepo         string                `json:"git_repo,omitempty"`
	GitBranch       string                `json:"git_branch,omitempty"`
	RepoLabel       string                `json:"repo_label,omitempty"`
	Workspace       string                `json:"workspace,omitempty"`
	AgentNames      []string              `json:"agent_names,omitempty"`
	RunCount        int                   `json:"run_count"`
	ForegroundCount int                   `json:"foreground_count"`
	BackgroundCount int                   `json:"background_count"`
	StepCount       int                   `json:"step_count"`
	ScreenshotCount int                   `json:"screenshot_count"`
	ErrorCount      int                   `json:"error_count"`
	ErrorSummary    string                `json:"error_summary,omitempty"`
	TotalTokens     int64                 `json:"total_tokens,omitempty"`
	TokenSummary    string                `json:"token_summary,omitempty"`
	TokenDetail     string                `json:"token_detail,omitempty"`
	DurationMS      int64                 `json:"duration_ms,omitempty"`
	DurationLabel   string                `json:"duration_label,omitempty"`
	LiveStartMS     int64                 `json:"live_start_ms,omitempty"`
	Running         bool                  `json:"running"`
	Killed          bool                  `json:"killed,omitempty"`
	Status          string                `json:"status"`
	StatusLabel     string                `json:"status_label"`
	StatusClass     string                `json:"-"`
	CreatedAt       string                `json:"created_at"`
	UpdatedAt       string                `json:"updated_at"`
	UpdatedUnix     int64                 `json:"-"`
	PreviewRuns     []localSessionRunMini `json:"runs"`
	HiddenRunCount  int                   `json:"hidden_run_count,omitempty"`
	SearchHit       *localSearchHit       `json:"search_hit,omitempty"`
}

type localSessionsFilter struct {
	Query    string
	Scope    string
	Harness  string
	Model    string
	Hostname string
	Status   string
}

func (f localSessionsFilter) Href() string {
	v := url.Values{}
	if f.Query != "" {
		v.Set("q", f.Query)
		if f.Scope != "" {
			v.Set("in", f.Scope)
		}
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
	if f.Status != "" {
		v.Set("status", f.Status)
	}
	if len(v) == 0 {
		return "/app/sessions"
	}
	return "/app/sessions?" + v.Encode()
}

func (f localSessionsFilter) WithPage(page int) string {
	base := f.Href()
	if page <= 1 {
		return base
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "page=" + strconv.Itoa(page)
}

func (f localSessionsFilter) WithStatus(st string) string {
	if strings.EqualFold(f.Status, st) {
		f.Status = ""
	} else {
		f.Status = st
	}
	return f.Href()
}

func (f localSessionsFilter) WithHarness(h string) string {
	if strings.EqualFold(f.Harness, h) {
		f.Harness = ""
	} else {
		f.Harness = h
	}
	return f.Href()
}

func (f localSessionsFilter) WithModel(m string) string {
	if strings.EqualFold(f.Model, m) {
		f.Model = ""
	} else {
		f.Model = m
	}
	return f.Href()
}

func (f localSessionsFilter) WithHostname(h string) string {
	if strings.EqualFold(f.Hostname, h) {
		f.Hostname = ""
	} else {
		f.Hostname = h
	}
	return f.Href()
}

func (f localSessionsFilter) WithoutQuery() string {
	f.Query = ""
	f.Scope = ""
	return f.Href()
}

func (f localSessionsFilter) HasActiveFilters() bool {
	return f.Query != "" || f.Harness != "" || f.Model != "" || f.Hostname != "" || f.Status != ""
}

func (f localSessionsFilter) Clear() string {
	return "/app/sessions"
}

type localRunsFilter struct {
	Query          string
	Scope          string
	Kind           string
	SessionID      string
	Harness        string
	Model          string
	Hostname       string
	Status         string
	Sort           string
	Dir            string
	Layout         string
	HasScreenshots bool
	HasErrors      bool
}

func (f localRunsFilter) Href() string {
	v := url.Values{}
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
	if f.Status != "" {
		v.Set("status", f.Status)
	}
	sortKey := f.Sort
	if sortKey == "" {
		sortKey = "created"
	}
	dirKey := f.Dir
	if dirKey == "" {
		dirKey = "desc"
	}
	if sortKey != "created" {
		v.Set("sort", sortKey)
	}
	if !(sortKey == "created" && dirKey == "desc") {
		v.Set("dir", dirKey)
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
	if len(v) == 0 {
		return "/app/runs"
	}
	return "/app/runs?" + v.Encode()
}

func (f localRunsFilter) WithPage(page int) string {
	base := f.Href()
	if page <= 1 {
		return base
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "page=" + strconv.Itoa(page)
}

func (f localRunsFilter) WithKind(kind string) string {
	f.Kind = kind
	return f.Href()
}

func (f localRunsFilter) WithLayout(layout string) string {
	if strings.EqualFold(layout, "list") {
		f.Layout = "list"
	} else {
		f.Layout = ""
	}
	return f.Href()
}

func (f localRunsFilter) ToggleScreenshots() string {
	f.HasScreenshots = !f.HasScreenshots
	return f.Href()
}

func (f localRunsFilter) ToggleErrors() string {
	f.HasErrors = !f.HasErrors
	return f.Href()
}

func (f localRunsFilter) WithStatus(st string) string {
	if strings.EqualFold(f.Status, st) {
		f.Status = ""
	} else {
		f.Status = st
	}
	return f.Href()
}

func (f localRunsFilter) WithHarness(h string) string {
	if strings.EqualFold(f.Harness, h) {
		f.Harness = ""
	} else {
		f.Harness = h
	}
	return f.Href()
}

func (f localRunsFilter) WithModel(m string) string {
	if strings.EqualFold(f.Model, m) {
		f.Model = ""
	} else {
		f.Model = m
	}
	return f.Href()
}

func (f localRunsFilter) WithHostname(h string) string {
	if strings.EqualFold(f.Hostname, h) {
		f.Hostname = ""
	} else {
		f.Hostname = h
	}
	return f.Href()
}

func (f localRunsFilter) WithoutQuery() string {
	f.Query = ""
	f.Scope = ""
	return f.Href()
}

func (f localRunsFilter) WithoutSession() string {
	f.SessionID = ""
	return f.Href()
}

func (f localRunsFilter) ToggleSortDir() string {
	if f.Sort == "" {
		f.Sort = "created"
	}
	if f.Dir == "asc" {
		f.Dir = "desc"
	} else {
		f.Dir = "asc"
	}
	return f.Href()
}

func (f localRunsFilter) WithColumnSort(col string) string {
	cur := f.Sort
	if cur == "" {
		cur = "created"
	}
	dir := f.Dir
	if dir == "" {
		dir = "desc"
	}
	if cur == col {
		if dir == "asc" {
			f.Dir = "desc"
		} else {
			f.Dir = "asc"
		}
	} else {
		f.Sort = col
		f.Dir = "desc"
	}
	return f.Href()
}

func (f localRunsFilter) HasActiveFilters() bool {
	return f.Query != "" || f.SessionID != "" || f.Harness != "" || f.Model != "" ||
		f.Hostname != "" || f.Status != "" || f.HasScreenshots || f.HasErrors
}

func (f localRunsFilter) Clear() string {
	return (localRunsFilter{Kind: f.Kind, Sort: f.Sort, Dir: f.Dir, Layout: f.Layout}).Href()
}

func localBackgroundBadge(r RunRecord) string {
	if !r.IsBackground {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(r.BackgroundKind)) {
	case "subagent":
		if r.AgentName != "" {
			return "Subagent · " + r.AgentName
		}
		return "Subagent"
	case "command":
		return "Bg cmd"
	case "schedule":
		return "Scheduled"
	case "workflow":
		return "Workflow"
	case "swarm":
		if r.AgentName != "" {
			return "Swarm · " + r.AgentName
		}
		return "Swarm"
	default:
		if r.AgentName != "" {
			return "Background · " + r.AgentName
		}
		return "Background"
	}
}

func localPreviewPromptBadge(r RunRecord) string {
	if !r.IsBackground {
		return "USER PROMPT"
	}
	switch strings.ToLower(strings.TrimSpace(r.BackgroundKind)) {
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

func localPreviewSample(raw string, maxLines, maxRunes int) string {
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

func (s *Server) buildLocalPreviewCard(ctx context.Context, run RunRecord, frames []contract.StoredFrame, events []StoredEvent) localPreviewCard {
	var card localPreviewCard

	promptRaw := strings.TrimSpace(run.Prompt)
	if promptRaw == "" {
		for _, ev := range events {
			if ev.Kind == "user_prompt" && strings.TrimSpace(ev.Text) != "" {
				promptRaw = ev.Text
				break
			}
		}
	}
	card.PromptSample = localPreviewSample(promptRaw, 3, 220)

	for _, ev := range events {
		if ev.Kind == "thought" && strings.TrimSpace(ev.Text) != "" {
			card.ThoughtSample = localPreviewSample(ev.Text, 3, 220)
			break
		}
	}

	if len(frames) > 0 {
		var chosen, fallback *contract.StoredFrame
		for i := range frames {
			f := &frames[i]
			if !s.store.HasFrameBlob(ctx, run.ID, f.Branch, f.Seq) {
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
			thumbURL := "/s/" + run.ID + "/thumb/" + strconv.Itoa(chosen.Seq)
			fullURL := "/s/" + run.ID + "/frames/" + strconv.Itoa(chosen.Seq)
			if b := contract.NormalizeBranch(chosen.Branch); b != "" && b != "main" {
				q := "?branch=" + url.QueryEscape(b)
				thumbURL += q
				fullURL += q
			}
			card.ScreenshotURL = thumbURL
			card.ScreenshotFullURL = fullURL
		}
	}

	for _, ev := range events {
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
		card.ToolResultSample = localPreviewSample(resTxt, 3, 220)
		card.ToolIsError = contract.IsTraceErrorStatus(ev.Status)
		break
	}

	if card.ToolName == "" && card.ToolResultSample == "" {
		for i := len(events) - 1; i >= 0; i-- {
			ev := events[i]
			if ev.Kind == "assistant_response" && strings.TrimSpace(ev.Text) != "" {
				card.FallbackBadge = "RESPONSE"
				card.FallbackSample = localPreviewSample(ev.Text, 3, 220)
				break
			}
		}
	}

	if card.PromptSample == "" && card.ThoughtSample == "" && !card.HasScreenshot && card.ToolName == "" && card.ToolResultSample == "" && card.FallbackSample == "" {
		for _, ev := range events {
			if tx := localPreviewSample(ev.Text, 2, 180); tx != "" {
				card.FallbackBadge = strings.ToUpper(strings.ReplaceAll(ev.Kind, "_", " "))
				card.FallbackSample = tx
				break
			}
		}
	}

	card.HasAny = card.PromptSample != "" || card.ThoughtSample != "" || card.HasScreenshot ||
		card.ToolName != "" || card.ToolResultSample != "" || card.FallbackSample != ""
	return card
}

func (s *Server) buildLocalListedRun(ctx context.Context, run RunRecord, now time.Time, includePreview bool) localListedRun {
	frames, _ := s.store.ListFrames(ctx, run.ID)
	events, _ := s.store.ListEvents(ctx, run.ID)
	st := computeLocalRunStats(run, frames, events, now)

	if run.Harness == "" && st.Harness != "" {
		run.Harness = st.Harness
	}
	if run.Model == "" && st.Model != "" {
		run.Model = st.Model
	}
	if run.Hostname == "" && st.Hostname != "" {
		run.Hostname = st.Hostname
	}
	label := strings.TrimSpace(run.RunName)
	if label == "" {
		label = contract.PromptTitle(run.Prompt)
	}
	if label == "" {
		label = "Run " + run.ID[:8]
	}

	var pv localPreviewCard
	if includePreview {
		pv = s.buildLocalPreviewCard(ctx, run, frames, events)
	}

	totTok := contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens)
	durLabel := contract.FormatStepDuration(st.DurationMS, !run.Finalized)
	shotCount := len(frames)
	if shotCount == 0 {
		shotCount = run.FrameCount
	}

	concise := ""
	if st.StepStatus == contract.StepStatusWaitingForUser && st.StepStatusDetail != "" {
		concise = localPreviewSample("Question: "+st.StepStatusDetail, 1, 120)
	}
	if concise == "" && pv.PromptSample != "" && !strings.EqualFold(strings.Join(strings.Fields(pv.PromptSample), " "), strings.Join(strings.Fields(label), " ")) {
		concise = localPreviewSample(pv.PromptSample, 1, 120)
	}
	if concise == "" && pv.FallbackSample != "" {
		concise = localPreviewSample(pv.FallbackSample, 1, 120)
	}

	launch := contract.BuildLaunchResumeLink(run.SessionID, run.ConversationID, run.ID, run.Harness, run.Hostname, true)
	return localListedRun{
		RunRecord:        run,
		Label:            label,
		Href:             "/s/" + run.ID,
		LaunchHref:       launch.Href,
		Launch:           launch,
		ConciseSummary:   concise,
		Preview:          pv,
		EntryCount:       st.EntryCount,
		ScreenshotCount:  shotCount,
		ErrorCount:       st.ErrorCount,
		ErrorSummary:     st.ErrorSummary,
		ErrorDetail:      st.ErrorDetail,
		TotalTokensVal:   totTok,
		TokenSummary:     contract.FormatTokenSummary(totTok),
		TokenDetail:      contract.FormatTokenBreakdown(run.InputTokens, run.CacheReadTokens, run.OutputTokens, totTok),
		DurationMS:       st.DurationMS,
		DurationLabel:    durLabel,
		LiveStartMS:      st.LiveStartMS,
		UpdatedAt:        st.UpdatedAt,
		UpdatedUnixNano:  st.UpdatedUnixNano,
		CompletedUnix:    st.CompletedUnixNano,
		StepStatus:       st.StepStatus,
		StepStatusLabel:  st.StepStatusLabel,
		StepStatusDetail: st.StepStatusDetail,
		StepStatusTitle:  localStepStatusTitle(st.StepStatus, st.StepStatusLabel, st.StepStatusDetail, durLabel),
		BackgroundBadge:  localBackgroundBadge(run),
	}
}

func groupLocalRunsIntoSessions(listed []localListedRun, query string, maxPreviewRuns int) []localListedSession {
	return groupLocalRunsIntoSessionsWithRoots(listed, nil, query, maxPreviewRuns)
}

func groupLocalRunsIntoSessionsWithRoots(listed []localListedRun, rootByRunID map[string]string, query string, maxPreviewRuns int) []localListedSession {
	if len(listed) == 0 {
		return nil
	}
	if rootByRunID == nil {
		raw := make([]RunRecord, len(listed))
		for i, lr := range listed {
			raw[i] = lr.RunRecord
		}
		rootByRunID = resolveRootSessionIDsCore(raw, nil, nil)
	}
	type bucket struct {
		sid  string
		runs []localListedRun
	}
	order := make([]string, 0)
	bySID := make(map[string]*bucket)
	for _, lr := range listed {
		sid := strings.TrimSpace(rootByRunID[lr.ID])
		if sid == "" {
			sid = effectiveLocalSessionID(lr.RunRecord)
		}
		b, ok := bySID[sid]
		if !ok {
			b = &bucket{sid: sid}
			bySID[sid] = b
			order = append(order, sid)
		}
		b.runs = append(b.runs, lr)
	}

	sessions := make([]localListedSession, 0, len(order))
	for _, sid := range order {
		b := bySID[sid]
		// Order runs chronologically inside each session.
		sort.SliceStable(b.runs, func(i, j int) bool {
			if b.runs[i].CreatedUnix != b.runs[j].CreatedUnix {
				return b.runs[i].CreatedUnix < b.runs[j].CreatedUnix
			}
			return b.runs[i].ID < b.runs[j].ID
		})
		sessions = append(sessions, buildLocalListedSession(sid, b.runs, query, maxPreviewRuns))
	}

	// Sort sessions newest-updated first (running sessions naturally bubble up via latest activity).
	sort.SliceStable(sessions, func(i, j int) bool {
		if sessions[i].UpdatedUnix != sessions[j].UpdatedUnix {
			return sessions[i].UpdatedUnix > sessions[j].UpdatedUnix
		}
		return sessions[i].SessionID > sessions[j].SessionID
	})
	return sessions
}

func buildLocalListedSession(sid string, runs []localListedRun, query string, maxPreviewRuns int) localListedSession {
	var (
		title              string
		convID             string
		hostname           string
		harness            string
		model              string
		gitRepo            string
		gitBranch          string
		workspace          string
		agentSet           = map[string]bool{}
		agentNames         []string
		fgCount            int
		bgCount            int
		totalSteps         int
		totalShots         int
		totalErrors        int
		inTok, outTok      int64
		cacheTok, totTok   int64
		totalDurMS         int64
		liveStartMS        int64
		running            bool
		killed             bool
		killedFg           bool
		killedBg           bool
		hasWaitingActiveFg bool
		hasWaitingActiveBg bool
		hasRunningActiveFg bool
		hasErrorStatus     bool
		hasQuota           bool
		hasStopped         bool
		latestFgStatus     string
		createdAt          string
		updatedAt          string
		updatedUnix        int64
		latestRunID        string
		latestRunHref      string
		latestFgRunID      string
		latestFgRunHref    string
		latestFgRun        *localListedRun
		fgTitle            string
		bgTitle            string
		fgConvID           string
		bgConvID           string
		sessionHit         *localSearchHit
	)

	mini := make([]localSessionRunMini, 0, len(runs))
	for _, r := range runs {
		if st := strings.TrimSpace(r.SessionTitle); st != "" {
			if !r.IsBackground {
				fgTitle = st
			} else if bgTitle == "" {
				bgTitle = st
			}
		}
		if cid := strings.TrimSpace(r.ConversationID); cid != "" {
			if !r.IsBackground && fgConvID == "" {
				fgConvID = cid
			} else if r.IsBackground && bgConvID == "" {
				bgConvID = cid
			}
		}
		if hostname == "" && r.Hostname != "" {
			hostname = r.Hostname
		}
		if r.Harness != "" && (harness == "" || !r.IsBackground) {
			harness = r.Harness
		}
		if r.Model != "" && (model == "" || !r.IsBackground) {
			model = r.Model
		}
		if gitRepo == "" && r.GitRepo != "" {
			gitRepo = r.GitRepo
		}
		if gitBranch == "" && r.GitBranch != "" {
			gitBranch = r.GitBranch
		}
		if workspace == "" && r.Workspace != "" {
			workspace = r.Workspace
		}
		if r.AgentName != "" && !agentSet[r.AgentName] {
			agentSet[r.AgentName] = true
			agentNames = append(agentNames, r.AgentName)
		}
		if r.IsBackground {
			bgCount++
		} else {
			fgCount++
		}
		totalSteps += r.EntryCount
		totalShots += r.ScreenshotCount
		totalErrors += r.ErrorCount
		inTok += r.InputTokens
		outTok += r.OutputTokens
		cacheTok += r.CacheReadTokens
		totTok += r.TotalTokensVal
		totalDurMS += r.DurationMS
		if !r.Finalized {
			running = true
			if r.LiveStartMS > 0 && (liveStartMS == 0 || r.LiveStartMS < liveStartMS) {
				liveStartMS = r.LiveStartMS
			}
			if r.StepStatus == contract.StepStatusWaitingForUser {
				if r.IsBackground {
					hasWaitingActiveBg = true
				} else {
					hasWaitingActiveFg = true
				}
			} else if !r.IsBackground && r.StepStatus == contract.StepStatusRunning {
				hasRunningActiveFg = true
			}
		}
		if r.Killed {
			if r.IsBackground {
				killedBg = true
			} else {
				killedFg = true
			}
		}
		if createdAt == "" {
			createdAt = r.CreatedAt
		}
		if r.UpdatedUnixNano >= updatedUnix {
			updatedUnix = r.UpdatedUnixNano
			updatedAt = r.UpdatedAt
		}
		cleanHref := "/s/" + r.ID
		latestRunID = r.ID
		latestRunHref = cleanHref
		if !r.IsBackground {
			latestFgRunID = r.ID
			latestFgRunHref = cleanHref
			cp := r
			latestFgRun = &cp
		}
		href := cleanHref
		if query != "" {
			href += "?" + url.Values{"q": {query}}.Encode()
		}
		if r.SearchHit != nil {
			hitCopy := *r.SearchHit
			hitCopy.RunID = r.ID
			hitCopy.RunLabel = r.Label
			hitCopy.RunHref = href
			sessionHit = &hitCopy
		}
		mini = append(mini, localSessionRunMini{
			ID:              r.ID,
			Href:            href,
			CleanHref:       cleanHref,
			Label:           r.Label,
			IsBackground:    r.IsBackground,
			BackgroundBadge: r.BackgroundBadge,
			AgentName:       r.AgentName,
			AgentRole:       r.AgentRole,
			Killed:          r.Killed,
			Finalized:       r.Finalized,
			Status:          r.StepStatus,
			StatusLabel:     r.StepStatusLabel,
			DurationLabel:   r.DurationLabel,
			StepCount:       r.EntryCount,
			ErrorCount:      r.ErrorCount,
			CreatedAt:       r.CreatedAt,
			SearchHit:       r.SearchHit,
		})
	}

	killed = killedFg || (fgCount == 0 && killedBg)
	if latestFgRunID != "" {
		latestRunID = latestFgRunID
		latestRunHref = latestFgRunHref
	}
	title = firstNonEmpty(fgTitle, bgTitle)
	convID = firstNonEmpty(fgConvID, bgConvID)

	for _, r := range runs {
		if !r.IsBackground || fgCount == 0 {
			latestFgStatus = r.StepStatus
			switch r.StepStatus {
			case contract.StepStatusError:
				hasErrorStatus = true
			case contract.StepStatusQuotaExceeded:
				hasQuota = true
			case contract.StepStatusStoppedByUser:
				hasStopped = true
			}
		}
	}

	if title == "" {
		for _, r := range runs {
			if !r.IsBackground && r.Label != "" {
				title = r.Label
				break
			}
		}
	}
	if title == "" && len(runs) > 0 {
		title = runs[0].Label
	}
	if title == "" {
		title = sid
	}

	sessStatus := contract.StepStatusCompleted
	sessLabel := "Completed"
	sessClass := "is-completed"
	switch {
	case hasWaitingActiveFg || (hasWaitingActiveBg && !hasRunningActiveFg):
		sessStatus = contract.StepStatusWaitingForUser
		sessLabel = "Waiting for user"
		sessClass = "is-waiting"
	case running:
		sessStatus = contract.StepStatusRunning
		sessLabel = "Running"
		sessClass = "is-running"
	case killed:
		sessStatus = "killed"
		sessLabel = "Killed"
		sessClass = "is-killed"
	case latestFgStatus == contract.StepStatusWaitingForUser:
		sessStatus = contract.StepStatusWaitingForUser
		sessLabel = "Waiting for user"
		sessClass = "is-waiting"
	case hasErrorStatus:
		sessStatus = contract.StepStatusError
		sessLabel = "Error"
		sessClass = "is-error"
	case hasQuota:
		sessStatus = contract.StepStatusQuotaExceeded
		sessLabel = "Quota exceeded"
		sessClass = "is-quota"
	case hasStopped:
		sessStatus = contract.StepStatusStoppedByUser
		sessLabel = "Stopped by user"
		sessClass = "is-stopped"
	}

	hidden := 0
	shown := mini
	if maxPreviewRuns > 0 && len(mini) > maxPreviewRuns {
		hidden = len(mini) - maxPreviewRuns
		shown = mini[len(mini)-maxPreviewRuns:]
	}

	sessHref := "/app/sessions/" + url.PathEscape(sid)
	runsFilterHref := "/app/runs?session_id=" + url.QueryEscape(sid)
	if latestRunHref == "" {
		latestRunHref = sessHref
	}
	launch := contract.BuildLaunchResumeLink(sid, convID, latestRunID, harness, hostname, true)
	var (
		commitReady       bool
		commitBranch      string
		commitActions     contract.CommitActionLinks
		commitActionsHTML template.HTML
	)
	if !running && latestFgRun != nil && latestFgRun.CommitReady && latestFgRun.Finalized && runStatusAllowsCommitReady(latestFgRun.StepStatus, latestFgRun.Killed) {
		commitBranch = firstNonEmpty(effectiveCommitBranch(latestFgRun.RunRecord), gitBranch)
		commitActions = contract.BuildCommitActionLinks(true, sid, latestFgRun.ID, harness, hostname, contract.CleanLocalWorkspacePath(workspace), commitBranch, true)
		if commitActions.Ready {
			commitReady = true
			commitActionsHTML = viewer.RenderCommitReadyMenuHTML(commitActions, "btn-xs")
		}
	}
	return localListedSession{
		SessionID:         sid,
		ConversationID:    convID,
		HasDistinctConv:   convID != "" && convID != sid,
		Title:             title,
		Href:              sessHref,
		RunsFilterHref:    runsFilterHref,
		LatestRunHref:     latestRunHref,
		LaunchHref:        launch.Href,
		Launch:            launch,
		CommitReady:       commitReady,
		CommitBranch:      commitBranch,
		CommitActions:     commitActions,
		CommitActionsHTML: commitActionsHTML,
		LatestFgRunID:     latestFgRunID,
		Hostname:        hostname,
		Harness:         harness,
		Model:           model,
		GitRepo:         gitRepo,
		GitBranch:       gitBranch,
		RepoLabel:       formatLocalRepoBranch(gitRepo, gitBranch),
		Workspace:       workspace,
		AgentNames:      agentNames,
		RunCount:        len(runs),
		ForegroundCount: fgCount,
		BackgroundCount: bgCount,
		StepCount:       totalSteps,
		ScreenshotCount: totalShots,
		ErrorCount:      totalErrors,
		ErrorSummary:    contract.FormatErrorCount(totalErrors),
		TotalTokens:     totTok,
		TokenSummary:    contract.FormatTokenSummary(totTok),
		TokenDetail:     contract.FormatTokenBreakdown(inTok, cacheTok, outTok, totTok),
		DurationMS:      totalDurMS,
		DurationLabel:   contract.FormatStepDuration(totalDurMS, running),
		LiveStartMS:     liveStartMS,
		Running:         running,
		Killed:          killed,
		Status:          sessStatus,
		StatusLabel:     sessLabel,
		StatusClass:     sessClass,
		CreatedAt:       createdAt,
		UpdatedAt:       updatedAt,
		UpdatedUnix:     updatedUnix,
		PreviewRuns:     shown,
		HiddenRunCount:  hidden,
		SearchHit:       sessionHit,
	}
}

func (s *Server) handleSessionsPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	s.maybeReapStale(r.Context())
	// Support legacy /?session=<id> deep links by redirecting to /app/sessions/<id>.
	if r.URL.Path == "/" {
		if legacySess := strings.TrimSpace(r.URL.Query().Get("session")); legacySess != "" {
			http.Redirect(w, r, "/app/sessions/"+url.PathEscape(legacySess), http.StatusFound)
			return
		}
	}
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	scope := q.Get("in")
	if scope != "prompts" {
		scope = ""
	}
	harness := strings.TrimSpace(q.Get("harness"))
	model := strings.TrimSpace(q.Get("model"))
	hostname := strings.TrimSpace(q.Get("hostname"))
	rawStatus := strings.ToLower(strings.TrimSpace(q.Get("status")))
	statusFilter := normalizeLocalStatusFilter(rawStatus)
	if rawStatus == "killed" {
		statusFilter = "killed"
	}

	page := parseLocalPosInt(q.Get("page"), 1, 1, 1000)
	pageSize := parseLocalPosInt(q.Get("limit"), 30, 1, 100)

	runs, err := s.store.ListRuns(r.Context(), ListFilter{
		Harness: harness,
		Model:   model,
		Limit:   3000,
	})
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rootByRunID := s.store.ResolveRootSessionIDs(r.Context(), runs)
	var hitMap map[string]*localSearchHit
	if query != "" {
		runs, hitMap = s.store.SearchRunsWithHits(r.Context(), runs, query, scope)
	}
	now := time.Now().UTC()
	listed := make([]localListedRun, 0, len(runs))
	for _, run := range runs {
		lr := s.buildLocalListedRun(r.Context(), run, now, false)
		if hostname != "" && !strings.EqualFold(lr.Hostname, hostname) {
			continue
		}
		if hitMap != nil {
			lr.SearchHit = hitMap[run.ID]
		}
		listed = append(listed, lr)
	}

	allSessions := groupLocalRunsIntoSessionsWithRoots(listed, rootByRunID, query, 5)
	sessions := make([]localListedSession, 0, len(allSessions))
	for _, sess := range allSessions {
		if statusFilter != "" && sess.Status != statusFilter {
			continue
		}
		sessions = append(sessions, sess)
	}

	totalSessions := len(sessions)
	totalPages := (totalSessions + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
	}
	startIdx := (page - 1) * pageSize
	endIdx := startIdx + pageSize
	if startIdx > totalSessions {
		startIdx = totalSessions
	}
	if endIdx > totalSessions {
		endIdx = totalSessions
	}
	pagedSessions := sessions[startIdx:endIdx]
	if len(pagedSessions) > 0 && query != "" {
		sids := make([]string, 0, len(pagedSessions))
		for _, ps := range pagedSessions {
			if ps.CommitReady && ps.SessionID != "" {
				sids = append(sids, ps.SessionID)
			}
		}
		if len(sids) > 0 {
			latestFgBySess := s.store.LatestForegroundRunIDs(r.Context(), sids)
			for i := range pagedSessions {
				if !pagedSessions[i].CommitReady {
					continue
				}
				if latestID := latestFgBySess[pagedSessions[i].SessionID]; latestID != "" && latestID != pagedSessions[i].LatestFgRunID {
					pagedSessions[i].CommitReady = false
					pagedSessions[i].CommitBranch = ""
					pagedSessions[i].CommitActions = contract.CommitActionLinks{}
					pagedSessions[i].CommitActionsHTML = ""
				}
			}
		}
	}
	rangeStart, rangeEnd := 0, 0
	if len(pagedSessions) > 0 {
		rangeStart = startIdx + 1
		rangeEnd = endIdx
	}

	if wantsJSONAccept(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"sessions":    pagedSessions,
			"count":       len(pagedSessions),
			"total":       totalSessions,
			"page":        page,
			"page_size":   pageSize,
			"total_pages": totalPages,
			"has_prev":    page > 1,
			"has_next":    page < totalPages,
		})
		return
	}

	harnesses, models, hostnames := s.store.ListDistinctFilterOptions(r.Context())
	harnesses = ensureLocalOption(harnesses, harness)
	models = ensureLocalOption(models, model)
	hostnames = ensureLocalOption(hostnames, hostname)

	filter := localSessionsFilter{
		Query:    query,
		Scope:    scope,
		Harness:  harness,
		Model:    model,
		Hostname: hostname,
		Status:   statusFilter,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = localSessionsTmpl.Execute(w, map[string]any{
		"Query":     query,
		"Scope":     scope,
		"Harness":   harness,
		"Model":     model,
		"Hostname":  hostname,
		"Status":     statusFilter,
		"Sessions":   pagedSessions,
		"Total":      totalSessions,
		"Page":       page,
		"PageSize":   pageSize,
		"TotalPages": totalPages,
		"HasPrev":    page > 1,
		"HasNext":    page < totalPages,
		"PrevPage":   page - 1,
		"NextPage":   page + 1,
		"RangeStart": rangeStart,
		"RangeEnd":   rangeEnd,
		"Harnesses":  harnesses,
		"Models":    models,
		"Hostnames": hostnames,
		"Filter":    filter,
		"Header":    s.localPageHeader(r.Context(), "sessions"),
	})
}

func (s *Server) handleSessionDetailPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	sid := strings.TrimSpace(r.PathValue("id"))
	if sid == "" || len(sid) > 256 {
		http.NotFound(w, r)
		return
	}
	runs, err := s.store.ListRunsBySession(r.Context(), sid)
	if errors.Is(err, ErrNotFound) || len(runs) == 0 {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	query := strings.TrimSpace(r.URL.Query().Get("q"))
	var hitMap map[string]*localSearchHit
	if query != "" {
		_, hitMap = s.store.SearchRunsWithHits(r.Context(), runs, query, "")
	}

	now := time.Now().UTC()
	listed := make([]localListedRun, len(runs))
	for i, run := range runs {
		listed[i] = s.buildLocalListedRun(r.Context(), run, now, true)
		if hitMap != nil {
			listed[i].SearchHit = hitMap[run.ID]
		}
	}
	canonSID := canonicalSessionIDForRuns(sid, runs)
	session := buildLocalListedSession(canonSID, listed, query, 0)
	for i := range listed {
		conv := firstNonEmpty(listed[i].ConversationID, session.ConversationID)
		har := firstNonEmpty(listed[i].Harness, session.Harness)
		host := firstNonEmpty(listed[i].Hostname, session.Hostname)
		ll := contract.BuildLaunchResumeLink(listed[i].SessionID, conv, listed[i].ID, har, host, true)
		listed[i].Launch = ll
		listed[i].LaunchHref = ll.Href
		if session.CommitReady && listed[i].ID == session.LatestFgRunID {
			branch := firstNonEmpty(effectiveCommitBranch(listed[i].RunRecord), session.CommitBranch)
			ws := contract.CleanLocalWorkspacePath(firstNonEmpty(listed[i].Workspace, session.Workspace))
			ca := contract.BuildCommitActionLinks(true, firstNonEmpty(listed[i].SessionID, session.SessionID), listed[i].ID, har, host, ws, branch, true)
			if ca.Ready {
				listed[i].CommitReady = true
				listed[i].CommitBranch = branch
				listed[i].CommitActions = ca
				listed[i].CommitActionsHTML = viewer.RenderCommitReadyMenuHTML(ca, "btn-xs")
			}
		} else {
			listed[i].CommitReady = false
			listed[i].CommitBranch = ""
		}
	}
	// Sort runs latest-first on the specific session detail view (JSON + HTML).
	slices.Reverse(session.PreviewRuns)
	sort.SliceStable(listed, func(i, j int) bool {
		if listed[i].CreatedUnix != listed[j].CreatedUnix {
			return listed[i].CreatedUnix > listed[j].CreatedUnix
		}
		return listed[i].ID > listed[j].ID
	})
	if wantsJSONAccept(r) {
		writeJSON(w, http.StatusOK, session)
		return
	}

	localAgentInstr := viewer.LocalReplayAgentInstructions(strings.TrimRight(s.baseURL(r), "/")+"/mcp", "session", session.SessionID)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = localSessionDetailTmpl.Execute(w, map[string]any{
		"Session":        session,
		"Runs":           listed,
		"Query":          query,
		"SessionsFilter": localSessionsFilter{},
		"RunsFilter":     localRunsFilter{},
		"Header":         s.localPageHeader(r.Context(), "sessions"),
		"AgentMeta":      template.HTML(viewer.AgentMCPMetaTag(localAgentInstr)),
		"AgentHint":      template.HTML(viewer.AgentMCPHiddenBlock(localAgentInstr)),
	})
}

func (s *Server) handleRunsPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	s.maybeReapStale(r.Context())
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	scope := q.Get("in")
	if scope != "prompts" {
		scope = ""
	}
	kind := normalizeLocalRunKind(q.Get("kind"), q.Get("background"))
	sessionID := strings.TrimSpace(q.Get("session_id"))
	harness := strings.TrimSpace(q.Get("harness"))
	model := strings.TrimSpace(q.Get("model"))
	hostname := strings.TrimSpace(q.Get("hostname"))
	statusFilter := normalizeLocalStatusFilter(q.Get("status"))
	sortBy, sortDir := normalizeLocalSort(q.Get("sort"), q.Get("dir"))
	layout := normalizeLocalLayout(q.Get("layout"))
	hasShots := parseLocalBool(q.Get("has_screenshots")) || parseLocalBool(q.Get("with_screenshots"))
	hasErrors := parseLocalBool(q.Get("has_errors")) || parseLocalBool(q.Get("with_errors")) || parseLocalBool(q.Get("errors"))

	page := parseLocalPosInt(q.Get("page"), 1, 1, 1000)
	pageSize := parseLocalPosInt(q.Get("limit"), 50, 1, 200)

	runs, err := s.store.ListRuns(r.Context(), ListFilter{
		Harness:   harness,
		Model:     model,
		SessionID: sessionID,
		HasShots:  hasShots,
		Limit:     3000,
	})
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var hitMap map[string]*localSearchHit
	if query != "" {
		runs, hitMap = s.store.SearchRunsWithHits(r.Context(), runs, query, scope)
	}

	now := time.Now().UTC()
	includePreview := layout != "list"
	filtered := make([]localListedRun, 0, len(runs))
	for _, run := range runs {
		if kind == "prompts" && run.IsBackground {
			continue
		}
		if kind == "background" && !run.IsBackground {
			continue
		}
		lr := s.buildLocalListedRun(r.Context(), run, now, includePreview)
		if hitMap != nil {
			lr.SearchHit = hitMap[run.ID]
		}
		if hostname != "" && !strings.EqualFold(lr.Hostname, hostname) {
			continue
		}
		if statusFilter != "" && lr.StepStatus != statusFilter {
			continue
		}
		if hasErrors && lr.ErrorCount <= 0 {
			continue
		}
		if hasShots && lr.ScreenshotCount <= 0 && !lr.Preview.HasScreenshot {
			continue
		}
		filtered = append(filtered, lr)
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
			c = cmpInt64(a.UpdatedUnixNano, b.UpdatedUnixNano)
		case "completed":
			if a.Finalized != b.Finalized {
				return a.Finalized
			}
			c = cmpInt64(a.CompletedUnix, b.CompletedUnix)
		case "duration":
			c = cmpInt64(a.DurationMS, b.DurationMS)
		case "tokens":
			c = cmpInt64(a.TotalTokensVal, b.TotalTokensVal)
		case "steps", "moments":
			c = cmpInt64(int64(a.EntryCount), int64(b.EntryCount))
		case "errors":
			c = cmpInt64(int64(a.ErrorCount), int64(b.ErrorCount))
		case "screenshots":
			c = cmpInt64(int64(a.ScreenshotCount), int64(b.ScreenshotCount))
		default:
			c = cmpInt64(a.CreatedUnix, b.CreatedUnix)
		}
		if c != 0 {
			return c < 0
		}
		return a.ID > b.ID
	})

	totalRuns := len(filtered)
	totalPages := (totalRuns + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
	}
	startIdx := (page - 1) * pageSize
	endIdx := startIdx + pageSize
	if startIdx > totalRuns {
		startIdx = totalRuns
	}
	if endIdx > totalRuns {
		endIdx = totalRuns
	}
	pagedRuns := filtered[startIdx:endIdx]
	if len(pagedRuns) > 0 {
		sids := make([]string, 0, len(pagedRuns))
		seenSID := map[string]bool{}
		for _, pr := range pagedRuns {
			if sid := strings.TrimSpace(pr.SessionID); sid != "" && !seenSID[sid] {
				seenSID[sid] = true
				sids = append(sids, sid)
			}
		}
		latestFgBySess := s.store.LatestForegroundRunIDs(r.Context(), sids)
		sizeClass := "btn-xs"
		if layout == "list" {
			sizeClass = "btn-2xs"
		}
		for i := range pagedRuns {
			pr := &pagedRuns[i]
			sid := strings.TrimSpace(pr.SessionID)
			ready := pr.CommitReady && !pr.IsBackground && pr.Finalized && runStatusAllowsCommitReady(pr.StepStatus, pr.Killed) &&
				(sid == "" || latestFgBySess[sid] == pr.ID)
			if ready {
				branch := effectiveCommitBranch(pr.RunRecord)
				ca := contract.BuildCommitActionLinks(true, sid, pr.ID, pr.Harness, pr.Hostname, contract.CleanLocalWorkspacePath(pr.Workspace), branch, true)
				if ca.Ready {
					pr.CommitBranch = branch
					pr.CommitActions = ca
					pr.CommitActionsHTML = viewer.RenderCommitReadyMenuHTML(ca, sizeClass)
					continue
				}
			}
			pr.CommitReady = false
			pr.CommitBranch = ""
		}
	}
	rangeStart, rangeEnd := 0, 0
	if len(pagedRuns) > 0 {
		rangeStart = startIdx + 1
		rangeEnd = endIdx
	}

	if wantsJSONAccept(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"runs":        pagedRuns,
			"count":       len(pagedRuns),
			"total":       totalRuns,
			"page":        page,
			"page_size":   pageSize,
			"total_pages": totalPages,
			"has_prev":    page > 1,
			"has_next":    page < totalPages,
		})
		return
	}

	harnesses, models, hostnames := s.store.ListDistinctFilterOptions(r.Context())
	harnesses = ensureLocalOption(harnesses, harness)
	models = ensureLocalOption(models, model)
	hostnames = ensureLocalOption(hostnames, hostname)

	filter := localRunsFilter{
		Query:          query,
		Scope:          scope,
		Kind:           kind,
		SessionID:      sessionID,
		Harness:        harness,
		Model:          model,
		Hostname:       hostname,
		Status:         statusFilter,
		Sort:           sortBy,
		Dir:            sortDir,
		Layout:         layout,
		HasScreenshots: hasShots,
		HasErrors:      hasErrors,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = localRunsTmpl.Execute(w, map[string]any{
		"Query":          query,
		"Scope":          scope,
		"Kind":           kind,
		"SessionID":      sessionID,
		"Harness":        harness,
		"Model":          model,
		"Hostname":       hostname,
		"Status":         statusFilter,
		"Sort":           sortBy,
		"SortDir":        sortDir,
		"Layout":         layout,
		"HasScreenshots": hasShots,
		"HasErrors":      hasErrors,
		"Runs":           pagedRuns,
		"Total":          totalRuns,
		"Page":           page,
		"PageSize":       pageSize,
		"TotalPages":     totalPages,
		"HasPrev":        page > 1,
		"HasNext":        page < totalPages,
		"PrevPage":       page - 1,
		"NextPage":       page + 1,
		"RangeStart":     rangeStart,
		"RangeEnd":       rangeEnd,
		"Harnesses":      harnesses,
		"Models":         models,
		"Hostnames":      hostnames,
		"Filter":         filter,
		"Header":         s.localPageHeader(r.Context(), "runs"),
	})
}

func safeLocalReturnTo(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\\\r\n") {
		return fallback
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" {
		return fallback
	}
	var safePath string
	switch u.Path {
	case "/":
		safePath = "/"
	case "/app":
		safePath = "/app"
	case "/app/dashboard":
		safePath = "/app/dashboard"
	case "/app/sessions":
		safePath = "/app/sessions"
	case "/app/runs":
		safePath = "/app/runs"
	case "/app/steps":
		safePath = "/app/steps"
	default:
		return fallback
	}
	if u.RawQuery == "" {
		return safePath
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return safePath
	}
	if enc := q.Encode(); enc != "" {
		return safePath + "?" + enc
	}
	return safePath
}

func (s *Server) handlePostDeleteRuns(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	_ = r.ParseForm()
	ids := r.Form["id"]
	deleted := 0
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if contract.ValidRunID(id) {
			if err := s.store.DeleteRun(r.Context(), id); err == nil {
				deleted++
			}
		}
	}
	if deleted > 0 {
		s.hub.notify()
	}
	http.Redirect(w, r, safeLocalReturnTo(r.FormValue("return_to"), "/app/runs"), http.StatusSeeOther)
}

func (s *Server) handlePostDeleteSessions(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	_ = r.ParseForm()
	ids := r.Form["id"]
	deleted := 0
	for _, sid := range ids {
		sid = strings.TrimSpace(sid)
		if sid != "" {
			if n, err := s.store.DeleteSession(r.Context(), sid); err == nil && n > 0 {
				deleted += n
			}
		}
	}
	if deleted > 0 {
		s.hub.notify()
	}
	ret := safeLocalReturnTo(r.FormValue("return_to"), "/app/sessions")
	// If we just deleted the session we were viewing on /app/sessions/{id}, go back to /app/sessions.
	if strings.HasPrefix(ret, "/app/sessions/") {
		ret = "/app/sessions"
	}
	http.Redirect(w, r, ret, http.StatusSeeOther)
}

func formatLocalRepoBranch(repo, branch string) string {
	repo = strings.TrimSpace(repo)
	branch = strings.TrimSpace(branch)
	switch {
	case repo != "" && branch != "":
		return repo + "@" + branch
	case repo != "":
		return repo
	default:
		return branch
	}
}

func normalizeLocalStatusFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case contract.StepStatusRunning, "live":
		return contract.StepStatusRunning
	case contract.StepStatusWaitingForUser, "waiting", "question", "ask_user":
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

func normalizeLocalRunKind(rawKind, rawBg string) string {
	switch strings.ToLower(strings.TrimSpace(rawKind)) {
	case "prompts", "prompt", "foreground", "fg":
		return "prompts"
	case "background", "bg", "subagents":
		return "background"
	}
	if parseLocalBool(rawBg) {
		return "background"
	}
	return ""
}

func normalizeLocalSort(rawSort, rawDir string) (string, string) {
	sortBy := "created"
	switch strings.ToLower(strings.TrimSpace(rawSort)) {
	case "updated", "updated_at":
		sortBy = "updated"
	case "completed", "completed_at", "finalized":
		sortBy = "completed"
	case "duration", "runtime":
		sortBy = "duration"
	case "tokens", "token_count":
		sortBy = "tokens"
	case "steps", "moments":
		sortBy = "steps"
	case "errors", "error_count":
		sortBy = "errors"
	case "screenshots", "frames":
		sortBy = "screenshots"
	}
	dir := "desc"
	if strings.EqualFold(strings.TrimSpace(rawDir), "asc") {
		dir = "asc"
	}
	return sortBy, dir
}

func normalizeLocalLayout(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "list", "table", "compact":
		return "list"
	default:
		return ""
	}
}

func parseLocalBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func ensureLocalOption(options []string, active string) []string {
	active = strings.TrimSpace(active)
	if active == "" {
		return options
	}
	for _, opt := range options {
		if strings.EqualFold(opt, active) {
			return options
		}
	}
	return append([]string{active}, options...)
}

func localStatusClass(status string) string {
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

func localStatusIcon(status string) template.HTML {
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

func localErrorIcon() template.HTML {
	return `<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M8 4.85v3.6" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/><circle cx="8" cy="11.15" r="0.85" fill="currentColor"/></svg>`
}

func localLaunchResumeIcon() template.HTML {
	return `<svg class="launch-resume-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5 3.6L12.4 8 5 12.4V3.6Z" fill="currentColor"/></svg>`
}

func localStepStatusTitle(status, label, detail, durLabel string) string {
	switch status {
	case contract.StepStatusRunning:
		return "Run is active — comments inside will cause the agent to react"
	case contract.StepStatusWaitingForUser:
		if detail != "" {
			return "Waiting for user: " + detail
		}
		return "Agent is waiting for your answer"
	case contract.StepStatusError:
		if detail != "" {
			return label + ": " + detail
		}
		return "Run ended with an error"
	default:
		if durLabel != "" {
			return label + " in " + durLabel
		}
		return label
	}
}

var localPageFuncs = template.FuncMap{
	"eqFold":             strings.EqualFold,
	"hlText":             highlightLocalInline,
	"stepStatusClass":    localStatusClass,
	"stepStatusIcon":     localStatusIcon,
	"stepErrorIcon":      localErrorIcon,
	"launchResumeIcon":   localLaunchResumeIcon,
	"previewPromptBadge": localPreviewPromptBadge,
	"repoLabel":          formatLocalRepoBranch,
	"runCountLabel": func(n int) string {
		if n == 1 {
			return "1 run"
		}
		return strconv.Itoa(n) + " runs"
	},
	"momentCountLabel": func(n int) string {
		if n == 1 {
			return "1 step"
		}
		return strconv.Itoa(n) + " steps"
	},
	"statusDisplay": func(st string) string {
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
		case "killed":
			return "Killed"
		default:
			return st
		}
	},
	"stepHref": func(base, query string) string {
		if query == "" {
			return base
		}
		return base + "?" + url.Values{"q": {query}}.Encode()
	},
	"snippetShort": func(s string) string {
		r := []rune(strings.TrimSpace(s))
		if len(r) > 36 {
			return string(r[:36]) + "…"
		}
		return string(r)
	},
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
			if parsed, err := time.Parse(layout, s); err == nil {
				return parsed.UTC().Format("2 Jan 2006, 15:04")
			}
		}
		return s
	},
}

var localSessionsTmpl = template.Must(template.New("local_sessions").Funcs(localPageFuncs).Parse(
	strings.Replace(strings.Replace(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Sessions · 23step</title>
__LOCAL_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
<section class="card steps-toolbar">
<div class="steps-toolbar-top">
<div class="steps-heading-group">
<div class="steps-heading"><h1>Sessions</h1>{{if gt .Total 0}}<span class="count-pill">{{.Total}}</span>{{end}}</div>
<div class="steps-scope-row"><span class="steps-scope-desc">Local agent conversations grouping multi-turn prompts, subagents, and background tasks</span></div>
</div>
</div>
<form id="sessions-filter-form" class="steps-search" method="GET" action="/app/sessions" role="search">
<div class="steps-search-row">
<div class="search-combo">
<svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
<input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search sessions, prompts, tools, thoughts…" autocomplete="off" aria-label="Search sessions">
<select class="input-scope" name="in" aria-label="Search in"><option value=""{{if not .Scope}} selected{{end}}>in: Everything</option><option value="prompts"{{if eq .Scope "prompts"}} selected{{end}}>in: Prompts only</option></select>
<button type="submit" class="btn-search-go">Search</button>
</div>
{{if .Filter.HasActiveFilters}}<div class="steps-quick-toggles"><a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a></div>{{end}}
</div>
<div class="steps-facets-row">
<label class="facet-pill{{if .Status}} is-active{{end}}"><span class="facet-kicker">Status</span><select class="input-status" name="status" data-autosubmit="1" aria-label="Status"><option value=""{{if not .Status}} selected{{end}}>Any status</option><option value="running"{{if eq .Status "running"}} selected{{end}}>Running (live)</option><option value="waiting_for_user"{{if eq .Status "waiting_for_user"}} selected{{end}}>Waiting for user</option><option value="killed"{{if eq .Status "killed"}} selected{{end}}>Killed</option><option value="completed"{{if eq .Status "completed"}} selected{{end}}>Completed</option><option value="error"{{if eq .Status "error"}} selected{{end}}>Error / failed</option><option value="stopped_by_user"{{if eq .Status "stopped_by_user"}} selected{{end}}>Stopped by user</option></select></label>
<label class="facet-pill{{if .Harness}} is-active{{end}}"><span class="facet-kicker">Harness</span><select class="input-harness" name="harness" data-autosubmit="1" aria-label="Harness"><option value=""{{if not .Harness}} selected{{end}}>All harnesses</option>{{range .Harnesses}}<option value="{{.}}"{{if eqFold $.Harness .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Model}} is-active{{end}}"><span class="facet-kicker">Model</span><select class="input-model" name="model" data-autosubmit="1" aria-label="Model"><option value=""{{if not .Model}} selected{{end}}>All models</option>{{range .Models}}<option value="{{.}}"{{if eqFold $.Model .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Hostname}} is-active{{end}}"><span class="facet-kicker">Host</span><select class="input-hostname" name="hostname" data-autosubmit="1" aria-label="Hostname"><option value=""{{if not .Hostname}} selected{{end}}>All hosts</option>{{range .Hostnames}}<option value="{{.}}"{{if eqFold $.Hostname .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
</div>
</form>
{{if .Filter.HasActiveFilters}}<div class="active-filter-strip"><p class="search-summary muted">{{if gt .Total 0}}{{.Total}} {{if eq .Total 1}}session{{else}}sessions{{end}}{{else}}No sessions{{end}}{{if .Query}} matching <b>{{.Query}}</b>{{end}}</p><div class="active-filter-pills">{{if .Query}}<a class="active-pill" href="{{.Filter.WithoutQuery}}"><span>Query: {{.Query}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Status}}<a class="active-pill" href="{{.Filter.WithStatus .Status}}"><span>Status: {{statusDisplay .Status}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Harness}}<a class="active-pill" href="{{.Filter.WithHarness .Harness}}"><span>Harness: {{.Harness}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Model}}<a class="active-pill" href="{{.Filter.WithModel .Model}}"><span>Model: {{.Model}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Hostname}}<a class="active-pill" href="{{.Filter.WithHostname .Hostname}}"><span>Host: {{.Hostname}}</span><i aria-hidden="true">×</i></a>{{end}}</div></div>{{end}}
</section>
{{if not .Sessions}}<section class="card empty"><svg viewBox="0 0 32 32" aria-hidden="true"><rect x="4" y="6" width="24" height="16" rx="3" fill="none" stroke="currentColor" stroke-width="2"/><circle cx="11" cy="14" r="2" fill="currentColor"/></svg>{{if .Filter.HasActiveFilters}}<h2>No matching sessions</h2><p class="muted">Try relaxing one of the active filters or <a href="{{.Filter.Clear}}">clearing all filters</a>.</p>{{else}}<h2>No sessions yet</h2><p class="muted">When an agent records local traces or screenshots, its session appears here.</p>{{end}}</section>{{else}}
<form id="bulk-delete" method="POST" action="/app/sessions/delete" class="bulk-bar" data-selected="false" data-bulk-noun="session"><input type="hidden" name="return_to" value="{{.Filter.Href}}"><div class="bulk-bar-left"><button id="bulk-toggle-all" class="ghost btn-xs bulk-select-btn" type="button">Select all</button><span class="bulk-hint" data-bulk-status>Select sessions to delete in bulk</span></div><button class="bad bulk-btn" type="submit" disabled><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete selected</span></button></form>
{{$q := .Query}}{{$returnTo := .Filter.Href}}
<ul class="sessions-list" data-sessions-list>
{{range .Sessions}}
{{$sess := .}}
<li class="card session-card{{if .Running}} is-running{{end}}{{if eq .Status "waiting_for_user"}} is-waiting{{end}}" data-session-id="{{.SessionID}}" data-session-status="{{.Status}}">
<div class="session-head">
<div class="session-title-group">
<h2 class="session-title"><a href="{{stepHref .Href $q}}">{{range hlText .Title $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</a></h2>
<p class="session-subline muted">
<code class="session-id-code" title="Session ID">{{.SessionID}}</code>
{{if .HasDistinctConv}}<code class="session-id-code" title="Conversation ID">conv:{{.ConversationID}}</code>{{end}}
{{if .Hostname}}<span>· <a class="step-host-link{{if eqFold $.Hostname .Hostname}} is-active{{end}}" href="{{$.Filter.WithHostname .Hostname}}">{{.Hostname}}</a></span>{{end}}
<span>· updated <time class="localtime" datetime="{{.UpdatedAt}}">{{when .UpdatedAt}} UTC</time></span>
</p>
</div>
<div class="row">
{{.CommitActionsHTML}}
{{if .Launch.Href}}<a class="ghost btn btn-xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.Label}}</span></a>{{end}}
<a class="ghost btn btn-xs" href="{{stepHref .Href $q}}">Session details</a>
<button type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy session URL">Copy URL</button>
<a class="ghost btn btn-xs" href="{{stepHref .LatestRunHref $q}}">Latest run →</a>
<form class="del-one step-del-group session-del-group" method="POST" action="/app/sessions/delete"><label class="step-select-label" title="Select {{.Title}} for bulk delete"><input type="checkbox" name="id" value="{{.SessionID}}" form="bulk-delete" aria-label="Select {{.Title}}"><span class="step-select-indicator" aria-hidden="true"><svg viewBox="0 0 12 12"><path d="M2.3 6.2l2.4 2.4 5-5.1" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg></span></label><input type="hidden" name="id" value="{{.SessionID}}"><input type="hidden" name="return_to" value="{{$returnTo}}"><button class="btn-step-delete" type="submit" title="Delete session {{.Title}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button></form>
</div>
</div>
<div class="chips">
<a class="chip chip-duration {{.StatusClass}}" href="{{$.Filter.WithStatus .Status}}">{{stepStatusIcon .Status}}<span>{{.StatusLabel}}</span>{{if .DurationLabel}}<span class="dot-sep" aria-hidden="true">·</span><span{{if .Running}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span>{{end}}</a>
<span class="chip">{{runCountLabel .RunCount}}{{if gt .BackgroundCount 0}} ({{.BackgroundCount}} subagent/bg){{end}}</span>
<span class="chip">{{momentCountLabel .StepCount}}</span>
{{if .Killed}}<span class="chip chip-killed">Killed</span>{{end}}
{{if gt .ErrorCount 0}}<span class="chip chip-errors has-errors">{{stepErrorIcon}}{{.ErrorSummary}}</span>{{end}}
{{if .RepoLabel}}<span class="chip chip-repo" title="Git repository{{if .Workspace}} · {{.Workspace}}{{end}}">{{.RepoLabel}}</span>{{end}}
{{range .AgentNames}}<span class="chip chip-agent">{{.}}</span>{{end}}
{{if .Harness}}<a class="chip chip-harness{{if eqFold $.Harness .Harness}} is-active{{end}}" href="{{$.Filter.WithHarness .Harness}}">{{.Harness}}</a>{{end}}
{{if .Model}}<a class="chip chip-model{{if eqFold $.Model .Model}} is-active{{end}}" href="{{$.Filter.WithModel .Model}}">{{.Model}}</a>{{end}}
{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{end}}
</div>
{{with .SearchHit}}<p class="search-hit session-search-hit"><span class="hit-kind">{{.Label}}{{if and (gt $sess.RunCount 1) .RunLabel}} · <a class="hit-run-ref" href="{{.RunHref}}">{{snippetShort .RunLabel}}</a>{{end}}</span><span class="hit-text">{{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></p>{{end}}
{{if .PreviewRuns}}
<ul class="session-runs-mini">
{{if gt .HiddenRunCount 0}}<li class="muted" style="font-size:0.76rem"><a href="{{stepHref .Href $q}}">+ {{.HiddenRunCount}} earlier {{if eq .HiddenRunCount 1}}run{{else}}runs{{end}} in this session…</a></li>{{end}}
{{range .PreviewRuns}}
<li class="session-run-item{{if .IsBackground}} is-bg{{end}}">
<div class="session-run-row">
<div class="session-run-left">
<span class="chip chip-duration chip-compact {{if .Killed}}is-killed{{else}}{{stepStatusClass .Status}}{{end}}">{{stepStatusIcon .Status}}<span>{{.StatusLabel}}</span></span>
<a class="session-run-link" href="{{.Href}}">{{range hlText .Label $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</a>
{{if .IsBackground}}<span class="chip chip-bg chip-compact">{{.BackgroundBadge}}</span>{{end}}
{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent chip-compact">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}
</div>
<div class="session-run-right">
<span class="muted" style="font-size:0.75rem">{{momentCountLabel .StepCount}}</span>
{{if .DurationLabel}}<span class="mono-stat" style="font-size:0.75rem">{{.DurationLabel}}</span>{{end}}
<button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{.CleanHref}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button>
</div>
</div>
{{if gt (len $sess.PreviewRuns) 1}}{{with .SearchHit}}<p class="session-run-hit"><span class="hit-kind">{{.Label}}:</span> <span class="session-run-hit-text">{{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></p>{{end}}{{end}}
</li>
{{end}}
</ul>
{{end}}
</li>
{{end}}
</ul>
{{end}}
{{if gt .TotalPages 1}}
<nav class="steps-pager" aria-label="Sessions pagination">
{{if .HasPrev}}<a class="ghost btn btn-sm" href="{{.Filter.WithPage .PrevPage}}">← Previous</a>{{else}}<span class="ghost btn btn-sm is-disabled" aria-disabled="true">← Previous</span>{{end}}
<span class="steps-pager-meta">Showing {{.RangeStart}}–{{.RangeEnd}} of {{.Total}} · Page {{.Page}} of {{.TotalPages}}</span>
{{if .HasNext}}<a class="ghost btn btn-sm" href="{{.Filter.WithPage .NextPage}}">Next →</a>{{else}}<span class="ghost btn btn-sm is-disabled" aria-disabled="true">Next →</span>{{end}}
</nav>
{{end}}
</main>
__LOCAL_RUNS_SCRIPT__</body></html>`, "__LOCAL_HEAD__", localHeadLinks, 1), "__LOCAL_RUNS_SCRIPT__", localRunsScript, 1)))

var localSessionDetailTmpl = template.Must(template.New("local_session_detail").Funcs(localPageFuncs).Parse(
	strings.Replace(strings.Replace(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">{{.AgentMeta}}<title>{{.Session.Title}} · Session · 23step</title>
__LOCAL_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
{{.AgentHint}}
<section class="card stack-sm" data-session-detail-hero>
<div class="session-head">
<div class="session-title-group">
<p class="muted" style="margin:0;font-size:0.78rem"><a href="/app/sessions">← All sessions</a> · <a href="{{.Session.RunsFilterHref}}">Open in Runs table</a></p>
<h1 style="margin:4px 0 0">{{.Session.Title}}</h1>
</div>
<div class="row">
{{.Session.CommitActionsHTML}}
{{if .Session.Launch.Href}}<a id="session-launch-resume-btn" class="ghost btn btn-xs launch-resume-btn{{if .Session.Launch.NativeResume}} is-native-resume{{end}}" href="{{.Session.Launch.Href}}" title="{{.Session.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Session.Launch.Label}}</span></a>{{end}}
<button id="session-copy-url-btn" type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{.Session.Href}}" data-copy-label="Copy URL" title="Copy session URL">Copy URL</button>
<form class="del-one step-del-only" method="POST" action="/app/sessions/delete"><input type="hidden" name="id" value="{{.Session.SessionID}}"><input type="hidden" name="return_to" value="/app/sessions"><button class="btn-step-delete" type="submit" title="Delete session {{.Session.Title}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete session</span></button></form>
</div>
</div>
<div class="chips">
<a class="chip chip-duration {{.Session.StatusClass}}" href="{{.SessionsFilter.WithStatus .Session.Status}}">{{stepStatusIcon .Session.Status}}<span>{{.Session.StatusLabel}}</span>{{if .Session.DurationLabel}}<span class="dot-sep" aria-hidden="true">·</span><span{{if .Session.Running}} data-live-start="{{.Session.LiveStartMS}}"{{end}}>{{.Session.DurationLabel}}</span>{{end}}</a>
{{if .Session.Killed}}<span class="chip chip-killed">Killed</span>{{end}}
{{if .Session.RepoLabel}}<span class="chip chip-repo">{{.Session.RepoLabel}}</span>{{end}}
{{range .Session.AgentNames}}<span class="chip chip-agent">{{.}}</span>{{end}}
{{if .Session.Harness}}<a class="chip chip-harness" href="{{.SessionsFilter.WithHarness .Session.Harness}}">{{.Session.Harness}}</a>{{end}}
{{if .Session.Model}}<a class="chip chip-model" href="{{.SessionsFilter.WithModel .Session.Model}}">{{.Session.Model}}</a>{{end}}
{{if .Session.Hostname}}<a class="chip chip-host" href="{{.SessionsFilter.WithHostname .Session.Hostname}}">{{.Session.Hostname}}</a>{{end}}
{{if .Session.TokenSummary}}<span class="chip chip-tokens" title="{{.Session.TokenDetail}}">{{.Session.TokenSummary}}</span>{{end}}
</div>
<div class="session-hero-meta">
<div class="session-stat-box"><span class="session-stat-kicker">Session ID</span><span class="session-stat-val" title="{{.Session.SessionID}}">{{.Session.SessionID}}</span></div>
{{if .Session.ConversationID}}<div class="session-stat-box"><span class="session-stat-kicker">Conversation ID</span><span class="session-stat-val" title="{{.Session.ConversationID}}">{{.Session.ConversationID}}</span></div>{{end}}
<div class="session-stat-box"><span class="session-stat-kicker">Runs &amp; Steps</span><span class="session-stat-val">{{runCountLabel .Session.RunCount}} · {{momentCountLabel .Session.StepCount}}</span></div>
{{if .Session.RepoLabel}}<div class="session-stat-box"><span class="session-stat-kicker">Git Repository</span><span class="session-stat-val" title="{{.Session.RepoLabel}}">{{.Session.RepoLabel}}</span></div>{{end}}
{{if .Session.Workspace}}<div class="session-stat-box"><span class="session-stat-kicker">Workspace</span><span class="session-stat-val" title="{{.Session.Workspace}}">{{.Session.Workspace}}</span></div>{{end}}
{{if .Session.Hostname}}<div class="session-stat-box"><span class="session-stat-kicker">Host</span><a class="session-stat-val step-host-link" href="{{.SessionsFilter.WithHostname .Session.Hostname}}">{{.Session.Hostname}}</a></div>{{end}}
</div>
</section>
{{$q := .Query}}
{{if $q}}<div class="session-detail-query-bar"><span>Highlighting matches for <b>{{$q}}</b> across runs in this session</span><a class="ghost btn btn-2xs" href="{{.Session.Href}}">Clear highlight</a></div>{{end}}
<ul class="steps">
{{range .Runs}}
{{$href := stepHref .Href $q}}
<li class="card step-card{{if not .Finalized}} is-running{{end}}{{if eq .StepStatus "waiting_for_user"}} is-waiting{{end}}{{if .IsBackground}} is-background{{end}}" data-run-id="{{.ID}}">
<div class="shot">{{if or (gt .EntryCount 0) .Preview.HasAny}}<a class="sheet-card preview-card{{if .Preview.HasScreenshot}} has-shot{{else}} no-shot{{end}}" href="{{$href}}"><div class="pv-rows">{{if .Preview.PromptSample}}<div class="pv-row pv-prompt"><span class="pv-badge">{{previewPromptBadge .RunRecord}}</span><span class="pv-text">{{range hlText .Preview.PromptSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></div>{{end}}{{if .Preview.ThoughtSample}}<div class="pv-row pv-thought"><span class="pv-badge">THOUGHT</span><span class="pv-text">{{range hlText .Preview.ThoughtSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></div>{{end}}{{if or .Preview.ToolResultSample .Preview.ToolName}}<div class="pv-row pv-tool{{if .Preview.ToolIsError}} is-err{{end}}"><div class="pv-tool-head"><span class="pv-badge">{{if .Preview.ToolIsError}}TOOL ERROR{{else}}TOOL RESULT{{end}}</span>{{if .Preview.ToolName}}<code class="pv-pill">{{.Preview.ToolName}}</code>{{end}}</div>{{if .Preview.ToolResultSample}}<span class="pv-text">{{range hlText .Preview.ToolResultSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span>{{end}}</div>{{else if .Preview.FallbackSample}}<div class="pv-row pv-fallback"><span class="pv-badge">{{.Preview.FallbackBadge}}</span><span class="pv-text">{{range hlText .Preview.FallbackSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></div>{{else if and (not .Preview.PromptSample) (not .Preview.ThoughtSample) (not .Preview.HasScreenshot)}}<div class="pv-row pv-fallback"><span class="pv-badge">RUN</span><span class="pv-text">{{momentCountLabel .EntryCount}} recorded</span></div>{{end}}</div>{{if .Preview.HasScreenshot}}<div class="pv-shot"><div class="pv-shot-head"><span class="pv-badge">{{.Preview.ScreenshotBadge}}</span>{{if .Preview.ScreenshotMeta}}<span class="pv-meta">{{.Preview.ScreenshotMeta}}</span>{{end}}</div><img alt="" loading="lazy" decoding="async" width="720" src="{{.Preview.ScreenshotURL}}" data-thumb-src="{{.Preview.ScreenshotURL}}"{{if .Preview.ScreenshotFullURL}} data-full-src="{{.Preview.ScreenshotFullURL}}"{{end}}></div>{{else}}<div class="pv-no-shot" hidden>0 screenshots in this run</div>{{end}}</a><div class="shot-bar">{{if gt .EntryCount 0}}<p class="sheet-count">{{momentCountLabel .EntryCount}}</p>{{end}}</div>{{else}}<a class="sheet-card sheet-empty" href="{{$href}}">No screenshots</a>{{end}}</div>
<div class="step-body">
<h3 class="step-title"><a href="{{$href}}">{{range hlText .Label $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</a></h3>
<p class="step-byline muted">{{if .Hostname}}<a class="step-host-link" href="{{$.RunsFilter.WithHostname .Hostname}}">{{.Hostname}}</a><span class="dot-sep" aria-hidden="true">·</span>{{end}}<time class="localtime" datetime="{{.CreatedAt}}">{{when .CreatedAt}} UTC</time></p>
{{with .SearchHit}}<p class="search-hit"><span class="hit-kind">{{.Label}}</span><span class="hit-text">{{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></p>{{end}}
<div class="step-foot">
<div class="chips">
<a class="chip chip-duration {{if .Killed}}is-killed{{else}}{{stepStatusClass .StepStatus}}{{end}}" href="{{$.RunsFilter.WithStatus .StepStatus}}" data-step-status="{{.StepStatus}}" title="{{.StepStatusTitle}}">{{stepStatusIcon .StepStatus}}<span data-step-status-label>{{.StepStatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span data-step-duration{{if not .Finalized}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span></a>
{{if gt .ErrorCount 0}}<span class="chip chip-errors has-errors" title="{{.ErrorDetail}}">{{stepErrorIcon}}{{.ErrorSummary}}</span>{{end}}
{{if .IsBackground}}<span class="chip chip-bg">{{.BackgroundBadge}}</span>{{end}}
{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}
{{if .Harness}}<a class="chip chip-harness" href="{{$.RunsFilter.WithHarness .Harness}}">{{.Harness}}</a>{{end}}
{{if .Model}}<a class="chip chip-model" href="{{$.RunsFilter.WithModel .Model}}">{{.Model}}</a>{{end}}
{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{end}}
</div>
<div class="row" style="gap:6px">
{{.CommitActionsHTML}}
{{if .Launch.Href}}<a class="ghost btn btn-xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.CompactLabel}}</span></a>{{end}}
<button type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button>
<a class="ghost btn btn-xs" href="{{$href}}">Open replay →</a>
</div>
</div>
</div>
</li>
{{end}}
</ul>
</main>
__LOCAL_RUNS_SCRIPT__</body></html>`, "__LOCAL_HEAD__", localHeadLinks, 1), "__LOCAL_RUNS_SCRIPT__", localRunsScript, 1)))

var localRunsTmpl = template.Must(template.New("local_runs").Funcs(localPageFuncs).Parse(
	strings.Replace(strings.Replace(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Runs · 23step</title>
__LOCAL_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
<section class="card steps-toolbar">
<div class="steps-toolbar-top">
<div class="steps-heading-group">
<div class="steps-heading"><h1>Runs</h1>{{if gt .Total 0}}<span class="count-pill">{{.Total}}</span>{{end}}<div class="layout-seg" role="group" aria-label="View layout"><a class="layout-seg-btn{{if ne .Layout "list"}} is-on{{end}}" href="{{.Filter.WithLayout "cards"}}" title="Rich visual preview cards"><svg viewBox="0 0 16 16" aria-hidden="true"><rect x="2" y="2" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/><rect x="9" y="2" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/><rect x="2" y="9" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/><rect x="9" y="9" width="5" height="5" rx="1" fill="none" stroke="currentColor" stroke-width="1.4"/></svg><span>Cards</span></a><a class="layout-seg-btn{{if eq .Layout "list"}} is-on{{end}}" href="{{.Filter.WithLayout "list"}}" title="Concise high-density table view"><svg viewBox="0 0 16 16" aria-hidden="true"><path d="M2.5 4h11M2.5 8h11M2.5 12h11" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg><span>List</span></a></div></div>
<div class="steps-scope-row"><span class="steps-scope-desc">Locally recorded agent runs, prompts, subagents, screenshots, and tool traces</span></div>
</div>
<nav class="steps-views" aria-label="Run filter">
<div class="type-seg" role="group" aria-label="Run type"><a class="type-seg-btn{{if eq .Kind ""}} is-on{{end}}" href="{{.Filter.WithKind ""}}">All</a><a class="type-seg-btn{{if eq .Kind "prompts"}} is-on{{end}}" href="{{.Filter.WithKind "prompts"}}">Prompts</a><a class="type-seg-btn{{if eq .Kind "background"}} is-on{{end}}" href="{{.Filter.WithKind "background"}}">Background</a></div>
<div class="sort-pill" role="group" aria-label="Sort order"><span class="facet-kicker">Sort</span><select name="sort" form="steps-filter-form" data-autosubmit="1" aria-label="Sort runs"><option value="created"{{if eq .Sort "created"}} selected{{end}}>Created time</option><option value="updated"{{if eq .Sort "updated"}} selected{{end}}>Updated time</option><option value="completed"{{if eq .Sort "completed"}} selected{{end}}>Completed time</option><option value="duration"{{if eq .Sort "duration"}} selected{{end}}>Duration</option><option value="tokens"{{if eq .Sort "tokens"}} selected{{end}}>Token count</option><option value="steps"{{if eq .Sort "steps"}} selected{{end}}>Steps</option><option value="errors"{{if eq .Sort "errors"}} selected{{end}}>Errors</option><option value="screenshots"{{if eq .Sort "screenshots"}} selected{{end}}>Screenshots</option></select><a class="sort-dir-toggle" href="{{.Filter.ToggleSortDir}}">{{if eq .SortDir "asc"}}↑ Asc{{else}}↓ Desc{{end}}</a></div>
</nav>
</div>
<form id="steps-filter-form" class="steps-search" method="GET" action="/app/runs" role="search">
{{if .Kind}}<input type="hidden" name="kind" value="{{.Kind}}">{{end}}
{{if .SessionID}}<input type="hidden" name="session_id" value="{{.SessionID}}">{{end}}
{{if eq .Layout "list"}}<input type="hidden" name="layout" value="list">{{end}}
{{if or (eq .SortDir "asc") (ne .Sort "created")}}<input type="hidden" name="dir" value="{{.SortDir}}">{{end}}
{{if .HasScreenshots}}<input type="hidden" name="has_screenshots" value="1">{{end}}
{{if .HasErrors}}<input type="hidden" name="has_errors" value="1">{{end}}
<div class="steps-search-row">
<div class="search-combo">
<svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
<input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search prompts, responses, tools, thoughts…" autocomplete="off" aria-label="Search runs">
<select class="input-scope" name="in" aria-label="Search in"><option value=""{{if not .Scope}} selected{{end}}>in: Everything</option><option value="prompts"{{if eq .Scope "prompts"}} selected{{end}}>in: Prompts only</option></select>
<button type="submit" class="btn-search-go">Search</button>
</div>
<div class="steps-quick-toggles">
<a id="steps-with-errors" class="ghost btn btn-sm filter-toggle filter-toggle-errors{{if .HasErrors}} is-on{{end}}" href="{{.Filter.ToggleErrors}}" aria-pressed="{{if .HasErrors}}true{{else}}false{{end}}">{{stepErrorIcon}}<span>With errors</span></a>
<a id="steps-with-screenshots" class="ghost btn btn-sm filter-toggle{{if .HasScreenshots}} is-on{{end}}" href="{{.Filter.ToggleScreenshots}}" aria-pressed="{{if .HasScreenshots}}true{{else}}false{{end}}">With screenshots</a>
{{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
</div>
</div>
<div class="steps-facets-row">
<label class="facet-pill{{if .Status}} is-active{{end}}"><span class="facet-kicker">Status</span><select class="input-status" name="status" data-autosubmit="1" aria-label="Status"><option value=""{{if not .Status}} selected{{end}}>Any status</option><option value="running"{{if eq .Status "running"}} selected{{end}}>Running (live)</option><option value="waiting_for_user"{{if eq .Status "waiting_for_user"}} selected{{end}}>Waiting for user</option><option value="completed"{{if eq .Status "completed"}} selected{{end}}>Completed</option><option value="error"{{if eq .Status "error"}} selected{{end}}>Error / failed</option><option value="stopped_by_user"{{if eq .Status "stopped_by_user"}} selected{{end}}>Stopped by user</option></select></label>
<label class="facet-pill{{if .Harness}} is-active{{end}}"><span class="facet-kicker">Harness</span><select class="input-harness" name="harness" data-autosubmit="1" aria-label="Harness"><option value=""{{if not .Harness}} selected{{end}}>All harnesses</option>{{range .Harnesses}}<option value="{{.}}"{{if eqFold $.Harness .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Model}} is-active{{end}}"><span class="facet-kicker">Model</span><select class="input-model" name="model" data-autosubmit="1" aria-label="Model"><option value=""{{if not .Model}} selected{{end}}>All models</option>{{range .Models}}<option value="{{.}}"{{if eqFold $.Model .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Hostname}} is-active{{end}}"><span class="facet-kicker">Host</span><select class="input-hostname" name="hostname" data-autosubmit="1" aria-label="Hostname"><option value=""{{if not .Hostname}} selected{{end}}>All hosts</option>{{range .Hostnames}}<option value="{{.}}"{{if eqFold $.Hostname .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
</div>
</form>
{{if .Filter.HasActiveFilters}}<div class="active-filter-strip"><p class="search-summary muted">{{if gt .Total 0}}{{.Total}} {{if eq .Total 1}}run{{else}}runs{{end}}{{else}}No runs{{end}}{{if .Query}} matching <b>{{.Query}}</b>{{end}}</p><div class="active-filter-pills">{{if .SessionID}}<a class="active-pill" href="{{.Filter.WithoutSession}}"><span>Session: {{.SessionID}}</span><i aria-hidden="true">×</i></a><a class="active-pill" href="/app/sessions/{{.SessionID}}"><span>Open session →</span></a>{{end}}{{if .Query}}<a class="active-pill" href="{{.Filter.WithoutQuery}}"><span>Query: {{.Query}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Status}}<a class="active-pill" href="{{.Filter.WithStatus .Status}}"><span>Status: {{statusDisplay .Status}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Harness}}<a class="active-pill" href="{{.Filter.WithHarness .Harness}}"><span>Harness: {{.Harness}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Model}}<a class="active-pill" href="{{.Filter.WithModel .Model}}"><span>Model: {{.Model}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Hostname}}<a class="active-pill" href="{{.Filter.WithHostname .Hostname}}"><span>Host: {{.Hostname}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .HasErrors}}<a class="active-pill active-pill-errors" href="{{.Filter.ToggleErrors}}"><span>With errors</span><i aria-hidden="true">×</i></a>{{end}}{{if .HasScreenshots}}<a class="active-pill" href="{{.Filter.ToggleScreenshots}}"><span>With screenshots</span><i aria-hidden="true">×</i></a>{{end}}</div></div>{{end}}
</section>
{{if not .Runs}}<section class="card empty"><svg viewBox="0 0 32 32" aria-hidden="true"><rect x="4" y="6" width="24" height="16" rx="3" fill="none" stroke="currentColor" stroke-width="2"/><circle cx="11" cy="14" r="2" fill="currentColor"/></svg>{{if .Filter.HasActiveFilters}}<h2>No matching runs</h2><p class="muted">Try relaxing one of the active filters or <a href="{{.Filter.Clear}}">clearing all filters</a>.</p>{{else}}<h2>No runs yet</h2><p class="muted">When an agent records a local run, it shows up here.</p>{{end}}</section>{{else}}
<form id="bulk-delete" method="POST" action="/app/runs/delete" class="bulk-bar" data-selected="false"><input type="hidden" name="return_to" value="{{.Filter.Href}}"><div class="bulk-bar-left"><button id="bulk-toggle-all" class="ghost btn-xs bulk-select-btn" type="button">Select all</button><span class="bulk-hint" data-bulk-status>Select runs to delete in bulk</span></div><button class="bad bulk-btn" type="submit" disabled><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete selected</span></button></form>
{{$q := .Query}}{{$returnTo := .Filter.Href}}
{{if eq .Layout "list"}}
<section class="card steps-list-wrap">
<div class="steps-table-scroll">
<table class="steps-table" data-steps-list>
<thead>
<tr>
<th class="col-select"><input id="list-select-all" type="checkbox" aria-label="Select all runs"></th>
<th class="col-step">Run</th>
<th class="col-status">Status</th>
<th class="col-dur"><a class="th-sort{{if eq .Sort "duration"}} is-sorted{{end}}" href="{{.Filter.WithColumnSort "duration"}}">Duration <span aria-hidden="true">{{sortIndicator .Sort .SortDir "duration"}}</span></a></th>
<th class="col-hm">Harness &amp; Model</th>
<th class="col-moments"><a class="th-sort{{if eq .Sort "steps"}} is-sorted{{end}}" href="{{.Filter.WithColumnSort "steps"}}">Steps <span aria-hidden="true">{{sortIndicator .Sort .SortDir "steps"}}</span></a></th>
<th class="col-tokens"><a class="th-sort{{if eq .Sort "tokens"}} is-sorted{{end}}" href="{{.Filter.WithColumnSort "tokens"}}">Tokens <span aria-hidden="true">{{sortIndicator .Sort .SortDir "tokens"}}</span></a></th>
<th class="col-time"><a class="th-sort{{if or (eq .Sort "created") (eq .Sort "updated") (eq .Sort "completed")}} is-sorted{{end}}" href="{{.Filter.WithColumnSort (activeTimeCol .Sort)}}">{{activeTimeHeading .Sort}} <span aria-hidden="true">{{sortIndicator .Sort .SortDir (activeTimeCol .Sort)}}</span></a></th>
<th class="col-actions">Actions</th>
</tr>
</thead>
<tbody>
{{range .Runs}}
{{$href := stepHref .Href $q}}
<tr class="step-row{{if not .Finalized}} is-running{{end}}{{if eq .StepStatus "waiting_for_user"}} is-waiting{{end}}{{if .IsBackground}} is-background{{end}}" data-run-id="{{.ID}}" data-step-status="{{.StepStatus}}" data-error-count="{{.ErrorCount}}"{{if .Harness}} data-harness="{{.Harness}}"{{end}}{{if .Model}} data-model="{{.Model}}"{{end}}{{if .Hostname}} data-hostname="{{.Hostname}}"{{end}}{{if gt .ScreenshotCount 0}} data-has-screenshots="true"{{end}}>
<td class="col-select"><label class="step-select-label" title="Select {{.Label}}"><input type="checkbox" name="id" value="{{.ID}}" form="bulk-delete" aria-label="Select {{.Label}}"><span class="step-select-indicator" aria-hidden="true"><svg viewBox="0 0 12 12"><path d="M2.3 6.2l2.4 2.4 5-5.1" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg></span></label></td>
<td class="col-step">
<div class="list-step-main">
<div class="list-step-title-row"><a class="list-step-title" href="{{$href}}">{{range hlText .Label $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</a>{{if .IsBackground}}<span class="chip chip-bg chip-compact">{{.BackgroundBadge}}</span>{{end}}{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent chip-compact">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}{{if .SessionID}}<a class="chip chip-session chip-compact" href="/app/sessions/{{.SessionID}}">{{if .SessionTitle}}{{snippetShort .SessionTitle}}{{else}}Session{{end}}</a>{{end}}{{if or .GitRepo .GitBranch}}<span class="chip chip-repo chip-compact">{{repoLabel .GitRepo .GitBranch}}</span>{{end}}{{if gt .ScreenshotCount 0}}<span class="list-shot-badge" title="{{.ScreenshotCount}} screenshots"><svg viewBox="0 0 16 16" aria-hidden="true"><rect x="1.75" y="3.25" width="12.5" height="9.5" rx="1.75" fill="none" stroke="currentColor" stroke-width="1.35"/><circle cx="8" cy="8" r="2.2" fill="none" stroke="currentColor" stroke-width="1.35"/></svg>{{.ScreenshotCount}}</span>{{end}}</div>
{{with .SearchHit}}<p class="list-step-sub"><span class="hit-kind">{{.Label}}:</span> {{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</p>{{else}}{{if .ConciseSummary}}<p class="list-step-sub muted">{{.ConciseSummary}}</p>{{end}}{{end}}
</div>
</td>
<td class="col-status"><a class="chip chip-duration chip-compact {{if .Killed}}is-killed{{else}}{{stepStatusClass .StepStatus}}{{end}}{{if eq $.Status .StepStatus}} is-active{{end}}" href="{{$.Filter.WithStatus .StepStatus}}" data-step-status="{{.StepStatus}}" title="{{.StepStatusTitle}}">{{stepStatusIcon .StepStatus}}<span data-step-status-label>{{.StepStatusLabel}}</span></a>{{if gt .ErrorCount 0}}<a href="{{$.Filter.ToggleErrors}}" class="chip chip-errors chip-compact has-errors" title="{{.ErrorDetail}}">{{stepErrorIcon}}{{.ErrorCount}}</a>{{end}}</td>
<td class="col-dur"><span class="mono-stat" data-step-duration{{if not .Finalized}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span></td>
<td class="col-hm"><div class="list-hm-pills">{{if .Harness}}<a class="chip chip-harness chip-compact{{if eqFold $.Harness .Harness}} is-active{{end}}" href="{{$.Filter.WithHarness .Harness}}">{{.Harness}}</a>{{end}}{{if .Model}}<a class="chip chip-model chip-compact{{if eqFold $.Model .Model}} is-active{{end}}" href="{{$.Filter.WithModel .Model}}">{{.Model}}</a>{{end}}{{if and (not .Harness) (not .Model)}}<span class="muted">—</span>{{end}}</div></td>
<td class="col-moments"><span class="mono-stat">{{.EntryCount}}</span></td>
<td class="col-tokens">{{if .TokenSummary}}<span class="chip chip-tokens chip-compact" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{else}}<span class="muted">—</span>{{end}}</td>
<td class="col-time"><div class="list-time-cell">{{if and (eq $.Sort "updated") .UpdatedAt}}<time class="localtime" datetime="{{.UpdatedAt}}">{{when .UpdatedAt}} UTC</time>{{else if and (eq $.Sort "completed") .Finalized .FinalizedAt}}<time class="localtime" datetime="{{.FinalizedAt}}">{{when .FinalizedAt}} UTC</time>{{else}}<time class="localtime" datetime="{{.CreatedAt}}">{{when .CreatedAt}} UTC</time>{{end}}{{if .Hostname}}<span class="list-owner muted"><a class="step-host-link" href="{{$.Filter.WithHostname .Hostname}}">{{.Hostname}}</a></span>{{end}}</div></td>
<td class="col-actions"><div class="row" style="justify-content:flex-end;gap:6px">{{.CommitActionsHTML}}{{if .Launch.Href}}<a class="ghost btn btn-2xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.CompactLabel}}</span></a>{{end}}<button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL">Copy URL</button><form class="del-one step-del-only" method="POST" action="/app/runs/delete"><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="return_to" value="{{$returnTo}}"><button class="btn-step-delete" type="submit" title="Delete {{.Label}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button></form></div></td>
</tr>
{{end}}
</tbody>
</table>
</div>
</section>
{{else}}
<ul class="steps">
{{range .Runs}}
{{$href := stepHref .Href $q}}
<li class="card step-card{{if not .Finalized}} is-running{{end}}{{if eq .StepStatus "waiting_for_user"}} is-waiting{{end}}{{if .IsBackground}} is-background{{end}}" data-run-id="{{.ID}}" data-error-count="{{.ErrorCount}}"{{if .IsBackground}} data-background="true" data-background-kind="{{.BackgroundKind}}"{{end}}{{if .Harness}} data-harness="{{.Harness}}"{{end}}{{if .Model}} data-model="{{.Model}}"{{end}}{{if .Hostname}} data-hostname="{{.Hostname}}"{{end}}{{if or (gt .ScreenshotCount 0) .Preview.HasScreenshot}} data-has-screenshots="true"{{end}}>
<div class="shot" data-share="{{.ID}}" data-entries="{{.EntryCount}}">{{if or (gt .EntryCount 0) .Preview.HasAny}}<a class="sheet-card preview-card{{if .Preview.HasScreenshot}} has-shot{{else}} no-shot{{end}}" href="{{$href}}"><div class="pv-rows">{{if .Preview.PromptSample}}<div class="pv-row pv-prompt"><span class="pv-badge">{{previewPromptBadge .RunRecord}}</span><span class="pv-text">{{range hlText .Preview.PromptSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></div>{{end}}{{if .Preview.ThoughtSample}}<div class="pv-row pv-thought"><span class="pv-badge">THOUGHT</span><span class="pv-text">{{range hlText .Preview.ThoughtSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></div>{{end}}{{if or .Preview.ToolResultSample .Preview.ToolName}}<div class="pv-row pv-tool{{if .Preview.ToolIsError}} is-err{{end}}"><div class="pv-tool-head"><span class="pv-badge">{{if .Preview.ToolIsError}}TOOL ERROR{{else}}TOOL RESULT{{end}}</span>{{if .Preview.ToolName}}<code class="pv-pill">{{.Preview.ToolName}}</code>{{end}}</div>{{if .Preview.ToolResultSample}}<span class="pv-text">{{range hlText .Preview.ToolResultSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span>{{end}}</div>{{else if .Preview.FallbackSample}}<div class="pv-row pv-fallback"><span class="pv-badge">{{.Preview.FallbackBadge}}</span><span class="pv-text">{{range hlText .Preview.FallbackSample $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></div>{{else if and (not .Preview.PromptSample) (not .Preview.ThoughtSample) (not .Preview.HasScreenshot)}}<div class="pv-row pv-fallback"><span class="pv-badge">RUN</span><span class="pv-text">{{momentCountLabel .EntryCount}} recorded</span></div>{{end}}</div>{{if .Preview.HasScreenshot}}<div class="pv-shot"><div class="pv-shot-head"><span class="pv-badge">{{.Preview.ScreenshotBadge}}</span>{{if .Preview.ScreenshotMeta}}<span class="pv-meta">{{.Preview.ScreenshotMeta}}</span>{{end}}</div><img alt="" loading="lazy" decoding="async" width="720" src="{{.Preview.ScreenshotURL}}" data-thumb-src="{{.Preview.ScreenshotURL}}"{{if .Preview.ScreenshotFullURL}} data-full-src="{{.Preview.ScreenshotFullURL}}"{{end}}></div>{{else}}<div class="pv-no-shot" hidden>0 screenshots in this run</div>{{end}}</a><div class="shot-bar">{{if gt .EntryCount 0}}<p class="sheet-count">{{momentCountLabel .EntryCount}}</p>{{end}}</div>{{else}}<a class="sheet-card sheet-empty" href="{{$href}}">No screenshots</a>{{end}}</div>
<div class="step-body">
<h3 class="step-title"><a href="{{$href}}">{{range hlText .Label $q}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</a></h3>
<p class="step-byline muted">{{if .Hostname}}<a class="step-host step-host-link{{if eqFold $.Hostname .Hostname}} is-active{{end}}" href="{{$.Filter.WithHostname .Hostname}}">{{.Hostname}}</a><span class="dot-sep" aria-hidden="true">·</span>{{end}}<time class="localtime" datetime="{{.CreatedAt}}">{{when .CreatedAt}} UTC</time>{{if and (eq $.Sort "updated") .UpdatedAt}}<span class="dot-sep" aria-hidden="true">·</span><span>updated <time class="localtime" datetime="{{.UpdatedAt}}">{{when .UpdatedAt}} UTC</time></span>{{else if and (eq $.Sort "completed") .Finalized .FinalizedAt}}<span class="dot-sep" aria-hidden="true">·</span><span>done <time class="localtime" datetime="{{.FinalizedAt}}">{{when .FinalizedAt}} UTC</time></span>{{end}}</p>
{{with .SearchHit}}<p class="search-hit"><span class="hit-kind">{{.Label}}</span><span class="hit-text">{{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></p>{{end}}
<div class="step-foot">
<div class="chips">
<a class="chip chip-duration {{if .Killed}}is-killed{{else}}{{stepStatusClass .StepStatus}}{{end}}{{if eq $.Status .StepStatus}} is-active{{end}}" href="{{$.Filter.WithStatus .StepStatus}}" data-step-status="{{.StepStatus}}"{{if not .Finalized}} role="status"{{end}} title="{{.StepStatusTitle}}">{{stepStatusIcon .StepStatus}}<span data-step-status-label>{{.StepStatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span data-step-duration{{if not .Finalized}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span></a>
{{if gt .ErrorCount 0}}<a href="{{$.Filter.ToggleErrors}}" class="chip chip-errors has-errors{{if $.HasErrors}} is-active{{end}}" data-step-errors="{{.ErrorCount}}" title="{{.ErrorDetail}}">{{stepErrorIcon}}<span data-step-error-label>{{.ErrorSummary}}</span></a>{{else}}<span class="chip chip-errors" data-step-errors="0" title="{{.ErrorDetail}}"><span data-step-error-label>{{.ErrorSummary}}</span></span>{{end}}
{{if .IsBackground}}<span class="chip chip-bg">{{.BackgroundBadge}}</span>{{end}}
{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}
{{if .SessionID}}<a class="chip chip-session" href="/app/sessions/{{.SessionID}}">Session{{if .SessionTitle}}: {{snippetShort .SessionTitle}}{{end}}</a>{{end}}
{{if or .GitRepo .GitBranch}}<span class="chip chip-repo" title="Repository{{if .Workspace}} · {{.Workspace}}{{end}}">{{repoLabel .GitRepo .GitBranch}}</span>{{end}}
{{if not .Finalized}}<a class="chip chip-live-react" data-live-react-chip href="{{$href}}" title="Open this running run and leave a comment or pin — the agent will react to it live">Comments cause agent to react →</a>{{end}}
{{if .Harness}}<a class="chip chip-harness{{if eqFold $.Harness .Harness}} is-active{{end}}" href="{{$.Filter.WithHarness .Harness}}">{{.Harness}}</a>{{end}}
{{if .Model}}<a class="chip chip-model{{if eqFold $.Model .Model}} is-active{{end}}" href="{{$.Filter.WithModel .Model}}">{{.Model}}</a>{{end}}
{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{end}}
</div>
<div class="row" style="gap:6px">
{{.CommitActionsHTML}}
{{if .Launch.Href}}<a class="ghost btn btn-xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.Label}}</span></a>{{end}}
<button type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button>
<form class="del-one step-del-group" method="POST" action="/app/runs/delete"><label class="step-select-label" title="Select {{.Label}} for bulk delete"><input type="checkbox" name="id" value="{{.ID}}" form="bulk-delete" aria-label="Select {{.Label}}"><span class="step-select-indicator" aria-hidden="true"><svg viewBox="0 0 12 12"><path d="M2.3 6.2l2.4 2.4 5-5.1" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg></span></label><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="return_to" value="{{$returnTo}}"><button class="btn-step-delete" type="submit" title="Delete run {{.Label}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button></form>
</div>
</div>
</div>
</li>
{{end}}
</ul>
{{end}}
{{end}}
{{if gt .TotalPages 1}}
<nav class="steps-pager" aria-label="Runs pagination">
{{if .HasPrev}}<a class="ghost btn btn-sm" href="{{.Filter.WithPage .PrevPage}}">← Previous</a>{{else}}<span class="ghost btn btn-sm is-disabled" aria-disabled="true">← Previous</span>{{end}}
<span class="steps-pager-meta">Showing {{.RangeStart}}–{{.RangeEnd}} of {{.Total}} · Page {{.Page}} of {{.TotalPages}}</span>
{{if .HasNext}}<a class="ghost btn btn-sm" href="{{.Filter.WithPage .NextPage}}">Next →</a>{{else}}<span class="ghost btn btn-sm is-disabled" aria-disabled="true">Next →</span>{{end}}
</nav>
{{end}}
</main>
__LOCAL_RUNS_SCRIPT__</body></html>`, "__LOCAL_HEAD__", localHeadLinks, 1), "__LOCAL_RUNS_SCRIPT__", localRunsScript, 1)))

// Unused import guard for fmt if needed by templates/helpers.
var _ = fmt.Sprintf
