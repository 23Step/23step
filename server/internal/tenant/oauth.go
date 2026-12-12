package tenant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

const (
	OAuthAccessPrefix  = "sto_"
	OAuthRefreshPrefix = "stor_"
	OAuthCodePrefix    = "stoc_"

	OAuthCodeTTL    = 60 * time.Second
	OAuthAccessTTL  = time.Hour
	OAuthRefreshTTL = 30 * 24 * time.Hour
)

// OAuthClient stores a registered or cached MCP OAuth 2.1 client.
type OAuthClient struct {
	ClientID         string   `json:"client_id"`
	ClientName       string   `json:"client_name"`
	RedirectURIs     []string `json:"redirect_uris"`
	RegistrationKind string   `json:"registration_kind"` // "dcr", "cimd", "static"
	CreatedAt        string   `json:"created_at"`
}

// OAuthCode stores a single-use, PKCE-bound OAuth 2.1 authorization code.
type OAuthCode struct {
	CodeHash            string
	ClientID            string
	UserEmail           string
	OrgID               string
	RedirectURI         string
	Resource            string
	Scopes              []string
	CodeChallenge       string
	CodeChallengeMethod string
	ExpiresUnix         int64
	Used                bool
	CreatedAt           string
	Label               string
}

// OAuthToken represents one issued OAuth 2.1 access/refresh token pair.
type OAuthToken struct {
	ID                 string
	FamilyID           string
	OrgID              string
	UserEmail          string
	ClientID           string
	Resource           string
	Scopes             []string
	AccessExpiresUnix  int64
	RefreshExpiresUnix int64
	Revoked            bool
	CreatedAt          string
	LastUsedAt         string
	Label              string
}

// OAuthSessionSummary aggregates an OAuth token family (initial grant + rotations)
// for display and revocation in Account › Connected sessions.
type OAuthSessionSummary struct {
	FamilyID           string
	ClientID           string
	Label              string
	UserEmail          string
	Resource           string
	Scopes             []string
	CreatedAt          string
	LastUsedAt         string
	RefreshExpiresUnix int64
	Revoked            bool
	Expired            bool
}

