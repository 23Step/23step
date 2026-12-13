//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestCRBadgesFirstOnMarketplaceAndPlugins(t *testing.T) {
	t.Parallel()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 1. Free Cloud org sees CodeStamp first with "Paid plans" badge & Upgrade CTA (cannot enable on Free).
	mpFreeRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace", "", testOwner)
	mpFreeHTML := readBody(t, mpFreeRes)
	if mpFreeRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/marketplace (free) status=%d", mpFreeRes.StatusCode)
	}
	freeGridIdx := strings.Index(mpFreeHTML, `class="mp-dir-grid"`)
	if freeGridIdx < 0 {
		t.Fatalf("missing .mp-dir-grid on /app/marketplace (free)")
	}
	freeGridHTML := mpFreeHTML[freeGridIdx:]
	freePosCR := strings.Index(freeGridHTML, `data-plugin-tile="codestamp"`)
	freePosLastLook := strings.Index(freeGridHTML, `data-plugin-tile="lastlook"`)
	if freePosCR < 0 || freePosLastLook < 0 || !(freePosCR < freePosLastLook) {
		t.Fatalf("expected CodeStamp first on /app/marketplace (free), got cs=%d lastlook=%d", freePosCR, freePosLastLook)
	}
	if !strings.Contains(freeGridHTML[:freePosLastLook], "Paid plans") || !strings.Contains(freeGridHTML[:freePosLastLook], "Upgrade to Pro") {
		t.Fatalf("expected CodeStamp tile on Free Cloud plan to show Paid plans & Upgrade to Pro CTA")
	}

	// Upgrade org to Pro so CodeStamp shows Start here & 1-click Enable.
	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "pro", "active", "cus_cr_first", "sub_cr_first"); err != nil {
		t.Fatal(err)
	}

	// 1b. Paid Cloud org sees CodeStamp first (before LastLook, DebtRadar, etc.) with Start here badge.
	mpRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace", "", testOwner)
	mpHTML := readBody(t, mpRes)
	if mpRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/marketplace status=%d", mpRes.StatusCode)
	}
	gridIdx := strings.Index(mpHTML, `class="mp-dir-grid"`)
	if gridIdx < 0 {
		t.Fatalf("missing .mp-dir-grid on /app/marketplace")
	}
	gridHTML := mpHTML[gridIdx:]
	posCR := strings.Index(gridHTML, `data-plugin-tile="codestamp"`)
	posLastLook := strings.Index(gridHTML, `data-plugin-tile="lastlook"`)
	posDebt := strings.Index(gridHTML, `data-plugin-tile="debtradar"`)
	if posCR < 0 || posLastLook < 0 || posDebt < 0 || !(posCR < posLastLook && posLastLook < posDebt) {
		t.Fatalf("expected CodeStamp first and LastLook second on /app/marketplace, got cs=%d lastlook=%d debt=%d", posCR, posLastLook, posDebt)
	}
	if !strings.Contains(gridHTML[:posLastLook], "is-recommended") || !strings.Contains(gridHTML[:posLastLook], "Start here") {
		t.Fatalf("expected CodeStamp tile on /app/marketplace to have is-recommended and Start here highlight")
	}

	// 2. Empty /app/plugins places CodeStamp first and LastLook second with Start here highlight.
	plugRes := sessionReq(t, http.MethodGet, ts.URL+"/app/plugins", "", testOwner)
	plugHTML := readBody(t, plugRes)
	if plugRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/plugins status=%d", plugRes.StatusCode)
	}
	stIdx := strings.Index(plugHTML, `class="mp-dir-grid mp-starters-grid"`)
	if stIdx < 0 {
		t.Fatalf("missing starters grid on /app/plugins")
	}
	stHTML := plugHTML[stIdx:]
	stCR := strings.Index(stHTML, `data-plugin-tile="codestamp"`)
	stLastLook := strings.Index(stHTML, `data-plugin-tile="lastlook"`)
	if stCR < 0 || stLastLook < 0 || !(stCR < stLastLook) {
		t.Fatalf("expected CodeStamp before LastLook on /app/plugins, got cs=%d lastlook=%d", stCR, stLastLook)
	}
	if !strings.Contains(stHTML[:stLastLook], "is-recommended") || !strings.Contains(stHTML[:stLastLook], "Start here") {
		t.Fatalf("expected CodeStamp starter card on /app/plugins to have is-recommended and Start here highlight")
	}

	// 3. When LastLook is enabled without CodeStamp, the Plugins subbar surfaces the CodeStamp nudge.
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 20,
		SubscribedByEmail:   testOwner,
	}); err != nil {
		t.Fatal(err)
	}
	lastlookRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lastlook", "", testOwner)
	lastlookHTML := readBody(t, lastlookRes)
	if lastlookRes.StatusCode != http.StatusOK || !strings.Contains(lastlookHTML, `data-codestamp-nudge`) {
		t.Fatalf("expected data-codestamp-nudge banner on /app/marketplace/lastlook when CodeStamp is not enabled (status=%d)", lastlookRes.StatusCode)
	}

	// 4. Once CodeStamp is enabled, the nudge disappears and CodeStamp is the first tab in Plugins subbar.
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginPRSync,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeAllSessions,
		SubscribedByEmail:   testOwner,
	}); err != nil {
		t.Fatal(err)
	}
	lastlookAfterRes := sessionReq(t, http.MethodGet, ts.URL+"/app/marketplace/lastlook", "", testOwner)
	lastlookAfterHTML := readBody(t, lastlookAfterRes)
	if lastlookAfterRes.StatusCode != http.StatusOK || strings.Contains(lastlookAfterHTML, `data-codestamp-nudge`) {
		t.Fatalf("did not expect data-codestamp-nudge once CodeStamp is enabled (status=%d)", lastlookAfterRes.StatusCode)
	}
}

