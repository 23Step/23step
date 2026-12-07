//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package stride

// Verdict constants classify overall session execution efficiency.
const (
	VerdictPeakStride      = "Peak Stride"
	VerdictTightenGuidance = "Tighten Repo Guidance"
	VerdictLoopHeavy       = "Loop & Retry Heavy"
)

// StructuredStride is persisted in plugin_stride_documents.sections_json and backs
// the interactive 8-section Stride reader UI, JSON export, and Markdown export.
type StructuredStride struct {
	Score            int                   `json:"score"`
	Verdict          string                `json:"verdict"`
	VerdictReason    string                `json:"verdict_reason"`
	TLDR             string                `json:"tldr"`
	Pillars          []PillarScore         `json:"pillars"`
	Metrics          SummaryMetrics        `json:"metrics"`
	Simulator        []SimulatorOption     `json:"simulator"`
	TimeBudget       []BudgetSegment       `json:"time_budget"`
	Hotspots         []FileChurnItem       `json:"hotspots"`
	Findings         []FindingItem         `json:"findings"`
	Diagram          StrideDiagram         `json:"diagram"`
	Errors           []ErrorAuditItem      `json:"errors"`
	Truncations      []TruncationItem      `json:"truncations"`
	AgentsMDRules    []AgentsMDRule        `json:"agents_md_rules"`
	CombinedAgentsMD string                `json:"combined_agents_md"`
	PromptPlaybook   PromptPlaybookSection `json:"prompt_playbook"`
	RunMatrix        []RunMatrixRow        `json:"run_matrix"`
}

type PillarScore struct {
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Max    int    `json:"max"`
	Detail string `json:"detail"`
}

type SummaryMetrics struct {
	ForegroundDurationS       int    `json:"foreground_duration_s"`
	ForegroundDurationLabel   string `json:"foreground_duration_label"`
	RecoverableDurationS      int    `json:"recoverable_duration_s"`
	RecoverableDurationLabel  string `json:"recoverable_duration_label"`
	RecoverablePct            int    `json:"recoverable_pct"`
	OptimalDurationS          int    `json:"optimal_duration_s"`
	OptimalDurationLabel      string `json:"optimal_duration_label"`
	MergedPromptDurationS     int    `json:"merged_prompt_duration_s"`
	MergedPromptDurationLabel string `json:"merged_prompt_duration_label"`
	TotalRuns                 int    `json:"total_runs"`
	ForegroundRuns            int    `json:"foreground_runs"`
	BackgroundRuns            int    `json:"background_runs"`
	TotalSteps                int    `json:"total_steps"`
	TotalToolExecutions       int    `json:"total_tool_executions"`
	AvoidableToolExecutions   int    `json:"avoidable_tool_executions"`
	AvoidableToolPct          int    `json:"avoidable_tool_pct"`
	UniqueFilesRead           int    `json:"unique_files_read"`
	UniqueFilesMutated        int    `json:"unique_files_mutated"`
	ErrorCount                int    `json:"error_count"`
	TruncationCount           int    `json:"truncation_count"`
}

type SimulatorOption struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Detail       string `json:"detail"`
	SavedSeconds int    `json:"saved_seconds"`
	SavedCalls   int    `json:"saved_calls"`
	BonusPoints  int    `json:"bonus_points"`
	DefaultOn    bool   `json:"default_on"`
}

type BudgetSegment struct {
	Label   string `json:"label"`
	Seconds int    `json:"seconds"`
	Pct     int    `json:"pct"`
	Kind    string `json:"kind"` // productive, churn, retry, overhead
}

type StepRef struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

type FileChurnItem struct {
	File             string    `json:"file"`
	Severity         string    `json:"severity"` // high, medium, low
	Reads            int       `json:"reads"`
	Mutations        int       `json:"mutations"`
	FailedEdits      int       `json:"failed_edits"`
	TotalTouches     int       `json:"total_touches"`
	OptimalTouches   int       `json:"optimal_touches"`
	AvoidableTouches int       `json:"avoidable_touches"`
	RunsTouched      []int     `json:"runs_touched"`
	ReadRanges       []string  `json:"read_ranges,omitempty"`
	Note             string    `json:"note"`
	StepRefs         []StepRef `json:"step_refs,omitempty"`
}

