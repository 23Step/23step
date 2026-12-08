package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

var oauthSupportedScopes = []string{
	tenant.ScopeRead,
	tenant.ScopeWrite,
	tenant.ScopeLaunch,
	tenant.ScopePluginsRead,
	tenant.ScopePluginsComment,
	tenant.ScopePluginsTasks,
	tenant.ScopePluginsWrite,
}

var oauthScopeDescriptions = map[string]string{
	tenant.ScopeRead:           "Read recorded agent runs, logs, diffs, and screenshots",
	tenant.ScopeWrite:          "Upload agent runs, telemetry traces, commands, screenshots, and annotations",
	tenant.ScopeLaunch:         "Enqueue, claim, and update status for remote CLI session launches (agy, claude, codex, cursor-agent, gemini, opencode)",
	tenant.ScopePluginsRead:    "Read Session Marketplace reports (LastLook, Lore, Stride, SchemaWatch, TestForge, ShipLog, Aegis)",
	tenant.ScopePluginsComment: "Post comments on Session Marketplace documents and tasks",
	tenant.ScopePluginsTasks:   "Mark Session Marketplace review and audit tasks complete",
	tenant.ScopePluginsWrite:   "Trigger on-demand Session Marketplace synthesis",
}

// staticOAuthClients provides built-in partner client definitions for harnesses
// that pre-register fixed callback URIs (e.g. Antigravity, Claude, ChatGPT/Codex, Cursor)
// as well as the official 23step CLI and Recorder plugin loopback login flows.
var staticOAuthClients = map[string]tenant.OAuthClient{
	"23step-cli": {
		ClientID:         "23step-cli",
		ClientName:       "23step CLI",
		RegistrationKind: "static",
		RedirectURIs: []string{
			"http://127.0.0.1/callback",
			"http://localhost/callback",
			"http://[::1]/callback",
		},
	},
	"23step-recorder": {
		ClientID:         "23step-recorder",
		ClientName:       "23step Recorder Plugin",
		RegistrationKind: "static",
		RedirectURIs: []string{
			"http://127.0.0.1/callback",
			"http://localhost/callback",
			"http://[::1]/callback",
		},
	},
	"23step-overlay": {
		ClientID:         "23step-overlay",
		ClientName:       "23step Overlay",
		RegistrationKind: "static",
		RedirectURIs: []string{
			"http://127.0.0.1/callback",
			"http://localhost/callback",
			"http://[::1]/callback",
		},
	},
	"antigravity": {
		ClientID:         "antigravity",
		ClientName:       "Google Antigravity",
		RegistrationKind: "static",
		RedirectURIs: []string{
			"https://antigravity.google/oauth-callback",
			"https://antigravity.google/oauth/callback",
			"https://antigravity.google.com/oauth/callback",
			"http://127.0.0.1/callback",
			"http://localhost/callback",
		},
	},
	"23step-antigravity": {
		ClientID:         "23step-antigravity",
		ClientName:       "Google Antigravity",
		RegistrationKind: "static",
		RedirectURIs: []string{
			"https://antigravity.google/oauth-callback",
			"https://antigravity.google/oauth/callback",
			"https://antigravity.google.com/oauth/callback",
		},
	},
	"cursor": {
		ClientID:         "cursor",
		ClientName:       "Cursor",
		RegistrationKind: "static",
		RedirectURIs: []string{
			"http://localhost:8787/callback",
			"http://127.0.0.1:8787/callback",
			"cursor://anysphere.cursor-mcp/oauth/callback",
		},
	},
	"claude-code": {
		ClientID:         "claude-code",
		ClientName:       "Claude Code",
		RegistrationKind: "static",
		RedirectURIs: []string{
			"https://claude.ai/api/mcp/auth_callback",
			"https://claude.com/api/mcp/auth_callback",
		},
	},
}

func (s *Server) oauthIssuer() string {
	if app := strings.TrimRight(strings.TrimSpace(s.appURL), "/"); app != "" {
		return app
	}
	if pub := strings.TrimRight(strings.TrimSpace(s.publicBase), "/"); pub != "" {
		return pub
	}
	return ""
}

