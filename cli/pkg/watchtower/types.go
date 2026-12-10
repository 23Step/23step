// Package watchtower implements 23step Watchtower: passive MCP/tool/skill
// inventory contracts, org-level policy files (ASK/DENY regex rules by event
// type), modular network/MCP proxy configuration files, deterministic DLP and
// entropy inspection, MCP tool-schema hash pinning, stateful toxic-flow taint
// tracking, and embedded open-source safety-level presets.
package watchtower

import "time"

// CurrentSchemaVersion is the current Watchtower YAML/JSON config version.
const CurrentSchemaVersion = 1

// Safety presets (multiple choices by safety level plus explicit "off" mode).
const (
	PresetOff      = "off"
	PresetRelaxed  = "relaxed"
	PresetBalanced = "balanced"
	PresetStrict   = "strict"
	PresetCustom   = "custom"
)

// ValidPresets lists built-in selectable safety presets in ascending strictness.
var ValidPresets = []string{PresetOff, PresetRelaxed, PresetBalanced, PresetStrict}

// Rule actions.
const (
	ActionAllow = "allow"
	ActionAlert = "alert"
	ActionAsk   = "ask"
	ActionDeny  = "deny"
)

// Rule severities.
const (
	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"
)

// Canonical policy event types matched against rules.
const (
	TypePrompts       = "prompts"
	TypeThoughts      = "thoughts"
	TypeToolCalls     = "tool_calls"
	TypeToolResults   = "tool_results"
	TypeShellCommands = "shell_commands"
	TypeFileReads     = "file_reads"
	TypeFileEdits     = "file_edits"
	TypeMCPCalls      = "mcp_calls"
	TypeMCPResults    = "mcp_results"
	TypeAll           = "all"
)

// AllEventTypes lists all canonical event types supported in policy rules.
var AllEventTypes = []string{
	TypePrompts,
	TypeThoughts,
	TypeToolCalls,
	TypeToolResults,
	TypeShellCommands,
	TypeFileReads,
	TypeFileEdits,
	TypeMCPCalls,
	TypeMCPResults,
	TypeAll,
}

// Inventory item kinds passively discovered by Watchtower.
const (
	InvMCPServer = "mcp_server"
	InvMCPTool   = "mcp_tool"
	InvTool      = "tool"
	InvSkill     = "skill"
	InvRuleFile  = "rule_file"
	InvHook      = "hook"
)

// Inventory observation sources stored inside metadata_json.
const (
	InvSourceConfig   = "config"
	InvSourceTrace    = "trace"
	InvSourceMCPProxy = "mcp_proxy"
)

// Canonical zero-secret static hygiene risk flags detected during passive discovery.
const (
	RiskUnpinnedNPX         = "unpinned_npx"
	RiskUnpinnedUVX         = "unpinned_uvx"
	RiskPlaintextHTTP       = "plaintext_http"
	RiskLANBind             = "lan_bind"
	RiskWildcardAutoApprove = "wildcard_auto_approve"
)

// Alert sources.
const (
	SourcePolicy  = "policy"
	SourceNetwork = "network"
)

// Alert resolution statuses.
const (
	StatusPending           = "pending"
	StatusApproved          = "approved"
	StatusDenied            = "denied"
	StatusApprovedDownvoted = "approved_downvoted"
	StatusUpvoted           = "upvoted"
	StatusTimedOut          = "timed_out"
	StatusAlertOnly         = "alert"
)

// Vote kinds emitted from the live widget / Watchtower UI.
//   - downvote (on ASK): signals admin the rule should be removed (and approves once)
//   - upvote (on DENY): signals admin the rule should be relaxed from DENY to ASK
const (
	VoteDownvote = "downvote"
	VoteUpvote   = "upvote"
)

// Network config file names (displayed separately from Policy File in the UI).
const (
	NetworkFileDomains = "domains.yaml"
	NetworkFileMCP     = "mcp.yaml"
	NetworkFileDLP     = "dlp.yaml"
	NetworkFileTaint   = "taint.yaml"
)

// StandardNetworkFiles lists the modular network proxy config files in UI order.
var StandardNetworkFiles = []string{
	NetworkFileDomains,
	NetworkFileMCP,
	NetworkFileDLP,
	NetworkFileTaint,
}

// DefaultListenAddr is the loopback default for the daemon forward HTTP/HTTPS proxy.
const DefaultListenAddr = "127.0.0.1:18787"

