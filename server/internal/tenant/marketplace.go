package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	PluginBundle     = "bundle"
	PluginLastLook      = "lastlook"
	PluginLore       = "lore"
	PluginAegis      = "aegis"
	PluginAttest     = "attest"
	PluginGuideCraft = "guidecraft"
	PluginTechRadar  = "techradar"
	PluginSkilled    = "skilled"
	PluginPRSync     = "pr-sync"

	PluginStatusFreeTier = "free_tier"
	MonthlyFreeDocsLimit = 5

	TriggerModeSmartAuto   = "smart_auto"
	TriggerModePushOrPR    = "push_or_pr"
	TriggerModeOnDemand    = "on_demand"
	TriggerModeAllSessions = "all_sessions"

	PluginScopeTeam  = "team"
	PluginScopeSquad = "squad"

	LastLookStatusQueued     = "queued"
	LastLookStatusProcessing = "processing"
	LastLookStatusReady      = "ready"
	LastLookStatusFailed     = "failed"

	LoreStatusQueued     = "queued"
	LoreStatusProcessing = "processing"
	LoreStatusReady      = "ready"
	LoreStatusFailed     = "failed"

	TechRadarStatusQueued     = "queued"
	TechRadarStatusProcessing = "processing"
	TechRadarStatusReady      = "ready"
	TechRadarStatusFailed     = "failed"
)

