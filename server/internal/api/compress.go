package api

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
)

const (
	// minCompressSize is the smallest response worth encoding.
	minCompressSize = 1024

	// Levels for responses encoded per request. Both are a few milliseconds
	// on a large run and leave little on the table next to the best levels.
	dynamicBrotliLevel = 4
	dynamicGzipLevel   = 5
)

var brotliWriters = sync.Pool{New: func() any { return brotli.NewWriterLevel(io.Discard, dynamicBrotliLevel) }}

var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, dynamicGzipLevel)
	return w
}}

// acceptedEncoding picks "br", "gzip", or "" from Accept-Encoding.
func acceptedEncoding(r *http.Request) string {
	var br, gz, star bool
	var noBr, noGz bool
	for _, part := range strings.Split(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		off := false
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				off = err != nil || q <= 0
			}
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "br":
			br, noBr = !off, off
		case "gzip":
			gz, noGz = !off, off
		case "*":
			star = !off
		}
	}
	switch {
	case br || (star && !noBr):
		return "br"
	case gz || (star && !noGz):
		return "gzip"
	default:
		return ""
	}
}

// compressHTML marks this response as one finish may encode. Pages opt in one
// at a time, which keeps pages that show a credential out of it.
func compressHTML(w http.ResponseWriter) {
	for {
		if hw, ok := w.(*htmlFooterWriter); ok {
			hw.compress = true
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// writeEncoded writes a complete body, compressed when the client accepts it.
// status 0 leaves the status to the first write.
func writeEncoded(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	h := w.Header()
	h.Add("Vary", "Accept-Encoding")
	enc := ""
	if len(body) >= minCompressSize && h.Get("Content-Encoding") == "" {
		enc = acceptedEncoding(r)
	}
	if enc != "" {
		h.Set("Content-Encoding", enc)
		h.Del("Content-Length")
	}
	if status != 0 {
		w.WriteHeader(status)
	}
	switch enc {
	case "br":
		bw := brotliWriters.Get().(*brotli.Writer)
		bw.Reset(w)
		_, _ = bw.Write(body)
		_ = bw.Close()
		bw.Reset(io.Discard)
		brotliWriters.Put(bw)
	case "gzip":
		gw := gzipWriters.Get().(*gzip.Writer)
		gw.Reset(w)
		_, _ = gw.Write(body)
		_ = gw.Close()
		gw.Reset(io.Discard)
		gzipWriters.Put(gw)
	default:
		_, _ = w.Write(body)
	}
}
