package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/mcp"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) appBase(r *http.Request) string {
	if s.appURL != "" {
		return s.appURL
	}
	return s.base(r)
}

func (s *Server) appPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, "/app/dashboard") {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		s.writeGate(w, r, http.StatusOK, "Sign in to open 23step")
		return
	}
	if (p.Session || p.Has(tenant.ScopeUI)) && (r.Method == http.MethodGet || r.Method == http.MethodHead) && !wantsJSON(r) && r.Header.Get("Authorization") == "" {
		http.Redirect(w, r, stepsLanding(r), http.StatusFound)
		return
	}
	s.renderAccount(w, r, p)
}

func accountReturnPath(r *http.Request, defaultPath string) string {
	if r != nil && r.URL != nil && r.URL.RawQuery != "" {
		if cand, ok := safeNext(defaultPath + "?" + r.URL.RawQuery); ok {
			return cand
		}
	}
	return defaultPath
}

func createKeyQueryMode(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("create")))
	return v == "1" || v == "true" || v == "yes"
}

type keyScopeOption struct {
	Value    string
	Label    string
	Hint     string
	Selected bool
}

var baseKeyScopeOptions = []keyScopeOption{
	{Value: "runs:read", Label: "runs:read (MCP)", Hint: "Reads and summarizes runs over MCP or 23step Overlay."},
	{Value: "runs:write", Label: "runs:write (upload)", Hint: "Uploads agent turns, tool calls, commands, and browser frames."},
	{Value: "ui", Label: "ui (web viewer & token sign-in)", Hint: "Opens runs and sessions in the web app."},
	{Value: "runs:read runs:write", Label: "both (runs:read + runs:write)", Hint: "Uploads agent runs and powers 23step Overlay & MCP with a single key."},
	{Value: "runs:read ui", Label: "runs:read + ui", Hint: "Reads runs over MCP and signs in to the web viewer."},
	{Value: "runs:read runs:write ui", Label: "all (runs:read + runs:write + ui)", Hint: "Full read, upload, and web viewer access."},
	{Value: "plugins:read", Label: "plugins:read (Plugin MCP read & prompts)", Hint: "Quickly reads plugin reports, tasks, comments, and ready-made prompts over MCP."},
	{Value: "plugins:comment", Label: "plugins:comment (Plugin MCP comments)", Hint: "Writes comments on plugin documents and tasks over MCP."},
	{Value: "plugins:tasks", Label: "plugins:tasks (Plugin MCP mark tasks done)", Hint: "Marks identified plugin tasks done or reopened over MCP."},
	{Value: "plugins:read plugins:comment", Label: "plugins:read + plugins:comment (Plugin MCP review)", Hint: "Reads plugin data & ready-made prompts and posts review comments over MCP."},
	{Value: "plugins:read plugins:tasks", Label: "plugins:read + plugins:tasks (Plugin MCP task runner)", Hint: "Reads plugin tasks & ready-made prompts and marks completed tasks done over MCP."},
	{Value: "plugins:read plugins:comment plugins:tasks", Label: "plugins:all (Plugin MCP read + comment + tasks)", Hint: "Full separate Plugin MCP key: read reports & prompts, write comments, and mark tasks done across all plugins."},
	{Value: "runs:read plugins:read plugins:comment plugins:tasks", Label: "runs:read + plugins:all (Unified MCP)", Hint: "Reads runs and grants full Plugin MCP permissions (read, comment, mark tasks done)."},
}

func parseKeySetupDefaults(r *http.Request, createMode bool) (keyName, selectedScope string) {
	selectedScope = "runs:read"
	if createMode {
		selectedScope = "runs:write"
	}
	if r != nil && r.URL != nil {
		q := r.URL.Query()
		if rawScopes := strings.TrimSpace(q.Get("scopes")); rawScopes != "" {
			tokens := strings.FieldsFunc(rawScopes, func(c rune) bool {
				return c == ' ' || c == '\t' || c == ',' || c == '+'
			})
			var expanded []string
			for _, tok := range tokens {
				switch strings.ToLower(strings.TrimSpace(tok)) {
				case "":
				case "both", "read+write", "write+read":
					expanded = append(expanded, tenant.ScopeRead, tenant.ScopeWrite)
				case "all":
					expanded = append(expanded, tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeUI)
				case "plugins", "plugins:all":
					expanded = append(expanded, tenant.ScopePluginsRead, tenant.ScopePluginsComment, tenant.ScopePluginsTasks)
				case "write":
					expanded = append(expanded, tenant.ScopeWrite)
				case "read":
					expanded = append(expanded, tenant.ScopeRead)
				default:
					expanded = append(expanded, tok)
				}
			}
			if norm, ok := tenant.ValidKeyScopes(expanded); ok && len(norm) > 0 {
				selectedScope = strings.Join(norm, " ")
			}
		}
		if rawName := strings.TrimSpace(q.Get("name")); rawName != "" {
			var b strings.Builder
			count := 0
			for _, ch := range rawName {
				if ch < 0x20 || ch == 0x7f {
					continue
				}
				b.WriteRune(ch)
				count++
				if count >= 64 {
					break
				}
			}
			keyName = strings.TrimSpace(b.String())
		}
	}
	if createMode && keyName == "" {
		switch {
		case selectedScope == "runs:read":
			keyName = "23step-mcp"
		case selectedScope == "runs:write":
			keyName = "23step-agent"
		case strings.Contains(selectedScope, "plugins:"):
			keyName = "23step-plugin-mcp"
		default:
			keyName = "23step"
		}
	}
	return keyName, selectedScope
}

func buildKeyScopeOptions(selected string) ([]keyScopeOption, string) {
	out := make([]keyScopeOption, len(baseKeyScopeOptions))
	hint := baseKeyScopeOptions[1].Hint
	matched := false
	for i, opt := range baseKeyScopeOptions {
		opt.Selected = opt.Value == selected
		if opt.Selected {
			hint = opt.Hint
			matched = true
		}
		out[i] = opt
	}
	if !matched && selected != "" {
		customHint := "Custom API key permission set (" + selected + ")."
		out = append(out, keyScopeOption{
			Value:    selected,
			Label:    selected,
			Hint:     customHint,
			Selected: true,
		})
		hint = customHint
	}
	return out, hint
}

func (s *Server) accountPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, accountReturnPath(r, "/app/account")) {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to open account")
		return
	}
	if !p.CanMintTokens() {
		if wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to open account")
			return
		}
		s.writeGate(w, r, http.StatusForbidden, s.humanSignInRequired("manage account and API keys"))
		return
	}
	if createKeyQueryMode(r) {
		s.renderCreateKeyPage(w, r, p)
		return
	}
	if bq := strings.TrimSpace(r.URL.Query().Get("billing")); bq != "" {
		http.Redirect(w, r, "/app/billing?billing="+url.QueryEscape(bq), http.StatusFound)
		return
	}
	s.renderAccount(w, r, p)
}

