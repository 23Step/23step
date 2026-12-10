package watchtower

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	reMCPPrefix    = regexp.MustCompile(`^mcp__([a-zA-Z0-9._-]+)__([a-zA-Z0-9._:-]+)$`)
	reSkillPath    = regexp.MustCompile(`(?i)([^\s"'` + "`" + `<>]+/([^/\s"'` + "`" + `<>]+)/SKILL\.md)\b`)
	reRuleFilePath = regexp.MustCompile(`(?i)(?:^|[\s"'` + "`" + `/])(AGENTS\.md|CLAUDE\.md|GEMINI\.md|\.cursorrules|\.windsurfrules|copilot-instructions\.md|\.cursor/rules/[^\s"'` + "`" + `]+\.mdc)\b`)
	reSafeFlag     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
)

const (
	maxInventoryMetaBytes = 4096
	maxMetaRepos          = 32
	maxMetaHarnesses      = 16
	maxMetaHosts          = 32
	maxMetaUsers          = 50
	maxMetaEvents         = 32
	maxMetaFlags          = 16
)

const traceSourceMetadataJSON = `{"sources":["trace"]}`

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

// NormalizeInventoryScope canonicalizes an inventory item's uniqueness key fields so
// repo-scoped skills, rule files, and hooks from different repositories never collide
// on the same row or trigger false schema_hash drift.
func NormalizeInventoryScope(it InventoryReportItem) InventoryReportItem {
	it.Kind = strings.ToLower(strings.TrimSpace(it.Kind))
	it.Name = strings.TrimSpace(it.Name)
	if len(it.Name) > 200 {
		it.Name = it.Name[:200]
	}
	it.ServerName = strings.TrimSpace(it.ServerName)
	it.SourcePath = strings.TrimSpace(it.SourcePath)
	it.Endpoint = strings.TrimSpace(it.Endpoint)
	it.Harness = strings.TrimSpace(it.Harness)
	it.Repo = strings.TrimSpace(it.Repo)
	it.Hostname = strings.TrimSpace(it.Hostname)

	switch it.Kind {
	case InvMCPServer:
		if it.ServerName == "" {
			it.ServerName = it.Name
		}
	case InvSkill, InvRuleFile, InvHook:
		if it.ServerName == "" {
			if strings.HasPrefix(it.SourcePath, "~/") {
				it.ServerName = "global"
			} else if it.Repo != "" {
				it.ServerName = "repo:" + it.Repo
			}
		}
	}
	if len(it.ServerName) > 120 {
		it.ServerName = it.ServerName[:120]
	}
	return it
}

// ParseInventoryMetadata decodes a stored metadata_json blob safely.
func ParseInventoryMetadata(raw string) InventoryMetadata {
	var m InventoryMetadata
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return m
	}
	_ = json.Unmarshal([]byte(trimmed), &m)
	return m
}

// MergeInventoryMetadata merges incoming observation metadata and distinct
// blast-radius dimensions (repos, harnesses, hosts, users) into an existing
// metadata_json payload while enforcing strict size bounds.
func MergeInventoryMetadata(existingJSON, incomingJSON, repo, harness, hostname, userEmail string, drifted bool) string {
	cur := ParseInventoryMetadata(existingJSON)
	inc := ParseInventoryMetadata(incomingJSON)

	if inc.Transport != "" {
		cur.Transport = truncClean(inc.Transport, 32)
	}
	if inc.Command != "" {
		cur.Command = truncClean(inc.Command, 120)
	}
	if len(inc.Events) > 0 {
		cur.Events = mergeBoundedStrings(nil, inc.Events, maxMetaEvents, 64)
		cur.EventCount = len(cur.Events)
	} else if inc.EventCount > 0 && len(cur.Events) == 0 {
		cur.EventCount = inc.EventCount
	}

	incHasConfig := containsFold(inc.Sources, InvSourceConfig)
	cur.Sources = mergeBoundedStrings(cur.Sources, inc.Sources, 6, 32)

	// When a fresh local config scan reports, replace config-derived risk flags
	// so remediating a misconfiguration clears stale flags immediately.
	if incHasConfig {
		cur.RiskFlags = sanitizeRiskFlags(inc.RiskFlags)
	} else if len(inc.RiskFlags) > 0 {
		cur.RiskFlags = sanitizeRiskFlags(append(cur.RiskFlags, inc.RiskFlags...))
	}

	cur.Repos = mergeBoundedStrings(cur.Repos, inc.Repos, maxMetaRepos, 120)
	if r := strings.TrimSpace(repo); r != "" {
		cur.Repos = mergeBoundedStrings(cur.Repos, []string{r}, maxMetaRepos, 120)
	}
	cur.Harnesses = mergeBoundedStrings(cur.Harnesses, inc.Harnesses, maxMetaHarnesses, 48)
	if h := strings.TrimSpace(harness); h != "" {
		cur.Harnesses = mergeBoundedStrings(cur.Harnesses, []string{strings.ToLower(h)}, maxMetaHarnesses, 48)
	}
	cur.Hosts = mergeBoundedStrings(cur.Hosts, inc.Hosts, maxMetaHosts, 96)
	if hn := strings.TrimSpace(hostname); hn != "" {
		cur.Hosts = mergeBoundedStrings(cur.Hosts, []string{hn}, maxMetaHosts, 96)
	}
	cur.Users = mergeBoundedStrings(cur.Users, inc.Users, maxMetaUsers, 120)
	if u := strings.TrimSpace(userEmail); u != "" {
		cur.Users = mergeBoundedStrings(cur.Users, []string{strings.ToLower(u)}, maxMetaUsers, 120)
	}

	if drifted {
		cur.DriftAckAt = ""
		cur.DriftAckBy = ""
		if strings.TrimSpace(inc.DriftSummary) != "" {
			cur.DriftSummary = truncClean(inc.DriftSummary, 220)
		} else if cur.DriftSummary == "" {
			cur.DriftSummary = "schema hash changed"
		}
	} else if strings.TrimSpace(inc.DriftSummary) != "" {
		cur.DriftSummary = truncClean(inc.DriftSummary, 220)
	}
	if inc.DriftAckAt != "" {
		cur.DriftAckAt = truncClean(inc.DriftAckAt, 40)
	}
	if inc.DriftAckBy != "" {
		cur.DriftAckBy = truncClean(inc.DriftAckBy, 120)
	}

	return marshalBoundedMetadata(cur)
}

