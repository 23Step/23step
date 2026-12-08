package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
)

func assetText(t *testing.T, name string) string {
	t.Helper()
	a := pageAssets[name]
	if a == nil {
		t.Fatalf("no asset %s", name)
	}
	return string(a.raw)
}

func rawGet(t *testing.T, target, acceptEncoding string, edit func(*http.Request)) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	// An explicit Accept-Encoding stops the transport from decoding the body.
	req.Header.Set("Accept-Encoding", acceptEncoding)
	if edit != nil {
		edit(req)
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, body
}

func decodeBody(t *testing.T, enc string, body []byte) []byte {
	t.Helper()
	var rd io.Reader = bytes.NewReader(body)
	switch enc {
	case "br":
		rd = brotli.NewReader(rd)
	case "gzip":
		gz, err := gzip.NewReader(rd)
		if err != nil {
			t.Fatal(err)
		}
		rd = gz
	case "":
	default:
		t.Fatalf("unexpected encoding %q", enc)
	}
	out, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAssetsAreHashedCachedAndCompressed(t *testing.T) {
	ts := newTestServer(t)
	for name, a := range pageAssets {
		target := ts.URL + assetURL(name)
		for accept, wantEnc := range map[string]string{
			"gzip, deflate, br": "br", "gzip": "gzip", "br;q=0, gzip": "gzip", "identity": "", "br;q=0,gzip;q=0": "",
		} {
			// No token and no cookie: the assets are public.
			res, body := rawGet(t, target, accept, nil)
			if res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != wantEnc {
				t.Fatalf("%s accept %q: %d enc %q want %q", name, accept, res.StatusCode, res.Header.Get("Content-Encoding"), wantEnc)
			}
			if got := decodeBody(t, wantEnc, body); !bytes.Equal(got, a.raw) {
				t.Fatalf("%s accept %q decoded to %d bytes, want %d", name, accept, len(got), len(a.raw))
			}
			if wantEnc != "" && len(body)*2 > len(a.raw) {
				t.Fatalf("%s %s is %d of %d bytes", name, wantEnc, len(body), len(a.raw))
			}
			if res.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" || res.Header.Get("Vary") != "Accept-Encoding" || res.Header.Get("Content-Type") != a.ctype {
				t.Fatalf("%s headers %v", name, res.Header)
			}
			etag := res.Header.Get("ETag")
			again, body := rawGet(t, target, accept, func(r *http.Request) { r.Header.Set("If-None-Match", "W/"+etag) })
			if etag == "" || again.StatusCode != http.StatusNotModified || len(body) != 0 {
				t.Fatalf("%s revalidate %q: %d with %d bytes", name, etag, again.StatusCode, len(body))
			}
		}
	}
	for _, bad := range []string{"app.css", "app..css", "nope.0123456789abcdef.js", "app.0123456789abcdeg.css", "../nav.go", ""} {
		res, _ := rawGet(t, ts.URL+assetPathPrefix+bad, "identity", nil)
		if res.StatusCode == http.StatusOK {
			t.Fatalf("%q served", bad)
		}
	}
	stale := ts.URL + assetPathPrefix + "app.0123456789abcdef.css"
	res, _ := rawGet(t, stale, "identity", nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("stale hash %d %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
}

// Mid-rollout, a page from one revision can ask another for its assets.
func TestAssetFromOtherRevision(t *testing.T) {
	const wanted = assetPathPrefix + "app.0123456789abcdef.css"
	var sawCookie, sawHop bool
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawCookie = sawCookie || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != ""
		sawHop = r.Header.Get(revHopHeader) != ""
		if r.URL.Path != wanted {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("Set-Cookie", "leak=1")
		_, _ = io.WriteString(w, "body{color:red}")
	}))
	t.Cleanup(peer.Close)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
		RevisionTag: "rev-self", RevisionURLs: "rev-peer=" + peer.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	withCookie := func(r *http.Request) { r.AddCookie(stepCookie(testOwner)) }
	res, body := rawGet(t, ts.URL+wanted, "identity", withCookie)
	if res.StatusCode != http.StatusOK || string(body) != "body{color:red}" || !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("peer asset %d %q %v", res.StatusCode, body, res.Header)
	}
	if sawCookie || !sawHop || res.Header.Get("Set-Cookie") != "" {
		t.Fatalf("peer saw cookie=%v hop=%v, relayed Set-Cookie %q", sawCookie, sawHop, res.Header.Get("Set-Cookie"))
	}
	// A hash no revision has falls back to this build, uncached.
	res, body = rawGet(t, ts.URL+assetPathPrefix+"app.fedcba9876543210.css", "identity", withCookie)
	if res.StatusCode != http.StatusOK || string(body) != assetText(t, "app.css") || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("fallback %d %d bytes %q", res.StatusCode, len(body), res.Header.Get("Cache-Control"))
	}
	// A hop never hops again.
	res, _ = rawGet(t, ts.URL+wanted, "identity", func(r *http.Request) { r.Header.Set(revHopHeader, "1") })
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("hop %d", res.StatusCode)
	}
	if peers := srv.assetPeers(context.Background()); len(peers) != 1 || peers[0].Host != mustHost(t, peer.URL) {
		t.Fatalf("peers %v", peers)
	}
}

