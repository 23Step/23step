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
	PluginShipLog = "shiplog"

	ShipLogStatusQueued     = "queued"
	ShipLogStatusProcessing = "processing"
	ShipLogStatusReady      = "ready"
	ShipLogStatusFailed     = "failed"
)

// ShipLogDocument represents a persisted ShipLog multi-audience release note & changelog entry for one session.
type ShipLogDocument struct {
	OrgID               string `json:"org_id"`
	SessionID           string `json:"session_id"`
	ShareID             string `json:"share_id,omitempty"`
	SessionRevision     int    `json:"session_revision"`
	Status              string `json:"status"`
	Title               string `json:"title"`
	ReleaseHeadline     string `json:"release_headline"`
	VersionTag          string `json:"version_tag,omitempty"`
	ChangeKind          string `json:"change_kind"`
	PushedOrPR          bool   `json:"pushed_or_pr"`
	OwnerEmail          string `json:"owner_email"`
	Visibility          string `json:"visibility"`
	Discoverability     string `json:"discoverability"`
	AccessSet           bool   `json:"access_set,omitempty"`
	RepoKey             string `json:"repo_key"`
	GitRepo             string `json:"git_repo,omitempty"`
	GitBranch           string `json:"git_branch,omitempty"`
	Harness             string `json:"harness,omitempty"`
	ModelName           string `json:"model_name,omitempty"`
	RunCount            int    `json:"run_count"`
	StepCount           int    `json:"step_count"`
	ScreenshotCount     int    `json:"screenshot_count"`
	HighlightCount      int    `json:"highlight_count"`
	BreakingCount       int    `json:"breaking_count"`
	Summary             string `json:"summary"`
	MermaidDiagram      string `json:"mermaid_diagram"`
	SectionsJSON        string `json:"sections_json"`
	CustomerMarkdown    string `json:"customer_markdown"`
	EnablementMarkdown  string `json:"enablement_markdown"`
	EngineeringMarkdown string `json:"engineering_markdown"`
	Markdown            string `json:"markdown"`
	RedactedFramesJSON  string `json:"redacted_frames_json"`
	VertexModel         string `json:"-"`
	InputTokens         int64  `json:"input_tokens"`
	OutputTokens        int64  `json:"output_tokens"`
	ErrorMessage        string `json:"error_message,omitempty"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
	UpdatedUnix         int64  `json:"updated_unix"`
}

// ShipLogFilter controls listing and release-window grouping of ShipLog documents within an org.
type ShipLogFilter struct {
	View            string // mine, squad, team, org, shared, all
	Query           string
	RepoKey         string
	Branch          string
	ChangeKind      string
	PushOnly        bool
	SinceUnix       int64
	Status          string
	Visibility      string
	Discoverability string
	Author          string
	Limit           int
	SummaryOnly     bool
}

const shiplogDocCols = `org_id, session_id, share_id, session_revision, status, title, release_headline, version_tag, change_kind, pushed_or_pr, owner_email, visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, highlight_count, breaking_count, summary, mermaid_diagram, sections_json, customer_markdown, enablement_markdown, engineering_markdown, markdown, redacted_frames_json, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const shiplogDocSummaryCols = `org_id, session_id, share_id, session_revision, status, title, release_headline, version_tag, change_kind, pushed_or_pr, owner_email, visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, highlight_count, breaking_count, summary, '', '{}', '', '', '', '', '{}', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanShipLogDoc(scanner interface{ Scan(...any) error }) (ShipLogDocument, error) {
	var doc ShipLogDocument
	var pushedInt, accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.ReleaseHeadline, &doc.VersionTag, &doc.ChangeKind, &pushedInt,
		&doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.RepoKey, &doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount, &doc.HighlightCount, &doc.BreakingCount,
		&doc.Summary, &doc.MermaidDiagram, &doc.SectionsJSON,
		&doc.CustomerMarkdown, &doc.EnablementMarkdown, &doc.EngineeringMarkdown, &doc.Markdown,
		&doc.RedactedFramesJSON, &doc.VertexModel, &doc.InputTokens, &doc.OutputTokens,
		&doc.ErrorMessage, &doc.CreatedAt, &doc.UpdatedAt, &doc.UpdatedUnix,
	)
	doc.PushedOrPR = pushedInt != 0
	doc.AccessSet = accessSetInt != 0
	if doc.Visibility == "" {
		doc.Visibility = contract.VisPrivate
	}
	if doc.Discoverability == "" {
		doc.Discoverability = contract.DiscHidden
	}
	if doc.ChangeKind == "" {
		doc.ChangeKind = "feature"
	}
	if doc.SectionsJSON == "" {
		doc.SectionsJSON = "{}"
	}
	if doc.RedactedFramesJSON == "" {
		doc.RedactedFramesJSON = "{}"
	}
	return doc, err
}

// UpsertShipLogDocument inserts or updates a ShipLog release entry for (org_id, session_id),
// preserving custom visibility/discoverability whenever access_set = 1.
func (d *DB) UpsertShipLogDocument(ctx context.Context, doc ShipLogDocument) error {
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
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, PluginShipLog, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if strings.TrimSpace(doc.RepoKey) == "" {
		doc.RepoKey = NormalizeLoreRepoKey(doc.GitRepo, "")
	}
	if strings.TrimSpace(doc.ChangeKind) == "" {
		doc.ChangeKind = "feature"
	}
	if doc.SectionsJSON == "" {
		doc.SectionsJSON = "{}"
	}
	if doc.RedactedFramesJSON == "" {
		doc.RedactedFramesJSON = "{}"
	}

	return d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_shiplog_documents (
			org_id, session_id, share_id, session_revision, status, title, release_headline, version_tag,
			change_kind, pushed_or_pr, owner_email, visibility, discoverability, access_set,
			repo_key, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, highlight_count, breaking_count,
			summary, mermaid_diagram, sections_json,
			customer_markdown, enablement_markdown, engineering_markdown, markdown,
			redacted_frames_json, vertex_model, input_tokens, output_tokens, error_message,
			created_at, updated_at, updated_unix
		) VALUES (
			?, ?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?
		)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_shiplog_documents.share_id <> '' THEN plugin_shiplog_documents.share_id ELSE excluded.share_id END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_shiplog_documents.title END,
			release_headline = CASE WHEN excluded.release_headline <> '' THEN excluded.release_headline ELSE plugin_shiplog_documents.release_headline END,
			version_tag = CASE WHEN excluded.version_tag <> '' THEN excluded.version_tag ELSE plugin_shiplog_documents.version_tag END,
			change_kind = CASE WHEN excluded.change_kind <> '' THEN excluded.change_kind ELSE plugin_shiplog_documents.change_kind END,
			pushed_or_pr = CASE WHEN excluded.pushed_or_pr = 1 OR excluded.status = 'ready' THEN excluded.pushed_or_pr ELSE plugin_shiplog_documents.pushed_or_pr END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_shiplog_documents.owner_email END,
			visibility = CASE WHEN plugin_shiplog_documents.access_set = 1 THEN plugin_shiplog_documents.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_shiplog_documents.access_set = 1 THEN plugin_shiplog_documents.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_shiplog_documents.access_set = 1 THEN 1 ELSE excluded.access_set END,
			repo_key = CASE WHEN excluded.repo_key <> '' THEN excluded.repo_key ELSE plugin_shiplog_documents.repo_key END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_shiplog_documents.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_shiplog_documents.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_shiplog_documents.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_shiplog_documents.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_shiplog_documents.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_shiplog_documents.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_shiplog_documents.screenshot_count END,
			highlight_count = CASE WHEN excluded.status = 'ready' THEN excluded.highlight_count ELSE plugin_shiplog_documents.highlight_count END,
			breaking_count = CASE WHEN excluded.status = 'ready' THEN excluded.breaking_count ELSE plugin_shiplog_documents.breaking_count END,
			summary = CASE WHEN excluded.summary <> '' THEN excluded.summary ELSE plugin_shiplog_documents.summary END,
			mermaid_diagram = CASE WHEN excluded.mermaid_diagram <> '' THEN excluded.mermaid_diagram ELSE plugin_shiplog_documents.mermaid_diagram END,
			sections_json = CASE WHEN excluded.sections_json <> '{}' THEN excluded.sections_json ELSE plugin_shiplog_documents.sections_json END,
			customer_markdown = CASE WHEN excluded.customer_markdown <> '' THEN excluded.customer_markdown ELSE plugin_shiplog_documents.customer_markdown END,
			enablement_markdown = CASE WHEN excluded.enablement_markdown <> '' THEN excluded.enablement_markdown ELSE plugin_shiplog_documents.enablement_markdown END,
			engineering_markdown = CASE WHEN excluded.engineering_markdown <> '' THEN excluded.engineering_markdown ELSE plugin_shiplog_documents.engineering_markdown END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_shiplog_documents.markdown END,
			redacted_frames_json = CASE WHEN excluded.redacted_frames_json <> '{}' THEN excluded.redacted_frames_json ELSE plugin_shiplog_documents.redacted_frames_json END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_shiplog_documents.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_shiplog_documents.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_shiplog_documents.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.ReleaseHeadline, doc.VersionTag,
		doc.ChangeKind, boolInt(doc.PushedOrPR), doc.OwnerEmail, doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet),
		doc.RepoKey, doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.HighlightCount, doc.BreakingCount,
		doc.Summary, doc.MermaidDiagram, doc.SectionsJSON,
		doc.CustomerMarkdown, doc.EnablementMarkdown, doc.EngineeringMarkdown, doc.Markdown,
		doc.RedactedFramesJSON, doc.VertexModel, doc.InputTokens, doc.OutputTokens, doc.ErrorMessage,
		doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

// SyncShipLogFromSessionRuns keeps a ShipLog document's visibility/discoverability
// synchronized with the underlying session runs until explicitly customized (access_set = 1).
func (d *DB) SyncShipLogFromSessionRuns(ctx context.Context, orgID, sessionID string) {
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
		UPDATE plugin_shiplog_documents
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, now.Format(time.RFC3339Nano), now.UnixNano(), orgID, sessionID,
	)
}

func (d *DB) canViewShipLogDoc(ctx context.Context, p Principal, doc ShipLogDocument) bool {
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

func (d *DB) canListShipLogDocInFeed(ctx context.Context, p Principal, doc ShipLogDocument, view string) bool {
	if !d.canViewShipLogDoc(ctx, p, doc) {
		return false
	}
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	switch view {
	case "all":
		if caller != "" && strings.EqualFold(caller, doc.OwnerEmail) {
			return true
		}
		if caller == "" && p.KeyID != "" && !p.Session {
			return true
		}
		return doc.Discoverability != DiscHidden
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

// SetShipLogAccess updates visibility and/or discoverability on a ShipLog document independently of raw session runs.
func (d *DB) SetShipLogAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (ShipLogDocument, error) {
	var zero ShipLogDocument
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

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+shiplogDocCols+` FROM plugin_shiplog_documents WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanShipLogDoc(row)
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
		UPDATE plugin_shiplog_documents
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "shiplog_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

// UpdateShipLogRedactedFrames persists baked share-safe visual launch frame keys on a ShipLog document.
func (d *DB) UpdateShipLogRedactedFrames(ctx context.Context, orgID, sessionID, redactedJSON string) error {
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || sessionID == "" {
		return ErrInvalidName
	}
	return d.execOrg(ctx, orgID, `
		UPDATE plugin_shiplog_documents
		SET redacted_frames_json = ?
		WHERE org_id = ? AND session_id = ?`,
		redactedJSON, orgID, sessionID,
	)
}

// ShipLogDocExistsInOrg reports whether a ShipLog document exists in orgID.
func (d *DB) ShipLogDocExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_shiplog_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetShipLogDocument loads one ShipLog document (by session_id or share_id) if caller p may view it.
func (d *DB) GetShipLogDocument(ctx context.Context, p Principal, idOrShareID string) (ShipLogDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return ShipLogDocument{}, ErrNotFound
	}
	var doc ShipLogDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+shiplogDocCols+`
			FROM plugin_shiplog_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanShipLogDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return ShipLogDocument{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_shiplog_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewShipLogDoc(ctx, p, doc) {
		return ShipLogDocument{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicShipLogDocument resolves a publicly shared ShipLog release note across organizations.
func (d *DB) GetPublicShipLogDocument(ctx context.Context, idOrShareID string) (ShipLogDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return ShipLogDocument{}, ErrNotFound
	}
	var doc ShipLogDocument
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+shiplogDocCols+`
			FROM plugin_shiplog_documents
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanShipLogDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return ShipLogDocument{}, err
	}
	return doc, nil
}

