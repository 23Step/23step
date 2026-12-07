//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package testforge

// Verdict constants classify overall session test-suite readiness and regression coverage.
const (
	VerdictReadyToCommit       = "Ready to Commit"
	VerdictNeedsEdgeAssertions = "Needs Edge Assertions"
	VerdictManualGapsRemain    = "Manual Gaps Remain"
)

// StructuredTestForge is persisted in plugin_testforge_documents.sections_json and backs
// the interactive 8-section TestForge reader UI, Playwright/Cypress switcher, JSON export, and Markdown export.
type StructuredTestForge struct {
	Score                int                       `json:"score"`
	Verdict              string                    `json:"verdict"`
	VerdictReason        string                    `json:"verdict_reason"`
	TLDR                 string                    `json:"tldr"`
	PrimaryStack         string                    `json:"primary_stack"`
	UnitLanguage         string                    `json:"unit_language"`
	UnitRunnerCmd        string                    `json:"unit_runner_cmd"`
	PlaywrightFilePath   string                    `json:"playwright_file_path"`
	PlaywrightRunnerCmd  string                    `json:"playwright_runner_cmd"`
	PlaywrightSpec       string                    `json:"playwright_spec"`
	CypressFilePath      string                    `json:"cypress_file_path"`
	CypressRunnerCmd     string                    `json:"cypress_runner_cmd"`
	CypressSpec          string                    `json:"cypress_spec"`
	CombinedUnitFilePath string                    `json:"combined_unit_file_path"`
	CombinedUnitCode     string                    `json:"combined_unit_code"`
	Pillars              []PillarScore             `json:"pillars"`
	Metrics              SuiteMetrics              `json:"metrics"`
	Simulator            []SimulatorLayer          `json:"simulator"`
	E2ESpecs             []E2ESpecCase             `json:"e2e_specs"`
	UnitTests            []UnitTestCase            `json:"unit_tests"`
	Regressions          []FailureRegressionItem   `json:"regressions"`
	VisualFlows          []VisualFlowItem          `json:"visual_flows"`
	Diagram              TestForgeDiagram          `json:"diagram"`
	VerificationAudit    []VerificationCommandItem `json:"verification_audit"`
	FileCoverage         []FileCoverageRow         `json:"file_coverage"`
	RunMatrix            []RunCoverageRow          `json:"run_matrix"`
}

type StepRef struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

type PillarScore struct {
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Max    int    `json:"max"`
	Detail string `json:"detail"`
}

type SuiteMetrics struct {
	E2ESpecCount           int `json:"e2e_spec_count"`
	UnitTestCount          int `json:"unit_test_count"`
	RegressionCaseCount    int `json:"regression_case_count"`
	TotalAssertions        int `json:"total_assertions"`
	RecordedURLCount       int `json:"recorded_url_count"`
	MutatedFileCount       int `json:"mutated_file_count"`
	MidSessionFailureCount int `json:"mid_session_failure_count"`
	ManualCheckCount       int `json:"manual_check_count"`
	AutomatedRunnerRuns    int `json:"automated_runner_runs"`
	PassingRunnerRuns      int `json:"passing_runner_runs"`
}

type SimulatorLayer struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	Detail          string `json:"detail"`
	AssertionsAdded int    `json:"assertions_added"`
	FilesCovered    int    `json:"files_covered"`
	BonusPoints     int    `json:"bonus_points"`
	DefaultOn       bool   `json:"default_on"`
}

type E2ESpecCase struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	FlowSummary    string   `json:"flow_summary"`
	TargetURL      string   `json:"target_url"`
	Assertions     []string `json:"assertions"`
	PlaywrightCode string   `json:"playwright_code"`
	CypressCode    string   `json:"cypress_code"`
	GroundedIn     string   `json:"grounded_in"`
	StepRef        StepRef  `json:"step_ref"`
}

