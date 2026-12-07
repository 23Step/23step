package api

import (
	"context"
	"encoding/json"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

type enterpriseChoice struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

var (
	enterpriseSeatOptions = []enterpriseChoice{
		{Value: "10-25", Label: "10–25 seats"},
		{Value: "25-100", Label: "25–100 seats"},
		{Value: "100-500", Label: "100–500 seats"},
		{Value: "500+", Label: "500+ seats"},
		{Value: "unsure", Label: "Not sure yet"},
	}
	enterpriseVolumeOptions = []enterpriseChoice{
		{Value: "up_to_25k", Label: "Up to 25,000 runs / month"},
		{Value: "25k_100k", Label: "25,000–100,000 runs / month"},
		{Value: "100k_plus", Label: "100,000+ runs / month"},
		{Value: "unlimited", Label: "Unlimited / custom quote"},
	}
	enterpriseAgentOptions = []enterpriseChoice{
		{Value: "claude_code", Label: "Claude Code"},
		{Value: "cursor", Label: "Cursor"},
		{Value: "codex", Label: "Codex"},
		{Value: "antigravity", Label: "Antigravity"},
		{Value: "gemini_cli", Label: "Gemini CLI"},
		{Value: "windsurf", Label: "Windsurf"},
		{Value: "opencode", Label: "OpenCode"},
		{Value: "other", Label: "Other / internal agents"},
	}
	enterpriseCapabilityOptions = []enterpriseChoice{
		{
			Value:       "unlimited_credits",
			Label:       "Custom or unlimited runs & AI plugin credits",
			Description: "Scale past Team's 15,000 runs and 600 shared monthly AI credits across all 1st-party plugins.",
		},
		{
			Value:       "attest_governance",
			Label:       "Enterprise Governance Suite & Attest",
			Description: "Automated SOC 2 Type II, GDPR, and ISO 27001 compliance attestation reports on PRs and sessions.",
		},
		{
			Value:       "sso_rbac",
			Label:       "SSO & Org-wide RBAC",
			Description: "Okta, Microsoft Entra ID, or Google Workspace SSO with unlimited teams, squads, and access controls.",
		},
		{
			Value:       "custom_retention",
			Label:       "365+ day or keep-forever retention",
			Description: "Custom decoupled visual media and text retention windows plus compliance audit exports.",
		},
		{
			Value:       "security_review",
			Label:       "Security review, DPA & custom MSA",
			Description: "Vendor security questionnaire, SOC 2 documentation, data processing addendum, and legal terms.",
		},
		{
			Value:       "dedicated_support",
			Label:       "Custom seats, SLA & dedicated support",
			Description: "Custom seat counts, 15,000 org req/min MCP & API limits, onboarding help, and uptime SLA.",
		},
	}
	enterpriseRetentionOptions = []enterpriseChoice{
		{Value: "365_days", Label: "1 year (365 days)"},
		{Value: "2_3_years", Label: "2–3 years"},
		{Value: "forever", Label: "Keep forever / legal hold"},
		{Value: "custom_decoupled", Label: "Custom media vs. text retention"},
		{Value: "unsure", Label: "Not sure yet"},
	}
	enterpriseSSOOptions = []enterpriseChoice{
		{Value: "google_workspace", Label: "Google Workspace"},
		{Value: "okta", Label: "Okta"},
		{Value: "entra_id", Label: "Microsoft Entra ID"},
		{Value: "custom_saml", Label: "Custom SAML 2.0 / OIDC"},
		{Value: "none", Label: "Not needed right now"},
	}
	enterpriseDeploymentOptions = []enterpriseChoice{
		{Value: "cloud_standard", Label: "23step Cloud (managed multi-tenant)"},
		{Value: "cloud_residency", Label: "Dedicated cloud / US or EU data residency"},
		{Value: "private_vpc", Label: "Private cloud / VPC / self-hosted"},
		{Value: "unsure", Label: "Not sure yet"},
	}
	enterpriseTimelineOptions = []enterpriseChoice{
		{Value: "immediate", Label: "Immediate (this month)"},
		{Value: "this_quarter", Label: "This quarter (1–3 months)"},
		{Value: "3_6_months", Label: "3–6 months"},
		{Value: "exploring", Label: "Budgeting / exploring"},
	}
	enterpriseBillingOptions = []enterpriseChoice{
		{Value: "annual_invoice", Label: "Annual invoice / PO / wire (from $12K/yr)"},
		{Value: "annual_card", Label: "Annual credit card via Stripe"},
		{Value: "custom_quote", Label: "Need a custom quote first"},
	}
)

func enterpriseOptionList(kind string) []enterpriseChoice {
	switch kind {
	case "seats":
		return enterpriseSeatOptions
	case "volume":
		return enterpriseVolumeOptions
	case "agent":
		return enterpriseAgentOptions
	case "capability":
		return enterpriseCapabilityOptions
	case "retention":
		return enterpriseRetentionOptions
	case "sso":
		return enterpriseSSOOptions
	case "deployment":
		return enterpriseDeploymentOptions
	case "timeline":
		return enterpriseTimelineOptions
	case "billing":
		return enterpriseBillingOptions
	default:
		return nil
	}
}

func enterpriseValidOption(kind, val string) bool {
	val = strings.TrimSpace(val)
	if val == "" {
		return false
	}
	for _, opt := range enterpriseOptionList(kind) {
		if opt.Value == val {
			return true
		}
	}
	return false
}

func enterpriseFilterOptions(kind string, vals []string) []string {
	if len(vals) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range vals {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] || !enterpriseValidOption(kind, v) {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func enterpriseOptionLabel(kind, val string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return "—"
	}
	for _, opt := range enterpriseOptionList(kind) {
		if opt.Value == val {
			return opt.Label
		}
	}
	return val
}

func enterpriseOptionLabelsJoin(kind string, vals []string) string {
	if len(vals) == 0 {
		return "—"
	}
	labels := make([]string, 0, len(vals))
	for _, v := range vals {
		labels = append(labels, enterpriseOptionLabel(kind, v))
	}
	return strings.Join(labels, ", ")
}

type enterpriseFormValues struct {
	ContactName       string   `json:"contact_name"`
	WorkEmail         string   `json:"work_email"`
	CompanyName       string   `json:"company_name"`
	RoleTitle         string   `json:"role_title"`
	SeatsNeeded       string   `json:"seats_needed"`
	MonthlyVolume     string   `json:"monthly_volume"`
	CodingAgents      []string `json:"coding_agents"`
	Capabilities      []string `json:"capabilities"`
	RetentionNeeds    string   `json:"retention_needs"`
	SSOProvider       string   `json:"sso_provider"`
	DeploymentModel   string   `json:"deployment_model"`
	Timeline          string   `json:"timeline"`
	BillingPreference string   `json:"billing_preference"`
	Notes             string   `json:"notes"`
}

func (f enterpriseFormValues) hasAgent(v string) bool {
	for _, a := range f.CodingAgents {
		if a == v {
			return true
		}
	}
	return false
}

func (f enterpriseFormValues) hasCapability(v string) bool {
	for _, c := range f.Capabilities {
		if c == v {
			return true
		}
	}
	return false
}

type enterpriseWorkspaceContext struct {
	Org                 tenant.Org
	PlanName            string
	PlanID              string
	RunsLimitLabel      string
	AICreditsLabel      string
	SeatsLimitLabel     string
	Snapshot            tenant.EnterpriseWorkspaceSnapshot
	DisplayName         string
	Prefill             enterpriseFormValues
	DetectedAgentMatch  bool
	LatestInquiry       *tenant.EnterpriseInquiry
}

func matchHarnessToAgentOption(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(h, "claude"):
		return "claude_code"
	case strings.Contains(h, "cursor"):
		return "cursor"
	case strings.Contains(h, "codex"):
		return "codex"
	case strings.Contains(h, "antigravity"), h == "agy":
		return "antigravity"
	case strings.Contains(h, "gemini"):
		return "gemini_cli"
	case strings.Contains(h, "windsurf"):
		return "windsurf"
	case strings.Contains(h, "opencode"):
		return "opencode"
	default:
		return ""
	}
}

func (s *Server) buildEnterpriseContext(ctx context.Context, r *http.Request, p tenant.Principal) (enterpriseWorkspaceContext, error) {
	org, err := s.accounts.Org(ctx, p.OrgID)
	if err != nil {
		return enterpriseWorkspaceContext{}, err
	}
	plan := s.effectivePlan(org)
	now := time.Now().UTC()
	since := now.AddDate(0, 0, -31).Format(time.RFC3339)
	monthlyRuns, _ := s.accounts.CountRunsSince(ctx, org.ID, since)
	aiCreditsUsed := org.EffectiveAICreditsUsed(now)

	members, _ := s.accounts.ListOrgMembers(ctx, org.ID)
	enabledMembers := 0
	for _, m := range members {
		if m.Enabled {
			enabledMembers++
		}
	}
	if enabledMembers == 0 && len(members) > 0 {
		enabledMembers = len(members)
	}
	teams, _ := s.accounts.ListTeams(ctx, org.ID)
	identities, _ := s.accounts.ListOrgIdentities(ctx, org.ID)
	harnesses, _ := s.accounts.OrgRecentHarnesses(ctx, org.ID, 12)

	var activePlugins []string
	if subs, serr := s.accounts.ListOrgPluginSubscriptions(ctx, org.ID); serr == nil {
		for _, sub := range subs {
			if !sub.Active(now) {
				continue
			}
			spec, ok := s.plugins.Resolve(sub.PluginID)
			if ok && spec.IsBundle {
				continue
			}
			if ok && strings.TrimSpace(spec.Name) != "" {
				activePlugins = append(activePlugins, spec.Name)
			} else {
				activePlugins = append(activePlugins, sub.PluginID)
			}
		}
	}

	var idpProviders []string
	idpSeen := map[string]bool{}
	for _, id := range identities {
		if id.Provider != "" && !idpSeen[id.Provider] {
			idpSeen[id.Provider] = true
			idpProviders = append(idpProviders, id.Provider)
		}
	}

	runsLimitLabel := "unlimited"
	if plan.RunsPerMonth > 0 {
		runsLimitLabel = strconv.Itoa(plan.RunsPerMonth)
	}
	aiCreditsLabel := strconv.Itoa(aiCreditsUsed) + " / unlimited"
	if plan.AICreditsPerMonth > 0 {
		aiCreditsLabel = strconv.Itoa(aiCreditsUsed) + " / " + strconv.Itoa(plan.AICreditsPerMonth)
	}
	seatsLimitLabel := "custom"
	if plan.Seats > 0 {
		seatsLimitLabel = strconv.Itoa(plan.Seats)
	}

	retLabel := formatAdminRetention(org)
	snap := tenant.EnterpriseWorkspaceSnapshot{
		OrgID:             org.ID,
		OrgName:           org.Name,
		PrimaryDomain:     org.PrimaryDomain,
		OwnerEmail:        org.OwnerEmail,
		Plan:              plan.ID,
		PlanStatus:        org.PlanStatus,
		StripeCustomer:    org.StripeCustomer,
		MemberCount:       len(members),
		EnabledMembers:    enabledMembers,
		TeamCount:         len(teams),
		RunsLast31d:       monthlyRuns,
		AICreditsUsed:     aiCreditsUsed,
		AICreditsLimit:    plan.AICreditsPerMonth,
		RetentionLabel:    retLabel,
		ActivePlugins:     activePlugins,
		DetectedHarnesses: harnesses,
		IdentityProviders: idpProviders,
	}

	_, _, displayName, _ := s.sessionParts(r)
	workEmail := strings.TrimSpace(p.Email)
	if workEmail == "" {
		workEmail = strings.TrimSpace(org.OwnerEmail)
	}
	companyName := strings.TrimSpace(org.Name)
	if strings.Contains(companyName, "@") {
		if org.PrimaryDomain != "" {
			companyName = org.PrimaryDomain
		} else if at := strings.LastIndexByte(companyName, '@'); at > 0 && at < len(companyName)-1 {
			companyName = tenant.NormalizeCompanyDomain(companyName[at+1:])
		} else {
			companyName = ""
		}
	}

	seatsDefault := "10-25"
	switch {
	case enabledMembers > 500:
		seatsDefault = "500+"
	case enabledMembers > 100:
		seatsDefault = "100-500"
	case enabledMembers > 25:
		seatsDefault = "25-100"
	}

	volDefault := "up_to_25k"
	switch {
	case monthlyRuns >= 100000:
		volDefault = "100k_plus"
	case monthlyRuns >= 12000:
		volDefault = "25k_100k"
	}

	var matchedAgents []string
	agentSeen := map[string]bool{}
	for _, h := range harnesses {
		if code := matchHarnessToAgentOption(h); code != "" && !agentSeen[code] {
			agentSeen[code] = true
			matchedAgents = append(matchedAgents, code)
		}
	}

	ssoDefault := "none"
	switch {
	case idpSeen[tenant.ProviderOktaOrg]:
		ssoDefault = "okta"
	case idpSeen[tenant.ProviderMicrosoftTID]:
		ssoDefault = "entra_id"
	case idpSeen[tenant.ProviderGoogleHD]:
		ssoDefault = "google_workspace"
	case org.PrimaryDomain != "":
		ssoDefault = "google_workspace"
	}

	retentionDefault := "365_days"
	if org.RetentionDays == nil && org.RetentionConfirmed {
		retentionDefault = "forever"
	}

	var capDefaults []string
	addCap := func(v string) {
		for _, cur := range capDefaults {
			if cur == v {
				return
			}
		}
		capDefaults = append(capDefaults, v)
	}
	if (plan.AICreditsPerMonth > 0 && aiCreditsUsed >= plan.AICreditsPerMonth) ||
		(plan.RunsPerMonth > 0 && monthlyRuns*100 >= plan.RunsPerMonth*80) {
		addCap("unlimited_credits")
	}
	if plan.Seats > 0 && enabledMembers >= plan.Seats {
		addCap("dedicated_support")
	}
	if org.PrimaryDomain != "" || len(idpProviders) > 0 {
		addCap("sso_rbac")
	}
	if qFrom := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("from"))); qFrom == "attest" || qFrom == "governance" {
		addCap("attest_governance")
	}

	prefill := enterpriseFormValues{
		ContactName:       strings.TrimSpace(displayName),
		WorkEmail:         workEmail,
		CompanyName:       companyName,
		SeatsNeeded:       seatsDefault,
		MonthlyVolume:     volDefault,
		CodingAgents:      matchedAgents,
		Capabilities:      capDefaults,
		RetentionNeeds:    retentionDefault,
		SSOProvider:       ssoDefault,
		DeploymentModel:   "cloud_standard",
		Timeline:          "this_quarter",
		BillingPreference: "annual_invoice",
	}

	var latestPtr *tenant.EnterpriseInquiry
	if latest, found, lerr := s.accounts.LatestEnterpriseInquiry(ctx, org.ID); lerr == nil && found {
		cp := latest
		latestPtr = &cp
		if latest.ContactName != "" {
			prefill.ContactName = latest.ContactName
		}
		if latest.WorkEmail != "" {
			prefill.WorkEmail = latest.WorkEmail
		}
		if latest.CompanyName != "" {
			prefill.CompanyName = latest.CompanyName
		}
		if latest.RoleTitle != "" {
			prefill.RoleTitle = latest.RoleTitle
		}
		if enterpriseValidOption("seats", latest.SeatsNeeded) {
			prefill.SeatsNeeded = latest.SeatsNeeded
		}
		if enterpriseValidOption("volume", latest.MonthlyVolume) {
			prefill.MonthlyVolume = latest.MonthlyVolume
		}
		if len(latest.CodingAgents) > 0 {
			prefill.CodingAgents = enterpriseFilterOptions("agent", latest.CodingAgents)
		}
		if len(latest.Capabilities) > 0 {
			prefill.Capabilities = enterpriseFilterOptions("capability", latest.Capabilities)
		}
		if enterpriseValidOption("retention", latest.RetentionNeeds) {
			prefill.RetentionNeeds = latest.RetentionNeeds
		}
		if enterpriseValidOption("sso", latest.SSOProvider) {
			prefill.SSOProvider = latest.SSOProvider
		}
		if enterpriseValidOption("deployment", latest.DeploymentModel) {
			prefill.DeploymentModel = latest.DeploymentModel
		}
		if enterpriseValidOption("timeline", latest.Timeline) {
			prefill.Timeline = latest.Timeline
		}
		if enterpriseValidOption("billing", latest.BillingPreference) {
			prefill.BillingPreference = latest.BillingPreference
		}
		prefill.Notes = latest.Notes
	}

	return enterpriseWorkspaceContext{
		Org:                org,
		PlanName:           plan.Name,
		PlanID:             plan.ID,
		RunsLimitLabel:     runsLimitLabel,
		AICreditsLabel:     aiCreditsLabel,
		SeatsLimitLabel:    seatsLimitLabel,
		Snapshot:           snap,
		DisplayName:        strings.TrimSpace(displayName),
		Prefill:            prefill,
		DetectedAgentMatch: len(matchedAgents) > 0,
		LatestInquiry:      latestPtr,
	}, nil
}

