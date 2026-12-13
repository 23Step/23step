package tenant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	SeedOrgID           = "org_23step"
	SeedEmail           = "konradjanica@23step.com"
	ScopeRead           = "runs:read"
	ScopeWrite          = "runs:write"
	ScopeLaunch         = "sessions:launch"
	ScopePluginsRead    = "plugins:read"
	ScopePluginsComment = "plugins:comment"
	ScopePluginsTasks   = "plugins:tasks"
	ScopePluginsWrite   = "plugins:write"
	LegacyScopeRead     = "steps:read"
	LegacyScopeWrite    = "steps:write"
	KeyPrefixTag        = "st_"
	// LegacyTTL is how long an imported shared token keeps working.
	LegacyTTL = 30 * 24 * time.Hour
	// SchemaVersion is the applied DDL generation. The migrate job skips a
	// version that is already recorded, so a repeat run does not take
	// ACCESS EXCLUSIVE locks. Services only check this; they never migrate.
	SchemaVersion = 68
	// RetentionDefault is the period applied until an owner chooses another.
	// NULL retention_days means keep forever. RetentionMin, RetentionMax, and
	// RetentionMaxEnterprise bound finite periods per plan tier.
	RetentionDefault       = 30
	RetentionMin           = 1
	RetentionMax           = 365
	RetentionMaxEnterprise = 3650
	DiscHidden             = "hidden"
	DiscSquad        = "squad"
	DiscTeam         = "team"
	DiscOrg          = "org"
)

var roleName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

var (
	ErrNotFound = errors.New("not found")
	// ErrLink is a previous-step link the server will not store.
	ErrLink              = errors.New("step link rejected")
	ErrLimited           = errors.New("rate limit")
	ErrScope             = errors.New("missing scope")
	ErrExists            = errors.New("exists")
	ErrPastFrame         = errors.New("seq past last frame")
	ErrNoteFull          = errors.New("frame note full")
	ErrNoActiveRun       = errors.New("no active run")
	ErrRetention         = errors.New("retention out of range")
	ErrDefaultVisibility = errors.New("default visibility must be private, squad, team, or org")
	ErrNotOrgMember      = errors.New("member must belong to the organization")
	ErrNotTeamMember     = errors.New("member must belong to the squad's team")
	ErrInvalidName       = errors.New("name is required")
	ErrOwnerRequired     = errors.New("cannot remove organization owner")
	ErrMemberDisabled    = errors.New("member is disabled")
	ErrSeatLimit         = errors.New("plan seat limit reached")
	ErrForbidden         = errors.New("forbidden")
	ErrConflict          = errors.New("version conflict")
	ErrAPIKeysDisabled   = errors.New("api keys are disabled by organization policy")
	ErrLaunchesDisabled  = errors.New("remote session launches are disabled by organization policy")
	ErrOrgLimit          = errors.New("organization limit reached")
	ErrInviteExpired     = errors.New("invite link has expired")
	ErrInviteRevoked     = errors.New("invite link has been revoked")
	ErrInviteExhausted   = errors.New("invite link has reached its maximum uses")
)

// CommandPerSecond is the per-key rate limit for recorded commands: ten events a second.
const CommandPerSecond = 10

// MaxFrameNoteRunes is the stored cap for every agent note on one frame.
const MaxFrameNoteRunes = 2000

// Principal is the only identity a request is allowed to act as.
// OrgID always comes from the credential, never from tool arguments.
type Principal struct {
	UserID    string
	OrgID     string
	Email     string
	KeyID     string
	Scopes    map[string]bool
	Session   bool   // set only for a Google session, never for an API key
	Legacy    bool   // imported STEP23_TOKEN; MCP rejects these
	UploadRun string // set for a run-scoped upload token; empty for every other principal
}

func (p Principal) Has(scope string) bool {
	if p.Scopes == nil {
		return false
	}
	if p.Scopes[scope] {
		return true
	}
	switch scope {
	case ScopeRead, LegacyScopeRead:
		return p.Scopes[ScopeRead] || p.Scopes[LegacyScopeRead]
	case ScopeWrite, LegacyScopeWrite:
		return p.Scopes[ScopeWrite] || p.Scopes[LegacyScopeWrite]
	case ScopePluginsComment, ScopePluginsTasks:
		return p.Scopes[ScopePluginsWrite]
	case ScopePluginsWrite:
		return p.Scopes[ScopePluginsComment] && p.Scopes[ScopePluginsTasks]
	}
	return false
}

// CanMintTokens reports whether this principal is a human session allowed to
// create or revoke API keys and upload tokens. Write, UI, read, legacy, and
// run-scoped upload tokens can never create or revoke tokens.
func (p Principal) CanMintTokens() bool {
	return p.Session && p.KeyID == "" && p.UploadRun == "" && !p.Legacy
}

// SeesPromptChain reports whether this caller may see a step's prompt without
// consulting team/squad tables (for org/public/owner/key checks). Callers with
// a DB handle should prefer DB.CanViewPromptChain for squad and team runs.
func (p Principal) SeesPromptChain(run RunMeta) bool {
	if p.KeyID != "" && !p.Session && p.Email == "" && p.OrgID != "" && p.OrgID == run.OrgID {
		return true
	}
	if p.Email != "" && strings.EqualFold(p.Email, run.OwnerEmail) {
		return true
	}
	if run.Visibility == "public" {
		return true
	}
	if p.Email != "" && p.OrgID != "" && p.OrgID == run.OrgID && run.Visibility == "org" {
		return true
	}
	return false
}

type Org struct {
	ID                  string
	Name                string
	OwnerEmail          string
	Plan                string
	PlanStatus          string
	StripeCustomer      string
	StripeSub           string
	RetentionDays       *int // nil keeps a paid org's steps forever after the owner saves that choice
	RetentionConfirmed  bool
	DowngradedAt        string
	DefaultVisibility   string
	PrimaryDomain       string
	AutoEnableDomain    bool
	OnboardingCompleted bool
	RedactPII           bool
	RedactPIISet        bool
	AICreditsMonth         string
	AICreditsUsed          int
	AICreditsExtra         int
	AutoLastLookCount         int
	EnterpriseSeats        int
	EnterpriseRunsPerMonth int
	EnterpriseAICredits    int
	APIKeysDisabled        bool
	LaunchesDisabled       bool
	SelfHost               bool
	SelfHostEnterprise     bool
}

// EffectiveDefaultVisibility returns the org's default visibility for new runs.
func (o Org) EffectiveDefaultVisibility() string {
	switch o.DefaultVisibility {
	case "squad", "team", "org":
		return o.DefaultVisibility
	default:
		return "private"
	}
}

// EffectiveRedactPII reports whether PII (such as email addresses) should be
// redacted from stored text for this org. Defaults to true when unset.
func (o Org) EffectiveRedactPII() bool {
	if !o.RedactPIISet {
		return true
	}
	return o.RedactPII
}

type KeyInfo struct {
	ID        string
	Name      string
	Prefix    string
	Last4     string
	Scopes    string
	Revoked   bool
	CreatedAt string
	RevokedAt string
}

type RunMeta struct {
	ID              string
	OrgID           string
	OwnerEmail      string
	Name            string
	Hostname        string
	Source          string
	Visibility      string
	Discoverability string
	Description     string
	ShareID         string
	ScreenW         int
	ScreenH         int
	CreatedAt       string
	CreatedUnix     int64
	Finalized       bool
	CorrelationID   string
	KeyID           string
	Prompt          string
	PromptRedacted  bool
	PromptTruncated bool
	SessionID       string
	PreviousRunID   string
	FrameCount      int
	CommandCount    int
	EventCount      int
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	TotalTokens     int64
	WindowTitle      string
	App              string
	Harness            string
	Model              string
	ScreenshotCount    int
	ToolErrorCount     int
	OtherErrorCount    int
	FailedCommandCount int
	ErrorCount         int
	SubstantiveEvents  int
	EmptyHeartbeats    int
	MinSpanUnix        int64
	MaxSpanUnix        int64
	LastActivityUnix   int64
	UsageSummaryJSON   string
	SummarySynced      bool
	ManifestSynced     bool
	FinalizedAt        string
	Outcome            string
	OutcomeDetail      string
	MinFrameTS         string
	MaxFrameTS         string
	PreviewSeq         int
	PreviewBranch      string
	PreviewTrigger     string
	PreviewApp         string
	PreviewWindow      string
	PreviewHasThumb    bool
	PreviewReady       bool
	RetentionDays      *int
	RetentionForever bool
	IsBackground     bool
	BackgroundKind   string
	ConversationID   string
	SessionTitle     string
	AgentName        string
	AgentRole        string
	Killed           bool
	GitRepo          string
	GitBranch        string
	Workspace        string
	MediaPurgedAt    string
}

type DB struct {
	sql              *sql.DB
	postgres         bool
	dsn              string
	keyCache         *apiKeyCache
	orgWriteSeq      atomic.Uint64
	pluginWriteSeq   atomic.Uint64
	pgVectorState       atomic.Int32
	lastlookShareSecret atomic.Value
	selfHost            bool
	selfHostEnterprise  bool
	selfHostMaxSeats    int
}

// SetSelfHost configures self-hosted plan behavior on this DB instance.
// When enabled is true (AGPL-3.0 OSS or Enterprise self-hosted), Cloud Free
// tier caps (1 seat, 300 runs/month, fixed 30-day retention) do not apply.
// When enterprise is also true (active Enterprise license), orgs resolve as
// Enterprise (honoring maxSeats > 0 from the signed license; 0 = unlimited).
func (d *DB) SetSelfHost(enabled, enterprise bool, maxSeats int) {
	if d == nil {
		return
	}
	d.selfHost = enabled
	d.selfHostEnterprise = enabled && enterprise
	if maxSeats > 0 {
		d.selfHostMaxSeats = maxSeats
	} else {
		d.selfHostMaxSeats = 0
	}
}

func (d *DB) applySelfHost(o *Org) {
	if d == nil || !d.selfHost || o == nil {
		return
	}
	o.SelfHost = true
	if d.selfHostEnterprise {
		o.SelfHostEnterprise = true
		if d.selfHostMaxSeats > 0 && o.EnterpriseSeats == 0 {
			o.EnterpriseSeats = d.selfHostMaxSeats
		}
	}
}

// IsPostgres reports whether this DB is backed by PostgreSQL.
func (d *DB) IsPostgres() bool {
	return d != nil && d.postgres
}

// OrgWriteSeq returns a monotonic counter incremented after in-process org mutations commit.
func (d *DB) OrgWriteSeq() uint64 {
	if d == nil {
		return 0
	}
	return d.orgWriteSeq.Load()
}

// PluginWriteSeq returns a monotonic counter incremented after in-process plugin mutations commit.
func (d *DB) PluginWriteSeq() uint64 {
	if d == nil {
		return 0
	}
	return d.pluginWriteSeq.Load()
}

func (d *DB) bumpOrgWriteSeq() {
	if d != nil {
		d.orgWriteSeq.Add(1)
	}
}

func (d *DB) bumpPluginWriteSeq() {
	if d != nil {
		d.pluginWriteSeq.Add(1)
	}
}

func Open(driver, dsn string) (*DB, error) {
	d, err := connect(driver, dsn)
	if err != nil {
		return nil, err
	}
	if err := d.prepare(context.Background()); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func isConnSlotExhausted(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "53300") || strings.Contains(msg, "remaining connection slots")
}

// Connect opens a runtime connection. It checks the role and does not migrate.
// Retries transient SQLSTATE 53300 connection-slot exhaustion during Cloud Run rollouts.
func Connect(driver, dsn string) (*DB, error) {
	return connectWithRetry(driver, dsn, 8, func(attempt int) time.Duration {
		return time.Duration(attempt) * time.Second
	})
}

func connectWithRetry(driver, dsn string, maxAttempts int, backoff func(attempt int) time.Duration) (*DB, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 && backoff != nil {
			time.Sleep(backoff(attempt))
		}
		d, err := connectOnce(driver, dsn)
		if err == nil || !isConnSlotExhausted(err) {
			return d, err
		}
		lastErr = err
		log.Printf("connect retrying transient connection slot exhaustion (attempt %d): %v", attempt+1, err)
	}
	return nil, lastErr
}

func connectOnce(driver, dsn string) (*DB, error) {
	d, err := connect(driver, dsn)
	if err != nil {
		return nil, err
	}
	if err := d.checkRole(context.Background()); err != nil {
		d.Close()
		return nil, err
	}
	if err := d.RequireSchema(context.Background()); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// Migrate applies the schema as a non-superuser migrator and grants DML to runtimeRole.
func Migrate(dsn, runtimeRole string) error {
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
		lastErr = migrateOnce(dsn, runtimeRole)
		if !isConnSlotExhausted(lastErr) {
			return lastErr
		}
		log.Printf("migrate retrying transient connection slot exhaustion (attempt %d): %v", attempt+1, lastErr)
	}
	return lastErr
}

func migrateOnce(dsn, runtimeRole string) error {
	d, err := connect("pgx", dsn)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.prepare(context.Background()); err != nil {
		return err
	}
	if runtimeRole == "" {
		return nil
	}
	if !roleName.MatchString(runtimeRole) {
		return fmt.Errorf("invalid runtime role %q", runtimeRole)
	}
	ctx := context.Background()
	grant := fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO %s`, runtimeRole)
	if _, err := d.sql.ExecContext(ctx, grant); err != nil {
		return err
	}
	// audit_log and usage_events are append-only for the runtime role.
	for _, table := range []string{"audit_log", "usage_events"} {
		q := fmt.Sprintf(`REVOKE UPDATE, DELETE ON TABLE %s FROM %s`, table, runtimeRole)
		if _, err := d.sql.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	seq := fmt.Sprintf(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO %s`, runtimeRole)
	_, err = d.sql.ExecContext(ctx, seq)
	return err
}

func connect(driver, dsn string) (*DB, error) {
	pg := driver == "pgx" || driver == "postgres"
	if driver == "postgres" {
		driver = "pgx"
	}
	if !pg {
		// A frame write commits while the next request resolves the bearer
		// token. Without a busy timeout that overlap is SQLITE_BUSY, and the
		// API used to report it as an unauthorized token.
		dsn = sqliteDSN(dsn)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	if pg {
		maxOpen := 4
		if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("STEP23_DB_MAX_OPEN_CONNS"))); err == nil && v > 0 {
			maxOpen = v
		}
		maxIdle := 1
		if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("STEP23_DB_MAX_IDLE_CONNS"))); err == nil && v >= 0 {
			maxIdle = v
		}
		if maxIdle > maxOpen {
			maxIdle = maxOpen
		}
		db.SetMaxOpenConns(maxOpen)
		db.SetMaxIdleConns(maxIdle)
		db.SetConnMaxIdleTime(30 * time.Second)
		db.SetConnMaxLifetime(15 * time.Minute)
	} else {
		db.SetMaxOpenConns(8)
	}
	return &DB{sql: db, postgres: pg, dsn: dsn, keyCache: newAPIKeyCache()}, nil
}

func sqliteDSN(dsn string) string {
	var params []string
	if !strings.Contains(dsn, "_pragma=busy_timeout") {
		params = append(params, "_pragma=busy_timeout(5000)")
	}
	if !strings.Contains(dsn, "_pragma=journal_mode") {
		params = append(params, "_pragma=journal_mode(WAL)")
	}
	if !strings.Contains(dsn, "_txlock=") {
		// Explicit BeginTx transactions in tenant perform SELECTs before
		// UPDATE/INSERT across a multi-connection pool. Under SQLite's default
		// DEFERRED mode, upgrading a read snapshot after another connection
		// commits fails immediately with SQLITE_BUSY without consulting
		// busy_timeout; IMMEDIATE acquires the write lock up front via
		// busy_timeout while non-transactional reads stay concurrent.
		params = append(params, "_txlock=immediate")
	}
	if len(params) == 0 {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + strings.Join(params, "&")
}

func (d *DB) prepare(ctx context.Context) error {
	if err := d.checkRole(ctx); err != nil {
		return err
	}
	return d.migrate(ctx)
}

func (d *DB) checkRole(ctx context.Context) error {
	if !d.postgres {
		return nil
	}
	var super, bypass, cloudSuper bool
	err := d.sql.QueryRowContext(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass)
	if err != nil {
		return err
	}
	err = d.sql.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_auth_members m
			JOIN pg_roles g ON g.oid = m.roleid
			WHERE g.rolname = 'cloudsqlsuperuser'
			  AND m.member = (SELECT oid FROM pg_roles WHERE rolname = current_user)
		)`).Scan(&cloudSuper)
	if err != nil {
		return err
	}
	if super || bypass || cloudSuper {
		return errors.New("refusing to start: database role is superuser, BYPASSRLS, or a member of cloudsqlsuperuser")
	}
	return nil
}

func (d *DB) Close() error { return d.sql.Close() }

// Ping verifies database connectivity with a lightweight driver ping.
func (d *DB) Ping(ctx context.Context) error {
	if d == nil || d.sql == nil {
		return errors.New("database not initialized")
	}
	return d.sql.PingContext(ctx)
}

func (d *DB) RequireSchema(ctx context.Context) error {
	if !d.postgres {
		return nil
	}
	if d.schemaCurrent(ctx) {
		return nil
	}
	return fmt.Errorf("database schema is not at version %d; run the migrate job", SchemaVersion)
}

func (d *DB) schemaCurrent(ctx context.Context) bool {
	v, err := appliedVersion(ctx, d.sql)
	return err == nil && v >= SchemaVersion
}

func appliedVersion(ctx context.Context, q sqlExec) (int, error) {
	var n sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&n)
	if err != nil || !n.Valid {
		return 0, err
	}
	return int(n.Int64), nil
}

func recordVersion(ctx context.Context, q sqlExec, version int) error {
	_, err := q.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES ($1, $2) ON CONFLICT (version) DO NOTHING`, version, time.Now().UTC().Format(time.RFC3339))
	return err
}

// v2BeforeCommit and v3BeforeCommit are unexported test seams. Production leaves them nil.
var (
	v2BeforeCommit  func(context.Context, *sql.Tx) error
	v3BeforeCommit  func(context.Context, *sql.Tx) error
	v4BeforeCommit  func(context.Context, *sql.Tx) error
	v5BeforeCommit  func(context.Context, *sql.Tx) error
	v6BeforeCommit  func(context.Context, *sql.Tx) error
	v7BeforeCommit  func(context.Context, *sql.Tx) error
	v8BeforeCommit  func(context.Context, *sql.Tx) error
	v10BeforeCommit func(context.Context, *sql.Tx) error
	v11BeforeCommit func(context.Context, *sql.Tx) error
	v12BeforeCommit func(context.Context, *sql.Tx) error
)

