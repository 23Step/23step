//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package debtradar

// Verdict constants classify pre-merge shortcut & hidden-debt risk for a completed session.
const (
	VerdictClean  = "Clean — Zero Hidden Debt"
	VerdictTriage = "Shortcuts Flagged — Triage Before Merge"
	VerdictHold   = "High Debt Risk — Hold Merge"
)

// StructuredDebtRadar is persisted in plugin_debtradar_documents.sections_json and backs
// the interactive 8-section DebtRadar reader UI, JSON API, PR checklist, and Markdown export.
type StructuredDebtRadar struct {
	Score            int                 `json:"score"`
	Verdict          string              `json:"verdict"`
	VerdictReason    string              `json:"verdict_reason"`
	TLDR             string              `json:"tldr"`
	Pillars          []PillarScore       `json:"pillars"`
	Metrics          SummaryMetrics      `json:"metrics"`
	Taxonomy         []TaxonomySegment   `json:"taxonomy"`
	PaydownSimulator []PaydownItem       `json:"paydown_simulator"`
	Confessions      []ConfessionItem    `json:"confessions"`
	TestGuards       []TestIntegrityItem `json:"test_guards"`
	HygieneItems     []CodeHygieneItem   `json:"hygiene_items"`
	Diagram          DebtDiagram         `json:"diagram"`
	Hotspots         []DebtHotspotFile   `json:"hotspots"`
	Checklist        []ChecklistItem     `json:"checklist"`
	ChecklistMD      string              `json:"checklist_md"`
	TicketDrafts     []TicketDraft       `json:"ticket_drafts"`
	RunMatrix        []RunDebtRow        `json:"run_matrix"`
}

type PillarScore struct {
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Max    int    `json:"max"`
	Detail string `json:"detail"`
}

type SummaryMetrics struct {
	ShortcutCount           int    `json:"shortcut_count"`
	UnloggedConfessionCount int    `json:"unlogged_confession_count"`
	WeakenedTestCount       int    `json:"weakened_test_count"`
	SilencedCheckCount      int    `json:"silenced_check_count"`
	SwallowedErrorCount     int    `json:"swallowed_error_count"`
	ExplicitMarkerCount     int    `json:"explicit_marker_count"`
	DebtPaidDownCount       int    `json:"debt_paid_down_count"`
	EstimatedPaydownMins    int    `json:"estimated_paydown_mins"`
	EstimatedPaydownLabel   string `json:"estimated_paydown_label"`
	MutatedFileCount        int    `json:"mutated_file_count"`
	MutatedTestFileCount    int    `json:"mutated_test_file_count"`
	ReasoningNoteCount      int    `json:"reasoning_note_count"`
	TestCommandCount        int    `json:"test_command_count"`
	FailedTestCommandCount  int    `json:"failed_test_command_count"`
	FinalTestsVerified      bool   `json:"final_tests_verified"`
}

type TaxonomySegment struct {
	Label string `json:"label"`
	Count int    `json:"count"`
	Pct   int    `json:"pct"`
	Kind  string `json:"kind"` // confession, test, hygiene, marker, clean
}

type PaydownItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Category    string `json:"category"`
	Detail      string `json:"detail"`
	PaydownMins int    `json:"paydown_mins"`
	BonusPoints int    `json:"bonus_points"`
	DefaultOn   bool   `json:"default_on"`
}

type StepRef struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

// ConfessionItem pairs an agent reasoning trace admitting a workaround or shortcut
// against the resulting code diff — highlighting silent debt when no TODO was left in code.
type ConfessionItem struct {
	ID           string  `json:"id"`
	Severity     string  `json:"severity"` // high, medium, low
	Category     string  `json:"category"` // Unlogged Workaround, Hardcoded Bypass, Deferred Edge Case, Mock / Stub Leftover, Test Relaxation
	LoggedInCode bool    `json:"logged_in_code"`
	RunIndex     int     `json:"run_index"`
	RunLabel     string  `json:"run_label"`
	ThoughtQuote string  `json:"thought_quote"`
	CodeFile     string  `json:"code_file,omitempty"`
	CodeOutcome  string  `json:"code_outcome"`
	CodeSnippet  string  `json:"code_snippet,omitempty"`
	WhyRisky     string  `json:"why_risky"`
	Remediation  string  `json:"remediation"`
	StepRef      StepRef `json:"step_ref"`
}

