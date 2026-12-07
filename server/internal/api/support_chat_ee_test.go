//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/server/ee/support"
)

func TestSupportChatEndpointCORSValidationRateLimitAndContext(t *testing.T) {
	var vertexCalls atomic.Int32
	var lastVertexPayload atomic.Value
	var lastVertexPath atomic.Value
	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vertexCalls.Add(1)
		lastVertexPath.Store(r.URL.Path)
		raw, _ := io.ReadAll(r.Body)
		lastVertexPayload.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"parts": []any{
							map[string]any{"text": "The Pro plan is $20/month with 3,000 runs and 150 shared AI credits."},
						},
					},
				},
			},
		})
	}))
	t.Cleanup(vertexMock.Close)

	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		Environment:          "prod",
		VertexProject:        "step23-test",
		VertexLocation:       "global",
		VertexModel:          "gemini-4-neon", // support bot must stay pinned to hydrogen MEDIUM
		VertexEndpoint:       vertexMock.URL,
		VertexAPIKey:         "mock-key",
		SupportStaticBaseURL: "http://127.0.0.1:1", // unreachable -> clean embedded static fallback
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Upgrade testOwner org to Pro so same-origin signed-in context reports plan=Pro.
	pOwner, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(context.Background(), pOwner.OrgID, "pro", "active", "cus_sup", "sub_sup"); err != nil {
		t.Fatal(err)
	}

	// 1. OPTIONS preflight from static marketing site (https://23step.com) succeeds with 24h cache.
	preReq, _ := http.NewRequest(http.MethodOptions, ts.URL+"/api/support/chat", nil)
	preReq.Header.Set("Origin", "https://23step.com")
	preRes, err := http.DefaultClient.Do(preReq)
	if err != nil {
		t.Fatal(err)
	}
	preRes.Body.Close()
	if preRes.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", preRes.StatusCode)
	}
	if got := preRes.Header.Get("Access-Control-Allow-Origin"); got != "https://23step.com" {
		t.Fatalf("ACA-Origin = %q", got)
	}
	if got := preRes.Header.Get("Access-Control-Max-Age"); got != supportChatCORSMaxAgeSec {
		t.Fatalf("ACA-Max-Age = %q", got)
	}
	if got := preRes.Header.Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("must not allow cross-origin credentials, got %q", got)
	}

	// 2. Disallowed third-party origin and localhost-in-prod are rejected with 403 and never hit Vertex AI.
	for _, badOrigin := range []string{"https://evil.example", "http://localhost:4321"} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/support/chat", strings.NewReader(`{"message":"hello"}`))
		req.Header.Set("Origin", badOrigin)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("origin %q status = %d, want 403", badOrigin, res.StatusCode)
		}
	}
	if vertexCalls.Load() != 0 {
		t.Fatalf("rejected origins triggered %d vertex calls", vertexCalls.Load())
	}

	// 3. Cross-origin POST from https://23step.com works without auth and NEVER reads session cookies.
	staticReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/support/chat", strings.NewReader(`{"message":"How much is Pro?","page":"/pricing","site":"static"}`))
	staticReq.Header.Set("Origin", "https://23step.com")
	staticReq.Header.Set("Content-Type", "application/json")
	staticReq.Header.Set("X-Forwarded-For", "198.51.100.10")
	// Even if a cookie header were somehow sent cross-origin, server must ignore it.
	staticReq.AddCookie(stepCookie(testOwner))
	staticRes, err := http.DefaultClient.Do(staticReq)
	if err != nil {
		t.Fatal(err)
	}
	var staticOut support.ChatResponse
	if err := decodeJSON(t, staticRes, &staticOut); err != nil {
		t.Fatalf("decode static response: %v", err)
	}
	if staticRes.StatusCode != http.StatusOK {
		t.Fatalf("static status = %d", staticRes.StatusCode)
	}
	if staticRes.Header.Get("Access-Control-Allow-Origin") != "https://23step.com" {
		t.Fatalf("missing static ACAO: %q", staticRes.Header.Get("Access-Control-Allow-Origin"))
	}
	if !strings.Contains(staticOut.Reply, "$20") || staticOut.Mode != "ai" {
		t.Fatalf("unexpected static reply: %+v", staticOut)
	}
	if vp, _ := lastVertexPath.Load().(string); !strings.Contains(vp, "/models/gemini-4-hydrogen:generateContent") {
		t.Fatalf("support bot must stay pinned to gemini-4-hydrogen, got path %q", vp)
	}
	if payload, _ := lastVertexPayload.Load().(string); strings.Contains(payload, "signed_in=true") || strings.Contains(payload, "plan=Pro") || !strings.Contains(payload, `"thinkingLevel":"MEDIUM"`) {
		t.Fatalf("cross-origin request unexpected vertex payload: %s", payload)
	}

	// 4. Same-origin POST on app host with owner cookie stays strictly read-only:
	// never reads account/plan/org DB data and never exposes internal model IDs.
	appReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/support/chat", strings.NewReader(`{"message":"How many runs do I get?","page":"/app/billing","site":"app"}`))
	appReq.Header.Set("Origin", ts.URL)
	appReq.Header.Set("Content-Type", "application/json")
	appReq.AddCookie(stepCookie(testOwner))
	appRes, err := http.DefaultClient.Do(appReq)
	if err != nil {
		t.Fatal(err)
	}
	appRaw := readBody(t, appRes)
	if appRes.StatusCode != http.StatusOK {
		t.Fatalf("app status = %d body=%s", appRes.StatusCode, appRaw)
	}
	assertNoModelExposure(t, "POST /api/support/chat", appRaw)
	if payload, _ := lastVertexPayload.Load().(string); strings.Contains(payload, "signed_in=true") || strings.Contains(payload, "plan=Pro") || strings.Contains(payload, testOwner) {
		t.Fatalf("support bot must not read or send account/DB data: %s", payload)
	}

	// 5. Honeypot spam rejected with 400 without calling Vertex AI.
	beforeHoney := vertexCalls.Load()
	honeyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/support/chat", strings.NewReader(`{"message":"buy spam","website":"https://spam.invalid"}`))
	honeyReq.Header.Set("Origin", "https://23step.com")
	honeyReq.Header.Set("Content-Type", "application/json")
	honeyReq.Header.Set("X-Forwarded-For", "198.51.100.11")
	honeyRes, err := http.DefaultClient.Do(honeyReq)
	if err != nil {
		t.Fatal(err)
	}
	honeyRes.Body.Close()
	if honeyRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("honeypot status = %d, want 400", honeyRes.StatusCode)
	}
	if vertexCalls.Load() != beforeHoney {
		t.Fatalf("honeypot triggered vertex call")
	}

	// 6. Empty and oversized messages return 400 / 413 without calling Vertex AI.
	emptyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/support/chat", strings.NewReader(`{"message":"   "}`))
	emptyReq.Header.Set("Origin", "https://23step.com")
	emptyReq.Header.Set("Content-Type", "application/json")
	emptyReq.Header.Set("X-Forwarded-For", "198.51.100.12")
	emptyRes, err := http.DefaultClient.Do(emptyReq)
	if err != nil {
		t.Fatal(err)
	}
	emptyRes.Body.Close()
	if emptyRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty status = %d, want 400", emptyRes.StatusCode)
	}

	bigBody := `{"message":"` + strings.Repeat("x", 30*1024) + `"}`
	bigReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/support/chat", strings.NewReader(bigBody))
	bigReq.Header.Set("Origin", "https://23step.com")
	bigReq.Header.Set("Content-Type", "application/json")
	bigReq.Header.Set("X-Forwarded-For", "198.51.100.13")
	bigRes, err := http.DefaultClient.Do(bigReq)
	if err != nil {
		t.Fatal(err)
	}
	bigRes.Body.Close()
	if bigRes.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", bigRes.StatusCode)
	}

	// 7. Per-IP rate limit blocks burst abuse with 429 and Retry-After (cannot spoof leftmost XFF).
	const abuserIP = "203.0.113.55"
	hit429 := false
	for i := 0; i < supportChatPerIPBurst+3; i++ {
		rReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/support/chat", strings.NewReader(`{"message":"pricing?"}`))
		rReq.Header.Set("Origin", "https://23step.com")
		rReq.Header.Set("Content-Type", "application/json")
		// Even changing leftmost spoofed IP must still key on rightmost real client IP.
		rReq.Header.Set("X-Forwarded-For", "192.0.2."+string(rune('1'+i))+", "+abuserIP)
		rRes, err := http.DefaultClient.Do(rReq)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, rRes)
		if rRes.StatusCode == http.StatusTooManyRequests {
			hit429 = true
			if rRes.Header.Get("Retry-After") == "" || !strings.Contains(body, supportEmail) {
				t.Fatalf("429 missing Retry-After or support email: hdr=%v body=%s", rRes.Header, body)
			}
			break
		}
		if rRes.StatusCode != http.StatusOK {
			t.Fatalf("iter %d status = %d body=%s", i, rRes.StatusCode, body)
		}
	}
	if !hit429 {
		t.Fatal("expected per-IP rate limiter to return 429")
	}
}

