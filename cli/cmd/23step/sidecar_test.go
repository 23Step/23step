package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSidecarAPIURLUsesPreferencesAndProdAPIDefault(t *testing.T) {
	tmp := t.TempDir()
	prefsPath := filepath.Join(tmp, "preferences.json")
	t.Setenv("STEP23_PREFS_FILE", prefsPath)
	t.Setenv("STEP23_API", "")
	t.Setenv("STEP23_LOCAL_ADDR", "")

	// 1. No prefs and no flags -> defaults to https://api.23step.com (matching authstore OAuth profile key).
	if got := resolveSidecarAPIURL("", false, false); got != "https://api.23step.com" {
		t.Fatalf("default api = %q, want https://api.23step.com", got)
	}

	// 2. Local apiEndpoint in preferences.json is picked up automatically.
	if err := os.WriteFile(prefsPath, []byte(`{"apiEndpoint":"http://127.0.0.1:8787/"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolveSidecarAPIURL("", false, false); got != "http://127.0.0.1:8787" {
		t.Fatalf("prefs api = %q, want http://127.0.0.1:8787", got)
	}

	// 3. Explicit flags and STEP23_API override preferences.json.
	t.Setenv("STEP23_API", "https://custom.example.com/")
	if got := resolveSidecarAPIURL("", false, false); got != "https://custom.example.com" {
		t.Fatalf("env STEP23_API = %q, want https://custom.example.com", got)
	}
	if got := resolveSidecarAPIURL("https://explicit.example.com/", false, false); got != "https://explicit.example.com" {
		t.Fatalf("explicit --api = %q, want https://explicit.example.com", got)
	}
	if got := resolveSidecarAPIURL("", true, false); got != "http://127.0.0.1:8787" {
		t.Fatalf("--local = %q, want http://127.0.0.1:8787", got)
	}
	if got := resolveSidecarAPIURL("", false, true); got != "https://dev.23step.com" {
		t.Fatalf("--dev = %q, want https://dev.23step.com", got)
	}
}
