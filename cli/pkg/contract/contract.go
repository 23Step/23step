// Package contract is the HTTP API shared by the daemon and the server.
package contract

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxSeq is the per-run frame cap. Object names are keyed by seq, so this
	// is also the maximum number of distinct frames a run can hold.
	MaxSeq = 5000

	// SignedURLTTL is the lifetime of a V4 signed PUT.
	SignedURLTTL = 15 * time.Minute

	// ImageContentType is bound into the signed PUT. The daemon must send it exactly.
	ImageContentType = "image/png"

	// ThumbContentType is bound into the signed PUT for compressed frame thumbnails.
	ThumbContentType = "image/jpeg"

	// ThumbMaxWidth and ThumbMaxHeight bound the resized frame thumbnail copy
	// shared by the live widget and the steps list.
	ThumbMaxWidth    = 720
	ThumbMaxHeight   = 450
	ThumbJPEGQuality = 78

	// GenerationMatchHeader is signed into the PUT. A value of 0 creates the
	// object only when it does not already exist. A repeat PUT then returns 412,
	// which the daemon treats as success.
	GenerationMatchHeader = "x-goog-if-generation-match"
	GenerationMatchValue  = "0"
)

// Triggers the server accepts.
const (
	TriggerClick = "click"
	TriggerKey   = "key"
	TriggerTimer = "timer"
	// TriggerArtifact marks a frame that is an agent output artifact (an image
	// or a rendered markdown page) rather than a screen capture.
	TriggerArtifact = "artifact"
)

// Artifact frames live on the main timeline in a reserved seq range above
// ArtifactSeqBase so they never collide with seqs the capture daemon assigns.
const ArtifactSeqBase = 4000

// Artifact kinds.
const (
	ArtifactMarkdown = "markdown"
	ArtifactImage    = "image"
)

// MaxArtifactText is the largest markdown source the server accepts.
const MaxArtifactText = 256 << 10

// Artifact describes an agent output file shown as one or more frames.
// Text is the markdown source. It is only kept on the first page.
type Artifact struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Page  int    `json:"page,omitempty"`
	Pages int    `json:"pages,omitempty"`
	Text  string `json:"text,omitempty"`
}

