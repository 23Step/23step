package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/watchtower"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
)

type liveSignal struct {
	Kind     string
	RunID    string
	TargetID string
}

type liveQuotaBlock struct {
	Label string
	At    time.Time
}

type liveHub struct {
	mu             sync.Mutex
	closed         bool
	done           chan struct{}
	pgHealthy      atomic.Bool
	subs           map[string]map[chan liveSignal]struct{}
	thinkingLevels map[string]string
	levelOrder     []string
	runEstimates   map[string]liveRunEstimate
	estOrder       []string
	quotaBlocks    map[string]liveQuotaBlock
	extPlugins     map[string]map[string]time.Time
}

func newLiveHub() *liveHub {
	return &liveHub{
		done:           make(chan struct{}),
		subs:           make(map[string]map[chan liveSignal]struct{}),
		thinkingLevels: make(map[string]string),
		runEstimates:   make(map[string]liveRunEstimate),
		quotaBlocks:    make(map[string]liveQuotaBlock),
		extPlugins:     make(map[string]map[string]time.Time),
	}
}

func (h *liveHub) noteExternalPluginActivity(orgID, pluginID string, now time.Time) {
	if h == nil || orgID == "" || pluginID == "" {
		return
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.extPlugins == nil {
		h.extPlugins = make(map[string]map[string]time.Time)
	}
	m := h.extPlugins[orgID]
	if m == nil {
		m = make(map[string]time.Time)
		h.extPlugins[orgID] = m
	}
	m[pid] = now
}

func (h *liveHub) activeExternalPlugins(orgID string, now time.Time) []string {
	if h == nil || orgID == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.extPlugins[orgID]
	if len(m) == 0 {
		return nil
	}
	var out []string
	for pid, at := range m {
		if now.Sub(at) > 20*time.Minute {
			delete(m, pid)
			continue
		}
		out = append(out, pid)
	}
	if len(m) == 0 {
		delete(h.extPlugins, orgID)
	}
	return out
}

func (h *liveHub) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	close(h.done)
}

func (h *liveHub) subscribe(orgID string) (chan liveSignal, func()) {
	ch := make(chan liveSignal, 16)
	if h == nil || orgID == "" {
		return ch, func() {}
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ch, func() {}
	}
	m := h.subs[orgID]
	if m == nil {
		m = make(map[chan liveSignal]struct{})
		h.subs[orgID] = m
	}
	m[ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			if set := h.subs[orgID]; set != nil {
				delete(set, ch)
				if len(set) == 0 {
					delete(h.subs, orgID)
				}
			}
			h.mu.Unlock()
		})
	}
	return ch, unsub
}

func (h *liveHub) notify(orgID, kind, runID string) {
	h.notifyTarget(orgID, kind, runID, "")
}

func (h *liveHub) notifyTarget(orgID, kind, runID, targetID string) {
	if h == nil || orgID == "" {
		return
	}
	sig := liveSignal{Kind: kind, RunID: runID, TargetID: targetID}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	for ch := range h.subs[orgID] {
		select {
		case ch <- sig:
		default:
			// Coalesce when buffer is full; keep explicit screenshot/start/complete/quota/plugin/question/followup signals.
			if kind == "screenshot" || kind == "run_started" || kind == "run_completed" || kind == "quota_exceeded" || kind == "user_question_created" || kind == "user_question_answered" || kind == "followup_created" || kind == "followup_updated" || isPluginLiveKind(kind) {
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- sig:
				default:
				}
			}
		}
	}
}

func (h *liveHub) setThinkingLevel(runID, level string) {
	if h == nil || runID == "" {
		return
	}
	norm := normalizeThinkingLevel(level)
	if norm == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.thinkingLevels[runID]; !exists {
		h.levelOrder = append(h.levelOrder, runID)
		if len(h.levelOrder) > 512 {
			evict := h.levelOrder[0]
			h.levelOrder = h.levelOrder[1:]
			delete(h.thinkingLevels, evict)
		}
	}
	h.thinkingLevels[runID] = norm
}

func (h *liveHub) getThinkingLevel(runID string) string {
	if h == nil || runID == "" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.thinkingLevels[runID]
}

func (h *liveHub) setQuotaBlock(orgID, label string, at time.Time) {
	if h == nil || orgID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.quotaBlocks[orgID] = liveQuotaBlock{Label: cleanOneLine(label, 72), At: at}
}

func (h *liveHub) getQuotaBlock(orgID string, now time.Time) (liveQuotaBlock, bool) {
	if h == nil || orgID == "" {
		return liveQuotaBlock{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	blk, ok := h.quotaBlocks[orgID]
	if !ok {
		return liveQuotaBlock{}, false
	}
	if now.Sub(blk.At) > 10*time.Minute {
		delete(h.quotaBlocks, orgID)
		return liveQuotaBlock{}, false
	}
	return blk, true
}

func (h *liveHub) clearQuotaBlock(orgID string) {
	if h == nil || orgID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.quotaBlocks, orgID)
}

func (s *Server) recordQuotaBlock(orgID, label string) {
	if s == nil || orgID == "" {
		return
	}
	if s.live != nil {
		s.live.setQuotaBlock(orgID, label, time.Now().UTC())
	}
	s.notifyLive(orgID, "quota_exceeded", "")
}

const (
	livePollFallbackInterval  = 5 * time.Second
	livePollSafetyNetInterval = 60 * time.Second
)

func (s *Server) livePollInterval() time.Duration {
	if s != nil && s.accounts != nil && s.accounts.IsPostgres() && s.live != nil && s.live.pgHealthy.Load() {
		return livePollSafetyNetInterval
	}
	return livePollFallbackInterval
}

func (s *Server) applyLocalLiveNotify(orgID, kind, runID, targetID string) {
	if s == nil || orgID == "" {
		return
	}
	if s.runCache != nil {
		s.runCache.invalidateOrgLive(orgID)
		if kind == "run_completed" {
			s.runCache.invalidateProgressCal(orgID)
		}
		if runID != "" {
			if kind == "feedback" {
				s.runCache.invalidateAnnotations(runID)
			} else if kind == "run_completed" || kind == "screenshot" {
				s.runCache.invalidateRun(runID)
			}
		}
	}
	if s.live == nil {
		return
	}
	s.live.notifyTarget(orgID, kind, runID, targetID)
}

func (s *Server) notifyLive(orgID, kind, runID string) {
	s.notifyLiveTarget(orgID, kind, runID, "")
}

func (s *Server) notifyLiveTarget(orgID, kind, runID, targetID string) {
	if s == nil {
		return
	}
	s.applyLocalLiveNotify(orgID, kind, runID, targetID)
	if s.pgNotifyCh != nil && orgID != "" && kind != "" {
		msg := tenant.LiveNotification{
			Source:   s.instanceID,
			OrgID:    orgID,
			Kind:     kind,
			RunID:    runID,
			TargetID: targetID,
		}
		select {
		case s.pgNotifyCh <- msg:
		default:
			// Channel saturated under burst; local instance is already updated and
			// remote replicas will catch up on the next event or safety-net poll.
		}
	}
}

func (s *Server) startPGLiveBridge() {
	if s == nil || s.accounts == nil || !s.accounts.IsPostgres() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.pgListenCancel = cancel
	s.pgNotifyCh = make(chan tenant.LiveNotification, 256)

	s.pgListenWG.Add(2)
	go func() {
		defer s.pgListenWG.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-s.pgNotifyCh:
				pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
				_ = s.accounts.NotifyLive(pctx, msg)
				pcancel()
			}
		}
	}()
	go func() {
		defer s.pgListenWG.Done()
		s.accounts.ListenLive(
			ctx,
			func(msg tenant.LiveNotification) {
				if msg.Source != "" && msg.Source == s.instanceID {
					return
				}
				s.applyLocalLiveNotify(msg.OrgID, msg.Kind, msg.RunID, msg.TargetID)
			},
			func(ok bool) {
				if s.live != nil {
					s.live.pgHealthy.Store(ok)
				}
			},
		)
	}()
}

// LiveShot represents the latest captured screenshot frame for an agent run.
type LiveShot struct {
	Seq      int    `json:"seq"`
	Branch   string `json:"branch,omitempty"`
	ImageURL string `json:"image_url"`
	ThumbURL string `json:"thumb_url,omitempty"`
	FullURL  string `json:"full_url,omitempty"`
	Caption  string `json:"caption,omitempty"`
	Trigger  string `json:"trigger,omitempty"`
	Ts       string `json:"ts,omitempty"`
}

