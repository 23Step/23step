package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	perspectiveCookie   = "step23_perspective"
	perspectiveLifetime = 2 * time.Hour
)

// is23StepAdminDomain grants automatic platform admin access to verified @23step.com
// and @*.23step.com Google accounts.
func is23StepAdminDomain(email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return false
	}
	domain := email[at+1:]
	return domain == "23step.com" || strings.HasSuffix(domain, ".23step.com")
}

func (s *Server) isAdminEmail(email string) bool {
	if is23StepAdminDomain(email) {
		return true
	}
	return s.adminAllow.allows(email)
}

func isAdminRoute(p string) bool {
	return p == "/app/admin" || strings.HasPrefix(p, "/app/admin/")
}

func signPerspective(key []byte, adminEmail, targetEmail, targetOrg string, exp time.Time) string {
	adminEmail = strings.ToLower(strings.TrimSpace(adminEmail))
	targetEmail = strings.ToLower(strings.TrimSpace(targetEmail))
	targetOrg = strings.TrimSpace(targetOrg)
	payload := "perspective\n" + adminEmail + "\n" + targetEmail + "\n" + targetOrg + "\n" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func openPerspective(key []byte, raw, expectedAdmin string, now time.Time) (targetEmail, targetOrg string, ok bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return "", "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return "", "", false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) != 5 || fields[0] != "perspective" {
		return "", "", false
	}
	if !strings.EqualFold(fields[1], strings.TrimSpace(expectedAdmin)) {
		return "", "", false
	}
	targetEmail = strings.ToLower(strings.TrimSpace(fields[2]))
	targetOrg = strings.TrimSpace(fields[3])
	if !strings.Contains(targetEmail, "@") {
		return "", "", false
	}
	exp, err := strconv.ParseInt(fields[4], 10, 64)
	if err != nil || now.Unix() > exp {
		return "", "", false
	}
	return targetEmail, targetOrg, true
}

