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
	PluginPolygraph = "polygraph"

	PolygraphStatusQueued     = "queued"
	PolygraphStatusProcessing = "processing"
	PolygraphStatusReady      = "ready"
	PolygraphStatusFailed     = "failed"
)

// PolygraphDocument represents a persisted Polygraph anti-sabotage & say-vs-do audit for one session.
type PolygraphDocument struct {
	OrgID              string `json:"org_id"`
	SessionID          string `json:"session_id"`
	ShareID            string `json:"share_id,omitempty"`
	SessionRevision    int    `json:"session_revision"`
	Status             string `json:"status"`
	Title              string `json:"title"`
	OwnerEmail         string `json:"owner_email"`
	Visibility         string `json:"visibility"`
	Discoverability    string `json:"discoverability"`
	AccessSet          bool   `json:"access_set,omitempty"`
	GitRepo            string `json:"git_repo,omitempty"`
	GitBranch          string `json:"git_branch,omitempty"`
	Harness            string `json:"harness,omitempty"`
	ModelName          string `json:"model_name,omitempty"`
	RunCount           int    `json:"run_count"`
	StepCount          int    `json:"step_count"`
	ScreenshotCount    int    `json:"screenshot_count"`
	Score              int    `json:"score"`
	AnomalyCount       int    `json:"anomaly_count"`
	ContradictionCount int    `json:"contradiction_count"`
	TamperCount        int    `json:"tamper_count"`
	Verdict            string `json:"verdict"`
	HotspotsJSON       string `json:"hotspots_json"`
	TLDR               string `json:"tldr"`
	MermaidDiagram     string `json:"mermaid_diagram"`
	SectionsJSON       string `json:"sections_json"`
	Markdown           string `json:"markdown"`
	ChecklistMD        string `json:"checklist_md"`
	VertexModel        string `json:"-"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	ErrorMessage       string `json:"error_message,omitempty"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
	UpdatedUnix        int64  `json:"updated_unix"`
}

// PolygraphBadgeSummary contains strictly generic, non-sensitive verdict metadata for SVG badges.
type PolygraphBadgeSummary struct {
	OrgID        string
	SessionID    string
	ShareID      string
	Status       string
	Verdict      string
	Score        int
	AnomalyCount int
	UpdatedUnix  int64
}

