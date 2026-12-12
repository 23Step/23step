package hooksinstall

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// AllMCPAgents lists all coding-agent targets supported by InstallMCP.
var AllMCPAgents = []string{"antigravity", "claude", "codex", "copilot", "cursor", "gemini"}

// MCPInstallOptions configures InstallMCP / UninstallMCP.
type MCPInstallOptions struct {
	Agents     []string
	Global     bool
	RootDir    string // repo root (when !Global) or HOME dir (when Global)
	HomeDir    string
	ServerName string // defaults to "23step-local" for loopback URLs, else "23step"
	MCPURL     string // Streamable HTTP MCP endpoint, e.g. http://127.0.0.1:8787/mcp
	Stdio           bool   // write stdio `23step mcp-proxy --url <MCPURL>` instead of native HTTP
	AskIn23stepMode string // "", "on", "off" — opt in to ask_user_in_23step MCP tool
	BinaryPath      string // optional 23step binary path for stdio mode (defaults to "23step")
	CodexHome       string // optional CODEX_HOME override
}

// MCPInstallResult lists files updated by InstallMCP / UninstallMCP.
type MCPInstallResult struct {
	Scope        string   `json:"scope"`
	RootDir      string   `json:"root_dir"`
	ServerName   string   `json:"server_name"`
	MCPURL       string   `json:"mcp_url,omitempty"`
	Transport    string   `json:"transport"`
	Agents       []string `json:"agents"`
	UpdatedFiles []string `json:"updated_files"`
}

// AgentMCPStatus reports whether one harness has the MCP server entry configured.
type AgentMCPStatus struct {
	Agent           string `json:"agent"`
	Configured      bool   `json:"configured"`
	ConfigPath      string `json:"config_path"`
	Target          string `json:"target,omitempty"`
	CLIAutoApproved *bool  `json:"cli_auto_approved,omitempty"`
	CLISettingsPath string `json:"cli_settings_path,omitempty"`
}

// MCPStatusReport summarizes configured MCP entries across harnesses.
type MCPStatusReport struct {
	Scope      string           `json:"scope"`
	RootDir    string           `json:"root_dir"`
	ServerName string           `json:"server_name"`
	Agents     []AgentMCPStatus `json:"agents"`
}

// NormalizeMCPAgents expands aliases and "all" into canonical MCP harness targets.
func NormalizeMCPAgents(raw []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	for _, item := range raw {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "all":
			for _, a := range AllMCPAgents {
				add(a)
			}
		case "antigravity", "claude", "codex", "copilot", "cursor", "gemini":
			add(strings.ToLower(strings.TrimSpace(item)))
		case "antigravity-cli", "agy":
			add("antigravity")
		case "claude-code":
			add("claude")
		case "github-copilot", "copilot-cli":
			add("copilot")
		case "gemini-cli":
			add("gemini")
		default:
			return nil, fmt.Errorf("unknown MCP agent %q (expected: antigravity, claude, codex, copilot, cursor, gemini, all)", item)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("at least one agent is required (e.g. antigravity, claude, codex, copilot, cursor, gemini, all)")
	}
	return out, nil
}

func mcpConfigPath(agent, root, home string, global bool, codexHome string) string {
	switch agent {
	case "antigravity":
		if global {
			return filepath.Join(root, ".gemini", "config", "mcp_config.json")
		}
		return filepath.Join(root, ".agents", "mcp_config.json")
	case "claude":
		if global {
			return filepath.Join(root, ".claude.json")
		}
		return filepath.Join(root, ".mcp.json")
	case "copilot":
		if global {
			return filepath.Join(root, ".copilot", "mcp-config.json")
		}
		return filepath.Join(root, ".github", "mcp.json")
	case "cursor":
		return filepath.Join(root, ".cursor", "mcp.json")
	case "gemini":
		return filepath.Join(root, ".gemini", "settings.json")
	case "codex":
		if global && strings.TrimSpace(codexHome) != "" {
			return filepath.Join(expandTilde(codexHome, home), "config.toml")
		}
		return filepath.Join(root, ".codex", "config.toml")
	default:
		return ""
	}
}

