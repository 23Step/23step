package tenant

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Expiry describes when a step leaves the retention window. ok is false when
// the org keeps steps forever. A step is eligible for purge only once now is
// strictly after the deadline, so a step that is exactly N days old is kept
// and labeled "Expires today".
func Expiry(createdAt string, days *int, now time.Time) (label, at string, inDays int, ok bool) {
	if days == nil {
		return "", "", 0, false
	}
	created, parsed := parseTime(createdAt)
	if !parsed {
		return "", "", 0, false
	}
	deadline := created.Add(time.Duration(*days) * 24 * time.Hour)
	at = deadline.UTC().Format(time.RFC3339Nano)
	if now.After(deadline) {
		return "Expired", at, 0, true
	}
	inDays = int(deadline.Sub(now) / (24 * time.Hour))
	switch {
	case inDays <= 0:
		label = "Expires today"
	case inDays == 1:
		label = "Expires in 1 day"
	default:
		label = fmt.Sprintf("Expires in %d days", inDays)
	}
	return label, at, inDays, true
}

// CutoffUnixNano is the created_unix strictly before which a step is older
// than days. A step created at the cutoff is kept.
func CutoffUnixNano(days int, now time.Time) int64 {
	return now.Add(-time.Duration(days) * 24 * time.Hour).UnixNano()
}

