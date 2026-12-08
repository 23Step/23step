package api

import (
	"context"
	"encoding/csv"
	"fmt"
	"html/template"
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

const maxUncachedDashboardManifests = 200

const dashboardScript = viewer.DashboardInlineScript

type dashboardRangeSpec struct {
	Key        string
	Label      string
	ShortLabel string
	Since      time.Time
	SinceUnix  int64
	SinceISO   string
	Buckets    int
	BucketDur  time.Duration
	Hourly     bool
}

func resolveDashboardRange(raw string, now time.Time) dashboardRangeSpec {
	now = now.UTC()
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "24h":
		since := now.Add(-24 * time.Hour)
		return dashboardRangeSpec{
			Key: "24h", Label: "Last 24 hours", ShortLabel: "24h",
			Since: since, SinceUnix: since.UnixNano(), SinceISO: since.Format(time.RFC3339Nano),
			Buckets: 24, BucketDur: time.Hour, Hourly: true,
		}
	case "7d":
		dayEnd := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
		since := dayEnd.Add(-7 * 24 * time.Hour)
		return dashboardRangeSpec{
			Key: "7d", Label: "Last 7 days", ShortLabel: "7d",
			Since: since, SinceUnix: since.UnixNano(), SinceISO: since.Format(time.RFC3339Nano),
			Buckets: 7, BucketDur: 24 * time.Hour,
		}
	case "90d":
		dayEnd := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
		since := dayEnd.Add(-90 * 24 * time.Hour)
		return dashboardRangeSpec{
			Key: "90d", Label: "Last 90 days", ShortLabel: "90d",
			Since: since, SinceUnix: since.UnixNano(), SinceISO: since.Format(time.RFC3339Nano),
			Buckets: 18, BucketDur: 5 * 24 * time.Hour,
		}
	case "all":
		return dashboardRangeSpec{
			Key: "all", Label: "All time", ShortLabel: "All",
			Buckets: 14, BucketDur: 24 * time.Hour,
		}
	default:
		dayEnd := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
		since := dayEnd.Add(-30 * 24 * time.Hour)
		return dashboardRangeSpec{
			Key: "30d", Label: "Last 30 days", ShortLabel: "30d",
			Since: since, SinceUnix: since.UnixNano(), SinceISO: since.Format(time.RFC3339Nano),
			Buckets: 30, BucketDur: 24 * time.Hour,
		}
	}
}

type enrichedUsageRun struct {
	tenant.UsageRunRecord
	OwnerNorm          string
	CanonicalSessionID string
	CreatedTime        time.Time
	HasCreatedTime     bool
	DurationMS         int64
	LiveStartMS        int64
	RunStatus          string
	RunStatusLabel     string
	StepsCount         int
}

// UsageTrendBucket represents one time slice in the dashboard activity chart.
type UsageTrendBucket struct {
	Label            string `json:"label"`
	FullLabel        string `json:"full_label"`
	StartISO         string `json:"start_iso"`
	Sessions         int    `json:"sessions"`
	Runs             int    `json:"runs"`
	Steps            int    `json:"steps"`
	InputTokens      int64  `json:"input_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	TotalTokens      int64  `json:"total_tokens"`
	DurationMS       int64  `json:"duration_ms"`
	TokensLabel      string `json:"tokens_label"`
	DurationLabel    string `json:"duration_label"`
	Tooltip          string `json:"tooltip"`
	TokenHeightPct   int    `json:"token_height_pct"`
	SessionHeightPct int    `json:"session_height_pct"`
	RunHeightPct     int    `json:"run_height_pct"`
	DurHeightPct     int    `json:"dur_height_pct"`
	InputSegPct      int    `json:"input_seg_pct"`
	CacheSegPct      int    `json:"cache_seg_pct"`
	OutputSegPct     int    `json:"output_seg_pct"`
}

// DurationBucketRow summarizes how many runs or sessions fall into a band.
type DurationBucketRow struct {
	Label    string `json:"label"`
	Count    int    `json:"count"`
	SharePct int    `json:"share_pct"`
}

// OutcomeBucketRow summarizes run execution outcomes.
type OutcomeBucketRow struct {
	Status   string `json:"status"`
	Label    string `json:"label"`
	Tone     string `json:"tone"`
	Count    int    `json:"count"`
	SharePct int    `json:"share_pct"`
}

// ModelUsageRow summarizes token consumption and latency for one LLM model.
type ModelUsageRow struct {
	Model           string `json:"model"`
	Sessions        int    `json:"sessions"`
	Runs            int    `json:"runs"`
	Calls           int    `json:"calls"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
	TokensCompact   string `json:"tokens_compact"`
	TokensDetail    string `json:"tokens_detail"`
	SharePct        int    `json:"share_pct"`
	CacheHitPct     int    `json:"cache_hit_pct"`
	AvgLatencyMS    int64  `json:"avg_latency_ms"`
	AvgLatencyLabel string `json:"avg_latency_label"`
}

// HarnessUsageRow summarizes sessions, runs, tokens, and runtime by agent harness or capture source.
type HarnessUsageRow struct {
	Name            string `json:"name"`
	Sessions        int    `json:"sessions"`
	Runs            int    `json:"runs"`
	TotalTokens     int64  `json:"total_tokens"`
	TokensCompact   string `json:"tokens_compact"`
	TotalDurationMS int64  `json:"total_duration_ms"`
	TotalDurLabel   string `json:"total_duration_label"`
	AvgDurationMS   int64  `json:"avg_duration_ms"`
	AvgDurLabel     string `json:"avg_duration_label"`
	SharePct        int    `json:"share_pct"`
}

// RepoUsageRow summarizes visible sessions, runs, steps, and tokens per git repository.
type RepoUsageRow struct {
	Repo            string `json:"repo"`
	Sessions        int    `json:"sessions"`
	Runs            int    `json:"runs"`
	Steps           int    `json:"steps"`
	BranchesCount   int    `json:"branches_count"`
	TotalTokens     int64  `json:"total_tokens"`
	TokensCompact   string `json:"tokens_compact"`
	TotalDurationMS int64  `json:"total_duration_ms"`
	TotalDurLabel   string `json:"total_duration_label"`
	SharePct        int    `json:"share_pct"`
}

// ToolUsageRow summarizes agent tool invocations, failures, and latency.
type ToolUsageRow struct {
	Tool          string `json:"tool"`
	Calls         int    `json:"calls"`
	Runs          int    `json:"runs"`
	Errors        int    `json:"errors"`
	ErrorRatePct  int    `json:"error_rate_pct"`
	AvgDurationMS int64  `json:"avg_duration_ms"`
	AvgDurLabel   string `json:"avg_duration_label"`
	SharePct      int    `json:"share_pct"`
}

// AppUsageRow summarizes captured screenshots across applications.
type AppUsageRow struct {
	App         string `json:"app"`
	Screenshots int    `json:"screenshots"`
	Runs        int    `json:"runs"`
	SharePct    int    `json:"share_pct"`
}

// NotableSessionRow represents a high-token or long-running session visible to the caller.
type NotableSessionRow struct {
	SessionID       string   `json:"session_id"`
	Href            string   `json:"href"`
	Title           string   `json:"title"`
	OwnerEmail      string   `json:"owner_email"`
	RepoLabel       string   `json:"repo_label,omitempty"`
	AgentNames      []string `json:"agent_names,omitempty"`
	Running         bool     `json:"running"`
	Status          string   `json:"status"`
	StatusLabel     string   `json:"status_label"`
	DurationMS      int64    `json:"duration_ms"`
	DurationLabel   string   `json:"duration_label"`
	RunCount        int      `json:"run_count"`
	ForegroundCount int      `json:"foreground_count"`
	BackgroundCount int      `json:"background_count"`
	StepsCount      int      `json:"steps_count"`
	TotalTokens     int64    `json:"total_tokens"`
	TokenSummary    string   `json:"token_summary"`
	TokenDetail     string   `json:"token_detail"`
	Model           string   `json:"model,omitempty"`
	Harness         string   `json:"harness,omitempty"`
	Visibility      string   `json:"visibility"`
	UpdatedAt       string   `json:"updated_at"`
}

// NotableRunRow represents a high-token or long-running run visible to the caller.
type NotableRunRow struct {
	ID              string `json:"id"`
	ShareID         string `json:"share_id,omitempty"`
	Href            string `json:"href"`
	Title           string `json:"title"`
	SessionID       string `json:"session_id"`
	SessionTitle    string `json:"session_title"`
	SessionHref     string `json:"session_href"`
	IsBackground    bool   `json:"is_background,omitempty"`
	BackgroundBadge string `json:"background_badge,omitempty"`
	OwnerEmail      string `json:"owner_email"`
	CreatedAt       string `json:"created_at"`
	Finalized       bool   `json:"finalized"`
	RunStatus       string `json:"run_status"`
	RunStatusLabel  string `json:"run_status_label"`
	DurationMS      int64  `json:"duration_ms"`
	DurationLabel   string `json:"duration_label"`
	TotalTokens     int64  `json:"total_tokens"`
	TokenSummary    string `json:"token_summary"`
	TokenDetail     string `json:"token_detail"`
	StepsCount      int    `json:"steps_count"`
	Model           string `json:"model,omitempty"`
	Harness         string `json:"harness,omitempty"`
	Visibility      string `json:"visibility"`
}

// UsageRollup contains complete session, run, step, and token usage metrics for any scope (org, team, squad, or individual).
type UsageRollup struct {
	TotalSessions              int                 `json:"total_sessions"`
	CompletedSessions          int                 `json:"completed_sessions"`
	RunningSessions            int                 `json:"running_sessions"`
	WaitingSessions            int                 `json:"waiting_sessions,omitempty"`
	FailedSessions             int                 `json:"failed_sessions"`
	QuotaSessions              int                 `json:"quota_sessions,omitempty"`
	StoppedSessions            int                 `json:"stopped_sessions,omitempty"`
	MultiRunSessions           int                 `json:"multi_run_sessions"`
	SubagentSessions           int                 `json:"subagent_sessions"`
	AvgRunsPerSession          float64             `json:"avg_runs_per_session"`
	AvgRunsPerSessionLabel     string              `json:"avg_runs_per_session_label"`
	MaxRunsInSession           int                 `json:"max_runs_in_session"`
	AvgTokensPerSession        int64               `json:"avg_tokens_per_session"`
	AvgSessionTokensCompact    string              `json:"avg_session_tokens_compact"`
	AvgSessionDurationMS       int64               `json:"avg_session_duration_ms"`
	AvgSessionDurationLabel    string              `json:"avg_session_duration_label"`
	MedianSessionDurationMS    int64               `json:"median_session_duration_ms"`
	MedianSessionDurationLabel string              `json:"median_session_duration_label"`
	MaxSessionDurationMS       int64               `json:"max_session_duration_ms"`
	MaxSessionDurationLabel    string              `json:"max_session_duration_label"`
	SessionDepthBuckets        []DurationBucketRow `json:"session_depth_buckets"`

	TotalRuns         int `json:"total_runs"`
	ForegroundRuns    int `json:"foreground_runs"`
	BackgroundRuns    int `json:"background_runs"`
	CompletedRuns     int `json:"completed_runs"`
	RunningRuns       int `json:"running_runs"`
	WaitingRuns       int `json:"waiting_runs,omitempty"`
	FailedRuns        int `json:"failed_runs"`
	QuotaRuns         int `json:"quota_runs"`
	StoppedRuns       int `json:"stopped_runs"`
	CompletionRatePct int `json:"completion_rate_pct"`
	ActiveMembers     int `json:"active_members"`
	TotalMembers      int `json:"total_members"`

	InputTokens         int64  `json:"input_tokens"`
	CacheReadTokens     int64  `json:"cache_read_tokens"`
	OutputTokens        int64  `json:"output_tokens"`
	TotalTokens         int64  `json:"total_tokens"`
	TokensCompact       string `json:"tokens_compact"`
	TokensExact         string `json:"tokens_exact"`
	InputCompact        string `json:"input_compact"`
	CacheCompact        string `json:"cache_compact"`
	OutputCompact       string `json:"output_compact"`
	AvgTokensPerRun     int64  `json:"avg_tokens_per_run"`
	AvgTokensCompact    string `json:"avg_tokens_compact"`
	CacheHitPct         int    `json:"cache_hit_pct"`
	TokensPerMinute     int64  `json:"tokens_per_minute"`
	TokensPerMinCompact string `json:"tokens_per_minute_compact"`
	InputBarPct         int    `json:"input_bar_pct"`
	CacheBarPct         int    `json:"cache_bar_pct"`
	OutputBarPct        int    `json:"output_bar_pct"`

	TotalDurationMS     int64  `json:"total_duration_ms"`
	TotalDurationLabel  string `json:"total_duration_label"`
	AvgDurationMS       int64  `json:"avg_duration_ms"`
	AvgDurationLabel    string `json:"avg_duration_label"`
	MedianDurationMS    int64  `json:"median_duration_ms"`
	MedianDurationLabel string `json:"median_duration_label"`
	P95DurationMS       int64  `json:"p95_duration_ms"`
	P95DurationLabel    string `json:"p95_duration_label"`
	MaxDurationMS       int64  `json:"max_duration_ms"`
	MaxDurationLabel    string `json:"max_duration_label"`

	StepsCount          int    `json:"steps_count"`
	AvgStepsPerRunLabel string `json:"avg_steps_per_run_label"`
	ScreenshotsCount    int    `json:"screenshots_count"`
	CommandsCount       int    `json:"commands_count"`
	FailedCommandsCount int    `json:"failed_commands_count"`
	CommandSuccessPct   int    `json:"command_success_pct"`
	ToolCallsCount      int    `json:"tool_calls_count"`
	ToolErrorsCount     int    `json:"tool_errors_count"`
	ToolSuccessPct      int    `json:"tool_success_pct"`
	ThoughtsCount       int    `json:"thoughts_count"`
	PromptsCount        int    `json:"prompts_count"`
	SubagentBranches    int    `json:"subagent_branches"`

	PrimaryModel string `json:"primary_model,omitempty"`
	LastActiveAt string `json:"last_active_at,omitempty"`

	ActiveBuckets    int                 `json:"active_buckets"`
	PeakBucketLabel  string              `json:"peak_bucket_label,omitempty"`
	PeakBucketTokens string              `json:"peak_bucket_tokens,omitempty"`
	AvgDailyTokens   string              `json:"avg_daily_tokens,omitempty"`
	AvgDailySessions string              `json:"avg_daily_sessions,omitempty"`
	AvgDailyRuns     string              `json:"avg_daily_runs,omitempty"`
	Trend            []UsageTrendBucket  `json:"trend"`
	DurationBuckets  []DurationBucketRow `json:"duration_buckets"`
	Outcomes         []OutcomeBucketRow  `json:"outcomes"`
	Models           []ModelUsageRow     `json:"models"`
	Harnesses        []HarnessUsageRow   `json:"harnesses"`
	Repos            []RepoUsageRow      `json:"repos,omitempty"`
	Tools            []ToolUsageRow      `json:"tools"`
	Apps             []AppUsageRow       `json:"apps"`
	NotableSessions  []NotableSessionRow `json:"notable_sessions"`
	NotableRuns      []NotableRunRow     `json:"notable_runs"`
}

// SquadUsageRow summarizes usage for a squad within a team.
type SquadUsageRow struct {
	ID           string      `json:"id"`
	TeamID       string      `json:"team_id"`
	TeamName     string      `json:"team_name"`
	Name         string      `json:"name"`
	MemberCount  int         `json:"member_count"`
	IsMine       bool        `json:"is_mine"`
	Usage        UsageRollup `json:"usage"`
	TokenShare   int         `json:"token_share_pct"`
	SessionShare int         `json:"session_share_pct"`
	RunShare     int         `json:"run_share_pct"`
}

// TeamUsageRow summarizes usage for a team and its squads.
type TeamUsageRow struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	MemberCount  int             `json:"member_count"`
	SquadCount   int             `json:"squad_count"`
	IsMine       bool            `json:"is_mine"`
	IsSelected   bool            `json:"is_selected"`
	IsUnassigned bool            `json:"is_unassigned,omitempty"`
	InspectHref  string          `json:"inspect_href,omitempty"`
	Usage        UsageRollup     `json:"usage"`
	TokenShare   int             `json:"token_share_pct"`
	SessionShare int             `json:"session_share_pct"`
	RunShare     int             `json:"run_share_pct"`
	Squads       []SquadUsageRow `json:"squads,omitempty"`
}

// MemberUsageRow summarizes usage for a single organization member.
type MemberUsageRow struct {
	Email        string      `json:"email"`
	Initials     string      `json:"initials"`
	Role         string      `json:"role"`
	Enabled      bool        `json:"enabled"`
	IsMe         bool        `json:"is_me"`
	IsSelected   bool        `json:"is_selected"`
	Teams        []string    `json:"teams,omitempty"`
	Squads       []string    `json:"squads,omitempty"`
	InspectHref  string      `json:"inspect_href"`
	SessionsHref string      `json:"sessions_href"`
	RunsHref     string      `json:"runs_href"`
	Usage        UsageRollup `json:"usage"`
	TokenShare   int         `json:"token_share_pct"`
	SessionShare int         `json:"session_share_pct"`
	RunShare     int         `json:"run_share_pct"`
}

// PlanQuotaSummary summarizes org plan limits, seats, retention, and API meters.
type PlanQuotaSummary struct {
	OrgName             string `json:"org_name"`
	PlanID              string `json:"plan_id"`
	PlanName            string `json:"plan_name"`
	MonthlyRuns         int    `json:"monthly_runs"`
	MonthlyLimit        int    `json:"monthly_limit"`
	MonthlyPct          int    `json:"monthly_pct"`
	EnabledSeats        int    `json:"enabled_seats"`
	TotalMembers        int    `json:"total_members"`
	SeatLimit           int    `json:"seat_limit"`
	RetentionLabel      string `json:"retention_label"`
	DefaultVisibility   string `json:"default_visibility"`
	MCPRequests         int64  `json:"mcp_requests"`
	MCPReadOps          int    `json:"mcp_read_ops"`
	MCPMediaBytes       int64  `json:"mcp_media_bytes"`
	MCPMediaLabel       string `json:"mcp_media_label"`
	DailyMediaLimit     int64  `json:"daily_media_limit"`
	DailyMediaLimitText string `json:"daily_media_limit_text"`
}