func (s *Server) billingEnterpriseAuth(w http.ResponseWriter, r *http.Request) (tenant.Principal, bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.Principal{}, false
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, "/app/billing/enterprise")) {
				return tenant.Principal{}, false
			}
			if !wantsJSON(r) {
				s.writeGate(w, r, http.StatusUnauthorized, "Sign in to request an Enterprise plan")
				return tenant.Principal{}, false
			}
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.Principal{}, false
	}
	if !p.CanMintTokens() {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !wantsJSON(r) {
			s.writeGate(w, r, http.StatusForbidden, s.humanSignInRequired("submit an Enterprise request"))
			return tenant.Principal{}, false
		}
		writeErr(w, http.StatusForbidden, "a signed-in session is required for billing")
		return tenant.Principal{}, false
	}
	return p, true
}

func (s *Server) billingEnterprisePage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.billingEnterpriseAuth(w, r)
	if !ok {
		return
	}
	wctx, err := s.buildEnterpriseContext(r.Context(), r, p)
	if err != nil {
		s.fail(w, err)
		return
	}
	csrf := s.csrfToken(p.Email)
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"csrf":           csrf,
			"prefill":        wctx.Prefill,
			"snapshot":       wctx.Snapshot,
			"latest_inquiry": wctx.LatestInquiry,
		})
		return
	}

	var confirmed *tenant.EnterpriseInquiry
	if sentID := strings.TrimSpace(r.URL.Query().Get("sent")); sentID != "" {
		if inq, ierr := s.accounts.GetEnterpriseInquiry(r.Context(), p.OrgID, sentID); ierr == nil {
			cp := inq
			confirmed = &cp
		}
	}

	s.renderBillingEnterprise(w, r, p, wctx, wctx.Prefill, confirmed, "", http.StatusOK)
}