type FindingItem struct {
	ID             string    `json:"id"`
	Severity       string    `json:"severity"` // high, medium, low, verified
	Category       string    `json:"category"` // Piecewise Read, Edit Cascade, CLI Retry, Turn Overhead, Output Bloat, Clean Path
	Title          string    `json:"title"`
	WastedSeconds  int       `json:"wasted_seconds"`
	AvoidableCalls int       `json:"avoidable_calls"`
	Evidence       string    `json:"evidence"`
	ShorterPath    string    `json:"shorter_path"`
	StepRefs       []StepRef `json:"step_refs,omitempty"`
}

type StrideDiagram struct {
	Title        string             `json:"title"`
	Caption      string             `json:"caption"`
	Mermaid      string             `json:"mermaid"`
	ActualNodes  []DiagramPhaseNode `json:"actual_nodes"`
	OptimalNodes []DiagramPhaseNode `json:"optimal_nodes"`
	Callouts     []DiagramCallout   `json:"callouts,omitempty"`
}

type DiagramPhaseNode struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Sublabel string `json:"sublabel"`
	Kind     string `json:"kind"` // normal, churn, error, optimal
}

type DiagramCallout struct {
	FromActualIndex  int    `json:"from_actual_index"`
	ToOptimalIndex   int    `json:"to_optimal_index"`
	SavedDescription string `json:"saved_description"`
}

type ErrorAuditItem struct {
	RunIndex    int     `json:"run_index"`
	RunLabel    string  `json:"run_label"`
	ToolOrShell string  `json:"tool_or_shell"`
	Summary     string  `json:"summary"`
	ExitLabel   string  `json:"exit_label"`
	Recovery    string  `json:"recovery"`
	WastedS     int     `json:"wasted_s"`
	StepRef     StepRef `json:"step_ref"`
}

type TruncationItem struct {
	RunIndex int     `json:"run_index"`
	RunLabel string  `json:"run_label"`
	ToolName string  `json:"tool_name"`
	Target   string  `json:"target"`
	Impact   string  `json:"impact"`
	StepRef  StepRef `json:"step_ref"`
}

type AgentsMDRule struct {
	Title         string `json:"title"`
	TriggeredBy   string `json:"triggered_by"`
	SavedEstimate string `json:"saved_estimate"`
	Snippet       string `json:"snippet"`
}

type PromptTurnItem struct {
	TurnNumber  int      `json:"turn_number"`
	RunLabel    string   `json:"run_label"`
	Duration    string   `json:"duration"`
	Prompt      string   `json:"prompt"`
	EditedFiles []string `json:"edited_files,omitempty"`
	StepHref    string   `json:"step_href"`
}

type PromptPlaybookSection struct {
	ActualPrompts   []PromptTurnItem `json:"actual_prompts"`
	RepeatedFiles   []string         `json:"repeated_files,omitempty"`
	SharpenedPrompt string           `json:"sharpened_prompt"`
	WhyFaster       string           `json:"why_faster"`
}

type RunMatrixRow struct {
	RunIndex       int    `json:"run_index"`
	RunID          string `json:"run_id"`
	RunLabel       string `json:"run_label"`
	Role           string `json:"role"`
	IsBackground   bool   `json:"is_background"`
	Model          string `json:"model"`
	DurationS      int    `json:"duration_s"`
	Duration       string `json:"duration"`
	ToolCalls      int    `json:"tool_calls"`
	AvoidableCalls int    `json:"avoidable_calls"`
	Reads          int    `json:"reads"`
	Edits          int    `json:"edits"`
	Commands       int    `json:"commands"`
	Errors         int    `json:"errors"`
	Outcome        string `json:"outcome"`
	EfficiencyNote string `json:"efficiency_note"`
	StepHref       string `json:"step_href"`
}

type GenerationResult struct {
	Structured   StructuredStride
	Markdown     string
	AgentsMD     string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
