package tenant

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresMetersIsolationAndLegacy(t *testing.T) {
	db := openRuntime(t, "step23_t")
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-priv", ShareID: "priv", Name: "hidden", Visibility: "private", CreatedAt: "2026-03-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetRun(ctx, other, "run-priv"); err != ErrNotFound {
		t.Fatalf("cross org %v", err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-pub", ShareID: "pub", Name: "open", Visibility: "public", CreatedAt: "2026-03-02T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if pub, err := db.GetByShare(ctx, other, "pub"); err != nil || pub.ID != "run-pub" {
		t.Fatalf("public %+v %v", pub, err)
	}
	if _, err := db.Allow(ctx, owner, 1, 0, 1, 10, 1000); err != nil {
		t.Fatal(err)
	}
	retry, err := db.Allow(ctx, owner, 1, 0, 1, 10, 1000)
	if err != ErrLimited || retry < 1 {
		t.Fatalf("limit retry=%d err=%v", retry, err)
	}
	plain := "legacy-token-0123456789"
	if err := db.ImportPlainKey(ctx, SeedOrgID, "imported-shared-token", plain, []string{ScopeRead, ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	got, err := db.ResolveKey(ctx, plain)
	if err != nil || !got.Legacy || got.Email != "" {
		t.Fatalf("legacy %+v %v", got, err)
	}
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if err := db.execOrg(ctx, SeedOrgID, `UPDATE api_keys SET expires_at = ? WHERE legacy = 1`, past); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, plain); err != ErrNotFound {
		t.Fatalf("expired legacy resolved: %v", err)
	}
	if err := db.IndexFrame(ctx, other, "run-priv", 1, "Chrome", "https://planted.example", "planted", "", "", ""); err == nil {
		t.Fatal("cross-org frame_meta insert succeeded")
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT set_config('app.org_id', $1, true)`, other.OrgID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM runs WHERE id = $1`, "run-priv").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("RLS allowed a cross-org read; policies are missing or wrong")
	}
	if _, err := db.sql.Exec(`UPDATE audit_log SET outcome = 'tampered'`); err == nil {
		t.Fatal("runtime role updated audit_log")
	}
}

func TestCloudSQLSuperuserMemberRefused(t *testing.T) {
	adminDSN := os.Getenv("STEP23_TEST_POSTGRES_ADMIN")
	if adminDSN == "" {
		t.Skip("STEP23_TEST_POSTGRES_ADMIN is not set")
	}
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var exists bool
	if err := admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cloudsqlsuperuser')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		if _, err := admin.Exec(`CREATE ROLE cloudsqlsuperuser NOLOGIN`); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = admin.Exec(`REVOKE cloudsqlsuperuser FROM step23_t_member`)
	_, _ = admin.Exec(`REVOKE ALL PRIVILEGES ON DATABASE step23 FROM step23_t_member`)
	_, _ = admin.Exec(`DROP ROLE IF EXISTS step23_t_member`)
	if _, err := admin.Exec(`CREATE ROLE step23_t_member LOGIN PASSWORD 'step23test' NOSUPERUSER NOBYPASSRLS`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(`DROP ROLE IF EXISTS step23_t_member`)
	})
	if _, err := admin.Exec(`GRANT cloudsqlsuperuser TO step23_t_member`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`GRANT CONNECT ON DATABASE step23 TO step23_t_member`); err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	base.User = url.UserPassword("step23_t_member", "step23test")
	if _, err := Connect("pgx", base.String()); err == nil || !strings.Contains(err.Error(), "cloudsqlsuperuser") {
		t.Fatalf("member of cloudsqlsuperuser was accepted: %v", err)
	}
}

func TestPostgresV2Backfill(t *testing.T) {
	adminDSN := os.Getenv("STEP23_TEST_POSTGRES_ADMIN")
	if adminDSN == "" {
		t.Skip("STEP23_TEST_POSTGRES_ADMIN is not set")
	}
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	const prefix = "step23_v2"
	mig, app := prefix+"_mig", prefix+"_app"
	if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + prefix + ` WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{app, mig} {
		_, _ = admin.Exec(`REVOKE ALL PRIVILEGES ON DATABASE step23 FROM ` + role)
		_, _ = admin.Exec(`DROP OWNED BY ` + role + ` CASCADE`)
		_, _ = admin.Exec(`DROP ROLE IF EXISTS ` + role)
	}
	for _, role := range []string{mig, app} {
		if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD 'step23test' NOSUPERUSER NOBYPASSRLS`, role)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(`DROP DATABASE IF EXISTS ` + prefix + ` WITH (FORCE)`)
		for _, role := range []string{app, mig} {
			_, _ = admin.Exec(`DROP OWNED BY ` + role + ` CASCADE`)
			_, _ = admin.Exec(`DROP ROLE IF EXISTS ` + role)
		}
	})
	if _, err := admin.Exec(`CREATE DATABASE ` + prefix + ` OWNER ` + mig); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`GRANT CONNECT ON DATABASE ` + prefix + ` TO ` + app); err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	migURL := *base
	migURL.User = url.UserPassword(mig, "step23test")
	migURL.Path = "/" + prefix
	appURL := *base
	appURL.User = url.UserPassword(app, "step23test")
	appURL.Path = "/" + prefix
	raw, err := sql.Open("pgx", migURL.String())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := raw.Conn(ctx)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, postgresSchema); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (1, '2026-01-01T00:00:00Z')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT set_config('app.org_id', 'org_23step', false)`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO orgs (id, name, owner_email, plan, plan_status) VALUES ('org_23step', '23step', 'konrad@23step.com', 'free', 'active')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO members (org_id, email, role) VALUES ('org_23step', 'konrad@23step.com', 'owner')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO runs (id, org_id, owner_email, name, source, visibility, share_id, created_at, created_unix) VALUES ('run-old', 'org_23step', 'konrad@23step.com', 'Login flow', 'daemon', 'team', 'old', '2026-04-01T00:00:00Z', 1)`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO frame_meta (run_id, org_id, seq, app, url, window_title) VALUES ('run-old', 'org_23step', 1, 'Chrome', 'https://example.com/login', 'Sign in')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	conn.Close()
	raw.Close()
	if err := Migrate(migURL.String(), app); err != nil {
		t.Fatal(err)
	}
	db, err := Connect("pgx", appURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	found, err := db.SearchRuns(ctx, owner, "login", "", "", "", 50)
	if err != nil || len(found) != 1 || found[0].ID != "run-old" || found[0].Discoverability != DiscHidden {
		t.Fatalf("backfill search %+v %v", found, err)
	}
	var title string
	if err := db.queryOrg(ctx, owner.OrgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, `SELECT title FROM frame_meta WHERE run_id = $1`, "run-old").Scan(&title)
	}); err != nil || title != "Login flow" {
		t.Fatalf("title backfill %q %v", title, err)
	}
	if err := db.SetDiscoverability(ctx, owner, "run-old", DiscTeam); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AnnotateFrame(ctx, owner, "run-old", 0, "shipped the fix", "mcp"); err != nil {
		t.Fatal(err)
	}
	found, err = db.SearchRuns(ctx, owner, "shipped", "", "", "", 50)
	if err != nil || len(found) != 1 {
		t.Fatalf("note search %+v %v", found, err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetRun(ctx, other, "run-old"); err != ErrNotFound {
		t.Fatalf("runtime read across orgs: %v", err)
	}
	if err := db.IndexFrame(ctx, other, "run-old", 2, "Chrome", "https://other.example", "nope", "stolen", "mcp", ""); err == nil {
		t.Fatal("runtime wrote frame_meta across orgs")
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT set_config('app.org_id', $1, true)`, other.OrgID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO runs (id, org_id, owner_email, name, visibility, created_at, created_unix) VALUES ('stolen', $1, 'x@y.z', 'stolen', 'private', '2026-05-01T00:00:00Z', 2)`, owner.OrgID); err == nil {
		t.Fatal("runtime inserted a run for another org")
	}
	tx.Rollback()
	adminDB := openAdminDB(t, adminDSN, prefix)
	roles := policyRoles(t, adminDB, "runs")
	if len(roles) != 1 || roles[0] != mig {
		t.Fatalf("migrator_all on runs = %v, want only %s", roles, mig)
	}
	for _, role := range policyRoles(t, adminDB, "frame_meta") {
		if role == app {
			t.Fatalf("runtime role matches migrator_all on frame_meta")
		}
	}
	if !rlcForced(t, adminDB, "runs") || !rlcForced(t, adminDB, "frame_meta") {
		t.Fatal("after v2, RLS must stay enabled and forced on runs and frame_meta")
	}
}

func TestPostgresConcurrentNoteAppend(t *testing.T) {
	db := openRuntime(t, "step23_note")
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "ada@example.com", nil); err != nil {
		t.Fatal(err)
	}
	ada, err := db.PrincipalForEmail(ctx, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, ada, RunMeta{ID: "run-note", OwnerEmail: ada.Email, Name: "notes", Visibility: "private", CreatedAt: "2026-07-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, ada, "run-note", 1, "Chrome", "https://example.com", "w", "", "", ""); err != nil {
		t.Fatal(err)
	}
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := db.AnnotateFrame(ctx, ada, "run-note", 1, fmt.Sprintf("note-%02d", i), fmt.Sprintf("origin-%02d", i))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	notes, err := db.FrameNotes(ctx, ada.OrgID, "run-note")
	if err != nil {
		t.Fatal(err)
	}
	got := notes[1]
	if strings.Count(got.Description, "\n") != n-1 || strings.Count(got.Origin, "\n") != n-1 {
		t.Fatalf("lost a concurrent note\n%s\norigins %s", got.Description, got.Origin)
	}
	for i := 0; i < n; i++ {
		note := fmt.Sprintf("note-%02d", i)
		origin := fmt.Sprintf("origin-%02d", i)
		if !strings.Contains(got.Description, note) || !strings.Contains(got.Origin, origin) {
			t.Fatalf("missing %s or %s in %q / %q", note, origin, got.Description, got.Origin)
		}
	}
}

func TestPostgresListsRespectDiscoverability(t *testing.T) {
	db := openRuntime(t, "step23_list")
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "ada@example.com", []string{"bea@example.com"}); err != nil {
		t.Fatal(err)
	}
	ada, err := db.PrincipalForEmail(ctx, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	bea, err := db.PrincipalForEmail(ctx, "bea@example.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "cy@example.com")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := db.CreateTeam(ctx, ada, "Core")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, ada, tm.ID, ada.Email); err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, ada, tm.ID, bea.Email); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, ada, RunMeta{ID: "ada-hidden", OwnerEmail: ada.Email, Name: "secret", Visibility: "private", CreatedAt: "2026-06-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, ada, RunMeta{ID: "ada-team", OwnerEmail: ada.Email, Name: "shared", Visibility: "team", CreatedAt: "2026-06-02T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDiscoverability(ctx, ada, "ada-team", DiscTeam); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, ada, RunMeta{ID: "ada-two", OwnerEmail: ada.Email, Name: "second", Visibility: "team", CreatedAt: "2026-06-03T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDiscoverability(ctx, ada, "ada-two", DiscTeam); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, bea, RunMeta{ID: "bea-own", OwnerEmail: bea.Email, Name: "mine", Visibility: "private", CreatedAt: "2026-06-04T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	beaSeen, err := db.ListSteps(ctx, bea, StepFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if ids := runIDs(beaSeen); !hasID(ids, "ada-team") || !hasID(ids, "ada-two") || !hasID(ids, "bea-own") || hasID(ids, "ada-hidden") {
		t.Fatalf("teammate list %v", ids)
	}
	adaSeen, err := db.ListSteps(ctx, ada, StepFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if ids := runIDs(adaSeen); !hasID(ids, "ada-hidden") || hasID(ids, "bea-own") {
		t.Fatalf("owner list %v", ids)
	}
	mineAndTeam, err := db.ListSteps(ctx, ada, StepFilter{Mine: true, Team: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if ids := runIDs(mineAndTeam); hasID(ids, "ada-hidden") || hasID(ids, "bea-own") || !hasID(ids, "ada-team") || !hasID(ids, "ada-two") {
		t.Fatalf("mine and team %v", ids)
	}
	otherSeen, err := db.ListSteps(ctx, other, StepFilter{Limit: 50})
	if err != nil || len(otherSeen) != 0 {
		t.Fatalf("cross org list %+v %v", otherSeen, err)
	}
	byAuthor, err := db.ListSteps(ctx, bea, StepFilter{Author: ada.Email, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if ids := runIDs(byAuthor); hasID(ids, "ada-hidden") || hasID(ids, "bea-own") || !hasID(ids, "ada-team") {
		t.Fatalf("author filter %v", ids)
	}
	found, err := db.SearchRuns(ctx, bea, "secret", "", "", "", 50)
	if err != nil || len(found) != 0 {
		t.Fatalf("teammate search of a hidden step %+v %v", found, err)
	}
	page, err := db.ListSteps(ctx, bea, StepFilter{Team: true, Limit: 1})
	if err != nil || len(page) != 1 {
		t.Fatalf("page %+v %v", page, err)
	}
	cursor := strconv.FormatInt(page[0].CreatedUnix, 10) + "\t" + page[0].ID
	next, err := db.ListSteps(ctx, bea, StepFilter{Team: true, Cursor: cursor, Limit: 1})
	if err != nil || len(next) != 1 || next[0].ID == page[0].ID {
		t.Fatalf("cursor page %+v %v", next, err)
	}
	if !rlcForced(t, adminOn(t, "step23_list"), "runs") || !rlcForced(t, adminOn(t, "step23_list"), "frame_meta") {
		t.Fatal("list database left RLS unforced")
	}
}

func runIDs(runs []RunMeta) []string {
	out := make([]string, len(runs))
	for i, run := range runs {
		out[i] = run.ID
	}
	return out
}

func hasID(ids []string, id string) bool {
	for _, got := range ids {
		if got == id {
			return true
		}
	}
	return false
}

func adminOn(t *testing.T, dbname string) *sql.DB {
	t.Helper()
	return openAdminDB(t, os.Getenv("STEP23_TEST_POSTGRES_ADMIN"), dbname)
}

func TestPostgresV2RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v2f")
	v2BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v2 failure")
	}
	t.Cleanup(func() { v2BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v2 failure") {
		t.Fatalf("v2 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 1 {
		t.Fatalf("failed v2 left schema at %d", v)
	}
	if columnExists(t, pair.admin, "runs", "discoverability") {
		t.Fatal("failed v2 left the discoverability column")
	}
	if !rlcForced(t, pair.admin, "runs") || !rlcForced(t, pair.admin, "frame_meta") {
		t.Fatal("failed v2 changed row level security")
	}
	v2BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if !columnExists(t, pair.admin, "runs", "discoverability") {
		t.Fatal("retry did not add discoverability")
	}
}

func TestPostgresV3FromV2RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v3")
	v3BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v3 failure")
	}
	t.Cleanup(func() { v3BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v3 failure") {
		t.Fatalf("v3 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 2 {
		t.Fatalf("failed v3 left schema at %d", v)
	}
	if columnExists(t, pair.admin, "runs", "key_id") {
		t.Fatal("failed v3 left runs.key_id")
	}
	var exists bool
	if err := pair.admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'commands')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("failed v3 left the commands table")
	}
	if !rlcForced(t, pair.admin, "runs") || !rlcForced(t, pair.admin, "frame_meta") {
		t.Fatal("failed v3 changed existing row level security")
	}
	v3BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if !columnExists(t, pair.admin, "runs", "key_id") {
		t.Fatal("retry did not add runs.key_id")
	}
	if !rlcForced(t, pair.admin, "commands") {
		t.Fatal("commands row level security is not forced")
	}
}

func TestPostgresV4RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v4")
	v4BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v4 failure")
	}
	t.Cleanup(func() { v4BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v4 failure") {
		t.Fatalf("v4 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 3 {
		t.Fatalf("failed v4 left schema at %d", v)
	}
	if columnExists(t, pair.admin, "api_keys", "created_by_email") {
		t.Fatal("failed v4 left created_by_email")
	}
	v4BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if !columnExists(t, pair.admin, "api_keys", "created_by_email") {
		t.Fatal("retry did not add created_by_email")
	}
}

func TestPostgresV5RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v5")
	v5BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v5 failure")
	}
	t.Cleanup(func() { v5BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v5 failure") {
		t.Fatalf("v5 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 4 {
		t.Fatalf("failed v5 left schema at %d", v)
	}
	var exists bool
	if err := pair.admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'storage_gc')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("failed v5 left storage_gc")
	}
	v5BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if !rlcForced(t, pair.admin, "storage_gc") {
		t.Fatal("storage_gc row level security is not forced")
	}
}

func TestPostgresV6RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v6")
	v6BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v6 failure")
	}
	t.Cleanup(func() { v6BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v6 failure") {
		t.Fatalf("v6 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 5 {
		t.Fatalf("failed v6 left schema at %d", v)
	}
	v6BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if !columnExists(t, pair.admin, "runs", "correlation_id") {
		t.Fatal("retry did not add correlation_id")
	}
}

func TestPostgresV7RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v7")
	v7BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v7 failure")
	}
	t.Cleanup(func() { v7BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v7 failure") {
		t.Fatalf("v7 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 6 {
		t.Fatalf("failed v7 left schema at %d", v)
	}
	if columnExists(t, pair.admin, "orgs", "retention_days") {
		t.Fatal("failed v7 left retention_days")
	}
	v7BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if !columnExists(t, pair.admin, "orgs", "retention_days") || !columnExists(t, pair.admin, "orgs", "retention_confirmed") {
		t.Fatal("retry did not add retention columns")
	}
}

func TestPostgresV8StampsGraceUnderRLS(t *testing.T) {
	pair := unstampedV7(t, "step23_v8")
	before := time.Now().UTC().Add(-time.Minute)
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC().Add(time.Minute)
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("schema %d", v)
	}
	var super, bypass bool
	if err := pair.admin.QueryRow(`SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = $1`, pair.migrator).Scan(&super, &bypass); err != nil || super || bypass {
		t.Fatalf("migrator super=%v bypass=%v err=%v", super, bypass, err)
	}
	stamps := graceStamps(t, pair.admin)
	var stamp string
	for _, id := range []string{"org_23step", "org_free2", "org_down"} {
		got := stamps[id]
		parsed, err := time.Parse(time.RFC3339Nano, got)
		if err != nil || parsed.Before(before) || parsed.After(after) {
			t.Fatalf("%s stamp %q", id, got)
		}
		if stamp == "" {
			stamp = got
		} else if got != stamp {
			t.Fatalf("stamps differ %s vs %s", stamp, got)
		}
	}
	if stamps["org_paid"] != "" {
		t.Fatalf("paid org was stamped %q", stamps["org_paid"])
	}
}

func TestPostgresV8RollsBack(t *testing.T) {
	pair := unstampedV7(t, "step23_v8f")
	v8BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v8 failure")
	}
	t.Cleanup(func() { v8BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v8 failure") {
		t.Fatalf("v8 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 7 {
		t.Fatalf("failed v8 left schema at %d", v)
	}
	for id, stamp := range graceStamps(t, pair.admin) {
		if stamp != "" {
			t.Fatalf("failed v8 stamped %s %q", id, stamp)
		}
	}
	v8BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if graceStamps(t, pair.admin)["org_23step"] == "" || graceStamps(t, pair.admin)["org_paid"] != "" {
		t.Fatalf("retry stamps %+v", graceStamps(t, pair.admin))
	}
}

func TestPostgresV10RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v10f")
	v10BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v10 failure")
	}
	t.Cleanup(func() { v10BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v10 failure") {
		t.Fatalf("v10 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 9 {
		t.Fatalf("failed v10 left schema at %d", v)
	}
	var exists bool
	if err := pair.admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'trace_events')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("failed v10 left trace_events")
	}
	v10BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if !rlcForced(t, pair.admin, "trace_events") {
		t.Fatal("trace_events row level security is not forced")
	}
}

func TestPostgresV11RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v11f")
	v11BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v11 failure")
	}
	t.Cleanup(func() { v11BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v11 failure") {
		t.Fatalf("v11 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 10 {
		t.Fatalf("failed v11 left schema at %d", v)
	}
	var exists bool
	if err := pair.admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'trace_events' AND column_name = 'total_tokens')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("failed v11 left total_tokens column")
	}
	v11BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	if err := pair.admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'trace_events' AND column_name = 'total_tokens')`).Scan(&exists); err != nil || !exists {
		t.Fatalf("retry did not create total_tokens column: exists=%v err=%v", exists, err)
	}
}

func unstampedV7(t *testing.T, prefix string) v1Pair {
	t.Helper()
	pair := provisionV1(t, prefix)
	raw, err := sql.Open("pgx", pair.migURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	ctx := context.Background()
	conn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var super, bypass bool
	if err := conn.QueryRowContext(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass); err != nil || super || bypass {
		t.Fatalf("migrator super=%v bypass=%v err=%v", super, bypass, err)
	}
	var forced bool
	if err := conn.QueryRowContext(ctx, `SELECT relforcerowsecurity AND relrowsecurity FROM pg_class WHERE relname = 'orgs'`).Scan(&forced); err != nil || !forced {
		t.Fatalf("orgs row level security forced=%v err=%v", forced, err)
	}
	// Run the real migrations through v7 so later versions see every column,
	// then clear the grace stamp v7 wrote, which leaves an unstamped v7.
	stopAtV7 := fmt.Errorf("stop at v7")
	v8BeforeCommit = func(context.Context, *sql.Tx) error { return stopAtV7 }
	err = Migrate(pair.migURL, pair.runtime)
	v8BeforeCommit = nil
	if err == nil || !strings.Contains(err.Error(), stopAtV7.Error()) {
		t.Fatalf("migrate to v7: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 7 {
		t.Fatalf("fixture schema %d", v)
	}
	if _, err := conn.ExecContext(ctx, `SELECT set_config('app.org_id', 'org_23step', false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE orgs SET retention_downgraded_at = '' WHERE id = 'org_23step'`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, plan, status string }{
		{"org_free2", "free", "active"},
		{"org_paid", "pro", "active"},
		{"org_down", "pro", "canceled"},
	} {
		if _, err := conn.ExecContext(ctx, `SELECT set_config('app.org_id', $1, false)`, row.id); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO orgs (id, name, owner_email, plan, plan_status) VALUES ($1, $1, $2, $3, $4)`, row.id, row.id+"@example.com", row.plan, row.status); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.ExecContext(ctx, `SELECT set_config('app.org_id', '', false)`); err != nil {
		t.Fatal(err)
	}
	res, err := conn.ExecContext(ctx, `UPDATE orgs SET name = name`)
	if err != nil {
		t.Fatal(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("unscoped update matched %d orgs; row level security is not enforced", n)
	}
	return pair
}

