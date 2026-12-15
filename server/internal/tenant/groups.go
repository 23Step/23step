package tenant

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

// OrgMember describes one member of an organization subscription.
type OrgMember struct {
	Email            string
	Role             string
	Enabled          bool
	NotifySquads     bool
	NotifyTeams      bool
	NotifyBackground bool
	NotifyPlugins    bool
	AppVersion       string
	AppCommit        string
	AppRevision      string
	AppVersionAt     string
}

// NotificationSettings stores per-member live notification and opt-in UI preferences.
type NotificationSettings struct {
	NotifySquads       bool
	NotifyTeams        bool
	NotifyBackground   bool
	NotifyPlugins      bool
	ShowProgressBar    bool
	HasShowProgressBar bool
	AskIn23step                bool
	HasAskIn23step             bool
	AskIn23stepTimeoutSec      int
	HasAskIn23stepTimeoutSec   bool
	CommitReady                bool
	HasCommitReady             bool
	AutoLaunchCommitActions    bool
	HasAutoLaunchCommitActions bool
}

// Team is an optional group designated from organization members.
type Team struct {
	ID          string
	OrgID       string
	Name        string
	CreatedAt   string
	Members     []string
	Admins      []string
	MemberRoles map[string]string
}

// IsAdmin reports whether email has the 'admin' role in this team.
func (t Team) IsAdmin(email string) bool {
	if len(t.MemberRoles) == 0 {
		return false
	}
	return t.MemberRoles[strings.ToLower(strings.TrimSpace(email))] == "admin"
}

// Squad is an optional group designated from a team's members.
type Squad struct {
	ID        string
	OrgID     string
	TeamID    string
	TeamName  string
	Name      string
	CreatedAt string
	Members   []string
}

func cleanGroupName(raw string) (string, error) {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ErrInvalidName
	}
	if utf8.RuneCountInString(s) > 80 {
		runes := []rune(s)
		s = strings.TrimSpace(string(runes[:80]))
	}
	if s == "" {
		return "", ErrInvalidName
	}
	return s, nil
}

func cleanMemberEmail(raw string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(raw))
	if e == "" || len(e) > 254 || strings.ContainsAny(e, " \t\r\n") {
		return "", ErrInvalidName
	}
	at := strings.IndexByte(e, '@')
	if at <= 0 || at == len(e)-1 || strings.IndexByte(e[at+1:], '@') >= 0 {
		return "", ErrInvalidName
	}
	return e, nil
}

// CanViewPromptChain reports whether p can view run's prompt and session chain,
// taking squad, team, and org membership into account.
func (d *DB) CanViewPromptChain(ctx context.Context, p Principal, run RunMeta) bool {
	if p.SeesPromptChain(run) {
		return true
	}
	if d == nil || p.Email == "" || p.OrgID == "" || p.OrgID != run.OrgID {
		return false
	}
	switch run.Visibility {
	case "team":
		return d.SharesTeam(ctx, run.OrgID, run.OwnerEmail, p.Email)
	case "squad":
		return d.SharesSquad(ctx, run.OrgID, run.OwnerEmail, p.Email)
	default:
		return false
	}
}

