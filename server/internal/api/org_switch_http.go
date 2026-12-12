package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) inviteShareURL(r *http.Request, token string) string {
	base := strings.TrimRight(s.appBase(r), "/")
	if base == "" {
		return "/invite/" + url.PathEscape(token)
	}
	return base + "/invite/" + url.PathEscape(token)
}

// safeOrgSwitchNext keeps the user on an org-scoped list/section page when switching
// organizations, and falls back to /app/dashboard when leaving an org-specific detail page.
func safeOrgSwitchNext(raw string) string {
	checked, ok := safeNext(raw)
	if !ok {
		return "/app/dashboard"
	}
	pathOnly, _, _ := strings.Cut(checked, "?")
	switch pathOnly {
	case "/app/dashboard", "/app/sessions", "/app/runs", "/app/steps",
		"/app/brain", "/app/plugins", "/app/marketplace", "/app/marketplace/catalog",
		"/app/settings", "/app/account", "/app/organization", "/app/billing", "/app/keys/new":
		return pathOnly
	default:
		return "/app/dashboard"
	}
}

func isJSONRequest(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") || wantsJSON(r)
}

func (s *Server) parseOrgPostFields(w http.ResponseWriter, r *http.Request) (map[string]string, bool, error) {
	fields := make(map[string]string)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(ct, "json") {
		var raw map[string]any
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&raw); err != nil {
			return nil, true, err
		}
		for k, v := range raw {
			switch val := v.(type) {
			case string:
				fields[k] = val
			case float64:
				fields[k] = strconv.FormatInt(int64(val), 10)
			case bool:
				if val {
					fields[k] = "1"
				} else {
					fields[k] = "0"
				}
			}
		}
		return fields, true, nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		return nil, wantsJSON(r), err
	}
	for k, vals := range r.PostForm {
		if len(vals) > 0 {
			fields[k] = vals[0]
		}
	}
	return fields, wantsJSON(r), nil
}

func (s *Server) listOrgs(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok || strings.TrimSpace(p.Email) == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	orgs, err := s.accounts.ListUserOrgs(r.Context(), p.Email)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_org_id": p.OrgID,
		"orgs":          orgs,
	})
}

