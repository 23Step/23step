package billing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// V0 plans. Stripe price ids come from the environment.
type Plan struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	MonthlyUSD         int    `json:"monthly_usd"`
	AnnualMinUSD       int    `json:"annual_min_usd,omitempty"`
	CustomPricing      bool   `json:"custom_pricing"`
	UnlimitedRetention bool   `json:"unlimited_retention"`
	RunsPerMonth       int    `json:"runs_per_month"`
	RetentionDays      int    `json:"retention_days"`
	MediaRetentionDays int    `json:"media_retention_days"`
	AICreditsPerMonth  int    `json:"ai_credits_per_month"`
	Seats              int    `json:"seats"`
	KeyRPM             int    `json:"mcp_requests_per_minute_per_key"`
	OrgRPM             int    `json:"mcp_requests_per_minute_per_org"`
	DailyImageBytes     int    `json:"mcp_image_bytes_per_day"`
	StripePriceID       string `json:"stripe_price_id"`
	AnnualStripePriceID string `json:"annual_stripe_price_id,omitempty"`
}

type CatalogPrices struct {
	Pro        string
	Team       string
	ProAnnual  string
	TeamAnnual string
}

type Catalog struct {
	Plans map[string]Plan
}

var planOrder = []string{"free", "pro", "team", "enterprise"}

// NormalizePlan maps legacy plan aliases (such as enterprise_custom) onto canonical plan IDs.
func NormalizePlan(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "enterprise_custom" {
		return "enterprise"
	}
	return id
}

func DefaultCatalog(proPrice string) Catalog {
	return NewCatalog(CatalogPrices{Pro: proPrice})
}

func NewCatalog(prices CatalogPrices) Catalog {
	free := Plan{
		ID: "free", Name: "Free",
		MonthlyUSD: 0,
		RunsPerMonth: 300, RetentionDays: 30, MediaRetentionDays: 14, AICreditsPerMonth: 20, Seats: 1,
		KeyRPM: 60, OrgRPM: 120, DailyImageBytes: 50_000_000,
	}
	pro := Plan{
		ID: "pro", Name: "Pro",
		MonthlyUSD: 20,
		RunsPerMonth: 3000, RetentionDays: 180, MediaRetentionDays: 30, AICreditsPerMonth: 150, Seats: 1,
		KeyRPM: 600, OrgRPM: 1200, DailyImageBytes: 5_000_000_000,
		StripePriceID:       strings.TrimSpace(prices.Pro),
		AnnualStripePriceID: strings.TrimSpace(prices.ProAnnual),
	}
	team := Plan{
		ID: "team", Name: "Team",
		MonthlyUSD: 80,
		RunsPerMonth: 15000, RetentionDays: 365, MediaRetentionDays: 90, AICreditsPerMonth: 600, Seats: 8,
		KeyRPM: 1200, OrgRPM: 3000, DailyImageBytes: 15_000_000_000,
		StripePriceID:       strings.TrimSpace(prices.Team),
		AnnualStripePriceID: strings.TrimSpace(prices.TeamAnnual),
	}
	enterprise := Plan{
		ID: "enterprise", Name: "Enterprise",
		AnnualMinUSD:       12000,
		CustomPricing:      true,
		UnlimitedRetention: true,
		RunsPerMonth:       0, RetentionDays: 365, MediaRetentionDays: 365, AICreditsPerMonth: 0, Seats: 0,
		KeyRPM: 6000, OrgRPM: 15000, DailyImageBytes: 0,
	}
	return Catalog{
		Plans: map[string]Plan{
			"free":       free,
			"pro":        pro,
			"team":       team,
			"enterprise": enterprise,
		},
	}
}

func (c Catalog) Get(id string) Plan {
	if p, ok := c.Plans[NormalizePlan(id)]; ok {
		return p
	}
	return c.Plans["free"]
}

func (c Catalog) ValidPlan(id string) bool {
	if c.Plans == nil {
		return false
	}
	_, ok := c.Plans[NormalizePlan(id)]
	return ok
}