// DefaultAskTimeoutSeconds is the default wait window for an interactive ASK decision.
const DefaultAskTimeoutSeconds = 120

// PolicyFile is the org-level Watchtower policy document (policy.yaml).
type PolicyFile struct {
	Version                  int          `yaml:"version" json:"version"`
	Mode                     string       `yaml:"mode" json:"mode"`
	Description              string       `yaml:"description,omitempty" json:"description,omitempty"`
	AskTimeoutSeconds        int          `yaml:"ask_timeout_seconds,omitempty" json:"ask_timeout_seconds,omitempty"`
	OnTimeout                string       `yaml:"on_timeout,omitempty" json:"on_timeout,omitempty"`
	FailClosed               bool         `yaml:"fail_closed,omitempty" json:"fail_closed,omitempty"`
	GateNextToolOnPostMatch  bool         `yaml:"gate_next_tool_on_post_match,omitempty" json:"gate_next_tool_on_post_match,omitempty"`
	Rules                    []PolicyRule `yaml:"rules" json:"rules"`
}

// PolicyRule is one regex rule scoped to one or more agent event types.
type PolicyRule struct {
	ID            string   `yaml:"id" json:"id"`
	Name          string   `yaml:"name" json:"name"`
	Description   string   `yaml:"description,omitempty" json:"description,omitempty"`
	Enabled       bool     `yaml:"enabled" json:"enabled"`
	Action        string   `yaml:"action" json:"action"` // ask | deny
	Types         []string `yaml:"types" json:"types"`
	ToolPattern   string   `yaml:"tool_pattern,omitempty" json:"tool_pattern,omitempty"`
	Pattern       string   `yaml:"pattern" json:"pattern"`
	CaseSensitive bool     `yaml:"case_sensitive,omitempty" json:"case_sensitive,omitempty"`
	Severity      string   `yaml:"severity,omitempty" json:"severity,omitempty"`
	Category      string   `yaml:"category,omitempty" json:"category,omitempty"`
	Message       string   `yaml:"message,omitempty" json:"message,omitempty"`
	Tags          []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// DomainsConfig configures outbound HTTP / HTTPS CONNECT forward proxy gating.
type DomainsConfig struct {
	Version           int          `yaml:"version" json:"version"`
	Enabled           bool         `yaml:"enabled" json:"enabled"`
	Description       string       `yaml:"description,omitempty" json:"description,omitempty"`
	Listen            string       `yaml:"listen,omitempty" json:"listen,omitempty"`
	DefaultAction     string       `yaml:"default_action,omitempty" json:"default_action,omitempty"` // allow | ask | deny
	TLSMITMEnabled    bool         `yaml:"tls_mitm_enabled,omitempty" json:"tls_mitm_enabled,omitempty"`
	AskTimeoutSeconds int          `yaml:"ask_timeout_seconds,omitempty" json:"ask_timeout_seconds,omitempty"`
	OnTimeout         string       `yaml:"on_timeout,omitempty" json:"on_timeout,omitempty"`
	AllowDomains      []string     `yaml:"allow_domains,omitempty" json:"allow_domains,omitempty"`
	Rules             []DomainRule `yaml:"rules" json:"rules"`
}

// DomainRule matches outbound proxy host/path/method patterns.
type DomainRule struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Enabled     bool     `yaml:"enabled" json:"enabled"`
	Action      string   `yaml:"action" json:"action"` // allow | ask | deny
	HostPattern string   `yaml:"host_pattern" json:"host_pattern"`
	PathPattern string   `yaml:"path_pattern,omitempty" json:"path_pattern,omitempty"`
	Methods     []string `yaml:"methods,omitempty" json:"methods,omitempty"`
	Severity    string   `yaml:"severity,omitempty" json:"severity,omitempty"`
	Message     string   `yaml:"message,omitempty" json:"message,omitempty"`
}

