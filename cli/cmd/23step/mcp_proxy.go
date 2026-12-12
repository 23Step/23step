package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/23Step/23step/cli/internal/agent"
	"github.com/23Step/23step/cli/internal/authstore"
	"github.com/23Step/23step/cli/internal/tokenfile"
	wtinternal "github.com/23Step/23step/cli/internal/watchtower"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

const (
	defaultProdMCPURL  = "https://mcp.23step.com/mcp"
	defaultDevMCPURL   = "https://dev.23step.com/mcp"
	defaultLocalMCPURL = "http://127.0.0.1:8787/mcp"
	maxMCPMessageSize  = 16 << 20 // 16 MiB cap per JSON-RPC response
)

func mcpProxyCmd(args []string) int {
	fs := flag.NewFlagSet("mcp-proxy", flag.ContinueOnError)
	mcpURLFlag := fs.String("url", "", "Streamable HTTP MCP endpoint (defaults to STEP23_MCP_URL, local server if configured, or https://mcp.23step.com/mcp)")
	localFlag := fs.Bool("local", false, "target local 23step serve endpoint (http://127.0.0.1:8787/mcp or STEP23_LOCAL_ADDR)")
	devFlag := fs.Bool("dev", false, "target https://dev.23step.com/mcp")
	tokenFile := fs.String("token-file", "", "optional file containing a bearer token")
	timeoutFlag := fs.Duration("timeout", 60*time.Second, "per-request HTTP timeout")
	askIn23stepFlag := fs.Bool("ask-in-23step", false, "opt in to advertising the ask_user_in_23step interactive question MCP tool")
	guardFlag := fs.Bool("guard", false, "enable Watchtower MCP JSON-RPC guard (RBAC, schema pinning, and DLP)")
	serverNameFlag := fs.String("server-name", "", "logical MCP server name for Watchtower rules and inventory")
	stateDirFlag := fs.String("state-dir", "", "optional state directory for Watchtower cache and schema pins")
	apiFlag := fs.String("api", "", "optional Watchtower API base URL when --guard is enabled")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	mcpURL := resolveMCPProxyURL(*mcpURLFlag, *devFlag, *localFlag)
	if !allowedMCPProxyURL(mcpURL) {
		fmt.Fprintf(os.Stderr, "23step mcp-proxy: refusing insecure MCP URL %q (must use https:// or loopback http://)\n", mcpURL)
		return 2
	}

	timeout := *timeoutFlag
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	httpClient := &http.Client{Timeout: 0} // per-request context timeout allows long-waiting ask_user_in_23step calls
	askOptIn := *askIn23stepFlag || envBoolTrue(os.Getenv("STEP23_ASK_IN_23STEP"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		wtGuard *wtinternal.MCPGuard
		wtMgr   *wtinternal.Manager
	)
	if *guardFlag {
		dir, derr := resolveWatchtowerStateDir(*stateDirFlag)
		if derr != nil {
			dir = ""
		}
		wtAPI := strings.TrimSpace(*apiFlag)
		if wtAPI == "" {
			wtAPI = resolveWatchtowerAPI("")
		}
		var apiClient wtinternal.APIClient
		if cl, cerr := newOptionalWatchtowerClient(wtAPI, *tokenFile); cerr == nil {
			apiClient = cl
		}
		wtMgr = wtinternal.NewManager(wtinternal.ManagerOptions{
			Client:   apiClient,
			StateDir: dir,
			Hostname: agent.ResolveHostname(""),
			CurrentRunFn: func() (string, string) {
				if dir == "" {
					return "", ""
				}
				if cur, ok := agent.ResolveCurrentRun(dir, os.Getenv("STEP23_SESSION"), wtAPI); ok {
					return cur.RunID, cur.SessionID
				}
				return "", ""
			},
		})
		if apiClient != nil {
			sctx, scancel := context.WithTimeout(ctx, 3*time.Second)
			_, _, _ = wtMgr.Sync(sctx)
			scancel()
			go wtMgr.RunSyncLoop(ctx, wtinternal.DefaultSyncInterval)
		}
		wtGuard = wtinternal.NewMCPGuard(wtMgr)
		defer func() {
			fctx, fcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = wtMgr.Flush(fctx)
			fcancel()
		}()
	}

	proxy := &mcpStdioProxy{
		mcpURL:      mcpURL,
		tokenFile:   strings.TrimSpace(*tokenFile),
		client:      httpClient,
		reqTimeout:  timeout,
		askOptIn:    askOptIn,
		guard:       wtGuard,
		serverName:  strings.TrimSpace(*serverNameFlag),
		wtSessionID: strings.TrimSpace(os.Getenv("STEP23_SESSION")),
		wtRunID:     strings.TrimSpace(os.Getenv("STEP23_RUN_ID")),
		resolveAuth: func() (authstore.ResolvedAuth, error) {
			return resolveMCPProxyAuth(strings.TrimSpace(*tokenFile), mcpURL)
		},
	}

	if err := proxy.run(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "23step mcp-proxy: %v\n", err)
		return 1
	}
	return 0
}