// ListOrgMembers lists everyone on the org subscription, owner first.
func (d *DB) ListOrgMembers(ctx context.Context, orgID string) ([]OrgMember, error) {
	var out []OrgMember
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT email, role, enabled, notify_squads, notify_teams, notify_background, notify_plugins, app_version, app_commit, app_revision, app_version_at
			FROM members
			WHERE org_id = ?
			ORDER BY CASE role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END, enabled DESC, lower(email)`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m OrgMember
			var en, ns, nt, nb, np int
			if err := rows.Scan(&m.Email, &m.Role, &en, &ns, &nt, &nb, &np, &m.AppVersion, &m.AppCommit, &m.AppRevision, &m.AppVersionAt); err != nil {
				return err
			}
			m.Enabled = en != 0 || m.Role == "owner"
			m.NotifySquads = ns != 0
			m.NotifyTeams = nt != 0
			m.NotifyBackground = nb != 0
			m.NotifyPlugins = np != 0
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// AddOrgMember adds an email to the organization as an enabled member without downgrading existing roles.
func (d *DB) AddOrgMember(ctx context.Context, p Principal, email string) error {
	_, err := d.AddOrgMembers(ctx, p, email, true)
	return err
}

// AddOrgMembers parses one or more comma/whitespace/newline-separated emails and adds them to the org.
func (d *DB) AddOrgMembers(ctx context.Context, p Principal, raw string, enabled bool) ([]string, error) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\r' || r == '\n'
	})
	if len(parts) == 0 {
		return nil, ErrInvalidName
	}
	seen := make(map[string]bool, len(parts))
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		clean, err := cleanMemberEmail(part)
		if err != nil {
			return nil, err
		}
		if !seen[clean] {
			seen[clean] = true
			cleaned = append(cleaned, clean)
		}
	}
	enInt := boolInt(enabled)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if enabled {
		org, err := d.orgTx(ctx, tx, p.OrgID)
		if err != nil {
			return nil, err
		}
		if seatLimit := org.PlanSeatLimit(); seatLimit > 0 {
			curEnabled, err := d.countEnabledMembersTx(ctx, tx, p.OrgID)
			if err != nil {
				return nil, err
			}
			netNew := 0
			for _, clean := range cleaned {
				var role string
				var curEn int
				qerr := tx.QueryRowContext(ctx, d.rebind(`SELECT role, enabled FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean).Scan(&role, &curEn)
				if errors.Is(qerr, sql.ErrNoRows) {
					netNew++
					continue
				}
				if qerr != nil {
					return nil, qerr
				}
				if curEn == 0 && role != "owner" {
					netNew++
				}
			}
			if netNew > 0 && curEnabled+netNew > seatLimit {
				return nil, ErrSeatLimit
			}
		}
	}
	for _, clean := range cleaned {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, 'member', ?)
			ON CONFLICT(org_id, email) DO UPDATE SET enabled = CASE WHEN members.role = 'owner' THEN 1 ELSE excluded.enabled END`),
			p.OrgID, clean, enInt); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, clean := range cleaned {
		_ = d.Audit(ctx, p, "org_add_member", "", clean, 0)
	}
	return cleaned, nil
}

// SetOrgMemberEnabled turns an individual org member on or off. Owners stay enabled.
func (d *DB) SetOrgMemberEnabled(ctx context.Context, p Principal, email string, enabled bool) error {
	clean, err := cleanMemberEmail(email)
	if err != nil {
		return err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role string
	var curEn int
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT role, enabled FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean).Scan(&role, &curEn)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if role == "owner" && !enabled {
		return ErrOwnerRequired
	}
	if enabled && curEn == 0 && role != "owner" {
		org, err := d.orgTx(ctx, tx, p.OrgID)
		if err != nil {
			return err
		}
		if seatLimit := org.PlanSeatLimit(); seatLimit > 0 {
			curEnabled, err := d.countEnabledMembersTx(ctx, tx, p.OrgID)
			if err != nil {
				return err
			}
			if curEnabled+1 > seatLimit {
				return ErrSeatLimit
			}
		}
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE members SET enabled = ? WHERE org_id = ? AND lower(email) = ?`), boolInt(enabled), p.OrgID, clean); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.keyCache.invalidateByOrgEmail(p.OrgID, clean)
	if !enabled {
		d.notifyKeyInvalidation(p.OrgID, "", clean)
	}
	action := "org_disable_member"
	if enabled {
		action = "org_enable_member"
	}
	return d.Audit(ctx, p, action, "", clean, 0)
}

