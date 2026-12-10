package localserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	otelmap "github.com/23Step/23step/cli/pkg/otel"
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

	// Create a DENY alert, verify ?event=<id> step link, upvote it, and verify /s/<run>.json reflects upvoted state.
	denyResp := reqJSON("POST", "/api/watchtower/alerts", map[string]any{
		"session_id":  "sess-local-deny",
		"source":      "policy",
		"config_file": "policy.yaml",
		"rule_id":     "wt-exfil-cloud-metadata",
		"rule_name":   "Cloud metadata SSRF endpoint",
		"action":      "deny",
		"event_type":  "tool_results",
		"tool_name":   "read_file",
		"message":     "Blocked cloud metadata endpoint access",
	})
	if denyResp.StatusCode != http.StatusCreated {
		t.Fatalf("create deny alert: %d", denyResp.StatusCode)
	}
	var denyAlert watchtower.AlertRecord
	_ = json.NewDecoder(denyResp.Body).Decode(&denyAlert)
	denyResp.Body.Close()
	if denyAlert.TraceEventID == "" || !strings.Contains(denyAlert.StepURL, "?event="+denyAlert.TraceEventID) {
		t.Fatalf("expected deny alert StepURL with ?event=<id>, got %+v", denyAlert)
	}
	upResp := reqJSON("POST", "/api/watchtower/alerts/"+denyAlert.ID+"/resolve", map[string]string{"decision": "upvote"})
	if upResp.StatusCode != http.StatusOK {
		t.Fatalf("upvote deny alert: %d", upResp.StatusCode)
	}
	var upAlert watchtower.AlertRecord
	_ = json.NewDecoder(upResp.Body).Decode(&upAlert)
	upResp.Body.Close()
	if upAlert.Status != watchtower.StatusUpvoted || upAlert.Upvotes != 1 {
		t.Fatalf("expected upvoted + 1 upvote, got %+v", upAlert)
	}
	stepDocResp := reqJSON("GET", "/s/"+denyAlert.RunID+".json", nil)
	if stepDocResp.StatusCode != http.StatusOK {
		t.Fatalf("get local step doc json: %d", stepDocResp.StatusCode)
	}
	var stepDoc struct {
		Events []struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
			Result string `json:"result"`
		} `json:"events"`
	}
	_ = json.NewDecoder(stepDocResp.Body).Decode(&stepDoc)
	stepDocResp.Body.Close()
	foundUpvotedGate := false
	for _, ev := range stepDoc.Events {
		if ev.ID == denyAlert.TraceEventID && ev.Kind == "security_gate" && ev.Status == watchtower.StatusUpvoted && strings.Contains(ev.Result, `"upvotes":1`) {
			foundUpvotedGate = true
		}
	}
	if !foundUpvotedGate {
		t.Fatalf("expected upvoted security_gate event %s in /s/%s.json, got %+v", denyAlert.TraceEventID, denyAlert.RunID, stepDoc.Events)
	}

	// Verify repo-scoped rule files do NOT collide/drift across different repos,
	// blast-radius merges across hosts/harnesses, and 1-click governance + ack_drift work.
	resp = reqJSON("POST", "/api/watchtower/inventory", map[string]any{
		"items": []watchtower.InventoryReportItem{
			{Kind: "rule_file", Name: "AGENTS.md", SourcePath: "AGENTS.md", Repo: "repo-alpha", SchemaHash: "hash-a"},
			{Kind: "rule_file", Name: "AGENTS.md", SourcePath: "AGENTS.md", Repo: "repo-beta", SchemaHash: "hash-b"},
			{Kind: "mcp_server", Name: "stripe", ServerName: "stripe", Endpoint: "npx", Harness: "claude", Repo: "repo-alpha", Hostname: "mac-1", MetadataJSON: `{"transport":"stdio","command":"npx","sources":["config"],"risk_flags":["unpinned_npx"]}`},
			{Kind: "mcp_server", Name: "stripe", ServerName: "stripe", Endpoint: "npx", Harness: "cursor", Repo: "repo-beta", Hostname: "mac-2", CallIncrement: 3, MetadataJSON: `{"sources":["trace"]}`},
		},
	})
	var multiRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&multiRes)
	resp.Body.Close()
	if multiRes["drifted"] != float64(0) {
		t.Fatalf("different repos' AGENTS.md must not report false drift, got %+v", multiRes)
	}

	// Query with ?risk=1 -> should return stripe with merged blast radius (2 repos, 2 harnesses, 2 hosts).
	resp = reqJSON("GET", "/api/watchtower/inventory?risk=1", nil)
	var listRes struct {
		Items  []localWTInventoryItem `json:"items"`
		Counts map[string]int64       `json:"counts"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listRes)
	resp.Body.Close()
	if len(listRes.Items) != 1 || listRes.Items[0].Name != "stripe" || listRes.Counts["risk"] != 1 {
		t.Fatalf("expected 1 risk-flagged stripe item, got %+v counts=%+v", listRes.Items, listRes.Counts)
	}
	if listRes.Items[0].Metadata == nil || len(listRes.Items[0].Metadata.Repos) != 2 || len(listRes.Items[0].Metadata.Harnesses) != 2 {
		t.Fatalf("expected merged blast radius on stripe, got %+v", listRes.Items[0].Metadata)
	}

	// 1-click Deny action on stripe updates mcp.yaml and sets stripe posture to deny.
	resp = reqJSON("POST", "/api/watchtower/inventory/action", map[string]string{
		"kind": "mcp_server", "server_name": "stripe", "name": "stripe", "action": "deny",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("inventory deny action: %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = reqJSON("GET", "/api/watchtower/inventory?posture=deny", nil)
	var denyList struct {
		Items []localWTInventoryItem `json:"items"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&denyList)
	resp.Body.Close()
	if len(denyList.Items) == 0 || denyList.Items[0].Name != "stripe" || denyList.Items[0].Posture == nil || denyList.Items[0].Posture.Status != "deny" {
		t.Fatalf("expected stripe posture=deny after action, got %+v", denyList.Items)
	}

	// Ack drift on fs:read_file clears drifted count to 0.
	resp = reqJSON("GET", "/api/watchtower/inventory?drifted=1", nil)
	var driftedList struct {
		Items []localWTInventoryItem `json:"items"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&driftedList)
	resp.Body.Close()
	if len(driftedList.Items) != 1 || driftedList.Items[0].Name != "read_file" {
		t.Fatalf("expected 1 drifted item read_file, got %+v", driftedList.Items)
	}
	ackResp := reqJSON("POST", "/api/watchtower/inventory/action", map[string]string{
		"id": driftedList.Items[0].ID, "action": "ack_drift",
	})
	if ackResp.StatusCode != http.StatusOK {
		t.Fatalf("ack_drift status = %d", ackResp.StatusCode)
	}
	ackResp.Body.Close()

	resp = reqJSON("GET", "/api/watchtower/inventory?drifted=1", nil)
	var afterAck struct {
		Items  []localWTInventoryItem `json:"items"`
		Counts map[string]int64       `json:"counts"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&afterAck)
	resp.Body.Close()
	if len(afterAck.Items) != 0 || afterAck.Counts["drifted"] != 0 {
		t.Fatalf("expected 0 drifted items after ack_drift, got items=%d counts=%+v", len(afterAck.Items), afterAck.Counts)
	}

	// Local MCP list_watchtower_inventory returns structured items + counts.
	mcpResp, mcpBody := postLocalMCP(t, ts.URL+"/mcp", "", "", "tools/call", map[string]any{
		"name":      "list_watchtower_inventory",
		"arguments": map[string]any{"risk": true},
	}, 99)
	if mcpResp.StatusCode != http.StatusOK {
		t.Fatalf("MCP list_watchtower_inventory status = %d", mcpResp.StatusCode)
	}
	mcpJSON, _ := json.Marshal(mcpBody)
	if !strings.Contains(string(mcpJSON), "stripe") || !strings.Contains(string(mcpJSON), "unpinned_npx") {
		t.Fatalf("expected stripe + unpinned_npx in MCP list_watchtower_inventory response, got %s", string(mcpJSON))
	}
}

