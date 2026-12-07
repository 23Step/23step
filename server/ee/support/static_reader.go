//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package support

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// DefaultStaticSiteBaseURL is the public static marketing & docs site.
	// The support bot has strictly read-only GET access to allowlisted static
	// text/Markdown files on this host and zero access to app/API/DB backends.
	DefaultStaticSiteBaseURL = "https://23step.com"

	staticReadTimeout   = 3 * time.Second
	staticMaxBytes      = 256 << 10 // 256 KiB per static document
	staticCacheTTL      = 15 * time.Minute
	staticMaxCacheItems = 64
	staticSnippetRunes  = 3200
)

var (
	// Strict allowlist of public static Markdown/text routes published by web/.
	// Prevents SSRF, path traversal, arbitrary host access, or touching dynamic routes.
	allowedStaticPathRe = regexp.MustCompile(
		`^/(?:llms(?:-full)?\.txt|(?:ai-code-review|blog|compare|docs|getting-started|marketplace|pricing|privacy|security|terms|use-cases)(?:/[a-z0-9][a-z0-9._-]{0,80}){0,2}\.md)$`,
	)
	allowedPageSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,80}$`)
)

var (
	ErrStaticPathNotAllowed = errors.New("static site path not allowed")
	ErrStaticHostNotAllowed = errors.New("static site host not allowed")
)

type cachedStaticPage struct {
	text      string
	fetchedAt time.Time
}

// StaticSiteReader provides strictly read-only HTTP GET access to allowlisted
// static Markdown/text pages on 23step.com (never writes, never follows
// cross-host redirects, never sends credentials or cookies).
type StaticSiteReader struct {
	baseURL    *url.URL
	httpClient *http.Client
	ttl        time.Duration

	mu    sync.RWMutex
	cache map[string]cachedStaticPage
}

// NewStaticSiteReader creates a read-only reader pinned to baseURL (default https://23step.com).
func NewStaticSiteReader(rawBase string, client *http.Client) *StaticSiteReader {
	rawBase = strings.TrimSpace(rawBase)
	if rawBase == "" {
		rawBase = DefaultStaticSiteBaseURL
	}
	u, err := url.Parse(rawBase)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		u, _ = url.Parse(DefaultStaticSiteBaseURL)
	}
	// Never allow credentials in the configured base URL.
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = ""

	if client == nil {
		baseHost := strings.ToLower(u.Host)
		baseScheme := strings.ToLower(u.Scheme)
		client = &http.Client{
			Timeout: staticReadTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 2 {
					return errors.New("too many redirects")
				}
				if req.Method != http.MethodGet {
					return errors.New("non-GET redirect blocked")
				}
				if !strings.EqualFold(req.URL.Scheme, baseScheme) || !strings.EqualFold(req.URL.Host, baseHost) {
					return ErrStaticHostNotAllowed
				}
				return nil
			},
		}
	}
	return &StaticSiteReader{
		baseURL:    u,
		httpClient: client,
		ttl:        staticCacheTTL,
		cache:      make(map[string]cachedStaticPage),
	}
}

// MapPageToStaticMarkdownPath converts a visitor page path (e.g. "/pricing" or
// "/getting-started/claude-code") to its allowlisted read-only Markdown mirror
// path on 23step.com (e.g. "/pricing.md", "/getting-started/claude-code.md").
// Returns "" for non-static/app routes or disallowed paths.
func MapPageToStaticMarkdownPath(page string) string {
	page = strings.TrimSpace(page)
	if page == "" || !strings.HasPrefix(page, "/") || strings.Contains(page, "..") || strings.ContainsAny(page, "?#\\") {
		return ""
	}
	page = strings.TrimRight(page, "/")
	if page == "" {
		return "/llms.txt"
	}
	low := strings.ToLower(page)
	if allowedStaticPathRe.MatchString(low) {
		return low
	}

	parts := strings.Split(strings.TrimPrefix(low, "/"), "/")
	if len(parts) == 0 || len(parts) > 3 {
		return ""
	}
	for _, seg := range parts {
		if !allowedPageSlugRe.MatchString(seg) {
			return ""
		}
	}
	switch parts[0] {
	case "ai-code-review", "blog", "compare", "docs", "getting-started", "marketplace", "pricing", "privacy", "security", "terms", "use-cases":
		cand := "/" + strings.Join(parts, "/") + ".md"
		if allowedStaticPathRe.MatchString(cand) {
			return cand
		}
	}
	return ""
}

// AllowedStaticPath reports whether path is an allowlisted static text/Markdown mirror.
func AllowedStaticPath(p string) bool {
	if p == "" || strings.Contains(p, "..") || strings.ContainsAny(p, "?#\\") {
		return false
	}
	return allowedStaticPathRe.MatchString(strings.ToLower(strings.TrimSpace(p)))
}

// ReadPath performs a strictly read-only GET for an allowlisted static page path,
// serving from an in-memory TTL cache when fresh.
func (r *StaticSiteReader) ReadPath(ctx context.Context, path string) (string, error) {
	if r == nil || r.baseURL == nil {
		return "", ErrStaticHostNotAllowed
	}
	norm := strings.ToLower(strings.TrimSpace(path))
	if !AllowedStaticPath(norm) {
		return "", ErrStaticPathNotAllowed
	}

	now := time.Now()
	r.mu.RLock()
	if entry, ok := r.cache[norm]; ok && now.Sub(entry.fetchedAt) < r.ttl {
		r.mu.RUnlock()
		return entry.text, nil
	}
	r.mu.RUnlock()

	target := *r.baseURL
	target.Path = norm

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return "", err
	}
	// Strictly read-only request: never send auth headers or cookies.
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9")
	req.Header.Set("User-Agent", "23step-support-readonly/1.0")

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", errors.New("static page unavailable")
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if ct != "" && !strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "markdown") {
		return "", errors.New("non-text static response rejected")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, staticMaxBytes))
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(raw))
	if text == "" || !utf8.ValidString(text) {
		return "", errors.New("empty or invalid static text")
	}

	r.mu.Lock()
	if len(r.cache) >= staticMaxCacheItems {
		for k, v := range r.cache {
			if now.Sub(v.fetchedAt) >= r.ttl {
				delete(r.cache, k)
			}
		}
		if len(r.cache) >= staticMaxCacheItems {
			r.cache = make(map[string]cachedStaticPage)
		}
	}
	r.cache[norm] = cachedStaticPage{text: text, fetchedAt: now}
	r.mu.Unlock()
	return text, nil
}

// ReadSnippetForContext fetches a bounded read-only snippet from the visitor's
// current static page (or the primary matched article's static page on 23step.com).
// Failures return empty string so the embedded static snapshot always answers cleanly.
func (r *StaticSiteReader) ReadSnippetForContext(ctx context.Context, page string, articles []Article) (path, snippet string) {
	if r == nil {
		return "", ""
	}
	var candidates []string
	if mapped := MapPageToStaticMarkdownPath(page); mapped != "" {
		candidates = append(candidates, mapped)
	}
	if len(articles) > 0 && strings.HasPrefix(articles[0].URL, "https://23step.com") {
		if u, err := url.Parse(articles[0].URL); err == nil {
			if mapped := MapPageToStaticMarkdownPath(u.Path); mapped != "" {
				candidates = append(candidates, mapped)
			}
		}
	}
	seen := map[string]bool{}
	for _, p := range candidates {
		if seen[p] {
			continue
		}
		seen[p] = true
		readCtx, cancel := context.WithTimeout(ctx, staticReadTimeout)
		txt, err := r.ReadPath(readCtx, p)
		cancel()
		if err == nil && txt != "" {
			return p, trimRunes(txt, staticSnippetRunes)
		}
	}
	return "", ""
}
