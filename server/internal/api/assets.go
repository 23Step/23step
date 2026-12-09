package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/andybalholm/brotli"
)

// Shared open-source viewer assets (CSS, step player, runs list, live widget)
// live in github.com/23Step/23step/cli/pkg/viewer. Cloud-only extensions and
// commercial UI stay isolated under assets/ and are composed onto the shared
// core at load time so every page still ships a single content-hashed file.
//
//go:embed assets/cloud.css assets/nav_cloud_pre.js assets/nav_cloud_post.js assets/runs_cloud.js assets/step_cloud.js assets/plugin_collab.js assets/support_chat.js assets/onboarding_wizard.js
var assetFS embed.FS

//go:embed assets/pr_lastlook_preview.webp
var prLastLookPreviewWebP []byte

// Blue 23step.com brand mark and favicon served for STEP23_EDITION=cloud.
// Self-hosted editions (oss, enterprise) serve the emerald open.23step.com
// assets from github.com/23Step/23step/cli/pkg/viewer.
//
//go:embed assets/mark_cloud.png
var cloudMarkPNG []byte

//go:embed assets/favicon_cloud.png
var cloudFaviconPNG []byte

const (
	assetPathPrefix = "/app/assets/"
	assetHashLen    = 16

	// Each asset is encoded once per process. Level 9 takes about 35ms for all
	// of them. Level 11 is 9% smaller and takes 700ms, which a cold start pays.
	assetBrotliLevel = 9
)

// pageAsset is one embedded file and its encodings. The encodings are built on
// first use, or ahead of it by warmAssets.
type pageAsset struct {
	name  string // "app.css"
	ctype string
	hash  string
	raw   []byte

	encodeOnce sync.Once
	br, gz     []byte
}

var pageAssets = loadPageAssets()