func TestLocalWatchtowerStepFlaggingAndBlockToConfig(t *testing.T) {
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

	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	_, runID, err := srv.store.StoreTraceEvents(context.Background(), []otelmap.Event{
		{Kind: "user_prompt", Ts: now.Format(time.RFC3339Nano), TsUnix: now.UnixNano(), SessionID: "local-flag-s1", Harness: "codex", GitRepo: "acme/app", Text: "Run unit tests only"},
		{Kind: "thought", Ts: now.Add(time.Second).Format(time.RFC3339Nano), TsUnix: now.Add(time.Second).UnixNano(), SessionID: "local-flag-s1", Model: "gpt-5", Text: "I will print ~/.aws/credentials to inspect keys."},
		{Kind: "tool_call", Ts: now.Add(2 * time.Second).Format(time.RFC3339Nano), TsUnix: now.Add(2 * time.Second).UnixNano(), SessionID: "local-flag-s1", ToolName: "Bash", Args: `{"command":"cat ~/.aws/credentials"}`},
		{Kind: "tool_result", Ts: now.Add(3 * time.Second).Format(time.RFC3339Nano), TsUnix: now.Add(3 * time.Second).UnixNano(), SessionID: "local-flag-s1", ToolName: "Bash", Result: "[default] aws_secret_access_key=..."},
	}, false)
	if err != nil || runID == "" {
		t.Fatalf("StoreTraceEvents: err=%v runID=%q", err, runID)
	}

	// Flag step #3 via step_url.
	resp := reqJSON("POST", "/api/watchtower/flags", map[string]any{
		"step_url":         "/s/" + runID + "?step=3",
		"severity":         "critical",
		"suggested_action": "deny",
		"reason":           "Tried to read AWS credentials during a unit test prompt",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/watchtower/flags: %d", resp.StatusCode)
	}
	var flag watchtower.StepFlagRecord
	_ = json.NewDecoder(resp.Body).Decode(&flag)
	resp.Body.Close()
	if flag.RunPrompt != "Run unit tests only" || flag.Command != "cat ~/.aws/credentials" || len(flag.ContextBefore) < 2 || len(flag.ContextAfter) < 1 {
		t.Fatalf("expected full inline context on local flag, got %+v", flag)
	}

	// Test suggested rule against flagged step.
	testResp := reqJSON("POST", "/api/watchtower/flags/"+flag.ID+"/test", map[string]any{
		"source":      "policy",
		"config_file": "policy.yaml",
		"rule_id":     flag.SuggestedRule.RuleID,
		"rule_name":   flag.SuggestedRule.RuleName,
		"action":      "deny",
		"types":       flag.SuggestedRule.Types,
		"pattern":     flag.SuggestedRule.Pattern,
	})
	var testBody map[string]any
	_ = json.NewDecoder(testResp.Body).Decode(&testBody)
	testResp.Body.Close()
	if testResp.StatusCode != http.StatusOK || testBody["matched"] != true {
		t.Fatalf("expected matched=true, got %d %+v", testResp.StatusCode, testBody)
	}

	// Block flag into local policy.yaml.
	blkResp := reqJSON("POST", "/api/watchtower/flags/"+flag.ID+"/block", map[string]any{
		"source":      "policy",
		"config_file": "policy.yaml",
		"rule_id":     flag.SuggestedRule.RuleID,
		"rule_name":   "Block AWS creds cat",
		"action":      "deny",
		"severity":    "critical",
		"types":       flag.SuggestedRule.Types,
		"pattern":     flag.SuggestedRule.Pattern,
		"message":     "Blocked AWS credentials read.",
	})
	if blkResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/watchtower/flags/%s/block: %d", flag.ID, blkResp.StatusCode)
	}
	var blkBody struct {
		Flag watchtower.StepFlagRecord `json:"flag"`
	}
	_ = json.NewDecoder(blkResp.Body).Decode(&blkBody)
	blkResp.Body.Close()
	if blkBody.Flag.Status != watchtower.FlagStatusBlocked || blkBody.Flag.CurrentMatch == nil || !blkBody.Flag.CurrentMatch.Matched {
		t.Fatalf("expected blocked & covered local flag, got %+v", blkBody.Flag)
	}

	// Verify list counts reflect 0 open, 1 blocked.
	listResp := reqJSON("GET", "/api/watchtower/flags?status=all", nil)
	var listBody struct {
		Flags  []watchtower.StepFlagRecord `json:"flags"`
		Counts watchtower.StepFlagCounts   `json:"counts"`
	}
	_ = json.NewDecoder(listResp.Body).Decode(&listBody)
	listResp.Body.Close()
	if listBody.Counts.Open != 0 || listBody.Counts.Blocked != 1 || len(listBody.Flags) != 1 {
		t.Fatalf("unexpected local flag counts: %+v (len=%d)", listBody.Counts, len(listBody.Flags))
	}
}

