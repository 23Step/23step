package tenant

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"
)

// EnterpriseWorkspaceSnapshot captures an organization's real usage and plan
// context at the moment an Enterprise inquiry is submitted.
type EnterpriseWorkspaceSnapshot struct {
	OrgID             string   `json:"org_id"`
	OrgName           string   `json:"org_name"`
	PrimaryDomain     string   `json:"primary_domain,omitempty"`
	OwnerEmail        string   `json:"owner_email,omitempty"`
	Plan              string   `json:"plan"`
	PlanStatus        string   `json:"plan_status"`
	StripeCustomer    string   `json:"stripe_customer,omitempty"`
	MemberCount       int      `json:"member_count"`
	EnabledMembers    int      `json:"enabled_members"`
	TeamCount         int      `json:"team_count"`
	RunsLast31d       int      `json:"runs_last_31d"`
	AICreditsUsed     int      `json:"ai_credits_used"`
	AICreditsLimit    int      `json:"ai_credits_limit"`
	RetentionLabel    string   `json:"retention_label,omitempty"`
	ActivePlugins     []string `json:"active_plugins,omitempty"`
	DetectedHarnesses []string `json:"detected_harnesses,omitempty"`
	IdentityProviders []string `json:"identity_providers,omitempty"`
}

// EnterpriseInquiry is a customer request submitted from /app/billing/enterprise.
type EnterpriseInquiry struct {
	ID                string                      `json:"id"`
	OrgID             string                      `json:"org_id"`
	OrgName           string                      `json:"org_name"`
	SubmittedByEmail  string                      `json:"submitted_by_email"`
	ContactName       string                      `json:"contact_name"`
	WorkEmail         string                      `json:"work_email"`
	CompanyName       string                      `json:"company_name"`
	RoleTitle         string                      `json:"role_title,omitempty"`
	SeatsNeeded       string                      `json:"seats_needed"`
	MonthlyVolume     string                      `json:"monthly_volume,omitempty"`
	CodingAgents      []string                    `json:"coding_agents,omitempty"`
	Capabilities      []string                    `json:"capabilities,omitempty"`
	RetentionNeeds    string                      `json:"retention_needs,omitempty"`
	SSOProvider       string                      `json:"sso_provider,omitempty"`
	DeploymentModel   string                      `json:"deployment_model,omitempty"`
	Timeline          string                      `json:"timeline"`
	BillingPreference string                      `json:"billing_preference,omitempty"`
	Notes             string                      `json:"notes,omitempty"`
	Snapshot          EnterpriseWorkspaceSnapshot `json:"snapshot"`
	Status            string                      `json:"status"`
	AdminNotes        string                      `json:"admin_notes,omitempty"`
	CreatedAt         string                      `json:"created_at"`
	UpdatedAt         string                      `json:"updated_at"`
}

// ValidEnterpriseInquiryStatus reports whether s is a supported inquiry triage status.
func ValidEnterpriseInquiryStatus(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "new", "contacted", "qualified", "closed":
		return true
	default:
		return false
	}
}

func cleanBoundedString(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes]))
}

func cleanBoundedSlice(items []string, maxItems, maxRunes int) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := cleanBoundedString(raw, maxRunes)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
		if maxItems > 0 && len(out) >= maxItems {
			break
		}
	}
	return out
}

func cleanInquiryEmail(raw string) (string, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" || len(raw) > 254 {
		return "", errors.New("valid work email is required")
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || addr == nil || !strings.Contains(addr.Address, "@") {
		return "", errors.New("valid work email is required")
	}
	clean := strings.ToLower(strings.TrimSpace(addr.Address))
	if clean != raw {
		return "", errors.New("valid work email is required")
	}
	return clean, nil
}

