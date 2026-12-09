package watchtower

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	reMCPPrefix    = regexp.MustCompile(`^mcp__([a-zA-Z0-9._-]+)__([a-zA-Z0-9._:-]+)$`)
	reSkillPath    = regexp.MustCompile(`(?i)([^\s"'` + "`" + `<>]+/([^/\s"'` + "`" + `<>]+)/SKILL\.md)\b`)
	reRuleFilePath = regexp.MustCompile(`(?i)(?:^|[\s"'` + "`" + `/])(AGENTS\.md|CLAUDE\.md|GEMINI\.md|\.cursorrules|\.windsurfrules|copilot-instructions\.md|\.cursor/rules/[^\s"'` + "`" + `]+\.mdc)\b`)
)

// ParseMCPToolName splits common MCP tool naming conventions across harnesses:
//   - "mcp__server__tool" (Claude Code / Cursor / Codex)
//   - "server:tool" (MCP proxy / custom)
//   - "call_mcp_tool" with ServerName + ToolName inside JSON args (Antigravity)
func ParseMCPToolName(toolName, argsJSON string) (server, tool string, isMCP bool) {
	tn := strings.TrimSpace(toolName)
	if tn == "" {
		return "", "", false
	}
	if m := reMCPPrefix.FindStringSubmatch(tn); len(m) == 3 {
		return m[1], m[2], true
	}
	if strings.EqualFold(tn, "call_mcp_tool") || strings.EqualFold(tn, "mcp_call") {
		var obj map[string]any
		if json.Unmarshal([]byte(argsJSON), &obj) == nil {
			srv := stringField(obj, "ServerName", "server_name", "server")
			t := stringField(obj, "ToolName", "tool_name", "tool")
			if srv != "" || t != "" {
				return nonEmpty(srv, "unknown"), nonEmpty(t, tn), true
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(tn), "mcp.") {
		rest := tn[4:]
		if dot := strings.IndexByte(rest, '.'); dot > 0 && dot < len(rest)-1 {
			return rest[:dot], rest[dot+1:], true
		}
	}
	if idx := strings.IndexByte(tn, ':'); idx > 0 && idx < len(tn)-1 && !strings.Contains(tn, "://") && !strings.HasPrefix(tn, "default_api:") {
		return tn[:idx], tn[idx+1:], true
	}
	return "", tn, false
}

func stringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ExtractInventoryFromEvent passively derives MCP servers, MCP tools, built-in
// tools, skills (SKILL.md), and standing rule files from a single trace event.
func ExtractInventoryFromEvent(kind, toolName, text, args, harness, repo, hostname, runID, shareID string, tsUnix int64) []InventoryReportItem {
	var out []InventoryReportItem
	seen := make(map[string]bool)
	add := func(it InventoryReportItem) {
		it.Name = strings.TrimSpace(it.Name)
		if it.Name == "" || len(it.Name) > 200 {
			return
		}
		key := it.Kind + "\x00" + it.ServerName + "\x00" + it.Name
		if seen[key] {
			return
		}
		seen[key] = true
		it.Harness = harness
		it.Repo = repo
		it.Hostname = hostname
		it.RunID = runID
		it.ShareID = shareID
		it.ObservedAtUnix = tsUnix
		if it.CallIncrement <= 0 {
			it.CallIncrement = 1
		}
		out = append(out, it)
	}

	if kind == "tool_call" && toolName != "" {
		cleanTool := strings.TrimPrefix(strings.TrimSpace(toolName), "default_api:")
		if srv, t, ok := ParseMCPToolName(cleanTool, args); ok {
			add(InventoryReportItem{Kind: InvMCPServer, Name: srv, ServerName: srv})
			add(InventoryReportItem{Kind: InvMCPTool, Name: t, ServerName: srv})
		} else {
			add(InventoryReportItem{Kind: InvTool, Name: cleanTool})
		}
	}

	hay := args
	if len(hay) > 8192 {
		hay = hay[:8192]
	}
	if kind == "tool_call" || kind == "user_prompt" {
		if m := reSkillPath.FindAllStringSubmatch(hay+"\n"+text, 8); len(m) > 0 {
			for _, g := range m {
				skillDir := strings.TrimSpace(g[2])
				if skillDir == "" || skillDir == "." {
					skillDir = filepath.Base(filepath.Dir(g[1]))
				}
				add(InventoryReportItem{
					Kind:       InvSkill,
					Name:       skillDir,
					SourcePath: g[1],
				})
			}
		}
		if kind == "tool_call" {
			if m := reRuleFilePath.FindAllStringSubmatch(hay, 8); len(m) > 0 {
				for _, g := range m {
					add(InventoryReportItem{
						Kind:       InvRuleFile,
						Name:       strings.TrimSpace(g[1]),
						SourcePath: strings.TrimSpace(g[1]),
					})
				}
			}
		}
	}
	return out
}
