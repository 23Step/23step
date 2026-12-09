package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

// Inter variable, latin subset, and the emerald open.23step.com brand mark and
// favicon are shared directly from github.com/23Step/23step/cli/pkg/viewer for
// self-hosted editions (oss, enterprise). 23step Cloud (STEP23_EDITION=cloud)
// serves the blue 23step.com brand assets (cloudMarkPNG, cloudFaviconPNG).
var (
	interLatin = viewer.InterWoff2
	markPNG    = viewer.MarkPNG
	faviconPNG = viewer.FaviconPNG
)

func (s *Server) brandMarkPNG() []byte {
	if s != nil && strings.EqualFold(strings.TrimSpace(s.edition), "cloud") {
		return cloudMarkPNG
	}
	return markPNG
}

func (s *Server) brandFaviconPNG() []byte {
	if s != nil && strings.EqualFold(strings.TrimSpace(s.edition), "cloud") {
		return cloudFaviconPNG
	}
	return faviconPNG
}

const brandHTML = `<a class="brand" href="/app/dashboard" aria-label="23step"><img class="mark" src="/app/mark.png" width="32" height="32" alt="23step"></a>`

const publicBrandHTML = `<a class="brand" href="https://23step.com" aria-label="23step"><img class="mark" src="/app/mark.png" width="32" height="32" alt="23step"></a>`

func publicNavLinks() string {
	return `<nav class="site-nav public-site-nav" aria-label="Primary">` +
		`<a href="https://23step.com">Product</a>` +
		`<a href="https://23step.com/pricing">Pricing</a>` +
		`<a href="https://23step.com/getting-started">Docs</a>` +
		`</nav>`
}

func publicAccountCTA(returnPath string) string {
	signInHref := "/auth/start"
	if next, ok := safeNext(returnPath); ok && next != "" && next != "/app/dashboard" {
		signInHref = "/auth/start?next=" + url.QueryEscape(next)
	}
	return `<div id="account" class="account public-account-cta">` +
		`<div id="signin" class="public-cta-group">` +
		`<a class="ghost btn btn-sm" href="` + html.EscapeString(signInHref) + `">Sign in</a>` +
		`<a class="btn btn-sm public-start-free" href="/auth/start">Start free</a>` +
		`</div></div>`
}

func publicDemoBannerHTML(label, detail string, dismissible bool) string {
	dismissBtn := ""
	if dismissible {
		dismissBtn = `<button id="public-demo-dismiss" class="public-demo-dismiss" type="button" aria-label="Dismiss banner">×</button>`
	}
	return `<div id="public-demo-banner" class="public-demo-banner" role="region" aria-label="Try 23step free">` +
		`<div class="public-demo-banner-inner">` +
		`<span class="public-demo-pill">` + html.EscapeString(label) + `</span>` +
		`<p class="public-demo-copy">` + html.EscapeString(detail) + `</p>` +
		`<div class="public-demo-actions">` +
		`<button type="button" class="ghost btn btn-xs public-demo-tour-btn" data-start-tour>Product tour</button>` +
		`<a class="btn btn-xs public-start-free" href="/auth/start">Start free →</a>` +
		`<a class="ghost btn btn-xs" href="https://23step.com/getting-started">How it works</a>` +
		dismissBtn +
		`</div></div></div>`
}

func (s *Server) publicOrPageHeader(r *http.Request, active, returnPath string) template.HTML {
	email, _, _, _, ok := s.uiSessionParts(r)
	if ok && strings.TrimSpace(email) != "" {
		return s.pageHeader(r, active)
	}
	return template.HTML(`<header class="topbar public-topbar">` + publicBrandHTML + publicNavLinks() + publicAccountCTA(returnPath) + `</header>`)
}

