package watchtower

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	// MaxConfigBytes caps Watchtower YAML/JSON config documents to prevent abuse.
	MaxConfigBytes = 512 * 1024
	// MaxRulesPerFile caps rules per file for predictable low-latency evaluation.
	MaxRulesPerFile = 500
	// MaxPatternBytes caps individual regex patterns.
	MaxPatternBytes = 4096
)

var validFileNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}\.(yaml|yml|json)$`)
var validRuleIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,95}$`)

var validTypeSet = map[string]bool{
	TypePrompts:       true,
	TypeThoughts:      true,
	TypeToolCalls:     true,
	TypeToolResults:   true,
	TypeShellCommands: true,
	TypeFileReads:     true,
	TypeFileEdits:     true,
	TypeMCPCalls:      true,
	TypeMCPResults:    true,
	TypeAll:           true,
}

var validSeveritySet = map[string]bool{
	"":               true,
	SeverityLow:      true,
	SeverityMedium:   true,
	SeverityHigh:     true,
	SeverityCritical: true,
}

// NormalizePreset returns a canonical preset id or empty string if unknown.
func NormalizePreset(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case PresetOff, "disabled", "none":
		return PresetOff
	case PresetRelaxed, "low", "minimal":
		return PresetRelaxed
	case PresetBalanced, "standard", "medium", "default":
		return PresetBalanced
	case PresetStrict, "high", "paranoid":
		return PresetStrict
	case PresetCustom:
		return PresetCustom
	default:
		return ""
	}
}

// NormalizeEventType maps common aliases (e.g. from hook names or OTLP kinds) to canonical types.
func NormalizeEventType(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "*", "all":
		return TypeAll
	case "prompt", "prompts", "user_prompt", "userpromptsubmit", "beforesubmitprompt", "beforeagent":
		return TypePrompts
	case "thought", "thoughts", "reasoning", "afteragentthought":
		return TypeThoughts
	case "tool", "tool_call", "tool_calls", "pretooluse", "beforetool":
		return TypeToolCalls
	case "tool_result", "tool_results", "posttooluse", "aftertool":
		return TypeToolResults
	case "shell", "shell_command", "shell_commands", "command", "commands", "beforeshellexecution", "bash":
		return TypeShellCommands
	case "file_read", "file_reads", "read", "beforereadfile":
		return TypeFileReads
	case "file_edit", "file_edits", "file_write", "file_writes", "write", "edit", "afterfileedit":
		return TypeFileEdits
	case "mcp", "mcp_call", "mcp_calls", "beforemcpexecution":
		return TypeMCPCalls
	case "mcp_result", "mcp_results", "aftermcpexecution":
		return TypeMCPResults
	default:
		return strings.ToLower(strings.TrimSpace(s))
	}
}

// IsValidNetworkFileName enforces safe flat config file names (no traversal).
func IsValidNetworkFileName(name string) bool {
	if name == "" || name != path.Base(name) || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return false
	}
	return validFileNameRe.MatchString(name)
}

// InferNetworkFileKind maps a network filename to its config kind.
func InferNetworkFileKind(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(lower, ".yaml"), ".yml"), ".json")
	switch {
	case base == "domains" || strings.HasPrefix(base, "domains-") || strings.HasPrefix(base, "domains_"):
		return "domains"
	case base == "mcp" || strings.HasPrefix(base, "mcp-") || strings.HasPrefix(base, "mcp_"):
		return "mcp"
	case base == "dlp" || strings.HasPrefix(base, "dlp-") || strings.HasPrefix(base, "dlp_"):
		return "dlp"
	case base == "taint" || strings.HasPrefix(base, "taint-") || strings.HasPrefix(base, "taint_"):
		return "taint"
	default:
		return "domains"
	}
}

