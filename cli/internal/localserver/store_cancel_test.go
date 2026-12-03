package localserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestStoreCanceledContextsNeverPoisonSQLiteConnection(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	bg := context.Background()
	for i := 0; i < 40; i++ {
		if _, _, err := store.CreateOrJoinRun(bg, contract.CreateRunRequest{
			Prompt:    fmt.Sprintf("seed run %d with payload text to make query scan non-trivial", i),
			SessionID: fmt.Sprintf("sess-%d", i),
		}); err != nil {
			t.Fatalf("CreateOrJoinRun(%d): %v", i, err)
		}
	}

	// Pre-canceled context must be honored immediately without touching SQLite.
	preCanceled, preCancel := context.WithCancel(bg)
	preCancel()
	if _, err := store.ListRuns(preCanceled, ListFilter{Limit: 50}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListRuns(preCanceled) err = %v, want context.Canceled", err)
	}
	if _, _, err := store.CreateOrJoinRun(preCanceled, contract.CreateRunRequest{
		Prompt:    "should not insert",
		SessionID: "pre-canceled-sess",
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("CreateOrJoinRun(preCanceled) err = %v, want context.Canceled", err)
	}
	if _, err := store.GetRun(preCanceled, "nonexistent"); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetRun(preCanceled) err = %v, want context.Canceled", err)
	}

	// Hammer the single pooled SQLite connection with racing mid-query cancellations
	// across microsecond jitter windows. On modernc.org/sqlite v1.34.1 without
	// sqliteSafeDB, this leaks an active VDBE on interrupt and permanently wedges
	// the connection in "interrupted (9)".
	for i := 0; i < 400; i++ {
		cctx, cancel := context.WithCancel(bg)
		done := make(chan struct{})
		go func(delay time.Duration) {
			if delay > 0 {
				time.Sleep(delay)
			}
			cancel()
			close(done)
		}(time.Duration(i%25) * 15 * time.Microsecond)

		_, _, _, _ = store.listDashboardData(cctx, 0)
		_, _ = store.ListRuns(cctx, ListFilter{Limit: 100})
		<-done

		if i%20 == 0 {
			runs, err := store.ListRuns(bg, ListFilter{Limit: 100})
			if err != nil {
				t.Fatalf("iter %d: ListRuns(background) failed after canceled query: %v", i, err)
			}
			if len(runs) != 40 {
				t.Fatalf("iter %d: ListRuns(background) got %d runs, want 40", i, len(runs))
			}
		}
	}

	runs, _, _, err := store.listDashboardData(bg, 0)
	if err != nil {
		t.Fatalf("final listDashboardData(background): %v", err)
	}
	if len(runs) != 40 {
		t.Fatalf("unexpected final dashboard run count: %d, want 40", len(runs))
	}
}

func TestServerCanceledHTTPRequestsNeverTriggerInterruptedError(t *testing.T) {
	srv, err := New(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	bg := context.Background()
	for i := 0; i < 30; i++ {
		if _, _, err := srv.Store().CreateOrJoinRun(bg, contract.CreateRunRequest{
			Prompt:    fmt.Sprintf("http cancel test run %d", i),
			SessionID: fmt.Sprintf("http-sess-%d", i),
		}); err != nil {
			t.Fatalf("CreateOrJoinRun(%d): %v", i, err)
		}
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	var wg sync.WaitGroup
	// Concurrent clients aggressively aborting requests mid-flight.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			paths := []string{"/app/dashboard", "/app/sessions", "/app/runs", "/api/runs"}
			for i := 0; i < 40; i++ {
				cctx, cancel := context.WithTimeout(bg, time.Duration((i+worker)%15+1)*100*time.Microsecond)
				req, err := http.NewRequestWithContext(cctx, http.MethodGet, ts.URL+paths[(i+worker)%len(paths)], nil)
				if err == nil {
					resp, doErr := ts.Client().Do(req)
					if doErr == nil && resp != nil {
						_ = resp.Body.Close()
					}
				}
				cancel()
			}
		}(w)
	}

	errCh := make(chan error, 64)
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			paths := []string{"/app/dashboard", "/app/sessions", "/app/runs", "/api/runs"}
			for i := 0; i < 30; i++ {
				p := paths[(i+worker)%len(paths)]
				resp, err := ts.Client().Get(ts.URL + p)
				if err != nil {
					errCh <- fmt.Errorf("GET %s: %w", p, err)
					return
				}
				buf := make([]byte, 512)
				n, _ := resp.Body.Read(buf)
				_ = resp.Body.Close()
				body := string(buf[:n])
				if resp.StatusCode != http.StatusOK || strings.Contains(body, "interrupted (9)") {
					errCh <- fmt.Errorf("GET %s status=%d body=%q", p, resp.StatusCode, body)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}
