package localserver

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
)

type localDashboardRangeSpec struct {
	Key        string
	Label      string
	Since      time.Time
	Buckets    int
	BucketStep time.Duration
	LabelFmt   string
}

func resolveLocalDashboardRange(raw string, now time.Time) localDashboardRangeSpec {
	now = now.UTC()
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "24h", "1d":
		return localDashboardRangeSpec{
			Key:        "24h",
			Label:      "Last 24 hours",
			Since:      now.Add(-24 * time.Hour),
			Buckets:    24,
			BucketStep: time.Hour,
			LabelFmt:   "15:04",
		}
	case "7d":
		return localDashboardRangeSpec{
			Key:        "7d",
			Label:      "Last 7 days",
			Since:      now.AddDate(0, 0, -7),
			Buckets:    7,
			BucketStep: 24 * time.Hour,
			LabelFmt:   "Mon",
		}
	case "90d":
		return localDashboardRangeSpec{
			Key:        "90d",
			Label:      "Last 90 days",
			Since:      now.AddDate(0, 0, -90),
			Buckets:    18,
			BucketStep: 5 * 24 * time.Hour,
			LabelFmt:   "2 Jan",
		}
	case "all":
		return localDashboardRangeSpec{
			Key:        "all",
			Label:      "All time",
			Buckets:    14,
			BucketStep: 7 * 24 * time.Hour,
			LabelFmt:   "2 Jan",
		}
	default:
		return localDashboardRangeSpec{
			Key:        "30d",
			Label:      "Last 30 days",
			Since:      now.AddDate(0, 0, -30),
			Buckets:    30,
			BucketStep: 24 * time.Hour,
			LabelFmt:   "2 Jan",
		}
	}
}

