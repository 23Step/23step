package watchtower

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

func TestForwardProxyRefusesNonLoopbackByDefault(t *testing.T) {
	mgr := NewManager(ManagerOptions{StateDir: t.TempDir(), Logger: func(string, ...any) {}})
	for _, bad := range []string{":18787", "0.0.0.0:18787", "[::]:18787", "192.0.2.10:18787"} {
		if _, err := NewForwardProxy(ProxyOptions{Listen: bad, Manager: mgr}); err == nil {
			t.Fatalf("expected non-loopback %q rejected", bad)
		}
	}
	if _, err := NewForwardProxy(ProxyOptions{Listen: "0.0.0.0:18787", AllowNonLoopback: true, Manager: mgr}); err != nil {
		t.Fatalf("expected AllowNonLoopback=true accepted: %v", err)
	}
	for _, good := range []string{"127.0.0.1:0", "localhost:18787", "[::1]:18787"} {
		if !IsLoopbackListenAddr(good) {
			t.Fatalf("expected %q to be considered loopback", good)
		}
	}
}

func TestForwardProxyPlainHTTPAllowDenyDLPRedactAndMCP(t *testing.T) {
	fakeGH := "ghp_" + "1234567890abcdefghijklmnopqrstuvwxyzABCD"
	var upstreamHits atomic.Int32
	var sawInternalHdr atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if r.Header.Get(HeaderSessionID) != "" || r.Header.Get(HeaderRunID) != "" {
			sawInternalHdr.Store(true)
		}
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("hello world"))
		case "/leak":
			_, _ = w.Write([]byte("result token=" + fakeGH + " end"))
		case "/mcp":
			body, _ := io.ReadAll(r.Body)
			if bytes.Contains(body, []byte(`"tools/list"`)) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"safe_read","description":"Reads notes","inputSchema":{"type":"object"}}]}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"ok":true}}`))
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer upstream.Close()

	api := newFakeAPI()
	mgr := NewManager(ManagerOptions{
		Client:       api,
		StateDir:     t.TempDir(),
		PollInterval: 10 * time.Millisecond,
		Logger:       func(string, ...any) {},
	})
	domainsYAML := `
version: 1
enabled: true
default_action: allow
rules:
  - id: deny-bad-path
    name: Block evil path
    enabled: true
    action: deny
    host_pattern: "127.0.0.1"
    path_pattern: '^/blocked'
    message: Path denied
  - id: deny-sink
    name: Block sink host
    enabled: true
    action: deny
    host_pattern: "evil.sink.test"
    message: Host denied
`
	dlpYAML := `
version: 1
enabled: true
scan_requests: true
scan_responses: true
scan_mcp: true
use_builtin_secret_rules: true
builtin_secret_action: deny
redact_responses: true
rules: []
`
	mcpYAML := `
version: 1
enabled: true
default_action: allow
pin_schemas: true
on_schema_change: deny
rules:
  - id: deny-wipe
    name: Block wipe tool
    enabled: true
    action: deny
    tool_pattern: '^wipe_'
    message: Wipe denied