// LiveAgent represents the real-time state of one running or recently finished agent run.
type LiveAgent struct {
	RunID           string    `json:"run_id"`
	ShareID         string    `json:"share_id,omitempty"`
	SessionID       string    `json:"session_id,omitempty"`
	SessionTitle    string    `json:"session_title,omitempty"`
	SessionURL      string    `json:"session_url,omitempty"`
	SessionWebURL   string    `json:"session_web_url,omitempty"`
	PreviousRunID   string    `json:"previous_run_id,omitempty"`
	PreviousStepID  string    `json:"previous_step_id,omitempty"`
	IsBackground    bool      `json:"is_background,omitempty"`
	BackgroundKind  string    `json:"background_kind,omitempty"`
	AgentName       string    `json:"agent_name,omitempty"`
	AgentRole       string    `json:"agent_role,omitempty"`
	Killed          bool      `json:"killed,omitempty"`
	RunURL          string    `json:"run_url,omitempty"`
	StepURL         string    `json:"step_url"`
	WebURL          string    `json:"web_url,omitempty"`
	Label           string    `json:"label"`
	Prompt          string    `json:"prompt,omitempty"`
	Visibility      string    `json:"visibility"`
	IsMine          bool      `json:"is_mine,omitempty"`
	OwnerEmail      string    `json:"owner_email,omitempty"`
	Hostname        string    `json:"hostname,omitempty"`
	Model           string    `json:"model,omitempty"`
	Harness         string    `json:"harness,omitempty"`
	ConversationID  string    `json:"conversation_id,omitempty"`
	Workspace       string    `json:"workspace,omitempty"`
	GitRepo         string                      `json:"git_repo,omitempty"`
	GitBranch       string                      `json:"git_branch,omitempty"`
	CommitReady     bool                        `json:"commit_ready,omitempty"`
	CommitBranch    string                      `json:"commit_branch,omitempty"`
	CommitActions   *contract.CommitActionLinks `json:"commit_actions,omitempty"`
	FollowUp        *contract.FollowUpAction    `json:"followup,omitempty"`
	HarnessID       string                      `json:"harness_id,omitempty"`
	HarnessLabel    string    `json:"harness_label,omitempty"`
	HarnessURL      string    `json:"harness_url,omitempty"`
	HarnessWebURL   string    `json:"harness_web_url,omitempty"`
	HarnessCLI      string    `json:"harness_cli,omitempty"`
	HarnessScope    string    `json:"harness_scope,omitempty"`
	CreatedAt       string    `json:"created_at"`
	CreatedUnixMS   int64     `json:"created_unix_ms"`
	LiveStartMS     int64     `json:"live_start_ms,omitempty"`
	DurationMS      int64     `json:"duration_ms"`
	DurationLabel   string    `json:"duration_label"`
	Running         bool      `json:"running"`
	Finalized       bool      `json:"finalized"`
	Status          string    `json:"status"`
	StatusLabel     string    `json:"status_label"`
	StatusDetail    string    `json:"status_detail,omitempty"`
	Stage           string    `json:"stage"`
	StageLabel      string    `json:"stage_label"`
	StageColor      string    `json:"stage_color"`
	Activity        string    `json:"activity,omitempty"`
	ActivityFull    string    `json:"activity_full,omitempty"`
	WaitingEventID  string    `json:"waiting_event_id,omitempty"`
	ThinkingLevel   string    `json:"thinking_level"`
	ThinkingLabel   string    `json:"thinking_label"`
	Progress        int       `json:"progress"`
	ProgressCeiling int       `json:"progress_ceiling,omitempty"`
	ProgressSource  string    `json:"progress_source,omitempty"`
	ProgressLabel   string    `json:"progress_label,omitempty"`
	ProgressDetail  string    `json:"progress_detail,omitempty"`
	PlanDone        int       `json:"plan_done,omitempty"`
	PlanTotal       int       `json:"plan_total,omitempty"`
	WorkSteps       int       `json:"work_steps,omitempty"`
	ExpectedSteps   int       `json:"expected_steps,omitempty"`
	ExpectedMS      int64     `json:"expected_ms,omitempty"`
	ETASeconds      int       `json:"eta_seconds,omitempty"`
	FrameCount      int       `json:"frame_count"`
	EventCount      int       `json:"event_count"`
	CommandCount    int       `json:"command_count"`
	ErrorCount      int       `json:"error_count"`
	ErrorSummary    string    `json:"error_summary,omitempty"`
	ErrorDetail     string    `json:"error_detail,omitempty"`
	InputTokens     int64     `json:"input_tokens"`
	CacheReadTokens int64     `json:"cache_read_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	TotalTokens     int64     `json:"total_tokens"`
	TokenSummary    string    `json:"token_summary"`
	TokenDetail     string    `json:"token_detail,omitempty"`
	LatestShot      *LiveShot `json:"latest_shot,omitempty"`
	LastLookStatus     string    `json:"lastlook_status,omitempty"`
	LastLookVerdict    string    `json:"lastlook_verdict,omitempty"`
	LastLookURL        string    `json:"lastlook_url,omitempty"`
	LastLookWebURL     string    `json:"lastlook_web_url,omitempty"`
}

// LiveLastLook represents a queued, synthesizing, or recently completed LastLook brief for live widgets.
type LiveLastLook struct {
	SessionID     string `json:"session_id"`
	Title         string `json:"title"`
	Status        string `json:"status"`
	Verdict       string `json:"verdict,omitempty"`
	TLDR          string `json:"tldr,omitempty"`
	LastLookURL      string `json:"lastlook_url"`
	LastLookWebURL   string `json:"lastlook_web_url,omitempty"`
	SessionURL    string `json:"session_url,omitempty"`
	SessionWebURL string `json:"session_web_url,omitempty"`
	Visibility    string `json:"visibility"`
	IsMine        bool   `json:"is_mine,omitempty"`
	OwnerEmail    string `json:"owner_email,omitempty"`
	UpdatedAt     string `json:"updated_at"`
	UpdatedUnixMS int64  `json:"updated_unix_ms"`
}

// LivePluginItem represents a queued, processing, ready, or failed Session Marketplace plugin run for live widgets.
type LivePluginItem struct {
	ID            string `json:"id"`
	PluginID      string `json:"plugin_id"`
	PluginName    string `json:"plugin_name"`
	PluginIcon    string `json:"plugin_icon"`
	UnitLabel     string `json:"unit_label,omitempty"`
	SessionID     string `json:"session_id"`
	Title         string `json:"title"`
	Status        string `json:"status"`
	StatusLabel   string `json:"status_label"`
	StageLabel    string `json:"stage_label"`
	Score         int    `json:"score,omitempty"`
	HasScore      bool   `json:"has_score,omitempty"`
	Verdict       string `json:"verdict,omitempty"`
	Summary       string `json:"summary,omitempty"`
	PluginURL     string `json:"plugin_url"`
	PluginWebURL  string `json:"plugin_web_url,omitempty"`
	SessionURL    string `json:"session_url,omitempty"`
	SessionWebURL string `json:"session_web_url,omitempty"`
	Visibility    string `json:"visibility"`
	IsMine        bool   `json:"is_mine,omitempty"`
	OwnerEmail    string `json:"owner_email,omitempty"`
	UpdatedAt     string `json:"updated_at"`
	UpdatedUnixMS int64  `json:"updated_unix_ms"`
}

// LiveQuota summarizes the organization's active plan and monthly step quota for the live widget.
type LiveQuota struct {
	PlanID        string `json:"plan_id"`
	PlanName      string `json:"plan_name"`
	MonthlyRuns   int    `json:"monthly_runs"`
	MonthlyLimit  int    `json:"monthly_limit"`
	RemainingRuns int    `json:"remaining_runs"`
	MonthlyPct    int    `json:"monthly_pct"`
	SeatLimit     int    `json:"seat_limit"`
	RetentionDays int    `json:"retention_days"`
	NearLimit     bool   `json:"near_limit"`
	LimitReached  bool   `json:"limit_reached"`
	UpgradeURL    string `json:"upgrade_url"`
	BlockedLabel  string `json:"blocked_label,omitempty"`
	BlockedAt     string `json:"blocked_at,omitempty"`
}

type livePayload struct {
	Reason           string           `json:"reason,omitempty"`
	RunID            string           `json:"run_id,omitempty"`
	NotifySquads     *bool            `json:"notify_squads,omitempty"`
	NotifyTeams      *bool            `json:"notify_teams,omitempty"`
	NotifyBackground *bool            `json:"notify_background,omitempty"`
	NotifyPlugins    *bool            `json:"notify_plugins,omitempty"`
	ShowProgressBar         *bool                         `json:"show_progress_bar,omitempty"`
	AskIn23step             *bool                         `json:"ask_in_23step,omitempty"`
	AskIn23stepTimeoutSec   *int                          `json:"ask_in_23step_timeout_sec,omitempty"`
	CommitReady             *bool                         `json:"commit_ready,omitempty"`
	AutoLaunchCommitActions *bool                         `json:"auto_launch_commit_actions,omitempty"`
	Quota                   *LiveQuota                    `json:"quota,omitempty"`
	Agents           []LiveAgent                   `json:"agents"`
	LastLooks        []LiveLastLook                `json:"lastlooks,omitempty"`
	Plugins          []LivePluginItem              `json:"plugins,omitempty"`
	WatchtowerAlerts []watchtower.AlertRecord      `json:"watchtower_alerts,omitempty"`
	UserQuestions    []contract.UserQuestionRecord `json:"user_questions,omitempty"`
	Ts               string                        `json:"ts"`
}

func (s *Server) collectLiveQuota(ctx context.Context, orgID string, now time.Time) *LiveQuota {
	if s == nil || s.accounts == nil || orgID == "" {
		return nil
	}
	org, err := s.cachedOrg(ctx, orgID, now)
	if err != nil {
		return nil
	}
	plan := s.effectivePlan(org)
	monthlyRuns, ok := 0, false
	if s.runCache != nil {
		monthlyRuns, ok = s.runCache.getMonthlyRuns(orgID, now)
	}
	if !ok {
		since := now.UTC().AddDate(0, 0, -31).Format(time.RFC3339)
		var err error
		monthlyRuns, err = s.accounts.CountRunsSince(ctx, orgID, since)
		if err != nil {
			return nil
		}
		if s.runCache != nil {
			s.runCache.putMonthlyRuns(orgID, monthlyRuns, now)
		}
	}
	remaining := -1
	pct := 0
	nearLimit := false
	limitReached := false
	if plan.RunsPerMonth > 0 {
		remaining = plan.RunsPerMonth - monthlyRuns
		if remaining < 0 {
			remaining = 0
		}
		pct = int(math.Round(float64(monthlyRuns) * 100.0 / float64(plan.RunsPerMonth)))
		if pct > 100 {
			pct = 100
		}
		limitReached = monthlyRuns >= plan.RunsPerMonth
		nearLimit = !limitReached && pct >= 80
	}
	retDays, retForever, _ := org.EffectiveDays(now)
	if retForever {
		retDays = 0
	}
	q := &LiveQuota{
		PlanID:        plan.ID,
		PlanName:      plan.Name,
		MonthlyRuns:   monthlyRuns,
		MonthlyLimit:  plan.RunsPerMonth,
		RemainingRuns: remaining,
		MonthlyPct:    pct,
		SeatLimit:     plan.Seats,
		RetentionDays: retDays,
		NearLimit:     nearLimit,
		LimitReached:  limitReached,
		UpgradeURL:    "/app/billing",
	}
	if limitReached && s.live != nil {
		if blk, ok := s.live.getQuotaBlock(orgID, now); ok {
			q.BlockedLabel = blk.Label
			q.BlockedAt = blk.At.UTC().Format(time.RFC3339Nano)
		}
	} else if !limitReached && s.live != nil {
		s.live.clearQuotaBlock(orgID)
	}
	return q
}

func (s *Server) callerNotificationPrefs(ctx context.Context, p tenant.Principal) tenant.NotificationSettings {
	email := strings.ToLower(strings.TrimSpace(p.Email))
	cacheKey := ""
	now := time.Now().UTC()
	if s.runCache != nil && p.OrgID != "" {
		cacheKey = p.OrgID + "\x00" + email + "\x00" + strconv.FormatBool(p.Session)
		if cached, ok := s.runCache.getNotifPrefs(cacheKey, now); ok {
			return cached
		}
	}
	if !p.Session && email == "" && p.OrgID != "" && s.accounts != nil {
		if org, err := s.cachedOrg(ctx, p.OrgID, now); err == nil {
			email = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	if s.accounts == nil {
		return tenant.NotificationSettings{NotifySquads: true, NotifyTeams: true}
	}
	prefs, err := s.accounts.MemberNotifications(ctx, p.OrgID, email)
	if err != nil {
		return tenant.NotificationSettings{NotifySquads: true, NotifyTeams: true}
	}
	if s.runCache != nil && cacheKey != "" {
		s.runCache.putNotifPrefs(p.OrgID, cacheKey, prefs, now)
	}
	return prefs
}

func (s *Server) liveSnapshot(w http.ResponseWriter, r *http.Request) {
	if !s.requireAny(w, r, tenant.ScopeRead) {
		return
	}
	p := s.caller(r)
	if p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	now := time.Now().UTC()
	ctx := r.Context()
	prefs := s.callerNotificationPrefs(ctx, p)
	var (
		agents        []LiveAgent
		agentsErr     error
		plugins       []LivePluginItem
		lastlooks     []LiveLastLook
		byLastLookSid map[string]LiveLastLook
		quota         *LiveQuota
		wtAlerts      []watchtower.AlertRecord
		userQuestions []contract.UserQuestionRecord
	)
	var wg sync.WaitGroup
	wg.Add(5)
	go func() {
		defer wg.Done()
		agents, agentsErr = s.collectLiveAgents(ctx, r, p, prefs.ShowProgressBar)
	}()
	go func() {
		defer wg.Done()
		plugins, lastlooks, byLastLookSid = s.collectLivePluginsCoalesced(ctx, r, p, now)
	}()
	go func() {
		defer wg.Done()
		quota = s.collectLiveQuota(ctx, p.OrgID, now)
	}()
	go func() {
		defer wg.Done()
		wtAlerts = s.collectLiveWatchtowerAlerts(ctx, p.OrgID, now)
	}()
	go func() {
		defer wg.Done()
		userQuestions = s.collectLiveUserQuestions(ctx, p, now)
	}()
	wg.Wait()
	if agentsErr != nil {
		if errors.Is(agentsErr, context.Canceled) || ctx.Err() != nil {
			return
		}
		s.fail(w, agentsErr)
		return
	}
	agents = decorateLiveAgentsWithLastLooks(agents, byLastLookSid)
	agents = decorateLiveAgentsWithUserQuestions(agents, userQuestions)
	ns, nt, nb, np := prefs.NotifySquads, prefs.NotifyTeams, prefs.NotifyBackground, prefs.NotifyPlugins
	var spbPtr *bool
	if prefs.HasShowProgressBar {
		spb := prefs.ShowProgressBar
		spbPtr = &spb
	}
	var askPtr *bool
	if prefs.HasAskIn23step {
		ask := prefs.AskIn23step
		askPtr = &ask
	}
	var askTimeoutPtr *int
	if prefs.HasAskIn23stepTimeoutSec {
		sec := prefs.AskIn23stepTimeoutSec
		askTimeoutPtr = &sec
	}
	var crPtr *bool
	if prefs.HasCommitReady {
		cr := prefs.CommitReady
		crPtr = &cr
	}
	var autoLaunchPtr *bool
	if prefs.HasAutoLaunchCommitActions {
		al := prefs.AutoLaunchCommitActions
		autoLaunchPtr = &al
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, livePayload{
		Reason:                  "snapshot",
		NotifySquads:            &ns,
		NotifyTeams:             &nt,
		NotifyBackground:        &nb,
		NotifyPlugins:           &np,
		ShowProgressBar:         spbPtr,
		AskIn23step:             askPtr,
		AskIn23stepTimeoutSec:   askTimeoutPtr,
		CommitReady:             crPtr,
		AutoLaunchCommitActions: autoLaunchPtr,
		Quota:            quota,
		Agents:           agents,
		LastLooks:        lastlooks,
		Plugins:          plugins,
		WatchtowerAlerts: wtAlerts,
		UserQuestions:    userQuestions,
		Ts:               now.Format(time.RFC3339Nano),
	})
}

const manualCompletedDetail = "Completed manually"

func isManualCompletedOutcome(outcome, detail string) bool {
	return strings.EqualFold(strings.TrimSpace(outcome), contract.StepStatusCompleted) &&
		strings.EqualFold(strings.TrimSpace(detail), manualCompletedDetail)
}

func resolveRunStatusAt(finalized, killed bool, outcome, detail string, events []contract.TraceEvent, maxFrameNS, maxCmdNS int64) (string, string, string) {
	st, lbl, det := contract.ResolveRunStatusAt(finalized, killed, outcome, detail, events, maxFrameNS, maxCmdNS)
	if finalized && !killed && st == contract.StepStatusWaitingForUser && isManualCompletedOutcome(outcome, detail) {
		return contract.StepStatusCompleted, contract.FormatStepStatusLabel(contract.StepStatusCompleted), manualCompletedDetail
	}
	return st, lbl, det
}

func (s *Server) liveSessionMutatePrincipal(w http.ResponseWriter, r *http.Request) (tenant.Principal, bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.Principal{}, false
	}
	if !s.requireAny(w, r, tenant.ScopeWrite) {
		return tenant.Principal{}, false
	}
	p := s.caller(r)
	if p.OrgID == "" || p.UploadRun != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return tenant.Principal{}, false
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site session update is not allowed")
		return tenant.Principal{}, false
	}
	if !p.Session && strings.TrimSpace(p.Email) == "" && s.accounts != nil {
		if org, err := s.accounts.Org(r.Context(), p.OrgID); err == nil {
			p.Email = org.OwnerEmail
		}
	}
	return p, true
}

func (s *Server) completeLiveSession(w http.ResponseWriter, r *http.Request) {
	p, ok := s.liveSessionMutatePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		SessionID string   `json:"session_id"`
		RunIDs    []string `json:"run_ids"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if sid == "" && len(body.RunIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "session_id or run_ids is required")
		return
	}
	ctx := r.Context()
	runs, err := s.accounts.ResolveOwnedSessionRuns(ctx, p, sid, body.RunIDs)
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, tenant.ErrNotFound):
			writeErr(w, http.StatusNotFound, "not found")
		default:
			s.fail(w, err)
		}
		return
	}

	explicit := make(map[string]bool, len(body.RunIDs))
	wantFg := false
	wantBg := false
	for _, rawID := range body.RunIDs {
		rid := strings.TrimSpace(rawID)
		if contract.ValidRunID(rid) {
			explicit[rid] = true
		}
	}
	if len(explicit) > 0 {
		for _, rm := range runs {
			if explicit[rm.ID] {
				if rm.IsBackground {
					wantBg = true
				} else {
					wantFg = true
				}
			}
		}
	}

	var completed []string
	for _, rm := range runs {
		if len(explicit) > 0 && !explicit[rm.ID] {
			if rm.IsBackground && !wantBg {
				continue
			}
			if !rm.IsBackground && !wantFg {
				continue
			}
		}
		needComplete := !rm.Finalized
		if !needComplete && !isManualCompletedOutcome(rm.Outcome, rm.OutcomeDetail) {
			traces, _ := s.accounts.ListTraceEvents(ctx, p.OrgID, rm.ID)
			cmds, _ := s.accounts.ListCommands(ctx, p.OrgID, rm.ID)
			var maxCmdNS int64
			for _, c := range cmds {
				if t, ok := parseRunTime(c.StartedAt); ok {
					if u := t.UnixNano(); u > maxCmdNS {
						maxCmdNS = u
					}
				}
			}
			cTraces := make([]contract.TraceEvent, 0, len(traces))
			for _, te := range traces {
				cTraces = append(cTraces, contract.TraceEvent{
					Kind:     te.Kind,
					Ts:       te.Ts,
					ToolName: te.ToolName,
					Status:   te.Status,
					Text:     te.Text,
					Args:     te.Args,
					Result:   te.Result,
				})
			}
			st, _, _ := resolveRunStatusAt(rm.Finalized, rm.Killed, rm.Outcome, rm.OutcomeDetail, cTraces, 0, maxCmdNS)
			if st == contract.StepStatusWaitingForUser {
				needComplete = true
			}
		}
		if !needComplete {
			continue
		}
		finReq := contract.FinalizeRequest{
			Outcome:     contract.StepStatusCompleted,
			Status:      contract.StepStatusCompleted,
			Reason:      manualCompletedDetail,
			FinalizedAt: rm.FinalizedAt,
		}
		if _, ferr := s.finalizeRunWithMeta(ctx, p, rm.ID, finReq); ferr != nil {
			if errors.Is(ferr, errNotFound) {
				continue
			}
			s.fail(w, ferr)
			return
		}
		completed = append(completed, rm.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"session_id":     sid,
		"completed_runs": len(completed),
		"run_ids":        completed,
	})
}

