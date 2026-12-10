package watchtower

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

const (
	defaultProxyDialTimeout     = 15 * time.Second
	defaultProxyMaxInspectBytes = 2 << 20 // 2 MiB
	maxCachedLeafCerts          = 256
)

const (
	HeaderSessionID = "X-Step23-Session-Id"
	HeaderRunID     = "X-Step23-Run-Id"
	HeaderMCPServer = "X-Step23-MCP-Server"
)

// ProxyOptions configures the explicit local HTTP/HTTPS forward proxy.
type ProxyOptions struct {
	Listen            string
	AllowNonLoopback  bool
	ForceMITM         bool // --mitm-ca: always enable opt-in local CA MITM
	AllowMITM         bool // --allow-mitm: honor domains.yaml tls_mitm_enabled
	StateDir          string
	Manager           *Manager
	MCPGuard          *MCPGuard
	CurrentRunFn      func() (runID, sessionID string)
	UpstreamTransport *http.Transport
	LookupIPFunc      func(ctx context.Context, host string) ([]net.IP, error)
	DialTimeout       time.Duration
	MaxInspectBytes   int64
	Logger            func(format string, args ...any)
}

// ForwardProxy is an explicit loopback HTTP / HTTPS CONNECT forward proxy backed
// by Watchtower domain, DLP, taint, and MCP JSON-RPC enforcement.
type ForwardProxy struct {
	listen           string
	allowNonLoopback bool
	forceMITM        bool
	allowMITM        bool
	stateDir         string
	manager          *Manager
	mcpGuard         *MCPGuard
	currentRunFn     func() (runID, sessionID string)
	transport        *http.Transport
	lookupIP         func(ctx context.Context, host string) ([]net.IP, error)
	dialTimeout      time.Duration
	maxInspectBytes  int64
	logger           func(format string, args ...any)

	mu      sync.RWMutex
	ln      net.Listener
	srv     *http.Server
	addr    string
	running bool
	ca      *LocalCA
	caErr   error
}

// IsLoopbackListenAddr reports whether addr explicitly targets loopback
// (127.0.0.0/8, ::1, or localhost). Empty hosts (":18787") and wildcards return false.
func IsLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewForwardProxy validates options and constructs a ForwardProxy.
func NewForwardProxy(opt ProxyOptions) (*ForwardProxy, error) {
	if opt.Manager == nil {
		return nil, errors.New("watchtower proxy: Manager is required")
	}
	listen := strings.TrimSpace(opt.Listen)
	if listen == "" {
		listen = wt.DefaultListenAddr
	}
	if !opt.AllowNonLoopback && !IsLoopbackListenAddr(listen) {
		return nil, fmt.Errorf("watchtower proxy refuses non-loopback listen address %q (bind to 127.0.0.1/::1/localhost or pass --allow-non-loopback)", listen)
	}
	dialTimeout := opt.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultProxyDialTimeout
	}
	maxInspect := opt.MaxInspectBytes
	if maxInspect <= 0 {
		maxInspect = defaultProxyMaxInspectBytes
	}
	logger := opt.Logger
	if logger == nil {
		logger = log.Printf
	}
	guard := opt.MCPGuard
	if guard == nil {
		guard = NewMCPGuard(opt.Manager)
	}
	stateDir := strings.TrimSpace(opt.StateDir)
	if stateDir == "" {
		stateDir = opt.Manager.StateDir()
	}
	p := &ForwardProxy{
		listen:           listen,
		allowNonLoopback: opt.AllowNonLoopback,
		forceMITM:        opt.ForceMITM,
		allowMITM:        opt.AllowMITM,
		stateDir:         stateDir,
		manager:          opt.Manager,
		mcpGuard:         guard,
		currentRunFn:     opt.CurrentRunFn,
		lookupIP:         opt.LookupIPFunc,
		dialTimeout:      dialTimeout,
		maxInspectBytes:  maxInspect,
		logger:           logger,
		addr:             listen,
	}
	tr := opt.UpstreamTransport
	if tr == nil {
		tr = &http.Transport{
			// Never inherit HTTP_PROXY/HTTPS_PROXY so the proxy cannot loop into itself.
			Proxy:                 nil,
			DialContext:           p.safeDialContext,
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          64,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}
	p.transport = tr
	return p, nil
}

type proxyResolvedIPDeniedError struct {
	Match wt.EvalMatch
	IP    string
}

