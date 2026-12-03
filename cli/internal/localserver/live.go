package localserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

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
	GitRepo         string    `json:"git_repo,omitempty"`
	GitBranch       string    `json:"git_branch,omitempty"`
	HarnessID       string    `json:"harness_id,omitempty"`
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
	ThinkingLevel   string    `json:"thinking_level"`
	ThinkingLabel   string    `json:"thinking_label"`
	Progress        int       `json:"progress"`
	FrameCount      int       `json:"frame_count"`
	EventCount      int       `json:"event_count"`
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
	LocalHostname    string         `json:"local_hostname,omitempty"`
	Ts               string         `json:"ts,omitempty"`
	GeneratedAt      string         `json:"generated_at"`
	ServerTimeMS     int64          `json:"server_time_ms"`
	NotifyBackground *bool          `json:"notify_background,omitempty"`
	ShowProgressBar  *bool          `json:"show_progress_bar,omitempty"`
	UIPrefs          map[string]any `json:"ui_prefs,omitempty"`
	Agents           []LiveAgent    `json:"agents"`
}

type liveHub struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func newLiveHub() *liveHub {
	return &liveHub{subs: map[chan struct{}]struct{}{}}
}

func (h *liveHub) subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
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
	h.mu.Lock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
}

const (
	livePrefsKVKey            = "live_ui_prefs"
	liveNotifyBackgroundKVKey = "live_notify_background"
)

