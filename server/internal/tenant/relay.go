package tenant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	RelayKeyPrefixTag    = "sr_"
	MaxRelayKeysPerOrg   = 25
	RelayKindLastLook       = "lastlook"
	RelayKindReplay      = "replay"
)

var (
	ErrRelayLimitExceeded = errors.New("maximum number of active badge relay keys reached for this organization")
	ErrInvalidRelayURL    = errors.New("enterprise URL must be https:// (or http:// for localhost/private network hosts) with no path, query, or credentials")
	ErrInvalidRelayPath   = errors.New("target path must be a relative /c/<id> or /s/<id> path")
)

// RelayInstance represents a Cloud-side registration linking a self-hosted /
// enterprise 23step deployment to its pinned redirect base URL and revocable sr_ key.
type RelayInstance struct {
	ID             string `json:"id"`
	OrgID          string `json:"org_id"`
	Name           string `json:"name"`
	BaseURL        string `json:"base_url"`
	KeyPrefix      string `json:"key_prefix"`
	Last4          string `json:"last4"`
	CreatedByEmail string `json:"created_by_email"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	LastUsedAt     string `json:"last_used_at,omitempty"`
	Revoked        bool   `json:"revoked"`
	RevokedAt      string `json:"revoked_at,omitempty"`
}

// RelayBadge stores zero-PII structured badge metadata pushed by a self-hosted
// instance so 23step Cloud can render canonical SVGs on public PRs and redirect
// clicks straight to the customer's pinned enterprise URL.
type RelayBadge struct {
	ID              string `json:"id"`
	InstanceID      string `json:"instance_id"`
	OrgID           string `json:"org_id"`
	Kind            string `json:"kind"`
	ExternalShareID string `json:"external_share_id"`
	TargetPath      string `json:"target_path"`
	Status          string `json:"status"`
	Verdict         string `json:"verdict"`
	Score           int    `json:"score"`
	ScoreSet        bool   `json:"score_set"`
	PrimaryCount    int    `json:"primary_count"`
	SecondaryCount  int    `json:"secondary_count"`
	TertiaryCount   int    `json:"tertiary_count"`
	UpdatedUnix     int64  `json:"updated_unix"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// RelayBadgeWithInstance pairs a relayed badge with its owning instance's pinned
// enterprise base URL for redirect resolution.
type RelayBadgeWithInstance struct {
	Badge   RelayBadge
	BaseURL string
	Name    string
}

// RelayBadgeUpsert is the structured, zero-PII payload accepted by the Cloud relay.
type RelayBadgeUpsert struct {
	Kind            string
	ExternalShareID string
	TargetPath      string
	Status          string
	Verdict         string
	Score           int
	ScoreSet        bool
	PrimaryCount    int
	SecondaryCount  int
	TertiaryCount   int
}

// NormalizeRelayBaseURL validates and normalizes the pinned enterprise/self-hosted
// origin (scheme + host[:port]). Only https:// is accepted for public domains;
// http:// is allowed for localhost, private RFC1918/ULA/CGNAT IPs, and internal
// corporate DNS names (.local, .internal, .lan, .corp, .home, or single-label hosts).
func NormalizeRelayBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 255 {
		return "", ErrInvalidRelayURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrInvalidRelayURL
	}
	if u.Path != "" && u.Path != "/" {
		return "", ErrInvalidRelayURL
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || strings.ContainsAny(host, " \t\r\n\\") {
		return "", ErrInvalidRelayURL
	}
	switch scheme {
	case "https":
		// Any valid host allowed over HTTPS.
	case "http":
		if !isPrivateOrLocalRelayHost(host) {
			return "", ErrInvalidRelayURL
		}
	default:
		return "", ErrInvalidRelayURL
	}
	port := u.Port()
	if port != "" {
		if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
			port = ""
		}
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port, nil
	}
	return scheme + "://" + host, nil
}

func isPrivateOrLocalRelayHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".lan") || strings.HasSuffix(host, ".corp") ||
		strings.HasSuffix(host, ".home") || !strings.Contains(host, ".") {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
			return true
		}
		// Tailscale / CGNAT 100.64.0.0/10
		if addr.Is4() {
			b := addr.As4()
			if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
				return true
			}
		}
	}
	return false
}

