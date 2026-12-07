package lastlook

import "encoding/json"

// Verdict values for reviewer-grade LastLook documents.
const (
	VerdictSafeToMerge       = "Safe to merge"
	VerdictReviewCarefully   = "Review carefully"
	VerdictNeedsVerification = "Needs verification"
	VerdictBlocked           = "Blocked / failed"
)

// Diff triage tiers helping human reviewers prioritize files in seconds.
const (
	TierMustRead        = "must_read"
	TierSkim            = "skim"
	TierSkipBoilerplate = "skip_boilerplate"
)

// StructuredLastLook is the schema produced by Vertex AI Gemini (and persisted in
// plugin_lastlook_documents.sections_json) for the sharpened 9-section LastLook brief.
type StructuredLastLook struct {
	Score           int               `json:"score"`
	Verdict         string            `json:"verdict"`
	VerdictReason   string            `json:"verdict_reason"`
	DiffTriage      []DiffTriageItem  `json:"diff_triage"`
	TLDR            string            `json:"tldr"`
	WhatLastLookCaught []FindingItem     `json:"what_lastlook_caught"`
	WhatsTheLastLook   []FindingItem     `json:"whats_the_lastlook,omitempty"`
	VisualProof     []VisualProofItem `json:"visual_proof"`
	Diagram         DiagramSection    `json:"diagram"`
	CodeChanges     []CodeChangeItem  `json:"code_changes"`
	Walkthrough     []WalkthroughStep `json:"walkthrough"`
	Background      string            `json:"background"`
	Decisions       []DecisionItem    `json:"decisions"`
	DataTable       []RunMatrixRow    `json:"data_table"`
	Appendix        AppendixSection   `json:"appendix"`
}

// UnmarshalJSON decodes canonical LastLook JSON and transparently reads legacy
// pre-rename "what_catch_caught" / "whats_the_catch" keys from older DB rows.
func (s *StructuredLastLook) UnmarshalJSON(data []byte) error {
	type alias StructuredLastLook
	var aux struct {
		alias
		LegacyCaught []FindingItem `json:"what_catch_caught"`
		LegacyWhats  []FindingItem `json:"whats_the_catch"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*s = StructuredLastLook(aux.alias)
	if len(s.WhatLastLookCaught) == 0 {
		if len(aux.LegacyCaught) > 0 {
			s.WhatLastLookCaught = aux.LegacyCaught
		} else if len(aux.LegacyWhats) > 0 {
			s.WhatLastLookCaught = aux.LegacyWhats
		}
	}
	return nil
}

type DiffTriageItem struct {
	Tier         string `json:"tier"`
	File         string `json:"file"`
	Action       string `json:"action"`
	Summary      string `json:"summary"`
	Rationale    string `json:"rationale"`
	LinesAdded   int    `json:"lines_added"`
	LinesRemoved int    `json:"lines_removed"`
}

type FindingItem struct {
	Severity string `json:"severity"` // high, medium, low, verified
	Category string `json:"category"` // Unverified Surface, Test Integrity, Command Audit, Mid-Session Regression, Verification
	Title    string `json:"title"`
	Evidence string `json:"evidence"`
	StepRef  string `json:"step_ref,omitempty"`
}

type VisualProofItem struct {
	RunID       string `json:"run_id"`
	Seq         int    `json:"seq"`
	ThumbPath   string `json:"thumb_path"`
	FullPath    string `json:"full_path"`
	Label       string `json:"label"`
	Observation string `json:"observation"`
}

// DiagramSection backs Section "5. Diagram" (explicitly titled Diagram).
type DiagramSection struct {
	Title   string        `json:"title"`
	Caption string        `json:"caption"`
	Mermaid string        `json:"mermaid"`
	Nodes   []DiagramNode `json:"nodes"`
	Edges   []DiagramEdge `json:"edges"`
}

type DiagramNode struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Sublabel string `json:"sublabel,omitempty"`
	Kind     string `json:"kind,omitempty"` // actor, changed, verified, warning, service
}

type DiagramEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

type CodeChangeItem struct {
	File     string `json:"file"`
	Action   string `json:"action"` // added, modified, deleted
	Tier     string `json:"tier"`   // must_read, skim, skip_boilerplate
	Summary  string `json:"summary"`
	DiffHunk string `json:"diff_hunk"`
	RunID    string `json:"run_id,omitempty"`
	StepHref string `json:"step_href,omitempty"`
	ToolName string `json:"tool_name,omitempty"`
}

type WalkthroughStep struct {
	Phase   string `json:"phase"`
	Summary string `json:"summary"`
	Outcome string `json:"outcome"`
	StepRef string `json:"step_ref,omitempty"`
}

type DecisionItem struct {
	Decision              string `json:"decision"`
	AlternativeConsidered string `json:"alternative_considered"`
	WhyChosen             string `json:"why_chosen"`
	Evidence              string `json:"evidence,omitempty"`
}

type RunMatrixRow struct {
	RunID       string `json:"run_id"`
	RunLabel    string `json:"run_label"`
	Role        string `json:"role"`
	Model       string `json:"model"`
	Duration    string `json:"duration"`
	Tokens      string `json:"tokens"`
	Commands    int    `json:"commands"`
	TestsStatus string `json:"tests_status"`
	Outcome     string `json:"outcome"`
	StepHref    string `json:"step_href"`
}

type AppendixSection struct {
	Prompts      []string       `json:"prompts"`
	KeyCommands  []string       `json:"key_commands"`
	SessionStats []AppendixStat `json:"session_stats"`
	StepLinks    []AppendixLink `json:"step_links"`
}

type AppendixStat struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type AppendixLink struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

type GenerationResult struct {
	Structured   StructuredLastLook
	Markdown     string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
