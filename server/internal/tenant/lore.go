package tenant

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// LoreSync represents a persisted Lore wiki sync record for one completed session.
type LoreSync struct {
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
	PagesCreated    int    `json:"pages_created"`
	PagesUpdated    int    `json:"pages_updated"`
	Summary         string `json:"summary"`
	SyncJSON        string `json:"sync_json"`
	Markdown        string `json:"markdown"`
	VertexModel     string `json:"-"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	ErrorMessage    string `json:"error_message,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedUnix     int64  `json:"updated_unix"`
}

// LorePage represents one evergreen living wiki page in plugin_lore_pages.
type LorePage struct {
	OrgID           string `json:"org_id"`
	RepoKey         string `json:"repo_key"`
	Slug            string `json:"slug"`
	ShareID         string `json:"share_id,omitempty"`
	Revision        int    `json:"revision"`
	Operation       string `json:"operation"` // "created" or "updated"
	Category        string `json:"category"`
	Title           string `json:"title"`
	Summary         string `json:"summary"`
	ReadTime        string `json:"read_time"`
	OwnerEmail      string `json:"owner_email"`
	Visibility      string `json:"visibility"`
	Discoverability string `json:"discoverability"`
	AccessSet       bool   `json:"access_set,omitempty"`
	LastSessionID   string `json:"last_session_id"`
	SessionCount    int    `json:"session_count"`
	PageJSON        string `json:"page_json"`
	Markdown        string `json:"markdown"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedUnix     int64  `json:"updated_unix"`
}

// LoreFilter controls listing Lore wiki pages or session syncs within an org.
type LoreFilter struct {
	View            string // mine, squad, team, org, shared
	Query           string
	RepoKey         string
	Status          string
	Visibility      string
	Discoverability string
	Author          string
	Limit           int
	SummaryOnly     bool
}

const loreSyncCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, pages_created, pages_updated, summary, sync_json, markdown, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const loreSyncSummaryCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, pages_created, pages_updated, summary, '{}', '', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanLoreSync(scanner interface{ Scan(...any) error }) (LoreSync, error) {
	var doc LoreSync
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.RepoKey, &doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount,
		&doc.PagesCreated, &doc.PagesUpdated, &doc.Summary,
		&doc.SyncJSON, &doc.Markdown, &doc.VertexModel,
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

const lorePageCols = `org_id, repo_key, slug, share_id, revision, operation, category, title, summary, read_time, owner_email, visibility, discoverability, access_set, last_session_id, session_count, page_json, markdown, created_at, updated_at, updated_unix`

func scanLorePage(scanner interface{ Scan(...any) error }) (LorePage, error) {
	var pg LorePage
	var accessSetInt int
	err := scanner.Scan(
		&pg.OrgID, &pg.RepoKey, &pg.Slug, &pg.ShareID, &pg.Revision,
		&pg.Operation, &pg.Category, &pg.Title, &pg.Summary, &pg.ReadTime,
		&pg.OwnerEmail, &pg.Visibility, &pg.Discoverability, &accessSetInt,
		&pg.LastSessionID, &pg.SessionCount, &pg.PageJSON, &pg.Markdown,
		&pg.CreatedAt, &pg.UpdatedAt, &pg.UpdatedUnix,
	)
	pg.AccessSet = accessSetInt != 0
	if pg.Visibility == "" {
		pg.Visibility = contract.VisPrivate
	}
	if pg.Discoverability == "" {
		pg.Discoverability = contract.DiscHidden
	}
	if pg.Operation == "" {
		pg.Operation = "created"
	}
	return pg, err
}

// UpsertLoreSync inserts or updates a Lore session sync record for (org_id, session_id).
func (d *DB) UpsertLoreSync(ctx context.Context, doc LoreSync) error {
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
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, PluginLore, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if doc.SyncJSON == "" {
		doc.SyncJSON = "{}"
	}
	if strings.TrimSpace(doc.RepoKey) == "" {
		doc.RepoKey = NormalizeLoreRepoKey(doc.GitRepo, "")
	}

	return d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_lore_syncs (
			org_id, session_id, share_id, session_revision, status, title, owner_email,
			visibility, discoverability, access_set, repo_key, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, pages_created, pages_updated, summary,
			sync_json, markdown, vertex_model, input_tokens, output_tokens, error_message,
			created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_lore_syncs.share_id <> '' THEN plugin_lore_syncs.share_id ELSE excluded.share_id END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_lore_syncs.title END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_lore_syncs.owner_email END,
			visibility = CASE WHEN plugin_lore_syncs.access_set = 1 THEN plugin_lore_syncs.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_lore_syncs.access_set = 1 THEN plugin_lore_syncs.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_lore_syncs.access_set = 1 THEN 1 ELSE excluded.access_set END,
			repo_key = CASE WHEN excluded.repo_key <> '' THEN excluded.repo_key ELSE plugin_lore_syncs.repo_key END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_lore_syncs.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_lore_syncs.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_lore_syncs.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_lore_syncs.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_lore_syncs.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_lore_syncs.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_lore_syncs.screenshot_count END,
			pages_created = CASE WHEN excluded.pages_created > 0 OR excluded.status = 'ready' THEN excluded.pages_created ELSE plugin_lore_syncs.pages_created END,
			pages_updated = CASE WHEN excluded.pages_updated > 0 OR excluded.status = 'ready' THEN excluded.pages_updated ELSE plugin_lore_syncs.pages_updated END,
			summary = CASE WHEN excluded.summary <> '' THEN excluded.summary ELSE plugin_lore_syncs.summary END,
			sync_json = CASE WHEN excluded.sync_json <> '{}' THEN excluded.sync_json ELSE plugin_lore_syncs.sync_json END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_lore_syncs.markdown END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_lore_syncs.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_lore_syncs.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_lore_syncs.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.OwnerEmail,
		doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.RepoKey, doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.PagesCreated, doc.PagesUpdated, doc.Summary,
		doc.SyncJSON, doc.Markdown, doc.VertexModel, doc.InputTokens, doc.OutputTokens, doc.ErrorMessage,
		doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

// NormalizeLoreRepoKey normalizes a git repository URL/name or workspace path into a clean wiki space key.
func NormalizeLoreRepoKey(gitRepo, workspace string) string {
	r := strings.TrimSpace(gitRepo)
	r = strings.TrimSuffix(r, ".git")
	for _, pfx := range []string{"https://github.com/", "http://github.com/", "git@github.com:", "https://gitlab.com/", "git@gitlab.com:"} {
		if strings.HasPrefix(strings.ToLower(r), pfx) {
			r = r[len(pfx):]
			break
		}
	}
	r = strings.Trim(r, "/")
	if r != "" {
		return r
	}
	ws := strings.Trim(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" {
		parts := strings.Split(ws, "/")
		return parts[len(parts)-1]
	}
	return "workspace"
}

// UpsertLorePage inserts a new living wiki page or updates an existing page at (org_id, repo_key, slug),
// incrementing revision and session_count when a distinct session updates the page, while never
// widening visibility beyond the existing page's scope unless access_set = 1.
func (d *DB) UpsertLorePage(ctx context.Context, pg LorePage) (created bool, err error) {
	pg.OrgID = strings.TrimSpace(pg.OrgID)
	pg.RepoKey = strings.TrimSpace(pg.RepoKey)
	pg.Slug = strings.ToLower(strings.TrimSpace(pg.Slug))
	if pg.OrgID == "" || pg.Slug == "" {
		return false, ErrInvalidName
	}
	if pg.RepoKey == "" {
		pg.RepoKey = "workspace"
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	pg.UpdatedAt = nowStr
	pg.UpdatedUnix = now.UnixNano()
	if pg.Category == "" {
		pg.Category = "Overview"
	}
	if pg.ReadTime == "" {
		pg.ReadTime = "3 min read"
	}
	if pg.PageJSON == "" {
		pg.PageJSON = "{}"
	}
	if !contract.ValidVisibility(pg.Visibility) {
		pg.Visibility = contract.VisPrivate
	}
	pg.Discoverability = contract.ClampDiscoverability(pg.Visibility, pg.Discoverability)

	tx, txErr := d.begin(ctx, pg.OrgID)
	if txErr != nil {
		return false, txErr
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, d.rebind(`
		SELECT `+lorePageCols+`
		FROM plugin_lore_pages
		WHERE org_id = ? AND repo_key = ? AND slug = ?
		LIMIT 1`), pg.OrgID, pg.RepoKey, pg.Slug)
	existing, serr := scanLorePage(row)
	hasExisting := serr == nil
	if serr != nil && !errors.Is(serr, sql.ErrNoRows) {
		return false, serr
	}

	if !hasExisting {
		if pg.CreatedAt == "" {
			pg.CreatedAt = nowStr
		}
		if pg.ShareID == "" {
			if sid, gerr := contract.NewShareID(); gerr == nil {
				pg.ShareID = sid
			}
		}
		pg.Revision = 1
		pg.Operation = "created"
		if pg.SessionCount < 1 {
			pg.SessionCount = 1
		}
		if _, ierr := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO plugin_lore_pages (
				org_id, repo_key, slug, share_id, revision, operation, category, title, summary, read_time,
				owner_email, visibility, discoverability, access_set, last_session_id, session_count,
				page_json, markdown, created_at, updated_at, updated_unix
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			pg.OrgID, pg.RepoKey, pg.Slug, pg.ShareID, pg.Revision, pg.Operation, pg.Category, pg.Title, pg.Summary, pg.ReadTime,
			pg.OwnerEmail, pg.Visibility, pg.Discoverability, boolInt(pg.AccessSet), pg.LastSessionID, pg.SessionCount,
			pg.PageJSON, pg.Markdown, pg.CreatedAt, pg.UpdatedAt, pg.UpdatedUnix,
		); ierr != nil {
			return false, ierr
		}
		if cerr := tx.Commit(); cerr != nil {
			return false, cerr
		}
		return true, nil
	}

	nextRev := existing.Revision
	nextSessCnt := existing.SessionCount
	nextOp := "updated"
	if existing.LastSessionID != pg.LastSessionID && pg.LastSessionID != "" {
		nextRev++
		nextSessCnt++
	} else if existing.Revision <= 1 && existing.Operation == "created" {
		nextOp = "created"
	}
	shareID := existing.ShareID
	if shareID == "" {
		if sid, gerr := contract.NewShareID(); gerr == nil {
			shareID = sid
		}
	}
	nextVis := pg.Visibility
	nextDisc := pg.Discoverability
	nextAcc := pg.AccessSet
	if existing.AccessSet {
		nextVis = existing.Visibility
		nextDisc = existing.Discoverability
		nextAcc = true
	} else {
		// Never widen an uncustomized page's visibility if a narrower session touches it.
		if visRankInt(existing.Visibility) < visRankInt(nextVis) {
			nextVis = existing.Visibility
		}
		nextDisc = contract.ClampDiscoverability(nextVis, nextDisc)
	}
	owner := existing.OwnerEmail
	if owner == "" {
		owner = pg.OwnerEmail
	}
	lastSID := pg.LastSessionID
	if lastSID == "" {
		lastSID = existing.LastSessionID
	}

	if _, uerr := tx.ExecContext(ctx, d.rebind(`
		UPDATE plugin_lore_pages
		SET share_id = ?, revision = ?, operation = ?, category = ?, title = ?, summary = ?, read_time = ?,
		    owner_email = ?, visibility = ?, discoverability = ?, access_set = ?,
		    last_session_id = ?, session_count = ?, page_json = ?, markdown = ?,
		    updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND repo_key = ? AND slug = ?`),
		shareID, nextRev, nextOp, pg.Category, pg.Title, pg.Summary, pg.ReadTime,
		owner, nextVis, nextDisc, boolInt(nextAcc),
		lastSID, nextSessCnt, pg.PageJSON, pg.Markdown,
		pg.UpdatedAt, pg.UpdatedUnix, pg.OrgID, pg.RepoKey, pg.Slug,
	); uerr != nil {
		return false, uerr
	}
	if cerr := tx.Commit(); cerr != nil {
		return false, cerr
	}
	return nextOp == "created", nil
}

func visRankInt(v string) int {
	switch v {
	case contract.VisSquad:
		return 1
	case contract.VisTeam:
		return 2
	case contract.VisOrg:
		return 3
	case contract.VisPublic:
		return 4
	default:
		return 0
	}
}

// ListOrgLoreRepoPagesForWorker loads existing wiki page headers for (orgID, repoKey)
// so the Lore worker can instruct AI synthesis to update matching pages by slug.
func (d *DB) ListOrgLoreRepoPagesForWorker(ctx context.Context, orgID, repoKey string) ([]LorePage, error) {
	orgID = strings.TrimSpace(orgID)
	repoKey = strings.TrimSpace(repoKey)
	if orgID == "" || repoKey == "" {
		return nil, nil
	}
	var out []LorePage
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+lorePageCols+`
			FROM plugin_lore_pages
			WHERE org_id = ? AND repo_key = ?
			ORDER BY category ASC, title ASC
			LIMIT 80`), orgID, repoKey)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			pg, serr := scanLorePage(rows)
			if serr != nil {
				return serr
			}
			out = append(out, pg)
		}
		return rows.Err()
	})
	return out, err
}

func (d *DB) canViewLoreItem(ctx context.Context, p Principal, orgID, ownerEmail, vis, disc string) bool {
	if vis == contract.VisPublic {
		return true
	}
	if p.OrgID == "" || p.OrgID != orgID {
		return false
	}
	synth := RunMeta{
		OrgID:           orgID,
		OwnerEmail:      ownerEmail,
		Visibility:      vis,
		Discoverability: disc,
	}
	return d.CanViewPromptChain(ctx, p, synth)
}

func (d *DB) canListLoreItemInFeed(ctx context.Context, p Principal, orgID, ownerEmail, vis, disc, view string) bool {
	if !d.canViewLoreItem(ctx, p, orgID, ownerEmail, vis, disc) {
		return false
	}
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	switch view {
	case "squad":
		if disc != DiscSquad {
			return false
		}
		return caller != "" && d.SharesSquad(ctx, orgID, caller, ownerEmail)
	case "team":
		if disc != DiscTeam {
			return false
		}
		return caller != "" && d.SharesTeam(ctx, orgID, caller, ownerEmail)
	case "org":
		return disc == DiscOrg
	case "shared":
		return disc != DiscHidden
	case "all":
		// Shows caller's own items PLUS items discoverable in caller's squads, teams, or org.
		if caller != "" && strings.EqualFold(caller, ownerEmail) {
			return true
		}
		if caller == "" && p.KeyID != "" && !p.Session {
			return true
		}
		switch disc {
		case DiscOrg:
			return true
		case DiscTeam:
			return caller != "" && d.SharesTeam(ctx, orgID, caller, ownerEmail)
		case DiscSquad:
			return caller != "" && d.SharesSquad(ctx, orgID, caller, ownerEmail)
		default:
			return false
		}
	default: // "mine"
		if caller == "" {
			return p.KeyID != "" && !p.Session
		}
		return strings.EqualFold(caller, ownerEmail)
	}
}

// ListLorePages lists visible Lore wiki pages for caller p matching f.
func (d *DB) ListLorePages(ctx context.Context, p Principal, f LoreFilter) ([]LorePage, error) {
	if p.OrgID == "" {
		return nil, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 120
	}
	view := f.View
	if view == "" {
		view = "all"
	}
	var raw []LorePage
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + lorePageCols + ` FROM plugin_lore_pages WHERE org_id = ?`
		args := []any{p.OrgID}
		vsql, vargs := appendPluginFeedViewSQL(view, p, args)
		q += vsql
		args = vargs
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
			q += ` AND (lower(title) LIKE ? OR lower(summary) LIKE ? OR lower(category) LIKE ? OR lower(markdown) LIKE ? OR lower(repo_key) LIKE ? OR lower(slug) LIKE ?)`
			args = append(args, like, like, like, like, like, like)
		}
		q += ` ORDER BY repo_key ASC, category ASC, updated_unix DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			pg, serr := scanLorePage(rows)
			if serr != nil {
				return serr
			}
			raw = append(raw, pg)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	acl := d.newFeedAccessChecker(ctx, p)
	out := make([]LorePage, 0, len(raw))
	for _, pg := range raw {
		if !acl.canListLoreOrRadarItem(pg.OrgID, pg.OwnerEmail, pg.Visibility, pg.Discoverability, view) {
			continue
		}
		if pg.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				pg.ShareID = gen
				_ = d.execOrg(ctx, pg.OrgID, `UPDATE plugin_lore_pages SET share_id = ? WHERE org_id = ? AND repo_key = ? AND slug = ? AND share_id = ''`, gen, pg.OrgID, pg.RepoKey, pg.Slug)
			}
		}
		out = append(out, pg)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// GetLorePage loads one Lore wiki page by share_id or slug (optionally scoped by repoKey).