func (s *Server) loadLocalLivePrefs(ctx context.Context) map[string]any {
	raw, ok, err := s.store.GetPref(ctx, livePrefsKVKey)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil || len(m) == 0 {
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

func (s *Server) saveLocalUIPrefsPatch(ctx context.Context, patch map[string]any, showProgressBar *bool) (map[string]any, error) {
	merged := s.loadLocalLivePrefs(ctx)
	if merged == nil {
		merged = map[string]any{}
	}
	for k, v := range patch {
		if len(k) > 64 {
			continue
		}
		merged[k] = v
	}
	if showProgressBar != nil {
		merged["showProgressBar"] = *showProgressBar
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	if err := s.store.SetPref(ctx, livePrefsKVKey, string(encoded)); err != nil {
		return nil, err
	}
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
	notifyBg := s.loadLocalNotifyBackground(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"notify_background": notifyBg,
		"show_progress_bar": spb,
		"ui_prefs":          prefs,
	})
}

func (s *Server) handlePostLivePreferences(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var body struct {
		NotifyBackground     *bool           `json:"notify_background"`
		ShowProgressBar      *bool           `json:"show_progress_bar"`
		ShowProgressBarCamel *bool           `json:"showProgressBar"`
		UIPrefs              json.RawMessage `json:"ui_prefs"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	valPtr := body.ShowProgressBar
	if valPtr == nil {
		valPtr = body.ShowProgressBarCamel
	}
	trimmedPrefs := strings.TrimSpace(string(body.UIPrefs))
	hasUIPrefs := trimmedPrefs != "" && trimmedPrefs != "null"
	if valPtr == nil && !hasUIPrefs && body.NotifyBackground == nil {
		writeJSONErr(w, http.StatusBadRequest, "notify_background, show_progress_bar, or ui_prefs is required")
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
	if hasUIPrefs || valPtr != nil {
		merged, err = s.saveLocalUIPrefsPatch(r.Context(), patch, valPtr)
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
	s.hub.notify()
	spb, _ := merged["showProgressBar"].(bool)
	notifyBg := s.loadLocalNotifyBackground(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"notify_background": notifyBg,
		"show_progress_bar": spb,
		"ui_prefs":          merged,
	})
}

func (s *Server) buildLiveSnapshot(ctx context.Context, baseURL string) (LiveSnapshot, error) {
	runs, err := s.store.ListRuns(ctx, ListFilter{Limit: 30})
	if err != nil {
		return LiveSnapshot{}, err
	}
	now := time.Now().UTC()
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

		stage, stageLabel, stageColor, activity := inferStage(r, evs, frames, st.StepStatus)
		thinkLevel, thinkLabel := inferThinkingLevel(r.Model, r.ThoughtCount, r.OutputTokens)
		prog := 100
		if running {
			work := r.EventCount + r.FrameCount*2
			prog = 12 + work*7
			if prog > 92 {
				prog = 92
			}
		}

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
		harness := firstNonEmpty(r.Harness, st.Harness)
		harnessLink := refineLocalHarnessLink(contract.ResolveLiveHarnessLink(harness, r.SessionID, r.ConversationID, r.Workspace, true), r.ConversationID, r.Workspace)
		wsOut := contract.CleanLocalWorkspacePath(r.Workspace)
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
			Model:           firstNonEmpty(r.Model, st.Model),
			Harness:         harness,
			ConversationID:  r.ConversationID,
			Workspace:       wsOut,
			GitRepo:         r.GitRepo,
			GitBranch:       r.GitBranch,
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
			StageColor:      stageColor,
			Activity:        activity,
			ThinkingLevel:   thinkLevel,
			ThinkingLabel:   thinkLabel,
			Progress:        prog,
			FrameCount:      r.FrameCount,
			EventCount:      r.EventCount,
			ThoughtCount:    r.ThoughtCount,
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

	prefs := s.loadLocalLivePrefs(ctx)
	var spbPtr *bool
	if prefs != nil {
		if v, ok := prefs["showProgressBar"].(bool); ok {
			spb := v
			spbPtr = &spb
		}
	}
	notifyBg := s.loadLocalNotifyBackground(ctx)
	tsNow := now.Format(time.RFC3339Nano)
	return LiveSnapshot{
		Reason:           "snapshot",
		Mode:             "local",
		LocalHostname:    resolveServerLocalHostname(),
		Ts:               tsNow,
		GeneratedAt:      tsNow,
		ServerTimeMS:     now.UnixMilli(),
		NotifyBackground: &notifyBg,
		ShowProgressBar:  spbPtr,
		UIPrefs:          prefs,
		Agents:           agents,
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

func inferStage(r RunRecord, evs []StoredEvent, frames []contract.StoredFrame, stepStatus string) (stage, label, color, activity string) {
	if r.Finalized {
		if r.Killed {
			return "stopped", "Stopped", "#f59e0b", ""
		}
		if stepStatus == contract.StepStatusError || strings.Contains(strings.ToLower(r.Status), "fail") || strings.Contains(strings.ToLower(r.Outcome), "error") {
			return "failed", "Failed", "#ef4444", r.OutcomeDetail
		}
		return "completed", "Done", "#34d399", ""
	}
	if stepStatus == contract.StepStatusWaitingForUser || contract.IsWaitingForUserStatus(r.Status) {
		return "waiting_for_user", "Waiting for you", "#f59e0b", "Awaiting input"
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
			return "capturing", "Capturing screen", "#38bdf8", firstNonEmpty(lastFrame.URL, lastFrame.WindowTitle, lastFrame.Trigger)
		}
	}
	if lastEv != nil {
		switch lastEv.Kind {
		case "thought":
			return "thinking", "Thinking", "#a78bfa", trimOneLine(lastEv.Text, 80)
		case "tool_call":
			return "running_tool", "Running " + firstNonEmpty(lastEv.ToolName, "tool"), "#f59e0b", trimOneLine(lastEv.Args, 80)
		case "tool_result":
			return "synthesizing", "Reviewing result", "#34d399", firstNonEmpty(lastEv.ToolName, "tool")
		case "assistant_response":
			return "synthesizing", "Responding", "#34d399", trimOneLine(lastEv.Text, 80)
		case "user_prompt":
			return "reading_prompt", "Reading prompt", "#60a5fa", trimOneLine(lastEv.Text, 80)
		}
	}
	return "thinking", "Thinking", "#a78bfa", ""
}

func inferThinkingLevel(model string, thoughts int, outTok int64) (string, string) {
	m := strings.ToLower(model)
	switch {
	case thoughts >= 4 || outTok > 3000:
		return "high", "Deep thinking"
	case thoughts >= 1 || strings.Contains(m, "pro") || strings.Contains(m, "opus") || strings.Contains(m, "o3"):
		return "medium", "Thinking"
	default:
		return "standard", "Standard"
	}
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
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}
