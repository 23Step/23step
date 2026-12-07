//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package skilled

const (
	PluginSkilled = "skilled"

	MaxSourceSessions = 8

	VerdictReadyToInstall = "Ready to Install"
	VerdictRepoScoped     = "Repo-Scoped Skill"
	VerdictNeedsReview    = "Review Inputs"

	ScopeRepository = "repository"
	ScopeGlobal     = "global"
)

// SkillParameter describes an input placeholder or prerequisite parameterized out of session specifics.
type SkillParameter struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Example     string `json:"example,omitempty"`
	Required    bool   `json:"required"`
}

// SkillStep represents one imperative golden-path step in the distilled reusable skill.
type SkillStep struct {
	StepNumber     int      `json:"step_number"`
	Title          string   `json:"title"`
	Instruction    string   `json:"instruction"`
	Command        string   `json:"command,omitempty"`
	Files          []string `json:"files,omitempty"`
	ExpectedResult string   `json:"expected_result,omitempty"`
	SourceSession  string   `json:"source_session,omitempty"`
}

// SkillGuardrail captures a rule distilled from user corrections, preferences, or architectural constraints.
type SkillGuardrail struct {
	Title     string `json:"title"`
	Rule      string `json:"rule"`
	Rationale string `json:"rationale,omitempty"`
	Severity  string `json:"severity,omitempty"` // critical, high, medium
	Origin    string `json:"origin,omitempty"`   // user_correction, convention, safety
}

// SkillTroubleshoot captures a real failure encountered during the session(s) and its verified fix.
type SkillTroubleshoot struct {
	Symptom    string `json:"symptom"`
	Cause      string `json:"cause"`
	Resolution string `json:"resolution"`
	Command    string `json:"command,omitempty"`
}

// SkillVerification records a concrete verification command or acceptance check.
type SkillVerification struct {
	Check    string `json:"check"`
	Command  string `json:"command,omitempty"`
	Expected string `json:"expected,omitempty"`
	Verified bool   `json:"verified"`
}

// SkillSourceSession summarizes one 23step session that contributed to the distilled skill.
type SkillSourceSession struct {
	SessionID   string `json:"session_id"`
	Title       string `json:"title"`
	GitRepo     string `json:"git_repo,omitempty"`
	GitBranch   string `json:"git_branch,omitempty"`
	Harness     string `json:"harness,omitempty"`
	Model       string `json:"model,omitempty"`
	RunCount    int    `json:"run_count"`
	StepCount   int    `json:"step_count"`
	SessionHref string `json:"session_href,omitempty"`
}

// SkillHygieneCheck validates a quality or security invariant of the generated SKILL.md.
type SkillHygieneCheck struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Status string `json:"status"` // pass, warn
	Detail string `json:"detail"`
}

// SkillKPI summarizes one top-level metric card in the Skilled reader.
type SkillKPI struct {
	Label    string `json:"label"`
	Badge    string `json:"badge"`
	Headline string `json:"headline"`
	Detail   string `json:"detail"`
	Severity string `json:"severity"` // verified, low, medium
	JumpSec  string `json:"jump_sec"`
}

// HarnessInstallGuide provides exact project/global paths, terminal install commands,
// and invocation instructions for installing a SKILL.md into one coding-agent harness.
type HarnessInstallGuide struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ShortLabel     string `json:"short_label"`
	Badge          string `json:"badge,omitempty"`
	Detected       bool   `json:"detected,omitempty"`
	ProjectPath    string `json:"project_path"`
	GlobalPath     string `json:"global_path"`
	ProjectCommand string `json:"project_command"`
	GlobalCommand  string `json:"global_command"`
	CurlProjectCmd string `json:"curl_project_cmd,omitempty"`
	CurlGlobalCmd  string `json:"curl_global_cmd,omitempty"`
	InvokeHint     string `json:"invoke_hint"`
	Notes          string `json:"notes,omitempty"`
}

// StructuredSkill is the full structured payload persisted in plugin_skilled_documents.sections_json.
type StructuredSkill struct {
	SkillName        string               `json:"skill_name"`
	Title            string               `json:"title"`
	Description      string               `json:"description"`
	Summary          string               `json:"summary"`
	RecommendedScope string               `json:"recommended_scope"` // repository or global
	ScopeReason      string               `json:"scope_reason"`
	CustomFocus      string               `json:"custom_focus,omitempty"`
	QualityScore     int                  `json:"quality_score"`
	Verdict          string               `json:"verdict"`
	VerdictReason    string               `json:"verdict_reason"`
	WhenToUse        []string             `json:"when_to_use"`
	TriggerPhrases   []string             `json:"trigger_phrases"`
	Parameters       []SkillParameter     `json:"parameters"`
	Steps            []SkillStep          `json:"steps"`
	Guardrails       []SkillGuardrail     `json:"guardrails"`
	Troubleshooting  []SkillTroubleshoot  `json:"troubleshooting"`
	Verification     []SkillVerification  `json:"verification"`
	HygieneChecks    []SkillHygieneCheck  `json:"hygiene_checks"`
	SourceSessions   []SkillSourceSession `json:"source_sessions"`
	KPIs             []SkillKPI           `json:"kpis"`
	LineCount        int                  `json:"line_count"`
	DetectedHarness  string               `json:"detected_harness,omitempty"`
}

// GenerateOptions passes optional caller-specified distillation guidance into Generator.Generate.
type GenerateOptions struct {
	CustomFocus   string
	AnalysisDepth string
}

// GenerationResult packages the StructuredSkill together with the standalone SKILL.md Markdown.
type GenerationResult struct {
	Structured   StructuredSkill
	Markdown     string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