func readCloudAsset(name string) []byte {
	b, err := assetFS.ReadFile("assets/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

func joinAssetParts(parts ...[]byte) []byte {
	var buf bytes.Buffer
	for i, p := range parts {
		if i > 0 {
			buf.WriteByte('\n')
		}
		buf.Write(p)
	}
	return buf.Bytes()
}

func loadPageAssets() map[string]*pageAsset {
	composed := []struct {
		name  string
		ctype string
		raw   []byte
	}{
		{
			name:  "app.css",
			ctype: "text/css; charset=utf-8",
			raw:   joinAssetParts(viewer.CoreCSS, readCloudAsset("cloud.css")),
		},
		{
			name:  "nav.js",
			ctype: "text/javascript; charset=utf-8",
			raw:   joinAssetParts(readCloudAsset("nav_cloud_pre.js"), viewer.NavJS, readCloudAsset("nav_cloud_post.js")),
		},
		{
			name:  "runs.js",
			ctype: "text/javascript; charset=utf-8",
			raw:   joinAssetParts(readCloudAsset("runs_cloud.js"), viewer.RunsJS),
		},
		{
			name:  "step.js",
			ctype: "text/javascript; charset=utf-8",
			raw:   joinAssetParts(readCloudAsset("step_cloud.js"), viewer.StepJS),
		},
		{
			name:  "watchtower.css",
			ctype: "text/css; charset=utf-8",
			raw:   viewer.WatchtowerCSS,
		},
		{
			name:  "watchtower.js",
			ctype: "text/javascript; charset=utf-8",
			raw:   viewer.WatchtowerJS,
		},
		{
			name:  "plugin_collab.js",
			ctype: "text/javascript; charset=utf-8",
			raw:   readCloudAsset("plugin_collab.js"),
		},
		{
			name:  "support_chat.js",
			ctype: "text/javascript; charset=utf-8",
			raw:   readCloudAsset("support_chat.js"),
		},
		{
			name:  "onboarding_wizard.js",
			ctype: "text/javascript; charset=utf-8",
			raw:   readCloudAsset("onboarding_wizard.js"),
		},
	}
	out := make(map[string]*pageAsset, len(composed))
	for _, spec := range composed {
		sum := sha256.Sum256(spec.raw)
		out[spec.name] = &pageAsset{
			name:  spec.name,
			ctype: spec.ctype,
			hash:  hex.EncodeToString(sum[:])[:assetHashLen],
			raw:   spec.raw,
		}
	}
	return out
}

// assetURL is the hashed path for an embedded asset: /app/assets/app.<hash>.css.
func assetURL(name string) string {
	a := pageAssets[name]
	ext := path.Ext(name)
	return assetPathPrefix + strings.TrimSuffix(name, ext) + "." + a.hash + ext
}

// Tags for the assets. Scripts are deferred: they run in document order once
// the page has parsed, so nav.js still runs before step.js.
var (
	stylesheetLink = `<link rel="stylesheet" href="` + assetURL("app.css") + `">`

	appHeadLinks = `<link rel="preload" href="/app/font/inter-latin.woff2" as="font" type="font/woff2" crossorigin>` + stylesheetLink

	// navScript drives the account menu and the live agent dock.
	navScript = `<script defer src="` + assetURL("nav.js") + `"></script>`

	// stepsPreviewScript drives the runs and sessions lists.
	stepsPreviewScript = `<script defer src="` + assetURL("runs.js") + `"></script>`

	// stepScript is the step player. Its tag follows the run payload, so the
	// head preloads it rather than waiting for the payload to arrive.
	stepScript        = `<script defer src="` + assetURL("step.js") + `"></script>`
	stepScriptPreload = `<link rel="preload" href="` + assetURL("step.js") + `" as="script">`

	// pluginCollabAssetScript drives inline text commenting, image/diagram drawing,
	// and task/discussion collaboration across Session Marketplace plugin pages.
	pluginCollabAssetScript = `<script defer src="` + assetURL("plugin_collab.js") + `"></script>`

	// supportChatScript mounts the AI customer support chat widget.
	// It makes zero network requests until a customer actually sends a message.
	supportChatScript = `<script defer src="` + assetURL("support_chat.js") + `"></script>`

	// onboardingWizardScript drives the first-login multi-tab interactive tooltip tour.
	onboardingWizardScript = `<script defer src="` + assetURL("onboarding_wizard.js") + `"></script>`
)

func (a *pageAsset) encode() {
	a.encodeOnce.Do(func() {
		var br bytes.Buffer
		bw := brotli.NewWriterLevel(&br, assetBrotliLevel)
		_, _ = bw.Write(a.raw)
		_ = bw.Close()
		a.br = br.Bytes()

		var gz bytes.Buffer
		gw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
		_, _ = gw.Write(a.raw)
		_ = gw.Close()
		a.gz = gz.Bytes()
	})
}

// warmAssets encodes every asset in the background so the first visitor does
// not wait for it.
func warmAssets() {
	go func() {
		for _, a := range pageAssets {
			a.encode()
		}
	}()
}

// splitAssetName parses "app.<hash>.css" into "app.css" and the hash.
func splitAssetName(file string) (name, hash string, ok bool) {
	ext := path.Ext(file)
	stem := strings.TrimSuffix(file, ext)
	dot := strings.LastIndexByte(stem, '.')
	if ext == "" || dot <= 0 {
		return "", "", false
	}
	name, hash = stem[:dot]+ext, stem[dot+1:]
	if len(hash) != assetHashLen {
		return "", "", false
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return "", "", false
	}
	return name, hash, true
}

// serveAsset handles /app/assets/. It is public and runs ahead of sessions and
// version routing: the bytes are the same for everyone.
func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, assetPathPrefix) {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return true
	}
	name, hash, ok := splitAssetName(strings.TrimPrefix(r.URL.Path, assetPathPrefix))
	a := pageAssets[name]
	if !ok || a == nil {
		http.NotFound(w, r)
		return true
	}
	if hash != a.hash {
		s.serveOtherRevisionAsset(w, r, a)
		return true
	}
	a.write(w, r, "public, max-age=31536000, immutable")
	return true
}