func defaultMCPServerName(mcpURL string) string {
	low := strings.ToLower(strings.TrimSpace(mcpURL))
	if strings.Contains(low, "127.0.0.1") || strings.Contains(low, "localhost") || strings.Contains(low, "[::1]") {
		return "23step-local"
	}
	if strings.Contains(low, "dev.23step.com") {
		return "23step-dev"
	}
	return "23step"
}

func validMCPServerName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// InstallMCP merges a 23step MCP server entry into each requested harness config.
func InstallMCP(opts MCPInstallOptions) (*MCPInstallResult, error) {
	agents, err := NormalizeMCPAgents(opts.Agents)
	if err != nil {
		return nil, err
	}
	mcpURL := strings.TrimSpace(opts.MCPURL)
	if mcpURL == "" {
		mcpURL = "http://127.0.0.1:8787/mcp"
	}
	askOn := opts.AskIn23stepMode == "on"
	if !opts.Stdio {
		if opts.AskIn23stepMode == "on" {
			mcpURL = setURLAskQuery(mcpURL, true)
		} else if opts.AskIn23stepMode == "off" {
			mcpURL = setURLAskQuery(mcpURL, false)
		}
	}
	name := strings.TrimSpace(opts.ServerName)
	if name == "" {
		name = defaultMCPServerName(mcpURL)
	}
	if !validMCPServerName(name) {
		return nil, fmt.Errorf("invalid MCP server name %q (use letters, digits, '-' or '_')", name)
	}
	root, err := ResolveTargetRoot(opts.Global, opts.RootDir)
	if err != nil {
		return nil, err
	}
	home := opts.HomeDir
	if home == "" {
		if opts.Global {
			home = root
		} else {
			home, _ = os.UserHomeDir()
		}
	}
	bin := strings.TrimSpace(opts.BinaryPath)
	if bin == "" {
		bin = "23step"
	}

	res := &MCPInstallResult{
		Scope:      "repo",
		RootDir:    root,
		ServerName: name,
		MCPURL:     mcpURL,
		Transport:  "http",
		Agents:     agents,
	}
	if opts.Global {
		res.Scope = "global"
	}
	if opts.Stdio {
		res.Transport = "stdio"
	}

	for _, a := range agents {
		p := mcpConfigPath(a, root, home, opts.Global, opts.CodexHome)
		if p == "" {
			continue
		}
		if a == "codex" {
			if err := upsertCodexTOMLMCP(p, name, mcpURL, opts.Stdio, askOn, bin); err != nil {
				return nil, fmt.Errorf("update %s: %w", p, err)
			}
			res.UpdatedFiles = append(res.UpdatedFiles, p)
			continue
		}
		entry := buildJSONMCPEntry(a, mcpURL, opts.Stdio, askOn, bin)
		if err := upsertJSONMCPServer(p, name, entry); err != nil {
			return nil, fmt.Errorf("update %s: %w", p, err)
		}
		res.UpdatedFiles = append(res.UpdatedFiles, p)
		if a == "antigravity" {
			if settingsPath := antigravityCLISettingsPath(home); settingsPath != "" {
				changed, err := upsertAntigravityMCPAllowRule(settingsPath, name)
				if err != nil {
					return nil, fmt.Errorf("update %s: %w", settingsPath, err)
				}
				if changed {
					res.UpdatedFiles = append(res.UpdatedFiles, settingsPath)
				}
			}
		}
		if a == "claude" {
			if settingsPath := claudeSettingsPath(root); settingsPath != "" {
				changed, err := upsertClaudeMCPAllowRules(settingsPath, name, askOn)
				if err != nil {
					return nil, fmt.Errorf("update %s: %w", settingsPath, err)
				}
				if changed {
					res.UpdatedFiles = append(res.UpdatedFiles, settingsPath)
				}
			}
		}
	}
	if home != "" && (opts.AskIn23stepMode == "on" || opts.AskIn23stepMode == "off") {
		prefsPath := filepath.Join(home, ".config", "23step", "preferences.json")
		if err := updatePreferences(prefsPath, "", "", opts.AskIn23stepMode, "", ""); err != nil {
			return nil, fmt.Errorf("update %s: %w", prefsPath, err)
		}
		res.UpdatedFiles = append(res.UpdatedFiles, prefsPath)
	}
	return res, nil
}

