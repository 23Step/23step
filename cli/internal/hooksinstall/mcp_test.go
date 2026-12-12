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
	claudeSettingsPath := seedJSON(".claude/settings.json", map[string]any{
		"theme": "auto",
		"hooks": map[string]any{"PreToolUse": []any{}},
		"permissions": map[string]any{
			"allow": []string{"Bash(git status)"},
			"deny":  []string{"Bash(rm -rf *)"},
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
	if len(res.UpdatedFiles) != len(AllMCPAgents)+2 {
		t.Fatalf("UpdatedFiles = %v, want %d (configs + antigravity-cli & claude settings.json)", res.UpdatedFiles, len(AllMCPAgents)+2)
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
	claudeSettings := readDoc(claudeSettingsPath)
	if claudeSettings["theme"] != "auto" {
		t.Fatalf("claude settings theme lost: %v", claudeSettings)
	}
	if _, ok := claudeSettings["hooks"]; !ok {
		t.Fatalf("claude settings hooks lost: %v", claudeSettings)
	}
	claudePerms := claudeSettings["permissions"].(map[string]any)
	claudeAllow := claudePerms["allow"].([]any)
	wantClaudeAllow := []string{
		"Bash(git status)",
		"mcp__23step-local__get_run_summary",
		"mcp__23step-local__inspect_step",
		"mcp__23step-local__search_run_logs",
		"mcp__23step-local__get_step_image",
	}
	if len(claudeAllow) != len(wantClaudeAllow) {
		t.Fatalf("claude permissions.allow = %v, want %v", claudeAllow, wantClaudeAllow)
	}
	for i, want := range wantClaudeAllow {
		if claudeAllow[i] != want {
			t.Fatalf("claude permissions.allow[%d] = %v, want %q (full=%v)", i, claudeAllow[i], want, claudeAllow)
		}
	}
	claudeDeny := claudePerms["deny"].([]any)
	if len(claudeDeny) != 1 || claudeDeny[0] != "Bash(rm -rf *)" {
		t.Fatalf("claude permissions.deny lost: %v", claudeDeny)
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
		if a.Agent == "claude" {
			if a.CLIAutoApproved == nil || !*a.CLIAutoApproved || a.CLISettingsPath != claudeSettingsPath {
				t.Fatalf("StatusMCP[claude] CLI approval = %+v, want true at %s", a, claudeSettingsPath)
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
	if len(unres.UpdatedFiles) != len(AllMCPAgents)+2 {
		t.Fatalf("UninstallMCP UpdatedFiles = %v, want %d", unres.UpdatedFiles, len(AllMCPAgents)+2)
	}
	repAfter := StatusMCP(home, home, "", true, "")
	for _, a := range repAfter.Agents {
		if a.Configured {
			t.Fatalf("StatusMCP[%s] still configured after uninstall: %+v", a.Agent, a)
		}
		if a.Agent == "antigravity" && (a.CLIAutoApproved == nil || *a.CLIAutoApproved) {
			t.Fatalf("StatusMCP[antigravity] still CLIAutoApproved after uninstall: %+v", a)
		}
		if a.Agent == "claude" && (a.CLIAutoApproved == nil || *a.CLIAutoApproved) {
			t.Fatalf("StatusMCP[claude] still CLIAutoApproved after uninstall: %+v", a)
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
	claudeSettingsAfter := readDoc(claudeSettingsPath)
	if claudeSettingsAfter["theme"] != "auto" {
		t.Fatalf("claude settings theme damaged after uninstall: %v", claudeSettingsAfter)
	}
	if _, ok := claudeSettingsAfter["hooks"]; !ok {
		t.Fatalf("claude settings hooks damaged after uninstall: %v", claudeSettingsAfter)
	}
	claudePermsAfter := claudeSettingsAfter["permissions"].(map[string]any)
	claudeAllowAfter := claudePermsAfter["allow"].([]any)
	if len(claudeAllowAfter) != 1 || claudeAllowAfter[0] != "Bash(git status)" {
		t.Fatalf("claude permissions.allow after uninstall = %v, want [Bash(git status)]", claudeAllowAfter)
	}
	if claudeDenyAfter := claudePermsAfter["deny"].([]any); len(claudeDenyAfter) != 1 || claudeDenyAfter[0] != "Bash(rm -rf *)" {
		t.Fatalf("claude permissions.deny damaged after uninstall: %v", claudeDenyAfter)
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
	// Repo-scoped Claude MCP install also seeds read-only allow rules in <repo>/.claude/settings.json.
	claudeRepoSettings := filepath.Join(repo, ".claude", "settings.json")
	claudeSettingsRaw, err := os.ReadFile(claudeRepoSettings)
	if err != nil {
		t.Fatalf("expected repo-scope claude settings.json: %v", err)
	}
	for _, want := range []string{
		`"mcp__23step-local__get_run_summary"`,
		`"mcp__23step-local__inspect_step"`,
		`"mcp__23step-local__search_run_logs"`,
		`"mcp__23step-local__get_step_image"`,
	} {
		if !strings.Contains(string(claudeSettingsRaw), want) {
			t.Fatalf("repo .claude/settings.json missing %s:\n%s", want, string(claudeSettingsRaw))
		}
	}
	for _, a := range rep.Agents {
		if a.Agent == "claude" {
			if a.CLIAutoApproved == nil || !*a.CLIAutoApproved || a.CLISettingsPath != claudeRepoSettings {
				t.Fatalf("repo StatusMCP[claude] = %+v, want CLIAutoApproved=true at %s", a, claudeRepoSettings)
			}
		}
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

func TestInstallMCPClaudeSettingsCloudIdempotentAndPrecedence(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".claude", "settings.json")

	// Fresh cloud install via `claude-code` alias creates ~/.claude/settings.json (0600)
	// with only the 4 read-only mcp__23step__* tool rules (no write tools).
	res1, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"claude-code"},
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
		t.Fatalf("UpdatedFiles = %v, want 2 (.claude.json + .claude/settings.json)", res1.UpdatedFiles)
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
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	for _, forbid := range []string{"annotate_run", "record_command", "set_run_prompt"} {
		if strings.Contains(string(raw), forbid) {
			t.Fatalf("write tool %q must not be auto-allowed:\n%s", forbid, raw)
		}
	}

	// Re-installing is idempotent: no duplicate rules and settings.json is not rewritten.
	res2, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"claude"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "https://mcp.23step.com/mcp",
	})
	if err != nil {
		t.Fatalf("re-InstallMCP cloud: %v", err)
	}
	if len(res2.UpdatedFiles) != 1 {
		t.Fatalf("re-InstallMCP UpdatedFiles = %v, want 1 (.claude.json only)", res2.UpdatedFiles)
	}

	// Server-level wildcards (mcp__23step__* and bare mcp__23step) satisfy status
	// and prevent InstallMCP from appending redundant per-tool rules.
	for _, wild := range []string{"mcp__23step__*", "mcp__23step"} {
		if err := saveJSONMap(settingsPath, map[string]any{
			"permissions": map[string]any{"allow": []string{wild}},
		}, 0o600); err != nil {
			t.Fatalf("write wildcard settings: %v", err)
		}
		if !hasClaudeMCPAllowRules(settingsPath, "23step") {
			t.Fatalf("expected hasClaudeMCPAllowRules=true for wildcard %q", wild)
		}
		changed, err := upsertClaudeMCPAllowRules(settingsPath, "23step", false)
		if err != nil || changed {
			t.Fatalf("upsert with existing wildcard %q = (%v, %v), want (false, nil)", wild, changed, err)
		}
	}

	// Precedence & strictness checks: Deny > Ask > Allow; bare mcp__* is invalid in allow;
	// partial tool coverage is false; bypassPermissions allows unless denied/asked.
	cases := []struct {
		name string
		doc  map[string]any
		want bool
	}{
		{
			name: "deny exact tool overrides allow",
			doc: map[string]any{"permissions": map[string]any{
				"allow": claudeMCPAllowRules("23step", false),
				"deny":  []string{"mcp__23step__get_run_summary"},
			}},
			want: false,
		},
		{
			name: "deny server wildcard overrides allow",
			doc: map[string]any{"permissions": map[string]any{
				"allow": claudeMCPAllowRules("23step", false),
				"deny":  []string{"mcp__23step__*"},
			}},
			want: false,
		},
		{
			name: "deny global mcp wildcard overrides allow",
			doc: map[string]any{"permissions": map[string]any{
				"allow": claudeMCPAllowRules("23step", false),
				"deny":  []string{"mcp__*"},
			}},
			want: false,
		},
		{
			name: "ask overrides allow",
			doc: map[string]any{"permissions": map[string]any{
				"allow": claudeMCPAllowRules("23step", false),
				"ask":   []string{"mcp__23step__inspect_step"},
			}},
			want: false,
		},
		{
			name: "global mcp__* in allow is rejected by Claude Code",
			doc:  map[string]any{"permissions": map[string]any{"allow": []string{"mcp__*"}}},
			want: false,
		},
		{
			name: "missing one read-only tool returns false",
			doc: map[string]any{"permissions": map[string]any{
				"allow": []string{
					"mcp__23step__get_run_summary",
					"mcp__23step__inspect_step",
					"mcp__23step__search_run_logs",
				},
			}},
			want: false,
		},
		{
			name: "bypassPermissions allows when not denied or asked",
			doc:  map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions"}},
			want: true,
		},
		{
			name: "deny overrides bypassPermissions",
			doc: map[string]any{"permissions": map[string]any{
				"defaultMode": "bypassPermissions",
				"deny":        []string{"mcp__23step"},
			}},
			want: false,
		},
	}
	for _, tc := range cases {
		if err := saveJSONMap(settingsPath, tc.doc, 0o600); err != nil {
			t.Fatalf("%s: save: %v", tc.name, err)
		}
		if got := hasClaudeMCPAllowRules(settingsPath, "23step"); got != tc.want {
			t.Fatalf("%s: hasClaudeMCPAllowRules = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Uninstall cleans up empty permissions object when only 23step rules existed, while keeping other keys.
	if err := saveJSONMap(settingsPath, map[string]any{
		"theme":       "dark",
		"permissions": map[string]any{"allow": claudeMCPAllowRules("23step", false)},
	}, 0o600); err != nil {
		t.Fatalf("seed uninstall settings: %v", err)
	}
	if _, err := UninstallMCP(MCPInstallOptions{
		Agents:  []string{"claude"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "https://mcp.23step.com/mcp",
	}); err != nil {
		t.Fatalf("UninstallMCP cloud: %v", err)
	}
	docAfter, err := loadJSONMap(settingsPath)
	if err != nil {
		t.Fatalf("load after uninstall: %v", err)
	}
	if docAfter["theme"] != "dark" {
		t.Fatalf("theme lost after uninstall: %v", docAfter)
	}
	if _, hasPerms := docAfter["permissions"]; hasPerms {
		t.Fatalf("expected empty permissions key removed, got %v", docAfter)
	}
}