// ListShipLogDocuments lists visible ShipLog release entries for caller p matching f.
func (d *DB) ListShipLogDocuments(ctx context.Context, p Principal, f ShipLogFilter) ([]ShipLogDocument, error) {
	if p.OrgID == "" {
		return nil, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 250 {
		limit = 120
	}
	view := f.View
	if view == "" {
		view = "mine"
	}
	cols := shiplogDocCols
	if f.SummaryOnly {
		cols = shiplogDocSummaryCols
	}
	var raw []ShipLogDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_shiplog_documents WHERE org_id = ?`
		args := []any{p.OrgID}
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
		if rk := strings.TrimSpace(f.RepoKey); rk != "" {
			q += ` AND (lower(repo_key) = ? OR lower(git_repo) = ?)`
			args = append(args, strings.ToLower(rk), strings.ToLower(rk))
		}
		if br := strings.TrimSpace(f.Branch); br != "" {
			q += ` AND lower(git_branch) = ?`
			args = append(args, strings.ToLower(br))
		}
		if ck := strings.ToLower(strings.TrimSpace(f.ChangeKind)); ck != "" {
			q += ` AND lower(change_kind) = ?`
			args = append(args, ck)
		}
		if f.PushOnly {
			q += ` AND pushed_or_pr = 1`
		}
		if f.SinceUnix > 0 {
			q += ` AND updated_unix >= ?`
			args = append(args, f.SinceUnix)
		}
		if kw := strings.TrimSpace(f.Query); kw != "" {
			like := "%" + strings.ToLower(kw) + "%"
			q += ` AND (lower(title) LIKE ? OR lower(release_headline) LIKE ? OR lower(summary) LIKE ? OR lower(customer_markdown) LIKE ? OR lower(engineering_markdown) LIKE ? OR lower(git_repo) LIKE ? OR lower(git_branch) LIKE ? OR lower(session_id) LIKE ?)`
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
			doc, serr := scanShipLogDoc(rows)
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
	out := make([]ShipLogDocument, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListSessionDoc(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view, true) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_shiplog_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ShipLogStatusMap returns session_id -> ShipLogDocument summary for a batch of session IDs
// in p.OrgID so /app/sessions and /app/runs render inline ShipLog badges.
func (d *DB) ShipLogStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]ShipLogDocument {
	out := map[string]ShipLogDocument{}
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
	var placeholders strings.Builder
	args := make([]any, 0, len(dedup)+1)
	args = append(args, p.OrgID)
	for i, id := range dedup {
		if i > 0 {
			placeholders.WriteString(", ")
		}
		placeholders.WriteString("?")
		args = append(args, id)
	}
	_ = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, session_id, share_id, session_revision, status, owner_email, visibility, discoverability, change_kind, release_headline, highlight_count
			FROM plugin_shiplog_documents
			WHERE org_id = ? AND session_id IN (`+placeholders.String()+`)`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc ShipLogDocument
			if err := rows.Scan(&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.ChangeKind, &doc.ReleaseHeadline, &doc.HighlightCount); err != nil {
				return err
			}
			if d.canViewShipLogDoc(ctx, p, doc) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}

// ListRecentShipLogActivity returns ShipLog release notes updated since sinceUnixNano in p.OrgID.
func (d *DB) ListRecentShipLogActivity(ctx context.Context, p Principal, sinceUnixNano int64, limit int) ([]ShipLogDocument, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []ShipLogDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+shiplogDocCols+`
			FROM plugin_shiplog_documents
			WHERE org_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanShipLogDoc(rows)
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
	out := make([]ShipLogDocument, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewShipLogDoc(ctx, p, doc) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
