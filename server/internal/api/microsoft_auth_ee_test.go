//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

type fakeMicrosoftIdP struct {
	mu           sync.Mutex
	key          *rsa.PrivateKey
	kid          string
	clientID     string
	clientSecret string
	redirectURI  string
	expectChall  string
	nextIDToken  string
	jwksFetches  int
	tokenExch    int
	srv          *httptest.Server
}

func newFakeMicrosoftIdP(t *testing.T, clientID, clientSecret, redirectURI string) *fakeMicrosoftIdP {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &fakeMicrosoftIdP{
		key:          priv,
		kid:          "ms-key-1",
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURI:  redirectURI,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /discovery/v2.0/keys", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.jwksFetches++
		pub := &idp.key.PublicKey
		kid := idp.kid
		idp.mu.Unlock()

		nB64 := base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
		eB64 := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"use": "sig",
				"kid": kid,
				"n":   nB64,
				"e":   eB64,
			}},
		})
	})
	mux.HandleFunc("POST /oauth2/v2.0/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		defer idp.mu.Unlock()
		idp.tokenExch++

		if r.PostFormValue("client_id") != idp.clientID || r.PostFormValue("client_secret") != idp.clientSecret {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		if r.PostFormValue("grant_type") != "authorization_code" || r.PostFormValue("redirect_uri") != idp.redirectURI {
			http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
			return
		}
		if idp.expectChall != "" {
			gotVerifier := r.PostFormValue("code_verifier")
			if oauthPKCEChallengeS256(gotVerifier) != idp.expectChall {
				http.Error(w, `{"error":"invalid_grant","error_description":"pkce mismatch"}`, http.StatusBadRequest)
				return
			}
		}
		if r.PostFormValue("code") == "bad-code" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type": "Bearer",
			"id_token":   idp.nextIDToken,
		})
	})
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	return idp
}

func (f *fakeMicrosoftIdP) rotateKey(t *testing.T, newKid string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.key = priv
	f.kid = newKid
	f.mu.Unlock()
}

func (f *fakeMicrosoftIdP) signJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	f.mu.Lock()
	priv := f.key
	kid := f.kid
	f.mu.Unlock()
	return signRS256JWT(t, priv, "RS256", kid, claims)
}

func signRS256JWT(t *testing.T, priv *rsa.PrivateKey, alg, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, err := json.Marshal(map[string]string{
		"typ": "JWT",
		"alg": alg,
		"kid": kid,
	})
	if err != nil {
		t.Fatal(err)
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payloadBytes)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func newDualAuthServer(t *testing.T, idp *fakeMicrosoftIdP, msTenant string) (*httptest.Server, *Server) {
	t.Helper()
	srv, err := New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		AppURL:          "https://app.23step.com",
		ServeApp:        "1",
		GoogleClient:    "test-google-client.apps.googleusercontent.com",
		MicrosoftClient: "ms-client-id-123",
		MicrosoftSecret: "ms-client-secret-xyz",
		MicrosoftTenant: msTenant,
	})
	if err != nil {
		t.Fatal(err)
	}
	if idp != nil {
		srv.microsoftAuthBaseURL = idp.srv.URL + "/oauth2/v2.0/authorize"
		srv.microsoftTokenURL = idp.srv.URL + "/oauth2/v2.0/token"
		srv.microsoftJWKSURL = idp.srv.URL + "/discovery/v2.0/keys"
		srv.microsoftIssuerPrefix = idp.srv.URL
		srv.microsoftHTTPClient = idp.srv.Client()
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ts.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return ts, srv
}

