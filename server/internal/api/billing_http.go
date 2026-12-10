package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/tenant"
)

// safeBillingReturnPath validates an internal return path for post-checkout navigation,
// accepting standard app paths plus Marketplace/Plugin workspaces and plugin share links.
func safeBillingReturnPath(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if checked, ok := safeNext(raw); ok {
		return checked, true
	}
	if len(raw) > 2048 || !asciiOK(raw) {
		return "", false
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") {
		return "", false
	}
	pathPart, _, _ := strings.Cut(raw, "?")
	if strings.Contains(pathPart, "://") || strings.Contains(pathPart, "%") || strings.Contains(pathPart, "..") {
		return "", false
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.IsAbs() || u.Host != "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return "", false
	}
	if path.Clean(u.Path) != u.Path || strings.ContainsAny(u.RawQuery, "\\\r\n") {
		return "", false
	}
	allowed := u.Path == "/app/plugins" ||
		u.Path == "/app/marketplace" ||
		strings.HasPrefix(u.Path, "/app/marketplace/")
	if !allowed {
		for _, pref := range []string{"/c/", "/r/", "/l/", "/e/", "/d/", "/p/", "/b/", "/a/", "/t/", "/w/", "/f/", "/g/", "/n/", "/k/"} {
			if strings.HasPrefix(u.Path, pref) && strings.TrimPrefix(u.Path, pref) != "" {
				allowed = true
				break
			}
		}
	}
	if !allowed {
		return "", false
	}
	if u.RawQuery != "" {
		return u.Path + "?" + u.RawQuery, true
	}
	return u.Path, true
}

func (s *Server) billingPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	s.captureAttributionCookie(w, r)
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, accountReturnPath(r, "/app/billing")) {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to open billing")
		return
	}
	if !p.CanMintTokens() {
		if wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to open billing")
			return
		}
		s.writeGate(w, r, http.StatusForbidden, s.humanSignInRequired("manage billing"))
		return
	}
	s.renderBilling(w, r, p)
}

func (s *Server) stripeHTTPClient() *http.Client {
	if s.stripeClient != nil {
		return s.stripeClient
	}
	return http.DefaultClient
}

func (s *Server) priceForPlan(planID string) string {
	planID = strings.TrimSpace(planID)
	if planID == "pro" && strings.TrimSpace(s.stripePrice) != "" {
		return strings.TrimSpace(s.stripePrice)
	}
	return strings.TrimSpace(s.plans.Get(planID).StripePriceID)
}

func (s *Server) priceForPlanInterval(planID, interval string) string {
	planID = strings.TrimSpace(planID)
	if strings.EqualFold(strings.TrimSpace(interval), "annual") {
		if annual := strings.TrimSpace(s.plans.Get(planID).AnnualStripePriceID); annual != "" {
			return annual
		}
	}
	return s.priceForPlan(planID)
}

