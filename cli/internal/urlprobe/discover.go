package urlprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DevToolsBase is the loopback DevTools HTTP origin, from --cdp, a Chrome
// process, a profile's DevToolsActivePort file, or port 9222.
func (p *Probe) DevToolsBase() (string, bool) {
	if p == nil {
		p = Default
	}
	if strings.TrimSpace(p.Override) != "" {
		return loopbackBase(p.Override)
	}
	if base, ok := p.scanBrowsers(); ok {
		return base, true
	}
	for _, dir := range p.defaultDirs() {
		if port, ok := devtoolsPort(dir); ok {
			return fmt.Sprintf("http://127.0.0.1:%d", port), true
		}
	}
	return p.probeWellKnown()
}

func (p *Probe) scanBrowsers() (string, bool) {
	root := p.root()
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", false
	}
	n := 0
	for _, e := range entries {
		if n > 4000 {
			break
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		n++
		args := readCmdline(root, pid)
		if !browserProcess(args) {
			continue
		}
		if port := portFlag(args); port > 0 {
			return fmt.Sprintf("http://127.0.0.1:%d", port), true
		}
		if dir := dirFlag(args); dir != "" {
			if port, ok := devtoolsPort(dir); ok {
				return fmt.Sprintf("http://127.0.0.1:%d", port), true
			}
		}
	}
	return "", false
}

func browserProcess(args []string) bool {
	if len(args) == 0 || hasTypeFlag(args) {
		return false
	}
	for _, a := range args {
		s := strings.ToLower(a)
		if strings.Contains(s, "chrome") || strings.Contains(s, "chromium") {
			return true
		}
	}
	return false
}

func (p *Probe) endpoint(pid int) (string, bool) {
	if strings.TrimSpace(p.Override) != "" {
		return loopbackBase(p.Override)
	}
	cands := p.candidates(pid)
	for _, cand := range cands {
		if port := portFlag(readCmdline(p.root(), cand)); port > 0 {
			return fmt.Sprintf("http://127.0.0.1:%d", port), true
		}
	}
	seenDir := map[string]struct{}{}
	for _, cand := range cands {
		dir := dirFlag(readCmdline(p.root(), cand))
		if dir == "" {
			continue
		}
		if _, ok := seenDir[dir]; ok {
			continue
		}
		seenDir[dir] = struct{}{}
		if port, ok := devtoolsPort(dir); ok {
			return fmt.Sprintf("http://127.0.0.1:%d", port), true
		}
	}
	for _, dir := range p.defaultDirs() {
		if port, ok := devtoolsPort(dir); ok {
			return fmt.Sprintf("http://127.0.0.1:%d", port), true
		}
	}
	if base, ok := p.probeWellKnown(); ok {
		return base, true
	}
	return "", false
}

// probeWellKnown asks 127.0.0.1:9222 only after the process and profile
// lookups miss. Chrome 156 did not write DevToolsActivePort in the live run.
func (p *Probe) probeWellKnown() (string, bool) {
	raw := "http://127.0.0.1:9222/json/version"
	timeout := 150 * time.Millisecond
	if p != nil && p.versionURL != "" {
		raw = p.versionURL
	}
	if p != nil && p.versionTimeout > 0 {
		timeout = p.versionTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", false
	}
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return "", false
	}
	var meta struct {
		Browser string `json:"Browser"`
	}
	if err := json.Unmarshal(body, &meta); err != nil || !chromeBrowser(meta.Browser) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), true
}

func chromeBrowser(browser string) bool {
	s := strings.ToLower(browser)
	return strings.Contains(s, "chrome") || strings.Contains(s, "chromium")
}

func (p *Probe) root() string {
	if p != nil && p.procRoot != "" {
		return p.procRoot
	}
	return "/proc"
}

func (p *Probe) defaultDirs() []string {
	home := ""
	if p != nil && p.home != "" {
		home = p.home
	} else if h, err := os.UserHomeDir(); err == nil {
		home = h
	}
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".config", "google-chrome"),
		filepath.Join(home, ".config", "chromium"),
		filepath.Join(home, "Library", "Application Support", "Google", "Chrome"),
		filepath.Join(home, "Library", "Application Support", "Google", "Chrome for Testing"),
		filepath.Join(home, "Library", "Application Support", "Chromium"),
	}
}

