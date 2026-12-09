package tenant

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// MemoryEmbedDim is the standard embedding dimensionality stored in memory_chunks
// (matching Vertex AI text-embedding-005 / gemini-embedding-001 truncated to 768 dims).
const MemoryEmbedDim = 768

// MemoryChunk represents one high-signal searchable memory unit in the Shared Team Brain.
type MemoryChunk struct {
	OrgID           string
	ChunkID         string
	SourceKind      string // run, lore, lastlook, debtradar, stride, schemawatch, aegis, shiplog, guidecraft, skilled
	SourceID        string
	RunID           string
	SessionID       string
	ShareID         string
	OwnerEmail      string
	Visibility      string
	Discoverability string
	GitRepo         string
	GitBranch       string
	Harness         string
	Model           string
	Section         string // summary, errors_fixes, decisions_diffs, notes, overview, findings
	Title           string
	Content         string
	ContentHash     string
	StepHref        string
	EmbeddingModel  string
	EmbeddingDim    int
	Embedding       []float32 // optional runtime slice; encoded to EmbeddingBlob on write
	EmbeddingBlob   []byte    // IEEE-754 float16 little-endian bytes (2 bytes/dim)
	CreatedAt       string
	CreatedUnix     int64
	UpdatedUnix     int64
}

// MemorySearchFilter narrows Team Brain recall by repo, source kind, or session.
type MemorySearchFilter struct {
	Repo       string
	SourceKind string // "", "all", "run", "plugin", or specific plugin id (e.g. "lore", "lastlook")
	SessionID  string
	Mine       bool
}

// MemorySearchHit is one ranked chunk returned by lexical or vector search.
type MemorySearchHit struct {
	Chunk MemoryChunk
	Score float64
}

// MemoryStats summarizes the indexed Shared Team Brain footprint visible to a principal.
type MemoryStats struct {
	TotalChunks   int      `json:"total_chunks"`
	IndexedRuns   int      `json:"indexed_runs"`
	IndexedDocs   int      `json:"indexed_docs"`
	Repos         []string `json:"repos,omitempty"`
	NativeVector  bool     `json:"native_vector"`
	LastIndexedAt string   `json:"last_indexed_at,omitempty"`
}

const (
	pgVecUnknown int32 = 0
	pgVecNone    int32 = 1
	pgVecHalf    int32 = 2
	pgVecFull    int32 = 3
)

// HasPGVector reports whether this Postgres database has pgvector installed and
// the memory_chunks.embedding_vec column provisioned for native HNSW search.
func (d *DB) HasPGVector(ctx context.Context) bool {
	return d.pgVectorKind(ctx) >= pgVecHalf
}

func (d *DB) pgVectorKind(ctx context.Context) int32 {
	if d == nil || !d.postgres {
		return pgVecNone
	}
	if st := d.pgVectorState.Load(); st != pgVecUnknown {
		return st
	}
	var typ string
	err := d.sql.QueryRowContext(ctx, `
		SELECT COALESCE(format_type(a.atttypid, a.atttypmod), '')
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relname = 'memory_chunks'
		  AND a.attname = 'embedding_vec' AND NOT a.attisdropped`).Scan(&typ)
	if err != nil || typ == "" {
		d.pgVectorState.Store(pgVecNone)
		return pgVecNone
	}
	low := strings.ToLower(typ)
	switch {
	case strings.HasPrefix(low, "halfvec"):
		d.pgVectorState.Store(pgVecHalf)
		return pgVecHalf
	case strings.HasPrefix(low, "vector"):
		d.pgVectorState.Store(pgVecFull)
		return pgVecFull
	default:
		d.pgVectorState.Store(pgVecNone)
		return pgVecNone
	}
}