// SetOrgAutoEnableDomain updates whether new verified domain logins are enabled automatically ("All"),
// optionally enabling all existing/pending members at the same time.
func (d *DB) SetOrgAutoEnableDomain(ctx context.Context, p Principal, autoEnable, enableExisting bool) error {
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if autoEnable || enableExisting {
		org, err := d.orgTx(ctx, tx, p.OrgID)
		if err != nil {
			return err
		}
		if seatLimit := org.PlanSeatLimit(); seatLimit > 0 {
			if autoEnable && seatLimit <= 1 {
				return ErrSeatLimit
			}
			if enableExisting {
				total, err := d.countTotalMembersTx(ctx, tx, p.OrgID)
				if err != nil {
					return err
				}
				if total > seatLimit {
					return ErrSeatLimit
				}
			} else if autoEnable {
				curEnabled, err := d.countEnabledMembersTx(ctx, tx, p.OrgID)
				if err != nil {
					return err
				}
				if curEnabled > seatLimit {
					return ErrSeatLimit
				}
			}
		}
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET auto_enable_domain = ? WHERE id = ?`), boolInt(autoEnable), p.OrgID); err != nil {
		return err
	}
	if enableExisting {
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE members SET enabled = 1 WHERE org_id = ?`), p.OrgID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.bumpOrgWriteSeq()
	outcome := "off"
	if autoEnable {
		outcome = "on"
	}
	return d.Audit(ctx, p, "org_auto_enable_domain", "", outcome, 0)
}

// SetAllOrgMembersEnabled enables all members in the org, or disables all non-owner members
// (and turns off auto_enable_domain when disabling).
func (d *DB) SetAllOrgMembersEnabled(ctx context.Context, p Principal, enabled bool) error {
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if enabled {
		org, err := d.orgTx(ctx, tx, p.OrgID)
		if err != nil {
			return err
		}
		if seatLimit := org.PlanSeatLimit(); seatLimit > 0 {
			total, err := d.countTotalMembersTx(ctx, tx, p.OrgID)
			if err != nil {
				return err
			}
			if total > seatLimit {
				return ErrSeatLimit
			}
			if org.PrimaryDomain != "" && seatLimit <= 1 {
				return ErrSeatLimit
			}
		}
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE members SET enabled = 1 WHERE org_id = ?`), p.OrgID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET auto_enable_domain = CASE WHEN primary_domain <> '' THEN 1 ELSE auto_enable_domain END WHERE id = ?`), p.OrgID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE members SET enabled = 0 WHERE org_id = ? AND role <> 'owner'`), p.OrgID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET auto_enable_domain = 0 WHERE id = ?`), p.OrgID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.bumpOrgWriteSeq()
	d.keyCache.invalidateByOrg(p.OrgID)
	if !enabled {
		d.notifyKeyInvalidation(p.OrgID, "", "")
	}
	outcome := "disable_others"
	if enabled {
		outcome = "enable_all"
	}
	return d.Audit(ctx, p, "org_bulk_enable", "", outcome, 0)
}

// RenameOrg updates the organization's display name.
func (d *DB) RenameOrg(ctx context.Context, p Principal, raw string) error {
	clean, err := cleanGroupName(raw)
	if err != nil {
		return err
	}
	if err := d.execOrg(ctx, p.OrgID, `UPDATE orgs SET name = ? WHERE id = ?`, clean, p.OrgID); err != nil {
		return err
	}
	return d.Audit(ctx, p, "org_rename", "", clean, 0)
}

// SetOrgOnboardingCompleted marks whether the org's initial onboarding wizard has been completed.
func (d *DB) SetOrgOnboardingCompleted(ctx context.Context, p Principal, completed bool) error {
	return d.execOrg(ctx, p.OrgID, `UPDATE orgs SET onboarding_completed = ? WHERE id = ?`, boolInt(completed), p.OrgID)
}

