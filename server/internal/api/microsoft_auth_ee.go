//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"crypto"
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
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/server/ee/licensing"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	msOAuthCookie            = "step23_ms_oauth"
	defaultMicrosoftTenant   = "common"
	msAuthorityHost          = "https://login.microsoftonline.com"
	msJWKSDefaultTTL         = time.Hour
	msJWKSMinRefreshInterval = 30 * time.Second
	msTokenClockSkewSec      = 60
	msMinRSAKeyBits          = 2048
)

var (
	errMicrosoftSignInOff       = errors.New("microsoft sign-in is not configured")
	errMicrosoftEmailUnverified = errors.New("microsoft email is not domain-verified (xms_edov required)")
	errMicrosoftTenantDenied    = errors.New("microsoft tenant is not allowed")
)

func isStrictUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// normalizeMicrosoftTenant validates STEP23_MICROSOFT_TENANT. Empty defaults to
// "common" (all Entra ID organizations + personal Microsoft accounts). Returns ""
// if raw is malformed.
func normalizeMicrosoftTenant(raw string) string {
	t := strings.ToLower(strings.TrimSpace(raw))
	if t == "" {
		return defaultMicrosoftTenant
	}
	switch t {
	case "common", "organizations", "consumers":
		return t
	default:
		if isStrictUUID(t) {
			return t
		}
		return ""
	}
}

func (s *Server) hasMicrosoftAuth() bool {
	if !s.eeHas(licensing.FeatureSSO) {
		return false
	}
	if strings.TrimSpace(s.microsoftClientID) == "" || s.microsoftTenant == "" {
		return false
	}
	return strings.TrimSpace(s.microsoftClientSecret) != "" || s.microsoftIdentityVerify != nil
}

func (s *Server) microsoftRedirectURI() string {
	return s.oauthRedirectURI() + "/auth/microsoft/callback"
}

func (s *Server) microsoftAuthorizeEndpoint() string {
	if base := strings.TrimRight(strings.TrimSpace(s.microsoftAuthBaseURL), "/"); base != "" {
		return base
	}
	return msAuthorityHost + "/" + s.microsoftTenant + "/oauth2/v2.0/authorize"
}

func (s *Server) microsoftTokenEndpoint() string {
	if raw := strings.TrimSpace(s.microsoftTokenURL); raw != "" {
		return raw
	}
	return msAuthorityHost + "/" + s.microsoftTenant + "/oauth2/v2.0/token"
}

func (s *Server) microsoftJWKSEndpoint() string {
	if raw := strings.TrimSpace(s.microsoftJWKSURL); raw != "" {
		return raw
	}
	return msAuthorityHost + "/" + s.microsoftTenant + "/discovery/v2.0/keys"
}

func (s *Server) microsoftExpectedIssuer(tid string) string {
	prefix := strings.TrimRight(strings.TrimSpace(s.microsoftIssuerPrefix), "/")
	if prefix == "" {
		prefix = msAuthorityHost
	}
	return prefix + "/" + tid + "/v2.0"
}

func (s *Server) microsoftAuthURL(state, nonce, codeChallenge string) string {
	q := url.Values{}
	q.Set("client_id", s.microsoftClientID)
	q.Set("redirect_uri", s.microsoftRedirectURI())
	q.Set("response_type", "code")
	q.Set("response_mode", "query")
	q.Set("scope", "openid email profile")
	q.Set("prompt", "select_account")
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	return s.microsoftAuthorizeEndpoint() + "?" + q.Encode()
}

type msOAuthPending struct {
	State    string
	Nonce    string
	Verifier string
	Next     string
	Exp      int64
}

func signMSOAuth(key []byte, state, nonce, verifier, next string, exp time.Time) string {
	payload := "ms\n" + state + "\n" + nonce + "\n" + verifier + "\n" + next + "\n" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func openMSOAuth(key []byte, raw string, now time.Time) (msOAuthPending, bool) {
	parts := strings.Split(raw, ".")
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
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return msOAuthPending{}, false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) != 6 || fields[0] != "ms" {
		return msOAuthPending{}, false
	}
	exp, err := strconv.ParseInt(fields[5], 10, 64)
	if err != nil || now.Unix() > exp {
		return msOAuthPending{}, false
	}
	pending := msOAuthPending{
		State:    fields[1],
		Nonce:    fields[2],
		Verifier: fields[3],
		Next:     fields[4],
		Exp:      exp,
	}
	if pending.State == "" || pending.Nonce == "" || len(pending.Verifier) < 32 {
		return msOAuthPending{}, false
	}
	checked, ok := safeNext(pending.Next)
	if !ok || checked != pending.Next {
		return msOAuthPending{}, false
	}
	return pending, true
}

