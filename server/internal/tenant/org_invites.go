package tenant

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// OrgInviteTokenPrefix marks shareable organization invite tokens.
	OrgInviteTokenPrefix = "stinv_"
	// MaxOwnedOrgsPerUser caps self-serve org creation per account to prevent spam.
	MaxOwnedOrgsPerUser = 20
	// MaxActiveInvitesPerOrg caps concurrent active shareable invite links per organization.
	MaxActiveInvitesPerOrg = 25
)

// UserOrg summarizes an organization that a user belongs to, used by the workspace switcher.
type UserOrg struct {
	OrgID              string `json:"org_id"`
	Name               string `json:"name"`
	Role               string `json:"role"`
	Enabled            bool   `json:"enabled"`
	Plan               string `json:"plan"`
	PlanStatus         string `json:"plan_status"`
	PrimaryDomain      string `json:"primary_domain,omitempty"`
	OwnerEmail         string `json:"owner_email,omitempty"`
	SelfHost           bool   `json:"-"`
	SelfHostEnterprise bool   `json:"-"`
}

// EffectivePlanDisplayName returns the human-readable plan label for a UserOrg.
func (u UserOrg) EffectivePlanDisplayName() string {
	return Org{
		Plan:               u.Plan,
		PlanStatus:         u.PlanStatus,
		SelfHost:           u.SelfHost,
		SelfHostEnterprise: u.SelfHostEnterprise,
	}.PlanDisplayName()
}

// OrgInvite represents a revocable shareable invite link for an organization.
type OrgInvite struct {
	ID             string `json:"id"`
	OrgID          string `json:"org_id"`
	Token          string `json:"token,omitempty"`
	TokenPrefix    string `json:"token_prefix"`
	Label          string `json:"label"`
	Role           string `json:"role"`
	MaxUses        int    `json:"max_uses"`
	UsesCount      int    `json:"uses_count"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	CreatedByEmail string `json:"created_by_email,omitempty"`
	CreatedAt      string `json:"created_at"`
	Revoked        bool   `json:"revoked"`
	RevokedAt      string `json:"revoked_at,omitempty"`
}

// Expired reports whether the invite has passed its expiration timestamp.
func (inv OrgInvite) Expired(now time.Time) bool {
	raw := strings.TrimSpace(inv.ExpiresAt)
	if raw == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return true
		}
	}
	return now.UTC().After(t)
}

// Exhausted reports whether the invite has reached its max_uses cap.
func (inv OrgInvite) Exhausted() bool {
	return inv.MaxUses > 0 && inv.UsesCount >= inv.MaxUses
}

// Active reports whether the invite can still be redeemed at now.
func (inv OrgInvite) Active(now time.Time) bool {
	return !inv.Revoked && !inv.Expired(now) && !inv.Exhausted()
}

// OrgInvitePreview carries public-safe invite and organization metadata for /invite/{token}.
type OrgInvitePreview struct {
	Invite       OrgInvite
	Org          Org
	MemberCount  int
	EnabledCount int
	SeatLimit    int
}

// ValidOrgInviteToken reports whether raw has the strict shape of a shareable invite token.
func ValidOrgInviteToken(raw string) bool {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, OrgInviteTokenPrefix) {
		return false
	}
	rest := strings.TrimPrefix(raw, OrgInviteTokenPrefix)
	if len(rest) < 16 || len(rest) > 96 {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func cleanInviteLabel(raw string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > 80 {
		runes := []rune(s)
		s = strings.TrimSpace(string(runes[:80]))
	}
	return s
}

func generateOrgInviteToken() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return OrgInviteTokenPrefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// ListUserOrgs returns all organizations that email belongs to (enabled memberships first,
// then owners before admins before members, then alphabetically by name).
func (d *DB) ListUserOrgs(ctx context.Context, email string) ([]UserOrg, error) {
	clean := strings.ToLower(strings.TrimSpace(email))
	if clean == "" {
		return nil, nil
	}
	var out []UserOrg
	err := d.withFlags(ctx, "", map[string]string{
		"member_lookup": "1",
		"member_email":  clean,
	}, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT o.id, o.name, m.role, m.enabled, o.plan, o.plan_status, o.primary_domain, o.owner_email
			FROM members m
			JOIN orgs o ON o.id = m.org_id
			WHERE lower(m.email) = ?
			ORDER BY CASE WHEN m.enabled = 1 OR m.role = 'owner' THEN 0 ELSE 1 END,
			         CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END,
			         lower(o.name), o.id`), clean)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var u UserOrg
			var en int
			if err := rows.Scan(&u.OrgID, &u.Name, &u.Role, &en, &u.Plan, &u.PlanStatus, &u.PrimaryDomain, &u.OwnerEmail); err != nil {
				return err
			}
			u.Enabled = en != 0 || u.Role == "owner"
			u.SelfHost = d.selfHost
			u.SelfHostEnterprise = d.selfHostEnterprise
			out = append(out, u)
		}
		return rows.Err()
	})
	return out, err
}

