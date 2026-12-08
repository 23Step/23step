package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

const (
	oauthCookie   = "step23_oauth"
	oauthLifetime = 10 * time.Minute
	// oauthRedirectURI is the Google client's only authorized redirect.
	// It has no path, so the ID token comes back to the app host root.
	defaultOAuthRedirect = "https://app.23step.com"
)

// browserHTML is a navigation from a browser. API, JSON, and MCP clients
// are not navigations: they keep the 401 JSON response.
func browserHTML(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.Header.Get("Authorization") != "" {
		return false
	}
	if wantsJSON(r) {
		return false
	}
	return wantsHTML(r)
}

func (s *Server) onAppHost(r *http.Request) bool {
	if s.serveApp {
		return true
	}
	appHost := urlHostname(s.appURL)
	return appHost != "" && requestHostname(r) == appHost
}

// oauthRedirectURI is the exact redirect registered on the Google client.
func (s *Server) oauthRedirectURI() string {
	raw := strings.TrimSpace(s.appURL)
	if raw == "" {
		return defaultOAuthRedirect
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return defaultOAuthRedirect
	}
	return u.Scheme + "://" + u.Host
}

// safeNext accepts only a same-site path the app actually serves after login.
// Anything with a scheme, host, or escape is rejected so the return value
// cannot become an open redirect.
func safeNext(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "/app/dashboard", true
	}
	if len(raw) > 2048 || !asciiOK(raw) {
		return "", false
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") {
		return "", false
	}
	pathPart, _, _ := strings.Cut(raw, "?")
	if strings.Contains(pathPart, "://") {
		return "", false
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.IsAbs() || u.Host != "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return "", false
	}
	if !cleanReturnPath(u) {
		return "", false
	}
	if strings.ContainsAny(u.RawQuery, "\\\r\n") {
		return "", false
	}
	if u.RawQuery != "" {
		return u.Path + "?" + u.RawQuery, true
	}
	return u.Path, true
}

func asciiOK(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func cleanReturnPath(u *url.URL) bool {
	if strings.Contains(u.Path, "%") || strings.Contains(u.Path, "..") || strings.Contains(u.Path, "\\") {
		return false
	}
	if path.Clean(u.Path) != u.Path {
		return false
	}
	if u.RawPath != "" {
		dec, err := url.PathUnescape(u.RawPath)
		if err != nil || strings.Contains(dec, "..") || strings.Contains(dec, "\\") || strings.Contains(dec, "//") {
			return false
		}
		if path.Clean(dec) != u.Path {
			return false
		}
	}
	switch {
	case u.Path == "/app" || u.Path == "/demo" || u.Path == "/status" || u.Path == "/app/account" || u.Path == "/app/organization" || u.Path == "/app/billing" || u.Path == "/app/billing/enterprise" || u.Path == "/app/keys/new" || u.Path == "/app/sessions" || u.Path == "/app/runs" || u.Path == "/app/steps" || u.Path == "/app/launch" || u.Path == "/app/dashboard" || u.Path == "/app/brain" || u.Path == "/app/settings" || u.Path == "/app/onboarding" || u.Path == "/app/admin" || u.Path == "/app/marketplace" || u.Path == "/app/plugins" || u.Path == "/oauth/authorize" || u.Path == "/oauth/device":
		return true
	case strings.HasPrefix(u.Path, "/app/marketplace/"):
		return strings.TrimPrefix(u.Path, "/app/marketplace/") != ""
	case strings.HasPrefix(u.Path, "/app/plugins/"):
		return strings.TrimPrefix(u.Path, "/app/plugins/") != ""
	case stepOpenPath(u.Path) || sessionOpenPath(u.Path):
		return true
	case strings.HasPrefix(u.Path, "/s/"):
		return strings.TrimPrefix(u.Path, "/s/") != ""
	case strings.HasPrefix(u.Path, "/invite/"):
		return tenant.ValidOrgInviteToken(strings.TrimPrefix(u.Path, "/invite/"))
	case pluginShortLinkPath(u.Path):
		return true
	default:
		return false
	}
}

func pluginShortLinkPath(p string) bool {
	for _, pref := range []string{"/c/", "/r/", "/l/", "/e/", "/d/", "/p/", "/b/", "/a/", "/t/", "/w/", "/f/", "/g/", "/n/", "/k/"} {
		if strings.HasPrefix(p, pref) {
			return strings.TrimPrefix(p, pref) != ""
		}
	}
	return false
}

func (s *Server) hasBrowserSession(r *http.Request) bool {
	if s.sessionEmail(r) != "" {
		return true
	}
	if keyID := s.tokenSessionKeyID(r); keyID != "" && s.accounts != nil {
		if _, err := s.accounts.ResolveKeyByID(r.Context(), keyID); err == nil {
			return true
		}
	}
	return false
}

func (s *Server) redirectBrowserHome(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) || !browserHTML(r) {
		return false
	}
	next := "/app/dashboard"
	if r.URL.Query().Has("next") {
		n, ok := safeNext(r.URL.Query().Get("next"))
		if !ok {
			s.writeOAuthError(w, http.StatusBadRequest, "That return link is not allowed.", "/app/dashboard")
			return true
		}
		next = n
	}
	if !s.onAppHost(r) {
		if s.hasBrowserSession(r) {
			redirectTo(w, r, s.oauthRedirectURI()+"/app/dashboard")
			return true
		}
		redirectTo(w, r, s.oauthRedirectURI()+"/auth/start?next="+url.QueryEscape(next))
		return true
	}
	if s.hasBrowserSession(r) {
		redirectTo(w, r, next)
		return true
	}
	if r.URL.Query().Get("error") != "" {
		s.writeOAuthError(w, http.StatusUnauthorized, "Google did not sign you in.", next)
		return true
	}
	if !s.hasAnyOAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "Sign-in is not configured.", next)
		return true
	}
	if !s.hasGoogleAuth() {
		count := 0
		if s.hasMicrosoftAuth() {
			count++
		}
		if s.hasGitHubAuth() {
			count++
		}
		if s.hasOIDCAuth() {
			count++
		}
		if s.hasLocalAuth() {
			count++
		}
		switch {
		case count > 1:
			s.writeAuthChooser(w, r, next)
		case s.hasMicrosoftAuth():
			redirectTo(w, r, "/auth/microsoft/start?next="+url.QueryEscape(next))
		case s.hasGitHubAuth():
			redirectTo(w, r, "/auth/github/start?next="+url.QueryEscape(next))
		case s.hasOIDCAuth():
			redirectTo(w, r, "/auth/oidc/start?next="+url.QueryEscape(next))
		case s.hasLocalAuth():
			redirectTo(w, r, "/auth/local?next="+url.QueryEscape(next))
		default:
			s.writeOAuthError(w, http.StatusUnauthorized, "Authentication proxy header is missing.", next)
		}
		return true
	}
	if r.Method == http.MethodHead {
		redirectTo(w, r, "/auth/start?next="+url.QueryEscape(next))
		return true
	}
	s.writeOAuthBootstrap(w, r, next)
	return true
}

