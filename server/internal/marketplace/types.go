package marketplace

import (
	"context"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

const (
	DefaultTemporalNamespace = "default"
	DefaultTemporalTaskQueue = "step23-marketplace-v1"

	WorkflowSessionLifecycle = "step23.marketplace.session_lifecycle.v1"
	WorkflowSessionDispatch  = "step23.marketplace.session_dispatch.v1"
	WorkflowPluginExecution  = "step23.marketplace.plugin_execution.v1"
	WorkflowPluginBackfill   = "step23.marketplace.plugin_backfill.v1"

	SignalSessionActivity = "step23.marketplace.session_activity"

	ActivityAssembleSessionSnapshot = "step23.marketplace.assemble_session_snapshot"
	ActivityResolveEntitledPlugins  = "step23.marketplace.resolve_entitled_plugins"
	ActivityExecutePlugin           = "step23.marketplace.execute_plugin"
	ActivityReportPluginOverage     = "step23.marketplace.report_plugin_overage"
	ActivityListBackfillSessions    = "step23.marketplace.list_backfill_sessions"

	SearchAttrOrgID     = "Step23OrgId"
	SearchAttrSessionID = "Step23SessionId"
	SearchAttrPluginID  = "Step23PluginId"

	Retention7Days = 7 * 24 * time.Hour

	TriggerAutoCompleted = "auto_completed"
	TriggerOnDemand      = "on_demand"
	TriggerBackfill      = "backfill"

	// MaxInlinePayloadBytes bounds fallback inline payloads when no object store is attached.
	// Whenever an ObjectReader (GCS / local store) is configured, Temporal workflows pass
	// lightweight claim-check keys via SessionEnvelope.SnapshotKey instead of inline JSON.
	MaxInlinePayloadBytes = 768 * 1024
)

// PluginWorkflowName returns the canonical Temporal workflow identifier for a Marketplace plugin.
func PluginWorkflowName(pluginID string) string {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid == "" {
		pid = "unknown"
	}
	return "step23.plugin." + pid + ".v1"
}

// OverageReporter reports 1 metered overage unit to Stripe for a plugin synthesis above quota.
// Returning an error allows Temporal's activity retry policy to retry transient Stripe failures
// without re-running the upstream AI synthesis activity.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int) error

// PluginHandler executes a single Session Marketplace plugin inside a Temporal Activity.
type PluginHandler interface {
	PluginID() string
	HandleSession(ctx context.Context, env SessionEnvelope) (PluginTaskResult, error)
}

// SessionLifecycleParams configures a per-session Temporal quiet-window workflow.
type SessionLifecycleParams struct {
	OrgID             string `json:"org_id"`
	SessionID         string `json:"session_id"`
	QuietWindowMS     int64  `json:"quiet_window_ms"`
	EnableSearchAttrs bool   `json:"enable_search_attrs,omitempty"`
}

// SessionActivitySignal notifies SessionLifecycleWorkflow of run activity or finalization.
type SessionActivitySignal struct {
	RunID      string `json:"run_id"`
	Finalized  bool   `json:"finalized"`
	AtUnixNano int64  `json:"at_unix_nano"`
}

// AssembleSessionInput requests snapshot assembly + GCS claim-check persistence for a session.
type AssembleSessionInput struct {
	OrgID            string   `json:"org_id"`
	SessionID        string   `json:"session_id"`
	DocID            string   `json:"doc_id,omitempty"`
	SourceSessionIDs []string `json:"source_session_ids,omitempty"`
	CustomFocus      string   `json:"custom_focus,omitempty"`
	RequestedByEmail string   `json:"requested_by_email,omitempty"`
	TriggerSource    string   `json:"trigger_source"`
	TargetPlugin     string   `json:"target_plugin,omitempty"`
	AnalysisDepth    string   `json:"analysis_depth,omitempty"`
	ForceNewRevision bool     `json:"force_new_revision,omitempty"`
	RequireQuietMS   int64    `json:"require_quiet_ms,omitempty"`
}

// SessionEnvelope is the compact claim-check reference passed across Temporal workflows and activities.
type SessionEnvelope struct {
	OrgID             string   `json:"org_id"`
	SessionID         string   `json:"session_id"`
	DocID             string   `json:"doc_id,omitempty"`
	SourceSessionIDs  []string `json:"source_session_ids,omitempty"`
	CustomFocus       string   `json:"custom_focus,omitempty"`
	RequestedByEmail  string   `json:"requested_by_email,omitempty"`
	SessionRevision   int      `json:"session_revision"`
	TriggerSource     string   `json:"trigger_source"`
	TargetPlugin      string   `json:"target_plugin,omitempty"`
	AnalysisDepth     string   `json:"analysis_depth,omitempty"`
	SnapshotKey       string   `json:"snapshot_key,omitempty"`
	InlinePayload     []byte   `json:"inline_payload,omitempty"`
	Published         bool     `json:"published"`
	EnableSearchAttrs bool     `json:"enable_search_attrs,omitempty"`
	ExternalReview    bool     `json:"external_review,omitempty"`
}

// ResolveEntitlementsInput resolves entitled active plugin IDs for an organization.
type ResolveEntitlementsInput struct {
	OrgID          string `json:"org_id"`
	TargetPlugin   string `json:"target_plugin,omitempty"`
	ExternalReview bool   `json:"external_review,omitempty"`
}

// PluginTaskInput dispatches one SessionEnvelope to a specific Marketplace plugin workflow/activity.
type PluginTaskInput struct {
	PluginID string          `json:"plugin_id"`
	Envelope SessionEnvelope `json:"envelope"`
}

// PluginTaskResult summarizes the execution of one Marketplace plugin for a session revision.
type PluginTaskResult struct {
	PluginID        string                    `json:"plugin_id"`
	OrgID           string                    `json:"org_id"`
	SessionID       string                    `json:"session_id"`
	SessionRevision int                       `json:"session_revision"`
	Processed       bool                      `json:"processed"`
	Overage         bool                      `json:"overage,omitempty"`
	Subscription    tenant.PluginSubscription `json:"subscription,omitempty"`
}

// ReportOverageInput carries idempotent Stripe metered overage parameters for ActivityReportPluginOverage.
type ReportOverageInput struct {
	PluginID        string                    `json:"plugin_id"`
	OrgID           string                    `json:"org_id"`
	SessionID       string                    `json:"session_id"`
	SessionRevision int                       `json:"session_revision"`
	Subscription    tenant.PluginSubscription `json:"subscription"`
}

// BackfillPluginInput configures a 7-day org backfill workflow when subscribing to a plugin.
type BackfillPluginInput struct {
	OrgID             string `json:"org_id"`
	PluginID          string `json:"plugin_id"`
	MaxSessions       int    `json:"max_sessions,omitempty"`
	EnableSearchAttrs bool   `json:"enable_search_attrs,omitempty"`
}

// BackfillPluginResult reports how many historical 7-day sessions were backfilled for a plugin.
type BackfillPluginResult struct {
	OrgID    string `json:"org_id"`
	PluginID string `json:"plugin_id"`
	Replayed int    `json:"replayed"`
}

// EntitlementEventV1 describes the active plugin set for an organization.
type EntitlementEventV1 struct {
	SchemaVersion int      `json:"schema_version"`
	OrgID         string   `json:"org_id"`
	ActivePlugins []string `json:"active_plugins"`
	UpdatedAt     string   `json:"updated_at"`
}

// SessionSnapshotV1 packages all 23step data for a completed session so downstream
// Marketplace plugins never need repository access or live tenant DB credentials.
type SessionSnapshotV1 struct {
	SchemaVersion        int                `json:"schema_version"`
	OrgID                string             `json:"org_id"`
	SessionID            string             `json:"session_id"`
	ConversationID       string             `json:"conversation_id,omitempty"`
	SessionRevision      int                `json:"session_revision"`
	TriggerSource        string             `json:"trigger_source"`
	TargetPlugin         string             `json:"target_plugin,omitempty"`
	AnalysisDepth        string             `json:"analysis_depth,omitempty"`
	Title                string             `json:"title"`
	OwnerEmail           string             `json:"owner_email"`
	Visibility           string             `json:"visibility"`
	Discoverability      string             `json:"discoverability"`
	Hostname             string             `json:"hostname,omitempty"`
	Harness              string             `json:"harness,omitempty"`
	Model                string             `json:"model,omitempty"`
	GitRepo              string             `json:"git_repo,omitempty"`
	GitBranch            string             `json:"git_branch,omitempty"`
	Workspace            string             `json:"workspace,omitempty"`
	CreatedAt            string             `json:"created_at"`
	CompletedAt          string             `json:"completed_at"`
	DurationMS           int64              `json:"duration_ms"`
	TotalInputTokens     int64              `json:"total_input_tokens"`
	TotalOutputTokens    int64              `json:"total_output_tokens"`
	TotalCacheReadTokens int64              `json:"total_cache_read_tokens"`
	TotalTokens          int64              `json:"total_tokens"`
	RunCount             int                `json:"run_count"`
	StepCount            int                `json:"step_count"`
	ScreenshotCount      int                `json:"screenshot_count"`
	ErrorCount           int                `json:"error_count"`
	OverflowObjectKey    string             `json:"overflow_object_key,omitempty"`
	Runs                 []SnapshotRun      `json:"runs,omitempty"`
	Keyframes            []SnapshotKeyframe `json:"keyframes,omitempty"`
	Redactions           map[string]int     `json:"redactions,omitempty"`
	RedactionSources     []string           `json:"redaction_sources,omitempty"`
}

type SnapshotRun struct {
	RunID           string            `json:"run_id"`
	ShareID         string            `json:"share_id,omitempty"`
	Name            string            `json:"name"`
	ScreenW         int               `json:"screen_w,omitempty"`
	ScreenH         int               `json:"screen_h,omitempty"`
	IsBackground    bool              `json:"is_background,omitempty"`
	BackgroundKind  string            `json:"background_kind,omitempty"`
	AgentName       string            `json:"agent_name,omitempty"`
	AgentRole       string            `json:"agent_role,omitempty"`
	Harness         string            `json:"harness,omitempty"`
	Model           string            `json:"model,omitempty"`
	GitRepo         string            `json:"git_repo,omitempty"`
	GitBranch       string            `json:"git_branch,omitempty"`
	Workspace       string            `json:"workspace,omitempty"`
	CreatedAt       string            `json:"created_at"`
	FinalizedAt     string            `json:"finalized_at,omitempty"`
	DurationMS      int64             `json:"duration_ms,omitempty"`
	Outcome         string            `json:"outcome,omitempty"`
	OutcomeDetail   string            `json:"outcome_detail,omitempty"`
	Killed          bool              `json:"killed,omitempty"`
	InputTokens     int64             `json:"input_tokens,omitempty"`
	OutputTokens    int64             `json:"output_tokens,omitempty"`
	CacheReadTokens int64             `json:"cache_read_tokens,omitempty"`
	TotalTokens     int64             `json:"total_tokens,omitempty"`
	Prompt          string            `json:"prompt,omitempty"`
	PromptRedacted  []string          `json:"prompt_redacted,omitempty"`
	Traces          []SnapshotTrace   `json:"traces,omitempty"`
	Commands        []SnapshotCommand `json:"commands,omitempty"`
	Frames          []SnapshotFrame   `json:"frames,omitempty"`
	Comments        []SnapshotComment `json:"comments,omitempty"`
}

type SnapshotTrace struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Ts           string   `json:"ts"`
	DurationMS   int64    `json:"duration_ms,omitempty"`
	ToolName     string   `json:"tool_name,omitempty"`
	Status       string   `json:"status,omitempty"`
	Model        string   `json:"model,omitempty"`
	Text         string   `json:"text,omitempty"`
	Args         string   `json:"args,omitempty"`
	Result       string   `json:"result,omitempty"`
	Redacted     []string `json:"redacted,omitempty"`
	InputTokens  int64    `json:"input_tokens,omitempty"`
	OutputTokens int64    `json:"output_tokens,omitempty"`
}