// RemoveOrgMember removes a non-owner member from the org and from all of its teams and squads.
func (d *DB) RemoveOrgMember(ctx context.Context, p Principal, email string) error {
	clean, err := cleanMemberEmail(email)
	if err != nil {
		return err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT role FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if role == "owner" {
		return ErrOwnerRequired
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM squad_members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM team_members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.keyCache.invalidateByOrgEmail(p.OrgID, clean)
	d.notifyKeyInvalidation(p.OrgID, "", clean)
	return d.Audit(ctx, p, "org_remove_member", "", clean, 0)
}

// MemberNotifications returns live notification settings for email in orgID,
// defaulting to enabled for squads/teams and disabled for background agents and live progress bars.
func (d *DB) MemberNotifications(ctx context.Context, orgID, email string) (NotificationSettings, error) {
	out := NotificationSettings{NotifySquads: true, NotifyTeams: true, NotifyBackground: false, NotifyPlugins: false, ShowProgressBar: false}
	clean := strings.ToLower(strings.TrimSpace(email))
	if orgID == "" || clean == "" {
		return out, nil
	}
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		var ns, nt, nb, np int
		var uiPrefs string
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT notify_squads, notify_teams, notify_background, notify_plugins, ui_prefs FROM members WHERE org_id = ? AND lower(email) = ?`), orgID, clean).Scan(&ns, &nt, &nb, &np, &uiPrefs)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out.NotifySquads = ns != 0
		out.NotifyTeams = nt != 0
		out.NotifyBackground = nb != 0
		out.NotifyPlugins = np != 0
		if trimmed := strings.TrimSpace(uiPrefs); trimmed != "" {
			var parsed struct {
				ShowProgressBar         *bool    `json:"showProgressBar"`
				AskIn23step             *bool    `json:"askIn23step"`
				AskIn23stepTimeoutSec   *float64 `json:"askIn23stepTimeoutSec"`
				CommitReady             *bool    `json:"commitReady"`
				AutoLaunchCommitActions *bool    `json:"autoLaunchCommitActions"`
			}
			if json.Unmarshal([]byte(trimmed), &parsed) == nil {
				if parsed.ShowProgressBar != nil {
					out.HasShowProgressBar = true
					out.ShowProgressBar = *parsed.ShowProgressBar
				}
				if parsed.AskIn23step != nil {
					out.HasAskIn23step = true
					out.AskIn23step = *parsed.AskIn23step
				}
				if parsed.AskIn23stepTimeoutSec != nil && *parsed.AskIn23stepTimeoutSec > 0 {
					out.HasAskIn23stepTimeoutSec = true
					out.AskIn23stepTimeoutSec = contract.ClampUserQuestionPrefTimeoutSeconds(int(*parsed.AskIn23stepTimeoutSec + 0.5))
				}
				if parsed.CommitReady != nil {
					out.HasCommitReady = true
					out.CommitReady = *parsed.CommitReady
				}
				if parsed.AutoLaunchCommitActions != nil {
					out.HasAutoLaunchCommitActions = true
					out.AutoLaunchCommitActions = *parsed.AutoLaunchCommitActions
				}
			}
		}
		return nil
	})
	return out, err
}

// SetMemberNotifications updates the caller's own live notification settings for squads and teams.
func (d *DB) SetMemberNotifications(ctx context.Context, p Principal, notifySquads, notifyTeams bool) error {
	clean, err := cleanMemberEmail(p.Email)
	if err != nil {
		return err
	}
	if err := d.execOrg(ctx, p.OrgID, `
		UPDATE members SET notify_squads = ?, notify_teams = ? WHERE org_id = ? AND lower(email) = ?`,
		boolInt(notifySquads), boolInt(notifyTeams), p.OrgID, clean); err != nil {
		return err
	}
	return nil
}

// SetMemberNotificationSettings updates all live notification preferences (squads, teams, background agents, and plugins).
func (d *DB) SetMemberNotificationSettings(ctx context.Context, p Principal, in NotificationSettings) error {
	clean, err := cleanMemberEmail(p.Email)
	if err != nil {
		return err
	}
	return d.execOrg(ctx, p.OrgID, `
		UPDATE members SET notify_squads = ?, notify_teams = ?, notify_background = ?, notify_plugins = ? WHERE org_id = ? AND lower(email) = ?`,
		boolInt(in.NotifySquads), boolInt(in.NotifyTeams), boolInt(in.NotifyBackground), boolInt(in.NotifyPlugins), p.OrgID, clean)
}

// MemberUIPrefs returns the caller's saved JSON string of live widget UI tuning preferences (or empty string).
func (d *DB) MemberUIPrefs(ctx context.Context, orgID, email string) (string, error) {
	clean := strings.ToLower(strings.TrimSpace(email))
	if orgID == "" || clean == "" {
		return "", nil
	}
	var raw string
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT ui_prefs FROM members WHERE org_id = ? AND lower(email) = ?`), orgID, clean).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return strings.TrimSpace(raw), err
}

