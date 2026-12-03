package main

import (
	"testing"

	"github.com/23Step/23step/cli/pkg/selfupdate"
)

func TestResolveUpdateBaseUsesGitHubReleasesByDefault(t *testing.T) {
	t.Setenv("STEP23_UPDATE_URL", "")
	t.Setenv("STEP23_API", "http://127.0.0.1:8787")
	t.Setenv("STEP23_OTEL_ENDPOINT", "https://dev.23step.com/v1/traces")

	if got := selfupdate.ResolveUpdateBase("23step", ""); got != selfupdate.DefaultUpdateURL {
		t.Fatalf("23step default update base = %q, want %q", got, selfupdate.DefaultUpdateURL)
	}
	if got := selfupdate.ResolveUpdateBase("23step", "https://custom.example/releases/latest/download"); got != "https://custom.example/releases/latest/download" {
		t.Fatalf("explicit override got %q", got)
	}

	t.Setenv("STEP23_UPDATE_URL", "https://dev.23step.com/dist")
	if got := selfupdate.ResolveUpdateBase("23step", ""); got != "https://dev.23step.com/dist" {
		t.Fatalf("STEP23_UPDATE_URL override got %q", got)
	}

	// Cloud-hosted 23step-mcp still falls back to STEP23_API when STEP23_UPDATE_URL is unset.
	t.Setenv("STEP23_UPDATE_URL", "")
	t.Setenv("STEP23_API", "https://dev.23step.com")
	if got := selfupdate.ResolveUpdateBase("23step-mcp", ""); got != "https://dev.23step.com" {
		t.Fatalf("23step-mcp fallback got %q, want https://dev.23step.com", got)
	}
}