// ensureSQLiteMemorySearch creates the FTS5 table and sync triggers for memory_chunks.
func (d *DB) ensureSQLiteMemorySearch(ctx context.Context) error {
	if d.postgres {
		return nil
	}
	const fts = "memory_chunks_fts"
	cols := []string{"title", "section", "content", "git_repo", "git_branch", "harness", "model", "source_kind"}
	var n int
	if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, fts).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		stale := false
		var ftsColCount int
		if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(1) FROM pragma_table_info('`+fts+`')`).Scan(&ftsColCount); err == nil && ftsColCount != len(cols) {
			stale = true
		}
		if stale {
			for _, drop := range []string{
				`DROP TRIGGER IF EXISTS ` + fts + `_ai`,
				`DROP TRIGGER IF EXISTS ` + fts + `_ad`,
				`DROP TRIGGER IF EXISTS ` + fts + `_au`,
				`DROP TABLE IF EXISTS ` + fts,
			} {
				if _, err := d.sql.ExecContext(ctx, drop); err != nil {
					return err
				}
			}
			n = 0
		}
	}
	colStr := strings.Join(cols, ", ")
	newCols := prefixed("new.", cols)
	oldCols := prefixed("old.", cols)
	stmts := []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS ` + fts + ` USING fts5(` + colStr + `, content='memory_chunks', content_rowid='rowid', tokenize='unicode61 remove_diacritics 2')`,
		`CREATE TRIGGER IF NOT EXISTS ` + fts + `_ai AFTER INSERT ON memory_chunks BEGIN
			INSERT INTO ` + fts + `(rowid, ` + colStr + `) VALUES (new.rowid, ` + newCols + `);
		END`,
		`CREATE TRIGGER IF NOT EXISTS ` + fts + `_ad AFTER DELETE ON memory_chunks BEGIN
			INSERT INTO ` + fts + `(` + fts + `, rowid, ` + colStr + `) VALUES ('delete', old.rowid, ` + oldCols + `);
		END`,
		`CREATE TRIGGER IF NOT EXISTS ` + fts + `_au AFTER UPDATE OF ` + colStr + ` ON memory_chunks BEGIN
			INSERT INTO ` + fts + `(` + fts + `, rowid, ` + colStr + `) VALUES ('delete', old.rowid, ` + oldCols + `);
			INSERT INTO ` + fts + `(rowid, ` + colStr + `) VALUES (new.rowid, ` + newCols + `);
		END`,
	}
	if n == 0 {
		stmts = append(stmts, `INSERT INTO `+fts+`(`+fts+`) VALUES ('rebuild')`)
	}
	for _, stmt := range stmts {
		if _, err := d.sql.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// MemoryChunkHashes returns chunk_id -> content_hash for an existing indexed source
// so callers can skip re-embedding unchanged chunks.
func (d *DB) MemoryChunkHashes(ctx context.Context, orgID, sourceKind, sourceID string) (map[string]string, error) {
	out := make(map[string]string)
	if strings.TrimSpace(orgID) == "" || strings.TrimSpace(sourceKind) == "" || strings.TrimSpace(sourceID) == "" {
		return out, nil
	}
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT chunk_id, content_hash FROM memory_chunks
			WHERE org_id = ? AND source_kind = ? AND source_id = ?`), orgID, sourceKind, sourceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, hash string
			if err := rows.Scan(&cid, &hash); err != nil {
				return err
			}
			out[cid] = hash
		}
		return rows.Err()
	})
	return out, err
}

// UpsertMemoryChunks atomically replaces/updates all chunks belonging to (orgID, sourceKind, sourceID).
func (d *DB) UpsertMemoryChunks(ctx context.Context, orgID, sourceKind, sourceID string, chunks []MemoryChunk) error {
	orgID = strings.TrimSpace(orgID)
	sourceKind = strings.TrimSpace(sourceKind)
	sourceID = strings.TrimSpace(sourceID)
	if orgID == "" || sourceKind == "" || sourceID == "" {
		return nil
	}
	pgVecKind := d.pgVectorKind(ctx)
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	keep := make(map[string]bool, len(chunks))
	for _, c := range chunks {
		if c.ChunkID != "" {
			keep[c.ChunkID] = true
		}
	}
	// Remove stale chunks for this source that are no longer produced.
	rows, err := tx.QueryContext(ctx, d.rebind(`
		SELECT chunk_id FROM memory_chunks
		WHERE org_id = ? AND source_kind = ? AND source_id = ?`), orgID, sourceKind, sourceID)
	if err != nil {
		return err
	}
	var toDelete []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			rows.Close()
			return err
		}
		if !keep[cid] {
			toDelete = append(toDelete, cid)
		}
	}
	rows.Close()
	for _, cid := range toDelete {
		if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM memory_chunks WHERE org_id = ? AND chunk_id = ?`), orgID, cid); err != nil {
			return err
		}
	}

	nowUnix := time.Now().UTC().UnixNano()
	for _, c := range chunks {
		if strings.TrimSpace(c.ChunkID) == "" || strings.TrimSpace(c.Content) == "" {
			continue
		}
		vis := c.Visibility
		if vis == "" {
			vis = "private"
		}
		disc := c.Discoverability
		if disc == "" {
			disc = "hidden"
		}
		blob := c.EmbeddingBlob
		dim := c.EmbeddingDim
		if len(blob) == 0 && len(c.Embedding) > 0 {
			blob = EncodeHalfVec(c.Embedding)
			dim = len(c.Embedding)
		}
		if dim == 0 && len(blob) > 0 {
			dim = len(blob) / 2
		}
		upd := c.UpdatedUnix
		if upd == 0 {
			upd = nowUnix
		}
		createdAt := c.CreatedAt
		if createdAt == "" {
			createdAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		createdUnix := c.CreatedUnix
		if createdUnix == 0 {
			createdUnix = upd
		}

		if pgVecKind >= pgVecHalf {
			vec := c.Embedding
			if len(vec) == 0 && len(blob) > 0 {
				vec = DecodeHalfVec(blob)
			}
			var vecLit any
			if len(vec) == MemoryEmbedDim {
				vecLit = FormatPGVector(vec)
			}
			cast := "halfvec"
			if pgVecKind == pgVecFull {
				cast = "vector"
			}
			q := `
				INSERT INTO memory_chunks (
					org_id, chunk_id, source_kind, source_id, run_id, session_id, share_id,
					owner_email, visibility, discoverability, git_repo, git_branch, harness, model,
					section, title, content, content_hash, step_href, embedding_model, embedding_dim,
					embedding_blob, embedding_vec, created_at, created_unix, updated_unix
				) VALUES (
					$1, $2, $3, $4, $5, $6, $7,
					$8, $9, $10, $11, $12, $13, $14,
					$15, $16, $17, $18, $19, $20, $21,
					$22, $23::` + cast + `, $24, $25, $26
				)
				ON CONFLICT (org_id, chunk_id) DO UPDATE SET
					source_kind = excluded.source_kind,
					source_id = excluded.source_id,
					run_id = excluded.run_id,
					session_id = excluded.session_id,
					share_id = excluded.share_id,
					owner_email = excluded.owner_email,
					visibility = excluded.visibility,
					discoverability = excluded.discoverability,
					git_repo = excluded.git_repo,
					git_branch = excluded.git_branch,
					harness = excluded.harness,
					model = excluded.model,
					section = excluded.section,
					title = excluded.title,
					content = excluded.content,
					content_hash = excluded.content_hash,
					step_href = excluded.step_href,
					embedding_model = excluded.embedding_model,
					embedding_dim = excluded.embedding_dim,
					embedding_blob = excluded.embedding_blob,
					embedding_vec = excluded.embedding_vec,
					updated_unix = excluded.updated_unix`
			if _, err := tx.ExecContext(ctx, q,
				orgID, c.ChunkID, sourceKind, sourceID, c.RunID, c.SessionID, c.ShareID,
				c.OwnerEmail, vis, disc, c.GitRepo, c.GitBranch, c.Harness, c.Model,
				c.Section, c.Title, c.Content, c.ContentHash, c.StepHref, c.EmbeddingModel, dim,
				blob, vecLit, createdAt, createdUnix, upd); err != nil {
				return err
			}
			continue
		}

		q := d.rebind(`
			INSERT INTO memory_chunks (
				org_id, chunk_id, source_kind, source_id, run_id, session_id, share_id,
				owner_email, visibility, discoverability, git_repo, git_branch, harness, model,
				section, title, content, content_hash, step_href, embedding_model, embedding_dim,
				embedding_blob, created_at, created_unix, updated_unix
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org_id, chunk_id) DO UPDATE SET
				source_kind = excluded.source_kind,
				source_id = excluded.source_id,
				run_id = excluded.run_id,
				session_id = excluded.session_id,
				share_id = excluded.share_id,
				owner_email = excluded.owner_email,
				visibility = excluded.visibility,
				discoverability = excluded.discoverability,
				git_repo = excluded.git_repo,
				git_branch = excluded.git_branch,
				harness = excluded.harness,
				model = excluded.model,
				section = excluded.section,
				title = excluded.title,
				content = excluded.content,
				content_hash = excluded.content_hash,
				step_href = excluded.step_href,
				embedding_model = excluded.embedding_model,
				embedding_dim = excluded.embedding_dim,
				embedding_blob = excluded.embedding_blob,
				updated_unix = excluded.updated_unix`)
		if _, err := tx.ExecContext(ctx, q,
			orgID, c.ChunkID, sourceKind, sourceID, c.RunID, c.SessionID, c.ShareID,
			c.OwnerEmail, vis, disc, c.GitRepo, c.GitBranch, c.Harness, c.Model,
			c.Section, c.Title, c.Content, c.ContentHash, c.StepHref, c.EmbeddingModel, dim,
			blob, createdAt, createdUnix, upd); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteMemorySource removes all indexed chunks for one source.
func (d *DB) DeleteMemorySource(ctx context.Context, orgID, sourceKind, sourceID string) error {
	if strings.TrimSpace(orgID) == "" || strings.TrimSpace(sourceKind) == "" || strings.TrimSpace(sourceID) == "" {
		return nil
	}
	return d.execOrg(ctx, orgID, `DELETE FROM memory_chunks WHERE org_id = ? AND source_kind = ? AND source_id = ?`, orgID, sourceKind, sourceID)
}

// SyncMemoryFromRun keeps memory_chunks visibility & discoverability in lockstep with a run.
func (d *DB) SyncMemoryFromRun(ctx context.Context, orgID, runID, visibility, discoverability string) {
	if d == nil || strings.TrimSpace(orgID) == "" || strings.TrimSpace(runID) == "" {
		return
	}
	_ = d.execOrg(ctx, orgID, `
		UPDATE memory_chunks SET visibility = ?, discoverability = ?, updated_unix = ?
		WHERE org_id = ? AND run_id = ?`, visibility, discoverability, time.Now().UTC().UnixNano(), orgID, runID)
}

// SyncMemoryFromSessionRuns synchronizes session-level memory chunks after session access changes.
func (d *DB) SyncMemoryFromSessionRuns(ctx context.Context, orgID, sessionID string) {
	if d == nil || strings.TrimSpace(orgID) == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	runs, err := d.listRunsFast(ctx, orgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND (runs.session_id = ? OR runs.conversation_id = ?) ORDER BY runs.created_unix DESC LIMIT 10`, orgID, sessionID, sessionID)
	if err != nil || len(runs) == 0 {
		return
	}
	vis, disc := runs[0].Visibility, runs[0].Discoverability
	now := time.Now().UTC().UnixNano()
	_ = d.execOrg(ctx, orgID, `
		UPDATE memory_chunks SET visibility = ?, discoverability = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`, vis, disc, now, orgID, sessionID)
}

// visibleMemoryPredicate mirrors visibleSteps() so Team Brain never leaks private,
// squad-only, or team-only runs or plugin documents across org/team/squad boundaries.
func visibleMemoryPredicate(p Principal, mine bool) (string, []any) {
	me := strings.ToLower(strings.TrimSpace(p.Email))
	const sharedSquad = `(lower(m.owner_email) = ? OR EXISTS (SELECT 1 FROM squad_members sm1 JOIN squad_members sm2 ON sm1.org_id = sm2.org_id AND sm1.squad_id = sm2.squad_id WHERE sm1.org_id = m.org_id AND lower(sm1.email) = lower(m.owner_email) AND lower(sm2.email) = ?))`
	const sharedTeam = `(lower(m.owner_email) = ? OR EXISTS (SELECT 1 FROM team_members tm1 JOIN team_members tm2 ON tm1.org_id = tm2.org_id AND tm1.team_id = tm2.team_id WHERE tm1.org_id = m.org_id AND lower(tm1.email) = lower(m.owner_email) AND lower(tm2.email) = ?))`
	const squadDisc = `m.discoverability = 'squad' AND m.visibility IN ('squad', 'team', 'org', 'public') AND ` + sharedSquad
	const teamDisc = `m.discoverability = 'team' AND m.visibility IN ('team', 'org', 'public') AND ` + sharedTeam
	const orgDisc = `m.discoverability = 'org' AND m.visibility IN ('org', 'public')`

	if mine {
		return `lower(m.owner_email) = ?`, []any{me}
	}
	// Org-scoped headless API keys without an associated owner email can read org-discoverable
	// memory plus unowned org docs (e.g. repo-level Lore pages with owner_email = '').
	if me == "" && p.KeyID != "" && !p.Session {
		return `(m.owner_email = '' OR (` + orgDisc + `))`, nil
	}
	return `(lower(m.owner_email) = ? OR (m.owner_email = '' AND (` + orgDisc + `)) OR (` + orgDisc + `) OR (` + teamDisc + `) OR (` + squadDisc + `))`,
		[]any{me, me, me, me, me}
}

func appendMemoryFilterClauses(q *strings.Builder, args *[]any, f MemorySearchFilter) {
	if repo := strings.TrimSpace(f.Repo); repo != "" {
		q.WriteString(` AND lower(m.git_repo) LIKE ?`)
		*args = append(*args, "%"+strings.ToLower(repo)+"%")
	}
	if sid := strings.TrimSpace(f.SessionID); sid != "" {
		q.WriteString(` AND m.session_id = ?`)
		*args = append(*args, sid)
	}
	sk := strings.ToLower(strings.TrimSpace(f.SourceKind))
	if sk == "adr" {
		sk = PluginLore
	}
	switch sk {
	case "", "all":
	case "plugin", "plugins":
		q.WriteString(` AND m.source_kind <> 'run'`)
	default:
		q.WriteString(` AND lower(m.source_kind) = ?`)
		*args = append(*args, sk)
	}
}

const memoryChunkSelectCols = `
	m.org_id, m.chunk_id, m.source_kind, m.source_id, m.run_id, m.session_id, m.share_id,
	m.owner_email, m.visibility, m.discoverability, m.git_repo, m.git_branch, m.harness, m.model,
	m.section, m.title, m.content, m.content_hash, m.step_href, m.embedding_model, m.embedding_dim,
	m.created_at, m.created_unix, m.updated_unix`

func scanMemoryChunk(scan func(dest ...any) error) (MemoryChunk, error) {
	var c MemoryChunk
	err := scan(
		&c.OrgID, &c.ChunkID, &c.SourceKind, &c.SourceID, &c.RunID, &c.SessionID, &c.ShareID,
		&c.OwnerEmail, &c.Visibility, &c.Discoverability, &c.GitRepo, &c.GitBranch, &c.Harness, &c.Model,
		&c.Section, &c.Title, &c.Content, &c.ContentHash, &c.StepHref, &c.EmbeddingModel, &c.EmbeddingDim,
		&c.CreatedAt, &c.CreatedUnix, &c.UpdatedUnix,
	)
	return c, err
}

var memoryStopWords = map[string]bool{
	"a": true, "an": true, "the": true, "and": true, "or": true, "but": true, "in": true, "on": true,
	"at": true, "to": true, "for": true, "of": true, "with": true, "by": true, "from": true, "as": true,
	"is": true, "are": true, "was": true, "were": true, "be": true, "been": true, "being": true,
	"do": true, "does": true, "did": true, "has": true, "have": true, "had": true, "can": true,
	"could": true, "would": true, "should": true, "will": true, "may": true, "might": true,
	"what": true, "why": true, "how": true, "when": true, "where": true, "who": true, "which": true,
	"we": true, "our": true, "us": true, "you": true, "your": true, "i": true, "my": true, "me": true,
	"it": true, "its": true, "this": true, "that": true, "these": true, "those": true, "there": true,
	"any": true, "some": true, "about": true, "into": true, "out": true, "up": true, "last": true,
}

// MemoryQueryTerms extracts content tokens from a natural-language question for lexical matching.
func MemoryQueryTerms(query string) []string {
	raw := strings.FieldsFunc(strings.ToLower(cleanQuery(query)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var out []string
	seen := map[string]bool{}
	for _, w := range raw {
		if len(w) < 2 || memoryStopWords[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
		if len(out) >= 12 {
			break
		}
	}
	if len(out) == 0 {
		for _, w := range raw {
			if len(w) == 0 || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
			if len(out) >= 6 {
				break
			}
		}
	}
	return out
}

// LexicalSearchMemory performs full-text search over visible memory_chunks using
// Postgres tsvector GIN + ts_rank_cd or SQLite FTS5 + bm25.
func (d *DB) LexicalSearchMemory(ctx context.Context, p Principal, query string, f MemorySearchFilter, limit int) ([]MemorySearchHit, error) {
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	terms := MemoryQueryTerms(query)
	if len(terms) == 0 {
		return nil, nil
	}
	visSQL, visArgs := visibleMemoryPredicate(p, f.Mine)
	var out []MemorySearchHit

	if d.postgres {
		orParts := make([]string, 0, len(terms))
		for _, t := range terms {
			if pTerm := pgTSQueryTerm(t, true); pTerm != "" {
				orParts = append(orParts, pTerm)
			}
		}
		if len(orParts) == 0 {
			return nil, nil
		}
		tsq := strings.Join(orParts, " | ")
		var q strings.Builder
		args := []any{tsq, p.OrgID}
		q.WriteString(`SELECT ` + memoryChunkSelectCols + `, ts_rank_cd(m.search_tsv, to_tsquery('simple', ?)) AS rank_score`)
		q.WriteString(` FROM memory_chunks m WHERE m.org_id = ? AND (` + visSQL + `)`)
		args = append(args, visArgs...)
		appendMemoryFilterClauses(&q, &args, f)
		q.WriteString(` AND m.search_tsv @@ to_tsquery('simple', ?)`)
		args = append(args, tsq)
		q.WriteString(` ORDER BY rank_score DESC, m.updated_unix DESC LIMIT ?`)
		args = append(args, limit)

		err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
			rows, err := qx.QueryContext(ctx, d.rebind(q.String()), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var c MemoryChunk
				var score float64
				if err := rows.Scan(
					&c.OrgID, &c.ChunkID, &c.SourceKind, &c.SourceID, &c.RunID, &c.SessionID, &c.ShareID,
					&c.OwnerEmail, &c.Visibility, &c.Discoverability, &c.GitRepo, &c.GitBranch, &c.Harness, &c.Model,
					&c.Section, &c.Title, &c.Content, &c.ContentHash, &c.StepHref, &c.EmbeddingModel, &c.EmbeddingDim,
					&c.CreatedAt, &c.CreatedUnix, &c.UpdatedUnix, &score,
				); err != nil {
					return err
				}
				out = append(out, MemorySearchHit{Chunk: c, Score: score})
			}
			return rows.Err()
		})
		return out, err
	}

	// SQLite FTS5 OR query ranked by bm25 (more negative = stronger match).
	ftsParts := make([]string, 0, len(terms))
	for _, t := range terms {
		ftsParts = append(ftsParts, `"`+strings.ReplaceAll(t, `"`, `""`)+`"*`)
	}
	ftsQ := strings.Join(ftsParts, " OR ")
	var q strings.Builder
	args := []any{p.OrgID}
	q.WriteString(`SELECT ` + memoryChunkSelectCols + `, (-bm25(memory_chunks_fts)) AS rank_score`)
	q.WriteString(` FROM memory_chunks_fts JOIN memory_chunks m ON m.rowid = memory_chunks_fts.rowid`)
	q.WriteString(` WHERE m.org_id = ? AND (` + visSQL + `)`)
	args = append(args, visArgs...)
	appendMemoryFilterClauses(&q, &args, f)
	q.WriteString(` AND memory_chunks_fts MATCH ?`)
	args = append(args, ftsQ)
	q.WriteString(` ORDER BY rank_score DESC, m.updated_unix DESC LIMIT ?`)
	args = append(args, limit)

	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q.String()), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c MemoryChunk
			var score float64
			if err := rows.Scan(
				&c.OrgID, &c.ChunkID, &c.SourceKind, &c.SourceID, &c.RunID, &c.SessionID, &c.ShareID,
				&c.OwnerEmail, &c.Visibility, &c.Discoverability, &c.GitRepo, &c.GitBranch, &c.Harness, &c.Model,
				&c.Section, &c.Title, &c.Content, &c.ContentHash, &c.StepHref, &c.EmbeddingModel, &c.EmbeddingDim,
				&c.CreatedAt, &c.CreatedUnix, &c.UpdatedUnix, &score,
			); err != nil {
				return err
			}
			out = append(out, MemorySearchHit{Chunk: c, Score: score})
		}
		return rows.Err()
	})
	return out, err
}

