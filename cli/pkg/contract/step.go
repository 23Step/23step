package contract

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// StepSchema is the version field on /s/<id>.json.
// v4 renames the top-level run document to 23step.run/v4 and adds session/agent metadata.
const (
	RunSchema  = "23step.run/v4"
	StepSchema = RunSchema
)

// Visibility of a step link.
const (
	VisPrivate = "private"
	VisSquad   = "squad"
	VisTeam    = "team"
	VisOrg     = "org"
	VisPublic  = "public"
)

// Step terminal and live execution statuses.
const (
	StepStatusRunning        = "running"
	StepStatusWaitingForUser = "waiting_for_user"
	StepStatusCompleted      = "completed"
	StepStatusQuotaExceeded  = "quota_exceeded"
	StepStatusStoppedByUser  = "stopped_by_user"
	StepStatusError          = "error"
	// StepStatusInactive is a run that went quiet without a clean finish.
	StepStatusInactive = "inactive_timeout"
	// ManualCompletedDetail marks a run explicitly forced to completed by the user
	// from the live widget so reconcilers/OTLP hooks do not reopen it and trailing
	// AskUserQuestion events do not keep it in waiting_for_user.
	ManualCompletedDetail = "Completed manually"
)

// IsManualCompletedOutcome reports whether outcome/detail represents a run
// explicitly forced to the completed state by the user.
func IsManualCompletedOutcome(outcome, detail string) bool {
	return strings.EqualFold(strings.TrimSpace(outcome), StepStatusCompleted) &&
		strings.EqualFold(strings.TrimSpace(detail), ManualCompletedDetail)
}

// Share ties a step link to a run. The share id is not the run id.
// An empty Visibility on an older object means private.
type Share struct {
	ShareID    string `json:"share_id"`
	RunID      string `json:"run_id"`
	CreatedAt  string `json:"created_at"`
	OwnerEmail string `json:"owner_email,omitempty"`
	Visibility string `json:"visibility,omitempty"`
	CodeStamp  bool   `json:"code_stamp,omitempty"`
}

// Per-step retention override modes.
const (
	RetentionModeDefault = "default"
	RetentionModeDays    = "days"
	RetentionModeForever = "forever"
)

// ShareResponse is returned by POST /runs/{id}/share and PATCH /s/{id}.
type ShareResponse struct {
	ShareID         string `json:"share_id"`
	RunURL          string `json:"run_url,omitempty"`
	StepURL         string `json:"step_url"`
	Visibility      string `json:"visibility"`
	Discoverability string `json:"discoverability,omitempty"`
	Owner           string `json:"owner,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	UpdatedRuns     int    `json:"updated_runs,omitempty"`
	RetentionMode   string `json:"retention_mode,omitempty"`
	RetentionDays   *int   `json:"retention_days,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	ExpiresInDays   *int   `json:"expires_in_days,omitempty"`
	ExpiresLabel    string `json:"expires_label,omitempty"`
}

// MaxAnnotationBytes is the largest annotation PUT body.
const MaxAnnotationBytes = 256 << 10

// Annotation is the per-frame drawing, pinned notes, and optional caption.
// Version is the server's write counter. Clients send it back as If-Match.
type Annotation struct {
	Seq     int      `json:"seq"`
	Comment string   `json:"comment,omitempty"`
	Strokes []Stroke `json:"strokes"`
	Notes   []Pin    `json:"notes"`
	Version int      `json:"version"`
}

// Stroke is one pen, arrow, rectangle, or text note.
// Pen uses points. Arrow uses x,y,x2,y2. Rect uses x,y,w,h. Text uses x,y,text.
// Size is the text height as a fraction of the frame. Coordinates are 0 to 1.
type Stroke struct {
	ID     string       `json:"id,omitempty"`
	Tool   string       `json:"tool"`
	Color  string       `json:"color"`
	Points [][2]float64 `json:"points,omitempty"`
	X      float64      `json:"x,omitempty"`
	Y      float64      `json:"y,omitempty"`
	W      float64      `json:"w,omitempty"`
	H      float64      `json:"h,omitempty"`
	X2     float64      `json:"x2,omitempty"`
	Y2     float64      `json:"y2,omitempty"`
	Text   string       `json:"text,omitempty"`
	Size   float64      `json:"size,omitempty"`
}

// Pin is a comment anchored to one frame. On image frames, X and Y are
// fractions of the image. On text frames, SelectedText holds the exact text
// selection the comment is anchored to.
type Pin struct {
	ID             string  `json:"id"`
	Author         string  `json:"author"`
	Text           string  `json:"text"`
	SelectedText   string  `json:"selected_text,omitempty"`
	SelectionStart int     `json:"selection_start,omitempty"`
	SelectionEnd   int     `json:"selection_end,omitempty"`
	Field          string  `json:"field,omitempty"`
	CreatedAt      string  `json:"created_at"`
	X              float64 `json:"x"`
	Y              float64 `json:"y"`
}

// FeedbackItem is one live review item (text-frame pin, image-frame pin,
// frame comment, or step comment) delivered through the daemon to agent hooks.
type FeedbackItem struct {
	ID             string   `json:"id"`
	RunID          string   `json:"run_id"`
	ShareID        string   `json:"share_id,omitempty"`
	StepURL        string   `json:"step_url,omitempty"`
	Kind           string   `json:"kind"`
	FrameKind      string   `json:"frame_kind"`
	EventKind      string   `json:"event_kind,omitempty"`
	EventID        string   `json:"event_id,omitempty"`
	Field          string   `json:"field,omitempty"`
	Seq            int      `json:"seq"`
	TimelineSeq    int      `json:"timeline_seq,omitempty"`
	Branch         string   `json:"branch,omitempty"`
	Comment        string   `json:"comment"`
	SelectedText   string   `json:"selected_text,omitempty"`
	SelectionStart int      `json:"selection_start,omitempty"`
	SelectionEnd   int      `json:"selection_end,omitempty"`
	X              *float64 `json:"x,omitempty"`
	Y              *float64 `json:"y,omitempty"`
	PixelX         *int     `json:"pixel_x,omitempty"`
	PixelY         *int     `json:"pixel_y,omitempty"`
	Region         string   `json:"region,omitempty"`
	StrokeCount    int      `json:"stroke_count,omitempty"`
	Author         string   `json:"author,omitempty"`
	CreatedAt      string   `json:"created_at,omitempty"`
	FrameTs        string   `json:"frame_ts,omitempty"`
	App            string   `json:"app,omitempty"`
	WindowTitle    string   `json:"window_title,omitempty"`
	URL            string   `json:"url,omitempty"`
	Trigger        string   `json:"trigger,omitempty"`
	ToolName       string   `json:"tool_name,omitempty"`
	Model          string   `json:"model,omitempty"`
	Harness        string   `json:"harness,omitempty"`
	Hostname       string   `json:"hostname,omitempty"`
	Command        string   `json:"command,omitempty"`
	Cwd            string   `json:"cwd,omitempty"`
	ArtifactName   string   `json:"artifact_name,omitempty"`
}

