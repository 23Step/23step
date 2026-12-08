package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func TestGoogleHDAutomaticOrgsAndSettingsFlow(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com", ServeApp: "1",
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	identities := map[string]verifiedIdentity{
		"tok-alice": {Email: "alice@acme.com", Name: "Alice Founder", Provider: tenant.ProviderGoogleHD, Subject: "acme.com", Domain: "acme.com"},
		"tok-bob":   {Email: "bob@acme.com", Name: "Bob Dev", Provider: tenant.ProviderGoogleHD, Subject: "acme.com", Domain: "acme.com"},
		"tok-erin":  {Email: "erin@acme.com", Name: "Erin Eng", Provider: tenant.ProviderGoogleHD, Subject: "acme.com", Domain: "acme.com"},
		"tok-gmail": {Email: "solo@gmail.com", Name: "Solo Builder"},
	}
	srv.googleIdentityVerify = func(_ context.Context, raw string) (verifiedIdentity, error) {
		id, ok := identities[raw]
		if !ok {
			return verifiedIdentity{}, errors.New("bad token")
		}
		return id, nil
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ts.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	oauthLogin := func(tok string) (*http.Cookie, map[string]any) {
		t.Helper()
		start := doAccept(t, ts, http.MethodGet, "/auth/start", "app.23step.com", "text/html", "")
		var oc *http.Cookie
		for _, c := range start.cookies {
			if c.Name == oauthCookie {
				oc = c
			}
		}
		if oc == nil {
			t.Fatal("missing oauth cookie")
		}
		pending, ok := openOAuth(srv.sessionKey(), oc.Value, time.Now())
		if !ok {
			t.Fatal("invalid oauth pending")
		}
		done := postGoogle(t, ts, `{"id_token":"`+tok+`","state":"`+pending.State+`"}`, oc)
		if done.code != http.StatusOK {
			t.Fatalf("authGoogle %s = %d %s", tok, done.code, done.body)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(done.body), &out); err != nil {
			t.Fatal(err)
		}
		var sess *http.Cookie
		for _, c := range done.cookies {
			if c.Name == sessionCookie {
				sess = c
			}
		}
		if sess == nil {
			t.Fatal("missing session cookie")
		}
		return sess, out
	}

	// 1. Alice (Google Workspace hd=acme.com) signs in -> automatic domain org. The setup
	// wizard is retired, so she is not detoured; /app/onboarding forwards to Settings,
	// which holds the org access roster.
	aliceCookie, aliceOut := oauthLogin("tok-alice")
	if next, _ := aliceOut["next"].(string); strings.Contains(next, "onboarding") {
		t.Fatalf("alice next = %q, want no onboarding detour", next)
	}
	appRedir := doCookie(t, ts, http.MethodGet, "/app", "app.23step.com", "text/html", aliceCookie)
	if appRedir.code != http.StatusFound || strings.Contains(appRedir.header.Get("Location"), "onboarding") {
		t.Fatalf("alice /app = %d %q", appRedir.code, appRedir.header.Get("Location"))
	}
	oldWizard := doCookie(t, ts, http.MethodGet, "/app/onboarding?step=org", "app.23step.com", "text/html", aliceCookie)
	if oldWizard.code != http.StatusFound || oldWizard.header.Get("Location") != "/app/settings" {
		t.Fatalf("/app/onboarding = %d %q, want 302 to /app/settings", oldWizard.code, oldWizard.header.Get("Location"))
	}
	orgPage := doCookie(t, ts, http.MethodGet, "/app/organization", "app.23step.com", "text/html", aliceCookie)
	if orgPage.code != http.StatusOK || !strings.Contains(orgPage.body, "Enable all (@acme.com)") || strings.Contains(orgPage.body, `href="/app/onboarding"`) {
		t.Fatalf("alice organization access unexpected: %d\n%s", orgPage.code, orgPage.body)
	}

	// 2. A personal Gmail user is isolated from acme.com and also lands straight in the app.
	_, gmailOut := oauthLogin("tok-gmail")
	if gmailOut["onboarding"] != nil {
		t.Fatalf("gmail login still flags onboarding: %+v", gmailOut)
	}
	if next, _ := gmailOut["next"].(string); strings.Contains(next, "onboarding") {
		t.Fatalf("gmail next = %q, want no onboarding detour", next)
	}

	// 3. Bob (hd=acme.com) signs in before "All" is enabled -> held at "Account not enabled for acme.com".
	bobCookie, bobOut := oauthLogin("tok-bob")
	if bobOut["disabled"] != true {
		t.Fatalf("expected bob disabled=true, got %+v", bobOut)
	}
	bobSteps := doCookie(t, ts, http.MethodGet, "/app/steps", "app.23step.com", "text/html", bobCookie)
	if bobSteps.code != http.StatusForbidden || !strings.Contains(bobSteps.body, "Account not enabled for acme.com") || !strings.Contains(bobSteps.body, "alice@acme.com") {
		t.Fatalf("bob disabled gate = %d\n%s", bobSteps.code, bobSteps.body)
	}
	bobJSON := doCookie(t, ts, http.MethodGet, "/app/steps", "app.23step.com", "application/json", bobCookie)
	if bobJSON.code != http.StatusForbidden || !strings.Contains(bobJSON.body, "not enabled") {
		t.Fatalf("bob disabled JSON = %d %s", bobJSON.code, bobJSON.body)
	}

	// 4. On Free (1 seat), clicking "Enable all" when Bob is on the roster is blocked by the 1-seat limit.
	freeEnableAll := postSettings(t, ts, srv, "alice@acme.com", map[string]any{"action": "org_enable_all"})
	if freeEnableAll.StatusCode != http.StatusForbidden || !strings.Contains(readBody(t, freeEnableAll), "1 enabled seat") {
		t.Fatalf("expected 403 seat limit on free org_enable_all, got %d", freeEnableAll.StatusCode)
	}

	// Upgrade acme.com to Team (up to 8 seats), then Alice clicks "Enable all" -> Bob and future Erin are enabled!
	alicePrincipal, err := srv.accounts.PrincipalForEmail(context.Background(), "alice@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(context.Background(), alicePrincipal.OrgID, "team", "active", "cus_acme", "sub_acme"); err != nil {
		t.Fatal(err)
	}
	enableAllRes := postSettings(t, ts, srv, "alice@acme.com", map[string]any{"action": "org_enable_all"})
	if enableAllRes.StatusCode != http.StatusOK {
		t.Fatalf("org_enable_all = %d %s", enableAllRes.StatusCode, readBody(t, enableAllRes))
	}
	enableAllRes.Body.Close()

	bobStepsAfter := doCookie(t, ts, http.MethodGet, "/app/steps", "app.23step.com", "text/html", bobCookie)
	if bobStepsAfter.code != http.StatusOK {
		t.Fatalf("bob /app/steps after enable all = %d", bobStepsAfter.code)
	}
	erinCookie, erinOut := oauthLogin("tok-erin")
	if erinOut["disabled"] == true {
		t.Fatalf("erin should be auto-enabled when auto_enable_domain=1: %+v", erinOut)
	}
	erinSteps := doCookie(t, ts, http.MethodGet, "/app/steps", "app.23step.com", "text/html", erinCookie)
	if erinSteps.code != http.StatusOK {
		t.Fatalf("erin /app/steps = %d", erinSteps.code)
	}

	// 5. Alice turns Bob OFF individually -> Bob is blocked again while Erin stays enabled.
	disableBob := postSettings(t, ts, srv, "alice@acme.com", map[string]any{
		"action": "org_set_member_enabled", "email": "bob@acme.com", "enabled": false,
	})
	if disableBob.StatusCode != http.StatusOK {
		t.Fatalf("disable bob = %d", disableBob.StatusCode)
	}
	disableBob.Body.Close()

	bobBlocked := doCookie(t, ts, http.MethodGet, "/app/steps", "app.23step.com", "text/html", bobCookie)
	if bobBlocked.code != http.StatusForbidden || !strings.Contains(bobBlocked.body, "Account not enabled for acme.com") {
		t.Fatalf("bob after individual disable = %d", bobBlocked.code)
	}
	erinStillOK := doCookie(t, ts, http.MethodGet, "/app/steps", "app.23step.com", "text/html", erinCookie)
	if erinStillOK.code != http.StatusOK {
		t.Fatalf("erin should remain enabled: %d", erinStillOK.code)
	}
}

func TestOrgAccessSettingsBrowser(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	aliceP, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.GoogleIdentityLogin("alice@acme.com", "acme.com"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = srv.accounts.EnsureIdentityOrg(ctx, tenant.GoogleIdentityLogin("bob@acme.com", "acme.com"))
	if _, err := srv.accounts.AddOrgMembers(ctx, aliceP, "carol@acme.com, dave@acme.com", false); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, aliceP.OrgID, "team", "active", "cus_acme", "sub_acme"); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1280, 920)

	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie("alice@acme.com").Value, "url": ts.URL,
	})

	// 1. Organization: org access, individual toggles & "Enable all (@acme.com)".
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/organization"})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector("[data-org-enable-all]") && document.querySelector("[data-enabled-summary]").textContent.indexOf("1 of 4 enabled") >= 0`)
	time.Sleep(900 * time.Millisecond)

	// Toggle bob@acme.com On individually, then click "Enable all (@acme.com)".
	evalJS(t, ws, `document.querySelector('[data-member-switch][data-email="bob@acme.com"]').click()`)
	waitJS(t, ws, `document.querySelector("[data-enabled-summary]").textContent.indexOf("2 of 4 enabled") >= 0`)
	evalJS(t, ws, `document.querySelector("[data-org-enable-all]").click()`)
	waitJS(t, ws, `document.querySelector("[data-enabled-summary]").textContent.indexOf("4 of 4 enabled") >= 0 && document.querySelector("[data-org-enable-all]").classList.contains("btn-all-active")`)
	// Turn dave@acme.com Off individually.
	evalJS(t, ws, `document.querySelector('[data-member-switch][data-email="dave@acme.com"]').click()`)
	waitJS(t, ws, `document.querySelector("[data-enabled-summary]").textContent.indexOf("3 of 4 enabled") >= 0`)
	time.Sleep(900 * time.Millisecond)

	// 2. Disabled member gate screen in browser for dave@acme.com.
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie("dave@acme.com").Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf("Account not enabled for acme.com") >= 0`)
	time.Sleep(1000 * time.Millisecond)
}

func TestSettingsRemoveUserConfirmDialogMarkup(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: "bob@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	tm, err := srv.accounts.CreateTeam(ctx, ownerP, "Platform")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, ownerP, tm.ID, "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	sq, err := srv.accounts.CreateSquad(ctx, ownerP, tm.ID, "Checkout")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddSquadMember(ctx, ownerP, sq.ID, "bob@example.com"); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ownerHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/organization", "", testOwner))
	for _, want := range []string{
		`id="confirm-remove-user-dialog"`,
		`data-confirm-remove`,
		`Are you sure you want to remove bob@example.com from `,
		`Are you sure you want to remove bob@example.com from Platform?`,
		`Are you sure you want to remove bob@example.com from Checkout?`,
	} {
		if !strings.Contains(ownerHTML, want) {
			t.Fatalf("owner organization page missing %q", want)
		}
	}

	memberHTML := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/organization", "", "bob@example.com"))
	if strings.Contains(memberHTML, `id="confirm-remove-user-dialog"`) {
		t.Fatal("non-owner member organization page should not render remove confirmation dialog")
	}
}

func TestSettingsRemoveUserConfirmDialogBrowser(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	aliceP, _, err := srv.accounts.EnsureIdentityOrg(ctx, tenant.GoogleIdentityLogin("alice@acme.com", "acme.com"))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, aliceP.OrgID, "team", "active", "cus_acme", "sub_acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.AddOrgMembers(ctx, aliceP, "bob@acme.com, carol@acme.com", true); err != nil {
		t.Fatal(err)
	}
	tm, err := srv.accounts.CreateTeam(ctx, aliceP, "Platform")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{"alice@acme.com", "bob@acme.com", "carol@acme.com"} {
		if err := srv.accounts.AddTeamMember(ctx, aliceP, tm.ID, em); err != nil {
			t.Fatal(err)
		}
	}
	sq, err := srv.accounts.CreateSquad(ctx, aliceP, tm.ID, "Checkout")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{"alice@acme.com", "bob@acme.com", "carol@acme.com"} {
		if err := srv.accounts.AddSquadMember(ctx, aliceP, sq.ID, em); err != nil {
			t.Fatal(err)
		}
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1280, 920)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie("alice@acme.com").Value, "url": ts.URL,
	})

	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/organization"})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("confirm-remove-user-dialog") && !!document.querySelector('button[aria-label="Remove bob@acme.com from org"]')`)

	// 1. Squad remove -> opens "Are you sure" dialog -> Cancel keeps bob in Checkout.
	evalJS(t, ws, `document.querySelector('button[aria-label="Remove bob@acme.com from Checkout"]').click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === true && document.getElementById("confirm-remove-user-title").textContent === "Remove user from squad?" && document.getElementById("confirm-remove-user-msg").textContent.indexOf("Are you sure you want to remove bob@acme.com from Checkout?") >= 0 && document.getElementById("confirm-remove-user-email").textContent === "bob@acme.com" && document.activeElement === document.querySelector("#confirm-remove-user-dialog [data-confirm-cancel]")`)
	evalJS(t, ws, `document.querySelector("#confirm-remove-user-dialog [data-confirm-cancel]").click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === false`)
	if !srv.accounts.SharesSquad(ctx, aliceP.OrgID, "alice@acme.com", "bob@acme.com") {
		t.Fatal("bob should remain in Checkout squad after clicking Cancel")
	}

	// 2. Team remove -> Escape dismisses without removing; confirming removes bob from Platform (and Checkout).
	evalJS(t, ws, `document.querySelector('button[aria-label="Remove bob@acme.com from Platform"]').click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === true && document.getElementById("confirm-remove-user-title").textContent === "Remove user from team?" && document.getElementById("confirm-remove-user-msg").textContent.indexOf("Are you sure you want to remove bob@acme.com from Platform?") >= 0`)
	cdpCall(t, ws, "Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "Escape", "code": "Escape", "windowsVirtualKeyCode": 27})
	cdpCall(t, ws, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "Escape", "code": "Escape", "windowsVirtualKeyCode": 27})
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === false`)
	if !srv.accounts.SharesTeam(ctx, aliceP.OrgID, "alice@acme.com", "bob@acme.com") {
		t.Fatal("bob should remain in Platform team after pressing Escape")
	}

	evalJS(t, ws, `document.querySelector('button[aria-label="Remove bob@acme.com from Platform"]').click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === true`)
	evalJS(t, ws, `document.querySelector("#confirm-remove-user-dialog [data-confirm-accept]").click()`)
	waitJS(t, ws, `!document.querySelector('button[aria-label="Remove bob@acme.com from Platform"]') && !!document.querySelector('button[aria-label="Remove bob@acme.com from org"]')`)
	if srv.accounts.SharesTeam(ctx, aliceP.OrgID, "alice@acme.com", "bob@acme.com") {
		t.Fatal("bob should be removed from Platform team after confirming")
	}
	if !srv.accounts.IsMember(ctx, aliceP.OrgID, "bob@acme.com") {
		t.Fatal("bob should still be an org member after team removal")
	}

	// 3. Org remove -> opens centered dialog, verify geometry + screenshot, Cancel keeps bob, Confirm removes bob.
	evalJS(t, ws, `document.querySelector('button[aria-label="Remove bob@acme.com from org"]').scrollIntoView({block:"center"})`)
	evalJS(t, ws, `document.querySelector('button[aria-label="Remove bob@acme.com from org"]').click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === true && document.getElementById("confirm-remove-user-title").textContent === "Remove user from organization?" && document.getElementById("confirm-remove-user-msg").textContent.indexOf("Are you sure you want to remove bob@acme.com from") >= 0 && document.querySelector("#confirm-remove-user-dialog [data-confirm-accept]").textContent === "Remove user"`)
	dlgGeom := evalJS(t, ws, `(function(){
		var r = document.getElementById("confirm-remove-user-dialog").getBoundingClientRect();
		if (r.width < 320 || r.width > 500) return "width=" + r.width;
		if (r.height < 140 || r.height > 420) return "height=" + r.height;
		if (r.left < 0 || r.right > window.innerWidth) return "horiz";
		if (r.top < 0 || r.bottom > window.innerHeight) return "vert";
		return "ok";
	})()`)
	if dlgGeom != "ok" {
		t.Fatalf("confirm dialog geometry check failed: %s", dlgGeom)
	}
	saveShot(t, ws, "settings-remove-user-confirm-dialog.png")
	time.Sleep(800 * time.Millisecond)

	// Cancel keeps bob in org.
	evalJS(t, ws, `document.querySelector("#confirm-remove-user-dialog [data-confirm-cancel]").click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === false`)
	if !srv.accounts.IsMember(ctx, aliceP.OrgID, "bob@acme.com") {
		t.Fatal("bob should remain in org after cancelling org removal")
	}

	// Confirm removes bob from org while carol remains.
	evalJS(t, ws, `document.querySelector('button[aria-label="Remove bob@acme.com from org"]').click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === true`)
	evalJS(t, ws, `document.querySelector("#confirm-remove-user-dialog [data-confirm-accept]").click()`)
	waitJS(t, ws, `!document.querySelector('button[aria-label="Remove bob@acme.com from org"]') && !!document.querySelector('button[aria-label="Remove carol@acme.com from org"]')`)
	if srv.accounts.IsMember(ctx, aliceP.OrgID, "bob@acme.com") {
		t.Fatal("bob should be removed from org after confirming")
	}
	if !srv.accounts.IsMember(ctx, aliceP.OrgID, "carol@acme.com") {
		t.Fatal("carol should remain an org member")
	}

	// 4. Soft navigation to /app/organization -> dialog still intercepts Remove clicks.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.querySelector('#account-menu a[href="/app/organization"]') && !!window.__step23SoftNav`)
	evalJS(t, ws, `document.querySelector('#account-menu a[href="/app/organization"]').click()`)
	waitJS(t, ws, `location.pathname === "/app/organization" && !!document.querySelector('button[aria-label="Remove carol@acme.com from org"]')`)
	evalJS(t, ws, `document.querySelector('button[aria-label="Remove carol@acme.com from org"]').click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === true && document.getElementById("confirm-remove-user-email").textContent === "carol@acme.com"`)
	evalJS(t, ws, `document.querySelector("#confirm-remove-user-dialog [data-confirm-cancel]").click()`)
	waitJS(t, ws, `document.getElementById("confirm-remove-user-dialog").open === false`)
	if !srv.accounts.IsMember(ctx, aliceP.OrgID, "carol@acme.com") {
		t.Fatal("carol should remain in org after cancelling soft-nav removal dialog")
	}
}