// VectorSearchMemory performs cosine similarity retrieval over visible memory_chunks.
// On Postgres with pgvector enabled, it uses the native HNSW cosine index with iterative
// scan (pgvector 0.8+) inside the org RLS transaction. On SQLite (or Postgres without
// pgvector), it decodes compact float16 blobs and computes exact cosine similarity in Go.
func (d *DB) VectorSearchMemory(ctx context.Context, p Principal, queryVec []float32, f MemorySearchFilter, limit int) ([]MemorySearchHit, error) {
	if len(queryVec) == 0 {
		return nil, nil
	}
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	visSQL, visArgs := visibleMemoryPredicate(p, f.Mine)

	if kind := d.pgVectorKind(ctx); kind >= pgVecHalf && len(queryVec) == MemoryEmbedDim {
		cast := "halfvec"
		if kind == pgVecFull {
			cast = "vector"
		}
		vecLit := FormatPGVector(queryVec)
		tx, err := d.begin(ctx, p.OrgID)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		// Enable pgvector 0.8+ iterative index scans for RLS/visibility-filtered HNSW queries when supported.
		if _, err := tx.ExecContext(ctx, `SAVEPOINT sp_hnsw_iter`); err == nil {
			if _, err := tx.ExecContext(ctx, `SET LOCAL hnsw.iterative_scan = relaxed_order`); err != nil {
				_, _ = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT sp_hnsw_iter`)
			}
			_, _ = tx.ExecContext(ctx, `RELEASE SAVEPOINT sp_hnsw_iter`)
		}
		var q strings.Builder
		args := []any{vecLit, p.OrgID}
		q.WriteString(`SELECT ` + memoryChunkSelectCols + `, (1.0 - (m.embedding_vec <=> ?::` + cast + `)) AS sim_score`)
		q.WriteString(` FROM memory_chunks m WHERE m.org_id = ? AND m.embedding_vec IS NOT NULL AND (` + visSQL + `)`)
		args = append(args, visArgs...)
		appendMemoryFilterClauses(&q, &args, f)
		q.WriteString(` ORDER BY m.embedding_vec <=> ?::` + cast + ` ASC LIMIT ?`)
		args = append(args, vecLit, limit)

		rows, err := tx.QueryContext(ctx, d.rebind(q.String()), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []MemorySearchHit
		for rows.Next() {
			var c MemoryChunk
			var sim float64
			if err := rows.Scan(
				&c.OrgID, &c.ChunkID, &c.SourceKind, &c.SourceID, &c.RunID, &c.SessionID, &c.ShareID,
				&c.OwnerEmail, &c.Visibility, &c.Discoverability, &c.GitRepo, &c.GitBranch, &c.Harness, &c.Model,
				&c.Section, &c.Title, &c.Content, &c.ContentHash, &c.StepHref, &c.EmbeddingModel, &c.EmbeddingDim,
				&c.CreatedAt, &c.CreatedUnix, &c.UpdatedUnix, &sim,
			); err != nil {
				return nil, err
			}
			out = append(out, MemorySearchHit{Chunk: c, Score: sim})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return out, tx.Commit()
	}

	// Portable exact float16 cosine scan (SQLite or Postgres without pgvector).
	const maxCandidates = 5000
	var q strings.Builder
	args := []any{p.OrgID}
	q.WriteString(`SELECT ` + memoryChunkSelectCols + `, m.embedding_blob`)
	q.WriteString(` FROM memory_chunks m WHERE m.org_id = ? AND m.embedding_blob IS NOT NULL AND m.embedding_dim > 0 AND (` + visSQL + `)`)
	args = append(args, visArgs...)
	appendMemoryFilterClauses(&q, &args, f)
	q.WriteString(` ORDER BY m.updated_unix DESC LIMIT ?`)
	args = append(args, maxCandidates)

	var scored []MemorySearchHit
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q.String()), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c MemoryChunk
			var blob []byte
			if err := rows.Scan(
				&c.OrgID, &c.ChunkID, &c.SourceKind, &c.SourceID, &c.RunID, &c.SessionID, &c.ShareID,
				&c.OwnerEmail, &c.Visibility, &c.Discoverability, &c.GitRepo, &c.GitBranch, &c.Harness, &c.Model,
				&c.Section, &c.Title, &c.Content, &c.ContentHash, &c.StepHref, &c.EmbeddingModel, &c.EmbeddingDim,
				&c.CreatedAt, &c.CreatedUnix, &c.UpdatedUnix, &blob,
			); err != nil {
				return err
			}
			if len(blob) != len(queryVec)*2 {
				continue
			}
			sim := CosineSimHalfBlob(queryVec, blob)
			if math.IsNaN(sim) || math.IsInf(sim, 0) {
				continue
			}
			scored = append(scored, MemorySearchHit{Chunk: c, Score: sim})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		return scored[i].Chunk.UpdatedUnix > scored[j].Chunk.UpdatedUnix
	})
	if len(scored) > limit {
		scored = scored[:limit]
	}
	return scored, nil
}

// MemoryStatsForOrg returns counts and distinct repositories of visible memory chunks.
func (d *DB) MemoryStatsForOrg(ctx context.Context, p Principal) (MemoryStats, error) {
	stats := MemoryStats{
		NativeVector: d.HasPGVector(ctx),
	}
	visSQL, visArgs := visibleMemoryPredicate(p, false)
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		var maxUnix sql.NullInt64
		args := append([]any{p.OrgID}, visArgs...)
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT
				COUNT(1),
				COUNT(DISTINCT CASE WHEN m.source_kind = 'run' THEN m.source_id END),
				COUNT(DISTINCT CASE WHEN m.source_kind <> 'run' THEN m.source_kind || ':' || m.source_id END),
				MAX(m.updated_unix)
			FROM memory_chunks m
			WHERE m.org_id = ? AND (`+visSQL+`)`), args...).Scan(
			&stats.TotalChunks, &stats.IndexedRuns, &stats.IndexedDocs, &maxUnix,
		)
		if err != nil {
			return err
		}
		if maxUnix.Valid && maxUnix.Int64 > 0 {
			stats.LastIndexedAt = time.Unix(0, maxUnix.Int64).UTC().Format(time.RFC3339)
		}
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT m.git_repo FROM memory_chunks m
			WHERE m.org_id = ? AND m.git_repo <> '' AND (`+visSQL+`)
			ORDER BY m.git_repo LIMIT 50`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var repo string
			if err := rows.Scan(&repo); err == nil && strings.TrimSpace(repo) != "" {
				stats.Repos = append(stats.Repos, repo)
			}
		}
		return rows.Err()
	})
	return stats, err
}

// GetRunForWorker loads one run inside orgID for background indexing (no caller visibility restriction;
// visibility is stored on the resulting memory_chunks and enforced at query time).
func (d *DB) GetRunForWorker(ctx context.Context, orgID, runID string) (RunMeta, error) {
	return d.scanRun(ctx, orgID, d.rebind(`SELECT `+runSelect+` FROM runs WHERE runs.org_id = ? AND runs.id = ?`), orgID, runID)
}

// ListRecentRunsForMemory returns recent finalized (or active non-empty) run IDs in orgID for backfill indexing.
func (d *DB) ListRecentRunsForMemory(ctx context.Context, orgID string, limit int) ([]string, error) {
	if limit < 1 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	var ids []string
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id FROM runs
			WHERE org_id = ? AND (finalized = 1 OR prompt <> '' OR event_count > 0)
			ORDER BY created_unix DESC, id DESC LIMIT ?`), orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

// MemoryPluginRow is a lightweight view of a completed 1st-party plugin document for Team Brain indexing.
type MemoryPluginRow struct {
	PluginID        string
	SourceID        string
	SessionID       string
	ShareID         string
	OwnerEmail      string
	Visibility      string
	Discoverability string
	GitRepo         string
	GitBranch       string
	Harness         string
	Model           string
	Title           string
	Summary         string
	Verdict         string
	Markdown        string
	Href            string
	CreatedAt       string
	UpdatedUnix     int64
}

// ListPluginDocsForMemory loads recent ready plugin documents across orgID for Team Brain indexing.
func (d *DB) ListPluginDocsForMemory(ctx context.Context, orgID string, limitPerPlugin int) ([]MemoryPluginRow, error) {
	if limitPerPlugin < 1 {
		limitPerPlugin = 50
	}
	if limitPerPlugin > 200 {
		limitPerPlugin = 200
	}
	var out []MemoryPluginRow
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		// 1. ADR records (on-demand Architecture Decision Records in plugin_lore_syncs)
		// plus any legacy Lore pages retained for historical recall.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, repo_key, git_branch, harness, model_name, title, summary, markdown, created_at, updated_unix
			FROM plugin_lore_syncs
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "lore"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Verdict = "ADR"
					r.Href = "/app/marketplace/adr/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT repo_key, slug, share_id, owner_email, visibility, discoverability, title, category, summary, markdown, created_at, updated_unix
			FROM plugin_lore_pages
			WHERE org_id = ?
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var repoKey, slug, shareID, owner, vis, disc, title, cat, summary, md, createdAt string
				var upd int64
				if rows.Scan(&repoKey, &slug, &shareID, &owner, &vis, &disc, &title, &cat, &summary, &md, &createdAt, &upd) == nil {
					href := "/app/marketplace/adr?repo=" + repoKey + "&page=" + slug
					if shareID != "" {
						href = "/app/marketplace/adr/" + shareID
					}
					out = append(out, MemoryPluginRow{
						PluginID: "lore", SourceID: repoKey + "/" + slug, ShareID: shareID,
						OwnerEmail: owner, Visibility: vis, Discoverability: disc,
						GitRepo: repoKey, Title: title, Summary: summary, Verdict: cat,
						Markdown: md, Href: href, CreatedAt: createdAt, UpdatedUnix: upd,
					})
				}
			}
			rows.Close()
		}

		// 2. LastLook pre-merge reviews.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
			FROM plugin_lastlook_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "lastlook"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/lastlook/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}

		// 3. DebtRadar shortcut scans.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
			FROM plugin_debtradar_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "debtradar"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/debtradar/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}

		// 4. Stride efficiency audits.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
			FROM plugin_stride_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "stride"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/stride/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}

		// 5. SchemaWatch contract checks.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
			FROM plugin_schemawatch_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "schemawatch"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/schemawatch/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}

		// 6. Aegis / Attest security & compliance audits.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT plugin_id, session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, summary, markdown, created_at, updated_unix
			FROM plugin_audit_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				if rows.Scan(&r.PluginID, &r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/" + r.PluginID + "/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}

		// 7. ShipLog releases.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, release_headline, summary, engineering_markdown, created_at, updated_unix
			FROM plugin_shiplog_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "shiplog"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/shiplog/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}

		// 8. GuideCraft walkthroughs.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, summary, markdown, created_at, updated_unix
			FROM plugin_guidecraft_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "guidecraft"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/guidecraft/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}

		// 9. Skilled reusable skills.
		if rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, summary, markdown, created_at, updated_unix
			FROM plugin_skilled_documents
			WHERE org_id = ? AND status = 'ready'
			ORDER BY updated_unix DESC LIMIT ?`), orgID, limitPerPlugin); err == nil {
			for rows.Next() {
				var r MemoryPluginRow
				r.PluginID = "skilled"
				if rows.Scan(&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix) == nil {
					r.SourceID = r.SessionID
					r.Href = "/app/marketplace/skilled/" + r.SessionID
					out = append(out, r)
				}
			}
			rows.Close()
		}
		return nil
	})
	return out, err
}

// GetPluginDocForMemory fetches a single completed plugin document for indexing by (pluginID, sessionIDOrKey).
func (d *DB) GetPluginDocForMemory(ctx context.Context, orgID, pluginID, targetID string) ([]MemoryPluginRow, error) {
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	targetID = strings.TrimSpace(targetID)
	if orgID == "" || pluginID == "" || targetID == "" {
		return nil, nil
	}
	var out []MemoryPluginRow
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		switch pluginID {
		case "lore", "adr":
			var syncRow MemoryPluginRow
			syncRow.PluginID = "lore"
			if serr := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, repo_key, git_branch, harness, model_name, title, summary, markdown, created_at, updated_unix
				FROM plugin_lore_syncs WHERE org_id = ? AND (session_id = ? OR share_id = ?) AND status = 'ready' LIMIT 1`), orgID, targetID, targetID).Scan(
				&syncRow.SessionID, &syncRow.ShareID, &syncRow.OwnerEmail, &syncRow.Visibility, &syncRow.Discoverability, &syncRow.GitRepo, &syncRow.GitBranch, &syncRow.Harness, &syncRow.Model, &syncRow.Title, &syncRow.Summary, &syncRow.Markdown, &syncRow.CreatedAt, &syncRow.UpdatedUnix); serr == nil {
				syncRow.SourceID = syncRow.SessionID
				syncRow.Verdict = "ADR"
				syncRow.Href = "/app/marketplace/adr/" + syncRow.SessionID
				out = append(out, syncRow)
			}
			rows, err := qx.QueryContext(ctx, d.rebind(`
				SELECT repo_key, slug, share_id, owner_email, visibility, discoverability, title, category, summary, markdown, created_at, updated_unix
				FROM plugin_lore_pages
				WHERE org_id = ? AND (last_session_id = ? OR slug = ? OR repo_key = ?)
				ORDER BY updated_unix DESC LIMIT 20`), orgID, targetID, targetID, targetID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var repoKey, slug, shareID, owner, vis, disc, title, cat, summary, md, createdAt string
				var upd int64
				if rows.Scan(&repoKey, &slug, &shareID, &owner, &vis, &disc, &title, &cat, &summary, &md, &createdAt, &upd) == nil {
					href := "/app/marketplace/adr?repo=" + repoKey + "&page=" + slug
					if shareID != "" {
						href = "/app/marketplace/adr/" + shareID
					}
					out = append(out, MemoryPluginRow{
						PluginID: "lore", SourceID: repoKey + "/" + slug, SessionID: targetID, ShareID: shareID,
						OwnerEmail: owner, Visibility: vis, Discoverability: disc,
						GitRepo: repoKey, Title: title, Summary: summary, Verdict: cat,
						Markdown: md, Href: href, CreatedAt: createdAt, UpdatedUnix: upd,
					})
				}
			}
		case "lastlook":
			var r MemoryPluginRow
			r.PluginID = "lastlook"
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
				FROM plugin_lastlook_documents WHERE org_id = ? AND session_id = ? AND status = 'ready'`), orgID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/lastlook/" + r.SessionID
				out = append(out, r)
			}
		case "debtradar":
			var r MemoryPluginRow
			r.PluginID = "debtradar"
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
				FROM plugin_debtradar_documents WHERE org_id = ? AND session_id = ? AND status = 'ready'`), orgID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/debtradar/" + r.SessionID
				out = append(out, r)
			}
		case "stride":
			var r MemoryPluginRow
			r.PluginID = "stride"
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
				FROM plugin_stride_documents WHERE org_id = ? AND session_id = ? AND status = 'ready'`), orgID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/stride/" + r.SessionID
				out = append(out, r)
			}
		case "schemawatch":
			var r MemoryPluginRow
			r.PluginID = "schemawatch"
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, tldr, markdown, created_at, updated_unix
				FROM plugin_schemawatch_documents WHERE org_id = ? AND session_id = ? AND status = 'ready'`), orgID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/schemawatch/" + r.SessionID
				out = append(out, r)
			}
		case "aegis", "attest":
			var r MemoryPluginRow
			r.PluginID = pluginID
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, summary, markdown, created_at, updated_unix
				FROM plugin_audit_documents WHERE org_id = ? AND plugin_id = ? AND session_id = ? AND status = 'ready'`), orgID, pluginID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/" + pluginID + "/" + r.SessionID
				out = append(out, r)
			}
		case "shiplog":
			var r MemoryPluginRow
			r.PluginID = "shiplog"
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, release_headline, summary, engineering_markdown, created_at, updated_unix
				FROM plugin_shiplog_documents WHERE org_id = ? AND session_id = ? AND status = 'ready'`), orgID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/shiplog/" + r.SessionID
				out = append(out, r)
			}
		case "guidecraft":
			var r MemoryPluginRow
			r.PluginID = "guidecraft"
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, summary, markdown, created_at, updated_unix
				FROM plugin_guidecraft_documents WHERE org_id = ? AND session_id = ? AND status = 'ready'`), orgID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/guidecraft/" + r.SessionID
				out = append(out, r)
			}
		case "skilled":
			var r MemoryPluginRow
			r.PluginID = "skilled"
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT session_id, share_id, owner_email, visibility, discoverability, git_repo, git_branch, harness, model_name, title, verdict, summary, markdown, created_at, updated_unix
				FROM plugin_skilled_documents WHERE org_id = ? AND session_id = ? AND status = 'ready'`), orgID, targetID).Scan(
				&r.SessionID, &r.ShareID, &r.OwnerEmail, &r.Visibility, &r.Discoverability, &r.GitRepo, &r.GitBranch, &r.Harness, &r.Model, &r.Title, &r.Verdict, &r.Summary, &r.Markdown, &r.CreatedAt, &r.UpdatedUnix)
			if err == nil {
				r.SourceID = r.SessionID
				r.Href = "/app/marketplace/skilled/" + r.SessionID
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

// --- Compact IEEE-754 float16 vector encoding & cosine math (zero external deps) ---

// EncodeHalfVec packs float32 values into little-endian IEEE-754 binary16 bytes (2 bytes/dim).
func EncodeHalfVec(v []float32) []byte {
	out := make([]byte, len(v)*2)
	for i, f := range v {
		binary.LittleEndian.PutUint16(out[i*2:], float32ToFloat16(f))
	}
	return out
}

// DecodeHalfVec unpacks IEEE-754 binary16 little-endian bytes back into float32.
func DecodeHalfVec(b []byte) []float32 {
	n := len(b) / 2
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		out[i] = float16ToFloat32(binary.LittleEndian.Uint16(b[i*2:]))
	}
	return out
}

