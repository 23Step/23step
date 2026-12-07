package api

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) oauthNow() time.Time {
	if s.oauthClock != nil {
		return s.oauthClock()
	}
	return time.Now()
}

func isDeviceFlowClient(clientID string) bool {
	switch strings.TrimSpace(clientID) {
	case "23step-cli", "23step-recorder", "23step-overlay":
		return true
	default:
		return false
	}
}

func (s *Server) allowOAuthDeviceRate(r *http.Request, bucket string) bool {
	if s.oauthDeviceLimit == nil {
		return true
	}
	ipKey := r.RemoteAddr
	if ip, ok := remoteAddrIP(r.RemoteAddr); ok {
		ipKey = ip.String()
	}
	return s.oauthDeviceLimit.allow(bucket+":"+ipKey, s.oauthNow())
}

var oauthDeviceEntryTmpl = template.Must(template.New("oauth_device_entry").Parse(strings.Replace(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Connect a device · 23step</title>
__APP_HEAD__</head><body>
<main class="wrap" style="max-width:520px;margin:48px auto">
  <section class="card stack">
    <div>
      <p class="kicker">23step Device Login</p>
      <h1 style="margin:6px 0 8px">Connect a device</h1>
      <p class="muted">Signed in as <strong>{{.Email}}</strong> ({{.OrgName}}). Enter the 8-character code displayed in your terminal or remote VM.</p>
    </div>
    {{if .Error}}
    <p style="margin:0;padding:10px 12px;border-radius:8px;background:rgba(220,38,38,0.12);color:#fca5a5;font-size:0.875rem">{{.Error}}</p>
    {{end}}
    <form method="GET" action="/oauth/device" class="stack-sm">
      <label class="stack-xs" style="display:flex;flex-direction:column;gap:6px">
        <span class="muted" style="font-size:0.8125rem;font-weight:500">Verification code</span>
        <input type="text" name="user_code" value="{{.UserCode}}" placeholder="BCDF-GHJK" autocomplete="off" autocapitalize="characters" spellcheck="false" required style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:1.25rem;letter-spacing:0.14em;text-align:center;text-transform:uppercase;padding:10px 12px">
      </label>
      <div class="row" style="justify-content:flex-end;gap:10px;margin-top:4px">
        <a href="/app/dashboard" class="ghost btn">Cancel</a>
        <button type="submit" class="btn">Continue</button>
      </div>
    </form>
  </section>
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1)))

var oauthDeviceConfirmTmpl = template.Must(template.New("oauth_device_confirm").Parse(strings.Replace(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Authorize {{.ClientName}} · 23step</title>
__APP_HEAD__</head><body>
<main class="wrap" style="max-width:520px;margin:48px auto">
  <section class="card stack">
    <div>
      <p class="kicker">23step Device Login</p>
      <h1 style="margin:6px 0 8px">Authorize {{.ClientName}}</h1>
      <p class="muted">Signed in as <strong>{{.Email}}</strong> ({{.OrgName}}). Grant <strong>{{.ClientName}}</strong>{{if .Label}} (<code>{{.Label}}</code>){{end}} access to your 23step account (<code>{{.Resource}}</code>)? Approving creates a revocable OAuth 2.1 session in <strong>Account › Connected sessions</strong> with short-lived, auto-refreshing tokens.</p>
    </div>
    <div style="padding:14px 16px;border-radius:10px;border:1px solid rgba(148,163,184,0.25);text-align:center">
      <div class="muted" style="font-size:0.75rem;text-transform:uppercase;letter-spacing:0.08em;margin-bottom:4px">Confirm code matches your terminal</div>
      <div style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:1.625rem;font-weight:700;letter-spacing:0.16em">{{.UserCode}}</div>
    </div>
    <p class="muted" style="margin:0;font-size:0.8125rem">Only approve if you started this sign-in yourself and the code above matches your terminal.</p>
    <ul class="stack-sm" style="margin:0;padding-left:18px">
      {{range .Scopes}}
      <li><code>{{.Name}}</code> — <span class="muted">{{.Description}}</span></li>
      {{end}}
    </ul>
    <form method="POST" action="/oauth/device" class="stack-sm" style="margin-top:8px">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="user_code" value="{{.UserCode}}">
      {{if gt (len .Orgs) 1}}
      <label class="stack-xs" style="display:flex;flex-direction:column;gap:4px">
        <span class="muted" style="font-size:0.8125rem;font-weight:500">Organization</span>
        <select name="org_id" aria-label="Organization">
          {{range .Orgs}}<option value="{{.OrgID}}"{{if eq .OrgID $.OrgID}} selected{{end}}>{{.Name}} ({{.Role}})</option>{{end}}
        </select>
      </label>
      {{end}}
      <div class="row" style="justify-content:flex-end;gap:10px;margin-top:4px">
        <button type="submit" name="decision" value="deny" class="ghost btn">Deny</button>
        <button type="submit" name="decision" value="approve" class="btn">Allow access</button>
      </div>
    </form>
  </section>
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1)))