func mustHost(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func TestPagesLinkAssetsAndCompress(t *testing.T) {
	ts := newTestServer(t)
	_, shareID := seedStep(t, ts)
	signedIn := func(r *http.Request) {
		r.AddCookie(stepCookie(testOwner))
		r.Header.Set("Accept", "text/html")
	}
	for path, scripts := range map[string][]string{
		"/s/" + shareID: {navScript, stepScript},
		"/app/runs":     {navScript, stepsPreviewScript},
		"/app/sessions": {navScript, stepsPreviewScript},
	} {
		plain, plainBody := rawGet(t, ts.URL+path, "identity", signedIn)
		if plain.StatusCode != http.StatusOK || plain.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s %d %q", path, plain.StatusCode, plain.Header.Get("Content-Encoding"))
		}
		page := string(plainBody)
		if !strings.Contains(page, appHeadLinks) || strings.Contains(page, "@font-face") || strings.Contains(page, "__APP_") {
			t.Fatalf("%s does not link app.css, or still inlines it", path)
		}
		prev := -1
		for _, tag := range scripts {
			at := strings.Index(page, tag)
			if at <= prev {
				t.Fatalf("%s: %s missing or out of order", path, tag)
			}
			prev = at
		}
		csp := plain.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "style-src 'self'") || !strings.Contains(csp, "script-src 'self'") {
			t.Fatalf("%s CSP blocks its own assets: %s", path, csp)
		}
		for _, enc := range []string{"br", "gzip"} {
			res, body := rawGet(t, ts.URL+path, enc, signedIn)
			if res.Header.Get("Content-Encoding") != enc || !strings.Contains(res.Header.Get("Vary"), "Accept-Encoding") || len(body)*2 > len(plainBody) {
				t.Fatalf("%s %s: enc %q vary %q %d of %d bytes", path, enc, res.Header.Get("Content-Encoding"), res.Header.Get("Vary"), len(body), len(plainBody))
			}
			if !strings.Contains(string(decodeBody(t, enc, body)), `class="site-footer"`) {
				t.Fatalf("%s %s lost the footer", path, enc)
			}
		}
	}
	res, body := rawGet(t, ts.URL+"/s/"+shareID+".json", "gzip", signedIn)
	if res.Header.Get("Content-Encoding") != "gzip" || !strings.Contains(string(decodeBody(t, "gzip", body)), shareID) {
		t.Fatalf("run json enc %q", res.Header.Get("Content-Encoding"))
	}
	// Pages that can show a credential are not compressed.
	for _, path := range []string{"/app/account", "/app/organization", "/app/billing", "/app/settings"} {
		res, _ := rawGet(t, ts.URL+path, "br, gzip", signedIn)
		if res.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s is compressed", path)
		}
	}
}
