package localserver

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/23Step/23step/cli/pkg/viewer"
)

//go:embed assets/product_tour.css
var localProductTourCSS []byte

//go:embed assets/product_tour.js
var localProductTourJS []byte

const (
	localAssetPrefix  = "/app/assets/"
	localAssetHashLen = 16
)

type localAsset struct {
	name  string
	ctype string
	hash  string
	raw   []byte

	gzOnce sync.Once
	gz     []byte
}

func (a *localAsset) gzipBytes() []byte {
	a.gzOnce.Do(func() {
		var buf bytes.Buffer
		gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			return
		}
		_, _ = gw.Write(a.raw)
		_ = gw.Close()
		a.gz = buf.Bytes()
	})
	return a.gz
}

func newLocalAsset(name, ctype string, raw []byte) *localAsset {
	sum := sha256.Sum256(raw)
	return &localAsset{
		name:  name,
		ctype: ctype,
		hash:  hex.EncodeToString(sum[:])[:localAssetHashLen],
		raw:   raw,
	}
}

var localAssets = map[string]*localAsset{
	"viewer.css":       newLocalAsset("viewer.css", "text/css; charset=utf-8", viewer.CoreCSS),
	"product_tour.css": newLocalAsset("product_tour.css", "text/css; charset=utf-8", localProductTourCSS),
	"nav.js":           newLocalAsset("nav.js", "text/javascript; charset=utf-8", viewer.NavJS),
	"runs.js":          newLocalAsset("runs.js", "text/javascript; charset=utf-8", viewer.RunsJS),
	"step.js":          newLocalAsset("step.js", "text/javascript; charset=utf-8", viewer.StepJS),
	"watchtower.css":   newLocalAsset("watchtower.css", "text/css; charset=utf-8", viewer.WatchtowerCSS),
	"watchtower.js":    newLocalAsset("watchtower.js", "text/javascript; charset=utf-8", viewer.WatchtowerJS),
	"product_tour.js":  newLocalAsset("product_tour.js", "text/javascript; charset=utf-8", localProductTourJS),
}

func localAssetURL(name string) string {
	a := localAssets[name]
	ext := path.Ext(name)
	return localAssetPrefix + strings.TrimSuffix(name, ext) + "." + a.hash + ext
}

var (
	localHeadLinks = `<link rel="preload" href="/app/font/inter-latin.woff2" as="font" type="font/woff2" crossorigin>` +
		`<link rel="stylesheet" href="` + localAssetURL("viewer.css") + `">` +
		`<link rel="stylesheet" href="` + localAssetURL("product_tour.css") + `">`
	localNavScript   = `<script defer src="` + localAssetURL("nav.js") + `"></script>`
	localTourScript  = `<script defer src="` + localAssetURL("product_tour.js") + `"></script>`
	localRunsScript  = `<script defer src="` + localAssetURL("runs.js") + `"></script>`
	localStepScript  = `<script defer src="` + localAssetURL("step.js") + `"></script>`
	localStepPreload = `<link rel="preload" href="` + localAssetURL("step.js") + `" as="script">`
)

func splitLocalAssetName(file string) (name, hash string, ok bool) {
	ext := path.Ext(file)
	stem := strings.TrimSuffix(file, ext)
	dot := strings.LastIndexByte(stem, '.')
	if ext == "" || dot <= 0 {
		return "", "", false
	}
	name, hash = stem[:dot]+ext, stem[dot+1:]
	if len(hash) != localAssetHashLen {
		return "", "", false
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return "", "", false
	}
	return name, hash, true
}

func (s *Server) handleLocalAsset(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	name, hash, ok := splitLocalAssetName(file)
	a := localAssets[name]
	if !ok || a == nil {
		http.NotFound(w, r)
		return
	}
	cacheCtrl := "public, max-age=31536000, immutable"
	if hash != a.hash {
		cacheCtrl = "no-store"
	}
	body := a.raw
	enc := ""
	if strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
		if gz := a.gzipBytes(); len(gz) > 0 {
			body = gz
			enc = "gzip"
		}
	}
	etag := `"` + a.hash
	if enc != "" {
		etag += "-" + enc
	}
	etag += `"`
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("Cache-Control", cacheCtrl)
	h.Set("Vary", "Accept-Encoding")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" {
		for _, part := range strings.Split(match, ",") {
			if strings.TrimPrefix(strings.TrimSpace(part), "W/") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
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

func (s *Server) handleFavicon(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write(viewer.FaviconPNG)
}

func (s *Server) handleMarkPNG(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write(viewer.MarkPNG)
}

func (s *Server) handleInterFont(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "font/woff2")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(viewer.InterWoff2)
}
