//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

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

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestSchemaWatchMarketplaceEndToEnd(t *testing.T) {
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		SessionCompleteQuiet: 25 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unsubscribed org hitting /app/marketplace/schemawatch redirects to catalog; catalog shows SchemaWatch $29/mo.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reqUnsub, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/schemawatch", nil)
	reqUnsub.AddCookie(stepCookie(testOwner))
	resUnsub, err := noRedir.Do(reqUnsub)
	if err != nil {
		t.Fatal(err)
	}
	resUnsub.Body.Close()
	if resUnsub.StatusCode != http.StatusFound || resUnsub.Header.Get("Location") != "/app/marketplace/catalog" {
		t.Fatalf("expected redirect to catalog when unsubscribed, got %d %s", resUnsub.StatusCode, resUnsub.Header.Get("Location"))
	}

	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK || !strings.Contains(catHTML, "LastLook") || !strings.Contains(catHTML, "How AI credits work") {
		t.Fatalf("expected LastLook and credits guide in marketplace catalog, status=%d", catRes.StatusCode)
	}

	// 2. Subscribe to SchemaWatch in local dev mode.
	reqSub, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/schemawatch/subscribe", nil)
	reqSub.AddCookie(stepCookie(testOwner))
	reqSub.Header.Set("Origin", ts.URL)
	resSub, err := noRedir.Do(reqSub)
	if err != nil {
		t.Fatal(err)
	}
	resSub.Body.Close()
	if resSub.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resSub.Header.Get("Location"), "/app/marketplace/schemawatch") {
		t.Fatalf("expected 303 to /app/marketplace/schemawatch, got %d %s", resSub.StatusCode, resSub.Header.Get("Location"))
	}

	// 3. Create & finalize a session containing a breaking route rename, JSON field rename, DROP COLUMN migration, and new env var.
	createBody := `{"run_name":"Migrate orders API to v2","session_id":"sess_sw_e2e","prompt":"Move /v1/orders to /v2/orders and drop legacy_code column","git_repo":"23Step.com","git_branch":"feat/orders-v2","screen_w":1280,"screen_h":800,"scale":1}`
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs", createBody)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()
	if created.RunID == "" {
		t.Fatal("missing run_id")
	}

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "sw_tr_1", RunID: created.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-4-hydrogen", InputTokens: 900, OutputTokens: 300,
			Args: `{"Path":"web-app/internal/api/orders.go","Target":"mux.HandleFunc(\"GET /v1/orders\", s.listOrders)","Replacement":"mux.HandleFunc(\"GET /v2/orders\", s.listOrders)\n_ = os.Getenv(\"ORDERS_V2_SIGNING_KEY\")"}`,
		},
		{
			ID: "sw_tr_2", RunID: created.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "write_file", Model: "gemini-4-hydrogen", InputTokens: 600, OutputTokens: 200,
			Args: `{"Path":"web-app/migrations/040_drop_legacy.sql","Content":"ALTER TABLE orders DROP COLUMN legacy_code;"}`,
		},
	})
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api","exit_code":0,"started_at":"2026-11-25T07:10:00Z","duration_ms":350}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 4. Trigger SchemaWatch synthesis via POST /app/marketplace/schemawatch/sess_sw_e2e/generate.
	genReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/schemawatch/sess_sw_e2e/generate", nil)
	genReq.AddCookie(stepCookie(testOwner))
	genReq.Header.Set("Origin", ts.URL)
	genRes, err := noRedir.Do(genReq)
	if err != nil {
		t.Fatal(err)
	}
	genRes.Body.Close()
	if genRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("generate expected 303, got %d", genRes.StatusCode)
	}

	// 5. Render SchemaWatch interactive reader and verify all 8 sections + inline SVG + breaking findings.
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/schemawatch/sess_sw_e2e", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("schemawatch doc status %d: %s", docRes.StatusCode, docHTML)
	}
	for _, want := range []string{
		"Breaking Contract Change",
		"1. Compatibility Score &amp; Pillar Breakdown",
		"2. Breaking Changes &amp; Contract Risk Alerts",
		"GET /v1/orders",
		"3. API, Schema &amp; Wire Contract Inventory",
		"4. Database Migration &amp; Rollback Safety",
		"DROP COLUMN legacy_code",
		"5. Contract Dependency &amp; Blast-Radius Diagram",
		`class="schemawatch-diagram-svg"`,
		"6. Config, Environment Variable &amp; CLI Flag Drift",
		"ORDERS_V2_SIGNING_KEY",
		"7. Triaged Contract Diffs &amp; Verification Commands",
		"8. Copy-Ready PR Contract &amp; Upgrade Checklist",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("SchemaWatch reader HTML missing %q", want)
		}
	}

	// Verify .json and .md exports.
	jsonRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/schemawatch/sess_sw_e2e.json", "", testOwner)
	jsonBody := readBody(t, jsonRes)
	if jsonRes.StatusCode != http.StatusOK || !strings.Contains(jsonBody, `"verdict":"Breaking Contract Change"`) {
		t.Fatalf("unexpected .json export (%d): %s", jsonRes.StatusCode, jsonBody)
	}
	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/schemawatch/sess_sw_e2e.md", "", testOwner)
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "# SchemaWatch Contract & Migration Report:") {
		t.Fatalf("unexpected .md export (%d): %s", mdRes.StatusCode, mdBody)
	}

	// Verify /app/sessions and /app/runs display the inline SchemaWatch badge!
	sessRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessHTML := readBody(t, sessRes)
	if !strings.Contains(sessHTML, "/app/marketplace/schemawatch/sess_sw_e2e") || !strings.Contains(sessHTML, "SchemaWatch") {
		t.Fatalf("expected SchemaWatch badge on /app/sessions")
	}
	runsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/runs", "", testOwner)
	runsHTML := readBody(t, runsRes)
	if !strings.Contains(runsHTML, "/app/marketplace/schemawatch/sess_sw_e2e") {
		t.Fatalf("expected SchemaWatch badge on /app/runs")
	}

	// 6. Verify RBAC visibility: private check returns 403 to teammate; PATCH visibility=public opens /w/{share_id} anonymously!
	memberRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/schemawatch/sess_sw_e2e", "", testMember)
	memberRes.Body.Close()
	if memberRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for private SchemaWatch check accessed by teammate, got %d", memberRes.StatusCode)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/app/marketplace/schemawatch/sess_sw_e2e", bytes.NewReader([]byte(`{"visibility":"public","discoverability":"org"}`)))
	patchReq.AddCookie(stepCookie(testOwner))
	patchReq.Header.Set("Origin", ts.URL)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRes, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	var patchPayload struct {
		ShareID  string `json:"share_id"`
		ShareURL string `json:"share_url"`
	}
	_ = json.NewDecoder(patchRes.Body).Decode(&patchPayload)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK || patchPayload.ShareID == "" {
		t.Fatalf("expected 200 PATCH with share_id, got %d", patchRes.StatusCode)
	}

	anonRes, err := http.Get(ts.URL + "/w/" + patchPayload.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	anonHTML := readBody(t, anonRes)
	if anonRes.StatusCode != http.StatusOK || !strings.Contains(anonHTML, "Breaking Contract Change") {
		t.Fatalf("expected 200 anonymous public read at /w/%s, got %d", patchPayload.ShareID, anonRes.StatusCode)
	}
}
