package localserver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step-client/cli/pkg/contract"
)

// LiveShot matches desktop/main.js and desktop/renderer.js latest_shot schema.
type LiveShot struct {
	Seq      int    `json:"seq"`
	ImageURL string `json:"image_url"`
	ThumbURL string `json:"thumb_url"`
	FullURL  string `json:"full_url,omitempty"`
	Caption  string `json:"caption,omitempty"`
	Trigger  string `json:"trigger,omitempty"`
	Ts       string `json:"ts,omitempty"`
}

// LiveAgent matches the real-time agent payload consumed by 23step Overlay.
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
	InputTokens     int64     `json:"input_tokens"`
	CacheReadTokens int64     `json:"cache_read_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	TotalTokens     int64     `json:"total_tokens"`
	TokenSummary    string    `json:"token_summary"`
	LatestShot      *LiveShot `json:"latest_shot,omitempty"`
}

// LiveSnapshot is returned by GET /app/live/snapshot and SSE event: snapshot.
type LiveSnapshot struct {
	Mode         string      `json:"mode"`
	GeneratedAt  string      `json:"generated_at"`
	ServerTimeMS int64       `json:"server_time_ms"`
	Agents       []LiveAgent `json:"agents"`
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
		man, _ := s.store.GetManifest(ctx, r.ID)

		running := !r.Finalized
		createdMS := r.CreatedUnix / int64(time.Millisecond)
		endMS := now.UnixMilli()
		if r.Finalized && r.UpdatedUnix > 0 {
			endMS = r.UpdatedUnix / int64(time.Millisecond)
		}
		durMS := endMS - createdMS
		if durMS < 0 {
			durMS = 0
		}

		stage, stageLabel, stageColor, activity := inferStage(r, evs, man.Frames)
		status := r.Status
		if status == "" {
			if running {
				status = "running"
			} else {
				status = contract.StepStatusCompleted
			}
		}
		statusLabel := humanStatus(status, running)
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

		stepURL := baseURL + "/s/" + r.ID
		sessURL := baseURL + "/?session=" + r.SessionID

		var latest *LiveShot
		if len(man.Frames) > 0 {
			lf := man.Frames[len(man.Frames)-1]
			capText := lf.Description
			if capText == "" && lf.Element != nil && lf.Element.Name != "" {
				capText = fmt.Sprintf("%s %s", lf.Trigger, lf.Element.Name)
			}
			if capText == "" {
				capText = firstNonEmpty(lf.URL, lf.WindowTitle, lf.Trigger)
			}
			latest = &LiveShot{
				Seq:      lf.Seq,
				ThumbURL: fmt.Sprintf("/runs/%s/thumb/%d", r.ID, lf.Seq),
				ImageURL: fmt.Sprintf("/runs/%s/frames/%d", r.ID, lf.Seq),
				FullURL:  fmt.Sprintf("/runs/%s/frames/%d", r.ID, lf.Seq),
				Caption:  capText,
				Trigger:  lf.Trigger,
				Ts:       lf.Ts,
			}
		}

		agents = append(agents, LiveAgent{
			RunID:           r.ID,
			ShareID:         r.ID,
			SessionID:       r.SessionID,
			SessionTitle:    r.SessionTitle,
			SessionURL:      sessURL,
			SessionWebURL:   sessURL,
			PreviousRunID:   r.PreviousRunID,
			PreviousStepID:  r.PreviousRunID,
			IsBackground:    r.IsBackground,
			BackgroundKind:  r.BackgroundKind,
			AgentName:       r.AgentName,
			AgentRole:       r.AgentRole,
			Killed:          r.Killed,
			RunURL:          stepURL,
			StepURL:         stepURL,
			WebURL:          stepURL,
			Label:           label,
			Prompt:          r.Prompt,
			Visibility:      "local",
			IsMine:          true,
			OwnerEmail:      "local",
			Hostname:        r.Hostname,
			Model:           r.Model,
			Harness:         r.Harness,
			CreatedAt:       r.CreatedAt,
			CreatedUnixMS:   createdMS,
			LiveStartMS:     createdMS,
			DurationMS:      durMS,
			DurationLabel:   formatDurationMS(durMS),
			Running:         running,
			Finalized:       r.Finalized,
			Status:          status,
			StatusLabel:     statusLabel,
			StatusDetail:    r.OutcomeDetail,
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
			InputTokens:     r.InputTokens,
			CacheReadTokens: r.CacheReadTokens,
			OutputTokens:    r.OutputTokens,
			TotalTokens:     r.TotalTokens,
			TokenSummary:    formatTokens(r.TotalTokens),
			LatestShot:      latest,
		})
	}
	return LiveSnapshot{
		Mode:         "local",
		GeneratedAt:  now.Format(time.RFC3339Nano),
		ServerTimeMS: now.UnixMilli(),
		Agents:       agents,
	}, nil
}

func inferStage(r RunRecord, evs []StoredEvent, frames []contract.StoredFrame) (stage, label, color, activity string) {
	if r.Finalized {
		if r.Killed {
			return "stopped", "Stopped", "#f59e0b", ""
		}
		if strings.Contains(strings.ToLower(r.Status), "fail") || strings.Contains(strings.ToLower(r.Outcome), "error") {
			return "failed", "Failed", "#ef4444", r.OutcomeDetail
		}
		return "completed", "Done", "#34d399", ""
	}
	if contract.IsWaitingForUserStatus(r.Status) {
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

func humanStatus(status string, running bool) string {
	if running {
		if contract.IsWaitingForUserStatus(status) {
			return "Waiting"
		}
		return "Live"
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "error":
		return "Failed"
	case "stopped", "canceled", "user_canceled":
		return "Stopped"
	default:
		return "Completed"
	}
}

func formatDurationMS(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	secs := ms / 1000
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	rem := secs % 60
	if mins < 60 {
		return fmt.Sprintf("%dm %ds", mins, rem)
	}
	return fmt.Sprintf("%dh %dm", mins/60, mins%60)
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
