package localserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/watchtower"
)

func TestLocalWatchtowerPageConfigAlertsVotesAndInventory(t *testing.T) {
	srv, err := New(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	reqJSON := func(method, path string, body any) *http.Response {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, ts.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// Page renders & exposes Watchtower tab.
	resp := reqJSON("GET", "/app/watchtower", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/watchtower: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Default config is off with 4 separate network files.
	resp = reqJSON("GET", "/api/watchtower/config", nil)
	var cfg watchtower.ConfigBundle
	_ = json.NewDecoder(resp.Body).Decode(&cfg)
	resp.Body.Close()
	if cfg.PolicyPreset != "off" || cfg.NetworkPreset != "off" || len(cfg.NetworkFiles) != 4 {
		t.Fatalf("unexpected default local config: %+v", cfg)
	}

	// Apply balanced policy & network presets.
	resp = reqJSON("POST", "/api/watchtower/policy/preset", map[string]string{"preset": "balanced"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("policy preset: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = reqJSON("POST", "/api/watchtower/network/preset", map[string]string{"preset": "balanced"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("network preset: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Upsert inventory & verify drift detection.
	resp = reqJSON("POST", "/api/watchtower/inventory", map[string]any{
		"items": []watchtower.InventoryReportItem{
			{Kind: "mcp_tool", ServerName: "fs", Name: "read_file", SchemaHash: "h1", CallIncrement: 1},
		},
	})
	resp.Body.Close()
	resp = reqJSON("POST", "/api/watchtower/inventory", map[string]any{
		"items": []watchtower.InventoryReportItem{
			{Kind: "mcp_tool", ServerName: "fs", Name: "read_file", SchemaHash: "h2", CallIncrement: 1},
		},
	})
	var invRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&invRes)
	resp.Body.Close()
	if invRes["drifted"] != float64(1) {
		t.Fatalf("expected drifted=1, got %+v", invRes)
	}

	// Create ASK alert, verify in /app/live/snapshot, downvote -> approved_downvoted.
	resp = reqJSON("POST", "/api/watchtower/alerts", map[string]any{
		"session_id":  "local-s1",
		"source":      "network",
		"config_file": "domains.yaml",
		"rule_id":     "wt-net-tunnels",
		"rule_name":   "Tunnel host",
		"action":      "ask",
		"target":      "foo.ngrok-free.app",
		"message":     "Confirm tunnel",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create alert: %d", resp.StatusCode)
	}
	var alert watchtower.AlertRecord
	_ = json.NewDecoder(resp.Body).Decode(&alert)
	resp.Body.Close()
	if alert.ID == "" || !strings.Contains(alert.StepURL, "/s/") {
		t.Fatalf("expected alert with step link, got %+v", alert)
	}

	snapResp := reqJSON("GET", "/app/live/snapshot", nil)
	var snap map[string]any
	_ = json.NewDecoder(snapResp.Body).Decode(&snap)
	snapResp.Body.Close()
	rawSnap, _ := json.Marshal(snap["watchtower_alerts"])
	if !strings.Contains(string(rawSnap), alert.ID) {
		t.Fatalf("expected alert %s in local live snapshot, got %s", alert.ID, string(rawSnap))
	}

	resResp := reqJSON("POST", "/api/watchtower/alerts/"+alert.ID+"/resolve", map[string]string{"decision": "downvote"})
	var resolved watchtower.AlertRecord
	_ = json.NewDecoder(resResp.Body).Decode(&resolved)
	resResp.Body.Close()
	if resolved.Status != watchtower.StatusApprovedDownvoted || resolved.Downvotes != 1 {
		t.Fatalf("expected approved_downvoted + 1 downvote, got %+v", resolved)
	}
}
