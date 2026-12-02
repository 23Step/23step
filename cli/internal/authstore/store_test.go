package authstore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOAuthSourceConcurrentRefreshSingleFlight(t *testing.T) {
	var refreshCalls atomic.Int32
	var activeRefresh atomic.Value
	activeRefresh.Store("stor_initial_refresh_token_123456")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			GrantType    string `json:"grant_type"`
			RefreshToken string `json:"refresh_token"`
			ClientID     string `json:"client_id"`
			Resource     string `json:"resource"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if body.GrantType != "refresh_token" {
			http.Error(w, "bad grant", http.StatusBadRequest)
			return
		}
		// Simulate strict OAuth 2.1 rotation reuse rejection.
		if body.RefreshToken != activeRefresh.Load().(string) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "invalid_grant",
				"error_description": "refresh token reuse detected",
			})
			return
		}
		n := refreshCalls.Add(1)
		time.Sleep(30 * time.Millisecond)
		nextRefresh := "stor_rotated_refresh_token_999999"
		activeRefresh.Store(nextRefresh)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "sto_fresh_access_token_000001",
			"refresh_token": nextRefresh,
			"expires_in":    3600,
			"scope":         "runs:write runs:read",
			"email":         "alice@acme.com",
			"org_id":        "org_1",
			"org_name":      "Acme",
			"session_id":    "oaf_1",
		})
		_ = n
	}))
	defer ts.Close()

	credPath := filepath.Join(t.TempDir(), "23step", "credentials.json")
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if err := SaveProfile(credPath, Profile{
		APIBase:      ts.URL,
		AuthBase:     ts.URL,
		ClientID:     "23step-cli",
		AccessToken:  "sto_expiring_access_token_000",
		RefreshToken: "stor_initial_refresh_token_123456",
		ExpiresAt:    now.Add(30 * time.Second).Format(time.RFC3339), // inside 2m refresh leeway
		Scopes:       []string{"runs:write", "runs:read"},
		Email:        "alice@acme.com",
	}); err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}

	fi, err := os.Stat(credPath)
	if err != nil {
		t.Fatalf("stat credentials: %v", err)
	}
	if runtime.GOOS != "windows" {
		if mode := fi.Mode().Perm(); mode != 0o600 {
			t.Fatalf("credentials mode = %o, want 0600", mode)
		}
	}

	// Launch 12 concurrent Token() calls -> must serialize via lock and call /oauth/token exactly once!
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	toks := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src := NewOAuthSource(credPath, ts.URL, ts.Client())
			src.Now = func() time.Time { return now }
			tok, err := src.Token(context.Background())
			if err != nil {
				errs <- err
				return
			}
			toks <- tok
		}()
	}
	wg.Wait()
	close(errs)
	close(toks)
	for err := range errs {
		t.Fatalf("concurrent Token() error: %v", err)
	}
	for tok := range toks {
		if tok != "sto_fresh_access_token_000001" {
			t.Fatalf("unexpected token %q", tok)
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("/oauth/token refresh calls = %d, want 1", got)
	}

	// Verify ForceRefresh with the stale token sees the already-rotated fresh token without re-calling /oauth/token.
	src := NewOAuthSource(credPath, ts.URL, ts.Client())
	src.Now = func() time.Time { return now }
	tok, err := src.ForceRefresh(context.Background(), "sto_expiring_access_token_000")
	if err != nil {
		t.Fatalf("ForceRefresh deduplicated: %v", err)
	}
	if tok != "sto_fresh_access_token_000001" {
		t.Fatalf("ForceRefresh got %q, want fresh token", tok)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("ForceRefresh unexpectedly hit /oauth/token again: %d", got)
	}
}

func TestResolvePrecedenceOAuthPrimaryWithAPIKeyFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("STEP23_TOKEN", "")
	t.Setenv("STEP23_OTEL_KEY", "")
	t.Setenv("STEP23_OTEL_KEY_FILE", "")
	credPath := filepath.Join(home, ".config", "23step", "credentials.json")
	t.Setenv("STEP23_CREDENTIALS_FILE", credPath)

	const apiURL = "https://api.23step.com"

	// 1. No credentials -> ErrNotAuthenticated.
	if _, err := Resolve("", apiURL); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("Resolve empty = %v, want ErrNotAuthenticated", err)
	}

	// 2. Fallback static key file works when no OAuth credentials exist.
	cfgDir := filepath.Join(home, ".config")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(cfgDir, "23step-otel-key")
	if err := os.WriteFile(keyPath, []byte("st_fallback_static_key_1234567890\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Resolve("", apiURL)
	if err != nil || res.Kind != "api_key" {
		t.Fatalf("Resolve fallback static = (%+v, %v), want api_key", res, err)
	}

	// 3. Once OAuth credentials exist for apiURL, OAuth takes precedence over the default static key file.
	if err := SaveProfile(credPath, Profile{
		APIBase:      apiURL,
		AuthBase:     "https://app.23step.com",
		ClientID:     "23step-cli",
		AccessToken:  "sto_oauth_primary_token_1234567890",
		RefreshToken: "stor_oauth_refresh_token_1234567890",
		ExpiresAt:    time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	res, err = Resolve("", apiURL)
	if err != nil || res.Kind != "oauth" {
		t.Fatalf("Resolve with OAuth profile = (%+v, %v), want oauth", res, err)
	}

	// 4. Explicit STEP23_TOKEN env var overrides OAuth (for CI / scripts).
	t.Setenv("STEP23_TOKEN", "st_explicit_ci_env_key_1234567890")
	res, err = Resolve("", apiURL)
	if err != nil || res.Kind != "api_key" || res.Origin != "env:STEP23_TOKEN" {
		t.Fatalf("Resolve with STEP23_TOKEN = (%+v, %v), want env:STEP23_TOKEN", res, err)
	}
}