// PRSyncPluginBadge describes one active session plugin's deterministic link,
// live 24px SVG status badge, and rich PR preview SVG endpoint attached by PR Sync.
type PRSyncPluginBadge struct {
	PluginID   string `json:"plugin_id"`
	Name       string `json:"name"`
	Label      string `json:"label"`
	Trailer    string `json:"trailer"`
	URL        string `json:"url"`
	BadgeURL   string `json:"badge_url"`
	PreviewURL string `json:"preview_url,omitempty"`
}

// PRSyncInfo carries structured PR Sync configuration and links for the active
// foreground session so local hooks can cache web toggles, refresh instructions
// on commit/PR turns, and auto-attach missing PR footers via gh/glab.
type PRSyncInfo struct {
	Enabled           bool                `json:"enabled"`
	State             string              `json:"state"`
	IncludeCommits    bool                `json:"include_commits,omitempty"`
	IncludePRs        bool                `json:"include_prs,omitempty"`
	IncludeStepLink   bool                `json:"include_step_link,omitempty"`
	IncludeLastLookBadge bool                `json:"include_lastlook_badge,omitempty"`
	IncludePRPreviews bool                `json:"include_pr_previews,omitempty"`
	StepURL           string              `json:"step_url,omitempty"`
	StepBadgeURL      string              `json:"step_badge_url,omitempty"`
	LastLookURL          string              `json:"lastlook_url,omitempty"`
	LastLookBadgeURL     string              `json:"lastlook_badge_url,omitempty"`
	PluginBadges      []PRSyncPluginBadge `json:"plugin_badges,omitempty"`
	PluginPreviews    []PRSyncPluginBadge `json:"plugin_previews,omitempty"`
}

// FeedbackResponse is returned by GET /runs/{id}/feedback.
type FeedbackResponse struct {
	RunID   string         `json:"run_id"`
	ShareID string         `json:"share_id,omitempty"`
	StepURL string         `json:"step_url,omitempty"`
	PRSync  *PRSyncInfo    `json:"pr_sync,omitempty"`
	Items   []FeedbackItem `json:"items"`
}

