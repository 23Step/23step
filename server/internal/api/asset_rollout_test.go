package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestInlineAssetsOnlyWhileRolloutWindowIsOpen(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	const none, rolling = `{}`, `{"base":"rev-aaaa111","target":"rev-bbbb222","pct":10}`
	// server reads the state at now. An empty body is a missing object.
	server := func(body string) *Server {
		s := &Server{revisionTag: "rev-bbbb222", serveApp: true, distDir: t.TempDir(), rollout: &rolloutCache{}}
		if body != "" {
			publishRollout(t, s.distDir, body)
		}
		s.rolloutAt(ctx, now)
		return s
	}
	withPct := func(pct string) string { return strings.Replace(rolling, "10", pct, 1) }
	edited := func(s *Server, edit func(*Server)) *Server { edit(s); return s }
	for name, c := range map[string]struct {
		srv   *Server
		after time.Duration
		want  bool
	}{
		"announced":              {server(withPct("0")), 0, true},
		"rolling out":            {server(rolling), 0, true},
		"75 percent":             {server(withPct("75")), 0, true},
		"completing":             {server(withPct("100")), 0, true},
		"base revision too":      {edited(server(rolling), func(s *Server) { s.revisionTag = "rev-aaaa111" }), 0, true},
		"emergency deploy in it": {edited(server(rolling), func(s *Server) { s.revisionTag = "rev-cccc333" }), 0, true},
		"ended or never started": {server(none), 0, false},
		"never published":        {server(""), 0, true},
		"malformed":              {server(`{"pct":`), 0, true},
		"api or mcp service":     {edited(server(none), func(s *Server) { s.serveApp = false }), 0, true},
		"local":                  {&Server{}, 0, false},
		"local with app host":    {&Server{serveApp: true}, 0, false},
		"rollout just published": {edited(server(none), func(s *Server) { publishRollout(t, s.distDir, rolling) }), rolloutStateTTL, true},
		"rollout just cleared":   {edited(server(rolling), func(s *Server) { publishRollout(t, s.distDir, none) }), rolloutStateTTL, false},
		// Another request is still reading, so this one has only the old state.
		"outdated during a read": {edited(server(none), func(s *Server) { s.rollout.refresh.Lock() }), rolloutStateFresh + time.Millisecond, true},
		"reads now fail":         {edited(server(none), func(s *Server) { publishRollout(t, s.distDir, "x") }), rolloutStateFresh + time.Millisecond, true},
	} {
		if got := c.srv.inlineAssets(ctx, now.Add(c.after)); got != c.want {
			t.Errorf("%s: inline %v, want %v", name, got, c.want)
		}
	}
	// deploy-env.sh leaves this long between announcing a rollout and splitting traffic.
	if rolloutStateFresh >= 15*time.Second {
		t.Fatalf("rolloutStateFresh %s must stay below 15s rollout announcement window", rolloutStateFresh)
	}
	for _, libPath := range []string{"../../deploy/lib.sh", "../../../../web-app/deploy/lib.sh"} {
		if raw, err := os.ReadFile(libPath); err == nil {
			if !strings.Contains(string(raw), "STEP23_ROLLOUT_VISIBLE_SEC:-15}") {
				t.Fatalf("%s missing STEP23_ROLLOUT_VISIBLE_SEC:-15} guard", libPath)
			}
			break
		}
	}
	for name, a := range pageAssets {
		if strings.Contains(strings.ToLower(string(a.raw)), "</script") || strings.Contains(strings.ToLower(string(a.raw)), "</style") {
			t.Fatalf("%s would end its inline element early", name)
		}
	}
}