func (s *Server) oauthIssuerForRequest(r *http.Request) string {
	if app := strings.TrimRight(strings.TrimSpace(s.appURL), "/"); app != "" {
		return app
	}
	if pub := strings.TrimRight(strings.TrimSpace(s.publicBase), "/"); pub != "" {
		return pub
	}
	if r != nil && r.Host != "" {
		scheme := "https"
		if !cookieSecure(r) {
			scheme = "http"
		}
		return scheme + "://" + r.Host
	}
	return "https://app.23step.com"
}

func writeOAuthCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept")
	w.Header().Set("Access-Control-Max-Age", "600")
}

func (s *Server) oauthPreflight(w http.ResponseWriter, r *http.Request) {
	writeOAuthCORS(w)
	w.WriteHeader(http.StatusNoContent)
}

// oauthAuthServerMetadata implements RFC 8414 Authorization Server Metadata for MCP OAuth 2.1.
func (s *Server) oauthAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	writeOAuthCORS(w)
	iss := s.oauthIssuerForRequest(r)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/oauth/authorize",
		"device_authorization_endpoint":                  iss + "/oauth/device_authorization",
		"token_endpoint":                                 iss + "/oauth/token",
		"registration_endpoint":                          iss + "/oauth/register",
		"revocation_endpoint":                            iss + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token", tenant.OAuthDeviceGrantType},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"code_challenge_methods_supported":               []string{"S256"},
		"scopes_supported":                               oauthSupportedScopes,
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
		"service_documentation":                          "https://23step.com/docs/mcp",
	})
}

// isAllowedOAuthRedirectURI enforces strict redirect URI safety for DCR and static clients:
// allows RFC 8252 loopback URIs (http://127.0.0.1[:port]/..., http://localhost[:port]/...),
// known harness custom URI schemes, and explicitly allowlisted HTTPS harness callback hosts.
func isAllowedOAuthRedirectURI(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 512 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.User != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	switch scheme {
	case "http":
		return host == "127.0.0.1" || host == "localhost" || host == "::1"
	case "https":
		switch host {
		case "antigravity.google", "antigravity.google.com",
			"claude.ai", "claude.com",
			"chatgpt.com", "chat.openai.com", "platform.openai.com",
			"cursor.com", "cursor.sh",
			"vscode.dev", "insiders.vscode.dev",
			"23step.com", "app.23step.com", "dev.23step.com", "staging.23step.com":
			return u.Path != "" && u.Path != "/"
		default:
			return false
		}
	case "cursor", "claude", "vscode", "vscode-insiders", "antigravity", "codex", "windsurf", "zed":
		return u.Host != "" || u.Path != ""
	default:
		return false
	}
}

// redirectURIMatches performs OAuth 2.1 exact redirect URI matching, allowing
// RFC 8252 ephemeral port matching for http://127.0.0.1 and http://localhost
// when the registered URI omits a port.
func redirectURIMatches(registered, requested string) bool {
	if registered == requested {
		return true
	}
	ru, err1 := url.Parse(registered)
	qu, err2 := url.Parse(requested)
	if err1 != nil || err2 != nil {
		return false
	}
	if strings.EqualFold(ru.Scheme, "http") && strings.EqualFold(qu.Scheme, "http") {
		rHost := strings.ToLower(ru.Hostname())
		qHost := strings.ToLower(qu.Hostname())
		if (rHost == "127.0.0.1" || rHost == "localhost" || rHost == "::1") && rHost == qHost {
			if ru.Port() == "" && ru.Path == qu.Path && ru.RawQuery == qu.RawQuery {
				return true
			}
		}
	}
	return false
}

func clientAllowsRedirectURI(c tenant.OAuthClient, uri string) bool {
	for _, reg := range c.RedirectURIs {
		if redirectURIMatches(reg, uri) {
			return true
		}
	}
	return false
}