// Comment is a step-level note, not tied to a frame.
type Comment struct {
	ID        string `json:"id"`
	Author    string `json:"author"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// Thread is the step-level discussion stored beside the run.
type Thread struct {
	Version  int       `json:"version"`
	Comments []Comment `json:"comments"`
}

// CommandEntry is a shell command on the step timeline. It has no image.
type CommandEntry struct {
	Seq          int        `json:"seq"`
	Kind         string     `json:"kind"`
	Command      string     `json:"command"`
	Truncated    bool       `json:"truncated,omitempty"`
	Redacted     bool       `json:"redacted,omitempty"`
	Cwd          string     `json:"cwd,omitempty"`
	Shell        string     `json:"shell,omitempty"`
	Hostname     string     `json:"hostname,omitempty"`
	ExitCode     *int       `json:"exit_code,omitempty"`
	StartedAt    string     `json:"started_at"`
	DurationMS   *int       `json:"duration_ms,omitempty"`
	Note         string     `json:"description,omitempty"`
	Annotations  Annotation `json:"annotations"`
	Branch       string     `json:"branch,omitempty"`
	ParentBranch string     `json:"parent_branch,omitempty"`
	ForkKind     string     `json:"fork_kind,omitempty"`
	ForkSeq      int        `json:"fork_seq,omitempty"`
	ForkBranch   string     `json:"fork_branch,omitempty"`
	Join         bool       `json:"join,omitempty"`
	ReceivedAt   string     `json:"received_at,omitempty"`
}

// StepFrame is one frame in the machine-readable step document.
type StepFrame struct {
	Seq          int        `json:"seq"`
	Trigger      string     `json:"trigger"`
	Ts           string     `json:"ts"`
	X            int        `json:"x"`
	Y            int        `json:"y"`
	WindowTitle  string     `json:"window_title"`
	App          string     `json:"app"`
	URL          string     `json:"url,omitempty"`
	Hostname     string     `json:"hostname,omitempty"`
	Button       *int       `json:"button,omitempty"`
	KeyCategory  string     `json:"key_category,omitempty"`
	Source       string     `json:"source,omitempty"`
	Description  string     `json:"description,omitempty"`
	ImageURL     string     `json:"image_url"`
	ThumbURL     string     `json:"thumb_url,omitempty"`
	Annotations  Annotation `json:"annotations"`
	Branch       string     `json:"branch,omitempty"`
	ParentBranch string     `json:"parent_branch,omitempty"`
	ForkKind     string     `json:"fork_kind,omitempty"`
	ForkSeq      int        `json:"fork_seq,omitempty"`
	ForkBranch   string     `json:"fork_branch,omitempty"`
	Join         bool       `json:"join,omitempty"`
	ReceivedAt   string     `json:"received_at,omitempty"`
	Monitor        *Monitor   `json:"monitor,omitempty"`
	Element        *Element   `json:"element,omitempty"`
	Artifact       *Artifact  `json:"artifact,omitempty"`
	Width          int        `json:"width,omitempty"`
	Height         int        `json:"height,omitempty"`
	SHA256         string     `json:"sha256,omitempty"`
	PHash          string     `json:"phash,omitempty"`
	IdenticalToSeq int        `json:"identical_to_seq,omitempty"`
	DOMSnapshot    string     `json:"dom_snapshot,omitempty"`
}

// StepDocument is the body of GET /s/<id>.json and of Accept: application/json.
type StepDocument struct {
	Schema          string         `json:"schema"`
	ShareID         string         `json:"share_id"`
	RunURL          string         `json:"run_url,omitempty"`
	StepURL         string         `json:"step_url"`
	RunID           string         `json:"run_id"`
	RunName         string         `json:"run_name,omitempty"`
	Harness         string         `json:"harness,omitempty"`
	Hostname        string         `json:"hostname,omitempty"`
	ConversationID  string         `json:"conversation_id,omitempty"`
	SessionTitle    string         `json:"session_title,omitempty"`
	AgentName       string         `json:"agent_name,omitempty"`
	AgentRole       string         `json:"agent_role,omitempty"`
	Killed          bool           `json:"killed,omitempty"`
	GitRepo         string         `json:"git_repo,omitempty"`
	GitBranch       string         `json:"git_branch,omitempty"`
	Workspace       string         `json:"workspace,omitempty"`
	CommitReady     bool                 `json:"commit_ready,omitempty"`
	CommitBranch    string               `json:"commit_branch,omitempty"`
	FollowUp        *FollowUpAction      `json:"followup,omitempty"`
	ScreenW         int            `json:"screen_w"`
	ScreenH         int            `json:"screen_h"`
	Scale           float64        `json:"scale"`
	Finalized       bool           `json:"finalized"`
	Source          string         `json:"source,omitempty"`
	Visibility      string         `json:"visibility"`
	Discoverability string         `json:"discoverability,omitempty"`
	Owner           string         `json:"owner,omitempty"`
	Viewer          string         `json:"viewer,omitempty"`
	CanWrite        bool                 `json:"can_write"`
	CanManage       bool                 `json:"can_manage"`
	Comments        []Comment            `json:"comments"`
	UserQuestions   []UserQuestionRecord `json:"user_questions,omitempty"`
	AskIn23step     *bool                `json:"ask_in_23step,omitempty"`
	AgentNote       string         `json:"agent_note,omitempty"`
	Frames          []StepFrame    `json:"frames"`
	Commands        []CommandEntry `json:"commands,omitempty"`
	Events          []TraceEvent   `json:"events,omitempty"`
	EventsDeferred  bool           `json:"events_deferred,omitempty"`
	PreviewURL      string         `json:"preview_url,omitempty"`
	Sheets            []StepSheet    `json:"sheets,omitempty"`
	CorrelationID     string         `json:"correlation_id,omitempty"`
	Prompt            string         `json:"prompt,omitempty"`
	PromptRedacted    bool           `json:"prompt_redacted,omitempty"`
	PromptTruncated   bool           `json:"prompt_truncated,omitempty"`
	PromptAnnotations *Annotation    `json:"prompt_annotations,omitempty"`
	SessionID         string         `json:"session_id,omitempty"`
	IsBackground      bool           `json:"is_background,omitempty"`
	BackgroundKind    string         `json:"background_kind,omitempty"`
	PreviousRunID   string         `json:"previous_run_id,omitempty"`
	NextRunID       string         `json:"next_run_id,omitempty"`
	PreviousStepID         string        `json:"previous_step_id,omitempty"`
	NextStepID             string        `json:"next_step_id,omitempty"`
	PreviousURL            string        `json:"previous_url,omitempty"`
	NextURL                string        `json:"next_url,omitempty"`
	Session                []SessionStep `json:"session,omitempty"`
	SessionVisibility      string        `json:"session_visibility,omitempty"`
	SessionDiscoverability string        `json:"session_discoverability,omitempty"`
	SessionMixedVisibility bool          `json:"session_mixed_visibility,omitempty"`
	SessionRunCount        int           `json:"session_run_count,omitempty"`
	Branches               []Branch      `json:"branches,omitempty"`
	ExpiresAt               string         `json:"expires_at,omitempty"`
	ExpiresInDays           *int           `json:"expires_in_days,omitempty"`
	ExpiresLabel            string         `json:"expires_label,omitempty"`
	RetentionMode           string         `json:"retention_mode,omitempty"`
	RetentionDays           *int           `json:"retention_days,omitempty"`
	OrgRetentionDays        *int           `json:"org_retention_days,omitempty"`
	OrgRetentionForever     bool           `json:"org_retention_forever,omitempty"`
	RetentionMaxDays        int            `json:"retention_max_days,omitempty"`
	CanKeepForever          bool           `json:"can_keep_forever,omitempty"`
	CanChangeRetention      bool           `json:"can_change_retention,omitempty"`
	RetentionDisabledReason string         `json:"retention_disabled_reason,omitempty"`
	TokenUsage      *TokenUsage    `json:"token_usage,omitempty"`
	CreatedAt        string         `json:"created_at,omitempty"`
	FinalizedAt      string         `json:"finalized_at,omitempty"`
	Running          bool           `json:"running"`
	RunStatus        string         `json:"run_status,omitempty"`
	RunStatusLabel   string         `json:"run_status_label,omitempty"`
	StepStatus       string         `json:"step_status"`
	StepStatusLabel  string         `json:"step_status_label"`
	StepStatusDetail string         `json:"step_status_detail,omitempty"`
	DurationMS       int64          `json:"duration_ms"`
	DurationLabel    string         `json:"duration_label,omitempty"`
	LiveStartMS      int64          `json:"live_start_ms,omitempty"`
	LastLookSubscribed  bool           `json:"lastlook_subscribed,omitempty"`
	LastLookEnabled     bool           `json:"lastlook_enabled,omitempty"`
	LastLookSessionID   string         `json:"lastlook_session_id,omitempty"`
	LastLookStatus      string         `json:"lastlook_status,omitempty"`
	LastLookVerdict     string         `json:"lastlook_verdict,omitempty"`
	LastLookURL         string         `json:"lastlook_url,omitempty"`
}

// StepDelta is an incremental live update to a StepDocument when the prefix
// [0:BaseFrames], [0:BaseCommands], [0:BaseEvents] matches the client's digest.
type StepDelta struct {
	Delta          bool           `json:"delta"`
	BaseFrames     int            `json:"base_frames"`
	BaseCommands   int            `json:"base_commands"`
	BaseEvents     int            `json:"base_events"`
	AppendFrames   []StepFrame    `json:"append_frames,omitempty"`
	AppendCommands []CommandEntry `json:"append_commands,omitempty"`
	AppendEvents   []TraceEvent   `json:"append_events,omitempty"`
	Meta           StepDocument   `json:"meta"`
}

// BuildStepDelta constructs an incremental delta from doc starting at (fc, cc, ec).
func BuildStepDelta(doc StepDocument, fc, cc, ec int) StepDelta {
	meta := doc
	meta.Frames = nil
	meta.Commands = nil
	meta.Events = nil
	var appFrames []StepFrame
	if fc < len(doc.Frames) {
		appFrames = doc.Frames[fc:]
	}
	var appCmds []CommandEntry
	if cc < len(doc.Commands) {
		appCmds = doc.Commands[cc:]
	}
	var appEvents []TraceEvent
	if ec < len(doc.Events) {
		appEvents = doc.Events[ec:]
	}
	return StepDelta{
		Delta:          true,
		BaseFrames:     fc,
		BaseCommands:   cc,
		BaseEvents:     ec,
		AppendFrames:   appFrames,
		AppendCommands: appCmds,
		AppendEvents:   appEvents,
		Meta:           meta,
	}
}

func fnv1aByte(h uint32, b byte) uint32 {
	h ^= uint32(b)
	return h * 0x01000193
}

func fnv1aASCII(h uint32, s string, limit int) uint32 {
	fed := 0
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 128 {
			h = fnv1aByte(h, b)
			fed++
			if limit > 0 && fed >= limit {
				break
			}
		}
	}
	return h
}

// StepPrefixDigest computes a deterministic 8-hex FNV-1a digest over the prefix
// [0:fc], [0:cc], [0:ec] of doc using pure ASCII tokens and UTF-8 byte lengths
// so Go and browser JavaScript produce identical digests.
func StepPrefixDigest(doc StepDocument, fc, cc, ec int) (string, bool) {
	if fc < 0 || cc < 0 || ec < 0 || fc > len(doc.Frames) || cc > len(doc.Commands) || ec > len(doc.Events) {
		return "", false
	}
	h := uint32(0x811c9dc5)
	h = fnv1aASCII(h, "v1|"+strconv.Itoa(fc)+"|"+strconv.Itoa(cc)+"|"+strconv.Itoa(ec)+"\n", 0)
	for i := 0; i < fc; i++ {
		f := doc.Frames[i]
		br := f.Branch
		if br == "" {
			br = "main"
		}
		h = fnv1aASCII(h, "F|"+strconv.Itoa(f.Seq)+"|", 0)
		h = fnv1aASCII(h, br, 64)
		h = fnv1aASCII(h, "|"+strconv.Itoa(f.Annotations.Version)+"|"+strconv.Itoa(f.IdenticalToSeq)+"|"+strconv.Itoa(len(f.Description))+"|", 0)
		h = fnv1aASCII(h, f.Description, 64)
		h = fnv1aByte(h, '\n')
	}
	for i := 0; i < cc; i++ {
		c := doc.Commands[i]
		br := c.Branch
		if br == "" {
			br = "main"
		}
		exitStr := "_"
		if c.ExitCode != nil {
			exitStr = strconv.Itoa(*c.ExitCode)
		}
		durStr := "_"
		if c.DurationMS != nil {
			durStr = strconv.Itoa(*c.DurationMS)
		}
		h = fnv1aASCII(h, "C|"+strconv.Itoa(c.Seq)+"|", 0)
		h = fnv1aASCII(h, br, 64)
		h = fnv1aASCII(h, "|"+exitStr+"|"+durStr+"|"+strconv.Itoa(c.Annotations.Version)+"|"+strconv.Itoa(len(c.Note))+"|", 0)
		h = fnv1aASCII(h, c.Note, 64)
		h = fnv1aByte(h, '\n')
	}
	for i := 0; i < ec; i++ {
		ev := doc.Events[i]
		annVer := 0
		if ev.Annotations != nil {
			annVer = ev.Annotations.Version
		}
		h = fnv1aASCII(h, "E|", 0)
		h = fnv1aASCII(h, ev.ID, 96)
		h = fnv1aByte(h, '|')
		h = fnv1aASCII(h, ev.Kind, 32)
		h = fnv1aByte(h, '|')
		h = fnv1aASCII(h, ev.Status, 32)
		h = fnv1aByte(h, '|')
		h = fnv1aASCII(h, ev.Model, 64)
		argsLen := len(ev.Args)
		if ev.ArgsDeferred && ev.ArgsBytes > 0 {
			argsLen = ev.ArgsBytes
		}
		resLen := len(ev.Result)
		if ev.ResultDeferred && ev.ResultBytes > 0 {
			resLen = ev.ResultBytes
		}
		h = fnv1aASCII(h, "|"+strconv.FormatInt(ev.DurationMS, 10)+"|"+strconv.FormatInt(ev.TotalTokens, 10)+"|"+strconv.Itoa(annVer)+"|"+strconv.Itoa(len(ev.Text))+"|"+strconv.Itoa(argsLen)+"|"+strconv.Itoa(resLen)+"|", 0)
		h = fnv1aASCII(h, ev.Text, 64)
		h = fnv1aByte(h, '\n')
	}
	return fmt.Sprintf("%08x", h), true
}

// TokenUsage summarizes LLM token consumption across a step or telemetry event.
type TokenUsage struct {
	InputTokens     int64 `json:"input_tokens,omitempty"`
	OutputTokens    int64 `json:"output_tokens,omitempty"`
	CacheReadTokens int64 `json:"cache_read_tokens,omitempty"`
	TotalTokens     int64 `json:"total_tokens"`
}

// StepSheet is one 2×2 page of frames, commands, and telemetry cards.
type StepSheet struct {
	N               int      `json:"n"`
	Seqs            []int    `json:"seqs"`
	Kinds           []string `json:"kinds,omitempty"`
	Labels          []string `json:"labels,omitempty"`
	TimelineIndexes []int    `json:"timeline_indexes,omitempty"`
	URL             string   `json:"url"`
	Width           int      `json:"width"`
	Height          int      `json:"height"`
}

// TraceEvent is one agent prompt, response, thought, or tool call.
type TraceEvent struct {
	ID              string      `json:"id"`
	Kind            string      `json:"kind"`
	Ts              string      `json:"ts"`
	DurationMS      int64       `json:"duration_ms,omitempty"`
	ToolName        string      `json:"tool_name,omitempty"`
	Harness         string      `json:"harness,omitempty"`
	Model           string      `json:"model,omitempty"`
	Hostname        string      `json:"hostname,omitempty"`
	Status          string      `json:"status,omitempty"`
	Text            string      `json:"text,omitempty"`
	Args            string      `json:"args,omitempty"`
	ArgsDeferred    bool        `json:"args_deferred,omitempty"`
	ArgsBytes       int         `json:"args_bytes,omitempty"`
	Result          string      `json:"result,omitempty"`
	ResultDeferred  bool        `json:"result_deferred,omitempty"`
	ResultBytes     int         `json:"result_bytes,omitempty"`
	InputTokens     int64       `json:"input_tokens,omitempty"`
	OutputTokens    int64       `json:"output_tokens,omitempty"`
	CacheReadTokens int64       `json:"cache_read_tokens,omitempty"`
	TotalTokens     int64       `json:"total_tokens,omitempty"`
	Truncated       bool        `json:"truncated,omitempty"`
	Redacted        bool        `json:"redacted,omitempty"`
	Annotations     *Annotation `json:"annotations,omitempty"`
}

// ResolveTotalTokens computes total tokens when only component counts are set.
func ResolveTotalTokens(inTok, cacheTok, outTok, totalTok int64) int64 {
	if totalTok > 0 {
		if sum := inTok + outTok; totalTok < sum {
			return sum
		}
		return totalTok
	}
	sum := inTok + cacheTok + outTok
	if sum < 0 {
		return 0
	}
	return sum
}

// FormatTokenCount formats a token count compactly (e.g., 842, 1.5k, 14.3k, 1.2M).
func FormatTokenCount(n int64) string {
	if n <= 0 {
		return "0"
	}
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	if n < 1_000_000 {
		s := strconv.FormatFloat(float64(n)/1000.0, 'f', 1, 64)
		return strings.TrimSuffix(s, ".0") + "k"
	}
	s := strconv.FormatFloat(float64(n)/1_000_000.0, 'f', 1, 64)
	return strings.TrimSuffix(s, ".0") + "M"
}

// FormatTokenInt formats an integer with comma separators (e.g., 14,295).
func FormatTokenInt(n int64) string {
	if n < 0 {
		n = 0
	}
	raw := strconv.FormatInt(n, 10)
	if len(raw) <= 3 {
		return raw
	}
	var b strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
	}
	for i := rem; i < len(raw); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}

// FormatTokenSummary returns a compact pill label (e.g., "14.3k tokens"), or "" when zero.
func FormatTokenSummary(total int64) string {
	if total <= 0 {
		return ""
	}
	if total == 1 {
		return "1 token"
	}
	return FormatTokenCount(total) + " tokens"
}

// FormatTokenBreakdown returns a full breakdown string for tooltips and metadata.
func FormatTokenBreakdown(inTok, cacheTok, outTok, totalTok int64) string {
	total := ResolveTotalTokens(inTok, cacheTok, outTok, totalTok)
	if total <= 0 {
		return ""
	}
	unit := " tokens"
	if total == 1 {
		unit = " token"
	}
	base := FormatTokenInt(total) + unit
	var parts []string
	if inTok > 0 || outTok > 0 || cacheTok > 0 {
		if inTok > 0 || outTok > 0 {
			parts = append(parts, FormatTokenInt(inTok)+" in")
		}
		if cacheTok > 0 {
			parts = append(parts, FormatTokenInt(cacheTok)+" cached")
		}
		if inTok > 0 || outTok > 0 {
			parts = append(parts, FormatTokenInt(outTok)+" out")
		}
	}
	if len(parts) == 0 {
		return base
	}
	return base + " (" + strings.Join(parts, " · ") + ")"
}

// EntrySpan is a timestamped interval on a step timeline.
type EntrySpan struct {
	Start time.Time
	End   time.Time
}

// EntrySpanFromTS builds an EntrySpan from an RFC3339 timestamp and optional duration in ms.
func EntrySpanFromTS(ts string, durationMS int64) (EntrySpan, bool) {
	start, ok := ParseStepTime(ts)
	if !ok {
		return EntrySpan{}, false
	}
	end := start
	if durationMS > 0 {
		end = start.Add(time.Duration(durationMS) * time.Millisecond)
	}
	return EntrySpan{Start: start, End: end}, true
}

// ParseStepTime parses an RFC3339 or RFC3339Nano timestamp.
func ParseStepTime(s string) (time.Time, bool) {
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

// ComputeStepTiming returns the step duration in milliseconds.
//
// Duration is the span from the first event to the last event. A finalized
// run on the same clock extends the end to finalizedAt when that is later,
// so a quiet tail after the last frame still counts. Live runs do not grow
// with the wall clock; the viewer and MCP share this value. liveStartMS is
// the first event, or the created time when there are no events yet, for a
// run that is still open. Finalized runs leave it 0.
func ComputeStepTiming(createdAt string, finalized bool, finalizedAt string, spans []EntrySpan, now time.Time) (durationMS int64, liveStartMS int64) {
	created, hasCreated := ParseStepTime(createdAt)
	finAt, hasFinAt := ParseStepTime(finalizedAt)
	var minStart, maxEnd time.Time
	hasEntries := false
	for _, sp := range spans {
		if sp.Start.IsZero() {
			continue
		}
		end := sp.End
		if end.Before(sp.Start) {
			end = sp.Start
		}
		if !hasEntries || sp.Start.Before(minStart) {
			minStart = sp.Start
		}
		if !hasEntries || end.After(maxEnd) {
			maxEnd = end
		}
		hasEntries = true
	}
	if !hasEntries {
		if finalized && hasFinAt && hasCreated && !finAt.Before(created) {
			return finAt.Sub(created).Milliseconds(), 0
		}
		if !finalized && hasCreated {
			live := created.UnixMilli()
			if !now.IsZero() && now.UnixMilli() < live {
				live = now.UnixMilli()
			}
			return 0, live
		}
		return 0, 0
	}
	sameClock := false
	if hasCreated {
		diff := created.Sub(minStart)
		if diff < 0 {
			diff = -diff
		}
		sameClock = diff <= 10*time.Minute
	}
	end := maxEnd
	if finalized && hasFinAt && sameClock && finAt.After(end) && finAt.Sub(minStart) <= 24*time.Hour {
		end = finAt
	}
	if end.After(minStart) {
		durationMS = end.Sub(minStart).Milliseconds()
	}
	if !finalized {
		if hasEntries {
			liveStartMS = minStart.UnixMilli()
		} else if hasCreated {
			liveStartMS = created.UnixMilli()
		}
		if liveStartMS > 0 && !now.IsZero() && now.UnixMilli() < liveStartMS {
			liveStartMS = now.UnixMilli()
		}
	}
	return durationMS, liveStartMS
}

// FormatStepDuration formats a step duration in compact human-readable form
// (e.g. "<1s", "4s", "2m 05s", "1h 04m").
func FormatStepDuration(ms int64, running bool) string {
	if ms < 0 {
		ms = 0
	}
	if !running && ms > 0 && ms < 1000 {
		return "<1s"
	}
	sec := ms / 1000
	if sec < 60 {
		return strconv.FormatInt(sec, 10) + "s"
	}
	if sec < 3600 {
		m := sec / 60
		s := sec % 60
		return fmt.Sprintf("%dm %02ds", m, s)
	}
	if sec < 86400 {
		h := sec / 3600
		m := (sec % 3600) / 60
		if running {
			s := sec % 60
			return fmt.Sprintf("%dh %02dm %02ds", h, m, s)
		}
		return fmt.Sprintf("%dh %02dm", h, m)
	}
	d := sec / 86400
	h := (sec % 86400) / 3600
	return fmt.Sprintf("%dd %dh", d, h)
}

// FormatStepStatusLabel returns the human-facing label for a step status code.
func FormatStepStatusLabel(status string) string {
	switch status {
	case StepStatusRunning:
		return "Running"
	case StepStatusWaitingForUser:
		return "Waiting for user"
	case StepStatusQuotaExceeded:
		return "Out of quota"
	case StepStatusStoppedByUser:
		return "Stopped by user"
	case StepStatusError:
		return "Failed"
	case StepStatusInactive:
		return "Inactive"
	default:
		return "Completed"
	}
}

func cleanOutcomeDetail(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	redacted, _, _ := RedactTrace(s)
	return CleanAgentNote(redacted)
}

func isQuotaCode(s string) bool {
	switch s {
	case "quota_exceeded", "out_of_quota", "quota", "rate_limit", "rate_limited",
		"rate_limit_exceeded", "insufficient_quota", "max_token_budget_exceeded",
		"token_budget_exceeded", "resource_exhausted", "429":
		return true
	}
	return false
}

func isQuotaText(s string) bool {
	if s == "" {
		return false
	}
	for _, needle := range []string{
		"quota",
		"resource_exhausted",
		"resource exhausted",
		"rate limit",
		"rate_limit",
		"ratelimit",
		"too many requests",
		"max_token_budget",
		"token budget",
		"usage limit",
		"spending limit",
		"credit balance",
		"out of credits",
		"billing limit",
		"http 429",
		"status 429",
		"code 429",
		"error 429",
		": 429",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func isUserStopCode(s string) bool {
	switch s {
	case "stopped_by_user", "user_canceled", "user_cancelled", "canceled", "cancelled",
		"aborted", "interrupted", "user_abort", "stopped", "sigint", "killed", "sigkill", "sigterm":
		return true
	}
	return false
}

func isUserStopText(s string) bool {
	if s == "" {
		return false
	}
	for _, needle := range []string{
		"stopped by user",
		"canceled by user",
		"cancelled by user",
		"user_canceled",
		"user_cancelled",
		"user canceled",
		"user cancelled",
		"user aborted",
		"aborted by user",
		"interrupted by user",
		"user interrupted",
		"stream was interrupted",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func isErrorCode(s string) bool {
	switch s {
	case "error", "status_code_error", "failed", "failure",
		"max_invocations", "max_forced_invocations":
		return true
	}
	return false
}

func isNormalCompletionCode(s string) bool {
	switch s {
	case "completed", "complete", "ok", "done", "success",
		"no_tool_call", "terminal_step_type", "injected_response",
		"end_turn", "stop", "stop_sequence",
		"status_code_ok", "status_code_unset":
		return true
	}
	return false
}

// ClassifyStepOutcome maps raw hook, finalize, or OTLP status/error fields into
// a canonical terminal step status ("completed", "quota_exceeded",
// "stopped_by_user", or "error") and a redacted, length-capped detail string.
func ClassifyStepOutcome(outcome, status, reason string) (canonical, detail string) {
	detail = cleanOutcomeDetail(reason)
	out := strings.ToLower(strings.TrimSpace(outcome))
	st := strings.ToLower(strings.TrimSpace(status))
	rs := strings.ToLower(detail)

	switch {
	case isQuotaCode(out) || isQuotaCode(st) || isQuotaText(out) || isQuotaText(st) || isQuotaText(rs):
		if detail == "" {
			if st == "max_token_budget_exceeded" || out == "max_token_budget_exceeded" {
				detail = "Token budget exceeded"
			} else if st == "resource_exhausted" || out == "resource_exhausted" {
				detail = "Resource quota exhausted"
			}
		}
		return StepStatusQuotaExceeded, detail

	case isUserStopCode(out) || isUserStopCode(st) || isUserStopText(out) || isUserStopText(st) || isUserStopText(rs):
		if detail == "" {
			if st == "killed" || out == "killed" || st == "sigkill" || st == "sigterm" {
				detail = "Killed"
			} else if st == "user_canceled" || st == "user_cancelled" || st == "aborted" {
				detail = "Stopped by user"
			}
		}
		return StepStatusStoppedByUser, detail

	case out == StepStatusInactive || st == "inactive_timeout":
		if detail == "" {
			detail = "Inactive timeout"
		}
		return StepStatusInactive, detail

	case isErrorCode(out) || isErrorCode(st):
		if detail == "" && (st == "max_invocations" || st == "max_forced_invocations") {
			detail = "Maximum agent invocations reached"
		}
		return StepStatusError, detail

	case isNormalCompletionCode(out):
		return StepStatusCompleted, detail

	case out == "" && isNormalCompletionCode(st):
		return StepStatusCompleted, detail

	case out == "" && st == "" && detail != "":
		return StepStatusError, detail
	}
	return StepStatusCompleted, detail
}

// LastTraceAskUserQuestion reports whether the final timeline moment of a run
// is an unanswered user-question or permission-prompt event (with no newer command).
// Passive screenshot frames (maxFrameNS) do not clear waiting_for_user because
// background timer/browser/window captures continue while the user reads or answers.
func LastTraceAskUserQuestion(events []TraceEvent, maxFrameNS, maxCmdNS int64) (detail string, ok bool) {
	_ = maxFrameNS
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Kind == "session" && !IsWaitingForUserStatus(ev.Status) {
			continue
		}
		if !IsWaitingForUserEvent(ev) {
			return "", false
		}
		if askT, okT := ParseStepTime(ev.Ts); okT {
			askNS := askT.UnixNano()
			if maxCmdNS > 0 && maxCmdNS > askNS {
				return "", false
			}
		}
		return ExtractAskUserQuestionSummary(ev.Args, ev.Text), true
	}
	return "", false
}

// ResolveRunStatus determines the live or terminal status of a run, surfacing
// "Killed" when the agent/subagent was explicitly killed.
func ResolveRunStatus(finalized, killed bool, manifestOutcome, manifestDetail string, events []TraceEvent) (status, label, detail string) {
	return ResolveRunStatusAt(finalized, killed, manifestOutcome, manifestDetail, events, 0, 0)
}

// ResolveRunStatusAt is like ResolveRunStatus but also checks maxFrameNS and
// maxCmdNS so a newer frame or command supersedes a prior AskUserQuestion call.
func ResolveRunStatusAt(finalized, killed bool, manifestOutcome, manifestDetail string, events []TraceEvent, maxFrameNS, maxCmdNS int64) (status, label, detail string) {
	status, label, detail = ResolveStepStatusAt(finalized, manifestOutcome, manifestDetail, events, maxFrameNS, maxCmdNS)
	if finalized && killed {
		if status == StepStatusCompleted || status == StepStatusWaitingForUser || status == StepStatusStoppedByUser {
			status = StepStatusStoppedByUser
			label = "Killed"
			if detail == "" || detail == "Stopped by user" {
				detail = "Killed"
			}
		}
	}
	return status, label, detail
}

// ResolveStepStatus determines the live or terminal status of a run from its
// finalized state, stored manifest outcome, and recorded OTLP trace events.
// Mid-turn tool errors followed by normal agent continuation remain "completed".
func ResolveStepStatus(finalized bool, manifestOutcome, manifestDetail string, events []TraceEvent) (status, label, detail string) {
	return ResolveStepStatusAt(finalized, manifestOutcome, manifestDetail, events, 0, 0)
}

// ResolveStepStatusAt determines the live or terminal status of a run, treating
// an unanswered AskUserQuestion tool_call at the end of the timeline as
// StepStatusWaitingForUser.
func ResolveStepStatusAt(finalized bool, manifestOutcome, manifestDetail string, events []TraceEvent, maxFrameNS, maxCmdNS int64) (status, label, detail string) {
	if !finalized {
		if qDet, ok := LastTraceAskUserQuestion(events, maxFrameNS, maxCmdNS); ok {
			return StepStatusWaitingForUser, FormatStepStatusLabel(StepStatusWaitingForUser), qDet
		}
		return StepStatusRunning, FormatStepStatusLabel(StepStatusRunning), ""
	}
	if strings.TrimSpace(manifestOutcome) != "" {
		st, det := ClassifyStepOutcome(manifestOutcome, "", manifestDetail)
		if st == StepStatusCompleted && !IsManualCompletedOutcome(manifestOutcome, manifestDetail) {
			if qDet, ok := LastTraceAskUserQuestion(events, maxFrameNS, maxCmdNS); ok {
				return StepStatusWaitingForUser, FormatStepStatusLabel(StepStatusWaitingForUser), qDet
			}
		}
		return st, FormatStepStatusLabel(st), det
	}

	// Fallback for OTLP-only or daemon-finalized runs: inspect trailing session
	// events (such as Stop hooks) and the final substantive event on the run.
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Kind != "session" {
			continue
		}
		stRaw := strings.TrimSpace(ev.Status)
		txtRaw := strings.TrimSpace(ev.Text)
		if stRaw == "" && txtRaw == "" {
			continue
		}
		stLow := strings.ToLower(stRaw)
		if (stLow == "ok" || stLow == "status_code_unset" || stLow == "status_code_ok") && txtRaw == "" {
			continue
		}
		if IsWaitingForUserStatus(stRaw) {
			continue
		}
		st, det := ClassifyStepOutcome("", stRaw, txtRaw)
		if st != StepStatusCompleted {
			return st, FormatStepStatusLabel(st), det
		}
		if isNormalCompletionCode(stLow) {
			break
		}
	}

	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Kind == "session" && strings.TrimSpace(ev.Text) == "" && strings.TrimSpace(ev.Status) == "" {
			continue
		}
		stLow := strings.ToLower(strings.TrimSpace(ev.Status))
		if isQuotaCode(stLow) || isQuotaText(stLow) {
			st, det := ClassifyStepOutcome("", ev.Status, firstNonEmpty(ev.Text, ev.Result))
			return st, FormatStepStatusLabel(st), det
		}
		if isUserStopCode(stLow) || isUserStopText(stLow) {
			st, det := ClassifyStepOutcome("", ev.Status, firstNonEmpty(ev.Text, ev.Result))
			return st, FormatStepStatusLabel(st), det
		}
		if (ev.Kind == "session" || ev.Kind == "assistant_response" || ev.Kind == "user_prompt") && isErrorCode(stLow) {
			st, det := ClassifyStepOutcome("", ev.Status, ev.Text)
			return st, FormatStepStatusLabel(st), det
		}
		break
	}

	if qDet, ok := LastTraceAskUserQuestion(events, maxFrameNS, maxCmdNS); ok {
		return StepStatusWaitingForUser, FormatStepStatusLabel(StepStatusWaitingForUser), qDet
	}

	det := cleanOutcomeDetail(manifestDetail)
	return StepStatusCompleted, FormatStepStatusLabel(StepStatusCompleted), det
}

// IsTraceErrorStatus reports whether a trace event status marks an error moment.
func IsTraceErrorStatus(status string) bool {
	st := strings.ToLower(strings.TrimSpace(status))
	if st == "" {
		return false
	}
	return strings.Contains(st, "err") ||
		strings.Contains(st, "fail") ||
		strings.Contains(st, "deny") ||
		strings.Contains(st, "denied") ||
		isErrorCode(st)
}

// ResolveStepErrorCounts combines tool, shell command, and runtime trace error
// counts for a step, ensuring a step whose terminal status is StepStatusError
// always reflects at least 1 error even when no individual moment carried one.
func ResolveStepErrorCounts(toolErrors, failedCommands, otherTraceErrors int, stepStatus string) (total, toolErrs, cmdErrs, runtimeErrs int) {
	if toolErrors > 0 {
		toolErrs = toolErrors
	}
	if failedCommands > 0 {
		cmdErrs = failedCommands
	}
	if otherTraceErrors > 0 {
		runtimeErrs = otherTraceErrors
	}
	total = toolErrs + cmdErrs + runtimeErrs
	if total == 0 && stepStatus == StepStatusError {
		runtimeErrs = 1
		total = 1
	}
	return total, toolErrs, cmdErrs, runtimeErrs
}

// FormatErrorCount formats a step error count as a compact pill label
// (e.g. "0 errors", "1 error", "3 errors").
func FormatErrorCount(total int) string {
	if total <= 0 {
		return "0 errors"
	}
	if total == 1 {
		return "1 error"
	}
	return FormatTokenInt(int64(total)) + " errors"
}

// FormatErrorBreakdown returns a human-readable tooltip breakdown of run errors.
func FormatErrorBreakdown(toolErrors, failedCommands, otherTraceErrors int, stepStatus string) string {
	total, toolErrs, cmdErrs, runtimeErrs := ResolveStepErrorCounts(toolErrors, failedCommands, otherTraceErrors, stepStatus)
	if total <= 0 {
		return "No errors recorded in this run"
	}
	var parts []string
	if toolErrs == 1 {
		parts = append(parts, "1 tool error")
	} else if toolErrs > 1 {
		parts = append(parts, FormatTokenInt(int64(toolErrs))+" tool errors")
	}
	if cmdErrs == 1 {
		parts = append(parts, "1 failed command")
	} else if cmdErrs > 1 {
		parts = append(parts, FormatTokenInt(int64(cmdErrs))+" failed commands")
	}
	if runtimeErrs == 1 {
		parts = append(parts, "1 runtime error")
	} else if runtimeErrs > 1 {
		parts = append(parts, FormatTokenInt(int64(runtimeErrs))+" runtime errors")
	}
	base := FormatErrorCount(total) + " in this run"
	if len(parts) == 0 {
		return base
	}
	return base + " (" + strings.Join(parts, " · ") + ")"
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// SessionStep is one run (prompt or linked background task) in an agent session, in created order.
type SessionStep struct {
	ID              string `json:"id"`
	ShareID         string `json:"share_id,omitempty"`
	Name            string `json:"name,omitempty"`
	Hostname        string `json:"hostname,omitempty"`
	AgentName       string `json:"agent_name,omitempty"`
	AgentRole       string `json:"agent_role,omitempty"`
	Killed          bool   `json:"killed,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
	RunURL          string `json:"run_url,omitempty"`
	URL             string `json:"step_url,omitempty"`
	Current         bool   `json:"current,omitempty"`
	PreviousRunID   string `json:"previous_run_id,omitempty"`
	PreviousStepID  string `json:"previous_step_id,omitempty"`
	IsBackground    bool   `json:"is_background,omitempty"`
	BackgroundKind  string `json:"background_kind,omitempty"`
	Visibility      string `json:"visibility,omitempty"`
	Discoverability string `json:"discoverability,omitempty"`
	Finalized       bool   `json:"finalized,omitempty"`
	RunStatus       string `json:"run_status,omitempty"`
	RunStatusLabel  string `json:"run_status_label,omitempty"`
	StepStatus      string `json:"step_status,omitempty"`
	StepStatusLabel string `json:"step_status_label,omitempty"`
	DurationLabel   string `json:"duration_label,omitempty"`
}

