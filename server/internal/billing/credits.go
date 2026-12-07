package billing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	CreditPack100ID  = "credits_100"
	CreditPack300ID  = "credits_300"
	CreditPack1000ID = "credits_1000"

	defaultSaaSTaxCode = "txcd_10103101"
)

// CreditPack defines a one-time, non-expiring extra AI credit top-up pack.
type CreditPack struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Credits       int    `json:"credits"`
	PriceUSD      int    `json:"price_usd"`
	AmountCents   int    `json:"amount_cents"`
	UnitPriceNote string `json:"unit_price_note"`
	Badge         string `json:"badge,omitempty"`
	StripePriceID string `json:"stripe_price_id"`
}

// CreditPackPrices holds optional Stripe one-time Price IDs from the environment.
// When unset, Checkout falls back to inline USD price_data with SaaS tax code.
type CreditPackPrices struct {
	Pack100  string
	Pack300  string
	Pack1000 string
}

// CreditPackCatalog exposes the configured one-time extra AI credit packs.
type CreditPackCatalog struct {
	Packs map[string]CreditPack
}

var creditPackOrder = []string{CreditPack100ID, CreditPack300ID, CreditPack1000ID}

// NormalizeCreditPackID maps shorthand aliases ("100", "300", "1000") onto canonical pack IDs.
func NormalizeCreditPackID(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case CreditPack100ID, "100", "pack_100":
		return CreditPack100ID
	case CreditPack300ID, "300", "pack_300":
		return CreditPack300ID
	case CreditPack1000ID, "1000", "pack_1000":
		return CreditPack1000ID
	default:
		return strings.ToLower(strings.TrimSpace(id))
	}
}

func NewCreditPackCatalog(prices CreditPackPrices) CreditPackCatalog {
	p100 := CreditPack{
		ID:            CreditPack100ID,
		Name:          "100 AI Credits",
		Credits:       100,
		PriceUSD:      15,
		AmountCents:   1500,
		UnitPriceNote: "$0.15 / credit",
		StripePriceID: strings.TrimSpace(prices.Pack100),
	}
	p300 := CreditPack{
		ID:            CreditPack300ID,
		Name:          "300 AI Credits",
		Credits:       300,
		PriceUSD:      40,
		AmountCents:   4000,
		UnitPriceNote: "$0.13 / credit",
		Badge:         "Popular",
		StripePriceID: strings.TrimSpace(prices.Pack300),
	}
	p1000 := CreditPack{
		ID:            CreditPack1000ID,
		Name:          "1,000 AI Credits",
		Credits:       1000,
		PriceUSD:      120,
		AmountCents:   12000,
		UnitPriceNote: "$0.12 / credit",
		Badge:         "Best value",
		StripePriceID: strings.TrimSpace(prices.Pack1000),
	}
	return CreditPackCatalog{
		Packs: map[string]CreditPack{
			CreditPack100ID:  p100,
			CreditPack300ID:  p300,
			CreditPack1000ID: p1000,
		},
	}
}

func (c CreditPackCatalog) Get(id string) (CreditPack, bool) {
	if c.Packs == nil {
		return CreditPack{}, false
	}
	p, ok := c.Packs[NormalizeCreditPackID(id)]
	return p, ok
}

func (c CreditPackCatalog) Ordered() []CreditPack {
	out := make([]CreditPack, 0, len(creditPackOrder))
	for _, id := range creditPackOrder {
		if p, ok := c.Packs[id]; ok {
			out = append(out, p)
		}
	}
	return out
}

func (c CreditPackCatalog) PackForPrice(priceID string) (CreditPack, bool) {
	priceID = strings.TrimSpace(priceID)
	if priceID == "" {
		return CreditPack{}, false
	}
	for _, id := range creditPackOrder {
		if p, ok := c.Packs[id]; ok && p.StripePriceID != "" && p.StripePriceID == priceID {
			return p, true
		}
	}
	return CreditPack{}, false
}

// CreditPackCheckoutParams configures a one-time Stripe Checkout payment session for extra AI credits.
type CreditPackCheckoutParams struct {
	Secret        string
	APIBase       string
	Pack          CreditPack
	OrgID         string
	CustomerID    string
	CustomerEmail string
	PurchasedBy   string
	SuccessURL    string
	CancelURL     string
	AutomaticTax  bool
}

