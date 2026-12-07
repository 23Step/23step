package tenant

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

func TestSQLiteConcurrentReadThenWriteTransactionsDoNotFailBusy(t *testing.T) {
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@example.com", nil); err != nil {
		t.Fatal(err)
	}

	const (
		workers = 8
		rounds  = 25
	)
	start := make(chan struct{})
	errc := make(chan error, workers*rounds)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for r := 0; r < rounds; r++ {
				tx, err := db.begin(ctx, SeedOrgID)
				if err != nil {
					errc <- err
					return
				}
				var name string
				if err := tx.QueryRowContext(ctx, db.rebind(`SELECT name FROM orgs WHERE id = ?`), SeedOrgID).Scan(&name); err != nil {
					_ = tx.Rollback()
					errc <- err
					return
				}
				next := "org-" + strconv.Itoa(worker) + "-" + strconv.Itoa(r)
				if _, err := tx.ExecContext(ctx, db.rebind(`UPDATE orgs SET name = ? WHERE id = ?`), next, SeedOrgID); err != nil {
					_ = tx.Rollback()
					errc <- err
					return
				}
				if err := tx.Commit(); err != nil {
					errc <- err
					return
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Fatalf("concurrent SQLite transaction failed: %v", err)
	}
}