func (s *Server) createOrg(w http.ResponseWriter, r *http.Request) {
	if _, _, impOK := s.activePerspective(r); impOK {
		writeErr(w, http.StatusForbidden, "cannot create organizations while in perspective mode")
		return
	}
	email, _, _, ok := s.realSessionParts(r)
	if !ok || strings.TrimSpace(email) == "" {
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
	if !s.csrfOK(email, fields["csrf"]) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	name := strings.TrimSpace(fields["name"])
	if name == "" {
		name = strings.TrimSpace(fields["org_name"])
	}
	created, err := s.accounts.CreateUserOrg(r.Context(), email, name)
	if err != nil {
		msg := "could not create organization"
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, tenant.ErrInvalidName):
			code = http.StatusBadRequest
			msg = "organization name is required"
		case errors.Is(err, tenant.ErrOrgLimit):
			code = http.StatusForbidden
			msg = fmt.Sprintf("you can own up to %d organizations per account", tenant.MaxOwnedOrgsPerUser)
		default:
			s.fail(w, err)
			return
		}
		if jsonResp {
			writeErr(w, code, msg)
			return
		}
		http.Redirect(w, r, "/app/organization?err="+url.QueryEscape(msg), http.StatusSeeOther)
		return
	}
	s.setActiveOrg(w, r, email, created.ID)
	dest := "/app/organization"
	if jsonResp {
		writeJSON(w, http.StatusCreated, map[string]any{
			"ok":       true,
			"org_id":   created.ID,
			"org_name": created.Name,
			"org":      created,
			"redirect": dest,
		})
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) switchOrg(w http.ResponseWriter, r *http.Request) {
	if _, _, impOK := s.activePerspective(r); impOK {
		writeErr(w, http.StatusForbidden, "cannot switch organizations while in perspective mode")
		return
	}
	email, _, _, ok := s.realSessionParts(r)
	if !ok || strings.TrimSpace(email) == "" {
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
	if !s.csrfOK(email, fields["csrf"]) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	targetOrgID := strings.TrimSpace(fields["org_id"])
	if targetOrgID == "" {
		writeErr(w, http.StatusBadRequest, "org_id is required")
		return
	}
	p, perr := s.accounts.PrincipalForEmailInOrg(r.Context(), email, targetOrgID)
	if perr != nil || p.OrgID != targetOrgID {
		msg := "you do not have active access to that organization"
		if jsonResp {
			writeErr(w, http.StatusForbidden, msg)
			return
		}
		http.Redirect(w, r, "/app/dashboard", http.StatusSeeOther)
		return
	}
	s.setActiveOrg(w, r, email, targetOrgID)
	orgName := targetOrgID
	if org, oerr := s.accounts.Org(r.Context(), targetOrgID); oerr == nil {
		orgName = org.Name
	}
	dest := safeOrgSwitchNext(fields["next"])
	if jsonResp {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"org_id":   targetOrgID,
			"org_name": orgName,
			"redirect": dest,
		})
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) leaveOrg(w http.ResponseWriter, r *http.Request) {
	if _, _, impOK := s.activePerspective(r); impOK {
		writeErr(w, http.StatusForbidden, "cannot leave organizations while in perspective mode")
		return
	}
	email, _, _, ok := s.realSessionParts(r)
	if !ok || strings.TrimSpace(email) == "" {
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
	if !s.csrfOK(email, fields["csrf"]) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	targetOrgID := strings.TrimSpace(fields["org_id"])
	if targetOrgID == "" {
		curP, cerr := s.accounts.PrincipalForEmailInOrg(r.Context(), email, s.activeOrgID(r, email))
		if cerr != nil || curP.OrgID == "" {
			writeErr(w, http.StatusNotFound, "organization not found")
			return
		}
		targetOrgID = curP.OrgID
	}
	leaveP := tenant.Principal{OrgID: targetOrgID, UserID: email, Email: email, Session: true}
	if err := s.accounts.LeaveOrg(r.Context(), leaveP); err != nil {
		switch {
		case errors.Is(err, tenant.ErrOwnerRequired):
			msg := "Transfer ownership to another member before leaving this organization."
			if jsonResp {
				writeErr(w, http.StatusBadRequest, msg)
				return
			}
			http.Redirect(w, r, "/app/organization?err="+url.QueryEscape(msg), http.StatusSeeOther)
			return
		case errors.Is(err, tenant.ErrNotFound):
			if jsonResp {
				writeErr(w, http.StatusNotFound, "not a member of that organization")
				return
			}
			http.Redirect(w, r, "/app/dashboard", http.StatusSeeOther)
			return
		default:
			s.fail(w, err)
			return
		}
	}
	s.notifyLive(targetOrgID, "settings_changed", "")

	// Switch the user cleanly to another enabled organization, or provision a fresh
	// personal workspace if they have no remaining enabled organizations.
	nextOrgID := ""
	if remaining, rerr := s.accounts.ListUserOrgs(r.Context(), email); rerr == nil {
		for _, uo := range remaining {
			if uo.Enabled {
				nextOrgID = uo.OrgID
				break
			}
		}
	}
	if nextOrgID == "" {
		if fallbackP, ferr := s.accounts.EnsureUserOrg(r.Context(), email); ferr == nil {
			nextOrgID = fallbackP.OrgID
		}
	}
	if nextOrgID != "" {
		s.setActiveOrg(w, r, email, nextOrgID)
	} else {
		s.clearActiveOrg(w, r)
	}
	dest := "/app/dashboard"
	if jsonResp {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"left_org_id": targetOrgID,
			"next_org_id": nextOrgID,
			"redirect":    dest,
		})
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func parseInviteExpiryOption(raw string, now time.Time) (*time.Time, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "7d", "7":
		t := now.UTC().Add(7 * 24 * time.Hour)
		return &t, true
	case "1d", "24h", "1":
		t := now.UTC().Add(24 * time.Hour)
		return &t, true
	case "30d", "30":
		t := now.UTC().Add(30 * 24 * time.Hour)
		return &t, true
	case "never", "0", "none":
		return nil, true
	default:
		if parsed, err := time.Parse(time.RFC3339, v); err == nil && parsed.After(now) {
			u := parsed.UTC()
			return &u, true
		}
		return nil, false
	}
}