func TestMicrosoftEntraIDEndToEndPKCEAndJWKS(t *testing.T) {
	const (
		contosoTID = "72f988bf-86f1-41af-91ab-2d7cd011db47"
		msClientID = "ms-client-id-123"
		msSecret   = "ms-client-secret-xyz"
	)
	idp := newFakeMicrosoftIdP(t, msClientID, msSecret, "https://app.23step.com/auth/microsoft/callback")
	ts, srv := newDualAuthServer(t, idp, "")

	// 1. With both Google and Microsoft configured, /auth/start shows the provider chooser.
	chooser := doAccept(t, ts, http.MethodGet, "/auth/start?next=%2Fapp%2Fsettings", "app.23step.com", "text/html", "")
	if chooser.code != http.StatusOK {
		t.Fatalf("dual chooser = %d loc=%q", chooser.code, chooser.header.Get("Location"))
	}
	if !strings.Contains(chooser.body, `href="/auth/google/start?next=%2Fapp%2Fsettings"`) ||
		!strings.Contains(chooser.body, `href="/auth/microsoft/start?next=%2Fapp%2Fsettings"`) ||
		!strings.Contains(chooser.body, "Continue with Microsoft") {
		t.Fatalf("chooser missing provider buttons:\n%s", chooser.body)
	}

	// Direct Google start works via /auth/google/start and /auth/start?provider=google.
	gStart := doAccept(t, ts, http.MethodGet, "/auth/google/start?next=%2Fapp%2Fsettings", "app.23step.com", "text/html", "")
	if gStart.code != http.StatusFound || !strings.HasPrefix(gStart.header.Get("Location"), "https://accounts.google.com/o/oauth2/v2/auth?") {
		t.Fatalf("google direct start = %d %q", gStart.code, gStart.header.Get("Location"))
	}
	gParam := doAccept(t, ts, http.MethodGet, "/auth/start?provider=google&next=%2Fapp%2Fsettings", "app.23step.com", "text/html", "")
	if gParam.code != http.StatusFound || !strings.HasPrefix(gParam.header.Get("Location"), "https://accounts.google.com/o/oauth2/v2/auth?") {
		t.Fatalf("google provider param = %d %q", gParam.code, gParam.header.Get("Location"))
	}

	// API / JSON clients stay 401 JSON on Microsoft routes.
	for _, p := range []string{"/auth/microsoft/start", "/auth/google/start", "/auth/microsoft/callback"} {
		res := doAccept(t, ts, http.MethodGet, p, "app.23step.com", "application/json", "")
		if res.code != http.StatusUnauthorized || res.header.Get("Location") != "" {
			t.Fatalf("JSON %s = %d %q", p, res.code, res.header.Get("Location"))
		}
	}

	// Helper to run full Microsoft Auth Code + PKCE flow for a given claim builder.
	runMSLogin := func(next string, buildClaims func(nonce string) map[string]any) hostResponse {
		t.Helper()
		startPath := "/auth/microsoft/start"
		if next != "" {
			startPath += "?next=" + url.QueryEscape(next)
		}
		start := doAccept(t, ts, http.MethodGet, startPath, "app.23step.com", "text/html", "")
		if start.code != http.StatusFound {
			t.Fatalf("ms start = %d %s", start.code, start.body)
		}
		authU, err := url.Parse(start.header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := authU.Query()
		if q.Get("client_id") != msClientID ||
			q.Get("redirect_uri") != "https://app.23step.com/auth/microsoft/callback" ||
			q.Get("response_type") != "code" ||
			q.Get("response_mode") != "query" ||
			q.Get("code_challenge_method") != "S256" ||
			q.Get("prompt") != "select_account" ||
			q.Get("client_secret") != "" {
			t.Fatalf("unexpected microsoft authorize query: %#v", q)
		}
		msCookie := findCookie(start.cookies, msOAuthCookie)
		if msCookie == nil || !msCookie.HttpOnly || !msCookie.Secure || msCookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("unexpected ms oauth cookie: %#v", msCookie)
		}
		pending, ok := openMSOAuth(srv.sessionKey(), msCookie.Value, time.Now())
		if !ok || pending.State != q.Get("state") || pending.Nonce != q.Get("nonce") || oauthPKCEChallengeS256(pending.Verifier) != q.Get("code_challenge") {
			t.Fatalf("pending ms state mismatch: %+v ok=%v", pending, ok)
		}

		idp.mu.Lock()
		idp.expectChall = q.Get("code_challenge")
		idp.mu.Unlock()
		tok := idp.signJWT(t, buildClaims(pending.Nonce))
		idp.mu.Lock()
		idp.nextIDToken = tok
		idp.mu.Unlock()

		cbPath := "/auth/microsoft/callback?code=auth-code-ok&state=" + url.QueryEscape(pending.State)
		return doCookie(t, ts, http.MethodGet, cbPath, "app.23step.com", "text/html", msCookie)
	}

	// 2. First Contoso Entra ID user (verified xms_edov=1) creates automatic @contoso.com org.
	now := time.Now().Unix()
	aliceCB := runMSLogin("/app/settings", func(nonce string) map[string]any {
		return map[string]any{
			"ver":      "2.0",
			"iss":      idp.srv.URL + "/" + contosoTID + "/v2.0",
			"aud":      msClientID,
			"tid":      contosoTID,
			"sub":      "sub-alice",
			"nonce":    nonce,
			"iat":      now,
			"nbf":      now,
			"exp":      now + 3600,
			"email":    "alice@contoso.com",
			"xms_edov": 1,
			"name":     "Alice Contoso",
		}
	})
	if aliceCB.code != http.StatusSeeOther || aliceCB.header.Get("Location") != "/app/settings" {
		t.Fatalf("alice callback = %d loc=%q body=%s", aliceCB.code, aliceCB.header.Get("Location"), aliceCB.body)
	}
	aliceSess := findCookie(aliceCB.cookies, sessionCookie)
	if aliceSess == nil || aliceSess.Value == "" {
		t.Fatal("missing step23_session after Microsoft login")
	}
	clearedMS := findCookie(aliceCB.cookies, msOAuthCookie)
	if clearedMS == nil || clearedMS.MaxAge != -1 {
		t.Fatalf("ms oauth cookie not cleared: %#v", clearedMS)
	}

	// Settings page reflects the Microsoft Entra ID verified org banner.
	settings := doCookie(t, ts, http.MethodGet, "/app/settings", "app.23step.com", "text/html", aliceSess)
	if settings.code != http.StatusOK || !strings.Contains(settings.body, "@contoso.com") || !strings.Contains(settings.body, "Microsoft Entra ID") {
		t.Fatalf("alice settings page unexpected: %d\n%s", settings.code, settings.body)
	}

	// 3. Second Contoso Entra ID coworker is held pending (disabled) while auto-enable is off.
	bobCB := runMSLogin("/app/steps", func(nonce string) map[string]any {
		return map[string]any{
			"ver":      "2.0",
			"iss":      idp.srv.URL + "/" + contosoTID + "/v2.0",
			"aud":      msClientID,
			"tid":      contosoTID,
			"sub":      "sub-bob",
			"nonce":    nonce,
			"iat":      now,
			"nbf":      now,
			"exp":      now + 3600,
			"email":    "bob@contoso.com",
			"xms_edov": true,
			"name":     "Bob Contoso",
		}
	})
	if bobCB.code != http.StatusSeeOther || bobCB.header.Get("Location") != "/app/steps" {
		t.Fatalf("bob callback = %d loc=%q", bobCB.code, bobCB.header.Get("Location"))
	}
	bobSess := findCookie(bobCB.cookies, sessionCookie)
	if bobSess == nil {
		t.Fatal("missing bob session cookie")
	}
	bobSteps := doCookie(t, ts, http.MethodGet, "/app/steps", "app.23step.com", "text/html", bobSess)
	if bobSteps.code != http.StatusForbidden || !strings.Contains(bobSteps.body, "Account not enabled for contoso.com") {
		t.Fatalf("bob disabled gate = %d\n%s", bobSteps.code, bobSteps.body)
	}

	// 4. Cross-IdP org unification: a Google Workspace user on contoso.com joins the SAME org.
	aliceP, err := srv.accounts.PrincipalForEmail(context.Background(), "alice@contoso.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(context.Background(), aliceP.OrgID, "team", "active", "cus_c", "sub_c"); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetAllOrgMembersEnabled(context.Background(), aliceP, true); err != nil {
		t.Fatal(err)
	}
	srv.googleIdentityVerify = func(_ context.Context, raw string) (verifiedIdentity, error) {
		if raw != "g-carol" {
			return verifiedIdentity{}, errors.New("bad")
		}
		return verifiedIdentity{
			Email:    "carol@contoso.com",
			Provider: tenant.ProviderGoogleHD,
			Subject:  "contoso.com",
			Domain:   "contoso.com",
		}, nil
	}
	gCarol := postGoogle(t, ts, `{"id_token":"g-carol"}`, nil)
	if gCarol.code != http.StatusOK {
		t.Fatalf("google carol = %d %s", gCarol.code, gCarol.body)
	}
	carolP, err := srv.accounts.PrincipalForEmail(context.Background(), "carol@contoso.com")
	if err != nil || carolP.OrgID != aliceP.OrgID {
		t.Fatalf("carol google org = %+v (want %s), err=%v", carolP, aliceP.OrgID, err)
	}
	settingsBoth := doCookie(t, ts, http.MethodGet, "/app/settings", "app.23step.com", "text/html", aliceSess)
	if !strings.Contains(settingsBoth.body, "Google Workspace") || !strings.Contains(settingsBoth.body, "Microsoft Entra ID") {
		t.Fatalf("expected both Google Workspace and Microsoft Entra ID in settings banner:\n%s", settingsBoth.body)
	}

	// 5. Personal Microsoft account (consumer tenant, no xms_edov) creates an isolated personal org.
	// Also test JWKS key rotation with a fresh kid after cooldown!
	srv.msJWKS.mu.Lock()
	srv.msJWKS.lastRefresh = time.Now().Add(-time.Minute)
	srv.msJWKS.mu.Unlock()
	idp.rotateKey(t, "ms-key-2")

	consumerCB := runMSLogin("/app/dashboard", func(nonce string) map[string]any {
		return map[string]any{
			"ver":                "2.0",
			"iss":                idp.srv.URL + "/" + tenant.MicrosoftConsumerTenantID + "/v2.0",
			"aud":                msClientID,
			"tid":                tenant.MicrosoftConsumerTenantID,
			"sub":                "sub-consumer",
			"nonce":              nonce,
			"iat":                now,
			"nbf":                now,
			"exp":                now + 3600,
			"preferred_username": "solo@outlook.com",
			"name":               "Solo Consumer",
		}
	})
	if consumerCB.code != http.StatusSeeOther || consumerCB.header.Get("Location") != "/app/dashboard" {
		t.Fatalf("consumer callback = %d loc=%q body=%s", consumerCB.code, consumerCB.header.Get("Location"), consumerCB.body)
	}
	soloP, err := srv.accounts.PrincipalForEmail(context.Background(), "solo@outlook.com")
	if err != nil || soloP.OrgID == aliceP.OrgID {
		t.Fatalf("consumer solo org = %+v (must differ from %s), err=%v", soloP, aliceP.OrgID, err)
	}
	soloOrg, err := srv.accounts.Org(context.Background(), soloP.OrgID)
	if err != nil || soloOrg.PrimaryDomain != "" {
		t.Fatalf("consumer org must not have PrimaryDomain: %+v err=%v", soloOrg, err)
	}
}

