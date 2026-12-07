//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package techradar

import "github.com/23Step/23step/server/internal/lastlook"

const (
	RingAdopted     = "adopted"
	RingTesting     = "testing"
	RingPrototyping = "prototyping"
	RingMigrating   = "migrating"
	RingHold        = "hold"

	QuadLanguages = "languages_frameworks"
	QuadData      = "data_storage"
	QuadPlatforms = "platforms_infra"
	QuadTools     = "tools_testing"
)

// RingLabel returns the display title for a sonar radar ring.
func RingLabel(ring string) string {
	switch ring {
	case RingAdopted:
		return "Adopted"
	case RingTesting:
		return "Testing"
	case RingPrototyping:
		return "Prototyping"
	case RingMigrating:
		return "Migrating"
	case RingHold:
		return "Hold"
	default:
		return "Prototyping"
	}
}

// QuadrantLabel returns the display title for a sonar radar quadrant.
func QuadrantLabel(q string) string {
	switch q {
	case QuadLanguages:
		return "Languages & Frameworks"
	case QuadData:
		return "Data, Messaging & Storage"
	case QuadPlatforms:
		return "Platforms, Cloud & AI"
	case QuadTools:
		return "Tooling, Testing & QA"
	default:
		return "Languages & Frameworks"
	}
}

// StructuredTechRadarSweep is synthesized for one completed coding session and persisted
// in plugin_techradar_sweeps.sweep_json while its blips merge into plugin_techradar_blips.
type StructuredTechRadarSweep struct {
	RepoKey     string                  `json:"repo_key"`
	Summary     string                  `json:"summary"`
	Blips       []RadarBlipDraft        `json:"blips"`
	Migrations  []RadarMigrationPair    `json:"migrations,omitempty"`
	VisualProof []lastlook.VisualProofItem `json:"visual_proof,omitempty"`
	Evidence    []RadarEvidenceItem     `json:"evidence"`
	Runs        []RadarRunSummary       `json:"runs,omitempty"`
}

// RadarBlipDraft represents one technology observed, promoted, or migrated in a session.
type RadarBlipDraft struct {
	TechKey      string   `json:"tech_key"`
	Name         string   `json:"name"`
	Quadrant     string   `json:"quadrant"`
	Ring         string   `json:"ring"` // adopted, testing, prototyping, migrating, hold
	PreviousRing string   `json:"previous_ring,omitempty"`
	Movement     string   `json:"movement"` // new, promoted, migrating, demoted, steady
	Confidence   int      `json:"confidence"`
	MigratingTo  string   `json:"migrating_to,omitempty"`
	VersionHint  string   `json:"version_hint,omitempty"`
	Summary      string   `json:"summary"`
	Signals      []string `json:"signals,omitempty"`
	CiteIDs      []string `json:"cite_ids,omitempty"`
	RunIndex     int      `json:"run_index,omitempty"`
}

// RadarMigrationPair captures an explicit or diff-inferred technology transition (e.g. Kafka -> Temporal).
type RadarMigrationPair struct {
	FromKey  string   `json:"from_key"`
	FromName string   `json:"from_name"`
	ToKey    string   `json:"to_key"`
	ToName   string   `json:"to_name"`
	Stage    string   `json:"stage"` // cutover, parallel, planning
	Summary  string   `json:"summary"`
	CiteIDs  []string `json:"cite_ids,omitempty"`
}

// RadarRunSummary records one session run's contribution to the TechRadar sweep.
type RadarRunSummary struct {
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

// RadarEvidenceItem backs clickable step citations in the Sonar Target Dossier.
type RadarEvidenceItem struct {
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

// RadarBlipHistoryEntry tracks ring transitions and session sweeps over time on a living blip.
type RadarBlipHistoryEntry struct {
	SessionID  string `json:"session_id"`
	RepoKey    string `json:"repo_key"`
	Ring       string `json:"ring"`
	Movement   string `json:"movement"`
	Confidence int    `json:"confidence"`
	At         string `json:"at"`
	Note       string `json:"note,omitempty"`
}

// StoredBlipPayload is serialized into plugin_techradar_blips.blip_json.
type StoredBlipPayload struct {
	Signals       []string                `json:"signals,omitempty"`
	History       []RadarBlipHistoryEntry `json:"history,omitempty"`
	Evidence      []RadarEvidenceItem     `json:"evidence,omitempty"`
	VisualProof   []lastlook.VisualProofItem `json:"visual_proof,omitempty"`
	MigratingFrom []string                `json:"migrating_from,omitempty"`
}

// ExistingBlipHint summarizes an org's existing technology blip so AI & deterministic sweeps
// build incrementally on prior company knowledge instead of starting over.
type ExistingBlipHint struct {
	TechKey       string   `json:"tech_key"`
	Name          string   `json:"name"`
	Quadrant      string   `json:"quadrant"`
	Ring          string   `json:"ring"`
	Confidence    int      `json:"confidence"`
	SessionCount  int      `json:"session_count"`
	RepoCount     int      `json:"repo_count"`
	Repos         []string `json:"repos,omitempty"`
	MigratingTo   string   `json:"migrating_to,omitempty"`
	LastSessionID string   `json:"last_session_id,omitempty"`
}

// GenerationResult wraps the structured TechRadar sweep, compiled Markdown, and model usage.
type GenerationResult struct {
	Structured   StructuredTechRadarSweep
	Markdown     string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