func (s *Server) newAPIKeyPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, accountReturnPath(r, "/app/keys/new")) {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to create an API key")
		return
	}
	if !p.CanMintTokens() {
		if wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to create keys")
			return
		}
		s.writeGate(w, r, http.StatusForbidden, s.humanSignInRequired("create API keys"))
		return
	}
	s.renderCreateKeyPage(w, r, p)
}

func (s *Server) renderCreateKeyPage(w http.ResponseWriter, r *http.Request, p tenant.Principal) {
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	keyName, selectedScope := parseKeySetupDefaults(r, true)
	scopeOpts, scopeHint := buildKeyScopeOptions(selectedScope)
	progressBar := false
	if r != nil && r.URL != nil {
		rawProg := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("progress")))
		if rawProg == "" {
			rawProg = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("progress_bar")))
		}
		if rawProg == "1" || rawProg == "true" || rawProg == "yes" || rawProg == "on" {
			progressBar = true
		} else if rawProg == "" && s.accounts != nil {
			if notif, nerr := s.accounts.MemberNotifications(r.Context(), p.OrgID, p.Email); nerr == nil && notif.HasShowProgressBar {
				progressBar = notif.ShowProgressBar
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", appPageCSP())
	if err := createKeyPageTmpl.Execute(w, map[string]any{
		"Org":          org,
		"KeyName":      keyName,
		"ScopeOptions": scopeOpts,
		"ScopeHint":    scopeHint,
		"ProgressBar":  progressBar,
		"Header":       s.pageHeader(r, "account"),
	}); err != nil {
		log.Printf("create key page: %v", err)
	}
}

type accountKeyScopeChip struct {
	Label string
	Class string
}

type accountKeyView struct {
	ID           string
	Name         string
	Prefix       string
	Last4        string
	Scopes       string
	ScopeChips   []accountKeyScopeChip
	KindLabel    string
	KindClass    string
	Revoked      bool
	CreatedAt    string
	CreatedLabel string
	HasCreatedAt bool
	RevokedAt    string
	RevokedLabel string
	HasRevokedAt bool
}

func formatAccountKeyTime(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC().Format("2 Jan 2006, 15:04") + " UTC", true
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.UTC().Format("2 Jan 2006, 15:04") + " UTC", true
	}
	return raw, true
}

func classifyAccountKeyScopes(raw string) (kindLabel, kindClass string, chips []accountKeyScopeChip) {
	tokens := strings.Fields(raw)
	hasRuns := false
	hasPlugins := false
	hasUI := false
	chips = make([]accountKeyScopeChip, 0, len(tokens))
	for _, tok := range tokens {
		cls := "is-run"
		switch {
		case strings.HasPrefix(tok, "plugins:"):
			hasPlugins = true
			cls = "is-plugin"
		case tok == tenant.ScopeUI:
			hasUI = true
			cls = "is-ui"
		default:
			hasRuns = true
			cls = "is-run"
		}
		chips = append(chips, accountKeyScopeChip{Label: tok, Class: cls})
	}
	switch {
	case hasPlugins && hasRuns:
		kindLabel, kindClass = "Unified MCP", "is-unified"
	case hasPlugins:
		kindLabel, kindClass = "Plugin MCP", "is-plugin"
	case hasUI && !hasRuns:
		kindLabel, kindClass = "Web UI", "is-ui"
	default:
		kindLabel, kindClass = "API key", "is-api"
	}
	return kindLabel, kindClass, chips
}

func buildAccountKeyViews(keys []tenant.KeyInfo) (views []accountKeyView, activeCount, revokedCount int) {
	views = make([]accountKeyView, 0, len(keys))
	for _, k := range keys {
		kindLabel, kindClass, chips := classifyAccountKeyScopes(k.Scopes)
		createdLabel, hasCreated := formatAccountKeyTime(k.CreatedAt)
		revokedLabel, hasRevoked := formatAccountKeyTime(k.RevokedAt)
		if k.Revoked {
			revokedCount++
		} else {
			activeCount++
		}
		views = append(views, accountKeyView{
			ID:           k.ID,
			Name:         k.Name,
			Prefix:       k.Prefix,
			Last4:        k.Last4,
			Scopes:       k.Scopes,
			ScopeChips:   chips,
			KindLabel:    kindLabel,
			KindClass:    kindClass,
			Revoked:      k.Revoked,
			CreatedAt:    k.CreatedAt,
			CreatedLabel: createdLabel,
			HasCreatedAt: hasCreated,
			RevokedAt:    k.RevokedAt,
			RevokedLabel: revokedLabel,
			HasRevokedAt: hasRevoked,
		})
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].Revoked != views[j].Revoked {
			return !views[i].Revoked
		}
		if views[i].Revoked {
			if views[i].RevokedAt != views[j].RevokedAt {
				return views[i].RevokedAt > views[j].RevokedAt
			}
		}
		return views[i].CreatedAt > views[j].CreatedAt
	})
	return views, activeCount, revokedCount
}

type accountOAuthSessionView struct {
	FamilyID      string
	ClientName    string
	Label         string
	UserEmail     string
	Resource      string
	ScopeChips    []accountKeyScopeChip
	CreatedAt     string
	CreatedLabel  string
	HasCreatedAt  bool
	LastUsedAt    string
	LastUsedLabel string
	HasLastUsed   bool
	Revoked       bool
	Expired       bool
}

func oauthClientDisplayName(clientID string) string {
	if sc, ok := staticOAuthClients[clientID]; ok && sc.ClientName != "" {
		return sc.ClientName
	}
	if strings.HasPrefix(clientID, "https://") {
		if u, err := url.Parse(clientID); err == nil && u.Host != "" {
			return u.Host
		}
	}
	if clientID == "" {
		return "OAuth client"
	}
	return clientID
}

func buildAccountOAuthSessionViews(sessions []tenant.OAuthSessionSummary) (views []accountOAuthSessionView, activeCount int) {
	views = make([]accountOAuthSessionView, 0, len(sessions))
	for _, sess := range sessions {
		_, _, chips := classifyAccountKeyScopes(strings.Join(sess.Scopes, " "))
		createdLabel, hasCreated := formatAccountKeyTime(sess.CreatedAt)
		lastUsedLabel, hasLastUsed := formatAccountKeyTime(sess.LastUsedAt)
		if !sess.Revoked && !sess.Expired {
			activeCount++
		}
		views = append(views, accountOAuthSessionView{
			FamilyID:      sess.FamilyID,
			ClientName:    oauthClientDisplayName(sess.ClientID),
			Label:         sess.Label,
			UserEmail:     sess.UserEmail,
			Resource:      sess.Resource,
			ScopeChips:    chips,
			CreatedAt:     sess.CreatedAt,
			CreatedLabel:  createdLabel,
			HasCreatedAt:  hasCreated,
			LastUsedAt:    sess.LastUsedAt,
			LastUsedLabel: lastUsedLabel,
			HasLastUsed:   hasLastUsed,
			Revoked:       sess.Revoked,
			Expired:       sess.Expired,
		})
	}
	return views, activeCount
}