func TestMicrosoftEntraIDSecurityAndNOAuthDefenses(t *testing.T) {
	const (
		attackerTID = "11111111-2222-3333-4444-555555555555"
		msClientID  = "ms-client-id-123"
		msSecret    = "ms-client-secret-xyz"
	)
	idp := newFakeMicrosoftIdP(t, msClientID, msSecret, "https://app.23step.com/auth/microsoft/callback")
	ts, srv := newDualAuthServer(t, idp, "")

	startFlow := func() (*http.Cookie, msOAuthPending) {
		t.Helper()
		start := doAccept(t, ts, http.MethodGet, "/auth/microsoft/start?next=%2Fapp%2Fdashboard", "app.23step.com", "text/html", "")
		if start.code != http.StatusFound {
			t.Fatalf("start = %d", start.code)
		}
		u, _ := url.Parse(start.header.Get("Location"))
		idp.mu.Lock()
		idp.expectChall = u.Query().Get("code_challenge")
		idp.mu.Unlock()
		c := findCookie(start.cookies, msOAuthCookie)
		pending, ok := openMSOAuth(srv.sessionKey(), c.Value, time.Now())
		if !ok {
			t.Fatal("failed opening ms oauth cookie")
		}
		return c, pending
	}

	now := time.Now().Unix()
	baseClaims := func(nonce string) map[string]any {
		return map[string]any{
			"ver":      "2.0",
			"iss":      idp.srv.URL + "/" + attackerTID + "/v2.0",
			"aud":      msClientID,
			"tid":      attackerTID,
			"sub":      "sub-1",
			"nonce":    nonce,
			"iat":      now,
			"nbf":      now,
			"exp":      now + 3600,
			"email":    "victim@acme.com",
			"xms_edov": 1,
		}
	}

	cases := []struct {
		name     string
		wantCode int
		mutate   func(c map[string]any)
	}{
		{
			name:     "nOAuth xms_edov=0 rejected",
			wantCode: http.StatusForbidden,
			mutate:   func(c map[string]any) { c["xms_edov"] = 0 },
		},
		{
			name:     "nOAuth missing xms_edov rejected",
			wantCode: http.StatusForbidden,
			mutate:   func(c map[string]any) { delete(c, "xms_edov") },
		},
		{
			name:     "nOAuth string true xms_edov rejected",
			wantCode: http.StatusForbidden,
			mutate:   func(c map[string]any) { c["xms_edov"] = "true" },
		},
		{
			name:     "nOAuth fallback preferred_username without email rejected",
			wantCode: http.StatusForbidden,
			mutate: func(c map[string]any) {
				delete(c, "email")
				c["preferred_username"] = "victim@acme.com"
			},
		},
		{
			name:     "B2B guest #EXT# email rejected",
			wantCode: http.StatusForbidden,
			mutate:   func(c map[string]any) { c["email"] = "victim_acme.com#EXT#@attacker.onmicrosoft.com" },
		},
		{
			name:     "issuer mismatch (/common/v2.0) rejected",
			wantCode: http.StatusUnauthorized,
			mutate:   func(c map[string]any) { c["iss"] = idp.srv.URL + "/common/v2.0" },
		},
		{
			name:     "audience mismatch rejected",
			wantCode: http.StatusUnauthorized,
			mutate:   func(c map[string]any) { c["aud"] = "some-other-app" },
		},
		{
			name:     "nonce mismatch rejected",
			wantCode: http.StatusUnauthorized,
			mutate:   func(c map[string]any) { c["nonce"] = "wrong-nonce" },
		},
		{
			name:     "expired token rejected",
			wantCode: http.StatusUnauthorized,
			mutate:   func(c map[string]any) { c["exp"] = now - 300 },
		},
		{
			name:     "v1.0 token rejected",
			wantCode: http.StatusUnauthorized,
			mutate:   func(c map[string]any) { c["ver"] = "1.0" },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, pending := startFlow()
			claims := baseClaims(pending.Nonce)
			tc.mutate(claims)
			tok := idp.signJWT(t, claims)
			idp.mu.Lock()
			idp.nextIDToken = tok
			idp.mu.Unlock()

			res := doCookie(t, ts, http.MethodGet, "/auth/microsoft/callback?code=ok&state="+url.QueryEscape(pending.State), "app.23step.com", "text/html", c)
			if res.code != tc.wantCode {
				t.Fatalf("%s = %d, want %d\n%s", tc.name, res.code, tc.wantCode, res.body)
			}
			if findCookie(res.cookies, sessionCookie) != nil {
				t.Fatalf("%s minted session cookie!", tc.name)
			}
		})
	}

	// Wrong RSA signing key rejected.
	t.Run("wrong signing key rejected", func(t *testing.T) {
		c, pending := startFlow()
		rogueKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		tok := signRS256JWT(t, rogueKey, "RS256", "ms-key-1", baseClaims(pending.Nonce))
		idp.mu.Lock()
		idp.nextIDToken = tok
		idp.mu.Unlock()
		res := doCookie(t, ts, http.MethodGet, "/auth/microsoft/callback?code=ok&state="+url.QueryEscape(pending.State), "app.23step.com", "text/html", c)
		if res.code != http.StatusUnauthorized || findCookie(res.cookies, sessionCookie) != nil {
			t.Fatalf("rogue key = %d", res.code)
		}
	})

	// CSRF state mismatch rejected.
	t.Run("csrf state mismatch rejected", func(t *testing.T) {
		c, _ := startFlow()
		res := doCookie(t, ts, http.MethodGet, "/auth/microsoft/callback?code=ok&state=forged-state", "app.23step.com", "text/html", c)
		if res.code != http.StatusUnauthorized || findCookie(res.cookies, sessionCookie) != nil {
			t.Fatalf("forged state = %d", res.code)
		}
	})

	// IdP error does not reflect untrusted error_description (XSS / phishing guard).
	t.Run("idp error does not reflect description", func(t *testing.T) {
		c, _ := startFlow()
		res := doCookie(t, ts, http.MethodGet, "/auth/microsoft/callback?error=access_denied&error_description=%3Cscript%3Ealert(1)%3C%2Fscript%3E", "app.23step.com", "text/html", c)
		if res.code != http.StatusUnauthorized || strings.Contains(res.body, "<script>alert(1)") || strings.Contains(res.body, "alert(1)") {
			t.Fatalf("error page leaked description: %d\n%s", res.code, res.body)
		}
	})

	// Open redirect rejected in signed cookie helper.
	rawBad := signMSOAuth(srv.sessionKey(), "st", "nn", strings.Repeat("v", 43), "https://evil.example", time.Now().Add(time.Minute))
	if _, ok := openMSOAuth(srv.sessionKey(), rawBad, time.Now()); ok {
		t.Fatal("openMSOAuth accepted open redirect")
	}
}

