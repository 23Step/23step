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

type browserLoginOptions struct {
	APIBase    string
	AuthBase   string
	ClientID   string
	Scopes     string
	KeyName    string
	KeyFile    string
	Timeout    time.Duration
	OpenFunc   func(string) error
	HTTPClient *http.Client
	Stderr     io.Writer
}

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

	verifier, err := randomURLSafe(48)
	if err != nil {
		return cliKeyExchangeResult{}, fmt.Errorf("generate PKCE verifier: %w", err)
	}
	state, err := randomURLSafe(24)
	if err != nil {
		return cliKeyExchangeResult{}, fmt.Errorf("generate OAuth state: %w", err)
	}
	challenge := pkceChallengeS256(verifier)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return cliKeyExchangeResult{}, fmt.Errorf("listen loopback callback: %w", err)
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
			_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html><body style="font-family:system-ui;max-width:480px;margin:48px auto"><h2>23step login cancelled</h2><p>%s</p><p>You can close this tab.</p></body></html>`, html.EscapeString(msg))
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
			_, _ = io.WriteString(w, `<!DOCTYPE html><html><body style="font-family:system-ui;max-width:480px;margin:48px auto"><h2>Invalid login callback</h2><p>State mismatch or missing authorization code. Please retry <code>23step login</code>.</p></body></html>`)
			select {
			case cbCh <- cbResult{err: errors.New("OAuth callback state mismatch or missing code")}:
			default:
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!DOCTYPE html><html><body style="font-family:system-ui;max-width:480px;margin:48px auto"><h2>Signed in to 23step</h2><p>Your telemetry write key is being saved locally. You can close this tab and return to your terminal.</p></body></html>`)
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

	authURL := strings.TrimRight(opt.AuthBase, "/") + "/oauth/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {opt.ClientID},
		"redirect_uri":          {redirectURI},
		"scope":                 {strings.TrimSpace(opt.Scopes)},
		"resource":              {strings.TrimRight(opt.APIBase, "/")},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}.Encode()

	fmt.Fprintf(opt.Stderr, "Open this URL to sign in to 23step:\n  %s\n", authURL)
	if opt.OpenFunc != nil {
		if err := opt.OpenFunc(authURL); err != nil {
			fmt.Fprintf(opt.Stderr, "Could not launch browser automatically (%v); open the URL above manually.\n", err)
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()

	var code string
	select {
	case res := <-cbCh:
		if res.err != nil {
			return cliKeyExchangeResult{}, res.err
		}
		code = res.code
	case <-waitCtx.Done():
		return cliKeyExchangeResult{}, fmt.Errorf("timed out waiting for browser login: %w", waitCtx.Err())
	}

	reqBody, err := json.Marshal(map[string]string{
		"code":          code,
		"redirect_uri":  redirectURI,
		"client_id":     opt.ClientID,
		"code_verifier": verifier,
		"resource":      strings.TrimRight(opt.APIBase, "/"),
		"key_name":      opt.KeyName,
	})
	if err != nil {
		return cliKeyExchangeResult{}, err
	}
	exchReq, err := http.NewRequestWithContext(
		waitCtx,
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
	scopes := fs.String("scopes", "runs:write", "space-separated scopes to request")
	keyName := fs.String("name", defaultLoginKeyName(), "name for the API key created in Account › API keys")
	keyFile := fs.String("key-file", "", "where to save the key (default ~/.config/23step-otel-key, or ~/.config/23step-dev-key with --dev)")
	noBrowser := fs.Bool("no-browser", false, "print the login URL instead of launching a browser automatically")
	timeout := fs.Duration("timeout", 3*time.Minute, "how long to wait for browser approval")
	checkStatus := fs.Bool("status", false, "verify whether a telemetry key is configured and accepted by the API")
	asJSON := fs.Bool("json", false, "print result as JSON (never includes the raw secret)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	apiBase, authBase := resolveLoginEndpoints(*apiURL, *authURL, *dev)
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

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if *checkStatus {
		keySource := targetFile
		key := strings.TrimSpace(os.Getenv("STEP23_OTEL_KEY"))
		if key != "" {
			keySource = "env:STEP23_OTEL_KEY"
		} else if tok := strings.TrimSpace(os.Getenv("STEP23_TOKEN")); tok != "" {
			key = tok
			keySource = "env:STEP23_TOKEN"
		} else if raw, err := os.ReadFile(targetFile); err == nil {
			key = strings.TrimSpace(string(raw))
		}
		if key == "" {
			if *asJSON {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
					"authenticated": false,
					"api":           apiBase,
					"key_file":      targetFile,
				})
			} else {
				fmt.Fprintf(os.Stderr, "not logged in: no key found in %s (run `23step login`)\n", targetFile)
			}
			return 1
		}
		code, err := verifyTelemetryKey(ctx, nil, apiBase, key)
		ok := err == nil && code == http.StatusOK
		if *asJSON {
			out := map[string]any{
				"authenticated": ok,
				"api":           apiBase,
				"source":        keySource,
				"http_status":   code,
			}
			if err != nil {
				out["error"] = err.Error()
			}
			_ = json.NewEncoder(os.Stdout).Encode(out)
		} else if ok {
			fmt.Printf("authenticated (%s, source=%s)\n", apiBase, keySource)
		} else if err != nil {
			fmt.Fprintf(os.Stderr, "23step login --status: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "key rejected by %s/v1/traces (HTTP %d); run `23step login` to re-authenticate\n", apiBase, code)
		}
		if ok {
			return 0
		}
		return 1
	}

	var opener func(string) error
	if !*noBrowser {
		opener = openBrowserURL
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
			"ok":       true,
			"email":    res.Email,
			"org_id":   res.OrgID,
			"org_name": res.OrgName,
			"key_id":   res.KeyID,
			"key_name": res.KeyName,
			"scopes":   res.Scopes,
			"key_file": targetFile,
			"api":      apiBase,
		})
		return 0
	}
	fmt.Printf("Signed in as %s (%s)\n", res.Email, res.OrgName)
	fmt.Printf("Saved key %q (%s) to %s (mode 0600)\n", res.KeyName, strings.Join(res.Scopes, " "), targetFile)
	return 0
}
