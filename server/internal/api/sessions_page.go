package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

type listedSessionRun struct {
	ID              string         `json:"id"`
	ShareID         string         `json:"share_id,omitempty"`
	Href            string         `json:"href"`
	CleanHref       string         `json:"-"`
	Label           string         `json:"label"`
	IsBackground    bool           `json:"is_background,omitempty"`
	BackgroundBadge string         `json:"background_badge,omitempty"`
	Visibility      string         `json:"visibility,omitempty"`
	Discoverability string         `json:"discoverability,omitempty"`
	AgentName       string         `json:"agent_name,omitempty"`
	AgentRole       string         `json:"agent_role,omitempty"`
	Killed          bool           `json:"killed,omitempty"`
	Finalized       bool           `json:"finalized"`
	Status          string         `json:"status"`
	StatusLabel     string         `json:"status_label"`
	DurationLabel   string         `json:"duration_label,omitempty"`
	StepCount       int            `json:"step_count"`
	ErrorCount      int            `json:"error_count,omitempty"`
	CreatedAt       string         `json:"created_at"`
	SearchHit       *searchHitView `json:"search_hit,omitempty"`
}

type listedSession struct {
	SessionID            string             `json:"session_id"`
	ConversationID       string             `json:"conversation_id,omitempty"`
	HasDistinctConv      bool               `json:"-"`
	Title                string             `json:"title"`
	Href                 string                    `json:"href"`
	RunsFilterHref       string                    `json:"runs_filter_href"`
	LatestRunHref        string                    `json:"latest_run_href"`
	LaunchHref           string                     `json:"launch_href,omitempty"`
	Launch               contract.LaunchResumeLink  `json:"-"`
	CommitReady          bool                       `json:"commit_ready,omitempty"`
	CommitBranch         string                     `json:"commit_branch,omitempty"`
	CommitActions        contract.CommitActionLinks `json:"commit_actions,omitempty"`
	CommitActionsHTML    template.HTML              `json:"-"`
	LatestFgRunID        string                     `json:"-"`
	OwnerEmail           string                    `json:"owner_email,omitempty"`
	Hostname             string             `json:"hostname,omitempty"`
	Harness              string             `json:"harness,omitempty"`
	Model                string             `json:"model,omitempty"`
	GitRepo              string             `json:"git_repo,omitempty"`
	GitBranch            string             `json:"git_branch,omitempty"`
	RepoLabel            string             `json:"repo_label,omitempty"`
	Workspace            string             `json:"workspace,omitempty"`
	Visibility           string             `json:"visibility"`
	Discoverability      string             `json:"discoverability"`
	MixedVisibility      bool               `json:"mixed_visibility,omitempty"`
	MixedDiscoverability bool               `json:"mixed_discoverability,omitempty"`
	CanManage            bool               `json:"can_manage"`
	AgentNames           []string           `json:"agent_names,omitempty"`
	RunCount             int                `json:"run_count"`
	ForegroundCount      int                `json:"foreground_count"`
	BackgroundCount      int                `json:"background_count"`
	StepCount            int                `json:"step_count"`
	ScreenshotCount      int                `json:"screenshot_count"`
	ErrorCount           int                `json:"error_count"`
	ErrorSummary         string             `json:"error_summary,omitempty"`
	TotalTokens          int64              `json:"total_tokens,omitempty"`
	TokenSummary         string             `json:"token_summary,omitempty"`
	TokenDetail          string             `json:"token_detail,omitempty"`
	DurationMS           int64              `json:"duration_ms,omitempty"`
	DurationLabel        string             `json:"duration_label,omitempty"`
	LiveStartMS          int64              `json:"live_start_ms,omitempty"`
	Running              bool               `json:"running"`
	Killed               bool               `json:"killed,omitempty"`
	Status               string             `json:"status"`
	StatusLabel          string             `json:"status_label"`
	StatusClass          string             `json:"-"`
	CreatedAt            string             `json:"created_at"`
	UpdatedAt            string             `json:"updated_at"`
	PreviewRuns          []listedSessionRun `json:"runs"`
	HiddenRunCount       int                `json:"hidden_run_count,omitempty"`
	SearchHit            *searchHitView     `json:"search_hit,omitempty"`
	LastLookSubscribed      bool               `json:"lastlook_subscribed,omitempty"`
	LastLookEnabled         bool               `json:"lastlook_enabled,omitempty"`
	LastLookStatus          string             `json:"lastlook_status,omitempty"`
	LastLookVerdict         string             `json:"lastlook_verdict,omitempty"`
	LastLookHref            string             `json:"lastlook_href,omitempty"`
	LastLookGenerateHref    string             `json:"-"`
	LoreSubscribed       bool               `json:"lore_subscribed,omitempty"`
	LoreEnabled          bool               `json:"lore_enabled,omitempty"`
	LoreStatus           string             `json:"lore_status,omitempty"`
	LoreHref             string             `json:"lore_href,omitempty"`
	LoreGenerateHref     string             `json:"-"`
	StrideSubscribed     bool               `json:"stride_subscribed,omitempty"`
	StrideEnabled        bool               `json:"stride_enabled,omitempty"`
	StrideStatus         string             `json:"stride_status,omitempty"`
	StrideScore          int                `json:"stride_score,omitempty"`
	StrideVerdict        string             `json:"stride_verdict,omitempty"`
	StrideHref           string             `json:"stride_href,omitempty"`
	DebtRadarSubscribed  bool               `json:"debtradar_subscribed,omitempty"`
	DebtRadarEnabled     bool               `json:"debtradar_enabled,omitempty"`
	DebtRadarStatus      string             `json:"debtradar_status,omitempty"`
	DebtRadarScore       int                `json:"debtradar_score,omitempty"`
	DebtRadarShortcuts   int                `json:"debtradar_shortcuts,omitempty"`
	DebtRadarVerdict     string             `json:"debtradar_verdict,omitempty"`
	DebtRadarHref        string             `json:"debtradar_href,omitempty"`
	PolygraphSubscribed  bool               `json:"polygraph_subscribed,omitempty"`
	PolygraphEnabled     bool               `json:"polygraph_enabled,omitempty"`
	PolygraphStatus      string             `json:"polygraph_status,omitempty"`
	PolygraphScore       int                `json:"polygraph_score,omitempty"`
	PolygraphAnomalies   int                `json:"polygraph_anomalies,omitempty"`
	PolygraphVerdict     string             `json:"polygraph_verdict,omitempty"`
	PolygraphHref        string             `json:"polygraph_href,omitempty"`
	AegisSubscribed      bool               `json:"aegis_subscribed,omitempty"`
	AegisEnabled         bool               `json:"aegis_enabled,omitempty"`
	AegisStatus          string             `json:"aegis_status,omitempty"`
	AegisVerdict         string             `json:"aegis_verdict,omitempty"`
	AegisScore           int                `json:"aegis_score,omitempty"`
	AegisHref            string             `json:"aegis_href,omitempty"`
	AttestSubscribed     bool               `json:"attest_subscribed,omitempty"`
	AttestEnabled        bool               `json:"attest_enabled,omitempty"`
	AttestStatus         string             `json:"attest_status,omitempty"`
	AttestVerdict        string             `json:"attest_verdict,omitempty"`
	AttestScore           int                `json:"attest_score,omitempty"`
	AttestHref            string             `json:"attest_href,omitempty"`
	ShipLogSubscribed     bool               `json:"shiplog_subscribed,omitempty"`
	ShipLogEnabled        bool               `json:"shiplog_enabled,omitempty"`
	ShipLogStatus         string             `json:"shiplog_status,omitempty"`
	ShipLogKind           string             `json:"shiplog_kind,omitempty"`
	ShipLogHref           string             `json:"shiplog_href,omitempty"`
	SchemaWatchSubscribed bool               `json:"schemawatch_subscribed,omitempty"`
	SchemaWatchEnabled    bool               `json:"schemawatch_enabled,omitempty"`
	SchemaWatchStatus     string             `json:"schemawatch_status,omitempty"`
	SchemaWatchScore      int                `json:"schemawatch_score,omitempty"`
	SchemaWatchBreaking   int                `json:"schemawatch_breaking,omitempty"`
	SchemaWatchVerdict    string             `json:"schemawatch_verdict,omitempty"`
	SchemaWatchHref       string             `json:"schemawatch_href,omitempty"`
	TestForgeSubscribed   bool               `json:"testforge_subscribed,omitempty"`
	TestForgeEnabled      bool               `json:"testforge_enabled,omitempty"`
	TestForgeStatus       string             `json:"testforge_status,omitempty"`
	TestForgeScore        int                `json:"testforge_score,omitempty"`
	TestForgeVerdict      string             `json:"testforge_verdict,omitempty"`
	TestForgeE2ECount     int                `json:"testforge_e2e_count,omitempty"`
	TestForgeUnitCount    int                `json:"testforge_unit_count,omitempty"`
	TestForgeHref         string             `json:"testforge_href,omitempty"`
	GuideCraftSubscribed  bool               `json:"guidecraft_subscribed,omitempty"`
	GuideCraftEnabled     bool               `json:"guidecraft_enabled,omitempty"`
	GuideCraftStatus      string             `json:"guidecraft_status,omitempty"`
	GuideCraftVerdict     string             `json:"guidecraft_verdict,omitempty"`
	GuideCraftScore       int                `json:"guidecraft_score,omitempty"`
	GuideCraftStepCount   int                `json:"guidecraft_step_count,omitempty"`
	GuideCraftHref        string             `json:"guidecraft_href,omitempty"`
	TechRadarSubscribed   bool               `json:"techradar_subscribed,omitempty"`
	TechRadarEnabled      bool               `json:"techradar_enabled,omitempty"`
	TechRadarStatus       string             `json:"techradar_status,omitempty"`
	TechRadarBlips        int                `json:"techradar_blips,omitempty"`
	TechRadarHref         string             `json:"techradar_href,omitempty"`
	TechRadarGenerateHref string             `json:"-"`
	SkilledSubscribed     bool               `json:"skilled_subscribed,omitempty"`
	SkilledEnabled        bool               `json:"skilled_enabled,omitempty"`
	SkilledStatus         string             `json:"skilled_status,omitempty"`
	SkilledName           string             `json:"skilled_name,omitempty"`
	SkilledScore          int                `json:"skilled_score,omitempty"`
	SkilledVerdict        string             `json:"skilled_verdict,omitempty"`
	SkilledHref           string             `json:"skilled_href,omitempty"`
}

type sessionsFilterState struct {
	View            string
	Author          string
	Query           string
	Scope           string
	Harness         string
	Model           string
	Hostname        string
	Visibility      string
	Discoverability string
	Status          string
	Empty           bool
}

func (f sessionsFilterState) Href() string {
	v := url.Values{}
	if f.View != "" {
		v.Set("view", f.View)
	}
	if f.Author != "" {
		v.Set("author", f.Author)
	}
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
	if f.Visibility != "" {
		v.Set("visibility", f.Visibility)
	}
	if f.Discoverability != "" {
		v.Set("discoverability", f.Discoverability)
	}
	if f.Status != "" {
		v.Set("status", f.Status)
	}
	if f.Empty {
		v.Set("empty", "1")
	}
	if len(v) == 0 {
		return "/app/sessions"
	}
	return "/app/sessions?" + v.Encode()
}

