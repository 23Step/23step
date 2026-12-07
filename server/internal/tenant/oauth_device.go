package tenant

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	OAuthDeviceCodePrefix   = "stod_"
	OAuthDeviceGrantType    = "urn:ietf:params:oauth:grant-type:device_code"
	OAuthDeviceCodeTTL      = 10 * time.Minute
	OAuthDevicePollInterval = 5
	OAuthDeviceSlowDownStep = 5
	OAuthDeviceMaxInterval  = 60

	OAuthDevicePending  = "pending"
	OAuthDeviceApproved = "approved"
	OAuthDeviceDenied   = "denied"
	OAuthDeviceConsumed = "consumed"

	// RFC 8628 §6.1 unambiguous 20-consonant alphabet (no vowels or 0/O/1/I/L).
	deviceUserCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	deviceUserCodeLen      = 8
)

var (
	ErrDeviceAuthPending   = errors.New("oauth device authorization pending")
	ErrDeviceSlowDown      = errors.New("oauth device polling too fast")
	ErrDeviceAccessDenied  = errors.New("oauth device authorization denied")
	ErrDeviceExpired       = errors.New("oauth device code expired")
	ErrDeviceInvalidTarget = errors.New("oauth device resource mismatch")
)

// OAuthDeviceCode stores an RFC 8628 Device Authorization Grant transaction.
type OAuthDeviceCode struct {
	DeviceCodeHash  string
	UserCodeHash    string
	UserCodeDisplay string
	ClientID        string
	Resource        string
	Scopes          []string
	Label           string
	Status          string
	OrgID           string
	UserEmail       string
	IntervalSec     int
	LastPollUnix    int64
	ExpiresUnix     int64
	CreatedAt       string
}

// NormalizeDeviceUserCode strips whitespace and hyphens, uppercases, and validates
// an RFC 8628 8-character consonant user code, returning both compact ("BCDFGHJK")
// and formatted ("BCDF-GHJK") representations.
func NormalizeDeviceUserCode(raw string) (compact, display string, ok bool) {
	var b strings.Builder
	b.Grow(deviceUserCodeLen)
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if r == '-' || r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			continue
		}
		if !strings.ContainsRune(deviceUserCodeAlphabet, r) {
			return "", "", false
		}
		b.WriteRune(r)
		if b.Len() > deviceUserCodeLen {
			return "", "", false
		}
	}
	if b.Len() != deviceUserCodeLen {
		return "", "", false
	}
	compact = b.String()
	display = compact[:4] + "-" + compact[4:]
	return compact, display, true
}

func generateDeviceUserCode() (compact, display string, err error) {
	const alphaLen = len(deviceUserCodeAlphabet) // 20
	const limit = 256 - (256 % alphaLen)         // 240: unbiased rejection threshold
	var out [deviceUserCodeLen]byte
	var buf [32]byte
	pos := 0
	for pos < deviceUserCodeLen {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", "", err
		}
		for _, v := range buf {
			if int(v) >= limit {
				continue
			}
			out[pos] = deviceUserCodeAlphabet[int(v)%alphaLen]
			pos++
			if pos == deviceUserCodeLen {
				break
			}
		}
	}
	compact = string(out[:])
	display = compact[:4] + "-" + compact[4:]
	return compact, display, nil
}

