package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"html"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/selfupdate"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	revHopHeader      = "X-Step23-Rev-Hop"
	revOrigHostHeader = "X-Step23-Orig-Host"
	revSigHeader      = "X-Step23-Rev-Sig"
)

type perspectiveVersionCtxKey struct{}

type recordedVersionStamp struct {
	version  string
	revision string
	at       time.Time
}

func resolveAppVersion(cfgVer string) string {
	v := strings.TrimSpace(cfgVer)
	if v == "" {
		v = strings.TrimSpace(selfupdate.Version)
	}
	if v == "" {
		return "dev"
	}
	return v
}

func resolveAppCommit(cfgCommit string) string {
	c := strings.TrimSpace(cfgCommit)
	if c == "" {
		c = strings.TrimSpace(selfupdate.Commit)
	}
	if c == "unknown" {
		return ""
	}
	return c
}

func resolveAppBuiltAt(cfgBuiltAt string) string {
	b := strings.TrimSpace(cfgBuiltAt)
	if b == "" {
		b = strings.TrimSpace(selfupdate.BuiltAt)
	}
	return b
}

func (s *Server) displayVersion() string {
	v := strings.TrimSpace(s.appVersion)
	if v == "" {
		v = "dev"
	}
	if len(v) > 0 && v[0] >= '0' && v[0] <= '9' {
		v = "v" + v
	} else if (v == "dev" || v == "prod") && s.appCommit != "" && !strings.Contains(v, "+") {
		v = v + "+" + s.appCommit
	}
	return v
}

func (s *Server) envName() string {
	if e := strings.ToLower(strings.TrimSpace(s.environment)); e != "" {
		return e
	}
	for _, raw := range []string{s.appURL, s.publicBase} {
		h := urlHostname(raw)
		switch {
		case h == "dev.23step.com" || strings.HasSuffix(h, ".dev.23step.com"):
			return "dev"
		case h == "staging.23step.com" || strings.HasSuffix(h, ".staging.23step.com"):
			return "staging"
		case h == "23step.com" || strings.HasSuffix(h, ".23step.com"):
			return "prod"
		}
	}
	return ""
}

// isPreprod reports whether this server runs in an internal pre-production
// environment (dev or staging). Production and self-hosted/local instances
// return false.
func (s *Server) isPreprod() bool {
	if s == nil {
		return false
	}
	e := s.envName()
	return e == "dev" || e == "staging"
}

// disableSmartlook reports whether Smartlook browser session recording must be
// omitted from HTML responses. It is stripped on internal pre-production hosts
// (dev/staging) and on all non-Cloud editions (enterprise VPC / self-hosted)
// so customer VPC deployments never send browser telemetry to 23step Cloud.
func (s *Server) disableSmartlook() bool {
	if s == nil {
		return false
	}
	if s.isPreprod() {
		return true
	}
	ed := strings.ToLower(strings.TrimSpace(s.edition))
	return ed != "" && ed != "cloud"
}

var (
	reCanonicalLinkTag = regexp.MustCompile(`(?i)<link\s+[^>]*rel=["']canonical["'][^>]*>`)
	reHTMLBodyOpenTag  = regexp.MustCompile(`(?i)<body\b[^>]*>`)
)

func (s *Server) preprodBannerHTML() string {
	if !s.isPreprod() {
		return ""
	}
	env := s.envName()
	label := strings.ToUpper(env)
	return `<div class="preprod-banner" role="region" aria-label="Pre-production environment" data-preprod-env="` + html.EscapeString(env) + `">` +
		`<div class="preprod-banner-copy"><span class="preprod-tag">` + html.EscapeString(label) + `</span>` +
		`<span>Pre-production testing environment — <code>@23step.com</code> accounts only.</span></div>` +
		`<a class="preprod-banner-link" href="` + prodAppOrigin + `" rel="noopener">Open 23step Production (app.23step.com) →</a>` +
		`</div>`
}

func (s *Server) selfRevisionTag() string {
	if t := strings.TrimSpace(s.revisionTag); t != "" {
		return t
	}
	if s.appCommit != "" {
		return "rev-" + s.appCommit
	}
	if krev := strings.TrimSpace(os.Getenv("K_REVISION")); krev != "" {
		return krev
	}
	return ""
}

func parseRevisionURLs(raw string) map[string]*url.URL {
	out := make(map[string]*url.URL)
	for _, field := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' }) {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			continue
		}
		registerRevisionAliases(out, k, u)
	}
	return out
}

