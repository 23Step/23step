package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	RadarRingAdopted     = "adopted"
	RadarRingTesting     = "testing"
	RadarRingPrototyping = "prototyping"
	RadarRingMigrating   = "migrating"
	RadarRingHold        = "hold"

	RadarQuadLanguages = "languages_frameworks"
	RadarQuadData      = "data_storage"
	RadarQuadPlatforms = "platforms_infra"
	RadarQuadTools     = "tools_testing"
)

// NormalizeRadarRing validates and canonicalizes a TechRadar ring identifier.
func NormalizeRadarRing(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case RadarRingAdopted, "adopt":
		return RadarRingAdopted
	case RadarRingTesting, "trial", "verify":
		return RadarRingTesting
	case RadarRingPrototyping, "prototype", "assess", "experimenting":
		return RadarRingPrototyping
	case RadarRingMigrating, "migrate", "transition":
		return RadarRingMigrating
	case RadarRingHold, "deprecated", "deprecating", "retire":
		return RadarRingHold
	default:
		return RadarRingPrototyping
	}
}

// NormalizeRadarQuadrant canonicalizes a TechRadar quadrant key.
func NormalizeRadarQuadrant(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case RadarQuadLanguages, "languages", "frameworks", "languages & frameworks":
		return RadarQuadLanguages
	case RadarQuadData, "data", "storage", "messaging", "data & storage", "data, messaging & storage":
		return RadarQuadData
	case RadarQuadPlatforms, "platforms", "infra", "cloud", "ai", "platforms & infra", "platforms, cloud & ai":
		return RadarQuadPlatforms
	case RadarQuadTools, "tools", "testing", "qa", "tooling", "tools & testing", "tooling, testing & qa":
		return RadarQuadTools
	default:
		return RadarQuadLanguages
	}
}

// RadarRingRank orders lifecycle maturity (higher = closer to core adoption, negative = migrating/hold).
func RadarRingRank(ring string) int {
	switch NormalizeRadarRing(ring) {
	case RadarRingAdopted:
		return 4
	case RadarRingTesting:
		return 3
	case RadarRingPrototyping:
		return 2
	case RadarRingMigrating:
		return 1
	case RadarRingHold:
		return 0
	default:
		return 2
	}
}

// TechRadarSweep represents one completed session's TechRadar sweep record.
type TechRadarSweep struct {
	OrgID           string `json:"org_id"`
	SessionID       string `json:"session_id"`
	ShareID         string `json:"share_id,omitempty"`
	SessionRevision int    `json:"session_revision"`
	Status          string `json:"status"`
	Title           string `json:"title"`
	OwnerEmail      string `json:"owner_email"`
	Visibility      string `json:"visibility"`
	Discoverability string `json:"discoverability"`
	AccessSet       bool   `json:"access_set,omitempty"`
	RepoKey         string `json:"repo_key"`
	GitRepo         string `json:"git_repo,omitempty"`
	GitBranch       string `json:"git_branch,omitempty"`
	Harness         string `json:"harness,omitempty"`
	ModelName       string `json:"model_name,omitempty"`
	RunCount        int    `json:"run_count"`
	StepCount       int    `json:"step_count"`
	ScreenshotCount int    `json:"screenshot_count"`
	BlipsCreated    int    `json:"blips_created"`
	BlipsMoved      int    `json:"blips_moved"`
	BlipsUpdated    int    `json:"blips_updated"`
	MigrationsCount int    `json:"migrations_count"`
	Summary         string `json:"summary"`
	SweepJSON       string `json:"sweep_json"`
	Markdown        string `json:"markdown"`
	VertexModel     string `json:"-"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	ErrorMessage    string `json:"error_message,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedUnix     int64  `json:"updated_unix"`
}