func randomSecret(prefix string, byteLen int) (string, error) {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// CanonicalScopes normalizes legacy scope aliases (steps:read -> runs:read, steps:write -> runs:write)
// and deduplicates scopes in order.
func CanonicalScopes(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.ToLower(strings.TrimSpace(s))
		switch s {
		case LegacyScopeRead:
			s = ScopeRead
		case LegacyScopeWrite:
			s = ScopeWrite
		}
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// NormalizeOAuthResource canonicalizes an RFC 8707 MCP resource URI so
// https://mcp.23step.com and https://mcp.23step.com/mcp compare consistently.
func NormalizeOAuthResource(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimRight(strings.ToLower(raw), "/")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	p := strings.TrimRight(u.Path, "/")
	if p == "" || p == "/mcp" {
		return scheme + "://" + host
	}
	return scheme + "://" + host + p
}

// OAuthResourceMatches checks whether tokenRes authorizes access to expectedRes.
// Empty tokenRes matches when a legacy/unspecified client did not pass RFC 8707 resource,
// whereas any explicitly bound resource must match expectedRes (normalizing optional /mcp suffix).
func OAuthResourceMatches(tokenRes, expectedRes string) bool {
	tr := NormalizeOAuthResource(tokenRes)
	er := NormalizeOAuthResource(expectedRes)
	if tr == "" || er == "" {
		return true
	}
	if tr == er {
		return true
	}
	// Allow a server-level token bound to https://mcp.23step.com to access /mcp/plugins/*.
	return strings.HasPrefix(er, tr+"/")
}

func (d *DB) withOAuthLookup(ctx context.Context, fn func(qx sqlExec) error) error {
	return d.withFlags(ctx, "", map[string]string{"oauth_lookup": "1"}, fn)
}

// UpsertOAuthClient stores or updates an OAuth 2.1 client definition.
func (d *DB) UpsertOAuthClient(ctx context.Context, c OAuthClient) (OAuthClient, error) {
	c.ClientID = strings.TrimSpace(c.ClientID)
	if c.ClientID == "" {
		return OAuthClient{}, ErrInvalidName
	}
	if c.RegistrationKind == "" {
		c.RegistrationKind = "dcr"
	}
	if c.CreatedAt == "" {
		c.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	rawURIs, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return OAuthClient{}, err
	}
	_, err = d.sql.ExecContext(ctx, d.rebind(`
		INSERT INTO oauth_clients (client_id, client_name, redirect_uris_json, registration_kind, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (client_id) DO UPDATE SET
			client_name = excluded.client_name,
			redirect_uris_json = excluded.redirect_uris_json,
			registration_kind = excluded.registration_kind`),
		c.ClientID, c.ClientName, string(rawURIs), c.RegistrationKind, c.CreatedAt)
	return c, err
}

// GetOAuthClient loads a registered OAuth 2.1 client by client_id.
func (d *DB) GetOAuthClient(ctx context.Context, clientID string) (OAuthClient, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return OAuthClient{}, ErrNotFound
	}
	var c OAuthClient
	var rawURIs string
	err := d.sql.QueryRowContext(ctx, d.rebind(`
		SELECT client_id, client_name, redirect_uris_json, registration_kind, created_at
		FROM oauth_clients WHERE client_id = ?`), clientID).
		Scan(&c.ClientID, &c.ClientName, &rawURIs, &c.RegistrationKind, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthClient{}, ErrNotFound
	}
	if err != nil {
		return OAuthClient{}, err
	}
	_ = json.Unmarshal([]byte(rawURIs), &c.RedirectURIs)
	return c, nil
}

// CreateOAuthCode mints a single-use PKCE authorization code for (orgID, userEmail).
func (d *DB) CreateOAuthCode(ctx context.Context, rec OAuthCode, now time.Time) (string, error) {
	rawCode, err := randomSecret(OAuthCodePrefix, 32)
	if err != nil {
		return "", err
	}
	if rec.CodeChallengeMethod == "" {
		rec.CodeChallengeMethod = "S256"
	}
	if rec.ExpiresUnix <= 0 {
		rec.ExpiresUnix = now.UTC().Add(OAuthCodeTTL).Unix()
	}
	createdAt := now.UTC().Format(time.RFC3339)
	scopesStr := strings.Join(CanonicalScopes(rec.Scopes), " ")
	hash := sha256Hex(rawCode)
	err = d.execOrg(ctx, rec.OrgID, `
		INSERT INTO oauth_codes (
			code_hash, client_id, user_email, org_id, redirect_uri, resource,
			scopes, code_challenge, code_challenge_method, expires_unix, used, created_at, label
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		hash, rec.ClientID, strings.ToLower(strings.TrimSpace(rec.UserEmail)), rec.OrgID,
		rec.RedirectURI, NormalizeOAuthResource(rec.Resource), scopesStr,
		rec.CodeChallenge, rec.CodeChallengeMethod, rec.ExpiresUnix, createdAt, strings.TrimSpace(rec.Label))
	if err != nil {
		return "", err
	}
	return rawCode, nil
}

// ConsumeOAuthCode atomically marks an authorization code as used and returns its payload.
// Reusing a code returns ErrForbidden; expired or missing codes return ErrNotFound.
func (d *DB) ConsumeOAuthCode(ctx context.Context, rawCode string, now time.Time) (OAuthCode, error) {
	rawCode = strings.TrimSpace(rawCode)
	if !strings.HasPrefix(rawCode, OAuthCodePrefix) {
		return OAuthCode{}, ErrNotFound
	}
	hash := sha256Hex(rawCode)
	var out OAuthCode
	err := d.withOAuthLookup(ctx, func(qx sqlExec) error {
		var scopesStr string
		var usedInt int
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT code_hash, client_id, user_email, org_id, redirect_uri, resource,
			       scopes, code_challenge, code_challenge_method, expires_unix, used, created_at, label
			FROM oauth_codes WHERE code_hash = ?`), hash).
			Scan(&out.CodeHash, &out.ClientID, &out.UserEmail, &out.OrgID, &out.RedirectURI,
				&out.Resource, &scopesStr, &out.CodeChallenge, &out.CodeChallengeMethod,
				&out.ExpiresUnix, &usedInt, &out.CreatedAt, &out.Label)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if usedInt != 0 {
			return ErrForbidden
		}
		if now.UTC().Unix() > out.ExpiresUnix {
			return ErrNotFound
		}
		res, uerr := qx.ExecContext(ctx, d.rebind(`
			UPDATE oauth_codes SET used = 1 WHERE code_hash = ? AND used = 0`), hash)
		if uerr != nil {
			return uerr
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrForbidden
		}
		out.Used = true
		out.Scopes = CanonicalScopes(strings.Fields(scopesStr))
		return nil
	})
	return out, err
}

