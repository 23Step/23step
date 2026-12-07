//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

const (
	demoCalendarShortURL = "https://calendar.app.google/EmRyQ1DhBgRn4T66A"
	demoCalendarEmbedURL = "https://calendar.google.com/calendar/appointments/schedules/AcZssZ1NQZvlTHfkpY7scEwuB3Xtr2-UYISITzkVVi5Cihp6Bw9Qiy3OA4z55eGSth8X2SzXwupg-7Px?gv=true"
	demoFormTokenScope   = "public-demo-form"
	demoMaxBodyBytes     = 32 << 10 // 32 KiB
	demoPerIPBurst       = 5
	demoPerIPRefill      = 30 * time.Second
	demoGlobalBurst      = 40
	demoGlobalRefill     = 2 * time.Second
)

type demoChoice struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

var (
	demoFeatureOptions = []demoChoice{
		{
			Value:       "visual_replay",
			Label:       "Visual replay & shareable step links",
			Description: "Prompts, commands, tool calls, and browser/desktop screenshots in one link.",
		},
		{
			Value:       "live_overlay",
			Label:       "Live Desktop Overlay & mid-run steering",
			Description: "Watch live progress and redirect agents mid-turn from the desktop HUD.",
		},
		{
			Value:       "plugins_code_review",
			Label:       "AI Session Plugins — Code Review & QA",
			Description: "LastLook, DebtRadar, SchemaWatch, Stride, and TestForge.",
		},
		{
			Value:       "plugins_security",
			Label:       "AI Session Plugins — Security & Compliance",
			Description: "Aegis & Attest — OWASP, SOC 2, GDPR, and ISO 27001.",
		},
		{
			Value:       "plugins_docs",
			Label:       "AI Session Plugins — Docs & Changelogs",
			Description: "ShipLog, GuideCraft, Lore, and TechRadar.",
		},
		{
			Value:       "finops_analytics",
			Label:       "Usage, cache & AI cost analytics",
			Description: "FinOps visibility by team, squad, harness, and model.",
		},
		{
			Value:       "mcp_server",
			Label:       "MCP server & Plugin MCP",
			Description: "Cross-agent handoff, Shared Team Brain, and IDE remediation.",
		},
		{
			Value:       "enterprise_governance",
			Label:       "Enterprise governance",
			Description: "SSO, custom retention, PII redaction, and compliance audit exports.",
		},
		{
			Value:       "marketplace_builder",
			Label:       "Building a plugin or integration",
			Description: "Custom plugins and workflows on the 23step Marketplace.",
		},
	}

	demoAgentOptions = []demoChoice{
		{Value: "claude_code", Label: "Claude Code"},
		{Value: "cursor", Label: "Cursor / Cursor Cloud Agents"},
		{Value: "codex", Label: "Codex"},
		{Value: "antigravity_gemini", Label: "Antigravity / Gemini CLI"},
		{Value: "cline_windsurf_grok", Label: "Cline / Windsurf / Grok Bot"},
		{Value: "browser_vm_agents", Label: "Browser or computer-use agents (Playwright, Puppeteer, Linux VMs)"},
		{Value: "custom_otel", Label: "Custom internal agents (OpenTelemetry / OTLP)"},
	}

	demoUseCaseOptions = []demoChoice{
		{
			Value:       "pr_review",
			Label:       "Reviewing AI PRs, verifying tests & debugging faster",
			Description: "Developers & code reviewers",
		},
		{
			Value:       "finops_spend",
			Label:       "Tracking AI spend, cache reuse & team adoption",
			Description: "Engineering & FinOps leads",
		},
		{
			Value:       "security_audit",
			Label:       "Auditing autonomous agents, redaction & compliance",
			Description: "Security & compliance teams",
		},
		{
			Value:       "visual_qa",
			Label:       "Visual QA, E2E test synthesis & computer-use replay",
			Description: "QA & agent builders",
		},
		{
			Value:       "team_enterprise_eval",
			Label:       "Evaluating 23step Team or Enterprise",
			Description: "Org rollout, SSO, and custom plans",
		},
	}

	demoTeamSizeOptions = []demoChoice{
		{Value: "solo", Label: "Just me (Solo / Pro)"},
		{Value: "team_2_10", Label: "2–10 engineers (Team)"},
		{Value: "mid_11_50", Label: "11–50 engineers"},
		{Value: "enterprise_50_plus", Label: "50+ engineers (Enterprise)"},
	}
)

