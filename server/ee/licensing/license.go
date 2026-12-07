//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

// Package license verifies offline Ed25519-signed 23step Enterprise license keys.
// Keys require zero network phone-home so private VPC and air-gapped deployments
// stay self-contained. Private signing tooling lives outside the public repository.
package licensing

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	// TokenPrefix identifies v1 offline-verifiable 23step license keys.
	TokenPrefix = "st23lic_v1."

	// DefaultGraceDays keeps Enterprise features running after expires_at with an
	// admin warning so customer deployments never break mid-renewal.
	DefaultGraceDays = 30

	maxIssuedClockSkew = 5 * time.Minute
)

// Feature identifiers granted inside a signed license token.
const (
	FeatureAll        = "*"
	FeatureSSO        = "sso"         // Generic OIDC, Trusted Auth Proxy, Microsoft Entra ID
	FeaturePlugins    = "plugins"     // Commercial AI Marketplace plugins
	FeatureMemory     = "memory"      // Shared Team Brain (/app/brain, /api/memory, MCP recall)
	FeatureAttest     = "attest"      // SOC 2 / GDPR / ISO 27001 governance suite
	FeatureAudit      = "audit"       // Enterprise audit exports and retention governance
	FeatureMultiOrg   = "multi_org"   // Multi-org / unlimited teams & squads
	FeatureBadgeRelay = "badge_relay" // Enterprise Cloud Badge Relay (client push & hosted relay endpoints)
)

// DefaultPublicKey is injected at release build time via:
//
//	-ldflags "-X github.com/23Step/23step/server/ee/licensing.DefaultPublicKey=<hex-or-base64>"
//
// When non-empty, Resolve strictly enforces this compiled-in key and ignores any
// runtime override so official 23step-ee images cannot be bypassed via env vars.
var DefaultPublicKey = ""

// Claims is the signed JSON payload of a st23lic_v1 token.
type Claims struct {
	ID        string   `json:"id"`
	Customer  string   `json:"customer"`
	Tier      string   `json:"tier"`
	Features  []string `json:"features"`
	MaxSeats  int      `json:"max_seats,omitempty"`
	IssuedAt  string   `json:"issued_at"`
	ExpiresAt string   `json:"expires_at"`
	GraceDays int      `json:"grace_days,omitempty"`
}

// State is the verified status of a 23step Enterprise license at a point in time.
type State struct {
	Configured  bool
	Active      bool
	InGrace     bool
	Expired     bool
	Error       string
	Claims      Claims
	IssuedAt    time.Time
	ExpiresAt   time.Time
	GraceEndsAt time.Time

	featureSet map[string]struct{}
	wildcard   bool
}

// Has reports whether the license is active (including grace period) and grants feature.
func (s State) Has(feature string) bool {
	if !s.Active {
		return false
	}
	if s.wildcard {
		return true
	}
	_, ok := s.featureSet[strings.ToLower(strings.TrimSpace(feature))]
	return ok
}

// MaxSeats returns the configured seat limit (0 means unlimited).
func (s State) MaxSeats() int {
	if !s.Active || s.Claims.MaxSeats <= 0 {
		return 0
	}
	return s.Claims.MaxSeats
}

// Summary returns a log-safe description that never contains the raw token.
func (s State) Summary() string {
	if !s.Configured {
		return "none configured"
	}
	if !s.Active {
		if s.Expired {
			return fmt.Sprintf("expired (id=%s customer=%q expired_at=%s grace_ended=%s)",
				s.Claims.ID, s.Claims.Customer, s.ExpiresAt.Format(time.RFC3339), s.GraceEndsAt.Format(time.RFC3339))
		}
		return fmt.Sprintf("invalid (%s)", s.Error)
	}
	seats := "unlimited"
	if s.Claims.MaxSeats > 0 {
		seats = fmt.Sprintf("%d", s.Claims.MaxSeats)
	}
	status := "active"
	if s.InGrace {
		status = fmt.Sprintf("grace-period (ends %s)", s.GraceEndsAt.Format("2006-01-02"))
	}
	return fmt.Sprintf("%s (id=%s customer=%q tier=%s seats=%s features=%s expires=%s)",
		status,
		s.Claims.ID,
		s.Claims.Customer,
		s.Claims.Tier,
		seats,
		strings.Join(s.Claims.Features, ","),
		s.ExpiresAt.Format("2006-01-02"),
	)
}

// ParsePublicKey parses a 32-byte Ed25519 public key from hex, standard base64, or raw URL base64.
func ParsePublicKey(raw string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty license public key")
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
			return ed25519.PublicKey(b), nil
		}
	}
	return nil, errors.New("license public key must decode to 32 bytes (hex or base64)")
}