// MCPProxyConfig configures MCP stdio and Streamable HTTP/SSE proxy enforcement.
type MCPProxyConfig struct {
	Version           int       `yaml:"version" json:"version"`
	Enabled           bool      `yaml:"enabled" json:"enabled"`
	Description       string    `yaml:"description,omitempty" json:"description,omitempty"`
	DefaultAction     string    `yaml:"default_action,omitempty" json:"default_action,omitempty"` // allow | ask | deny
	PinSchemas        bool      `yaml:"pin_schemas,omitempty" json:"pin_schemas,omitempty"`
	OnSchemaChange    string    `yaml:"on_schema_change,omitempty" json:"on_schema_change,omitempty"` // alert | ask | deny
	BlockUnpinnedNPX  bool      `yaml:"block_unpinned_npx,omitempty" json:"block_unpinned_npx,omitempty"`
	BlockLANBind      bool      `yaml:"block_lan_bind,omitempty" json:"block_lan_bind,omitempty"`
	AskTimeoutSeconds int       `yaml:"ask_timeout_seconds,omitempty" json:"ask_timeout_seconds,omitempty"`
	OnTimeout         string    `yaml:"on_timeout,omitempty" json:"on_timeout,omitempty"`
	AllowedServers    []string  `yaml:"allowed_servers,omitempty" json:"allowed_servers,omitempty"`
	DeniedServers     []string  `yaml:"denied_servers,omitempty" json:"denied_servers,omitempty"`
	Rules             []MCPRule `yaml:"rules" json:"rules"`
}

// MCPRule matches an MCP server, tool name, request arguments, or response body.
type MCPRule struct {
	ID              string `yaml:"id" json:"id"`
	Name            string `yaml:"name" json:"name"`
	Description     string `yaml:"description,omitempty" json:"description,omitempty"`
	Enabled         bool   `yaml:"enabled" json:"enabled"`
	Action          string `yaml:"action" json:"action"` // allow | ask | deny
	ServerPattern   string `yaml:"server_pattern,omitempty" json:"server_pattern,omitempty"`
	ToolPattern     string `yaml:"tool_pattern,omitempty" json:"tool_pattern,omitempty"`
	ArgsPattern     string `yaml:"args_pattern,omitempty" json:"args_pattern,omitempty"`
	ResponsePattern string `yaml:"response_pattern,omitempty" json:"response_pattern,omitempty"`
	Severity        string `yaml:"severity,omitempty" json:"severity,omitempty"`
	Message         string `yaml:"message,omitempty" json:"message,omitempty"`
}

// DLPConfig configures deterministic secret, PII, entropy, and base64 scanning.
type DLPConfig struct {
	Version               int       `yaml:"version" json:"version"`
	Enabled               bool      `yaml:"enabled" json:"enabled"`
	Description           string    `yaml:"description,omitempty" json:"description,omitempty"`
	ScanRequests          bool      `yaml:"scan_requests,omitempty" json:"scan_requests,omitempty"`
	ScanResponses         bool      `yaml:"scan_responses,omitempty" json:"scan_responses,omitempty"`
	ScanMCP               bool      `yaml:"scan_mcp,omitempty" json:"scan_mcp,omitempty"`
	UseBuiltinSecretRules bool      `yaml:"use_builtin_secret_rules,omitempty" json:"use_builtin_secret_rules,omitempty"`
	BuiltinSecretAction   string    `yaml:"builtin_secret_action,omitempty" json:"builtin_secret_action,omitempty"` // ask | deny | alert
	EntropyEnabled        bool      `yaml:"entropy_enabled,omitempty" json:"entropy_enabled,omitempty"`
	EntropyThreshold      float64   `yaml:"entropy_threshold,omitempty" json:"entropy_threshold,omitempty"`
	EntropyMinLength      int       `yaml:"entropy_min_length,omitempty" json:"entropy_min_length,omitempty"`
	EntropyAction         string    `yaml:"entropy_action,omitempty" json:"entropy_action,omitempty"` // ask | deny | alert
	PeekBase64            bool      `yaml:"peek_base64,omitempty" json:"peek_base64,omitempty"`
	RedactResponses       bool      `yaml:"redact_responses,omitempty" json:"redact_responses,omitempty"`
	Rules                 []DLPRule `yaml:"rules" json:"rules"`
}

// DLPRule is a custom regex rule evaluated across proxy request/response bodies.
type DLPRule struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Enabled     bool   `yaml:"enabled" json:"enabled"`
	Action      string `yaml:"action" json:"action"`       // ask | deny | alert
	Direction   string `yaml:"direction" json:"direction"` // request | response | both
	Pattern     string `yaml:"pattern" json:"pattern"`
	Severity    string `yaml:"severity,omitempty" json:"severity,omitempty"`
	Message     string `yaml:"message,omitempty" json:"message,omitempty"`
}