// publicPluginHeader returns the signed-in app header for authenticated users,
// or the public header plus the live demo conversion banner and first-time-use
// wizard payload when a signed-out visitor views a public plugin report.
func (s *Server) publicPluginHeader(r *http.Request, active, pageKind, orgID, sessionID, visibility string) template.HTML {
	email, _, _, _, ok := s.uiSessionParts(r)
	if ok && strings.TrimSpace(email) != "" {
		return s.pageHeader(r, active)
	}
	out := `<header class="topbar public-topbar">` + publicBrandHTML + publicNavLinks() + publicAccountCTA(r.URL.RequestURI()) + `</header>`
	if strings.EqualFold(strings.TrimSpace(visibility), "public") {
		out += publicDemoBannerHTML(
			"Live demo",
			"Explore this live 23step plugin report — record your own AI coding sessions and auto-stamp LastLook badges on every PR.",
			true,
		)
		out += s.buildPublicDemoWizardScript(r.Context(), pageKind, orgID, sessionID, "")
	}
	return template.HTML(out)
}

const faviconLinks = `<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">`

func navLinks(active string) string {
	return navLinksAdmin(active, false)
}

func navLinksAdmin(active string, _ bool) string {
	if active == "steps" {
		active = "runs"
	}
	var b strings.Builder
	b.WriteString(`<nav class="site-nav" aria-label="Primary">`)
	items := []struct{ id, href, label string }{
		{"dashboard", "/app/dashboard", "Dashboard"},
		{"sessions", "/app/sessions", "Sessions"},
		{"runs", "/app/runs", "Runs"},
		{"launch", "/app/launch", "Launch"},
		{"brain", "/app/brain", "Brain"},
		{"watchtower", "/app/watchtower", "Watchtower"},
		{"plugins", "/app/plugins", "Plugins"},
	}
	for _, item := range items {
		if item.id == active {
			b.WriteString(`<a href="` + item.href + `" aria-current="page">` + item.label + `</a>`)
			continue
		}
		b.WriteString(`<a href="` + item.href + `">` + item.label + `</a>`)
	}
	b.WriteString(`</nav>`)
	return b.String()
}

func menuCurrentAttr(isCurrent bool) string {
	if isCurrent {
		return ` aria-current="page"`
	}
	return ""
}

func profileWidget(email, name string, accountCurrent bool) string {
	active := ""
	if accountCurrent {
		active = "account"
	}
	return profileWidgetWithWizard(email, name, email, name, active, false, false)
}

func profileWidgetFull(email, name, slEmail, slName, active string, isAdmin bool) string {
	return profileWidgetWithWizard(email, name, slEmail, slName, active, isAdmin, false)
}

func profileWidgetWithWizard(email, name, slEmail, slName, active string, isAdmin, wizardAuto bool) string {
	label := "Account menu"
	if email != "" {
		label = "Account menu for " + email
	}
	adminItem := ""
	if isAdmin {
		adminItem = `<a role="menuitem" href="/app/admin"` + menuCurrentAttr(active == "admin") + `>Admin</a>`
	}
	identEmail := strings.TrimSpace(slEmail)
	identName := strings.TrimSpace(slName)
	if identEmail == "" {
		identEmail = strings.TrimSpace(email)
		if identName == "" {
			identName = strings.TrimSpace(name)
		}
	}
	identAttrs := ""
	if identEmail != "" {
		identAttrs += ` data-sl-email="` + html.EscapeString(identEmail) + `"`
		if identName != "" {
			identAttrs += ` data-sl-name="` + html.EscapeString(identName) + `"`
		}
	}
	if wizardAuto {
		identAttrs += ` data-wizard-auto="1"`
	}
	initials := avatarInitials(name, email)
	return `<div class="profile" data-profile` + identAttrs + `>` +
		`<button type="button" class="avatar-btn" aria-haspopup="menu" aria-expanded="false" aria-controls="account-menu" aria-label="` + html.EscapeString(label) + `">` +
		`<img src="/app/avatar" alt="" width="40" height="40">` +
		`<span class="avatar-fallback" aria-hidden="true" hidden>` + html.EscapeString(initials) + `</span>` +
		`</button>` +
		`<div id="account-menu" class="menu" role="menu" hidden>` +
		`<a role="menuitem" href="/app/account"` + menuCurrentAttr(active == "account") + `>Account</a>` +
		`<a role="menuitem" href="/app/organization"` + menuCurrentAttr(active == "organization") + `>Organization</a>` +
		`<a role="menuitem" href="/app/billing"` + menuCurrentAttr(active == "billing") + `>Billing</a>` +
		`<a role="menuitem" href="/app/marketplace"` + menuCurrentAttr(active == "marketplace") + `>Marketplace</a>` +
		`<a role="menuitem" href="/app/settings"` + menuCurrentAttr(active == "settings") + `>Settings</a>` +
		adminItem +
		`<div class="menu-sep" role="separator"></div>` +
		`<a role="menuitem" href="https://23step.com/getting-started" target="_blank" rel="noopener">Setup guide</a>` +
		`<button type="button" role="menuitem" data-start-tour>Product tour</button>` +
		`<a role="menuitem" href="mailto:` + supportEmail + `">Support</a>` +
		`<div class="menu-sep" role="separator"></div>` +
		`<form method="post" action="/auth/logout"><button type="submit" role="menuitem">Log out</button></form>` +
		`</div></div>` + navScript
}

