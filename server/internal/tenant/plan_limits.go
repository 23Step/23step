package tenant

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// NormalizePlanID maps legacy plan aliases (such as enterprise_custom) onto canonical plan IDs.
func NormalizePlanID(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "pro", "team", "enterprise", "selfhost":
		return p
	case "enterprise_custom":
		return "enterprise"
	default:
		return "free"
	}
}

// EffectivePlanID returns the active subscription tier ID, falling back to "free" when unpaid.
func (o Org) EffectivePlanID() string {
	if o.SelfHost {
		if o.SelfHostEnterprise || NormalizePlanID(o.Plan) == "enterprise" {
			return "enterprise"
		}
		return "selfhost"
	}
	if !o.Paid() {
		return "free"
	}
	return NormalizePlanID(o.Plan)
}

// IsEnterpriseOrg reports whether orgID is currently on an active Enterprise plan.
func (d *DB) IsEnterpriseOrg(ctx context.Context, orgID string) bool {
	if d == nil || strings.TrimSpace(orgID) == "" {
		return false
	}
	org, err := d.Org(ctx, orgID)
	if err != nil {
		return false
	}
	return org.EffectivePlanID() == "enterprise"
}

// IsEnterpriseAdmin reports whether principal p belongs to an active Enterprise
// organization AND holds an organization admin or owner role. Non-Enterprise orgs,
// regular members, team-only admins, unauthenticated callers, and keyless org tokens
// all return false.
func (d *DB) IsEnterpriseAdmin(ctx context.Context, p Principal) bool {
	if d == nil || strings.TrimSpace(p.OrgID) == "" || strings.TrimSpace(p.Email) == "" {
		return false
	}
	if !d.IsEnterpriseOrg(ctx, p.OrgID) {
		return false
	}
	return d.CanManageOrg(ctx, p.OrgID, p.Email)
}

// PlanDisplayName returns the human-readable name of the org's effective plan.
func (o Org) PlanDisplayName() string {
	switch o.EffectivePlanID() {
	case "pro":
		return "Pro"
	case "team":
		return "Team"
	case "enterprise":
		return "Enterprise"
	case "selfhost":
		return "Self-Hosted"
	default:
		return "Free"
	}
}

const (
	// EnterpriseMaxSeats bounds custom Enterprise seat caps (0 means unlimited).
	EnterpriseMaxSeats = 1_000_000
	// EnterpriseMaxRunsPerMonth bounds custom Enterprise 31-day run caps (0 means unlimited).
	EnterpriseMaxRunsPerMonth = 100_000_000
	// EnterpriseMaxAICredits bounds custom Enterprise monthly AI credit caps (0 means unlimited).
	EnterpriseMaxAICredits = 100_000_000
)

// PlanSeatLimit returns the maximum number of enabled seats allowed on the org's effective plan.
// Zero means custom / unlimited seats (Enterprise without a custom seat cap).
func (o Org) PlanSeatLimit() int {
	switch o.EffectivePlanID() {
	case "pro":
		return 1
	case "team":
		return 8
	case "selfhost":
		return 0
	case "enterprise":
		if o.EnterpriseSeats > 0 {
			return o.EnterpriseSeats
		}
		return 0
	default:
		return 1
	}
}

// PlanRunsLimit returns the maximum number of runs per 31-day window allowed on the org's effective plan.
// Zero means custom / unlimited runs (Enterprise without a custom run cap).
func (o Org) PlanRunsLimit() int {
	switch o.EffectivePlanID() {
	case "pro":
		return 3000
	case "team":
		return 15000
	case "selfhost":
		return 0
	case "enterprise":
		if o.EnterpriseRunsPerMonth > 0 {
			return o.EnterpriseRunsPerMonth
		}
		return 0
	default:
		return 300
	}
}

// PlanRetentionLimits returns the default text/metadata retention days, upper-bound
// finite days, whether custom day counts are allowed, and whether keep-forever (365+ / unlimited) is allowed.
func (o Org) PlanRetentionLimits() (defaultDays, maxDays int, allowCustom, allowForever bool) {
	switch o.EffectivePlanID() {
	case "pro":
		return 180, 180, true, false
	case "team":
		return 365, 365, true, false
	case "selfhost", "enterprise":
		return 365, RetentionMaxEnterprise, true, true
	default:
		return FreeRetentionDays, FreeRetentionDays, false, false
	}
}

// PlanMediaRetentionLimits returns the default and maximum retention days for heavy visual
// media (screenshots, thumbnails, tiles, sheets), decoupled from longer text/metadata retention.
func (o Org) PlanMediaRetentionLimits() (defaultDays, maxDays int, allowForever bool) {
	switch o.EffectivePlanID() {
	case "pro":
		return 30, 30, false
	case "team":
		return 90, 90, false
	case "selfhost", "enterprise":
		return 365, RetentionMaxEnterprise, true
	default:
		return FreeMediaRetentionDays, FreeMediaRetentionDays, false
	}
}

func (d *DB) orgTx(ctx context.Context, qx sqlExec, orgID string) (Org, error) {
	var o Org
	o.ID = orgID
	err := qx.QueryRowContext(ctx, d.rebind(`
		SELECT plan, plan_status, primary_domain, auto_enable_domain, enterprise_seats, enterprise_runs_per_month, enterprise_ai_credits
		FROM orgs WHERE id = ?`), orgID).Scan(&o.Plan, &o.PlanStatus, &o.PrimaryDomain, new(int), &o.EnterpriseSeats, &o.EnterpriseRunsPerMonth, &o.EnterpriseAICredits)
	if errors.Is(err, sql.ErrNoRows) {
		return Org{}, ErrNotFound
	}
	if err == nil {
		d.applySelfHost(&o)
	}
	return o, err
}

func (d *DB) countEnabledMembersTx(ctx context.Context, qx sqlExec, orgID string) (int, error) {
	var n int
	err := qx.QueryRowContext(ctx, d.rebind(`
		SELECT COUNT(1) FROM members WHERE org_id = ? AND (enabled = 1 OR role = 'owner')`), orgID).Scan(&n)
	return n, err
}

func (d *DB) countTotalMembersTx(ctx context.Context, qx sqlExec, orgID string) (int, error) {
	var n int
	err := qx.QueryRowContext(ctx, d.rebind(`
		SELECT COUNT(1) FROM members WHERE org_id = ?`), orgID).Scan(&n)
	return n, err
}

func (d *DB) trimEnabledSeatsTx(ctx context.Context, qx sqlExec, orgID string, maxSeats int) error {
	if maxSeats <= 0 {
		return nil
	}
	rows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT email, role FROM members
		WHERE org_id = ? AND (enabled = 1 OR role = 'owner')
		ORDER BY CASE role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END, lower(email)`), orgID)
	if err != nil {
		return err
	}
	var toDisable []string
	kept := 0
	for rows.Next() {
		var em, role string
		if err := rows.Scan(&em, &role); err != nil {
			rows.Close()
			return err
		}
		if role == "owner" || kept < maxSeats {
			kept++
			continue
		}
		toDisable = append(toDisable, em)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, em := range toDisable {
		if _, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE members SET enabled = 0 WHERE org_id = ? AND lower(email) = ? AND role <> 'owner'`), orgID, strings.ToLower(em)); err != nil {
			return err
		}
	}
	return nil
}