// NormalizeRelayTargetPath strictly validates relative paths so Cloud redirects
// can never become an open redirect or escape the pinned enterprise origin.
func NormalizeRelayTargetPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > 160 {
		return "", ErrInvalidRelayPath
	}
	if strings.Contains(p, "://") || strings.Contains(p, "..") || strings.Contains(p, "//") ||
		strings.ContainsAny(p, "?#\\\r\n\t ") {
		return "", ErrInvalidRelayPath
	}
	if !strings.HasPrefix(p, "/c/") && !strings.HasPrefix(p, "/s/") && !strings.HasPrefix(p, "/app/sessions/") {
		return "", ErrInvalidRelayPath
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '-' || c == '_' || c == '.'
		if !ok {
			return "", ErrInvalidRelayPath
		}
	}
	return p, nil
}

func newRelayID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

func newRelaySecret() (plain, prefix, last4, hash string, err error) {
	var b [24]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "", "", "", "", err
	}
	plain = RelayKeyPrefixTag + hex.EncodeToString(b[:])
	prefix = plain[:11]
	last4 = plain[len(plain)-4:]
	sum := sha256.Sum256([]byte(plain))
	hash = hex.EncodeToString(sum[:])
	return plain, prefix, last4, hash, nil
}

// CreateRelayInstance mints a revocable sr_ badge relay key pinned to baseURL.
// Available on every plan (including Free) for any authenticated human session.
func (d *DB) CreateRelayInstance(ctx context.Context, p Principal, name, baseURL string) (RelayInstance, string, error) {
	if d == nil || p.OrgID == "" {
		return RelayInstance{}, "", ErrForbidden
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Self-hosted 23step"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	normURL, err := NormalizeRelayBaseURL(baseURL)
	if err != nil {
		return RelayInstance{}, "", err
	}
	id, err := newRelayID("rly_")
	if err != nil {
		return RelayInstance{}, "", err
	}
	plain, prefix, last4, hash, err := newRelaySecret()
	if err != nil {
		return RelayInstance{}, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	creator := strings.ToLower(strings.TrimSpace(p.Email))

	err = d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		var activeCount int
		if err := tx.QueryRowContext(ctx, d.rebind(`
			SELECT COUNT(1) FROM relay_instances WHERE org_id = ? AND revoked = 0`), p.OrgID).Scan(&activeCount); err != nil {
			return err
		}
		if activeCount >= MaxRelayKeysPerOrg {
			return ErrRelayLimitExceeded
		}
		_, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO relay_instances (
				id, org_id, name, base_url, key_prefix, last4, key_hash,
				created_by_email, created_at, updated_at, last_used_at, revoked, revoked_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, '')`),
			id, p.OrgID, name, normURL, prefix, last4, hash, creator, now, now)
		return err
	})
	if err != nil {
		return RelayInstance{}, "", err
	}
	return RelayInstance{
		ID:             id,
		OrgID:          p.OrgID,
		Name:           name,
		BaseURL:        normURL,
		KeyPrefix:      prefix,
		Last4:          last4,
		CreatedByEmail: creator,
		CreatedAt:      now,
		UpdatedAt:      now,
	}, plain, nil
}

// ListRelayInstances lists all badge relay registrations for the caller's org.
func (d *DB) ListRelayInstances(ctx context.Context, p Principal) ([]RelayInstance, error) {
	if d == nil || p.OrgID == "" {
		return nil, nil
	}
	var out []RelayInstance
	err := d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		rows, err := tx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, name, base_url, key_prefix, last4, created_by_email,
			       created_at, updated_at, last_used_at, revoked, revoked_at
			FROM relay_instances
			WHERE org_id = ?
			ORDER BY revoked ASC, created_at DESC`), p.OrgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it RelayInstance
			var rev int
			if err := rows.Scan(
				&it.ID, &it.OrgID, &it.Name, &it.BaseURL, &it.KeyPrefix, &it.Last4,
				&it.CreatedByEmail, &it.CreatedAt, &it.UpdatedAt, &it.LastUsedAt,
				&rev, &it.RevokedAt,
			); err != nil {
				return err
			}
			it.Revoked = rev != 0
			out = append(out, it)
		}
		return rows.Err()
	})
	return out, err
}

// UpdateRelayInstanceBaseURL changes the pinned enterprise redirect origin for
// an active relay registration, automatically updating all historical PR redirects.
func (d *DB) UpdateRelayInstanceBaseURL(ctx context.Context, p Principal, instanceID, baseURL string) (RelayInstance, error) {
	if d == nil || p.OrgID == "" {
		return RelayInstance{}, ErrForbidden
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return RelayInstance{}, ErrNotFound
	}
	normURL, err := NormalizeRelayBaseURL(baseURL)
	if err != nil {
		return RelayInstance{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var out RelayInstance
	err = d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		res, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE relay_instances
			SET base_url = ?, updated_at = ?
			WHERE id = ? AND org_id = ? AND revoked = 0`),
			normURL, now, instanceID, p.OrgID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		var rev int
		err = tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, name, base_url, key_prefix, last4, created_by_email,
			       created_at, updated_at, last_used_at, revoked, revoked_at
			FROM relay_instances
			WHERE id = ? AND org_id = ?`), instanceID, p.OrgID).Scan(
			&out.ID, &out.OrgID, &out.Name, &out.BaseURL, &out.KeyPrefix, &out.Last4,
			&out.CreatedByEmail, &out.CreatedAt, &out.UpdatedAt, &out.LastUsedAt,
			&rev, &out.RevokedAt,
		)
		out.Revoked = rev != 0
		return err
	})
	return out, err
}