type UnitTestCase struct {
	ID              string  `json:"id"`
	Category        string  `json:"category"` // regression, unit, boundary
	Title           string  `json:"title"`
	TargetTestFile  string  `json:"target_test_file"`
	SourceFile      string  `json:"source_file"`
	Language        string  `json:"language"`
	RunnerCommand   string  `json:"runner_command"`
	EdgeCaseCovered string  `json:"edge_case_covered"`
	Code            string  `json:"code"`
	StepRef         StepRef `json:"step_ref"`
}

type FailureRegressionItem struct {
	ID                 string  `json:"id"`
	Severity           string  `json:"severity"` // high, medium, verified
	RunLabel           string  `json:"run_label"`
	CommandOrTool      string  `json:"command_or_tool"`
	ExitLabel          string  `json:"exit_label"`
	FailureDetail      string  `json:"failure_detail"`
	ResolutionSummary  string  `json:"resolution_summary"`
	GeneratedTestID    string  `json:"generated_test_id"`
	GeneratedTestTitle string  `json:"generated_test_title"`
	StepRef            StepRef `json:"step_ref"`
}

type VisualFlowItem struct {
	RunID            string  `json:"run_id"`
	Seq              int     `json:"seq"`
	Label            string  `json:"label"`
	URL              string  `json:"url,omitempty"`
	WindowTitle      string  `json:"window_title,omitempty"`
	Observation      string  `json:"observation"`
	DerivedAssertion string  `json:"derived_assertion"`
	ThumbPath        string  `json:"thumb_path"`
	FullPath         string  `json:"full_path"`
	StepRef          StepRef `json:"step_ref"`
}

type TestForgeDiagram struct {
	Title       string        `json:"title"`
	Caption     string        `json:"caption"`
	Mermaid     string        `json:"mermaid"`
	SignalNodes []DiagramNode `json:"signal_nodes"`
	SuiteNodes  []DiagramNode `json:"suite_nodes"`
}

type DiagramNode struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Sublabel string `json:"sublabel"`
	Kind     string `json:"kind"` // browser, diff, failure, cli, playwright, cypress, unit
}

type VerificationCommandItem struct {
	RunLabel      string  `json:"run_label"`
	Command       string  `json:"command"`
	Kind          string  `json:"kind"` // Automated Suite, Manual Probe, Build Check
	ExitLabel     string  `json:"exit_label"`
	Passed        bool    `json:"passed"`
	DurationLabel string  `json:"duration_label"`
	CodifiedAs    string  `json:"codified_as"`
	StepRef       StepRef `json:"step_ref"`
}

type FileCoverageRow struct {
	File                string  `json:"file"`
	Language            string  `json:"language"`
	Mutations           int     `json:"mutations"`
	ExistingTestTouched bool    `json:"existing_test_touched"`
	GeneratedTestFile   string  `json:"generated_test_file"`
	GeneratedCases      int     `json:"generated_cases"`
	CoverageTier        string  `json:"coverage_tier"` // covered, needs_edge, test_file
	Summary             string  `json:"summary"`
	StepRef             StepRef `json:"step_ref"`
}

type RunCoverageRow struct {
	RunIndex     int    `json:"run_index"`
	RunID        string `json:"run_id"`
	RunLabel     string `json:"run_label"`
	Role         string `json:"role"`
	IsBackground bool   `json:"is_background"`
	Model        string `json:"model"`
	Duration     string `json:"duration"`
	Edits        int    `json:"edits"`
	Commands     int    `json:"commands"`
	Failures     int    `json:"failures"`
	URLsVisited  int    `json:"urls_visited"`
	TestsNote    string `json:"tests_note"`
	StepHref     string `json:"step_href"`
}

type GenerationResult struct {
	Structured     StructuredTestForge
	PlaywrightSpec string
	CypressSpec    string
	UnitTestCode   string
	Markdown       string
	VertexModel    string
	InputTokens    int64
	OutputTokens   int64
}