func (c Catalog) Ordered() []Plan {
	out := make([]Plan, 0, len(planOrder))
	for _, id := range planOrder {
		if p, ok := c.Plans[id]; ok {
			out = append(out, p)
		}
	}
	return out
}

func (c Catalog) PlanForPrice(priceID string) (string, bool) {
	priceID = strings.TrimSpace(priceID)
	if priceID == "" {
		return "", false
	}
	for _, id := range planOrder {
		if p, ok := c.Plans[id]; ok {
			if (p.StripePriceID != "" && p.StripePriceID == priceID) ||
				(p.AnnualStripePriceID != "" && p.AnnualStripePriceID == priceID) {
				return id, true
			}
		}
	}
	return "", false
}

// PlanRank returns the tier ordering rank (0=free .. 3=enterprise), or -1 if unknown.
func PlanRank(id string) int {
	id = NormalizePlan(id)
	for i, p := range planOrder {
		if p == id {
			return i
		}
	}
	return -1
}

// VerifySignature checks a Stripe-Signature header. Tolerance is five minutes.
func VerifySignature(secret, header string, body []byte, now time.Time) error {
	var ts string
	var v1 string
	for _, part := range strings.Split(header, ",") {
		k, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = val
		case "v1":
			v1 = val
		}
	}
	if ts == "" || v1 == "" {
		return errors.New("missing stripe signature")
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("bad stripe timestamp")
	}
	if now.Sub(time.Unix(sec, 0)) > 5*time.Minute || time.Unix(sec, 0).Sub(now) > 5*time.Minute {
		return errors.New("stale stripe signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(v1)) {
		return errors.New("stripe signature mismatch")
	}
	return nil
}

type Event struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		Object map[string]any `json:"object"`
	} `json:"data"`
}

type PlanChange struct {
	OrgID    string
	Plan     string
	Status   string
	Customer string
	Sub      string
}

// ApplyEvent maps a verified Stripe event onto org plan state.
func ApplyEvent(raw []byte) (PlanChange, bool, error) {
	return ApplyEventWithCatalog(raw, Catalog{})
}

// ApplyEventWithCatalog maps a verified Stripe event onto org plan state,
// resolving subscription price IDs against cat when available.
func ApplyEventWithCatalog(raw []byte, cat Catalog) (PlanChange, bool, error) {
	var ev Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return PlanChange{}, false, err
	}
	obj := ev.Data.Object
	meta, _ := obj["metadata"].(map[string]any)
	org, _ := meta["org_id"].(string)
	if org == "" {
		org, _ = obj["client_reference_id"].(string)
	}
	plan, _ := meta["plan"].(string)
	if pricePlan, ok := extractPricePlan(obj, cat); ok {
		plan = pricePlan
	}
	customer, _ := obj["customer"].(string)
	sub, _ := obj["subscription"].(string)
	if sub == "" {
		if id, _ := obj["id"].(string); strings.HasPrefix(id, "sub_") {
			sub = id
		}
	}
	if org == "" || plan == "" {
		if subDetails, ok := obj["subscription_details"].(map[string]any); ok {
			if subMeta, ok := subDetails["metadata"].(map[string]any); ok {
				if org == "" {
					org, _ = subMeta["org_id"].(string)
				}
				if _, hasLines := obj["lines"].(map[string]any); plan == "" && !hasLines {
					plan, _ = subMeta["plan"].(string)
				}
			}
		}
	}
	switch ev.Type {
	case "checkout.session.completed":
		mode, _ := obj["mode"].(string)
		if mode != "" && mode != "subscription" {
			return PlanChange{}, false, nil
		}
		if plan == "" {
			plan = "pro"
		}
		return PlanChange{OrgID: org, Plan: plan, Status: "active", Customer: customer, Sub: sub}, true, nil
	case "customer.subscription.created", "customer.subscription.updated":
		status, _ := obj["status"].(string)
		if status == "" {
			status = "active"
		}
		if status == "canceled" || status == "incomplete_expired" {
			return PlanChange{OrgID: org, Plan: "free", Status: status, Customer: customer, Sub: sub}, true, nil
		}
		if plan == "" {
			plan = "pro"
		}
		return PlanChange{OrgID: org, Plan: plan, Status: status, Customer: customer, Sub: sub}, true, nil
	case "customer.subscription.deleted":
		return PlanChange{OrgID: org, Plan: "free", Status: "canceled", Customer: customer, Sub: sub}, true, nil
	case "invoice.payment_failed":
		if sub == "" && customer == "" {
			return PlanChange{}, false, nil
		}
		return PlanChange{OrgID: org, Plan: plan, Status: "past_due", Customer: customer, Sub: sub}, true, nil
	case "invoice.paid":
		if sub == "" {
			return PlanChange{}, false, nil
		}
		return PlanChange{OrgID: org, Plan: plan, Status: "active", Customer: customer, Sub: sub}, true, nil
	default:
		return PlanChange{}, false, nil
	}
}