type localDashTrendBucket struct {
	Label            string `json:"label"`
	Tooltip          string `json:"tooltip"`
	Sessions         int    `json:"sessions"`
	Runs             int    `json:"runs"`
	Tokens           int64  `json:"tokens"`
	InputTokens      int64  `json:"input_tokens"`
	CacheTokens      int64  `json:"cache_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	DurationMS       int64  `json:"duration_ms"`
	TokenHeightPct   int    `json:"token_height_pct"`
	SessionHeightPct int    `json:"session_height_pct"`
	RunHeightPct     int    `json:"run_height_pct"`
	DurHeightPct     int    `json:"dur_height_pct"`
	InputSegPct      int    `json:"input_seg_pct"`
	CacheSegPct      int    `json:"cache_seg_pct"`
	OutputSegPct     int    `json:"output_seg_pct"`
}

type localDashBucketRow struct {
	Label    string `json:"label"`
	Count    int    `json:"count"`
	SharePct int    `json:"share_pct"`
	Tone     string `json:"tone,omitempty"`
}

type localDashModelRow struct {
	Model           string `json:"model"`
	Sessions        int    `json:"sessions"`
	Runs            int    `json:"runs"`
	Calls           int    `json:"calls"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	CacheTokens     int64  `json:"cache_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
	TokensCompact   string `json:"tokens_compact"`
	TokensDetail    string `json:"tokens_detail"`
	CacheHitPct     int    `json:"cache_hit_pct"`
	SharePct        int    `json:"share_pct"`
	AvgLatencyMS    int64  `json:"avg_latency_ms"`
	AvgLatencyLabel string `json:"avg_latency_label"`
}

type localDashHarnessRow struct {
	Name          string `json:"name"`
	Sessions      int    `json:"sessions"`
	Runs          int    `json:"runs"`
	SharePct      int    `json:"share_pct"`
	TotalTokens   int64  `json:"total_tokens"`
	TokensCompact string `json:"tokens_compact"`
	TotalDurMS    int64  `json:"total_duration_ms"`
	TotalDurLabel string `json:"total_duration_label"`
	AvgDurLabel   string `json:"avg_duration_label"`
}

type localDashRepoRow struct {
	Repo          string `json:"repo"`
	Sessions      int    `json:"sessions"`
	Runs          int    `json:"runs"`
	Steps         int    `json:"steps"`
	BranchesCount int    `json:"branches_count"`
	TotalTokens   int64  `json:"total_tokens"`
	TokensCompact string `json:"tokens_compact"`
}

type localDashToolRow struct {
	Tool          string `json:"tool"`
	Calls         int    `json:"calls"`
	Runs          int    `json:"runs"`
	Errors        int    `json:"errors"`
	ErrorRatePct  int    `json:"error_rate_pct"`
	AvgDurationMS int64  `json:"avg_duration_ms"`
	AvgDurLabel   string `json:"avg_duration_label"`
}

type localDashAppRow struct {
	App         string `json:"app"`
	Screenshots int    `json:"screenshots"`
	Runs        int    `json:"runs"`
}

type localDashNotableSession struct {
	SessionID       string `json:"session_id"`
	Title           string `json:"title"`
	Href            string `json:"href"`
	RepoLabel       string `json:"repo_label,omitempty"`
	Status          string `json:"status"`
	StatusLabel     string `json:"status_label"`
	DurationMS      int64  `json:"duration_ms"`
	DurationLabel   string `json:"duration_label"`
	RunCount        int    `json:"run_count"`
	BackgroundCount int    `json:"background_count"`
	StepsCount      int    `json:"steps_count"`
	TotalTokens     int64  `json:"total_tokens"`
	TokenSummary    string `json:"token_summary"`
	TokenDetail     string `json:"token_detail"`
	Model           string `json:"model,omitempty"`
	Harness         string `json:"harness,omitempty"`
}

type localDashNotableRun struct {
	RunID           string `json:"run_id"`
	Title           string `json:"title"`
	Href            string `json:"href"`
	SessionID       string `json:"session_id,omitempty"`
	SessionTitle    string `json:"session_title,omitempty"`
	SessionHref     string `json:"session_href,omitempty"`
	RunStatus       string `json:"run_status"`
	RunStatusLabel  string `json:"run_status_label"`
	DurationMS      int64  `json:"duration_ms"`
	DurationLabel   string `json:"duration_label"`
	StepsCount      int    `json:"steps_count"`
	TotalTokens     int64  `json:"total_tokens"`
	TokenSummary    string `json:"token_summary"`
	TokenDetail     string `json:"token_detail"`
	Model           string `json:"model,omitempty"`
	Harness         string `json:"harness,omitempty"`
	IsBackground    bool   `json:"is_background,omitempty"`
	BackgroundBadge string `json:"background_badge,omitempty"`
}

type localDashRollup struct {
	TotalSessions           int                       `json:"total_sessions"`
	MultiRunSessions        int                       `json:"multi_run_sessions"`
	SubagentSessions        int                       `json:"subagent_sessions"`
	RunningSessions         int                       `json:"running_sessions"`
	WaitingSessions         int                       `json:"waiting_sessions"`
	AvgRunsPerSessionLabel  string                    `json:"avg_runs_per_session_label"`
	MaxRunsInSession        int                       `json:"max_runs_in_session"`
	AvgSessionTokensCompact string                    `json:"avg_session_tokens_compact"`
	AvgSessionDurationLabel string                    `json:"avg_session_duration_label"`
	TotalRuns               int                       `json:"total_runs"`
	ForegroundRuns          int                       `json:"foreground_runs"`
	BackgroundRuns          int                       `json:"background_runs"`
	CompletedRuns           int                       `json:"completed_runs"`
	RunningRuns             int                       `json:"running_runs"`
	WaitingRuns             int                       `json:"waiting_runs"`
	QuotaRuns               int                       `json:"quota_runs"`
	FailedRuns              int                       `json:"failed_runs"`
	StoppedRuns             int                       `json:"stopped_runs"`
	CompletionRatePct       int                       `json:"completion_rate_pct"`
	StepsCount              int                       `json:"steps_count"`
	AvgStepsPerRunLabel     string                    `json:"avg_steps_per_run_label"`
	ScreenshotsCount        int                       `json:"screenshots_count"`
	CommandsCount           int                       `json:"commands_count"`
	FailedCommandsCount     int                       `json:"failed_commands_count"`
	CommandSuccessPct       int                       `json:"command_success_pct"`
	SubagentBranches        int                       `json:"subagent_branches"`
	ToolCallsCount          int                       `json:"tool_calls_count"`
	ToolErrorsCount         int                       `json:"tool_errors_count"`
	ToolSuccessPct          int                       `json:"tool_success_pct"`
	ThoughtsCount           int                       `json:"thoughts_count"`
	PromptsCount            int                       `json:"prompts_count"`
	InputTokens             int64                     `json:"input_tokens"`
	CacheTokens             int64                     `json:"cache_tokens"`
	OutputTokens            int64                     `json:"output_tokens"`
	TotalTokens             int64                     `json:"total_tokens"`
	TokensCompact           string                    `json:"tokens_compact"`
	TokensExact             string                    `json:"tokens_exact"`
	InputCompact            string                    `json:"input_compact"`
	CacheCompact            string                    `json:"cache_compact"`
	OutputCompact           string                    `json:"output_compact"`
	AvgTokensCompact        string                    `json:"avg_tokens_compact"`
	CacheHitPct             int                       `json:"cache_hit_pct"`
	InputBarPct             int                       `json:"input_bar_pct"`
	CacheBarPct             int                       `json:"cache_bar_pct"`
	OutputBarPct            int                       `json:"output_bar_pct"`
	TokensPerMinCompact     string                    `json:"tokens_per_min_compact"`
	TotalDurationMS         int64                     `json:"total_duration_ms"`
	TotalDurationLabel      string                    `json:"total_duration_label"`
	AvgDurationLabel        string                    `json:"avg_duration_label"`
	MedianDurationLabel     string                    `json:"median_duration_label"`
	P95DurationLabel        string                    `json:"p95_duration_label"`
	MaxDurationLabel        string                    `json:"max_duration_label"`
	Trend                   []localDashTrendBucket    `json:"trend"`
	ActiveBuckets           int                       `json:"active_buckets"`
	PeakBucketLabel         string                    `json:"peak_bucket_label"`
	PeakBucketTokens        string                    `json:"peak_bucket_tokens"`
	AvgDailyTokens          string                    `json:"avg_daily_tokens"`
	AvgDailySessions        string                    `json:"avg_daily_sessions"`
	AvgDailyRuns            string                    `json:"avg_daily_runs"`
	SessionDepthBuckets     []localDashBucketRow      `json:"session_depth_buckets"`
	DurationBuckets         []localDashBucketRow      `json:"duration_buckets"`
	Outcomes                []localDashBucketRow      `json:"outcomes"`
	Models                  []localDashModelRow       `json:"models"`
	Harnesses               []localDashHarnessRow     `json:"harnesses"`
	Repos                   []localDashRepoRow        `json:"repos"`
	Tools                   []localDashToolRow        `json:"tools"`
	Apps                    []localDashAppRow         `json:"apps"`
	NotableSessions         []localDashNotableSession `json:"notable_sessions"`
	NotableRuns             []localDashNotableRun     `json:"notable_runs"`
}

type localDashboardDocument struct {
	Range          string          `json:"range"`
	RangeLabel     string          `json:"range_label"`
	GeneratedAt    string          `json:"generated_at"`
	Harness        string          `json:"harness,omitempty"`
	Model          string          `json:"model,omitempty"`
	Repo           string          `json:"repo,omitempty"`
	Harnesses      []string        `json:"-"`
	Models         []string        `json:"-"`
	Repos          []string        `json:"-"`
	HasFilters     bool            `json:"-"`
	ClearHref      string          `json:"-"`
	ExportCSVHref  string          `json:"-"`
	ExportJSONHref string          `json:"-"`
	Focus          localDashRollup `json:"focus"`
	Header         template.HTML   `json:"-"`
}

type localDashEventRow struct {
	RunID           string
	Kind            string
	DurationMS      int64
	ToolName        string
	Model           string
	Status          string
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	TotalTokens     int64
}

type localDashFrameRow struct {
	RunID  string
	Branch string
	App    string
}

func (s *Store) listDashboardData(ctx context.Context, sinceUnixNano int64) ([]RunRecord, []localDashEventRow, []localDashFrameRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var runRows *sql.Rows
	var err error
	if sinceUnixNano > 0 {
		runRows, err = s.db.QueryContext(ctx, `SELECT `+prefixedRunCols("r.")+` FROM runs r WHERE r.created_unix >= ? ORDER BY r.created_unix DESC`, sinceUnixNano)
	} else {
		runRows, err = s.db.QueryContext(ctx, `SELECT `+prefixedRunCols("r.")+` FROM runs r ORDER BY r.created_unix DESC`)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	var runs []RunRecord
	for runRows.Next() {
		rec, scanErr := scanRun(runRows)
		if scanErr != nil {
			_ = runRows.Close()
			return nil, nil, nil, scanErr
		}
		runs = append(runs, rec)
	}
	_ = runRows.Close()

	if len(runs) == 0 {
		return nil, nil, nil, nil
	}

	var evRows *sql.Rows
	if sinceUnixNano > 0 {
		evRows, err = s.db.QueryContext(ctx, `
			SELECT e.run_id, e.kind, e.duration_ms, e.tool_name, e.model, e.status,
			       e.input_tokens, e.output_tokens, e.cache_read_tokens, e.total_tokens
			FROM trace_events e
			JOIN runs r ON r.id = e.run_id
			WHERE r.created_unix >= ?`, sinceUnixNano)
	} else {
		evRows, err = s.db.QueryContext(ctx, `
			SELECT e.run_id, e.kind, e.duration_ms, e.tool_name, e.model, e.status,
			       e.input_tokens, e.output_tokens, e.cache_read_tokens, e.total_tokens
			FROM trace_events e`)
	}
	var events []localDashEventRow
	if err == nil {
		for evRows.Next() {
			var ev localDashEventRow
			if scanErr := evRows.Scan(&ev.RunID, &ev.Kind, &ev.DurationMS, &ev.ToolName, &ev.Model, &ev.Status,
				&ev.InputTokens, &ev.OutputTokens, &ev.CacheReadTokens, &ev.TotalTokens); scanErr == nil {
				events = append(events, ev)
			}
		}
		_ = evRows.Close()
	}

	var frRows *sql.Rows
	if sinceUnixNano > 0 {
		frRows, err = s.db.QueryContext(ctx, `
			SELECT f.run_id, f.branch, f.app
			FROM frames f
			JOIN runs r ON r.id = f.run_id
			WHERE r.created_unix >= ?`, sinceUnixNano)
	} else {
		frRows, err = s.db.QueryContext(ctx, `SELECT f.run_id, f.branch, f.app FROM frames f`)
	}
	var frames []localDashFrameRow
	if err == nil {
		for frRows.Next() {
			var fr localDashFrameRow
			if scanErr := frRows.Scan(&fr.RunID, &fr.Branch, &fr.App); scanErr == nil {
				frames = append(frames, fr)
			}
		}
		_ = frRows.Close()
	}

	return runs, events, frames, nil
}

func localDashHref(rng, harness, model, repo, format string) string {
	v := url.Values{}
	if rng != "" && rng != "30d" {
		v.Set("range", rng)
	}
	if harness != "" {
		v.Set("harness", harness)
	}
	if model != "" {
		v.Set("model", model)
	}
	if repo != "" {
		v.Set("repo", repo)
	}
	if format != "" {
		v.Set("format", format)
	}
	enc := v.Encode()
	if enc == "" {
		return "/app/dashboard"
	}
	return "/app/dashboard?" + enc
}

func (s *Server) handleDashboardPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	// Preserve legacy /?session=<id> deep links on root path.
	if r.URL.Path == "/" {
		if legacySess := strings.TrimSpace(r.URL.Query().Get("session")); legacySess != "" {
			http.Redirect(w, r, "/app/sessions/"+url.PathEscape(legacySess), http.StatusFound)
			return
		}
	}

	q := r.URL.Query()
	now := time.Now().UTC()
	rng := resolveLocalDashboardRange(q.Get("range"), now)
	harnessFilter := strings.TrimSpace(q.Get("harness"))
	modelFilter := strings.TrimSpace(q.Get("model"))
	repoFilter := strings.TrimSpace(q.Get("repo"))

	var sinceNano int64
	if !rng.Since.IsZero() {
		sinceNano = rng.Since.UnixNano()
	}
	allRuns, allEvents, allFrames, err := s.store.listDashboardData(r.Context(), sinceNano)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Collect filter dropdown options across all runs in the range.
	harnessSet := map[string]struct{}{}
	modelSet := map[string]struct{}{}
	repoSet := map[string]struct{}{}
	for _, run := range allRuns {
		if h := strings.TrimSpace(run.Harness); h != "" {
			harnessSet[h] = struct{}{}
		}
		if m := strings.TrimSpace(run.Model); m != "" {
			modelSet[m] = struct{}{}
		}
		if rp := strings.TrimSpace(run.GitRepo); rp != "" {
			repoSet[rp] = struct{}{}
		}
	}
	harnesses := sortedStringKeys(harnessSet)
	models := sortedStringKeys(modelSet)
	repos := sortedStringKeys(repoSet)
	harnesses = ensureLocalOption(harnesses, harnessFilter)
	models = ensureLocalOption(models, modelFilter)
	repos = ensureLocalOption(repos, repoFilter)

	runs := make([]RunRecord, 0, len(allRuns))
	runIDSet := make(map[string]struct{}, len(allRuns))
	for _, run := range allRuns {
		if harnessFilter != "" && !strings.EqualFold(run.Harness, harnessFilter) {
			continue
		}
		if modelFilter != "" && !strings.EqualFold(run.Model, modelFilter) {
			continue
		}
		if repoFilter != "" && !strings.EqualFold(run.GitRepo, repoFilter) {
			continue
		}
		runs = append(runs, run)
		runIDSet[run.ID] = struct{}{}
	}

	events := make([]localDashEventRow, 0, len(allEvents))
	for _, ev := range allEvents {
		if _, ok := runIDSet[ev.RunID]; ok {
			events = append(events, ev)
		}
	}
	frames := make([]localDashFrameRow, 0, len(allFrames))
	for _, fr := range allFrames {
		if _, ok := runIDSet[fr.RunID]; ok {
			frames = append(frames, fr)
		}
	}

	rootByRunID := s.store.ResolveRootSessionIDs(r.Context(), allRuns)
	rollup := buildLocalDashboardRollupWithRoots(runs, events, frames, rootByRunID, rng, now)
	doc := localDashboardDocument{
		Range:          rng.Key,
		RangeLabel:     rng.Label,
		GeneratedAt:    now.Format(time.RFC3339),
		Harness:        harnessFilter,
		Model:          modelFilter,
		Repo:           repoFilter,
		Harnesses:      harnesses,
		Models:         models,
		Repos:          repos,
		HasFilters:     harnessFilter != "" || modelFilter != "" || repoFilter != "",
		ClearHref:      localDashHref(rng.Key, "", "", "", ""),
		ExportCSVHref:  localDashHref(rng.Key, harnessFilter, modelFilter, repoFilter, "csv"),
		ExportJSONHref: localDashHref(rng.Key, harnessFilter, modelFilter, repoFilter, "json"),
		Focus:          rollup,
		Header:         s.localPageHeader(r.Context(), "dashboard"),
	}

	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if format == "json" || wantsJSONAccept(r) {
		writeJSON(w, http.StatusOK, doc)
		return
	}
	if format == "csv" {
		writeLocalDashboardCSV(w, doc)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = localDashboardTmpl.Execute(w, doc)
}

func buildLocalDashboardRollup(runs []RunRecord, events []localDashEventRow, frames []localDashFrameRow, rng localDashboardRangeSpec, now time.Time) localDashRollup {
	return buildLocalDashboardRollupWithRoots(runs, events, frames, nil, rng, now)
}

func buildLocalDashboardRollupWithRoots(runs []RunRecord, events []localDashEventRow, frames []localDashFrameRow, rootByRunID map[string]string, rng localDashboardRangeSpec, now time.Time) localDashRollup {
	var out localDashRollup
	if rootByRunID == nil {
		rootByRunID = resolveRootSessionIDsCore(runs, nil, nil)
	}

	// Group events & frames by run ID for per-run enrichment.
	eventsByRun := make(map[string][]localDashEventRow, len(runs))
	for _, ev := range events {
		eventsByRun[ev.RunID] = append(eventsByRun[ev.RunID], ev)
	}
	framesByRun := make(map[string][]localDashFrameRow, len(runs))
	for _, fr := range frames {
		framesByRun[fr.RunID] = append(framesByRun[fr.RunID], fr)
	}

	type dashRunInfo struct {
		run          RunRecord
		canonSID     string
		status       string
		statusLabel  string
		durMS        int64
		inTok        int64
		cacheTok     int64
		outTok       int64
		totTok       int64
		steps        int
		shots        int
		cmds         int
		failedCmds   int
		toolCalls    int
		toolErrors   int
		thoughts     int
		prompts      int
		branches     int
		createdTime  time.Time
		primaryModel string
	}

	type sessAccum struct {
		id              string
		title           string
		repo            string
		branch          string
		runs            int
		bgRuns          int
		steps           int
		inTok           int64
		cacheTok        int64
		outTok          int64
		totTok          int64
		durMS           int64
		running         bool
		waiting         bool
		failed          bool
		stopped         bool
		quota           bool
		latestCreated   int64
		model           string
		harness         string
		hasSubagent     bool
		hasFgMeta       bool
	}

	type modelAccum struct {
		sessions map[string]struct{}
		runs     map[string]struct{}
		calls    int
		inTok    int64
		cacheTok int64
		outTok   int64
		totTok   int64
		latSum   int64
		latCount int
	}
	type harnessAccum struct {
		sessions map[string]struct{}
		runs     int
		totTok   int64
		durMS    int64
	}
	type repoAccum struct {
		sessions map[string]struct{}
		runs     int
		steps    int
		branches map[string]struct{}
		totTok   int64
	}
	type toolAccum struct {
		calls  int
		runs   map[string]struct{}
		errors int
		durSum int64
		durCnt int
	}
	type appAccum struct {
		shots int
		runs  map[string]struct{}
	}

	sessMap := map[string]*sessAccum{}
	modelMap := map[string]*modelAccum{}
	harnessMap := map[string]*harnessAccum{}
	repoMap := map[string]*repoAccum{}
	toolMap := map[string]*toolAccum{}
	appMap := map[string]*appAccum{}

	enriched := make([]dashRunInfo, 0, len(runs))
	durations := make([]int64, 0, len(runs))
	var durLt15s, dur15s1m, dur1m5m, dur5m15m, dur15mPlus int

	for _, run := range runs {
		revs := eventsByRun[run.ID]
		rfrs := framesByRun[run.ID]

		inTok := run.InputTokens
		cacheTok := run.CacheReadTokens
		outTok := run.OutputTokens
		totTok := run.TotalTokens
		if totTok == 0 {
			totTok = inTok + cacheTok + outTok
		}

		// Accumulate trace-event breakdowns.
		var evIn, evCache, evOut, evTot int64
		var toolCalls, toolErrors, cmds, failedCmds, thoughts, prompts int
		modelCounts := map[string]int64{}

		for _, ev := range revs {
			et := ev.TotalTokens
			if et == 0 {
				et = ev.InputTokens + ev.CacheReadTokens + ev.OutputTokens
			}
			evIn += ev.InputTokens
			evCache += ev.CacheReadTokens
			evOut += ev.OutputTokens
			evTot += et

			evIsErr := isLocalDashErrorStatus(ev.Status)
			switch ev.Kind {
			case "thought":
				thoughts++
			case "user_prompt":
				prompts++
			case "command":
				cmds++
				if evIsErr {
					failedCmds++
				}
			case "tool_call":
				toolCalls++
				if evIsErr {
					toolErrors++
				}
				tn := strings.TrimSpace(ev.ToolName)
				if tn != "" {
					ta := toolMap[tn]
					if ta == nil {
						ta = &toolAccum{runs: map[string]struct{}{}}
						toolMap[tn] = ta
					}
					ta.calls++
					ta.runs[run.ID] = struct{}{}
					if evIsErr {
						ta.errors++
					}
					if ev.DurationMS > 0 {
						ta.durSum += ev.DurationMS
						ta.durCnt++
					}
				}
			case "tool_result":
				if evIsErr {
					toolErrors++
					if tn := strings.TrimSpace(ev.ToolName); tn != "" {
						if ta := toolMap[tn]; ta != nil {
							ta.errors++
						}
					}
				}
				if ev.DurationMS > 0 {
					if tn := strings.TrimSpace(ev.ToolName); tn != "" {
						if ta := toolMap[tn]; ta != nil {
							ta.durSum += ev.DurationMS
							ta.durCnt++
						}
					}
				}
			}
			if m := strings.TrimSpace(ev.Model); m != "" {
				w := et
				if w <= 0 {
					w = 1
				}
				modelCounts[m] += w
			}
		}

		if totTok == 0 && evTot > 0 {
			inTok, cacheTok, outTok, totTok = evIn, evCache, evOut, evTot
		}
		if thoughts == 0 && run.ThoughtCount > 0 {
			thoughts = run.ThoughtCount
		}
		if prompts == 0 && strings.TrimSpace(run.Prompt) != "" {
			prompts = 1
		}

		// Frame & branch breakdowns.
		branchSet := map[string]struct{}{}
		for _, fr := range rfrs {
			if fr.Branch != "" {
				branchSet[fr.Branch] = struct{}{}
			}
			if app := strings.TrimSpace(fr.App); app != "" {
				aa := appMap[app]
				if aa == nil {
					aa = &appAccum{runs: map[string]struct{}{}}
					appMap[app] = aa
				}
				aa.shots++
				aa.runs[run.ID] = struct{}{}
			}
		}

		// Compute run duration.
		createdT := parseLocalDashTime(run.CreatedAt, run.CreatedUnix)
		var durMS int64
		if run.Finalized {
			if finT, err := time.Parse(time.RFC3339Nano, run.FinalizedAt); err == nil && !createdT.IsZero() && finT.After(createdT) {
				durMS = finT.Sub(createdT).Milliseconds()
			} else if run.UpdatedUnix > run.CreatedUnix {
				durMS = (run.UpdatedUnix - run.CreatedUnix) / int64(time.Millisecond)
			}
		} else if !createdT.IsZero() && now.After(createdT) {
			durMS = now.Sub(createdT).Milliseconds()
		}
		if durMS < 0 {
			durMS = 0
		}

		status, statusLabel := classifyLocalDashStatus(run)
		steps := run.FrameCount + run.EventCount
		if steps == 0 {
			steps = len(rfrs) + len(revs)
		}
		shots := run.FrameCount
		if shots == 0 {
			shots = len(rfrs)
		}

		canonSID := strings.TrimSpace(rootByRunID[run.ID])
		if canonSID == "" {
			canonSID = effectiveLocalSessionID(run)
		}

		primaryModel := strings.TrimSpace(run.Model)
		if primaryModel == "" {
			var bestW int64
			for m, w := range modelCounts {
				if w > bestW {
					bestW = w
					primaryModel = m
				}
			}
		}

		info := dashRunInfo{
			run:          run,
			canonSID:     canonSID,
			status:       status,
			statusLabel:  statusLabel,
			durMS:        durMS,
			inTok:        inTok,
			cacheTok:     cacheTok,
			outTok:       outTok,
			totTok:       totTok,
			steps:        steps,
			shots:        shots,
			cmds:         cmds,
			failedCmds:   failedCmds,
			toolCalls:    toolCalls,
			toolErrors:   toolErrors,
			thoughts:     thoughts,
			prompts:      prompts,
			branches:     len(branchSet),
			createdTime:  createdT,
			primaryModel: primaryModel,
		}
		enriched = append(enriched, info)

		// Aggregate run totals.
		out.TotalRuns++
		if run.IsBackground {
			out.BackgroundRuns++
		} else {
			out.ForegroundRuns++
		}
		switch status {
		case "completed":
			out.CompletedRuns++
		case "running":
			out.RunningRuns++
		case "waiting_for_user":
			out.WaitingRuns++
		case "quota_exhausted":
			out.QuotaRuns++
		case "error":
			out.FailedRuns++
		case "stopped_by_user":
			out.StoppedRuns++
		}
		out.StepsCount += steps
		out.ScreenshotsCount += shots
		out.CommandsCount += cmds
		out.FailedCommandsCount += failedCmds
		out.SubagentBranches += len(branchSet)
		out.ToolCallsCount += toolCalls
		out.ToolErrorsCount += toolErrors
		out.ThoughtsCount += thoughts
		out.PromptsCount += prompts
		out.InputTokens += inTok
		out.CacheTokens += cacheTok
		out.OutputTokens += outTok
		out.TotalTokens += totTok
		out.TotalDurationMS += durMS
		durations = append(durations, durMS)

		switch {
		case durMS < 15_000:
			durLt15s++
		case durMS < 60_000:
			dur15s1m++
		case durMS < 5*60_000:
			dur1m5m++
		case durMS < 15*60_000:
			dur5m15m++
		default:
			dur15mPlus++
		}

		// Session accumulator.
		sa := sessMap[canonSID]
		if sa == nil {
			sa = &sessAccum{id: canonSID}
			sessMap[canonSID] = sa
		}
		sa.runs++
		if run.IsBackground {
			sa.bgRuns++
			sa.hasSubagent = true
		}
		if len(branchSet) > 0 {
			sa.hasSubagent = true
		}
		sa.steps += steps
		sa.inTok += inTok
		sa.cacheTok += cacheTok
		sa.outTok += outTok
		sa.totTok += totTok
		sa.durMS += durMS
		switch status {
		case "running":
			sa.running = true
		case "waiting_for_user":
			sa.waiting = true
		case "error":
			sa.failed = true
		case "stopped_by_user":
			sa.stopped = true
		case "quota_exhausted":
			sa.quota = true
		}
		if run.CreatedUnix >= sa.latestCreated {
			sa.latestCreated = run.CreatedUnix
		}
		if !run.IsBackground {
			if strings.TrimSpace(run.SessionTitle) != "" {
				sa.title = strings.TrimSpace(run.SessionTitle)
			} else if t := localRunTitle(run); t != "" && (!sa.hasFgMeta || sa.title == "") {
				sa.title = t
			}
			if run.GitRepo != "" {
				sa.repo = run.GitRepo
				sa.branch = run.GitBranch
			}
			if primaryModel != "" {
				sa.model = primaryModel
			}
			if run.Harness != "" {
				sa.harness = run.Harness
			}
			sa.hasFgMeta = true
		} else if !sa.hasFgMeta {
			if strings.TrimSpace(run.SessionTitle) != "" {
				sa.title = strings.TrimSpace(run.SessionTitle)
			} else if t := localRunTitle(run); t != "" && sa.title == "" {
				sa.title = t
			}
			if run.GitRepo != "" && sa.repo == "" {
				sa.repo = run.GitRepo
				sa.branch = run.GitBranch
			}
			if primaryModel != "" && sa.model == "" {
				sa.model = primaryModel
			}
			if run.Harness != "" && sa.harness == "" {
				sa.harness = run.Harness
			}
		}

		// Model accumulator (prefer per-event model telemetry, fall back to run-level totals).
		evHadModel := false
		for _, ev := range revs {
			m := strings.TrimSpace(ev.Model)
			if m == "" {
				continue
			}
			et := ev.TotalTokens
			if et == 0 {
				et = ev.InputTokens + ev.CacheReadTokens + ev.OutputTokens
			}
			if et == 0 && ev.DurationMS == 0 {
				continue
			}
			evHadModel = true
			ma := modelMap[m]
			if ma == nil {
				ma = &modelAccum{sessions: map[string]struct{}{}, runs: map[string]struct{}{}}
				modelMap[m] = ma
			}
			ma.sessions[canonSID] = struct{}{}
			ma.runs[run.ID] = struct{}{}
			ma.calls++
			ma.inTok += ev.InputTokens
			ma.cacheTok += ev.CacheReadTokens
			ma.outTok += ev.OutputTokens
			ma.totTok += et
			if ev.DurationMS > 0 {
				ma.latSum += ev.DurationMS
				ma.latCount++
			}
		}
		if !evHadModel && primaryModel != "" {
			ma := modelMap[primaryModel]
			if ma == nil {
				ma = &modelAccum{sessions: map[string]struct{}{}, runs: map[string]struct{}{}}
				modelMap[primaryModel] = ma
			}
			ma.sessions[canonSID] = struct{}{}
			ma.runs[run.ID] = struct{}{}
			ma.calls++
			ma.inTok += inTok
			ma.cacheTok += cacheTok
			ma.outTok += outTok
			ma.totTok += totTok
		}

		// Harness accumulator.
		hName := strings.TrimSpace(run.Harness)
		if hName == "" {
			hName = strings.TrimSpace(run.Source)
		}
		if hName == "" {
			hName = "local"
		}
		ha := harnessMap[hName]
		if ha == nil {
			ha = &harnessAccum{sessions: map[string]struct{}{}}
			harnessMap[hName] = ha
		}
		ha.sessions[canonSID] = struct{}{}
		ha.runs++
		ha.totTok += totTok
		ha.durMS += durMS

		// Repo accumulator.
		if rp := strings.TrimSpace(run.GitRepo); rp != "" {
			ra := repoMap[rp]
			if ra == nil {
				ra = &repoAccum{sessions: map[string]struct{}{}, branches: map[string]struct{}{}}
				repoMap[rp] = ra
			}
			ra.sessions[canonSID] = struct{}{}
			ra.runs++
			ra.steps += steps
			ra.totTok += totTok
			if b := strings.TrimSpace(run.GitBranch); b != "" {
				ra.branches[b] = struct{}{}
			}
		}
	}

	// Session aggregates & depth buckets.
	out.TotalSessions = len(sessMap)
	var depth1, depth23, depth47, depth8 int
	var sumSessionDur int64
	notableSessions := make([]localDashNotableSession, 0, len(sessMap))
	for _, sa := range sessMap {
		if sa.runs > 1 {
			out.MultiRunSessions++
		}
		if sa.hasSubagent {
			out.SubagentSessions++
		}
		if sa.running {
			out.RunningSessions++
		}
		if sa.waiting {
			out.WaitingSessions++
		}
		if sa.runs > out.MaxRunsInSession {
			out.MaxRunsInSession = sa.runs
		}
		sumSessionDur += sa.durMS
		switch {
		case sa.runs <= 1:
			depth1++
		case sa.runs <= 3:
			depth23++
		case sa.runs <= 7:
			depth47++
		default:
			depth8++
		}
		sStatus, sLabel := "completed", "Completed"
		switch {
		case sa.running:
			sStatus, sLabel = "running", "Running"
		case sa.waiting:
			sStatus, sLabel = "waiting_for_user", "Waiting"
		case sa.failed:
			sStatus, sLabel = "error", "Failed"
		case sa.quota:
			sStatus, sLabel = "quota_exhausted", "Quota"
		case sa.stopped:
			sStatus, sLabel = "stopped_by_user", "Stopped"
		}
		title := sa.title
		if title == "" {
			title = sa.id
		}
		notableSessions = append(notableSessions, localDashNotableSession{
			SessionID:       sa.id,
			Title:           title,
			Href:            "/app/sessions/" + url.PathEscape(sa.id),
			RepoLabel:       formatLocalRepoBranch(sa.repo, sa.branch),
			Status:          sStatus,
			StatusLabel:     sLabel,
			DurationMS:      sa.durMS,
			DurationLabel:   contract.FormatStepDuration(sa.durMS, sa.running),
			RunCount:        sa.runs,
			BackgroundCount: sa.bgRuns,
			StepsCount:      sa.steps,
			TotalTokens:     sa.totTok,
			TokenSummary:    contract.FormatTokenSummary(sa.totTok),
			TokenDetail:     contract.FormatTokenBreakdown(sa.inTok, sa.cacheTok, sa.outTok, sa.totTok),
			Model:           sa.model,
			Harness:         sa.harness,
		})
	}
	sort.Slice(notableSessions, func(i, j int) bool {
		if notableSessions[i].TotalTokens != notableSessions[j].TotalTokens {
			return notableSessions[i].TotalTokens > notableSessions[j].TotalTokens
		}
		if notableSessions[i].DurationMS != notableSessions[j].DurationMS {
			return notableSessions[i].DurationMS > notableSessions[j].DurationMS
		}
		return notableSessions[i].RunCount > notableSessions[j].RunCount
	})
	if len(notableSessions) > 10 {
		notableSessions = notableSessions[:10]
	}
	out.NotableSessions = notableSessions

	// Notable runs.
	notableRuns := make([]localDashNotableRun, 0, len(enriched))
	for _, info := range enriched {
		r := info.run
		sTitle := strings.TrimSpace(r.SessionTitle)
		if sTitle == "" {
			if sa := sessMap[info.canonSID]; sa != nil && sa.title != "" {
				sTitle = sa.title
			} else {
				sTitle = info.canonSID
			}
		}
		notableRuns = append(notableRuns, localDashNotableRun{
			RunID:           r.ID,
			Title:           localRunTitle(r),
			Href:            "/s/" + url.PathEscape(r.ID),
			SessionID:       info.canonSID,
			SessionTitle:    sTitle,
			SessionHref:     "/app/sessions/" + url.PathEscape(info.canonSID),
			RunStatus:       info.status,
			RunStatusLabel:  info.statusLabel,
			DurationMS:      info.durMS,
			DurationLabel:   contract.FormatStepDuration(info.durMS, !r.Finalized),
			StepsCount:      info.steps,
			TotalTokens:     info.totTok,
			TokenSummary:    contract.FormatTokenSummary(info.totTok),
			TokenDetail:     contract.FormatTokenBreakdown(info.inTok, info.cacheTok, info.outTok, info.totTok),
			Model:           info.primaryModel,
			Harness:         r.Harness,
			IsBackground:    r.IsBackground,
			BackgroundBadge: localBackgroundBadge(r),
		})
	}
	sort.Slice(notableRuns, func(i, j int) bool {
		if notableRuns[i].TotalTokens != notableRuns[j].TotalTokens {
			return notableRuns[i].TotalTokens > notableRuns[j].TotalTokens
		}
		if notableRuns[i].DurationMS != notableRuns[j].DurationMS {
			return notableRuns[i].DurationMS > notableRuns[j].DurationMS
		}
		return notableRuns[i].StepsCount > notableRuns[j].StepsCount
	})
	if len(notableRuns) > 10 {
		notableRuns = notableRuns[:10]
	}
	out.NotableRuns = notableRuns

	// Formatted KPI summaries.
	out.TokensCompact = formatLocalCompactInt64(out.TotalTokens)
	out.TokensExact = formatLocalExactInt64(out.TotalTokens)
	out.InputCompact = formatLocalCompactInt64(out.InputTokens)
	out.CacheCompact = formatLocalCompactInt64(out.CacheTokens)
	out.OutputCompact = formatLocalCompactInt64(out.OutputTokens)
	out.CacheHitPct = localCacheHitPct(out.InputTokens, out.CacheTokens, out.TotalTokens, out.OutputTokens)

	barDenom := out.InputTokens + out.CacheTokens + out.OutputTokens
	if barDenom > 0 {
		out.InputBarPct = localSharePct64(out.InputTokens, barDenom)
		out.CacheBarPct = localSharePct64(out.CacheTokens, barDenom)
		out.OutputBarPct = localSharePct64(out.OutputTokens, barDenom)
		if out.InputBarPct+out.CacheBarPct+out.OutputBarPct == 0 {
			out.InputBarPct = 100
		}
	}

	if out.TotalSessions > 0 {
		out.AvgRunsPerSessionLabel = formatLocalRatio(float64(out.TotalRuns) / float64(out.TotalSessions))
		out.AvgSessionTokensCompact = formatLocalCompactInt64(out.TotalTokens / int64(out.TotalSessions))
		out.AvgSessionDurationLabel = contract.FormatStepDuration(sumSessionDur/int64(out.TotalSessions), false)
	} else {
		out.AvgRunsPerSessionLabel = "0"
		out.AvgSessionTokensCompact = "0"
		out.AvgSessionDurationLabel = "0s"
	}

	if out.TotalRuns > 0 {
		out.AvgTokensCompact = formatLocalCompactInt64(out.TotalTokens / int64(out.TotalRuns))
		out.AvgStepsPerRunLabel = formatLocalRatio(float64(out.StepsCount) / float64(out.TotalRuns))
		out.CompletionRatePct = localSharePctInt(out.CompletedRuns, out.TotalRuns)
	} else {
		out.AvgTokensCompact = "0"
		out.AvgStepsPerRunLabel = "0"
	}

	if out.CommandsCount > 0 {
		out.CommandSuccessPct = localSharePctInt(out.CommandsCount-out.FailedCommandsCount, out.CommandsCount)
	} else {
		out.CommandSuccessPct = 100
	}
	if out.ToolCallsCount > 0 {
		okTools := out.ToolCallsCount - out.ToolErrorsCount
		if okTools < 0 {
			okTools = 0
		}
		out.ToolSuccessPct = localSharePctInt(okTools, out.ToolCallsCount)
	} else {
		out.ToolSuccessPct = 100
	}

	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	out.TotalDurationLabel = contract.FormatStepDuration(out.TotalDurationMS, false)
	if len(durations) > 0 {
		out.AvgDurationLabel = contract.FormatStepDuration(out.TotalDurationMS/int64(len(durations)), false)
		out.MedianDurationLabel = contract.FormatStepDuration(localPercentile64(durations, 0.50), false)
		out.P95DurationLabel = contract.FormatStepDuration(localPercentile64(durations, 0.95), false)
		out.MaxDurationLabel = contract.FormatStepDuration(durations[len(durations)-1], false)
	} else {
		out.AvgDurationLabel = "0s"
		out.MedianDurationLabel = "0s"
		out.P95DurationLabel = "0s"
		out.MaxDurationLabel = "0s"
	}
	if out.TotalDurationMS > 0 && out.TotalTokens > 0 {
		mins := float64(out.TotalDurationMS) / 60000.0
		if mins < 0.05 {
			mins = 0.05
		}
		out.TokensPerMinCompact = formatLocalCompactInt64(int64(math.Round(float64(out.TotalTokens) / mins)))
	} else {
		out.TokensPerMinCompact = "0"
	}

	// Distributions.
	out.SessionDepthBuckets = []localDashBucketRow{
		{Label: "1 run", Count: depth1, SharePct: localSharePctInt(depth1, out.TotalSessions)},
		{Label: "2–3 runs", Count: depth23, SharePct: localSharePctInt(depth23, out.TotalSessions)},
		{Label: "4–7 runs", Count: depth47, SharePct: localSharePctInt(depth47, out.TotalSessions)},
		{Label: "8+ runs", Count: depth8, SharePct: localSharePctInt(depth8, out.TotalSessions)},
	}
	out.DurationBuckets = []localDashBucketRow{
		{Label: "<15s", Count: durLt15s, SharePct: localSharePctInt(durLt15s, out.TotalRuns)},
		{Label: "15s–1m", Count: dur15s1m, SharePct: localSharePctInt(dur15s1m, out.TotalRuns)},
		{Label: "1–5m", Count: dur1m5m, SharePct: localSharePctInt(dur1m5m, out.TotalRuns)},
		{Label: "5–15m", Count: dur5m15m, SharePct: localSharePctInt(dur5m15m, out.TotalRuns)},
		{Label: "15m+", Count: dur15mPlus, SharePct: localSharePctInt(dur15mPlus, out.TotalRuns)},
	}
	out.Outcomes = []localDashBucketRow{
		{Label: "Completed", Count: out.CompletedRuns, SharePct: localSharePctInt(out.CompletedRuns, out.TotalRuns), Tone: "info"},
		{Label: "Running", Count: out.RunningRuns, SharePct: localSharePctInt(out.RunningRuns, out.TotalRuns), Tone: "run"},
		{Label: "Waiting", Count: out.WaitingRuns, SharePct: localSharePctInt(out.WaitingRuns, out.TotalRuns), Tone: "warn"},
		{Label: "Failed", Count: out.FailedRuns, SharePct: localSharePctInt(out.FailedRuns, out.TotalRuns), Tone: "err"},
		{Label: "Stopped", Count: out.StoppedRuns + out.QuotaRuns, SharePct: localSharePctInt(out.StoppedRuns+out.QuotaRuns, out.TotalRuns), Tone: "warn"},
	}

	// Trend buckets.
	nBuckets := rng.Buckets
	if nBuckets <= 0 {
		nBuckets = 14
	}
	var startT time.Time
	step := rng.BucketStep
	if !rng.Since.IsZero() {
		startT = rng.Since
	} else if len(enriched) > 0 {
		earliest := now
		for _, info := range enriched {
			if !info.createdTime.IsZero() && info.createdTime.Before(earliest) {
				earliest = info.createdTime
			}
		}
		span := now.Sub(earliest)
		if span < 24*time.Hour {
			span = 24 * time.Hour
		}
		step = span / time.Duration(nBuckets)
		if step < time.Hour {
			step = time.Hour
		}
		startT = now.Add(-step * time.Duration(nBuckets))
	} else {
		startT = now.Add(-step * time.Duration(nBuckets))
	}

	buckets := make([]localDashTrendBucket, nBuckets)
	bucketSess := make([]map[string]struct{}, nBuckets)
	for i := 0; i < nBuckets; i++ {
		bt := startT.Add(time.Duration(i) * step)
		buckets[i].Label = bt.UTC().Format(rng.LabelFmt)
		bucketSess[i] = map[string]struct{}{}
	}
	for _, info := range enriched {
		if info.createdTime.IsZero() {
			continue
		}
		idx := int(info.createdTime.Sub(startT) / step)
		if idx < 0 {
			continue
		}
		if idx >= nBuckets {
			idx = nBuckets - 1
		}
		b := &buckets[idx]
		b.Runs++
		b.Tokens += info.totTok
		b.InputTokens += info.inTok
		b.CacheTokens += info.cacheTok
		b.OutputTokens += info.outTok
		b.DurationMS += info.durMS
		bucketSess[idx][info.canonSID] = struct{}{}
	}
	var maxTok, maxDur int64
	var maxSess, maxRuns int
	var peakTok int64
	peakIdx := -1
	for i := range buckets {
		buckets[i].Sessions = len(bucketSess[i])
		if buckets[i].Runs > 0 || buckets[i].Tokens > 0 {
			out.ActiveBuckets++
		}
		if buckets[i].Tokens > maxTok {
			maxTok = buckets[i].Tokens
		}
		if buckets[i].Sessions > maxSess {
			maxSess = buckets[i].Sessions
		}
		if buckets[i].Runs > maxRuns {
			maxRuns = buckets[i].Runs
		}
		if buckets[i].DurationMS > maxDur {
			maxDur = buckets[i].DurationMS
		}
		if buckets[i].Tokens > peakTok || (peakIdx < 0 && buckets[i].Runs > 0) {
			peakTok = buckets[i].Tokens
			peakIdx = i
		}
	}
	for i := range buckets {
		b := &buckets[i]
		if maxTok > 0 && b.Tokens > 0 {
			b.TokenHeightPct = maxIntLocal(4, int(math.Round(float64(b.Tokens)*100/float64(maxTok))))
			denom := b.InputTokens + b.CacheTokens + b.OutputTokens
			if denom > 0 {
				b.InputSegPct = localSharePct64(b.InputTokens, denom)
				b.CacheSegPct = localSharePct64(b.CacheTokens, denom)
				b.OutputSegPct = localSharePct64(b.OutputTokens, denom)
			} else {
				b.InputSegPct = 100
			}
		}
		if maxSess > 0 && b.Sessions > 0 {
			b.SessionHeightPct = maxIntLocal(4, int(math.Round(float64(b.Sessions)*100/float64(maxSess))))
		}
		if maxRuns > 0 && b.Runs > 0 {
			b.RunHeightPct = maxIntLocal(4, int(math.Round(float64(b.Runs)*100/float64(maxRuns))))
		}
		if maxDur > 0 && b.DurationMS > 0 {
			b.DurHeightPct = maxIntLocal(4, int(math.Round(float64(b.DurationMS)*100/float64(maxDur))))
		}
		b.Tooltip = fmt.Sprintf("%s · %s tokens · %d sessions · %d runs · %s",
			b.Label, formatLocalCompactInt64(b.Tokens), b.Sessions, b.Runs, contract.FormatStepDuration(b.DurationMS, false))
	}
	out.Trend = buckets
	if peakIdx >= 0 {
		out.PeakBucketLabel = buckets[peakIdx].Label
		out.PeakBucketTokens = formatLocalCompactInt64(buckets[peakIdx].Tokens) + " tokens"
	}
	days := math.Max(1, now.Sub(startT).Hours()/24.0)
	out.AvgDailyTokens = formatLocalCompactInt64(int64(math.Round(float64(out.TotalTokens) / days)))
	out.AvgDailySessions = formatLocalRatio(float64(out.TotalSessions) / days)
	out.AvgDailyRuns = formatLocalRatio(float64(out.TotalRuns) / days)

	// Models breakdown.
	var totalModelTokens int64
	for _, ma := range modelMap {
		totalModelTokens += ma.totTok
	}
	modelRows := make([]localDashModelRow, 0, len(modelMap))
	for m, ma := range modelMap {
		var avgLat int64
		if ma.latCount > 0 {
			avgLat = ma.latSum / int64(ma.latCount)
		}
		share := localSharePct64(ma.totTok, totalModelTokens)
		if totalModelTokens == 0 && len(modelMap) > 0 {
			share = localSharePctInt(len(ma.runs), out.TotalRuns)
		}
		modelRows = append(modelRows, localDashModelRow{
			Model:           m,
			Sessions:        len(ma.sessions),
			Runs:            len(ma.runs),
			Calls:           ma.calls,
			InputTokens:     ma.inTok,
			OutputTokens:    ma.outTok,
			CacheTokens:     ma.cacheTok,
			TotalTokens:     ma.totTok,
			TokensCompact:   formatLocalCompactInt64(ma.totTok),
			TokensDetail:    contract.FormatTokenBreakdown(ma.inTok, ma.cacheTok, ma.outTok, ma.totTok),
			CacheHitPct:     localCacheHitPct(ma.inTok, ma.cacheTok, ma.totTok, ma.outTok),
			SharePct:        share,
			AvgLatencyMS:    avgLat,
			AvgLatencyLabel: contract.FormatStepDuration(avgLat, false),
		})
	}
	sort.Slice(modelRows, func(i, j int) bool {
		if modelRows[i].TotalTokens != modelRows[j].TotalTokens {
			return modelRows[i].TotalTokens > modelRows[j].TotalTokens
		}
		if modelRows[i].Runs != modelRows[j].Runs {
			return modelRows[i].Runs > modelRows[j].Runs
		}
		return modelRows[i].Model < modelRows[j].Model
	})
	if len(modelRows) > 8 {
		modelRows = modelRows[:8]
	}
	out.Models = modelRows

	// Harnesses breakdown.
	harnessRows := make([]localDashHarnessRow, 0, len(harnessMap))
	for name, ha := range harnessMap {
		var avgDur int64
		if ha.runs > 0 {
			avgDur = ha.durMS / int64(ha.runs)
		}
		harnessRows = append(harnessRows, localDashHarnessRow{
			Name:          name,
			Sessions:      len(ha.sessions),
			Runs:          ha.runs,
			SharePct:      localSharePctInt(ha.runs, out.TotalRuns),
			TotalTokens:   ha.totTok,
			TokensCompact: formatLocalCompactInt64(ha.totTok),
			TotalDurMS:    ha.durMS,
			TotalDurLabel: contract.FormatStepDuration(ha.durMS, false),
			AvgDurLabel:   contract.FormatStepDuration(avgDur, false),
		})
	}
	sort.Slice(harnessRows, func(i, j int) bool {
		if harnessRows[i].Runs != harnessRows[j].Runs {
			return harnessRows[i].Runs > harnessRows[j].Runs
		}
		return harnessRows[i].Name < harnessRows[j].Name
	})
	if len(harnessRows) > 6 {
		harnessRows = harnessRows[:6]
	}
	out.Harnesses = harnessRows

	// Repos breakdown.
	repoRows := make([]localDashRepoRow, 0, len(repoMap))
	for rp, ra := range repoMap {
		repoRows = append(repoRows, localDashRepoRow{
			Repo:          rp,
			Sessions:      len(ra.sessions),
			Runs:          ra.runs,
			Steps:         ra.steps,
			BranchesCount: len(ra.branches),
			TotalTokens:   ra.totTok,
			TokensCompact: formatLocalCompactInt64(ra.totTok),
		})
	}
	sort.Slice(repoRows, func(i, j int) bool {
		if repoRows[i].Sessions != repoRows[j].Sessions {
			return repoRows[i].Sessions > repoRows[j].Sessions
		}
		if repoRows[i].Runs != repoRows[j].Runs {
			return repoRows[i].Runs > repoRows[j].Runs
		}
		return repoRows[i].Repo < repoRows[j].Repo
	})
	if len(repoRows) > 6 {
		repoRows = repoRows[:6]
	}
	out.Repos = repoRows

	// Tools breakdown.
	toolRows := make([]localDashToolRow, 0, len(toolMap))
	for tn, ta := range toolMap {
		var avgDur int64
		if ta.durCnt > 0 {
			avgDur = ta.durSum / int64(ta.durCnt)
		}
		toolRows = append(toolRows, localDashToolRow{
			Tool:          tn,
			Calls:         ta.calls,
			Runs:          len(ta.runs),
			Errors:        ta.errors,
			ErrorRatePct:  localSharePctInt(ta.errors, ta.calls),
			AvgDurationMS: avgDur,
			AvgDurLabel:   contract.FormatStepDuration(avgDur, false),
		})
	}
	sort.Slice(toolRows, func(i, j int) bool {
		if toolRows[i].Calls != toolRows[j].Calls {
			return toolRows[i].Calls > toolRows[j].Calls
		}
		return toolRows[i].Tool < toolRows[j].Tool
	})
	if len(toolRows) > 8 {
		toolRows = toolRows[:8]
	}
	out.Tools = toolRows

	// Apps breakdown.
	appRows := make([]localDashAppRow, 0, len(appMap))
	for app, aa := range appMap {
		appRows = append(appRows, localDashAppRow{
			App:         app,
			Screenshots: aa.shots,
			Runs:        len(aa.runs),
		})
	}
	sort.Slice(appRows, func(i, j int) bool {
		if appRows[i].Screenshots != appRows[j].Screenshots {
			return appRows[i].Screenshots > appRows[j].Screenshots
		}
		return appRows[i].App < appRows[j].App
	})
	if len(appRows) > 6 {
		appRows = appRows[:6]
	}
	out.Apps = appRows

	return out
}

func isLocalDashErrorStatus(st string) bool {
	s := strings.ToLower(strings.TrimSpace(st))
	return s == "error" || s == "failed" || s == "status_code_error"
}

func classifyLocalDashStatus(r RunRecord) (string, string) {
	if !r.Finalized {
		st := strings.ToLower(strings.TrimSpace(r.Status))
		if st == "waiting_for_user" || st == "waiting" {
			return "waiting_for_user", "Waiting"
		}
		return "running", "Running"
	}
	if r.Killed {
		return "stopped_by_user", "Killed"
	}
	st := strings.ToLower(strings.TrimSpace(r.Outcome))
	if st == "" {
		st = strings.ToLower(strings.TrimSpace(r.Status))
	}
	switch st {
	case "error", "failed", "failure":
		return "error", "Failed"
	case "stopped_by_user", "stopped", "cancelled", "canceled":
		return "stopped_by_user", "Stopped"
	case "quota_exhausted", "quota", "rate_limited":
		return "quota_exhausted", "Quota"
	case "waiting_for_user", "waiting":
		return "waiting_for_user", "Waiting"
	default:
		return "completed", "Completed"
	}
}

func parseLocalDashTime(rfc3339 string, unixNano int64) time.Time {
	if rfc3339 != "" {
		if t, err := time.Parse(time.RFC3339Nano, rfc3339); err == nil {
			return t.UTC()
		}
	}
	if unixNano > 0 {
		return time.Unix(0, unixNano).UTC()
	}
	return time.Time{}
}

func localRunTitle(r RunRecord) string {
	if s := strings.TrimSpace(r.RunName); s != "" {
		return s
	}
	if s := strings.TrimSpace(r.Prompt); s != "" {
		if nl := strings.IndexAny(s, "\r\n"); nl >= 0 {
			s = strings.TrimSpace(s[:nl])
		}
		runes := []rune(s)
		if len(runes) > 90 {
			return string(runes[:89]) + "…"
		}
		return s
	}
	if len(r.ID) >= 8 {
		return "Run " + r.ID[:8]
	}
	return "Run " + r.ID
}

func localCacheHitPct(inTok, cacheTok, totalTok, outTok int64) int {
	denom := inTok + cacheTok
	if denom == 0 && totalTok > outTok {
		denom = totalTok - outTok
	}
	if denom <= 0 || cacheTok <= 0 {
		return 0
	}
	return localSharePct64(cacheTok, denom)
}

func localSharePct64(part, whole int64) int {
	if whole <= 0 || part <= 0 {
		return 0
	}
	p := int(math.Round(float64(part) * 100 / float64(whole)))
	if p > 100 {
		return 100
	}
	return p
}

func localSharePctInt(part, whole int) int {
	return localSharePct64(int64(part), int64(whole))
}

func localPercentile64(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func formatLocalCompactInt64(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 10_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	case n >= 1_000:
		return fmt.Sprintf("%.2fK", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func formatLocalExactInt64(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var out strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		out.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if out.Len() > 0 {
			out.WriteByte(',')
		}
		out.WriteString(s[i : i+3])
	}
	return out.String()
}

func formatLocalRatio(v float64) string {
	if v <= 0 {
		return "0"
	}
	if v >= 10 {
		return fmt.Sprintf("%.0f", v)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.1f", v), "0"), ".")
}

func sortedStringKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func maxIntLocal(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func sanitizeLocalCSVCell(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

func writeLocalDashboardCSV(w http.ResponseWriter, doc localDashboardDocument) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="23step-local-usage-`+doc.Range+`.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"section", "name", "sessions", "runs", "steps", "total_tokens", "input_tokens", "cache_tokens", "output_tokens", "duration_ms", "status_or_meta"})
	f := doc.Focus
	_ = cw.Write([]string{
		"summary", sanitizeLocalCSVCell(doc.RangeLabel),
		strconv.Itoa(f.TotalSessions), strconv.Itoa(f.TotalRuns), strconv.Itoa(f.StepsCount),
		strconv.FormatInt(f.TotalTokens, 10), strconv.FormatInt(f.InputTokens, 10),
		strconv.FormatInt(f.CacheTokens, 10), strconv.FormatInt(f.OutputTokens, 10),
		strconv.FormatInt(f.TotalDurationMS, 10), fmt.Sprintf("%d%% cache hit", f.CacheHitPct),
	})
	for _, m := range f.Models {
		_ = cw.Write([]string{
			"model", sanitizeLocalCSVCell(m.Model),
			strconv.Itoa(m.Sessions), strconv.Itoa(m.Runs), strconv.Itoa(m.Calls),
			strconv.FormatInt(m.TotalTokens, 10), strconv.FormatInt(m.InputTokens, 10),
			strconv.FormatInt(m.CacheTokens, 10), strconv.FormatInt(m.OutputTokens, 10),
			strconv.FormatInt(m.AvgLatencyMS, 10), fmt.Sprintf("%d%% share", m.SharePct),
		})
	}
	for _, h := range f.Harnesses {
		_ = cw.Write([]string{
			"harness", sanitizeLocalCSVCell(h.Name),
			strconv.Itoa(h.Sessions), strconv.Itoa(h.Runs), "",
			strconv.FormatInt(h.TotalTokens, 10), "", "", "",
			strconv.FormatInt(h.TotalDurMS, 10), fmt.Sprintf("%d%% share", h.SharePct),
		})
	}
	for _, s := range f.NotableSessions {
		_ = cw.Write([]string{
			"session", sanitizeLocalCSVCell(s.Title),
			"1", strconv.Itoa(s.RunCount), strconv.Itoa(s.StepsCount),
			strconv.FormatInt(s.TotalTokens, 10), "", "", "",
			strconv.FormatInt(s.DurationMS, 10), sanitizeLocalCSVCell(s.Status),
		})
	}
	for _, r := range f.NotableRuns {
		_ = cw.Write([]string{
			"run", sanitizeLocalCSVCell(r.Title),
			"", "1", strconv.Itoa(r.StepsCount),
			strconv.FormatInt(r.TotalTokens, 10), "", "", "",
			strconv.FormatInt(r.DurationMS, 10), sanitizeLocalCSVCell(r.RunStatus),
		})
	}
	cw.Flush()
}

var localDashFuncs = template.FuncMap{
	"dashHref": func(rng, harness, model, repo string) string {
		return localDashHref(rng, harness, model, repo, "")
	},
	"formatInt": func(n int) string {
		return formatLocalExactInt64(int64(n))
	},
	"plural": func(n int, singular, plural string) string {
		if n == 1 {
			return singular
		}
		return plural
	},
	"eqFold":          strings.EqualFold,
	"stepStatusClass": localStatusClass,
	"stepStatusIcon":  localStatusIcon,
	"showTick": func(idx, total int) bool {
		if total <= 8 || idx == 0 || idx == total-1 {
			return true
		}
		step := total / 6
		if step < 2 {
			step = 2
		}
		return idx%step == 0
	},
}

var localDashboardTmpl = template.Must(template.New("local_dashboard").Funcs(localDashFuncs).Parse(
	strings.Replace(
		strings.Replace(
			strings.Replace(localDashboardHTMLTemplate, "__LOCAL_HEAD__", localHeadLinks, 1),
			"__LOCAL_DASHBOARD_SCRIPT__", viewer.DashboardInlineScript, 1),
		"__LOCAL_RUNS_SCRIPT__", localRunsScript, 1)))

const localDashboardHTMLTemplate = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Dashboard · 23step</title>
__LOCAL_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack dash-main">

<section class="card dash-toolbar">
  <div class="dash-toolbar-top">
    <div class="dash-heading">
      <div class="dash-title-row">
        <h1>Usage Dashboard</h1>
      </div>
      <p class="dash-subtitle muted">Local workspace · {{.RangeLabel}}{{if .Harness}} · {{.Harness}}{{end}}{{if .Model}} · {{.Model}}{{end}}{{if .Repo}} · {{.Repo}}{{end}}</p>
    </div>
    <div class="dash-controls">
      <nav class="seg" aria-label="Time range">
        <a class="seg-btn{{if eq .Range "24h"}} is-on{{end}}" href="{{dashHref "24h" .Harness .Model .Repo}}">24h</a>
        <a class="seg-btn{{if eq .Range "7d"}} is-on{{end}}" href="{{dashHref "7d" .Harness .Model .Repo}}">7d</a>
        <a class="seg-btn{{if eq .Range "30d"}} is-on{{end}}" href="{{dashHref "30d" .Harness .Model .Repo}}">30d</a>
        <a class="seg-btn{{if eq .Range "90d"}} is-on{{end}}" href="{{dashHref "90d" .Harness .Model .Repo}}">90d</a>
        <a class="seg-btn{{if eq .Range "all"}} is-on{{end}}" href="{{dashHref "all" .Harness .Model .Repo}}">All</a>
      </nav>
      <a class="ghost btn btn-sm" href="{{.ExportCSVHref}}">Export CSV</a>
    </div>
  </div>
  {{if or .Harnesses .Models .Repos .HasFilters}}
  <form class="dash-filter-bar" method="GET" action="/app/dashboard">
    {{if ne .Range "30d"}}<input type="hidden" name="range" value="{{.Range}}">{{end}}
    {{if .Harnesses}}
    <label class="dash-picker">
      <span class="ctrl-label">Harness</span>
      <select name="harness" data-autosubmit="1" aria-label="Filter by harness">
        <option value="">All harnesses</option>
        {{range .Harnesses}}<option value="{{.}}"{{if eqFold $.Harness .}} selected{{end}}>{{.}}</option>{{end}}
      </select>
    </label>
    {{end}}
    {{if .Models}}
    <label class="dash-picker">
      <span class="ctrl-label">Model</span>
      <select name="model" data-autosubmit="1" aria-label="Filter by model">
        <option value="">All models</option>
        {{range .Models}}<option value="{{.}}"{{if eqFold $.Model .}} selected{{end}}>{{.}}</option>{{end}}
      </select>
    </label>
    {{end}}
    {{if .Repos}}
    <label class="dash-picker">
      <span class="ctrl-label">Repo</span>
      <select name="repo" data-autosubmit="1" aria-label="Filter by repository">
        <option value="">All repositories</option>
        {{range .Repos}}<option value="{{.}}"{{if eqFold $.Repo .}} selected{{end}}>{{.}}</option>{{end}}
      </select>
    </label>
    {{end}}
    {{if .HasFilters}}<a class="ghost btn btn-sm" href="{{.ClearHref}}">Clear</a>{{end}}
  </form>
  {{end}}
</section>

<section class="usage-kpi-grid usage-kpi-grid-4" aria-label="Volume metrics">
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
    <p class="kpi-sub muted">{{formatInt .Focus.MultiRunSessions}} multi-run · {{formatInt .Focus.SubagentSessions}} with subagents</p>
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

<section class="usage-kpi-grid usage-kpi-grid-2" aria-label="Performance and tooling metrics">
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
        <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill fill-violet" style="width: {{.SharePct}}%"></span></div>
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
        <div class="mini-bar" aria-hidden="true"><span class="mini-bar-fill fill-sky" style="width: {{.SharePct}}%"></span></div>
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
      <p class="muted">Local sessions ranked by token usage &amp; total runtime</p>
    </div>
    <a class="ghost btn btn-xs" href="/app/sessions">All sessions →</a>
  </div>
  <div class="usage-table-wrap">
    <table class="usage-table">
      <thead>
        <tr>
          <th>Session</th>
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
              {{if .RepoLabel}}<span class="chip chip-repo chip-compact" title="Git repository">{{.RepoLabel}}</span>{{end}}
            </div>
          </td>
          <td><span class="chip chip-duration {{stepStatusClass .Status}}">{{stepStatusIcon .Status}}<span>{{.StatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span>{{.DurationLabel}}</span></span></td>
          <td class="mono">{{formatInt .RunCount}}{{if gt .BackgroundCount 0}} <span class="muted">({{.BackgroundCount}} bg)</span>{{end}}</td>
          <td>{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{else}}<span class="muted mono">0</span>{{end}}</td>
          <td>{{if .Model}}<code class="model-pill">{{.Model}}</code>{{else if .Harness}}<span class="badge">{{.Harness}}</span>{{else}}<span class="muted">—</span>{{end}}</td>
          <td class="mono muted">{{formatInt .StepsCount}}</td>
          <td><button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy session URL">Copy URL</button></td>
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
      <p class="muted">Local runs ranked by token usage &amp; duration</p>
    </div>
    <a class="ghost btn btn-xs" href="/app/runs">All runs →</a>
  </div>
  <div class="usage-table-wrap">
    <table class="usage-table">
      <thead>
        <tr>
          <th>Run</th>
          <th>Session</th>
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
              {{if .IsBackground}}<span class="badge badge-violet">{{.BackgroundBadge}}</span>{{end}}
            </div>
          </td>
          <td><a class="muted step-session-trunc" href="{{.SessionHref}}" title="{{.SessionTitle}}">{{.SessionTitle}}</a></td>
          <td><span class="chip chip-duration {{stepStatusClass .RunStatus}}">{{stepStatusIcon .RunStatus}}<span>{{.RunStatusLabel}}</span><span class="dot-sep" aria-hidden="true">·</span><span>{{.DurationLabel}}</span></span></td>
          <td>{{if .TokenSummary}}<span class="chip chip-tokens" title="{{.TokenDetail}}">{{.TokenSummary}}</span>{{else}}<span class="muted mono">0</span>{{end}}</td>
          <td>{{if .Model}}<code class="model-pill">{{.Model}}</code>{{else if .Harness}}<span class="badge">{{.Harness}}</span>{{else}}<span class="muted">—</span>{{end}}</td>
          <td class="mono muted">{{formatInt .StepsCount}}</td>
          <td><button type="button" class="ghost btn btn-2xs copy-url-btn js-copy-url" data-copy-url="{{.Href}}" data-copy-label="Copy URL" title="Copy run URL">Copy URL</button></td>
        </tr>
        {{end}}
      </tbody>
    </table>
  </div>
</section>
{{end}}

</main>
__LOCAL_DASHBOARD_SCRIPT__
__LOCAL_RUNS_SCRIPT__
</body></html>`
