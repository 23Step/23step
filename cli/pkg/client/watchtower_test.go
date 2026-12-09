package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/23Step/23step/cli/pkg/watchtower"
)

func TestWatchtowerClientEndpointsAnd401Refresh(t *testing.T) {
	var configCalls atomic.Int32
	var gotInvCount atomic.Int32
	var gotResolveDecision string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sto_refreshed_token" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "expired"})
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/watchtower/config":
			configCalls.Add(1)
			if r.Header.Get("If-None-Match") == `"etag-v2"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"etag-v2"`)
			_ = json.NewEncoder(w).Encode(watchtower.ConfigBundle{
				Version:       2,
				PolicyPreset:  watchtower.PresetBalanced,
				NetworkPreset: watchtower.PresetBalanced,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/watchtower/inventory":
			var body struct {
				Items []watchtower.InventoryReportItem `json:"items"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			gotInvCount.Store(int32(len(body.Items)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/watchtower/alerts":
			var req CreateWatchtowerAlertRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(watchtower.AlertRecord{
				ID:      "alt_123",
				RuleID:  req.RuleID,
				Action:  req.Action,
				Status:  watchtower.StatusPending,
				StepURL: "https://23step.com/s/demo",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/watchtower/alerts/alt_123":
			_ = json.NewEncoder(w).Encode(watchtower.AlertRecord{
				ID:     "alt_123",
				Status: watchtower.StatusApproved,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/watchtower/alerts/alt_123/resolve":
			var body struct {
				Decision string `json:"decision"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotResolveDecision = body.Decision
			_ = json.NewEncoder(w).Encode(watchtower.AlertRecord{
				ID:     "alt_123",
				Status: watchtower.StatusApprovedDownvoted,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	src := &stubTokenSource{}
	src.cur.Store("sto_expired_token")
	cl := NewWithSource(ts.URL, src)
	cl.HTTP = ts.Client()
	ctx := context.Background()

	// 1. Config fetch triggers 401 refresh and adopts ETag header.
	bundle, notMod, err := cl.GetWatchtowerConfig(ctx, "")
	if err != nil || notMod {
		t.Fatalf("GetWatchtowerConfig: notMod=%v err=%v", notMod, err)
	}
	if bundle.Version != 2 || bundle.ETag != `"etag-v2"` {
		t.Fatalf("unexpected bundle: %+v", bundle)
	}
	if src.refreshes.Load() != 1 {
		t.Fatalf("expected 1 refresh, got %d", src.refreshes.Load())
	}

	// 2. Conditional GET with matching ETag returns 304 notModified=true.
	_, notMod, err = cl.GetWatchtowerConfig(ctx, bundle.ETag)
	if err != nil || !notMod {
		t.Fatalf("expected 304 notModified=true, got notMod=%v err=%v", notMod, err)
	}

	// 3. Inventory report.
	err = cl.PostWatchtowerInventory(ctx, []watchtower.InventoryReportItem{
		{Kind: watchtower.InvMCPServer, Name: "github"},
		{Kind: watchtower.InvSkill, Name: "deploy"},
	})
	if err != nil || gotInvCount.Load() != 2 {
		t.Fatalf("PostWatchtowerInventory: count=%d err=%v", gotInvCount.Load(), err)
	}

	// 4. Alert create, get, resolve.
	created, err := cl.CreateWatchtowerAlert(ctx, CreateWatchtowerAlertRequest{
		Source:     watchtower.SourcePolicy,
		ConfigFile: "policy.yaml",
		RuleID:     "wt-test",
		RuleName:   "Test rule",
		Action:     watchtower.ActionAsk,
	})
	if err != nil || created.ID != "alt_123" || created.Status != watchtower.StatusPending {
		t.Fatalf("CreateWatchtowerAlert: %+v err=%v", created, err)
	}
	got, err := cl.GetWatchtowerAlert(ctx, "alt_123")
	if err != nil || got.Status != watchtower.StatusApproved {
		t.Fatalf("GetWatchtowerAlert: %+v err=%v", got, err)
	}
	resolved, err := cl.ResolveWatchtowerAlert(ctx, "alt_123", "downvote")
	if err != nil || resolved.Status != watchtower.StatusApprovedDownvoted || gotResolveDecision != "downvote" {
		t.Fatalf("ResolveWatchtowerAlert: %+v decision=%q err=%v", resolved, gotResolveDecision, err)
	}
}