// ScopeComparisonCard represents one card in the Org vs Team vs Individual top comparison strip.
type ScopeComparisonCard struct {
	Kind            string      `json:"kind"`
	Badge           string      `json:"badge"`
	Title           string      `json:"title"`
	Subtitle        string      `json:"subtitle"`
	Active          bool        `json:"active"`
	FocusHref       string      `json:"focus_href"`
	SessionsHref    string      `json:"sessions_href,omitempty"`
	RunsHref        string      `json:"runs_href,omitempty"`
	EmptyHint       string      `json:"empty_hint,omitempty"`
	Usage           UsageRollup `json:"usage"`
	OrgTokenShare   int         `json:"org_token_share_pct"`
	OrgSessionShare int         `json:"org_session_share_pct"`
	OrgRunShare     int         `json:"org_run_share_pct"`
	HasOrgShare     bool        `json:"has_org_share"`
}

// DashboardDocument is the JSON and template view model for GET /app/dashboard.
type DashboardDocument struct {
	Scope            string                `json:"scope"`
	ScopeTitle       string                `json:"scope_title"`
	ScopeSubtitle    string                `json:"scope_subtitle"`
	Range            string                `json:"range"`
	RangeLabel       string                `json:"range_label"`
	SelectedTeamID   string                `json:"selected_team_id,omitempty"`
	SelectedMember   string                `json:"selected_member,omitempty"`
	ViewerEmail      string                `json:"viewer_email"`
	GeneratedAt      string                `json:"generated_at"`
	OrgComparison    ScopeComparisonCard   `json:"org_comparison"`
	TeamComparison   ScopeComparisonCard   `json:"team_comparison"`
	IndivComparison  ScopeComparisonCard   `json:"individual_comparison"`
	Comparisons      []ScopeComparisonCard `json:"-"`
	Focus            UsageRollup           `json:"focus"`
	PlanQuota        PlanQuotaSummary      `json:"plan_quota"`
	Teams            []TeamUsageRow        `json:"teams"`
	UnassignedTeam   *TeamUsageRow         `json:"unassigned_team,omitempty"`
	Members          []MemberUsageRow      `json:"members"`
	AllTeamOptions   []teamOption          `json:"-"`
	AllMemberOptions []memberOption        `json:"-"`
	HasAnyTeams      bool                  `json:"has_any_teams"`
	ExportCSVHref    string                `json:"-"`
	ExportJSONHref   string                `json:"-"`
	Header           template.HTML         `json:"-"`
}

type teamOption struct {
	ID       string
	Name     string
	Count    int
	Selected bool
}

type memberOption struct {
	Email    string
	Label    string
	Selected bool
}

func dashboardHref(scope, rng, teamID, member string) string {
	v := url.Values{}
	if scope != "" && scope != "all" {
		v.Set("scope", scope)
	}
	if rng != "" && rng != "30d" {
		v.Set("range", rng)
	}
	if teamID != "" {
		v.Set("team", teamID)
	}
	if member != "" {
		v.Set("member", member)
	}
	enc := v.Encode()
	if enc == "" {
		return "/app/dashboard"
	}
	return "/app/dashboard?" + enc
}

func dashboardFormatHref(scope, rng, teamID, member, format string) string {
	v := url.Values{}
	if scope != "" && scope != "all" {
		v.Set("scope", scope)
	}
	if rng != "" {
		v.Set("range", rng)
	}
	if teamID != "" {
		v.Set("team", teamID)
	}
	if member != "" {
		v.Set("member", member)
	}
	v.Set("format", format)
	return "/app/dashboard?" + v.Encode()
}

func (s *Server) dashboardPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		next := "/app/dashboard"
		if r.URL.RawQuery != "" {
			next += "?" + r.URL.RawQuery
		}
		if s.beginBrowserLogin(w, r, next) {
			return
		}
		if wantsJSON(r) || strings.EqualFold(r.URL.Query().Get("format"), "json") {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to see usage")
		return
	}
	if !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		writeErr(w, http.StatusForbidden, "missing scope")
		return
	}

	s.scheduleStaleOrgReap(p.OrgID, time.Now().UTC())
	doc, err := s.buildDashboardDocument(r.Context(), r, p)
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "csv" {
		writeDashboardCSV(w, doc)
		return
	}
	if format == "json" || wantsJSON(r) {
		writeJSON(w, http.StatusOK, doc)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", appPageCSP())
	compressHTML(w)
	if err := dashboardPageTmpl.Execute(w, doc); err != nil {
		log.Printf("dashboard page: %v", err)
	}
}

func (s *Server) buildDashboardDocument(ctx context.Context, r *http.Request, p tenant.Principal) (DashboardDocument, error) {
	now := time.Now().UTC()
	rng := resolveDashboardRange(r.URL.Query().Get("range"), now)

	rawScope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	switch rawScope {
	case "org", "team", "individual", "all":
	default:
		rawScope = "all"
	}

	org, err := s.accounts.Org(ctx, p.OrgID)
	if err != nil {
		return DashboardDocument{}, err
	}
	plan := s.effectivePlan(org)

	viewerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	if viewerEmail == "" {
		viewerEmail = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
	}
	// Ensure Principal carries an email for visibility checks when called via org key.
	queryPrincipal := p
	if queryPrincipal.Email == "" {
		queryPrincipal.Email = viewerEmail
	}

	members, _ := s.accounts.ListOrgMembers(ctx, p.OrgID)
	teams, _ := s.accounts.ListTeams(ctx, p.OrgID)
	squads, _ := s.accounts.ListSquads(ctx, p.OrgID)

	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	snap, err := s.accounts.CollectOrgUsage(ctx, queryPrincipal, rng.SinceUnix, rng.SinceISO, monthStart)
	if err != nil {
		return DashboardDocument{}, err
	}

	runs := s.enrichDashboardRuns(ctx, p.OrgID, snap.Runs, now)

	// Build normalized member directory (including any historical run authors).
	type memberMeta struct {
		Email   string
		Role    string
		Enabled bool
		Teams   []string
		Squads  []string
	}
	memberMap := make(map[string]*memberMeta, len(members)+8)
	var memberOrder []string
	enabledSeats := 0
	for _, m := range members {
		norm := strings.ToLower(strings.TrimSpace(m.Email))
		if norm == "" {
			continue
		}
		if m.Enabled {
			enabledSeats++
		}
		if _, exists := memberMap[norm]; !exists {
			memberMap[norm] = &memberMeta{Email: norm, Role: m.Role, Enabled: m.Enabled}
			memberOrder = append(memberOrder, norm)
		}
	}
	for _, run := range runs {
		if run.OwnerNorm == "" {
			continue
		}
		if _, exists := memberMap[run.OwnerNorm]; !exists {
			memberMap[run.OwnerNorm] = &memberMeta{Email: run.OwnerNorm, Role: "author", Enabled: true}
			memberOrder = append(memberOrder, run.OwnerNorm)
		}
	}
	if viewerEmail != "" {
		if _, exists := memberMap[viewerEmail]; !exists {
			memberMap[viewerEmail] = &memberMeta{Email: viewerEmail, Role: "member", Enabled: true}
			memberOrder = append(memberOrder, viewerEmail)
		}
	}

	// Index teams & squads by normalized member email.
	teamMemberSets := make([]map[string]bool, len(teams))
	assignedAnyTeam := make(map[string]bool)
	myTeamIndices := make([]int, 0)
	teamIdxByID := make(map[string]int, len(teams))

	for i, t := range teams {
		teamIdxByID[t.ID] = i
		set := make(map[string]bool, len(t.Members))
		isMine := false
		for _, em := range t.Members {
			norm := strings.ToLower(strings.TrimSpace(em))
			if norm == "" {
				continue
			}
			set[norm] = true
			assignedAnyTeam[norm] = true
			if norm == viewerEmail {
				isMine = true
			}
			if mm := memberMap[norm]; mm != nil {
				mm.Teams = append(mm.Teams, t.Name)
			}
		}
		teamMemberSets[i] = set
		if isMine {
			myTeamIndices = append(myTeamIndices, i)
		}
	}

	squadMemberSets := make([]map[string]bool, len(squads))
	squadsByTeam := make(map[string][]int, len(teams))
	for i, sq := range squads {
		set := make(map[string]bool, len(sq.Members))
		for _, em := range sq.Members {
			norm := strings.ToLower(strings.TrimSpace(em))
			if norm == "" {
				continue
			}
			set[norm] = true
			if mm := memberMap[norm]; mm != nil {
				lbl := sq.Name
				if sq.TeamName != "" {
					lbl += " (" + sq.TeamName + ")"
				}
				mm.Squads = append(mm.Squads, lbl)
			}
		}
		squadMemberSets[i] = set
		squadsByTeam[sq.TeamID] = append(squadsByTeam[sq.TeamID], i)
	}

	// Resolve selected Team & selected Individual.
	reqTeamID := strings.TrimSpace(r.URL.Query().Get("team"))
	if _, valid := teamIdxByID[reqTeamID]; !valid {
		reqTeamID = ""
	}
	reqMember := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("member")))
	if reqMember != "" {
		if _, valid := memberMap[reqMember]; !valid {
			reqMember = ""
		}
	}
	effectiveMember := reqMember
	if effectiveMember == "" {
		effectiveMember = viewerEmail
	}

	// Compute Organization rollup (all runs in org, deduplicated).
	orgRollup := buildUsageRollup(runs, len(memberOrder), rng, now)

	// Compute per-Team & per-Squad rollups.
	teamRows := make([]TeamUsageRow, len(teams))
	for i, t := range teams {
		set := teamMemberSets[i]
		tRuns := filterRunsByMemberSet(runs, set)
		tRollup := buildUsageRollup(tRuns, len(set), rng, now)
		sqIdxs := squadsByTeam[t.ID]
		sqRows := make([]SquadUsageRow, len(sqIdxs))
		for j, sIdx := range sqIdxs {
			sq := squads[sIdx]
			sqSet := squadMemberSets[sIdx]
			sqRuns := filterRunsByMemberSet(runs, sqSet)
			sqRollup := buildUsageRollup(sqRuns, len(sqSet), rng, now)
			sqRows[j] = SquadUsageRow{
				ID:           sq.ID,
				TeamID:       sq.TeamID,
				TeamName:     sq.TeamName,
				Name:         sq.Name,
				MemberCount:  len(sqSet),
				IsMine:       sqSet[viewerEmail],
				Usage:        sqRollup,
				TokenShare:   sharePercent64(sqRollup.TotalTokens, orgRollup.TotalTokens),
				SessionShare: sharePercentInt(sqRollup.TotalSessions, orgRollup.TotalSessions),
				RunShare:     sharePercentInt(sqRollup.TotalRuns, orgRollup.TotalRuns),
			}
		}
		sort.SliceStable(sqRows, func(a, b int) bool {
			if sqRows[a].Usage.TotalTokens != sqRows[b].Usage.TotalTokens {
				return sqRows[a].Usage.TotalTokens > sqRows[b].Usage.TotalTokens
			}
			return sqRows[a].Usage.TotalRuns > sqRows[b].Usage.TotalRuns
		})
		teamRows[i] = TeamUsageRow{
			ID:           t.ID,
			Name:         t.Name,
			MemberCount:  len(set),
			SquadCount:   len(sqRows),
			IsMine:       set[viewerEmail],
			IsSelected:   reqTeamID == t.ID,
			InspectHref:  dashboardHref("team", rng.Key, t.ID, ""),
			Usage:        tRollup,
			TokenShare:   sharePercent64(tRollup.TotalTokens, orgRollup.TotalTokens),
			SessionShare: sharePercentInt(tRollup.TotalSessions, orgRollup.TotalSessions),
			RunShare:     sharePercentInt(tRollup.TotalRuns, orgRollup.TotalRuns),
			Squads:       sqRows,
		}
	}
	sort.SliceStable(teamRows, func(a, b int) bool {
		if teamRows[a].Usage.TotalTokens != teamRows[b].Usage.TotalTokens {
			return teamRows[a].Usage.TotalTokens > teamRows[b].Usage.TotalTokens
		}
		if teamRows[a].Usage.TotalRuns != teamRows[b].Usage.TotalRuns {
			return teamRows[a].Usage.TotalRuns > teamRows[b].Usage.TotalRuns
		}
		return strings.ToLower(teamRows[a].Name) < strings.ToLower(teamRows[b].Name)
	})

	// Unassigned members row (members not designated into any team).
	var unassignedTeam *TeamUsageRow
	if len(teams) > 0 {
		unassignedSet := make(map[string]bool)
		for _, em := range memberOrder {
			if !assignedAnyTeam[em] {
				unassignedSet[em] = true
			}
		}
		if len(unassignedSet) > 0 {
			uRuns := filterRunsByMemberSet(runs, unassignedSet)
			if len(uRuns) > 0 {
				uRollup := buildUsageRollup(uRuns, len(unassignedSet), rng, now)
				unassignedTeam = &TeamUsageRow{
					Name:         "Unassigned to a team",
					MemberCount:  len(unassignedSet),
					IsUnassigned: true,
					Usage:        uRollup,
					TokenShare:   sharePercent64(uRollup.TotalTokens, orgRollup.TotalTokens),
					SessionShare: sharePercentInt(uRollup.TotalSessions, orgRollup.TotalSessions),
					RunShare:     sharePercentInt(uRollup.TotalRuns, orgRollup.TotalRuns),
				}
			}
		}
	}

	// Determine the Team Comparison rollup (selected team, or caller's combined teams, or all designated teams).
	var (
		teamCompareTitle    string
		teamCompareSub      string
		teamCompareEmpty    string
		teamCompareRuns     []enrichedUsageRun
		teamCompareMemCount int
		teamCompareHref     string
		teamSessionsHref    string
		teamRunsHref        string
	)
	switch {
	case reqTeamID != "":
		idx := teamIdxByID[reqTeamID]
		t := teams[idx]
		set := teamMemberSets[idx]
		teamCompareRuns = filterRunsByMemberSet(runs, set)
		teamCompareMemCount = len(set)
		teamCompareTitle = t.Name
		teamCompareSub = fmt.Sprintf("%d %s · %d %s", len(set), pluralWord(len(set), "member", "members"), len(squadsByTeam[t.ID]), pluralWord(len(squadsByTeam[t.ID]), "squad", "squads"))
		teamCompareHref = dashboardHref("team", rng.Key, t.ID, "")
		teamSessionsHref = "/app/sessions?view=team"
		teamRunsHref = "/app/runs?view=team"
	case len(myTeamIndices) == 1:
		idx := myTeamIndices[0]
		t := teams[idx]
		set := teamMemberSets[idx]
		teamCompareRuns = filterRunsByMemberSet(runs, set)
		teamCompareMemCount = len(set)
		teamCompareTitle = t.Name
		teamCompareSub = fmt.Sprintf("Your team · %d %s", len(set), pluralWord(len(set), "member", "members"))
		teamCompareHref = dashboardHref("team", rng.Key, t.ID, "")
		teamSessionsHref = "/app/sessions?view=team"
		teamRunsHref = "/app/runs?view=team"
	case len(myTeamIndices) > 1:
		unionSet := make(map[string]bool)
		var names []string
		for _, idx := range myTeamIndices {
			names = append(names, teams[idx].Name)
			for em := range teamMemberSets[idx] {
				unionSet[em] = true
			}
		}
		teamCompareRuns = filterRunsByMemberSet(runs, unionSet)
		teamCompareMemCount = len(unionSet)
		teamCompareTitle = "Your Teams (" + strconv.Itoa(len(myTeamIndices)) + ")"
		teamCompareSub = strings.Join(names, ", ")
		teamCompareHref = dashboardHref("team", rng.Key, "", "")
		teamSessionsHref = "/app/sessions?view=team"
		teamRunsHref = "/app/runs?view=team"
	case len(teams) > 0:
		unionSet := make(map[string]bool)
		for _, set := range teamMemberSets {
			for em := range set {
				unionSet[em] = true
			}
		}
		teamCompareRuns = filterRunsByMemberSet(runs, unionSet)
		teamCompareMemCount = len(unionSet)
		teamCompareTitle = fmt.Sprintf("All Teams (%d)", len(teams))
		teamCompareSub = fmt.Sprintf("%d designated %s", len(unionSet), pluralWord(len(unionSet), "member", "members"))
		teamCompareHref = dashboardHref("team", rng.Key, teams[0].ID, "")
		teamSessionsHref = "/app/sessions?view=team"
		teamRunsHref = "/app/runs?view=team"
	default:
		teamCompareTitle = "No teams designated"
		teamCompareSub = "Create teams in Organization to group members"
		teamCompareEmpty = "Designate teams & squads in Organization"
		teamCompareHref = dashboardHref("team", rng.Key, "", "")
		teamRunsHref = "/app/organization"
	}
	teamCompareRollup := buildUsageRollup(teamCompareRuns, teamCompareMemCount, rng, now)

	// Compute Individual rollups for all members (or filtered to selected team in Team scope).
	var filterTeamMembers map[string]bool
	if rawScope == "team" && reqTeamID != "" {
		filterTeamMembers = teamMemberSets[teamIdxByID[reqTeamID]]
	}
	runsByOwner := make(map[string][]enrichedUsageRun, len(memberOrder))
	for _, run := range runs {
		if run.OwnerNorm != "" {
			runsByOwner[run.OwnerNorm] = append(runsByOwner[run.OwnerNorm], run)
		}
	}

	var memberRows []MemberUsageRow
	for _, em := range memberOrder {
		if filterTeamMembers != nil && !filterTeamMembers[em] {
			continue
		}
		mm := memberMap[em]
		mRuns := runsByOwner[em]
		mRollup := buildUsageRollup(mRuns, 1, rng, now)
		sessionsLink := "/app/sessions?author=" + url.QueryEscape(em)
		runsLink := "/app/runs?author=" + url.QueryEscape(em)
		if em == viewerEmail {
			sessionsLink = "/app/sessions?view=mine"
			runsLink = "/app/runs?view=mine"
		}
		denomTok := orgRollup.TotalTokens
		denomSessions := orgRollup.TotalSessions
		denomRuns := orgRollup.TotalRuns
		if rawScope == "team" && teamCompareRollup.TotalRuns > 0 {
			denomTok = teamCompareRollup.TotalTokens
			denomSessions = teamCompareRollup.TotalSessions
			denomRuns = teamCompareRollup.TotalRuns
		}
		memberRows = append(memberRows, MemberUsageRow{
			Email:        em,
			Initials:     avatarInitials("", em),
			Role:         mm.Role,
			Enabled:      mm.Enabled,
			IsMe:         em == viewerEmail,
			IsSelected:   rawScope == "individual" && em == effectiveMember,
			Teams:        mm.Teams,
			Squads:       mm.Squads,
			InspectHref:  dashboardHref("individual", rng.Key, reqTeamID, em),
			SessionsHref: sessionsLink,
			RunsHref:     runsLink,
			Usage:        mRollup,
			TokenShare:   sharePercent64(mRollup.TotalTokens, denomTok),
			SessionShare: sharePercentInt(mRollup.TotalSessions, denomSessions),
			RunShare:     sharePercentInt(mRollup.TotalRuns, denomRuns),
		})
	}
	sort.SliceStable(memberRows, func(a, b int) bool {
		if memberRows[a].Usage.TotalTokens != memberRows[b].Usage.TotalTokens {
			return memberRows[a].Usage.TotalTokens > memberRows[b].Usage.TotalTokens
		}
		if memberRows[a].Usage.TotalRuns != memberRows[b].Usage.TotalRuns {
			return memberRows[a].Usage.TotalRuns > memberRows[b].Usage.TotalRuns
		}
		if memberRows[a].Usage.TotalDurationMS != memberRows[b].Usage.TotalDurationMS {
			return memberRows[a].Usage.TotalDurationMS > memberRows[b].Usage.TotalDurationMS
		}
		if memberRows[a].IsMe != memberRows[b].IsMe {
			return memberRows[a].IsMe
		}
		return memberRows[a].Email < memberRows[b].Email
	})

	// Compute Individual comparison card for effectiveMember.
	indivRuns := runsByOwner[effectiveMember]
	indivRollup := buildUsageRollup(indivRuns, 1, rng, now)
	indivTitle := effectiveMember
	indivSub := "Organization member"
	if effectiveMember == viewerEmail {
		indivTitle = effectiveMember
		indivSub = "You"
		if mm := memberMap[effectiveMember]; mm != nil && len(mm.Teams) > 0 {
			indivSub = "You · " + strings.Join(mm.Teams, ", ")
		}
	} else if mm := memberMap[effectiveMember]; mm != nil {
		if len(mm.Teams) > 0 {
			indivSub = strings.Join(mm.Teams, ", ")
		} else if mm.Role != "" {
			indivSub = mm.Role
		}
	}
	indivSessionsHref := "/app/sessions?author=" + url.QueryEscape(effectiveMember)
	indivRunsHref := "/app/runs?author=" + url.QueryEscape(effectiveMember)
	if effectiveMember == viewerEmail {
		indivSessionsHref = "/app/sessions?view=mine"
		indivRunsHref = "/app/runs?view=mine"
	}

	// Determine Focus Rollup based on active scope.
	var (
		focusRollup   UsageRollup
		scopeTitle    string
		scopeSubtitle string
	)
	switch rawScope {
	case "org":
		focusRollup = orgRollup
		scopeTitle = "Organization · " + org.Name
		scopeSubtitle = fmt.Sprintf("%d %s · %d %s · %s", len(memberOrder), pluralWord(len(memberOrder), "member", "members"), len(teams), pluralWord(len(teams), "team", "teams"), rng.Label)
	case "team":
		focusRollup = teamCompareRollup
		scopeTitle = "Team · " + teamCompareTitle
		scopeSubtitle = teamCompareSub + " · " + rng.Label
	case "individual":
		focusRollup = indivRollup
		if effectiveMember == viewerEmail {
			scopeTitle = "Individual · You (" + effectiveMember + ")"
		} else {
			scopeTitle = "Individual · " + effectiveMember
		}
		scopeSubtitle = indivSub + " · " + rng.Label
	default:
		focusRollup = orgRollup
		scopeTitle = "Usage Overview · " + org.Name
		scopeSubtitle = fmt.Sprintf("Organization, team & individual sessions, runs, and steps · %s", rng.Label)
	}

	// Plan & quota summary.
	retDays, retForever, _ := org.EffectiveDays(now)
	retLabel := strconv.Itoa(retDays) + " days"
	if retForever {
		retLabel = "Forever"
	} else if plan.UnlimitedRetention && !org.RetentionConfirmed && org.RetentionDays == nil {
		retLabel = strconv.Itoa(plan.RetentionDays) + "+ days"
	}
	monthlyPct := 0
	if plan.RunsPerMonth > 0 {
		monthlyPct = int(math.Round(float64(snap.MonthlyRunCount) * 100.0 / float64(plan.RunsPerMonth)))
		if monthlyPct > 100 {
			monthlyPct = 100
		}
	}
	planQuota := PlanQuotaSummary{
		OrgName:             org.Name,
		PlanID:              plan.ID,
		PlanName:            plan.Name,
		MonthlyRuns:         snap.MonthlyRunCount,
		MonthlyLimit:        plan.RunsPerMonth,
		MonthlyPct:          monthlyPct,
		EnabledSeats:        enabledSeats,
		TotalMembers:        len(memberOrder),
		SeatLimit:           plan.Seats,
		RetentionLabel:      retLabel,
		DefaultVisibility:   org.EffectiveDefaultVisibility(),
		MCPRequests:         snap.MCPRequests,
		MCPReadOps:          snap.AuditReadOps,
		MCPMediaBytes:       snap.MCPMediaBytes,
		MCPMediaLabel:       formatBytesCompact(snap.MCPMediaBytes),
		DailyMediaLimit:     int64(plan.DailyImageBytes),
		DailyMediaLimitText: formatBytesCompact(int64(plan.DailyImageBytes)),
	}

	// Dropdown options for Team & Individual pickers.
	teamOpts := make([]teamOption, 0, len(teams)+1)
	if len(teams) > 0 {
		allLabel := "All teams"
		if len(myTeamIndices) > 0 {
			allLabel = "Your teams (" + strconv.Itoa(len(myTeamIndices)) + ")"
		}
		teamOpts = append(teamOpts, teamOption{
			ID: "", Name: allLabel, Selected: reqTeamID == "",
		})
		for i, t := range teams {
			lbl := t.Name + " (" + strconv.Itoa(len(teamMemberSets[i])) + ")"
			teamOpts = append(teamOpts, teamOption{
				ID: t.ID, Name: lbl, Count: len(teamMemberSets[i]), Selected: reqTeamID == t.ID,
			})
		}
	}

	memberOpts := make([]memberOption, 0, len(memberOrder))
	for _, em := range memberOrder {
		lbl := em
		if em == viewerEmail {
			lbl = em + " (you)"
		}
		memberOpts = append(memberOpts, memberOption{
			Email: em, Label: lbl, Selected: em == effectiveMember,
		})
	}

	orgCard := ScopeComparisonCard{
		Kind:         "org",
		Badge:        "ORGANIZATION",
		Title:        org.Name,
		Subtitle:     fmt.Sprintf("%d %s · %d %s", len(memberOrder), pluralWord(len(memberOrder), "member", "members"), len(teams), pluralWord(len(teams), "team", "teams")),
		Active:       rawScope == "org" || rawScope == "all",
		FocusHref:    dashboardHref("org", rng.Key, reqTeamID, reqMember),
		SessionsHref: "/app/sessions?view=org",
		RunsHref:     "/app/runs?view=org",
		Usage:        orgRollup,
	}
	teamCard := ScopeComparisonCard{
		Kind:            "team",
		Badge:           "TEAM",
		Title:           teamCompareTitle,
		Subtitle:        teamCompareSub,
		Active:          rawScope == "team",
		FocusHref:       teamCompareHref,
		SessionsHref:    teamSessionsHref,
		RunsHref:        teamRunsHref,
		EmptyHint:       teamCompareEmpty,
		Usage:           teamCompareRollup,
		OrgTokenShare:   sharePercent64(teamCompareRollup.TotalTokens, orgRollup.TotalTokens),
		OrgSessionShare: sharePercentInt(teamCompareRollup.TotalSessions, orgRollup.TotalSessions),
		OrgRunShare:     sharePercentInt(teamCompareRollup.TotalRuns, orgRollup.TotalRuns),
		HasOrgShare:     len(teams) > 0,
	}
	indivCard := ScopeComparisonCard{
		Kind:            "individual",
		Badge:           "INDIVIDUAL",
		Title:           indivTitle,
		Subtitle:        indivSub,
		Active:          rawScope == "individual",
		FocusHref:       dashboardHref("individual", rng.Key, reqTeamID, effectiveMember),
		SessionsHref:    indivSessionsHref,
		RunsHref:        indivRunsHref,
		Usage:           indivRollup,
		OrgTokenShare:   sharePercent64(indivRollup.TotalTokens, orgRollup.TotalTokens),
		OrgSessionShare: sharePercentInt(indivRollup.TotalSessions, orgRollup.TotalSessions),
		OrgRunShare:     sharePercentInt(indivRollup.TotalRuns, orgRollup.TotalRuns),
		HasOrgShare:     true,
	}

	return DashboardDocument{
		Scope:            rawScope,
		ScopeTitle:       scopeTitle,
		ScopeSubtitle:    scopeSubtitle,
		Range:            rng.Key,
		RangeLabel:       rng.Label,
		SelectedTeamID:   reqTeamID,
		SelectedMember:   effectiveMember,
		ViewerEmail:      viewerEmail,
		GeneratedAt:      now.Format(time.RFC3339),
		OrgComparison:    orgCard,
		TeamComparison:   teamCard,
		IndivComparison:  indivCard,
		Comparisons:      []ScopeComparisonCard{orgCard, teamCard, indivCard},
		Focus:            focusRollup,
		PlanQuota:        planQuota,
		Teams:            teamRows,
		UnassignedTeam:   unassignedTeam,
		Members:          memberRows,
		AllTeamOptions:   teamOpts,
		AllMemberOptions: memberOpts,
		HasAnyTeams:      len(teams) > 0,
		ExportCSVHref:    dashboardFormatHref(rawScope, rng.Key, reqTeamID, reqMember, "csv"),
		ExportJSONHref:   dashboardFormatHref(rawScope, rng.Key, reqTeamID, reqMember, "json"),
		Header:           s.pageHeader(r, "dashboard"),
	}, nil
}