func graceStamps(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT id, retention_downgraded_at FROM orgs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, stamp string
		if err := rows.Scan(&id, &stamp); err != nil {
			t.Fatal(err)
		}
		out[id] = stamp
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type v1Pair struct {
	migURL, appURL string
	migrator       string
	runtime        string
	admin          *sql.DB
}

func provisionV1(t *testing.T, prefix string) v1Pair {
	t.Helper()
	adminDSN := os.Getenv("STEP23_TEST_POSTGRES_ADMIN")
	if adminDSN == "" {
		t.Skip("STEP23_TEST_POSTGRES_ADMIN is not set")
	}
	root, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	mig, app := prefix+"_mig", prefix+"_app"
	if _, err := root.Exec(`DROP DATABASE IF EXISTS ` + prefix + ` WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{app, mig} {
		_, _ = root.Exec(`REVOKE ALL PRIVILEGES ON DATABASE step23 FROM ` + role)
		_, _ = root.Exec(`DROP OWNED BY ` + role + ` CASCADE`)
		_, _ = root.Exec(`DROP ROLE IF EXISTS ` + role)
	}
	for _, role := range []string{mig, app} {
		if _, err := root.Exec(fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD 'step23test' NOSUPERUSER NOBYPASSRLS`, role)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = root.Exec(`DROP DATABASE IF EXISTS ` + prefix + ` WITH (FORCE)`)
		for _, role := range []string{app, mig} {
			_, _ = root.Exec(`DROP OWNED BY ` + role + ` CASCADE`)
			_, _ = root.Exec(`DROP ROLE IF EXISTS ` + role)
		}
	})
	if _, err := root.Exec(`CREATE DATABASE ` + prefix + ` OWNER ` + mig); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Exec(`GRANT CONNECT ON DATABASE ` + prefix + ` TO ` + app); err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	migURL := *base
	migURL.User = url.UserPassword(mig, "step23test")
	migURL.Path = "/" + prefix
	appURL := *base
	appURL.User = url.UserPassword(app, "step23test")
	appURL.Path = "/" + prefix
	raw, err := sql.Open("pgx", migURL.String())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := raw.Conn(ctx)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, postgresSchema); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (1, '2026-01-01T00:00:00Z')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT set_config('app.org_id', 'org_23step', false)`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO orgs (id, name, owner_email, plan, plan_status) VALUES ('org_23step', '23step', 'konrad@23step.com', 'free', 'active')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO members (org_id, email, role) VALUES ('org_23step', 'konrad@23step.com', 'owner')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO runs (id, org_id, owner_email, name, source, visibility, share_id, created_at, created_unix) VALUES ('run-old', 'org_23step', 'konrad@23step.com', 'Login flow', 'daemon', 'team', 'old', '2026-04-01T00:00:00Z', 1)`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO frame_meta (run_id, org_id, seq, app, url, window_title) VALUES ('run-old', 'org_23step', 1, 'Chrome', 'https://example.com/login', 'Sign in')`); err != nil {
		conn.Close()
		raw.Close()
		t.Fatal(err)
	}
	conn.Close()
	raw.Close()
	return v1Pair{
		migURL: migURL.String(), appURL: appURL.String(),
		migrator: mig, runtime: app,
		admin: openAdminDB(t, adminDSN, prefix),
	}
}

func openAdminDB(t *testing.T, adminDSN, dbname string) *sql.DB {
	t.Helper()
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + dbname
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func policyRoles(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`
		SELECT r.rolname
		FROM pg_policy p
		JOIN pg_class c ON c.oid = p.polrelid
		JOIN pg_roles r ON r.oid = ANY (p.polroles)
		WHERE p.polname = 'migrator_all' AND c.relname = $1
		ORDER BY r.rolname`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func rlcForced(t *testing.T, db *sql.DB, table string) bool {
	t.Helper()
	var on, forced bool
	if err := db.QueryRow(`SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1`, table).Scan(&on, &forced); err != nil {
		t.Fatal(err)
	}
	return on && forced
}

func schemaVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if !n.Valid {
		return 0
	}
	return int(n.Int64)
}

func columnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(1) FROM information_schema.columns WHERE table_name = $1 AND column_name = $2`, table, column).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func openRuntime(t *testing.T, prefix string) *DB {
	t.Helper()
	adminDSN := os.Getenv("STEP23_TEST_POSTGRES_ADMIN")
	if adminDSN == "" {
		t.Skip("STEP23_TEST_POSTGRES_ADMIN is not set")
	}
	if _, err := Open("pgx", adminDSN); err == nil || !strings.Contains(err.Error(), "superuser") {
		t.Fatalf("superuser connection should be refused, got %v", err)
	}
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	mig, app := prefix+"_mig", prefix+"_app"
	if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + prefix + ` WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{app, mig} {
		var exists bool
		if err := admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			continue
		}
		_, _ = admin.Exec(`REVOKE ALL PRIVILEGES ON DATABASE step23 FROM ` + role)
		_, _ = admin.Exec(`REVOKE ALL PRIVILEGES ON SCHEMA public FROM ` + role)
		if _, err := admin.Exec(`DROP OWNED BY ` + role + ` CASCADE`); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(`DROP ROLE ` + role); err != nil {
			t.Fatal(err)
		}
	}
	pass := "step23test"
	for _, role := range []string{mig, app} {
		if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOBYPASSRLS`, role, pass)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.Exec(`CREATE DATABASE ` + prefix + ` OWNER ` + mig); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`GRANT CONNECT ON DATABASE ` + prefix + ` TO ` + app); err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	migURL := *base
	migURL.User = url.UserPassword(mig, pass)
	migURL.Path = "/" + prefix
	appURL := *base
	appURL.User = url.UserPassword(app, pass)
	appURL.Path = "/" + prefix
	if err := Migrate(migURL.String(), app); err != nil {
		t.Fatal(err)
	}
	db, err := Connect("pgx", appURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestPostgresV12RollsBack(t *testing.T) {
	pair := provisionV1(t, "step23_v12f")
	v12BeforeCommit = func(context.Context, *sql.Tx) error {
		return fmt.Errorf("forced v12 failure")
	}
	t.Cleanup(func() { v12BeforeCommit = nil })
	if err := Migrate(pair.migURL, pair.runtime); err == nil || !strings.Contains(err.Error(), "forced v12 failure") {
		t.Fatalf("v12 failure was not returned: %v", err)
	}
	if v := schemaVersion(t, pair.admin); v != 11 {
		t.Fatalf("failed v12 left schema at %d", v)
	}
	if columnExists(t, pair.admin, "runs", "search_tsv") || columnExists(t, pair.admin, "trace_events", "search_tsv") {
		t.Fatal("failed v12 left a search column")
	}
	if !columnExists(t, pair.admin, "frame_meta", "search_tsv") || !columnExists(t, pair.admin, "commands", "search_tsv") {
		t.Fatal("failed v12 dropped the v2 or v3 search column")
	}
	v12BeforeCommit = nil
	if err := Migrate(pair.migURL, pair.runtime); err != nil {
		t.Fatal(err)
	}
	if v := schemaVersion(t, pair.admin); v != SchemaVersion {
		t.Fatalf("retry left schema at %d", v)
	}
	for _, table := range []string{"runs", "trace_events", "frame_meta", "commands"} {
		if !columnExists(t, pair.admin, table, "search_tsv") {
			t.Fatalf("retry did not add %s.search_tsv", table)
		}
		if !rlcForced(t, pair.admin, table) {
			t.Fatalf("%s row level security is not forced", table)
		}
	}
	var n int
	if err := pair.admin.QueryRow(`SELECT COUNT(1) FROM pg_indexes WHERE indexname IN ('runs_search', 'runs_prompt_search', 'trace_events_search', 'trace_events_prompt_search', 'frame_meta_search', 'commands_search')`).Scan(&n); err != nil || n != 6 {
		t.Fatalf("search indexes %d %v", n, err)
	}
}
