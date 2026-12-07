//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/server/ee/licensing"
	"github.com/23Step/23step/server/internal/tenant"
)

type ssoFields struct {
	microsoftClientID       string
	microsoftClientSecret   string
	microsoftTenant         string
	microsoftAuthBaseURL    string
	microsoftTokenURL       string
	microsoftJWKSURL        string
	microsoftIssuerPrefix   string
	microsoftHTTPClient     *http.Client
	microsoftIdentityVerify func(ctx context.Context, code, verifier, nonce string) (verifiedIdentity, error)
	msJWKS                  *msJWKSCache

	oidcIssuer          string
	oidcClientID        string
	oidcClientSecret    string
	oidcName            string
	oidcScopes          string
	oidcAllowedDomains  teamList
	oidcDefaultOrg      string
	oidcAuthEndpoint    string
	oidcTokenEndpoint   string
	oidcJWKSEndpoint    string
	oidcHTTPClient      *http.Client
	oidcDiscovery       *oidcDiscoveryCache
	oidcJWKS            *oidcJWKSCache
	oidcIdentityVerify  func(ctx context.Context, code, verifier, nonce string) (verifiedIdentity, error)
	authProxyHeader     string
	authProxyNameHeader string
	authProxyTrusted    []netip.Prefix
	authProxyDefaultOrg string
}

func (s *Server) initSSO(cfg Config) error {
	msTenant := normalizeMicrosoftTenant(cfg.MicrosoftTenant)
	if strings.TrimSpace(cfg.MicrosoftTenant) != "" && msTenant == "" {
		return fmt.Errorf("invalid STEP23_MICROSOFT_TENANT %q (expected common, organizations, consumers, or tenant UUID)", cfg.MicrosoftTenant)
	}
	var authProxyTrusted []netip.Prefix
	authProxyHeader := strings.TrimSpace(cfg.AuthProxyHeader)
	if authProxyHeader != "" {
		if strings.TrimSpace(cfg.AuthProxyTrustedCIDRs) == "" {
			return errors.New("STEP23_AUTH_PROXY_TRUSTED_CIDRS is required when STEP23_AUTH_PROXY_HEADER is set (fail closed)")
		}
		var perr error
		authProxyTrusted, perr = parseTrustedCIDRs(cfg.AuthProxyTrustedCIDRs)
		if perr != nil {
			return perr
		}
		if len(authProxyTrusted) == 0 {
			return errors.New("STEP23_AUTH_PROXY_TRUSTED_CIDRS must contain at least one CIDR or IP")
		}
	}
	oidcDefaultOrg := strings.TrimSpace(cfg.OIDCDefaultOrg)
	if oidcDefaultOrg == "" && (s.edition == "oss" || s.edition == "enterprise") {
		oidcDefaultOrg = tenant.SeedOrgID
	}
	authProxyDefaultOrg := strings.TrimSpace(cfg.AuthProxyDefaultOrg)
	if authProxyDefaultOrg == "" && (s.edition == "oss" || s.edition == "enterprise") {
		authProxyDefaultOrg = tenant.SeedOrgID
	}
	s.microsoftClientID = strings.TrimSpace(cfg.MicrosoftClient)
	s.microsoftClientSecret = strings.TrimSpace(cfg.MicrosoftSecret)
	s.microsoftTenant = msTenant
	s.msJWKS = newMSJWKSCache()
	s.oidcIssuer = strings.TrimRight(strings.TrimSpace(cfg.OIDCIssuer), "/")
	s.oidcClientID = strings.TrimSpace(cfg.OIDCClientID)
	s.oidcClientSecret = strings.TrimSpace(cfg.OIDCClientSecret)
	s.oidcName = strings.TrimSpace(cfg.OIDCName)
	s.oidcScopes = strings.TrimSpace(cfg.OIDCScopes)
	s.oidcAllowedDomains = parseTeam(cfg.OIDCAllowedDomains)
	s.oidcDefaultOrg = oidcDefaultOrg
	s.oidcDiscovery = &oidcDiscoveryCache{}
	s.oidcJWKS = newOIDCJWKSCache()
	s.authProxyHeader = authProxyHeader
	s.authProxyNameHeader = strings.TrimSpace(cfg.AuthProxyNameHeader)
	s.authProxyTrusted = authProxyTrusted
	s.authProxyDefaultOrg = authProxyDefaultOrg
	return nil
}

