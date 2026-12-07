//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package lore

import "github.com/23Step/23step/server/internal/lastlook"

// StructuredLoreSync is the schema produced by AI synthesis (and stored in
// plugin_lore_syncs.sync_json) representing feature documentation, fixes,
// design diagrams, engineering decisions, onboarding context, and open gaps
// so the next developer or agent can immediately continue work.
type StructuredLoreSync struct {
	RepoKey     string                  `json:"repo_key"`
	Summary     string                  `json:"summary"`
	Pages       []LorePageDraft         `json:"pages"`
	Diagram     lastlook.DiagramSection    `json:"diagram,omitempty"`
	VisualProof []lastlook.VisualProofItem `json:"visual_proof,omitempty"`
	Evidence    []LoreEvidenceItem      `json:"evidence,omitempty"`
	Runs        []LoreRunSummary        `json:"runs,omitempty"`
}

// LoreRunSummary records minimal provenance metadata for the source session.
type LoreRunSummary struct {
	RunIndex int    `json:"run_index"`
	RunID    string `json:"run_id"`
	Title    string `json:"title"`
	Prompt   string `json:"prompt"`
	Duration string `json:"duration"`
	Steps    int    `json:"steps"`
	Frames   int    `json:"frames"`
	Outcome  string `json:"outcome"`
	StepHref string `json:"step_href"`
}

// LoreFix documents a bug fix, regression repair, or edge-case hardening.
type LoreFix struct {
	Title     string   `json:"title"`
	RootCause string   `json:"root_cause,omitempty"`
	Fix       string   `json:"fix"`
	Files     []string `json:"files,omitempty"`
}

// LoreDecision documents an engineering or design decision and its trade-offs
// so subsequent developers or agents do not accidentally reverse it.
type LoreDecision struct {
	Decision    string `json:"decision"`
	Rationale   string `json:"rationale"`
	Alternative string `json:"alternative,omitempty"`
}

// LoreOnboarding gives the next developer or agent the practical orientation
// needed to pick up work immediately.
type LoreOnboarding struct {
	EntryPoints  []string `json:"entry_points,omitempty"`
	SetupAndRun  []string `json:"setup_and_run,omitempty"`
	ConfigAndEnv []string `json:"config_and_env,omitempty"`
	Gotchas      []string `json:"gotchas,omitempty"`
}

// IsEmpty reports whether the onboarding block has no populated fields.
func (o *LoreOnboarding) IsEmpty() bool {
	if o == nil {
		return true
	}
	return len(o.EntryPoints) == 0 && len(o.SetupAndRun) == 0 && len(o.ConfigAndEnv) == 0 && len(o.Gotchas) == 0
}

// LoreGap documents unfinished work, untested surfaces, known limitations, or
// concrete follow-ups for continuing work.
type LoreGap struct {
	ID         string `json:"id,omitempty"`
	Severity   string `json:"severity,omitempty"` // high, medium, low
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	NextStep   string `json:"next_step,omitempty"`
	TargetFile string `json:"target_file,omitempty"`
}

// LorePageDraft represents one focused living documentation page created or updated.
type LorePageDraft struct {
	Slug       string               `json:"slug"`
	Category   string               `json:"category"` // Features, Architecture, Onboarding, Fixes & Runbooks
	Title      string               `json:"title"`
	Operation  string               `json:"operation"` // "created" or "updated"
	Summary    string               `json:"summary"`
	ReadTime   string               `json:"read_time"`
	Overview   string               `json:"overview,omitempty"`
	Diagram    lastlook.DiagramSection `json:"diagram,omitempty"`
	Fixes      []LoreFix            `json:"fixes,omitempty"`
	Decisions  []LoreDecision       `json:"decisions,omitempty"`
	Onboarding *LoreOnboarding      `json:"onboarding,omitempty"`
	Gaps       []LoreGap            `json:"gaps,omitempty"`
	Sections   []LorePageSection    `json:"sections,omitempty"`
	Markdown   string               `json:"markdown,omitempty"`
}

// LorePageSection represents an optional supplemental detail section inside a Lore page.
type LorePageSection struct {
	ID           string     `json:"id"`
	Heading      string     `json:"heading"`
	Body         string     `json:"body"`
	Bullets      []string   `json:"bullets,omitempty"`
	Callout      string     `json:"callout,omitempty"`
	CodeTitle    string     `json:"code_title,omitempty"`
	CodeBlock    string     `json:"code_block,omitempty"`
	TableHeaders []string   `json:"table_headers,omitempty"`
	TableRows    [][]string `json:"table_rows,omitempty"`
	CiteIDs      []string   `json:"cite_ids,omitempty"`
	RunIndex     int        `json:"run_index,omitempty"`
}

// LoreEvidenceItem retains optional lightweight references back to source session artifacts.
type LoreEvidenceItem struct {
	ID        string `json:"id"`
	Badge     string `json:"badge"`
	RunIndex  int    `json:"run_index"`
	RunID     string `json:"run_id"`
	Kind      string `json:"kind"` // prompt, diff, command, thought, frame
	Title     string `json:"title"`
	Meta      string `json:"meta"`
	Snippet   string `json:"snippet"`
	ThumbPath string `json:"thumb_path,omitempty"`
	FullPath  string `json:"full_path,omitempty"`
	Seq       int    `json:"seq,omitempty"`
	StepHref  string `json:"step_href,omitempty"`
}

// StoredPagePayload is persisted inside plugin_lore_pages.page_json so each
// living doc page carries its feature overview, fixes, design diagram,
// decisions, onboarding, gaps, and optional visual references.
type StoredPagePayload struct {
	Overview      string                  `json:"overview,omitempty"`
	Diagram       lastlook.DiagramSection    `json:"diagram,omitempty"`
	Fixes         []LoreFix               `json:"fixes,omitempty"`
	Decisions     []LoreDecision          `json:"decisions,omitempty"`
	Onboarding    *LoreOnboarding         `json:"onboarding,omitempty"`
	Gaps          []LoreGap               `json:"gaps,omitempty"`
	Sections      []LorePageSection       `json:"sections,omitempty"`
	VisualProof   []lastlook.VisualProofItem `json:"visual_proof,omitempty"`
	Evidence      []LoreEvidenceItem      `json:"evidence,omitempty"`
	LastSessionID string                  `json:"last_session_id,omitempty"`
	Runs          []LoreRunSummary        `json:"runs,omitempty"`
}

// ExistingPageHint summarizes an existing page in plugin_lore_pages so AI
// synthesis merges updates into matching slugs instead of overwriting prior knowledge.
type ExistingPageHint struct {
	Slug         string   `json:"slug"`
	Category     string   `json:"category"`
	Title        string   `json:"title"`
	Summary      string   `json:"summary"`
	Overview     string   `json:"overview,omitempty"`
	EntryPoints  []string `json:"entry_points,omitempty"`
	SetupAndRun  []string `json:"setup_and_run,omitempty"`
	ConfigAndEnv []string `json:"config_and_env,omitempty"`
	Decisions    []string `json:"decisions,omitempty"`
	OpenGaps     []string `json:"open_gaps,omitempty"`
}

type GenerationResult struct {
	Structured   StructuredLoreSync
	Markdown     string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