func formatIntWithCommas(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func formatCentsUSD(cents int, currency string) string {
	if cents <= 0 {
		return "Complimentary"
	}
	cur := strings.ToUpper(strings.TrimSpace(currency))
	sym := "$"
	if cur != "" && cur != "USD" {
		sym = cur + " "
	}
	if cents%100 == 0 {
		return fmt.Sprintf("%s%d", sym, cents/100)
	}
	return fmt.Sprintf("%s%.2f", sym, float64(cents)/100.0)
}

func (s *Server) creditPackLabel(packID, source, note string) string {
	if pack, ok := s.creditPacks.Get(packID); ok {
		return pack.Name
	}
	if strings.EqualFold(strings.TrimSpace(source), "admin") {
		if strings.TrimSpace(note) != "" {
			return strings.TrimSpace(note)
		}
		return "Admin adjustment"
	}
	if strings.TrimSpace(note) != "" {
		return strings.TrimSpace(note)
	}
	return "Extra AI Credits"
}

func (s *Server) applyCreditPackPurchase(ctx context.Context, ev billing.CreditPackPurchaseEvent) (newBalance int, applied bool, err error) {
	if !ev.Fulfillable || ev.Credits <= 0 {
		return 0, false, nil
	}
	orgID := strings.TrimSpace(ev.OrgID)
	if orgID == "" && strings.TrimSpace(ev.CustomerID) != "" {
		if found, ferr := s.accounts.OrgByStripeCustomer(ctx, ev.CustomerID); ferr == nil {
			orgID = found.ID
		}
	}
	if orgID == "" {
		return 0, false, nil
	}
	packName := "Extra AI Credits"
	if pack, ok := s.creditPacks.Get(ev.PackID); ok {
		packName = pack.Name
	}
	newBal, applied, err := s.accounts.AddOrgExtraCredits(ctx, tenant.CreditPurchase{
		OrgID:               orgID,
		PackID:              ev.PackID,
		Credits:             ev.Credits,
		AmountCents:         ev.AmountCents,
		Currency:            ev.Currency,
		Source:              "stripe",
		StripeSessionID:     ev.SessionID,
		StripePaymentIntent: ev.PaymentIntentID,
		StripeEventID:       ev.EventID,
		PurchasedBy:         ev.PurchasedBy,
		Note:                "Purchased " + packName,
	})
	if err != nil {
		return 0, false, err
	}
	// Link Stripe customer ID onto org if none was stored yet (e.g. Free-tier org buying credits),
	// keeping org.Plan, org.PlanStatus, and org.StripeSub completely untouched.
	if cid := strings.TrimSpace(ev.CustomerID); cid != "" {
		if org, oerr := s.accounts.Org(ctx, orgID); oerr == nil && strings.TrimSpace(org.StripeCustomer) == "" {
			_ = s.accounts.SetPlan(ctx, org.ID, org.Plan, org.PlanStatus, cid, org.StripeSub)
		}
	}
	if applied {
		actor := ev.PurchasedBy
		if actor == "" {
			actor = "stripe"
		}
		_ = s.accounts.Audit(ctx, tenant.Principal{OrgID: orgID, UserID: actor}, "credit_pack_purchased", ev.PackID, fmt.Sprintf("+%d->%d", ev.Credits, newBal), 0)
		s.notifyLive(orgID, "credits_updated", "")
	}
	return newBal, applied, nil
}

func (s *Server) syncCreditPackSessionOnReturn(ctx context.Context, org tenant.Org, sessionID string) (int, bool) {
	sessionID = strings.TrimSpace(sessionID)
	if strings.TrimSpace(s.stripeSecret) == "" || !strings.HasPrefix(sessionID, "cs_") {
		return 0, false
	}
	ev, isPack, err := billing.FetchCreditPackCheckoutSession(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, sessionID, s.creditPacks)
	if err != nil || !isPack || !ev.Fulfillable {
		return 0, false
	}
	// Strictly require session ownership by this org (never credit across tenants).
	if ev.OrgID != "" && ev.OrgID != org.ID {
		return 0, false
	}
	if ev.OrgID == "" && (ev.CustomerID == "" || ev.CustomerID != org.StripeCustomer) {
		return 0, false
	}
	ev.OrgID = org.ID
	_, applied, aerr := s.applyCreditPackPurchase(ctx, ev)
	if aerr != nil {
		log.Printf("billing return credit pack sync (org=%s session=%s): %v", org.ID, sessionID, aerr)
		return 0, false
	}
	return ev.Credits, applied
}

func (s *Server) renderBilling(w http.ResponseWriter, r *http.Request, p tenant.Principal) {
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	q := r.URL.Query()
	billingState := strings.TrimSpace(q.Get("billing"))
	var creditsAddedNow int
	if billingState == "credits_ok" {
		if sid := strings.TrimSpace(q.Get("session_id")); sid != "" {
			if added, applied := s.syncCreditPackSessionOnReturn(r.Context(), org, sid); applied && added > 0 {
				creditsAddedNow = added
				if refreshed, rerr := s.accounts.Org(r.Context(), p.OrgID); rerr == nil {
					org = refreshed
				}
			}
		}
	}

	plan := s.effectivePlan(org)
	since := time.Now().UTC().AddDate(0, 0, -31).Format(time.RFC3339)
	monthlyRuns, _ := s.accounts.CountRunsSince(r.Context(), org.ID, since)
	limitLabel := "unlimited"
	if plan.RunsPerMonth > 0 {
		limitLabel = strconv.Itoa(plan.RunsPerMonth)
	}
	returnNext := ""
	if rawNext := strings.TrimSpace(q.Get("next")); rawNext != "" {
		if checked, ok := safeBillingReturnPath(rawNext); ok && checked != "/app/billing" {
			returnNext = checked
		}
	}
	billingNotice := ""
	switch billingState {
	case "ok":
		billingNotice = "Checkout completed. Your subscription tier updates automatically as soon as Stripe confirms the session."
	case "updated":
		billingNotice = "Subscription updated. Unused time on your previous tier is credited automatically against your prorated invoice."
	case "cancel":
		billingNotice = "Checkout canceled. Your plan was not changed."
	case "credits_ok":
		if creditsAddedNow > 0 {
			billingNotice = fmt.Sprintf("Added %s extra AI credits! Purchased credits never expire and cover overflow automatically after your monthly plan allowance.", formatIntWithCommas(creditsAddedNow))
		} else if pack, ok := s.creditPacks.Get(q.Get("pack")); ok {
			billingNotice = fmt.Sprintf("%s purchase completed! Your non-expiring extra credits are added automatically as soon as Stripe confirms payment.", pack.Name)
		} else {
			billingNotice = "Extra AI credit purchase completed! Your non-expiring extra credits update automatically as soon as Stripe confirms payment."
		}
	case "credits_cancel":
		billingNotice = "Credit pack checkout canceled. No charge was made."
	case "credits_unlimited":
		billingNotice = "Your Enterprise plan already includes unlimited AI credits — no extra credit packs needed."
	case "no_customer":
		billingNotice = "No Stripe customer is linked to this organization yet. Choose a plan or buy an extra credit pack first."
	case "unconfigured":
		billingNotice = "Stripe billing is not configured for that tier on this server yet."
	}
	selectedPlan := strings.ToLower(strings.TrimSpace(q.Get("plan")))
	if selectedPlan != "pro" && selectedPlan != "team" {
		selectedPlan = ""
	}
	selectedInterval := "monthly"
	if strings.EqualFold(strings.TrimSpace(q.Get("interval")), "annual") {
		selectedInterval = "annual"
	}
	selectedPlanNotice := ""
	if selectedPlan != "" && !(org.Plan == selectedPlan && org.Paid()) {
		spec := s.plans.Get(selectedPlan)
		annualPriceReady := strings.TrimSpace(spec.AnnualStripePriceID) != ""
		switch {
		case selectedInterval == "annual" && annualPriceReady:
			selectedPlanNotice = fmt.Sprintf("Selected Annual %s (save 20%%). Continue to checkout below, or keep exploring the Free tier anytime.", spec.Name)
		case selectedInterval == "annual":
			annualTotal := (spec.MonthlyUSD * 12 * 80) / 100
			selectedPlanNotice = fmt.Sprintf("Selected Annual %s ($%d/year — save 20%%). Email support@23step.com for an instant annual invoice, or start monthly ($%d/month) below right away.", spec.Name, annualTotal, spec.MonthlyUSD)
		default:
			selectedPlanNotice = fmt.Sprintf("Selected %s ($%d/month). Upgrade below when ready, or start on Free (300 runs/month) right away.", spec.Name, spec.MonthlyUSD)
		}
	}
	type tierOption struct {
		ID         string
		Label      string
		Interval   string
		PriceReady bool
		Current    bool
		Ghost      bool
		Selected   bool
	}
	tierButton := func(id, name string) tierOption {
		current := org.Plan == id && org.Paid()
		isSelected := selectedPlan == id && !current
		useAnnual := isSelected && selectedInterval == "annual" && strings.TrimSpace(s.plans.Get(id).AnnualStripePriceID) != ""
		interval := "monthly"
		label := "Upgrade to " + name
		if useAnnual {
			interval = "annual"
			label = "Upgrade to " + name + " (Annual · Save 20%)"
		}
		ghost := current || (selectedPlan != "" && !isSelected)
		if org.Paid() {
			switch {
			case current:
				label = "Current: " + name
			case billing.PlanRank(id) < billing.PlanRank(org.Plan):
				label = "Downgrade to " + name
				ghost = true
			}
		}
		return tierOption{
			ID:         id,
			Label:      label,
			Interval:   interval,
			PriceReady: s.stripeSecret != "" && s.priceForPlanInterval(id, interval) != "",
			Current:    current,
			Ghost:      ghost,
			Selected:   isSelected,
		}
	}
	tiers := []tierOption{
		tierButton("pro", "Pro"),
		tierButton("team", "Team"),
	}
	seatsLabel := "custom"
	if plan.Seats > 0 {
		seatsLabel = strconv.Itoa(plan.Seats)
	}
	retCapLabel := strconv.Itoa(plan.MediaRetentionDays) + "d media / " + strconv.Itoa(plan.RetentionDays) + "d text"
	if plan.UnlimitedRetention {
		retCapLabel = strconv.Itoa(plan.RetentionDays) + "+ days / forever"
	}
	now := time.Now().UTC()
	aiCreditsUsed := org.EffectiveAICreditsUsed(now)
	aiCreditsUnlimited := plan.AICreditsPerMonth == 0
	aiCreditsLabel := strconv.Itoa(aiCreditsUsed) + " / " + strconv.Itoa(plan.AICreditsPerMonth)
	extraCredits := org.ExtraAICredits()
	extraCreditsLabel := formatIntWithCommas(extraCredits)
	totalCreditsLeft := org.TotalAICreditsRemaining(now)
	if aiCreditsUnlimited {
		aiCreditsLabel = strconv.Itoa(aiCreditsUsed) + " / unlimited"
		extraCreditsLabel = "Unlimited"
	}

	type creditPackView struct {
		ID            string
		Name          string
		CreditsLabel  string
		PriceUSD      int
		UnitPriceNote string
		Badge         string
		Featured      bool
		ButtonLabel   string
	}
	var creditPackViews []creditPackView
	for _, pk := range s.creditPacks.Ordered() {
		creditPackViews = append(creditPackViews, creditPackView{
			ID:            pk.ID,
			Name:          pk.Name,
			CreditsLabel:  formatIntWithCommas(pk.Credits),
			PriceUSD:      pk.PriceUSD,
			UnitPriceNote: pk.UnitPriceNote,
			Badge:         pk.Badge,
			Featured:      pk.ID == billing.CreditPack300ID,
			ButtonLabel:   fmt.Sprintf("Buy %s credits · $%d", formatIntWithCommas(pk.Credits), pk.PriceUSD),
		})
	}

	type creditPurchaseView struct {
		DateLabel    string
		Label        string
		CreditsLabel string
		IsNegative   bool
		AmountLabel  string
		PurchasedBy  string
	}
	var purchaseViews []creditPurchaseView
	if purchases, perr := s.accounts.ListOrgCreditPurchases(r.Context(), org.ID, 12); perr == nil {
		for _, item := range purchases {
			dateLbl := item.CreatedAt
			if t, terr := time.Parse(time.RFC3339, item.CreatedAt); terr == nil {
				dateLbl = t.UTC().Format("Jan 2, 2006")
			} else if t, terr := time.Parse(time.RFC3339Nano, item.CreatedAt); terr == nil {
				dateLbl = t.UTC().Format("Jan 2, 2006")
			}
			crLbl := "+" + formatIntWithCommas(item.Credits)
			if item.Credits < 0 {
				crLbl = formatIntWithCommas(item.Credits)
			}
			purchaseViews = append(purchaseViews, creditPurchaseView{
				DateLabel:    dateLbl,
				Label:        s.creditPackLabel(item.PackID, item.Source, item.Note),
				CreditsLabel: crLbl,
				IsNegative:   item.Credits < 0,
				AmountLabel:  formatCentsUSD(item.AmountCents, item.Currency),
				PurchasedBy:  item.PurchasedBy,
			})
		}
	}

	type billingAddonView struct {
		Name        string
		StatusLabel string
		QuotaLabel  string
		Href        string
		Tooltip     string
	}
	var addons []billingAddonView
	isEntAdmin := s.accounts.IsEnterpriseAdmin(r.Context(), p)
	if subs, serr := s.accounts.ListOrgPluginSubscriptions(r.Context(), org.ID); serr == nil {
		for _, sub := range subs {
			if !sub.Active(now) {
				continue
			}
			spec, ok := s.plugins.Resolve(sub.PluginID)
			if ok && spec.IsBundle {
				continue
			}
			if ok && spec.EnterpriseAdminOnly && !isEntAdmin {
				continue
			}
			if ok && spec.PaidPlanOnly && !s.codeStampAllowedForOrg(r.Context(), org.ID) {
				continue
			}
			name := sub.PluginID
			tip := name + " — Open in Plugins"
			stLbl := "Active"
			quotaLbl := ""
			hasStripeSub := (!ok || !spec.IsFirstParty()) && strings.TrimSpace(sub.StripeSub) != ""
			if ok {
				if spec.Free {
					name = spec.Name
					stLbl = "Free"
					quotaLbl = "0 AI credits · included on every plan"
				} else if spec.PaidPlanOnly {
					name = spec.Name
					stLbl = "Included"
					quotaLbl = "0 AI credits · included on Pro, Team & Enterprise"
				} else if spec.IsFirstParty() {
					cr := spec.CreditCost
					if cr <= 0 {
						cr = 1
					}
					name = spec.Name
					stLbl = "Included"
					if spec.EnterpriseAdminOnly {
						stLbl = "Enterprise Admin Only"
					} else if spec.EnterpriseOnly {
						stLbl = "Enterprise Governance"
					}
					if cr == 1 {
						quotaLbl = "1 AI credit / run (shared monthly pool)"
					} else {
						quotaLbl = strconv.Itoa(cr) + " AI credits / run (shared monthly pool)"
					}
				} else {
					name = spec.Name + " ($" + strconv.Itoa(spec.MonthlyUSD) + "/mo)"
					if hasStripeSub && sub.CancelAtPeriodEnd {
						stLbl = "Cancels at period end"
					}
					quotaLbl = strconv.Itoa(sub.EffectiveUsedDocs(now)) + " / " + strconv.Itoa(sub.IncludedMonthlyDocs) + " included this month"
				}
				if strings.TrimSpace(spec.Tagline) != "" {
					tip = spec.Name + " — " + strings.TrimSpace(spec.Tagline)
				}
			}
			addons = append(addons, billingAddonView{
				Name:        name,
				StatusLabel: stLbl,
				QuotaLabel:  quotaLbl,
				Href:        "/app/marketplace/" + sub.PluginID,
				Tooltip:     tip,
			})
		}
	}
	var latestEnterprise *tenant.EnterpriseInquiry
	if inq, found, lerr := s.accounts.LatestEnterpriseInquiry(r.Context(), org.ID); lerr == nil && found {
		cp := inq
		latestEnterprise = &cp
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	if err := billingPageTmpl.Execute(w, map[string]any{
		"Org":                     org,
		"Plan":                    plan.Name,
		"MonthlyRuns":             monthlyRuns,
		"RunsLimitLabel":          limitLabel,
		"AICreditsLabel":          aiCreditsLabel,
		"AICreditsUnlimited":      aiCreditsUnlimited,
		"ExtraCredits":            extraCredits,
		"ExtraCreditsLabel":       extraCreditsLabel,
		"TotalCreditsLeft":        formatIntWithCommas(totalCreditsLeft),
		"CreditPacks":             creditPackViews,
		"CreditPurchases":         purchaseViews,
		"ReturnNext":              returnNext,
		"SeatsLimitLabel":         seatsLabel,
		"RetentionCapLabel":       retCapLabel,
		"Tiers":                   tiers,
		"BillingNotice":           billingNotice,
		"SelectedPlanNotice":      selectedPlanNotice,
		"HasStripeCustomer":       org.StripeCustomer != "",
		"Addons":                  addons,
		"LatestEnterpriseInquiry": latestEnterprise,
		"Header":                  s.pageHeader(r, "billing"),
	}); err != nil {
		log.Printf("billing page: %v", err)
	}
}

var billingPageTmpl = template.Must(template.New("billing").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Billing · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap stack">
<section class="card">
<div class="steps-toolbar-top">
<div>
<h1>Billing</h1>
<p>{{.Org.Name}} · {{.Org.OwnerEmail}} · plan {{.Plan}}</p>
</div>
<div class="row">
<a class="btn ghost btn-sm" href="/app/account">Account &amp; API keys →</a>
</div>
</div>
</section>
<section class="card"><h2>Subscription &amp; plan</h2>
<p class="muted"><strong>V2</strong> — shared AI plugin credits, decoupled media/text retention, and 1-click 1st-party plugins. Monthly plan credits reset on the 1st of each month (UTC) with zero automatic overage fees: standard runs use 1 credit (including on-demand ADR), deep scans (Aegis, TestForge, Skilled) use 2 credits, and CodeStamp is included on Pro, Team, and Enterprise plans (0 credits; requires a 23step account to stamp and view). Need extra capacity? Buy non-expiring credit packs below anytime.</p>
{{if .BillingNotice}}<p class="billing-notice" role="status">{{.BillingNotice}}{{if .ReturnNext}} <a href="{{.ReturnNext}}">Continue →</a>{{end}}</p>{{end}}
{{if .SelectedPlanNotice}}<p class="billing-notice" role="status" data-selected-plan-notice>{{.SelectedPlanNotice}}</p>{{end}}
<div class="billing-stats" aria-label="Plan status and limits">
<div class="billing-stat"><span class="billing-stat-label">Status</span><strong class="billing-stat-val">{{.Org.PlanStatus}}</strong></div>
<div class="billing-stat"><span class="billing-stat-label">Runs (last 31d)</span><strong class="billing-stat-val">{{.MonthlyRuns}} / {{.RunsLimitLabel}}</strong></div>
<div class="billing-stat"><span class="billing-stat-label">AI credits (month)</span><strong class="billing-stat-val">{{.AICreditsLabel}}</strong></div>
<div class="billing-stat"><span class="billing-stat-label">Extra AI credits</span><strong class="billing-stat-val">{{.ExtraCreditsLabel}}</strong>{{if not .AICreditsUnlimited}}<span class="billing-stat-sub">Never expire · {{.TotalCreditsLeft}} total left</span>{{end}}</div>
<div class="billing-stat"><span class="billing-stat-label">Seats</span><strong class="billing-stat-val">{{.SeatsLimitLabel}}</strong></div>
<div class="billing-stat"><span class="billing-stat-label">Retention</span><strong class="billing-stat-val">{{.RetentionCapLabel}}</strong></div>
</div>
{{if .HasStripeCustomer}}<p class="muted">Stripe customer linked · Manage invoices, payment methods, and renewals in the Billing portal.</p>{{end}}
{{if .LatestEnterpriseInquiry}}<p class="billing-notice" role="status">Enterprise request on file (<code>{{.LatestEnterpriseInquiry.ID}}</code> · status <strong>{{.LatestEnterpriseInquiry.Status}}</strong>). <a href="/app/billing/enterprise?sent={{.LatestEnterpriseInquiry.ID}}">View confirmation</a> or <a href="/app/billing/enterprise">update request →</a></p>{{end}}
<div class="row">
{{range .Tiers}}<form method="POST" action="/billing/checkout"><input type="hidden" name="plan" value="{{.ID}}">{{if eq .Interval "annual"}}<input type="hidden" name="interval" value="annual">{{end}}<button class="{{if .Ghost}}ghost{{end}}{{if .Selected}} billing-tier-selected{{end}}" type="submit">{{.Label}}</button></form>{{end}}
<a class="btn ghost" href="/app/billing/enterprise">Enterprise (from $12K/yr) · Talk to us</a>
<form method="POST" action="/billing/portal"><button class="ghost" type="submit">Billing portal</button></form>
</div>
<p class="muted">Questions about billing, invoices, or Enterprise plans? Email <a href="mailto:support@23step.com">support@23step.com</a>.</p>
</section>
<section class="card" id="extra-credits" data-extra-credits>
<div class="billing-credits-head">
<div>
<h2>Extra AI credits</h2>
<p class="muted">One-time top-up packs that <strong>never expire</strong> and roll over month to month. Your monthly plan allowance always burns first; extra credits cover overflow automatically across every enabled 1st-party plugin.</p>
</div>
{{if not .AICreditsUnlimited}}<span class="billing-extra-pill">{{.ExtraCreditsLabel}} extra credit{{if ne .ExtraCredits 1}}s{{end}}</span>{{end}}
</div>
{{if .AICreditsUnlimited}}
<p class="muted">Your <strong>{{.Plan}}</strong> plan includes unlimited AI plugin credits — extra credit top-up packs are not needed.</p>
{{else}}
<div class="billing-credit-packs" role="list" aria-label="Extra AI credit packs">
{{range .CreditPacks}}
<article class="billing-pack-card{{if .Featured}} is-featured{{end}}" role="listitem" data-credit-pack="{{.ID}}">
<div class="billing-pack-top">
<strong class="billing-pack-credits">{{.CreditsLabel}} credits</strong>
{{if .Badge}}<span class="billing-pack-badge">{{.Badge}}</span>{{end}}
</div>
<div class="billing-pack-price"><strong>${{.PriceUSD}}</strong><span>one-time</span></div>
<p class="billing-pack-meta">{{.UnitPriceNote}} · Never expire</p>
<form method="POST" action="/billing/credits/checkout">
<input type="hidden" name="pack" value="{{.ID}}">
{{if $.ReturnNext}}<input type="hidden" name="next" value="{{$.ReturnNext}}">{{end}}
<button{{if not .Featured}} class="ghost"{{end}} type="submit">{{.ButtonLabel}}</button>
</form>
</article>
{{end}}
</div>
{{end}}
{{if .CreditPurchases}}
<div class="billing-credit-history">
<h3>Recent credit purchases &amp; grants</h3>
<ul class="billing-addons">
{{range .CreditPurchases}}
<li>
<strong>{{.Label}}</strong>
<span class="badge{{if .IsNegative}} is-bad{{else}} is-paid{{end}}">{{.CreditsLabel}} credits</span>
<span class="muted">{{.AmountLabel}}{{if .PurchasedBy}} · {{.PurchasedBy}}{{end}} · {{.DateLabel}}</span>
</li>
{{end}}
</ul>
</div>
{{end}}
</section>
<section class="card"><h2>Marketplace add-ons</h2>
<p class="muted">All 1st-party 23step plugins are included in your plan via shared monthly AI credits (zero extra subscription). Separate add-on billing only applies to paid 3rd-party plugins.</p>
{{if .Addons}}<ul class="billing-addons">{{range .Addons}}<li><strong><a href="{{.Href}}" title="{{.Tooltip}}" data-plugin-tip="{{.Tooltip}}">{{.Name}}</a></strong><span class="badge">{{.StatusLabel}}</span><span class="muted">{{.QuotaLabel}}</span></li>{{end}}</ul>{{else}}<p class="muted">No plugins enabled yet.</p>{{end}}
<div class="row"><a class="btn ghost" href="/app/plugins" title="Plugins — Open your enabled plugin workspaces" data-plugin-tip="Plugins — Open your enabled plugin workspaces">Open Plugins</a><a class="btn ghost" href="/app/marketplace" title="Marketplace — Enable or disable plugins and view AI credits" data-plugin-tip="Marketplace — Enable or disable plugins and view AI credits">Open Marketplace</a></div>
</section>
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

func (s *Server) allowedTierPriceIDs() []string {
	var out []string
	for _, id := range []string{"pro", "team"} {
		if p := s.priceForPlan(id); p != "" {
			out = append(out, p)
		}
		if ap := strings.TrimSpace(s.plans.Get(id).AnnualStripePriceID); ap != "" {
			out = append(out, ap)
		}
	}
	return out
}

// planCheckoutOrUpdateURL routes already-subscribed orgs to an in-place Stripe Billing Portal
// subscription_update_confirm session (prorating unused time instead of creating a duplicate
// subscription), and routes unsubscribed orgs to Stripe Checkout.
func (s *Server) planCheckoutOrUpdateURL(ctx context.Context, org tenant.Org, cusEmail, plan, interval, baseURL string) (string, string, error) {
	price := s.priceForPlanInterval(plan, interval)
	if strings.TrimSpace(s.stripeSecret) == "" || price == "" {
		return "", "", errors.New("billing is not configured")
	}
	baseURL = strings.TrimRight(baseURL, "/")

	if org.Paid() {
		cusID := strings.TrimSpace(org.StripeCustomer)
		subID := strings.TrimSpace(org.StripeSub)
		if cusID == "" && subID == "" && strings.TrimSpace(cusEmail) != "" {
			if found, lerr := billing.FindCustomerByEmail(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, cusEmail); lerr == nil && found != "" {
				cusID = found
			}
		}
		if cusID != "" || subID != "" {
			activeSub, found, lerr := billing.FindActiveSubscription(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, cusID, subID)
			if lerr != nil {
				return "", "", lerr
			}
			if found {
				if activeSub.CustomerID != "" && (org.StripeCustomer != activeSub.CustomerID || org.StripeSub != activeSub.SubscriptionID) {
					_ = s.accounts.SetPlan(ctx, org.ID, org.Plan, org.PlanStatus, activeSub.CustomerID, activeSub.SubscriptionID)
				}
				// Already on the exact price, multi-item, or managed by an existing schedule: open Portal directly.
				if activeSub.CurrentPriceID == price || activeSub.HasSchedule || activeSub.ItemID == "" {
					portalURL, perr := billing.PortalURL(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, activeSub.CustomerID, baseURL+"/app/billing")
					if perr != nil {
						return "", "", perr
					}
					return portalURL, "portal", nil
				}
				updateURL, uerr := billing.SubscriptionUpdateSession(s.stripeHTTPClient(), billing.SubscriptionUpdateParams{
					Secret:           s.stripeSecret,
					APIBase:          s.stripeAPI,
					CustomerID:       activeSub.CustomerID,
					SubscriptionID:   activeSub.SubscriptionID,
					ItemID:           activeSub.ItemID,
					TargetPriceID:    price,
					Quantity:         activeSub.Quantity,
					AllowedPriceIDs:  s.allowedTierPriceIDs(),
					ReturnURL:        baseURL + "/app/billing",
					AfterRedirectURL: baseURL + "/app/billing?billing=updated",
				})
				if uerr == nil {
					return updateURL, "update", nil
				}
				log.Printf("billing subscription update confirm fallback to portal (org=%s sub=%s): %v", org.ID, activeSub.SubscriptionID, uerr)
				portalURL, perr := billing.PortalURL(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, activeSub.CustomerID, baseURL+"/app/billing")
				if perr != nil {
					return "", "", uerr
				}
				return portalURL, "portal", nil
			}
		}
	}

	checkoutURL, err := billing.CheckoutSession(s.stripeHTTPClient(), billing.CheckoutParams{
		Secret:        s.stripeSecret,
		APIBase:       s.stripeAPI,
		PriceID:       price,
		Plan:          plan,
		OrgID:         org.ID,
		CustomerID:    org.StripeCustomer,
		CustomerEmail: cusEmail,
		SuccessURL:    baseURL + "/app/billing?billing=ok",
		CancelURL:     baseURL + "/app/billing?billing=cancel",
		AutomaticTax:  s.stripeAutoTax,
	})
	if err != nil {
		return "", "", err
	}
	return checkoutURL, "checkout", nil
}

func (s *Server) billingCheckout(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in session is required for billing")
		return
	}
	plan := "pro"
	interval := "monthly"
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			Plan     string `json:"plan"`
			Interval string `json:"interval"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err == nil {
			if strings.TrimSpace(body.Plan) != "" {
				plan = strings.ToLower(strings.TrimSpace(body.Plan))
			}
			if strings.EqualFold(strings.TrimSpace(body.Interval), "annual") {
				interval = "annual"
			}
		}
	} else if err := r.ParseForm(); err == nil {
		if strings.TrimSpace(r.FormValue("plan")) != "" {
			plan = strings.ToLower(strings.TrimSpace(r.FormValue("plan")))
		}
		if strings.EqualFold(strings.TrimSpace(r.FormValue("interval")), "annual") {
			interval = "annual"
		}
	}
	if plan != "pro" && plan != "team" {
		writeErr(w, http.StatusBadRequest, "unsupported checkout plan")
		return
	}
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	cusEmail := org.OwnerEmail
	if cusEmail == "" {
		cusEmail = p.Email
	}
	targetURL, mode, err := s.planCheckoutOrUpdateURL(r.Context(), org, cusEmail, plan, interval, s.appBase(r))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "billing is not configured")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]string{"url": targetURL, "plan": plan, "mode": mode})
		return
	}
	http.Redirect(w, r, targetURL, http.StatusSeeOther)
}

func (s *Server) creditPackCheckoutURL(org tenant.Org, cusEmail, purchasedBy string, pack billing.CreditPack, baseURL, nextPath string) (string, error) {
	if strings.TrimSpace(s.stripeSecret) == "" {
		return "", errors.New("billing is not configured")
	}
	baseURL = strings.TrimRight(baseURL, "/")
	successURL := baseURL + "/app/billing?billing=credits_ok&pack=" + url.QueryEscape(pack.ID) + "&session_id={CHECKOUT_SESSION_ID}"
	cancelURL := baseURL + "/app/billing?billing=credits_cancel"
	if nextPath != "" {
		if checked, ok := safeBillingReturnPath(nextPath); ok && checked != "/app/billing" {
			successURL += "&next=" + url.QueryEscape(checked)
			cancelURL += "&next=" + url.QueryEscape(checked)
		}
	}
	return billing.CreditPackCheckoutSession(s.stripeHTTPClient(), billing.CreditPackCheckoutParams{
		Secret:        s.stripeSecret,
		APIBase:       s.stripeAPI,
		Pack:          pack,
		OrgID:         org.ID,
		CustomerID:    org.StripeCustomer,
		CustomerEmail: cusEmail,
		PurchasedBy:   purchasedBy,
		SuccessURL:    successURL,
		CancelURL:     cancelURL,
		AutomaticTax:  s.stripeAutoTax,
	})
}

func (s *Server) billingCreditsCheckout(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in session is required for billing")
		return
	}
	var rawPack, nextPath string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			Pack string `json:"pack"`
			Next string `json:"next"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err == nil {
			rawPack = strings.TrimSpace(body.Pack)
			nextPath = strings.TrimSpace(body.Next)
		}
	} else if err := r.ParseForm(); err == nil {
		rawPack = strings.TrimSpace(r.FormValue("pack"))
		nextPath = strings.TrimSpace(r.FormValue("next"))
	}
	pack, ok := s.creditPacks.Get(rawPack)
	if !ok {
		writeErr(w, http.StatusBadRequest, "unsupported credit pack")
		return
	}
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if org.PlanAICreditLimit() == 0 {
		if wantsHTML(r) && !wantsJSON(r) {
			http.Redirect(w, r, "/app/billing?billing=credits_unlimited", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusBadRequest, "enterprise plans already include unlimited AI credits")
		return
	}
	cusEmail := org.OwnerEmail
	if cusEmail == "" {
		cusEmail = p.Email
	}
	purchasedBy := p.Email
	if purchasedBy == "" {
		purchasedBy = org.OwnerEmail
	}
	targetURL, err := s.creditPackCheckoutURL(org, cusEmail, purchasedBy, pack, s.appBase(r), nextPath)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "billing is not configured")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"url":       targetURL,
			"pack":      pack.ID,
			"credits":   pack.Credits,
			"price_usd": pack.PriceUSD,
		})
		return
	}
	http.Redirect(w, r, targetURL, http.StatusSeeOther)
}