func (a *pageAsset) write(w http.ResponseWriter, r *http.Request, cacheControl string) {
	a.encode()
	body, enc := a.raw, ""
	switch acceptedEncoding(r) {
	case "br":
		body, enc = a.br, "br"
	case "gzip":
		body, enc = a.gz, "gzip"
	}
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("Cache-Control", cacheControl)
	h.Set("Vary", "Accept-Encoding")
	h.Set("Content-Security-Policy", "default-src 'none'")
	etag := `"` + a.hash
	if enc != "" {
		etag += "-" + enc
	}
	etag += `"`
	h.Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if enc != "" {
		h.Set("Content-Encoding", enc)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		if strings.TrimPrefix(strings.TrimSpace(part), "W/") == etag {
			return true
		}
	}
	return false
}

const (
	maxAssetPeers    = 4
	maxPeerAssetSize = 4 << 20
	peerAssetTimeout = 3 * time.Second
)

// serveOtherRevisionAsset answers a hash this build does not have. A gradual
// rollout splits traffic per request, so an older revision's page can ask this
// one for its assets. Ask the revisions that may hold it. If none do, this
// build's copy is better than an unstyled page, but must not be cached under
// the other hash. inlineAssets covers the newer revision's pages.
func (s *Server) serveOtherRevisionAsset(w http.ResponseWriter, r *http.Request, a *pageAsset) {
	if r.Header.Get(revHopHeader) != "" {
		http.NotFound(w, r)
		return
	}
	for _, target := range s.assetPeers(r.Context()) {
		if s.relayPeerAsset(w, r, target, a) {
			return
		}
	}
	a.write(w, r, "no-store")
}

// assetPeers lists distinct other revisions, with the two in the current
// rollout first.
func (s *Server) assetPeers(ctx context.Context) []*url.URL {
	var out []*url.URL
	seen := map[string]bool{}
	for _, tag := range []string{s.selfRevisionTag(), s.appCommit} {
		if u, ok := s.lookupRevisionURL(tag); ok {
			seen[u.Host] = true
		}
	}
	add := func(u *url.URL) {
		if u != nil && !seen[u.Host] && len(out) < maxAssetPeers {
			seen[u.Host] = true
			out = append(out, u)
		}
	}
	if st := s.currentRollout(ctx); s.serveApp && st.inProgress() {
		for _, rev := range []string{st.target, st.base} {
			if s.matchesSelfRevision(rev) {
				continue
			}
			if u := st.revisionURL(rev); u != nil {
				add(u)
			} else if u, ok := s.lookupRevisionURL(rev); ok {
				add(u)
			}
		}
	}
	for _, u := range s.revisionURLs {
		add(u)
	}
	return out
}

// relayPeerAsset copies one asset from another revision. It sends no cookies
// or other caller headers.
func (s *Server) relayPeerAsset(w http.ResponseWriter, r *http.Request, target *url.URL, a *pageAsset) bool {
	ctx, cancel := context.WithTimeout(r.Context(), peerAssetTimeout)
	defer cancel()
	u := url.URL{Scheme: target.Scheme, Host: target.Host, Path: r.URL.Path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false
	}
	req.Header.Set(revHopHeader, "1")
	enc := acceptedEncoding(r)
	if enc == "" {
		enc = "identity"
	}
	req.Header.Set("Accept-Encoding", enc)
	res, err := s.revTransport().RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != a.ctype {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxPeerAssetSize+1))
	if err != nil || len(body) == 0 || len(body) > maxPeerAssetSize {
		return false
	}
	h := w.Header()
	for _, k := range []string{"Content-Type", "Content-Encoding", "Cache-Control", "ETag", "Vary", "Content-Security-Policy"} {
		if v := res.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return true
	}
	_, _ = w.Write(body)
	return true
}
