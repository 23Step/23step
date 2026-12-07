//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package guidecraft

import "github.com/23Step/23step/server/ee/auditplugins"

const (
	PluginGuideCraft = "guidecraft"

	VerdictPublishReady        = "Publish Ready"
	VerdictInternalWalkthrough = "Internal Walkthrough"
	VerdictCLIRunbook          = "CLI / API Runbook"
)

// PrerequisiteItem describes a starting condition, permission, or route needed before following a guide.
type PrerequisiteItem struct {
	Label  string `json:"label"`
	Detail string `json:"detail"`
	Kind   string `json:"kind"` // role, url, config, env
}

// GuideStep represents one annotated step in a GuideCraft product guide.
type GuideStep struct {
	StepNumber          int                          `json:"step_number"`
	Title               string                       `json:"title"`
	ActionType          string                       `json:"action_type"` // navigate, click, input, configure, verify, cli
	UIElement           string                       `json:"ui_element,omitempty"`
	PageURL             string                       `json:"page_url,omitempty"`
	RawURL              string                       `json:"raw_url,omitempty"`
	CustomerInstruction string                       `json:"customer_instruction"`
	InternalNote        string                       `json:"internal_note,omitempty"`
	ExpectedResult      string                       `json:"expected_result"`
	CalloutLabel        string                       `json:"callout_label,omitempty"`
	CommandSnippet      string                       `json:"command_snippet,omitempty"`
	HasHotspot          bool                         `json:"has_hotspot,omitempty"`
	HotspotX            float64                      `json:"hotspot_x,omitempty"` // 0.0 .. 1.0 normalized horizontal position
	HotspotY            float64                      `json:"hotspot_y,omitempty"` // 0.0 .. 1.0 normalized vertical position
	RunID               string                       `json:"run_id,omitempty"`
	BranchID            string                       `json:"branch_id,omitempty"`
	Seq                 int                          `json:"seq,omitempty"`
	ThumbPath           string                       `json:"thumb_path,omitempty"`
	FullPath            string                       `json:"full_path,omitempty"`
	RedactedThumb       string                       `json:"redacted_thumb,omitempty"`
	RedactedFull        string                       `json:"redacted_full,omitempty"`
	RedactedKey         string                       `json:"redacted_key,omitempty"`
	PIIStatus           string                       `json:"pii_status,omitempty"`
	PIIBoxes            []auditplugins.NormalizedBox `json:"pii_boxes,omitempty"`
	StepHref            string                       `json:"step_href,omitempty"`
}

// FlowNode represents one stage in the interactive GuideCraft user-journey flow diagram.
type FlowNode struct {
	ID         string `json:"id"`
	StepNumber int    `json:"step_number"`
	Label      string `json:"label"`
	Sublabel   string `json:"sublabel"`
	Kind       string `json:"kind"` // start, action, verify, done
}

// FlowDiagram describes the end-to-end product walkthrough journey rendered as an interactive SVG.
type FlowDiagram struct {
	Title   string     `json:"title"`
	Caption string     `json:"caption"`
	Nodes   []FlowNode `json:"nodes"`
}

// VerificationItem records an executed check, test command, or browser transition backing the guide.
type VerificationItem struct {
	Check   string `json:"check"`
	Command string `json:"command,omitempty"`
	Status  string `json:"status"` // Verified, Advisory
	Detail  string `json:"detail"`
	RunStep string `json:"run_step,omitempty"`
}

// TroubleshootingItem captures an edge case, error state, or FAQ mined from session traces and diffs.
type TroubleshootingItem struct {
	Symptom    string `json:"symptom"`
	Cause      string `json:"cause"`
	Resolution string `json:"resolution"`
}

// CodeTouchItem links product guide behavior back to underlying routes, UI components, or files for internal teams.
type CodeTouchItem struct {
	File     string `json:"file"`
	Action   string `json:"action"`
	Role     string `json:"role"` // UI Surface, Route / API, Docs / Config, Test Coverage
	Summary  string `json:"summary"`
	StepHref string `json:"step_href,omitempty"`
}

// RunLedgerRow summarizes one session run that contributed to the product guide.
type RunLedgerRow struct {
	RunID    string `json:"run_id"`
	RunLabel string `json:"run_label"`
	Role     string `json:"role"`
	Model    string `json:"model"`
	Duration string `json:"duration"`
	Steps    int    `json:"steps"`
	Frames   int    `json:"frames"`
	Outcome  string `json:"outcome"`
	StepHref string `json:"step_href"`
}

//KPICard summarizes guide readiness dimensions at the top of the reader.
type KPICard struct {
	Label    string `json:"label"`
	Badge    string `json:"badge"`
	Headline string `json:"headline"`
	Detail   string `json:"detail"`
	Severity string `json:"severity"` // verified, low, medium
	JumpSec  string `json:"jump_sec"`
}

// StructuredGuide is the full structured payload persisted in plugin_guidecraft_documents.sections_json.
type StructuredGuide struct {
	GuideTitle           string                `json:"guide_title"`
	Subtitle             string                `json:"subtitle"`
	Summary              string                `json:"summary"`
	Audience             string                `json:"audience"`
	EstimatedTime        string                `json:"estimated_time"`
	ReadinessScore       int                   `json:"readiness_score"`
	Verdict              string                `json:"verdict"`
	VerdictReason        string                `json:"verdict_reason"`
	TargetPersonas       []string              `json:"target_personas"`
	KPIs                 []KPICard             `json:"kpis"`
	Prerequisites        []PrerequisiteItem    `json:"prerequisites"`
	Steps                []GuideStep           `json:"steps"`
	Flow                 FlowDiagram           `json:"flow"`
	VerificationReceipts []VerificationItem    `json:"verification_receipts"`
	Troubleshooting      []TroubleshootingItem `json:"troubleshooting"`
	ImplementationLinks  []CodeTouchItem       `json:"implementation_links"`
	RunMatrix            []RunLedgerRow        `json:"run_matrix"`
}

// GenerationResult packages the StructuredGuide together with exportable Markdown and standalone Embed HTML.
type GenerationResult struct {
	Structured   StructuredGuide
	Markdown     string
	EmbedHTML    string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