type SnapshotCommand struct {
	Seq        int      `json:"seq"`
	BranchID   string   `json:"branch_id,omitempty"`
	Command    string   `json:"command"`
	Cwd        string   `json:"cwd,omitempty"`
	Shell      string   `json:"shell,omitempty"`
	ExitCode   *int     `json:"exit_code,omitempty"`
	Redacted   []string `json:"redacted,omitempty"`
	StartedAt  string   `json:"started_at"`
	DurationMS *int     `json:"duration_ms,omitempty"`
	Note       string   `json:"note,omitempty"`
}

type SnapshotFrame struct {
	Seq          int    `json:"seq"`
	BranchID     string `json:"branch_id,omitempty"`
	Ts           string `json:"ts"`
	Trigger      string `json:"trigger,omitempty"`
	X            int    `json:"x,omitempty"`
	Y            int    `json:"y,omitempty"`
	KeyCategory  string `json:"key_category,omitempty"`
	App          string `json:"app,omitempty"`
	WindowTitle  string `json:"window_title,omitempty"`
	URL          string `json:"url,omitempty"`
	Description  string `json:"description,omitempty"`
	Title        string `json:"title,omitempty"`
	ArtifactKind string `json:"artifact_kind,omitempty"`
	ArtifactName string `json:"artifact_name,omitempty"`
}

type SnapshotComment struct {
	Target string `json:"target"`
	Author string `json:"author,omitempty"`
	Body   string `json:"body"`
	At     string `json:"at,omitempty"`
}

type SnapshotKeyframe struct {
	RunID      string `json:"run_id"`
	ShareID    string `json:"share_id,omitempty"`
	BranchID   string `json:"branch_id,omitempty"`
	Seq        int    `json:"seq"`
	Timestamp  string `json:"ts"`
	Trigger    string `json:"trigger,omitempty"`
	X          int    `json:"x,omitempty"`
	Y          int    `json:"y,omitempty"`
	ScreenW    int    `json:"screen_w,omitempty"`
	ScreenH    int    `json:"screen_h,omitempty"`
	Caption    string `json:"caption,omitempty"`
	App        string `json:"app,omitempty"`
	Window     string `json:"window,omitempty"`
	URL        string `json:"url,omitempty"`
	ThumbPath  string `json:"thumb_path"`
	FullPath   string `json:"full_path"`
	JPEGBase64 string `json:"jpeg_base64,omitempty"`
}
