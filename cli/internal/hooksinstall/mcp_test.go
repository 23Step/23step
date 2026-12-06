package hooksinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallStatusUninstallMCPGlobalHTTPPreservesExisting(t *testing.T) {
	home := t.TempDir()

	// Seed pre-existing harness configs to verify non-destructive merging.
	seedJSON := func(rel string, body map[string]any) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		b, _ := json.MarshalIndent(body, "", "  ")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		return p
	}

	agyPath := seedJSON(".gemini/config/mcp_config.json", map[string]any{
		"mcpServers": map[string]any{
			"existing": map[string]any{"url": "https://example.com/mcp"},
		},
	})
	claudePath := seedJSON(".claude.json", map[string]any{
		"theme": "dark",
		"mcpServers": map[string]any{
			"23step": map[string]any{"type": "http", "url": "https://mcp.23step.com/mcp"},
		},
	})
	cursorPath := seedJSON(".cursor/mcp.json", map[string]any{
		"mcpServers": map[string]any{
			"other": map[string]any{"command": "node", "args": []string{"srv.js"}},
		},
	})
	geminiPath := seedJSON(".gemini/settings.json", map[string]any{
		"hooks": map[string]any{"AfterTool": []any{}},
	})

	codexPath := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
		t.Fatalf("mkdir codex: %v", err)
	}
	initialCodex := `model = "gpt-5"

[plugins."demo"]
enabled = true

[mcp_servers."23step"]
url = "https://mcp.23step.com/mcp"
`
	if err := os.WriteFile(codexPath, []byte(initialCodex), 0o600); err != nil {
		t.Fatalf("write codex config: %v", err)
	}

	res, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"all"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "http://127.0.0.1:8787/mcp",
	})
	if err != nil {
		t.Fatalf("InstallMCP: %v", err)
	}
	if res.ServerName != "23step-local" {
		t.Fatalf("ServerName = %q, want 23step-local", res.ServerName)
	}
	if res.Scope != "global" || res.Transport != "http" {
		t.Fatalf("unexpected res metadata: %+v", res)
	}
	if len(res.UpdatedFiles) != len(AllMCPAgents) {
		t.Fatalf("UpdatedFiles = %v, want %d", res.UpdatedFiles, len(AllMCPAgents))
	}

	// Verify each harness received the right Streamable HTTP schema while preserving existing entries.
	readDoc := func(p string) map[string]any {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("unmarshal %s: %v", p, err)
		}
		return m
	}

	agyDoc := readDoc(agyPath)
	agyServers := agyDoc["mcpServers"].(map[string]any)
	if _, ok := agyServers["existing"]; !ok {
		t.Fatalf("antigravity existing server lost: %v", agyServers)
	}
	if got := agyServers["23step-local"].(map[string]any)["url"]; got != "http://127.0.0.1:8787/mcp" {
		t.Fatalf("antigravity url = %v", got)
	}

	claudeDoc := readDoc(claudePath)
	if claudeDoc["theme"] != "dark" {
		t.Fatalf("claude top-level key lost: %v", claudeDoc)
	}
	claudeServers := claudeDoc["mcpServers"].(map[string]any)
	if _, ok := claudeServers["23step"]; !ok {
		t.Fatalf("claude cloud 23step server lost: %v", claudeServers)
	}
	claudeLocal := claudeServers["23step-local"].(map[string]any)
	if claudeLocal["type"] != "http" || claudeLocal["url"] != "http://127.0.0.1:8787/mcp" {
		t.Fatalf("claude local entry = %v", claudeLocal)
	}

	cursorDoc := readDoc(cursorPath)
	cursorServers := cursorDoc["mcpServers"].(map[string]any)
	if _, ok := cursorServers["other"]; !ok {
		t.Fatalf("cursor existing server lost: %v", cursorServers)
	}
	if got := cursorServers["23step-local"].(map[string]any)["url"]; got != "http://127.0.0.1:8787/mcp" {
		t.Fatalf("cursor url = %v", got)
	}

	geminiDoc := readDoc(geminiPath)
	if _, ok := geminiDoc["hooks"]; !ok {
		t.Fatalf("gemini hooks lost: %v", geminiDoc)
	}
	geminiLocal := geminiDoc["mcpServers"].(map[string]any)["23step-local"].(map[string]any)
	if geminiLocal["httpUrl"] != "http://127.0.0.1:8787/mcp" {
		t.Fatalf("gemini httpUrl = %v", geminiLocal)
	}

	codexRaw, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatalf("read codex: %v", err)
	}
	codexStr := string(codexRaw)
	for _, want := range []string{
		`model = "gpt-5"`,
		`[plugins."demo"]`,
		`[mcp_servers."23step"]`,
		`[mcp_servers."23step-local"]`,
		`url = "http://127.0.0.1:8787/mcp"`,
	} {
		if !strings.Contains(codexStr, want) {
			t.Fatalf("codex config missing %q:\n%s", want, codexStr)
		}
	}

	// StatusMCP should report all configured with the target URL.
	rep := StatusMCP(home, home, "", true, "")
	if len(rep.Agents) != len(AllMCPAgents) {
		t.Fatalf("StatusMCP agents = %d, want %d", len(rep.Agents), len(AllMCPAgents))
	}
	for _, a := range rep.Agents {
		if !a.Configured || a.Target != "http://127.0.0.1:8787/mcp" {
			t.Fatalf("StatusMCP[%s] = %+v, want configured with local URL", a.Agent, a)
		}
	}

	// UninstallMCP should remove 23step-local cleanly while keeping existing entries intact.
	unres, err := UninstallMCP(MCPInstallOptions{
		Agents:  []string{"all"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "http://127.0.0.1:8787/mcp",
	})
	if err != nil {
		t.Fatalf("UninstallMCP: %v", err)
	}
	if len(unres.UpdatedFiles) != len(AllMCPAgents) {
		t.Fatalf("UninstallMCP UpdatedFiles = %v, want %d", unres.UpdatedFiles, len(AllMCPAgents))
	}
	repAfter := StatusMCP(home, home, "", true, "")
	for _, a := range repAfter.Agents {
		if a.Configured {
			t.Fatalf("StatusMCP[%s] still configured after uninstall: %+v", a.Agent, a)
		}
	}
	codexAfter, _ := os.ReadFile(codexPath)
	if strings.Contains(string(codexAfter), "23step-local") {
		t.Fatalf("codex still contains 23step-local after uninstall:\n%s", string(codexAfter))
	}
	if !strings.Contains(string(codexAfter), `[mcp_servers."23step"]`) || !strings.Contains(string(codexAfter), `[plugins."demo"]`) {
		t.Fatalf("codex existing sections damaged after uninstall:\n%s", string(codexAfter))
	}
}

