package localserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/watchtower"
)

const progressCalibrationTTL = 45 * time.Second

// LiveShot matches desktop/main.js, desktop/renderer.js, and nav.js latest_shot schema.
type LiveShot struct {
	Seq      int    `json:"seq"`
	ImageURL string `json:"image_url"`
	ThumbURL string `json:"thumb_url"`
	FullURL  string `json:"full_url,omitempty"`
	Caption  string `json:"caption,omitempty"`
	Trigger  string `json:"trigger,omitempty"`
	Ts       string `json:"ts,omitempty"`
}

// LiveAgent matches the real-time agent payload consumed by 23step Overlay and the Web Live Widget.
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
	IsMine          bool      `json:"is_mine"`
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
	CommandCount    int       `json:"command_count,omitempty"`
	ThoughtCount    int       `json:"thought_count"`
	CommentCount    int       `json:"comment_count"`
	ErrorCount      int       `json:"error_count,omitempty"`
	InputTokens     int64     `json:"input_tokens"`
	CacheReadTokens int64     `json:"cache_read_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	TotalTokens     int64     `json:"total_tokens"`
	TokenSummary    string    `json:"token_summary"`
	LatestShot      *LiveShot `json:"latest_shot,omitempty"`
}

// LiveSnapshot is returned by GET /app/live/snapshot and SSE event: snapshot.
type LiveSnapshot struct {
	Reason           string         `json:"reason,omitempty"`
	Mode             string         `json:"mode"`
	ServerVersion    string         `json:"server_version,omitempty"`
	LocalHostname    string         `json:"local_hostname,omitempty"`
	Ts               string         `json:"ts,omitempty"`
	GeneratedAt      string         `json:"generated_at"`
	ServerTimeMS     int64          `json:"server_time_ms"`
	NotifyBackground        *bool                         `json:"notify_background,omitempty"`
	ShowProgressBar         *bool                         `json:"show_progress_bar,omitempty"`
	AskIn23step             *bool                         `json:"ask_in_23step,omitempty"`
	AskIn23stepTimeoutSec   *int                          `json:"ask_in_23step_timeout_sec,omitempty"`
	CommitReady             *bool                         `json:"commit_ready,omitempty"`
	AutoLaunchCommitActions *bool                         `json:"auto_launch_commit_actions,omitempty"`
	LaunchCSRF              string                        `json:"launch_csrf,omitempty"`
	UIPrefs                 map[string]any                `json:"ui_prefs,omitempty"`
	Agents           []LiveAgent                   `json:"agents"`
	WatchtowerAlerts []watchtower.AlertRecord      `json:"watchtower_alerts,omitempty"`
	UserQuestions    []contract.UserQuestionRecord `json:"user_questions,omitempty"`
}

type liveHub struct {
	mu             sync.Mutex
	subs           map[chan string]struct{}
	runEstimates   map[string]contract.LiveRunEstimate
	estOrder       []string
	thinkingLevels map[string]string
	thinkOrder     []string
	calSamples     []contract.ProgressSample
	calAt          time.Time
	calLoaded      bool
}

func newLiveHub() *liveHub {
	return &liveHub{
		subs:           map[chan string]struct{}{},
		runEstimates:   map[string]contract.LiveRunEstimate{},
		thinkingLevels: map[string]string{},
	}
}

func (h *liveHub) subscribe() (<-chan string, func()) {
	ch := make(chan string, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *liveHub) notify() {
	h.notifyReason("run_updated")
}

func (h *liveHub) notifyReason(reason string) {
	if strings.TrimSpace(reason) == "" {
		reason = "run_updated"
	}
	h.mu.Lock()
	for ch := range h.subs {
		select {
		case ch <- reason:
		default:
			// Preserve high-priority notifications if a routine update was buffered.
			if reason == "settings_changed" || reason == "run_completed" || reason == "user_question_created" || reason == "user_question_answered" {
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- reason:
				default:
				}
			}
		}
	}
	h.mu.Unlock()
}

func (h *liveHub) setRunEstimate(runID string, pct, estSteps, estSecs, actionsAtEst int) {
	if h == nil || runID == "" {
		return
	}
	if pct <= 0 && estSteps <= 0 && estSecs <= 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cur, exists := h.runEstimates[runID]
	if !exists {
		if h.runEstimates == nil {
			h.runEstimates = map[string]contract.LiveRunEstimate{}
		}
		h.estOrder = append(h.estOrder, runID)
		if len(h.estOrder) > 512 {
			evict := h.estOrder[0]
			h.estOrder = h.estOrder[1:]
			delete(h.runEstimates, evict)
		}
	}
	if pct >= 1 && pct <= 99 {
		cur.Pct = pct
		if actionsAtEst >= 0 {
			cur.ActionsAtEst = actionsAtEst
		}
	}
	if estSteps >= 1 && estSteps <= 500 {
		cur.EstSteps = estSteps
	}
	if estSecs >= 3 && estSecs <= 14400 {
		cur.EstSecs = estSecs
	}
	cur.UpdatedAt = time.Now().UTC()
	h.runEstimates[runID] = cur
}

func (h *liveHub) getRunEstimate(runID string) (contract.LiveRunEstimate, bool) {
	if h == nil || runID == "" {
		return contract.LiveRunEstimate{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	est, ok := h.runEstimates[runID]
	return est, ok
}

func (h *liveHub) setThinkingLevel(runID, level string) {
	norm := contract.NormalizeThinkingLevel(level)
	if h == nil || runID == "" || norm == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.thinkingLevels[runID]; !exists {
		if h.thinkingLevels == nil {
			h.thinkingLevels = map[string]string{}
		}
		h.thinkOrder = append(h.thinkOrder, runID)
		if len(h.thinkOrder) > 512 {
			evict := h.thinkOrder[0]
			h.thinkOrder = h.thinkOrder[1:]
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

func (h *liveHub) getProgressCal(now time.Time) ([]contract.ProgressSample, bool) {
	if h == nil {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.calLoaded || now.Sub(h.calAt) > progressCalibrationTTL {
		return nil, false
	}
	cp := make([]contract.ProgressSample, len(h.calSamples))
	copy(cp, h.calSamples)
	return cp, true
}

func (h *liveHub) putProgressCal(samples []contract.ProgressSample, now time.Time) {
	if h == nil {
		return
	}
	cp := make([]contract.ProgressSample, len(samples))
	copy(cp, samples)
	h.mu.Lock()
	h.calSamples = cp
	h.calAt = now
	h.calLoaded = true
	h.mu.Unlock()
}

func (h *liveHub) invalidateProgressCal() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.calLoaded = false
	h.calSamples = nil
	h.mu.Unlock()
}

func (s *Server) loadProgressCalibration(ctx context.Context, now time.Time) []contract.ProgressSample {
	if s == nil || s.store == nil {
		return nil
	}
	if s.hub != nil {
		if cached, ok := s.hub.getProgressCal(now); ok {
			return cached
		}
	}
	samples, err := s.store.CollectProgressSamples(ctx, 240)
	if err != nil {
		return nil
	}
	if s.hub != nil {
		s.hub.putProgressCal(samples, now)
	}
	return samples
}

const (
	livePrefsKVKey            = "live_ui_prefs"
	livePrefsUpdatedKVKey     = "live_ui_prefs_updated_unix"
	liveNotifyBackgroundKVKey = "live_notify_background"
)

// DefaultSharedPrefsFile returns the shared ~/.config/23step/preferences.json path
// (respecting STEP23_PREFS_FILE) used by hooks, CLI, local server, and Desktop Overlay.
func DefaultSharedPrefsFile() string {
	if env := strings.TrimSpace(os.Getenv("STEP23_PREFS_FILE")); env != "" {
		if strings.HasPrefix(env, "~/") {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				return filepath.Join(home, env[2:])
			}
		}
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".config", "23step", "preferences.json")
}

func readSharedBoolPref(path string, keys []string) (val bool, found bool, mtimeUnix int64) {
	path = strings.TrimSpace(path)
	if path == "" {
		return false, false, 0
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false, false, 0
	}
	mtimeUnix = fi.ModTime().UnixNano()
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return false, false, mtimeUnix
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return false, false, mtimeUnix
	}
	for _, k := range keys {
		if v, ok := doc[k].(bool); ok {
			return v, true, mtimeUnix
		}
	}
	return false, false, mtimeUnix
}

func readSharedIntPref(path string, keys []string) (val int, found bool, mtimeUnix int64) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, false, 0
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0, false, 0
	}
	mtimeUnix = fi.ModTime().UnixNano()
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return 0, false, mtimeUnix
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return 0, false, mtimeUnix
	}
	for _, k := range keys {
		switch v := doc[k].(type) {
		case float64:
			if v > 0 {
				return int(v + 0.5), true, mtimeUnix
			}
		case int:
			if v > 0 {
				return v, true, mtimeUnix
			}
		}
	}
	return 0, false, mtimeUnix
}

func readSharedShowProgressBar(path string) (val bool, found bool, mtimeUnix int64) {
	return readSharedBoolPref(path, []string{"showProgressBar", "show_progress_bar", "progressBar", "progress_bar"})
}

func readSharedAskIn23step(path string) (val bool, found bool, mtimeUnix int64) {
	return readSharedBoolPref(path, []string{"askIn23step", "ask_in_23step"})
}

func readSharedAskIn23stepTimeoutSec(path string) (val int, found bool, mtimeUnix int64) {
	v, ok, mt := readSharedIntPref(path, []string{"askIn23stepTimeoutSec", "ask_in_23step_timeout_sec"})
	if !ok {
		return 0, false, mt
	}
	return contract.ClampUserQuestionPrefTimeoutSeconds(v), true, mt
}

func readSharedCommitReady(path string) (val bool, found bool, mtimeUnix int64) {
	return readSharedBoolPref(path, []string{"commitReady", "commit_ready", "detectCommitReady", "detect_commit_ready"})
}

func readSharedAutoLaunchCommitActions(path string) (val bool, found bool, mtimeUnix int64) {
	return readSharedBoolPref(path, []string{"autoLaunchCommitActions", "auto_launch_commit_actions"})
}

func writeSharedPrefs(path string, updates map[string]any) (int64, error) {
	path = strings.TrimSpace(path)
	if path == "" || len(updates) == 0 {
		return 0, nil
	}
	doc := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &doc)
		if doc == nil {
			doc = map[string]any{}
		}
	}
	for k, v := range updates {
		doc[k] = v
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return 0, err
	}
	encoded = append(encoded, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, ".preferences-*.tmp")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if fi, err := os.Stat(path); err == nil {
		return fi.ModTime().UnixNano(), nil
	}
	return time.Now().UTC().UnixNano(), nil
}

func writeSharedBoolPrefs(path string, updates map[string]bool) (int64, error) {
	if len(updates) == 0 {
		return 0, nil
	}
	anyUpdates := make(map[string]any, len(updates))
	for k, v := range updates {
		anyUpdates[k] = v
	}
	return writeSharedPrefs(path, anyUpdates)
}

func writeSharedShowProgressBar(path string, enabled bool) (int64, error) {
	return writeSharedBoolPrefs(path, map[string]bool{"showProgressBar": enabled})
}

func (s *Server) sharedPrefsFileMtime() int64 {
	path := strings.TrimSpace(s.cfg.PrefsFile)
	if path == "" {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0
	}
	return fi.ModTime().UnixNano()
}

func (s *Server) loadLocalPrefsUpdatedUnix(ctx context.Context) int64 {
	raw, ok, err := s.store.GetPref(ctx, livePrefsUpdatedKVKey)
	if err != nil || !ok {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (s *Server) loadLocalLivePrefs(ctx context.Context) map[string]any {
	var m map[string]any
	if raw, ok, err := s.store.GetPref(ctx, livePrefsKVKey); err == nil && ok && strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	if s.cfg.PrefsFile != "" {
		dbUpdated := s.loadLocalPrefsUpdatedUnix(ctx)
		if fileVal, found, fileMtime := readSharedShowProgressBar(s.cfg.PrefsFile); found {
			hasDBProg := false
			if m != nil {
				_, hasDBProg = m["showProgressBar"].(bool)
			}
			if !hasDBProg || (fileMtime > 0 && fileMtime > dbUpdated) {
				if m == nil {
					m = map[string]any{}
				}
				m["showProgressBar"] = fileVal
			}
		}
		if fileVal, found, fileMtime := readSharedAskIn23step(s.cfg.PrefsFile); found {
			hasDBAsk := false
			if m != nil {
				_, hasDBAsk = m["askIn23step"].(bool)
			}
			if !hasDBAsk || (fileMtime > 0 && fileMtime > dbUpdated) {
				if m == nil {
					m = map[string]any{}
				}
				m["askIn23step"] = fileVal
			}
		}
		if fileVal, found, fileMtime := readSharedAskIn23stepTimeoutSec(s.cfg.PrefsFile); found {
			hasDBTimeout := false
			if m != nil {
				if _, ok := m["askIn23stepTimeoutSec"].(float64); ok {
					hasDBTimeout = true
				} else if _, ok := m["askIn23stepTimeoutSec"].(int); ok {
					hasDBTimeout = true
				}
			}
			if !hasDBTimeout || (fileMtime > 0 && fileMtime > dbUpdated) {
				if m == nil {
					m = map[string]any{}
				}
				m["askIn23stepTimeoutSec"] = fileVal
			}
		}
		if fileVal, found, fileMtime := readSharedCommitReady(s.cfg.PrefsFile); found {
			hasDBCR := false
			if m != nil {
				_, hasDBCR = m["commitReady"].(bool)
			}
			if !hasDBCR || (fileMtime > 0 && fileMtime > dbUpdated) {
				if m == nil {
					m = map[string]any{}
				}
				m["commitReady"] = fileVal
			}
		}
		if fileVal, found, fileMtime := readSharedAutoLaunchCommitActions(s.cfg.PrefsFile); found {
			hasDBAuto := false
			if m != nil {
				_, hasDBAuto = m["autoLaunchCommitActions"].(bool)
			}
			if !hasDBAuto || (fileMtime > 0 && fileMtime > dbUpdated) {
				if m == nil {
					m = map[string]any{}
				}
				m["autoLaunchCommitActions"] = fileVal
			}
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func (s *Server) loadLocalNotifyBackground(ctx context.Context) bool {
	raw, ok, err := s.store.GetPref(ctx, liveNotifyBackgroundKVKey)
	if err != nil || !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (s *Server) saveLocalNotifyBackground(ctx context.Context, on bool) error {
	val := "0"
	if on {
		val = "1"
	}
	return s.store.SetPref(ctx, liveNotifyBackgroundKVKey, val)
}

func (s *Server) localAskIn23stepEnabled(ctx context.Context) bool {
	prefs := s.loadLocalLivePrefs(ctx)
	if prefs == nil {
		return false
	}
	v, _ := prefs["askIn23step"].(bool)
	return v
}

func (s *Server) localAskIn23stepTimeoutSeconds(ctx context.Context) int {
	prefs := s.loadLocalLivePrefs(ctx)
	if prefs == nil {
		return contract.DefaultUserQuestionWaitSeconds
	}
	switch v := prefs["askIn23stepTimeoutSec"].(type) {
	case float64:
		if v > 0 {
			return contract.ClampUserQuestionPrefTimeoutSeconds(int(v + 0.5))
		}
	case int:
		if v > 0 {
			return contract.ClampUserQuestionPrefTimeoutSeconds(v)
		}
	}
	return contract.DefaultUserQuestionWaitSeconds
}

func (s *Server) saveLocalUIPrefsPatch(ctx context.Context, patch map[string]any, showProgressBar *bool, askIn23step *bool, commitReady *bool, autoLaunchCommit *bool) (map[string]any, error) {
	merged := s.loadLocalLivePrefs(ctx)
	if merged == nil {
		merged = map[string]any{}
	}
	prevProg, _ := merged["showProgressBar"].(bool)
	prevAsk, _ := merged["askIn23step"].(bool)
	prevAskTimeout := contract.DefaultUserQuestionWaitSeconds
	if v, ok := merged["askIn23stepTimeoutSec"].(float64); ok && v > 0 {
		prevAskTimeout = contract.ClampUserQuestionPrefTimeoutSeconds(int(v + 0.5))
	} else if v, ok := merged["askIn23stepTimeoutSec"].(int); ok && v > 0 {
		prevAskTimeout = contract.ClampUserQuestionPrefTimeoutSeconds(v)
	}
	prevCR, _ := merged["commitReady"].(bool)
	prevAuto, _ := merged["autoLaunchCommitActions"].(bool)
	explicitProg := false
	explicitAsk := false
	explicitAskTimeout := false
	explicitCR := false
	explicitAuto := false
	for k, v := range patch {
		if len(k) > 64 {
			continue
		}
		if k == "showProgressBar" {
			if b, ok := v.(bool); ok && b != prevProg {
				explicitProg = true
			}
		}
		if k == "askIn23step" {
			if b, ok := v.(bool); ok && b != prevAsk {
				explicitAsk = true
			}
		}
		if k == "askIn23stepTimeoutSec" {
			var sec int
			switch tv := v.(type) {
			case float64:
				sec = contract.ClampUserQuestionPrefTimeoutSeconds(int(tv + 0.5))
			case int:
				sec = contract.ClampUserQuestionPrefTimeoutSeconds(tv)
			}
			if sec > 0 {
				v = sec
				if sec != prevAskTimeout {
					explicitAskTimeout = true
				}
			}
		}
		if k == "commitReady" {
			if b, ok := v.(bool); ok && b != prevCR {
				explicitCR = true
			}
		}
		if k == "autoLaunchCommitActions" {
			if b, ok := v.(bool); ok && b != prevAuto {
				explicitAuto = true
			}
		}
		merged[k] = v
	}
	if showProgressBar != nil {
		merged["showProgressBar"] = *showProgressBar
		explicitProg = true
	}
	if askIn23step != nil {
		merged["askIn23step"] = *askIn23step
		explicitAsk = true
	}
	if commitReady != nil {
		merged["commitReady"] = *commitReady
		explicitCR = true
	}
	if autoLaunchCommit != nil {
		merged["autoLaunchCommitActions"] = *autoLaunchCommit
		explicitAuto = true
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	if err := s.store.SetPref(ctx, livePrefsKVKey, string(encoded)); err != nil {
		return nil, err
	}
	updatedUnix := time.Now().UTC().UnixNano()
	if s.cfg.PrefsFile != "" && (explicitProg || explicitAsk || explicitAskTimeout || explicitCR || explicitAuto) {
		fileUpdates := map[string]any{}
		if explicitProg {
			if spb, ok := merged["showProgressBar"].(bool); ok {
				fileUpdates["showProgressBar"] = spb
			}
		}
		if explicitAsk {
			if ask, ok := merged["askIn23step"].(bool); ok {
				fileUpdates["askIn23step"] = ask
			}
		}
		if explicitAskTimeout {
			if sec, ok := merged["askIn23stepTimeoutSec"].(int); ok && sec > 0 {
				fileUpdates["askIn23stepTimeoutSec"] = sec
			}
		}
		if explicitCR {
			if cr, ok := merged["commitReady"].(bool); ok {
				fileUpdates["commitReady"] = cr
			}
		}
		if explicitAuto {
			if al, ok := merged["autoLaunchCommitActions"].(bool); ok {
				fileUpdates["autoLaunchCommitActions"] = al
			}
		}
		if len(fileUpdates) > 0 {
			if mtime, werr := writeSharedPrefs(s.cfg.PrefsFile, fileUpdates); werr == nil && mtime > updatedUnix {
				updatedUnix = mtime
			}
		}
	}
	_ = s.store.SetPref(ctx, livePrefsUpdatedKVKey, strconv.FormatInt(updatedUnix, 10))
	return merged, nil
}

func (s *Server) handleGetLivePreferences(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	prefs := s.loadLocalLivePrefs(r.Context())
	if prefs == nil {
		prefs = map[string]any{}
	}
	spb, _ := prefs["showProgressBar"].(bool)
	askUI, _ := prefs["askIn23step"].(bool)
	askTimeout := s.localAskIn23stepTimeoutSeconds(r.Context())
	crOn, _ := prefs["commitReady"].(bool)
	autoLaunch, _ := prefs["autoLaunchCommitActions"].(bool)
	notifyBg := s.loadLocalNotifyBackground(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                         true,
		"notify_background":          notifyBg,
		"show_progress_bar":          spb,
		"ask_in_23step":              askUI,
		"ask_in_23step_timeout_sec":  askTimeout,
		"commit_ready":               crOn,
		"auto_launch_commit_actions": autoLaunch,
		"ui_prefs":                   prefs,
	})
}

func (s *Server) handlePostLivePreferences(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var body struct {
		NotifyBackground             *bool           `json:"notify_background"`
		ShowProgressBar              *bool           `json:"show_progress_bar"`
		ShowProgressBarCamel         *bool           `json:"showProgressBar"`
		AskIn23step                  *bool           `json:"ask_in_23step"`
		AskIn23stepCamel             *bool           `json:"askIn23step"`
		CommitReady                  *bool           `json:"commit_ready"`
		CommitReadyCamel             *bool           `json:"commitReady"`
		AutoLaunchCommitActions      *bool           `json:"auto_launch_commit_actions"`
		AutoLaunchCommitActionsCamel *bool           `json:"autoLaunchCommitActions"`
		UIPrefs                      json.RawMessage `json:"ui_prefs"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	valPtr := body.ShowProgressBar
	if valPtr == nil {
		valPtr = body.ShowProgressBarCamel
	}
	askPtr := body.AskIn23step
	if askPtr == nil {
		askPtr = body.AskIn23stepCamel
	}
	crPtr := body.CommitReady
	if crPtr == nil {
		crPtr = body.CommitReadyCamel
	}
	autoPtr := body.AutoLaunchCommitActions
	if autoPtr == nil {
		autoPtr = body.AutoLaunchCommitActionsCamel
	}
	trimmedPrefs := strings.TrimSpace(string(body.UIPrefs))
	hasUIPrefs := trimmedPrefs != "" && trimmedPrefs != "null"
	if valPtr == nil && askPtr == nil && crPtr == nil && autoPtr == nil && !hasUIPrefs && body.NotifyBackground == nil {
		writeJSONErr(w, http.StatusBadRequest, "notify_background, show_progress_bar, ask_in_23step, commit_ready, auto_launch_commit_actions, or ui_prefs is required")
		return
	}
	var patch map[string]any
	if hasUIPrefs {
		if err := json.Unmarshal(body.UIPrefs, &patch); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "invalid ui_prefs json")
			return
		}
	}
	var merged map[string]any
	var err error
	if hasUIPrefs || valPtr != nil || askPtr != nil || crPtr != nil || autoPtr != nil {
		merged, err = s.saveLocalUIPrefsPatch(r.Context(), patch, valPtr, askPtr, crPtr, autoPtr)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		merged = s.loadLocalLivePrefs(r.Context())
		if merged == nil {
			merged = map[string]any{}
		}
	}
	if body.NotifyBackground != nil {
		if err := s.saveLocalNotifyBackground(r.Context(), *body.NotifyBackground); err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	s.hub.notifyReason("settings_changed")
	spb, _ := merged["showProgressBar"].(bool)
	askUI, _ := merged["askIn23step"].(bool)
	askTimeout := contract.DefaultUserQuestionWaitSeconds
	if v, ok := merged["askIn23stepTimeoutSec"].(float64); ok && v > 0 {
		askTimeout = contract.ClampUserQuestionPrefTimeoutSeconds(int(v + 0.5))
	} else if v, ok := merged["askIn23stepTimeoutSec"].(int); ok && v > 0 {
		askTimeout = contract.ClampUserQuestionPrefTimeoutSeconds(v)
	}
	crOn, _ := merged["commitReady"].(bool)
	autoLaunch, _ := merged["autoLaunchCommitActions"].(bool)
	notifyBg := s.loadLocalNotifyBackground(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                         true,
		"notify_background":          notifyBg,
		"show_progress_bar":          spb,
		"ask_in_23step":              askUI,
		"ask_in_23step_timeout_sec":  askTimeout,
		"commit_ready":               crOn,
		"auto_launch_commit_actions": autoLaunch,
		"ui_prefs":                   merged,
	})
}

