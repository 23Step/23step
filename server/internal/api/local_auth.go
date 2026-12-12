package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

func remoteAddrIP(remoteAddr string) (netip.Addr, bool) {
	remoteAddr = strings.TrimSpace(remoteAddr)
	if remoteAddr == "" {
		return netip.Addr{}, false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func (s *Server) hasLocalAuth() bool {
	return s != nil && s.localAuth
}

func (s *Server) hasGoogleAuth() bool {
	return strings.TrimSpace(s.googleClientID) != ""
}

func (s *Server) hasAnyOAuth() bool {
	return s.hasGoogleAuth() || s.hasMicrosoftAuth() || s.hasGitHubAuth() || s.hasOIDCAuth() || s.hasLocalAuth() || s.hasAuthProxy()
}

func randomPKCEVerifier() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func oauthPKCEChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func validOIDCEmail(email string) bool {
	if email == "" || len(email) > 254 || strings.Contains(email, "#ext#") {
		return false
	}
	if strings.ContainsAny(email, " \t\r\n<>\"'\\") {
		return false
	}
	at := strings.IndexByte(email, '@')
	if at <= 0 || at != strings.LastIndexByte(email, '@') || at == len(email)-1 {
		return false
	}
	domain := email[at+1:]
	return strings.Contains(domain, ".") && !strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".")
}

// ---------- Local email + password sign-in & first-run admin setup ----------

func (s *Server) localSignInPage(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) || r.Header.Get("Authorization") != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	next, ok := safeNext(r.URL.Query().Get("next"))
	if !ok {
		s.writeOAuthError(w, http.StatusBadRequest, "That return link is not allowed.", "/app/dashboard")
		return
	}
	if !s.hasLocalAuth() {
		s.writeOAuthError(w, http.StatusNotFound, "Local password sign-in is not enabled on this server.", next)
		return
	}
	if s.hasBrowserSession(r) {
		redirectTo(w, r, next)
		return
	}
	hasUsers, err := s.accounts.HasLocalUsers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeLocalLogin(w, r, http.StatusOK, next, "", !hasUsers)
}

