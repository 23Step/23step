//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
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

func TestGuideCraftCatalogWalkthroughExportsRedactionAndBrowserE2E(t *testing.T) {
	t.Parallel()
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_gc_1", "sub_base_pro_gc"); err != nil {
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

	// 1. Verify Marketplace Catalog lists GuideCraft and ShipLog under shared AI credits without leaking internal details.
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		"ShipLog",
		"GuideCraft",
		"How AI credits work",
		"1 AI credit / guide",
		"1 AI credit / release",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}

	// 2. Subscribe to GuideCraft and confirm settings endpoint works.
	if code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/guidecraft/subscribe", ""); code != http.StatusOK {
		t.Fatalf("subscribe guidecraft status = %d", code)
	}
	codeSet, setJSON := callJSON(testOwner, http.MethodGet, "/app/marketplace/guidecraft/settings", "")
	if codeSet != http.StatusOK || setJSON["plugin_id"] != "guidecraft" {
		t.Fatalf("guidecraft settings status = %d (%+v)", codeSet, setJSON)
	}

	// 3. Record a 2-frame verified browser session with click coordinates, UI file touch, and passing check.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"feat: Team API key rotation flow","session_id":"sess_gc_e2e_1","prompt":"Verify creating and rotating a scoped API key in Account Settings","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "tr_gc_1", RunID: created.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-4-hydrogen", InputTokens: 1400, OutputTokens: 520,
			Args: `{"Path":"web-app/internal/api/account_http.go","Target":"// keys","Replacement":"mux.HandleFunc(\"GET /app/keys/new\", s.newAPIKeyPage)"}`,
		},
	})

	makeBrightPNG := func(accent color.NRGBA) []byte {
		img := image.NewNRGBA(image.Rect(0, 0, 400, 240))
		for y := 0; y < 240; y++ {
			for x := 0; x < 400; x++ {
				c := color.NRGBA{R: 244, G: 247, B: 252, A: 255}
				if y > 48 && y < 86 && x > 110 && x < 290 {
					c = accent
				}
				img.SetNRGBA(x, y, c)
			}
		}
		var buf bytes.Buffer
		_ = png.Encode(&buf, img)
		return buf.Bytes()
	}
	rawPNG1 := makeBrightPNG(color.NRGBA{R: 56, G: 189, B: 248, A: 255})
	rawPNG2 := makeBrightPNG(color.NRGBA{R: 16, G: 185, B: 129, A: 255})

	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/frames",
		`{"frames":[`+
			`{"seq":1,"trigger":"click","ts":"2026-11-25T02:00:00Z","x":640,"y":240,"window_title":"Account pending — admin.dev@gmail.com","app":"Chrome","url":"http://127.0.0.1:8080/app/account","description":"Click Create API Key button in Account Settings"},`+
			`{"seq":2,"trigger":"click","ts":"2026-11-25T02:00:25Z","x":800,"y":360,"window_title":"New API Key Created","app":"Chrome","url":"http://127.0.0.1:8080/app/keys/new","description":"Select runs:read scope and copy minted key"}`+
			`]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	for idx, fr := range fOut.Frames {
		body := rawPNG1
		if idx == 1 {
			body = rawPNG2
		}
		putReq, _ := http.NewRequest(http.MethodPut, fr.UploadURL, bytes.NewReader(body))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		if putRes, perr := http.DefaultClient.Do(putReq); perr == nil {
			putRes.Body.Close()
		}
	}
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api -run TestCreateAPIKey","exit_code":0,"started_at":"2026-11-25T02:01:00Z","duration_ms":410}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 4. Generate GuideCraft product guide on demand.
	codeGen, genOut := callJSON(testOwner, http.MethodPost, "/app/marketplace/guidecraft/sess_gc_e2e_1/generate", "")
	if codeGen != http.StatusAccepted {
		t.Fatalf("guidecraft generate status = %d (%+v)", codeGen, genOut)
	}

	// Verify HTML reader, Markdown export (.md), and Standalone Embed HTML (.embed.html).
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/guidecraft/sess_gc_e2e_1", "", testOwner)
	docHTML := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK {
		t.Fatalf("guidecraft doc status %d", docRes.StatusCode)
	}
	for _, want := range []string{
		"Publish Ready",
		"2 annotated steps",
		"Customer Help-Center",
		"Internal Product &amp; Support",
		"Interactive Spotlight",
		`class="guidecraft-diagram-svg"`,
		`style="left:50.0%;top:30.0%"`,
		"/app/account",
		"/app/keys/new",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("guidecraft reader HTML missing %q", want)
		}
	}

	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/guidecraft/sess_gc_e2e_1.md", "", testOwner)
	mdBody := readBody(t, mdRes)
	if mdRes.StatusCode != http.StatusOK || !strings.Contains(mdBody, "## Step-by-Step Guide") || !strings.Contains(mdBody, "`/app/account`") {
		t.Fatalf("unexpected .md export: status=%d body=%s", mdRes.StatusCode, mdBody)
	}

	embedRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/guidecraft/sess_gc_e2e_1.embed.html", "", testOwner)
	embedBody := readBody(t, embedRes)
	if embedRes.StatusCode != http.StatusOK || !strings.Contains(embedBody, "data-guidecraft-embed") || !strings.Contains(embedBody, "redacted=1") {
		t.Fatalf("unexpected .embed.html export: status=%d", embedRes.StatusCode)
	}

	// Verify /app/sessions renders inline GuideCraft step pill.
	sessRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessHTML := readBody(t, sessRes)
	if !strings.Contains(sessHTML, "🧭 GuideCraft · 2 steps →") {
		t.Fatalf("expected inline GuideCraft badge on /app/sessions")
	}

	// Verify private RBAC: teammate gets 403 before sharing.
	memRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/guidecraft/sess_gc_e2e_1", "", testMember)
	memRes.Body.Close()
	if memRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for private GuideCraft guide accessed by teammate, got %d", memRes.StatusCode)
	}

	// 5. Verify Private owner raw frame vs Public enforced baked pixel PII redaction.
	privRawRes := sessionReq(t, http.MethodGet, fmt.Sprintf("%s/app/marketplace/guidecraft/sess_gc_e2e_1/frames/%s/1", ts.URL, created.RunID), "", testOwner)
	privRawBytes, _ := io.ReadAll(privRawRes.Body)
	privRawRes.Body.Close()
	if privRawRes.StatusCode != http.StatusOK || !bytes.Equal(privRawBytes, rawPNG1) {
		t.Fatalf("expected private owner raw frame to match original PNG")
	}

	codePatch, patchOut := callJSON(testOwner, http.MethodPatch, "/app/marketplace/guidecraft/sess_gc_e2e_1", `{"visibility":"public"}`)
	if codePatch != http.StatusOK || patchOut["enforced_redaction"] != true {
		t.Fatalf("expected enforced_redaction=true when sharing publicly, got %d %+v", codePatch, patchOut)
	}
	shareID, _ := patchOut["share_id"].(string)
	if shareID == "" {
		t.Fatal("missing share_id on public GuideCraft doc")
	}

	pubFrameRes, err := http.Get(fmt.Sprintf("%s/g/%s/frames/%s/1", ts.URL, shareID, created.RunID))
	if err != nil {
		t.Fatal(err)
	}
	pubFrameBytes, _ := io.ReadAll(pubFrameRes.Body)
	pubFrameRes.Body.Close()
	if pubFrameRes.StatusCode != http.StatusOK || pubFrameRes.Header.Get("X-23step-Redacted") != "baked" || pubFrameRes.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("expected baked redacted JPEG on public /g/ frame, got %d %v", pubFrameRes.StatusCode, pubFrameRes.Header)
	}
	decodedRedacted, decErr := jpeg.Decode(bytes.NewReader(pubFrameBytes))
	if decErr != nil {
		t.Fatalf("decode redacted jpeg: %v", decErr)
	}
	rr, gg, bb, _ := decodedRedacted.At(200, 105).RGBA()
	if rr>>8 > 100 || gg>>8 > 100 || bb>>8 > 100 {
		t.Fatalf("expected PII region darkened on public GuideCraft frame, got RGB=(%d,%d,%d)", rr>>8, gg>>8, bb>>8)
	}

	// Base Pro plan untouched.
	orgAfter, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if orgAfter.Plan != "pro" || orgAfter.StripeSub != "sub_base_pro_gc" {
		t.Fatalf("base plan mutated unexpectedly: %+v", orgAfter)
	}

	// 6. Headless Chrome E2E verification (loopback CDP exposed for 23step live capture per AGENTS.md).
	requireChrome(t)
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1420, 940)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/guidecraft"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('GuideCraft Product Guides') >= 0 && document.body.textContent.indexOf('Publish Ready') >= 0`)
	saveShot(t, ws, "guidecraft-feed.png")

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/g/" + shareID})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('[data-gc-step-card]').length === 2`)
	saveShot(t, ws, "guidecraft-reader-customer-mode.png")

	// Toggle Internal Product & Support audience mode + Interactive Spotlight stepper!
	evalJS(t, ws, `(function(){
		var aud = document.querySelector('[data-gc-audience="internal"]');
		if (aud) aud.click();
		var spot = document.querySelector('[data-gc-view-mode="spotlight"]');
		if (spot) spot.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-gc-internal-only]').hidden === false && document.querySelectorAll('[data-gc-step-card]')[1].hidden === true`)
	evalJS(t, ws, `document.getElementById('gc-step-next').click()`)
	waitJS(t, ws, `document.getElementById('gc-spotlight-status').textContent === 'Step 2 of 2' && document.querySelectorAll('[data-gc-step-card]')[1].hidden === false`)
	time.Sleep(1000 * time.Millisecond)
	saveShot(t, ws, "guidecraft-reader-spotlight-internal.png")

	// Verify standalone Embed HTML widget in headless Chrome!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/g/" + shareID + ".embed.html"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('[data-guidecraft-embed]')`)
	evalJS(t, ws, `document.querySelector('[data-gc-show="2"]').click()`)
	waitJS(t, ws, `document.querySelector('[data-gc-step="1"]').hidden === true && document.querySelector('[data-gc-step="2"]').hidden === false`)
	time.Sleep(1000 * time.Millisecond)
	saveShot(t, ws, "guidecraft-standalone-embed.png")
}
