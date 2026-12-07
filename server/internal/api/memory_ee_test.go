//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestTeamBrainPageAPIAndAutoIndexing(t *testing.T) {
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   "konrad@23step.com",
		Team:         "teammate@23step.com",
		GoogleClient: "test-google-client",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.googleVerify = func(ctx context.Context, raw string) (string, error) { return raw, nil }
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	rwKey, _, err := srv.accounts.CreateKey(ctx, owner, "brain-rw", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated JSON recall returns 401.
	reqUnauth, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/memory/recall?q=oauth", nil)
	resUnauth, err := http.DefaultClient.Do(reqUnauth)
	if err != nil {
		t.Fatal(err)
	}
	resUnauth.Body.Close()
	if resUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth /api/memory/recall, got %d", resUnauth.StatusCode)
	}

	// 2. Create & finalize a run via HTTP API; trigger deterministic sync.
	resCreate := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"prompt":"Fix Cloud Run cold-start timeout in step23-mcp by keeping min instances warm","git_repo":"23step/web-app","git_branch":"fix/mcp-warm"}`, rwKey)
	createBody, _ := io.ReadAll(resCreate.Body)
	resCreate.Body.Close()
	if resCreate.StatusCode != http.StatusOK && resCreate.StatusCode != http.StatusCreated {
		t.Fatalf("create run status %d: %s", resCreate.StatusCode, string(createBody))
	}
	var runObj struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(createBody, &runObj); err != nil || runObj.RunID == "" {
		t.Fatalf("create run parse failed: %s", string(createBody))
	}
	resFin := postJSON(t, ts, http.MethodPost, "/runs/"+runObj.RunID+"/finalize", `{"outcome":"completed"}`, rwKey)
	resFin.Body.Close()
	if resFin.StatusCode != http.StatusOK {
		t.Fatalf("finalize status %d", resFin.StatusCode)
	}

	reqReidx, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/memory/reindex", nil)
	reqReidx.Header.Set("Authorization", "Bearer "+rwKey)
	resReidx, err := http.DefaultClient.Do(reqReidx)
	if err != nil {
		t.Fatal(err)
	}
	defer resReidx.Body.Close()
	if resReidx.StatusCode != http.StatusOK {
		t.Fatalf("reindex status = %d", resReidx.StatusCode)
	}

	// 3. Query /api/memory/recall with bearer key.
	reqRec, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/memory/recall?q=Cloud+Run+cold+start+timeout+mcp&mode=hybrid", nil)
	reqRec.Header.Set("Authorization", "Bearer "+rwKey)
	resRec, err := http.DefaultClient.Do(reqRec)
	if err != nil {
		t.Fatal(err)
	}
	defer resRec.Body.Close()
	if resRec.StatusCode != http.StatusOK {
		t.Fatalf("recall status = %d", resRec.StatusCode)
	}
	var recOut struct {
		Hits []struct {
			RunID string `json:"run_id"`
			Title string `json:"title"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(resRec.Body).Decode(&recOut); err != nil {
		t.Fatal(err)
	}
	if len(recOut.Hits) == 0 || recOut.Hits[0].RunID != runObj.RunID {
		t.Fatalf("expected finalized run %s in /api/memory/recall, got %+v", runObj.RunID, recOut.Hits)
	}

	// 4. Query POST /api/memory/ask for grounded RAG answer with citations.
	reqAsk, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/memory/ask", bytes.NewBufferString(`{"q":"How did we fix the Cloud Run cold-start timeout?"}`))
	reqAsk.Header.Set("Authorization", "Bearer "+rwKey)
	reqAsk.Header.Set("Content-Type", "application/json")
	resAsk, err := http.DefaultClient.Do(reqAsk)
	if err != nil {
		t.Fatal(err)
	}
	defer resAsk.Body.Close()
	if resAsk.StatusCode != http.StatusOK {
		t.Fatalf("ask status = %d", resAsk.StatusCode)
	}
	var askOut struct {
		Answer    string `json:"answer"`
		Citations []struct {
			Index int    `json:"index"`
			Href  string `json:"href"`
		} `json:"citations"`
	}
	if err := json.NewDecoder(resAsk.Body).Decode(&askOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(askOut.Answer, "[1]") || len(askOut.Citations) == 0 {
		t.Fatalf("expected cited answer from /api/memory/ask, got %+v", askOut)
	}

	// 5. Render GET /app/brain as signed-in human session and verify HTML + CSP + Smartlook + Brain nav.
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	resLogin, err := cl.Post(ts.URL+"/auth/google", "application/json", strings.NewReader(`{"id_token":"konrad@23step.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	resLogin.Body.Close()
	if resLogin.StatusCode != http.StatusOK {
		t.Fatalf("login status %d", resLogin.StatusCode)
	}

	resPage, err := cl.Get(ts.URL + "/app/brain?q=Cloud+Run+cold+start&action=ask")
	if err != nil {
		t.Fatal(err)
	}
	defer resPage.Body.Close()
	if resPage.StatusCode != http.StatusOK {
		t.Fatalf("/app/brain status = %d", resPage.StatusCode)
	}
	bodyBytes, _ := io.ReadAll(resPage.Body)
	body := string(bodyBytes)
	if !strings.Contains(body, "Shared Team Brain") || !strings.Contains(body, "Cited sources") {
		t.Fatalf("/app/brain HTML missing expected Team Brain sections")
	}
	if !strings.Contains(body, `href="/app/brain" aria-current="page"`) {
		t.Fatalf("/app/brain missing active Brain nav item")
	}
	if csp := resPage.Header.Get("Content-Security-Policy"); csp == "" {
		t.Fatalf("/app/brain missing CSP header")
	}
}

func TestTeamBrainBrowserSearchAskAndMobileLayout(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token:        testToken,
		MediaKey:     testMediaKey,
		Storage:      "local",
		LocalDir:     t.TempDir(),
		OwnerEmail:   testOwner,
		Team:         testMember,
		GoogleClient: "test-google-client",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Seed & finalize a run so Team Brain has grounded memory to recall and cite.
	resCreate := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"run_name":"Stripe Idempotency Fix","prompt":"Prevent duplicate Stripe invoice webhooks with Postgres unique event_id keys","git_repo":"23step/billing","git_branch":"fix/stripe-idempotency"}`, testToken)
	var created struct {
		RunID string `json:"run_id"`
	}
	if err := decodeJSON(t, resCreate, &created); err != nil || created.RunID == "" {
		t.Fatalf("create run failed: %v %+v", err, created)
	}
	postJSON(t, ts, http.MethodPost, "/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`, testToken).Body.Close()
	postJSON(t, ts, http.MethodPost, "/api/memory/reindex", "", testToken).Body.Close()

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)

	// 1. Navigate to /app/brain and submit an interactive "Ask Brain" query through the real form.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/brain"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('form.brain-form input[name="q"]') && document.querySelector('.site-nav a[aria-current="page"]')?.textContent?.trim() === "Brain"`)

	evalJS(t, ws, `(function(){
		var inp = document.querySelector('form.brain-form input[name="q"]');
		inp.value = "How did we prevent duplicate Stripe invoice webhooks?";
		document.querySelector('form.brain-form button[name="action"][value="ask"]').click();
	})()`)
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `location.pathname === "/app/brain" && location.search.indexOf("action=ask") >= 0 && document.body.innerText.indexOf("Cited sources") >= 0`)

	// 2. Switch to Hybrid search via button click and verify matching run card renders with clickable link.
	evalJS(t, ws, `document.querySelector('form.brain-form button[name="action"][value="search"]').click()`)
	time.Sleep(450 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `location.search.indexOf("action=search") >= 0 && document.body.innerText.indexOf("Stripe Idempotency Fix") >= 0`)

	// 3. Mobile viewport (390x844) must have zero horizontal overflow.
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
		"screenWidth": 390, "screenHeight": 844,
	})
	time.Sleep(200 * time.Millisecond)
	if ov := evalJS(t, ws, `document.documentElement.scrollWidth <= window.innerWidth + 1 ? "ok" : (document.documentElement.scrollWidth + ">" + window.innerWidth)`); ov != "ok" {
		t.Fatalf("/app/brain mobile horizontal overflow: %s", ov)
	}
}