func TestMicrosoftTenantPinningAndSingleProviderModes(t *testing.T) {
	const (
		pinnedTID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		otherTID  = "11111111-2222-3333-4444-555555555555"
	)

	// Invalid STEP23_MICROSOFT_TENANT fails closed at startup.
	if _, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		MicrosoftClient: "cid", MicrosoftSecret: "csec", MicrosoftTenant: "../evil",
	}); err == nil {
		t.Fatal("expected New to reject malformed STEP23_MICROSOFT_TENANT")
	}

	// Half-configured Microsoft (client ID without secret) stays fail-closed.
	halfSrv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com", ServeApp: "1",
		GoogleClient:    "test-google.apps.googleusercontent.com",
		MicrosoftClient: "cid-without-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = halfSrv.Close() })
	if halfSrv.hasMicrosoftAuth() {
		t.Fatal("Microsoft auth must not enable without client secret")
	}

	// Pinned tenant UUID rejects consumer and other org tenants.
	idp := newFakeMicrosoftIdP(t, "ms-client-id-123", "ms-client-secret-xyz", "https://app.23step.com/auth/microsoft/callback")
	ts, srv := newDualAuthServer(t, idp, pinnedTID)
	now := time.Now().Unix()

	start := doAccept(t, ts, http.MethodGet, "/auth/microsoft/start", "app.23step.com", "text/html", "")
	u, _ := url.Parse(start.header.Get("Location"))
	idp.mu.Lock()
	idp.expectChall = u.Query().Get("code_challenge")
	idp.mu.Unlock()
	c := findCookie(start.cookies, msOAuthCookie)
	pending, _ := openMSOAuth(srv.sessionKey(), c.Value, time.Now())

	otherTok := idp.signJWT(t, map[string]any{
		"ver": "2.0", "iss": idp.srv.URL + "/" + otherTID + "/v2.0", "aud": "ms-client-id-123",
		"tid": otherTID, "sub": "s", "nonce": pending.Nonce, "iat": now, "nbf": now, "exp": now + 3600,
		"email": "user@other.com", "xms_edov": 1,
	})
	idp.mu.Lock()
	idp.nextIDToken = otherTok
	idp.mu.Unlock()
	denied := doCookie(t, ts, http.MethodGet, "/auth/microsoft/callback?code=ok&state="+url.QueryEscape(pending.State), "app.23step.com", "text/html", c)
	if denied.code != http.StatusForbidden || findCookie(denied.cookies, sessionCookie) != nil {
		t.Fatalf("other tenant on pinned server = %d, want 403", denied.code)
	}

	// Microsoft-only deployment (no GoogleClient): / and /auth/start jump directly to Microsoft.
	msOnly, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, AppURL: "https://app.23step.com", ServeApp: "1",
		MicrosoftClient: "ms-only-client",
		MicrosoftSecret: "ms-only-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	msTS := httptest.NewServer(msOnly.Handler())
	t.Cleanup(msTS.Close)
	t.Cleanup(func() { _ = msOnly.Close() })
	msTS.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	home := doAccept(t, msTS, http.MethodGet, "/", "app.23step.com", "text/html", "")
	if home.code != http.StatusFound || home.header.Get("Location") != "/auth/microsoft/start?next=%2Fapp%2Fdashboard" {
		t.Fatalf("ms-only / = %d loc=%q", home.code, home.header.Get("Location"))
	}
	msStart := doAccept(t, msTS, http.MethodGet, "/auth/start?next=%2Fapp%2Fsteps", "app.23step.com", "text/html", "")
	if msStart.code != http.StatusFound || !strings.HasPrefix(msStart.header.Get("Location"), "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?") {
		t.Fatalf("ms-only /auth/start = %d loc=%q", msStart.code, msStart.header.Get("Location"))
	}
	tokPage := doAccept(t, msTS, http.MethodGet, "/auth/token", "app.23step.com", "text/html", "")
	if tokPage.code != http.StatusOK || !strings.Contains(tokPage.body, "Continue with Microsoft") || strings.Contains(tokPage.body, "Continue with Google") {
		t.Fatalf("ms-only /auth/token unexpected: %d\n%s", tokPage.code, tokPage.body)
	}
}