// CreditPackCheckoutSession creates a Stripe Checkout one-time payment session (mode=payment)
// for purchasing a non-expiring extra AI credit pack without altering the org's subscription.
func CreditPackCheckoutSession(httpClient *http.Client, in CreditPackCheckoutParams) (string, error) {
	if strings.TrimSpace(in.Secret) == "" {
		return "", errors.New("billing is not configured")
	}
	if strings.TrimSpace(in.Pack.ID) == "" || in.Pack.Credits <= 0 || in.Pack.AmountCents <= 0 {
		return "", errors.New("invalid credit pack")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	apiBase := strings.TrimSpace(in.APIBase)
	if apiBase == "" {
		apiBase = "https://api.stripe.com"
	}

	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("line_items[0][quantity]", "1")
	if pid := strings.TrimSpace(in.Pack.StripePriceID); pid != "" {
		form.Set("line_items[0][price]", pid)
	} else {
		form.Set("line_items[0][price_data][currency]", "usd")
		form.Set("line_items[0][price_data][unit_amount]", strconv.Itoa(in.Pack.AmountCents))
		form.Set("line_items[0][price_data][product_data][name]", "23step "+in.Pack.Name)
		form.Set("line_items[0][price_data][product_data][description]", fmt.Sprintf("One-time top-up of %d non-expiring AI plugin credits.", in.Pack.Credits))
		form.Set("line_items[0][price_data][product_data][tax_code]", defaultSaaSTaxCode)
	}
	form.Set("success_url", in.SuccessURL)
	form.Set("cancel_url", in.CancelURL)
	form.Set("allow_promotion_codes", "true")
	form.Set("invoice_creation[enabled]", "true")
	form.Set("client_reference_id", in.OrgID)
	form.Set("metadata[kind]", "credit_pack")
	form.Set("metadata[org_id]", in.OrgID)
	form.Set("metadata[pack_id]", in.Pack.ID)
	form.Set("metadata[credits]", strconv.Itoa(in.Pack.Credits))
	if by := strings.TrimSpace(in.PurchasedBy); by != "" {
		form.Set("metadata[purchased_by]", by)
	}
	form.Set("payment_intent_data[metadata][kind]", "credit_pack")
	form.Set("payment_intent_data[metadata][org_id]", in.OrgID)
	form.Set("payment_intent_data[metadata][pack_id]", in.Pack.ID)
	form.Set("payment_intent_data[metadata][credits]", strconv.Itoa(in.Pack.Credits))
	if cid := strings.TrimSpace(in.CustomerID); cid != "" {
		form.Set("customer", cid)
		form.Set("customer_update[name]", "auto")
		form.Set("customer_update[address]", "auto")
	} else {
		form.Set("customer_creation", "always")
		if em := strings.TrimSpace(in.CustomerEmail); em != "" {
			form.Set("customer_email", em)
		}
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
		return CreditPackCheckoutSession(httpClient, retryIn)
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

// CreditPackPurchaseEvent captures a verified Stripe Checkout one-time credit pack purchase.
type CreditPackPurchaseEvent struct {
	EventID         string
	EventType       string
	SessionID       string
	PaymentIntentID string
	CustomerID      string
	OrgID           string
	PackID          string
	Credits         int
	AmountCents     int
	Currency        string
	PurchasedBy     string
	PaymentStatus   string
	Fulfillable     bool
}

func parseCreditPackSessionObj(obj map[string]any, cat CreditPackCatalog, eventID, eventType string, forcePaid bool) (CreditPackPurchaseEvent, bool) {
	if obj == nil {
		return CreditPackPurchaseEvent{}, false
	}
	meta, _ := obj["metadata"].(map[string]any)
	kind, _ := meta["kind"].(string)
	packIDRaw, _ := meta["pack_id"].(string)
	mode, _ := obj["mode"].(string)

	isCreditPack := strings.EqualFold(strings.TrimSpace(kind), "credit_pack") ||
		(strings.EqualFold(strings.TrimSpace(mode), "payment") && strings.TrimSpace(packIDRaw) != "")
	if !isCreditPack {
		return CreditPackPurchaseEvent{}, false
	}

	orgID, _ := meta["org_id"].(string)
	if strings.TrimSpace(orgID) == "" {
		orgID, _ = obj["client_reference_id"].(string)
	}
	packID := NormalizeCreditPackID(packIDRaw)
	credits := 0
	amountCents := 0
	if pack, ok := cat.Get(packID); ok {
		packID = pack.ID
		credits = pack.Credits
		amountCents = pack.AmountCents
	} else if rawCr, ok := meta["credits"].(string); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(rawCr)); err == nil && n > 0 {
			credits = n
		}
	}
	if amt, ok := obj["amount_total"].(float64); ok && int(amt) > 0 {
		amountCents = int(amt)
	}
	currency, _ := obj["currency"].(string)
	if strings.TrimSpace(currency) == "" {
		currency = "usd"
	}
	sessionID, _ := obj["id"].(string)
	paymentIntent, _ := obj["payment_intent"].(string)
	if paymentIntent == "" {
		if piObj, ok := obj["payment_intent"].(map[string]any); ok {
			paymentIntent, _ = piObj["id"].(string)
		}
	}
	customer, _ := obj["customer"].(string)
	if customer == "" {
		if cObj, ok := obj["customer"].(map[string]any); ok {
			customer, _ = cObj["id"].(string)
		}
	}
	purchasedBy, _ := meta["purchased_by"].(string)
	if strings.TrimSpace(purchasedBy) == "" {
		if cd, ok := obj["customer_details"].(map[string]any); ok {
			purchasedBy, _ = cd["email"].(string)
		}
	}
	if strings.TrimSpace(purchasedBy) == "" {
		purchasedBy, _ = obj["customer_email"].(string)
	}
	payStatus, _ := obj["payment_status"].(string)
	payStatusNorm := strings.ToLower(strings.TrimSpace(payStatus))
	fulfillable := forcePaid || payStatusNorm == "paid" || payStatusNorm == "no_payment_required"

	return CreditPackPurchaseEvent{
		EventID:         strings.TrimSpace(eventID),
		EventType:       strings.TrimSpace(eventType),
		SessionID:       strings.TrimSpace(sessionID),
		PaymentIntentID: strings.TrimSpace(paymentIntent),
		CustomerID:      strings.TrimSpace(customer),
		OrgID:           strings.TrimSpace(orgID),
		PackID:          packID,
		Credits:         credits,
		AmountCents:     amountCents,
		Currency:        strings.ToLower(strings.TrimSpace(currency)),
		PurchasedBy:     strings.ToLower(strings.TrimSpace(purchasedBy)),
		PaymentStatus:   payStatusNorm,
		Fulfillable:     fulfillable && credits > 0,
	}, true
}

// ApplyCreditPackEvent inspects a verified Stripe webhook payload and extracts a
// one-time credit pack purchase transition when applicable.
func ApplyCreditPackEvent(raw []byte, cat CreditPackCatalog) (CreditPackPurchaseEvent, bool, error) {
	var ev Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return CreditPackPurchaseEvent{}, false, err
	}
	switch ev.Type {
	case "checkout.session.completed":
		parsed, ok := parseCreditPackSessionObj(ev.Data.Object, cat, ev.ID, ev.Type, false)
		return parsed, ok, nil
	case "checkout.session.async_payment_succeeded":
		parsed, ok := parseCreditPackSessionObj(ev.Data.Object, cat, ev.ID, ev.Type, true)
		return parsed, ok, nil
	default:
		return CreditPackPurchaseEvent{}, false, nil
	}
}