func (e *proxyResolvedIPDeniedError) Error() string {
	return fmt.Sprintf("resolved IP %s denied by %s", e.IP, e.Match.RuleID)
}

func (p *ForwardProxy) resolveIPs(ctx context.Context, host string) ([]net.IP, error) {
	clean := strings.Trim(strings.TrimSpace(host), "[]")
	if ip := net.ParseIP(clean); ip != nil {
		return []net.IP{ip}, nil
	}
	if p.lookupIP != nil {
		return p.lookupIP(ctx, clean)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, clean)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			out = append(out, a.IP)
		}
	}
	return out, nil
}

// safeDialContext resolves host once, validates every resolved IP against explicit
// Watchtower domain DENY rules (blocking DNS rebinding to cloud metadata or denied
// internal IPs), and dials the verified IP directly to eliminate TOCTOU races.
func (p *ForwardProxy) safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := p.resolveIPs(ctx, host)
	if err != nil || len(ips) == 0 {
		if err == nil {
			err = fmt.Errorf("no IP addresses resolved for %q", host)
		}
		return nil, err
	}
	eng := p.manager.Engine()
	for _, ip := range ips {
		ipStr := ip.String()
		m := eng.EvaluateDomain("", http.MethodConnect, ipStr, "")
		if m.Matched && m.Action == wt.ActionDeny && m.RuleID != "wt-net-default-domain" {
			return nil, &proxyResolvedIPDeniedError{Match: m, IP: ipStr}
		}
	}
	dialer := &net.Dialer{Timeout: p.dialTimeout, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

func maybeDecompressGzip(raw []byte, encoding string, maxBytes int64) ([]byte, bool) {
	enc := strings.ToLower(strings.TrimSpace(encoding))
	if enc == "" || enc == "identity" {
		return raw, true
	}
	if enc != "gzip" {
		return nil, false
	}
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	defer gr.Close()
	out, err := io.ReadAll(io.LimitReader(gr, maxBytes+1))
	if err != nil || int64(len(out)) > maxBytes {
		return nil, false
	}
	return out, true
}

// Start binds the TCP listener synchronously and serves requests until ctx is
// cancelled or Close is called. If ForceMITM is true, the local root CA is
// initialized up front (without touching the OS trust store).
func (p *ForwardProxy) Start(ctx context.Context) error {
	if p.forceMITM {
		if _, err := p.ensureCA(); err != nil {
			return fmt.Errorf("initialize local MITM CA: %w", err)
		}
	}
	ln, err := net.Listen("tcp", p.listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 15 * time.Second,
	}

	p.mu.Lock()
	p.ln = ln
	p.srv = srv
	p.addr = ln.Addr().String()
	p.running = true
	p.mu.Unlock()

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = p.Close(shutCtx)
	}()

	go func() {
		err := srv.Serve(ln)
		p.mu.Lock()
		p.running = false
		p.mu.Unlock()
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			p.logger("watchtower proxy stopped: %v", err)
		}
	}()
	return nil
}

// Addr returns the bound listener address (e.g. "127.0.0.1:18787").
func (p *ForwardProxy) Addr() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.addr
}

// Running reports whether the proxy is actively accepting connections.
func (p *ForwardProxy) Running() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.running
}

// CACertPath returns the path to watchtower-ca.pem if the local CA has been initialized.
func (p *ForwardProxy) CACertPath() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.ca == nil {
		return ""
	}
	return p.ca.CertPath
}

// Close gracefully shuts down the proxy listener and closes idle upstream connections.
func (p *ForwardProxy) Close(ctx context.Context) error {
	p.mu.Lock()
	srv := p.srv
	p.running = false
	p.mu.Unlock()
	if srv == nil {
		return nil
	}
	err := srv.Shutdown(ctx)
	p.transport.CloseIdleConnections()
	return err
}

// ServeHTTP dispatches CONNECT tunnels and plain HTTP forward-proxy requests.
func (p *ForwardProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *ForwardProxy) resolveRunSession(r *http.Request) (runID, sessionID string) {
	sessionID = strings.TrimSpace(r.Header.Get(HeaderSessionID))
	runID = strings.TrimSpace(r.Header.Get(HeaderRunID))
	if (runID == "" || sessionID == "") && p.currentRunFn != nil {
		cr, cs := p.currentRunFn()
		if runID == "" {
			runID = cr
		}
		if sessionID == "" {
			sessionID = cs
		}
	}
	if runID == "" || sessionID == "" {
		cr, cs := p.manager.CurrentRun()
		if runID == "" {
			runID = cr
		}
		if sessionID == "" {
			sessionID = cs
		}
	}
	return runID, sessionID
}