func (s *Server) authLocal(w http.ResponseWriter, r *http.Request) {
	if !s.hasLocalAuth() {
		writeErr(w, http.StatusNotFound, "local auth is not enabled")
		return
	}
	if !sameSiteLogout(r) && !wantsJSON(r) {
		writeErr(w, http.StatusForbidden, "cross-site sign-in is not allowed")
		return
	}
	if s.localAuthLimit != nil {
		ipKey := "local-auth:" + r.RemoteAddr
		if ip, ok := remoteAddrIP(r.RemoteAddr); ok {
			ipKey = "local-auth:" + ip.String()
		}
		if !s.localAuthLimit.allow(ipKey, time.Now()) {
			writeErr(w, http.StatusTooManyRequests, "too many sign-in attempts; wait a moment and try again")
			return
		}
	}
	email, password, rawNext, htmlResp, err := parseLocalAuthForm(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	next, ok := safeNext(rawNext)
	if !ok {
		if htmlResp {
			s.writeLocalLogin(w, r, http.StatusBadRequest, "/app/dashboard", "That return link is not allowed.", false)
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid return path")
		return
	}
	u, err := s.accounts.VerifyLocalUser(r.Context(), email, password)
	if err != nil {
		if htmlResp {
			s.writeLocalLogin(w, r, http.StatusUnauthorized, next, "Invalid email or password.", false)
			return
		}
		writeErr(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	if _, perr := s.accounts.PrincipalForEmail(r.Context(), u.Email); errors.Is(perr, tenant.ErrMemberDisabled) {
		if htmlResp {
			s.writeLocalLogin(w, r, http.StatusForbidden, next, "This account has been disabled by an organization admin.", false)
			return
		}
		writeErr(w, http.StatusForbidden, "member disabled")
		return
	}
	s.setSession(w, r, u.Email, "", u.DisplayName)
	if htmlResp {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"email": u.Email,
		"next":  next,
	})
}

func (s *Server) authLocalSetup(w http.ResponseWriter, r *http.Request) {
	if !s.hasLocalAuth() {
		writeErr(w, http.StatusNotFound, "local auth is not enabled")
		return
	}
	if !sameSiteLogout(r) && !wantsJSON(r) {
		writeErr(w, http.StatusForbidden, "cross-site setup is not allowed")
		return
	}
	s.localSetupMu.Lock()
	defer s.localSetupMu.Unlock()

	hasUsers, err := s.accounts.HasLocalUsers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if hasUsers {
		writeErr(w, http.StatusForbidden, "initial admin account has already been created")
		return
	}

	email, password, confirm, displayName, rawNext, htmlResp, err := parseLocalSetupForm(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	next, ok := safeNext(rawNext)
	if !ok {
		next = "/app/dashboard"
	}
	if htmlResp && confirm != password {
		s.writeLocalLogin(w, r, http.StatusBadRequest, next, "Passwords do not match.", true)
		return
	}
	if !validOIDCEmail(email) {
		if htmlResp {
			s.writeLocalLogin(w, r, http.StatusBadRequest, next, "Enter a valid email address.", true)
			return
		}
		writeErr(w, http.StatusBadRequest, "valid email is required")
		return
	}
	if len(password) < 8 {
		if htmlResp {
			s.writeLocalLogin(w, r, http.StatusBadRequest, next, "Password must be at least 8 characters.", true)
			return
		}
		writeErr(w, http.StatusBadRequest, tenant.ErrWeakPassword.Error())
		return
	}
	if displayName == "" {
		displayName = "Admin"
	}
	u, err := s.accounts.UpsertLocalUser(r.Context(), tenant.SeedOrgID, email, displayName, password, "owner")
	if err != nil {
		if htmlResp {
			s.writeLocalLogin(w, r, http.StatusBadRequest, next, err.Error(), true)
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.accounts.ClaimSeedOrgOwner(r.Context(), u.Email)
	s.setSession(w, r, u.Email, "", u.DisplayName)
	if htmlResp {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":    true,
		"email": u.Email,
		"next":  next,
	})
}

// registerInviteLocal lets an unauthenticated teammate create a new local email/password
// account directly from a valid shareable invite link (`/invite/{token}/register`) on
// self-hosted servers with local auth enabled. Never overwrites an existing local user.
func (s *Server) registerInviteLocal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", defaultReferrerPolicy(r))
	if !s.hasLocalAuth() {
		writeErr(w, http.StatusNotFound, "local auth is not enabled")
		return
	}
	if !sameSiteLogout(r) && !wantsJSON(r) {
		writeErr(w, http.StatusForbidden, "cross-site registration is not allowed")
		return
	}
	if s.localAuthLimit != nil {
		ipKey := "local-auth:" + r.RemoteAddr
		if ip, ok := remoteAddrIP(r.RemoteAddr); ok {
			ipKey = "local-auth:" + ip.String()
		}
		if !s.localAuthLimit.allow(ipKey, time.Now()) {
			writeErr(w, http.StatusTooManyRequests, "too many attempts; wait a moment and try again")
			return
		}
	}
	token := strings.TrimSpace(r.PathValue("token"))
	email, password, confirm, displayName, _, htmlResp, err := parseLocalSetupForm(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	respondErr := func(code int, msg string) {
		if htmlResp {
			s.renderInvitePage(w, r, token, code, msg)
			return
		}
		writeErr(w, code, msg)
	}
	if htmlResp && confirm != password {
		respondErr(http.StatusBadRequest, "Passwords do not match.")
		return
	}
	if !validOIDCEmail(email) {
		respondErr(http.StatusBadRequest, "Enter a valid email address.")
		return
	}
	if len(password) < 8 {
		respondErr(http.StatusBadRequest, tenant.ErrWeakPassword.Error())
		return
	}
	now := time.Now().UTC()
	prev, err := s.accounts.LookupOrgInvite(r.Context(), token)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			respondErr(http.StatusNotFound, "Invite link is invalid or no longer exists.")
			return
		}
		s.fail(w, err)
		return
	}
	switch {
	case prev.Invite.Revoked:
		respondErr(http.StatusGone, "This invite link has been revoked.")
		return
	case prev.Invite.Expired(now):
		respondErr(http.StatusGone, "This invite link has expired.")
		return
	case prev.Invite.Exhausted():
		respondErr(http.StatusGone, "This invite link has reached its maximum number of uses.")
		return
	case prev.SeatLimit > 0 && prev.EnabledCount >= prev.SeatLimit:
		respondErr(http.StatusForbidden, "This organization has reached its seat limit.")
		return
	}
	// Check for an existing local user BEFORE redeeming the invite so duplicate
	// emails never consume an invite use or overwrite an existing password.
	if exists, herr := s.accounts.HasLocalUser(r.Context(), email); herr != nil {
		s.fail(w, herr)
		return
	} else if exists {
		respondErr(http.StatusConflict, "An account with that email already exists. Sign in with your password to accept this invite.")
		return
	}

	org, _, err := s.accounts.AcceptOrgInvite(r.Context(), token, email, now)
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrNotFound):
			respondErr(http.StatusNotFound, "Invite link is invalid or no longer exists.")
		case errors.Is(err, tenant.ErrInviteRevoked):
			respondErr(http.StatusGone, "This invite link has been revoked.")
		case errors.Is(err, tenant.ErrInviteExpired):
			respondErr(http.StatusGone, "This invite link has expired.")
		case errors.Is(err, tenant.ErrInviteExhausted):
			respondErr(http.StatusGone, "This invite link has reached its maximum number of uses.")
		case errors.Is(err, tenant.ErrSeatLimit):
			respondErr(http.StatusForbidden, "This organization has reached its seat limit.")
		default:
			s.fail(w, err)
		}
		return
	}
	role := prev.Invite.Role
	if role != "admin" {
		role = "member"
	}
	if displayName == "" {
		displayName = strings.Split(email, "@")[0]
	}
	u, err := s.accounts.CreateLocalUserIfAbsent(r.Context(), org.ID, email, displayName, password, role)
	if err != nil {
		if errors.Is(err, tenant.ErrLocalUserExists) {
			respondErr(http.StatusConflict, "An account with that email already exists. Sign in with your password to accept this invite.")
			return
		}
		s.fail(w, err)
		return
	}
	s.setSession(w, r, u.Email, "", u.DisplayName)
	s.setActiveOrg(w, r, u.Email, org.ID)
	s.notifyLive(org.ID, "settings_changed", "")
	if htmlResp {
		http.Redirect(w, r, "/app/dashboard", http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":       true,
		"email":    u.Email,
		"org_id":   org.ID,
		"org_name": org.Name,
		"role":     u.Role,
		"redirect": "/app/dashboard",
	})
}

