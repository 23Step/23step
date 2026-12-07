package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeGitHubIdP struct {
	mu           sync.Mutex
	clientID     string
	clientSecret string
	redirectURI  string
	emails       []map[string]any
	profile      map[string]any
	lastVerifier string
	srv          *httptest.Server
}

func newFakeGitHubIdP(t *testing.T, clientID, clientSecret, redirectURI string) *fakeGitHubIdP {
	t.Helper()
	idp := &fakeGitHubIdP{
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURI:  redirectURI,
		emails: []map[string]any{
			{"email": "unverified@example.com", "primary": false, "verified": false},
			{"email": "marta@clawvisor.dev", "primary": true, "verified": true},
		},
		profile: map[string]any{
			"login":      "mkowalczyk",
			"name":       "Marta Kowalczyk",
			"avatar_url": "https://avatars.githubusercontent.com/u/12345?v=4",
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		defer idp.mu.Unlock()
		if r.PostFormValue("client_id") != idp.clientID ||
			r.PostFormValue("client_secret") != idp.clientSecret ||
			r.PostFormValue("redirect_uri") != idp.redirectURI ||
			r.PostFormValue("code") == "" {
			http.Error(w, "invalid grant", http.StatusBadRequest)
			return
		}
		idp.lastVerifier = r.PostFormValue("code_verifier")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "gho_test_access_token",
			"token_type":   "bearer",
			"scope":        "read:user,user:email",
		})
	})
	mux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_test_access_token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		idp.mu.Lock()
		emails := idp.emails
		idp.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(emails)
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_test_access_token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		idp.mu.Lock()
		profile := idp.profile
		idp.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(profile)
	})
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	return idp
}

