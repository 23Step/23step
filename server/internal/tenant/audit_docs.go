package tenant

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// AuditDocument represents a persisted Security (Aegis) or Compliance (Attest)
// session plugin report, including its 0-100 numeric score, verdict, framework
// coverage, baked PII-redacted frame manifest, and exportable attestation JSON.
type AuditDocument struct {
	OrgID              string `json:"org_id"`
	PluginID           string `json:"plugin_id"`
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
	Verdict            string `json:"verdict"`
	Summary            string `json:"summary"`
	FrameworksJSON     string `json:"frameworks_json"`
	SectionsJSON       string `json:"sections_json"`
	Markdown           string `json:"markdown"`
	AttestationJSON    string `json:"attestation_json"`
	RedactedFramesJSON string `json:"redacted_frames_json"`
	VertexModel        string `json:"-"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	ErrorMessage       string `json:"error_message,omitempty"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
	UpdatedUnix        int64  `json:"updated_unix"`
}

// AuditFilter controls listing Aegis or Attest audit documents within an org.
type AuditFilter struct {
	PluginID        string
	View            string // mine, squad, team, org, shared
	Query           string
	Status          string
	Repo            string
	Visibility      string
	Discoverability string
	Author          string
	Limit           int
	SummaryOnly     bool
}

func IsAuditPluginID(pluginID string) bool {
	switch strings.ToLower(strings.TrimSpace(pluginID)) {
	case PluginAegis, PluginAttest:
		return true
	default:
		return false
	}
}

const auditDocCols = `org_id, plugin_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, verdict, summary, frameworks_json, sections_json, markdown, attestation_json, redacted_frames_json, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const auditDocSummaryCols = `org_id, plugin_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, verdict, summary, frameworks_json, sections_json, '', '{}', '{}', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanAuditDoc(scanner interface{ Scan(...any) error }) (AuditDocument, error) {
	var doc AuditDocument
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.PluginID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount,
		&doc.Score, &doc.Verdict, &doc.Summary, &doc.FrameworksJSON,
		&doc.SectionsJSON, &doc.Markdown, &doc.AttestationJSON, &doc.RedactedFramesJSON,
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
	return doc, err
}

