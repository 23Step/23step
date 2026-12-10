package watchtower

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"go.yaml.in/yaml/v3"
)

// Flagged step workflow statuses.
const (
	FlagStatusOpen      = "open"
	FlagStatusBlocked   = "blocked"
	FlagStatusDismissed = "dismissed"
)

// Max payload sizes stored per flagged step so admins have full forensic detail
// without needing to open the replay, while still bounding row sizes safely.
const (
	MaxFlagPromptBytes = 4096
	MaxFlagFieldBytes  = 16384
	MaxFlagReasonBytes = 2000
	MaxContextDetail   = 1400
	MaxContextBefore   = 3
	MaxContextAfter    = 2
)

// FlagContextStep captures an adjacent timeline step (before or after the
// flagged step) so the Watchtower admin can inspect causal context inline.
type FlagContextStep struct {
	StepIndex int    `json:"step_index"`
	StepKind  string `json:"step_kind"` // telemetry | command | frame
	EventKind string `json:"event_kind,omitempty"`
	EventID   string `json:"event_id,omitempty"`
	ToolName  string `json:"tool_name,omitempty"`
	Status    string `json:"status,omitempty"`
	Ts        string `json:"ts,omitempty"`
	Summary   string `json:"summary"`
	Detail    string `json:"detail,omitempty"`
	ImageURL  string `json:"image_url,omitempty"`
}

// SuggestedRule holds a deterministic, editable rule draft derived from a
// flagged step so an org admin can block or gate it in one click.
type SuggestedRule struct {
	Source        string   `json:"source"`      // policy | network
	ConfigFile    string   `json:"config_file"` // policy.yaml | domains.yaml | mcp.yaml | dlp.yaml
	RuleID        string   `json:"rule_id"`
	RuleName      string   `json:"rule_name"`
	Action        string   `json:"action"` // deny | ask
	Severity      string   `json:"severity"`
	Types         []string `json:"types,omitempty"`
	Pattern       string   `json:"pattern,omitempty"`
	ToolPattern   string   `json:"tool_pattern,omitempty"`
	HostPattern   string   `json:"host_pattern,omitempty"`
	PathPattern   string   `json:"path_pattern,omitempty"`
	ServerPattern string   `json:"server_pattern,omitempty"`
	ArgsPattern   string   `json:"args_pattern,omitempty"`
	Direction     string   `json:"direction,omitempty"`
	Message       string   `json:"message,omitempty"`
	ExtractedHost string   `json:"extracted_host,omitempty"`
}

// StepFlagRecord is the shared wire format for user-flagged steps reviewed in
// the dedicated Watchtower "Flagged Steps" tab.
type StepFlagRecord struct {
	ID              string `json:"id"`
	OrgID           string `json:"org_id,omitempty"`
	Status          string `json:"status"` // open | blocked | dismissed
	Severity        string `json:"severity"`
	SuggestedAction string `json:"suggested_action"` // deny | ask
	Reason          string `json:"reason,omitempty"`
	FlaggedBy       string `json:"flagged_by,omitempty"`
	CreatedAt       string `json:"created_at"`
	CreatedAtUnix   int64  `json:"created_at_unix"`

	// Run & session intent context.
	RunID        string `json:"run_id"`
	ShareID      string `json:"share_id,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
	RunName      string `json:"run_name,omitempty"`
	RunPrompt    string `json:"run_prompt,omitempty"`
	RunOwner     string `json:"run_owner,omitempty"`
	RunStatus    string `json:"run_status,omitempty"`
	Harness      string `json:"harness,omitempty"`
	Model        string `json:"model,omitempty"`
	Repo         string `json:"repo,omitempty"`
	GitBranch    string `json:"git_branch,omitempty"`
	Hostname     string `json:"hostname,omitempty"`
	Workspace    string `json:"workspace,omitempty"`

	// Exact timeline coordinates & optional replay escape-hatch link.
	StepIndex  int    `json:"step_index,omitempty"`
	TotalSteps int    `json:"total_steps,omitempty"`
	StepKind   string `json:"step_kind"` // telemetry | command | frame
	EventKind  string `json:"event_kind,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	FrameSeq   int    `json:"frame_seq,omitempty"`
	Branch     string `json:"branch,omitempty"`
	StepURL    string `json:"step_url,omitempty"`
	StepTs     string `json:"step_ts,omitempty"`
	StepStatus string `json:"step_status,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`

	// Authoritative forensic payload of the flagged step.
	WatchtowerEventType string `json:"watchtower_event_type,omitempty"`
	ToolName            string `json:"tool_name,omitempty"`
	MCPServer           string `json:"mcp_server,omitempty"`
	Target              string `json:"target,omitempty"`
	Command             string `json:"command,omitempty"`
	Cwd                 string `json:"cwd,omitempty"`
	Shell               string `json:"shell,omitempty"`
	ExitCode            *int   `json:"exit_code,omitempty"`
	URL                 string `json:"url,omitempty"`
	App                 string `json:"app,omitempty"`
	WindowTitle         string `json:"window_title,omitempty"`
	ImageURL            string `json:"image_url,omitempty"`
	ThumbURL            string `json:"thumb_url,omitempty"`
	StepText            string `json:"step_text,omitempty"`
	StepArgs            string `json:"step_args,omitempty"`
	StepResult          string `json:"step_result,omitempty"`

	// Immediate preceding & following timeline steps for full inline context.
	ContextBefore []FlagContextStep `json:"context_before,omitempty"`
	ContextAfter  []FlagContextStep `json:"context_after,omitempty"`

	// Admin resolution tracking.
	ResolvedBy        string `json:"resolved_by,omitempty"`
	ResolvedAt        string `json:"resolved_at,omitempty"`
	ResolutionNote    string `json:"resolution_note,omitempty"`
	CreatedRuleSource string `json:"created_rule_source,omitempty"`
	CreatedConfigFile string `json:"created_config_file,omitempty"`
	CreatedRuleID     string `json:"created_rule_id,omitempty"`
	CreatedRuleAction string `json:"created_rule_action,omitempty"`

	// Live derived fields (computed per read against current org config).
	CurrentMatch  *EvalMatch     `json:"current_match,omitempty"`
	SuggestedRule *SuggestedRule `json:"suggested_rule,omitempty"`
}