func registerRevisionAliases(out map[string]*url.URL, key string, u *url.URL) {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		return
	}
	out[key] = u
	if strings.HasPrefix(key, "rev-") {
		sha := strings.TrimPrefix(key, "rev-")
		if sha != "" {
			out[sha] = u
		}
	}
	trimmedV := strings.TrimPrefix(key, "v")
	if trimmedV != key && len(trimmedV) > 0 && trimmedV[0] >= '0' && trimmedV[0] <= '9' {
		out[trimmedV] = u
	} else if len(key) > 0 && key[0] >= '0' && key[0] <= '9' {
		out["v"+key] = u
	}
	if idx := strings.LastIndexByte(key, '+'); idx > 0 && idx < len(key)-1 {
		sha := key[idx+1:]
		out[sha] = u
		out["rev-"+sha] = u
	}
}

func (s *Server) lookupRevisionURL(keys ...string) (*url.URL, bool) {
	if len(s.revisionURLs) == 0 {
		return nil, false
	}
	for _, k := range keys {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if u, ok := s.revisionURLs[k]; ok && u != nil {
			return u, true
		}
	}
	return nil, false
}

func (s *Server) matchesSelfRevision(keys ...string) bool {
	selfCandidates := []string{
		s.selfRevisionTag(),
		s.appCommit,
		s.appVersion,
		s.displayVersion(),
		strings.TrimPrefix(s.displayVersion(), "v"),
	}
	if s.appCommit != "" {
		selfCandidates = append(selfCandidates, "rev-"+s.appCommit)
	}
	for _, want := range keys {
		want = strings.ToLower(strings.TrimSpace(want))
		if want == "" {
			continue
		}
		for _, have := range selfCandidates {
			have = strings.ToLower(strings.TrimSpace(have))
			if have != "" && have == want {
				return true
			}
		}
	}
	return false
}

func cohortRevision(email, targetRev, baseRev string, pct int) string {
	if pct <= 0 {
		return baseRev
	}
	if pct >= 100 {
		return targetRev
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email)) + "\n" + strings.ToLower(strings.TrimSpace(targetRev))))
	bucket := int(binary.BigEndian.Uint32(sum[:4]) % 100)
	if bucket < pct {
		return targetRev
	}
	return baseRev
}

func signRevHop(key []byte, origHost string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("rev-hop\n"))
	_, _ = mac.Write([]byte(strings.ToLower(strings.TrimSpace(origHost))))
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyRevHop(key []byte, origHost, sigHex string) bool {
	origHost = strings.ToLower(strings.TrimSpace(origHost))
	if origHost == "" || sigHex == "" {
		return false
	}
	rawSig, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("rev-hop\n"))
	_, _ = mac.Write([]byte(origHost))
	return hmac.Equal(rawSig, mac.Sum(nil))
}

func (s *Server) restoreRevHopHost(r *http.Request) {
	if r.Header.Get(revHopHeader) == "" {
		return
	}
	origHost := strings.TrimSpace(r.Header.Get(revOrigHostHeader))
	sig := strings.TrimSpace(r.Header.Get(revSigHeader))
	if verifyRevHop(s.sessionKey(), origHost, sig) {
		r.Host = origHost
	}
}

func skipVersionRouting(r *http.Request) bool {
	if r.Header.Get("Authorization") != "" {
		return true
	}
	p := r.URL.Path
	switch {
	case p == "/health" || p == "/demo" || p == "/demo/" || p == "/request-demo" || p == "/book-demo" || p == "/status" || p == "/status/" || p == "/status.json" || p == "/app/status" || p == "/app/status/" || p == "/api/support/chat" || p == "/mcp" || p == "/billing/webhook" || p == "/auth/google" || p == "/auth/google/start" || p == "/auth/microsoft/start" || p == "/auth/microsoft/callback" || p == "/auth/github/start" || p == "/auth/github/callback" || p == "/auth/logout" || p == "/auth/start":
		return true
	case isAdminRoute(p):
		return true
	case strings.HasPrefix(p, "/dist/") || p == "/install.sh":
		return true
	default:
		return false
	}
}

