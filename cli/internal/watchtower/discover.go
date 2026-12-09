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
	nowUnix := time.Now().UTC().Unix()

	var items []wt.InventoryReportItem
	seen := make(map[string]bool)
	add := func(it wt.InventoryReportItem) {
		it.Name = strings.TrimSpace(it.Name)
		if it.Name == "" || len(it.Name) > 200 {
			return
		}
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

	// 1. MCP configs (never reads secret env values, headers, or raw args).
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
		for _, k := range src.allowKeys {
			if field, exists := doc[k]; exists {
				for _, it := range parseMCPServerMap(field, src.path, src.harness) {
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
						for _, it := range parseMCPServerMap(p.MCPServers, src.path, src.harness) {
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
		)
	}
	if home != "" {
		skillGlobs = append(skillGlobs,
			skillGlob{pattern: filepath.Join(home, ".claude", "skills", "*", "SKILL.md"), harness: "claude"},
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
				Kind:       wt.InvSkill,
				Name:       skillName,
				SourcePath: p,
				SchemaHash: hex.EncodeToString(sum[:]),
				Harness:    sg.harness,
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
				Kind:       wt.InvRuleFile,
				Name:       filepath.ToSlash(rf.rel),
				SourcePath: full,
				SchemaHash: hex.EncodeToString(sum[:]),
				Harness:    rf.harness,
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
				Kind:       wt.InvRuleFile,
				Name:       filepath.ToSlash(rel),
				SourcePath: p,
				SchemaHash: hex.EncodeToString(sum[:]),
				Harness:    "cursor",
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

// mcpServerEntry deliberately excludes `env`, `headers`, and `args` so secret values
// are never decoded into structs or exported.
type mcpServerEntry struct {
	Command   string `json:"command"`
	URL       string `json:"url"`
	ServerURL string `json:"serverUrl"`
	HTTPURL   string `json:"httpUrl"`
	Type      string `json:"type"`
	Transport string `json:"transport"`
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
		rawURL := firstNonEmpty(srv.URL, srv.ServerURL, srv.HTTPURL)
		meta := map[string]string{}
		endpoint := ""
		if rawURL != "" {
			endpoint = sanitizeURLHost(rawURL)
			meta["transport"] = firstNonEmpty(strings.ToLower(strings.TrimSpace(srv.Type)), strings.ToLower(strings.TrimSpace(srv.Transport)), "http")
		} else if cmd := strings.TrimSpace(srv.Command); cmd != "" {
			endpoint = filepath.Base(cmd)
			meta["transport"] = firstNonEmpty(strings.ToLower(strings.TrimSpace(srv.Type)), strings.ToLower(strings.TrimSpace(srv.Transport)), "stdio")
			meta["command"] = endpoint
		}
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
			Kind:       wt.InvHook,
			Name:       relName,
			SourcePath: fullPath,
			Harness:    harness,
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
	metaJSON := ""
	if len(eventNames) > 0 {
		b, _ := json.Marshal(map[string]any{
			"events":      eventNames,
			"event_count": len(eventNames),
		})
		metaJSON = string(b)
	}
	return wt.InventoryReportItem{
		Kind:         wt.InvHook,
		Name:         relName,
		SourcePath:   fullPath,
		Harness:      harness,
		MetadataJSON: metaJSON,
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