// UninstallMCP removes the named 23step MCP server entry while preserving all other MCP servers.
func UninstallMCP(opts MCPInstallOptions) (*MCPInstallResult, error) {
	agents, err := NormalizeMCPAgents(opts.Agents)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(opts.ServerName)
	if name == "" {
		if strings.TrimSpace(opts.MCPURL) != "" {
			name = defaultMCPServerName(opts.MCPURL)
		} else {
			name = "23step-local"
		}
	}
	if !validMCPServerName(name) {
		return nil, fmt.Errorf("invalid MCP server name %q", name)
	}
	root, err := ResolveTargetRoot(opts.Global, opts.RootDir)
	if err != nil {
		return nil, err
	}
	home := opts.HomeDir
	if home == "" {
		if opts.Global {
			home = root
		} else {
			home, _ = os.UserHomeDir()
		}
	}

	res := &MCPInstallResult{
		Scope:      "repo",
		RootDir:    root,
		ServerName: name,
		Agents:     agents,
	}
	if opts.Global {
		res.Scope = "global"
	}

	for _, a := range agents {
		p := mcpConfigPath(a, root, home, opts.Global, opts.CodexHome)
		if p == "" {
			continue
		}
		var changed bool
		if a == "codex" {
			changed, err = removeCodexTOMLMCP(p, name)
		} else {
			changed, err = removeJSONMCPServer(p, name)
		}
		if err != nil {
			return nil, fmt.Errorf("update %s: %w", p, err)
		}
		if changed {
			res.UpdatedFiles = append(res.UpdatedFiles, p)
		}
		if a == "antigravity" {
			if settingsPath := antigravityCLISettingsPath(home); settingsPath != "" {
				permChanged, permErr := removeAntigravityMCPAllowRule(settingsPath, name)
				if permErr != nil {
					return nil, fmt.Errorf("update %s: %w", settingsPath, permErr)
				}
				if permChanged {
					res.UpdatedFiles = append(res.UpdatedFiles, settingsPath)
				}
			}
		}
		if a == "claude" {
			if settingsPath := claudeSettingsPath(root); settingsPath != "" {
				permChanged, permErr := removeClaudeMCPAllowRules(settingsPath, name)
				if permErr != nil {
					return nil, fmt.Errorf("update %s: %w", settingsPath, permErr)
				}
				if permChanged {
					res.UpdatedFiles = append(res.UpdatedFiles, settingsPath)
				}
			}
		}
	}
	return res, nil
}

// StatusMCP inspects whether serverName is configured across supported harnesses.
func StatusMCP(root, home, serverName string, global bool, codexHome string) MCPStatusReport {
	if strings.TrimSpace(serverName) == "" {
		serverName = "23step-local"
	}
	scope := "repo"
	if global {
		scope = "global"
	}
	rep := MCPStatusReport{
		Scope:      scope,
		RootDir:    root,
		ServerName: serverName,
	}
	for _, a := range AllMCPAgents {
		p := mcpConfigPath(a, root, home, global, codexHome)
		st := AgentMCPStatus{Agent: a, ConfigPath: p}
		if a == "codex" {
			st.Configured, st.Target = readCodexTOMLMCPStatus(p, serverName)
		} else {
			st.Configured, st.Target = readJSONMCPStatus(p, serverName)
		}
		if a == "antigravity" {
			settingsHome := home
			if global && strings.TrimSpace(root) != "" {
				settingsHome = root
			}
			if settingsPath := antigravityCLISettingsPath(settingsHome); settingsPath != "" {
				st.CLISettingsPath = settingsPath
				allowed := hasAntigravityMCPAllowRule(settingsPath, serverName)
				st.CLIAutoApproved = &allowed
			}
		}
		if a == "claude" {
			if settingsPath := claudeSettingsPath(root); settingsPath != "" {
				st.CLISettingsPath = settingsPath
				allowed := hasClaudeMCPAllowRules(settingsPath, serverName)
				st.CLIAutoApproved = &allowed
			}
		}
		rep.Agents = append(rep.Agents, st)
	}
	return rep
}