func (p *ForwardProxy) mitmActive() bool {
	if p.forceMITM {
		return true
	}
	return p.allowMITM && p.manager.Engine().DomainsSnapshot().TLSMITMEnabled
}

func (p *ForwardProxy) ensureCA() (*LocalCA, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ca != nil {
		return p.ca, nil
	}
	ca, err := EnsureLocalCA(p.stateDir)
	if err != nil {
		p.caErr = err
		return nil, err
	}
	p.ca = ca
	return ca, nil
}

func (p *ForwardProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	runID, sessionID := p.resolveRunSession(r)
	mcpServerHdr := strings.TrimSpace(r.Header.Get(HeaderMCPServer))

	targetURL, err := resolveForwardURL(r, "http")
	if err != nil {
		http.Error(w, "invalid proxy target URL: "+err.Error(), http.StatusBadRequest)
		return
	}

	resp, denyBody, denyHeaders, denyStatus, err := p.processHTTPRequest(r.Context(), r, targetURL, sessionID, runID, mcpServerHdr)
	if err != nil {
		http.Error(w, "upstream proxy error: "+err.Error(), http.StatusBadGateway)
		return
	}
	if denyStatus != 0 {
		for k, vals := range denyHeaders {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(denyStatus)
		_, _ = w.Write(denyBody)
		return
	}
	defer resp.Body.Close()
	copyHeaders(w.Header(), resp.Header, true)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *ForwardProxy) processHTTPRequest(
	ctx context.Context,
	inReq *http.Request,
	targetURL *url.URL,
	sessionID, runID, mcpServerHdr string,
) (resp *http.Response, denyBody []byte, denyHeaders http.Header, denyStatus int, err error) {
	host := targetURL.Host
	urlPath := targetURL.RequestURI()
	target := stripPort(host) + targetURL.Path

	// 1. Domain & taint gate.
	domMatch := p.manager.Engine().EvaluateDomain(sessionID, inReq.Method, host, urlPath)
	if domMatch.Matched && domMatch.Action != wt.ActionAllow {
		outcome := p.manager.EnforceMatch(ctx, domMatch, sessionID, runID, "proxy", "", "", true)
		if outcome.Decision == wt.ActionDeny {
			b, h := buildProxyDenyPayload(outcome)
			return nil, b, h, http.StatusForbidden, nil
		}
	}

	// 2. Read request body up to maxInspectBytes (+1 byte sentinel to detect overflow).
	var (
		inspectReq []byte
		fullReq    bool
		outBody    io.Reader
		outLen     int64
	)
	if inReq.Body != nil && inReq.Body != http.NoBody {
		limited, rerr := io.ReadAll(io.LimitReader(inReq.Body, p.maxInspectBytes+1))
		if rerr != nil {
			return nil, nil, nil, 0, rerr
		}
		if int64(len(limited)) <= p.maxInspectBytes {
			inspectReq = limited
			fullReq = true
			outBody = bytes.NewReader(limited)
			outLen = int64(len(limited))
		} else {
			inspectReq = limited[:p.maxInspectBytes]
			outBody = io.MultiReader(bytes.NewReader(limited), inReq.Body)
			outLen = inReq.ContentLength
		}
	}

	// 3. Detect MCP JSON-RPC calls over HTTP (tools/list, tools/call).
	var (
		isMCP         bool
		mcpServerName string
		pendingMethod string
		pendingTool   string
	)
	reqEncoding := strings.ToLower(strings.TrimSpace(inReq.Header.Get("Content-Encoding")))
	decodedReq, reqInspectable := maybeDecompressGzip(inspectReq, reqEncoding, p.maxInspectBytes)
	if !fullReq && inReq.Method == http.MethodPost && reqInspectable && looksLikeOversizedMCPRequest(decodedReq) && p.manager.Engine().MCPSnapshot().Enabled {
		match := wt.EvalMatch{
			Matched:      true,
			Action:       wt.ActionDeny,
			Source:       wt.SourceNetwork,
			ConfigFile:   wt.NetworkFileMCP,
			RuleID:       "wt-mcp-oversize",
			RuleName:     "Oversized MCP request blocked",
			EventType:    wt.TypeMCPCalls,
			Target:       target,
			Severity:     wt.SeverityHigh,
			Category:     "mcp",
			Message:      fmt.Sprintf("MCP request body exceeded %d-byte inspection limit and was blocked.", p.maxInspectBytes),
			MatchPreview: wt.SafeMatchPreview(string(decodedReq), 160),
		}
		outcome := p.manager.EnforceMatch(ctx, match, sessionID, runID, "proxy", "", "", true)
		b, h := buildProxyDenyPayload(outcome)
		return nil, b, h, http.StatusForbidden, nil
	}
	if fullReq && inReq.Method == http.MethodPost && reqInspectable && isInspectableMCPRequest(decodedReq) {
		isMCP = true
		mcpServerName = firstNonEmpty(mcpServerHdr, stripPort(host))
		mcpRes := p.mcpGuard.GuardJSONRPCRequest(ctx, mcpServerName, decodedReq, sessionID, runID)
		pendingMethod = mcpRes.Method
		pendingTool = mcpRes.ToolName
		if !mcpRes.Allowed {
			h := make(http.Header)
			h.Set("Content-Type", "application/json")
			h.Set("X-23Step-Watchtower", "denied")
			if mcpRes.Outcome.Match.RuleID != "" {
				h.Set("X-23Step-Watchtower-Rule", mcpRes.Outcome.Match.RuleID)
			}
			body := mcpRes.ErrorResponse
			if len(body) == 0 {
				body, _ = buildProxyDenyPayload(mcpRes.Outcome)
			}
			return nil, body, h, http.StatusForbidden, nil
		}
	}

	// 4. Request DLP scan (skip duplicate scan when MCPGuard already scanned with dlp.ScanMCP=true).
	dlpCfg := p.manager.Engine().DLPSnapshot()
	if len(decodedReq) > 0 && reqInspectable && (!isMCP || !dlpCfg.ScanMCP) {
		dlpMatch := p.manager.Engine().EvaluateDLP("request", target, string(decodedReq), false)
		if dlpMatch.Matched && dlpMatch.Action != wt.ActionAllow {
			outcome := p.manager.EnforceMatch(ctx, dlpMatch, sessionID, runID, "proxy", "", "", true)
			if outcome.Decision == wt.ActionDeny {
				b, h := buildProxyDenyPayload(outcome)
				return nil, b, h, http.StatusForbidden, nil
			}
		}
	}

	// 5. Forward request upstream (stripping hop-by-hop and internal X-Step23 headers).
	outReq := inReq.Clone(ctx)
	outReq.URL = targetURL
	outReq.Host = targetURL.Host
	outReq.RequestURI = ""
	outReq.Header = make(http.Header, len(inReq.Header))
	copyHeaders(outReq.Header, inReq.Header, true)
	outReq.Header.Del(HeaderSessionID)
	outReq.Header.Del(HeaderRunID)
	outReq.Header.Del(HeaderMCPServer)
	if outBody != nil {
		outReq.Body = io.NopCloser(outBody)
		outReq.ContentLength = outLen
	} else {
		outReq.Body = http.NoBody
		outReq.ContentLength = 0
	}

	upResp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		var ipErr *proxyResolvedIPDeniedError
		if errors.As(err, &ipErr) {
			outcome := p.manager.EnforceMatch(ctx, ipErr.Match, sessionID, runID, "proxy", "", "", false)
			outcome.Decision = wt.ActionDeny
			b, h := buildProxyDenyPayload(outcome)
			return nil, b, h, http.StatusForbidden, nil
		}
		return nil, nil, nil, 0, err
	}

	// 6. Inspect response body (identity or gzip; MCP schema pinning / DLP / redaction).
	respEncoding := strings.ToLower(strings.TrimSpace(upResp.Header.Get("Content-Encoding")))
	canInspectRespEnc := respEncoding == "" || respEncoding == "identity" || respEncoding == "gzip"
	needRespInspect := canInspectRespEnc && (isMCP || (dlpCfg.Enabled && dlpCfg.ScanResponses))

	if needRespInspect && upResp.Body != nil && upResp.Body != http.NoBody {
		limited, rerr := io.ReadAll(io.LimitReader(upResp.Body, p.maxInspectBytes+1))
		if rerr != nil {
			_ = upResp.Body.Close()
			return nil, nil, nil, 0, rerr
		}
		fullResp := int64(len(limited)) <= p.maxInspectBytes
		if fullResp {
			_ = upResp.Body.Close()
			decodedResp, respDecOK := maybeDecompressGzip(limited, respEncoding, p.maxInspectBytes)
			finalBody := limited
			rewroteBody := false
			if respDecOK {
				if isMCP && (pendingMethod == "tools/list" || pendingMethod == "tools/call") {
					ct := strings.ToLower(upResp.Header.Get("Content-Type"))
					if strings.Contains(ct, "text/event-stream") {
						newBody, redacted, denied := p.guardMCPSSEBody(ctx, mcpServerName, pendingMethod, pendingTool, decodedResp, sessionID, runID)
						if redacted || denied {
							finalBody = newBody
							rewroteBody = true
						}
						if redacted {
							upResp.Header.Set("X-23Step-Watchtower", "redacted")
						}
						if denied {
							upResp.Header.Set("X-23Step-Watchtower", "denied")
						}
					} else {
						gres := p.mcpGuard.GuardJSONRPCResponse(ctx, mcpServerName, pendingMethod, pendingTool, decodedResp, sessionID, runID)
						if gres.Redacted {
							finalBody = gres.OutputLine
							rewroteBody = true
							upResp.Header.Set("X-23Step-Watchtower", "redacted")
						}
						if !gres.Allowed {
							h := make(http.Header)
							h.Set("Content-Type", "application/json")
							h.Set("X-23Step-Watchtower", "denied")
							return nil, gres.OutputLine, h, http.StatusForbidden, nil
						}
					}
				} else {
					dlpMatch := p.manager.Engine().EvaluateDLP("response", target, string(decodedResp), false)
					if dlpMatch.Matched && dlpMatch.Action != wt.ActionAllow {
						if dlpCfg.RedactResponses && dlpMatch.RedactedBody != "" {
							finalBody = []byte(dlpMatch.RedactedBody)
							rewroteBody = true
							upResp.Header.Set("X-23Step-Watchtower", "redacted")
							alertCopy := dlpMatch
							alertCopy.Action = wt.ActionAlert
							alertCopy.Message = firstNonEmpty(alertCopy.Message, "Secret redacted from HTTP response")
							p.manager.EnforceMatch(ctx, alertCopy, sessionID, runID, "proxy", "", "", false)
						} else {
							outcome := p.manager.EnforceMatch(ctx, dlpMatch, sessionID, runID, "proxy", "", "", true)
							if outcome.Decision == wt.ActionDeny {
								b, h := buildProxyDenyPayload(outcome)
								return nil, b, h, http.StatusForbidden, nil
							}
						}
					}
				}
			}
			if rewroteBody && respEncoding == "gzip" {
				upResp.Header.Del("Content-Encoding")
			}
			upResp.Body = io.NopCloser(bytes.NewReader(finalBody))
			upResp.ContentLength = int64(len(finalBody))
			upResp.Header.Set("Content-Length", strconv.Itoa(len(finalBody)))
			upResp.Header.Del("Transfer-Encoding")
		} else {
			// Oversized response: inspect prefix only (cannot safely rewrite partial stream).
			if respEncoding == "" || respEncoding == "identity" {
				prefix := limited[:p.maxInspectBytes]
				dlpMatch := p.manager.Engine().EvaluateDLP("response", target, string(prefix), isMCP)
				if dlpMatch.Matched && dlpMatch.Action != wt.ActionAllow {
					outcome := p.manager.EnforceMatch(ctx, dlpMatch, sessionID, runID, "proxy", "", "", true)
					if outcome.Decision == wt.ActionDeny {
						_ = upResp.Body.Close()
						b, h := buildProxyDenyPayload(outcome)
						return nil, b, h, http.StatusForbidden, nil
					}
				}
			}
			origBody := upResp.Body
			upResp.Body = &compositeReadCloser{
				Reader: io.MultiReader(bytes.NewReader(limited), origBody),
				Closer: origBody,
			}
		}
	}

	return upResp, nil, nil, 0, nil
}