// authLocalPasswordChange lets a signed-in local user update their own password.
func (s *Server) authLocalPasswordChange(w http.ResponseWriter, r *http.Request) {
	if !s.hasLocalAuth() {
		writeErr(w, http.StatusNotFound, "local auth is not enabled")
		return
	}
	if _, _, impOK := s.activePerspective(r); impOK {
		writeErr(w, http.StatusForbidden, "cannot change password while in perspective mode")
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || strings.TrimSpace(p.Email) == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to change password")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request is not allowed")
		return
	}
	fields, jsonResp, err := s.parseOrgPostFields(w, r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	csrfVal := fields["csrf"]
	if csrfVal == "" {
		csrfVal = r.Header.Get("X-CSRF-Token")
	}
	if !s.csrfOK(p.Email, csrfVal) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	curPass := fields["current_password"]
	newPass := fields["new_password"]
	confirmPass := fields["confirm_password"]
	respondErr := func(code int, msg string) {
		if jsonResp {
			writeErr(w, code, msg)
			return
		}
		http.Redirect(w, r, "/app/account?err="+url.QueryEscape(msg)+"#local-password", http.StatusSeeOther)
	}
	if !jsonResp && confirmPass != newPass {
		respondErr(http.StatusBadRequest, "New passwords do not match.")
		return
	}
	if len(newPass) < 8 {
		respondErr(http.StatusBadRequest, tenant.ErrWeakPassword.Error())
		return
	}
	if _, err := s.accounts.VerifyLocalUser(r.Context(), p.Email, curPass); err != nil {
		respondErr(http.StatusUnauthorized, "Current password is incorrect.")
		return
	}
	if err := s.accounts.UpdateLocalPassword(r.Context(), p.Email, newPass); err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			respondErr(http.StatusNotFound, "No local password account found for this email.")
			return
		}
		s.fail(w, err)
		return
	}
	if jsonResp {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	http.Redirect(w, r, "/app/account?password_updated=1#local-password", http.StatusSeeOther)
}

