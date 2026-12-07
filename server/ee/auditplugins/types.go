//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package auditplugins

const (
	PluginAegis  = "aegis"
	PluginAttest = "attest"

	// Aegis (Security) verdicts.
	VerdictPass               = "Pass"
	VerdictPassWithAdvisories = "Pass with advisories"
	VerdictConditional        = "Conditional"
	VerdictBlocked            = "Blocked"

	// Attest (Compliance) verdicts.
	VerdictCompliant               = "Compliant"
	VerdictCompliantWithAdvisories = "Compliant with advisories"
	VerdictActionRequired          = "Action required"
	VerdictNonCompliant            = "Non-compliant"

	// Diff security tiers.
	TierCritical = "critical"
	TierUI       = "ui"
	TierTests    = "tests"
)

// NormalizedBox represents a normalized [0..1] bounding box on a keyframe image
// where sensitive data (emails, account identifiers, tokens) was detected.
type NormalizedBox struct {
	X   float64 `json:"x"`
	Y   float64 `json:"y"`
	W   float64 `json:"w"`
	H   float64 `json:"h"`
	Tag string  `json:"tag,omitempty"`
}

// StructuredAudit is the unified JSON schema persisted in plugin_audit_documents.sections_json
// for both Aegis (Application Security) and Attest (Regulatory Compliance & Privacy).
type StructuredAudit struct {
	PluginID       string             `json:"plugin_id"`
	Score          int                `json:"score"`
	Verdict        string             `json:"verdict"`
	VerdictReason  string             `json:"verdict_reason"`
	Summary        string             `json:"summary"`
	Frameworks     []string           `json:"frameworks"`
	KPIs           []ScoreKPI         `json:"kpis"`
	DiffTriage     []DiffTriageItem   `json:"diff_triage"`
	Findings       []AuditFinding     `json:"findings"`
	Controls       []ControlItem      `json:"controls"`
	DLPChannels    []DLPChannelRow    `json:"dlp_channels"`
	VisualEvidence []VisualFrameItem  `json:"visual_evidence"`
	Diagram        DiagramSection     `json:"diagram"`
	CodeChanges    []CodeChangeItem   `json:"code_changes"`
	Commands       []CommandAuditRow  `json:"commands"`
	RunMatrix      []RunCustodyRow    `json:"run_matrix"`
	Attestation    AttestationPackage `json:"attestation"`
}

type ScoreKPI struct {
	Label    string `json:"label"`
	Badge    string `json:"badge"`
	Severity string `json:"severity"` // verified, low, medium, high
	Headline string `json:"headline"`
	Detail   string `json:"detail"`
	JumpSec  string `json:"jump_sec,omitempty"`
}

type DiffTriageItem struct {
	Tier         string `json:"tier"` // critical, ui, tests
	File         string `json:"file"`
	Action       string `json:"action"`
	Badge        string `json:"badge"`
	Summary      string `json:"summary"`
	LinesAdded   int    `json:"lines_added"`
	LinesRemoved int    `json:"lines_removed"`
}

type AuditFinding struct {
	ID          string   `json:"id"`
	Severity    string   `json:"severity"` // critical, high, medium, low, verified
	Category    string   `json:"category"`
	Frameworks  []string `json:"frameworks"`
	ControlRefs string   `json:"control_refs"`
	Title       string   `json:"title"`
	Evidence    string   `json:"evidence"`
	Remediation string   `json:"remediation"`
	StepRef     string   `json:"step_ref,omitempty"`
	JumpFile    string   `json:"jump_file,omitempty"`
}

type ControlItem struct {
	Framework   string `json:"framework"` // OWASP, SOC2, GDPR, ISO27001
	ControlID   string `json:"control_id"`
	Requirement string `json:"requirement"`
	Status      string `json:"status"`   // Pass, Advisory, Fail
	Severity    string `json:"severity"` // verified, low, medium, high
	Evidence    string `json:"evidence"`
}