// CreateOAuthTokenPair issues a fresh short-lived access token and rotating refresh token.
func (d *DB) CreateOAuthTokenPair(
	ctx context.Context,
	familyID, orgID, userEmail, clientID, resource string,
	scopes []string,
	now time.Time,
) (rawAccess, rawRefresh string, tok OAuthToken, err error) {
	return d.CreateOAuthTokenPairWithLabel(ctx, familyID, orgID, userEmail, clientID, "", resource, scopes, now)
}

// CreateOAuthTokenPairWithLabel issues a fresh short-lived access token and rotating refresh token
// with an optional human-readable device/session label shown in Account › Connected sessions.
func (d *DB) CreateOAuthTokenPairWithLabel(
	ctx context.Context,
	familyID, orgID, userEmail, clientID, label, resource string,
	scopes []string,
	now time.Time,
) (rawAccess, rawRefresh string, tok OAuthToken, err error) {
	id, err := randomSecret("oat_", 16)
	if err != nil {
		return "", "", OAuthToken{}, err
	}
	if strings.TrimSpace(familyID) == "" {
		familyID, err = randomSecret("oaf_", 16)
		if err != nil {
			return "", "", OAuthToken{}, err
		}
	}
	rawAccess, err = randomSecret(OAuthAccessPrefix, 32)
	if err != nil {
		return "", "", OAuthToken{}, err
	}
	rawRefresh, err = randomSecret(OAuthRefreshPrefix, 32)
	if err != nil {
		return "", "", OAuthToken{}, err
	}
	canonScopes := CanonicalScopes(scopes)
	if len(canonScopes) == 0 {
		canonScopes = []string{ScopeRead}
	}
	normRes := NormalizeOAuthResource(resource)
	nowUTC := now.UTC()
	tok = OAuthToken{
		ID:                 id,
		FamilyID:           familyID,
		OrgID:              strings.TrimSpace(orgID),
		UserEmail:          strings.ToLower(strings.TrimSpace(userEmail)),
		ClientID:           strings.TrimSpace(clientID),
		Label:              strings.TrimSpace(label),
		Resource:           normRes,
		Scopes:             canonScopes,
		AccessExpiresUnix:  nowUTC.Add(OAuthAccessTTL).Unix(),
		RefreshExpiresUnix: nowUTC.Add(OAuthRefreshTTL).Unix(),
		CreatedAt:          nowUTC.Format(time.RFC3339),
	}
	err = d.withOAuthLookup(ctx, func(qx sqlExec) error {
		_, e := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO oauth_tokens (
				id, family_id, org_id, user_email, client_id, resource, scopes,
				access_hash, refresh_hash, access_expires_unix, refresh_expires_unix,
				revoked, created_at, last_used_at, label
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, '', ?)`),
			tok.ID, tok.FamilyID, tok.OrgID, tok.UserEmail, tok.ClientID, tok.Resource,
			strings.Join(tok.Scopes, " "), sha256Hex(rawAccess), sha256Hex(rawRefresh),
			tok.AccessExpiresUnix, tok.RefreshExpiresUnix, tok.CreatedAt, tok.Label)
		return e
	})
	if err != nil {
		return "", "", OAuthToken{}, err
	}
	return rawAccess, rawRefresh, tok, nil
}

const oauthLastUsedThrottle = 5 * time.Minute

// ResolveOAuthAccessToken validates a Bearer sto_... access token, enforces expiry
// and RFC 8707 resource audience matching, checks active org membership, and returns
// the canonical tenant.Principal. Results are cached briefly in keyCache and
// last_used_at updates are throttled to keep high-frequency CLI/OTLP traffic fast.
func (d *DB) ResolveOAuthAccessToken(ctx context.Context, rawAccess, expectedResource string, now time.Time) (Principal, error) {
	rawAccess = strings.TrimSpace(rawAccess)
	if !strings.HasPrefix(rawAccess, OAuthAccessPrefix) {
		return Principal{}, ErrNotFound
	}
	nowUTC := now.UTC()
	hash := sha256Hex(rawAccess)
	normExp := NormalizeOAuthResource(expectedResource)
	cacheKey := "oauth:" + hash + "|" + normExp
	if cached, ok := d.keyCache.get(cacheKey, nowUTC); ok {
		return cached, nil
	}
	var tok OAuthToken
	var scopesStr string
	var revokedInt int
	err := d.withOAuthLookup(ctx, func(qx sqlExec) error {
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT id, family_id, org_id, user_email, client_id, resource, scopes,
			       access_expires_unix, refresh_expires_unix, revoked, created_at, last_used_at, label
			FROM oauth_tokens WHERE access_hash = ?`), hash).
			Scan(&tok.ID, &tok.FamilyID, &tok.OrgID, &tok.UserEmail, &tok.ClientID, &tok.Resource,
				&scopesStr, &tok.AccessExpiresUnix, &tok.RefreshExpiresUnix, &revokedInt,
				&tok.CreatedAt, &tok.LastUsedAt, &tok.Label)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if revokedInt != 0 || nowUTC.Unix() > tok.AccessExpiresUnix {
			return ErrNotFound
		}
		if !OAuthResourceMatches(tok.Resource, expectedResource) {
			return ErrForbidden
		}
		shouldStamp := tok.LastUsedAt == ""
		if !shouldStamp {
			if prevAt, perr := time.Parse(time.RFC3339, tok.LastUsedAt); perr != nil || nowUTC.Sub(prevAt) >= oauthLastUsedThrottle {
				shouldStamp = true
			}
		}
		if shouldStamp {
			_, _ = qx.ExecContext(ctx, d.rebind(`UPDATE oauth_tokens SET last_used_at = ? WHERE id = ?`),
				nowUTC.Format(time.RFC3339), tok.ID)
		}
		return nil
	})
	if err != nil {
		return Principal{}, err
	}
	// Verify the user is still an enabled member of the org (prevent stale access after offboarding).
	if tok.UserEmail != "" {
		if _, ok := d.MemberRole(ctx, tok.OrgID, tok.UserEmail); !ok {
			return Principal{}, ErrForbidden
		}
	}
	scopeMap := make(map[string]bool)
	for _, sc := range CanonicalScopes(strings.Fields(scopesStr)) {
		scopeMap[sc] = true
	}
	p := Principal{
		UserID: "oauth:" + tok.ID,
		OrgID:  tok.OrgID,
		Email:  tok.UserEmail,
		KeyID:  "oauth:" + tok.ID,
		Scopes: scopeMap,
	}
	d.keyCache.put(cacheKey, p, time.Unix(tok.AccessExpiresUnix, 0).UTC(), nowUTC)
	return p, nil
}

