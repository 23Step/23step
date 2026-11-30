package urlprobe

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDevToolsBaseFindsTheDebugPort(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "4242")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := "/opt/google/chrome/chrome\x00--remote-debugging-port=9227\x00--user-data-dir=/tmp/chrome\x00"
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmd), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &Probe{procRoot: root}
	base, ok := p.DevToolsBase()
	if !ok || base != "http://127.0.0.1:9227" {
		t.Fatalf("base %q %v", base, ok)
	}
	p.Override = "http://evil.example:9227"
	if _, ok := p.DevToolsBase(); ok {
		t.Fatal("non-loopback override was accepted")
	}
	p.Override = "http://127.0.0.1:9333"
	base, ok = p.DevToolsBase()
	if !ok || base != "http://127.0.0.1:9333" {
		t.Fatalf("override %q %v", base, ok)
	}
}