// RevokeRelayInstance immediately revokes a relay key and disables its relayed badges.
func (d *DB) RevokeRelayInstance(ctx context.Context, p Principal, instanceID string) error {
	if d == nil || p.OrgID == "" {
		return ErrForbidden
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return ErrNotFound
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return d.queryOrg(ctx, p.OrgID, func(tx sqlExec) error {
		res, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE relay_instances
			SET revoked = 1, revoked_at = ?, updated_at = ?
			WHERE id = ? AND org_id = ? AND revoked = 0`),
			now, now, instanceID, p.OrgID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ResolveRelayKey validates an sr_ bearer token and returns the active RelayInstance.
func (d *DB) ResolveRelayKey(ctx context.Context, rawKey string) (RelayInstance, error) {
	if d == nil {
		return RelayInstance{}, ErrNotFound
	}
	rawKey = strings.TrimSpace(rawKey)
	if !strings.HasPrefix(rawKey, RelayKeyPrefixTag) || len(rawKey) < 20 {
		return RelayInstance{}, ErrNotFound
	}
	prefix := rawKey[:11]
	sum := sha256.Sum256([]byte(rawKey))
	wantHash := hex.EncodeToString(sum[:])

	var matched RelayInstance
	var found bool
	err := d.execWorker(ctx, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, name, base_url, key_prefix, last4, key_hash,
			       created_by_email, created_at, updated_at, last_used_at, revoked, revoked_at
			FROM relay_instances
			WHERE key_prefix = ? AND revoked = 0`), prefix)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it RelayInstance
			var keyHash string
			var rev int
			if err := rows.Scan(
				&it.ID, &it.OrgID, &it.Name, &it.BaseURL, &it.KeyPrefix, &it.Last4, &keyHash,
				&it.CreatedByEmail, &it.CreatedAt, &it.UpdatedAt, &it.LastUsedAt, &rev, &it.RevokedAt,
			); err != nil {
				return err
			}
			it.Revoked = rev != 0
			if !it.Revoked && subtle.ConstantTimeCompare([]byte(keyHash), []byte(wantHash)) == 1 {
				matched = it
				found = true
				break
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if found {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			_, _ = qx.ExecContext(ctx, d.rebind(`
				UPDATE relay_instances SET last_used_at = ? WHERE id = ?`), now, matched.ID)
			matched.LastUsedAt = now
		}
		return nil
	})
	if err != nil {
		return RelayInstance{}, err
	}
	if !found {
		return RelayInstance{}, ErrNotFound
	}
	return matched, nil
}

