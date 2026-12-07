package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	SkilledStatusQueued     = "queued"
	SkilledStatusProcessing = "processing"
	SkilledStatusReady      = "ready"
	SkilledStatusFailed     = "failed"
)

// SkilledDocument represents a persisted reusable skill distilled on demand from
// one or multiple 23step coding sessions.
type SkilledDocument struct {
	OrgID                string   `json:"org_id"`
	SessionID            string   `json:"session_id"`
	ShareID              string   `json:"share_id,omitempty"`
	SourceSessionIDsJSON string   `json:"source_session_ids_json,omitempty"`
	SourceSessionIDs     []string `json:"source_session_ids,omitempty"`
	SourceSessionCount   int      `json:"source_session_count"`
	SessionRevision      int      `json:"session_revision"`
	Status               string   `json:"status"`
	SkillName            string   `json:"skill_name"`
	Title                string   `json:"title"`
	Description          string   `json:"description"`
	RecommendedScope     string   `json:"recommended_scope"`
	CustomFocus          string   `json:"custom_focus,omitempty"`
	OwnerEmail           string   `json:"owner_email"`
	Visibility           string   `json:"visibility"`
	Discoverability      string   `json:"discoverability"`
	AccessSet            bool     `json:"access_set,omitempty"`
	GitRepo              string   `json:"git_repo,omitempty"`
	GitBranch            string   `json:"git_branch,omitempty"`
	Harness              string   `json:"harness,omitempty"`
	ModelName            string   `json:"model_name,omitempty"`
	RunCount             int      `json:"run_count"`
	StepCount            int      `json:"step_count"`
	QualityScore         int      `json:"quality_score"`
	SkillStepCount       int      `json:"skill_step_count"`
	GuardrailCount       int      `json:"guardrail_count"`
	Verdict              string   `json:"verdict"`
	Summary              string   `json:"summary"`
	SectionsJSON         string   `json:"sections_json"`
	Markdown             string   `json:"markdown"`
	VertexModel          string   `json:"-"`
	InputTokens          int64    `json:"input_tokens"`
	OutputTokens         int64    `json:"output_tokens"`
	ErrorMessage         string   `json:"error_message,omitempty"`
	CreatedAt            string   `json:"created_at"`
	UpdatedAt            string   `json:"updated_at"`
	UpdatedUnix          int64    `json:"updated_unix"`
}

// SkilledFilter controls listing Skilled documents within an org.
type SkilledFilter struct {
	View            string // mine, squad, team, org, shared, all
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

const skilledDocCols = `org_id, session_id, share_id, source_session_ids_json, source_session_count, session_revision, status, skill_name, title, description, recommended_scope, custom_focus, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, quality_score, skill_step_count, guardrail_count, verdict, summary, sections_json, markdown, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const skilledDocSummaryCols = `org_id, session_id, share_id, source_session_ids_json, source_session_count, session_revision, status, skill_name, title, description, recommended_scope, custom_focus, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, quality_score, skill_step_count, guardrail_count, verdict, summary, '{}', markdown, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func parseSourceSessionIDs(raw string, fallbackID string) []string {
	var parsed []string
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &parsed)
	}
	out := dedupTrimmedStrings(parsed)
	if len(out) == 0 && strings.TrimSpace(fallbackID) != "" && !strings.HasPrefix(strings.TrimSpace(fallbackID), "skill_") {
		out = []string{strings.TrimSpace(fallbackID)}
	}
	return out
}