func resolveDashboardCanonicalSessionID(rec tenant.UsageRunRecord, byID map[string]tenant.UsageRunRecord) string {
	if rec.IsBackground && rec.PreviousRunID != "" {
		cur := rec
		seen := map[string]bool{cur.ID: true}
		for depth := 0; depth < 16 && cur.PreviousRunID != ""; depth++ {
			if seen[cur.PreviousRunID] {
				break
			}
			seen[cur.PreviousRunID] = true
			par, ok := byID[cur.PreviousRunID]
			if !ok {
				break
			}
			cur = par
			if !cur.IsBackground {
				if s := strings.TrimSpace(cur.SessionID); s != "" {
					return s
				}
				return "run:" + cur.ID
			}
		}
		if s := strings.TrimSpace(rec.SessionID); s != "" {
			return s
		}
	}
	if s := strings.TrimSpace(rec.SessionID); s != "" {
		return s
	}
	return "run:" + rec.ID
}

func dashboardBackgroundBadge(rec tenant.UsageRunRecord) string {
	if !rec.IsBackground {
		return ""
	}
	base := "Background"
	switch strings.ToLower(strings.TrimSpace(rec.BackgroundKind)) {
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
	if ag := strings.TrimSpace(rec.AgentName); ag != "" {
		return base + " · " + ag
	}
	if role := strings.TrimSpace(rec.AgentRole); role != "" {
		return base + " · " + role
	}
	return base
}

func (s *Server) enrichDashboardRuns(ctx context.Context, orgID string, raw []tenant.UsageRunRecord, now time.Time) []enrichedUsageRun {
	out := make([]enrichedUsageRun, len(raw))
	if len(raw) == 0 {
		return out
	}

	byID := make(map[string]tenant.UsageRunRecord, len(raw))
	for i := range raw {
		byID[raw[i].ID] = raw[i]
	}

	// Finalized runs with manifest_synced = 1 already carry their outcome, finalized_at,
	// and frame span timestamps directly from SQL with zero GCS calls.
	manifests := make([]cachedRunManifest, len(raw))
	var fetchIndices []int
	uncachedBudget := maxUncachedDashboardManifests
	for i := range raw {
		rec := raw[i]
		if rec.Finalized && rec.ManifestSynced {
			manifests[i] = cachedRunManifest{
				Finalized:      true,
				FinalizedAt:    rec.FinalizedAt,
				Outcome:        rec.Outcome,
				OutcomeDetail:  rec.OutcomeDetail,
				Killed:         rec.Killed,
				Hostname:       rec.Hostname,
				FrameCountHint: rec.FrameCount,
			}
			continue
		}
		if s.runCache != nil {
			if hit, ok := s.runCache.getManifest(rec.ID, rec.Finalized, rec.FrameCount, now); ok {
				manifests[i] = hit
				continue
			}
		}
		if uncachedBudget > 0 && (rec.Finalized || rec.FrameCount > 0) {
			uncachedBudget--
			fetchIndices = append(fetchIndices, i)
		}
	}

	if len(fetchIndices) > 0 {
		sem := make(chan struct{}, manifestFetchPar)
		var wg sync.WaitGroup
		for _, idx := range fetchIndices {
			idx := idx
			rec := raw[idx]
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if man, err := s.loadCachedManifest(ctx, rec.ID, rec.Finalized, rec.FrameCount, now); err == nil {
					manifests[idx] = man
					if rec.Finalized && !rec.ManifestSynced {
						s.saveManifestMetaFromCached(ctx, orgID, rec.ID, man, len(man.Frames) == 0)
					}
				}
			}()
		}
		wg.Wait()
	}

	for i := range raw {
		rec := raw[i]
		man := manifests[i]

		var maxFrameNS int64
		var spans []contract.EntrySpan
		if rec.Finalized && rec.ManifestSynced {
			if minT, okMin := contract.ParseStepTime(rec.MinFrameTS); okMin {
				maxT := minT
				if t2, okMax := contract.ParseStepTime(rec.MaxFrameTS); okMax && t2.After(maxT) {
					maxT = t2
				}
				maxFrameNS = maxT.UnixNano()
				spans = append(spans, contract.EntrySpan{Start: minT, End: maxT})
			}
		} else if len(man.Frames) > 0 {
			var minF, maxF time.Time
			haveF := false
			for _, f := range man.Frames {
				if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok && !sp.Start.IsZero() {
					if !haveF || sp.Start.Before(minF) {
						minF = sp.Start
					}
					if !haveF || sp.End.After(maxF) {
						maxF = sp.End
					}
					haveF = true
				}
			}
			if haveF {
				maxFrameNS = maxF.UnixNano()
				spans = append(spans, contract.EntrySpan{Start: minF, End: maxF})
			}
		}
		if rec.HasSpan {
			spans = append(spans, contract.EntrySpan{Start: rec.MinSpanStart, End: rec.MaxSpanEnd})
		}

		stCode, stLabel, _ := contract.ResolveStepStatusAt(rec.Finalized, man.Outcome, man.OutcomeDetail, rec.StatusEvents, maxFrameNS, rec.LatestCmdNS)

		durMS, liveStartMS := contract.ComputeStepTiming(rec.CreatedAt, rec.Finalized, man.FinalizedAt, spans, now)

		frameCount := rec.FrameCount
		if len(man.Frames) > frameCount {
			frameCount = len(man.Frames)
		}
		rec.FrameCount = frameCount

		steps := 0
		if subTotal := frameCount + rec.CommandCount + rec.SubstantiveTraceCnt; subTotal > 0 {
			steps = subTotal
		} else if rec.EmptySessionHeartCnt > 0 {
			steps = 1
		}

		ct, hasCT := contract.ParseStepTime(rec.CreatedAt)
		if !hasCT && rec.CreatedUnix > 0 {
			ct = time.Unix(0, rec.CreatedUnix).UTC()
			hasCT = true
		}

		out[i] = enrichedUsageRun{
			UsageRunRecord:     rec,
			OwnerNorm:          strings.ToLower(strings.TrimSpace(rec.OwnerEmail)),
			CanonicalSessionID: resolveDashboardCanonicalSessionID(rec, byID),
			CreatedTime:        ct,
			HasCreatedTime:     hasCT,
			DurationMS:         durMS,
			LiveStartMS:        liveStartMS,
			RunStatus:          stCode,
			RunStatusLabel:     stLabel,
			StepsCount:         steps,
		}
	}
	return out
}

func filterRunsByMemberSet(runs []enrichedUsageRun, members map[string]bool) []enrichedUsageRun {
	if len(runs) == 0 || len(members) == 0 {
		return nil
	}
	out := make([]enrichedUsageRun, 0, len(runs))
	for _, r := range runs {
		if members[r.OwnerNorm] {
			out = append(out, r)
		}
	}
	return out
}

func computeCacheHitPct(inTok, cacheTok, totalTok, outTok int64) int {
	if cacheTok <= 0 {
		return 0
	}
	promptTotal := inTok + cacheTok
	if totalTok > 0 && inTok >= cacheTok && totalTok == inTok+outTok {
		promptTotal = inTok
	}
	if promptTotal <= 0 {
		return 0
	}
	pct := int(math.Round(float64(cacheTok) * 100.0 / float64(promptTotal)))
	if pct > 100 {
		pct = 100
	}
	if pct < 0 {
		pct = 0
	}
	return pct
}

func formatCompactRatio(val float64) string {
	if val <= 0 {
		return "0"
	}
	if val >= 10 {
		return strconv.Itoa(int(math.Round(val)))
	}
	return strings.TrimSuffix(strconv.FormatFloat(val, 'f', 1, 64), ".0")
}

