package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	ghOAuthCookie    = "step23_gh_oauth"
	attrCookieName   = "step23_attr"
	attrLifetime     = 24 * time.Hour
	ghAuthorizeURL   = "https://github.com/login/oauth/authorize"
	ghTokenURL       = "https://github.com/login/oauth/access_token"
	ghDefaultAPIBase = "https://api.github.com"
)

var (
	errGitHubSignInOff       = errors.New("github sign-in is not configured")
	errGitHubEmailUnverified = errors.New("github account has no verified email")
)

const githubLogoSVG = `<svg class="github-logo" width="20" height="20" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">` +
	`<path d="M12 0C5.374 0 0 5.373 0 12c0 5.302 3.438 9.8 8.207 11.387.599.111.793-.261.793-.577v-2.234c-3.338.726-4.033-1.416-4.033-1.416-.546-1.387-1.333-1.756-1.333-1.756-1.089-.745.083-.729.083-.729 1.205.084 1.839 1.237 1.839 1.237 1.07 1.834 2.807 1.304 3.492.997.107-.775.418-1.305.762-1.604-2.665-.305-5.467-1.334-5.467-5.931 0-1.311.469-2.381 1.236-3.221-.124-.303-.535-1.524.117-3.176 0 0 1.008-.322 3.301 1.23A11.509 11.509 0 0 1 12 5.803c1.02.005 2.047.138 3.006.404 2.291-1.552 3.297-1.23 3.297-1.23.653 1.653.242 2.874.118 3.176.77.84 1.235 1.911 1.235 3.221 0 4.609-2.807 5.624-5.479 5.921.43.372.823 1.102.823 2.222v3.293c0 .319.192.694.801.576C20.566 21.797 24 17.3 24 12c0-6.627-5.373-12-12-12Z"/>` +
	`</svg>`

func (s *Server) hasGitHubAuth() bool {
	if strings.TrimSpace(s.githubClientID) == "" {
		return false
	}
	return strings.TrimSpace(s.githubClientSecret) != "" || s.githubIdentityVerify != nil
}

func (s *Server) oauthProviderCount() int {
	n := 0
	if s.hasGoogleAuth() {
		n++
	}
	if s.hasMicrosoftAuth() {
		n++
	}
	if s.hasGitHubAuth() {
		n++
	}
	return n
}

func (s *Server) githubRedirectURI() string {
	return s.oauthRedirectURI() + "/auth/github/callback"
}

func (s *Server) githubAuthorizeEndpoint() string {
	if raw := strings.TrimSpace(s.githubAuthBaseURL); raw != "" {
		return raw
	}
	return ghAuthorizeURL
}

func (s *Server) githubTokenEndpoint() string {
	if raw := strings.TrimSpace(s.githubTokenURL); raw != "" {
		return raw
	}
	return ghTokenURL
}

func (s *Server) githubAPIEndpoint(p string) string {
	base := strings.TrimRight(strings.TrimSpace(s.githubAPIBaseURL), "/")
	if base == "" {
		base = ghDefaultAPIBase
	}
	return base + p
}

func (s *Server) githubAuthURL(state, codeChallenge string) string {
	q := url.Values{}
	q.Set("client_id", s.githubClientID)
	q.Set("redirect_uri", s.githubRedirectURI())
	q.Set("scope", "read:user user:email")
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	return s.githubAuthorizeEndpoint() + "?" + q.Encode()
}

type ghOAuthPending struct {
	State    string
	Verifier string
	Next     string
	Exp      int64
}

