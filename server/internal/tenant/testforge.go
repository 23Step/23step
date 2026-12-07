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
	PluginTestForge = "testforge"

	TestForgeStatusQueued     = "queued"
	TestForgeStatusProcessing = "processing"
	TestForgeStatusReady      = "ready"
	TestForgeStatusFailed     = "failed"
)

// TestForgeDocument represents a persisted TestForge runnable E2E + unit/regression test suite for one session.
type TestForgeDocument struct {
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
	Verdict         string `json:"verdict"`
	E2ECount        int    `json:"e2e_count"`
	UnitCount       int    `json:"unit_count"`
	RegressionCount int    `json:"regression_count"`
	PrimaryStack    string `json:"primary_stack"`
	TLDR            string `json:"tldr"`
	MermaidDiagram  string `json:"mermaid_diagram"`
	SectionsJSON    string `json:"sections_json"`
	PlaywrightSpec  string `json:"playwright_spec"`
	CypressSpec     string `json:"cypress_spec"`
	UnitTestCode    string `json:"unit_test_code"`
	Markdown        string `json:"markdown"`
	VertexModel     string `json:"-"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	ErrorMessage    string `json:"error_message,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedUnix     int64  `json:"updated_unix"`
}

// TestForgeFilter controls listing TestForge test suites within an org.
type TestForgeFilter struct {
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

const testforgeDocCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, verdict, e2e_count, unit_count, regression_count, primary_stack, tldr, mermaid_diagram, sections_json, playwright_spec, cypress_spec, unit_test_code, markdown, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const testforgeDocSummaryCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, score, verdict, e2e_count, unit_count, regression_count, primary_stack, tldr, '', '{}', '', '', '', '', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanTestForgeDoc(scanner interface{ Scan(...any) error }) (TestForgeDocument, error) {
	var doc TestForgeDocument
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount,
		&doc.Score, &doc.Verdict, &doc.E2ECount, &doc.UnitCount, &doc.RegressionCount, &doc.PrimaryStack,
		&doc.TLDR, &doc.MermaidDiagram, &doc.SectionsJSON,
		&doc.PlaywrightSpec, &doc.CypressSpec, &doc.UnitTestCode,
		&doc.Markdown, &doc.VertexModel,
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

// UpsertTestForgeDocument inserts or updates a TestForge plugin document for (org_id, session_id).
func (d *DB) UpsertTestForgeDocument(ctx context.Context, doc TestForgeDocument) error {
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
		doc.ShareID = d.DeterministicPluginShareID(doc.OrgID, PluginTestForge, doc.SessionID)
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
		INSERT INTO plugin_testforge_documents (
			org_id, session_id, share_id, session_revision, status, title, owner_email,
			visibility, discoverability, access_set, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, score, verdict, e2e_count, unit_count, regression_count, primary_stack,
			tldr, mermaid_diagram, sections_json, playwright_spec, cypress_spec, unit_test_code,
			markdown, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_testforge_documents.share_id <> '' THEN plugin_testforge_documents.share_id ELSE excluded.share_id END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_testforge_documents.title END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_testforge_documents.owner_email END,
			visibility = CASE WHEN plugin_testforge_documents.access_set = 1 THEN plugin_testforge_documents.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_testforge_documents.access_set = 1 THEN plugin_testforge_documents.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_testforge_documents.access_set = 1 THEN 1 ELSE excluded.access_set END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_testforge_documents.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_testforge_documents.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_testforge_documents.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_testforge_documents.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_testforge_documents.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_testforge_documents.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_testforge_documents.screenshot_count END,
			score = CASE WHEN excluded.status = 'ready' THEN excluded.score ELSE plugin_testforge_documents.score END,
			verdict = CASE WHEN excluded.verdict <> '' THEN excluded.verdict ELSE plugin_testforge_documents.verdict END,
			e2e_count = CASE WHEN excluded.status = 'ready' THEN excluded.e2e_count ELSE plugin_testforge_documents.e2e_count END,
			unit_count = CASE WHEN excluded.status = 'ready' THEN excluded.unit_count ELSE plugin_testforge_documents.unit_count END,
			regression_count = CASE WHEN excluded.status = 'ready' THEN excluded.regression_count ELSE plugin_testforge_documents.regression_count END,
			primary_stack = CASE WHEN excluded.primary_stack <> '' THEN excluded.primary_stack ELSE plugin_testforge_documents.primary_stack END,
			tldr = CASE WHEN excluded.tldr <> '' THEN excluded.tldr ELSE plugin_testforge_documents.tldr END,
			mermaid_diagram = CASE WHEN excluded.mermaid_diagram <> '' THEN excluded.mermaid_diagram ELSE plugin_testforge_documents.mermaid_diagram END,
			sections_json = CASE WHEN excluded.sections_json <> '{}' THEN excluded.sections_json ELSE plugin_testforge_documents.sections_json END,
			playwright_spec = CASE WHEN excluded.playwright_spec <> '' THEN excluded.playwright_spec ELSE plugin_testforge_documents.playwright_spec END,
			cypress_spec = CASE WHEN excluded.cypress_spec <> '' THEN excluded.cypress_spec ELSE plugin_testforge_documents.cypress_spec END,
			unit_test_code = CASE WHEN excluded.unit_test_code <> '' THEN excluded.unit_test_code ELSE plugin_testforge_documents.unit_test_code END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_testforge_documents.markdown END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_testforge_documents.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_testforge_documents.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_testforge_documents.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.OwnerEmail,
		doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.Score, doc.Verdict, doc.E2ECount, doc.UnitCount, doc.RegressionCount, doc.PrimaryStack,
		doc.TLDR, doc.MermaidDiagram, doc.SectionsJSON, doc.PlaywrightSpec, doc.CypressSpec, doc.UnitTestCode,
		doc.Markdown, doc.VertexModel, doc.InputTokens, doc.OutputTokens, doc.ErrorMessage, doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
}

// SyncTestForgeFromSessionRuns keeps a TestForge suite's visibility and discoverability
// synchronized with its underlying session runs until the document's own sharing
// controls are explicitly customized (access_set = 1).
func (d *DB) SyncTestForgeFromSessionRuns(ctx context.Context, orgID, sessionID string) {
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
		UPDATE plugin_testforge_documents
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, now.Format(time.RFC3339Nano), now.UnixNano(), orgID, sessionID,
	)
}

// SetTestForgeAccess updates visibility and/or discoverability on a TestForge suite.
func (d *DB) SetTestForgeAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (TestForgeDocument, error) {
	var zero TestForgeDocument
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

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+testforgeDocCols+` FROM plugin_testforge_documents WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanTestForgeDoc(row)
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
		UPDATE plugin_testforge_documents
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "testforge_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

func (d *DB) canViewTestForgeDoc(ctx context.Context, p Principal, doc TestForgeDocument) bool {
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

func (d *DB) canListTestForgeDocInFeed(ctx context.Context, p Principal, doc TestForgeDocument, view string) bool {
	if !d.canViewTestForgeDoc(ctx, p, doc) {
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

// TestForgeDocExistsInOrg reports whether a TestForge suite exists in orgID regardless of caller visibility.
func (d *DB) TestForgeDocExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_testforge_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetTestForgeDocument loads one TestForge document (by session_id or share_id) if caller p may view it.
func (d *DB) GetTestForgeDocument(ctx context.Context, p Principal, idOrShareID string) (TestForgeDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return TestForgeDocument{}, ErrNotFound
	}
	var doc TestForgeDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+testforgeDocCols+`
			FROM plugin_testforge_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanTestForgeDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return TestForgeDocument{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_testforge_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewTestForgeDoc(ctx, p, doc) {
		return TestForgeDocument{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicTestForgeDocument resolves a publicly shared TestForge suite (visibility == 'public')
// across organizations by session_id or share_id.
func (d *DB) GetPublicTestForgeDocument(ctx context.Context, idOrShareID string) (TestForgeDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return TestForgeDocument{}, ErrNotFound
	}
	var doc TestForgeDocument
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+testforgeDocCols+`
			FROM plugin_testforge_documents
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanTestForgeDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return TestForgeDocument{}, err
	}
	return doc, nil
}

// ListTestForgeDocuments lists visible TestForge suites for caller p matching f.
func (d *DB) ListTestForgeDocuments(ctx context.Context, p Principal, f TestForgeFilter) ([]TestForgeDocument, error) {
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
	cols := testforgeDocCols
	if f.SummaryOnly {
		cols = testforgeDocSummaryCols
	}
	var raw []TestForgeDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_testforge_documents WHERE org_id = ?`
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
			q += ` AND (lower(title) LIKE ? OR lower(tldr) LIKE ? OR lower(verdict) LIKE ? OR lower(primary_stack) LIKE ? OR lower(markdown) LIKE ? OR lower(playwright_spec) LIKE ? OR lower(unit_test_code) LIKE ? OR lower(git_repo) LIKE ? OR lower(session_id) LIKE ?)`
			args = append(args, like, like, like, like, like, like, like, like, like)
		}
		q += ` ORDER BY updated_unix DESC, session_id DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanTestForgeDoc(rows)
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
	out := make([]TestForgeDocument, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListSessionDoc(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view, false) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_testforge_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// TestForgeStatusMap returns session_id -> TestForgeDocument summary (status, revision, score, verdict, counts)
// for a batch of session IDs in p.OrgID so /app/sessions and /app/runs can show inline TestForge badges.
func (d *DB) TestForgeStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]TestForgeDocument {
	out := map[string]TestForgeDocument{}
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
			SELECT org_id, session_id, session_revision, status, owner_email, visibility, discoverability, score, verdict, e2e_count, unit_count, regression_count, primary_stack
			FROM plugin_testforge_documents
			WHERE org_id = ? AND session_id IN (`+inClause+`)`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc TestForgeDocument
			if err := rows.Scan(&doc.OrgID, &doc.SessionID, &doc.SessionRevision, &doc.Status, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.Score, &doc.Verdict, &doc.E2ECount, &doc.UnitCount, &doc.RegressionCount, &doc.PrimaryStack); err != nil {
				return err
			}
			if d.canViewTestForgeDoc(ctx, p, doc) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}

// ListRecentTestForgeActivity returns TestForge suites updated since sinceUnixNano in p.OrgID.
func (d *DB) ListRecentTestForgeActivity(ctx context.Context, p Principal, sinceUnixNano int64, limit int) ([]TestForgeDocument, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []TestForgeDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+testforgeDocCols+`
			FROM plugin_testforge_documents
			WHERE org_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanTestForgeDoc(rows)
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
	out := make([]TestForgeDocument, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewTestForgeDoc(ctx, p, doc) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
