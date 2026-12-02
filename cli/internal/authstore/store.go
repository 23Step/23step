// Package authstore manages OAuth 2.1 CLI credentials (~/.config/23step/credentials.json)
// with cross-process file locking for safe rotating refresh token renewal, plus fallback
// resolution to static API key files and environment variables.
package authstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/internal/tokenfile"
)

const (
	// RefreshLeeway is how early before access_token expiry a proactive refresh runs.
	RefreshLeeway = 2 * time.Minute

	defaultProdAPIURL  = "https://api.23step.com"
	defaultProdAuthURL = "https://app.23step.com"
)

var (
	// ErrNotAuthenticated indicates no OAuth session or static key was found.
	ErrNotAuthenticated = errors.New("not authenticated: run `23step login` (or set STEP23_TOKEN / pass --token-file)")
	// ErrSessionExpired indicates the OAuth refresh token was rejected or revoked.
	ErrSessionExpired = errors.New("oauth session expired or revoked")
	// ErrNotRefreshable indicates a static token cannot be refreshed via OAuth.
	ErrNotRefreshable = errors.New("static token cannot be refreshed")
)

// TokenSource yields bearer tokens for API calls and supports single-flight refresh on 401.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
	ForceRefresh(ctx context.Context, failedToken string) (string, error)
}

