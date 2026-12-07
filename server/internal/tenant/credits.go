package tenant

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// CreditPurchase records a one-time extra AI credit pack purchase or admin adjustment.
type CreditPurchase struct {
	ID                  string `json:"id"`
	OrgID               string `json:"org_id"`
	PackID              string `json:"pack_id,omitempty"`
	Credits             int    `json:"credits"`
	AmountCents         int    `json:"amount_cents"`
	Currency            string `json:"currency"`
	Source              string `json:"source"`
	StripeSessionID     string `json:"stripe_session_id,omitempty"`
	StripePaymentIntent string `json:"stripe_payment_intent,omitempty"`
	StripeEventID       string `json:"stripe_event_id,omitempty"`
	PurchasedBy         string `json:"purchased_by,omitempty"`
	Note                string `json:"note,omitempty"`
	CreatedAt           string `json:"created_at"`
	CreatedUnix         int64  `json:"created_unix"`
}

// AddOrgExtraCredits atomically records a credit purchase/grant in org_credit_purchases
// and updates orgs.ai_credits_extra.
// When in.StripeSessionID is non-empty, fulfillment is idempotent per Stripe Checkout
// Session ID (re-deliveries return applied=false with the current balance).
func (d *DB) AddOrgExtraCredits(ctx context.Context, in CreditPurchase) (newBalance int, applied bool, err error) {
	orgID := strings.TrimSpace(in.OrgID)
	if orgID == "" {
		return 0, false, errors.New("org_id is required")
	}
	if in.Credits == 0 {
		return 0, false, errors.New("credits delta must be non-zero")
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "cp_" + hex.EncodeToString(mustRand(10))
	}
	source := strings.ToLower(strings.TrimSpace(in.Source))
	if source == "" {
		source = "stripe"
	}
	currency := strings.ToLower(strings.TrimSpace(in.Currency))
	if currency == "" {
		currency = "usd"
	}
	now := time.Now().UTC()
	createdAt := strings.TrimSpace(in.CreatedAt)
	if createdAt == "" {
		createdAt = now.Format(time.RFC3339Nano)
	}
	createdUnix := in.CreatedUnix
	if createdUnix <= 0 {
		createdUnix = now.UnixNano()
	}
	sessID := strings.TrimSpace(in.StripeSessionID)
	piID := strings.TrimSpace(in.StripePaymentIntent)
	evID := strings.TrimSpace(in.StripeEventID)
	packID := strings.TrimSpace(in.PackID)
	purchasedBy := strings.TrimSpace(in.PurchasedBy)
	note := strings.TrimSpace(in.Note)
	if len(note) > 240 {
		note = note[:240]
	}

	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var curExtra int
	sel := `SELECT ai_credits_extra FROM orgs WHERE id = ?`
	if d.postgres {
		sel += ` FOR UPDATE`
	}
	if qerr := tx.QueryRowContext(ctx, d.rebind(sel), orgID).Scan(&curExtra); qerr != nil {
		if errors.Is(qerr, sql.ErrNoRows) {
			return 0, false, ErrNotFound
		}
		return 0, false, qerr
	}
	if curExtra < 0 {
		curExtra = 0
	}

	if sessID != "" {
		var existing int
		if qerr := tx.QueryRowContext(ctx, d.rebind(`
			SELECT COUNT(1) FROM org_credit_purchases WHERE stripe_session_id = ?`), sessID).Scan(&existing); qerr != nil {
			return 0, false, qerr
		}
		if existing > 0 {
			return curExtra, false, nil
		}
	}

	res, ierr := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO org_credit_purchases (
			id, org_id, pack_id, credits, amount_cents, currency, source,
			stripe_session_id, stripe_payment_intent, stripe_event_id,
			purchased_by, note, created_at, created_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`),
		id, orgID, packID, in.Credits, in.AmountCents, currency, source,
		sessID, piID, evID,
		purchasedBy, note, createdAt, createdUnix)
	if ierr != nil {
		return 0, false, ierr
	}
	if aff, aerr := res.RowsAffected(); aerr == nil && aff == 0 {
		return curExtra, false, nil
	}

	next := curExtra + in.Credits
	if next < 0 {
		next = 0
	}
	if _, uerr := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET ai_credits_extra = ? WHERE id = ?`), next, orgID); uerr != nil {
		return 0, false, uerr
	}
	if cerr := tx.Commit(); cerr != nil {
		return 0, false, cerr
	}
	d.bumpOrgWriteSeq()
	return next, true, nil
}

// AdminAdjustOrgExtraCredits grants (positive) or deducts (negative, clamped at 0)
// extra non-expiring AI credits for an organization, logging both org_credit_purchases
// and audit_log.
func (d *DB) AdminAdjustOrgExtraCredits(ctx context.Context, actorEmail, orgID string, delta int, note string) (int, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return 0, errors.New("org_id is required")
	}
	if delta == 0 {
		return 0, errors.New("credits adjustment must be non-zero")
	}
	if delta < -100000 || delta > 100000 {
		return 0, errors.New("credits adjustment out of range (-100000..100000)")
	}
	actor := strings.ToLower(strings.TrimSpace(actorEmail))
	note = strings.TrimSpace(note)
	if note == "" {
		if delta > 0 {
			note = "Admin credit grant"
		} else {
			note = "Admin credit adjustment"
		}
	}
	newBal, _, err := d.AddOrgExtraCredits(ctx, CreditPurchase{
		OrgID:       orgID,
		PackID:      "admin_adjust",
		Credits:     delta,
		AmountCents: 0,
		Currency:    "usd",
		Source:      "admin",
		PurchasedBy: actor,
		Note:        note,
	})
	if err != nil {
		return 0, err
	}
	_ = d.Audit(ctx, Principal{OrgID: orgID, UserID: "admin:" + actor}, "admin_adjust_credits", orgID, strconv.Itoa(delta)+"->"+strconv.Itoa(newBal), 0)
	return newBal, nil
}

// ListOrgCreditPurchases returns recent credit purchases and grants for orgID (newest first).
func (d *DB) ListOrgCreditPurchases(ctx context.Context, orgID string, limit int) ([]CreditPurchase, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil, nil
	}
	if limit < 1 || limit > 200 {
		limit = 20
	}
	var out []CreditPurchase
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, pack_id, credits, amount_cents, currency, source,
			       stripe_session_id, stripe_payment_intent, stripe_event_id,
			       purchased_by, note, created_at, created_unix
			FROM org_credit_purchases
			WHERE org_id = ?
			ORDER BY created_unix DESC, id DESC
			LIMIT ?`), orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p CreditPurchase
			if err := rows.Scan(
				&p.ID, &p.OrgID, &p.PackID, &p.Credits, &p.AmountCents, &p.Currency, &p.Source,
				&p.StripeSessionID, &p.StripePaymentIntent, &p.StripeEventID,
				&p.PurchasedBy, &p.Note, &p.CreatedAt, &p.CreatedUnix,
			); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}
