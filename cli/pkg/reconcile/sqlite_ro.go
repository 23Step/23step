package reconcile

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// isReadOnlyOpenErr reports whether opening a SQLite DB in mode=ro failed
// because the directory or sidecar files (-shm/-wal) live on a read-only or
// permission-restricted mount where immutable=1 is required.
func isReadOnlyOpenErr(err error) bool {
	if err == nil {
		return false
	}
	if os.IsPermission(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "readonly") ||
		strings.Contains(msg, "read-only") ||
		strings.Contains(msg, "permission") ||
		strings.Contains(msg, "unable to open")
}

// openReadOnlySQLite opens a foreign IDE SQLite database in strict read-only mode
// without ever creating missing files or holding open WAL writers. Callers MUST
// close the returned *sql.DB immediately after finishing their short query pass.
func openReadOnlySQLite(ctx context.Context, dbPath string) (*sql.DB, error) {
	clean := filepath.Clean(strings.TrimSpace(dbPath))
	info, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, os.ErrInvalid
	}

	hasActiveWAL := false
	if walInfo, werr := os.Stat(clean + "-wal"); werr == nil && !walInfo.IsDir() && walInfo.Size() > 0 {
		hasActiveWAL = true
	}

	slashPath := filepath.ToSlash(clean)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	u := url.URL{
		Scheme: "file",
		Path:   slashPath,
	}
	roDSN := u.String() + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2500)"
	var lastROErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			time.Sleep(75 * time.Millisecond)
		}
		db, oerr := sql.Open("sqlite", roDSN)
		if oerr != nil {
			lastROErr = oerr
			break
		}
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(0)
		pctx, cancel := context.WithTimeout(ctx, 3000*time.Millisecond)
		var one int
		qerr := db.QueryRowContext(pctx, `SELECT 1`).Scan(&one)
		cancel()
		if qerr == nil {
			return db, nil
		}
		lastROErr = qerr
		_ = db.Close()
		if isReadOnlyOpenErr(qerr) {
			break
		}
	}

	// Never fall back to immutable=1 on a database with an active non-empty -wal
	// unless opening mode=ro failed due to filesystem permissions: immutable=1
	// ignores the WAL and returns stale pre-checkpoint rows (missing new sessions).
	if hasActiveWAL && !isReadOnlyOpenErr(lastROErr) {
		return nil, lastROErr
	}

	// Fallback to immutable=1 when -wal/-shm sidecar files cannot be opened in normal mode=ro.
	immDSN := u.String() + "?immutable=1&_pragma=query_only(1)"
	db2, err2 := sql.Open("sqlite", immDSN)
	if err2 != nil {
		if lastROErr != nil {
			return nil, lastROErr
		}
		return nil, err2
	}
	db2.SetMaxOpenConns(1)
	db2.SetMaxIdleConns(0)
	pctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	var one int
	qerr := db2.QueryRowContext(pctx, `SELECT 1`).Scan(&one)
	cancel()
	if qerr != nil {
		_ = db2.Close()
		return nil, qerr
	}
	return db2, nil
}