func parseTime(s string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// FreeRetentionDays is fixed for step text, diffs, MCP history, and Lore citations (30 days).
// FreeMediaRetentionDays is fixed for heavy visual screenshots/media (14 days).
// DowngradeGraceDays preserves existing steps for 7 days after downgrading to Free.
const (
	FreeRetentionDays      = 30
	FreeMediaRetentionDays = 14
	DowngradeGraceDays     = 7
	PaidRetentionDefault   = 180
)

// Paid is true when the Stripe plan is not Free and the subscription is still
// in force, or when running in self-hosted mode (no Cloud Free tier limits).
// Canceled, unpaid, and incomplete Cloud subscriptions are Free.
func (o Org) Paid() bool {
	if o.SelfHost {
		return true
	}
	if NormalizePlanID(o.Plan) == "free" {
		return false
	}
	switch o.PlanStatus {
	case "canceled", "unpaid", "incomplete_expired", "incomplete":
		return false
	default:
		return true
	}
}

// GraceEnd is seven days after a downgrade. Until then the purge deletes
// nothing, so a downgrade does not remove steps at that moment. The migration
// stamps existing free orgs the same way.
func (o Org) GraceEnd(now time.Time) (time.Time, bool) {
	if o.Paid() || o.DowngradedAt == "" {
		return time.Time{}, false
	}
	at, ok := parseTime(o.DowngradedAt)
	if !ok {
		return time.Time{}, false
	}
	end := at.Add(time.Duration(DowngradeGraceDays) * 24 * time.Hour)
	if !now.Before(end) {
		return end, false
	}
	return end, true
}

// EffectiveDays is the period the purge and the expiry label use, clamped to
// the active plan's upper subscription limit. forever is only possible on a
// plan that allows unlimited retention (Enterprise) whose owner saved that choice.
// grace means the purge must skip the org until GraceEnd.
func (o Org) EffectiveDays(now time.Time) (days int, forever, grace bool) {
	if !o.Paid() {
		_, grace = o.GraceEnd(now)
		return FreeRetentionDays, false, grace
	}
	defDays, maxDays, _, allowForever := o.PlanRetentionLimits()
	if !o.RetentionConfirmed {
		return defDays, false, false
	}
	if o.RetentionDays == nil {
		if allowForever {
			return 0, true, false
		}
		return maxDays, false, false
	}
	d := *o.RetentionDays
	if d < RetentionMin {
		d = RetentionMin
	}
	if maxDays > 0 && d > maxDays {
		d = maxDays
	}
	return d, false, false
}

// EffectiveMediaDays returns the visual media (screenshot/frame) retention window for o,
// decoupled from longer text/metadata retention and bounded by EffectiveDays so shorter
// custom retention overrides also shorten media retention.
func (o Org) EffectiveMediaDays(now time.Time) (days int, forever, grace bool) {
	textDays, textForever, textGrace := o.EffectiveDays(now)
	if !o.Paid() {
		return FreeMediaRetentionDays, false, textGrace
	}
	defMedia, maxMedia, allowForever := o.PlanMediaRetentionLimits()
	if textForever {
		if allowForever {
			return 0, true, false
		}
		return maxMedia, false, false
	}
	if textDays > 0 && textDays < defMedia {
		return textDays, false, false
	}
	if maxMedia > 0 && defMedia > maxMedia {
		return maxMedia, false, false
	}
	return defMedia, false, false
}

// ListMediaExpiredRuns returns up to limit runs whose visual media (PNG screenshots,
// thumbs, tiles, sheets) is past the org's decoupled media retention window while
// the run's text, diffs, MCP history, and Lore citations remain retained.
func (d *DB) ListMediaExpiredRuns(ctx context.Context, org Org, now time.Time, limit int) ([]RunMeta, error) {
	if limit < 1 {
		limit = 50
	}
	mediaDays, forever, grace := org.EffectiveMediaDays(now)
	if forever || grace || mediaDays <= 0 {
		return nil, nil
	}
	cutoff := CutoffUnixNano(mediaDays, now)
	_, _, allowForever := org.PlanMediaRetentionLimits()
	var out []RunMeta
	err := d.queryOrg(ctx, org.ID, func(qx sqlExec) error {
		query := `
			SELECT id, org_id, share_id FROM runs
			WHERE org_id = ? AND media_purged_at = ''
			  AND (frame_count > 0 OR screenshot_count > 0 OR EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id))
			  AND created_unix > 0 AND created_unix < ?`
		if allowForever {
			query += ` AND retention_forever = 0`
		}
		query += ` ORDER BY created_unix, id LIMIT ?`
		rows, err := qx.QueryContext(ctx, d.rebind(query), org.ID, cutoff, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var run RunMeta
			if err := rows.Scan(&run.ID, &run.OrgID, &run.ShareID); err != nil {
				return err
			}
			out = append(out, run)
		}
		return rows.Err()
	})
	return out, err
}

// MarkRunMediaPurged records that heavy screenshot/media blobs for runID have been
// deleted while retaining Postgres text metadata, commands, traces, and Lore citations.
func (d *DB) MarkRunMediaPurged(ctx context.Context, orgID, runID string, now time.Time) error {
	stamp := now.UTC().Format(time.RFC3339Nano)
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET media_purged_at = ?, preview_ready = 0, preview_has_thumb = 0
		WHERE id = ? AND org_id = ? AND media_purged_at = ''`), stamp, runID, orgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		orgID, "", "retention", "purge_media", runID, 0, "retention", stamp); err != nil {
		return err
	}
	return tx.Commit()
}

// SetRunCreatedAtForTest updates a run's created_at / created_unix timestamps for retention tests.
func (d *DB) SetRunCreatedAtForTest(ctx context.Context, orgID, runID string, created time.Time) error {
	return d.execOrg(ctx, orgID, `UPDATE runs SET created_at = ?, created_unix = ? WHERE id = ? AND org_id = ?`,
		created.UTC().Format(time.RFC3339Nano), created.UTC().UnixNano(), runID, orgID)
}

// StepExpiry is the label for one step under this org's effective retention.
// During the downgrade grace, a step that would already be past the free
// window is shown as expiring when the grace ends.
func (o Org) StepExpiry(createdAt string, now time.Time) (label, at string, inDays int, ok bool) {
	days, forever, _ := o.EffectiveDays(now)
	if forever {
		return "", "", 0, false
	}
	created, parsed := parseTime(createdAt)
	if !parsed {
		return "", "", 0, false
	}
	deadline := created.Add(time.Duration(days) * 24 * time.Hour)
	if end, waiting := o.GraceEnd(now); waiting && end.After(deadline) {
		deadline = end
	}
	at = deadline.UTC().Format(time.RFC3339Nano)
	if now.After(deadline) {
		return "Expired", at, 0, true
	}
	inDays = int(deadline.Sub(now) / (24 * time.Hour))
	switch {
	case inDays <= 0:
		label = "Expires today"
	case inDays == 1:
		label = "Expires in 1 day"
	default:
		label = fmt.Sprintf("Expires in %d days", inDays)
	}
	return label, at, inDays, true
}

const dayNano = int64(24 * time.Hour)

// StepRetentionMode returns the effective per-step retention mode ("default",
// "days", or "forever") and custom day count when this org is paid, clamped to
// the active plan's upper retention limit. On a free org, per-step overrides
// are inactive and "default" is returned.
func (o Org) StepRetentionMode(run RunMeta) (mode string, days *int) {
	if !o.Paid() {
		return "default", nil
	}
	_, maxDays, _, allowForever := o.PlanRetentionLimits()
	if run.RetentionForever {
		if allowForever {
			return "forever", nil
		}
		n := maxDays
		return "days", &n
	}
	if run.RetentionDays != nil {
		n := *run.RetentionDays
		if n < RetentionMin {
			n = RetentionMin
		}
		if maxDays > 0 && n > maxDays {
			n = maxDays
		}
		return "days", &n
	}
	return "default", nil
}

// RunExpiry returns the expiry label, RFC3339Nano deadline, and whole days
// remaining for run, honoring per-step retention overrides clamped to the
// active plan's upper retention limit.
func (o Org) RunExpiry(run RunMeta, now time.Time) (label, at string, inDays int, ok bool) {
	if !o.Paid() {
		return o.StepExpiry(run.CreatedAt, now)
	}
	_, maxDays, _, allowForever := o.PlanRetentionLimits()
	if run.RetentionForever {
		if allowForever {
			return "", "", 0, false
		}
		clamped := maxDays
		return Expiry(run.CreatedAt, &clamped, now)
	}
	if run.RetentionDays != nil {
		n := *run.RetentionDays
		if n < RetentionMin {
			n = RetentionMin
		}
		if maxDays > 0 && n > maxDays {
			n = maxDays
		}
		return Expiry(run.CreatedAt, &n, now)
	}
	return o.StepExpiry(run.CreatedAt, now)
}

// ValidRetention reports whether days is inside 1..RetentionMaxEnterprise or nil.
func ValidRetention(days *int) bool {
	if days == nil {
		return true
	}
	return *days >= RetentionMin && *days <= RetentionMaxEnterprise
}

// ValidRetentionForOrg reports whether days is permitted under org's active plan limits.
func ValidRetentionForOrg(org Org, days *int) bool {
	_, maxDays, allowCustom, allowForever := org.PlanRetentionLimits()
	if !allowCustom {
		return false
	}
	if days == nil {
		return allowForever
	}
	return *days >= RetentionMin && *days <= maxDays
}

// MemberRole is the membership role for email in the org when that member is enabled.
func (d *DB) MemberRole(ctx context.Context, orgID, email string) (string, bool) {
	email = strings.ToLower(strings.TrimSpace(email))
	var role string
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		err := qx.QueryRowContext(ctx, d.rebind(`SELECT role FROM members WHERE org_id = ? AND lower(email) = ? AND enabled = 1`), orgID, email).Scan(&role)
		return err
	})
	if err != nil {
		return "", false
	}
	return role, true
}

// CanManageOrg is true for the owner role and an admin role. The schema mints
// owners and members; admin is accepted so a future admin role can change
// retention without a second migration.
func (d *DB) CanManageOrg(ctx context.Context, orgID, email string) bool {
	role, ok := d.MemberRole(ctx, orgID, email)
	return ok && (role == "owner" || role == "admin")
}

// SetRetention stores the period and marks it confirmed, enforcing the org's
// plan upper retention limit. The caller has already checked that the owner saw
// how many steps the new value deletes.
func (d *DB) SetRetention(ctx context.Context, p Principal, days *int) error {
	org, err := d.Org(ctx, p.OrgID)
	if err != nil {
		return err
	}
	if !ValidRetentionForOrg(org, days) {
		return ErrRetention
	}
	var stored any
	outcome := "forever"
	if days != nil {
		stored = *days
		outcome = strconv.Itoa(*days)
	}
	if err := d.execOrg(ctx, p.OrgID, `UPDATE orgs SET retention_days = ?, retention_confirmed = 1 WHERE id = ?`, stored, p.OrgID); err != nil {
		return err
	}
	return d.Audit(ctx, p, "set_retention", "", outcome, 0)
}

// SetStepRetention stores a per-step retention override ("default", "days", or "forever"),
// enforcing the org's plan upper retention limit.
func (d *DB) SetStepRetention(ctx context.Context, p Principal, runID, mode string, days *int) (RunMeta, error) {
	var zero RunMeta
	org, err := d.Org(ctx, p.OrgID)
	if err != nil {
		return zero, err
	}
	_, maxDays, allowCustom, allowForever := org.PlanRetentionLimits()
	if !allowCustom {
		return zero, ErrRetention
	}
	var storedDays any
	storedForever := 0
	var outcome string
	switch mode {
	case "default":
		outcome = "default"
	case "forever":
		if !allowForever {
			return zero, ErrRetention
		}
		storedForever = 1
		outcome = "forever"
	case "days":
		if days == nil || *days < RetentionMin || *days > maxDays {
			return zero, ErrRetention
		}
		storedDays = *days
		outcome = strconv.Itoa(*days)
	default:
		return zero, ErrRetention
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE runs SET retention_days = ?, retention_forever = ?
		WHERE id = ? AND org_id = ?`), storedDays, storedForever, runID, p.OrgID)
	if err != nil {
		return zero, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return zero, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	if err := d.Audit(ctx, p, "set_step_retention", runID, outcome, 0); err != nil {
		return zero, err
	}
	return d.GetRun(ctx, p, runID)
}