// Profile stores one OAuth 2.1 session bound to an API endpoint.
type Profile struct {
	APIBase      string   `json:"api_base"`
	AuthBase     string   `json:"auth_base"`
	ClientID     string   `json:"client_id"`
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresAt    string   `json:"expires_at"`
	Scopes       []string `json:"scopes,omitempty"`
	Email        string   `json:"email,omitempty"`
	OrgID        string   `json:"org_id,omitempty"`
	OrgName      string   `json:"org_name,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
	Label        string   `json:"label,omitempty"`
	UpdatedAt    string   `json:"updated_at,omitempty"`
}

// File is the on-disk schema of ~/.config/23step/credentials.json.
type File struct {
	Version  int                `json:"version"`
	Profiles map[string]Profile `json:"profiles"`
}

var procMu sync.Mutex

// DefaultPath returns the credentials JSON file path (STEP23_CREDENTIALS_FILE or ~/.config/23step/credentials.json).
func DefaultPath() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv("STEP23_CREDENTIALS_FILE")); explicit != "" {
		return expandTilde(explicit), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("could not determine home directory")
	}
	return filepath.Join(home, ".config", "23step", "credentials.json"), nil
}

// LockPath returns the sibling cross-process lock path shared by Go CLI, Python hooks, and Overlay.
func LockPath(credPath string) string {
	return filepath.Join(filepath.Dir(credPath), "credentials.lock")
}

func expandTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// NormalizeAPIBase canonicalizes an API base URL for consistent profile map lookups.
func NormalizeAPIBase(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultProdAPIURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimRight(strings.ToLower(raw), "/")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "/v1/traces" || u.Path == "/v1/logs" {
		u.Path = ""
	}
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

func defaultAuthBase(apiBase string) string {
	norm := NormalizeAPIBase(apiBase)
	if norm == defaultProdAPIURL || norm == defaultProdAuthURL {
		return defaultProdAuthURL
	}
	return norm
}

func readFileUnlocked(path string) (File, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return File{Version: 1, Profiles: map[string]Profile{}}, nil
	}
	if err != nil {
		return File{}, err
	}
	var f File
	if err := json.Unmarshal(raw, &f); err != nil {
		return File{}, fmt.Errorf("parse credentials file %s: %w", path, err)
	}
	if f.Version == 0 {
		f.Version = 1
	}
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}
	return f, nil
}

func writeFileAtomicUnlocked(path string, f File) error {
	if f.Version == 0 {
		f.Version = 1
	}
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(dir, ".credentials-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(path, 0o600)
}

func withFileLock(credPath string, fn func() error) error {
	procMu.Lock()
	defer procMu.Unlock()

	dir := filepath.Dir(credPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lp := LockPath(credPath)
	lf, err := os.OpenFile(lp, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := lockFile(lf); err != nil {
		return err
	}
	defer unlockFile(lf)
	return fn()
}

// LoadProfile reads the stored OAuth profile for apiBase without acquiring the refresh lock.
func LoadProfile(credPath, apiBase string) (Profile, bool, error) {
	if strings.TrimSpace(credPath) == "" {
		var err error
		credPath, err = DefaultPath()
		if err != nil {
			return Profile{}, false, err
		}
	}
	f, err := readFileUnlocked(credPath)
	if err != nil {
		return Profile{}, false, err
	}
	key := NormalizeAPIBase(apiBase)
	prof, ok := f.Profiles[key]
	if !ok {
		return Profile{}, false, nil
	}
	if prof.APIBase == "" {
		prof.APIBase = key
	}
	if prof.AuthBase == "" {
		prof.AuthBase = defaultAuthBase(prof.APIBase)
	}
	return prof, true, nil
}

// SaveProfile atomically upserts an OAuth profile under the cross-process credentials lock.
func SaveProfile(credPath string, prof Profile) error {
	if strings.TrimSpace(credPath) == "" {
		var err error
		credPath, err = DefaultPath()
		if err != nil {
			return err
		}
	}
	prof.APIBase = NormalizeAPIBase(prof.APIBase)
	if strings.TrimSpace(prof.AuthBase) == "" {
		prof.AuthBase = defaultAuthBase(prof.APIBase)
	} else {
		prof.AuthBase = strings.TrimRight(strings.TrimSpace(prof.AuthBase), "/")
	}
	if strings.TrimSpace(prof.ClientID) == "" {
		prof.ClientID = "23step-cli"
	}
	prof.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return withFileLock(credPath, func() error {
		f, err := readFileUnlocked(credPath)
		if err != nil {
			// If existing file is corrupt, start clean rather than blocking login.
			f = File{Version: 1, Profiles: map[string]Profile{}}
		}
		f.Profiles[prof.APIBase] = prof
		return writeFileAtomicUnlocked(credPath, f)
	})
}

// DeleteProfile removes the stored OAuth profile for apiBase and returns the deleted entry.
func DeleteProfile(credPath, apiBase string) (Profile, bool, error) {
	if strings.TrimSpace(credPath) == "" {
		var err error
		credPath, err = DefaultPath()
		if err != nil {
			return Profile{}, false, err
		}
	}
	key := NormalizeAPIBase(apiBase)
	var removed Profile
	var found bool
	err := withFileLock(credPath, func() error {
		f, err := readFileUnlocked(credPath)
		if err != nil {
			return err
		}
		removed, found = f.Profiles[key]
		if !found {
			return nil
		}
		delete(f.Profiles, key)
		return writeFileAtomicUnlocked(credPath, f)
	})
	return removed, found, err
}

// OAuthSource is a cross-process-safe TokenSource backed by credentials.json and POST /oauth/token.
type OAuthSource struct {
	CredPath   string
	APIBase    string
	HTTPClient *http.Client
	Now        func() time.Time
}

// NewOAuthSource creates an auto-refreshing OAuth TokenSource for apiBase.
func NewOAuthSource(credPath, apiBase string, httpClient *http.Client) *OAuthSource {
	return &OAuthSource{
		CredPath:   credPath,
		APIBase:    NormalizeAPIBase(apiBase),
		HTTPClient: httpClient,
	}
}

func (s *OAuthSource) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *OAuthSource) httpClient() *http.Client {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func profileTokenFresh(prof Profile, now time.Time, leeway time.Duration) bool {
	if strings.TrimSpace(prof.AccessToken) == "" {
		return false
	}
	if strings.TrimSpace(prof.ExpiresAt) == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, prof.ExpiresAt)
	if err != nil {
		return false
	}
	return now.Add(leeway).Before(exp)
}

// Token returns a fresh access token, refreshing under the cross-process lock when expiring soon.
func (s *OAuthSource) Token(ctx context.Context) (string, error) {
	prof, ok, err := LoadProfile(s.CredPath, s.APIBase)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrNotAuthenticated
	}
	if profileTokenFresh(prof, s.now(), RefreshLeeway) {
		return prof.AccessToken, nil
	}
	return s.refreshLocked(ctx, "")
}

// ForceRefresh rotates the refresh token after an HTTP 401, deduplicating across processes/goroutines.
func (s *OAuthSource) ForceRefresh(ctx context.Context, failedToken string) (string, error) {
	return s.refreshLocked(ctx, strings.TrimSpace(failedToken))
}

func (s *OAuthSource) refreshLocked(ctx context.Context, failedToken string) (string, error) {
	credPath := s.CredPath
	if strings.TrimSpace(credPath) == "" {
		var err error
		credPath, err = DefaultPath()
		if err != nil {
			return "", err
		}
	}
	var freshAccess string
	err := withFileLock(credPath, func() error {
		f, err := readFileUnlocked(credPath)
		if err != nil {
			return err
		}
		prof, ok := f.Profiles[s.APIBase]
		if !ok {
			return ErrNotAuthenticated
		}
		now := s.now()
		// Double-checked locking: another goroutine or process may have already rotated the token!
		if failedToken != "" {
			if prof.AccessToken != "" && prof.AccessToken != failedToken && profileTokenFresh(prof, now, 30*time.Second) {
				freshAccess = prof.AccessToken
				return nil
			}
		} else if profileTokenFresh(prof, now, RefreshLeeway) {
			freshAccess = prof.AccessToken
			return nil
		}
		if strings.TrimSpace(prof.RefreshToken) == "" {
			return fmt.Errorf("%w: no refresh_token stored; run `23step login`", ErrSessionExpired)
		}
		authBase := strings.TrimRight(strings.TrimSpace(prof.AuthBase), "/")
		if authBase == "" {
			authBase = defaultAuthBase(s.APIBase)
		}
		clientID := strings.TrimSpace(prof.ClientID)
		if clientID == "" {
			clientID = "23step-cli"
		}
		body, err := json.Marshal(map[string]string{
			"grant_type":    "refresh_token",
			"refresh_token": prof.RefreshToken,
			"client_id":     clientID,
			"resource":      s.APIBase,
		})
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, authBase+"/oauth/token", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := s.httpClient().Do(req)
		if err != nil {
			return fmt.Errorf("refresh oauth token: %w", err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			var errBody struct {
				Error            string `json:"error"`
				ErrorDescription string `json:"error_description"`
			}
			_ = json.Unmarshal(raw, &errBody)
			if errBody.Error == "invalid_grant" || resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
				desc := errBody.ErrorDescription
				if desc == "" {
					desc = strings.TrimSpace(string(raw))
				}
				return fmt.Errorf("%w (%s); run `23step login`", ErrSessionExpired, desc)
			}
			return fmt.Errorf("refresh oauth token failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var tokResp struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int    `json:"expires_in"`
			Scope        string `json:"scope"`
			Email        string `json:"email"`
			OrgID        string `json:"org_id"`
			OrgName      string `json:"org_name"`
			SessionID    string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &tokResp); err != nil {
			return fmt.Errorf("decode oauth refresh response: %w", err)
		}
		if strings.TrimSpace(tokResp.AccessToken) == "" {
			return errors.New("oauth refresh response missing access_token")
		}
		ttl := time.Duration(tokResp.ExpiresIn) * time.Second
		if ttl <= 0 {
			ttl = time.Hour
		}
		prof.APIBase = s.APIBase
		prof.AuthBase = authBase
		prof.ClientID = clientID
		prof.AccessToken = strings.TrimSpace(tokResp.AccessToken)
		if strings.TrimSpace(tokResp.RefreshToken) != "" {
			prof.RefreshToken = strings.TrimSpace(tokResp.RefreshToken)
		}
		prof.ExpiresAt = now.Add(ttl).Format(time.RFC3339)
		if strings.TrimSpace(tokResp.Scope) != "" {
			prof.Scopes = strings.Fields(tokResp.Scope)
		}
		if strings.TrimSpace(tokResp.Email) != "" {
			prof.Email = strings.TrimSpace(tokResp.Email)
		}
		if strings.TrimSpace(tokResp.OrgID) != "" {
			prof.OrgID = strings.TrimSpace(tokResp.OrgID)
		}
		if strings.TrimSpace(tokResp.OrgName) != "" {
			prof.OrgName = strings.TrimSpace(tokResp.OrgName)
		}
		if strings.TrimSpace(tokResp.SessionID) != "" {
			prof.SessionID = strings.TrimSpace(tokResp.SessionID)
		}
		prof.UpdatedAt = now.Format(time.RFC3339)
		f.Profiles[s.APIBase] = prof
		if err := writeFileAtomicUnlocked(credPath, f); err != nil {
			return err
		}
		freshAccess = prof.AccessToken
		return nil
	})
	return freshAccess, err
}

// NoAuthSource yields an empty bearer token without error for keyless loopback
// `23step serve` instances verified by isLocalServerReachable.
type NoAuthSource struct{}

func (NoAuthSource) Token(_ context.Context) (string, error) {
	return "", nil
}

func (NoAuthSource) ForceRefresh(_ context.Context, _ string) (string, error) {
	return "", ErrNotRefreshable
}

// StaticSource wraps an immutable bearer token (API key or env token).
type StaticSource struct {
	Bearer string
}

func (s StaticSource) Token(_ context.Context) (string, error) {
	if strings.TrimSpace(s.Bearer) == "" {
		return "", ErrNotAuthenticated
	}
	return strings.TrimSpace(s.Bearer), nil
}

func (s StaticSource) ForceRefresh(_ context.Context, _ string) (string, error) {
	return "", ErrNotRefreshable
}

// ResolvedAuth describes the chosen credential source for an API endpoint.
type ResolvedAuth struct {
	Source  TokenSource
	Kind    string // "oauth" or "api_key"
	Origin  string // human-readable path or env name
	Profile *Profile
}

// Resolve resolves credentials for apiBase in order:
//  1. explicitTokenFile (--token-file)
//  2. STEP23_TOKEN / STEP23_OTEL_KEY env vars
//  3. STEP23_OTEL_KEY_FILE env var
//  4. OAuth 2.1 session in credentials.json matching apiBase (Option 2 primary)
//  5. Static fallback key files (~/.config/23step-dev-key, ~/.config/23step-otel-key, ~/.config/23step/token)
func Resolve(explicitTokenFile, apiBase string) (ResolvedAuth, error) {
	if strings.TrimSpace(explicitTokenFile) != "" {
		tok, err := tokenfile.Load(expandTilde(strings.TrimSpace(explicitTokenFile)))
		if err != nil {
			return ResolvedAuth{}, err
		}
		return ResolvedAuth{
			Source: StaticSource{Bearer: tok},
			Kind:   "api_key",
			Origin: expandTilde(strings.TrimSpace(explicitTokenFile)),
		}, nil
	}
	if tok := strings.TrimSpace(os.Getenv("STEP23_TOKEN")); tok != "" {
		if len(tok) < 16 {
			return ResolvedAuth{}, errors.New("STEP23_TOKEN must be at least 16 characters")
		}
		return ResolvedAuth{Source: StaticSource{Bearer: tok}, Kind: "api_key", Origin: "env:STEP23_TOKEN"}, nil
	}
	if tok := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY")); tok != "" {
		if len(tok) < 16 {
			return ResolvedAuth{}, errors.New("STEP23_OTEL_KEY must be at least 16 characters")
		}
		return ResolvedAuth{Source: StaticSource{Bearer: tok}, Kind: "api_key", Origin: "env:STEP23_OTEL_KEY"}, nil
	}
	if kf := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY_FILE")); kf != "" {
		expanded := expandTilde(kf)
		if raw, err := os.ReadFile(expanded); err == nil {
			if tok := strings.TrimSpace(string(raw)); len(tok) >= 16 {
				return ResolvedAuth{Source: StaticSource{Bearer: tok}, Kind: "api_key", Origin: expanded}, nil
			}
		}
	}

	// Primary path (Option 2): OAuth 2.1 credentials.json for this API base.
	normAPI := NormalizeAPIBase(apiBase)
	if credPath, err := DefaultPath(); err == nil {
		if prof, ok, lerr := LoadProfile(credPath, normAPI); lerr == nil && ok {
			pCopy := prof
			return ResolvedAuth{
				Source:  NewOAuthSource(credPath, normAPI, nil),
				Kind:    "oauth",
				Origin:  credPath,
				Profile: &pCopy,
			}, nil
		}
	}

	// Optional fallback: default static key files on disk (scoped to *.23step.com hosts
	// so prod keys are never accidentally sent to arbitrary third-party or local test URLs).
	home, _ := os.UserHomeDir()
	var cands []string
	if home != "" && isDefaultKeyHost(normAPI) {
		if strings.Contains(strings.ToLower(normAPI), "dev.23step.com") {
			cands = append(cands,
				filepath.Join(home, ".config", "23step-dev-key"),
				filepath.Join(home, ".config", "23step", "otel-key-dev"),
			)
		}
		cands = append(cands,
			filepath.Join(home, ".config", "23step-otel-key"),
			filepath.Join(home, ".config", "23step", "otel-key"),
			filepath.Join(home, ".config", "23step", "token"),
		)
	}
	for _, p := range cands {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if tok := strings.TrimSpace(string(raw)); len(tok) >= 16 {
			return ResolvedAuth{Source: StaticSource{Bearer: tok}, Kind: "api_key", Origin: p}, nil
		}
	}
	if isLocalServerReachable(normAPI) {
		return ResolvedAuth{
			Source: NoAuthSource{},
			Kind:   "local",
			Origin: normAPI,
		}, nil
	}
	return ResolvedAuth{}, ErrNotAuthenticated
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isLocalServerReachable(rawURL string) bool {
	if !isLoopbackURL(rawURL) {
		return false
	}
	cl := &http.Client{Timeout: 350 * time.Millisecond}
	resp, err := cl.Get(strings.TrimRight(rawURL, "/") + "/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		OK   bool   `json:"ok"`
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil {
		return false
	}
	return body.OK && body.Mode == "local"
}

func isDefaultKeyHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "23step.com" || strings.HasSuffix(host, ".23step.com")
}