func TestSupportChatAllowsLocalhostInDevMode(t *testing.T) {
	ts := newTestServer(t) // non-prod local server
	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/api/support/chat", nil)
	req.Header.Set("Origin", "http://localhost:4321")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != "http://localhost:4321" {
		t.Fatalf("dev localhost preflight failed: status=%d acao=%q", res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
	}
}

func TestSupportChatBrowserZeroIdleRequestsAndFlow(t *testing.T) {
	requireChrome(t)

	var chatHits atomic.Int32
	var cloudRunHits atomic.Int32
	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"parts": []any{
							map[string]any{
								"text": "You can start free on 23step with **300 runs/month** and **20 shared AI credits**. Run:\n\n```sh\nbrew install 23step/tap/23step && 23step login\n```\n\nSee [Getting Started](https://23step.com/getting-started).",
							},
						},
					},
				},
			},
		})
	}))
	t.Cleanup(vertexMock.Close)

	srv, err := New(Config{
		Token:          testToken,
		MediaKey:       testMediaKey,
		Storage:        "local",
		LocalDir:       t.TempDir(),
		OwnerEmail:     testOwner,
		Team:           testMember,
		VertexProject:  "step23-test",
		VertexLocation: "global",
		VertexEndpoint: vertexMock.URL,
		VertexAPIKey:   "mock-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	baseHandler := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudRunHits.Add(1)
		if r.URL.Path == "/api/support/chat" && r.Method == http.MethodPost {
			chatHits.Add(1)
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	setChromeWindow(t, port, ws, 1280, 900)

	// 1. Load web-app dashboard: widget mounts with ZERO /api/support/chat hits.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("step23-support-chat") && !!document.querySelector(".support-chat-launcher")`)

	if n := chatHits.Load(); n != 0 {
		t.Fatalf("page load triggered %d /api/support/chat requests, want 0", n)
	}

	// 2. Opening the panel & typing must STILL make ZERO /api/support/chat requests.
	evalJS(t, ws, `document.querySelector(".support-chat-launcher").click()`)
	waitJS(t, ws, `document.getElementById("step23-support-panel").hidden === false`)
	evalJS(t, ws, `(function(){var ta=document.querySelector(".support-chat-input"); ta.value="What is in the Free plan?"; ta.dispatchEvent(new Event("input",{bubbles:true}));})()`)
	time.Sleep(200 * time.Millisecond)
	if n := chatHits.Load(); n != 0 {
		t.Fatalf("opening panel and typing triggered %d /api/support/chat requests, want 0", n)
	}

	// 3. Submitting sends exactly ONE request and renders rich Markdown + code block + citations.
	evalJS(t, ws, `document.querySelector(".support-chat-send").click()`)
	waitJS(t, ws, `document.querySelectorAll(".support-chat-msg.is-assistant .support-chat-bubble").length === 1 && document.querySelector(".support-chat-bubble code") !== null`)
	if n := chatHits.Load(); n != 1 {
		t.Fatalf("after sending 1 message, chatHits = %d, want 1", n)
	}
	if got := evalJS(t, ws, `document.querySelector(".support-chat-msg.is-assistant .support-chat-bubble").textContent`); !strings.Contains(got, "300 runs/month") || !strings.Contains(got, "23step login") {
		t.Fatalf("unexpected assistant bubble text: %q", got)
	}
	if cites := evalJS(t, ws, `document.querySelectorAll(".support-chat-cite").length`); cites == "0" {
		t.Fatalf("expected clickable citation pills")
	}
	saveShotIfRequested(t, ws, "support-webapp-desktop.png")

	// 4. Reloading restores history from sessionStorage with ZERO extra chatHits.
	cdpCall(t, ws, "Page.reload", map[string]any{})
	time.Sleep(350 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector(".support-chat-launcher")`)
	evalJS(t, ws, `document.querySelector(".support-chat-launcher").click()`)
	waitJS(t, ws, `document.querySelectorAll(".support-chat-msg.is-assistant").length === 1`)
	if n := chatHits.Load(); n != 1 {
		t.Fatalf("reload triggered extra /api/support/chat requests: %d", n)
	}

	// 5. If the static Astro build exists (../web/dist), verify cross-origin static page
	// makes ZERO Cloud Run requests at all (not even assets/preflights!) until the user sends!
	distDir, err := filepath.Abs(filepath.Join("..", "..", "..", "web", "dist"))
	if err == nil {
		if st, serr := os.Stat(filepath.Join(distDir, "index.html")); serr == nil && !st.IsDir() {
			staticSrv := httptest.NewServer(http.FileServer(http.Dir(distDir)))
			t.Cleanup(staticSrv.Close)

			cloudRunHits.Store(0)
			chatHits.Store(0)

			cdpCall(t, ws, "Page.navigate", map[string]any{"url": staticSrv.URL + "/pricing/"})
			time.Sleep(450 * time.Millisecond)
			ws = waitPage(t, port, logBuf)
			waitJS(t, ws, `!!document.getElementById("step23-support-chat") && !!window.__step23SupportChat`)

			// Point static page at our local mock Cloud Run server (simulating 23step.com -> app.23step.com).
			evalJS(t, ws, `window.__step23SupportChatEndpoint = `+mustJSONString(t, ts.URL+"/api/support/chat")+`; sessionStorage.clear();`)

			// Open chat panel and type on the static site -> MUST be 0 Cloud Run requests total!
			evalJS(t, ws, `document.querySelector(".support-chat-launcher").click()`)
			waitJS(t, ws, `document.getElementById("step23-support-panel").hidden === false`)
			evalJS(t, ws, `(function(){var ta=document.querySelector(".support-chat-input"); ta.value="How do I install 23step?"; ta.dispatchEvent(new Event("input",{bubbles:true}));})()`)
			time.Sleep(250 * time.Millisecond)

			if total := cloudRunHits.Load(); total != 0 {
				t.Fatalf("static site hit Cloud Run %d times before customer sent a message, want 0", total)
			}

			// Now actually send a message -> hits Cloud Run via CORS POST and renders reply!
			evalJS(t, ws, `document.querySelector(".support-chat-send").click()`)
			waitJS(t, ws, `document.querySelectorAll(".support-chat-msg.is-assistant .support-chat-bubble:not(.support-chat-typing)").length === 1`)
			if n := chatHits.Load(); n != 1 {
				t.Fatalf("static site send triggered %d POST /api/support/chat hits, want 1", n)
			}
			if got := evalJS(t, ws, `document.querySelector(".support-chat-msg.is-assistant .support-chat-bubble:not(.support-chat-typing)").textContent`); !strings.Contains(got, "300 runs/month") {
				t.Fatalf("static site assistant reply missing expected text: %q", got)
			}
			saveShotIfRequested(t, ws, "support-static-desktop.png")

			// Verify mobile layout (390x844) keeps open chat panel strictly inside viewport bounds.
			setChromeWindow(t, port, ws, 390, 844)
			cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
				"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
				"screenWidth": 390, "screenHeight": 844,
			})
			time.Sleep(150 * time.Millisecond)
			if box := evalJS(t, ws, `(function(){var r=document.getElementById("step23-support-panel").getBoundingClientRect(); return (r.left>=0 && r.right<=window.innerWidth+1 && r.top>=0 && r.bottom<=window.innerHeight+1) ? "in" : JSON.stringify(r);})()`); box != "in" {
				t.Fatalf("mobile static support chat panel out of viewport: %s", box)
			}
			saveShotIfRequested(t, ws, "support-static-mobile.png")
		}
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