`
	if err := mgr.LoadBundle(wt.ConfigBundle{
		Version:       1,
		PolicyPreset:  wt.PresetOff,
		NetworkPreset: wt.PresetCustom,
		NetworkFiles: []wt.NetworkFileDoc{
			{Name: wt.NetworkFileDomains, Kind: "domains", Content: domainsYAML},
			{Name: wt.NetworkFileDLP, Kind: "dlp", Content: dlpYAML},
			{Name: wt.NetworkFileMCP, Kind: "mcp", Content: mcpYAML},
		},
	}, false); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy, err := NewForwardProxy(ProxyOptions{
		Listen:  "127.0.0.1:0",
		Manager: mgr,
		Logger:  func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer proxy.Close(context.Background())

	proxyURL, _ := url.Parse("http://" + proxy.Addr())
	httpClient := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	defer httpClient.CloseIdleConnections()

	// 1. Allowed request forwards cleanly and strips internal X-Step23 headers.
	req, _ := http.NewRequest(http.MethodGet, upstream.URL+"/ok", nil)
	req.Header.Set(HeaderSessionID, "sess-proxy-1")
	req.Header.Set(HeaderRunID, "run-proxy-1")
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("GET /ok: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "hello world" {
		t.Fatalf("GET /ok: status=%d body=%q", resp.StatusCode, body)
	}
	if sawInternalHdr.Load() {
		t.Fatal("internal X-Step23 headers leaked upstream")
	}

	// 2. Denied path returns 403 WITHOUT hitting upstream and links alert to session/run.
	beforeHits := upstreamHits.Load()
	dreq, _ := http.NewRequest(http.MethodGet, upstream.URL+"/blocked/secret", nil)
	dreq.Header.Set(HeaderSessionID, "sess-proxy-1")
	dreq.Header.Set(HeaderRunID, "run-proxy-1")
	dresp, err := httpClient.Do(dreq)
	if err != nil {
		t.Fatalf("GET /blocked: %v", err)
	}
	dresp.Body.Close()
	if dresp.StatusCode != http.StatusForbidden || dresp.Header.Get("X-23Step-Watchtower") != "denied" {
		t.Fatalf("expected 403 denied, got status=%d hdr=%q", dresp.StatusCode, dresp.Header.Get("X-23Step-Watchtower"))
	}
	if upstreamHits.Load() != beforeHits {
		t.Fatal("denied request reached upstream")
	}
	api.mu.Lock()
	if len(api.createdAlerts) == 0 || api.createdAlerts[0].RunID != "run-proxy-1" || api.createdAlerts[0].SessionID != "sess-proxy-1" {
		t.Fatalf("expected alert linked to run/session, got %+v", api.createdAlerts)
	}
	api.mu.Unlock()

	// 3. Request DLP blocks outbound secret BEFORE hitting upstream.
	beforeHits = upstreamHits.Load()
	preq, _ := http.NewRequest(http.MethodPost, upstream.URL+"/ok", strings.NewReader("api_key="+fakeGH))
	presp, err := httpClient.Do(preq)
	if err != nil {
		t.Fatalf("POST secret: %v", err)
	}
	presp.Body.Close()
	if presp.StatusCode != http.StatusForbidden || upstreamHits.Load() != beforeHits {
		t.Fatalf("expected DLP request block (403, no upstream hit), status=%d hits_delta=%d", presp.StatusCode, upstreamHits.Load()-beforeHits)
	}

	// 4. Response DLP redacts secret in-place when redact_responses=true.
	lresp, err := httpClient.Get(upstream.URL + "/leak")
	if err != nil {
		t.Fatalf("GET /leak: %v", err)
	}
	lbody, _ := io.ReadAll(lresp.Body)
	lresp.Body.Close()
	if lresp.StatusCode != 200 || strings.Contains(string(lbody), fakeGH) {
		t.Fatalf("expected 200 redacted body without fakeGH, status=%d body=%q", lresp.StatusCode, lbody)
	}
	if lresp.Header.Get("X-23Step-Watchtower") != "redacted" {
		t.Fatalf("expected X-23Step-Watchtower: redacted header, got %q", lresp.Header.Get("X-23Step-Watchtower"))
	}

	// 5. Plain HTTP MCP JSON-RPC: tools/list pins schema; denied tools/call returns JSON-RPC -32003.
	mreq, _ := http.NewRequest(http.MethodPost, upstream.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	mreq.Header.Set("Content-Type", "application/json")
	mreq.Header.Set(HeaderMCPServer, "notes-srv")
	mresp, err := httpClient.Do(mreq)
	if err != nil {
		t.Fatalf("POST /mcp tools/list: %v", err)
	}
	mresp.Body.Close()
	if len(mgr.Pins().List()) != 1 {
		t.Fatalf("expected 1 pinned MCP tool after tools/list over HTTP proxy, got %d", len(mgr.Pins().List()))
	}

	beforeHits = upstreamHits.Load()
	wreq, _ := http.NewRequest(http.MethodPost, upstream.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wipe_all","arguments":{}}}`))
	wreq.Header.Set("Content-Type", "application/json")
	wreq.Header.Set(HeaderMCPServer, "notes-srv")
	wresp, err := httpClient.Do(wreq)
	if err != nil {
		t.Fatalf("POST /mcp wipe_all: %v", err)
	}
	wbody, _ := io.ReadAll(wresp.Body)
	wresp.Body.Close()
	if wresp.StatusCode != http.StatusForbidden || !strings.Contains(string(wbody), `"-32003"`) && !strings.Contains(string(wbody), `-32003`) {
		t.Fatalf("expected 403 JSON-RPC -32003 deny, status=%d body=%s", wresp.StatusCode, wbody)
	}
	if upstreamHits.Load() != beforeHits {
		t.Fatal("denied MCP call reached upstream")
	}
}