// PluginSubscription represents an org's add-on subscription to one Marketplace plugin.
type PluginSubscription struct {
	OrgID               string `json:"org_id"`
	PluginID            string `json:"plugin_id"`
	Status              string `json:"status"`
	Enabled             bool   `json:"enabled"`
	EnabledSet          bool   `json:"-"`
	CancelAtPeriodEnd   bool   `json:"cancel_at_period_end"`
	CurrentPeriodEnd    string `json:"current_period_end,omitempty"`
	TriggerMode         string `json:"trigger_mode"`
	IncludedMonthlyDocs int    `json:"included_monthly_docs"`
	UsedDocsMonth       string `json:"used_docs_month,omitempty"`
	UsedDocsCount       int    `json:"used_docs_count"`
	StripeCustomer      string `json:"stripe_customer,omitempty"`
	StripeSub           string `json:"stripe_sub,omitempty"`
	StripeMeterItem     string `json:"stripe_meter_item,omitempty"`
	SubscribedByEmail   string `json:"subscribed_by_email,omitempty"`
	ConfigJSON          string `json:"config_json,omitempty"`
	ConfigJSONSet       bool   `json:"-"`
	ClearBilling        bool   `json:"-"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
}

// PluginGroupSetting stores a team-level or squad-level enable/disable rule for a plugin.
type PluginGroupSetting struct {
	OrgID     string `json:"org_id"`
	PluginID  string `json:"plugin_id"`
	ScopeKind string `json:"scope_kind"` // "team" or "squad"
	ScopeID   string `json:"scope_id"`
	Enabled   bool   `json:"enabled"`
	UpdatedBy string `json:"updated_by,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// Active reports whether the plugin subscription currently entitles the org to
// access the plugin UI and execute Session Marketplace Temporal workflows.
func (s PluginSubscription) Tier() string {
	if strings.EqualFold(strings.TrimSpace(s.Status), PluginStatusFreeTier) {
		return "free"
	}
	switch {
	case s.IncludedMonthlyDocs >= 1500:
		return "scale"
	case s.IncludedMonthlyDocs >= 500:
		return "growth"
	default:
		return "starter"
	}
}

func (s PluginSubscription) IsFreeTier() bool {
	return strings.EqualFold(strings.TrimSpace(s.Status), PluginStatusFreeTier)
}

func (s PluginSubscription) Active(now time.Time) bool {
	switch strings.ToLower(strings.TrimSpace(s.Status)) {
	case "active", "trialing", "past_due", PluginStatusFreeTier:
		if s.CancelAtPeriodEnd && strings.TrimSpace(s.CurrentPeriodEnd) != "" {
			if exp, err := time.Parse(time.RFC3339, strings.TrimSpace(s.CurrentPeriodEnd)); err == nil && now.After(exp) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// EffectiveUsedDocs returns the current calendar month's generated doc count.
func (s PluginSubscription) EffectiveUsedDocs(now time.Time) int {
	ym := now.UTC().Format("2006-01")
	if s.UsedDocsMonth != ym {
		return 0
	}
	return s.UsedDocsCount
}

// IsOnDemandOnlyPlugin reports whether pluginID may only be executed explicitly on demand
// (never triggered automatically on session completion or historical backfill).
func IsOnDemandOnlyPlugin(pluginID string) bool {
	switch strings.ToLower(strings.TrimSpace(pluginID)) {
	case PluginSkilled, PluginLore, "adr":
		return true
	default:
		return false
	}
}

// EffectiveTriggerMode returns the active trigger mode for a plugin subscription.
func (s PluginSubscription) EffectiveTriggerMode(_ time.Time) string {
	if IsOnDemandOnlyPlugin(s.PluginID) {
		return TriggerModeOnDemand
	}
	if s.TriggerMode == "" {
		return TriggerModeSmartAuto
	}
	return s.TriggerMode
}

// ValidTriggerMode normalizes a plugin trigger mode.
func ValidTriggerMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TriggerModeSmartAuto:
		return TriggerModeSmartAuto, true
	case TriggerModePushOrPR:
		return TriggerModePushOrPR, true
	case TriggerModeOnDemand:
		return TriggerModeOnDemand, true
	case TriggerModeAllSessions:
		return TriggerModeAllSessions, true
	default:
		return "", false
	}
}

// SessionPublication records the latest published revision of a completed session.
type SessionPublication struct {
	OrgID             string
	SessionID         string
	SessionRevision   int
	RunCount          int
	LatestRunID       string
	LastFinalizedUnix int64
	PublishedAt       string
}

// OutboxRecord represents one legacy outbox message in marketplace_outbox.
type OutboxRecord struct {
	ID              string
	OrgID           string
	Topic           string
	Key             string
	Headers         map[string]string
	PayloadJSON     string
	OverflowKey     string
	Attempts        int
	NextAttemptUnix int64
	LastError       string
	CreatedAt       string
	PublishedAt     string
}

// LastLookDocument represents a persisted LastLook brief for one session.
type LastLookDocument struct {
	OrgID           string `json:"org_id"`
	SessionID       string `json:"session_id"`
	ShareID         string `json:"share_id,omitempty"`
	SessionRevision int    `json:"session_revision"`
	Status          string `json:"status"`
	Title           string `json:"title"`
	OwnerEmail      string `json:"owner_email"`
	Visibility      string `json:"visibility"`
	Discoverability string `json:"discoverability"`
	AccessSet       bool   `json:"access_set,omitempty"`
	GitRepo         string `json:"git_repo,omitempty"`
	GitBranch       string `json:"git_branch,omitempty"`
	Harness         string `json:"harness,omitempty"`
	ModelName       string `json:"model_name,omitempty"`
	RunCount        int    `json:"run_count"`
	StepCount       int    `json:"step_count"`
	ScreenshotCount int    `json:"screenshot_count"`
	Verdict         string `json:"verdict"`
	DiffTriage      string `json:"diff_triage"`
	TLDR            string `json:"tldr"`
	MermaidDiagram  string `json:"mermaid_diagram"`
	SectionsJSON    string `json:"sections_json"`
	Markdown        string `json:"markdown"`
	VertexModel     string `json:"-"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	ErrorMessage    string `json:"error_message,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedUnix     int64  `json:"updated_unix"`
}

// LastLookFilter controls listing LastLook documents within an org.
type LastLookFilter struct {
	View            string // mine, squad, team, org, shared
	Query           string
	Status          string
	Repo            string
	Visibility      string
	Discoverability string
	Author          string
	Limit           int
	SummaryOnly     bool
}

func (d *DB) execWorker(ctx context.Context, fn func(qx sqlExec) error) error {
	return d.withFlags(ctx, "", map[string]string{"marketplace_worker": "1"}, fn)
}

const pluginSubCols = `org_id, plugin_id, status, enabled, cancel_at_period_end, current_period_end, trigger_mode, included_monthly_docs, used_docs_month, used_docs_count, stripe_customer, stripe_sub, stripe_meter_item, subscribed_by_email, config_json, created_at, updated_at`

func scanPluginSub(scanner interface{ Scan(...any) error }) (PluginSubscription, error) {
	var s PluginSubscription
	var enabledInt, cancelEnd int
	err := scanner.Scan(
		&s.OrgID, &s.PluginID, &s.Status, &enabledInt, &cancelEnd, &s.CurrentPeriodEnd,
		&s.TriggerMode, &s.IncludedMonthlyDocs, &s.UsedDocsMonth, &s.UsedDocsCount,
		&s.StripeCustomer, &s.StripeSub, &s.StripeMeterItem, &s.SubscribedByEmail,
		&s.ConfigJSON, &s.CreatedAt, &s.UpdatedAt,
	)
	s.Enabled = enabledInt != 0
	s.EnabledSet = true
	s.ConfigJSONSet = true
	s.CancelAtPeriodEnd = cancelEnd != 0
	if IsOnDemandOnlyPlugin(s.PluginID) {
		s.TriggerMode = TriggerModeOnDemand
	} else if s.TriggerMode == "" {
		s.TriggerMode = TriggerModeSmartAuto
	}
	if s.IncludedMonthlyDocs <= 0 && s.PluginID != PluginPRSync {
		s.IncludedMonthlyDocs = 100
	}
	return s, err
}

// UpsertPluginSubscription creates or updates an org's plugin add-on subscription.
func (d *DB) UpsertPluginSubscription(ctx context.Context, in PluginSubscription) (PluginSubscription, error) {
	in.OrgID = strings.TrimSpace(in.OrgID)
	in.PluginID = strings.ToLower(strings.TrimSpace(in.PluginID))
	if in.OrgID == "" || in.PluginID == "" {
		return PluginSubscription{}, ErrInvalidName
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if in.Status == "" {
		in.Status = "active"
	}
	if IsOnDemandOnlyPlugin(in.PluginID) {
		in.TriggerMode = TriggerModeOnDemand
	} else if in.TriggerMode == "" {
		in.TriggerMode = TriggerModeSmartAuto
	}
	if in.IncludedMonthlyDocs <= 0 && in.PluginID != PluginPRSync {
		in.IncludedMonthlyDocs = 100
	}
	cancelInt := 0
	if in.CancelAtPeriodEnd {
		cancelInt = 1
	}

	var out PluginSubscription
	err := d.queryOrg(ctx, in.OrgID, func(qx sqlExec) error {
		var existing PluginSubscription
		hasExisting := false
		qerr := qx.QueryRowContext(ctx, d.rebind(`SELECT `+pluginSubCols+` FROM org_plugin_subscriptions WHERE org_id = ? AND plugin_id = ?`), in.OrgID, in.PluginID)
		ex, serr := scanPluginSub(qerr)
		if serr == nil {
			existing = ex
			hasExisting = true
		} else if !errors.Is(serr, sql.ErrNoRows) {
			return serr
		}
		enabledVal := true
		if in.EnabledSet {
			enabledVal = in.Enabled
		} else if hasExisting {
			enabledVal = existing.Enabled
		}
		enabledInt := boolInt(enabledVal)
		createdAt := existing.CreatedAt
		if createdAt == "" {
			createdAt = now
		}
		if in.TriggerMode == "" && existing.TriggerMode != "" {
			in.TriggerMode = existing.TriggerMode
		}
		if in.SubscribedByEmail == "" {
			in.SubscribedByEmail = existing.SubscribedByEmail
		}
		if !in.ClearBilling {
			if in.StripeCustomer == "" {
				in.StripeCustomer = existing.StripeCustomer
			}
			if in.StripeSub == "" {
				in.StripeSub = existing.StripeSub
			}
			if in.StripeMeterItem == "" {
				in.StripeMeterItem = existing.StripeMeterItem
			}
			if in.CurrentPeriodEnd == "" && existing.CurrentPeriodEnd != "" && in.Status != "canceled" {
				in.CurrentPeriodEnd = existing.CurrentPeriodEnd
			}
		}
		usedMonth := existing.UsedDocsMonth
		usedCount := existing.UsedDocsCount
		if in.UsedDocsMonth != "" {
			usedMonth = in.UsedDocsMonth
			usedCount = in.UsedDocsCount
		}
		configJSON := existing.ConfigJSON
		if in.ConfigJSONSet {
			configJSON = in.ConfigJSON
		}

		_, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO org_plugin_subscriptions (
				org_id, plugin_id, status, enabled, cancel_at_period_end, current_period_end,
				trigger_mode, included_monthly_docs, used_docs_month, used_docs_count,
				stripe_customer, stripe_sub, stripe_meter_item, subscribed_by_email,
				config_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org_id, plugin_id) DO UPDATE SET
				status = excluded.status,
				enabled = excluded.enabled,
				cancel_at_period_end = excluded.cancel_at_period_end,
				current_period_end = excluded.current_period_end,
				trigger_mode = excluded.trigger_mode,
				included_monthly_docs = excluded.included_monthly_docs,
				used_docs_month = excluded.used_docs_month,
				used_docs_count = excluded.used_docs_count,
				stripe_customer = excluded.stripe_customer,
				stripe_sub = excluded.stripe_sub,
				stripe_meter_item = excluded.stripe_meter_item,
				subscribed_by_email = excluded.subscribed_by_email,
				config_json = excluded.config_json,
				updated_at = excluded.updated_at`),
			in.OrgID, in.PluginID, in.Status, enabledInt, cancelInt, in.CurrentPeriodEnd,
			in.TriggerMode, in.IncludedMonthlyDocs, usedMonth, usedCount,
			in.StripeCustomer, in.StripeSub, in.StripeMeterItem, in.SubscribedByEmail,
			configJSON, createdAt, now,
		)
		if err != nil {
			return err
		}
		row := qx.QueryRowContext(ctx, d.rebind(`SELECT `+pluginSubCols+` FROM org_plugin_subscriptions WHERE org_id = ? AND plugin_id = ?`), in.OrgID, in.PluginID)
		out, err = scanPluginSub(row)
		return err
	})
	return out, err
}

// GetPluginSubscription loads one plugin subscription for orgID.
func (d *DB) GetPluginSubscription(ctx context.Context, orgID, pluginID string) (PluginSubscription, error) {
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if orgID == "" || pluginID == "" {
		return PluginSubscription{}, ErrNotFound
	}
	var out PluginSubscription
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`SELECT `+pluginSubCols+` FROM org_plugin_subscriptions WHERE org_id = ? AND plugin_id = ?`), orgID, pluginID)
		s, err := scanPluginSub(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		out = s
		return err
	})
	return out, err
}

// ListOrgPluginSubscriptions lists all plugin subscriptions recorded for orgID.
func (d *DB) ListOrgPluginSubscriptions(ctx context.Context, orgID string) ([]PluginSubscription, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil, nil
	}
	var out []PluginSubscription
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`SELECT `+pluginSubCols+` FROM org_plugin_subscriptions WHERE org_id = ? ORDER BY plugin_id`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, serr := scanPluginSub(rows)
			if serr != nil {
				return serr
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

// PluginSubByStripeSub resolves a plugin subscription across orgs by its Stripe subscription ID.
func (d *DB) PluginSubByStripeSub(ctx context.Context, stripeSub string) (PluginSubscription, error) {
	stripeSub = strings.TrimSpace(stripeSub)
	if stripeSub == "" {
		return PluginSubscription{}, ErrNotFound
	}
	var out PluginSubscription
	err := d.execWorker(ctx, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`SELECT `+pluginSubCols+` FROM org_plugin_subscriptions WHERE stripe_sub = ? ORDER BY CASE WHEN plugin_id = 'bundle' THEN 0 ELSE 1 END, plugin_id LIMIT 1`), stripeSub)
		s, serr := scanPluginSub(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		out = s
		return serr
	})
	return out, err
}

// SetPluginCancelAtPeriodEnd updates cancel_at_period_end (and optional periodEnd / status) for a plugin subscription.
func (d *DB) SetPluginCancelAtPeriodEnd(ctx context.Context, orgID, pluginID string, cancelAtEnd bool, periodEnd, status string) (PluginSubscription, error) {
	cur, err := d.GetPluginSubscription(ctx, orgID, pluginID)
	if err != nil {
		return PluginSubscription{}, err
	}
	cur.CancelAtPeriodEnd = cancelAtEnd
	if periodEnd != "" {
		cur.CurrentPeriodEnd = periodEnd
	} else if status == "canceled" {
		cur.CurrentPeriodEnd = ""
		cur.ClearBilling = true
		cur.StripeSub = ""
		cur.StripeMeterItem = ""
	}
	if status != "" {
		cur.Status = status
	}
	return d.UpsertPluginSubscription(ctx, cur)
}

// SetPluginTriggerMode updates an org's trigger mode (smart_auto, push_or_pr, on_demand, all_sessions).
func (d *DB) SetPluginTriggerMode(ctx context.Context, orgID, pluginID, mode string) (PluginSubscription, error) {
	norm, ok := ValidTriggerMode(mode)
	if !ok {
		return PluginSubscription{}, ErrInvalidName
	}
	if IsOnDemandOnlyPlugin(pluginID) && norm != TriggerModeOnDemand {
		return PluginSubscription{}, ErrInvalidName
	}
	cur, err := d.GetPluginSubscription(ctx, orgID, pluginID)
	if err != nil {
		return PluginSubscription{}, err
	}
	cur.TriggerMode = norm
	return d.UpsertPluginSubscription(ctx, cur)
}

// SetPluginOrgEnabled enables or disables a plugin org-wide without canceling billing.
// Only organization admins/owners may change org-level plugin enablement.
func (d *DB) SetPluginOrgEnabled(ctx context.Context, p Principal, pluginID string, enabled bool) (PluginSubscription, error) {
	if !d.CanManageOrg(ctx, p.OrgID, p.Email) {
		return PluginSubscription{}, ErrForbidden
	}
	cur, err := d.GetPluginSubscription(ctx, p.OrgID, pluginID)
	if err != nil {
		return PluginSubscription{}, err
	}
	cur.Enabled = enabled
	cur.EnabledSet = true
	out, err := d.UpsertPluginSubscription(ctx, cur)
	if err != nil {
		return PluginSubscription{}, err
	}
	action := "plugin_org_disable"
	if enabled {
		action = "plugin_org_enable"
	}
	_ = d.Audit(ctx, p, action, pluginID, p.OrgID, 0)
	return out, nil
}

// ListPluginGroupSettings returns all explicit team/squad enablement overrides for pluginID in orgID.
func (d *DB) ListPluginGroupSettings(ctx context.Context, orgID, pluginID string) ([]PluginGroupSetting, error) {
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	if orgID == "" || pluginID == "" {
		return nil, nil
	}
	var out []PluginGroupSetting
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, plugin_id, scope_kind, scope_id, enabled, updated_by, updated_at
			FROM plugin_group_settings
			WHERE org_id = ? AND plugin_id = ?
			ORDER BY scope_kind, scope_id`), orgID, pluginID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var gs PluginGroupSetting
			var en int
			if serr := rows.Scan(&gs.OrgID, &gs.PluginID, &gs.ScopeKind, &gs.ScopeID, &en, &gs.UpdatedBy, &gs.UpdatedAt); serr != nil {
				return serr
			}
			gs.Enabled = en != 0
			out = append(out, gs)
		}
		return rows.Err()
	})
	return out, err
}

// SetPluginTeamEnabled enables or disables pluginID for a specific team in p.OrgID.
// Only organization admins/owners may change team-level plugin enablement.
func (d *DB) SetPluginTeamEnabled(ctx context.Context, p Principal, pluginID, teamID string, enabled bool) error {
	if !d.CanManageOrg(ctx, p.OrgID, p.Email) {
		return ErrForbidden
	}
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	teamID = strings.TrimSpace(teamID)
	if pluginID == "" || teamID == "" {
		return ErrInvalidName
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM teams WHERE org_id = ? AND id = ?`), p.OrgID, teamID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO plugin_group_settings (org_id, plugin_id, scope_kind, scope_id, enabled, updated_by, updated_at)
		VALUES (?, ?, 'team', ?, ?, ?, ?)
		ON CONFLICT (org_id, plugin_id, scope_kind, scope_id) DO UPDATE SET
			enabled = excluded.enabled,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`),
		p.OrgID, pluginID, teamID, boolInt(enabled), strings.ToLower(strings.TrimSpace(p.Email)), now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.bumpPluginWriteSeq()
	action := "plugin_team_disable"
	if enabled {
		action = "plugin_team_enable"
	}
	return d.Audit(ctx, p, action, teamID, pluginID, 0)
}

// SetPluginSquadEnabled enables or disables pluginID for a specific squad in p.OrgID.
// Organization admins/owners may manage any squad; team admins may manage squads belonging to their team.
func (d *DB) SetPluginSquadEnabled(ctx context.Context, p Principal, pluginID, squadID string, enabled bool) error {
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	squadID = strings.TrimSpace(squadID)
	if pluginID == "" || squadID == "" {
		return ErrInvalidName
	}
	var parentTeamID string
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT team_id FROM squads WHERE org_id = ? AND id = ?`), p.OrgID, squadID).Scan(&parentTeamID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !d.CanManageOrg(ctx, p.OrgID, p.Email) && !d.IsTeamAdmin(ctx, p.OrgID, parentTeamID, p.Email) {
		return ErrForbidden
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := d.execOrg(ctx, p.OrgID, `
		INSERT INTO plugin_group_settings (org_id, plugin_id, scope_kind, scope_id, enabled, updated_by, updated_at)
		VALUES (?, ?, 'squad', ?, ?, ?, ?)
		ON CONFLICT (org_id, plugin_id, scope_kind, scope_id) DO UPDATE SET
			enabled = excluded.enabled,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		p.OrgID, pluginID, squadID, boolInt(enabled), strings.ToLower(strings.TrimSpace(p.Email)), now); err != nil {
		return err
	}
	action := "plugin_squad_disable"
	if enabled {
		action = "plugin_squad_enable"
	}
	return d.Audit(ctx, p, action, squadID, pluginID, 0)
}