// CountOrgRetentionImpact counts steps in org that purgeOrg would delete if the
// org's retention period were set to days (nil means keep forever), enforcing
// the active plan's upper retention limit.
func (d *DB) CountOrgRetentionImpact(ctx context.Context, org Org, days *int, now time.Time) (int, error) {
	if !org.Paid() {
		return d.CountOlderThan(ctx, org.ID, CutoffUnixNano(FreeRetentionDays, now))
	}
	_, maxDays, _, allowForever := org.PlanRetentionLimits()
	var n int
	nowNano := now.UnixNano()
	err := d.queryOrg(ctx, org.ID, func(qx sqlExec) error {
		if !allowForever {
			effDays := maxDays
			if days != nil && *days >= RetentionMin && *days < effDays {
				effDays = *days
			}
			orgCutoff := CutoffUnixNano(effDays, now)
			maxCutoff := CutoffUnixNano(maxDays, now)
			return qx.QueryRowContext(ctx, d.rebind(`
				SELECT COUNT(1) FROM runs
				WHERE org_id = ? AND created_unix > 0
				  AND (
				    (retention_forever <> 0 AND created_unix < ?)
				    OR (retention_forever = 0 AND retention_days IS NOT NULL AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?))
				    OR (retention_forever = 0 AND retention_days IS NULL AND created_unix < ?)
				  )`),
				org.ID, maxCutoff, nowNano, maxDays, maxDays, dayNano, orgCutoff).Scan(&n)
		}
		if days == nil {
			return qx.QueryRowContext(ctx, d.rebind(`
				SELECT COUNT(1) FROM runs
				WHERE org_id = ? AND created_unix > 0 AND retention_forever = 0
				  AND retention_days IS NOT NULL
				  AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?)`),
				org.ID, nowNano, maxDays, maxDays, dayNano).Scan(&n)
		}
		effDays := *days
		if effDays > maxDays {
			effDays = maxDays
		}
		cutoff := CutoffUnixNano(effDays, now)
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT COUNT(1) FROM runs
			WHERE org_id = ? AND created_unix > 0 AND retention_forever = 0
			  AND (
			    (retention_days IS NOT NULL AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?))
			    OR (retention_days IS NULL AND created_unix < ?)
			  )`),
			org.ID, nowNano, maxDays, maxDays, dayNano, cutoff).Scan(&n)
	})
	return n, err
}

// CountOlderThan counts steps strictly older than cutoff.
func (d *DB) CountOlderThan(ctx context.Context, orgID string, cutoff int64) (int, error) {
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM runs WHERE org_id = ? AND created_unix > 0 AND created_unix < ?`), orgID, cutoff).Scan(&n)
	})
	return n, err
}