func (s *Server) createOrgInvite(w http.ResponseWriter, r *http.Request) {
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
	if !s.csrfOK(p.Email, fields["csrf"]) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	if !s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email) {
		writeErr(w, http.StatusForbidden, "only organization owners and admins can create invite links")
		return
	}
	role := strings.ToLower(strings.TrimSpace(fields["role"]))
	if role == "" {
		role = "member"
	}
	if role != "member" && role != "admin" {
		if jsonResp {
			writeErr(w, http.StatusBadRequest, "role must be member or admin")
			return
		}
		http.Redirect(w, r, "/app/organization?err="+url.QueryEscape("Role must be member or admin.")+"#org-invites", http.StatusSeeOther)
		return
	}
	maxUses := 0
	if rawMax := strings.TrimSpace(fields["max_uses"]); rawMax != "" {
		n, perr := strconv.Atoi(rawMax)
		if perr != nil || n < 0 || n > 100000 {
			if jsonResp {
				writeErr(w, http.StatusBadRequest, "max_uses must be 0 (unlimited) or a positive integer")
				return
			}
			http.Redirect(w, r, "/app/organization?err="+url.QueryEscape("Max uses must be empty/0 (unlimited) or a positive number.")+"#org-invites", http.StatusSeeOther)
			return
		}
		maxUses = n
	}
	expPtr, expOK := parseInviteExpiryOption(fields["expires_in"], time.Now().UTC())
	if !expOK {
		if jsonResp {
			writeErr(w, http.StatusBadRequest, "invalid expiration option")
			return
		}
		http.Redirect(w, r, "/app/organization?err="+url.QueryEscape("Invalid expiration option.")+"#org-invites", http.StatusSeeOther)
		return
	}
	inv, err := s.accounts.CreateOrgInvite(r.Context(), p, fields["label"], role, maxUses, expPtr)
	if err != nil {
		if errors.Is(err, tenant.ErrLimited) {
			msg := fmt.Sprintf("Maximum of %d active invite links reached. Revoke an unused link first.", tenant.MaxActiveInvitesPerOrg)
			if jsonResp {
				writeErr(w, http.StatusTooManyRequests, msg)
				return
			}
			http.Redirect(w, r, "/app/organization?err="+url.QueryEscape(msg)+"#org-invites", http.StatusSeeOther)
			return
		}
		if errors.Is(err, tenant.ErrInvalidName) {
			if jsonResp {
				writeErr(w, http.StatusBadRequest, "invalid invite parameters")
				return
			}
			http.Redirect(w, r, "/app/organization?err="+url.QueryEscape("Invalid invite parameters.")+"#org-invites", http.StatusSeeOther)
			return
		}
		s.fail(w, err)
		return
	}
	s.notifyLive(p.OrgID, "settings_changed", "")
	inviteURL := s.inviteShareURL(r, inv.Token)
	if jsonResp {
		writeJSON(w, http.StatusCreated, map[string]any{
			"ok":         true,
			"invite":     inv,
			"invite_url": inviteURL,
		})
		return
	}
	http.Redirect(w, r, "/app/organization?invite_created="+url.QueryEscape(inv.ID)+"#org-invites", http.StatusSeeOther)
}