func (d *DB) GetLorePage(ctx context.Context, p Principal, idOrShare, repoKey string) (LorePage, error) {
	idOrShare = strings.TrimSpace(idOrShare)
	repoKey = strings.TrimSpace(repoKey)
	if idOrShare == "" || p.OrgID == "" {
		return LorePage{}, ErrNotFound
	}
	var pg LorePage
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		var row *sql.Row
		if repoKey != "" {
			row = qx.QueryRowContext(ctx, d.rebind(`
				SELECT `+lorePageCols+`
				FROM plugin_lore_pages
				WHERE org_id = ? AND (share_id = ? OR (lower(repo_key) = ? AND slug = ?))
				ORDER BY updated_unix DESC
				LIMIT 1`), p.OrgID, idOrShare, strings.ToLower(repoKey), strings.ToLower(idOrShare))
		} else {
			row = qx.QueryRowContext(ctx, d.rebind(`
				SELECT `+lorePageCols+`
				FROM plugin_lore_pages
				WHERE org_id = ? AND (share_id = ? OR slug = ?)
				ORDER BY updated_unix DESC
				LIMIT 1`), p.OrgID, idOrShare, strings.ToLower(idOrShare))
		}
		got, serr := scanLorePage(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		pg = got
		return serr
	})
	if err != nil {
		return LorePage{}, err
	}
	if !d.canViewLoreItem(ctx, p, pg.OrgID, pg.OwnerEmail, pg.Visibility, pg.Discoverability) {
		return LorePage{}, ErrForbidden
	}
	return pg, nil
}

