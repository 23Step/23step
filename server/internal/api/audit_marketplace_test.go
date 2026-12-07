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

func TestAegisAndAttestCatalogScoresFrameworksAndEnforcedPixelRedaction(t *testing.T) {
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
	// Put org on Pro base plan so we verify Aegis & Attest subscriptions never disturb base plan.
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_audit_1", "sub_base_pro_1"); err != nil {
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

	// 1. Verify Marketplace Catalog lists consolidated Aegis (Included · 2 AI credits / scan, OWASP/SOC2/GDPR/ISO) without Attest on Pro plan.
	catRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/catalog", "", testOwner)
	catHTML := readBody(t, catRes)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("catalog status %d", catRes.StatusCode)
	}
	for _, want := range []string{
		"Aegis",
		"How AI credits work",
		"2 AI credits / scan",
		"OWASP ASVS · SOC 2 · GDPR · ISO 27001:2022",
		"0–100 Security Score",
	} {
		if !strings.Contains(catHTML, want) {
			t.Fatalf("catalog HTML missing %q", want)
		}
	}
	if strings.Contains(catHTML, `data-plugin-card="attest"`) || strings.Contains(catHTML, `data-plugin-tile="attest"`) {
		t.Fatalf("Attest should be gated to Enterprise Governance rather than rendered on Pro catalog")
	}

	// 2. Enable Aegis in 1 click on Pro, verify Attest is gated to Enterprise (403 on Pro), then upgrade to Enterprise and enable Attest.
	if code, out := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/aegis/subscribe", ""); code != http.StatusOK || out["mode"] != "included" {
		t.Fatalf("enable aegis status = %d (%+v)", code, out)
	}
	if code, _ := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/attest/subscribe", ""); code != http.StatusForbidden {
		t.Fatalf("expected 403 enabling Enterprise-only Attest on Pro plan, got %d", code)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "enterprise", "active", "cus_audit_1", "sub_base_ent_1"); err != nil {
		t.Fatal(err)
	}
	if code, out := callJSON(testOwner, http.MethodPost, "/app/marketplace/plugins/attest/subscribe", ""); code != http.StatusOK || out["mode"] != "included" {
		t.Fatalf("enable attest on enterprise status = %d (%+v)", code, out)
	}

	// 3. Record a realistic session with code diff, command, and bright white PNG frame containing PII window metadata.
	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Add Delete For Sessions","session_id":"sess_sec_comp_1","prompt":"Implement bulk and single session deletion","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "tr_sec_1", RunID: created.RunID, Kind: "tool_call", Ts: time.Now().UTC().Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "gemini-3.1-pro", InputTokens: 1500, OutputTokens: 600,
			Args: `{"Path":"web-app/internal/api/sessions_page.go","Target":"// routes","Replacement":"mux.HandleFunc(\"POST /app/sessions/delete\", s.deleteSessions)\n_ = r.ParseForm()\n_ = s.store.DeleteTree(ctx, id)\nWHERE org_id = ? AND session_id = ?"}`,
		},
	})

	img := image.NewNRGBA(image.Rect(0, 0, 400, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 400; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 245, G: 248, B: 252, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	rawPNGBytes := pngBuf.Bytes()

	fRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/frames",
		`{"frames":[{"seq":1,"trigger":"click","ts":"2026-11-25T01:00:00Z","x":80,"y":80,"window_title":"Account pending — personal.user@gmail.com","app":"Chrome","url":"http://127.0.0.1:8080/app/sessions","description":"Account pending gate showing personal.user@gmail.com"}]}`)
	var fOut contract.BatchFrameResponse
	_ = json.NewDecoder(fRes.Body).Decode(&fOut)
	fRes.Body.Close()
	if len(fOut.Frames) == 1 {
		putReq, _ := http.NewRequest(http.MethodPut, fOut.Frames[0].UploadURL, bytes.NewReader(rawPNGBytes))
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
		if putRes, perr := http.DefaultClient.Do(putReq); perr == nil {
			putRes.Body.Close()
		}
	}
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"GH_TOKEN=gho_**** go test ./internal/api -run TestDeleteSession","exit_code":0,"started_at":"2026-11-25T01:01:00Z","duration_ms":510}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// 4. Generate both Aegis and Attest reports.
	codeAegis, aegisGenOut := callJSON(testOwner, http.MethodPost, "/app/marketplace/aegis/sess_sec_comp_1/generate", "")
	if codeAegis != http.StatusAccepted {
		t.Fatalf("aegis generate status = %d (%+v)", codeAegis, aegisGenOut)
	}
	codeAttest, attestGenOut := callJSON(testOwner, http.MethodPost, "/app/marketplace/attest/sess_sec_comp_1/generate", "")
	if codeAttest != http.StatusAccepted {
		t.Fatalf("attest generate status = %d (%+v)", codeAttest, attestGenOut)
	}

	// Verify Aegis HTML reader + numeric score + OWASP / ISO frameworks.
	aegisDocRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/aegis/sess_sec_comp_1", "", testOwner)
	aegisHTML := readBody(t, aegisDocRes)
	if aegisDocRes.StatusCode != http.StatusOK {
		t.Fatalf("aegis doc status %d", aegisDocRes.StatusCode)
	}
	for _, want := range []string{
		"/ 100",
		"Pass with advisories",
		"OWASP ASVS",
		"SOC 2 Type II",
		"GDPR",
		"ISO 27001:2022",
		"Attack-Surface &amp; Trust-Boundary Threat Model",
		"step23.plugin.aegis.attestation.v1",
	} {
		if !strings.Contains(aegisHTML, want) {
			t.Fatalf("aegis reader HTML missing %q", want)
		}
	}

	// Verify Attest HTML reader + numeric score + SOC 2 / GDPR / ISO / OWASP + SHA-256 attestation JSON endpoint.
	attestDocRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/attest/sess_sec_comp_1", "", testOwner)
	attestHTML := readBody(t, attestDocRes)
	if attestDocRes.StatusCode != http.StatusOK {
		t.Fatalf("attest doc status %d", attestDocRes.StatusCode)
	}
	for _, want := range []string{
		"/ 100",
		"Compliant with advisories",
		"SOC 2 Type II",
		"GDPR",
		"ISO 27001:2022",
		"OWASP ASVS",
		"step23.plugin.attest.attestation.v1",
	} {
		if !strings.Contains(attestHTML, want) {
			t.Fatalf("attest reader HTML missing %q", want)
		}
	}

	attJSONRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/attest/sess_sec_comp_1.attestation.json", "", testOwner)
	attJSONBody := readBody(t, attJSONRes)
	if attJSONRes.StatusCode != http.StatusOK || !strings.Contains(attJSONBody, `"session_digest_sha256"`) {
		t.Fatalf("expected valid attestation JSON, got %d: %s", attJSONRes.StatusCode, attJSONBody)
	}

	// Verify Sessions page renders inline Aegis & Attest score pills!
	sessRes := sessionReq(t, http.MethodGet, ts.URL+"/app/sessions", "", testOwner)
	sessHTML := readBody(t, sessRes)
	if !strings.Contains(sessHTML, "🛡 Aegis ·") || !strings.Contains(sessHTML, "✓ Attest ·") {
		t.Fatalf("expected inline Aegis & Attest score buttons on /app/sessions")
	}

	// 5. Verify Private owner can access raw PNG frame, while ?redacted=1 serves baked JPEG;
	//    and once shared (Public), even WITHOUT ?redacted=1 ONLY the baked pixel-redacted JPEG is served!
	privRawRes := sessionReq(t, http.MethodGet, fmt.Sprintf("%s/app/marketplace/attest/sess_sec_comp_1/frames/%s/1", ts.URL, created.RunID), "", testOwner)
	privRawBytes, _ := io.ReadAll(privRawRes.Body)
	privRawRes.Body.Close()
	if privRawRes.StatusCode != http.StatusOK || privRawRes.Header.Get("X-23step-Redacted") == "baked" || !bytes.Equal(privRawBytes, rawPNGBytes) {
		t.Fatalf("expected private owner raw frame to match original PNG")
	}

	codePatchAttest, patchAttest := callJSON(testOwner, http.MethodPatch, "/app/marketplace/attest/sess_sec_comp_1", `{"visibility":"public"}`)
	if codePatchAttest != http.StatusOK || patchAttest["enforced_redaction"] != true {
		t.Fatalf("expected enforced_redaction=true when sharing Attest publicly, got %d %+v", codePatchAttest, patchAttest)
	}
	attestShareID, _ := patchAttest["share_id"].(string)
	if attestShareID == "" {
		t.Fatalf("expected share_id on public Attest doc")
	}

	codePatchAegis, patchAegis := callJSON(testOwner, http.MethodPatch, "/app/marketplace/aegis/sess_sec_comp_1", `{"visibility":"public"}`)
	if codePatchAegis != http.StatusOK {
		t.Fatalf("patch aegis public status = %d", codePatchAegis)
	}
	aegisShareID, _ := patchAegis["share_id"].(string)

	// Anonymous public GET on /t/{share}/frames/{run}/1 (NO ?redacted=1 query param!) MUST return baked redacted JPEG!
	pubFrameRes, err := http.Get(fmt.Sprintf("%s/t/%s/frames/%s/1", ts.URL, attestShareID, created.RunID))
	if err != nil {
		t.Fatal(err)
	}
	pubFrameBytes, _ := io.ReadAll(pubFrameRes.Body)
	pubFrameRes.Body.Close()
	if pubFrameRes.StatusCode != http.StatusOK {
		t.Fatalf("public Attest frame status %d", pubFrameRes.StatusCode)
	}
	if pubFrameRes.Header.Get("X-23step-Redacted") != "baked" || pubFrameRes.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("expected X-23step-Redacted=baked image/jpeg on shared frame, got headers=%v", pubFrameRes.Header)
	}
	if bytes.Equal(pubFrameBytes, rawPNGBytes) {
		t.Fatalf("shared frame MUST NOT return raw unredacted PNG bytes!")
	}
	decodedRedacted, decErr := jpeg.Decode(bytes.NewReader(pubFrameBytes))
	if decErr != nil {
		t.Fatalf("decode shared redacted jpeg: %v", decErr)
	}
	// Center of Account-pending PII box (0.50 * 400 = 200, 0.44 * 240 = 105) must be darkened privacy fill!
	rr, gg, bb, _ := decodedRedacted.At(200, 105).RGBA()
	if rr>>8 > 100 || gg>>8 > 100 || bb>>8 > 100 {
		t.Fatalf("expected PII region at (200,105) to be darkened in baked JPEG, got RGB=(%d,%d,%d)", rr>>8, gg>>8, bb>>8)
	}

	// Verify base Enterprise plan was completely untouched by Aegis + Attest activation.
	orgAfter, _ := srv.accounts.Org(ctx, pOwner.OrgID)
	if orgAfter.Plan != "enterprise" || orgAfter.StripeSub != "sub_base_ent_1" {
		t.Fatalf("base plan mutated unexpectedly: %+v", orgAfter)
	}

	// 6. Headless Chrome visual & interactive verification of Catalog, Aegis Reader, and Attest Reader.
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	setChromeWindow(t, port, ws, 1420, 940)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/marketplace/catalog"})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('Aegis') >= 0 && document.body.textContent.indexOf('How AI credits work') >= 0`)
	saveShot(t, ws, "marketplace-catalog-aegis-attest.png")

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/a/" + aegisShareID})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('Attack-Surface') >= 0`)
	saveShot(t, ws, "aegis-security-reader.png")

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/t/" + attestShareID})
	time.Sleep(1100 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf('Share-Safe Pixel PII Redaction Enforced') >= 0`)
	// Click GDPR framework lens pill and verify SOC2-only control rows hide cleanly!
	evalJS(t, ws, `(function(){
		var btn = document.querySelector('[data-fw-lens="GDPR"]');
		if (btn) btn.click();
	})()`)
	waitJS(t, ws, `document.querySelector('[data-control-fw="SOC2"]').hidden === true && document.querySelector('[data-control-fw="GDPR"]').hidden === false`)
	time.Sleep(1000 * time.Millisecond)
	saveShot(t, ws, "attest-compliance-reader-gdpr-lens.png")
}