func (s *Server) revokeOrgInvite(w http.ResponseWriter, r *http.Request) {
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
	if !s.csrfOK(p.Email, fields["csrf"]) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	if !s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email) {
		writeErr(w, http.StatusForbidden, "only organization owners and admins can revoke invite links")
		return
	}
	inviteID := strings.TrimSpace(r.PathValue("id"))
	if err := s.accounts.RevokeOrgInvite(r.Context(), p, inviteID); err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			if jsonResp {
				writeErr(w, http.StatusNotFound, "invite not found")
				return
			}
			http.Redirect(w, r, "/app/organization#org-invites", http.StatusSeeOther)
			return
		}
		s.fail(w, err)
		return
	}
	s.notifyLive(p.OrgID, "settings_changed", "")
	if jsonResp {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": inviteID})
		return
	}
	http.Redirect(w, r, "/app/organization#org-invites", http.StatusSeeOther)
}

func (s *Server) invitePage(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	if !s.onAppHost(r) && strings.TrimSpace(s.appURL) != "" && tenant.ValidOrgInviteToken(token) {
		redirectTo(w, r, s.oauthRedirectURI()+"/invite/"+url.PathEscape(token))
		return
	}
	s.renderInvitePage(w, r, token, http.StatusOK, "")
}

func (s *Server) renderInvitePage(w http.ResponseWriter, r *http.Request, token string, statusOverride int, errBanner string) {
	rp := defaultReferrerPolicy(r)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", rp)
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")

	now := time.Now().UTC()
	prev, err := s.accounts.LookupOrgInvite(r.Context(), token)
	statusCode := statusOverride
	inviteState := "valid"
	stateTitle := ""
	stateDesc := ""
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			inviteState = "not_found"
			statusCode = http.StatusNotFound
			stateTitle = "Invite link not found"
			stateDesc = "This invite link is invalid or no longer exists. Ask an organization maintainer for a fresh invite link."
		} else {
			s.fail(w, err)
			return
		}
	} else {
		switch {
		case prev.Invite.Revoked:
			inviteState = "revoked"
			statusCode = http.StatusGone
			stateTitle = "Invite link revoked"
			stateDesc = "This invite link for " + prev.Org.Name + " has been revoked by an administrator. Ask a maintainer for a new link."
		case prev.Invite.Expired(now):
			inviteState = "expired"
			statusCode = http.StatusGone
			stateTitle = "Invite link expired"
			stateDesc = "This invite link for " + prev.Org.Name + " has expired. Ask a maintainer for a new link."
		case prev.Invite.Exhausted():
			inviteState = "exhausted"
			statusCode = http.StatusGone
			stateTitle = "Invite link reached its limit"
			stateDesc = "This invite link for " + prev.Org.Name + " has already been used the maximum number of times. Ask a maintainer for a new link."
		}
	}

	email := s.sessionEmail(r)
	signedIn := email != ""
	alreadyMember := false
	seatFull := false
	if inviteState == "valid" {
		if signedIn {
			alreadyMember = s.accounts.IsMember(r.Context(), prev.Org.ID, email)
		}
		if !alreadyMember && prev.SeatLimit > 0 && prev.EnabledCount >= prev.SeatLimit {
			seatFull = true
		}
	}

	if wantsJSON(r) {
		if inviteState != "valid" {
			writeJSON(w, statusCode, map[string]any{
				"error": stateDesc,
				"state": inviteState,
			})
			return
		}
		writeJSON(w, statusCode, map[string]any{
			"state":          inviteState,
			"org_id":         prev.Org.ID,
			"org_name":       prev.Org.Name,
			"role":           prev.Invite.Role,
			"label":          prev.Invite.Label,
			"member_count":   prev.MemberCount,
			"enabled_count":  prev.EnabledCount,
			"seat_limit":     prev.SeatLimit,
			"seat_full":      seatFull,
			"signed_in":      signedIn,
			"already_member": alreadyMember,
		})
		return
	}

	nextPath := "/invite/" + token
	if !tenant.ValidOrgInviteToken(token) {
		nextPath = "/app/dashboard"
	}
	oauthData := s.oauthView(nextPath, "")
	roleLabel := "Member"
	if prev.Invite.Role == "admin" {
		roleLabel = "Admin"
	}
	expiresLabel := "Never expires"
	if prev.Invite.ExpiresAt != "" {
		if lbl, ok := formatAccountKeyTime(prev.Invite.ExpiresAt); ok {
			expiresLabel = "Expires " + lbl
		}
	}
	csrf := ""
	if signedIn {
		csrf = s.csrfToken(email)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", loginCSP())
	w.WriteHeader(statusCode)
	_ = invitePageTmpl.Execute(w, map[string]any{
		"Header":         s.pageHeader(r, ""),
		"ReferrerPolicy": rp,
		"State":          inviteState,
		"StateTitle":    stateTitle,
		"StateDesc":     stateDesc,
		"ErrorBanner":   errBanner,
		"Token":         token,
		"Org":           prev.Org,
		"Invite":        prev.Invite,
		"RoleLabel":     roleLabel,
		"ExpiresLabel":  expiresLabel,
		"MemberCount":   prev.MemberCount,
		"EnabledCount":  prev.EnabledCount,
		"SeatLimit":     prev.SeatLimit,
		"PlanName":      prev.Org.PlanDisplayName(),
		"SeatFull":      seatFull,
		"SignedIn":      signedIn,
		"Email":         email,
		"AlreadyMember": alreadyMember,
		"CSRF":          csrf,
		"Next":          nextPath,
		"HasGoogle":     oauthData["HasGoogle"],
		"HasMicrosoft":  oauthData["HasMicrosoft"],
		"HasGitHub":     oauthData["HasGitHub"],
		"HasOIDC":       oauthData["HasOIDC"],
		"HasLocal":      oauthData["HasLocal"],
		"OIDCName":      oauthData["OIDCName"],
		"GoogleHref":    oauthData["GoogleHref"],
		"MicrosoftHref": oauthData["MicrosoftHref"],
		"GitHubHref":    oauthData["GitHubHref"],
		"OIDCHref":      oauthData["OIDCHref"],
		"LocalHref":     oauthData["LocalHref"],
		"GoogleLogo":    oauthData["GoogleLogo"],
		"MicrosoftLogo": oauthData["MicrosoftLogo"],
		"GitHubLogo":    oauthData["GitHubLogo"],
	})
}

