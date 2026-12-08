package tenant

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

type AdminOverview struct {
	TotalOrgs    int
	PaidOrgs     int
	OrgsByPlan   map[string]int
	TotalMembers int
	TotalSteps   int
	StepsLast24h int
	StepsLast31d int
	PendingGC    int
}

type AdminOrgFilter struct {
	Query  string
	Plan   string
	Status string
	Limit  int
}

type AdminOrgSummary struct {
	Org            Org
	MemberCount    int
	EnabledMembers int
	StepCount      int
	Steps31d       int
	PendingGC      int
}

type AdminStepFilter struct {
	OrgID           string
	OwnerEmail      string
	Visibility      string
	Discoverability string
	Query           string
	IncludeEmpty    bool
	Limit           int
}

type AdminCleanupItem struct {
	RunID     string
	OrgID     string
	ShareID   string
	CreatedAt string
}

type AuditEntry struct {
	ID      int64
	OrgID   string
	KeyID   string
	UserID  string
	Tool    string
	StepID  string
	Bytes   int
	Outcome string
	At      string
}

func (d *DB) withAdmin(ctx context.Context, orgID string, fn func(sqlExec) error) error {
	return d.withFlags(ctx, orgID, map[string]string{"admin_access": "1"}, fn)
}

func scanOrgRow(scan func(dest ...any) error) (Org, error) {
	var o Org
	var days sql.NullInt64
	var confirmed, autoEnable, onboarded, redactPII, apiKeysDisabled, launchesDisabled int
	err := scan(
		&o.ID, &o.Name, &o.OwnerEmail, &o.Plan, &o.PlanStatus,
		&o.StripeCustomer, &o.StripeSub, &days, &confirmed, &o.DowngradedAt,
		&o.DefaultVisibility, &o.PrimaryDomain, &autoEnable, &onboarded, &redactPII,
		&o.AICreditsMonth, &o.AICreditsUsed, &o.AICreditsExtra, &o.AutoLastLookCount,
		&o.EnterpriseSeats, &o.EnterpriseRunsPerMonth, &o.EnterpriseAICredits, &apiKeysDisabled, &launchesDisabled,
	)
	if err != nil {
		return o, err
	}
	if days.Valid {
		n := int(days.Int64)
		o.RetentionDays = &n
	}
	o.RetentionConfirmed = confirmed != 0
	o.AutoEnableDomain = autoEnable != 0
	o.OnboardingCompleted = onboarded != 0
	o.RedactPII = redactPII != 0
	o.RedactPIISet = true
	o.APIKeysDisabled = apiKeysDisabled != 0
	o.LaunchesDisabled = launchesDisabled != 0
	return o, nil
}

const orgColumns = `orgs.id, orgs.name, orgs.owner_email, orgs.plan, orgs.plan_status, orgs.stripe_customer, orgs.stripe_sub, orgs.retention_days, orgs.retention_confirmed, orgs.retention_downgraded_at, orgs.default_visibility, orgs.primary_domain, orgs.auto_enable_domain, orgs.onboarding_completed, orgs.redact_pii, orgs.ai_credits_month, orgs.ai_credits_used, orgs.ai_credits_extra, orgs.auto_lastlook_count, orgs.enterprise_seats, orgs.enterprise_runs_per_month, orgs.enterprise_ai_credits, orgs.api_keys_disabled, orgs.launches_disabled`

// OrgByStripeCustomer looks up an org by its Stripe customer ID across tenants (used by webhooks & admin sync).
func (d *DB) OrgByStripeCustomer(ctx context.Context, customerID string) (Org, error) {
	customerID = strings.TrimSpace(customerID)
	if customerID == "" {
		return Org{}, ErrNotFound
	}
	var out Org
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		o, err := scanOrgRow(qx.QueryRowContext(ctx, d.rebind(`SELECT `+orgColumns+` FROM orgs WHERE stripe_customer = ? LIMIT 1`), customerID).Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		out = o
		return err
	})
	return out, err
}