func (d *DB) migrate(ctx context.Context) error {
	if !d.postgres {
		if err := d.migrateLegacyCatchSQLitePre(ctx); err != nil {
			return err
		}
		if _, err := d.sql.ExecContext(ctx, sqliteSchema); err != nil {
			return err
		}
		if err := d.migrateLegacyCatchSQLiteRows(ctx); err != nil {
			return err
		}
		if err := d.ensureSQLiteColumns(ctx); err != nil {
			return err
		}
		if err := d.ensureSQLiteSearch(ctx); err != nil {
			return err
		}
		return d.ensureSQLiteMemorySearch(ctx)
	}
	if d.schemaCurrent(ctx) {
		return nil
	}
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(230230)`); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(230230)`)
	v, _ := appliedVersion(ctx, conn)
	if v >= SchemaVersion {
		return nil
	}
	if v < 1 {
		if err := d.applyV1(ctx, conn); err != nil {
			return err
		}
		v = 1
	}
	if v < 2 {
		if err := d.applyV2(ctx, conn); err != nil {
			return err
		}
		v = 2
	}
	if v < 3 {
		if err := d.applyV3(ctx, conn); err != nil {
			return err
		}
		v = 3
	}
	if v < 4 {
		if err := d.applyV4(ctx, conn); err != nil {
			return err
		}
		v = 4
	}
	if v < 5 {
		if err := d.applyV5(ctx, conn); err != nil {
			return err
		}
		v = 5
	}
	if v < 6 {
		if err := d.applyV6(ctx, conn); err != nil {
			return err
		}
		v = 6
	}
	if v < 7 {
		if err := d.applyV7(ctx, conn); err != nil {
			return err
		}
		v = 7
	}
	if v < 8 {
		if err := d.applyV8(ctx, conn); err != nil {
			return err
		}
		v = 8
	}
	if v < 9 {
		if err := d.applyV9(ctx, conn); err != nil {
			return err
		}
		v = 9
	}
	if v < 10 {
		if err := d.applyV10(ctx, conn); err != nil {
			return err
		}
		v = 10
	}
	if v < 11 {
		if err := d.applyV11(ctx, conn); err != nil {
			return err
		}
		v = 11
	}
	if v < 12 {
		if err := d.applyV12(ctx, conn); err != nil {
			return err
		}
		v = 12
	}
	if v < 13 {
		if err := d.applyV13(ctx, conn); err != nil {
			return err
		}
		v = 13
	}
	if v < 14 {
		if err := d.applyV14(ctx, conn); err != nil {
			return err
		}
		v = 14
	}
	if v < 15 {
		if err := d.applyV15(ctx, conn); err != nil {
			return err
		}
		v = 15
	}
	if v < 16 {
		if err := d.applyV16(ctx, conn); err != nil {
			return err
		}
		v = 16
	}
	if v < 17 {
		if err := d.applyV17(ctx, conn); err != nil {
			return err
		}
		v = 17
	}
	if v < 18 {
		if err := d.applyV18(ctx, conn); err != nil {
			return err
		}
		v = 18
	}
	if v < 19 {
		if err := d.applyV19(ctx, conn); err != nil {
			return err
		}
		v = 19
	}
	if v < 20 {
		if err := d.applyV20(ctx, conn); err != nil {
			return err
		}
		v = 20
	}
	if v < 21 {
		if err := d.applyV21(ctx, conn); err != nil {
			return err
		}
		v = 21
	}
	if v < 22 {
		if err := d.applyV22(ctx, conn); err != nil {
			return err
		}
		v = 22
	}
	if v < 23 {
		if err := d.applyV23(ctx, conn); err != nil {
			return err
		}
		v = 23
	}
	if v < 24 {
		if err := d.applyV24(ctx, conn); err != nil {
			return err
		}
		v = 24
	}
	if v < 25 {
		if err := d.applyV25(ctx, conn); err != nil {
			return err
		}
		v = 25
	}
	if v < 26 {
		if err := d.applyV26(ctx, conn); err != nil {
			return err
		}
		v = 26
	}
	if v < 27 {
		if err := d.applyV27(ctx, conn); err != nil {
			return err
		}
		v = 27
	}
	if v < 28 {
		if err := d.applyV28(ctx, conn); err != nil {
			return err
		}
		v = 28
	}
	if v < 29 {
		if err := d.applyV29(ctx, conn); err != nil {
			return err
		}
		v = 29
	}
	if v < 30 {
		if err := d.applyV30(ctx, conn); err != nil {
			return err
		}
		v = 30
	}
	if v < 31 {
		if err := d.applyV31(ctx, conn); err != nil {
			return err
		}
		v = 31
	}
	if v < 32 {
		if err := d.applyV32(ctx, conn); err != nil {
			return err
		}
		v = 32
	}
	if v < 33 {
		if err := d.applyV33(ctx, conn); err != nil {
			return err
		}
		v = 33
	}
	if v < 34 {
		if err := d.applyV34(ctx, conn); err != nil {
			return err
		}
		v = 34
	}
	if v < 35 {
		if err := d.applyV35(ctx, conn); err != nil {
			return err
		}
		v = 35
	}
	if v < 36 {
		if err := d.applyV36(ctx, conn); err != nil {
			return err
		}
		v = 36
	}
	if v < 37 {
		if err := d.applyV37(ctx, conn); err != nil {
			return err
		}
		v = 37
	}
	if v < 38 {
		if err := d.applyV38(ctx, conn); err != nil {
			return err
		}
		v = 38
	}
	if v < 39 {
		if err := d.applyV39(ctx, conn); err != nil {
			return err
		}
		v = 39
	}
	if v < 40 {
		if err := d.applyV40(ctx, conn); err != nil {
			return err
		}
		v = 40
	}
	if v < 41 {
		if err := d.applyV41(ctx, conn); err != nil {
			return err
		}
		v = 41
	}
	if v < 42 {
		if err := d.applyV42(ctx, conn); err != nil {
			return err
		}
		v = 42
	}
	if v < 43 {
		if err := d.applyV43(ctx, conn); err != nil {
			return err
		}
		v = 43
	}
	if v < 44 {
		if err := d.applyV44(ctx, conn); err != nil {
			return err
		}
		v = 44
	}
	if v < 45 {
		if err := d.applyV45(ctx, conn); err != nil {
			return err
		}
		v = 45
	}
	if v < 46 {
		if err := d.applyV46(ctx, conn); err != nil {
			return err
		}
		v = 46
	}
	if v < 47 {
		if err := d.applyV47(ctx, conn); err != nil {
			return err
		}
		v = 47
	}
	if v < 48 {
		if err := d.applyV48(ctx, conn); err != nil {
			return err
		}
		v = 48
	}
	if v < 49 {
		if err := d.applyV49(ctx, conn); err != nil {
			return err
		}
		v = 49
	}
	if v < 50 {
		if err := d.applyV50(ctx, conn); err != nil {
			return err
		}
		v = 50
	}
	if v < 51 {
		if err := d.applyV51(ctx, conn); err != nil {
			return err
		}
		v = 51
	}
	if v < 52 {
		if err := d.applyV52(ctx, conn); err != nil {
			return err
		}
		v = 52
	}
	if v < 53 {
		if err := d.applyV53(ctx, conn); err != nil {
			return err
		}
		v = 53
	}
	if v < 54 {
		if err := d.applyV54(ctx, conn); err != nil {
			return err
		}
		v = 54
	}
	if v < 55 {
		if err := d.applyV55(ctx, conn); err != nil {
			return err
		}
		v = 55
	}
	if v < 56 {
		if err := d.applyV56(ctx, conn); err != nil {
			return err
		}
		v = 56
	}
	if v < 57 {
		if err := d.applyV57(ctx, conn); err != nil {
			return err
		}
		v = 57
	}
	if v < 58 {
		if err := d.applyV58(ctx, conn); err != nil {
			return err
		}
		v = 58
	}
	if v < 59 {
		if err := d.applyV59(ctx, conn); err != nil {
			return err
		}
		v = 59
	}
	if v < 60 {
		if err := d.applyV60(ctx, conn); err != nil {
			return err
		}
		v = 60
	}
	if v < 61 {
		if err := d.applyV61(ctx, conn); err != nil {
			return err
		}
		v = 61
	}
	if v < 62 {
		if err := d.applyV62(ctx, conn); err != nil {
			return err
		}
		v = 62
	}
	if v < 63 {
		if err := d.applyV63(ctx, conn); err != nil {
			return err
		}
		v = 63
	}
	if v < 64 {
		if err := d.applyV64(ctx, conn); err != nil {
			return err
		}
		v = 64
	}
	if v < 65 {
		if err := d.applyV65(ctx, conn); err != nil {
			return err
		}
		v = 65
	}
	if v < 66 {
		if err := d.applyV66(ctx, conn); err != nil {
			return err
		}
		v = 66
	}
	if v < 67 {
		if err := d.applyV67(ctx, conn); err != nil {
			return err
		}
		v = 67
	}
	if v < 68 {
		if err := d.applyV68(ctx, conn); err != nil {
			return err
		}
		v = 68
	}
	if v < 69 {
		return d.applyV69(ctx, conn)
	}
	return nil
}