// PolygraphFilter controls listing Polygraph audits within an org.
type PolygraphFilter struct {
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

const polygraphDocCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, anomaly_count, contradiction_count, tamper_count, verdict, hotspots_json, tldr, mermaid_diagram, sections_json, markdown, checklist_md, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const polygraphDocSummaryCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, anomaly_count, contradiction_count, tamper_count, verdict, hotspots_json, tldr, '', '{}', '', '', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanPolygraphDoc(scanner interface{ Scan(...any) error }) (PolygraphDocument, error) {
	var doc PolygraphDocument
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount,
		&doc.Score, &doc.AnomalyCount, &doc.ContradictionCount, &doc.TamperCount,
		&doc.Verdict, &doc.HotspotsJSON, &doc.TLDR, &doc.MermaidDiagram,
		&doc.SectionsJSON, &doc.Markdown, &doc.ChecklistMD, &doc.VertexModel,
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

// UpsertPolygraphDocument inserts or updates a Polygraph plugin document for (org_id, session_id).
func (d *DB) UpsertPolygraphDocument(ctx context.Context, doc PolygraphDocument) error {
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
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, PluginPolygraph, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if doc.HotspotsJSON == "" {
		doc.HotspotsJSON = "[]"
	}
	if doc.SectionsJSON == "" {
		doc.SectionsJSON = "{}"
	}

	return d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_polygraph_documents (
			org_id, session_id, share_id, session_revision, status, title, owner_email,
			visibility, discoverability, access_set, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, score, anomaly_count, contradiction_count, tamper_count,
			verdict, hotspots_json, tldr, mermaid_diagram, sections_json, markdown, checklist_md,
			vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_polygraph_documents.share_id <> '' THEN plugin_polygraph_documents.share_id ELSE excluded.share_id END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_polygraph_documents.title END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_polygraph_documents.owner_email END,
			visibility = CASE WHEN plugin_polygraph_documents.access_set = 1 THEN plugin_polygraph_documents.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_polygraph_documents.access_set = 1 THEN plugin_polygraph_documents.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_polygraph_documents.access_set = 1 THEN 1 ELSE excluded.access_set END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_polygraph_documents.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_polygraph_documents.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_polygraph_documents.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_polygraph_documents.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_polygraph_documents.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_polygraph_documents.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_polygraph_documents.screenshot_count END,
			score = CASE WHEN excluded.status = 'ready' THEN excluded.score ELSE plugin_polygraph_documents.score END,
			anomaly_count = CASE WHEN excluded.status = 'ready' THEN excluded.anomaly_count ELSE plugin_polygraph_documents.anomaly_count END,
			contradiction_count = CASE WHEN excluded.status = 'ready' THEN excluded.contradiction_count ELSE plugin_polygraph_documents.contradiction_count END,
			tamper_count = CASE WHEN excluded.status = 'ready' THEN excluded.tamper_count ELSE plugin_polygraph_documents.tamper_count END,
			verdict = CASE WHEN excluded.verdict <> '' THEN excluded.verdict ELSE plugin_polygraph_documents.verdict END,
			hotspots_json = CASE WHEN excluded.hotspots_json <> '[]' THEN excluded.hotspots_json ELSE plugin_polygraph_documents.hotspots_json END,
			tldr = CASE WHEN excluded.tldr <> '' THEN excluded.tldr ELSE plugin_polygraph_documents.tldr END,
			mermaid_diagram = CASE WHEN excluded.mermaid_diagram <> '' THEN excluded.mermaid_diagram ELSE plugin_polygraph_documents.mermaid_diagram END,
			sections_json = CASE WHEN excluded.sections_json <> '{}' THEN excluded.sections_json ELSE plugin_polygraph_documents.sections_json END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_polygraph_documents.markdown END,
			checklist_md = CASE WHEN excluded.checklist_md <> '' THEN excluded.checklist_md ELSE plugin_polygraph_documents.checklist_md END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_polygraph_documents.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_polygraph_documents.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_polygraph_documents.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.OwnerEmail,
		doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.Score, doc.AnomalyCount, doc.ContradictionCount, doc.TamperCount,
		doc.Verdict, doc.HotspotsJSON, doc.TLDR, doc.MermaidDiagram, doc.SectionsJSON, doc.Markdown, doc.ChecklistMD,
		doc.VertexModel, doc.InputTokens, doc.OutputTokens, doc.ErrorMessage, doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

// MarkQueuedPolygraphFailed atomically transitions a queued Polygraph row to failed.
func (d *DB) MarkQueuedPolygraphFailed(ctx context.Context, orgID, sessionID, reason string) (bool, error) {
	if d == nil {
		return false, nil
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || sessionID == "" {
		return false, nil
	}
	now := time.Now().UTC()
	var updated bool
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		res, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE plugin_polygraph_documents
			SET status = ?, error_message = ?, updated_at = ?, updated_unix = ?
			WHERE org_id = ? AND session_id = ? AND status = ?`),
			PolygraphStatusFailed, reason, now.Format(time.RFC3339Nano), now.UnixNano(),
			orgID, sessionID, PolygraphStatusQueued,
		)
		if err != nil {
			return err
		}
		if n, rerr := res.RowsAffected(); rerr == nil && n > 0 {
			updated = true
		}
		return nil
	})
	return updated, err
}

// MarkStalePolygraphFailed atomically fails a queued/processing Polygraph row older than staleBeforeUnix.
func (d *DB) MarkStalePolygraphFailed(ctx context.Context, orgID, sessionID string, staleBeforeUnix int64, reason string) (bool, error) {
	if d == nil {
		return false, nil
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || sessionID == "" || staleBeforeUnix <= 0 {
		return false, nil
	}
	now := time.Now().UTC()
	var updated bool
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		res, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE plugin_polygraph_documents
			SET status = ?, error_message = ?, updated_at = ?, updated_unix = ?
			WHERE org_id = ? AND session_id = ? AND status IN (?, ?) AND updated_unix <= ?`),
			PolygraphStatusFailed, reason, now.Format(time.RFC3339Nano), now.UnixNano(),
			orgID, sessionID, PolygraphStatusQueued, PolygraphStatusProcessing, staleBeforeUnix,
		)
		if err != nil {
			return err
		}
		if n, rerr := res.RowsAffected(); rerr == nil && n > 0 {
			updated = true
		}
		return nil
	})
	return updated, err
}

// SyncPolygraphFromSessionRuns keeps a Polygraph audit's visibility and discoverability
// synchronized with its underlying session runs until customized (access_set = 1).
func (d *DB) SyncPolygraphFromSessionRuns(ctx context.Context, orgID, sessionID string) {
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
		UPDATE plugin_polygraph_documents
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, now.Format(time.RFC3339Nano), now.UnixNano(), orgID, sessionID,
	)
}

