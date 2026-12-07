//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package shiplog

import (
	"github.com/23Step/23step/server/ee/auditplugins"
)

const (
	PluginID = "shiplog"

	ChangeKindFeature     = "feature"
	ChangeKindImprovement = "improvement"
	ChangeKindFix         = "fix"
	ChangeKindBreaking    = "breaking"
	ChangeKindOps         = "ops"
)

// StructuredShipLog is persisted in plugin_shiplog_documents.sections_json and backs
// the interactive multi-audience ShipLog reader, cleaned visual launch highlights, and
// multi-session release window rollups.
type StructuredShipLog struct {
	ReleaseHeadline    string                `json:"release_headline"`
	VersionTag         string                `json:"version_tag,omitempty"`
	ChangeKind         string                `json:"change_kind"`
	ChangeBadge        string                `json:"change_badge"`
	ShippedViaPushOrPR bool                  `json:"shipped_via_push_or_pr"`
	ShippedBadge       string                `json:"shipped_badge"`
	RepoKey            string                `json:"repo_key"`
	GitRepo            string                `json:"git_repo,omitempty"`
	GitBranch          string                `json:"git_branch,omitempty"`
	Summary            string                `json:"summary"`
	Customer           CustomerChangelog     `json:"customer"`
	Enablement         EnablementPlaybook    `json:"enablement"`
	Engineering        TechnicalUpgradeNotes `json:"engineering"`
	VisualHighlights   []VisualLaunchItem    `json:"visual_highlights,omitempty"`
	Diagram            LaunchDiagram         `json:"diagram"`
}

// CustomerChangelog holds jargon-free, external-ready product changelog copy.
type CustomerChangelog struct {
	Headline        string              `json:"headline"`
	ValueSummary    string              `json:"value_summary"`
	WhatsNew        []CustomerHighlight `json:"whats_new"`
	BeforeState     string              `json:"before_state,omitempty"`
	AfterState      string              `json:"after_state,omitempty"`
	AudienceCallout string              `json:"audience_callout,omitempty"`
}

type CustomerHighlight struct {
	Badge  string `json:"badge"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

// EnablementPlaybook holds sales, customer-success, and support enablement guidance + demo talk tracks.
type EnablementPlaybook struct {
	TargetPersona  string                `json:"target_persona"`
	ValuePitch     string                `json:"value_pitch"`
	WhoItHelps     []string              `json:"who_it_helps"`
	DemoSteps      []DemoWalkthroughStep `json:"demo_steps"`
	SupportFAQs    []SupportFAQItem      `json:"support_faqs"`
	SupportWatch   []string              `json:"support_watch,omitempty"`
}

type DemoWalkthroughStep struct {
	StepNumber int    `json:"step_number"`
	Action     string `json:"action"`
	Surface    string `json:"surface,omitempty"`
	TalkTrack  string `json:"talk_track"`
	Outcome    string `json:"outcome"`
}

type SupportFAQItem struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// TechnicalUpgradeNotes holds engineering release notes, breaking-change checks, migrations, and config updates.
type TechnicalUpgradeNotes struct {
	BreakingStatus    string               `json:"breaking_status"`
	BreakingChanges   []string             `json:"breaking_changes,omitempty"`
	Migrations        []string             `json:"migrations,omitempty"`
	ConfigAndFlags    []ConfigChangeItem   `json:"config_and_flags,omitempty"`
	ContractChanges   []ContractChangeItem `json:"contract_changes,omitempty"`
	VerificationSuite []string             `json:"verification_suite,omitempty"`
	RolloutChecklist  []string             `json:"rollout_checklist"`
	ComponentTouches  []ComponentTouchItem `json:"component_touches,omitempty"`
}

type ConfigChangeItem struct {
	Kind    string `json:"kind"` // "Env Var", "CLI Flag", "Config"
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

type ContractChangeItem struct {
	Kind    string `json:"kind"` // "HTTP Route", "DB Schema", "RPC / Contract"
	Target  string `json:"target"`
	Summary string `json:"summary"`
}

type ComponentTouchItem struct {
	Area       string `json:"area"`
	File       string `json:"file"`
	ChangeType string `json:"change_type"`
	Summary    string `json:"summary"`
}

// VisualLaunchItem represents one cleaned, share-safe UI launch highlight card.
type VisualLaunchItem struct {
	RunID         string                       `json:"run_id"`
	BranchID      string                       `json:"branch_id,omitempty"`
	Seq           int                          `json:"seq"`
	Label         string                       `json:"label"`
	CleanCaption  string                       `json:"clean_caption"`
	Callout       string                       `json:"callout,omitempty"`
	SurfaceRoute  string                       `json:"surface_route,omitempty"`
	ThumbPath     string                       `json:"thumb_path"`
	FullPath      string                       `json:"full_path"`
	RedactedThumb string                       `json:"redacted_thumb,omitempty"`
	RedactedFull  string                       `json:"redacted_full,omitempty"`
	CleanStatus   string                       `json:"clean_status"`
	PIIBoxes      []auditplugins.NormalizedBox `json:"pii_boxes,omitempty"`
}

type LaunchDiagram struct {
	Title   string        `json:"title"`
	Caption string        `json:"caption"`
	Mermaid string        `json:"mermaid,omitempty"`
	Nodes   []DiagramNode `json:"nodes"`
	Edges   []DiagramEdge `json:"edges"`
}

type DiagramNode struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // "source", "surface", "audience", "contract"
	Label    string `json:"label"`
	Sublabel string `json:"sublabel,omitempty"`
	Status   string `json:"status,omitempty"`
}

type DiagramEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Warn bool   `json:"warn,omitempty"`
}

// GenerateResult returns the full multi-audience ShipLog synthesis output for one session.
type GenerateResult struct {
	Structured          StructuredShipLog
	CustomerMarkdown    string
	EnablementMarkdown  string
	EngineeringMarkdown string
	Markdown            string
	VertexModel         string
	InputTokens         int64
	OutputTokens        int64
}