// ArtifactRequest is the body of POST /runs/{id}/artifacts. Markdown sends
// Text; an image sends PNG bytes (base64 in JSON).
type ArtifactRequest struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Ts       string `json:"ts,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Text     string `json:"text,omitempty"`
	PNG      []byte `json:"png,omitempty"`
}

// ArtifactResponse lists the frame seqs created for one artifact.
type ArtifactResponse struct {
	Seqs []int `json:"seqs"`
}

// CleanArtifactName keeps a short display name for an artifact file.
func CleanArtifactName(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\\", "/")
	return cleanText(s, 200)
}

func cleanArtifact(a *Artifact) *Artifact {
	if a == nil {
		return nil
	}
	out := *a
	out.Name = CleanArtifactName(out.Name)
	if out.Kind != ArtifactMarkdown && out.Kind != ArtifactImage {
		out.Kind = ArtifactImage
	}
	if out.Page < 0 || out.Page > MaxSeq {
		out.Page = 0
	}
	if out.Pages < 0 || out.Pages > MaxSeq {
		out.Pages = 0
	}
	if len(out.Text) > MaxArtifactText {
		cut := MaxArtifactText
		for cut > 0 && !utf8.RuneStart(out.Text[cut]) {
			cut--
		}
		out.Text = out.Text[:cut]
	}
	out.Text = strings.ToValidUTF8(out.Text, "")
	return &out
}

// Key categories. The daemon never sends the key itself.
const (
	KeyLetter      = "letter"
	KeyDigit       = "digit"
	KeyEnter       = "enter"
	KeyModifier    = "modifier"
	KeySpace       = "space"
	KeyTab         = "tab"
	KeyEscape      = "escape"
	KeyBackspace   = "backspace"
	KeyFunction    = "function"
	KeyNavigation  = "navigation"
	KeyPunctuation = "punctuation"
	KeyOther       = "other"
)

var keyCategories = map[string]struct{}{
	KeyLetter: {}, KeyDigit: {}, KeyEnter: {}, KeyModifier: {},
	KeySpace: {}, KeyTab: {}, KeyEscape: {}, KeyBackspace: {},
	KeyFunction: {}, KeyNavigation: {}, KeyPunctuation: {}, KeyOther: {},
}

// CreateRunRequest is the body of POST /runs.
type CreateRunRequest struct {
	RunID    string  `json:"run_id,omitempty"`
	RunName  string  `json:"run_name,omitempty"`
	Hostname string  `json:"hostname,omitempty"`
	ScreenW  int     `json:"screen_w"`
	ScreenH  int     `json:"screen_h"`
	Scale    float64 `json:"scale"`
	// Source identifies the capture client (e.g. "cdp", "otel"). Empty means the daemon.
	Source string `json:"source,omitempty"`
	// CorrelationID groups a parent agent and its subagents into one run.
	// It is not a session of successive prompts.
	CorrelationID string `json:"correlation_id,omitempty"`
	// Prompt is the user message that started the run. It is redacted and capped.
	Prompt string `json:"prompt,omitempty"`
	// SessionID is the agent conversation. Successive prompts in one session chain.
	SessionID string `json:"session_id,omitempty"`
	// JoinSession attaches to an already-open run for SessionID (such as an active
	// OTLP hook run) instead of creating a duplicate run.
	JoinSession bool `json:"join_session,omitempty"`
	// PreviousStep is an earlier run in the same org and owner. parent_run_id is the same field.
	PreviousStep string `json:"previous_step,omitempty"`
	ParentRunID  string `json:"parent_run_id,omitempty"`
	// IsBackground marks async/background tasks (background commands, subagents, schedules, workflows).
	IsBackground   bool   `json:"is_background,omitempty"`
	BackgroundKind string `json:"background_kind,omitempty"`
	// Session and agent metadata captured from the agent harness / local DB.
	ConversationID string `json:"conversation_id,omitempty"`
	SessionTitle   string `json:"session_title,omitempty"`
	AgentName      string `json:"agent_name,omitempty"`
	AgentRole      string `json:"agent_role,omitempty"`
	Killed         bool   `json:"killed,omitempty"`
	GitRepo        string `json:"git_repo,omitempty"`
	GitBranch      string `json:"git_branch,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	// PromptRedacted and PromptTruncated are set by ValidateCreate.
	PromptRedacted  bool `json:"-"`
	PromptTruncated bool `json:"-"`
}

// CreateRunResponse is returned by POST /runs.
type CreateRunResponse struct {
	RunID     string `json:"run_id"`
	ViewerURL string `json:"viewer_url"`
}

// Run is stored at runs/{id}/run.json.
type Run struct {
	RunID     string  `json:"run_id"`
	RunName   string  `json:"run_name,omitempty"`
	Hostname  string  `json:"hostname,omitempty"`
	ScreenW   int     `json:"screen_w"`
	ScreenH   int     `json:"screen_h"`
	Scale     float64 `json:"scale"`
	CreatedAt string  `json:"created_at"`
	Source    string  `json:"source,omitempty"`
	OrgID     string  `json:"org_id,omitempty"`
}