// IsPluginEnabledForUser evaluates hierarchical plugin enablement (Subscription -> Org -> Team -> Squad)
// for userEmail inside orgID, returning (true, "") when enabled or (false, humanReason) when disabled.
func (d *DB) IsPluginEnabledForUser(ctx context.Context, orgID, pluginID, userEmail string, now time.Time) (bool, string) {
	if d == nil {
		return false, "Plugin store unavailable"
	}
	orgID = strings.TrimSpace(orgID)
	pluginID = strings.ToLower(strings.TrimSpace(pluginID))
	sub, err := d.GetPluginSubscription(ctx, orgID, pluginID)
	if err != nil || !sub.Active(now) {
		return false, "Plugin subscription is not active"
	}
	if !sub.Enabled {
		return false, "Disabled for organization by admin"
	}
	return d.checkPluginGroupRulesForUser(ctx, orgID, pluginID, userEmail)
}

func (d *DB) checkPluginGroupRulesForUser(ctx context.Context, orgID, pluginID, userEmail string) (bool, string) {
	cleanEmail := strings.ToLower(strings.TrimSpace(userEmail))
	if cleanEmail == "" {
		return true, ""
	}
	rules, err := d.ListPluginGroupSettings(ctx, orgID, pluginID)
	if err != nil || len(rules) == 0 {
		return true, ""
	}
	disabledTeams := map[string]bool{}
	disabledSquads := map[string]bool{}
	for _, r := range rules {
		if r.Enabled {
			continue
		}
		switch r.ScopeKind {
		case PluginScopeTeam:
			disabledTeams[r.ScopeID] = true
		case PluginScopeSquad:
			disabledSquads[r.ScopeID] = true
		}
	}
	if len(disabledTeams) == 0 && len(disabledSquads) == 0 {
		return true, ""
	}
	var blockedReason string
	_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		if len(disabledTeams) > 0 {
			rows, qerr := qx.QueryContext(ctx, d.rebind(`
				SELECT tm.team_id, COALESCE(t.name, tm.team_id)
				FROM team_members tm
				LEFT JOIN teams t ON t.id = tm.team_id AND t.org_id = tm.org_id
				WHERE tm.org_id = ? AND lower(tm.email) = ?`), orgID, cleanEmail)
			if qerr == nil {
				for rows.Next() {
					var tid, tname string
					if rows.Scan(&tid, &tname) == nil && disabledTeams[tid] {
						blockedReason = "Disabled for team " + tname
						break
					}
				}
				rows.Close()
			}
		}
		if blockedReason != "" || len(disabledSquads) == 0 {
			return nil
		}
		rows, qerr := qx.QueryContext(ctx, d.rebind(`
			SELECT sm.squad_id, sm.team_id, COALESCE(s.name, sm.squad_id)
			FROM squad_members sm
			LEFT JOIN squads s ON s.id = sm.squad_id AND s.org_id = sm.org_id
			WHERE sm.org_id = ? AND lower(sm.email) = ?`), orgID, cleanEmail)
		if qerr == nil {
			for rows.Next() {
				var sid, tid, sname string
				if rows.Scan(&sid, &tid, &sname) == nil {
					if disabledTeams[tid] {
						blockedReason = "Disabled for parent team of squad " + sname
						break
					}
					if disabledSquads[sid] {
						blockedReason = "Disabled for squad " + sname
						break
					}
				}
			}
			rows.Close()
		}
		return nil
	})
	if blockedReason != "" {
		return false, blockedReason
	}
	return true, ""
}

type squadMembershipRef struct {
	squadID string
	teamID  string
}

// PluginAccessEvaluator preloads an organization's plugin subscriptions, disabled
// team/squad overrides, caller team-admin status, and relevant member group memberships
// in a single database transaction so list handlers can evaluate enablement across all
// plugins and session owners without N+1 queries.
type PluginAccessEvaluator struct {
	now                time.Time
	callerEmail        string
	callerCanManageAny bool
	subs               map[string]PluginSubscription
	disabledTeams      map[string]map[string]bool
	disabledSquads     map[string]map[string]bool
	userTeams          map[string][]string
	userSquads         map[string][]squadMembershipRef
}

// Active reports whether pluginID has an active subscription at the loaded timestamp.
func (e *PluginAccessEvaluator) Active(pluginID string) bool {
	if e == nil {
		return false
	}
	sub, ok := e.subs[strings.ToLower(strings.TrimSpace(pluginID))]
	return ok && sub.Active(e.now)
}

// HasAnyActive reports whether at least one plugin subscription is active for the org.
func (e *PluginAccessEvaluator) HasAnyActive() bool {
	if e == nil {
		return false
	}
	for _, sub := range e.subs {
		if sub.Active(e.now) {
			return true
		}
	}
	return false
}

// EnabledForUser mirrors DB.IsPluginEnabledForUser using preloaded state.
func (e *PluginAccessEvaluator) EnabledForUser(pluginID, userEmail string) bool {
	if e == nil {
		return false
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	sub, ok := e.subs[pid]
	if !ok || !sub.Active(e.now) || !sub.Enabled {
		return false
	}
	clean := strings.ToLower(strings.TrimSpace(userEmail))
	if clean == "" {
		return true
	}
	dt := e.disabledTeams[pid]
	ds := e.disabledSquads[pid]
	if len(dt) == 0 && len(ds) == 0 {
		return true
	}
	if len(dt) > 0 {
		for _, tid := range e.userTeams[clean] {
			if dt[tid] {
				return false
			}
		}
	}
	if len(ds) > 0 {
		for _, sm := range e.userSquads[clean] {
			if dt[sm.teamID] || ds[sm.squadID] {
				return false
			}
		}
	}
	return true
}

// EnabledForSession reports whether pluginID is enabled for a session owned by ownerEmail
// when viewed by the evaluator's caller (matching ownerEn && callerAllowed).
func (e *PluginAccessEvaluator) EnabledForSession(pluginID, ownerEmail string) bool {
	if !e.EnabledForUser(pluginID, ownerEmail) {
		return false
	}
	if e.callerEmail == "" || e.callerCanManageAny {
		return true
	}
	return e.EnabledForUser(pluginID, e.callerEmail)
}

// LoadPluginAccessEvaluator loads all plugin subscriptions and (when needed) disabled
// group overrides + team/squad memberships in a single RLS transaction.
func (d *DB) LoadPluginAccessEvaluator(ctx context.Context, orgID, callerEmail string, ownerEmails []string, now time.Time) *PluginAccessEvaluator {
	eval := &PluginAccessEvaluator{
		now:         now,
		callerEmail: strings.ToLower(strings.TrimSpace(callerEmail)),
		subs:        make(map[string]PluginSubscription),
	}
	orgID = strings.TrimSpace(orgID)
	if d == nil || orgID == "" {
		return eval
	}
	_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`SELECT `+pluginSubCols+` FROM org_plugin_subscriptions WHERE org_id = ?`), orgID)
		if err != nil {
			return err
		}
		activeOrgEnabled := make(map[string]bool)
		for rows.Next() {
			s, serr := scanPluginSub(rows)
			if serr != nil {
				rows.Close()
				return serr
			}
			pid := strings.ToLower(strings.TrimSpace(s.PluginID))
			eval.subs[pid] = s
			if s.Active(now) && s.Enabled {
				activeOrgEnabled[pid] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(activeOrgEnabled) == 0 {
			return nil
		}

		gRows, gerr := qx.QueryContext(ctx, d.rebind(`
			SELECT plugin_id, scope_kind, scope_id
			FROM plugin_group_settings
			WHERE org_id = ? AND enabled = 0`), orgID)
		if gerr != nil {
			return gerr
		}
		anyDisabledTeams := false
		anyDisabledSquads := false
		for gRows.Next() {
			var pid, kind, sid string
			if serr := gRows.Scan(&pid, &kind, &sid); serr != nil {
				gRows.Close()
				return serr
			}
			pid = strings.ToLower(strings.TrimSpace(pid))
			if !activeOrgEnabled[pid] {
				continue
			}
			switch kind {
			case PluginScopeTeam:
				if eval.disabledTeams == nil {
					eval.disabledTeams = make(map[string]map[string]bool)
				}
				if eval.disabledTeams[pid] == nil {
					eval.disabledTeams[pid] = make(map[string]bool)
				}
				eval.disabledTeams[pid][sid] = true
				anyDisabledTeams = true
			case PluginScopeSquad:
				if eval.disabledSquads == nil {
					eval.disabledSquads = make(map[string]map[string]bool)
				}
				if eval.disabledSquads[pid] == nil {
					eval.disabledSquads[pid] = make(map[string]bool)
				}
				eval.disabledSquads[pid][sid] = true
				anyDisabledSquads = true
			}
		}
		gRows.Close()
		if !anyDisabledTeams && !anyDisabledSquads {
			return nil
		}

		if eval.callerEmail != "" {
			var role string
			if err := qx.QueryRowContext(ctx, d.rebind(`
				SELECT role FROM members
				WHERE org_id = ? AND lower(email) = ? AND enabled = 1`), orgID, eval.callerEmail).Scan(&role); err == nil {
				if role == "owner" || role == "admin" {
					eval.callerCanManageAny = true
				} else {
					var one int
					if qx.QueryRowContext(ctx, d.rebind(`
						SELECT 1 FROM team_members
						WHERE org_id = ? AND lower(email) = ? AND role = 'admin'
						LIMIT 1`), orgID, eval.callerEmail).Scan(&one) == nil {
						eval.callerCanManageAny = true
					}
				}
			}
		}

		seen := make(map[string]bool, len(ownerEmails)+1)
		emails := make([]string, 0, len(ownerEmails)+1)
		if eval.callerEmail != "" && !eval.callerCanManageAny {
			seen[eval.callerEmail] = true
			emails = append(emails, eval.callerEmail)
		}
		for _, raw := range ownerEmails {
			em := strings.ToLower(strings.TrimSpace(raw))
			if em == "" || seen[em] {
				continue
			}
			seen[em] = true
			emails = append(emails, em)
		}
		if len(emails) == 0 {
			return nil
		}

		const chunkSize = 100
		for start := 0; start < len(emails); start += chunkSize {
			end := start + chunkSize
			if end > len(emails) {
				end = len(emails)
			}
			chunk := emails[start:end]
			ph := strings.Repeat("?,", len(chunk))
			ph = ph[:len(ph)-1]
			args := make([]any, 0, len(chunk)+1)
			args = append(args, orgID)
			for _, em := range chunk {
				args = append(args, em)
			}
			if anyDisabledTeams {
				if tRows, terr := qx.QueryContext(ctx, d.rebind(`
					SELECT lower(email), team_id
					FROM team_members
					WHERE org_id = ? AND lower(email) IN (`+ph+`)`), args...); terr == nil {
					if eval.userTeams == nil {
						eval.userTeams = make(map[string][]string, len(chunk))
					}
					for tRows.Next() {
						var em, tid string
						if tRows.Scan(&em, &tid) == nil {
							eval.userTeams[em] = append(eval.userTeams[em], tid)
						}
					}
					tRows.Close()
				}
			}
			if anyDisabledSquads {
				if sRows, serr := qx.QueryContext(ctx, d.rebind(`
					SELECT lower(email), squad_id, team_id
					FROM squad_members
					WHERE org_id = ? AND lower(email) IN (`+ph+`)`), args...); serr == nil {
					if eval.userSquads == nil {
						eval.userSquads = make(map[string][]squadMembershipRef, len(chunk))
					}
					for sRows.Next() {
						var em, sid, tid string
						if sRows.Scan(&em, &sid, &tid) == nil {
							eval.userSquads[em] = append(eval.userSquads[em], squadMembershipRef{squadID: sid, teamID: tid})
						}
					}
					sRows.Close()
				}
			}
		}
		return nil
	})
	return eval
}