// CreateEnterpriseInquiry persists a new Enterprise billing inquiry within the
// caller's organization RLS boundary and records an audit log entry.
func (d *DB) CreateEnterpriseInquiry(ctx context.Context, p Principal, in EnterpriseInquiry) (EnterpriseInquiry, error) {
	orgID := strings.TrimSpace(p.OrgID)
	if orgID == "" {
		return EnterpriseInquiry{}, ErrNotFound
	}
	contactName := cleanBoundedString(in.ContactName, 160)
	if contactName == "" {
		return EnterpriseInquiry{}, errors.New("full name is required")
	}
	workEmail, err := cleanInquiryEmail(in.WorkEmail)
	if err != nil {
		return EnterpriseInquiry{}, err
	}
	companyName := cleanBoundedString(in.CompanyName, 160)
	if companyName == "" {
		return EnterpriseInquiry{}, errors.New("company or organization name is required")
	}
	seatsNeeded := cleanBoundedString(in.SeatsNeeded, 64)
	if seatsNeeded == "" {
		return EnterpriseInquiry{}, errors.New("target seats / team size is required")
	}
	timeline := cleanBoundedString(in.Timeline, 64)
	if timeline == "" {
		return EnterpriseInquiry{}, errors.New("target timeline is required")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	out := EnterpriseInquiry{
		ID:                "ent_" + hex.EncodeToString(mustRand(8)),
		OrgID:             orgID,
		OrgName:           cleanBoundedString(in.OrgName, 160),
		SubmittedByEmail:  strings.ToLower(strings.TrimSpace(p.Email)),
		ContactName:       contactName,
		WorkEmail:         workEmail,
		CompanyName:       companyName,
		RoleTitle:         cleanBoundedString(in.RoleTitle, 120),
		SeatsNeeded:       seatsNeeded,
		MonthlyVolume:     cleanBoundedString(in.MonthlyVolume, 64),
		CodingAgents:      cleanBoundedSlice(in.CodingAgents, 16, 64),
		Capabilities:      cleanBoundedSlice(in.Capabilities, 16, 80),
		RetentionNeeds:    cleanBoundedString(in.RetentionNeeds, 64),
		SSOProvider:       cleanBoundedString(in.SSOProvider, 64),
		DeploymentModel:   cleanBoundedString(in.DeploymentModel, 64),
		Timeline:          timeline,
		BillingPreference: cleanBoundedString(in.BillingPreference, 64),
		Notes:             cleanBoundedString(in.Notes, 4000),
		Snapshot:          in.Snapshot,
		Status:            "new",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if out.OrgName == "" {
		out.OrgName = out.Snapshot.OrgName
	}
	if out.Snapshot.OrgID == "" {
		out.Snapshot.OrgID = orgID
	}

	agentsJSON, err := json.Marshal(out.CodingAgents)
	if err != nil {
		return EnterpriseInquiry{}, err
	}
	if out.CodingAgents == nil {
		agentsJSON = []byte("[]")
	}
	capsJSON, err := json.Marshal(out.Capabilities)
	if err != nil {
		return EnterpriseInquiry{}, err
	}
	if out.Capabilities == nil {
		capsJSON = []byte("[]")
	}
	snapJSON, err := json.Marshal(out.Snapshot)
	if err != nil {
		return EnterpriseInquiry{}, err
	}

	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return EnterpriseInquiry{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO enterprise_inquiries (
			id, org_id, org_name, submitted_by_email,
			contact_name, work_email, company_name, role_title,
			seats_needed, monthly_volume, coding_agents_json, capabilities_json,
			retention_needs, sso_provider, deployment_model,
			timeline, billing_preference, notes, snapshot_json,
			status, admin_notes, created_at, updated_at
		) VALUES (
			?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?,
			?, ?, ?, ?,
			?, '', ?, ?
		)`),
		out.ID, out.OrgID, out.OrgName, out.SubmittedByEmail,
		out.ContactName, out.WorkEmail, out.CompanyName, out.RoleTitle,
		out.SeatsNeeded, out.MonthlyVolume, string(agentsJSON), string(capsJSON),
		out.RetentionNeeds, out.SSOProvider, out.DeploymentModel,
		out.Timeline, out.BillingPreference, out.Notes, string(snapJSON),
		out.Status, out.CreatedAt, out.UpdatedAt,
	); err != nil {
		return EnterpriseInquiry{}, err
	}

	actor := out.SubmittedByEmail
	if actor == "" {
		actor = p.UserID
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at)
		VALUES (?, '', ?, 'enterprise_inquiry', ?, 0, ?, ?)`),
		orgID, actor, out.ID, out.SeatsNeeded+":"+out.Timeline, now); err != nil {
		return EnterpriseInquiry{}, err
	}

	if err := tx.Commit(); err != nil {
		return EnterpriseInquiry{}, err
	}
	return out, nil
}

const enterpriseInquiryColumns = `id, org_id, org_name, submitted_by_email, contact_name, work_email, company_name, role_title, seats_needed, monthly_volume, coding_agents_json, capabilities_json, retention_needs, sso_provider, deployment_model, timeline, billing_preference, notes, snapshot_json, status, admin_notes, created_at, updated_at`

func scanEnterpriseInquiry(scan func(dest ...any) error) (EnterpriseInquiry, error) {
	var out EnterpriseInquiry
	var agentsRaw, capsRaw, snapRaw string
	err := scan(
		&out.ID, &out.OrgID, &out.OrgName, &out.SubmittedByEmail,
		&out.ContactName, &out.WorkEmail, &out.CompanyName, &out.RoleTitle,
		&out.SeatsNeeded, &out.MonthlyVolume, &agentsRaw, &capsRaw,
		&out.RetentionNeeds, &out.SSOProvider, &out.DeploymentModel,
		&out.Timeline, &out.BillingPreference, &out.Notes, &snapRaw,
		&out.Status, &out.AdminNotes, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return out, err
	}
	if strings.TrimSpace(agentsRaw) != "" {
		_ = json.Unmarshal([]byte(agentsRaw), &out.CodingAgents)
	}
	if strings.TrimSpace(capsRaw) != "" {
		_ = json.Unmarshal([]byte(capsRaw), &out.Capabilities)
	}
	if strings.TrimSpace(snapRaw) != "" {
		_ = json.Unmarshal([]byte(snapRaw), &out.Snapshot)
	}
	return out, nil
}

// GetEnterpriseInquiry returns a single inquiry belonging to orgID.
func (d *DB) GetEnterpriseInquiry(ctx context.Context, orgID, id string) (EnterpriseInquiry, error) {
	orgID = strings.TrimSpace(orgID)
	id = strings.TrimSpace(id)
	if orgID == "" || id == "" {
		return EnterpriseInquiry{}, ErrNotFound
	}
	var out EnterpriseInquiry
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`SELECT `+enterpriseInquiryColumns+` FROM enterprise_inquiries WHERE org_id = ? AND id = ?`), orgID, id)
		item, err := scanEnterpriseInquiry(row.Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		out = item
		return err
	})
	return out, err
}

