//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package lore

import (
	"fmt"
	"strings"

	"github.com/23Step/23step/server/internal/lastlook"
)

// ADR lifecycle status values (MADR-compatible).
const (
	ADRStatusProposed          = "Proposed"
	ADRStatusAccepted          = "Accepted"
	ADRStatusNeedsVerification = "Needs Verification"
	ADRStatusSuperseded        = "Superseded"
	ADRStatusDeprecated        = "Deprecated"
)

// ValidADRStatus reports whether raw matches a supported ADR lifecycle status.
func ValidADRStatus(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "proposed", "accepted", "needs verification", "needs_verification", "superseded", "deprecated":
		return true
	default:
		return false
	}
}

// NormalizeADRStatus maps raw status text to a canonical ADR status label.
func NormalizeADRStatus(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "accepted", "approved":
		return ADRStatusAccepted
	case "needs verification", "needs_verification", "unverified", "blocked":
		return ADRStatusNeedsVerification
	case "superseded", "replaced":
		return ADRStatusSuperseded
	case "deprecated", "rejected", "retired":
		return ADRStatusDeprecated
	case "proposed", "draft":
		return ADRStatusProposed
	default:
		if fallback != "" {
			return fallback
		}
		return ADRStatusProposed
	}
}

// StructuredLoreSync is the schema stored in plugin_lore_syncs.sync_json.
// On-demand ADR records populate ADR (plus mirrored Diagram, VisualProof,
// Evidence, and Runs). Legacy Pages are retained so historical Lore records
// remain readable without a destructive migration.
type StructuredLoreSync struct {
	RepoKey     string                     `json:"repo_key"`
	Summary     string                     `json:"summary"`
	ADR         *ADRRecord                 `json:"adr,omitempty"`
	Pages       []LorePageDraft            `json:"pages,omitempty"`
	Diagram     lastlook.DiagramSection    `json:"diagram,omitempty"`
	VisualProof []lastlook.VisualProofItem `json:"visual_proof,omitempty"`
	Evidence    []LoreEvidenceItem         `json:"evidence,omitempty"`
	Runs        []LoreRunSummary           `json:"runs,omitempty"`
}

// ADRRecord is a concise, human-useful, illustrative Architecture Decision Record
// (MADR-light) synthesized on demand from a recorded coding session.
type ADRRecord struct {
	Slug                string                  `json:"slug"`
	Filename            string                  `json:"filename"`
	Title               string                  `json:"title"`
	Status              string                  `json:"status"`
	Date                string                  `json:"date"`
	Branch              string                  `json:"branch,omitempty"`
	Deciders            []string                `json:"deciders,omitempty"`
	ReadTime            string                  `json:"read_time,omitempty"`
	NoMajorDecision     bool                    `json:"no_major_decision,omitempty"`
	ScopeNote           string                  `json:"scope_note,omitempty"`
	TLDR                string                  `json:"tldr"`
	Context             string                  `json:"context"`
	Drivers             []string                `json:"drivers,omitempty"`
	Decision            string                  `json:"decision"`
	Invariants          []string                `json:"invariants,omitempty"`
	Diagram             lastlook.DiagramSection `json:"diagram,omitempty"`
	Options             []ADROption             `json:"options,omitempty"`
	Consequences        ADRConsequences         `json:"consequences,omitempty"`
	AffectedFiles       []ADRAffectedFile       `json:"affected_files,omitempty"`
	ConfigAndInterfaces []string                `json:"config_and_interfaces,omitempty"`
	VerifyCommands      []string                `json:"verify_commands,omitempty"`
	OpenQuestions       []ADRQuestion           `json:"open_questions,omitempty"`
}

// ADROption represents one candidate approach (chosen or rejected) considered
// during implementation.
type ADROption struct {
	Name    string   `json:"name"`
	Chosen  bool     `json:"chosen,omitempty"`
	Summary string   `json:"summary"`
	Pros    []string `json:"pros,omitempty"`
	Cons    []string `json:"cons,omitempty"`
	WhyNot  string   `json:"why_not,omitempty"`
	CiteIDs []string `json:"cite_ids,omitempty"`
}

// ADRConsequences captures honest positive, negative, and risk trade-offs.
type ADRConsequences struct {
	Positive []string `json:"positive,omitempty"`
	Negative []string `json:"negative,omitempty"`
	Risks    []string `json:"risks,omitempty"`
}

// IsEmpty reports whether no consequence items were recorded.
func (c ADRConsequences) IsEmpty() bool {
	return len(c.Positive) == 0 && len(c.Negative) == 0 && len(c.Risks) == 0
}

// ADRAffectedFile records one key file or module touched by the decision.
type ADRAffectedFile struct {
	Path   string `json:"path"`
	Layer  string `json:"layer,omitempty"`
	Change string `json:"change,omitempty"`
	Role   string `json:"role,omitempty"`
}