func scanSkilledDoc(scanner interface{ Scan(...any) error }) (SkilledDocument, error) {
	var doc SkilledDocument
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SourceSessionIDsJSON, &doc.SourceSessionCount,
		&doc.SessionRevision, &doc.Status, &doc.SkillName, &doc.Title, &doc.Description,
		&doc.RecommendedScope, &doc.CustomFocus, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.QualityScore, &doc.SkillStepCount, &doc.GuardrailCount,
		&doc.Verdict, &doc.Summary, &doc.SectionsJSON, &doc.Markdown,
		&doc.VertexModel, &doc.InputTokens, &doc.OutputTokens, &doc.ErrorMessage,
		&doc.CreatedAt, &doc.UpdatedAt, &doc.UpdatedUnix,
	)
	doc.AccessSet = accessSetInt != 0
	if doc.Visibility == "" {
		doc.Visibility = contract.VisPrivate
	}
	if doc.Discoverability == "" {
		doc.Discoverability = contract.DiscHidden
	}
	if doc.RecommendedScope == "" {
		doc.RecommendedScope = "repository"
	}
	doc.SourceSessionIDs = parseSourceSessionIDs(doc.SourceSessionIDsJSON, doc.SessionID)
	if doc.SourceSessionCount < len(doc.SourceSessionIDs) {
		doc.SourceSessionCount = len(doc.SourceSessionIDs)
	}
	if doc.SourceSessionCount < 1 {
		doc.SourceSessionCount = 1
	}
	return doc, err
}