type dashboardSessionAccum struct {
	sessionID       string
	runCount        int
	foregroundCount int
	backgroundCount int
	hasSubagents    bool
	stepsCount      int
	inTok           int64
	cacheTok        int64
	outTok          int64
	totalTok        int64
	durationMS      int64
	running         bool
	killed          bool
	hasWaitActiveFg bool
	hasWaitActiveBg bool
	hasRunActiveFg  bool
	hasErrorFg      bool
	hasQuotaFg      bool
	hasStoppedFg    bool
	latestFgStatus  string
	runsChron       []enrichedUsageRun
}

func isSubagentUsageRun(r enrichedUsageRun) bool {
	switch strings.ToLower(strings.TrimSpace(r.BackgroundKind)) {
	case "subagent", "workflow", "swarm":
		return true
	}
	if r.SubagentBranchCount > 0 || r.SubagentEventCount > 0 {
		return true
	}
	return r.IsBackground && (strings.TrimSpace(r.AgentName) != "" || strings.TrimSpace(r.AgentRole) != "")
}

func resolveSessionStatusSummary(sa *dashboardSessionAccum) (status, label string) {
	switch {
	case sa.hasWaitActiveFg || (sa.hasWaitActiveBg && !sa.hasRunActiveFg):
		return contract.StepStatusWaitingForUser, "Waiting for user"
	case sa.running:
		return contract.StepStatusRunning, "Running"
	case sa.killed:
		return "killed", "Killed"
	case sa.latestFgStatus == contract.StepStatusWaitingForUser:
		return contract.StepStatusWaitingForUser, "Waiting for user"
	case sa.hasErrorFg:
		return contract.StepStatusError, "Error"
	case sa.hasQuotaFg:
		return contract.StepStatusQuotaExceeded, "Out of quota"
	case sa.hasStoppedFg:
		return contract.StepStatusStoppedByUser, "Stopped by user"
	default:
		return contract.StepStatusCompleted, "Completed"
	}
}