func TestOnboardingWizardFirstLoginLifecycleAPI(t *testing.T) {
	t.Parallel()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.googleIdentityVerify = func(ctx context.Context, raw string) (verifiedIdentity, error) {
		switch raw {
		case "new-personal":
			return verifiedIdentity{Email: "fresh@gmail.com", Name: "Fresh Dev"}, nil
		case "acme-admin":
			return verifiedIdentity{Email: "alice@acme.io", Name: "Alice Admin", Provider: tenant.ProviderGoogleHD, Subject: "acme.io", Domain: "acme.io"}, nil
		case "acme-coworker":
			return verifiedIdentity{Email: "bob@acme.io", Name: "Bob Dev", Provider: tenant.ProviderGoogleHD, Subject: "acme.io", Domain: "acme.io"}, nil
		default:
			return verifiedIdentity{}, errSignInOff
		}
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 0. Seeded existing user does not get auto-wizard.
	seedDash := sessionReq(t, http.MethodGet, ts.URL+"/app/dashboard", "", testOwner)
	seedHTML := readBody(t, seedDash)
	if seedDash.StatusCode != http.StatusOK {
		t.Fatalf("seeded dashboard status=%d", seedDash.StatusCode)
	}
	if strings.Contains(seedHTML, `data-wizard-auto="1"`) {
		t.Fatalf("seeded existing user must not get data-wizard-auto")
	}
	if !strings.Contains(seedHTML, `data-start-tour`) || !strings.Contains(seedHTML, "onboarding_wizard.") {
		t.Fatalf("expected Product tour menu item and onboarding_wizard.js script on signed-in dashboard")
	}

	// 1. Brand-new personal signup via Google OAuth gets data-wizard-auto="1".
	loginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(`{"id_token":"new-personal"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRes, err := http.DefaultClient.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	loginRes.Body.Close()
	if loginRes.StatusCode != http.StatusOK || len(loginRes.Cookies()) == 0 {
		t.Fatalf("new-personal login failed: status=%d cookies=%d", loginRes.StatusCode, len(loginRes.Cookies()))
	}
	freshCookies := loginRes.Cookies()

	doFresh := func(method, path, body string) (*http.Response, string) {
		t.Helper()
		var rdr *strings.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		var req *http.Request
		if rdr != nil {
			req, _ = http.NewRequest(method, ts.URL+path, rdr)
			req.Header.Set("Content-Type", "application/json")
		} else {
			req, _ = http.NewRequest(method, ts.URL+path, nil)
		}
		req.Header.Set("Origin", ts.URL)
		for _, c := range freshCookies {
			req.AddCookie(c)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res, readBody(t, res)
	}

	dashRes, dashHTML := doFresh(http.MethodGet, "/app/dashboard", "")
	if dashRes.StatusCode != http.StatusOK || !strings.Contains(dashHTML, `data-wizard-auto="1"`) {
		t.Fatalf("expected data-wizard-auto=1 after first-time login, status=%d", dashRes.StatusCode)
	}

	// 2. Updating unrelated ui_prefs via /app/live/preferences must preserve onboardingWizardPending.
	prefRes, prefBody := doFresh(http.MethodPost, "/app/live/preferences", `{"show_progress_bar":true}`)
	if prefRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/live/preferences status=%d body=%s", prefRes.StatusCode, prefBody)
	}
	_, dashAfterPref := doFresh(http.MethodGet, "/app/dashboard", "")
	if !strings.Contains(dashAfterPref, `data-wizard-auto="1"`) {
		t.Fatalf("expected data-wizard-auto=1 preserved after /app/live/preferences update")
	}

	// 3. Completing wizard via POST /app/onboarding/wizard persists done=true and clears data-wizard-auto.
	doneRes, doneBody := doFresh(http.MethodPost, "/app/onboarding/wizard", `{"action":"complete"}`)
	if doneRes.StatusCode != http.StatusOK || !strings.Contains(doneBody, `"wizard_done":true`) {
		t.Fatalf("POST /app/onboarding/wizard complete status=%d body=%s", doneRes.StatusCode, doneBody)
	}
	_, dashAfterDone := doFresh(http.MethodGet, "/app/dashboard", "")
	if strings.Contains(dashAfterDone, `data-wizard-auto="1"`) {
		t.Fatalf("expected data-wizard-auto removed after wizard completion")
	}

	// 4. Subsequent OAuth login by the same user must NOT re-arm the auto-start wizard.
	loginReq2, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(`{"id_token":"new-personal"}`))
	loginReq2.Header.Set("Content-Type", "application/json")
	loginRes2, err := http.DefaultClient.Do(loginReq2)
	if err != nil {
		t.Fatal(err)
	}
	loginRes2.Body.Close()
	_, dashRelogin := doFresh(http.MethodGet, "/app/dashboard", "")
	if strings.Contains(dashRelogin, `data-wizard-auto="1"`) {
		t.Fatalf("expected second login NOT to re-trigger data-wizard-auto")
	}

	// 5. Resetting wizard via POST /app/onboarding/wizard re-arms data-wizard-auto.
	resetRes, resetBody := doFresh(http.MethodPost, "/app/onboarding/wizard", `{"action":"reset"}`)
	if resetRes.StatusCode != http.StatusOK || !strings.Contains(resetBody, `"wizard_pending":true`) {
		t.Fatalf("POST /app/onboarding/wizard reset status=%d body=%s", resetRes.StatusCode, resetBody)
	}
	_, dashReset := doFresh(http.MethodGet, "/app/dashboard", "")
	if !strings.Contains(dashReset, `data-wizard-auto="1"`) {
		t.Fatalf("expected data-wizard-auto=1 after reset")
	}

	// 6. Corporate org admin + second coworker joining existing org both get first-login wizard!
	rAdmin, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(`{"id_token":"acme-admin"}`))
	rAdmin.Header.Set("Content-Type", "application/json")
	resAdmin, err := http.DefaultClient.Do(rAdmin)
	if err != nil {
		t.Fatal(err)
	}
	resAdmin.Body.Close()
	if resAdmin.StatusCode != http.StatusOK {
		t.Fatalf("acme-admin login status=%d", resAdmin.StatusCode)
	}
	aliceP, err := srv.accounts.PrincipalForEmail(context.Background(), "alice@acme.io")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(context.Background(), aliceP.OrgID, "team", "active", "cus_acme_wiz", "sub_acme_wiz"); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetOrgAutoEnableDomain(context.Background(), aliceP, true, false); err != nil {
		t.Fatal(err)
	}
	rCoworker, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(`{"id_token":"acme-coworker"}`))
	rCoworker.Header.Set("Content-Type", "application/json")
	resCoworker, err := http.DefaultClient.Do(rCoworker)
	if err != nil {
		t.Fatal(err)
	}
	resCoworker.Body.Close()
	if resCoworker.StatusCode != http.StatusOK || len(resCoworker.Cookies()) == 0 {
		t.Fatalf("acme-coworker login status=%d", resCoworker.StatusCode)
	}
	bobReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/dashboard", nil)
	for _, c := range resCoworker.Cookies() {
		bobReq.AddCookie(c)
	}
	bobRes, err := http.DefaultClient.Do(bobReq)
	if err != nil {
		t.Fatal(err)
	}
	bobHTML := readBody(t, bobRes)
	if bobRes.StatusCode != http.StatusOK || !strings.Contains(bobHTML, `data-wizard-auto="1"`) {
		t.Fatalf("expected new corporate coworker to get data-wizard-auto=1 on first login, status=%d", bobRes.StatusCode)
	}
}

func TestOnboardingWizardFirstLoginBrowserFlow(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.googleIdentityVerify = func(ctx context.Context, raw string) (verifiedIdentity, error) {
		if raw == "first-login-browser" {
			return verifiedIdentity{Email: "newdev@wizard.test", Name: "New Dev"}, nil
		}
		return verifiedIdentity{}, errSignInOff
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Perform first-time Google sign-in to obtain browser session cookie.
	loginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/google", strings.NewReader(`{"id_token":"first-login-browser"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRes, err := http.DefaultClient.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	loginRes.Body.Close()
	if loginRes.StatusCode != http.StatusOK || len(loginRes.Cookies()) == 0 {
		t.Fatalf("login failed: status=%d", loginRes.StatusCode)
	}

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	for _, c := range loginRes.Cookies() {
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": c.Name, "value": c.Value, "url": ts.URL,
		})
	}
	setChromeWindow(t, port, ws, 1440, 960)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
	})

	dumpShot := func(name string) {
		dir := strings.TrimSpace(os.Getenv("STEP23_VISUAL_SHOT_DIR"))
		if dir == "" {
			return
		}
		raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{"format": "png"})
		var res struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(raw, &res) == nil && res.Data != "" {
			if b, derr := base64.StdEncoding.DecodeString(res.Data); derr == nil {
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, name), b, 0o644)
			}
		}
	}

	// 1. First load of /app/dashboard automatically launches the onboarding wizard on Step 1.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(700 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "dashboard" && !document.querySelector("[data-onboarding-wizard]").hidden`)
	if curNav := evalJS(t, ws, `document.querySelector('.site-nav a[aria-current="page"]').textContent`); curNav != "Dashboard" {
		t.Fatalf("step 1 expected Dashboard active nav, got %q", curNav)
	}
	if prevHidden := evalJS(t, ws, `String(document.querySelector("[data-wizard-prev]").hidden)`); prevHidden != "true" {
		t.Fatalf("expected Previous button hidden on step 1, got %q", prevHidden)
	}
	dumpShot("wizard-step1-dashboard.png")

	clickNext := func(wantStepID, wantPath, wantNav string) {
		t.Helper()
		evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
		waitJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "`+wantStepID+`" && window.location.pathname === "`+wantPath+`" && (document.querySelector('.site-nav a[aria-current="page"], #account-menu a[aria-current="page"]') || {}).textContent === "`+wantNav+`" && window.__step23Wizard.state().targetFound === true`)
		time.Sleep(260 * time.Millisecond)
	}

	// 2 -> 7: Sessions, Runs, Launch, Brain, Watchtower, Plugins overview
	clickNext("sessions", "/app/sessions", "Sessions")
	clickNext("runs", "/app/runs", "Runs")
	clickNext("launch", "/app/launch", "Launch")
	launchCheck := evalJS(t, ws, `(function(){
		var comp = document.querySelector('section.launch-composer[aria-label="Session launch composer"]');
		var arrow = document.querySelector(".wizard-arrow");
		var txt = (document.querySelector("[data-wizard-tooltip]") || {}).textContent || "";
		if (!comp) return "missing_composer";
		var pl = arrow ? arrow.getAttribute("data-placement") : "";
		if (pl !== "bottom") return "launch_arrow_placement:" + pl;
		if (txt.indexOf("--enable-launches") < 0) return "missing_enable_launches_tip";
		if (txt.indexOf("Allowlisted exec") < 0) return "missing_allowlisted_badge";
		return "ok";
	})()`)
	if launchCheck != "ok" {
		t.Fatalf("Launch step check failed: %s", launchCheck)
	}
	dumpShot("wizard-step4-launch.png")
	clickNext("brain", "/app/brain", "Brain")
	clickNext("watchtower", "/app/watchtower", "Watchtower")
	wtCheck := evalJS(t, ws, `(function(){
		var head = document.querySelector(".wt-hero-head");
		var spot = document.querySelector("[data-wizard-spotlight]");
		var arrow = document.querySelector(".wizard-arrow");
		var tip = document.querySelector("[data-wizard-tooltip]");
		var txt = tip ? tip.textContent || "" : "";
		if (!head || !spot || !tip) return "missing_el";
		var pl = arrow ? arrow.getAttribute("data-placement") : "";
		if (pl !== "bottom") return "wt_arrow_placement:" + pl;
		if (txt.indexOf("Watchtower") < 0 || txt.indexOf("0 AI credits") < 0) return "missing_copy:" + txt;
		if (txt.indexOf("23step watchtower proxy") < 0) return "missing_proxy_cmd";
		var r = tip.getBoundingClientRect();
		if (r.left < -1 || r.right > window.innerWidth + 1 || r.top < -1 || r.bottom > window.innerHeight + 1) {
			return "tip_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
		}
		if (document.documentElement.scrollWidth > window.innerWidth + 1) {
			return "overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth;
		}
		return "ok";
	})()`)
	if wtCheck != "ok" {
		t.Fatalf("Watchtower step check failed: %s", wtCheck)
	}
	dumpShot("wizard-step6-watchtower.png")
	clickNext("plugins", "/app/plugins", "Plugins")

	// Verify Previous across full-page nav (Plugins -> Watchtower -> Brain) and back forward works cleanly.
	evalJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().stepId === "watchtower" && window.location.pathname === "/app/watchtower"`)
	evalJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().stepId === "brain" && window.location.pathname === "/app/brain"`)
	clickNext("watchtower", "/app/watchtower", "Watchtower")
	clickNext("plugins", "/app/plugins", "Plugins")

	// 7: Plugins -> CodeStamp spotlight & how-to explanation
	clickNext("plugins-codestamp", "/app/plugins", "Plugins")
	crCheck := evalJS(t, ws, `(function(){
		var tile = document.querySelector('[data-plugin-tile="codestamp"]');
		var spot = document.querySelector('[data-wizard-spotlight]');
		var title = (document.querySelector('[data-wizard-title]') || {}).textContent || "";
		var howTo = (document.querySelector('[data-wizard-howto]') || {}).textContent || "";
		if (!tile || !spot) return "missing_el";
		var tr = tile.getBoundingClientRect();
		var sr = spot.getBoundingClientRect();
		if (sr.left > tr.left + 2 || sr.right < tr.right - 2 || sr.top > tr.top + 2 || sr.bottom < tr.bottom - 2) {
			return "spot_mismatch:" + JSON.stringify({tr:tr,sr:sr});
		}
		if (title.indexOf("CodeStamp") < 0) return "bad_title:" + title;
		if (howTo.indexOf("How to use CodeStamp") < 0 || howTo.indexOf("Pro, Team, Enterprise") < 0 || howTo.indexOf("23step account") < 0) return "bad_howto:" + howTo;
		var img = document.querySelector('[data-wizard-media-img]');
		if (!img || !img.getAttribute("src") || img.getAttribute("src").indexOf("/app/pr-lastlook-preview.webp") < 0) return "missing_pr_shot";
		var trLink = document.querySelector('[data-wizard-plugin-link="techradar"]');
		if (!trLink) return "missing_techradar_link";
		return "ok";
	})()`)
	if crCheck != "ok" {
		t.Fatalf("CodeStamp spotlight check failed: %s", crCheck)
	}
	dumpShot("wizard-step7-plugins-codestamp.png")

	// 8: Plugins -> LastLook spotlight & how-to explanation
	clickNext("plugins-lastlook", "/app/plugins", "Plugins")
	lastlookCheck := evalJS(t, ws, `(function(){
		var tile = document.querySelector('[data-plugin-tile="lastlook"]');
		var spot = document.querySelector('[data-wizard-spotlight]');
		var title = (document.querySelector('[data-wizard-title]') || {}).textContent || "";
		var howTo = (document.querySelector('[data-wizard-howto]') || {}).textContent || "";
		if (!tile || !spot) return "missing_el";
		var tr = tile.getBoundingClientRect();
		var sr = spot.getBoundingClientRect();
		if (sr.left > tr.left + 2 || sr.right < tr.right - 2 || sr.top > tr.top + 2 || sr.bottom < tr.bottom - 2) {
			return "spot_mismatch:" + JSON.stringify({tr:tr,sr:sr});
		}
		if (title.indexOf("LastLook") < 0) return "bad_title:" + title;
		if (howTo.indexOf("How to use LastLook") < 0 || howTo.indexOf("CodeStamp") < 0) return "bad_howto:" + howTo;
		return "ok";
	})()`)
	if lastlookCheck != "ok" {
		t.Fatalf("LastLook spotlight check failed: %s", lastlookCheck)
	}
	dumpShot("wizard-step8-plugins-lastlook.png")

	// Verify Previous button returns cleanly to CodeStamp step, then Next returns to LastLook.
	evalJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "plugins-codestamp" && window.location.pathname === "/app/plugins"`)
	clickNext("plugins-lastlook", "/app/plugins", "Plugins")

	// 9: Marketplace -> CodeStamp is the FIRST tile with uniform heights and spotlighted!
	clickNext("marketplace", "/app/marketplace", "Marketplace")
	mpAudit := evalJS(t, ws, `(function(){
		var tiles = document.querySelectorAll('[data-plugin-tile]');
		if (tiles.length < 10) return "tile_count:" + tiles.length;
		if (tiles[0].getAttribute("data-plugin-tile") !== "codestamp") return "first_tile:" + tiles[0].getAttribute("data-plugin-tile");
		if (tiles[1].getAttribute("data-plugin-tile") !== "lastlook") return "second_tile:" + tiles[1].getAttribute("data-plugin-tile");
		var h0 = tiles[0].getBoundingClientRect().height;
		for (var i = 1; i < tiles.length; i++) {
			var hi = tiles[i].getBoundingClientRect().height;
			if (Math.abs(hi - h0) > 1.5) return "height_mismatch:" + i + ":" + hi + " vs " + h0;
		}
		return "ok";
	})()`)
	if mpAudit != "ok" {
		t.Fatalf("marketplace CodeStamp first + uniform height audit failed: %s", mpAudit)
	}
	dumpShot("wizard-step9-marketplace-codestamp.png")

	// Verify Previous across tab boundary (Marketplace -> Plugins: LastLook) works cleanly!
	evalJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "plugins-lastlook" && window.location.pathname === "/app/plugins" && document.querySelector('.site-nav a[aria-current="page"]').textContent === "Plugins"`)
	clickNext("marketplace", "/app/marketplace", "Marketplace")

	// 10: Organization -> dedicated orgs, teams, squads & invites page (profile menu)
	clickNext("organization", "/app/organization", "Organization")
	dumpShot("wizard-step10-organization.png")

	// 11: Settings -> Live Agent Dock & Desktop Overlay spotlighted on the right rail
	clickNext("live-dock", "/app/settings", "Settings")
	dockCheck := evalJS(t, ws, `(function(){
		var rail = document.querySelector("[data-dock-rail]");
		var arrow = document.querySelector(".wizard-arrow");
		if (!rail) return "missing_rail";
		var pl = arrow ? arrow.getAttribute("data-placement") : "";
		if (pl !== "left") return "arrow_placement:" + pl;
		var txt = (document.querySelector("[data-wizard-tooltip]") || {}).textContent || "";
		if (txt.indexOf("Notifications") < 0) return "missing_notifications_tab";
		return "ok";
	})()`)
	if dockCheck != "ok" {
		t.Fatalf("live-dock step spotlight check failed: %s", dockCheck)
	}
	dumpShot("wizard-step11-live-dock.png")

	// 12: Settings -> last step shows "Finish tour ✓"
	clickNext("settings", "/app/settings", "Settings")
	if lastBtn := evalJS(t, ws, `document.querySelector("[data-wizard-next]").textContent.trim()`); !strings.Contains(lastBtn, "Finish tour") {
		t.Fatalf("expected Finish tour label on final step, got %q", lastBtn)
	}
	dumpShot("wizard-step12-settings.png")

	// Verify Previous across same-tab (settings -> live-dock) works cleanly before finishing.
	evalJS(t, ws, `document.querySelector("[data-wizard-prev]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "live-dock" && window.location.pathname === "/app/settings"`)
	clickNext("settings", "/app/settings", "Settings")

	// Click Finish tour -> closes wizard & persists completion server-side!
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().active === false && document.querySelector("[data-onboarding-wizard]").hidden === true`)
	time.Sleep(350 * time.Millisecond)

	// Reload /app/dashboard -> wizard MUST NOT auto-open again.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/dashboard"})
	time.Sleep(700 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23Wizard && !!document.querySelector('[data-profile]')`)
	if reopened := evalJS(t, ws, `String(window.__step23Wizard.state().active)`); reopened != "false" {
		t.Fatalf("expected wizard to stay closed after reload once completed, active=%s", reopened)
	}

	// Account menu -> Product tour replays the wizard cleanly!
	evalJS(t, ws, `document.querySelector(".avatar-btn").click(); "ok"`)
	waitJS(t, ws, `document.querySelector("#account-menu").hidden === false`)
	evalJS(t, ws, `document.querySelector("[data-start-tour]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "dashboard"`)

	// Verify Free Cloud user sees Upgrade to Pro CTA on CodeStamp, and after upgrading to Pro,
	// enabling CodeStamp in-place through the spotlight on Plugins works seamlessly!
	evalJS(t, ws, `window.__step23Wizard.goToId("plugins-codestamp"); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "plugins-codestamp" && !!document.querySelector('[data-plugin-tile="codestamp"] a[href="/app/billing?plan=pro"]')`)
	newDevP, err := srv.accounts.PrincipalForEmail(context.Background(), "newdev@wizard.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(context.Background(), newDevP.OrgID, "pro", "active", "cus_wiz_pro", "sub_wiz_pro"); err != nil {
		t.Fatal(err)
	}
	cdpCall(t, ws, "Page.reload", map[string]any{})
	time.Sleep(700 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().stepId === "plugins-codestamp" && !!document.querySelector('[data-plugin-tile="codestamp"] form[action*="/subscribe"] button')`)
	evalJS(t, ws, `document.querySelector('[data-plugin-tile="codestamp"] form[action*="/subscribe"] button').click(); "ok"`)
	waitJS(t, ws, `!!document.querySelector('[data-plugin-tile="codestamp"].is-subscribed a[href="/app/marketplace/codestamp"]')`)

	// Mobile viewport (390x844): tooltip stays fully within viewport with zero horizontal overflow.
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	time.Sleep(350 * time.Millisecond)
	mobileAudit := evalJS(t, ws, `(function(){
		if (document.documentElement.scrollWidth > window.innerWidth) {
			return "overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth;
		}
		var tip = document.querySelector("[data-wizard-tooltip]");
		if (!tip) return "missing_tip";
		var r = tip.getBoundingClientRect();
		if (r.left < 0 || r.right > window.innerWidth + 1 || r.top < 0 || r.bottom > window.innerHeight + 1) {
			return "tip_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
		}
		return "ok";
	})()`)
	if mobileAudit != "ok" {
		t.Fatalf("mobile wizard viewport audit failed: %s", mobileAudit)
	}
	dumpShot("wizard-mobile-cr-badges.png")
}

type seededDemoWizardEnv struct {
	SessionID       string
	StepShareID     string
	LastLookShareID string
	TRShareID       string
	DRShareID       string
	SkilledShareID  string
	PrivAegisID     string
	QueuedStrID     string
}

func seedPublicLiveDemoSession(t *testing.T, ts *httptest.Server, srv *Server) seededDemoWizardEnv {
	t.Helper()
	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	const sessionID = "sess-live-demo-wizard-106"

	// Create 2 public runs in the same session so the run graph and timeline populate.
	run1Res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"run_name":"Reproduce 360px overflow","session_id":"`+sessionID+`","prompt":"Fix horizontal overflow on /app/sessions at 360px mobile viewport and add Chrome regression tests."}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, run1Res, &run1); err != nil {
		t.Fatalf("CreateRun 1: %v", err)
	}
	up := postFrame(t, ts, run1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-12-01T10:00:00Z",
		X: 120, Y: 80, WindowTitle: "23step · Sessions", App: "Chrome", URL: "https://app.23step.com/app/sessions",
	}, false)
	putPNG(t, up.UploadURL, tinyPNG(t))
	exitCode := 0
	dur := 620
	caller, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil {
		t.Fatalf("ResolveKey: %v", err)
	}
	if _, err := srv.accounts.RecordCommand(ctx, caller, tenant.CommandInput{
		RunID: run1.RunID, Command: "go test -v -run TestSessionsMobileLayout ./internal/api", Cwd: "/repo/web-app", Shell: "zsh",
		ExitCode: &exitCode, StartedAt: "2026-12-01T10:00:05Z", DurationMS: &dur,
	}); err != nil {
		t.Fatalf("RecordCommand: %v", err)
	}
	fin1 := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", "{}")
	fin1.Body.Close()

	share1Res := authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", "")
	var share1 contract.ShareResponse
	if err := decodeJSON(t, share1Res, &share1); err != nil {
		t.Fatalf("createShare 1: %v", err)
	}
	patch1 := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share1.ShareID, `{"visibility":"public"}`, testOwner)
	patch1.Body.Close()
	if patch1.StatusCode != http.StatusOK {
		t.Fatalf("make step public failed: %d", patch1.StatusCode)
	}

	const (
		lastlookShareID = "lastlookdemo11111111111111111111111"
		trShareID       = "trdemo22222222222222222222222222"
		drShareID       = "drdemo33333333333333333333333333"
		skilledShareID  = "skdemo66666666666666666666666666"
		privAegisID     = "aegispriv44444444444444444444444"
		queuedStrID     = "strqueued55555555555555555555555"
	)

	scJSON, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:         30,
		Verdict:       lastlook.VerdictBlocked,
		VerdictReason: "Unverified production edits after final diff.",
		TLDR:          "Fixed mobile overflow on /app/sessions with CSS grid minmax(0, 1fr).",
		WhatLastLookCaught: []lastlook.FindingItem{
			{Severity: "high", Category: "Unverified Surface", Title: "Production edits after test run", Evidence: "Edited app.css after last green run."},
		},
	})
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: sessionID, ShareID: lastlookShareID,
		Status: tenant.LastLookStatusReady, Title: "Fix Sessions View On Mobile",
		OwnerEmail: testOwner, Visibility: contract.VisPublic,
		Verdict: lastlook.VerdictBlocked, SectionsJSON: string(scJSON), Markdown: "# LastLook Report",
	}); err != nil {
		t.Fatalf("UpsertLastLookDocument: %v", err)
	}

	trJSON, _ := json.Marshal(techradar.StructuredTechRadarSweep{
		Summary: "Detected Go, Chrome DevTools, and Playwright signals across the mobile fix session.",
		Blips: []techradar.RadarBlipDraft{
			{TechKey: "go", Name: "Go", Quadrant: techradar.QuadLanguages, Ring: techradar.RingAdopted, Movement: "steady", Confidence: 96, Summary: "Primary backend runtime"},
			{TechKey: "chrome-devtools", Name: "Chrome DevTools CDP", Quadrant: techradar.QuadTools, Ring: techradar.RingAdopted, Movement: "promoted", Confidence: 92, Summary: "Headless browser regression suite"},
			{TechKey: "css-grid", Name: "CSS Grid", Quadrant: techradar.QuadPlatforms, Ring: techradar.RingTesting, Movement: "new", Confidence: 88, Summary: "Responsive mobile layout fixes"},
		},
	})
	if err := srv.accounts.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
		OrgID: ownerP.OrgID, SessionID: sessionID, ShareID: trShareID,
		Status: tenant.TechRadarStatusReady, Title: "Fix Sessions View On Mobile · TechRadar",
		OwnerEmail: testOwner, Visibility: contract.VisPublic,
		Summary: "6 stack blips swept onto the living sonar.",
		BlipsCreated: 3, SweepJSON: string(trJSON), Markdown: "# TechRadar",
	}); err != nil {
		t.Fatalf("UpsertTechRadarSweep: %v", err)
	}

	if err := srv.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID: ownerP.OrgID, SessionID: sessionID, ShareID: drShareID,
		Status: tenant.DebtRadarStatusReady, Title: "Fix Sessions View On Mobile · DebtRadar",
		OwnerEmail: testOwner, Visibility: contract.VisPublic,
		Score: 75, Verdict: "triage", ShortcutCount: 3, Markdown: "# DebtRadar",
	}); err != nil {
		t.Fatalf("UpsertDebtRadarDocument: %v", err)
	}

	if err := srv.accounts.UpsertSkilledDocument(ctx, tenant.SkilledDocument{
		OrgID: ownerP.OrgID, SessionID: sessionID, ShareID: skilledShareID,
		Status: tenant.SkilledStatusReady, SkillName: "mobile-overflow-audit",
		Title: "Mobile Overflow Audit Skill", OwnerEmail: testOwner,
		Visibility: contract.VisPublic, Markdown: "# SKILL.md",
	}); err != nil {
		t.Fatalf("UpsertSkilledDocument: %v", err)
	}

	// Private ready Aegis doc MUST NOT leak into public demo wizard data!
	if err := srv.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID: ownerP.OrgID, PluginID: tenant.PluginAegis, SessionID: sessionID, ShareID: privAegisID,
		Status: "ready", Title: "Private Aegis Audit",
		OwnerEmail: testOwner, Visibility: contract.VisPrivate,
		Score: 90, Verdict: "pass", Markdown: "# Private Aegis",
	}); err != nil {
		t.Fatalf("UpsertAuditDocument: %v", err)
	}

	// Public but non-ready (queued) Stride doc MUST NOT leak into live links!
	if err := srv.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
		OrgID: ownerP.OrgID, SessionID: sessionID, ShareID: queuedStrID,
		Status: tenant.StrideStatusQueued, Title: "Queued Stride",
		OwnerEmail: testOwner, Visibility: contract.VisPublic,
	}); err != nil {
		t.Fatalf("UpsertStrideDocument: %v", err)
	}

	return seededDemoWizardEnv{
		SessionID:       sessionID,
		StepShareID:     share1.ShareID,
		LastLookShareID: lastlookShareID,
		TRShareID:       trShareID,
		DRShareID:       drShareID,
		SkilledShareID:  skilledShareID,
		PrivAegisID:     privAegisID,
		QueuedStrID:     queuedStrID,
	}
}

func TestLiveDemoWizardAPIAndPrivacy(t *testing.T) {
	t.Parallel()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	env := seedPublicLiveDemoSession(t, ts, srv)

	// 1. Static PR LastLook screenshot asset is served publicly with image/webp + strict CSP.
	imgRes, err := http.Get(ts.URL + "/app/pr-lastlook-preview.webp")
	if err != nil {
		t.Fatalf("GET /app/pr-lastlook-preview.webp: %v", err)
	}
	imgBody := readBody(t, imgRes)
	if imgRes.StatusCode != http.StatusOK || imgRes.Header.Get("Content-Type") != "image/webp" || !bytes.HasPrefix([]byte(imgBody), []byte("RIFF")) {
		t.Fatalf("unexpected /app/pr-lastlook-preview.webp response: status=%d ct=%q len=%d", imgRes.StatusCode, imgRes.Header.Get("Content-Type"), len(imgBody))
	}
	if csp := imgRes.Header.Get("Content-Security-Policy"); csp != "default-src 'none'" {
		t.Fatalf("expected strict CSP on image asset, got %q", csp)
	}

	// 2. Signed-out public step, session, LastLook, and TechRadar pages all embed the live demo wizard
	// with live same-origin public plugin links and zero private/unready leaks.
	pages := []struct {
		name string
		path string
		kind string
	}{
		{"step", "/s/" + env.StepShareID, "step"},
		{"session", "/app/sessions/" + env.SessionID, "session"},
		{"lastlook", "/c/" + env.LastLookShareID, "lastlook"},
		{"techradar", "/n/" + env.TRShareID, "techradar"},
	}
	for _, pg := range pages {
		res := sessionReq(t, http.MethodGet, ts.URL+pg.path, "", "")
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("anon GET %s (%s) status=%d", pg.path, pg.name, res.StatusCode)
		}
		for _, want := range []string{
			`id="step23-demo-wizard-data"`,
			`data-demo-wizard="1"`,
			`onboarding_wizard.`,
			`data-start-tour`,
			`/app/pr-lastlook-preview.webp`,
			`"pageKind":"` + pg.kind + `"`,
			`/n/` + env.TRShareID,
			`/c/` + env.LastLookShareID,
			`/d/` + env.DRShareID,
			`/k/` + env.SkilledShareID,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("anon %s (%s) missing %q", pg.name, pg.path, want)
			}
		}
		if strings.Contains(body, env.PrivAegisID) {
			t.Fatalf("anon %s leaked private Aegis share_id %q", pg.name, env.PrivAegisID)
		}
		if strings.Contains(body, env.QueuedStrID) {
			t.Fatalf("anon %s leaked queued non-ready Stride share_id %q", pg.name, env.QueuedStrID)
		}
	}

	// 3. Signed-in owner viewing the same public step does NOT get demo wizard payload or public banner.
	ownerRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+env.StepShareID, "", testOwner)
	ownerBody := readBody(t, ownerRes)
	if ownerRes.StatusCode != http.StatusOK {
		t.Fatalf("owner GET /s/%s status=%d", env.StepShareID, ownerRes.StatusCode)
	}
	if strings.Contains(ownerBody, `data-demo-wizard="1"`) || strings.Contains(ownerBody, `id="public-demo-banner"`) {
		t.Fatalf("signed-in owner must not receive public demo wizard payload or banner")
	}
}

func TestLiveDemoWizardBrowserFlowAndPRLastLookPopup(t *testing.T) {
	requireChrome(t)
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	var wizardPersistHits atomic.Int64
	baseHandler := srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/onboarding/wizard" {
			wizardPersistHits.Add(1)
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	env := seedPublicLiveDemoSession(t, ts, srv)

	port, ws, logBuf := launchChrome(t, devToolsLoopbackArgs()...)
	setChromeWindow(t, port, ws, 1440, 960)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
	})

	dumpShot := func(name string) {
		dir := strings.TrimSpace(os.Getenv("STEP23_VISUAL_SHOT_DIR"))
		if dir == "" {
			return
		}
		raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{"format": "png"})
		var res struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(raw, &res) == nil && res.Data != "" {
			if b, derr := base64.StdEncoding.DecodeString(res.Data); derr == nil {
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, name), b, 0o644)
			}
		}
	}

	// 1. Anonymous first visit to live demo /s/{shareID}?event=all auto-launches the demo wizard!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + env.StepShareID + "?event=all"})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23Wizard && window.__step23Wizard.state().mode === "demo" && window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "demo-welcome" && !document.querySelector("[data-onboarding-wizard]").hidden`)
	time.Sleep(350 * time.Millisecond)
	dumpShot("demo-wizard-step1-welcome.png")

	// 2. Advance Next -> Replay -> Inspector -> PR LastLook Badge pop-up!
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-replay"`)
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-inspector"`)
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-pr-lastlook-badge" && (function(){ var img = document.querySelector("[data-wizard-media-img]"); return !!(img && img.complete && img.naturalWidth > 800 && img.naturalHeight > 600); })()`)
	time.Sleep(300 * time.Millisecond)

	prPopupAudit := evalJS(t, ws, `(function(){
		var tip = document.querySelector("[data-wizard-tooltip]");
		var title = (document.querySelector("[data-wizard-title]") || {}).textContent || "";
		var body = (document.querySelector("[data-wizard-body]") || {}).textContent || "";
		var img = document.querySelector("[data-wizard-media-img]");
		var tr = document.querySelector('[data-wizard-plugin-link="techradar"]');
		var ct = document.querySelector('[data-wizard-plugin-link="lastlook"]');
		var dr = document.querySelector('[data-wizard-plugin-link="debtradar"]');
		var sk = document.querySelector('[data-wizard-plugin-link="skilled"]');
		if (!tip || !img || !tr || !ct || !dr || !sk) return "missing_elements";
		if (title.indexOf("CodeStamp") < 0 || title.indexOf("PR") < 0) return "bad_title:" + title;
		if (body.indexOf("CodeStamp") < 0 || body.indexOf("PR description") < 0) return "bad_body:" + body;
		if (tr.getAttribute("href") !== "/n/`+env.TRShareID+`") return "bad_tr_href:" + tr.getAttribute("href");
		if (ct.getAttribute("href") !== "/c/`+env.LastLookShareID+`") return "bad_lastlook_href:" + ct.getAttribute("href");
		if (dr.getAttribute("href") !== "/d/`+env.DRShareID+`") return "bad_dr_href:" + dr.getAttribute("href");
		if (sk.getAttribute("href") !== "/k/`+env.SkilledShareID+`") return "bad_sk_href:" + sk.getAttribute("href");
		var r = tip.getBoundingClientRect();
		if (r.left < 0 || r.right > window.innerWidth + 1 || r.top < 0 || r.bottom > window.innerHeight + 1) {
			return "desktop_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
		}
		if (document.documentElement.scrollWidth > window.innerWidth + 1) {
			return "desktop_overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth;
		}
		return "ok";
	})()`)
	if prPopupAudit != "ok" {
		t.Fatalf("PR LastLook badge popup audit failed: %s", prPopupAudit)
	}
	dumpShot("demo-wizard-step4-pr-lastlook-badge.png")

	// 3. Clicking the PR screenshot opens the full-resolution lightbox, and closing keeps wizard active.
	evalJS(t, ws, `document.querySelector("[data-wizard-media-zoom]").click(); "ok"`)
	waitJS(t, ws, `!document.getElementById("step23-wizard-lightbox").hidden && document.querySelector("[data-wizard-lb-img]").complete`)
	time.Sleep(200 * time.Millisecond)
	dumpShot("demo-wizard-lightbox.png")
	evalJS(t, ws, `document.querySelector("[data-wizard-lb-close]").click(); "ok"`)
	waitJS(t, ws, `document.getElementById("step23-wizard-lightbox").hidden === true && window.__step23Wizard.state().active === true`)

	// 4. Mobile 390x844 audit on the PR LastLook Badge pop-up: zero horizontal overflow and tooltip stays in bounds!
	setChromeWindow(t, port, ws, 390, 844)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true,
	})
	time.Sleep(350 * time.Millisecond)
	mobileAudit := evalJS(t, ws, `(function(){
		if (document.documentElement.scrollWidth > window.innerWidth) {
			return "overflow:" + document.documentElement.scrollWidth + ">" + window.innerWidth;
		}
		var tip = document.querySelector("[data-wizard-tooltip]");
		if (!tip) return "missing_tip";
		var r = tip.getBoundingClientRect();
		if (r.left < 0 || r.right > window.innerWidth + 1 || r.top < 0 || r.bottom > window.innerHeight + 1) {
			return "tip_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
		}
		return "ok";
	})()`)
	if mobileAudit != "ok" {
		t.Fatalf("mobile PR LastLook badge popup audit failed: %s", mobileAudit)
	}
	dumpShot("demo-wizard-mobile-pr-lastlook-badge.png")

	// 5. Return to desktop and verify Watchtower, Launch, and TechRadar steps in the live demo tour!
	setChromeWindow(t, port, ws, 1440, 960)
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
	})
	time.Sleep(250 * time.Millisecond)

	// Step 5: Watchtower centered card
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-watchtower"`)
	time.Sleep(200 * time.Millisecond)
	demoWtAudit := evalJS(t, ws, `(function(){
		var tip = document.querySelector("[data-wizard-tooltip]");
		var title = (document.querySelector("[data-wizard-title]") || {}).textContent || "";
		var body = (document.querySelector("[data-wizard-body]") || {}).textContent || "";
		if (!tip) return "missing_tip";
		if (title.indexOf("Watchtower") < 0) return "bad_title:" + title;
		if (body.indexOf("0 AI credits") < 0 || body.indexOf("RE2") < 0) return "bad_body:" + body;
		var r = tip.getBoundingClientRect();
		if (r.left < 0 || r.right > window.innerWidth + 1 || r.top < 0 || r.bottom > window.innerHeight + 1) {
			return "desktop_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
		}
		return "ok";
	})()`)
	if demoWtAudit != "ok" {
		t.Fatalf("demo Watchtower step audit failed: %s", demoWtAudit)
	}
	dumpShot("demo-wizard-step5-watchtower.png")

	// Step 6: Launch centered card
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-launch"`)
	time.Sleep(200 * time.Millisecond)
	demoLaunchAudit := evalJS(t, ws, `(function(){
		var tip = document.querySelector("[data-wizard-tooltip]");
		var title = (document.querySelector("[data-wizard-title]") || {}).textContent || "";
		var body = (document.querySelector("[data-wizard-body]") || {}).textContent || "";
		if (!tip) return "missing_tip";
		if (title.indexOf("Launch") < 0) return "bad_title:" + title;
		if (body.indexOf("MCP handoff") < 0 || body.indexOf("/s/") < 0) return "bad_body:" + body;
		var r = tip.getBoundingClientRect();
		if (r.left < 0 || r.right > window.innerWidth + 1 || r.top < 0 || r.bottom > window.innerHeight + 1) {
			return "desktop_oob:" + JSON.stringify({r:r, vw:window.innerWidth, vh:window.innerHeight});
		}
		return "ok";
	})()`)
	if demoLaunchAudit != "ok" {
		t.Fatalf("demo Launch step audit failed: %s", demoLaunchAudit)
	}
	dumpShot("demo-wizard-step6-launch.png")

	// Step 7: TechRadar & Start Free final step
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-techradar-plugins"`)
	if lastBtn := evalJS(t, ws, `document.querySelector("[data-wizard-next]").textContent.trim()`); !strings.Contains(lastBtn, "Finish tour") {
		t.Fatalf("expected Finish tour label on final demo step, got %q", lastBtn)
	}

	// Jump back to PR CodeStamp step and click the TechRadar link right inside the pop-up!
	evalJS(t, ws, `window.__step23Wizard.goToId("demo-pr-lastlook-badge"); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-pr-lastlook-badge"`)
	evalJS(t, ws, `document.querySelector('[data-wizard-plugin-link="techradar"]').click(); "ok"`)
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `window.location.pathname === "/n/`+env.TRShareID+`" && !!window.__step23Wizard && window.__step23Wizard.state().mode === "demo" && window.__step23Wizard.state().pageKind === "techradar" && window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "demo-techradar-sonar"`)
	time.Sleep(350 * time.Millisecond)
	dumpShot("demo-wizard-techradar-sonar.png")

	// 6. Finish the TechRadar tour -> persists locally with ZERO signed-in API POSTs.
	evalJS(t, ws, `window.__step23Wizard.goTo(3); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().stepId === "demo-start-free"`)
	evalJS(t, ws, `document.querySelector("[data-wizard-next]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().active === false && document.querySelector("[data-onboarding-wizard]").hidden === true`)
	if hits := wizardPersistHits.Load(); hits != 0 {
		t.Fatalf("signed-out demo wizard unexpectedly called /app/onboarding/wizard %d times", hits)
	}

	// 7. Reloading /s/{shareID} keeps the wizard closed once dismissed/completed; clicking Product tour replays it!
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + env.StepShareID})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__step23Wizard && !!document.querySelector("[data-start-tour]")`)
	if activeAfter := evalJS(t, ws, `String(window.__step23Wizard.state().active)`); activeAfter != "false" {
		t.Fatalf("expected demo wizard to stay closed on reload after completion, got active=%s", activeAfter)
	}
	evalJS(t, ws, `document.querySelector("[data-start-tour]").click(); "ok"`)
	waitJS(t, ws, `window.__step23Wizard.state().active === true && window.__step23Wizard.state().stepId === "demo-welcome"`)
}
