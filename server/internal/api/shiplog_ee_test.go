//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestShipLogMultiAudienceReleaseWindowAndStandaloneSharingWithoutRawRuns(t *testing.T) {
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		SessionCompleteQuiet: 20 * time.Millisecond,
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_shiplog_1", "sub_base_pro_sl"); err != nil {
		t.Fatal(err)
	}

	callJSON := func(email, method, path, payload string) (int, map[string]any) {
		t.Helper()
		req, nerr := http.NewRequest(method, ts.URL+path, strings.NewReader(payload))
		if nerr != nil {
			t.Fatal(nerr)
		}
		if email != "" {
			req.AddCookie(stepCookie(email))
			req.Header.Set("Origin", ts.URL)
		}
		req.Header.Set("Accept", "application/json")
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	// 1. Verify Marketplace Catalog lists consolidated ShipLog ($29/mo, 5 free/mo on Pro & Team, Shareable without exposing raw runs).
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		"ShipLog",
		"How AI credits work",
		"1 AI credit / release",
		"Shareable without exposing raw runs",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}

	// 2. Subscribe to ShipLog and confirm base Pro subscription stays untouched.
	if code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/shiplog/subscribe", ""); code != http.StatusOK {
		t.Fatalf("subscribe shiplog status = %d", code)
	}
	orgAfterSub, err := srv.accounts.Org(ctx, pOwner.OrgID)
	if err != nil || orgAfterSub.Plan != "pro" || orgAfterSub.StripeSub != "sub_base_pro_sl" {
		t.Fatalf("base plan disturbed after ShipLog subscribe: %+v err=%v", orgAfterSub, err)
	}

	// 3. Record Session 1 (Feature launch with UI frame, SQL migration, env var, HTTP route, and git push) — keeping raw run PRIVATE!
	cRes1 := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Ship Team Analytics Export v2.1.0","session_id":"sess_ship_feat_1","prompt":"Add team analytics CSV export and live dashboard route","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created1 contract.CreateRunResponse
	_ = json.NewDecoder(cRes1.Body).Decode(&created1)
	cRes1.Body.Close()

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "tr_sl_1", RunID: created1.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-4-hydrogen", InputTokens: 1800, OutputTokens: 700,
			Args: `{"Path":"web-app/internal/api/analytics_http.go","Replacement":"mux.HandleFunc(\"GET /app/analytics/export\", s.analyticsExport)\nv := os.Getenv(\"STEP23_ANALYTICS_BUCKET\")\nCREATE TABLE IF NOT EXISTS analytics_exports"}`,
		},
	})

	img := image.NewNRGBA(image.Rect(0, 0, 400, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 400; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 240, G: 246, B: 252, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	rawPNG := pngBuf.Bytes()

	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created1.RunID+"/frames",
		`{"frames":[{"seq":1,"trigger":"click","ts":"2026-11-25T02:00:00Z","x":64,"y":64,"window_title":"Team Analytics — internal.owner@23step.com","app":"Chrome","url":"https://app.23step.com/app/analytics","description":"Analytics launch screen signed in as internal.owner@23step.com"}]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	if len(fOut.Frames) == 1 {
		putReq, _ := http.NewRequest(http.MethodPut, fOut.Frames[0].UploadURL, bytes.NewReader(rawPNG))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		if putRes, perr := http.DefaultClient.Do(putReq); perr == nil {
			putRes.Body.Close()
		}
	}
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created1.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api -run TestAnalyticsExport","exit_code":0,"started_at":"2026-11-25T02:01:00Z","duration_ms":420}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created1.RunID+"/commands",
		`{"seq":2,"command":"git push origin main","exit_code":0,"started_at":"2026-11-25T02:01:10Z","duration_ms":810}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Record Session 2 (Bug fix merged via gh pr merge) on the same repo/branch for Release Window Rollup.
	cRes2 := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Fix CSV Timezone Header Formatting","session_id":"sess_ship_fix_2","prompt":"Fix timezone header formatting on exported CSVs","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created2 contract.CreateRunResponse
	_ = json.NewDecoder(cRes2.Body).Decode(&created2)
	cRes2.Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created2.RunID+"/commands",
		`{"seq":1,"command":"gh pr merge 42 --squash","exit_code":0,"started_at":"2026-11-25T02:05:00Z","duration_ms":600}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created2.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 4. Generate ShipLog release notes for both sessions.
	if code, out := callJSON(testOwner, http.MethodPost, "/app/marketplace/shiplog/sess_ship_feat_1/generate", ""); code != http.StatusAccepted {
		t.Fatalf("shiplog generate 1 status = %d (%+v)", code, out)
	}
	if code, out := callJSON(testOwner, http.MethodPost, "/app/marketplace/shiplog/sess_ship_fix_2/generate", ""); code != http.StatusAccepted {
		t.Fatalf("shiplog generate 2 status = %d (%+v)", code, out)
	}

	// 5. Verify multi-audience HTML reader + Customer/Enablement/Engineering Markdown exports.
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/shiplog/sess_ship_feat_1", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("shiplog doc status %d", docRes.StatusCode)
	}
	for _, want := range []string{
		"Customer Changelog",
		"Sales &amp; Support Demo",
		"Technical Upgrade Notes",
		"Cleaned Visual Launch Highlights",
		"STEP23_ANALYTICS_BUCKET",
		"GET /app/analytics/export",
		"v2.1.0",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("shiplog doc HTML missing %q", want)
		}
	}

	custMDRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/shiplog/sess_ship_feat_1.customer.md", "", testOwner)
	custMD := readBody(t, custMDRes)
	if custMDRes.StatusCode != http.StatusOK || !strings.Contains(custMD, "What's New") {
		t.Fatalf("unexpected customer.md (%d): %s", custMDRes.StatusCode, custMD)
	}
	if strings.Contains(custMD, "analytics_http.go") {
		t.Fatalf("customer.md leaked internal source file path: %s", custMD)
	}

	engMDRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/shiplog/sess_ship_feat_1.engineering.md", "", testOwner)
	engMD := readBody(t, engMDRes)
	if engMDRes.StatusCode != http.StatusOK || !strings.Contains(engMD, "STEP23_ANALYTICS_BUCKET") || !strings.Contains(engMD, "CREATE TABLE IF NOT EXISTS analytics_exports") {
		t.Fatalf("unexpected engineering.md (%d): %s", engMDRes.StatusCode, engMD)
	}

	// 6. Verify Release Window Rollup groups both merged sessions across 23Step.com@main!
	winRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/shiplog?tab=window&repo=23Step.com&branch=main&window=7d&push_only=1", "", testOwner)
	winHTML := readBody(t, winRes)
	if winRes.StatusCode != http.StatusOK {
		t.Fatalf("shiplog window status %d", winRes.StatusCode)
	}
	for _, want := range []string{
		"MULTI-SESSION RELEASE PACKET",
		"Ship Team Analytics Export v2.1.0",
		"Fix CSV Timezone Header Formatting",
	} {
		if !strings.Contains(winHTML, want) {
			t.Fatalf("release window HTML missing %q", want)
		}
	}

	rollupMDRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/shiplog/rollup.md?audience=customer&repo=23Step.com&push_only=1", "", testOwner)
	rollupMD := readBody(t, rollupMDRes)
	if rollupMDRes.StatusCode != http.StatusOK || !strings.Contains(rollupMD, "Ship Team Analytics Export") || !strings.Contains(rollupMD, "Fix CSV Timezone Header Formatting") {
		t.Fatalf("unexpected rollup.md (%d): %s", rollupMDRes.StatusCode, rollupMD)
	}

	// 7. Share ShipLog entry publicly via /r/{shareID} while raw run stays PRIVATE ("Shareable without raw runs").
	pCode, pOut := callJSON(testOwner, http.MethodPatch, "/app/marketplace/shiplog/sess_ship_feat_1", `{"visibility":"public"}`)
	if pCode != http.StatusOK {
		t.Fatalf("patch shiplog visibility status=%d (%+v)", pCode, pOut)
	}
	shareID, _ := pOut["share_id"].(string)
	if shareID == "" {
		t.Fatalf("expected non-empty share_id in patch response: %+v", pOut)
	}

	// Anonymous external viewer CAN read /r/{shareID} and sees ZERO raw session/run links or internal file paths!
	anonDocRes, err := http.Get(ts.URL + "/r/" + shareID)
	if err != nil {
		t.Fatal(err)
	}
	anonHTML := readBody(t, anonDocRes)
	if anonDocRes.StatusCode != http.StatusOK {
		t.Fatalf("anonymous /r/%s status = %d", shareID, anonDocRes.StatusCode)
	}
	if strings.Contains(anonHTML, "/app/sessions/") || strings.Contains(anonHTML, "analytics_http.go") {
		t.Fatalf("anonymous /r/%s leaked internal session replay link or file path", shareID)
	}

	// Anonymous external viewer CAN fetch the cleaned share-safe visual launch card (X-23step-Redacted: baked)!
	if strings.Contains(anonHTML, "STEP23_ANALYTICS_BUCKET") || strings.Contains(anonHTML, "shiplog-engineering-md") {
		t.Fatalf("anonymous /r/%s HTML leaked engineering markdown or hidden textarea", shareID)
	}
	for _, leakPath := range []string{
		"/r/" + shareID + ".engineering.md",
		"/r/" + shareID + ".enablement.md",
		"/r/" + shareID + ".md?audience=engineering",
		"/r/" + shareID + ".md",
		"/r/" + shareID + ".json",
	} {
		leakRes, lerr := http.Get(ts.URL + leakPath)
		if lerr != nil {
			t.Fatal(lerr)
		}
		leakBody := readBody(t, leakRes)
		if strings.Contains(leakBody, "STEP23_ANALYTICS_BUCKET") || strings.Contains(leakBody, "CREATE TABLE IF NOT EXISTS analytics_exports") {
			t.Fatalf("anonymous %s leaked engineering notes (%d): %s", leakPath, leakRes.StatusCode, leakBody)
		}
	}

	anonFrameRes, err := http.Get(ts.URL + "/r/" + shareID + "/frames/" + created1.RunID + "/1")
	if err != nil {
		t.Fatal(err)
	}
	frameBytes, _ := io.ReadAll(anonFrameRes.Body)
	anonFrameRes.Body.Close()
	if anonFrameRes.StatusCode != http.StatusOK || anonFrameRes.Header.Get("X-23step-Redacted") != "baked" || len(frameBytes) == 0 {
		t.Fatalf("expected baked share-safe JPEG on /r/%s/frames, got status=%d hdr=%q len=%d",
			shareID, anonFrameRes.StatusCode, anonFrameRes.Header.Get("X-23step-Redacted"), len(frameBytes))
	}

	// Anonymous external viewer CANNOT access the underlying raw private run or raw run frame!
	rawRunRes, err := http.Get(ts.URL + "/runs/" + created1.RunID)
	if err != nil {
		t.Fatal(err)
	}
	rawRunRes.Body.Close()
	if rawRunRes.StatusCode == http.StatusOK {
		t.Fatalf("raw private run %s must NOT be accessible anonymously when only ShipLog note is shared!", created1.RunID)
	}
	rawFrameRes, err := http.Get(ts.URL + "/runs/" + created1.RunID + "/frames/1")
	if err != nil {
		t.Fatal(err)
	}
	rawFrameRes.Body.Close()
	if rawFrameRes.StatusCode == http.StatusOK {
		t.Fatalf("raw private run frame %s/1 must NOT be accessible anonymously!", created1.RunID)
	}

	// 8. Verify /app/sessions renders inline 🚀 ShipLog → link and /app/marketplace/shiplog/settings works.
	sessPageRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessPageHTML := readBody(t, sessPageRes)
	if !strings.Contains(sessPageHTML, "/app/marketplace/shiplog/sess_ship_feat_1") {
		t.Fatalf("sessions page missing inline ShipLog badge link")
	}

	setCode, setOut := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/shiplog/settings", `{"trigger_mode":"push_or_pr"}`)
	if setCode != http.StatusOK || setOut["trigger_mode"] != "push_or_pr" {
		t.Fatalf("update shiplog trigger_mode failed: code=%d out=%+v", setCode, setOut)
	}
}
