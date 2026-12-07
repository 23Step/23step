//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)


func TestSelfHostAuthProxyFailClosedAndTrustedCIDR(t *testing.T) {
	// Fail closed when header is set without trusted CIDRs.
	if _, err := New(Config{
		Storage:         "local",
		LocalDir:        t.TempDir(),
		MediaKey:        "0123456789abcdef0123456789abcdef",
		AuthProxyHeader: "X-Auth-Request-Email",
	}); err == nil {
		t.Fatalf("expected error when STEP23_AUTH_PROXY_TRUSTED_CIDRS is empty")
	}

	srv, err := New(Config{
		Storage:               "local",
		LocalDir:              t.TempDir(),
		MediaKey:              "0123456789abcdef0123456789abcdef",
		ServeApp:              "1",
		Edition:               "enterprise",
		AuthProxyHeader:       "X-Auth-Request-Email",
		AuthProxyNameHeader:   "X-Auth-Request-Name",
		AuthProxyTrustedCIDRs: "10.0.0.0/8,127.0.0.1/32",
	})
	if err != nil {
		t.Fatalf("New auth proxy server: %v", err)
	}
	defer srv.Close()

	// Untrusted client IP cannot spoof the header.
	req := httptest.NewRequest(http.MethodGet, "http://app.local/auth/me", nil)
	req.RemoteAddr = "203.0.113.42:54321"
	req.Header.Set("X-Auth-Request-Email", "spoof@corp.internal")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "spoof@corp.internal") {
		t.Fatalf("untrusted IP spoofed auth proxy header: %s", rec.Body.String())
	}

	// Trusted proxy IP authenticates and auto-provisions member in SeedOrgID.
	req = httptest.NewRequest(http.MethodGet, "http://app.local/auth/me", nil)
	req.RemoteAddr = "10.20.30.40:44321"
	req.Header.Set("X-Auth-Request-Email", "alice@corp.internal")
	req.Header.Set("X-Auth-Request-Name", "Alice Engineer")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "alice@corp.internal") {
		t.Fatalf("trusted proxy /auth/me = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSelfHostGenericOIDCRS256AndES256(t *testing.T) {
	for _, alg := range []string{"RS256", "ES256"} {
		t.Run(alg, func(t *testing.T) {
			var (
				rsaPriv *rsa.PrivateKey
				ecPriv  *ecdsa.PrivateKey
				jwk     map[string]any
				err     error
			)
			if alg == "RS256" {
				rsaPriv, err = rsa.GenerateKey(rand.Reader, 2048)
				if err != nil {
					t.Fatal(err)
				}
				jwk = map[string]any{
					"kty": "RSA",
					"kid": "k1",
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(rsaPriv.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaPriv.E)).Bytes()),
				}
			} else {
				ecPriv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
				if err != nil {
					t.Fatal(err)
				}
				xb := make([]byte, 32)
				yb := make([]byte, 32)
				ecPriv.X.FillBytes(xb)
				ecPriv.Y.FillBytes(yb)
				jwk = map[string]any{
					"kty": "EC",
					"kid": "k1",
					"use": "sig",
					"alg": "ES256",
					"crv": "P-256",
					"x":   base64.RawURLEncoding.EncodeToString(xb),
					"y":   base64.RawURLEncoding.EncodeToString(yb),
				}
			}

			var lastNonce string
			var idp *httptest.Server
			idp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"issuer":                 idp.URL,
						"authorization_endpoint": idp.URL + "/authorize",
						"token_endpoint":         idp.URL + "/token",
						"jwks_uri":               idp.URL + "/jwks",
					})
				case "/jwks":
					_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{jwk}})
				case "/token":
					if err := r.ParseForm(); err != nil {
						http.Error(w, "bad form", 400)
						return
					}
					hdr, _ := json.Marshal(map[string]any{"alg": alg, "typ": "JWT", "kid": "k1"})
					verified := true
					claims, _ := json.Marshal(map[string]any{
						"iss":            idp.URL,
						"sub":            "user-123",
						"aud":            "oidc-client-1",
						"exp":            time.Now().Add(5 * time.Minute).Unix(),
						"iat":            time.Now().Unix(),
						"nonce":          lastNonce,
						"email":          "dev@corp.example",
						"email_verified": verified,
						"name":           "Dev User",
					})
					signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
					sum := sha256.Sum256([]byte(signingInput))
					var sig []byte
					if alg == "RS256" {
						sig, err = rsa.SignPKCS1v15(rand.Reader, rsaPriv, crypto.SHA256, sum[:])
						if err != nil {
							t.Fatal(err)
						}
					} else {
						rInt, sInt, err := ecdsa.Sign(rand.Reader, ecPriv, sum[:])
						if err != nil {
							t.Fatal(err)
						}
						sig = make([]byte, 64)
						rInt.FillBytes(sig[:32])
						sInt.FillBytes(sig[32:])
					}
					jwtTok := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
					_ = json.NewEncoder(w).Encode(map[string]any{"id_token": jwtTok})
				default:
					http.NotFound(w, r)
				}
			}))
			defer idp.Close()

			srv, err := New(Config{
				Storage:            "local",
				LocalDir:           t.TempDir(),
				MediaKey:           "0123456789abcdef0123456789abcdef",
				ServeApp:           "1",
				AppURL:             "http://app.local",
				Edition:            "enterprise",
				OIDCIssuer:         idp.URL,
				OIDCClientID:       "oidc-client-1",
				OIDCClientSecret:   "oidc-secret-1",
				OIDCName:           "Keycloak",
				OIDCAllowedDomains: "@corp.example",
			})
			if err != nil {
				t.Fatalf("New OIDC server: %v", err)
			}
			defer srv.Close()
			srv.oidcHTTPClient = idp.Client()

			// 1. Start OIDC flow.
			req := httptest.NewRequest(http.MethodGet, "http://app.local/auth/oidc/start?next=/app/sessions", nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusFound {
				t.Fatalf("GET /auth/oidc/start = %d body=%s", rec.Code, rec.Body.String())
			}
			loc, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			state := loc.Query().Get("state")
			lastNonce = loc.Query().Get("nonce")
			if state == "" || lastNonce == "" || loc.Query().Get("code_challenge_method") != "S256" {
				t.Fatalf("unexpected OIDC authorize URL: %s", loc.String())
			}

			// 2. Callback exchanges code, validates JWT via JWKS, provisions user, sets session cookie.
			cbReq := httptest.NewRequest(http.MethodGet, "http://app.local/auth/oidc/callback?code=code-1&state="+url.QueryEscape(state), nil)
			for _, c := range rec.Result().Cookies() {
				cbReq.AddCookie(c)
			}
			cbRec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(cbRec, cbReq)
			if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/app/sessions" {
				t.Fatalf("OIDC callback = %d loc=%q body=%s", cbRec.Code, cbRec.Header().Get("Location"), cbRec.Body.String())
			}
			var sess *http.Cookie
			for _, c := range cbRec.Result().Cookies() {
				if c.Name == sessionCookie && c.Value != "" {
					sess = c
				}
			}
			if sess == nil {
				t.Fatalf("expected session cookie after OIDC callback")
			}

			// 3. Session resolves via /auth/me.
			meReq := httptest.NewRequest(http.MethodGet, "http://app.local/auth/me", nil)
			meReq.AddCookie(sess)
			meRec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(meRec, meReq)
			if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), "dev@corp.example") {
				t.Fatalf("/auth/me = %d body=%s", meRec.Code, meRec.Body.String())
			}
		})
	}
}