func (s *Server) handleCompleteLiveSession(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var body struct {
		SessionID string   `json:"session_id"`
		RunIDs    []string `json:"run_ids"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if sid == "" && len(body.RunIDs) == 0 {
		writeJSONErr(w, http.StatusBadRequest, "session_id or run_ids is required")
		return
	}
	completed, err := s.store.CompleteSession(r.Context(), sid, body.RunIDs)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(completed) > 0 {
		s.hub.invalidateProgressCal()
		s.hub.notifyReason("run_completed")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"session_id":     sid,
		"completed_runs": len(completed),
		"run_ids":        completed,
	})
}

func (s *Server) handleBackgroundLiveSession(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var body struct {
		SessionID  string   `json:"session_id"`
		RunIDs     []string `json:"run_ids"`
		Background *bool    `json:"background"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if sid == "" && len(body.RunIDs) == 0 {
		writeJSONErr(w, http.StatusBadRequest, "session_id or run_ids is required")
		return
	}
	wantBg := true
	if body.Background != nil {
		wantBg = *body.Background
	}
	updated, err := s.store.SetSessionBackground(r.Context(), sid, body.RunIDs, wantBg)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(updated) > 0 {
		s.hub.notifyReason("run_updated")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"session_id":    sid,
		"is_background": wantBg,
		"updated_runs":  len(updated),
		"run_ids":       updated,
	})
}

