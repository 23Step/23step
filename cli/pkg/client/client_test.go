package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

type stubTokenSource struct {
	cur       atomic.Value
	refreshes atomic.Int32
}

func (s *stubTokenSource) Token(_ context.Context) (string, error) {
	return s.cur.Load().(string), nil
}

func (s *stubTokenSource) ForceRefresh(_ context.Context, _ string) (string, error) {
	s.refreshes.Add(1)
	s.cur.Store("sto_refreshed_token")
	return "sto_refreshed_token", nil
}

func TestClientRetriesOnceOn401WithTokenSource(t *testing.T) {
	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if r.Header.Get("Authorization") != "Bearer sto_refreshed_token" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"runs": []any{}})
	}))
	defer ts.Close()

	src := &stubTokenSource{}
	src.cur.Store("sto_expired_token")
	cl := NewWithSource(ts.URL, src)
	cl.HTTP = ts.Client()

	if _, err := cl.OpenReconcileRuns(context.Background(), "macbook"); err != nil {
		t.Fatalf("OpenReconcileRuns after 401 refresh: %v", err)
	}
	if src.refreshes.Load() != 1 || attempts.Load() != 2 {
		t.Fatalf("refreshes=%d attempts=%d, want 1 and 2", src.refreshes.Load(), attempts.Load())
	}
}