// OrgByStripeSub looks up an org by its Stripe subscription ID across tenants.
func (d *DB) OrgByStripeSub(ctx context.Context, subID string) (Org, error) {
	subID = strings.TrimSpace(subID)
	if subID == "" {
		return Org{}, ErrNotFound
	}
	var out Org
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		o, err := scanOrgRow(qx.QueryRowContext(ctx, d.rebind(`SELECT `+orgColumns+` FROM orgs WHERE stripe_sub = ? LIMIT 1`), subID).Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		out = o
		return err
	})
	return out, err
}

// PrincipalForPerspective builds a session Principal representing email in orgID (or email's primary org when orgID is empty)
// so a @23step platform admin can inspect the exact app perspective of any user.
func (d *DB) PrincipalForPerspective(ctx context.Context, email, orgID string) (Principal, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	orgID = strings.TrimSpace(orgID)
	if email == "" {
		return Principal{}, ErrNotFound
	}
	if orgID == "" {
		var resolvedOrg string
		err := d.withAdmin(ctx, "", func(qx sqlExec) error {
			err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT org_id FROM members
				WHERE lower(email) = ?
				ORDER BY enabled DESC, CASE role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END
				LIMIT 1`), email).Scan(&resolvedOrg)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		})
		if err != nil {
			return Principal{}, err
		}
		orgID = resolvedOrg
	} else {
		if _, err := d.Org(ctx, orgID); err != nil {
			return Principal{}, err
		}
	}
	return Principal{
		UserID:  email,
		OrgID:   orgID,
		Email:   email,
		Session: true,
		Scopes: map[string]bool{
			ScopeRead:           true,
			ScopeWrite:          true,
			ScopePluginsRead:    true,
			ScopePluginsComment: true,
			ScopePluginsTasks:   true,
		},
	}, nil
}

// AdminStats returns platform-wide counts across all organizations.
func (d *DB) AdminStats(ctx context.Context) (AdminOverview, error) {
	out := AdminOverview{OrgsByPlan: map[string]int{}}
	now := time.Now().UTC()
	since24h := now.Add(-24 * time.Hour).UnixNano()
	since31d := now.AddDate(0, 0, -31).UnixNano()

	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, `SELECT plan, plan_status, COUNT(1) FROM orgs GROUP BY plan, plan_status`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var plan, status string
			var cnt int
			if err := rows.Scan(&plan, &status, &cnt); err != nil {
				rows.Close()
				return err
			}
			if plan == "" {
				plan = "free"
			}
			out.TotalOrgs += cnt
			out.OrgsByPlan[plan] += cnt
			probe := Org{Plan: plan, PlanStatus: status}
			if probe.Paid() {
				out.PaidOrgs += cnt
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		if err := qx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT lower(email)) FROM members`).Scan(&out.TotalMembers); err != nil {
			return err
		}
		if err := qx.QueryRowContext(ctx, `SELECT COUNT(1) FROM runs`).Scan(&out.TotalSteps); err != nil {
			return err
		}
		if err := qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM runs WHERE created_unix >= ?`), since24h).Scan(&out.StepsLast24h); err != nil {
			return err
		}
		if err := qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM runs WHERE created_unix >= ?`), since31d).Scan(&out.StepsLast31d); err != nil {
			return err
		}
		if err := qx.QueryRowContext(ctx, `SELECT COUNT(1) FROM storage_gc`).Scan(&out.PendingGC); err != nil {
			return err
		}
		return nil
	})
	return out, err
}