// CosineSimHalfBlob computes cosine similarity between a float32 query vector and a float16 blob.
func CosineSimHalfBlob(q []float32, blob []byte) float64 {
	n := len(q)
	if n == 0 || len(blob) != n*2 {
		return 0
	}
	var dot, normQ, normB float64
	for i := 0; i < n; i++ {
		qv := float64(q[i])
		bv := float64(float16ToFloat32(binary.LittleEndian.Uint16(blob[i*2:])))
		dot += qv * bv
		normQ += qv * qv
		normB += bv * bv
	}
	if normQ == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normQ) * math.Sqrt(normB))
}

// FormatPGVector renders a float32 slice as a pgvector literal `[v0,v1,...]`.
func FormatPGVector(v []float32) string {
	var b strings.Builder
	b.Grow(len(v)*9 + 2)
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			b.WriteByte('0')
			continue
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'f', 6, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func float32ToFloat16(f float32) uint16 {
	bits := math.Float32bits(f)
	sign := uint16((bits >> 16) & 0x8000)
	exp := int((bits>>23)&0xff) - 127 + 15
	frac := bits & 0x007fffff
	if exp <= 0 {
		if exp < -10 {
			return sign
		}
		frac = (frac | 0x00800000) >> uint(1-exp)
		return sign | uint16((frac+0x00001000)>>13)
	}
	if exp >= 31 {
		if ((bits>>23)&0xff) == 0xff && frac != 0 {
			return sign | 0x7e00 // NaN
		}
		return sign | 0x7bff // clamp finite overflow to max float16 (~65504)
	}
	return sign | uint16(exp<<10) | uint16((frac+0x00001000)>>13)
}

func float16ToFloat32(h uint16) float32 {
	sign := uint32(h&0x8000) << 16
	exp := uint32((h >> 10) & 0x1f)
	frac := uint32(h & 0x03ff)
	switch exp {
	case 0:
		if frac == 0 {
			return math.Float32frombits(sign)
		}
		for (frac & 0x0400) == 0 {
			frac <<= 1
			exp--
		}
		exp++
		frac &= ^uint32(0x0400)
		return math.Float32frombits(sign | ((exp + 127 - 15) << 23) | (frac << 13))
	case 31:
		return math.Float32frombits(sign | 0x7f800000 | (frac << 13))
	default:
		return math.Float32frombits(sign | ((exp + 127 - 15) << 23) | (frac << 13))
	}
}

// applyPGVectorOptional attempts inside a transaction savepoint to enable pgvector and
// attach a native halfvec(768) + HNSW cosine index to memory_chunks. If pgvector is
// unavailable or the non-superuser migrator lacks CREATE EXTENSION privilege, it rolls
// back only the savepoint and succeeds so memory_chunks falls back to embedding_blob.
func applyPGVectorOptional(ctx context.Context, tx *sql.Tx) {
	runSP := func(name, stmt string) bool {
		if _, err := tx.ExecContext(ctx, `SAVEPOINT `+name); err != nil {
			return false
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			_, _ = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT `+name)
			_, _ = tx.ExecContext(ctx, `RELEASE SAVEPOINT `+name)
			return false
		}
		_, _ = tx.ExecContext(ctx, `RELEASE SAVEPOINT `+name)
		return true
	}

	var hasExt bool
	_ = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector')`).Scan(&hasExt)
	if !hasExt {
		hasExt = runSP("sp_pgvec_ext", `CREATE EXTENSION IF NOT EXISTS vector`)
	}
	if !hasExt {
		return
	}
	// Prefer 16-bit halfvec(768) (pgvector 0.7+) for ~2x RAM efficiency; fall back to vector(768).
	if runSP("sp_pgvec_halfcol", fmt.Sprintf(`ALTER TABLE memory_chunks ADD COLUMN IF NOT EXISTS embedding_vec halfvec(%d)`, MemoryEmbedDim)) {
		runSP("sp_pgvec_halfidx", `CREATE INDEX IF NOT EXISTS memory_chunks_vec_hnsw ON memory_chunks USING hnsw (embedding_vec halfvec_cosine_ops) WITH (m = 16, ef_construction = 64)`)
		return
	}
	if runSP("sp_pgvec_col", fmt.Sprintf(`ALTER TABLE memory_chunks ADD COLUMN IF NOT EXISTS embedding_vec vector(%d)`, MemoryEmbedDim)) {
		runSP("sp_pgvec_idx", `CREATE INDEX IF NOT EXISTS memory_chunks_vec_hnsw ON memory_chunks USING hnsw (embedding_vec vector_cosine_ops) WITH (m = 16, ef_construction = 64)`)
	}
}