// Frame is the body of one element in POST /runs/{id}/frames.
//
// Required by the platform contract: seq, trigger, ts, x, y, window_title, app.
// url is optional. button and key_category are optional extensions stored in
// the sidecar so the viewer can label clicks and key bursts without recording
// the key that was pressed.
type Frame struct {
	Seq         int    `json:"seq"`
	Trigger     string `json:"trigger"`
	Ts          string `json:"ts"`
	X           int    `json:"x"`
	Y           int    `json:"y"`
	WindowTitle string `json:"window_title"`
	App         string `json:"app"`
	URL         string `json:"url,omitempty"`
	Hostname    string `json:"hostname,omitempty"`
	Button      *int   `json:"button,omitempty"`
	KeyCategory string `json:"key_category,omitempty"`
	Source      string `json:"source,omitempty"`
	Description string `json:"description,omitempty"`
	NoteOrigin  string `json:"note_origin,omitempty"`
	// Branch is the actor that recorded this frame. Empty means the original single timeline.
	Branch       string `json:"branch,omitempty"`
	ParentBranch string `json:"parent_branch,omitempty"`
	ForkKind     string `json:"fork_kind,omitempty"`
	ForkSeq      int    `json:"fork_seq,omitempty"`
	ForkBranch   string `json:"fork_branch,omitempty"`
	Join         bool   `json:"join,omitempty"`
	// Monitor is the output that was captured. X and Y on the frame are
	// relative to this rectangle, whose X and Y are in root coordinates.
	Monitor *Monitor `json:"monitor,omitempty"`
	// Element is the DOM node under a CDP click or key. It never includes
	// an input value or the key that was pressed.
	Element *Element `json:"element,omitempty"`
	// Artifact is set when Trigger is artifact.
	Artifact *Artifact `json:"artifact,omitempty"`
	// Dimensions, perceptual hash, deduplication pointer, and safe DOM/UI summary.
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	PHash          string `json:"phash,omitempty"`
	IdenticalToSeq int    `json:"identical_to_seq,omitempty"`
	DOMSnapshot    string `json:"dom_snapshot,omitempty"`
}

// RectSpaceScreen is a box mapped onto the full-screen capture.
// RectSpaceViewport is a box in the browser viewport. Headless captures are
// the viewport, so this matches the image. It does not match a full-screen X11 frame.
const (
	RectSpaceScreen   = "screen"
	RectSpaceViewport = "viewport"
)

// ElementRect is a normalized 0..1 bounding box. Space says which image it belongs to.
type ElementRect struct {
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
	Space string  `json:"space,omitempty"`
}

// Element is safe metadata for the node that received a browser event.
type Element struct {
	Tag  string       `json:"tag,omitempty"`
	Role string       `json:"role,omitempty"`
	Type string       `json:"type,omitempty"`
	Name string       `json:"name,omitempty"`
	Rect *ElementRect `json:"rect,omitempty"`
}

// Monitor is one display in root-window coordinates.
type Monitor struct {
	Name  string `json:"name,omitempty"`
	Index int    `json:"index"`
	X     int    `json:"x"`
	Y     int    `json:"y"`
	W     int    `json:"w"`
	H     int    `json:"h"`
}

// FrameUpload is one issued PUT.
type FrameUpload struct {
	Seq            int    `json:"seq"`
	UploadURL      string `json:"upload_url"`
	Object         string `json:"object"`
	ThumbUploadURL string `json:"thumb_upload_url,omitempty"`
	ThumbObject    string `json:"thumb_object,omitempty"`
	Deduplicated   bool   `json:"deduplicated,omitempty"`
}

// BatchFrameRequest is the optional batch body.
type BatchFrameRequest struct {
	Frames []Frame `json:"frames"`
}

// BatchFrameResponse is returned when the client posts {"frames":[...]}.
type BatchFrameResponse struct {
	Frames []FrameUpload `json:"frames"`
}

// StoredFrame is the sidecar document runs/{id}/frames/{seq}.json.
type StoredFrame struct {
	Frame
	Object      string `json:"object"`
	ThumbObject string `json:"thumb_object,omitempty"`
	// ReceivedAt is the server clock when the frame was accepted.
	ReceivedAt string `json:"received_at,omitempty"`
}

// Gap is a hole in the seq sequence. AfterSeq 0 means the run does not start at 1.
type Gap struct {
	AfterSeq int   `json:"after_seq"`
	Missing  []int `json:"missing"`
}