func (s *Server) acceptInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", defaultReferrerPolicy(r))
	token := strings.TrimSpace(r.PathValue("token"))
	if _, _, impOK := s.activePerspective(r); impOK {
		writeErr(w, http.StatusForbidden, "cannot accept invites while in perspective mode")
		return
	}
	email, _, _, ok := s.realSessionParts(r)
	if !ok || strings.TrimSpace(email) == "" {
		if isJSONRequest(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		next := "/app/dashboard"
		if tenant.ValidOrgInviteToken(token) {
			next = "/invite/" + token
		}
		redirectTo(w, r, "/auth/start?next="+url.QueryEscape(next))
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
	if !s.csrfOK(email, fields["csrf"]) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}

	org, alreadyMember, err := s.accounts.AcceptOrgInvite(r.Context(), token, email, time.Now().UTC())
	if err != nil {
		code := http.StatusInternalServerError
		msg := "could not join organization"
		switch {
		case errors.Is(err, tenant.ErrNotFound):
			code = http.StatusNotFound
			msg = "Invite link is invalid or no longer exists."
		case errors.Is(err, tenant.ErrInviteRevoked):
			code = http.StatusGone
			msg = "This invite link has been revoked."
		case errors.Is(err, tenant.ErrInviteExpired):
			code = http.StatusGone
			msg = "This invite link has expired."
		case errors.Is(err, tenant.ErrInviteExhausted):
			code = http.StatusGone
			msg = "This invite link has reached its maximum number of uses."
		case errors.Is(err, tenant.ErrSeatLimit):
			code = http.StatusForbidden
			msg = "This organization has reached its plan seat limit. Ask an organization admin to free a seat or upgrade the plan."
		default:
			s.fail(w, err)
			return
		}
		if jsonResp {
			writeErr(w, code, msg)
			return
		}
		s.renderInvitePage(w, r, token, code, msg)
		return
	}

	s.setActiveOrg(w, r, email, org.ID)
	s.notifyLive(org.ID, "settings_changed", "")
	dest := "/app/dashboard"
	if jsonResp {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"org_id":         org.ID,
			"org_name":       org.Name,
			"already_member": alreadyMember,
			"redirect":       dest,
		})
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