func resolveLocalMCPURL() string {
	addr := strings.TrimSpace(os.Getenv("STEP23_LOCAL_ADDR"))
	if addr == "" {
		return defaultLocalMCPURL
	}
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/") + "/mcp"
	}
	return "http://" + strings.TrimRight(addr, "/") + "/mcp"
}

func isLoopbackHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https" {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func preferredLocalAPIEndpoint() string {
	if ep := strings.TrimSpace(os.Getenv("STEP23_API")); ep != "" && isLoopbackHTTPURL(ep) {
		return strings.TrimRight(ep, "/")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, ".config", "23step", "preferences.json"))
	if err != nil {
		return ""
	}
	var prefs struct {
		APIEndpoint string `json:"apiEndpoint"`
	}
	if json.Unmarshal(raw, &prefs) == nil && isLoopbackHTTPURL(prefs.APIEndpoint) {
		return strings.TrimRight(strings.TrimSpace(prefs.APIEndpoint), "/")
	}
	return ""
}

func resolveMCPProxyURL(explicit string, dev, local bool) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if local {
		return resolveLocalMCPURL()
	}
	if dev {
		return defaultDevMCPURL
	}
	if s := strings.TrimSpace(os.Getenv("STEP23_MCP_URL")); s != "" {
		return s
	}
	if ep := preferredLocalAPIEndpoint(); ep != "" {
		return ep + "/mcp"
	}
	return defaultProdMCPURL
}

func allowedMCPProxyURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		h := strings.ToLower(strings.TrimSpace(u.Hostname()))
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	default:
		return false
	}
}