// Sign encodes and signs claims into a st23lic_v1 token using priv.
func Sign(claims Claims, priv ed25519.PrivateKey) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("invalid ed25519 private key length")
	}
	if strings.TrimSpace(claims.ID) == "" {
		return "", errors.New("license id is required")
	}
	if strings.TrimSpace(claims.Customer) == "" {
		return "", errors.New("license customer is required")
	}
	if strings.TrimSpace(claims.Tier) == "" {
		return "", errors.New("license tier is required")
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(claims.IssuedAt)); err != nil {
		return "", fmt.Errorf("invalid issued_at: %w", err)
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(claims.ExpiresAt)); err != nil {
		return "", fmt.Errorf("invalid expires_at: %w", err)
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	sig := ed25519.Sign(priv, []byte(TokenPrefix+payload))
	return TokenPrefix + payload + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// Verify checks token's Ed25519 signature, schema, and validity window against now.
func Verify(token string, pub ed25519.PublicKey, now time.Time) State {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return State{}
	}
	st := State{Configured: true}
	if len(pub) != ed25519.PublicKeySize {
		st.Error = "no valid license verification public key compiled or configured"
		return st
	}
	if !strings.HasPrefix(tok, TokenPrefix) {
		st.Error = "unsupported license key prefix"
		return st
	}
	rest := strings.TrimPrefix(tok, TokenPrefix)
	payload, sigB64, ok := strings.Cut(rest, ".")
	if !ok || payload == "" || sigB64 == "" || strings.Contains(sigB64, ".") {
		st.Error = "malformed license key format"
		return st
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		st.Error = "malformed license signature"
		return st
	}
	if !ed25519.Verify(pub, []byte(TokenPrefix+payload), sig) {
		st.Error = "invalid license signature"
		return st
	}
	rawJSON, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		st.Error = "malformed license payload encoding"
		return st
	}
	var c Claims
	if err := json.Unmarshal(rawJSON, &c); err != nil {
		st.Error = "malformed license payload JSON"
		return st
	}
	c.ID = strings.TrimSpace(c.ID)
	c.Customer = strings.TrimSpace(c.Customer)
	c.Tier = strings.ToLower(strings.TrimSpace(c.Tier))
	if c.ID == "" || c.Customer == "" || c.Tier == "" {
		st.Error = "license missing required id, customer, or tier"
		return st
	}
	issuedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(c.IssuedAt))
	if err != nil {
		st.Error = "invalid license issued_at timestamp"
		return st
	}
	expiresAt, err := time.Parse(time.RFC3339, strings.TrimSpace(c.ExpiresAt))
	if err != nil {
		st.Error = "invalid license expires_at timestamp"
		return st
	}
	if !expiresAt.After(issuedAt) {
		st.Error = "license expires_at must be after issued_at"
		return st
	}
	if issuedAt.After(now.Add(maxIssuedClockSkew)) {
		st.Error = "license issued_at is in the future"
		return st
	}
	graceDays := c.GraceDays
	if graceDays < 0 {
		graceDays = 0
	} else if graceDays == 0 {
		graceDays = DefaultGraceDays
	}
	graceEnds := expiresAt.Add(time.Duration(graceDays) * 24 * time.Hour)

	st.Claims = c
	st.IssuedAt = issuedAt.UTC()
	st.ExpiresAt = expiresAt.UTC()
	st.GraceEndsAt = graceEnds.UTC()

	if now.After(graceEnds) {
		st.Expired = true
		st.Error = "license expired past grace period"
		return st
	}

	st.featureSet = make(map[string]struct{}, len(c.Features))
	for _, f := range c.Features {
		norm := strings.ToLower(strings.TrimSpace(f))
		if norm == "" {
			continue
		}
		if norm == FeatureAll {
			st.wildcard = true
		}
		st.featureSet[norm] = struct{}{}
	}
	st.Active = true
	if now.After(expiresAt) {
		st.InGrace = true
	}
	return st
}

// Resolve loads a license token from token or tokenFile and verifies it.
// When DefaultPublicKey is compiled into the binary, overridePub is ignored.
func Resolve(token, tokenFile, overridePub string, now time.Time) State {
	tok := strings.TrimSpace(token)
	if tok == "" && strings.TrimSpace(tokenFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(tokenFile))
		if err != nil {
			return State{Configured: true, Error: fmt.Sprintf("read license file: %v", err)}
		}
		tok = strings.TrimSpace(string(b))
	}
	if tok == "" {
		return State{}
	}
	rawPub := strings.TrimSpace(DefaultPublicKey)
	if rawPub == "" {
		rawPub = strings.TrimSpace(overridePub)
	}
	pub, err := ParsePublicKey(rawPub)
	if err != nil {
		return State{Configured: true, Error: err.Error()}
	}
	return Verify(tok, pub, now)
}