var oauthDeviceDoneTmpl = template.Must(template.New("oauth_device_done").Parse(strings.Replace(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Title}} · 23step</title>
__APP_HEAD__</head><body>
<main class="wrap" style="max-width:520px;margin:48px auto">
  <section class="card stack">
    <div>
      <p class="kicker">23step Device Login</p>
      <h1 style="margin:6px 0 8px">{{.Title}}</h1>
      <p class="muted">{{.Message}}</p>
    </div>
    <div class="row" style="justify-content:flex-end;gap:10px">
      <a href="/app/account" class="ghost btn">Account › Connected sessions</a>
      <a href="/app/dashboard" class="btn">Open dashboard</a>
    </div>
  </section>
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1)))

// oauthDeviceAuthorization implements RFC 8628 §3.1-3.2 (POST /oauth/device_authorization)
// for first-party headless / remote CLI sign-in without requiring a localhost browser redirect.
func (s *Server) oauthDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	writeOAuthCORS(w)
	if !s.allowOAuthDeviceRate(r, "device-auth") {
		writeOAuthErrorJSON(w, http.StatusTooManyRequests, "slow_down", "too many device authorization requests; wait a moment and try again")
		return
	}

	var clientID, scopeRaw, resourceRaw, labelRaw string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") {
		var body struct {
			ClientID   string `json:"client_id"`
			Scope      string `json:"scope"`
			Resource   string `json:"resource"`
			Label      string `json:"label"`
			DeviceName string `json:"device_name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
			return
		}
		clientID = strings.TrimSpace(body.ClientID)
		scopeRaw = strings.TrimSpace(body.Scope)
		resourceRaw = strings.TrimSpace(body.Resource)
		labelRaw = body.Label
		if labelRaw == "" {
			labelRaw = body.DeviceName
		}
	} else {
		if err := r.ParseForm(); err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "invalid form body")
			return
		}
		clientID = strings.TrimSpace(r.FormValue("client_id"))
		scopeRaw = strings.TrimSpace(r.FormValue("scope"))
		resourceRaw = strings.TrimSpace(r.FormValue("resource"))
		labelRaw = r.FormValue("label")
		if labelRaw == "" {
			labelRaw = r.FormValue("device_name")
		}
	}

	if clientID == "" {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "client_id is required")
		return
	}
	if !isDeviceFlowClient(clientID) {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "unauthorized_client", "client_id is not permitted to use the device authorization grant")
		return
	}
	resource, resOK := s.validOAuthResource(resourceRaw, r)
	if !resOK {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_target", "resource URI is not allowed")
		return
	}
	var scopes []string
	if scopeRaw == "" {
		scopes = []string{tenant.ScopeRead, tenant.ScopeWrite}
	} else {
		scopes = parseRequestedOAuthScopes(scopeRaw)
	}

	now := s.oauthNow().UTC()
	rawDeviceCode, userCode, rec, err := s.accounts.CreateOAuthDeviceCode(r.Context(), tenant.OAuthDeviceCode{
		ClientID:    clientID,
		Resource:    resource,
		Scopes:      scopes,
		Label:       cleanOptionalOAuthLabel(labelRaw),
		IntervalSec: tenant.OAuthDevicePollInterval,
	}, now)
	if err != nil {
		writeOAuthErrorJSON(w, http.StatusInternalServerError, "server_error", "could not create device authorization code")
		return
	}

	issuer := s.oauthIssuerForRequest(r)
	verifyURI := issuer + "/oauth/device"
	verifyURIComplete := verifyURI + "?user_code=" + url.QueryEscape(userCode)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device_code":               rawDeviceCode,
		"user_code":                 userCode,
		"verification_uri":          verifyURI,
		"verification_uri_complete": verifyURIComplete,
		"expires_in":                int(tenant.OAuthDeviceCodeTTL / time.Second),
		"interval":                  rec.IntervalSec,
	})
}

// oauthDeviceVerify handles GET /oauth/device (enter or confirm user_code) and
// POST /oauth/device (approve or deny) for human browser verification in RFC 8628.
func (s *Server) oauthDeviceVerify(w http.ResponseWriter, r *http.Request) {
	email := s.sessionEmail(r)
	if email == "" {
		if r.Method == http.MethodPost {
			http.Error(w, "sign in required", http.StatusUnauthorized)
			return
		}
		nextPath := r.URL.RequestURI()
		if checked, ok := safeNext(nextPath); ok {
			redirectTo(w, r, "/auth/start?next="+url.QueryEscape(checked))
			return
		}
		redirectTo(w, r, "/auth/start?next=%2Foauth%2Fdevice")
		return
	}

	p, ok := s.optionalPrincipal(r)
	if !ok || p.OrgID == "" {
		var oerr error
		p, oerr = s.accounts.EnsureUserOrg(r.Context(), email)
		if oerr != nil {
			s.failPage(w, r, oerr)
			return
		}
	}

	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		if !sameSiteLogout(r) || !s.csrfOK(email, r.FormValue("csrf")) {
			http.Error(w, "invalid or expired authorization form", http.StatusForbidden)
			return
		}
		if chosenOrg := strings.TrimSpace(r.FormValue("org_id")); chosenOrg != "" && chosenOrg != p.OrgID {
			pChosen, cerr := s.accounts.PrincipalForEmailInOrg(r.Context(), email, chosenOrg)
			if cerr != nil || pChosen.OrgID != chosenOrg {
				http.Error(w, "selected organization is not accessible", http.StatusForbidden)
				return
			}
			p = pChosen
		}
	}

	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", oauthConsentCSP(""))

	renderEntry := func(status int, rawCode, errMsg string) {
		w.WriteHeader(status)
		_ = oauthDeviceEntryTmpl.Execute(w, map[string]any{
			"Email":    email,
			"OrgName":  org.Name,
			"UserCode": strings.TrimSpace(rawCode),
			"Error":    errMsg,
		})
	}

	if r.Method == http.MethodGet {
		rawCode := strings.TrimSpace(r.URL.Query().Get("user_code"))
		if rawCode == "" {
			renderEntry(http.StatusOK, "", "")
			return
		}
		if !s.allowOAuthDeviceRate(r, "device-lookup:"+email) {
			renderEntry(http.StatusTooManyRequests, rawCode, "Too many verification attempts. Wait a moment and try again.")
			return
		}
		rec, lerr := s.accounts.LookupOAuthDeviceCodeByUserCode(r.Context(), rawCode, s.oauthNow())
		if lerr != nil {
			msg := "That verification code is invalid. Check your terminal and try again."
			if errors.Is(lerr, tenant.ErrDeviceExpired) {
				msg = "That verification code has expired. Start a new login from your terminal."
			} else if errors.Is(lerr, tenant.ErrForbidden) {
				msg = "That verification code has already been used. Start a new login from your terminal."
			}
			renderEntry(http.StatusBadRequest, rawCode, msg)
			return
		}

		clientName := rec.ClientID
		if sc, ok := staticOAuthClients[rec.ClientID]; ok && sc.ClientName != "" {
			clientName = sc.ClientName
		}
		allOrgs, _ := s.accounts.ListUserOrgs(r.Context(), email)
		var enabledOrgs []tenant.UserOrg
		for _, uo := range allOrgs {
			if uo.Enabled {
				enabledOrgs = append(enabledOrgs, uo)
			}
		}
		scopeItems := make([]oauthConsentScope, 0, len(rec.Scopes))
		for _, sc := range rec.Scopes {
			desc := oauthScopeDescriptions[sc]
			if desc == "" {
				desc = sc
			}
			scopeItems = append(scopeItems, oauthConsentScope{Name: sc, Description: desc})
		}
		_ = oauthDeviceConfirmTmpl.Execute(w, map[string]any{
			"ClientName": clientName,
			"Label":      rec.Label,
			"Email":      email,
			"OrgID":      org.ID,
			"OrgName":    org.Name,
			"Orgs":       enabledOrgs,
			"Resource":   rec.Resource,
			"Scopes":     scopeItems,
			"UserCode":   rec.UserCodeDisplay,
			"CSRF":       s.csrfToken(email),
		})
		return
	}

	// POST /oauth/device — approve or deny the pending device code.
	rawCode := strings.TrimSpace(r.FormValue("user_code"))
	decision := strings.ToLower(strings.TrimSpace(r.FormValue("decision")))
	if decision != "approve" {
		decision = "deny"
	}
	rec, derr := s.accounts.DecideOAuthDeviceCode(r.Context(), rawCode, decision, p.OrgID, email, s.oauthNow())
	if derr != nil {
		msg := "That verification code is invalid or no longer pending. Start a new login from your terminal."
		if errors.Is(derr, tenant.ErrDeviceExpired) {
			msg = "That verification code has expired. Start a new login from your terminal."
		}
		renderEntry(http.StatusBadRequest, rawCode, msg)
		return
	}

	if decision == "approve" {
		_ = s.accounts.Audit(r.Context(), p, "oauth_device_approve", rec.ClientID, strings.Join(rec.Scopes, " "), 0)
		_ = oauthDeviceDoneTmpl.Execute(w, map[string]any{
			"Title":   "Device authorized",
			"Message": "You can close this tab and return to your terminal. Your OAuth 2.1 session for " + org.Name + " will complete automatically.",
		})
		return
	}

	_ = s.accounts.Audit(r.Context(), p, "oauth_device_deny", rec.ClientID, strings.Join(rec.Scopes, " "), 0)
	_ = oauthDeviceDoneTmpl.Execute(w, map[string]any{
		"Title":   "Authorization denied",
		"Message": "The device login request was denied and no tokens were issued. You can close this tab.",
	})
}

// oauthTokenDeviceCode handles POST /oauth/token with grant_type=urn:ietf:params:oauth:grant-type:device_code.
func (s *Server) oauthTokenDeviceCode(w http.ResponseWriter, r *http.Request, deviceCode, clientID, resourceRaw, labelRaw string, now time.Time) {
	deviceCode = strings.TrimSpace(deviceCode)
	clientID = strings.TrimSpace(clientID)
	if deviceCode == "" || clientID == "" {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "device_code and client_id are required")
		return
	}
	if !isDeviceFlowClient(clientID) {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "unauthorized_client", "client_id is not permitted to use the device authorization grant")
		return
	}

	rec, err := s.accounts.PollOAuthDeviceCode(r.Context(), deviceCode, clientID, resourceRaw, now)
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrDeviceAuthPending):
			writeOAuthErrorJSON(w, http.StatusBadRequest, "authorization_pending", "user has not yet approved the device code")
		case errors.Is(err, tenant.ErrDeviceSlowDown):
			writeOAuthErrorJSON(w, http.StatusBadRequest, "slow_down", "polling too frequently; increase your polling interval by 5 seconds")
		case errors.Is(err, tenant.ErrDeviceAccessDenied):
			writeOAuthErrorJSON(w, http.StatusBadRequest, "access_denied", "user denied the device authorization request")
		case errors.Is(err, tenant.ErrDeviceExpired):
			writeOAuthErrorJSON(w, http.StatusBadRequest, "expired_token", "device code has expired; restart device login")
		case errors.Is(err, tenant.ErrDeviceInvalidTarget):
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
		case errors.Is(err, tenant.ErrForbidden):
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "client_id mismatch")
		default:
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "device code is invalid or already used")
		}
		return
	}

	if _, ok := s.accounts.MemberRole(r.Context(), rec.OrgID, rec.UserEmail); !ok {
		writeOAuthErrorJSON(w, http.StatusForbidden, "access_denied", "user is not an active member of this organization")
		return
	}

	sessionLabel := cleanOptionalOAuthLabel(rec.Label)
	if sessionLabel == "" {
		sessionLabel = cleanOptionalOAuthLabel(labelRaw)
	}
	accessTok, refreshTok, tok, err := s.accounts.CreateOAuthTokenPairWithLabel(
		r.Context(), "", rec.OrgID, rec.UserEmail, rec.ClientID, sessionLabel, rec.Resource, rec.Scopes, now,
	)
	if err != nil {
		writeOAuthErrorJSON(w, http.StatusInternalServerError, "server_error", "could not issue token")
		return
	}
	orgName := ""
	if org, oerr := s.accounts.Org(r.Context(), tok.OrgID); oerr == nil {
		orgName = org.Name
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  accessTok,
		"token_type":    "Bearer",
		"expires_in":    int(tenant.OAuthAccessTTL / time.Second),
		"refresh_token": refreshTok,
		"scope":         strings.Join(tok.Scopes, " "),
		"email":         tok.UserEmail,
		"org_id":        tok.OrgID,
		"org_name":      orgName,
		"session_id":    tok.FamilyID,
	})
}