func extractLinePriceID(m map[string]any) string {
	if price, ok := m["price"].(map[string]any); ok {
		if pid, _ := price["id"].(string); pid != "" {
			return pid
		}
	}
	if pricing, ok := m["pricing"].(map[string]any); ok {
		if pd, ok := pricing["price_details"].(map[string]any); ok {
			if pid, _ := pd["price"].(string); pid != "" {
				return pid
			}
		}
	}
	return ""
}

func isProrationLine(m map[string]any) bool {
	if p, ok := m["proration"].(bool); ok && p {
		return true
	}
	if parent, ok := m["parent"].(map[string]any); ok {
		if sid, ok := parent["subscription_item_details"].(map[string]any); ok {
			if p, ok := sid["proration"].(bool); ok && p {
				return true
			}
		}
	}
	return false
}

func extractPricePlan(obj map[string]any, cat Catalog) (string, bool) {
	if len(cat.Plans) == 0 {
		return "", false
	}
	if items, ok := obj["items"].(map[string]any); ok {
		if data, ok := items["data"].([]any); ok {
			for _, item := range data {
				m, _ := item.(map[string]any)
				if pid := extractLinePriceID(m); pid != "" {
					if plan, found := cat.PlanForPrice(pid); found {
						return plan, true
					}
				}
			}
		}
	}
	if lines, ok := obj["lines"].(map[string]any); ok {
		if data, ok := lines["data"].([]any); ok {
			var bestRecurring string
			var bestProration string
			for _, line := range data {
				m, _ := line.(map[string]any)
				pid := extractLinePriceID(m)
				if pid == "" {
					continue
				}
				plan, found := cat.PlanForPrice(pid)
				if !found {
					continue
				}
				if amt, hasAmt := m["amount"].(float64); hasAmt && amt < 0 {
					// Skip negative proration credit lines from the unused portion of the previous plan.
					continue
				}
				if isProrationLine(m) {
					if amt, hasAmt := m["amount"].(float64); hasAmt && amt <= 0 {
						continue
					}
					if bestProration == "" || PlanRank(plan) > PlanRank(bestProration) {
						bestProration = plan
					}
				} else {
					if bestRecurring == "" || PlanRank(plan) > PlanRank(bestRecurring) {
						bestRecurring = plan
					}
				}
			}
			if bestRecurring != "" {
				return bestRecurring, true
			}
			if bestProration != "" {
				return bestProration, true
			}
		}
	}
	return "", false
}

type CheckoutParams struct {
	Secret        string
	APIBase       string
	PriceID       string
	Plan          string
	OrgID         string
	CustomerID    string
	CustomerEmail string
	SuccessURL    string
	CancelURL     string
	AutomaticTax  bool
}

// CheckoutURL asks Stripe for a Pro subscription Checkout session. Tests can pass an httptest server as base.
func CheckoutURL(httpClient *http.Client, secret, apiBase, priceID, orgID, successURL, cancelURL string) (string, error) {
	return CheckoutSession(httpClient, CheckoutParams{
		Secret:     secret,
		APIBase:    apiBase,
		PriceID:    priceID,
		Plan:       "pro",
		OrgID:      orgID,
		SuccessURL: successURL,
		CancelURL:  cancelURL,
	})
}

