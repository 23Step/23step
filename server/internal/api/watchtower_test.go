package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/watchtower"
)

func TestWatchtowerAdminRBACPresetsAlertsVotesAndInventory(t *testing.T) {
	adminEmail := "admin@wt.example"
	memberEmail := "member@wt.example"
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: adminEmail, Team: memberEmail,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h := srv.Handler()
	ctx := context.Background()

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, adminEmail)
	if err != nil || ownerP.OrgID == "" {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	orgID := ownerP.OrgID
	exp := time.Now().Add(time.Hour)
	adminCookie := &http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), adminEmail, exp)}
	memberCookie := &http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), memberEmail, exp)}
	orgCookie := &http.Cookie{Name: activeOrgCookie, Value: orgID}
	adminCSRF := srv.csrfToken(adminEmail)
	memberCSRF := srv.csrfToken(memberEmail)

	doReq := func(method, path string, body any, cookie *http.Cookie, csrf string, extraHeaders ...[2]string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
			req.AddCookie(orgCookie)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		for _, kv := range extraHeaders {
			req.Header.Set(kv[0], kv[1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Both member and admin can view /app/watchtower & GET /api/watchtower/config.
	if rec := doReq("GET", "/app/watchtower", nil, memberCookie, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Watchtower") {
		t.Fatalf("member GET /app/watchtower: code=%d", rec.Code)
	}
	cfgRec := doReq("GET", "/api/watchtower/config", nil, memberCookie, "")
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("member GET /api/watchtower/config: %d %s", cfgRec.Code, cfgRec.Body.String())
	}
	var cfgResp struct {
		watchtower.ConfigBundle
		ParsedPolicy *watchtower.PolicyFile `json:"parsed_policy"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatal(err)
	}
	if cfgResp.PolicyPreset != watchtower.PresetOff || cfgResp.NetworkPreset != watchtower.PresetOff || cfgResp.CanManage {
		t.Fatalf("expected default off preset & read-only for member, got %+v", cfgResp.ConfigBundle)
	}
	if len(cfgResp.NetworkFiles) != 4 {
		t.Fatalf("expected 4 separate modular network config files, got %d", len(cfgResp.NetworkFiles))
	}

	// ETag 304 check.
	etag := cfgRec.Header().Get("ETag")
	if rec := doReq("GET", "/api/watchtower/config", nil, memberCookie, "", [2]string{"If-None-Match", etag}); rec.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching ETag %s, got %d", etag, rec.Code)
	}

	// 2. Non-admin member gets 403 Forbidden on ALL write endpoints.
	for _, tc := range []struct {
		m, p string
		b    any
	}{
		{"POST", "/api/watchtower/policy/preset", map[string]string{"preset": "balanced"}},
		{"PUT", "/api/watchtower/policy", map[string]string{"policy_yaml": "version: 1\nmode: off\nrules: []\n"}},
		{"POST", "/api/watchtower/network/preset", map[string]string{"preset": "balanced"}},
		{"PUT", "/api/watchtower/network/domains.yaml", map[string]string{"kind": "domains", "content": "version: 1\nenabled: true\nrules: []\n"}},
		{"POST", "/api/watchtower/rule-action", map[string]string{"source": "policy", "config_file": "policy.yaml", "rule_id": "x", "action": "remove_rule"}},
		{"POST", "/api/watchtower/inventory/action", map[string]string{"kind": "mcp_server", "server_name": "github", "name": "github", "action": "deny"}},
	} {
		if rec := doReq(tc.m, tc.p, tc.b, memberCookie, memberCSRF); rec.Code != http.StatusForbidden {
			t.Fatalf("member %s %s expected 403, got %d: %s", tc.m, tc.p, rec.Code, rec.Body.String())
		}
	}

	// 3. Admin applies balanced policy & network presets + creates/deletes custom network file.
	if rec := doReq("POST", "/api/watchtower/policy/preset", map[string]string{"preset": "balanced"}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin apply policy preset: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq("POST", "/api/watchtower/network/preset", map[string]string{"preset": "balanced"}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin apply network preset: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq("PUT", "/api/watchtower/network/domains-custom.yaml", map[string]string{
		"kind": "domains", "content": "version: 1\nenabled: true\nrules: []\n",
	}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin create custom network file: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq("DELETE", "/api/watchtower/network/domains-custom.yaml", nil, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin delete custom network file: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Invalid regex is rejected.
	if rec := doReq("PUT", "/api/watchtower/policy", map[string]string{
		"policy_yaml": "version: 1\nmode: custom\nrules:\n  - id: bad\n    action: ask\n    types: [prompts]\n    pattern: '[unclosed'\n",
	}, adminCookie, adminCSRF); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid regex, got %d", rec.Code)
	}

	// 5. Passive inventory upsert + schema drift detection.
	invRec := doReq("POST", "/api/watchtower/inventory", map[string]any{
		"items": []watchtower.InventoryReportItem{
			{Kind: watchtower.InvMCPServer, Name: "github", ServerName: "github", Harness: "claude", CallIncrement: 1},
			{Kind: watchtower.InvMCPTool, Name: "get_issue", ServerName: "github", SchemaHash: "aaa111", Harness: "claude", CallIncrement: 2},
			{Kind: watchtower.InvSkill, Name: "deploy", SourcePath: ".agents/skills/deploy/SKILL.md", Harness: "antigravity", CallIncrement: 1},
		},
	}, memberCookie, memberCSRF)
	if invRec.Code != http.StatusOK {
		t.Fatalf("inventory upsert: %d %s", invRec.Code, invRec.Body.String())
	}
	// Second upsert with mutated schema hash records drift.
	driftRec := doReq("POST", "/api/watchtower/inventory", map[string]any{
		"items": []watchtower.InventoryReportItem{
			{Kind: watchtower.InvMCPTool, Name: "get_issue", ServerName: "github", SchemaHash: "bbb222", Harness: "claude", CallIncrement: 1},
		},
	}, memberCookie, memberCSRF)
	if driftRec.Code != http.StatusOK || !strings.Contains(driftRec.Body.String(), `"drifted":1`) {
		t.Fatalf("expected drifted:1, got %d %s", driftRec.Code, driftRec.Body.String())
	}

	// 6. Create ASK alert -> creates linked security_gate step event -> appears in /app/live/snapshot -> downvote approves once + increments downvote count!
	askRec := doReq("POST", "/api/watchtower/alerts", map[string]any{
		"session_id":    "sess-wt-1",
		"source":        "policy",
		"config_file":   "policy.yaml",
		"rule_id":       "wt-git-no-verify",
		"rule_name":     "Bypass Git hooks",
		"action":        "ask",
		"event_type":    "shell_commands",
		"tool_name":     "Bash",
		"message":       "Confirm --no-verify",
		"match_preview": "git commit --no-verify -m wip",
		"harness":       "claude",
	}, memberCookie, memberCSRF)
	if askRec.Code != http.StatusCreated {
		t.Fatalf("create ASK alert: %d %s", askRec.Code, askRec.Body.String())
	}
	var askAlert watchtower.AlertRecord
	_ = json.Unmarshal(askRec.Body.Bytes(), &askAlert)
	if askAlert.Status != watchtower.StatusPending || askAlert.RunID == "" || askAlert.TraceEventID == "" || !strings.Contains(askAlert.StepURL, "/s/") {
		t.Fatalf("expected pending alert with linked step URL & security_gate event, got %+v", askAlert)
	}

	// Verify security_gate event appears in live snapshot watchtower_alerts.
	snapRec := doReq("GET", "/app/live/snapshot", nil, memberCookie, "")
	if snapRec.Code != http.StatusOK || !strings.Contains(snapRec.Body.String(), askAlert.ID) {
		t.Fatalf("expected alert %s in /app/live/snapshot: %d", askAlert.ID, snapRec.Code)
	}

	// Downvote on ASK -> approves once (approved_downvoted) AND increments downvotes = 1.
	resRec := doReq("POST", "/api/watchtower/alerts/"+askAlert.ID+"/resolve", map[string]string{"decision": "downvote"}, memberCookie, memberCSRF)
	if resRec.Code != http.StatusOK {
		t.Fatalf("downvote ASK alert: %d %s", resRec.Code, resRec.Body.String())
	}
	var resolvedAsk watchtower.AlertRecord
	_ = json.Unmarshal(resRec.Body.Bytes(), &resolvedAsk)
	if resolvedAsk.Status != watchtower.StatusApprovedDownvoted || resolvedAsk.Downvotes != 1 {
		t.Fatalf("expected approved_downvoted + 1 downvote, got %+v", resolvedAsk)
	}

	// 7. Create DENY alert -> upvote increments upvotes = 1 (signal to loosen DENY -> ASK).
	denyRec := doReq("POST", "/api/watchtower/alerts", map[string]any{
		"session_id":    "sess-wt-1",
		"source":        "policy",
		"config_file":   "policy.yaml",
		"rule_id":       "wt-git-force-push",
		"rule_name":     "Force push",
		"action":        "deny",
		"event_type":    "shell_commands",
		"match_preview": "git push --force origin main",
	}, memberCookie, memberCSRF)
	if denyRec.Code != http.StatusCreated {
		t.Fatalf("create DENY alert: %d %s", denyRec.Code, denyRec.Body.String())
	}
	var denyAlert watchtower.AlertRecord
	_ = json.Unmarshal(denyRec.Body.Bytes(), &denyAlert)
	upRec := doReq("POST", "/api/watchtower/alerts/"+denyAlert.ID+"/resolve", map[string]string{"decision": "upvote"}, memberCookie, memberCSRF)
	if upRec.Code != http.StatusOK {
		t.Fatalf("upvote DENY alert: %d %s", upRec.Code, upRec.Body.String())
	}
	var resolvedDeny watchtower.AlertRecord
	_ = json.Unmarshal(upRec.Body.Bytes(), &resolvedDeny)
	if resolvedDeny.Status != watchtower.StatusUpvoted || resolvedDeny.Upvotes != 1 {
		t.Fatalf("expected upvoted + 1 upvote, got %+v", resolvedDeny)
	}

	// Verify GET /api/watchtower/votes returns both aggregated votes with linked step URLs.
	votesRec := doReq("GET", "/api/watchtower/votes", nil, memberCookie, "")
	if votesRec.Code != http.StatusOK || !strings.Contains(votesRec.Body.String(), "wt-git-no-verify") || !strings.Contains(votesRec.Body.String(), "wt-git-force-push") {
		t.Fatalf("unexpected votes response: %d %s", votesRec.Code, votesRec.Body.String())
	}

	// Verify linked security_gate trace event is stored on the run and updated to approved_downvoted.
	stepEvents, err := srv.accounts.ListTraceEvents(ctx, orgID, askAlert.RunID)
	if err != nil {
		t.Fatal(err)
	}
	foundGate := false
	for _, ev := range stepEvents {
		if ev.ID == askAlert.TraceEventID && ev.Kind == "security_gate" && ev.Status == watchtower.StatusApprovedDownvoted {
			foundGate = true
		}
	}
	if !foundGate {
		t.Fatalf("expected updated security_gate trace event on run %s, got %+v", askAlert.RunID, stepEvents)
	}

	// 8. Admin relaxes DENY -> ASK and removes downvoted ASK rule via rule-action.
	if rec := doReq("POST", "/api/watchtower/rule-action", map[string]string{
		"source": "policy", "config_file": "policy.yaml", "rule_id": "wt-git-force-push", "action": "change_to_ask",
	}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin change_to_ask: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq("POST", "/api/watchtower/rule-action", map[string]string{
		"source": "policy", "config_file": "policy.yaml", "rule_id": "wt-git-no-verify", "action": "remove_rule",
	}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin remove_rule: %d %s", rec.Code, rec.Body.String())
	}

	// 9. Second teammate reports the same github server + drift ack & 1-click inventory governance.
	if rec := doReq("POST", "/api/watchtower/inventory", map[string]any{
		"items": []watchtower.InventoryReportItem{
			{Kind: watchtower.InvMCPServer, Name: "github", ServerName: "github", Harness: "cursor", Repo: "acme/web", Hostname: "laptop-2", MetadataJSON: `{"transport":"stdio","command":"npx","sources":["config"],"risk_flags":["unpinned_npx"]}`},
		},
	}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin inventory upsert: %d %s", rec.Code, rec.Body.String())
	}
	invListRec := doReq("GET", "/api/watchtower/inventory?kind=mcp_server", nil, memberCookie, "")
	if invListRec.Code != http.StatusOK || !strings.Contains(invListRec.Body.String(), "admin@wt.example") || !strings.Contains(invListRec.Body.String(), "member@wt.example") || !strings.Contains(invListRec.Body.String(), "unpinned_npx") {
		t.Fatalf("expected merged teammate users & risk_flags in inventory list, got %d %s", invListRec.Code, invListRec.Body.String())
	}
	if rec := doReq("POST", "/api/watchtower/inventory/action", map[string]string{
		"kind": "mcp_server", "server_name": "github", "name": "github", "action": "deny",
	}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin inventory deny: %d %s", rec.Code, rec.Body.String())
	}
	postDenyRec := doReq("GET", "/api/watchtower/inventory?posture=deny", nil, memberCookie, "")
	if postDenyRec.Code != http.StatusOK || !strings.Contains(postDenyRec.Body.String(), `"name":"github"`) {
		t.Fatalf("expected github posture=deny after inventory action, got %d %s", postDenyRec.Code, postDenyRec.Body.String())
	}
	driftedRec := doReq("GET", "/api/watchtower/inventory?drifted=1", nil, memberCookie, "")
	var driftedPayload struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	_ = json.Unmarshal(driftedRec.Body.Bytes(), &driftedPayload)
	if len(driftedPayload.Items) != 1 {
		t.Fatalf("expected 1 drifted item before ack, got %s", driftedRec.Body.String())
	}
	if rec := doReq("POST", "/api/watchtower/inventory/action", map[string]string{
		"id": driftedPayload.Items[0].ID, "action": "ack_drift",
	}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin ack_drift: %d %s", rec.Code, rec.Body.String())
	}
	afterAckRec := doReq("GET", "/api/watchtower/inventory?drifted=1", nil, memberCookie, "")
	if !strings.Contains(afterAckRec.Body.String(), `"drifted":0`) {
		t.Fatalf("expected drifted:0 after ack_drift, got %s", afterAckRec.Body.String())
	}
}