// Fork names the entry a branch split from.
type Fork struct {
	Kind   string `json:"kind"`
	Branch string `json:"branch,omitempty"`
	Seq    int    `json:"seq"`
}

// Branch is one actor line in a step.
type Branch struct {
	ID     string `json:"id"`
	Parent string `json:"parent,omitempty"`
	Fork   *Fork  `json:"fork,omitempty"`
	Join   bool   `json:"join,omitempty"`
}

// NewShareID returns 32 hex characters from 16 random bytes.
func NewShareID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidShareID reports whether id is the unguessable step-link form.
func ValidShareID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// ShareKey is the object that maps a step link to a run.
func ShareKey(shareID string) string { return "shares/" + shareID + ".json" }

// RunShareKey remembers the step link created for a run.
func RunShareKey(runID string) string { return "runs/" + runID + "/share.json" }

// CommentsKey is the step-level discussion.
func CommentsKey(runID string) string { return "runs/" + runID + "/comments.json" }

// TeamConfigKey is the optional allowlist object in the same bucket.
func TeamConfigKey() string { return "config/team.json" }

// ValidVisibility reports whether v is a known step visibility.
func ValidVisibility(v string) bool {
	return v == VisPrivate || v == VisSquad || v == VisTeam || v == VisOrg || v == VisPublic
}

