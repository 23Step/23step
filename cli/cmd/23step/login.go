package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/23Step/23step/cli/internal/authstore"
)

const (
	defaultProdAPIURL  = "https://api.23step.com"
	defaultProdAuthURL = "https://app.23step.com"
	defaultDevURL      = "https://dev.23step.com"
	cliOAuthClientID   = "23step-cli"
)

type cliKeyExchangeResult struct {
	APIKey  string   `json:"api_key"`
	KeyID   string   `json:"key_id"`
	KeyName string   `json:"key_name"`
	OrgID   string   `json:"org_id"`
	OrgName string   `json:"org_name"`
	Email   string   `json:"email"`
	Scopes  []string `json:"scopes"`
}

type cliOAuthLoginResult struct {
	AccessToken     string   `json:"-"`
	RefreshToken    string   `json:"-"`
	ExpiresAt       string   `json:"expires_at"`
	SessionID       string   `json:"session_id"`
	Label           string   `json:"label"`
	OrgID           string   `json:"org_id"`
	OrgName         string   `json:"org_name"`
	Email           string   `json:"email"`
	Scopes          []string `json:"scopes"`
	CredentialsFile string   `json:"credentials_file"`
}

func resolveLoginEndpoints(apiFlag, authFlag string, dev bool) (apiBase, authBase string) {
	api := strings.TrimRight(strings.TrimSpace(apiFlag), "/")
	auth := strings.TrimRight(strings.TrimSpace(authFlag), "/")
	if dev {
		if api == "" {
			api = defaultDevURL
		}
		if auth == "" {
			auth = api
		}
		return api, auth
	}
	if api == "" {
		api = strings.TrimRight(strings.TrimSpace(os.Getenv("STEP23_API")), "/")
	}
	if api == "" {
		api = strings.TrimRight(strings.TrimSpace(os.Getenv("STEP23_OTEL_ENDPOINT")), "/")
	}
	if api == "" {
		api = defaultProdAPIURL
	}
	if auth == "" {
		lower := strings.ToLower(api)
		switch {
		case lower == defaultProdAPIURL || lower == defaultProdAuthURL:
			api = defaultProdAPIURL
			auth = defaultProdAuthURL
		default:
			auth = api
		}
	}
	return api, auth
}

func defaultLoginKeyFile(apiBase string, dev bool) (string, error) {
	if explicit := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY_FILE")); explicit != "" {
		return expandTilde(explicit), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("could not determine home directory")
	}
	if dev || strings.Contains(strings.ToLower(apiBase), "dev.23step.com") {
		return filepath.Join(home, ".config", "23step-dev-key"), nil
	}
	return filepath.Join(home, ".config", "23step-otel-key"), nil
}

func expandTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func defaultLoginKeyName() string {
	host, _ := os.Hostname()
	host = strings.TrimSpace(host)
	if host == "" {
		return cliOAuthClientID
	}
	name := fmt.Sprintf("%s (%s)", cliOAuthClientID, host)
	if len(name) > 64 {
		name = strings.TrimSpace(name[:64])
	}
	return name
}