// SetMemberUIPrefs saves the caller's live widget UI tuning preferences JSON string.
func (d *DB) SetMemberUIPrefs(ctx context.Context, p Principal, rawJSON string) error {
	clean, err := cleanMemberEmail(p.Email)
	if err != nil {
		return err
	}
	rawJSON = strings.TrimSpace(rawJSON)
	if len(rawJSON) > 4096 {
		return ErrInvalidName
	}
	return d.execOrg(ctx, p.OrgID, `
		UPDATE members SET ui_prefs = ? WHERE org_id = ? AND lower(email) = ?`,
		rawJSON, p.OrgID, clean)
}

// ListTeams lists all teams in orgID along with their designated org members.
func (d *DB) ListTeams(ctx context.Context, orgID string) ([]Team, error) {
	var teams []Team
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, name, created_at FROM teams WHERE org_id = ? ORDER BY lower(name), created_at, id`), orgID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var t Team
			if err := rows.Scan(&t.ID, &t.OrgID, &t.Name, &t.CreatedAt); err != nil {
				rows.Close()
				return err
			}
			t.Members = []string{}
			t.Admins = []string{}
			t.MemberRoles = map[string]string{}
			teams = append(teams, t)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(teams) == 0 {
			return nil
		}
		byID := make(map[string]int, len(teams))
		for i, t := range teams {
			byID[t.ID] = i
		}
		mrows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT team_id, email, COALESCE(role, 'member') FROM team_members WHERE org_id = ? ORDER BY lower(email)`), orgID)
		if err != nil {
			return err
		}
		defer mrows.Close()
		for mrows.Next() {
			var tid, email, role string
			if err := mrows.Scan(&tid, &email, &role); err != nil {
				return err
			}
			if idx, ok := byID[tid]; ok {
				normRole := strings.ToLower(strings.TrimSpace(role))
				if normRole != "admin" {
					normRole = "member"
				}
				teams[idx].Members = append(teams[idx].Members, email)
				teams[idx].MemberRoles[strings.ToLower(strings.TrimSpace(email))] = normRole
				if normRole == "admin" {
					teams[idx].Admins = append(teams[idx].Admins, email)
				}
			}
		}
		return mrows.Err()
	})
	return teams, err
}