// PrincipalForEmailInOrg resolves a session Principal for email in preferredOrgID when
// email holds an enabled membership there; otherwise falls back to PrincipalForEmail.
func (d *DB) PrincipalForEmailInOrg(ctx context.Context, email, preferredOrgID string) (Principal, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	preferredOrgID = strings.TrimSpace(preferredOrgID)
	if preferredOrgID != "" && email != "" {
		var role string
		var enabled int
		err := d.withFlags(ctx, "", map[string]string{"member_lookup": "1"}, func(qx sqlExec) error {
			return qx.QueryRowContext(ctx, d.rebind(`
				SELECT role, enabled FROM members
				WHERE org_id = ? AND lower(email) = ?`), preferredOrgID, email).Scan(&role, &enabled)
		})
		if err == nil && (enabled != 0 || role == "owner") {
			return Principal{
				UserID:  email,
				OrgID:   preferredOrgID,
				Email:   email,
				Session: true,
				Scopes: map[string]bool{
					ScopeRead: true, ScopeWrite: true, ScopeLaunch: true,
					ScopePluginsRead: true, ScopePluginsComment: true, ScopePluginsTasks: true, ScopePluginsWrite: true,
				},
			}, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Principal{}, err
		}
	}
	return d.PrincipalForEmail(ctx, email)
}

