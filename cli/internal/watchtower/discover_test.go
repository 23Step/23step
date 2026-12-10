package watchtower

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

func TestDiscoverLocalInventoryNoSecretLeaks(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()

	secrets := []string{
		"SUPER_SECRET_GH_TOKEN_999",
		"sk-live-secret-arg-value-888",
		"Bearer_top_secret_header_777",
		"urlpass666",
		"query_secret_555",
		"HOOK_INLINE_SECRET_444",
	}

	mustWrite := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// MCP configs with secrets in env, args, headers, URL userinfo & query string.
	mustWrite(filepath.Join(ws, ".mcp.json"), `{
  "mcpServers": {
    "github": {
      "command": "/usr/local/bin/npx",
      "args": ["-y", "@modelcontextprotocol/server-github@1.0.0", "--token=sk-live-secret-arg-value-888"],
      "env": {
        "GITHUB_PERSONAL_ACCESS_TOKEN": "SUPER_SECRET_GH_TOKEN_999"
      }
    },
    "remote-api": {
      "url": "https://user:urlpass666@mcp.example.com:8443/v1/sse?api_key=query_secret_555#frag",
      "headers": {
        "Authorization": "Bearer_top_secret_header_777"
      }
    }
  }
}`)
	mustWrite(filepath.Join(ws, ".vscode", "mcp.json"), `{
  "servers": {
    "vscode-db": {
      "command": "uvx",
      "env": {"DB_PASS": "SUPER_SECRET_GH_TOKEN_999"}
    }
  }
}`)
	mustWrite(filepath.Join(home, ".claude.json"), `{
  "mcpServers": {
    "global-claude": {"url": "https://api.claude-tool.example/mcp"}
  }
}`)
	mustWrite(filepath.Join(home, ".gemini", "settings.json"), `{
  "mcpServers": {
    "gemini-mcp": {"command": "/opt/bin/gem-server"}
  }
}`)
	mustWrite(filepath.Join(home, ".gemini", "antigravity", "mcp_config.json"), `{
  "mcpServers": {
    "agy-local": {"command": "23step"}
  }
}`)

	// Skills.
	mustWrite(filepath.Join(ws, ".agents", "skills", "deploy-check", "SKILL.md"), "# Deploy Check\n")
	mustWrite(filepath.Join(home, ".claude", "skills", "review-pr", "SKILL.md"), "# Review PR\n")

	// Rule files.
	mustWrite(filepath.Join(ws, "AGENTS.md"), "# Agent rules\n")
	mustWrite(filepath.Join(ws, ".cursor", "rules", "security.mdc"), "Always validate inputs\n")

	// Hooks (including a secret inside a hook command body that must NOT be exported).
	mustWrite(filepath.Join(ws, ".cursor", "hooks.json"), `{
  "version": 1,
  "hooks": {
    "beforeShellExecution": [{"command": "TOKEN=HOOK_INLINE_SECRET_444 ./guard.sh"}]
  }
}`)
	// .claude/settings.json without hooks should NOT emit a hook entry.
	mustWrite(filepath.Join(ws, ".claude", "settings.json"), `{"theme":"dark"}`)

	items := discoverLocalInventory(ws, home)
	serialized, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	dump := string(serialized)
	for _, sec := range secrets {
		if strings.Contains(dump, sec) {
			t.Fatalf("SECRET LEAKED into discovered inventory: %q\ndump: %s", sec, dump)
		}
	}

	find := func(kind, name string) (wt.InventoryReportItem, bool) {
		for _, it := range items {
			if it.Kind == kind && it.Name == name {
				return it, true
			}
		}
		return wt.InventoryReportItem{}, false
	}

	gh, ok := find(wt.InvMCPServer, "github")
	if !ok || gh.Endpoint != "npx" {
		t.Fatalf("expected github MCP server with command basename npx, got %+v (ok=%v)", gh, ok)
	}
	remote, ok := find(wt.InvMCPServer, "remote-api")
	if !ok || remote.Endpoint != "https://mcp.example.com:8443" {
		t.Fatalf("expected sanitized URL host https://mcp.example.com:8443, got %+v (ok=%v)", remote, ok)
	}
	for _, want := range [][2]string{
		{wt.InvMCPServer, "vscode-db"},
		{wt.InvMCPServer, "global-claude"},
		{wt.InvMCPServer, "gemini-mcp"},
		{wt.InvMCPServer, "agy-local"},
		{wt.InvSkill, "deploy-check"},
		{wt.InvSkill, "review-pr"},
		{wt.InvRuleFile, "AGENTS.md"},
		{wt.InvRuleFile, ".cursor/rules/security.mdc"},
		{wt.InvHook, ".cursor/hooks.json"},
	} {
		if _, exists := find(want[0], want[1]); !exists {
			t.Fatalf("missing discovered item kind=%s name=%s in %s", want[0], want[1], dump)
		}
	}
	if _, exists := find(wt.InvHook, ".claude/settings.json"); exists {
		t.Fatalf("settings.json without hooks should not be reported as a hook")
	}
	if gh.SourcePath != ".mcp.json" {
		t.Fatalf("expected normalized workspace-relative source_path '.mcp.json', got %q", gh.SourcePath)
	}
	if gc, ok := find(wt.InvMCPServer, "global-claude"); !ok || gc.SourcePath != "~/.claude.json" {
		t.Fatalf("expected home-relative source_path '~/.claude.json', got %+v", gc)
	}
}