func buildUsageRollup(runs []enrichedUsageRun, totalMembers int, rng dashboardRangeSpec, now time.Time) UsageRollup {
	roll := UsageRollup{
		TotalRuns:         len(runs),
		TotalMembers:      totalMembers,
		CommandSuccessPct: 100,
		ToolSuccessPct:    100,
	}

	activeAuthors := make(map[string]struct{})
	durations := make([]int64, 0, len(runs))

	type modelAgg struct {
		sessions map[string]struct{}
		runs     int
		calls    int
		inTok    int64
		cacheTok int64
		outTok   int64
		totalTok int64
		durMS    int64
	}
	type harnessAgg struct {
		sessions map[string]struct{}
		runs     int
		totalTok int64
		durMS    int64
	}
	type repoAgg struct {
		sessions map[string]struct{}
		branches map[string]struct{}
		runs     int
		steps    int
		totalTok int64
		durMS    int64
	}
	type toolAgg struct {
		runs   int
		calls  int
		errors int
		durMS  int64
	}
	type appAgg struct {
		runs   int
		frames int
	}

	modelsMap := make(map[string]*modelAgg)
	harnessesMap := make(map[string]*harnessAgg)
	reposMap := make(map[string]*repoAgg)
	toolsMap := make(map[string]*toolAgg)
	appsMap := make(map[string]*appAgg)

	var durUnder10s, dur10sTo1m, dur1mTo5m, dur5mTo15m, durOver15m int
	var latestTime time.Time

	// Sort chronologically for accurate session status & title folding.
	chron := make([]enrichedUsageRun, len(runs))
	copy(chron, runs)
	sort.SliceStable(chron, func(i, j int) bool {
		if chron[i].CreatedUnix != chron[j].CreatedUnix {
			return chron[i].CreatedUnix < chron[j].CreatedUnix
		}
		return chron[i].ID < chron[j].ID
	})

	sessMap := make(map[string]*dashboardSessionAccum)
	var sessOrder []string

	for _, r := range chron {
		if r.OwnerNorm != "" {
			activeAuthors[r.OwnerNorm] = struct{}{}
		}
		if r.HasCreatedTime && (latestTime.IsZero() || r.CreatedTime.After(latestTime)) {
			latestTime = r.CreatedTime
		}

		if r.IsBackground {
			roll.BackgroundRuns++
		} else {
			roll.ForegroundRuns++
		}

		switch r.RunStatus {
		case contract.StepStatusRunning:
			roll.RunningRuns++
		case contract.StepStatusWaitingForUser:
			roll.WaitingRuns++
		case contract.StepStatusQuotaExceeded:
			roll.QuotaRuns++
		case contract.StepStatusStoppedByUser:
			roll.StoppedRuns++
		case contract.StepStatusError:
			roll.FailedRuns++
		default:
			roll.CompletedRuns++
		}

		sid := r.CanonicalSessionID
		if sid == "" {
			sid = "run:" + r.ID
		}
		sa := sessMap[sid]
		if sa == nil {
			sa = &dashboardSessionAccum{sessionID: sid}
			sessMap[sid] = sa
			sessOrder = append(sessOrder, sid)
		}
		sa.runsChron = append(sa.runsChron, r)
		sa.runCount++
		if r.IsBackground {
			sa.backgroundCount++
		} else {
			sa.foregroundCount++
		}
		if isSubagentUsageRun(r) {
			sa.hasSubagents = true
		}
		sa.stepsCount += r.StepsCount
		sa.inTok += r.InputTokens
		sa.cacheTok += r.CacheReadTokens
		sa.outTok += r.OutputTokens
		sa.totalTok += r.TotalTokens
		if r.DurationMS > 0 {
			sa.durationMS += r.DurationMS
		}
		if !r.Finalized {
			sa.running = true
			if r.RunStatus == contract.StepStatusWaitingForUser {
				if r.IsBackground {
					sa.hasWaitActiveBg = true
				} else {
					sa.hasWaitActiveFg = true
				}
			} else if !r.IsBackground && r.RunStatus == contract.StepStatusRunning {
				sa.hasRunActiveFg = true
			}
		}
		if r.Killed && !r.IsBackground {
			sa.killed = true
		}

		roll.InputTokens += r.InputTokens
		roll.CacheReadTokens += r.CacheReadTokens
		roll.OutputTokens += r.OutputTokens
		roll.TotalTokens += r.TotalTokens

		if r.DurationMS > 0 {
			roll.TotalDurationMS += r.DurationMS
		}
		durations = append(durations, r.DurationMS)

		switch {
		case r.DurationMS < 10_000:
			durUnder10s++
		case r.DurationMS < 60_000:
			dur10sTo1m++
		case r.DurationMS < 5*60_000:
			dur1mTo5m++
		case r.DurationMS < 15*60_000:
			dur5mTo15m++
		default:
			durOver15m++
		}

		roll.StepsCount += r.StepsCount
		roll.ScreenshotsCount += r.FrameCount
		roll.CommandsCount += r.CommandCount
		roll.FailedCommandsCount += r.FailedCommandCount
		roll.ToolCallsCount += r.ToolCallCount
		roll.ToolErrorsCount += r.ToolErrorCount
		roll.ThoughtsCount += r.ThoughtCount
		roll.PromptsCount += r.PromptCount
		roll.SubagentBranches += r.SubagentBranchCount

		for mName, mAcc := range r.Models {
			ag := modelsMap[mName]
			if ag == nil {
				ag = &modelAgg{sessions: make(map[string]struct{})}
				modelsMap[mName] = ag
			}
			ag.sessions[sid] = struct{}{}
			ag.runs++
			ag.calls += mAcc.Calls
			ag.inTok += mAcc.InputTokens
			ag.cacheTok += mAcc.CacheReadTokens
			ag.outTok += mAcc.OutputTokens
			ag.totalTok += mAcc.TotalTokens
			ag.durMS += mAcc.DurationMS
		}

		hKey := strings.TrimSpace(r.PrimaryHarness)
		if hKey == "" {
			hKey = strings.TrimSpace(r.Source)
		}
		if hKey == "" {
			hKey = "daemon"
		}
		hag := harnessesMap[hKey]
		if hag == nil {
			hag = &harnessAgg{sessions: make(map[string]struct{})}
			harnessesMap[hKey] = hag
		}
		hag.sessions[sid] = struct{}{}
		hag.runs++
		hag.totalTok += r.TotalTokens
		hag.durMS += r.DurationMS

		if r.CallerCanView {
			if repo := strings.TrimSpace(r.GitRepo); repo != "" {
				rag := reposMap[repo]
				if rag == nil {
					rag = &repoAgg{
						sessions: make(map[string]struct{}),
						branches: make(map[string]struct{}),
					}
					reposMap[repo] = rag
				}
				rag.sessions[sid] = struct{}{}
				if br := strings.TrimSpace(r.GitBranch); br != "" {
					rag.branches[br] = struct{}{}
				}
				rag.runs++
				rag.steps += r.StepsCount
				rag.totalTok += r.TotalTokens
				rag.durMS += r.DurationMS
			}
		}

		for tName, tAcc := range r.Tools {
			tag := toolsMap[tName]
			if tag == nil {
				tag = &toolAgg{}
				toolsMap[tName] = tag
			}
			tag.runs++
			tag.calls += tAcc.Calls
			tag.errors += tAcc.Errors
			tag.durMS += tAcc.DurationMS
		}

		for appName, cnt := range r.Apps {
			aag := appsMap[appName]
			if aag == nil {
				aag = &appAgg{}
				appsMap[appName] = aag
			}
			aag.runs++
			aag.frames += cnt
		}
	}

	// Finalize session-level statistics across all sessions in this scope.
	roll.TotalSessions = len(sessOrder)
	sessDurations := make([]int64, 0, len(sessOrder))
	var depth1, depth2To3, depth4To9, depth10Plus int

	for _, sid := range sessOrder {
		sa := sessMap[sid]
		for _, r := range sa.runsChron {
			if sa.foregroundCount == 0 && r.Killed {
				sa.killed = true
			}
			if !r.IsBackground || sa.foregroundCount == 0 {
				sa.latestFgStatus = r.RunStatus
				switch r.RunStatus {
				case contract.StepStatusError:
					sa.hasErrorFg = true
				case contract.StepStatusQuotaExceeded:
					sa.hasQuotaFg = true
				case contract.StepStatusStoppedByUser:
					sa.hasStoppedFg = true
				}
			}
		}
		if sa.runCount > 1 {
			roll.MultiRunSessions++
		}
		if sa.hasSubagents {
			roll.SubagentSessions++
		}
		if sa.runCount > roll.MaxRunsInSession {
			roll.MaxRunsInSession = sa.runCount
		}
		switch {
		case sa.runCount <= 1:
			depth1++
		case sa.runCount <= 3:
			depth2To3++
		case sa.runCount <= 9:
			depth4To9++
		default:
			depth10Plus++
		}
		sessDurations = append(sessDurations, sa.durationMS)

		st, _ := resolveSessionStatusSummary(sa)
		switch st {
		case contract.StepStatusRunning:
			roll.RunningSessions++
		case contract.StepStatusWaitingForUser:
			roll.WaitingSessions++
		case contract.StepStatusQuotaExceeded:
			roll.QuotaSessions++
		case contract.StepStatusStoppedByUser:
			roll.StoppedSessions++
		case contract.StepStatusError, "killed":
			roll.FailedSessions++
		default:
			roll.CompletedSessions++
		}
	}

	if roll.TotalSessions > 0 {
		roll.AvgRunsPerSession = math.Round((float64(roll.TotalRuns)/float64(roll.TotalSessions))*10) / 10
		roll.AvgTokensPerSession = roll.TotalTokens / int64(roll.TotalSessions)
	}
	roll.AvgRunsPerSessionLabel = formatCompactRatio(roll.AvgRunsPerSession)
	roll.AvgSessionTokensCompact = contract.FormatTokenCount(roll.AvgTokensPerSession)

	if len(sessDurations) > 0 {
		sort.Slice(sessDurations, func(i, j int) bool { return sessDurations[i] < sessDurations[j] })
		roll.AvgSessionDurationMS = roll.TotalDurationMS / int64(len(sessDurations))
		roll.MedianSessionDurationMS = percentileInt64(sessDurations, 0.50)
		roll.MaxSessionDurationMS = sessDurations[len(sessDurations)-1]
	}
	roll.AvgSessionDurationLabel = contract.FormatStepDuration(roll.AvgSessionDurationMS, false)
	roll.MedianSessionDurationLabel = contract.FormatStepDuration(roll.MedianSessionDurationMS, false)
	roll.MaxSessionDurationLabel = contract.FormatStepDuration(roll.MaxSessionDurationMS, false)

	roll.SessionDepthBuckets = []DurationBucketRow{
		{Label: "1 run", Count: depth1, SharePct: sharePercentInt(depth1, roll.TotalSessions)},
		{Label: "2 – 3 runs", Count: depth2To3, SharePct: sharePercentInt(depth2To3, roll.TotalSessions)},
		{Label: "4 – 9 runs", Count: depth4To9, SharePct: sharePercentInt(depth4To9, roll.TotalSessions)},
		{Label: "10+ runs", Count: depth10Plus, SharePct: sharePercentInt(depth10Plus, roll.TotalSessions)},
	}

	roll.ActiveMembers = len(activeAuthors)
	if !latestTime.IsZero() {
		roll.LastActiveAt = latestTime.Format(time.RFC3339)
	}

	finalizedCount := roll.TotalRuns - roll.RunningRuns - roll.WaitingRuns
	if finalizedCount > 0 {
		roll.CompletionRatePct = int(math.Round(float64(roll.CompletedRuns) * 100.0 / float64(finalizedCount)))
	} else if roll.TotalRuns > 0 {
		roll.CompletionRatePct = 100
	}

	roll.TokensCompact = contract.FormatTokenCount(roll.TotalTokens)
	roll.TokensExact = contract.FormatTokenInt(roll.TotalTokens)
	roll.InputCompact = contract.FormatTokenCount(roll.InputTokens)
	roll.CacheCompact = contract.FormatTokenCount(roll.CacheReadTokens)
	roll.OutputCompact = contract.FormatTokenCount(roll.OutputTokens)
	if roll.TotalRuns > 0 {
		roll.AvgTokensPerRun = roll.TotalTokens / int64(roll.TotalRuns)
		roll.AvgStepsPerRunLabel = formatCompactRatio(float64(roll.StepsCount) / float64(roll.TotalRuns))
	} else {
		roll.AvgStepsPerRunLabel = "0"
	}
	roll.AvgTokensCompact = contract.FormatTokenCount(roll.AvgTokensPerRun)
	roll.CacheHitPct = computeCacheHitPct(roll.InputTokens, roll.CacheReadTokens, roll.TotalTokens, roll.OutputTokens)

	if roll.TotalDurationMS > 0 && roll.TotalTokens > 0 {
		roll.TokensPerMinute = int64(math.Round(float64(roll.TotalTokens) / (float64(roll.TotalDurationMS) / 60000.0)))
	}
	roll.TokensPerMinCompact = contract.FormatTokenCount(roll.TokensPerMinute)

	// Proportional bar widths for Input / Cached / Output.
	unCachedIn := roll.InputTokens
	if roll.TotalTokens > 0 && roll.InputTokens >= roll.CacheReadTokens && roll.TotalTokens == roll.InputTokens+roll.OutputTokens {
		unCachedIn = roll.InputTokens - roll.CacheReadTokens
	}
	compSum := unCachedIn + roll.CacheReadTokens + roll.OutputTokens
	if compSum > 0 {
		roll.InputBarPct = int(math.Round(float64(unCachedIn) * 100.0 / float64(compSum)))
		roll.CacheBarPct = int(math.Round(float64(roll.CacheReadTokens) * 100.0 / float64(compSum)))
		roll.OutputBarPct = 100 - roll.InputBarPct - roll.CacheBarPct
		if roll.OutputBarPct < 0 {
			roll.OutputBarPct = 0
		}
	} else if roll.TotalTokens > 0 {
		roll.InputBarPct = 100
	}

	// Run duration statistics (Total, Avg, P50, P95, Max).
	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		roll.AvgDurationMS = roll.TotalDurationMS / int64(len(durations))
		roll.MedianDurationMS = percentileInt64(durations, 0.50)
		roll.P95DurationMS = percentileInt64(durations, 0.95)
		roll.MaxDurationMS = durations[len(durations)-1]
	}
	roll.TotalDurationLabel = formatAggregateDuration(roll.TotalDurationMS)
	roll.AvgDurationLabel = contract.FormatStepDuration(roll.AvgDurationMS, false)
	roll.MedianDurationLabel = contract.FormatStepDuration(roll.MedianDurationMS, false)
	roll.P95DurationLabel = contract.FormatStepDuration(roll.P95DurationMS, false)
	roll.MaxDurationLabel = contract.FormatStepDuration(roll.MaxDurationMS, false)

	if roll.CommandsCount > 0 {
		okCmds := roll.CommandsCount - roll.FailedCommandsCount
		roll.CommandSuccessPct = int(math.Round(float64(okCmds) * 100.0 / float64(roll.CommandsCount)))
	}
	if roll.ToolCallsCount > 0 {
		okTools := roll.ToolCallsCount - roll.ToolErrorsCount
		if okTools < 0 {
			okTools = 0
		}
		roll.ToolSuccessPct = int(math.Round(float64(okTools) * 100.0 / float64(roll.ToolCallsCount)))
	}

	roll.DurationBuckets = []DurationBucketRow{
		{Label: "< 10s", Count: durUnder10s, SharePct: sharePercentInt(durUnder10s, roll.TotalRuns)},
		{Label: "10s – 1m", Count: dur10sTo1m, SharePct: sharePercentInt(dur10sTo1m, roll.TotalRuns)},
		{Label: "1m – 5m", Count: dur1mTo5m, SharePct: sharePercentInt(dur1mTo5m, roll.TotalRuns)},
		{Label: "5m – 15m", Count: dur5mTo15m, SharePct: sharePercentInt(dur5mTo15m, roll.TotalRuns)},
		{Label: "15m+", Count: durOver15m, SharePct: sharePercentInt(durOver15m, roll.TotalRuns)},
	}

	roll.Outcomes = []OutcomeBucketRow{
		{Status: contract.StepStatusCompleted, Label: "Completed", Tone: "info", Count: roll.CompletedRuns, SharePct: sharePercentInt(roll.CompletedRuns, roll.TotalRuns)},
		{Status: contract.StepStatusRunning, Label: "Running", Tone: "run", Count: roll.RunningRuns, SharePct: sharePercentInt(roll.RunningRuns, roll.TotalRuns)},
	}
	if roll.WaitingRuns > 0 {
		roll.Outcomes = append(roll.Outcomes, OutcomeBucketRow{
			Status: contract.StepStatusWaitingForUser, Label: "Waiting for user", Tone: "warn", Count: roll.WaitingRuns, SharePct: sharePercentInt(roll.WaitingRuns, roll.TotalRuns),
		})
	}
	roll.Outcomes = append(roll.Outcomes,
		OutcomeBucketRow{Status: contract.StepStatusQuotaExceeded, Label: "Out of quota", Tone: "warn", Count: roll.QuotaRuns, SharePct: sharePercentInt(roll.QuotaRuns, roll.TotalRuns)},
		OutcomeBucketRow{Status: contract.StepStatusStoppedByUser, Label: "Stopped by user", Tone: "info", Count: roll.StoppedRuns, SharePct: sharePercentInt(roll.StoppedRuns, roll.TotalRuns)},
		OutcomeBucketRow{Status: contract.StepStatusError, Label: "Failed", Tone: "err", Count: roll.FailedRuns, SharePct: sharePercentInt(roll.FailedRuns, roll.TotalRuns)},
	)

	// Build Model rows.
	roll.Models = make([]ModelUsageRow, 0, len(modelsMap))
	for name, ag := range modelsMap {
		avgLat := int64(0)
		if ag.calls > 0 && ag.durMS > 0 {
			avgLat = ag.durMS / int64(ag.calls)
		}
		roll.Models = append(roll.Models, ModelUsageRow{
			Model:           name,
			Sessions:        len(ag.sessions),
			Runs:            ag.runs,
			Calls:           ag.calls,
			InputTokens:     ag.inTok,
			CacheReadTokens: ag.cacheTok,
			OutputTokens:    ag.outTok,
			TotalTokens:     ag.totalTok,
			TokensCompact:   contract.FormatTokenCount(ag.totalTok),
			TokensDetail:    contract.FormatTokenBreakdown(ag.inTok, ag.cacheTok, ag.outTok, ag.totalTok),
			SharePct:        sharePercent64(ag.totalTok, roll.TotalTokens),
			CacheHitPct:     computeCacheHitPct(ag.inTok, ag.cacheTok, ag.totalTok, ag.outTok),
			AvgLatencyMS:    avgLat,
			AvgLatencyLabel: contract.FormatStepDuration(avgLat, false),
		})
	}
	sort.SliceStable(roll.Models, func(a, b int) bool {
		if roll.Models[a].TotalTokens != roll.Models[b].TotalTokens {
			return roll.Models[a].TotalTokens > roll.Models[b].TotalTokens
		}
		if roll.Models[a].Runs != roll.Models[b].Runs {
			return roll.Models[a].Runs > roll.Models[b].Runs
		}
		return roll.Models[a].Model < roll.Models[b].Model
	})
	if len(roll.Models) > 0 {
		roll.PrimaryModel = roll.Models[0].Model
	}
	if len(roll.Models) > 10 {
		roll.Models = roll.Models[:10]
	}

	// Build Harness / Source rows.
	roll.Harnesses = make([]HarnessUsageRow, 0, len(harnessesMap))
	for name, ag := range harnessesMap {
		avgD := int64(0)
		if ag.runs > 0 {
			avgD = ag.durMS / int64(ag.runs)
		}
		roll.Harnesses = append(roll.Harnesses, HarnessUsageRow{
			Name:            name,
			Sessions:        len(ag.sessions),
			Runs:            ag.runs,
			TotalTokens:     ag.totalTok,
			TokensCompact:   contract.FormatTokenCount(ag.totalTok),
			TotalDurationMS: ag.durMS,
			TotalDurLabel:   formatAggregateDuration(ag.durMS),
			AvgDurationMS:   avgD,
			AvgDurLabel:     contract.FormatStepDuration(avgD, false),
			SharePct:        sharePercentInt(ag.runs, roll.TotalRuns),
		})
	}
	sort.SliceStable(roll.Harnesses, func(a, b int) bool {
		if roll.Harnesses[a].Runs != roll.Harnesses[b].Runs {
			return roll.Harnesses[a].Runs > roll.Harnesses[b].Runs
		}
		if roll.Harnesses[a].TotalTokens != roll.Harnesses[b].TotalTokens {
			return roll.Harnesses[a].TotalTokens > roll.Harnesses[b].TotalTokens
		}
		return roll.Harnesses[a].Name < roll.Harnesses[b].Name
	})
	if len(roll.Harnesses) > 8 {
		roll.Harnesses = roll.Harnesses[:8]
	}

	// Build Visible Git Repository rows.
	roll.Repos = make([]RepoUsageRow, 0, len(reposMap))
	for name, ag := range reposMap {
		roll.Repos = append(roll.Repos, RepoUsageRow{
			Repo:            name,
			Sessions:        len(ag.sessions),
			Runs:            ag.runs,
			Steps:           ag.steps,
			BranchesCount:   len(ag.branches),
			TotalTokens:     ag.totalTok,
			TokensCompact:   contract.FormatTokenCount(ag.totalTok),
			TotalDurationMS: ag.durMS,
			TotalDurLabel:   formatAggregateDuration(ag.durMS),
			SharePct:        sharePercentInt(len(ag.sessions), roll.TotalSessions),
		})
	}
	sort.SliceStable(roll.Repos, func(a, b int) bool {
		if roll.Repos[a].Sessions != roll.Repos[b].Sessions {
			return roll.Repos[a].Sessions > roll.Repos[b].Sessions
		}
		if roll.Repos[a].TotalTokens != roll.Repos[b].TotalTokens {
			return roll.Repos[a].TotalTokens > roll.Repos[b].TotalTokens
		}
		return roll.Repos[a].Repo < roll.Repos[b].Repo
	})
	if len(roll.Repos) > 6 {
		roll.Repos = roll.Repos[:6]
	}

	// Build Tool rows.
	roll.Tools = make([]ToolUsageRow, 0, len(toolsMap))
	for name, ag := range toolsMap {
		avgD := int64(0)
		if ag.calls > 0 && ag.durMS > 0 {
			avgD = ag.durMS / int64(ag.calls)
		}
		roll.Tools = append(roll.Tools, ToolUsageRow{
			Tool:          name,
			Calls:         ag.calls,
			Runs:          ag.runs,
			Errors:        ag.errors,
			ErrorRatePct:  sharePercentInt(ag.errors, ag.calls),
			AvgDurationMS: avgD,
			AvgDurLabel:   contract.FormatStepDuration(avgD, false),
			SharePct:      sharePercentInt(ag.calls, roll.ToolCallsCount),
		})
	}
	sort.SliceStable(roll.Tools, func(a, b int) bool {
		if roll.Tools[a].Calls != roll.Tools[b].Calls {
			return roll.Tools[a].Calls > roll.Tools[b].Calls
		}
		return roll.Tools[a].Tool < roll.Tools[b].Tool
	})
	if len(roll.Tools) > 8 {
		roll.Tools = roll.Tools[:8]
	}

	// Build Captured App rows.
	roll.Apps = make([]AppUsageRow, 0, len(appsMap))
	for name, ag := range appsMap {
		roll.Apps = append(roll.Apps, AppUsageRow{
			App:         name,
			Screenshots: ag.frames,
			Runs:        ag.runs,
			SharePct:    sharePercentInt(ag.frames, roll.ScreenshotsCount),
		})
	}
	sort.SliceStable(roll.Apps, func(a, b int) bool {
		if roll.Apps[a].Screenshots != roll.Apps[b].Screenshots {
			return roll.Apps[a].Screenshots > roll.Apps[b].Screenshots
		}
		return roll.Apps[a].App < roll.Apps[b].App
	})
	if len(roll.Apps) > 6 {
		roll.Apps = roll.Apps[:6]
	}

	// Build Time-Series Trend buckets.
	roll.Trend, roll.ActiveBuckets, roll.PeakBucketLabel, roll.PeakBucketTokens, roll.AvgDailyTokens, roll.AvgDailySessions, roll.AvgDailyRuns = buildTrendBuckets(runs, rng, now)

	// Build Notable Visible Sessions & Notable Visible Runs (strictly CallerCanView == true).
	var visibleChron []enrichedUsageRun
	for _, r := range chron {
		if r.CallerCanView {
			visibleChron = append(visibleChron, r)
		}
	}

	visSessTitleByID := make(map[string]string)
	if len(visibleChron) > 0 {
		type visSessBuild struct {
			dashboardSessionAccum
			title      string
			ownerEmail string
			gitRepo    string
			gitBranch  string
			harness    string
			model      string
			visibility string
			updatedAt  string
			updatedNS  int64
			agentNames []string
			agentSeen  map[string]bool
		}
		visSessMap := make(map[string]*visSessBuild)
		var visSessOrder []string
		for _, vr := range visibleChron {
			sid := vr.CanonicalSessionID
			if sid == "" {
				sid = "run:" + vr.ID
			}
			vs := visSessMap[sid]
			if vs == nil {
				rVis := vr.Visibility
				if rVis == "" {
					rVis = contract.VisPrivate
				}
				vs = &visSessBuild{
					dashboardSessionAccum: dashboardSessionAccum{sessionID: sid},
					ownerEmail:            vr.OwnerEmail,
					visibility:            rVis,
					updatedAt:             vr.CreatedAt,
					updatedNS:             vr.CreatedUnix,
					agentSeen:             make(map[string]bool),
				}
				visSessMap[sid] = vs
				visSessOrder = append(visSessOrder, sid)
			}
			vs.runsChron = append(vs.runsChron, vr)
			vs.runCount++
			if vr.IsBackground {
				vs.backgroundCount++
			} else {
				vs.foregroundCount++
			}
			vs.stepsCount += vr.StepsCount
			vs.inTok += vr.InputTokens
			vs.cacheTok += vr.CacheReadTokens
			vs.outTok += vr.OutputTokens
			vs.totalTok += vr.TotalTokens
			if vr.DurationMS > 0 {
				vs.durationMS += vr.DurationMS
			}
			if !vr.Finalized {
				vs.running = true
				if vr.RunStatus == contract.StepStatusWaitingForUser {
					if vr.IsBackground {
						vs.hasWaitActiveBg = true
					} else {
						vs.hasWaitActiveFg = true
					}
				} else if !vr.IsBackground && vr.RunStatus == contract.StepStatusRunning {
					vs.hasRunActiveFg = true
				}
			}
			if vr.Killed && !vr.IsBackground {
				vs.killed = true
			}
			if !vr.IsBackground {
				if st := strings.TrimSpace(vr.SessionTitle); st != "" {
					vs.title = st
				}
				if vr.Visibility != "" {
					vs.visibility = vr.Visibility
				}
			} else if vs.title == "" {
				if st := strings.TrimSpace(vr.SessionTitle); st != "" {
					vs.title = st
				}
			}
			if vr.GitRepo != "" && vs.gitRepo == "" {
				vs.gitRepo = vr.GitRepo
			}
			if vr.GitBranch != "" && vs.gitBranch == "" {
				vs.gitBranch = vr.GitBranch
			}
			if vr.PrimaryHarness != "" && (vs.harness == "" || !vr.IsBackground) {
				vs.harness = vr.PrimaryHarness
			}
			if vr.PrimaryModel != "" && (vs.model == "" || !vr.IsBackground) {
				vs.model = vr.PrimaryModel
			}
			for _, ag := range []string{strings.TrimSpace(vr.AgentRole), strings.TrimSpace(vr.AgentName)} {
				if ag == "" {
					continue
				}
				low := strings.ToLower(ag)
				if !vs.agentSeen[low] {
					vs.agentSeen[low] = true
					vs.agentNames = append(vs.agentNames, ag)
				}
				break
			}
			if vr.CreatedUnix >= vs.updatedNS {
				vs.updatedNS = vr.CreatedUnix
				vs.updatedAt = vr.CreatedAt
			}
		}

		notableSessions := make([]NotableSessionRow, 0, len(visSessOrder))
		for _, sid := range visSessOrder {
			vs := visSessMap[sid]
			for _, r := range vs.runsChron {
				if vs.foregroundCount == 0 && r.Killed {
					vs.killed = true
				}
				if !r.IsBackground || vs.foregroundCount == 0 {
					vs.latestFgStatus = r.RunStatus
					switch r.RunStatus {
					case contract.StepStatusError:
						vs.hasErrorFg = true
					case contract.StepStatusQuotaExceeded:
						vs.hasQuotaFg = true
					case contract.StepStatusStoppedByUser:
						vs.hasStoppedFg = true
					}
				}
			}
			if vs.title == "" {
				for _, r := range vs.runsChron {
					if !r.IsBackground {
						t := strings.TrimSpace(r.Name)
						if t == "" {
							t = r.PromptTitle
						}
						if t != "" {
							vs.title = t
							break
						}
					}
				}
			}
			if vs.title == "" && len(vs.runsChron) > 0 {
				r0 := vs.runsChron[0]
				vs.title = strings.TrimSpace(r0.Name)
				if vs.title == "" {
					vs.title = r0.PromptTitle
				}
			}
			if vs.title == "" {
				vs.title = sid
			}
			visSessTitleByID[sid] = vs.title
			stCode, stLabel := resolveSessionStatusSummary(&vs.dashboardSessionAccum)
			notableSessions = append(notableSessions, NotableSessionRow{
				SessionID:       sid,
				Href:            "/app/sessions/" + url.PathEscape(sid),
				Title:           vs.title,
				OwnerEmail:      vs.ownerEmail,
				RepoLabel:       formatRepoBranch(vs.gitRepo, vs.gitBranch),
				AgentNames:      vs.agentNames,
				Running:         vs.running,
				Status:          stCode,
				StatusLabel:     stLabel,
				DurationMS:      vs.durationMS,
				DurationLabel:   contract.FormatStepDuration(vs.durationMS, vs.running),
				RunCount:        vs.runCount,
				ForegroundCount: vs.foregroundCount,
				BackgroundCount: vs.backgroundCount,
				StepsCount:      vs.stepsCount,
				TotalTokens:     vs.totalTok,
				TokenSummary:    contract.FormatTokenSummary(vs.totalTok),
				TokenDetail:     contract.FormatTokenBreakdown(vs.inTok, vs.cacheTok, vs.outTok, vs.totalTok),
				Model:           vs.model,
				Harness:         vs.harness,
				Visibility:      vs.visibility,
				UpdatedAt:       vs.updatedAt,
			})
		}
		sort.SliceStable(notableSessions, func(a, b int) bool {
			if notableSessions[a].TotalTokens != notableSessions[b].TotalTokens {
				return notableSessions[a].TotalTokens > notableSessions[b].TotalTokens
			}
			if notableSessions[a].DurationMS != notableSessions[b].DurationMS {
				return notableSessions[a].DurationMS > notableSessions[b].DurationMS
			}
			return notableSessions[a].RunCount > notableSessions[b].RunCount
		})
		if len(notableSessions) > 8 {
			notableSessions = notableSessions[:8]
		}
		roll.NotableSessions = notableSessions
	} else {
		roll.NotableSessions = []NotableSessionRow{}
	}

	visibleRuns := make([]enrichedUsageRun, len(visibleChron))
	copy(visibleRuns, visibleChron)
	sort.SliceStable(visibleRuns, func(a, b int) bool {
		if visibleRuns[a].TotalTokens != visibleRuns[b].TotalTokens {
			return visibleRuns[a].TotalTokens > visibleRuns[b].TotalTokens
		}
		if visibleRuns[a].DurationMS != visibleRuns[b].DurationMS {
			return visibleRuns[a].DurationMS > visibleRuns[b].DurationMS
		}
		return visibleRuns[a].CreatedUnix > visibleRuns[b].CreatedUnix
	})
	if len(visibleRuns) > 8 {
		visibleRuns = visibleRuns[:8]
	}
	roll.NotableRuns = make([]NotableRunRow, len(visibleRuns))
	for i, vr := range visibleRuns {
		title := strings.TrimSpace(vr.Name)
		if title == "" {
			title = vr.PromptTitle
		}
		if title == "" {
			title = vr.ID
		}
		href := "/app/runs/" + vr.ID
		if contract.ValidShareID(vr.ShareID) {
			href = "/s/" + vr.ShareID
		}
		sid := vr.CanonicalSessionID
		if sid == "" {
			sid = "run:" + vr.ID
		}
		sTitle := visSessTitleByID[sid]
		if sTitle == "" {
			sTitle = strings.TrimSpace(vr.SessionTitle)
		}
		if sTitle == "" {
			sTitle = sid
		}
		roll.NotableRuns[i] = NotableRunRow{
			ID:              vr.ID,
			ShareID:         vr.ShareID,
			Href:            href,
			Title:           title,
			SessionID:       sid,
			SessionTitle:    sTitle,
			SessionHref:     "/app/sessions/" + url.PathEscape(sid),
			IsBackground:    vr.IsBackground,
			BackgroundBadge: dashboardBackgroundBadge(vr.UsageRunRecord),
			OwnerEmail:      vr.OwnerEmail,
			CreatedAt:       vr.CreatedAt,
			Finalized:       vr.Finalized,
			RunStatus:       vr.RunStatus,
			RunStatusLabel:  vr.RunStatusLabel,
			DurationMS:      vr.DurationMS,
			DurationLabel:   contract.FormatStepDuration(vr.DurationMS, !vr.Finalized),
			TotalTokens:     vr.TotalTokens,
			TokenSummary:    contract.FormatTokenSummary(vr.TotalTokens),
			TokenDetail:     contract.FormatTokenBreakdown(vr.InputTokens, vr.CacheReadTokens, vr.OutputTokens, vr.TotalTokens),
			StepsCount:      vr.StepsCount,
			Model:           vr.PrimaryModel,
			Harness:         vr.PrimaryHarness,
			Visibility:      vr.Visibility,
		}
	}

	return roll
}