func compileRegex(pat string, caseSensitive bool) (*regexp.Regexp, error) {
	if len(pat) > MaxPatternBytes {
		return nil, fmt.Errorf("regex exceeds %d bytes", MaxPatternBytes)
	}
	expr := pat
	if !caseSensitive && !strings.HasPrefix(expr, "(?") {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

// ParsePolicy parses and strictly validates a policy.yaml (or JSON) document.
func ParsePolicy(raw string) (PolicyFile, error) {
	if len(raw) > MaxConfigBytes {
		return PolicyFile{}, fmt.Errorf("policy exceeds maximum size (%d bytes)", MaxConfigBytes)
	}
	var p PolicyFile
	if err := yaml.Unmarshal([]byte(raw), &p); err != nil {
		return PolicyFile{}, fmt.Errorf("parse policy YAML/JSON: %w", err)
	}
	if p.Version == 0 {
		p.Version = CurrentSchemaVersion
	}
	if p.Version != CurrentSchemaVersion {
		return PolicyFile{}, fmt.Errorf("unsupported policy version %d (expected %d)", p.Version, CurrentSchemaVersion)
	}
	if p.Mode == "" {
		p.Mode = PresetCustom
	} else if m := NormalizePreset(p.Mode); m != "" {
		p.Mode = m
	} else {
		return PolicyFile{}, fmt.Errorf("invalid policy mode %q (expected off, relaxed, balanced, strict, or custom)", p.Mode)
	}
	if p.AskTimeoutSeconds < 0 || p.AskTimeoutSeconds > 600 {
		return PolicyFile{}, fmt.Errorf("ask_timeout_seconds must be between 0 and 600")
	}
	if p.OnTimeout != "" && p.OnTimeout != ActionDeny && p.OnTimeout != ActionAllow {
		return PolicyFile{}, fmt.Errorf("on_timeout must be %q or %q", ActionDeny, ActionAllow)
	}
	if len(p.Rules) > MaxRulesPerFile {
		return PolicyFile{}, fmt.Errorf("too many rules (%d > %d)", len(p.Rules), MaxRulesPerFile)
	}
	seen := make(map[string]bool, len(p.Rules))
	for i := range p.Rules {
		r := &p.Rules[i]
		r.ID = strings.TrimSpace(r.ID)
		r.Name = strings.TrimSpace(r.Name)
		r.Action = strings.ToLower(strings.TrimSpace(r.Action))
		r.Severity = strings.ToLower(strings.TrimSpace(r.Severity))
		r.Category = strings.ToLower(strings.TrimSpace(r.Category))
		if !validRuleIDRe.MatchString(r.ID) {
			return PolicyFile{}, fmt.Errorf("rule[%d]: invalid id %q", i, r.ID)
		}
		if seen[r.ID] {
			return PolicyFile{}, fmt.Errorf("rule[%d]: duplicate id %q", i, r.ID)
		}
		seen[r.ID] = true
		if r.Name == "" {
			r.Name = r.ID
		}
		if r.Action != ActionAsk && r.Action != ActionDeny {
			return PolicyFile{}, fmt.Errorf("rule %q: action must be %q or %q (got %q)", r.ID, ActionAsk, ActionDeny, r.Action)
		}
		if !validSeveritySet[r.Severity] {
			return PolicyFile{}, fmt.Errorf("rule %q: invalid severity %q", r.ID, r.Severity)
		}
		if r.Severity == "" {
			r.Severity = SeverityMedium
		}
		if len(r.Types) == 0 {
			return PolicyFile{}, fmt.Errorf("rule %q: at least one event type is required", r.ID)
		}
		normTypes := make([]string, 0, len(r.Types))
		tSeen := make(map[string]bool, len(r.Types))
		for _, t := range r.Types {
			nt := NormalizeEventType(t)
			if !validTypeSet[nt] {
				return PolicyFile{}, fmt.Errorf("rule %q: unknown event type %q", r.ID, t)
			}
			if !tSeen[nt] {
				tSeen[nt] = true
				normTypes = append(normTypes, nt)
			}
		}
		r.Types = normTypes
		if strings.TrimSpace(r.Pattern) == "" {
			return PolicyFile{}, fmt.Errorf("rule %q: pattern is required", r.ID)
		}
		if _, err := compileRegex(r.Pattern, r.CaseSensitive); err != nil {
			return PolicyFile{}, fmt.Errorf("rule %q: invalid regex pattern: %w", r.ID, err)
		}
		if r.ToolPattern != "" {
			if _, err := compileRegex(r.ToolPattern, false); err != nil {
				return PolicyFile{}, fmt.Errorf("rule %q: invalid tool_pattern: %w", r.ID, err)
			}
		}
	}
	return p, nil
}

// MarshalPolicyYAML serializes a PolicyFile to clean, human-readable YAML.
func MarshalPolicyYAML(p PolicyFile) (string, error) {
	if p.Version == 0 {
		p.Version = CurrentSchemaVersion
	}
	b, err := yaml.Marshal(&p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ParseDomainsConfig parses and validates domains.yaml.
func ParseDomainsConfig(raw string) (DomainsConfig, error) {
	if len(raw) > MaxConfigBytes {
		return DomainsConfig{}, fmt.Errorf("domains config exceeds maximum size")
	}
	var c DomainsConfig
	if err := yaml.Unmarshal([]byte(raw), &c); err != nil {
		return DomainsConfig{}, fmt.Errorf("parse domains config: %w", err)
	}
	if c.Version == 0 {
		c.Version = CurrentSchemaVersion
	}
	if c.Version != CurrentSchemaVersion {
		return DomainsConfig{}, fmt.Errorf("unsupported version %d", c.Version)
	}
	if c.DefaultAction == "" {
		c.DefaultAction = ActionAllow
	}
	c.DefaultAction = strings.ToLower(strings.TrimSpace(c.DefaultAction))
	if c.DefaultAction != ActionAllow && c.DefaultAction != ActionAsk && c.DefaultAction != ActionDeny {
		return DomainsConfig{}, fmt.Errorf("invalid default_action %q", c.DefaultAction)
	}
	if c.OnTimeout != "" && c.OnTimeout != ActionAllow && c.OnTimeout != ActionDeny {
		return DomainsConfig{}, fmt.Errorf("invalid on_timeout %q", c.OnTimeout)
	}
	if len(c.Rules) > MaxRulesPerFile {
		return DomainsConfig{}, fmt.Errorf("too many domain rules (%d)", len(c.Rules))
	}
	for _, pat := range c.AllowDomains {
		if _, err := compileHostMatcher(pat); err != nil {
			return DomainsConfig{}, fmt.Errorf("allow_domains %q: %w", pat, err)
		}
	}
	seen := make(map[string]bool, len(c.Rules))
	for i := range c.Rules {
		r := &c.Rules[i]
		r.ID = strings.TrimSpace(r.ID)
		r.Action = strings.ToLower(strings.TrimSpace(r.Action))
		if !validRuleIDRe.MatchString(r.ID) {
			return DomainsConfig{}, fmt.Errorf("domain rule[%d]: invalid id %q", i, r.ID)
		}
		if seen[r.ID] {
			return DomainsConfig{}, fmt.Errorf("domain rule[%d]: duplicate id %q", i, r.ID)
		}
		seen[r.ID] = true
		if r.Action != ActionAllow && r.Action != ActionAsk && r.Action != ActionDeny {
			return DomainsConfig{}, fmt.Errorf("domain rule %q: invalid action %q", r.ID, r.Action)
		}
		if strings.TrimSpace(r.HostPattern) == "" {
			return DomainsConfig{}, fmt.Errorf("domain rule %q: host_pattern is required", r.ID)
		}
		if _, err := compileHostMatcher(r.HostPattern); err != nil {
			return DomainsConfig{}, fmt.Errorf("domain rule %q: invalid host_pattern: %w", r.ID, err)
		}
		if r.PathPattern != "" {
			if _, err := compileRegex(r.PathPattern, false); err != nil {
				return DomainsConfig{}, fmt.Errorf("domain rule %q: invalid path_pattern: %w", r.ID, err)
			}
		}
	}
	return c, nil
}

// ParseMCPProxyConfig parses and validates mcp.yaml.
func ParseMCPProxyConfig(raw string) (MCPProxyConfig, error) {
	if len(raw) > MaxConfigBytes {
		return MCPProxyConfig{}, fmt.Errorf("mcp config exceeds maximum size")
	}
	var c MCPProxyConfig
	if err := yaml.Unmarshal([]byte(raw), &c); err != nil {
		return MCPProxyConfig{}, fmt.Errorf("parse mcp config: %w", err)
	}
	if c.Version == 0 {
		c.Version = CurrentSchemaVersion
	}
	if c.Version != CurrentSchemaVersion {
		return MCPProxyConfig{}, fmt.Errorf("unsupported version %d", c.Version)
	}
	if c.DefaultAction == "" {
		c.DefaultAction = ActionAllow
	}
	c.DefaultAction = strings.ToLower(strings.TrimSpace(c.DefaultAction))
	if c.DefaultAction != ActionAllow && c.DefaultAction != ActionAsk && c.DefaultAction != ActionDeny {
		return MCPProxyConfig{}, fmt.Errorf("invalid default_action %q", c.DefaultAction)
	}
	if c.OnSchemaChange == "" {
		c.OnSchemaChange = ActionAsk
	}
	c.OnSchemaChange = strings.ToLower(strings.TrimSpace(c.OnSchemaChange))
	if c.OnSchemaChange != ActionAlert && c.OnSchemaChange != ActionAsk && c.OnSchemaChange != ActionDeny {
		return MCPProxyConfig{}, fmt.Errorf("invalid on_schema_change %q", c.OnSchemaChange)
	}
	for _, s := range append(append([]string{}, c.AllowedServers...), c.DeniedServers...) {
		if _, err := compileRegex(s, false); err != nil {
			return MCPProxyConfig{}, fmt.Errorf("server pattern %q: %w", s, err)
		}
	}
	if len(c.Rules) > MaxRulesPerFile {
		return MCPProxyConfig{}, fmt.Errorf("mcp config exceeds maximum %d rules", MaxRulesPerFile)
	}
	seen := make(map[string]bool, len(c.Rules))
	for i := range c.Rules {
		r := &c.Rules[i]
		r.ID = strings.TrimSpace(r.ID)
		r.Action = strings.ToLower(strings.TrimSpace(r.Action))
		if !validRuleIDRe.MatchString(r.ID) {
			return MCPProxyConfig{}, fmt.Errorf("mcp rule[%d]: invalid id %q", i, r.ID)
		}
		if seen[r.ID] {
			return MCPProxyConfig{}, fmt.Errorf("mcp rule[%d]: duplicate id %q", i, r.ID)
		}
		seen[r.ID] = true
		if r.Action != ActionAllow && r.Action != ActionAsk && r.Action != ActionDeny {
			return MCPProxyConfig{}, fmt.Errorf("mcp rule %q: invalid action %q", r.ID, r.Action)
		}
		for label, pat := range map[string]string{
			"server_pattern":   r.ServerPattern,
			"tool_pattern":     r.ToolPattern,
			"args_pattern":     r.ArgsPattern,
			"response_pattern": r.ResponsePattern,
		} {
			if pat != "" {
				if _, err := compileRegex(pat, false); err != nil {
					return MCPProxyConfig{}, fmt.Errorf("mcp rule %q: invalid %s: %w", r.ID, label, err)
				}
			}
		}
	}
	return c, nil
}

// ParseDLPConfig parses and validates dlp.yaml.
func ParseDLPConfig(raw string) (DLPConfig, error) {
	if len(raw) > MaxConfigBytes {
		return DLPConfig{}, fmt.Errorf("dlp config exceeds maximum size")
	}
	var c DLPConfig
	if err := yaml.Unmarshal([]byte(raw), &c); err != nil {
		return DLPConfig{}, fmt.Errorf("parse dlp config: %w", err)
	}
	if c.Version == 0 {
		c.Version = CurrentSchemaVersion
	}
	if c.Version != CurrentSchemaVersion {
		return DLPConfig{}, fmt.Errorf("unsupported version %d", c.Version)
	}
	if c.BuiltinSecretAction == "" {
		c.BuiltinSecretAction = ActionDeny
	}
	c.BuiltinSecretAction = strings.ToLower(strings.TrimSpace(c.BuiltinSecretAction))
	if c.BuiltinSecretAction != ActionAllow && c.BuiltinSecretAction != ActionAlert && c.BuiltinSecretAction != ActionAsk && c.BuiltinSecretAction != ActionDeny {
		return DLPConfig{}, fmt.Errorf("invalid builtin_secret_action %q", c.BuiltinSecretAction)
	}
	if c.EntropyAction == "" {
		c.EntropyAction = ActionAsk
	}
	c.EntropyAction = strings.ToLower(strings.TrimSpace(c.EntropyAction))
	if c.EntropyAction != ActionAllow && c.EntropyAction != ActionAlert && c.EntropyAction != ActionAsk && c.EntropyAction != ActionDeny {
		return DLPConfig{}, fmt.Errorf("invalid entropy_action %q", c.EntropyAction)
	}
	if c.EntropyThreshold == 0 {
		c.EntropyThreshold = 4.6
	}
	if c.EntropyMinLength == 0 {
		c.EntropyMinLength = 24
	}
	if len(c.Rules) > MaxRulesPerFile {
		return DLPConfig{}, fmt.Errorf("dlp config exceeds maximum %d rules", MaxRulesPerFile)
	}
	seen := make(map[string]bool, len(c.Rules))
	for i := range c.Rules {
		r := &c.Rules[i]
		r.ID = strings.TrimSpace(r.ID)
		r.Action = strings.ToLower(strings.TrimSpace(r.Action))
		r.Direction = strings.ToLower(strings.TrimSpace(r.Direction))
		if r.Direction == "" {
			r.Direction = "both"
		}
		if !validRuleIDRe.MatchString(r.ID) {
			return DLPConfig{}, fmt.Errorf("dlp rule[%d]: invalid id %q", i, r.ID)
		}
		if seen[r.ID] {
			return DLPConfig{}, fmt.Errorf("dlp rule[%d]: duplicate id %q", i, r.ID)
		}
		seen[r.ID] = true
		if r.Action != ActionAsk && r.Action != ActionDeny && r.Action != ActionAlert {
			return DLPConfig{}, fmt.Errorf("dlp rule %q: invalid action %q", r.ID, r.Action)
		}
		if r.Direction != "request" && r.Direction != "response" && r.Direction != "both" {
			return DLPConfig{}, fmt.Errorf("dlp rule %q: invalid direction %q", r.ID, r.Direction)
		}
		if strings.TrimSpace(r.Pattern) == "" {
			return DLPConfig{}, fmt.Errorf("dlp rule %q: pattern is required", r.ID)
		}
		if _, err := compileRegex(r.Pattern, false); err != nil {
			return DLPConfig{}, fmt.Errorf("dlp rule %q: invalid pattern: %w", r.ID, err)
		}
	}
	return c, nil
}

// ParseTaintConfig parses and validates taint.yaml.
func ParseTaintConfig(raw string) (TaintConfig, error) {
	if len(raw) > MaxConfigBytes {
		return TaintConfig{}, fmt.Errorf("taint config exceeds maximum size")
	}
	var c TaintConfig
	if err := yaml.Unmarshal([]byte(raw), &c); err != nil {
		return TaintConfig{}, fmt.Errorf("parse taint config: %w", err)
	}
	if c.Version == 0 {
		c.Version = CurrentSchemaVersion
	}
	if c.Version != CurrentSchemaVersion {
		return TaintConfig{}, fmt.Errorf("unsupported version %d", c.Version)
	}
	if c.TTLMinutes <= 0 {
		c.TTLMinutes = 60
	}
	if len(c.SensitiveSources)+len(c.UntrustedSources)+len(c.Flows) > MaxRulesPerFile {
		return TaintConfig{}, fmt.Errorf("taint config exceeds maximum %d entries", MaxRulesPerFile)
	}
	for _, s := range append(append([]TaintSource{}, c.SensitiveSources...), c.UntrustedSources...) {
		if strings.TrimSpace(s.Tag) == "" {
			return TaintConfig{}, fmt.Errorf("taint source %q: tag is required", s.ID)
		}
		for label, pat := range map[string]string{
			"tool_pattern": s.ToolPattern,
			"pattern":      s.Pattern,
			"host_pattern": s.HostPattern,
		} {
			if pat != "" {
				if _, err := compileRegex(pat, false); err != nil {
					return TaintConfig{}, fmt.Errorf("taint source %q: invalid %s: %w", s.ID, label, err)
				}
			}
		}
	}
	seen := make(map[string]bool, len(c.Flows))
	for i := range c.Flows {
		f := &c.Flows[i]
		f.ID = strings.TrimSpace(f.ID)
		f.Action = strings.ToLower(strings.TrimSpace(f.Action))
		if !validRuleIDRe.MatchString(f.ID) {
			return TaintConfig{}, fmt.Errorf("taint flow[%d]: invalid id %q", i, f.ID)
		}
		if seen[f.ID] {
			return TaintConfig{}, fmt.Errorf("taint flow[%d]: duplicate id %q", i, f.ID)
		}
		seen[f.ID] = true
		if f.Action != ActionAsk && f.Action != ActionDeny {
			return TaintConfig{}, fmt.Errorf("taint flow %q: invalid action %q", f.ID, f.Action)
		}
		if len(f.RequiredTags) == 0 {
			return TaintConfig{}, fmt.Errorf("taint flow %q: required_tags cannot be empty", f.ID)
		}
		for label, pat := range map[string]string{
			"egress_tool_pattern": f.EgressToolPattern,
			"egress_pattern":      f.EgressPattern,
			"egress_host_pattern": f.EgressHostPattern,
		} {
			if pat != "" {
				var err error
				if label == "egress_host_pattern" {
					_, err = compileHostMatcher(pat)
				} else {
					_, err = compileRegex(pat, false)
				}
				if err != nil {
					return TaintConfig{}, fmt.Errorf("taint flow %q: invalid %s: %w", f.ID, label, err)
				}
			}
		}
		for _, ex := range f.EgressExcludeHosts {
			if _, err := compileHostMatcher(ex); err != nil {
				return TaintConfig{}, fmt.Errorf("taint flow %q: invalid egress_exclude_hosts %q: %w", f.ID, ex, err)
			}
		}
	}
	return c, nil
}

// ValidateNetworkFile validates a named network YAML/JSON document according to its kind.
func ValidateNetworkFile(name, kind, raw string) (string, error) {
	if !IsValidNetworkFileName(name) {
		return "", fmt.Errorf("invalid network config filename %q (use lowercase letters, digits, ., _, - ending in .yaml/.yml/.json)", name)
	}
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = InferNetworkFileKind(name)
	}
	switch k {
	case "domains":
		_, err := ParseDomainsConfig(raw)
		return k, err
	case "mcp":
		_, err := ParseMCPProxyConfig(raw)
		return k, err
	case "dlp":
		_, err := ParseDLPConfig(raw)
		return k, err
	case "taint":
		_, err := ParseTaintConfig(raw)
		return k, err
	default:
		return "", fmt.Errorf("unknown network config kind %q (expected domains, mcp, dlp, or taint)", k)
	}
}

// ComputeBundleETag hashes the policy and sorted network config files into a weak-free SHA-256 ETag.
func ComputeBundleETag(policyPreset, policyYAML, networkPreset string, files []NetworkFileDoc) string {
	h := sha256.New()
	_, _ = h.Write([]byte("v1\n"))
	_, _ = h.Write([]byte(policyPreset + "\n"))
	_, _ = h.Write([]byte(policyYAML + "\n--\n"))
	_, _ = h.Write([]byte(networkPreset + "\n"))
	sorted := append([]NetworkFileDoc(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, f := range sorted {
		_, _ = h.Write([]byte(f.Name + ":" + f.Kind + "\n"))
		_, _ = h.Write([]byte(f.Content + "\n--\n"))
	}
	return `"` + hex.EncodeToString(h.Sum(nil))[:24] + `"`
}

// MutatePolicyRule applies an admin rule action triggered from Watchtower UI votes:
// "remove_rule", "disable_rule", "enable_rule", "change_to_ask", or "change_to_deny".
func MutatePolicyRule(rawYAML, ruleID, action string) (string, error) {
	p, err := ParsePolicy(rawYAML)
	if err != nil {
		return "", err
	}
	found := false
	next := make([]PolicyRule, 0, len(p.Rules))
	for _, r := range p.Rules {
		if r.ID != ruleID {
			next = append(next, r)
			continue
		}
		found = true
		switch action {
		case "remove_rule":
			continue
		case "disable_rule":
			r.Enabled = false
		case "enable_rule":
			r.Enabled = true
		case "change_to_ask":
			r.Action = ActionAsk
		case "change_to_deny":
			r.Action = ActionDeny
		default:
			return "", fmt.Errorf("unsupported rule action %q", action)
		}
		next = append(next, r)
	}
	if !found {
		return "", fmt.Errorf("rule %q not found", ruleID)
	}
	p.Rules = next
	p.Mode = PresetCustom
	return MarshalPolicyYAML(p)
}

// MutateNetworkRule applies an admin rule action to a network config file.
func MutateNetworkRule(kind, rawYAML, ruleID, action string) (string, error) {
	apply := func(enabled *bool, ruleAct *string) (keep bool, err error) {
		switch action {
		case "remove_rule":
			return false, nil
		case "disable_rule":
			*enabled = false
			return true, nil
		case "enable_rule":
			*enabled = true
			return true, nil
		case "change_to_ask":
			*ruleAct = ActionAsk
			return true, nil
		case "change_to_deny":
			*ruleAct = ActionDeny
			return true, nil
		default:
			return true, fmt.Errorf("unsupported rule action %q", action)
		}
	}
	switch kind {
	case "domains":
		c, err := ParseDomainsConfig(rawYAML)
		if err != nil {
			return "", err
		}
		found := false
		out := make([]DomainRule, 0, len(c.Rules))
		for _, r := range c.Rules {
			if r.ID == ruleID {
				found = true
				keep, err := apply(&r.Enabled, &r.Action)
				if err != nil {
					return "", err
				}
				if !keep {
					continue
				}
			}
			out = append(out, r)
		}
		if !found {
			return "", fmt.Errorf("rule %q not found", ruleID)
		}
		c.Rules = out
		b, err := yaml.Marshal(&c)
		return string(b), err
	case "mcp":
		c, err := ParseMCPProxyConfig(rawYAML)
		if err != nil {
			return "", err
		}
		found := false
		out := make([]MCPRule, 0, len(c.Rules))
		for _, r := range c.Rules {
			if r.ID == ruleID {
				found = true
				keep, err := apply(&r.Enabled, &r.Action)
				if err != nil {
					return "", err
				}
				if !keep {
					continue
				}
			}
			out = append(out, r)
		}
		if !found {
			return "", fmt.Errorf("rule %q not found", ruleID)
		}
		c.Rules = out
		b, err := yaml.Marshal(&c)
		return string(b), err
	case "dlp":
		c, err := ParseDLPConfig(rawYAML)
		if err != nil {
			return "", err
		}
		found := false
		out := make([]DLPRule, 0, len(c.Rules))
		for _, r := range c.Rules {
			if r.ID == ruleID {
				found = true
				keep, err := apply(&r.Enabled, &r.Action)
				if err != nil {
					return "", err
				}
				if !keep {
					continue
				}
			}
			out = append(out, r)
		}
		if !found {
			return "", fmt.Errorf("rule %q not found", ruleID)
		}
		c.Rules = out
		b, err := yaml.Marshal(&c)
		return string(b), err
	case "taint":
		c, err := ParseTaintConfig(rawYAML)
		if err != nil {
			return "", err
		}
		found := false
		out := make([]TaintFlow, 0, len(c.Flows))
		for _, r := range c.Flows {
			if r.ID == ruleID {
				found = true
				keep, err := apply(&r.Enabled, &r.Action)
				if err != nil {
					return "", err
				}
				if !keep {
					continue
				}
			}
			out = append(out, r)
		}
		if !found {
			return "", fmt.Errorf("rule %q not found", ruleID)
		}
		c.Flows = out
		b, err := yaml.Marshal(&c)
		return string(b), err
	default:
		return "", fmt.Errorf("unsupported network config kind %q", kind)
	}
}

// MutateMCPInventoryPolicy applies a 1-click admin governance decision from the
// Watchtower Inventory tab ("allow", "ask", "deny", or "reset") onto mcp.yaml for
// a specific MCP server or MCP tool. Setting allow/ask/deny automatically enables
// mcp.yaml so the decision takes effect immediately.
func MutateMCPInventoryPolicy(rawYAML, kind, serverName, toolName, action string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	act := strings.ToLower(strings.TrimSpace(action))
	srv := strings.TrimSpace(serverName)
	tool := strings.TrimSpace(toolName)
	if k == InvMCPServer && srv == "" {
		srv = tool
	}
	if srv == "" {
		return "", fmt.Errorf("server_name is required")
	}
	if k != InvMCPServer && k != InvMCPTool {
		return "", fmt.Errorf("unsupported inventory kind %q (expected mcp_server or mcp_tool)", kind)
	}
	if k == InvMCPTool && tool == "" {
		return "", fmt.Errorf("tool name is required for mcp_tool")
	}
	switch act {
	case ActionAllow, ActionAsk, ActionDeny, "reset":
	default:
		return "", fmt.Errorf("unsupported inventory policy action %q (expected allow, ask, deny, or reset)", action)
	}

	var c MCPProxyConfig
	if strings.TrimSpace(rawYAML) != "" {
		var err error
		c, err = ParseMCPProxyConfig(rawYAML)
		if err != nil {
			return "", err
		}
	} else {
		c = MCPProxyConfig{
			Version:        CurrentSchemaVersion,
			DefaultAction:  ActionAllow,
			PinSchemas:     true,
			OnSchemaChange: ActionAsk,
			BlockLANBind:   true,
		}
	}

	srvPat := "^" + regexp.QuoteMeta(srv) + "$"
	if act != "reset" {
		c.Enabled = true
	}

	removePattern := func(list []string, target string) []string {
		out := make([]string, 0, len(list))
		for _, item := range list {
			if strings.TrimSpace(item) == target {
				continue
			}
			out = append(out, item)
		}
		return out
	}
	addPattern := func(list []string, target string) []string {
		for _, item := range list {
			if strings.TrimSpace(item) == target {
				return list
			}
		}
		return append(list, target)
	}
	removeRuleID := func(rules []MCPRule, id string) []MCPRule {
		out := make([]MCPRule, 0, len(rules))
		for _, r := range rules {
			if r.ID == id {
				continue
			}
			out = append(out, r)
		}
		return out
	}

	if k == InvMCPServer {
		ruleID := inventoryRuleID("wt-inv-srv-", srv)
		c.AllowedServers = removePattern(c.AllowedServers, srvPat)
		c.DeniedServers = removePattern(c.DeniedServers, srvPat)
		c.Rules = removeRuleID(c.Rules, ruleID)

		switch act {
		case ActionAllow:
			c.AllowedServers = addPattern(c.AllowedServers, srvPat)
		case ActionDeny:
			c.DeniedServers = addPattern(c.DeniedServers, srvPat)
		case ActionAsk:
			c.Rules = append([]MCPRule{{
				ID:            ruleID,
				Name:          "Confirm MCP server " + srv,
				Enabled:       true,
				Action:        ActionAsk,
				ServerPattern: srvPat,
				Severity:      SeverityMedium,
				Message:       fmt.Sprintf("Confirm MCP tool call on server %q.", srv),
			}}, c.Rules...)
		}
	} else {
		toolPat := "^" + regexp.QuoteMeta(tool) + "$"
		ruleID := inventoryRuleID("wt-inv-tool-", srv+"-"+tool)
		c.Rules = removeRuleID(c.Rules, ruleID)
		if act != "reset" {
			// If explicitly allowing a specific tool, ensure its parent server is not hard-denied by an exact match.
			if act == ActionAllow {
				c.DeniedServers = removePattern(c.DeniedServers, srvPat)
			}
			label := "Allow"
			sev := SeverityLow
			msg := fmt.Sprintf("Allow MCP tool %s:%s.", srv, tool)
			if act == ActionAsk {
				label = "Confirm"
				sev = SeverityMedium
				msg = fmt.Sprintf("Confirm MCP tool call %s:%s.", srv, tool)
			} else if act == ActionDeny {
				label = "Block"
				sev = SeverityHigh
				msg = fmt.Sprintf("MCP tool %s:%s is blocked by Watchtower policy.", srv, tool)
			}
			newRule := MCPRule{
				ID:            ruleID,
				Name:          fmt.Sprintf("%s MCP tool %s:%s", label, srv, tool),
				Enabled:       true,
				Action:        act,
				ServerPattern: srvPat,
				ToolPattern:   toolPat,
				Severity:      sev,
				Message:       msg,
			}
			// Prepend explicit overrides so tool-level Allow/ASK/Deny rules take precedence over broad patterns.
			c.Rules = append([]MCPRule{newRule}, c.Rules...)
		}
	}

	b, err := yaml.Marshal(&c)
	if err != nil {
		return "", err
	}
	if _, err := ParseMCPProxyConfig(string(b)); err != nil {
		return "", err
	}
	return string(b), nil
}

func inventoryRuleID(prefix, raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 56 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "item"
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + slug + "-" + hex.EncodeToString(sum[:3])
}

// compileHostMatcher accepts simple domain globs ("*.github.com", "evil.com")
// or explicit regexes ("re:^.*\\.ngrok\\.io$").
func compileHostMatcher(pattern string) (*regexp.Regexp, error) {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return nil, fmt.Errorf("empty host pattern")
	}
	if strings.HasPrefix(p, "re:") {
		return compileRegex(strings.TrimPrefix(p, "re:"), false)
	}
	if strings.ContainsAny(p, `^$+?()[]{}|\`) {
		return compileRegex(p, false)
	}
	quoted := regexp.QuoteMeta(strings.ToLower(p))
	quoted = strings.ReplaceAll(quoted, `\*\.`, `(?:[a-z0-9-]+\.)+`)
	quoted = strings.ReplaceAll(quoted, `\*`, `[a-z0-9.-]*`)
	return regexp.Compile(`(?i)^` + quoted + `$`)
}
