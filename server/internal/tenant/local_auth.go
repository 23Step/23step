package tenant

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	localPBKDF2Iterations = 210_000
	localPBKDF2KeyLen     = 32
	localPBKDF2SaltLen    = 16
	localMinPasswordLen   = 8
)

var (
	ErrWeakPassword      = errors.New("password must be at least 8 characters")
	ErrInvalidLocalCreds = errors.New("invalid email or password")
	ErrLocalUserExists   = errors.New("a local account with that email already exists")
)

// LocalUser represents a self-hosted username/password user stored in local_users.
type LocalUser struct {
	Email       string `json:"email"`
	OrgID       string `json:"org_id"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// HashLocalPassword derives a salted PBKDF2-HMAC-SHA256 hash formatted as:
// pbkdf2_sha256$<iterations>$<b64_salt>$<b64_dk>
func HashLocalPassword(password string) (string, error) {
	if len(password) < localMinPasswordLen {
		return "", ErrWeakPassword
	}
	salt := make([]byte, localPBKDF2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, localPBKDF2Iterations, localPBKDF2KeyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		localPBKDF2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

// VerifyLocalPassword compares a candidate password against a stored PBKDF2 hash in constant time.
func VerifyLocalPassword(password, encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iters, err := strconv.Atoi(parts[1])
	if err != nil || iters < 10_000 || iters > 5_000_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) < 16 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iters, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// UpsertLocalUser creates or updates a local self-hosted email/password credential
// and ensures the user is an enabled member of orgID (defaulting to SeedOrgID).
func (d *DB) UpsertLocalUser(ctx context.Context, orgID, email, displayName, password, role string) (LocalUser, error) {
	if d == nil {
		return LocalUser{}, ErrNotFound
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") || len(email) > 254 {
		return LocalUser{}, errors.New("valid email is required")
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		orgID = SeedOrgID
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "owner" && role != "admin" && role != "member" {
		role = "member"
	}
	displayName = strings.TrimSpace(displayName)
	if len(displayName) > 120 {
		displayName = displayName[:120]
	}
	hash, err := HashLocalPassword(password)
	if err != nil {
		return LocalUser{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	// Ensure org membership exists so PrincipalForEmail resolves cleanly.
	// Uses queryOrg so Postgres forced RLS on members (members_org) and local_users
	// both verify org_id = current_setting('app.org_id', true).
	if err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		if _, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO members (org_id, email, role, enabled)
			VALUES (?, ?, ?, 1)
			ON CONFLICT (org_id, email) DO UPDATE SET enabled = 1`), orgID, email, role); err != nil {
			return err
		}
		_, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO local_users (email, org_id, display_name, password_hash, role, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (email) DO UPDATE SET
				org_id = excluded.org_id,
				display_name = CASE WHEN excluded.display_name <> '' THEN excluded.display_name ELSE local_users.display_name END,
				password_hash = excluded.password_hash,
				role = excluded.role,
				updated_at = excluded.updated_at`),
			email, orgID, displayName, hash, role, now, now)
		return err
	}); err != nil {
		return LocalUser{}, err
	}
	return LocalUser{
		Email:       email,
		OrgID:       orgID,
		DisplayName: displayName,
		Role:        role,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

// VerifyLocalUser validates email + password against local_users.
func (d *DB) VerifyLocalUser(ctx context.Context, email, password string) (LocalUser, error) {
	if d == nil {
		return LocalUser{}, ErrInvalidLocalCreds
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || password == "" {
		return LocalUser{}, ErrInvalidLocalCreds
	}
	var out LocalUser
	var hash string
	err := d.execWorker(ctx, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT email, org_id, display_name, password_hash, role, created_at, updated_at
			FROM local_users
			WHERE email = ?`), email).Scan(
			&out.Email, &out.OrgID, &out.DisplayName, &hash, &out.Role, &out.CreatedAt, &out.UpdatedAt,
		)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return LocalUser{}, ErrInvalidLocalCreds
	}
	if err != nil {
		return LocalUser{}, err
	}
	if !VerifyLocalPassword(password, hash) {
		return LocalUser{}, ErrInvalidLocalCreds
	}
	return out, nil
}

// HasLocalUsers reports whether at least one local email/password user exists.
func (d *DB) HasLocalUsers(ctx context.Context) (bool, error) {
	if d == nil {
		return false, nil
	}
	var n int
	err := d.execWorker(ctx, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, `SELECT COUNT(1) FROM local_users`).Scan(&n)
	})
	return n > 0, err
}