// CheckoutSession creates a Stripe Checkout subscription session for any configured plan.
func CheckoutSession(httpClient *http.Client, in CheckoutParams) (string, error) {
	if strings.TrimSpace(in.Secret) == "" || strings.TrimSpace(in.PriceID) == "" {
		return "", errors.New("billing is not configured")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	apiBase := strings.TrimSpace(in.APIBase)
	if apiBase == "" {
		apiBase = "https://api.stripe.com"
	}
	plan := strings.TrimSpace(in.Plan)
	if plan == "" {
		plan = "pro"
	}
	form := url.Values{}
	form.Set("mode", "subscription")
	form.Set("line_items[0][price]", strings.TrimSpace(in.PriceID))
	form.Set("line_items[0][quantity]", "1")
	form.Set("success_url", in.SuccessURL)
	form.Set("cancel_url", in.CancelURL)
	form.Set("allow_promotion_codes", "true")
	form.Set("client_reference_id", in.OrgID)
	form.Set("metadata[org_id]", in.OrgID)
	form.Set("metadata[plan]", plan)
	form.Set("subscription_data[metadata][org_id]", in.OrgID)
	form.Set("subscription_data[metadata][plan]", plan)
	if cid := strings.TrimSpace(in.CustomerID); cid != "" {
		form.Set("customer", cid)
		form.Set("customer_update[name]", "auto")
		form.Set("customer_update[address]", "auto")
	} else if em := strings.TrimSpace(in.CustomerEmail); em != "" {
		form.Set("customer_email", em)
	}
	form.Set("tax_id_collection[enabled]", "true")
	if in.AutomaticTax {
		form.Set("automatic_tax[enabled]", "true")
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(apiBase, "/")+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(in.Secret, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusBadRequest && strings.TrimSpace(in.CustomerID) != "" && strings.Contains(string(body), "No such customer") {
		retryIn := in
		retryIn.CustomerID = ""
		return CheckoutSession(httpClient, retryIn)
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("stripe http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe returned no url")
	}
	return out.URL, nil
}

// PortalURL creates a Stripe Customer Portal session so an org can manage its subscription, payment method, and invoices.
func PortalURL(httpClient *http.Client, secret, apiBase, customerID, returnURL string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("billing is not configured")
	}
	customerID = strings.TrimSpace(customerID)
	if customerID == "" {
		return "", errors.New("no stripe customer")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = "https://api.stripe.com"
	}
	form := url.Values{}
	form.Set("customer", customerID)
	if strings.TrimSpace(returnURL) != "" {
		form.Set("return_url", returnURL)
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(apiBase, "/")+"/v1/billing_portal/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(secret, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("stripe portal http %d", resp.StatusCode)
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe returned no portal url")
	}
	return out.URL, nil
}

// FindCustomerByEmail looks up the first Stripe customer matching email.
func FindCustomerByEmail(httpClient *http.Client, secret, apiBase, email string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("billing is not configured")
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return "", nil
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = "https://api.stripe.com"
	}
	q := url.Values{}
	q.Set("email", email)
	q.Set("limit", "1")
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(apiBase, "/")+"/v1/customers?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(secret, "")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("stripe customer lookup http %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if len(out.Data) == 0 {
		return "", nil
	}
	return out.Data[0].ID, nil
}

// FetchSubscriptionState fetches live subscription state from Stripe for admin reconciliation.
func FetchSubscriptionState(httpClient *http.Client, secret, apiBase, customerID, subID string, cat Catalog) (PlanChange, error) {
	if strings.TrimSpace(secret) == "" {
		return PlanChange{}, errors.New("billing is not configured")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = "https://api.stripe.com"
	}
	base := strings.TrimRight(apiBase, "/")
	doGet := func(endpoint string) ([]byte, int, error) {
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, 0, err
		}
		req.SetBasicAuth(secret, "")
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return b, resp.StatusCode, nil
	}

	usedSingleSub := false
	var body []byte
	var statusCode int
	var err error
	if strings.TrimSpace(subID) != "" {
		usedSingleSub = true
		body, statusCode, err = doGet(base + "/v1/subscriptions/" + url.PathEscape(strings.TrimSpace(subID)))
		if err != nil {
			return PlanChange{}, err
		}
		if statusCode == http.StatusNotFound && strings.TrimSpace(customerID) != "" {
			usedSingleSub = false
		} else if statusCode/100 != 2 {
			return PlanChange{}, fmt.Errorf("stripe subscription http %d", statusCode)
		}
	}
	if !usedSingleSub {
		if strings.TrimSpace(customerID) == "" {
			return PlanChange{}, errors.New("missing stripe customer or subscription id")
		}
		q := url.Values{}
		q.Set("customer", strings.TrimSpace(customerID))
		q.Set("status", "all")
		q.Set("limit", "10")
		body, statusCode, err = doGet(base + "/v1/subscriptions?" + q.Encode())
		if err != nil {
			return PlanChange{}, err
		}
		if statusCode/100 != 2 {
			return PlanChange{}, fmt.Errorf("stripe subscription http %d", statusCode)
		}
	}

	var subObj map[string]any
	if usedSingleSub {
		if err := json.Unmarshal(body, &subObj); err != nil {
			return PlanChange{}, err
		}
	} else {
		var list struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			return PlanChange{}, err
		}
		for _, candidate := range list.Data {
			if !isPluginSubscriptionObject(candidate) {
				subObj = candidate
				break
			}
		}
		if subObj == nil {
			return PlanChange{Plan: "free", Status: "canceled", Customer: strings.TrimSpace(customerID)}, nil
		}
	}

	gotSub, _ := subObj["id"].(string)
	gotCus, _ := subObj["customer"].(string)
	if gotCus == "" {
		gotCus = strings.TrimSpace(customerID)
	}
	status, _ := subObj["status"].(string)
	if status == "" {
		status = "active"
	}
	meta, _ := subObj["metadata"].(map[string]any)
	orgID, _ := meta["org_id"].(string)
	plan, _ := meta["plan"].(string)
	if pricePlan, ok := extractPricePlan(subObj, cat); ok {
		plan = pricePlan
	}
	if status == "canceled" || status == "incomplete_expired" {
		plan = "free"
	} else if plan == "" {
		plan = "pro"
	}
	return PlanChange{
		OrgID:    orgID,
		Plan:     plan,
		Status:   status,
		Customer: gotCus,
		Sub:      gotSub,
	}, nil
}