func (d *DB) applyV1(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, postgresSchema); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 1); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV2 adds the search columns, backfills titles, and records version 2
// in one transaction. Row-level security stays on. The migrator_all policy
// is granted only to the connecting role, which the boot check has already
// rejected if it is superuser, BYPASSRLS, or a member of cloudsqlsuperuser.
func (d *DB) applyV2(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 2 {
		return tx.Commit()
	}
	if v < 1 {
		return fmt.Errorf("schema version %d is below 1", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	for _, table := range v2PolicyTables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		q := `CREATE POLICY migrator_all ON ` + table + ` FOR ALL TO ` + quoted + ` USING (true) WITH CHECK (true)`
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, postgresV2); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, postgresV2Check); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 2); err != nil {
		return err
	}
	if v2BeforeCommit != nil {
		if err := v2BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// applyV3 adds the commands table and runs.key_id in one transaction.
// Row-level security stays on. No existing rows are rewritten.
func (d *DB) applyV3(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 3 {
		return tx.Commit()
	}
	if v < 2 {
		return fmt.Errorf("schema version %d is below 2", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	for _, table := range v3PolicyTables {
		if table == "commands" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		q := `CREATE POLICY migrator_all ON ` + table + ` FOR ALL TO ` + quoted + ` USING (true) WITH CHECK (true)`
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, postgresV3); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON commands`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON commands FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 3); err != nil {
		return err
	}
	if v3BeforeCommit != nil {
		if err := v3BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) applyV4(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 4 {
		return tx.Commit()
	}
	if v < 3 {
		return fmt.Errorf("schema version %d is below 3", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	for _, table := range v4PolicyTables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		q := `CREATE POLICY migrator_all ON ` + table + ` FOR ALL TO ` + quoted + ` USING (true) WITH CHECK (true)`
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, postgresV4); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 4); err != nil {
		return err
	}
	if v4BeforeCommit != nil {
		if err := v4BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) applyV5(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 5 {
		return tx.Commit()
	}
	if v < 4 {
		return fmt.Errorf("schema version %d is below 4", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	if _, err := tx.ExecContext(ctx, postgresV5); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON storage_gc`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON storage_gc FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 5); err != nil {
		return err
	}
	if v5BeforeCommit != nil {
		if err := v5BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) applyV6(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 6 {
		return tx.Commit()
	}
	if v < 5 {
		return fmt.Errorf("schema version %d is below 5", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	if _, err := tx.ExecContext(ctx, postgresV6); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON upload_tokens`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON upload_tokens FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 6); err != nil {
		return err
	}
	if v6BeforeCommit != nil {
		if err := v6BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) applyV7(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 7 {
		return tx.Commit()
	}
	if v < 6 {
		return fmt.Errorf("schema version %d is below 6", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV7); err != nil {
		return err
	}
	// Existing free orgs get the same 7-day grace as a downgrade so this
	// migration does not delete steps on the first purge. The update goes
	// through orgs_self one org at a time. A single UPDATE without
	// app.org_id matches nothing while row-level security is forced.
	if err := stampRetentionGrace(ctx, tx, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 7); err != nil {
		return err
	}
	if v7BeforeCommit != nil {
		if err := v7BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// applyV8 repeats the free-org grace stamp. Version 7's UPDATE ran as the
// migrator with row-level security forced and no app.org_id, so it matched
// zero rows in production. Versions 2 and 4 are not the same kind of no-op:
// they create migrator_all for the migrator on every table they update
// (runs, frame_meta, api_keys, members) before the statement. This version
// sets app.org_id per org and updates through orgs_self. It does not grant
// BYPASSRLS.
func (d *DB) applyV8(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 8 {
		return tx.Commit()
	}
	if v < 7 {
		return fmt.Errorf("schema version %d is below 7", v)
	}
	if err := stampRetentionGrace(ctx, tx, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 8); err != nil {
		return err
	}
	if v8BeforeCommit != nil {
		if err := v8BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// applyV9 adds the prompt and the session chain. It does not rewrite rows.
func (d *DB) applyV9(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 9 {
		return tx.Commit()
	}
	if v < 8 {
		return fmt.Errorf("schema version %d is below 8", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV9); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 9); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV10 adds trace_events. The advisory lock is the same migrate interlock.
func (d *DB) applyV10(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 10 {
		return tx.Commit()
	}
	if v < 9 {
		return fmt.Errorf("schema version %d is below 9", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV10); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 10); err != nil {
		return err
	}
	if v10BeforeCommit != nil {
		if err := v10BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// applyV11 adds model and token usage counters to trace_events.
func (d *DB) applyV11(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 11 {
		return tx.Commit()
	}
	if v < 10 {
		return fmt.Errorf("schema version %d is below 10", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV11); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 11); err != nil {
		return err
	}
	if v11BeforeCommit != nil {
		if err := v11BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// applyV12 indexes run and trace event text for step search.
func (d *DB) applyV12(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 12 {
		return tx.Commit()
	}
	if v < 11 {
		return fmt.Errorf("schema version %d is below 11", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV12); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 12); err != nil {
		return err
	}
	if v12BeforeCommit != nil {
		if err := v12BeforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// applyV13 adds default_visibility to orgs.
func (d *DB) applyV13(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 13 {
		return tx.Commit()
	}
	if v < 12 {
		return fmt.Errorf("schema version %d is below 12", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV13); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 13); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV14 adds teams, squads, squad/team/org visibility & discoverability,
// and per-member squad/team notification settings.
func (d *DB) applyV14(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 14 {
		return tx.Commit()
	}
	if v < 13 {
		return fmt.Errorf("schema version %d is below 13", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV14); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 14); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV15 adds org_identities (for Google hd, Microsoft tid, Okta org, and
// verified domains), primary_domain/auto_enable_domain/onboarding_completed on
// orgs, and per-member enabled toggles on members.
func (d *DB) applyV15(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 15 {
		return tx.Commit()
	}
	if v < 14 {
		return fmt.Errorf("schema version %d is below 14", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV15); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 15); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV16 adds per-step retention overrides on runs and widens orgs_retain_list
// so paid orgs with per-step finite overrides are swept.
func (d *DB) applyV16(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 16 {
		return tx.Commit()
	}
	if v < 15 {
		return fmt.Errorf("schema version %d is below 15", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV16); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 16); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV17 adds transaction-scoped admin_access RLS policies and Stripe lookup indexes.
func (d *DB) applyV17(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 17 {
		return tx.Commit()
	}
	if v < 16 {
		return fmt.Errorf("schema version %d is below 16", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV17); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 17); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV18 adds background task flags, kind labels, and parent-link/filter indexes on runs.
func (d *DB) applyV18(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 18 {
		return tx.Commit()
	}
	if v < 17 {
		return fmt.Errorf("schema version %d is below 17", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV18); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 18); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV19 adds machine hostname columns across runs, commands, frame_meta, and
// trace_events and rebuilds stored search vectors to index hostname.
func (d *DB) applyV19(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 19 {
		return tx.Commit()
	}
	if v < 18 {
		return fmt.Errorf("schema version %d is below 18", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV19); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 19); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV20 adds per-member notify_background (default off) and ui_prefs columns.
func (d *DB) applyV20(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 20 {
		return tx.Commit()
	}
	if v < 19 {
		return fmt.Errorf("schema version %d is below 19", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV20); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 20); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV21 adds per-member web app version, commit, revision, and timestamp tracking.
func (d *DB) applyV21(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 21 {
		return tx.Commit()
	}
	if v < 20 {
		return fmt.Errorf("schema version %d is below 20", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV21); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 21); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV22 adds session and agent metadata columns on runs and rebuilds runs.search_tsv.
func (d *DB) applyV22(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 22 {
		return tx.Commit()
	}
	if v < 21 {
		return fmt.Errorf("schema version %d is below 21", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON runs`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON runs FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, postgresV22); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 22); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV23 adds session_access_set on runs so sessions with explicit access controls pass them to subsequent runs.
func (d *DB) applyV23(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 23 {
		return tx.Commit()
	}
	if v < 22 {
		return fmt.Errorf("schema version %d is below 22", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV23); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 23); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV24 ensures existing runs without a human prompt are marked as background tasks.
func (d *DB) applyV24(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 24 {
		return tx.Commit()
	}
	if v < 23 {
		return fmt.Errorf("schema version %d is below 23", v)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.admin_access', '1', true)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, postgresV24); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 24); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV25 adds denormalized run summary & manifest columns, creates composite
// indexes for usage_events, audit_log, unfinalized runs, and trace_events, and
// backfills existing runs inside the advisory-locked migration transaction.
func (d *DB) applyV25(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 25 {
		return tx.Commit()
	}
	if v < 24 {
		return fmt.Errorf("schema version %d is below 24", v)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.admin_access', '1', true)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, postgresV25); err != nil {
		return err
	}
	if err := d.backfillAllRunSummaries(ctx, tx); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 25); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV26 adds redact_pii on orgs (enabled by default).
func (d *DB) applyV26(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 26 {
		return tx.Commit()
	}
	if v < 25 {
		return fmt.Errorf("schema version %d is below 25", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV26); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 26); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV27 widens retention_days constraints for Enterprise 365+ day retention
// and normalizes legacy enterprise_custom plan rows to enterprise.
func (d *DB) applyV27(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 27 {
		return tx.Commit()
	}
	if v < 26 {
		return fmt.Errorf("schema version %d is below 26", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV27); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 27); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV28 adds Session Marketplace plugin subscriptions, publication watermarks,
// legacy outbox rows, and Vertex AI LastLook plugin documents.
func (d *DB) applyV28(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 28 {
		return tx.Commit()
	}
	if v < 27 {
		return fmt.Errorf("schema version %d is below 27", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV28); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v28Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 28); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV29 adds team_members.role, org_plugin_subscriptions.enabled, and
// plugin_group_settings under forced RLS.
func (d *DB) applyV29(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 29 {
		return tx.Commit()
	}
	if v < 28 {
		return fmt.Errorf("schema version %d is below 28", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON plugin_catch_documents`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON plugin_catch_documents FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, postgresV29); err != nil {
		return err
	}
	for _, table := range v29Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 29); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV30 adds plugin_lore_syncs and plugin_lore_pages for the Lore living
// engineering wiki Session Marketplace plugin under forced RLS.
func (d *DB) applyV30(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 30 {
		return tx.Commit()
	}
	if v < 29 {
		return fmt.Errorf("schema version %d is below 29", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV30); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v30Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 30); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV31 adds plugin_stride_documents under forced RLS.
func (d *DB) applyV31(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 31 {
		return tx.Commit()
	}
	if v < 30 {
		return fmt.Errorf("schema version %d is below 30", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV31); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v31Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 31); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV32 adds plugin_audit_documents for Session Marketplace Security (Aegis)
// and Compliance (Attest) plugins under forced Row-Level Security.
func (d *DB) applyV32(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 32 {
		return tx.Commit()
	}
	if v < 31 {
		return fmt.Errorf("schema version %d is below 31", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV32); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v32Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 32); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV33 adds plugin_schemawatch_documents for the SchemaWatch contract &
// migration safety plugin under forced Row-Level Security.
func (d *DB) applyV33(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 33 {
		return tx.Commit()
	}
	if v < 32 {
		return fmt.Errorf("schema version %d is below 32", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV33); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v33Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 33); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV34 adds plugin_debtradar_documents for Session Marketplace DebtRadar
// pre-merge shortcut & hidden-debt scans under forced Row-Level Security.
func (d *DB) applyV34(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 34 {
		return tx.Commit()
	}
	if v < 33 {
		return fmt.Errorf("schema version %d is below 33", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV34); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v34Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 34); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV35 adds plugin_guidecraft_documents for the GuideCraft step-by-step
// product guide & walkthrough plugin under forced Row-Level Security.
func (d *DB) applyV35(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 35 {
		return tx.Commit()
	}
	if v < 34 {
		return fmt.Errorf("schema version %d is below 34", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV35); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v35Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 35); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV36 adds plugin_shiplog_documents for ShipLog multi-audience release notes
// and changelogs under forced Row-Level Security.
func (d *DB) applyV36(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 36 {
		return tx.Commit()
	}
	if v < 35 {
		return fmt.Errorf("schema version %d is below 35", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV36); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v36Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 36); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV37 adds plugin_techradar_sweeps and plugin_techradar_blips for the
// TechRadar living sonar radar Session Marketplace plugin under forced RLS.
func (d *DB) applyV37(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 37 {
		return tx.Commit()
	}
	if v < 36 {
		return fmt.Errorf("schema version %d is below 36", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV37); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v37Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 37); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV38 adds per-member notify_plugins (default off) on members.
func (d *DB) applyV38(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 38 {
		return tx.Commit()
	}
	if v < 37 {
		return fmt.Errorf("schema version %d is below 37", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV38); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 38); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV39 adds plugin_testforge_documents under forced Row-Level Security.
func (d *DB) applyV39(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 39 {
		return tx.Commit()
	}
	if v < 38 {
		return fmt.Errorf("schema version %d is below 38", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV39); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v39Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 39); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV40 adds plugin_comments and plugin_task_states under forced Row-Level Security.
func (d *DB) applyV40(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 40 {
		return tx.Commit()
	}
	if v < 39 {
		return fmt.Errorf("schema version %d is below 39", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV40); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v40Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 40); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV41 adds runs.feedback_seq and rebuilds trace_events.search_tsv with
// bounded text/args/result slices to cut GIN write amplification and bloat.
func (d *DB) applyV41(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 41 {
		return tx.Commit()
	}
	if v < 40 {
		return fmt.Errorf("schema version %d is below 40", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV41); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 41); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV42 adds org_plugin_subscriptions.config_json and plugin_catch_links
// (under forced Row-Level Security) for the PR Sync plugin and deterministic
// live Catch SVG verdict badge links.
func (d *DB) applyV42(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 42 {
		return tx.Commit()
	}
	if v < 41 {
		return fmt.Errorf("schema version %d is below 41", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV42); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v42Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 42); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV43 adds MCP OAuth 2.1 tables (oauth_clients, oauth_codes, oauth_tokens under forced RLS),
// decoupled screenshot/media purge tracking (runs.media_purged_at), and shared monthly AI plugin
// credit / free auto-Catch counters on orgs.
func (d *DB) applyV43(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 43 {
		return tx.Commit()
	}
	if v < 42 {
		return fmt.Errorf("schema version %d is below 42", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV43); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v43Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 43); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV44 extends plugin_comments with text-selection and media-pin anchors
// and adds plugin_media_annotations for image/diagram drawing strokes under forced RLS.
func (d *DB) applyV44(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 44 {
		return tx.Commit()
	}
	if v < 43 {
		return fmt.Errorf("schema version %d is below 43", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV44); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v44Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 44); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV45 adds api_keys.revoked_at to record when an API key was revoked.
func (d *DB) applyV45(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 45 {
		return tx.Commit()
	}
	if v < 44 {
		return fmt.Errorf("schema version %d is below 44", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV45); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 45); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV46 clears stale pre-V2 per-plugin subscription period-end and cancel flags
// from 1st-party 23step plugins (now included via shared monthly AI credits).
func (d *DB) applyV46(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 46 {
		return tx.Commit()
	}
	if v < 45 {
		return fmt.Errorf("schema version %d is below 45", v)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.marketplace_worker', '1', true)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, postgresV46); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 46); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV47 adds marketplace_runtime_leases for active-revision Temporal worker
// fencing and single-leader background session scan coordination under forced RLS.
func (d *DB) applyV47(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 47 {
		return tx.Commit()
	}
	if v < 46 {
		return fmt.Errorf("schema version %d is below 46", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV47); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v47Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 47); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV48 adds plugin_polygraph_documents for the Polygraph anti-sabotage
// and say-vs-do fidelity audit plugin under forced Row-Level Security.
func (d *DB) applyV48(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 48 {
		return tx.Commit()
	}
	if v < 47 {
		return fmt.Errorf("schema version %d is below 47", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV48); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v48Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 48); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV49 adds plugin_share_links (under forced Row-Level Security) for
// deterministic PR Sync share links and live SVG badges across all plugins.
func (d *DB) applyV49(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 49 {
		return tx.Commit()
	}
	if v < 48 {
		return fmt.Errorf("schema version %d is below 48", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV49); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v49Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 49); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) applyV50(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 50 {
		return tx.Commit()
	}
	if v < 49 {
		return fmt.Errorf("schema version %d is below 49", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV50); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v50Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 50); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV51 adds orgs.ai_credits_extra and org_credit_purchases (under forced Row-Level Security)
// for one-time non-expiring AI credit top-up packs and admin credit adjustments.
func (d *DB) applyV51(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 51 {
		return tx.Commit()
	}
	if v < 50 {
		return fmt.Errorf("schema version %d is below 50", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV51); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v51Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 51); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV52 adds per-organization Enterprise plan custom limit columns
// (seats, monthly runs, and monthly AI credits; 0 = unlimited).
func (d *DB) applyV52(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 52 {
		return tx.Commit()
	}
	if v < 51 {
		return fmt.Errorf("schema version %d is below 51", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV52); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 52); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV53 adds plugin_skilled_documents for the Skilled on-demand skill plugin under RLS.
func (d *DB) applyV53(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 53 {
		return tx.Commit()
	}
	if v < 52 {
		return fmt.Errorf("schema version %d is below 52", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV53); err != nil {
		return err
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	quoted := `"` + migrator + `"`
	for _, table := range v53Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		q := `CREATE POLICY migrator_all ON ` + table + ` FOR ALL TO ` + quoted + ` USING (true) WITH CHECK (true)`
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 53); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV54 adds org-level static API key disablement (orgs.api_keys_disabled)
// and device/session labels on OAuth 2.1 codes and tokens.
func (d *DB) applyV54(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 54 {
		return tx.Commit()
	}
	if v < 53 {
		return fmt.Errorf("schema version %d is below 53", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV54); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 54); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV55 adds memory_chunks for the Shared Team Brain hybrid RAG index under forced RLS,
// plus an optional pgvector halfvec(768) + HNSW cosine index when pgvector is available.
func (d *DB) applyV55(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 55 {
		return tx.Commit()
	}
	if v < 54 {
		return fmt.Errorf("schema version %d is below 54", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV55); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v55Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	applyPGVectorOptional(ctx, tx)
	if err := recordVersion(ctx, tx, 55); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV56 is a no-op version step after the retired plugin was removed in v59.
func (d *DB) applyV56(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 56 {
		return tx.Commit()
	}
	if v < 55 {
		return fmt.Errorf("schema version %d is below 55", v)
	}
	if err := recordVersion(ctx, tx, 56); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV57 adds demo_requests under forced RLS to store public /demo submissions.
func (d *DB) applyV57(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 57 {
		return tx.Commit()
	}
	if v < 56 {
		return fmt.Errorf("schema version %d is below 56", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV57); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v57Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 57); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV58 adds local_users, relay_instances, and relay_badges under forced RLS.
func (d *DB) applyV58(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 58 {
		return tx.Commit()
	}
	if v < 57 {
		return fmt.Errorf("schema version %d is below 57", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV58); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v58Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 58); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV59 drops the retired plugin_robocop_documents table and cleans up residual rows.
func (d *DB) applyV59(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 59 {
		return tx.Commit()
	}
	if v < 58 {
		return fmt.Errorf("schema version %d is below 58", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV59); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 59); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV60 adds org_invites under forced RLS, an index on lower(members.email),
// and the scoped orgs_member_lookup policy for multi-org listing and switching.
func (d *DB) applyV60(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 60 {
		return tx.Commit()
	}
	if v < 59 {
		return fmt.Errorf("schema version %d is below 59", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV60); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v60Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 60); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV61 adds oauth_device_codes under forced RLS for RFC 8628 OAuth 2.0
// Device Authorization Grant (headless / remote CLI sign-in).
func (d *DB) applyV61(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 61 {
		return tx.Commit()
	}
	if v < 60 {
		return fmt.Errorf("schema version %d is below 60", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV61); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v61Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 61); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV62 renames Catch plugin tables, org counter column, indexes, RLS
// policies, and stored 'catch' plugin IDs to LastLook.
func (d *DB) applyV62(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 62 {
		return tx.Commit()
	}
	if v < 61 {
		return fmt.Errorf("schema version %d is below 61", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV62); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v62Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 62); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV63 adds per-user host/harness tracking, daemon heartbeat tracking, and
// the remote CLI session launch queue under forced RLS.
func (d *DB) applyV63(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 63 {
		return tx.Commit()
	}
	if v < 62 {
		return fmt.Errorf("schema version %d is below 62", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV63); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v63Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 63); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV64 adds org-level remote session launch disablement (orgs.launches_disabled)
// and per-machine daemon ID columns on user_host_daemons and session_launch_requests.
func (d *DB) applyV64(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 64 {
		return tx.Commit()
	}
	if v < 63 {
		return fmt.Errorf("schema version %d is below 63", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV64); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 64); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV65 adds Watchtower policy/network config tables, passive MCP/tool/skill
// inventory, interactive ASK/DENY alerts, rule vote aggregation, and security_gate update RLS.
func (d *DB) applyV65(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 65 {
		return tx.Commit()
	}
	if v < 64 {
		return fmt.Errorf("schema version %d is below 64", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV65); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v65Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 65); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV66 adds watchtower_step_flags under forced Row-Level Security so org
// members can flag steps with full inline context for admin blocking decisions.
func (d *DB) applyV66(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 66 {
		return tx.Commit()
	}
	if v < 65 {
		return fmt.Errorf("schema version %d is below 65", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV66); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v66Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 66); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV67 adds user_questions under forced Row-Level Security for interactive
// questions asked via the opt-in ask_user_in_23step MCP tool.
func (d *DB) applyV67(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 67 {
		return tx.Commit()
	}
	if v < 66 {
		return fmt.Errorf("schema version %d is below 66", v)
	}
	var migrator string
	if err := tx.QueryRowContext(ctx, `SELECT current_user`).Scan(&migrator); err != nil {
		return err
	}
	if !roleName.MatchString(migrator) {
		return fmt.Errorf("invalid migrator role %q", migrator)
	}
	if _, err := tx.ExecContext(ctx, postgresV67); err != nil {
		return err
	}
	quoted := `"` + migrator + `"`
	for _, table := range v67Tables {
		if _, err := tx.ExecContext(ctx, `DROP POLICY IF EXISTS migrator_all ON `+table); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE POLICY migrator_all ON `+table+` FOR ALL TO `+quoted+` USING (true) WITH CHECK (true)`); err != nil {
			return err
		}
	}
	if err := recordVersion(ctx, tx, 67); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV68 adds linked session_id and run_id columns to session_launch_requests.
func (d *DB) applyV68(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 68 {
		return tx.Commit()
	}
	if v < 67 {
		return fmt.Errorf("schema version %d is below 67", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV68); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 68); err != nil {
		return err
	}
	return tx.Commit()
}

// applyV69 adds Antigravity App sidecar heartbeat columns to user_host_daemons.
func (d *DB) applyV69(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(230230)`); err != nil {
		return err
	}
	v, err := appliedVersion(ctx, tx)
	if err != nil {
		return err
	}
	if v >= 69 {
		return tx.Commit()
	}
	if v < 68 {
		return fmt.Errorf("schema version %d is below 68", v)
	}
	if _, err := tx.ExecContext(ctx, postgresV69); err != nil {
		return err
	}
	if err := recordVersion(ctx, tx, 69); err != nil {
		return err
	}
	return tx.Commit()
}

func sqliteTableExists(ctx context.Context, db *sql.DB, table string) (bool, error) {
	var name string
	err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && name == table, err
}

func (d *DB) migrateLegacyCatchSQLitePre(ctx context.Context) error {
	renames := []struct {
		oldTable   string
		newTable   string
		oldIndexes []string
	}{
		{
			oldTable:   "plugin_catch_documents",
			newTable:   "plugin_lastlook_documents",
			oldIndexes: []string{"plugin_catch_docs_org_updated", "plugin_catch_docs_share_id"},
		},
		{
			oldTable:   "plugin_catch_links",
			newTable:   "plugin_lastlook_links",
			oldIndexes: []string{"plugin_catch_links_org_sess"},
		},
	}
	for _, r := range renames {
		hasOld, err := sqliteTableExists(ctx, d.sql, r.oldTable)
		if err != nil {
			return err
		}
		if !hasOld {
			continue
		}
		hasNew, err := sqliteTableExists(ctx, d.sql, r.newTable)
		if err != nil {
			return err
		}
		if hasNew {
			continue
		}
		for _, idx := range r.oldIndexes {
			if _, err := d.sql.ExecContext(ctx, `DROP INDEX IF EXISTS `+idx); err != nil {
				return err
			}
		}
		if _, err := d.sql.ExecContext(ctx, `ALTER TABLE `+r.oldTable+` RENAME TO `+r.newTable); err != nil {
			return err
		}
	}
	if hasOrgs, err := sqliteTableExists(ctx, d.sql, "orgs"); err == nil && hasOrgs {
		hasOldCol, err := sqliteColumn(ctx, d.sql, "orgs", "auto_catch_count")
		if err != nil {
			return err
		}
		if hasOldCol {
			hasNewCol, err := sqliteColumn(ctx, d.sql, "orgs", "auto_lastlook_count")
			if err != nil {
				return err
			}
			if !hasNewCol {
				if _, err := d.sql.ExecContext(ctx, `ALTER TABLE orgs RENAME COLUMN auto_catch_count TO auto_lastlook_count`); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (d *DB) migrateLegacyCatchSQLiteRows(ctx context.Context) error {
	stmts := []string{
		`DELETE FROM org_plugin_subscriptions WHERE plugin_id = 'catch' AND EXISTS (SELECT 1 FROM org_plugin_subscriptions b WHERE b.plugin_id = 'lastlook' AND b.org_id = org_plugin_subscriptions.org_id)`,
		`UPDATE org_plugin_subscriptions SET plugin_id = 'lastlook' WHERE plugin_id = 'catch'`,
		`DELETE FROM plugin_share_links WHERE plugin_id = 'catch' AND EXISTS (SELECT 1 FROM plugin_share_links b WHERE b.plugin_id = 'lastlook' AND (b.share_id = plugin_share_links.share_id OR (b.org_id = plugin_share_links.org_id AND b.session_id = plugin_share_links.session_id)))`,
		`UPDATE plugin_share_links SET plugin_id = 'lastlook' WHERE plugin_id = 'catch'`,
		`DELETE FROM plugin_group_settings WHERE plugin_id = 'catch' AND EXISTS (SELECT 1 FROM plugin_group_settings b WHERE b.plugin_id = 'lastlook' AND b.org_id = plugin_group_settings.org_id AND b.scope_kind = plugin_group_settings.scope_kind AND b.scope_id = plugin_group_settings.scope_id)`,
		`UPDATE plugin_group_settings SET plugin_id = 'lastlook' WHERE plugin_id = 'catch'`,
		`UPDATE plugin_comments SET plugin_id = 'lastlook' WHERE plugin_id = 'catch'`,
		`DELETE FROM plugin_task_states WHERE plugin_id = 'catch' AND EXISTS (SELECT 1 FROM plugin_task_states b WHERE b.plugin_id = 'lastlook' AND b.org_id = plugin_task_states.org_id AND b.target_id = plugin_task_states.target_id AND b.task_id = plugin_task_states.task_id)`,
		`UPDATE plugin_task_states SET plugin_id = 'lastlook' WHERE plugin_id = 'catch'`,
		`DELETE FROM plugin_media_annotations WHERE plugin_id = 'catch' AND EXISTS (SELECT 1 FROM plugin_media_annotations b WHERE b.plugin_id = 'lastlook' AND b.org_id = plugin_media_annotations.org_id AND b.target_id = plugin_media_annotations.target_id AND b.media_key = plugin_media_annotations.media_key)`,
		`UPDATE plugin_media_annotations SET plugin_id = 'lastlook' WHERE plugin_id = 'catch'`,
		`UPDATE relay_badges SET kind = 'lastlook' WHERE kind = 'catch'`,
		`UPDATE memory_chunks SET source_kind = 'lastlook', step_href = replace(step_href, '/app/marketplace/catch/', '/app/marketplace/lastlook/') WHERE source_kind = 'catch'`,
	}
	for _, stmt := range stmts {
		if _, err := d.sql.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
// stampRetentionGrace records the migration time on orgs that are not on a
// paid plan and do not already have a grace stamp. Listing uses the retention
// sweep policy. Each update sets app.org_id so orgs_self allows that one row.
func stampRetentionGrace(ctx context.Context, tx *sql.Tx, at string) error {
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.retention_sweep', '1', true)`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id FROM orgs
		WHERE retention_downgraded_at = ''
		  AND (plan = 'free' OR plan_status IN ('canceled', 'unpaid', 'incomplete_expired', 'incomplete'))
		ORDER BY id`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.org_id', $1, true)`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE orgs SET retention_downgraded_at = $1
			WHERE id = $2 AND retention_downgraded_at = ''`, at, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("retention grace was not stamped for org %s", id)
		}
	}
	return nil
}

func (d *DB) ensureSQLiteColumns(ctx context.Context) error {
	adds := []struct{ table, col, ddl string }{
		{"runs", "discoverability", `ALTER TABLE runs ADD COLUMN discoverability TEXT NOT NULL DEFAULT 'hidden'`},
		{"frame_meta", "description", `ALTER TABLE frame_meta ADD COLUMN description TEXT NOT NULL DEFAULT ''`},
		{"frame_meta", "description_source", `ALTER TABLE frame_meta ADD COLUMN description_source TEXT NOT NULL DEFAULT ''`},
		{"frame_meta", "note_origin", `ALTER TABLE frame_meta ADD COLUMN note_origin TEXT NOT NULL DEFAULT ''`},
		{"frame_meta", "title", `ALTER TABLE frame_meta ADD COLUMN title TEXT NOT NULL DEFAULT ''`},
		{"runs", "key_id", `ALTER TABLE runs ADD COLUMN key_id TEXT NOT NULL DEFAULT ''`},
		{"api_keys", "created_by_email", `ALTER TABLE api_keys ADD COLUMN created_by_email TEXT NOT NULL DEFAULT ''`},
		{"api_keys", "revoked_at", `ALTER TABLE api_keys ADD COLUMN revoked_at TEXT NOT NULL DEFAULT ''`},
		{"runs", "correlation_id", `ALTER TABLE runs ADD COLUMN correlation_id TEXT NOT NULL DEFAULT ''`},
		{"commands", "branch_id", `ALTER TABLE commands ADD COLUMN branch_id TEXT NOT NULL DEFAULT ''`},
		{"commands", "parent_branch_id", `ALTER TABLE commands ADD COLUMN parent_branch_id TEXT NOT NULL DEFAULT ''`},
		{"commands", "fork_kind", `ALTER TABLE commands ADD COLUMN fork_kind TEXT NOT NULL DEFAULT ''`},
		{"commands", "fork_seq", `ALTER TABLE commands ADD COLUMN fork_seq INTEGER NOT NULL DEFAULT 0`},
		{"commands", "fork_branch", `ALTER TABLE commands ADD COLUMN fork_branch TEXT NOT NULL DEFAULT ''`},
		{"commands", "received_at", `ALTER TABLE commands ADD COLUMN received_at TEXT NOT NULL DEFAULT ''`},
		{"commands", "joined", `ALTER TABLE commands ADD COLUMN joined INTEGER NOT NULL DEFAULT 0`},
		{"frame_meta", "branch_id", `ALTER TABLE frame_meta ADD COLUMN branch_id TEXT NOT NULL DEFAULT ''`},
		{"orgs", "retention_days", `ALTER TABLE orgs ADD COLUMN retention_days INTEGER DEFAULT 30`},
		{"orgs", "retention_confirmed", `ALTER TABLE orgs ADD COLUMN retention_confirmed INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "retention_downgraded_at", `ALTER TABLE orgs ADD COLUMN retention_downgraded_at TEXT NOT NULL DEFAULT ''`},
		{"runs", "prompt", `ALTER TABLE runs ADD COLUMN prompt TEXT NOT NULL DEFAULT ''`},
		{"runs", "prompt_redacted", `ALTER TABLE runs ADD COLUMN prompt_redacted INTEGER NOT NULL DEFAULT 0`},
		{"runs", "prompt_truncated", `ALTER TABLE runs ADD COLUMN prompt_truncated INTEGER NOT NULL DEFAULT 0`},
		{"runs", "session_id", `ALTER TABLE runs ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`},
		{"runs", "previous_run_id", `ALTER TABLE runs ADD COLUMN previous_run_id TEXT NOT NULL DEFAULT ''`},
		{"trace_events", "model", `ALTER TABLE trace_events ADD COLUMN model TEXT NOT NULL DEFAULT ''`},
		{"trace_events", "input_tokens", `ALTER TABLE trace_events ADD COLUMN input_tokens BIGINT NOT NULL DEFAULT 0`},
		{"trace_events", "output_tokens", `ALTER TABLE trace_events ADD COLUMN output_tokens BIGINT NOT NULL DEFAULT 0`},
		{"trace_events", "cache_read_tokens", `ALTER TABLE trace_events ADD COLUMN cache_read_tokens BIGINT NOT NULL DEFAULT 0`},
		{"trace_events", "total_tokens", `ALTER TABLE trace_events ADD COLUMN total_tokens BIGINT NOT NULL DEFAULT 0`},
		{"orgs", "default_visibility", `ALTER TABLE orgs ADD COLUMN default_visibility TEXT NOT NULL DEFAULT 'private'`},
		{"orgs", "primary_domain", `ALTER TABLE orgs ADD COLUMN primary_domain TEXT NOT NULL DEFAULT ''`},
		{"orgs", "auto_enable_domain", `ALTER TABLE orgs ADD COLUMN auto_enable_domain INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "onboarding_completed", `ALTER TABLE orgs ADD COLUMN onboarding_completed INTEGER NOT NULL DEFAULT 1`},
		{"orgs", "redact_pii", `ALTER TABLE orgs ADD COLUMN redact_pii INTEGER NOT NULL DEFAULT 1`},
		{"orgs", "ai_credits_month", `ALTER TABLE orgs ADD COLUMN ai_credits_month TEXT NOT NULL DEFAULT ''`},
		{"orgs", "ai_credits_used", `ALTER TABLE orgs ADD COLUMN ai_credits_used INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "ai_credits_extra", `ALTER TABLE orgs ADD COLUMN ai_credits_extra INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "auto_lastlook_count", `ALTER TABLE orgs ADD COLUMN auto_lastlook_count INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "enterprise_seats", `ALTER TABLE orgs ADD COLUMN enterprise_seats INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "enterprise_runs_per_month", `ALTER TABLE orgs ADD COLUMN enterprise_runs_per_month INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "enterprise_ai_credits", `ALTER TABLE orgs ADD COLUMN enterprise_ai_credits INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "api_keys_disabled", `ALTER TABLE orgs ADD COLUMN api_keys_disabled INTEGER NOT NULL DEFAULT 0`},
		{"orgs", "launches_disabled", `ALTER TABLE orgs ADD COLUMN launches_disabled INTEGER NOT NULL DEFAULT 0`},
		{"user_host_daemons", "machine_id", `ALTER TABLE user_host_daemons ADD COLUMN machine_id TEXT NOT NULL DEFAULT ''`},
		{"user_host_daemons", "sidecar_last_seen_at", `ALTER TABLE user_host_daemons ADD COLUMN sidecar_last_seen_at TEXT NOT NULL DEFAULT ''`},
		{"user_host_daemons", "sidecar_last_seen_unix", `ALTER TABLE user_host_daemons ADD COLUMN sidecar_last_seen_unix BIGINT NOT NULL DEFAULT 0`},
		{"session_launch_requests", "target_machine_id", `ALTER TABLE session_launch_requests ADD COLUMN target_machine_id TEXT NOT NULL DEFAULT ''`},
		{"session_launch_requests", "claimed_by_machine_id", `ALTER TABLE session_launch_requests ADD COLUMN claimed_by_machine_id TEXT NOT NULL DEFAULT ''`},
		{"session_launch_requests", "session_id", `ALTER TABLE session_launch_requests ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`},
		{"session_launch_requests", "run_id", `ALTER TABLE session_launch_requests ADD COLUMN run_id TEXT NOT NULL DEFAULT ''`},
		{"oauth_codes", "label", `ALTER TABLE oauth_codes ADD COLUMN label TEXT NOT NULL DEFAULT ''`},
		{"oauth_tokens", "label", `ALTER TABLE oauth_tokens ADD COLUMN label TEXT NOT NULL DEFAULT ''`},
		{"runs", "media_purged_at", `ALTER TABLE runs ADD COLUMN media_purged_at TEXT NOT NULL DEFAULT ''`},
		{"members", "enabled", `ALTER TABLE members ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1`},
		{"members", "notify_squads", `ALTER TABLE members ADD COLUMN notify_squads INTEGER NOT NULL DEFAULT 1`},
		{"members", "notify_teams", `ALTER TABLE members ADD COLUMN notify_teams INTEGER NOT NULL DEFAULT 1`},
		{"members", "notify_background", `ALTER TABLE members ADD COLUMN notify_background INTEGER NOT NULL DEFAULT 0`},
		{"members", "notify_plugins", `ALTER TABLE members ADD COLUMN notify_plugins INTEGER NOT NULL DEFAULT 0`},
		{"members", "ui_prefs", `ALTER TABLE members ADD COLUMN ui_prefs TEXT NOT NULL DEFAULT ''`},
		{"members", "app_version", `ALTER TABLE members ADD COLUMN app_version TEXT NOT NULL DEFAULT ''`},
		{"members", "app_commit", `ALTER TABLE members ADD COLUMN app_commit TEXT NOT NULL DEFAULT ''`},
		{"members", "app_revision", `ALTER TABLE members ADD COLUMN app_revision TEXT NOT NULL DEFAULT ''`},
		{"members", "app_version_at", `ALTER TABLE members ADD COLUMN app_version_at TEXT NOT NULL DEFAULT ''`},
		{"runs", "retention_days", `ALTER TABLE runs ADD COLUMN retention_days INTEGER`},
		{"runs", "retention_forever", `ALTER TABLE runs ADD COLUMN retention_forever INTEGER NOT NULL DEFAULT 0`},
		{"runs", "is_background", `ALTER TABLE runs ADD COLUMN is_background INTEGER NOT NULL DEFAULT 0`},
		{"runs", "background_kind", `ALTER TABLE runs ADD COLUMN background_kind TEXT NOT NULL DEFAULT ''`},
		{"runs", "hostname", `ALTER TABLE runs ADD COLUMN hostname TEXT NOT NULL DEFAULT ''`},
		{"commands", "hostname", `ALTER TABLE commands ADD COLUMN hostname TEXT NOT NULL DEFAULT ''`},
		{"frame_meta", "hostname", `ALTER TABLE frame_meta ADD COLUMN hostname TEXT NOT NULL DEFAULT ''`},
		{"trace_events", "hostname", `ALTER TABLE trace_events ADD COLUMN hostname TEXT NOT NULL DEFAULT ''`},
		{"runs", "conversation_id", `ALTER TABLE runs ADD COLUMN conversation_id TEXT NOT NULL DEFAULT ''`},
		{"runs", "session_title", `ALTER TABLE runs ADD COLUMN session_title TEXT NOT NULL DEFAULT ''`},
		{"runs", "agent_name", `ALTER TABLE runs ADD COLUMN agent_name TEXT NOT NULL DEFAULT ''`},
		{"runs", "agent_role", `ALTER TABLE runs ADD COLUMN agent_role TEXT NOT NULL DEFAULT ''`},
		{"runs", "killed", `ALTER TABLE runs ADD COLUMN killed INTEGER NOT NULL DEFAULT 0`},
		{"runs", "git_repo", `ALTER TABLE runs ADD COLUMN git_repo TEXT NOT NULL DEFAULT ''`},
		{"runs", "git_branch", `ALTER TABLE runs ADD COLUMN git_branch TEXT NOT NULL DEFAULT ''`},
		{"runs", "workspace", `ALTER TABLE runs ADD COLUMN workspace TEXT NOT NULL DEFAULT ''`},
		{"runs", "session_access_set", `ALTER TABLE runs ADD COLUMN session_access_set INTEGER NOT NULL DEFAULT 0`},
		{"runs", "summary_synced", `ALTER TABLE runs ADD COLUMN summary_synced INTEGER NOT NULL DEFAULT 0`},
		{"runs", "frame_count", `ALTER TABLE runs ADD COLUMN frame_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "screenshot_count", `ALTER TABLE runs ADD COLUMN screenshot_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "command_count", `ALTER TABLE runs ADD COLUMN command_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "failed_command_count", `ALTER TABLE runs ADD COLUMN failed_command_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "event_count", `ALTER TABLE runs ADD COLUMN event_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "substantive_event_count", `ALTER TABLE runs ADD COLUMN substantive_event_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "empty_heartbeat_count", `ALTER TABLE runs ADD COLUMN empty_heartbeat_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "tool_error_count", `ALTER TABLE runs ADD COLUMN tool_error_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "other_error_count", `ALTER TABLE runs ADD COLUMN other_error_count INTEGER NOT NULL DEFAULT 0`},
		{"runs", "input_tokens", `ALTER TABLE runs ADD COLUMN input_tokens BIGINT NOT NULL DEFAULT 0`},
		{"runs", "output_tokens", `ALTER TABLE runs ADD COLUMN output_tokens BIGINT NOT NULL DEFAULT 0`},
		{"runs", "cache_read_tokens", `ALTER TABLE runs ADD COLUMN cache_read_tokens BIGINT NOT NULL DEFAULT 0`},
		{"runs", "total_tokens", `ALTER TABLE runs ADD COLUMN total_tokens BIGINT NOT NULL DEFAULT 0`},
		{"runs", "primary_harness", `ALTER TABLE runs ADD COLUMN primary_harness TEXT NOT NULL DEFAULT ''`},
		{"runs", "primary_model", `ALTER TABLE runs ADD COLUMN primary_model TEXT NOT NULL DEFAULT ''`},
		{"runs", "first_window_title", `ALTER TABLE runs ADD COLUMN first_window_title TEXT NOT NULL DEFAULT ''`},
		{"runs", "first_app", `ALTER TABLE runs ADD COLUMN first_app TEXT NOT NULL DEFAULT ''`},
		{"runs", "latest_description", `ALTER TABLE runs ADD COLUMN latest_description TEXT NOT NULL DEFAULT ''`},
		{"runs", "min_span_unix", `ALTER TABLE runs ADD COLUMN min_span_unix BIGINT NOT NULL DEFAULT 0`},
		{"runs", "max_span_unix", `ALTER TABLE runs ADD COLUMN max_span_unix BIGINT NOT NULL DEFAULT 0`},
		{"runs", "last_activity_unix", `ALTER TABLE runs ADD COLUMN last_activity_unix BIGINT NOT NULL DEFAULT 0`},
		{"runs", "usage_summary", `ALTER TABLE runs ADD COLUMN usage_summary TEXT NOT NULL DEFAULT ''`},
		{"runs", "manifest_synced", `ALTER TABLE runs ADD COLUMN manifest_synced INTEGER NOT NULL DEFAULT 0`},
		{"runs", "finalized_at", `ALTER TABLE runs ADD COLUMN finalized_at TEXT NOT NULL DEFAULT ''`},
		{"runs", "outcome", `ALTER TABLE runs ADD COLUMN outcome TEXT NOT NULL DEFAULT ''`},
		{"runs", "outcome_detail", `ALTER TABLE runs ADD COLUMN outcome_detail TEXT NOT NULL DEFAULT ''`},
		{"runs", "min_frame_ts", `ALTER TABLE runs ADD COLUMN min_frame_ts TEXT NOT NULL DEFAULT ''`},
		{"runs", "max_frame_ts", `ALTER TABLE runs ADD COLUMN max_frame_ts TEXT NOT NULL DEFAULT ''`},
		{"runs", "preview_seq", `ALTER TABLE runs ADD COLUMN preview_seq INTEGER NOT NULL DEFAULT 0`},
		{"runs", "preview_branch", `ALTER TABLE runs ADD COLUMN preview_branch TEXT NOT NULL DEFAULT ''`},
		{"runs", "preview_trigger", `ALTER TABLE runs ADD COLUMN preview_trigger TEXT NOT NULL DEFAULT ''`},
		{"runs", "preview_app", `ALTER TABLE runs ADD COLUMN preview_app TEXT NOT NULL DEFAULT ''`},
		{"runs", "preview_window", `ALTER TABLE runs ADD COLUMN preview_window TEXT NOT NULL DEFAULT ''`},
		{"runs", "preview_has_thumb", `ALTER TABLE runs ADD COLUMN preview_has_thumb INTEGER NOT NULL DEFAULT 0`},
		{"runs", "preview_ready", `ALTER TABLE runs ADD COLUMN preview_ready INTEGER NOT NULL DEFAULT 0`},
		{"runs", "feedback_seq", `ALTER TABLE runs ADD COLUMN feedback_seq BIGINT NOT NULL DEFAULT 0`},
		{"org_plugin_subscriptions", "config_json", `ALTER TABLE org_plugin_subscriptions ADD COLUMN config_json TEXT NOT NULL DEFAULT ''`},
		{"team_members", "role", `ALTER TABLE team_members ADD COLUMN role TEXT NOT NULL DEFAULT 'member'`},
		{"org_plugin_subscriptions", "enabled", `ALTER TABLE org_plugin_subscriptions ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1`},
		{"plugin_lastlook_documents", "access_set", `ALTER TABLE plugin_lastlook_documents ADD COLUMN access_set INTEGER NOT NULL DEFAULT 0`},
		{"plugin_lastlook_documents", "share_id", `ALTER TABLE plugin_lastlook_documents ADD COLUMN share_id TEXT NOT NULL DEFAULT ''`},
	}
	graceAdded := false
	summaryAdded := false
	for _, a := range adds {
		ok, err := sqliteColumn(ctx, d.sql, a.table, a.col)
		if err != nil {
			return err
		}
		if ok {
			continue
		}
		if a.col == "retention_downgraded_at" {
			graceAdded = true
		}
		if a.table == "runs" && a.col == "summary_synced" {
			summaryAdded = true
		}
		if _, err := d.sql.ExecContext(ctx, a.ddl); err != nil {
			return err
		}
	}
	if graceAdded {
		if _, err := d.sql.ExecContext(ctx, `
			UPDATE orgs SET retention_downgraded_at = ?
			WHERE retention_downgraded_at = ''
			  AND (plan = 'free' OR plan_status IN ('canceled', 'unpaid', 'incomplete_expired', 'incomplete'))`,
			time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if _, err := d.sql.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS commands (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  command TEXT NOT NULL,
  truncated INTEGER NOT NULL DEFAULT 0,
  redacted INTEGER NOT NULL DEFAULT 0,
  cwd TEXT NOT NULL DEFAULT '',
  shell TEXT NOT NULL DEFAULT '',
  exit_code INTEGER,
  started_at TEXT NOT NULL,
  duration_ms INTEGER,
  key_id TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  UNIQUE (run_id, seq)
)`); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, ownerBackfill); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS storage_gc (
  run_id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  share_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS upload_tokens (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  expires_at TEXT NOT NULL,
  created_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS org_identities (
  provider TEXT NOT NULL,
  subject TEXT NOT NULL,
  org_id TEXT NOT NULL,
  domain TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY (provider, subject)
)`); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, `
		UPDATE runs
		SET prompt = COALESCE((
			SELECT te.text FROM trace_events te
			WHERE te.org_id = runs.org_id
			  AND te.run_id = runs.id
			  AND te.kind = 'user_prompt'
			  AND trim(te.text) <> ''
			ORDER BY te.ts_unix ASC, te.id ASC
			LIMIT 1
		), '')
		WHERE is_background = 0
		  AND trim(prompt) = ''
		  AND EXISTS (
			SELECT 1 FROM trace_events te
			WHERE te.org_id = runs.org_id
			  AND te.run_id = runs.id
			  AND te.kind = 'user_prompt'
			  AND trim(te.text) <> ''
		  )`); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, `
		UPDATE runs
		SET is_background = 1
		WHERE is_background = 0
		  AND (
			trim(prompt) = ''
			OR (
				trim(prompt) NOT LIKE '%<USER_REQUEST>%'
				AND (
					trim(prompt) LIKE '<SYSTEM_MESSAGE>%'
					OR trim(prompt) LIKE 'The following is a <SYSTEM_MESSAGE> not actually sent by the user.%'
					OR trim(prompt) LIKE '<task-notification>%'
					OR trim(prompt) LIKE '<task_notification>%'
					OR trim(prompt) LIKE '<local-command-%'
					OR trim(prompt) LIKE '<command-name>/clear%'
					OR trim(prompt) LIKE 'Caveat: The messages below were generated by the user while running local commands%'
				)
			)
		  )`); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, `
		UPDATE runs
		SET previous_run_id = COALESCE((
			SELECT bg.previous_run_id FROM runs bg
			WHERE bg.org_id = runs.org_id AND bg.id = runs.previous_run_id
		), '')
		WHERE is_background = 0
		  AND previous_run_id <> ''
		  AND EXISTS (
			SELECT 1 FROM runs bg
			WHERE bg.org_id = runs.org_id
			  AND bg.id = runs.previous_run_id
			  AND bg.is_background = 1
			  AND bg.background_kind = ''
		  )`); err != nil {
		return err
	}
	for _, idxDDL := range []string{
		`CREATE TABLE IF NOT EXISTS plugin_comments (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  anchor_kind TEXT NOT NULL DEFAULT '',
  anchor_id TEXT NOT NULL DEFAULT '',
  anchor_label TEXT NOT NULL DEFAULT '',
  selected_text TEXT NOT NULL DEFAULT '',
  selection_start INTEGER NOT NULL DEFAULT 0,
  selection_end INTEGER NOT NULL DEFAULT 0,
  anchor_x REAL NOT NULL DEFAULT 0,
  anchor_y REAL NOT NULL DEFAULT 0,
  author TEXT NOT NULL DEFAULT '',
  author_kind TEXT NOT NULL DEFAULT 'human',
  text TEXT NOT NULL,
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS plugin_comments_org_target ON plugin_comments(org_id, plugin_id, target_id, created_unix ASC, id ASC)`,
		`CREATE TABLE IF NOT EXISTS plugin_media_annotations (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  media_key TEXT NOT NULL,
  media_label TEXT NOT NULL DEFAULT '',
  strokes_json TEXT NOT NULL DEFAULT '[]',
  version INTEGER NOT NULL DEFAULT 1,
  updated_by TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, plugin_id, target_id, media_key)
)`,
		`CREATE INDEX IF NOT EXISTS plugin_media_annotations_target ON plugin_media_annotations(org_id, plugin_id, target_id)`,
		`CREATE TABLE IF NOT EXISTS plugin_task_states (
  org_id TEXT NOT NULL,
  plugin_id TEXT NOT NULL,
  target_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  done INTEGER NOT NULL DEFAULT 0,
  resolution_note TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL DEFAULT '',
  updated_by_kind TEXT NOT NULL DEFAULT 'human',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, plugin_id, target_id, task_id)
)`,
		`CREATE INDEX IF NOT EXISTS plugin_task_states_org_target ON plugin_task_states(org_id, plugin_id, target_id)`,
		`CREATE TABLE IF NOT EXISTS marketplace_runtime_leases (
  lease_key TEXT PRIMARY KEY,
  holder_id TEXT NOT NULL DEFAULT '',
  revision_name TEXT NOT NULL DEFAULT '',
  started_unix BIGINT NOT NULL DEFAULT 0,
  heartbeat_unix BIGINT NOT NULL DEFAULT 0,
  lease_until_unix BIGINT NOT NULL DEFAULT 0
)`,
		`CREATE TABLE IF NOT EXISTS oauth_clients (
  client_id TEXT PRIMARY KEY,
  client_name TEXT NOT NULL DEFAULT '',
  redirect_uris_json TEXT NOT NULL DEFAULT '[]',
  registration_kind TEXT NOT NULL DEFAULT 'dcr',
  created_at TEXT NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS oauth_codes (
  code_hash TEXT PRIMARY KEY,
  client_id TEXT NOT NULL,
  user_email TEXT NOT NULL,
  org_id TEXT NOT NULL,
  redirect_uri TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  code_challenge TEXT NOT NULL,
  code_challenge_method TEXT NOT NULL DEFAULT 'S256',
  expires_unix BIGINT NOT NULL,
  used INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS oauth_codes_org ON oauth_codes(org_id, expires_unix)`,
		`CREATE TABLE IF NOT EXISTS oauth_tokens (
  id TEXT PRIMARY KEY,
  family_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  user_email TEXT NOT NULL,
  client_id TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  access_hash TEXT NOT NULL UNIQUE,
  refresh_hash TEXT NOT NULL UNIQUE,
  access_expires_unix BIGINT NOT NULL,
  refresh_expires_unix BIGINT NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  last_used_at TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS oauth_tokens_org ON oauth_tokens(org_id, revoked)`,
		`CREATE INDEX IF NOT EXISTS oauth_tokens_family ON oauth_tokens(family_id)`,
		`CREATE INDEX IF NOT EXISTS runs_org_media_purge ON runs(org_id, created_unix, id) WHERE media_purged_at = ''`,
		`CREATE INDEX IF NOT EXISTS usage_events_org_at ON usage_events(org_id, at)`,
		`CREATE INDEX IF NOT EXISTS audit_log_org_tool_at ON audit_log(org_id, tool, at)`,
		`CREATE INDEX IF NOT EXISTS audit_log_org_at ON audit_log(org_id, at)`,
		`CREATE INDEX IF NOT EXISTS runs_org_created_at ON runs(org_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS runs_org_unfinalized ON runs(org_id, created_unix ASC, id ASC) WHERE finalized = 0`,
		`CREATE INDEX IF NOT EXISTS runs_org_last_act ON runs(org_id, last_activity_unix DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS runs_org_tokens ON runs(org_id, total_tokens DESC, created_unix DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS runs_org_harness ON runs(org_id, lower(primary_harness), created_unix DESC, id DESC) WHERE primary_harness <> ''`,
		`CREATE INDEX IF NOT EXISTS runs_org_model ON runs(org_id, lower(primary_model), created_unix DESC, id DESC) WHERE primary_model <> ''`,
		`CREATE INDEX IF NOT EXISTS trace_events_run_kind ON trace_events(org_id, run_id, kind, ts_unix, id)`,
		`CREATE TABLE IF NOT EXISTS plugin_share_links (
  plugin_id TEXT NOT NULL,
  share_id TEXT NOT NULL,
  org_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (plugin_id, share_id)
)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS plugin_share_links_org_plugin_sess ON plugin_share_links(org_id, plugin_id, session_id)`,
		`CREATE TABLE IF NOT EXISTS org_credit_purchases (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  pack_id TEXT NOT NULL DEFAULT '',
  credits INTEGER NOT NULL,
  amount_cents INTEGER NOT NULL DEFAULT 0,
  currency TEXT NOT NULL DEFAULT 'usd',
  source TEXT NOT NULL DEFAULT 'stripe',
  stripe_session_id TEXT NOT NULL DEFAULT '',
  stripe_payment_intent TEXT NOT NULL DEFAULT '',
  stripe_event_id TEXT NOT NULL DEFAULT '',
  purchased_by TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS org_credit_purchases_org ON org_credit_purchases(org_id, created_unix DESC, id DESC)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS org_credit_purchases_stripe_session ON org_credit_purchases(stripe_session_id) WHERE stripe_session_id <> ''`,
		`CREATE TABLE IF NOT EXISTS oauth_device_codes (
  device_code_hash TEXT PRIMARY KEY,
  user_code_hash TEXT NOT NULL UNIQUE,
  user_code_display TEXT NOT NULL,
  client_id TEXT NOT NULL,
  resource TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  org_id TEXT NOT NULL DEFAULT '',
  user_email TEXT NOT NULL DEFAULT '',
  interval_sec INTEGER NOT NULL DEFAULT 5,
  last_poll_unix BIGINT NOT NULL DEFAULT 0,
  expires_unix BIGINT NOT NULL,
  created_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS oauth_device_codes_expires ON oauth_device_codes(expires_unix)`,
		`CREATE INDEX IF NOT EXISTS oauth_device_codes_org ON oauth_device_codes(org_id, expires_unix)`,
		`CREATE TABLE IF NOT EXISTS user_host_harnesses (
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  harness TEXT NOT NULL,
  run_count INTEGER NOT NULL DEFAULT 1,
  first_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  last_workspace TEXT NOT NULL DEFAULT '',
  last_model TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (org_id, owner_email, host_key, harness)
)`,
		`CREATE INDEX IF NOT EXISTS user_host_harnesses_owner ON user_host_harnesses(org_id, owner_email, last_seen_unix DESC)`,
		`CREATE TABLE IF NOT EXISTS user_host_daemons (
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
  host_key TEXT NOT NULL,
  hostname TEXT NOT NULL,
  cli_version TEXT NOT NULL DEFAULT '',
  last_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_unix BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, owner_email, host_key)
)`,
		`CREATE TABLE IF NOT EXISTS session_launch_requests (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  owner_email TEXT NOT NULL,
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
  context_items_json TEXT NOT NULL DEFAULT '[]',
  command_preview TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  pid INTEGER NOT NULL DEFAULT 0,
  log_path TEXT NOT NULL DEFAULT '',
  output_tail TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  claimed_by_host TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_unix BIGINT NOT NULL DEFAULT 0,
  claimed_at TEXT NOT NULL DEFAULT '',
  started_at TEXT NOT NULL DEFAULT '',
  finished_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  updated_unix BIGINT NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS session_launch_requests_claim ON session_launch_requests(org_id, owner_email, host_key, status, created_unix ASC)`,
		`CREATE INDEX IF NOT EXISTS session_launch_requests_owner ON session_launch_requests(org_id, owner_email, created_unix DESC)`,
	} {
		if _, err := d.sql.ExecContext(ctx, idxDDL); err != nil {
			return err
		}
	}
	for _, pcCol := range []struct{ col, ddl string }{
		{"anchor_kind", `ALTER TABLE plugin_comments ADD COLUMN anchor_kind TEXT NOT NULL DEFAULT ''`},
		{"anchor_id", `ALTER TABLE plugin_comments ADD COLUMN anchor_id TEXT NOT NULL DEFAULT ''`},
		{"anchor_label", `ALTER TABLE plugin_comments ADD COLUMN anchor_label TEXT NOT NULL DEFAULT ''`},
		{"selected_text", `ALTER TABLE plugin_comments ADD COLUMN selected_text TEXT NOT NULL DEFAULT ''`},
		{"selection_start", `ALTER TABLE plugin_comments ADD COLUMN selection_start INTEGER NOT NULL DEFAULT 0`},
		{"selection_end", `ALTER TABLE plugin_comments ADD COLUMN selection_end INTEGER NOT NULL DEFAULT 0`},
		{"anchor_x", `ALTER TABLE plugin_comments ADD COLUMN anchor_x REAL NOT NULL DEFAULT 0`},
		{"anchor_y", `ALTER TABLE plugin_comments ADD COLUMN anchor_y REAL NOT NULL DEFAULT 0`},
	} {
		ok, err := sqliteColumn(ctx, d.sql, "plugin_comments", pcCol.col)
		if err != nil {
			return err
		}
		if !ok {
			if _, err := d.sql.ExecContext(ctx, pcCol.ddl); err != nil {
				return err
			}
		}
	}
	if summaryAdded {
		if err := d.backfillAllRunSummaries(ctx, d.sql); err != nil {
			return err
		}
	}
	// Clear legacy pre-V2 period-end and cancel flags from 1st-party plugins (shared AI credits model).
	if _, err := d.sql.ExecContext(ctx, postgresV46); err != nil {
		return err
	}
	return nil
}

func sqliteColumn(ctx context.Context, q sqlExec, table, col string) (bool, error) {
	rows, err := q.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (d *DB) rebind(q string) string {
	if !d.postgres {
		return q
	}
	var b strings.Builder
	n := 1
	for _, r := range q {
		if r == '?' {
			fmt.Fprintf(&b, "$%d", n)
			n++
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

type sqlExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// queryOrg runs fn on the database. On Postgres it sets app.org_id for the
// transaction so row-level security sees the principal's org.
func (d *DB) queryOrg(ctx context.Context, orgID string, fn func(sqlExec) error) error {
	return d.withFlags(ctx, orgID, nil, fn)
}

type sqliteSafeExec struct {
	inner sqlExec
}

func (s sqliteSafeExec) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.inner.ExecContext(context.WithoutCancel(ctx), query, args...)
}

func (s sqliteSafeExec) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.inner.QueryContext(context.WithoutCancel(ctx), query, args...)
}

func (s sqliteSafeExec) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if ctx.Err() != nil {
		return s.inner.QueryRowContext(ctx, query, args...)
	}
	return s.inner.QueryRowContext(context.WithoutCancel(ctx), query, args...)
}

type writeTrackingExec struct {
	inner       sqlExec
	wroteOrg    bool
	wrotePlugin bool
}

func (w *writeTrackingExec) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	res, err := w.inner.ExecContext(ctx, query, args...)
	if err == nil {
		if strings.Contains(query, "plugin_") || strings.Contains(query, "org_plugin_subscriptions") {
			w.wrotePlugin = true
		}
		if strings.Contains(query, "UPDATE orgs ") || strings.Contains(query, "INSERT INTO orgs") {
			w.wroteOrg = true
		}
	}
	return res, err
}

func (w *writeTrackingExec) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return w.inner.QueryContext(ctx, query, args...)
}

func (w *writeTrackingExec) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return w.inner.QueryRowContext(ctx, query, args...)
}

func (d *DB) withFlags(ctx context.Context, orgID string, flags map[string]string, fn func(sqlExec) error) error {
	if !d.postgres {
		if err := ctx.Err(); err != nil {
			return err
		}
		tr := &writeTrackingExec{inner: sqliteSafeExec{inner: d.sql}}
		if err := fn(tr); err != nil {
			return err
		}
		if tr.wroteOrg {
			d.bumpOrgWriteSeq()
		}
		if tr.wrotePlugin {
			d.bumpPluginWriteSeq()
		}
		return nil
	}
	tx, err := d.beginFlags(ctx, orgID, flags)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tr := &writeTrackingExec{inner: tx}
	if err := fn(tr); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if tr.wroteOrg {
		d.bumpOrgWriteSeq()
	}
	if tr.wrotePlugin {
		d.bumpPluginWriteSeq()
	}
	return nil
}

func (d *DB) execOrg(ctx context.Context, orgID, query string, args ...any) error {
	return d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		_, err := qx.ExecContext(ctx, d.rebind(query), args...)
		return err
	})
}

func (d *DB) begin(ctx context.Context, orgID string) (*sql.Tx, error) {
	return d.beginFlags(ctx, orgID, nil)
}

func isTransientPGConnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "53300") ||
		strings.Contains(msg, "too many clients") ||
		strings.Contains(msg, "remaining connection slots") ||
		strings.Contains(msg, "57p03") ||
		strings.Contains(msg, "08006") ||
		strings.Contains(msg, "bad connection") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset")
}

func (d *DB) beginFlags(ctx context.Context, orgID string, flags map[string]string) (*sql.Tx, error) {
	backoffs := [...]time.Duration{40 * time.Millisecond, 100 * time.Millisecond, 220 * time.Millisecond}
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if attempt > 0 {
			t := time.NewTimer(backoffs[attempt-1])
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
		}
		tx, err := d.sql.BeginTx(ctx, nil)
		if err != nil {
			lastErr = err
			if d.postgres && isTransientPGConnErr(err) && ctx.Err() == nil {
				continue
			}
			return nil, err
		}
		if d.postgres {
			if orgID != "" {
				if _, err := tx.ExecContext(ctx, "SELECT set_config('app.org_id', $1, true)", orgID); err != nil {
					tx.Rollback()
					lastErr = err
					if isTransientPGConnErr(err) && ctx.Err() == nil {
						continue
					}
					return nil, err
				}
			}
			configErr := false
			for k, v := range flags {
				if _, err := tx.ExecContext(ctx, "SELECT set_config($1, $2, true)", "app."+k, v); err != nil {
					tx.Rollback()
					lastErr = err
					if isTransientPGConnErr(err) && ctx.Err() == nil {
						configErr = true
						break
					}
					return nil, err
				}
			}
			if configErr {
				continue
			}
		}
		return tx, nil
	}
	return nil, lastErr
}

// EnsureSeed creates the 23step org owned by email and adds members.
func (d *DB) EnsureSeed(ctx context.Context, email string, members []string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		email = SeedEmail
	}
	tx, err := d.begin(ctx, SeedOrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, d.rebind(`
		INSERT INTO orgs (id, name, owner_email, plan, plan_status) VALUES (?, '23step', ?, 'free', 'active')
		ON CONFLICT(id) DO UPDATE SET owner_email = excluded.owner_email WHERE orgs.owner_email = 'konrad@23step.com'`), SeedOrgID, email)
	if err != nil {
		return err
	}
	if email != "konrad@23step.com" {
		_, _ = tx.ExecContext(ctx, d.rebind(`DELETE FROM members WHERE org_id = ? AND lower(email) = 'konrad@23step.com'`), SeedOrgID)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := d.AddMember(ctx, SeedOrgID, email, "owner"); err != nil {
		return err
	}
	for _, m := range members {
		m = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(m, "@")))
		if m == "" || !strings.Contains(m, "@") {
			continue
		}
		if err := d.AddMember(ctx, SeedOrgID, m, "member"); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) AddMember(ctx context.Context, orgID, email, role string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, d.rebind(`
		INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, ?, 1)
		ON CONFLICT(org_id, email) DO UPDATE SET role = excluded.role, enabled = 1`), orgID, email, role)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.keyCache.invalidateByOrgEmail(orgID, email)
	return nil
}

func (d *DB) IsMember(ctx context.Context, orgID, email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM members WHERE org_id = ? AND lower(email) = ? AND enabled = 1`), orgID, email).Scan(&n)
	})
	return err == nil && n > 0
}

func (d *DB) PrincipalForEmail(ctx context.Context, email string) (Principal, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var orgID, role string
	var enabled int
	err := d.withFlags(ctx, "", map[string]string{"member_lookup": "1"}, func(qx sqlExec) error {
		qerr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT org_id, role, enabled FROM members
			WHERE lower(email) = ?
			ORDER BY enabled DESC, CASE role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END
			LIMIT 1`), email).Scan(&orgID, &role, &enabled)
		if errors.Is(qerr, sql.ErrNoRows) {
			return ErrNotFound
		}
		return qerr
	})
	if err != nil {
		return Principal{}, err
	}
	if enabled == 0 && role != "owner" {
		return Principal{}, d.disabledMemberErr(ctx, orgID, email)
	}
	return Principal{
		UserID:  email,
		OrgID:   orgID,
		Email:   email,
		Session: true,
		Scopes: map[string]bool{
			ScopeRead: true, ScopeWrite: true, ScopeLaunch: true,
			ScopePluginsRead: true, ScopePluginsComment: true, ScopePluginsTasks: true, ScopePluginsWrite: true,
		},
	}, nil
}

// EnsureUserOrg creates a personal org for a Google account that is not seeded.
func (d *DB) EnsureUserOrg(ctx context.Context, email string) (Principal, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if p, err := d.PrincipalForEmail(ctx, email); err == nil {
		return p, nil
	}
	id := "org_" + hex.EncodeToString(mustRand(8))
	tx, err := d.begin(ctx, id)
	if err != nil {
		return Principal{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, d.rebind(`INSERT INTO orgs (id, name, owner_email, plan, plan_status) VALUES (?, ?, ?, 'free', 'active')`), id, email, email)
	if err != nil {
		return Principal{}, err
	}
	if err := tx.Commit(); err != nil {
		return Principal{}, err
	}
	if err := d.AddMember(ctx, id, email, "owner"); err != nil {
		return Principal{}, err
	}
	return d.PrincipalForEmail(ctx, email)
}

func (d *DB) ImportPlainKey(ctx context.Context, orgID, name, plaintext string, scopes []string) error {
	sum := sha256.Sum256([]byte(plaintext))
	hash := hex.EncodeToString(sum[:])
	var n int
	err := d.withFlags(ctx, "", map[string]string{"key_lookup": "1"}, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM api_keys WHERE key_hash = ?`), hash).Scan(&n)
	})
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	id := "key_" + hex.EncodeToString(mustRand(6))
	prefix, last4 := keyParts(plaintext)
	expires := time.Now().UTC().Add(LegacyTTL).Format(time.RFC3339)
	err = d.execOrg(ctx, orgID, `
		INSERT INTO api_keys (id, org_id, name, key_prefix, last4, key_hash, scopes, created_at, legacy, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?)`,
		id, orgID, name, prefix, last4, hash, strings.Join(scopes, " "), time.Now().UTC().Format(time.RFC3339), expires)
	if err == nil {
		d.keyCache.invalidateByOrg(orgID)
	}
	return err
}

// CreateKey returns the plaintext once. Later reads only expose the last 4 characters.
// Only a human session can mint a key. Write, UI, read, legacy, and upload tokens cannot.
func (d *DB) CreateKey(ctx context.Context, p Principal, name string, scopes []string) (string, KeyInfo, error) {
	if !p.CanMintTokens() {
		return "", KeyInfo{}, ErrScope
	}
	if d.OrgAPIKeysDisabled(ctx, p.OrgID) {
		return "", KeyInfo{}, ErrAPIKeysDisabled
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", KeyInfo{}, err
	}
	plain := KeyPrefixTag + hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(plain))
	hash := hex.EncodeToString(sum[:])
	id := "key_" + hex.EncodeToString(mustRand(6))
	prefix, last4 := keyParts(plain)
	created := time.Now().UTC().Format(time.RFC3339)
	err := d.execOrg(ctx, p.OrgID, `
		INSERT INTO api_keys (id, org_id, name, key_prefix, last4, key_hash, scopes, created_at, legacy, expires_at, created_by_email)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, '', ?)`,
		id, p.OrgID, name, prefix, last4, hash, strings.Join(scopes, " "), created, strings.ToLower(strings.TrimSpace(p.Email)))
	if err != nil {
		return "", KeyInfo{}, err
	}
	return plain, KeyInfo{ID: id, Name: name, Prefix: prefix, Last4: last4, Scopes: strings.Join(scopes, " "), CreatedAt: created}, nil
}

// ForgetKeyCreator clears the email stored on a key. Tests use it for keys
// that were minted before a creator email was recorded.
func (d *DB) ForgetKeyCreator(ctx context.Context, orgID, keyID string) error {
	err := d.execOrg(ctx, orgID, `UPDATE api_keys SET created_by_email = '' WHERE id = ? AND org_id = ?`, keyID, orgID)
	if err == nil {
		d.keyCache.invalidateByKeyID(keyID)
	}
	return err
}

func keyParts(plain string) (prefix, last4 string) {
	if len(plain) >= 11 {
		prefix = plain[:11]
	} else {
		prefix = plain
	}
	if len(plain) >= 4 {
		last4 = plain[len(plain)-4:]
	}
	return prefix, last4
}

func (d *DB) ResolveKey(ctx context.Context, plaintext string) (Principal, error) {
	plaintext = strings.TrimSpace(plaintext)
	if len(plaintext) < 16 {
		return Principal{}, ErrNotFound
	}
	now := time.Now()
	want := keyHashHex(plaintext)
	if cached, ok := d.keyCache.get("plain:"+want, now); ok {
		return cached, nil
	}
	prefix, _ := keyParts(plaintext)
	var found Principal
	var foundExp time.Time
	var ok bool
	err := d.withFlags(ctx, "", map[string]string{"key_lookup": "1"}, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT id, org_id, key_hash, scopes, revoked, legacy, expires_at, created_by_email FROM api_keys WHERE key_prefix = ?`), prefix)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, orgID, hash, scopes, expires, createdBy string
			var revoked, legacy int
			if err := rows.Scan(&id, &orgID, &hash, &scopes, &revoked, &legacy, &expires, &createdBy); err != nil {
				return err
			}
			if subtle.ConstantTimeCompare([]byte(hash), []byte(want)) != 1 {
				continue
			}
			if revoked != 0 {
				log.Printf("revoked api key presented id=%s org=%s", id, orgID)
				return ErrNotFound
			}
			if expires != "" {
				exp, err := time.Parse(time.RFC3339, expires)
				if err != nil || now.After(exp) {
					log.Printf("expired api key presented id=%s org=%s", id, orgID)
					return ErrNotFound
				}
				foundExp = exp
			}
			set := map[string]bool{}
			for _, s := range strings.Fields(scopes) {
				if s == "ui" {
					continue
				}
				set[s] = true
			}
			if len(set) == 0 {
				return ErrNotFound
			}
			if legacy != 0 {
				log.Printf("legacy api key used id=%s org=%s", id, orgID)
			}
			found = Principal{UserID: "key:" + id, OrgID: orgID, Email: strings.ToLower(strings.TrimSpace(createdBy)), KeyID: id, Scopes: set, Legacy: legacy != 0}
			ok = true
			return nil
		}
		return rows.Err()
	})
	if err != nil {
		return Principal{}, err
	}
	if !ok {
		return Principal{}, ErrNotFound
	}
	if found.Email != "" && !found.Legacy && !d.IsMember(ctx, found.OrgID, found.Email) {
		return Principal{}, ErrNotFound
	}
	if !found.Legacy && d.OrgAPIKeysDisabled(ctx, found.OrgID) {
		return Principal{}, ErrAPIKeysDisabled
	}
	if !found.Legacy {
		d.keyCache.put("plain:"+want, found, foundExp, now)
	}
	return found, nil
}

// ValidKeyScopes normalizes and validates requested API key scopes.
func ValidKeyScopes(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	seen := map[string]bool{}
	var out []string
	for _, entry := range raw {
		for _, tok := range strings.Fields(entry) {
			switch tok {
			case ScopeRead, ScopeWrite, ScopeLaunch,
				ScopePluginsRead, ScopePluginsComment, ScopePluginsTasks, ScopePluginsWrite,
				LegacyScopeRead, LegacyScopeWrite:
				if !seen[tok] {
					seen[tok] = true
					out = append(out, tok)
				}
			default:
				return nil, false
			}
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func (d *DB) KeyRevoked(ctx context.Context, keyID string) (bool, error) {
	if strings.HasPrefix(keyID, "oauth:") {
		tokID := strings.TrimPrefix(keyID, "oauth:")
		var revoked int
		var accessExp int64
		err := d.withOAuthLookup(ctx, func(qx sqlExec) error {
			err := qx.QueryRowContext(ctx, d.rebind(`SELECT revoked, access_expires_unix FROM oauth_tokens WHERE id = ?`), tokID).Scan(&revoked, &accessExp)
			if errors.Is(err, sql.ErrNoRows) {
				revoked = 1
				return nil
			}
			return err
		})
		if err != nil {
			return false, err
		}
		return revoked != 0 || time.Now().UTC().Unix() > accessExp, nil
	}
	var revoked, legacy int
	var orgID string
	err := d.withFlags(ctx, "", map[string]string{"key_lookup": "1"}, func(qx sqlExec) error {
		err := qx.QueryRowContext(ctx, d.rebind(`SELECT revoked, legacy, org_id FROM api_keys WHERE id = ?`), keyID).Scan(&revoked, &legacy, &orgID)
		if errors.Is(err, sql.ErrNoRows) {
			revoked = 1
			return nil
		}
		return err
	})
	if err != nil {
		return false, err
	}
	if revoked != 0 {
		return true, nil
	}
	if legacy == 0 && orgID != "" && d.OrgAPIKeysDisabled(ctx, orgID) {
		return true, nil
	}
	return false, nil
}

func (d *DB) ListKeys(ctx context.Context, p Principal) ([]KeyInfo, error) {
	var out []KeyInfo
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT id, name, key_prefix, last4, scopes, revoked, created_at, revoked_at FROM api_keys WHERE org_id = ? ORDER BY created_at`), p.OrgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k KeyInfo
			var revoked int
			if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.Last4, &k.Scopes, &revoked, &k.CreatedAt, &k.RevokedAt); err != nil {
				return err
			}
			k.Revoked = revoked != 0
			out = append(out, k)
		}
		return rows.Err()
	})
	return out, err
}

func (d *DB) RevokeKey(ctx context.Context, p Principal, id string) error {
	if !p.CanMintTokens() {
		return ErrScope
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	revokedAt := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE api_keys
		SET revoked = 1,
		    revoked_at = CASE WHEN revoked = 0 OR revoked_at = '' THEN ? ELSE revoked_at END
		WHERE id = ? AND org_id = ?`), revokedAt, id, p.OrgID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.keyCache.invalidateByKeyID(id)
	d.notifyKeyInvalidation(p.OrgID, id, "")
	return nil
}

// BumpRunFeedbackSeq increments the per-run feedback revision counter whenever
// annotations, pins, or step comments change.
func (d *DB) BumpRunFeedbackSeq(ctx context.Context, orgID, runID string) (int64, error) {
	if d == nil || orgID == "" || runID == "" {
		return 0, nil
	}
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET feedback_seq = feedback_seq + 1 WHERE org_id = ? AND id = ?`), orgID, runID); err != nil {
		return 0, err
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT feedback_seq FROM runs WHERE org_id = ? AND id = ?`), orgID, runID).Scan(&seq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, tx.Commit()
		}
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return seq, nil
}

// RunFeedbackSeq returns the current monotonic feedback revision counter for
// runID (or the sum across all runs in the same session when includeSession is
// true, so feedback added to any prior turn in the session bumps the counter).
func (d *DB) RunFeedbackSeq(ctx context.Context, orgID, runID string, includeSession bool) (int64, error) {
	if d == nil || orgID == "" || runID == "" {
		return 0, nil
	}
	var seq int64
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		var sessionID, ownerEmail string
		qerr := qx.QueryRowContext(ctx, d.rebind(`SELECT session_id, owner_email, feedback_seq FROM runs WHERE org_id = ? AND id = ?`), orgID, runID).Scan(&sessionID, &ownerEmail, &seq)
		if errors.Is(qerr, sql.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		if !includeSession || sessionID == "" {
			return nil
		}
		var sum int64
		serr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT COALESCE(SUM(feedback_seq), 0) FROM runs
			WHERE org_id = ? AND session_id = ? AND lower(owner_email) = lower(?)`),
			orgID, sessionID, ownerEmail).Scan(&sum)
		if serr != nil {
			return serr
		}
		seq = sum
		return nil
	})
	return seq, err
}

func (d *DB) InsertRun(ctx context.Context, p Principal, run RunMeta) error {
	redactPII := d.OrgRedactPII(ctx, p.OrgID)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run.OrgID = p.OrgID
	run.CreatedUnix = createdUnix(run.CreatedAt)
	explicitBg := run.IsBackground || cleanBackgroundKind(run.BackgroundKind) != ""
	bgKind := cleanBackgroundKind(run.BackgroundKind)
	if explicitBg {
		run.IsBackground = true
		if bgKind == "" {
			bgKind = "background"
		}
	} else if !contract.HasHumanPrompt(run.Prompt) {
		run.IsBackground = true
	} else if strings.TrimSpace(run.SessionID) != "" {
		var fgCnt, userBgCnt int
		if qerr := tx.QueryRowContext(ctx, d.rebind(`
			SELECT
				COALESCE(SUM(CASE WHEN is_background = 0 THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN is_background = 1 AND lower(background_kind) = 'background' THEN 1 ELSE 0 END), 0)
			FROM runs
			WHERE org_id = ? AND session_id = ?`), p.OrgID, strings.TrimSpace(run.SessionID)).Scan(&fgCnt, &userBgCnt); qerr == nil && fgCnt == 0 && userBgCnt > 0 {
			run.IsBackground = true
			bgKind = "background"
		}
	}
	sessionID, previousID, err := d.resolvePromptLink(ctx, tx, p.OrgID, run.OwnerEmail, run.SessionID, run.PreviousRunID, run.ID, run.CreatedUnix, run.IsBackground)
	if err != nil {
		return err
	}
	run.SessionID = sessionID
	run.PreviousRunID = previousID
	run.Hostname = contract.CleanHostname(run.Hostname)
	run.ConversationID = contract.CleanMetaText(run.ConversationID, 128)
	run.SessionTitle = contract.CleanSessionTitlePII(run.SessionTitle, redactPII)
	run.AgentName = contract.CleanMetaText(run.AgentName, 80)
	run.AgentRole = contract.CleanMetaText(run.AgentRole, 120)
	run.GitRepo = contract.CleanMetaText(run.GitRepo, 200)
	run.GitBranch = contract.CleanMetaText(run.GitBranch, 120)
	run.Workspace = contract.CleanMetaText(run.Workspace, 300)
	if run.SessionTitle == "" && run.SessionID != "" {
		_ = tx.QueryRowContext(ctx, d.rebind(`SELECT session_title FROM runs WHERE org_id = ? AND session_id = ? AND session_title <> '' ORDER BY created_unix DESC LIMIT 1`), p.OrgID, run.SessionID).Scan(&run.SessionTitle)
	}
	var retDays any
	if run.RetentionDays != nil && !run.RetentionForever {
		retDays = *run.RetentionDays
	}
	vis := run.Visibility
	disc := DiscHidden
	if contract.ValidDiscoverability(run.Discoverability) && contract.VisibilityAllowsDiscoverability(vis, run.Discoverability) {
		disc = run.Discoverability
	}
	sessAccessSet := 0
	ownerLow := strings.ToLower(strings.TrimSpace(run.OwnerEmail))
	if ownerLow != "" {
		var inhVis, inhDisc string
		if run.SessionID != "" {
			if qerr := tx.QueryRowContext(ctx, d.rebind(`
				SELECT visibility, discoverability FROM runs
				WHERE org_id = ? AND lower(owner_email) = ? AND session_id = ? AND session_access_set = 1
				ORDER BY created_unix DESC, id DESC LIMIT 1`), p.OrgID, ownerLow, run.SessionID).Scan(&inhVis, &inhDisc); qerr == nil {
				if contract.ValidVisibility(inhVis) {
					vis = inhVis
					disc = contract.ClampDiscoverability(vis, inhDisc)
					sessAccessSet = 1
				}
			}
		}
		if sessAccessSet == 0 && run.PreviousRunID != "" {
			curPrev := run.PreviousRunID
			for hop := 0; hop < 8 && curPrev != ""; hop++ {
				var pVis, pDisc, nextPrev string
				var pSet int
				if qerr := tx.QueryRowContext(ctx, d.rebind(`
					SELECT visibility, discoverability, session_access_set, previous_run_id FROM runs
					WHERE id = ? AND org_id = ? AND lower(owner_email) = ?`), curPrev, p.OrgID, ownerLow).Scan(&pVis, &pDisc, &pSet, &nextPrev); qerr != nil {
					break
				}
				if pSet != 0 && contract.ValidVisibility(pVis) {
					vis = pVis
					disc = contract.ClampDiscoverability(vis, pDisc)
					sessAccessSet = 1
					break
				}
				curPrev = nextPrev
			}
		}
	}
	_, err = tx.ExecContext(ctx, d.rebind(`
		INSERT INTO runs (id, org_id, owner_email, name, source, visibility, discoverability, share_id, screen_w, screen_h, created_at, created_unix, finalized, key_id, correlation_id, prompt, prompt_redacted, prompt_truncated, session_id, previous_run_id, retention_days, retention_forever, is_background, background_kind, hostname, conversation_id, session_title, agent_name, agent_role, killed, git_repo, git_branch, workspace, session_access_set, summary_synced, last_activity_unix, usage_summary)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, '{"summary_gen":1}')`),
		run.ID, run.OrgID, run.OwnerEmail, run.Name, run.Source, vis, disc, run.ShareID, run.ScreenW, run.ScreenH, run.CreatedAt, run.CreatedUnix, boolInt(run.Finalized), p.KeyID, run.CorrelationID,
		run.Prompt, boolInt(run.PromptRedacted), boolInt(run.PromptTruncated), run.SessionID, run.PreviousRunID, retDays, boolInt(run.RetentionForever), boolInt(run.IsBackground), bgKind, run.Hostname,
		run.ConversationID, run.SessionTitle, run.AgentName, run.AgentRole, boolInt(run.Killed), run.GitRepo, run.GitBranch, run.Workspace, sessAccessSet, run.CreatedUnix)
	if err != nil {
		return err
	}
	if run.SessionTitle != "" && run.SessionID != "" {
		_, _ = tx.ExecContext(ctx, d.rebind(`UPDATE runs SET session_title = ? WHERE org_id = ? AND session_id = ? AND session_title <> ?`), run.SessionTitle, p.OrgID, run.SessionID, run.SessionTitle)
	}
	return tx.Commit()
}

func cleanBackgroundKind(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "command", "subagent", "schedule", "workflow", "swarm", "wakeup", "background":
		return s
	default:
		return ""
	}
}

// RunSessionMetaUpdate carries incremental session/agent metadata updates for a run.
type RunSessionMetaUpdate struct {
	ConversationID string
	SessionTitle   string
	AgentName      string
	AgentRole      string
	Killed         bool
	GitRepo        string
	GitBranch      string
	Workspace      string
}

// UpdateRunSessionMeta updates non-empty session and agent metadata on a run (and propagates session_title to sibling runs in the session).
func (d *DB) UpdateRunSessionMeta(ctx context.Context, p Principal, runID string, in RunSessionMetaUpdate) error {
	redactPII := d.OrgRedactPII(ctx, p.OrgID)
	convID := contract.CleanMetaText(in.ConversationID, 128)
	sessTitle := contract.CleanSessionTitlePII(in.SessionTitle, redactPII)
	agentName := contract.CleanMetaText(in.AgentName, 80)
	agentRole := contract.CleanMetaText(in.AgentRole, 120)
	gitRepo := contract.CleanMetaText(in.GitRepo, 200)
	gitBranch := contract.CleanMetaText(in.GitBranch, 120)
	workspace := contract.CleanMetaText(in.Workspace, 300)
	if convID == "" && sessTitle == "" && agentName == "" && agentRole == "" && !in.Killed && gitRepo == "" && gitBranch == "" && workspace == "" {
		return nil
	}
	if err := d.OwnRun(ctx, p, runID); err != nil {
		return err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET
			conversation_id = CASE WHEN ? <> '' THEN ? ELSE runs.conversation_id END,
			session_title = CASE WHEN ? <> '' THEN ? ELSE runs.session_title END,
			agent_name = CASE WHEN ? <> '' THEN ? ELSE runs.agent_name END,
			agent_role = CASE WHEN ? <> '' THEN ? ELSE runs.agent_role END,
			killed = CASE WHEN ? = 1 THEN 1 ELSE runs.killed END,
			git_repo = CASE WHEN ? <> '' THEN ? ELSE runs.git_repo END,
			git_branch = CASE WHEN ? <> '' THEN ? ELSE runs.git_branch END,
			workspace = CASE WHEN ? <> '' THEN ? ELSE runs.workspace END
		WHERE id = ? AND org_id = ?`),
		convID, convID, sessTitle, sessTitle, agentName, agentName, agentRole, agentRole, boolInt(in.Killed),
		gitRepo, gitRepo, gitBranch, gitBranch, workspace, workspace, runID, p.OrgID); err != nil {
		return err
	}
	if sessTitle != "" {
		var sessionID string
		_ = tx.QueryRowContext(ctx, d.rebind(`SELECT session_id FROM runs WHERE id = ? AND org_id = ?`), runID, p.OrgID).Scan(&sessionID)
		if sessionID != "" {
			_, _ = tx.ExecContext(ctx, d.rebind(`UPDATE runs SET session_title = ? WHERE org_id = ? AND session_id = ? AND session_title <> ?`), sessTitle, p.OrgID, sessionID, sessTitle)
		}
	}
	return tx.Commit()
}

// SetRunHostname backfills the hostname on a run the caller owns when it is currently empty.
func (d *DB) SetRunHostname(ctx context.Context, p Principal, runID, hostname string) (bool, error) {
	hostname = contract.CleanHostname(hostname)
	if hostname == "" {
		return false, nil
	}
	if err := d.OwnRun(ctx, p, runID); err != nil {
		return false, err
	}
	var updated bool
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		res, err := qx.ExecContext(ctx, d.rebind(`UPDATE runs SET hostname = ? WHERE id = ? AND org_id = ? AND hostname = ''`), hostname, runID, p.OrgID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		updated = n > 0
		return nil
	})
	return updated, err
}

// FindCorrelation returns the run in this org that already uses the id.
func (d *DB) FindCorrelation(ctx context.Context, orgID, correlation string) (RunMeta, error) {
	return d.scanRun(ctx, orgID, d.rebind(`SELECT `+runSelect+` FROM runs WHERE org_id = ? AND correlation_id = ?`), orgID, correlation)
}

// CreateUploadToken mints a run-scoped write token. The plaintext is returned once.
// Only a human session can mint a token; write, UI, read, legacy, and upload tokens cannot.
func (d *DB) CreateUploadToken(ctx context.Context, p Principal, runID string, ttl time.Duration) (string, time.Time, error) {
	if !p.CanMintTokens() {
		return "", time.Time{}, ErrScope
	}
	if err := d.OwnRun(ctx, p, runID); err != nil {
		return "", time.Time{}, err
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	plain := "up_" + hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(plain))
	id := "upl_" + hex.EncodeToString(mustRand(6))
	exp := time.Now().UTC().Add(ttl)
	err := d.execOrg(ctx, p.OrgID, `
		INSERT INTO upload_tokens (id, org_id, run_id, token_hash, expires_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, p.OrgID, runID, hex.EncodeToString(sum[:]), exp.Format(time.RFC3339Nano), strings.ToLower(strings.TrimSpace(p.Email)), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return "", time.Time{}, err
	}
	return plain, exp, nil
}

// ResolveUploadToken returns a write-only principal bound to one run.
func (d *DB) ResolveUploadToken(ctx context.Context, plain string) (Principal, error) {
	plain = strings.TrimSpace(plain)
	if !strings.HasPrefix(plain, "up_") || len(plain) < 16 {
		return Principal{}, ErrNotFound
	}
	sum := sha256.Sum256([]byte(plain))
	hash := hex.EncodeToString(sum[:])
	var orgID, runID, expires string
	err := d.withFlags(ctx, "", map[string]string{"token_lookup": "1"}, func(qx sqlExec) error {
		err := qx.QueryRowContext(ctx, d.rebind(`SELECT org_id, run_id, expires_at FROM upload_tokens WHERE token_hash = ?`), hash).Scan(&orgID, &runID, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return Principal{}, err
	}
	exp, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil || time.Now().After(exp) {
		return Principal{}, ErrNotFound
	}
	return Principal{
		UserID:    "upload",
		OrgID:     orgID,
		UploadRun: runID,
		Scopes:    map[string]bool{ScopeWrite: true},
	}, nil
}

// Command is one shell command on a run timeline. It has no image.
type Command struct {
	ID           string
	RunID        string
	Seq          int
	Command      string
	Truncated    bool
	Redacted     bool
	Cwd          string
	Shell        string
	Hostname     string
	ExitCode     *int
	StartedAt    string
	DurationMS   *int
	Note         string
	BranchID     string
	ParentBranch string
	ForkKind     string
	ForkSeq      int
	ForkBranch   string
	ReceivedAt   string
	Join         bool
}

// CommandInput is a redacted command ready to store.
type CommandInput struct {
	RunID        string
	Command      string
	Truncated    bool
	Redacted     bool
	Cwd          string
	Shell        string
	Hostname     string
	ExitCode     *int
	StartedAt    string
	DurationMS   *int
	Branch       string
	ParentBranch string
	ForkKind     string
	ForkSeq      int
	ForkBranch   string
	Join         bool
}

// LatestActiveRun is the newest run this key started that is not finalized.
func (d *DB) LatestActiveRun(ctx context.Context, p Principal) (string, error) {
	if p.KeyID == "" || p.OrgID == "" {
		return "", ErrNoActiveRun
	}
	var id string
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT id FROM runs
			WHERE org_id = ? AND key_id = ? AND finalized = 0
			ORDER BY created_unix DESC, id DESC
			LIMIT 1`), p.OrgID, p.KeyID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoActiveRun
		}
		return err
	})
	return id, err
}

// RecordCommand appends a command to a run the caller owns.
func (d *DB) RecordCommand(ctx context.Context, p Principal, in CommandInput) (Command, error) {
	if err := d.OwnRun(ctx, p, in.RunID); err != nil {
		return Command{}, err
	}
	id, err := contract.NewObjectID()
	if err != nil {
		return Command{}, err
	}
	var exit any
	if in.ExitCode != nil {
		exit = *in.ExitCode
	}
	var dur any
	if in.DurationMS != nil {
		dur = *in.DurationMS
	}
	in.Hostname = contract.CleanHostname(in.Hostname)
	var saved Command
	err = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		var seq int
		received := time.Now().UTC().Format(time.RFC3339Nano)
		if err := qx.QueryRowContext(ctx, d.rebind(`SELECT COALESCE(MAX(seq), 0) + 1 FROM commands WHERE run_id = ? AND org_id = ? AND branch_id = ?`), in.RunID, p.OrgID, in.Branch).Scan(&seq); err != nil {
			return err
		}
		if seq > contract.MaxSeq {
			return ErrPastFrame
		}
		if _, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO commands (id, run_id, org_id, seq, command, truncated, redacted, cwd, shell, hostname, exit_code, started_at, duration_ms, key_id, branch_id, parent_branch_id, fork_kind, fork_seq, fork_branch, received_at, joined)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			id, in.RunID, p.OrgID, seq, in.Command, boolInt(in.Truncated), boolInt(in.Redacted), in.Cwd, in.Shell, in.Hostname, exit, in.StartedAt, dur, p.KeyID,
			in.Branch, in.ParentBranch, in.ForkKind, in.ForkSeq, in.ForkBranch, received, boolInt(in.Join)); err != nil {
			return err
		}
		if in.Hostname != "" {
			_, _ = qx.ExecContext(ctx, d.rebind(`UPDATE runs SET hostname = ? WHERE id = ? AND org_id = ? AND hostname = ''`), in.Hostname, in.RunID, p.OrgID)
		}
		if err := d.appendCommandSummaryTx(ctx, qx, p.OrgID, in.RunID, in, received); err != nil {
			return err
		}
		saved = Command{
			ID: id, RunID: in.RunID, Seq: seq, Command: in.Command, Truncated: in.Truncated, Redacted: in.Redacted,
			Cwd: in.Cwd, Shell: in.Shell, Hostname: in.Hostname, ExitCode: in.ExitCode, StartedAt: in.StartedAt, DurationMS: in.DurationMS,
			BranchID: in.Branch, ParentBranch: in.ParentBranch, ForkKind: in.ForkKind, ForkSeq: in.ForkSeq, ForkBranch: in.ForkBranch,
			ReceivedAt: received, Join: in.Join,
		}
		return nil
	})
	return saved, err
}

// ListCommands returns commands on a run the caller can see, oldest first.
func (d *DB) ListCommands(ctx context.Context, orgID, runID string) ([]Command, error) {
	var out []Command
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT c.id, c.seq, c.command, c.truncated, c.redacted, c.cwd, c.shell, c.hostname, c.exit_code, c.started_at, c.duration_ms, c.note,
			       c.branch_id, c.parent_branch_id, c.fork_kind, c.fork_seq, c.fork_branch, c.received_at, c.joined
			FROM commands c
			WHERE c.run_id = ?
			  AND (c.org_id = ? OR EXISTS (SELECT 1 FROM runs r WHERE r.id = c.run_id AND r.visibility = 'public'))
			ORDER BY c.started_at, c.seq`), runID, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c Command
			var trunc, red, joined int
			var exit, dur sql.NullInt64
			if err := rows.Scan(&c.ID, &c.Seq, &c.Command, &trunc, &red, &c.Cwd, &c.Shell, &c.Hostname, &exit, &c.StartedAt, &dur, &c.Note,
				&c.BranchID, &c.ParentBranch, &c.ForkKind, &c.ForkSeq, &c.ForkBranch, &c.ReceivedAt, &joined); err != nil {
				return err
			}
			c.Join = joined != 0
			c.RunID = runID
			c.Truncated = trunc != 0
			c.Redacted = red != 0
			if exit.Valid {
				n := int(exit.Int64)
				c.ExitCode = &n
			}
			if dur.Valid {
				n := int(dur.Int64)
				c.DurationMS = &n
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// AllowCommand spends one of the ten command slots this key has each second.
func (d *DB) AllowCommand(ctx context.Context, p Principal) (int, error) {
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	keyID := p.KeyID
	if keyID == "" {
		keyID = "user:" + p.UserID
	}
	now := time.Now().UTC().Unix()
	after, err := d.take(ctx, tx, p.OrgID, keyID, "cmd_sec", 1, CommandPerSecond, 1, now)
	if err != nil {
		return after, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return 0, nil
}

func (d *DB) BindShare(ctx context.Context, p Principal, runID, shareID, visibility string) error {
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var curDisc string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT discoverability FROM runs WHERE id = ? AND org_id = ?`), runID, p.OrgID).Scan(&curDisc)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	nextDisc := contract.ClampDiscoverability(visibility, curDisc)
	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE runs
		SET share_id = ?, visibility = ?, discoverability = ?
		WHERE id = ? AND org_id = ?`), shareID, visibility, nextDisc, runID, p.OrgID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (d *DB) MarkFinal(ctx context.Context, p Principal, runID string) error {
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET finalized = 1 WHERE id = ? AND org_id = ?`), runID, p.OrgID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// ReopenRun clears premature finalization state on an un-killed run when live
// mid-turn execution continues on the same run.
func (d *DB) ReopenRun(ctx context.Context, p Principal, runID string) error {
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET
			finalized = 0,
			manifest_synced = 0,
			finalized_at = '',
			outcome = '',
			outcome_detail = ''
		WHERE id = ? AND org_id = ? AND killed = 0`), runID, p.OrgID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// ListCandidateStaleRuns returns unfinalized runs in orgID created strictly
// before cutoffUnixNano whose latest recorded activity is also strictly before
// cutoffUnixNano. Callers inspect frame/command/heartbeat timestamps before finalizing.
func (d *DB) ListCandidateStaleRuns(ctx context.Context, orgID string, cutoffUnixNano int64, limit int) ([]RunMeta, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" || cutoffUnixNano <= 0 {
		return nil, nil
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + runBaseSelect + ` FROM runs
		WHERE runs.org_id = ? AND runs.finalized = 0
		  AND runs.created_unix > 0 AND runs.created_unix < ?
		  AND (
		    (runs.summary_synced = 1 AND runs.last_activity_unix < ?)
		    OR (runs.summary_synced = 0 AND COALESCE((
		      SELECT MAX(te.ts_unix + CAST(te.duration_ms AS BIGINT) * 1000000)
		      FROM trace_events te
		      WHERE te.org_id = runs.org_id AND te.run_id = runs.id
		    ), 0) < ?)
		  )
		ORDER BY runs.created_unix ASC, runs.id ASC LIMIT ?`
	return d.listRunsFast(ctx, orgID, q, orgID, cutoffUnixNano, cutoffUnixNano, cutoffUnixNano, limit)
}

// ListOrgsWithCandidateStaleRuns returns org IDs that currently have at least
// one unfinalized run older than cutoffUnixNano with no recent activity.
func (d *DB) ListOrgsWithCandidateStaleRuns(ctx context.Context, cutoffUnixNano int64, limit int) ([]string, error) {
	if cutoffUnixNano <= 0 {
		return nil, nil
	}
	if limit < 1 || limit > 200 {
		limit = 32
	}
	var out []string
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT runs.org_id FROM runs
			WHERE runs.finalized = 0
			  AND runs.created_unix > 0 AND runs.created_unix < ?
			  AND (
			    (runs.summary_synced = 1 AND runs.last_activity_unix < ?)
			    OR (runs.summary_synced = 0 AND COALESCE((
			      SELECT MAX(te.ts_unix + CAST(te.duration_ms AS BIGINT) * 1000000)
			      FROM trace_events te
			      WHERE te.org_id = runs.org_id AND te.run_id = runs.id
			    ), 0) < ?)
			  )
			LIMIT ?`), cutoffUnixNano, cutoffUnixNano, cutoffUnixNano, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var orgID string
			if err := rows.Scan(&orgID); err != nil {
				return err
			}
			if orgID != "" {
				out = append(out, orgID)
			}
		}
		return rows.Err()
	})
	return out, err
}

func (d *DB) GetRun(ctx context.Context, p Principal, id string) (RunMeta, error) {
	return d.scanRun(ctx, p.OrgID, d.rebind(`SELECT `+runSelect+` FROM runs WHERE id = ? AND (org_id = ? OR visibility = 'public')`), id, p.OrgID)
}

// OwnRun is the write check. Public visibility does not grant it.
func (d *DB) OwnRun(ctx context.Context, p Principal, id string) error {
	return d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		var one int
		err := qx.QueryRowContext(ctx, d.rebind(`SELECT 1 FROM runs WHERE id = ? AND org_id = ?`), id, p.OrgID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
}

func (d *DB) GetByShare(ctx context.Context, p Principal, shareID string) (RunMeta, error) {
	return d.scanRun(ctx, p.OrgID, d.rebind(`SELECT `+runSelect+` FROM runs WHERE share_id = ? AND (org_id = ? OR visibility = 'public')`), shareID, p.OrgID)
}

func (d *DB) scanRun(ctx context.Context, orgID, q string, args ...any) (RunMeta, error) {
	var run RunMeta
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		scanned, err := scanOne(qx.QueryRowContext(ctx, q, args...).Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		run = scanned
		return nil
	})
	return run, err
}

// StepFilter is the shared list for /app/steps and list_steps.
// Mine, Squad, Team, and Org narrow the caller's visible steps. Leaving all
// four false lists all steps discoverable to the caller.
type StepFilter struct {
	Source          string
	Cursor          string
	Limit           int
	MaxLimit        int
	Mine            bool
	Squad           bool
	Team            bool
	Org             bool
	Author          string
	Harness         string
	Model           string
	Hostname        string
	Visibility      string
	Discoverability string
	Status          string
	SortOrder       string
	Query           string
	SessionID       string
	// PromptsOnly matches Query against the run prompt and the user
	// prompts recorded by agent hooks, not every step text.
	PromptsOnly bool
	// IncludeEmpty keeps finalized runs that never recorded a frame.
	// The default list hides those empty cards.
	IncludeEmpty bool
	// HasScreenshots narrows the list to runs with at least one captured screenshot.
	HasScreenshots bool
	// HasErrors narrows the list to runs with at least one failed command or error trace event.
	HasErrors bool
	// Kind filters step types: "background" (only background tasks),
	// "prompts" (exclude background tasks), or "" (all steps).
	Kind string
}

const runSelect = `runs.id, runs.org_id, runs.owner_email, runs.name, runs.source, runs.visibility, runs.discoverability, runs.share_id, runs.screen_w, runs.screen_h, runs.created_at, runs.created_unix, runs.finalized, runs.correlation_id, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.latest_description ELSE COALESCE((SELECT fm.description FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.description <> '' ORDER BY fm.seq DESC LIMIT 1), '') END, runs.key_id, ` +
	`runs.prompt, runs.prompt_redacted, runs.prompt_truncated, runs.session_id, runs.previous_run_id, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.frame_count ELSE (SELECT COUNT(1) FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND fm.seq > 0) END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.command_count ELSE (SELECT COUNT(1) FROM commands cmd WHERE cmd.run_id = runs.id AND cmd.org_id = runs.org_id) END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.event_count ELSE (SELECT COUNT(1) FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id) END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.input_tokens ELSE CAST(COALESCE((SELECT SUM(te.input_tokens) FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id), 0) AS BIGINT) END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.output_tokens ELSE CAST(COALESCE((SELECT SUM(te.output_tokens) FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id), 0) AS BIGINT) END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.cache_read_tokens ELSE CAST(COALESCE((SELECT SUM(te.cache_read_tokens) FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id), 0) AS BIGINT) END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.total_tokens ELSE CAST(COALESCE((SELECT SUM(te.total_tokens) FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id), 0) AS BIGINT) END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.first_window_title ELSE COALESCE((SELECT fm.window_title FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND fm.window_title <> '' ORDER BY fm.seq LIMIT 1), '') END, ` +
	`CASE WHEN runs.summary_synced = 1 THEN runs.first_app ELSE COALESCE((SELECT fm.app FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND fm.app <> '' ORDER BY fm.seq LIMIT 1), '') END, ` +
	`runs.retention_days, runs.retention_forever, runs.is_background, runs.background_kind, ` +
	`CASE WHEN runs.hostname <> '' THEN runs.hostname WHEN runs.summary_synced = 1 THEN '' ELSE COALESCE((SELECT te.hostname FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id AND te.hostname <> '' ORDER BY te.ts_unix, te.id LIMIT 1), (SELECT fm.hostname FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND fm.hostname <> '' ORDER BY fm.seq LIMIT 1), (SELECT cmd.hostname FROM commands cmd WHERE cmd.run_id = runs.id AND cmd.org_id = runs.org_id AND cmd.hostname <> '' ORDER BY cmd.seq LIMIT 1), '') END, ` +
	`runs.conversation_id, runs.session_title, runs.agent_name, runs.agent_role, runs.killed, runs.git_repo, runs.git_branch, runs.workspace, ` +
	`runs.summary_synced, runs.screenshot_count, runs.failed_command_count, runs.substantive_event_count, runs.empty_heartbeat_count, runs.tool_error_count, runs.other_error_count, runs.primary_harness, runs.primary_model, runs.min_span_unix, runs.max_span_unix, runs.last_activity_unix, runs.usage_summary, ` +
	`runs.manifest_synced, runs.finalized_at, runs.outcome, runs.outcome_detail, runs.min_frame_ts, runs.max_frame_ts, runs.preview_seq, runs.preview_branch, runs.preview_trigger, runs.preview_app, runs.preview_window, runs.preview_has_thumb, runs.preview_ready, runs.media_purged_at`

func (d *DB) ListRuns(ctx context.Context, p Principal, source, cursor string, limit int) ([]RunMeta, error) {
	return d.ListSteps(ctx, p, StepFilter{Source: source, Cursor: cursor, Limit: limit})
}

func (d *DB) ListSteps(ctx context.Context, p Principal, f StepFilter) ([]RunMeta, error) {
	maxLim := 50
	if f.MaxLimit > maxLim && f.MaxLimit <= 2000 {
		maxLim = f.MaxLimit
	}
	if f.Limit < 1 || f.Limit > maxLim {
		f.Limit = 50
	}
	q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ?`
	args := []any{p.OrgID}
	clause, cargs := visibleSteps(p, f)
	q += ` AND ` + clause
	args = append(args, cargs...)
	if f.Source != "" {
		q += ` AND runs.source = ?`
		args = append(args, f.Source)
	}
	if author := strings.ToLower(strings.TrimSpace(f.Author)); author != "" {
		q += ` AND lower(runs.owner_email) = ?`
		args = append(args, author)
	}
	if vis := strings.ToLower(strings.TrimSpace(f.Visibility)); vis != "" {
		q += ` AND lower(runs.visibility) = ?`
		args = append(args, vis)
	}
	if disc := strings.ToLower(strings.TrimSpace(f.Discoverability)); disc != "" {
		q += ` AND lower(runs.discoverability) = ?`
		args = append(args, disc)
	}
	switch strings.ToLower(strings.TrimSpace(f.Status)) {
	case contract.StepStatusRunning:
		q += ` AND runs.finalized = 0`
	case contract.StepStatusCompleted, contract.StepStatusError, contract.StepStatusQuotaExceeded, contract.StepStatusStoppedByUser:
		q += ` AND runs.finalized = 1`
	}
	if harness := strings.ToLower(strings.TrimSpace(f.Harness)); harness != "" {
		q += ` AND (lower(runs.primary_harness) = ? OR ((runs.summary_synced = 0 OR lower(runs.usage_summary) LIKE ? ESCAPE '\') AND EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND lower(trim(te.harness)) = ?)))`
		args = append(args, harness, likePattern(harness), harness)
	}
	if model := strings.ToLower(strings.TrimSpace(f.Model)); model != "" {
		q += ` AND (lower(runs.primary_model) = ? OR ((runs.summary_synced = 0 OR lower(runs.usage_summary) LIKE ? ESCAPE '\') AND EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND lower(trim(te.model)) = ?)))`
		args = append(args, model, likePattern(model), model)
	}
	if hostname := strings.ToLower(strings.TrimSpace(f.Hostname)); hostname != "" {
		q += ` AND (lower(trim(runs.hostname)) = ? OR (runs.hostname = '' AND runs.summary_synced = 0 AND (EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND lower(trim(te.hostname)) = ?) OR EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.org_id = runs.org_id AND fm.run_id = runs.id AND lower(trim(fm.hostname)) = ?) OR EXISTS (SELECT 1 FROM commands cmd WHERE cmd.org_id = runs.org_id AND cmd.run_id = runs.id AND lower(trim(cmd.hostname)) = ?))))`
		args = append(args, hostname, hostname, hostname, hostname)
	}
	if f.HasScreenshots {
		q += ` AND ((runs.summary_synced = 1 AND runs.screenshot_count > 0) OR (runs.summary_synced = 0 AND EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.org_id = runs.org_id AND fm.run_id = runs.id AND fm.seq > 0 AND NOT (fm.branch_id = '' AND fm.seq > ? AND fm.app = 'Artifact'))))`
		args = append(args, contract.ArtifactSeqBase)
	}
	if f.HasErrors {
		q += ` AND ((runs.summary_synced = 1 AND (runs.failed_command_count > 0 OR runs.tool_error_count > 0 OR runs.other_error_count > 0 OR runs.outcome = 'error')) OR (runs.summary_synced = 0 AND (EXISTS (SELECT 1 FROM commands cmd WHERE cmd.org_id = runs.org_id AND cmd.run_id = runs.id AND cmd.exit_code IS NOT NULL AND cmd.exit_code <> 0) OR EXISTS (SELECT 1 FROM trace_events te WHERE te.org_id = runs.org_id AND te.run_id = runs.id AND (lower(te.status) LIKE '%err%' OR lower(te.status) LIKE '%fail%' OR lower(te.status) LIKE '%deny%' OR lower(te.status) LIKE '%denied%' OR lower(trim(te.status)) IN ('max_invocations', 'max_forced_invocations'))))))`
	}
	if sq, ok := parseStepQuery(f.Query); ok {
		clause, qargs := d.stepMatch(sq, f.PromptsOnly)
		q += ` AND ` + clause
		args = append(args, qargs...)
	}
	if session := strings.TrimSpace(f.SessionID); session != "" {
		q += ` AND runs.session_id = ?`
		args = append(args, session)
	}
	switch strings.ToLower(strings.TrimSpace(f.Kind)) {
	case "background":
		q += ` AND runs.is_background = 1`
	case "prompts", "foreground":
		q += ` AND runs.is_background = 0`
	}
	if !f.IncludeEmpty {
		q += ` AND (runs.finalized = 0 OR (runs.summary_synced = 1 AND (runs.frame_count > 0 OR runs.command_count > 0 OR runs.event_count > 0 OR runs.latest_description <> '')) OR (runs.summary_synced = 0 AND (EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id) OR EXISTS (SELECT 1 FROM commands cmd WHERE cmd.run_id = runs.id AND cmd.org_id = runs.org_id) OR EXISTS (SELECT 1 FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id))))`
	}
	createdAsc := strings.EqualFold(strings.TrimSpace(f.SortOrder), "created_asc")
	if f.Cursor != "" {
		created, id, ok := strings.Cut(f.Cursor, "\t")
		unix, nerr := strconv.ParseInt(created, 10, 64)
		if !ok || nerr != nil || id == "" {
			return nil, ErrNotFound
		}
		if createdAsc {
			q += ` AND (runs.created_unix > ? OR (runs.created_unix = ? AND runs.id > ?))`
		} else {
			q += ` AND (runs.created_unix < ? OR (runs.created_unix = ? AND runs.id < ?))`
		}
		args = append(args, unix, unix, id)
	}
	if createdAsc {
		q += ` ORDER BY runs.created_unix ASC, runs.id ASC LIMIT ?`
	} else {
		q += ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	}
	args = append(args, f.Limit)
	return d.listRunsFast(ctx, p.OrgID, q, args...)
}

const liveRunsVisibilitySQL = `(
		lower(runs.owner_email) = ?
		OR (
			runs.visibility = 'squad'
			AND EXISTS (
				SELECT 1 FROM squad_members sm1
				JOIN squad_members sm2 ON sm1.org_id = sm2.org_id AND sm1.squad_id = sm2.squad_id
				WHERE sm1.org_id = runs.org_id
				  AND lower(sm1.email) = lower(runs.owner_email)
				  AND lower(sm2.email) = ?
			)
		)
		OR (
			runs.visibility = 'team'
			AND EXISTS (
				SELECT 1 FROM team_members tm1
				JOIN team_members tm2 ON tm1.org_id = tm2.org_id AND tm1.team_id = tm2.team_id
				WHERE tm1.org_id = runs.org_id
				  AND lower(tm1.email) = lower(runs.owner_email)
				  AND lower(tm2.email) = ?
			)
		)
	)`

// ListLiveRuns returns runs eligible for the live widgets: all runs owned by
// the caller (regardless of visibility), squad runs from the caller's squads,
// and team runs from the caller's teams. Other members' org-wide and public
// runs never appear in live widgets.
func (d *DB) ListLiveRuns(ctx context.Context, p Principal, limit int) ([]RunMeta, error) {
	if limit < 1 || limit > 100 {
		limit = 24
	}
	me := strings.ToLower(strings.TrimSpace(p.Email))
	q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ? AND ` + liveRunsVisibilitySQL + ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	return d.listRunsFast(ctx, p.OrgID, q, p.OrgID, me, me, me, limit)
}

// ListLiveSessionRuns returns live-eligible runs belonging to any of sessionIDs,
// ordered newest first, so active sessions retain their earlier completed turns.
func (d *DB) ListLiveSessionRuns(ctx context.Context, p Principal, sessionIDs []string, limit int) ([]RunMeta, error) {
	if len(sessionIDs) == 0 {
		return nil, nil
	}
	if limit < 1 || limit > 100 {
		limit = 48
	}
	seen := make(map[string]bool, len(sessionIDs))
	cleanIDs := make([]string, 0, len(sessionIDs))
	for _, raw := range sessionIDs {
		s := strings.TrimSpace(raw)
		if s == "" || strings.HasPrefix(s, "run:") || seen[s] {
			continue
		}
		seen[s] = true
		cleanIDs = append(cleanIDs, s)
		if len(cleanIDs) >= 16 {
			break
		}
	}
	if len(cleanIDs) == 0 {
		return nil, nil
	}
	me := strings.ToLower(strings.TrimSpace(p.Email))
	placeholders := strings.Repeat("?,", len(cleanIDs))
	placeholders = placeholders[:len(placeholders)-1]
	q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ? AND runs.session_id IN (` + placeholders + `) AND ` + liveRunsVisibilitySQL + ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	args := make([]any, 0, 1+len(cleanIDs)+3+1)
	args = append(args, p.OrgID)
	for _, s := range cleanIDs {
		args = append(args, s)
	}
	args = append(args, me, me, me, limit)
	return d.listRunsFast(ctx, p.OrgID, q, args...)
}

// visibleSteps is the list and search predicate.
// The default is the caller's own steps, plus steps marked discoverable at
// squad, team, or org level that the caller is permitted to view. Another
// person's hidden or private step is never included.
func visibleSteps(p Principal, f StepFilter) (string, []any) {
	me := strings.ToLower(strings.TrimSpace(p.Email))
	const sharedSquad = `(lower(runs.owner_email) = ? OR EXISTS (SELECT 1 FROM squad_members sm1 JOIN squad_members sm2 ON sm1.org_id = sm2.org_id AND sm1.squad_id = sm2.squad_id WHERE sm1.org_id = runs.org_id AND lower(sm1.email) = lower(runs.owner_email) AND lower(sm2.email) = ?))`
	const sharedTeam = `(lower(runs.owner_email) = ? OR EXISTS (SELECT 1 FROM team_members tm1 JOIN team_members tm2 ON tm1.org_id = tm2.org_id AND tm1.team_id = tm2.team_id WHERE tm1.org_id = runs.org_id AND lower(tm1.email) = lower(runs.owner_email) AND lower(tm2.email) = ?))`
	const squadDisc = `runs.discoverability = 'squad' AND runs.visibility IN ('squad', 'team', 'org', 'public') AND ` + sharedSquad
	const teamDisc = `runs.discoverability = 'team' AND runs.visibility IN ('team', 'org', 'public') AND ` + sharedTeam
	const orgDisc = `runs.discoverability = 'org' AND runs.visibility IN ('org', 'public')`

	switch {
	case f.Mine && f.Squad:
		return `lower(runs.owner_email) = ? AND runs.discoverability = 'squad' AND runs.visibility IN ('squad', 'team', 'org', 'public')`, []any{me}
	case f.Mine && f.Team:
		return `lower(runs.owner_email) = ? AND runs.discoverability = 'team' AND runs.visibility IN ('team', 'org', 'public')`, []any{me}
	case f.Mine && f.Org:
		return `lower(runs.owner_email) = ? AND ` + orgDisc, []any{me}
	case f.Mine:
		return `lower(runs.owner_email) = ?`, []any{me}
	case f.Squad:
		return squadDisc, []any{me, me}
	case f.Team:
		return teamDisc, []any{me, me}
	case f.Org:
		return orgDisc, nil
	default:
		return `(lower(runs.owner_email) = ? OR (` + orgDisc + `) OR (` + teamDisc + `) OR (` + squadDisc + `))`, []any{me, me, me, me, me}
	}
}

func cleanQuery(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if runes := []rune(s); len(runes) > 200 {
		s = string(runes[:200])
	}
	return s
}

// SearchRuns matches every searchable step text (see search.go) and narrows
// by app, URL, or window title. It uses the same visibility predicate as
// ListSteps and does not scan pixels.
func (d *DB) SearchRuns(ctx context.Context, p Principal, query, app, url, window string, limit int) ([]RunMeta, error) {
	if limit < 1 || limit > 50 {
		limit = 50
	}
	q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ?`
	args := []any{p.OrgID}
	clause, cargs := visibleSteps(p, StepFilter{})
	q += ` AND ` + clause
	args = append(args, cargs...)
	if sq, ok := parseStepQuery(query); ok {
		clause, qargs := d.stepMatch(sq, false)
		q += ` AND ` + clause
		args = append(args, qargs...)
	}
	if url != "" || window != "" {
		// One frame has to satisfy every frame filter, as before.
		frame := `EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id`
		if app != "" {
			frame += ` AND (lower(runs.source) LIKE ? ESCAPE '\' OR lower(fm.app) LIKE ? ESCAPE '\')`
			args = append(args, likePattern(app), likePattern(app))
		}
		if url != "" {
			frame += ` AND lower(fm.url) LIKE ? ESCAPE '\'`
			args = append(args, likePattern(url))
		}
		if window != "" {
			frame += ` AND lower(fm.window_title) LIKE ? ESCAPE '\'`
			args = append(args, likePattern(window))
		}
		q += ` AND ` + frame + `)`
	} else if app != "" {
		q += ` AND (lower(runs.source) LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND lower(fm.app) LIKE ? ESCAPE '\'))`
		args = append(args, likePattern(app), likePattern(app))
	}
	q += ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	args = append(args, limit)
	return d.listRunsFast(ctx, p.OrgID, q, args...)
}

func likePattern(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return "%" + s + "%"
}

// FrameIndexInput carries metadata for one frame being indexed into frame_meta.
type FrameIndexInput struct {
	Seq         int
	App         string
	URL         string
	WindowTitle string
	Description string
	NoteOrigin  string
	Branch      string
	Hostname    string
}

// IndexFrames upserts a batch of frames for one run in a single transaction and
// updates frame summary columns once at the end of the batch.
func (d *DB) IndexFrames(ctx context.Context, p Principal, runID string, items []FrameIndexInput, skipOwnCheck bool) error {
	if len(items) == 0 {
		return nil
	}
	if !skipOwnCheck {
		if err := d.OwnRun(ctx, p, runID); err != nil {
			return err
		}
	}
	redactPII := d.OrgRedactPII(ctx, p.OrgID)
	type preppedFrame struct {
		seq    int
		app    string
		url    string
		window string
		desc   string
		source string
		origin string
		branch string
		host   string
	}
	prepped := make([]preppedFrame, len(items))
	firstHost := ""
	for i, it := range items {
		host := contract.CleanHostname(it.Hostname)
		if firstHost == "" && host != "" {
			firstHost = host
		}
		desc := contract.CleanAgentNotePII(it.Description, redactPII)
		source := ""
		origin := ""
		if desc != "" {
			source = "agent"
			origin = contract.CleanOrigin(it.NoteOrigin)
		}
		prepped[i] = preppedFrame{
			seq:    it.Seq,
			app:    it.App,
			url:    it.URL,
			window: it.WindowTitle,
			desc:   desc,
			source: source,
			origin: origin,
			branch: it.Branch,
			host:   host,
		}
	}
	return d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		var runTitle string
		_ = qx.QueryRowContext(ctx, d.rebind(`SELECT name FROM runs WHERE id = ? AND org_id = ?`), runID, p.OrgID).Scan(&runTitle)
		stmt := d.rebind(`
			INSERT INTO frame_meta (run_id, org_id, branch_id, seq, app, url, window_title, description, description_source, note_origin, title, hostname)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(run_id, branch_id, seq) DO UPDATE SET
				app = excluded.app,
				url = excluded.url,
				window_title = excluded.window_title,
				title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE frame_meta.title END,
				hostname = CASE WHEN excluded.hostname <> '' THEN excluded.hostname ELSE frame_meta.hostname END,
				description = CASE WHEN excluded.description <> '' THEN excluded.description ELSE frame_meta.description END,
				description_source = CASE WHEN excluded.description <> '' THEN excluded.description_source ELSE frame_meta.description_source END,
				note_origin = CASE WHEN excluded.description <> '' THEN excluded.note_origin ELSE frame_meta.note_origin END`)
		for _, pf := range prepped {
			if _, err := qx.ExecContext(ctx, stmt, runID, p.OrgID, pf.branch, pf.seq, pf.app, pf.url, pf.window, pf.desc, pf.source, pf.origin, runTitle, pf.host); err != nil {
				return err
			}
		}
		if firstHost != "" {
			_, _ = qx.ExecContext(ctx, d.rebind(`UPDATE runs SET hostname = ? WHERE id = ? AND org_id = ? AND hostname = ''`), firstHost, runID, p.OrgID)
		}
		return d.syncFrameSummaryTx(ctx, qx, p.OrgID, runID)
	})
}

func (d *DB) IndexFrame(ctx context.Context, p Principal, runID string, seq int, app, url, window, description, origin, branch string, hostnames ...string) error {
	host := ""
	if len(hostnames) > 0 {
		host = hostnames[0]
	}
	return d.IndexFrames(ctx, p, runID, []FrameIndexInput{{
		Seq:         seq,
		App:         app,
		URL:         url,
		WindowTitle: window,
		Description: description,
		NoteOrigin:  origin,
		Branch:      branch,
		Hostname:    host,
	}}, false)
}

// FrameNote is an agent-supplied description stored on one frame.
type FrameNote struct {
	Seq         int
	Description string
	Source      string
	Origin      string
}

// AnnotateFrame stores an agent note. seq 0 uses the latest frame, or stores a
// run-level note (seq 0) when the run has no frames yet.
// The run must belong to the principal's org. Public visibility is not enough.
func (d *DB) AnnotateFrame(ctx context.Context, p Principal, runID string, seq int, text, origin string) (int, error) {
	if seq < 0 {
		return 0, ErrPastFrame
	}
	redactPII := d.OrgRedactPII(ctx, p.OrgID)
	text = contract.CleanAgentNotePII(text, redactPII)
	if text == "" {
		return 0, ErrNotFound
	}
	origin = contract.CleanOrigin(origin)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var vis string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT visibility FROM runs WHERE id = ? AND org_id = ?`), runID, p.OrgID).Scan(&vis)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	_ = vis
	var maxSeq int
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COALESCE(MAX(seq), 0) FROM frame_meta WHERE run_id = ? AND org_id = ? AND branch_id = '' AND seq > 0`), runID, p.OrgID).Scan(&maxSeq); err != nil {
		return 0, err
	}
	if seq == 0 && maxSeq > 0 {
		seq = maxSeq
	}
	if seq > maxSeq {
		return 0, ErrPastFrame
	}
	// Append in one statement so concurrent notes cannot overwrite each other.
	// The cap is checked in the same statement. Each note keeps its own origin.
	lengthFn := "length"
	if d.postgres {
		lengthFn = "char_length"
	}
	res, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO frame_meta (run_id, org_id, branch_id, seq, description, description_source, note_origin, title)
		VALUES (?, ?, '', ?, ?, 'agent', ?, COALESCE((SELECT name FROM runs WHERE id = ?), ''))
		ON CONFLICT(run_id, branch_id, seq) DO UPDATE SET
			description = CASE WHEN coalesce(frame_meta.description, '') = '' THEN excluded.description
				ELSE frame_meta.description || ? || excluded.description END,
			note_origin = CASE WHEN coalesce(frame_meta.note_origin, '') = '' THEN excluded.note_origin
				ELSE frame_meta.note_origin || ? || excluded.note_origin END,
			description_source = 'agent',
			title = CASE WHEN frame_meta.title = '' THEN excluded.title ELSE frame_meta.title END
		WHERE `+lengthFn+`(CASE WHEN coalesce(frame_meta.description, '') = '' THEN excluded.description
			ELSE frame_meta.description || ? || excluded.description END) <= ?`),
		runID, p.OrgID, seq, text, origin, runID, "\n", "\n", "\n", MaxFrameNoteRunes)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return 0, ErrNoteFull
	}
	_, _ = tx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET latest_description = COALESCE((
			SELECT fm.description FROM frame_meta fm
			WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id AND fm.description <> ''
			ORDER BY fm.seq DESC LIMIT 1
		), '')
		WHERE id = ? AND org_id = ?`), runID, p.OrgID)
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return seq, nil
}