// CreateOAuthDeviceCode mints a new RFC 8628 device_code + user_code pair for headless sign-in.
func (d *DB) CreateOAuthDeviceCode(ctx context.Context, rec OAuthDeviceCode, now time.Time) (rawDeviceCode, userCodeDisplay string, out OAuthDeviceCode, err error) {
	rawDeviceCode, err = randomSecret(OAuthDeviceCodePrefix, 32)
	if err != nil {
		return "", "", OAuthDeviceCode{}, err
	}
	compactUserCode, displayUserCode, err := generateDeviceUserCode()
	if err != nil {
		return "", "", OAuthDeviceCode{}, err
	}
	nowUTC := now.UTC()
	if rec.ExpiresUnix <= 0 {
		rec.ExpiresUnix = nowUTC.Add(OAuthDeviceCodeTTL).Unix()
	}
	if rec.IntervalSec <= 0 {
		rec.IntervalSec = OAuthDevicePollInterval
	}
	canonScopes := CanonicalScopes(rec.Scopes)
	if len(canonScopes) == 0 {
		canonScopes = []string{ScopeRead, ScopeWrite}
	}
	out = OAuthDeviceCode{
		DeviceCodeHash:  sha256Hex(rawDeviceCode),
		UserCodeHash:    sha256Hex(compactUserCode),
		UserCodeDisplay: displayUserCode,
		ClientID:        strings.TrimSpace(rec.ClientID),
		Resource:        NormalizeOAuthResource(rec.Resource),
		Scopes:          canonScopes,
		Label:           strings.TrimSpace(rec.Label),
		Status:          OAuthDevicePending,
		IntervalSec:     rec.IntervalSec,
		ExpiresUnix:     rec.ExpiresUnix,
		CreatedAt:       nowUTC.Format(time.RFC3339),
	}
	err = d.withOAuthLookup(ctx, func(qx sqlExec) error {
		// Opportunistically prune rows that expired over an hour ago.
		_, _ = qx.ExecContext(ctx, d.rebind(`DELETE FROM oauth_device_codes WHERE expires_unix < ?`), nowUTC.Add(-time.Hour).Unix())
		_, e := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO oauth_device_codes (
				device_code_hash, user_code_hash, user_code_display, client_id, resource,
				scopes, label, status, org_id, user_email, interval_sec, last_poll_unix,
				expires_unix, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, 0, ?, ?)`),
			out.DeviceCodeHash, out.UserCodeHash, out.UserCodeDisplay, out.ClientID, out.Resource,
			strings.Join(out.Scopes, " "), out.Label, out.Status, out.IntervalSec, out.ExpiresUnix, out.CreatedAt)
		return e
	})
	if err != nil {
		return "", "", OAuthDeviceCode{}, err
	}
	return rawDeviceCode, displayUserCode, out, nil
}

// LookupOAuthDeviceCodeByUserCode loads a pending device authorization record by user_code.
func (d *DB) LookupOAuthDeviceCodeByUserCode(ctx context.Context, rawUserCode string, now time.Time) (OAuthDeviceCode, error) {
	compact, _, ok := NormalizeDeviceUserCode(rawUserCode)
	if !ok {
		return OAuthDeviceCode{}, ErrNotFound
	}
	hash := sha256Hex(compact)
	var out OAuthDeviceCode
	err := d.withOAuthLookup(ctx, func(qx sqlExec) error {
		var scopesStr string
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT device_code_hash, user_code_hash, user_code_display, client_id, resource,
			       scopes, label, status, org_id, user_email, interval_sec, last_poll_unix,
			       expires_unix, created_at
			FROM oauth_device_codes WHERE user_code_hash = ?`), hash).
			Scan(&out.DeviceCodeHash, &out.UserCodeHash, &out.UserCodeDisplay, &out.ClientID,
				&out.Resource, &scopesStr, &out.Label, &out.Status, &out.OrgID, &out.UserEmail,
				&out.IntervalSec, &out.LastPollUnix, &out.ExpiresUnix, &out.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if now.UTC().Unix() > out.ExpiresUnix {
			return ErrDeviceExpired
		}
		if out.Status != OAuthDevicePending {
			return ErrForbidden
		}
		out.Scopes = CanonicalScopes(strings.Fields(scopesStr))
		return nil
	})
	return out, err
}