// TechRadarBlip represents one cumulative technology blip on the organization's sonar radar.
type TechRadarBlip struct {
	OrgID           string `json:"org_id"`
	TechKey         string `json:"tech_key"`
	ShareID         string `json:"share_id,omitempty"`
	Revision        int    `json:"revision"`
	Name            string `json:"name"`
	Quadrant        string `json:"quadrant"`
	Ring            string `json:"ring"`
	PreviousRing    string `json:"previous_ring,omitempty"`
	Movement        string `json:"movement"` // new, promoted, migrating, demoted, steady
	Confidence      int    `json:"confidence"`
	MigratingTo     string `json:"migrating_to,omitempty"`
	VersionHint     string `json:"version_hint,omitempty"`
	Summary         string `json:"summary"`
	OwnerEmail      string `json:"owner_email"`
	Visibility      string `json:"visibility"`
	Discoverability string `json:"discoverability"`
	AccessSet       bool   `json:"access_set,omitempty"`
	FirstSessionID  string `json:"first_session_id"`
	LastSessionID   string `json:"last_session_id"`
	LastRepoKey     string `json:"last_repo_key"`
	SessionCount    int    `json:"session_count"`
	RepoCount       int    `json:"repo_count"`
	ReposJSON       string `json:"repos_json"`
	BlipJSON        string `json:"blip_json"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedUnix     int64  `json:"updated_unix"`
}

// TechRadarFilter controls listing TechRadar blips or session sweeps within an org.
type TechRadarFilter struct {
	View            string // all, mine, squad, team, org, shared
	Query           string
	RepoKey         string
	Quadrant        string
	Ring            string
	Movement        string
	Status          string
	Visibility      string
	Discoverability string
	Author          string
	Limit           int
	SummaryOnly     bool
}

// TechRadarUpsertOutcome summarizes how an incoming session blip mutated the living radar.
type TechRadarUpsertOutcome struct {
	Created      bool
	RingMoved    bool
	PreviousRing string
	Movement     string
	SessionCount int
	RepoCount    int
}

const techRadarSweepCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, blips_created, blips_moved, blips_updated, migrations_count, summary, sweep_json, markdown, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const techRadarSweepSummaryCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, blips_created, blips_moved, blips_updated, migrations_count, summary, '{}', '', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanTechRadarSweep(scanner interface{ Scan(...any) error }) (TechRadarSweep, error) {
	var doc TechRadarSweep
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.RepoKey, &doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount,
		&doc.BlipsCreated, &doc.BlipsMoved, &doc.BlipsUpdated, &doc.MigrationsCount,
		&doc.Summary, &doc.SweepJSON, &doc.Markdown, &doc.VertexModel,
		&doc.InputTokens, &doc.OutputTokens, &doc.ErrorMessage,
		&doc.CreatedAt, &doc.UpdatedAt, &doc.UpdatedUnix,
	)
	doc.AccessSet = accessSetInt != 0
	if doc.Visibility == "" {
		doc.Visibility = contract.VisPrivate
	}
	if doc.Discoverability == "" {
		doc.Discoverability = contract.DiscHidden
	}
	return doc, err
}

const techRadarBlipCols = `org_id, tech_key, share_id, revision, name, quadrant, ring, previous_ring, movement, confidence, migrating_to, version_hint, summary, owner_email, visibility, discoverability, access_set, first_session_id, last_session_id, last_repo_key, session_count, repo_count, repos_json, blip_json, created_at, updated_at, updated_unix`

const techRadarBlipSummaryCols = `org_id, tech_key, share_id, revision, name, quadrant, ring, previous_ring, movement, confidence, migrating_to, version_hint, summary, owner_email, visibility, discoverability, access_set, first_session_id, last_session_id, last_repo_key, session_count, repo_count, repos_json, '{}', created_at, updated_at, updated_unix`

func scanTechRadarBlip(scanner interface{ Scan(...any) error }) (TechRadarBlip, error) {
	var b TechRadarBlip
	var accessSetInt int
	err := scanner.Scan(
		&b.OrgID, &b.TechKey, &b.ShareID, &b.Revision, &b.Name,
		&b.Quadrant, &b.Ring, &b.PreviousRing, &b.Movement, &b.Confidence,
		&b.MigratingTo, &b.VersionHint, &b.Summary,
		&b.OwnerEmail, &b.Visibility, &b.Discoverability, &accessSetInt,
		&b.FirstSessionID, &b.LastSessionID, &b.LastRepoKey,
		&b.SessionCount, &b.RepoCount, &b.ReposJSON, &b.BlipJSON,
		&b.CreatedAt, &b.UpdatedAt, &b.UpdatedUnix,
	)
	b.AccessSet = accessSetInt != 0
	b.Quadrant = NormalizeRadarQuadrant(b.Quadrant)
	b.Ring = NormalizeRadarRing(b.Ring)
	if b.Movement == "" {
		b.Movement = "new"
	}
	if b.Visibility == "" {
		b.Visibility = contract.VisPrivate
	}
	if b.Discoverability == "" {
		b.Discoverability = contract.DiscHidden
	}
	return b, err
}

// UpsertTechRadarSweep inserts or updates a TechRadar session sweep record at (org_id, session_id).
func (d *DB) UpsertTechRadarSweep(ctx context.Context, doc TechRadarSweep) error {
	doc.OrgID = strings.TrimSpace(doc.OrgID)
	doc.SessionID = strings.TrimSpace(doc.SessionID)
	if doc.OrgID == "" || doc.SessionID == "" {
		return ErrInvalidName
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	if doc.CreatedAt == "" {
		doc.CreatedAt = nowStr
	}
	doc.UpdatedAt = nowStr
	doc.UpdatedUnix = now.UnixNano()
	if doc.SessionRevision < 1 {
		doc.SessionRevision = 1
	}
	if !contract.ValidVisibility(doc.Visibility) {
		doc.Visibility = contract.VisPrivate
	}
	doc.Discoverability = contract.ClampDiscoverability(doc.Visibility, doc.Discoverability)
	if doc.ShareID == "" {
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, PluginTechRadar, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if doc.SweepJSON == "" {
		doc.SweepJSON = "{}"
	}
	if strings.TrimSpace(doc.RepoKey) == "" {
		doc.RepoKey = NormalizeLoreRepoKey(doc.GitRepo, "")
	}

	return d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_techradar_sweeps (
			org_id, session_id, share_id, session_revision, status, title, owner_email,
			visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, blips_created, blips_moved, blips_updated, migrations_count,
			summary, sweep_json, markdown, vertex_model, input_tokens, output_tokens, error_message,
			created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_techradar_sweeps.share_id <> '' THEN plugin_techradar_sweeps.share_id ELSE excluded.share_id END,
			session_revision = CASE WHEN excluded.session_revision > plugin_techradar_sweeps.session_revision THEN excluded.session_revision ELSE plugin_techradar_sweeps.session_revision END,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_techradar_sweeps.title END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_techradar_sweeps.owner_email END,
			visibility = CASE WHEN plugin_techradar_sweeps.access_set = 1 THEN plugin_techradar_sweeps.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_techradar_sweeps.access_set = 1 THEN plugin_techradar_sweeps.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_techradar_sweeps.access_set = 1 THEN 1 ELSE excluded.access_set END,
			repo_key = CASE WHEN excluded.repo_key <> '' THEN excluded.repo_key ELSE plugin_techradar_sweeps.repo_key END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_techradar_sweeps.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_techradar_sweeps.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_techradar_sweeps.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_techradar_sweeps.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_techradar_sweeps.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_techradar_sweeps.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_techradar_sweeps.screenshot_count END,
			blips_created = CASE WHEN excluded.blips_created > 0 OR excluded.status = 'ready' THEN excluded.blips_created ELSE plugin_techradar_sweeps.blips_created END,
			blips_moved = CASE WHEN excluded.blips_moved > 0 OR excluded.status = 'ready' THEN excluded.blips_moved ELSE plugin_techradar_sweeps.blips_moved END,
			blips_updated = CASE WHEN excluded.blips_updated > 0 OR excluded.status = 'ready' THEN excluded.blips_updated ELSE plugin_techradar_sweeps.blips_updated END,
			migrations_count = CASE WHEN excluded.migrations_count > 0 OR excluded.status = 'ready' THEN excluded.migrations_count ELSE plugin_techradar_sweeps.migrations_count END,
			summary = CASE WHEN excluded.summary <> '' THEN excluded.summary ELSE plugin_techradar_sweeps.summary END,
			sweep_json = CASE WHEN excluded.sweep_json <> '{}' THEN excluded.sweep_json ELSE plugin_techradar_sweeps.sweep_json END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_techradar_sweeps.markdown END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_techradar_sweeps.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_techradar_sweeps.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_techradar_sweeps.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix
		WHERE excluded.status = 'queued'
			OR excluded.session_revision > plugin_techradar_sweeps.session_revision
			OR (excluded.session_revision = plugin_techradar_sweeps.session_revision
				AND NOT (plugin_techradar_sweeps.status = 'ready' AND excluded.status = 'processing'))`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.OwnerEmail,
		doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.RepoKey, doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.BlipsCreated, doc.BlipsMoved, doc.BlipsUpdated, doc.MigrationsCount,
		doc.Summary, doc.SweepJSON, doc.Markdown, doc.VertexModel, doc.InputTokens, doc.OutputTokens, doc.ErrorMessage,
		doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

func mergeStringLists(existingJSON string, add ...string) ([]string, string) {
	var cur []string
	_ = json.Unmarshal([]byte(existingJSON), &cur)
	seen := make(map[string]bool, len(cur)+len(add))
	var out []string
	for _, s := range cur {
		s = strings.TrimSpace(s)
		k := strings.ToLower(s)
		if s != "" && !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	for _, s := range add {
		s = strings.TrimSpace(s)
		k := strings.ToLower(s)
		if s != "" && !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	raw, _ := json.Marshal(out)
	return out, string(raw)
}

func computeRadarMovement(prevRing, nextRing string) string {
	prevRing = NormalizeRadarRing(prevRing)
	nextRing = NormalizeRadarRing(nextRing)
	if prevRing == nextRing {
		if nextRing == RadarRingMigrating {
			return "migrating"
		}
		return "steady"
	}
	if nextRing == RadarRingMigrating {
		return "migrating"
	}
	if RadarRingRank(nextRing) > RadarRingRank(prevRing) {
		return "promoted"
	}
	return "demoted"
}

// UpsertTechRadarBlip inserts a newly discovered technology blip or evolves an existing blip
// at (org_id, tech_key), accumulating session_count, repo_count, ring transitions, and confidence
// while enforcing tenant visibility boundaries so narrower session details never leak upward.
func (d *DB) UpsertTechRadarBlip(ctx context.Context, b TechRadarBlip) (TechRadarUpsertOutcome, error) {
	var outcome TechRadarUpsertOutcome
	b.OrgID = strings.TrimSpace(b.OrgID)
	b.TechKey = strings.ToLower(strings.TrimSpace(b.TechKey))
	if b.OrgID == "" || b.TechKey == "" {
		return outcome, ErrInvalidName
	}
	if strings.TrimSpace(b.Name) == "" {
		b.Name = b.TechKey
	}
	b.Quadrant = NormalizeRadarQuadrant(b.Quadrant)
	b.Ring = NormalizeRadarRing(b.Ring)
	if b.Confidence < 0 {
		b.Confidence = 0
	} else if b.Confidence > 100 {
		b.Confidence = 100
	} else if b.Confidence == 0 {
		b.Confidence = 75
	}
	if !contract.ValidVisibility(b.Visibility) {
		b.Visibility = contract.VisPrivate
	}
	b.Discoverability = contract.ClampDiscoverability(b.Visibility, b.Discoverability)
	if b.BlipJSON == "" {
		b.BlipJSON = "{}"
	}

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	b.UpdatedAt = nowStr
	b.UpdatedUnix = now.UnixNano()

	tx, txErr := d.begin(ctx, b.OrgID)
	if txErr != nil {
		return outcome, txErr
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, d.rebind(`
		SELECT `+techRadarBlipCols+`
		FROM plugin_techradar_blips
		WHERE org_id = ? AND tech_key = ?
		LIMIT 1`), b.OrgID, b.TechKey)
	existing, serr := scanTechRadarBlip(row)
	hasExisting := serr == nil
	if serr != nil && !errors.Is(serr, sql.ErrNoRows) {
		return outcome, serr
	}

	if !hasExisting {
		if b.CreatedAt == "" {
			b.CreatedAt = nowStr
		}
		if b.ShareID == "" {
			if sid, gerr := contract.NewShareID(); gerr == nil {
				b.ShareID = sid
			}
		}
		b.Revision = 1
		b.Movement = "new"
		if b.Ring == RadarRingMigrating {
			b.Movement = "migrating"
		}
		if b.FirstSessionID == "" {
			b.FirstSessionID = b.LastSessionID
		}
		repos, reposJSON := mergeStringLists(b.ReposJSON, b.LastRepoKey)
		b.ReposJSON = reposJSON
		b.RepoCount = len(repos)
		if b.RepoCount < 1 {
			b.RepoCount = 1
		}
		if b.SessionCount < 1 {
			b.SessionCount = 1
		}
		if _, ierr := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO plugin_techradar_blips (
				org_id, tech_key, share_id, revision, name, quadrant, ring, previous_ring, movement,
				confidence, migrating_to, version_hint, summary, owner_email, visibility, discoverability, access_set,
				first_session_id, last_session_id, last_repo_key, session_count, repo_count, repos_json, blip_json,
				created_at, updated_at, updated_unix
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			b.OrgID, b.TechKey, b.ShareID, b.Revision, b.Name, b.Quadrant, b.Ring, b.PreviousRing, b.Movement,
			b.Confidence, b.MigratingTo, b.VersionHint, b.Summary, b.OwnerEmail, b.Visibility, b.Discoverability, boolInt(b.AccessSet),
			b.FirstSessionID, b.LastSessionID, b.LastRepoKey, b.SessionCount, b.RepoCount, b.ReposJSON, b.BlipJSON,
			b.CreatedAt, b.UpdatedAt, b.UpdatedUnix,
		); ierr != nil {
			return outcome, ierr
		}
		if cerr := tx.Commit(); cerr != nil {
			return outcome, cerr
		}
		return TechRadarUpsertOutcome{
			Created:      true,
			Movement:     b.Movement,
			SessionCount: b.SessionCount,
			RepoCount:    b.RepoCount,
		}, nil
	}

	nextRev := existing.Revision
	nextSessCnt := existing.SessionCount
	isDistinctSession := b.LastSessionID != "" && b.LastSessionID != existing.LastSessionID
	if isDistinctSession {
		nextRev++
		nextSessCnt++
	}

	repos, reposJSON := mergeStringLists(existing.ReposJSON, b.LastRepoKey)
	repoCnt := len(repos)
	if repoCnt < 1 {
		repoCnt = 1
	}

	nextRing := b.Ring
	// Auto-promote blips as company-wide session & multi-repo evidence accumulates,
	// unless the session explicitly detected migration or deprecation (hold).
	if nextRing != RadarRingMigrating && nextRing != RadarRingHold && existing.Ring != RadarRingHold {
		if nextSessCnt >= 3 || repoCnt >= 2 {
			if nextRing == RadarRingPrototyping {
				nextRing = RadarRingTesting
			} else if nextRing == RadarRingTesting && (nextSessCnt >= 4 || repoCnt >= 2) {
				nextRing = RadarRingAdopted
			}
		} else if nextSessCnt >= 2 && nextRing == RadarRingPrototyping {
			nextRing = RadarRingTesting
		}
		// Never accidentally demote an already-adopted technology back to prototyping
		// just because one small spike session also imported it.
		if existing.Ring == RadarRingAdopted && (nextRing == RadarRingPrototyping || nextRing == RadarRingTesting) {
			nextRing = RadarRingAdopted
		}
	}

	prevRing := existing.PreviousRing
	ringMoved := false
	var movement string
	if nextRing != existing.Ring {
		prevRing = existing.Ring
		ringMoved = true
		movement = computeRadarMovement(existing.Ring, nextRing)
	} else if !isDistinctSession && existing.Revision <= 1 && existing.Movement == "new" {
		movement = "new"
	} else {
		movement = computeRadarMovement(existing.Ring, nextRing)
	}

	nextConf := b.Confidence
	if existing.Confidence > nextConf {
		nextConf = existing.Confidence
	}
	if isDistinctSession && nextConf < 98 {
		nextConf += 4
		if nextConf > 98 {
			nextConf = 98
		}
	}

	shareID := existing.ShareID
	if shareID == "" {
		if sid, gerr := contract.NewShareID(); gerr == nil {
			shareID = sid
		}
	}

	// Visibility & data-boundary guard:
	// - If customized via access_set, preserve explicit access settings.
	// - If an incoming session is WIDER (e.g. org-discoverable) than a previously private blip,
	//   upgrade the blip to the wider session's visibility/owner ONLY using the wider session's
	//   summary & blip_json (which the worker builds cleanly when upgrading), never leaking private text.
	// - If an incoming session is NARROWER (e.g. private) than an already wider (e.g. org) blip,
	//   keep the wider blip's visibility AND keep existing summary/blip_json so private session
	//   snippets never leak onto an org-visible radar blip.
	nextVis := existing.Visibility
	nextDisc := existing.Discoverability
	nextAcc := existing.AccessSet
	nextOwner := existing.OwnerEmail
	nextSummary := b.Summary
	nextBlipJSON := b.BlipJSON
	nextLastSID := nonEmptyTech(b.LastSessionID, existing.LastSessionID)

	if existing.AccessSet {
		nextVis = existing.Visibility
		nextDisc = existing.Discoverability
		nextAcc = true
		if visRankInt(b.Visibility) < visRankInt(existing.Visibility) {
			nextSummary = existing.Summary
			nextBlipJSON = existing.BlipJSON
			nextLastSID = existing.LastSessionID
		}
	} else if visRankInt(b.Visibility) > visRankInt(existing.Visibility) {
		nextVis = b.Visibility
		nextDisc = contract.ClampDiscoverability(b.Visibility, b.Discoverability)
		nextOwner = nonEmptyTech(b.OwnerEmail, existing.OwnerEmail)
	} else if visRankInt(b.Visibility) < visRankInt(existing.Visibility) {
		// Keep wider blip visible to the org, but withhold private session text/evidence from it.
		nextVis = existing.Visibility
		nextDisc = existing.Discoverability
		nextSummary = existing.Summary
		nextBlipJSON = existing.BlipJSON
		nextLastSID = existing.LastSessionID
	} else {
		// Same visibility tier: take wider discoverability within that tier.
		if discRankInt(b.Discoverability) > discRankInt(existing.Discoverability) {
			nextDisc = contract.ClampDiscoverability(nextVis, b.Discoverability)
		}
	}
	if nextSummary == "" {
		nextSummary = existing.Summary
	}
	if nextBlipJSON == "" || nextBlipJSON == "{}" {
		nextBlipJSON = existing.BlipJSON
	}
	migratingTo := b.MigratingTo
	if migratingTo == "" && nextRing == RadarRingMigrating {
		migratingTo = existing.MigratingTo
	}
	versionHint := nonEmptyTech(b.VersionHint, existing.VersionHint)
	firstSID := nonEmptyTech(existing.FirstSessionID, b.LastSessionID)
	lastRepo := nonEmptyTech(b.LastRepoKey, existing.LastRepoKey)
	dispName := nonEmptyTech(b.Name, existing.Name)

	if _, uerr := tx.ExecContext(ctx, d.rebind(`
		UPDATE plugin_techradar_blips
		SET share_id = ?, revision = ?, name = ?, quadrant = ?, ring = ?, previous_ring = ?, movement = ?,
		    confidence = ?, migrating_to = ?, version_hint = ?, summary = ?,
		    owner_email = ?, visibility = ?, discoverability = ?, access_set = ?,
		    first_session_id = ?, last_session_id = ?, last_repo_key = ?,
		    session_count = ?, repo_count = ?, repos_json = ?, blip_json = ?,
		    updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND tech_key = ?`),
		shareID, nextRev, dispName, b.Quadrant, nextRing, prevRing, movement,
		nextConf, migratingTo, versionHint, nextSummary,
		nextOwner, nextVis, nextDisc, boolInt(nextAcc),
		firstSID, nextLastSID, lastRepo,
		nextSessCnt, repoCnt, reposJSON, nextBlipJSON,
		b.UpdatedAt, b.UpdatedUnix, b.OrgID, b.TechKey,
	); uerr != nil {
		return outcome, uerr
	}
	if cerr := tx.Commit(); cerr != nil {
		return outcome, cerr
	}
	return TechRadarUpsertOutcome{
		Created:      false,
		RingMoved:    ringMoved,
		PreviousRing: prevRing,
		Movement:     movement,
		SessionCount: nextSessCnt,
		RepoCount:    repoCnt,
	}, nil
}

func discRankInt(d string) int {
	switch d {
	case DiscSquad:
		return 1
	case DiscTeam:
		return 2
	case DiscOrg:
		return 3
	default:
		return 0
	}
}

func nonEmptyTech(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// ListOrgTechRadarBlipsForWorker loads existing blips in orgID so AI & deterministic synthesis
// can build incrementally on the organization's current technology radar.
func (d *DB) ListOrgTechRadarBlipsForWorker(ctx context.Context, orgID string) ([]TechRadarBlip, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil, nil
	}
	var out []TechRadarBlip
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+techRadarBlipCols+`
			FROM plugin_techradar_blips
			WHERE org_id = ?
			ORDER BY session_count DESC, updated_unix DESC
			LIMIT 120`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, serr := scanTechRadarBlip(rows)
			if serr != nil {
				return serr
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	return out, err
}

// ListTechRadarBlips lists visible cumulative TechRadar blips for caller p matching f.
func (d *DB) ListTechRadarBlips(ctx context.Context, p Principal, f TechRadarFilter) ([]TechRadarBlip, error) {
	if p.OrgID == "" {
		return nil, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 250 {
		limit = 160
	}
	view := f.View
	if view == "" {
		view = "all"
	}
	cols := techRadarBlipCols
	if f.SummaryOnly {
		cols = techRadarBlipSummaryCols
	}
	var raw []TechRadarBlip
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_techradar_blips WHERE org_id = ?`
		args := []any{p.OrgID}
		vsql, vargs := appendPluginFeedViewSQL(view, p, args)
		q += vsql
		args = vargs
		if quad := strings.TrimSpace(f.Quadrant); quad != "" && quad != "all" {
			q += ` AND quadrant = ?`
			args = append(args, NormalizeRadarQuadrant(quad))
		}
		if ring := strings.TrimSpace(f.Ring); ring != "" && ring != "all" {
			q += ` AND ring = ?`
			args = append(args, NormalizeRadarRing(ring))
		}
		if mov := strings.ToLower(strings.TrimSpace(f.Movement)); mov != "" && mov != "all" {
			q += ` AND movement = ?`
			args = append(args, mov)
		}
		if vis := strings.ToLower(strings.TrimSpace(f.Visibility)); vis != "" {
			q += ` AND visibility = ?`
			args = append(args, vis)
		}
		if disc := strings.ToLower(strings.TrimSpace(f.Discoverability)); disc != "" {
			q += ` AND discoverability = ?`
			args = append(args, disc)
		}
		if auth := strings.ToLower(strings.TrimSpace(f.Author)); auth != "" {
			q += ` AND lower(owner_email) = ?`
			args = append(args, auth)
		}
		if kw := strings.TrimSpace(f.Query); kw != "" {
			like := "%" + strings.ToLower(kw) + "%"
			q += ` AND (lower(name) LIKE ? OR lower(tech_key) LIKE ? OR lower(summary) LIKE ? OR lower(migrating_to) LIKE ? OR lower(repos_json) LIKE ?)`
			args = append(args, like, like, like, like, like)
		}
		q += ` ORDER BY session_count DESC, confidence DESC, updated_unix DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, serr := scanTechRadarBlip(rows)
			if serr != nil {
				return serr
			}
			raw = append(raw, b)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}

	acl := d.newFeedAccessChecker(ctx, p)
	repoFilter := strings.ToLower(strings.TrimSpace(f.RepoKey))
	out := make([]TechRadarBlip, 0, len(raw))
	for _, b := range raw {
		if !acl.canListLoreOrRadarItem(b.OrgID, b.OwnerEmail, b.Visibility, b.Discoverability, view) {
			continue
		}
		if repoFilter != "" {
			var repos []string
			_ = json.Unmarshal([]byte(b.ReposJSON), &repos)
			matched := strings.EqualFold(b.LastRepoKey, repoFilter)
			for _, rk := range repos {
				if strings.EqualFold(rk, repoFilter) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if b.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				b.ShareID = gen
				_ = d.execOrg(ctx, b.OrgID, `UPDATE plugin_techradar_blips SET share_id = ? WHERE org_id = ? AND tech_key = ? AND share_id = ''`, gen, b.OrgID, b.TechKey)
			}
		}
		out = append(out, b)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ListTechRadarSweeps lists visible TechRadar session sweeps for caller p matching f.
func (d *DB) ListTechRadarSweeps(ctx context.Context, p Principal, f TechRadarFilter) ([]TechRadarSweep, error) {
	if p.OrgID == "" {
		return nil, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 80
	}
	view := f.View
	if view == "" {
		view = "mine"
	}
	cols := techRadarSweepCols
	if f.SummaryOnly {
		cols = techRadarSweepSummaryCols
	}
	var raw []TechRadarSweep
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_techradar_sweeps WHERE org_id = ?`
		args := []any{p.OrgID}
		vsql, vargs := appendPluginFeedViewSQL(view, p, args)
		q += vsql
		args = vargs
		if st := strings.ToLower(strings.TrimSpace(f.Status)); st != "" {
			q += ` AND status = ?`
			args = append(args, st)
		}
		if rk := strings.TrimSpace(f.RepoKey); rk != "" {
			q += ` AND lower(repo_key) = ?`
			args = append(args, strings.ToLower(rk))
		}
		if vis := strings.ToLower(strings.TrimSpace(f.Visibility)); vis != "" {
			q += ` AND visibility = ?`
			args = append(args, vis)
		}
		if disc := strings.ToLower(strings.TrimSpace(f.Discoverability)); disc != "" {
			q += ` AND discoverability = ?`
			args = append(args, disc)
		}
		if auth := strings.ToLower(strings.TrimSpace(f.Author)); auth != "" {
			q += ` AND lower(owner_email) = ?`
			args = append(args, auth)
		}
		if kw := strings.TrimSpace(f.Query); kw != "" {
			like := "%" + strings.ToLower(kw) + "%"
			q += ` AND (lower(title) LIKE ? OR lower(summary) LIKE ? OR lower(markdown) LIKE ? OR lower(repo_key) LIKE ? OR lower(session_id) LIKE ?)`
			args = append(args, like, like, like, like, like)
		}
		q += ` ORDER BY updated_unix DESC, session_id DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanTechRadarSweep(rows)
			if serr != nil {
				return serr
			}
			raw = append(raw, doc)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	acl := d.newFeedAccessChecker(ctx, p)
	out := make([]TechRadarSweep, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListLoreOrRadarItem(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_techradar_sweeps SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// GetTechRadarBlip loads one cumulative TechRadar blip by tech_key or share_id if caller p may view it.
func (d *DB) GetTechRadarBlip(ctx context.Context, p Principal, keyOrShareID string) (TechRadarBlip, error) {
	keyOrShareID = strings.TrimSpace(keyOrShareID)
	if keyOrShareID == "" || p.OrgID == "" {
		return TechRadarBlip{}, ErrNotFound
	}
	var b TechRadarBlip
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+techRadarBlipCols+`
			FROM plugin_techradar_blips
			WHERE org_id = ? AND (lower(tech_key) = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, strings.ToLower(keyOrShareID), keyOrShareID)
		got, serr := scanTechRadarBlip(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		b = got
		return serr
	})
	if err != nil {
		return TechRadarBlip{}, err
	}
	if !d.canViewLoreItem(ctx, p, b.OrgID, b.OwnerEmail, b.Visibility, b.Discoverability) {
		return TechRadarBlip{}, ErrForbidden
	}
	return b, nil
}

// GetPublicTechRadarBlip resolves a publicly shared TechRadar blip across organizations.
func (d *DB) GetPublicTechRadarBlip(ctx context.Context, keyOrShareID string) (TechRadarBlip, error) {
	keyOrShareID = strings.TrimSpace(keyOrShareID)
	if keyOrShareID == "" {
		return TechRadarBlip{}, ErrNotFound
	}
	var b TechRadarBlip
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+techRadarBlipCols+`
			FROM plugin_techradar_blips
			WHERE visibility = 'public' AND (lower(tech_key) = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), strings.ToLower(keyOrShareID), keyOrShareID)
		got, serr := scanTechRadarBlip(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		b = got
		return serr
	})
	if err != nil {
		return TechRadarBlip{}, err
	}
	return b, nil
}

// TechRadarSweepExistsInOrg reports whether a TechRadar sweep exists in orgID regardless of caller visibility.
func (d *DB) TechRadarSweepExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_techradar_sweeps
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetTechRadarSweep loads one TechRadar session sweep (by session_id or share_id) if caller p may view it.
func (d *DB) GetTechRadarSweep(ctx context.Context, p Principal, idOrShareID string) (TechRadarSweep, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return TechRadarSweep{}, ErrNotFound
	}
	var doc TechRadarSweep
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+techRadarSweepCols+`
			FROM plugin_techradar_sweeps
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanTechRadarSweep(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return TechRadarSweep{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_techradar_sweeps SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewLoreItem(ctx, p, doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability) {
		return TechRadarSweep{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicTechRadarSweep resolves a publicly shared TechRadar sweep across organizations by session_id or share_id.
func (d *DB) GetPublicTechRadarSweep(ctx context.Context, idOrShareID string) (TechRadarSweep, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return TechRadarSweep{}, ErrNotFound
	}
	var doc TechRadarSweep
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+techRadarSweepCols+`
			FROM plugin_techradar_sweeps
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanTechRadarSweep(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return TechRadarSweep{}, err
	}
	return doc, nil
}

// SetTechRadarSweepAccess updates visibility and/or discoverability on a TechRadar session sweep.
func (d *DB) SetTechRadarSweepAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (TechRadarSweep, error) {
	var zero TechRadarSweep
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return zero, ErrNotFound
	}
	if setVis && !contract.ValidVisibility(visibility) {
		return zero, ErrScope
	}
	if setDisc && !contract.ValidDiscoverability(discoverability) {
		return zero, ErrScope
	}

	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+techRadarSweepCols+` FROM plugin_techradar_sweeps WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanTechRadarSweep(row)
	if errors.Is(serr, sql.ErrNoRows) {
		return zero, ErrNotFound
	}
	if serr != nil {
		return zero, serr
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := p.KeyID != "" && !p.Session && callerEmail == ""
	if !isOrgKey {
		if callerEmail == "" {
			return zero, ErrForbidden
		}
		if !strings.EqualFold(callerEmail, cur.OwnerEmail) && !d.CanManageOrg(ctx, p.OrgID, callerEmail) {
			return zero, ErrForbidden
		}
	}

	nextVis := cur.Visibility
	if setVis {
		nextVis = visibility
	}
	nextDisc := cur.Discoverability
	if setDisc {
		nextDisc = discoverability
	} else {
		nextDisc = contract.ClampDiscoverability(nextVis, nextDisc)
	}
	if !contract.VisibilityAllowsDiscoverability(nextVis, nextDisc) {
		return zero, ErrScope
	}

	shareID := cur.ShareID
	if shareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			shareID = gen
		}
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	nowUnix := now.UnixNano()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE plugin_techradar_sweeps
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	// Only update blips whose sole/latest source is this session and that weren't already wider.
	_, _ = tx.ExecContext(ctx, d.rebind(`
		UPDATE plugin_techradar_blips
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND last_session_id = ? AND session_count <= 1 AND access_set = 0`),
		nextVis, nextDisc, nowStr, nowUnix, p.OrgID, cur.SessionID,
	)
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "techradar_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

// SyncTechRadarFromSessionRuns synchronizes uncustomized TechRadar sweeps and single-session blips with session run visibility.
func (d *DB) SyncTechRadarFromSessionRuns(ctx context.Context, orgID, sessionID string) {
	if d == nil {
		return
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if idx := strings.Index(sessionID, "-bg-task-"); idx > 0 {
		sessionID = sessionID[:idx]
	}
	if orgID == "" || sessionID == "" {
		return
	}
	runs, err := d.AllSessionRunsForOrg(ctx, orgID, sessionID)
	if err != nil || len(runs) == 0 {
		return
	}
	grouped := GroupRunsIntoSessions(runs)
	if len(grouped) == 0 {
		return
	}
	sg := grouped[0]
	for _, g := range grouped {
		if g.SessionID == sessionID {
			sg = g
			break
		}
	}
	vis := sg.Visibility
	if !contract.ValidVisibility(vis) {
		vis = contract.VisPrivate
	}
	disc := contract.ClampDiscoverability(vis, sg.Discoverability)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	nowUnix := now.UnixNano()
	_ = d.execOrg(ctx, orgID, `
		UPDATE plugin_techradar_sweeps
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, nowStr, nowUnix, orgID, sessionID,
	)
	_ = d.execOrg(ctx, orgID, `
		UPDATE plugin_techradar_blips
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND last_session_id = ? AND session_count <= 1 AND access_set = 0`,
		vis, disc, nowStr, nowUnix, orgID, sessionID,
	)
}

// TechRadarStatusMap returns session_id -> TechRadarSweep summary for a batch of session IDs in p.OrgID.
func (d *DB) TechRadarStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]TechRadarSweep {
	out := map[string]TechRadarSweep{}
	if d == nil || p.OrgID == "" || len(sessionIDs) == 0 {
		return out
	}
	dedup := make([]string, 0, len(sessionIDs))
	seen := map[string]bool{}
	for _, id := range sessionIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			dedup = append(dedup, id)
		}
	}
	if len(dedup) == 0 {
		return out
	}
	inClause, inArgs := buildInClause(p.OrgID, dedup)
	_ = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, session_id, session_revision, status, owner_email, visibility, discoverability, blips_created, blips_moved, blips_updated, migrations_count
			FROM plugin_techradar_sweeps
			WHERE org_id = ? AND session_id IN (`+inClause+`)`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc TechRadarSweep
			if err := rows.Scan(
				&doc.OrgID, &doc.SessionID, &doc.SessionRevision, &doc.Status,
				&doc.OwnerEmail, &doc.Visibility, &doc.Discoverability,
				&doc.BlipsCreated, &doc.BlipsMoved, &doc.BlipsUpdated, &doc.MigrationsCount,
			); err != nil {
				return err
			}
			if d.canViewLoreItem(ctx, p, doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}