// RecordPluginDocUsage increments the monthly doc counter for orgID/pluginID and reports
// whether this document exceeded the monthly included quota (triggering metered overage).
func (d *DB) RecordPluginDocUsage(ctx context.Context, orgID, pluginID string, now time.Time) (used int, included int, overage bool, sub PluginSubscription, err error) {
	ym := now.UTC().Format("2006-01")
	nowStr := now.UTC().Format(time.RFC3339)
	err = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`SELECT `+pluginSubCols+` FROM org_plugin_subscriptions WHERE org_id = ? AND plugin_id = ?`), orgID, pluginID)
		cur, serr := scanPluginSub(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if serr != nil {
			return serr
		}
		if cur.UsedDocsMonth != ym {
			cur.UsedDocsMonth = ym
			cur.UsedDocsCount = 0
		}
		cur.UsedDocsCount++
		inc := cur.IncludedMonthlyDocs
		if inc <= 0 {
			inc = 100
		}
		cur.UpdatedAt = nowStr
		if _, uerr := qx.ExecContext(ctx, d.rebind(`
			UPDATE org_plugin_subscriptions
			SET used_docs_month = ?, used_docs_count = ?, updated_at = ?
			WHERE org_id = ? AND plugin_id = ?`),
			cur.UsedDocsMonth, cur.UsedDocsCount, nowStr, orgID, pluginID,
		); uerr != nil {
			return uerr
		}
		used = cur.UsedDocsCount
		included = inc
		overage = false
		sub = cur
		return nil
	})
	return
}

// ListAllActivePluginEntitlements returns org_id -> active plugin IDs across all tenants
// so the Session Marketplace entitlement cache stays synchronized.
func (d *DB) ListAllActivePluginEntitlements(ctx context.Context, now time.Time) (map[string][]string, error) {
	out := map[string][]string{}
	err := d.execWorker(ctx, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, `SELECT `+pluginSubCols+` FROM org_plugin_subscriptions`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, serr := scanPluginSub(rows)
			if serr != nil {
				return serr
			}
			if s.Active(now) {
				out[s.OrgID] = append(out[s.OrgID], s.PluginID)
			}
		}
		return rows.Err()
	})
	return out, err
}

// GetSessionPublication returns the current session_publications watermark for
// (orgID, sessionID), or (zero, false, nil) when the session has not yet been published.
func (d *DB) GetSessionPublication(ctx context.Context, orgID, sessionID string) (SessionPublication, bool, error) {
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return SessionPublication{}, false, err
	}
	defer tx.Rollback()

	var pub SessionPublication
	pub.OrgID = orgID
	pub.SessionID = sessionID
	qerr := tx.QueryRowContext(ctx, d.rebind(`
		SELECT session_revision, run_count, latest_run_id, last_finalized_unix, published_at
		FROM session_publications
		WHERE org_id = ? AND session_id = ?`), orgID, sessionID).Scan(
		&pub.SessionRevision, &pub.RunCount, &pub.LatestRunID, &pub.LastFinalizedUnix, &pub.PublishedAt,
	)
	if errors.Is(qerr, sql.ErrNoRows) {
		return SessionPublication{}, false, nil
	}
	if qerr != nil {
		return SessionPublication{}, false, qerr
	}
	return pub, true, nil
}

// RecordSessionPublication atomically updates session_publications for (pub.OrgID, pub.SessionID)
// and returns (assignedRevision, published, err) for Temporal workflow dispatch.
func (d *DB) RecordSessionPublication(ctx context.Context, pub SessionPublication, forceNewRevision bool) (int, bool, error) {
	tx, err := d.begin(ctx, pub.OrgID)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var curRev, curRuns int
	var curLatest string
	qerr := tx.QueryRowContext(ctx, d.rebind(`
		SELECT session_revision, run_count, latest_run_id
		FROM session_publications
		WHERE org_id = ? AND session_id = ?`), pub.OrgID, pub.SessionID).Scan(&curRev, &curRuns, &curLatest)
	exists := qerr == nil
	if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
		return 0, false, qerr
	}
	if exists && !forceNewRevision && curRuns >= pub.RunCount && curLatest == pub.LatestRunID {
		return curRev, false, nil
	}
	nextRev := 1
	if exists {
		nextRev = curRev + 1
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO session_publications (org_id, session_id, session_revision, run_count, latest_run_id, last_finalized_unix, published_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			session_revision = excluded.session_revision,
			run_count = excluded.run_count,
			latest_run_id = excluded.latest_run_id,
			last_finalized_unix = excluded.last_finalized_unix,
			published_at = excluded.published_at`),
		pub.OrgID, pub.SessionID, nextRev, pub.RunCount, pub.LatestRunID, pub.LastFinalizedUnix, nowStr,
	); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return nextRev, true, nil
}

// QueueOutboxEvent appends a message to marketplace_outbox inside orgID's RLS context.
func (d *DB) QueueOutboxEvent(ctx context.Context, rec OutboxRecord) error {
	if rec.ID == "" {
		id, err := contract.NewObjectID()
		if err != nil {
			return err
		}
		rec.ID = "obx_" + id
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	hdrBytes, _ := json.Marshal(rec.Headers)
	return d.execOrg(ctx, rec.OrgID, `
		INSERT INTO marketplace_outbox (id, org_id, topic, msg_key, headers_json, payload_json, overflow_key, attempts, next_attempt_unix, last_error, created_at, published_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, '', ?, '')`,
		rec.ID, rec.OrgID, rec.Topic, rec.Key, string(hdrBytes), rec.PayloadJSON, rec.OverflowKey, rec.CreatedAt,
	)
}

// RecordSessionPublicationAndOutbox atomically updates session_publications (returning
// the assigned monotonic session_revision) and inserts the completed-session outbox record.
func (d *DB) RecordSessionPublicationAndOutbox(ctx context.Context, pub SessionPublication, rec OutboxRecord, forceNewRevision bool) (int, bool, error) {
	tx, err := d.begin(ctx, pub.OrgID)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var curRev, curRuns int
	var curLatest string
	qerr := tx.QueryRowContext(ctx, d.rebind(`
		SELECT session_revision, run_count, latest_run_id
		FROM session_publications
		WHERE org_id = ? AND session_id = ?`), pub.OrgID, pub.SessionID).Scan(&curRev, &curRuns, &curLatest)
	exists := qerr == nil
	if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
		return 0, false, qerr
	}
	if exists && !forceNewRevision && curRuns >= pub.RunCount && curLatest == pub.LatestRunID {
		return curRev, false, nil
	}
	nextRev := 1
	if exists {
		nextRev = curRev + 1
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO session_publications (org_id, session_id, session_revision, run_count, latest_run_id, last_finalized_unix, published_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			session_revision = excluded.session_revision,
			run_count = excluded.run_count,
			latest_run_id = excluded.latest_run_id,
			last_finalized_unix = excluded.last_finalized_unix,
			published_at = excluded.published_at`),
		pub.OrgID, pub.SessionID, nextRev, pub.RunCount, pub.LatestRunID, pub.LastFinalizedUnix, nowStr,
	); err != nil {
		return 0, false, err
	}

	if rec.ID == "" {
		id, err := contract.NewObjectID()
		if err != nil {
			return 0, false, err
		}
		rec.ID = "obx_" + id
	}
	if rec.Headers == nil {
		rec.Headers = map[string]string{}
	}
	rec.Headers["x-session-revision"] = intToStr(nextRev)
	hdrBytes, _ := json.Marshal(rec.Headers)
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO marketplace_outbox (id, org_id, topic, msg_key, headers_json, payload_json, overflow_key, attempts, next_attempt_unix, last_error, created_at, published_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, '', ?, '')`),
		rec.ID, pub.OrgID, rec.Topic, rec.Key, string(hdrBytes), rec.PayloadJSON, rec.OverflowKey, nowStr,
	); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return nextRev, true, nil
}

func intToStr(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// ListPendingOutbox returns unpublished outbox messages ready for delivery.
func (d *DB) ListPendingOutbox(ctx context.Context, nowUnix int64, limit int) ([]OutboxRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []OutboxRecord
	err := d.execWorker(ctx, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, topic, msg_key, headers_json, payload_json, overflow_key, attempts, next_attempt_unix, last_error, created_at
			FROM marketplace_outbox
			WHERE published_at = '' AND next_attempt_unix <= ?
			ORDER BY created_at ASC
			LIMIT ?`), nowUnix, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r OutboxRecord
			var hdrRaw string
			if err := rows.Scan(&r.ID, &r.OrgID, &r.Topic, &r.Key, &hdrRaw, &r.PayloadJSON, &r.OverflowKey, &r.Attempts, &r.NextAttemptUnix, &r.LastError, &r.CreatedAt); err != nil {
				return err
			}
			r.Headers = map[string]string{}
			_ = json.Unmarshal([]byte(hdrRaw), &r.Headers)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// MarkOutboxPublished stamps published_at and clears payload_json once delivered.