func (s *Server) routeOrRecordUserVersion(w http.ResponseWriter, r *http.Request) bool {
	if skipVersionRouting(r) {
		return false
	}
	// 1. Admin Perspective mode: load the target user's recorded (or cohort) version without overwriting it.
	if targetEmail, targetOrg, pOK := s.activePerspective(r); pOK {
		var userInfo tenant.MemberVersionInfo
		if s.accounts != nil {
			if info, err := s.accounts.MemberAppVersion(r.Context(), targetEmail, targetOrg); err == nil {
				userInfo = info
				*r = *r.WithContext(context.WithValue(r.Context(), perspectiveVersionCtxKey{}, userInfo))
			}
		}
		if r.Header.Get(revHopHeader) == "" {
			if userInfo.Revision != "" || userInfo.Commit != "" || userInfo.Version != "" {
				recorded := []string{userInfo.Revision, userInfo.Commit, userInfo.Version}
				if !s.matchesSelfRevision(recorded...) {
					if targetURL, ok := s.recordedRevisionURL(r.Context(), recorded...); ok {
						s.proxyToRevision(w, r, targetURL)
						return true
					}
				}
			} else if targetURL, ok := s.cohortTarget(r.Context(), targetEmail); ok {
				s.proxyToRevision(w, r, targetURL)
				return true
			}
		}
		return false
	}

	// 2. Normal signed-in user session: route to sticky rollout cohort (if mid-rollout) and record served version.
	realEmail, _, _, realOK := s.realSessionParts(r)
	if !realOK || realEmail == "" {
		return false
	}
	if r.Header.Get(revHopHeader) == "" {
		if targetURL, ok := s.cohortTarget(r.Context(), realEmail); ok {
			s.proxyToRevision(w, r, targetURL)
			return true
		}
	}
	s.recordServedUserVersion(r, realEmail)
	return false
}

func (s *Server) recordServedUserVersion(r *http.Request, email string) {
	if s.accounts == nil {
		return
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return
	}
	ver := s.displayVersion()
	rev := s.selfRevisionTag()
	now := time.Now()
	preferredOrg := s.activeOrgID(r, email)
	seenKey := email + "|" + preferredOrg
	if prevAny, ok := s.versionSeen.Load(seenKey); ok {
		prev := prevAny.(recordedVersionStamp)
		if prev.version == ver && prev.revision == rev && now.Sub(prev.at) < 10*time.Minute {
			return
		}
	}
	ctx := r.Context()
	p, err := s.accounts.PrincipalForEmailInOrg(ctx, email, preferredOrg)
	if err != nil || p.OrgID == "" {
		return
	}
	if _, _, pOK := s.activePerspective(r); !pOK && r.Header.Get("Authorization") == "" {
		*r = *r.WithContext(context.WithValue(ctx, principalKey{}, p))
	}
	if err := s.accounts.RecordMemberAppVersion(ctx, p, ver, s.appCommit, rev); err == nil {
		s.versionSeen.Store(seenKey, recordedVersionStamp{version: ver, revision: rev, at: now})
	}
}

func (s *Server) proxyToRevision(w http.ResponseWriter, r *http.Request, target *url.URL) {
	origHost := r.Host
	if origHost == "" {
		origHost = r.URL.Host
	}
	sig := signRevHop(s.sessionKey(), origHost)
	proxy := &httputil.ReverseProxy{
		Director: func(out *http.Request) {
			out.URL.Scheme = target.Scheme
			out.URL.Host = target.Host
			out.Host = target.Host
			out.Header.Set(revHopHeader, "1")
			out.Header.Set(revOrigHostHeader, origHost)
			out.Header.Set(revSigHeader, sig)
			if r.TLS != nil && out.Header.Get("X-Forwarded-Proto") == "" {
				out.Header.Set("X-Forwarded-Proto", "https")
			}
		},
		FlushInterval: -1,
		Transport:     s.revTransport(),
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			writeErr(rw, http.StatusBadGateway, "upstream revision unavailable")
		},
	}
	proxy.ServeHTTP(w, r)
}

func (s *Server) revTransport() http.RoundTripper {
	if s.revisionTransport != nil {
		return s.revisionTransport
	}
	return http.DefaultTransport
}

func perspectiveVersionFromRequest(r *http.Request) (tenant.MemberVersionInfo, bool) {
	if r == nil {
		return tenant.MemberVersionInfo{}, false
	}
	info, ok := r.Context().Value(perspectiveVersionCtxKey{}).(tenant.MemberVersionInfo)
	if !ok || (info.Version == "" && info.Commit == "" && info.Revision == "") {
		return tenant.MemberVersionInfo{}, false
	}
	return info, true
}

const supportEmail = "support@23step.com"