// TaintConfig configures stateful toxic-flow ("lethal trifecta") tracking.
type TaintConfig struct {
	Version          int           `yaml:"version" json:"version"`
	Enabled          bool          `yaml:"enabled" json:"enabled"`
	Description      string        `yaml:"description,omitempty" json:"description,omitempty"`
	TTLMinutes       int           `yaml:"ttl_minutes,omitempty" json:"ttl_minutes,omitempty"`
	SensitiveSources []TaintSource `yaml:"sensitive_sources,omitempty" json:"sensitive_sources,omitempty"`
	UntrustedSources []TaintSource `yaml:"untrusted_sources,omitempty" json:"untrusted_sources,omitempty"`
	Flows            []TaintFlow   `yaml:"flows" json:"flows"`
}

// TaintSource adds a session tag whenever matching input/tool activity occurs.
type TaintSource struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	Tag         string   `yaml:"tag" json:"tag"`
	Types       []string `yaml:"types,omitempty" json:"types,omitempty"`
	ToolPattern string   `yaml:"tool_pattern,omitempty" json:"tool_pattern,omitempty"`
	Pattern     string   `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	HostPattern string   `yaml:"host_pattern,omitempty" json:"host_pattern,omitempty"`
}

// TaintFlow fires when a session holds all RequiredTags and triggers a matching egress action.
type TaintFlow struct {
	ID                string   `yaml:"id" json:"id"`
	Name              string   `yaml:"name" json:"name"`
	Description       string   `yaml:"description,omitempty" json:"description,omitempty"`
	Enabled           bool     `yaml:"enabled" json:"enabled"`
	RequiredTags      []string `yaml:"required_tags" json:"required_tags"`
	EgressTypes       []string `yaml:"egress_types,omitempty" json:"egress_types,omitempty"`
	EgressToolPattern string   `yaml:"egress_tool_pattern,omitempty" json:"egress_tool_pattern,omitempty"`
	EgressPattern     string   `yaml:"egress_pattern,omitempty" json:"egress_pattern,omitempty"`
	EgressHostPattern  string   `yaml:"egress_host_pattern,omitempty" json:"egress_host_pattern,omitempty"`
	EgressExcludeHosts []string `yaml:"egress_exclude_hosts,omitempty" json:"egress_exclude_hosts,omitempty"`
	Action             string   `yaml:"action" json:"action"` // ask | deny
	Severity          string   `yaml:"severity,omitempty" json:"severity,omitempty"`
	Message           string   `yaml:"message,omitempty" json:"message,omitempty"`
}

// NetworkFileDoc is one named network configuration file synced between server and daemon.
type NetworkFileDoc struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // domains | mcp | dlp | taint | custom
	Content   string `json:"content"`
	UpdatedAt string `json:"updated_at,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
	Version   int64  `json:"version,omitempty"`
}

// ConfigBundle is the complete org Watchtower configuration downloaded by the daemon and UI.
type ConfigBundle struct {
	OrgID         string           `json:"org_id,omitempty"`
	Version       int64            `json:"version"`
	ETag          string           `json:"etag"`
	PolicyPreset  string           `json:"policy_preset"`
	PolicyYAML    string           `json:"policy_yaml"`
	PolicyUpdated string           `json:"policy_updated_at,omitempty"`
	PolicyBy      string           `json:"policy_updated_by,omitempty"`
	NetworkPreset string           `json:"network_preset"`
	NetworkFiles  []NetworkFileDoc `json:"network_files"`
	CanManage     bool             `json:"can_manage,omitempty"`
	Presets       []PresetInfo     `json:"presets,omitempty"`
	SyncedAt      string           `json:"synced_at,omitempty"`
}

// PresetInfo describes one built-in OSS safety preset for UI & CLI pickers.
type PresetInfo struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	PolicyRules int    `json:"policy_rules"`
	AskRules    int    `json:"ask_rules"`
	DenyRules   int    `json:"deny_rules"`
	NetworkMode string `json:"network_mode"`
}

// EvalInput describes one agent event evaluated against Watchtower policy/taint rules.
type EvalInput struct {
	SessionID string `json:"session_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	EventType string `json:"event_type"`
	ToolName  string `json:"tool_name,omitempty"`
	Server    string `json:"server_name,omitempty"`
	Text      string `json:"text"`
	Target    string `json:"target,omitempty"`
	Harness   string `json:"harness,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Hostname  string `json:"hostname,omitempty"`
}

