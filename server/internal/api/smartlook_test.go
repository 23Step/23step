package api

import (
	"crypto/sha256"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSmartlookOnViewerHTML(t *testing.T) {
	ts := newTestServer(t)
	runID, shareID := seedStep(t, ts)

	player := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", testOwner)
	playerHTML := readBody(t, player)
	if player.StatusCode != http.StatusOK {
		t.Fatalf("player %d", player.StatusCode)
	}
	assertSmartlookPage(t, playerHTML, player.Header.Get("Content-Security-Policy"))
	assertSmartlookIdentified(t, "player", playerHTML, testOwner)
	if strings.Contains(playerHTML, `data-sl="mask"`) || strings.Contains(playerHTML, `data-sl="exclude"`) {
		t.Fatal("player should not apply data-sl PII masking/exclusion")
	}
	for _, removed := range []string{`data-tool="text"`, `id="notetext"`, `id="textnote"`} {
		if strings.Contains(playerHTML, removed) {
			t.Fatalf("player should not include removed text drawing control %s", removed)
		}
	}
	if strings.Contains(playerHTML, "__SMARTLOOK__") {
		t.Fatal("player left the smartlook placeholder")
	}

	js := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID+".json", "", testOwner)
	jsBody := readBody(t, js)
	if strings.Contains(jsBody, "smartlook") || strings.Contains(js.Header.Get("Content-Type"), "text/html") {
		t.Fatal("json document should not include the recorder")
	}

	gate := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", "")
	gateHTMLBody := readBody(t, gate)
	if gate.StatusCode != http.StatusUnauthorized {
		t.Fatalf("gate %d", gate.StatusCode)
	}
	assertSmartlookPage(t, gateHTMLBody, gate.Header.Get("Content-Security-Policy"))
	if strings.Contains(gateHTMLBody, `data-sl-email=`) {
		t.Fatal("signed-out gate should not emit data-sl-email")
	}
	if strings.Contains(gateHTMLBody, `id="api-token"`) || strings.Contains(gateHTMLBody, `/auth/token`) {
		t.Fatal("gate should not emit removed API token sign-in form")
	}

	view := authed(t, ts, http.MethodGet, "/runs/"+runID+"/view", "")
	viewHTML := readBody(t, view)
	if view.StatusCode != http.StatusOK {
		t.Fatalf("view %d", view.StatusCode)
	}
	assertSmartlookPage(t, viewHTML, view.Header.Get("Content-Security-Policy"))
	if strings.Contains(viewHTML, `data-sl="exclude"`) || strings.Contains(viewHTML, `data-sl="mask"`) {
		t.Fatal("run view should not apply data-sl PII masking/exclusion")
	}
	if !strings.Contains(viewHTML, "url http://127.0.0.1/a") || !strings.Contains(viewHTML, "Alpha") {
		t.Fatal("run view missing expected frame metadata")
	}
	if strings.Contains(view.Header.Get("Content-Security-Policy"), "accounts.google.com") {
		t.Fatal("run view CSP picked up the step sign-in origins")
	}

	signIn := sessionReq(t, http.MethodGet, ts.URL+"/app", "", "")
	signInHTML := readBody(t, signIn)
	if signIn.StatusCode != http.StatusOK || !strings.Contains(signInHTML, "Sign in to open 23step") {
		t.Fatalf("app sign-in %d", signIn.StatusCode)
	}
	assertSmartlookPage(t, signInHTML, signIn.Header.Get("Content-Security-Policy"))
	if strings.Contains(signInHTML, `data-sl-email=`) {
		t.Fatal("signed-out app sign-in should not emit data-sl-email")
	}

	account := sessionReq(t, http.MethodGet, ts.URL+"/app/account", "", testOwner)
	accountHTML := readBody(t, account)
	if account.StatusCode != http.StatusOK {
		t.Fatalf("account %d %s", account.StatusCode, accountHTML)
	}
	assertSmartlookPage(t, accountHTML, account.Header.Get("Content-Security-Policy"))
	assertSmartlookIdentified(t, "account", accountHTML, testOwner)
	if strings.Contains(accountHTML, `data-sl="mask"`) || strings.Contains(accountHTML, `data-sl="exclude"`) {
		t.Fatal("account page should not apply data-sl PII masking")
	}
	if !strings.Contains(accountHTML, `<ul class="account-keys-ul">`) || !strings.Contains(accountHTML, `<p class="account-hero-meta">`) {
		t.Fatal("account page missing semantic layout classes")
	}

	bill := sessionReq(t, http.MethodGet, ts.URL+"/app/billing", "", testOwner)
	billHTML := readBody(t, bill)
	if bill.StatusCode != http.StatusOK {
		t.Fatalf("billing %d %s", bill.StatusCode, billHTML)
	}
	assertSmartlookPage(t, billHTML, bill.Header.Get("Content-Security-Policy"))
	assertSmartlookIdentified(t, "billing", billHTML, testOwner)
	if strings.Contains(billHTML, `data-sl="mask"`) || strings.Contains(billHTML, `data-sl="exclude"`) {
		t.Fatal("billing page should not apply data-sl PII masking")
	}

	steps := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	stepsHTML := readBody(t, steps)
	if steps.StatusCode != http.StatusOK {
		t.Fatalf("steps %d %s", steps.StatusCode, stepsHTML)
	}
	assertSmartlookPage(t, stepsHTML, steps.Header.Get("Content-Security-Policy"))
	assertSmartlookIdentified(t, "steps", stepsHTML, testOwner)
	if !strings.Contains(stepsHTML, `name="author"`) || !strings.Contains(stepsHTML, `name="q"`) {
		t.Fatal("steps page missing filter inputs")
	}
	if strings.Contains(stepsHTML, `data-sl="mask"`) || strings.Contains(stepsHTML, `data-sl="exclude"`) {
		t.Fatal("steps page should not apply data-sl PII masking/exclusion")
	}
	if !strings.Contains(steps.Header.Get("Content-Security-Policy"), "form-action 'self'") {
		t.Fatal("steps CSP dropped form-action")
	}

	navJS := assetText(t, "nav.js")
	if !strings.Contains(navJS, `window.smartlook("identify", email, props)`) || !strings.Contains(navJS, `data-sl-email`) {
		t.Fatal("nav.js missing Smartlook email identification wiring")
	}
}