func (s *Server) buildLiveSnapshot(ctx context.Context, baseURL string) (LiveSnapshot, error) {
	return s.buildLiveSnapshotWithReason(ctx, baseURL, "snapshot")
}

func (s *Server) buildLiveSnapshotWithReason(ctx context.Context, baseURL, reason string) (LiveSnapshot, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "snapshot"
	}
	runs, err := s.store.ListRuns(ctx, ListFilter{Limit: 30})
	if err != nil {
		return LiveSnapshot{}, err
	}
	if openRuns, oerr := s.store.ListRuns(ctx, ListFilter{Status: "running", Limit: 500}); oerr == nil && len(openRuns) > 0 {
		seen := make(map[string]struct{}, len(runs))
		for _, r := range runs {
			seen[r.ID] = struct{}{}
		}
		for _, r := range openRuns {
			if _, ok := seen[r.ID]; !ok {
				runs = append(runs, r)
				seen[r.ID] = struct{}{}
			}
		}
	}
	now := time.Now().UTC()
	localHostKey := contract.NormalizeHostname(s.currentLocalHostname())
	var (
		onlineSidecars       map[string]bool
		localSidecarChecked  bool
		localSidecarInst     *bool
		localSidecarEn       *bool
		localCLIAvail        *bool
		localCLIBadge        string
	)
	resolveFollowUpOpts := func(hostname string) contract.FollowUpOptions {
		if onlineSidecars == nil {
			onlineSidecars = s.store.OnlineSidecarHosts(ctx)
		}
		if !localSidecarChecked && localHostKey != "" && contract.NormalizeHostname(hostname) == localHostKey {
			localSidecarChecked = true
			localSidecarInst, localSidecarEn = s.localSidecarDiskStatus()
			avail, badge := s.localCLIFallbackState(ctx, localHostKey)
			localCLIAvail = &avail
			localCLIBadge = badge
		}
		return s.localFollowUpOptionsForHost(hostname, onlineSidecars, localHostKey, localSidecarInst, localSidecarEn, localCLIAvail, localCLIBadge)
	}
	prefs := s.loadLocalLivePrefs(ctx)
	var spbPtr *bool
	var askPtr *bool
	var askTimeoutPtr *int
	var crPtr *bool
	var autoLaunchPtr *bool
	useAccurateProgress := false
	if prefs != nil {
		if v, ok := prefs["showProgressBar"].(bool); ok {
			spb := v
			spbPtr = &spb
			useAccurateProgress = v
		}
		if v, ok := prefs["askIn23step"].(bool); ok {
			ask := v
			askPtr = &ask
		}
		if v, ok := prefs["askIn23stepTimeoutSec"].(float64); ok && v > 0 {
			sec := contract.ClampUserQuestionPrefTimeoutSeconds(int(v + 0.5))
			askTimeoutPtr = &sec
		} else if v, ok := prefs["askIn23stepTimeoutSec"].(int); ok && v > 0 {
			sec := contract.ClampUserQuestionPrefTimeoutSeconds(v)
			askTimeoutPtr = &sec
		}
		if v, ok := prefs["commitReady"].(bool); ok {
			cr := v
			crPtr = &cr
		}
		if v, ok := prefs["autoLaunchCommitActions"].(bool); ok {
			al := v
			autoLaunchPtr = &al
		}
	}
	sessIDsForLatest := make([]string, 0, len(runs))
	for _, r := range runs {
		if r.SessionID != "" {
			sessIDsForLatest = append(sessIDsForLatest, r.SessionID)
		}
	}
	latestFgBySess := s.store.LatestForegroundRunIDs(ctx, sessIDsForLatest)
	pendingQuestions := s.store.ListLiveUserQuestions(ctx, now.Unix())
	pendingQByRun := make(map[string]contract.UserQuestionRecord, len(pendingQuestions))
	for _, q := range pendingQuestions {
		if q.RunID != "" {
			if _, exists := pendingQByRun[q.RunID]; !exists {
				pendingQByRun[q.RunID] = q
			}
		}
	}
	var calSamples []contract.ProgressSample
	calLoaded := false

	agents := make([]LiveAgent, 0, len(runs))
	for _, r := range runs {
		// Include active runs and runs updated within the last 6 hours.
		if r.Finalized && now.UnixNano()-r.UpdatedUnix > int64(6*time.Hour) && len(agents) >= 8 {
			continue
		}
		evs, _ := s.store.ListEvents(ctx, r.ID)
		frames, _ := s.store.ListFrames(ctx, r.ID)

		st := computeLocalRunStats(r, frames, evs, now)
		running := !r.Finalized
		createdMS := r.CreatedUnix / int64(time.Millisecond)
		if t, ok := contract.ParseStepTime(r.CreatedAt); ok {
			createdMS = t.UnixMilli()
		}
		liveStart := st.LiveStartMS
		if liveStart == 0 {
			liveStart = createdMS
		}

		traceEvs := make([]contract.TraceEvent, len(evs))
		for i, ev := range evs {
			traceEvs[i] = contract.TraceEvent{
				ID:         ev.ID,
				Kind:       ev.Kind,
				Ts:         ev.Ts,
				DurationMS: ev.DurationMS,
				ToolName:   ev.ToolName,
				Harness:    ev.Harness,
				Model:      ev.Model,
				Hostname:   ev.Hostname,
				Status:     ev.Status,
				Text:       ev.Text,
				Args:       ev.Args,
				Result:     ev.Result,
			}
		}
		progSum := contract.SummarizeProgressTraces(traceEvs, nil)

		model := firstNonEmpty(r.Model, st.Model)
		harness := firstNonEmpty(r.Harness, st.Harness)
		thoughtCount := progSum.ThoughtCount
		if r.ThoughtCount > thoughtCount {
			thoughtCount = r.ThoughtCount
		}
		explicitLevel := ""
		if s.hub != nil {
			explicitLevel = s.hub.getThinkingLevel(r.ID)
		}
		thinkLevel, thinkLabel := contract.ResolveThinkingLevel(explicitLevel, model, thoughtCount, progSum.ThoughtRunes, r.OutputTokens)
		stage, stageLabel, _, activity, activityFull := inferStage(r, evs, frames, st.StepStatus)
		waitingEventID := ""
		if stage == contract.StepStatusWaitingForUser || st.StepStatus == contract.StepStatusWaitingForUser {
			waitingEventID = extractLiveWaitingEventID(evs)
		}

		frameCount := r.FrameCount
		if len(frames) > frameCount {
			frameCount = len(frames)
		}
		eventCount := r.EventCount
		if len(evs) > eventCount {
			eventCount = len(evs)
		}

		var hubEst contract.LiveRunEstimate
		var hasHubEst bool
		if s.hub != nil {
			hubEst, hasHubEst = s.hub.getRunEstimate(r.ID)
		}
		var latestNote string
		if running && r.CommentCount > 0 {
			latestNote = s.store.LatestAgentNote(ctx, r.ID)
		}
		if running && !calLoaded {
			calSamples = s.loadProgressCalibration(ctx, now)
			calLoaded = true
		}

		progEst := contract.ComputeLiveProgress(contract.ProgressInput{
			Finalized:        r.Finalized,
			IsBackground:     r.IsBackground,
			Stage:            stage,
			ThinkingLevel:    thinkLevel,
			Model:            model,
			Harness:          harness,
			Prompt:           r.Prompt,
			LatestNote:       latestNote,
			DurationMS:       st.DurationMS,
			ThoughtCount:     thoughtCount,
			LogicalToolCount: progSum.LogicalTools,
			CommandCount:     progSum.CommandCount,
			FrameCount:       frameCount,
			OutputTokens:     r.OutputTokens,
			EditCount:        progSum.EditCount,
			VerifyCount:      progSum.VerifyCount,
			LastVerifyPassed: progSum.LastVerifyPassed,
			LastActionFailed: progSum.LastActionFailed,
			HasResponse:      progSum.HasResponse,
			PlanTotal:        progSum.Plan.Total,
			PlanDone:         progSum.Plan.Done,
			PlanActive:       progSum.Plan.Active,
			PlanStepTitle:    progSum.Plan.ActiveTitle,
			ActionsSincePlan: progSum.ActionsSincePlan,
			HasAIEstimate:    progSum.HasAIEstimate,
			AIEstimatePct:    progSum.AIEstimate.Pct,
			AIEstimatedSteps: progSum.AIEstimate.EstimatedSteps,
			AIEstimatedSecs:  progSum.AIEstimate.EstimatedSeconds,
			ActionsSinceEst:  progSum.ActionsSinceEst,
			HubEstimate:        hubEst,
			HasHubEstimate:     hasHubEst,
			DisableAIEstimates: !useAccurateProgress,
			Calibration:        calSamples,
		})

		label := r.RunName
		if label == "" {
			label = contract.PromptTitle(r.Prompt)
		}
		if label == "" {
			label = "Local run " + r.ID[:8]
		}

		relStepURL := "/s/" + r.ID
		absStepURL := baseURL + relStepURL
		relSessURL := ""
		absSessURL := ""
		if r.SessionID != "" {
			relSessURL = "/app/sessions/" + url.PathEscape(r.SessionID)
			absSessURL = baseURL + relSessURL
		}

		var latest *LiveShot
		if len(frames) > 0 {
			for i := len(frames) - 1; i >= 0; i-- {
				lf := frames[i]
				if !s.store.HasFrameBlob(ctx, r.ID, lf.Branch, lf.Seq) {
					continue
				}
				capText := lf.Description
				if capText == "" && lf.Element != nil && lf.Element.Name != "" {
					capText = fmt.Sprintf("%s %s", lf.Trigger, lf.Element.Name)
				}
				if capText == "" {
					capText = firstNonEmpty(lf.URL, lf.WindowTitle, lf.Trigger)
				}
				q := ""
				if b := contract.NormalizeBranch(lf.Branch); b != "" && b != "main" {
					q = "?branch=" + url.QueryEscape(b)
				}
				latest = &LiveShot{
					Seq:      lf.Seq,
					ThumbURL: fmt.Sprintf("/s/%s/thumb/%d%s", r.ID, lf.Seq, q),
					ImageURL: fmt.Sprintf("/s/%s/frames/%d%s", r.ID, lf.Seq, q),
					FullURL:  fmt.Sprintf("/s/%s/frames/%d%s", r.ID, lf.Seq, q),
					Caption:  capText,
					Trigger:  lf.Trigger,
					Ts:       lf.Ts,
				}
				break
			}
		}

		totTok := contract.ResolveTotalTokens(r.InputTokens, r.CacheReadTokens, r.OutputTokens, r.TotalTokens)
		harnessConvID := contract.ExtractHarnessConversationID(r.ConversationID, r.SessionID)
		harnessLink := refineLocalHarnessLink(contract.ResolveLiveHarnessLink(harness, r.SessionID, r.ConversationID, r.Workspace, true), harnessConvID, r.Workspace)
		wsOut := contract.CleanLocalWorkspacePath(r.Workspace)
		commitReadyVisible := r.CommitReady && !r.IsBackground && !running && runStatusAllowsCommitReady(st.StepStatus, r.Killed) &&
			(strings.TrimSpace(r.SessionID) == "" || latestFgBySess[strings.TrimSpace(r.SessionID)] == r.ID)
		commitBranch := ""
		var commitActions *contract.CommitActionLinks
		if commitReadyVisible {
			commitBranch = effectiveCommitBranch(r)
			links := contract.BuildCommitActionLinks(true, r.SessionID, r.ID, harness, firstNonEmpty(r.Hostname, st.Hostname), wsOut, commitBranch, true)
			if links.Ready {
				commitActions = &links
			} else {
				commitReadyVisible = false
			}
		}
		var followUp *contract.FollowUpAction
		if !r.IsBackground && !running {
			fuHost := firstNonEmpty(r.Hostname, st.Hostname)
			var fu contract.FollowUpAction
			if contract.CanonicalLaunchHarness(harness).ID == "antigravity-app" {
				fu = contract.BuildFollowUpActionWithOptions(r.SessionID, r.ConversationID, r.ID, harness, fuHost, wsOut, true, resolveFollowUpOpts(fuHost))
			} else {
				fu = contract.BuildFollowUpAction(r.SessionID, r.ConversationID, r.ID, harness, fuHost, wsOut, true)
			}
			if fu.Available {
				followUp = &fu
			}
		}
		agents = append(agents, LiveAgent{
			RunID:           r.ID,
			ShareID:         r.ID,
			SessionID:       r.SessionID,
			SessionTitle:    r.SessionTitle,
			SessionURL:      relSessURL,
			SessionWebURL:   absSessURL,
			PreviousRunID:   r.PreviousRunID,
			PreviousStepID:  r.PreviousRunID,
			IsBackground:    r.IsBackground,
			BackgroundKind:  r.BackgroundKind,
			AgentName:       r.AgentName,
			AgentRole:       r.AgentRole,
			Killed:          r.Killed,
			RunURL:          relStepURL,
			StepURL:         relStepURL,
			WebURL:          absStepURL,
			Label:           label,
			Prompt:          r.Prompt,
			Visibility:      contract.VisPrivate,
			IsMine:          true,
			OwnerEmail:      "local",
			Hostname:        firstNonEmpty(r.Hostname, st.Hostname),
			Model:           model,
			Harness:         harness,
			ConversationID:  r.ConversationID,
			Workspace:       wsOut,
			GitRepo:         r.GitRepo,
			GitBranch:       r.GitBranch,
			CommitReady:     commitReadyVisible,
			CommitBranch:    commitBranch,
			CommitActions:   commitActions,
			FollowUp:        followUp,
			HarnessID:       harnessLink.ID,
			HarnessLabel:    harnessLink.Label,
			HarnessURL:      harnessLink.URL,
			HarnessWebURL:   harnessLink.WebURL,
			HarnessCLI:      harnessLink.CLI,
			HarnessScope:    harnessLink.Scope,
			CreatedAt:       r.CreatedAt,
			CreatedUnixMS:   createdMS,
			LiveStartMS:     liveStart,
			DurationMS:      st.DurationMS,
			DurationLabel:   contract.FormatStepDuration(st.DurationMS, running),
			Running:         running,
			Finalized:       r.Finalized,
			Status:          st.StepStatus,
			StatusLabel:     st.StepStatusLabel,
			StatusDetail:    st.StepStatusDetail,
			Stage:           stage,
			StageLabel:      stageLabel,
			StageColor:      resolveLiveDotColor(stage, st.StepStatus, r.Finalized, progEst.Progress),
			Activity:        activity,
			ActivityFull:    activityFull,
			WaitingEventID:  waitingEventID,
			ThinkingLevel:   thinkLevel,
			ThinkingLabel:   thinkLabel,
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
			EventCount:      eventCount,
			CommandCount:    progSum.CommandCount,
			ThoughtCount:    thoughtCount,
			CommentCount:    r.CommentCount,
			ErrorCount:      st.ErrorCount,
			InputTokens:     r.InputTokens,
			CacheReadTokens: r.CacheReadTokens,
			OutputTokens:    r.OutputTokens,
			TotalTokens:     totTok,
			TokenSummary:    formatTokens(totTok),
			LatestShot:      latest,
		})
	}

	for i := range agents {
		if pq, ok := pendingQByRun[agents[i].RunID]; ok {
			qSummary := contract.SummarizeUserQuestion(pq)
			agents[i].Status = contract.StepStatusWaitingForUser
			agents[i].StatusLabel = contract.FormatStepStatusLabel(contract.StepStatusWaitingForUser)
			if qSummary != "" {
				agents[i].StatusDetail = qSummary
				agents[i].Activity = qSummary
				agents[i].ActivityFull = qSummary
			}
			agents[i].Stage = contract.StepStatusWaitingForUser
			agents[i].StageLabel = "Waiting for user"
			agents[i].StageColor = "#ef4444"
		}
	}

	notifyBg := s.loadLocalNotifyBackground(ctx)
	tsNow := now.Format(time.RFC3339Nano)
	launchCSRF := ""
	if strings.TrimSpace(s.cfg.Token) == "" {
		launchCSRF = s.launchCSRF
	}
	return LiveSnapshot{
		Reason:                  reason,
		Mode:                    "local",
		ServerVersion:           strings.TrimSpace(s.cfg.Version),
		LocalHostname:           resolveServerLocalHostname(),
		Ts:                      tsNow,
		GeneratedAt:             tsNow,
		ServerTimeMS:            now.UnixMilli(),
		NotifyBackground:        &notifyBg,
		ShowProgressBar:         spbPtr,
		AskIn23step:             askPtr,
		AskIn23stepTimeoutSec:   askTimeoutPtr,
		CommitReady:             crPtr,
		AutoLaunchCommitActions: autoLaunchPtr,
		LaunchCSRF:              launchCSRF,
		UIPrefs:                 prefs,
		Agents:                  agents,
		WatchtowerAlerts:        s.store.ListLiveWatchtowerAlerts(ctx, now.Add(-15*time.Minute).Unix()),
		UserQuestions:           pendingQuestions,
	}, nil
}