func (s *Server) renderAccount(w http.ResponseWriter, r *http.Request, p tenant.Principal) {
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	keys, err := s.accounts.ListKeys(r.Context(), p)
	if err != nil {
		s.fail(w, err)
		return
	}
	oauthRaw, _ := s.accounts.ListOAuthSessions(r.Context(), p, s.oauthNow().UTC())
	oauthViews, activeOAuth := buildAccountOAuthSessionViews(oauthRaw)
	relayKeys, _ := s.accounts.ListRelayInstances(r.Context(), p)
	plan := s.effectivePlan(org)
	keyName, selectedScope := parseKeySetupDefaults(r, false)
	scopeOpts, scopeHint := buildKeyScopeOptions(selectedScope)
	scopeHintMap := make(map[string]string, len(scopeOpts))
	for _, opt := range scopeOpts {
		scopeHintMap[opt.Value] = opt.Hint
	}
	scopeHintsJSON, _ := json.Marshal(scopeHintMap)
	keyViews, activeKeys, revokedKeys := buildAccountKeyViews(keys)
	planStatus := strings.TrimSpace(org.PlanStatus)
	if planStatus == "" {
		planStatus = "active"
	}
	var userOrgs []tenant.UserOrg
	accountCSRF := ""
	if p.Session && strings.TrimSpace(p.Email) != "" {
		accountCSRF = s.csrfToken(p.Email)
		if allOrgs, oerr := s.accounts.ListUserOrgs(r.Context(), p.Email); oerr == nil {
			for _, uo := range allOrgs {
				if uo.Enabled {
					userOrgs = append(userOrgs, uo)
				}
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	if err := appPageTmpl.Execute(w, map[string]any{
		"Org":                org,
		"UserOrgs":           userOrgs,
		"TotalOrgCount":      len(userOrgs),
		"CSRF":               accountCSRF,
		"APIKeysDisabled":    org.APIKeysDisabled,
		"Plan":               plan.Name,
		"PlanStatus":         planStatus,
		"OAuthSessions":      oauthViews,
		"TotalOAuthCount":    len(oauthViews),
		"ActiveOAuthCount":   activeOAuth,
		"Keys":               keyViews,
		"TotalKeyCount":      len(keyViews),
		"ActiveKeyCount":     activeKeys,
		"RevokedKeyCount":    revokedKeys,
		"RelayKeys":          relayKeys,
		"TotalRelayCount":    len(relayKeys),
		"ShowBadgeRelayCard": s.showBadgeRelayCard(),
		"CanMintBadgeRelay":  s.canMintBadgeRelay(r.Context(), p),
		"Session":            p.CanMintTokens(),
		"KeyName":            keyName,
		"ScopeOptions":       scopeOpts,
		"ScopeHint":          scopeHint,
		"ScopeHintsJSON":     template.JS(scopeHintsJSON),
		"Header":             s.pageHeader(r, "account"),
	}); err != nil {
		log.Printf("app page: %v", err)
	}
}

func stepsLanding(r *http.Request) string {
	q := r.URL.Query()
	keep := url.Values{}
	for _, key := range []string{"view", "author", "q", "in", "kind", "session_id", "harness", "model", "hostname", "visibility", "discoverability", "status", "sort", "dir", "layout", "offset", "has_screenshots", "with_screenshots", "has_errors", "with_errors", "errors", "cursor", "empty"} {
		if values, ok := q[key]; ok {
			keep[key] = values
		}
	}
	if len(keep) > 0 {
		return "/app/runs?" + keep.Encode()
	}
	dashKeep := url.Values{}
	for _, key := range []string{"scope", "range", "team_id", "member"} {
		if values, ok := q[key]; ok {
			dashKeep[key] = values
		}
	}
	if len(dashKeep) > 0 {
		return "/app/dashboard?" + dashKeep.Encode()
	}
	return "/app/dashboard"
}

var appPageTmpl = template.Must(template.New("app").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Account · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap stack account-page">
  <section class="card account-hero">
    <div class="account-hero-head">
      <div class="account-hero-title">
        <span class="kicker">Workspace &amp; credentials</span>
        <h1>Account</h1>
        <p class="account-hero-meta">{{.Org.Name}} · {{.Org.OwnerEmail}} · plan {{.Plan}}</p>
      </div>
      <div class="row account-hero-actions">
        <a class="btn ghost btn-sm" href="/app/settings">Settings</a>
        <a class="btn ghost btn-sm" href="/app/billing">Billing &amp; plans →</a>
      </div>
    </div>
    <div class="account-stats" aria-label="Account summary">
      <div class="account-stat">
        <span class="account-stat-label">Workspace</span>
        <strong class="account-stat-val">{{.Org.Name}}</strong>
      </div>
      <div class="account-stat">
        <span class="account-stat-label">Plan</span>
        <strong class="account-stat-val">{{.Plan}} <span class="account-plan-pill">{{.PlanStatus}}</span></strong>
      </div>
      <div class="account-stat">
        <span class="account-stat-label">OAuth sessions</span>
        <strong class="account-stat-val"><span class="account-dot{{if gt .ActiveOAuthCount 0}} is-on{{end}}" aria-hidden="true"></span>{{.ActiveOAuthCount}}</strong>
      </div>
      <div class="account-stat">
        <span class="account-stat-label">Active keys</span>
        <strong class="account-stat-val"><span class="account-dot{{if and (not .APIKeysDisabled) (gt .ActiveKeyCount 0)}} is-on{{end}}" aria-hidden="true"></span>{{.ActiveKeyCount}}</strong>
      </div>
      <div class="account-stat">
        <span class="account-stat-label">Revoked keys</span>
        <strong class="account-stat-val account-stat-muted">{{.RevokedKeyCount}}</strong>
      </div>
    </div>
  </section>

  {{if .Session}}
  <section class="card account-keys-card" id="your-organizations">
    <div class="account-section-head">
      <div>
        <div class="account-section-title">
          <h2>Organizations</h2>
          <span class="count-pill">{{.TotalOrgCount}}</span>
        </div>
        <p class="muted account-section-sub">Switch between workspaces, create a new organization for your team or open-source project, or leave organizations you no longer contribute to.</p>
      </div>
      <div class="row">
        <button type="button" class="btn btn-sm" data-org-create-open>+ Create organization</button>
      </div>
    </div>
    <ul class="org-roster">
      {{range .UserOrgs}}
      <li class="org-member-row">
        <div class="org-member-id">
          <span class="org-member-avatar" aria-hidden="true">{{if eq .OrgID $.Org.ID}}✓{{else}}●{{end}}</span>
          <span class="org-member-email">{{.Name}}</span>
          <span class="badge">{{.Role}}</span>
          <span class="badge">{{.EffectivePlanDisplayName}}</span>
          {{if eq .OrgID $.Org.ID}}<span class="member-state is-on">Active</span>{{end}}
        </div>
        <div class="org-member-actions">
          {{if ne .OrgID $.Org.ID}}
          <form method="POST" action="/app/orgs/switch" data-org-switch-form>
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="org_id" value="{{.OrgID}}">
            <input type="hidden" name="next" value="/app/account">
            <button type="submit" class="ghost btn-xs">Switch</button>
          </form>
          {{else}}
          <a class="ghost btn btn-xs" href="/app/settings#org-invites">Manage &amp; invites</a>
          {{end}}
          {{if ne .Role "owner"}}
          <form method="POST" action="/app/orgs/leave" data-confirm-leave="{{.Name}}">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="org_id" value="{{.OrgID}}">
            <button type="submit" class="ghost btn-xs danger-ghost">Leave</button>
          </form>
          {{end}}
        </div>
      </li>
      {{end}}
    </ul>
  </section>
  {{end}}

  <section class="card account-keys-card" id="connected-sessions">
    <div class="account-section-head">
      <div>
        <div class="account-section-title">
          <h2>Connected sessions (OAuth 2.1)</h2>
          <span class="count-pill">{{.TotalOAuthCount}}</span>
        </div>
        <p class="muted account-section-sub">Short-lived, auto-refreshing OAuth 2.1 sessions created by <code>23step login</code>, 23step Overlay, and MCP clients. Revoke any device or client immediately.</p>
      </div>
    </div>
    <div class="account-keys-list">
      {{if gt .TotalOAuthCount 0}}
      <div class="account-keys-head" aria-hidden="true">
        <span>Session</span>
        <span>Permissions</span>
        <span>Connected</span>
        <span>Last used</span>
        <span class="account-keys-head-right">Status</span>
      </div>
      {{end}}
      <ul class="account-keys-ul">{{range .OAuthSessions}}<li class="account-key-row{{if or .Revoked .Expired}} is-revoked{{end}}">
        <div class="key-id-cell">
          <div class="key-name-row">
            <strong class="key-name">{{if .Label}}{{.Label}}{{else}}{{.ClientName}}{{end}}</strong>
            <span class="key-kind-pill is-api">{{.ClientName}}</span>
          </div>
          <span class="key-mask">{{.UserEmail}}{{if .Resource}} · {{.Resource}}{{end}}</span>
        </div>
        <div class="key-scopes-cell">
          <span class="scopes">{{range .ScopeChips}}<span class="scope-chip {{.Class}}">{{.Label}}</span>{{end}}</span>
        </div>
        <div class="key-date-cell" data-date-kind="created">
          <span class="key-date-label">Connected</span>
          {{if .HasCreatedAt}}<time class="localtime" datetime="{{.CreatedAt}}" title="{{.CreatedAt}}">{{.CreatedLabel}}</time>{{else}}<span class="key-date-none">—</span>{{end}}
        </div>
        <div class="key-date-cell" data-date-kind="last_used">
          <span class="key-date-label">Last used</span>
          {{if .HasLastUsed}}<time class="localtime" datetime="{{.LastUsedAt}}" title="{{.LastUsedAt}}">{{.LastUsedLabel}}</time>{{else}}<span class="key-date-none">—</span>{{end}}
        </div>
        <div class="key-action-cell">
          {{if and $.Session (not .Revoked) (not .Expired)}}<span class="key-status is-active">Active</span><form method="POST" action="/app/oauth-sessions/{{.FamilyID}}/revoke"><button class="ghost btn-xs danger-ghost" type="submit">Revoke</button></form>{{else if .Revoked}}<span class="key-status is-revoked">Revoked</span>{{else}}<span class="key-status is-revoked">Expired</span>{{end}}
        </div>
      </li>{{else}}<li class="account-keys-empty"><p class="muted">No OAuth sessions connected yet. Run <code>23step login</code> in your terminal or connect an MCP client to sign in without static API keys.</p></li>{{end}}</ul>
    </div>
  </section>

  <section class="card account-keys-card">
    <div class="account-section-head">
      <div>
        <div class="account-section-title">
          <h2>API keys</h2>
          <span class="count-pill">{{.TotalKeyCount}}</span>
        </div>
        <p class="muted account-section-sub">Optional static <code>st_</code> keys for scripts, CI, or local tools without browser login. Recommended: use <code>23step login</code> (OAuth 2.1) above.</p>
      </div>
    </div>

    {{if .APIKeysDisabled}}
    <div class="settings-alert" role="status" style="margin-bottom:16px">
      <strong>Static API keys are disabled by your organization admin.</strong> Creating new <code>st_</code> keys is blocked and existing static keys are rejected. Sign in with OAuth 2.1 using <code>23step login</code> (or re-enable API keys in <a href="/app/settings#settings-auth-policy">Settings</a>).
    </div>
    {{end}}

    <div class="account-key-guide" aria-label="Difference between API keys and Plugin MCP keys">
      <article class="key-type-card is-api">
        <div class="key-type-head">
          <span class="key-type-badge is-api">Create API key</span>
          <span class="key-type-tag">Runs · Hooks · Core MCP</span>
        </div>
        <h3>Standard &amp; custom API keys</h3>
        <p>Use the form below when you want a key for agent telemetry uploads, 23step Overlay, web viewer sign-in, or inspecting runs over core MCP—or any custom scope mix.</p>
        <dl class="key-type-meta">
          <div><dt>Scopes</dt><dd><code>runs:write</code>, <code>runs:read</code>, <code>ui</code> (or combined)</dd></div>
          <div><dt>Endpoints</dt><dd><code>POST /runs</code>, <code>/v1/traces</code>, <code>POST /mcp</code></dd></div>
          <div><dt>Best for</dt><dd>Local agent hooks, desktop Overlay, run &amp; session debugging</dd></div>
        </dl>
        {{if .Session}}<div class="key-type-foot"><a class="btn ghost btn-xs" href="#account-create-key" data-focus-key-form>Create API key ↓</a></div>{{end}}
      </article>

      <article class="key-type-card is-plugin">
        <div class="key-type-head">
          <span class="key-type-badge is-plugin">Create Plugin MCP key</span>
          <span class="key-type-tag">Plugins only · Least privilege</span>
        </div>
        <h3>Dedicated Plugin MCP keys</h3>
        <p>Shortcut that pre-selects an isolated key scoped strictly to Session Marketplace plugins—so agents and CI bots can collaborate on plugin findings without access to raw runs, uploads, or web UI login.</p>
        <dl class="key-type-meta">
          <div><dt>Scopes</dt><dd><code>plugins:read</code>, <code>plugins:comment</code>, <code>plugins:tasks</code></dd></div>
          <div><dt>Endpoints</dt><dd><code>POST /mcp/plugins</code> or <code>/mcp/plugins/&lt;plugin&gt;</code></dd></div>
          <div><dt>Best for</dt><dd>Reading plugin digests &amp; ready-made fix prompts, commenting, marking tasks done</dd></div>
        </dl>
        {{if .Session}}<div class="key-type-foot"><a class="btn ghost btn-xs" href="/app/keys/new?scopes=plugins%3Aread+plugins%3Acomment+plugins%3Atasks&amp;name=23step-plugin-mcp" title="Create a separate API key for Plugin MCP (read data &amp; prompts, comment, mark tasks done)">Create Plugin MCP key →</a></div>{{end}}
      </article>
    </div>

    <p class="account-oauth-note">
      <span class="account-oauth-pill">OAuth 2.1</span>
      <span class="account-oauth-text">Interactive MCP clients (Antigravity, Claude Code, Cursor, Codex, Gemini CLI) can also sign in automatically via MCP OAuth 2.1—use static <code>st_</code> keys for hooks, scripts, and headless/CI workflows.</span>
    </p>

    {{if and .Session (not .APIKeysDisabled)}}
    <div id="account-create-key" class="account-create-panel">
      <form class="account-key-form" method="POST" action="/app/keys">
        <div class="account-field account-field-name">
          <label for="account-key-name">Key name</label>
          <input id="account-key-name" name="name" value="{{.KeyName}}" placeholder="key name" aria-label="Key name" autocomplete="off">
        </div>
        <div class="account-field account-field-scopes">
          <label for="account-key-scopes">Permissions</label>
          <select id="account-key-scopes" name="scopes" aria-label="Scopes">{{range .ScopeOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select>
        </div>
        <div class="account-field account-field-submit">
          <button type="submit">Create API key</button>
        </div>
      </form>
      <p id="account-scope-hint" class="account-scope-hint">{{.ScopeHint}}</p>
    </div>
    {{end}}

    <div class="account-keys-list" data-keys-root>
      <div class="account-keys-toolbar">
        <span class="account-keys-subhead">Issued keys</span>
        {{if gt .TotalKeyCount 0}}
        <div class="seg account-key-filter" role="tablist" aria-label="Filter API keys">
          <button type="button" class="seg-btn is-on" role="tab" aria-selected="true" data-key-filter="all">All ({{.TotalKeyCount}})</button>
          <button type="button" class="seg-btn" role="tab" aria-selected="false" data-key-filter="active">Active ({{.ActiveKeyCount}})</button>
          <button type="button" class="seg-btn" role="tab" aria-selected="false" data-key-filter="revoked">Revoked ({{.RevokedKeyCount}})</button>
        </div>
        {{end}}
      </div>
      {{if gt .TotalKeyCount 0}}
      <div class="account-keys-head" aria-hidden="true">
        <span>Key</span>
        <span>Permissions</span>
        <span>Created</span>
        <span>Revoked</span>
        <span class="account-keys-head-right">Status</span>
      </div>
      {{end}}
      <ul class="account-keys-ul">{{range .Keys}}<li class="account-key-row{{if .Revoked}} is-revoked{{end}}" data-key-state="{{if .Revoked}}revoked{{else}}active{{end}}">
        <div class="key-id-cell">
          <div class="key-name-row">
            <strong class="key-name">{{.Name}}</strong>
            <span class="key-kind-pill {{.KindClass}}">{{.KindLabel}}</span>
          </div>
          <span class="key-mask">····{{.Last4}}</span>
        </div>
        <div class="key-scopes-cell">
          <span class="scopes">{{range .ScopeChips}}<span class="scope-chip {{.Class}}">{{.Label}}</span>{{end}}</span>
        </div>
        <div class="key-date-cell" data-date-kind="created">
          <span class="key-date-label">Created</span>
          {{if .HasCreatedAt}}<time class="localtime" datetime="{{.CreatedAt}}" title="{{.CreatedAt}}">{{.CreatedLabel}}</time>{{else}}<span class="key-date-none">—</span>{{end}}
        </div>
        <div class="key-date-cell" data-date-kind="revoked">
          <span class="key-date-label">Revoked</span>
          {{if .Revoked}}{{if .HasRevokedAt}}<time class="localtime is-revoked-time" datetime="{{.RevokedAt}}" title="{{.RevokedAt}}">{{.RevokedLabel}}</time>{{else}}<span class="key-date-unrecorded" title="Revoked before revocation timestamps were recorded">Not recorded</span>{{end}}{{else}}<span class="key-date-none" aria-label="Not revoked">—</span>{{end}}
        </div>
        <div class="key-action-cell">
          {{if and $.Session (not .Revoked)}}<span class="key-status is-active">Active</span><form method="POST" action="/app/keys/{{.ID}}/revoke"><button class="ghost btn-xs danger-ghost" type="submit">Revoke</button></form>{{else if not .Revoked}}<span class="key-status is-active">Active</span>{{else}}<span class="key-status is-revoked">Revoked</span>{{end}}
        </div>
      </li>{{else}}<li class="account-keys-empty"><p class="muted">No API keys created yet. Use the form above to mint your first key.</p></li>{{end}}</ul>
      <p class="account-filter-empty muted" data-filter-empty hidden>No keys match this filter.</p>
    </div>
  </section>

  {{if .ShowBadgeRelayCard}}
  <section id="badge-relay" class="card account-keys-card">
    <div class="account-section-head">
      <div>
        <div class="account-section-title">
          <h2>Self-hosted badge relay</h2>
          <span class="count-pill">{{.TotalRelayCount}}</span>
        </div>
        <p class="muted account-section-sub"><strong>Enterprise plan.</strong> Mint an <code>sr_</code> relay key so your firewalled self-hosted Enterprise VPC server can render live CodeStamp &amp; LastLook SVG badges on GitHub/GitLab PRs without opening firewall holes—clicking the badge redirects straight to your internal URL.</p>
      </div>
    </div>
    {{if and .Session .CanMintBadgeRelay}}
    <div class="account-create-panel">
      <form class="account-key-form" method="POST" action="/app/relay-keys">
        <div class="account-field account-field-name">
          <label for="relay-name">Instance name</label>
          <input id="relay-name" name="name" placeholder="Acme VPC" autocomplete="off">
        </div>
        <div class="account-field account-field-scopes">
          <label for="relay-base-url">Enterprise / self-hosted URL</label>
          <input id="relay-base-url" name="base_url" placeholder="https://23step.internal.corp" autocomplete="off" required>
        </div>
        <div class="account-field account-field-submit">
          <button type="submit">Create relay key</button>
        </div>
      </form>
    </div>
    {{else if .Session}}
    <div class="account-create-panel">
      <p class="muted">Cloud Badge Relay key minting is included with <strong>23step Enterprise</strong>. Public self-hosted servers continue to serve direct CodeStamp badges without a relay. <a href="/app/billing/enterprise">Upgrade to Enterprise →</a></p>
    </div>
    {{end}}
    <div class="account-keys-list">
      <ul class="account-keys-ul">{{range .RelayKeys}}<li class="account-key-row{{if .Revoked}} is-revoked{{end}}">
        <div class="key-id-cell">
          <div class="key-name-row">
            <strong class="key-name">{{.Name}}</strong>
            <span class="key-kind-pill is-api">Relay</span>
          </div>
          <span class="key-mask">····{{.Last4}} · redirects to <code>{{.BaseURL}}</code></span>
        </div>
        <div class="key-action-cell">
          {{if and $.Session (not .Revoked)}}<span class="key-status is-active">Active</span><form method="POST" action="/app/relay-keys/{{.ID}}/revoke"><button class="ghost btn-xs danger-ghost" type="submit">Revoke</button></form>{{else if not .Revoked}}<span class="key-status is-active">Active</span>{{else}}<span class="key-status is-revoked">Revoked</span>{{end}}
        </div>
      </li>{{else}}<li class="account-keys-empty"><p class="muted">{{if .CanMintBadgeRelay}}No self-hosted badge relay keys yet. Create an Enterprise relay key above to connect your VPC server.{{else}}No self-hosted badge relay keys.{{end}}</p></li>{{end}}</ul>
    </div>
  </section>
  {{end}}
</main>
<script>
(function () {
  var times = document.querySelectorAll(".account-page time.localtime");
  for (var t = 0; t < times.length; t++) {
    if (times[t].getAttribute("data-localtime-ready") === "1") continue;
    var when = new Date(times[t].getAttribute("datetime"));
    if (!isNaN(when.getTime())) {
      times[t].textContent = when.toLocaleString(undefined, {day:"numeric", month:"short", year:"numeric", hour:"2-digit", minute:"2-digit"});
      times[t].setAttribute("data-localtime-ready", "1");
    }
  }
  var hints = {{.ScopeHintsJSON}};
  var sel = document.getElementById("account-key-scopes");
  var hint = document.getElementById("account-scope-hint");
  if (sel && hint && sel.getAttribute("data-hint-bound") !== "1") {
    sel.setAttribute("data-hint-bound", "1");
    sel.addEventListener("change", function () {
      var text = hints && hints[sel.value];
      if (text) hint.textContent = text;
    });
  }
  var focusLink = document.querySelector("[data-focus-key-form]");
  var nameInput = document.getElementById("account-key-name");
  if (focusLink && nameInput && focusLink.getAttribute("data-focus-bound") !== "1") {
    focusLink.setAttribute("data-focus-bound", "1");
    focusLink.addEventListener("click", function (e) {
      e.preventDefault();
      var panel = document.getElementById("account-create-key");
      if (panel && panel.scrollIntoView) panel.scrollIntoView({behavior: "smooth", block: "center"});
      nameInput.focus();
    });
  }
  var root = document.querySelector("[data-keys-root]");
  if (root && root.getAttribute("data-filter-bound") !== "1") {
    root.setAttribute("data-filter-bound", "1");
    var tabs = root.querySelectorAll("[data-key-filter]");
    var rows = root.querySelectorAll("li.account-key-row");
    var emptyMsg = root.querySelector("[data-filter-empty]");
    for (var i = 0; i < tabs.length; i++) {
      tabs[i].addEventListener("click", function () {
        var mode = this.getAttribute("data-key-filter") || "all";
        for (var j = 0; j < tabs.length; j++) {
          var on = tabs[j] === this;
          tabs[j].classList.toggle("is-on", on);
          tabs[j].setAttribute("aria-selected", on ? "true" : "false");
        }
        var shown = 0;
        for (var k = 0; k < rows.length; k++) {
          var st = rows[k].getAttribute("data-key-state");
          var match = mode === "all" || st === mode;
          rows[k].hidden = !match;
          if (match) shown++;
        }
        if (emptyMsg) emptyMsg.hidden = shown > 0 || rows.length === 0;
      });
    }
  }
})();
</script>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var createKeyPageTmpl = template.Must(template.New("create-key").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Create API key · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="create-key-wrap">
  <section class="card create-key-card">
    <span class="kicker">API key setup</span>
    <h1>Create an API key</h1>
    {{if .Org.APIKeysDisabled}}
    <div class="settings-alert" role="status" style="margin:12px 0">
      <strong>Static API keys are disabled for {{.Org.Name}}.</strong> Your organization admin enforces OAuth 2.1 authentication. Run <code>23step login</code> in your terminal instead of creating a static key.
    </div>
    <p class="row"><a class="btn" href="/app/account">Back to account</a><a class="btn ghost" href="/app/settings#settings-auth-policy">Auth policy settings</a></p>
    {{else}}
    <p class="muted create-key-lead">Workspace <strong>{{.Org.Name}}</strong>. Your key name and permissions are pre-selected—click <strong>Create API key</strong>, then paste it into your AI agent (or run <code>23step login</code> to sign in via OAuth 2.1 without a static key).</p>
    <form class="create-key-form" method="POST" action="/app/keys">
      <div class="create-key-field">
        <label for="create-key-name">Key name</label>
        <input id="create-key-name" name="name" value="{{.KeyName}}" placeholder="e.g. claude-code" aria-label="Key name" autocomplete="off">
      </div>
      <div class="create-key-field">
        <label for="create-key-scopes">Permissions</label>
        <select id="create-key-scopes" name="scopes" aria-label="Scopes">
          {{range .ScopeOptions}}<option value="{{.Value}}" data-hint="{{.Hint}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
        </select>
        <p id="create-key-hint" class="create-key-hint">{{.ScopeHint}}</p>
      </div>
      <div class="create-key-field">
        <input type="hidden" name="progress_bar_present" value="1">
        <label class="row" style="align-items:flex-start;gap:10px;cursor:pointer">
          <input id="create-key-progress" type="checkbox" name="progress_bar" value="1"{{if .ProgressBar}} checked{{end}} style="width:auto;margin-top:3px">
          <span>
            <span style="display:block;font-weight:600">Use accurate live progress bar (opt-in)</span>
            <span class="create-key-hint" style="display:block;margin-top:2px">Off by default—live widget shows a rough estimate. Turning this on uses agent estimates, which add extra tokens and can slow down turns.</span>
          </span>
        </label>
      </div>
      <button type="submit" id="create-key-submit" class="create-key-submit" autofocus>Create API key</button>
    </form>
    <p class="create-key-foot">
      <span>Shown once after creation.</span>
      <a href="/app/account">All API keys →</a>
    </p>
    {{end}}
  </section>
</main>
<script>
(function () {
  var sel = document.getElementById("create-key-scopes");
  var hint = document.getElementById("create-key-hint");
  var btn = document.getElementById("create-key-submit");
  if (btn && typeof btn.focus === "function") btn.focus();
  if (!sel || !hint) return;
  sel.addEventListener("change", function () {
    var opt = sel.options[sel.selectedIndex];
    if (opt && opt.getAttribute("data-hint")) {
      hint.textContent = opt.getAttribute("data-hint");
    }
  });
})();
</script>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.CanMintTokens() {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to create keys")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site key creation is not allowed")
		return
	}
	name := "key"
	scopes := []string{tenant.ScopeRead}
	var progressBarPref *bool
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		var body struct {
			Name        string   `json:"name"`
			Scopes      []string `json:"scopes"`
			ProgressBar *bool    `json:"progress_bar"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		if body.Name != "" {
			name = body.Name
		}
		if len(body.Scopes) > 0 {
			scopes = body.Scopes
		}
		progressBarPref = body.ProgressBar
	} else if err := r.ParseForm(); err == nil {
		if r.FormValue("name") != "" {
			name = r.FormValue("name")
		}
		if r.FormValue("scopes") != "" {
			scopes = strings.Fields(r.FormValue("scopes"))
		}
		if r.FormValue("progress_bar_present") == "1" {
			rawP := strings.ToLower(strings.TrimSpace(r.FormValue("progress_bar")))
			pb := rawP == "1" || rawP == "true" || rawP == "on" || rawP == "yes"
			progressBarPref = &pb
		} else if _, hasP := r.PostForm["progress_bar"]; hasP {
			rawP := strings.ToLower(strings.TrimSpace(r.FormValue("progress_bar")))
			pb := rawP == "1" || rawP == "true" || rawP == "on" || rawP == "yes"
			progressBarPref = &pb
		}
	}
	normalized, valid := tenant.ValidKeyScopes(scopes)
	if !valid {
		writeErr(w, http.StatusBadRequest, "invalid scopes")
		return
	}
	scopes = normalized
	plain, info, err := s.accounts.CreateKey(r.Context(), p, name, scopes)
	if err != nil {
		if errors.Is(err, tenant.ErrAPIKeysDisabled) {
			writeErr(w, http.StatusForbidden, "Static API keys are disabled by organization policy; run `23step login` to authenticate with OAuth")
			return
		}
		if errors.Is(err, tenant.ErrScope) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to create keys")
			return
		}
		s.fail(w, err)
		return
	}
	if progressBarPref != nil && s.accounts != nil && strings.TrimSpace(p.Email) != "" {
		existingUI, _ := s.accounts.MemberUIPrefs(r.Context(), p.OrgID, p.Email)
		_, cleanJSON := mergeShowProgressBarInUIPrefs(existingUI, *progressBarPref)
		_ = s.accounts.SetMemberUIPrefs(r.Context(), p, cleanJSON)
		if s.runCache != nil {
			s.runCache.invalidateOrgLive(p.OrgID)
		}
		s.notifyLive(p.OrgID, "settings_changed", "")
	}
	if wantsHTML(r) {
		hasWrite := false
		hasRunsRead := false
		hasPlugins := false
		for _, sc := range scopes {
			switch sc {
			case tenant.ScopeWrite, tenant.LegacyScopeWrite:
				hasWrite = true
			case tenant.ScopeRead, tenant.LegacyScopeRead:
				hasRunsRead = true
			case tenant.ScopePluginsRead, tenant.ScopePluginsComment, tenant.ScopePluginsTasks, tenant.ScopePluginsWrite:
				hasPlugins = true
			}
		}
		saveCmd := "mkdir -p ~/.config/23step && chmod 700 ~/.config/23step && printf '%s\\n' '" + plain + "' > ~/.config/23step/token && chmod 600 ~/.config/23step/token"
		saveTarget := "~/.config/23step/token"
		if hasWrite {
			saveCmd = "mkdir -p ~/.config && printf '%s\\n' '" + plain + "' > ~/.config/23step-otel-key && chmod 600 ~/.config/23step-otel-key"
			saveTarget = "~/.config/23step-otel-key"
		} else if hasPlugins && !hasRunsRead {
			saveCmd = "mkdir -p ~/.config/23step && chmod 700 ~/.config/23step && printf '%s\\n' '" + plain + "' > ~/.config/23step/plugin-mcp-token && chmod 600 ~/.config/23step/plugin-mcp-token"
			saveTarget = "~/.config/23step/plugin-mcp-token"
		}
		mcpEndpoint := strings.TrimRight(s.appBase(r), "/") + "/mcp/plugins"
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", appPageCSP())
		w.WriteHeader(http.StatusCreated)
		_ = keyRevealTmpl.Execute(w, map[string]any{
			"Name":        info.Name,
			"Token":       plain,
			"Last4":       info.Last4,
			"ScopesLabel": strings.Join(scopes, " + "),
			"SaveCmd":     saveCmd,
			"SaveTarget":  saveTarget,
			"HasPlugins":  hasPlugins,
			"MCPEndpoint": mcpEndpoint,
			"Header":      s.pageHeader(r, "account"),
		})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": info.ID, "last4": info.Last4, "scopes": scopes, "token": plain,
		"note": "copy this token now; it is not shown again",
	})
}

func wantsHTML(r *http.Request) bool {
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		return false
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

var keyRevealTmpl = template.Must(template.New("key").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>New API key · 23step</title>__APP_HEAD__</head><body>
{{.Header}}
<main class="create-key-wrap"><section class="card create-key-card">
<span id="copy-status" class="key-copy-badge" role="status" aria-live="polite" hidden>Copied to clipboard — paste it into your AI agent</span>
<h1>Copy this key once</h1>
<p class="muted create-key-lead"><strong>{{.Name}}</strong> ····{{.Last4}} ({{.ScopesLabel}}). Paste this key into your AI agent to finish setup—it is not shown again.</p>
<input id="api-key-token" class="reveal key-reveal-input" readonly value="{{.Token}}" data-sl="mask" aria-label="New API key">
<p class="row"><button type="button" id="copy-key-btn" class="btn" autofocus>Copy key</button><a class="btn ghost" href="/app/account">Back to account</a></p>
<details class="key-save-details">
  <summary>Prefer not to paste the key into AI chat? Save it in your terminal instead</summary>
  <p class="create-key-hint" style="margin-top:8px">Run this in a local terminal to write <code>{{.SaveTarget}}</code> (mode <code>600</code>), then tell your AI agent the key is saved:</p>
  <div class="key-save-cmd-row">
    <input id="api-key-save-cmd" readonly value="{{.SaveCmd}}" data-sl="mask" aria-label="Terminal command to save API key">
    <button type="button" id="copy-cmd-btn" class="btn ghost">Copy command</button>
  </div>
</details>
{{if .HasPlugins}}<p class="create-key-hint" style="margin-top:10px">Plugin MCP endpoint: <code>{{.MCPEndpoint}}</code> (or <code>{{.MCPEndpoint}}/&lt;plugin&gt;</code>) with header <code>Authorization: Bearer &lt;token&gt;</code>.</p>{{end}}
</section></main>
<script>
(function () {
  var btn = document.getElementById("copy-key-btn");
  var input = document.getElementById("api-key-token");
  var status = document.getElementById("copy-status");
  var cmdInput = document.getElementById("api-key-save-cmd");
  var cmdBtn = document.getElementById("copy-cmd-btn");
  if (!btn || !input) return;
  var timer = null;
  function selectInput(el) {
    el.focus();
    el.select();
    if (el.setSelectionRange) el.setSelectionRange(0, el.value.length);
  }
  function markCopied() {
    if (status) status.hidden = false;
    btn.textContent = "Copied!";
    clearTimeout(timer);
    timer = setTimeout(function () { btn.textContent = "Copy key"; }, 1800);
  }
  function copyValue(el, onDone, withExecFallback) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(el.value).then(onDone, function () {
        if (!withExecFallback) return;
        try { selectInput(el); if (document.execCommand("copy")) onDone(); } catch (e) {}
      });
      return;
    }
    if (!withExecFallback) return;
    try { selectInput(el); if (document.execCommand("copy")) onDone(); } catch (e) {}
  }
  btn.addEventListener("click", function () {
    selectInput(input);
    copyValue(input, markCopied, true);
  });
  input.addEventListener("click", function () {
    selectInput(input);
    copyValue(input, markCopied, true);
  });
  if (cmdBtn && cmdInput) {
    var cmdTimer = null;
    cmdBtn.addEventListener("click", function () {
      selectInput(cmdInput);
      copyValue(cmdInput, function () {
        cmdBtn.textContent = "Copied!";
        clearTimeout(cmdTimer);
        cmdTimer = setTimeout(function () { cmdBtn.textContent = "Copy command"; }, 1600);
      }, true);
    });
  }
  try {
    input.select();
    if (input.setSelectionRange) input.setSelectionRange(0, input.value.length);
  } catch (e) {}
  copyValue(input, markCopied, false);
})();
</script>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.CanMintTokens() {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to revoke keys")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site key revocation is not allowed")
		return
	}
	if err := s.accounts.RevokeKey(r.Context(), p, r.PathValue("id")); err != nil {
		if errors.Is(err, tenant.ErrScope) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to revoke keys")
			return
		}
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if wantsHTML(r) {
		http.Redirect(w, r, "/app/account", http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) revokeOAuthSession(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.CanMintTokens() {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to revoke OAuth sessions")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site session revocation is not allowed")
		return
	}
	if err := s.accounts.RevokeOAuthFamily(r.Context(), p, r.PathValue("family")); err != nil {
		if errors.Is(err, tenant.ErrScope) || errors.Is(err, tenant.ErrForbidden) {
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if wantsHTML(r) {
		http.Redirect(w, r, "/app/account#connected-sessions", http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) signMedia(p tenant.Principal, runID, branch string, seq int) (string, error) {
	exp := time.Now().Add(2 * time.Minute).Unix()
	branch = contract.NormalizeBranch(branch)
	payload := p.OrgID + "|" + runID + "|" + strconv.Itoa(seq) + "|" + strconv.FormatInt(exp, 10) + "|" + p.KeyID
	if branch != "" {
		payload += "|" + branch
	}
	mac := hmac.New(sha256.New, s.mediaKey)
	_, _ = mac.Write([]byte(payload))
	token := base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + hex.EncodeToString(mac.Sum(nil))
	base := s.publicBase
	if base == "" {
		base = s.appURL
	}
	return strings.TrimRight(base, "/") + "/media/" + token, nil
}

func (s *Server) media(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		http.NotFound(w, r)
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	mac := hmac.New(sha256.New, s.mediaKey)
	_, _ = mac.Write(raw)
	sum := mac.Sum(nil)
	got, err := hex.DecodeString(sig)
	if err != nil || !hmac.Equal(got, sum) {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 5 && len(parts) != 6 {
		http.NotFound(w, r)
		return
	}
	branch := ""
	if len(parts) == 6 {
		branch = parts[5]
		if !contract.ValidActorID(branch) {
			http.NotFound(w, r)
			return
		}
	}
	exp, _ := strconv.ParseInt(parts[3], 10, 64)
	if time.Now().Unix() > exp {
		http.NotFound(w, r)
		return
	}
	seq, err := strconv.Atoi(parts[2])
	if err != nil || seq < 1 {
		http.NotFound(w, r)
		return
	}
	keyID := parts[4]
	if keyID != "" {
		revoked, err := s.accounts.KeyRevoked(r.Context(), keyID)
		if err != nil || revoked {
			http.NotFound(w, r)
			return
		}
	}
	p := tenant.Principal{OrgID: parts[0], KeyID: keyID, UserID: "media:" + keyID}
	plan := s.plans.Get("free")
	if org, err := s.accounts.Org(r.Context(), p.OrgID); err == nil {
		plan = s.effectivePlan(org)
	}
	size, err := s.imageSizeResolved(r.Context(), parts[1], branch, seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			_ = s.accounts.Audit(r.Context(), p, "media", parts[1], "not_found", 0)
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if size > mcp.MaxImageBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "image exceeds the size cap")
		return
	}
	retry, err := s.accounts.Allow(r.Context(), p, 1, int(size), plan.KeyRPM, plan.OrgRPM, plan.DailyImageBytes)
	if err != nil {
		if errors.Is(err, tenant.ErrLimited) {
			if retry < 1 {
				retry = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			writeErr(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		s.fail(w, err)
		return
	}
	rc, err := s.openFrameResolved(r.Context(), parts[1], branch, seq)
	if err != nil {
		_ = s.accounts.Audit(r.Context(), p, "media", parts[1], "not_found", 0)
		http.NotFound(w, r)
		return
	}
	defer rc.Close()
	buf, err := io.ReadAll(io.LimitReader(rc, mcp.MaxImageBytes+1))
	if err != nil || len(buf) > mcp.MaxImageBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "image exceeds the size cap")
		return
	}
	if err := s.accounts.Audit(r.Context(), p, "media", parts[1], "ok", len(buf)); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.Header().Set("Content-Length", strconv.Itoa(len(buf)))
	_, _ = w.Write(buf)
}

func (s *Server) MCPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.mcpHandler())
	mux.HandleFunc("GET /media/{token}", s.media)
	mux.HandleFunc("GET /health", s.health)
	return mux
}