func (d *DB) FrameNotes(ctx context.Context, orgID, runID string) (map[int]FrameNote, error) {
	out := map[int]FrameNote{}
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT seq, description, description_source, note_origin
			FROM frame_meta WHERE run_id = ? AND description <> ''`), runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n FrameNote
			if err := rows.Scan(&n.Seq, &n.Description, &n.Source, &n.Origin); err != nil {
				return err
			}
			out[n.Seq] = n
		}
		return rows.Err()
	})
	return out, err
}

// SetDiscoverability sets hidden, squad, team, or org. Non-hidden values are
// rejected unless visibility is at least as wide.
func (d *DB) SetDiscoverability(ctx context.Context, p Principal, runID, disc string) error {
	if !contract.ValidDiscoverability(disc) {
		return ErrScope
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var vis string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT visibility FROM runs WHERE id = ? AND org_id = ?`), runID, p.OrgID).Scan(&vis)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !contract.VisibilityAllowsDiscoverability(vis, disc) {
		return ErrScope
	}
	res, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET discoverability = ? WHERE id = ? AND org_id = ?`), disc, runID, p.OrgID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// SetStepAccess updates visibility and discoverability together. An invalid
// pair returns ErrScope and writes nothing. Lowering visibility clamps
// discoverability down when the caller did not explicitly set discoverability.
func (d *DB) SetStepAccess(ctx context.Context, p Principal, runID, visibility, discoverability string, setVis, setDisc bool) (RunMeta, error) {
	var zero RunMeta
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
	var curVis, curDisc string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT visibility, discoverability FROM runs WHERE id = ? AND org_id = ?`), runID, p.OrgID).Scan(&curVis, &curDisc)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrNotFound
	}
	if err != nil {
		return zero, err
	}
	nextVis, nextDisc := curVis, curDisc
	if setVis {
		nextVis = visibility
	}
	if setDisc {
		nextDisc = discoverability
	}
	if !setDisc {
		nextDisc = contract.ClampDiscoverability(nextVis, nextDisc)
	}
	if !contract.VisibilityAllowsDiscoverability(nextVis, nextDisc) {
		return zero, ErrScope
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET visibility = ?, discoverability = ? WHERE id = ? AND org_id = ?`), nextVis, nextDisc, runID, p.OrgID); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	updated, err := d.GetRun(ctx, p, runID)
	if err != nil {
		return zero, err
	}
	d.SyncLastLookFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncShipLogFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncLoreFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncStrideFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncDebtRadarFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncPolygraphFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncAuditFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncSchemaWatchFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncTestForgeFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncTechRadarFromSessionRuns(ctx, p.OrgID, EffectiveSessionID(updated))
	d.SyncMemoryFromRun(ctx, p.OrgID, runID, updated.Visibility, updated.Discoverability)
	return updated, nil
}

func (d *DB) listRuns(ctx context.Context, orgID, q string, args ...any) ([]RunMeta, error) {
	var out []RunMeta
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			run, err := scanOne(rows.Scan)
			if err != nil {
				return err
			}
			out = append(out, run)
		}
		return rows.Err()
	})
	return out, err
}

func scanOne(scan func(dest ...any) error) (RunMeta, error) {
	var run RunMeta
	var fin, redacted, truncated, retForever, isBg, killed int
	var sumSynced, manSynced, pvHasThumb, pvReady int
	var retDays sql.NullInt64
	err := scan(
		&run.ID, &run.OrgID, &run.OwnerEmail, &run.Name, &run.Source, &run.Visibility, &run.Discoverability, &run.ShareID,
		&run.ScreenW, &run.ScreenH, &run.CreatedAt, &run.CreatedUnix, &fin, &run.CorrelationID, &run.Description, &run.KeyID,
		&run.Prompt, &redacted, &truncated, &run.SessionID, &run.PreviousRunID,
		&run.FrameCount, &run.CommandCount, &run.EventCount,
		&run.InputTokens, &run.OutputTokens, &run.CacheReadTokens, &run.TotalTokens,
		&run.WindowTitle, &run.App, &retDays, &retForever, &isBg, &run.BackgroundKind, &run.Hostname,
		&run.ConversationID, &run.SessionTitle, &run.AgentName, &run.AgentRole, &killed, &run.GitRepo, &run.GitBranch, &run.Workspace,
		&sumSynced, &run.ScreenshotCount, &run.FailedCommandCount, &run.SubstantiveEvents, &run.EmptyHeartbeats,
		&run.ToolErrorCount, &run.OtherErrorCount, &run.Harness, &run.Model,
		&run.MinSpanUnix, &run.MaxSpanUnix, &run.LastActivityUnix, &run.UsageSummaryJSON,
		&manSynced, &run.FinalizedAt, &run.Outcome, &run.OutcomeDetail, &run.MinFrameTS, &run.MaxFrameTS,
		&run.PreviewSeq, &run.PreviewBranch, &run.PreviewTrigger, &run.PreviewApp, &run.PreviewWindow, &pvHasThumb, &pvReady, &run.MediaPurgedAt,
	)
	run.Finalized = fin != 0
	run.PromptRedacted = redacted != 0
	run.PromptTruncated = truncated != 0
	run.RetentionForever = retForever != 0
	run.IsBackground = isBg != 0
	run.Killed = killed != 0
	run.SummarySynced = sumSynced != 0
	run.ManifestSynced = manSynced != 0
	run.PreviewHasThumb = pvHasThumb != 0
	run.PreviewReady = pvReady != 0
	run.ErrorCount = run.FailedCommandCount + run.ToolErrorCount + run.OtherErrorCount
	if retDays.Valid && !run.RetentionForever {
		n := int(retDays.Int64)
		run.RetentionDays = &n
	}
	return run, err
}

func (d *DB) CountRunsSince(ctx context.Context, orgID, since string) (int, error) {
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM runs WHERE org_id = ? AND created_at >= ?`), orgID, since).Scan(&n)
	})
	return n, err
}