// ListOlderThan returns a batch of steps strictly older than cutoff.
func (d *DB) ListOlderThan(ctx context.Context, orgID string, cutoff int64, limit int) ([]RunMeta, error) {
	if limit < 1 {
		limit = 50
	}
	var out []RunMeta
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, share_id FROM runs
			WHERE org_id = ? AND created_unix > 0 AND created_unix < ?
			ORDER BY created_unix, id LIMIT ?`), orgID, cutoff, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var run RunMeta
			if err := rows.Scan(&run.ID, &run.OrgID, &run.ShareID); err != nil {
				return err
			}
			out = append(out, run)
		}
		return rows.Err()
	})
	return out, err
}

// retentionDueSQL matches the orgs_retain_list policy. Every org is listed so
// paid orgs with per-step finite retention overrides are swept even when the
// org default is unconfirmed or keep forever.
const retentionDueSQL = `
SELECT id, plan, plan_status, retention_days, retention_confirmed, retention_downgraded_at FROM orgs`

// ListRetentionOrgs returns orgs the purge should consider. Grace is applied
// by the caller, which skips an org until seven days after a downgrade.
func (d *DB) ListRetentionOrgs(ctx context.Context) ([]Org, error) {
	var out []Org
	err := d.withFlags(ctx, "", map[string]string{"retention_sweep": "1"}, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(retentionDueSQL))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var org Org
			var days sql.NullInt64
			var confirmed int
			if err := rows.Scan(&org.ID, &org.Plan, &org.PlanStatus, &days, &confirmed, &org.DowngradedAt); err != nil {
				return err
			}
			if days.Valid {
				n := int(days.Int64)
				org.RetentionDays = &n
			}
			org.RetentionConfirmed = confirmed != 0
			d.applySelfHost(&org)
			out = append(out, org)
		}
		return rows.Err()
	})
	return out, err
}

// DeleteExpired removes one step that is still older than cutoff, using the
// same row deletes as an owner delete. The audit outcome is retention and
// the row names no captured content.
func (d *DB) DeleteExpired(ctx context.Context, run RunMeta, cutoff int64) error {
	tx, err := d.begin(ctx, run.OrgID)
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
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO storage_gc (run_id, org_id, share_id, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET share_id = excluded.share_id, created_at = excluded.created_at`),
		run.ID, run.OrgID, run.ShareID, now); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, d.rebind(`
		DELETE FROM runs WHERE id = ? AND org_id = ? AND created_unix > 0 AND created_unix < ?`),
		run.ID, run.OrgID, cutoff)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		run.OrgID, "", "retention", "delete_step", run.ID, 0, "retention", now); err != nil {
		return err
	}
	return tx.Commit()
}