// CreateUserOrg creates a new Free organization owned by ownerEmail (self-serve).
func (d *DB) CreateUserOrg(ctx context.Context, ownerEmail, rawName string) (Org, error) {
	cleanName, err := cleanGroupName(rawName)
	if err != nil {
		return Org{}, err
	}
	cleanOwner, err := cleanMemberEmail(ownerEmail)
	if err != nil {
		return Org{}, err
	}
	var ownedCount int
	if err := d.withFlags(ctx, "", map[string]string{"member_lookup": "1"}, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT COUNT(1) FROM members WHERE lower(email) = ? AND role = 'owner'`), cleanOwner).Scan(&ownedCount)
	}); err != nil {
		return Org{}, err
	}
	if ownedCount >= MaxOwnedOrgsPerUser {
		return Org{}, ErrOrgLimit
	}
	id := "org_" + hex.EncodeToString(mustRand(8))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := d.begin(ctx, id)
	if err != nil {
		return Org{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO orgs (id, name, owner_email, plan, plan_status, primary_domain, auto_enable_domain, retention_downgraded_at, onboarding_completed)
		VALUES (?, ?, ?, 'free', 'active', '', 0, ?, 1)`), id, cleanName, cleanOwner, now); err != nil {
		return Org{}, err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, 'owner', 1)`), id, cleanOwner); err != nil {
		return Org{}, err
	}
	if err := tx.Commit(); err != nil {
		return Org{}, err
	}
	d.bumpOrgWriteSeq()
	_ = d.Audit(ctx, Principal{OrgID: id, UserID: cleanOwner, Email: cleanOwner, Session: true}, "org_create", "", cleanName, 0)
	return d.Org(ctx, id)
}

// LeaveOrg removes the caller from p.OrgID along with their team/squad assignments and
// revokes their OAuth sessions in that organization. Owners must transfer ownership first.
func (d *DB) LeaveOrg(ctx context.Context, p Principal) error {
	clean, err := cleanMemberEmail(p.Email)
	if err != nil {
		return ErrForbidden
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role string
	err = tx.QueryRowContext(ctx, d.rebind(`
		SELECT role FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, clean).Scan(&role)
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
	if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE oauth_tokens SET revoked = 1 WHERE org_id = ? AND lower(user_email) = ?`), p.OrgID, clean); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.keyCache.invalidateByOrgEmail(p.OrgID, clean)
	d.notifyKeyInvalidation(p.OrgID, "", clean)
	return d.Audit(ctx, p, "org_leave", "", clean, 0)
}

// SetOrgMemberRole updates a non-owner member's role between "member" and "admin".
// Only the current organization owner can change organization roles.
func (d *DB) SetOrgMemberRole(ctx context.Context, p Principal, targetEmail, role string) error {
	actor, err := cleanMemberEmail(p.Email)
	if err != nil {
		return ErrForbidden
	}
	target, err := cleanMemberEmail(targetEmail)
	if err != nil {
		return err
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "member" && role != "admin" {
		return ErrInvalidName
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var actorRole string
	if err := tx.QueryRowContext(ctx, d.rebind(`
		SELECT role FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, actor).Scan(&actorRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		}
		return err
	}
	if actorRole != "owner" {
		return ErrForbidden
	}
	var targetRole string
	if err := tx.QueryRowContext(ctx, d.rebind(`
		SELECT role FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, target).Scan(&targetRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if targetRole == "owner" {
		return ErrOwnerRequired
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE members SET role = ? WHERE org_id = ? AND lower(email) = ?`), role, p.OrgID, target); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.keyCache.invalidateByOrgEmail(p.OrgID, target)
	return d.Audit(ctx, p, "org_set_role", target, role, 0)
}

// TransferOrgOwnership transfers organization ownership from the current owner to an enabled
// member, demoting the previous owner to "admin" so they can continue managing or leave cleanly.
func (d *DB) TransferOrgOwnership(ctx context.Context, p Principal, targetEmail string) error {
	actor, err := cleanMemberEmail(p.Email)
	if err != nil {
		return ErrForbidden
	}
	target, err := cleanMemberEmail(targetEmail)
	if err != nil {
		return err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var actorRole string
	if err := tx.QueryRowContext(ctx, d.rebind(`
		SELECT role FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, actor).Scan(&actorRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		}
		return err
	}
	if actorRole != "owner" {
		return ErrForbidden
	}
	if actor == target {
		return ErrInvalidName
	}
	var targetRole string
	var targetEnabled int
	if err := tx.QueryRowContext(ctx, d.rebind(`
		SELECT role, enabled FROM members WHERE org_id = ? AND lower(email) = ?`), p.OrgID, target).Scan(&targetRole, &targetEnabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if targetEnabled == 0 {
		return ErrMemberDisabled
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET owner_email = ? WHERE id = ?`), target, p.OrgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE members SET role = 'admin', enabled = 1 WHERE org_id = ? AND lower(email) = ?`), p.OrgID, actor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE members SET role = 'owner', enabled = 1 WHERE org_id = ? AND lower(email) = ?`), p.OrgID, target); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.bumpOrgWriteSeq()
	d.keyCache.invalidateByOrg(p.OrgID)
	return d.Audit(ctx, p, "org_transfer_owner", actor, target, 0)
}