func (s *Server) setMSOAuthCookie(w http.ResponseWriter, r *http.Request, state, nonce, verifier, next string) {
	exp := time.Now().Add(oauthLifetime)
	http.SetCookie(w, &http.Cookie{
		Name:     msOAuthCookie,
		Value:    signMSOAuth(s.sessionKey(), state, nonce, verifier, next, exp),
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(oauthLifetime / time.Second),
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearMSOAuthCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     msOAuthCookie,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) peekMSOAuthState(r *http.Request) (msOAuthPending, bool) {
	c, err := r.Cookie(msOAuthCookie)
	if err != nil || c.Value == "" {
		return msOAuthPending{}, false
	}
	return openMSOAuth(s.sessionKey(), c.Value, time.Now())
}

func (s *Server) takeMSOAuthState(r *http.Request, state string) (msOAuthPending, bool) {
	if state == "" || len(state) > 128 {
		return msOAuthPending{}, false
	}
	pending, ok := s.peekMSOAuthState(r)
	if !ok || len(pending.State) != len(state) {
		return msOAuthPending{}, false
	}
	if subtle.ConstantTimeCompare([]byte(pending.State), []byte(state)) != 1 {
		return msOAuthPending{}, false
	}
	return pending, true
}

func (s *Server) startMicrosoftOAuth(w http.ResponseWriter, r *http.Request, next string) {
	if !s.eeHas(licensing.FeatureSSO) {
		s.eeLicenseRequired(w, r, "Microsoft Entra ID SSO")
		return
	}
	if !s.hasMicrosoftAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "Microsoft sign-in is not configured.", next)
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
	s.setMSOAuthCookie(w, r, state, nonce, verifier, next)
	redirectTo(w, r, s.microsoftAuthURL(state, nonce, oauthPKCEChallengeS256(verifier)))
}

func (s *Server) authMicrosoftStart(w http.ResponseWriter, r *http.Request) {
	if !s.eeHas(licensing.FeatureSSO) {
		s.eeLicenseRequired(w, r, "Microsoft Entra ID SSO")
		return
	}
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	s.captureAttributionCookie(w, r)
	next, ok := safeNext(r.URL.Query().Get("next"))
	if !ok {
		s.writeOAuthError(w, http.StatusBadRequest, "That return link is not allowed.", "/app/dashboard")
		return
	}
	switchAccount := r.URL.Query().Get("switch") == "1"
	if !s.onAppHost(r) {
		dest := s.oauthRedirectURI() + "/auth/microsoft/start?next=" + url.QueryEscape(next)
		if switchAccount {
			dest += "&switch=1"
		}
		redirectTo(w, r, dest)
		return
	}
	if !switchAccount && s.sessionEmail(r) != "" {
		redirectTo(w, r, next)
		return
	}
	s.startMicrosoftOAuth(w, r, next)
}

func (s *Server) authMicrosoftCallback(w http.ResponseWriter, r *http.Request) {
	if !s.eeHas(licensing.FeatureSSO) {
		s.eeLicenseRequired(w, r, "Microsoft Entra ID SSO")
		return
	}
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !s.onAppHost(r) {
		s.writeOAuthError(w, http.StatusBadRequest, "Microsoft sign-in must finish on the app host.", "/app/dashboard")
		return
	}
	retryNext := "/app/dashboard"
	if peek, ok := s.peekMSOAuthState(r); ok && peek.Next != "" {
		retryNext = peek.Next
	}
	// Always clear the PKCE/state cookie so every authorization callback is single-use.
	s.clearMSOAuthCookie(w, r)

	if !s.hasMicrosoftAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "Microsoft sign-in is not configured.", retryNext)
		return
	}

	q := r.URL.Query()
	if q.Get("error") != "" {
		s.writeOAuthError(w, http.StatusUnauthorized, "Microsoft did not sign you in.", retryNext)
		return
	}
	state := strings.TrimSpace(q.Get("state"))
	code := strings.TrimSpace(q.Get("code"))
	pending, ok := s.takeMSOAuthState(r, state)
	if !ok || code == "" {
		s.writeOAuthError(w, http.StatusUnauthorized, "Microsoft sign-in expired or could not be verified. Please try again.", retryNext)
		return
	}

	var (
		id  verifiedIdentity
		err error
	)
	if s.microsoftIdentityVerify != nil {
		id, err = s.microsoftIdentityVerify(r.Context(), code, pending.Verifier, pending.Nonce)
		if err == nil {
			id.Email = strings.ToLower(strings.TrimSpace(id.Email))
		}
	} else {
		var rawIDToken string
		rawIDToken, err = s.exchangeMicrosoftCode(r.Context(), code, pending.Verifier)
		if err == nil {
			id, err = s.verifyMicrosoftIDToken(r.Context(), rawIDToken, pending.Nonce, time.Now())
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, errMicrosoftSignInOff):
			s.writeOAuthError(w, http.StatusServiceUnavailable, "Microsoft sign-in is not configured.", pending.Next)
		case errors.Is(err, errMicrosoftEmailUnverified):
			s.writeOAuthError(w, http.StatusForbidden, "Your Microsoft work email is not domain-verified in Microsoft Entra ID. Ask your IT admin to verify your domain, or sign in with Google.", pending.Next)
		case errors.Is(err, errMicrosoftTenantDenied):
			s.writeOAuthError(w, http.StatusForbidden, "This Microsoft account is not allowed for this workspace.", pending.Next)
		default:
			s.writeOAuthError(w, http.StatusUnauthorized, "Microsoft did not sign you in.", pending.Next)
		}
		return
	}

	if _, err := s.completeIdentityLogin(w, r, id); err != nil {
		if errors.Is(err, errPreprodAccessDenied) {
			s.writePreprodAccessDenied(w, r, id.Email, pending.Next)
			return
		}
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, pending.Next, http.StatusSeeOther)
}