// candidates walks from the window pid up to the browser's main process: the
// first ancestor whose command line does not contain --type=. Renderers and
// zygotes carry --type=; the debug port is on the process that does not.
func (p *Probe) candidates(start int) []int {
	if start <= 1 {
		return nil
	}
	root := p.root()
	var chain []int
	pid := start
	for i := 0; i < 8 && pid > 1; i++ {
		chain = append(chain, pid)
		if !hasTypeFlag(readCmdline(root, pid)) {
			break
		}
		pp := ppid(root, pid)
		if pp <= 1 || pp == pid {
			break
		}
		pid = pp
	}
	return chain
}

func hasTypeFlag(args []string) bool {
	for _, a := range args {
		if a == "--type" || strings.HasPrefix(a, "--type=") {
			return true
		}
	}
	return false
}

func portFlag(args []string) int {
	for i, a := range args {
		const key = "--remote-debugging-port="
		if strings.HasPrefix(a, key) {
			return atoiPort(strings.TrimPrefix(a, key))
		}
		if a == "--remote-debugging-port" && i+1 < len(args) {
			return atoiPort(args[i+1])
		}
	}
	return 0
}

func dirFlag(args []string) string {
	for i, a := range args {
		const key = "--user-data-dir="
		if strings.HasPrefix(a, key) {
			return strings.TrimPrefix(a, key)
		}
		if a == "--user-data-dir" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func atoiPort(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

func devtoolsPort(dir string) (int, bool) {
	port, _, ok := devtoolsPortAndPath(dir)
	return port, ok
}

func devtoolsPortAndPath(dir string) (int, string, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
	if err != nil {
		return 0, "", false
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		return 0, "", false
	}
	n := atoiPort(strings.TrimSpace(lines[0]))
	if n <= 0 {
		return 0, "", false
	}
	wsPath := ""
	if len(lines) > 1 {
		p := strings.TrimSpace(lines[1])
		if strings.HasPrefix(p, "/devtools/") {
			wsPath = p
		}
	}
	return n, wsPath, true
}

// DevToolsBrowserSocket resolves a ws://127.0.0.1:<port>/devtools/browser/<id>
// WebSocket endpoint from Chrome's DevToolsActivePort file when HTTP /json/version
// is disabled (Chrome 136+ chrome://inspect/#remote-debugging).
func (p *Probe) DevToolsBrowserSocket(base string) (string, bool) {
	if p == nil {
		p = Default
	}
	wantPort := 0
	if cleanBase, ok := loopbackBase(base); ok {
		if u, err := url.Parse(cleanBase); err == nil {
			wantPort = atoiPort(u.Port())
		}
	}
	for _, dir := range p.defaultDirs() {
		port, wsPath, ok := devtoolsPortAndPath(dir)
		if !ok || wsPath == "" {
			continue
		}
		if wantPort > 0 && port != wantPort {
			continue
		}
		return fmt.Sprintf("ws://127.0.0.1:%d%s", port, wsPath), true
	}
	return "", false
}

func readCmdline(root string, pid int) []string {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "cmdline"))
	if err != nil || len(b) == 0 {
		return nil
	}
	// Chrome 156 rewrites the process title, so cmdline arrives as one
	// NUL-free space-separated string. Split every entry on whitespace too,
	// which is a no-op for a normal NUL-separated argv token.
	if !bytes.Contains(b, []byte{0}) {
		return strings.Fields(string(b))
	}
	var out []string
	for _, part := range strings.Split(string(b), "\x00") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, strings.Fields(part)...)
	}
	return out
}

func ppid(root string, pid int) int {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 || i+2 >= len(s) {
		return 0
	}
	fields := strings.Fields(s[i+2:])
	// state, ppid
	if len(fields) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(fields[1])
	return n
}

// loopbackBase accepts only http(s) URLs whose host is 127.0.0.1 or localhost.
func loopbackBase(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return "", false
	}
	u.User = nil
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), true
}