// AdminListOrgs lists organizations with member, step, and pending GC counts.
func (d *DB) AdminListOrgs(ctx context.Context, f AdminOrgFilter) ([]AdminOrgSummary, error) {
	if f.Limit < 1 || f.Limit > 500 {
		f.Limit = 200
	}
	since31d := time.Now().UTC().AddDate(0, 0, -31).UnixNano()

	q := `
		SELECT ` + orgColumns + `,
		       (SELECT COUNT(1) FROM members m WHERE m.org_id = orgs.id),
		       (SELECT COUNT(1) FROM members me WHERE me.org_id = orgs.id AND (me.enabled = 1 OR me.role = 'owner')),
		       (SELECT COUNT(1) FROM runs r WHERE r.org_id = orgs.id),
		       (SELECT COUNT(1) FROM runs r31 WHERE r31.org_id = orgs.id AND r31.created_unix >= ?),
		       (SELECT COUNT(1) FROM storage_gc gc WHERE gc.org_id = orgs.id)
		FROM orgs
		WHERE 1=1`
	args := []any{since31d}

	if plan := strings.TrimSpace(f.Plan); plan != "" && plan != "all" {
		q += ` AND orgs.plan = ?`
		args = append(args, plan)
	}
	if status := strings.TrimSpace(f.Status); status != "" && status != "all" {
		q += ` AND orgs.plan_status = ?`
		args = append(args, status)
	}
	if search := cleanQuery(f.Query); search != "" {
		pat := likePattern(search)
		q += ` AND (
			lower(orgs.id) LIKE ? ESCAPE '\'
			OR lower(orgs.name) LIKE ? ESCAPE '\'
			OR lower(orgs.owner_email) LIKE ? ESCAPE '\'
			OR lower(orgs.primary_domain) LIKE ? ESCAPE '\'
			OR lower(orgs.stripe_customer) LIKE ? ESCAPE '\'
			OR lower(orgs.stripe_sub) LIKE ? ESCAPE '\'
			OR EXISTS (SELECT 1 FROM members m WHERE m.org_id = orgs.id AND lower(m.email) LIKE ? ESCAPE '\')
		)`
		args = append(args, pat, pat, pat, pat, pat, pat, pat)
	}
	q += ` ORDER BY CASE WHEN orgs.id = 'org_23step' THEN 0 ELSE 1 END, lower(orgs.name), orgs.id LIMIT ?`
	args = append(args, f.Limit)

	var out []AdminOrgSummary
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item AdminOrgSummary
			var days sql.NullInt64
			var confirmed, autoEnable, onboarded, redactPII, apiKeysDisabled, launchesDisabled int
			err := rows.Scan(
				&item.Org.ID, &item.Org.Name, &item.Org.OwnerEmail, &item.Org.Plan, &item.Org.PlanStatus,
				&item.Org.StripeCustomer, &item.Org.StripeSub, &days, &confirmed, &item.Org.DowngradedAt,
				&item.Org.DefaultVisibility, &item.Org.PrimaryDomain, &autoEnable, &onboarded, &redactPII,
				&item.Org.AICreditsMonth, &item.Org.AICreditsUsed, &item.Org.AICreditsExtra, &item.Org.AutoLastLookCount,
				&item.Org.EnterpriseSeats, &item.Org.EnterpriseRunsPerMonth, &item.Org.EnterpriseAICredits, &apiKeysDisabled, &launchesDisabled,
				&item.MemberCount, &item.EnabledMembers, &item.StepCount, &item.Steps31d, &item.PendingGC,
			)
			if err != nil {
				return err
			}
			if days.Valid {
				n := int(days.Int64)
				item.Org.RetentionDays = &n
			}
			item.Org.RetentionConfirmed = confirmed != 0
			item.Org.AutoEnableDomain = autoEnable != 0
			item.Org.OnboardingCompleted = onboarded != 0
			item.Org.RedactPII = redactPII != 0
			item.Org.RedactPIISet = true
			item.Org.APIKeysDisabled = apiKeysDisabled != 0
			item.Org.LaunchesDisabled = launchesDisabled != 0
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// AdminListKnownEmails returns up to limit distinct member emails across all orgs for quick perspective autocomplete.
func (d *DB) AdminListKnownEmails(ctx context.Context, limit int) ([]string, error) {
	if limit < 1 || limit > 500 {
		limit = 200
	}
	var out []string
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`SELECT DISTINCT lower(email) FROM members ORDER BY lower(email) LIMIT ?`), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var em string
			if err := rows.Scan(&em); err != nil {
				return err
			}
			out = append(out, em)
		}
		return rows.Err()
	})
	return out, err
}