// oauthRegister implements constrained RFC 7591 Dynamic Client Registration so MCP clients
// (Claude Code, Cursor, Codex, mcp-remote, Antigravity) can register public PKCE clients
// without allowing open redirect abuse.
func (s *Server) oauthRegister(w http.ResponseWriter, r *http.Request) {
	writeOAuthCORS(w)
	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON body")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 10 {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris must contain 1 to 10 URIs")
		return
	}
	cleanURIs := make([]string, 0, len(req.RedirectURIs))
	for _, raw := range req.RedirectURIs {
		u := strings.TrimSpace(raw)
		if !isAllowedOAuthRedirectURI(u) {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uri must be a loopback URI or allowlisted harness callback")
			return
		}
		cleanURIs = append(cleanURIs, u)
	}
	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "MCP Client"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		writeOAuthErrorJSON(w, http.StatusInternalServerError, "server_error", "failed to generate client_id")
		return
	}
	clientID := "stcli_" + base64.RawURLEncoding.EncodeToString(rnd[:])
	now := s.oauthNow().UTC()
	stored, err := s.accounts.UpsertOAuthClient(r.Context(), tenant.OAuthClient{
		ClientID:         clientID,
		ClientName:       name,
		RedirectURIs:     cleanURIs,
		RegistrationKind: "dcr",
		CreatedAt:        now.Format(time.RFC3339),
	})
	if err != nil {
		writeOAuthErrorJSON(w, http.StatusInternalServerError, "server_error", "could not persist client")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"client_id":                  stored.ClientID,
		"client_id_issued_at":        now.Unix(),
		"client_name":                stored.ClientName,
		"redirect_uris":              stored.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

func isPrivateOrLoopbackIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

// resolveOAuthClient looks up clientID in static clients, registered DCR clients, or
// fetches an MCP Client ID Metadata Document (CIMD) when clientID is an HTTPS URL.
func (s *Server) resolveOAuthClient(ctx context.Context, clientID string) (tenant.OAuthClient, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return tenant.OAuthClient{}, errors.New("missing client_id")
	}
	if sc, ok := staticOAuthClients[clientID]; ok {
		return sc, nil
	}
	if stored, err := s.accounts.GetOAuthClient(ctx, clientID); err == nil {
		return stored, nil
	}
	if strings.HasPrefix(clientID, "https://") {
		return s.fetchCIMDClient(ctx, clientID)
	}
	return tenant.OAuthClient{}, errors.New("unknown client_id")
}

