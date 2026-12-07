package tenant

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// DemoRequest is a public product demo questionnaire submitted from /demo
// (no sign-in required; optionally linked to an org when submitted by a signed-in user).
type DemoRequest struct {
	ID               string   `json:"id"`
	ContactName      string   `json:"contact_name"`
	WorkEmail        string   `json:"work_email"`
	CompanyName      string   `json:"company_name,omitempty"`
	Features         []string `json:"features,omitempty"`
	FeaturesOther    string   `json:"features_other,omitempty"`
	Agents           []string `json:"agents,omitempty"`
	AgentsOther      string   `json:"agents_other,omitempty"`
	UseCases         []string `json:"use_cases,omitempty"`
	UseCasesOther    string   `json:"use_cases_other,omitempty"`
	TeamSize         string   `json:"team_size,omitempty"`
	Notes            string   `json:"notes,omitempty"`
	OrgID            string   `json:"org_id,omitempty"`
	SubmittedByEmail string   `json:"submitted_by_email,omitempty"`
	SourceReferrer   string   `json:"source_referrer,omitempty"`
	Status           string   `json:"status"`
	AdminNotes       string   `json:"admin_notes,omitempty"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
}

// ValidDemoRequestStatus reports whether s is a supported demo request triage status.
func ValidDemoRequestStatus(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "new", "scheduled", "contacted", "qualified", "closed":
		return true
	default:
		return false
	}
}

// CreateDemoRequest persists a new public demo questionnaire submission into demo_requests.
// Under PostgreSQL forced RLS, it uses the insert-only public_demo_submit policy so
// unauthenticated writes cannot read or modify existing rows.
func (d *DB) CreateDemoRequest(ctx context.Context, in DemoRequest) (DemoRequest, error) {
	contactName := cleanBoundedString(in.ContactName, 160)
	if contactName == "" {
		return DemoRequest{}, errors.New("name is required")
	}
	workEmail, err := cleanInquiryEmail(in.WorkEmail)
	if err != nil {
		return DemoRequest{}, err
	}
	features := cleanBoundedSlice(in.Features, 16, 80)
	featuresOther := cleanBoundedString(in.FeaturesOther, 240)
	if len(features) == 0 && featuresOther == "" {
		return DemoRequest{}, errors.New("please select at least one feature you are interested in")
	}
	useCases := cleanBoundedSlice(in.UseCases, 16, 80)
	useCasesOther := cleanBoundedString(in.UseCasesOther, 240)
	if len(useCases) == 0 && useCasesOther == "" {
		return DemoRequest{}, errors.New("please select at least one goal for using 23step")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	out := DemoRequest{
		ID:               "demo_" + hex.EncodeToString(mustRand(8)),
		ContactName:      contactName,
		WorkEmail:        workEmail,
		CompanyName:      cleanBoundedString(in.CompanyName, 160),
		Features:         features,
		FeaturesOther:    featuresOther,
		Agents:           cleanBoundedSlice(in.Agents, 16, 80),
		AgentsOther:      cleanBoundedString(in.AgentsOther, 240),
		UseCases:         useCases,
		UseCasesOther:    useCasesOther,
		TeamSize:         cleanBoundedString(in.TeamSize, 64),
		Notes:            cleanBoundedString(in.Notes, 4000),
		OrgID:            cleanBoundedString(in.OrgID, 128),
		SubmittedByEmail: strings.ToLower(cleanBoundedString(in.SubmittedByEmail, 254)),
		SourceReferrer:   cleanBoundedString(in.SourceReferrer, 512),
		Status:           "new",
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	marshalList := func(items []string) (string, error) {
		if len(items) == 0 {
			return "[]", nil
		}
		b, merr := json.Marshal(items)
		if merr != nil {
			return "", merr
		}
		return string(b), nil
	}
	featuresJSON, err := marshalList(out.Features)
	if err != nil {
		return DemoRequest{}, err
	}
	agentsJSON, err := marshalList(out.Agents)
	if err != nil {
		return DemoRequest{}, err
	}
	useCasesJSON, err := marshalList(out.UseCases)
	if err != nil {
		return DemoRequest{}, err
	}

	tx, err := d.beginFlags(ctx, "", map[string]string{"public_demo_submit": "1"})
	if err != nil {
		return DemoRequest{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO demo_requests (
			id, contact_name, work_email, company_name,
			features_json, features_other, agents_json, agents_other,
			use_cases_json, use_cases_other, team_size, notes,
			org_id, submitted_by_email, source_referrer,
			status, admin_notes, created_at, updated_at
		) VALUES (
			?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?,
			?, '', ?, ?
		)`),
		out.ID, out.ContactName, out.WorkEmail, out.CompanyName,
		featuresJSON, out.FeaturesOther, agentsJSON, out.AgentsOther,
		useCasesJSON, out.UseCasesOther, out.TeamSize, out.Notes,
		out.OrgID, out.SubmittedByEmail, out.SourceReferrer,
		out.Status, out.CreatedAt, out.UpdatedAt,
	); err != nil {
		return DemoRequest{}, err
	}

	if err := tx.Commit(); err != nil {
		return DemoRequest{}, err
	}
	return out, nil
}