// LatestEnterpriseInquiry returns the most recently submitted Enterprise inquiry for orgID, if any.
func (d *DB) LatestEnterpriseInquiry(ctx context.Context, orgID string) (EnterpriseInquiry, bool, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return EnterpriseInquiry{}, false, nil
	}
	var out EnterpriseInquiry
	var found bool
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`SELECT `+enterpriseInquiryColumns+` FROM enterprise_inquiries WHERE org_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`), orgID)
		item, err := scanEnterpriseInquiry(row.Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = item
		found = true
		return nil
	})
	return out, found, err
}

// ListOrgEnterpriseInquiries returns recent Enterprise inquiries submitted by orgID.
func (d *DB) ListOrgEnterpriseInquiries(ctx context.Context, orgID string, limit int) ([]EnterpriseInquiry, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil, nil
	}
	if limit < 1 || limit > 50 {
		limit = 10
	}
	var out []EnterpriseInquiry
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`SELECT `+enterpriseInquiryColumns+` FROM enterprise_inquiries WHERE org_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`), orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanEnterpriseInquiry(rows.Scan)
			if err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// OrgRecentHarnesses returns distinct AI coding harnesses recently observed in orgID's runs.
func (d *DB) OrgRecentHarnesses(ctx context.Context, orgID string, limit int) ([]string, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return nil, nil
	}
	if limit < 1 || limit > 30 {
		limit = 12
	}
	var out []string
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT primary_harness
			FROM runs
			WHERE org_id = ? AND primary_harness <> ''
			GROUP BY primary_harness
			ORDER BY MAX(created_unix) DESC
			LIMIT ?`), orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			if h = strings.TrimSpace(h); h != "" {
				out = append(out, h)
			}
		}
		return rows.Err()
	})
	return out, err
}

// AdminListEnterpriseInquiries lists submitted Enterprise billing inquiries across all orgs.
func (d *DB) AdminListEnterpriseInquiries(ctx context.Context, status string, limit int) ([]EnterpriseInquiry, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	q := `SELECT ` + enterpriseInquiryColumns + ` FROM enterprise_inquiries WHERE 1=1`
	var args []any
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "" && status != "all" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY CASE status WHEN 'new' THEN 0 WHEN 'contacted' THEN 1 WHEN 'qualified' THEN 2 ELSE 3 END, created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	var out []EnterpriseInquiry
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanEnterpriseInquiry(rows.Scan)
			if err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// AdminCountNewEnterpriseInquiries returns the count of untriaged ('new') Enterprise inquiries.
func (d *DB) AdminCountNewEnterpriseInquiries(ctx context.Context) (int, error) {
	var cnt int
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, `SELECT COUNT(1) FROM enterprise_inquiries WHERE status = 'new'`).Scan(&cnt)
	})
	return cnt, err
}

// AdminUpdateEnterpriseInquiryStatus updates triage status and optional internal notes for an inquiry.
func (d *DB) AdminUpdateEnterpriseInquiryStatus(ctx context.Context, actorEmail, id, status, adminNotes string) error {
	id = strings.TrimSpace(id)
	status = strings.ToLower(strings.TrimSpace(status))
	if id == "" {
		return ErrNotFound
	}
	if !ValidEnterpriseInquiryStatus(status) {
		return errors.New("invalid inquiry status")
	}
	adminNotes = cleanBoundedString(adminNotes, 2000)
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := d.beginFlags(ctx, "", map[string]string{"admin_access": "1"})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var orgID string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT org_id FROM enterprise_inquiries WHERE id = ?`), id).Scan(&orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE enterprise_inquiries
		SET status = ?, admin_notes = ?, updated_at = ?
		WHERE id = ?`), status, adminNotes, now, id); err != nil {
		return err
	}
	actor := "admin:" + strings.ToLower(strings.TrimSpace(actorEmail))
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO audit_log (org_id, key_id, user_id, tool, step_id, bytes, outcome, at)
		VALUES (?, '', ?, 'admin_enterprise_inquiry_status', ?, 0, ?, ?)`),
		orgID, actor, id, status, now); err != nil {
		return err
	}
	return tx.Commit()
}