// UpsertRelayBadge creates or updates a relayed badge payload for inst and returns
// the canonical public RelayBadge (including its stable unguessable ID).
func (d *DB) UpsertRelayBadge(ctx context.Context, inst RelayInstance, in RelayBadgeUpsert) (RelayBadge, error) {
	if d == nil || inst.ID == "" || inst.OrgID == "" || inst.Revoked {
		return RelayBadge{}, ErrForbidden
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = RelayKindLastLook
	}
	if kind != RelayKindLastLook && kind != RelayKindReplay {
		return RelayBadge{}, fmt.Errorf("unsupported relay badge kind %q", kind)
	}
	extID := strings.TrimSpace(in.ExternalShareID)
	if extID == "" || len(extID) > 128 {
		return RelayBadge{}, errors.New("external_share_id is required")
	}
	targetPath, err := NormalizeRelayTargetPath(in.TargetPath)
	if err != nil {
		return RelayBadge{}, err
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" {
		status = LastLookStatusQueued
	}
	if len(status) > 32 {
		status = status[:32]
	}
	verdict := strings.TrimSpace(in.Verdict)
	if len(verdict) > 64 {
		verdict = verdict[:64]
	}
	score := in.Score
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	clampCount := func(v int) int {
		if v < 0 {
			return 0
		}
		if v > 9999 {
			return 9999
		}
		return v
	}
	pCount := clampCount(in.PrimaryCount)
	sCount := clampCount(in.SecondaryCount)
	tCount := clampCount(in.TertiaryCount)
	scoreSetInt := 0
	if in.ScoreSet {
		scoreSetInt = 1
	}

	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	nowUnix := nowTime.UnixNano()

	newID, err := newRelayID("")
	if err != nil {
		return RelayBadge{}, err
	}

	var out RelayBadge
	err = d.queryOrg(ctx, inst.OrgID, func(tx sqlExec) error {
		var existingID, existingCreated string
		qerr := tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, created_at FROM relay_badges
			WHERE instance_id = ? AND kind = ? AND external_share_id = ?`),
			inst.ID, kind, extID).Scan(&existingID, &existingCreated)
		switch {
		case qerr == nil:
			_, err = tx.ExecContext(ctx, d.rebind(`
				UPDATE relay_badges
				SET target_path = ?, status = ?, verdict = ?, score = ?, score_set = ?,
				    primary_count = ?, secondary_count = ?, tertiary_count = ?,
				    updated_unix = ?, updated_at = ?
				WHERE id = ? AND org_id = ?`),
				targetPath, status, verdict, score, scoreSetInt,
				pCount, sCount, tCount, nowUnix, now, existingID, inst.OrgID)
			if err != nil {
				return err
			}
			out = RelayBadge{
				ID:              existingID,
				InstanceID:      inst.ID,
				OrgID:           inst.OrgID,
				Kind:            kind,
				ExternalShareID: extID,
				TargetPath:      targetPath,
				Status:          status,
				Verdict:         verdict,
				Score:           score,
				ScoreSet:        in.ScoreSet,
				PrimaryCount:    pCount,
				SecondaryCount:  sCount,
				TertiaryCount:   tCount,
				UpdatedUnix:     nowUnix,
				CreatedAt:       existingCreated,
				UpdatedAt:       now,
			}
			return nil
		case errors.Is(qerr, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, d.rebind(`
				INSERT INTO relay_badges (
					id, instance_id, org_id, kind, external_share_id, target_path,
					status, verdict, score, score_set, primary_count, secondary_count,
					tertiary_count, updated_unix, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
				newID, inst.ID, inst.OrgID, kind, extID, targetPath,
				status, verdict, score, scoreSetInt, pCount, sCount,
				tCount, nowUnix, now, now)
			if err != nil {
				return err
			}
			out = RelayBadge{
				ID:              newID,
				InstanceID:      inst.ID,
				OrgID:           inst.OrgID,
				Kind:            kind,
				ExternalShareID: extID,
				TargetPath:      targetPath,
				Status:          status,
				Verdict:         verdict,
				Score:           score,
				ScoreSet:        in.ScoreSet,
				PrimaryCount:    pCount,
				SecondaryCount:  sCount,
				TertiaryCount:   tCount,
				UpdatedUnix:     nowUnix,
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			return nil
		default:
			return qerr
		}
	})
	return out, err
}

// GetRelayBadge resolves a public relayed badge by its unguessable ID.
// Returns ErrNotFound if the badge does not exist or its owning instance was revoked.
func (d *DB) GetRelayBadge(ctx context.Context, id string) (RelayBadgeWithInstance, error) {
	if d == nil {
		return RelayBadgeWithInstance{}, ErrNotFound
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 64 {
		return RelayBadgeWithInstance{}, ErrNotFound
	}
	var out RelayBadgeWithInstance
	var scoreSet int
	err := d.execWorker(ctx, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT b.id, b.instance_id, b.org_id, b.kind, b.external_share_id, b.target_path,
			       b.status, b.verdict, b.score, b.score_set, b.primary_count, b.secondary_count,
			       b.tertiary_count, b.updated_unix, b.created_at, b.updated_at,
			       i.base_url, i.name
			FROM relay_badges b
			JOIN relay_instances i ON i.id = b.instance_id
			WHERE b.id = ? AND i.revoked = 0`), id).Scan(
			&out.Badge.ID, &out.Badge.InstanceID, &out.Badge.OrgID, &out.Badge.Kind,
			&out.Badge.ExternalShareID, &out.Badge.TargetPath, &out.Badge.Status,
			&out.Badge.Verdict, &out.Badge.Score, &scoreSet, &out.Badge.PrimaryCount,
			&out.Badge.SecondaryCount, &out.Badge.TertiaryCount, &out.Badge.UpdatedUnix,
			&out.Badge.CreatedAt, &out.Badge.UpdatedAt, &out.BaseURL, &out.Name,
		)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return RelayBadgeWithInstance{}, ErrNotFound
	}
	if err != nil {
		return RelayBadgeWithInstance{}, err
	}
	out.Badge.ScoreSet = scoreSet != 0
	return out, nil
}