// StepFlagCounts aggregates flagged-step counts by review status.
type StepFlagCounts struct {
	Open      int64 `json:"open"`
	Blocked   int64 `json:"blocked"`
	Dismissed int64 `json:"dismissed"`
	Total     int64 `json:"total"`
}

// StepFlagSelector identifies a specific step inside a contract.StepDocument.
type StepFlagSelector struct {
	StepIndex int    // 1-based timeline index
	StepKind  string // telemetry | command | frame
	EventID   string // telemetry event ID
	FrameSeq  int    // frame or command sequence number
	Branch    string // optional frame/command branch
}

// BlockFlagRuleRequest is the admin payload submitted to block or gate a
// flagged step directly into policy.yaml or a modular network config file.
type BlockFlagRuleRequest struct {
	Source         string   `json:"source"`
	ConfigFile     string   `json:"config_file"`
	RuleID         string   `json:"rule_id"`
	RuleName       string   `json:"rule_name"`
	Action         string   `json:"action"` // deny | ask | alert (dlp)
	Severity       string   `json:"severity"`
	Types          []string `json:"types,omitempty"`
	Pattern        string   `json:"pattern,omitempty"`
	ToolPattern    string   `json:"tool_pattern,omitempty"`
	HostPattern    string   `json:"host_pattern,omitempty"`
	PathPattern    string   `json:"path_pattern,omitempty"`
	Methods        []string `json:"methods,omitempty"`
	ServerPattern  string   `json:"server_pattern,omitempty"`
	ArgsPattern    string   `json:"args_pattern,omitempty"`
	Direction      string   `json:"direction,omitempty"`
	Message        string   `json:"message,omitempty"`
	ResolutionNote string   `json:"resolution_note,omitempty"`
}

var (
	reStepURLPath   = regexp.MustCompile(`(?i)/(?:s|runs)/([a-zA-Z0-9._-]+)`)
	reHTTPURL       = regexp.MustCompile(`https?://[^\s"'` + "`" + `<>)\]}]+`)
	reRuleSlugClean = regexp.MustCompile(`[^a-z0-9]+`)
	reMultiWS       = regexp.MustCompile(`\s+`)
)

// ParseStepURLRef parses a replay URL (absolute or relative, e.g.
// "https://app.23step.com/s/sh_abc?step=4", "/s/sh_abc?event=ev_1") or bare
// share/run ID into (shareOrRunID, stepIndex, eventID, ok).
func ParseStepURLRef(raw string) (id string, stepIndex int, eventID string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, "", false
	}
	if strings.Contains(s, "://") || strings.HasPrefix(s, "/") {
		u, err := url.Parse(s)
		if err != nil {
			return "", 0, "", false
		}
		m := reStepURLPath.FindStringSubmatch(u.Path)
		if len(m) < 2 {
			return "", 0, "", false
		}
		id = strings.TrimSuffix(strings.TrimSuffix(m[1], ".json"), ".md")
		q := u.Query()
		if st := strings.TrimSpace(q.Get("step")); st != "" {
			if n, err := strconv.Atoi(st); err == nil && n > 0 {
				stepIndex = n
			}
		} else if st := strings.TrimSpace(q.Get("index")); st != "" {
			if n, err := strconv.Atoi(st); err == nil && n >= 0 {
				stepIndex = n + 1
			}
		}
		eventID = parseEventIDQueryParam(q.Get("event"))
		return id, stepIndex, eventID, id != ""
	}
	// Accept bare share_id / run_id with optional ?step= / ?event= query suffix.
	if qIdx := strings.IndexByte(s, '?'); qIdx > 0 {
		id = strings.TrimSpace(s[:qIdx])
		if vals, err := url.ParseQuery(s[qIdx+1:]); err == nil {
			if st := strings.TrimSpace(vals.Get("step")); st != "" {
				if n, err := strconv.Atoi(st); err == nil && n > 0 {
					stepIndex = n
				}
			}
			eventID = parseEventIDQueryParam(vals.Get("event"))
		}
		return id, stepIndex, eventID, id != ""
	}
	if strings.ContainsAny(s, " \t\n\r/") {
		return "", 0, "", false
	}
	return s, 0, "", true
}

// NormalizeFlagSeverity normalizes severity to low|medium|high|critical (default medium).
func NormalizeFlagSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SeverityLow:
		return SeverityLow
	case SeverityHigh:
		return SeverityHigh
	case SeverityCritical:
		return SeverityCritical
	default:
		return SeverityMedium
	}
}

// NormalizeSuggestedAction normalizes a reporter's suggested action to deny|ask (default deny).
func NormalizeSuggestedAction(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), ActionAsk) {
		return ActionAsk
	}
	return ActionDeny
}

// NormalizeFlagStatus normalizes a flag review status (open|blocked|dismissed).
func NormalizeFlagStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case FlagStatusOpen:
		return FlagStatusOpen
	case FlagStatusBlocked:
		return FlagStatusBlocked
	case FlagStatusDismissed:
		return FlagStatusDismissed
	default:
		return ""
	}
}

type timelineEntry struct {
	order       int
	stampOK     bool
	stampSec    int64
	stampNS     int64
	stepKind    string // frame | command | telemetry
	eventKind   string
	eventID     string
	seq         int
	branch      string
	ts          string
	durationMS  int64
	toolName    string
	harness     string
	model       string
	hostname    string
	status      string
	text        string
	args        string
	result      string
	command     string
	cwd         string
	shell       string
	exitCode    *int
	url         string
	app         string
	windowTitle string
	imageURL    string
	thumbURL    string
}

func timelineKindRank(k string) int {
	switch k {
	case "user_prompt":
		return 0
	case "frame":
		return 10
	case "command":
		return 20
	case "thought":
		return 30
	case "security_gate":
		return 35
	case "tool_call":
		return 40
	case "tool_result":
		return 50
	case "assistant_response":
		return 60
	case "subagent":
		return 70
	default:
		return 80
	}
}

func parseTimelineStamp(ts string) (ok bool, sec int64, ns int64) {
	ts = strings.TrimSpace(ts)
	if ts == "" {
		return false, 0, 0
	}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return true, t.Unix(), int64(t.Nanosecond())
	}
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return true, t.Unix(), 0
	}
	return false, 0, 0
}