// CreateTeam creates a new team in the caller's org.
func (d *DB) CreateTeam(ctx context.Context, p Principal, name string) (Team, error) {
	clean, err := cleanGroupName(name)
	if err != nil {
		return Team{}, err
	}
	id := "team_" + hex.EncodeToString(mustRand(8))
	created := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return Team{}, err
	}
	defer tx.Rollback()
	var existing int
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM teams WHERE org_id = ? AND lower(name) = lower(?)`), p.OrgID, clean).Scan(&existing); err != nil {
		return Team{}, err
	}
	if existing > 0 {
		return Team{}, ErrExists
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`INSERT INTO teams (id, org_id, name, created_at) VALUES (?, ?, ?, ?)`), id, p.OrgID, clean, created); err != nil {
		return Team{}, err
	}
	if err := tx.Commit(); err != nil {
		return Team{}, err
	}
	_ = d.Audit(ctx, p, "team_create", id, clean, 0)
	return Team{ID: id, OrgID: p.OrgID, Name: clean, CreatedAt: created, Members: []string{}}, nil
}

// DeleteTeam deletes a team and all squads designated from it.
func (d *DB) DeleteTeam(ctx context.Context, p Principal, teamID string) error {
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return ErrNotFound
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		DELETE FROM plugin_group_settings
		WHERE org_id = ? AND scope_kind = 'squad'
		  AND scope_id IN (SELECT id FROM squads WHERE org_id = ? AND team_id = ?)`), p.OrgID, p.OrgID, teamID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		DELETE FROM plugin_group_settings
		WHERE org_id = ? AND scope_kind = 'team' AND scope_id = ?`), p.OrgID, teamID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM squad_members WHERE org_id = ? AND team_id = ?`), p.OrgID, teamID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM squads WHERE org_id = ? AND team_id = ?`), p.OrgID, teamID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM team_members WHERE org_id = ? AND team_id = ?`), p.OrgID, teamID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM teams WHERE org_id = ? AND id = ?`), p.OrgID, teamID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.Audit(ctx, p, "team_delete", teamID, "ok", 0)
}

// AddTeamMember designates an existing org member into teamID.
func (d *DB) AddTeamMember(ctx context.Context, p Principal, teamID, email string) error {
	teamID = strings.TrimSpace(teamID)
	clean, err := cleanMemberEmail(email)
	if err != nil {
		return err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tCount int
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM teams WHERE org_id = ? AND id = ?`), p.OrgID, teamID).Scan(&tCount); err != nil {
		return err
	}
	if tCount == 0 {
		return ErrNotFound
	}
	var mCount int
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean).Scan(&mCount); err != nil {
		return err
	}
	if mCount == 0 {
		return ErrNotOrgMember
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO team_members (org_id, team_id, email) VALUES (?, ?, ?)
		ON CONFLICT(team_id, email) DO NOTHING`), p.OrgID, teamID, clean); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.Audit(ctx, p, "team_add_member", teamID, clean, 0)
}

// RemoveTeamMember removes a member from teamID and any squads within that team.
func (d *DB) RemoveTeamMember(ctx context.Context, p Principal, teamID, email string) error {
	teamID = strings.TrimSpace(teamID)
	clean, err := cleanMemberEmail(email)
	if err != nil {
		return err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM squad_members WHERE org_id = ? AND team_id = ? AND lower(email) = ?`), p.OrgID, teamID, clean); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM team_members WHERE org_id = ? AND team_id = ? AND lower(email) = ?`), p.OrgID, teamID, clean); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.Audit(ctx, p, "team_remove_member", teamID, clean, 0)
}

// SetTeamMemberRole promotes or demotes a team member between 'member' and 'admin'.
// Only organization admins/owners may assign team admins.
func (d *DB) SetTeamMemberRole(ctx context.Context, p Principal, teamID, email, role string) error {
	if !d.CanManageOrg(ctx, p.OrgID, p.Email) {
		return ErrForbidden
	}
	teamID = strings.TrimSpace(teamID)
	clean, err := cleanMemberEmail(email)
	if err != nil {
		return err
	}
	normRole := strings.ToLower(strings.TrimSpace(role))
	if normRole != "admin" && normRole != "member" {
		return ErrInvalidName
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE team_members SET role = ? WHERE org_id = ? AND team_id = ? AND lower(email) = ?`),
		normRole, p.OrgID, teamID, clean)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.Audit(ctx, p, "team_set_member_role", teamID, clean+":"+normRole, 0)
}