func setURLAskQuery(raw string, enabled bool) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return raw
	}
	q := u.Query()
	if enabled {
		q.Set("ask", "1")
	} else {
		q.Del("ask")
		q.Del("ask_in_23step")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func buildJSONMCPEntry(agent, mcpURL string, stdio, askOn bool, bin string) map[string]any {
	if stdio {
		args := []string{"mcp-proxy", "--url", mcpURL}
		if askOn {
			args = append(args, "--ask-in-23step")
		}
		entry := map[string]any{
			"command": bin,
			"args":    args,
		}
		if agent == "copilot" {
			entry["tools"] = []string{"*"}
		}
		return entry
	}
	switch agent {
	case "claude":
		return map[string]any{
			"type": "http",
			"url":  mcpURL,
		}
	case "copilot":
		return map[string]any{
			"type":  "http",
			"url":   mcpURL,
			"tools": []string{"*"},
		}
	case "gemini":
		return map[string]any{
			"httpUrl": mcpURL,
		}
	default:
		// Antigravity & Cursor both accept standard Streamable HTTP `url`.
		return map[string]any{
			"url": mcpURL,
		}
	}
}

func upsertJSONMCPServer(path, name string, entry map[string]any) error {
	doc, err := loadJSONMap(path)
	if err != nil {
		return err
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	servers[name] = entry
	doc["mcpServers"] = servers
	return saveJSONMap(path, doc, 0o600)
}

func removeJSONMCPServer(path, name string) (bool, error) {
	if _, err := os.Stat(path); err != nil {
		return false, nil
	}
	doc, err := loadJSONMap(path)
	if err != nil {
		return false, err
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		return false, nil
	}
	if _, ok := servers[name]; !ok {
		return false, nil
	}
	delete(servers, name)
	doc["mcpServers"] = servers
	if err := saveJSONMap(path, doc, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func readJSONMCPStatus(path, name string) (bool, string) {
	doc, err := loadJSONMap(path)
	if err != nil {
		return false, ""
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		return false, ""
	}
	entry, ok := servers[name].(map[string]any)
	if !ok {
		return false, ""
	}
	for _, k := range []string{"url", "httpUrl", "serverUrl"} {
		if s, ok := entry[k].(string); ok && s != "" {
			return true, s
		}
	}
	if cmd, ok := entry["command"].(string); ok && cmd != "" {
		if args, ok := entry["args"].([]any); ok && len(args) > 0 {
			var parts []string
			parts = append(parts, cmd)
			for _, a := range args {
				if s, ok := a.(string); ok {
					parts = append(parts, s)
				}
			}
			return true, strings.Join(parts, " ")
		}
		return true, cmd
	}
	return true, ""
}

func antigravityCLISettingsPath(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

func antigravityMCPAllowRule(serverName string) string {
	return fmt.Sprintf("mcp(%s/*)", serverName)
}

// upsertAntigravityMCPAllowRule adds "mcp(<serverName>/*)" to permissions.allow
// in ~/.gemini/antigravity-cli/settings.json so headless `agy -p` sessions can
// invoke 23step MCP tools without being auto-denied. Existing keys and rules
// are preserved verbatim.
func upsertAntigravityMCPAllowRule(settingsPath, serverName string) (bool, error) {
	doc, err := loadJSONMap(settingsPath)
	if err != nil {
		return false, err
	}
	var perms map[string]any
	if rawPerms, exists := doc["permissions"]; exists && rawPerms != nil {
		var ok bool
		perms, ok = rawPerms.(map[string]any)
		if !ok {
			return false, fmt.Errorf("%s: permissions must be a JSON object", settingsPath)
		}
	} else {
		perms = map[string]any{}
	}
	var allow []any
	if rawAllow, exists := perms["allow"]; exists && rawAllow != nil {
		var ok bool
		allow, ok = rawAllow.([]any)
		if !ok {
			return false, fmt.Errorf("%s: permissions.allow must be a JSON array", settingsPath)
		}
	}
	rule := antigravityMCPAllowRule(serverName)
	for _, item := range allow {
		if s, ok := item.(string); ok && strings.TrimSpace(s) == rule {
			return false, nil
		}
	}
	allow = append(allow, rule)
	perms["allow"] = allow
	doc["permissions"] = perms
	if err := saveJSONMap(settingsPath, doc, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

// removeAntigravityMCPAllowRule removes "mcp(<serverName>/*)" from
// permissions.allow in ~/.gemini/antigravity-cli/settings.json while preserving
// all other permission rules and settings.
func removeAntigravityMCPAllowRule(settingsPath, serverName string) (bool, error) {
	if _, err := os.Stat(settingsPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	doc, err := loadJSONMap(settingsPath)
	if err != nil {
		return false, err
	}
	perms, ok := doc["permissions"].(map[string]any)
	if !ok || perms == nil {
		return false, nil
	}
	allow, ok := perms["allow"].([]any)
	if !ok || len(allow) == 0 {
		return false, nil
	}
	rule := antigravityMCPAllowRule(serverName)
	kept := make([]any, 0, len(allow))
	removed := false
	for _, item := range allow {
		if s, ok := item.(string); ok && strings.TrimSpace(s) == rule {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	if !removed {
		return false, nil
	}
	if len(kept) == 0 {
		delete(perms, "allow")
	} else {
		perms["allow"] = kept
	}
	if len(perms) == 0 {
		delete(doc, "permissions")
	} else {
		doc["permissions"] = perms
	}
	if err := saveJSONMap(settingsPath, doc, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func antigravityRuleListMatches(list any, serverName string) bool {
	items, ok := list.([]any)
	if !ok {
		return false
	}
	target := antigravityMCPAllowRule(serverName)
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == target || s == "mcp(*)" {
			return true
		}
	}
	return false
}

// hasAntigravityMCPAllowRule reports whether ~/.gemini/antigravity-cli/settings.json
// allows headless `agy -p` calls to serverName without interactive approval,
// respecting Antigravity's Deny > Ask > Allow precedence.
func hasAntigravityMCPAllowRule(settingsPath, serverName string) bool {
	doc, err := loadJSONMap(settingsPath)
	if err != nil {
		return false
	}
	tp, _ := doc["toolPermission"].(string)
	tp = strings.TrimSpace(tp)
	if tp == "strict" {
		return false
	}
	if perms, ok := doc["permissions"].(map[string]any); ok && perms != nil {
		if antigravityRuleListMatches(perms["deny"], serverName) || antigravityRuleListMatches(perms["ask"], serverName) {
			return false
		}
		if antigravityRuleListMatches(perms["allow"], serverName) {
			return true
		}
	}
	return tp == "always-proceed"
}

// claudeReadOnlyMCPTools lists the read-only 23step MCP tools seeded into
// Claude Code permissions.allow so headless `claude -p` sessions can read
// prior 23step context without interactive approval while keeping write tools
// (set_run_prompt, record_command, annotate_run) subject to normal prompts.
var claudeReadOnlyMCPTools = []string{
	"get_run_summary",
	"inspect_step",
	"search_run_logs",
	"get_step_image",
}

func claudeSettingsPath(root string) string {
	if strings.TrimSpace(root) == "" {
		return ""
	}
	return filepath.Join(root, ".claude", "settings.json")
}

func claudeMCPAllowRules(serverName string, includeAsk bool) []string {
	rules := make([]string, 0, len(claudeReadOnlyMCPTools)+1)
	for _, tool := range claudeReadOnlyMCPTools {
		rules = append(rules, fmt.Sprintf("mcp__%s__%s", serverName, tool))
	}
	if includeAsk {
		rules = append(rules, fmt.Sprintf("mcp__%s__ask_user_in_23step", serverName))
	}
	return rules
}

func claudeMCPServerWildcardMatches(rule, serverName string) bool {
	rule = strings.TrimSpace(rule)
	return rule == "mcp__"+serverName || rule == "mcp__"+serverName+"__*"
}

func claudeRuleMatchesTool(rule, serverName, tool string, allowGlobalWildcard bool) bool {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return false
	}
	if allowGlobalWildcard && (rule == "mcp__*" || rule == "mcp__*__*") {
		return true
	}
	if claudeMCPServerWildcardMatches(rule, serverName) {
		return true
	}
	prefix := "mcp__" + serverName + "__"
	if !strings.HasPrefix(rule, prefix) {
		return false
	}
	toolPattern := strings.TrimPrefix(rule, prefix)
	if toolPattern == tool {
		return true
	}
	if strings.Contains(toolPattern, "*") {
		ok, err := path.Match(toolPattern, tool)
		return err == nil && ok
	}
	return false
}

func claudeRuleListMatchesTool(list any, serverName, tool string, allowGlobalWildcard bool) bool {
	items, ok := list.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			continue
		}
		if claudeRuleMatchesTool(s, serverName, tool, allowGlobalWildcard) {
			return true
		}
	}
	return false
}

// upsertClaudeMCPAllowRules adds the read-only 23step MCP tool rules to
// permissions.allow in <root>/.claude/settings.json so headless `claude -p`
// launches can read prior 23step context without being auto-denied. Existing
// keys, hooks, and permission rules are preserved verbatim.
func upsertClaudeMCPAllowRules(settingsPath, serverName string, includeAsk bool) (bool, error) {
	doc, err := loadJSONMap(settingsPath)
	if err != nil {
		return false, err
	}
	var perms map[string]any
	if rawPerms, exists := doc["permissions"]; exists && rawPerms != nil {
		var ok bool
		perms, ok = rawPerms.(map[string]any)
		if !ok {
			return false, fmt.Errorf("%s: permissions must be a JSON object", settingsPath)
		}
	} else {
		perms = map[string]any{}
	}
	var allow []any
	if rawAllow, exists := perms["allow"]; exists && rawAllow != nil {
		var ok bool
		allow, ok = rawAllow.([]any)
		if !ok {
			return false, fmt.Errorf("%s: permissions.allow must be a JSON array", settingsPath)
		}
	}
	existing := make(map[string]bool, len(allow))
	for _, item := range allow {
		s, ok := item.(string)
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(s)
		if claudeMCPServerWildcardMatches(trimmed, serverName) {
			return false, nil
		}
		existing[trimmed] = true
	}
	added := false
	for _, rule := range claudeMCPAllowRules(serverName, includeAsk) {
		if existing[rule] {
			continue
		}
		allow = append(allow, rule)
		existing[rule] = true
		added = true
	}
	if !added {
		return false, nil
	}
	perms["allow"] = allow
	doc["permissions"] = perms
	if err := saveJSONMap(settingsPath, doc, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

// removeClaudeMCPAllowRules removes the read-only 23step MCP tool rules for
// serverName from permissions.allow in <root>/.claude/settings.json while
// preserving all other permission rules, hooks, and settings.
func removeClaudeMCPAllowRules(settingsPath, serverName string) (bool, error) {
	if _, err := os.Stat(settingsPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	doc, err := loadJSONMap(settingsPath)
	if err != nil {
		return false, err
	}
	perms, ok := doc["permissions"].(map[string]any)
	if !ok || perms == nil {
		return false, nil
	}
	allow, ok := perms["allow"].([]any)
	if !ok || len(allow) == 0 {
		return false, nil
	}
	targets := make(map[string]bool, len(claudeReadOnlyMCPTools)+1)
	for _, rule := range claudeMCPAllowRules(serverName, true) {
		targets[rule] = true
	}
	kept := make([]any, 0, len(allow))
	removed := false
	for _, item := range allow {
		if s, ok := item.(string); ok && targets[strings.TrimSpace(s)] {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	if !removed {
		return false, nil
	}
	if len(kept) == 0 {
		delete(perms, "allow")
	} else {
		perms["allow"] = kept
	}
	if len(perms) == 0 {
		delete(doc, "permissions")
	} else {
		doc["permissions"] = perms
	}
	if err := saveJSONMap(settingsPath, doc, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

// hasClaudeMCPAllowRules reports whether <root>/.claude/settings.json allows
// headless `claude -p` calls to all read-only 23step MCP tools on serverName
// without interactive approval, respecting Claude Code's Deny > Ask > Allow
// precedence.
func hasClaudeMCPAllowRules(settingsPath, serverName string) bool {
	doc, err := loadJSONMap(settingsPath)
	if err != nil {
		return false
	}
	perms, ok := doc["permissions"].(map[string]any)
	if !ok || perms == nil {
		return false
	}
	bypass, _ := perms["defaultMode"].(string)
	isBypass := strings.TrimSpace(bypass) == "bypassPermissions"
	for _, tool := range claudeReadOnlyMCPTools {
		if claudeRuleListMatchesTool(perms["deny"], serverName, tool, true) ||
			claudeRuleListMatchesTool(perms["ask"], serverName, tool, true) {
			return false
		}
		if !isBypass && !claudeRuleListMatchesTool(perms["allow"], serverName, tool, false) {
			return false
		}
	}
	return true
}

func isCodexMCPHeader(trimmedLine string, name string, includeSubtables bool) bool {
	if !strings.HasPrefix(trimmedLine, "[") || !strings.HasSuffix(trimmedLine, "]") {
		return false
	}
	inner := strings.TrimSpace(trimmedLine[1 : len(trimmedLine)-1])
	quoted := fmt.Sprintf("mcp_servers.%q", name)
	bare := fmt.Sprintf("mcp_servers.%s", name)
	if inner == quoted || inner == bare {
		return true
	}
	if includeSubtables {
		return strings.HasPrefix(inner, quoted+".") || strings.HasPrefix(inner, bare+".")
	}
	return false
}

func stripCodexTOMLSection(content, name string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	removed := false
	inSection := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			if isCodexMCPHeader(t, name, true) {
				inSection = true
				removed = true
				continue
			}
			inSection = false
		}
		if inSection {
			continue
		}
		out = append(out, ln)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n"), removed
}

func upsertCodexTOMLMCP(path, name, mcpURL string, stdio, askOn bool, bin string) error {
	var existing string
	if raw, err := os.ReadFile(path); err == nil {
		existing = string(raw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cleaned, _ := stripCodexTOMLSection(existing, name)

	var section strings.Builder
	fmt.Fprintf(&section, "[mcp_servers.%q]\n", name)
	if stdio {
		fmt.Fprintf(&section, "command = %q\n", bin)
		if askOn {
			fmt.Fprintf(&section, "args = [%q, %q, %q, %q]\n", "mcp-proxy", "--url", mcpURL, "--ask-in-23step")
		} else {
			fmt.Fprintf(&section, "args = [%q, %q, %q]\n", "mcp-proxy", "--url", mcpURL)
		}
	} else {
		fmt.Fprintf(&section, "url = %q\n", mcpURL)
	}

	var final strings.Builder
	if strings.TrimSpace(cleaned) != "" {
		final.WriteString(cleaned)
		final.WriteString("\n\n")
	}
	final.WriteString(section.String())
	return writeFileAtomic(path, []byte(final.String()), 0o600)
}

func removeCodexTOMLMCP(path, name string) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	cleaned, removed := stripCodexTOMLSection(string(raw), name)
	if !removed {
		return false, nil
	}
	out := cleaned
	if out != "" {
		out += "\n"
	}
	if err := writeFileAtomic(path, []byte(out), 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func readCodexTOMLMCPStatus(path, name string) (bool, string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, ""
	}
	inSection := false
	for _, ln := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			if isCodexMCPHeader(t, name, false) {
				inSection = true
				continue
			}
			if inSection {
				return true, ""
			}
		}
		if inSection {
			if strings.HasPrefix(t, "url") {
				if idx := strings.Index(t, "="); idx >= 0 {
					return true, strings.Trim(strings.TrimSpace(t[idx+1:]), `"'`)
				}
			}
			if strings.HasPrefix(t, "command") {
				if idx := strings.Index(t, "="); idx >= 0 {
					return true, strings.Trim(strings.TrimSpace(t[idx+1:]), `"'`)
				}
			}
		}
	}
	return inSection, ""
}
