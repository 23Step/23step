package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunBrowserLoginWritesKeyFile0600(t *testing.T) {
	var seenChallenge string
	var seenRedirect string
	const wantKey = "st_test_browser_login_0123456789abcdef0123456789"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != cliOAuthClientID || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		seenChallenge = q.Get("code_challenge")
		seenRedirect = q.Get("redirect_uri")
		cb, err := url.Parse(seenRedirect)
		if err != nil {
			http.Error(w, "bad redirect", http.StatusBadRequest)
			return
		}
		cq := cb.Query()
		cq.Set("code", "stoc_test_code_123")
		cq.Set("state", q.Get("state"))
		cb.RawQuery = cq.Encode()
		http.Redirect(w, r, cb.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /oauth/cli-key", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Code         string `json:"code"`
			RedirectURI  string `json:"redirect_uri"`
			ClientID     string `json:"client_id"`
			CodeVerifier string `json:"code_verifier"`
			KeyName      string `json:"key_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if body.Code != "stoc_test_code_123" || body.RedirectURI != seenRedirect || pkceChallengeS256(body.CodeVerifier) != seenChallenge {
			http.Error(w, "pkce/code mismatch", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(cliKeyExchangeResult{
			APIKey:  wantKey,
			KeyID:   "key_test1",
			KeyName: body.KeyName,
			OrgID:   "org_test1",
			OrgName: "Test Org",
			Email:   "dev@example.com",
			Scopes:  []string{"runs:write"},
		})
	})
	mux.HandleFunc("POST /v1/traces", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	keyFile := filepath.Join(t.TempDir(), "nested", "23step-otel-key")
	var stderr bytes.Buffer

	res, err := runBrowserLogin(context.Background(), browserLoginOptions{
		APIBase:  ts.URL,
		AuthBase: ts.URL,
		Scopes:   "runs:write",
		KeyName:  "23step-cli (unit-test)",
		KeyFile:  keyFile,
		Timeout:  10 * time.Second,
		Stderr:   &stderr,
		OpenFunc: func(authURL string) error {
			go func() {
				resp, err := http.Get(authURL)
				if err == nil {
					resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("runBrowserLogin: %v", err)
	}
	if res.Email != "dev@example.com" || res.OrgName != "Test Org" || res.APIKey != wantKey {
		t.Fatalf("unexpected login result: %+v", res)
	}
	if strings.Contains(stderr.String(), wantKey) {
		t.Fatalf("stderr leaked raw secret")
	}

	raw, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	if strings.TrimSpace(string(raw)) != wantKey {
		t.Fatalf("key file contents = %q, want %q", strings.TrimSpace(string(raw)), wantKey)
	}
	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("key file mode = %o, want 0600", mode)
	}

	code, err := verifyTelemetryKey(context.Background(), ts.Client(), ts.URL, wantKey)
	if err != nil || code != http.StatusOK {
		t.Fatalf("verifyTelemetryKey = (%d, %v), want (200, nil)", code, err)
	}
}

func TestResolveLoginEndpoints(t *testing.T) {
	api, auth := resolveLoginEndpoints("", "", false)
	if api != defaultProdAPIURL || auth != defaultProdAuthURL {
		t.Fatalf("prod default = (%q, %q), want (%q, %q)", api, auth, defaultProdAPIURL, defaultProdAuthURL)
	}
	api, auth = resolveLoginEndpoints("", "", true)
	if api != defaultDevURL || auth != defaultDevURL {
		t.Fatalf("dev default = (%q, %q), want (%q, %q)", api, auth, defaultDevURL, defaultDevURL)
	}
	api, auth = resolveLoginEndpoints("https://staging.23step.com/", "", false)
	if api != "https://staging.23step.com" || auth != "https://staging.23step.com" {
		t.Fatalf("staging = (%q, %q)", api, auth)
	}
}
