package api

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed install.sh
var installScript string

const (
	distBinary = "23step-linux-amd64"
	distSum    = "23step-linux-amd64.sha256"

	distNoCache        = "no-cache, max-age=0"
	distImmutableCache = "public, max-age=31536000, immutable"
)

var distAllowlist = map[string]string{
	"manifest.json":        "application/json; charset=utf-8",
	"manifest.json.sha256": "text/plain; charset=utf-8",
	"manifest.json.sig":    "text/plain; charset=utf-8",
	"manifest.json.bundle": "application/vnd.dev.sigstore.bundle.v0.3+json; charset=utf-8",

	"23step.gpg":        "application/octet-stream",
	"23step.gpg.asc":    "application/pgp-keys; charset=utf-8",
	"SHA256SUMS":        "text/plain; charset=utf-8",
	"SHA256SUMS.asc":    "application/pgp-signature; charset=utf-8",
	"SHA256SUMS.sig":    "text/plain; charset=utf-8",
	"SHA256SUMS.bundle": "application/vnd.dev.sigstore.bundle.v0.3+json; charset=utf-8",
	"sbom.spdx.json":    "application/spdx+json; charset=utf-8",

	"23step-linux-amd64":         "application/octet-stream",
	"23step-linux-amd64.sha256":  "text/plain; charset=utf-8",
	"23step-linux-arm64":         "application/octet-stream",
	"23step-linux-arm64.sha256":  "text/plain; charset=utf-8",
	"23step-darwin-arm64":        "application/octet-stream",
	"23step-darwin-arm64.sha256": "text/plain; charset=utf-8",
	"23step-darwin-amd64":        "application/octet-stream",
	"23step-darwin-amd64.sha256": "text/plain; charset=utf-8",

	"23step-mcp-linux-amd64":         "application/octet-stream",
	"23step-mcp-linux-amd64.sha256":  "text/plain; charset=utf-8",
	"23step-mcp-linux-arm64":         "application/octet-stream",
	"23step-mcp-linux-arm64.sha256":  "text/plain; charset=utf-8",
	"23step-mcp-darwin-arm64":        "application/octet-stream",
	"23step-mcp-darwin-arm64.sha256": "text/plain; charset=utf-8",
	"23step-mcp-darwin-amd64":        "application/octet-stream",
	"23step-mcp-darwin-amd64.sha256": "text/plain; charset=utf-8",

	"23step-linux-amd64.deb":                "application/vnd.debian.binary-package",
	"23step-linux-amd64.deb.sha256":         "text/plain; charset=utf-8",
	"23step-linux-arm64.deb":                "application/vnd.debian.binary-package",
	"23step-linux-arm64.deb.sha256":         "text/plain; charset=utf-8",
	"23step-linux-amd64.rpm":                "application/x-rpm",
	"23step-linux-amd64.rpm.sha256":         "text/plain; charset=utf-8",
	"23step-linux-arm64.rpm":                "application/x-rpm",
	"23step-linux-arm64.rpm.sha256":         "text/plain; charset=utf-8",
	"23step-overlay-linux-amd64.deb":        "application/vnd.debian.binary-package",
	"23step-overlay-linux-amd64.deb.sha256": "text/plain; charset=utf-8",
	"23step-overlay-linux-arm64.deb":        "application/vnd.debian.binary-package",
	"23step-overlay-linux-arm64.deb.sha256": "text/plain; charset=utf-8",
	"23step-overlay-linux-amd64.rpm":        "application/x-rpm",
	"23step-overlay-linux-amd64.rpm.sha256": "text/plain; charset=utf-8",
	"23step-overlay-linux-arm64.rpm":        "application/x-rpm",
	"23step-overlay-linux-arm64.rpm.sha256": "text/plain; charset=utf-8",

	"23step-overlay-app.tar.gz":               "application/gzip",
	"23step-overlay-app.tar.gz.sha256":        "text/plain; charset=utf-8",
	"23step-overlay-darwin-arm64.zip":         "application/zip",
	"23step-overlay-darwin-arm64.zip.sha256":  "text/plain; charset=utf-8",
	"23step-overlay-darwin-amd64.zip":         "application/zip",
	"23step-overlay-darwin-amd64.zip.sha256":  "text/plain; charset=utf-8",
	"23step-overlay-linux-amd64.tar.gz":       "application/gzip",
	"23step-overlay-linux-amd64.tar.gz.sha256": "text/plain; charset=utf-8",
	"23step-overlay-linux-arm64.tar.gz":       "application/gzip",
	"23step-overlay-linux-arm64.tar.gz.sha256": "text/plain; charset=utf-8",
}