// CreateOrgInvite creates a new shareable, revocable invite link for p.OrgID.
func (d *DB) CreateOrgInvite(ctx context.Context, p Principal, label, role string, maxUses int, expiresAt *time.Time) (OrgInvite, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "member"
	}
	if role != "member" && role != "admin" {
		return OrgInvite{}, ErrInvalidName
	}
	if maxUses < 0 || maxUses > 100000 {
		return OrgInvite{}, ErrInvalidName
	}
	now := time.Now().UTC()
	expStr := ""
	if expiresAt != nil {
		expUTC := expiresAt.UTC()
		if !expUTC.After(now) {
			return OrgInvite{}, ErrInvalidName
		}
		expStr = expUTC.Format(time.RFC3339)
	}
	cleanLabel := cleanInviteLabel(label)
	rawToken, err := generateOrgInviteToken()
	if err != nil {
		return OrgInvite{}, err
	}
	tokHash := sha256Hex(rawToken)
	prefix := rawToken
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	id := "inv_" + hex.EncodeToString(mustRand(8))
	createdAt := now.Format(time.RFC3339)
	creator := strings.ToLower(strings.TrimSpace(p.Email))

	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return OrgInvite{}, err
	}
	defer tx.Rollback()
	var activeCount int
	if err := tx.QueryRowContext(ctx, d.rebind(`
		SELECT COUNT(1) FROM org_invites WHERE org_id = ? AND revoked = 0`), p.OrgID).Scan(&activeCount); err != nil {
		return OrgInvite{}, err
	}
	if activeCount >= MaxActiveInvitesPerOrg {
		return OrgInvite{}, ErrLimited
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO org_invites (id, org_id, token, token_hash, token_prefix, label, role, max_uses, uses_count, expires_at, created_by_email, created_at, revoked, revoked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, 0, '')`),
		id, p.OrgID, rawToken, tokHash, prefix, cleanLabel, role, maxUses, expStr, creator, createdAt); err != nil {
		return OrgInvite{}, err
	}
	if err := tx.Commit(); err != nil {
		return OrgInvite{}, err
	}
	_ = d.Audit(ctx, p, "org_invite_create", id, role, 0)
	return OrgInvite{
		ID:             id,
		OrgID:          p.OrgID,
		Token:          rawToken,
		TokenPrefix:    prefix,
		Label:          cleanLabel,
		Role:           role,
		MaxUses:        maxUses,
		UsesCount:      0,
		ExpiresAt:      expStr,
		CreatedByEmail: creator,
		CreatedAt:      createdAt,
	}, nil
}

// ListOrgInvites returns all invite links for orgID, active first then most recently created.
func (d *DB) ListOrgInvites(ctx context.Context, orgID string) ([]OrgInvite, error) {
	var out []OrgInvite
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, token, token_prefix, label, role, max_uses, uses_count, expires_at, created_by_email, created_at, revoked, revoked_at
			FROM org_invites
			WHERE org_id = ?
			ORDER BY revoked ASC, created_at DESC`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var inv OrgInvite
			var rev int
			if err := rows.Scan(&inv.ID, &inv.OrgID, &inv.Token, &inv.TokenPrefix, &inv.Label, &inv.Role,
				&inv.MaxUses, &inv.UsesCount, &inv.ExpiresAt, &inv.CreatedByEmail, &inv.CreatedAt, &rev, &inv.RevokedAt); err != nil {
				return err
			}
			inv.Revoked = rev != 0
			if inv.Revoked {
				inv.Token = ""
			}
			out = append(out, inv)
		}
		return rows.Err()
	})
	return out, err
}