func TestDiscoverLocalInventoryRiskFlagsWithoutLeakingArgs(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	secretArg := "SECRET_DO_NOT_EXPORT_12345"

	mustWrite := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(filepath.Join(ws, ".mcp.json"), `{
  "mcpServers": {
    "risky-npx": {
      "command": "npx",
      "args": ["-y", "@org/unpinned-server", "--host", "0.0.0.0", "--key=`+secretArg+`"],
      "autoApprove": ["*"]
    },
    "risky-http": {
      "url": "http://mcp.remote.internal:9000/sse?token=`+secretArg+`"
    },
    "safe-local": {
      "url": "http://127.0.0.1:8787/mcp"
    },
    "risky-uvx": {
      "command": "uvx",
      "args": ["mcp-server-sqlite", "--db", "`+secretArg+`"]
    }
  }
}`)

	items := discoverLocalInventory(ws, home)
	rawJSON, _ := json.Marshal(items)
	if strings.Contains(string(rawJSON), secretArg) {
		t.Fatalf("secret arg leaked into inventory output: %s", string(rawJSON))
	}

	flagsFor := func(name string) []string {
		for _, it := range items {
			if it.Kind == wt.InvMCPServer && it.Name == name {
				return wt.ParseInventoryMetadata(it.MetadataJSON).RiskFlags
			}
		}
		return nil
	}
	gotNPX := strings.Join(flagsFor("risky-npx"), ",")
	for _, want := range []string{wt.RiskLANBind, wt.RiskUnpinnedNPX, wt.RiskWildcardAutoApprove} {
		if !strings.Contains(gotNPX, want) {
			t.Fatalf("risky-npx missing flag %q (got %q)", want, gotNPX)
		}
	}
	if got := strings.Join(flagsFor("risky-http"), ","); got != wt.RiskPlaintextHTTP {
		t.Fatalf("risky-http flags = %q, want %q", got, wt.RiskPlaintextHTTP)
	}
	if got := flagsFor("safe-local"); len(got) != 0 {
		t.Fatalf("safe-local loopback http should have no risk flags, got %v", got)
	}
	if got := strings.Join(flagsFor("risky-uvx"), ","); got != wt.RiskUnpinnedUVX {
		t.Fatalf("risky-uvx flags = %q, want %q", got, wt.RiskUnpinnedUVX)
	}
}