func appHeader(active, email, name string) template.HTML {
	body := brandHTML + navLinks(active)
	if strings.TrimSpace(email) != "" {
		body += profileWidgetFull(email, name, email, name, active, false)
	}
	return template.HTML(`<header class="topbar">` + body + `</header>`)
}

func orgBadgeInitials(name string) string {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return "O"
	}
	if strings.Contains(clean, "@") {
		return emailInitial(clean)
	}
	if letters := nameInitials(clean); letters != "" {
		return letters
	}
	return "O"
}

func (s *Server) orgSwitcherHTML(r *http.Request) string {
	if s == nil || s.accounts == nil || r == nil {
		return ""
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || strings.TrimSpace(p.OrgID) == "" {
		return ""
	}
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		return ""
	}
	activeName := strings.TrimSpace(org.Name)
	if activeName == "" {
		activeName = org.ID
	}
	activeBadge := orgBadgeInitials(activeName)
	_, _, inPerspective := s.perspectiveStatus(r)
	realEmail, _, _, realOK := s.realSessionParts(r)
	canSwitch := p.Session && !inPerspective && realOK && strings.TrimSpace(realEmail) != ""
	if !canSwitch {
		return `<div class="org-switcher is-readonly" data-org-switcher data-org-id="` + html.EscapeString(org.ID) + `">` +
			`<span class="org-switch-pill" title="` + html.EscapeString(activeName) + `">` +
			`<span class="org-switch-badge" aria-hidden="true">` + html.EscapeString(activeBadge) + `</span>` +
			`<span class="org-switch-name">` + html.EscapeString(activeName) + `</span>` +
			`</span></div>`
	}

	allOrgs, _ := s.accounts.ListUserOrgs(r.Context(), realEmail)
	enabledOrgs := make([]tenant.UserOrg, 0, len(allOrgs)+1)
	seenActive := false
	for _, uo := range allOrgs {
		if !uo.Enabled {
			continue
		}
		if uo.OrgID == org.ID {
			seenActive = true
		}
		enabledOrgs = append(enabledOrgs, uo)
	}
	if !seenActive {
		enabledOrgs = append([]tenant.UserOrg{{
			OrgID:      org.ID,
			Name:       activeName,
			Role:       "member",
			Enabled:    true,
			Plan:       org.Plan,
			PlanStatus: org.PlanStatus,
		}}, enabledOrgs...)
	}

	csrf := s.csrfToken(realEmail)
	switchNext := "/app/dashboard"
	if r.URL != nil {
		switchNext = safeOrgSwitchNext(r.URL.Path)
	}
	canManageActive := s.accounts.CanManageOrg(r.Context(), org.ID, realEmail)

	var b strings.Builder
	b.WriteString(`<div class="org-switcher" data-org-switcher data-org-id="` + html.EscapeString(org.ID) + `">`)
	b.WriteString(`<button type="button" class="org-switch-btn" aria-haspopup="dialog" aria-expanded="false" aria-controls="org-switcher-menu" aria-label="Switch organization (` + html.EscapeString(activeName) + `)" title="` + html.EscapeString(activeName) + `">`)
	b.WriteString(`<span class="org-switch-badge" aria-hidden="true">` + html.EscapeString(activeBadge) + `</span>`)
	b.WriteString(`<span class="org-switch-name">` + html.EscapeString(activeName) + `</span>`)
	b.WriteString(`<span class="org-switch-caret" aria-hidden="true">▾</span>`)
	b.WriteString(`</button>`)

	b.WriteString(`<div id="org-switcher-menu" class="org-switch-menu" data-org-menu hidden>`)
	b.WriteString(`<div class="org-switch-head"><span>Organizations</span><span class="org-switch-count">` + strconv.Itoa(len(enabledOrgs)) + `</span></div>`)
	b.WriteString(`<div class="org-switch-list">`)
	for _, uo := range enabledOrgs {
		itemName := strings.TrimSpace(uo.Name)
		if itemName == "" {
			itemName = uo.OrgID
		}
		isCurrent := uo.OrgID == org.ID
		itemCls := "org-switch-item"
		curAttr := ""
		checkHTML := ""
		if isCurrent {
			itemCls += " is-active"
			curAttr = ` aria-current="true"`
			checkHTML = `<span class="org-switch-check" aria-hidden="true">✓</span>`
		}
		sub := uo.Role + " · " + uo.EffectivePlanDisplayName()
		b.WriteString(`<form method="POST" action="/app/orgs/switch" data-org-switch-form>`)
		b.WriteString(`<input type="hidden" name="csrf" value="` + html.EscapeString(csrf) + `">`)
		b.WriteString(`<input type="hidden" name="org_id" value="` + html.EscapeString(uo.OrgID) + `">`)
		b.WriteString(`<input type="hidden" name="next" value="` + html.EscapeString(switchNext) + `">`)
		b.WriteString(`<button type="submit" class="` + itemCls + `"` + curAttr + `>`)
		b.WriteString(`<span class="org-switch-badge" aria-hidden="true">` + html.EscapeString(orgBadgeInitials(itemName)) + `</span>`)
		b.WriteString(`<span class="org-switch-meta"><span class="org-switch-label">` + html.EscapeString(itemName) + `</span><span class="org-switch-sub">` + html.EscapeString(sub) + `</span></span>`)
		b.WriteString(checkHTML)
		b.WriteString(`</button></form>`)
	}
	b.WriteString(`</div>`)
	b.WriteString(`<div class="org-switch-foot">`)
	b.WriteString(`<button type="button" class="org-switch-action is-create" data-org-create-open>+ Create organization</button>`)
	if canManageActive {
		b.WriteString(`<a class="org-switch-action" href="/app/organization#org-invites">Invite &amp; manage →</a>`)
	} else {
		b.WriteString(`<a class="org-switch-action" href="/app/organization#org-section">Manage organization →</a>`)
	}
	b.WriteString(`</div></div>`)

	b.WriteString(`<dialog id="org-create-dialog" class="confirm org-create-dialog" data-org-create-dialog aria-labelledby="org-create-title">`)
	b.WriteString(`<div class="confirm-head"><div><h2 id="org-create-title">Create organization</h2><p class="muted confirm-sub">Start a workspace for your team or open-source project. Invite links and roles are managed in Organization.</p></div></div>`)
	b.WriteString(`<form method="POST" action="/app/orgs" class="stack-sm org-create-form" data-org-create-form>`)
	b.WriteString(`<input type="hidden" name="csrf" value="` + html.EscapeString(csrf) + `">`)
	b.WriteString(`<label class="org-create-field"><span>Organization name</span><input type="text" name="name" maxlength="80" placeholder="e.g. OpenUI, Acme Engineering" required autocomplete="organization" data-org-create-input></label>`)
	b.WriteString(`<p class="mp-toggle-error" data-org-create-err role="alert" hidden></p>`)
	b.WriteString(`<div class="confirm-actions"><button type="button" class="ghost" data-org-create-cancel>Cancel</button><button type="submit" class="btn">Create organization</button></div>`)
	b.WriteString(`</form></dialog>`)
	b.WriteString(`</div>`)
	return b.String()
}

