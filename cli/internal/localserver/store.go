// Package localserver implements a self-contained, single-user local 23step server
// backed by pure-Go SQLite and local disk files with zero cloud or SaaS dependencies.
package localserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrFinalized = errors.New("run is finalized")
	ErrConflict  = errors.New("version conflict")
)

// RunRecord is one locally recorded agent turn/run stored in index.db.
type RunRecord struct {
	ID              string  `json:"run_id"`
	SessionID       string  `json:"session_id,omitempty"`
	PreviousRunID   string  `json:"previous_run_id,omitempty"`
	CorrelationID   string  `json:"correlation_id,omitempty"`
	RunName         string  `json:"run_name,omitempty"`
	Prompt          string  `json:"prompt,omitempty"`
	Harness         string  `json:"harness,omitempty"`
	Model           string  `json:"model,omitempty"`
	Hostname        string  `json:"hostname,omitempty"`
	GitRepo         string  `json:"git_repo,omitempty"`
	GitBranch       string  `json:"git_branch,omitempty"`
	Workspace       string  `json:"workspace,omitempty"`
	CommitReady     bool    `json:"commit_ready,omitempty"`
	CommitBranch    string  `json:"commit_branch,omitempty"`
	Source          string  `json:"source,omitempty"`
	ScreenW         int     `json:"screen_w"`
	ScreenH         int     `json:"screen_h"`
	Scale           float64 `json:"scale"`
	IsBackground    bool    `json:"is_background,omitempty"`
	BackgroundKind  string  `json:"background_kind,omitempty"`
	AgentName       string  `json:"agent_name,omitempty"`
	AgentRole       string  `json:"agent_role,omitempty"`
	ConversationID  string  `json:"conversation_id,omitempty"`
	SessionTitle    string  `json:"session_title,omitempty"`
	Finalized       bool    `json:"finalized"`
	FinalizedAt     string  `json:"finalized_at,omitempty"`
	Outcome         string  `json:"outcome,omitempty"`
	Status          string  `json:"status,omitempty"`
	OutcomeDetail   string  `json:"outcome_detail,omitempty"`
	Killed          bool    `json:"killed,omitempty"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	TotalTokens     int64   `json:"total_tokens"`
	FrameCount      int     `json:"frame_count"`
	EventCount      int     `json:"event_count"`
	ThoughtCount    int     `json:"thought_count"`
	CommentCount    int     `json:"comment_count"`
	CreatedAt       string  `json:"created_at"`
	CreatedUnix     int64   `json:"created_unix"`
	UpdatedUnix     int64   `json:"updated_unix"`
}

// StoredEvent is one OTLP or reconciled trace event stored in index.db.
type StoredEvent struct {
	ID              string `json:"id"`
	RunID           string `json:"run_id"`
	Kind            string `json:"kind"`
	Ts              string `json:"ts"`
	TsUnix          int64  `json:"ts_unix"`
	DurationMS      int64  `json:"duration_ms,omitempty"`
	ToolName        string `json:"tool_name,omitempty"`
	Harness         string `json:"harness,omitempty"`
	Model           string `json:"model,omitempty"`
	Hostname        string `json:"hostname,omitempty"`
	Status          string `json:"status,omitempty"`
	Text            string `json:"text,omitempty"`
	Args            string `json:"args,omitempty"`
	Result          string `json:"result,omitempty"`
	InputTokens     int64  `json:"input_tokens,omitempty"`
	OutputTokens    int64  `json:"output_tokens,omitempty"`
	CacheReadTokens int64  `json:"cache_read_tokens,omitempty"`
	TotalTokens     int64  `json:"total_tokens,omitempty"`
	Redacted        bool   `json:"redacted,omitempty"`
	Truncated       bool   `json:"truncated,omitempty"`
	SpanID          string `json:"span_id,omitempty"`
}

// LocalComment is one mid-run human comment or screenshot pin stored in index.db.
type LocalComment struct {
	ID          string   `json:"id"`
	RunID       string   `json:"run_id"`
	Seq         int      `json:"seq,omitempty"`
	EventID     string   `json:"event_id,omitempty"`
	X           *float64 `json:"x,omitempty"`
	Y           *float64 `json:"y,omitempty"`
	Author      string   `json:"author"`
	Text        string   `json:"text"`
	CreatedAt   string   `json:"created_at"`
	CreatedUnix int64    `json:"created_unix"`
}

// ListFilter filters local runs in GET /api/runs.
type ListFilter struct {
	Query     string
	Harness   string
	Model     string
	SessionID string
	Status    string
	HasShots  bool
	Limit     int
}

// sqliteSafeDB wraps a single-connection modernc.org/sqlite *sql.DB so a
// mid-query context cancellation cannot invoke sqlite3_interrupt on the shared
// pooled connection. Caller cancellation is still honored immediately before
// each SQL statement via ctx.Err().
type sqliteSafeDB struct {
	raw *sql.DB
}

func (d sqliteSafeDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ctx = context.WithoutCancel(ctx)
	} else {
		ctx = context.Background()
	}
	return d.raw.ExecContext(ctx, query, args...)
}

func (d sqliteSafeDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ctx = context.WithoutCancel(ctx)
	} else {
		ctx = context.Background()
	}
	return d.raw.QueryContext(ctx, query, args...)
}

func (d sqliteSafeDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if ctx != nil {
		if ctx.Err() != nil {
			return d.raw.QueryRowContext(ctx, query, args...)
		}
		ctx = context.WithoutCancel(ctx)
	} else {
		ctx = context.Background()
	}
	return d.raw.QueryRowContext(ctx, query, args...)
}

func (d sqliteSafeDB) Close() error {
	if d.raw == nil {
		return nil
	}
	return d.raw.Close()
}

// Store owns the local SQLite index and private 0700/0600 on-disk run artifacts.
type Store struct {
	root        string
	db          sqliteSafeDB
	mu          sync.Mutex
	feedbackSeq atomic.Int64
}

// DefaultDataDir returns $STEP23_LOCAL_DIR, $XDG_DATA_HOME/23step/local, or ~/.local/share/23step/local.
func DefaultDataDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("STEP23_LOCAL_DIR")); env != "" {
		return env, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "23step", "local"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("could not determine home directory")
	}
	return filepath.Join(home, ".local", "share", "23step", "local"), nil
}

// OpenStore initializes the local directory (0700) and SQLite database (0600).
func OpenStore(root string) (*Store, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("data directory is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(abs, 0o700)

	dbPath := filepath.Join(abs, "index.db")
	// Pre-create with 0600 so local traces never start world-readable.
	if f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
		_ = os.Chmod(dbPath, 0o600)
	}
	dsn := "file:" + filepath.ToSlash(dbPath) + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Store{root: abs, db: sqliteSafeDB{raw: db}}
	var maxComments, maxAnns int64
	_ = db.QueryRow(`SELECT COUNT(*) FROM comments`).Scan(&maxComments)
	_ = db.QueryRow(`SELECT COALESCE(SUM(version), 0) FROM annotations`).Scan(&maxAnns)
	s.feedbackSeq.Store(maxComments + maxAnns)
	return s, nil
}

// Root returns the absolute local data directory path.
func (s *Store) Root() string {
	return s.root
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db.raw == nil {
		return nil
	}
	return s.db.Close()
}

// FeedbackSeq returns the monotonic feedback revision for X-Step23-Feedback-Seq.
func (s *Store) FeedbackSeq() int64 {
	return s.feedbackSeq.Load()
}

func initSchema(db *sql.DB) error {
	const ddl = `
CREATE TABLE IF NOT EXISTS runs (
	id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL DEFAULT '',
	previous_run_id TEXT NOT NULL DEFAULT '',
	correlation_id TEXT NOT NULL DEFAULT '',
	run_name TEXT NOT NULL DEFAULT '',
	prompt TEXT NOT NULL DEFAULT '',
	harness TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	git_repo TEXT NOT NULL DEFAULT '',
	git_branch TEXT NOT NULL DEFAULT '',
	workspace TEXT NOT NULL DEFAULT '',
	commit_ready INTEGER NOT NULL DEFAULT 0,
	commit_branch TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT '',
	screen_w INTEGER NOT NULL DEFAULT 0,
	screen_h INTEGER NOT NULL DEFAULT 0,
	scale REAL NOT NULL DEFAULT 1,
	is_background INTEGER NOT NULL DEFAULT 0,
	background_kind TEXT NOT NULL DEFAULT '',
	agent_name TEXT NOT NULL DEFAULT '',
	agent_role TEXT NOT NULL DEFAULT '',
	conversation_id TEXT NOT NULL DEFAULT '',
	session_title TEXT NOT NULL DEFAULT '',
	finalized INTEGER NOT NULL DEFAULT 0,
	finalized_at TEXT NOT NULL DEFAULT '',
	outcome TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	outcome_detail TEXT NOT NULL DEFAULT '',
	killed INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	total_tokens INTEGER NOT NULL DEFAULT 0,
	frame_count INTEGER NOT NULL DEFAULT 0,
	event_count INTEGER NOT NULL DEFAULT 0,
	thought_count INTEGER NOT NULL DEFAULT 0,
	comment_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	created_unix INTEGER NOT NULL,
	updated_unix INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_runs_created ON runs(created_unix DESC);
CREATE INDEX IF NOT EXISTS idx_runs_session ON runs(session_id, created_unix DESC);
CREATE INDEX IF NOT EXISTS idx_runs_prev ON runs(previous_run_id);
CREATE INDEX IF NOT EXISTS idx_runs_conv ON runs(conversation_id, created_unix DESC);
CREATE INDEX IF NOT EXISTS idx_runs_corr ON runs(correlation_id);

CREATE TABLE IF NOT EXISTS frames (
	run_id TEXT NOT NULL,
	branch TEXT NOT NULL DEFAULT '',
	seq INTEGER NOT NULL,
	trigger TEXT NOT NULL DEFAULT '',
	ts TEXT NOT NULL DEFAULT '',
	ts_unix INTEGER NOT NULL DEFAULT 0,
	x INTEGER NOT NULL DEFAULT 0,
	y INTEGER NOT NULL DEFAULT 0,
	width INTEGER NOT NULL DEFAULT 0,
	height INTEGER NOT NULL DEFAULT 0,
	window_title TEXT NOT NULL DEFAULT '',
	app TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	identical_to_seq INTEGER NOT NULL DEFAULT 0,
	phash TEXT NOT NULL DEFAULT '',
	sha256 TEXT NOT NULL DEFAULT '',
	sidecar_json TEXT NOT NULL,
	object_path TEXT NOT NULL DEFAULT '',
	thumb_path TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (run_id, branch, seq),
	FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_frames_run_seq ON frames(run_id, seq);

CREATE TABLE IF NOT EXISTS trace_events (
	id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	ts TEXT NOT NULL,
	ts_unix INTEGER NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	tool_name TEXT NOT NULL DEFAULT '',
	harness TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',
	args TEXT NOT NULL DEFAULT '',
	result TEXT NOT NULL DEFAULT '',
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	total_tokens INTEGER NOT NULL DEFAULT 0,
	redacted INTEGER NOT NULL DEFAULT 0,
	truncated INTEGER NOT NULL DEFAULT 0,
	span_id TEXT NOT NULL DEFAULT '',
	FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_events_run_ts ON trace_events(run_id, ts_unix ASC);

CREATE TABLE IF NOT EXISTS comments (
	id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL,
	seq INTEGER NOT NULL DEFAULT 0,
	event_id TEXT NOT NULL DEFAULT '',
	x REAL,
	y REAL,
	author TEXT NOT NULL DEFAULT 'local',
	text TEXT NOT NULL,
	created_at TEXT NOT NULL,
	created_unix INTEGER NOT NULL,
	FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_comments_run_ts ON comments(run_id, created_unix ASC);

CREATE TABLE IF NOT EXISTS annotations (
	run_id TEXT NOT NULL,
	ann_key TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1,
	updated_unix INTEGER NOT NULL,
	PRIMARY KEY (run_id, ann_key),
	FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_annotations_run ON annotations(run_id);

CREATE TABLE IF NOT EXISTS kv_prefs (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS host_harnesses (
	host_key TEXT NOT NULL,
	hostname TEXT NOT NULL,
	harness TEXT NOT NULL,
	run_count INTEGER NOT NULL DEFAULT 1,
	first_seen_at TEXT NOT NULL DEFAULT '',
	last_seen_at TEXT NOT NULL DEFAULT '',
	last_seen_unix INTEGER NOT NULL DEFAULT 0,
	last_workspace TEXT NOT NULL DEFAULT '',
	last_model TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (host_key, harness)
);
CREATE INDEX IF NOT EXISTS idx_host_harnesses_last ON host_harnesses(last_seen_unix DESC);

CREATE TABLE IF NOT EXISTS host_daemons (
	host_key TEXT PRIMARY KEY,
	hostname TEXT NOT NULL,
	machine_id TEXT NOT NULL DEFAULT '',
	cli_version TEXT NOT NULL DEFAULT '',
	last_seen_at TEXT NOT NULL DEFAULT '',
	last_seen_unix INTEGER NOT NULL DEFAULT 0,
	sidecar_last_seen_at TEXT NOT NULL DEFAULT '',
	sidecar_last_seen_unix INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS session_launch_requests (
	id TEXT PRIMARY KEY,
	host_key TEXT NOT NULL,
	hostname TEXT NOT NULL,
	harness TEXT NOT NULL,
	workspace TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	permission_mode TEXT NOT NULL DEFAULT 'default',
	prompt TEXT NOT NULL,
	effective_prompt TEXT NOT NULL,
	mode TEXT NOT NULL,
	mode_reason TEXT NOT NULL DEFAULT '',
	resume_session_id TEXT NOT NULL DEFAULT '',
	resume_conversation_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	context_items_json TEXT NOT NULL DEFAULT '[]',
	command_preview TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	pid INTEGER NOT NULL DEFAULT 0,
	log_path TEXT NOT NULL DEFAULT '',
	output_tail TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	claimed_by_host TEXT NOT NULL DEFAULT '',
	target_machine_id TEXT NOT NULL DEFAULT '',
	claimed_by_machine_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	created_unix INTEGER NOT NULL,
	claimed_at TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL DEFAULT '',
	finished_at TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	updated_unix INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_launch_req_claim ON session_launch_requests(host_key, status, created_unix ASC);
CREATE INDEX IF NOT EXISTS idx_launch_req_created ON session_launch_requests(created_unix DESC);
`
	if _, err := db.Exec(ddl); err != nil {
		return err
	}
	if _, err := db.Exec(localWatchtowerDDL); err != nil {
		return err
	}
	if _, err := db.Exec(localUserQuestionsDDL); err != nil {
		return err
	}
	for _, stmt := range []string{
		`ALTER TABLE host_daemons ADD COLUMN machine_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE host_daemons ADD COLUMN sidecar_last_seen_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE host_daemons ADD COLUMN sidecar_last_seen_unix INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE session_launch_requests ADD COLUMN target_machine_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE session_launch_requests ADD COLUMN claimed_by_machine_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE session_launch_requests ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE session_launch_requests ADD COLUMN run_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN commit_ready INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE runs ADD COLUMN commit_branch TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.Exec(stmt); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	return nil
}

func (s *Store) safePath(rel string) (string, error) {
	if rel == "" || strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") {
		return "", errors.New("invalid object path")
	}
	full := filepath.Join(s.root, filepath.FromSlash(rel))
	checked, err := filepath.Rel(s.root, full)
	if err != nil || checked == ".." || strings.HasPrefix(checked, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes root")
	}
	return full, nil
}

func (s *Store) writeFilePrivate(rel string, data []byte, createOnly bool) (existed bool, err error) {
	full, err := s.safePath(rel)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return false, err
	}
	if createOnly {
		f, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		_, werr := f.Write(data)
		cerr := f.Close()
		if werr != nil {
			return false, werr
		}
		return false, cerr
	}
	tmp := fmt.Sprintf("%s.tmp.%d", full, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return false, err
	}
	return false, os.Rename(tmp, full)
}

func (s *Store) readFilePrivate(rel string) ([]byte, error) {
	full, err := s.safePath(rel)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

func frameKey(runID, branch string, seq int, ext string) string {
	branch = contract.NormalizeBranch(branch)
	name := fmt.Sprintf("%06d.%s", seq, ext)
	if branch == "" {
		return fmt.Sprintf("runs/%s/frames/%s", runID, name)
	}
	return fmt.Sprintf("runs/%s/branches/%s/frames/%s", runID, branch, name)
}

func (s *Store) CreateOrJoinRun(ctx context.Context, in contract.CreateRunRequest) (RunRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if in.CorrelationID != "" {
		if existing, err := s.getRunByQueryLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE correlation_id = ? ORDER BY created_unix DESC LIMIT 1`, in.CorrelationID); err == nil {
			s.mergeRunMetaLocked(ctx, &existing, in)
			return existing, false, nil
		}
	}
	if in.JoinSession && in.RunID != "" {
		if existing, err := s.getRunLocked(ctx, in.RunID); err == nil && !existing.Finalized {
			s.mergeRunMetaLocked(ctx, &existing, in)
			return existing, false, nil
		}
	}
	if in.JoinSession && in.SessionID != "" {
		if existing, err := s.latestOpenSessionRunLocked(ctx, in.SessionID); err == nil {
			s.mergeRunMetaLocked(ctx, &existing, in)
			return existing, false, nil
		}
	}

	id := in.RunID
	if !contract.ValidRunID(id) {
		var err error
		id, err = contract.NewRunID()
		if err != nil {
			return RunRecord{}, false, err
		}
	}
	now := time.Now().UTC()
	createdAt := now.Format(time.RFC3339Nano)
	name := strings.TrimSpace(in.RunName)
	if name == "" && strings.TrimSpace(in.Prompt) != "" {
		name = contract.PromptTitle(in.Prompt)
	}
	prev := in.PreviousStep
	if prev == "" {
		prev = in.ParentRunID
	}
	if !contract.ValidRunID(prev) {
		prev = ""
	}
	scale := in.Scale
	if scale <= 0 {
		scale = 1
	}
	isBg := in.IsBackground
	bgKind := in.BackgroundKind
	if !isBg && bgKind == "" && s.sessionIsMovedToBackgroundLocked(ctx, in.SessionID) {
		isBg = true
		bgKind = "background"
	}
	rec := RunRecord{
		ID:             id,
		SessionID:      in.SessionID,
		PreviousRunID:  prev,
		CorrelationID:  in.CorrelationID,
		RunName:        name,
		Prompt:         in.Prompt,
		Hostname:       in.Hostname,
		GitRepo:        in.GitRepo,
		GitBranch:      in.GitBranch,
		Workspace:      in.Workspace,
		Source:         in.Source,
		ScreenW:        in.ScreenW,
		ScreenH:        in.ScreenH,
		Scale:          scale,
		IsBackground:   isBg,
		BackgroundKind: bgKind,
		AgentName:      in.AgentName,
		AgentRole:      in.AgentRole,
		ConversationID: in.ConversationID,
		SessionTitle:   in.SessionTitle,
		Killed:         in.Killed,
		CreatedAt:      createdAt,
		CreatedUnix:    now.UnixNano(),
		UpdatedUnix:    now.UnixNano(),
	}
	if err := s.insertRunLocked(ctx, rec, in.CorrelationID); err != nil {
		return RunRecord{}, false, err
	}
	s.writeRunJSON(rec)
	return rec, true, nil
}

func (s *Store) mergeRunMetaLocked(ctx context.Context, rec *RunRecord, in contract.CreateRunRequest) {
	changed := false
	if rec.ScreenW == 0 && in.ScreenW > 0 {
		rec.ScreenW = in.ScreenW
		changed = true
	}
	if rec.ScreenH == 0 && in.ScreenH > 0 {
		rec.ScreenH = in.ScreenH
		changed = true
	}
	if rec.Hostname == "" && in.Hostname != "" {
		rec.Hostname = in.Hostname
		changed = true
	}
	if rec.Prompt == "" && in.Prompt != "" {
		rec.Prompt = in.Prompt
		if rec.RunName == "" {
			rec.RunName = contract.PromptTitle(in.Prompt)
		}
		changed = true
	}
	if rec.GitRepo == "" && in.GitRepo != "" {
		rec.GitRepo = in.GitRepo
		changed = true
	}
	if rec.GitBranch == "" && in.GitBranch != "" {
		rec.GitBranch = in.GitBranch
		changed = true
	}
	if rec.Workspace == "" && in.Workspace != "" {
		rec.Workspace = in.Workspace
		changed = true
	}
	if rec.ConversationID == "" && in.ConversationID != "" {
		rec.ConversationID = in.ConversationID
		changed = true
	}
	if in.SessionTitle != "" && in.SessionTitle != rec.SessionTitle {
		rec.SessionTitle = in.SessionTitle
		changed = true
	}
	if rec.AgentName == "" && in.AgentName != "" {
		rec.AgentName = in.AgentName
		changed = true
	}
	if rec.AgentRole == "" && in.AgentRole != "" {
		rec.AgentRole = in.AgentRole
		changed = true
	}
	if !changed {
		return
	}
	rec.UpdatedUnix = time.Now().UTC().UnixNano()
	_, _ = s.db.ExecContext(ctx, `
		UPDATE runs SET
			screen_w = ?, screen_h = ?, hostname = ?, prompt = ?, run_name = ?,
			git_repo = ?, git_branch = ?, workspace = ?, conversation_id = ?,
			session_title = ?, agent_name = ?, agent_role = ?, updated_unix = ?
		WHERE id = ?`,
		rec.ScreenW, rec.ScreenH, rec.Hostname, rec.Prompt, rec.RunName,
		rec.GitRepo, rec.GitBranch, rec.Workspace, rec.ConversationID,
		rec.SessionTitle, rec.AgentName, rec.AgentRole, rec.UpdatedUnix, rec.ID,
	)
	s.writeRunJSON(*rec)
}

func (s *Store) insertRunLocked(ctx context.Context, rec RunRecord, correlationID string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO runs (
			id, session_id, previous_run_id, correlation_id, run_name, prompt, harness, model,
			hostname, git_repo, git_branch, workspace, source, screen_w, screen_h, scale,
			is_background, background_kind, agent_name, agent_role, conversation_id, session_title,
			finalized, finalized_at, outcome, status, outcome_detail, killed,
			input_tokens, output_tokens, cache_read_tokens, total_tokens,
			frame_count, event_count, thought_count, comment_count,
			created_at, created_unix, updated_unix
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.ID, rec.SessionID, rec.PreviousRunID, correlationID, rec.RunName, rec.Prompt, rec.Harness, rec.Model,
		rec.Hostname, rec.GitRepo, rec.GitBranch, rec.Workspace, rec.Source, rec.ScreenW, rec.ScreenH, rec.Scale,
		boolInt(rec.IsBackground), rec.BackgroundKind, rec.AgentName, rec.AgentRole, rec.ConversationID, rec.SessionTitle,
		boolInt(rec.Finalized), rec.FinalizedAt, rec.Outcome, rec.Status, rec.OutcomeDetail, boolInt(rec.Killed),
		rec.InputTokens, rec.OutputTokens, rec.CacheReadTokens, rec.TotalTokens,
		rec.FrameCount, rec.EventCount, rec.ThoughtCount, rec.CommentCount,
		rec.CreatedAt, rec.CreatedUnix, rec.UpdatedUnix,
	)
	if err == nil && rec.Hostname != "" && rec.Harness != "" {
		s.upsertHostHarnessLocked(ctx, rec.Hostname, rec.Harness, rec.Workspace, rec.Model, rec.CreatedAt, rec.UpdatedUnix, 1)
	}
	return err
}

func (s *Store) writeRunJSON(rec RunRecord) {
	runDoc := contract.Run{
		RunID:     rec.ID,
		RunName:   rec.RunName,
		Hostname:  rec.Hostname,
		ScreenW:   rec.ScreenW,
		ScreenH:   rec.ScreenH,
		Scale:     rec.Scale,
		CreatedAt: rec.CreatedAt,
		Source:    rec.Source,
	}
	if b, err := json.MarshalIndent(runDoc, "", "  "); err == nil {
		_, _ = s.writeFilePrivate(fmt.Sprintf("runs/%s/run.json", rec.ID), b, false)
	}
}

const runSelectCols = `
	id, session_id, previous_run_id, correlation_id, run_name, prompt, harness, model, hostname,
	git_repo, git_branch, workspace, commit_ready, commit_branch, source, screen_w, screen_h, scale,
	is_background, background_kind, agent_name, agent_role, conversation_id, session_title,
	finalized, finalized_at, outcome, status, outcome_detail, killed,
	input_tokens, output_tokens, cache_read_tokens, total_tokens,
	frame_count, event_count, thought_count, comment_count,
	created_at, created_unix, updated_unix`

func scanRun(row interface{ Scan(...any) error }) (RunRecord, error) {
	var r RunRecord
	var isBg, fin, killed, commitReady int
	err := row.Scan(
		&r.ID, &r.SessionID, &r.PreviousRunID, &r.CorrelationID, &r.RunName, &r.Prompt, &r.Harness, &r.Model, &r.Hostname,
		&r.GitRepo, &r.GitBranch, &r.Workspace, &commitReady, &r.CommitBranch, &r.Source, &r.ScreenW, &r.ScreenH, &r.Scale,
		&isBg, &r.BackgroundKind, &r.AgentName, &r.AgentRole, &r.ConversationID, &r.SessionTitle,
		&fin, &r.FinalizedAt, &r.Outcome, &r.Status, &r.OutcomeDetail, &killed,
		&r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.TotalTokens,
		&r.FrameCount, &r.EventCount, &r.ThoughtCount, &r.CommentCount,
		&r.CreatedAt, &r.CreatedUnix, &r.UpdatedUnix,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RunRecord{}, ErrNotFound
	}
	if err != nil {
		return RunRecord{}, err
	}
	r.IsBackground = isBg != 0
	r.Finalized = fin != 0
	r.Killed = killed != 0
	r.CommitReady = commitReady != 0
	return r, nil
}

func (s *Store) getRunLocked(ctx context.Context, runID string) (RunRecord, error) {
	return s.getRunByQueryLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE id = ?`, runID)
}

func (s *Store) getRunByQueryLocked(ctx context.Context, query string, args ...any) (RunRecord, error) {
	return scanRun(s.db.QueryRowContext(ctx, query, args...))
}

func (s *Store) latestOpenSessionRunLocked(ctx context.Context, sessionID string) (RunRecord, error) {
	return s.getRunByQueryLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE session_id = ? AND finalized = 0 ORDER BY created_unix DESC LIMIT 1`, sessionID)
}

func (s *Store) latestAnySessionRunLocked(ctx context.Context, sessionID string) (RunRecord, error) {
	return s.getRunByQueryLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE session_id = ? ORDER BY created_unix DESC LIMIT 1`, sessionID)
}

func (s *Store) GetRun(ctx context.Context, runID string) (RunRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getRunLocked(ctx, runID)
}

// LatestOpenRun returns the most recently created unfinalized local run.
func (s *Store) LatestOpenRun(ctx context.Context) (RunRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getRunByQueryLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE finalized = 0 ORDER BY created_unix DESC LIMIT 1`)
}

// GetRunByCorrelation returns the most recent local run matching correlationID.
func (s *Store) GetRunByCorrelation(ctx context.Context, correlationID string) (RunRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getRunByQueryLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE correlation_id = ? ORDER BY created_unix DESC LIMIT 1`, correlationID)
}

// StoreTraceEvents maps OTLP events into local runs, auto-creating or chaining runs by session_id.
func (s *Store) StoreTraceEvents(ctx context.Context, events []otelmap.Event, redactPII bool) (stored int, primaryRunID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	touched := map[string]struct{}{}

	for _, ev := range events {
		if isEmptySessionEvent(ev) {
			if ev.RunID == "" && ev.SessionID != "" {
				if _, err := s.latestOpenSessionRunLocked(ctx, ev.SessionID); err != nil {
					continue
				}
			}
		}

		run, err := s.resolveTraceRunLocked(ctx, ev, redactPII, now)
		if err != nil {
			continue
		}
		if primaryRunID == "" {
			primaryRunID = run.ID
		}
		touched[run.ID] = struct{}{}

		// Update run metadata from the event.
		promptText, _, _ := contract.PreparePromptPII(ev.Text, redactPII)
		if (ev.Kind == "user_prompt" || (ev.IsBackground && ev.Kind == "subagent")) &&
			promptText != "" && (strings.TrimSpace(run.Prompt) == "" || prefersPromptText(promptText, run.Prompt)) {
			run.Prompt = promptText
			if run.RunName == "" || run.RunName == "Untitled" || run.RunName == "Step" {
				run.RunName = contract.PromptTitle(promptText)
			}
		}
		if run.Finalized && !run.Killed && !ev.Killed && !contract.IsManualCompletedOutcome(run.Outcome, run.OutcomeDetail) && ev.RunID == run.ID && (ev.Kind == "tool_call" || ev.Kind == "subagent") {
			var finUnix int64
			if ft, ok := contract.ParseStepTime(run.FinalizedAt); ok {
				finUnix = ft.UnixNano()
			}
			if finUnix == 0 || ev.TsUnix > finUnix {
				if s.reopenRunLocked(ctx, run.ID, now) {
					run.Finalized = false
					run.FinalizedAt = ""
					run.Outcome = ""
					run.Status = ""
					run.OutcomeDetail = ""
				}
			}
		}
		if ev.Harness != "" && run.Harness == "" {
			run.Harness = ev.Harness
		}
		if ev.Model != "" {
			run.Model = ev.Model
		}
		if ev.Hostname != "" && run.Hostname == "" {
			run.Hostname = ev.Hostname
		}
		if ev.GitRepo != "" && run.GitRepo == "" {
			run.GitRepo = ev.GitRepo
		}
		if ev.GitBranch != "" && run.GitBranch == "" {
			run.GitBranch = ev.GitBranch
		}
		if ev.Workspace != "" && run.Workspace == "" {
			run.Workspace = ev.Workspace
		}
		if ev.ConversationID != "" && run.ConversationID == "" {
			run.ConversationID = ev.ConversationID
		}
		if ev.SessionTitle != "" {
			run.SessionTitle = ev.SessionTitle
		}
		if ev.AgentName != "" && run.AgentName == "" {
			run.AgentName = ev.AgentName
		}
		if ev.AgentRole != "" && run.AgentRole == "" {
			run.AgentRole = ev.AgentRole
		}
		if ev.Status != "" && contract.IsWaitingForUserStatus(ev.Status) {
			run.Status = contract.StepStatusWaitingForUser
		}
		run.UpdatedUnix = now.UnixNano()

		evID := otelmap.EventID(run.ID, ev.SpanID, ev.Kind, ev.Ts)
		if !s.mergeLiveDuplicateTraceEventLocked(ctx, run.ID, ev) {
			res, ierr := s.db.ExecContext(ctx, `
				INSERT OR IGNORE INTO trace_events (
					id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
					text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
					redacted, truncated, span_id
				) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				evID, run.ID, ev.Kind, ev.Ts, ev.TsUnix, ev.DurationMS, ev.ToolName, ev.Harness, ev.Model, ev.Hostname, ev.Status,
				ev.Text, ev.Args, ev.Result, ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.TotalTokens,
				boolInt(ev.Redacted), boolInt(ev.Truncated), ev.SpanID,
			)
			if ierr != nil {
				return stored, primaryRunID, ierr
			}
			if n, _ := res.RowsAffected(); n > 0 {
				stored++
			}
		}

		_, _ = s.db.ExecContext(ctx, `
			UPDATE runs SET
				prompt = ?, run_name = ?, harness = ?, model = ?, hostname = ?,
				git_repo = ?, git_branch = ?, workspace = ?, conversation_id = ?,
				session_title = ?, agent_name = ?, agent_role = ?, status = ?, updated_unix = ?
			WHERE id = ?`,
			run.Prompt, run.RunName, run.Harness, run.Model, run.Hostname,
			run.GitRepo, run.GitBranch, run.Workspace, run.ConversationID,
			run.SessionTitle, run.AgentName, run.AgentRole, run.Status, run.UpdatedUnix, run.ID,
		)
		if run.Hostname != "" && run.Harness != "" {
			s.upsertHostHarnessLocked(ctx, run.Hostname, run.Harness, run.Workspace, run.Model, run.CreatedAt, run.UpdatedUnix, 0)
		}
		if ev.LaunchID != "" {
			s.linkSessionLaunchRunLocked(ctx, ev.LaunchID, run.SessionID, run.ID, ev.IsBackground || run.IsBackground)
		}
	}

	for rid := range touched {
		s.recomputeRunCountersLocked(ctx, rid)
	}
	return stored, primaryRunID, nil
}

func isEmptySessionEvent(ev otelmap.Event) bool {
	if ev.Kind != "session" {
		return false
	}
	if strings.TrimSpace(ev.Text) != "" || strings.TrimSpace(ev.Args) != "" || strings.TrimSpace(ev.Result) != "" || strings.TrimSpace(ev.ToolName) != "" {
		return false
	}
	if ev.InputTokens > 0 || ev.OutputTokens > 0 || ev.CacheReadTokens > 0 || ev.TotalTokens > 0 {
		return false
	}
	st := strings.ToLower(strings.TrimSpace(ev.Status))
	return st == "" || st == "ok" || st == "unset" || st == "status_code_unset" || st == "status_code_ok"
}

func (s *Store) resolveTraceRunLocked(ctx context.Context, ev otelmap.Event, redactPII bool, now time.Time) (RunRecord, error) {
	if ev.RunID != "" {
		if run, err := s.getRunLocked(ctx, ev.RunID); err == nil {
			return run, nil
		}
	}
	if ev.SessionID == "" {
		return RunRecord{}, ErrNotFound
	}
	if run, err := s.latestOpenSessionRunLocked(ctx, ev.SessionID); err == nil {
		// If a brand-new distinct user prompt arrives on an open run that already has a prompt,
		// auto-finalize the previous turn and start a chained run.
		if ev.Kind == "user_prompt" && !ev.IsBackground && (!run.IsBackground || run.BackgroundKind == "background") &&
			strings.TrimSpace(ev.Text) != "" && strings.TrimSpace(run.Prompt) != "" &&
			!sameUserPromptText(ev.Text, run.Prompt) && !prefersPromptText(ev.Text, run.Prompt) {
			s.finalizeRunLocked(ctx, run.ID, contract.FinalizeRequest{
				Outcome: "completed",
				Status:  contract.StepStatusCompleted,
			})
			if ev.PreviousRunID == "" {
				ev.PreviousRunID = run.ID
			}
		} else if ev.Kind == "user_prompt" && !ev.IsBackground && contract.HasHumanPrompt(ev.Text) &&
			run.IsBackground && run.BackgroundKind == "" && !contract.HasHumanPrompt(run.Prompt) &&
			run.CreatedUnix > 0 && now.UnixNano()-run.CreatedUnix > int64(15*time.Second) {
			s.finalizeRunLocked(ctx, run.ID, contract.FinalizeRequest{
				Outcome: "completed",
				Status:  contract.StepStatusCompleted,
			})
		} else if ev.Kind == "user_prompt" && ev.IsBackground && !run.IsBackground &&
			strings.TrimSpace(run.Prompt) != "" {
			s.finalizeRunLocked(ctx, run.ID, contract.FinalizeRequest{
				Outcome: "completed",
				Status:  contract.StepStatusCompleted,
			})
			if ev.PreviousRunID == "" {
				ev.PreviousRunID = run.ID
			}
		} else {
			return run, nil
		}
	}
	// If this is a trailing event right after a finalized run (<30s), attach it instead of creating a ghost run.
	if ev.Kind == "assistant_response" || ev.Kind == "thought" || ev.Kind == "tool_result" || ev.Kind == "session" {
		if prev, err := s.latestAnySessionRunLocked(ctx, ev.SessionID); err == nil && prev.Finalized {
			if ev.Kind != "session" && now.UnixNano()-prev.UpdatedUnix <= int64(30*time.Second) {
				return prev, nil
			}
			if ev.Kind == "session" {
				return RunRecord{}, ErrNotFound
			}
		}
	}

	id, err := contract.NewRunID()
	if err != nil {
		return RunRecord{}, err
	}
	pr, _, _ := contract.PreparePromptPII(ev.Text, redactPII)
	name := ""
	if ev.Kind == "user_prompt" || (ev.IsBackground && ev.Kind == "subagent") {
		name = contract.PromptTitle(pr)
	} else {
		pr = ""
	}
	isBg := ev.IsBackground
	bgKind := ev.BackgroundKind
	if !isBg && bgKind == "" && s.sessionIsMovedToBackgroundLocked(ctx, ev.SessionID) {
		isBg = true
		bgKind = "background"
	}
	rec := RunRecord{
		ID:             id,
		SessionID:      ev.SessionID,
		PreviousRunID:  ev.PreviousRunID,
		RunName:        name,
		Prompt:         pr,
		Harness:        ev.Harness,
		Model:          ev.Model,
		Hostname:       ev.Hostname,
		GitRepo:        ev.GitRepo,
		GitBranch:      ev.GitBranch,
		Workspace:      ev.Workspace,
		Source:         "otel",
		Scale:          1,
		IsBackground:   isBg,
		BackgroundKind: bgKind,
		AgentName:      ev.AgentName,
		AgentRole:      ev.AgentRole,
		ConversationID: ev.ConversationID,
		SessionTitle:   ev.SessionTitle,
		CreatedAt:      now.Format(time.RFC3339Nano),
		CreatedUnix:    now.UnixNano(),
		UpdatedUnix:    now.UnixNano(),
	}
	if err := s.insertRunLocked(ctx, rec, ""); err != nil {
		return RunRecord{}, err
	}
	s.writeRunJSON(rec)
	return rec, nil
}

func (s *Store) recomputeRunCountersLocked(ctx context.Context, runID string) {
	var evCount, thCount int
	var inTok, outTok, cacheTok, totalTok int64
	_ = s.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN kind = 'thought' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(total_tokens), 0)
		FROM trace_events WHERE run_id = ?`, runID,
	).Scan(&evCount, &thCount, &inTok, &outTok, &cacheTok, &totalTok)

	var frameCount int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM frames WHERE run_id = ?`, runID).Scan(&frameCount)

	var commentCount int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments WHERE run_id = ?`, runID).Scan(&commentCount)

	commitReady := false
	commitBranch := ""
	if rows, err := s.db.QueryContext(ctx, `
		SELECT text FROM trace_events
		WHERE run_id = ? AND kind IN ('thought', 'assistant_response', 'response')
		  AND (LOWER(text) LIKE '%[commit%' OR LOWER(text) LIKE '%[ready%')
		ORDER BY ts_unix ASC, id ASC`, runID); err == nil {
		for rows.Next() {
			var txt string
			if rows.Scan(&txt) == nil {
				if sig, ok := contract.ParseCommitReadyText(txt); ok {
					commitReady = sig.Ready
					if sig.Ready {
						if sig.Branch != "" {
							commitBranch = sig.Branch
						}
					} else {
						commitBranch = ""
					}
				}
			}
		}
		rows.Close()
	}
	if rows, err := s.db.QueryContext(ctx, `
		SELECT text FROM comments
		WHERE run_id = ? AND seq = 0 AND LOWER(author) = 'agent'
		  AND (LOWER(text) LIKE '%[commit%' OR LOWER(text) LIKE '%[ready%')
		ORDER BY created_unix ASC, id ASC`, runID); err == nil {
		for rows.Next() {
			var txt string
			if rows.Scan(&txt) == nil {
				if sig, ok := contract.ParseCommitReadyText(txt); ok {
					commitReady = sig.Ready
					if sig.Ready {
						if sig.Branch != "" {
							commitBranch = sig.Branch
						}
					} else {
						commitBranch = ""
					}
				}
			}
		}
		rows.Close()
	}

	_, _ = s.db.ExecContext(ctx, `
		UPDATE runs SET
			event_count = ?, thought_count = ?, frame_count = ?, comment_count = ?,
			input_tokens = ?, output_tokens = ?, cache_read_tokens = ?, total_tokens = ?,
			commit_ready = ?, commit_branch = ?
		WHERE id = ?`,
		evCount, thCount, frameCount, commentCount, inTok, outTok, cacheTok, totalTok,
		boolInt(commitReady), commitBranch, runID,
	)
}

// RecordFrames validates and persists sidecars for one or more frames, returning upload URLs.
func (s *Store) RecordFrames(ctx context.Context, runID string, frames []contract.Frame, baseURL string) ([]contract.FrameUpload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run.Finalized {
		return nil, ErrFinalized
	}

	now := time.Now().UTC()
	out := make([]contract.FrameUpload, 0, len(frames))

	for _, f := range frames {
		branch := contract.NormalizeBranch(f.Branch)
		f.Branch = branch
		objKey := frameKey(runID, branch, f.Seq, "png")
		thumbKey := frameKey(runID, branch, f.Seq, "jpg")
		sidecarKey := frameKey(runID, branch, f.Seq, "json")

		// Check dedup by identical_to_seq or sha256 against existing frames in the same run.
		dedup := f.IdenticalToSeq > 0
		if !dedup && f.SHA256 != "" {
			var prevSeq int
			err := s.db.QueryRowContext(ctx, `SELECT seq FROM frames WHERE run_id = ? AND branch = ? AND sha256 = ? AND seq < ? ORDER BY seq ASC LIMIT 1`, runID, branch, f.SHA256, f.Seq).Scan(&prevSeq)
			if err == nil && prevSeq > 0 {
				f.IdenticalToSeq = prevSeq
				dedup = true
			}
		}

		stored := contract.StoredFrame{
			Frame:       f,
			Object:      objKey,
			ThumbObject: thumbKey,
			ReceivedAt:  now.Format(time.RFC3339Nano),
		}
		sidecarBytes, err := json.Marshal(stored)
		if err != nil {
			return nil, err
		}
		// First metadata write wins for a given (run_id, branch, seq).
		_, _ = s.writeFilePrivate(sidecarKey, sidecarBytes, true)

		tsUnix := now.UnixNano()
		if parsed, ok := contract.ParseStepTime(f.Ts); ok {
			tsUnix = parsed.UnixNano()
		}
		_, err = s.db.ExecContext(ctx, `
			INSERT OR IGNORE INTO frames (
				run_id, branch, seq, trigger, ts, ts_unix, x, y, width, height,
				window_title, app, url, description, identical_to_seq, phash, sha256,
				sidecar_json, object_path, thumb_path
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			runID, branch, f.Seq, f.Trigger, f.Ts, tsUnix, f.X, f.Y, f.Width, f.Height,
			f.WindowTitle, f.App, f.URL, f.Description, f.IdenticalToSeq, f.PHash, f.SHA256,
			string(sidecarBytes), objKey, thumbKey,
		)
		if err != nil {
			return nil, err
		}

		if run.ScreenW == 0 && f.Width > 0 {
			run.ScreenW = f.Width
			run.ScreenH = f.Height
			_, _ = s.db.ExecContext(ctx, `UPDATE runs SET screen_w = ?, screen_h = ? WHERE id = ?`, run.ScreenW, run.ScreenH, runID)
		}

		q := ""
		if branch != "" {
			q = "?branch=" + branch
		}
		up := contract.FrameUpload{
			Seq:            f.Seq,
			Object:         objKey,
			ThumbObject:    thumbKey,
			Deduplicated:   dedup,
			UploadURL:      fmt.Sprintf("%s/upload/%s/%d%s", baseURL, runID, f.Seq, q),
			ThumbUploadURL: fmt.Sprintf("%s/upload-thumb/%s/%d%s", baseURL, runID, f.Seq, q),
		}
		if dedup {
			up.UploadURL = ""
			up.ThumbUploadURL = ""
		}
		out = append(out, up)
	}

	_, _ = s.db.ExecContext(ctx, `UPDATE runs SET updated_unix = ? WHERE id = ?`, now.UnixNano(), runID)
	s.recomputeRunCountersLocked(ctx, runID)
	return out, nil
}

// SaveFrameBlob writes the uploaded PNG or JPEG thumbnail for a frame.
func (s *Store) SaveFrameBlob(ctx context.Context, runID, branch string, seq int, isThumb bool, data []byte, ifGenZero bool) (existed bool, err error) {
	ext := "png"
	if isThumb {
		ext = "jpg"
	}
	rel := frameKey(runID, branch, seq, ext)
	existed, err = s.writeFilePrivate(rel, data, ifGenZero)
	if err != nil || existed {
		return existed, err
	}
	// When storing a full PNG, lazily generate a JPEG thumbnail if one doesn't exist yet.
	if !isThumb {
		go s.maybeGenerateThumb(runID, branch, seq, data)
		// Backfill width/height on the frame row if missing.
		if cfg, derr := png.DecodeConfig(bytes.NewReader(data)); derr == nil && cfg.Width > 0 && cfg.Height > 0 {
			s.mu.Lock()
			_, _ = s.db.ExecContext(ctx, `UPDATE frames SET width = CASE WHEN width = 0 THEN ? ELSE width END, height = CASE WHEN height = 0 THEN ? ELSE height END WHERE run_id = ? AND branch = ? AND seq = ?`,
				cfg.Width, cfg.Height, runID, contract.NormalizeBranch(branch), seq)
			_, _ = s.db.ExecContext(ctx, `UPDATE runs SET screen_w = CASE WHEN screen_w = 0 THEN ? ELSE screen_w END, screen_h = CASE WHEN screen_h = 0 THEN ? ELSE screen_h END, updated_unix = ? WHERE id = ?`,
				cfg.Width, cfg.Height, time.Now().UTC().UnixNano(), runID)
			s.mu.Unlock()
		}
	}
	return false, nil
}

func (s *Store) maybeGenerateThumb(runID, branch string, seq int, pngBytes []byte) {
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: contract.ThumbJPEGQuality}); err != nil {
		return
	}
	_, _ = s.writeFilePrivate(frameKey(runID, branch, seq, "jpg"), buf.Bytes(), true)
}

// ReadFrameBlob reads the PNG (or JPEG thumbnail) for a frame, following IdenticalToSeq if deduplicated.
func (s *Store) ReadFrameBlob(ctx context.Context, runID, branch string, seq int, isThumb bool) ([]byte, string, error) {
	branch = contract.NormalizeBranch(branch)
	targetSeq := seq
	s.mu.Lock()
	var identical int
	_ = s.db.QueryRowContext(ctx, `SELECT identical_to_seq FROM frames WHERE run_id = ? AND branch = ? AND seq = ?`, runID, branch, seq).Scan(&identical)
	s.mu.Unlock()
	if identical > 0 {
		targetSeq = identical
	}

	if isThumb {
		if b, err := s.readFilePrivate(frameKey(runID, branch, targetSeq, "jpg")); err == nil {
			return b, contract.ThumbContentType, nil
		}
	}
	b, err := s.readFilePrivate(frameKey(runID, branch, targetSeq, "png"))
	if err != nil {
		return nil, "", err
	}
	return b, contract.ImageContentType, nil
}

// SetFrameNote attaches a daemon note to a frame (or run-level note when seq == 0).
func (s *Store) SetFrameNote(ctx context.Context, runID string, seq int, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.getRunLocked(ctx, runID); err != nil {
		return err
	}
	if seq <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE frames SET description = ? WHERE run_id = ? AND seq = ?`, text, runID, seq)
	return err
}

// RecordArtifact stores an image or markdown artifact in the reserved ArtifactSeqBase range.
func (s *Store) RecordArtifact(ctx context.Context, runID string, req contract.ArtifactRequest) ([]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run.Finalized {
		return nil, ErrFinalized
	}

	var maxSeq int
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM frames WHERE run_id = ? AND seq >= ?`, runID, contract.ArtifactSeqBase).Scan(&maxSeq)
	nextSeq := contract.ArtifactSeqBase
	if maxSeq >= contract.ArtifactSeqBase {
		nextSeq = maxSeq + 1
	}
	if nextSeq > contract.MaxSeq {
		return nil, errors.New("artifact seq limit exceeded")
	}

	now := time.Now().UTC()
	ts := req.Ts
	if ts == "" {
		ts = now.Format(time.RFC3339Nano)
	}
	kind := req.Kind
	if kind != contract.ArtifactMarkdown {
		kind = contract.ArtifactImage
	}
	name := contract.CleanArtifactName(req.Name)
	if name == "" {
		name = "artifact"
	}

	var w, h int
	if len(req.PNG) > 0 {
		if cfg, err := png.DecodeConfig(bytes.NewReader(req.PNG)); err == nil {
			w, h = cfg.Width, cfg.Height
		}
		if _, err := s.writeFilePrivate(frameKey(runID, "", nextSeq, "png"), req.PNG, false); err != nil {
			return nil, err
		}
	}

	f := contract.Frame{
		Seq:         nextSeq,
		Trigger:     contract.TriggerArtifact,
		Ts:          ts,
		WindowTitle: name,
		App:         "artifact",
		Hostname:    req.Hostname,
		Width:       w,
		Height:      h,
		Artifact: &contract.Artifact{
			Name:  name,
			Kind:  kind,
			Page:  1,
			Pages: 1,
			Text:  req.Text,
		},
	}
	stored := contract.StoredFrame{
		Frame:      f,
		Object:     frameKey(runID, "", nextSeq, "png"),
		ReceivedAt: now.Format(time.RFC3339Nano),
	}
	sidecar, _ := json.Marshal(stored)
	_, _ = s.writeFilePrivate(frameKey(runID, "", nextSeq, "json"), sidecar, false)

	sumHex := ""
	if len(req.PNG) > 0 {
		sum := sha256.Sum256(req.PNG)
		sumHex = hex.EncodeToString(sum[:])
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO frames (
			run_id, branch, seq, trigger, ts, ts_unix, x, y, width, height,
			window_title, app, url, description, identical_to_seq, phash, sha256,
			sidecar_json, object_path, thumb_path
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		runID, "", nextSeq, f.Trigger, f.Ts, now.UnixNano(), 0, 0, w, h,
		name, "artifact", "", "", 0, "", sumHex, string(sidecar), stored.Object, "",
	)
	if err != nil {
		return nil, err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE runs SET updated_unix = ? WHERE id = ?`, now.UnixNano(), runID)
	s.recomputeRunCountersLocked(ctx, runID)
	return []int{nextSeq}, nil
}

// Heartbeat touches updated_unix unless the run is already finalized.
func (s *Store) Heartbeat(ctx context.Context, runID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return err
	}
	if run.Finalized {
		return ErrFinalized
	}
	_, err = s.db.ExecContext(ctx, `UPDATE runs SET updated_unix = ? WHERE id = ?`, time.Now().UTC().UnixNano(), runID)
	return err
}

// FinalizeRun writes manifest.json and marks the run finalized.
func (s *Store) FinalizeRun(ctx context.Context, runID string, req contract.FinalizeRequest) (contract.FinalizeResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finalizeRunLocked(ctx, runID, req)
}

func (s *Store) finalizeRunLocked(ctx context.Context, runID string, req contract.FinalizeRequest) (contract.FinalizeResponse, error) {
	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return contract.FinalizeResponse{}, err
	}
	now := time.Now().UTC()
	finAt := strings.TrimSpace(req.FinalizedAt)
	if finAt == "" {
		if run.Finalized && strings.TrimSpace(run.FinalizedAt) != "" {
			finAt = run.FinalizedAt
		} else {
			finAt = now.Format(time.RFC3339Nano)
		}
	}
	outcome := strings.TrimSpace(req.Outcome)
	status := strings.TrimSpace(req.Status)
	if status == "" {
		if outcome != "" {
			status = outcome
		} else {
			status = contract.StepStatusCompleted
		}
	}
	if outcome == "" {
		outcome = status
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE runs SET
			finalized = 1, finalized_at = ?, outcome = ?, status = ?, outcome_detail = ?,
			killed = CASE WHEN ? = 1 THEN 1 ELSE killed END,
			conversation_id = CASE WHEN ? <> '' THEN ? ELSE conversation_id END,
			session_title = CASE WHEN ? <> '' THEN ? ELSE session_title END,
			agent_name = CASE WHEN ? <> '' THEN ? ELSE agent_name END,
			agent_role = CASE WHEN ? <> '' THEN ? ELSE agent_role END,
			git_repo = CASE WHEN ? <> '' THEN ? ELSE git_repo END,
			git_branch = CASE WHEN ? <> '' THEN ? ELSE git_branch END,
			workspace = CASE WHEN ? <> '' THEN ? ELSE workspace END,
			updated_unix = ?
		WHERE id = ?`,
		finAt, outcome, status, strings.TrimSpace(req.Reason), boolInt(req.Killed),
		req.ConversationID, req.ConversationID,
		req.SessionTitle, req.SessionTitle,
		req.AgentName, req.AgentName,
		req.AgentRole, req.AgentRole,
		req.GitRepo, req.GitRepo,
		req.GitBranch, req.GitBranch,
		req.Workspace, req.Workspace,
		now.UnixNano(), runID,
	)
	if err != nil {
		return contract.FinalizeResponse{}, err
	}
	frames, _ := s.listFramesLocked(ctx, runID)
	gaps := computeGaps(frames)
	run.Finalized = true
	run.FinalizedAt = finAt
	run.Outcome = outcome
	run.OutcomeDetail = strings.TrimSpace(req.Reason)
	man := contract.Manifest{
		RunID:         run.ID,
		RunName:       run.RunName,
		Hostname:      run.Hostname,
		ScreenW:       run.ScreenW,
		ScreenH:       run.ScreenH,
		Scale:         run.Scale,
		CreatedAt:     run.CreatedAt,
		Finalized:     true,
		FinalizedAt:   finAt,
		Outcome:       outcome,
		OutcomeDetail: run.OutcomeDetail,
		Killed:        run.Killed || req.Killed,
		Source:        run.Source,
		FrameCount:    len(frames),
		Frames:        frames,
		Gaps:          gaps,
	}
	if b, err := json.MarshalIndent(man, "", "  "); err == nil {
		_, _ = s.writeFilePrivate(fmt.Sprintf("runs/%s/manifest.json", runID), b, false)
	}
	run.Status = status
	run.Killed = run.Killed || req.Killed
	run.UpdatedUnix = now.UnixNano()
	s.writeRunJSON(run)
	return contract.FinalizeResponse{OK: true, FrameCount: len(frames), Gaps: gaps}, nil
}

func (s *Store) sessionIsMovedToBackgroundLocked(ctx context.Context, sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	var fgCount, userBgCount int
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN is_background = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_background = 1 AND lower(background_kind) = 'background' THEN 1 ELSE 0 END), 0)
		FROM runs
		WHERE session_id = ?`, sessionID).Scan(&fgCount, &userBgCount)
	return err == nil && fgCount == 0 && userBgCount > 0
}

func (s *Store) resolveSessionRunsLocked(ctx context.Context, sessionID string, runIDs []string) ([]RunRecord, error) {
	sessionID = strings.TrimSpace(sessionID)
	byID := make(map[string]RunRecord)
	addRun := func(r RunRecord) {
		if r.ID != "" {
			byID[r.ID] = r
		}
	}
	if strings.HasPrefix(sessionID, "run:") {
		rid := strings.TrimSpace(strings.TrimPrefix(sessionID, "run:"))
		if contract.ValidRunID(rid) {
			if r, err := s.getRunLocked(ctx, rid); err == nil {
				addRun(r)
			}
		}
	} else if sessionID != "" {
		rows, err := s.db.QueryContext(ctx, `SELECT `+runSelectCols+` FROM runs WHERE session_id = ? ORDER BY created_unix ASC, id ASC LIMIT 500`, sessionID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			if r, serr := scanRun(rows); serr == nil {
				addRun(r)
			}
		}
		_ = rows.Close()
		if len(byID) == 0 {
			rows2, err2 := s.db.QueryContext(ctx, `SELECT `+runSelectCols+` FROM runs WHERE conversation_id = ? ORDER BY created_unix ASC, id ASC LIMIT 200`, sessionID)
			if err2 == nil {
				for rows2.Next() {
					if r, serr := scanRun(rows2); serr == nil {
						addRun(r)
					}
				}
				_ = rows2.Close()
			}
		}
	}
	for _, rawID := range runIDs {
		rid := strings.TrimSpace(rawID)
		if !contract.ValidRunID(rid) {
			continue
		}
		if _, exists := byID[rid]; exists {
			continue
		}
		if r, err := s.getRunLocked(ctx, rid); err == nil {
			addRun(r)
		}
	}
	if len(byID) == 0 {
		return nil, ErrNotFound
	}
	out := make([]RunRecord, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// CompleteSession forces all active or waiting-for-user runs in a live widget
// session card to the completed state so reconcilers/OTLP hooks do not reopen them.
func (s *Store) CompleteSession(ctx context.Context, sessionID string, runIDs []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs, err := s.resolveSessionRunsLocked(ctx, sessionID, runIDs)
	if err != nil {
		return nil, err
	}
	explicit := make(map[string]bool, len(runIDs))
	wantFg := false
	wantBg := false
	for _, rawID := range runIDs {
		rid := strings.TrimSpace(rawID)
		if contract.ValidRunID(rid) {
			explicit[rid] = true
		}
	}
	if len(explicit) > 0 {
		for _, r := range runs {
			if explicit[r.ID] {
				if r.IsBackground {
					wantBg = true
				} else {
					wantFg = true
				}
			}
		}
	}
	now := time.Now().UTC()
	var completed []string
	for _, r := range runs {
		if len(explicit) > 0 && !explicit[r.ID] {
			if r.IsBackground && !wantBg {
				continue
			}
			if !r.IsBackground && !wantFg {
				continue
			}
		}
		needComplete := !r.Finalized
		if !needComplete {
			evs, _ := s.listEventsLocked(ctx, r.ID)
			frames, _ := s.listFramesLocked(ctx, r.ID)
			st := computeLocalRunStats(r, frames, evs, now)
			if st.StepStatus == contract.StepStatusWaitingForUser {
				needComplete = true
			}
		}
		if !needComplete {
			continue
		}
		if _, ferr := s.finalizeRunLocked(ctx, r.ID, contract.FinalizeRequest{
			Outcome:     contract.StepStatusCompleted,
			Status:      contract.StepStatusCompleted,
			Reason:      contract.ManualCompletedDetail,
			FinalizedAt: r.FinalizedAt,
		}); ferr != nil {
			return completed, ferr
		}
		completed = append(completed, r.ID)
	}
	return completed, nil
}

// SetSessionBackground moves all runs in a session to the background (background=true)
// or moves manually backgrounded runs back to foreground/Live (background=false).
func (s *Store) SetSessionBackground(ctx context.Context, sessionID string, runIDs []string, background bool) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs, err := s.resolveSessionRunsLocked(ctx, sessionID, runIDs)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().UnixNano()
	var updated []string
	for _, r := range runs {
		if background {
			nextKind := strings.TrimSpace(r.BackgroundKind)
			if nextKind == "" {
				nextKind = "background"
			}
			if r.IsBackground && r.BackgroundKind == nextKind {
				continue
			}
			if _, uerr := s.db.ExecContext(ctx, `UPDATE runs SET is_background = 1, background_kind = ?, updated_unix = ? WHERE id = ?`, nextKind, now, r.ID); uerr != nil {
				return updated, uerr
			}
			r.IsBackground = true
			r.BackgroundKind = nextKind
			r.UpdatedUnix = now
			s.writeRunJSON(r)
			updated = append(updated, r.ID)
			continue
		}
		kindLow := strings.ToLower(strings.TrimSpace(r.BackgroundKind))
		if kindLow != "" && kindLow != "background" {
			continue
		}
		if kindLow == "" && !contract.HasHumanPrompt(r.Prompt) {
			continue
		}
		if !r.IsBackground && r.BackgroundKind == "" {
			continue
		}
		if _, uerr := s.db.ExecContext(ctx, `UPDATE runs SET is_background = 0, background_kind = '', updated_unix = ? WHERE id = ?`, now, r.ID); uerr != nil {
			return updated, uerr
		}
		r.IsBackground = false
		r.BackgroundKind = ""
		r.UpdatedUnix = now
		s.writeRunJSON(r)
		updated = append(updated, r.ID)
	}
	return updated, nil
}

// GetManifest builds the run manifest.
func (s *Store) GetManifest(ctx context.Context, runID string) (contract.Manifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return contract.Manifest{}, err
	}
	frames, err := s.listFramesLocked(ctx, runID)
	if err != nil {
		return contract.Manifest{}, err
	}
	return contract.Manifest{
		RunID:         run.ID,
		RunName:       run.RunName,
		Hostname:      run.Hostname,
		ScreenW:       run.ScreenW,
		ScreenH:       run.ScreenH,
		Scale:         run.Scale,
		CreatedAt:     run.CreatedAt,
		Finalized:     run.Finalized,
		FinalizedAt:   run.FinalizedAt,
		Outcome:       run.Outcome,
		OutcomeDetail: run.OutcomeDetail,
		Killed:        run.Killed,
		Source:        run.Source,
		FrameCount:    len(frames),
		Frames:        frames,
		Gaps:          computeGaps(frames),
	}, nil
}

func (s *Store) listFramesLocked(ctx context.Context, runID string) ([]contract.StoredFrame, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sidecar_json, description, width, height FROM frames WHERE run_id = ? ORDER BY seq ASC, branch ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]contract.StoredFrame, 0)
	for rows.Next() {
		var raw, desc string
		var w, h int
		if err := rows.Scan(&raw, &desc, &w, &h); err != nil {
			return nil, err
		}
		var sf contract.StoredFrame
		if json.Unmarshal([]byte(raw), &sf) == nil {
			if desc != "" {
				sf.Description = desc
			}
			if sf.Width == 0 && w > 0 {
				sf.Width = w
			}
			if sf.Height == 0 && h > 0 {
				sf.Height = h
			}
			out = append(out, sf)
		}
	}
	return out, rows.Err()
}

func computeGaps(frames []contract.StoredFrame) []contract.Gap {
	var seqs []int
	for _, f := range frames {
		if f.Branch == "" && f.Seq > 0 && f.Seq < contract.ArtifactSeqBase {
			seqs = append(seqs, f.Seq)
		}
	}
	sort.Ints(seqs)
	gaps := make([]contract.Gap, 0)
	prev := 0
	for _, sq := range seqs {
		if sq > prev+1 {
			missing := make([]int, 0, sq-prev-1)
			for m := prev + 1; m < sq && len(missing) < 64; m++ {
				missing = append(missing, m)
			}
			gaps = append(gaps, contract.Gap{AfterSeq: prev, Missing: missing})
		}
		if sq > prev {
			prev = sq
		}
	}
	return gaps
}

// ListEvents returns all trace events for runID ordered chronologically.
func (s *Store) ListEvents(ctx context.Context, runID string) ([]StoredEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listEventsLocked(ctx, runID)
}

func (s *Store) listEventsLocked(ctx context.Context, runID string) ([]StoredEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			redacted, truncated, span_id
		FROM trace_events WHERE run_id = ? ORDER BY ts_unix ASC, rowid ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StoredEvent, 0)
	for rows.Next() {
		var ev StoredEvent
		var red, trunc int
		if err := rows.Scan(
			&ev.ID, &ev.RunID, &ev.Kind, &ev.Ts, &ev.TsUnix, &ev.DurationMS, &ev.ToolName, &ev.Harness,
			&ev.Model, &ev.Hostname, &ev.Status, &ev.Text, &ev.Args, &ev.Result,
			&ev.InputTokens, &ev.OutputTokens, &ev.CacheReadTokens, &ev.TotalTokens,
			&red, &trunc, &ev.SpanID,
		); err != nil {
			return nil, err
		}
		ev.Redacted = red != 0
		ev.Truncated = trunc != 0
		out = append(out, ev)
	}
	return out, rows.Err()
}

// AddComment stores a local mid-run human comment or screenshot pin and bumps feedbackSeq.
func (s *Store) AddComment(ctx context.Context, runID string, seq int, eventID string, x, y *float64, author, text string) (LocalComment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.getRunLocked(ctx, runID); err != nil {
		return LocalComment{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return LocalComment{}, errors.New("comment text is required")
	}
	if len(text) > 8000 {
		text = text[:8000]
	}
	author = strings.TrimSpace(author)
	if author == "" {
		author = "you (local)"
	}
	now := time.Now().UTC()
	var rb [8]byte
	_, _ = rand.Read(rb[:])
	c := LocalComment{
		ID:          "cmt_" + hex.EncodeToString(rb[:]),
		RunID:       runID,
		Seq:         seq,
		EventID:     strings.TrimSpace(eventID),
		X:           x,
		Y:           y,
		Author:      author,
		Text:        text,
		CreatedAt:   now.Format(time.RFC3339Nano),
		CreatedUnix: now.UnixNano(),
	}
	var xv, yv any
	if x != nil {
		xv = *x
	}
	if y != nil {
		yv = *y
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO comments (id, run_id, seq, event_id, x, y, author, text, created_at, created_unix)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.RunID, c.Seq, c.EventID, xv, yv, c.Author, c.Text, c.CreatedAt, c.CreatedUnix,
	)
	if err != nil {
		return LocalComment{}, err
	}
	s.feedbackSeq.Add(1)
	s.recomputeRunCountersLocked(ctx, runID)
	return c, nil
}

// ListComments returns comments for runID (or all runs in the same session when includeSession is true).
func (s *Store) ListComments(ctx context.Context, runID string, includeSession bool) ([]LocalComment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return nil, err
	}
	var rows *sql.Rows
	if includeSession && run.SessionID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT c.id, c.run_id, c.seq, c.event_id, c.x, c.y, c.author, c.text, c.created_at, c.created_unix
			FROM comments c
			JOIN runs r ON r.id = c.run_id
			WHERE r.session_id = ?
			ORDER BY c.created_unix ASC`, run.SessionID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, run_id, seq, event_id, x, y, author, text, created_at, created_unix
			FROM comments WHERE run_id = ? ORDER BY created_unix ASC`, runID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LocalComment, 0)
	for rows.Next() {
		var c LocalComment
		var nx, ny sql.NullFloat64
		if err := rows.Scan(&c.ID, &c.RunID, &c.Seq, &c.EventID, &nx, &ny, &c.Author, &c.Text, &c.CreatedAt, &c.CreatedUnix); err != nil {
			return nil, err
		}
		if nx.Valid {
			v := nx.Float64
			c.X = &v
		}
		if ny.Valid {
			v := ny.Float64
			c.Y = &v
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListRuns returns local runs matching filter, newest first.
func (s *Store) ListRuns(ctx context.Context, f ListFilter) ([]RunRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := f.Limit
	if limit <= 0 || limit > 5000 {
		limit = 200
	}
	var conds []string
	var args []any
	if f.Harness != "" {
		conds = append(conds, `LOWER(r.harness) = LOWER(?)`)
		args = append(args, f.Harness)
	}
	if f.Model != "" {
		conds = append(conds, `LOWER(r.model) LIKE LOWER(?)`)
		args = append(args, "%"+f.Model+"%")
	}
	if f.SessionID != "" {
		sessRuns, serr := s.sessionRunsLocked(ctx, f.SessionID, true)
		if serr != nil {
			if errors.Is(serr, ErrNotFound) {
				return []RunRecord{}, nil
			}
			return nil, serr
		}
		if len(sessRuns) == 0 {
			return []RunRecord{}, nil
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(sessRuns)), ",")
		conds = append(conds, `r.id IN (`+placeholders+`)`)
		for _, sr := range sessRuns {
			args = append(args, sr.ID)
		}
	}
	if f.Status == "running" {
		conds = append(conds, `r.finalized = 0`)
	} else if f.Status == "completed" {
		conds = append(conds, `r.finalized = 1`)
	}
	if f.HasShots {
		conds = append(conds, `r.frame_count > 0`)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		conds = append(conds, `(
			LOWER(r.prompt) LIKE LOWER(?) OR LOWER(r.run_name) LIKE LOWER(?) OR
			LOWER(r.session_title) LIKE LOWER(?) OR LOWER(r.session_id) LIKE LOWER(?) OR
			LOWER(r.git_repo) LIKE LOWER(?) OR LOWER(r.git_branch) LIKE LOWER(?) OR
			LOWER(r.harness) LIKE LOWER(?) OR LOWER(r.model) LIKE LOWER(?) OR
			LOWER(r.hostname) LIKE LOWER(?) OR
			EXISTS (SELECT 1 FROM trace_events e WHERE e.run_id = r.id AND (
				LOWER(e.text) LIKE LOWER(?) OR LOWER(e.tool_name) LIKE LOWER(?) OR
				LOWER(e.args) LIKE LOWER(?) OR LOWER(e.result) LIKE LOWER(?)
			))
		)`)
		args = append(args, like, like, like, like, like, like, like, like, like, like, like, like, like)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	q := `SELECT ` + prefixedRunCols("r.") + ` FROM runs r` + where + ` ORDER BY r.created_unix DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RunRecord, 0)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func prefixedRunCols(prefix string) string {
	cols := strings.Split(runSelectCols, ",")
	for i, c := range cols {
		cols[i] = prefix + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}

// GetRunDetail returns full step detail (run, frames, events, comments, session siblings).
type RunDetail struct {
	Run      RunRecord              `json:"run"`
	Frames   []contract.StoredFrame `json:"frames"`
	Events   []StoredEvent          `json:"events"`
	Comments []LocalComment         `json:"comments"`
	Siblings []RunRecord            `json:"siblings,omitempty"`
}

func (s *Store) GetRunDetail(ctx context.Context, runID string) (RunDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return RunDetail{}, err
	}
	frames, err := s.listFramesLocked(ctx, runID)
	if err != nil {
		return RunDetail{}, err
	}
	events, err := s.listEventsLocked(ctx, runID)
	if err != nil {
		return RunDetail{}, err
	}
	comments := make([]LocalComment, 0)
	crows, err := s.db.QueryContext(ctx, `SELECT id, run_id, seq, event_id, x, y, author, text, created_at, created_unix FROM comments WHERE run_id = ? ORDER BY created_unix ASC`, runID)
	if err == nil {
		defer crows.Close()
		for crows.Next() {
			var c LocalComment
			var nx, ny sql.NullFloat64
			if crows.Scan(&c.ID, &c.RunID, &c.Seq, &c.EventID, &nx, &ny, &c.Author, &c.Text, &c.CreatedAt, &c.CreatedUnix) == nil {
				if nx.Valid {
					v := nx.Float64
					c.X = &v
				}
				if ny.Valid {
					v := ny.Float64
					c.Y = &v
				}
				comments = append(comments, c)
			}
		}
	}
	var siblings []RunRecord
	if run.SessionID != "" {
		srows, err := s.db.QueryContext(ctx, `SELECT `+runSelectCols+` FROM runs WHERE session_id = ? ORDER BY created_unix ASC LIMIT 50`, run.SessionID)
		if err == nil {
			defer srows.Close()
			for srows.Next() {
				if sr, err := scanRun(srows); err == nil {
					siblings = append(siblings, sr)
				}
			}
		}
	}
	return RunDetail{
		Run:      run,
		Frames:   frames,
		Events:   events,
		Comments: comments,
		Siblings: siblings,
	}, nil
}

// DeleteRun removes a run from SQLite and deletes its runs/<id> directory on disk.
func (s *Store) DeleteRun(ctx context.Context, runID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, runID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if dir, err := s.safePath("runs/" + runID); err == nil {
		_ = os.RemoveAll(dir)
	}
	return nil
}

// DeleteSession removes all runs belonging to sessionID (including linked
// background wakeups, subagents, and background tasks) from SQLite and disk.
func (s *Store) DeleteSession(ctx context.Context, sessionID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs, err := s.sessionRunsLocked(ctx, sessionID, false)
	if err != nil {
		return 0, err
	}
	if len(runs) == 0 {
		return 0, ErrNotFound
	}
	ids := make([]string, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	for start := 0; start < len(ids); start += 200 {
		end := start + 200
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if _, err = s.db.ExecContext(ctx, `DELETE FROM runs WHERE id IN (`+placeholders+`)`, args...); err != nil {
			return 0, err
		}
	}
	for _, id := range ids {
		if dir, err := s.safePath("runs/" + id); err == nil {
			_ = os.RemoveAll(dir)
		}
	}
	return len(ids), nil
}

// OpenReconcileRuns returns open (unfinalized) runs for `23step reconcile`.
func (s *Store) OpenReconcileRuns(ctx context.Context, hostname string) ([]contract.OpenReconcileRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `SELECT id, session_id, conversation_id, harness, hostname, created_at, is_background FROM runs WHERE finalized = 0`
	var args []any
	if strings.TrimSpace(hostname) != "" {
		q += ` AND (hostname = '' OR LOWER(hostname) = LOWER(?))`
		args = append(args, strings.TrimSpace(hostname))
	}
	q += ` ORDER BY created_unix DESC LIMIT 100`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]contract.OpenReconcileRun, 0)
	for rows.Next() {
		var r contract.OpenReconcileRun
		var isBg int
		if err := rows.Scan(&r.RunID, &r.SessionID, &r.ConversationID, &r.Harness, &r.Hostname, &r.CreatedAt, &isBg); err != nil {
			return nil, err
		}
		r.IsBackground = isBg != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// Prune deletes finalized runs older than retain or exceeding maxBytes on disk.
func (s *Store) Prune(ctx context.Context, retain time.Duration, maxBytes int64) (deleted int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if retain > 0 {
		cutoff := time.Now().UTC().Add(-retain).UnixNano()
		rows, qerr := s.db.QueryContext(ctx, `SELECT id FROM runs WHERE finalized = 1 AND updated_unix < ?`, cutoff)
		if qerr != nil {
			return 0, qerr
		}
		var expired []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				expired = append(expired, id)
			}
		}
		_ = rows.Close()
		for _, id := range expired {
			if _, derr := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, id); derr == nil {
				if dir, perr := s.safePath("runs/" + id); perr == nil {
					_ = os.RemoveAll(dir)
				}
				deleted++
			}
		}
	}

	if maxBytes > 0 {
		runsRoot := filepath.Join(s.root, "runs")
		total := dirSize(runsRoot)
		if total > maxBytes {
			rows, qerr := s.db.QueryContext(ctx, `SELECT id FROM runs WHERE finalized = 1 ORDER BY updated_unix ASC`)
			if qerr != nil {
				return deleted, qerr
			}
			var oldest []string
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil {
					oldest = append(oldest, id)
				}
			}
			_ = rows.Close()
			for _, id := range oldest {
				if total <= maxBytes {
					break
				}
				dir, perr := s.safePath("runs/" + id)
				if perr != nil {
					continue
				}
				sz := dirSize(dir)
				if _, derr := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, id); derr == nil {
					_ = os.RemoveAll(dir)
					total -= sz
					deleted++
				}
			}
		}
	}
	return deleted, nil
}

func dirSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// ParseSizeBytes parses human disk limits such as "500MB", "2GB", or raw bytes.
func ParseSizeBytes(raw string) (int64, error) {
	s := strings.TrimSpace(strings.ToUpper(raw))
	if s == "" || s == "0" {
		return 0, nil
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "TB"):
		mult = 1 << 40
		s = strings.TrimSuffix(s, "TB")
	case strings.HasSuffix(s, "GB"):
		mult = 1 << 30
		s = strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "MB"):
		mult = 1 << 20
		s = strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "KB"):
		mult = 1 << 10
		s = strings.TrimSuffix(s, "KB")
	case strings.HasSuffix(s, "B"):
		s = strings.TrimSuffix(s, "B")
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid disk size %q", raw)
	}
	return int64(n * float64(mult)), nil
}

// ListRunsBySession returns all runs belonging to sessionID (including linked
// background wakeups, subagents, and background tasks) ordered chronologically.
func (s *Store) ListRunsBySession(ctx context.Context, sessionID string) ([]RunRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs, err := s.sessionRunsLocked(ctx, sessionID, true)
	if err != nil {
		return nil, err
	}
	if runs == nil {
		return []RunRecord{}, nil
	}
	return runs, nil
}

// DeleteComment removes a comment by id from runID, bumps feedbackSeq, and returns remaining run comments.
func (s *Store) DeleteComment(ctx context.Context, runID, commentID string) ([]LocalComment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.getRunLocked(ctx, runID); err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM comments WHERE run_id = ? AND id = ?`, runID, commentID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	s.feedbackSeq.Add(1)
	s.recomputeRunCountersLocked(ctx, runID)
	rows, err := s.db.QueryContext(ctx, `SELECT id, run_id, seq, event_id, x, y, author, text, created_at, created_unix FROM comments WHERE run_id = ? ORDER BY created_unix ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LocalComment, 0)
	for rows.Next() {
		var c LocalComment
		var nx, ny sql.NullFloat64
		if err := rows.Scan(&c.ID, &c.RunID, &c.Seq, &c.EventID, &nx, &ny, &c.Author, &c.Text, &c.CreatedAt, &c.CreatedUnix); err != nil {
			return nil, err
		}
		if nx.Valid {
			v := nx.Float64
			c.X = &v
		}
		if ny.Valid {
			v := ny.Float64
			c.Y = &v
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetEvent returns one trace event for runID by event ID.
func (s *Store) GetEvent(ctx context.Context, runID, eventID string) (StoredEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ev StoredEvent
	var red, trunc int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			redacted, truncated, span_id
		FROM trace_events WHERE run_id = ? AND id = ?`, runID, eventID).Scan(
		&ev.ID, &ev.RunID, &ev.Kind, &ev.Ts, &ev.TsUnix, &ev.DurationMS, &ev.ToolName, &ev.Harness,
		&ev.Model, &ev.Hostname, &ev.Status, &ev.Text, &ev.Args, &ev.Result,
		&ev.InputTokens, &ev.OutputTokens, &ev.CacheReadTokens, &ev.TotalTokens,
		&red, &trunc, &ev.SpanID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return StoredEvent{}, false, nil
	}
	if err != nil {
		return StoredEvent{}, false, err
	}
	ev.Redacted = red != 0
	ev.Truncated = trunc != 0
	return ev, true, nil
}

// HasFrame reports whether a frame with seq exists in runID.
func (s *Store) HasFrame(ctx context.Context, runID string, seq int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cnt int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM frames WHERE run_id = ? AND seq = ?`, runID, seq).Scan(&cnt); err != nil {
		return false, err
	}
	return cnt > 0, nil
}

// HasFrameBlob reports whether an uploaded PNG (or deduplicated target PNG) exists on disk.
func (s *Store) HasFrameBlob(ctx context.Context, runID, branch string, seq int) bool {
	branch = contract.NormalizeBranch(branch)
	targetSeq := seq
	s.mu.Lock()
	var identical int
	_ = s.db.QueryRowContext(ctx, `SELECT identical_to_seq FROM frames WHERE run_id = ? AND branch = ? AND seq = ?`, runID, branch, seq).Scan(&identical)
	s.mu.Unlock()
	if identical > 0 {
		targetSeq = identical
	}
	full, err := s.safePath(frameKey(runID, branch, targetSeq, "png"))
	if err != nil {
		return false
	}
	st, err := os.Stat(full)
	return err == nil && !st.IsDir() && st.Size() > 0
}

// StoredAnnotationRecord associates a persisted annotation with its run and key.
type StoredAnnotationRecord struct {
	RunID string
	Key   string
	Ann   contract.Annotation
}

func (s *Store) getAnnotationLocked(ctx context.Context, runID, key string) (contract.Annotation, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM annotations WHERE run_id = ? AND ann_key = ?`, runID, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Annotation{}, false, nil
	}
	if err != nil {
		return contract.Annotation{}, false, err
	}
	var ann contract.Annotation
	if err := json.Unmarshal([]byte(raw), &ann); err != nil {
		return contract.Annotation{}, false, err
	}
	if ann.Strokes == nil {
		ann.Strokes = []contract.Stroke{}
	}
	if ann.Notes == nil {
		ann.Notes = []contract.Pin{}
	}
	return ann, true, nil
}

// ListAnnotations returns all stored annotations for runID keyed by ann_key
// ("frame:<seq>", "cmd:<seq>", "event:<id>", "prompt").
func (s *Store) ListAnnotations(ctx context.Context, runID string) (map[string]contract.Annotation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT ann_key, payload_json FROM annotations WHERE run_id = ?`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]contract.Annotation)
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var ann contract.Annotation
		if json.Unmarshal([]byte(raw), &ann) == nil {
			if ann.Strokes == nil {
				ann.Strokes = []contract.Stroke{}
			}
			if ann.Notes == nil {
				ann.Notes = []contract.Pin{}
			}
			out[key] = ann
		}
	}
	return out, rows.Err()
}

// ListSessionAnnotations returns all annotations for runID (or the whole session when includeSession is true).
func (s *Store) ListSessionAnnotations(ctx context.Context, runID string, includeSession bool) ([]StoredAnnotationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.getRunLocked(ctx, runID)
	if err != nil {
		return nil, err
	}
	var rows *sql.Rows
	if includeSession && run.SessionID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT a.run_id, a.ann_key, a.payload_json
			FROM annotations a
			JOIN runs r ON r.id = a.run_id
			WHERE r.session_id = ?
			ORDER BY a.updated_unix ASC`, run.SessionID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT run_id, ann_key, payload_json
			FROM annotations WHERE run_id = ?
			ORDER BY updated_unix ASC`, runID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StoredAnnotationRecord, 0)
	for rows.Next() {
		var rec StoredAnnotationRecord
		var raw string
		if err := rows.Scan(&rec.RunID, &rec.Key, &raw); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &rec.Ann) == nil {
			out = append(out, rec)
		}
	}
	return out, rows.Err()
}

// PutAnnotation validates optimistic concurrency (If-Match version), reconciles pin metadata,
// stores the annotation, and bumps feedbackSeq. On version mismatch it returns (current, ErrConflict).
func (s *Store) PutAnnotation(ctx context.Context, runID, key string, ann contract.Annotation, matchVersion int, author string, validateTextPins bool) (contract.Annotation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.getRunLocked(ctx, runID); err != nil {
		return contract.Annotation{}, err
	}
	current, found, err := s.getAnnotationLocked(ctx, runID, key)
	if err != nil {
		return contract.Annotation{}, err
	}
	have := 0
	if found {
		have = current.Version
	}
	if matchVersion != have {
		if !found {
			current = contract.Annotation{Seq: ann.Seq, Strokes: []contract.Stroke{}, Notes: []contract.Pin{}}
		}
		return current, ErrConflict
	}
	if strings.TrimSpace(author) == "" {
		author = "local"
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	pins, err := contract.ReconcilePins(current.Notes, ann.Notes, author, nowStr)
	if err != nil {
		return contract.Annotation{}, err
	}
	if validateTextPins {
		if err := contract.ValidateTextFramePins(pins); err != nil {
			return contract.Annotation{}, err
		}
	}
	ann.Notes = pins
	if ann.Strokes == nil {
		ann.Strokes = []contract.Stroke{}
	}
	for i := range ann.Strokes {
		if !contract.ValidObjectID(ann.Strokes[i].ID) {
			id, err := contract.NewObjectID()
			if err != nil {
				return contract.Annotation{}, err
			}
			ann.Strokes[i].ID = id
		}
	}
	ann.Version = have + 1
	raw, err := json.Marshal(ann)
	if err != nil {
		return contract.Annotation{}, err
	}
	nowUnix := time.Now().UTC().UnixNano()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO annotations (run_id, ann_key, payload_json, version, updated_unix)
		VALUES (?,?,?,?,?)
		ON CONFLICT(run_id, ann_key) DO UPDATE SET
			payload_json = excluded.payload_json,
			version = excluded.version,
			updated_unix = excluded.updated_unix`,
		runID, key, string(raw), ann.Version, nowUnix,
	)
	if err != nil {
		return contract.Annotation{}, err
	}
	s.feedbackSeq.Add(1)
	return ann, nil
}

// GetPref reads a persisted local UI preference value from kv_prefs.
func (s *Store) GetPref(ctx context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv_prefs WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetPref stores a local UI preference value in kv_prefs.
func (s *Store) SetPref(ctx context.Context, key, val string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO kv_prefs (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, val)
	return err
}

// ListFrames returns all stored frames for runID ordered by seq.
func (s *Store) ListFrames(ctx context.Context, runID string) ([]contract.StoredFrame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listFramesLocked(ctx, runID)
}

// ListDistinctFilterOptions returns distinct harnesses, models, and hostnames recorded locally.
func (s *Store) ListDistinctFilterOptions(ctx context.Context) (harnesses, models, hostnames []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	readCol := func(q string) []string {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if rows.Scan(&v) == nil && strings.TrimSpace(v) != "" {
				out = append(out, strings.TrimSpace(v))
			}
		}
		return out
	}
	harnesses = readCol(`SELECT DISTINCT harness FROM runs WHERE harness <> '' ORDER BY LOWER(harness) ASC LIMIT 100`)
	models = readCol(`SELECT DISTINCT model FROM runs WHERE model <> '' ORDER BY LOWER(model) ASC LIMIT 100`)
	hostnames = readCol(`SELECT DISTINCT hostname FROM runs WHERE hostname <> '' ORDER BY LOWER(hostname) ASC LIMIT 100`)
	return harnesses, models, hostnames
}

// CollectProgressSamples loads up to limit recent completed, non-aborted local
// runs so live progress estimation calibrates from local dashboard history.
func (s *Store) CollectProgressSamples(ctx context.Context, limit int) ([]contract.ProgressSample, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 400 {
		limit = 240
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT r.is_background, r.model, r.harness,
		       r.frame_count, r.event_count, r.thought_count, r.output_tokens,
		       r.created_at, r.finalized_at,
		       COALESCE((SELECT SUM(CASE WHEN te.kind IN ('tool_call', 'command') THEN 1 ELSE 0 END)
		                 FROM trace_events te WHERE te.run_id = r.id), 0),
		       COALESCE((SELECT MIN(te.ts_unix) FROM trace_events te WHERE te.run_id = r.id AND te.ts_unix > 0), 0),
		       COALESCE((SELECT MAX(te.ts_unix + CASE WHEN te.duration_ms > 0 THEN te.duration_ms * 1000000 ELSE 0 END)
		                 FROM trace_events te WHERE te.run_id = r.id AND te.ts_unix > 0), 0)
		FROM runs r
		WHERE r.finalized = 1
		  AND r.killed = 0
		  AND LOWER(r.outcome) NOT IN ('error', 'quota_exceeded', 'stopped_by_user')
		  AND LOWER(r.status) NOT IN ('error', 'failed', 'stopped')
		ORDER BY r.created_unix DESC, r.id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]contract.ProgressSample, 0, 64)
	for rows.Next() {
		var isBg int
		var model, harness, createdAt, finalizedAt string
		var frameCnt, evCnt, thoughtCnt, actionCnt int
		var outTok, minSpanUnix, maxSpanUnix int64
		if err := rows.Scan(
			&isBg, &model, &harness,
			&frameCnt, &evCnt, &thoughtCnt, &outTok,
			&createdAt, &finalizedAt,
			&actionCnt, &minSpanUnix, &maxSpanUnix,
		); err != nil {
			return nil, err
		}

		workSteps := thoughtCnt + actionCnt + frameCnt
		if workSteps <= 0 && evCnt > 0 {
			workSteps = (evCnt+1)/2 + frameCnt
		}

		var durMS int64
		if minSpanUnix > 0 && maxSpanUnix >= minSpanUnix {
			durMS = (maxSpanUnix - minSpanUnix) / int64(time.Millisecond)
		}
		if finAt, ok1 := contract.ParseStepTime(finalizedAt); ok1 {
			if crAt, ok2 := contract.ParseStepTime(createdAt); ok2 && finAt.After(crAt) {
				wallMS := finAt.Sub(crAt).Milliseconds()
				if durMS <= 0 || (wallMS > durMS && wallMS <= 30*60*1000 && wallMS <= durMS*4+15000) {
					durMS = wallMS
				}
			}
		}
		if workSteps <= 0 && durMS < 500 {
			continue
		}
		if durMS > 45*60*1000 {
			durMS = 45 * 60 * 1000
		}
		out = append(out, contract.ProgressSample{
			IsBackground: isBg != 0,
			Model:        strings.TrimSpace(model),
			Harness:      strings.TrimSpace(harness),
			WorkSteps:    workSteps,
			DurationMS:   durMS,
			OutputTokens: outTok,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// LatestAgentNote returns the most recent step-level agent annotation (from MCP annotate_run), if any.
func (s *Store) LatestAgentNote(ctx context.Context, runID string) string {
	if s == nil || runID == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var text string
	err := s.db.QueryRowContext(ctx, `
		SELECT text FROM comments
		WHERE run_id = ? AND seq = 0 AND LOWER(author) = 'agent'
		ORDER BY created_unix DESC LIMIT 1`, runID,
	).Scan(&text)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(text)
}

// LatestForegroundRunIDs returns, for each non-empty session ID in sessionIDs,
// the ID of the newest non-background run in that session.
func (s *Store) LatestForegroundRunIDs(ctx context.Context, sessionIDs []string) map[string]string {
	out := make(map[string]string)
	if s == nil || len(sessionIDs) == 0 {
		return out
	}
	seen := make(map[string]struct{}, len(sessionIDs))
	args := make([]any, 0, len(sessionIDs))
	placeholders := make([]string, 0, len(sessionIDs))
	for _, raw := range sessionIDs {
		sid := strings.TrimSpace(raw)
		if sid == "" || strings.HasPrefix(sid, "run:") {
			continue
		}
		if _, dup := seen[sid]; dup {
			continue
		}
		seen[sid] = struct{}{}
		placeholders = append(placeholders, "?")
		args = append(args, sid)
	}
	if len(args) == 0 {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, id
		FROM runs
		WHERE is_background = 0 AND session_id IN (`+strings.Join(placeholders, ",")+`)
		ORDER BY created_unix DESC, id DESC`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sid, rid string
		if rows.Scan(&sid, &rid) == nil && sid != "" && rid != "" {
			if _, exists := out[sid]; !exists {
				out[sid] = rid
			}
		}
	}
	return out
}

func runStatusAllowsCommitReady(status string, killed bool) bool {
	if killed {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case contract.StepStatusError, contract.StepStatusStoppedByUser, contract.StepStatusQuotaExceeded:
		return false
	default:
		return true
	}
}

func effectiveCommitBranch(r RunRecord) string {
	if b := contract.CleanCommitBranch(r.CommitBranch); b != "" {
		return b
	}
	return contract.CleanCommitBranch(r.GitBranch)
}
