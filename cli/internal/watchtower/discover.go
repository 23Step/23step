package watchtower

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

const maxDiscoverFileBytes = 2 << 20
const configSourceMetadataJSON = `{"sources":["config"]}`

// DiscoverLocalInventory performs a passive, read-only scan of standard MCP,
// skill, rule, and hook configuration files in workspaceDir and the user's $HOME.
// It NEVER reads or exports secret env values, HTTP headers, raw CLI args, URL
// credentials/queries, or hook shell command bodies.
func DiscoverLocalInventory(workspaceDir string) []wt.InventoryReportItem {
	home, _ := os.UserHomeDir()
	return discoverLocalInventory(workspaceDir, home)
}

func discoverLocalInventory(workspaceDir, homeDir string) []wt.InventoryReportItem {
	ws := strings.TrimSpace(workspaceDir)
	if ws != "" {
		if abs, err := filepath.Abs(ws); err == nil {
			ws = abs
		}
	}
	home := strings.TrimSpace(homeDir)
	if home != "" {
		if abs, err := filepath.Abs(home); err == nil {
			home = abs
		}
	}
	hostname, _ := os.Hostname()
	repoName := detectWorkspaceRepoName(ws)
	nowUnix := time.Now().UTC().Unix()

	var items []wt.InventoryReportItem
	seen := make(map[string]bool)
	add := func(it wt.InventoryReportItem) {
		it.Name = strings.TrimSpace(it.Name)
		if it.Name == "" || len(it.Name) > 200 {
			return
		}
		if it.SourcePath != "" {
			it.SourcePath = displaySourcePath(it.SourcePath, ws, home)
		}
		if it.Repo == "" && repoName != "" && !strings.HasPrefix(it.SourcePath, "~/") {
			it.Repo = repoName
		}
		if it.MetadataJSON == "" {
			it.MetadataJSON = configSourceMetadataJSON
		}
		it = wt.NormalizeInventoryScope(it)
		key := it.Kind + "\x00" + it.ServerName + "\x00" + it.Name + "\x00" + it.SourcePath
		if seen[key] {
			return
		}
		seen[key] = true
		if it.Hostname == "" {
			it.Hostname = hostname
		}
		if it.ObservedAtUnix == 0 {
			it.ObservedAtUnix = nowUnix
		}
		items = append(items, it)
	}

	// 1. MCP configs (never exports secret env values, headers, or raw args).
	type mcpSource struct {
		path      string
		harness   string
		allowKeys []string
		isClaude  bool
	}
	var mcpSources []mcpSource
	if ws != "" {
		mcpSources = append(mcpSources,
			mcpSource{path: filepath.Join(ws, ".mcp.json"), harness: "claude", allowKeys: []string{"mcpServers"}},
			mcpSource{path: filepath.Join(ws, ".cursor", "mcp.json"), harness: "cursor", allowKeys: []string{"mcpServers"}},
			mcpSource{path: filepath.Join(ws, ".vscode", "mcp.json"), harness: "vscode", allowKeys: []string{"servers", "mcpServers"}},
		)
	}
	if home != "" {
		mcpSources = append(mcpSources,
			mcpSource{path: filepath.Join(home, ".cursor", "mcp.json"), harness: "cursor", allowKeys: []string{"mcpServers"}},
			mcpSource{path: filepath.Join(home, ".claude.json"), harness: "claude", allowKeys: []string{"mcpServers"}, isClaude: true},
			mcpSource{path: filepath.Join(home, ".gemini", "settings.json"), harness: "gemini", allowKeys: []string{"mcpServers"}},
			mcpSource{path: filepath.Join(home, ".gemini", "antigravity", "mcp_config.json"), harness: "antigravity", allowKeys: []string{"mcpServers"}},
		)
	}
	for _, src := range mcpSources {
		raw, ok := readRegularFileLimited(src.path, maxDiscoverFileBytes)
		if !ok {
			continue
		}
		var doc map[string]json.RawMessage
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		dispPath := displaySourcePath(src.path, ws, home)
		for _, k := range src.allowKeys {
			if field, exists := doc[k]; exists {
				for _, it := range parseMCPServerMap(field, dispPath, src.harness) {
					add(it)
				}
			}
		}
		if src.isClaude && ws != "" {
			if projRaw, exists := doc["projects"]; exists {
				var projects map[string]struct {
					MCPServers json.RawMessage `json:"mcpServers"`
				}
				if json.Unmarshal(projRaw, &projects) == nil {
					if p, ok := projects[ws]; ok && len(p.MCPServers) > 0 {
						for _, it := range parseMCPServerMap(p.MCPServers, dispPath, src.harness) {
							add(it)
						}
					}
				}
			}
		}
	}

	// 2. Skills (SKILL.md).
	type skillGlob struct {
		pattern string
		harness string
	}
	var skillGlobs []skillGlob
	if ws != "" {
		skillGlobs = append(skillGlobs,
			skillGlob{pattern: filepath.Join(ws, ".agents", "skills", "*", "SKILL.md"), harness: "agents"},
			skillGlob{pattern: filepath.Join(ws, ".claude", "skills", "*", "SKILL.md"), harness: "claude"},
			skillGlob{pattern: filepath.Join(ws, ".cursor", "skills", "*", "SKILL.md"), harness: "cursor"},
			skillGlob{pattern: filepath.Join(ws, ".github", "skills", "*", "SKILL.md"), harness: "copilot"},
			skillGlob{pattern: filepath.Join(ws, ".windsurf", "skills", "*", "SKILL.md"), harness: "windsurf"},
			skillGlob{pattern: filepath.Join(ws, ".gemini", "skills", "*", "SKILL.md"), harness: "gemini"},
		)
	}
	if home != "" {
		skillGlobs = append(skillGlobs,
			skillGlob{pattern: filepath.Join(home, ".claude", "skills", "*", "SKILL.md"), harness: "claude"},
			skillGlob{pattern: filepath.Join(home, ".cursor", "skills", "*", "SKILL.md"), harness: "cursor"},
			skillGlob{pattern: filepath.Join(home, ".codex", "skills", "*", "SKILL.md"), harness: "codex"},
			skillGlob{pattern: filepath.Join(home, ".gemini", "skills", "*", "SKILL.md"), harness: "gemini"},
			skillGlob{pattern: filepath.Join(home, ".gemini", "antigravity", "skills", "*", "SKILL.md"), harness: "antigravity"},
		)
	}
	for _, sg := range skillGlobs {
		matches, _ := filepath.Glob(sg.pattern)
		sort.Strings(matches)
		for _, p := range matches {
			raw, ok := readRegularFileLimited(p, maxDiscoverFileBytes)
			if !ok {
				continue
			}
			skillName := filepath.Base(filepath.Dir(p))
			sum := sha256.Sum256(raw)
			add(wt.InventoryReportItem{
				Kind:         wt.InvSkill,
				Name:         skillName,
				SourcePath:   p,
				SchemaHash:   hex.EncodeToString(sum[:]),
				Harness:      sg.harness,
				MetadataJSON: configSourceMetadataJSON,
			})
		}
	}

	// 3. Standing rule files.
	if ws != "" {
		staticRules := []struct {
			rel     string
			harness string
		}{
			{rel: "AGENTS.md", harness: "agents"},
			{rel: "CLAUDE.md", harness: "claude"},
			{rel: "GEMINI.md", harness: "gemini"},
			{rel: ".cursorrules", harness: "cursor"},
			{rel: ".windsurfrules", harness: "windsurf"},
			{rel: filepath.Join(".github", "copilot-instructions.md"), harness: "copilot"},
		}
		for _, rf := range staticRules {
			full := filepath.Join(ws, rf.rel)
			raw, ok := readRegularFileLimited(full, maxDiscoverFileBytes)
			if !ok {
				continue
			}
			sum := sha256.Sum256(raw)
			add(wt.InventoryReportItem{
				Kind:         wt.InvRuleFile,
				Name:         filepath.ToSlash(rf.rel),
				SourcePath:   full,
				SchemaHash:   hex.EncodeToString(sum[:]),
				Harness:      rf.harness,
				MetadataJSON: configSourceMetadataJSON,
			})
		}
		mdcMatches, _ := filepath.Glob(filepath.Join(ws, ".cursor", "rules", "*.mdc"))
		sort.Strings(mdcMatches)
		for _, p := range mdcMatches {
			raw, ok := readRegularFileLimited(p, maxDiscoverFileBytes)
			if !ok {
				continue
			}
			rel, err := filepath.Rel(ws, p)
			if err != nil {
				rel = filepath.Base(p)
			}
			sum := sha256.Sum256(raw)
			add(wt.InventoryReportItem{
				Kind:         wt.InvRuleFile,
				Name:         filepath.ToSlash(rel),
				SourcePath:   p,
				SchemaHash:   hex.EncodeToString(sum[:]),
				Harness:      "cursor",
				MetadataJSON: configSourceMetadataJSON,
			})
		}
	}

	// 4. Hook configs (never exports command strings/env secrets).
	if ws != "" {
		hookFiles := []struct {
			rel              string
			harness          string
			requireHooksAttr bool
		}{
			{rel: filepath.Join(".agents", "hooks.json"), harness: "agents"},
			{rel: filepath.Join(".cursor", "hooks.json"), harness: "cursor"},
			{rel: filepath.Join(".claude", "settings.json"), harness: "claude", requireHooksAttr: true},
			{rel: filepath.Join(".codex", "hooks.json"), harness: "codex"},
			{rel: filepath.Join(".gemini", "settings.json"), harness: "gemini", requireHooksAttr: true},
		}
		for _, hf := range hookFiles {
			full := filepath.Join(ws, hf.rel)
			if it, ok := parseHookFile(full, filepath.ToSlash(hf.rel), hf.harness, hf.requireHooksAttr); ok {
				add(it)
			}
		}
		ghHooks, _ := filepath.Glob(filepath.Join(ws, ".github", "hooks", "*.json"))
		sort.Strings(ghHooks)
		for _, p := range ghHooks {
			rel, err := filepath.Rel(ws, p)
			if err != nil {
				rel = filepath.Base(p)
			}
			if it, ok := parseHookFile(p, filepath.ToSlash(rel), "copilot", false); ok {
				add(it)
			}
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].SourcePath < items[j].SourcePath
	})
	return items
}