// ADRQuestion records an unresolved question, failing check, deferred TODO, or
// concrete follow-up grounded in the session.
type ADRQuestion struct {
	ID         string `json:"id,omitempty"`
	Severity   string `json:"severity,omitempty"` // high, medium, low
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	NextStep   string `json:"next_step,omitempty"`
	TargetFile string `json:"target_file,omitempty"`
}

// ExtractEffectiveADR returns sl.ADR when present, or adapts a legacy
// Lore StructuredLoreSync (with Pages) into a read-only ADRRecord so
// historical records render cleanly in the ADR viewer.
func ExtractEffectiveADR(sl StructuredLoreSync, fallbackTitle, repoKey, branch, owner, updatedAt string) *ADRRecord {
	dateStr := extractISODate(updatedAt)
	if sl.ADR != nil && (strings.TrimSpace(sl.ADR.Title) != "" || strings.TrimSpace(sl.ADR.Decision) != "" || strings.TrimSpace(sl.ADR.TLDR) != "") {
		cp := *sl.ADR
		if strings.TrimSpace(cp.Title) == "" {
			cp.Title = nonEmpty(fallbackTitle, "Architecture Decision Record")
		}
		if strings.TrimSpace(cp.Slug) == "" {
			cp.Slug = NormalizeSlug(cp.Title)
		}
		if strings.TrimSpace(cp.Date) == "" {
			cp.Date = dateStr
		}
		if strings.TrimSpace(cp.Filename) == "" {
			cp.Filename = BuildADRFilename(cp.Date, cp.Slug)
		}
		cp.Status = NormalizeADRStatus(cp.Status, ADRStatusProposed)
		if strings.TrimSpace(cp.Branch) == "" {
			cp.Branch = strings.TrimSpace(branch)
		}
		if len(cp.Diagram.Nodes) == 0 && strings.TrimSpace(cp.Diagram.Mermaid) == "" {
			cp.Diagram = sl.Diagram
		}
		return &cp
	}
	if len(sl.Pages) == 0 {
		return nil
	}
	pg := sl.Pages[0]
	title := nonEmpty(pg.Title, fallbackTitle, "Architecture Decision Record")
	slug := NormalizeSlug(nonEmpty(pg.Slug, title))
	rec := &ADRRecord{
		Slug:     slug,
		Filename: BuildADRFilename(dateStr, slug),
		Title:    title,
		Status:   ADRStatusProposed,
		Date:     dateStr,
		Branch:   strings.TrimSpace(branch),
		ReadTime: nonEmpty(pg.ReadTime, "2 min read"),
		TLDR:     nonEmpty(pg.Summary, sl.Summary, clipRunes(pg.Overview, 180)),
		Context:  strings.TrimSpace(pg.Overview),
		Decision: nonEmpty(pg.Overview, pg.Summary, sl.Summary),
		Diagram:  pg.Diagram,
	}
	if owner = strings.TrimSpace(owner); owner != "" {
		rec.Deciders = []string{owner}
	}
	if len(rec.Diagram.Nodes) == 0 && strings.TrimSpace(rec.Diagram.Mermaid) == "" {
		rec.Diagram = sl.Diagram
	}
	if len(pg.Decisions) > 0 {
		var parts []string
		for i, dc := range pg.Decisions {
			parts = append(parts, ensureSentence(dc.Decision))
			opt := ADROption{
				Name:    clipRunes(dc.Decision, 72),
				Chosen:  true,
				Summary: dc.Rationale,
			}
			rec.Options = append(rec.Options, opt)
			if alt := strings.TrimSpace(dc.Alternative); alt != "" {
				rec.Options = append(rec.Options, ADROption{
					Name:    fmt.Sprintf("Alternative %d", i+1),
					Chosen:  false,
					Summary: alt,
					WhyNot:  dc.Rationale,
				})
			}
		}
		rec.Decision = strings.Join(parts, " ")
	}
	if pg.Onboarding != nil {
		for _, ep := range pg.Onboarding.EntryPoints {
			rec.AffectedFiles = append(rec.AffectedFiles, ADRAffectedFile{Path: ep})
		}
		rec.VerifyCommands = append([]string(nil), pg.Onboarding.SetupAndRun...)
		rec.ConfigAndInterfaces = append([]string(nil), pg.Onboarding.ConfigAndEnv...)
		rec.Invariants = append([]string(nil), pg.Onboarding.Gotchas...)
	}
	for _, fx := range pg.Fixes {
		line := fx.Title
		if fx.Fix != "" && fx.Fix != fx.Title {
			line += " — " + fx.Fix
		}
		rec.Consequences.Positive = append(rec.Consequences.Positive, line)
	}
	for _, gp := range pg.Gaps {
		rec.OpenQuestions = append(rec.OpenQuestions, ADRQuestion{
			ID:         gp.ID,
			Severity:   normalizeGapSeverity(gp.Severity),
			Title:      gp.Title,
			Detail:     gp.Detail,
			NextStep:   gp.NextStep,
			TargetFile: gp.TargetFile,
		})
	}
	if len(rec.OpenQuestions) > 0 {
		for _, q := range rec.OpenQuestions {
			if q.Severity == "high" {
				rec.Status = ADRStatusNeedsVerification
				break
			}
		}
	}
	return rec
}