func resolveServerLocalHostname() string {
	if env := strings.TrimSpace(os.Getenv("STEP23_HOSTNAME")); env != "" {
		if contract.NormalizeHostname(env) != "" {
			return env
		}
	}
	if h, err := os.Hostname(); err == nil {
		h = strings.TrimSpace(h)
		if contract.NormalizeHostname(h) != "" {
			return h
		}
	}
	return ""
}

func extractLiveWaitingEventID(evs []StoredEvent) string {
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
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

func extractLiveWaitingQuestion(evs []StoredEvent) string {
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if ev.Kind == "session" && !contract.IsWaitingForUserStatus(ev.Status) {
			continue
		}
		if contract.IsWaitingForUserEvent(contract.TraceEvent{
			Kind:     ev.Kind,
			ToolName: ev.ToolName,
			Status:   ev.Status,
		}) {
			if extracted := contract.ExtractAskUserQuestionSummary(ev.Args, ev.Text); extracted != "" {
				return extracted
			}
		}
		break
	}
	return "Awaiting input"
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

func inferStage(r RunRecord, evs []StoredEvent, frames []contract.StoredFrame, stepStatus string) (stage, label, color, activity, activityFull string) {
	if r.Finalized {
		if r.Killed {
			return "stopped", "Stopped", "#38bdf8", firstNonEmpty(r.OutcomeDetail, "Killed"), ""
		}
		switch stepStatus {
		case contract.StepStatusWaitingForUser:
			s, f := localActivityPair(extractLiveWaitingQuestion(evs), 80)
			return "waiting_for_user", "Waiting for you", "#ef4444", s, f
		case contract.StepStatusQuotaExceeded:
			return "quota", "Out of quota", "#f87171", r.OutcomeDetail, ""
		case contract.StepStatusError:
			return "failed", "Failed", "#f87171", r.OutcomeDetail, ""
		case contract.StepStatusStoppedByUser:
			return "stopped", "Stopped", "#38bdf8", r.OutcomeDetail, ""
		case contract.StepStatusInactive:
			return "stopped", "Inactive", "#38bdf8", r.OutcomeDetail, ""
		}
		if strings.Contains(strings.ToLower(r.Status), "fail") || strings.Contains(strings.ToLower(r.Outcome), "error") {
			return "failed", "Failed", "#f87171", r.OutcomeDetail, ""
		}
		return "completed", "Done", "#38bdf8", "", ""
	}
	if stepStatus == contract.StepStatusWaitingForUser || contract.IsWaitingForUserStatus(r.Status) {
		s, f := localActivityPair(extractLiveWaitingQuestion(evs), 80)
		return "waiting_for_user", "Waiting for you", "#ef4444", s, f
	}
	var lastEv *StoredEvent
	if len(evs) > 0 {
		lastEv = &evs[len(evs)-1]
	}
	var lastFrame *contract.StoredFrame
	if len(frames) > 0 {
		lastFrame = &frames[len(frames)-1]
	}
	if lastFrame != nil {
		var frameUnix int64
		if t, ok := contract.ParseStepTime(lastFrame.Ts); ok {
			frameUnix = t.UnixNano()
		}
		if lastEv == nil || frameUnix >= lastEv.TsUnix {
			return "capturing", "Capturing screen", "#38bdf8", firstNonEmpty(lastFrame.URL, lastFrame.WindowTitle, lastFrame.Trigger), ""
		}
	}
	if lastEv != nil {
		switch lastEv.Kind {
		case "thought":
			s, f := localActivityPair(lastEv.Text, 80)
			return "thinking", "Thinking", "#a78bfa", s, f
		case "tool_call":
			s, f := localActivityPair(lastEv.Args, 80)
			return "running_tool", "Running " + firstNonEmpty(lastEv.ToolName, "tool"), "#f59e0b", s, f
		case "tool_result":
			return "synthesizing", "Reviewing result", "#34d399", firstNonEmpty(lastEv.ToolName, "tool"), ""
		case "command":
			s, f := localActivityPair(lastEv.Text, 80)
			return "command", "Running command", "#f59e0b", s, f
		case "assistant_response":
			s, f := localActivityPair(lastEv.Text, 80)
			return "responding", "Responding", "#34d399", s, f
		case "user_prompt":
			s, f := localActivityPair(lastEv.Text, 80)
			if strings.TrimSpace(lastEv.Text) == strings.TrimSpace(r.Prompt) {
				f = ""
			}
			return "reading_prompt", "Reading prompt", "#60a5fa", s, f
		}
	}
	return "thinking", "Thinking", "#a78bfa", "", ""
}

func formatTokens(n int64) string {
	if n <= 0 {
		return ""
	}
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM tok", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fk tok", float64(n)/1_000)
	}
	return fmt.Sprintf("%d tok", n)
}

func trimOneLine(s string, max int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func localActivityPair(raw string, shortMax int) (string, string) {
	short := trimOneLine(raw, shortMax)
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