func (s *Server) billingPortal(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in session is required for billing")
		return
	}
	if strings.TrimSpace(s.stripeSecret) == "" {
		writeErr(w, http.StatusServiceUnavailable, "billing is not configured")
		return
	}
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	customerID := strings.TrimSpace(org.StripeCustomer)
	if customerID == "" {
		lookupEmail := org.OwnerEmail
		if lookupEmail == "" {
			lookupEmail = p.Email
		}
		if found, lerr := billing.FindCustomerByEmail(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, lookupEmail); lerr == nil && found != "" {
			customerID = found
			_ = s.accounts.SetPlan(r.Context(), org.ID, org.Plan, org.PlanStatus, customerID, org.StripeSub)
		}
	}
	if customerID == "" {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/billing?billing=no_customer", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusServiceUnavailable, "open the Stripe customer portal from the dashboard once a customer exists")
		return
	}
	portalURL, err := billing.PortalURL(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, customerID, s.appBase(r)+"/app/billing")
	if err != nil {
		lookupEmail := org.OwnerEmail
		if lookupEmail == "" {
			lookupEmail = p.Email
		}
		if found, lerr := billing.FindCustomerByEmail(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, lookupEmail); lerr == nil && found != "" && found != customerID {
			if retryURL, rerr := billing.PortalURL(s.stripeHTTPClient(), s.stripeSecret, s.stripeAPI, found, s.appBase(r)+"/app/billing"); rerr == nil {
				_ = s.accounts.SetPlan(r.Context(), org.ID, org.Plan, org.PlanStatus, found, "")
				portalURL = retryURL
				err = nil
			}
		}
	}
	if err != nil {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/billing?billing=no_customer", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusServiceUnavailable, "billing portal is unavailable")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]string{"url": portalURL})
		return
	}
	http.Redirect(w, r, portalURL, http.StatusSeeOther)
}