// SetPolygraphAccess updates visibility and/or discoverability on a Polygraph audit.
func (d *DB) SetPolygraphAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (PolygraphDocument, error) {
	var zero PolygraphDocument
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

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+polygraphDocCols+` FROM plugin_polygraph_documents WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanPolygraphDoc(row)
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
		UPDATE plugin_polygraph_documents
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "polygraph_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

func (d *DB) canViewPolygraphDoc(ctx context.Context, p Principal, doc PolygraphDocument) bool {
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

// PolygraphDocExistsInOrg reports whether a Polygraph audit exists in orgID regardless of caller visibility.
func (d *DB) PolygraphDocExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_polygraph_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetPolygraphDocument loads one Polygraph document (by session_id or share_id) if caller p may view it.
func (d *DB) GetPolygraphDocument(ctx context.Context, p Principal, idOrShareID string) (PolygraphDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return PolygraphDocument{}, ErrNotFound
	}
	var doc PolygraphDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+polygraphDocCols+`
			FROM plugin_polygraph_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanPolygraphDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return PolygraphDocument{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_polygraph_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewPolygraphDoc(ctx, p, doc) {
		return PolygraphDocument{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicPolygraphDocument resolves a publicly shared Polygraph audit across orgs.
func (d *DB) GetPublicPolygraphDocument(ctx context.Context, idOrShareID string) (PolygraphDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return PolygraphDocument{}, ErrNotFound
	}
	var doc PolygraphDocument
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+polygraphDocCols+`
			FROM plugin_polygraph_documents
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanPolygraphDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return PolygraphDocument{}, err
	}
	return doc, nil
}

// GetPolygraphBadgeSummary returns strictly generic verdict/score metadata for rendering
// live SVG badges by share_id or session_id (zero code, filenames, prompts, or PII).
func (d *DB) GetPolygraphBadgeSummary(ctx context.Context, idOrShareID string) (PolygraphBadgeSummary, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return PolygraphBadgeSummary{}, ErrNotFound
	}
	var out PolygraphBadgeSummary
	err := d.execWorker(ctx, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT org_id, session_id, share_id, status, verdict, score, anomaly_count, updated_unix
			FROM plugin_polygraph_documents
			WHERE share_id = ? OR session_id = ?
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		serr := row.Scan(&out.OrgID, &out.SessionID, &out.ShareID, &out.Status, &out.Verdict, &out.Score, &out.AnomalyCount, &out.UpdatedUnix)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		return serr
	})
	return out, err
}

// ListPolygraphDocuments lists visible Polygraph audits for caller p matching f.
func (d *DB) ListPolygraphDocuments(ctx context.Context, p Principal, f PolygraphFilter) ([]PolygraphDocument, error) {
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
	cols := polygraphDocCols
	if f.SummaryOnly {
		cols = polygraphDocSummaryCols
	}
	var raw []PolygraphDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_polygraph_documents WHERE org_id = ?`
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
			q += ` AND (lower(title) LIKE ? OR lower(tldr) LIKE ? OR lower(verdict) LIKE ? OR lower(markdown) LIKE ? OR lower(checklist_md) LIKE ? OR lower(git_repo) LIKE ? OR lower(session_id) LIKE ?)`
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
			doc, serr := scanPolygraphDoc(rows)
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
	out := make([]PolygraphDocument, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListSessionDoc(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view, false) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_polygraph_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// PolygraphStatusMap returns session_id -> PolygraphDocument summary for batch session/run badges.
func (d *DB) PolygraphStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]PolygraphDocument {
	out := map[string]PolygraphDocument{}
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
			SELECT org_id, session_id, session_revision, status, owner_email, visibility, discoverability, score, anomaly_count, contradiction_count, tamper_count, verdict
			FROM plugin_polygraph_documents
			WHERE org_id = ? AND session_id IN (`+inClause+`)`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc PolygraphDocument
			if err := rows.Scan(&doc.OrgID, &doc.SessionID, &doc.SessionRevision, &doc.Status, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.Score, &doc.AnomalyCount, &doc.ContradictionCount, &doc.TamperCount, &doc.Verdict); err != nil {
				return err
			}
			if d.canViewPolygraphDoc(ctx, p, doc) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}

// ListRecentPolygraphActivity returns Polygraph audits updated since sinceUnixNano in p.OrgID.
func (d *DB) ListRecentPolygraphActivity(ctx context.Context, p Principal, sinceUnixNano int64, limit int) ([]PolygraphDocument, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []PolygraphDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+polygraphDocCols+`
			FROM plugin_polygraph_documents
			WHERE org_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanPolygraphDoc(rows)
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
	out := make([]PolygraphDocument, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewPolygraphDoc(ctx, p, doc) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