func TestSmartlookIdentifyProfileAndSecretMasking(t *testing.T) {
	ts := newTestServer(t)

	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	namedCookie := &http.Cookie{
		Name:  sessionCookie,
		Value: signSessionProfile(sum[:], testOwner, "", "Ada Lovelace", time.Now().Add(time.Hour)),
	}

	for _, p := range []string{"/app/dashboard", "/app/settings", "/app/sessions", "/app/marketplace", "/app/account"} {
		req, err := http.NewRequest(http.MethodGet, ts.URL+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		req.AddCookie(namedCookie)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s %d %s", p, res.StatusCode, body)
		}
		assertSmartlookPage(t, body, res.Header.Get("Content-Security-Policy"))
		assertSmartlookIdentified(t, p, body, testOwner)
		if !strings.Contains(body, `data-sl-name="Ada Lovelace"`) {
			t.Fatalf("%s missing Smartlook display name attribute", p)
		}
		if strings.Contains(body, `data-sl="mask"`) || strings.Contains(body, `data-sl="exclude"`) {
			t.Fatalf("%s should not apply data-sl PII masking/exclusion", p)
		}
	}

	// Creating an API key should keep secret token reveal fields masked while
	// leaving the non-secret summary unmasked and identifying the user.
	form := url.Values{"name": {"ci-bot"}, "scopes": {"runs:read"}}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/app/keys", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Origin", ts.URL)
	req.AddCookie(namedCookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	revealHTML := readBody(t, res)
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		t.Fatalf("create key %d %s", res.StatusCode, revealHTML)
	}
	assertSmartlookPage(t, revealHTML, res.Header.Get("Content-Security-Policy"))
	assertSmartlookIdentified(t, "key-reveal", revealHTML, testOwner)
	if !strings.Contains(revealHTML, `id="api-key-token"`) || !strings.Contains(revealHTML, `id="api-key-save-cmd"`) {
		t.Fatal("key reveal missing secret token inputs")
	}
	if strings.Count(revealHTML, `data-sl="mask"`) != 2 {
		t.Fatalf("expected exactly 2 secret data-sl=\"mask\" inputs on key reveal, got %d", strings.Count(revealHTML, `data-sl="mask"`))
	}
}

func assertSmartlookIdentified(t *testing.T, name, html, email string) {
	t.Helper()
	want := `data-sl-email="` + email + `"`
	if !strings.Contains(html, want) {
		t.Fatalf("%s missing Smartlook email attribute %s", name, want)
	}
}

func assertSmartlookPage(t *testing.T, html, csp string) {
	t.Helper()
	headEnd := strings.Index(html, "</head>")
	snippetAt := strings.Index(html, smartlookSnippet)
	if snippetAt < 0 || headEnd < 0 || snippetAt > headEnd {
		t.Fatal("smartlook snippet missing from head")
	}
	if strings.Count(html, smartlookSnippet) != 1 {
		t.Fatalf("snippet count %d", strings.Count(html, smartlookSnippet))
	}
	for _, want := range []string{
		`record: { forms: true, emails: true, numbers: true, ips: true }`,
		`smartlook('record', { forms: true, emails: true, numbers: true, ips: true });`,
	} {
		if !strings.Contains(smartlookSnippet, want) {
			t.Fatalf("smartlook snippet missing PII filter disable config %q", want)
		}
	}
	for _, host := range []string{
		"https://web-sdk.smartlook.com",
		"https://manager.eu.smartlook.cloud",
		"https://web-writer.eu.smartlook.cloud",
		"https://*.eu.smartlook.cloud",
		"https://assets-proxy.smartlook.cloud",
	} {
		if !strings.Contains(csp, host) {
			t.Fatalf("CSP %q missing %s", csp, host)
		}
	}
	if !strings.Contains(csp, "script-src") || !strings.Contains(csp, "connect-src") {
		t.Fatalf("CSP %q", csp)
	}
}