func (s *Server) billingEnterpriseSubmit(w http.ResponseWriter, r *http.Request) {
	p, ok := s.billingEnterpriseAuth(w, r)
	if !ok {
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request is not allowed")
		return
	}
	jsonClient := wantsJSON(r) || strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json")

	var form enterpriseFormValues
	var csrf string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			CSRF              string   `json:"csrf"`
			ContactName       string   `json:"contact_name"`
			WorkEmail         string   `json:"work_email"`
			CompanyName       string   `json:"company_name"`
			RoleTitle         string   `json:"role_title"`
			SeatsNeeded       string   `json:"seats_needed"`
			MonthlyVolume     string   `json:"monthly_volume"`
			CodingAgents      []string `json:"coding_agents"`
			Capabilities      []string `json:"capabilities"`
			RetentionNeeds    string   `json:"retention_needs"`
			SSOProvider       string   `json:"sso_provider"`
			DeploymentModel   string   `json:"deployment_model"`
			Timeline          string   `json:"timeline"`
			BillingPreference string   `json:"billing_preference"`
			Notes             string   `json:"notes"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid request payload")
			return
		}
		csrf = strings.TrimSpace(body.CSRF)
		if csrf == "" {
			csrf = strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		}
		form = enterpriseFormValues{
			ContactName:       strings.TrimSpace(body.ContactName),
			WorkEmail:         strings.TrimSpace(body.WorkEmail),
			CompanyName:       strings.TrimSpace(body.CompanyName),
			RoleTitle:         strings.TrimSpace(body.RoleTitle),
			SeatsNeeded:       strings.TrimSpace(body.SeatsNeeded),
			MonthlyVolume:     strings.TrimSpace(body.MonthlyVolume),
			CodingAgents:      body.CodingAgents,
			Capabilities:      body.Capabilities,
			RetentionNeeds:    strings.TrimSpace(body.RetentionNeeds),
			SSOProvider:       strings.TrimSpace(body.SSOProvider),
			DeploymentModel:   strings.TrimSpace(body.DeploymentModel),
			Timeline:          strings.TrimSpace(body.Timeline),
			BillingPreference: strings.TrimSpace(body.BillingPreference),
			Notes:             strings.TrimSpace(body.Notes),
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		if err := r.ParseForm(); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid form submission")
			return
		}
		csrf = strings.TrimSpace(r.FormValue("csrf"))
		form = enterpriseFormValues{
			ContactName:       strings.TrimSpace(r.FormValue("contact_name")),
			WorkEmail:         strings.TrimSpace(r.FormValue("work_email")),
			CompanyName:       strings.TrimSpace(r.FormValue("company_name")),
			RoleTitle:         strings.TrimSpace(r.FormValue("role_title")),
			SeatsNeeded:       strings.TrimSpace(r.FormValue("seats_needed")),
			MonthlyVolume:     strings.TrimSpace(r.FormValue("monthly_volume")),
			CodingAgents:      r.Form["coding_agents"],
			Capabilities:      r.Form["capabilities"],
			RetentionNeeds:    strings.TrimSpace(r.FormValue("retention_needs")),
			SSOProvider:       strings.TrimSpace(r.FormValue("sso_provider")),
			DeploymentModel:   strings.TrimSpace(r.FormValue("deployment_model")),
			Timeline:          strings.TrimSpace(r.FormValue("timeline")),
			BillingPreference: strings.TrimSpace(r.FormValue("billing_preference")),
			Notes:             strings.TrimSpace(r.FormValue("notes")),
		}
	}

	if !s.csrfOK(p.Email, csrf) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}

	wctx, err := s.buildEnterpriseContext(r.Context(), r, p)
	if err != nil {
		s.fail(w, err)
		return
	}

	form.CodingAgents = enterpriseFilterOptions("agent", form.CodingAgents)
	form.Capabilities = enterpriseFilterOptions("capability", form.Capabilities)
	if form.MonthlyVolume != "" && !enterpriseValidOption("volume", form.MonthlyVolume) {
		form.MonthlyVolume = ""
	}
	if form.RetentionNeeds != "" && !enterpriseValidOption("retention", form.RetentionNeeds) {
		form.RetentionNeeds = ""
	}
	if form.SSOProvider != "" && !enterpriseValidOption("sso", form.SSOProvider) {
		form.SSOProvider = ""
	}
	if form.DeploymentModel != "" && !enterpriseValidOption("deployment", form.DeploymentModel) {
		form.DeploymentModel = ""
	}
	if form.BillingPreference != "" && !enterpriseValidOption("billing", form.BillingPreference) {
		form.BillingPreference = ""
	}

	failValidation := func(msg string) {
		if jsonClient {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		s.renderBillingEnterprise(w, r, p, wctx, form, nil, msg, http.StatusBadRequest)
	}

	if !enterpriseValidOption("seats", form.SeatsNeeded) {
		failValidation("Please choose how many seats your team needs.")
		return
	}
	if !enterpriseValidOption("timeline", form.Timeline) {
		failValidation("Please select a target timeline.")
		return
	}

	created, err := s.accounts.CreateEnterpriseInquiry(r.Context(), p, tenant.EnterpriseInquiry{
		OrgName:           wctx.Org.Name,
		ContactName:       form.ContactName,
		WorkEmail:         form.WorkEmail,
		CompanyName:       form.CompanyName,
		RoleTitle:         form.RoleTitle,
		SeatsNeeded:       form.SeatsNeeded,
		MonthlyVolume:     form.MonthlyVolume,
		CodingAgents:      form.CodingAgents,
		Capabilities:      form.Capabilities,
		RetentionNeeds:    form.RetentionNeeds,
		SSOProvider:       form.SSOProvider,
		DeploymentModel:   form.DeploymentModel,
		Timeline:          form.Timeline,
		BillingPreference: form.BillingPreference,
		Notes:             form.Notes,
		Snapshot:          wctx.Snapshot,
	})
	if err != nil {
		failValidation(err.Error())
		return
	}

	log.Printf("enterprise inquiry submitted id=%s org=%s email=%s seats=%s timeline=%s",
		created.ID, created.OrgID, created.WorkEmail, created.SeatsNeeded, created.Timeline)

	if jsonClient {
		writeJSON(w, http.StatusCreated, map[string]any{
			"ok":      true,
			"inquiry": created,
		})
		return
	}
	http.Redirect(w, r, "/app/billing/enterprise?sent="+url.QueryEscape(created.ID), http.StatusSeeOther)
}

func (s *Server) renderBillingEnterprise(
	w http.ResponseWriter,
	r *http.Request,
	p tenant.Principal,
	wctx enterpriseWorkspaceContext,
	form enterpriseFormValues,
	confirmed *tenant.EnterpriseInquiry,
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
		opts := enterpriseOptionList(kind)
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

	mailtoSubject := "Enterprise Plan Inquiry (" + wctx.Org.Name + ")"
	if confirmed != nil {
		mailtoSubject = "Enterprise Plan Inquiry " + confirmed.ID + " (" + confirmed.CompanyName + ")"
	}
	mailtoHref := "mailto:konradjanica@23step.com?subject=" + url.QueryEscape(mailtoSubject)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	w.WriteHeader(status)
	if err := billingEnterpriseTmpl.Execute(w, map[string]any{
		"Header":             s.pageHeader(r, "billing"),
		"CSRF":               s.csrfToken(p.Email),
		"Org":                wctx.Org,
		"PlanName":           wctx.PlanName,
		"RunsLimitLabel":     wctx.RunsLimitLabel,
		"AICreditsLabel":     wctx.AICreditsLabel,
		"SeatsLimitLabel":    wctx.SeatsLimitLabel,
		"Snapshot":           wctx.Snapshot,
		"Form":               form,
		"DetectedAgentMatch": wctx.DetectedAgentMatch,
		"LatestInquiry":      wctx.LatestInquiry,
		"Confirmed":          confirmed,
		"Error":              errMsg,
		"MailtoHref":         mailtoHref,
		"SeatOptions":        buildChoices("seats", func(v string) bool { return form.SeatsNeeded == v }),
		"VolumeOptions":      buildChoices("volume", func(v string) bool { return form.MonthlyVolume == v }),
		"AgentOptions":       buildChoices("agent", form.hasAgent),
		"CapabilityOptions":  buildChoices("capability", form.hasCapability),
		"RetentionOptions":   buildChoices("retention", func(v string) bool { return form.RetentionNeeds == v }),
		"SSOOptions":         buildChoices("sso", func(v string) bool { return form.SSOProvider == v }),
		"DeploymentOptions":  buildChoices("deployment", func(v string) bool { return form.DeploymentModel == v }),
		"TimelineOptions":    buildChoices("timeline", func(v string) bool { return form.Timeline == v }),
		"BillingOptions":     buildChoices("billing", func(v string) bool { return form.BillingPreference == v }),
	}); err != nil {
		log.Printf("billing enterprise page: %v", err)
	}
}

var billingEnterpriseTmpl = template.Must(template.New("billing_enterprise").Funcs(template.FuncMap{
	"entLabel":    enterpriseOptionLabel,
	"entJoin":     enterpriseOptionLabelsJoin,
	"joinStrings": strings.Join,
}).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Enterprise Plan · Billing · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap stack">
  <section class="card">
    <div class="steps-toolbar-top">
      <div>
        <p class="kicker">Enterprise · From $12K / year</p>
        <h1>Talk to us about Enterprise</h1>
        <p class="muted ent-lede">Custom or unlimited runs &amp; AI plugin credits, 365+ day or keep-forever retention, SSO, and the Enterprise Governance Suite including Attest (SOC 2 Type II, GDPR, ISO 27001).</p>
      </div>
      <div class="row">
        <a class="btn ghost btn-sm" href="/app/billing">← Back to Billing</a>
      </div>
    </div>

    <div class="ent-snapshot" aria-label="Prefilled workspace context">
      <div class="ent-snapshot-head">
        <strong>Prefilled from your workspace</strong>
        <span class="muted">Attached automatically so you don't have to look up org IDs or usage numbers.</span>
      </div>
      <div class="ent-snapshot-grid">
        <div class="billing-stat">
          <span class="billing-stat-label">Organization</span>
          <strong class="billing-stat-val">{{.Snapshot.OrgName}}</strong>
          <span class="ent-stat-sub" title="{{.Snapshot.OrgID}}{{if .Snapshot.PrimaryDomain}} · @{{.Snapshot.PrimaryDomain}}{{end}}">{{if .Snapshot.PrimaryDomain}}@{{.Snapshot.PrimaryDomain}} · {{end}}{{.Snapshot.OrgID}}</span>
        </div>
        <div class="billing-stat">
          <span class="billing-stat-label">Current plan</span>
          <strong class="billing-stat-val">{{.PlanName}}</strong>
          <span class="ent-stat-sub">Status: {{.Snapshot.PlanStatus}}</span>
        </div>
        <div class="billing-stat">
          <span class="billing-stat-label">Active members</span>
          <strong class="billing-stat-val">{{.Snapshot.EnabledMembers}} {{if eq .Snapshot.EnabledMembers 1}}seat{{else}}seats{{end}}</strong>
          <span class="ent-stat-sub">Plan limit: {{.SeatsLimitLabel}} · {{.Snapshot.TeamCount}} {{if eq .Snapshot.TeamCount 1}}team{{else}}teams{{end}}</span>
        </div>
        <div class="billing-stat">
          <span class="billing-stat-label">Runs (last 31d)</span>
          <strong class="billing-stat-val">{{.Snapshot.RunsLast31d}} / {{.RunsLimitLabel}}</strong>
          <span class="ent-stat-sub">Retention: {{.Snapshot.RetentionLabel}}</span>
        </div>
        <div class="billing-stat">
          <span class="billing-stat-label">AI credits (month)</span>
          <strong class="billing-stat-val">{{.AICreditsLabel}}</strong>
          <span class="ent-stat-sub">{{if .Snapshot.ActivePlugins}}{{len .Snapshot.ActivePlugins}} active plugins{{else}}No plugins enabled yet{{end}}</span>
        </div>
      </div>
    </div>
  </section>

  {{if .Confirmed}}
  <section class="card ent-confirm" role="status">
    <p class="kicker">Request received · {{.Confirmed.ID}}</p>
    <h2>Thanks, {{.Confirmed.ContactName}} — we have your Enterprise request</h2>
    <p class="muted">We've attached your workspace snapshot for <strong>{{.Confirmed.CompanyName}}</strong> and will follow up at <strong>{{.Confirmed.WorkEmail}}</strong> within 1 business day with tailored pricing and next steps.</p>

    <dl class="ent-summary-list">
      <div><dt>Reference</dt><dd><code>{{.Confirmed.ID}}</code></dd></div>
      <div><dt>Contact</dt><dd>{{.Confirmed.ContactName}}{{if .Confirmed.RoleTitle}} ({{.Confirmed.RoleTitle}}){{end}} · {{.Confirmed.WorkEmail}}</dd></div>
      <div><dt>Company / Org</dt><dd>{{.Confirmed.CompanyName}} (<code>{{.Confirmed.OrgID}}</code>)</dd></div>
      <div><dt>Target scale</dt><dd>{{entLabel "seats" .Confirmed.SeatsNeeded}}{{if .Confirmed.MonthlyVolume}} · {{entLabel "volume" .Confirmed.MonthlyVolume}}{{end}}</dd></div>
      {{if .Confirmed.CodingAgents}}<div><dt>AI coding agents</dt><dd>{{entJoin "agent" .Confirmed.CodingAgents}}</dd></div>{{end}}
      {{if .Confirmed.Capabilities}}<div><dt>Priorities</dt><dd>{{entJoin "capability" .Confirmed.Capabilities}}</dd></div>{{end}}
      <div><dt>Retention &amp; SSO</dt><dd>{{entLabel "retention" .Confirmed.RetentionNeeds}} · SSO: {{entLabel "sso" .Confirmed.SSOProvider}} · {{entLabel "deployment" .Confirmed.DeploymentModel}}</dd></div>
      <div><dt>Timeline &amp; billing</dt><dd>{{entLabel "timeline" .Confirmed.Timeline}}{{if .Confirmed.BillingPreference}} · {{entLabel "billing" .Confirmed.BillingPreference}}{{end}}</dd></div>
      {{if .Confirmed.Notes}}<div><dt>Notes</dt><dd class="ent-notes-val">{{.Confirmed.Notes}}</dd></div>{{end}}
    </dl>

    <div class="row ent-actions">
      <a class="btn" href="https://calendar.app.google/EmRyQ1DhBgRn4T66A" target="_blank" rel="noopener noreferrer">Book a call ↗</a>
      <a class="btn ghost" href="/app/billing">Return to Billing</a>
      <a class="btn ghost" href="/app/billing/enterprise">Submit an updated request</a>
      <a class="btn ghost" href="{{.MailtoHref}}">Email us directly</a>
    </div>
  </section>
  {{else}}
  {{if .LatestInquiry}}
  <section class="card ent-prev-banner" role="status">
    <div>
      <strong>Previous Enterprise request on file</strong>
      <span class="muted">Reference <code>{{.LatestInquiry.ID}}</code> · Status: <span class="badge">{{.LatestInquiry.Status}}</span> · Submitted {{.LatestInquiry.CreatedAt}}. Your answers are prefilled below if you'd like to send an update.</span>
    </div>
    <a class="btn ghost btn-sm" href="/app/billing/enterprise?sent={{.LatestInquiry.ID}}">View confirmation</a>
  </section>
  {{end}}

  {{if .Error}}
  <div class="ent-error" role="alert">{{.Error}}</div>
  {{end}}

  <form class="stack" method="POST" action="/app/billing/enterprise">
    <input type="hidden" name="csrf" value="{{.CSRF}}">

    <section class="card ent-section">
      <div class="ent-section-head">
        <h2>1. Contact &amp; organization</h2>
        <p class="muted">Prefilled from your signed-in account. Edit any field if a colleague or procurement contact should join the thread.</p>
      </div>
      <div class="ent-grid-2">
        <label class="ent-field">
          <span class="ent-label">Full name <span class="ent-req" aria-hidden="true">*</span></span>
          <input type="text" name="contact_name" value="{{.Form.ContactName}}" placeholder="Jane Doe" autocomplete="name" required>
        </label>
        <label class="ent-field">
          <span class="ent-label">Work email <span class="ent-req" aria-hidden="true">*</span></span>
          <input type="email" name="work_email" value="{{.Form.WorkEmail}}" placeholder="jane@company.com" autocomplete="email" required>
        </label>
        <label class="ent-field">
          <span class="ent-label">Company or organization <span class="ent-req" aria-hidden="true">*</span></span>
          <input type="text" name="company_name" value="{{.Form.CompanyName}}" placeholder="Acme Corp" autocomplete="organization" required>
        </label>
        <label class="ent-field">
          <span class="ent-label">Role / title</span>
          <input type="text" name="role_title" value="{{.Form.RoleTitle}}" placeholder="VP of Engineering, Staff Engineer, Security Lead..." autocomplete="organization-title">
        </label>
      </div>
    </section>

    <section class="card ent-section">
      <div class="ent-section-head">
        <h2>2. Team scale &amp; AI coding stack</h2>
        <p class="muted">Helps us size seats, pooled monthly runs, shared AI plugin credits, and MCP/API throughput.</p>
      </div>
      <div class="ent-grid-2">
        <label class="ent-field">
          <span class="ent-label">Target seats / engineers <span class="ent-req" aria-hidden="true">*</span></span>
          <select name="seats_needed" required>
            {{range .SeatOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
          </select>
        </label>
        <label class="ent-field">
          <span class="ent-label">Estimated monthly runs</span>
          <select name="monthly_volume">
            {{range .VolumeOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
          </select>
        </label>
      </div>
      <fieldset class="ent-fieldset">
        <legend class="ent-label">AI coding agents &amp; IDEs your team uses {{if .DetectedAgentMatch}}<span class="badge ent-prefill-tag">Detected from your runs</span>{{end}}</legend>
        <div class="ent-pills">
          {{range .AgentOptions}}
          <label class="ent-pill">
            <input type="checkbox" name="coding_agents" value="{{.Value}}"{{if .Selected}} checked{{end}}>
            <span>{{.Label}}</span>
          </label>
          {{end}}
        </div>
      </fieldset>
    </section>

    <section class="card ent-section">
      <div class="ent-section-head">
        <h2>3. Governance, retention &amp; security</h2>
        <p class="muted">Select the Enterprise capabilities, retention rules, identity provider, and deployment model you need.</p>
      </div>

      <fieldset class="ent-fieldset">
        <legend class="ent-label">Enterprise capabilities needed</legend>
        <div class="ent-cap-grid">
          {{range .CapabilityOptions}}
          <label class="ent-cap-card">
            <input type="checkbox" name="capabilities" value="{{.Value}}"{{if .Selected}} checked{{end}}>
            <span class="ent-cap-body">
              <strong>{{.Label}}</strong>
              <span class="muted">{{.Description}}</span>
            </span>
          </label>
          {{end}}
        </div>
      </fieldset>

      <div class="ent-grid-3">
        <label class="ent-field">
          <span class="ent-label">Data retention requirement</span>
          <select name="retention_needs">
            {{range .RetentionOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
          </select>
        </label>
        <label class="ent-field">
          <span class="ent-label">Identity provider / SSO</span>
          <select name="sso_provider">
            {{range .SSOOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
          </select>
        </label>
        <label class="ent-field">
          <span class="ent-label">Deployment &amp; residency</span>
          <select name="deployment_model">
            {{range .DeploymentOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
          </select>
        </label>
      </div>
    </section>

    <section class="card ent-section">
      <div class="ent-section-head">
        <h2>4. Timeline, billing &amp; context</h2>
        <p class="muted">Enterprise plans start at $12K/year with annual invoicing or Stripe billing.</p>
      </div>
      <div class="ent-grid-2">
        <label class="ent-field">
          <span class="ent-label">Target timeline <span class="ent-req" aria-hidden="true">*</span></span>
          <select name="timeline" required>
            {{range .TimelineOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
          </select>
        </label>
        <label class="ent-field">
          <span class="ent-label">Preferred billing &amp; procurement</span>
          <select name="billing_preference">
            {{range .BillingOptions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
          </select>
        </label>
      </div>
      <label class="ent-field ent-notes-field">
        <span class="ent-label">Anything else we should know?</span>
        <textarea name="notes" rows="4" placeholder="Compliance frameworks (SOC 2, GDPR, ISO 27001), security questionnaire deadlines, custom MCP/API quotas, or plugins like Attest, Aegis, and LastLook you want to roll out...">{{.Form.Notes}}</textarea>
      </label>

      <div class="ent-submit-bar">
        <div class="row">
          <button type="submit">Submit Enterprise request</button>
          <a class="btn ghost" href="/app/billing">Cancel</a>
        </div>
        <span class="muted ent-submit-hint">We typically respond within 1 business day · Or email <a href="{{.MailtoHref}}">konradjanica@23step.com</a></span>
      </div>
    </section>
  </form>
  {{end}}
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
