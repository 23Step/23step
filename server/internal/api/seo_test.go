package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestAppRobotsTxtAndNoIndexHeaders(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   testOwner,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	res, err := http.Get(ts.URL + "/robots.txt")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /robots.txt = %d, want 200", res.StatusCode)
	}
	body := string(bodyBytes)
	for _, want := range []string{"User-agent: *", "Allow: /s/", "Allow: /c/", "Disallow: /app/", "Disallow: /auth/", "Disallow: /mcp"} {
		if !strings.Contains(body, want) {
			t.Errorf("/robots.txt missing %q:\n%s", want, body)
		}
	}

	appRes, err := http.Get(ts.URL + "/app")
	if err != nil {
		t.Fatal(err)
	}
	appRes.Body.Close()
	if got := appRes.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("GET /app X-Robots-Tag = %q, want %q", got, "noindex, nofollow")
	}
}

func TestStepPageOpenGraphAndRobotsByVisibility(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   testOwner,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	_, shareID := seedStep(t, ts)

	// Private step viewed by owner must be marked noindex and omit Open Graph tags.
	privRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", testOwner)
	privBodyBytes, _ := io.ReadAll(privRes.Body)
	privRes.Body.Close()
	if privRes.StatusCode != http.StatusOK {
		t.Fatalf("GET private /s/%s = %d", shareID, privRes.StatusCode)
	}
	if got := privRes.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("private step X-Robots-Tag = %q, want noindex, nofollow", got)
	}
	privHTML := string(privBodyBytes)
	if !strings.Contains(privHTML, `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("private step missing robots noindex meta")
	}
	if strings.Contains(privHTML, `property="og:title"`) {
		t.Errorf("private step should not emit og:title")
	}

	// Switch to public and fetch anonymously: should emit Open Graph + Twitter tags and no noindex.
	patchRes := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"public"}`, testOwner)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("PATCH public = %d", patchRes.StatusCode)
	}

	pubRes, err := http.Get(ts.URL + "/s/" + shareID)
	if err != nil {
		t.Fatal(err)
	}
	pubBodyBytes, _ := io.ReadAll(pubRes.Body)
	pubRes.Body.Close()
	if pubRes.StatusCode != http.StatusOK {
		t.Fatalf("GET public /s/%s = %d", shareID, pubRes.StatusCode)
	}
	if got := pubRes.Header.Get("X-Robots-Tag"); got != "" {
		t.Fatalf("public step X-Robots-Tag = %q, want empty", got)
	}
	pubHTML := string(pubBodyBytes)
	for _, want := range []string{
		`<meta property="og:site_name" content="23step">`,
		`<meta property="og:title" content="`,
		`<meta property="og:description" content="`,
		`<meta property="og:url" content="`,
		`/s/` + shareID + `/preview-thumb?w=1440`,
		`<meta name="twitter:card" content="summary_large_image">`,
		`<link rel="canonical" href="`,
	} {
		if !strings.Contains(pubHTML, want) {
			t.Errorf("public step HTML missing %q", want)
		}
	}
	if strings.Contains(pubHTML, `content="noindex`) {
		t.Errorf("public step HTML should not contain noindex")
	}
}

func TestPublicLastLookDocOpenGraphAndPrivateNoIndex(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail:   testOwner,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	shareID, err := contract.NewShareID()
	if err != nil {
		t.Fatal(err)
	}
	doc := tenant.LastLookDocument{
		OrgID:           ownerP.OrgID,
		SessionID:       "sess-seo-lastlook-1",
		SessionRevision: 1,
		ShareID:         shareID,
		OwnerEmail:      testOwner,
		Visibility:      contract.VisPublic,
		Discoverability: contract.DiscOrg,
		Status:          tenant.LastLookStatusReady,
		Title:           "Fix Mobile Session Drawer",
		Verdict:         "Safe to merge",
		Markdown:        "# Fix Mobile Session Drawer\n",
		SectionsJSON:    `{"verdict_reason":"All mobile layout checks passed."}`,
	}
	if err := srv.accounts.UpsertLastLookDocument(ctx, doc); err != nil {
		t.Fatal(err)
	}

	res, err := http.Get(ts.URL + "/c/" + shareID)
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /c/%s = %d", shareID, res.StatusCode)
	}
	if got := res.Header.Get("X-Robots-Tag"); got != "" {
		t.Fatalf("public lastlook X-Robots-Tag = %q, want empty", got)
	}
	htmlBody := string(bodyBytes)
	for _, want := range []string{
		`<meta property="og:title" content="Fix Mobile Session Drawer · LastLook · 23step">`,
		`<meta property="og:description" content="All mobile layout checks passed.">`,
		`<meta property="og:image" content="https://23step.com/og-image.png">`,
		`<meta name="twitter:card" content="summary_large_image">`,
		`<link rel="canonical" href="` + ts.URL + `/c/` + shareID + `">`,
	} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("public lastlook HTML missing %q", want)
		}
	}

	// Update LastLook doc to private with active org subscription: authenticated view should render the doc with noindex.
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID: ownerP.OrgID, PluginID: tenant.PluginLastLook, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	doc.Visibility = contract.VisPrivate
	if err := srv.accounts.UpsertLastLookDocument(ctx, doc); err != nil {
		t.Fatal(err)
	}
	privRes := sessionReq(t, http.MethodGet, ts.URL+"/c/"+shareID, "", testOwner)
	privBodyBytes, _ := io.ReadAll(privRes.Body)
	privRes.Body.Close()
	if privRes.StatusCode != http.StatusOK {
		t.Fatalf("GET private /c/%s = %d", shareID, privRes.StatusCode)
	}
	if got := privRes.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("private lastlook X-Robots-Tag = %q, want noindex, nofollow", got)
	}
	privLastLookHTML := string(privBodyBytes)
	if !strings.Contains(privLastLookHTML, `<title>Fix Mobile Session Drawer · LastLook</title>`) {
		t.Errorf("expected private lastlook doc page, did not find title")
	}
	if !strings.Contains(privLastLookHTML, `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("private lastlook missing robots noindex meta")
	}
	if strings.Contains(privLastLookHTML, `property="og:title"`) {
		t.Errorf("private lastlook should not emit og:title")
	}
}