// RevokeOrgInvite immediately disables an invite link and clears its stored token.
func (d *DB) RevokeOrgInvite(ctx context.Context, p Principal, inviteID string) error {
	inviteID = strings.TrimSpace(inviteID)
	if inviteID == "" {
		return ErrNotFound
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE org_invites SET revoked = 1, revoked_at = ?, token = ''
		WHERE id = ? AND org_id = ?`), now, inviteID, p.OrgID)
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
	return d.Audit(ctx, p, "org_invite_revoke", inviteID, "revoked", 0)
}

func (d *DB) lookupInviteByHash(ctx context.Context, tokHash string) (OrgInvite, error) {
	var inv OrgInvite
	var rev int
	err := d.withFlags(ctx, "", map[string]string{"invite_lookup": "1"}, func(qx sqlExec) error {
		qerr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, token_prefix, label, role, max_uses, uses_count, expires_at, created_by_email, created_at, revoked, revoked_at
			FROM org_invites
			WHERE token_hash = ?`), tokHash).
			Scan(&inv.ID, &inv.OrgID, &inv.TokenPrefix, &inv.Label, &inv.Role,
				&inv.MaxUses, &inv.UsesCount, &inv.ExpiresAt, &inv.CreatedByEmail, &inv.CreatedAt, &rev, &inv.RevokedAt)
		if errors.Is(qerr, sql.ErrNoRows) {
			return ErrNotFound
		}
		return qerr
	})
	if err != nil {
		return OrgInvite{}, err
	}
	inv.Revoked = rev != 0
	return inv, nil
}

// LookupOrgInvite resolves an invite token to its invite metadata, target organization,
// and current seat counts for rendering the /invite/{token} landing page.
func (d *DB) LookupOrgInvite(ctx context.Context, rawToken string) (OrgInvitePreview, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !ValidOrgInviteToken(rawToken) {
		return OrgInvitePreview{}, ErrNotFound
	}
	inv, err := d.lookupInviteByHash(ctx, sha256Hex(rawToken))
	if err != nil {
		return OrgInvitePreview{}, err
	}
	org, err := d.Org(ctx, inv.OrgID)
	if err != nil {
		return OrgInvitePreview{}, err
	}
	var totalCount, enabledCount int
	if err := d.queryOrg(ctx, inv.OrgID, func(qx sqlExec) error {
		var qerr error
		if totalCount, qerr = d.countTotalMembersTx(ctx, qx, inv.OrgID); qerr != nil {
			return qerr
		}
		enabledCount, qerr = d.countEnabledMembersTx(ctx, qx, inv.OrgID)
		return qerr
	}); err != nil {
		return OrgInvitePreview{}, err
	}
	return OrgInvitePreview{
		Invite:       inv,
		Org:          org,
		MemberCount:  totalCount,
		EnabledCount: enabledCount,
		SeatLimit:    org.PlanSeatLimit(),
	}, nil
}