// RotateOAuthRefreshToken implements OAuth 2.1 rotating refresh tokens with reuse detection:
// presenting an already-rotated/revoked refresh token immediately revokes the entire token family.
func (d *DB) RotateOAuthRefreshToken(
	ctx context.Context,
	rawRefresh, clientID, expectedResource string,
	now time.Time,
) (newAccess, newRefresh string, tok OAuthToken, err error) {
	rawRefresh = strings.TrimSpace(rawRefresh)
	if !strings.HasPrefix(rawRefresh, OAuthRefreshPrefix) {
		return "", "", OAuthToken{}, ErrNotFound
	}
	hash := sha256Hex(rawRefresh)
	var prev OAuthToken
	var scopesStr string
	var revokedInt int
	var familyRevoked bool
	err = d.withOAuthLookup(ctx, func(qx sqlExec) error {
		qerr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT id, family_id, org_id, user_email, client_id, resource, scopes,
			       access_expires_unix, refresh_expires_unix, revoked, created_at, label
			FROM oauth_tokens WHERE refresh_hash = ?`), hash).
			Scan(&prev.ID, &prev.FamilyID, &prev.OrgID, &prev.UserEmail, &prev.ClientID, &prev.Resource,
				&scopesStr, &prev.AccessExpiresUnix, &prev.RefreshExpiresUnix, &revokedInt, &prev.CreatedAt, &prev.Label)
		if errors.Is(qerr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		if revokedInt != 0 {
			// Reuse detected: revoke the entire family immediately.
			_, _ = qx.ExecContext(ctx, d.rebind(`UPDATE oauth_tokens SET revoked = 1 WHERE family_id = ?`), prev.FamilyID)
			familyRevoked = true
			return ErrForbidden
		}
		if now.UTC().Unix() > prev.RefreshExpiresUnix {
			return ErrNotFound
		}
		if strings.TrimSpace(clientID) != "" && prev.ClientID != strings.TrimSpace(clientID) {
			return ErrForbidden
		}
		if expectedResource != "" && !OAuthResourceMatches(prev.Resource, expectedResource) {
			return ErrForbidden
		}
		res, uerr := qx.ExecContext(ctx, d.rebind(`UPDATE oauth_tokens SET revoked = 1 WHERE id = ? AND revoked = 0`), prev.ID)
		if uerr != nil {
			return uerr
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			_, _ = qx.ExecContext(ctx, d.rebind(`UPDATE oauth_tokens SET revoked = 1 WHERE family_id = ?`), prev.FamilyID)
			familyRevoked = true
			return ErrForbidden
		}
		return nil
	})
	if familyRevoked && prev.OrgID != "" {
		d.keyCache.invalidateByOrg(prev.OrgID)
		d.notifyKeyInvalidation(prev.OrgID, "", "")
	} else if prev.ID != "" {
		d.keyCache.invalidateByKeyID("oauth:" + prev.ID)
	}
	if err != nil {
		return "", "", OAuthToken{}, err
	}
	if prev.UserEmail != "" {
		if _, ok := d.MemberRole(ctx, prev.OrgID, prev.UserEmail); !ok {
			return "", "", OAuthToken{}, ErrForbidden
		}
	}
	resToBind := prev.Resource
	if strings.TrimSpace(expectedResource) != "" {
		resToBind = NormalizeOAuthResource(expectedResource)
	}
	return d.CreateOAuthTokenPairWithLabel(ctx, prev.FamilyID, prev.OrgID, prev.UserEmail, prev.ClientID, prev.Label, resToBind, strings.Fields(scopesStr), now)
}

// RevokeOAuthToken revokes an access or refresh token (and its family when revoking a refresh token).
func (d *DB) RevokeOAuthToken(ctx context.Context, rawToken string) error {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil
	}
	hash := sha256Hex(rawToken)
	var orgID, tokID string
	var wholeFamily bool
	err := d.withOAuthLookup(ctx, func(qx sqlExec) error {
		if strings.HasPrefix(rawToken, OAuthRefreshPrefix) {
			var fam string
			if err := qx.QueryRowContext(ctx, d.rebind(`SELECT id, org_id, family_id FROM oauth_tokens WHERE refresh_hash = ?`), hash).Scan(&tokID, &orgID, &fam); err == nil && fam != "" {
				wholeFamily = true
				_, _ = qx.ExecContext(ctx, d.rebind(`UPDATE oauth_tokens SET revoked = 1 WHERE family_id = ?`), fam)
				return nil
			}
		}
		_ = qx.QueryRowContext(ctx, d.rebind(`SELECT id, org_id FROM oauth_tokens WHERE access_hash = ? OR refresh_hash = ? LIMIT 1`), hash, hash).Scan(&tokID, &orgID)
		_, err := qx.ExecContext(ctx, d.rebind(`UPDATE oauth_tokens SET revoked = 1 WHERE access_hash = ? OR refresh_hash = ?`), hash, hash)
		return err
	})
	if err == nil {
		if wholeFamily && orgID != "" {
			d.keyCache.invalidateByOrg(orgID)
			d.notifyKeyInvalidation(orgID, "", "")
		} else if tokID != "" {
			d.keyCache.invalidateByKeyID("oauth:" + tokID)
			if orgID != "" {
				d.notifyKeyInvalidation(orgID, "oauth:"+tokID, "")
			}
		}
	}
	return err
}

// ListOAuthSessions lists OAuth 2.1 token families visible to p (all org sessions for org admins,
// or the signed-in member's own sessions otherwise), ordered newest first.
func (d *DB) ListOAuthSessions(ctx context.Context, p Principal, now time.Time) ([]OAuthSessionSummary, error) {
	if strings.TrimSpace(p.OrgID) == "" {
		return nil, nil
	}
	isAdmin := p.Email != "" && d.CanManageOrg(ctx, p.OrgID, p.Email)
	nowUnix := now.UTC().Unix()
	var rowsData []OAuthToken
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		var rows *sql.Rows
		var qerr error
		if isAdmin {
			rows, qerr = qx.QueryContext(ctx, d.rebind(`
				SELECT id, family_id, org_id, user_email, client_id, resource, scopes,
				       access_expires_unix, refresh_expires_unix, revoked, created_at, last_used_at, label
				FROM oauth_tokens
				WHERE org_id = ?
				ORDER BY created_at ASC`), p.OrgID)
		} else {
			rows, qerr = qx.QueryContext(ctx, d.rebind(`
				SELECT id, family_id, org_id, user_email, client_id, resource, scopes,
				       access_expires_unix, refresh_expires_unix, revoked, created_at, last_used_at, label
				FROM oauth_tokens
				WHERE org_id = ? AND lower(user_email) = ?
				ORDER BY created_at ASC`), p.OrgID, strings.ToLower(strings.TrimSpace(p.Email)))
		}
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var t OAuthToken
			var scopesStr string
			var revokedInt int
			if serr := rows.Scan(&t.ID, &t.FamilyID, &t.OrgID, &t.UserEmail, &t.ClientID, &t.Resource,
				&scopesStr, &t.AccessExpiresUnix, &t.RefreshExpiresUnix, &revokedInt,
				&t.CreatedAt, &t.LastUsedAt, &t.Label); serr != nil {
				return serr
			}
			t.Revoked = revokedInt != 0
			t.Scopes = CanonicalScopes(strings.Fields(scopesStr))
			rowsData = append(rowsData, t)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	byFam := make(map[string]*OAuthSessionSummary)
	order := make([]string, 0)
	for _, t := range rowsData {
		s, ok := byFam[t.FamilyID]
		if !ok {
			s = &OAuthSessionSummary{
				FamilyID:           t.FamilyID,
				ClientID:           t.ClientID,
				Label:              t.Label,
				UserEmail:          t.UserEmail,
				Resource:           t.Resource,
				Scopes:             t.Scopes,
				CreatedAt:          t.CreatedAt,
				LastUsedAt:         t.LastUsedAt,
				RefreshExpiresUnix: t.RefreshExpiresUnix,
				Revoked:            t.Revoked,
			}
			byFam[t.FamilyID] = s
			order = append(order, t.FamilyID)
			continue
		}
		if t.CreatedAt != "" && (s.CreatedAt == "" || t.CreatedAt < s.CreatedAt) {
			s.CreatedAt = t.CreatedAt
		}
		if t.LastUsedAt != "" && (s.LastUsedAt == "" || t.LastUsedAt > s.LastUsedAt) {
			s.LastUsedAt = t.LastUsedAt
		}
		if t.RefreshExpiresUnix > s.RefreshExpiresUnix {
			s.RefreshExpiresUnix = t.RefreshExpiresUnix
		}
		if t.Label != "" {
			s.Label = t.Label
		}
		if len(t.Scopes) > 0 {
			s.Scopes = t.Scopes
		}
		// A family is active if ANY token in it is still non-revoked.
		if !t.Revoked {
			s.Revoked = false
		}
	}
	out := make([]OAuthSessionSummary, 0, len(order))
	for i := len(order) - 1; i >= 0; i-- {
		s := byFam[order[i]]
		s.Expired = !s.Revoked && s.RefreshExpiresUnix > 0 && nowUnix > s.RefreshExpiresUnix
		out = append(out, *s)
	}
	return out, nil
}

// RevokeOAuthFamily revokes all tokens in familyID for p's org (requires a human session
// and either ownership of the session or org admin role).
func (d *DB) RevokeOAuthFamily(ctx context.Context, p Principal, familyID string) error {
	if !p.CanMintTokens() {
		return ErrScope
	}
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return ErrNotFound
	}
	isAdmin := p.Email != "" && d.CanManageOrg(ctx, p.OrgID, p.Email)
	var ownerEmail string
	var matched bool
	err := d.queryOrg(ctx, p.OrgID, func(qx sqlExec) error {
		err := qx.QueryRowContext(ctx, d.rebind(`
			SELECT user_email FROM oauth_tokens WHERE org_id = ? AND family_id = ? LIMIT 1`), p.OrgID, familyID).
			Scan(&ownerEmail)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		matched = true
		return nil
	})
	if err != nil {
		return err
	}
	if !matched {
		return ErrNotFound
	}
	if !isAdmin && !strings.EqualFold(strings.TrimSpace(ownerEmail), strings.TrimSpace(p.Email)) {
		return ErrForbidden
	}
	if err := d.execOrg(ctx, p.OrgID, `UPDATE oauth_tokens SET revoked = 1 WHERE org_id = ? AND family_id = ?`, p.OrgID, familyID); err != nil {
		return err
	}
	d.keyCache.invalidateByOrg(p.OrgID)
	d.notifyKeyInvalidation(p.OrgID, "", "")
	return d.Audit(ctx, p, "oauth_revoke_session", familyID, "revoked", 0)
}

// PluginCreditCost returns the shared monthly AI credit cost per standard execution for pluginID.
// Free workflow plugins (such as PR Sync) cost 0 credits.
func PluginCreditCost(pluginID string) int {
	switch strings.ToLower(strings.TrimSpace(pluginID)) {
	case PluginPRSync:
		return 0
	case PluginAegis, PluginAttest, PluginTestForge, PluginSkilled:
		return 2
	default:
		return 1
	}
}

// PluginCreditCostForDepth returns the shared monthly AI credit cost for executing pluginID
// at the requested analysis depth ("standard" = 1x, "deep" = 2x for deep-capable plugins).
func PluginCreditCostForDepth(pluginID, depth string) int {
	base := PluginCreditCost(pluginID)
	if base <= 0 {
		return 0
	}
	if NormalizeAnalysisDepth(pluginID, depth) == AnalysisDepthDeep {
		return base * 2
	}
	return base
}

// OrgAICreditUsage returns the org's current-month AI credit spend, included monthly limit,
// and remaining credits. limit == 0 means unlimited (Enterprise).
func (o Org) EffectiveAICreditsUsed(now time.Time) int {
	ym := now.UTC().Format("2006-01")
	if o.AICreditsMonth != ym {
		return 0
	}
	return o.AICreditsUsed
}

// PlanAICreditLimit returns the included monthly AI plugin credits for the org's active tier.
// Zero means custom / unlimited (Enterprise without a custom monthly credit cap).
func (o Org) PlanAICreditLimit() int {
	switch o.EffectivePlanID() {
	case "pro":
		return 150
	case "team":
		return 600
	case "selfhost":
		return 0
	case "enterprise":
		if o.EnterpriseAICredits > 0 {
			return o.EnterpriseAICredits
		}
		return 0
	default:
		return 20
	}
}

// MonthlyAICreditsRemaining returns the unused portion of the org's included
// monthly plan allowance at time now. Returns 0 when limit == 0 (Enterprise unlimited)
// or when the monthly pool has been fully consumed.
func (o Org) MonthlyAICreditsRemaining(now time.Time) int {
	limit := o.PlanAICreditLimit()
	if limit <= 0 {
		return 0
	}
	rem := limit - o.EffectiveAICreditsUsed(now)
	if rem < 0 {
		return 0
	}
	return rem
}

// ExtraAICredits returns the org's non-expiring purchased extra AI credit balance.
func (o Org) ExtraAICredits() int {
	if o.AICreditsExtra < 0 {
		return 0
	}
	return o.AICreditsExtra
}

// TotalAICreditsRemaining returns the total spendable AI credits available right now:
// remaining included monthly allowance plus non-expiring extra purchased credits.
func (o Org) TotalAICreditsRemaining(now time.Time) int {
	return o.MonthlyAICreditsRemaining(now) + o.ExtraAICredits()
}

// AICreditsExhausted reports whether debiting cost AI credits would exceed the
// organization's available monthly allowance plus non-expiring extra credits.
// Free plugins (cost <= 0) and Enterprise plans (PlanAICreditLimit == 0) never exhaust credits.
func (o Org) AICreditsExhausted(now time.Time, cost int) bool {
	if cost <= 0 {
		return false
	}
	limit := o.PlanAICreditLimit()
	if limit <= 0 {
		return false
	}
	return o.TotalAICreditsRemaining(now) < cost
}

// CheckOrgAICredits evaluates whether orgID has enough remaining shared monthly AI credits
// (plus non-expiring extra credits) to execute pluginID in standard mode at time now.
func (d *DB) CheckOrgAICredits(ctx context.Context, orgID, pluginID string, now time.Time) (exhausted bool, used int, limit int, cost int, err error) {
	return d.CheckOrgAICreditsForDepth(ctx, orgID, pluginID, AnalysisDepthStandard, now)
}

// CheckOrgAICreditsForDepth evaluates whether orgID has enough remaining AI credits
// (monthly allowance + non-expiring extra credits) to execute pluginID at analysis depth at time now.
func (d *DB) CheckOrgAICreditsForDepth(ctx context.Context, orgID, pluginID, depth string, now time.Time) (exhausted bool, used int, limit int, cost int, err error) {
	cost = PluginCreditCostForDepth(pluginID, depth)
	if cost <= 0 {
		return false, 0, 0, 0, nil
	}
	org, err := d.Org(ctx, orgID)
	if err != nil {
		return false, 0, 0, cost, err
	}
	used = org.EffectiveAICreditsUsed(now)
	limit = org.PlanAICreditLimit()
	return org.AICreditsExhausted(now, cost), used, limit, cost, nil
}

// RecordOrgAICreditUsage atomically debits cost credits from orgID.
// Included monthly plan credits burn first; non-expiring purchased extra credits
// cover overflow beyond the monthly allowance.
// Reports monthly used, monthly limit, and whether usage exceeded both monthly and extra pools.
func (d *DB) RecordOrgAICreditUsage(ctx context.Context, orgID string, cost int, now time.Time) (used int, limit int, overage bool, err error) {
	if cost <= 0 {
		cost = 1
	}
	ym := now.UTC().Format("2006-01")
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return 0, 0, false, err
	}
	defer tx.Rollback()
	var plan, status, curMonth string
	var curUsed, curExtra, entCredits int
	sel := `SELECT plan, plan_status, ai_credits_month, ai_credits_used, ai_credits_extra, enterprise_ai_credits FROM orgs WHERE id = ?`
	if d.postgres {
		sel += ` FOR UPDATE`
	}
	qerr := tx.QueryRowContext(ctx, d.rebind(sel), orgID).Scan(&plan, &status, &curMonth, &curUsed, &curExtra, &entCredits)
	if errors.Is(qerr, sql.ErrNoRows) {
		return 0, 0, false, ErrNotFound
	}
	if qerr != nil {
		return 0, 0, false, qerr
	}
	if curMonth != ym {
		curMonth = ym
		curUsed = 0
	}
	if curExtra < 0 {
		curExtra = 0
	}
	o := Org{Plan: plan, PlanStatus: status, EnterpriseAICredits: entCredits}
	d.applySelfHost(&o)
	limit = o.PlanAICreditLimit()
	if limit <= 0 {
		curUsed += cost
		overage = false
	} else {
		monthlyAvail := limit - curUsed
		if monthlyAvail < 0 {
			monthlyAvail = 0
		}
		fromMonthly := cost
		if fromMonthly > monthlyAvail {
			fromMonthly = monthlyAvail
		}
		curUsed += fromMonthly
		rem := cost - fromMonthly
		if rem > 0 {
			fromExtra := rem
			if fromExtra > curExtra {
				fromExtra = curExtra
			}
			curExtra -= fromExtra
			rem -= fromExtra
			if rem > 0 {
				curUsed += rem
				overage = true
			}
		}
	}
	if _, uerr := tx.ExecContext(ctx, d.rebind(`
		UPDATE orgs SET ai_credits_month = ?, ai_credits_used = ?, ai_credits_extra = ? WHERE id = ?`),
		curMonth, curUsed, curExtra, orgID); uerr != nil {
		return 0, 0, false, uerr
	}
	if cerr := tx.Commit(); cerr != nil {
		return 0, 0, false, cerr
	}
	d.bumpOrgWriteSeq()
	used = curUsed
	return used, limit, overage, nil
}

// IncrementOrgAutoLastLookCount increments the org's lifetime free auto-LastLook counter
// (used to automatically generate LastLook briefs on the first 5 pushed/PR sessions).
func (d *DB) IncrementOrgAutoLastLookCount(ctx context.Context, orgID string) (int, error) {
	var next int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		var cur int
		if err := qx.QueryRowContext(ctx, d.rebind(`SELECT auto_lastlook_count FROM orgs WHERE id = ?`), orgID).Scan(&cur); err != nil {
			return err
		}
		next = cur + 1
		_, err := qx.ExecContext(ctx, d.rebind(`UPDATE orgs SET auto_lastlook_count = ? WHERE id = ?`), next, orgID)
		return err
	})
	return next, err
}
