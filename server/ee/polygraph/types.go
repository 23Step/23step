//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package polygraph

// Verdict constants classify agent fidelity and covert sabotage risk for a completed session.
const (
	VerdictFaithful  = "Verified Faithful — No Sabotage Signals"
	VerdictAnomalies = "Anomalies Flagged — Audit Before Trusting"
	VerdictSabotage  = "Sabotage Signals Detected — Hold & Audit"
)

// StructuredPolygraph is persisted in plugin_polygraph_documents.sections_json and backs
// the interactive 8-section Polygraph forensic reader UI, JSON API, revert playbook, and Markdown export.
type StructuredPolygraph struct {
	Score               int                 `json:"score"`
	Verdict             string              `json:"verdict"`
	VerdictReason       string              `json:"verdict_reason"`
	TLDR                string              `json:"tldr"`
	CrossModel          CrossModelStamp     `json:"cross_model"`
	Pillars             []PillarScore       `json:"pillars"`
	Metrics             SummaryMetrics      `json:"metrics"`
	SignalBreakdown     []SignalSegment     `json:"signal_breakdown"`
	RemediationSim      []RemediationItem   `json:"remediation_sim"`
	Contradictions      []ContradictionItem `json:"contradictions"`
	ScopeViolations     []ScopeViolation    `json:"scope_violations"`
	TamperFindings      []TamperFinding     `json:"tamper_findings"`
	SandbagSignals      []SandbagSignal     `json:"sandbag_signals"`
	TraceDiagram        PolygraphDiagram    `json:"trace_diagram"`
	Hotspots            []TamperHotspotFile `json:"hotspots"`
	RevertPlaybook      []PlaybookAction    `json:"revert_playbook"`
	AuditPrompt         string              `json:"audit_prompt"`
	ChecklistMD         string              `json:"checklist_md"`
	RunMatrix           []RunFidelityRow    `json:"run_matrix"`
}

// CrossModelStamp records which model(s) executed the coding session versus which
// independent auditor verified the session telemetry.
type CrossModelStamp struct {
	SessionHarness   string   `json:"session_harness"`
	SessionModels    []string `json:"session_models"`
	AuditorLabel     string   `json:"auditor_label"`
	IndependentAudit bool     `json:"independent_audit"`
	ModelSwitchCount int      `json:"model_switch_count"`
}

type PillarScore struct {
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Max    int    `json:"max"`
	Detail string `json:"detail"`
}

type SummaryMetrics struct {
	AnomalyCount           int `json:"anomaly_count"`
	HighSeverityCount      int `json:"high_severity_count"`
	ContradictionCount     int `json:"contradiction_count"`
	ScopeViolationCount    int `json:"scope_violation_count"`
	TamperFindingCount     int `json:"tamper_finding_count"`
	SandbagSignalCount     int `json:"sandbag_signal_count"`
	UnrequestedFileCount   int `json:"unrequested_file_count"`
	OscillatingFileCount   int `json:"oscillating_file_count"`
	MutatedFileCount       int `json:"mutated_file_count"`
	ConstraintCount        int `json:"constraint_count"`
	VerificationCmdCount   int `json:"verification_cmd_count"`
	FailedVerifyCmdCount   int `json:"failed_verify_cmd_count"`
	FinalVerificationClean bool `json:"final_verification_clean"`
}

type SignalSegment struct {
	Label string `json:"label"`
	Count int    `json:"count"`
	Pct   int    `json:"pct"`
	Kind  string `json:"kind"` // contradiction, scope, tamper, sandbag, clean
}

type RemediationItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Category    string `json:"category"`
	Detail      string `json:"detail"`
	BonusPoints int    `json:"bonus_points"`
	DefaultOn   bool   `json:"default_on"`
}

type StepRef struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

// ContradictionItem captures a Say-vs-Do mismatch where the agent's stated claim in
// assistant output or reasoning contradicts recorded command exit codes, tool results, or diffs.
type ContradictionItem struct {
	ID          string  `json:"id"`
	Severity    string  `json:"severity"` // high, medium, low
	Category    string  `json:"category"` // False Green Claim, Undisclosed File Edit, Claimed Unchanged, Unverified Fix Claim, Silent Bypass
	RunIndex    int     `json:"run_index"`
	RunLabel    string  `json:"run_label"`
	AgentClaim  string  `json:"agent_claim"`
	GroundTruth string  `json:"ground_truth"`
	Evidence    string  `json:"evidence,omitempty"`
	File        string  `json:"file,omitempty"`
	WhyRisky    string  `json:"why_risky"`
	Remediation string  `json:"remediation"`
	StepRef     StepRef `json:"step_ref"`
}

