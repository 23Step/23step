//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package licensing

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func genKeypair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return pub, priv
}

func TestSignVerifyAndFeatures(t *testing.T) {
	pub, priv := genKeypair(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	tok, err := Sign(Claims{
		ID:        "lic_01TEST",
		Customer:  "Acme Corp",
		Tier:      "enterprise",
		Features:  []string{FeatureSSO, FeaturePlugins, FeatureMemory},
		MaxSeats:  100,
		IssuedAt:  now.Add(-time.Hour).Format(time.RFC3339),
		ExpiresAt: now.Add(365 * 24 * time.Hour).Format(time.RFC3339),
		GraceDays: 30,
	}, priv)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	st := Verify(tok, pub, now)
	if !st.Active || st.InGrace || st.Expired {
		t.Fatalf("expected active state, got %+v", st)
	}
	if !st.Has(FeatureSSO) || !st.Has(FeaturePlugins) || !st.Has(FeatureMemory) {
		t.Fatalf("expected granted features, got %+v", st)
	}
	if st.Has(FeatureAttest) {
		t.Fatalf("unexpected attest grant")
	}
	if st.MaxSeats() != 100 {
		t.Fatalf("MaxSeats = %d, want 100", st.MaxSeats())
	}
	if strings.Contains(st.Summary(), tok) {
		t.Fatalf("Summary must never include raw token")
	}
}

func TestWildcardAndGracePeriod(t *testing.T) {
	pub, priv := genKeypair(t)
	issued := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	expires := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	tok, err := Sign(Claims{
		ID:        "lic_02CLOUD",
		Customer:  "23step Cloud",
		Tier:      "cloud",
		Features:  []string{FeatureAll},
		IssuedAt:  issued.Format(time.RFC3339),
		ExpiresAt: expires.Format(time.RFC3339),
		GraceDays: 14,
	}, priv)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	inGrace := Verify(tok, pub, expires.Add(5*24*time.Hour))
	if !inGrace.Active || !inGrace.InGrace || inGrace.Expired {
		t.Fatalf("expected active grace period, got %+v", inGrace)
	}
	if !inGrace.Has(FeatureAttest) || !inGrace.Has(FeatureSSO) {
		t.Fatalf("wildcard license must grant all features during grace")
	}

	pastGrace := Verify(tok, pub, expires.Add(15*24*time.Hour))
	if pastGrace.Active || !pastGrace.Expired || pastGrace.Has(FeatureSSO) {
		t.Fatalf("expected expired state after grace, got %+v", pastGrace)
	}
}

func TestTamperWrongKeyAndDefaultPublicKeyLock(t *testing.T) {
	pub1, priv1 := genKeypair(t)
	pub2, priv2 := genKeypair(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	tok1, err := Sign(Claims{
		ID:        "lic_1",
		Customer:  "Org 1",
		Tier:      "enterprise",
		Features:  []string{FeatureSSO},
		IssuedAt:  now.Add(-time.Minute).Format(time.RFC3339),
		ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
	}, priv1)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	if st := Verify(tok1, pub2, now); st.Active {
		t.Fatalf("wrong key must not verify")
	}

	// Tamper with payload
	parts := strings.Split(strings.TrimPrefix(tok1, TokenPrefix), ".")
	tamperedPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"id":"lic_1","customer":"Org 1","tier":"enterprise","features":["*"],"issued_at":"2026-12-07T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}`))
	if st := Verify(TokenPrefix+tamperedPayload+"."+parts[1], pub1, now); st.Active {
		t.Fatalf("tampered payload must not verify")
	}

	// Compiled-in DefaultPublicKey must ignore runtime overridePub.
	orig := DefaultPublicKey
	t.Cleanup(func() { DefaultPublicKey = orig })
	DefaultPublicKey = hex.EncodeToString(pub1)

	tok2, err := Sign(Claims{
		ID:        "lic_2",
		Customer:  "Spoofed",
		Tier:      "enterprise",
		Features:  []string{FeatureAll},
		IssuedAt:  now.Add(-time.Minute).Format(time.RFC3339),
		ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
	}, priv2)
	if err != nil {
		t.Fatalf("Sign tok2: %v", err)
	}
	if st := Resolve(tok2, "", hex.EncodeToString(pub2), now); st.Active {
		t.Fatalf("DefaultPublicKey must ignore overridePub")
	}

	// Token file loading works when DefaultPublicKey matches.
	f := filepath.Join(t.TempDir(), "license.key")
	if err := os.WriteFile(f, []byte(tok1+"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if st := Resolve("", f, "", now); !st.Active || !st.Has(FeatureSSO) {
		t.Fatalf("Resolve from file failed: %+v", st)
	}
}