// AdminCreateOrg creates a new organization with ownerEmail as owner and the chosen subscription plan.
func (d *DB) AdminCreateOrg(ctx context.Context, actorEmail, name, ownerEmail, plan string) (Org, error) {
	cleanName, err := cleanGroupName(name)
	if err != nil {
		return Org{}, err
	}
	cleanOwner, err := cleanMemberEmail(ownerEmail)
	if err != nil {
		return Org{}, err
	}
	plan = strings.TrimSpace(plan)
	if plan == "" {
		plan = "free"
	}
	id := "org_" + hex.EncodeToString(mustRand(8))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	grace := ""
	if plan == "free" {
		grace = now
	}
	tx, err := d.beginFlags(ctx, id, map[string]string{"admin_access": "1"})
	if err != nil {
		return Org{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO orgs (id, name, owner_email, plan, plan_status, retention_downgraded_at, onboarding_completed)
		VALUES (?, ?, ?, ?, 'active', ?, 1)`), id, cleanName, cleanOwner, plan, grace); err != nil {
		return Org{}, err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, 'owner', 1)
		ON CONFLICT(org_id, email) DO UPDATE SET role = 'owner', enabled = 1`), id, cleanOwner); err != nil {
		return Org{}, err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at)
		VALUES (?, '', ?, 'admin_create_org', '', 0, ?, ?)`),
		id, "admin:"+strings.ToLower(strings.TrimSpace(actorEmail)), plan, now); err != nil {
		return Org{}, err
	}
	if err := tx.Commit(); err != nil {
		return Org{}, err
	}
	return d.Org(ctx, id)
}

// AdminSetOrgPlan updates an organization's subscription tier, status, and optional Stripe IDs, recording an audit entry.
func (d *DB) AdminSetOrgPlan(ctx context.Context, actorEmail, orgID, plan, status string, customer, sub *string) error {
	orgID = strings.TrimSpace(orgID)
	plan = strings.TrimSpace(plan)
	status = strings.TrimSpace(status)
	if orgID == "" || plan == "" {
		return ErrInvalidName
	}
	if status == "" {
		status = "active"
	}
	prev, err := d.Org(ctx, orgID)
	if err != nil {
		return err
	}
	cusVal := prev.StripeCustomer
	if customer != nil {
		cusVal = strings.TrimSpace(*customer)
	}
	subVal := prev.StripeSub
	if sub != nil {
		subVal = strings.TrimSpace(*sub)
	}
	if err := d.SetPlan(ctx, orgID, plan, status, cusVal, subVal); err != nil {
		return err
	}
	actor := "admin:" + strings.ToLower(strings.TrimSpace(actorEmail))
	return d.Audit(ctx, Principal{OrgID: orgID, UserID: actor}, "admin_set_plan", "", plan+":"+status, 0)
}

// EnterpriseConfig defines per-organization custom limits for the Enterprise tier.
// A zero value for any field means unlimited.
type EnterpriseConfig struct {
	Seats        int `json:"seats"`
	RunsPerMonth int `json:"runs_per_month"`
	AICredits    int `json:"ai_credits_per_month"`
}

// ValidateEnterpriseConfig validates custom Enterprise tier limits.
func ValidateEnterpriseConfig(cfg EnterpriseConfig) error {
	if cfg.Seats < 0 || cfg.Seats > EnterpriseMaxSeats {
		return fmt.Errorf("seats must be between 0 (unlimited) and %d", EnterpriseMaxSeats)
	}
	if cfg.RunsPerMonth < 0 || cfg.RunsPerMonth > EnterpriseMaxRunsPerMonth {
		return fmt.Errorf("runs per month must be between 0 (unlimited) and %d", EnterpriseMaxRunsPerMonth)
	}
	if cfg.AICredits < 0 || cfg.AICredits > EnterpriseMaxAICredits {
		return fmt.Errorf("monthly credits must be between 0 (unlimited) and %d", EnterpriseMaxAICredits)
	}
	return nil
}

// AdminSetEnterpriseConfig updates an organization's custom Enterprise limits (seats, runs/31d, monthly AI credits).
// When setPlan is true, the org's tier is also set to "enterprise" with the supplied status (defaulting to the
// existing status if already on enterprise, or "active" otherwise). Lowering effective seats trims excess enabled
// non-owner members and clears auto_enable_domain when capped to 1 seat.
func (d *DB) AdminSetEnterpriseConfig(ctx context.Context, actorEmail, orgID string, cfg EnterpriseConfig, status string, setPlan bool) (Org, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return Org{}, ErrNotFound
	}
	if err := ValidateEnterpriseConfig(cfg); err != nil {
		return Org{}, err
	}
	prev, err := d.Org(ctx, orgID)
	if err != nil {
		return Org{}, err
	}
	next := prev
	next.EnterpriseSeats = cfg.Seats
	next.EnterpriseRunsPerMonth = cfg.RunsPerMonth
	next.EnterpriseAICredits = cfg.AICredits
	if setPlan {
		next.Plan = "enterprise"
		st := strings.ToLower(strings.TrimSpace(status))
		if st != "" {
			next.PlanStatus = st
		} else if NormalizePlanID(prev.Plan) != "enterprise" || strings.TrimSpace(prev.PlanStatus) == "" {
			next.PlanStatus = "active"
		}
	}

	grace := prev.DowngradedAt
	switch {
	case prev.Paid() && !next.Paid():
		grace = time.Now().UTC().Format(time.RFC3339Nano)
	case !prev.Paid() && next.Paid():
		grace = ""
	}
	prevSeats := prev.PlanSeatLimit()
	nextSeats := next.PlanSeatLimit()
	seatDowngrade := nextSeats > 0 && (prevSeats == 0 || nextSeats < prevSeats)

	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return Org{}, err
	}
	defer tx.Rollback()
	if seatDowngrade && nextSeats <= 1 {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE orgs
			SET plan = ?, plan_status = ?, retention_downgraded_at = ?, auto_enable_domain = 0,
			    enterprise_seats = ?, enterprise_runs_per_month = ?, enterprise_ai_credits = ?
			WHERE id = ?`),
			next.Plan, next.PlanStatus, grace,
			cfg.Seats, cfg.RunsPerMonth, cfg.AICredits, orgID); err != nil {
			return Org{}, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE orgs
			SET plan = ?, plan_status = ?, retention_downgraded_at = ?,
			    enterprise_seats = ?, enterprise_runs_per_month = ?, enterprise_ai_credits = ?
			WHERE id = ?`),
			next.Plan, next.PlanStatus, grace,
			cfg.Seats, cfg.RunsPerMonth, cfg.AICredits, orgID); err != nil {
			return Org{}, err
		}
	}
	if seatDowngrade {
		if err := d.trimEnabledSeatsTx(ctx, tx, orgID, nextSeats); err != nil {
			return Org{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Org{}, err
	}
	d.bumpOrgWriteSeq()
	if seatDowngrade {
		d.keyCache.invalidateByOrg(orgID)
		d.notifyKeyInvalidation(orgID, "", "")
	}
	actor := "admin:" + strings.ToLower(strings.TrimSpace(actorEmail))
	outcome := fmt.Sprintf("%s:%s seats=%d runs=%d credits=%d", next.Plan, next.PlanStatus, cfg.Seats, cfg.RunsPerMonth, cfg.AICredits)
	_ = d.Audit(ctx, Principal{OrgID: orgID, UserID: actor}, "admin_set_enterprise_plan", "", outcome, 0)
	return d.Org(ctx, orgID)
}

// AdminSetOrgRetention sets an org's retention window directly as a platform admin.
func (d *DB) AdminSetOrgRetention(ctx context.Context, actorEmail, orgID string, days *int) error {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return ErrNotFound
	}
	actor := "admin:" + strings.ToLower(strings.TrimSpace(actorEmail))
	return d.SetRetention(ctx, Principal{OrgID: orgID, UserID: actor}, days)
}

// AdminResetMeters clears rate-limit token buckets for orgID so throttled keys/orgs recover immediately.
func (d *DB) AdminResetMeters(ctx context.Context, actorEmail, orgID string) error {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return ErrNotFound
	}
	if err := d.execOrg(ctx, orgID, `DELETE FROM meters WHERE org_id = ?`, orgID); err != nil {
		return err
	}
	actor := "admin:" + strings.ToLower(strings.TrimSpace(actorEmail))
	return d.Audit(ctx, Principal{OrgID: orgID, UserID: actor}, "admin_reset_meters", "", "ok", 0)
}

// AdminListSteps lists steps across all organizations (or filtered by org, owner, visibility, or search text).
func (d *DB) AdminListSteps(ctx context.Context, f AdminStepFilter) ([]RunMeta, error) {
	if f.Limit < 1 || f.Limit > 200 {
		f.Limit = 100
	}
	q := `SELECT ` + runBaseSelect + ` FROM runs WHERE 1=1`
	var args []any

	if orgID := strings.TrimSpace(f.OrgID); orgID != "" {
		q += ` AND runs.org_id = ?`
		args = append(args, orgID)
	}
	if owner := strings.ToLower(strings.TrimSpace(f.OwnerEmail)); owner != "" {
		q += ` AND lower(runs.owner_email) = ?`
		args = append(args, owner)
	}
	if vis := strings.TrimSpace(f.Visibility); vis != "" && vis != "all" {
		q += ` AND runs.visibility = ?`
		args = append(args, vis)
	}
	if disc := strings.TrimSpace(f.Discoverability); disc != "" && disc != "all" {
		q += ` AND runs.discoverability = ?`
		args = append(args, disc)
	}
	if search := cleanQuery(f.Query); search != "" {
		pat := likePattern(search)
		q += ` AND (
			lower(runs.id) LIKE ? ESCAPE '\'
			OR lower(runs.share_id) LIKE ? ESCAPE '\'
			OR lower(runs.name) LIKE ? ESCAPE '\'
			OR lower(runs.owner_email) LIKE ? ESCAPE '\'
			OR lower(runs.org_id) LIKE ? ESCAPE '\'
			OR lower(runs.prompt) LIKE ? ESCAPE '\'
			OR lower(runs.hostname) LIKE ? ESCAPE '\'
		)`
		args = append(args, pat, pat, pat, pat, pat, pat, pat)
	}
	if !f.IncludeEmpty {
		q += ` AND (runs.finalized = 0 OR EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id) OR EXISTS (SELECT 1 FROM commands cmd WHERE cmd.run_id = runs.id) OR EXISTS (SELECT 1 FROM trace_events te WHERE te.run_id = runs.id))`
	}
	q += ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	args = append(args, f.Limit)

	var out []RunMeta
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			run, err := scanBaseRun(rows.Scan)
			if err != nil {
				rows.Close()
				return err
			}
			out = append(out, run)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(out) == 0 {
			return nil
		}
		return d.hydrateAdminRuns(ctx, qx, out)
	})
	return out, err
}

func (d *DB) hydrateAdminRuns(ctx context.Context, qx sqlExec, runs []RunMeta) error {
	idxByID := make(map[string][]int, len(runs))
	ids := make([]string, 0, len(runs))
	for i := range runs {
		id := runs[i].ID
		if _, seen := idxByID[id]; !seen {
			ids = append(ids, id)
		}
		idxByID[id] = append(idxByID[id], i)
	}
	var b strings.Builder
	inArgs := make([]any, 0, len(ids))
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
		inArgs = append(inArgs, id)
	}
	inClause := b.String()

	tRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, COUNT(1), CAST(COALESCE(SUM(total_tokens), 0) AS BIGINT), COALESCE(MAX(NULLIF(hostname, '')), '')
		FROM trace_events WHERE run_id IN (`+inClause+`) GROUP BY run_id`), inArgs...)
	if err != nil {
		return err
	}
	for tRows.Next() {
		var runID, teHost string
		var cnt int
		var tot int64
		if err := tRows.Scan(&runID, &cnt, &tot, &teHost); err != nil {
			tRows.Close()
			return err
		}
		for _, idx := range idxByID[runID] {
			runs[idx].EventCount = cnt
			runs[idx].TotalTokens = tot
			if runs[idx].Hostname == "" && teHost != "" {
				runs[idx].Hostname = teHost
			}
		}
	}
	tRows.Close()

	cRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, COUNT(1), COALESCE(MAX(NULLIF(hostname, '')), '') FROM commands WHERE run_id IN (`+inClause+`) GROUP BY run_id`), inArgs...)
	if err != nil {
		return err
	}
	for cRows.Next() {
		var runID, cmdHost string
		var cnt int
		if err := cRows.Scan(&runID, &cnt, &cmdHost); err != nil {
			cRows.Close()
			return err
		}
		for _, idx := range idxByID[runID] {
			runs[idx].CommandCount = cnt
			if runs[idx].Hostname == "" && cmdHost != "" {
				runs[idx].Hostname = cmdHost
			}
		}
	}
	cRows.Close()

	fRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, COALESCE(SUM(CASE WHEN seq > 0 THEN 1 ELSE 0 END), 0), COALESCE(MAX(NULLIF(hostname, '')), '') FROM frame_meta WHERE run_id IN (`+inClause+`) GROUP BY run_id`), inArgs...)
	if err != nil {
		return err
	}
	for fRows.Next() {
		var runID, fmHost string
		var cnt int
		if err := fRows.Scan(&runID, &cnt, &fmHost); err != nil {
			fRows.Close()
			return err
		}
		for _, idx := range idxByID[runID] {
			runs[idx].FrameCount = cnt
			if runs[idx].Hostname == "" && fmHost != "" {
				runs[idx].Hostname = fmHost
			}
		}
	}
	fRows.Close()
	return nil
}