func (d *DB) SetOrgName(ctx context.Context, orgID, name string) error {
	return d.execOrg(ctx, orgID, `UPDATE orgs SET name = ? WHERE id = ?`, name, orgID)
}

func (d *DB) SetPlan(ctx context.Context, orgID, plan, status, customer, sub string) error {
	prev, err := d.Org(ctx, orgID)
	if err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(plan), "enterprise_custom") {
		plan = "enterprise"
	}
	next := prev
	next.Plan = plan
	next.PlanStatus = status
	grace := prev.DowngradedAt
	switch {
	case prev.Paid() && !next.Paid():
		grace = time.Now().UTC().Format(time.RFC3339Nano)
	case !prev.Paid() && next.Paid():
		grace = ""
	}
	prevSeats := prev.PlanSeatLimit()
	nextSeats := next.PlanSeatLimit()
	seatDowngrade := nextSeats > 0 && (prevSeats == 0 || nextSeats < prevSeats)

	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if seatDowngrade && nextSeats <= 1 {
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET plan = ?, plan_status = ?, stripe_customer = ?, stripe_sub = ?, retention_downgraded_at = ?, auto_enable_domain = 0 WHERE id = ?`), plan, status, customer, sub, grace, orgID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET plan = ?, plan_status = ?, stripe_customer = ?, stripe_sub = ?, retention_downgraded_at = ? WHERE id = ?`), plan, status, customer, sub, grace, orgID); err != nil {
			return err
		}
	}
	if seatDowngrade {
		if err := d.trimEnabledSeatsTx(ctx, tx, orgID, nextSeats); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.bumpOrgWriteSeq()
	if seatDowngrade {
		d.keyCache.invalidateByOrg(orgID)
		d.notifyKeyInvalidation(orgID, "", "")
	}
	return nil
}