// IsTeamAdmin reports whether email is an enabled org member with admin authority
// over teamID (either an org owner/admin, or designated role='admin' in team_members).
func (d *DB) IsTeamAdmin(ctx context.Context, orgID, teamID, email string) bool {
	orgID = strings.TrimSpace(orgID)
	teamID = strings.TrimSpace(teamID)
	clean := strings.ToLower(strings.TrimSpace(email))
	if orgID == "" || teamID == "" || clean == "" {
		return false
	}
	if d.CanManageOrg(ctx, orgID, clean) {
		return true
	}
	if _, ok := d.MemberRole(ctx, orgID, clean); !ok {
		return false
	}
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT COUNT(1) FROM team_members
			WHERE org_id = ? AND team_id = ? AND lower(email) = ? AND role = 'admin'`), orgID, teamID, clean).Scan(&n)
	})
	return err == nil && n > 0
}

// ManagedTeamIDs returns the IDs of all teams in orgID that email can administer
// (all teams for org owners/admins; teams where role='admin' for team admins).
func (d *DB) ManagedTeamIDs(ctx context.Context, orgID, email string) ([]string, error) {
	orgID = strings.TrimSpace(orgID)
	clean := strings.ToLower(strings.TrimSpace(email))
	if orgID == "" || clean == "" {
		return nil, nil
	}
	if _, ok := d.MemberRole(ctx, orgID, clean); !ok {
		return nil, nil
	}
	isOrgAdmin := d.CanManageOrg(ctx, orgID, clean)
	var ids []string
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		var rows *sql.Rows
		var qerr error
		if isOrgAdmin {
			rows, qerr = qx.QueryContext(ctx, d.rebind(`SELECT id FROM teams WHERE org_id = ? ORDER BY id`), orgID)
		} else {
			rows, qerr = qx.QueryContext(ctx, d.rebind(`
				SELECT team_id FROM team_members
				WHERE org_id = ? AND lower(email) = ? AND role = 'admin'
				ORDER BY team_id`), orgID, clean)
		}
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if serr := rows.Scan(&id); serr != nil {
				return serr
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

// CanManageAnyTeam reports whether email is either an org admin or a team admin of at least one team.
func (d *DB) CanManageAnyTeam(ctx context.Context, orgID, email string) bool {
	if d.CanManageOrg(ctx, orgID, email) {
		return true
	}
	ids, err := d.ManagedTeamIDs(ctx, orgID, email)
	return err == nil && len(ids) > 0
}

// SharesTeam reports whether emailA and emailB share at least one team in orgID.
func (d *DB) SharesTeam(ctx context.Context, orgID, emailA, emailB string) bool {
	a := strings.ToLower(strings.TrimSpace(emailA))
	b := strings.ToLower(strings.TrimSpace(emailB))
	if orgID == "" || a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT COUNT(1) FROM team_members tm1
			JOIN team_members tm2 ON tm1.org_id = tm2.org_id AND tm1.team_id = tm2.team_id
			WHERE tm1.org_id = ? AND lower(tm1.email) = ? AND lower(tm2.email) = ?`), orgID, a, b).Scan(&n)
	})
	return err == nil && n > 0
}

// ListSquads lists all squads in orgID along with their parent team name and designated members.
func (d *DB) ListSquads(ctx context.Context, orgID string) ([]Squad, error) {
	var squads []Squad
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT s.id, s.org_id, s.team_id, COALESCE(t.name, ''), s.name, s.created_at
			FROM squads s
			LEFT JOIN teams t ON t.id = s.team_id AND t.org_id = s.org_id
			WHERE s.org_id = ?
			ORDER BY lower(COALESCE(t.name, '')), lower(s.name), s.created_at, s.id`), orgID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var s Squad
			if err := rows.Scan(&s.ID, &s.OrgID, &s.TeamID, &s.TeamName, &s.Name, &s.CreatedAt); err != nil {
				rows.Close()
				return err
			}
			s.Members = []string{}
			squads = append(squads, s)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(squads) == 0 {
			return nil
		}
		byID := make(map[string]int, len(squads))
		for i, s := range squads {
			byID[s.ID] = i
		}
		mrows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT squad_id, email FROM squad_members WHERE org_id = ? ORDER BY lower(email)`), orgID)
		if err != nil {
			return err
		}
		defer mrows.Close()
		for mrows.Next() {
			var sid, email string
			if err := mrows.Scan(&sid, &email); err != nil {
				return err
			}
			if idx, ok := byID[sid]; ok {
				squads[idx].Members = append(squads[idx].Members, email)
			}
		}
		return mrows.Err()
	})
	return squads, err
}

