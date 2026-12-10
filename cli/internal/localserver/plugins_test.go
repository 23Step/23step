package localserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocalPluginsPageAndNavigation(t *testing.T) {
	srv, err := New(Config{
		DataDir:   t.TempDir(),
		RedactPII: true,
		Version:   "test-local",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. GET /app/plugins renders Cloud & Self-Host upsell cards with active Plugins nav tab.
	resp, err := http.Get(ts.URL + "/app/plugins")
	if err != nil {
		t.Fatalf("GET /app/plugins: %v", err)
	}
	html := string(readAllClose(t, resp.Body))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/plugins status=%d body=%s", resp.StatusCode, html)
	}
	for _, want := range []string{
		`<title>Plugins — 23step Local</title>`,
		`href="/app/plugins" aria-current="page"`,
		`data-local-plugins-page="1"`,
		`data-plugins-tier="cloud"`,
		`data-plugins-tier="selfhost"`,
		`data-plugins-catalog="1"`,
		`https://app.23step.com/auth/start`,
		`https://23step.com/marketplace`,
		`https://23step.com/pricing`,
		`https://open.23step.com/#self-host`,
		`https://github.com/23Step/23step`,
		`ghcr.io/23step/23step:latest`,
		`ghcr.io/23step/23step-ee`,
		`23step login --api http://localhost:8080`,
		`All 12 live 1st-party AI plugins`,
		`Watchtower`,
		`LastLook (BYOK)`,
		`CodeStamp`,
		`<strong>ADR</strong>`,
		`Architecture Decision Records`,
		`<strong>Polygraph</strong>`,
		`<strong>Skilled</strong>`,
		`<strong>Attest</strong>`,
		`Kubernetes`,
		`Cloud Badge Relay`,
		`href="/app/watchtower"`,
		`href="/app/sessions"`,
		`href="/app/settings"`,
		localAssetURL("viewer.css"),
		localAssetURL("nav.js"),
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /app/plugins missing %q", want)
		}
	}
	for _, stale := range []string{
		`architecture wiki sync`,
		`All 11+`,
		`>Lore<`,
		`free CodeStamp`,
		`Free · 0 cr`,
	} {
		if strings.Contains(html, stale) {
			t.Errorf("GET /app/plugins still contains stale copy %q", stale)
		}
	}

	// 2. All other local top-level pages expose the Plugins nav tab.
	for _, p := range []string{"/app/dashboard", "/app/sessions", "/app/runs", "/app/launch", "/app/watchtower", "/app/settings"} {
		r, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		pageHTML := string(readAllClose(t, r.Body))
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", p, r.StatusCode)
		}
		if !strings.Contains(pageHTML, `<a href="/app/plugins">Plugins</a>`) {
			t.Errorf("GET %s missing Plugins nav link", p)
		}
	}
}

func TestLocalPluginsPageRespectsAuthToken(t *testing.T) {
	srv, err := New(Config{
		DataDir: t.TempDir(),
		Token:   "local-plugins-secret",
		Version: "test-local",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	unauth, err := http.Get(ts.URL + "/app/plugins")
	if err != nil {
		t.Fatalf("GET /app/plugins unauth: %v", err)
	}
	_ = readAllClose(t, unauth.Body)
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when token configured, got %d", unauth.StatusCode)
	}

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/app/plugins", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer local-plugins-secret")
	authed, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /app/plugins authed: %v", err)
	}
	body := string(readAllClose(t, authed.Body))
	if authed.StatusCode != http.StatusOK || !strings.Contains(body, `data-local-plugins-page="1"`) {
		t.Fatalf("expected 200 plugins page with bearer token, got status=%d", authed.StatusCode)
	}
}