// Manifest is the assembled run document. GET /runs/{id} builds this from
// sidecars whether or not finalize has run. Finalize also writes it to
// runs/{id}/manifest.json.
type Manifest struct {
	RunID         string        `json:"run_id"`
	RunName       string        `json:"run_name,omitempty"`
	Hostname      string        `json:"hostname,omitempty"`
	ScreenW       int           `json:"screen_w"`
	ScreenH       int           `json:"screen_h"`
	Scale         float64       `json:"scale"`
	CreatedAt     string        `json:"created_at,omitempty"`
	Finalized     bool          `json:"finalized"`
	FinalizedAt   string        `json:"finalized_at,omitempty"`
	Outcome       string        `json:"outcome,omitempty"`
	OutcomeDetail string        `json:"outcome_detail,omitempty"`
	Killed        bool          `json:"killed,omitempty"`
	Source        string        `json:"source,omitempty"`
	FrameCount    int           `json:"frame_count"`
	Frames        []StoredFrame `json:"frames"`
	Gaps          []Gap         `json:"gaps"`
}

// FinalizeRequest is the optional JSON body of POST /runs/{id}/finalize.
type FinalizeRequest struct {
	Outcome        string `json:"outcome,omitempty"`
	Status         string `json:"status,omitempty"`
	Reason         string `json:"reason,omitempty"`
	FinalizedAt    string `json:"finalized_at,omitempty"`
	Killed         bool   `json:"killed,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	SessionTitle   string `json:"session_title,omitempty"`
	AgentName      string `json:"agent_name,omitempty"`
	AgentRole      string `json:"agent_role,omitempty"`
	GitRepo        string `json:"git_repo,omitempty"`
	GitBranch      string `json:"git_branch,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
}

// FinalizeResponse is the body of POST /runs/{id}/finalize.
type FinalizeResponse struct {
	OK         bool  `json:"ok"`
	FrameCount int   `json:"frame_count"`
	Gaps       []Gap `json:"gaps"`
}

// NewRunID returns a random UUIDv4. /view is a public capability URL, so the
// id must not be guessable.
func NewRunID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32], nil
}

// ValidActorID is a correlation id or a branch id safe to store and to use in an object name.
// NormalizeBranch treats the original timeline and the explicit main line as the same path.
func NormalizeBranch(s string) string {
	s = strings.TrimSpace(s)
	if s == "main" {
		return ""
	}
	return s
}

func ValidActorID(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// ValidRunID reports whether id is a canonical UUIDv4.
func ValidRunID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, c := range id {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !isHex(byte(c)) {
				return false
			}
		}
	}
	return id[14] == '4' && (id[19] == '8' || id[19] == '9' || id[19] == 'a' || id[19] == 'b')
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}

// PNGKey is the object name the server owns. Seq is the idempotency key, so
// the trigger is not part of the name.
func PNGKey(runID string, seq int) string {
	return FramePNG(runID, "", seq)
}

// FramePNG is the object name for one frame. The main branch keeps the
// original path. Any other branch is stored beside it so seq numbers can repeat.
func FramePNG(runID, branch string, seq int) string {
	if branch == "" || branch == "main" {
		return fmt.Sprintf("runs/%s/frames/%06d.png", runID, seq)
	}
	return fmt.Sprintf("runs/%s/branches/%s/frames/%06d.png", runID, branch, seq)
}

// ThumbKey is the compressed, resized thumbnail copy for a main-timeline frame.
func ThumbKey(runID string, seq int) string {
	return FrameThumb(runID, "", seq)
}

// FrameThumb is the compressed, resized JPEG thumbnail object stored beside one frame.
func FrameThumb(runID, branch string, seq int) string {
	if branch == "" || branch == "main" {
		return fmt.Sprintf("runs/%s/frames/%06d.thumb.jpg", runID, seq)
	}
	return fmt.Sprintf("runs/%s/branches/%s/frames/%06d.thumb.jpg", runID, branch, seq)
}

// SidecarKey is the per-frame metadata object. The file name is exactly
// NNNNNN.json. Annotation objects must not use this pattern.
func SidecarKey(runID string, seq int) string {
	return FrameSidecar(runID, "", seq)
}