// CreateSquad creates a new squad under teamID in the caller's org.
func (d *DB) CreateSquad(ctx context.Context, p Principal, teamID, name string) (Squad, error) {
	teamID = strings.TrimSpace(teamID)
	clean, err := cleanGroupName(name)
	if err != nil {
		return Squad{}, err
	}
	id := "sqd_" + hex.EncodeToString(mustRand(8))
	created := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return Squad{}, err
	}
	defer tx.Rollback()
	var teamName string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT name FROM teams WHERE org_id = ? AND id = ?`), p.OrgID, teamID).Scan(&teamName)
	if errors.Is(err, sql.ErrNoRows) {
		return Squad{}, ErrNotFound
	}
	if err != nil {
		return Squad{}, err
	}
	var existing int
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM squads WHERE org_id = ? AND team_id = ? AND lower(name) = lower(?)`), p.OrgID, teamID, clean).Scan(&existing); err != nil {
		return Squad{}, err
	}
	if existing > 0 {
		return Squad{}, ErrExists
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`INSERT INTO squads (id, org_id, team_id, name, created_at) VALUES (?, ?, ?, ?, ?)`), id, p.OrgID, teamID, clean, created); err != nil {
		return Squad{}, err
	}
	if err := tx.Commit(); err != nil {
		return Squad{}, err
	}
	_ = d.Audit(ctx, p, "squad_create", id, clean, 0)
	return Squad{ID: id, OrgID: p.OrgID, TeamID: teamID, TeamName: teamName, Name: clean, CreatedAt: created, Members: []string{}}, nil
}

// DeleteSquad deletes a squad and its memberships.
func (d *DB) DeleteSquad(ctx context.Context, p Principal, squadID string) error {
	squadID = strings.TrimSpace(squadID)
	if squadID == "" {
		return ErrNotFound
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		DELETE FROM plugin_group_settings
		WHERE org_id = ? AND scope_kind = 'squad' AND scope_id = ?`), p.OrgID, squadID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM squad_members WHERE org_id = ? AND squad_id = ?`), p.OrgID, squadID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM squads WHERE org_id = ? AND id = ?`), p.OrgID, squadID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.Audit(ctx, p, "squad_delete", squadID, "ok", 0)
}

// AddSquadMember designates a member of the squad's parent team into squadID.
func (d *DB) AddSquadMember(ctx context.Context, p Principal, squadID, email string) error {
	squadID = strings.TrimSpace(squadID)
	clean, err := cleanMemberEmail(email)
	if err != nil {
		return err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var teamID string
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT team_id FROM squads WHERE org_id = ? AND id = ?`), p.OrgID, squadID).Scan(&teamID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var tmCount int
	if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM team_members WHERE org_id = ? AND team_id = ? AND lower(email) = ?`), p.OrgID, teamID, clean).Scan(&tmCount); err != nil {
		return err
	}
	if tmCount == 0 {
		return ErrNotTeamMember
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO squad_members (org_id, team_id, squad_id, email) VALUES (?, ?, ?, ?)
		ON CONFLICT(squad_id, email) DO NOTHING`), p.OrgID, teamID, squadID, clean); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.Audit(ctx, p, "squad_add_member", squadID, clean, 0)
}

// RemoveSquadMember removes a member from squadID.
func (d *DB) RemoveSquadMember(ctx context.Context, p Principal, squadID, email string) error {
	squadID = strings.TrimSpace(squadID)
	clean, err := cleanMemberEmail(email)
	if err != nil {
		return err
	}
	if err := d.execOrg(ctx, p.OrgID, `DELETE FROM squad_members WHERE org_id = ? AND squad_id = ? AND lower(email) = ?`, p.OrgID, squadID, clean); err != nil {
		return err
	}
	return d.Audit(ctx, p, "squad_remove_member", squadID, clean, 0)
}

// SharesSquad reports whether emailA and emailB share at least one squad in orgID.
func (d *DB) SharesSquad(ctx context.Context, orgID, emailA, emailB string) bool {
	a := strings.ToLower(strings.TrimSpace(emailA))
	b := strings.ToLower(strings.TrimSpace(emailB))
	if orgID == "" || a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	var n int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT COUNT(1) FROM squad_members sm1
			JOIN squad_members sm2 ON sm1.org_id = sm2.org_id AND sm1.squad_id = sm2.squad_id
			WHERE sm1.org_id = ? AND lower(sm1.email) = ? AND lower(sm2.email) = ?`), orgID, a, b).Scan(&n)
	})
	return err == nil && n > 0
}
