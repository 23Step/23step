package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSecurityHeadersAndSecurityTxt(t *testing.T) {
	distDir := t.TempDir()
	sigBody := strings.Repeat("a", 128) + "\n"
	if err := os.WriteFile(filepath.Join(distDir, "manifest.json.sig"), []byte(sigBody), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{
		Token:    testToken,
		MediaKey: testMediaKey,
		Storage:  "local",
		LocalDir: t.TempDir(),
		DistDir:  distDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// 1. /.well-known/security.txt is public, RFC 9116 compliant, and carries security headers.
	res, err := http.Get(ts.URL + "/.well-known/security.txt")
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("security.txt status = %d", res.StatusCode)
	}
	for _, want := range []string{"Contact: mailto:", "Expires:", "Canonical: https://23step.com/.well-known/security.txt", "Policy: https://23step.com/security#disclosure"} {
		if !strings.Contains(body, want) {
			t.Fatalf("security.txt missing %q in:\n%s", want, body)
		}
	}
	if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := res.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
	if got := res.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q", got)
	}
	if got := res.Header.Get("Permissions-Policy"); !strings.Contains(got, "camera=()") || !strings.Contains(got, "microphone=()") {
		t.Fatalf("Permissions-Policy = %q", got)
	}
	if got := res.Header.Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("expected no HSTS on plain HTTP loopback, got %q", got)
	}

	// 2. HTTPS proxy header enables HSTS.
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	hres, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	hres.Body.Close()
	if got := hres.Header.Get("Strict-Transport-Security"); got != "max-age=31536000; includeSubDomains" {
		t.Fatalf("HSTS on X-Forwarded-Proto: https = %q", got)
	}

	// 3. /dist/manifest.json.sig is allowlisted and uncached.
	sigRes, err := http.Get(ts.URL + "/dist/manifest.json.sig")
	if err != nil {
		t.Fatal(err)
	}
	gotSig := readBody(t, sigRes)
	if sigRes.StatusCode != http.StatusOK || gotSig != sigBody {
		t.Fatalf("manifest.json.sig status=%d body=%q", sigRes.StatusCode, gotSig)
	}
	if got := sigRes.Header.Get("Cache-Control"); got != "no-cache, max-age=0" {
		t.Fatalf("manifest.json.sig cache-control = %q", got)
	}
}

func TestInstallShGrokbotVerifiesDownloadedHookChecksums(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("install.sh supports darwin and linux")
	}
	script, err := filepath.Abs("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	adapterBytes := []byte("#!/usr/bin/env python3\nprint('adapter')\n")
	helperBytes := []byte("#!/usr/bin/env python3\nprint('helper')\n")
	adapterSum := sha256.Sum256(adapterBytes)
	helperSum := sha256.Sum256(helperBytes)

	tamperChecksum := false
	siteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/install/23step-grokbot-turn":
			_, _ = w.Write(adapterBytes)
		case "/install/23step-grokbot-turn.sha256":
			sum := hex.EncodeToString(adapterSum[:])
			if tamperChecksum {
				sum = strings.Repeat("0", 64)
			}
			_, _ = w.Write([]byte(sum + "  23step-grokbot-turn\n"))
		case "/install/step23_otel.py":
			_, _ = w.Write(helperBytes)
		case "/install/step23_otel.py.sha256":
			_, _ = w.Write([]byte(hex.EncodeToString(helperSum[:]) + "  step23_otel.py\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(siteSrv.Close)

	// Run from a temp copy of install.sh so it cannot discover local repo files and must download from STEP23_SITE.
	rawScript, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	tmpScript := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(tmpScript, rawScript, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Bad checksum fails closed.
	tamperChecksum = true
	badHome := t.TempDir()
	badCmd := exec.Command("sh", tmpScript, "--grokbot", "--no-cli")
	badCmd.Env = []string{
		"HOME=" + badHome,
		"PATH=" + os.Getenv("PATH"),
		"STEP23_SITE=" + siteSrv.URL,
		"STEP23_NONINTERACTIVE=1",
	}
	if out, err := badCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected checksum mismatch failure, got success:\n%s", out)
	}

	// 2. Valid checksums install cleanly.
	tamperChecksum = false
	okHome := t.TempDir()
	okCmd := exec.Command("sh", tmpScript, "--grokbot", "--no-cli")
	okCmd.Env = []string{
		"HOME=" + okHome,
		"PATH=" + os.Getenv("PATH"),
		"STEP23_SITE=" + siteSrv.URL,
		"STEP23_NONINTERACTIVE=1",
	}
	if out, err := okCmd.CombinedOutput(); err != nil {
		t.Fatalf("expected valid checksum install to succeed: %v\n%s", err, out)
	}
}