// FrameSidecar is the metadata object for one frame.
func FrameSidecar(runID, branch string, seq int) string {
	if branch == "" || branch == "main" {
		return fmt.Sprintf("runs/%s/frames/%06d.json", runID, seq)
	}
	return fmt.Sprintf("runs/%s/branches/%s/frames/%06d.json", runID, branch, seq)
}

func PreviewKey(runID string) string      { return "runs/" + runID + "/preview" }
func PreviewThumbKey(runID string) string { return "runs/" + runID + "/preview-thumb.png" }
func PreviewMetaKey(runID string) string  { return "runs/" + runID + "/preview.json" }

// CardThumbKey is one cached grid-card rendition. width is 720 or 1440.
func CardThumbKey(runID string, width int) string {
	return fmt.Sprintf("runs/%s/card-thumb-%d.png", runID, width)
}

func CardMetaKey(runID string) string { return "runs/" + runID + "/card-thumb.json" }

// TileKey is one cached frame-grid rendition. width is 360 or 720.
// branch is empty for the main timeline.
func TileKey(runID, branch string, seq, width int) string {
	if branch == "" || branch == "main" {
		return fmt.Sprintf("runs/%s/tiles/%d-%d", runID, seq, width)
	}
	return fmt.Sprintf("runs/%s/tiles/%s-%d-%d", runID, branch, seq, width)
}

func TileMetaKey(runID string) string { return "runs/" + runID + "/tiles.json" }

// SheetKey is one cached 2×2 sheet. n is 1-based. width is 1568 or 784.
func SheetKey(runID string, n, width int) string {
	return fmt.Sprintf("runs/%s/sheets/%d-%d", runID, n, width)
}

func SheetMetaKey(runID string) string { return "runs/" + runID + "/sheets.json" }

