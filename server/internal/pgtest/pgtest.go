// Package pgtest opens the tenant database as a non-superuser runtime role.
// Set STEP23_TEST_POSTGRES_ADMIN to a superuser URL, for example
// postgres://step23_admin:step23_admin@127.0.0.1:5432/step23?sslmode=disable.
package pgtest

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/tenant"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// RuntimeDSN migrates a private database and returns the runtime role URL.
func RuntimeDSN(t *testing.T, prefix string) string {
	t.Helper()
	return provision(t, prefix)
}

func OpenRuntime(t *testing.T, prefix string) *tenant.DB {
	t.Helper()
	dsn := provision(t, prefix)
	db, err := tenant.Connect("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func provision(t *testing.T, prefix string) string {
	t.Helper()
	adminDSN := os.Getenv("STEP23_TEST_POSTGRES_ADMIN")
	if adminDSN == "" {
		t.Skip("STEP23_TEST_POSTGRES_ADMIN is not set")
	}
	if _, err := tenant.Open("pgx", adminDSN); err == nil || !strings.Contains(err.Error(), "superuser") {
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
	if err := tenant.Migrate(migURL.String(), app); err != nil {
		t.Fatal(err)
	}
	return appURL.String()
}
