//go:build !ee

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSelfHostOSSBlocksEnterpriseSSOAndKeepsLocalAuth(t *testing.T) {
	// Still fails closed if STEP23_AUTH_PROXY_HEADER is passed without trusted CIDRs.
	if _, err := New(Config{
		Storage:         "local",
		LocalDir:        t.TempDir(),
		MediaKey:        "0123456789abcdef0123456789abcdef",
		AuthProxyHeader: "X-Auth-Request-Email",
	}); err == nil {
		t.Fatalf("expected fail-closed error when STEP23_AUTH_PROXY_TRUSTED_CIDRS is empty in OSS build")
	}

	srv, err := New(Config{
		Storage:               "local",
		LocalDir:              t.TempDir(),
		MediaKey:              "0123456789abcdef0123456789abcdef",
		SessionSecret:         "fedcba9876543210fedcba9876543210",
		ServeApp:              "1",
		OIDCIssuer:            "https://idp.example.com",
		OIDCClientID:          "cid",
		OIDCClientSecret:      "csec",
		AuthProxyHeader:       "X-Auth-Request-Email",
		AuthProxyTrustedCIDRs: "127.0.0.1/32",
		MicrosoftClient:       "ms-cid",
		MicrosoftSecret:       "ms-sec",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	if srv.hasOIDCAuth() || srv.hasAuthProxy() || srv.hasMicrosoftAuth() {
		t.Fatalf("Enterprise SSO must be disabled in default AGPL-3.0 OSS build")
	}
	if !srv.hasLocalAuth() {
		t.Fatalf("local auth must auto-enable when Enterprise SSO is disabled in OSS build")
	}

	// Auth proxy headers are never trusted in OSS builds.
	req := httptest.NewRequest(http.MethodGet, "http://app.local/auth/me", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Auth-Request-Email", "alice@acme.com")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "alice@acme.com") {
		t.Fatalf("OSS build must ignore Trusted Auth Proxy headers, got body=%s", rec.Body.String())
	}

	// OIDC, Microsoft, AI plugins, Team Brain, and Cloud Badge Relay return 501 for JSON callers.
	for _, p := range []string{"/auth/oidc/start", "/auth/microsoft/start", "/app/marketplace/lore", "/app/brain", "/app/relay-keys"} {
		req = httptest.NewRequest(http.MethodGet, "http://app.local"+p, nil)
		req.Header.Set("Accept", "application/json")
		rec = httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("GET %s = %d, want 501 (body=%s)", p, rec.Code, rec.Body.String())
		}
	}
	putRelay := httptest.NewRequest(http.MethodPut, "http://app.local/v1/relay/badges", strings.NewReader(`{}`))
	putRelay.Header.Set("Accept", "application/json")
	putRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(putRec, putRelay)
	if putRec.Code != http.StatusNotImplemented {
		t.Fatalf("PUT /v1/relay/badges = %d, want 501 (body=%s)", putRec.Code, putRec.Body.String())
	}
}
