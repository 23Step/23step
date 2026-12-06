package hooksinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopilotHooksInstallMergeStatusAndUninstall(t *testing.T) {
	for _, tc := range []struct {
		name    string
		alias   string
		global  bool
		relPath string
	}{
		{name: "repo_github_copilot", alias: "github-copilot", global: false, relPath: filepath.Join(".github", "hooks", "23step.json")},
		{name: "global_copilot_cli", alias: "copilot-cli", global: true, relPath: filepath.Join(".copilot", "hooks", "23step.json")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfgPath := filepath.Join(root, tc.relPath)
			if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			// Seed an unrelated user hook to confirm merge preserves it.
			seed := `{"version":1,"hooks":{"sessionStart":[{"type":"command","bash":"echo keep-me"}]}}`
			if err := os.WriteFile(cfgPath, []byte(seed), 0o644); err != nil {
				t.Fatalf("seed: %v", err)
			}

			res, err := Install(InstallOptions{
				Agents:  []string{tc.alias},
				Global:  tc.global,
				RootDir: root,
				HomeDir: root,
			})
			if err != nil {
				t.Fatalf("Install: %v", err)
			}
			if len(res.Agents) != 1 || res.Agents[0] != "copilot" {
				t.Fatalf("Agents = %v, want [copilot]", res.Agents)
			}

			// Reinstall must stay idempotent (no duplicate 23step entries).
			if _, err := Install(InstallOptions{
				Agents:  []string{"copilot"},
				Global:  tc.global,
				RootDir: root,
				HomeDir: root,
			}); err != nil {
				t.Fatalf("reinstall: %v", err)
			}

			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read %s: %v", cfgPath, err)
			}
			var doc struct {
				Version int                         `json:"version"`
				Hooks   map[string][]map[string]any `json:"hooks"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if doc.Version != 1 {
				t.Fatalf("version = %d, want 1", doc.Version)
			}
			if got := len(doc.Hooks["sessionStart"]); got != 2 {
				t.Fatalf("sessionStart len = %d, want 2 (1 user + 1 23step): %s", got, string(raw))
			}
			for _, ev := range []string{
				"sessionStart", "sessionEnd", "userPromptSubmitted",
				"preToolUse", "postToolUse", "agentStop",
				"subagentStart", "subagentStop", "errorOccurred",
			} {
				entries := doc.Hooks[ev]
				if len(entries) == 0 {
					t.Fatalf("missing event %q", ev)
				}
				last := entries[len(entries)-1]
				bashCmd, _ := last["bash"].(string)
				if last["type"] != "command" || !strings.Contains(bashCmd, "--copilot --event "+ev) {
					t.Fatalf("event %q entry = %#v, want command with --copilot --event %s", ev, last, ev)
				}
			}

			st := Status(root, root, root, tc.global, "", "")
			found := false
			for _, a := range st.Agents {
				if a.Agent == "copilot" {
					found = true
					if !a.Configured || a.ConfigPath != cfgPath {
						t.Fatalf("Status copilot = %+v, want configured at %s", a, cfgPath)
					}
				}
			}
			if !found {
				t.Fatalf("copilot missing from Status: %+v", st.Agents)
			}

			if _, err := Uninstall(InstallOptions{
				Agents:  []string{"copilot"},
				Global:  tc.global,
				RootDir: root,
				HomeDir: root,
			}); err != nil {
				t.Fatalf("Uninstall: %v", err)
			}
			after, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read after uninstall: %v", err)
			}
			if !strings.Contains(string(after), "keep-me") {
				t.Fatalf("user hook lost after uninstall: %s", string(after))
			}
			if strings.Contains(string(after), "step23_otel.py") {
				t.Fatalf("23step hook remained after uninstall: %s", string(after))
			}
		})
	}
}

func TestCopilotMCPInstallAndUninstall(t *testing.T) {
	home := t.TempDir()
	if _, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"github-copilot"},
		Global:  true,
		RootDir: home,
		HomeDir: home,
		MCPURL:  "https://mcp.23step.com/mcp",
	}); err != nil {
		t.Fatalf("InstallMCP: %v", err)
	}
	cfgPath := filepath.Join(home, ".copilot", "mcp-config.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read mcp-config.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	servers := doc["mcpServers"].(map[string]any)
	entry := servers["23step"].(map[string]any)
	if entry["type"] != "http" || entry["url"] != "https://mcp.23step.com/mcp" {
		t.Fatalf("unexpected entry: %#v", entry)
	}
	tools, _ := entry["tools"].([]any)
	if len(tools) != 1 || tools[0] != "*" {
		t.Fatalf("tools = %#v, want [\"*\"]", entry["tools"])
	}

	// Repo scope uses .github/mcp.json (verified against `copilot mcp --help`).
	repo := t.TempDir()
	if _, err := InstallMCP(MCPInstallOptions{
		Agents:  []string{"copilot"},
		Global:  false,
		RootDir: repo,
		HomeDir: repo,
		MCPURL:  "http://127.0.0.1:8787/mcp",
	}); err != nil {
		t.Fatalf("InstallMCP repo: %v", err)
	}
	repoCfg := filepath.Join(repo, ".github", "mcp.json")
	if _, err := os.Stat(repoCfg); err != nil {
		t.Fatalf("expected %s to exist: %v", repoCfg, err)
	}
}