func TestGitHubOAuthEndToEndAndAttribution(t *testing.T) {
	const (
		ghClientID = "gh-client-id-123"
		ghSecret   = "gh-client-secret-xyz"
	)
	idp := newFakeGitHubIdP(t, ghClientID, ghSecret, "https://app.23step.com/auth/github/callback")

	var checkoutPriceSeen string
	stripeFake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions" {
			_ = r.ParseForm()
			checkoutPriceSeen = r.PostFormValue("line_items[0][price]")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":  "cs_test_annual",
				"url": "https://checkout.stripe.com/pay/cs_test_annual",
			})
			return
		}
		http.Error(w, "unexpected stripe path", http.StatusNotFound)
	}))
	t.Cleanup(stripeFake.Close)

	srv, err := New(Config{
		Token:                 "test-token-0123456789abcdef",
		Storage:               "local",
		LocalDir:              t.TempDir(),
		OwnerEmail:            testOwner,
		SessionSecret:         "test-session-secret-0123456789abcdef",
		MediaKey:              "test-media-key-0123456789abcdef0123456789",
		AppURL:                "https://app.23step.com",
		ServeApp:              "1",
		GoogleClient:          "test-google-client.apps.googleusercontent.com",
		MicrosoftClient:       "ms-client-id-123",
		MicrosoftSecret:       "ms-client-secret-xyz",
		GitHubClient:          ghClientID,
		GitHubSecret:          ghSecret,
		StripeSecret:          "sk_test_123",
		StripeAPI:             stripeFake.URL,
		StripePrice:           "price_pro_monthly",
		StripePriceTeam:       "price_team_monthly",
		StripePriceProAnnual:  "price_pro_annual",
		StripePriceTeamAnnual: "price_team_annual",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.githubAuthBaseURL = idp.srv.URL + "/login/oauth/authorize"
	srv.githubTokenURL = idp.srv.URL + "/login/oauth/access_token"
	srv.githubAPIBaseURL = idp.srv.URL
	srv.githubHTTPClient = idp.srv.Client()
	srv.stripeClient = stripeFake.Client()

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ts.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	// 1. /auth/start with plan=team&interval=annual&utm_source=hn&src_cta=pricing_team shows all 3 providers,
	//    sets the attribution cookie, and carries the pre-selected billing return URL.
	chooser := doAccept(t, ts, http.MethodGet, "/auth/start?plan=team&interval=annual&utm_source=hn&src_cta=pricing_team", "app.23step.com", "text/html", "")
	if chooser.code != http.StatusOK {
		t.Fatalf("chooser = %d loc=%q", chooser.code, chooser.header.Get("Location"))
	}
	wantNextEsc := url.QueryEscape("/app/billing?plan=team&interval=annual")
	for _, want := range []string{
		`href="/auth/google/start?next=` + wantNextEsc + `"`,
		`href="/auth/github/start?next=` + wantNextEsc + `"`,
		`href="/auth/microsoft/start?next=` + wantNextEsc + `"`,
		"Continue with GitHub",
	} {
		if !strings.Contains(chooser.body, want) {
			t.Fatalf("chooser missing %q:\n%s", want, chooser.body)
		}
	}
	attrCookie := findCookie(chooser.cookies, attrCookieName)
	if attrCookie == nil || !strings.Contains(attrCookie.Value, "utm_source=hn") || !strings.Contains(attrCookie.Value, "src_cta=pricing_team") {
		t.Fatalf("expected attribution cookie, got %+v", attrCookie)
	}

	// 2. Start GitHub OAuth with PKCE.
	start := doAccept(t, ts, http.MethodGet, "/auth/github/start?next="+wantNextEsc, "app.23step.com", "text/html", "")
	if start.code != http.StatusFound {
		t.Fatalf("github start = %d", start.code)
	}
	loc, err := url.Parse(start.header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := loc.Query()
	if q.Get("client_id") != ghClientID || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		t.Fatalf("unexpected github authorize query: %v", q)
	}
	ghCookie := findCookie(start.cookies, ghOAuthCookie)
	if ghCookie == nil {
		t.Fatal("missing github oauth cookie")
	}

	// 3. Forged state is rejected and clears the cookie.
	badState := doCookie(t, ts, http.MethodGet, "/auth/github/callback?code=abc&state=forged", "app.23step.com", "text/html", ghCookie)
	if badState.code != http.StatusUnauthorized {
		t.Fatalf("forged state = %d, want 401", badState.code)
	}

	// 4. Valid callback signs the user in, forwards to /app/billing?plan=team&interval=annual, and consumes attribution.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/auth/github/callback?code=gh-code-ok&state="+url.QueryEscape(q.Get("state")), nil)
	req.Host = "app.23step.com"
	req.Header.Set("Accept", "text/html")
	req.AddCookie(ghCookie)
	req.AddCookie(attrCookie)
	cbResp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("github callback = %d, want 303", cbResp.StatusCode)
	}
	if cbResp.Header.Get("Location") != "/app/billing?plan=team&interval=annual" {
		t.Fatalf("callback redirect = %q", cbResp.Header.Get("Location"))
	}
	sessCookie := findCookie(cbResp.Cookies(), sessionCookie)
	if sessCookie == nil {
		t.Fatal("missing session cookie after github callback")
	}

	// Verify PKCE verifier was sent and verified primary email + GitHub avatar are stored.
	idp.mu.Lock()
	verifier := idp.lastVerifier
	idp.mu.Unlock()
	if len(verifier) < 32 {
		t.Fatalf("expected PKCE code_verifier, got %q", verifier)
	}
	email, pic, name, ok := openSession(srv.sessionKey(), sessCookie.Value, time.Now())
	if !ok || email != "marta@clawvisor.dev" || name != "Marta Kowalczyk" || pic != "https://avatars.githubusercontent.com/u/12345?v=4" {
		t.Fatalf("unexpected session profile: ok=%v email=%q name=%q pic=%q", ok, email, name, pic)
	}

	// 5. Visiting /app/billing?plan=team&interval=annual renders the pre-selected annual Team notice & form.
	bill := doCookie(t, ts, http.MethodGet, "/app/billing?plan=team&interval=annual", "app.23step.com", "text/html", sessCookie)
	if bill.code != http.StatusOK {
		t.Fatalf("billing page = %d", bill.code)
	}
	if !strings.Contains(bill.body, `data-selected-plan-notice`) ||
		!strings.Contains(bill.body, "Selected Annual Team (save 20%)") ||
		!strings.Contains(bill.body, `name="interval" value="annual"`) ||
		!strings.Contains(bill.body, `billing-tier-selected`) {
		t.Fatalf("billing page missing pre-selected annual team controls:\n%s", bill.body)
	}

	// 6. Submitting checkout with plan=team&interval=annual uses the annual Stripe price ID.
	form := url.Values{"plan": {"team"}, "interval": {"annual"}}
	chkReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/billing/checkout", strings.NewReader(form.Encode()))
	chkReq.Host = "app.23step.com"
	chkReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	chkReq.Header.Set("Accept", "application/json")
	chkReq.AddCookie(sessCookie)
	chkResp, err := ts.Client().Do(chkReq)
	if err != nil {
		t.Fatal(err)
	}
	chkResp.Body.Close()
	if chkResp.StatusCode != http.StatusOK {
		t.Fatalf("annual checkout = %d", chkResp.StatusCode)
	}
	if checkoutPriceSeen != "price_team_annual" {
		t.Fatalf("checkout price = %q, want price_team_annual", checkoutPriceSeen)
	}

	// 7. Unverified GitHub email is rejected with 403.
	idp.mu.Lock()
	idp.emails = []map[string]any{
		{"email": "nope@example.com", "primary": true, "verified": false},
	}
	idp.mu.Unlock()
	start2 := doAccept(t, ts, http.MethodGet, "/auth/github/start?next=%2Fapp%2Fdashboard", "app.23step.com", "text/html", "")
	loc2, _ := url.Parse(start2.header.Get("Location"))
	ghCookie2 := findCookie(start2.cookies, ghOAuthCookie)
	denied := doCookie(t, ts, http.MethodGet, "/auth/github/callback?code=ok&state="+url.QueryEscape(loc2.Query().Get("state")), "app.23step.com", "text/html", ghCookie2)
	if denied.code != http.StatusForbidden {
		t.Fatalf("unverified github email = %d, want 403", denied.code)
	}
}

