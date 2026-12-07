package urlprobe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestStripUserinfo(t *testing.T) {
	if got := stripUserinfo("https://user:secret@example.com/a?x=1"); got != "https://example.com/a?x=1" {
		t.Fatalf("got %s", got)
	}
	if stripUserinfo("not a url") != "" {
		t.Fatal("expected empty")
	}
}

func TestLoopbackOnly(t *testing.T) {
	if _, ok := loopbackBase("http://example.com:9222"); ok {
		t.Fatal("accepted a public host")
	}
	if _, ok := loopbackBase("http://8.8.8.8:9222"); ok {
		t.Fatal("accepted a numeric public host")
	}
	base, ok := loopbackBase("http://localhost:9222/json")
	if !ok || base != "http://localhost:9222" {
		t.Fatalf("localhost base %q ok=%v", base, ok)
	}
	p := &Probe{Override: "http://evil.test:9222"}
	if _, ok := p.endpoint(0); ok {
		t.Fatal("override escaped the loopback check")
	}
}

func TestFlattenedCmdline(t *testing.T) {
	root := t.TempDir()
	// Chrome 156 rewrites the title, so cmdline has no NULs.
	flat := "/opt/google/chrome/chrome --remote-debugging-port=9222 --user-data-dir=/tmp/chrome-profile --no-sandbox"
	writeProc(t, root, 50, 1, "chrome", flat)
	child := "/opt/google/chrome/chrome --type=renderer --no-sandbox"
	writeProc(t, root, 51, 50, "chrome", child)
	p := &Probe{procRoot: root}
	base, ok := p.endpoint(51)
	if !ok || base != "http://127.0.0.1:9222" {
		t.Fatalf("base %q ok=%v args=%v", base, ok, readCmdline(root, 50))
	}
}

func TestVersionFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json/version" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"Browser":"Chrome/156.0.8078.47"}`))
	}))
	defer srv.Close()
	p := &Probe{
		versionURL:     srv.URL + "/json/version",
		versionTimeout: 2 * time.Second,
		home:           t.TempDir(),
		procRoot:       t.TempDir(),
	}
	base, ok := p.endpoint(0)
	if !ok || base != srv.URL {
		t.Fatalf("base %q ok=%v", base, ok)
	}
	p.versionURL = ""
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Browser":"Firefox/120.0"}`))
	}))
	defer bad.Close()
	p.versionURL = bad.URL + "/json/version"
	if _, ok := p.endpoint(0); ok {
		t.Fatal("accepted a non-chrome browser")
	}
}

func TestDiscoverPortFromChild(t *testing.T) {
	root := t.TempDir()
	writeProc(t, root, 100, 1, "chrome", "/opt/google/chrome/chrome\x00--remote-debugging-port=9333\x00--user-data-dir=/tmp/profile\x00")
	writeProc(t, root, 200, 100, "chrome", "/opt/google/chrome/chrome\x00--type=renderer\x00")
	p := &Probe{procRoot: root}
	base, ok := p.endpoint(200)
	if !ok || base != "http://127.0.0.1:9333" {
		t.Fatalf("base %q ok=%v", base, ok)
	}
}

func TestDiscoverDevToolsFile(t *testing.T) {
	root := t.TempDir()
	profile := t.TempDir()
	if err := os.WriteFile(filepath.Join(profile, "DevToolsActivePort"), []byte("9444\n/devtools/browser/abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeProc(t, root, 7, 1, "chrome", "/usr/bin/google-chrome\x00--user-data-dir="+profile+"\x00")
	p := &Probe{procRoot: root}
	base, ok := p.endpoint(7)
	if !ok || base != "http://127.0.0.1:9444" {
		t.Fatalf("base %q ok=%v", base, ok)
	}
}

func TestDefaultProfileDir(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "google-chrome")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "DevToolsActivePort"), []byte("9555\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &Probe{home: home}
	base, ok := p.endpoint(0)
	if !ok || base != "http://127.0.0.1:9555" {
		t.Fatalf("base %q ok=%v", base, ok)
	}

	macHome := t.TempDir()
	macDir := filepath.Join(macHome, "Library", "Application Support", "Google", "Chrome")
	if err := os.MkdirAll(macDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(macDir, "DevToolsActivePort"), []byte("9666\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mp := &Probe{home: macHome, procRoot: t.TempDir()}
	base, ok = mp.DevToolsBase()
	if !ok || base != "http://127.0.0.1:9666" {
		t.Fatalf("mac base %q ok=%v", base, ok)
	}
}

func TestSinglePageSkipsWebSocket(t *testing.T) {
	wsHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/devtools/") {
			wsHits++
			http.NotFound(w, r)
			return
		}
		writeJSON(t, w, []target{{
			ID: "only", Type: "page", Title: "Only", URL: "http://127.0.0.1:8765/a.html",
		}})
	}))
	defer srv.Close()
	p := &Probe{Override: srv.URL}
	u, title, ok := p.Lookup(context.Background(), 0, "Google-chrome/chrome")
	if !ok || u != "http://127.0.0.1:8765/a.html" || title != "Only" {
		t.Fatalf("got %q %q ok=%v", u, title, ok)
	}
	if wsHits != 0 {
		t.Fatalf("websocket hits %d", wsHits)
	}
	if p.Cached("Google-chrome/chrome") != u {
		t.Fatal("cache miss")
	}
}