// ActiveSubscription describes a live Stripe subscription that can be updated in place.
type ActiveSubscription struct {
	SubscriptionID string
	CustomerID     string
	ItemID         string
	CurrentPriceID string
	Quantity       int
	Status         string
	HasSchedule    bool
}

func isUpdatableSubStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case "active", "trialing", "past_due":
		return true
	default:
		return false
	}
}

func isPluginSubscriptionObject(subObj map[string]any) bool {
	if subObj == nil {
		return false
	}
	if meta, ok := subObj["metadata"].(map[string]any); ok {
		if kind, _ := meta["kind"].(string); strings.EqualFold(strings.TrimSpace(kind), "plugin") {
			return true
		}
		if pid, _ := meta["plugin_id"].(string); strings.TrimSpace(pid) != "" {
			return true
		}
	}
	return false
}

func parseActiveSubscription(subObj map[string]any, fallbackCustomer string) (ActiveSubscription, bool) {
	if isPluginSubscriptionObject(subObj) {
		return ActiveSubscription{}, false
	}
	subID, _ := subObj["id"].(string)
	status, _ := subObj["status"].(string)
	if subID == "" || !isUpdatableSubStatus(status) {
		return ActiveSubscription{}, false
	}
	cusID, _ := subObj["customer"].(string)
	if cusID == "" {
		cusID = strings.TrimSpace(fallbackCustomer)
	}
	var hasSchedule bool
	switch v := subObj["schedule"].(type) {
	case string:
		hasSchedule = strings.TrimSpace(v) != ""
	case map[string]any:
		id, _ := v["id"].(string)
		hasSchedule = strings.TrimSpace(id) != ""
	}
	var itemID, priceID string
	qty := 1
	if items, ok := subObj["items"].(map[string]any); ok {
		if data, ok := items["data"].([]any); ok && len(data) > 0 {
			if m, ok := data[0].(map[string]any); ok {
				itemID, _ = m["id"].(string)
				priceID = extractLinePriceID(m)
				if q, ok := m["quantity"].(float64); ok && int(q) >= 1 {
					qty = int(q)
				}
			}
		}
	}
	// Do not attempt single-item portal updates on multi-item subscriptions.
	if items, ok := subObj["items"].(map[string]any); ok {
		if data, ok := items["data"].([]any); ok && len(data) > 1 {
			itemID = ""
		}
	}
	return ActiveSubscription{
		SubscriptionID: subID,
		CustomerID:     cusID,
		ItemID:         itemID,
		CurrentPriceID: priceID,
		Quantity:       qty,
		Status:         status,
		HasSchedule:    hasSchedule,
	}, true
}