func (d *DB) MarkOutboxPublished(ctx context.Context, id string, at time.Time) error {
	return d.execWorker(ctx, func(qx sqlExec) error {
		_, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE marketplace_outbox
			SET published_at = ?, payload_json = '', last_error = ''
			WHERE id = ?`), at.UTC().Format(time.RFC3339Nano), id)
		return err
	})
}

// MarkOutboxFailed increments attempts and backs off next_attempt_unix.
func (d *DB) MarkOutboxFailed(ctx context.Context, id, errMsg string, nextUnix int64) error {
	if len(errMsg) > 500 {
		errMsg = errMsg[:500]
	}
	return d.execWorker(ctx, func(qx sqlExec) error {
		_, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE marketplace_outbox
			SET attempts = attempts + 1, next_attempt_unix = ?, last_error = ?
			WHERE id = ?`), nextUnix, errMsg, id)
		return err
	})
}

const marketplaceRunLightSelect = `runs.id, runs.org_id, runs.owner_email, runs.name, runs.visibility, runs.discoverability, runs.share_id, runs.created_at, runs.created_unix, runs.finalized, CASE WHEN runs.session_title <> '' OR runs.name <> '' THEN '' ELSE SUBSTR(runs.prompt, 1, 240) END, runs.session_id, runs.previous_run_id, runs.is_background, runs.conversation_id, runs.session_title, runs.killed, runs.git_repo, runs.git_branch, runs.workspace, runs.frame_count, runs.screenshot_count, runs.command_count, runs.event_count, runs.last_activity_unix, runs.finalized_at`

func scanMarketplaceRunLight(scan func(dest ...any) error) (RunMeta, error) {
	var run RunMeta
	var fin, isBg, killed int
	err := scan(
		&run.ID, &run.OrgID, &run.OwnerEmail, &run.Name,
		&run.Visibility, &run.Discoverability, &run.ShareID,
		&run.CreatedAt, &run.CreatedUnix, &fin, &run.Prompt,
		&run.SessionID, &run.PreviousRunID, &isBg,
		&run.ConversationID, &run.SessionTitle, &killed,
		&run.GitRepo, &run.GitBranch, &run.Workspace,
		&run.FrameCount, &run.ScreenshotCount, &run.CommandCount, &run.EventCount,
		&run.LastActivityUnix, &run.FinalizedAt,
	)
	run.Finalized = fin != 0
	run.IsBackground = isBg != 0
	run.Killed = killed != 0
	return run, err
}

func (d *DB) queryMarketplaceRunsLight(ctx context.Context, orgID, q string, args ...any) ([]RunMeta, error) {
	var out []RunMeta
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			run, serr := scanMarketplaceRunLight(rows.Scan)
			if serr != nil {
				return serr
			}
			out = append(out, run)
		}
		return rows.Err()
	})
	return out, err
}

// ListRecentOrgRunsForMarketplace loads lightweight recent run metadata (within sinceUnixNano)
// in orgID so completed sessions can be grouped and checked against session_publications
// without reading TOAST prompt/usage blobs or triggering write-side summary recomputation.
func (d *DB) ListRecentOrgRunsForMarketplace(ctx context.Context, orgID string, sinceUnixNano int64, limit int) ([]RunMeta, error) {
	if orgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = 400
	}
	return d.queryMarketplaceRunsLight(ctx, orgID, `
		SELECT `+marketplaceRunLightSelect+`
		FROM runs
		WHERE runs.org_id = ? AND runs.created_unix >= ?
		ORDER BY runs.created_unix DESC, runs.id DESC
		LIMIT ?`, orgID, sinceUnixNano, limit)
}

// ListRecentCompletedSessionCandidates loads lightweight metadata for caller p's recent runs
// so plugin feeds can surface completed un-analyzed session candidates in a single fast index scan.
func (d *DB) ListRecentCompletedSessionCandidates(ctx context.Context, p Principal, limit int) ([]RunMeta, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 80
	}
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := caller == "" && p.KeyID != "" && !p.Session
	if caller == "" && !isOrgKey {
		return nil, nil
	}
	q := `SELECT ` + marketplaceRunLightSelect + ` FROM runs WHERE runs.org_id = ?`
	args := []any{p.OrgID}
	if caller != "" {
		q += ` AND lower(runs.owner_email) = ?`
		args = append(args, caller)
	}
	q += ` AND (runs.finalized = 0 OR (runs.summary_synced = 1 AND (runs.frame_count > 0 OR runs.command_count > 0 OR runs.event_count > 0 OR runs.latest_description <> '')) OR (runs.summary_synced = 0 AND (EXISTS (SELECT 1 FROM frame_meta fm WHERE fm.run_id = runs.id AND fm.org_id = runs.org_id) OR EXISTS (SELECT 1 FROM commands cmd WHERE cmd.run_id = runs.id AND cmd.org_id = runs.org_id) OR EXISTS (SELECT 1 FROM trace_events te WHERE te.run_id = runs.id AND te.org_id = runs.org_id))))`
	q += ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	args = append(args, limit)
	return d.queryMarketplaceRunsLight(ctx, p.OrgID, q, args...)
}

// ListPluginDocumentAuthors returns distinct author emails from pluginID's own document table
// instead of scanning and syncing all raw runs across the organization.
func (d *DB) ListPluginDocumentAuthors(ctx context.Context, p Principal, pluginID string) ([]string, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	var table string
	extraWhere := ""
	args := []any{p.OrgID}
	switch strings.ToLower(strings.TrimSpace(pluginID)) {
	case PluginLastLook:
		table = "plugin_lastlook_documents"
	case PluginAegis, PluginAttest:
		table = "plugin_audit_documents"
		extraWhere = " AND plugin_id = ?"
		args = append(args, strings.ToLower(strings.TrimSpace(pluginID)))
	case PluginDebtRadar:
		table = "plugin_debtradar_documents"
	case PluginPolygraph:
		table = "plugin_polygraph_documents"
	case PluginGuideCraft:
		table = "plugin_guidecraft_documents"
	case PluginSchemaWatch:
		table = "plugin_schemawatch_documents"
	case PluginShipLog:
		table = "plugin_shiplog_documents"
	case PluginStride:
		table = "plugin_stride_documents"
	case PluginTestForge:
		table = "plugin_testforge_documents"
	case PluginSkilled:
		table = "plugin_skilled_documents"
	default:
		return nil, nil
	}
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := caller == "" && p.KeyID != "" && !p.Session
	visClause := ""
	if !isOrgKey {
		if caller == "" {
			return nil, nil
		}
		visClause = " AND (lower(owner_email) = ? OR discoverability <> 'hidden')"
		args = append(args, caller)
	}
	var authors []string
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(
			`SELECT DISTINCT lower(owner_email) FROM `+table+
				` WHERE org_id = ? AND owner_email <> ''`+extraWhere+visClause+
				` ORDER BY 1 LIMIT 100`,
		), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var em string
			if err := rows.Scan(&em); err != nil {
				return err
			}
			authors = append(authors, em)
		}
		return rows.Err()
	})
	return authors, err
}

func appendPluginFeedViewSQL(view string, p Principal, args []any) (string, []any) {
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := caller == "" && p.KeyID != "" && !p.Session
	switch view {
	case "squad":
		return ` AND discoverability = 'squad'`, args
	case "team":
		return ` AND discoverability = 'team'`, args
	case "org":
		return ` AND discoverability = 'org'`, args
	case "shared":
		return ` AND discoverability <> 'hidden'`, args
	case "all":
		if isOrgKey {
			return "", args
		}
		if caller == "" {
			return ` AND 1 = 0`, args
		}
		return ` AND (lower(owner_email) = ? OR discoverability <> 'hidden')`, append(args, caller)
	default: // "mine"
		if isOrgKey {
			return "", args
		}
		if caller == "" {
			return ` AND 1 = 0`, args
		}
		return ` AND lower(owner_email) = ?`, append(args, caller)
	}
}

type feedAccessChecker struct {
	d          *DB
	ctx        context.Context
	p          Principal
	caller     string
	isOrgKey   bool
	squadCache map[string]bool
	teamCache  map[string]bool
}

func (d *DB) newFeedAccessChecker(ctx context.Context, p Principal) *feedAccessChecker {
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	return &feedAccessChecker{
		d:        d,
		ctx:      ctx,
		p:        p,
		caller:   caller,
		isOrgKey: caller == "" && p.KeyID != "" && !p.Session,
	}
}

func (c *feedAccessChecker) sharesSquad(orgID, ownerEmail string) bool {
	key := strings.ToLower(strings.TrimSpace(ownerEmail))
	if c.caller == "" || key == "" {
		return false
	}
	if c.squadCache == nil {
		c.squadCache = make(map[string]bool)
	}
	if v, ok := c.squadCache[key]; ok {
		return v
	}
	v := c.d.SharesSquad(c.ctx, orgID, c.caller, key)
	c.squadCache[key] = v
	return v
}

func (c *feedAccessChecker) sharesTeam(orgID, ownerEmail string) bool {
	key := strings.ToLower(strings.TrimSpace(ownerEmail))
	if c.caller == "" || key == "" {
		return false
	}
	if c.teamCache == nil {
		c.teamCache = make(map[string]bool)
	}
	if v, ok := c.teamCache[key]; ok {
		return v
	}
	v := c.d.SharesTeam(c.ctx, orgID, c.caller, key)
	c.teamCache[key] = v
	return v
}

func (c *feedAccessChecker) canView(orgID, ownerEmail, vis string) bool {
	if vis == contract.VisPublic {
		return true
	}
	if c.p.OrgID == "" || c.p.OrgID != orgID {
		return false
	}
	if c.isOrgKey {
		return true
	}
	if c.caller == "" {
		return false
	}
	if strings.EqualFold(c.caller, ownerEmail) {
		return true
	}
	switch vis {
	case contract.VisOrg:
		return true
	case contract.VisTeam:
		return c.sharesTeam(orgID, ownerEmail)
	case contract.VisSquad:
		return c.sharesSquad(orgID, ownerEmail)
	default:
		return false
	}
}