// FetchCreditPackCheckoutSession fetches a Checkout Session from Stripe so the return
// redirect can fulfill paid credit packs immediately without waiting for webhook latency.
func FetchCreditPackCheckoutSession(httpClient *http.Client, secret, apiBase, sessionID string, cat CreditPackCatalog) (CreditPackPurchaseEvent, bool, error) {
	secret = strings.TrimSpace(secret)
	sessionID = strings.TrimSpace(sessionID)
	if secret == "" || !strings.HasPrefix(sessionID, "cs_") {
		return CreditPackPurchaseEvent{}, false, nil
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = "https://api.stripe.com"
	}
	req, err := http.NewRequest(http.MethodGet, base+"/v1/checkout/sessions/"+url.PathEscape(sessionID), nil)
	if err != nil {
		return CreditPackPurchaseEvent{}, false, err
	}
	req.SetBasicAuth(secret, "")
	resp, err := httpClient.Do(req)
	if err != nil {
		return CreditPackPurchaseEvent{}, false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return CreditPackPurchaseEvent{}, false, fmt.Errorf("stripe checkout session http %d", resp.StatusCode)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return CreditPackPurchaseEvent{}, false, err
	}
	parsed, ok := parseCreditPackSessionObj(obj, cat, "", "checkout.session.retrieve", false)
	return parsed, ok, nil
}