func (s *Server) pageHeader(r *http.Request, active string) template.HTML {
	email, _, name, _, _ := s.uiSessionParts(r)
	realEmail, _, realName, realOK := s.realSessionParts(r)
	isAdmin := realOK && s.isAdminEmail(realEmail)
	if active == "admin" && realOK {
		email = realEmail
		name = realName
	}
	slEmail, slName := email, name
	if realOK && strings.TrimSpace(realEmail) != "" {
		slEmail, slName = realEmail, realName
	}
	orgSwitch := ""
	if strings.TrimSpace(email) != "" {
		orgSwitch = s.orgSwitcherHTML(r)
	}
	body := brandHTML + orgSwitch + navLinksAdmin(active, isAdmin)
	if strings.TrimSpace(email) != "" {
		wizardAuto := s.shouldAutoStartWizard(r)
		body += profileWidgetWithWizard(email, name, slEmail, slName, active, isAdmin, wizardAuto)
	}
	banner := ""
	if targetEmail, targetOrg, pOK := s.perspectiveStatus(r); pOK {
		banner = s.perspectiveBannerHTML(r.Context(), realEmail, targetEmail, targetOrg)
	}
	return template.HTML(`<header class="topbar">` + body + `</header>` + banner)
}

func (s *Server) navSlot(r *http.Request, active string) string {
	realEmail, _, _, realOK := s.realSessionParts(r)
	return navLinksAdmin(active, realOK && s.isAdminEmail(realEmail))
}