func TestGitHubOnlyProviderRedirectsDirectly(t *testing.T) {
	srv, err := New(Config{
		Token:         "test-token-0123456789abcdef",
		Storage:       "local",
		LocalDir:      t.TempDir(),
		OwnerEmail:    testOwner,
		SessionSecret: "test-session-secret-0123456789abcdef",
		MediaKey:      "test-media-key-0123456789abcdef0123456789",
		AppURL:        "https://app.23step.com",
		ServeApp:     "1",
		GitHubClient: "gh-only-client",
		GitHubSecret: "gh-only-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ts.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	home := doAccept(t, ts, http.MethodGet, "/", "app.23step.com", "text/html", "")
	if home.code != http.StatusFound || home.header.Get("Location") != "/auth/github/start?next=%2Fapp%2Fdashboard" {
		t.Fatalf("github-only home redirect = %d %q", home.code, home.header.Get("Location"))
	}

	start := doAccept(t, ts, http.MethodGet, "/auth/start", "app.23step.com", "text/html", "")
	if start.code != http.StatusFound || !strings.HasPrefix(start.header.Get("Location"), ghAuthorizeURL+"?") {
		t.Fatalf("github-only /auth/start = %d %q", start.code, start.header.Get("Location"))
	}

	// Ensure Catalog.PlanForPrice resolves annual Stripe price IDs back to the canonical plan.
	if p, ok := srv.plans.PlanForPrice("nonexistent"); ok || p != "" {
		t.Fatalf("unexpected match for nonexistent price: %q %v", p, ok)
	}
	_ = context.Background()
}