// EvalMatch represents a single matched Watchtower policy or network rule.
type EvalMatch struct {
	Matched        bool     `json:"matched"`
	Action         string   `json:"action"` // allow | alert | ask | deny
	Source         string   `json:"source"` // policy | network
	ConfigFile     string   `json:"config_file"`
	RuleID         string   `json:"rule_id"`
	RuleName       string   `json:"rule_name"`
	EventType      string   `json:"event_type,omitempty"`
	ToolName       string   `json:"tool_name,omitempty"`
	Target         string   `json:"target,omitempty"`
	Severity       string   `json:"severity,omitempty"`
	Category       string   `json:"category,omitempty"`
	Message        string   `json:"message,omitempty"`
	MatchPreview   string   `json:"match_preview,omitempty"`
	Pattern        string   `json:"pattern,omitempty"`
	TaintTags      []string `json:"taint_tags,omitempty"`
	SchemaHash     string   `json:"schema_hash,omitempty"`
	PrevSchemaHash string   `json:"prev_schema_hash,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	OnTimeout      string   `json:"on_timeout,omitempty"`
	RedactedBody   string   `json:"redacted_body,omitempty"`
	GateNextTool   bool     `json:"gate_next_tool,omitempty"`
}

// InventoryReportItem is one passively observed MCP server, tool, skill, rule file, or hook.
type InventoryReportItem struct {
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	ServerName     string `json:"server_name,omitempty"`
	SourcePath     string `json:"source_path,omitempty"`
	Endpoint       string `json:"endpoint,omitempty"`
	SchemaHash     string `json:"schema_hash,omitempty"`
	Harness        string `json:"harness,omitempty"`
	Repo           string `json:"repo,omitempty"`
	Hostname       string `json:"hostname,omitempty"`
	RunID          string `json:"run_id,omitempty"`
	ShareID        string `json:"share_id,omitempty"`
	CallIncrement  int64  `json:"call_increment,omitempty"`
	MetadataJSON   string `json:"metadata_json,omitempty"`
	ObservedAtUnix int64  `json:"observed_at_unix,omitempty"`
}

// InventoryMetadata is the structured metadata stored inside watchtower_inventory.metadata_json.
type InventoryMetadata struct {
	Transport    string   `json:"transport,omitempty"`
	Command      string   `json:"command,omitempty"`
	Events       []string `json:"events,omitempty"`
	EventCount   int      `json:"event_count,omitempty"`
	RiskFlags    []string `json:"risk_flags,omitempty"`
	Sources      []string `json:"sources,omitempty"`
	Repos        []string `json:"repos,omitempty"`
	Harnesses    []string `json:"harnesses,omitempty"`
	Hosts        []string `json:"hosts,omitempty"`
	Users        []string `json:"users,omitempty"`
	DriftSummary string   `json:"drift_summary,omitempty"`
	DriftAckAt   string   `json:"drift_ack_at,omitempty"`
	DriftAckBy   string   `json:"drift_ack_by,omitempty"`
}

// InventoryPosture summarizes how the active Watchtower policy/MCP config treats an inventory item.
type InventoryPosture struct {
	Status     string `json:"status"` // off | allowed | ask | deny | unlisted
	RuleID     string `json:"rule_id,omitempty"`
	RuleName   string `json:"rule_name,omitempty"`
	ConfigFile string `json:"config_file,omitempty"`
	Pinned     bool   `json:"pinned,omitempty"`
	Enforced   bool   `json:"enforced,omitempty"`
}

// AlertRecord is the shared wire format for Watchtower alerts in API responses & SSE live payloads.
type AlertRecord struct {
	ID             string   `json:"id"`
	OrgID          string   `json:"org_id,omitempty"`
	RunID          string   `json:"run_id,omitempty"`
	ShareID        string   `json:"share_id,omitempty"`
	StepURL        string   `json:"step_url,omitempty"`
	TraceEventID   string   `json:"trace_event_id,omitempty"`
	SessionID      string   `json:"session_id,omitempty"`
	Source         string   `json:"source"`      // policy | network
	ConfigFile     string   `json:"config_file"` // policy.yaml | domains.yaml | mcp.yaml | dlp.yaml | taint.yaml
	RuleID         string   `json:"rule_id"`
	RuleName       string   `json:"rule_name"`
	Action         string   `json:"action"` // ask | deny | alert
	Status         string   `json:"status"` // pending | approved | denied | approved_downvoted | upvoted | timed_out | alert
	EventType      string   `json:"event_type,omitempty"`
	ToolName       string   `json:"tool_name,omitempty"`
	Target         string   `json:"target,omitempty"`
	Severity       string   `json:"severity,omitempty"`
	Category       string   `json:"category,omitempty"`
	Message        string   `json:"message,omitempty"`
	MatchPreview   string   `json:"match_preview,omitempty"`
	Pattern        string   `json:"pattern,omitempty"`
	Harness        string   `json:"harness,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Hostname       string   `json:"hostname,omitempty"`
	UserEmail      string   `json:"user_email,omitempty"`
	ResolvedBy     string   `json:"resolved_by,omitempty"`
	ResolvedAt     string   `json:"resolved_at,omitempty"`
	Acknowledged   bool     `json:"acknowledged,omitempty"`
	CreatedAt      string   `json:"created_at"`
	CreatedAtUnix  int64    `json:"created_at_unix"`
	ExpiresAt      string   `json:"expires_at,omitempty"`
	ExpiresAtUnix  int64    `json:"expires_at_unix,omitempty"`
	TaintTags      []string `json:"taint_tags,omitempty"`
	SchemaHash     string   `json:"schema_hash,omitempty"`
	PrevSchemaHash string   `json:"prev_schema_hash,omitempty"`
	Downvotes      int64    `json:"downvotes,omitempty"`
	Upvotes        int64    `json:"upvotes,omitempty"`
}