// UpsertAuditDocument inserts or updates an Aegis or Attest plugin document for (org_id, plugin_id, session_id).
func (d *DB) UpsertAuditDocument(ctx context.Context, doc AuditDocument) error {
	doc.OrgID = strings.TrimSpace(doc.OrgID)
	doc.PluginID = strings.ToLower(strings.TrimSpace(doc.PluginID))
	doc.SessionID = strings.TrimSpace(doc.SessionID)
	if doc.OrgID == "" || !IsAuditPluginID(doc.PluginID) || doc.SessionID == "" {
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
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, doc.PluginID, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if doc.FrameworksJSON == "" {
		doc.FrameworksJSON = "[]"
	}
	if doc.SectionsJSON == "" {
		doc.SectionsJSON = "{}"
	}
	if doc.AttestationJSON == "" {
		doc.AttestationJSON = "{}"
	}
	if doc.RedactedFramesJSON == "" {
		doc.RedactedFramesJSON = "{}"
	}

	return d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_audit_documents (
			org_id, plugin_id, session_id, share_id, session_revision, status, title, owner_email,
			visibility, discoverability, access_set, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, score, verdict, summary, frameworks_json,
			sections_json, markdown, attestation_json, redacted_frames_json, vertex_model,
			input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, plugin_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_audit_documents.share_id <> '' THEN plugin_audit_documents.share_id ELSE excluded.share_id END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_audit_documents.title END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_audit_documents.owner_email END,
			visibility = CASE WHEN plugin_audit_documents.access_set = 1 THEN plugin_audit_documents.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_audit_documents.access_set = 1 THEN plugin_audit_documents.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_audit_documents.access_set = 1 THEN 1 ELSE excluded.access_set END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_audit_documents.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_audit_documents.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_audit_documents.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_audit_documents.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_audit_documents.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_audit_documents.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_audit_documents.screenshot_count END,
			score = CASE WHEN excluded.status = 'ready' THEN excluded.score ELSE plugin_audit_documents.score END,
			verdict = CASE WHEN excluded.verdict <> '' THEN excluded.verdict ELSE plugin_audit_documents.verdict END,
			summary = CASE WHEN excluded.summary <> '' THEN excluded.summary ELSE plugin_audit_documents.summary END,
			frameworks_json = CASE WHEN excluded.frameworks_json <> '[]' THEN excluded.frameworks_json ELSE plugin_audit_documents.frameworks_json END,
			sections_json = CASE WHEN excluded.sections_json <> '{}' THEN excluded.sections_json ELSE plugin_audit_documents.sections_json END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_audit_documents.markdown END,
			attestation_json = CASE WHEN excluded.attestation_json <> '{}' THEN excluded.attestation_json ELSE plugin_audit_documents.attestation_json END,
			redacted_frames_json = CASE WHEN excluded.redacted_frames_json <> '{}' THEN excluded.redacted_frames_json ELSE plugin_audit_documents.redacted_frames_json END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_audit_documents.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_audit_documents.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_audit_documents.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.PluginID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.OwnerEmail,
		doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.Score, doc.Verdict, doc.Summary, doc.FrameworksJSON,
		doc.SectionsJSON, doc.Markdown, doc.AttestationJSON, doc.RedactedFramesJSON, doc.VertexModel,
		doc.InputTokens, doc.OutputTokens, doc.ErrorMessage, doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

// SyncAuditFromSessionRuns keeps Aegis and Attest documents' visibility/discoverability
// synchronized with the underlying session runs until explicitly customized (access_set = 1).
func (d *DB) SyncAuditFromSessionRuns(ctx context.Context, orgID, sessionID string) {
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
		UPDATE plugin_audit_documents
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, now.Format(time.RFC3339Nano), now.UnixNano(), orgID, sessionID,
	)
}

func (d *DB) canViewAuditDoc(ctx context.Context, p Principal, doc AuditDocument) bool {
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

func (d *DB) canListAuditDocInFeed(ctx context.Context, p Principal, doc AuditDocument, view string) bool {
	if !d.canViewAuditDoc(ctx, p, doc) {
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

// SetAuditAccess updates visibility and/or discoverability on an Aegis or Attest document.
func (d *DB) SetAuditAccess(ctx context.Context, p Principal, pluginID, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (AuditDocument, error) {
	var zero AuditDocument
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	idOrShareID = strings.TrimSpace(idOrShareID)
	if !IsAuditPluginID(pluginID) || idOrShareID == "" || p.OrgID == "" {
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

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+auditDocCols+` FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, pluginID, idOrShareID, idOrShareID)
	cur, serr := scanAuditDoc(row)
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
		UPDATE plugin_audit_documents
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND plugin_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, pluginID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, pluginID+"_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

// UpdateAuditRedactedFrames persists newly baked PII-redacted frame object keys on an audit document.
func (d *DB) UpdateAuditRedactedFrames(ctx context.Context, orgID, pluginID, sessionID, redactedJSON string) error {
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || !IsAuditPluginID(pluginID) || sessionID == "" {
		return ErrInvalidName
	}
	return d.execOrg(ctx, orgID, `
		UPDATE plugin_audit_documents
		SET redacted_frames_json = ?
		WHERE org_id = ? AND plugin_id = ? AND session_id = ?`,
		redactedJSON, orgID, pluginID, sessionID,
	)
}

// AuditDocExistsInOrg reports whether an audit document exists in orgID for pluginID.
func (d *DB) AuditDocExistsInOrg(ctx context.Context, orgID, pluginID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || !IsAuditPluginID(pluginID) || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_audit_documents
			WHERE org_id = ? AND plugin_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, pluginID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetAuditDocument loads one Aegis or Attest document (by session_id or share_id) if caller p may view it.
func (d *DB) GetAuditDocument(ctx context.Context, p Principal, pluginID, idOrShareID string) (AuditDocument, error) {
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	idOrShareID = strings.TrimSpace(idOrShareID)
	if !IsAuditPluginID(pluginID) || idOrShareID == "" || p.OrgID == "" {
		return AuditDocument{}, ErrNotFound
	}
	var doc AuditDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+auditDocCols+`
			FROM plugin_audit_documents
			WHERE org_id = ? AND plugin_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, pluginID, idOrShareID, idOrShareID)
		got, serr := scanAuditDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return AuditDocument{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_audit_documents SET share_id = ? WHERE org_id = ? AND plugin_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, pluginID, doc.SessionID)
		}
	}
	if !d.canViewAuditDoc(ctx, p, doc) {
		return AuditDocument{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicAuditDocument resolves a publicly shared Aegis or Attest report across organizations.
func (d *DB) GetPublicAuditDocument(ctx context.Context, pluginID, idOrShareID string) (AuditDocument, error) {
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	idOrShareID = strings.TrimSpace(idOrShareID)
	if !IsAuditPluginID(pluginID) || idOrShareID == "" {
		return AuditDocument{}, ErrNotFound
	}
	var doc AuditDocument
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+auditDocCols+`
			FROM plugin_audit_documents
			WHERE visibility = 'public' AND plugin_id = ? AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), pluginID, idOrShareID, idOrShareID)
		got, serr := scanAuditDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return AuditDocument{}, err
	}
	return doc, nil
}

// ListAuditDocuments lists visible Aegis or Attest documents for caller p matching f.
func (d *DB) ListAuditDocuments(ctx context.Context, p Principal, f AuditFilter) ([]AuditDocument, error) {
	pluginID := strings.ToLower(strings.TrimSpace(f.PluginID))
	if p.OrgID == "" || !IsAuditPluginID(pluginID) {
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
	cols := auditDocCols
	if f.SummaryOnly {
		cols = auditDocSummaryCols
	}
	var raw []AuditDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = ?`
		args := []any{p.OrgID, pluginID}
		vsql, vargs := appendPluginFeedViewSQL(view, p, args)
		q += vsql
		args = vargs
		if st := strings.ToLower(strings.TrimSpace(f.Status)); st != "" {
			q += ` AND status = ?`
			args = append(args, st)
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
			q += ` AND (lower(title) LIKE ? OR lower(summary) LIKE ? OR lower(verdict) LIKE ? OR lower(markdown) LIKE ? OR lower(git_repo) LIKE ? OR lower(session_id) LIKE ?)`
			args = append(args, like, like, like, like, like, like)
		}
		q += ` ORDER BY updated_unix DESC, session_id DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanAuditDoc(rows)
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
	out := make([]AuditDocument, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListSessionDoc(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view, false) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_audit_documents SET share_id = ? WHERE org_id = ? AND plugin_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, pluginID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// AuditStatusMap returns session_id -> AuditDocument summary (status, revision, score, verdict)
// for a batch of session IDs in p.OrgID so /app/sessions and /app/runs render inline badges.
func (d *DB) AuditStatusMap(ctx context.Context, p Principal, pluginID string, sessionIDs []string) map[string]AuditDocument {
	out := map[string]AuditDocument{}
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if d == nil || p.OrgID == "" || !IsAuditPluginID(pluginID) || len(sessionIDs) == 0 {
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
	var placeholders strings.Builder
	args := make([]any, 0, len(dedup)+2)
	args = append(args, p.OrgID, pluginID)
	for i, id := range dedup {
		if i > 0 {
			placeholders.WriteString(", ")
		}
		placeholders.WriteString("?")
		args = append(args, id)
	}
	_ = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, plugin_id, session_id, session_revision, status, owner_email, visibility, discoverability, score, verdict
			FROM plugin_audit_documents
			WHERE org_id = ? AND plugin_id = ? AND session_id IN (`+placeholders.String()+`)`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc AuditDocument
			if err := rows.Scan(&doc.OrgID, &doc.PluginID, &doc.SessionID, &doc.SessionRevision, &doc.Status, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.Score, &doc.Verdict); err != nil {
				return err
			}
			if d.canViewAuditDoc(ctx, p, doc) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}

// ListRecentAuditActivity returns Aegis or Attest documents updated since sinceUnixNano in p.OrgID.
func (d *DB) ListRecentAuditActivity(ctx context.Context, p Principal, pluginID string, sinceUnixNano int64, limit int) ([]AuditDocument, error) {
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if d == nil || p.OrgID == "" || !IsAuditPluginID(pluginID) {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []AuditDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+auditDocCols+`
			FROM plugin_audit_documents
			WHERE org_id = ? AND plugin_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, pluginID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanAuditDoc(rows)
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
	out := make([]AuditDocument, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewAuditDoc(ctx, p, doc) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