func (s *Server) handleCreditPackWebhook(ctx context.Context, body []byte) (handled bool, creditsAdded int, extraBalance int, err error) {
	ev, isPack, err := billing.ApplyCreditPackEvent(body, s.creditPacks)
	if err != nil {
		return false, 0, 0, err
	}
	if !isPack {
		return false, 0, 0, nil
	}
	bal, applied, aerr := s.applyCreditPackPurchase(ctx, ev)
	if aerr != nil {
		return true, 0, 0, aerr
	}
	added := 0
	if applied {
		added = ev.Credits
	}
	return true, added, bal, nil
}

func (s *Server) billingWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if s.stripeHook == "" {
		writeErr(w, http.StatusServiceUnavailable, "billing is not configured")
		return
	}
	if err := billing.VerifySignature(s.stripeHook, r.Header.Get("Stripe-Signature"), body, time.Now()); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid signature")
		return
	}
	var envelope struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &envelope)
	if envelope.ID != "" {
		seen, err := s.accounts.SeenEvent(r.Context(), envelope.ID)
		if err == nil && seen {
			writeJSON(w, http.StatusOK, map[string]bool{"duplicate": true})
			return
		}
	}
	if handled, added, extraBal, cerr := s.handleCreditPackWebhook(r.Context(), body); cerr != nil {
		s.fail(w, cerr)
		return
	} else if handled {
		if envelope.ID != "" {
			_ = s.accounts.MarkEvent(r.Context(), envelope.ID)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"credit_pack":   true,
			"credits_added": added,
			"extra_credits": extraBal,
		})
		return
	}
	if handled, herr := s.handlePluginBillingWebhook(r.Context(), body); herr != nil {
		s.fail(w, herr)
		return
	} else if handled {
		if envelope.ID != "" {
			_ = s.accounts.MarkEvent(r.Context(), envelope.ID)
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "plugin": true})
		return
	}
	change, apply, err := billing.ApplyEventWithCatalog(body, s.plans)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid event")
		return
	}
	if apply {
		var existing tenant.Org
		if change.OrgID == "" && change.Sub != "" {
			if found, ferr := s.accounts.OrgByStripeSub(r.Context(), change.Sub); ferr == nil {
				existing = found
				change.OrgID = found.ID
			}
		}
		if change.OrgID == "" && change.Customer != "" {
			if found, ferr := s.accounts.OrgByStripeCustomer(r.Context(), change.Customer); ferr == nil {
				existing = found
				change.OrgID = found.ID
			}
		}
		if change.OrgID != "" {
			if existing.ID == "" {
				existing, _ = s.accounts.Org(r.Context(), change.OrgID)
			}
			plan := change.Plan
			if plan == "" {
				plan = existing.Plan
				if plan == "" {
					plan = "free"
				}
			}
			cus := change.Customer
			if cus == "" {
				cus = existing.StripeCustomer
			}
			sub := change.Sub
			if sub == "" {
				sub = existing.StripeSub
			}
			if err := s.accounts.SetPlan(r.Context(), change.OrgID, plan, change.Status, cus, sub); err != nil {
				s.fail(w, err)
				return
			}
			s.notifyLive(change.OrgID, "plan_updated", "")
		}
	}
	if envelope.ID != "" {
		_ = s.accounts.MarkEvent(r.Context(), envelope.ID)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
