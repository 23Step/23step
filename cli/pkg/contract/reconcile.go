package contract

// OpenReconcileRun summarizes an unfinalized run on the server so a local
// reconciler daemon can inspect the corresponding local IDE database or
// transcript even if the run was started long before the default lookback window.
type OpenReconcileRun struct {
	RunID          string `json:"run_id"`
	SessionID      string `json:"session_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	Harness        string `json:"harness,omitempty"`
	Hostname       string `json:"hostname,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	IsBackground   bool   `json:"is_background,omitempty"`
}

// OpenReconcileRunsResponse is returned by GET /runs/reconcile/open.
type OpenReconcileRunsResponse struct {
	Runs []OpenReconcileRun `json:"runs"`
}

// ReconcileStep is one canonical step extracted from a local harness DB or transcript.
type ReconcileStep struct {
	Key             string `json:"key,omitempty"`
	Kind            string `json:"kind"`
	Ts              string `json:"ts,omitempty"`
	DurationMS      int64  `json:"duration_ms,omitempty"`
	ToolName        string `json:"tool_name,omitempty"`
	Model           string `json:"model,omitempty"`
	Status          string `json:"status,omitempty"`
	Text            string `json:"text,omitempty"`
	Args            string `json:"args,omitempty"`
	Result          string `json:"result,omitempty"`
	Cwd             string `json:"cwd,omitempty"`
	Shell           string `json:"shell,omitempty"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	InputTokens     int64  `json:"input_tokens,omitempty"`
	OutputTokens    int64  `json:"output_tokens,omitempty"`
	CacheReadTokens int64  `json:"cache_read_tokens,omitempty"`
	TotalTokens     int64  `json:"total_tokens,omitempty"`
}

// ReconcileRun is one turn (or background task) inside a ReconcileSession.
type ReconcileRun struct {
	RunID          string          `json:"run_id,omitempty"`
	CorrelationID  string          `json:"correlation_id,omitempty"`
	Prompt         string          `json:"prompt,omitempty"`
	CreatedAt      string          `json:"created_at,omitempty"`
	Finalized       bool            `json:"finalized,omitempty"`
	FinalizedAt     string          `json:"finalized_at,omitempty"`
	LastActivityAt  string          `json:"last_activity_at,omitempty"`
	Killed          bool            `json:"killed,omitempty"`
	Outcome        string          `json:"outcome,omitempty"`
	Status         string          `json:"status,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	IsBackground   bool            `json:"is_background,omitempty"`
	BackgroundKind string          `json:"background_kind,omitempty"`
	PreviousRunID   string          `json:"previous_run_id,omitempty"`
	Model           string          `json:"model,omitempty"`
	ThinkingLevel   string          `json:"thinking_level,omitempty"`
	CreateIfMissing bool            `json:"create_if_missing,omitempty"`
	Steps           []ReconcileStep `json:"steps,omitempty"`
}

// ReconcileSession describes the local ground-truth state of one conversation
// session in Antigravity, Cursor, Claude Code, Gemini CLI, or Grok Bot.
type ReconcileSession struct {
	Harness              string         `json:"harness"`
	SessionID            string         `json:"session_id"`
	ConversationID       string         `json:"conversation_id,omitempty"`
	SessionTitle         string         `json:"session_title,omitempty"`
	AgentName            string         `json:"agent_name,omitempty"`
	AgentRole            string         `json:"agent_role,omitempty"`
	GitRepo              string         `json:"git_repo,omitempty"`
	GitBranch            string         `json:"git_branch,omitempty"`
	Workspace            string         `json:"workspace,omitempty"`
	Hostname             string         `json:"hostname,omitempty"`
	ParentSessionID      string         `json:"parent_session_id,omitempty"`
	ParentConversationID string         `json:"parent_conversation_id,omitempty"`
	IsBackground         bool           `json:"is_background,omitempty"`
	BackgroundKind       string         `json:"background_kind,omitempty"`
	Killed               bool           `json:"killed,omitempty"`
	Idle                 bool           `json:"idle,omitempty"`
	IdleAt               string         `json:"idle_at,omitempty"`
	CreateMissingRuns    bool           `json:"create_missing_runs,omitempty"`
	Runs                 []ReconcileRun `json:"runs,omitempty"`
}

// ReconcileRequest is the payload for POST /runs/reconcile.
type ReconcileRequest struct {
	Hostname string             `json:"hostname,omitempty"`
	Sessions []ReconcileSession `json:"sessions"`
}

// ReconcileResponse summarizes changes applied by POST /runs/reconcile.
type ReconcileResponse struct {
	OK              bool `json:"ok"`
	SessionsUpdated int  `json:"sessions_updated"`
	RunsCreated     int  `json:"runs_created"`
	RunsUpdated     int  `json:"runs_updated"`
	RunsFinalized   int  `json:"runs_finalized"`
	StepsInserted   int  `json:"steps_inserted"`
	StepsEnriched   int  `json:"steps_enriched"`
}