func TestFocusedTabAndUserinfo(t *testing.T) {
	srv := newCDP(t, []target{
		{ID: "a", Type: "page", Title: "Site Alpha", URL: "http://127.0.0.1:8765/a.html"},
		{ID: "ext", Type: "page", Title: "Ext", URL: "chrome-extension://abc/popup.html"},
		{ID: "b", Type: "page", Title: "Site Bravo", URL: "http://user:pw@127.0.0.1:8765/b.html"},
		{ID: "bg", Type: "background_page", Title: "bg", URL: "http://127.0.0.1/bg"},
	}, map[string]pageState{
		"a": {Focus: false, Visible: false},
		"b": {Focus: true, Visible: true},
	})
	defer srv.Close()
	p := &Probe{Override: srv.URL}
	u, title, ok := p.Lookup(context.Background(), 0, "Chromium/chromium")
	if !ok || u != "http://127.0.0.1:8765/b.html" || title != "Site Bravo" {
		t.Fatalf("got %q %q ok=%v", u, title, ok)
	}
}

func TestVisibleFallback(t *testing.T) {
	srv := newCDP(t, []target{
		{ID: "a", Type: "page", Title: "A", URL: "http://127.0.0.1/a"},
		{ID: "b", Type: "page", Title: "B", URL: "http://127.0.0.1/b"},
	}, map[string]pageState{
		"a": {Focus: false, Visible: false},
		"b": {Focus: false, Visible: true},
	})
	defer srv.Close()
	p := &Probe{Override: srv.URL}
	u, _, ok := p.Lookup(context.Background(), 0, "chrome")
	if !ok || u != "http://127.0.0.1/b" {
		t.Fatalf("got %q ok=%v", u, ok)
	}
}

func TestTimeoutUsesCache(t *testing.T) {
	p := &Probe{}
	p.remember("chrome", "http://127.0.0.1/cached")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	p.Override = srv.URL
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	u, _, ok := p.Lookup(ctx, 0, "Google-chrome/chrome")
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("lookup blocked for %s", time.Since(start))
	}
	if !ok || u != "http://127.0.0.1/cached" {
		t.Fatalf("got %q ok=%v", u, ok)
	}
}

func TestNotChrome(t *testing.T) {
	p := &Probe{Override: "http://127.0.0.1:9"}
	if _, _, ok := p.Lookup(context.Background(), 1, "XTerm/xterm"); ok {
		t.Fatal("probed a terminal")
	}
}

func newCDP(t *testing.T, pages []target, states map[string]pageState) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		out := make([]target, 0, len(pages))
		for _, pg := range pages {
			pg.WebSocketDebuggerURL = "ws://" + r.Host + "/devtools/page/" + pg.ID
			out = append(out, pg)
		}
		writeJSON(t, w, out)
	})
	mux.HandleFunc("/devtools/page/", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		id := strings.TrimPrefix(r.URL.Path, "/devtools/page/")
		ctx := r.Context()
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(data, &req); err != nil {
			return
		}
		state := states[id]
		_ = conn.Write(ctx, websocket.MessageText, mustJSON(t, map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"result": map[string]any{"type": "object", "value": state},
			},
		}))
	})
	return httptest.NewServer(mux)
}

func writeProc(t *testing.T, root string, pid, parent int, comm, cmdline string) {
	t.Helper()
	dir := filepath.Join(root, itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stat := itoa(pid) + " (" + comm + ") S " + itoa(parent) + " 0 0\n"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string {
	return strconvItoa(n)
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