func (d *DB) Org(ctx context.Context, id string) (Org, error) {
	var o Org
	err := d.queryOrg(ctx, id, func(qx sqlExec) error {
		var days sql.NullInt64
		var confirmed, autoEnable, onboarded, redactPII, apiKeysDisabled, launchesDisabled int
		err := qx.QueryRowContext(ctx, d.rebind(`SELECT id, name, owner_email, plan, plan_status, stripe_customer, stripe_sub, retention_days, retention_confirmed, retention_downgraded_at, default_visibility, primary_domain, auto_enable_domain, onboarding_completed, redact_pii, ai_credits_month, ai_credits_used, ai_credits_extra, auto_lastlook_count, enterprise_seats, enterprise_runs_per_month, enterprise_ai_credits, api_keys_disabled, launches_disabled FROM orgs WHERE id = ?`), id).
			Scan(&o.ID, &o.Name, &o.OwnerEmail, &o.Plan, &o.PlanStatus, &o.StripeCustomer, &o.StripeSub, &days, &confirmed, &o.DowngradedAt, &o.DefaultVisibility, &o.PrimaryDomain, &autoEnable, &onboarded, &redactPII, &o.AICreditsMonth, &o.AICreditsUsed, &o.AICreditsExtra, &o.AutoLastLookCount, &o.EnterpriseSeats, &o.EnterpriseRunsPerMonth, &o.EnterpriseAICredits, &apiKeysDisabled, &launchesDisabled)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if days.Valid {
			n := int(days.Int64)
			o.RetentionDays = &n
		}
		o.RetentionConfirmed = confirmed != 0
		o.AutoEnableDomain = autoEnable != 0
		o.OnboardingCompleted = onboarded != 0
		o.RedactPII = redactPII != 0
		o.RedactPIISet = true
		o.APIKeysDisabled = apiKeysDisabled != 0
		o.LaunchesDisabled = launchesDisabled != 0
		d.applySelfHost(&o)
		return nil
	})
	return o, err
}