func apiBaseForMCPURL(mcpURL string) string {
	u, err := url.Parse(strings.TrimSpace(mcpURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "https://api.23step.com"
	}
	host := strings.ToLower(u.Hostname())
	if host == "mcp.23step.com" {
		return "https://api.23step.com"
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func isStep23Host(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "23step.com" || strings.HasSuffix(h, ".23step.com")
}

func expandHomePath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// resolveMCPProxyAuth resolves credentials for the MCP proxy without accepting secrets on argv:
//  1. explicit --token-file
//  2. STEP23_MCP_KEY env var
//  3. STEP23_MCP_KEY_FILE env var
//  4. ~/.config/23step/mcp-key (when targeting *.23step.com)
//  5. authstore.Resolve("", apiBaseForMCPURL(mcpURL)) — OAuth 2.1 credentials.json (primary)
//     plus STEP23_TOKEN / STEP23_OTEL_KEY / ~/.config/23step-otel-key fallbacks.
func resolveMCPProxyAuth(explicitTokenFile, mcpURL string) (authstore.ResolvedAuth, error) {
	if explicitTokenFile != "" {
		tok, err := tokenfile.Load(expandHomePath(explicitTokenFile))
		if err != nil {
			return authstore.ResolvedAuth{}, err
		}
		return authstore.ResolvedAuth{
			Source: authstore.StaticSource{Bearer: tok},
			Kind:   "api_key",
			Origin: expandHomePath(explicitTokenFile),
		}, nil
	}
	if tok := strings.TrimSpace(os.Getenv("STEP23_MCP_KEY")); tok != "" {
		if len(tok) < 16 {
			return authstore.ResolvedAuth{}, errors.New("STEP23_MCP_KEY must be at least 16 characters")
		}
		return authstore.ResolvedAuth{
			Source: authstore.StaticSource{Bearer: tok},
			Kind:   "api_key",
			Origin: "env:STEP23_MCP_KEY",
		}, nil
	}
	if kf := strings.TrimSpace(os.Getenv("STEP23_MCP_KEY_FILE")); kf != "" {
		expanded := expandHomePath(kf)
		if raw, err := os.ReadFile(expanded); err == nil {
			if tok := strings.TrimSpace(string(raw)); len(tok) >= 16 {
				return authstore.ResolvedAuth{
					Source: authstore.StaticSource{Bearer: tok},
					Kind:   "api_key",
					Origin: expanded,
				}, nil
			}
		}
	}
	if isStep23Host(mcpURL) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			mcpKeyPath := filepath.Join(home, ".config", "23step", "mcp-key")
			if raw, err := os.ReadFile(mcpKeyPath); err == nil {
				if tok := strings.TrimSpace(string(raw)); len(tok) >= 16 {
					return authstore.ResolvedAuth{
						Source: authstore.StaticSource{Bearer: tok},
						Kind:   "api_key",
						Origin: mcpKeyPath,
					}, nil
				}
			}
		}
	}
	if isLoopbackHTTPURL(mcpURL) {
		if tok := strings.TrimSpace(os.Getenv("STEP23_LOCAL_TOKEN")); tok != "" {
			return authstore.ResolvedAuth{
				Source: authstore.StaticSource{Bearer: tok},
				Kind:   "api_key",
				Origin: "env:STEP23_LOCAL_TOKEN",
			}, nil
		}
		if resolved, err := authstore.Resolve("", apiBaseForMCPURL(mcpURL)); err == nil && resolved.Source != nil && resolved.Kind != "local" {
			return resolved, nil
		}
		// Local loopback `23step serve` allows keyless access by default.
		return authstore.ResolvedAuth{
			Kind:   "none",
			Origin: "loopback",
		}, nil
	}
	return authstore.Resolve("", apiBaseForMCPURL(mcpURL))
}

type mcpStdioProxy struct {
	mcpURL      string
	tokenFile   string
	client      *http.Client
	reqTimeout  time.Duration
	askOptIn    bool
	sessionID   string
	guard       *wtinternal.MCPGuard
	serverName  string
	wtSessionID string
	wtRunID     string
	resolveAuth func() (authstore.ResolvedAuth, error)
}

func envBoolTrue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func mcpProxyRequestTimeout(rawLine []byte, baseTimeout time.Duration) time.Duration {
	if baseTimeout <= 0 {
		baseTimeout = 60 * time.Second
	}
	var rpc struct {
		Method string `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(rawLine, &rpc) == nil && rpc.Method == "tools/call" && rpc.Params.Name == "ask_user_in_23step" {
		waitSec := 240
		if rpc.Params.Arguments != nil {
			for _, k := range []string{"timeout_seconds", "wait_seconds"} {
				if raw, ok := rpc.Params.Arguments[k]; ok {
					switch v := raw.(type) {
					case float64:
						waitSec = int(v)
					case int:
						waitSec = v
					}
					break
				}
			}
		}
		if waitSec < 5 {
			waitSec = 5
		}
		if waitSec > 600 {
			waitSec = 600
		}
		need := time.Duration(waitSec+30) * time.Second
		if need > baseTimeout {
			return need
		}
	}
	return baseTimeout
}

func (p *mcpStdioProxy) effectiveServerName() string {
	if s := strings.TrimSpace(p.serverName); s != "" {
		return s
	}
	if isStep23Host(p.mcpURL) {
		return "23step"
	}
	if isLoopbackHTTPURL(p.mcpURL) {
		return "23step-local"
	}
	if u, err := url.Parse(strings.TrimSpace(p.mcpURL)); err == nil && u.Hostname() != "" {
		return strings.ToLower(u.Hostname())
	}
	return "mcp"
}

func (p *mcpStdioProxy) run(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			replies := p.forwardLine(ctx, trimmed)
			for _, rep := range replies {
				if len(rep) == 0 {
					continue
				}
				if _, werr := w.Write(append(rep, '\n')); werr != nil {
					return werr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func makeMCPRPCError(id json.RawMessage, code int, message string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	payload := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
	}
	payload.Error.Code = code
	payload.Error.Message = message
	b, _ := json.Marshal(payload)
	return b
}

func (p *mcpStdioProxy) forwardLine(ctx context.Context, rawLine []byte) [][]byte {
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(rawLine, &parsed); err != nil {
		return nil
	}
	reqID, hasID := parsed["id"]
	isNotification := !hasID || len(bytes.TrimSpace(reqID)) == 0

	var (
		pendingMethod string
		pendingTool   string
	)
	if p.guard != nil {
		gres := p.guard.GuardJSONRPCRequest(ctx, p.effectiveServerName(), rawLine, p.wtSessionID, p.wtRunID)
		pendingMethod = gres.Method
		pendingTool = gres.ToolName
		if !gres.Allowed {
			if isNotification || len(gres.ErrorResponse) == 0 {
				return nil
			}
			return [][]byte{gres.ErrorResponse}
		}
		if len(gres.ForwardLine) > 0 {
			rawLine = gres.ForwardLine
		}
	}

	auth, err := p.resolveAuth()
	if err != nil {
		if isNotification {
			return nil
		}
		return [][]byte{makeMCPRPCError(reqID, -32001, "23step MCP authentication not configured: run `23step login` or set STEP23_MCP_KEY / ~/.config/23step/mcp-key (or pass --local for local 23step serve)")}
	}
	tok := ""
	if auth.Kind == "none" || auth.Kind == "local" {
		tok = ""
	} else if auth.Source != nil {
		tok, err = auth.Source.Token(ctx)
		if err != nil || strings.TrimSpace(tok) == "" {
			if isNotification {
				return nil
			}
			msg := "23step MCP authentication failed"
			if err != nil {
				msg += ": " + err.Error()
			}
			return [][]byte{makeMCPRPCError(reqID, -32001, msg)}
		}
	} else {
		if isNotification {
			return nil
		}
		return [][]byte{makeMCPRPCError(reqID, -32001, "23step MCP authentication failed: empty credential source")}
	}

	status, contentType, body, sessionID, reqErr := p.postOnce(ctx, rawLine, tok)
	if reqErr == nil && status == http.StatusUnauthorized && auth.Source != nil {
		if refreshed, rerr := auth.Source.ForceRefresh(ctx, tok); rerr == nil && strings.TrimSpace(refreshed) != "" {
			status, contentType, body, sessionID, reqErr = p.postOnce(ctx, rawLine, refreshed)
		}
	}
	if sessionID != "" {
		p.sessionID = sessionID
	}
	if reqErr != nil {
		if isNotification {
			return nil
		}
		return [][]byte{makeMCPRPCError(reqID, -32000, "23step MCP transport error: "+reqErr.Error())}
	}
	if status < 200 || status >= 300 {
		if isNotification {
			return nil
		}
		errMsg := strings.TrimSpace(string(body))
		if len(errMsg) > 1024 {
			errMsg = errMsg[:1024]
		}
		if errMsg == "" {
			errMsg = http.StatusText(status)
		}
		return [][]byte{makeMCPRPCError(reqID, -32000, fmt.Sprintf("23step MCP HTTP %d: %s", status, errMsg))}
	}
	if isNotification || status == http.StatusAccepted || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}

	var replies [][]byte
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		replies = parseSSEJSONPayloads(body)
	} else {
		var compact bytes.Buffer
		if err := json.Compact(&compact, bytes.TrimSpace(body)); err != nil {
			return [][]byte{makeMCPRPCError(reqID, -32000, "23step MCP invalid JSON response")}
		}
		replies = [][]byte{compact.Bytes()}
	}
	if p.guard != nil && len(replies) > 0 {
		srvName := p.effectiveServerName()
		guarded := make([][]byte, 0, len(replies))
		for _, rep := range replies {
			respRes := p.guard.GuardJSONRPCResponse(ctx, srvName, pendingMethod, pendingTool, rep, p.wtSessionID, p.wtRunID)
			if len(respRes.OutputLine) > 0 {
				guarded = append(guarded, respRes.OutputLine)
			}
		}
		return guarded
	}
	return replies
}

func (p *mcpStdioProxy) postOnce(ctx context.Context, rawLine []byte, bearer string) (status int, contentType string, body []byte, sessionID string, err error) {
	reqTimeout := mcpProxyRequestTimeout(rawLine, p.reqTimeout)
	reqCtx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, p.mcpURL, bytes.NewReader(rawLine))
	if err != nil {
		return 0, "", nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if strings.TrimSpace(bearer) != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if p.askOptIn {
		req.Header.Set("X-23step-Ask", "1")
	}
	req.Header.Set("User-Agent", "23step-mcp-proxy/"+selfupdate.Version)
	if p.sessionID != "" {
		req.Header.Set("MCP-Session-Id", p.sessionID)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return 0, "", nil, "", err
	}
	defer resp.Body.Close()

	body, err = io.ReadAll(io.LimitReader(resp.Body, maxMCPMessageSize))
	if err != nil {
		return resp.StatusCode, resp.Header.Get("Content-Type"), nil, resp.Header.Get("MCP-Session-Id"), err
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), body, resp.Header.Get("MCP-Session-Id"), nil
}

func parseSSEJSONPayloads(raw []byte) [][]byte {
	var out [][]byte
	var dataBuf bytes.Buffer
	flush := func() {
		payload := bytes.TrimSpace(dataBuf.Bytes())
		dataBuf.Reset()
		if len(payload) == 0 {
			return
		}
		var compact bytes.Buffer
		if json.Compact(&compact, payload) == nil {
			out = append(out, compact.Bytes())
		}
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if len(line) == 0 {
			flush()
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			val := bytes.TrimPrefix(line, []byte("data:"))
			if len(val) > 0 && val[0] == ' ' {
				val = val[1:]
			}
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.Write(val)
		}
	}
	flush()
	return out
}