// rolloutPair is a new revision, mid-rollout, in front of an old one that has
// no asset route. Pages always come from the new one and asset requests always
// land on the old one, which is the worst case of a traffic split.
func rolloutPair(t *testing.T) (*httptest.Server, *Server, *[]string) {
	t.Helper()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember, GoogleClient: "test-client.apps.googleusercontent.com",
		DistDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.revisionTag, srv.serveApp = "rev-bbbb222", true
	// The state carries no URLs, so every user is served here whatever their cohort.
	publishRollout(t, srv.distDir, `{"base":"rev-aaaa111","target":"rev-bbbb222","pct":50}`, srv)
	next := srv.Handler()
	var missed []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, assetPathPrefix) {
			missed = append(missed, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"unauthorized"}`)
			return
		}
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	return ts, srv, &missed
}

func TestPagesMidRolloutCarryTheirAssets(t *testing.T) {
	ts, srv, _ := rolloutPair(t)
	_, shareID := seedStep(t, ts)
	if res := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"public"}`, testOwner); res.StatusCode != http.StatusOK {
		t.Fatalf("make public %d %s", res.StatusCode, readBody(t, res))
	}
	get := func(path string, signedIn bool) string {
		t.Helper()
		_, body := rawGet(t, ts.URL+path, "identity", func(r *http.Request) {
			r.Header.Set("Accept", "text/html")
			if signedIn {
				r.AddCookie(stepCookie(testOwner))
			}
		})
		return string(body)
	}
	type page struct {
		path     string
		signedIn bool
		assets   []string
	}
	pages := []page{
		{"/s/" + shareID, true, []string{"app.css", "nav.js", "step.js"}},
		{"/s/" + shareID, false, []string{"app.css", "step.js"}}, // public link
		{"/app/runs", true, []string{"app.css", "nav.js", "runs.js"}},
		{"/app/sessions", true, []string{"app.css", "nav.js", "runs.js"}},
		{"/app/dashboard", true, []string{"app.css", "nav.js"}},
		{"/app/account", true, []string{"app.css", "nav.js"}},
		{"/app/billing", true, []string{"app.css", "nav.js"}},
		{"/app/billing/enterprise", true, []string{"app.css", "nav.js"}},
		{"/demo", false, []string{"app.css"}},
		{"/demo", true, []string{"app.css", "nav.js"}},
		{"/?error=access_denied", false, []string{"app.css"}}, // sign-in page
	}
	for _, p := range pages {
		html := get(p.path, p.signedIn)
		if strings.Contains(html, assetPathPrefix) {
			t.Fatalf("%s signed in %v still requests an asset", p.path, p.signedIn)
		}
		for _, name := range p.assets {
			if strings.Count(html, assetText(t, name)) != 1 {
				t.Fatalf("%s signed in %v carries %s %d times", p.path, p.signedIn, name, strings.Count(html, assetText(t, name)))
			}
		}
	}
	res, body := rawGet(t, ts.URL+"/s/"+shareID, "br", func(r *http.Request) { r.AddCookie(stepCookie(testOwner)); r.Header.Set("Accept", "text/html") })
	if res.Header.Get("Content-Encoding") != "br" || !strings.Contains(string(decodeBody(t, "br", body)), assetText(t, "step.js")) {
		t.Fatalf("inlined page encoding %q", res.Header.Get("Content-Encoding"))
	}

	// Once the rollout ends the same server links its assets again.
	publishRollout(t, srv.distDir, `{}`, srv)
	for _, p := range pages {
		if html := get(p.path, p.signedIn); !strings.Contains(html, stylesheetLink) || strings.Contains(html, assetText(t, "app.css")) {
			t.Fatalf("%s signed in %v still inlines after the rollout", p.path, p.signedIn)
		}
	}
}

// The viewer works in a browser when every asset request would fail.
func TestViewerWorksMidRolloutInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts, srv, missed := rolloutPair(t)
	_, shareID := seedStep(t, ts)
	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL})
	load := func() {
		t.Helper()
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + shareID})
		time.Sleep(600 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `document.readyState === "complete"`)
	}
	const state = `[!!window.__step, !!window.__step23Live, getComputedStyle(document.body).backgroundColor].join()`
	load()
	waitJS(t, ws, `!!window.__step`)
	if got := evalJS(t, ws, state); got != "true,true,rgb(11, 15, 23)" || len(*missed) != 0 {
		t.Fatalf("viewer mid-rollout %s, asset requests %v", got, *missed)
	}
	evalJS(t, ws, `(function(){ window.__step.setView("text"); return ""; })()`)
	waitJS(t, ws, `document.querySelectorAll("#textlist > .text-entry").length > 0`)

	// Without the guard the same split breaks the page, so this test can fail.
	publishRollout(t, srv.distDir, `{}`, srv)
	load()
	if got := evalJS(t, ws, state); strings.HasPrefix(got, "true") || len(*missed) == 0 {
		t.Fatalf("expected the unguarded page to break: %s, asset requests %v", got, *missed)
	}
}