// UpsertSkilledDocument inserts or updates a Skilled document for (org_id, session_id).
func (d *DB) UpsertSkilledDocument(ctx context.Context, doc SkilledDocument) error {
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
	if doc.QualityScore < 0 {
		doc.QualityScore = 0
	} else if doc.QualityScore > 100 {
		doc.QualityScore = 100
	}
	if !contract.ValidVisibility(doc.Visibility) {
		doc.Visibility = contract.VisPrivate
	}
	doc.Discoverability = contract.ClampDiscoverability(doc.Visibility, doc.Discoverability)
	if doc.RecommendedScope == "" {
		doc.RecommendedScope = "repository"
	}

	sourceIDs := dedupTrimmedStrings(doc.SourceSessionIDs)
	if len(sourceIDs) == 0 && strings.TrimSpace(doc.SourceSessionIDsJSON) != "" {
		sourceIDs = parseSourceSessionIDs(doc.SourceSessionIDsJSON, doc.SessionID)
	}
	if len(sourceIDs) == 0 && !strings.HasPrefix(doc.SessionID, "skill_") {
		sourceIDs = []string{doc.SessionID}
	}
	if len(sourceIDs) > 0 {
		if raw, err := json.Marshal(sourceIDs); err == nil {
			doc.SourceSessionIDsJSON = string(raw)
		}
		doc.SourceSessionCount = len(sourceIDs)
	}
	if strings.TrimSpace(doc.SourceSessionIDsJSON) == "" {
		doc.SourceSessionIDsJSON = "[]"
	}
	if doc.SourceSessionCount < 1 {
		doc.SourceSessionCount = 1
	}

	if doc.ShareID == "" {
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, PluginSkilled, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if doc.SectionsJSON == "" {
		doc.SectionsJSON = "{}"
	}

	return d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_skilled_documents (
			org_id, session_id, share_id, source_session_ids_json, source_session_count,
			session_revision, status, skill_name, title, description, recommended_scope, custom_focus,
			owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name,
			run_count, step_count, quality_score, skill_step_count, guardrail_count,
			verdict, summary, sections_json, markdown,
			vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_skilled_documents.share_id <> '' THEN plugin_skilled_documents.share_id ELSE excluded.share_id END,
			source_session_ids_json = CASE WHEN excluded.source_session_ids_json <> '[]' THEN excluded.source_session_ids_json ELSE plugin_skilled_documents.source_session_ids_json END,
			source_session_count = CASE WHEN excluded.source_session_ids_json <> '[]' THEN excluded.source_session_count ELSE plugin_skilled_documents.source_session_count END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			skill_name = CASE WHEN excluded.skill_name <> '' THEN excluded.skill_name ELSE plugin_skilled_documents.skill_name END,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_skilled_documents.title END,
			description = CASE WHEN excluded.description <> '' THEN excluded.description ELSE plugin_skilled_documents.description END,
			recommended_scope = CASE WHEN excluded.recommended_scope <> '' THEN excluded.recommended_scope ELSE plugin_skilled_documents.recommended_scope END,
			custom_focus = CASE WHEN excluded.custom_focus <> '' THEN excluded.custom_focus ELSE plugin_skilled_documents.custom_focus END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_skilled_documents.owner_email END,
			visibility = CASE WHEN plugin_skilled_documents.access_set = 1 THEN plugin_skilled_documents.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_skilled_documents.access_set = 1 THEN plugin_skilled_documents.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_skilled_documents.access_set = 1 THEN 1 ELSE excluded.access_set END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_skilled_documents.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_skilled_documents.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_skilled_documents.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_skilled_documents.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_skilled_documents.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_skilled_documents.step_count END,
			quality_score = CASE WHEN excluded.status = 'ready' THEN excluded.quality_score ELSE plugin_skilled_documents.quality_score END,
			skill_step_count = CASE WHEN excluded.status = 'ready' THEN excluded.skill_step_count ELSE plugin_skilled_documents.skill_step_count END,
			guardrail_count = CASE WHEN excluded.status = 'ready' THEN excluded.guardrail_count ELSE plugin_skilled_documents.guardrail_count END,
			verdict = CASE WHEN excluded.verdict <> '' THEN excluded.verdict ELSE plugin_skilled_documents.verdict END,
			summary = CASE WHEN excluded.summary <> '' THEN excluded.summary ELSE plugin_skilled_documents.summary END,
			sections_json = CASE WHEN excluded.sections_json <> '{}' THEN excluded.sections_json ELSE plugin_skilled_documents.sections_json END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_skilled_documents.markdown END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_skilled_documents.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_skilled_documents.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_skilled_documents.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SourceSessionIDsJSON, doc.SourceSessionCount,
		doc.SessionRevision, doc.Status, doc.SkillName, doc.Title, doc.Description, doc.RecommendedScope, doc.CustomFocus,
		doc.OwnerEmail, doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.QualityScore, doc.SkillStepCount, doc.GuardrailCount,
		doc.Verdict, doc.Summary, doc.SectionsJSON, doc.Markdown,
		doc.VertexModel, doc.InputTokens, doc.OutputTokens, doc.ErrorMessage, doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

// SyncSkilledFromSessionRuns keeps a single-session Skilled document's visibility and
// discoverability synchronized with its underlying session runs until customized explicitly.
func (d *DB) SyncSkilledFromSessionRuns(ctx context.Context, orgID, sessionID string) {
	if d == nil {
		return
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if idx := strings.Index(sessionID, "-bg-task-"); idx > 0 {
		sessionID = sessionID[:idx]
	}
	if orgID == "" || sessionID == "" || strings.HasPrefix(sessionID, "skill_") {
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
		UPDATE plugin_skilled_documents
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND source_session_count <= 1 AND access_set = 0`,
		vis, disc, now.Format(time.RFC3339Nano), now.UnixNano(), orgID, sessionID,
	)
}

// SetSkilledAccess updates visibility and/or discoverability on a Skilled document.
func (d *DB) SetSkilledAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (SkilledDocument, error) {
	var zero SkilledDocument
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

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+skilledDocCols+` FROM plugin_skilled_documents WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanSkilledDoc(row)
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
		UPDATE plugin_skilled_documents
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "skilled_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

// DeleteSkilledDocument removes a Skilled document if caller p owns it or manages p.OrgID.
func (d *DB) DeleteSkilledDocument(ctx context.Context, p Principal, idOrShareID string) error {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return ErrNotFound
	}
	doc, err := d.GetSkilledDocument(ctx, p, idOrShareID)
	if err != nil {
		return err
	}
	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := p.KeyID != "" && !p.Session && callerEmail == ""
	if !isOrgKey {
		if callerEmail == "" || (!strings.EqualFold(callerEmail, doc.OwnerEmail) && !d.CanManageOrg(ctx, p.OrgID, callerEmail)) {
			return ErrForbidden
		}
	}
	if err := d.execOrg(ctx, p.OrgID, `DELETE FROM plugin_skilled_documents WHERE org_id = ? AND session_id = ?`, p.OrgID, doc.SessionID); err != nil {
		return err
	}
	_ = d.Audit(ctx, p, "skilled_delete", doc.SessionID, doc.SkillName, 0)
	return nil
}

func (d *DB) canViewSkilledDoc(ctx context.Context, p Principal, doc SkilledDocument) bool {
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

// SkilledDocExistsInOrg reports whether a Skilled document exists in orgID regardless of caller visibility.
func (d *DB) SkilledDocExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_skilled_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetSkilledDocument loads one Skilled document (by session_id/doc_id or share_id) if caller p may view it.
func (d *DB) GetSkilledDocument(ctx context.Context, p Principal, idOrShareID string) (SkilledDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return SkilledDocument{}, ErrNotFound
	}
	var doc SkilledDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+skilledDocCols+`
			FROM plugin_skilled_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanSkilledDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return SkilledDocument{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_skilled_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewSkilledDoc(ctx, p, doc) {
		return SkilledDocument{}, ErrForbidden
	}
	return doc, nil
}

// GetSkilledDocumentWorker loads one Skilled document inside a trusted background worker context.
func (d *DB) GetSkilledDocumentWorker(ctx context.Context, orgID, docID string) (SkilledDocument, error) {
	orgID = strings.TrimSpace(orgID)
	docID = strings.TrimSpace(docID)
	if orgID == "" || docID == "" {
		return SkilledDocument{}, ErrNotFound
	}
	var doc SkilledDocument
	err := d.execWorker(ctx, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+skilledDocCols+`
			FROM plugin_skilled_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, docID, docID)
		got, serr := scanSkilledDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	return doc, err
}

// GetPublicSkilledDocument resolves a publicly shared Skilled document across orgs.
func (d *DB) GetPublicSkilledDocument(ctx context.Context, idOrShareID string) (SkilledDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return SkilledDocument{}, ErrNotFound
	}
	var doc SkilledDocument
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+skilledDocCols+`
			FROM plugin_skilled_documents
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanSkilledDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return SkilledDocument{}, err
	}
	return doc, nil
}

// ListSkilledDocuments lists visible Skilled documents for caller p matching f.
func (d *DB) ListSkilledDocuments(ctx context.Context, p Principal, f SkilledFilter) ([]SkilledDocument, error) {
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
	cols := skilledDocCols
	if f.SummaryOnly {
		cols = skilledDocSummaryCols
	}
	var raw []SkilledDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_skilled_documents WHERE org_id = ?`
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
			q += ` AND (lower(skill_name) LIKE ? OR lower(title) LIKE ? OR lower(description) LIKE ? OR lower(summary) LIKE ? OR lower(verdict) LIKE ? OR lower(markdown) LIKE ? OR lower(git_repo) LIKE ? OR lower(session_id) LIKE ?)`
			args = append(args, like, like, like, like, like, like, like, like)
		}
		q += ` ORDER BY updated_unix DESC, session_id DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanSkilledDoc(rows)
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
	out := make([]SkilledDocument, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListSessionDoc(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view, false) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_skilled_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// SkilledStatusMap returns session_id -> SkilledDocument summary for a batch of session IDs in p.OrgID.
func (d *DB) SkilledStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]SkilledDocument {
	out := map[string]SkilledDocument{}
	if d == nil || p.OrgID == "" || len(sessionIDs) == 0 {
		return out
	}
	dedup := dedupTrimmedStrings(sessionIDs)
	if len(dedup) == 0 {
		return out
	}
	inClause, inArgs := buildInClause(p.OrgID, dedup)
	_ = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, session_id, session_revision, status, skill_name, owner_email, visibility, discoverability, quality_score, skill_step_count, verdict
			FROM plugin_skilled_documents
			WHERE org_id = ? AND session_id IN (`+inClause+`)`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc SkilledDocument
			if err := rows.Scan(&doc.OrgID, &doc.SessionID, &doc.SessionRevision, &doc.Status, &doc.SkillName, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.QualityScore, &doc.SkillStepCount, &doc.Verdict); err != nil {
				return err
			}
			if d.canViewSkilledDoc(ctx, p, doc) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}

// ListRecentSkilledActivity returns Skilled documents updated since sinceUnixNano in p.OrgID.
func (d *DB) ListRecentSkilledActivity(ctx context.Context, p Principal, sinceUnixNano int64, limit int) ([]SkilledDocument, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []SkilledDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+skilledDocCols+`
			FROM plugin_skilled_documents
			WHERE org_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanSkilledDoc(rows)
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
	out := make([]SkilledDocument, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewSkilledDoc(ctx, p, doc) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ListAccessibleCompletedSessionsForSkilled loads recent completed sessions accessible to caller p
// (caller's own sessions plus discoverable squad/team/org sessions p is permitted to view)
// for the multi-session Skill Builder picker on /app/marketplace/skilled.
func (d *DB) ListAccessibleCompletedSessionsForSkilled(ctx context.Context, p Principal, limit int) ([]SessionGroup, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 120 {
		limit = 60
	}
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := caller == "" && p.KeyID != "" && !p.Session
	if caller == "" && !isOrgKey {
		return nil, nil
	}
	q := `SELECT ` + marketplaceRunLightSelect + ` FROM runs WHERE runs.org_id = ?`
	args := []any{p.OrgID}
	if caller != "" {
		q += ` AND (lower(runs.owner_email) = ? OR runs.discoverability <> 'hidden')`
		args = append(args, caller)
	}
	q += ` AND (runs.finalized = 0 OR (runs.summary_synced = 1 AND (runs.frame_count > 0 OR runs.command_count > 0 OR runs.event_count > 0 OR runs.latest_description <> '')) OR (runs.summary_synced = 0 AND (EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id) OR EXISTS (SELECT 1 FROM commands cmd WHERE cmd.run_id = runs.id AND cmd.org_id = runs.org_id) OR EXISTS (SELECT 1 FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id))))`
	q += ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	args = append(args, limit*4)

	runs, err := d.queryMarketplaceRunsLight(ctx, p.OrgID, q, args...)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	acl := d.newFeedAccessChecker(ctx, p)
	visible := make([]RunMeta, 0, len(runs))
	for _, r := range runs {
		if acl.canListSessionDoc(r.OrgID, r.OwnerEmail, r.Visibility, r.Discoverability, "all", false) {
			visible = append(visible, r)
		}
	}
	if len(visible) > 0 {
		runIdx := make(map[string]int, len(visible))
		ph := make([]string, 0, len(visible))
		hArgs := make([]any, 0, len(visible)+1)
		hArgs = append(hArgs, p.OrgID)
		for i, r := range visible {
			runIdx[r.ID] = i
			ph = append(ph, "?")
			hArgs = append(hArgs, r.ID)
		}
		_ = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
			rows, qerr := qx.QueryContext(ctx, d.rebind(`
				SELECT run_id, harness, model
				FROM trace_events
				WHERE org_id = ? AND run_id IN (`+strings.Join(ph, ",")+`) AND (harness <> '' OR model <> '')
				ORDER BY ts_unix DESC`), hArgs...)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var rid, h, m string
				if serr := rows.Scan(&rid, &h, &m); serr != nil {
					continue
				}
				if idx, ok := runIdx[rid]; ok {
					if visible[idx].Harness == "" && strings.TrimSpace(h) != "" {
						visible[idx].Harness = strings.TrimSpace(h)
					}
					if visible[idx].Model == "" && strings.TrimSpace(m) != "" {
						visible[idx].Model = strings.TrimSpace(m)
					}
				}
			}
			return nil
		})
	}
	groups := GroupRunsIntoSessions(visible)
	out := make([]SessionGroup, 0, len(groups))
	for _, g := range groups {
		if g.Running {
			continue
		}
		out = append(out, g)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