type DLPChannelRow struct {
	Channel  string `json:"channel"`
	Volume   string `json:"volume"`
	Status   string `json:"status"`
	Severity string `json:"severity"` // verified, low, medium, high
	Detail   string `json:"detail"`
}

type VisualFrameItem struct {
	RunID         string          `json:"run_id"`
	BranchID      string          `json:"branch_id,omitempty"`
	Seq           int             `json:"seq"`
	ThumbPath     string          `json:"thumb_path"`
	FullPath      string          `json:"full_path"`
	RedactedThumb string          `json:"redacted_thumb,omitempty"`
	RedactedFull  string          `json:"redacted_full,omitempty"`
	RedactedKey   string          `json:"redacted_key,omitempty"`
	Label         string          `json:"label"`
	URL           string          `json:"url,omitempty"`
	Observation   string          `json:"observation"`
	PIIStatus     string          `json:"pii_status"`
	PIIBoxes      []NormalizedBox `json:"pii_boxes,omitempty"`
}

type DiagramSection struct {
	Title    string        `json:"title"`
	Boundary string        `json:"boundary"`
	Caption  string        `json:"caption"`
	Mermaid  string        `json:"mermaid"`
	Nodes    []DiagramNode `json:"nodes"`
	Edges    []DiagramEdge `json:"edges"`
}

type DiagramNode struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Sublabel string `json:"sublabel,omitempty"`
	Status   string `json:"status,omitempty"`
	Kind     string `json:"kind,omitempty"` // actor, verified, warning, high, service
}

type DiagramEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
	Warn  bool   `json:"warn,omitempty"`
}

type CodeChangeItem struct {
	File     string `json:"file"`
	Action   string `json:"action"`
	Tier     string `json:"tier"` // critical, ui, tests
	Badge    string `json:"badge"`
	Severity string `json:"severity"` // verified, low, medium, high
	Summary  string `json:"summary"`
	DiffHunk string `json:"diff_hunk"`
	RunID    string `json:"run_id,omitempty"`
	StepHref string `json:"step_href,omitempty"`
}

type CommandAuditRow struct {
	RunStep    string `json:"run_step"`
	Category   string `json:"category"` // privileged, nonzero, tests, read
	Label      string `json:"label"`
	Command    string `json:"command"`
	ExitCode   string `json:"exit_code"`
	Severity   string `json:"severity"` // verified, low, medium, high
	Assessment string `json:"assessment"`
}

type RunCustodyRow struct {
	RunID     string `json:"run_id"`
	RunLabel  string `json:"run_label"`
	Role      string `json:"role"`
	Model     string `json:"model"`
	CreatedAt string `json:"created_at"`
	Duration  string `json:"duration"`
	Steps     int    `json:"steps"`
	Frames    int    `json:"frames"`
	Outcome   string `json:"outcome"`
	StepHref  string `json:"step_href"`
}

type AttestationPackage struct {
	Schema            string         `json:"schema"`
	PluginID          string         `json:"plugin_id"`
	SessionID         string         `json:"session_id"`
	SessionRevision   int            `json:"session_revision"`
	SessionDigestSHA  string         `json:"session_digest_sha256"`
	Title             string         `json:"title"`
	GitRepo           string         `json:"git_repo,omitempty"`
	GitBranch         string         `json:"git_branch,omitempty"`
	Hostname          string         `json:"hostname,omitempty"`
	Score             int            `json:"score"`
	Verdict           string         `json:"verdict"`
	FrameworksChecked []string       `json:"frameworks_checked"`
	Counts            map[string]int `json:"counts"`
	LiveSecretsLeaked int            `json:"live_secrets_leaked"`
	RedactedKeyframes int            `json:"redacted_keyframes"`
	GeneratedAt       string         `json:"generated_at"`
}

type GenerationResult struct {
	Structured      StructuredAudit
	Markdown        string
	AttestationJSON string
	VertexModel     string
	InputTokens     int64
	OutputTokens    int64
}