func TestDualProviderRootShowsChooserWithoutAutoGoogleRedirect(t *testing.T) {
	idp := newFakeMicrosoftIdP(t, "ms-client-id-123", "ms-client-secret-xyz", "https://app.23step.com/auth/microsoft/callback")
	ts, srv := newDualAuthServer(t, idp, "")

	// 1. GET / on a dual-provider app host renders the Google + Microsoft chooser
	// directly with #working hidden and no automatic redirect to Google.
	home := doAccept(t, ts, http.MethodGet, "/?next=%2Fapp%2Fsettings", "app.23step.com", "text/html", "")
	if home.code != http.StatusOK || home.header.Get("Location") != "" {
		t.Fatalf("dual / = %d loc=%q", home.code, home.header.Get("Location"))
	}
	for _, want := range []string{
		`<section class="card" id="chooser">`,
		`<section class="card" id="working" hidden>`,
		`href="/auth/google/start?next=%2Fapp%2Fsettings"`,
		`href="/auth/microsoft/start?next=%2Fapp%2Fsettings"`,
		`Continue with Google`,
		`Continue with Microsoft`,
		`id="retry" href="/auth/google/start?next=%2Fapp%2Fsettings"`,
		`if (chooser) { return; }`,
	} {
		if !strings.Contains(home.body, want) {
			t.Fatalf("dual / missing %q:\n%s", want, home.body)
		}
	}
	if strings.Contains(home.body, `retry.href = "/auth/start`) {
		t.Fatalf("dual / clobbers #retry href back to /auth/start:\n%s", home.body)
	}

	// 2. Navigating to /app/dashboard redirects to /auth/start, which serves the chooser
	// (200 OK) rather than auto-redirecting straight to accounts.google.com.
	dash := doAccept(t, ts, http.MethodGet, "/app/dashboard", "app.23step.com", "text/html", "")
	if dash.code != http.StatusFound || dash.header.Get("Location") != "/auth/start?next=%2Fapp%2Fdashboard" {
		t.Fatalf("dual /app/dashboard = %d loc=%q", dash.code, dash.header.Get("Location"))
	}
	start := doAccept(t, ts, http.MethodGet, dash.header.Get("Location"), "app.23step.com", "text/html", "")
	if start.code != http.StatusOK || start.header.Get("Location") != "" {
		t.Fatalf("dual /auth/start = %d loc=%q", start.code, start.header.Get("Location"))
	}
	if !strings.Contains(start.body, `href="/auth/google/start?next=%2Fapp%2Fdashboard"`) ||
		!strings.Contains(start.body, `href="/auth/microsoft/start?next=%2Fapp%2Fdashboard"`) {
		t.Fatalf("dual /auth/start missing provider links:\n%s", start.body)
	}

	// 3. Token-session user hitting /app/account sees dual-provider copy and both buttons.
	p, err := srv.accounts.PrincipalForEmail(context.Background(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	_, keyInfo, err := srv.accounts.CreateKey(context.Background(), p, "ui-key", []string{tenant.ScopeUI})
	if err != nil {
		t.Fatal(err)
	}
	tokCookie := &http.Cookie{
		Name:  tokenSessionCookie,
		Value: signTokenSession(srv.sessionKey(), keyInfo.ID, time.Now().Add(time.Hour)),
	}
	acct := doCookie(t, ts, http.MethodGet, "/app/account", "app.23step.com", "text/html", tokCookie)
	if acct.code != http.StatusForbidden {
		t.Fatalf("token /app/account = %d", acct.code)
	}
	if !strings.Contains(acct.body, "Google or Microsoft sign-in is required to manage account and API keys") ||
		!strings.Contains(acct.body, `href="/auth/microsoft/start?next=%2Fapp%2Faccount"`) {
		t.Fatalf("token /app/account missing dual-provider gate:\n%s", acct.body)
	}
}

func TestDualProviderChooserInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)

	const (
		contosoTID = "72f988bf-86f1-41af-91ab-2d7cd011db47"
		msClientID = "ms-client-id-123"
		msSecret   = "ms-client-secret-xyz"
	)

	var srv *Server
	var appTS *httptest.Server
	var idp *fakeMicrosoftIdP

	// Stand up a fake IdP whose /oauth2/v2.0/authorize endpoint validates the
	// authorize request, mints a signed RS256 ID token with matching nonce, and
	// redirects the browser right back to /auth/microsoft/callback.
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp = &fakeMicrosoftIdP{
		key:          priv,
		kid:          "ms-chrome-key-1",
		clientID:     msClientID,
		clientSecret: msSecret,
	}
	idpMux := http.NewServeMux()
	idpMux.HandleFunc("GET /discovery/v2.0/keys", func(w http.ResponseWriter, r *http.Request) {
		pub := &idp.key.PublicKey
		nB64 := base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
		eB64 := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA", "use": "sig", "kid": idp.kid, "n": nB64, "e": eB64,
			}},
		})
	})
	idpMux.HandleFunc("GET /oauth2/v2.0/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		now := time.Now().Unix()
		tok := idp.signJWT(t, map[string]any{
			"ver":      "2.0",
			"iss":      idp.srv.URL + "/" + contosoTID + "/v2.0",
			"aud":      msClientID,
			"tid":      contosoTID,
			"sub":      "sub-chrome-ms",
			"nonce":    q.Get("nonce"),
			"iat":      now,
			"nbf":      now,
			"exp":      now + 3600,
			"email":    "msuser@contoso.com",
			"xms_edov": 1,
			"name":     "Microsoft User",
		})
		idp.mu.Lock()
		idp.expectChall = q.Get("code_challenge")
		idp.nextIDToken = tok
		idp.mu.Unlock()
		cb := q.Get("redirect_uri") + "?code=chrome-auth-code&state=" + url.QueryEscape(q.Get("state"))
		http.Redirect(w, r, cb, http.StatusFound)
	})
	idpMux.HandleFunc("POST /oauth2/v2.0/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		defer idp.mu.Unlock()
		if oauthPKCEChallengeS256(r.PostFormValue("code_verifier")) != idp.expectChall {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type": "Bearer",
			"id_token":   idp.nextIDToken,
		})
	})
	idp.srv = httptest.NewServer(idpMux)
	t.Cleanup(idp.srv.Close)

	srv, err = New(Config{
		Token:           testToken,
		MediaKey:        testMediaKey,
		Storage:         "local",
		LocalDir:        t.TempDir(),
		OwnerEmail:      testOwner,
		ServeApp:        "1",
		GoogleClient:    "test-google-client.apps.googleusercontent.com",
		MicrosoftClient: msClientID,
		MicrosoftSecret: msSecret,
	})
	if err != nil {
		t.Fatal(err)
	}
	appTS = httptest.NewServer(srv.Handler())
	t.Cleanup(appTS.Close)
	t.Cleanup(func() { _ = srv.Close() })
	srv.appURL = appTS.URL
	srv.microsoftAuthBaseURL = idp.srv.URL + "/oauth2/v2.0/authorize"
	srv.microsoftTokenURL = idp.srv.URL + "/oauth2/v2.0/token"
	srv.microsoftJWKSURL = idp.srv.URL + "/discovery/v2.0/keys"
	srv.microsoftIssuerPrefix = idp.srv.URL
	srv.microsoftHTTPClient = idp.srv.Client()

	_, wsURL, _ := launchChrome(t)

	// 1. Visiting "/" directly must stay on the app host and visibly show both Google and Microsoft buttons.
	evalJS(t, wsURL, `location.href = `+jsonQuote(appTS.URL+"/"))
	waitJS(t, wsURL, `document.readyState === "complete" && Boolean(document.querySelector("#chooser .btn-google")) && Boolean(document.querySelector("#chooser .btn-microsoft"))`)
	time.Sleep(1100 * time.Millisecond)
	rootCheck := evalJS(t, wsURL, `(function(){
		if (location.pathname !== "/") return "redirected:" + location.href;
		var chooser = document.getElementById("chooser");
		var working = document.getElementById("working");
		if (!chooser || chooser.hidden) return "chooser-hidden";
		if (!working || !working.hidden) return "working-visible";
		var g = chooser.querySelector(".btn-google");
		var m = chooser.querySelector(".btn-microsoft");
		if (!g || g.getAttribute("href") !== "/auth/google/start?next=%2Fapp%2Fdashboard") return "bad-google-href:" + (g && g.getAttribute("href"));
		if (!m || m.getAttribute("href") !== "/auth/microsoft/start?next=%2Fapp%2Fdashboard") return "bad-ms-href:" + (m && m.getAttribute("href"));
		var gr = g.getBoundingClientRect();
		var mr = m.getBoundingClientRect();
		if (gr.width < 100 || gr.height < 36 || mr.width < 100 || mr.height < 36) return "btn-collapsed";
		return "ok";
	})()`)
	if rootCheck != "ok" {
		t.Fatalf("dual / Chrome check = %q", rootCheck)
	}

	// 2. Navigating from Google back to "/?next=...#error=access_denied" must show #err
	// with #retry still pointing to /auth/google/start (not clobbered to /auth/start).
	evalJS(t, wsURL, `location.href = `+jsonQuote(appTS.URL+"/?next=%2Fapp%2Fsettings#error=access_denied"))
	waitJS(t, wsURL, `document.readyState === "complete" && Boolean(document.getElementById("err")) && !document.getElementById("err").hidden`)
	errCheck := evalJS(t, wsURL, `(function(){
		var r = document.getElementById("retry");
		var m = document.querySelector("#err .btn-microsoft");
		if (!r || r.getAttribute("href") !== "/auth/google/start?next=%2Fapp%2Fsettings") return "bad-retry:" + (r && r.getAttribute("href"));
		if (!m || m.getAttribute("href") !== "/auth/microsoft/start?next=%2Fapp%2Fsettings") return "bad-ms:" + (m && m.getAttribute("href"));
		return "ok";
	})()`)
	if errCheck != "ok" {
		t.Fatalf("dual /#error Chrome check = %q", errCheck)
	}

	// 3. Visiting "/app/dashboard" redirects to "/auth/start?next=%2Fapp%2Fdashboard" chooser (not Google),
	// and clicking "Continue with Microsoft" completes PKCE login into "/app/dashboard".
	evalJS(t, wsURL, `location.href = `+jsonQuote(appTS.URL+"/app/dashboard"))
	waitJS(t, wsURL, `document.readyState === "complete" && location.pathname === "/auth/start" && Boolean(document.querySelector(".btn-google")) && Boolean(document.querySelector(".btn-microsoft"))`)
	time.Sleep(1100 * time.Millisecond)
	evalJS(t, wsURL, `document.querySelector(".btn-microsoft").click(); true`)
	waitJS(t, wsURL, `document.readyState === "complete" && location.pathname === "/app/dashboard" && Boolean(document.querySelector(".avatar-btn"))`)
	time.Sleep(1100 * time.Millisecond)
}