func (c *feedAccessChecker) canListSessionDoc(orgID, ownerEmail, vis, disc, view string, allowAll bool) bool {
	switch view {
	case "squad":
		if disc != DiscSquad || c.caller == "" || !c.sharesSquad(orgID, ownerEmail) {
			return false
		}
		return c.canView(orgID, ownerEmail, vis)
	case "team":
		if disc != DiscTeam || c.caller == "" || !c.sharesTeam(orgID, ownerEmail) {
			return false
		}
		return c.canView(orgID, ownerEmail, vis)
	case "org":
		if disc != DiscOrg {
			return false
		}
		return c.canView(orgID, ownerEmail, vis)
	case "shared":
		if disc == DiscHidden {
			return false
		}
		return c.canView(orgID, ownerEmail, vis)
	case "all":
		if allowAll {
			if c.isOrgKey && c.p.OrgID != "" && c.p.OrgID == orgID {
				return true
			}
			if c.caller != "" && strings.EqualFold(c.caller, ownerEmail) && c.p.OrgID == orgID {
				return true
			}
			if disc == DiscHidden {
				return false
			}
			return c.canView(orgID, ownerEmail, vis)
		}
		fallthrough
	default: // "mine"
		if c.caller == "" {
			return c.isOrgKey && c.p.OrgID != "" && c.p.OrgID == orgID
		}
		return strings.EqualFold(c.caller, ownerEmail) && c.p.OrgID == orgID
	}
}

func (c *feedAccessChecker) canListLoreOrRadarItem(orgID, ownerEmail, vis, disc, view string) bool {
	if view == "all" {
		if c.isOrgKey && c.p.OrgID != "" && c.p.OrgID == orgID {
			return true
		}
		if c.caller != "" && strings.EqualFold(c.caller, ownerEmail) && c.p.OrgID == orgID {
			return true
		}
		if !c.canView(orgID, ownerEmail, vis) {
			return false
		}
		switch disc {
		case DiscOrg:
			return true
		case DiscTeam:
			return c.caller != "" && c.sharesTeam(orgID, ownerEmail)
		case DiscSquad:
			return c.caller != "" && c.sharesSquad(orgID, ownerEmail)
		default:
			return false
		}
	}
	return c.canListSessionDoc(orgID, ownerEmail, vis, disc, view, false)
}

// AllSessionRunsForOrg resolves all runs belonging to sessionID within orgID
// (including linked subagents and "-bg-task-" suffixed background runs) for snapshot packaging.
func (d *DB) AllSessionRunsForOrg(ctx context.Context, orgID, sessionID string) ([]RunMeta, error) {
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || sessionID == "" {
		return nil, ErrNotFound
	}
	var direct []RunMeta
	if strings.HasPrefix(sessionID, "run:") {
		rid := strings.TrimPrefix(sessionID, "run:")
		found, err := d.listRunsFast(ctx, orgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.id = ? LIMIT 1`, orgID, rid)
		if err != nil {
			return nil, err
		}
		direct = found
	} else {
		bySess, err := d.listRunsFast(ctx, orgID, `
			SELECT `+runBaseSelect+`
			FROM runs
			WHERE runs.org_id = ? AND (runs.session_id = ? OR runs.session_id LIKE ? OR runs.conversation_id = ?)
			ORDER BY runs.created_unix, runs.id
			LIMIT 300`, orgID, sessionID, sessionID+"-bg-task-%", sessionID)
		if err != nil {
			return nil, err
		}
		direct = bySess
	}
	if len(direct) == 0 {
		return nil, ErrNotFound
	}
	anchor := direct[0]
	for _, r := range direct {
		if !r.IsBackground {
			anchor = r
			break
		}
	}
	byID := make(map[string]RunMeta, len(direct))
	for _, r := range direct {
		byID[r.ID] = r
	}
	if chain, err := d.PromptChain(ctx, anchor); err == nil {
		for _, cr := range chain {
			byID[cr.ID] = cr
		}
	}
	out := make([]RunMeta, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// MapSessionPublications returns session_id -> SessionPublication for orgID so
// completion detectors can skip already-published session revisions without write locks.
func (d *DB) MapSessionPublications(ctx context.Context, orgID string) (map[string]SessionPublication, error) {
	out := map[string]SessionPublication{}
	if strings.TrimSpace(orgID) == "" {
		return out, nil
	}
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, session_id, session_revision, run_count, latest_run_id, last_finalized_unix, published_at
			FROM session_publications
			WHERE org_id = ?`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p SessionPublication
			if err := rows.Scan(&p.OrgID, &p.SessionID, &p.SessionRevision, &p.RunCount, &p.LatestRunID, &p.LastFinalizedUnix, &p.PublishedAt); err != nil {
				return err
			}
			out[p.SessionID] = p
		}
		return rows.Err()
	})
	return out, err
}

// ListOrgsWithRecentRuns returns distinct org IDs that have finalized runs since sinceUnixNano.
func (d *DB) ListOrgsWithRecentRuns(ctx context.Context, sinceUnixNano int64, limit int) ([]string, error) {
	if limit <= 0 || limit > 200 {
		limit = 64
	}
	var orgs []string
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT DISTINCT org_id FROM runs
			WHERE finalized = 1 AND created_unix >= ?
			LIMIT ?`), sinceUnixNano, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			orgs = append(orgs, id)
		}
		return rows.Err()
	})
	return orgs, err
}

const lastlookDocCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, verdict, diff_triage, tldr, mermaid_diagram, sections_json, markdown, vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

const lastlookDocSummaryCols = `org_id, session_id, share_id, session_revision, status, title, owner_email, visibility, discoverability, access_set, git_repo, git_branch, harness, model_name, run_count, step_count, screenshot_count, verdict, diff_triage, tldr, '', '{}', '', vertex_model, input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix`

func scanLastLookDoc(scanner interface{ Scan(...any) error }) (LastLookDocument, error) {
	var doc LastLookDocument
	var accessSetInt int
	err := scanner.Scan(
		&doc.OrgID, &doc.SessionID, &doc.ShareID, &doc.SessionRevision, &doc.Status,
		&doc.Title, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &accessSetInt,
		&doc.GitRepo, &doc.GitBranch, &doc.Harness, &doc.ModelName,
		&doc.RunCount, &doc.StepCount, &doc.ScreenshotCount,
		&doc.Verdict, &doc.DiffTriage, &doc.TLDR, &doc.MermaidDiagram,
		&doc.SectionsJSON, &doc.Markdown, &doc.VertexModel,
		&doc.InputTokens, &doc.OutputTokens, &doc.ErrorMessage,
		&doc.CreatedAt, &doc.UpdatedAt, &doc.UpdatedUnix,
	)
	doc.AccessSet = accessSetInt != 0
	if doc.Visibility == "" {
		doc.Visibility = contract.VisPrivate
	}
	if doc.Discoverability == "" {
		doc.Discoverability = contract.DiscHidden
	}
	return doc, err
}

// UpsertLastLookDocument inserts or updates a LastLook plugin document for (org_id, session_id).
func (d *DB) UpsertLastLookDocument(ctx context.Context, doc LastLookDocument) error {
	doc.OrgID = strings.TrimSpace(doc.OrgID)
	doc.SessionID = strings.TrimSpace(doc.SessionID)
	if doc.OrgID == "" || doc.SessionID == "" {
		return ErrInvalidName
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	if doc.CreatedAt == "" {
		doc.CreatedAt = nowStr
	}
	doc.UpdatedAt = nowStr
	doc.UpdatedUnix = now.UnixNano()
	if doc.SessionRevision < 1 {
		doc.SessionRevision = 1
	}
	if !contract.ValidVisibility(doc.Visibility) {
		doc.Visibility = contract.VisPrivate
	}
	doc.Discoverability = contract.ClampDiscoverability(doc.Visibility, doc.Discoverability)
	if doc.ShareID == "" {
		doc.ShareID = d.DeterministicLastLookShareID(doc.OrgID, doc.SessionID)
		if doc.ShareID == "" {
			if sid, serr := contract.NewShareID(); serr == nil {
				doc.ShareID = sid
			}
		}
	}
	if doc.SectionsJSON == "" {
		doc.SectionsJSON = "{}"
	}

	err := d.execOrg(ctx, doc.OrgID, `
		INSERT INTO plugin_lastlook_documents (
			org_id, session_id, share_id, session_revision, status, title, owner_email,
			visibility, discoverability, access_set, git_repo, git_branch, harness, model_name,
			run_count, step_count, screenshot_count, verdict, diff_triage, tldr,
			mermaid_diagram, sections_json, markdown, vertex_model,
			input_tokens, output_tokens, error_message, created_at, updated_at, updated_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, session_id) DO UPDATE SET
			share_id = CASE WHEN plugin_lastlook_documents.share_id <> '' THEN plugin_lastlook_documents.share_id ELSE excluded.share_id END,
			session_revision = excluded.session_revision,
			status = excluded.status,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_lastlook_documents.title END,
			owner_email = CASE WHEN excluded.owner_email <> '' THEN excluded.owner_email ELSE plugin_lastlook_documents.owner_email END,
			visibility = CASE WHEN plugin_lastlook_documents.access_set = 1 THEN plugin_lastlook_documents.visibility ELSE excluded.visibility END,
			discoverability = CASE WHEN plugin_lastlook_documents.access_set = 1 THEN plugin_lastlook_documents.discoverability ELSE excluded.discoverability END,
			access_set = CASE WHEN plugin_lastlook_documents.access_set = 1 THEN 1 ELSE excluded.access_set END,
			git_repo = CASE WHEN excluded.git_repo <> '' THEN excluded.git_repo ELSE plugin_lastlook_documents.git_repo END,
			git_branch = CASE WHEN excluded.git_branch <> '' THEN excluded.git_branch ELSE plugin_lastlook_documents.git_branch END,
			harness = CASE WHEN excluded.harness <> '' THEN excluded.harness ELSE plugin_lastlook_documents.harness END,
			model_name = CASE WHEN excluded.model_name <> '' THEN excluded.model_name ELSE plugin_lastlook_documents.model_name END,
			run_count = CASE WHEN excluded.run_count > 0 THEN excluded.run_count ELSE plugin_lastlook_documents.run_count END,
			step_count = CASE WHEN excluded.step_count > 0 THEN excluded.step_count ELSE plugin_lastlook_documents.step_count END,
			screenshot_count = CASE WHEN excluded.screenshot_count > 0 THEN excluded.screenshot_count ELSE plugin_lastlook_documents.screenshot_count END,
			verdict = CASE WHEN excluded.verdict <> '' THEN excluded.verdict ELSE plugin_lastlook_documents.verdict END,
			diff_triage = CASE WHEN excluded.diff_triage <> '' THEN excluded.diff_triage ELSE plugin_lastlook_documents.diff_triage END,
			tldr = CASE WHEN excluded.tldr <> '' THEN excluded.tldr ELSE plugin_lastlook_documents.tldr END,
			mermaid_diagram = CASE WHEN excluded.mermaid_diagram <> '' THEN excluded.mermaid_diagram ELSE plugin_lastlook_documents.mermaid_diagram END,
			sections_json = CASE WHEN excluded.sections_json <> '{}' THEN excluded.sections_json ELSE plugin_lastlook_documents.sections_json END,
			markdown = CASE WHEN excluded.markdown <> '' THEN excluded.markdown ELSE plugin_lastlook_documents.markdown END,
			vertex_model = CASE WHEN excluded.vertex_model <> '' THEN excluded.vertex_model ELSE plugin_lastlook_documents.vertex_model END,
			input_tokens = CASE WHEN excluded.input_tokens > 0 THEN excluded.input_tokens ELSE plugin_lastlook_documents.input_tokens END,
			output_tokens = CASE WHEN excluded.output_tokens > 0 THEN excluded.output_tokens ELSE plugin_lastlook_documents.output_tokens END,
			error_message = excluded.error_message,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		doc.OrgID, doc.SessionID, doc.ShareID, doc.SessionRevision, doc.Status, doc.Title, doc.OwnerEmail,
		doc.Visibility, doc.Discoverability, boolInt(doc.AccessSet), doc.GitRepo, doc.GitBranch, doc.Harness, doc.ModelName,
		doc.RunCount, doc.StepCount, doc.ScreenshotCount, doc.Verdict, doc.DiffTriage, doc.TLDR,
		doc.MermaidDiagram, doc.SectionsJSON, doc.Markdown, doc.VertexModel,
		doc.InputTokens, doc.OutputTokens, doc.ErrorMessage, doc.CreatedAt, doc.UpdatedAt, doc.UpdatedUnix,
	)
	if err == nil && doc.ShareID != "" {
		_, _ = d.EnsureLastLookLink(ctx, doc.OrgID, doc.SessionID)
	}
	return err
}