// Discoverability controls whether a step appears in shared Squad, Team, or Org step lists.
const (
	DiscHidden = "hidden"
	DiscSquad  = "squad"
	DiscTeam   = "team"
	DiscOrg    = "org"
)

func ValidDiscoverability(v string) bool {
	return v == DiscHidden || v == DiscSquad || v == DiscTeam || v == DiscOrg
}

func visibilityRank(vis string) int {
	switch vis {
	case VisSquad:
		return 1
	case VisTeam:
		return 2
	case VisOrg:
		return 3
	case VisPublic:
		return 4
	default:
		return 0
	}
}

func discoverabilityRank(disc string) int {
	switch disc {
	case DiscSquad:
		return 1
	case DiscTeam:
		return 2
	case DiscOrg:
		return 3
	default:
		return 0
	}
}

// VisibilityAllowsDiscoverability reports whether disc is valid for vis.
func VisibilityAllowsDiscoverability(vis, disc string) bool {
	if !ValidVisibility(vis) || !ValidDiscoverability(disc) {
		return false
	}
	return discoverabilityRank(disc) <= visibilityRank(vis)
}

// ClampDiscoverability lowers disc so it never exceeds vis.
func ClampDiscoverability(vis, disc string) string {
	if !ValidDiscoverability(disc) {
		return DiscHidden
	}
	if VisibilityAllowsDiscoverability(vis, disc) {
		return disc
	}
	switch visibilityRank(vis) {
	case 2:
		return DiscTeam
	case 1:
		return DiscSquad
	default:
		return DiscHidden
	}
}