func (p *ForwardProxy) guardMCPSSEBody(ctx context.Context, serverName, method, tool string, raw []byte, sessionID, runID string) ([]byte, bool, bool) {
	lines := bytes.Split(raw, []byte("\n"))
	var out bytes.Buffer
	var dataBuf bytes.Buffer
	redactedAny := false
	deniedAny := false
	flush := func() {
		payload := bytes.TrimSpace(dataBuf.Bytes())
		dataBuf.Reset()
		if len(payload) == 0 {
			return
		}
		gres := p.mcpGuard.GuardJSONRPCResponse(ctx, serverName, method, tool, payload, sessionID, runID)
		if gres.Redacted {
			redactedAny = true
		}
		if !gres.Allowed {
			deniedAny = true
		}
		out.WriteString("data: ")
		out.Write(bytes.TrimSpace(gres.OutputLine))
		out.WriteByte('\n')
	}
	for i, line := range lines {
		clean := bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(clean, []byte("data:")) {
			val := bytes.TrimPrefix(clean, []byte("data:"))
			if len(val) > 0 && val[0] == ' ' {
				val = val[1:]
			}
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.Write(val)
			continue
		}
		if len(clean) == 0 {
			flush()
			if i < len(lines)-1 {
				out.WriteByte('\n')
			}
			continue
		}
		flush()
		out.Write(clean)
		out.WriteByte('\n')
	}
	flush()
	return out.Bytes(), redactedAny, deniedAny
}

