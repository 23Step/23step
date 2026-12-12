package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"google.golang.org/api/idtoken"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	sessionCookie     = "step23_session"
	activeOrgCookie   = "step23_org"
	sessionLifetime   = 7 * 24 * time.Hour
	activeOrgLifetime = 30 * 24 * time.Hour
)

type teamList struct {
	emails  map[string]struct{}
	domains []string
}

func parseTeam(raw string) teamList {
	out := teamList{emails: map[string]struct{}{}}
	for _, part := range strings.Split(raw, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, "@") {
			out.domains = append(out.domains, strings.TrimPrefix(part, "@"))
			continue
		}
		out.emails[part] = struct{}{}
	}
	return out
}

func (t teamList) allows(email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false
	}
	if _, ok := t.emails[email]; ok {
		return true
	}
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	domain := email[at+1:]
	for _, d := range t.domains {
		if domain == d {
			return true
		}
	}
	return false
}

type storedTeam struct {
	Emails  []string `json:"emails"`
	Domains []string `json:"domains"`
}

func (s *Server) teamAllows(ctx context.Context, email string) bool {
	if s.team.allows(email) {
		return true
	}
	extra := s.cachedTeam(ctx)
	return extra.allows(email)
}

func (s *Server) cachedTeam(ctx context.Context) teamList {
	s.teamMu.Lock()
	defer s.teamMu.Unlock()
	if time.Since(s.teamAt) < 30*time.Second && s.teamAt != (time.Time{}) {
		return s.teamFile
	}
	s.teamAt = time.Now()
	s.teamFile = teamList{emails: map[string]struct{}{}}
	b, err := s.store.GetBytes(ctx, contract.TeamConfigKey())
	if err != nil {
		return s.teamFile
	}
	var doc storedTeam
	if json.Unmarshal(b, &doc) != nil {
		return s.teamFile
	}
	var bld strings.Builder
	for _, e := range doc.Emails {
		bld.WriteString(e)
		bld.WriteByte(',')
	}
	for _, d := range doc.Domains {
		if !strings.HasPrefix(d, "@") {
			bld.WriteByte('@')
		}
		bld.WriteString(d)
		bld.WriteByte(',')
	}
	s.teamFile = parseTeam(bld.String())
	return s.teamFile
}

func (s *Server) sessionKey() []byte {
	if s.sessionSecret != "" {
		sum := sha256.Sum256([]byte(s.sessionSecret))
		return sum[:]
	}
	sum := sha256.Sum256([]byte("step23-session:" + s.token))
	return sum[:]
}

func signSession(key []byte, email string, exp time.Time) string {
	return signSessionProfile(key, email, "", "", exp)
}

func signSessionPicture(key []byte, email, picture string, exp time.Time) string {
	return signSessionProfile(key, email, picture, "", exp)
}

// signSessionProfile seals email, an optional Google picture URL, and an
// optional display name. Older cookies are still accepted: email and expiry
// only, or those plus a picture and no name.
func signSessionProfile(key []byte, email, picture, name string, exp time.Time) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if !allowedAvatarURL(picture) {
		picture = ""
	}
	name = cleanDisplayName(name)
	payload := email + "\n" + strconv.FormatInt(exp.Unix(), 10)
	if picture != "" || name != "" {
		payload += "\n" + picture
		if name != "" {
			payload += "\n" + name
		}
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func openSession(key []byte, raw string, now time.Time) (email, picture, name string, ok bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return "", "", "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", "", false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", "", false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return "", "", "", false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) < 2 || len(fields) > 4 {
		return "", "", "", false
	}
	email = fields[0]
	if !strings.Contains(email, "@") {
		return "", "", "", false
	}
	exp, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || now.Unix() > exp {
		return "", "", "", false
	}
	if len(fields) >= 3 && allowedAvatarURL(fields[2]) {
		picture = fields[2]
	}
	if len(fields) == 4 {
		name = cleanDisplayName(fields[3])
	}
	return email, picture, name, true
}

func (s *Server) sessionEmail(r *http.Request) string {
	email, _, _, ok := s.sessionParts(r)
	if !ok {
		return ""
	}
	return email
}

func (s *Server) rawSessionCookieEmail(r *http.Request) string {
	if r == nil {
		return ""
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return ""
	}
	em, _, _, valid := openSession(s.sessionKey(), c.Value, time.Now())
	if !valid {
		return ""
	}
	return em
}

func (s *Server) realSessionParts(r *http.Request) (email, picture, name string, ok bool) {
	c, err := r.Cookie(sessionCookie)
	if err == nil && c.Value != "" {
		if em, pic, nm, valid := openSession(s.sessionKey(), c.Value, time.Now()); valid {
			if s.isPreprod() && !s.preprodLoginAllowed(em) {
				return "", "", "", false
			}
			return em, pic, nm, true
		}
	}
	if r != nil && r.Header.Get("Authorization") == "" {
		if em, nm, proxyOK := s.authProxyIdentity(r); proxyOK {
			if s.isPreprod() && !s.preprodLoginAllowed(em) {
				return "", "", "", false
			}
			return em, "", nm, true
		}
	}
	return "", "", "", false
}