// AdminGetRunAnyOrg looks up a step by run ID or share ID across any organization.
func (d *DB) AdminGetRunAnyOrg(ctx context.Context, idOrShare string) (RunMeta, error) {
	idOrShare = strings.TrimSpace(idOrShare)
	if idOrShare == "" {
		return RunMeta{}, ErrNotFound
	}
	var out RunMeta
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		scanned, err := scanBaseRun(qx.QueryRowContext(ctx, d.rebind(
			`SELECT `+runBaseSelect+` FROM runs WHERE id = ? OR share_id = ? LIMIT 1`), idOrShare, idOrShare).Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = scanned
		return nil
	})
	return out, err
}

// AdminDeleteRun deletes any run and its dependent metadata rows regardless of run owner,
// enqueuing storage_gc and recording an admin audit log row.
func (d *DB) AdminDeleteRun(ctx context.Context, actorEmail string, run RunMeta) error {
	if run.ID == "" || run.OrgID == "" {
		return ErrNotFound
	}
	tx, err := d.beginFlags(ctx, run.OrgID, map[string]string{"admin_access": "1"})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM commands WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM frame_meta WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM trace_events WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM memory_chunks WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM upload_tokens WHERE run_id = ? AND org_id = ?`), run.ID, run.OrgID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO storage_gc (run_id, org_id, share_id, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET share_id = excluded.share_id, created_at = excluded.created_at`),
		run.ID, run.OrgID, run.ShareID, now); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM runs WHERE id = ? AND org_id = ?`), run.ID, run.OrgID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	actor := "admin:" + strings.ToLower(strings.TrimSpace(actorEmail))
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at) VALUES (?, '', ?, 'admin_delete_step', ?, 0, 'ok', ?)`),
		run.OrgID, actor, run.ID, now); err != nil {
		return err
	}
	return tx.Commit()
}