// IsFrameSidecar reports whether objectName is a frame sidecar.
// Only NNNNNN.json matches. 000015.annotations.json does not.
func IsFrameSidecar(objectName string) bool {
	name := objectName
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if len(name) != 11 || name[6:] != ".json" {
		return false
	}
	for i := 0; i < 6; i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

// RunKey is the run record.
func RunKey(runID string) string {
	return "runs/" + runID + "/run.json"
}

// HeartbeatKey is the daemon liveness stamp for a run.
func HeartbeatKey(runID string) string {
	return "runs/" + runID + "/heartbeat.json"
}

// ManifestKey is the finalized snapshot.
func ManifestKey(runID string) string {
	return "runs/" + runID + "/manifest.json"
}

// ValidateCreate checks POST /runs with PII redaction enabled.
func ValidateCreate(in CreateRunRequest) (CreateRunRequest, error) {
	return ValidateCreatePII(in, true)
}

// ValidateCreatePII checks POST /runs and applies secret redaction plus
// optional PII redaction.
func ValidateCreatePII(in CreateRunRequest, redactPII bool) (CreateRunRequest, error) {
	in.RunName = cleanText(redactText(in.RunName, redactPII), 80)
	in.Hostname = CleanHostname(in.Hostname)
	in.SessionTitle = CleanSessionTitlePII(in.SessionTitle, redactPII)
	src, err := cleanSource(in.Source)
	if err != nil {
		return in, err
	}
	in.Source = src
	if in.ScreenW < 1 || in.ScreenW > 16384 || in.ScreenH < 1 || in.ScreenH > 16384 {
		return in, fmt.Errorf("screen_w and screen_h must be between 1 and 16384")
	}
	if in.Scale <= 0 || in.Scale > 16 {
		return in, fmt.Errorf("scale must be greater than 0 and at most 16")
	}
	in.CorrelationID = strings.TrimSpace(in.CorrelationID)
	if in.CorrelationID != "" && !ValidActorID(in.CorrelationID) {
		return in, fmt.Errorf("correlation_id must be 1-64 letters, digits, _ or -")
	}
	in.RunID = strings.TrimSpace(in.RunID)
	if in.RunID != "" && !ValidRunID(in.RunID) {
		return in, fmt.Errorf("run_id must be a run id")
	}
	in.SessionID = strings.TrimSpace(in.SessionID)
	if in.SessionID != "" && !ValidSessionID(in.SessionID) {
		return in, fmt.Errorf("session_id must be 1-128 letters, digits, _ or -")
	}
	if in.PreviousStep == "" {
		in.PreviousStep = in.ParentRunID
	}
	in.PreviousStep = strings.TrimSpace(in.PreviousStep)
	if in.PreviousStep != "" && !ValidRunID(in.PreviousStep) {
		return in, fmt.Errorf("previous_step must be a run id")
	}
	in.BackgroundKind = strings.ToLower(strings.TrimSpace(in.BackgroundKind))
	if in.BackgroundKind != "" {
		switch in.BackgroundKind {
		case "command", "subagent", "schedule", "workflow", "swarm", "wakeup", "background":
			in.IsBackground = true
		default:
			in.BackgroundKind = "background"
		}
	} else if in.IsBackground {
		in.BackgroundKind = "background"
	}
	in.Prompt, in.PromptRedacted, in.PromptTruncated = PreparePromptPII(in.Prompt, redactPII)
	return in, nil
}

// ValidSessionID is an agent conversation id safe to store.
func ValidSessionID(s string) bool {
	if len(s) < 1 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// ValidateFrame checks one frame with PII redaction enabled. It also trims text fields.
func ValidateFrame(f Frame) (Frame, error) {
	return ValidateFramePII(f, true)
}

// ValidateFramePII checks one frame, applying secret redaction and optional PII redaction.
func ValidateFramePII(f Frame, redactPII bool) (Frame, error) {
	if f.Seq < 1 || f.Seq > MaxSeq {
		return f, fmt.Errorf("seq must be between 1 and %d", MaxSeq)
	}
	switch f.Trigger {
	case TriggerClick, TriggerKey, TriggerTimer, TriggerArtifact:
	default:
		return f, fmt.Errorf("trigger must be click, key, timer, or artifact")
	}
	if f.Trigger == TriggerArtifact {
		f.Artifact = cleanArtifact(f.Artifact)
	} else {
		f.Artifact = nil
	}
	f.Ts = strings.TrimSpace(f.Ts)
	if f.Ts == "" || len(f.Ts) > 64 {
		return f, fmt.Errorf("ts is required")
	}
	if f.X < -100000 || f.X > 100000 || f.Y < -100000 || f.Y > 100000 {
		return f, fmt.Errorf("x and y are out of range")
	}
	if f.Monitor != nil {
		m := *f.Monitor
		m.Name = cleanText(m.Name, 64)
		if m.W < 1 || m.H < 1 || m.W > 16384 || m.H > 16384 || m.X < -100000 || m.X > 100000 || m.Y < -100000 || m.Y > 100000 || m.Index < 0 || m.Index > 64 {
			f.Monitor = nil
		} else {
			f.Monitor = &m
		}
	}
	f.Element = cleanElement(f.Element)
	f.WindowTitle = cleanText(f.WindowTitle, 300)
	f.App = cleanText(f.App, 300)
	f.URL = cleanText(f.URL, 2000)
	f.Hostname = CleanHostname(f.Hostname)
	if f.Button != nil {
		if *f.Button < 1 || *f.Button > 8 {
			return f, fmt.Errorf("button must be between 1 and 8")
		}
	}
	if f.KeyCategory != "" {
		if _, ok := keyCategories[f.KeyCategory]; !ok {
			return f, fmt.Errorf("unknown key_category")
		}
	}
	f.Branch = strings.TrimSpace(f.Branch)
	f.ParentBranch = strings.TrimSpace(f.ParentBranch)
	f.ForkBranch = strings.TrimSpace(f.ForkBranch)
	f.ForkKind = strings.TrimSpace(f.ForkKind)
	if f.Branch != "" && !ValidActorID(f.Branch) {
		return f, fmt.Errorf("branch must be 1-64 letters, digits, _ or -")
	}
	if f.ParentBranch != "" && !ValidActorID(f.ParentBranch) {
		return f, fmt.Errorf("parent_branch must be 1-64 letters, digits, _ or -")
	}
	if f.ForkBranch != "" && !ValidActorID(f.ForkBranch) {
		return f, fmt.Errorf("fork_branch must be 1-64 letters, digits, _ or -")
	}
	if f.ForkSeq < 0 || f.ForkSeq > MaxSeq {
		return f, fmt.Errorf("fork_seq is out of range")
	}
	if f.ForkKind != "" && f.ForkKind != "frame" && f.ForkKind != "command" {
		return f, fmt.Errorf("fork_kind must be frame or command")
	}
	src, err := cleanSource(f.Source)
	if err != nil {
		return f, err
	}
	f.Source = src
	f.Description = CleanAgentNotePII(f.Description, redactPII)
	if f.Description == "" {
		f.NoteOrigin = ""
	} else {
		f.NoteOrigin = CleanOrigin(f.NoteOrigin)
	}
	if f.Width < 0 || f.Width > 16384 || f.Height < 0 || f.Height > 16384 {
		f.Width, f.Height = 0, 0
	}
	f.SHA256 = cleanHexLower(f.SHA256, 64)
	f.PHash = cleanHexLower(f.PHash, 16)
	if f.IdenticalToSeq != 0 {
		if f.IdenticalToSeq < 1 || f.IdenticalToSeq >= f.Seq || f.IdenticalToSeq > MaxSeq {
			return f, fmt.Errorf("identical_to_seq must reference an earlier seq")
		}
	}
	f.DOMSnapshot = CleanDOMSnapshotPII(f.DOMSnapshot, redactPII)
	return f, nil
}

// MaxHostnameRunes bounds a machine hostname.
const MaxHostnameRunes = 255

// CleanHostname strips control characters, redacts credentials/emails, trims
// trailing FQDN dots, and caps a machine hostname at 255 runes.
func CleanHostname(s string) string {
	s = cleanText(s, MaxHostnameRunes*2)
	if s == "" {
		return ""
	}
	red, _ := RedactCommandPII(s, true)
	s = cleanText(red, MaxHostnameRunes)
	s = strings.TrimSpace(strings.TrimRight(s, "."))
	if s == redactedMark {
		return ""
	}
	return s
}

// MaxDOMSnapshotRunes bounds the compact accessibility/DOM text attached to a frame.
const MaxDOMSnapshotRunes = 2048

// CleanDOMSnapshot strips control characters, redacts secrets/emails, and caps length.
func CleanDOMSnapshot(s string) string {
	return CleanDOMSnapshotPII(s, true)
}

// CleanDOMSnapshotPII strips control characters, redacts secrets (and emails
// when redactPII is true), and caps length.
func CleanDOMSnapshotPII(s string, redactPII bool) string {
	s = cleanPinText(s, MaxDOMSnapshotRunes)
	if s == "" {
		return ""
	}
	red, _ := RedactCommandPII(s, redactPII)
	return cleanPinText(red, MaxDOMSnapshotRunes)
}

func cleanHexLower(s string, want int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != want {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if !isHex(s[i]) {
			return ""
		}
	}
	return s
}

func cleanSource(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", nil
	}
	if len(s) > 32 {
		return "", fmt.Errorf("source is too long")
	}
	for _, c := range s {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return "", fmt.Errorf("source must be a short token")
		}
	}
	return s, nil
}

