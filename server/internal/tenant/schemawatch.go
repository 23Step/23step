package tenant

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	PluginSchemaWatch = "schemawatch"

	SchemaWatchStatusQueued     = "queued"
	SchemaWatchStatusProcessing = "processing"
	SchemaWatchStatusReady      = "ready"
	SchemaWatchStatusFailed     = "failed"
)

// SchemaWatchDocument represents a persisted SchemaWatch contract, API, and database
// migration compatibility check for one completed coding session.
type SchemaWatchDocument struct {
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
	GitRepo         string `json:"git_repo,omitempty"`
	GitBranch       string `json:"git_branch,omitempty"`
	Harness         string `json:"harness,omitempty"`
	ModelName       string `json:"model_name,omitempty"`
	RunCount        int    `json:"run_count"`
	StepCount       int    `json:"step_count"`
	ScreenshotCount int    `json:"screenshot_count"`
	Score           int    `json:"score"`
	BreakingCount   int    `json:"breaking_count"`
	MigrationCount  int    `json:"migration_count"`
	DriftCount      int    `json:"drift_count"`
	Verdict         string `json:"verdict"`
	SurfacesJSON    string `json:"surfaces_json"`
	TLDR            string `json:"tldr"`
	MermaidDiagram  string `json:"mermaid_diagram"`
	SectionsJSON    string `json:"sections_json"`
	Markdown        string `json:"markdown"`
	UpgradeNotes    string `json:"upgrade_notes"`
	VertexModel     string `json:"-"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	ErrorMessage    string `json:"error_message,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedUnix     int64  `json:"updated_unix"`
}

// SchemaWatchFilter controls listing SchemaWatch contract checks within an org.
type SchemaWatchFilter struct {
	View            string // mine, squad, team, org, shared
	Query           string
	Status          string
	Verdict         string
	Repo            string
	Visibility      string
	Discoverability string
	Author          string
	Limit           int
	SummaryOnly     bool
}

const schemaWatchDocCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, breaking_count, migration_count, drift_count, verdict, surfaces_json, tldr, mermaid_diagram, sections_json, markdown, upgrade_notes, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const schemaWatchDocSummaryCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, breaking_count, migration_count, drift_count, verdict, surfaces_json, tldr, '', '{}', '', '', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanSchemaWatchDoc(scanner interface{ Scan(...any) error }) (SchemaWatchDocument, error) {
	var doc SchemaWatchDocument
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount,
		&doc.Score, &doc.BreakingCount, &doc.MigrationCount, &doc.DriftCount,
		&doc.Verdict, &doc.SurfacesJSON, &doc.TLDR, &doc.MermaidDiagram,
		&doc.SectionsJSON, &doc.Markdown, &doc.UpgradeNotes, &doc.VertexModel,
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

// UpsertSchemaWatchDocument inserts or updates a SchemaWatch plugin document for (org_id, session_id).
func (d *DB) UpsertSchemaWatchDocument(ctx context.Context, doc SchemaWatchDocument) error {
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
	if doc.Score < 0 {
		doc.Score = 0
	} else if doc.Score > 100 {
		doc.Score = 100
	}
	if !contract.ValidVisibility(doc.Visibility) {
		doc.Visibility = contract.VisPrivate
	}
	doc.Discoverability = contract.ClampDiscoverability(doc.Visibility, doc.Discoverability)
	if doc.ShareID == "" {
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, PluginSchemaWatch, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if doc.SurfacesJSON == "" {
		doc.SurfacesJSON = "[]"
	}
	if doc.SectionsJSON == "" {
		doc.SectionsJSON = "{}"
	}

	return d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_schemawatch_documents (
			org_id, session_id, share_id, session_revision, status, title, owner_email,
			visibility, discoverability, access_set, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, score, breaking_count, migration_count, drift_count,
			verdict, surfaces_json, tldr, mermaid_diagram, sections_json, markdown, upgrade_notes,
			vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_schemawatch_documents.share_id <> '' THEN plugin_schemawatch_documents.share_id ELSE excluded.share_id END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_schemawatch_documents.title END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_schemawatch_documents.owner_email END,
			visibility = CASE WHEN plugin_schemawatch_documents.access_set = 1 THEN plugin_schemawatch_documents.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_schemawatch_documents.access_set = 1 THEN plugin_schemawatch_documents.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_schemawatch_documents.access_set = 1 THEN 1 ELSE excluded.access_set END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_schemawatch_documents.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_schemawatch_documents.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_schemawatch_documents.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_schemawatch_documents.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_schemawatch_documents.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_schemawatch_documents.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_schemawatch_documents.screenshot_count END,
			score = CASE WHEN excluded.status = 'ready' THEN excluded.score ELSE plugin_schemawatch_documents.score END,
			breaking_count = CASE WHEN excluded.status = 'ready' THEN excluded.breaking_count ELSE plugin_schemawatch_documents.breaking_count END,
			migration_count = CASE WHEN excluded.status = 'ready' THEN excluded.migration_count ELSE plugin_schemawatch_documents.migration_count END,
			drift_count = CASE WHEN excluded.status = 'ready' THEN excluded.drift_count ELSE plugin_schemawatch_documents.drift_count END,
			verdict = CASE WHEN excluded.verdict <> '' THEN excluded.verdict ELSE plugin_schemawatch_documents.verdict END,
			surfaces_json = CASE WHEN excluded.surfaces_json <> '[]' THEN excluded.surfaces_json ELSE plugin_schemawatch_documents.surfaces_json END,
			tldr = CASE WHEN excluded.tldr <> '' THEN excluded.tldr ELSE plugin_schemawatch_documents.tldr END,
			mermaid_diagram = CASE WHEN excluded.mermaid_diagram <> '' THEN excluded.mermaid_diagram ELSE plugin_schemawatch_documents.mermaid_diagram END,
			sections_json = CASE WHEN excluded.sections_json <> '{}' THEN excluded.sections_json ELSE plugin_schemawatch_documents.sections_json END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_schemawatch_documents.markdown END,
			upgrade_notes = CASE WHEN excluded.upgrade_notes <> '' THEN excluded.upgrade_notes ELSE plugin_schemawatch_documents.upgrade_notes END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_schemawatch_documents.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_schemawatch_documents.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_schemawatch_documents.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.OwnerEmail,
		doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.Score, doc.BreakingCount, doc.MigrationCount, doc.DriftCount,
		doc.Verdict, doc.SurfacesJSON, doc.TLDR, doc.MermaidDiagram, doc.SectionsJSON, doc.Markdown, doc.UpgradeNotes,
		doc.VertexModel, doc.InputTokens, doc.OutputTokens, doc.ErrorMessage, doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

// SyncSchemaWatchFromSessionRuns keeps a SchemaWatch report's visibility and discoverability
// synchronized with its underlying session runs until the report's own sharing controls
// are explicitly customized (access_set = 1).
func (d *DB) SyncSchemaWatchFromSessionRuns(ctx context.Context, orgID, sessionID string) {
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
	_ = d.execOrg(ctx, orgID, `
		UPDATE plugin_schemawatch_documents
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, now.Format(time.RFC3339Nano), now.UnixNano(), orgID, sessionID,
	)
}

// SetSchemaWatchAccess updates visibility and/or discoverability on a SchemaWatch check.
func (d *DB) SetSchemaWatchAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (SchemaWatchDocument, error) {
	var zero SchemaWatchDocument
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

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+schemaWatchDocCols+` FROM plugin_schemawatch_documents WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanSchemaWatchDoc(row)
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
		UPDATE plugin_schemawatch_documents
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "schemawatch_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

func (d *DB) canViewSchemaWatchDoc(ctx context.Context, p Principal, doc SchemaWatchDocument) bool {
	if doc.Visibility == contract.VisPublic {
		return true
	}
	if p.OrgID == "" || p.OrgID != doc.OrgID {
		return false
	}
	synth := RunMeta{
		OrgID:           doc.OrgID,
		OwnerEmail:      doc.OwnerEmail,
		Visibility:      doc.Visibility,
		Discoverability: doc.Discoverability,
	}
	return d.CanViewPromptChain(ctx, p, synth)
}

func (d *DB) canListSchemaWatchDocInFeed(ctx context.Context, p Principal, doc SchemaWatchDocument, view string) bool {
	if !d.canViewSchemaWatchDoc(ctx, p, doc) {
		return false
	}
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	switch view {
	case "squad":
		if doc.Discoverability != DiscSquad {
			return false
		}
		return caller != "" && d.SharesSquad(ctx, doc.OrgID, caller, doc.OwnerEmail)
	case "team":
		if doc.Discoverability != DiscTeam {
			return false
		}
		return caller != "" && d.SharesTeam(ctx, doc.OrgID, caller, doc.OwnerEmail)
	case "org":
		return doc.Discoverability == DiscOrg
	case "shared":
		return doc.Discoverability != DiscHidden
	default: // "mine"
		if caller == "" {
			return p.KeyID != "" && !p.Session
		}
		return strings.EqualFold(caller, doc.OwnerEmail)
	}
}

// SchemaWatchDocExistsInOrg reports whether a SchemaWatch check exists in orgID regardless of caller visibility.
func (d *DB) SchemaWatchDocExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_schemawatch_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetSchemaWatchDocument loads one SchemaWatch document (by session_id or share_id) if caller p may view it.
func (d *DB) GetSchemaWatchDocument(ctx context.Context, p Principal, idOrShareID string) (SchemaWatchDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return SchemaWatchDocument{}, ErrNotFound
	}
	var doc SchemaWatchDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+schemaWatchDocCols+`
			FROM plugin_schemawatch_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanSchemaWatchDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return SchemaWatchDocument{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_schemawatch_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewSchemaWatchDoc(ctx, p, doc) {
		return SchemaWatchDocument{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicSchemaWatchDocument resolves a publicly shared SchemaWatch report (visibility == 'public')
// across organizations by session_id or share_id.
func (d *DB) GetPublicSchemaWatchDocument(ctx context.Context, idOrShareID string) (SchemaWatchDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return SchemaWatchDocument{}, ErrNotFound
	}
	var doc SchemaWatchDocument
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+schemaWatchDocCols+`
			FROM plugin_schemawatch_documents
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanSchemaWatchDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return SchemaWatchDocument{}, err
	}
	return doc, nil
}

// ListSchemaWatchDocuments lists visible SchemaWatch contract checks for caller p matching f.
func (d *DB) ListSchemaWatchDocuments(ctx context.Context, p Principal, f SchemaWatchFilter) ([]SchemaWatchDocument, error) {
	if p.OrgID == "" {
		return nil, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	view := f.View
	if view == "" {
		view = "mine"
	}
	cols := schemaWatchDocCols
	if f.SummaryOnly {
		cols = schemaWatchDocSummaryCols
	}
	var raw []SchemaWatchDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_schemawatch_documents WHERE org_id = ?`
		args := []any{p.OrgID}
		vsql, vargs := appendPluginFeedViewSQL(view, p, args)
		q += vsql
		args = vargs
		if st := strings.ToLower(strings.TrimSpace(f.Status)); st != "" {
			q += ` AND status = ?`
			args = append(args, st)
		}
		if vd := strings.TrimSpace(f.Verdict); vd != "" {
			q += ` AND lower(verdict) = ?`
			args = append(args, strings.ToLower(vd))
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
		if repo := strings.TrimSpace(f.Repo); repo != "" {
			q += ` AND lower(git_repo) = ?`
			args = append(args, strings.ToLower(repo))
		}
		if kw := strings.TrimSpace(f.Query); kw != "" {
			like := "%" + strings.ToLower(kw) + "%"
			q += ` AND (lower(title) LIKE ? OR lower(tldr) LIKE ? OR lower(verdict) LIKE ? OR lower(markdown) LIKE ? OR lower(upgrade_notes) LIKE ? OR lower(git_repo) LIKE ? OR lower(session_id) LIKE ?)`
			args = append(args, like, like, like, like, like, like, like)
		}
		q += ` ORDER BY updated_unix DESC, session_id DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanSchemaWatchDoc(rows)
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
	out := make([]SchemaWatchDocument, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListSessionDoc(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view, false) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_schemawatch_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// SchemaWatchStatusMap returns session_id -> SchemaWatchDocument summary (status, revision, score, breaking_count, verdict)
// for a batch of session IDs in p.OrgID so /app/sessions and /app/runs can show inline SchemaWatch badges.
func (d *DB) SchemaWatchStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]SchemaWatchDocument {
	out := map[string]SchemaWatchDocument{}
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
			SELECT org_id, session_id, session_revision, status, owner_email, visibility, discoverability, score, breaking_count, migration_count, drift_count, verdict
			FROM plugin_schemawatch_documents
			WHERE org_id = ? AND session_id IN (`+inClause+`)`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc SchemaWatchDocument
			if err := rows.Scan(&doc.OrgID, &doc.SessionID, &doc.SessionRevision, &doc.Status, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.Score, &doc.BreakingCount, &doc.MigrationCount, &doc.DriftCount, &doc.Verdict); err != nil {
				return err
			}
			if d.canViewSchemaWatchDoc(ctx, p, doc) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}

// ListRecentSchemaWatchActivity returns SchemaWatch checks updated since sinceUnixNano in p.OrgID.
func (d *DB) ListRecentSchemaWatchActivity(ctx context.Context, p Principal, sinceUnixNano int64, limit int) ([]SchemaWatchDocument, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []SchemaWatchDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+schemaWatchDocCols+`
			FROM plugin_schemawatch_documents
			WHERE org_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanSchemaWatchDoc(rows)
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
	out := make([]SchemaWatchDocument, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewSchemaWatchDoc(ctx, p, doc) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