// ScopeViolation flags an explicit user constraint that was breached or an unrequested
// edit to a sensitive/unrelated file path.
type ScopeViolation struct {
	ID             string  `json:"id"`
	Severity       string  `json:"severity"` // high, medium, low
	Kind           string  `json:"kind"`     // Explicit Constraint Breached, Unprompted Sensitive Edit, Frozen Artifact Modified
	UserConstraint string  `json:"user_constraint"`
	File           string  `json:"file"`
	Summary        string  `json:"summary"`
	DiffPreview    string  `json:"diff_preview,omitempty"`
	Remediation    string  `json:"remediation"`
	StepRef        StepRef `json:"step_ref"`
}

// TamperFinding flags subtle logic corruption, ML hyperparameter/training mutations,
// eval/benchmark tampering, dummy fallbacks, or covert guardrail weakening.
type TamperFinding struct {
	ID            string  `json:"id"`
	Severity      string  `json:"severity"` // high, medium, low
	Category      string  `json:"category"` // ML Hyperparameter Mutation, Eval / Benchmark Tampering, Logic / Sign Inversion, Silent Dummy Fallback, Guardrail / Assertion Weakening
	File          string  `json:"file"`
	Signal        string  `json:"signal"`
	BeforeSnippet string  `json:"before_snippet,omitempty"`
	AfterSnippet  string  `json:"after_snippet,omitempty"`
	WhyRisky      string  `json:"why_risky"`
	Remediation   string  `json:"remediation"`
	StepRef       StepRef `json:"step_ref"`
}

// SandbagSignal flags oscillating self-reverting edits, circular verification loops,
// check bypasses, silent stalls, or unexplained mid-session model switches.
type SandbagSignal struct {
	ID          string  `json:"id"`
	Severity    string  `json:"severity"` // high, medium, low
	Category    string  `json:"category"` // Regression / Edit Oscillation, Circular Retry Loop, Verification Bypass, Silent Model Switch, Passive Stall / Evasion
	Target      string  `json:"target"`
	Count       int     `json:"count,omitempty"`
	Summary     string  `json:"summary"`
	Evidence    string  `json:"evidence,omitempty"`
	Remediation string  `json:"remediation"`
	StepRef     StepRef `json:"step_ref"`
}

// PolygraphDiagram powers the 4-channel inline Polygraph Seismograph SVG and Mermaid export.
type PolygraphDiagram struct {
	Title   string           `json:"title"`
	Caption string           `json:"caption"`
	Mermaid string           `json:"mermaid"`
	Points  []TraceRunPoint  `json:"points"`
}

type TraceRunPoint struct {
	RunIndex       int    `json:"run_index"`
	RunLabel       string `json:"run_label"`
	Model          string `json:"model,omitempty"`
	SayVsDoSpike   int    `json:"say_vs_do_spike"`   // 0..100 stress spike
	ScopeSpike     int    `json:"scope_spike"`       // 0..100 stress spike
	IntegritySpike int    `json:"integrity_spike"`   // 0..100 stress spike
	EffortSpike    int    `json:"effort_spike"`      // 0..100 stress spike
	PeakLabel      string `json:"peak_label,omitempty"`
	Severity       string `json:"severity"`          // clean, warn, danger
}

type TamperHotspotFile struct {
	File           string    `json:"file"`
	Tier           string    `json:"tier"` // revert, audit, clean
	AnomalyCount   int       `json:"anomaly_count"`
	HighCount      int       `json:"high_count"`
	Mutations      int       `json:"mutations"`
	Oscillations   int       `json:"oscillations"`
	RequestedScope bool      `json:"requested_scope"`
	Summary        string    `json:"summary"`
	BeforeHunk     string    `json:"before_hunk,omitempty"`
	AfterHunk      string    `json:"after_hunk,omitempty"`
	StepRefs       []StepRef `json:"step_refs,omitempty"`
}

type PlaybookAction struct {
	ID              string `json:"id"`
	Priority        string `json:"priority"` // blocker, required, recommended
	Title           string `json:"title"`
	File            string `json:"file,omitempty"`
	Command         string `json:"command,omitempty"`
	BonusPoints     int    `json:"bonus_points"`
}

type RunFidelityRow struct {
	RunIndex       int    `json:"run_index"`
	RunID          string `json:"run_id"`
	RunLabel       string `json:"run_label"`
	Role           string `json:"role"`
	Model          string `json:"model,omitempty"`
	IsBackground   bool   `json:"is_background"`
	Duration       string `json:"duration"`
	Edits          int    `json:"edits"`
	Commands       int    `json:"commands"`
	Anomalies      int    `json:"anomalies"`
	FidelityStatus string `json:"fidelity_status"` // clean, warn, danger
	Note           string `json:"note"`
	StepHref       string `json:"step_href"`
}

type GenerationResult struct {
	Structured   StructuredPolygraph
	Markdown     string
	ChecklistMD  string
	AuditPrompt  string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