// mcpServerEntry deliberately excludes `env` and `headers` so secrets are never decoded.
// `Args`, `AutoApprove`, and `AlwaysAllow` are inspected strictly in memory to emit
// fixed constant boolean hygiene flags (never exported or copied into output).
type mcpServerEntry struct {
	Command     string          `json:"command"`
	Args        []string        `json:"args"`
	URL         string          `json:"url"`
	ServerURL   string          `json:"serverUrl"`
	HTTPURL     string          `json:"httpUrl"`
	SSEURL      string          `json:"sseUrl"`
	Endpoint    string          `json:"endpoint"`
	Type        string          `json:"type"`
	Transport   string          `json:"transport"`
	AutoApprove json.RawMessage `json:"autoApprove"`
	AlwaysAllow json.RawMessage `json:"alwaysAllow"`
}

func parseMCPServerMap(raw json.RawMessage, sourcePath, harness string) []wt.InventoryReportItem {
	var servers map[string]mcpServerEntry
	if json.Unmarshal(raw, &servers) != nil || len(servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]wt.InventoryReportItem, 0, len(names))
	for _, name := range names {
		cleanName := strings.TrimSpace(name)
		if cleanName == "" {
			continue
		}
		srv := servers[name]
		rawURL := firstNonEmpty(srv.URL, srv.ServerURL, srv.HTTPURL, srv.SSEURL, srv.Endpoint)
		meta := wt.InventoryMetadata{
			Sources: []string{wt.InvSourceConfig},
		}
		endpoint := ""
		cmdBase := ""
		if rawURL != "" {
			endpoint = sanitizeURLHost(rawURL)
			meta.Transport = firstNonEmpty(strings.ToLower(strings.TrimSpace(srv.Type)), strings.ToLower(strings.TrimSpace(srv.Transport)), "http")
		} else if cmd := strings.TrimSpace(srv.Command); cmd != "" {
			cmdBase = filepath.Base(cmd)
			endpoint = cmdBase
			meta.Transport = firstNonEmpty(strings.ToLower(strings.TrimSpace(srv.Type)), strings.ToLower(strings.TrimSpace(srv.Transport)), "stdio")
			meta.Command = cmdBase
		}
		meta.RiskFlags = detectMCPRiskFlags(cmdBase, srv.Args, rawURL, srv.AutoApprove, srv.AlwaysAllow)
		metaBytes, _ := json.Marshal(meta)
		out = append(out, wt.InventoryReportItem{
			Kind:         wt.InvMCPServer,
			Name:         cleanName,
			ServerName:   cleanName,
			SourcePath:   sourcePath,
			Endpoint:     endpoint,
			Harness:      harness,
			MetadataJSON: string(metaBytes),
		})
	}
	return out
}