// adminCreateLocalUser lets an organization owner or admin create a local email/password
// user (or reset a non-owner member's local password) directly in self-hosted mode.
func (s *Server) adminCreateLocalUser(w http.ResponseWriter, r *http.Request) {
	if !s.hasLocalAuth() {
		writeErr(w, http.StatusNotFound, "local auth is not enabled")
		return
	}
	if _, _, impOK := s.activePerspective(r); impOK {
		writeErr(w, http.StatusForbidden, "cannot manage local users while in perspective mode")
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || !p.Session || strings.TrimSpace(p.Email) == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request is not allowed")
		return
	}
	fields, jsonResp, err := s.parseOrgPostFields(w, r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	csrfVal := fields["csrf"]
	if csrfVal == "" {
		csrfVal = r.Header.Get("X-CSRF-Token")
	}
	if !s.csrfOK(p.Email, csrfVal) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	if !s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email) {
		writeErr(w, http.StatusForbidden, "only organization owners and admins can manage local users")
		return
	}
	respondErr := func(code int, msg string) {
		if jsonResp {
			writeErr(w, code, msg)
			return
		}
		http.Redirect(w, r, "/app/organization?err="+url.QueryEscape(msg)+"#local-users", http.StatusSeeOther)
	}
	email := strings.ToLower(strings.TrimSpace(fields["email"]))
	password := fields["password"]
	displayName := strings.TrimSpace(fields["display_name"])
	role := strings.ToLower(strings.TrimSpace(fields["role"]))
	if role == "" {
		role = "member"
	}
	if role != "member" && role != "admin" {
		respondErr(http.StatusBadRequest, "role must be member or admin")
		return
	}
	if !validOIDCEmail(email) {
		respondErr(http.StatusBadRequest, "valid email is required")
		return
	}
	if len(password) < 8 {
		respondErr(http.StatusBadRequest, tenant.ErrWeakPassword.Error())
		return
	}
	viewerRole, _ := s.accounts.MemberRole(r.Context(), p.OrgID, p.Email)
	targetRole, _ := s.accounts.MemberRole(r.Context(), p.OrgID, email)
	if targetRole == "owner" && viewerRole != "owner" {
		respondErr(http.StatusForbidden, "only an organization owner can update an owner's local password")
		return
	}
	if _, err := s.accounts.AddOrgMembers(r.Context(), p, email, true); err != nil {
		if errors.Is(err, tenant.ErrSeatLimit) {
			respondErr(http.StatusForbidden, "This organization has reached its seat limit.")
			return
		}
		respondErr(http.StatusBadRequest, err.Error())
		return
	}
	effectiveRole := role
	if targetRole == "owner" {
		effectiveRole = "owner"
	} else if role == "admin" {
		if err := s.accounts.SetOrgMemberRole(r.Context(), p, email, "admin"); err != nil {
			respondErr(http.StatusBadRequest, err.Error())
			return
		}
	}
	if displayName == "" {
		displayName = strings.Split(email, "@")[0]
	}
	u, err := s.accounts.UpsertLocalUser(r.Context(), p.OrgID, email, displayName, password, effectiveRole)
	if err != nil {
		respondErr(http.StatusBadRequest, err.Error())
		return
	}
	s.notifyLive(p.OrgID, "settings_changed", "")
	if jsonResp {
		writeJSON(w, http.StatusCreated, map[string]any{
			"ok":           true,
			"email":        u.Email,
			"display_name": u.DisplayName,
			"role":         u.Role,
		})
		return
	}
	http.Redirect(w, r, "/app/organization#local-users", http.StatusSeeOther)
}

func parseLocalAuthForm(r *http.Request) (email, password, next string, htmlResp bool, err error) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(ct, "json") {
		var body struct {
			Email    string `json:"email"`
			Password string `json:"password"`
			Next     string `json:"next"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
			return "", "", "", false, errors.New("invalid json")
		}
		return strings.ToLower(strings.TrimSpace(body.Email)), body.Password, body.Next, false, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		return "", "", "", false, errors.New("invalid form")
	}
	htmlResp = wantsHTML(r) && !wantsJSON(r)
	return strings.ToLower(strings.TrimSpace(r.PostFormValue("email"))),
		r.PostFormValue("password"),
		r.PostFormValue("next"),
		htmlResp, nil
}

func parseLocalSetupForm(r *http.Request) (email, password, confirm, name, next string, htmlResp bool, err error) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(ct, "json") {
		var body struct {
			Email       string `json:"email"`
			Password    string `json:"password"`
			DisplayName string `json:"display_name"`
			Next        string `json:"next"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
			return "", "", "", "", "", false, errors.New("invalid json")
		}
		return strings.ToLower(strings.TrimSpace(body.Email)), body.Password, body.Password, strings.TrimSpace(body.DisplayName), body.Next, false, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		return "", "", "", "", "", false, errors.New("invalid form")
	}
	htmlResp = wantsHTML(r) && !wantsJSON(r)
	return strings.ToLower(strings.TrimSpace(r.PostFormValue("email"))),
		r.PostFormValue("password"),
		r.PostFormValue("confirm_password"),
		strings.TrimSpace(r.PostFormValue("display_name")),
		r.PostFormValue("next"),
		htmlResp, nil
}