func TestInstallMCPRepoScopeAndStdioTransport(t *testing.T) {
	repo := t.TempDir()
	res, err := InstallMCP(MCPInstallOptions{
		Agents:     []string{"antigravity", "claude-code", "codex", "gemini-cli"},
		Global:     false,
		RootDir:    repo,
		HomeDir:    repo,
		MCPURL:     "http://127.0.0.1:8787/mcp",
		Stdio:      true,
		BinaryPath: "/usr/local/bin/23step",
	})
	if err != nil {
		t.Fatalf("InstallMCP stdio: %v", err)
	}
	if res.Scope != "repo" || res.Transport != "stdio" {
		t.Fatalf("unexpected result: %+v", res)
	}

	// Verify repo-scoped paths (.agents/mcp_config.json, .mcp.json, .codex/config.toml, .gemini/settings.json)
	for _, rel := range []string{
		".agents/mcp_config.json",
		".mcp.json",
		".codex/config.toml",
		".gemini/settings.json",
	} {
		raw, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil {
			t.Fatalf("expected repo file %s: %v", rel, err)
		}
		if !strings.Contains(string(raw), "/usr/local/bin/23step") || !strings.Contains(string(raw), "mcp-proxy") {
			t.Fatalf("expected stdio proxy config in %s, got:\n%s", rel, string(raw))
		}
	}

	rep := StatusMCP(repo, repo, "23step-local", false, "")
	configured := 0
	for _, a := range rep.Agents {
		if a.Configured {
			configured++
		}
	}
	if configured != 4 {
		t.Fatalf("configured agents = %d, want 4 (%+v)", configured, rep.Agents)
	}
}