func buildTrendBuckets(runs []enrichedUsageRun, rng dashboardRangeSpec, now time.Time) (buckets []UsageTrendBucket, activeCnt int, peakLabel, peakTok, avgDailyTok, avgDailySessions, avgDailyRuns string) {
	now = now.UTC()
	count := rng.Buckets
	dur := rng.BucketDur
	var start time.Time

	if rng.Key == "24h" {
		hourTop := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, time.UTC).Add(time.Hour)
		start = hourTop.Add(-24 * time.Hour)
		count = 24
		dur = time.Hour
	} else if rng.Key == "all" {
		dayEnd := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
		earliest := dayEnd.Add(-14 * 24 * time.Hour)
		for _, r := range runs {
			if r.HasCreatedTime && r.CreatedTime.Before(earliest) {
				earliest = time.Date(r.CreatedTime.Year(), r.CreatedTime.Month(), r.CreatedTime.Day(), 0, 0, 0, 0, time.UTC)
			}
		}
		spanDays := int(math.Ceil(dayEnd.Sub(earliest).Hours() / 24.0))
		if spanDays <= 14 {
			count = 14
			dur = 24 * time.Hour
			start = dayEnd.Add(-14 * 24 * time.Hour)
		} else if spanDays <= 30 {
			count = spanDays
			dur = 24 * time.Hour
			start = dayEnd.Add(-time.Duration(count) * 24 * time.Hour)
		} else {
			count = 20
			daysPerBucket := (spanDays + count - 1) / count
			dur = time.Duration(daysPerBucket) * 24 * time.Hour
			start = dayEnd.Add(-time.Duration(count*daysPerBucket) * 24 * time.Hour)
		}
	} else {
		start = rng.Since
	}

	buckets = make([]UsageTrendBucket, count)
	bucketSessSets := make([]map[string]struct{}, count)
	for i := 0; i < count; i++ {
		bStart := start.Add(time.Duration(i) * dur)
		bEnd := bStart.Add(dur)
		var lbl, full string
		if rng.Hourly {
			lbl = bStart.Format("15:04")
			full = bStart.Format("2 Jan, 15:00 UTC")
		} else if dur > 24*time.Hour {
			lbl = bStart.Format("2 Jan")
			full = bStart.Format("2 Jan") + " – " + bEnd.Add(-24*time.Hour).Format("2 Jan 2006")
		} else {
			lbl = bStart.Format("2 Jan")
			full = bStart.Format("Mon, 2 Jan 2006")
		}
		buckets[i] = UsageTrendBucket{
			Label:     lbl,
			FullLabel: full,
			StartISO:  bStart.Format(time.RFC3339),
		}
	}

	allWindowSessions := make(map[string]struct{})
	for _, r := range runs {
		if !r.HasCreatedTime {
			continue
		}
		if r.CreatedTime.Before(start) {
			continue
		}
		idx := int(r.CreatedTime.Sub(start) / dur)
		if idx < 0 {
			continue
		}
		if idx >= count {
			idx = count - 1
		}
		sid := r.CanonicalSessionID
		if sid == "" {
			sid = "run:" + r.ID
		}
		allWindowSessions[sid] = struct{}{}
		if bucketSessSets[idx] == nil {
			bucketSessSets[idx] = make(map[string]struct{})
		}
		bucketSessSets[idx][sid] = struct{}{}
		buckets[idx].Sessions = len(bucketSessSets[idx])
		buckets[idx].Runs++
		buckets[idx].Steps += r.StepsCount
		buckets[idx].InputTokens += r.InputTokens
		buckets[idx].CacheReadTokens += r.CacheReadTokens
		buckets[idx].OutputTokens += r.OutputTokens
		buckets[idx].TotalTokens += r.TotalTokens
		buckets[idx].DurationMS += r.DurationMS
	}

	var maxTok, totalTok int64
	var maxSessions int
	var maxRuns, totalRuns int
	var maxDur int64
	peakIdx := -1
	for i := range buckets {
		b := &buckets[i]
		if b.Runs > 0 || b.TotalTokens > 0 {
			activeCnt++
		}
		totalTok += b.TotalTokens
		totalRuns += b.Runs
		if b.TotalTokens > maxTok {
			maxTok = b.TotalTokens
			peakIdx = i
		}
		if b.Sessions > maxSessions {
			maxSessions = b.Sessions
		}
		if b.Runs > maxRuns {
			maxRuns = b.Runs
			if peakIdx < 0 {
				peakIdx = i
			}
		}
		if b.DurationMS > maxDur {
			maxDur = b.DurationMS
		}
	}

	for i := range buckets {
		b := &buckets[i]
		b.TokensLabel = contract.FormatTokenCount(b.TotalTokens)
		b.DurationLabel = formatAggregateDuration(b.DurationMS)
		if maxTok > 0 && b.TotalTokens > 0 {
			b.TokenHeightPct = maxInt(6, int(math.Round(float64(b.TotalTokens)*100.0/float64(maxTok))))
		}
		if maxSessions > 0 && b.Sessions > 0 {
			b.SessionHeightPct = maxInt(6, int(math.Round(float64(b.Sessions)*100.0/float64(maxSessions))))
		}
		if maxRuns > 0 && b.Runs > 0 {
			b.RunHeightPct = maxInt(6, int(math.Round(float64(b.Runs)*100.0/float64(maxRuns))))
		}
		if maxDur > 0 && b.DurationMS > 0 {
			b.DurHeightPct = maxInt(6, int(math.Round(float64(b.DurationMS)*100.0/float64(maxDur))))
		}
		unIn := b.InputTokens
		if b.TotalTokens > 0 && b.InputTokens >= b.CacheReadTokens && b.TotalTokens == b.InputTokens+b.OutputTokens {
			unIn = b.InputTokens - b.CacheReadTokens
		}
		cSum := unIn + b.CacheReadTokens + b.OutputTokens
		if cSum > 0 {
			b.InputSegPct = int(math.Round(float64(unIn) * 100.0 / float64(cSum)))
			b.CacheSegPct = int(math.Round(float64(b.CacheReadTokens) * 100.0 / float64(cSum)))
			b.OutputSegPct = 100 - b.InputSegPct - b.CacheSegPct
			if b.OutputSegPct < 0 {
				b.OutputSegPct = 0
			}
		} else if b.TotalTokens > 0 {
			b.InputSegPct = 100
		}
		b.Tooltip = fmt.Sprintf("%s: %d %s · %d %s · %d %s · %s tokens · %s runtime",
			b.FullLabel,
			b.Sessions, pluralWord(b.Sessions, "session", "sessions"),
			b.Runs, pluralWord(b.Runs, "run", "runs"),
			b.Steps, pluralWord(b.Steps, "step", "steps"),
			contract.FormatTokenInt(b.TotalTokens), b.DurationLabel)
	}

	if peakIdx >= 0 {
		peakLabel = buckets[peakIdx].FullLabel
		peakTok = fmt.Sprintf("%s tokens · %d %s · %d %s",
			contract.FormatTokenCount(buckets[peakIdx].TotalTokens),
			buckets[peakIdx].Sessions, pluralWord(buckets[peakIdx].Sessions, "session", "sessions"),
			buckets[peakIdx].Runs, pluralWord(buckets[peakIdx].Runs, "run", "runs"))
	}
	totalDays := math.Max(1, (float64(count)*dur.Hours())/24.0)
	avgDailyTok = contract.FormatTokenCount(int64(math.Round(float64(totalTok) / totalDays)))
	avgDailySessions = formatCompactRatio(float64(len(allWindowSessions)) / totalDays)
	avgDailyRuns = formatCompactRatio(float64(totalRuns) / totalDays)
	return buckets, activeCnt, peakLabel, peakTok, avgDailyTok, avgDailySessions, avgDailyRuns
}

func percentileInt64(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo < 0 {
		lo = 0
	}
	if hi >= len(sorted) {
		hi = len(sorted) - 1
	}
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return int64(math.Round(float64(sorted[lo])*(1-frac) + float64(sorted[hi])*frac))
}

func formatAggregateDuration(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	return contract.FormatStepDuration(ms, false)
}

func formatBytesCompact(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case b >= gb:
		return strings.TrimSuffix(strconv.FormatFloat(float64(b)/float64(gb), 'f', 1, 64), ".0") + " GB"
	case b >= mb:
		return strings.TrimSuffix(strconv.FormatFloat(float64(b)/float64(mb), 'f', 1, 64), ".0") + " MB"
	case b >= kb:
		return strings.TrimSuffix(strconv.FormatFloat(float64(b)/float64(kb), 'f', 1, 64), ".0") + " KB"
	default:
		return strconv.FormatInt(b, 10) + " B"
	}
}

func sharePercent64(part, whole int64) int {
	if part <= 0 || whole <= 0 {
		return 0
	}
	pct := int(math.Round(float64(part) * 100.0 / float64(whole)))
	if pct > 100 {
		pct = 100
	}
	return pct
}

func sharePercentInt(part, whole int) int {
	if part <= 0 || whole <= 0 {
		return 0
	}
	pct := int(math.Round(float64(part) * 100.0 / float64(whole)))
	if pct > 100 {
		pct = 100
	}
	return pct
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

func sanitizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}

func writeDashboardCSV(w http.ResponseWriter, doc DashboardDocument) {
	filename := "23step-usage-" + doc.Scope + "-" + doc.Range + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))

	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"level", "name", "parent_team",
		"sessions", "multi_run_sessions", "subagent_sessions", "avg_runs_per_session",
		"runs", "foreground_runs", "background_runs", "completed_runs", "running_runs", "failed_runs",
		"steps",
		"total_tokens", "input_tokens", "cache_read_tokens", "output_tokens", "cache_hit_pct",
		"total_duration_ms", "avg_duration_ms", "p95_duration_ms", "avg_session_duration_ms",
		"screenshots", "commands", "tool_calls", "thoughts", "primary_model",
	})
	writeRoll := func(level, name, parent string, u UsageRollup) {
		_ = cw.Write([]string{
			level,
			sanitizeCSVCell(name),
			sanitizeCSVCell(parent),
			strconv.Itoa(u.TotalSessions),
			strconv.Itoa(u.MultiRunSessions),
			strconv.Itoa(u.SubagentSessions),
			u.AvgRunsPerSessionLabel,
			strconv.Itoa(u.TotalRuns),
			strconv.Itoa(u.ForegroundRuns),
			strconv.Itoa(u.BackgroundRuns),
			strconv.Itoa(u.CompletedRuns),
			strconv.Itoa(u.RunningRuns),
			strconv.Itoa(u.FailedRuns + u.QuotaRuns),
			strconv.Itoa(u.StepsCount),
			strconv.FormatInt(u.TotalTokens, 10),
			strconv.FormatInt(u.InputTokens, 10),
			strconv.FormatInt(u.CacheReadTokens, 10),
			strconv.FormatInt(u.OutputTokens, 10),
			strconv.Itoa(u.CacheHitPct),
			strconv.FormatInt(u.TotalDurationMS, 10),
			strconv.FormatInt(u.AvgDurationMS, 10),
			strconv.FormatInt(u.P95DurationMS, 10),
			strconv.FormatInt(u.AvgSessionDurationMS, 10),
			strconv.Itoa(u.ScreenshotsCount),
			strconv.Itoa(u.CommandsCount),
			strconv.Itoa(u.ToolCallsCount),
			strconv.Itoa(u.ThoughtsCount),
			sanitizeCSVCell(u.PrimaryModel),
		})
	}

	writeRoll("org", doc.OrgComparison.Title, "", doc.OrgComparison.Usage)
	for _, t := range doc.Teams {
		writeRoll("team", t.Name, "", t.Usage)
		for _, sq := range t.Squads {
			writeRoll("squad", sq.Name, t.Name, sq.Usage)
		}
	}
	if doc.UnassignedTeam != nil {
		writeRoll("team_unassigned", doc.UnassignedTeam.Name, "", doc.UnassignedTeam.Usage)
	}
	for _, m := range doc.Members {
		writeRoll("individual", m.Email, strings.Join(m.Teams, "; "), m.Usage)
	}
	cw.Flush()
}

func dashboardStatusClass(status string) string {
	if status == "killed" {
		return "is-killed"
	}
	return stepStatusClass(status)
}

func dashboardStatusIcon(status string) template.HTML {
	if status == "killed" {
		return stepStatusIcon(contract.StepStatusError)
	}
	return stepStatusIcon(status)
}

var dashboardPageTmpl = template.Must(template.New("dashboard").Funcs(template.FuncMap{
	"dashHref":        dashboardHref,
	"eqFold":          strings.EqualFold,
	"formatInt":       func(n int) string { return contract.FormatTokenInt(int64(n)) },
	"formatInt64":     contract.FormatTokenInt,
	"plural":          pluralWord,
	"stepStatusClass": dashboardStatusClass,
	"stepStatusIcon":  dashboardStatusIcon,
	"when": func(s string) string {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			parsed, err := time.Parse(layout, s)
			if err == nil {
				return parsed.UTC().Format("2 Jan 2006, 15:04")
			}
		}
		return s
	},
	"showTick": func(idx, total int) bool {
		if total <= 10 {
			return true
		}
		if idx == 0 || idx == total-1 {
			return true
		}
		step := total / 6
		if step < 2 {
			step = 2
		}
		return idx%step == 0
	},
}).Parse(insertSmartlook(strings.Replace(dashboardHTML, "__APP_HEAD__", appHeadLinks, 1))))