func isEmptySessionTraceEvent(ev contract.TraceEvent) bool {
	if ev.Kind != "session" {
		return false
	}
	toks := contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
	return strings.TrimSpace(ev.Text) == "" &&
		strings.TrimSpace(ev.Args) == "" &&
		strings.TrimSpace(ev.Result) == "" &&
		strings.TrimSpace(ev.ToolName) == "" &&
		toks == 0
}

func buildStepTimeline(doc contract.StepDocument) []timelineEntry {
	entries := make([]timelineEntry, 0, len(doc.Frames)+len(doc.Commands)+len(doc.Events))
	for _, f := range doc.Frames {
		entries = append(entries, timelineEntry{
			stepKind:    "frame",
			eventKind:   "screenshot",
			seq:         f.Seq,
			branch:      f.Branch,
			ts:          f.Ts,
			hostname:    f.Hostname,
			text:        f.Description,
			url:         f.URL,
			app:         f.App,
			windowTitle: f.WindowTitle,
			imageURL:    f.ImageURL,
			thumbURL:    f.ThumbURL,
		})
	}
	for _, c := range doc.Commands {
		var dur int64
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		var ec *int
		if c.ExitCode != nil {
			v := *c.ExitCode
			ec = &v
		}
		entries = append(entries, timelineEntry{
			stepKind:   "command",
			eventKind:  "command",
			seq:        c.Seq,
			branch:     c.Branch,
			ts:         c.StartedAt,
			durationMS: dur,
			hostname:   c.Hostname,
			command:    c.Command,
			cwd:        c.Cwd,
			shell:      c.Shell,
			exitCode:   ec,
			text:       c.Note,
		})
	}
	hasSubstantive := len(entries) > 0
	if !hasSubstantive {
		for _, ev := range doc.Events {
			if !isEmptySessionTraceEvent(ev) {
				hasSubstantive = true
				break
			}
		}
	}
	var filtered []contract.TraceEvent
	if len(doc.Events) > 0 {
		if !hasSubstantive {
			filtered = doc.Events[:1]
		} else {
			for _, ev := range doc.Events {
				if !isEmptySessionTraceEvent(ev) {
					filtered = append(filtered, ev)
				}
			}
		}
	}
	for _, ev := range filtered {
		ek := ev.Kind
		if ek == "" {
			ek = "session"
		}
		entries = append(entries, timelineEntry{
			stepKind:   "telemetry",
			eventKind:  ek,
			eventID:    ev.ID,
			ts:         ev.Ts,
			durationMS: ev.DurationMS,
			toolName:   ev.ToolName,
			harness:    ev.Harness,
			model:      ev.Model,
			hostname:   ev.Hostname,
			status:     ev.Status,
			text:       ev.Text,
			args:       ev.Args,
			result:     ev.Result,
		})
	}
	for i := range entries {
		entries[i].order = i
		entries[i].stampOK, entries[i].stampSec, entries[i].stampNS = parseTimelineStamp(entries[i].ts)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.stampOK != b.stampOK {
			return a.stampOK
		}
		if a.stampOK {
			if a.stampSec != b.stampSec {
				return a.stampSec < b.stampSec
			}
			if a.stampNS != b.stampNS {
				return a.stampNS < b.stampNS
			}
		}
		ka := a.stepKind
		if ka == "telemetry" {
			ka = a.eventKind
		}
		kb := b.stepKind
		if kb == "telemetry" {
			kb = b.eventKind
		}
		ra, rb := timelineKindRank(ka), timelineKindRank(kb)
		if ra != rb {
			return ra < rb
		}
		if a.seq > 0 && b.seq > 0 && a.seq != b.seq {
			return a.seq < b.seq
		}
		if a.eventID != b.eventID {
			return a.eventID < b.eventID
		}
		return a.order < b.order
	})
	return entries
}