func (s *Server) msHTTP() *http.Client {
	if s.microsoftHTTPClient != nil {
		return s.microsoftHTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (s *Server) exchangeMicrosoftCode(ctx context.Context, code, verifier string) (string, error) {
	if !s.hasMicrosoftAuth() {
		return "", errMicrosoftSignInOff
	}
	form := url.Values{}
	form.Set("client_id", s.microsoftClientID)
	form.Set("client_secret", s.microsoftClientSecret)
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", s.microsoftRedirectURI())
	form.Set("code_verifier", verifier)
	form.Set("scope", "openid email profile")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.microsoftTokenEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := s.msHTTP().Do(req)
	if err != nil {
		return "", fmt.Errorf("microsoft token exchange: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", fmt.Errorf("read microsoft token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("microsoft token endpoint returned HTTP %d", resp.StatusCode)
	}
	var body struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", fmt.Errorf("decode microsoft token response: %w", err)
	}
	if body.Error != "" || strings.TrimSpace(body.IDToken) == "" {
		return "", errors.New("microsoft token response missing id_token")
	}
	return strings.TrimSpace(body.IDToken), nil
}

// msJWKSCache caches Microsoft Entra ID RSA public keys indexed by kid.
type msJWKSCache struct {
	mu          sync.RWMutex
	keys        map[string]*rsa.PublicKey
	fetchedAt   time.Time
	lastRefresh time.Time
	ttl         time.Duration
	minRefresh  time.Duration
}

func newMSJWKSCache() *msJWKSCache {
	return &msJWKSCache{
		keys:       map[string]*rsa.PublicKey{},
		ttl:        msJWKSDefaultTTL,
		minRefresh: msJWKSMinRefreshInterval,
	}
}

func (s *Server) lookupMicrosoftPublicKey(ctx context.Context, kid string, now time.Time) (*rsa.PublicKey, error) {
	if kid == "" {
		return nil, errors.New("missing kid in jwt header")
	}
	cache := s.msJWKS
	if cache == nil {
		cache = newMSJWKSCache()
	}

	cache.mu.RLock()
	if now.Sub(cache.fetchedAt) < cache.ttl {
		if pub := cache.keys[kid]; pub != nil {
			cache.mu.RUnlock()
			return pub, nil
		}
	}
	canRefresh := now.Sub(cache.lastRefresh) >= cache.minRefresh || cache.fetchedAt.IsZero()
	cache.mu.RUnlock()

	if !canRefresh {
		return nil, fmt.Errorf("unknown microsoft signing key %q", kid)
	}

	keys, err := s.fetchMicrosoftJWKS(ctx)
	if err != nil {
		return nil, err
	}

	cache.mu.Lock()
	cache.keys = keys
	cache.fetchedAt = now
	cache.lastRefresh = now
	pub := cache.keys[kid]
	cache.mu.Unlock()

	if pub == nil {
		return nil, fmt.Errorf("microsoft signing key %q not found in jwks", kid)
	}
	return pub, nil
}

func (s *Server) fetchMicrosoftJWKS(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.microsoftJWKSEndpoint(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.msHTTP().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch microsoft jwks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("microsoft jwks returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read microsoft jwks: %w", err)
	}
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Use string `json:"use"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode microsoft jwks: %w", err)
	}
	out := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.Kid == "" || k.N == "" || k.E == "" {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, err := parseRSAPublicKeyJWK(k.N, k.E)
		if err != nil {
			continue
		}
		out[k.Kid] = pub
	}
	if len(out) == 0 {
		return nil, errors.New("microsoft jwks contained no valid RSA signing keys")
	}
	return out, nil
}

func parseRSAPublicKeyJWK(nB64, eB64 string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(nB64)
	if err != nil || len(nBytes) == 0 {
		return nil, errors.New("invalid jwk modulus")
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eB64)
	if err != nil || len(eBytes) == 0 || len(eBytes) > 8 {
		return nil, errors.New("invalid jwk exponent")
	}
	n := new(big.Int).SetBytes(nBytes)
	if n.BitLen() < msMinRSAKeyBits {
		return nil, errors.New("rsa key too small")
	}
	var e int
	for _, b := range eBytes {
		e = (e << 8) | int(b)
	}
	if e < 3 || e%2 == 0 {
		return nil, errors.New("invalid rsa exponent")
	}
	return &rsa.PublicKey{N: n, E: e}, nil
}

func (s *Server) verifyMicrosoftIDToken(ctx context.Context, rawJWT, expectedNonce string, now time.Time) (verifiedIdentity, error) {
	parts := strings.Split(rawJWT, ".")
	if len(parts) != 3 {
		return verifiedIdentity{}, errors.New("malformed jwt")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return verifiedIdentity{}, errors.New("invalid jwt header encoding")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return verifiedIdentity{}, errors.New("invalid jwt header")
	}
	if hdr.Alg != "RS256" || hdr.Kid == "" {
		return verifiedIdentity{}, errors.New("unsupported jwt alg or missing kid")
	}

	pub, err := s.lookupMicrosoftPublicKey(ctx, hdr.Kid, now)
	if err != nil {
		return verifiedIdentity{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return verifiedIdentity{}, errors.New("invalid jwt signature encoding")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return verifiedIdentity{}, errors.New("invalid jwt signature")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return verifiedIdentity{}, errors.New("invalid jwt payload encoding")
	}
	dec := json.NewDecoder(bytes.NewReader(payloadBytes))
	dec.UseNumber()
	var claims map[string]any
	if err := dec.Decode(&claims); err != nil {
		return verifiedIdentity{}, errors.New("invalid jwt claims")
	}

	if claimString(claims["ver"]) != "2.0" {
		return verifiedIdentity{}, errors.New("microsoft token must be v2.0")
	}
	if !microsoftAudienceMatches(claims["aud"], claims["azp"], s.microsoftClientID) {
		return verifiedIdentity{}, errors.New("microsoft token audience mismatch")
	}

	tid := strings.ToLower(strings.TrimSpace(claimString(claims["tid"])))
	if !isStrictUUID(tid) {
		return verifiedIdentity{}, errors.New("microsoft token missing valid tid")
	}
	if !microsoftTenantAllowed(s.microsoftTenant, tid) {
		return verifiedIdentity{}, errMicrosoftTenantDenied
	}

	iss := strings.TrimSpace(claimString(claims["iss"]))
	if iss != s.microsoftExpectedIssuer(tid) {
		return verifiedIdentity{}, errors.New("microsoft token issuer mismatch")
	}

	exp, ok := claimInt64(claims["exp"])
	if !ok || now.Unix() > exp+msTokenClockSkewSec {
		return verifiedIdentity{}, errors.New("microsoft token expired")
	}
	if nbf, hasNBF := claimInt64(claims["nbf"]); hasNBF && now.Unix()+msTokenClockSkewSec < nbf {
		return verifiedIdentity{}, errors.New("microsoft token not yet valid")
	}
	if iat, hasIAT := claimInt64(claims["iat"]); hasIAT && iat > now.Unix()+msTokenClockSkewSec {
		return verifiedIdentity{}, errors.New("microsoft token issued in the future")
	}

	nonce := claimString(claims["nonce"])
	if expectedNonce != "" && !nonceMatches(expectedNonce, nonce) {
		return verifiedIdentity{}, errors.New("microsoft token nonce mismatch")
	}

	rawEmail := strings.ToLower(strings.TrimSpace(claimString(claims["email"])))
	rawPref := strings.ToLower(strings.TrimSpace(claimString(claims["preferred_username"])))

	var (
		email string
		login tenant.IdentityLogin
	)
	if tid == tenant.MicrosoftConsumerTenantID {
		// Personal Microsoft Accounts (outlook.com, live.com, etc.) verify email
		// ownership during registration and always map to an isolated personal org.
		email = rawEmail
		if email == "" {
			email = rawPref
		}
		if !validOIDCEmail(email) {
			return verifiedIdentity{}, errors.New("microsoft consumer token has no valid email")
		}
		login = tenant.MicrosoftIdentityLogin(email, tid, "")
	} else {
		// Work/school Entra ID tenant: defend against nOAuth account takeover by
		// strictly requiring a verified email claim with xms_edov == true/1.
		// Never fall back to unverified email or preferred_username/UPN.
		if !validOIDCEmail(rawEmail) {
			return verifiedIdentity{}, errMicrosoftEmailUnverified
		}
		if !isMicrosoftEmailDomainVerified(claims["xms_edov"]) {
			return verifiedIdentity{}, errMicrosoftEmailUnverified
		}
		email = rawEmail
		at := strings.LastIndexByte(email, '@')
		domain := ""
		if at > 0 && at < len(email)-1 {
			domain = email[at+1:]
		}
		login = tenant.MicrosoftIdentityLogin(email, tid, domain)
	}

	return verifiedIdentity{
		Email:    email,
		Nonce:    nonce,
		Name:     nameFromClaims(claims),
		Provider: login.Provider,
		Subject:  login.Subject,
		Domain:   login.Domain,
	}, nil
}

func microsoftTenantAllowed(configured, tid string) bool {
	switch configured {
	case "common":
		return true
	case "organizations":
		return tid != tenant.MicrosoftConsumerTenantID
	case "consumers":
		return tid == tenant.MicrosoftConsumerTenantID
	default:
		return isStrictUUID(configured) && tid == configured
	}
}

func microsoftAudienceMatches(audClaim, azpClaim any, clientID string) bool {
	if clientID == "" {
		return false
	}
	switch v := audClaim.(type) {
	case string:
		return v == clientID
	case []any:
		matched := false
		for _, item := range v {
			if s, ok := item.(string); ok && s == clientID {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
		if len(v) > 1 {
			return claimString(azpClaim) == clientID
		}
		return true
	default:
		return false
	}
}

func claimInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		if f, err := n.Float64(); err == nil {
			return int64(f), true
		}
		return 0, false
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	default:
		return 0, false
	}
}

// isMicrosoftEmailDomainVerified checks Microsoft Entra ID's optional xms_edov
// (Email Domain Owner Verified) claim. Entra emits boolean true or integer 1
// when the email domain is DNS-verified in the signing tenant; strings are rejected.
func isMicrosoftEmailDomainVerified(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case json.Number:
		return x.String() == "1"
	case float64:
		return x == 1
	case int64:
		return x == 1
	case int:
		return x == 1
	default:
		return false
	}
}