func (p *ForwardProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	targetHostPort := strings.TrimSpace(r.Host)
	if targetHostPort == "" {
		targetHostPort = strings.TrimSpace(r.URL.Host)
	}
	if targetHostPort == "" {
		http.Error(w, "CONNECT target host is required", http.StatusBadRequest)
		return
	}
	if _, _, err := net.SplitHostPort(targetHostPort); err != nil {
		targetHostPort = net.JoinHostPort(strings.Trim(targetHostPort, "[]"), "443")
	}

	runID, sessionID := p.resolveRunSession(r)
	mcpServerHdr := strings.TrimSpace(r.Header.Get(HeaderMCPServer))

	// Evaluate domain policy BEFORE dialing upstream!
	domMatch := p.manager.Engine().EvaluateDomain(sessionID, http.MethodConnect, targetHostPort, "")
	if domMatch.Matched && domMatch.Action != wt.ActionAllow {
		outcome := p.manager.EnforceMatch(r.Context(), domMatch, sessionID, runID, "proxy", "", "", true)
		if outcome.Decision == wt.ActionDeny {
			b, h := buildProxyDenyPayload(outcome)
			for k, vals := range h {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write(b)
			return
		}
	}

	if p.mitmActive() {
		p.handleConnectMITM(w, r, targetHostPort, sessionID, runID, mcpServerHdr)
		return
	}

	upstream, err := p.safeDialContext(r.Context(), "tcp", targetHostPort)
	if err != nil {
		var ipErr *proxyResolvedIPDeniedError
		if errors.As(err, &ipErr) {
			outcome := p.manager.EnforceMatch(r.Context(), ipErr.Match, sessionID, runID, "proxy", "", "", false)
			outcome.Decision = wt.ActionDeny
			b, h := buildProxyDenyPayload(outcome)
			for k, vals := range h {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write(b)
			return
		}
		http.Error(w, "upstream dial failed: "+err.Error(), http.StatusBadGateway)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "proxy hijacking unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, brw, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = clientConn.Close()
		_ = upstream.Close()
		return
	}

	var clientReader io.Reader = clientConn
	if brw != nil && brw.Reader.Buffered() > 0 {
		clientReader = io.MultiReader(io.LimitReader(brw.Reader, int64(brw.Reader.Buffered())), clientConn)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, clientReader)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, upstream)
		closeWrite(clientConn)
	}()
	wg.Wait()
	_ = upstream.Close()
	_ = clientConn.Close()
}