// OrgAPIKeysDisabled reports whether static API keys are disabled for orgID
// (requiring OAuth 2.1 authentication instead).
func (d *DB) OrgAPIKeysDisabled(ctx context.Context, orgID string) bool {
	if d == nil || strings.TrimSpace(orgID) == "" {
		return false
	}
	o, err := d.Org(ctx, orgID)
	if err != nil {
		return false
	}
	return o.APIKeysDisabled
}

// SetAPIKeysDisabled toggles whether static st_ API keys are disabled for the organization.
func (d *DB) SetAPIKeysDisabled(ctx context.Context, p Principal, disabled bool) error {
	if err := d.execOrg(ctx, p.OrgID, `UPDATE orgs SET api_keys_disabled = ? WHERE id = ?`, boolInt(disabled), p.OrgID); err != nil {
		return err
	}
	d.keyCache.invalidateByOrg(p.OrgID)
	d.notifyKeyInvalidation(p.OrgID, "", "")
	outcome := "allowed"
	if disabled {
		outcome = "disabled"
	}
	return d.Audit(ctx, p, "set_api_keys_disabled", "", outcome, 0)
}

// OrgLaunchesDisabled reports whether remote session launches are disabled for orgID.
func (d *DB) OrgLaunchesDisabled(ctx context.Context, orgID string) bool {
	if d == nil || strings.TrimSpace(orgID) == "" {
		return false
	}
	o, err := d.Org(ctx, orgID)
	if err != nil {
		return false
	}
	return o.LaunchesDisabled
}