// FindActiveSubscription locates an org's updatable Stripe subscription (active, trialing, or past_due)
// by subscription ID first, falling back to listing the customer's subscriptions.
func FindActiveSubscription(httpClient *http.Client, secret, apiBase, customerID, subID string) (ActiveSubscription, bool, error) {
	if strings.TrimSpace(secret) == "" {
		return ActiveSubscription{}, false, errors.New("billing is not configured")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = "https://api.stripe.com"
	}
	base := strings.TrimRight(apiBase, "/")
	customerID = strings.TrimSpace(customerID)
	subID = strings.TrimSpace(subID)

	doGet := func(endpoint string) ([]byte, int, error) {
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, 0, err
		}
		req.SetBasicAuth(secret, "")
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return b, resp.StatusCode, nil
	}

	if subID != "" {
		body, code, err := doGet(base + "/v1/subscriptions/" + url.PathEscape(subID))
		if err != nil {
			return ActiveSubscription{}, false, err
		}
		if code/100 == 2 {
			var subObj map[string]any
			if err := json.Unmarshal(body, &subObj); err != nil {
				return ActiveSubscription{}, false, err
			}
			if active, ok := parseActiveSubscription(subObj, customerID); ok {
				return active, true, nil
			}
		} else if code != http.StatusNotFound {
			return ActiveSubscription{}, false, fmt.Errorf("stripe subscription http %d", code)
		}
	}

	if customerID == "" {
		return ActiveSubscription{}, false, nil
	}
	q := url.Values{}
	q.Set("customer", customerID)
	q.Set("status", "all")
	q.Set("limit", "10")
	body, code, err := doGet(base + "/v1/subscriptions?" + q.Encode())
	if err != nil {
		return ActiveSubscription{}, false, err
	}
	if code/100 != 2 {
		return ActiveSubscription{}, false, fmt.Errorf("stripe subscription list http %d", code)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return ActiveSubscription{}, false, err
	}
	for _, subObj := range list.Data {
		if active, ok := parseActiveSubscription(subObj, customerID); ok {
			return active, true, nil
		}
	}
	return ActiveSubscription{}, false, nil
}

type SubscriptionUpdateParams struct {
	Secret           string
	APIBase          string
	CustomerID       string
	SubscriptionID   string
	ItemID           string
	TargetPriceID    string
	Quantity         int
	AllowedPriceIDs  []string
	ReturnURL        string
	AfterRedirectURL string
}

func shouldEnsurePortalUpdateConfig(errBody string) bool {
	lower := strings.ToLower(errBody)
	if strings.Contains(lower, "schedule") || strings.Contains(lower, "same price") {
		return false
	}
	return strings.Contains(lower, "subscription_update") ||
		strings.Contains(lower, "configuration") ||
		strings.Contains(lower, "portal") ||
		strings.Contains(lower, "products") ||
		strings.Contains(lower, "not enabled")
}