// beginBrowserLogin sends an unsigned HTML navigation into the sign-in flow.
// The API host only redirects to the app host. The app host starts OAuth or shows the chooser.
func (s *Server) beginBrowserLogin(w http.ResponseWriter, r *http.Request, next string) bool {
	if !browserHTML(r) || s.hasBrowserSession(r) {
		return false
	}
	dest, ok := safeNext(next)
	if !ok {
		s.writeOAuthError(w, http.StatusBadRequest, "That return link is not allowed.", "/app/dashboard")
		return true
	}
	if !s.onAppHost(r) {
		redirectTo(w, r, s.oauthRedirectURI()+"/auth/start?next="+url.QueryEscape(dest))
		return true
	}
	redirectTo(w, r, "/auth/start?next="+url.QueryEscape(dest))
	return true
}

func (s *Server) authStart(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	s.captureAttributionCookie(w, r)
	rawNext := r.URL.Query().Get("next")
	if strings.TrimSpace(rawNext) == "" {
		planParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("plan")))
		if planParam == "pro" || planParam == "team" {
			rawNext = "/app/billing?plan=" + planParam
			if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("interval")), "annual") {
				rawNext += "&interval=annual"
			}
		}
	}
	next, ok := safeNext(rawNext)
	if !ok {
		s.writeOAuthError(w, http.StatusBadRequest, "That return link is not allowed.", "/app/dashboard")
		return
	}
	provider := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("provider")))
	if !s.onAppHost(r) {
		dest := s.oauthRedirectURI() + "/auth/start?next=" + url.QueryEscape(next)
		if provider == "google" || provider == "microsoft" || provider == "github" || provider == "oidc" || provider == "local" {
			dest += "&provider=" + provider
		}
		redirectTo(w, r, dest)
		return
	}
	if s.sessionEmail(r) != "" {
		redirectTo(w, r, next)
		return
	}
	switch provider {
	case "google":
		s.startGoogleOAuth(w, r, next)
		return
	case "microsoft":
		s.startMicrosoftOAuth(w, r, next)
		return
	case "github":
		s.startGitHubOAuth(w, r, next)
		return
	case "oidc":
		s.startGenericOIDC(w, r, next)
		return
	case "local":
		if !s.hasLocalAuth() {
			s.writeOAuthError(w, http.StatusServiceUnavailable, "Local sign-in is not configured.", next)
			return
		}
		redirectTo(w, r, "/auth/local?next="+url.QueryEscape(next))
		return
	case "":
	default:
		s.writeOAuthError(w, http.StatusBadRequest, "Unsupported sign-in provider.", next)
		return
	}
	hasGoogle := s.hasGoogleAuth()
	hasMicrosoft := s.hasMicrosoftAuth()
	hasGitHub := s.hasGitHubAuth()
	hasOIDC := s.hasOIDCAuth()
	hasLocal := s.hasLocalAuth()
	count := 0
	if hasGoogle {
		count++
	}
	if hasMicrosoft {
		count++
	}
	if hasGitHub {
		count++
	}
	if hasOIDC {
		count++
	}
	if hasLocal {
		count++
	}
	switch {
	case count > 1:
		s.writeAuthChooser(w, r, next)
	case hasGoogle:
		s.startGoogleOAuth(w, r, next)
	case hasMicrosoft:
		s.startMicrosoftOAuth(w, r, next)
	case hasGitHub:
		s.startGitHubOAuth(w, r, next)
	case hasOIDC:
		s.startGenericOIDC(w, r, next)
	case hasLocal:
		redirectTo(w, r, "/auth/local?next="+url.QueryEscape(next))
	case s.hasAuthProxy():
		s.writeOAuthError(w, http.StatusUnauthorized, "Authentication proxy header is missing.", next)
	default:
		s.writeOAuthError(w, http.StatusServiceUnavailable, "Sign-in is not configured.", next)
	}
}