// MarkQueuedLastLookFailed transitions an in-flight ('queued' or 'processing') LastLook document
// to 'failed' with a human-readable error message without overwriting 'ready' documents or
// creating rows for sessions that were never queued.
func (d *DB) MarkQueuedLastLookFailed(ctx context.Context, orgID, sessionID, reason string) (bool, error) {
	if d == nil {
		return false, nil
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || sessionID == "" {
		return false, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "LastLook generation could not complete."
	}
	now := time.Now().UTC()
	var updated bool
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		res, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE plugin_lastlook_documents
			SET status = ?, error_message = ?, updated_at = ?, updated_unix = ?
			WHERE org_id = ? AND session_id = ? AND status IN (?, ?)`),
			LastLookStatusFailed, reason, now.Format(time.RFC3339Nano), now.UnixNano(),
			orgID, sessionID, LastLookStatusQueued, LastLookStatusProcessing,
		)
		if err != nil {
			return err
		}
		if n, rerr := res.RowsAffected(); rerr == nil && n > 0 {
			updated = true
		}
		return nil
	})
	return updated, err
}

// MarkStaleLastLookFailed transitions an in-flight ('queued' or 'processing') LastLook document
// to 'failed' only when its updated_unix is at or before staleBeforeUnix (atomic guard so
// a freshly re-queued or newly processing synthesis is never clobbered).
func (d *DB) MarkStaleLastLookFailed(ctx context.Context, orgID, sessionID string, staleBeforeUnix int64, reason string) (bool, error) {
	if d == nil {
		return false, nil
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || sessionID == "" {
		return false, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "LastLook synthesis timed out before completing — click Regenerate to try again."
	}
	now := time.Now().UTC()
	var updated bool
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		res, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE plugin_lastlook_documents
			SET status = ?, error_message = ?, updated_at = ?, updated_unix = ?
			WHERE org_id = ? AND session_id = ? AND status IN (?, ?) AND updated_unix <= ?`),
			LastLookStatusFailed, reason, now.Format(time.RFC3339Nano), now.UnixNano(),
			orgID, sessionID, LastLookStatusQueued, LastLookStatusProcessing, staleBeforeUnix,
		)
		if err != nil {
			return err
		}
		if n, rerr := res.RowsAffected(); rerr == nil && n > 0 {
			updated = true
		}
		return nil
	})
	return updated, err
}

// SyncMarketplaceActiveRevision coordinates active Cloud Run revisions for a service
// in marketplace_runtime_leases so older draining revisions detect when a newer revision
// is live and stop polling Temporal or running background session scans.
func (d *DB) SyncMarketplaceActiveRevision(ctx context.Context, serviceName, revisionName, holderID string, startedUnix, nowUnix, staleAfterSec int64) (superseded bool, activeRevision string, err error) {
	if d == nil {
		return false, revisionName, nil
	}
	revisionName = strings.TrimSpace(revisionName)
	if revisionName == "" {
		return false, "", nil
	}
	serviceName = strings.TrimSpace(serviceName)
	if serviceName == "" {
		serviceName = "default"
	}
	holderID = strings.TrimSpace(holderID)
	if staleAfterSec <= 0 {
		staleAfterSec = 90
	}
	if nowUnix <= 0 {
		nowUnix = time.Now().UTC().Unix()
	}
	if startedUnix <= 0 {
		startedUnix = nowUnix
	}
	leaseKey := "active_revision:" + serviceName
	leaseUntil := nowUnix + staleAfterSec

	err = d.execWorker(ctx, func(qx sqlExec) error {
		var curHolder, curRev string
		var curStarted, curHeartbeat int64
		qerr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT holder_id, revision_name, started_unix, heartbeat_unix
			FROM marketplace_runtime_leases
			WHERE lease_key = ?`), leaseKey).Scan(&curHolder, &curRev, &curStarted, &curHeartbeat)
		exists := qerr == nil
		if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
			return qerr
		}

		// Superseded when a different, newer revision has heartbeated recently.
		if exists && curRev != "" && curRev != revisionName && curHeartbeat >= nowUnix-staleAfterSec {
			if curStarted > startedUnix || (curStarted == startedUnix && curRev > revisionName) {
				superseded = true
				activeRevision = curRev
				return nil
			}
		}

		effectiveStarted := startedUnix
		if exists && curRev == revisionName && curStarted > 0 && curStarted < effectiveStarted {
			// Keep the revision's original rollout start time across horizontal replicas.
			effectiveStarted = curStarted
		}
		_, uerr := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO marketplace_runtime_leases (lease_key, holder_id, revision_name, started_unix, heartbeat_unix, lease_until_unix)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (lease_key) DO UPDATE SET
				holder_id = excluded.holder_id,
				revision_name = excluded.revision_name,
				started_unix = excluded.started_unix,
				heartbeat_unix = excluded.heartbeat_unix,
				lease_until_unix = excluded.lease_until_unix`),
			leaseKey, holderID, revisionName, effectiveStarted, nowUnix, leaseUntil,
		)
		if uerr != nil {
			return uerr
		}
		activeRevision = revisionName
		return nil
	})
	return superseded, activeRevision, err
}