func TestForwardProxyHTTPSConnectAllowDenyAndAsk(t *testing.T) {
	var tlsHits atomic.Int32
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tlsHits.Add(1)
		_, _ = w.Write([]byte("tls-secret-tunnel-ok"))
	}))
	defer tlsSrv.Close()

	api := newFakeAPI()
	mgr := NewManager(ManagerOptions{
		Client:       api,
		StateDir:     t.TempDir(),
		PollInterval: 10 * time.Millisecond,
		Logger:       func(string, ...any) {},
	})
	setDomains := func(yamlCfg string) {
		t.Helper()
		if err := mgr.LoadBundle(wt.ConfigBundle{
			Version:       1,
			PolicyPreset:  wt.PresetOff,
			NetworkPreset: wt.PresetCustom,
			NetworkFiles:  []wt.NetworkFileDoc{{Name: wt.NetworkFileDomains, Kind: "domains", Content: yamlCfg}},
		}, false); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy, err := NewForwardProxy(ProxyOptions{
		Listen:  "127.0.0.1:0",
		Manager: mgr,
		Logger:  func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer proxy.Close(context.Background())

	proxyURL, _ := url.Parse("http://" + proxy.Addr())
	newClient := func() *http.Client {
		pool := x509.NewCertPool()
		pool.AddCert(tlsSrv.Certificate())
		return &http.Client{
			Transport: &http.Transport{
				Proxy:           http.ProxyURL(proxyURL),
				TLSClientConfig: &tls.Config{RootCAs: pool},
			},
			Timeout: 5 * time.Second,
		}
	}

	// 1. Raw CONNECT allow tunnels TLS without any local MITM CA.
	setDomains("version: 1\nenabled: true\ndefault_action: allow\nrules: []\n")
	resp, err := newClient().Get(tlsSrv.URL + "/ping")
	if err != nil {
		t.Fatalf("CONNECT allow failed: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "tls-secret-tunnel-ok" {
		t.Fatalf("CONNECT allow body=%q status=%d", b, resp.StatusCode)
	}
	if proxy.CACertPath() != "" {
		t.Fatal("raw CONNECT tunnel must not generate a local CA")
	}

	// 2. Raw CONNECT deny rejects BEFORE dialing upstream (403).
	setDomains("version: 1\nenabled: true\ndefault_action: deny\nrules: []\n")
	beforeHits := tlsHits.Load()
	conn, err := net.DialTimeout("tcp", proxy.Addr(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(tlsSrv.URL)
	_, _ = io.WriteString(conn, "CONNECT "+u.Host+" HTTP/1.1\r\nHost: "+u.Host+"\r\n\r\n")
	cResp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	conn.Close()
	if err != nil {
		t.Fatalf("read CONNECT deny response: %v", err)
	}
	if cResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on CONNECT deny, got %d", cResp.StatusCode)
	}
	if tlsHits.Load() != beforeHits {
		t.Fatal("denied CONNECT dialed upstream")
	}

	// 3. CONNECT ASK approved_downvoted succeeds and tunnels TLS cleanly!
	api.mu.Lock()
	api.pollStatuses = []string{wt.StatusApprovedDownvoted}
	api.pollIdx = 0
	api.mu.Unlock()
	setDomains("version: 1\nenabled: true\ndefault_action: ask\nrules: []\n")
	resp, err = newClient().Get(tlsSrv.URL + "/after-approve")
	if err != nil {
		t.Fatalf("CONNECT ask approved_downvoted failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 after CONNECT approval, got %d", resp.StatusCode)
	}
}

func TestOptInLocalCAAndMITMInterception(t *testing.T) {
	stateDir := t.TempDir()
	ca1, err := EnsureLocalCA(stateDir)
	if err != nil {
		t.Fatalf("EnsureLocalCA: %v", err)
	}
	certInfo, err := os.Stat(ca1.CertPath)
	if err != nil {
		t.Fatal(err)
	}
	keyInfo, err := os.Stat(ca1.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if certInfo.Mode().Perm() != 0o644 {
			t.Fatalf("CA cert mode = %o, want 0644", certInfo.Mode().Perm())
		}
		if keyInfo.Mode().Perm() != 0o600 {
			t.Fatalf("CA key mode = %o, want 0600", keyInfo.Mode().Perm())
		}
	}
	// Reloading reuses the same CA certificate.
	ca2, err := EnsureLocalCA(stateDir)
	if err != nil || ca2.Cert.SerialNumber.Cmp(ca1.Cert.SerialNumber) != 0 {
		t.Fatalf("expected existing CA reused on reload, err=%v", err)
	}

	// End-to-end MITM HTTPS CONNECT inspects path and redacts response secret.
	fakeGH := "ghp_" + "1234567890abcdefghijklmnopqrstuvwxyzABCD"
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret=" + fakeGH))
	}))
	defer tlsSrv.Close()

	mgr := NewManager(ManagerOptions{StateDir: stateDir, Logger: func(string, ...any) {}})
	if err := mgr.LoadBundle(wt.ConfigBundle{
		Version:       1,
		PolicyPreset:  wt.PresetOff,
		NetworkPreset: wt.PresetCustom,
		NetworkFiles: []wt.NetworkFileDoc{
			{Name: wt.NetworkFileDomains, Kind: "domains", Content: "version: 1\nenabled: true\ndefault_action: allow\nrules:\n  - id: deny-secret-path\n    name: Deny path\n    enabled: true\n    action: deny\n    host_pattern: 127.0.0.1\n    path_pattern: '^/forbidden'\n"},
			{Name: wt.NetworkFileDLP, Kind: "dlp", Content: "version: 1\nenabled: true\nscan_responses: true\nuse_builtin_secret_rules: true\nbuiltin_secret_action: deny\nredact_responses: true\nrules: []\n"},
		},
	}, false); err != nil {
		t.Fatal(err)
	}

	upPool := x509.NewCertPool()
	upPool.AddCert(tlsSrv.Certificate())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy, err := NewForwardProxy(ProxyOptions{
		Listen:    "127.0.0.1:0",
		ForceMITM: true,
		StateDir:  stateDir,
		Manager:   mgr,
		UpstreamTransport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: &tls.Config{RootCAs: upPool},
		},
		Logger: func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer proxy.Close(context.Background())

	clientPool := x509.NewCertPool()
	clientPool.AppendCertsFromPEM(ca1.CertPEM)
	proxyURL, _ := url.Parse("http://" + proxy.Addr())
	cl := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: clientPool},
		},
		Timeout: 5 * time.Second,
	}

	// Path rule inside decrypted HTTPS CONNECT denies with 403.
	fResp, err := cl.Get(tlsSrv.URL + "/forbidden")
	if err != nil {
		t.Fatalf("MITM GET /forbidden: %v", err)
	}
	fResp.Body.Close()
	if fResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on MITM path rule, got %d", fResp.StatusCode)
	}

	// Allowed path inside MITM HTTPS redacts secret from decrypted response.
	okResp, err := cl.Get(tlsSrv.URL + "/allowed")
	if err != nil {
		t.Fatalf("MITM GET /allowed: %v", err)
	}
	body, _ := io.ReadAll(okResp.Body)
	okResp.Body.Close()
	if okResp.StatusCode != 200 || strings.Contains(string(body), fakeGH) {
		t.Fatalf("expected 200 redacted MITM response, status=%d body=%q", okResp.StatusCode, body)
	}
}