func (s *Server) pageFooterHTML(r *http.Request) string {
	ver := s.displayVersion()
	env := s.envName()
	var b strings.Builder
	b.WriteString(`<footer class="site-footer" role="contentinfo" data-app-version="`)
	b.WriteString(html.EscapeString(ver))
	b.WriteString(`"`)
	if s.appCommit != "" {
		b.WriteString(` data-app-commit="`)
		b.WriteString(html.EscapeString(s.appCommit))
		b.WriteString(`"`)
	}
	if env != "" {
		b.WriteString(` data-app-env="`)
		b.WriteString(html.EscapeString(env))
		b.WriteString(`"`)
	}
	b.WriteString(`><span class="site-footer-brand">23step</span><span class="dot-sep" aria-hidden="true">·</span><code class="site-footer-ver">`)
	b.WriteString(html.EscapeString(ver))
	b.WriteString(`</code>`)
	if env != "" && env != "prod" {
		b.WriteString(`<span class="dot-sep" aria-hidden="true">·</span><span class="badge site-footer-env">`)
		b.WriteString(html.EscapeString(env))
		b.WriteString(`</span>`)
	}
	if pInfo, ok := perspectiveVersionFromRequest(r); ok && pInfo.Version != "" && !strings.EqualFold(pInfo.Version, ver) {
		b.WriteString(`<span class="dot-sep" aria-hidden="true">·</span><span class="muted">user last seen on <code>`)
		b.WriteString(html.EscapeString(pInfo.Version))
		b.WriteString(`</code></span>`)
	}
	b.WriteString(`<span class="dot-sep" aria-hidden="true">·</span><a class="site-footer-link" href="/status">Status</a>`)
	b.WriteString(`<span class="dot-sep" aria-hidden="true">·</span><a class="site-footer-link" href="mailto:` + supportEmail + `">` + supportEmail + `</a>`)
	b.WriteString(`<span class="dot-sep" aria-hidden="true">·</span><button type="button" class="site-footer-link site-footer-btn" data-support-chat-open>AI Support</button>`)
	b.WriteString(`</footer>`)
	return b.String()
}

// htmlFooterWriter buffers text/html responses so the version footer is injected
// consistently before </body> across every HTML route without buffering JSON, SSE, or binary streams.
type htmlFooterWriter struct {
	http.ResponseWriter
	req         *http.Request
	srv         *Server
	decided     bool
	isHTML      bool
	statusCode  int
	buf         bytes.Buffer
	wroteHeader bool
	compress    bool // set by compressHTML
}

func newHTMLFooterWriter(w http.ResponseWriter, r *http.Request, s *Server) *htmlFooterWriter {
	return &htmlFooterWriter{
		ResponseWriter: w,
		req:            r,
		srv:            s,
		statusCode:     http.StatusOK,
	}
}

func (hw *htmlFooterWriter) decide() {
	if hw.decided {
		return
	}
	hw.decided = true
	if hw.req.Method == http.MethodHead {
		hw.isHTML = false
		return
	}
	ct := strings.ToLower(strings.TrimSpace(hw.Header().Get("Content-Type")))
	hw.isHTML = strings.HasPrefix(ct, "text/html") && hw.Header().Get("Content-Encoding") == ""
}

func (hw *htmlFooterWriter) WriteHeader(code int) {
	hw.statusCode = code
	hw.decide()
	if !hw.isHTML {
		hw.wroteHeader = true
		hw.ResponseWriter.WriteHeader(code)
	}
}

func (hw *htmlFooterWriter) Write(p []byte) (int, error) {
	if !hw.decided {
		if hw.Header().Get("Content-Type") == "" {
			hw.Header().Set("Content-Type", http.DetectContentType(p))
		}
		hw.decide()
	}
	if !hw.isHTML {
		if !hw.wroteHeader {
			hw.wroteHeader = true
			hw.ResponseWriter.WriteHeader(hw.statusCode)
		}
		return hw.ResponseWriter.Write(p)
	}
	return hw.buf.Write(p)
}