// SetLaunchesDisabled toggles whether remote CLI session launches are disabled for the organization.
func (d *DB) SetLaunchesDisabled(ctx context.Context, p Principal, disabled bool) error {
	if err := d.execOrg(ctx, p.OrgID, `UPDATE orgs SET launches_disabled = ? WHERE id = ?`, boolInt(disabled), p.OrgID); err != nil {
		return err
	}
	outcome := "allowed"
	if disabled {
		outcome = "disabled"
	}
	return d.Audit(ctx, p, "set_launches_disabled", "", outcome, 0)
}

// OrgRedactPII reports whether PII redaction is enabled for orgID (true by default).
func (d *DB) OrgRedactPII(ctx context.Context, orgID string) bool {
	if d == nil || strings.TrimSpace(orgID) == "" {
		return true
	}
	o, err := d.Org(ctx, orgID)
	if err != nil {
		return true
	}
	return o.EffectiveRedactPII()
}

// SetRedactPII stores the org's PII redaction setting for newly captured text.
func (d *DB) SetRedactPII(ctx context.Context, p Principal, redactPII bool) error {
	if err := d.execOrg(ctx, p.OrgID, `UPDATE orgs SET redact_pii = ? WHERE id = ?`, boolInt(redactPII), p.OrgID); err != nil {
		return err
	}
	outcome := "off"
	if redactPII {
		outcome = "on"
	}
	return d.Audit(ctx, p, "set_redact_pii", "", outcome, 0)
}

// SetDefaultVisibility stores the org's default visibility for new runs.
func (d *DB) SetDefaultVisibility(ctx context.Context, p Principal, vis string) error {
	if vis != "private" && vis != "squad" && vis != "team" && vis != "org" {
		return ErrDefaultVisibility
	}
	if err := d.execOrg(ctx, p.OrgID, `UPDATE orgs SET default_visibility = ? WHERE id = ?`, vis, p.OrgID); err != nil {
		return err
	}
	return d.Audit(ctx, p, "set_default_visibility", "", vis, 0)
}

func (d *DB) SeenEvent(ctx context.Context, id string) (bool, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM stripe_events WHERE id = ?`), id).Scan(&n)
	return n > 0, err
}

func (d *DB) MarkEvent(ctx context.Context, id string) error {
	_, err := d.sql.ExecContext(ctx, d.rebind(`INSERT INTO stripe_events (id, seen_at) VALUES (?, ?) ON CONFLICT(id) DO NOTHING`), id, time.Now().UTC().Format(time.RFC3339))
	return err
}

// Allow consumes requestCost requests and imageBytes against shared token buckets.
// Buckets refill continuously. They are stored in Postgres so every instance sees them.
// A zero limit means that bucket is not enforced. On limit, retryAfter is the
// number of seconds until the bucket can cover the cost.
func (d *DB) Allow(ctx context.Context, p Principal, requestCost, imageBytes, keyRPM, orgRPM, dailyBytes int) (retryAfter int, err error) {
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	keyID := p.KeyID
	if keyID == "" {
		keyID = "user:" + p.UserID
	}
	now := time.Now().UTC().Unix()
	if requestCost > 0 {
		if after, err := d.take(ctx, tx, p.OrgID, keyID, "rpm_key", requestCost, keyRPM, 60, now); err != nil {
			return after, err
		}
		if after, err := d.take(ctx, tx, p.OrgID, "*", "rpm_org", requestCost, orgRPM, 60, now); err != nil {
			return after, err
		}
	}
	if imageBytes > 0 {
		if after, err := d.take(ctx, tx, p.OrgID, keyID, "bytes_key", imageBytes, dailyBytes, 86400, now); err != nil {
			return after, err
		}
		if after, err := d.take(ctx, tx, p.OrgID, "*", "bytes_org", imageBytes, dailyBytes, 86400, now); err != nil {
			return after, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return 0, nil
}

// take refills a token bucket and spends cost. amount is the remaining tokens.
// The previous fixed-window upsert (`amount = amount + excluded.amount`) is not
// used: on Postgres that expression is ambiguous.
func (d *DB) take(ctx context.Context, tx *sql.Tx, orgID, keyID, meter string, cost, capacity int, period, now int64) (int, error) {
	if capacity <= 0 || cost <= 0 {
		return 0, nil
	}
	if cost > capacity {
		return int(period), ErrLimited
	}
	q := `SELECT amount, window_unix FROM meters WHERE org_id = ? AND key_id = ? AND meter = ?`
	if d.postgres {
		q += ` FOR UPDATE`
	}
	var amount int
	var updated int64
	err := tx.QueryRowContext(ctx, d.rebind(q), orgID, keyID, meter).Scan(&amount, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		res, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO meters (org_id, key_id, meter, window_unix, amount) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(org_id, key_id, meter) DO NOTHING`),
			orgID, keyID, meter, now, capacity-cost)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		if n == 1 {
			return d.recordUsage(ctx, tx, orgID, keyID, meter, cost)
		}
		err = tx.QueryRowContext(ctx, d.rebind(q), orgID, keyID, meter).Scan(&amount, &updated)
		if err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	refilled := refill(amount, updated, now, capacity, period)
	if refilled < cost {
		need := int64(cost - refilled)
		retry := int((need*period + int64(capacity) - 1) / int64(capacity))
		if retry < 1 {
			retry = 1
		}
		return retry, ErrLimited
	}
	if _, err = tx.ExecContext(ctx, d.rebind(`UPDATE meters SET amount = ?, window_unix = ? WHERE org_id = ? AND key_id = ? AND meter = ?`),
		refilled-cost, now, orgID, keyID, meter); err != nil {
		return 0, err
	}
	return d.recordUsage(ctx, tx, orgID, keyID, meter, cost)
}

func (d *DB) recordUsage(ctx context.Context, tx *sql.Tx, orgID, keyID, meter string, cost int) (int, error) {
	_, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO usage_events (org_id, key_id, meter, amount, at) VALUES (?, ?, ?, ?, ?)`),
		orgID, keyID, meter, cost, time.Now().UTC().Format(time.RFC3339Nano))
	return 0, err
}

func refill(amount int, updated, now int64, capacity int, period int64) int {
	elapsed := now - updated
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed >= period {
		return capacity
	}
	n := int64(amount) + elapsed*int64(capacity)/period
	if n > int64(capacity) {
		return capacity
	}
	return int(n)
}

func rebindStatic(q string) string {
	var b strings.Builder
	n := 1
	for _, r := range q {
		if r == '?' {
			fmt.Fprintf(&b, "$%d", n)
			n++
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// CanDelete reports whether this principal's email is the run owner in the same org.
func CanDelete(p Principal, run RunMeta) bool {
	email := strings.ToLower(strings.TrimSpace(p.Email))
	owner := strings.ToLower(strings.TrimSpace(run.OwnerEmail))
	return p.UploadRun == "" && email != "" && owner != "" && email == owner && p.OrgID != "" && p.OrgID == run.OrgID
}

// MayDelete is the owner check plus one case CanDelete cannot see. A write key
// minted before its creator was stored has an empty email. It may delete a run
// only when that run records this key as its creator and the run owner is still
// the org owner assigned in place of the missing email. Any other owner, key,
// or upload token is refused.
func (d *DB) MayDelete(ctx context.Context, p Principal, run RunMeta) bool {
	if p.UploadRun != "" {
		return false
	}
	if CanDelete(p, run) && d.IsMember(ctx, run.OrgID, p.Email) {
		return true
	}
	email := strings.ToLower(strings.TrimSpace(p.Email))
	owner := strings.ToLower(strings.TrimSpace(run.OwnerEmail))
	if email != "" || !p.Has(ScopeWrite) || p.KeyID == "" || run.KeyID == "" || p.KeyID != run.KeyID || p.OrgID == "" || p.OrgID != run.OrgID || owner == "" {
		return false
	}
	org, err := d.Org(ctx, run.OrgID)
	if err != nil {
		return false
	}
	return owner == strings.ToLower(strings.TrimSpace(org.OwnerEmail))
}

// RetireOwnedRun deletes a run the reconciler has folded into the preceding
// prompt run, repointing any successor runs' previous_run_id to replacementPrevID.
// The caller already checked that this owner and org produced it.
func (d *DB) RetireOwnedRun(ctx context.Context, orgID, owner, keyID, runID, replacementPrevID string) error {
	orgID = strings.TrimSpace(orgID)
	owner = strings.ToLower(strings.TrimSpace(owner))
	keyID = strings.TrimSpace(keyID)
	runID = strings.TrimSpace(runID)
	replacementPrevID = strings.TrimSpace(replacementPrevID)
	if orgID == "" || owner == "" || runID == "" {
		return ErrNotFound
	}
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var shareID sql.NullString
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT share_id FROM runs WHERE id = ? AND org_id = ? AND lower(owner_email) = ?`), runID, orgID, owner).Scan(&shareID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET previous_run_id = ? WHERE org_id = ? AND previous_run_id = ?`), replacementPrevID, orgID, runID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM commands WHERE run_id = ? AND org_id = ?`), runID, orgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM frame_meta WHERE run_id = ? AND org_id = ?`), runID, orgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM trace_events WHERE run_id = ? AND org_id = ?`), runID, orgID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO storage_gc (run_id, org_id, share_id, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET share_id = excluded.share_id, created_at = excluded.created_at`),
		runID, orgID, shareID.String, now); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM runs WHERE id = ? AND org_id = ? AND lower(owner_email) = ?`), runID, orgID, owner)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	actor := owner
	if actor == "" {
		actor = "reconcile"
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		orgID, keyID, actor, "retire_misfiled_run", runID, 0, "ok", now); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteRun removes the run, its commands, and its frame notes in one transaction.
// It records a storage cleanup row and an audit entry that names the run and the
// actor, not the captured content. The caller deletes bucket objects afterwards.
func (d *DB) DeleteRun(ctx context.Context, p Principal, run RunMeta) error {
	if !d.MayDelete(ctx, p, run) {
		return ErrScope
	}
	email := strings.ToLower(strings.TrimSpace(p.Email))
	owner := strings.ToLower(strings.TrimSpace(run.OwnerEmail))
	actor := email
	keyLock := ""
	if email == "" {
		actor = "key:" + p.KeyID
		keyLock = p.KeyID
	}
	tx, err := d.begin(ctx, run.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM commands WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM frame_meta WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM trace_events WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM memory_chunks WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO storage_gc (run_id, org_id, share_id, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET share_id = excluded.share_id, created_at = excluded.created_at`),
		run.ID, run.OrgID, run.ShareID, now); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM runs WHERE id = ? AND org_id = ? AND lower(owner_email) = ? AND (? = '' OR key_id = ?)`), run.ID, run.OrgID, owner, keyLock, keyLock)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		run.OrgID, p.KeyID, actor, "delete_step", run.ID, 0, "ok", now); err != nil {
		return err
	}
	return tx.Commit()
}

// PendingCleanup is the number of runs in this org whose bucket objects may remain.
func (d *DB) PendingCleanup(ctx context.Context, orgID string) (int, error) {
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM storage_gc WHERE org_id = ?`), orgID).Scan(&n)
	})
	return n, err
}

// Cleanup is one run whose objects still need to be removed.
type Cleanup struct {
	RunID   string
	ShareID string
}

func (d *DB) ListCleanup(ctx context.Context, orgID string) ([]Cleanup, error) {
	var out []Cleanup
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`SELECT run_id, share_id FROM storage_gc WHERE org_id = ? LIMIT 8`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item Cleanup
			if err := rows.Scan(&item.RunID, &item.ShareID); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

func (d *DB) FinishCleanup(ctx context.Context, orgID, runID string) error {
	return d.execOrg(ctx, orgID, `DELETE FROM storage_gc WHERE org_id = ? AND run_id = ?`, orgID, runID)
}

// LastAudit returns the latest audit row for a tool and step. It does not include captured content.
func (d *DB) LastAudit(ctx context.Context, orgID, tool, stepID string) (userID, at string, nbytes int, err error) {
	err = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT user_id, at, bytes FROM audit_log WHERE org_id = ? AND tool = ? AND step_id = ? ORDER BY id DESC LIMIT 1`),
			orgID, tool, stepID).Scan(&userID, &at, &nbytes)
	})
	return userID, at, nbytes, err
}

func (d *DB) Audit(ctx context.Context, p Principal, tool, stepID, outcome string, nbytes int) error {
	return d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		_, err := qx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
			p.OrgID, p.KeyID, p.UserID, tool, stepID, nbytes, outcome, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	})
}

// MeterAmount sums recorded usage. It does not read the token bucket, which stores remaining tokens.
func (d *DB) MeterAmount(ctx context.Context, orgID, meter string, window int64) (int, error) {
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		q := `SELECT COALESCE(SUM(amount),0) FROM usage_events WHERE org_id = ? AND meter = ?`
		args := []any{orgID, meter}
		if window > 0 {
			q += ` AND at >= ?`
			args = append(args, time.Unix(window, 0).UTC().Format(time.RFC3339Nano))
		}
		return qx.QueryRowContext(ctx, d.rebind(q), args...).Scan(&n)
	})
	return n, err
}

func createdUnix(s string) int64 {
	if s == "" {
		return time.Now().UTC().UnixNano()
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixNano()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixNano()
	}
	return 0
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func mustRand(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}