func (s *Server) backgroundLiveSession(w http.ResponseWriter, r *http.Request) {
	p, ok := s.liveSessionMutatePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		SessionID  string   `json:"session_id"`
		RunIDs     []string `json:"run_ids"`
		Background *bool    `json:"background"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if sid == "" && len(body.RunIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "session_id or run_ids is required")
		return
	}
	wantBg := true
	if body.Background != nil {
		wantBg = *body.Background
	}
	updated, err := s.accounts.SetSessionBackground(r.Context(), p, sid, body.RunIDs, wantBg)
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, tenant.ErrNotFound):
			writeErr(w, http.StatusNotFound, "not found")
		default:
			s.fail(w, err)
		}
		return
	}
	ids := make([]string, 0, len(updated))
	for _, rm := range updated {
		ids = append(ids, rm.ID)
		s.invalidateRunCache(rm.ID)
	}
	if len(ids) > 0 {
		if s.runCache != nil {
			s.runCache.invalidateOrgLive(p.OrgID)
		}
		s.notifyLive(p.OrgID, "run_updated", ids[len(ids)-1])
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"session_id":    sid,
		"is_background": wantBg,
		"updated_runs":  len(ids),
		"run_ids":       ids,
	})
}

func isPluginLiveKind(k string) bool {
	for _, prefix := range []string{
		"lastlook_", "aegis_", "attest_", "lore_", "stride_", "schemawatch_", "testforge_", "debtradar_", "polygraph_", "guidecraft_", "techradar_", "shiplog_", "skilled_",
	} {
		if strings.HasPrefix(k, prefix) {
			rest := k[len(prefix):]
			return rest == "queued" || rest == "processing" || rest == "ready" || rest == "failed" || rest == "comment" || rest == "task" || rest == "updated"
		}
	}
	return false
}

func isPriorityLiveKind(k string) bool {
	if isPluginLiveKind(k) {
		return true
	}
	switch k {
	case "screenshot", "run_started", "run_completed", "quota_exceeded", "watchtower_alert", "watchtower_resolved", "user_question_created", "user_question_answered":
		return true
	default:
		return false
	}
}

func formatPluginStageAndStatus(status, activeVerb, readyNoun string) (stageLabel, statusLabel string) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued":
		return "Queued", activeVerb
	case "processing":
		return activeVerb, activeVerb
	case "failed":
		return "Failed", "Failed"
	default:
		return readyNoun + " ready", readyNoun + " ready"
	}
}

func decorateLiveAgentsWithLastLooks(agents []LiveAgent, byLastLookSid map[string]LiveLastLook) []LiveAgent {
	if len(byLastLookSid) == 0 || len(agents) == 0 {
		return agents
	}
	decorated := make([]LiveAgent, len(agents))
	copy(decorated, agents)
	for i := range decorated {
		csid := effectiveLastLookSessionID(decorated[i].SessionID, decorated[i].RunID)
		if lc, found := byLastLookSid[csid]; found {
			decorated[i].LastLookStatus = lc.Status
			decorated[i].LastLookVerdict = lc.Verdict
			decorated[i].LastLookURL = lc.LastLookURL
			decorated[i].LastLookWebURL = lc.LastLookWebURL
		}
	}
	return decorated
}

func (s *Server) collectLivePlugins(ctx context.Context, r *http.Request, p tenant.Principal, agents []LiveAgent, now time.Time) ([]LivePluginItem, []LiveLastLook, []LiveAgent) {
	plugins, lastlooks, byLastLookSid := s.collectLivePluginsCoalesced(ctx, r, p, now)
	return plugins, lastlooks, decorateLiveAgentsWithLastLooks(agents, byLastLookSid)
}

func (s *Server) collectLivePluginsCoalesced(ctx context.Context, r *http.Request, p tenant.Principal, now time.Time) ([]LivePluginItem, []LiveLastLook, map[string]LiveLastLook) {
	if s == nil || s.accounts == nil || p.OrgID == "" {
		return nil, nil, nil
	}
	appBase := strings.TrimRight(s.appURL, "/")
	if appBase == "" && r != nil {
		appBase = s.base(r)
	}
	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	if !p.Session && callerEmail == "" {
		if org, oerr := s.cachedOrg(ctx, p.OrgID, now); oerr == nil {
			callerEmail = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	isEntAdmin := s.accounts.IsEnterpriseAdmin(ctx, p)
	if s.runCache == nil {
		return s.collectLivePluginsUncached(ctx, p, callerEmail, appBase, isEntAdmin, now)
	}
	seq := s.accounts.PluginWriteSeq()
	cacheKey := p.OrgID + "\x00" + callerEmail + "\x00" + strconv.FormatBool(p.Session) + "\x00" + strconv.FormatBool(isEntAdmin) + "\x00" + appBase
	if plugins, lastlooks, byLastLook, ok := s.runCache.getLivePlugins(cacheKey, seq, now); ok {
		return plugins, lastlooks, byLastLook
	}

	s.runCache.mu.Lock()
	gen := s.runCache.liveGen[p.OrgID]
	if call, busy := s.runCache.livePluginsInflight[cacheKey]; busy && call.gen == gen && call.seq == seq {
		s.runCache.mu.Unlock()
		select {
		case <-call.done:
			var cpPlugins []LivePluginItem
			if len(call.plugins) > 0 {
				cpPlugins = make([]LivePluginItem, len(call.plugins))
				copy(cpPlugins, call.plugins)
			}
			var cpLastLooks []LiveLastLook
			if len(call.lastlooks) > 0 {
				cpLastLooks = make([]LiveLastLook, len(call.lastlooks))
				copy(cpLastLooks, call.lastlooks)
			}
			return cpPlugins, cpLastLooks, call.byLastLookSid
		case <-ctx.Done():
			return nil, nil, nil
		}
	}
	call := &livePluginsInflight{done: make(chan struct{}), gen: gen, seq: seq}
	s.runCache.livePluginsInflight[cacheKey] = call
	s.runCache.mu.Unlock()

	plugins, lastlooks, byLastLook := s.collectLivePluginsUncached(ctx, p, callerEmail, appBase, isEntAdmin, now)
	if ctx.Err() == nil {
		s.runCache.putLivePlugins(p.OrgID, cacheKey, gen, plugins, lastlooks, byLastLook, seq, time.Now().UTC())
	}

	s.runCache.mu.Lock()
	call.plugins = plugins
	call.lastlooks = lastlooks
	call.byLastLookSid = byLastLook
	if s.runCache.livePluginsInflight[cacheKey] == call {
		delete(s.runCache.livePluginsInflight, cacheKey)
	}
	close(call.done)
	s.runCache.mu.Unlock()
	return plugins, lastlooks, byLastLook
}

func (s *Server) collectLivePluginsUncached(ctx context.Context, p tenant.Principal, callerEmail, appBase string, isEntAdmin bool, now time.Time) ([]LivePluginItem, []LiveLastLook, map[string]LiveLastLook) {
	subs, err := s.cachedOrgPluginSubs(ctx, p.OrgID, now)
	activePlugins := make(map[string]bool, len(subs)+2)
	if err == nil {
		for _, sub := range subs {
			if sub.Active(now) {
				activePlugins[strings.ToLower(strings.TrimSpace(sub.PluginID))] = true
			}
		}
	}
	if s.live != nil {
		for _, pid := range s.live.activeExternalPlugins(p.OrgID, now) {
			activePlugins[pid] = true
		}
	}
	if len(activePlugins) == 0 {
		return nil, nil, nil
	}

	sinceNano := now.Add(-15 * time.Minute).UnixNano()
	const perPluginLimit = 16

	allowItem := func(ownerEmail, rawVis string) (isMine bool, vis string, ok bool) {
		isMine = callerEmail != "" && strings.EqualFold(callerEmail, ownerEmail)
		vis = strings.ToLower(strings.TrimSpace(rawVis))
		if vis == "" {
			vis = contract.VisPrivate
		}
		if !isMine && (vis == contract.VisOrg || vis == contract.VisPublic) {
			return false, vis, false
		}
		return isMine, vis, true
	}

	buildURLs := func(pluginID, sid string) (pURL, pWeb, sURL, sWeb string) {
		escSid := url.PathEscape(sid)
		pURL = "/app/marketplace/" + pluginID + "/" + escSid
		sURL = tenant.SessionHrefForID(sid)
		if appBase != "" {
			pWeb = appBase + pURL
			sWeb = appBase + sURL
		}
		return pURL, pWeb, sURL, sWeb
	}

	resolveUpdatedMS := func(updUnix int64, updAt string) int64 {
		ms := updUnix / 1_000_000
		if ms <= 0 {
			if t, ok := parseRunTime(updAt); ok {
				ms = t.UnixMilli()
			}
		}
		return ms
	}

	cleanTitle := func(raw string) string {
		t := strings.TrimSpace(raw)
		if t == "" {
			return "Agent session"
		}
		return t
	}

	var (
		lastlookItems       []LivePluginItem
		lastlooks          []LiveLastLook
		byLastLookSid       map[string]LiveLastLook
		aegisItems       []LivePluginItem
		attestItems      []LivePluginItem
		loreItems        []LivePluginItem
		strideItems      []LivePluginItem
		schemaWatchItems []LivePluginItem
		testForgeItems   []LivePluginItem
		debtRadarItems   []LivePluginItem
		polygraphItems   []LivePluginItem
		guideCraftItems  []LivePluginItem
		shipLogItems     []LivePluginItem
		skilledItems     []LivePluginItem
	)

	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	runPlugin := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			fn()
		}()
	}

	if activePlugins[tenant.PluginLastLook] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentLastLookActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			localBySid := make(map[string]LiveLastLook, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginLastLook, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				title := cleanTitle(d.Title)
				tldr := cleanOneLine(d.TLDR, 140)
				if d.Status == "failed" && tldr == "" {
					tldr = cleanOneLine(d.ErrorMessage, 140)
				}
				lc := LiveLastLook{
					SessionID:     d.SessionID,
					Title:         title,
					Status:        d.Status,
					Verdict:       d.Verdict,
					TLDR:          tldr,
					LastLookURL:      pURL,
					LastLookWebURL:   pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				}
				lastlooks = append(lastlooks, lc)
				localBySid[d.SessionID] = lc
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Synthesizing", "LastLook")
				lastlookItems = append(lastlookItems, LivePluginItem{
					ID:            tenant.PluginLastLook + ":" + d.SessionID,
					PluginID:      tenant.PluginLastLook,
					PluginName:    "LastLook",
					PluginIcon:    "✦",
					UnitLabel:     "lastlook",
					SessionID:     d.SessionID,
					Title:         title,
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Verdict:       d.Verdict,
					Summary:       tldr,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			if len(localBySid) > 0 {
				byLastLookSid = localBySid
			}
		})
	}

	type auditLiveCfg struct {
		id, name, icon, unit, verb, noun string
		dst                              *[]LivePluginItem
	}
	for _, cfg := range []auditLiveCfg{
		{tenant.PluginAegis, "Aegis", "🛡", "scan", "Scanning", "Scan", &aegisItems},
		{tenant.PluginAttest, "Attest", "✓", "attestation", "Auditing", "Attestation", &attestItems},
	} {
		if !activePlugins[cfg.id] {
			continue
		}
		auditCfg := cfg
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentAuditActivity(ctx, p, auditCfg.id, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(auditCfg.id, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, auditCfg.verb, auditCfg.noun)
				sum := cleanOneLine(d.Summary, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            auditCfg.id + ":" + d.SessionID,
					PluginID:      auditCfg.id,
					PluginName:    auditCfg.name,
					PluginIcon:    auditCfg.icon,
					UnitLabel:     auditCfg.unit,
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.Score,
					HasScore:      d.Status == "ready",
					Verdict:       d.Verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			*auditCfg.dst = out
		})
	}

	if activePlugins[tenant.PluginLore] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentLoreActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs("adr", d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Drafting", "ADR")
				verdict := ""
				if d.Status == "ready" {
					verdict = "ADR ready"
				}
				sum := cleanOneLine(d.Summary, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginLore + ":" + d.SessionID,
					PluginID:      tenant.PluginLore,
					PluginName:    "ADR",
					PluginIcon:    "⚖",
					UnitLabel:     "record",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Verdict:       verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			loreItems = out
		})
	}

	if activePlugins[tenant.PluginStride] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentStrideActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginStride, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Auditing", "Audit")
				sum := cleanOneLine(d.TLDR, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginStride + ":" + d.SessionID,
					PluginID:      tenant.PluginStride,
					PluginName:    "Stride",
					PluginIcon:    "⚡",
					UnitLabel:     "audit",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.Score,
					HasScore:      d.Status == "ready",
					Verdict:       d.Verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			strideItems = out
		})
	}

	if activePlugins[tenant.PluginSchemaWatch] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentSchemaWatchActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginSchemaWatch, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Checking", "Check")
				sum := cleanOneLine(d.TLDR, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginSchemaWatch + ":" + d.SessionID,
					PluginID:      tenant.PluginSchemaWatch,
					PluginName:    "SchemaWatch",
					PluginIcon:    "◇",
					UnitLabel:     "check",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.Score,
					HasScore:      d.Status == "ready",
					Verdict:       d.Verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			schemaWatchItems = out
		})
	}

	if activePlugins[tenant.PluginTestForge] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentTestForgeActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginTestForge, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Forging", "Suite")
				sum := cleanOneLine(d.TLDR, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginTestForge + ":" + d.SessionID,
					PluginID:      tenant.PluginTestForge,
					PluginName:    "TestForge",
					PluginIcon:    "🧪",
					UnitLabel:     "suite",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.Score,
					HasScore:      d.Status == "ready",
					Verdict:       d.Verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			testForgeItems = out
		})
	}

	if activePlugins[tenant.PluginDebtRadar] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentDebtRadarActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginDebtRadar, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Scanning", "Scan")
				sum := cleanOneLine(d.TLDR, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginDebtRadar + ":" + d.SessionID,
					PluginID:      tenant.PluginDebtRadar,
					PluginName:    "DebtRadar",
					PluginIcon:    "📡",
					UnitLabel:     "scan",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.Score,
					HasScore:      d.Status == "ready",
					Verdict:       d.Verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			debtRadarItems = out
		})
	}

	if activePlugins[tenant.PluginPolygraph] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentPolygraphActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginPolygraph, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Auditing", "Audit")
				sum := cleanOneLine(d.TLDR, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginPolygraph + ":" + d.SessionID,
					PluginID:      tenant.PluginPolygraph,
					PluginName:    "Polygraph",
					PluginIcon:    "📈",
					UnitLabel:     "audit",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.Score,
					HasScore:      d.Status == "ready",
					Verdict:       d.Verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			polygraphItems = out
		})
	}

	if activePlugins[tenant.PluginGuideCraft] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentGuideCraftActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginGuideCraft, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Crafting", "Guide")
				sum := cleanOneLine(d.Summary, 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginGuideCraft + ":" + d.SessionID,
					PluginID:      tenant.PluginGuideCraft,
					PluginName:    "GuideCraft",
					PluginIcon:    "📖",
					UnitLabel:     "guide",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.ReadinessScore,
					HasScore:      d.Status == "ready" && d.ReadinessScore > 0,
					Verdict:       firstNonBlank(d.Verdict, d.Audience),
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			guideCraftItems = out
		})
	}

	if activePlugins[tenant.PluginShipLog] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentShipLogActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginShipLog, d.SessionID)
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Drafting", "Release")
				verdict := strings.TrimSpace(d.VersionTag)
				if verdict == "" {
					verdict = strings.TrimSpace(d.ChangeKind)
				}
				sum := cleanOneLine(firstNonBlank(d.ReleaseHeadline, d.Summary), 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginShipLog + ":" + d.SessionID,
					PluginID:      tenant.PluginShipLog,
					PluginName:    "ShipLog",
					PluginIcon:    "🚀",
					UnitLabel:     "release",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Verdict:       verdict,
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			shipLogItems = out
		})
	}

	if activePlugins[tenant.PluginSkilled] {
		runPlugin(func() {
			docs, derr := s.accounts.ListRecentSkilledActivity(ctx, p, sinceNano, perPluginLimit)
			if derr != nil || len(docs) == 0 {
				return
			}
			out := make([]LivePluginItem, 0, len(docs))
			for _, d := range docs {
				isMine, vis, ok := allowItem(d.OwnerEmail, d.Visibility)
				if !ok {
					continue
				}
				pURL, pWeb, sURL, sWeb := buildURLs(tenant.PluginSkilled, d.SessionID)
				if strings.HasPrefix(d.SessionID, "skill_") && len(d.SourceSessionIDs) > 0 {
					sURL = "/app/sessions/" + url.PathEscape(d.SourceSessionIDs[0])
					if appBase != "" {
						sWeb = appBase + sURL
					}
				}
				updMS := resolveUpdatedMS(d.UpdatedUnix, d.UpdatedAt)
				stStage, stLabel := formatPluginStageAndStatus(d.Status, "Distilling", "Skill")
				sum := cleanOneLine(firstNonBlank(d.Description, d.Summary), 140)
				if d.Status == "failed" && sum == "" {
					sum = cleanOneLine(d.ErrorMessage, 140)
				}
				out = append(out, LivePluginItem{
					ID:            tenant.PluginSkilled + ":" + d.SessionID,
					PluginID:      tenant.PluginSkilled,
					PluginName:    "Skilled",
					PluginIcon:    "🛠",
					UnitLabel:     "skill",
					SessionID:     d.SessionID,
					Title:         cleanTitle(d.Title),
					Status:        d.Status,
					StatusLabel:   stLabel,
					StageLabel:    stStage,
					Score:         d.QualityScore,
					HasScore:      d.Status == "ready" && d.QualityScore > 0,
					Verdict:       firstNonBlank(d.Verdict, d.SkillName),
					Summary:       sum,
					PluginURL:     pURL,
					PluginWebURL:  pWeb,
					SessionURL:    sURL,
					SessionWebURL: sWeb,
					Visibility:    vis,
					IsMine:        isMine,
					OwnerEmail:    d.OwnerEmail,
					UpdatedAt:     d.UpdatedAt,
					UpdatedUnixMS: updMS,
				})
			}
			skilledItems = out
		})
	}

	wg.Wait()

	total := len(lastlookItems) + len(aegisItems) + len(attestItems) + len(loreItems) +
		len(strideItems) + len(schemaWatchItems) + len(testForgeItems) +
		len(debtRadarItems) + len(polygraphItems) + len(guideCraftItems) + len(shipLogItems) + len(skilledItems)
	plugins := make([]LivePluginItem, 0, total)
	plugins = append(plugins, lastlookItems...)
	plugins = append(plugins, aegisItems...)
	plugins = append(plugins, attestItems...)
	plugins = append(plugins, loreItems...)
	plugins = append(plugins, strideItems...)
	plugins = append(plugins, schemaWatchItems...)
	plugins = append(plugins, testForgeItems...)
	plugins = append(plugins, debtRadarItems...)
	plugins = append(plugins, polygraphItems...)
	plugins = append(plugins, guideCraftItems...)
	plugins = append(plugins, shipLogItems...)
	plugins = append(plugins, skilledItems...)

	if len(plugins) > 1 {
		sort.SliceStable(plugins, func(i, j int) bool {
			if plugins[i].UpdatedUnixMS != plugins[j].UpdatedUnixMS {
				return plugins[i].UpdatedUnixMS > plugins[j].UpdatedUnixMS
			}
			return plugins[i].ID < plugins[j].ID
		})
	}
	return plugins, lastlooks, byLastLookSid
}

func (s *Server) liveEvents(w http.ResponseWriter, r *http.Request) {
	if !s.requireAny(w, r, tenant.ScopeRead) {
		return
	}
	p := s.caller(r)
	if p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.liveSnapshot(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sub, unsub := s.live.subscribe(p.OrgID)
	defer unsub()

	send := func(evName, reason, runID string, agents []LiveAgent, plugins []LivePluginItem, lastlooks []LiveLastLook, prefs tenant.NotificationSettings, quota *LiveQuota, wtAlerts []watchtower.AlertRecord, userQuestions []contract.UserQuestionRecord) (string, error) {
		ns, nt, nb, np := prefs.NotifySquads, prefs.NotifyTeams, prefs.NotifyBackground, prefs.NotifyPlugins
		var spbPtr *bool
		if prefs.HasShowProgressBar {
			spb := prefs.ShowProgressBar
			spbPtr = &spb
		}
		var askPtr *bool
		if prefs.HasAskIn23step {
			ask := prefs.AskIn23step
			askPtr = &ask
		}
		var askTimeoutPtr *int
		if prefs.HasAskIn23stepTimeoutSec {
			sec := prefs.AskIn23stepTimeoutSec
			askTimeoutPtr = &sec
		}
		var crPtr *bool
		if prefs.HasCommitReady {
			cr := prefs.CommitReady
			crPtr = &cr
		}
		var autoLaunchPtr *bool
		if prefs.HasAutoLaunchCommitActions {
			al := prefs.AutoLaunchCommitActions
			autoLaunchPtr = &al
		}
		raw, err := json.Marshal(livePayload{
			Reason:                  reason,
			RunID:                   runID,
			NotifySquads:            &ns,
			NotifyTeams:             &nt,
			NotifyBackground:        &nb,
			NotifyPlugins:           &np,
			ShowProgressBar:         spbPtr,
			AskIn23step:             askPtr,
			AskIn23stepTimeoutSec:   askTimeoutPtr,
			CommitReady:             crPtr,
			AutoLaunchCommitActions: autoLaunchPtr,
			Quota:            quota,
			Agents:           agents,
			LastLooks:        lastlooks,
			Plugins:          plugins,
			WatchtowerAlerts: wtAlerts,
			UserQuestions:    userQuestions,
			Ts:               time.Now().UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			return "", err
		}
		fp := liveStateFingerprint(agents, plugins, prefs, quota, wtAlerts, userQuestions)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evName, raw); err != nil {
			return "", err
		}
		flusher.Flush()
		return fp, nil
	}

	nowInit := time.Now().UTC()
	initPrefs := s.callerNotificationPrefs(r.Context(), p)
	initial, err := s.collectLiveAgents(r.Context(), r, p, initPrefs.ShowProgressBar)
	if err != nil {
		return
	}
	initPlugins, initLastLooks, initial := s.collectLivePlugins(r.Context(), r, p, initial, nowInit)
	initQuota := s.collectLiveQuota(r.Context(), p.OrgID, nowInit)
	initWT := s.collectLiveWatchtowerAlerts(r.Context(), p.OrgID, nowInit)
	initUQ := s.collectLiveUserQuestions(r.Context(), p, nowInit)
	initial = decorateLiveAgentsWithUserQuestions(initial, initUQ)
	lastFP, err := send("snapshot", "snapshot", "", initial, initPlugins, initLastLooks, initPrefs, initQuota, initWT, initUQ)
	if err != nil {
		return
	}

	pollTimer := time.NewTimer(s.livePollInterval())
	defer pollTimer.Stop()
	pingTick := time.NewTicker(15 * time.Second)
	defer pingTick.Stop()

	var doneCh <-chan struct{}
	if s.live != nil {
		doneCh = s.live.done
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-doneCh:
			return
		case sig := <-sub:
			// Briefly coalesce rapid sidecar + frame + trace bursts.
			reason := sig.Kind
			runID := sig.RunID
			coalesce := time.NewTimer(35 * time.Millisecond)
		drain:
			for {
				select {
				case next := <-sub:
					if next.Kind == "quota_exceeded" || (reason != "quota_exceeded" && isPriorityLiveKind(next.Kind)) {
						reason = next.Kind
						if next.RunID != "" {
							runID = next.RunID
						}
					} else if runID == "" && next.RunID != "" {
						runID = next.RunID
					}
				case <-coalesce.C:
					break drain
				case <-r.Context().Done():
					coalesce.Stop()
					return
				case <-doneCh:
					coalesce.Stop()
					return
				}
			}
			nowEv := time.Now().UTC()
			prefs := s.callerNotificationPrefs(r.Context(), p)
			agents, err := s.collectLiveAgents(r.Context(), r, p, prefs.ShowProgressBar)
			if err != nil {
				continue
			}
			plugins, lastlooks, agents := s.collectLivePlugins(r.Context(), r, p, agents, nowEv)
			quota := s.collectLiveQuota(r.Context(), p.OrgID, nowEv)
			wtAlerts := s.collectLiveWatchtowerAlerts(r.Context(), p.OrgID, nowEv)
			userQuestions := s.collectLiveUserQuestions(r.Context(), p, nowEv)
			agents = decorateLiveAgentsWithUserQuestions(agents, userQuestions)
			fp := liveStateFingerprint(agents, plugins, prefs, quota, wtAlerts, userQuestions)
			if fp == lastFP && !isPriorityLiveKind(reason) {
				continue
			}
			lastFP = fp
			if _, err := send("update", reason, runID, agents, plugins, lastlooks, prefs, quota, wtAlerts, userQuestions); err != nil {
				return
			}
		case <-pollTimer.C:
			pollTimer.Reset(s.livePollInterval())
			nowPoll := time.Now().UTC()
			prefs := s.callerNotificationPrefs(r.Context(), p)
			agents, err := s.collectLiveAgents(r.Context(), r, p, prefs.ShowProgressBar)
			if err != nil {
				continue
			}
			plugins, lastlooks, agents := s.collectLivePlugins(r.Context(), r, p, agents, nowPoll)
			quota := s.collectLiveQuota(r.Context(), p.OrgID, nowPoll)
			wtAlerts := s.collectLiveWatchtowerAlerts(r.Context(), p.OrgID, nowPoll)
			userQuestions := s.collectLiveUserQuestions(r.Context(), p, nowPoll)
			agents = decorateLiveAgentsWithUserQuestions(agents, userQuestions)
			fp := liveStateFingerprint(agents, plugins, prefs, quota, wtAlerts, userQuestions)
			if fp == lastFP {
				continue
			}
			lastFP = fp
			if _, err := send("update", "poll", "", agents, plugins, lastlooks, prefs, quota, wtAlerts, userQuestions); err != nil {
				return
			}
		case <-pingTick.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func liveFingerprint(agents []LiveAgent) string {
	var b strings.Builder
	for _, a := range agents {
		shotSeq := 0
		if a.LatestShot != nil {
			shotSeq = a.LatestShot.Seq
		}
		fmt.Fprintf(&b, "%s|%s|%s|%s|%s|%t|%s|%t|%s|%t|%s|%s|%d|%s|%d/%d|%s|%d|%d|%d|%d|%d|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%t|%s\n",
			a.RunID, a.SessionID, a.SessionTitle, a.PreviousRunID, a.Visibility, a.IsMine, a.Hostname, a.IsBackground, a.BackgroundKind,
			a.Finalized, a.Status, a.Stage, a.Progress, a.ProgressSource, a.PlanDone, a.PlanTotal, a.ProgressLabel,
			a.TotalTokens, a.FrameCount, a.EventCount, a.CommandCount, shotSeq, a.Activity, a.ActivityFull, a.Label, a.Prompt, a.LastLookStatus, a.LastLookVerdict,
			a.HarnessID, a.HarnessURL, a.HarnessWebURL, a.HarnessCLI, a.CommitReady, a.CommitBranch)
	}
	return b.String()
}

func liveStateFingerprint(agents []LiveAgent, plugins []LivePluginItem, prefs tenant.NotificationSettings, quota *LiveQuota, wtAlerts []watchtower.AlertRecord, userQuestions []contract.UserQuestionRecord) string {
	qfp := ""
	if quota != nil {
		qfp = fmt.Sprintf("plan=%s|runs=%d/%d|blk=%s", quota.PlanID, quota.MonthlyRuns, quota.MonthlyLimit, quota.BlockedAt)
	}
	var pfp strings.Builder
	for _, p := range plugins {
		fmt.Fprintf(&pfp, "P|%s|%s|%s|%d|%s|%d\n", p.ID, p.Status, p.Verdict, p.Score, p.Summary, p.UpdatedUnixMS)
	}
	for _, a := range wtAlerts {
		fmt.Fprintf(&pfp, "W|%s|%s|%t|%d|%d\n", a.ID, a.Status, a.Acknowledged, a.Downvotes, a.Upvotes)
	}
	for _, q := range userQuestions {
		fmt.Fprintf(&pfp, "Q|%s|%s|%s|%d\n", q.ID, q.Status, q.AnsweredAt, len(q.Answers))
	}
	return fmt.Sprintf("ns=%t|nt=%t|nb=%t|np=%t|spb=%t:%t|ask=%t:%t|askt=%t:%d|cr=%t:%t|al=%t:%t|%s\n%s%s", prefs.NotifySquads, prefs.NotifyTeams, prefs.NotifyBackground, prefs.NotifyPlugins, prefs.HasShowProgressBar, prefs.ShowProgressBar, prefs.HasAskIn23step, prefs.AskIn23step, prefs.HasAskIn23stepTimeoutSec, prefs.AskIn23stepTimeoutSec, prefs.HasCommitReady, prefs.CommitReady, prefs.HasAutoLaunchCommitActions, prefs.AutoLaunchCommitActions, qfp, pfp.String(), liveFingerprint(agents))
}

func (s *Server) liveRunIsMine(ctx context.Context, p tenant.Principal, run tenant.RunMeta, now time.Time) bool {
	callerEmail := strings.TrimSpace(p.Email)
	if !p.Session && callerEmail == "" && p.OrgID != "" && s != nil && s.accounts != nil {
		if org, err := s.cachedOrg(ctx, p.OrgID, now); err == nil {
			callerEmail = strings.TrimSpace(org.OwnerEmail)
		}
	}
	if callerEmail != "" && strings.EqualFold(callerEmail, strings.TrimSpace(run.OwnerEmail)) {
		return true
	}
	return !p.Session && strings.TrimSpace(run.OwnerEmail) == ""
}

func (s *Server) collectLiveAgents(ctx context.Context, r *http.Request, p tenant.Principal, useAccurateProgress bool) ([]LiveAgent, error) {
	return s.collectLiveAgentsCoalesced(ctx, r, p, useAccurateProgress)
}

func (s *Server) buildLiveAgent(ctx context.Context, r *http.Request, p tenant.Principal, run tenant.RunMeta, now time.Time, useAccurateProgress bool) LiveAgent {
	label := strings.TrimSpace(run.Name)
	if label == "" {
		label = contract.PromptTitle(run.Prompt)
	}
	if label == "" {
		label = "Agent run"
	}

	stepURL := "/app/runs/" + run.ID
	webURL := ""
	appBase := strings.TrimRight(s.appURL, "/")
	if appBase == "" && r != nil {
		appBase = s.base(r)
	}
	if contract.ValidShareID(run.ShareID) {
		stepURL = "/s/" + run.ShareID
		if appBase != "" {
			webURL = appBase + "/s/" + run.ShareID
		}
	} else if appBase != "" {
		webURL = appBase + "/app/runs/" + run.ID
	}
	orgID := p.OrgID

	var finalizedAt, outcome, outcomeDetail string
	var storedFrames []contract.StoredFrame
	if run.Finalized {
		if raw, err := s.store.GetBytes(ctx, contract.ManifestKey(run.ID)); err == nil {
			var man contract.Manifest
			if json.Unmarshal(raw, &man) == nil {
				finalizedAt = man.FinalizedAt
				outcome = man.Outcome
				outcomeDetail = man.OutcomeDetail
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
	var traces []tenant.TraceEvent
	if run.EventCount > 0 {
		traces, _ = s.accounts.ListTraceEvents(ctx, orgID, run.ID)
	}
	prompt := strings.TrimSpace(run.Prompt)
	if prompt == "" {
		for _, ev := range traces {
			if ev.Kind == "user_prompt" && strings.TrimSpace(ev.Text) != "" {
				prompt = strings.TrimSpace(ev.Text)
				break
			}
		}
	}
	if strings.TrimSpace(run.Name) == "" && strings.TrimSpace(run.Prompt) == "" && prompt != "" {
		if t := contract.PromptTitle(prompt); t != "" {
			label = t
		}
	}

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
	spans := make([]contract.EntrySpan, 0, len(storedFrames)+len(cmds)+len(traces))
	for _, f := range storedFrames {
		if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok {
			spans = append(spans, sp)
			if u := sp.Start.UnixNano(); u > maxFrameNS {
				maxFrameNS = u
			}
		}
	}
	for _, c := range cmds {
		dur := int64(0)
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		if sp, ok := contract.EntrySpanFromTS(c.StartedAt, dur); ok {
			spans = append(spans, sp)
			if u := sp.Start.UnixNano(); u > maxCmdNS {
				maxCmdNS = u
			}
		}
	}
	for _, ev := range traces {
		if sp, ok := contract.EntrySpanFromTS(ev.Ts, ev.DurationMS); ok {
			spans = append(spans, sp)
		}
	}
	stepStatus, stepStatusLabel, stepStatusDetail := resolveRunStatusAt(run.Finalized, run.Killed, outcome, outcomeDetail, traceForStatus, maxFrameNS, maxCmdNS)
	durationMS, liveStartMS := contract.ComputeStepTiming(run.CreatedAt, run.Finalized, finalizedAt, spans, now)
	durLabel := contract.FormatStepDuration(durationMS, !run.Finalized)

	createdUnixMS := run.CreatedUnix * 1000
	if createdAt, ok := parseRunTime(run.CreatedAt); ok {
		createdUnixMS = createdAt.UnixMilli()
	}
	totalTokens := contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens)
	tokenSummary := contract.FormatTokenSummary(totalTokens)
	if tokenSummary == "" {
		tokenSummary = "0 tokens"
	}
	tokenDetail := contract.FormatTokenBreakdown(run.InputTokens, run.CacheReadTokens, run.OutputTokens, totalTokens)
	if tokenDetail == "" {
		tokenDetail = "0 tokens recorded so far"
	}

	host := run.Hostname
	model := run.Model
	harness := run.Harness
	thoughtCount := 0
	thoughtRunes := 0
	toolCount := 0
	toolErrs := 0
	otherTraceErrs := 0
	hasResponse := false
	for _, ev := range traces {
		if ev.Model != "" {
			model = ev.Model
		}
		if ev.Harness != "" {
			harness = ev.Harness
		}
		if host == "" && ev.Hostname != "" {
			host = ev.Hostname
		}
		if contract.IsTraceErrorStatus(ev.Status) {
			if ev.Kind == "tool_call" || ev.Kind == "tool_result" {
				toolErrs++
			} else {
				otherTraceErrs++
			}
		}
		switch ev.Kind {
		case "thought":
			thoughtCount++
			thoughtRunes += len([]rune(ev.Text))
		case "tool_call", "tool_result":
			toolCount++
		case "assistant_response":
			hasResponse = true
		}
	}
	failedCmds := 0
	for _, c := range cmds {
		if c.ExitCode != nil && *c.ExitCode != 0 {
			failedCmds++
		}
	}
	errorCount, _, _, _ := contract.ResolveStepErrorCounts(toolErrs, failedCmds, otherTraceErrs, stepStatus)
	errorSummary := contract.FormatErrorCount(errorCount)
	errorDetail := contract.FormatErrorBreakdown(toolErrs, failedCmds, otherTraceErrs, stepStatus)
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

	explicitLevel := ""
	if s.live != nil {
		explicitLevel = s.live.getThinkingLevel(run.ID)
	}
	thinkingLevel, thinkingLabel := resolveThinkingLevel(explicitLevel, model, thoughtCount, thoughtRunes, run.OutputTokens)

	frameCount := run.FrameCount
	if len(storedFrames) > frameCount {
		frameCount = len(storedFrames)
	}

	shot := s.latestReadyShot(ctx, run.ID, run.ShareID, p.Session, storedFrames)
	stage, stageLabel, _, activity, activityFull := classifyLiveStage(run, stepStatus, traces, cmds, storedFrames, shot)
	waitingEventID := ""
	if stage == contract.StepStatusWaitingForUser || stepStatus == contract.StepStatusWaitingForUser {
		waitingEventID = extractLiveWaitingEventID(traces)
	}
	logicalTools, editCnt, verifyCnt, lastVerPass, lastActFail, planProg, actSincePlan, aiSig, hasAISig, actSinceEst := summarizeTracesAndCommandsForProgress(traces, cmds)
	var hubEst liveRunEstimate
	var hasHubEst bool
	if s.live != nil {
		hubEst, hasHubEst = s.live.getRunEstimate(run.ID)
	}
	var calSamples []tenant.ProgressSample
	if !run.Finalized {
		calSamples = s.loadProgressCalibration(ctx, orgID, now)
	}
	progEst := computeLiveProgress(progressInput{
		Finalized:        run.Finalized,
		IsBackground:     run.IsBackground,
		Stage:            stage,
		ThinkingLevel:    thinkingLevel,
		Model:            model,
		Harness:          harness,
		Prompt:           prompt,
		LatestNote:       run.Description,
		DurationMS:       durationMS,
		ThoughtCount:     thoughtCount,
		LogicalToolCount: logicalTools,
		CommandCount:     len(cmds),
		FrameCount:       frameCount,
		OutputTokens:     run.OutputTokens,
		EditCount:        editCnt,
		VerifyCount:      verifyCnt,
		LastVerifyPassed: lastVerPass,
		LastActionFailed: lastActFail,
		HasResponse:      hasResponse,
		PlanTotal:        planProg.Total,
		PlanDone:         planProg.Done,
		PlanActive:       planProg.Active,
		PlanStepTitle:    planProg.ActiveTitle,
		ActionsSincePlan: actSincePlan,
		HasAIEstimate:    hasAISig,
		AIEstimatePct:    aiSig.Pct,
		AIEstimatedSteps: aiSig.EstimatedSteps,
		AIEstimatedSecs:  aiSig.EstimatedSeconds,
		ActionsSinceEst:  actSinceEst,
		HubEstimate:        hubEst,
		HasHubEstimate:     hasHubEst,
		DisableAIEstimates: !useAccurateProgress,
		Calibration:        calSamples,
	})

	vis := run.Visibility
	if vis == "" {
		vis = contract.VisPrivate
	}
	isMine := s.liveRunIsMine(ctx, p, run, now)
	harnessLink := resolveLiveHarnessLink(harness, run.SessionID, run.ConversationID, run.Workspace, isMine)
	wsOut := ""
	if isMine {
		wsOut = cleanLocalWorkspacePath(run.Workspace)
	}
	effSessID := tenant.EffectiveSessionID(run)
	sessURL := "/app/sessions/" + url.PathEscape(effSessID)
	sessWebURL := ""
	if appBase != "" {
		sessWebURL = appBase + sessURL
	}

	return LiveAgent{
		RunID:           run.ID,
		ShareID:         run.ShareID,
		SessionID:       run.SessionID,
		SessionTitle:    run.SessionTitle,
		SessionURL:      sessURL,
		SessionWebURL:   sessWebURL,
		PreviousRunID:   run.PreviousRunID,
		PreviousStepID:  run.PreviousRunID,
		IsBackground:    run.IsBackground,
		BackgroundKind:  run.BackgroundKind,
		AgentName:       run.AgentName,
		AgentRole:       run.AgentRole,
		Killed:          run.Killed,
		RunURL:          stepURL,
		StepURL:         stepURL,
		WebURL:          webURL,
		Label:           label,
		Prompt:          prompt,
		Visibility:      vis,
		IsMine:          isMine,
		OwnerEmail:      run.OwnerEmail,
		Hostname:        host,
		Model:           model,
		Harness:         harness,
		ConversationID:  run.ConversationID,
		Workspace:       wsOut,
		GitRepo:         run.GitRepo,
		GitBranch:       run.GitBranch,
		HarnessID:       harnessLink.ID,
		HarnessLabel:    harnessLink.Label,
		HarnessURL:      harnessLink.URL,
		HarnessWebURL:   harnessLink.WebURL,
		HarnessCLI:      harnessLink.CLI,
		HarnessScope:    harnessLink.Scope,
		CreatedAt:       run.CreatedAt,
		CreatedUnixMS:   createdUnixMS,
		LiveStartMS:     liveStartMS,
		DurationMS:      durationMS,
		DurationLabel:   durLabel,
		Running:         !run.Finalized,
		Finalized:       run.Finalized,
		Status:          stepStatus,
		StatusLabel:     stepStatusLabel,
		StatusDetail:    stepStatusDetail,
		Stage:           stage,
		StageLabel:      stageLabel,
		StageColor:      resolveLiveDotColor(stage, stepStatus, run.Finalized, progEst.Progress),
		Activity:        activity,
		ActivityFull:    activityFull,
		WaitingEventID:  waitingEventID,
		ThinkingLevel:   thinkingLevel,
		ThinkingLabel:   thinkingLabel,
		Progress:        progEst.Progress,
		ProgressCeiling: progEst.ProgressCeiling,
		ProgressSource:  progEst.Source,
		ProgressLabel:   progEst.Label,
		ProgressDetail:  progEst.Detail,
		PlanDone:        progEst.PlanDone,
		PlanTotal:       progEst.PlanTotal,
		WorkSteps:       progEst.WorkSteps,
		ExpectedSteps:   progEst.ExpectedSteps,
		ExpectedMS:      progEst.ExpectedMS,
		ETASeconds:      progEst.ETASeconds,
		FrameCount:      frameCount,
		EventCount:      len(traces),
		CommandCount:    len(cmds),
		ErrorCount:      errorCount,
		ErrorSummary:    errorSummary,
		ErrorDetail:     errorDetail,
		InputTokens:     run.InputTokens,
		CacheReadTokens: run.CacheReadTokens,
		OutputTokens:    run.OutputTokens,
		TotalTokens:     totalTokens,
		TokenSummary:    tokenSummary,
		TokenDetail:     tokenDetail,
		LatestShot:      shot,
	}
}

func (s *Server) latestReadyShot(ctx context.Context, runID, shareID string, useShareURLs bool, frames []contract.StoredFrame) *LiveShot {
	if len(frames) == 0 {
		return nil
	}
	// Scan from newest seq/received frame backward for the latest frame with uploaded thumbnail/image bytes.
	checked := 0
	for i := len(frames) - 1; i >= 0 && checked < 6; i-- {
		f := frames[i]
		checked++
		if !s.frameReadyResolved(ctx, runID, f.Branch, f.Seq) {
			continue
		}
		branchQuery := ""
		if b := contract.NormalizeBranch(f.Branch); b != "" && b != "main" {
			branchQuery = "?branch=" + url.QueryEscape(b)
		}
		thumbURL := "/runs/" + runID + "/thumb/" + strconv.Itoa(f.Seq) + branchQuery
		fullURL := "/runs/" + runID + "/frames/" + strconv.Itoa(f.Seq) + branchQuery
		if useShareURLs && contract.ValidShareID(shareID) {
			shareThumbURL := "/s/" + shareID + "/thumb/" + strconv.Itoa(f.Seq)
			fullShareURL := "/s/" + shareID + "/frames/" + strconv.Itoa(f.Seq)
			if branchQuery != "" {
				shareThumbURL += branchQuery
				fullShareURL += branchQuery
			}
			thumbURL = shareThumbURL
			fullURL = fullShareURL
		}
		caption := shotCaption(f)
		return &LiveShot{
			Seq:      f.Seq,
			Branch:   f.Branch,
			ImageURL: thumbURL,
			ThumbURL: thumbURL,
			FullURL:  fullURL,
			Caption:  caption,
			Trigger:  f.Trigger,
			Ts:       f.Ts,
		}
	}
	return nil
}

func (s *Server) getRunThumb(w http.ResponseWriter, r *http.Request) {
	if !s.requireAny(w, r, tenant.ScopeRead) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) || !s.runVisible(r, id) {
		http.NotFound(w, r)
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		http.NotFound(w, r)
		return
	}
	body, mimeType, err := s.ensureFrameThumb(r.Context(), id, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if mimeType == "" {
		mimeType = contract.ThumbContentType
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(body)
}

func (s *Server) getRunTile(w http.ResponseWriter, r *http.Request) {
	if !s.requireAny(w, r, tenant.ScopeRead) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) || !s.runVisible(r, id) {
		http.NotFound(w, r)
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		http.NotFound(w, r)
		return
	}
	width := preview.TileW
	if r.URL.Query().Get("w") == "720" {
		width = preview.TileW2
	}
	body, mimeType, err := s.ensureTile(r.Context(), id, r.URL.Query().Get("branch"), seq, width)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if mimeType == "" {
		mimeType = "image/jpeg"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private")
	_, _ = w.Write(body)
}

func (s *Server) stepLiveEvents(w http.ResponseWriter, r *http.Request) {
	share, viewerEmail, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	orgID := tenant.SeedOrgID
	if storedRun, err := s.cachedStoredRun(r.Context(), share.RunID); err == nil && storedRun.OrgID != "" {
		orgID = storedRun.OrgID
	}
	p := tenant.Principal{OrgID: orgID, Email: viewerEmail, Session: true}
	appBase := strings.TrimRight(s.appURL, "/")
	if appBase == "" {
		appBase = s.base(r)
	}
	loadOne := func() ([]LiveAgent, error) {
		meta, err := s.accounts.GetRun(r.Context(), p, share.RunID)
		if err != nil {
			return nil, err
		}
		if meta.ShareID == "" {
			meta.ShareID = share.ShareID
		}
		var sum *tenant.RunListSummary
		if sums, serr := s.accounts.BatchRunSummaries(r.Context(), orgID, []string{share.RunID}); serr == nil {
			sum = sums[share.RunID]
		}
		useAccurate := false
		if strings.TrimSpace(p.Email) != "" {
			useAccurate = s.callerNotificationPrefs(r.Context(), p).ShowProgressBar
		}
		return []LiveAgent{s.buildLiveAgentFromSummary(r.Context(), p, appBase, meta, sum, time.Now().UTC(), useAccurate)}, nil
	}

	wantDelta := r.URL.Query().Get("delta") == "1"
	sentFC, _ := strconv.Atoi(r.URL.Query().Get("fc"))
	sentCC, _ := strconv.Atoi(r.URL.Query().Get("cc"))
	sentEC, _ := strconv.Atoi(r.URL.Query().Get("ec"))
	sentPdig := strings.TrimSpace(r.URL.Query().Get("pdig"))
	lastDocSig := ""

	sendStepDeltaOrDoc := func(initial bool) error {
		if !wantDelta {
			return nil
		}
		doc, derr := s.stepDocumentWithoutSheets(r, share, viewerEmail)
		if derr != nil {
			return nil
		}
		fullPdig, _ := contract.StepPrefixDigest(doc, len(doc.Frames), len(doc.Commands), len(doc.Events))
		docSig := fmt.Sprintf("%s|%t|%d|%d|%s|%s|%s", fullPdig, doc.Finalized, len(doc.Comments), len(doc.Session), doc.StepStatus, doc.NextStepID, doc.Prompt)
		if initial && sentPdig != "" && len(doc.Frames) == sentFC && len(doc.Commands) == sentCC && len(doc.Events) == sentEC && fullPdig == sentPdig && !doc.Finalized {
			lastDocSig = docSig
			return nil
		}
		if !initial && docSig == lastDocSig {
			return nil
		}
		evName := "step_doc"
		var payload any = doc
		if sentPdig != "" {
			if prefixPdig, pok := contract.StepPrefixDigest(doc, sentFC, sentCC, sentEC); pok && prefixPdig == sentPdig {
				evName = "step_delta"
				payload = contract.BuildStepDelta(doc, sentFC, sentCC, sentEC)
			}
		}
		raw, merr := json.Marshal(payload)
		if merr != nil {
			return merr
		}
		if _, werr := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evName, raw); werr != nil {
			return werr
		}
		flusher.Flush()
		sentFC = len(doc.Frames)
		sentCC = len(doc.Commands)
		sentEC = len(doc.Events)
		sentPdig = fullPdig
		lastDocSig = docSig
		return nil
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sub, unsub := s.live.subscribe(orgID)
	defer unsub()

	send := func(evName, reason string, agents []LiveAgent) (string, error) {
		raw, err := json.Marshal(livePayload{
			Reason: reason,
			RunID:  share.RunID,
			Agents: agents,
			Ts:     time.Now().UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			return "", err
		}
		fp := liveFingerprint(agents)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evName, raw); err != nil {
			return "", err
		}
		flusher.Flush()
		return fp, nil
	}

	initAgents, err := loadOne()
	if err != nil {
		return
	}
	lastFP, err := send("snapshot", "snapshot", initAgents)
	if err != nil {
		return
	}
	if err := sendStepDeltaOrDoc(true); err != nil {
		return
	}

	pollTimer := time.NewTimer(s.livePollInterval())
	defer pollTimer.Stop()
	pingTick := time.NewTicker(15 * time.Second)
	defer pingTick.Stop()

	var doneCh <-chan struct{}
	if s.live != nil {
		doneCh = s.live.done
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-doneCh:
			return
		case sig := <-sub:
			if sig.RunID != "" && sig.RunID != share.RunID {
				continue
			}
			time.Sleep(35 * time.Millisecond)
			agents, err := loadOne()
			if err != nil {
				continue
			}
			fp := liveFingerprint(agents)
			if fp == lastFP && sig.Kind != "screenshot" && sig.Kind != "run_completed" && sig.Kind != "feedback" {
				continue
			}
			lastFP = fp
			if _, err := send("update", sig.Kind, agents); err != nil {
				return
			}
			if err := sendStepDeltaOrDoc(false); err != nil {
				return
			}
		case <-pollTimer.C:
			pollTimer.Reset(s.livePollInterval())
			agents, err := loadOne()
			if err != nil {
				continue
			}
			fp := liveFingerprint(agents)
			if fp == lastFP {
				if wantDelta {
					if err := sendStepDeltaOrDoc(false); err != nil {
						return
					}
				}
				continue
			}
			lastFP = fp
			if _, err := send("update", "poll", agents); err != nil {
				return
			}
			if err := sendStepDeltaOrDoc(false); err != nil {
				return
			}
		case <-pingTick.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func shotCaption(f contract.StoredFrame) string {
	if d := cleanOneLine(f.Description, 96); d != "" {
		return d
	}
	if f.Artifact != nil && strings.TrimSpace(f.Artifact.Name) != "" {
		return cleanOneLine("Artifact · "+f.Artifact.Name, 96)
	}
	parts := make([]string, 0, 2)
	if app := strings.TrimSpace(f.App); app != "" {
		parts = append(parts, app)
	}
	if title := strings.TrimSpace(f.WindowTitle); title != "" && !strings.EqualFold(title, f.App) {
		parts = append(parts, title)
	} else if u := strings.TrimSpace(f.URL); u != "" {
		parts = append(parts, u)
	}
	if len(parts) > 0 {
		return cleanOneLine(strings.Join(parts, " · "), 96)
	}
	switch f.Trigger {
	case contract.TriggerClick:
		return "Clicked on screen"
	case contract.TriggerKey:
		return "Typed input"
	default:
		return "Captured screenshot"
	}
}

func normalizeThinkingLevel(raw string) string {
	return contract.NormalizeThinkingLevel(raw)
}

func resolveThinkingLevel(explicit, model string, thoughtCount, thoughtRunes int, outTokens int64) (level, label string) {
	return contract.ResolveThinkingLevel(explicit, model, thoughtCount, thoughtRunes, outTokens)
}

func formatThinkingLabel(level string) string {
	return contract.FormatThinkingLabel(level)
}

func liveProgressDotColor(pct int) string {
	if pct >= 100 {
		return "#38bdf8"
	}
	return "#34d399"
}

func resolveLiveDotColor(stage, stepStatus string, finalized bool, progress int) string {
	st := strings.ToLower(strings.TrimSpace(stepStatus))
	sg := strings.ToLower(strings.TrimSpace(stage))
	if st == contract.StepStatusWaitingForUser || sg == "waiting_for_user" || st == "waiting_for_question" || sg == "waiting_for_question" {
		return "#ef4444"
	}
	if st == contract.StepStatusError || st == "failed" || st == contract.StepStatusQuotaExceeded || sg == "error" || sg == "failed" || sg == "quota" {
		return "#f87171"
	}
	if finalized {
		return "#38bdf8"
	}
	if sg == "starting" {
		return "#facc15"
	}
	// Never return blue (#38bdf8) for an unfinalized run even if progress >= 100.
	if progress >= 100 {
		return "#34d399"
	}
	return liveProgressDotColor(progress)
}

func extractLiveWaitingEventID(traces []tenant.TraceEvent) string {
	for i := len(traces) - 1; i >= 0; i-- {
		ev := traces[i]
		if ev.Kind == "session" && !contract.IsWaitingForUserStatus(ev.Status) {
			continue
		}
		if contract.IsWaitingForUserEvent(contract.TraceEvent{
			Kind:     ev.Kind,
			ToolName: ev.ToolName,
			Status:   ev.Status,
		}) {
			return strings.TrimSpace(ev.ID)
		}
		break
	}
	return ""
}

func classifyLiveStage(run tenant.RunMeta, stepStatus string, traces []tenant.TraceEvent, cmds []tenant.Command, frames []contract.StoredFrame, shot *LiveShot) (stage, label, color, activity, activityFull string) {
	extractQuestion := func() string {
		for i := len(traces) - 1; i >= 0; i-- {
			ev := traces[i]
			if ev.Kind == "session" && !contract.IsWaitingForUserStatus(ev.Status) {
				continue
			}
			if contract.IsWaitingForUserEvent(contract.TraceEvent{
				Kind:     ev.Kind,
				ToolName: ev.ToolName,
				Status:   ev.Status,
			}) {
				if q := contract.ExtractAskUserQuestionSummary(ev.Args, ev.Text); q != "" {
					return q
				}
			}
			break
		}
		return ""
	}
	if run.Finalized {
		switch stepStatus {
		case contract.StepStatusWaitingForUser:
			qAct := firstNonBlank(extractQuestion(), run.Prompt)
			if qAct == "" {
				qAct = "Waiting for your answer"
			}
			s, f := liveActivityPair(qAct, 88)
			return "waiting_for_user", "Waiting for user", "#ef4444", s, f
		case contract.StepStatusQuotaExceeded:
			return "quota", contract.FormatStepStatusLabel(stepStatus), "#f87171", cleanOneLine(run.Prompt, 88), ""
		case contract.StepStatusError:
			return "error", contract.FormatStepStatusLabel(stepStatus), "#f87171", cleanOneLine(run.Prompt, 88), ""
		case contract.StepStatusStoppedByUser:
			return "stopped", "Stopped", "#38bdf8", cleanOneLine(run.Prompt, 88), ""
		case contract.StepStatusInactive:
			return "stopped", "Inactive", "#38bdf8", cleanOneLine(run.Prompt, 88), ""
		default:
			act := ""
			if shot != nil && shot.Caption != "" {
				act = shot.Caption
			}
			return "completed", "Completed", "#38bdf8", act, ""
		}
	}
	if stepStatus == contract.StepStatusWaitingForUser {
		qAct := extractQuestion()
		if qAct == "" {
			qAct = "Waiting for your answer"
		}
		s, f := liveActivityPair(qAct, 88)
		return "waiting_for_user", "Waiting for user", "#ef4444", s, f
	}

	type timedItem struct {
		ns      int64
		kind    string
		summary string
		detail  string
		full    string
	}
	var latest timedItem

	consider := func(ns int64, kind, summary, detail, full string) {
		if ns >= latest.ns {
			latest = timedItem{ns: ns, kind: kind, summary: summary, detail: detail, full: full}
		}
	}

	for i, f := range frames {
		ns := parseTimeNano(f.Ts)
		if ns == 0 {
			ns = parseTimeNano(f.ReceivedAt)
		}
		if ns == 0 {
			ns = int64(i + 1)
		}
		capStr := shotCaption(f)
		consider(ns, "frame", "Capturing screen", capStr, "")
	}
	for i, c := range cmds {
		ns := parseTimeNano(c.StartedAt)
		if ns == 0 {
			ns = int64(1000 + i)
		}
		rawCmd := strings.TrimSpace(c.Command)
		if rawCmd != "" {
			rawCmd = "$ " + rawCmd
		} else {
			rawCmd = "$"
		}
		s, full := liveActivityPair(rawCmd, 88)
		consider(ns, "command", "Running command", s, full)
	}
	for i, ev := range traces {
		ns := ev.TsUnix
		if ns == 0 {
			ns = parseTimeNano(ev.Ts)
		}
		if ns == 0 {
			ns = int64(2000 + i)
		}
		switch ev.Kind {
		case "user_prompt":
			s, full := liveActivityPair(ev.Text, 88)
			if strings.TrimSpace(ev.Text) == strings.TrimSpace(run.Prompt) {
				full = ""
			}
			consider(ns, "planning", "Reading prompt", s, full)
		case "thought":
			s, full := liveActivityPair(ev.Text, 88)
			consider(ns, "thinking", "Thinking", s, full)
		case "tool_call":
			tName := strings.TrimSpace(ev.ToolName)
			if tName == "" {
				tName = "tool"
			}
			s, full := liveActivityPair(firstNonBlank(ev.Args, ev.Text), 88)
			consider(ns, "tool", "Running "+cleanOneLine(tName, 28), s, full)
		case "tool_result":
			tName := strings.TrimSpace(ev.ToolName)
			rawRes := strings.TrimSpace(ev.Result)
			det := cleanOneLine(rawRes, 88)
			full := ""
			if tName != "" && det != "" {
				det, full = liveActivityPair(tName+" · "+rawRes, 88)
			} else if tName != "" {
				det = cleanOneLine("Finished "+tName, 88)
			} else if rawRes != "" {
				det, full = liveActivityPair(rawRes, 88)
			}
			consider(ns, "analyzing", "Analyzing output", det, full)
		case "subagent":
			s, full := liveActivityPair(firstNonBlank(ev.ToolName, ev.Text), 88)
			consider(ns, "subagent", "Subagent active", s, full)
		case "assistant_response":
			s, full := liveActivityPair(ev.Text, 88)
			consider(ns, "responding", "Synthesizing", s, full)
		}
	}

	switch latest.kind {
	case "planning":
		return "planning", latest.summary, "#818cf8", latest.detail, latest.full
	case "thinking":
		return "thinking", latest.summary, "#a78bfa", latest.detail, latest.full
	case "tool":
		return "tool", latest.summary, "#fbbf24", latest.detail, latest.full
	case "command":
		return "command", latest.summary, "#2dd4bf", latest.detail, latest.full
	case "frame":
		return "capturing", latest.summary, "#60a5fa", latest.detail, latest.full
	case "analyzing":
		return "analyzing", latest.summary, "#38bdf8", latest.detail, latest.full
	case "subagent":
		return "subagent", latest.summary, "#22d3ee", latest.detail, latest.full
	case "responding":
		return "responding", latest.summary, "#6ee7b7", latest.detail, latest.full
	default:
		return "starting", "Starting", "#facc15", cleanOneLine(run.Prompt, 88), ""
	}
}

func parseRunTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func parseTimeNano(s string) int64 {
	if t, ok := parseRunTime(s); ok {
		return t.UnixNano()
	}
	return 0
}

func cleanOneLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if s == "" {
		return ""
	}
	r := []rune(s)
	if maxRunes > 1 && len(r) > maxRunes {
		return string(r[:maxRunes-1]) + "…"
	}
	return s
}

func liveActivityPair(raw string, shortMax int) (string, string) {
	short := cleanOneLine(raw, shortMax)
	if short == "" {
		return "", ""
	}
	full := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"))
	r := []rune(full)
	const maxFullRunes = 2000
	if len(r) > maxFullRunes {
		full = string(r[:maxFullRunes-1]) + "…"
	}
	if full == short {
		return short, ""
	}
	return short, full
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