func demoOptionList(kind string) []demoChoice {
	switch kind {
	case "feature":
		return demoFeatureOptions
	case "agent":
		return demoAgentOptions
	case "use_case":
		return demoUseCaseOptions
	case "team_size":
		return demoTeamSizeOptions
	default:
		return nil
	}
}

func demoValidOption(kind, val string) bool {
	val = strings.TrimSpace(val)
	if val == "" {
		return false
	}
	for _, opt := range demoOptionList(kind) {
		if opt.Value == val {
			return true
		}
	}
	return false
}

func demoFilterOptions(kind string, vals []string) []string {
	if len(vals) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range vals {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] || !demoValidOption(kind, v) {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func demoOptionLabel(kind, val string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return "—"
	}
	for _, opt := range demoOptionList(kind) {
		if opt.Value == val {
			return opt.Label
		}
	}
	return val
}

func demoOptionLabelsJoin(kind string, vals []string, other string) string {
	labels := make([]string, 0, len(vals)+1)
	for _, v := range vals {
		labels = append(labels, demoOptionLabel(kind, v))
	}
	if other = strings.TrimSpace(other); other != "" {
		labels = append(labels, "Other: "+other)
	}
	if len(labels) == 0 {
		return "—"
	}
	return strings.Join(labels, ", ")
}

type demoFormValues struct {
	ContactName   string   `json:"contact_name"`
	WorkEmail     string   `json:"work_email"`
	CompanyName   string   `json:"company_name"`
	Features      []string `json:"features"`
	FeaturesOther string   `json:"features_other"`
	Agents        []string `json:"agents"`
	AgentsOther   string   `json:"agents_other"`
	UseCases      []string `json:"use_cases"`
	UseCasesOther string   `json:"use_cases_other"`
	TeamSize      string   `json:"team_size"`
	Notes         string   `json:"notes"`
}

func (f demoFormValues) hasFeature(v string) bool {
	for _, item := range f.Features {
		if item == v {
			return true
		}
	}
	return false
}

func (f demoFormValues) hasAgent(v string) bool {
	for _, item := range f.Agents {
		if item == v {
			return true
		}
	}
	return false
}

func (f demoFormValues) hasUseCase(v string) bool {
	for _, item := range f.UseCases {
		if item == v {
			return true
		}
	}
	return false
}

func (s *Server) demoReceiptSig(id string) string {
	mac := hmac.New(sha256.New, s.sessionKey())
	_, _ = mac.Write([]byte("demo-receipt\n" + strings.TrimSpace(id)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) demoReceiptOK(id, sig string) bool {
	id = strings.TrimSpace(id)
	sig = strings.TrimSpace(sig)
	if id == "" || sig == "" {
		return false
	}
	expected := s.demoReceiptSig(id)
	return hmac.Equal([]byte(expected), []byte(sig))
}

func demoPageCSP() string {
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' " + smartlookScriptSrc + "; connect-src 'self' " + smartlookConnectSrc + "; frame-src https://calendar.google.com https://calendar.app.google; form-action 'self'; base-uri 'none'"
}

func (s *Server) demoPublicHeader() template.HTML {
	body := `<a class="brand" href="https://23step.com" aria-label="23step"><img class="mark" src="/app/mark.png" width="32" height="32" alt="23step"></a>` +
		`<nav class="site-nav" aria-label="Primary">` +
		`<a href="/demo" aria-current="page">Demo</a>` +
		`<a href="https://23step.com">Home</a>` +
		`<a href="https://23step.com/pricing">Pricing</a>` +
		`<a href="https://23step.com/docs">Docs</a>` +
		`<a href="/status">Status</a>` +
		`</nav>` +
		`<div class="account"><a class="btn btn-sm" href="/app">Sign in</a></div>`
	return template.HTML(`<header class="topbar">` + body + `</header>`)
}

func (s *Server) demoPageHeader(r *http.Request) template.HTML {
	email, _, _, _, ok := s.uiSessionParts(r)
	if ok && strings.TrimSpace(email) != "" {
		return s.pageHeader(r, "")
	}
	return s.demoPublicHeader()
}

func (s *Server) demoPrefill(r *http.Request) (form demoFormValues, orgID, submittedBy string) {
	email, _, displayName, _, ok := s.uiSessionParts(r)
	if ok && strings.TrimSpace(email) != "" {
		form.ContactName = strings.TrimSpace(displayName)
		form.WorkEmail = strings.TrimSpace(email)
		submittedBy = strings.ToLower(strings.TrimSpace(email))
	}
	if p, pok := s.optionalPrincipal(r); pok && p.OrgID != "" && s.accounts != nil {
		orgID = p.OrgID
		if org, err := s.accounts.Org(r.Context(), p.OrgID); err == nil {
			name := strings.TrimSpace(org.Name)
			if name != "" && !strings.Contains(name, "@") {
				form.CompanyName = name
			} else if org.PrimaryDomain != "" {
				form.CompanyName = org.PrimaryDomain
			}
		}
		if form.WorkEmail == "" && p.Email != "" {
			form.WorkEmail = strings.TrimSpace(p.Email)
		}
		if submittedBy == "" && p.Email != "" {
			submittedBy = strings.ToLower(strings.TrimSpace(p.Email))
		}
	}
	return form, orgID, submittedBy
}

func (s *Server) demoRedirect(w http.ResponseWriter, r *http.Request) {
	target := "/demo"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) demoPage(w http.ResponseWriter, r *http.Request) {
	prefill, _, _ := s.demoPrefill(r)
	formToken := s.csrfToken(demoFormTokenScope)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"form_token":         formToken,
			"calendar_url":       demoCalendarShortURL,
			"calendar_embed_url": demoCalendarEmbedURL,
			"prefill":            prefill,
			"features":           demoFeatureOptions,
			"agents":             demoAgentOptions,
			"use_cases":          demoUseCaseOptions,
			"team_sizes":         demoTeamSizeOptions,
		})
		return
	}

	var confirmed *tenant.DemoRequest
	if sentID := strings.TrimSpace(r.URL.Query().Get("sent")); sentID != "" && s.accounts != nil {
		if sig := strings.TrimSpace(r.URL.Query().Get("sig")); s.demoReceiptOK(sentID, sig) {
			if req, err := s.accounts.AdminGetDemoRequest(r.Context(), sentID); err == nil {
				cp := req
				confirmed = &cp
			}
		}
	}

	s.renderDemoPage(w, r, prefill, formToken, confirmed, "", http.StatusOK)
}