// Gaps returns holes in an ascending seq list. seqs may be unsorted; duplicates
// are ignored. A missing tail is not a gap: the run may still be in progress.
func Gaps(seqs []int) []Gap {
	if len(seqs) == 0 {
		return []Gap{}
	}
	seen := make(map[int]struct{}, len(seqs))
	ordered := make([]int, 0, len(seqs))
	for _, s := range seqs {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		ordered = append(ordered, s)
	}
	sortInts(ordered)
	var gaps []Gap
	prev := 0
	for _, s := range ordered {
		if s > prev+1 {
			missing := make([]int, 0, s-prev-1)
			for m := prev + 1; m < s; m++ {
				missing = append(missing, m)
			}
			gaps = append(gaps, Gap{AfterSeq: prev, Missing: missing})
		}
		prev = s
	}
	if gaps == nil {
		return []Gap{}
	}
	return gaps
}

func sortInts(a []int) {
	// Small and allocation-free. Frames are capped at 5000.
	for i := 1; i < len(a); i++ {
		j := i
		for j > 0 && a[j] < a[j-1] {
			a[j], a[j-1] = a[j-1], a[j]
			j--
		}
	}
}

// CleanNote trims a comment to the stored limit.
func CleanNote(s string) string { return cleanText(s, 2000) }