func (s *Server) authProxyOrg() string {
	return s.authProxyDefaultOrg
}

const (
	oidcOAuthCookie       = "step23_oidc_oauth"
	oidcDiscoveryTTL      = 15 * time.Minute
	oidcJWKSTTL           = time.Hour
	oidcJWKSMinRefresh    = 30 * time.Second
	oidcTokenClockSkewSec = 60
)

type oidcDiscoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type oidcDiscoveryCache struct {
	mu        sync.Mutex
	doc       oidcDiscoveryDoc
	fetchedAt time.Time
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type oidcJWKSCache struct {
	mu        sync.Mutex
	keys      map[string]any // *rsa.PublicKey or *ecdsa.PublicKey
	fetchedAt time.Time
}

func newOIDCJWKSCache() *oidcJWKSCache {
	return &oidcJWKSCache{keys: map[string]any{}}
}

func parseTrustedCIDRs(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			pfx, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("invalid STEP23_AUTH_PROXY_TRUSTED_CIDRS entry %q: %w", part, err)
			}
			out = append(out, pfx.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("invalid STEP23_AUTH_PROXY_TRUSTED_CIDRS entry %q: %w", part, err)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

func (s *Server) hasOIDCAuth() bool {
	return s != nil && s.eeHas(licensing.FeatureSSO) && strings.TrimSpace(s.oidcIssuer) != "" && strings.TrimSpace(s.oidcClientID) != "" &&
		(strings.TrimSpace(s.oidcClientSecret) != "" || s.oidcIdentityVerify != nil)
}

func (s *Server) hasAuthProxy() bool {
	return s != nil && s.eeHas(licensing.FeatureSSO) && strings.TrimSpace(s.authProxyHeader) != "" && len(s.authProxyTrusted) > 0
}

func (s *Server) oidcDisplayName() string {
	if n := strings.TrimSpace(s.oidcName); n != "" {
		return n
	}
	return "SSO"
}

func (s *Server) authProxyIdentity(r *http.Request) (email, name string, ok bool) {
	if !s.hasAuthProxy() || r == nil {
		return "", "", false
	}
	ip, ipOK := remoteAddrIP(r.RemoteAddr)
	if !ipOK {
		return "", "", false
	}
	trusted := false
	for _, pfx := range s.authProxyTrusted {
		if pfx.Contains(ip) {
			trusted = true
			break
		}
	}
	if !trusted {
		return "", "", false
	}
	rawEmail := strings.ToLower(strings.TrimSpace(r.Header.Get(s.authProxyHeader)))
	if !validOIDCEmail(rawEmail) {
		return "", "", false
	}
	if s.authProxyNameHeader != "" {
		name = cleanDisplayName(r.Header.Get(s.authProxyNameHeader))
	}
	return rawEmail, name, true
}

// ---------- Generic OIDC sign-in (Keycloak, Authentik, Okta, PocketID, Dex) ----------

func (s *Server) oidcRedirectURI() string {
	return s.oauthRedirectURI() + "/auth/oidc/callback"
}

func (s *Server) oidcHTTP() *http.Client {
	if s.oidcHTTPClient != nil {
		return s.oidcHTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (s *Server) discoverOIDC(ctx context.Context) (oidcDiscoveryDoc, error) {
	if s.oidcDiscovery == nil {
		s.oidcDiscovery = &oidcDiscoveryCache{}
	}
	if s.oidcAuthEndpoint != "" && s.oidcTokenEndpoint != "" && s.oidcJWKSEndpoint != "" {
		return oidcDiscoveryDoc{
			Issuer:                strings.TrimRight(s.oidcIssuer, "/"),
			AuthorizationEndpoint: s.oidcAuthEndpoint,
			TokenEndpoint:         s.oidcTokenEndpoint,
			JWKSURI:               s.oidcJWKSEndpoint,
		}, nil
	}
	s.oidcDiscovery.mu.Lock()
	if s.oidcDiscovery.doc.AuthorizationEndpoint != "" && time.Since(s.oidcDiscovery.fetchedAt) < oidcDiscoveryTTL {
		doc := s.oidcDiscovery.doc
		s.oidcDiscovery.mu.Unlock()
		return doc, nil
	}
	s.oidcDiscovery.mu.Unlock()

	wellKnown := strings.TrimRight(strings.TrimSpace(s.oidcIssuer), "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wellKnown, nil)
	if err != nil {
		return oidcDiscoveryDoc{}, err
	}
	resp, err := s.oidcHTTP().Do(req)
	if err != nil {
		return oidcDiscoveryDoc{}, fmt.Errorf("oidc discovery fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return oidcDiscoveryDoc{}, fmt.Errorf("oidc discovery status %d", resp.StatusCode)
	}
	var doc oidcDiscoveryDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&doc); err != nil {
		return oidcDiscoveryDoc{}, fmt.Errorf("oidc discovery decode: %w", err)
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" || doc.JWKSURI == "" {
		return oidcDiscoveryDoc{}, errors.New("oidc discovery missing required endpoints")
	}
	if doc.Issuer == "" {
		doc.Issuer = strings.TrimRight(strings.TrimSpace(s.oidcIssuer), "/")
	}
	s.oidcDiscovery.mu.Lock()
	s.oidcDiscovery.doc = doc
	s.oidcDiscovery.fetchedAt = time.Now()
	s.oidcDiscovery.mu.Unlock()
	return doc, nil
}

func (s *Server) authOIDCStart(w http.ResponseWriter, r *http.Request) {
	if !s.eeHas(licensing.FeatureSSO) {
		s.eeLicenseRequired(w, r, "Enterprise SSO (OIDC)")
		return
	}
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	next, ok := safeNext(r.URL.Query().Get("next"))
	if !ok {
		s.writeOAuthError(w, http.StatusBadRequest, "That return link is not allowed.", "/app/dashboard")
		return
	}
	if !s.onAppHost(r) && strings.TrimSpace(s.appURL) != "" {
		redirectTo(w, r, s.oauthRedirectURI()+"/auth/oidc/start?next="+url.QueryEscape(next))
		return
	}
	if s.sessionEmail(r) != "" {
		redirectTo(w, r, next)
		return
	}
	s.startGenericOIDC(w, r, next)
}

func (s *Server) startGenericOIDC(w http.ResponseWriter, r *http.Request, next string) {
	if !s.eeHas(licensing.FeatureSSO) {
		s.eeLicenseRequired(w, r, "Enterprise SSO (OIDC)")
		return
	}
	if !s.hasOIDCAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "OIDC sign-in is not configured.", next)
		return
	}
	doc, err := s.discoverOIDC(r.Context())
	if err != nil {
		s.writeOAuthError(w, http.StatusBadGateway, "Could not reach your OIDC identity provider.", next)
		return
	}
	state, err := randomOAuthToken()
	if err != nil {
		s.fail(w, err)
		return
	}
	nonce, err := randomOAuthToken()
	if err != nil {
		s.fail(w, err)
		return
	}
	verifier, err := randomPKCEVerifier()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.setOIDCOAuthCookie(w, r, state, nonce, verifier, next)
	scopes := strings.TrimSpace(s.oidcScopes)
	if scopes == "" {
		scopes = "openid email profile"
	}
	q := url.Values{}
	q.Set("client_id", s.oidcClientID)
	q.Set("redirect_uri", s.oidcRedirectURI())
	q.Set("response_type", "code")
	q.Set("scope", scopes)
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", oauthPKCEChallengeS256(verifier))
	q.Set("code_challenge_method", "S256")
	sep := "?"
	if strings.Contains(doc.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	redirectTo(w, r, doc.AuthorizationEndpoint+sep+q.Encode())
}

func (s *Server) setOIDCOAuthCookie(w http.ResponseWriter, r *http.Request, state, nonce, verifier, next string) {
	exp := time.Now().Add(oauthLifetime)
	payload := state + "\n" + nonce + "\n" + verifier + "\n" + next + "\n" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, s.sessionKey())
	_, _ = mac.Write([]byte(payload))
	val := base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	http.SetCookie(w, &http.Cookie{
		Name:     oidcOAuthCookie,
		Value:    val,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearOIDCOAuthCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     oidcOAuthCookie,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) takeOIDCOAuthState(r *http.Request, state string) (msOAuthPending, bool) {
	if state == "" || len(state) > 128 {
		return msOAuthPending{}, false
	}
	c, err := r.Cookie(oidcOAuthCookie)
	if err != nil || c.Value == "" {
		return msOAuthPending{}, false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 {
		return msOAuthPending{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return msOAuthPending{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return msOAuthPending{}, false
	}
	mac := hmac.New(sha256.New, s.sessionKey())
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return msOAuthPending{}, false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) != 5 {
		return msOAuthPending{}, false
	}
	exp, err := strconv.ParseInt(fields[4], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return msOAuthPending{}, false
	}
	if len(fields[0]) != len(state) || subtle.ConstantTimeCompare([]byte(fields[0]), []byte(state)) != 1 {
		return msOAuthPending{}, false
	}
	return msOAuthPending{
		State:    fields[0],
		Nonce:    fields[1],
		Verifier: fields[2],
		Next:     fields[3],
		Exp:      exp,
	}, true
}

func (s *Server) authOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if !s.eeHas(licensing.FeatureSSO) {
		s.eeLicenseRequired(w, r, "Enterprise SSO (OIDC)")
		return
	}
	if !s.hasOIDCAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "OIDC sign-in is not configured.", "/app/dashboard")
		return
	}
	s.clearOIDCOAuthCookie(w, r)
	if errCode := strings.TrimSpace(r.URL.Query().Get("error")); errCode != "" {
		s.writeOAuthError(w, http.StatusUnauthorized, s.oidcDisplayName()+" did not sign you in.", "/app/dashboard")
		return
	}
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	pending, ok := s.takeOIDCOAuthState(r, state)
	if !ok || code == "" {
		s.writeOAuthError(w, http.StatusUnauthorized, "Sign-in session expired. Please try again.", "/app/dashboard")
		return
	}
	next, ok := safeNext(pending.Next)
	if !ok {
		next = "/app/dashboard"
	}
	var id verifiedIdentity
	var err error
	if s.oidcIdentityVerify != nil {
		id, err = s.oidcIdentityVerify(r.Context(), code, pending.Verifier, pending.Nonce)
	} else {
		id, err = s.exchangeAndVerifyOIDC(r.Context(), code, pending.Verifier, pending.Nonce)
	}
	if err != nil {
		s.writeOAuthError(w, http.StatusUnauthorized, "Could not verify "+s.oidcDisplayName()+" sign-in: "+err.Error(), next)
		return
	}
	if !s.preprodLoginAllowed(id.Email) {
		s.writePreprodAccessDenied(w, r, id.Email, next)
		return
	}
	if len(s.oidcAllowedDomains.domains) > 0 || len(s.oidcAllowedDomains.emails) > 0 {
		if !s.oidcAllowedDomains.allows(id.Email) {
			s.writeOAuthError(w, http.StatusForbidden, "Your email domain is not allowed to sign in to this 23step server.", next)
			return
		}
	}
	defaultOrg := strings.TrimSpace(s.oidcDefaultOrg)
	if _, err := s.accounts.EnsureSelfHostMember(r.Context(), id.Email, defaultOrg); err != nil {
		if errors.Is(err, tenant.ErrMemberDisabled) {
			s.writeOAuthError(w, http.StatusForbidden, "Your account is disabled in this organization.", next)
			return
		}
		s.fail(w, err)
		return
	}
	s.setSession(w, r, id.Email, id.Picture, id.Name)
	redirectTo(w, r, next)
}

func (s *Server) exchangeAndVerifyOIDC(ctx context.Context, code, verifier, expectedNonce string) (verifiedIdentity, error) {
	doc, err := s.discoverOIDC(ctx)
	if err != nil {
		return verifiedIdentity{}, err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", s.oidcRedirectURI())
	form.Set("client_id", s.oidcClientID)
	if s.oidcClientSecret != "" {
		form.Set("client_secret", s.oidcClientSecret)
	}
	form.Set("code_verifier", verifier)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, doc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return verifiedIdentity{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := s.oidcHTTP().Do(req)
	if err != nil {
		return verifiedIdentity{}, fmt.Errorf("token exchange: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return verifiedIdentity{}, fmt.Errorf("token endpoint returned %d", resp.StatusCode)
	}
	var tokResp struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&tokResp); err != nil {
		return verifiedIdentity{}, fmt.Errorf("decode token response: %w", err)
	}
	if strings.TrimSpace(tokResp.IDToken) == "" {
		return verifiedIdentity{}, errors.New("missing id_token from provider")
	}
	return s.verifyGenericOIDCIDToken(ctx, doc, tokResp.IDToken, expectedNonce)
}

func (s *Server) verifyGenericOIDCIDToken(ctx context.Context, doc oidcDiscoveryDoc, rawJWT, expectedNonce string) (verifiedIdentity, error) {
	parts := strings.Split(strings.TrimSpace(rawJWT), ".")
	if len(parts) != 3 {
		return verifiedIdentity{}, errors.New("malformed id_token")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return verifiedIdentity{}, errors.New("invalid id_token header")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return verifiedIdentity{}, errors.New("invalid id_token header json")
	}
	if hdr.Alg != "RS256" && hdr.Alg != "ES256" {
		return verifiedIdentity{}, fmt.Errorf("unsupported id_token alg %q", hdr.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return verifiedIdentity{}, errors.New("invalid id_token signature")
	}
	pub, err := s.oidcPublicKey(ctx, doc.JWKSURI, hdr.Kid)
	if err != nil {
		return verifiedIdentity{}, err
	}
	signingInput := []byte(parts[0] + "." + parts[1])
	digest := sha256.Sum256(signingInput)
	switch hdr.Alg {
	case "RS256":
		rsaKey, ok := pub.(*rsa.PublicKey)
		if !ok {
			return verifiedIdentity{}, errors.New("mismatched key type for RS256")
		}
		if err := rsa.VerifyPKCS1v15(rsaKey, crypto.SHA256, digest[:], sig); err != nil {
			return verifiedIdentity{}, errors.New("invalid RS256 signature")
		}
	case "ES256":
		ecKey, ok := pub.(*ecdsa.PublicKey)
		if !ok || len(sig) != 64 {
			return verifiedIdentity{}, errors.New("invalid ES256 key or signature length")
		}
		rInt := new(big.Int).SetBytes(sig[:32])
		sInt := new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(ecKey, digest[:], rInt, sInt) {
			return verifiedIdentity{}, errors.New("invalid ES256 signature")
		}
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return verifiedIdentity{}, errors.New("invalid id_token payload")
	}
	var claims struct {
		Iss           string `json:"iss"`
		Sub           string `json:"sub"`
		Aud           any    `json:"aud"`
		Exp           int64  `json:"exp"`
		Iat           int64  `json:"iat"`
		Nonce         string `json:"nonce"`
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
		Name          string `json:"name"`
		Picture       string `json:"picture"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return verifiedIdentity{}, errors.New("invalid id_token claims")
	}
	expectedIss := strings.TrimRight(strings.TrimSpace(doc.Issuer), "/")
	gotIss := strings.TrimRight(strings.TrimSpace(claims.Iss), "/")
	if expectedIss == "" || gotIss != expectedIss {
		return verifiedIdentity{}, errors.New("issuer mismatch")
	}
	if !oidcAudContains(claims.Aud, s.oidcClientID) {
		return verifiedIdentity{}, errors.New("audience mismatch")
	}
	now := time.Now().Unix()
	if claims.Exp <= 0 || now > claims.Exp+oidcTokenClockSkewSec {
		return verifiedIdentity{}, errors.New("id_token expired")
	}
	if claims.Iat > 0 && claims.Iat > now+oidcTokenClockSkewSec {
		return verifiedIdentity{}, errors.New("id_token issued in future")
	}
	if expectedNonce != "" && !nonceMatches(expectedNonce, claims.Nonce) {
		return verifiedIdentity{}, errors.New("nonce mismatch")
	}
	if claims.EmailVerified != nil && !*claims.EmailVerified {
		return verifiedIdentity{}, errors.New("email is not verified by identity provider")
	}
	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if !validOIDCEmail(email) {
		return verifiedIdentity{}, errors.New("id_token missing valid email claim")
	}
	return verifiedIdentity{
		Email:   email,
		Name:    cleanDisplayName(claims.Name),
		Picture: claims.Picture,
	}, nil
}

func oidcAudContains(aud any, want string) bool {
	switch v := aud.(type) {
	case string:
		return subtle.ConstantTimeCompare([]byte(v), []byte(want)) == 1
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && subtle.ConstantTimeCompare([]byte(s), []byte(want)) == 1 {
				return true
			}
		}
	}
	return false
}

func (s *Server) oidcPublicKey(ctx context.Context, jwksURI, kid string) (any, error) {
	if s.oidcJWKS == nil {
		s.oidcJWKS = newOIDCJWKSCache()
	}
	lookup := func() (any, bool) {
		s.oidcJWKS.mu.Lock()
		defer s.oidcJWKS.mu.Unlock()
		if time.Since(s.oidcJWKS.fetchedAt) >= oidcJWKSTTL {
			return nil, false
		}
		if kid != "" {
			k, ok := s.oidcJWKS.keys[kid]
			return k, ok
		}
		if len(s.oidcJWKS.keys) == 1 {
			for _, k := range s.oidcJWKS.keys {
				return k, true
			}
		}
		return nil, false
	}
	if k, ok := lookup(); ok {
		return k, nil
	}
	s.oidcJWKS.mu.Lock()
	if time.Since(s.oidcJWKS.fetchedAt) < oidcJWKSMinRefresh && len(s.oidcJWKS.keys) > 0 {
		if k, ok := s.oidcJWKS.keys[kid]; ok {
			s.oidcJWKS.mu.Unlock()
			return k, nil
		}
	}
	s.oidcJWKS.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.oidcHTTP().Do(req)
	if err != nil {
		return nil, fmt.Errorf("jwks fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwks status %d", resp.StatusCode)
	}
	var set struct {
		Keys []oidcJWK `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&set); err != nil {
		return nil, fmt.Errorf("jwks decode: %w", err)
	}
	parsed := map[string]any{}
	for idx, k := range set.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		keyID := k.Kid
		if keyID == "" {
			keyID = fmt.Sprintf("key-%d", idx)
		}
		switch k.Kty {
		case "RSA":
			nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
			eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
			if err1 != nil || err2 != nil || len(nb) == 0 || len(eb) == 0 {
				continue
			}
			n := new(big.Int).SetBytes(nb)
			e := int(new(big.Int).SetBytes(eb).Int64())
			if n.BitLen() < msMinRSAKeyBits || e < 3 {
				continue
			}
			parsed[keyID] = &rsa.PublicKey{N: n, E: e}
		case "EC":
			if k.Crv != "P-256" {
				continue
			}
			xb, err1 := base64.RawURLEncoding.DecodeString(k.X)
			yb, err2 := base64.RawURLEncoding.DecodeString(k.Y)
			if err1 != nil || err2 != nil || len(xb) == 0 || len(yb) == 0 {
				continue
			}
			x := new(big.Int).SetBytes(xb)
			y := new(big.Int).SetBytes(yb)
			if !elliptic.P256().IsOnCurve(x, y) {
				continue
			}
			parsed[keyID] = &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
		}
	}
	s.oidcJWKS.mu.Lock()
	s.oidcJWKS.keys = parsed
	s.oidcJWKS.fetchedAt = time.Now()
	s.oidcJWKS.mu.Unlock()

	if kid != "" {
		if k, ok := parsed[kid]; ok {
			return k, nil
		}
		return nil, errors.New("signing key not found in JWKS")
	}
	if len(parsed) == 1 {
		for _, k := range parsed {
			return k, nil
		}
	}
	return nil, errors.New("no matching signing key in JWKS")
}