func (s *Server) fetchCIMDClient(ctx context.Context, clientURL string) (tenant.OAuthClient, error) {
	u, err := url.Parse(clientURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.Path == "" || u.Path == "/" || u.Fragment != "" || u.User != nil {
		return tenant.OAuthClient{}, errors.New("invalid client_id metadata URL")
	}
	host := u.Hostname()
	hc := s.oauthCIMDClient
	if hc == nil {
		// Enforce SSRF protection when using the production HTTP client.
		if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") {
			return tenant.OAuthClient{}, errors.New("disallowed client_id host")
		}
		if ip := net.ParseIP(host); ip != nil && isPrivateOrLoopbackIP(ip) {
			return tenant.OAuthClient{}, errors.New("disallowed private client_id IP")
		}
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		tr := &http.Transport{
			DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
				h, port, serr := net.SplitHostPort(addr)
				if serr != nil {
					return nil, serr
				}
				ips, lerr := net.DefaultResolver.LookupIPAddr(dctx, h)
				if lerr != nil || len(ips) == 0 {
					return nil, errors.New("could not resolve client_id host")
				}
				for _, ip := range ips {
					if isPrivateOrLoopbackIP(ip.IP) {
						return nil, errors.New("disallowed private client_id address")
					}
				}
				return dialer.DialContext(dctx, network, net.JoinHostPort(ips[0].IP.String(), port))
			},
		}
		hc = &http.Client{
			Timeout:   6 * time.Second,
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientURL, nil)
	if err != nil {
		return tenant.OAuthClient{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return tenant.OAuthClient{}, fmt.Errorf("fetch client metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return tenant.OAuthClient{}, fmt.Errorf("client metadata http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil {
		return tenant.OAuthClient{}, err
	}
	var doc struct {
		ClientID                string   `json:"client_id"`
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return tenant.OAuthClient{}, errors.New("invalid client metadata JSON")
	}
	if strings.TrimSpace(doc.ClientID) != clientURL {
		return tenant.OAuthClient{}, errors.New("client_id metadata mismatch")
	}
	if len(doc.RedirectURIs) == 0 || len(doc.RedirectURIs) > 10 {
		return tenant.OAuthClient{}, errors.New("client metadata missing redirect_uris")
	}
	for _, ru := range doc.RedirectURIs {
		if !isAllowedOAuthRedirectURI(ru) {
			return tenant.OAuthClient{}, errors.New("client metadata contains disallowed redirect_uri")
		}
	}
	name := strings.TrimSpace(doc.ClientName)
	if name == "" {
		name = u.Host
	}
	c := tenant.OAuthClient{
		ClientID:         clientURL,
		ClientName:       name,
		RedirectURIs:     doc.RedirectURIs,
		RegistrationKind: "cimd",
		CreatedAt:        s.oauthNow().UTC().Format(time.RFC3339),
	}
	_, _ = s.accounts.UpsertOAuthClient(ctx, c)
	return c, nil
}

func (s *Server) validOAuthResource(raw string, r *http.Request) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return tenant.NormalizeOAuthResource(s.defaultMCPResource(r)), true
	}
	norm := tenant.NormalizeOAuthResource(raw)
	if norm == "" {
		return "", false
	}
	candidates := []string{
		tenant.NormalizeOAuthResource("https://mcp.23step.com"),
		tenant.NormalizeOAuthResource("https://api.23step.com"),
		tenant.NormalizeOAuthResource(s.publicBase),
		tenant.NormalizeOAuthResource(s.appURL),
	}
	if r != nil && r.Host != "" {
		scheme := "https"
		if !cookieSecure(r) {
			scheme = "http"
		}
		candidates = append(candidates, tenant.NormalizeOAuthResource(scheme+"://"+r.Host))
	}
	for _, c := range candidates {
		if c != "" && (norm == c || strings.HasPrefix(norm, c+"/")) {
			return norm, true
		}
	}
	return "", false
}

func (s *Server) defaultMCPResource(r *http.Request) string {
	if pub := strings.TrimSpace(s.publicBase); pub != "" && s.serveMCP {
		return pub
	}
	if app := strings.TrimSpace(s.appURL); app != "" {
		if strings.Contains(app, "app.23step.com") {
			return "https://mcp.23step.com"
		}
		return app
	}
	if r != nil && r.Host != "" {
		scheme := "https"
		if !cookieSecure(r) {
			scheme = "http"
		}
		return scheme + "://" + r.Host
	}
	return "https://mcp.23step.com"
}

func parseRequestedOAuthScopes(raw string) []string {
	allowed := make(map[string]bool, len(oauthSupportedScopes))
	for _, sc := range oauthSupportedScopes {
		allowed[sc] = true
	}
	var out []string
	seen := make(map[string]bool)
	for _, tok := range strings.Fields(raw) {
		norm := tenant.CanonicalScopes([]string{tok})
		for _, sc := range norm {
			if allowed[sc] && !seen[sc] {
				seen[sc] = true
				out = append(out, sc)
			}
		}
	}
	if len(out) == 0 {
		return []string{tenant.ScopeRead, tenant.ScopePluginsRead}
	}
	return out
}

func verifyPKCES256(verifier, challenge string) bool {
	verifier = strings.TrimSpace(verifier)
	challenge = strings.TrimSpace(challenge)
	if len(verifier) < 43 || len(verifier) > 128 || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return len(computed) == len(challenge) && subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

func appendOAuthRedirectParams(redirectURI string, params map[string]string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return redirectURI
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func writeOAuthErrorJSON(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"error_description": desc,
	})
}

func oauthConsentFormActionTarget(redirectURI string) string {
	u, err := url.Parse(strings.TrimSpace(redirectURI))
	if err != nil || u.Scheme == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	var target string
	if scheme == "http" || scheme == "https" {
		if u.Host == "" {
			return ""
		}
		target = scheme + "://" + u.Host
	} else {
		target = scheme + ":"
	}
	if strings.ContainsAny(target, " \t\r\n;,'\"") {
		return ""
	}
	return target
}

func oauthConsentCSP(redirectURI string) string {
	formAction := "'self'"
	if target := oauthConsentFormActionTarget(redirectURI); target != "" {
		formAction += " " + target
	}
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' " + smartlookScriptSrc + "; connect-src 'self' " + smartlookConnectSrc + "; form-action " + formAction + "; base-uri 'none'; frame-ancestors 'none'"
}

type oauthConsentScope struct {
	Name        string
	Description string
}

var oauthConsentTmpl = template.Must(template.New("oauth_consent").Parse(strings.Replace(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Authorize {{.ClientName}} · 23step</title>
__APP_HEAD__</head><body>
<main class="wrap" style="max-width:520px;margin:48px auto">
  <section class="card stack">
    <div>
      <p class="kicker">{{.Kicker}}</p>
      <h1 style="margin:6px 0 8px">Authorize {{.ClientName}}</h1>
      <p class="muted">Signed in as <strong>{{.Email}}</strong> ({{.OrgName}}). Grant <strong>{{.ClientName}}</strong> access to {{.TargetLabel}} (<code>{{.Resource}}</code>)?{{if .IsCLIKey}} Approving creates a revocable static API key in <strong>Account › API keys</strong>.{{else if .IsCLIOAuth}} Approving creates a revocable OAuth 2.1 session in <strong>Account › Connected sessions</strong> with short-lived, auto-refreshing tokens.{{end}}</p>
    </div>
    <ul class="stack-sm" style="margin:0;padding-left:18px">
      {{range .Scopes}}
      <li><code>{{.Name}}</code> — <span class="muted">{{.Description}}</span></li>
      {{end}}
    </ul>
    <form method="POST" action="/oauth/authorize" class="stack-sm" style="margin-top:8px">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="client_id" value="{{.ClientID}}">
      <input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
      <input type="hidden" name="state" value="{{.State}}">
      <input type="hidden" name="scope" value="{{.ScopeRaw}}">
      <input type="hidden" name="resource" value="{{.Resource}}">
      <input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
      <input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
      {{if .Label}}<input type="hidden" name="label" value="{{.Label}}">{{end}}
      {{if .CLIMode}}<input type="hidden" name="cli_mode" value="{{.CLIMode}}">{{end}}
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

// oauthAuthorize handles GET (render consent or redirect to Google Sign-In) and POST (approve/deny)
// for the OAuth 2.1 authorization code + PKCE S256 flow.
func (s *Server) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
	}
	param := func(key string) string {
		if r.Method == http.MethodPost {
			return strings.TrimSpace(r.FormValue(key))
		}
		return strings.TrimSpace(r.URL.Query().Get(key))
	}

	clientID := param("client_id")
	redirectURI := param("redirect_uri")
	state := param("state")
	scopeRaw := param("scope")
	resourceRaw := param("resource")
	codeChallenge := param("code_challenge")
	codeChallengeMethod := param("code_challenge_method")
	responseType := param("response_type")
	labelRaw := param("label")
	if labelRaw == "" {
		labelRaw = param("device_name")
	}
	cliMode := strings.ToLower(param("cli_mode"))

	client, err := s.resolveOAuthClient(r.Context(), clientID)
	if err != nil {
		http.Error(w, "unknown or invalid client_id: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !clientAllowsRedirectURI(client, redirectURI) {
		http.Error(w, "redirect_uri is not registered for this client", http.StatusBadRequest)
		return
	}
	issuer := s.oauthIssuerForRequest(r)
	failRedirect := func(code, desc string) {
		dest := appendOAuthRedirectParams(redirectURI, map[string]string{
			"error":             code,
			"error_description": desc,
			"state":             state,
			"iss":               issuer,
		})
		http.Redirect(w, r, dest, http.StatusFound)
	}

	if r.Method == http.MethodGet && responseType != "code" {
		failRedirect("unsupported_response_type", "only response_type=code is supported")
		return
	}
	if codeChallenge == "" || !strings.EqualFold(codeChallengeMethod, "S256") {
		failRedirect("invalid_request", "PKCE S256 code_challenge is required")
		return
	}
	resource, resOK := s.validOAuthResource(resourceRaw, r)
	if !resOK {
		failRedirect("invalid_target", "resource URI is not allowed")
		return
	}
	scopes := parseRequestedOAuthScopes(scopeRaw)

	// Require a signed-in human browser session (Google Sign-In).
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
		redirectTo(w, r, "/auth/start?next=%2Fapp%2Fdashboard")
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

	if cliMode == "api_key" && org.APIKeysDisabled {
		failRedirect("api_keys_disabled", "Static API keys are disabled by your organization admin. Run `23step login` without --api-key to authenticate with OAuth 2.1.")
		return
	}

	if r.Method == http.MethodGet {
		allOrgs, _ := s.accounts.ListUserOrgs(r.Context(), email)
		var enabledOrgs []tenant.UserOrg
		for _, uo := range allOrgs {
			if uo.Enabled {
				enabledOrgs = append(enabledOrgs, uo)
			}
		}
		scopeItems := make([]oauthConsentScope, 0, len(scopes))
		for _, sc := range scopes {
			desc := oauthScopeDescriptions[sc]
			if desc == "" {
				desc = sc
			}
			scopeItems = append(scopeItems, oauthConsentScope{Name: sc, Description: desc})
		}
		isCLI := client.ClientID == "23step-cli" || client.ClientID == "23step-recorder" || client.ClientID == "23step-overlay"
		isCLIKey := isCLI && cliMode == "api_key"
		isCLIOAuth := isCLI && !isCLIKey
		kicker := "MCP OAuth 2.1"
		targetLabel := "your 23step MCP server"
		if client.ClientID == "23step-overlay" {
			kicker = "23step Overlay Login"
			targetLabel = "your 23step account"
		} else if isCLI {
			kicker = "23step CLI Login"
			targetLabel = "your 23step account"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", oauthConsentCSP(redirectURI))
		_ = oauthConsentTmpl.Execute(w, map[string]any{
			"Kicker":              kicker,
			"TargetLabel":         targetLabel,
			"IsCLIKey":            isCLIKey,
			"IsCLIOAuth":          isCLIOAuth,
			"Label":               cleanOptionalOAuthLabel(labelRaw),
			"CLIMode":             cliMode,
			"ClientName":          client.ClientName,
			"ClientID":            client.ClientID,
			"Email":               email,
			"OrgID":               org.ID,
			"OrgName":             org.Name,
			"Orgs":                enabledOrgs,
			"Resource":            resource,
			"Scopes":              scopeItems,
			"ScopeRaw":            strings.Join(scopes, " "),
			"RedirectURI":         redirectURI,
			"State":               state,
			"CodeChallenge":       codeChallenge,
			"CodeChallengeMethod": "S256",
			"CSRF":                s.csrfToken(email),
		})
		return
	}

	// POST /oauth/authorize — verify CSRF & same-site origin before issuing authorization code.
	if !sameSiteLogout(r) || !s.csrfOK(email, r.FormValue("csrf")) {
		http.Error(w, "invalid or expired authorization form", http.StatusForbidden)
		return
	}
	if strings.TrimSpace(r.FormValue("decision")) != "approve" {
		failRedirect("access_denied", "user denied authorization")
		return
	}

	rawCode, err := s.accounts.CreateOAuthCode(r.Context(), tenant.OAuthCode{
		ClientID:            client.ClientID,
		UserEmail:           email,
		OrgID:               org.ID,
		RedirectURI:         redirectURI,
		Resource:            resource,
		Scopes:              scopes,
		CodeChallenge:       codeChallenge,
		CodeChallengeMethod: "S256",
		Label:               cleanOptionalOAuthLabel(labelRaw),
	}, s.oauthNow().UTC())
	if err != nil {
		failRedirect("server_error", "could not mint authorization code")
		return
	}
	_ = s.accounts.Audit(r.Context(), p, "oauth_authorize", client.ClientID, strings.Join(scopes, " "), 0)
	dest := appendOAuthRedirectParams(redirectURI, map[string]string{
		"code":  rawCode,
		"state": state,
		"iss":   issuer,
	})
	http.Redirect(w, r, dest, http.StatusFound)
}

// oauthToken handles POST /oauth/token for authorization_code (PKCE S256),
// rotating refresh_token, and RFC 8628 device_code grants.
func (s *Server) oauthToken(w http.ResponseWriter, r *http.Request) {
	writeOAuthCORS(w)
	var grantType, code, deviceCode, redirectURI, clientID, codeVerifier, refreshToken, resourceRaw, labelRaw string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") {
		var body struct {
			GrantType    string `json:"grant_type"`
			Code         string `json:"code"`
			DeviceCode   string `json:"device_code"`
			RedirectURI  string `json:"redirect_uri"`
			ClientID     string `json:"client_id"`
			CodeVerifier string `json:"code_verifier"`
			RefreshToken string `json:"refresh_token"`
			Resource     string `json:"resource"`
			Label        string `json:"label"`
			DeviceName   string `json:"device_name"`
			KeyName      string `json:"key_name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&body); err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
			return
		}
		grantType, code, deviceCode, redirectURI, clientID, codeVerifier, refreshToken, resourceRaw =
			body.GrantType, body.Code, body.DeviceCode, body.RedirectURI, body.ClientID, body.CodeVerifier, body.RefreshToken, body.Resource
		labelRaw = body.Label
		if labelRaw == "" {
			labelRaw = body.DeviceName
		}
		if labelRaw == "" {
			labelRaw = body.KeyName
		}
	} else {
		if err := r.ParseForm(); err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "invalid form body")
			return
		}
		grantType = r.FormValue("grant_type")
		code = r.FormValue("code")
		deviceCode = r.FormValue("device_code")
		redirectURI = r.FormValue("redirect_uri")
		clientID = r.FormValue("client_id")
		codeVerifier = r.FormValue("code_verifier")
		refreshToken = r.FormValue("refresh_token")
		resourceRaw = r.FormValue("resource")
		labelRaw = r.FormValue("label")
		if labelRaw == "" {
			labelRaw = r.FormValue("device_name")
		}
		if labelRaw == "" {
			labelRaw = r.FormValue("key_name")
		}
	}
	if clientID == "" {
		if u, _, ok := r.BasicAuth(); ok {
			clientID = u
		}
	}

	now := s.oauthNow().UTC()
	switch strings.TrimSpace(grantType) {
	case "authorization_code":
		rec, err := s.accounts.ConsumeOAuthCode(r.Context(), code, now)
		if err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "authorization code is invalid, expired, or already used")
			return
		}
		if strings.TrimSpace(clientID) != "" && rec.ClientID != strings.TrimSpace(clientID) {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "client_id mismatch")
			return
		}
		if strings.TrimSpace(redirectURI) != rec.RedirectURI {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch")
			return
		}
		if !verifyPKCES256(codeVerifier, rec.CodeChallenge) {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "PKCE code_verifier mismatch")
			return
		}
		if strings.TrimSpace(resourceRaw) != "" && !tenant.OAuthResourceMatches(rec.Resource, resourceRaw) {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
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
	case "refresh_token":
		newAccess, newRefresh, tok, err := s.accounts.RotateOAuthRefreshToken(
			r.Context(), refreshToken, clientID, resourceRaw, now,
		)
		if err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "refresh token is invalid, expired, or revoked")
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
			"access_token":  newAccess,
			"token_type":    "Bearer",
			"expires_in":    int(tenant.OAuthAccessTTL / time.Second),
			"refresh_token": newRefresh,
			"scope":         strings.Join(tok.Scopes, " "),
			"email":         tok.UserEmail,
			"org_id":        tok.OrgID,
			"org_name":      orgName,
			"session_id":    tok.FamilyID,
		})
	case tenant.OAuthDeviceGrantType:
		s.oauthTokenDeviceCode(w, r, deviceCode, clientID, resourceRaw, labelRaw, now)
	default:
		writeOAuthErrorJSON(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code, refresh_token, and device_code are supported")
	}
}

// oauthRevoke implements RFC 7009 token revocation.
func (s *Server) oauthRevoke(w http.ResponseWriter, r *http.Request) {
	writeOAuthCORS(w)
	var tok string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") {
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err == nil {
			tok = strings.TrimSpace(body.Token)
		}
	} else {
		_ = r.ParseForm()
		tok = strings.TrimSpace(r.FormValue("token"))
	}
	if tok != "" {
		_ = s.accounts.RevokeOAuthToken(r.Context(), tok)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func isLoopbackRedirectURI(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func cleanOptionalOAuthLabel(raw string) string {
	s := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if len(s) > 64 {
		s = strings.TrimSpace(s[:64])
	}
	return s
}

func cleanCLIKeyName(raw, fallback string) string {
	s := cleanOptionalOAuthLabel(raw)
	if s == "" {
		s = fallback
	}
	if s == "" {
		s = "23step-cli"
	}
	if len(s) > 64 {
		s = strings.TrimSpace(s[:64])
	}
	return s
}

// oauthCLIKey handles POST /oauth/cli-key: exchanges a single-use, PKCE S256-verified,
// human-browser-approved loopback OAuth 2.1 authorization code for a durable, revocable
// scoped st_ API key visible in Account › API keys.
func (s *Server) oauthCLIKey(w http.ResponseWriter, r *http.Request) {
	writeOAuthCORS(w)
	var code, redirectURI, clientID, codeVerifier, resourceRaw, keyNameRaw string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") {
		var body struct {
			Code         string `json:"code"`
			RedirectURI  string `json:"redirect_uri"`
			ClientID     string `json:"client_id"`
			CodeVerifier string `json:"code_verifier"`
			Resource     string `json:"resource"`
			KeyName      string `json:"key_name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&body); err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
			return
		}
		code, redirectURI, clientID, codeVerifier, resourceRaw, keyNameRaw =
			body.Code, body.RedirectURI, body.ClientID, body.CodeVerifier, body.Resource, body.KeyName
	} else {
		if err := r.ParseForm(); err != nil {
			writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_request", "invalid form body")
			return
		}
		code = r.FormValue("code")
		redirectURI = r.FormValue("redirect_uri")
		clientID = r.FormValue("client_id")
		codeVerifier = r.FormValue("code_verifier")
		resourceRaw = r.FormValue("resource")
		keyNameRaw = r.FormValue("key_name")
	}

	now := s.oauthNow().UTC()
	rec, err := s.accounts.ConsumeOAuthCode(r.Context(), code, now)
	if err != nil {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "authorization code is invalid, expired, or already used")
		return
	}
	if !isLoopbackRedirectURI(rec.RedirectURI) {
		writeOAuthErrorJSON(w, http.StatusForbidden, "invalid_client", "CLI key exchange requires a loopback redirect_uri")
		return
	}
	if strings.TrimSpace(clientID) != "" && rec.ClientID != strings.TrimSpace(clientID) {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "client_id mismatch")
		return
	}
	if strings.TrimSpace(redirectURI) != rec.RedirectURI {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch")
		return
	}
	if !verifyPKCES256(codeVerifier, rec.CodeChallenge) {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_grant", "PKCE code_verifier mismatch")
		return
	}
	if strings.TrimSpace(resourceRaw) != "" && !tenant.OAuthResourceMatches(rec.Resource, resourceRaw) {
		writeOAuthErrorJSON(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
		return
	}
	if _, ok := s.accounts.MemberRole(r.Context(), rec.OrgID, rec.UserEmail); !ok {
		writeOAuthErrorJSON(w, http.StatusForbidden, "access_denied", "user is not an active member of this organization")
		return
	}
	org, err := s.accounts.Org(r.Context(), rec.OrgID)
	if err != nil {
		writeOAuthErrorJSON(w, http.StatusInternalServerError, "server_error", "could not load organization")
		return
	}
	if org.APIKeysDisabled {
		writeOAuthErrorJSON(w, http.StatusForbidden, "api_keys_disabled", "Static API keys are disabled by your organization admin. Run `23step login` to authenticate with OAuth 2.1.")
		return
	}
	fallbackName := "23step-cli"
	if rec.ClientID == "23step-recorder" {
		fallbackName = "23step-recorder"
	}
	keyName := cleanCLIKeyName(keyNameRaw, fallbackName)
	humanPrincipal := tenant.Principal{
		OrgID:   rec.OrgID,
		Email:   rec.UserEmail,
		Session: true,
	}
	plainKey, info, err := s.accounts.CreateKey(r.Context(), humanPrincipal, keyName, rec.Scopes)
	if err != nil {
		if errors.Is(err, tenant.ErrAPIKeysDisabled) {
			writeOAuthErrorJSON(w, http.StatusForbidden, "api_keys_disabled", "Static API keys are disabled by your organization admin. Run `23step login` to authenticate with OAuth 2.1.")
			return
		}
		writeOAuthErrorJSON(w, http.StatusInternalServerError, "server_error", "could not mint API key")
		return
	}
	_ = s.accounts.Audit(r.Context(), humanPrincipal, "oauth_cli_key", info.ID, strings.Join(rec.Scopes, " "), 0)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"api_key":  plainKey,
		"key_id":   info.ID,
		"key_name": info.Name,
		"org_id":   org.ID,
		"org_name": org.Name,
		"email":    rec.UserEmail,
		"scopes":   rec.Scopes,
	})
}