// RuleVoteSummary aggregates developer votes per rule for admin review in the UI.
type RuleVoteSummary struct {
	Source         string `json:"source"`
	ConfigFile     string `json:"config_file"`
	RuleID         string `json:"rule_id"`
	RuleName       string `json:"rule_name,omitempty"`
	Downvotes      int64  `json:"downvotes"` // ASK rules voted to remove
	Upvotes        int64  `json:"upvotes"`   // DENY rules voted to change to ASK
	HitCount       int64  `json:"hit_count"`
	LastHitAt      string `json:"last_hit_at,omitempty"`
	LastAlertID    string `json:"last_alert_id,omitempty"`
	LastRunID      string `json:"last_run_id,omitempty"`
	LastShareID    string `json:"last_share_id,omitempty"`
	LastStepURL    string `json:"last_step_url,omitempty"`
	LastEventID    string `json:"last_event_id,omitempty"`
	LastMatchBrief string `json:"last_match_brief,omitempty"`
}

// SecurityGateEventArgs is the structured JSON stored in TraceEvent.Args for kind="security_gate".
type SecurityGateEventArgs struct {
	AlertID        string   `json:"alert_id,omitempty"`
	Source         string   `json:"source"`
	ConfigFile     string   `json:"config_file"`
	RuleID         string   `json:"rule_id"`
	RuleName       string   `json:"rule_name"`
	Action         string   `json:"action"`
	Status         string   `json:"status"`
	EventType      string   `json:"event_type,omitempty"`
	ToolName       string   `json:"tool_name,omitempty"`
	Target         string   `json:"target,omitempty"`
	Severity       string   `json:"severity,omitempty"`
	Category       string   `json:"category,omitempty"`
	Message        string   `json:"message,omitempty"`
	MatchPreview   string   `json:"match_preview,omitempty"`
	Pattern        string   `json:"pattern,omitempty"`
	ResolvedBy     string   `json:"resolved_by,omitempty"`
	ResolvedAt     string   `json:"resolved_at,omitempty"`
	TaintTags      []string `json:"taint_tags,omitempty"`
	SchemaHash     string   `json:"schema_hash,omitempty"`
	PrevSchemaHash string   `json:"prev_schema_hash,omitempty"`
	Downvotes      int64    `json:"downvotes,omitempty"`
	Upvotes        int64    `json:"upvotes,omitempty"`
	Timestamp      string   `json:"timestamp,omitempty"`
}

// EffectiveTimeout returns the clamped ASK timeout duration for a policy file.
func (p PolicyFile) EffectiveTimeout() time.Duration {
	sec := p.AskTimeoutSeconds
	if sec <= 0 {
		sec = DefaultAskTimeoutSeconds
	}
	if sec > 600 {
		sec = 600
	}
	return time.Duration(sec) * time.Second
}

// EffectiveOnTimeout returns "allow" or "deny" (default "deny").
func (p PolicyFile) EffectiveOnTimeout() string {
	if p.OnTimeout == ActionAllow {
		return ActionAllow
	}
	return ActionDeny
}