// CommandAnnotationKey stores drawings, comments, and pins for a shell command.
func CommandAnnotationKey(runID string, seq int) string {
	return fmt.Sprintf("runs/%s/command-annotations/%06d.json", runID, seq)
}

// EventAnnotationKey stores drawings, comments, and pins for a telemetry event.
func EventAnnotationKey(runID, eventID string) string {
	sum := sha256.Sum256([]byte(eventID))
	return fmt.Sprintf("runs/%s/event-annotations/%x.json", runID, sum[:16])
}

// PromptAnnotationKey stores drawings, comments, and pins for a step's initial prompt.
func PromptAnnotationKey(runID string) string {
	return "runs/" + runID + "/prompt-annotations.json"
}

// AnnotationKey is the per-frame drawing, outside the frames/ sidecar listing.
func AnnotationKey(runID string, seq int) string {
	return fmt.Sprintf("runs/%s/annotations/%06d.json", runID, seq)
}

// LegacyAnnotationKey is the previous location. Reads still accept it so a
// drawing saved before the move is not dropped. Writes go to AnnotationKey.
func LegacyAnnotationKey(runID string, seq int) string {
	return fmt.Sprintf("runs/%s/frames/%06d.annotations.json", runID, seq)
}

// ValidateAnnotation checks a client-supplied drawing.
func ValidateAnnotation(a Annotation, seq int) (Annotation, error) {
	if a.Seq != seq {
		return a, fmt.Errorf("seq does not match the frame")
	}
	a.Comment = cleanText(a.Comment, 2000)
	if len(a.Strokes) > 100 {
		return a, fmt.Errorf("too many strokes")
	}
	if a.Strokes == nil {
		a.Strokes = []Stroke{}
	}
	for i, s := range a.Strokes {
		switch s.Tool {
		case "pen", "arrow", "rect", "text":
		default:
			return a, fmt.Errorf("unknown tool")
		}
		if !validColor(s.Color) {
			return a, fmt.Errorf("color must be #rrggbb")
		}
		if s.Tool == "pen" {
			if len(s.Points) < 2 || len(s.Points) > 4000 {
				return a, fmt.Errorf("pen stroke needs 2 to 4000 points")
			}
			for _, pt := range s.Points {
				if !norm(pt[0]) || !norm(pt[1]) {
					return a, fmt.Errorf("point out of range")
				}
			}
		}
		if s.Tool == "arrow" || s.Tool == "rect" || s.Tool == "text" {
			if !norm(s.X) || !norm(s.Y) {
				return a, fmt.Errorf("origin out of range")
			}
		}
		if s.Tool == "arrow" && (!norm(s.X2) || !norm(s.Y2)) {
			return a, fmt.Errorf("arrow end out of range")
		}
		if s.Tool == "rect" && (s.W < 0 || s.H < 0 || s.X+s.W > 1.01 || s.Y+s.H > 1.01) {
			return a, fmt.Errorf("rectangle out of range")
		}
		if s.Tool == "text" {
			s.Text = cleanText(s.Text, 280)
			if s.Text == "" {
				return a, fmt.Errorf("text note is empty")
			}
			if s.Size != 0 && (s.Size < 0.01 || s.Size > 0.3) {
				return a, fmt.Errorf("text size out of range")
			}
		}
		if s.ID != "" && !ValidObjectID(s.ID) {
			return a, fmt.Errorf("bad stroke id")
		}
		a.Strokes[i] = s
	}
	if a.Notes == nil {
		a.Notes = []Pin{}
	}
	return a, nil
}