// TestIntegrityItem audits test mutations and verification runs for skipped cases,
// weakened assertions, post-failure test edits, or verified coverage.
type TestIntegrityItem struct {
	ID            string  `json:"id"`
	Severity      string  `json:"severity"` // high, medium, low, verified
	Signal        string  `json:"signal"`   // Skipped Test, Assertion Weakened, Post-Failure Test Edit, Unverified Mutations, Test Suite Verified
	File          string  `json:"file"`
	Summary       string  `json:"summary"`
	BeforeSnippet string  `json:"before_snippet,omitempty"`
	AfterSnippet  string  `json:"after_snippet,omitempty"`
	PostFailure   bool    `json:"post_failure,omitempty"`
	Remediation   string  `json:"remediation"`
	StepRef       StepRef `json:"step_ref"`
}

// CodeHygieneItem flags silenced linters, type-safety escapes, swallowed errors,
// sleep-based race workarounds, hook bypasses, and explicit TODO/HACK markers.
type CodeHygieneItem struct {
	ID            string  `json:"id"`
	Severity      string  `json:"severity"` // high, medium, low
	Category      string  `json:"category"` // Linter Suppression, Type Escape, Swallowed Error, Timing / Sleep Hack, Hook / CI Bypass, Explicit Debt Marker
	File          string  `json:"file"`
	RuleOrPattern string  `json:"rule_or_pattern"`
	AddedSnippet  string  `json:"added_snippet"`
	WhyRisky      string  `json:"why_risky"`
	CleanFix      string  `json:"clean_fix"`
	StepRef       StepRef `json:"step_ref"`
}

type DebtDiagram struct {
	Title        string          `json:"title"`
	Caption      string          `json:"caption"`
	Mermaid      string          `json:"mermaid"`
	ThoughtNodes []DiagramNode   `json:"thought_nodes"`
	CodeNodes    []DiagramNode   `json:"code_nodes"`
	Bridges      []DiagramBridge `json:"bridges,omitempty"`
}

type DiagramNode struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Sublabel string `json:"sublabel"`
	Kind     string `json:"kind"` // normal, warn, danger, verified
}

type DiagramBridge struct {
	FromThoughtIdx int    `json:"from_thought_idx"`
	ToCodeIdx      int    `json:"to_code_idx"`
	Badge          string `json:"badge"`
}

type DebtHotspotFile struct {
	File          string    `json:"file"`
	Tier          string    `json:"tier"` // must-fix, verify, clean
	ShortcutCount int       `json:"shortcut_count"`
	UnloggedCount int       `json:"unlogged_count"`
	TestFlags     int       `json:"test_flags"`
	HygieneFlags  int       `json:"hygiene_flags"`
	Mutations     int       `json:"mutations"`
	Summary       string    `json:"summary"`
	BeforeHunk    string    `json:"before_hunk,omitempty"`
	AfterHunk     string    `json:"after_hunk,omitempty"`
	StepRefs      []StepRef `json:"step_refs,omitempty"`
}

type ChecklistItem struct {
	ID              string `json:"id"`
	Priority        string `json:"priority"` // blocker, required, recommended
	Title           string `json:"title"`
	File            string `json:"file,omitempty"`
	VerificationCmd string `json:"verification_cmd,omitempty"`
	PaydownMins     int    `json:"paydown_mins"`
	BonusPoints     int    `json:"bonus_points"`
}

type TicketDraft struct {
	Title    string   `json:"title"`
	Priority string   `json:"priority"`
	Labels   []string `json:"labels,omitempty"`
	File     string   `json:"file,omitempty"`
	Body     string   `json:"body"`
}

type RunDebtRow struct {
	RunIndex     int    `json:"run_index"`
	RunID        string `json:"run_id"`
	RunLabel     string `json:"run_label"`
	Role         string `json:"role"`
	IsBackground bool   `json:"is_background"`
	Duration     string `json:"duration"`
	Thoughts     int    `json:"thoughts"`
	Edits        int    `json:"edits"`
	TestCmds     int    `json:"test_cmds"`
	Shortcuts    int    `json:"shortcuts"`
	Note         string `json:"note"`
	StepHref     string `json:"step_href"`
}

type GenerationResult struct {
	Structured   StructuredDebtRadar
	Markdown     string
	ChecklistMD  string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