var (
	aptPoolDebRe     = regexp.MustCompile(`^apt/pool/main/2/(23step|23step-overlay)/[A-Za-z0-9.+~_-]+\.deb$`)
	aptPackagesRe    = regexp.MustCompile(`^apt/dists/stable/main/binary-(amd64|arm64)/Packages(\.gz)?$`)
	rpmPackageRe     = regexp.MustCompile(`^rpm/packages/[A-Za-z0-9.+~_-]+\.rpm$`)
	rpmRepodataRe    = regexp.MustCompile(`^rpm/repodata/(primary|filelists|other)\.xml\.gz$`)
	releaseVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(\.[0-9]+)?(-[A-Za-z0-9.]+)?$`)
	releaseFileRe    = regexp.MustCompile(`^(23step[A-Za-z0-9.+~_-]*\.(tar\.gz|zip|deb|rpm)(\.sha256)?|SHA256SUMS(\.asc|\.sig|\.bundle)?|sbom\.spdx\.json)$`)
)

// resolveDistAsset strictly validates a relative path under /dist/ and returns
// its canonical object key, Content-Type, and Cache-Control header.
func resolveDistAsset(raw string) (cleanKey, contentType, cacheControl string, ok bool) {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") || strings.Contains(raw, "\x00") {
		return "", "", "", false
	}
	if strings.Contains(raw, "..") {
		return "", "", "", false
	}
	cleaned := path.Clean(raw)
	if cleaned != raw || cleaned == "." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "..") {
		return "", "", "", false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", "", "", false
		}
	}

	if ct, found := distAllowlist[cleaned]; found {
		return cleaned, ct, distNoCache, true
	}

	// APT repository routes (signed metadata + immutable .deb pool).
	switch cleaned {
	case "apt/dists/stable/InRelease", "apt/dists/stable/Release":
		return cleaned, "text/plain; charset=utf-8", distNoCache, true
	case "apt/dists/stable/Release.gpg":
		return cleaned, "application/pgp-signature; charset=utf-8", distNoCache, true
	}
	if aptPackagesRe.MatchString(cleaned) {
		if strings.HasSuffix(cleaned, ".gz") {
			return cleaned, "application/gzip", distNoCache, true
		}
		return cleaned, "text/plain; charset=utf-8", distNoCache, true
	}
	if aptPoolDebRe.MatchString(cleaned) {
		return cleaned, "application/vnd.debian.binary-package", distImmutableCache, true
	}

	// RPM/DNF repository routes (signed repomd.xml + immutable .rpm packages).
	switch cleaned {
	case "rpm/repodata/repomd.xml":
		return cleaned, "application/xml; charset=utf-8", distNoCache, true
	case "rpm/repodata/repomd.xml.asc":
		return cleaned, "application/pgp-signature; charset=utf-8", distNoCache, true
	}
	if rpmRepodataRe.MatchString(cleaned) {
		return cleaned, "application/gzip", distNoCache, true
	}
	if rpmPackageRe.MatchString(cleaned) {
		return cleaned, "application/x-rpm", distImmutableCache, true
	}

	// Immutable versioned release directory: releases/<version>/<artifact>.
	if strings.HasPrefix(cleaned, "releases/") {
		parts := strings.Split(cleaned, "/")
		if len(parts) == 3 && releaseVersionRe.MatchString(parts[1]) && releaseFileRe.MatchString(parts[2]) {
			return cleaned, releaseContentType(parts[2]), distImmutableCache, true
		}
	}

	return "", "", "", false
}

func releaseContentType(fileName string) string {
	switch {
	case strings.HasSuffix(fileName, ".tar.gz"):
		return "application/gzip"
	case strings.HasSuffix(fileName, ".zip"):
		return "application/zip"
	case strings.HasSuffix(fileName, ".deb"):
		return "application/vnd.debian.binary-package"
	case strings.HasSuffix(fileName, ".rpm"):
		return "application/x-rpm"
	case strings.HasSuffix(fileName, ".asc"):
		return "application/pgp-signature; charset=utf-8"
	case strings.HasSuffix(fileName, ".bundle"):
		return "application/vnd.dev.sigstore.bundle.v0.3+json; charset=utf-8"
	case strings.HasSuffix(fileName, ".json"):
		return "application/spdx+json; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

const securityTxtBody = "Contact: mailto:konradjanica@23step.com\n" +
	"Expires: 2027-11-28T00:00:00.000Z\n" +
	"Preferred-Languages: en\n" +
	"Canonical: https://23step.com/.well-known/security.txt\n" +
	"Policy: https://23step.com/security#disclosure\n"

func (s *Server) securityTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte(securityTxtBody))
}

func (s *Server) installSh(w http.ResponseWriter, r *http.Request) {
	body := strings.ReplaceAll(installScript, "__API_BASE__", s.base(r))
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, max-age=0")
	_, _ = w.Write([]byte(body))
}

func (s *Server) distBinary(w http.ResponseWriter, r *http.Request) {
	s.serveDist(w, r, distBinary, "application/octet-stream", distNoCache)
}

func (s *Server) distSum(w http.ResponseWriter, r *http.Request) {
	s.serveDist(w, r, distSum, "text/plain; charset=utf-8", distNoCache)
}

func (s *Server) distAsset(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("name")
	cleanKey, ct, cc, ok := resolveDistAsset(raw)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.serveDist(w, r, cleanKey, ct, cc)
}

func (s *Server) serveDist(w http.ResponseWriter, r *http.Request, name, contentType, cacheControl string) {
	rc, err := s.openDist(r.Context(), name)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	defer rc.Close()
	if cacheControl == "" {
		cacheControl = distNoCache
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	_, _ = io.Copy(w, rc)
}

func (s *Server) openDist(ctx context.Context, name string) (io.ReadCloser, error) {
	cleanKey, _, _, ok := resolveDistAsset(name)
	if !ok {
		return nil, errNotFound
	}
	if s.distDir != "" {
		baseAbs, err := filepath.Abs(s.distDir)
		if err != nil {
			return nil, err
		}
		targetAbs, err := filepath.Abs(filepath.Join(baseAbs, filepath.FromSlash(cleanKey)))
		if err != nil {
			return nil, err
		}
		if targetAbs != baseAbs && !strings.HasPrefix(targetAbs, baseAbs+string(os.PathSeparator)) {
			return nil, errNotFound
		}
		f, err := os.Open(targetAbs)
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNotFound
		}
		return f, err
	}
	if opener, ok := s.store.(interface {
		OpenDist(context.Context, string) (io.ReadCloser, error)
	}); ok {
		return opener.OpenDist(ctx, cleanKey)
	}
	return nil, errNotFound
}