func randomURLSafe(byteLen int) (string, error) {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func writeKeyFileAtomic(path, key string) error {
	path = expandTilde(strings.TrimSpace(path))
	if path == "" {
		return errors.New("key file path is empty")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".23step-key-*.tmp")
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
	if _, err := io.WriteString(tmp, strings.TrimSpace(key)+"\n"); err != nil {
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

func openBrowserURL(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}

type authVerifyResult struct {
	OK              bool     `json:"authenticated"`
	HTTPStatus      int      `json:"http_status"`
	Email           string   `json:"email,omitempty"`
	OrgID           string   `json:"org_id,omitempty"`
	OrgName         string   `json:"org_name,omitempty"`
	AuthKind        string   `json:"auth_kind,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
	APIKeysDisabled bool     `json:"api_keys_disabled,omitempty"`
	ErrorMessage    string   `json:"error_message,omitempty"`
}

func verifyTelemetryKey(ctx context.Context, client *http.Client, apiBase, token string) (int, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		strings.TrimRight(apiBase, "/")+"/v1/traces",
		strings.NewReader(`{"resourceSpans":[]}`),
	)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

func verifyAuthStatus(ctx context.Context, client *http.Client, apiBase, token string) (authVerifyResult, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiBase, "/")+"/auth/me", nil)
	if err != nil {
		return authVerifyResult{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	resp, err := client.Do(req)
	if err != nil {
		return authVerifyResult{}, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		var body struct {
			Email           string   `json:"email"`
			Auth            string   `json:"auth"`
			OrgID           string   `json:"org_id"`
			OrgName         string   `json:"org_name"`
			Scopes          []string `json:"scopes"`
			APIKeysDisabled bool     `json:"api_keys_disabled"`
		}
		_ = json.Unmarshal(raw, &body)
		return authVerifyResult{
			OK:              true,
			HTTPStatus:      resp.StatusCode,
			Email:           body.Email,
			OrgID:           body.OrgID,
			OrgName:         body.OrgName,
			AuthKind:        body.Auth,
			Scopes:          body.Scopes,
			APIKeysDisabled: body.APIKeysDisabled,
		}, nil
	}

	if resp.StatusCode == http.StatusForbidden {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errBody)
		return authVerifyResult{
			OK:           false,
			HTTPStatus:   resp.StatusCode,
			ErrorMessage: strings.TrimSpace(errBody.Error),
		}, nil
	}

	// Fallback for older servers where /auth/me required ui scope: verify /v1/traces directly.
	code, err := verifyTelemetryKey(ctx, client, apiBase, token)
	if err != nil {
		return authVerifyResult{}, err
	}
	return authVerifyResult{
		OK:         code == http.StatusOK,
		HTTPStatus: code,
	}, nil
}

type browserLoginOptions struct {
	APIBase         string
	AuthBase        string
	ClientID        string
	Scopes          string
	KeyName         string
	KeyFile         string
	CredentialsFile string
	CLIMode         string // "" (default OAuth 2.1 tokens) or "api_key"
	Timeout         time.Duration
	OpenFunc        func(string) error
	HTTPClient      *http.Client
	Stderr          io.Writer
}

type loopbackAuthOutcome struct {
	code        string
	verifier    string
	redirectURI string
}

func runLoopbackAuthorize(ctx context.Context, opt browserLoginOptions, successMsg string) (loopbackAuthOutcome, error) {
	verifier, err := randomURLSafe(48)
	if err != nil {
		return loopbackAuthOutcome{}, fmt.Errorf("generate PKCE verifier: %w", err)
	}
	state, err := randomURLSafe(24)
	if err != nil {
		return loopbackAuthOutcome{}, fmt.Errorf("generate OAuth state: %w", err)
	}
	challenge := pkceChallengeS256(verifier)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return loopbackAuthOutcome{}, fmt.Errorf("listen loopback callback: %w", err)
	}
	defer ln.Close()

	addr := ln.Addr().(*net.TCPAddr)
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", addr.Port)

	type cbResult struct {
		code string
		err  error
	}
	cbCh := make(chan cbResult, 1)

	cbMux := http.NewServeMux()
	cbMux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if errCode := strings.TrimSpace(q.Get("error")); errCode != "" {
			desc := strings.TrimSpace(q.Get("error_description"))
			msg := errCode
			if desc != "" {
				msg += ": " + desc
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>23step login cancelled</title></head><body style="font-family:system-ui,-apple-system,sans-serif;max-width:480px;margin:clamp(24px,8vw,48px) auto;padding:0 16px;box-sizing:border-box;line-height:1.5;overflow-wrap:anywhere"><h2>23step login cancelled</h2><p>%s</p><p>You can close this tab.</p></body></html>`, html.EscapeString(msg))
			select {
			case cbCh <- cbResult{err: errors.New(msg)}:
			default:
			}
			return
		}
		gotState := strings.TrimSpace(q.Get("state"))
		gotCode := strings.TrimSpace(q.Get("code"))
		if gotState != state || gotCode == "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Invalid login callback</title></head><body style="font-family:system-ui,-apple-system,sans-serif;max-width:480px;margin:clamp(24px,8vw,48px) auto;padding:0 16px;box-sizing:border-box;line-height:1.5;overflow-wrap:anywhere"><h2>Invalid login callback</h2><p>State mismatch or missing authorization code. Please retry <code>23step login</code>.</p></body></html>`)
			select {
			case cbCh <- cbResult{err: errors.New("OAuth callback state mismatch or missing code")}:
			default:
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Signed in to 23step</title></head><body style="font-family:system-ui,-apple-system,sans-serif;max-width:480px;margin:clamp(24px,8vw,48px) auto;padding:0 16px;box-sizing:border-box;line-height:1.5;overflow-wrap:anywhere"><h2>Signed in to 23step</h2><p>%s You can close this tab and return to your terminal.</p></body></html>`, html.EscapeString(successMsg))
		select {
		case cbCh <- cbResult{code: gotCode}:
		default:
		}
	})

	srv := &http.Server{Handler: cbMux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {opt.ClientID},
		"redirect_uri":          {redirectURI},
		"scope":                 {strings.TrimSpace(opt.Scopes)},
		"resource":              {strings.TrimRight(opt.APIBase, "/")},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	if strings.TrimSpace(opt.KeyName) != "" {
		params.Set("label", strings.TrimSpace(opt.KeyName))
	}
	if strings.TrimSpace(opt.CLIMode) != "" {
		params.Set("cli_mode", strings.TrimSpace(opt.CLIMode))
	}
	authURL := strings.TrimRight(opt.AuthBase, "/") + "/oauth/authorize?" + params.Encode()

	fmt.Fprintf(opt.Stderr, "Open this URL to sign in to 23step:\n  %s\n", authURL)
	if opt.OpenFunc != nil {
		if err := opt.OpenFunc(authURL); err != nil {
			fmt.Fprintf(opt.Stderr, "Could not launch browser automatically (%v); open the URL above manually.\n", err)
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()

	select {
	case res := <-cbCh:
		if res.err != nil {
			return loopbackAuthOutcome{}, res.err
		}
		return loopbackAuthOutcome{
			code:        res.code,
			verifier:    verifier,
			redirectURI: redirectURI,
		}, nil
	case <-waitCtx.Done():
		return loopbackAuthOutcome{}, fmt.Errorf("timed out waiting for browser login: %w", waitCtx.Err())
	}
}

// runBrowserOAuthLogin executes Option 2: OAuth 2.1 PKCE loopback login exchanging
// the authorization code at POST /oauth/token for short-lived access + rotating refresh tokens.
func runBrowserOAuthLogin(ctx context.Context, opt browserLoginOptions) (cliOAuthLoginResult, error) {
	if opt.ClientID == "" {
		opt.ClientID = cliOAuthClientID
	}
	if strings.TrimSpace(opt.Scopes) == "" {
		opt.Scopes = "runs:write runs:read"
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 3 * time.Minute
	}
	if opt.HTTPClient == nil {
		opt.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	if opt.Stderr == nil {
		opt.Stderr = os.Stderr
	}
	opt.CLIMode = ""

	auth, err := runLoopbackAuthorize(ctx, opt, "Your OAuth 2.1 session is being saved locally.")
	if err != nil {
		return cliOAuthLoginResult{}, err
	}

	reqBody, err := json.Marshal(map[string]string{
		"grant_type":    "authorization_code",
		"code":          auth.code,
		"redirect_uri":  auth.redirectURI,
		"client_id":     opt.ClientID,
		"code_verifier": auth.verifier,
		"resource":      strings.TrimRight(opt.APIBase, "/"),
		"label":         strings.TrimSpace(opt.KeyName),
	})
	if err != nil {
		return cliOAuthLoginResult{}, err
	}
	exchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	exchReq, err := http.NewRequestWithContext(
		exchCtx,
		http.MethodPost,
		strings.TrimRight(opt.AuthBase, "/")+"/oauth/token",
		bytes.NewReader(reqBody),
	)
	if err != nil {
		return cliOAuthLoginResult{}, err
	}
	exchReq.Header.Set("Content-Type", "application/json")
	exchReq.Header.Set("Accept", "application/json")
	exchResp, err := opt.HTTPClient.Do(exchReq)
	if err != nil {
		return cliOAuthLoginResult{}, fmt.Errorf("exchange authorization code: %w", err)
	}
	defer exchResp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(exchResp.Body, 64<<10))
	if err != nil {
		return cliOAuthLoginResult{}, err
	}
	if exchResp.StatusCode != http.StatusOK {
		var errBody struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(rawResp, &errBody)
		if errBody.ErrorDescription != "" {
			return cliOAuthLoginResult{}, fmt.Errorf("login exchange failed (%d %s): %s", exchResp.StatusCode, errBody.Error, errBody.ErrorDescription)
		}
		return cliOAuthLoginResult{}, fmt.Errorf("login exchange failed (%d): %s", exchResp.StatusCode, strings.TrimSpace(string(rawResp)))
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
	if err := json.Unmarshal(rawResp, &tokResp); err != nil {
		return cliOAuthLoginResult{}, fmt.Errorf("decode token response: %w", err)
	}
	if strings.TrimSpace(tokResp.AccessToken) == "" {
		return cliOAuthLoginResult{}, errors.New("server did not return an access_token")
	}
	ttl := time.Duration(tokResp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	expiresAt := time.Now().UTC().Add(ttl).Format(time.RFC3339)
	scopes := strings.Fields(tokResp.Scope)
	if len(scopes) == 0 {
		scopes = strings.Fields(opt.Scopes)
	}
	credPath := strings.TrimSpace(opt.CredentialsFile)
	if credPath == "" {
		credPath, err = authstore.DefaultPath()
		if err != nil {
			return cliOAuthLoginResult{}, err
		}
	} else {
		credPath = expandTilde(credPath)
	}
	prof := authstore.Profile{
		APIBase:      authstore.NormalizeAPIBase(opt.APIBase),
		AuthBase:     strings.TrimRight(opt.AuthBase, "/"),
		ClientID:     opt.ClientID,
		AccessToken:  strings.TrimSpace(tokResp.AccessToken),
		RefreshToken: strings.TrimSpace(tokResp.RefreshToken),
		ExpiresAt:    expiresAt,
		Scopes:       scopes,
		Email:        strings.TrimSpace(tokResp.Email),
		OrgID:        strings.TrimSpace(tokResp.OrgID),
		OrgName:      strings.TrimSpace(tokResp.OrgName),
		SessionID:    strings.TrimSpace(tokResp.SessionID),
		Label:        strings.TrimSpace(opt.KeyName),
	}
	if err := authstore.SaveProfile(credPath, prof); err != nil {
		return cliOAuthLoginResult{}, fmt.Errorf("write credentials %s: %w", credPath, err)
	}
	return cliOAuthLoginResult{
		AccessToken:     prof.AccessToken,
		RefreshToken:    prof.RefreshToken,
		ExpiresAt:       prof.ExpiresAt,
		SessionID:       prof.SessionID,
		Label:           prof.Label,
		OrgID:           prof.OrgID,
		OrgName:         prof.OrgName,
		Email:           prof.Email,
		Scopes:          prof.Scopes,
		CredentialsFile: credPath,
	}, nil
}

// runBrowserLogin executes the optional static API key flow (--api-key):
// exchanges the PKCE code at POST /oauth/cli-key for a durable st_ key.
func runBrowserLogin(ctx context.Context, opt browserLoginOptions) (cliKeyExchangeResult, error) {
	if opt.ClientID == "" {
		opt.ClientID = cliOAuthClientID
	}
	if strings.TrimSpace(opt.Scopes) == "" {
		opt.Scopes = "runs:write"
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 3 * time.Minute
	}
	if opt.HTTPClient == nil {
		opt.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	if opt.Stderr == nil {
		opt.Stderr = os.Stderr
	}
	opt.CLIMode = "api_key"

	auth, err := runLoopbackAuthorize(ctx, opt, "Your telemetry write key is being saved locally.")
	if err != nil {
		return cliKeyExchangeResult{}, err
	}

	reqBody, err := json.Marshal(map[string]string{
		"code":          auth.code,
		"redirect_uri":  auth.redirectURI,
		"client_id":     opt.ClientID,
		"code_verifier": auth.verifier,
		"resource":      strings.TrimRight(opt.APIBase, "/"),
		"key_name":      opt.KeyName,
	})
	if err != nil {
		return cliKeyExchangeResult{}, err
	}
	exchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	exchReq, err := http.NewRequestWithContext(
		exchCtx,
		http.MethodPost,
		strings.TrimRight(opt.AuthBase, "/")+"/oauth/cli-key",
		bytes.NewReader(reqBody),
	)
	if err != nil {
		return cliKeyExchangeResult{}, err
	}
	exchReq.Header.Set("Content-Type", "application/json")
	exchReq.Header.Set("Accept", "application/json")
	exchResp, err := opt.HTTPClient.Do(exchReq)
	if err != nil {
		return cliKeyExchangeResult{}, fmt.Errorf("exchange authorization code: %w", err)
	}
	defer exchResp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(exchResp.Body, 64<<10))
	if err != nil {
		return cliKeyExchangeResult{}, err
	}
	if exchResp.StatusCode != http.StatusOK {
		var errBody struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(rawResp, &errBody)
		if errBody.ErrorDescription != "" {
			return cliKeyExchangeResult{}, fmt.Errorf("login exchange failed (%d %s): %s", exchResp.StatusCode, errBody.Error, errBody.ErrorDescription)
		}
		return cliKeyExchangeResult{}, fmt.Errorf("login exchange failed (%d): %s", exchResp.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	var out cliKeyExchangeResult
	if err := json.Unmarshal(rawResp, &out); err != nil {
		return cliKeyExchangeResult{}, fmt.Errorf("decode login response: %w", err)
	}
	if strings.TrimSpace(out.APIKey) == "" {
		return cliKeyExchangeResult{}, errors.New("server did not return an api_key")
	}
	if opt.KeyFile != "" {
		if err := writeKeyFileAtomic(opt.KeyFile, out.APIKey); err != nil {
			return cliKeyExchangeResult{}, fmt.Errorf("write key file %s: %w", opt.KeyFile, err)
		}
	}
	return out, nil
}

func loginCmd(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	apiURL := fs.String("api", "", "23step API base URL (default https://api.23step.com)")
	authURL := fs.String("auth-url", "", "23step OAuth web base URL (default https://app.23step.com, or --api for dev/custom)")
	dev := fs.Bool("dev", false, "sign in against https://dev.23step.com")
	scopes := fs.String("scopes", "runs:write runs:read", "space-separated scopes to request")
	keyName := fs.String("name", defaultLoginKeyName(), "session label (or API key name with --api-key)")
	apiKeyMode := fs.Bool("api-key", false, "mint a static st_ API key instead of OAuth 2.1 auto-refreshing tokens (if allowed by org)")
	keyFile := fs.String("key-file", "", "where to save a static key with --api-key (default ~/.config/23step-otel-key, or ~/.config/23step-dev-key with --dev)")
	credFile := fs.String("credentials-file", "", "OAuth credentials file path (default ~/.config/23step/credentials.json)")
	noBrowser := fs.Bool("no-browser", false, "print the login URL instead of launching a browser automatically")
	timeout := fs.Duration("timeout", 3*time.Minute, "how long to wait for browser approval")
	checkStatus := fs.Bool("status", false, "verify whether credentials are configured and accepted by the API")
	asJSON := fs.Bool("json", false, "print result as JSON (never includes raw secrets)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	apiBase, authBase := resolveLoginEndpoints(*apiURL, *authURL, *dev)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if *checkStatus {
		return runAuthStatus(ctx, apiBase, *keyFile, *credFile, *asJSON)
	}

	var opener func(string) error
	if !*noBrowser {
		opener = openBrowserURL
	}

	if *apiKeyMode {
		targetFile := strings.TrimSpace(*keyFile)
		if targetFile == "" {
			var err error
			targetFile, err = defaultLoginKeyFile(apiBase, *dev)
			if err != nil {
				fmt.Fprintf(os.Stderr, "23step login: %v\n", err)
				return 1
			}
		} else {
			targetFile = expandTilde(targetFile)
		}
		res, err := runBrowserLogin(ctx, browserLoginOptions{
			APIBase:  apiBase,
			AuthBase: authBase,
			ClientID: cliOAuthClientID,
			Scopes:   *scopes,
			KeyName:  *keyName,
			KeyFile:  targetFile,
			Timeout:  *timeout,
			OpenFunc: opener,
			Stderr:   os.Stderr,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step login: %v\n", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
				"ok":        true,
				"auth_kind": "api_key",
				"email":     res.Email,
				"org_id":    res.OrgID,
				"org_name":  res.OrgName,
				"key_id":    res.KeyID,
				"key_name":  res.KeyName,
				"scopes":    res.Scopes,
				"key_file":  targetFile,
				"api":       apiBase,
			})
			return 0
		}
		fmt.Printf("Signed in as %s (%s) via static API key\n", res.Email, res.OrgName)
		fmt.Printf("Saved key %q (%s) to %s (mode 0600)\n", res.KeyName, strings.Join(res.Scopes, " "), targetFile)
		return 0
	}

	res, err := runBrowserOAuthLogin(ctx, browserLoginOptions{
		APIBase:         apiBase,
		AuthBase:        authBase,
		ClientID:        cliOAuthClientID,
		Scopes:          *scopes,
		KeyName:         *keyName,
		CredentialsFile: *credFile,
		Timeout:         *timeout,
		OpenFunc:        opener,
		Stderr:          os.Stderr,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step login: %v\n", err)
		return 1
	}

	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":               true,
			"auth_kind":        "oauth",
			"email":            res.Email,
			"org_id":           res.OrgID,
			"org_name":         res.OrgName,
			"session_id":       res.SessionID,
			"label":            res.Label,
			"scopes":           res.Scopes,
			"expires_at":       res.ExpiresAt,
			"credentials_file": res.CredentialsFile,
			"api":              apiBase,
		})
		return 0
	}
	who := res.Email
	if res.OrgName != "" {
		who = fmt.Sprintf("%s (%s)", res.Email, res.OrgName)
	}
	if who != "" {
		fmt.Printf("Signed in as %s via OAuth 2.1\n", who)
	} else {
		fmt.Println("Signed in via OAuth 2.1")
	}
	fmt.Printf("Saved auto-refreshing session (%s) to %s (mode 0600)\n", strings.Join(res.Scopes, " "), res.CredentialsFile)
	return 0
}

func runAuthStatus(ctx context.Context, apiBase, keyFile, credFile string, asJSON bool) int {
	if strings.TrimSpace(credFile) != "" {
		_ = os.Setenv("STEP23_CREDENTIALS_FILE", expandTilde(strings.TrimSpace(credFile)))
	}
	resolved, err := authstore.Resolve(keyFile, apiBase)
	if err != nil {
		if asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
				"authenticated": false,
				"api":           apiBase,
				"error":         err.Error(),
			})
		} else {
			fmt.Fprintf(os.Stderr, "not logged in for %s (%v)\n", apiBase, err)
		}
		return 1
	}
	tok, tokErr := resolved.Source.Token(ctx)
	if tokErr != nil {
		if asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
				"authenticated": false,
				"api":           apiBase,
				"auth_kind":     resolved.Kind,
				"source":        resolved.Origin,
				"error":         tokErr.Error(),
			})
		} else {
			fmt.Fprintf(os.Stderr, "23step login --status: %v\n", tokErr)
		}
		return 1
	}
	vr, verr := verifyAuthStatus(ctx, nil, apiBase, tok)
	if verr == nil && vr.HTTPStatus == http.StatusUnauthorized && resolved.Kind == "oauth" {
		if refreshed, rerr := resolved.Source.ForceRefresh(ctx, tok); rerr == nil && refreshed != "" {
			vr, verr = verifyAuthStatus(ctx, nil, apiBase, refreshed)
		}
	}
	if asJSON {
		out := map[string]any{
			"authenticated":     verr == nil && vr.OK,
			"api":               apiBase,
			"auth_kind":         resolved.Kind,
			"source":            resolved.Origin,
			"http_status":       vr.HTTPStatus,
			"email":             vr.Email,
			"org_id":            vr.OrgID,
			"org_name":          vr.OrgName,
			"scopes":            vr.Scopes,
			"api_keys_disabled": vr.APIKeysDisabled,
		}
		if resolved.Profile != nil && resolved.Profile.ExpiresAt != "" {
			out["expires_at"] = resolved.Profile.ExpiresAt
		}
		if verr != nil {
			out["error"] = verr.Error()
		} else if vr.ErrorMessage != "" {
			out["error"] = vr.ErrorMessage
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
	} else if verr != nil {
		fmt.Fprintf(os.Stderr, "23step login --status: %v\n", verr)
	} else if vr.OK {
		label := fmt.Sprintf("authenticated via %s (%s, source=%s)", resolved.Kind, apiBase, resolved.Origin)
		if vr.Email != "" {
			label = fmt.Sprintf("authenticated as %s (%s) via %s (%s, source=%s)", vr.Email, vr.OrgName, resolved.Kind, apiBase, resolved.Origin)
		}
		fmt.Println(label)
	} else if vr.ErrorMessage != "" {
		fmt.Fprintf(os.Stderr, "credentials rejected by %s (HTTP %d): %s\n", apiBase, vr.HTTPStatus, vr.ErrorMessage)
	} else {
		fmt.Fprintf(os.Stderr, "credentials rejected by %s (HTTP %d); run `23step login` to re-authenticate\n", apiBase, vr.HTTPStatus)
	}
	if verr == nil && vr.OK {
		return 0
	}
	return 1
}

func logoutCmd(args []string) int {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	apiURL := fs.String("api", "", "23step API base URL (default https://api.23step.com)")
	authURL := fs.String("auth-url", "", "23step OAuth web base URL (default https://app.23step.com, or --api for dev/custom)")
	dev := fs.Bool("dev", false, "log out of https://dev.23step.com")
	credFile := fs.String("credentials-file", "", "OAuth credentials file path (default ~/.config/23step/credentials.json)")
	asJSON := fs.Bool("json", false, "print result as JSON")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	apiBase, authBase := resolveLoginEndpoints(*apiURL, *authURL, *dev)
	removed, found, err := authstore.DeleteProfile(expandTilde(strings.TrimSpace(*credFile)), apiBase)
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step logout: %v\n", err)
		return 1
	}

	revoked := false
	if found {
		revokeBase := strings.TrimRight(removed.AuthBase, "/")
		if revokeBase == "" {
			revokeBase = authBase
		}
		tokToRevoke := strings.TrimSpace(removed.RefreshToken)
		if tokToRevoke == "" {
			tokToRevoke = strings.TrimSpace(removed.AccessToken)
		}
		if tokToRevoke != "" && revokeBase != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			form := url.Values{"token": {tokToRevoke}}
			req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, revokeBase+"/oauth/revoke", strings.NewReader(form.Encode()))
			if rerr == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if resp, derr := (&http.Client{Timeout: 8 * time.Second}).Do(req); derr == nil {
					resp.Body.Close()
					revoked = resp.StatusCode == http.StatusOK
				}
			}
		}
	}

	staticKeyPath, _ := defaultLoginKeyFile(apiBase, *dev)
	hasStaticKey := false
	if staticKeyPath != "" {
		if st, serr := os.Stat(staticKeyPath); serr == nil && st.Size() > 0 {
			hasStaticKey = true
		}
	}

	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":             true,
			"api":            apiBase,
			"removed":        found,
			"revoked":        revoked,
			"has_static_key": hasStaticKey,
			"static_key_file": func() string {
				if hasStaticKey {
					return staticKeyPath
				}
				return ""
			}(),
		})
		return 0
	}
	if found {
		fmt.Printf("Logged out of %s (OAuth session removed", apiBase)
		if revoked {
			fmt.Print(" and revoked on server")
		}
		fmt.Println(")")
	} else {
		fmt.Printf("No OAuth session stored for %s\n", apiBase)
	}
	if hasStaticKey {
		fmt.Fprintf(os.Stderr, "Note: static API key file %s is still present; remove it if you no longer want static fallback auth.\n", staticKeyPath)
	}
	return 0
}

func authCmd(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintf(os.Stderr, "Usage:\n  23step auth token [--dev] [--api URL] [--token-file PATH]\n  23step auth status [--dev] [--api URL] [--json]\n  23step auth logout [--dev] [--api URL] [--json]\n")
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "status":
		return loginCmd(append([]string{"--status"}, args[1:]...))
	case "logout":
		return logoutCmd(args[1:])
	case "token":
		fs := flag.NewFlagSet("auth token", flag.ContinueOnError)
		apiURL := fs.String("api", "", "23step API base URL (default https://api.23step.com)")
		dev := fs.Bool("dev", false, "target https://dev.23step.com")
		tokenFile := fs.String("token-file", "", "optional explicit static token file")
		credFile := fs.String("credentials-file", "", "OAuth credentials file path (default ~/.config/23step/credentials.json)")
		fs.SetOutput(os.Stderr)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		apiBase, _ := resolveLoginEndpoints(*apiURL, "", *dev)
		if strings.TrimSpace(*credFile) != "" {
			_ = os.Setenv("STEP23_CREDENTIALS_FILE", expandTilde(strings.TrimSpace(*credFile)))
		}
		resolved, err := authstore.Resolve(*tokenFile, apiBase)
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step auth token: %v\n", err)
			return 1
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		tok, err := resolved.Source.Token(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "23step auth token: %v\n", err)
			return 1
		}
		fmt.Println(tok)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown auth subcommand %q (expected token, status, or logout)\n", args[0])
		return 2
	}
}