// AcknowledgeDriftMetadata marks drift as reviewed inside metadata_json.
func AcknowledgeDriftMetadata(existingJSON, actor string, now time.Time) string {
	cur := ParseInventoryMetadata(existingJSON)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cur.DriftAckAt = now.UTC().Format(time.RFC3339)
	cur.DriftAckBy = truncClean(actor, 120)
	return marshalBoundedMetadata(cur)
}

// ComputeInventorySignals derives lightweight operational signals (shadow, unused, unwrapped)
// from stored counts, sources, and schema pinning status.
func ComputeInventorySignals(kind, schemaHash string, callCount int64, meta InventoryMetadata, serverPinned bool) []string {
	var out []string
	hasConfig := containsFold(meta.Sources, InvSourceConfig)
	hasTrace := containsFold(meta.Sources, InvSourceTrace)

	if (kind == InvMCPServer || kind == InvSkill) && callCount > 0 && hasTrace && !hasConfig {
		out = append(out, "shadow")
	}
	if (kind == InvMCPServer || kind == InvMCPTool || kind == InvSkill) && callCount == 0 && hasConfig {
		out = append(out, "unused")
	}
	if kind == InvMCPTool && strings.TrimSpace(schemaHash) == "" {
		out = append(out, "unwrapped")
	} else if kind == InvMCPServer && !serverPinned {
		out = append(out, "unwrapped")
	}
	return out
}

func marshalBoundedMetadata(m InventoryMetadata) string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	if len(b) <= maxInventoryMetaBytes {
		return string(b)
	}
	// Trim largest list fields progressively if metadata approaches the 4 KB cap.
	for _, capN := range []int{16, 8, 4} {
		if len(m.Users) > capN {
			m.Users = m.Users[:capN]
		}
		if len(m.Hosts) > capN {
			m.Hosts = m.Hosts[:capN]
		}
		if len(m.Repos) > capN {
			m.Repos = m.Repos[:capN]
		}
		if b, err = json.Marshal(m); err == nil && len(b) <= maxInventoryMetaBytes {
			return string(b)
		}
	}
	m.Users, m.Hosts, m.Repos = nil, nil, nil
	if b, err = json.Marshal(m); err == nil && len(b) <= maxInventoryMetaBytes {
		return string(b)
	}
	return "{}"
}

func sanitizeRiskFlags(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, f := range in {
		clean := strings.ToLower(strings.TrimSpace(f))
		if !reSafeFlag.MatchString(clean) || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
		if len(out) >= maxMetaFlags {
			break
		}
	}
	sort.Strings(out)
	return out
}

func mergeBoundedStrings(existing, incoming []string, maxItems, maxLen int) []string {
	if len(existing) == 0 && len(incoming) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(existing)+len(incoming))
	out := make([]string, 0, len(existing)+len(incoming))
	addOne := func(s string) {
		clean := truncClean(s, maxLen)
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if seen[key] || len(out) >= maxItems {
			return
		}
		seen[key] = true
		out = append(out, clean)
	}
	for _, s := range existing {
		addOne(s)
	}
	for _, s := range incoming {
		addOne(s)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func containsFold(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), target) {
			return true
		}
	}
	return false
}

func truncClean(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen > 0 && len(s) > maxLen {
		return s[:maxLen]
	}
	return s
}

// ExtractInventoryFromEvent passively derives MCP servers, MCP tools, built-in
// tools, skills (SKILL.md), and standing rule files from a single trace event.
func ExtractInventoryFromEvent(kind, toolName, text, args, harness, repo, hostname, runID, shareID string, tsUnix int64) []InventoryReportItem {
	var out []InventoryReportItem
	seen := make(map[string]bool)
	add := func(it InventoryReportItem) {
		it.Harness = harness
		it.Repo = repo
		it.Hostname = hostname
		it.RunID = runID
		it.ShareID = shareID
		it.ObservedAtUnix = tsUnix
		if it.CallIncrement <= 0 {
			it.CallIncrement = 1
		}
		if it.MetadataJSON == "" {
			it.MetadataJSON = traceSourceMetadataJSON
		}
		it = NormalizeInventoryScope(it)
		if it.Name == "" || len(it.Name) > 200 {
			return
		}
		key := it.Kind + "\x00" + it.ServerName + "\x00" + it.Name
		if seen[key] {
			return
		}
		seen[key] = true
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