// AcceptOrgInvite atomically validates and redeems rawToken for email, enforcing
// revocation, expiration, max_uses, and the target organization's plan seat limit.
// Returns (org, alreadyEnabledMember, err).
func (d *DB) AcceptOrgInvite(ctx context.Context, rawToken, email string, now time.Time) (Org, bool, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !ValidOrgInviteToken(rawToken) {
		return Org{}, false, ErrNotFound
	}
	cleanEmail, err := cleanMemberEmail(email)
	if err != nil {
		return Org{}, false, err
	}
	tokHash := sha256Hex(rawToken)
	looked, err := d.lookupInviteByHash(ctx, tokHash)
	if err != nil {
		return Org{}, false, err
	}

	tx, err := d.begin(ctx, looked.OrgID)
	if err != nil {
		return Org{}, false, err
	}
	defer tx.Rollback()

	var inv OrgInvite
	var rev int
	err = tx.QueryRowContext(ctx, d.rebind(`
		SELECT id, org_id, token_prefix, label, role, max_uses, uses_count, expires_at, created_by_email, created_at, revoked, revoked_at
		FROM org_invites
		WHERE id = ? AND org_id = ? AND token_hash = ?`), looked.ID, looked.OrgID, tokHash).
		Scan(&inv.ID, &inv.OrgID, &inv.TokenPrefix, &inv.Label, &inv.Role,
			&inv.MaxUses, &inv.UsesCount, &inv.ExpiresAt, &inv.CreatedByEmail, &inv.CreatedAt, &rev, &inv.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Org{}, false, ErrNotFound
	}
	if err != nil {
		return Org{}, false, err
	}
	inv.Revoked = rev != 0
	if inv.Revoked {
		return Org{}, false, ErrInviteRevoked
	}
	if inv.Expired(now) {
		return Org{}, false, ErrInviteExpired
	}
	if inv.Exhausted() {
		return Org{}, false, ErrInviteExhausted
	}
	grantRole := inv.Role
	if grantRole != "admin" {
		grantRole = "member"
	}

	var existingRole string
	var existingEnabled int
	mErr := tx.QueryRowContext(ctx, d.rebind(`
		SELECT role, enabled FROM members WHERE org_id = ? AND lower(email) = ?`), inv.OrgID, cleanEmail).
		Scan(&existingRole, &existingEnabled)
	if mErr != nil && !errors.Is(mErr, sql.ErrNoRows) {
		return Org{}, false, mErr
	}
	alreadyEnabled := mErr == nil && (existingEnabled != 0 || existingRole == "owner")
	if alreadyEnabled {
		// Upgrade member -> admin if the invite grants admin; never downgrade owner/admin
		// and do not burn a seat or invite use when already an active member.
		if existingRole == "member" && grantRole == "admin" {
			if _, err := tx.ExecContext(ctx, d.rebind(`
				UPDATE members SET role = 'admin' WHERE org_id = ? AND lower(email) = ?`), inv.OrgID, cleanEmail); err != nil {
				return Org{}, false, err
			}
		}
		if err := tx.Commit(); err != nil {
			return Org{}, false, err
		}
		org, oerr := d.Org(ctx, inv.OrgID)
		return org, true, oerr
	}

	orgMeta, err := d.orgTx(ctx, tx, inv.OrgID)
	if err != nil {
		return Org{}, false, err
	}
	if seatLimit := orgMeta.PlanSeatLimit(); seatLimit > 0 {
		curEnabled, err := d.countEnabledMembersTx(ctx, tx, inv.OrgID)
		if err != nil {
			return Org{}, false, err
		}
		if curEnabled+1 > seatLimit {
			return Org{}, false, ErrSeatLimit
		}
	}

	// Atomically claim one invite use so concurrent joins cannot exceed max_uses.
	res, err := tx.ExecContext(ctx, d.rebind(`
		UPDATE org_invites SET uses_count = uses_count + 1
		WHERE id = ? AND org_id = ? AND revoked = 0 AND (max_uses = 0 OR uses_count < max_uses)`), inv.ID, inv.OrgID)
	if err != nil {
		return Org{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Org{}, false, ErrInviteExhausted
	}

	if errors.Is(mErr, sql.ErrNoRows) {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, ?, 1)`), inv.OrgID, cleanEmail, grantRole); err != nil {
			return Org{}, false, err
		}
	} else {
		nextRole := existingRole
		if nextRole == "" || (nextRole == "member" && grantRole == "admin") {
			nextRole = grantRole
		}
		if _, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE members SET role = ?, enabled = 1 WHERE org_id = ? AND lower(email) = ?`), nextRole, inv.OrgID, cleanEmail); err != nil {
			return Org{}, false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return Org{}, false, err
	}
	d.keyCache.invalidateByOrgEmail(inv.OrgID, cleanEmail)
	_ = d.Audit(ctx, Principal{OrgID: inv.OrgID, UserID: cleanEmail, Email: cleanEmail, Session: true}, "org_invite_accept", inv.ID, grantRole, 0)
	org, err := d.Org(ctx, inv.OrgID)
	return org, false, err
}