// HasLocalUser reports whether a local email/password credential already exists for email.
func (d *DB) HasLocalUser(ctx context.Context, email string) (bool, error) {
	if d == nil {
		return false, nil
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false, nil
	}
	var n int
	err := d.execWorker(ctx, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM local_users WHERE email = ?`), email).Scan(&n)
	})
	return n > 0, err
}

// CreateLocalUserIfAbsent creates a new local email/password credential without
// overwriting an existing user's password. Returns ErrLocalUserExists if email
// already has a local credential.
func (d *DB) CreateLocalUserIfAbsent(ctx context.Context, orgID, email, displayName, password, role string) (LocalUser, error) {
	if d == nil {
		return LocalUser{}, ErrNotFound
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") || len(email) > 254 {
		return LocalUser{}, errors.New("valid email is required")
	}
	if exists, err := d.HasLocalUser(ctx, email); err != nil {
		return LocalUser{}, err
	} else if exists {
		return LocalUser{}, ErrLocalUserExists
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		orgID = SeedOrgID
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "owner" && role != "admin" && role != "member" {
		role = "member"
	}
	displayName = strings.TrimSpace(displayName)
	if len(displayName) > 120 {
		displayName = displayName[:120]
	}
	hash, err := HashLocalPassword(password)
	if err != nil {
		return LocalUser{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	if err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		if _, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO members (org_id, email, role, enabled)
			VALUES (?, ?, ?, 1)
			ON CONFLICT (org_id, email) DO UPDATE SET enabled = 1`), orgID, email, role); err != nil {
			return err
		}
		res, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO local_users (email, org_id, display_name, password_hash, role, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (email) DO NOTHING`),
			email, orgID, displayName, hash, role, now, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLocalUserExists
		}
		return nil
	}); err != nil {
		return LocalUser{}, err
	}
	return LocalUser{
		Email:       email,
		OrgID:       orgID,
		DisplayName: displayName,
		Role:        role,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

// UpdateLocalPassword replaces the stored PBKDF2 hash for an existing local user.
func (d *DB) UpdateLocalPassword(ctx context.Context, email, newPassword string) error {
	if d == nil {
		return ErrNotFound
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return ErrNotFound
	}
	hash, err := HashLocalPassword(newPassword)
	if err != nil {
		return err
	}
	var orgID string
	err = d.execWorker(ctx, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`SELECT org_id FROM local_users WHERE email = ?`), email).Scan(&orgID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		res, err := qx.ExecContext(ctx, d.rebind(`
			UPDATE local_users SET password_hash = ?, updated_at = ? WHERE email = ?`), hash, now, email)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func isPlaceholderSeedEmail(email string) bool {
	switch strings.ToLower(strings.TrimSpace(email)) {
	case "", "admin@localhost", "konradjanica@23step.com", "konrad@23step.com":
		return true
	default:
		return false
	}
}

// ClaimSeedOrgOwner transfers ownership of SeedOrgID from an unused placeholder
// seed email (such as admin@localhost) to newOwnerEmail during first-run local
// admin setup or non-interactive admin bootstrap, removing the unused placeholder
// member row so self-hosted orgs only contain real users.
func (d *DB) ClaimSeedOrgOwner(ctx context.Context, newOwnerEmail string) error {
	if d == nil {
		return nil
	}
	newOwnerEmail = strings.ToLower(strings.TrimSpace(newOwnerEmail))
	if newOwnerEmail == "" || !strings.Contains(newOwnerEmail, "@") {
		return nil
	}
	var changed bool
	err := d.queryOrg(ctx, SeedOrgID, func(qx sqlExec) error {
		var curOwner string
		if err := qx.QueryRowContext(ctx, d.rebind(`SELECT owner_email FROM orgs WHERE id = ?`), SeedOrgID).Scan(&curOwner); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		curLow := strings.ToLower(strings.TrimSpace(curOwner))
		if curLow == newOwnerEmail || !isPlaceholderSeedEmail(curLow) {
			return nil
		}
		if _, err := qx.ExecContext(ctx, d.rebind(`UPDATE orgs SET owner_email = ? WHERE id = ?`), newOwnerEmail, SeedOrgID); err != nil {
			return err
		}
		if _, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO members (org_id, email, role, enabled)
			VALUES (?, ?, 'owner', 1)
			ON CONFLICT (org_id, email) DO UPDATE SET role = 'owner', enabled = 1`), SeedOrgID, newOwnerEmail); err != nil {
			return err
		}
		changed = true
		if curLow != "" {
			var nLocal, nRuns int
			_ = qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM local_users WHERE email = ?`), curLow).Scan(&nLocal)
			_ = qx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(1) FROM runs WHERE org_id = ? AND lower(owner_email) = ?`), SeedOrgID, curLow).Scan(&nRuns)
			if nLocal == 0 && nRuns == 0 {
				_, _ = qx.ExecContext(ctx, d.rebind(`DELETE FROM members WHERE org_id = ? AND lower(email) = ?`), SeedOrgID, curLow)
			}
		}
		return nil
	})
	if err == nil && changed {
		d.keyCache.invalidateByOrg(SeedOrgID)
	}
	return err
}

// EnsureLocalMember ensures an email authenticated via Generic OIDC or a trusted
// Auth Proxy header is provisioned as an enabled member of SeedOrgID when running
// in single-tenant self-hosted mode, or resolves their existing org via EnsureUserOrg.
func (d *DB) EnsureSelfHostMember(ctx context.Context, email, defaultOrgID string) (Principal, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") {
		return Principal{}, ErrNotFound
	}
	if p, err := d.PrincipalForEmail(ctx, email); err == nil {
		return p, nil
	} else if errors.Is(err, ErrMemberDisabled) {
		return Principal{}, err
	}
	orgID := strings.TrimSpace(defaultOrgID)
	if orgID == "" {
		return d.EnsureUserOrg(ctx, email)
	}
	if err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		_, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO members (org_id, email, role, enabled)
			VALUES (?, ?, 'member', 1)
			ON CONFLICT (org_id, email) DO NOTHING`), orgID, email)
		return err
	}); err != nil {
		return Principal{}, err
	}
	return d.PrincipalForEmail(ctx, email)
}