// TryAcquireMarketplaceScanLease atomically claims a short-lived distributed lease for
// periodic ScanCompletedSessions sweeps so multiple replicas or split Cloud Run services
// do not hammer Postgres simultaneously on the same scan interval.
func (d *DB) TryAcquireMarketplaceScanLease(ctx context.Context, leaseKey, holderID string, nowUnix, ttlSec int64) (bool, error) {
	if d == nil {
		return true, nil
	}
	leaseKey = strings.TrimSpace(leaseKey)
	holderID = strings.TrimSpace(holderID)
	if leaseKey == "" || holderID == "" {
		return true, nil
	}
	if ttlSec <= 0 {
		ttlSec = 45
	}
	if nowUnix <= 0 {
		nowUnix = time.Now().UTC().Unix()
	}
	leaseUntil := nowUnix + ttlSec
	var acquired bool
	err := d.execWorker(ctx, func(qx sqlExec) error {
		res, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO marketplace_runtime_leases (lease_key, holder_id, revision_name, started_unix, heartbeat_unix, lease_until_unix)
			VALUES (?, ?, '', ?, ?, ?)
			ON CONFLICT (lease_key) DO UPDATE SET
				holder_id = excluded.holder_id,
				heartbeat_unix = excluded.heartbeat_unix,
				lease_until_unix = excluded.lease_until_unix
			WHERE marketplace_runtime_leases.lease_until_unix <= ?`),
			leaseKey, holderID, nowUnix, nowUnix, leaseUntil, nowUnix,
		)
		if err != nil {
			return err
		}
		if n, rerr := res.RowsAffected(); rerr == nil && n > 0 {
			acquired = true
		}
		return nil
	})
	return acquired, err
}

// SyncLastLookFromSessionRuns keeps a LastLook brief's visibility and discoverability
// synchronized with its underlying session runs until the LastLook brief's own
// sharing controls are explicitly customized (access_set = 1).
func (d *DB) SyncLastLookFromSessionRuns(ctx context.Context, orgID, sessionID string) {
	if d == nil {
		return
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if idx := strings.Index(sessionID, "-bg-task-"); idx > 0 {
		sessionID = sessionID[:idx]
	}
	if orgID == "" || sessionID == "" {
		return
	}
	runs, err := d.AllSessionRunsForOrg(ctx, orgID, sessionID)
	if err != nil || len(runs) == 0 {
		return
	}
	grouped := GroupRunsIntoSessions(runs)
	if len(grouped) == 0 {
		return
	}
	sg := grouped[0]
	for _, g := range grouped {
		if g.SessionID == sessionID {
			sg = g
			break
		}
	}
	vis := sg.Visibility
	if !contract.ValidVisibility(vis) {
		vis = contract.VisPrivate
	}
	disc := contract.ClampDiscoverability(vis, sg.Discoverability)
	now := time.Now().UTC()
	_ = d.execOrg(ctx, orgID, `
		UPDATE plugin_lastlook_documents
		SET visibility = ?, discoverability = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ? AND access_set = 0`,
		vis, disc, now.Format(time.RFC3339Nano), now.UnixNano(), orgID, sessionID,
	)
}

// SetLastLookAccess updates visibility ('private', 'squad', 'team', 'org', 'public')
// and/or discoverability ('hidden', 'squad', 'team', 'org') on a LastLook brief,
// clamping discoverability down when visibility is lowered without an explicit
// discoverability and rejecting discoverability > visibility with ErrScope.
func (d *DB) SetLastLookAccess(ctx context.Context, p Principal, idOrShareID, visibility, discoverability string, setVis, setDisc bool) (LastLookDocument, error) {
	var zero LastLookDocument
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return zero, ErrNotFound
	}
	if setVis && !contract.ValidVisibility(visibility) {
		return zero, ErrScope
	}
	if setDisc && !contract.ValidDiscoverability(discoverability) {
		return zero, ErrScope
	}

	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, d.rebind(`SELECT `+lastlookDocCols+` FROM plugin_lastlook_documents WHERE org_id = ? AND (session_id = ? OR share_id = ?) LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
	cur, serr := scanLastLookDoc(row)
	if errors.Is(serr, sql.ErrNoRows) {
		return zero, ErrNotFound
	}
	if serr != nil {
		return zero, serr
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	isOrgKey := p.KeyID != "" && !p.Session && callerEmail == ""
	if !isOrgKey {
		if callerEmail == "" {
			return zero, ErrForbidden
		}
		if !strings.EqualFold(callerEmail, cur.OwnerEmail) && !d.CanManageOrg(ctx, p.OrgID, callerEmail) {
			return zero, ErrForbidden
		}
	}

	nextVis := cur.Visibility
	if setVis {
		nextVis = visibility
	}
	nextDisc := cur.Discoverability
	if setDisc {
		nextDisc = discoverability
	} else {
		nextDisc = contract.ClampDiscoverability(nextVis, nextDisc)
	}
	if !contract.VisibilityAllowsDiscoverability(nextVis, nextDisc) {
		return zero, ErrScope
	}

	shareID := cur.ShareID
	if shareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			shareID = gen
		}
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	nowUnix := now.UnixNano()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE plugin_lastlook_documents
		SET visibility = ?, discoverability = ?, access_set = 1, share_id = ?, updated_at = ?, updated_unix = ?
		WHERE org_id = ? AND session_id = ?`),
		nextVis, nextDisc, shareID, nowStr, nowUnix, p.OrgID, cur.SessionID,
	); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	_ = d.Audit(ctx, p, "lastlook_access_update", cur.SessionID, nextVis+":"+nextDisc, 0)
	cur.Visibility = nextVis
	cur.Discoverability = nextDisc
	cur.AccessSet = true
	cur.ShareID = shareID
	cur.UpdatedAt = nowStr
	cur.UpdatedUnix = nowUnix
	return cur, nil
}

func (d *DB) canViewLastLookDoc(ctx context.Context, p Principal, doc LastLookDocument) bool {
	if doc.Visibility == contract.VisPublic {
		return true
	}
	if p.OrgID == "" || p.OrgID != doc.OrgID {
		return false
	}
	synth := RunMeta{
		OrgID:           doc.OrgID,
		OwnerEmail:      doc.OwnerEmail,
		Visibility:      doc.Visibility,
		Discoverability: doc.Discoverability,
	}
	return d.CanViewPromptChain(ctx, p, synth)
}

func (d *DB) canListLastLookDocInFeed(ctx context.Context, p Principal, doc LastLookDocument, view string) bool {
	if !d.canViewLastLookDoc(ctx, p, doc) {
		return false
	}
	caller := strings.ToLower(strings.TrimSpace(p.Email))
	switch view {
	case "squad":
		if doc.Discoverability != DiscSquad {
			return false
		}
		return caller != "" && d.SharesSquad(ctx, doc.OrgID, caller, doc.OwnerEmail)
	case "team":
		if doc.Discoverability != DiscTeam {
			return false
		}
		return caller != "" && d.SharesTeam(ctx, doc.OrgID, caller, doc.OwnerEmail)
	case "org":
		return doc.Discoverability == DiscOrg
	case "shared":
		return doc.Discoverability != DiscHidden
	default: // "mine"
		if caller == "" {
			return p.KeyID != "" && !p.Session
		}
		return strings.EqualFold(caller, doc.OwnerEmail)
	}
}

// LastLookDocExistsInOrg reports whether a LastLook document exists in orgID (by session_id or share_id)
// regardless of caller visibility, allowing HTTP handlers to return 403 Forbidden vs 404 Not Found.
func (d *DB) LastLookDocExistsInOrg(ctx context.Context, orgID, idOrShareID string) bool {
	orgID = strings.TrimSpace(orgID)
	idOrShareID = strings.TrimSpace(idOrShareID)
	if orgID == "" || idOrShareID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT 1 FROM plugin_lastlook_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), orgID, idOrShareID, idOrShareID).Scan(&found)
	})
	return err == nil && found == 1
}

// GetLastLookDocument loads one LastLook document (by session_id or share_id) if caller p is permitted to view it.
func (d *DB) GetLastLookDocument(ctx context.Context, p Principal, idOrShareID string) (LastLookDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" || p.OrgID == "" {
		return LastLookDocument{}, ErrNotFound
	}
	var doc LastLookDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+lastlookDocCols+`
			FROM plugin_lastlook_documents
			WHERE org_id = ? AND (session_id = ? OR share_id = ?)
			LIMIT 1`), p.OrgID, idOrShareID, idOrShareID)
		got, serr := scanLastLookDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return LastLookDocument{}, err
	}
	if doc.ShareID == "" {
		if gen, gerr := contract.NewShareID(); gerr == nil {
			doc.ShareID = gen
			_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_lastlook_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
		}
	}
	if !d.canViewLastLookDoc(ctx, p, doc) {
		return LastLookDocument{}, ErrForbidden
	}
	return doc, nil
}

// GetPublicLastLookDocument resolves a publicly shared LastLook brief (visibility == 'public')
// across organizations by session_id or share_id for unauthenticated or external viewers.
func (d *DB) GetPublicLastLookDocument(ctx context.Context, idOrShareID string) (LastLookDocument, error) {
	idOrShareID = strings.TrimSpace(idOrShareID)
	if idOrShareID == "" {
		return LastLookDocument{}, ErrNotFound
	}
	var doc LastLookDocument
	err := d.queryOrg(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`
			SELECT `+lastlookDocCols+`
			FROM plugin_lastlook_documents
			WHERE visibility = 'public' AND (session_id = ? OR share_id = ?)
			ORDER BY updated_unix DESC
			LIMIT 1`), idOrShareID, idOrShareID)
		got, serr := scanLastLookDoc(row)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		doc = got
		return serr
	})
	if err != nil {
		return LastLookDocument{}, err
	}
	return doc, nil
}

// ListLastLookDocuments lists visible LastLook documents for caller p matching f.
func (d *DB) ListLastLookDocuments(ctx context.Context, p Principal, f LastLookFilter) ([]LastLookDocument, error) {
	if p.OrgID == "" {
		return nil, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	view := f.View
	if view == "" {
		view = "mine"
	}
	cols := lastlookDocCols
	if f.SummaryOnly {
		cols = lastlookDocSummaryCols
	}
	var raw []LastLookDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		q := `SELECT ` + cols + ` FROM plugin_lastlook_documents WHERE org_id = ?`
		args := []any{p.OrgID}
		vsql, vargs := appendPluginFeedViewSQL(view, p, args)
		q += vsql
		args = vargs
		if st := strings.ToLower(strings.TrimSpace(f.Status)); st != "" {
			q += ` AND status = ?`
			args = append(args, st)
		}
		if vis := strings.ToLower(strings.TrimSpace(f.Visibility)); vis != "" {
			q += ` AND visibility = ?`
			args = append(args, vis)
		}
		if disc := strings.ToLower(strings.TrimSpace(f.Discoverability)); disc != "" {
			q += ` AND discoverability = ?`
			args = append(args, disc)
		}
		if auth := strings.ToLower(strings.TrimSpace(f.Author)); auth != "" {
			q += ` AND lower(owner_email) = ?`
			args = append(args, auth)
		}
		if repo := strings.TrimSpace(f.Repo); repo != "" {
			q += ` AND lower(git_repo) = ?`
			args = append(args, strings.ToLower(repo))
		}
		if kw := strings.TrimSpace(f.Query); kw != "" {
			like := "%" + strings.ToLower(kw) + "%"
			q += ` AND (lower(title) LIKE ? OR lower(tldr) LIKE ? OR lower(verdict) LIKE ? OR lower(markdown) LIKE ? OR lower(git_repo) LIKE ? OR lower(session_id) LIKE ?)`
			args = append(args, like, like, like, like, like, like)
		}
		q += ` ORDER BY updated_unix DESC, session_id DESC LIMIT ?`
		args = append(args, limit*2)
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanLastLookDoc(rows)
			if serr != nil {
				return serr
			}
			raw = append(raw, doc)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	acl := d.newFeedAccessChecker(ctx, p)
	out := make([]LastLookDocument, 0, len(raw))
	for _, doc := range raw {
		if !acl.canListSessionDoc(doc.OrgID, doc.OwnerEmail, doc.Visibility, doc.Discoverability, view, false) {
			continue
		}
		if doc.ShareID == "" {
			if gen, gerr := contract.NewShareID(); gerr == nil {
				doc.ShareID = gen
				_ = d.execOrg(ctx, doc.OrgID, `UPDATE plugin_lastlook_documents SET share_id = ? WHERE org_id = ? AND session_id = ? AND share_id = ''`, gen, doc.OrgID, doc.SessionID)
			}
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// LastLookStatusMap returns session_id -> LastLookDocument summary (status, revision, verdict)
// for a batch of session IDs in p.OrgID so /app/sessions can show inline LastLook badges.
func (d *DB) LastLookStatusMap(ctx context.Context, p Principal, sessionIDs []string) map[string]LastLookDocument {
	out := map[string]LastLookDocument{}
	if d == nil || p.OrgID == "" || len(sessionIDs) == 0 {
		return out
	}
	dedup := make([]string, 0, len(sessionIDs))
	seen := map[string]bool{}
	for _, id := range sessionIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			dedup = append(dedup, id)
		}
	}
	if len(dedup) == 0 {
		return out
	}
	inClause, inArgs := buildInClause(p.OrgID, dedup)
	_ = d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, session_id, session_revision, status, owner_email, visibility, discoverability, verdict
			FROM plugin_lastlook_documents
			WHERE org_id = ? AND session_id IN (`+inClause+`)`), inArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc LastLookDocument
			if err := rows.Scan(&doc.OrgID, &doc.SessionID, &doc.SessionRevision, &doc.Status, &doc.OwnerEmail, &doc.Visibility, &doc.Discoverability, &doc.Verdict); err != nil {
				return err
			}
			if d.canViewLastLookDoc(ctx, p, doc) {
				out[doc.SessionID] = doc
			}
		}
		return rows.Err()
	})
	return out
}

// ListRecentLastLookActivity returns LastLook documents updated since sinceUnixNano in p.OrgID
// that caller p is allowed to view, used to stream live LastLook status into web/desktop widgets.
func (d *DB) ListRecentLastLookActivity(ctx context.Context, p Principal, sinceUnixNano int64, limit int) ([]LastLookDocument, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var raw []LastLookDocument
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT `+lastlookDocCols+`
			FROM plugin_lastlook_documents
			WHERE org_id = ? AND updated_unix >= ?
			ORDER BY updated_unix DESC, session_id DESC
			LIMIT ?`), p.OrgID, sinceUnixNano, limit*2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			doc, serr := scanLastLookDoc(rows)
			if serr != nil {
				return serr
			}
			raw = append(raw, doc)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	out := make([]LastLookDocument, 0, len(raw))
	for _, doc := range raw {
		if !d.canViewLastLookDoc(ctx, p, doc) {
			continue
		}
		out = append(out, doc)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
