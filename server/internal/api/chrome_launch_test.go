package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDevToolsPortFromFileAndStderr(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "DevToolsActivePort"), []byte("4321\n/devtools/browser/abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := devToolsPort(dir, "DevTools listening on ws://127.0.0.1:9/devtools/browser/nope\n"); got != 4321 {
		t.Fatalf("file port %d", got)
	}
	if got := devToolsPort(t.TempDir(), "noise\nDevTools listening on ws://127.0.0.1:45123/devtools/browser/xyz\n"); got != 45123 {
		t.Fatalf("stderr port %d", got)
	}
	if got := devToolsPort(t.TempDir(), "DevTools listening on ws://[::1]:46000/devtools/browser/xyz\n"); got != 46000 {
		t.Fatalf("ipv6 port %d", got)
	}
	if got := devToolsPort(t.TempDir(), ""); got != 0 {
		t.Fatalf("missing port %d", got)
	}
}

func TestChromeOptionalIsOffUnlessRequested(t *testing.T) {
	t.Setenv("STEP23_CHROME_OPTIONAL", "")
	if chromeOptional() {
		t.Fatal("empty env skipped chrome")
	}
	t.Setenv("STEP23_CHROME_OPTIONAL", "1")
	if !chromeOptional() {
		t.Fatal("STEP23_CHROME_OPTIONAL=1 did not skip")
	}
}
