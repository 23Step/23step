//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/ee/licensing"
)

func TestEnterpriseLicenseGatingRuntime(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubHex := hex.EncodeToString(pub)

	baseCfg := func(dir string) Config {
		return Config{
			Storage:               "local",
			LocalDir:              dir,
			MediaKey:              "0123456789abcdef0123456789abcdef",
			SessionSecret:         "fedcba9876543210fedcba9876543210",
			Edition:               "enterprise",
			ServeApp:              "1",
			ServeMCP:              "1",
			RequireLicense:        true,
			LicensePubKey:         pubHex,
			OIDCIssuer:            "https://idp.example.com",
			OIDCClientID:          "cid",
			OIDCClientSecret:      "csec",
			AuthProxyHeader:       "X-Auth-Request-Email",
			AuthProxyTrustedCIDRs: "127.0.0.1/32",
			MicrosoftClient:       "ms-cid",
			MicrosoftSecret:       "ms-sec",
			BadgeRelayKey:         "sr_test_relay_key_0123456789abcdef",
		}
	}

	t.Run("unlicensed falls back safely to OSS mode with local auth", func(t *testing.T) {
		srv, err := New(baseCfg(t.TempDir()))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })

		if srv.hasOIDCAuth() || srv.hasAuthProxy() || srv.hasMicrosoftAuth() || srv.hasBadgeRelay() {
			t.Fatalf("expected SSO and Cloud Badge Relay disabled without license key")
		}
		if !srv.hasLocalAuth() {
			t.Fatalf("expected local auth auto-enabled in unlicensed enterprise fallback")
		}
		if srv.mcpMemoryProvider() != nil {
			t.Fatalf("expected MCP memory disabled without license key")
		}
		for _, p := range []string{"/auth/oidc/start", "/auth/microsoft/start", "/app/marketplace/lore", "/app/marketplace/attest", "/app/brain", "/app/relay-keys"} {
			req := httptest.NewRequest(http.MethodGet, "http://app.local"+p, nil)
			req.Header.Set("Accept", "application/json")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusPaymentRequired {
				t.Fatalf("GET %s = %d, want 402 (body=%s)", p, rec.Code, rec.Body.String())
			}
		}
		// Trusted Auth Proxy header must be ignored without an SSO licensing.
		req := httptest.NewRequest(http.MethodGet, "http://app.local/auth/me", nil)
		req.RemoteAddr = "127.0.0.1:4242"
		req.Header.Set("X-Auth-Request-Email", "alice@acme.com")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), "alice@acme.com") {
			t.Fatalf("unlicensed server must ignore auth proxy header: %s", rec.Body.String())
		}
	})

	t.Run("sso-only license unlocks SSO but keeps plugins and memory gated", func(t *testing.T) {
		now := time.Now().UTC()
		tok, err := licensing.Sign(licensing.Claims{
			ID:        "lic_sso",
			Customer:  "Acme Corp",
			Tier:      "enterprise",
			Features:  []string{licensing.FeatureSSO},
			IssuedAt:  now.Add(-time.Minute).Format(time.RFC3339),
			ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
		}, priv)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		cfg := baseCfg(t.TempDir())
		cfg.LicenseKey = tok
		srv, err := New(cfg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })

		if !srv.hasOIDCAuth() || !srv.hasAuthProxy() || !srv.hasMicrosoftAuth() {
			t.Fatalf("expected SSO enabled with sso license")
		}
		if srv.hasBadgeRelay() {
			t.Fatalf("expected badge relay disabled when only sso is granted")
		}
		if srv.mcpMemoryProvider() != nil {
			t.Fatalf("expected memory still gated when only sso is granted")
		}
		req := httptest.NewRequest(http.MethodGet, "http://app.local/app/marketplace/lore", nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusPaymentRequired {
			t.Fatalf("GET /app/marketplace/lore = %d, want 402", rec.Code)
		}
	})

	t.Run("wildcard license unlocks all enterprise features", func(t *testing.T) {
		now := time.Now().UTC()
		tok, err := licensing.Sign(licensing.Claims{
			ID:        "lic_full",
			Customer:  "Acme Global",
			Tier:      "enterprise",
			Features:  []string{licensing.FeatureAll},
			IssuedAt:  now.Add(-time.Minute).Format(time.RFC3339),
			ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
		}, priv)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		cfg := baseCfg(t.TempDir())
		cfg.LicenseKey = tok
		srv, err := New(cfg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })

		if !srv.hasOIDCAuth() || !srv.hasAuthProxy() || !srv.hasMicrosoftAuth() || !srv.hasBadgeRelay() {
			t.Fatalf("expected SSO and badge relay enabled with wildcard license")
		}
		if srv.mcpMemoryProvider() == nil {
			t.Fatalf("expected memory enabled with wildcard license")
		}
		if srv.loreWorker == nil || srv.attestWorker == nil {
			t.Fatalf("expected commercial marketplace workers initialized with wildcard license")
		}
	})
}