// ExtractStepFlagFromDocument resolves a specific timeline step inside a full
// StepDocument and extracts comprehensive run intent, full step payload, and
// immediate before/after timeline context so an admin does not need to open
// the replay before deciding whether to block it in Watchtower config.
func ExtractStepFlagFromDocument(doc contract.StepDocument, sel StepFlagSelector) (StepFlagRecord, error) {
	timeline := buildStepTimeline(doc)
	targetIdx := -1

	if sel.EventID != "" {
		for i, e := range timeline {
			if e.eventID == sel.EventID {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx < 0 && sel.FrameSeq > 0 && (sel.StepKind == "frame" || sel.StepKind == "command") {
		for i, e := range timeline {
			if e.stepKind == sel.StepKind && e.seq == sel.FrameSeq && (sel.Branch == "" || e.branch == sel.Branch) {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx < 0 && sel.StepIndex > 0 && sel.StepIndex <= len(timeline) {
		targetIdx = sel.StepIndex - 1
	}
	if targetIdx < 0 && len(timeline) > 0 {
		// Default to the last substantive step if no selector matched.
		targetIdx = len(timeline) - 1
	}

	rec := StepFlagRecord{
		Status:          FlagStatusOpen,
		Severity:        SeverityMedium,
		SuggestedAction: ActionDeny,
		RunID:           doc.RunID,
		ShareID:         doc.ShareID,
		SessionID:       doc.SessionID,
		SessionTitle:    trimCap(doc.SessionTitle, 240),
		RunName:         trimCap(doc.RunName, 240),
		RunPrompt:       trimCap(doc.Prompt, MaxFlagPromptBytes),
		RunOwner:        trimCap(doc.Owner, 200),
		RunStatus:       trimCap(doc.RunStatus, 64),
		Harness:         trimCap(doc.Harness, 64),
		Repo:            trimCap(doc.GitRepo, 200),
		GitBranch:       trimCap(doc.GitBranch, 120),
		Hostname:        trimCap(doc.Hostname, 128),
		Workspace:       trimCap(doc.Workspace, 300),
		TotalSteps:      len(timeline),
	}

	// Find first non-empty model/harness/prompt across timeline if top-level doc omitted it.
	for _, e := range timeline {
		if rec.Model == "" && e.model != "" {
			rec.Model = trimCap(e.model, 120)
		}
		if rec.Harness == "" && e.harness != "" {
			rec.Harness = trimCap(e.harness, 64)
		}
		if rec.Hostname == "" && e.hostname != "" {
			rec.Hostname = trimCap(e.hostname, 128)
		}
		if rec.RunPrompt == "" && e.eventKind == "user_prompt" && strings.TrimSpace(e.text) != "" {
			rec.RunPrompt = trimCap(e.text, MaxFlagPromptBytes)
		}
	}

	if targetIdx < 0 {
		// Run has a prompt but zero frames/commands/events — flag the prompt itself.
		rec.StepKind = "telemetry"
		rec.EventKind = "user_prompt"
		rec.WatchtowerEventType = TypePrompts
		rec.StepText = trimCap(doc.Prompt, MaxFlagFieldBytes)
		if doc.ShareID != "" {
			rec.StepURL = "/s/" + doc.ShareID
		}
		rec.SuggestedRule = SuggestRuleForFlag(rec)
		return rec, nil
	}

	cur := timeline[targetIdx]
	rec.StepIndex = targetIdx + 1
	rec.StepKind = cur.stepKind
	rec.EventKind = cur.eventKind
	rec.EventID = cur.eventID
	rec.FrameSeq = cur.seq
	rec.Branch = cur.branch
	rec.StepTs = cur.ts
	rec.StepStatus = trimCap(cur.status, 64)
	rec.DurationMS = cur.durationMS
	if cur.harness != "" {
		rec.Harness = trimCap(cur.harness, 64)
	}
	if cur.model != "" {
		rec.Model = trimCap(cur.model, 120)
	}
	if cur.hostname != "" {
		rec.Hostname = trimCap(cur.hostname, 128)
	}

	if doc.ShareID != "" {
		if cur.eventKind == "tool_call" || cur.eventKind == "tool_result" {
			rec.StepURL = fmt.Sprintf("/s/%s?step=%d&event=all", doc.ShareID, rec.StepIndex)
		} else {
			rec.StepURL = fmt.Sprintf("/s/%s?step=%d", doc.ShareID, rec.StepIndex)
		}
	}

	rec.ToolName = trimCap(cur.toolName, 180)
	rec.Command = trimCap(cur.command, MaxFlagFieldBytes)
	rec.Cwd = trimCap(cur.cwd, 400)
	rec.Shell = trimCap(cur.shell, 64)
	rec.ExitCode = cur.exitCode
	rec.URL = trimCap(cur.url, 1000)
	rec.App = trimCap(cur.app, 160)
	rec.WindowTitle = trimCap(cur.windowTitle, 300)
	rec.ImageURL = safeRelMediaURL(cur.imageURL)
	rec.ThumbURL = safeRelMediaURL(cur.thumbURL)
	rec.StepText = trimCap(cur.text, MaxFlagFieldBytes)
	rec.StepArgs = trimCap(cur.args, MaxFlagFieldBytes)
	rec.StepResult = trimCap(cur.result, MaxFlagFieldBytes)

	enrichFlagSemanticFields(&rec)

	// Collect surrounding steps (up to MaxContextBefore preceding, MaxContextAfter following).
	startBefore := targetIdx - MaxContextBefore
	if startBefore < 0 {
		startBefore = 0
	}
	for i := startBefore; i < targetIdx; i++ {
		rec.ContextBefore = append(rec.ContextBefore, buildFlagContextStep(i+1, timeline[i]))
	}
	endAfter := targetIdx + 1 + MaxContextAfter
	if endAfter > len(timeline) {
		endAfter = len(timeline)
	}
	for i := targetIdx + 1; i < endAfter; i++ {
		rec.ContextAfter = append(rec.ContextAfter, buildFlagContextStep(i+1, timeline[i]))
	}

	rec.SuggestedRule = SuggestRuleForFlag(rec)
	return rec, nil
}

func buildFlagContextStep(stepIndex int, e timelineEntry) FlagContextStep {
	cs := FlagContextStep{
		StepIndex: stepIndex,
		StepKind:  e.stepKind,
		EventKind: e.eventKind,
		EventID:   e.eventID,
		ToolName:  trimCap(e.toolName, 120),
		Status:    trimCap(e.status, 64),
		Ts:        e.ts,
		ImageURL:  safeRelMediaURL(nonEmpty(e.thumbURL, e.imageURL)),
	}
	switch e.stepKind {
	case "command":
		cs.Summary = firstLineCap("$ "+e.command, 180)
		var details []string
		if e.command != "" {
			details = append(details, "$ "+e.command)
		}
		if e.cwd != "" {
			details = append(details, "cwd: "+e.cwd)
		}
		if e.exitCode != nil {
			details = append(details, fmt.Sprintf("exit: %d", *e.exitCode))
		}
		if e.text != "" {
			details = append(details, e.text)
		}
		cs.Detail = trimCap(strings.Join(details, "\n"), MaxContextDetail)
	case "frame":
		parts := []string{}
		if e.app != "" {
			parts = append(parts, e.app)
		}
		if e.windowTitle != "" {
			parts = append(parts, e.windowTitle)
		}
		if e.url != "" {
			parts = append(parts, e.url)
		}
		cs.Summary = firstLineCap(nonEmpty(strings.Join(parts, " · "), fmt.Sprintf("Screenshot #%d", e.seq)), 180)
		cs.Detail = trimCap(nonEmpty(e.text, e.url), MaxContextDetail)
	default:
		primary := strings.TrimSpace(e.text)
		if (e.eventKind == "tool_call" || e.eventKind == "tool_result") && primary == strings.TrimSpace(e.toolName) {
			primary = ""
		}
		detailParts := []string{}
		if primary != "" {
			detailParts = append(detailParts, primary)
		}
		if strings.TrimSpace(e.args) != "" {
			detailParts = append(detailParts, "args: "+e.args)
		}
		if strings.TrimSpace(e.result) != "" {
			detailParts = append(detailParts, "result: "+e.result)
		}
		sum := primary
		if sum == "" && e.toolName != "" {
			argHint := extractPrimaryArgHint(e.args)
			if argHint != "" {
				sum = e.toolName + ": " + argHint
			} else {
				sum = e.toolName
			}
		}
		if sum == "" {
			sum = nonEmpty(e.result, e.eventKind)
		}
		cs.Summary = firstLineCap(sum, 180)
		cs.Detail = trimCap(strings.Join(detailParts, "\n"), MaxContextDetail)
	}
	return cs
}

func enrichFlagSemanticFields(rec *StepFlagRecord) {
	cleanTool := strings.TrimPrefix(strings.TrimSpace(rec.ToolName), "default_api:")
	lowerTool := strings.ToLower(cleanTool)

	var argObj map[string]any
	if strings.TrimSpace(rec.StepArgs) != "" {
		_ = json.Unmarshal([]byte(rec.StepArgs), &argObj)
	}

	if rec.StepKind == "command" {
		rec.WatchtowerEventType = TypeShellCommands
		if rec.URL == "" {
			rec.URL = firstHTTPURL(rec.Command)
		}
		if rec.Target == "" {
			rec.Target = nonEmpty(extractHostFromURL(rec.URL), rec.Cwd)
		}
		return
	}
	if rec.StepKind == "frame" {
		rec.WatchtowerEventType = TypeAll
		if rec.Target == "" {
			rec.Target = firstNonEmpty(extractHostFromURL(rec.URL), rec.App, rec.WindowTitle)
		}
		return
	}

	// Telemetry events.
	if srv, _, isMCP := ParseMCPToolName(cleanTool, rec.StepArgs); isMCP {
		rec.MCPServer = srv
	}

	switch rec.EventKind {
	case "user_prompt":
		rec.WatchtowerEventType = TypePrompts
	case "thought":
		rec.WatchtowerEventType = TypeThoughts
	case "tool_result":
		if rec.MCPServer != "" {
			rec.WatchtowerEventType = TypeMCPResults
		} else {
			rec.WatchtowerEventType = TypeToolResults
		}
	case "tool_call":
		switch {
		case rec.MCPServer != "":
			rec.WatchtowerEventType = TypeMCPCalls
		case isShellToolName(lowerTool):
			rec.WatchtowerEventType = TypeShellCommands
		case isFileReadToolName(lowerTool):
			rec.WatchtowerEventType = TypeFileReads
		case isFileEditToolName(lowerTool):
			rec.WatchtowerEventType = TypeFileEdits
		default:
			rec.WatchtowerEventType = TypeToolCalls
		}
	default:
		rec.WatchtowerEventType = TypeAll
	}

	if argObj != nil {
		if rec.Command == "" {
			rec.Command = trimCap(stringField(argObj, "command", "CommandLine", "cmd", "script", "shell_command"), MaxFlagFieldBytes)
		}
		if rec.Cwd == "" {
			rec.Cwd = trimCap(stringField(argObj, "cwd", "Cwd", "workdir", "working_directory"), 400)
		}
		if rec.URL == "" {
			rec.URL = trimCap(stringField(argObj, "url", "URL", "Url", "uri", "endpoint"), 1000)
		}
		if rec.Target == "" {
			rec.Target = trimCap(stringField(argObj,
				"path", "Path", "file_path", "FilePath", "TargetFile", "AbsolutePath",
				"DirectoryPath", "SearchPath", "url", "URL", "Url", "host", "domain", "target",
			), 300)
		}
	}
	if rec.URL == "" {
		rec.URL = firstHTTPURL(rec.Command + "\n" + rec.StepArgs + "\n" + rec.StepText)
	}
	if rec.Target == "" && rec.URL != "" {
		rec.Target = trimCap(extractHostFromURL(rec.URL), 300)
	}
}

func isShellToolName(low string) bool {
	switch low {
	case "bash", "sh", "zsh", "shell", "terminal", "run_command", "exec_command", "execute_command", "run_shell_command", "command", "cmd":
		return true
	}
	return strings.Contains(low, "shell") || strings.Contains(low, "bash") || strings.HasSuffix(low, "_command")
}

func isFileReadToolName(low string) bool {
	switch low {
	case "read", "read_file", "view_file", "view_file_outline", "view_code_item", "cat", "open_file", "list_dir", "find_by_name", "grep", "grep_search", "glob":
		return true
	}
	return strings.HasPrefix(low, "read_") || strings.HasPrefix(low, "view_")
}

func isFileEditToolName(low string) bool {
	switch low {
	case "edit", "edit_file", "write", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "apply_patch", "str_replace_editor", "notebook_edit", "create_file", "delete_file":
		return true
	}
	return strings.HasPrefix(low, "edit_") || strings.HasPrefix(low, "write_") || strings.Contains(low, "replace_file")
}

// SuggestRuleForFlag deterministically produces a ready-to-save, RE2-safe rule
// suggestion tailored to the flagged step's event type, tool, command, MCP
// server, or target URL/host.
func SuggestRuleForFlag(flag StepFlagRecord) *SuggestedRule {
	action := NormalizeSuggestedAction(flag.SuggestedAction)
	sev := NormalizeFlagSeverity(flag.Severity)
	if sev == SeverityMedium && action == ActionDeny {
		sev = SeverityHigh
	}
	extractedHost := extractHostFromURL(nonEmpty(flag.URL, firstHTTPURL(flag.Command+"\n"+flag.StepArgs+"\n"+flag.StepText)))
	cleanTool := strings.TrimPrefix(strings.TrimSpace(flag.ToolName), "default_api:")

	slugBase := firstNonEmpty(flag.MCPServer, cleanTool, extractedHost, flag.WatchtowerEventType, flag.EventKind, "step")
	ruleID := buildSuggestedRuleID(slugBase, flag.ID, flag.RunID, flag.StepIndex)
	msg := strings.TrimSpace(flag.Reason)
	if msg == "" {
		msg = fmt.Sprintf("Blocked by Watchtower from flagged step (%s).", firstNonEmpty(cleanTool, flag.EventKind, "step"))
	}

	// 1. MCP tool call -> suggest mcp.yaml rule targeting server + tool.
	if flag.MCPServer != "" {
		srv, toolOnly, _ := ParseMCPToolName(cleanTool, flag.StepArgs)
		srv = nonEmpty(srv, flag.MCPServer)
		return &SuggestedRule{
			Source:        SourceNetwork,
			ConfigFile:    NetworkFileMCP,
			RuleID:        ruleID,
			RuleName:      fmt.Sprintf("Block MCP %s:%s", srv, nonEmpty(toolOnly, "*")),
			Action:        action,
			Severity:      sev,
			ServerPattern: "^" + regexp.QuoteMeta(srv) + "$",
			ToolPattern: func() string {
				if toolOnly != "" {
					return "^" + regexp.QuoteMeta(toolOnly) + "$"
				}
				return ""
			}(),
			Types:         []string{TypeMCPCalls},
			Pattern:       buildSafePatternFromText(firstNonEmpty(flag.StepArgs, toolOnly, srv)),
			Message:       trimCap(msg, 240),
			ExtractedHost: extractedHost,
		}
	}

	// 2. Screenshot/browser frame with URL -> suggest domains.yaml rule.
	if flag.StepKind == "frame" && extractedHost != "" {
		return &SuggestedRule{
			Source:        SourceNetwork,
			ConfigFile:    NetworkFileDomains,
			RuleID:        ruleID,
			RuleName:      fmt.Sprintf("Block domain %s", extractedHost),
			Action:        action,
			Severity:      sev,
			HostPattern:   extractedHost,
			PathPattern:   extractPathPrefix(flag.URL),
			Types:         []string{TypeAll},
			Pattern:       regexp.QuoteMeta(extractedHost),
			Message:       trimCap(msg, 240),
			ExtractedHost: extractedHost,
		}
	}

	// 3. Shell command -> policy.yaml matching shell_commands + tool_calls.
	if flag.WatchtowerEventType == TypeShellCommands && strings.TrimSpace(flag.Command) != "" {
		pat := buildSafePatternFromText(flag.Command)
		var toolPat string
		if cleanTool != "" {
			toolPat = "^" + regexp.QuoteMeta(cleanTool) + "$"
		}
		return &SuggestedRule{
			Source:        SourcePolicy,
			ConfigFile:    "policy.yaml",
			RuleID:        ruleID,
			RuleName:      firstLineCap("Block command: "+flag.Command, 80),
			Action:        action,
			Severity:      sev,
			Types:         []string{TypeShellCommands, TypeToolCalls},
			Pattern:       pat,
			ToolPattern:   toolPat,
			HostPattern:   extractedHost,
			Message:       trimCap(msg, 240),
			ExtractedHost: extractedHost,
		}
	}

	// 4. File read / file edit -> policy.yaml targeting path/target.
	if (flag.WatchtowerEventType == TypeFileReads || flag.WatchtowerEventType == TypeFileEdits) && strings.TrimSpace(flag.Target) != "" {
		verb := "file access"
		if flag.WatchtowerEventType == TypeFileEdits {
			verb = "file edit"
		}
		return &SuggestedRule{
			Source:        SourcePolicy,
			ConfigFile:    "policy.yaml",
			RuleID:        ruleID,
			RuleName:      firstLineCap("Block "+verb+": "+flag.Target, 80),
			Action:        action,
			Severity:      sev,
			Types:         []string{flag.WatchtowerEventType},
			Pattern:       regexp.QuoteMeta(strings.TrimSpace(flag.Target)),
			HostPattern:   extractedHost,
			Message:       trimCap(msg, 240),
			ExtractedHost: extractedHost,
		}
	}

	// 5. Generic tool / prompt / thought / tool_result -> policy.yaml.
	evType := NormalizeEventType(flag.WatchtowerEventType)
	if evType == "" || !validTypeSet[evType] {
		evType = TypeToolCalls
	}
	sample := firstNonEmpty(flag.Target, flag.URL, flag.Command, extractPrimaryArgHint(flag.StepArgs), flag.StepText, flag.StepResult, cleanTool)
	pat := buildSafePatternFromText(sample)
	if pat == "" {
		pat = ".*"
	}
	var toolPat string
	if cleanTool != "" && (evType == TypeToolCalls || evType == TypeToolResults) {
		toolPat = "^" + regexp.QuoteMeta(cleanTool) + "$"
	}
	titleTarget := firstNonEmpty(cleanTool, flag.Target, extractedHost, evType)
	return &SuggestedRule{
		Source:        SourcePolicy,
		ConfigFile:    "policy.yaml",
		RuleID:        ruleID,
		RuleName:      firstLineCap("Block "+titleTarget, 80),
		Action:        action,
		Severity:      sev,
		Types:         []string{evType},
		Pattern:       pat,
		ToolPattern:   toolPat,
		HostPattern:   extractedHost,
		Message:       trimCap(msg, 240),
		ExtractedHost: extractedHost,
	}
}

// EvaluateFlagCoverage evaluates the org's currently compiled Watchtower engine
// against a flagged step to report whether existing policy/network rules
// already match it.
func EvaluateFlagCoverage(eng *Engine, flag StepFlagRecord) *EvalMatch {
	if eng == nil {
		return nil
	}
	var best EvalMatch
	consider := func(m EvalMatch) {
		if !m.Matched {
			return
		}
		if !best.Matched || actionRank(m.Action) > actionRank(best.Action) {
			best = m
		}
	}

	cleanTool := strings.TrimPrefix(strings.TrimSpace(flag.ToolName), "default_api:")
	if flag.MCPServer != "" {
		srv, toolOnly, _ := ParseMCPToolName(cleanTool, flag.StepArgs)
		consider(eng.EvaluateMCPCall(nonEmpty(srv, flag.MCPServer), nonEmpty(toolOnly, cleanTool), flag.StepArgs, flag.StepResult))
	}
	rawURL := nonEmpty(flag.URL, firstHTTPURL(flag.Command+"\n"+flag.StepArgs+"\n"+flag.StepText))
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		consider(eng.EvaluateDomain("", "GET", u.Host, u.RequestURI()))
	}

	evalParts := make([]string, 0, 5)
	for _, p := range []string{flag.Command, flag.Target, flag.URL, flag.StepText, flag.StepArgs, flag.StepResult} {
		if strings.TrimSpace(p) != "" {
			evalParts = append(evalParts, p)
		}
	}
	evalText := strings.Join(evalParts, "\n")
	evType := flag.WatchtowerEventType
	if evType == "" {
		evType = TypeToolCalls
	}
	consider(eng.EvaluateEvent(EvalInput{
		EventType: evType,
		ToolName:  cleanTool,
		Server:    flag.MCPServer,
		Text:      evalText,
		Target:    nonEmpty(flag.Target, flag.URL),
		Harness:   flag.Harness,
		Repo:      flag.Repo,
		Hostname:  flag.Hostname,
	}))
	if evalText != "" {
		consider(eng.EvaluateDLP("request", nonEmpty(flag.Target, flag.URL), evalText, false))
	}
	if !best.Matched {
		return nil
	}
	cp := best
	return &cp
}

// AppendRuleToBundle validates and appends an admin-approved rule (created from
// a flagged step) into either policy.yaml or one of the modular network config
// files (domains.yaml, mcp.yaml, dlp.yaml). Returns the normalized target
// metadata and the validated YAML string ready to persist.
func AppendRuleToBundle(bundle ConfigBundle, req BlockFlagRuleRequest) (source, configFile, kind, ruleID, action, updatedYAML string, err error) {
	ruleID = strings.TrimSpace(req.RuleID)
	if !validRuleIDRe.MatchString(ruleID) {
		return "", "", "", "", "", "", fmt.Errorf("invalid rule_id %q (use letters, digits, ., _, :, -)", req.RuleID)
	}
	ruleName := strings.TrimSpace(req.RuleName)
	if ruleName == "" {
		ruleName = ruleID
	}
	sev := NormalizeFlagSeverity(req.Severity)
	msg := strings.TrimSpace(req.Message)

	configFile = strings.TrimSpace(req.ConfigFile)
	source = strings.ToLower(strings.TrimSpace(req.Source))
	if configFile == "" {
		if source == SourceNetwork {
			configFile = NetworkFileDomains
		} else {
			configFile = "policy.yaml"
		}
	}
	if configFile == "policy.yaml" || source == SourcePolicy && configFile == "policy.yaml" {
		source = SourcePolicy
		configFile = "policy.yaml"
		action = strings.ToLower(strings.TrimSpace(req.Action))
		if action == "" {
			action = ActionDeny
		}
		if action != ActionDeny && action != ActionAsk {
			return "", "", "", "", "", "", fmt.Errorf("policy rule action must be %q or %q", ActionDeny, ActionAsk)
		}
		types := req.Types
		if len(types) == 0 {
			types = []string{TypeToolCalls}
		}
		pol, err := ParsePolicy(bundle.PolicyYAML)
		if err != nil {
			pol = PolicyFile{
				Version:           CurrentSchemaVersion,
				Mode:              PresetCustom,
				AskTimeoutSeconds: DefaultAskTimeoutSeconds,
				OnTimeout:         ActionDeny,
			}
		}
		for _, r := range pol.Rules {
			if r.ID == ruleID {
				return "", "", "", "", "", "", fmt.Errorf("rule %q already exists in policy.yaml", ruleID)
			}
		}
		pol.Mode = PresetCustom
		if pol.AskTimeoutSeconds <= 0 {
			pol.AskTimeoutSeconds = DefaultAskTimeoutSeconds
		}
		if pol.OnTimeout == "" {
			pol.OnTimeout = ActionDeny
		}
		pol.Rules = append(pol.Rules, PolicyRule{
			ID:          ruleID,
			Name:        ruleName,
			Enabled:     true,
			Action:      action,
			Types:       types,
			ToolPattern: strings.TrimSpace(req.ToolPattern),
			Pattern:     strings.TrimSpace(req.Pattern),
			Severity:    sev,
			Message:     msg,
			Tags:        []string{"flagged"},
		})
		out, err := MarshalPolicyYAML(pol)
		if err != nil {
			return "", "", "", "", "", "", err
		}
		if _, err := ParsePolicy(out); err != nil {
			return "", "", "", "", "", "", err
		}
		return SourcePolicy, "policy.yaml", "policy", ruleID, action, out, nil
	}

	// Modular network proxy config file (domains.yaml, mcp.yaml, dlp.yaml).
	source = SourceNetwork
	if !IsValidNetworkFileName(configFile) {
		return "", "", "", "", "", "", fmt.Errorf("invalid config_file %q", configFile)
	}
	kind = InferNetworkFileKind(configFile)
	var existingContent string
	for _, f := range bundle.NetworkFiles {
		if f.Name == configFile {
			existingContent = f.Content
			if f.Kind != "" {
				kind = f.Kind
			}
			break
		}
	}

	switch kind {
	case "domains":
		action = strings.ToLower(strings.TrimSpace(req.Action))
		if action == "" {
			action = ActionDeny
		}
		if action != ActionDeny && action != ActionAsk && action != ActionAllow {
			return "", "", "", "", "", "", fmt.Errorf("domain rule action must be allow, ask, or deny")
		}
		var cfg DomainsConfig
		if strings.TrimSpace(existingContent) != "" {
			cfg, err = ParseDomainsConfig(existingContent)
			if err != nil {
				return "", "", "", "", "", "", err
			}
		} else {
			cfg = DomainsConfig{Version: CurrentSchemaVersion, DefaultAction: ActionAllow}
		}
		for _, r := range cfg.Rules {
			if r.ID == ruleID {
				return "", "", "", "", "", "", fmt.Errorf("rule %q already exists in %s", ruleID, configFile)
			}
		}
		cfg.Enabled = true
		cfg.Rules = append(cfg.Rules, DomainRule{
			ID:          ruleID,
			Name:        ruleName,
			Enabled:     true,
			Action:      action,
			HostPattern: strings.TrimSpace(req.HostPattern),
			PathPattern: strings.TrimSpace(req.PathPattern),
			Methods:     req.Methods,
			Severity:    sev,
			Message:     msg,
		})
		b, err := yaml.Marshal(&cfg)
		if err != nil {
			return "", "", "", "", "", "", err
		}
		if _, err := ParseDomainsConfig(string(b)); err != nil {
			return "", "", "", "", "", "", err
		}
		return SourceNetwork, configFile, "domains", ruleID, action, string(b), nil

	case "mcp":
		action = strings.ToLower(strings.TrimSpace(req.Action))
		if action == "" {
			action = ActionDeny
		}
		if action != ActionDeny && action != ActionAsk && action != ActionAllow {
			return "", "", "", "", "", "", fmt.Errorf("mcp rule action must be allow, ask, or deny")
		}
		var cfg MCPProxyConfig
		if strings.TrimSpace(existingContent) != "" {
			cfg, err = ParseMCPProxyConfig(existingContent)
			if err != nil {
				return "", "", "", "", "", "", err
			}
		} else {
			cfg = MCPProxyConfig{Version: CurrentSchemaVersion, DefaultAction: ActionAllow}
		}
		for _, r := range cfg.Rules {
			if r.ID == ruleID {
				return "", "", "", "", "", "", fmt.Errorf("rule %q already exists in %s", ruleID, configFile)
			}
		}
		if strings.TrimSpace(req.ServerPattern) == "" && strings.TrimSpace(req.ToolPattern) == "" && strings.TrimSpace(req.ArgsPattern) == "" {
			return "", "", "", "", "", "", fmt.Errorf("mcp rule requires server_pattern, tool_pattern, or args_pattern")
		}
		cfg.Enabled = true
		cfg.Rules = append(cfg.Rules, MCPRule{
			ID:            ruleID,
			Name:          ruleName,
			Enabled:       true,
			Action:        action,
			ServerPattern: strings.TrimSpace(req.ServerPattern),
			ToolPattern:   strings.TrimSpace(req.ToolPattern),
			ArgsPattern:   strings.TrimSpace(req.ArgsPattern),
			Severity:      sev,
			Message:       msg,
		})
		b, err := yaml.Marshal(&cfg)
		if err != nil {
			return "", "", "", "", "", "", err
		}
		if _, err := ParseMCPProxyConfig(string(b)); err != nil {
			return "", "", "", "", "", "", err
		}
		return SourceNetwork, configFile, "mcp", ruleID, action, string(b), nil

	case "dlp":
		action = strings.ToLower(strings.TrimSpace(req.Action))
		if action == "" {
			action = ActionDeny
		}
		if action != ActionDeny && action != ActionAsk && action != ActionAlert {
			return "", "", "", "", "", "", fmt.Errorf("dlp rule action must be alert, ask, or deny")
		}
		dir := strings.ToLower(strings.TrimSpace(req.Direction))
		if dir == "" {
			dir = "both"
		}
		var cfg DLPConfig
		if strings.TrimSpace(existingContent) != "" {
			cfg, err = ParseDLPConfig(existingContent)
			if err != nil {
				return "", "", "", "", "", "", err
			}
		} else {
			cfg = DLPConfig{Version: CurrentSchemaVersion, ScanRequests: true, ScanResponses: true, ScanMCP: true}
		}
		for _, r := range cfg.Rules {
			if r.ID == ruleID {
				return "", "", "", "", "", "", fmt.Errorf("rule %q already exists in %s", ruleID, configFile)
			}
		}
		cfg.Enabled = true
		cfg.Rules = append(cfg.Rules, DLPRule{
			ID:        ruleID,
			Name:      ruleName,
			Enabled:   true,
			Action:    action,
			Direction: dir,
			Pattern:   strings.TrimSpace(req.Pattern),
			Severity:  sev,
			Message:   msg,
		})
		b, err := yaml.Marshal(&cfg)
		if err != nil {
			return "", "", "", "", "", "", err
		}
		if _, err := ParseDLPConfig(string(b)); err != nil {
			return "", "", "", "", "", "", err
		}
		return SourceNetwork, configFile, "dlp", ruleID, action, string(b), nil

	default:
		return "", "", "", "", "", "", fmt.Errorf("unsupported config file kind %q (use policy.yaml, domains.yaml, mcp.yaml, or dlp.yaml)", kind)
	}
}

func buildSuggestedRuleID(slugBase, flagID, runID string, stepIdx int) string {
	slug := strings.Trim(reRuleSlugClean.ReplaceAllString(strings.ToLower(slugBase), "-"), "-")
	if slug == "" {
		slug = "step"
	}
	if len(slug) > 32 {
		slug = strings.TrimRight(slug[:32], "-")
	}
	h := sha256.Sum256([]byte(flagID + "|" + runID + "|" + strconv.Itoa(stepIdx)))
	suffix := hex.EncodeToString(h[:])[:6]
	return "wt-flag-" + slug + "-" + suffix
}

func buildSafePatternFromText(s string) string {
	line := firstLineCap(s, 110)
	line = strings.TrimSpace(line)
	if line == "" {
		return ""
	}
	parts := reMultiWS.Split(line, -1)
	escaped := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			escaped = append(escaped, regexp.QuoteMeta(p))
		}
	}
	pat := strings.Join(escaped, `\s+`)
	if _, err := compileRegex(pat, false); err != nil {
		return regexp.QuoteMeta(line)
	}
	return pat
}

func firstHTTPURL(s string) string {
	m := reHTTPURL.FindString(s)
	return strings.TrimRight(m, ".,;:'\"")
}

func extractHostFromURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.Hostname()))
}