func detectMCPRiskFlags(cmdBase string, args []string, rawURL string, autoApproveRaw, alwaysAllowRaw json.RawMessage) []string {
	var flags []string
	addFlag := func(f string) {
		for _, cur := range flags {
			if cur == f {
				return
			}
		}
		flags = append(flags, f)
	}

	lowerCmd := strings.ToLower(strings.TrimSpace(cmdBase))
	if lowerCmd != "" {
		if _, unpinned := findUnpinnedNPXPackage(lowerCmd, args); unpinned {
			addFlag(wt.RiskUnpinnedNPX)
		}
		if isUnpinnedUVX(lowerCmd, args) {
			addFlag(wt.RiskUnpinnedUVX)
		}
		if _, lan := findWildcardBindArg(args); lan {
			addFlag(wt.RiskLANBind)
		}
	}

	if strings.TrimSpace(rawURL) != "" {
		if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
			scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
			host := strings.ToLower(strings.TrimSpace(u.Hostname()))
			if host != "" {
				if isWildcardHost(host) {
					addFlag(wt.RiskLANBind)
				}
				if (scheme == "http" || scheme == "ws") && !isLoopbackHost(host) {
					addFlag(wt.RiskPlaintextHTTP)
				}
			}
		}
	}

	if hasWildcardAutoApprove(autoApproveRaw) || hasWildcardAutoApprove(alwaysAllowRaw) {
		addFlag(wt.RiskWildcardAutoApprove)
	}

	sort.Strings(flags)
	return flags
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