// ListExpiredRuns returns up to limit runs in org that are strictly past their
// effective retention deadline at now, clamped to the active plan's upper limit.
func (d *DB) ListExpiredRuns(ctx context.Context, org Org, now time.Time, limit int) ([]RunMeta, error) {
	if limit < 1 {
		limit = 50
	}
	if !org.Paid() {
		if _, grace := org.GraceEnd(now); grace {
			return nil, nil
		}
		return d.ListOlderThan(ctx, org.ID, CutoffUnixNano(FreeRetentionDays, now), limit)
	}
	nowNano := now.UnixNano()
	effDays, effForever, _ := org.EffectiveDays(now)
	_, maxDays, _, allowForever := org.PlanRetentionLimits()
	var out []RunMeta
	err := d.queryOrg(ctx, org.ID, func(qx sqlExec) error {
		var rows *sql.Rows
		var err error
		if !allowForever {
			orgCutoff := CutoffUnixNano(effDays, now)
			maxCutoff := CutoffUnixNano(maxDays, now)
			rows, err = qx.QueryContext(ctx, d.rebind(`
				SELECT id, org_id, share_id FROM runs
				WHERE org_id = ? AND created_unix > 0
				  AND (
				    (retention_forever <> 0 AND created_unix < ?)
				    OR (retention_forever = 0 AND retention_days IS NOT NULL AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?))
				    OR (retention_forever = 0 AND retention_days IS NULL AND created_unix < ?)
				  )
				ORDER BY created_unix, id LIMIT ?`), org.ID, maxCutoff, nowNano, maxDays, maxDays, dayNano, orgCutoff, limit)
		} else if !effForever && org.RetentionConfirmed && org.RetentionDays != nil {
			orgCutoff := CutoffUnixNano(effDays, now)
			rows, err = qx.QueryContext(ctx, d.rebind(`
				SELECT id, org_id, share_id FROM runs
				WHERE org_id = ? AND created_unix > 0 AND retention_forever = 0
				  AND (
				    (retention_days IS NOT NULL AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?))
				    OR (retention_days IS NULL AND created_unix < ?)
				  )
				ORDER BY created_unix, id LIMIT ?`), org.ID, nowNano, maxDays, maxDays, dayNano, orgCutoff, limit)
		} else {
			rows, err = qx.QueryContext(ctx, d.rebind(`
				SELECT id, org_id, share_id FROM runs
				WHERE org_id = ? AND created_unix > 0 AND retention_forever = 0
				  AND retention_days IS NOT NULL
				  AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?)
				ORDER BY created_unix, id LIMIT ?`), org.ID, nowNano, maxDays, maxDays, dayNano, limit)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var run RunMeta
			if err := rows.Scan(&run.ID, &run.OrgID, &run.ShareID); err != nil {
				return err
			}
			out = append(out, run)
		}
		return rows.Err()
	})
	return out, err
}