func (f sessionsFilterState) WithPage(page int) string {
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

func (f sessionsFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f sessionsFilterState) WithStatus(st string) string {
	if strings.EqualFold(f.Status, st) {
		f.Status = ""
	} else {
		f.Status = st
	}
	return f.Href()
}

func (f sessionsFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f sessionsFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f sessionsFilterState) WithHarness(h string) string {
	if strings.EqualFold(f.Harness, h) {
		f.Harness = ""
	} else {
		f.Harness = h
	}
	return f.Href()
}

func (f sessionsFilterState) WithModel(m string) string {
	if strings.EqualFold(f.Model, m) {
		f.Model = ""
	} else {
		f.Model = m
	}
	return f.Href()
}

func (f sessionsFilterState) WithHostname(h string) string {
	if strings.EqualFold(f.Hostname, h) {
		f.Hostname = ""
	} else {
		f.Hostname = h
	}
	return f.Href()
}

func (f sessionsFilterState) WithoutQuery() string {
	f.Query = ""
	f.Scope = ""
	return f.Href()
}

func (f sessionsFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f sessionsFilterState) HasActiveFilters() bool {
	return f.Author != "" || f.Query != "" || f.Harness != "" || f.Model != "" || f.Hostname != "" ||
		f.Visibility != "" || f.Discoverability != "" || f.Status != ""
}

func (f sessionsFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (sessionsFilterState{View: nextView, Empty: f.Empty}).Href()
}

func cloudRunStatusAllowsCommitReady(status string, killed bool) bool {
	if killed {
		return false
	}
	switch status {
	case contract.StepStatusError, contract.StepStatusStoppedByUser, contract.StepStatusQuotaExceeded:
		return false
	default:
		return true
	}
}

func formatRepoBranch(repo, branch string) string {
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

func buildListedSession(sg tenant.SessionGroup, statsByID map[string]runStats, query string, maxPreviewRuns int) listedSession {
	var totalDurMS int64
	var liveStartMS int64
	var totalSteps int
	var totalErrors int
	hasQuota := false
	hasStopped := false
	hasErrorStatus := false
	hasWaitingActiveFg := false
	hasWaitingActiveBg := false
	hasRunningActiveFg := false
	latestFgStatus := ""
	var latestFgRun *tenant.RunMeta
	var latestFgRunID string
	var latestFgRunStatus string

	mini := make([]listedSessionRun, 0, len(sg.Runs))
	for _, r := range sg.Runs {
		st, hasSt := statsByID[r.ID]
		stCode := st.StepStatus
		stLabel := st.StepStatusLabel
		durLabel := ""
		stepCnt := st.EntryCount
		errCnt := st.ErrorCount
		if !hasSt {
			stCode, stLabel, _ = contract.ResolveRunStatus(r.Finalized, r.Killed, "", "", nil)
			stepCnt = r.FrameCount + r.CommandCount + r.EventCount
			errCnt = r.ErrorCount
		} else {
			durLabel = contract.FormatStepDuration(st.DurationMS, !r.Finalized)
			totalDurMS += st.DurationMS
			if !r.Finalized && st.LiveStartMS > 0 && (liveStartMS == 0 || st.LiveStartMS < liveStartMS) {
				liveStartMS = st.LiveStartMS
			}
		}
		totalSteps += stepCnt
		totalErrors += errCnt
		if !r.Finalized {
			if stCode == contract.StepStatusWaitingForUser {
				if r.IsBackground {
					hasWaitingActiveBg = true
				} else {
					hasWaitingActiveFg = true
				}
			} else if !r.IsBackground && stCode == contract.StepStatusRunning {
				hasRunningActiveFg = true
			}
		}
		if !r.IsBackground {
			cp := r
			latestFgRun = &cp
			latestFgRunID = r.ID
			latestFgRunStatus = stCode
		}
		if !r.IsBackground || sg.ForegroundCount == 0 {
			latestFgStatus = stCode
			switch stCode {
			case contract.StepStatusError:
				hasErrorStatus = true
			case contract.StepStatusQuotaExceeded:
				hasQuota = true
			case contract.StepStatusStoppedByUser:
				hasStopped = true
			}
		}

		lbl := strings.TrimSpace(r.Name)
		if lbl == "" {
			lbl = contract.PromptTitle(r.Prompt)
		}
		if lbl == "" {
			lbl = r.ID
		}
		cleanHref := "/app/runs/" + r.ID
		if r.ShareID != "" {
			cleanHref = "/s/" + r.ShareID
		}
		runHref := cleanHref
		if query != "" {
			runHref += "?" + url.Values{"q": {query}}.Encode()
		}
		rVis := r.Visibility
		if rVis == "" {
			rVis = contract.VisPrivate
		}
		rDisc := r.Discoverability
		if rDisc == "" {
			rDisc = contract.DiscHidden
		}
		mini = append(mini, listedSessionRun{
			ID:              r.ID,
			ShareID:         r.ShareID,
			Href:            runHref,
			CleanHref:       cleanHref,
			Label:           lbl,
			IsBackground:    r.IsBackground,
			BackgroundBadge: backgroundBadgeLabel(r),
			Visibility:      rVis,
			Discoverability: rDisc,
			AgentName:       r.AgentName,
			AgentRole:       r.AgentRole,
			Killed:          r.Killed,
			Finalized:       r.Finalized,
			Status:          stCode,
			StatusLabel:     stLabel,
			DurationLabel:   durLabel,
			StepCount:       stepCnt,
			ErrorCount:      errCnt,
			CreatedAt:       r.CreatedAt,
		})
	}

	sessStatus := contract.StepStatusCompleted
	sessStatusLabel := "Completed"
	sessClass := "is-completed"
	switch {
	case hasWaitingActiveFg || (hasWaitingActiveBg && !hasRunningActiveFg):
		sessStatus = contract.StepStatusWaitingForUser
		sessStatusLabel = "Waiting for user"
		sessClass = "is-waiting"
	case sg.Running:
		sessStatus = contract.StepStatusRunning
		sessStatusLabel = "Running"
		sessClass = "is-running"
	case sg.Killed:
		sessStatus = "killed"
		sessStatusLabel = "Killed"
		sessClass = "is-killed"
	case latestFgStatus == contract.StepStatusWaitingForUser:
		sessStatus = contract.StepStatusWaitingForUser
		sessStatusLabel = "Waiting for user"
		sessClass = "is-waiting"
	case hasErrorStatus:
		sessStatus = contract.StepStatusError
		sessStatusLabel = "Error"
		sessClass = "is-error"
	case hasQuota:
		sessStatus = contract.StepStatusQuotaExceeded
		sessStatusLabel = "Quota exceeded"
		sessClass = "is-quota"
	case hasStopped:
		sessStatus = contract.StepStatusStoppedByUser
		sessStatusLabel = "Stopped by user"
		sessClass = "is-stopped"
	}

	latestHref := "/app/sessions/" + url.PathEscape(sg.SessionID)
	if sg.LatestShareID != "" {
		latestHref = "/s/" + sg.LatestShareID
	} else if sg.LatestRunID != "" {
		latestHref = "/app/runs/" + sg.LatestRunID
	}

	hidden := 0
	shownMini := mini
	if maxPreviewRuns > 0 && len(mini) > maxPreviewRuns {
		hidden = len(mini) - maxPreviewRuns
		shownMini = mini[len(mini)-maxPreviewRuns:]
	}

	totTok := contract.ResolveTotalTokens(sg.InputTokens, sg.CacheReadTokens, sg.OutputTokens, sg.TotalTokens)
	if sg.StepCount > totalSteps {
		totalSteps = sg.StepCount
	}
	vis := sg.Visibility
	if vis == "" {
		vis = contract.VisPrivate
	}
	disc := sg.Discoverability
	if disc == "" {
		disc = contract.DiscHidden
	}

	var commitReady bool
	var commitBranch string
	if !sg.Running && latestFgRun != nil && latestFgRun.Finalized && cloudRunStatusAllowsCommitReady(latestFgRunStatus, latestFgRun.Killed) {
		if cr, cb := latestFgRun.CommitReadyState(); cr {
			commitReady = true
			commitBranch = firstNonEmptyLaunch(cb, contract.CleanCommitBranch(latestFgRun.GitBranch), contract.CleanCommitBranch(sg.GitBranch))
		}
	}

	return listedSession{
		SessionID:            sg.SessionID,
		ConversationID:       sg.ConversationID,
		HasDistinctConv:      sg.ConversationID != "" && sg.ConversationID != sg.SessionID,
		Title:                sg.Title,
		Href:                 "/app/sessions/" + url.PathEscape(sg.SessionID),
		RunsFilterHref:       "/app/runs?session_id=" + url.QueryEscape(sg.SessionID),
		LatestRunHref:        latestHref,
		CommitReady:          commitReady,
		CommitBranch:         commitBranch,
		LatestFgRunID:        latestFgRunID,
		OwnerEmail:           sg.OwnerEmail,
		Hostname:             sg.Hostname,
		Harness:              sg.Harness,
		Model:                sg.Model,
		GitRepo:              sg.GitRepo,
		GitBranch:            sg.GitBranch,
		RepoLabel:            formatRepoBranch(sg.GitRepo, sg.GitBranch),
		Workspace:            sg.Workspace,
		Visibility:           vis,
		Discoverability:      disc,
		MixedVisibility:      sg.MixedVisibility,
		MixedDiscoverability: sg.MixedDiscoverability,
		AgentNames:           sg.AgentNames,
		RunCount:             sg.RunCount,
		ForegroundCount:      sg.ForegroundCount,
		BackgroundCount:      sg.BackgroundCount,
		StepCount:            totalSteps,
		ScreenshotCount:      sg.ScreenshotCount,
		ErrorCount:           totalErrors,
		ErrorSummary:         contract.FormatErrorCount(totalErrors),
		TotalTokens:          totTok,
		TokenSummary:         contract.FormatTokenSummary(totTok),
		TokenDetail:          contract.FormatTokenBreakdown(sg.InputTokens, sg.CacheReadTokens, sg.OutputTokens, totTok),
		DurationMS:           totalDurMS,
		DurationLabel:        contract.FormatStepDuration(totalDurMS, sg.Running),
		LiveStartMS:          liveStartMS,
		Running:              sg.Running,
		Killed:               sg.Killed,
		Status:               sessStatus,
		StatusLabel:          sessStatusLabel,
		StatusClass:          sessClass,
		CreatedAt:            sg.CreatedAt,
		UpdatedAt:            sg.UpdatedAt,
		PreviewRuns:          shownMini,
		HiddenRunCount:       hidden,
	}
}

func (s *Server) sessionsPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		next := "/app/sessions"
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
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to see sessions")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeRead) {
		writeErr(w, http.StatusForbidden, "missing scope")
		return
	}

	s.scheduleStaleOrgReap(p.OrgID, time.Now().UTC())
	author := strings.TrimSpace(r.URL.Query().Get("author"))
	view := r.URL.Query().Get("view")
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
	harness := strings.TrimSpace(r.URL.Query().Get("harness"))
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	hostname := strings.TrimSpace(r.URL.Query().Get("hostname"))
	visibility := normalizeStepVisibilityFilter(r.URL.Query().Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(r.URL.Query().Get("discoverability"))
	rawStatus := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	statusFilter := normalizeStepStatusFilter(rawStatus)
	if rawStatus == "killed" {
		statusFilter = "killed"
	}
	includeEmpty := r.URL.Query().Get("empty") == "1"
	page := parsePositiveIntParam(r.URL.Query().Get("page"), 1, 1, 1000)
	pageSize := parsePositiveIntParam(r.URL.Query().Get("limit"), 30, 1, 100)

	now := time.Now().UTC()
	baseFilter := tenant.StepFilter{
		Limit:        1500,
		MaxLimit:     1500,
		Mine:         view == "mine" && !sharedAll,
		Squad:        view == "squad",
		Team:         view == "team",
		Org:          view == "org",
		Author:       author,
		Harness:      harness,
		Model:        model,
		Hostname:     hostname,
		Query:        query,
		PromptsOnly:  scope == "prompts",
		IncludeEmpty: includeEmpty,
	}
	runs, err := s.accounts.ListSteps(r.Context(), p, baseFilter)
	if err != nil {
		s.failPage(w, r, err)
		return
	}
	s.backfillShares(r.Context(), p, runs)
	statsBatch, _ := s.buildRunListStatsBatchMode(r.Context(), p.OrgID, runs, now, false)
	statsByID := make(map[string]runStats, len(runs))
	for i := range runs {
		st := statsBatch[i]
		if runs[i].Harness == "" && st.Harness != "" {
			runs[i].Harness = st.Harness
		}
		if runs[i].Model == "" && st.Model != "" {
			runs[i].Model = st.Model
		}
		if runs[i].Hostname == "" && st.Hostname != "" {
			runs[i].Hostname = st.Hostname
		}
		runs[i].ErrorCount = st.ErrorCount
		statsByID[runs[i].ID] = st
	}

	var foundHits map[string]tenant.SearchHit
	if query != "" && len(runs) > 0 {
		var herr error
		foundHits, herr = s.accounts.SearchHits(r.Context(), p, runs, query, scope == "prompts")
		if herr != nil {
			log.Printf("sessions search hits: %v", herr)
		}
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	launchesDisabled := s.accounts != nil && s.accounts.OrgLaunchesDisabled(r.Context(), p.OrgID)
	grouped := tenant.GroupRunsIntoSessions(runs)
	sessions := make([]listedSession, 0, len(grouped))
	anyOwned := false
	for _, sg := range grouped {
		ls := buildListedSession(sg, statsByID, query, 5)
		if query != "" && len(foundHits) > 0 {
			attachSessionSearchHits(&ls, sg, foundHits, query)
		}
		ls.CanManage = callerEmail != "" && strings.EqualFold(callerEmail, sg.OwnerEmail)
		allOwned := allRunsOwnedBy(sg.Runs, callerEmail)
		ls.Launch = contract.BuildLaunchResumeLink(ls.SessionID, ls.ConversationID, sg.LatestRunID, ls.Harness, ls.Hostname, allOwned)
		ls.LaunchHref = ls.Launch.Href
		if launchesDisabled || !allOwned {
			ls.CommitReady = false
			ls.CommitBranch = ""
		}
		if statusFilter != "" && ls.Status != statusFilter {
			continue
		}
		if visibility != "" && !strings.EqualFold(ls.Visibility, visibility) {
			continue
		}
		if discoverability != "" && !strings.EqualFold(ls.Discoverability, discoverability) {
			continue
		}
		if ls.CanManage {
			anyOwned = true
		}
		sessions = append(sessions, ls)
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
	if len(pagedSessions) > 0 && !launchesDisabled {
		sids := make([]string, 0, len(pagedSessions))
		for _, ps := range pagedSessions {
			if ps.CommitReady && ps.SessionID != "" && !strings.HasPrefix(ps.SessionID, "run:") {
				sids = append(sids, ps.SessionID)
			}
		}
		var latestFgBySess map[string]string
		if len(sids) > 0 && s.accounts != nil {
			latestFgBySess = s.accounts.LatestForegroundRunIDs(r.Context(), p.OrgID, sids)
		}
		for i := range pagedSessions {
			ps := &pagedSessions[i]
			if !ps.CommitReady {
				continue
			}
			if latestID := latestFgBySess[ps.SessionID]; latestID != "" && latestID != ps.LatestFgRunID {
				ps.CommitReady = false
				ps.CommitBranch = ""
				continue
			}
			ca := contract.BuildCommitActionLinks(true, ps.SessionID, ps.LatestFgRunID, ps.Harness, ps.Hostname, cleanLocalWorkspacePath(ps.Workspace), ps.CommitBranch, true)
			if ca.Ready {
				ps.CommitActions = ca
				ps.CommitActionsHTML = viewer.RenderCommitReadyMenuHTML(ca, "btn-xs")
			} else {
				ps.CommitReady = false
				ps.CommitBranch = ""
			}
		}
	}
	anyOwned = false
	for _, ls := range pagedSessions {
		if ls.CanManage {
			anyOwned = true
			break
		}
	}
	rangeStart, rangeEnd := 0, 0
	if len(pagedSessions) > 0 {
		rangeStart = startIdx + 1
		rangeEnd = endIdx
	}

	if wantsJSON(r) {
		s.populateListedSessionsPlugins(r.Context(), p, pagedSessions, now)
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

	var authors, harnesses, models, hostnames []string
	var loadWG sync.WaitGroup
	loadWG.Add(2)
	go func() {
		defer loadWG.Done()
		s.populateListedSessionsPlugins(r.Context(), p, pagedSessions, now)
	}()
	go func() {
		defer loadWG.Done()
		authors, harnesses, models, hostnames, _ = s.accounts.StepFilterOptionsWithHosts(r.Context(), p)
	}()
	loadWG.Wait()
	harnesses = ensureOptionPresent(harnesses, harness)
	models = ensureOptionPresent(models, model)
	hostnames = ensureOptionPresent(hostnames, hostname)
	filter := sessionsFilterState{
		View:            view,
		Author:          author,
		Query:           query,
		Scope:           scope,
		Harness:         harness,
		Model:           model,
		Hostname:        hostname,
		Visibility:      visibility,
		Discoverability: discoverability,
		Status:          statusFilter,
		Empty:           includeEmpty,
	}
	s.sweepGCBackground(p.OrgID)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", stepsPageCSP())
	compressHTML(w)
	if err := sessionsPageTmpl.Execute(w, map[string]any{
		"View":            view,
		"Author":          author,
		"Query":           query,
		"Scope":           scope,
		"Harness":         harness,
		"Model":           model,
		"Hostname":        hostname,
		"Visibility":      visibility,
		"Discoverability": discoverability,
		"Status":          statusFilter,
		"Empty":           includeEmpty,
		"Sessions":        pagedSessions,
		"Total":           totalSessions,
		"Page":            page,
		"PageSize":        pageSize,
		"TotalPages":      totalPages,
		"HasPrev":         page > 1,
		"HasNext":         page < totalPages,
		"PrevPage":        page - 1,
		"NextPage":        page + 1,
		"RangeStart":      rangeStart,
		"RangeEnd":        rangeEnd,
		"AnyOwned":        anyOwned,
		"Authors":         authors,
		"Harnesses":       harnesses,
		"Models":          models,
		"Hostnames":       hostnames,
		"Filter":          filter,
		"Header":          s.pageHeader(r, "sessions"),
	}); err != nil {
		log.Printf("sessions page: %v", err)
	}
}

func (s *Server) sessionDetailPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" || len(sessionID) > 128 {
		http.NotFound(w, r)
		return
	}
	if shareID, isExt := tenant.ParseExternalShareID(sessionID); isExt {
		http.Redirect(w, r, "/s/"+url.PathEscape(shareID), http.StatusFound)
		return
	}
	p, ok := s.optionalPrincipal(r)
	if ok && !p.Session && !p.Has(tenant.ScopeRead) {
		ok = false
		p = tenant.Principal{}
	}
	var runs []tenant.RunMeta
	if ok {
		s.scheduleStaleOrgReap(p.OrgID, time.Now().UTC())
		loaded, err := s.accounts.SessionRuns(r.Context(), p, sessionID)
		if err != nil && !errors.Is(err, tenant.ErrNotFound) {
			s.failPage(w, r, err)
			return
		}
		runs = loaded
	}
	if len(runs) == 0 {
		if pubRuns, perr := s.accounts.PublicSessionRuns(r.Context(), sessionID); perr == nil && len(pubRuns) > 0 {
			runs = pubRuns
		}
	}
	if len(runs) == 0 {
		if !ok {
			if s.sessionEmail(r) != "" {
				if wantsJSON(r) {
					writeErr(w, http.StatusForbidden, "forbidden")
					return
				}
				s.writeGate(w, r, http.StatusForbidden, "This session is not shared with you")
				return
			}
			next := "/app/sessions/" + url.PathEscape(sessionID)
			if s.beginBrowserLogin(w, r, next) {
				return
			}
			if wantsJSON(r) {
				writeErr(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this session")
			return
		}
		if s.accounts.SessionHasAnyRun(r.Context(), p.OrgID, sessionID) {
			if wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
				return
			}
			s.writeGate(w, r, http.StatusForbidden, "This session is not shared with you")
			return
		}
		http.NotFound(w, r)
		return
	}

	now := time.Now().UTC()
	runsOrgID := p.OrgID
	if runs[0].OrgID != "" {
		runsOrgID = runs[0].OrgID
	}
	if runsOrgID != "" {
		s.backfillShares(r.Context(), tenant.Principal{OrgID: runsOrgID, Email: runs[0].OwnerEmail, Scopes: map[string]bool{tenant.ScopeWrite: true}}, runs)
	}
	statsBatch := s.buildRunListStatsBatch(r.Context(), runsOrgID, runs, now)
	statsByID := make(map[string]runStats, len(runs))
	for i := range runs {
		st := statsBatch[i]
		if runs[i].Harness == "" && st.Harness != "" {
			runs[i].Harness = st.Harness
		}
		if runs[i].Model == "" && st.Model != "" {
			runs[i].Model = st.Model
		}
		if runs[i].Hostname == "" && st.Hostname != "" {
			runs[i].Hostname = st.Hostname
		}
		runs[i].ErrorCount = st.ErrorCount
		statsByID[runs[i].ID] = st
	}

	grouped := tenant.GroupRunsIntoSessions(runs)
	var mainGroup tenant.SessionGroup
	if len(grouped) > 0 {
		mainGroup = grouped[0]
		// Merge any secondary unlinked groups if SessionRuns matched across conversation_id.
		if len(grouped) > 1 {
			mainGroup.Runs = runs
			mainGroup.RunCount = len(runs)
		}
	}
	email := strings.ToLower(strings.TrimSpace(p.Email))
	signedIn := ok && strings.TrimSpace(email) != ""
	canLaunch := signedIn && p.OrgID != "" && p.OrgID == runsOrgID && p.UploadRun == ""
	sessionAllOwned := canLaunch && allRunsOwnedBy(runs, email)
	sessionSummary := buildListedSession(mainGroup, statsByID, "", 0)
	// Sort runs latest-first on the specific session detail view (JSON + HTML).
	slices.Reverse(sessionSummary.PreviewRuns)
	sessionSummary.CanManage = ok && email != "" && p.OrgID == runsOrgID && strings.EqualFold(email, sessionSummary.OwnerEmail)
	launchesDisabled := s.accounts != nil && p.OrgID != "" && s.accounts.OrgLaunchesDisabled(r.Context(), p.OrgID)
	if canLaunch {
		sessionSummary.Launch = contract.BuildLaunchResumeLink(sessionSummary.SessionID, sessionSummary.ConversationID, mainGroup.LatestRunID, sessionSummary.Harness, sessionSummary.Hostname, sessionAllOwned)
		sessionSummary.LaunchHref = sessionSummary.Launch.Href
	}
	if canLaunch && !launchesDisabled && sessionAllOwned && sessionSummary.CommitReady {
		ca := contract.BuildCommitActionLinks(true, sessionSummary.SessionID, sessionSummary.LatestFgRunID, sessionSummary.Harness, sessionSummary.Hostname, cleanLocalWorkspacePath(sessionSummary.Workspace), sessionSummary.CommitBranch, true)
		if ca.Ready {
			sessionSummary.CommitActions = ca
			sessionSummary.CommitActionsHTML = viewer.RenderCommitReadyMenuHTML(ca, "btn-xs")
		} else {
			sessionSummary.CommitReady = false
			sessionSummary.CommitBranch = ""
		}
	} else {
		sessionSummary.CommitReady = false
		sessionSummary.CommitBranch = ""
	}
	var sessionPluginEval *tenant.PluginAccessEvaluator
	if ok && p.OrgID == runsOrgID {
		one := []listedSession{sessionSummary}
		sessionPluginEval = s.populateListedSessionsPlugins(r.Context(), p, one, now)
		sessionSummary = one[0]
	}

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, sessionSummary)
		return
	}

	var retentionOrg tenant.Org
	hasRetention := false
	if ok && p.OrgID == runsOrgID {
		if org, oerr := s.cachedOrg(r.Context(), runsOrgID, now); oerr == nil {
			retentionOrg = org
			hasRetention = true
		}
	}

	runCards := make([]listedStep, len(runs))
	for i, run := range runs {
		label := strings.TrimSpace(run.Name)
		if label == "" {
			label = contract.PromptTitle(run.Prompt)
		}
		if label == "" {
			label = fmt.Sprintf("Run %d", i+1)
		}
		owned := ok && email != "" && p.OrgID == runsOrgID && strings.EqualFold(email, run.OwnerEmail)
		var expires, expiresShort, expiresAt, expiresTitle string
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
		st := statsByID[run.ID]
		durLabel := contract.FormatStepDuration(st.DurationMS, !run.Finalized)
		runTot := contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens)
		if run.Visibility == "" {
			run.Visibility = contract.VisPrivate
		}
		if run.Discoverability == "" {
			run.Discoverability = contract.DiscHidden
		}
		var runLaunch contract.LaunchResumeLink
		var runCommitReady bool
		var runCommitBranch string
		var runCommitActions contract.CommitActionLinks
		var runCommitActionsHTML template.HTML
		if canLaunch {
			conv := run.ConversationID
			har := run.Harness
			host := run.Hostname
			if har == "" {
				har = sessionSummary.Harness
			}
			runCanNative := owned
			if run.SessionID != "" && !strings.HasPrefix(run.SessionID, "run:") {
				runCanNative = sessionAllOwned
			}
			if runCanNative {
				if conv == "" {
					conv = sessionSummary.ConversationID
				}
				if host == "" {
					host = sessionSummary.Hostname
				}
			}
			runLaunch = contract.BuildLaunchResumeLink(run.SessionID, conv, run.ID, har, host, runCanNative)
			if sessionSummary.CommitReady && run.ID == sessionSummary.LatestFgRunID && owned {
				_, cb := run.CommitReadyState()
				runCommitBranch = firstNonEmptyLaunch(cb, sessionSummary.CommitBranch, contract.CleanCommitBranch(run.GitBranch))
				ws := cleanLocalWorkspacePath(firstNonEmptyLaunch(run.Workspace, sessionSummary.Workspace))
				ca := contract.BuildCommitActionLinks(true, firstNonEmptyLaunch(run.SessionID, sessionSummary.SessionID), run.ID, har, host, ws, runCommitBranch, true)
				if ca.Ready {
					runCommitReady = true
					runCommitActions = ca
					runCommitActionsHTML = viewer.RenderCommitReadyMenuHTML(ca, "btn-xs")
				}
			}
		}
		runCards[i] = listedStep{
			RunMeta:           run,
			Owned:             owned,
			Label:             label,
			Launch:            runLaunch,
			CommitReady:       runCommitReady,
			CommitBranch:      runCommitBranch,
			CommitActions:     runCommitActions,
			CommitActionsHTML: runCommitActionsHTML,
			Expires:          expires,
			ExpiresShort:     expiresShort,
			ExpiresAt:        expiresAt,
			ExpiresTitle:     expiresTitle,
			PreviewText:      previewCaption(run, label),
			Preview:          st.Preview,
			EntryCount:       st.EntryCount,
			ErrorCount:       st.ErrorCount,
			ErrorSummary:     st.ErrorSummary,
			ErrorDetail:      st.ErrorDetail,
			TotalTokensVal:   runTot,
			TokenSummary:     contract.FormatTokenSummary(runTot),
			TokenDetail:      contract.FormatTokenBreakdown(run.InputTokens, run.CacheReadTokens, run.OutputTokens, runTot),
			DurationMS:       st.DurationMS,
			DurationLabel:    durLabel,
			LiveStartMS:      st.LiveStartMS,
			UpdatedAt:        st.UpdatedAt,
			FinalizedAt:      st.FinalizedAt,
			StepStatus:       st.StepStatus,
			StepStatusLabel:  st.StepStatusLabel,
			StepStatusDetail: st.StepStatusDetail,
			StepStatusTitle:  stepStatusTitle(st.StepStatus, st.StepStatusLabel, st.StepStatusDetail, durLabel),
		}
	}
	sort.SliceStable(runCards, func(i, j int) bool {
		if runCards[i].CreatedUnix != runCards[j].CreatedUnix {
			return runCards[i].CreatedUnix > runCards[j].CreatedUnix
		}
		return runCards[i].ID > runCards[j].ID
	})

	if ok && p.OrgID == runsOrgID {
		s.populateListedStepsPlugins(r.Context(), p, runCards, now, sessionPluginEval, false)
	}

	detailView := "mine"
	detailAuthor := ""
	if sessionSummary.OwnerEmail != "" && (!ok || email == "" || !strings.EqualFold(email, sessionSummary.OwnerEmail)) {
		switch sessionSummary.Discoverability {
		case tenant.DiscSquad, tenant.DiscTeam, tenant.DiscOrg:
			detailView = sessionSummary.Discoverability
		default:
			detailView = "shared"
			detailAuthor = sessionSummary.OwnerEmail
		}
	}
	sessFilter := sessionsFilterState{View: detailView, Author: detailAuthor}
	runsFilter := stepsFilterState{View: detailView, Author: detailAuthor}

	detailQuery := strings.TrimSpace(r.URL.Query().Get("q"))
	detailScope := r.URL.Query().Get("in")
	if detailScope != "prompts" {
		detailScope = ""
	}
	var detailHits map[string]*searchHitView
	if detailQuery != "" && runsOrgID != "" && len(runs) > 0 {
		hitP := p
		if !ok || hitP.OrgID != runsOrgID {
			hitP = tenant.Principal{OrgID: runsOrgID, Email: runs[0].OwnerEmail, Scopes: map[string]bool{tenant.ScopeRead: true}}
		}
		if found, herr := s.accounts.SearchHits(r.Context(), hitP, runs, detailQuery, detailScope == "prompts"); herr == nil && len(found) > 0 {
			hmap := make(map[string]*searchHitView, len(found))
			for id, h := range found {
				if v := newSearchHitView(h, detailQuery); v != nil {
					hmap[id] = v
				}
			}
			detailHits = hmap
		}
	}

	var publicBanner template.HTML
	if !signedIn && strings.EqualFold(strings.TrimSpace(sessionSummary.Visibility), contract.VisPublic) {
		firstStepURL := ""
		for _, rc := range runCards {
			if rc.ShareID != "" {
				firstStepURL = "/s/" + url.PathEscape(rc.ShareID)
				break
			}
		}
		publicBanner = template.HTML(publicDemoBannerHTML(
			"Public session",
			"Inspect every step, screenshot, and tool call from AI coding runs — free tier, no card required.",
			false,
		) + s.buildPublicDemoWizardScript(r.Context(), "session", runsOrgID, sessionID, firstStepURL))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	sessionAgentInstr := viewer.CloudReplayAgentInstructions(s.agentMCPEndpoint(r), "session", sessionSummary.SessionID)
	w.Header().Set("Content-Security-Policy", stepsPageCSP())
	compressHTML(w)
	if err := sessionDetailTmpl.Execute(w, map[string]any{
		"Session":        sessionSummary,
		"Runs":           runCards,
		"Query":          detailQuery,
		"Scope":          detailScope,
		"Hits":           detailHits,
		"SessionsFilter": sessFilter,
		"RunsFilter":     runsFilter,
		"SignedIn":       signedIn,
		"CanLaunch":      canLaunch,
		"PublicBanner":   publicBanner,
		"Header":         s.publicOrPageHeader(r, "sessions", r.URL.RequestURI()),
		"AgentMeta":      template.HTML(viewer.AgentMCPMetaTag(sessionAgentInstr)),
		"AgentHint":      template.HTML(viewer.AgentMCPHiddenBlock(sessionAgentInstr)),
	}); err != nil {
		log.Printf("session detail page: %v", err)
	}
}

func (s *Server) patchSession(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" || len(sessionID) > 128 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	email := s.uiEmail(r)
	p, ok := s.optionalPrincipal(r)
	if email == "" && !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) || strings.TrimSpace(p.Email) == "" {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	var body struct {
		Visibility      string `json:"visibility"`
		Discoverability string `json:"discoverability"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.Visibility == "" && body.Discoverability == "" {
		writeErr(w, http.StatusBadRequest, "visibility or discoverability is required")
		return
	}
	if body.Visibility != "" && !contract.ValidVisibility(body.Visibility) {
		writeErr(w, http.StatusBadRequest, "visibility must be private, squad, team, org, or public")
		return
	}
	if body.Discoverability != "" && !contract.ValidDiscoverability(body.Discoverability) {
		writeErr(w, http.StatusBadRequest, "discoverability must be hidden, squad, team, or org")
		return
	}
	updatedRuns, err := s.accounts.SetSessionAccess(r.Context(), p, sessionID, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrScope):
			writeErr(w, http.StatusBadRequest, "discoverability cannot exceed visibility")
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, tenant.ErrNotFound):
			writeErr(w, http.StatusNotFound, "not found")
		default:
			s.fail(w, err)
		}
		return
	}
	if err := s.syncUpdatedSessionShares(r.Context(), p, updatedRuns, body.Visibility != ""); err != nil {
		s.fail(w, err)
		return
	}
	grouped := tenant.GroupRunsIntoSessions(updatedRuns)
	resVis := body.Visibility
	resDisc := body.Discoverability
	mixedVis := false
	mixedDisc := false
	if len(grouped) > 0 {
		resVis = grouped[0].Visibility
		resDisc = grouped[0].Discoverability
		mixedVis = grouped[0].MixedVisibility
		mixedDisc = grouped[0].MixedDiscoverability
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":            sessionID,
		"visibility":            resVis,
		"discoverability":       resDisc,
		"mixed_visibility":      mixedVis,
		"mixed_discoverability": mixedDisc,
		"updated_runs":          len(updatedRuns),
	})
}

func attachSessionSearchHits(ls *listedSession, sg tenant.SessionGroup, foundHits map[string]tenant.SearchHit, query string) {
	if ls == nil || len(foundHits) == 0 || query == "" {
		return
	}
	var (
		bestHit     tenant.SearchHit
		bestRun     tenant.RunMeta
		hasBest     bool
		bestRank    int
		bestIsBg    bool
	)
	for _, r := range sg.Runs {
		h, ok := foundHits[r.ID]
		if !ok {
			continue
		}
		rk := h.Rank()
		if !hasBest ||
			rk < bestRank ||
			(rk == bestRank && bestIsBg && !r.IsBackground) ||
			(rk == bestRank && bestIsBg == r.IsBackground && r.CreatedUnix >= bestRun.CreatedUnix) {
			bestHit = h
			bestRun = r
			hasBest = true
			bestRank = rk
			bestIsBg = r.IsBackground
		}
	}
	if hasBest {
		if view := newSearchHitView(bestHit, query); view != nil {
			lbl := strings.TrimSpace(bestRun.Name)
			if lbl == "" {
				lbl = contract.PromptTitle(bestRun.Prompt)
			}
			if lbl == "" {
				lbl = bestRun.ID
			}
			href := "/app/runs/" + bestRun.ID
			if bestRun.ShareID != "" {
				href = "/s/" + bestRun.ShareID
			}
			view.RunID = bestRun.ID
			view.RunLabel = lbl
			view.RunHref = appendQueryParam(href, query)
			ls.SearchHit = view
		}
	}
	for i := range ls.PreviewRuns {
		if rh, ok := foundHits[ls.PreviewRuns[i].ID]; ok {
			ls.PreviewRuns[i].SearchHit = newSearchHitView(rh, query)
		}
	}
}

func allRunsOwnedBy(runs []tenant.RunMeta, callerEmail string) bool {
	email := strings.TrimSpace(callerEmail)
	if email == "" || len(runs) == 0 {
		return false
	}
	for _, r := range runs {
		if !strings.EqualFold(strings.TrimSpace(r.OwnerEmail), email) {
			return false
		}
	}
	return true
}

func runCountLabel(n int) string {
	if n == 1 {
		return "1 run"
	}
	return strconv.Itoa(n) + " runs"
}

var sessionsTemplateFuncs = template.FuncMap{
	"eqFold":               strings.EqualFold,
	"runCountLabel":        runCountLabel,
	"momentCountLabel":     momentCountLabel,
	"stepStatusClass":      stepStatusClass,
	"stepStatusIcon":       stepStatusIcon,
	"stepErrorIcon":        stepErrorIcon,
	"launchResumeIcon":     launchResumeIcon,
	"statusFilterDisplay":  statusFilterDisplay,
	"visibilityTitle":      visibilityExplainTitle,
	"discoverabilityTitle": discoverabilityExplainTitle,
	"backgroundBadge":      backgroundBadgeLabel,
	"previewPromptBadge":   previewPromptBadge,
	"repoLabel":            formatRepoBranch,
	"stepHref":             appendQueryParam,
	"snippetShort": func(s string) string {
		r := []rune(strings.TrimSpace(s))
		if len(r) > 40 {
			return string(r[:40]) + "…"
		}
		return string(r)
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

var sessionsPageTmpl = template.Must(template.New("sessions").Funcs(sessionsTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Sessions</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
<section class="card steps-toolbar">
<div class="steps-toolbar-top">
<div class="steps-heading-group">
<div class="steps-heading"><h1>Sessions</h1>{{if gt .Total 0}}<span class="count-pill">{{.Total}}</span>{{end}}</div>
<div class="steps-scope-row"><span class="steps-scope-desc">{{if eq .View "squad"}}Shared sessions listed in your squads{{else if eq .View "team"}}Shared sessions listed in your teams{{else if eq .View "org"}}Shared sessions listed across your organization{{else if eq .View "shared"}}Shared sessions recorded by {{.Author}}{{else}}Agent conversations grouping multi-turn prompts, subagents, and background tasks{{end}}</span><details class="steps-guide"><summary>Filter &amp; sharing guide</summary><div class="steps-guide-grid"><div class="guide-item"><strong>Feed (Mine / Squad / Team / Org)</strong><span>Chooses which feed you browse. <code>Mine</code> shows everything you recorded; shared feeds show sessions listed for that group.</span></div><div class="guide-item"><strong>Link access (Visibility)</strong><span>Controls who can open the session &amp; its runs by URL: <code>private</code> (you), <code>squad</code>, <code>team</code>, <code>org</code>, or <code>public</code> (anyone).</span></div><div class="guide-item"><strong>Listed in (Discoverability)</strong><span>Controls whether a shared session appears in Squad/Team/Org feeds &amp; search, or stays <code>hidden</code> (unlisted, direct-link only).</span></div><div class="guide-item"><strong>Session-wide controls</strong><span>Updating visibility or discoverability on a session applies across all runs and subagents in that conversation, plus future runs in the session.</span></div></div></details>` + searchSyntaxGuideHTML + `</div>
</div>
<nav class="steps-views" aria-label="Session filter"><div class="seg" role="group" aria-label="Feed scope"><a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}" title="All sessions you recorded (including private and unlisted)">Mine</a><a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}" title="Sessions shared and listed in your squads">Squad</a><a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}" title="Sessions shared and listed in your teams">Team</a><a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}" title="Sessions shared and listed across your organization">Org</a></div></nav>
</div>
<form id="sessions-filter-form" class="steps-search" method="GET" action="/app/sessions" role="search">
{{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
{{if .Empty}}<input type="hidden" name="empty" value="1">{{end}}
<div class="steps-search-row">
<div class="search-combo">
<svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
<input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search sessions, titles, prompts, tools, commands… (&quot;exact&quot;, OR, -exclude, tool:…)" autocomplete="off" aria-label="Search sessions">
<select class="input-scope" name="in" aria-label="Search in" title="Choose whether text search matches all session events or prompts only"><option value=""{{if not .Scope}} selected{{end}}>in: Everything</option><option value="prompts"{{if eq .Scope "prompts"}} selected{{end}}>in: Prompts only</option></select>
<button type="submit" class="btn-search-go">Search</button>
</div>
{{if .Filter.HasActiveFilters}}<div class="steps-quick-toggles">
<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>
</div>{{end}}
</div>
<div class="steps-facets-row">
<label class="facet-pill{{if .Status}} is-active{{end}}" title="Execution status — live running sessions vs terminal outcomes"><span class="facet-kicker">Status</span><select class="input-status" name="status" data-autosubmit="1" aria-label="Status"><option value=""{{if not .Status}} selected{{end}}>Any status</option><option value="running"{{if eq .Status "running"}} selected{{end}}>Running (live)</option><option value="waiting_for_user"{{if eq .Status "waiting_for_user"}} selected{{end}}>Waiting for user</option><option value="killed"{{if eq .Status "killed"}} selected{{end}}>Killed</option><option value="completed"{{if eq .Status "completed"}} selected{{end}}>Completed</option><option value="error"{{if eq .Status "error"}} selected{{end}}>Error / failed</option><option value="quota_exceeded"{{if eq .Status "quota_exceeded"}} selected{{end}}>Quota exceeded</option><option value="stopped_by_user"{{if eq .Status "stopped_by_user"}} selected{{end}}>Stopped by user</option></select></label>
<label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility) — who can open the session &amp; its runs"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
<label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability — where this session is listed in shared feeds &amp; search"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
<label class="facet-pill{{if .Harness}} is-active{{end}}"><span class="facet-kicker">Harness</span><select class="input-harness" name="harness" data-autosubmit="1" aria-label="Harness"><option value=""{{if not .Harness}} selected{{end}}>All harnesses</option>{{range .Harnesses}}<option value="{{.}}"{{if eqFold $.Harness .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Model}} is-active{{end}}"><span class="facet-kicker">Model</span><select class="input-model" name="model" data-autosubmit="1" aria-label="Model"><option value=""{{if not .Model}} selected{{end}}>All models</option>{{range .Models}}<option value="{{.}}"{{if eqFold $.Model .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill{{if .Hostname}} is-active{{end}}"><span class="facet-kicker">Host</span><select class="input-hostname" name="hostname" data-autosubmit="1" aria-label="Hostname"><option value=""{{if not .Hostname}} selected{{end}}>All hosts</option>{{range .Hostnames}}<option value="{{.}}"{{if eqFold $.Hostname .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by session owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="session-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
<datalist id="session-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
</div>
</form>
{{if or .Query .Filter.HasActiveFilters}}<div class="active-filter-strip"><p class="search-summary muted">{{if gt .Total 0}}{{.Total}} {{if eq .Total 1}}session{{else}}sessions{{end}}{{else}}No sessions{{end}}{{if .Query}} {{if eq .Scope "prompts"}}with a prompt matching{{else}}matching{{end}} <b>{{.Query}}</b>{{end}} in {{if eq .View "squad"}}{{if .Author}}{{.Author}}'s squad sessions{{else}}squad sessions{{end}}{{else if eq .View "team"}}{{if .Author}}{{.Author}}'s team sessions{{else}}team sessions{{end}}{{else if eq .View "org"}}{{if .Author}}{{.Author}}'s org sessions{{else}}org sessions{{end}}{{else if eq .View "shared"}}{{if .Author}}{{.Author}}'s shared sessions{{else}}shared sessions{{end}}{{else}}your sessions{{end}}</p><div class="active-filter-pills">{{if .Query}}<a class="active-pill" href="{{.Filter.WithoutQuery}}" title="Remove search query"><span>Query: {{.Query}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Status}}<a class="active-pill" href="{{.Filter.WithStatus .Status}}" title="Remove status filter"><span>Status: {{statusFilterDisplay .Status}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Visibility}}<a class="active-pill" href="{{.Filter.WithVisibility .Visibility}}" title="Remove visibility filter"><span>Access: {{.Visibility}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Discoverability}}<a class="active-pill" href="{{.Filter.WithDiscoverability .Discoverability}}" title="Remove discoverability filter"><span>Listed: {{.Discoverability}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Harness}}<a class="active-pill" href="{{.Filter.WithHarness .Harness}}" title="Remove harness filter"><span>Harness: {{.Harness}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Model}}<a class="active-pill" href="{{.Filter.WithModel .Model}}" title="Remove model filter"><span>Model: {{.Model}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Hostname}}<a class="active-pill" href="{{.Filter.WithHostname .Hostname}}" title="Remove hostname filter"><span>Host: {{.Hostname}}</span><i aria-hidden="true">×</i></a>{{end}}{{if .Author}}<a class="active-pill" href="{{.Filter.WithoutAuthor}}" title="Remove author filter"><span>Author: {{.Author}}</span><i aria-hidden="true">×</i></a>{{end}}</div></div>{{end}}
</section>
{{if not .Sessions}}<section class="card empty"><svg viewBox="0 0 32 32" aria-hidden="true"><rect x="4" y="6" width="24" height="16" rx="3" fill="none" stroke="currentColor" stroke-width="2"/><circle cx="11" cy="14" r="2" fill="currentColor"/></svg>{{if .Filter.HasActiveFilters}}<h2>No matching sessions</h2><p class="muted">Try relaxing one of the active filters or <a href="{{.Filter.Clear}}">clearing all filters</a>.</p>{{else}}<h2>No sessions yet</h2><p class="muted">When an agent starts a conversation and records runs, its session appears here.</p>{{end}}</section>{{else}}
{{if .AnyOwned}}<form id="bulk-delete" method="POST" action="/app/sessions/delete" class="bulk-bar" data-selected="false" data-bulk-noun="session"><input type="hidden" name="return_to" value="{{.Filter.Href}}"><div class="bulk-bar-left"><button id="bulk-toggle-all" class="ghost btn-xs bulk-select-btn" type="button">Select all</button><span class="bulk-hint" data-bulk-status>Select owned sessions to delete in bulk</span></div><button class="bad bulk-btn" type="submit" disabled><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete selected</span></button></form>{{end}}
{{$q := .Query}}{{$returnTo := .Filter.Href}}
<ul class="sessions-list" data-sessions-list>
{{range .Sessions}}
{{$sess := .}}
<li class="card session-card{{if .Running}} is-running{{end}}{{if eq .Status "waiting_for_user"}} is-waiting{{end}}" data-session-id="{{.SessionID}}" data-session-status="{{.Status}}">
<div class="session-head">
<div class="session-title-group">
<h2 class="session-title"><a href="{{stepHref .Href $q}}">{{.Title}}</a></h2>
<p class="session-subline muted">
<code class="session-id-code" title="Session ID">{{.SessionID}}</code>
{{if .HasDistinctConv}}<code class="session-id-code" title="Conversation ID">conv:{{.ConversationID}}</code>{{end}}
{{if .OwnerEmail}}<span>· {{.OwnerEmail}}</span>{{end}}
{{if .Hostname}}<span>· <a class="step-host-link{{if eqFold $.Hostname .Hostname}} is-active{{end}}" href="{{$.Filter.WithHostname .Hostname}}" title="{{if eqFold $.Hostname .Hostname}}Clear hostname filter ({{.Hostname}}){{else}}Filter sessions by host: {{.Hostname}}{{end}}">{{.Hostname}}</a></span>{{end}}
<span>· updated <time class="localtime" datetime="{{.UpdatedAt}}">{{when .UpdatedAt}} UTC</time></span>
</p>
</div>
<div class="row">
{{if .CanManage}}<div class="session-access-controls" data-session-access="{{.SessionID}}">
<label class="ctrl-pill ctrl-pill-sm" title="Session link access (Visibility) — updates all runs in this session"><span class="ctrl-label">Visibility</span><select class="js-session-vis" data-session-id="{{.SessionID}}" aria-label="Session visibility"><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option></select></label>
<label class="ctrl-pill ctrl-pill-sm" title="Session feed listing (Discoverability) — lists session runs in shared feeds"><span class="ctrl-label">Discoverability</span><select class="js-session-disc" data-session-id="{{.SessionID}}" aria-label="Session discoverability"><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option></select></label>
<span class="access-save-note" data-access-status hidden></span>
</div>{{end}}
{{.CommitActionsHTML}}
{{if .Launch.Href}}<a class="ghost btn btn-xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.Label}}</span></a>{{end}}
<a class="ghost btn btn-xs" href="{{stepHref .Href $q}}">Session details</a>
<button type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy session URL">Copy URL</button>
<button type="button" class="ghost btn btn-xs share-url-btn js-share-item" data-share-kind="session" data-share-url="{{.Href}}" data-share-title="{{.Title}}" data-session-id="{{.SessionID}}" data-visibility="{{.Visibility}}" data-discoverability="{{.Discoverability}}" data-can-manage="{{if .CanManage}}true{{else}}false{{end}}" aria-haspopup="dialog" title="Share session">Share</button>
{{if .LastLookSubscribed}}<span class="lastlook-action-slot" data-lastlook-box="{{.SessionID}}">{{if eq .LastLookStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" data-lastlook-link href="{{.LastLookHref}}" title="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof" data-plugin-tip="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof">✦ LastLook →</a>{{else if or (eq .LastLookStatus "queued") (eq .LastLookStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" data-lastlook-pending href="{{.LastLookHref}}" title="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready" data-plugin-tip="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready">⟳ Ready soon…</a>{{else if and .LastLookEnabled (not .Running)}}<form method="POST" action="/app/marketplace/lastlook/request" class="js-lastlook-request-form" data-lastlook-session-id="{{.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this session" data-plugin-tip="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this session">✦ LastLook session</button></form>{{end}}<span class="lastlook-soon-inline" data-lastlook-note hidden></span></span>{{end}}
{{if .LoreSubscribed}}<span class="lastlook-action-slot" data-lore-box="{{.SessionID}}">{{if eq .LoreStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" data-lore-link href="{{.LoreHref}}" title="ADR — Open the Architecture Decision Record (context, diagram, rejected options, and trade-offs) for this session" data-plugin-tip="ADR — Open the Architecture Decision Record (context, diagram, rejected options, and trade-offs) for this session">⚖ ADR →</a>{{else if or (eq .LoreStatus "queued") (eq .LoreStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" data-lore-pending href="{{.LoreHref}}" title="ADR — Drafting Architecture Decision Record; updates live when ready" data-plugin-tip="ADR — Drafting Architecture Decision Record; updates live when ready">⟳ Drafting…</a>{{else if and .LoreEnabled (not .Running)}}<form method="POST" action="/app/marketplace/adr/request" class="js-lore-request-form" data-lore-session-id="{{.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="ADR — Draft a concise Architecture Decision Record (context, diagram, rejected options, and trade-offs) on demand (1 cr)" data-plugin-tip="ADR — Draft a concise Architecture Decision Record (context, diagram, rejected options, and trade-offs) on demand (1 cr)">✦ Draft ADR</button></form>{{end}}</span>{{end}}
{{if .StrideSubscribed}}<span class="lastlook-action-slot stride-action-slot" data-stride-box="{{.SessionID}}">{{if eq .StrideStatus "ready"}}<a class="btn btn-xs stride-brief-btn" data-stride-link href="{{.StrideHref}}" title="Stride ({{.StrideScore}}/100 · {{.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules" data-plugin-tip="Stride ({{.StrideScore}}/100 · {{.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules">⚡ Stride · {{.StrideScore}} →</a>{{else if or (eq .StrideStatus "queued") (eq .StrideStatus "processing")}}<a class="ghost btn btn-xs stride-brief-btn is-pending" data-stride-pending href="{{.StrideHref}}" title="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready" data-plugin-tip="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready">⟳ Auditing…</a>{{else if and .StrideEnabled (not .Running)}}<form method="POST" action="/app/marketplace/stride/request" class="js-stride-request-form" data-stride-session-id="{{.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs stride-trigger-btn" type="submit" title="Stride — Score session execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules" data-plugin-tip="Stride — Score session execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules">⚡ Stride</button></form>{{end}}<span class="lastlook-soon-inline" data-stride-note hidden></span></span>{{end}}
{{if .DebtRadarSubscribed}}<span class="lastlook-action-slot debtradar-action-slot" data-debtradar-box="{{.SessionID}}">{{if eq .DebtRadarStatus "ready"}}<a class="btn btn-xs debtradar-brief-btn" data-debtradar-link href="{{.DebtRadarHref}}" title="DebtRadar ({{.DebtRadarScore}}/100 · {{.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan" data-plugin-tip="DebtRadar ({{.DebtRadarScore}}/100 · {{.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan">🎯 DebtRadar · {{.DebtRadarScore}} →</a>{{else if or (eq .DebtRadarStatus "queued") (eq .DebtRadarStatus "processing")}}<a class="ghost btn btn-xs debtradar-brief-btn is-pending" data-debtradar-pending href="{{.DebtRadarHref}}" title="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready" data-plugin-tip="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready">⟳ Scanning…</a>{{else if and .DebtRadarEnabled (not .Running)}}<form method="POST" action="/app/marketplace/debtradar/request" class="js-debtradar-request-form" data-debtradar-session-id="{{.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs debtradar-trigger-btn" type="submit" title="DebtRadar — Scan this session for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)" data-plugin-tip="DebtRadar — Scan this session for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)">🎯 DebtRadar</button></form>{{end}}<span class="lastlook-soon-inline" data-debtradar-note hidden></span></span>{{end}}
{{if .PolygraphSubscribed}}<span class="lastlook-action-slot polygraph-action-slot" data-polygraph-box="{{.SessionID}}">{{if eq .PolygraphStatus "ready"}}<a class="btn btn-xs polygraph-brief-btn" data-polygraph-link href="{{.PolygraphHref}}" title="Polygraph ({{.PolygraphScore}}/100 · {{.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit" data-plugin-tip="Polygraph ({{.PolygraphScore}}/100 · {{.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit">📈 Polygraph · {{.PolygraphScore}} →</a>{{else if or (eq .PolygraphStatus "queued") (eq .PolygraphStatus "processing")}}<a class="ghost btn btn-xs polygraph-brief-btn is-pending" data-polygraph-pending href="{{.PolygraphHref}}" title="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready" data-plugin-tip="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready">⟳ Auditing…</a>{{else if and .PolygraphEnabled (not .Running)}}<form method="POST" action="/app/marketplace/polygraph/request" class="js-polygraph-request-form" data-polygraph-session-id="{{.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs polygraph-trigger-btn" type="submit" title="Polygraph — Independently audit this session for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)" data-plugin-tip="Polygraph — Independently audit this session for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)">📈 Polygraph</button></form>{{end}}<span class="lastlook-soon-inline" data-polygraph-note hidden></span></span>{{end}}
{{if .AegisSubscribed}}{{if eq .AegisStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.AegisHref}}" title="Aegis ({{.AegisScore}}/100 · {{.AegisVerdict}}) — Open application security, secret-leak, and attack-surface scan across OWASP ASVS &amp; ISO 27001:2022" data-plugin-tip="Aegis ({{.AegisScore}}/100 · {{.AegisVerdict}}) — Open application security, secret-leak, and attack-surface scan across OWASP ASVS &amp; ISO 27001:2022">🛡 Aegis · {{.AegisScore}} →</a>{{else if or (eq .AegisStatus "queued") (eq .AegisStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.AegisHref}}" title="Aegis — Scanning session for security risks, unmasked secrets, and OWASP ASVS &amp; ISO 27001:2022 controls" data-plugin-tip="Aegis — Scanning session for security risks, unmasked secrets, and OWASP ASVS &amp; ISO 27001:2022 controls">⟳ Aegis…</a>{{else if and .AegisEnabled (not .Running)}}<form method="POST" action="/app/marketplace/aegis/request" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="Aegis — Scan this session for security vulnerabilities, secret leaks, and OWASP ASVS &amp; ISO 27001:2022 controls (0–100)" data-plugin-tip="Aegis — Scan this session for security vulnerabilities, secret leaks, and OWASP ASVS &amp; ISO 27001:2022 controls (0–100)">🛡 Aegis</button></form>{{end}}{{end}}
{{if .AttestSubscribed}}{{if eq .AttestStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.AttestHref}}" title="Attest ({{.AttestScore}}/100 · {{.AttestVerdict}}) — Open SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII audit" data-plugin-tip="Attest ({{.AttestScore}}/100 · {{.AttestVerdict}}) — Open SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII audit">✓ Attest · {{.AttestScore}} →</a>{{else if or (eq .AttestStatus "queued") (eq .AttestStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.AttestHref}}" title="Attest — Evaluating SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance controls and PII boundaries" data-plugin-tip="Attest — Evaluating SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance controls and PII boundaries">⟳ Attest…</a>{{else if and .AttestEnabled (not .Running)}}<form method="POST" action="/app/marketplace/attest/request" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="Attest — Generate a SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII boundary audit (0–100)" data-plugin-tip="Attest — Generate a SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII boundary audit (0–100)">✓ Attest</button></form>{{end}}{{end}}
{{if .SchemaWatchSubscribed}}<span class="lastlook-action-slot schemawatch-action-slot" data-schemawatch-box="{{.SessionID}}">{{if eq .SchemaWatchStatus "ready"}}<a class="btn btn-xs schemawatch-brief-btn" data-schemawatch-link href="{{.SchemaWatchHref}}" title="SchemaWatch ({{.SchemaWatchScore}}/100 · {{.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report" data-plugin-tip="SchemaWatch ({{.SchemaWatchScore}}/100 · {{.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report">◇ SchemaWatch · {{.SchemaWatchScore}} →</a>{{else if or (eq .SchemaWatchStatus "queued") (eq .SchemaWatchStatus "processing")}}<a class="ghost btn btn-xs schemawatch-brief-btn is-pending" data-schemawatch-pending href="{{.SchemaWatchHref}}" title="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready" data-plugin-tip="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready">⟳ Checking…</a>{{else if and .SchemaWatchEnabled (not .Running)}}<form method="POST" action="/app/marketplace/schemawatch/request" class="js-schemawatch-request-form" data-schemawatch-session-id="{{.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs schemawatch-trigger-btn" type="submit" title="SchemaWatch — Check this session for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)" data-plugin-tip="SchemaWatch — Check this session for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)">◇ SchemaWatch</button></form>{{end}}<span class="lastlook-soon-inline" data-schemawatch-note hidden></span></span>{{end}}
{{if .GuideCraftSubscribed}}{{if eq .GuideCraftStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.GuideCraftHref}}" title="GuideCraft ({{.GuideCraftScore}}/100 · {{.GuideCraftVerdict}}) — Open annotated step-by-step product guide crafted from this session" data-plugin-tip="GuideCraft ({{.GuideCraftScore}}/100 · {{.GuideCraftVerdict}}) — Open annotated step-by-step product guide crafted from this session">🧭 GuideCraft · {{.GuideCraftStepCount}} steps →</a>{{else if or (eq .GuideCraftStatus "queued") (eq .GuideCraftStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.GuideCraftHref}}" title="GuideCraft — Crafting annotated step-by-step product guide from recorded UI flows" data-plugin-tip="GuideCraft — Crafting annotated step-by-step product guide from recorded UI flows">⟳ GuideCraft…</a>{{else if and .GuideCraftEnabled (not .Running)}}<form method="POST" action="/app/marketplace/guidecraft/request" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="GuideCraft — Convert verified browser and app flows in this session into an annotated step-by-step product guide (0–100)" data-plugin-tip="GuideCraft — Convert verified browser and app flows in this session into an annotated step-by-step product guide (0–100)">🧭 GuideCraft</button></form>{{end}}{{end}}
{{if .ShipLogSubscribed}}{{if eq .ShipLogStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.ShipLogHref}}" title="ShipLog ({{.ShipLogKind}}) — Open customer changelog, sales &amp; support demo guide, and technical upgrade notes" data-plugin-tip="ShipLog ({{.ShipLogKind}}) — Open customer changelog, sales &amp; support demo guide, and technical upgrade notes">🚀 ShipLog →</a>{{else if or (eq .ShipLogStatus "queued") (eq .ShipLogStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.ShipLogHref}}" title="ShipLog — Drafting customer changelog, sales &amp; support demo guide, and technical upgrade notes" data-plugin-tip="ShipLog — Drafting customer changelog, sales &amp; support demo guide, and technical upgrade notes">⟳ ShipLog…</a>{{else if and .ShipLogEnabled (not .Running)}}<form method="POST" action="/app/marketplace/shiplog/request" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="ShipLog — Draft customer changelogs, sales &amp; support demo guides, and technical upgrade notes from this session" data-plugin-tip="ShipLog — Draft customer changelogs, sales &amp; support demo guides, and technical upgrade notes from this session">🚀 ShipLog</button></form>{{end}}{{end}}
{{if .TechRadarSubscribed}}{{if eq .TechRadarStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.TechRadarHref}}" title="TechRadar ({{.TechRadarBlips}} blips) — Open living company technology sonar sweep for this session" data-plugin-tip="TechRadar ({{.TechRadarBlips}} blips) — Open living company technology sonar sweep for this session">📡 TechRadar · {{.TechRadarBlips}} →</a>{{else if or (eq .TechRadarStatus "queued") (eq .TechRadarStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.TechRadarHref}}" title="TechRadar — Sweeping session languages, frameworks, infrastructure, and migrations onto your technology sonar" data-plugin-tip="TechRadar — Sweeping session languages, frameworks, infrastructure, and migrations onto your technology sonar">⟳ Sweeping…</a>{{else if and .TechRadarEnabled (not .Running)}}<form method="POST" action="/app/marketplace/techradar/request" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="TechRadar — Sweep languages, frameworks, tools, and migrations from this session onto your living technology sonar" data-plugin-tip="TechRadar — Sweep languages, frameworks, tools, and migrations from this session onto your living technology sonar">📡 TechRadar</button></form>{{end}}{{end}}
{{if .SkilledSubscribed}}{{if eq .SkilledStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.SkilledHref}}" title="Skilled ({{.SkilledScore}}/100 · {{.SkilledVerdict}}) — Open reusable SKILL.md skill with harness install guides, copy, and download" data-plugin-tip="Skilled ({{.SkilledScore}}/100 · {{.SkilledVerdict}}) — Open reusable SKILL.md skill with harness install guides, copy, and download">🛠 Skilled · {{.SkilledScore}} →</a>{{else if or (eq .SkilledStatus "queued") (eq .SkilledStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.SkilledHref}}" title="Skilled — Distilling reusable SKILL.md skill from this session on demand" data-plugin-tip="Skilled — Distilling reusable SKILL.md skill from this session on demand">⟳ Skilled…</a>{{else if and .SkilledEnabled (not .Running)}}<form method="POST" action="/app/marketplace/skilled/request" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="Skilled — Distill this session into a reusable SKILL.md skill with harness install guides (on-demand · 2 cr)" data-plugin-tip="Skilled — Distill this session into a reusable SKILL.md skill with harness install guides (on-demand · 2 cr)">🛠 Skilled</button></form>{{end}}{{end}}
{{if .TestForgeSubscribed}}<span class="lastlook-action-slot testforge-action-slot" data-testforge-box="{{.SessionID}}">{{if eq .TestForgeStatus "ready"}}<a class="btn btn-xs testforge-brief-btn" data-testforge-link href="{{.TestForgeHref}}" title="TestForge ({{.TestForgeScore}}/100 · {{.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests" data-plugin-tip="TestForge ({{.TestForgeScore}}/100 · {{.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests">🧪 TestForge · {{.TestForgeScore}} →</a>{{else if or (eq .TestForgeStatus "queued") (eq .TestForgeStatus "processing")}}<a class="ghost btn btn-xs testforge-brief-btn is-pending" data-testforge-pending href="{{.TestForgeHref}}" title="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready" data-plugin-tip="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready">⟳ Forging…</a>{{else if and .TestForgeEnabled (not .Running)}}<form method="POST" action="/app/marketplace/testforge/request" class="js-testforge-request-form" data-testforge-session-id="{{.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.SessionID}}"><button class="ghost btn btn-xs testforge-trigger-btn" type="submit" title="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)" data-plugin-tip="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)">🧪 TestForge</button></form>{{end}}<span class="lastlook-soon-inline" data-testforge-note hidden></span></span>{{end}}
<a class="ghost btn btn-xs" href="{{stepHref .LatestRunHref $q}}">Latest run →</a>
{{if .CanManage}}<form class="del-one step-del-group session-del-group" method="POST" action="/app/sessions/delete"><label class="step-select-label" title="Select {{.Title}} for bulk delete"><input type="checkbox" name="id" value="{{.SessionID}}" form="bulk-delete" aria-label="Select {{.Title}}"><span class="step-select-indicator" aria-hidden="true"><svg viewBox="0 0 12 12"><path d="M2.3 6.2l2.4 2.4 5-5.1" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg></span></label><input type="hidden" name="id" value="{{.SessionID}}"><input type="hidden" name="return_to" value="{{$returnTo}}"><button class="btn-step-delete" type="submit" title="Delete session {{.Title}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button></form>{{end}}
</div>
</div>
{{with .SearchHit}}<p class="search-hit session-search-hit"><span class="hit-kind">{{.Label}}{{if and (gt $sess.RunCount 1) .RunLabel}} · <a class="hit-run-ref" href="{{.RunHref}}">{{snippetShort .RunLabel}}</a>{{end}}</span><span class="hit-text">{{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></p>{{end}}
<div class="chips">
<a class="chip chip-duration {{.StatusClass}}" href="{{$.Filter.WithStatus .Status}}">{{stepStatusIcon .Status}}<span>{{.StatusLabel}}</span>{{if .DurationLabel}}<span class="dot-sep" aria-hidden="true">·</span><span{{if .Running}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span>{{end}}</a>
<span class="chip">{{runCountLabel .RunCount}}{{if gt .BackgroundCount 0}} ({{.BackgroundCount}} subagent/bg){{end}}</span>
<span class="chip">{{momentCountLabel .StepCount}}</span>
{{if .Killed}}<span class="chip chip-killed" title="Process or subagent was killed">Killed</span>{{end}}
{{if gt .ErrorCount 0}}<span class="chip chip-errors has-errors">{{stepErrorIcon}}{{.ErrorSummary}}</span>{{end}}
{{if .RepoLabel}}<span class="chip chip-repo" title="Git repository{{if .Workspace}} · {{.Workspace}}{{end}}">{{.RepoLabel}}</span>{{end}}
{{range .AgentNames}}<span class="chip chip-agent" title="Agent">{{.}}</span>{{end}}
{{if .Harness}}<a class="chip chip-harness{{if eqFold $.Harness .Harness}} is-active{{end}}" href="{{$.Filter.WithHarness .Harness}}">{{.Harness}}</a>{{end}}
{{if .Model}}<a class="chip chip-model{{if eqFold $.Model .Model}} is-active{{end}}" href="{{$.Filter.WithModel .Model}}">{{.Model}}</a>{{end}}
<a class="chip chip-vis chip-vis-{{.Visibility}}{{if .MixedVisibility}} is-mixed{{end}}{{if eq $.Visibility .Visibility}} is-active{{end}}" data-session-vis-chip href="{{$.Filter.WithVisibility .Visibility}}" title="{{visibilityTitle .Visibility (eq $.Visibility .Visibility)}}">{{.Visibility}}{{if .MixedVisibility}} · mixed{{end}}</a>
<a class="chip chip-disc{{if .MixedDiscoverability}} is-mixed{{end}}{{if eq $.Discoverability .Discoverability}} is-active{{end}}" data-session-disc-chip href="{{$.Filter.WithDiscoverability .Discoverability}}" title="{{discoverabilityTitle .Discoverability (eq $.Discoverability .Discoverability)}}">{{.Discoverability}}{{if .MixedDiscoverability}} · mixed{{end}}</a>
{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{end}}
</div>
{{if .PreviewRuns}}
<ul class="session-runs-mini">
{{if gt .HiddenRunCount 0}}<li class="muted" style="font-size:0.76rem"><a href="{{stepHref .Href $q}}">+ {{.HiddenRunCount}} earlier {{if eq .HiddenRunCount 1}}run{{else}}runs{{end}} in this session…</a></li>{{end}}
{{range .PreviewRuns}}
<li class="session-run-item{{if .IsBackground}} is-bg{{end}}">
<div class="session-run-row">
<div class="session-run-left">
<span class="chip chip-duration chip-compact {{if .Killed}}is-killed{{else}}{{stepStatusClass .Status}}{{end}}">{{stepStatusIcon .Status}}<span>{{.StatusLabel}}</span></span>
<a class="session-run-link" href="{{.Href}}">{{.Label}}</a>
{{if .IsBackground}}<span class="chip chip-bg chip-compact">{{.BackgroundBadge}}</span>{{end}}
{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent chip-compact">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}
</div>
<div class="session-run-right">
<span class="chip chip-vis chip-compact chip-vis-{{.Visibility}}" data-mini-run-vis>{{.Visibility}}</span>
<span class="chip chip-disc chip-compact" data-mini-run-disc{{if eq .Discoverability "hidden"}} hidden{{end}}>{{.Discoverability}}</span>
<span class="muted" style="font-size:0.75rem">{{momentCountLabel .StepCount}}</span>
{{if .DurationLabel}}<span class="mono-stat" style="font-size:0.75rem">{{.DurationLabel}}</span>{{end}}
<span class="inline-share-group"><button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{.CleanHref}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button><button type="button" class="ghost btn btn-2xs share-url-btn js-share-item" data-share-kind="run" data-share-url="{{.CleanHref}}" data-share-title="{{.Label}}"{{if .ShareID}} data-share-id="{{.ShareID}}"{{end}} data-visibility="{{.Visibility}}" data-discoverability="{{.Discoverability}}" data-can-manage="false" aria-haspopup="dialog" title="Share run">Share</button></span>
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
`+stepsPreviewScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var sessionDetailTmpl = template.Must(template.New("session_detail").Funcs(sessionsTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">{{.AgentMeta}}<title>{{.Session.Title}} · Session</title>
__APP_HEAD__</head><body>
{{.Header}}
{{.PublicBanner}}
<main class="wrap wide stack">
{{.AgentHint}}
<section class="card stack-sm" data-session-detail-hero>
<div class="session-head">
<div class="session-title-group">
{{if .SignedIn}}<p class="muted" style="margin:0;font-size:0.78rem"><a href="/app/sessions">← All sessions</a> · <a href="{{.Session.RunsFilterHref}}">Open in Runs table</a></p>{{else}}<p class="muted public-kicker" style="margin:0;font-size:0.78rem">Public session replay</p>{{end}}
<h1 style="margin:4px 0 0">{{.Session.Title}}</h1>
</div>
<div class="row">
{{if .CanLaunch}}{{.Session.CommitActionsHTML}}{{end}}
{{if and .CanLaunch .Session.Launch.Href}}<a id="session-launch-resume-btn" class="ghost btn btn-xs launch-resume-btn{{if .Session.Launch.NativeResume}} is-native-resume{{end}}" href="{{.Session.Launch.Href}}" title="{{.Session.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Session.Launch.Label}}</span></a>{{end}}
<button id="session-copy-url-btn" type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{.Session.Href}}" data-copy-label="Copy URL" title="Copy session URL">Copy URL</button>
<button id="session-share-btn" type="button" class="ghost btn btn-xs share-url-btn js-share-item" data-share-kind="session" data-share-url="{{.Session.Href}}" data-share-title="{{.Session.Title}}" data-session-id="{{.Session.SessionID}}" data-visibility="{{.Session.Visibility}}" data-discoverability="{{.Session.Discoverability}}" data-can-manage="{{if .Session.CanManage}}true{{else}}false{{end}}" aria-haspopup="dialog" title="Share session">Share</button>
{{if .Session.LastLookSubscribed}}<span class="lastlook-action-slot" data-lastlook-box="{{.Session.SessionID}}">{{if eq .Session.LastLookStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" data-lastlook-link href="{{.Session.LastLookHref}}" title="LastLook ({{.Session.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof" data-plugin-tip="LastLook ({{.Session.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof">✦ LastLook →</a>{{else if or (eq .Session.LastLookStatus "queued") (eq .Session.LastLookStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" data-lastlook-pending href="{{.Session.LastLookHref}}" title="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready" data-plugin-tip="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready">⟳ Ready soon…</a>{{else if and .Session.LastLookEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/lastlook/request" class="js-lastlook-request-form" data-lastlook-session-id="{{.Session.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this session" data-plugin-tip="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this session">✦ LastLook session</button></form>{{end}}<span class="lastlook-soon-inline" data-lastlook-note hidden></span></span>{{end}}
{{if .Session.LoreSubscribed}}<span class="lastlook-action-slot" data-lore-box="{{.Session.SessionID}}">{{if eq .Session.LoreStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" data-lore-link href="{{.Session.LoreHref}}" title="ADR — Open the Architecture Decision Record (context, diagram, rejected options, and trade-offs) for this session" data-plugin-tip="ADR — Open the Architecture Decision Record (context, diagram, rejected options, and trade-offs) for this session">⚖ ADR →</a>{{else if or (eq .Session.LoreStatus "queued") (eq .Session.LoreStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" data-lore-pending href="{{.Session.LoreHref}}" title="ADR — Drafting Architecture Decision Record; updates live when ready" data-plugin-tip="ADR — Drafting Architecture Decision Record; updates live when ready">⟳ Drafting…</a>{{else if and .Session.LoreEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/adr/request" class="js-lore-request-form" data-lore-session-id="{{.Session.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="ADR — Draft a concise Architecture Decision Record (context, diagram, rejected options, and trade-offs) on demand (1 cr)" data-plugin-tip="ADR — Draft a concise Architecture Decision Record (context, diagram, rejected options, and trade-offs) on demand (1 cr)">✦ Draft ADR</button></form>{{end}}</span>{{end}}
{{if .Session.StrideSubscribed}}<span class="lastlook-action-slot stride-action-slot" data-stride-box="{{.Session.SessionID}}">{{if eq .Session.StrideStatus "ready"}}<a class="btn btn-xs stride-brief-btn" data-stride-link href="{{.Session.StrideHref}}" title="Stride ({{.Session.StrideScore}}/100 · {{.Session.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules" data-plugin-tip="Stride ({{.Session.StrideScore}}/100 · {{.Session.StrideVerdict}}) — Open execution efficiency audit, file-churn heatmap, and copy-ready AGENTS.md rules">⚡ Stride · {{.Session.StrideScore}} →</a>{{else if or (eq .Session.StrideStatus "queued") (eq .Session.StrideStatus "processing")}}<a class="ghost btn btn-xs stride-brief-btn is-pending" data-stride-pending href="{{.Session.StrideHref}}" title="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready" data-plugin-tip="Stride — Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready">⟳ Auditing…</a>{{else if and .Session.StrideEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/stride/request" class="js-stride-request-form" data-stride-session-id="{{.Session.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs stride-trigger-btn" type="submit" title="Stride — Score session execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules" data-plugin-tip="Stride — Score session execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules">⚡ Stride</button></form>{{end}}<span class="lastlook-soon-inline" data-stride-note hidden></span></span>{{end}}
{{if .Session.DebtRadarSubscribed}}<span class="lastlook-action-slot debtradar-action-slot" data-debtradar-box="{{.Session.SessionID}}">{{if eq .Session.DebtRadarStatus "ready"}}<a class="btn btn-xs debtradar-brief-btn" data-debtradar-link href="{{.Session.DebtRadarHref}}" title="DebtRadar ({{.Session.DebtRadarScore}}/100 · {{.Session.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan" data-plugin-tip="DebtRadar ({{.Session.DebtRadarScore}}/100 · {{.Session.DebtRadarVerdict}}) — Open pre-merge shortcut, weakened-test, and hidden technical debt scan">🎯 DebtRadar · {{.Session.DebtRadarScore}} →</a>{{else if or (eq .Session.DebtRadarStatus "queued") (eq .Session.DebtRadarStatus "processing")}}<a class="ghost btn btn-xs debtradar-brief-btn is-pending" data-debtradar-pending href="{{.Session.DebtRadarHref}}" title="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready" data-plugin-tip="DebtRadar — Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready">⟳ Scanning…</a>{{else if and .Session.DebtRadarEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/debtradar/request" class="js-debtradar-request-form" data-debtradar-session-id="{{.Session.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs debtradar-trigger-btn" type="submit" title="DebtRadar — Scan this session for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)" data-plugin-tip="DebtRadar — Scan this session for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)">🎯 DebtRadar</button></form>{{end}}<span class="lastlook-soon-inline" data-debtradar-note hidden></span></span>{{end}}
{{if .Session.PolygraphSubscribed}}<span class="lastlook-action-slot polygraph-action-slot" data-polygraph-box="{{.Session.SessionID}}">{{if eq .Session.PolygraphStatus "ready"}}<a class="btn btn-xs polygraph-brief-btn" data-polygraph-link href="{{.Session.PolygraphHref}}" title="Polygraph ({{.Session.PolygraphScore}}/100 · {{.Session.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit" data-plugin-tip="Polygraph ({{.Session.PolygraphScore}}/100 · {{.Session.PolygraphVerdict}}) — Open independent anti-sabotage, say-vs-do, and silent tampering audit">📈 Polygraph · {{.Session.PolygraphScore}} →</a>{{else if or (eq .Session.PolygraphStatus "queued") (eq .Session.PolygraphStatus "processing")}}<a class="ghost btn btn-xs polygraph-brief-btn is-pending" data-polygraph-pending href="{{.Session.PolygraphHref}}" title="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready" data-plugin-tip="Polygraph — Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready">⟳ Auditing…</a>{{else if and .Session.PolygraphEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/polygraph/request" class="js-polygraph-request-form" data-polygraph-session-id="{{.Session.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs polygraph-trigger-btn" type="submit" title="Polygraph — Independently audit this session for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)" data-plugin-tip="Polygraph — Independently audit this session for silent sabotage, say-vs-do contradictions, ML/eval tampering, and sandbagging loops (0–100)">📈 Polygraph</button></form>{{end}}<span class="lastlook-soon-inline" data-polygraph-note hidden></span></span>{{end}}
{{if .Session.AegisSubscribed}}{{if eq .Session.AegisStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.Session.AegisHref}}" title="Aegis ({{.Session.AegisScore}}/100 · {{.Session.AegisVerdict}}) — Open application security, secret-leak, and attack-surface scan across OWASP ASVS &amp; ISO 27001:2022" data-plugin-tip="Aegis ({{.Session.AegisScore}}/100 · {{.Session.AegisVerdict}}) — Open application security, secret-leak, and attack-surface scan across OWASP ASVS &amp; ISO 27001:2022">🛡 Aegis · {{.Session.AegisScore}} →</a>{{else if or (eq .Session.AegisStatus "queued") (eq .Session.AegisStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.Session.AegisHref}}" title="Aegis — Scanning session for security risks, unmasked secrets, and OWASP ASVS &amp; ISO 27001:2022 controls" data-plugin-tip="Aegis — Scanning session for security risks, unmasked secrets, and OWASP ASVS &amp; ISO 27001:2022 controls">⟳ Aegis…</a>{{else if and .Session.AegisEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/aegis/request" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="Aegis — Scan this session for security vulnerabilities, secret leaks, and OWASP ASVS &amp; ISO 27001:2022 controls (0–100)" data-plugin-tip="Aegis — Scan this session for security vulnerabilities, secret leaks, and OWASP ASVS &amp; ISO 27001:2022 controls (0–100)">🛡 Aegis</button></form>{{end}}{{end}}
{{if .Session.AttestSubscribed}}{{if eq .Session.AttestStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.Session.AttestHref}}" title="Attest ({{.Session.AttestScore}}/100 · {{.Session.AttestVerdict}}) — Open SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII audit" data-plugin-tip="Attest ({{.Session.AttestScore}}/100 · {{.Session.AttestVerdict}}) — Open SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII audit">✓ Attest · {{.Session.AttestScore}} →</a>{{else if or (eq .Session.AttestStatus "queued") (eq .Session.AttestStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.Session.AttestHref}}" title="Attest — Evaluating SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance controls and PII boundaries" data-plugin-tip="Attest — Evaluating SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance controls and PII boundaries">⟳ Attest…</a>{{else if and .Session.AttestEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/attest/request" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="Attest — Generate a SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII boundary audit (0–100)" data-plugin-tip="Attest — Generate a SOC 2 Type II, GDPR, ISO 27001:2022 &amp; OWASP ASVS compliance attestation and PII boundary audit (0–100)">✓ Attest</button></form>{{end}}{{end}}
{{if .Session.SchemaWatchSubscribed}}<span class="lastlook-action-slot schemawatch-action-slot" data-schemawatch-box="{{.Session.SessionID}}">{{if eq .Session.SchemaWatchStatus "ready"}}<a class="btn btn-xs schemawatch-brief-btn" data-schemawatch-link href="{{.Session.SchemaWatchHref}}" title="SchemaWatch ({{.Session.SchemaWatchScore}}/100 · {{.Session.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report" data-plugin-tip="SchemaWatch ({{.Session.SchemaWatchScore}}/100 · {{.Session.SchemaWatchVerdict}}) — Open API contract, wire schema, SQL migration safety, and config drift report">◇ SchemaWatch · {{.Session.SchemaWatchScore}} →</a>{{else if or (eq .Session.SchemaWatchStatus "queued") (eq .Session.SchemaWatchStatus "processing")}}<a class="ghost btn btn-xs schemawatch-brief-btn is-pending" data-schemawatch-pending href="{{.Session.SchemaWatchHref}}" title="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready" data-plugin-tip="SchemaWatch — Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready">⟳ Checking…</a>{{else if and .Session.SchemaWatchEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/schemawatch/request" class="js-schemawatch-request-form" data-schemawatch-session-id="{{.Session.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs schemawatch-trigger-btn" type="submit" title="SchemaWatch — Check this session for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)" data-plugin-tip="SchemaWatch — Check this session for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)">◇ SchemaWatch</button></form>{{end}}<span class="lastlook-soon-inline" data-schemawatch-note hidden></span></span>{{end}}
{{if .Session.GuideCraftSubscribed}}{{if eq .Session.GuideCraftStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.Session.GuideCraftHref}}" title="GuideCraft ({{.Session.GuideCraftScore}}/100 · {{.Session.GuideCraftVerdict}}) — Open annotated step-by-step product guide crafted from this session" data-plugin-tip="GuideCraft ({{.Session.GuideCraftScore}}/100 · {{.Session.GuideCraftVerdict}}) — Open annotated step-by-step product guide crafted from this session">🧭 GuideCraft · {{.Session.GuideCraftStepCount}} steps →</a>{{else if or (eq .Session.GuideCraftStatus "queued") (eq .Session.GuideCraftStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.Session.GuideCraftHref}}" title="GuideCraft — Crafting annotated step-by-step product guide from recorded UI flows" data-plugin-tip="GuideCraft — Crafting annotated step-by-step product guide from recorded UI flows">⟳ GuideCraft…</a>{{else if and .Session.GuideCraftEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/guidecraft/request" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="GuideCraft — Convert verified browser and app flows in this session into an annotated step-by-step product guide (0–100)" data-plugin-tip="GuideCraft — Convert verified browser and app flows in this session into an annotated step-by-step product guide (0–100)">🧭 GuideCraft</button></form>{{end}}{{end}}
{{if .Session.ShipLogSubscribed}}{{if eq .Session.ShipLogStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.Session.ShipLogHref}}" title="ShipLog ({{.Session.ShipLogKind}}) — Open customer changelog, sales &amp; support demo guide, and technical upgrade notes" data-plugin-tip="ShipLog ({{.Session.ShipLogKind}}) — Open customer changelog, sales &amp; support demo guide, and technical upgrade notes">🚀 ShipLog →</a>{{else if or (eq .Session.ShipLogStatus "queued") (eq .Session.ShipLogStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.Session.ShipLogHref}}" title="ShipLog — Drafting customer changelog, sales &amp; support demo guide, and technical upgrade notes" data-plugin-tip="ShipLog — Drafting customer changelog, sales &amp; support demo guide, and technical upgrade notes">⟳ ShipLog…</a>{{else if and .Session.ShipLogEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/shiplog/request" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="ShipLog — Draft customer changelogs, sales &amp; support demo guides, and technical upgrade notes from this session" data-plugin-tip="ShipLog — Draft customer changelogs, sales &amp; support demo guides, and technical upgrade notes from this session">🚀 ShipLog</button></form>{{end}}{{end}}
{{if .Session.TechRadarSubscribed}}{{if eq .Session.TechRadarStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.Session.TechRadarHref}}" title="TechRadar ({{.Session.TechRadarBlips}} blips) — Open living company technology sonar sweep for this session" data-plugin-tip="TechRadar ({{.Session.TechRadarBlips}} blips) — Open living company technology sonar sweep for this session">📡 TechRadar · {{.Session.TechRadarBlips}} →</a>{{else if or (eq .Session.TechRadarStatus "queued") (eq .Session.TechRadarStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.Session.TechRadarHref}}" title="TechRadar — Sweeping session languages, frameworks, infrastructure, and migrations onto your technology sonar" data-plugin-tip="TechRadar — Sweeping session languages, frameworks, infrastructure, and migrations onto your technology sonar">⟳ Sweeping…</a>{{else if and .Session.TechRadarEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/techradar/request" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="TechRadar — Sweep languages, frameworks, tools, and migrations from this session onto your living technology sonar" data-plugin-tip="TechRadar — Sweep languages, frameworks, tools, and migrations from this session onto your living technology sonar">📡 TechRadar</button></form>{{end}}{{end}}
{{if .Session.SkilledSubscribed}}{{if eq .Session.SkilledStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" href="{{.Session.SkilledHref}}" title="Skilled ({{.Session.SkilledScore}}/100 · {{.Session.SkilledVerdict}}) — Open reusable SKILL.md skill with harness install guides, copy, and download" data-plugin-tip="Skilled ({{.Session.SkilledScore}}/100 · {{.Session.SkilledVerdict}}) — Open reusable SKILL.md skill with harness install guides, copy, and download">🛠 Skilled · {{.Session.SkilledScore}} →</a>{{else if or (eq .Session.SkilledStatus "queued") (eq .Session.SkilledStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" href="{{.Session.SkilledHref}}" title="Skilled — Distilling reusable SKILL.md skill from this session on demand" data-plugin-tip="Skilled — Distilling reusable SKILL.md skill from this session on demand">⟳ Skilled…</a>{{else if and .Session.SkilledEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/skilled/request" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="Skilled — Distill this session into a reusable SKILL.md skill with harness install guides (on-demand · 2 cr)" data-plugin-tip="Skilled — Distill this session into a reusable SKILL.md skill with harness install guides (on-demand · 2 cr)">🛠 Skilled</button></form>{{end}}{{end}}
{{if .Session.TestForgeSubscribed}}<span class="lastlook-action-slot testforge-action-slot" data-testforge-box="{{.Session.SessionID}}">{{if eq .Session.TestForgeStatus "ready"}}<a class="btn btn-xs testforge-brief-btn" data-testforge-link href="{{.Session.TestForgeHref}}" title="TestForge ({{.Session.TestForgeScore}}/100 · {{.Session.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests" data-plugin-tip="TestForge ({{.Session.TestForgeScore}}/100 · {{.Session.TestForgeVerdict}}) — Open runnable Playwright &amp; Cypress E2E specs plus unit and regression tests">🧪 TestForge · {{.Session.TestForgeScore}} →</a>{{else if or (eq .Session.TestForgeStatus "queued") (eq .Session.TestForgeStatus "processing")}}<a class="ghost btn btn-xs testforge-brief-btn is-pending" data-testforge-pending href="{{.Session.TestForgeHref}}" title="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready" data-plugin-tip="TestForge — Synthesizing runnable Playwright &amp; Cypress E2E specs and unit regression tests; updates live when ready">⟳ Forging…</a>{{else if and .Session.TestForgeEnabled (not .Session.Running)}}<form method="POST" action="/app/marketplace/testforge/request" class="js-testforge-request-form" data-testforge-session-id="{{.Session.SessionID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.Session.SessionID}}"><button class="ghost btn btn-xs testforge-trigger-btn" type="submit" title="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)" data-plugin-tip="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)">🧪 TestForge</button></form>{{end}}<span class="lastlook-soon-inline" data-testforge-note hidden></span></span>{{end}}
{{if .Session.CanManage}}<div class="session-access-controls" data-session-access="{{.Session.SessionID}}">
<label class="ctrl-pill ctrl-pill-sm" title="Session link access (Visibility) — updates all runs in this session"><span class="ctrl-label">Visibility</span><select id="session-visibility" class="js-session-vis" data-session-id="{{.Session.SessionID}}" aria-label="Session visibility"><option value="private"{{if eq .Session.Visibility "private"}} selected{{end}}>Private</option><option value="squad"{{if eq .Session.Visibility "squad"}} selected{{end}}>Squad only</option><option value="team"{{if eq .Session.Visibility "team"}} selected{{end}}>Team only</option><option value="org"{{if eq .Session.Visibility "org"}} selected{{end}}>Org only</option><option value="public"{{if eq .Session.Visibility "public"}} selected{{end}}>Public</option></select></label>
<label class="ctrl-pill ctrl-pill-sm" title="Session feed listing (Discoverability) — lists session runs in shared feeds"><span class="ctrl-label">Discoverability</span><select id="session-discoverability" class="js-session-disc" data-session-id="{{.Session.SessionID}}" aria-label="Session discoverability"><option value="hidden"{{if eq .Session.Discoverability "hidden"}} selected{{end}}>Hidden</option><option value="squad"{{if eq .Session.Discoverability "squad"}} selected{{end}}>Squad</option><option value="team"{{if eq .Session.Discoverability "team"}} selected{{end}}>Team</option><option value="org"{{if eq .Session.Discoverability "org"}} selected{{end}}>Org</option></select></label>
<span class="access-save-note" data-access-status hidden></span>
</div><form class="del-one step-del-only" method="POST" action="/app/sessions/delete"><input type="hidden" name="id" value="{{.Session.SessionID}}"><input type="hidden" name="return_to" value="{{.Session.Href}}"><button class="btn-step-delete" type="submit" title="Delete session {{.Session.Title}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete session</span></button></form>{{end}}</div>
</div>
<div class="chips">
{{if .SignedIn}}<a class="chip chip-duration {{.Session.StatusClass}}" href="{{.SessionsFilter.WithStatus .Session.Status}}" title="Filter sessions by status: {{.Session.StatusLabel}}">{{stepStatusIcon .Session.Status}}<span>{{.Session.StatusLabel}}</span>{{if .Session.DurationLabel}}<span class="dot-sep" aria-hidden="true">·</span><span>{{.Session.DurationLabel}}</span>{{end}}</a>{{else}}<span class="chip chip-duration {{.Session.StatusClass}}">{{stepStatusIcon .Session.Status}}<span>{{.Session.StatusLabel}}</span>{{if .Session.DurationLabel}}<span class="dot-sep" aria-hidden="true">·</span><span>{{.Session.DurationLabel}}</span>{{end}}</span>{{end}}
{{if .Session.Killed}}{{if .SignedIn}}<a class="chip chip-killed" href="{{.SessionsFilter.WithStatus "killed"}}" title="Filter killed sessions">Killed</a>{{else}}<span class="chip chip-killed">Killed</span>{{end}}{{end}}
{{if .Session.RepoLabel}}<span class="chip chip-repo">{{.Session.RepoLabel}}</span>{{end}}
{{range .Session.AgentNames}}<span class="chip chip-agent">{{.}}</span>{{end}}
{{if .Session.Harness}}{{if .SignedIn}}<a class="chip chip-harness" href="{{.SessionsFilter.WithHarness .Session.Harness}}" title="Filter sessions by harness: {{.Session.Harness}}">{{.Session.Harness}}</a>{{else}}<span class="chip chip-harness">{{.Session.Harness}}</span>{{end}}{{end}}
{{if .Session.Model}}{{if .SignedIn}}<a class="chip chip-model" href="{{.SessionsFilter.WithModel .Session.Model}}" title="Filter sessions by model: {{.Session.Model}}">{{.Session.Model}}</a>{{else}}<span class="chip chip-model">{{.Session.Model}}</span>{{end}}{{end}}
{{if .Session.Hostname}}{{if .SignedIn}}<a class="chip chip-host" href="{{.SessionsFilter.WithHostname .Session.Hostname}}" title="Filter sessions by host: {{.Session.Hostname}}">{{.Session.Hostname}}</a>{{else}}<span class="chip chip-host">{{.Session.Hostname}}</span>{{end}}{{end}}
{{if .SignedIn}}<a class="chip chip-vis chip-vis-{{.Session.Visibility}}{{if .Session.MixedVisibility}} is-mixed{{end}}" data-session-vis-chip href="{{.SessionsFilter.WithVisibility .Session.Visibility}}" title="{{visibilityTitle .Session.Visibility false}}">{{.Session.Visibility}}{{if .Session.MixedVisibility}} · mixed{{end}}</a>{{else}}<span class="chip chip-vis chip-vis-{{.Session.Visibility}}{{if .Session.MixedVisibility}} is-mixed{{end}}" data-session-vis-chip>{{.Session.Visibility}}{{if .Session.MixedVisibility}} · mixed{{end}}</span>{{end}}
{{if .SignedIn}}<a class="chip chip-disc{{if .Session.MixedDiscoverability}} is-mixed{{end}}" data-session-disc-chip href="{{.SessionsFilter.WithDiscoverability .Session.Discoverability}}" title="{{discoverabilityTitle .Session.Discoverability false}}">{{.Session.Discoverability}}{{if .Session.MixedDiscoverability}} · mixed{{end}}</a>{{end}}
{{if .Session.TokenSummary}}<span class="chip chip-tokens" title="{{.Session.TokenDetail}}">{{.Session.TokenSummary}}</span>{{end}}
</div>
<div class="session-hero-meta">
<div class="session-stat-box"><span class="session-stat-kicker">Session ID</span><span class="session-stat-val" title="{{.Session.SessionID}}">{{.Session.SessionID}}</span></div>
{{if .Session.ConversationID}}<div class="session-stat-box"><span class="session-stat-kicker">Conversation ID</span><span class="session-stat-val" title="{{.Session.ConversationID}}">{{.Session.ConversationID}}</span></div>{{end}}
<div class="session-stat-box"><span class="session-stat-kicker">Runs &amp; Steps</span><span class="session-stat-val">{{runCountLabel .Session.RunCount}} · {{momentCountLabel .Session.StepCount}}</span></div>
{{if .Session.RepoLabel}}<div class="session-stat-box"><span class="session-stat-kicker">Git Repository</span><span class="session-stat-val" title="{{.Session.RepoLabel}}">{{.Session.RepoLabel}}</span></div>{{end}}
{{if .Session.Workspace}}<div class="session-stat-box"><span class="session-stat-kicker">Workspace</span><span class="session-stat-val" title="{{.Session.Workspace}}">{{.Session.Workspace}}</span></div>{{end}}
{{if .Session.Hostname}}<div class="session-stat-box"><span class="session-stat-kicker">Host</span>{{if .SignedIn}}<a class="session-stat-val step-host-link" href="{{.SessionsFilter.WithHostname .Session.Hostname}}" title="Filter sessions by host: {{.Session.Hostname}}">{{.Session.Hostname}}</a>{{else}}<span class="session-stat-val">{{.Session.Hostname}}</span>{{end}}</div>{{end}}
</div>
{{if .Query}}<div class="session-detail-query-bar"><span>Highlighting matches for <b>{{.Query}}</b></span><div class="row" style="gap:6px"><a class="ghost btn btn-2xs" href="{{stepHref .Session.RunsFilterHref .Query}}">Filter in Runs</a><a class="ghost btn btn-2xs" href="{{.Session.Href}}">Clear highlight</a></div></div>{{end}}
</section>
{{$q := .Query}}{{$hits := .Hits}}
<ul class="steps">
{{range .Runs}}
{{$cleanHref := (print "/app/runs/" .ID)}}{{if .ShareID}}{{$cleanHref = (print "/s/" .ShareID)}}{{end}}
{{$href := stepHref $cleanHref $q}}
<li class="card step-card{{if not .Finalized}} is-running{{end}}{{if eq .StepStatus "waiting_for_user"}} is-waiting{{end}}{{if .IsBackground}} is-background{{end}}" data-run-id="{{.ID}}">
<div class="shot">{{if or (gt .EntryCount 0) .Preview.HasAny}}<a class="sheet-card preview-card{{if .Preview.HasScreenshot}} has-shot{{else}} no-shot{{end}}" href="{{$href}}"><div class="pv-rows">{{if .Preview.PromptSample}}<div class="pv-row pv-prompt"><span class="pv-badge">{{previewPromptBadge .RunMeta}}</span><span class="pv-text">{{.Preview.PromptSample}}</span></div>{{end}}{{if .Preview.ThoughtSample}}<div class="pv-row pv-thought"><span class="pv-badge">THOUGHT</span><span class="pv-text">{{.Preview.ThoughtSample}}</span></div>{{end}}{{if or .Preview.ToolResultSample .Preview.ToolName}}<div class="pv-row pv-tool{{if .Preview.ToolIsError}} is-err{{end}}"><div class="pv-tool-head"><span class="pv-badge">{{if .Preview.ToolIsError}}TOOL ERROR{{else}}TOOL RESULT{{end}}</span>{{if .Preview.ToolName}}<code class="pv-pill">{{.Preview.ToolName}}</code>{{end}}</div>{{if .Preview.ToolResultSample}}<span class="pv-text">{{.Preview.ToolResultSample}}</span>{{end}}</div>{{else if .Preview.FallbackSample}}<div class="pv-row pv-fallback"><span class="pv-badge">{{.Preview.FallbackBadge}}</span><span class="pv-text">{{.Preview.FallbackSample}}</span></div>{{end}}</div>{{if .Preview.HasScreenshot}}<div class="pv-shot"><div class="pv-shot-head"><span class="pv-badge">{{.Preview.ScreenshotBadge}}</span>{{if .Preview.ScreenshotMeta}}<span class="pv-meta">{{.Preview.ScreenshotMeta}}</span>{{end}}</div><img alt="" loading="lazy" decoding="async" width="720" src="{{.Preview.ScreenshotURL}}" data-thumb-src="{{.Preview.ScreenshotURL}}"{{if .Preview.ScreenshotFullURL}} data-full-src="{{.Preview.ScreenshotFullURL}}"{{end}}></div>{{else}}<div class="pv-no-shot" hidden>0 screenshots in this run</div>{{end}}</a><div class="shot-bar">{{if gt .EntryCount 0}}<p class="sheet-count">{{momentCountLabel .EntryCount}}</p>{{end}}{{if .PreviewText}}<p class="shot-caption">{{.PreviewText}}</p>{{end}}</div>{{else}}<a class="sheet-card sheet-empty" href="{{$href}}">No screenshots</a>{{end}}</div>
<div class="step-body">
<h3 class="step-title"><a href="{{$href}}">{{.Label}}</a></h3>
{{with index $hits .ID}}<p class="search-hit"><span class="hit-kind">{{.Label}}</span><span class="hit-text">{{range .Segs}}{{if .Mark}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span></p>{{end}}
<p class="step-byline muted"><span>{{.OwnerEmail}}</span>{{if .Hostname}}<span class="dot-sep" aria-hidden="true">·</span>{{if $.SignedIn}}<a class="step-host-link" href="{{$.RunsFilter.WithHostname .Hostname}}" title="Filter runs by host: {{.Hostname}}">{{.Hostname}}</a>{{else}}<span>{{.Hostname}}</span>{{end}}{{end}}<span class="dot-sep" aria-hidden="true">·</span><time class="localtime" datetime="{{.CreatedAt}}">{{when .CreatedAt}} UTC</time></p>
<div class="step-foot"><div class="chips">
{{if $.SignedIn}}<a class="chip chip-duration {{if .Killed}}is-killed{{else}}{{stepStatusClass .StepStatus}}{{end}}" href="{{$.RunsFilter.WithStatus .StepStatus}}" title="Filter runs by status: {{.StepStatusLabel}}">{{stepStatusIcon .StepStatus}}<span>{{.StepStatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span{{if not .Finalized}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span></a>{{else}}<span class="chip chip-duration {{if .Killed}}is-killed{{else}}{{stepStatusClass .StepStatus}}{{end}}">{{stepStatusIcon .StepStatus}}<span>{{.StepStatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span{{if not .Finalized}} data-live-start="{{.LiveStartMS}}"{{end}}>{{.DurationLabel}}</span></span>{{end}}
{{if .Killed}}<span class="chip chip-killed">Killed</span>{{end}}
{{if gt .ErrorCount 0}}<span class="chip chip-errors has-errors">{{stepErrorIcon}}{{.ErrorSummary}}</span>{{end}}
{{if .IsBackground}}<span class="chip chip-bg">{{backgroundBadge .RunMeta}}</span>{{end}}
{{if and .AgentName (not .IsBackground)}}<span class="chip chip-agent">{{.AgentName}}{{if .AgentRole}} · {{.AgentRole}}{{end}}</span>{{end}}
{{if or .GitRepo .GitBranch}}<span class="chip chip-repo">{{repoLabel .GitRepo .GitBranch}}</span>{{end}}
{{if .Harness}}{{if $.SignedIn}}<a class="chip chip-harness" href="{{$.RunsFilter.WithHarness .Harness}}" title="Filter runs by harness: {{.Harness}}">{{.Harness}}</a>{{else}}<span class="chip chip-harness">{{.Harness}}</span>{{end}}{{end}}
{{if .Model}}{{if $.SignedIn}}<a class="chip chip-model" href="{{$.RunsFilter.WithModel .Model}}" title="Filter runs by model: {{.Model}}">{{.Model}}</a>{{else}}<span class="chip chip-model">{{.Model}}</span>{{end}}{{end}}
{{if and .Owned .ShareID}}<span class="run-access-inline" data-run-access="{{.ID}}"><select class="chip-access-select js-run-vis is-vis-{{.Visibility}}" data-share-id="{{.ShareID}}" data-session-id="{{$.Session.SessionID}}" data-session-title="{{$.Session.Title}}" data-session-runs="{{$.Session.RunCount}}" aria-label="Run visibility" title="Change run visibility"><option value="private"{{if eq .Visibility "private"}} selected{{end}}>private</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>squad</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>team</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>org</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>public</option></select><select class="chip-access-select js-run-disc" data-share-id="{{.ShareID}}" aria-label="Run discoverability" title="Change run discoverability"><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>hidden</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>squad</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>team</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>org</option></select></span>{{else if $.SignedIn}}<a class="chip chip-vis chip-vis-{{.Visibility}}" data-run-vis-chip href="{{$.RunsFilter.WithVisibility .Visibility}}" title="{{visibilityTitle .Visibility false}}">{{.Visibility}}</a><a class="chip chip-disc" data-run-disc-chip href="{{$.RunsFilter.WithDiscoverability .Discoverability}}" title="{{discoverabilityTitle .Discoverability false}}">{{.Discoverability}}</a>{{else}}<span class="chip chip-vis chip-vis-{{.Visibility}}" data-run-vis-chip>{{.Visibility}}</span>{{end}}
{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{end}}
{{if .Expires}}<span class="badge"{{if .ExpiresTitle}} title="{{.ExpiresTitle}}"{{end}}>{{.Expires}}</span>{{end}}
</div><div class="row" style="gap:6px">{{if $.CanLaunch}}{{.CommitActionsHTML}}{{end}}{{if and $.CanLaunch .Launch.Href}}<a class="ghost btn btn-xs launch-resume-btn{{if .Launch.NativeResume}} is-native-resume{{end}}" href="{{.Launch.Href}}" title="{{.Launch.Title}}" data-launch-resume>{{launchResumeIcon}}<span>{{.Launch.CompactLabel}}</span></a>{{end}}<button type="button" class="ghost btn btn-xs copy-url-btn js-copy-url" data-copy-url="{{$cleanHref}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button><button type="button" class="ghost btn btn-xs share-url-btn js-share-item" data-share-kind="run" data-share-url="{{$cleanHref}}" data-share-title="{{.Label}}"{{if .ShareID}} data-share-id="{{.ShareID}}"{{end}} data-session-id="{{$.Session.SessionID}}" data-session-title="{{$.Session.Title}}" data-visibility="{{.Visibility}}" data-discoverability="{{.Discoverability}}" data-can-manage="{{if and .Owned .ShareID}}true{{else}}false{{end}}" aria-haspopup="dialog" title="Share run">Share</button>{{if .LastLookSubscribed}}<span class="lastlook-action-slot" data-lastlook-box="{{.LastLookSessionID}}">{{if eq .LastLookStatus "ready"}}<a class="btn btn-xs lastlook-brief-btn" data-lastlook-link href="{{.LastLookHref}}" title="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof" data-plugin-tip="LastLook ({{.LastLookVerdict}}) — Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof">✦ LastLook →</a>{{else if or (eq .LastLookStatus "queued") (eq .LastLookStatus "processing")}}<a class="ghost btn btn-xs lastlook-brief-btn is-pending" data-lastlook-pending href="{{.LastLookHref}}" title="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready" data-plugin-tip="LastLook — Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready">⟳ Ready soon…</a>{{else if and .LastLookEnabled .Finalized}}<form method="POST" action="/app/marketplace/lastlook/request" class="js-lastlook-request-form" data-lastlook-session-id="{{.LastLookSessionID}}" data-lastlook-run-id="{{.ID}}" style="display:inline"><input type="hidden" name="session_id" value="{{.LastLookSessionID}}"><input type="hidden" name="run_id" value="{{.ID}}"><button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this run" data-plugin-tip="LastLook — Find out one last look before merge: merge verdict, file-level diff triage, risk findings, and visual proof for this run">✦ LastLook</button></form>{{end}}<span class="lastlook-soon-inline" data-lastlook-note hidden></span></span>{{end}}{{if .Owned}}<form class="del-one step-del-only step-foot-del" method="POST" action="/app/runs/delete"><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="return_to" value="{{$.Session.Href}}"><button class="btn-step-delete" type="submit" title="Delete run {{.Label}}"><svg class="del-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 2.75h5M2.75 4.25h10.5M12 4.25l-.55 8.1a1.25 1.25 0 0 1-1.25 1.15H5.8a1.25 1.25 0 0 1-1.25-1.15L4 4.25M6.75 7v4M9.25 7v4" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Delete</span></button></form>{{end}}</div></div>
</div>
</li>
{{end}}
</ul>
</main>
`+stepsPreviewScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