func extractPathPrefix(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Path == "" || u.Path == "/" {
		return ""
	}
	return "^" + regexp.QuoteMeta(u.Path)
}

func extractPrimaryArgHint(argsJSON string) string {
	argsJSON = strings.TrimSpace(argsJSON)
	if argsJSON == "" {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &obj); err != nil {
		return firstLineCap(argsJSON, 120)
	}
	if v := stringField(obj, "command", "CommandLine", "cmd", "path", "Path", "file_path", "TargetFile", "url", "URL", "query", "pattern", "ToolName"); v != "" {
		return firstLineCap(v, 120)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			return firstLineCap(s, 120)
		}
	}
	return ""
}

func firstLineCap(s string, max int) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if max > 0 && len(s) > max {
		return strings.TrimSpace(s[:max])
	}
	return s
}

func trimCap(s string, max int) string {
	s = strings.TrimSpace(s)
	if max > 0 && len(s) > max {
		return s[:max]
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseEventIDQueryParam(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || strings.Contains(v, ",") || strings.HasPrefix(v, "-") || strings.HasPrefix(v, "!") {
		return ""
	}
	switch strings.ToLower(v) {
	case "all", "default", "user_prompt", "thought", "security_gate", "command", "tool_call", "tool_result", "assistant_response", "subagent", "artifact", "session", "frame":
		return ""
	}
	return v
}

func safeRelMediaURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "/s/") || strings.HasPrefix(s, "/runs/") || strings.HasPrefix(s, "/media/") {
		if !strings.Contains(s, "..") {
			return s
		}
	}
	if u, err := url.Parse(s); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		p := u.Path
		if (strings.HasPrefix(p, "/s/") || strings.HasPrefix(p, "/runs/") || strings.HasPrefix(p, "/media/")) && !strings.Contains(p, "..") {
			if u.RawQuery != "" {
				return p + "?" + u.RawQuery
			}
			return p
		}
	}
	return ""
}