func (s *Server) writeLocalLogin(w http.ResponseWriter, r *http.Request, code int, next, message string, setupMode bool) {
	if _, ok := safeNext(next); !ok {
		next = "/app/dashboard"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", loginCSP())
	w.WriteHeader(code)
	view := s.oauthView(next, message)
	view["SetupMode"] = setupMode
	if r != nil {
		view["Header"] = s.pageHeader(r, "")
		instr := viewer.CloudLoginAgentInstructions(s.agentMCPEndpoint(r))
		view["AgentMeta"] = template.HTML(viewer.AgentMCPMetaTag(instr))
		view["AgentHint"] = template.HTML(viewer.AgentMCPHiddenBlock(instr))
	}
	_ = localLoginTmpl.Execute(w, view)
}

var localLoginTmpl = template.Must(template.New("localLogin").Parse(insertSmartlook(strings.Replace(localLoginHTML, "__APP_HEAD__", appHeadLinks, 1))))

const localLoginHTML = `<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
{{.AgentMeta}}
<title>{{if .SetupMode}}Create Admin Account{{else}}Sign in{{end}} · 23step</title>
__APP_HEAD__
<style>
.local-form { display: flex; flex-direction: column; gap: 12px; text-align: left; margin-top: 16px; width: 100%; }
.local-form label { display: block; font-size: 13px; font-weight: 500; margin-bottom: 4px; color: var(--ink); }
.local-form input[type="email"],
.local-form input[type="password"],
.local-form input[type="text"] { width: 100%; min-height: 44px; box-sizing: border-box; padding: 10px 12px; border-radius: 8px; border: 1px solid var(--line-strong); background: var(--surface); color: var(--ink); font-size: 14px; }
.local-form button[type="submit"] { width: 100%; min-height: 44px; padding: 10px 14px; border-radius: 8px; font-weight: 600; cursor: pointer; }
.local-divider { margin: 18px 0 12px; font-size: 12px; color: var(--mute); text-align: center; }
@media (max-width: 640px) {
  .local-form input[type="email"],
  .local-form input[type="password"],
  .local-form input[type="text"] { font-size: 16px; }
}
</style>
</head>
<body class="gate-page">
{{.Header}}
<main class="gate">
  {{.AgentHint}}
  <section class="card">
    <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
    {{if .SetupMode}}
    <h1>Create admin account</h1>
    <p class="muted gate-sub">First-run setup for your self-hosted 23step instance. This account owns the workspace and can mint API keys.</p>
    {{if .Message}}<p class="token-signin-err" role="alert">{{.Message}}</p>{{end}}
    <form class="local-form" method="post" action="/auth/local/setup">
      <input type="hidden" name="next" value="{{.Next}}">
      <div>
        <label for="setup-name">Name</label>
        <input type="text" id="setup-name" name="display_name" placeholder="Admin" autocomplete="name">
      </div>
      <div>
        <label for="setup-email">Email</label>
        <input type="email" id="setup-email" name="email" placeholder="admin@company.com" autocomplete="email" required>
      </div>
      <div>
        <label for="setup-password">Password (min 8 characters)</label>
        <input type="password" id="setup-password" name="password" minlength="8" autocomplete="new-password" required>
      </div>
      <div>
        <label for="setup-confirm">Confirm password</label>
        <input type="password" id="setup-confirm" name="confirm_password" minlength="8" autocomplete="new-password" required>
      </div>
      <button type="submit">Create admin &amp; sign in</button>
    </form>
    {{else}}
    <h1>Sign in</h1>
    <p class="muted gate-sub">Sign in with your local account to open your self-hosted 23step workspace.</p>
    {{if .Message}}<p class="token-signin-err" role="alert">{{.Message}}</p>{{end}}
    <form class="local-form" method="post" action="/auth/local">
      <input type="hidden" name="next" value="{{.Next}}">
      <div>
        <label for="local-email">Email</label>
        <input type="email" id="local-email" name="email" placeholder="you@company.com" autocomplete="email" required>
      </div>
      <div>
        <label for="local-password">Password</label>
        <input type="password" id="local-password" name="password" autocomplete="current-password" required>
      </div>
      <button type="submit">Sign in</button>
    </form>
    {{end}}
    {{if or .HasGoogle .HasMicrosoft .HasOIDC}}
    <p class="local-divider">Or continue with SSO</p>
    <div class="gate-actions">
      {{if .HasGoogle}}<p class="gate-primary"><a class="btn-google" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Continue with Google</span></a></p>{{end}}
      {{if .HasMicrosoft}}<p class="gate-primary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Continue with Microsoft</span></a></p>{{end}}
      {{if .HasOIDC}}<p class="gate-primary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Continue with {{.OIDCName}}</span></a></p>{{end}}
    </div>
    {{end}}
  </section>
</main>
</body>
</html>
`