func isUnpinnedUVX(lowerCmd string, args []string) bool {
	if lowerCmd != "uvx" && lowerCmd != "uvx.exe" {
		return false
	}
	flagsWithValue := map[string]bool{
		"--from": true, "--with": true, "--python": true, "-p": true,
		"--index-url": true, "-i": true, "--extra-index-url": true, "--directory": true,
	}
	var pkg string
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if a == "--from" && i+1 < len(args) {
			pkg = strings.TrimSpace(args[i+1])
			break
		}
		if strings.HasPrefix(a, "--from=") {
			pkg = strings.TrimSpace(strings.TrimPrefix(a, "--from="))
			break
		}
		if flagsWithValue[a] {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		pkg = a
		break
	}
	if pkg == "" {
		return false
	}
	if strings.Contains(pkg, "==") || strings.Contains(pkg, "@") {
		return false
	}
	return true
}

func hasWildcardAutoApprove(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil && b {
		return true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) == "*" {
		return true
	}
	var arr []string
	if json.Unmarshal(raw, &arr) == nil {
		for _, v := range arr {
			if strings.TrimSpace(v) == "*" {
				return true
			}
		}
	}
	return false
}

func displaySourcePath(absPath, wsAbs, homeAbs string) string {
	norm := filepath.Clean(absPath)
	for _, root := range []struct {
		dir    string
		prefix string
	}{
		{dir: wsAbs, prefix: ""},
		{dir: homeAbs, prefix: "~/"},
	} {
		if root.dir == "" {
			continue
		}
		rel, err := filepath.Rel(root.dir, norm)
		if err == nil && rel != "" && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			return root.prefix + filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(norm)
}

func detectWorkspaceRepoName(wsAbs string) string {
	if wsAbs == "" {
		return ""
	}
	gitPath := filepath.Join(wsAbs, ".git")
	fi, err := os.Stat(gitPath)
	if err != nil {
		return ""
	}
	cfgPath := filepath.Join(gitPath, "config")
	if !fi.IsDir() {
		// Worktree .git file: "gitdir: <path>"
		if raw, ok := readRegularFileLimited(gitPath, 4096); ok {
			line := strings.TrimSpace(string(raw))
			if strings.HasPrefix(strings.ToLower(line), "gitdir:") {
				gd := strings.TrimSpace(line[len("gitdir:"):])
				if !filepath.IsAbs(gd) {
					gd = filepath.Join(wsAbs, gd)
				}
				cfgPath = filepath.Join(gd, "config")
				if _, cerr := os.Stat(cfgPath); cerr != nil {
					cfgPath = filepath.Join(filepath.Dir(filepath.Dir(gd)), "config")
				}
			}
		}
	}
	if raw, ok := readRegularFileLimited(cfgPath, 64*1024); ok {
		for _, line := range strings.Split(string(raw), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "url =") || strings.HasPrefix(t, "url=") {
				u := strings.TrimSpace(strings.SplitN(t, "=", 2)[1])
				u = strings.TrimSuffix(u, ".git")
				u = strings.TrimRight(u, "/")
				if idx := strings.LastIndexAny(u, "/:"); idx >= 0 && idx+1 < len(u) {
					name := strings.TrimSpace(u[idx+1:])
					if name != "" {
						return name
					}
				}
			}
		}
	}
	return filepath.Base(wsAbs)
}

func sanitizeURLHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Host))
	if scheme != "" {
		return scheme + "://" + host
	}
	return host
}

func parseHookFile(fullPath, relName, harness string, requireHooksAttr bool) (wt.InventoryReportItem, bool) {
	raw, ok := readRegularFileLimited(fullPath, maxDiscoverFileBytes)
	if !ok {
		return wt.InventoryReportItem{}, false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		if requireHooksAttr {
			return wt.InventoryReportItem{}, false
		}
		return wt.InventoryReportItem{
			Kind:         wt.InvHook,
			Name:         relName,
			SourcePath:   fullPath,
			Harness:      harness,
			MetadataJSON: configSourceMetadataJSON,
		}, true
	}
	var eventNames []string
	if hooksRaw, exists := doc["hooks"]; exists && len(hooksRaw) > 0 {
		var hookMap map[string]json.RawMessage
		if json.Unmarshal(hooksRaw, &hookMap) == nil {
			for k, v := range hookMap {
				trimmed := strings.TrimSpace(string(v))
				if trimmed == "" || trimmed == "null" || trimmed == "[]" || trimmed == "{}" {
					continue
				}
				eventNames = append(eventNames, k)
			}
		} else {
			var hookArr []json.RawMessage
			if json.Unmarshal(hooksRaw, &hookArr) == nil && len(hookArr) > 0 {
				eventNames = append(eventNames, "hooks")
			}
		}
	}
	if requireHooksAttr && len(eventNames) == 0 {
		return wt.InventoryReportItem{}, false
	}
	sort.Strings(eventNames)
	meta := wt.InventoryMetadata{
		Sources:    []string{wt.InvSourceConfig},
		Events:     eventNames,
		EventCount: len(eventNames),
	}
	metaBytes, _ := json.Marshal(meta)
	return wt.InventoryReportItem{
		Kind:         wt.InvHook,
		Name:         relName,
		SourcePath:   fullPath,
		Harness:      harness,
		MetadataJSON: string(metaBytes),
	}, true
}

func readRegularFileLimited(path string, maxBytes int64) ([]byte, bool) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, false
	}
	return data, true
}