const dashboardHTML = `<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Dashboard · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack dash-main">

<section class="card dash-toolbar">
  <div class="dash-toolbar-top">
    <div class="dash-heading">
      <div class="dash-title-row">
        <h1>Usage Dashboard</h1>
        <span class="badge dash-plan-badge">{{.PlanQuota.PlanName}}</span>
      </div>
      <p class="dash-subtitle muted">{{.ScopeTitle}} · {{.ScopeSubtitle}}</p>
    </div>
    <div class="dash-controls">
      <nav class="seg" aria-label="Usage scope">
        <a class="seg-btn{{if eq .Scope "all"}} is-on{{end}}" href="{{dashHref "all" .Range .SelectedTeamID .SelectedMember}}">Overview</a>
        <a class="seg-btn{{if eq .Scope "org"}} is-on{{end}}" href="{{dashHref "org" .Range .SelectedTeamID .SelectedMember}}">Org</a>
        <a class="seg-btn{{if eq .Scope "team"}} is-on{{end}}" href="{{dashHref "team" .Range .SelectedTeamID .SelectedMember}}">Team</a>
        <a class="seg-btn{{if eq .Scope "individual"}} is-on{{end}}" href="{{dashHref "individual" .Range .SelectedTeamID .SelectedMember}}">Individual</a>
      </nav>
      <nav class="seg" aria-label="Time range">
        <a class="seg-btn{{if eq .Range "24h"}} is-on{{end}}" href="{{dashHref .Scope "24h" .SelectedTeamID .SelectedMember}}">24h</a>
        <a class="seg-btn{{if eq .Range "7d"}} is-on{{end}}" href="{{dashHref .Scope "7d" .SelectedTeamID .SelectedMember}}">7d</a>
        <a class="seg-btn{{if eq .Range "30d"}} is-on{{end}}" href="{{dashHref .Scope "30d" .SelectedTeamID .SelectedMember}}">30d</a>
        <a class="seg-btn{{if eq .Range "90d"}} is-on{{end}}" href="{{dashHref .Scope "90d" .SelectedTeamID .SelectedMember}}">90d</a>
        <a class="seg-btn{{if eq .Range "all"}} is-on{{end}}" href="{{dashHref .Scope "all" .SelectedTeamID .SelectedMember}}">All</a>
      </nav>
      <a class="ghost btn btn-sm" href="{{.ExportCSVHref}}">Export CSV</a>
    </div>
  </div>
  <form class="dash-filter-bar" method="GET" action="/app/dashboard">
    <input type="hidden" name="scope" value="{{.Scope}}">
    {{if ne .Range "30d"}}<input type="hidden" name="range" value="{{.Range}}">{{end}}
    {{if .AllTeamOptions}}
    <label class="dash-picker">
      <span class="ctrl-label">Team</span>
      <select name="team" data-autosubmit="team" aria-label="Select team">
        {{range .AllTeamOptions}}<option value="{{.ID}}"{{if .Selected}} selected{{end}}>{{.Name}}</option>{{end}}
      </select>
    </label>
    {{end}}
    {{if .AllMemberOptions}}
    <label class="dash-picker">
      <span class="ctrl-label">Individual</span>
      <select name="member" data-autosubmit="individual" aria-label="Select individual member">
        {{range .AllMemberOptions}}<option value="{{.Email}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
      </select>
    </label>
    {{end}}
    <noscript><button type="submit" class="btn-sm">Apply</button></noscript>
  </form>
</section>

<section class="usage-tier-grid" aria-label="Organization, team, and individual comparison">
  {{range $card := .Comparisons}}
  <article class="card tier-card tier-{{$card.Kind}}{{if $card.Active}} is-focused{{end}}" data-tier="{{$card.Kind}}">
    <div class="tier-head">
      <span class="tier-badge tier-badge-{{$card.Kind}}">{{$card.Badge}}</span>
      {{if $card.HasOrgShare}}<span class="tier-share muted">{{$card.OrgTokenShare}}% tokens · {{$card.OrgSessionShare}}% sessions · {{$card.OrgRunShare}}% runs</span>{{end}}
    </div>
    <h2 class="tier-title">{{$card.Title}}</h2>
    <p class="tier-sub muted">{{$card.Subtitle}}</p>
    <div class="tier-metrics">
      <div class="tier-stat">
        <span class="tier-stat-label">Tokens</span>
        <strong class="tier-stat-val" title="{{$card.Usage.TokensExact}} tokens">{{$card.Usage.TokensCompact}}</strong>
        <span class="tier-stat-meta muted">{{$card.Usage.AvgTokensCompact}}/run · {{$card.Usage.CacheHitPct}}% cache</span>
      </div>
      <div class="tier-stat">
        <span class="tier-stat-label">Sessions</span>
        <strong class="tier-stat-val">{{formatInt $card.Usage.TotalSessions}}</strong>
        <span class="tier-stat-meta muted">{{formatInt $card.Usage.MultiRunSessions}} multi-run · {{$card.Usage.AvgRunsPerSessionLabel}} runs/sess</span>
      </div>
      <div class="tier-stat">
        <span class="tier-stat-label">Runs &amp; steps</span>
        <strong class="tier-stat-val">{{formatInt $card.Usage.TotalRuns}}</strong>
        <span class="tier-stat-meta muted">{{$card.Usage.CompletedRuns}} done{{if gt $card.Usage.RunningRuns 0}} · {{$card.Usage.RunningRuns}} live{{end}} · {{formatInt $card.Usage.StepsCount}} {{plural $card.Usage.StepsCount "step" "steps"}}</span>
      </div>
      <div class="tier-stat">
        <span class="tier-stat-label">Run duration</span>
        <strong class="tier-stat-val">{{$card.Usage.TotalDurationLabel}}</strong>
        <span class="tier-stat-meta muted">avg {{$card.Usage.AvgDurationLabel}} · sess {{$card.Usage.AvgSessionDurationLabel}}</span>
      </div>
    </div>
    {{if $card.HasOrgShare}}
    <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill tier-fill-{{$card.Kind}}" style="width: {{$card.OrgTokenShare}}%"></span></div>
    {{else}}
    <div class="token-split-bar tier-split-bar" aria-hidden="true">
      {{if gt $card.Usage.InputBarPct 0}}<span class="tok-seg tok-in" style="width: {{$card.Usage.InputBarPct}}%"></span>{{end}}
      {{if gt $card.Usage.CacheBarPct 0}}<span class="tok-seg tok-cache" style="width: {{$card.Usage.CacheBarPct}}%"></span>{{end}}
      {{if gt $card.Usage.OutputBarPct 0}}<span class="tok-seg tok-out" style="width: {{$card.Usage.OutputBarPct}}%"></span>{{end}}
    </div>
    {{end}}
    <div class="tier-foot">
      <a class="ghost btn btn-xs{{if $card.Active}} is-active-pill{{end}}" href="{{$card.FocusHref}}">{{if and $card.Active (ne $.Scope "all")}}Focused{{else}}Focus {{$card.Kind}}{{end}}</a>
      {{if $card.EmptyHint}}
      <a class="tier-link" href="{{$card.RunsHref}}">{{$card.EmptyHint}} →</a>
      {{else}}
      <div class="tier-links">
        {{if $card.SessionsHref}}<a class="tier-link" href="{{$card.SessionsHref}}">Sessions →</a>{{end}}
        {{if $card.RunsHref}}<a class="tier-link" href="{{$card.RunsHref}}">Runs →</a>{{end}}
      </div>
      {{end}}
    </div>
  </article>
  {{end}}
</section>

<section class="usage-kpi-grid usage-kpi-grid-4" aria-label="Focused volume metrics">
  <article class="card kpi-card" data-kpi="tokens">
    <div class="kpi-top"><span class="kicker">Token Usage</span><span class="badge">{{.Focus.CacheHitPct}}% cache hit</span></div>
    <div class="kpi-hero">{{.Focus.TokensCompact}}</div>
    <p class="kpi-sub muted">{{.Focus.TokensExact}} total · {{.Focus.AvgSessionTokensCompact}}/session · {{.Focus.AvgTokensCompact}}/run</p>
    <div class="token-split-bar" role="img" aria-label="Token breakdown: {{.Focus.InputCompact}} input, {{.Focus.CacheCompact}} cache read, {{.Focus.OutputCompact}} output">
      {{if gt .Focus.InputBarPct 0}}<span class="tok-seg tok-in" style="width: {{.Focus.InputBarPct}}%"></span>{{end}}
      {{if gt .Focus.CacheBarPct 0}}<span class="tok-seg tok-cache" style="width: {{.Focus.CacheBarPct}}%"></span>{{end}}
      {{if gt .Focus.OutputBarPct 0}}<span class="tok-seg tok-out" style="width: {{.Focus.OutputBarPct}}%"></span>{{end}}
    </div>
    <div class="tok-legend">
      <span><i class="tok-dot tok-in"></i>{{.Focus.InputCompact}} in</span>
      <span><i class="tok-dot tok-cache"></i>{{.Focus.CacheCompact}} cached</span>
      <span><i class="tok-dot tok-out"></i>{{.Focus.OutputCompact}} out</span>
    </div>
  </article>

  <article class="card kpi-card" data-kpi="sessions">
    <div class="kpi-top"><span class="kicker">Sessions</span><span class="badge">{{.Focus.AvgRunsPerSessionLabel}} runs / session</span></div>
    <div class="kpi-hero">{{formatInt .Focus.TotalSessions}}</div>
    <p class="kpi-sub muted">{{formatInt .Focus.MultiRunSessions}} multi-run · {{formatInt .Focus.SubagentSessions}} with subagents · {{.Focus.ActiveMembers}} active {{plural .Focus.ActiveMembers "member" "members"}}</p>
    <dl class="kpi-stat-pairs">
      <div><dt>Avg tokens</dt><dd>{{.Focus.AvgSessionTokensCompact}}</dd></div>
      <div><dt>Avg duration</dt><dd>{{.Focus.AvgSessionDurationLabel}}</dd></div>
      <div><dt>Max runs</dt><dd>{{formatInt .Focus.MaxRunsInSession}}</dd></div>
      <div><dt>Live / waiting</dt><dd>{{formatInt .Focus.RunningSessions}}{{if gt .Focus.WaitingSessions 0}} / {{formatInt .Focus.WaitingSessions}}{{end}}</dd></div>
    </dl>
  </article>

  <article class="card kpi-card" data-kpi="runs">
    <div class="kpi-top"><span class="kicker">Runs Recorded</span><span class="badge">{{.Focus.CompletionRatePct}}% completed</span></div>
    <div class="kpi-hero">{{formatInt .Focus.TotalRuns}}</div>
    <p class="kpi-sub muted">{{formatInt .Focus.ForegroundRuns}} prompt {{plural .Focus.ForegroundRuns "run" "runs"}}{{if gt .Focus.BackgroundRuns 0}} · {{formatInt .Focus.BackgroundRuns}} subagent / bg{{end}}</p>
    <div class="kpi-pills">
      <span class="chip chip-duration is-completed">{{.Focus.CompletedRuns}} completed</span>
      {{if gt .Focus.RunningRuns 0}}<span class="chip chip-duration is-running"><i class="run-dot" aria-hidden="true"></i>{{.Focus.RunningRuns}} running</span>{{end}}
      {{if gt .Focus.WaitingRuns 0}}<span class="chip chip-duration is-waiting">{{.Focus.WaitingRuns}} waiting</span>{{end}}
      {{if gt .Focus.QuotaRuns 0}}<span class="chip chip-duration is-quota">{{.Focus.QuotaRuns}} quota</span>{{end}}
      {{if gt .Focus.FailedRuns 0}}<span class="chip chip-duration is-error">{{.Focus.FailedRuns}} failed</span>{{end}}
      {{if gt .Focus.StoppedRuns 0}}<span class="chip chip-duration is-stopped">{{.Focus.StoppedRuns}} stopped</span>{{end}}
    </div>
  </article>

  <article class="card kpi-card" data-kpi="capture">
    <div class="kpi-top"><span class="kicker">Timeline Steps</span><span class="badge">{{.Focus.CommandSuccessPct}}% cmd ok</span></div>
    <div class="kpi-hero">{{formatInt .Focus.StepsCount}}</div>
    <p class="kpi-sub muted">Recorded steps across screenshots, shell &amp; trace ({{.Focus.AvgStepsPerRunLabel}} / run)</p>
    <dl class="kpi-stat-pairs">
      <div><dt>Screenshots</dt><dd>{{formatInt .Focus.ScreenshotsCount}}</dd></div>
      <div><dt>Commands</dt><dd>{{formatInt .Focus.CommandsCount}}</dd></div>
      <div><dt>Failed cmds</dt><dd>{{formatInt .Focus.FailedCommandsCount}}</dd></div>
      <div><dt>Branches</dt><dd>{{formatInt .Focus.SubagentBranches}}</dd></div>
    </dl>
  </article>
</section>

<section class="usage-kpi-grid" aria-label="Focused performance and quota metrics">
  <article class="card kpi-card" data-kpi="duration">
    <div class="kpi-top"><span class="kicker">Run &amp; Session Duration</span><span class="badge">p50 {{.Focus.MedianDurationLabel}}</span></div>
    <div class="kpi-hero">{{.Focus.TotalDurationLabel}}</div>
    <p class="kpi-sub muted">Cumulative active agent runtime across runs &amp; sessions</p>
    <dl class="kpi-stat-pairs">
      <div><dt>Avg run</dt><dd>{{.Focus.AvgDurationLabel}}</dd></div>
      <div><dt>P95 run</dt><dd>{{.Focus.P95DurationLabel}}</dd></div>
      <div><dt>Avg session</dt><dd>{{.Focus.AvgSessionDurationLabel}}</dd></div>
      <div><dt>Longest run</dt><dd>{{.Focus.MaxDurationLabel}}</dd></div>
    </dl>
  </article>

  <article class="card kpi-card" data-kpi="tooling">
    <div class="kpi-top"><span class="kicker">Tooling &amp; Reasoning</span><span class="badge">{{.Focus.ToolSuccessPct}}% tool ok</span></div>
    <div class="kpi-hero">{{formatInt .Focus.ToolCallsCount}}</div>
    <p class="kpi-sub muted">Agent tool invocations &amp; reasoning traces</p>
    <dl class="kpi-stat-pairs">
      <div><dt>Thoughts</dt><dd>{{formatInt .Focus.ThoughtsCount}}</dd></div>
      <div><dt>Prompts</dt><dd>{{formatInt .Focus.PromptsCount}}</dd></div>
      <div><dt>Tool errors</dt><dd>{{formatInt .Focus.ToolErrorsCount}}</dd></div>
      <div><dt>Tokens/min</dt><dd>{{.Focus.TokensPerMinCompact}}</dd></div>
    </dl>
  </article>

  <article class="card kpi-card" data-kpi="quota">
    <div class="kpi-top"><span class="kicker">Org Quota &amp; MCP</span><span class="badge">{{.PlanQuota.RetentionLabel}} retention</span></div>
    <div class="kpi-hero">{{formatInt .PlanQuota.MonthlyRuns}} <span class="kpi-hero-denom">/ {{if eq .PlanQuota.MonthlyLimit 0}}unlimited{{else}}{{formatInt .PlanQuota.MonthlyLimit}}{{end}}</span></div>
    <p class="kpi-sub muted">Monthly runs used on {{.PlanQuota.PlanName}} plan ({{.PlanQuota.MonthlyPct}}%)</p>
    <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill{{if ge .PlanQuota.MonthlyPct 90}} is-warn{{end}}" style="width: {{.PlanQuota.MonthlyPct}}%"></span></div>
    <dl class="kpi-stat-pairs">
      <div><dt>Seats</dt><dd>{{.PlanQuota.EnabledSeats}} / {{if eq .PlanQuota.SeatLimit 0}}custom{{else}}{{.PlanQuota.SeatLimit}}{{end}}</dd></div>
      <div><dt>Default vis</dt><dd>{{.PlanQuota.DefaultVisibility}}</dd></div>
      <div><dt>MCP reads</dt><dd>{{formatInt .PlanQuota.MCPReadOps}}</dd></div>
      <div><dt>Media out</dt><dd>{{.PlanQuota.MCPMediaLabel}}</dd></div>
    </dl>
  </article>
</section>

<section class="usage-charts-grid">
  <article class="card chart-card" data-trend-chart data-active-mode="tokens">
    <div class="section-head">
      <div>
        <h2>Activity &amp; Token Trend</h2>
        <p class="muted">{{.RangeLabel}} · {{.Focus.AvgDailyTokens}} tokens/day · {{.Focus.AvgDailySessions}} sessions/day · {{.Focus.AvgDailyRuns}} runs/day</p>
      </div>
      <div class="seg" role="group" aria-label="Chart metric">
        <button type="button" class="seg-btn is-on" data-chart-mode="tokens" aria-pressed="true">Tokens</button>
        <button type="button" class="seg-btn" data-chart-mode="sessions" aria-pressed="false">Sessions</button>
        <button type="button" class="seg-btn" data-chart-mode="runs" aria-pressed="false">Runs</button>
        <button type="button" class="seg-btn" data-chart-mode="duration" aria-pressed="false">Duration</button>
      </div>
    </div>
    <div class="trend-bars" role="list" aria-label="Usage over time">
      {{$n := len .Focus.Trend}}
      {{range $i, $b := .Focus.Trend}}
      <div class="trend-col" role="listitem" title="{{$b.Tooltip}}">
        <div class="trend-track">
          <div class="trend-bar trend-bar-tokens" style="height: {{$b.TokenHeightPct}}%">
            {{if gt $b.OutputSegPct 0}}<span class="tseg tok-out" style="height: {{$b.OutputSegPct}}%"></span>{{end}}
            {{if gt $b.CacheSegPct 0}}<span class="tseg tok-cache" style="height: {{$b.CacheSegPct}}%"></span>{{end}}
            {{if gt $b.InputSegPct 0}}<span class="tseg tok-in" style="height: {{$b.InputSegPct}}%"></span>{{end}}
          </div>
          <div class="trend-bar trend-bar-sessions" style="height: {{$b.SessionHeightPct}}%"></div>
          <div class="trend-bar trend-bar-runs" style="height: {{$b.RunHeightPct}}%"></div>
          <div class="trend-bar trend-bar-duration" style="height: {{$b.DurHeightPct}}%"></div>
        </div>
        <span class="trend-tick">{{if showTick $i $n}}{{$b.Label}}{{end}}</span>
      </div>
      {{end}}
    </div>
    <div class="chart-foot muted">
      <span>Active intervals: <strong class="ink">{{.Focus.ActiveBuckets}} / {{len .Focus.Trend}}</strong></span>
      {{if .Focus.PeakBucketLabel}}<span>Peak: <strong class="ink">{{.Focus.PeakBucketLabel}}</strong> ({{.Focus.PeakBucketTokens}})</span>{{end}}
    </div>
  </article>

  <article class="card chart-card">
    <div class="section-head">
      <div>
        <h2>Session Depth, Duration &amp; Outcomes</h2>
        <p class="muted">Conversation turn depth, run duration bands &amp; terminal status</p>
      </div>
    </div>
    <div class="dist-stack">
      <h3 class="subhead">Session Depth (Runs / Session)</h3>
      <ul class="bar-rows">
        {{range .Focus.SessionDepthBuckets}}
        <li class="bar-row">
          <span class="bar-label mono">{{.Label}}</span>
          <div class="bar-track"><span class="bar-fill bar-tone-session" style="width: {{.SharePct}}%"></span></div>
          <span class="bar-val mono">{{formatInt .Count}} <span class="muted">({{.SharePct}}%)</span></span>
        </li>
        {{end}}
      </ul>
      <h3 class="subhead">Run Duration Distribution</h3>
      <ul class="bar-rows">
        {{range .Focus.DurationBuckets}}
        <li class="bar-row">
          <span class="bar-label mono">{{.Label}}</span>
          <div class="bar-track"><span class="bar-fill" style="width: {{.SharePct}}%"></span></div>
          <span class="bar-val mono">{{formatInt .Count}} <span class="muted">({{.SharePct}}%)</span></span>
        </li>
        {{end}}
      </ul>
      <h3 class="subhead">Run Outcomes</h3>
      <ul class="bar-rows">
        {{range .Focus.Outcomes}}
        <li class="bar-row">
          <span class="bar-label">{{.Label}}</span>
          <div class="bar-track"><span class="bar-fill bar-tone-{{.Tone}}" style="width: {{.SharePct}}%"></span></div>
          <span class="bar-val mono">{{formatInt .Count}} <span class="muted">({{.SharePct}}%)</span></span>
        </li>
        {{end}}
      </ul>
    </div>
  </article>
</section>

<section class="card" id="teams-usage">
  <div class="section-head">
    <div>
      <h2>Team &amp; Squad Usage</h2>
      <p class="muted">Aggregated sessions, runs, steps, and tokens across designated organization teams and their squads ({{.RangeLabel}})</p>
    </div>
    <a class="ghost btn btn-xs" href="/app/organization">Manage teams</a>
  </div>
  {{if not .Teams}}
  <div class="dash-empty-inline">
    <p class="muted">No teams have been designated in this organization yet. Designate teams and squads in <a href="/app/organization">Organization</a> to track per-team and per-squad usage alongside org and individual metrics.</p>
  </div>
  {{else}}
  <div class="usage-table-wrap">
    <table class="usage-table">
      <thead>
        <tr>
          <th>Team / Squad</th>
          <th>Members</th>
          <th>Sessions</th>
          <th>Runs</th>
          <th>Token Usage</th>
          <th>Run Duration</th>
          <th>Steps &amp; Tools</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        {{range $t := .Teams}}
        <tr class="{{if $t.IsSelected}}is-selected-row{{end}}" data-team-row="{{$t.Name}}">
          <td>
            <div class="entity-cell">
              <a class="entity-name" href="{{$t.InspectHref}}">{{$t.Name}}</a>
              {{if $t.IsMine}}<span class="badge badge-accent">Your team</span>{{end}}
            </div>
          </td>
          <td class="mono">{{$t.Usage.ActiveMembers}} / {{$t.MemberCount}}</td>
          <td>
            <div class="metric-cell">
              <strong class="mono">{{formatInt $t.Usage.TotalSessions}}</strong>
              <span class="muted mono">{{formatInt $t.Usage.MultiRunSessions}} multi-run · {{$t.Usage.AvgRunsPerSessionLabel}} runs/sess</span>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <strong class="mono">{{formatInt $t.Usage.TotalRuns}}</strong>
              <span class="muted mono">{{$t.RunShare}}% org · {{$t.Usage.CompletionRatePct}}% ok</span>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <div class="metric-bar-inline">
                <strong class="mono" title="{{$t.Usage.TokensExact}} tokens">{{$t.Usage.TokensCompact}}</strong>
                <span class="muted mono">{{$t.TokenShare}}% org</span>
              </div>
              <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill tier-fill-team" style="width: {{$t.TokenShare}}%"></span></div>
              <span class="muted mono">{{$t.Usage.InputCompact}} in · {{$t.Usage.CacheCompact}} cache ({{$t.Usage.CacheHitPct}}%) · {{$t.Usage.OutputCompact}} out</span>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <strong class="mono">{{$t.Usage.TotalDurationLabel}}</strong>
              <span class="muted mono">avg {{$t.Usage.AvgDurationLabel}} · p95 {{$t.Usage.P95DurationLabel}}</span>
            </div>
          </td>
          <td class="mono muted">{{formatInt $t.Usage.StepsCount}} steps · {{formatInt $t.Usage.ScreenshotsCount}} shots · {{formatInt $t.Usage.CommandsCount}} cmds · {{formatInt $t.Usage.ToolCallsCount}} tools</td>
          <td class="num"><a class="ghost btn btn-xs" href="{{$t.InspectHref}}">Inspect</a></td>
        </tr>
        {{range $sq := $t.Squads}}
        <tr class="squad-subrow" data-squad-row="{{$sq.Name}}">
          <td>
            <div class="entity-cell is-indented">
              <span class="squad-branch" aria-hidden="true">↳</span>
              <span class="entity-subname">{{$sq.Name}}</span>
              <span class="badge">Squad</span>
              {{if $sq.IsMine}}<span class="badge badge-squad">Yours</span>{{end}}
            </div>
          </td>
          <td class="mono">{{$sq.Usage.ActiveMembers}} / {{$sq.MemberCount}}</td>
          <td class="mono">{{formatInt $sq.Usage.TotalSessions}} <span class="muted">({{$sq.SessionShare}}%)</span></td>
          <td class="mono">{{formatInt $sq.Usage.TotalRuns}} <span class="muted">({{$sq.RunShare}}%)</span></td>
          <td class="mono" title="{{$sq.Usage.TokensExact}} tokens">{{$sq.Usage.TokensCompact}} <span class="muted">({{$sq.Usage.CacheHitPct}}% cached)</span></td>
          <td class="mono">{{$sq.Usage.TotalDurationLabel}} <span class="muted">(avg {{$sq.Usage.AvgDurationLabel}})</span></td>
          <td class="mono muted">{{formatInt $sq.Usage.StepsCount}} steps · {{formatInt $sq.Usage.ScreenshotsCount}} shots · {{formatInt $sq.Usage.CommandsCount}} cmds · {{formatInt $sq.Usage.ToolCallsCount}} tools</td>
          <td></td>
        </tr>
        {{end}}
        {{end}}
        {{if .UnassignedTeam}}
        <tr class="unassigned-row">
          <td><span class="muted">{{.UnassignedTeam.Name}}</span></td>
          <td class="mono">{{.UnassignedTeam.Usage.ActiveMembers}} / {{.UnassignedTeam.MemberCount}}</td>
          <td class="mono">{{formatInt .UnassignedTeam.Usage.TotalSessions}} <span class="muted">({{.UnassignedTeam.SessionShare}}%)</span></td>
          <td class="mono">{{formatInt .UnassignedTeam.Usage.TotalRuns}} <span class="muted">({{.UnassignedTeam.RunShare}}%)</span></td>
          <td class="mono">{{.UnassignedTeam.Usage.TokensCompact}} <span class="muted">({{.UnassignedTeam.TokenShare}}%)</span></td>
          <td class="mono">{{.UnassignedTeam.Usage.TotalDurationLabel}} <span class="muted">(avg {{.UnassignedTeam.Usage.AvgDurationLabel}})</span></td>
          <td class="mono muted">{{formatInt .UnassignedTeam.Usage.StepsCount}} steps · {{formatInt .UnassignedTeam.Usage.ScreenshotsCount}} shots · {{formatInt .UnassignedTeam.Usage.CommandsCount}} cmds · {{formatInt .UnassignedTeam.Usage.ToolCallsCount}} tools</td>
          <td></td>
        </tr>
        {{end}}
      </tbody>
    </table>
  </div>
  {{end}}
</section>

<section class="card" id="individuals-usage">
  <div class="section-head">
    <div>
      <h2>Individual Usage</h2>
      <p class="muted">Per-member sessions, runs, token consumption, run duration, and steps{{if and (eq .Scope "team") .SelectedTeamID}} in selected team{{end}} ({{.RangeLabel}})</p>
    </div>
    {{if and (eq .Scope "team") .SelectedTeamID}}<a class="ghost btn btn-xs" href="{{dashHref "org" .Range "" ""}}">Show all org members</a>{{end}}
  </div>
  <div class="usage-table-wrap">
    <table class="usage-table">
      <thead>
        <tr>
          <th>Individual</th>
          <th>Sessions</th>
          <th>Runs</th>
          <th>Token Usage</th>
          <th>Run Duration</th>
          <th>Steps &amp; Model</th>
          <th>Last Active</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        {{range $m := .Members}}
        <tr class="{{if $m.IsSelected}}is-selected-row{{else if $m.IsMe}}is-me-row{{end}}" data-member-row="{{$m.Email}}">
          <td>
            <div class="member-cell">
              <span class="member-avatar" aria-hidden="true">{{$m.Initials}}</span>
              <div class="member-info">
                <div class="entity-cell">
                  <a class="entity-name" href="{{$m.InspectHref}}">{{$m.Email}}</a>
                  {{if $m.IsMe}}<span class="badge badge-accent">You</span>{{end}}
                  {{if eq $m.Role "owner"}}<span class="badge">owner</span>{{end}}
                  {{if not $m.Enabled}}<span class="badge">disabled</span>{{end}}
                </div>
                {{if $m.Teams}}
                <div class="member-groups">
                  {{range $m.Teams}}<span class="group-tag">{{.}}</span>{{end}}
                </div>
                {{end}}
              </div>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <strong class="mono">{{formatInt $m.Usage.TotalSessions}}</strong>
              <span class="muted mono">{{formatInt $m.Usage.MultiRunSessions}} multi-run{{if gt $m.Usage.RunningSessions 0}} · {{$m.Usage.RunningSessions}} live{{end}}</span>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <strong class="mono">{{formatInt $m.Usage.TotalRuns}}</strong>
              <span class="muted mono">{{$m.RunShare}}% share{{if gt $m.Usage.RunningRuns 0}} · {{$m.Usage.RunningRuns}} live{{end}}</span>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <div class="metric-bar-inline">
                <strong class="mono" title="{{$m.Usage.TokensExact}} tokens">{{$m.Usage.TokensCompact}}</strong>
                <span class="muted mono">{{$m.Usage.AvgTokensCompact}}/run</span>
              </div>
              <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill" style="width: {{$m.TokenShare}}%"></span></div>
              <span class="muted mono">{{$m.Usage.InputCompact}} in · {{$m.Usage.CacheCompact}} cache ({{$m.Usage.CacheHitPct}}%) · {{$m.Usage.OutputCompact}} out</span>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <strong class="mono">{{$m.Usage.TotalDurationLabel}}</strong>
              <span class="muted mono">avg {{$m.Usage.AvgDurationLabel}} · p95 {{$m.Usage.P95DurationLabel}}</span>
            </div>
          </td>
          <td>
            <div class="metric-cell">
              <span class="mono muted">{{formatInt $m.Usage.StepsCount}} steps · {{formatInt $m.Usage.ScreenshotsCount}} shots · {{formatInt $m.Usage.CommandsCount}} cmds · {{formatInt $m.Usage.ToolCallsCount}} tools</span>
              {{if $m.Usage.PrimaryModel}}<code class="model-pill">{{$m.Usage.PrimaryModel}}</code>{{end}}
            </div>
          </td>
          <td class="mono muted">{{if $m.Usage.LastActiveAt}}<time class="localtime" datetime="{{$m.Usage.LastActiveAt}}">{{when $m.Usage.LastActiveAt}} UTC</time>{{else}}—{{end}}</td>
          <td class="num">
            <div class="row-actions">
              <a class="ghost btn btn-xs" href="{{$m.InspectHref}}">Focus</a>
              <a class="ghost btn btn-xs" href="{{$m.SessionsHref}}">Sessions</a>
              <a class="ghost btn btn-xs" href="{{$m.RunsHref}}">Runs</a>
            </div>
          </td>
        </tr>
        {{end}}
      </tbody>
    </table>
  </div>
</section>

<section class="usage-breakdown-3col">
  <article class="card">
    <div class="section-head"><h2>LLM Models</h2><span class="muted">By token volume</span></div>
    {{if not .Focus.Models}}
    <p class="muted dash-empty-note">No model telemetry recorded in this window yet.</p>
    {{else}}
    <ul class="breakdown-list">
      {{range .Focus.Models}}
      <li class="breakdown-item">
        <div class="breakdown-top">
          <code class="model-pill">{{.Model}}</code>
          <strong class="mono" title="{{.TokensDetail}}">{{.TokensCompact}} <span class="muted">({{.SharePct}}%)</span></strong>
        </div>
        <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill tier-fill-indiv" style="width: {{.SharePct}}%"></span></div>
        <p class="breakdown-meta muted mono">{{formatInt .Sessions}} {{plural .Sessions "session" "sessions"}} · {{formatInt .Runs}} {{plural .Runs "run" "runs"}} · {{formatInt .Calls}} {{plural .Calls "call" "calls"}} · {{.CacheHitPct}}% cached{{if gt .AvgLatencyMS 0}} · avg {{.AvgLatencyLabel}}{{end}}</p>
      </li>
      {{end}}
    </ul>
    {{end}}
  </article>

  <article class="card">
    <div class="section-head"><h2>Harnesses &amp; Repositories</h2><span class="muted">By run &amp; session count</span></div>
    {{if and (not .Focus.Harnesses) (not .Focus.Repos)}}
    <p class="muted dash-empty-note">No runs recorded in this window yet.</p>
    {{else}}
    {{if .Focus.Harnesses}}
    <h3 class="subhead">Agent Harnesses &amp; Sources</h3>
    <ul class="breakdown-list">
      {{range .Focus.Harnesses}}
      <li class="breakdown-item">
        <div class="breakdown-top">
          <strong class="harness-name">{{.Name}}</strong>
          <strong class="mono">{{formatInt .Runs}} {{plural .Runs "run" "runs"}} <span class="muted">({{.SharePct}}%)</span></strong>
        </div>
        <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill tier-fill-team" style="width: {{.SharePct}}%"></span></div>
        <p class="breakdown-meta muted mono">{{formatInt .Sessions}} {{plural .Sessions "session" "sessions"}} · {{.TokensCompact}} tokens · {{.TotalDurLabel}} total · avg {{.AvgDurLabel}}</p>
      </li>
      {{end}}
    </ul>
    {{end}}
    {{if .Focus.Repos}}
    <h3 class="subhead">Session Repositories</h3>
    <ul class="breakdown-list compact">
      {{range .Focus.Repos}}
      <li class="breakdown-item">
        <div class="breakdown-top">
          <span class="app-name">{{.Repo}}</span>
          <strong class="mono">{{formatInt .Sessions}} {{plural .Sessions "session" "sessions"}} <span class="muted">({{formatInt .Runs}} {{plural .Runs "run" "runs"}})</span></strong>
        </div>
        <p class="breakdown-meta muted mono">{{.TokensCompact}} tokens · {{formatInt .Steps}} {{plural .Steps "step" "steps"}}{{if gt .BranchesCount 0}} · {{formatInt .BranchesCount}} {{plural .BranchesCount "branch" "branches"}}{{end}}</p>
      </li>
      {{end}}
    </ul>
    {{end}}
    {{end}}
  </article>

  <article class="card">
    <div class="section-head"><h2>Top Tools &amp; Apps</h2><span class="muted">Agent actions &amp; capture</span></div>
    {{if and (not .Focus.Tools) (not .Focus.Apps)}}
    <p class="muted dash-empty-note">No tool calls or app captures recorded in this window yet.</p>
    {{else}}
    {{if .Focus.Tools}}
    <h3 class="subhead">Agent Tools</h3>
    <ul class="breakdown-list compact">
      {{range .Focus.Tools}}
      <li class="breakdown-item">
        <div class="breakdown-top">
          <code class="pv-pill">{{.Tool}}</code>
          <span class="mono">{{formatInt .Calls}} {{plural .Calls "call" "calls"}}{{if gt .Errors 0}} · <span class="text-bad">{{.ErrorRatePct}}% err</span>{{end}}</span>
        </div>
        {{if gt .AvgDurationMS 0}}<p class="breakdown-meta muted mono">{{formatInt .Runs}} {{plural .Runs "run" "runs"}} · avg {{.AvgDurLabel}}</p>{{end}}
      </li>
      {{end}}
    </ul>
    {{end}}
    {{if .Focus.Apps}}
    <h3 class="subhead">Captured Applications</h3>
    <ul class="breakdown-list compact">
      {{range .Focus.Apps}}
      <li class="breakdown-item">
        <div class="breakdown-top">
          <span class="app-name">{{.App}}</span>
          <span class="mono">{{formatInt .Screenshots}} {{plural .Screenshots "shot" "shots"}} <span class="muted">({{formatInt .Runs}} {{plural .Runs "run" "runs"}})</span></span>
        </div>
      </li>
      {{end}}
    </ul>
    {{end}}
    {{end}}
  </article>
</section>

{{if .Focus.NotableSessions}}
<section class="card" id="notable-sessions">
  <div class="section-head">
    <div>
      <h2>Highest-Usage Sessions</h2>
      <p class="muted">Sessions you have permission to open in this scope, ranked by token usage &amp; total runtime</p>
    </div>
    <a class="ghost btn btn-xs" href="/app/sessions">All sessions →</a>
  </div>
  <div class="usage-table-wrap">
    <table class="usage-table">
      <thead>
        <tr>
          <th>Session</th>
          <th>Author</th>
          <th>Status &amp; Duration</th>
          <th>Runs</th>
          <th>Tokens</th>
          <th>Model / Harness</th>
          <th>Steps</th>
          <th>Actions</th>
        </tr>
      </thead>
      <tbody>
        {{range .Focus.NotableSessions}}
        <tr>
          <td>
            <div class="entity-cell">
              <a class="entity-name step-link-trunc" href="{{.Href}}">{{.Title}}</a>
              {{if .RepoLabel}}<span class="group-tag" title="Git repository">{{.RepoLabel}}</span>{{end}}
            </div>
          </td>
          <td class="mono muted">{{.OwnerEmail}}</td>
          <td><span class="chip chip-duration {{stepStatusClass .Status}}">{{stepStatusIcon .Status}}<span>{{.StatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span>{{.DurationLabel}}</span></span></td>
          <td class="mono">{{formatInt .RunCount}}{{if gt .BackgroundCount 0}} <span class="muted">({{.BackgroundCount}} bg)</span>{{end}}</td>
          <td>{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{else}}<span class="muted mono">0</span>{{end}}</td>
          <td>{{if .Model}}<code class="model-pill">{{.Model}}</code>{{else if .Harness}}<span class="badge">{{.Harness}}</span>{{else}}<span class="muted">—</span>{{end}}</td>
          <td class="mono muted">{{formatInt .StepsCount}}</td>
          <td><div class="inline-share-group"><button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy session URL">Copy URL</button><button type="button" class="ghost btn btn-2xs share-url-btn js-share-item" data-share-kind="session" data-share-url="{{.Href}}" data-share-title="{{.Title}}" data-session-id="{{.SessionID}}" data-visibility="{{if .Visibility}}{{.Visibility}}{{else}}private{{end}}" data-discoverability="hidden" data-can-manage="{{if and $.ViewerEmail (eqFold $.ViewerEmail .OwnerEmail)}}true{{else}}false{{end}}" aria-haspopup="dialog" title="Share session">Share</button></div></td>
        </tr>
        {{end}}
      </tbody>
    </table>
  </div>
</section>
{{end}}

{{if .Focus.NotableRuns}}
<section class="card" id="notable-runs">
  <div class="section-head">
    <div>
      <h2>Highest-Usage Runs</h2>
      <p class="muted">Runs you have permission to open in this scope, ranked by token usage &amp; duration</p>
    </div>
    <a class="ghost btn btn-xs" href="/app/runs">All runs →</a>
  </div>
  <div class="usage-table-wrap">
    <table class="usage-table">
      <thead>
        <tr>
          <th>Run</th>
          <th>Session</th>
          <th>Author</th>
          <th>Status &amp; Duration</th>
          <th>Tokens</th>
          <th>Model / Source</th>
          <th>Steps</th>
          <th>Actions</th>
        </tr>
      </thead>
      <tbody>
        {{range .Focus.NotableRuns}}
        <tr>
          <td>
            <div class="entity-cell">
              <a class="entity-name step-link-trunc" href="{{.Href}}">{{.Title}}</a>
              {{if .IsBackground}}<span class="badge badge-squad">{{.BackgroundBadge}}</span>{{end}}
            </div>
          </td>
          <td><a class="muted step-session-trunc" href="{{.SessionHref}}" title="{{.SessionTitle}}">{{.SessionTitle}}</a></td>
          <td class="mono muted">{{.OwnerEmail}}</td>
          <td><span class="chip chip-duration {{stepStatusClass .RunStatus}}">{{stepStatusIcon .RunStatus}}<span>{{.RunStatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span>{{.DurationLabel}}</span></span></td>
          <td>{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{else}}<span class="muted mono">0</span>{{end}}</td>
          <td>{{if .Model}}<code class="model-pill">{{.Model}}</code>{{else if .Harness}}<span class="badge">{{.Harness}}</span>{{else}}<span class="muted">—</span>{{end}}</td>
          <td class="mono muted">{{formatInt .StepsCount}}</td>
          <td><div class="inline-share-group"><button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button><button type="button" class="ghost btn btn-2xs share-url-btn js-share-item" data-share-kind="run" data-share-url="{{.Href}}" data-share-title="{{.Title}}"{{if .ShareID}} data-share-id="{{.ShareID}}"{{end}} data-session-id="{{.SessionID}}" data-session-title="{{.SessionTitle}}" data-visibility="{{if .Visibility}}{{.Visibility}}{{else}}private{{end}}" data-discoverability="hidden" data-can-manage="{{if and $.ViewerEmail (eqFold $.ViewerEmail .OwnerEmail) .ShareID}}true{{else}}false{{end}}" aria-haspopup="dialog" title="Share run">Share</button></div></td>
        </tr>
        {{end}}
      </tbody>
    </table>
  </div>
</section>
{{end}}

</main>
` + dashboardScript + `
</body></html>`
