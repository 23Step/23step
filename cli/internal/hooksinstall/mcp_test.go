package hooksinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
	agyCLISettingsPath := seedJSON(".gemini/antigravity-cli/settings.json", map[string]any{
		"trustedWorkspaces": []string{"/Users/alice/repo"},
		"permissions": map[string]any{
			"allow": []string{"command(git)"},
			"deny":  []string{"command(rm -rf)"},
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
	if len(res.UpdatedFiles) != len(AllMCPAgents)+1 {
		t.Fatalf("UpdatedFiles = %v, want %d (configs + antigravity-cli settings)", res.UpdatedFiles, len(AllMCPAgents)+1)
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
	agySettings := readDoc(agyCLISettingsPath)
	if ws, ok := agySettings["trustedWorkspaces"].([]any); !ok || len(ws) != 1 || ws[0] != "/Users/alice/repo" {
		t.Fatalf("antigravity-cli trustedWorkspaces lost: %v", agySettings)
	}
	agyPerms := agySettings["permissions"].(map[string]any)
	agyAllow := agyPerms["allow"].([]any)
	if len(agyAllow) != 2 || agyAllow[0] != "command(git)" || agyAllow[1] != "mcp(23step-local/*)" {
		t.Fatalf("antigravity-cli permissions.allow = %v, want [command(git) mcp(23step-local/*)]", agyAllow)
	}
	agyDeny := agyPerms["deny"].([]any)
	if len(agyDeny) != 1 || agyDeny[0] != "command(rm -rf)" {
		t.Fatalf("antigravity-cli permissions.deny lost: %v", agyDeny)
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
		if a.Agent == "antigravity" {
			if a.CLIAutoApproved == nil || !*a.CLIAutoApproved || a.CLISettingsPath != agyCLISettingsPath {
				t.Fatalf("StatusMCP[antigravity] CLI approval = %+v, want true at %s", a, agyCLISettingsPath)
			}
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
	if len(unres.UpdatedFiles) != len(AllMCPAgents)+1 {
		t.Fatalf("UninstallMCP UpdatedFiles = %v, want %d", unres.UpdatedFiles, len(AllMCPAgents)+1)
	}
	repAfter := StatusMCP(home, home, "", true, "")
	for _, a := range repAfter.Agents {
		if a.Configured {
			t.Fatalf("StatusMCP[%s] still configured after uninstall: %+v", a.Agent, a)
		}
		if a.Agent == "antigravity" && (a.CLIAutoApproved == nil || *a.CLIAutoApproved) {
			t.Fatalf("StatusMCP[antigravity] still CLIAutoApproved after uninstall: %+v", a)
		}
	}
	agySettingsAfter := readDoc(agyCLISettingsPath)
	agyPermsAfter := agySettingsAfter["permissions"].(map[string]any)
	agyAllowAfter := agyPermsAfter["allow"].([]any)
	if len(agyAllowAfter) != 1 || agyAllowAfter[0] != "command(git)" {
		t.Fatalf("antigravity-cli permissions.allow after uninstall = %v, want [command(git)]", agyAllowAfter)
	}
	if denyAfter := agyPermsAfter["deny"].([]any); len(denyAfter) != 1 || denyAfter[0] != "command(rm -rf)" {
		t.Fatalf("antigravity-cli permissions.deny damaged after uninstall: %v", denyAfter)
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
	// Repo-scoped Antigravity MCP install also adds the CLI headless permission rule under HomeDir.
	agySettingsRaw, err := os.ReadFile(filepath.Join(repo, ".gemini", "antigravity-cli", "settings.json"))
	if err != nil {
		t.Fatalf("expected repo-scope antigravity-cli settings.json: %v", err)
	}
	if !strings.Contains(string(agySettingsRaw), `"mcp(23step-local/*)"`) {
		t.Fatalf("antigravity-cli settings.json missing allow rule:\n%s", string(agySettingsRaw))
	}
}

func TestInstallMCPAntigravityCLISettingsCloudIdempotentAndPrecedence(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")

	// Installing cloud MCP via `agy` alias creates ~/.gemini/antigravity-cli/settings.json (0600) with mcp(23step/*).
	res1, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"agy"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "https://mcp.23step.com/mcp",
	})
	if err != nil {
		t.Fatalf("InstallMCP cloud: %v", err)
	}
	if res1.ServerName != "23step" {
		t.Fatalf("ServerName = %q, want 23step", res1.ServerName)
	}
	if len(res1.UpdatedFiles) != 2 {
		t.Fatalf("UpdatedFiles = %v, want 2 (mcp_config.json + antigravity-cli settings.json)", res1.UpdatedFiles)
	}
	st, err := os.Stat(settingsPath)
	if err != nil {
		t.Fatalf("stat settings.json: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("settings.json perm = %o, want 0600", perm)
		}
	}

	// Re-installing is idempotent: no duplicate allow rule and settings.json is not rewritten.
	res2, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"antigravity-cli"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "https://mcp.23step.com/mcp",
	})
	if err != nil {
		t.Fatalf("re-InstallMCP cloud: %v", err)
	}
	if len(res2.UpdatedFiles) != 1 {
		t.Fatalf("re-install UpdatedFiles = %v, want only mcp_config.json when allow rule already present", res2.UpdatedFiles)
	}
	raw, _ := os.ReadFile(settingsPath)
	if count := strings.Count(string(raw), `"mcp(23step/*)"`); count != 1 {
		t.Fatalf("expected exactly 1 mcp(23step/*) rule, got %d:\n%s", count, string(raw))
	}

	// Uninstall removes empty permissions.allow and empty permissions object cleanly.
	if _, err := UninstallMCP(MCPInstallOptions{
		Agents:  []string{"antigravity"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "https://mcp.23step.com/mcp",
	}); err != nil {
		t.Fatalf("UninstallMCP cloud: %v", err)
	}
	rawAfter, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json after uninstall: %v", err)
	}
	var docAfter map[string]any
	if err := json.Unmarshal(rawAfter, &docAfter); err != nil {
		t.Fatalf("unmarshal settings.json after uninstall: %v", err)
	}
	if _, exists := docAfter["permissions"]; exists {
		t.Fatalf("expected empty permissions key to be pruned on uninstall, got: %s", string(rawAfter))
	}

	// Verify Deny > Ask > Allow and toolPermission semantics in hasAntigravityMCPAllowRule.
	for _, tc := range []struct {
		name string
		doc  map[string]any
		want bool
	}{
		{name: "exact_server_allow", doc: map[string]any{"permissions": map[string]any{"allow": []string{"mcp(23step/*)"}}}, want: true},
		{name: "global_wildcard_allow", doc: map[string]any{"permissions": map[string]any{"allow": []string{"mcp(*)"}}}, want: true},
		{name: "deny_overrides_allow", doc: map[string]any{"permissions": map[string]any{"allow": []string{"mcp(23step/*)"}, "deny": []string{"mcp(23step/*)"}}}, want: false},
		{name: "ask_overrides_allow", doc: map[string]any{"permissions": map[string]any{"allow": []string{"mcp(23step/*)"}, "ask": []string{"mcp(*)"}}}, want: false},
		{name: "always_proceed", doc: map[string]any{"toolPermission": "always-proceed"}, want: true},
		{name: "deny_overrides_always_proceed", doc: map[string]any{"toolPermission": "always-proceed", "permissions": map[string]any{"deny": []string{"mcp(23step/*)"}}}, want: false},
		{name: "strict_overrides_allow", doc: map[string]any{"toolPermission": "strict", "permissions": map[string]any{"allow": []string{"mcp(23step/*)"}}}, want: false},
		{name: "empty_defaults_to_ask", doc: map[string]any{"trustedWorkspaces": []string{"/tmp"}}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "settings.json")
			b, _ := json.Marshal(tc.doc)
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := hasAntigravityMCPAllowRule(p, "23step"); got != tc.want {
				t.Fatalf("hasAntigravityMCPAllowRule(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	// Malformed permissions field must return an error rather than clobbering user settings.
	badPath := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(badPath, []byte(`{"permissions": "invalid"}`), 0o600); err != nil {
		t.Fatalf("write bad settings: %v", err)
	}
	if _, err := upsertAntigravityMCPAllowRule(badPath, "23step"); err == nil {
		t.Fatalf("expected error for non-object permissions field")
	}
}
