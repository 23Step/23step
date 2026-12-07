// Package urlprobe reads the focused Chrome or Chromium tab over the DevTools
// protocol. It is pure Go. A missed or slow probe must not change what the
// caller does next: Lookup returns the last cached URL when the context ends.
package urlprobe

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Probe looks up tab URLs. Override, when it points at loopback, is used
// instead of process discovery. The zero value is ready to use.
type Probe struct {
	// Override is a DevTools HTTP base such as http://127.0.0.1:9222.
	// Only 127.0.0.1 and localhost are contacted.
	Override string

	procRoot       string
	home           string
	versionURL     string
	versionTimeout time.Duration
	client         *http.Client

	mu    sync.Mutex
	cache map[string]string
}

// Default is the process-wide probe used by the daemon.
var Default = &Probe{}

// Lookup returns the focused page URL and title. ok is false when app is not
// a Chrome-family browser, no loopback debug port is available, or no page
// could be selected and nothing is cached. A cancelled context returns the
// cached URL when one exists.
func Lookup(ctx context.Context, pid int, app string) (url, title string, ok bool) {
	return Default.Lookup(ctx, pid, app)
}

// Cached returns the last URL recorded for this browser family.
func Cached(app string) string {
	return Default.Cached(app)
}

// Lookup implements Lookup on a specific probe.
func (p *Probe) Lookup(ctx context.Context, pid int, app string) (string, string, bool) {
	if p == nil {
		p = Default
	}
	if !IsChrome(app) {
		return "", "", false
	}
	key := browserKey(app)
	base, ok := p.endpoint(pid)
	if !ok {
		if u := p.cached(key); u != "" {
			return u, "", true
		}
		return "", "", false
	}
	pageURL, title, ok := p.query(ctx, base)
	if ok && pageURL != "" {
		p.remember(key, pageURL)
		return pageURL, title, true
	}
	if u := p.cached(key); u != "" {
		return u, "", true
	}
	return "", "", false
}

// Cached implements Cached on a specific probe.
func (p *Probe) Cached(app string) string {
	if p == nil || !IsChrome(app) {
		return ""
	}
	return p.cached(browserKey(app))
}

func (p *Probe) remember(key, pageURL string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cache == nil {
		p.cache = map[string]string{}
	}
	p.cache[key] = pageURL
}

func (p *Probe) cached(key string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cache[key]
}

func (p *Probe) httpClient() *http.Client {
	if p != nil && p.client != nil {
		return p.client
	}
	return &http.Client{Timeout: 2 * time.Second}
}

// IsChrome reports whether the WM_CLASS / process label is Chrome or Chromium.
func IsChrome(app string) bool {
	s := strings.ToLower(app)
	return strings.Contains(s, "chromium") || strings.Contains(s, "chrome")
}

func browserKey(app string) string {
	if strings.Contains(strings.ToLower(app), "chromium") {
		return "chromium"
	}
	return "chrome"
}