func (s *Server) demoSubmit(w http.ResponseWriter, r *http.Request) {
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request is not allowed")
		return
	}
	jsonClient := wantsJSON(r) || strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json")

	rateKey := "ip:" + supportClientIP(r)
	now := time.Now()
	if (s.demoGlobalLimit != nil && !s.demoGlobalLimit.allow("global", now)) ||
		(s.demoLimit != nil && !s.demoLimit.allow(rateKey, now)) {
		w.Header().Set("Retry-After", "30")
		if jsonClient {
			writeErr(w, http.StatusTooManyRequests, "Too many demo requests right now. Please wait a moment or pick a slot directly on the calendar.")
			return
		}
		prefill, _, _ := s.demoPrefill(r)
		s.renderDemoPage(w, r, prefill, s.csrfToken(demoFormTokenScope), nil, "Too many requests right now — please wait a few seconds or pick a slot directly on the calendar.", http.StatusTooManyRequests)
		return
	}

	var form demoFormValues
	var formToken string
	var honeypot string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			FormToken     string   `json:"form_token"`
			Website       string   `json:"website"`
			ContactName   string   `json:"contact_name"`
			WorkEmail     string   `json:"work_email"`
			CompanyName   string   `json:"company_name"`
			Features      []string `json:"features"`
			FeaturesOther string   `json:"features_other"`
			Agents        []string `json:"agents"`
			AgentsOther   string   `json:"agents_other"`
			UseCases      []string `json:"use_cases"`
			UseCasesOther string   `json:"use_cases_other"`
			TeamSize      string   `json:"team_size"`
			Notes         string   `json:"notes"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, demoMaxBodyBytes)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid request payload")
			return
		}
		formToken = strings.TrimSpace(body.FormToken)
		if formToken == "" {
			formToken = strings.TrimSpace(r.Header.Get("X-Form-Token"))
		}
		honeypot = strings.TrimSpace(body.Website)
		form = demoFormValues{
			ContactName:   strings.TrimSpace(body.ContactName),
			WorkEmail:     strings.TrimSpace(body.WorkEmail),
			CompanyName:   strings.TrimSpace(body.CompanyName),
			Features:      body.Features,
			FeaturesOther: strings.TrimSpace(body.FeaturesOther),
			Agents:        body.Agents,
			AgentsOther:   strings.TrimSpace(body.AgentsOther),
			UseCases:      body.UseCases,
			UseCasesOther: strings.TrimSpace(body.UseCasesOther),
			TeamSize:      strings.TrimSpace(body.TeamSize),
			Notes:         strings.TrimSpace(body.Notes),
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, demoMaxBodyBytes)
		if err := r.ParseForm(); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid form submission")
			return
		}
		formToken = strings.TrimSpace(r.FormValue("form_token"))
		honeypot = strings.TrimSpace(r.FormValue("website"))
		form = demoFormValues{
			ContactName:   strings.TrimSpace(r.FormValue("contact_name")),
			WorkEmail:     strings.TrimSpace(r.FormValue("work_email")),
			CompanyName:   strings.TrimSpace(r.FormValue("company_name")),
			Features:      r.Form["features"],
			FeaturesOther: strings.TrimSpace(r.FormValue("features_other")),
			Agents:        r.Form["agents"],
			AgentsOther:   strings.TrimSpace(r.FormValue("agents_other")),
			UseCases:      r.Form["use_cases"],
			UseCasesOther: strings.TrimSpace(r.FormValue("use_cases_other")),
			TeamSize:      strings.TrimSpace(r.FormValue("team_size")),
			Notes:         strings.TrimSpace(r.FormValue("notes")),
		}
	}

	if honeypot != "" {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	if !s.csrfOK(demoFormTokenScope, formToken) {
		if jsonClient {
			writeErr(w, http.StatusForbidden, "invalid or expired form token")
			return
		}
		s.renderDemoPage(w, r, form, s.csrfToken(demoFormTokenScope), nil, "Your form session expired — please submit again.", http.StatusForbidden)
		return
	}

	form.Features = demoFilterOptions("feature", form.Features)
	form.Agents = demoFilterOptions("agent", form.Agents)
	form.UseCases = demoFilterOptions("use_case", form.UseCases)
	if form.TeamSize != "" && !demoValidOption("team_size", form.TeamSize) {
		form.TeamSize = ""
	}

	failValidation := func(msg string) {
		if jsonClient {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		s.renderDemoPage(w, r, form, s.csrfToken(demoFormTokenScope), nil, msg, http.StatusBadRequest)
	}

	if s.accounts == nil {
		writeErr(w, http.StatusServiceUnavailable, "demo requests unavailable")
		return
	}

	_, orgID, submittedBy := s.demoPrefill(r)
	created, err := s.accounts.CreateDemoRequest(r.Context(), tenant.DemoRequest{
		ContactName:      form.ContactName,
		WorkEmail:        form.WorkEmail,
		CompanyName:      form.CompanyName,
		Features:         form.Features,
		FeaturesOther:    form.FeaturesOther,
		Agents:           form.Agents,
		AgentsOther:      form.AgentsOther,
		UseCases:         form.UseCases,
		UseCasesOther:    form.UseCasesOther,
		TeamSize:         form.TeamSize,
		Notes:            form.Notes,
		OrgID:            orgID,
		SubmittedByEmail: submittedBy,
		SourceReferrer:   strings.TrimSpace(r.Referer()),
	})
	if err != nil {
		failValidation(err.Error())
		return
	}

	log.Printf("demo request submitted id=%s email=%s company=%q team_size=%s features=%d use_cases=%d",
		created.ID, created.WorkEmail, created.CompanyName, created.TeamSize, len(created.Features), len(created.UseCases))

	if jsonClient {
		writeJSON(w, http.StatusCreated, map[string]any{
			"ok":                 true,
			"demo_request":       created,
			"calendar_url":       demoCalendarShortURL,
			"calendar_embed_url": demoCalendarEmbedURL,
		})
		return
	}
	sig := s.demoReceiptSig(created.ID)
	http.Redirect(w, r, "/demo?sent="+url.QueryEscape(created.ID)+"&sig="+url.QueryEscape(sig), http.StatusSeeOther)
}

func (s *Server) renderDemoPage(
	w http.ResponseWriter,
	r *http.Request,
	form demoFormValues,
	formToken string,
	confirmed *tenant.DemoRequest,
	errMsg string,
	status int,
) {
	type choiceState struct {
		Value       string
		Label       string
		Description string
		Selected    bool
	}
	buildChoices := func(kind string, selected func(string) bool) []choiceState {
		opts := demoOptionList(kind)
		out := make([]choiceState, 0, len(opts))
		for _, opt := range opts {
			out = append(out, choiceState{
				Value:       opt.Value,
				Label:       opt.Label,
				Description: opt.Description,
				Selected:    selected(opt.Value),
			})
		}
		return out
	}

	base := strings.TrimRight(s.base(r), "/")
	canonical := ""
	if base != "" {
		canonical = base + "/demo"
	}
	seoHead := renderShareSEOHead(shareSEOMeta{
		Title:       "Book a Demo · 23step",
		Description: "Book a live 23step demo directly on our calendar and share your AI agent setup so we can tailor your walkthrough.",
		Canonical:   canonical,
		ImageURL:    defaultSocialOGImageURL,
		ImageAlt:    "Book a 23step Demo",
		Public:      !s.isPreprod(),
	})

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", demoPageCSP())
	compressHTML(w)
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	if err := demoPageTmpl.Execute(w, map[string]any{
		"Header":           s.demoPageHeader(r),
		"SEOHead":          seoHead,
		"FormToken":        formToken,
		"Form":             form,
		"Confirmed":        confirmed,
		"Error":            errMsg,
		"CalendarShortURL": demoCalendarShortURL,
		"CalendarEmbedURL": demoCalendarEmbedURL,
		"FeatureOptions":   buildChoices("feature", form.hasFeature),
		"AgentOptions":     buildChoices("agent", form.hasAgent),
		"UseCaseOptions":   buildChoices("use_case", form.hasUseCase),
		"TeamSizeOptions":  buildChoices("team_size", func(v string) bool { return form.TeamSize == v }),
	}); err != nil {
		log.Printf("demo page template: %v", err)
	}
}

var demoPageTmpl = template.Must(template.New("demo_page").Funcs(template.FuncMap{
	"demoLabel": demoOptionLabel,
	"demoJoin":  demoOptionLabelsJoin,
}).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Book a Demo · 23step</title>
{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
  <section class="card demo-hero">
    <div class="steps-toolbar-top">
      <div>
        <p class="kicker">Live product walkthrough · No sign-in required</p>
        <h1>Book a 23step demo</h1>
        <p class="muted ent-lede">See how 23step records, audits, and optimizes your AI agents in one place. Pick a live slot on the calendar and share a quick snapshot of your setup so we can tailor your walkthrough.</p>
      </div>
      <div class="row demo-hero-actions">
        <a class="btn btn-sm" href="#demo-calendar">Jump to calendar ↓</a>
        <a class="btn ghost btn-sm" href="{{.CalendarShortURL}}" target="_blank" rel="noopener noreferrer">Open calendar in new tab ↗</a>
      </div>
    </div>
  </section>

  <div class="demo-layout">
    <div class="demo-col-form stack">
      {{if .Confirmed}}
      <section class="card ent-confirm" role="status">
        <p class="kicker">Demo brief saved · {{.Confirmed.ID}}</p>
        <h2>Thanks, {{.Confirmed.ContactName}} — we have your demo brief</h2>
        <p class="muted">We saved your setup details for <strong>{{.Confirmed.WorkEmail}}</strong>{{if .Confirmed.CompanyName}} ({{.Confirmed.CompanyName}}){{end}}. Pick a live slot in the calendar right here, or if you already booked a time we'll bring a tailored walkthrough to your call.</p>

        <dl class="ent-summary-list">
          <div><dt>Reference</dt><dd><code>{{.Confirmed.ID}}</code></dd></div>
          <div><dt>Contact</dt><dd>{{.Confirmed.ContactName}} · {{.Confirmed.WorkEmail}}{{if .Confirmed.CompanyName}} ({{.Confirmed.CompanyName}}){{end}}</dd></div>
          <div><dt>Features of interest</dt><dd>{{demoJoin "feature" .Confirmed.Features .Confirmed.FeaturesOther}}</dd></div>
          <div><dt>Goals / use cases</dt><dd>{{demoJoin "use_case" .Confirmed.UseCases .Confirmed.UseCasesOther}}</dd></div>
          {{if or .Confirmed.Agents .Confirmed.AgentsOther}}<div><dt>AI agents used today</dt><dd>{{demoJoin "agent" .Confirmed.Agents .Confirmed.AgentsOther}}</dd></div>{{end}}
          {{if .Confirmed.TeamSize}}<div><dt>Team size</dt><dd>{{demoLabel "team_size" .Confirmed.TeamSize}}</dd></div>{{end}}
          {{if .Confirmed.Notes}}<div><dt>Specific demo focus</dt><dd class="ent-notes-val">{{.Confirmed.Notes}}</dd></div>{{end}}
        </dl>

        <div class="row ent-actions">
          <a class="btn" href="{{.CalendarShortURL}}" target="_blank" rel="noopener noreferrer">Open calendar booking ↗</a>
          <a class="btn ghost" href="/demo">Submit another brief</a>
          <a class="btn ghost" href="/app">Start free in 23step</a>
        </div>
      </section>
      {{else}}
      {{if .Error}}
      <div class="ent-error" role="alert">{{.Error}}</div>
      {{end}}

      <form class="stack" method="POST" action="/demo" novalidate>
        <input type="hidden" name="form_token" value="{{.FormToken}}">
        <div class="demo-hp" aria-hidden="true">
          <label>Website <input type="text" name="website" value="" tabindex="-1" autocomplete="off"></label>
        </div>

        <section class="card ent-section">
          <div class="ent-section-head">
            <h2>1. Name &amp; company</h2>
            <p class="muted">Tell us who's joining so we can prepare a relevant walkthrough.</p>
          </div>
          <div class="ent-grid-3 demo-contact-grid">
            <label class="ent-field">
              <span class="ent-label">Full name <span class="ent-req" aria-hidden="true">*</span></span>
              <input type="text" name="contact_name" value="{{.Form.ContactName}}" placeholder="Jane Doe" autocomplete="name" required>
            </label>
            <label class="ent-field">
              <span class="ent-label">Work email <span class="ent-req" aria-hidden="true">*</span></span>
              <input type="email" name="work_email" value="{{.Form.WorkEmail}}" placeholder="jane@company.com" autocomplete="email" required>
            </label>
            <label class="ent-field">
              <span class="ent-label">Company</span>
              <input type="text" name="company_name" value="{{.Form.CompanyName}}" placeholder="Acme Corp" autocomplete="organization">
            </label>
          </div>
        </section>

        <section class="card ent-section">
          <div class="ent-section-head">
            <h2>2. What features are you interested in? <span class="ent-req" aria-hidden="true">*</span></h2>
            <p class="muted">Pick one or more areas you'd like us to cover live.</p>
          </div>
          <fieldset class="ent-fieldset demo-fieldset-flush">
            <legend class="sr-only">Features of interest</legend>
            <div class="ent-cap-grid">
              {{range .FeatureOptions}}
              <label class="ent-cap-card">
                <input type="checkbox" name="features" value="{{.Value}}"{{if .Selected}} checked{{end}}>
                <span class="ent-cap-body">
                  <strong>{{.Label}}</strong>
                  {{if .Description}}<span class="muted">{{.Description}}</span>{{end}}
                </span>
              </label>
              {{end}}
            </div>
          </fieldset>
          <label class="ent-field demo-other-field">
            <span class="ent-label">Other feature or workflow (optional)</span>
            <input type="text" name="features_other" value="{{.Form.FeaturesOther}}" placeholder="Anything else you want to see...">
          </label>
        </section>

        <section class="card ent-section">
          <div class="ent-section-head">
            <h2>3. Which AI agents do you use today?</h2>
            <p class="muted">Helps us demo the exact coding, browser, or OTLP agent integrations you run.</p>
          </div>
          <fieldset class="ent-fieldset demo-fieldset-flush">
            <legend class="sr-only">AI agents used today</legend>
            <div class="ent-pills">
              {{range .AgentOptions}}
              <label class="ent-pill">
                <input type="checkbox" name="agents" value="{{.Value}}"{{if .Selected}} checked{{end}}>
                <span>{{.Label}}</span>
              </label>
              {{end}}
            </div>
          </fieldset>
          <label class="ent-field demo-other-field">
            <span class="ent-label">Other agent or harness (optional)</span>
            <input type="text" name="agents_other" value="{{.Form.AgentsOther}}" placeholder="e.g. Aider, Devin, custom LangGraph runner...">
          </label>
        </section>

        <section class="card ent-section">
          <div class="ent-section-head">
            <h2>4. What would you like to use 23step for? <span class="ent-req" aria-hidden="true">*</span></h2>
            <p class="muted">Select the primary goals for your team.</p>
          </div>
          <fieldset class="ent-fieldset demo-fieldset-flush">
            <legend class="sr-only">Primary goals</legend>
            <div class="ent-cap-grid">
              {{range .UseCaseOptions}}
              <label class="ent-cap-card">
                <input type="checkbox" name="use_cases" value="{{.Value}}"{{if .Selected}} checked{{end}}>
                <span class="ent-cap-body">
                  <strong>{{.Label}}</strong>
                  {{if .Description}}<span class="muted">{{.Description}}</span>{{end}}
                </span>
              </label>
              {{end}}
            </div>
          </fieldset>
          <label class="ent-field demo-other-field">
            <span class="ent-label">Other use case (optional)</span>
            <input type="text" name="use_cases_other" value="{{.Form.UseCasesOther}}" placeholder="Tell us about your workflow...">
          </label>
        </section>

        <section class="card ent-section">
          <div class="ent-section-head">
            <h2>5. Team size &amp; demo focus</h2>
            <p class="muted">Optional context so we can tailor pricing, scale, and Q&amp;A.</p>
          </div>
          <label class="ent-field">
            <span class="ent-label">Team size</span>
            <select name="team_size">
              <option value="">Select team size (optional)</option>
              {{range .TeamSizeOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
            </select>
          </label>
          <label class="ent-field ent-notes-field">
            <span class="ent-label">Anything specific you'd like to see in the demo?</span>
            <textarea name="notes" rows="4" placeholder="Specific repos, CI/PR badges, LastLook/Aegis/Attest plugins, FinOps cost tracking, SSO, or compliance requirements...">{{.Form.Notes}}</textarea>
          </label>

          <div class="ent-submit-bar">
            <button type="submit">Save demo brief</button>
            <span class="muted ent-submit-hint">No account required · Or email <a href="mailto:support@23step.com">support@23step.com</a></span>
          </div>
        </section>
      </form>
      {{end}}
    </div>

    <aside id="demo-calendar" class="demo-col-calendar" aria-labelledby="demo-calendar-title">
      <section class="card demo-calendar-card">
        <div class="demo-calendar-head">
          <div>
            <p class="kicker">Direct scheduling</p>
            <h2 id="demo-calendar-title">Pick a time on our calendar</h2>
          </div>
          <a class="btn ghost btn-sm" href="{{.CalendarShortURL}}" target="_blank" rel="noopener noreferrer">Open in new tab ↗</a>
        </div>
        <p class="muted demo-calendar-sub">Book directly via Google Calendar — submit the questionnaire before or after booking so we arrive ready with a tailored walkthrough.</p>
        <div class="demo-calendar-frame-wrap">
          <iframe
            class="demo-calendar-iframe"
            src="{{.CalendarEmbedURL}}"
            title="Schedule a 23step demo"
            loading="lazy"
            referrerpolicy="no-referrer-when-downgrade"
          ></iframe>
        </div>
        <p class="muted demo-calendar-fallback">
          Calendar blocked by your network or browser?
          <a href="{{.CalendarShortURL}}" target="_blank" rel="noopener noreferrer">Open the booking page directly →</a>
        </p>
      </section>
    </aside>
  </div>
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