// DeleteExpiredForOrg removes one step if it is still expired under org's
// effective and per-step retention rules at now, clamped to the active plan's upper limit.
func (d *DB) DeleteExpiredForOrg(ctx context.Context, org Org, run RunMeta, now time.Time) error {
	if !org.Paid() {
		if _, grace := org.GraceEnd(now); grace {
			return ErrNotFound
		}
		return d.DeleteExpired(ctx, run, CutoffUnixNano(FreeRetentionDays, now))
	}
	tx, err := d.begin(ctx, run.OrgID)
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
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO storage_gc (run_id, org_id, share_id, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET share_id = excluded.share_id, created_at = excluded.created_at`),
		run.ID, run.OrgID, run.ShareID, stamp); err != nil {
		return err
	}
	nowNano := now.UnixNano()
	effDays, effForever, _ := org.EffectiveDays(now)
	_, maxDays, _, allowForever := org.PlanRetentionLimits()
	var res sql.Result
	if !allowForever {
		orgCutoff := CutoffUnixNano(effDays, now)
		maxCutoff := CutoffUnixNano(maxDays, now)
		res, err = tx.ExecContext(ctx, d.rebind(`
			DELETE FROM runs
			WHERE id = ? AND org_id = ? AND created_unix > 0
			  AND (
			    (retention_forever <> 0 AND created_unix < ?)
			    OR (retention_forever = 0 AND retention_days IS NOT NULL AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?))
			    OR (retention_forever = 0 AND retention_days IS NULL AND created_unix < ?)
			  )`),
			run.ID, run.OrgID, maxCutoff, nowNano, maxDays, maxDays, dayNano, orgCutoff)
	} else {
		hasOrgCutoff := 0
		orgCutoff := int64(0)
		if !effForever && org.RetentionConfirmed && org.RetentionDays != nil {
			hasOrgCutoff = 1
			orgCutoff = CutoffUnixNano(effDays, now)
		}
		res, err = tx.ExecContext(ctx, d.rebind(`
			DELETE FROM runs
			WHERE id = ? AND org_id = ? AND created_unix > 0 AND retention_forever = 0
			  AND (
			    (retention_days IS NOT NULL AND created_unix < (? - CAST(CASE WHEN retention_days > ? THEN ? ELSE retention_days END AS BIGINT) * ?))
			    OR (retention_days IS NULL AND ? = 1 AND created_unix < ?)
			  )`),
			run.ID, run.OrgID, nowNano, maxDays, maxDays, dayNano, hasOrgCutoff, orgCutoff)
	}
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		run.OrgID, "", "retention", "delete_step", run.ID, 0, "retention", stamp); err != nil {
		return err
	}
	return tx.Commit()
}