// GetPublicLorePage resolves a publicly shared Lore wiki page by share_id across orgs.
func (d *DB) GetPublicLorePage(ctx context.Context, shareID string) (LorePage, error) {
	shareID = strings.TrimSpace(shareID)
	if shareID == "" {
		return LorePage{}, ErrNotFound
	}
	var pg LorePage
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+lorePageCols+`
			FROM plugin_lore_pages
			WHERE visibility = 'public' AND share_id = ?
			ORDER BY updated_unix DESC
			LIMIT 1`), shareID)
		got, serr := scanLorePage(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		pg = got
		return serr
	})
	if err != nil {
		return LorePage{}, err
	}
	return pg, nil
}

// ListLoreSyncs lists visible Lore session sync records for caller p matching f.
func (d *DB) ListLoreSyncs(ctx context.Context, p Principal, f LoreFilter) ([]LoreSync, error) {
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
	cols := loreSyncCols
	if f.SummaryOnly {
		cols = loreSyncSummaryCols
	}
	var raw []LoreSync
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_lore_syncs WHERE org_id = ?`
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
			doc, serr := scanLoreSync(rows)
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
	out := make([]LoreSync, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListLoreOrRadarItem(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_lore_syncs SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// LoreSyncExistsInOrg reports whether a Lore sync or page exists in orgID regardless of caller visibility.
func (d *DB) LoreSyncExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_lore_syncs
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetLoreSync loads one Lore session sync (by session_id or share_id) if caller p may view it.
func (d *DB) GetLoreSync(ctx context.Context, p Principal, idOrShareID string) (LoreSync, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return LoreSync{}, ErrNotFound
	}
	var doc LoreSync
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+loreSyncCols+`
			FROM plugin_lore_syncs
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanLoreSync(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return LoreSync{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_lore_syncs SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewLoreItem(ctx, p, doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability) {
		return LoreSync{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicLoreSync resolves a publicly shared Lore sync across organizations by session_id or share_id.
func (d *DB) GetPublicLoreSync(ctx context.Context, idOrShareID string) (LoreSync, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return LoreSync{}, ErrNotFound
	}
	var doc LoreSync
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+loreSyncCols+`
			FROM plugin_lore_syncs
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanLoreSync(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return LoreSync{}, err
	}
	return doc, nil
}

// SetLoreSyncAccess updates visibility and/or discoverability on a Lore session sync (and its uncustomized pages).
func (d *DB) SetLoreSyncAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (LoreSync, error) {
	var zero LoreSync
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

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+loreSyncCols+` FROM plugin_lore_syncs WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanLoreSync(row)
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
		UPDATE plugin_lore_syncs
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	_, _ = tx.ExecContext(ctx, d.rebind(`
		UPDATE plugin_lore_pages
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND last_session_id = ? AND access_set = 0`),
		nextVis, nextDisc, nowStr, nowUnix, p.OrgID, cur.SessionID,
	)
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "lore_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

// SyncLoreFromSessionRuns keeps Lore syncs and uncustomized pages synchronized with session run visibility.
func (d *DB) SyncLoreFromSessionRuns(ctx context.Context, orgID, sessionID string) {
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
		UPDATE plugin_lore_syncs
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, nowStr, nowUnix, orgID, sessionID,
	)
	_ = d.execOrg(ctx, orgID, `
		UPDATE plugin_lore_pages
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND last_session_id = ? AND access_set = 0`,
		vis, disc, nowStr, nowUnix, orgID, sessionID,
	)
}

// LoreStatusMap returns session_id -> LoreSync summary for a batch of session IDs in p.OrgID.
func (d *DB) LoreStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]LoreSync {
	out := map[string]LoreSync{}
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
			SELECT org_id, session_id, session_revision, status, owner_email, visibility, discoverability, pages_created, pages_updated
			FROM plugin_lore_syncs
			WHERE org_id = ? AND session_id IN (`+inClause+`)`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc LoreSync
			if err := rows.Scan(&doc.OrgID, &doc.SessionID, &doc.SessionRevision, &doc.Status, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.PagesCreated, &doc.PagesUpdated); err != nil {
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

// ListRecentLoreActivity returns Lore wiki syncs updated since sinceUnixNano in p.OrgID.
func (d *DB) ListRecentLoreActivity(ctx context.Context, p Principal, sinceUnixNano int64, limit int) ([]LoreSync, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []LoreSync
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+loreSyncCols+`
			FROM plugin_lore_syncs
			WHERE org_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanLoreSync(rows)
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
	out := make([]LoreSync, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewLoreItem(ctx, p, doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// UpdateLoreSyncPayload updates sync_json, markdown, and optional title/summary for an existing ADR record
// when edited (for example, changing the ADR lifecycle status) by its owner or an org manager.
func (d *DB) UpdateLoreSyncPayload(ctx context.Context, p Principal, idOrShareID, title, summary, syncJSON, markdown string) (LoreSync, error) {
	var zero LoreSync
	doc, err := d.GetLoreSync(ctx, p, idOrShareID)
	if err != nil {
		return zero, err
	}
	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := p.KeyID != "" && !p.Session && callerEmail == ""
	if !isOrgKey {
		if callerEmail == "" || (!strings.EqualFold(callerEmail, doc.OwnerEmail) && !d.CanManageOrg(ctx, p.OrgID, callerEmail)) {
			return zero, ErrForbidden
		}
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	nowUnix := now.UnixNano()
	if strings.TrimSpace(title) != "" {
		doc.Title = strings.TrimSpace(title)
	}
	if strings.TrimSpace(summary) != "" {
		doc.Summary = strings.TrimSpace(summary)
	}
	doc.SyncJSON = syncJSON
	doc.Markdown = markdown
	doc.UpdatedAt = nowStr
	doc.UpdatedUnix = nowUnix
	if err := d.execOrg(ctx, p.OrgID, `
		UPDATE plugin_lore_syncs
		SET title = ?, summary = ?, sync_json = ?, markdown = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`,
		doc.Title, doc.Summary, doc.SyncJSON, doc.Markdown, doc.UpdatedAt, doc.UpdatedUnix, p.OrgID, doc.SessionID,
	); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "adr_update", doc.SessionID, doc.Title, 0)
	return doc, nil
}

// DeleteLoreSync removes an ADR record owned by caller p (or by an org manager / org write key).
func (d *DB) DeleteLoreSync(ctx context.Context, p Principal, idOrShareID string) error {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return ErrNotFound
	}
	doc, err := d.GetLoreSync(ctx, p, idOrShareID)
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
	if err := d.execOrg(ctx, p.OrgID, `DELETE FROM plugin_lore_syncs WHERE org_id = ? AND session_id = ?`, p.OrgID, doc.SessionID); err != nil {
		return err
	}
	_ = d.Audit(ctx, p, "adr_delete", doc.SessionID, doc.Title, 0)
	return nil
}