func (hw *htmlFooterWriter) Flush() {
	if hw.decided && hw.isHTML {
		return
	}
	if f, ok := hw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (hw *htmlFooterWriter) Unwrap() http.ResponseWriter {
	return hw.ResponseWriter
}

func (hw *htmlFooterWriter) finish() {
	if !hw.decided || !hw.isHTML {
		return
	}
	raw := hw.buf.Bytes()
	if len(raw) > 0 {
		if hw.srv != nil && hw.srv.disableSmartlook() {
			raw = bytes.ReplaceAll(raw, []byte(smartlookSnippet), nil)
		}
		if hw.srv != nil && hw.srv.isPreprod() {
			raw = reCanonicalLinkTag.ReplaceAll(raw, nil)
			if !bytes.Contains(bytes.ToLower(raw), []byte(`name="robots"`)) {
				if idx := bytes.Index(bytes.ToLower(raw), []byte("</head>")); idx >= 0 {
					const robotsMeta = `<meta name="robots" content="noindex, nofollow">`
					injected := make([]byte, 0, len(raw)+len(robotsMeta))
					injected = append(injected, raw[:idx]...)
					injected = append(injected, robotsMeta...)
					injected = append(injected, raw[idx:]...)
					raw = injected
				}
			}
			if hw.req == nil || !strings.HasPrefix(hw.req.URL.Path, "/app/admin/object") {
				if banner := hw.srv.preprodBannerHTML(); banner != "" && !bytes.Contains(raw, []byte(`class="preprod-banner"`)) {
					if loc := reHTMLBodyOpenTag.FindIndex(raw); loc != nil {
						injected := make([]byte, 0, len(raw)+len(banner))
						injected = append(injected, raw[:loc[1]]...)
						injected = append(injected, banner...)
						injected = append(injected, raw[loc[1]:]...)
						raw = injected
					}
				}
			}
		}
		var suffix bytes.Buffer
		if !bytes.Contains(raw, []byte(`class="site-footer"`)) {
			suffix.WriteString(hw.srv.pageFooterHTML(hw.req))
		}
		if hw.shouldInjectSupportChat(raw) {
			suffix.WriteString(supportChatScript)
		}
		if hw.shouldInjectOnboardingWizard(raw) {
			suffix.WriteString(onboardingWizardScript)
		}
		if suffix.Len() > 0 {
			idx := bytes.LastIndex(raw, []byte("</body>"))
			if idx < 0 {
				idx = bytes.LastIndex(bytes.ToLower(raw), []byte("</body>"))
			}
			if idx >= 0 {
				extra := suffix.Bytes()
				injected := make([]byte, 0, len(raw)+len(extra))
				injected = append(injected, raw[:idx]...)
				injected = append(injected, extra...)
				injected = append(injected, raw[idx:]...)
				raw = injected
			}
		}
	}
	if hw.srv.inlineAssetsForRequest(hw.req.Context()) {
		raw = inlineAssetTags(raw)
	}
	hw.Header().Del("Content-Length")
	if hw.compress && !hw.wroteHeader {
		hw.wroteHeader = true
		writeEncoded(hw.ResponseWriter, hw.req, hw.statusCode, raw)
		return
	}
	if !hw.wroteHeader {
		hw.wroteHeader = true
		hw.ResponseWriter.WriteHeader(hw.statusCode)
	}
	_, _ = hw.ResponseWriter.Write(raw)
}

// shouldInjectSupportChat reports whether the buffered HTML page can safely
// mount the deferred support chat script under its CSP and stylesheet.
func (hw *htmlFooterWriter) shouldInjectSupportChat(raw []byte) bool {
	if hw == nil || hw.req == nil || strings.HasPrefix(hw.req.URL.Path, "/app/admin/object") {
		return false
	}
	if bytes.Contains(raw, []byte(supportChatScript)) || bytes.Contains(raw, []byte("support_chat.")) {
		return false
	}
	csp := hw.Header().Get("Content-Security-Policy")
	if csp != "" && !strings.Contains(csp, "script-src 'self'") {
		return false
	}
	return bytes.Contains(raw, []byte(stylesheetLink)) || bytes.Contains(raw, []byte("site-footer")) || bytes.Contains(raw, []byte("</head>"))
}

// shouldInjectOnboardingWizard reports whether the buffered HTML page is a
// signed-in app page or a public live demo page that can mount the interactive
// onboarding tour script.
func (hw *htmlFooterWriter) shouldInjectOnboardingWizard(raw []byte) bool {
	if hw == nil || hw.req == nil || strings.HasPrefix(hw.req.URL.Path, "/app/admin/object") {
		return false
	}
	if bytes.Contains(raw, []byte(onboardingWizardScript)) || bytes.Contains(raw, []byte("onboarding_wizard.")) {
		return false
	}
	if !bytes.Contains(raw, []byte(`data-profile`)) && !bytes.Contains(raw, []byte(`data-demo-wizard`)) {
		return false
	}
	csp := hw.Header().Get("Content-Security-Policy")
	if csp != "" && !strings.Contains(csp, "script-src 'self'") {
		return false
	}
	return true
}

// ResetVersionCache clears the in-memory member version throttle map (used in tests).
func (s *Server) ResetVersionCache() {
	s.versionSeen = sync.Map{}
}