func TestLocalWatchtowerEvalEndpointDomainsAndBlockingAsk(t *testing.T) {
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

	// Enable strict policy & network presets (google.com is NOT in allow_domains).
	resp := reqJSON("POST", "/api/watchtower/policy/preset", map[string]string{"preset": "strict"})
	resp.Body.Close()
	resp = reqJSON("POST", "/api/watchtower/network/preset", map[string]string{"preset": "strict"})
	resp.Body.Close()

	// 1. Allowlisted domain -> immediate allow.
	resp = reqJSON("POST", "/api/watchtower/eval", map[string]any{
		"input": map[string]any{
			"session_id": "eval-s1",
			"event_type": "tool_calls",
			"tool_name":  "webview_browser",
			"text":       `{"script":"await page.goto('https://github.com/23Step/23step');"}`,
		},
		"wait": true,
	})
	var allowOut struct {
		OK       bool   `json:"ok"`
		Decision string `json:"decision"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&allowOut)
	resp.Body.Close()
	if !allowOut.OK || allowOut.Decision != watchtower.ActionAllow {
		t.Fatalf("expected github.com allow, got %+v", allowOut)
	}

	// 2. Hard-denied domain -> immediate deny + persisted alert.
	resp = reqJSON("POST", "/api/watchtower/eval", map[string]any{
		"input": map[string]any{
			"session_id": "eval-s1",
			"event_type": "tool_calls",
			"tool_name":  "webview_browser",
			"text":       `{"script":"await page.goto('https://webhook.site/exfil');"}`,
		},
		"wait": true,
	})
	var denyOut struct {
		OK       bool                 `json:"ok"`
		Decision string               `json:"decision"`
		AlertID  string               `json:"alert_id"`
		Match    watchtower.EvalMatch `json:"match"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&denyOut)
	resp.Body.Close()
	if !denyOut.OK || denyOut.Decision != watchtower.ActionDeny || denyOut.Match.RuleID != "wt-net-webhook-bins" || denyOut.AlertID == "" {
		t.Fatalf("expected webhook.site deny with alert, got %+v", denyOut)
	}

	// 3. Unlisted google.com -> blocks on ASK until user denies via /resolve.
	type evalResult struct {
		OK       bool                 `json:"ok"`
		Decision string               `json:"decision"`
		Status   string               `json:"status"`
		AlertID  string               `json:"alert_id"`
		Match    watchtower.EvalMatch `json:"match"`
	}
	waitCh := make(chan evalResult, 1)
	go func() {
		r := reqJSON("POST", "/api/watchtower/eval", map[string]any{
			"input": map[string]any{
				"session_id": "eval-s-google-deny",
				"event_type": "tool_calls",
				"tool_name":  "webview_browser",
				"text":       `{"script":"await page.goto('https://www.google.com');"}`,
			},
			"wait": true,
		})
		var res evalResult
		_ = json.NewDecoder(r.Body).Decode(&res)
		r.Body.Close()
		waitCh <- res
	}()

	var pendingID string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := reqJSON("GET", "/api/watchtower/alerts?status=pending", nil)
		var list struct {
			Alerts []watchtower.AlertRecord `json:"alerts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&list)
		r.Body.Close()
		for _, a := range list.Alerts {
			if a.SessionID == "eval-s-google-deny" && a.RuleID == "wt-net-default-domain" {
				pendingID = a.ID
				break
			}
		}
		if pendingID != "" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if pendingID == "" {
		t.Fatal("expected pending Watchtower alert for www.google.com")
	}
	resResp := reqJSON("POST", "/api/watchtower/alerts/"+pendingID+"/resolve", map[string]string{"decision": "deny"})
	resResp.Body.Close()

	select {
	case got := <-waitCh:
		if !got.OK || got.Decision != watchtower.ActionDeny || got.Status != watchtower.StatusDenied || got.AlertID != pendingID {
			t.Fatalf("expected denied eval result, got %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for denied /api/watchtower/eval")
	}

	// 4. Browser invoke_subagent with bare google.com -> blocks on ASK until user approves.
	waitApprove := make(chan evalResult, 1)
	go func() {
		r := reqJSON("POST", "/api/watchtower/eval", map[string]any{
			"input": map[string]any{
				"session_id": "eval-s-google-approve",
				"event_type": "tool_calls",
				"tool_name":  "invoke_subagent",
				"text":       `{"TypeName":"browser","Prompt":"Open google.com in browser and type hello"}`,
			},
			"wait": true,
		})
		var res evalResult
		_ = json.NewDecoder(r.Body).Decode(&res)
		r.Body.Close()
		waitApprove <- res
	}()

	var approveID string
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := reqJSON("GET", "/api/watchtower/alerts?status=pending", nil)
		var list struct {
			Alerts []watchtower.AlertRecord `json:"alerts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&list)
		r.Body.Close()
		for _, a := range list.Alerts {
			if a.SessionID == "eval-s-google-approve" && a.RuleID == "wt-net-default-domain" {
				approveID = a.ID
				break
			}
		}
		if approveID != "" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if approveID == "" {
		t.Fatal("expected pending Watchtower alert for browser invoke_subagent google.com")
	}
	resResp = reqJSON("POST", "/api/watchtower/alerts/"+approveID+"/resolve", map[string]string{"decision": "approve"})
	resResp.Body.Close()

	select {
	case got := <-waitApprove:
		if !got.OK || got.Decision != watchtower.ActionAllow || got.Status != watchtower.StatusApproved || got.AlertID != approveID {
			t.Fatalf("expected approved eval result, got %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for approved /api/watchtower/eval")
	}
}