// ValidObjectID reports whether id can be stored on a stroke, pin, or comment.
func ValidObjectID(id string) bool {
	if len(id) < 4 || len(id) > 40 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// ReconcilePins keeps authorship of existing pins and stamps new ones.
func ReconcilePins(prev, next []Pin, author, now string) ([]Pin, error) {
	if len(next) > 100 {
		return nil, fmt.Errorf("too many pins")
	}
	if next == nil {
		next = []Pin{}
	}
	old := map[string]Pin{}
	for _, p := range prev {
		if p.ID != "" {
			old[p.ID] = p
		}
	}
	seen := map[string]struct{}{}
	out := make([]Pin, 0, len(next))
	for _, p := range next {
		p.Text = cleanPinText(p.Text, 2000)
		if p.Text == "" {
			return nil, fmt.Errorf("pin text is empty")
		}
		p.SelectedText = cleanPinText(p.SelectedText, 4000)
		p.Field = cleanText(p.Field, 64)
		if p.SelectionStart < 0 {
			p.SelectionStart = 0
		}
		if p.SelectionEnd < p.SelectionStart {
			p.SelectionStart = 0
			p.SelectionEnd = 0
		}
		if p.X < 0 || p.X > 1 || p.Y < 0 || p.Y > 1 {
			return nil, fmt.Errorf("pin is out of range")
		}
		if prevPin, ok := old[p.ID]; ok && ValidObjectID(p.ID) {
			if _, dup := seen[p.ID]; dup {
				return nil, fmt.Errorf("duplicate pin")
			}
			seen[p.ID] = struct{}{}
			p.Author = prevPin.Author
			p.CreatedAt = prevPin.CreatedAt
			if p.SelectedText == "" && prevPin.SelectedText != "" {
				p.SelectedText = prevPin.SelectedText
				p.SelectionStart = prevPin.SelectionStart
				p.SelectionEnd = prevPin.SelectionEnd
			}
			if p.Field == "" && prevPin.Field != "" {
				p.Field = prevPin.Field
			}
		} else {
			if author == "" {
				return nil, fmt.Errorf("sign in required")
			}
			if !ValidObjectID(p.ID) {
				id, err := NewObjectID()
				if err != nil {
					return nil, err
				}
				p.ID = id
			}
			if _, dup := seen[p.ID]; dup {
				return nil, fmt.Errorf("duplicate pin")
			}
			seen[p.ID] = struct{}{}
			p.Author = author
			p.CreatedAt = now
		}
		out = append(out, p)
	}
	return out, nil
}

// ValidateTextFramePins ensures every pin on a text frame (command, telemetry
// event, or prompt) is anchored to non-empty selected text.
func ValidateTextFramePins(pins []Pin) error {
	for _, p := range pins {
		if strings.TrimSpace(p.SelectedText) == "" {
			return fmt.Errorf("text frame pins require selected_text")
		}
	}
	return nil
}

// ImageRegion describes a normalized 0..1 image coordinate as a 3x3 region label.
func ImageRegion(x, y float64) string {
	v := "middle"
	switch {
	case y < 0.34:
		v = "top"
	case y > 0.66:
		v = "bottom"
	}
	h := "center"
	switch {
	case x < 0.34:
		h = "left"
	case x > 0.66:
		h = "right"
	}
	if v == "middle" && h == "center" {
		return "center"
	}
	return v + "-" + h
}

// NewObjectID returns a short unguessable id.
func NewObjectID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func validColor(c string) bool {
	if len(c) != 7 || c[0] != '#' {
		return false
	}
	for _, r := range c[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func norm(v float64) bool {
	return v >= -0.02 && v <= 1.02
}