// DecideOAuthDeviceCode atomically approves or denies a pending device authorization code
// on behalf of an authenticated human user in orgID.
func (d *DB) DecideOAuthDeviceCode(ctx context.Context, rawUserCode, decision, orgID, userEmail string, now time.Time) (OAuthDeviceCode, error) {
	compact, _, ok := NormalizeDeviceUserCode(rawUserCode)
	if !ok {
		return OAuthDeviceCode{}, ErrNotFound
	}
	var nextStatus string
	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "approve":
		nextStatus = OAuthDeviceApproved
	case "deny":
		nextStatus = OAuthDeviceDenied
	default:
		return OAuthDeviceCode{}, ErrInvalidName
	}
	hash := sha256Hex(compact)
	nowUnix := now.UTC().Unix()
	cleanEmail := strings.ToLower(strings.TrimSpace(userEmail))
	cleanOrg := strings.TrimSpace(orgID)
	var out OAuthDeviceCode
	err := d.withOAuthLookup(ctx, func(qx sqlExec) error {
		var scopesStr string
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT device_code_hash, user_code_hash, user_code_display, client_id, resource,
			       scopes, label, status, org_id, user_email, interval_sec, last_poll_unix,
			       expires_unix, created_at
			FROM oauth_device_codes WHERE user_code_hash = ?`), hash).
			Scan(&out.DeviceCodeHash, &out.UserCodeHash, &out.UserCodeDisplay, &out.ClientID,
				&out.Resource, &scopesStr, &out.Label, &out.Status, &out.OrgID, &out.UserEmail,
				&out.IntervalSec, &out.LastPollUnix, &out.ExpiresUnix, &out.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if nowUnix > out.ExpiresUnix {
			return ErrDeviceExpired
		}
		if out.Status != OAuthDevicePending {
			return ErrForbidden
		}
		res, uerr := qx.ExecContext(ctx, d.rebind(`
			UPDATE oauth_device_codes
			SET status = ?, org_id = ?, user_email = ?
			WHERE user_code_hash = ? AND status = ? AND expires_unix >= ?`),
			nextStatus, cleanOrg, cleanEmail, hash, OAuthDevicePending, nowUnix)
		if uerr != nil {
			return uerr
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrForbidden
		}
		out.Status = nextStatus
		out.OrgID = cleanOrg
		out.UserEmail = cleanEmail
		out.Scopes = CanonicalScopes(strings.Fields(scopesStr))
		return nil
	})
	return out, err
}

// PollOAuthDeviceCode checks and (when approved) atomically consumes a device_code
// for POST /oauth/token with grant_type=urn:ietf:params:oauth:grant-type:device_code.
func (d *DB) PollOAuthDeviceCode(ctx context.Context, rawDeviceCode, clientID, resourceRaw string, now time.Time) (OAuthDeviceCode, error) {
	rawDeviceCode = strings.TrimSpace(rawDeviceCode)
	if !strings.HasPrefix(rawDeviceCode, OAuthDeviceCodePrefix) {
		return OAuthDeviceCode{}, ErrNotFound
	}
	hash := sha256Hex(rawDeviceCode)
	nowUnix := now.UTC().Unix()
	cleanClientID := strings.TrimSpace(clientID)
	var out OAuthDeviceCode
	err := d.withOAuthLookup(ctx, func(qx sqlExec) error {
		var scopesStr string
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT device_code_hash, user_code_hash, user_code_display, client_id, resource,
			       scopes, label, status, org_id, user_email, interval_sec, last_poll_unix,
			       expires_unix, created_at
			FROM oauth_device_codes WHERE device_code_hash = ?`), hash).
			Scan(&out.DeviceCodeHash, &out.UserCodeHash, &out.UserCodeDisplay, &out.ClientID,
				&out.Resource, &scopesStr, &out.Label, &out.Status, &out.OrgID, &out.UserEmail,
				&out.IntervalSec, &out.LastPollUnix, &out.ExpiresUnix, &out.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cleanClientID == "" || out.ClientID != cleanClientID {
			return ErrForbidden
		}
		if strings.TrimSpace(resourceRaw) != "" && !OAuthResourceMatches(out.Resource, resourceRaw) {
			return ErrDeviceInvalidTarget
		}
		if nowUnix > out.ExpiresUnix {
			return ErrDeviceExpired
		}
		switch out.Status {
		case OAuthDeviceConsumed:
			return ErrNotFound
		case OAuthDeviceDenied:
			_, _ = qx.ExecContext(ctx, d.rebind(`
				UPDATE oauth_device_codes SET status = ?, last_poll_unix = ?
				WHERE device_code_hash = ? AND status = ?`),
				OAuthDeviceConsumed, nowUnix, hash, OAuthDeviceDenied)
			return ErrDeviceAccessDenied
		case OAuthDevicePending:
			if out.LastPollUnix > 0 && nowUnix-out.LastPollUnix < int64(out.IntervalSec) {
				nextInterval := out.IntervalSec + OAuthDeviceSlowDownStep
				if nextInterval > OAuthDeviceMaxInterval {
					nextInterval = OAuthDeviceMaxInterval
				}
				_, _ = qx.ExecContext(ctx, d.rebind(`
					UPDATE oauth_device_codes SET interval_sec = ?, last_poll_unix = ?
					WHERE device_code_hash = ? AND status = ?`),
					nextInterval, nowUnix, hash, OAuthDevicePending)
				return ErrDeviceSlowDown
			}
			_, _ = qx.ExecContext(ctx, d.rebind(`
				UPDATE oauth_device_codes SET last_poll_unix = ?
				WHERE device_code_hash = ? AND status = ?`),
				nowUnix, hash, OAuthDevicePending)
			return ErrDeviceAuthPending
		case OAuthDeviceApproved:
			res, uerr := qx.ExecContext(ctx, d.rebind(`
				UPDATE oauth_device_codes SET status = ?, last_poll_unix = ?
				WHERE device_code_hash = ? AND status = ?`),
				OAuthDeviceConsumed, nowUnix, hash, OAuthDeviceApproved)
			if uerr != nil {
				return uerr
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				return ErrNotFound
			}
			out.Status = OAuthDeviceConsumed
			out.Scopes = CanonicalScopes(strings.Fields(scopesStr))
			return nil
		default:
			return ErrNotFound
		}
	})
	return out, err
}