// AdminListCleanupAll lists pending storage_gc entries across all organizations.
func (d *DB) AdminListCleanupAll(ctx context.Context, limit int) ([]AdminCleanupItem, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	var out []AdminCleanupItem
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT run_id, org_id, share_id, created_at FROM storage_gc ORDER BY created_at ASC LIMIT ?`), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item AdminCleanupItem
			if err := rows.Scan(&item.RunID, &item.OrgID, &item.ShareID, &item.CreatedAt); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// AdminExistingRunIDs returns the subset of runIDs that exist in the runs table across all orgs.
func (d *DB) AdminExistingRunIDs(ctx context.Context, runIDs []string) (map[string]bool, error) {
	out := make(map[string]bool, len(runIDs))
	if len(runIDs) == 0 {
		return out, nil
	}
	seen := make(map[string]bool, len(runIDs))
	uniq := make([]string, 0, len(runIDs))
	for _, id := range runIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	var b strings.Builder
	args := make([]any, 0, len(uniq))
	for i, id := range uniq {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
		args = append(args, id)
	}
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`SELECT id FROM runs WHERE id IN (`+b.String()+`)`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out[id] = true
		}
		return rows.Err()
	})
	return out, err
}

// AdminListAudit returns recent audit_log entries across all orgs (or filtered by org / query).
func (d *DB) AdminListAudit(ctx context.Context, orgID, query string, limit int) ([]AuditEntry, error) {
	if limit < 1 || limit > 500 {
		limit = 120
	}
	q := `SELECT id, org_id, key_id, user_id, tool, step_id, bytes, outcome, at FROM audit_log WHERE 1=1`
	var args []any
	if orgID = strings.TrimSpace(orgID); orgID != "" {
		q += ` AND org_id = ?`
		args = append(args, orgID)
	}
	if search := cleanQuery(query); search != "" {
		pat := likePattern(search)
		q += ` AND (lower(user_id) LIKE ? ESCAPE '\' OR lower(tool) LIKE ? ESCAPE '\' OR lower(step_id) LIKE ? ESCAPE '\' OR lower(outcome) LIKE ? ESCAPE '\')`
		args = append(args, pat, pat, pat, pat)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	var out []AuditEntry
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e AuditEntry
			if err := rows.Scan(&e.ID, &e.OrgID, &e.KeyID, &e.UserID, &e.Tool, &e.StepID, &e.Bytes, &e.Outcome, &e.At); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// MemberVersionInfo describes the web app version/revision last served to a member.
type MemberVersionInfo struct {
	Version   string
	Commit    string
	Revision  string
	UpdatedAt string
}

// RecordMemberAppVersion records the web app version, commit, and Cloud Run revision tag
// served to a signed-in member within their organization's RLS scope.
func (d *DB) RecordMemberAppVersion(ctx context.Context, p Principal, version, commit, revision string) error {
	email := strings.ToLower(strings.TrimSpace(p.Email))
	orgID := strings.TrimSpace(p.OrgID)
	version = strings.TrimSpace(version)
	commit = strings.TrimSpace(commit)
	revision = strings.TrimSpace(revision)
	if email == "" || orgID == "" || version == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return d.execOrg(ctx, orgID, `
		UPDATE members
		SET app_version = ?, app_commit = ?, app_revision = ?, app_version_at = ?
		WHERE org_id = ? AND lower(email) = ? AND (app_version <> ? OR app_commit <> ? OR app_revision <> ?)`,
		version, commit, revision, now, orgID, email, version, commit, revision,
	)
}

// MemberAppVersion returns the most recent web app version/revision recorded for email
// (preferring orgID when provided) so platform admin Perspective view can load that user's version.
func (d *DB) MemberAppVersion(ctx context.Context, email, orgID string) (MemberVersionInfo, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	orgID = strings.TrimSpace(orgID)
	if email == "" {
		return MemberVersionInfo{}, ErrNotFound
	}
	var out MemberVersionInfo
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		var err error
		if orgID != "" {
			err = qx.QueryRowContext(ctx, d.rebind(`
				SELECT app_version, app_commit, app_revision, app_version_at
				FROM members
				WHERE org_id = ? AND lower(email) = ?
				LIMIT 1`), orgID, email).Scan(&out.Version, &out.Commit, &out.Revision, &out.UpdatedAt)
			if err == nil && (out.Version != "" || out.Revision != "" || out.Commit != "") {
				return nil
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		err = qx.QueryRowContext(ctx, d.rebind(`
			SELECT app_version, app_commit, app_revision, app_version_at
			FROM members
			WHERE lower(email) = ? AND app_version <> ''
			ORDER BY app_version_at DESC, enabled DESC
			LIMIT 1`), email).Scan(&out.Version, &out.Commit, &out.Revision, &out.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return MemberVersionInfo{}, err
	}
	if strings.TrimSpace(out.Version) == "" && strings.TrimSpace(out.Revision) == "" && strings.TrimSpace(out.Commit) == "" {
		return MemberVersionInfo{}, ErrNotFound
	}
	return out, nil
}