func (s *Server) sessionParts(r *http.Request) (email, picture, name string, ok bool) {
	if targetEmail, _, impOK := s.activePerspective(r); impOK {
		return targetEmail, "", "", true
	}
	return s.realSessionParts(r)
}

// uiSessionParts resolves the active UI viewer identity strictly from a real
// browser session (or admin perspective). API keys and OAuth Bearer tokens are
// never treated as interactive UI sessions.
func (s *Server) uiSessionParts(r *http.Request) (email, picture, name string, humanSession, ok bool) {
	if r.Header.Get("Authorization") != "" {
		return "", "", "", false, false
	}
	if em, pic, nm, sOK := s.sessionParts(r); sOK && em != "" {
		return em, pic, nm, true, true
	}
	p, pOK := s.optionalPrincipal(r)
	if !pOK || !p.Session {
		return "", "", "", false, false
	}
	email = strings.ToLower(strings.TrimSpace(p.Email))
	if email == "" {
		return "", "", "", false, false
	}
	return email, "", "", true, true
}

func (s *Server) uiEmail(r *http.Request) string {
	email, _, _, _, ok := s.uiSessionParts(r)
	if !ok {
		return ""
	}
	return email
}

func (s *Server) setSession(w http.ResponseWriter, r *http.Request, email, picture, name string) {
	exp := time.Now().Add(sessionLifetime)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    signSessionProfile(s.sessionKey(), email, picture, name, exp),
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func signActiveOrg(key []byte, email, orgID string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	orgID = strings.TrimSpace(orgID)
	payload := "org\n" + email + "\n" + orgID
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func openActiveOrg(key []byte, raw, expectedEmail string) (string, bool) {
	expectedEmail = strings.ToLower(strings.TrimSpace(expectedEmail))
	if expectedEmail == "" || raw == "" {
		return "", false
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return "", false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) != 3 || fields[0] != "org" || fields[1] != expectedEmail {
		return "", false
	}
	orgID := strings.TrimSpace(fields[2])
	if orgID == "" {
		return "", false
	}
	return orgID, true
}

func (s *Server) activeOrgID(r *http.Request, email string) string {
	if r == nil || strings.TrimSpace(email) == "" {
		return ""
	}
	c, err := r.Cookie(activeOrgCookie)
	if err != nil || c.Value == "" {
		return ""
	}
	orgID, ok := openActiveOrg(s.sessionKey(), c.Value, email)
	if !ok {
		return ""
	}
	return orgID
}

func (s *Server) setActiveOrg(w http.ResponseWriter, r *http.Request, email, orgID string) {
	email = strings.ToLower(strings.TrimSpace(email))
	orgID = strings.TrimSpace(orgID)
	if email == "" || orgID == "" {
		return
	}
	exp := time.Now().Add(activeOrgLifetime)
	http.SetCookie(w, &http.Cookie{
		Name:     activeOrgCookie,
		Value:    signActiveOrg(s.sessionKey(), email, orgID),
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(activeOrgLifetime / time.Second),
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearActiveOrg(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     activeOrgCookie,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) sessionPrincipal(r *http.Request) (tenant.Principal, error) {
	email := s.sessionEmail(r)
	if email == "" || s.accounts == nil {
		return tenant.Principal{}, tenant.ErrNotFound
	}
	return s.accounts.PrincipalForEmailInOrg(r.Context(), email, s.activeOrgID(r, email))
}

func (s *Server) clearSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
	s.clearActiveOrg(w, r)
	s.clearPerspectiveCookie(w, r)
}

// effectiveShare applies the private default and the configured owner to
// objects written before visibility existed.
func (s *Server) effectiveShare(ctx context.Context, share contract.Share) contract.Share {
	if !contract.ValidVisibility(share.Visibility) {
		share.Visibility = contract.VisPrivate
	}
	if email := s.storedRunOwner(ctx, share.RunID); email != "" {
		share.OwnerEmail = email
	} else if strings.TrimSpace(share.OwnerEmail) == "" {
		share.OwnerEmail = strings.ToLower(strings.TrimSpace(s.ownerEmail))
	} else {
		share.OwnerEmail = strings.ToLower(share.OwnerEmail)
	}
	return share
}

// lookupRunOwnerState resolves whether runID still exists in SQL and its stored owner email,
// caching the result briefly so bursts of thumbnail/frame/step requests share one lookup.
func (s *Server) lookupRunOwnerState(ctx context.Context, runID string) (orgID, ownerEmail string, exists bool, err error) {
	if s.accounts == nil || runID == "" {
		return "", "", true, nil
	}
	now := time.Now().UTC()
	if s.runCache != nil {
		if cached, ok := s.runCache.getRunOwner(runID, now); ok {
			if !cached.exists {
				return cached.orgID, "", false, errNotFound
			}
			return cached.orgID, cached.ownerEmail, true, nil
		}
	}
	run, rerr := s.cachedStoredRun(ctx, runID)
	if rerr != nil || run.OrgID == "" {
		meta, merr := s.accounts.GetRun(ctx, tenant.Principal{OrgID: tenant.SeedOrgID, Scopes: map[string]bool{tenant.ScopeRead: true}}, runID)
		owner := ""
		if merr == nil {
			owner = strings.ToLower(strings.TrimSpace(meta.OwnerEmail))
		}
		if s.runCache != nil {
			s.runCache.putRunOwner(runID, cachedRunOwner{orgID: tenant.SeedOrgID, ownerEmail: owner, exists: true, at: now})
		}
		return tenant.SeedOrgID, owner, true, nil
	}
	meta, merr := s.accounts.GetRun(ctx, tenant.Principal{OrgID: run.OrgID, Scopes: map[string]bool{tenant.ScopeRead: true}}, runID)
	if errors.Is(merr, tenant.ErrNotFound) {
		if s.runCache != nil {
			s.runCache.putRunOwner(runID, cachedRunOwner{orgID: run.OrgID, exists: false, at: now})
		}
		return run.OrgID, "", false, errNotFound
	}
	if merr != nil {
		return run.OrgID, "", false, merr
	}
	owner := strings.ToLower(strings.TrimSpace(meta.OwnerEmail))
	if s.runCache != nil {
		s.runCache.putRunOwner(runID, cachedRunOwner{orgID: run.OrgID, ownerEmail: owner, exists: true, at: now})
	}
	return run.OrgID, owner, true, nil
}

// storedRunOwner is the email recorded on the run. A key-created run stores
// the email of the person who minted the key. An empty value means the row
// was not backfilled.
func (s *Server) storedRunOwner(ctx context.Context, runID string) string {
	_, owner, exists, err := s.lookupRunOwnerState(ctx, runID)
	if err != nil || !exists {
		return ""
	}
	return owner
}

func (s *Server) access(ctx context.Context, r *http.Request, share contract.Share) (email string, view, write, manage bool) {
	return s.accessEffective(ctx, r, s.effectiveShare(ctx, share))
}

func (s *Server) accessEffective(ctx context.Context, r *http.Request, share contract.Share) (email string, view, write, manage bool) {
	return s.accessEffectiveForStep(ctx, r, share, true)
}

func requestRequiresAccountForShare(r *http.Request, share contract.Share) bool {
	if share.CodeStamp {
		return true
	}
	if r != nil && r.URL != nil {
		q := r.URL.Query()
		if strings.EqualFold(strings.TrimSpace(q.Get("from")), "codestamp") ||
			strings.EqualFold(strings.TrimSpace(q.Get("source")), "codestamp") ||
			strings.TrimSpace(q.Get("codestamp")) == "1" {
			return true
		}
	}
	return false
}

func (s *Server) accessEffectiveForStep(ctx context.Context, r *http.Request, share contract.Share, allowBearer bool) (email string, view, write, manage bool) {
	email = s.uiEmail(r)
	canReadScope := true
	canWriteScope := true
	if email == "" && allowBearer && r.Header.Get("Authorization") != "" {
		if p, ok := s.optionalPrincipal(r); ok && !p.Session && !p.Legacy && p.UploadRun == "" {
			if em := strings.ToLower(strings.TrimSpace(p.Email)); em != "" {
				email = em
				canReadScope = p.Has(tenant.ScopeRead)
				canWriteScope = p.Has(tenant.ScopeWrite)
			}
		}
	}
	isOwner := email != "" && share.OwnerEmail != "" && strings.EqualFold(email, share.OwnerEmail)
	org := tenant.SeedOrgID
	if run, err := s.cachedStoredRun(ctx, share.RunID); err == nil && run.OrgID != "" {
		org = run.OrgID
	}
	member := email != "" && s.accounts != nil && s.accounts.IsMember(ctx, org, email)
	requiresAccount := requestRequiresAccountForShare(r, share)
	shareVisible := false
	switch share.Visibility {
	case contract.VisPublic:
		shareVisible = !requiresAccount || email != ""
	case contract.VisOrg:
		shareVisible = isOwner || member
	case contract.VisTeam:
		shareVisible = isOwner || (member && s.accounts.SharesTeam(ctx, org, share.OwnerEmail, email))
	case contract.VisSquad:
		shareVisible = isOwner || (member && s.accounts.SharesSquad(ctx, org, share.OwnerEmail, email))
	default:
		shareVisible = isOwner
	}
	if share.Visibility == contract.VisPublic {
		view = shareVisible && (!requiresAccount || canReadScope)
	} else {
		view = shareVisible && canReadScope
	}
	// Public steps are readable by anyone with the link unless stamped with CodeStamp,
	// which requires a signed-in 23step account to open the replay (while PR SVGs remain
	// fetchable by GitHub/GitLab image proxies). Every write, including comments, pins,
	// annotations, and visibility changes, requires membership in the org that owns the
	// run, permission to view the step, and either a browser session or runs:write scope.
	manage = isOwner && member && canWriteScope
	write = shareVisible && member && canWriteScope
	return email, view, write, manage
}

func (s *Server) denyStep(w http.ResponseWriter, r *http.Request, email string, html bool) {
	s.denyStepForShare(w, r, contract.Share{}, email, html)
}

func (s *Server) denyStepForShare(w http.ResponseWriter, r *http.Request, share contract.Share, email string, html bool) {
	if email == "" {
		codeStampReq := requestRequiresAccountForShare(r, share)
		if html {
			next := r.URL.Path
			if r.URL.RawQuery != "" {
				next += "?" + r.URL.RawQuery
			}
			if s.beginBrowserLogin(w, r, next) {
				return
			}
			msg := "Sign in to view this step"
			if codeStampReq {
				msg = "Sign in with a 23step account to view this CodeStamp replay"
			}
			s.writeGate(w, r, http.StatusUnauthorized, msg)
			return
		}
		if codeStampReq {
			writeErr(w, http.StatusUnauthorized, "sign in required to view this CodeStamp replay")
			return
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if html {
		s.writeGate(w, r, http.StatusForbidden, "This step is not shared with you")
		return
	}
	writeErr(w, http.StatusForbidden, "forbidden")
}

func (s *Server) writeGate(w http.ResponseWriter, r *http.Request, code int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", s.stepCSP())
	w.WriteHeader(code)
	next := "/app/dashboard"
	if r != nil && r.URL != nil {
		cand := r.URL.Path
		if r.URL.RawQuery != "" {
			cand += "?" + r.URL.RawQuery
		}
		if checked, ok := safeNext(cand); ok {
			next = checked
		}
	}
	hasGoogle := s.hasGoogleAuth()
	hasMicrosoft := s.hasMicrosoftAuth()
	hasGitHub := s.hasGitHubAuth()
	hasMulti := s.oauthProviderCount() > 1
	sub := "Continue with Google to open your workspace."
	if hasMulti {
		sub = "Continue with your work or personal account to open your workspace."
	} else if hasMicrosoft {
		sub = "Continue with Microsoft to open your workspace."
	} else if hasGitHub {
		sub = "Continue with GitHub to open your workspace."
	}
	if code == http.StatusForbidden {
		if hasMulti || hasMicrosoft || hasGitHub {
			sub = "Switch to an authorized account to continue."
		} else {
			sub = "Switch to an authorized Google account to continue."
		}
	}
	signedInEmail := s.sessionEmail(r) != ""
	needsSwitch := code == http.StatusForbidden && signedInEmail
	googleFallback := ""
	if hasGoogle && (!signedInEmail || code == http.StatusForbidden) {
		googleHref := "/auth/google/start?next=" + url.QueryEscape(next)
		if !hasMulti && !needsSwitch {
			googleHref = "/auth/start?next=" + url.QueryEscape(next)
		} else if needsSwitch {
			googleHref += "&switch=1"
		}
		googleFallback = `<a class="btn-google" href="` + googleHref + `">` + googleLogoSVG + `<span>Continue with Google</span></a>`
	}
	ghButton := ""
	if hasGitHub && (!signedInEmail || code == http.StatusForbidden) {
		ghHref := "/auth/github/start?next=" + url.QueryEscape(next)
		if needsSwitch {
			ghHref += "&switch=1"
		}
		ghButton = `<p class="gate-primary gate-provider-secondary"><a class="btn-github" href="` + ghHref + `">` + githubLogoSVG + `<span>Continue with GitHub</span></a></p>`
	}
	msButton := ""
	if hasMicrosoft && (!signedInEmail || code == http.StatusForbidden) {
		msHref := "/auth/microsoft/start?next=" + url.QueryEscape(next)
		if needsSwitch {
			msHref += "&switch=1"
		}
		msButton = `<p class="gate-primary gate-provider-secondary"><a class="btn-microsoft" href="` + msHref + `">` + microsoftLogoSVG + `<span>Continue with Microsoft</span></a></p>`
	}
	loginAgentInstr := viewer.CloudLoginAgentInstructions(s.agentMCPEndpoint(r))
	page := insertSmartlook(strings.Replace(gateHTML, "__APP_HEAD__", appHeadLinks, 1))
	page = strings.ReplaceAll(page, "__AGENT_META__", viewer.AgentMCPMetaTag(loginAgentInstr))
	page = strings.ReplaceAll(page, "__AGENT_HINT__", viewer.AgentMCPHiddenBlock(loginAgentInstr))
	page = strings.ReplaceAll(page, "__HEADER__", string(s.pageHeader(r, "")))
	page = strings.ReplaceAll(page, "__MESSAGE__", html.EscapeString(message))
	page = strings.ReplaceAll(page, "__SUBTITLE__", html.EscapeString(sub))
	page = strings.ReplaceAll(page, "__GOOGLE_FALLBACK__", googleFallback)
	page = strings.ReplaceAll(page, "__GITHUB_BUTTON__", ghButton)
	page = strings.ReplaceAll(page, "__MICROSOFT_BUTTON__", msButton)
	_, _ = io.WriteString(w, page)
}

func (s *Server) stepCSP() string {
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline' https://accounts.google.com; script-src 'self' 'unsafe-inline' https://accounts.google.com " + smartlookScriptSrc + "; connect-src 'self' https://accounts.google.com " + smartlookConnectSrc + "; frame-src https://accounts.google.com; base-uri 'none'"
}

type verifiedIdentity struct {
	Email    string
	Nonce    string
	Picture  string
	Name     string
	Provider string
	Subject  string
	Domain   string
}

func (s *Server) googleIdentity(ctx context.Context, raw string) (verifiedIdentity, error) {
	if s.googleIdentityVerify != nil {
		id, err := s.googleIdentityVerify(ctx, raw)
		if err != nil {
			return verifiedIdentity{}, err
		}
		id.Email = strings.ToLower(strings.TrimSpace(id.Email))
		return id, nil
	}
	if s.googleVerify != nil {
		email, err := s.googleVerify(ctx, raw)
		return verifiedIdentity{Email: strings.ToLower(strings.TrimSpace(email))}, err
	}
	if s.googleClientID == "" {
		return verifiedIdentity{}, errSignInOff
	}
	payload, err := idtoken.Validate(ctx, raw, s.googleClientID)
	if err != nil {
		return verifiedIdentity{}, err
	}
	email, _ := payload.Claims["email"].(string)
	email = strings.ToLower(strings.TrimSpace(email))
	if !strings.Contains(email, "@") {
		return verifiedIdentity{}, errors.New("token has no email")
	}
	switch v := payload.Claims["email_verified"].(type) {
	case bool:
		if !v {
			return verifiedIdentity{}, errors.New("email is not verified")
		}
	case string:
		if v != "true" {
			return verifiedIdentity{}, errors.New("email is not verified")
		}
	default:
		return verifiedIdentity{}, errors.New("email is not verified")
	}
	nonce, _ := payload.Claims["nonce"].(string)
	hd := claimString(payload.Claims["hd"])
	login := tenant.GoogleIdentityLogin(email, hd)
	return verifiedIdentity{
		Email:    email,
		Nonce:    nonce,
		Picture:  pictureFromClaims(payload.Claims),
		Name:     nameFromClaims(payload.Claims),
		Provider: login.Provider,
		Subject:  login.Subject,
		Domain:   login.Domain,
	}, nil
}

const (
	prodAppOrigin  = "https://app.23step.com"
	prodAppAuthURL = "https://app.23step.com/auth/start"
)

var (
	errSignInOff           = errors.New("sign-in is not configured")
	errPreprodAccessDenied = errors.New("pre-production environment access denied")
)

// preprodLoginAllowed restricts sign-in on internal dev/staging environments to
// verified @23step.com accounts, configured admin/team accounts, or explicit
// STEP23_PREPROD_ALLOWED_EMAILS test/pentest allowlist entries.
func (s *Server) preprodLoginAllowed(email string) bool {
	if !s.isPreprod() {
		return true
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false
	}
	if s.isAdminEmail(email) {
		return true
	}
	if s.ownerEmail != "" && strings.EqualFold(email, strings.TrimSpace(s.ownerEmail)) {
		return true
	}
	if s.team.allows(email) || s.preprodAllow.allows(email) {
		return true
	}
	return false
}

func (s *Server) preprodRestrictedMessage() string {
	env := s.envName()
	if env == "" {
		env = "pre-production"
	}
	return "This " + env + " environment is restricted to @23step.com accounts. Use app.23step.com for the live 23step app."
}

func (s *Server) enforcePreprodSession(w http.ResponseWriter, r *http.Request) bool {
	if !s.isPreprod() || r == nil || r.Header.Get("Authorization") != "" {
		return false
	}
	p := r.URL.Path
	if p == "/health" || p == "/robots.txt" || p == "/status" || p == "/status/" || p == "/status.json" ||
		p == "/demo" || p == "/demo/" || p == "/favicon.ico" || strings.HasPrefix(p, "/auth/") {
		return false
	}
	rawEmail := s.rawSessionCookieEmail(r)
	if rawEmail == "" || s.preprodLoginAllowed(rawEmail) {
		return false
	}
	s.clearSession(w, r)
	if wantsJSON(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error":    s.preprodRestrictedMessage(),
			"code":     "preprod_restricted",
			"prod_url": prodAppAuthURL,
			"env":      s.envName(),
		})
		return true
	}
	s.writePreprodAccessDenied(w, r, rawEmail, "")
	return true
}

func (s *Server) writePreprodAccessDenied(w http.ResponseWriter, r *http.Request, email, next string) {
	if _, ok := safeNext(next); !ok {
		next = "/app/dashboard"
	}
	env := s.envName()
	if env == "" {
		env = "preprod"
	}
	envBadge := strings.ToUpper(env)
	acctNote := "This pre-production <strong>" + html.EscapeString(env) + "</strong> environment is restricted to internal <code>@23step.com</code> testing accounts."
	if clean := strings.TrimSpace(email); clean != "" {
		acctNote = "<strong>" + html.EscapeString(clean) + "</strong> is not authorized for this pre-production <strong>" + html.EscapeString(env) + "</strong> testing environment (<code>@23step.com</code> accounts only). No workspace was created here."
	}
	retryHref := "/auth/start?next=" + url.QueryEscape(next)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", loginCSP())
	w.WriteHeader(http.StatusForbidden)
	page := `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">` +
		faviconLinks + `<title>Pre-production environment · 23step</title>` + appHeadLinks +
		`</head><body class="gate-page">` +
		string(s.pageHeader(r, "")) +
		`<main class="gate"><section class="card stack-sm">` +
		`<div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>` +
		`<span class="badge site-footer-env">` + html.EscapeString(envBadge) + `</span>` +
		`<h1>Pre-production environment</h1>` +
		`<p class="muted gate-sub">` + acctNote + `</p>` +
		`<div class="gate-actions">` +
		`<p class="gate-primary"><a class="btn" href="` + prodAppAuthURL + `" rel="noopener">Open 23step Production (app.23step.com) →</a></p>` +
		`<p class="gate-primary"><a class="btn ghost" href="` + html.EscapeString(retryHref) + `">Switch account</a></p>` +
		`</div>` +
		`<p class="muted gate-help">Looking for the live product? Sign in at <a href="` + prodAppOrigin + `" rel="noopener">app.23step.com</a> or email <a href="mailto:support@23step.com">support@23step.com</a>.</p>` +
		`</section></main></body></html>`
	_, _ = io.WriteString(w, page)
}

func (s *Server) authGoogle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDToken string `json:"id_token"`
		State   string `json:"state"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil || body.IDToken == "" {
		writeErr(w, http.StatusBadRequest, "id_token is required")
		return
	}
	var pending oauthPending
	if body.State != "" {
		var ok bool
		pending, ok = s.takeOAuthState(r, body.State)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "invalid oauth state")
			return
		}
	}
	id, err := s.googleIdentity(r.Context(), body.IDToken)
	if errors.Is(err, errSignInOff) {
		writeErr(w, http.StatusServiceUnavailable, "sign-in is not configured")
		return
	}
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "invalid google token")
		return
	}
	// The test hook stands in for Google and does not mint a nonce. A real
	// ID token has to carry the nonce from the authorize request.
	if body.State != "" && s.googleVerify == nil && s.googleIdentityVerify == nil && !nonceMatches(pending.Nonce, id.Nonce) {
		writeErr(w, http.StatusUnauthorized, "invalid google token")
		return
	}
	disabled, err := s.completeIdentityLogin(w, r, id)
	if errors.Is(err, errPreprodAccessDenied) {
		if body.State != "" {
			s.clearOAuthCookie(w, r)
		}
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error":    s.preprodRestrictedMessage(),
			"code":     "preprod_restricted",
			"prod_url": prodAppAuthURL,
			"env":      s.envName(),
		})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if disabled {
		dest := pending.Next
		if dest == "" {
			dest = "/app/dashboard"
		}
		if body.State != "" {
			s.clearOAuthCookie(w, r)
			writeJSON(w, http.StatusOK, map[string]any{"email": id.Email, "next": dest, "disabled": true})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"email": id.Email, "disabled": true})
		return
	}

	if body.State != "" {
		s.clearOAuthCookie(w, r)
		writeJSON(w, http.StatusOK, map[string]string{"email": id.Email, "next": pending.Next})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"email": id.Email})
}

func (s *Server) completeIdentityLogin(w http.ResponseWriter, r *http.Request, id verifiedIdentity) (disabled bool, err error) {
	if !s.preprodLoginAllowed(id.Email) {
		return false, errPreprodAccessDenied
	}
	_, prevErr := s.accounts.PrincipalForEmail(r.Context(), id.Email)
	wasUnseen := errors.Is(prevErr, tenant.ErrNotFound)
	wasDisabled := errors.Is(prevErr, tenant.ErrMemberDisabled)

	p, createdOrg, err := s.accounts.EnsureIdentityOrg(r.Context(), tenant.IdentityLogin{
		Email:    id.Email,
		Provider: id.Provider,
		Subject:  id.Subject,
		Domain:   id.Domain,
	})
	var disErr *tenant.DisabledMemberError
	if errors.As(err, &disErr) && disErr.OrgID != "" && s.isAdminEmail(id.Email) {
		if mErr := s.accounts.AddMember(r.Context(), disErr.OrgID, id.Email, "admin"); mErr == nil {
			p, err = s.accounts.PrincipalForEmail(r.Context(), id.Email)
		}
	}
	if errors.As(err, &disErr) {
		if disErr.OrgID != "" && wasUnseen {
			s.markFirstLoginWizardPending(r.Context(), tenant.Principal{OrgID: disErr.OrgID, Email: id.Email})
		}
		s.setSession(w, r, id.Email, id.Picture, id.Name)
		if disErr.OrgID != "" {
			s.notifyLive(disErr.OrgID, "settings_changed", "")
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	isSeededOwner := p.OrgID == tenant.SeedOrgID && strings.EqualFold(strings.TrimSpace(p.Email), strings.TrimSpace(s.ownerEmail))
	isFirstLogin := wasUnseen || createdOrg || wasDisabled
	if !isFirstLogin && !isSeededOwner {
		if vInfo, verr := s.accounts.MemberAppVersion(r.Context(), p.Email, p.OrgID); verr == nil && strings.TrimSpace(vInfo.UpdatedAt) == "" {
			isFirstLogin = true
		}
	}
	if isFirstLogin {
		s.markFirstLoginWizardPending(r.Context(), p)
		if attr := s.consumeAttributionCookie(w, r); attr != "" {
			_ = s.accounts.Audit(r.Context(), p, "signup_attribution", "web", attr, 0)
		}
	}
	s.setSession(w, r, id.Email, id.Picture, id.Name)
	if id.Provider != "" && p.OrgID != "" {
		s.setActiveOrg(w, r, id.Email, p.OrgID)
	}
	return false, nil
}

func (s *Server) checkDisabledSession(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "" {
		return false
	}
	if p, ok := r.Context().Value(principalKey{}).(tenant.Principal); ok && p.OrgID != "" {
		if _, _, pOK := s.activePerspective(r); !pOK {
			return false
		}
	}
	email := s.sessionEmail(r)
	if email == "" || s.accounts == nil {
		return false
	}
	_, err := s.accounts.PrincipalForEmailInOrg(r.Context(), email, s.activeOrgID(r, email))
	var dis *tenant.DisabledMemberError
	if !errors.As(err, &dis) {
		return false
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "account is not enabled in this organization",
			"org":   dis.OrgName,
			"email": email,
		})
		return true
	}
	s.writeDisabledMemberGate(w, r, dis)
	return true
}

func (s *Server) writeDisabledMemberGate(w http.ResponseWriter, r *http.Request, dis *tenant.DisabledMemberError) {
	orgName := strings.TrimSpace(dis.OrgName)
	if orgName == "" {
		orgName = "this organization"
	}
	contact := ""
	if strings.TrimSpace(dis.OwnerEmail) != "" {
		contact = ` Ask your organization admin (<strong>` + html.EscapeString(dis.OwnerEmail) + `</strong>) to toggle your account <strong>On</strong> in Organization.`
	} else {
		contact = ` Ask an organization admin to toggle your account <strong>On</strong> in Organization.`
	}
	checkHref := r.URL.Path
	if checkHref == "" || !strings.HasPrefix(checkHref, "/") {
		checkHref = "/app/dashboard"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", appPageCSP())
	w.WriteHeader(http.StatusForbidden)
	page := `<!DOCTYPE html><html lang="en"><head>` + smartlookSnippet + `<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">` + faviconLinks + `<title>Account pending · 23step</title>` + appHeadLinks + `</head><body>` +
		string(s.pageHeader(r, "")) +
		`<main class="gate"><section class="card stack-sm">` +
		`<span class="badge">Organization access</span>` +
		`<h1>Account not enabled for ` + html.EscapeString(orgName) + `</h1>` +
		`<p class="muted">You are signed in as <strong>` + html.EscapeString(dis.Email) + `</strong>, which belongs to <strong>` + html.EscapeString(orgName) + `</strong>, and access is currently turned off for your account.` + contact + `</p>` +
		`<div class="row"><a class="btn" href="` + html.EscapeString(checkHref) + `">Check status again</a>` +
		`<form method="post" action="/auth/logout"><button type="submit" class="ghost">Log out</button></form></div>` +
		`</section></main></body></html>`
	_, _ = io.WriteString(w, page)
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site logout is not allowed")
		return
	}
	s.clearSession(w, r)
	w.Header().Set("Clear-Site-Data", `"cookies"`)
	if wantsJSON(r) || strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func sameSiteLogout(r *http.Request) bool {
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if site == "cross-site" {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return site == "" || site == "same-origin" || site == "none"
	}
	if origin == "null" {
		// Safari sends Origin: null for a same-origin form POST when the
		// page was served with Referrer-Policy: no-referrer. Sec-Fetch-Site
		// is still same-origin. An opaque origin without that signal is rejected.
		return site == "same-origin" || site == "none"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	if cookieSecure(r) {
		return u.Scheme == "https"
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// isLoopbackHost reports whether host (with optional :port) refers to a
// browser-trustworthy loopback host (localhost, *.localhost, 127.0.0.0/8, ::1).
func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") || strings.HasSuffix(strings.ToLower(h), ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// defaultReferrerPolicy returns "no-referrer" on HTTPS and loopback origins
// (where browsers send Sec-Fetch-Site on same-origin form POSTs), and
// "same-origin" on non-loopback plain HTTP (e.g. self-hosted LAN/Docker/VPS
// IPs) where browsers omit Fetch Metadata headers and would otherwise send
// Origin: null on HTML form POSTs under no-referrer, breaking sameSiteLogout
// CSRF checks. Cross-origin requests still receive zero Referer under
// "same-origin".
func defaultReferrerPolicy(r *http.Request) string {
	if r == nil || cookieSecure(r) || isLoopbackHost(r.Host) {
		return "no-referrer"
	}
	return "same-origin"
}

func (s *Server) authMe(w http.ResponseWriter, r *http.Request) {
	if email, _, _, human, ok := s.uiSessionParts(r); ok && email != "" {
		authKind := "token"
		if human {
			authKind = "session"
		}
		out := map[string]any{"email": email, "auth": authKind}
		if p, pok := s.optionalPrincipal(r); pok && p.OrgID != "" && s.accounts != nil {
			out["org_id"] = p.OrgID
			if strings.HasPrefix(p.KeyID, "oauth:") {
				out["auth"] = "oauth"
			}
			if org, err := s.accounts.Org(r.Context(), p.OrgID); err == nil {
				out["org_name"] = org.Name
				out["api_keys_disabled"] = org.APIKeysDisabled
				out["launches_disabled"] = org.LaunchesDisabled
			}
			if len(p.Scopes) > 0 {
				var scs []string
				for sc := range p.Scopes {
					scs = append(scs, sc)
				}
				out["scopes"] = scs
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if r.Header.Get("Authorization") != "" {
		p, err := s.lookupPrincipal(r)
		if errors.Is(err, tenant.ErrAPIKeysDisabled) {
			writeErr(w, http.StatusForbidden, "API keys are disabled by organization policy; run `23step login` to authenticate with OAuth")
			return
		}
		if err == nil && p.OrgID != "" {
			email := strings.ToLower(strings.TrimSpace(p.Email))
			var orgName string
			var apiKeysDisabled bool
			var launchesDisabled bool
			if s.accounts != nil {
				if org, oerr := s.accounts.Org(r.Context(), p.OrgID); oerr == nil {
					orgName = org.Name
					apiKeysDisabled = org.APIKeysDisabled
					launchesDisabled = org.LaunchesDisabled
					if email == "" {
						email = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
					}
				}
			}
			authKind := "token"
			if strings.HasPrefix(p.KeyID, "oauth:") {
				authKind = "oauth"
			}
			var scs []string
			for sc := range p.Scopes {
				scs = append(scs, sc)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"email":             email,
				"auth":              authKind,
				"org_id":            p.OrgID,
				"org_name":          orgName,
				"scopes":            scs,
				"api_keys_disabled": apiKeysDisabled,
				"launches_disabled": launchesDisabled,
			})
			return
		}
	}
	writeErr(w, http.StatusUnauthorized, "unauthorized")
}

const gateHTML = `<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
__AGENT_META__
<title>Sign in · 23step</title>
__APP_HEAD__
</head>
<body class="gate-page">
__HEADER__
<main class="gate">
  __AGENT_HINT__
  <section class="card">
  <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
  <h1>__MESSAGE__</h1>
  <p class="muted gate-sub">__SUBTITLE__</p>
  <div id="signin">__GOOGLE_FALLBACK__</div>
  __GITHUB_BUTTON__
  __MICROSOFT_BUTTON__
  </section>
</main>
</body>
</html>
`