func signGHOAuth(key []byte, state, verifier, next string, exp time.Time) string {
	payload := "gh\n" + state + "\n" + verifier + "\n" + next + "\n" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func openGHOAuth(key []byte, raw string, now time.Time) (ghOAuthPending, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return ghOAuthPending{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return ghOAuthPending{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ghOAuthPending{}, false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return ghOAuthPending{}, false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) != 5 || fields[0] != "gh" {
		return ghOAuthPending{}, false
	}
	exp, err := strconv.ParseInt(fields[4], 10, 64)
	if err != nil || now.Unix() > exp {
		return ghOAuthPending{}, false
	}
	pending := ghOAuthPending{
		State:    fields[1],
		Verifier: fields[2],
		Next:     fields[3],
		Exp:      exp,
	}
	if pending.State == "" || len(pending.Verifier) < 32 {
		return ghOAuthPending{}, false
	}
	checked, ok := safeNext(pending.Next)
	if !ok || checked != pending.Next {
		return ghOAuthPending{}, false
	}
	return pending, true
}

func (s *Server) setGHOAuthCookie(w http.ResponseWriter, r *http.Request, state, verifier, next string) {
	exp := time.Now().Add(oauthLifetime)
	http.SetCookie(w, &http.Cookie{
		Name:     ghOAuthCookie,
		Value:    signGHOAuth(s.sessionKey(), state, verifier, next, exp),
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(oauthLifetime / time.Second),
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearGHOAuthCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     ghOAuthCookie,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) peekGHOAuthState(r *http.Request) (ghOAuthPending, bool) {
	c, err := r.Cookie(ghOAuthCookie)
	if err != nil || c.Value == "" {
		return ghOAuthPending{}, false
	}
	return openGHOAuth(s.sessionKey(), c.Value, time.Now())
}

func (s *Server) takeGHOAuthState(r *http.Request, state string) (ghOAuthPending, bool) {
	if state == "" || len(state) > 128 {
		return ghOAuthPending{}, false
	}
	pending, ok := s.peekGHOAuthState(r)
	if !ok || len(pending.State) != len(state) {
		return ghOAuthPending{}, false
	}
	if subtle.ConstantTimeCompare([]byte(pending.State), []byte(state)) != 1 {
		return ghOAuthPending{}, false
	}
	return pending, true
}

func (s *Server) startGitHubOAuth(w http.ResponseWriter, r *http.Request, next string) {
	if !s.hasGitHubAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "GitHub sign-in is not configured.", next)
		return
	}
	state, err := randomOAuthToken()
	if err != nil {
		s.fail(w, err)
		return
	}
	verifier, err := randomPKCEVerifier()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.setGHOAuthCookie(w, r, state, verifier, next)
	redirectTo(w, r, s.githubAuthURL(state, oauthPKCEChallengeS256(verifier)))
}

func (s *Server) authGitHubStart(w http.ResponseWriter, r *http.Request) {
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
		dest := s.oauthRedirectURI() + "/auth/github/start?next=" + url.QueryEscape(next)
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
	s.startGitHubOAuth(w, r, next)
}

func (s *Server) authGitHubCallback(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !s.onAppHost(r) {
		s.writeOAuthError(w, http.StatusBadRequest, "GitHub sign-in must finish on the app host.", "/app/dashboard")
		return
	}
	retryNext := "/app/dashboard"
	if peek, ok := s.peekGHOAuthState(r); ok && peek.Next != "" {
		retryNext = peek.Next
	}
	// Always clear the OAuth state cookie so every authorization callback is single-use.
	s.clearGHOAuthCookie(w, r)

	if !s.hasGitHubAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "GitHub sign-in is not configured.", retryNext)
		return
	}

	q := r.URL.Query()
	if q.Get("error") != "" {
		s.writeOAuthError(w, http.StatusUnauthorized, "GitHub did not sign you in.", retryNext)
		return
	}
	state := strings.TrimSpace(q.Get("state"))
	code := strings.TrimSpace(q.Get("code"))
	pending, ok := s.takeGHOAuthState(r, state)
	if !ok || code == "" {
		s.writeOAuthError(w, http.StatusUnauthorized, "GitHub sign-in expired or could not be verified. Please try again.", retryNext)
		return
	}

	var (
		id  verifiedIdentity
		err error
	)
	if s.githubIdentityVerify != nil {
		id, err = s.githubIdentityVerify(r.Context(), code, pending.Verifier)
		if err == nil {
			id.Email = strings.ToLower(strings.TrimSpace(id.Email))
			// GitHub OAuth never asserts corporate IdP ownership.
			id.Provider = ""
			id.Subject = ""
			id.Domain = ""
		}
	} else {
		var accessToken string
		accessToken, err = s.exchangeGitHubCode(r.Context(), code, pending.Verifier)
		if err == nil {
			id, err = s.fetchGitHubIdentity(r.Context(), accessToken)
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, errGitHubSignInOff):
			s.writeOAuthError(w, http.StatusServiceUnavailable, "GitHub sign-in is not configured.", pending.Next)
		case errors.Is(err, errGitHubEmailUnverified):
			s.writeOAuthError(w, http.StatusForbidden, "Your GitHub account needs a verified email address to sign in. Verify an email in GitHub settings, or sign in with Google or Microsoft.", pending.Next)
		default:
			s.writeOAuthError(w, http.StatusUnauthorized, "GitHub did not sign you in.", pending.Next)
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

func (s *Server) ghHTTP() *http.Client {
	if s.githubHTTPClient != nil {
		return s.githubHTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (s *Server) exchangeGitHubCode(ctx context.Context, code, verifier string) (string, error) {
	if !s.hasGitHubAuth() {
		return "", errGitHubSignInOff
	}
	form := url.Values{}
	form.Set("client_id", s.githubClientID)
	form.Set("client_secret", s.githubClientSecret)
	form.Set("code", code)
	form.Set("redirect_uri", s.githubRedirectURI())
	if verifier != "" {
		form.Set("code_verifier", verifier)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.githubTokenEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "23step")

	resp, err := s.ghHTTP().Do(req)
	if err != nil {
		return "", fmt.Errorf("github token exchange: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", fmt.Errorf("read github token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github token endpoint returned HTTP %d", resp.StatusCode)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", fmt.Errorf("decode github token response: %w", err)
	}
	if body.Error != "" || strings.TrimSpace(body.AccessToken) == "" {
		return "", errors.New("github token response missing access_token")
	}
	return strings.TrimSpace(body.AccessToken), nil
}

func (s *Server) fetchGitHubIdentity(ctx context.Context, accessToken string) (verifiedIdentity, error) {
	// 1. Fetch verified emails from /user/emails (authoritative verification source).
	emailsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, s.githubAPIEndpoint("/user/emails"), nil)
	if err != nil {
		return verifiedIdentity{}, err
	}
	emailsReq.Header.Set("Authorization", "Bearer "+accessToken)
	emailsReq.Header.Set("Accept", "application/vnd.github+json")
	emailsReq.Header.Set("User-Agent", "23step")

	emailsResp, err := s.ghHTTP().Do(emailsReq)
	if err != nil {
		return verifiedIdentity{}, fmt.Errorf("github emails fetch: %w", err)
	}
	defer emailsResp.Body.Close()
	emailsRaw, err := io.ReadAll(io.LimitReader(emailsResp.Body, 256<<10))
	if err != nil {
		return verifiedIdentity{}, fmt.Errorf("read github emails: %w", err)
	}
	if emailsResp.StatusCode != http.StatusOK {
		return verifiedIdentity{}, fmt.Errorf("github emails endpoint returned HTTP %d", emailsResp.StatusCode)
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal(emailsRaw, &emails); err != nil {
		return verifiedIdentity{}, fmt.Errorf("decode github emails: %w", err)
	}
	selectedEmail := ""
	fallbackVerified := ""
	for _, item := range emails {
		if !item.Verified {
			continue
		}
		addr := strings.ToLower(strings.TrimSpace(item.Email))
		if !strings.Contains(addr, "@") {
			continue
		}
		if item.Primary {
			selectedEmail = addr
			break
		}
		if fallbackVerified == "" && !strings.HasSuffix(addr, "@users.noreply.github.com") {
			fallbackVerified = addr
		}
	}
	if selectedEmail == "" {
		selectedEmail = fallbackVerified
	}
	if selectedEmail == "" {
		for _, item := range emails {
			if item.Verified {
				addr := strings.ToLower(strings.TrimSpace(item.Email))
				if strings.Contains(addr, "@") {
					selectedEmail = addr
					break
				}
			}
		}
	}
	if selectedEmail == "" {
		return verifiedIdentity{}, errGitHubEmailUnverified
	}

	// 2. Best-effort profile lookup for display name and avatar URL.
	name := ""
	avatar := ""
	userReq, uerr := http.NewRequestWithContext(ctx, http.MethodGet, s.githubAPIEndpoint("/user"), nil)
	if uerr == nil {
		userReq.Header.Set("Authorization", "Bearer "+accessToken)
		userReq.Header.Set("Accept", "application/vnd.github+json")
		userReq.Header.Set("User-Agent", "23step")
		if userResp, derr := s.ghHTTP().Do(userReq); derr == nil {
			defer userResp.Body.Close()
			if userResp.StatusCode == http.StatusOK {
				if userRaw, rerr := io.ReadAll(io.LimitReader(userResp.Body, 256<<10)); rerr == nil {
					var profile struct {
						Name      string `json:"name"`
						Login     string `json:"login"`
						AvatarURL string `json:"avatar_url"`
					}
					if json.Unmarshal(userRaw, &profile) == nil {
						name = cleanDisplayName(profile.Name)
						if name == "" {
							name = cleanDisplayName(profile.Login)
						}
						if allowedAvatarURL(profile.AvatarURL) {
							avatar = profile.AvatarURL
						}
					}
				}
			}
		}
	}

	// GitHub OAuth maps to personal/invited org resolution (never asserts corporate IdP ownership).
	return verifiedIdentity{
		Email:   selectedEmail,
		Name:    name,
		Picture: avatar,
	}, nil
}

// Attribution keys preserved across landing-page -> /auth/start -> OAuth callback.
var attributionKeys = []string{
	"utm_source",
	"utm_medium",
	"utm_campaign",
	"utm_term",
	"utm_content",
	"ref",
	"src_cta",
}

func cleanAttributionValue(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if len(v) > 96 {
		v = v[:96]
	}
	var b strings.Builder
	b.Grow(len(v))
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '/' || c == ':' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (s *Server) captureAttributionCookie(w http.ResponseWriter, r *http.Request) {
	if r == nil || r.URL == nil {
		return
	}
	q := r.URL.Query()
	vals := url.Values{}
	for _, k := range attributionKeys {
		if clean := cleanAttributionValue(q.Get(k)); clean != "" {
			vals.Set(k, clean)
		}
	}
	if len(vals) == 0 {
		return
	}
	encoded := vals.Encode()
	if len(encoded) > 512 {
		encoded = encoded[:512]
	}
	http.SetCookie(w, &http.Cookie{
		Name:     attrCookieName,
		Value:    encoded,
		Path:     "/",
		Expires:  time.Now().Add(attrLifetime),
		MaxAge:   int(attrLifetime / time.Second),
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) consumeAttributionCookie(w http.ResponseWriter, r *http.Request) string {
	if r == nil {
		return ""
	}
	c, err := r.Cookie(attrCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:     attrCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
	parsed, err := url.ParseQuery(c.Value)
	if err != nil {
		return ""
	}
	clean := url.Values{}
	for _, k := range attributionKeys {
		if v := cleanAttributionValue(parsed.Get(k)); v != "" {
			clean.Set(k, v)
		}
	}
	return clean.Encode()
}