// MaxAgentNote is the stored cap for an agent-supplied frame description.
const MaxAgentNote = 500

// CleanAgentNote redacts secrets and PII, strips control characters, and caps
// an agent note at 500 runes. Redaction runs first so the cap cannot hide half a token.
func CleanAgentNote(s string) string { return CleanAgentNotePII(s, true) }

// CleanAgentNotePII redacts secrets (and PII when redactPII is true), strips
// control characters, and caps an agent note at 500 runes.
func CleanAgentNotePII(s string, redactPII bool) string {
	return cleanText(redactText(s, redactPII), MaxAgentNote)
}

// CleanSessionTitle redacts secrets and PII and caps a session title. Harnesses
// derive titles from the prompt, so a pasted credential or email can end up in one.
func CleanSessionTitle(s string) string { return CleanSessionTitlePII(s, true) }

// CleanSessionTitlePII redacts secrets (and PII when redactPII is true) and
// caps a session title at 200 runes.
func CleanSessionTitlePII(s string, redactPII bool) string {
	return cleanText(redactText(s, redactPII), 200)
}

// CleanOrigin stores where an agent note came from. It is not a URL allowlist.
func CleanOrigin(s string) string { return cleanText(s, 200) }

// CleanMultilineTextPII redacts secrets (and PII when redactPII is true), strips
// control characters while preserving newlines/tabs, and caps at maxRunes.
func CleanMultilineTextPII(s string, maxRunes int, redactPII bool) string {
	if maxRunes <= 0 {
		maxRunes = 2000
	}
	return cleanPinText(redactText(s, redactPII), maxRunes)
}

// CleanMetaText strips control characters and caps a metadata string at maxRunes.
func CleanMetaText(s string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 200
	}
	return cleanText(s, maxRunes)
}

func cleanPinText(s string, maxRunes int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func cleanElement(el *Element) *Element {
	if el == nil {
		return nil
	}
	out := Element{
		Tag:  strings.ToLower(cleanText(el.Tag, 32)),
		Role: cleanText(el.Role, 64),
		Type: strings.ToLower(cleanText(el.Type, 32)),
		Name: cleanText(el.Name, 80),
	}
	if out.Tag == "input" || out.Tag == "textarea" || out.Tag == "select" {
		out.Name = ""
	}
	if el.Rect != nil && el.Rect.W > 0 && el.Rect.H > 0 && el.Rect.W <= 1 && el.Rect.H <= 1 && el.Rect.X >= 0 && el.Rect.Y >= 0 && el.Rect.X <= 1 && el.Rect.Y <= 1 {
		r := *el.Rect
		switch r.Space {
		case RectSpaceScreen, RectSpaceViewport:
		default:
			r.Space = ""
		}
		out.Rect = &r
	}
	if out.Tag == "" && out.Role == "" && out.Type == "" && out.Name == "" && out.Rect == nil {
		return nil
	}
	return &out
}

func cleanText(s string, maxRunes int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}