const demoRequestColumns = `id, contact_name, work_email, company_name, features_json, features_other, agents_json, agents_other, use_cases_json, use_cases_other, team_size, notes, org_id, submitted_by_email, source_referrer, status, admin_notes, created_at, updated_at`

func scanDemoRequest(scan func(dest ...any) error) (DemoRequest, error) {
	var out DemoRequest
	var featuresRaw, agentsRaw, useCasesRaw string
	err := scan(
		&out.ID, &out.ContactName, &out.WorkEmail, &out.CompanyName,
		&featuresRaw, &out.FeaturesOther, &agentsRaw, &out.AgentsOther,
		&useCasesRaw, &out.UseCasesOther, &out.TeamSize, &out.Notes,
		&out.OrgID, &out.SubmittedByEmail, &out.SourceReferrer,
		&out.Status, &out.AdminNotes, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return out, err
	}
	if strings.TrimSpace(featuresRaw) != "" {
		_ = json.Unmarshal([]byte(featuresRaw), &out.Features)
	}
	if strings.TrimSpace(agentsRaw) != "" {
		_ = json.Unmarshal([]byte(agentsRaw), &out.Agents)
	}
	if strings.TrimSpace(useCasesRaw) != "" {
		_ = json.Unmarshal([]byte(useCasesRaw), &out.UseCases)
	}
	return out, nil
}

// AdminGetDemoRequest fetches a single demo request by ID. Callers outside /app/admin
// must verify an unforgeable signed receipt before invoking this method.
func (d *DB) AdminGetDemoRequest(ctx context.Context, id string) (DemoRequest, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return DemoRequest{}, ErrNotFound
	}
	var out DemoRequest
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		row := qx.QueryRowContext(ctx, d.rebind(`SELECT `+demoRequestColumns+` FROM demo_requests WHERE id = ?`), id)
		item, err := scanDemoRequest(row.Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		out = item
		return err
	})
	return out, err
}

// AdminListDemoRequests lists public demo requests ordered with untriaged items first.
func (d *DB) AdminListDemoRequests(ctx context.Context, status string, limit int) ([]DemoRequest, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	q := `SELECT ` + demoRequestColumns + ` FROM demo_requests WHERE 1=1`
	var args []any
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "" && status != "all" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY CASE status WHEN 'new' THEN 0 WHEN 'scheduled' THEN 1 WHEN 'contacted' THEN 2 WHEN 'qualified' THEN 3 ELSE 4 END, created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	var out []DemoRequest
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanDemoRequest(rows.Scan)
			if err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// AdminCountNewDemoRequests returns the count of untriaged ('new') demo requests.
func (d *DB) AdminCountNewDemoRequests(ctx context.Context) (int, error) {
	var cnt int
	err := d.withAdmin(ctx, "", func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, `SELECT COUNT(1) FROM demo_requests WHERE status = 'new'`).Scan(&cnt)
	})
	return cnt, err
}

// AdminUpdateDemoRequestStatus updates triage status and optional internal notes for a demo request.
func (d *DB) AdminUpdateDemoRequestStatus(ctx context.Context, id, status, adminNotes string) error {
	id = strings.TrimSpace(id)
	status = strings.ToLower(strings.TrimSpace(status))
	if id == "" {
		return ErrNotFound
	}
	if !ValidDemoRequestStatus(status) {
		return errors.New("invalid demo request status")
	}
	adminNotes = cleanBoundedString(adminNotes, 2000)
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := d.beginFlags(ctx, "", map[string]string{"admin_access": "1"})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE demo_requests
		SET status = ?, admin_notes = ?, updated_at = ?
		WHERE id = ?`), status, adminNotes, now, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}