func (p *ForwardProxy) handleConnectMITM(w http.ResponseWriter, r *http.Request, targetHostPort, connSessionID, connRunID, connMCPServer string) {
	ca, err := p.ensureCA()
	if err != nil {
		http.Error(w, "MITM CA error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	host := stripPort(targetHostPort)
	leaf, err := ca.SignHost(host)
	if err != nil {
		http.Error(w, "MITM cert sign error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "proxy hijacking unsupported", http.StatusInternalServerError)
		return
	}
	rawConn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer rawConn.Close()

	if _, err := io.WriteString(rawConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	baseConn := rawConn
	if brw != nil && brw.Reader.Buffered() > 0 {
		baseConn = &bufferedConn{Conn: rawConn, r: io.MultiReader(io.LimitReader(brw.Reader, int64(brw.Reader.Buffered())), rawConn)}
	}
	tlsConn := tls.Server(baseConn, &tls.Config{
		Certificates: []tls.Certificate{leaf},
		NextProtos:   []string{"http/1.1"},
		MinVersion:   tls.VersionTLS12,
	})
	defer tlsConn.Close()

	hsCtx, hsCancel := context.WithTimeout(r.Context(), 10*time.Second)
	err = tlsConn.HandshakeContext(hsCtx)
	hsCancel()
	if err != nil {
		return
	}

	reader := bufio.NewReaderSize(tlsConn, 32*1024)
	for {
		_ = tlsConn.SetReadDeadline(time.Now().Add(60 * time.Second))
		innerReq, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		_ = tlsConn.SetReadDeadline(time.Time{})

		runID := firstNonEmpty(strings.TrimSpace(innerReq.Header.Get(HeaderRunID)), connRunID)
		sessionID := firstNonEmpty(strings.TrimSpace(innerReq.Header.Get(HeaderSessionID)), connSessionID)
		mcpServer := firstNonEmpty(strings.TrimSpace(innerReq.Header.Get(HeaderMCPServer)), connMCPServer)

		targetURL := *innerReq.URL
		targetURL.Scheme = "https"
		if innerReq.Host != "" {
			targetURL.Host = innerReq.Host
		} else {
			targetURL.Host = targetHostPort
		}

		upResp, denyBody, denyHeaders, denyStatus, perr := p.processHTTPRequest(r.Context(), innerReq, &targetURL, sessionID, runID, mcpServer)
		_ = innerReq.Body.Close()

		if perr != nil {
			errResp := simpleHTTPResponse(innerReq, http.StatusBadGateway, nil, []byte("upstream proxy error: "+perr.Error()))
			_ = errResp.Write(tlsConn)
			return
		}
		if denyStatus != 0 {
			dResp := simpleHTTPResponse(innerReq, denyStatus, denyHeaders, denyBody)
			if werr := dResp.Write(tlsConn); werr != nil || innerReq.Close {
				return
			}
			continue
		}
		cleanResp := *upResp
		cleanResp.Header = make(http.Header, len(upResp.Header))
		copyHeaders(cleanResp.Header, upResp.Header, true)
		if cleanResp.ContentLength >= 0 {
			cleanResp.Header.Set("Content-Length", strconv.FormatInt(cleanResp.ContentLength, 10))
		}
		werr := cleanResp.Write(tlsConn)
		_ = upResp.Body.Close()
		if werr != nil || innerReq.Close || upResp.Close {
			return
		}
	}
}

func simpleHTTPResponse(req *http.Request, status int, headers http.Header, body []byte) *http.Response {
	h := make(http.Header)
	for k, vals := range headers {
		h[k] = append([]string(nil), vals...)
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func resolveForwardURL(r *http.Request, defaultScheme string) (*url.URL, error) {
	u := *r.URL
	if u.Scheme == "" {
		u.Scheme = defaultScheme
	}
	if u.Host == "" {
		u.Host = strings.TrimSpace(r.Host)
	}
	if u.Host == "" {
		return nil, errors.New("missing host")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Scheme = scheme
	return &u, nil
}

func buildProxyDenyPayload(outcome EvalOutcome) ([]byte, http.Header) {
	payload := map[string]any{
		"error":      formatWatchtowerDenyMessage(outcome),
		"watchtower": true,
		"decision":   outcome.Decision,
		"status":     outcome.Status,
		"rule_id":    outcome.Match.RuleID,
		"rule_name":  outcome.Match.RuleName,
		"config":     outcome.Match.ConfigFile,
		"alert_id":   outcome.AlertID,
		"step_url":   outcome.StepURL,
	}
	b, _ := json.Marshal(payload)
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	h.Set("X-23Step-Watchtower", "denied")
	if outcome.Match.RuleID != "" {
		h.Set("X-23Step-Watchtower-Rule", outcome.Match.RuleID)
	}
	if outcome.AlertID != "" {
		h.Set("X-23Step-Watchtower-Alert", outcome.AlertID)
	}
	return b, h
}

var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Trailers":            true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func copyHeaders(dst, src http.Header, stripHopByHop bool) {
	var connTokens map[string]bool
	if stripHopByHop {
		for _, cv := range src.Values("Connection") {
			for _, tok := range strings.Split(cv, ",") {
				t := http.CanonicalHeaderKey(strings.TrimSpace(tok))
				if t != "" {
					if connTokens == nil {
						connTokens = make(map[string]bool)
					}
					connTokens[t] = true
				}
			}
		}
	}
	for k, vals := range src {
		ck := http.CanonicalHeaderKey(k)
		if stripHopByHop && (hopByHopHeaders[ck] || connTokens[ck]) {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func stripPort(hostPort string) string {
	s := strings.TrimSpace(hostPort)
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.ToLower(strings.Trim(h, "[]"))
	}
	return strings.ToLower(strings.Trim(s, "[]"))
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

type compositeReadCloser struct {
	io.Reader
	io.Closer
}

// LocalCA holds an opt-in self-signed ECDSA P-256 local root CA stored in
// <stateDir>/watchtower-ca.pem (0644) and <stateDir>/watchtower-ca-key.pem (0600).
// It NEVER modifies the operating system trust store.
type LocalCA struct {
	CertPath string
	KeyPath  string
	Cert     *x509.Certificate
	CertPEM  []byte
	key      *ecdsa.PrivateKey

	mu    sync.Mutex
	cache map[string]cachedLeafCert
}

type cachedLeafCert struct {
	cert      tls.Certificate
	expiresAt time.Time
}

// EnsureLocalCA loads an existing valid local CA from stateDir or generates a
// fresh ECDSA P-256 root CA. If stateDir is empty, it generates an ephemeral in-memory CA.
func EnsureLocalCA(stateDir string) (*LocalCA, error) {
	var certPath, keyPath string
	if strings.TrimSpace(stateDir) != "" {
		certPath = filepath.Join(stateDir, "watchtower-ca.pem")
		keyPath = filepath.Join(stateDir, "watchtower-ca-key.pem")
		if ca, ok := loadLocalCA(certPath, keyPath); ok {
			return ca, nil
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "23step Watchtower Local Proxy CA",
			Organization: []string{"23step Watchtower (Local Opt-In)"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("create CA cert: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse CA cert: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal CA key: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if certPath != "" && keyPath != "" {
		if err := atomicWriteFile(keyPath, keyPEM, 0o600); err != nil {
			return nil, fmt.Errorf("write CA key: %w", err)
		}
		if err := atomicWriteFile(certPath, certPEM, 0o644); err != nil {
			return nil, fmt.Errorf("write CA cert: %w", err)
		}
	}
	return &LocalCA{
		CertPath: certPath,
		KeyPath:  keyPath,
		Cert:     cert,
		CertPEM:  certPEM,
		key:      priv,
		cache:    make(map[string]cachedLeafCert),
	}, nil
}

func loadLocalCA(certPath, keyPath string) (*LocalCA, bool) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, false
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, false
	}
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, false
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil || !cert.IsCA || time.Now().UTC().After(cert.NotAfter.Add(-24*time.Hour)) {
		return nil, false
	}
	var priv *ecdsa.PrivateKey
	if k, err := x509.ParseECPrivateKey(kb.Bytes); err == nil {
		priv = k
	} else if anyKey, err := x509.ParsePKCS8PrivateKey(kb.Bytes); err == nil {
		if ek, ok := anyKey.(*ecdsa.PrivateKey); ok {
			priv = ek
		}
	}
	if priv == nil {
		return nil, false
	}
	return &LocalCA{
		CertPath: certPath,
		KeyPath:  keyPath,
		Cert:     cert,
		CertPEM:  certPEM,
		key:      priv,
		cache:    make(map[string]cachedLeafCert),
	}, true
}

// SignHost signs (and caches in memory) an ephemeral ECDSA P-256 TLS leaf cert for host.
func (ca *LocalCA) SignHost(host string) (tls.Certificate, error) {
	clean := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if clean == "" {
		return tls.Certificate{}, errors.New("empty host for leaf cert")
	}
	now := time.Now().UTC()

	ca.mu.Lock()
	if entry, ok := ca.cache[clean]; ok && entry.expiresAt.After(now.Add(10*time.Minute)) {
		ca.mu.Unlock()
		return entry.cert, nil
	}
	ca.mu.Unlock()

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return tls.Certificate{}, err
	}
	expires := now.Add(24 * time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: clean},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     expires,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(clean); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{clean}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &leafKey.PublicKey, ca.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	leafCert := tls.Certificate{
		Certificate: [][]byte{der, ca.Cert.Raw},
		PrivateKey:  leafKey,
	}

	ca.mu.Lock()
	if len(ca.cache) >= maxCachedLeafCerts {
		clear(ca.cache)
	}
	ca.cache[clean] = cachedLeafCert{cert: leafCert, expiresAt: expires}
	ca.mu.Unlock()
	return leafCert, nil
}

func randomSerialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, err
	}
	if n.Sign() == 0 {
		return big.NewInt(1), nil
	}
	return n, nil
}