func (s *Server) setPerspectiveCookie(w http.ResponseWriter, r *http.Request, adminEmail, targetEmail, targetOrg string) {
	exp := time.Now().Add(perspectiveLifetime)
	http.SetCookie(w, &http.Cookie{
		Name:     perspectiveCookie,
		Value:    signPerspective(s.sessionKey(), adminEmail, targetEmail, targetOrg, exp),
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearPerspectiveCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     perspectiveCookie,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// perspectiveStatus reports whether the signed-in @23step admin has an active perspective cookie,
// regardless of which route is currently being rendered.
func (s *Server) perspectiveStatus(r *http.Request) (targetEmail, targetOrg string, ok bool) {
	realEmail, _, _, realOK := s.realSessionParts(r)
	if !realOK || !s.isAdminEmail(realEmail) {
		return "", "", false
	}
	c, err := r.Cookie(perspectiveCookie)
	if err != nil || c.Value == "" {
		return "", "", false
	}
	return openPerspective(s.sessionKey(), c.Value, realEmail, time.Now())
}

// activePerspective applies user impersonation on regular app routes, never on /app/admin or Bearer API calls.
func (s *Server) activePerspective(r *http.Request) (targetEmail, targetOrg string, ok bool) {
	if r.Header.Get("Authorization") != "" || isAdminRoute(r.URL.Path) {
		return "", "", false
	}
	return s.perspectiveStatus(r)
}

func (s *Server) perspectiveBannerHTML(ctx context.Context, adminEmail, targetEmail, targetOrg string) string {
	orgLabel := targetOrg
	if s.accounts != nil {
		if targetOrg == "" {
			if p, err := s.accounts.PrincipalForPerspective(ctx, targetEmail, ""); err == nil {
				targetOrg = p.OrgID
			}
		}
		if targetOrg != "" {
			if o, err := s.accounts.Org(ctx, targetOrg); err == nil {
				orgLabel = o.Name + " (" + o.ID + " · " + o.Plan + ")"
			} else {
				orgLabel = targetOrg
			}
		}
	}
	orgBit := ""
	if orgLabel != "" {
		orgBit = ` · Org: <strong>` + html.EscapeString(orgLabel) + `</strong>`
	}
	verBit := ` · Version: <code>` + html.EscapeString(s.displayVersion()) + `</code>`
	if s.accounts != nil {
		if vInfo, err := s.accounts.MemberAppVersion(ctx, targetEmail, targetOrg); err == nil && vInfo.Version != "" {
			if strings.EqualFold(vInfo.Version, s.displayVersion()) {
				verBit = ` · Version: <code>` + html.EscapeString(vInfo.Version) + `</code>`
			} else {
				verBit = ` · Version: <code>` + html.EscapeString(s.displayVersion()) + `</code> <span class="muted">(user last seen on ` + html.EscapeString(vInfo.Version) + `)</span>`
			}
		}
	}
	csrf := s.csrfToken(adminEmail)
	return `<div class="perspective-banner" role="region" aria-label="Admin perspective mode">` +
		`<div><span class="perspective-tag">Perspective</span> Viewing as <strong>` + html.EscapeString(targetEmail) + `</strong>` + orgBit + verBit +
		` <span class="muted">(signed in as ` + html.EscapeString(adminEmail) + `)</span></div>` +
		`<div class="row">` +
		`<a class="btn ghost btn-xs" href="/app/admin">Admin dashboard</a>` +
		`<form method="POST" action="/app/admin/perspective/stop">` +
		`<input type="hidden" name="csrf" value="` + html.EscapeString(csrf) + `">` +
		`<button class="btn-xs" type="submit">Exit perspective</button>` +
		`</form></div></div>`
}

func (s *Server) requireAdminSession(w http.ResponseWriter, r *http.Request) (string, bool) {
	realEmail, _, _, ok := s.realSessionParts(r)
	if !ok || realEmail == "" {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if s.beginBrowserLogin(w, r, "/app/admin") {
				return "", false
			}
			if !wantsJSON(r) {
				s.writeGate(w, r, http.StatusUnauthorized, "Sign in with a @23step account to open Admin")
				return "", false
			}
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return "", false
	}
	if !s.isAdminEmail(realEmail) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !wantsJSON(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", appPageCSP())
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<!DOCTYPE html><html lang="en"><head>`+smartlookSnippet+`<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">`+faviconLinks+`<title>Forbidden · 23step</title>`+appHeadLinks+`</head><body>`+string(s.pageHeader(r, ""))+`<main class="wrap"><section class="card"><h1>Admin access required</h1><p class="muted">Only verified <code>@23step.com</code> accounts can access the platform admin dashboard.</p><p class="row"><a class="btn ghost" href="/app/dashboard">Back to dashboard</a></p></section></main></body></html>`)
			return "", false
		}
		writeErr(w, http.StatusForbidden, "admin access requires a @23step account")
		return "", false
	}
	return realEmail, true
}

func (s *Server) adminStopPerspective(w http.ResponseWriter, r *http.Request) {
	adminEmail, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	var csrf string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			CSRF string `json:"csrf"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body)
		csrf = body.CSRF
	} else if err := r.ParseForm(); err == nil {
		csrf = r.FormValue("csrf")
	}
	if !s.csrfOK(adminEmail, csrf) && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	s.clearPerspectiveCookie(w, r)
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	http.Redirect(w, r, "/app/admin", http.StatusSeeOther)
}

func (s *Server) adminGetObject(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	objStore, ok := s.store.(adminObjectStore)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "object browser is unavailable for this store")
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	body, ct, err := objStore.ReadObject(r.Context(), key, 8<<20)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Serve safe inline types (JSON, plain text, PNG/JPEG/WebP); force download for anything else.
	safeCT := strings.ToLower(strings.Split(ct, ";")[0])
	switch safeCT {
	case "application/json", "text/plain", "image/png", "image/jpeg", "image/webp":
		w.Header().Set("Content-Type", ct)
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment")
	}
	_, _ = w.Write(body)
}

type adminStripeDiag struct {
	SecretSet         bool                 `json:"secret_set"`
	Mode              string               `json:"mode"`
	WebhookSet        bool                 `json:"webhook_set"`
	WebhookURL        string               `json:"webhook_url"`
	ProPriceSet       bool                 `json:"pro_price_set"`
	TeamPriceSet      bool                 `json:"team_price_set"`
	StatusLabel       string               `json:"status_label"`
	CatalogEntries    []billing.Plan       `json:"catalog"`
	CreditPackEntries []billing.CreditPack `json:"credit_packs"`
}

func (s *Server) stripeDiagnostics(r *http.Request) adminStripeDiag {
	sec := strings.TrimSpace(s.stripeSecret)
	mode := "unset"
	switch {
	case strings.HasPrefix(sec, "sk_live_"), strings.HasPrefix(sec, "rk_live_"):
		mode = "live"
	case strings.HasPrefix(sec, "sk_test_"), strings.HasPrefix(sec, "rk_test_"):
		mode = "test"
	case sec != "":
		mode = "custom"
	}
	proSet := s.priceForPlan("pro") != ""
	teamSet := s.priceForPlan("team") != ""
	hookSet := strings.TrimSpace(s.stripeHook) != ""

	status := "Not configured"
	switch {
	case sec != "" && hookSet && (proSet || teamSet):
		status = "Ready (" + mode + ")"
	case sec != "" || hookSet || proSet:
		status = "Partial (" + mode + ")"
	}
	catalog := s.plans.Ordered()
	for i := range catalog {
		if catalog[i].ID == "pro" && catalog[i].StripePriceID == "" {
			catalog[i].StripePriceID = strings.TrimSpace(s.stripePrice)
		}
	}
	return adminStripeDiag{
		SecretSet:         sec != "",
		Mode:              mode,
		WebhookSet:        hookSet,
		WebhookURL:        strings.TrimRight(s.base(r), "/") + "/billing/webhook",
		ProPriceSet:       proSet,
		TeamPriceSet:      teamSet,
		StatusLabel:       status,
		CatalogEntries:    catalog,
		CreditPackEntries: s.creditPacks.Ordered(),
	}
}

type adminOrgView struct {
	tenant.AdminOrgSummary
	RetentionLabel      string
	CreditsLabel        string
	SeatLimit           int
	SeatLimitLabel      string
	RunsLimit           int
	RunsLimitLabel      string
	MonthlyCreditsLimit int
	MonthlyCreditsLabel string
	Paid                bool
	IsEnterprise        bool
}

type adminSelectedOrgView struct {
	Org                 tenant.Org
	RetentionDays       int
	Forever             bool
	RetentionLabel      string
	EnabledSeats        int
	SeatLimit           int
	SeatLimitLabel      string
	Steps31d            int
	RunsLimit           int
	RunsLimitLabel      string
	AICreditsUsed       int
	AICreditsLimit      int
	AICreditsLimitLabel string
	AICreditsExtra      int
	CreditPurchases     []tenant.CreditPurchase
	Members             []tenant.OrgMember
	Teams               []tenant.Team
	Keys                []tenant.KeyInfo
	Steps               []tenant.RunMeta
}

func formatAdminLimit(n int) string {
	if n <= 0 {
		return "unlimited"
	}
	return formatIntWithCommas(n)
}

func formatAdminLimitShort(n int) string {
	if n <= 0 {
		return "unlim"
	}
	return formatIntWithCommas(n)
}

func formatAdminRetention(org tenant.Org) string {
	days, forever, grace := org.EffectiveDays(time.Now().UTC())
	if forever {
		return "forever"
	}
	if grace {
		return strconv.Itoa(days) + "d (grace)"
	}
	return strconv.Itoa(days) + "d"
}

func formatBytesShort(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func (s *Server) adminPage(w http.ResponseWriter, r *http.Request) {
	adminEmail, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	tab := strings.ToLower(strings.TrimSpace(q.Get("tab")))
	switch tab {
	case "orgs", "steps", "storage", "billing", "audit":
	default:
		tab = "orgs"
	}

	stats, err := s.accounts.AdminStats(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	stripeDiag := s.stripeDiagnostics(r)
	storageBackend := "unknown"
	storageLocation := ""
	if objStore, ok := s.store.(adminObjectStore); ok {
		storageBackend, storageLocation = objStore.StorageInfo()
	}

	orgFilter := tenant.AdminOrgFilter{
		Query:  strings.TrimSpace(q.Get("org_q")),
		Plan:   strings.TrimSpace(q.Get("plan")),
		Status: strings.TrimSpace(q.Get("status")),
		Limit:  200,
	}
	rawOrgs, err := s.accounts.AdminListOrgs(ctx, orgFilter)
	if err != nil {
		s.fail(w, err)
		return
	}
	now := time.Now().UTC()
	orgViews := make([]adminOrgView, 0, len(rawOrgs))
	enterpriseOrgs := make([]adminOrgView, 0)
	for _, item := range rawOrgs {
		crUsed := item.Org.EffectiveAICreditsUsed(now)
		crLim := item.Org.PlanAICreditLimit()
		crExtra := item.Org.ExtraAICredits()
		crLbl := fmt.Sprintf("%d/%s", crUsed, formatAdminLimitShort(crLim))
		if crExtra > 0 {
			crLbl += fmt.Sprintf(" (+%d extra)", crExtra)
		}
		seatLim := item.Org.PlanSeatLimit()
		runsLim := item.Org.PlanRunsLimit()
		isEnt := tenant.NormalizePlanID(item.Org.Plan) == "enterprise"
		v := adminOrgView{
			AdminOrgSummary:     item,
			RetentionLabel:      formatAdminRetention(item.Org),
			CreditsLabel:        crLbl,
			SeatLimit:           seatLim,
			SeatLimitLabel:      formatAdminLimitShort(seatLim),
			RunsLimit:           runsLim,
			RunsLimitLabel:      formatAdminLimitShort(runsLim),
			MonthlyCreditsLimit: crLim,
			MonthlyCreditsLabel: formatAdminLimitShort(crLim),
			Paid:                item.Org.Paid(),
			IsEnterprise:        isEnt,
		}
		orgViews = append(orgViews, v)
		if isEnt {
			enterpriseOrgs = append(enterpriseOrgs, v)
		}
	}

	var selectedOrg *adminSelectedOrgView
	if selID := strings.TrimSpace(q.Get("org")); selID != "" {
		if org, oerr := s.accounts.Org(ctx, selID); oerr == nil {
			days, forever, _ := org.EffectiveDays(now)
			members, _ := s.accounts.ListOrgMembers(ctx, org.ID)
			teams, _ := s.accounts.ListTeams(ctx, org.ID)
			keys, _ := s.accounts.ListKeys(ctx, tenant.Principal{OrgID: org.ID})
			recentSteps, _ := s.accounts.AdminListSteps(ctx, tenant.AdminStepFilter{OrgID: org.ID, IncludeEmpty: true, Limit: 20})
			creditPurchases, _ := s.accounts.ListOrgCreditPurchases(ctx, org.ID, 15)
			steps31d, _ := s.accounts.CountRunsSince(ctx, org.ID, now.AddDate(0, 0, -31).Format(time.RFC3339))
			enabledSeats := 0
			for _, m := range members {
				if m.Enabled || m.Role == "owner" {
					enabledSeats++
				}
			}
			seatLim := org.PlanSeatLimit()
			runsLim := org.PlanRunsLimit()
			crLim := org.PlanAICreditLimit()
			selectedOrg = &adminSelectedOrgView{
				Org:                 org,
				RetentionDays:       days,
				Forever:             forever,
				RetentionLabel:      formatAdminRetention(org),
				EnabledSeats:        enabledSeats,
				SeatLimit:           seatLim,
				SeatLimitLabel:      formatAdminLimit(seatLim),
				Steps31d:            steps31d,
				RunsLimit:           runsLim,
				RunsLimitLabel:      formatAdminLimit(runsLim),
				AICreditsUsed:       org.EffectiveAICreditsUsed(now),
				AICreditsLimit:      crLim,
				AICreditsLimitLabel: formatAdminLimit(crLim),
				AICreditsExtra:      org.ExtraAICredits(),
				CreditPurchases:     creditPurchases,
				Members:             members,
				Teams:               teams,
				Keys:                keys,
				Steps:               recentSteps,
			}
		}
	}
	var billingEnterpriseTarget tenant.Org
	if selectedOrg != nil {
		billingEnterpriseTarget = selectedOrg.Org
	} else if len(enterpriseOrgs) > 0 {
		billingEnterpriseTarget = enterpriseOrgs[0].Org
	} else if len(orgViews) > 0 {
		billingEnterpriseTarget = orgViews[0].Org
	}
	if strings.TrimSpace(billingEnterpriseTarget.PlanStatus) == "" {
		billingEnterpriseTarget.PlanStatus = "active"
	}

	var steps []tenant.RunMeta
	stepFilter := tenant.AdminStepFilter{
		OrgID:           strings.TrimSpace(q.Get("step_org")),
		OwnerEmail:      strings.TrimSpace(q.Get("owner")),
		Visibility:      strings.TrimSpace(q.Get("vis")),
		Discoverability: strings.TrimSpace(q.Get("disc")),
		Query:           strings.TrimSpace(q.Get("step_q")),
		IncludeEmpty:    q.Get("empty") != "0",
		Limit:           100,
	}
	if tab == "steps" || wantsJSON(r) {
		steps, err = s.accounts.AdminListSteps(ctx, stepFilter)
		if err != nil {
			s.fail(w, err)
			return
		}
	}

	var objectPage ObjectPage
	var cleanupItems []tenant.AdminCleanupItem
	orphanCount := 0
	if tab == "storage" || wantsJSON(r) {
		cleanupItems, _ = s.accounts.AdminListCleanupAll(ctx, 100)
		if objStore, ok := s.store.(adminObjectStore); ok {
			prefix := strings.TrimSpace(q.Get("prefix"))
			cursor := strings.TrimSpace(q.Get("cursor"))
			if page, lerr := objStore.ListObjects(ctx, prefix, cursor, 120); lerr == nil {
				var runIDs []string
				for _, obj := range page.Objects {
					if obj.RunID != "" {
						runIDs = append(runIDs, obj.RunID)
					}
				}
				existingRuns, _ := s.accounts.AdminExistingRunIDs(ctx, runIDs)
				for i := range page.Objects {
					rid := page.Objects[i].RunID
					if rid != "" && !existingRuns[rid] {
						page.Objects[i].OrphanRun = true
						orphanCount++
					}
				}
				objectPage = page
			}
		}
	}

	var audits []tenant.AuditEntry
	if tab == "audit" || wantsJSON(r) {
		audits, _ = s.accounts.AdminListAudit(ctx, strings.TrimSpace(q.Get("audit_org")), strings.TrimSpace(q.Get("audit_q")), 120)
	}

	var enterpriseInquiries []tenant.EnterpriseInquiry
	var demoRequests []tenant.DemoRequest
	if tab == "billing" || wantsJSON(r) {
		enterpriseInquiries, _ = s.accounts.AdminListEnterpriseInquiries(ctx, strings.TrimSpace(q.Get("inquiry_status")), 100)
		demoRequests, _ = s.accounts.AdminListDemoRequests(ctx, strings.TrimSpace(q.Get("demo_status")), 100)
	}
	newEnterpriseInquiries, _ := s.accounts.AdminCountNewEnterpriseInquiries(ctx)
	newDemoRequests, _ := s.accounts.AdminCountNewDemoRequests(ctx)

	knownEmails, _ := s.accounts.AdminListKnownEmails(ctx, 250)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"admin_email":              adminEmail,
			"stats":                    stats,
			"storage_backend":          storageBackend,
			"storage_location":         storageLocation,
			"stripe":                   stripeDiag,
			"orgs":                     rawOrgs,
			"selected_org":             selectedOrg,
			"steps":                    steps,
			"objects":                  objectPage,
			"pending_gc":               cleanupItems,
			"audit":                    audits,
			"enterprise_inquiries":     enterpriseInquiries,
			"new_enterprise_inquiries": newEnterpriseInquiries,
			"demo_requests":            demoRequests,
			"new_demo_requests":        newDemoRequests,
		})
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	data := map[string]any{
		"Header":                 s.pageHeader(r, "admin"),
		"AdminEmail":             adminEmail,
		"CSRF":                   s.csrfToken(adminEmail),
		"Tab":                    tab,
		"Msg":                    strings.TrimSpace(q.Get("msg")),
		"Err":                    strings.TrimSpace(q.Get("err")),
		"LinkOut":                strings.TrimSpace(q.Get("link")),
		"Stats":                  stats,
		"StorageBackend":         storageBackend,
		"StorageLocation":        storageLocation,
		"Stripe":                 stripeDiag,
		"Plans":                  s.plans.Ordered(),
		"Statuses":               []string{"active", "trialing", "past_due", "canceled", "unpaid"},
		"InquiryStatuses":        []string{"new", "contacted", "qualified", "closed"},
		"EnterpriseInquiries":    enterpriseInquiries,
		"NewEnterpriseInquiries": newEnterpriseInquiries,
		"InquiryStatusFilter":    strings.TrimSpace(q.Get("inquiry_status")),
		"DemoRequestStatuses":    []string{"new", "scheduled", "contacted", "qualified", "closed"},
		"DemoRequests":           demoRequests,
		"NewDemoRequests":        newDemoRequests,
		"DemoStatusFilter":       strings.TrimSpace(q.Get("demo_status")),
		"NewBillingLeads":        newEnterpriseInquiries + newDemoRequests,
		"Orgs":                    orgViews,
		"EnterpriseOrgs":          enterpriseOrgs,
		"BillingEnterpriseTarget": billingEnterpriseTarget,
		"OrgFilter":               orgFilter,
		"SelectedOrg":            selectedOrg,
		"Steps":                  steps,
		"StepFilter":             stepFilter,
		"Objects":                objectPage,
		"OrphanCount":            orphanCount,
		"CleanupItems":           cleanupItems,
		"Audits":                 audits,
		"AuditOrg":               strings.TrimSpace(q.Get("audit_org")),
		"AuditQ":                 strings.TrimSpace(q.Get("audit_q")),
		"KnownEmails":            knownEmails,
	}
	if err := adminTmpl.Execute(w, data); err != nil {
		log.Printf("admin template: %v", err)
	}
}

type adminActionReq struct {
	Action          string   `json:"action"`
	CSRF            string   `json:"csrf"`
	ReturnTab       string   `json:"return_tab"`
	OrgID           string   `json:"org_id"`
	OrgName         string   `json:"org_name"`
	OwnerEmail      string   `json:"owner_email"`
	Email           string   `json:"email"`
	Enabled         bool     `json:"enabled"`
	Plan                   string   `json:"plan"`
	Status                 string   `json:"status"`
	StripeCustomer         *string  `json:"stripe_customer"`
	StripeSub              *string  `json:"stripe_sub"`
	EnterpriseSeats        *int     `json:"enterprise_seats"`
	EnterpriseRunsPerMonth *int     `json:"enterprise_runs_per_month"`
	EnterpriseAICredits    *int     `json:"enterprise_ai_credits"`
	Days                   int      `json:"days"`
	Forever         bool     `json:"forever"`
	TargetDest      string   `json:"dest"`
	CreateIfMissing bool     `json:"create_if_missing"`
	StepID          string   `json:"step_id"`
	StepIDs         []string `json:"step_ids"`
	ObjectKey       string   `json:"key"`
	ObjectKeys      []string `json:"keys"`
	Prefix          string   `json:"prefix"`
	Confirm         bool     `json:"confirm"`
	InquiryID       string   `json:"inquiry_id"`
	DemoRequestID   string   `json:"demo_request_id"`
	AdminNotes      string   `json:"admin_notes"`
	Credits         int      `json:"credits"`
	Note            string   `json:"note"`
}

func readAdminActionReq(r *http.Request) (adminActionReq, error) {
	var out adminActionReq
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&out); err != nil {
			return out, err
		}
		return out, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		return out, err
	}
	out.Action = strings.TrimSpace(r.FormValue("action"))
	out.CSRF = strings.TrimSpace(r.FormValue("csrf"))
	out.ReturnTab = strings.TrimSpace(r.FormValue("return_tab"))
	out.OrgID = strings.TrimSpace(r.FormValue("org_id"))
	out.OrgName = strings.TrimSpace(r.FormValue("org_name"))
	out.OwnerEmail = strings.TrimSpace(r.FormValue("owner_email"))
	out.Email = strings.TrimSpace(r.FormValue("email"))
	out.Enabled = r.FormValue("enabled") == "1" || r.FormValue("enabled") == "true"
	out.Plan = strings.TrimSpace(r.FormValue("plan"))
	out.Status = strings.TrimSpace(r.FormValue("status"))
	if _, hasCus := r.PostForm["stripe_customer"]; hasCus {
		v := strings.TrimSpace(r.PostForm.Get("stripe_customer"))
		out.StripeCustomer = &v
	}
	if _, hasSub := r.PostForm["stripe_sub"]; hasSub {
		v := strings.TrimSpace(r.PostForm.Get("stripe_sub"))
		out.StripeSub = &v
	}
	parseOptionalInt := func(key string) (*int, error) {
		if _, exists := r.PostForm[key]; !exists {
			return nil, nil
		}
		raw := strings.TrimSpace(r.PostForm.Get(key))
		if raw == "" {
			zero := 0
			return &zero, nil
		}
		n, perr := strconv.Atoi(raw)
		if perr != nil {
			return nil, fmt.Errorf("%s must be a valid integer", key)
		}
		return &n, nil
	}
	if v, perr := parseOptionalInt("enterprise_seats"); perr != nil {
		return out, perr
	} else {
		out.EnterpriseSeats = v
	}
	if v, perr := parseOptionalInt("enterprise_runs_per_month"); perr != nil {
		return out, perr
	} else {
		out.EnterpriseRunsPerMonth = v
	}
	if v, perr := parseOptionalInt("enterprise_ai_credits"); perr != nil {
		return out, perr
	} else {
		out.EnterpriseAICredits = v
	}
	if d := strings.TrimSpace(r.FormValue("days")); d != "" {
		if n, err := strconv.Atoi(d); err == nil {
			out.Days = n
		}
	}
	if cr := strings.TrimSpace(r.FormValue("credits")); cr != "" {
		if n, err := strconv.Atoi(cr); err == nil {
			out.Credits = n
		}
	}
	out.Note = strings.TrimSpace(r.FormValue("note"))
	out.Forever = r.FormValue("forever") == "1" || r.FormValue("forever") == "true"
	out.TargetDest = strings.TrimSpace(r.FormValue("dest"))
	out.CreateIfMissing = r.FormValue("create_if_missing") == "1" || r.FormValue("create_if_missing") == "true"
	out.StepID = strings.TrimSpace(r.FormValue("step_id"))
	out.StepIDs = r.Form["step_id"]
	out.ObjectKey = strings.TrimSpace(r.FormValue("key"))
	out.ObjectKeys = r.Form["key"]
	out.Prefix = strings.TrimSpace(r.FormValue("prefix"))
	out.Confirm = r.FormValue("confirm") == "yes" || r.FormValue("confirm") == "1" || r.FormValue("confirm") == "true"
	out.InquiryID = strings.TrimSpace(r.FormValue("inquiry_id"))
	out.DemoRequestID = strings.TrimSpace(r.FormValue("demo_request_id"))
	out.AdminNotes = strings.TrimSpace(r.FormValue("admin_notes"))
	return out, nil
}

func (s *Server) adminAction(w http.ResponseWriter, r *http.Request) {
	adminEmail, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	req, err := readAdminActionReq(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid admin request")
		return
	}
	if !s.csrfOK(adminEmail, req.CSRF) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	ctx := r.Context()
	jsonClient := wantsJSON(r) || strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json")

	tab := req.ReturnTab
	if tab == "" {
		tab = "orgs"
	}
	redirectBack := func(msg, errMsg, extraOrg, linkOut string) {
		q := url.Values{}
		q.Set("tab", tab)
		if extraOrg != "" {
			q.Set("org", extraOrg)
		}
		if msg != "" {
			q.Set("msg", msg)
		}
		if errMsg != "" {
			q.Set("err", errMsg)
		}
		if linkOut != "" {
			q.Set("link", linkOut)
		}
		http.Redirect(w, r, "/app/admin?"+q.Encode(), http.StatusSeeOther)
	}
	failOut := func(code int, msg string) {
		if jsonClient {
			writeErr(w, code, msg)
			return
		}
		redirectBack("", msg, req.OrgID, "")
	}
	okOut := func(msg string, payload map[string]any, extraOrg, linkOut string) {
		if jsonClient {
			if payload == nil {
				payload = map[string]any{}
			}
			payload["ok"] = true
			payload["message"] = msg
			writeJSON(w, http.StatusOK, payload)
			return
		}
		redirectBack(msg, "", extraOrg, linkOut)
	}

	switch req.Action {
	case "set_plan":
		plan := billing.NormalizePlan(req.Plan)
		if !s.plans.ValidPlan(plan) || strings.TrimSpace(req.Plan) == "" {
			failOut(http.StatusBadRequest, "invalid subscription tier")
			return
		}
		status := strings.ToLower(strings.TrimSpace(req.Status))
		switch status {
		case "", "active":
			status = "active"
		case "trialing", "past_due", "canceled", "unpaid":
		default:
			failOut(http.StatusBadRequest, "invalid subscription status")
			return
		}
		hasEntLimits := req.EnterpriseSeats != nil || req.EnterpriseRunsPerMonth != nil || req.EnterpriseAICredits != nil
		if plan == "enterprise" && hasEntLimits {
			prevOrg, oerr := s.accounts.Org(ctx, req.OrgID)
			if oerr != nil {
				if errors.Is(oerr, tenant.ErrNotFound) {
					failOut(http.StatusNotFound, "organization not found")
					return
				}
				s.fail(w, oerr)
				return
			}
			entCfg := tenant.EnterpriseConfig{
				Seats:        prevOrg.EnterpriseSeats,
				RunsPerMonth: prevOrg.EnterpriseRunsPerMonth,
				AICredits:    prevOrg.EnterpriseAICredits,
			}
			if req.EnterpriseSeats != nil {
				entCfg.Seats = *req.EnterpriseSeats
			}
			if req.EnterpriseRunsPerMonth != nil {
				entCfg.RunsPerMonth = *req.EnterpriseRunsPerMonth
			}
			if req.EnterpriseAICredits != nil {
				entCfg.AICredits = *req.EnterpriseAICredits
			}
			if verr := tenant.ValidateEnterpriseConfig(entCfg); verr != nil {
				failOut(http.StatusBadRequest, verr.Error())
				return
			}
			updated, err := s.accounts.AdminSetEnterpriseConfig(ctx, adminEmail, req.OrgID, entCfg, status, true)
			if err != nil {
				if errors.Is(err, tenant.ErrNotFound) {
					failOut(http.StatusNotFound, "organization not found")
					return
				}
				failOut(http.StatusBadRequest, err.Error())
				return
			}
			stripeChanged := (req.StripeCustomer != nil && strings.TrimSpace(*req.StripeCustomer) != updated.StripeCustomer) ||
				(req.StripeSub != nil && strings.TrimSpace(*req.StripeSub) != updated.StripeSub)
			if stripeChanged {
				if err := s.accounts.AdminSetOrgPlan(ctx, adminEmail, req.OrgID, plan, status, req.StripeCustomer, req.StripeSub); err != nil {
					s.fail(w, err)
					return
				}
			}
			s.notifyLive(req.OrgID, "settings_changed", "")
			s.notifyLive(req.OrgID, "credits_updated", "")
			okOut(
				fmt.Sprintf("Updated %s to tier %s (%s) — seats: %s, runs/31d: %s, monthly credits: %s.",
					req.OrgID, plan, status,
					formatAdminLimit(entCfg.Seats), formatAdminLimit(entCfg.RunsPerMonth), formatAdminLimit(entCfg.AICredits)),
				map[string]any{
					"org_id":                    req.OrgID,
					"plan":                      plan,
					"status":                    status,
					"enterprise_seats":          entCfg.Seats,
					"enterprise_runs_per_month": entCfg.RunsPerMonth,
					"enterprise_ai_credits":     entCfg.AICredits,
				},
				req.OrgID, "",
			)
			return
		}
		if err := s.accounts.AdminSetOrgPlan(ctx, adminEmail, req.OrgID, plan, status, req.StripeCustomer, req.StripeSub); err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				failOut(http.StatusNotFound, "organization not found")
				return
			}
			s.fail(w, err)
			return
		}
		s.notifyLive(req.OrgID, "settings_changed", "")
		s.notifyLive(req.OrgID, "credits_updated", "")
		okOut(fmt.Sprintf("Updated %s to tier %s (%s).", req.OrgID, plan, status), map[string]any{"org_id": req.OrgID, "plan": plan, "status": status}, req.OrgID, "")

	case "set_enterprise_plan":
		if req.OrgID == "" {
			failOut(http.StatusBadRequest, "org_id is required")
			return
		}
		status := strings.ToLower(strings.TrimSpace(req.Status))
		switch status {
		case "", "active", "trialing", "past_due", "canceled", "unpaid":
		default:
			failOut(http.StatusBadRequest, "invalid subscription status")
			return
		}
		prevOrg, oerr := s.accounts.Org(ctx, req.OrgID)
		if oerr != nil {
			if errors.Is(oerr, tenant.ErrNotFound) {
				failOut(http.StatusNotFound, "organization not found")
				return
			}
			s.fail(w, oerr)
			return
		}
		entCfg := tenant.EnterpriseConfig{
			Seats:        prevOrg.EnterpriseSeats,
			RunsPerMonth: prevOrg.EnterpriseRunsPerMonth,
			AICredits:    prevOrg.EnterpriseAICredits,
		}
		if req.EnterpriseSeats != nil {
			entCfg.Seats = *req.EnterpriseSeats
		}
		if req.EnterpriseRunsPerMonth != nil {
			entCfg.RunsPerMonth = *req.EnterpriseRunsPerMonth
		}
		if req.EnterpriseAICredits != nil {
			entCfg.AICredits = *req.EnterpriseAICredits
		}
		if verr := tenant.ValidateEnterpriseConfig(entCfg); verr != nil {
			failOut(http.StatusBadRequest, verr.Error())
			return
		}
		updated, err := s.accounts.AdminSetEnterpriseConfig(ctx, adminEmail, req.OrgID, entCfg, status, true)
		if err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		s.notifyLive(req.OrgID, "settings_changed", "")
		s.notifyLive(req.OrgID, "credits_updated", "")
		okOut(
			fmt.Sprintf("Configured Enterprise plan for %s (%s) — seats: %s, runs/31d: %s, monthly credits: %s.",
				updated.Name, updated.PlanStatus,
				formatAdminLimit(updated.EnterpriseSeats), formatAdminLimit(updated.EnterpriseRunsPerMonth), formatAdminLimit(updated.EnterpriseAICredits)),
			map[string]any{
				"org_id":                    updated.ID,
				"plan":                      updated.Plan,
				"status":                    updated.PlanStatus,
				"enterprise_seats":          updated.EnterpriseSeats,
				"enterprise_runs_per_month": updated.EnterpriseRunsPerMonth,
				"enterprise_ai_credits":     updated.EnterpriseAICredits,
			},
			updated.ID, "",
		)

	case "create_org":
		rawPlan := strings.ToLower(strings.TrimSpace(req.Plan))
		if rawPlan == "" {
			rawPlan = "free"
		}
		if !s.plans.ValidPlan(rawPlan) {
			failOut(http.StatusBadRequest, "invalid subscription tier")
			return
		}
		plan := billing.NormalizePlan(rawPlan)
		hasEntLimits := req.EnterpriseSeats != nil || req.EnterpriseRunsPerMonth != nil || req.EnterpriseAICredits != nil
		var entCfg tenant.EnterpriseConfig
		if plan == "enterprise" && hasEntLimits {
			if req.EnterpriseSeats != nil {
				entCfg.Seats = *req.EnterpriseSeats
			}
			if req.EnterpriseRunsPerMonth != nil {
				entCfg.RunsPerMonth = *req.EnterpriseRunsPerMonth
			}
			if req.EnterpriseAICredits != nil {
				entCfg.AICredits = *req.EnterpriseAICredits
			}
			if verr := tenant.ValidateEnterpriseConfig(entCfg); verr != nil {
				failOut(http.StatusBadRequest, verr.Error())
				return
			}
		}
		created, err := s.accounts.AdminCreateOrg(ctx, adminEmail, req.OrgName, req.OwnerEmail, plan)
		if err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		if plan == "enterprise" && hasEntLimits {
			if updated, uerr := s.accounts.AdminSetEnterpriseConfig(ctx, adminEmail, created.ID, entCfg, "active", false); uerr == nil {
				created = updated
			}
		}
		okOut(fmt.Sprintf("Created organization %s (%s) on %s.", created.Name, created.ID, created.Plan), map[string]any{"org": created}, created.ID, "")

	case "rename_org":
		if req.OrgID == "" {
			failOut(http.StatusBadRequest, "org_id is required")
			return
		}
		p := tenant.Principal{OrgID: req.OrgID, UserID: "admin:" + adminEmail}
		if err := s.accounts.RenameOrg(ctx, p, req.OrgName); err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut("Renamed organization.", map[string]any{"org_id": req.OrgID}, req.OrgID, "")

	case "set_retention":
		if req.OrgID == "" {
			failOut(http.StatusBadRequest, "org_id is required")
			return
		}
		orgTarget, err := s.accounts.Org(ctx, req.OrgID)
		if err != nil {
			failOut(http.StatusNotFound, "organization not found")
			return
		}
		_, maxRetDays, allowCustom, allowForever := orgTarget.PlanRetentionLimits()
		if !allowCustom {
			failOut(http.StatusBadRequest, "free plans cannot customize retention")
			return
		}
		var period *int
		if req.Forever {
			if !allowForever {
				failOut(http.StatusBadRequest, fmt.Sprintf("plan %s allows retention up to %d days", orgTarget.PlanDisplayName(), maxRetDays))
				return
			}
		} else {
			if req.Days < tenant.RetentionMin || req.Days > maxRetDays {
				failOut(http.StatusBadRequest, fmt.Sprintf("plan %s allows retention from %d to %d days", orgTarget.PlanDisplayName(), tenant.RetentionMin, maxRetDays))
				return
			}
			d := req.Days
			period = &d
		}
		if err := s.accounts.AdminSetOrgRetention(ctx, adminEmail, req.OrgID, period); err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut("Updated organization retention.", map[string]any{"org_id": req.OrgID}, req.OrgID, "")

	case "purge_org":
		org, err := s.accounts.Org(ctx, req.OrgID)
		if err != nil {
			failOut(http.StatusNotFound, "organization not found")
			return
		}
		purged, err := s.purgeOrg(ctx, org, retentionBatch)
		if err != nil {
			s.fail(w, err)
			return
		}
		okOut(fmt.Sprintf("Retention sweep removed %d expired steps from %s.", purged, org.ID), map[string]any{"purged": purged}, org.ID, "")

	case "reset_meters":
		if err := s.accounts.AdminResetMeters(ctx, adminEmail, req.OrgID); err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut(fmt.Sprintf("Reset rate-limit meters for %s.", req.OrgID), map[string]any{"org_id": req.OrgID}, req.OrgID, "")

	case "adjust_credits":
		if req.OrgID == "" {
			failOut(http.StatusBadRequest, "org_id is required")
			return
		}
		newBal, err := s.accounts.AdminAdjustOrgExtraCredits(ctx, adminEmail, req.OrgID, req.Credits, req.Note)
		if err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				failOut(http.StatusNotFound, "organization not found")
				return
			}
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		s.notifyLive(req.OrgID, "credits_updated", "")
		okOut(fmt.Sprintf("Adjusted extra AI credits for %s by %+d (new extra balance: %d).", req.OrgID, req.Credits, newBal), map[string]any{
			"org_id":        req.OrgID,
			"delta":         req.Credits,
			"extra_credits": newBal,
		}, req.OrgID, "")

	case "org_add_member":
		if req.OrgID == "" {
			failOut(http.StatusBadRequest, "org_id is required")
			return
		}
		p := tenant.Principal{OrgID: req.OrgID, UserID: "admin:" + adminEmail}
		added, err := s.accounts.AddOrgMembers(ctx, p, req.Email, true)
		if err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut(fmt.Sprintf("Added %d member(s) to %s.", len(added), req.OrgID), map[string]any{"added": added}, req.OrgID, "")

	case "org_remove_member":
		if req.OrgID == "" {
			failOut(http.StatusBadRequest, "org_id is required")
			return
		}
		p := tenant.Principal{OrgID: req.OrgID, UserID: "admin:" + adminEmail}
		if err := s.accounts.RemoveOrgMember(ctx, p, req.Email); err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut(fmt.Sprintf("Removed %s from %s.", req.Email, req.OrgID), nil, req.OrgID, "")

	case "org_toggle_member":
		if req.OrgID == "" {
			failOut(http.StatusBadRequest, "org_id is required")
			return
		}
		p := tenant.Principal{OrgID: req.OrgID, UserID: "admin:" + adminEmail}
		if err := s.accounts.SetOrgMemberEnabled(ctx, p, req.Email, req.Enabled); err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut(fmt.Sprintf("Updated member %s in %s.", req.Email, req.OrgID), nil, req.OrgID, "")

	case "perspective":
		targetEmail := strings.ToLower(strings.TrimSpace(req.Email))
		if !strings.Contains(targetEmail, "@") {
			failOut(http.StatusBadRequest, "valid user email is required")
			return
		}
		targetOrg := strings.TrimSpace(req.OrgID)
		p, err := s.accounts.PrincipalForPerspective(ctx, targetEmail, targetOrg)
		if errors.Is(err, tenant.ErrNotFound) && req.CreateIfMissing {
			p, err = s.accounts.EnsureUserOrg(ctx, targetEmail)
		}
		if err != nil {
			failOut(http.StatusNotFound, "no organization membership found for "+targetEmail)
			return
		}
		_ = s.accounts.Audit(ctx, tenant.Principal{OrgID: p.OrgID, UserID: "admin:" + adminEmail}, "admin_perspective", "", targetEmail, 0)
		s.setPerspectiveCookie(w, r, adminEmail, targetEmail, p.OrgID)
		dest := "/app/dashboard"
		if req.TargetDest != "" {
			if checked, ok := safeNext(req.TargetDest); ok && !isAdminRoute(checked) {
				dest = checked
			}
		}
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "email": targetEmail, "org_id": p.OrgID, "redirect": dest})
			return
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)

	case "delete_step", "delete_steps":
		tab = "steps"
		var rawIDs []string
		if len(req.StepIDs) > 0 {
			rawIDs = append(rawIDs, req.StepIDs...)
		}
		if req.StepID != "" {
			rawIDs = append(rawIDs, req.StepID)
		}
		seen := map[string]bool{}
		deleted := 0
		for _, id := range rawIDs {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			run, err := s.accounts.AdminGetRunAnyOrg(ctx, id)
			if err != nil {
				continue
			}
			if err := s.accounts.AdminDeleteRun(ctx, adminEmail, run); err != nil {
				s.fail(w, err)
				return
			}
			s.evictRunCache(run.ID)
			if s.runCache != nil {
				s.runCache.invalidateOrgLive(run.OrgID)
			}
			if err := s.store.DeleteTree(ctx, run.ID, run.ShareID); err == nil {
				_ = s.accounts.FinishCleanup(ctx, run.OrgID, run.ID)
			}
			deleted++
		}
		if deleted == 0 {
			failOut(http.StatusNotFound, "no matching steps found to delete")
			return
		}
		okOut(fmt.Sprintf("Deleted %d step(s) and their storage trees.", deleted), map[string]any{"deleted": deleted}, "", "")

	case "delete_gcs_object", "delete_gcs_objects":
		tab = "storage"
		objStore, ok := s.store.(adminObjectStore)
		if !ok {
			failOut(http.StatusNotImplemented, "object deletion is unavailable for this store")
			return
		}
		var keys []string
		if len(req.ObjectKeys) > 0 {
			keys = append(keys, req.ObjectKeys...)
		}
		if req.ObjectKey != "" {
			keys = append(keys, req.ObjectKey)
		}
		seen := map[string]bool{}
		deleted := 0
		for _, k := range keys {
			k = strings.TrimSpace(k)
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			if err := objStore.DeleteObject(ctx, k); err != nil {
				failOut(http.StatusBadRequest, err.Error())
				return
			}
			_ = s.accounts.Audit(ctx, tenant.Principal{OrgID: tenant.SeedOrgID, UserID: "admin:" + adminEmail}, "admin_delete_object", k, "ok", 0)
			deleted++
		}
		if deleted == 0 {
			failOut(http.StatusBadRequest, "select at least one storage object to delete")
			return
		}
		okOut(fmt.Sprintf("Deleted %d storage object(s).", deleted), map[string]any{"deleted": deleted}, "", "")

	case "delete_gcs_prefix":
		tab = "storage"
		if !req.Confirm {
			failOut(http.StatusBadRequest, "confirm prefix deletion before deleting objects")
			return
		}
		objStore, ok := s.store.(adminObjectStore)
		if !ok {
			failOut(http.StatusNotImplemented, "object deletion is unavailable for this store")
			return
		}
		deleted, err := objStore.DeleteObjectsByPrefix(ctx, req.Prefix, 500)
		if err != nil {
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		_ = s.accounts.Audit(ctx, tenant.Principal{OrgID: tenant.SeedOrgID, UserID: "admin:" + adminEmail}, "admin_delete_prefix", req.Prefix, strconv.Itoa(deleted), 0)
		okOut(fmt.Sprintf("Deleted %d object(s) matching prefix %q.", deleted, req.Prefix), map[string]any{"deleted": deleted, "prefix": req.Prefix}, "", "")

	case "delete_orphan_gcs":
		tab = "storage"
		objStore, ok := s.store.(adminObjectStore)
		if !ok {
			failOut(http.StatusNotImplemented, "object browser is unavailable for this store")
			return
		}
		page, err := objStore.ListObjects(ctx, "runs/", "", 500)
		if err != nil {
			s.fail(w, err)
			return
		}
		var runIDs []string
		for _, obj := range page.Objects {
			if obj.RunID != "" {
				runIDs = append(runIDs, obj.RunID)
			}
		}
		existing, err := s.accounts.AdminExistingRunIDs(ctx, runIDs)
		if err != nil {
			s.fail(w, err)
			return
		}
		deleted := 0
		for _, obj := range page.Objects {
			if obj.RunID != "" && !existing[obj.RunID] {
				if derr := objStore.DeleteObject(ctx, obj.Key); derr == nil {
					deleted++
				}
			}
		}
		_ = s.accounts.Audit(ctx, tenant.Principal{OrgID: tenant.SeedOrgID, UserID: "admin:" + adminEmail}, "admin_delete_orphan_objects", "runs/", strconv.Itoa(deleted), 0)
		okOut(fmt.Sprintf("Deleted %d orphaned storage object(s).", deleted), map[string]any{"deleted": deleted}, "", "")

	case "sweep_gc":
		tab = "storage"
		items, err := s.accounts.AdminListCleanupAll(ctx, 200)
		if err != nil {
			s.fail(w, err)
			return
		}
		swept := 0
		for _, item := range items {
			s.evictRunCache(item.RunID)
			if err := s.store.DeleteTree(ctx, item.RunID, item.ShareID); err == nil {
				if ferr := s.accounts.FinishCleanup(ctx, item.OrgID, item.RunID); ferr == nil {
					swept++
				}
			}
		}
		okOut(fmt.Sprintf("Swept %d pending storage GC item(s).", swept), map[string]any{"swept": swept}, "", "")

	case "sync_stripe":
		if strings.TrimSpace(s.stripeSecret) == "" {
			failOut(http.StatusServiceUnavailable, "STRIPE_SECRET_KEY is not configured")
			return
		}
		org, err := s.accounts.Org(ctx, req.OrgID)
		if err != nil {
			failOut(http.StatusNotFound, "organization not found")
			return
		}
		cusID := org.StripeCustomer
		if cusID == "" && org.StripeSub == "" && org.OwnerEmail != "" {
			found, _ := billing.FindCustomerByEmail(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, org.OwnerEmail)
			cusID = found
		}
		if cusID == "" && org.StripeSub == "" {
			failOut(http.StatusBadRequest, "no Stripe customer or subscription found for "+org.OwnerEmail)
			return
		}
		state, err := billing.FetchSubscriptionState(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, cusID, org.StripeSub, s.plans)
		if err != nil {
			failOut(http.StatusBadGateway, "Stripe sync failed: "+err.Error())
			return
		}
		if err := s.accounts.AdminSetOrgPlan(ctx, adminEmail, org.ID, state.Plan, state.Status, &state.Customer, &state.Sub); err != nil {
			s.fail(w, err)
			return
		}
		okOut(fmt.Sprintf("Synced %s from Stripe: tier=%s status=%s.", org.ID, state.Plan, state.Status), map[string]any{"state": state}, org.ID, "")

	case "stripe_checkout_link":
		tab = "billing"
		org, err := s.accounts.Org(ctx, req.OrgID)
		if err != nil {
			failOut(http.StatusNotFound, "organization not found")
			return
		}
		plan := strings.ToLower(strings.TrimSpace(req.Plan))
		if plan == "" {
			plan = "pro"
		}
		if plan != "pro" && plan != "team" {
			failOut(http.StatusBadRequest, "Enterprise uses custom pricing (from $12K/yr); only pro and team use self-serve Stripe Checkout")
			return
		}
		targetURL, mode, err := s.planCheckoutOrUpdateURL(ctx, org, org.OwnerEmail, plan, "monthly", s.appBase(r))
		if err != nil {
			failOut(http.StatusServiceUnavailable, "Stripe Checkout unavailable: "+err.Error())
			return
		}
		msg := fmt.Sprintf("Generated Stripe Checkout link for %s (%s).", org.Name, plan)
		if mode == "update" {
			msg = fmt.Sprintf("Generated Stripe prorated plan-change link for %s (%s).", org.Name, plan)
		} else if mode == "portal" {
			msg = fmt.Sprintf("Generated Stripe Customer Portal link for %s (%s).", org.Name, plan)
		}
		okOut(msg, map[string]any{"url": targetURL, "mode": mode}, org.ID, targetURL)

	case "stripe_portal_link":
		tab = "billing"
		org, err := s.accounts.Org(ctx, req.OrgID)
		if err != nil {
			failOut(http.StatusNotFound, "organization not found")
			return
		}
		portalURL, err := billing.PortalURL(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, org.StripeCustomer, s.appBase(r)+"/app/billing")
		if err != nil {
			failOut(http.StatusServiceUnavailable, "Stripe Portal unavailable: "+err.Error())
			return
		}
		okOut(fmt.Sprintf("Generated Stripe Customer Portal link for %s.", org.Name), map[string]any{"url": portalURL}, org.ID, portalURL)

	case "enterprise_inquiry_status":
		tab = "billing"
		if req.InquiryID == "" {
			failOut(http.StatusBadRequest, "inquiry_id is required")
			return
		}
		if !tenant.ValidEnterpriseInquiryStatus(req.Status) {
			failOut(http.StatusBadRequest, "invalid inquiry status")
			return
		}
		if err := s.accounts.AdminUpdateEnterpriseInquiryStatus(ctx, adminEmail, req.InquiryID, req.Status, req.AdminNotes); err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				failOut(http.StatusNotFound, "enterprise inquiry not found")
				return
			}
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut(fmt.Sprintf("Updated Enterprise inquiry %s to %s.", req.InquiryID, req.Status), map[string]any{"inquiry_id": req.InquiryID, "status": req.Status}, "", "")

	case "demo_request_status":
		tab = "billing"
		if req.DemoRequestID == "" {
			failOut(http.StatusBadRequest, "demo_request_id is required")
			return
		}
		if !tenant.ValidDemoRequestStatus(req.Status) {
			failOut(http.StatusBadRequest, "invalid demo request status")
			return
		}
		if err := s.accounts.AdminUpdateDemoRequestStatus(ctx, req.DemoRequestID, req.Status, req.AdminNotes); err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				failOut(http.StatusNotFound, "demo request not found")
				return
			}
			failOut(http.StatusBadRequest, err.Error())
			return
		}
		okOut(fmt.Sprintf("Updated demo request %s to %s.", req.DemoRequestID, req.Status), map[string]any{"demo_request_id": req.DemoRequestID, "status": req.Status}, "", "")

	default:
		failOut(http.StatusBadRequest, "unknown admin action")
	}
}

var adminTmpl = template.Must(template.New("admin").Funcs(template.FuncMap{
	"bytes":       formatBytesShort,
	"entLabel":    enterpriseOptionLabel,
	"entJoin":     enterpriseOptionLabelsJoin,
	"demoLabel":   demoOptionLabel,
	"demoJoin":    demoOptionLabelsJoin,
	"joinStrings": strings.Join,
}).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Admin · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
  <section class="card">
    <div class="steps-toolbar-top">
      <div>
        <p class="kicker">Platform Admin · @23step</p>
        <h1>Admin Dashboard</h1>
        <p class="muted" style="margin:4px 0 0">Signed in as <strong>{{.AdminEmail}}</strong> · Manage organizations, subscription tiers, user perspectives, steps, GCS storage, and Stripe billing.</p>
      </div>
      <nav class="admin-tabs" aria-label="Admin sections">
        <a href="/app/admin?tab=orgs"{{if eq .Tab "orgs"}} class="is-active"{{end}}>Organizations <span class="count-pill">{{.Stats.TotalOrgs}}</span></a>
        <a href="/app/admin?tab=steps"{{if eq .Tab "steps"}} class="is-active"{{end}}>Steps <span class="count-pill">{{.Stats.TotalSteps}}</span></a>
        <a href="/app/admin?tab=storage"{{if eq .Tab "storage"}} class="is-active"{{end}}>GCS &amp; Storage</a>
        <a href="/app/admin?tab=billing"{{if eq .Tab "billing"}} class="is-active"{{end}}>Stripe &amp; Billing{{if gt .NewBillingLeads 0}} <span class="count-pill">{{.NewBillingLeads}}</span>{{end}}</a>
        <a href="/app/admin?tab=audit"{{if eq .Tab "audit"}} class="is-active"{{end}}>Audit Log</a>
      </nav>
    </div>

    <div class="admin-kpis" style="margin-top:16px">
      <div class="admin-kpi">
        <span class="admin-kpi-label">Organizations</span>
        <span class="admin-kpi-val">{{.Stats.TotalOrgs}}</span>
        <span class="admin-kpi-sub">{{.Stats.PaidOrgs}} paid · {{index .Stats.OrgsByPlan "free"}} free</span>
      </div>
      <div class="admin-kpi">
        <span class="admin-kpi-label">Users / Members</span>
        <span class="admin-kpi-val">{{.Stats.TotalMembers}}</span>
        <span class="admin-kpi-sub">Unique member accounts</span>
      </div>
      <div class="admin-kpi">
        <span class="admin-kpi-label">Recorded Steps</span>
        <span class="admin-kpi-val">{{.Stats.TotalSteps}}</span>
        <span class="admin-kpi-sub">{{.Stats.StepsLast24h}} in 24h · {{.Stats.StepsLast31d}} in 31d</span>
      </div>
      <div class="admin-kpi">
        <span class="admin-kpi-label">Object Storage</span>
        <span class="admin-kpi-val" style="font-size:1.25rem;text-transform:uppercase">{{.StorageBackend}}</span>
        <span class="admin-kpi-sub" title="{{.StorageLocation}}" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">{{.Stats.PendingGC}} pending GC{{if .StorageLocation}} · {{.StorageLocation}}{{end}}</span>
      </div>
      <div class="admin-kpi">
        <span class="admin-kpi-label">Stripe Status</span>
        <span class="admin-kpi-val" style="font-size:1.1rem">{{.Stripe.StatusLabel}}</span>
        <span class="admin-kpi-sub">Pro: {{if .Stripe.ProPriceSet}}set{{else}}unset{{end}} · Team: {{if .Stripe.TeamPriceSet}}set{{else}}unset{{end}} · Ent: custom</span>
      </div>
    </div>
  </section>

  {{if .Msg}}
  <div class="admin-flash" role="status">
    {{.Msg}}
    {{if .LinkOut}} · <a href="{{.LinkOut}}" target="_blank" rel="noopener noreferrer"><strong>Open generated Stripe link ↗</strong></a>{{end}}
  </div>
  {{end}}
  {{if .Err}}
  <div class="admin-flash is-err" role="alert">{{.Err}}</div>
  {{end}}

  <section class="card">
    <h2>Open Perspective as User</h2>
    <p class="muted" style="margin:0 0 10px">Inspect Steps, Settings, Account, Billing, and step visibility exactly as another user sees them. Your real <code>@23step</code> session stays intact and you can exit perspective anytime from the top banner.</p>
    <form class="row" method="POST" action="/app/admin">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="action" value="perspective">
      <input type="hidden" name="return_tab" value="{{.Tab}}">
      <input name="email" type="email" list="known-emails" placeholder="user@company.com" required aria-label="Target user email" style="min-width:240px">
      <datalist id="known-emails">{{range .KnownEmails}}<option value="{{.}}">{{end}}</datalist>
      <input name="org_id" placeholder="Optional org_id" aria-label="Optional organization ID" style="width:170px">
      <select name="dest" aria-label="Landing page">
        <option value="/app/dashboard">Open /app/dashboard</option>
        <option value="/app/sessions">Open /app/sessions</option>
        <option value="/app/runs">Open /app/runs</option>
        <option value="/app/settings">Open /app/settings</option>
        <option value="/app/organization">Open /app/organization</option>
        <option value="/app/account">Open /app/account</option>
        <option value="/app/billing">Open /app/billing</option>
      </select>
      <label class="row muted" style="font-size:0.8rem"><input type="checkbox" name="create_if_missing" value="1"> Provision org if new</label>
      <button type="submit">Open user perspective</button>
    </form>
  </section>

  {{if eq .Tab "orgs"}}
  {{if .SelectedOrg}}
  <section class="card">
    <div class="steps-toolbar-top">
      <div>
        <p class="kicker">Org Inspector</p>
        <h2>{{.SelectedOrg.Org.Name}} <span class="badge">{{.SelectedOrg.Org.ID}}</span></h2>
        <p class="muted" style="margin:4px 0 0">Owner: <strong>{{.SelectedOrg.Org.OwnerEmail}}</strong>{{if .SelectedOrg.Org.PrimaryDomain}} · Domain: <strong>{{.SelectedOrg.Org.PrimaryDomain}}</strong>{{end}} · Seats: <strong>{{.SelectedOrg.EnabledSeats}} / {{.SelectedOrg.SeatLimitLabel}}</strong> · Runs (31d): <strong>{{.SelectedOrg.Steps31d}} / {{.SelectedOrg.RunsLimitLabel}}</strong> · Monthly AI credits: <strong>{{.SelectedOrg.AICreditsUsed}} / {{.SelectedOrg.AICreditsLimitLabel}}</strong> · Retention: <strong>{{.SelectedOrg.RetentionLabel}}</strong></p>
      </div>
      <div class="row">
        <form method="POST" action="/app/admin">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="perspective">
          <input type="hidden" name="email" value="{{.SelectedOrg.Org.OwnerEmail}}">
          <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
          <button type="submit" class="btn-sm">View as owner</button>
        </form>
        <a class="btn ghost btn-sm" href="/app/admin?tab=steps&amp;step_org={{.SelectedOrg.Org.ID}}">View org steps</a>
        <a class="btn ghost btn-sm" href="/app/admin?tab=orgs">Close inspector</a>
      </div>
    </div>

    <div class="admin-split" style="margin-top:14px">
      <div class="admin-subcard">
        <h3>Subscription &amp; Stripe Binding</h3>
        <form class="stack-sm" method="POST" action="/app/admin" data-admin-plan-form>
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="set_plan">
          <input type="hidden" name="return_tab" value="orgs">
          <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
          <div class="row">
            <label>Tier
              <select name="plan" aria-label="Subscription tier" data-admin-plan-select>
                {{range $.Plans}}<option value="{{.ID}}"{{if eq $.SelectedOrg.Org.Plan .ID}} selected{{end}}>{{.ID}} — {{.Name}}</option>{{end}}
              </select>
            </label>
            <label>Status
              <select name="status" aria-label="Subscription status">
                {{range $st := $.Statuses}}
                <option value="{{$st}}"{{if eq $.SelectedOrg.Org.PlanStatus $st}} selected{{end}}>{{$st}}</option>
                {{end}}
              </select>
            </label>
          </div>
          <div class="admin-ent-box" data-admin-ent-fields{{if ne .SelectedOrg.Org.Plan "enterprise"}} hidden{{end}}>
            <div class="admin-ent-head">
              <strong>Enterprise plan limits</strong>
              <span class="muted" style="font-size:0.76rem">Enter 0 for unlimited</span>
            </div>
            <div class="admin-ent-grid">
              <label class="admin-ent-field">Seats
                <input name="enterprise_seats" type="number" min="0" max="1000000" value="{{.SelectedOrg.Org.EnterpriseSeats}}" placeholder="0 = unlimited" aria-label="Enterprise seats"{{if ne .SelectedOrg.Org.Plan "enterprise"}} disabled{{end}}>
              </label>
              <label class="admin-ent-field">Runs / 31d
                <input name="enterprise_runs_per_month" type="number" min="0" max="100000000" value="{{.SelectedOrg.Org.EnterpriseRunsPerMonth}}" placeholder="0 = unlimited" aria-label="Enterprise runs per month"{{if ne .SelectedOrg.Org.Plan "enterprise"}} disabled{{end}}>
              </label>
              <label class="admin-ent-field">Monthly AI credits
                <input name="enterprise_ai_credits" type="number" min="0" max="100000000" value="{{.SelectedOrg.Org.EnterpriseAICredits}}" placeholder="0 = unlimited" aria-label="Enterprise monthly AI credits"{{if ne .SelectedOrg.Org.Plan "enterprise"}} disabled{{end}}>
              </label>
            </div>
          </div>
          <div class="row">
            <input name="stripe_customer" value="{{.SelectedOrg.Org.StripeCustomer}}" placeholder="cus_..." aria-label="Stripe customer ID">
            <input name="stripe_sub" value="{{.SelectedOrg.Org.StripeSub}}" placeholder="sub_..." aria-label="Stripe subscription ID">
          </div>
          <div class="row">
            <button type="submit" class="btn-sm">Save subscription</button>
          </div>
        </form>
        <div class="row">
          <form method="POST" action="/app/admin">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="action" value="sync_stripe">
            <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
            <button type="submit" class="ghost btn-xs">Sync from Stripe</button>
          </form>
          <form method="POST" action="/app/admin">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="action" value="reset_meters">
            <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
            <button type="submit" class="ghost btn-xs">Reset rate limits</button>
          </form>
          <form method="POST" action="/app/admin">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="action" value="purge_org">
            <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
            <button type="submit" class="ghost btn-xs danger-ghost">Run retention purge</button>
          </form>
        </div>
      </div>

      <div class="admin-subcard">
        <h3>Name, Retention &amp; Extra AI Credits</h3>
        <form class="row" method="POST" action="/app/admin">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="rename_org">
          <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
          <input name="org_name" value="{{.SelectedOrg.Org.Name}}" required aria-label="Organization name">
          <button type="submit" class="ghost btn-sm">Rename</button>
        </form>
        <form class="row" method="POST" action="/app/admin">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="set_retention">
          <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
          <input name="days" type="number" min="1" max="3650" value="{{if gt .SelectedOrg.RetentionDays 0}}{{.SelectedOrg.RetentionDays}}{{else}}30{{end}}" style="width:92px" aria-label="Retention days">
          <label class="row muted" style="font-size:0.82rem"><input type="checkbox" name="forever" value="1"{{if .SelectedOrg.Forever}} checked{{end}}> Forever</label>
          <button type="submit" class="ghost btn-sm">Set retention</button>
        </form>
        <p class="muted" style="margin:6px 0 0;font-size:0.82rem">AI credits: <strong>{{.SelectedOrg.AICreditsUsed}} / {{if eq .SelectedOrg.AICreditsLimit 0}}unlimited{{else}}{{.SelectedOrg.AICreditsLimit}}{{end}}</strong> monthly · <strong>{{.SelectedOrg.AICreditsExtra}}</strong> extra (never expire)</p>
        <form class="row" method="POST" action="/app/admin">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="adjust_credits">
          <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
          <input name="credits" type="number" min="-100000" max="100000" value="100" required style="width:92px" aria-label="Extra AI credits delta">
          <input name="note" placeholder="Reason (e.g. Support comp)" aria-label="Adjustment note">
          <button type="submit" class="ghost btn-sm">Adjust credits</button>
        </form>
        {{if .SelectedOrg.CreditPurchases}}
        <ul class="billing-addons" style="margin-top:8px">
          {{range .SelectedOrg.CreditPurchases}}
          <li>
            <span class="admin-mono">{{if .PackID}}{{.PackID}}{{else}}{{.Source}}{{end}}</span>
            <span class="badge{{if lt .Credits 0}} is-bad{{else}} is-paid{{end}}">{{if gt .Credits 0}}+{{end}}{{.Credits}} cr</span>
            <span class="muted">{{if .Note}}{{.Note}} · {{end}}{{.CreatedAt}}</span>
          </li>
          {{end}}
        </ul>
        {{end}}
      </div>
    </div>

    <div class="admin-subcard" style="margin-top:14px">
      <h3>Members ({{len .SelectedOrg.Members}}) — Click any member to open their perspective</h3>
      <form class="row" method="POST" action="/app/admin">
        <input type="hidden" name="csrf" value="{{$.CSRF}}">
        <input type="hidden" name="action" value="org_add_member">
        <input type="hidden" name="org_id" value="{{.SelectedOrg.Org.ID}}">
        <input name="email" type="email" placeholder="add-member@company.com" required aria-label="Member email">
        <button type="submit" class="btn-sm">Add member</button>
      </form>
      <div class="admin-table-wrap">
        <table class="admin-table">
          <thead><tr><th>Email</th><th>Role</th><th>Enabled</th><th>Version</th><th>Actions</th></tr></thead>
          <tbody>
            {{range $m := .SelectedOrg.Members}}
            <tr>
              <td class="admin-mono">{{$m.Email}}</td>
              <td><span class="badge">{{$m.Role}}</span></td>
              <td>{{if $m.Enabled}}<span class="badge is-paid">enabled</span>{{else}}<span class="badge is-bad">disabled</span>{{end}}</td>
              <td class="admin-mono">{{if $m.AppVersion}}<code>{{$m.AppVersion}}</code>{{else}}<span class="muted">—</span>{{end}}</td>
              <td>
                <div class="admin-actions">
                  <form method="POST" action="/app/admin">
                    <input type="hidden" name="csrf" value="{{$.CSRF}}">
                    <input type="hidden" name="action" value="perspective">
                    <input type="hidden" name="email" value="{{$m.Email}}">
                    <input type="hidden" name="org_id" value="{{$.SelectedOrg.Org.ID}}">
                    <button type="submit" class="btn-xs">Open perspective</button>
                  </form>
                  {{if ne $m.Role "owner"}}
                  <form method="POST" action="/app/admin">
                    <input type="hidden" name="csrf" value="{{$.CSRF}}">
                    <input type="hidden" name="action" value="org_toggle_member">
                    <input type="hidden" name="org_id" value="{{$.SelectedOrg.Org.ID}}">
                    <input type="hidden" name="email" value="{{$m.Email}}">
                    <input type="hidden" name="enabled" value="{{if $m.Enabled}}0{{else}}1{{end}}">
                    <button type="submit" class="ghost btn-xs">{{if $m.Enabled}}Disable{{else}}Enable{{end}}</button>
                  </form>
                  <form method="POST" action="/app/admin">
                    <input type="hidden" name="csrf" value="{{$.CSRF}}">
                    <input type="hidden" name="action" value="org_remove_member">
                    <input type="hidden" name="org_id" value="{{$.SelectedOrg.Org.ID}}">
                    <input type="hidden" name="email" value="{{$m.Email}}">
                    <button type="submit" class="ghost btn-xs danger-ghost">Remove</button>
                  </form>
                  {{end}}
                </div>
              </td>
            </tr>
            {{end}}
          </tbody>
        </table>
      </div>
    </div>
  </section>
  {{end}}

  <section class="card">
    <div class="steps-toolbar-top">
      <h2>All Organizations ({{len .Orgs}})</h2>
      <form class="row" method="GET" action="/app/admin">
        <input type="hidden" name="tab" value="orgs">
        <input name="org_q" value="{{.OrgFilter.Query}}" placeholder="Search name, id, email, domain, cus_..." aria-label="Search organizations" style="min-width:250px">
        <select name="plan" aria-label="Filter by plan">
          <option value="all"{{if or (eq .OrgFilter.Plan "") (eq .OrgFilter.Plan "all")}} selected{{end}}>All tiers</option>
          {{range .Plans}}<option value="{{.ID}}"{{if eq $.OrgFilter.Plan .ID}} selected{{end}}>{{.ID}}</option>{{end}}
        </select>
        <button type="submit" class="ghost btn-sm">Filter</button>
        {{if or .OrgFilter.Query (and (ne .OrgFilter.Plan "") (ne .OrgFilter.Plan "all"))}}<a class="btn ghost btn-sm" href="/app/admin?tab=orgs">Clear</a>{{end}}
      </form>
    </div>

    <details style="margin:12px 0">
      <summary class="muted" style="cursor:pointer;font-size:0.85rem;font-weight:600">+ Create new organization</summary>
      <form class="stack-sm" method="POST" action="/app/admin" style="margin-top:10px" data-admin-plan-form>
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="create_org">
        <div class="row">
          <input name="org_name" placeholder="Organization name" required aria-label="Organization name">
          <input name="owner_email" type="email" placeholder="owner@company.com" required aria-label="Owner email">
          <select name="plan" aria-label="Initial tier" data-admin-plan-select>
            {{range .Plans}}<option value="{{.ID}}">{{.ID}} — {{.Name}}</option>{{end}}
          </select>
          <button type="submit" class="btn-sm">Create organization</button>
        </div>
        <div class="admin-ent-box" data-admin-ent-fields hidden>
          <div class="admin-ent-head">
            <strong>Enterprise plan limits</strong>
            <span class="muted" style="font-size:0.76rem">Enter 0 for unlimited</span>
          </div>
          <div class="admin-ent-grid">
            <label class="admin-ent-field">Seats
              <input name="enterprise_seats" type="number" min="0" max="1000000" value="0" placeholder="0 = unlimited" aria-label="Initial Enterprise seats" disabled>
            </label>
            <label class="admin-ent-field">Runs / 31d
              <input name="enterprise_runs_per_month" type="number" min="0" max="100000000" value="0" placeholder="0 = unlimited" aria-label="Initial Enterprise runs per month" disabled>
            </label>
            <label class="admin-ent-field">Monthly AI credits
              <input name="enterprise_ai_credits" type="number" min="0" max="100000000" value="0" placeholder="0 = unlimited" aria-label="Initial Enterprise monthly AI credits" disabled>
            </label>
          </div>
        </div>
      </form>
    </details>

    <div class="admin-table-wrap" style="margin-top:12px">
      <table class="admin-table">
        <thead>
          <tr>
            <th>Organization</th>
            <th>Owner / Domain</th>
            <th>Members</th>
            <th>Steps (Total / 31d)</th>
            <th>Retention</th>
            <th>Subscription Tier</th>
            <th>Quick Actions</th>
          </tr>
        </thead>
        <tbody>
          {{range $row := .Orgs}}
          <tr>
            <td>
              <strong>{{$row.Org.Name}}</strong><br>
              <span class="admin-mono muted">{{$row.Org.ID}}</span>
            </td>
            <td>
              <span class="admin-mono">{{$row.Org.OwnerEmail}}</span>
              {{if $row.Org.PrimaryDomain}}<br><span class="badge">@{{$row.Org.PrimaryDomain}}</span>{{end}}
              {{if $row.Org.StripeCustomer}}<br><span class="admin-mono muted">{{$row.Org.StripeCustomer}}</span>{{end}}
            </td>
            <td>{{$row.EnabledMembers}} <span class="muted">/ {{$row.SeatLimitLabel}}</span>{{if ne $row.MemberCount $row.EnabledMembers}}<br><span class="admin-mono muted">{{$row.MemberCount}} total</span>{{end}}</td>
            <td>{{$row.StepCount}} <span class="muted">/ {{$row.Steps31d}}</span><br><span class="admin-mono muted">cap {{$row.RunsLimitLabel}}</span></td>
            <td>{{$row.RetentionLabel}}<br><span class="admin-mono muted">{{$row.CreditsLabel}}</span></td>
            <td>
              <div class="admin-actions">
                <form method="POST" action="/app/admin">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="set_plan">
                  <input type="hidden" name="return_tab" value="orgs">
                  <input type="hidden" name="org_id" value="{{$row.Org.ID}}">
                  <select name="plan" aria-label="Subscription tier for {{$row.Org.Name}}">
                    {{range $.Plans}}<option value="{{.ID}}"{{if eq $row.Org.Plan .ID}} selected{{end}}>{{.ID}}</option>{{end}}
                  </select>
                  <select name="status" aria-label="Subscription status for {{$row.Org.Name}}">
                    <option value="active"{{if eq $row.Org.PlanStatus "active"}} selected{{end}}>active</option>
                    <option value="trialing"{{if eq $row.Org.PlanStatus "trialing"}} selected{{end}}>trialing</option>
                    <option value="past_due"{{if eq $row.Org.PlanStatus "past_due"}} selected{{end}}>past_due</option>
                    <option value="canceled"{{if eq $row.Org.PlanStatus "canceled"}} selected{{end}}>canceled</option>
                  </select>
                  <button type="submit" class="btn-xs">Apply</button>
                </form>
              </div>
            </td>
            <td>
              <div class="admin-actions">
                <a class="btn ghost btn-xs" href="/app/admin?tab=orgs&amp;org={{$row.Org.ID}}">Inspect</a>
                <form method="POST" action="/app/admin">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="perspective">
                  <input type="hidden" name="email" value="{{$row.Org.OwnerEmail}}">
                  <input type="hidden" name="org_id" value="{{$row.Org.ID}}">
                  <button type="submit" class="ghost btn-xs">View as owner</button>
                </form>
                <a class="btn ghost btn-xs" href="/app/admin?tab=steps&amp;step_org={{$row.Org.ID}}">Steps</a>
              </div>
            </td>
          </tr>
          {{else}}
          <tr><td colspan="7" class="muted">No organizations match the current filter.</td></tr>
          {{end}}
        </tbody>
      </table>
    </div>
  </section>
  {{end}}

  {{if eq .Tab "steps"}}
  <section class="card">
    <div class="steps-toolbar-top">
      <h2>Global Steps Browser ({{len .Steps}})</h2>
      <form class="row" method="GET" action="/app/admin">
        <input type="hidden" name="tab" value="steps">
        <input name="step_q" value="{{.StepFilter.Query}}" placeholder="Search run_id, share_id, title, hostname, prompt..." aria-label="Search steps" style="min-width:220px">
        <input name="step_org" value="{{.StepFilter.OrgID}}" placeholder="org_id" aria-label="Filter by org ID" style="width:150px">
        <input name="owner" value="{{.StepFilter.OwnerEmail}}" placeholder="owner@email.com" aria-label="Filter by owner" style="width:180px">
        <select name="vis" aria-label="Filter by visibility">
          <option value="all"{{if or (eq .StepFilter.Visibility "") (eq .StepFilter.Visibility "all")}} selected{{end}}>All visibilities</option>
          <option value="private"{{if eq .StepFilter.Visibility "private"}} selected{{end}}>private</option>
          <option value="squad"{{if eq .StepFilter.Visibility "squad"}} selected{{end}}>squad</option>
          <option value="team"{{if eq .StepFilter.Visibility "team"}} selected{{end}}>team</option>
          <option value="org"{{if eq .StepFilter.Visibility "org"}} selected{{end}}>org</option>
          <option value="public"{{if eq .StepFilter.Visibility "public"}} selected{{end}}>public</option>
        </select>
        <select name="disc" aria-label="Filter by discoverability">
          <option value="all"{{if or (eq .StepFilter.Discoverability "") (eq .StepFilter.Discoverability "all")}} selected{{end}}>All discoverability</option>
          <option value="hidden"{{if eq .StepFilter.Discoverability "hidden"}} selected{{end}}>hidden</option>
          <option value="squad"{{if eq .StepFilter.Discoverability "squad"}} selected{{end}}>squad</option>
          <option value="team"{{if eq .StepFilter.Discoverability "team"}} selected{{end}}>team</option>
          <option value="org"{{if eq .StepFilter.Discoverability "org"}} selected{{end}}>org</option>
        </select>
        <button type="submit" class="ghost btn-sm">Filter</button>
        <a class="btn ghost btn-sm" href="/app/admin?tab=steps">Reset</a>
      </form>
    </div>

    <form id="bulk-steps-form" method="POST" action="/app/admin" style="margin-top:12px">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="action" value="delete_steps">
      <input type="hidden" name="return_tab" value="steps">
      <div class="bulk-bar" style="margin-bottom:10px">
        <span class="bulk-hint">Select steps below to delete both database metadata and GCS/local storage trees.</span>
        <button type="submit" class="bulk-btn">Delete selected steps</button>
      </div>
    </form>

    <div class="admin-table-wrap">
      <table class="admin-table">
        <thead>
          <tr>
            <th><input type="checkbox" aria-label="Select all steps" id="select-all-steps"></th>
            <th>Step / Prompt</th>
            <th>Org &amp; Owner</th>
            <th>Counts</th>
            <th>Visibility &amp; Listing</th>
            <th>Created</th>
            <th>Actions</th>
          </tr>
        </thead>
        <tbody>
          {{range $st := .Steps}}
          <tr>
            <td><input type="checkbox" name="step_id" value="{{$st.ID}}" form="bulk-steps-form" aria-label="Select step {{$st.ID}}"></td>
            <td>
              <strong>{{if $st.Name}}{{$st.Name}}{{else}}{{$st.ID}}{{end}}</strong><br>
              <span class="admin-mono muted">{{$st.ID}}{{if $st.ShareID}} · /s/{{$st.ShareID}}{{end}}{{if $st.SessionID}} · sess:{{$st.SessionID}}{{end}}</span>
            </td>
            <td>
              <a href="/app/admin?tab=orgs&amp;org={{$st.OrgID}}" class="admin-mono">{{$st.OrgID}}</a><br>
              <span class="admin-mono muted">{{$st.OwnerEmail}}{{if $st.Hostname}} · {{$st.Hostname}}{{end}}</span>
            </td>
            <td class="admin-mono">{{$st.FrameCount}}f · {{$st.CommandCount}}c · {{$st.EventCount}}e</td>
            <td><span class="badge">{{$st.Visibility}}</span> {{if $st.Discoverability}}<span class="badge">{{$st.Discoverability}}</span> {{end}}{{if not $st.Finalized}}<span class="badge is-warn">live</span>{{end}}</td>
            <td class="admin-mono muted">{{$st.CreatedAt}}</td>
            <td>
              <div class="admin-actions">
                {{if $st.ShareID}}<a class="btn ghost btn-xs" href="/s/{{$st.ShareID}}" target="_blank" rel="noopener">Open</a>{{end}}
                {{if $st.OwnerEmail}}
                <form method="POST" action="/app/admin">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="perspective">
                  <input type="hidden" name="email" value="{{$st.OwnerEmail}}">
                  <input type="hidden" name="org_id" value="{{$st.OrgID}}">
                  <input type="hidden" name="dest" value="{{if $st.ShareID}}/s/{{$st.ShareID}}{{else}}/app/steps{{end}}">
                  <button type="submit" class="ghost btn-xs">View as owner</button>
                </form>
                {{end}}
                <form method="POST" action="/app/admin">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="delete_step">
                  <input type="hidden" name="return_tab" value="steps">
                  <input type="hidden" name="step_id" value="{{$st.ID}}">
                  <button type="submit" class="ghost btn-xs danger-ghost">Delete</button>
                </form>
              </div>
            </td>
          </tr>
          {{else}}
          <tr><td colspan="7" class="muted">No steps match the current filter.</td></tr>
          {{end}}
        </tbody>
      </table>
    </div>
  </section>
  {{end}}

  {{if eq .Tab "storage"}}
  <section class="card">
    <div class="steps-toolbar-top">
      <div>
        <h2>GCS &amp; Object Storage Browser</h2>
        <p class="muted" style="margin:4px 0 0">Backend: <strong>{{.Objects.Backend}}</strong>{{if .Objects.Location}} · Bucket/Root: <code>{{.Objects.Location}}</code>{{end}} · Showing {{len .Objects.Objects}} object(s){{if gt .OrphanCount 0}} · <strong>{{.OrphanCount}} orphaned run object(s)</strong>{{end}}</p>
      </div>
      <div class="row">
        <form method="POST" action="/app/admin">
          <input type="hidden" name="csrf" value="{{.CSRF}}">
          <input type="hidden" name="action" value="sweep_gc">
          <input type="hidden" name="return_tab" value="storage">
          <button type="submit" class="ghost btn-sm">Sweep pending GC ({{len .CleanupItems}})</button>
        </form>
        {{if gt .OrphanCount 0}}
        <form method="POST" action="/app/admin">
          <input type="hidden" name="csrf" value="{{.CSRF}}">
          <input type="hidden" name="action" value="delete_orphan_gcs">
          <input type="hidden" name="return_tab" value="storage">
          <button type="submit" class="bad btn-sm">Delete {{.OrphanCount}} orphaned run objects</button>
        </form>
        {{end}}
      </div>
    </div>

    <div class="row" style="margin-top:12px">
      <form class="row" method="GET" action="/app/admin">
        <input type="hidden" name="tab" value="storage">
        <input name="prefix" value="{{.Objects.Prefix}}" placeholder="Prefix e.g. runs/, shares/, config/" aria-label="Object prefix" style="min-width:260px">
        <button type="submit" class="ghost btn-sm">List prefix</button>
      </form>
      <a class="btn ghost btn-xs" href="/app/admin?tab=storage">All</a>
      <a class="btn ghost btn-xs" href="/app/admin?tab=storage&amp;prefix=runs/">runs/</a>
      <a class="btn ghost btn-xs" href="/app/admin?tab=storage&amp;prefix=shares/">shares/</a>
      <a class="btn ghost btn-xs" href="/app/admin?tab=storage&amp;prefix=config/">config/</a>
    </div>

    <details style="margin-top:12px">
      <summary class="muted" style="cursor:pointer;font-size:0.84rem;font-weight:600">Delete objects by prefix</summary>
      <form class="row" method="POST" action="/app/admin" style="margin-top:10px">
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="delete_gcs_prefix">
        <input type="hidden" name="return_tab" value="storage">
        <input name="prefix" value="{{.Objects.Prefix}}" placeholder="runs/<run_id>/" required minlength="3" aria-label="Prefix to delete" style="min-width:260px">
        <label class="row muted" style="font-size:0.82rem"><input type="checkbox" name="confirm" value="yes" required> Confirm permanent prefix deletion</label>
        <button type="submit" class="bad btn-sm">Delete prefix</button>
      </form>
    </details>

    <form id="bulk-gcs-form" method="POST" action="/app/admin" style="margin-top:12px">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="action" value="delete_gcs_objects">
      <input type="hidden" name="return_tab" value="storage">
      <div class="bulk-bar" style="margin-bottom:10px">
        <span class="bulk-hint">Select storage items to permanently delete from {{.Objects.Backend}}.</span>
        <button type="submit" class="bulk-btn">Delete selected items</button>
      </div>
    </form>

    <div class="admin-table-wrap">
      <table class="admin-table">
        <thead>
          <tr>
            <th><input type="checkbox" aria-label="Select all objects" id="select-all-objs"></th>
            <th>Object Key</th>
            <th>Type</th>
            <th>Size</th>
            <th>Updated</th>
            <th>State</th>
            <th>Actions</th>
          </tr>
        </thead>
        <tbody>
          {{range $obj := .Objects.Objects}}
          <tr>
            <td><input type="checkbox" name="key" value="{{$obj.Key}}" form="bulk-gcs-form" aria-label="Select object {{$obj.Key}}"></td>
            <td class="admin-mono">{{$obj.Key}}</td>
            <td class="admin-mono muted">{{$obj.ContentType}}</td>
            <td class="admin-mono">{{bytes $obj.Size}}</td>
            <td class="admin-mono muted">{{$obj.UpdatedAt.Format "2006-01-02 15:04:05"}}</td>
            <td>
              {{if $obj.OrphanRun}}<span class="badge is-bad">orphan run</span>
              {{else if $obj.RunID}}<a class="badge" href="/app/admin?tab=steps&amp;step_q={{$obj.RunID}}">linked step</a>
              {{else}}<span class="badge">object</span>{{end}}
            </td>
            <td>
              <div class="admin-actions">
                <a class="btn ghost btn-xs" href="/app/admin/object?key={{urlquery $obj.Key}}" target="_blank" rel="noopener">Inspect</a>
                <form method="POST" action="/app/admin">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="delete_gcs_object">
                  <input type="hidden" name="return_tab" value="storage">
                  <input type="hidden" name="key" value="{{$obj.Key}}">
                  <button type="submit" class="ghost btn-xs danger-ghost">Delete</button>
                </form>
              </div>
            </td>
          </tr>
          {{else}}
          <tr><td colspan="7" class="muted">No objects found under this prefix.</td></tr>
          {{end}}
        </tbody>
      </table>
    </div>
    {{if .Objects.Truncated}}
    <p class="row" style="margin-top:12px">
      <a class="btn ghost btn-sm" href="/app/admin?tab=storage&amp;prefix={{urlquery .Objects.Prefix}}&amp;cursor={{urlquery .Objects.NextCursor}}">Next page →</a>
    </p>
    {{end}}
  </section>
  {{end}}

  {{if eq .Tab "billing"}}
  <section class="card">
    <div class="steps-toolbar-top">
      <div>
        <h2>Demo Requests ({{len .DemoRequests}})</h2>
        <p class="muted" style="margin:4px 0 0">Public questionnaires submitted from <a href="/demo"><code>/demo</code></a> (no sign-in required) alongside Google Calendar scheduling.</p>
      </div>
      <form class="row" method="GET" action="/app/admin">
        <input type="hidden" name="tab" value="billing">
        <select name="demo_status" aria-label="Filter demo requests by status">
          <option value="all"{{if or (eq .DemoStatusFilter "") (eq .DemoStatusFilter "all")}} selected{{end}}>All statuses</option>
          {{range $st := .DemoRequestStatuses}}<option value="{{$st}}"{{if eq $.DemoStatusFilter $st}} selected{{end}}>{{$st}}</option>{{end}}
        </select>
        <button type="submit" class="ghost btn-sm">Filter</button>
      </form>
    </div>

    <div class="admin-table-wrap" style="margin-top:12px">
      <table class="admin-table">
        <thead>
          <tr>
            <th>Contact &amp; Company</th>
            <th>Features of Interest</th>
            <th>AI Agents</th>
            <th>Goals &amp; Team Size</th>
            <th>Notes</th>
            <th>Status</th>
          </tr>
        </thead>
        <tbody>
          {{range $dr := .DemoRequests}}
          <tr>
            <td>
              <strong>{{$dr.ContactName}}</strong><br>
              <a class="admin-mono" href="mailto:{{$dr.WorkEmail}}">{{$dr.WorkEmail}}</a><br>
              {{if $dr.CompanyName}}<span>{{$dr.CompanyName}}</span>{{end}}{{if $dr.OrgID}} · <a class="admin-mono" href="/app/admin?tab=orgs&amp;org={{$dr.OrgID}}">{{$dr.OrgID}}</a>{{end}}{{if or $dr.CompanyName $dr.OrgID}}<br>{{end}}
              <span class="admin-mono muted">{{$dr.ID}} · {{$dr.CreatedAt}}</span>
            </td>
            <td>{{demoJoin "feature" $dr.Features $dr.FeaturesOther}}</td>
            <td>{{demoJoin "agent" $dr.Agents $dr.AgentsOther}}</td>
            <td>
              <div>{{demoJoin "use_case" $dr.UseCases $dr.UseCasesOther}}</div>
              {{if $dr.TeamSize}}<div class="muted" style="font-size:0.78rem;margin-top:4px">Team: {{demoLabel "team_size" $dr.TeamSize}}</div>{{end}}
            </td>
            <td>
              {{if $dr.Notes}}<p class="muted" style="margin:0;max-width:260px;white-space:pre-wrap;font-size:0.8rem">{{$dr.Notes}}</p>{{else}}<span class="muted">—</span>{{end}}
            </td>
            <td>
              <form class="stack-sm" method="POST" action="/app/admin">
                <input type="hidden" name="csrf" value="{{$.CSRF}}">
                <input type="hidden" name="action" value="demo_request_status">
                <input type="hidden" name="return_tab" value="billing">
                <input type="hidden" name="demo_request_id" value="{{$dr.ID}}">
                <select name="status" aria-label="Status for {{$dr.ID}}">
                  {{range $st := $.DemoRequestStatuses}}<option value="{{$st}}"{{if eq $dr.Status $st}} selected{{end}}>{{$st}}</option>{{end}}
                </select>
                <input name="admin_notes" value="{{$dr.AdminNotes}}" placeholder="Internal note..." aria-label="Internal notes for {{$dr.ID}}" style="min-width:140px">
                <button type="submit" class="btn-xs">Update</button>
              </form>
            </td>
          </tr>
          {{else}}
          <tr><td colspan="6" class="muted">No demo requests yet. Submissions from <code>/demo</code> appear here automatically.</td></tr>
          {{end}}
        </tbody>
      </table>
    </div>
  </section>

  <section class="card">
    <div class="steps-toolbar-top">
      <div>
        <h2>Enterprise Inquiries ({{len .EnterpriseInquiries}})</h2>
        <p class="muted" style="margin:4px 0 0">Requests submitted from <code>/app/billing/enterprise</code> with auto-attached workspace plan, seat, usage, and plugin context.</p>
      </div>
      <form class="row" method="GET" action="/app/admin">
        <input type="hidden" name="tab" value="billing">
        <select name="inquiry_status" aria-label="Filter inquiries by status">
          <option value="all"{{if or (eq .InquiryStatusFilter "") (eq .InquiryStatusFilter "all")}} selected{{end}}>All statuses</option>
          {{range $st := .InquiryStatuses}}<option value="{{$st}}"{{if eq $.InquiryStatusFilter $st}} selected{{end}}>{{$st}}</option>{{end}}
        </select>
        <button type="submit" class="ghost btn-sm">Filter</button>
      </form>
    </div>

    <div class="admin-table-wrap" style="margin-top:12px">
      <table class="admin-table">
        <thead>
          <tr>
            <th>Contact &amp; Org</th>
            <th>Workspace Snapshot</th>
            <th>Scale &amp; Agents</th>
            <th>Governance &amp; Needs</th>
            <th>Timeline &amp; Notes</th>
            <th>Status</th>
          </tr>
        </thead>
        <tbody>
          {{range $inq := .EnterpriseInquiries}}
          <tr>
            <td>
              <strong>{{$inq.ContactName}}</strong>{{if $inq.RoleTitle}} <span class="muted">· {{$inq.RoleTitle}}</span>{{end}}<br>
              <a class="admin-mono" href="mailto:{{$inq.WorkEmail}}">{{$inq.WorkEmail}}</a><br>
              <span>{{$inq.CompanyName}}</span> · <a class="admin-mono" href="/app/admin?tab=orgs&amp;org={{$inq.OrgID}}">{{$inq.OrgID}}</a><br>
              <span class="admin-mono muted">{{$inq.ID}} · {{$inq.CreatedAt}}</span>
            </td>
            <td class="admin-mono">
              <span class="badge">{{$inq.Snapshot.Plan}} ({{$inq.Snapshot.PlanStatus}})</span><br>
              <span>{{$inq.Snapshot.EnabledMembers}} / {{$inq.Snapshot.MemberCount}} members · {{$inq.Snapshot.TeamCount}} teams</span><br>
              <span>{{$inq.Snapshot.RunsLast31d}} runs/31d · {{$inq.Snapshot.AICreditsUsed}}{{if gt $inq.Snapshot.AICreditsLimit 0}}/{{$inq.Snapshot.AICreditsLimit}}{{end}} cr</span>
              {{if $inq.Snapshot.ActivePlugins}}<br><span class="muted">Plugins: {{joinStrings $inq.Snapshot.ActivePlugins ", "}}</span>{{end}}
            </td>
            <td>
              <strong>{{entLabel "seats" $inq.SeatsNeeded}}</strong>
              {{if $inq.MonthlyVolume}}<br><span class="muted">{{entLabel "volume" $inq.MonthlyVolume}}</span>{{end}}
              {{if $inq.CodingAgents}}<br><span class="muted">Agents: {{entJoin "agent" $inq.CodingAgents}}</span>{{end}}
            </td>
            <td>
              {{if $inq.Capabilities}}<div>{{entJoin "capability" $inq.Capabilities}}</div>{{end}}
              <div class="muted" style="font-size:0.78rem;margin-top:4px">
                {{if $inq.RetentionNeeds}}Retention: {{entLabel "retention" $inq.RetentionNeeds}}{{end}}
                {{if $inq.SSOProvider}} · SSO: {{entLabel "sso" $inq.SSOProvider}}{{end}}
                {{if $inq.DeploymentModel}} · Deploy: {{entLabel "deployment" $inq.DeploymentModel}}{{end}}
              </div>
            </td>
            <td>
              <strong>{{entLabel "timeline" $inq.Timeline}}</strong>
              {{if $inq.BillingPreference}}<br><span class="muted">{{entLabel "billing" $inq.BillingPreference}}</span>{{end}}
              {{if $inq.Notes}}<p class="muted" style="margin:6px 0 0;max-width:260px;white-space:pre-wrap;font-size:0.8rem">{{$inq.Notes}}</p>{{end}}
            </td>
            <td>
              <form class="stack-sm" method="POST" action="/app/admin">
                <input type="hidden" name="csrf" value="{{$.CSRF}}">
                <input type="hidden" name="action" value="enterprise_inquiry_status">
                <input type="hidden" name="return_tab" value="billing">
                <input type="hidden" name="inquiry_id" value="{{$inq.ID}}">
                <select name="status" aria-label="Status for {{$inq.ID}}">
                  {{range $st := $.InquiryStatuses}}<option value="{{$st}}"{{if eq $inq.Status $st}} selected{{end}}>{{$st}}</option>{{end}}
                </select>
                <input name="admin_notes" value="{{$inq.AdminNotes}}" placeholder="Internal note..." aria-label="Internal notes for {{$inq.ID}}" style="min-width:140px">
                <button type="submit" class="btn-xs">Update</button>
              </form>
            </td>
          </tr>
          {{else}}
          <tr><td colspan="6" class="muted">No Enterprise inquiries yet. Requests submitted from <code>/app/billing/enterprise</code> appear here automatically.</td></tr>
          {{end}}
        </tbody>
      </table>
    </div>
  </section>

  <section class="card">
    <h2>Stripe Configuration &amp; Tier Catalog</h2>
    <p class="muted" style="margin:0 0 12px">Webhook endpoint: <code>{{.Stripe.WebhookURL}}</code> · Secret Key: <strong>{{if .Stripe.SecretSet}}configured ({{.Stripe.Mode}}){{else}}missing (set STRIPE_SECRET_KEY){{end}}</strong> · Webhook Secret: <strong>{{if .Stripe.WebhookSet}}configured{{else}}missing (set STRIPE_WEBHOOK_SECRET){{end}}</strong></p>

    <div class="admin-table-wrap">
      <table class="admin-table">
        <thead>
          <tr>
            <th>Plan ID</th>
            <th>Name</th>
            <th>Runs / 31d</th>
            <th>Monthly Credits</th>
            <th>Default Retention</th>
            <th>Seats</th>
            <th>Key / Org RPM</th>
            <th>Stripe Price ID</th>
          </tr>
        </thead>
        <tbody>
          {{range $pl := .Stripe.CatalogEntries}}
          <tr>
            <td class="admin-mono"><strong>{{$pl.ID}}</strong></td>
            <td>{{$pl.Name}}</td>
            <td class="admin-mono">{{if eq $pl.RunsPerMonth 0}}custom{{else}}{{$pl.RunsPerMonth}}{{end}}</td>
            <td class="admin-mono">{{if eq $pl.AICreditsPerMonth 0}}custom{{else}}{{$pl.AICreditsPerMonth}}{{end}}</td>
            <td class="admin-mono">{{if $pl.UnlimitedRetention}}{{$pl.RetentionDays}}+d{{else}}{{$pl.RetentionDays}}d{{end}}</td>
            <td class="admin-mono">{{if eq $pl.Seats 0}}custom{{else}}{{$pl.Seats}}{{end}}</td>
            <td class="admin-mono">{{$pl.KeyRPM}} / {{$pl.OrgRPM}}</td>
            <td class="admin-mono">{{if $pl.CustomPricing}}<span class="badge">custom · from $12K/yr</span>{{else if $pl.StripePriceID}}<code>{{$pl.StripePriceID}}</code>{{else if eq $pl.ID "free"}}<span class="muted">—</span>{{else}}<span class="badge is-warn">unset</span>{{end}}</td>
          </tr>
          {{end}}
        </tbody>
      </table>
    </div>

    <div class="admin-subcard" style="margin-top:14px" data-admin-enterprise-panel>
      <div class="admin-ent-head">
        <h3 style="margin:0">Configure Enterprise Plan</h3>
        <span class="muted" style="font-size:0.8rem">Assign an organization to Enterprise and customize seats, runs / 31d, and monthly AI credits (enter 0 for unlimited).</span>
      </div>
      <form class="stack-sm" method="POST" action="/app/admin" data-admin-ent-config-form>
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="set_enterprise_plan">
        <input type="hidden" name="return_tab" value="billing">
        <div class="row">
          <label class="admin-ent-field" style="flex:2 1 260px">Organization
            <select name="org_id" aria-label="Enterprise organization" data-ent-org-select>
              {{range .Orgs}}<option value="{{.Org.ID}}" data-plan="{{.Org.Plan}}" data-status="{{.Org.PlanStatus}}" data-seats="{{.Org.EnterpriseSeats}}" data-runs="{{.Org.EnterpriseRunsPerMonth}}" data-credits="{{.Org.EnterpriseAICredits}}"{{if eq $.BillingEnterpriseTarget.ID .Org.ID}} selected{{end}}>{{.Org.Name}} ({{.Org.ID}} · {{.Org.Plan}})</option>{{end}}
            </select>
          </label>
          <label class="admin-ent-field" style="flex:0 1 160px">Status
            <select name="status" aria-label="Enterprise subscription status" data-ent-status>
              {{range $st := .Statuses}}<option value="{{$st}}"{{if eq $.BillingEnterpriseTarget.PlanStatus $st}} selected{{end}}>{{$st}}</option>{{end}}
            </select>
          </label>
        </div>
        <div class="admin-ent-grid">
          <label class="admin-ent-field">Seats
            <input name="enterprise_seats" type="number" min="0" max="1000000" value="{{.BillingEnterpriseTarget.EnterpriseSeats}}" placeholder="0 = unlimited" aria-label="Enterprise seats" data-ent-seats>
          </label>
          <label class="admin-ent-field">Runs / 31d
            <input name="enterprise_runs_per_month" type="number" min="0" max="100000000" value="{{.BillingEnterpriseTarget.EnterpriseRunsPerMonth}}" placeholder="0 = unlimited" aria-label="Enterprise runs per month" data-ent-runs>
          </label>
          <label class="admin-ent-field">Monthly AI credits
            <input name="enterprise_ai_credits" type="number" min="0" max="100000000" value="{{.BillingEnterpriseTarget.EnterpriseAICredits}}" placeholder="0 = unlimited" aria-label="Enterprise monthly AI credits" data-ent-credits>
          </label>
        </div>
        <div class="row">
          <button type="submit" class="btn-sm">Save Enterprise plan</button>
          <span class="muted" style="font-size:0.78rem">Sets the organization to Enterprise and applies the configured limits immediately.</span>
        </div>
      </form>
      {{if .EnterpriseOrgs}}
      <div class="admin-table-wrap" style="margin-top:6px">
        <table class="admin-table">
          <thead>
            <tr>
              <th>Enterprise Organization</th>
              <th>Status</th>
              <th>Seats</th>
              <th>Runs (31d)</th>
              <th>Monthly AI Credits</th>
              <th>Retention</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {{range $ent := .EnterpriseOrgs}}
            <tr>
              <td><strong>{{$ent.Org.Name}}</strong><br><span class="admin-mono muted">{{$ent.Org.ID}}</span></td>
              <td><span class="badge{{if $ent.Paid}} is-paid{{else}} is-warn{{end}}">{{$ent.Org.PlanStatus}}</span></td>
              <td class="admin-mono">{{$ent.EnabledMembers}} / {{$ent.SeatLimitLabel}}</td>
              <td class="admin-mono">{{$ent.Steps31d}} / {{$ent.RunsLimitLabel}}</td>
              <td class="admin-mono">{{$ent.CreditsLabel}}</td>
              <td class="admin-mono">{{$ent.RetentionLabel}}</td>
              <td><a class="btn ghost btn-xs" href="/app/admin?tab=orgs&amp;org={{$ent.Org.ID}}">Inspect</a></td>
            </tr>
            {{end}}
          </tbody>
        </table>
      </div>
      {{end}}
    </div>

    <div class="admin-subcard" style="margin-top:14px">
      <h3>Extra AI Credit Packs (One-Time Top-Ups)</h3>
      <div class="admin-table-wrap">
        <table class="admin-table">
          <thead>
            <tr>
              <th>Pack ID</th>
              <th>Name</th>
              <th>Credits</th>
              <th>Price (USD)</th>
              <th>Unit Rate</th>
              <th>Stripe Price ID</th>
            </tr>
          </thead>
          <tbody>
            {{range $pk := .Stripe.CreditPackEntries}}
            <tr>
              <td class="admin-mono"><strong>{{$pk.ID}}</strong></td>
              <td>{{$pk.Name}}</td>
              <td class="admin-mono">{{$pk.Credits}}</td>
              <td class="admin-mono">${{$pk.PriceUSD}}</td>
              <td class="admin-mono">{{$pk.UnitPriceNote}}</td>
              <td class="admin-mono">{{if $pk.StripePriceID}}<code>{{$pk.StripePriceID}}</code>{{else}}<span class="badge">inline price_data</span>{{end}}</td>
            </tr>
            {{end}}
          </tbody>
        </table>
      </div>
    </div>

    <div class="admin-subcard" style="margin-top:14px">
      <h3>Generate Checkout or Customer Portal Link for an Organization</h3>
      <form class="row" method="POST" action="/app/admin">
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="stripe_checkout_link">
        <input type="hidden" name="return_tab" value="billing">
        <select name="org_id" aria-label="Organization">
          {{range .Orgs}}<option value="{{.Org.ID}}">{{.Org.Name}} ({{.Org.ID}} · {{.Org.Plan}})</option>{{end}}
        </select>
        <select name="plan" aria-label="Target Stripe tier">
          <option value="pro">Pro</option>
          <option value="team">Team</option>
        </select>
        <button type="submit" class="btn-sm">Generate Checkout link</button>
      </form>
      <form class="row" method="POST" action="/app/admin">
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="stripe_portal_link">
        <input type="hidden" name="return_tab" value="billing">
        <select name="org_id" aria-label="Organization with Stripe customer">
          {{range .Orgs}}<option value="{{.Org.ID}}">{{.Org.Name}} ({{.Org.ID}}{{if .Org.StripeCustomer}} · {{.Org.StripeCustomer}}{{end}})</option>{{end}}
        </select>
        <button type="submit" class="ghost btn-sm">Generate Customer Portal link</button>
      </form>
    </div>
  </section>
  {{end}}

  {{if eq .Tab "audit"}}
  <section class="card">
    <div class="steps-toolbar-top">
      <h2>Platform Audit Log ({{len .Audits}})</h2>
      <form class="row" method="GET" action="/app/admin">
        <input type="hidden" name="tab" value="audit">
        <input name="audit_org" value="{{.AuditOrg}}" placeholder="Filter org_id" aria-label="Audit org ID" style="width:160px">
        <input name="audit_q" value="{{.AuditQ}}" placeholder="Search actor, tool, step_id..." aria-label="Search audit log" style="min-width:220px">
        <button type="submit" class="ghost btn-sm">Filter</button>
        <a class="btn ghost btn-sm" href="/app/admin?tab=audit">Reset</a>
      </form>
    </div>
    <div class="admin-table-wrap" style="margin-top:12px">
      <table class="admin-table">
        <thead>
          <tr><th>Time</th><th>Org</th><th>Actor</th><th>Action / Tool</th><th>Target / Step</th><th>Outcome</th><th>Bytes</th></tr>
        </thead>
        <tbody>
          {{range $a := .Audits}}
          <tr>
            <td class="admin-mono muted">{{$a.At}}</td>
            <td class="admin-mono"><a href="/app/admin?tab=orgs&amp;org={{$a.OrgID}}">{{$a.OrgID}}</a></td>
            <td class="admin-mono">{{$a.UserID}}</td>
            <td><span class="badge">{{$a.Tool}}</span></td>
            <td class="admin-mono muted">{{$a.StepID}}</td>
            <td class="admin-mono">{{$a.Outcome}}</td>
            <td class="admin-mono muted">{{$a.Bytes}}</td>
          </tr>
          {{else}}
          <tr><td colspan="7" class="muted">No audit entries match the current filter.</td></tr>
          {{end}}
        </tbody>
      </table>
    </div>
  </section>
  {{end}}
</main>
<script>
(function () {
  function bindSelectAll(toggleId, formId) {
    var box = document.getElementById(toggleId);
    if (!box) return;
    box.addEventListener("change", function () {
      var list = document.querySelectorAll('input[type="checkbox"][form="' + formId + '"]');
      for (var i = 0; i < list.length; i++) list[i].checked = box.checked;
    });
  }
  bindSelectAll("select-all-steps", "bulk-steps-form");
  bindSelectAll("select-all-objs", "bulk-gcs-form");

  var planForms = document.querySelectorAll("form[data-admin-plan-form]");
  for (var i = 0; i < planForms.length; i++) {
    (function (form) {
      var sel = form.querySelector("[data-admin-plan-select]");
      var box = form.querySelector("[data-admin-ent-fields]");
      if (!sel || !box) return;
      function sync() {
        var isEnt = sel.value === "enterprise";
        box.hidden = !isEnt;
        var inputs = box.querySelectorAll("input, select");
        for (var j = 0; j < inputs.length; j++) inputs[j].disabled = !isEnt;
      }
      sel.addEventListener("change", sync);
      sync();
    })(planForms[i]);
  }

  var entForm = document.querySelector("form[data-admin-ent-config-form]");
  if (entForm) {
    var orgSel = entForm.querySelector("[data-ent-org-select]");
    var stSel = entForm.querySelector("[data-ent-status]");
    var seatsIn = entForm.querySelector("[data-ent-seats]");
    var runsIn = entForm.querySelector("[data-ent-runs]");
    var creditsIn = entForm.querySelector("[data-ent-credits]");
    if (orgSel) {
      function syncEntOrg() {
        var opt = orgSel.options[orgSel.selectedIndex];
        if (!opt) return;
        if (seatsIn) seatsIn.value = opt.getAttribute("data-seats") || "0";
        if (runsIn) runsIn.value = opt.getAttribute("data-runs") || "0";
        if (creditsIn) creditsIn.value = opt.getAttribute("data-credits") || "0";
        if (stSel) {
          var plan = opt.getAttribute("data-plan") || "";
          var st = opt.getAttribute("data-status") || "active";
          stSel.value = (plan === "enterprise" && st) ? st : "active";
        }
      }
      orgSel.addEventListener("change", syncEntOrg);
    }
  }
})();
</script>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