func (s *Server) authGoogleStart(w http.ResponseWriter, r *http.Request) {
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
		dest := s.oauthRedirectURI() + "/auth/google/start?next=" + url.QueryEscape(next)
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
	s.startGoogleOAuth(w, r, next)
}

func (s *Server) startGoogleOAuth(w http.ResponseWriter, r *http.Request, next string) {
	if !s.hasGoogleAuth() {
		s.writeOAuthError(w, http.StatusServiceUnavailable, "Sign-in is not configured.", next)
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
	s.setOAuthCookie(w, r, state, nonce, next)
	redirectTo(w, r, s.googleAuthURL(state, nonce))
}

func (s *Server) googleAuthURL(state, nonce string) string {
	q := url.Values{}
	q.Set("client_id", s.googleClientID)
	q.Set("redirect_uri", s.oauthRedirectURI())
	q.Set("response_type", "id_token")
	q.Set("response_mode", "fragment")
	q.Set("scope", "openid email profile")
	q.Set("prompt", "select_account")
	q.Set("nonce", nonce)
	q.Set("state", state)
	return "https://accounts.google.com/o/oauth2/v2/auth?" + q.Encode()
}

func randomOAuthToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

type oauthPending struct {
	State string
	Nonce string
	Next  string
	Exp   int64
}

func signOAuth(key []byte, state, nonce, next string, exp time.Time) string {
	payload := state + "\n" + nonce + "\n" + next + "\n" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func openOAuth(key []byte, raw string, now time.Time) (oauthPending, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return oauthPending{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return oauthPending{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return oauthPending{}, false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return oauthPending{}, false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) != 4 {
		return oauthPending{}, false
	}
	exp, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || now.Unix() > exp {
		return oauthPending{}, false
	}
	pending := oauthPending{State: fields[0], Nonce: fields[1], Next: fields[2], Exp: exp}
	if pending.State == "" || pending.Nonce == "" {
		return oauthPending{}, false
	}
	checked, ok := safeNext(pending.Next)
	if !ok || checked != pending.Next {
		return oauthPending{}, false
	}
	return pending, true
}

func (s *Server) setOAuthCookie(w http.ResponseWriter, r *http.Request, state, nonce, next string) {
	exp := time.Now().Add(oauthLifetime)
	http.SetCookie(w, &http.Cookie{
		Name:     oauthCookie,
		Value:    signOAuth(s.sessionKey(), state, nonce, next, exp),
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(oauthLifetime / time.Second),
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearOAuthCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func cookieSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// takeOAuthState checks the signed cookie against the state Google returned.
func (s *Server) takeOAuthState(r *http.Request, state string) (oauthPending, bool) {
	if state == "" || len(state) > 128 {
		return oauthPending{}, false
	}
	c, err := r.Cookie(oauthCookie)
	if err != nil || c.Value == "" {
		return oauthPending{}, false
	}
	pending, ok := openOAuth(s.sessionKey(), c.Value, time.Now())
	if !ok || len(pending.State) != len(state) {
		return oauthPending{}, false
	}
	if subtle.ConstantTimeCompare([]byte(pending.State), []byte(state)) != 1 {
		return oauthPending{}, false
	}
	return pending, true
}

func nonceMatches(expected, got string) bool {
	if expected == "" || got == "" || len(expected) != len(got) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(got)) == 1
}

func redirectTo(w http.ResponseWriter, r *http.Request, dest string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, dest, http.StatusFound)
}

func loginCSP() string {
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' " + smartlookScriptSrc + "; connect-src 'self' " + smartlookConnectSrc + "; base-uri 'none'"
}

func (s *Server) humanSignInRequired(action string) string {
	var names []string
	if s.hasGoogleAuth() {
		names = append(names, "Google")
	}
	if s.hasMicrosoftAuth() {
		names = append(names, "Microsoft")
	}
	if s.hasGitHubAuth() {
		names = append(names, "GitHub")
	}
	if s.hasOIDCAuth() {
		names = append(names, s.oidcDisplayName())
	}
	if s.hasLocalAuth() {
		names = append(names, "local account")
	}
	switch len(names) {
	case 0:
		return "Sign-in is required to " + action
	case 1:
		return names[0] + " sign-in is required to " + action
	case 2:
		return names[0] + " or " + names[1] + " sign-in is required to " + action
	default:
		return "Interactive sign-in is required to " + action
	}
}

func (s *Server) writeOAuthBootstrap(w http.ResponseWriter, r *http.Request, next string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", loginCSP())
	w.WriteHeader(http.StatusOK)
	view := s.oauthView(next, "")
	if r != nil {
		view["Header"] = s.pageHeader(r, "")
	}
	_ = oauthBootstrapTmpl.Execute(w, view)
}

func (s *Server) writeAuthChooser(w http.ResponseWriter, r *http.Request, next string) {
	if _, ok := safeNext(next); !ok {
		next = "/app/dashboard"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", loginCSP())
	w.WriteHeader(http.StatusOK)
	view := s.oauthView(next, "")
	view["Header"] = s.pageHeader(r, "")
	_ = authChooserTmpl.Execute(w, view)
}

func (s *Server) writeOAuthError(w http.ResponseWriter, code int, message, next string) {
	if _, ok := safeNext(next); !ok {
		next = "/app/dashboard"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", loginCSP())
	w.WriteHeader(code)
	_ = oauthErrorTmpl.Execute(w, s.oauthView(next, message))
}

const googleLogoSVG = `<svg class="google-logo" width="20" height="20" viewBox="0 0 24 24" aria-hidden="true">` +
	`<path fill="#4285F4" d="M22.56 12.25c0-.78-.07-1.53-.2-2.25H12v4.26h5.92c-.26 1.37-1.04 2.53-2.21 3.31v2.77h3.57c2.08-1.92 3.28-4.74 3.28-8.09z"/>` +
	`<path fill="#34A853" d="M12 23c2.97 0 5.46-.98 7.28-2.66l-3.57-2.77c-.98.66-2.23 1.06-3.71 1.06-2.86 0-5.29-1.93-6.16-4.53H2.18v2.84C3.99 20.53 7.7 23 12 23z"/>` +
	`<path fill="#FBBC05" d="M5.84 14.09c-.22-.66-.35-1.36-.35-2.09s.13-1.43.35-2.09V7.07H2.18C1.43 8.55 1 10.22 1 12s.43 3.45 1.18 4.93l2.85-2.22.81-.62z"/>` +
	`<path fill="#EA4335" d="M12 5.38c1.62 0 3.06.56 4.21 1.64l3.15-3.15C17.45 2.09 14.97 1 12 1 7.7 1 3.99 3.47 2.18 7.07l3.66 2.84c.87-2.6 3.3-4.53 6.16-4.53z"/>` +
	`</svg>`

const microsoftLogoSVG = `<svg class="microsoft-logo" width="20" height="20" viewBox="0 0 21 21" aria-hidden="true">` +
	`<rect x="1" y="1" width="9" height="9" fill="#f25022"/>` +
	`<rect x="11" y="1" width="9" height="9" fill="#7fba00"/>` +
	`<rect x="1" y="11" width="9" height="9" fill="#00a4ef"/>` +
	`<rect x="11" y="11" width="9" height="9" fill="#ffb900"/>` +
	`</svg>`

func (s *Server) oauthView(next, message string) map[string]any {
	encoded, _ := json.Marshal(next)
	hasGoogle := s.hasGoogleAuth()
	hasMicrosoft := s.hasMicrosoftAuth()
	hasGitHub := s.hasGitHubAuth()
	hasOIDC := s.hasOIDCAuth()
	hasLocal := s.hasLocalAuth()
	multiAuth := 0
	if hasGoogle {
		multiAuth++
	}
	if hasMicrosoft {
		multiAuth++
	}
	if hasGitHub {
		multiAuth++
	}
	if hasOIDC {
		multiAuth++
	}
	if hasLocal {
		multiAuth++
	}
	googleHref := "/auth/start?next=" + url.QueryEscape(next)
	if hasGoogle && multiAuth > 1 {
		googleHref = "/auth/google/start?next=" + url.QueryEscape(next)
	}
	return map[string]any{
		"Next":          next,
		"NextJSON":      template.JS(encoded),
		"Retry":         template.URL("/auth/start?next=" + url.QueryEscape(next)),
		"GoogleHref":    template.URL(googleHref),
		"MicrosoftHref": template.URL("/auth/microsoft/start?next=" + url.QueryEscape(next)),
		"GitHubHref":    template.URL("/auth/github/start?next=" + url.QueryEscape(next)),
		"OIDCHref":      template.URL("/auth/oidc/start?next=" + url.QueryEscape(next)),
		"LocalHref":     template.URL("/auth/local?next=" + url.QueryEscape(next)),
		"TokenHref":     template.URL("/auth/token?next=" + url.QueryEscape(next)),
		"HasGoogle":     hasGoogle,
		"HasMicrosoft":  hasMicrosoft,
		"HasGitHub":     hasGitHub,
		"HasOIDC":       hasOIDC,
		"HasLocal":      hasLocal,
		"HasMultiAuth":  multiAuth > 1,
		"OIDCName":      s.oidcDisplayName(),
		"Message":       message,
		"Header":        appHeader("", "", ""),
		"GoogleLogo":    template.HTML(googleLogoSVG),
		"MicrosoftLogo": template.HTML(microsoftLogoSVG),
		"GitHubLogo":    template.HTML(githubLogoSVG),
	}
}

func (s *Server) tokenSignInPage(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	next, ok := safeNext(r.URL.Query().Get("next"))
	if !ok {
		s.writeTokenLogin(w, r, http.StatusBadRequest, "/app/dashboard", "That return link is not allowed.")
		return
	}
	if !s.onAppHost(r) && strings.TrimSpace(s.appURL) != "" {
		redirectTo(w, r, s.oauthRedirectURI()+"/auth/token?next="+url.QueryEscape(next))
		return
	}
	s.writeTokenLogin(w, r, http.StatusOK, next, "")
}

func (s *Server) authToken(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site token sign-in is not allowed")
		return
	}
	rawToken := ""
	rawNext := r.URL.Query().Get("next")
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		rawToken = strings.TrimSpace(h[7:])
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	isJSON := strings.Contains(ct, "json")
	isForm := strings.Contains(ct, "application/x-www-form-urlencoded")
	if isJSON {
		var body struct {
			Token string `json:"token"`
			Next  string `json:"next"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		if rawToken == "" {
			rawToken = strings.TrimSpace(body.Token)
		}
		if body.Next != "" {
			rawNext = body.Next
		}
	} else if isForm || rawToken == "" {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err == nil {
			if rawToken == "" {
				rawToken = strings.TrimSpace(r.PostFormValue("token"))
			}
			if v := r.PostFormValue("next"); v != "" {
				rawNext = v
			}
		}
	}
	htmlResp := isForm && wantsHTML(r) && !wantsJSON(r)
	next, ok := safeNext(rawNext)
	if !ok {
		if htmlResp {
			s.writeTokenLogin(w, r, http.StatusBadRequest, "/app/dashboard", "That return link is not allowed.")
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid return path")
		return
	}
	if rawToken == "" {
		if htmlResp {
			s.writeTokenLogin(w, r, http.StatusBadRequest, next, "Enter an API token with the ui scope.")
			return
		}
		writeErr(w, http.StatusBadRequest, "token is required")
		return
	}
	p, err := s.accounts.ResolveKey(r.Context(), rawToken)
	if errors.Is(err, tenant.ErrAPIKeysDisabled) {
		if htmlResp {
			s.writeTokenLogin(w, r, http.StatusForbidden, next, "Static API keys are disabled by your organization admin. Sign in with Google or Microsoft instead.")
			return
		}
		writeErr(w, http.StatusForbidden, "API keys are disabled by organization policy; sign in with OAuth instead")
		return
	}
	if errors.Is(err, tenant.ErrNotFound) || p.Legacy || p.KeyID == "" {
		if htmlResp {
			s.writeTokenLogin(w, r, http.StatusUnauthorized, next, "Invalid, expired, or revoked API token.")
			return
		}
		writeErr(w, http.StatusUnauthorized, "invalid api token")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if !p.Has(tenant.ScopeUI) {
		if htmlResp {
			s.writeTokenLogin(w, r, http.StatusForbidden, next, "This API token does not have the ui scope. Create a key with the ui scope in Account.")
			return
		}
		writeErr(w, http.StatusForbidden, "api token requires ui scope")
		return
	}
	email := strings.ToLower(strings.TrimSpace(p.Email))
	if email == "" {
		if org, oerr := s.accounts.Org(r.Context(), p.OrgID); oerr == nil {
			email = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	if email == "" || !s.accounts.IsMember(r.Context(), p.OrgID, email) {
		if htmlResp {
			s.writeTokenLogin(w, r, http.StatusUnauthorized, next, "Account is not enabled in this organization.")
			return
		}
		writeErr(w, http.StatusUnauthorized, "invalid api token")
		return
	}
	s.setTokenSession(w, r, p.KeyID)
	if _, err := r.Cookie(oauthCookie); err == nil {
		s.clearOAuthCookie(w, r)
	}
	if htmlResp {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"email":  email,
		"org_id": p.OrgID,
		"key_id": p.KeyID,
		"next":   next,
	})
}

func (s *Server) writeTokenLogin(w http.ResponseWriter, r *http.Request, code int, next, message string) {
	if _, ok := safeNext(next); !ok {
		next = "/app/dashboard"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", loginCSP())
	w.WriteHeader(code)
	view := s.oauthView(next, message)
	view["Header"] = s.pageHeader(r, "")
	_ = tokenLoginTmpl.Execute(w, view)
}

var oauthBootstrapTmpl = template.Must(template.New("oauth-boot").Parse(insertSmartlook(strings.Replace(oauthBootstrapHTML, "__APP_HEAD__", appHeadLinks, 1))))

var authChooserTmpl = template.Must(template.New("auth-chooser").Parse(insertSmartlook(strings.Replace(authChooserHTML, "__APP_HEAD__", appHeadLinks, 1))))

var oauthErrorTmpl = template.Must(template.New("oauth-err").Parse(insertSmartlook(strings.Replace(oauthErrorHTML, "__APP_HEAD__", appHeadLinks, 1))))

var tokenLoginTmpl = template.Must(template.New("token-login").Parse(insertSmartlook(strings.Replace(tokenLoginHTML, "__APP_HEAD__", appHeadLinks, 1))))

const oauthBootstrapHTML = `<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<title>Sign in · 23step</title>
__APP_HEAD__
</head>
<body class="gate-page">
{{.Header}}
<main class="gate">
  {{if .HasMultiAuth}}
  <section class="card" id="chooser">
    <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
    <h1>Sign in</h1>
    <p class="muted gate-sub">Continue with your work or personal account to open your workspace.</p>
    <div class="gate-actions">
      {{if .HasGoogle}}<p class="gate-primary"><a class="btn-google" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Continue with Google</span></a></p>{{end}}
      {{if .HasGitHub}}<p class="gate-primary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Continue with GitHub</span></a></p>{{end}}
      {{if .HasMicrosoft}}<p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Continue with Microsoft</span></a></p>{{end}}
      {{if .HasOIDC}}<p class="gate-primary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Continue with {{.OIDCName}}</span></a></p>{{end}}
      {{if .HasLocal}}<p class="gate-primary"><a class="btn-microsoft" href="{{.LocalHref}}"><span>Sign in with Email &amp; Password</span></a></p>{{end}}
    </div>
    <div class="ai-token-auth" data-agent-auth="api-token">
      <a href="{{.TokenHref}}" tabindex="-1">Sign in with API token</a>
      <form class="token-signin-form" method="post" action="/auth/token">
        <input type="hidden" name="next" value="{{.Next}}">
        <label for="api-token-chooser">Sign in with API token (ui scope)</label>
        <input type="password" id="api-token-chooser" name="token" placeholder="st_... (with ui scope)" autocomplete="off" data-sl="mask" aria-label="API token" tabindex="-1" required>
        <button type="submit" tabindex="-1">Sign in with token</button>
      </form>
    </div>
  </section>
  {{end}}
  <section class="card" id="working"{{if .HasMultiAuth}} hidden{{end}}>
    <div class="gate-badges" aria-hidden="true">
      <span class="gate-mark"><img src="/app/mark.png" width="28" height="28" alt=""></span>
      <span class="gate-connector"></span>
      <span class="gate-google-badge">{{.GoogleLogo}}</span>
    </div>
    <h1>Signing in</h1>
    <p class="muted gate-sub">Continue with Google to open your workspace.</p>
    <div class="ai-token-auth" data-agent-auth="api-token">
      <a href="{{.TokenHref}}" tabindex="-1">Sign in with API token</a>
    </div>
  </section>
  <section class="card" id="err" hidden>
    <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
    <h1 id="err-title">Sign-in did not finish</h1>
    <p class="muted gate-sub" id="err-msg">Google did not sign you in. Nothing was changed.</p>
    <div class="gate-actions">
      <p class="gate-primary" id="err-prod-wrap" hidden><a class="btn" id="err-prod-link" href="https://app.23step.com/auth/start" rel="noopener">Open 23step Production (app.23step.com) →</a></p>
      <p class="gate-primary"><a class="btn-google" id="retry" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Try again with Google</span></a></p>
      {{if .HasGitHub}}<p class="gate-primary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Continue with GitHub</span></a></p>{{end}}
      {{if .HasMicrosoft}}<p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Continue with Microsoft</span></a></p>{{end}}
    </div>
    <p class="muted gate-help">Need help signing in? Email <a href="mailto:support@23step.com">support@23step.com</a>.</p>
    <div class="ai-token-auth" data-agent-auth="api-token">
      <a href="{{.TokenHref}}" tabindex="-1">Sign in with API token</a>
      <form class="token-signin-form" method="post" action="/auth/token">
        <input type="hidden" name="next" value="{{.Next}}">
        <label for="api-token">Sign in with API token (ui scope)</label>
        <input type="password" id="api-token" name="token" placeholder="st_... (with ui scope)" autocomplete="off" data-sl="mask" aria-label="API token" tabindex="-1" required>
        <button type="submit" tabindex="-1">Sign in with token</button>
      </form>
    </div>
  </section>
</main>
<script>
(function () {
  var next = {{.NextJSON}};
  var chooser = document.getElementById("chooser");
  var working = document.getElementById("working");
  var errBox = document.getElementById("err");
  var errTitle = document.getElementById("err-title");
  var errMsg = document.getElementById("err-msg");
  var errProdWrap = document.getElementById("err-prod-wrap");
  var errProdLink = document.getElementById("err-prod-link");
  var q = new URLSearchParams(location.search);
  var hash = new URLSearchParams((location.hash || "").replace(/^#/, ""));
  var err = hash.get("error") || q.get("error");
  var token = hash.get("id_token");
  var state = hash.get("state");
  function showError(payload) {
    if (payload && payload.code === "preprod_restricted") {
      if (errTitle) errTitle.textContent = "Pre-production environment";
      if (errMsg && typeof payload.error === "string" && payload.error) {
        errMsg.textContent = payload.error;
      }
      if (errProdLink && typeof payload.prod_url === "string" && payload.prod_url.indexOf("https://") === 0) {
        errProdLink.href = payload.prod_url;
      }
      if (errProdWrap) errProdWrap.hidden = false;
    }
    if (chooser) chooser.hidden = true;
    if (working) working.hidden = true;
    if (errBox) errBox.hidden = false;
  }
  if (err) { showError(); return; }
  if (token && state) {
    if (chooser) chooser.hidden = true;
    if (working) working.hidden = false;
    fetch("/auth/google", {
      method: "POST",
      credentials: "same-origin",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({id_token: token, state: state})
    }).then(function (r) {
      return r.json().then(function (b) { return {ok: r.ok, b: b}; });
    }).then(function (res) {
      if (res.ok && res.b && typeof res.b.next === "string" && res.b.next.charAt(0) === "/") {
        if (typeof window.smartlook === "function" && typeof res.b.email === "string" && res.b.email) {
          try { window.smartlook("identify", res.b.email, { email: res.b.email }); } catch (e) {}
        }
        location.replace(res.b.next);
        return;
      }
      showError(res.b);
    }).catch(function () { showError(); });
    return;
  }
  if (chooser) { return; }
  location.replace("/auth/start?next=" + encodeURIComponent(next));
})();
</script>
</body>
</html>
`

const authChooserHTML = `<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<title>Sign in · 23step</title>
__APP_HEAD__
</head>
<body class="gate-page">
{{.Header}}
<main class="gate">
  <section class="card">
    <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
    <h1>Sign in</h1>
    <p class="muted gate-sub">Continue with your work or personal account to open your workspace.</p>
    <div class="gate-actions">
      {{if .HasGoogle}}<p class="gate-primary"><a class="btn-google" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Continue with Google</span></a></p>{{end}}
      {{if .HasGitHub}}<p class="gate-primary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Continue with GitHub</span></a></p>{{end}}
      {{if .HasMicrosoft}}<p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Continue with Microsoft</span></a></p>{{end}}
      {{if .HasOIDC}}<p class="gate-primary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Continue with {{.OIDCName}}</span></a></p>{{end}}
      {{if .HasLocal}}<p class="gate-primary"><a class="btn-microsoft" href="{{.LocalHref}}"><span>Sign in with Email &amp; Password</span></a></p>{{end}}
    </div>
    <div class="ai-token-auth" data-agent-auth="api-token">
      <a href="{{.TokenHref}}" tabindex="-1">Sign in with API token</a>
      <form class="token-signin-form" method="post" action="/auth/token">
        <input type="hidden" name="next" value="{{.Next}}">
        <label for="api-token">Sign in with API token (ui scope)</label>
        <input type="password" id="api-token" name="token" placeholder="st_... (with ui scope)" autocomplete="off" data-sl="mask" aria-label="API token" tabindex="-1" required>
        <button type="submit" tabindex="-1">Sign in with token</button>
      </form>
    </div>
  </section>
</main>
</body>
</html>
`

const oauthErrorHTML = `<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<title>Sign in · 23step</title>
__APP_HEAD__
</head>
<body class="gate-page">
{{.Header}}
<main class="gate">
  <section class="card">
    <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
    <h1>Sign-in did not finish</h1>
    <p class="muted gate-sub">{{.Message}}</p>
    <div class="gate-actions">
      {{if .HasMultiAuth}}
      {{if .HasGoogle}}<p class="gate-primary"><a class="btn-google" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Try again with Google</span></a></p>{{end}}
      {{if .HasGitHub}}<p class="gate-primary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Try again with GitHub</span></a></p>{{end}}
      {{if .HasMicrosoft}}<p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Try again with Microsoft</span></a></p>{{end}}
      {{if .HasOIDC}}<p class="gate-primary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Try again with {{.OIDCName}}</span></a></p>{{end}}
      {{if .HasLocal}}<p class="gate-primary"><a class="btn-microsoft" href="{{.LocalHref}}"><span>Sign in with Email &amp; Password</span></a></p>{{end}}
      {{else if .HasMicrosoft}}
      <p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Try again with Microsoft</span></a></p>
      {{else if .HasGitHub}}
      <p class="gate-primary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Try again with GitHub</span></a></p>
      {{else if .HasOIDC}}
      <p class="gate-primary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Try again with {{.OIDCName}}</span></a></p>
      {{else if .HasLocal}}
      <p class="gate-primary"><a class="btn-microsoft" href="{{.LocalHref}}"><span>Sign in with Email &amp; Password</span></a></p>
      {{else}}
      <p class="gate-primary"><a class="btn-google" href="{{.Retry}}">{{.GoogleLogo}}<span>Try again with Google</span></a></p>
      {{end}}
    </div>
    <p class="muted gate-help">Need help signing in? Email <a href="mailto:support@23step.com">support@23step.com</a>.</p>
    <div class="ai-token-auth" data-agent-auth="api-token">
      <a href="{{.TokenHref}}" tabindex="-1">Sign in with API token</a>
      <form class="token-signin-form" method="post" action="/auth/token">
        <input type="hidden" name="next" value="{{.Next}}">
        <label for="api-token">Sign in with API token (ui scope)</label>
        <input type="password" id="api-token" name="token" placeholder="st_... (with ui scope)" autocomplete="off" data-sl="mask" aria-label="API token" tabindex="-1" required>
        <button type="submit" tabindex="-1">Sign in with token</button>
      </form>
    </div>
  </section>
</main>
</body>
</html>
`

const tokenLoginHTML = `<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<title>Sign in · 23step</title>
__APP_HEAD__
</head>
<body class="gate-page">
{{.Header}}
<main class="gate">
  <section class="card">
    <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
    <h1>Sign in</h1>
    {{if .HasMultiAuth}}
    <p class="muted gate-sub">Continue with your work or personal account to open your workspace.</p>
    <div class="gate-actions">
      {{if .HasGoogle}}<p class="gate-primary"><a class="btn-google" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Continue with Google</span></a></p>{{end}}
      {{if .HasGitHub}}<p class="gate-primary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Continue with GitHub</span></a></p>{{end}}
      {{if .HasMicrosoft}}<p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Continue with Microsoft</span></a></p>{{end}}
      {{if .HasOIDC}}<p class="gate-primary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Continue with {{.OIDCName}}</span></a></p>{{end}}
      {{if .HasLocal}}<p class="gate-primary"><a class="btn-microsoft" href="{{.LocalHref}}"><span>Sign in with Email &amp; Password</span></a></p>{{end}}
    </div>
    {{else if .HasGoogle}}
    <p class="muted gate-sub">Continue with Google to open your workspace.</p>
    <p class="gate-primary"><a class="btn-google" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Continue with Google</span></a></p>
    {{else if .HasMicrosoft}}
    <p class="muted gate-sub">Continue with Microsoft to open your workspace.</p>
    <p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Continue with Microsoft</span></a></p>
    {{else if .HasGitHub}}
    <p class="muted gate-sub">Continue with GitHub to open your workspace.</p>
    <p class="gate-primary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Continue with GitHub</span></a></p>
    {{else if .HasOIDC}}
    <p class="muted gate-sub">Continue with {{.OIDCName}} to open your workspace.</p>
    <p class="gate-primary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Continue with {{.OIDCName}}</span></a></p>
    {{else if .HasLocal}}
    <p class="muted gate-sub">Sign in with your local account to open your workspace.</p>
    <p class="gate-primary"><a class="btn-microsoft" href="{{.LocalHref}}"><span>Sign in with Email &amp; Password</span></a></p>
    {{else}}
    <p class="muted gate-sub">Sign-in is not configured.</p>
    {{end}}
    <div class="ai-token-auth" data-agent-auth="api-token">
      {{if .Message}}<p class="token-signin-err" role="alert">{{.Message}}</p>{{end}}
      <form class="token-signin-form" method="post" action="/auth/token">
        <input type="hidden" name="next" value="{{.Next}}">
        <label for="api-token">Sign in with API token (ui scope)</label>
        <input type="password" id="api-token" name="token" placeholder="st_... (with ui scope)" autocomplete="off" data-sl="mask" aria-label="API token" tabindex="-1" required>
        <button type="submit" tabindex="-1">Sign in with token</button>
      </form>
    </div>
  </section>
</main>
</body>
</html>
`