// EnsureSubscriptionUpdatePortalConfig creates or updates the Stripe Billing Portal configuration
// so single-item subscriptions can switch across the configured tier prices with immediate proration
// invoicing on upgrades (always_invoice) and period-end scheduling on downgrades (decreasing_item_amount).
func EnsureSubscriptionUpdatePortalConfig(httpClient *http.Client, secret, apiBase string, priceIDs []string) (string, bool, error) {
	if strings.TrimSpace(secret) == "" {
		return "", false, errors.New("billing is not configured")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = "https://api.stripe.com"
	}
	base := strings.TrimRight(apiBase, "/")

	seenPrice := map[string]bool{}
	var orderedPrices []string
	for _, raw := range priceIDs {
		p := strings.TrimSpace(raw)
		if p != "" && !seenPrice[p] {
			seenPrice[p] = true
			orderedPrices = append(orderedPrices, p)
		}
	}
	if len(orderedPrices) == 0 {
		return "", false, errors.New("no stripe prices configured for portal update")
	}

	type prodGroup struct {
		Product string
		Prices  []string
	}
	var groups []prodGroup
	groupIdx := map[string]int{}
	for _, pid := range orderedPrices {
		req, err := http.NewRequest(http.MethodGet, base+"/v1/prices/"+url.PathEscape(pid), nil)
		if err != nil {
			return "", false, err
		}
		req.SetBasicAuth(secret, "")
		resp, err := httpClient.Do(req)
		if err != nil {
			return "", false, err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return "", false, fmt.Errorf("stripe price %s http %d", pid, resp.StatusCode)
		}
		var priceObj map[string]any
		if err := json.Unmarshal(b, &priceObj); err != nil {
			return "", false, err
		}
		var prodID string
		switch pv := priceObj["product"].(type) {
		case string:
			prodID = strings.TrimSpace(pv)
		case map[string]any:
			id, _ := pv["id"].(string)
			prodID = strings.TrimSpace(id)
		}
		if prodID == "" {
			return "", false, fmt.Errorf("stripe price %s has no product", pid)
		}
		if idx, exists := groupIdx[prodID]; exists {
			groups[idx].Prices = append(groups[idx].Prices, pid)
		} else {
			groupIdx[prodID] = len(groups)
			groups = append(groups, prodGroup{Product: prodID, Prices: []string{pid}})
		}
	}

	findConfig := func(query string) (string, bool) {
		req, err := http.NewRequest(http.MethodGet, base+"/v1/billing_portal/configurations?"+query, nil)
		if err != nil {
			return "", false
		}
		req.SetBasicAuth(secret, "")
		resp, err := httpClient.Do(req)
		if err != nil {
			return "", false
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return "", false
		}
		var list struct {
			Data []struct {
				ID        string `json:"id"`
				IsDefault bool   `json:"is_default"`
				Active    bool   `json:"active"`
			} `json:"data"`
		}
		if err := json.Unmarshal(b, &list); err != nil || len(list.Data) == 0 {
			return "", false
		}
		return strings.TrimSpace(list.Data[0].ID), list.Data[0].IsDefault
	}

	existingID, isDefault := findConfig("is_default=true&active=true&limit=1")
	if existingID == "" {
		existingID, isDefault = findConfig("active=true&limit=1")
	}

	form := url.Values{}
	form.Set("features[subscription_update][enabled]", "true")
	form.Set("features[subscription_update][default_allowed_updates][0]", "price")
	form.Set("features[subscription_update][default_allowed_updates][1]", "promotion_code")
	form.Set("features[subscription_update][proration_behavior]", "always_invoice")
	form.Set("features[subscription_update][schedule_at_period_end][conditions][0][type]", "decreasing_item_amount")
	for i, g := range groups {
		prefix := fmt.Sprintf("features[subscription_update][products][%d]", i)
		form.Set(prefix+"[product]", g.Product)
		for j, pid := range g.Prices {
			form.Set(fmt.Sprintf("%s[prices][%d]", prefix, j), pid)
		}
	}

	endpoint := base + "/v1/billing_portal/configurations"
	if existingID != "" {
		endpoint += "/" + url.PathEscape(existingID)
	} else {
		form.Set("business_profile[headline]", "Manage your 23step subscription")
		form.Set("features[customer_update][enabled]", "true")
		form.Set("features[customer_update][allowed_updates][0]", "email")
		form.Set("features[invoice_history][enabled]", "true")
		form.Set("features[payment_method_update][enabled]", "true")
		form.Set("features[subscription_cancel][enabled]", "true")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", false, err
	}
	req.SetBasicAuth(secret, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", false, fmt.Errorf("stripe portal config http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var out struct {
		ID        string `json:"id"`
		IsDefault bool   `json:"is_default"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return "", false, err
	}
	return strings.TrimSpace(out.ID), out.IsDefault || isDefault, nil
}

// SubscriptionUpdateSession creates a Stripe Billing Portal session deep-linked to confirm
// an in-place subscription plan change (subscription_update_confirm) with proration preview.
func SubscriptionUpdateSession(httpClient *http.Client, in SubscriptionUpdateParams) (string, error) {
	secret := strings.TrimSpace(in.Secret)
	cusID := strings.TrimSpace(in.CustomerID)
	subID := strings.TrimSpace(in.SubscriptionID)
	itemID := strings.TrimSpace(in.ItemID)
	targetPrice := strings.TrimSpace(in.TargetPriceID)
	if secret == "" || targetPrice == "" {
		return "", errors.New("billing is not configured")
	}
	if cusID == "" || subID == "" || itemID == "" {
		return "", errors.New("missing subscription item details")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	apiBase := strings.TrimSpace(in.APIBase)
	if apiBase == "" {
		apiBase = "https://api.stripe.com"
	}
	qty := in.Quantity
	if qty < 1 {
		qty = 1
	}

	postPortal := func(configID string) ([]byte, int, error) {
		form := url.Values{}
		form.Set("customer", cusID)
		if configID != "" {
			form.Set("configuration", configID)
		}
		if strings.TrimSpace(in.ReturnURL) != "" {
			form.Set("return_url", strings.TrimSpace(in.ReturnURL))
		}
		form.Set("flow_data[type]", "subscription_update_confirm")
		form.Set("flow_data[subscription_update_confirm][subscription]", subID)
		form.Set("flow_data[subscription_update_confirm][items][0][id]", itemID)
		form.Set("flow_data[subscription_update_confirm][items][0][price]", targetPrice)
		form.Set("flow_data[subscription_update_confirm][items][0][quantity]", strconv.Itoa(qty))
		if after := strings.TrimSpace(in.AfterRedirectURL); after != "" {
			form.Set("flow_data[after_completion][type]", "redirect")
			form.Set("flow_data[after_completion][redirect][return_url]", after)
		}
		req, err := http.NewRequest(http.MethodPost, strings.TrimRight(apiBase, "/")+"/v1/billing_portal/sessions", strings.NewReader(form.Encode()))
		if err != nil {
			return nil, 0, err
		}
		req.SetBasicAuth(secret, "")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return body, resp.StatusCode, nil
	}

	body, status, err := postPortal("")
	if err != nil {
		return "", err
	}
	if status == http.StatusBadRequest && shouldEnsurePortalUpdateConfig(string(body)) {
		allowed := append([]string{targetPrice}, in.AllowedPriceIDs...)
		if cfgID, isDefault, cerr := EnsureSubscriptionUpdatePortalConfig(httpClient, secret, apiBase, allowed); cerr == nil {
			explicitCfg := ""
			if !isDefault {
				explicitCfg = cfgID
			}
			body, status, err = postPortal(explicitCfg)
			if err != nil {
				return "", err
			}
		}
	}
	if status/100 != 2 {
		return "", fmt.Errorf("stripe portal update http %d: %s", status, strings.TrimSpace(string(body)))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe returned no portal url")
	}
	return out.URL, nil
}