func (s *Server) accountSlot(r *http.Request, accountCurrent bool) string {
	email, _, name, _, ok := s.uiSessionParts(r)
	if !ok || email == "" {
		return `<div id="account" class="account"></div>`
	}
	realEmail, _, realName, realOK := s.realSessionParts(r)
	slEmail, slName := email, name
	if realOK && strings.TrimSpace(realEmail) != "" {
		slEmail, slName = realEmail, realName
	}
	active := ""
	if accountCurrent {
		active = "account"
	}
	return profileWidgetWithWizard(email, name, slEmail, slName, active, realOK && s.isAdminEmail(realEmail), s.shouldAutoStartWizard(r))
}

func (s *Server) appFont(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "font/woff2")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(interLatin)
}

func (s *Server) appMark(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write(s.brandMarkPNG())
}

func (s *Server) appPRLastLookPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write(prLastLookPreviewWebP)
}

func (s *Server) appFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write(s.brandFaviconPNG())
}

func (s *Server) appAvatar(w http.ResponseWriter, r *http.Request) {
	email, picture, name, _, ok := s.uiSessionParts(r)
	if !ok || email == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	var (
		body  []byte
		ctype string
	)
	if picture != "" {
		if fetched, fetchedType, err := avatarFetch(r.Context(), picture); err == nil {
			body, ctype = fetched, fetchedType
		}
	}
	if len(body) == 0 {
		ctype = "image/svg+xml; charset=utf-8"
		body = []byte(initialsSVG(avatarInitials(name, email)))
	}
	h := sha256.New()
	_, _ = io.WriteString(h, ctype)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(body)
	sum := h.Sum(nil)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`

	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "private, max-age=300, stale-while-revalidate=600")
	w.Header().Set("Vary", "Cookie")
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func cleanDisplayName(name string) string {
	name = strings.ReplaceAll(name, "\r", " ")
	name = strings.ReplaceAll(name, "\n", " ")
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > 200 {
		n := 0
		for i := range name {
			if n == 200 {
				name = name[:i]
				break
			}
			n++
		}
	}
	return name
}

func nameFromClaims(claims map[string]any) string {
	if claims == nil {
		return ""
	}
	if name := cleanDisplayName(claimString(claims["name"])); name != "" {
		return name
	}
	return cleanDisplayName(claimString(claims["given_name"]) + " " + claimString(claims["family_name"]))
}

func claimString(v any) string {
	s, _ := v.(string)
	return s
}

// avatarInitials uses the first letter of the first and last name. A
// single-word name keeps one letter. With no name, it falls back to the
// first letter of the email address.
func avatarInitials(name, email string) string {
	if letters := nameInitials(name); letters != "" {
		return letters
	}
	return emailInitial(email)
}

func nameInitials(name string) string {
	parts := strings.Fields(name)
	if len(parts) == 0 {
		return ""
	}
	first := firstLetter(parts[0])
	if first == "" {
		return ""
	}
	if len(parts) == 1 {
		return first
	}
	last := firstLetter(parts[len(parts)-1])
	if last == "" {
		return first
	}
	return first + last
}

func firstLetter(word string) string {
	for _, r := range word {
		if unicode.IsLetter(r) {
			return string(unicode.ToUpper(r))
		}
	}
	return ""
}

func emailInitial(email string) string {
	local := strings.TrimSpace(email)
	if i := strings.IndexByte(local, '@'); i >= 0 {
		local = local[:i]
	}
	if letter := firstLetter(local); letter != "" {
		return letter
	}
	for _, r := range local {
		if unicode.IsDigit(r) {
			return string(r)
		}
	}
	return "?"
}

func initialsSVG(letters string) string {
	size := "32"
	if utf8.RuneCountInString(letters) > 1 {
		size = "26"
	}
	return `<svg xmlns="http://www.w3.org/2000/svg" width="80" height="80" viewBox="0 0 80 80"><circle cx="40" cy="40" r="40" fill="#1f2937"/><text x="40" y="50" text-anchor="middle" font-family="Inter, sans-serif" font-size="` + size + `" font-weight="700" fill="#34d399">` + html.EscapeString(letters) + `</text></svg>`
}

func allowedAvatarURL(raw string) bool {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "\r\n\t ") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "googleusercontent.com" ||
		strings.HasSuffix(host, ".googleusercontent.com") ||
		host == "avatars.githubusercontent.com"
}

func pictureFromClaims(claims map[string]any) string {
	raw, _ := claims["picture"].(string)
	if allowedAvatarURL(raw) {
		return raw
	}
	return ""
}

var avatarFetch = fetchAvatar

var defaultAvatarClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 2 {
			return errors.New("too many redirects")
		}
		if !allowedAvatarURL(req.URL.String()) {
			return errors.New("redirect")
		}
		return nil
	},
}

var avatarClient = defaultAvatarClient

type cachedAvatarEntry struct {
	body  []byte
	ctype string
	at    time.Time
}

var avatarMemCache sync.Map

func fetchAvatar(ctx context.Context, raw string) ([]byte, string, error) {
	if !allowedAvatarURL(raw) {
		return nil, "", errors.New("avatar url")
	}
	useCache := avatarClient == defaultAvatarClient
	now := time.Now()
	if useCache {
		if hitAny, ok := avatarMemCache.Load(raw); ok {
			hit := hitAny.(cachedAvatarEntry)
			if now.Sub(hit.at) < 15*time.Minute {
				return hit.body, hit.ctype, nil
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "23step-avatar")
	res, err := avatarClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, "", errors.New("avatar status")
	}
	ctype := imageType(res.Header.Get("Content-Type"))
	if ctype == "" {
		return nil, "", errors.New("avatar type")
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 256<<10+1))
	if err != nil || len(body) == 0 || len(body) > 256<<10 {
		return nil, "", errors.New("avatar body")
	}
	if useCache {
		avatarMemCache.Store(raw, cachedAvatarEntry{body: body, ctype: ctype, at: now})
	}
	return body, ctype, nil
}

func imageType(ct string) string {
	ct = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	switch ct {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return ct
	default:
		return ""
	}
}

func withoutPageScripts(page string) string {
	page = strings.ReplaceAll(page, smartlookSnippet, "")
	page = strings.ReplaceAll(page, stepsPreviewScript, "")
	page = strings.ReplaceAll(page, dashboardScript, "")
	page = strings.ReplaceAll(page, navScript, "")
	page = strings.ReplaceAll(page, supportChatScript, "")
	page = strings.ReplaceAll(page, onboardingWizardScript, "")
	return page
}