var invitePageTmpl = template.Must(template.New("invite-page").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="{{.ReferrerPolicy}}">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<title>{{if eq .State "valid"}}Join {{.Org.Name}}{{else}}Organization Invite{{end}} · 23step</title>
__APP_HEAD__
</head>
<body class="gate-page">
{{.Header}}
<main class="gate">
  <section class="card invite-card stack-sm">
    <div class="gate-mark" aria-hidden="true"><img src="/app/mark.png" width="28" height="28" alt=""></div>
    {{if ne .State "valid"}}
      <span class="badge">Organization invite</span>
      <h1>{{.StateTitle}}</h1>
      <p class="muted gate-sub">{{.StateDesc}}</p>
      <div class="row" style="justify-content:center;margin-top:8px">
        <a class="btn" href="/app/dashboard">Go to dashboard</a>
      </div>
    {{else}}
      <span class="badge">Organization invite · {{.RoleLabel}}</span>
      <h1>Join {{.Org.Name}}</h1>
      <p class="muted gate-sub">
        {{if .Invite.Label}}<strong>{{.Invite.Label}}</strong> · {{end}}
        {{.MemberCount}} {{if eq .MemberCount 1}}member{{else}}members{{end}} · {{.ExpiresLabel}}
      </p>
      {{if .ErrorBanner}}
      <div class="settings-alert" role="alert">{{.ErrorBanner}}</div>
      {{end}}
      {{if not .SignedIn}}
        {{if and .HasLocal (not .SeatFull)}}
        <p class="muted" style="font-size:0.875rem">Create a local account to accept this invitation and join <strong>{{.Org.Name}}</strong>.</p>
        <form class="stack-sm" method="POST" action="/invite/{{.Token}}/register" style="text-align:left;width:100%">
          <div>
            <label for="invite-name" style="display:block;font-size:0.8125rem;font-weight:500;margin-bottom:4px">Name</label>
            <input type="text" id="invite-name" name="display_name" placeholder="Your name" autocomplete="name" style="width:100%;min-height:42px;box-sizing:border-box;padding:8px 10px;border-radius:8px;border:1px solid var(--line-strong);background:var(--surface);color:var(--ink)">
          </div>
          <div>
            <label for="invite-email" style="display:block;font-size:0.8125rem;font-weight:500;margin-bottom:4px">Email</label>
            <input type="email" id="invite-email" name="email" placeholder="you@company.com" autocomplete="email" required style="width:100%;min-height:42px;box-sizing:border-box;padding:8px 10px;border-radius:8px;border:1px solid var(--line-strong);background:var(--surface);color:var(--ink)">
          </div>
          <div>
            <label for="invite-password" style="display:block;font-size:0.8125rem;font-weight:500;margin-bottom:4px">Password (min 8 characters)</label>
            <input type="password" id="invite-password" name="password" minlength="8" autocomplete="new-password" required style="width:100%;min-height:42px;box-sizing:border-box;padding:8px 10px;border-radius:8px;border:1px solid var(--line-strong);background:var(--surface);color:var(--ink)">
          </div>
          <div>
            <label for="invite-confirm" style="display:block;font-size:0.8125rem;font-weight:500;margin-bottom:4px">Confirm password</label>
            <input type="password" id="invite-confirm" name="confirm_password" minlength="8" autocomplete="new-password" required style="width:100%;min-height:42px;box-sizing:border-box;padding:8px 10px;border-radius:8px;border:1px solid var(--line-strong);background:var(--surface);color:var(--ink)">
          </div>
          <button type="submit" class="btn" style="width:100%;margin-top:4px">Create account &amp; join {{.Org.Name}}</button>
        </form>
        <p class="muted" style="font-size:0.8125rem;margin-top:12px">Already have an account?</p>
        {{else}}
        <p class="muted" style="font-size:0.875rem">Sign in to accept this invitation and join <strong>{{.Org.Name}}</strong>.</p>
        {{end}}
        <div class="gate-actions">
          {{if .HasGoogle}}<div id="signin"><a class="btn-google" href="{{.GoogleHref}}">{{.GoogleLogo}}<span>Continue with Google</span></a></div>{{end}}
          {{if .HasGitHub}}<p class="gate-primary gate-provider-secondary"><a class="btn-github" href="{{.GitHubHref}}">{{.GitHubLogo}}<span>Continue with GitHub</span></a></p>{{end}}
          {{if .HasMicrosoft}}<p class="gate-primary gate-provider-secondary"><a class="btn-microsoft" href="{{.MicrosoftHref}}">{{.MicrosoftLogo}}<span>Continue with Microsoft</span></a></p>{{end}}
          {{if .HasOIDC}}<p class="gate-primary gate-provider-secondary"><a class="btn-microsoft" href="{{.OIDCHref}}"><span>Continue with {{.OIDCName}}</span></a></p>{{end}}
          {{if .HasLocal}}<p class="gate-primary gate-provider-secondary"><a class="btn ghost" href="{{.LocalHref}}">Sign in with password</a></p>{{end}}
        </div>
      {{else if .AlreadyMember}}
        <p class="muted" style="font-size:0.875rem">Signed in as <strong>{{.Email}}</strong>. You are already an active member of <strong>{{.Org.Name}}</strong>.</p>
        <form method="POST" action="/app/orgs/switch" class="stack-sm">
          <input type="hidden" name="csrf" value="{{.CSRF}}">
          <input type="hidden" name="org_id" value="{{.Org.ID}}">
          <input type="hidden" name="next" value="/app/dashboard">
          <button type="submit" class="btn" style="width:100%">Open {{.Org.Name}}</button>
        </form>
      {{else if .SeatFull}}
        <div class="settings-alert" role="alert">
          <strong>{{.Org.Name}}</strong> is at its seat limit ({{.EnabledCount}} of {{.SeatLimit}} enabled {{if eq .SeatLimit 1}}seat{{else}}seats{{end}} on the {{.PlanName}} plan).
          {{if .Org.OwnerEmail}}Ask <strong>{{.Org.OwnerEmail}}</strong> to free a seat or upgrade the plan.{{else}}Ask an organization admin to free a seat or upgrade the plan.{{end}}
        </div>
        <div class="row" style="justify-content:center;margin-top:8px">
          <a class="btn ghost" href="/app/dashboard">Back to dashboard</a>
        </div>
      {{else}}
        <p class="muted" style="font-size:0.875rem">Signed in as <strong>{{.Email}}</strong>. You can switch organizations or leave at any time from Organization.</p>
        <form method="POST" action="/invite/{{.Token}}" class="stack-sm">
          <input type="hidden" name="csrf" value="{{.CSRF}}">
          <button type="submit" class="btn" style="width:100%">Join {{.Org.Name}}</button>
        </form>
        <form method="POST" action="/auth/logout" style="margin-top:6px">
          <button type="submit" class="ghost btn-xs" style="width:100%">Sign in with a different account</button>
        </form>
      {{end}}
    {{end}}
  </section>
</main>
</body>
</html>`, "__APP_HEAD__", appHeadLinks, 1))))

// Ensure io import stays available for future streaming extensions if needed.
var _ = io.EOF