// BuildADRFilename builds a repo-ready MADR filename such as
// "docs/adr/2026-12-08-use-postgres-advisory-locks.md".
func BuildADRFilename(dateStr, slug string) string {
	s := NormalizeSlug(slug)
	d := extractISODate(dateStr)
	if d != "" {
		return fmt.Sprintf("docs/adr/%s-%s.md", d, s)
	}
	return fmt.Sprintf("docs/adr/%s.md", s)
}

func extractISODate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 10 && raw[4] == '-' && raw[7] == '-' {
		return raw[:10]
	}
	return ""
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

// LoreFix documents a bug fix, regression repair, or edge-case hardening (legacy Lore schema).
type LoreFix struct {
	Title     string   `json:"title"`
	RootCause string   `json:"root_cause,omitempty"`
	Fix       string   `json:"fix"`
	Files     []string `json:"files,omitempty"`
}

// LoreDecision documents an engineering or design decision (legacy Lore schema).
type LoreDecision struct {
	Decision    string `json:"decision"`
	Rationale   string `json:"rationale"`
	Alternative string `json:"alternative,omitempty"`
}

// LoreOnboarding gives orientation details (legacy Lore schema).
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

// LoreGap documents unfinished work or open follow-ups (legacy Lore schema).
type LoreGap struct {
	ID         string `json:"id,omitempty"`
	Severity   string `json:"severity,omitempty"` // high, medium, low
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	NextStep   string `json:"next_step,omitempty"`
	TargetFile string `json:"target_file,omitempty"`
}

// LorePageDraft represents a legacy Lore documentation page.
type LorePageDraft struct {
	Slug       string                  `json:"slug"`
	Category   string                  `json:"category"` // Features, Architecture, Onboarding, Fixes & Runbooks
	Title      string                  `json:"title"`
	Operation  string                  `json:"operation"` // "created" or "updated"
	Summary    string                  `json:"summary"`
	ReadTime   string                  `json:"read_time"`
	Overview   string                  `json:"overview,omitempty"`
	Diagram    lastlook.DiagramSection `json:"diagram,omitempty"`
	Fixes      []LoreFix               `json:"fixes,omitempty"`
	Decisions  []LoreDecision          `json:"decisions,omitempty"`
	Onboarding *LoreOnboarding         `json:"onboarding,omitempty"`
	Gaps       []LoreGap               `json:"gaps,omitempty"`
	Sections   []LorePageSection       `json:"sections,omitempty"`
	Markdown   string                  `json:"markdown,omitempty"`
}

// LorePageSection represents an optional supplemental detail section (legacy Lore schema).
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

// LoreEvidenceItem retains grounded clickable references back to source session artifacts.
type LoreEvidenceItem struct {
	ID        string `json:"id"`
	Badge     string `json:"badge"`
	RunIndex  int    `json:"run_index"`
	RunID     string `json:"run_id"`
	Kind      string `json:"kind"` // prompt, diff, command, thought, comment, frame
	Title     string `json:"title"`
	Meta      string `json:"meta"`
	Snippet   string `json:"snippet"`
	ThumbPath string `json:"thumb_path,omitempty"`
	FullPath  string `json:"full_path,omitempty"`
	Seq       int    `json:"seq,omitempty"`
	StepHref  string `json:"step_href,omitempty"`
}

// StoredPagePayload is persisted inside legacy plugin_lore_pages.page_json rows.
type StoredPagePayload struct {
	Overview      string                     `json:"overview,omitempty"`
	Diagram       lastlook.DiagramSection    `json:"diagram,omitempty"`
	Fixes         []LoreFix                  `json:"fixes,omitempty"`
	Decisions     []LoreDecision             `json:"decisions,omitempty"`
	Onboarding    *LoreOnboarding            `json:"onboarding,omitempty"`
	Gaps          []LoreGap                  `json:"gaps,omitempty"`
	Sections      []LorePageSection          `json:"sections,omitempty"`
	VisualProof   []lastlook.VisualProofItem `json:"visual_proof,omitempty"`
	Evidence      []LoreEvidenceItem         `json:"evidence,omitempty"`
	LastSessionID string                     `json:"last_session_id,omitempty"`
	Runs          []LoreRunSummary           `json:"runs,omitempty"`
}

// ExistingPageHint is kept for backwards compatibility with callers referencing the older signature.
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
