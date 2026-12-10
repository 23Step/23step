package watchtower

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

type compiledPolicyRule struct {
	rule   PolicyRule
	types  map[string]bool
	re     *regexp.Regexp
	toolRe *regexp.Regexp
}

type compiledDomainRule struct {
	rule    DomainRule
	hostRe  *regexp.Regexp
	pathRe  *regexp.Regexp
	methods map[string]bool
}

type compiledMCPRule struct {
	rule       MCPRule
	serverRe   *regexp.Regexp
	toolRe     *regexp.Regexp
	argsRe     *regexp.Regexp
	responseRe *regexp.Regexp
}

type compiledDLPRule struct {
	rule DLPRule
	re   *regexp.Regexp
}

type compiledTaintSource struct {
	src    TaintSource
	types  map[string]bool
	toolRe *regexp.Regexp
	re     *regexp.Regexp
	hostRe *regexp.Regexp
}

type compiledTaintFlow struct {
	flow      TaintFlow
	types     map[string]bool
	toolRe    *regexp.Regexp
	re        *regexp.Regexp
	hostRe    *regexp.Regexp
	excludeRe []*regexp.Regexp
}

type sessionTaintState struct {
	tags map[string]time.Time
}

// Engine compiles and evaluates a Watchtower ConfigBundle with low sub-millisecond
// deterministic latency (regex, DLP/entropy, MCP RBAC, domain rules, and stateful taint).
type Engine struct {
	mu sync.RWMutex

	bundleETag string
	version    int64

	policy      PolicyFile
	policyRules []compiledPolicyRule

	domainsFile   string
	domains       DomainsConfig
	allowDomainRe []*regexp.Regexp
	domainRules   []compiledDomainRule

	mcpFile      string
	mcp          MCPProxyConfig
	mcpAllowRe   []*regexp.Regexp
	mcpDenyRe    []*regexp.Regexp
	mcpRules     []compiledMCPRule

	dlpFile  string
	dlp      DLPConfig
	dlpRules []compiledDLPRule

	taintFile    string
	taint        TaintConfig
	taintSources []compiledTaintSource
	taintFlows   []compiledTaintFlow

	taintMu       sync.Mutex
	sessionTaints map[string]*sessionTaintState
	pendingGates  map[string]EvalMatch // queued next-tool gate after post-hook hit (e.g. thoughts)
}

// NewEngine creates an empty (off-mode) Watchtower evaluation engine.
func NewEngine() *Engine {
	return &Engine{
		policy:        PolicyFile{Version: CurrentSchemaVersion, Mode: PresetOff},
		sessionTaints: make(map[string]*sessionTaintState),
		pendingGates:  make(map[string]EvalMatch),
	}
}

// CompileBundle parses and compiles all policy and network configs atomically.
func (e *Engine) CompileBundle(b ConfigBundle) error {
	var pol PolicyFile
	if strings.TrimSpace(b.PolicyYAML) != "" {
		var err error
		pol, err = ParsePolicy(b.PolicyYAML)
		if err != nil {
			return fmt.Errorf("policy.yaml: %w", err)
		}
	} else {
		pol = PolicyFile{Version: CurrentSchemaVersion, Mode: PresetOff}
	}
	if b.PolicyPreset == PresetOff {
		pol.Mode = PresetOff
	}

	cPol := make([]compiledPolicyRule, 0, len(pol.Rules))
	for _, r := range pol.Rules {
		if !r.Enabled {
			continue
		}
		re, err := compileRegex(r.Pattern, r.CaseSensitive)
		if err != nil {
			return err
		}
		var tRe *regexp.Regexp
		if r.ToolPattern != "" {
			tRe, err = compileRegex(r.ToolPattern, false)
			if err != nil {
				return err
			}
		}
		tMap := make(map[string]bool, len(r.Types))
		for _, t := range r.Types {
			tMap[t] = true
		}
		cPol = append(cPol, compiledPolicyRule{rule: r, types: tMap, re: re, toolRe: tRe})
	}

	var (
		domCfg    DomainsConfig
		domFile   = NetworkFileDomains
		allowDom  []*regexp.Regexp
		domRules  []compiledDomainRule
		mcpCfg    MCPProxyConfig
		mcpFile   = NetworkFileMCP
		mcpAllow  []*regexp.Regexp
		mcpDeny   []*regexp.Regexp
		mcpRules  []compiledMCPRule
		dlpCfg    DLPConfig
		dlpFile   = NetworkFileDLP
		dlpRules  []compiledDLPRule
		taintCfg  TaintConfig
		taintFile = NetworkFileTaint
		tSources  []compiledTaintSource
		tFlows    []compiledTaintFlow
	)

	if b.NetworkPreset != PresetOff {
		for _, f := range b.NetworkFiles {
			if strings.TrimSpace(f.Content) == "" {
				continue
			}
			kind := f.Kind
			if kind == "" {
				kind = InferNetworkFileKind(f.Name)
			}
			switch kind {
			case "domains":
				c, err := ParseDomainsConfig(f.Content)
				if err != nil {
					return fmt.Errorf("%s: %w", f.Name, err)
				}
				if !c.Enabled {
					continue
				}
				domCfg = mergeDomainsConfig(domCfg, c)
				domFile = f.Name
				for _, pat := range c.AllowDomains {
					re, err := compileHostMatcher(pat)
					if err != nil {
						return err
					}
					allowDom = append(allowDom, re)
				}
				for _, r := range c.Rules {
					if !r.Enabled {
						continue
					}
					hRe, err := compileHostMatcher(r.HostPattern)
					if err != nil {
						return err
					}
					var pRe *regexp.Regexp
					if r.PathPattern != "" {
						pRe, err = compileRegex(r.PathPattern, false)
						if err != nil {
							return err
						}
					}
					mm := make(map[string]bool, len(r.Methods))
					for _, m := range r.Methods {
						mm[strings.ToUpper(strings.TrimSpace(m))] = true
					}
					domRules = append(domRules, compiledDomainRule{rule: r, hostRe: hRe, pathRe: pRe, methods: mm})
				}
			case "mcp":
				c, err := ParseMCPProxyConfig(f.Content)
				if err != nil {
					return fmt.Errorf("%s: %w", f.Name, err)
				}
				if !c.Enabled {
					continue
				}
				mcpCfg = mergeMCPConfig(mcpCfg, c)
				mcpFile = f.Name
				for _, s := range c.AllowedServers {
					re, err := compileRegex(s, false)
					if err != nil {
						return err
					}
					mcpAllow = append(mcpAllow, re)
				}
				for _, s := range c.DeniedServers {
					re, err := compileRegex(s, false)
					if err != nil {
						return err
					}
					mcpDeny = append(mcpDeny, re)
				}
				for _, r := range c.Rules {
					if !r.Enabled {
						continue
					}
					cr := compiledMCPRule{rule: r}
					if r.ServerPattern != "" {
						if cr.serverRe, err = compileRegex(r.ServerPattern, false); err != nil {
							return err
						}
					}
					if r.ToolPattern != "" {
						if cr.toolRe, err = compileRegex(r.ToolPattern, false); err != nil {
							return err
						}
					}
					if r.ArgsPattern != "" {
						if cr.argsRe, err = compileRegex(r.ArgsPattern, false); err != nil {
							return err
						}
					}
					if r.ResponsePattern != "" {
						if cr.responseRe, err = compileRegex(r.ResponsePattern, false); err != nil {
							return err
						}
					}
					mcpRules = append(mcpRules, cr)
				}
			case "dlp":
				c, err := ParseDLPConfig(f.Content)
				if err != nil {
					return fmt.Errorf("%s: %w", f.Name, err)
				}
				if !c.Enabled {
					continue
				}
				dlpCfg = c
				dlpFile = f.Name
				for _, r := range c.Rules {
					if !r.Enabled {
						continue
					}
					re, err := compileRegex(r.Pattern, false)
					if err != nil {
						return err
					}
					dlpRules = append(dlpRules, compiledDLPRule{rule: r, re: re})
				}
			case "taint":
				c, err := ParseTaintConfig(f.Content)
				if err != nil {
					return fmt.Errorf("%s: %w", f.Name, err)
				}
				if !c.Enabled {
					continue
				}
				taintCfg = c
				taintFile = f.Name
				for _, s := range append(append([]TaintSource{}, c.SensitiveSources...), c.UntrustedSources...) {
					cs := compiledTaintSource{src: s, types: normalizeTypeSet(s.Types)}
					if s.ToolPattern != "" {
						if cs.toolRe, err = compileRegex(s.ToolPattern, false); err != nil {
							return err
						}
					}
					if s.Pattern != "" {
						if cs.re, err = compileRegex(s.Pattern, false); err != nil {
							return err
						}
					}
					if s.HostPattern != "" {
						if cs.hostRe, err = compileHostMatcher(s.HostPattern); err != nil {
							return err
						}
					}
					tSources = append(tSources, cs)
				}
				for _, fl := range c.Flows {
					if !fl.Enabled {
						continue
					}
					cf := compiledTaintFlow{flow: fl, types: normalizeTypeSet(fl.EgressTypes)}
					if fl.EgressToolPattern != "" {
						if cf.toolRe, err = compileRegex(fl.EgressToolPattern, false); err != nil {
							return err
						}
					}
					if fl.EgressPattern != "" {
						if cf.re, err = compileRegex(fl.EgressPattern, false); err != nil {
							return err
						}
					}
					if fl.EgressHostPattern != "" {
						if cf.hostRe, err = compileHostMatcher(fl.EgressHostPattern); err != nil {
							return err
						}
					}
					for _, ex := range fl.EgressExcludeHosts {
						exRe, err := compileHostMatcher(ex)
						if err != nil {
							return err
						}
						cf.excludeRe = append(cf.excludeRe, exRe)
					}
					tFlows = append(tFlows, cf)
				}
			}
		}
	}

	e.mu.Lock()
	e.bundleETag = b.ETag
	e.version = b.Version
	e.policy = pol
	e.policyRules = cPol
	e.domainsFile = domFile
	e.domains = domCfg
	e.allowDomainRe = allowDom
	e.domainRules = domRules
	e.mcpFile = mcpFile
	e.mcp = mcpCfg
	e.mcpAllowRe = mcpAllow
	e.mcpDenyRe = mcpDeny
	e.mcpRules = mcpRules
	e.dlpFile = dlpFile
	e.dlp = dlpCfg
	e.dlpRules = dlpRules
	e.taintFile = taintFile
	e.taint = taintCfg
	e.taintSources = tSources
	e.taintFlows = tFlows
	e.mu.Unlock()
	return nil
}

func mergeDomainsConfig(base, next DomainsConfig) DomainsConfig {
	base.Enabled = base.Enabled || next.Enabled
	if next.Listen != "" {
		base.Listen = next.Listen
	}
	if next.DefaultAction != "" {
		if base.DefaultAction == "" || actionRank(next.DefaultAction) > actionRank(base.DefaultAction) {
			base.DefaultAction = next.DefaultAction
		}
	}
	base.TLSMITMEnabled = base.TLSMITMEnabled || next.TLSMITMEnabled
	if next.AskTimeoutSeconds > 0 {
		base.AskTimeoutSeconds = next.AskTimeoutSeconds
	}
	if next.OnTimeout != "" {
		base.OnTimeout = next.OnTimeout
	}
	return base
}

func mergeMCPConfig(base, next MCPProxyConfig) MCPProxyConfig {
	base.Enabled = base.Enabled || next.Enabled
	if next.DefaultAction != "" && (base.DefaultAction == "" || actionRank(next.DefaultAction) > actionRank(base.DefaultAction)) {
		base.DefaultAction = next.DefaultAction
	}
	base.PinSchemas = base.PinSchemas || next.PinSchemas
	if next.OnSchemaChange != "" && (base.OnSchemaChange == "" || actionRank(next.OnSchemaChange) > actionRank(base.OnSchemaChange)) {
		base.OnSchemaChange = next.OnSchemaChange
	}
	base.BlockUnpinnedNPX = base.BlockUnpinnedNPX || next.BlockUnpinnedNPX
	base.BlockLANBind = base.BlockLANBind || next.BlockLANBind
	if next.AskTimeoutSeconds > 0 {
		base.AskTimeoutSeconds = next.AskTimeoutSeconds
	}
	if next.OnTimeout != "" {
		base.OnTimeout = next.OnTimeout
	}
	return base
}

func actionRank(a string) int {
	switch a {
	case ActionDeny:
		return 3
	case ActionAsk:
		return 2
	case ActionAlert:
		return 1
	default:
		return 0
	}
}

func normalizeTypeSet(types []string) map[string]bool {
	if len(types) == 0 {
		return map[string]bool{TypeAll: true}
	}
	m := make(map[string]bool, len(types))
	for _, t := range types {
		m[NormalizeEventType(t)] = true
	}
	return m
}

// expandEventTypes expands specific tool event types so a shell_commands event
// matches rules written for shell_commands, tool_calls, and all.
func expandEventTypes(evType string) []string {
	nt := NormalizeEventType(evType)
	switch nt {
	case TypeShellCommands, TypeFileReads, TypeFileEdits, TypeMCPCalls:
		return []string{nt, TypeToolCalls, TypeAll}
	case TypeMCPResults:
		return []string{nt, TypeToolResults, TypeAll}
	default:
		return []string{nt, TypeAll}
	}
}

// PolicySnapshot returns current compiled PolicyFile settings.
func (e *Engine) PolicySnapshot() PolicyFile {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.policy
}

// DomainsSnapshot returns current compiled DomainsConfig settings.
func (e *Engine) DomainsSnapshot() DomainsConfig {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.domains
}

// MCPSnapshot returns current compiled MCPProxyConfig settings.
func (e *Engine) MCPSnapshot() MCPProxyConfig {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.mcp
}

// DLPSnapshot returns current compiled DLPConfig settings.
func (e *Engine) DLPSnapshot() DLPConfig {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.dlp
}

// Meta returns current bundle version and ETag.
func (e *Engine) Meta() (version int64, etag string) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.version, e.bundleETag
}

// EvaluateEvent checks an agent event against policy.yaml rules AND stateful
// taint tracking (recording new taint tags first). Returns the highest-severity
// match (DENY takes precedence over ASK).
func (e *Engine) EvaluateEvent(in EvalInput) EvalMatch {
	evType := NormalizeEventType(in.EventType)
	expanded := expandEventTypes(evType)

	e.mu.RLock()
	pol := e.policy
	pRules := e.policyRules
	domCfg := e.domains
	taintCfg := e.taint
	taintFile := e.taintFile
	tSources := e.taintSources
	tFlows := e.taintFlows
	e.mu.RUnlock()

	// 1. Update & check stateful taint tracking if enabled.
	var taintMatch EvalMatch
	if taintCfg.Enabled && in.SessionID != "" {
		now := time.Now().UTC()
		ttl := time.Duration(taintCfg.TTLMinutes) * time.Minute
		for _, cs := range tSources {
			if !matchesAnyType(cs.types, expanded) {
				continue
			}
			if cs.toolRe != nil && !cs.toolRe.MatchString(in.ToolName) {
				continue
			}
			if cs.hostRe != nil && !cs.hostRe.MatchString(in.Target) {
				continue
			}
			if cs.re != nil && !cs.re.MatchString(in.Text) {
				continue
			}
			e.addTaintTag(in.SessionID, cs.src.Tag, now, ttl)
		}
		activeTags := e.activeTaintTags(in.SessionID, now)
		if len(activeTags) > 0 {
			for _, cf := range tFlows {
				if !hasAllTags(activeTags, cf.flow.RequiredTags) {
					continue
				}
				if !matchesAnyType(cf.types, expanded) {
					continue
				}
				if cf.toolRe != nil && !cf.toolRe.MatchString(in.ToolName) {
					continue
				}
				if cf.hostRe != nil && (in.Target == "" || !cf.hostRe.MatchString(in.Target) || matchesAnyRe(cf.excludeRe, in.Target)) {
					continue
				}
				if cf.re != nil && !cf.re.MatchString(in.Text) {
					continue
				}
				cand := EvalMatch{
					Matched:        true,
					Action:         cf.flow.Action,
					Source:         SourceNetwork,
					ConfigFile:     taintFile,
					RuleID:         cf.flow.ID,
					RuleName:       cf.flow.Name,
					EventType:      evType,
					ToolName:       in.ToolName,
					Target:         in.Target,
					Severity:       nonEmpty(cf.flow.Severity, SeverityHigh),
					Category:       "exfiltration",
					Message:        nonEmpty(cf.flow.Message, "Potential toxic data-flow detected across session taint tags."),
					MatchPreview:   SafeMatchPreview(in.Text, 180),
					TaintTags:      sortedTags(cf.flow.RequiredTags),
					TimeoutSeconds: int(pol.EffectiveTimeout().Seconds()),
					OnTimeout:      pol.EffectiveOnTimeout(),
				}
				if actionRank(cand.Action) > actionRank(taintMatch.Action) {
					taintMatch = cand
				}
			}
		}
	}

	// 2. Evaluate policy.yaml regex rules (if mode != off).
	var best EvalMatch
	if pol.Mode != PresetOff {
		// Check if a queued post-hook gate (e.g. from a matched thought) should gate this tool call.
		if in.SessionID != "" && isPreToolType(evType) {
			if queued, ok := e.consumePendingGate(in.SessionID); ok {
				best = queued
			}
		}
		for _, cr := range pRules {
			if !matchesAnyType(cr.types, expanded) {
				continue
			}
			if cr.toolRe != nil && !cr.toolRe.MatchString(in.ToolName) {
				continue
			}
			loc := cr.re.FindStringIndex(in.Text)
			if loc == nil {
				continue
			}
			snippet := extractContextWindow(in.Text, loc[0], loc[1], 60)
			cand := EvalMatch{
				Matched:        true,
				Action:         cr.rule.Action,
				Source:         SourcePolicy,
				ConfigFile:     "policy.yaml",
				RuleID:         cr.rule.ID,
				RuleName:       cr.rule.Name,
				EventType:      evType,
				ToolName:       in.ToolName,
				Target:         in.Target,
				Severity:       cr.rule.Severity,
				Category:       cr.rule.Category,
				Message:        nonEmpty(cr.rule.Message, cr.rule.Description),
				MatchPreview:   SafeMatchPreview(snippet, 180),
				Pattern:        cr.rule.Pattern,
				TimeoutSeconds: int(pol.EffectiveTimeout().Seconds()),
				OnTimeout:      pol.EffectiveOnTimeout(),
			}
			if actionRank(cand.Action) > actionRank(best.Action) {
				best = cand
			}
			if best.Action == ActionDeny {
				break
			}
		}
		if best.Matched && pol.GateNextToolOnPostMatch && in.SessionID != "" && isPostOnlyType(evType) {
			best.GateNextTool = true
			e.setPendingGate(in.SessionID, best)
		}
	}

	// 3. Evaluate domains.yaml (and host-based taint flows) for outbound URL/browser/network tool calls.
	var domainMatch EvalMatch
	if (domCfg.Enabled || taintCfg.Enabled) && isPreToolType(evType) {
		for _, tgt := range extractOutboundDomainTargets(in, evType) {
			dm := e.EvaluateDomain(in.SessionID, tgt.method, tgt.host, tgt.path)
			if !dm.Matched {
				continue
			}
			if dm.ToolName == "" && in.ToolName != "" {
				dm.ToolName = in.ToolName
			}
			if actionRank(dm.Action) > actionRank(domainMatch.Action) {
				domainMatch = dm
			}
			if domainMatch.Action == ActionDeny {
				break
			}
		}
	}

	if taintMatch.Matched && actionRank(taintMatch.Action) > actionRank(best.Action) {
		best = taintMatch
	}
	if domainMatch.Matched && actionRank(domainMatch.Action) > actionRank(best.Action) {
		best = domainMatch
	}
	if best.Matched {
		return best
	}
	return EvalMatch{Action: ActionAllow, EventType: evType}
}

// normalizeDomainEvalHost canonicalizes host/authority strings before domain rule
// matching: strips ports, IPv6 brackets, trailing FQDN dots, unmaps IPv4-mapped
// IPv6 addresses, and converts BSD inet_aton obfuscated IPv4 literals
// (decimal/hex/octal) to canonical dotted-quad form.
func normalizeDomainEvalHost(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	if h == "" {
		return ""
	}
	if hostPart, _, err := net.SplitHostPort(h); err == nil {
		h = hostPart
	} else if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	} else if strings.Count(h, ":") == 1 {
		if idx := strings.LastIndex(h, ":"); idx > 0 {
			h = h[:idx]
		}
	}
	h = strings.Trim(strings.TrimSpace(h), "[]")
	h = strings.TrimRight(h, ".")
	if h == "" {
		return ""
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().String()
	}
	if ipv4, ok := canonicalizeObfuscatedIPv4(h); ok {
		return ipv4
	}
	return h
}

func canonicalizeObfuscatedIPv4(host string) (string, bool) {
	parts := strings.Split(host, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return "", false
	}
	vals := make([]uint64, len(parts))
	for i, part := range parts {
		if part == "" {
			return "", false
		}
		// Reject signs or underscores accepted by Go's ParseUint.
		if strings.ContainsAny(part, "+-_") {
			return "", false
		}
		v, err := strconv.ParseUint(part, 0, 32)
		if err != nil {
			return "", false
		}
		vals[i] = v
	}
	var ip uint32
	switch len(vals) {
	case 1:
		ip = uint32(vals[0])
	case 2:
		if vals[0] > 0xff || vals[1] > 0xffffff {
			return "", false
		}
		ip = uint32(vals[0]<<24 | vals[1])
	case 3:
		if vals[0] > 0xff || vals[1] > 0xff || vals[2] > 0xffff {
			return "", false
		}
		ip = uint32(vals[0]<<24 | vals[1]<<16 | vals[2])
	case 4:
		if vals[0] > 0xff || vals[1] > 0xff || vals[2] > 0xff || vals[3] > 0xff {
			return "", false
		}
		ip = uint32(vals[0]<<24 | vals[1]<<16 | vals[2]<<8 | vals[3])
	}
	addr := netip.AddrFrom4([4]byte{byte(ip >> 24), byte(ip >> 16), byte(ip >> 8), byte(ip)})
	return addr.String(), true
}

// EvaluateDomain checks an outbound HTTP/HTTPS CONNECT proxy request against domains.yaml and taint.yaml.
func (e *Engine) EvaluateDomain(sessionID, method, host, urlPath string) EvalMatch {
	cleanHost := normalizeDomainEvalHost(host)
	cleanMethod := strings.ToUpper(strings.TrimSpace(method))

	e.mu.RLock()
	cfg := e.domains
	file := e.domainsFile
	allowRe := e.allowDomainRe
	rules := e.domainRules
	taintCfg := e.taint
	taintFile := e.taintFile
	tFlows := e.taintFlows
	e.mu.RUnlock()

	if !cfg.Enabled && !taintCfg.Enabled {
		return EvalMatch{Action: ActionAllow}
	}

	timeout := cfg.AskTimeoutSeconds
	if timeout <= 0 {
		timeout = DefaultAskTimeoutSeconds
	}
	onTimeout := cfg.OnTimeout
	if onTimeout == "" {
		onTimeout = ActionDeny
	}

	// Taint egress check (even for otherwise-allowed hosts if matched by a flow rule).
	if taintCfg.Enabled && sessionID != "" {
		active := e.activeTaintTags(sessionID, time.Now().UTC())
		for _, cf := range tFlows {
			if !hasAllTags(active, cf.flow.RequiredTags) || cf.hostRe == nil {
				continue
			}
			if cf.hostRe.MatchString(cleanHost) && !matchesAnyRe(cf.excludeRe, cleanHost) {
				return EvalMatch{
					Matched:        true,
					Action:         cf.flow.Action,
					Source:         SourceNetwork,
					ConfigFile:     taintFile,
					RuleID:         cf.flow.ID,
					RuleName:       cf.flow.Name,
					EventType:      "network_request",
					Target:         cleanHost + urlPath,
					Severity:       nonEmpty(cf.flow.Severity, SeverityHigh),
					Category:       "exfiltration",
					Message:        nonEmpty(cf.flow.Message, "Outbound network request blocked due to tainted session flow."),
					MatchPreview:   SafeMatchPreview(cleanMethod+" "+cleanHost+urlPath, 180),
					TaintTags:      sortedTags(cf.flow.RequiredTags),
					TimeoutSeconds: timeout,
					OnTimeout:      onTimeout,
				}
			}
		}
	}

	if !cfg.Enabled {
		return EvalMatch{Action: ActionAllow}
	}

	// Explicit rule precedence: first explicit rule matching (deny/ask beat default allow).
	var best EvalMatch
	for _, cr := range rules {
		if !cr.hostRe.MatchString(cleanHost) {
			continue
		}
		if cr.pathRe != nil && !cr.pathRe.MatchString(urlPath) {
			continue
		}
		if len(cr.methods) > 0 && !cr.methods[cleanMethod] {
			continue
		}
		if cr.rule.Action == ActionAllow {
			if !best.Matched {
				return EvalMatch{Action: ActionAllow, Source: SourceNetwork, ConfigFile: file, RuleID: cr.rule.ID}
			}
			continue
		}
		cand := EvalMatch{
			Matched:        true,
			Action:         cr.rule.Action,
			Source:         SourceNetwork,
			ConfigFile:     file,
			RuleID:         cr.rule.ID,
			RuleName:       nonEmpty(cr.rule.Name, cr.rule.ID),
			EventType:      "network_request",
			Target:         cleanHost + urlPath,
			Severity:       nonEmpty(cr.rule.Severity, SeverityMedium),
			Category:       "network",
			Message:        nonEmpty(cr.rule.Message, cr.rule.Description),
			MatchPreview:   SafeMatchPreview(cleanMethod+" "+cleanHost+urlPath, 180),
			Pattern:        cr.rule.HostPattern,
			TimeoutSeconds: timeout,
			OnTimeout:      onTimeout,
		}
		if actionRank(cand.Action) > actionRank(best.Action) {
			best = cand
		}
		if best.Action == ActionDeny {
			return best
		}
	}
	if best.Matched {
		return best
	}

	for _, re := range allowRe {
		if re.MatchString(cleanHost) {
			return EvalMatch{Action: ActionAllow}
		}
	}

	if cfg.DefaultAction == ActionAsk || cfg.DefaultAction == ActionDeny {
		return EvalMatch{
			Matched:        true,
			Action:         cfg.DefaultAction,
			Source:         SourceNetwork,
			ConfigFile:     file,
			RuleID:         "wt-net-default-domain",
			RuleName:       "Unlisted outbound domain",
			EventType:      "network_request",
			Target:         cleanHost + urlPath,
			Severity:       SeverityMedium,
			Category:       "network",
			Message:        fmt.Sprintf("Domain %q is not in allow_domains (default_action=%s).", cleanHost, cfg.DefaultAction),
			MatchPreview:   SafeMatchPreview(cleanMethod+" "+cleanHost+urlPath, 180),
			TimeoutSeconds: timeout,
			OnTimeout:      onTimeout,
		}
	}
	return EvalMatch{Action: ActionAllow}
}

// EvaluateMCPCall checks an MCP tools/call request or response against mcp.yaml.
func (e *Engine) EvaluateMCPCall(server, tool, argsJSON, responseJSON string) EvalMatch {
	e.mu.RLock()
	cfg := e.mcp
	file := e.mcpFile
	allowRe := e.mcpAllowRe
	denyRe := e.mcpDenyRe
	rules := e.mcpRules
	e.mu.RUnlock()

	if !cfg.Enabled {
		return EvalMatch{Action: ActionAllow}
	}

	timeout := cfg.AskTimeoutSeconds
	if timeout <= 0 {
		timeout = DefaultAskTimeoutSeconds
	}
	onTimeout := cfg.OnTimeout
	if onTimeout == "" {
		onTimeout = ActionDeny
	}

	for _, re := range denyRe {
		if re.MatchString(server) {
			return EvalMatch{
				Matched:        true,
				Action:         ActionDeny,
				Source:         SourceNetwork,
				ConfigFile:     file,
				RuleID:         "wt-mcp-denied-server",
				RuleName:       "Denied MCP server",
				EventType:      TypeMCPCalls,
				ToolName:       server + ":" + tool,
				Target:         server,
				Severity:       SeverityHigh,
				Category:       "mcp",
				Message:        fmt.Sprintf("MCP server %q is blocked by denied_servers.", server),
				MatchPreview:   SafeMatchPreview(server+":"+tool, 180),
				Pattern:        re.String(),
				TimeoutSeconds: timeout,
				OnTimeout:      onTimeout,
			}
		}
	}

	var best EvalMatch
	for _, cr := range rules {
		if cr.serverRe != nil && !cr.serverRe.MatchString(server) {
			continue
		}
		if cr.toolRe != nil && !cr.toolRe.MatchString(tool) {
			continue
		}
		if cr.argsRe != nil && !cr.argsRe.MatchString(argsJSON) {
			continue
		}
		if cr.responseRe != nil && !cr.responseRe.MatchString(responseJSON) {
			continue
		}
		if cr.rule.Action == ActionAllow {
			if !best.Matched {
				return EvalMatch{Action: ActionAllow, Source: SourceNetwork, ConfigFile: file, RuleID: cr.rule.ID}
			}
			continue
		}
		previewSrc := argsJSON
		evType := TypeMCPCalls
		if cr.responseRe != nil && responseJSON != "" {
			previewSrc = responseJSON
			evType = TypeMCPResults
		}
		cand := EvalMatch{
			Matched:        true,
			Action:         cr.rule.Action,
			Source:         SourceNetwork,
			ConfigFile:     file,
			RuleID:         cr.rule.ID,
			RuleName:       nonEmpty(cr.rule.Name, cr.rule.ID),
			EventType:      evType,
			ToolName:       server + ":" + tool,
			Target:         server,
			Severity:       nonEmpty(cr.rule.Severity, SeverityMedium),
			Category:       "mcp",
			Message:        nonEmpty(cr.rule.Message, cr.rule.Description),
			MatchPreview:   SafeMatchPreview(previewSrc, 180),
			Pattern:        nonEmpty(cr.rule.ArgsPattern, nonEmpty(cr.rule.ResponsePattern, cr.rule.ToolPattern)),
			TimeoutSeconds: timeout,
			OnTimeout:      onTimeout,
		}
		if actionRank(cand.Action) > actionRank(best.Action) {
			best = cand
		}
		if best.Action == ActionDeny {
			return best
		}
	}
	if best.Matched {
		return best
	}

	if len(allowRe) > 0 {
		allowed := false
		for _, re := range allowRe {
			if re.MatchString(server) {
				allowed = true
				break
			}
		}
		if !allowed {
			act := cfg.DefaultAction
			if act == ActionAllow || act == "" {
				act = ActionAsk
			}
			return EvalMatch{
				Matched:        true,
				Action:         act,
				Source:         SourceNetwork,
				ConfigFile:     file,
				RuleID:         "wt-mcp-unlisted-server",
				RuleName:       "Unlisted MCP server",
				EventType:      TypeMCPCalls,
				ToolName:       server + ":" + tool,
				Target:         server,
				Severity:       SeverityMedium,
				Category:       "mcp",
				Message:        fmt.Sprintf("MCP server %q is not in allowed_servers.", server),
				MatchPreview:   SafeMatchPreview(server+":"+tool, 180),
				TimeoutSeconds: timeout,
				OnTimeout:      onTimeout,
			}
		}
	}

	if cfg.DefaultAction == ActionAsk || cfg.DefaultAction == ActionDeny {
		return EvalMatch{
			Matched:        true,
			Action:         cfg.DefaultAction,
			Source:         SourceNetwork,
			ConfigFile:     file,
			RuleID:         "wt-mcp-default",
			RuleName:       "Default MCP tool gate",
			EventType:      TypeMCPCalls,
			ToolName:       server + ":" + tool,
			Target:         server,
			Severity:       SeverityMedium,
			Category:       "mcp",
			Message:        fmt.Sprintf("MCP call %s:%s requires review (default_action=%s).", server, tool, cfg.DefaultAction),
			MatchPreview:   SafeMatchPreview(argsJSON, 180),
			TimeoutSeconds: timeout,
			OnTimeout:      onTimeout,
		}
	}
	return EvalMatch{Action: ActionAllow}
}

// EvaluateDLP scans a request or response payload ("request" | "response") against dlp.yaml.
func (e *Engine) EvaluateDLP(direction, target, body string, isMCP bool) EvalMatch {
	e.mu.RLock()
	cfg := e.dlp
	file := e.dlpFile
	rules := e.dlpRules
	e.mu.RUnlock()

	if !cfg.Enabled || body == "" {
		return EvalMatch{Action: ActionAllow}
	}
	if isMCP && !cfg.ScanMCP {
		return EvalMatch{Action: ActionAllow}
	}
	if direction == "request" && !cfg.ScanRequests {
		return EvalMatch{Action: ActionAllow}
	}
	if direction == "response" && !cfg.ScanResponses {
		return EvalMatch{Action: ActionAllow}
	}

	payloads := []string{body}
	if cfg.PeekBase64 {
		payloads = append(payloads, DecodeBase64Snippets(body, 12)...)
	}

	var best EvalMatch
	evType := "network_" + direction
	if isMCP {
		if direction == "response" {
			evType = TypeMCPResults
		} else {
			evType = TypeMCPCalls
		}
	}

	// Custom regex rules.
	for _, cr := range rules {
		if cr.rule.Direction != "both" && cr.rule.Direction != direction {
			continue
		}
		for _, text := range payloads {
			if loc := cr.re.FindStringIndex(text); loc != nil {
				cand := EvalMatch{
					Matched:        true,
					Action:         cr.rule.Action,
					Source:         SourceNetwork,
					ConfigFile:     file,
					RuleID:         cr.rule.ID,
					RuleName:       nonEmpty(cr.rule.Name, cr.rule.ID),
					EventType:      evType,
					Target:         target,
					Severity:       nonEmpty(cr.rule.Severity, SeverityHigh),
					Category:       "secrets",
					Message:        nonEmpty(cr.rule.Message, cr.rule.Description),
					MatchPreview:   SafeMatchPreview(extractContextWindow(text, loc[0], loc[1], 40), 160),
					Pattern:        cr.rule.Pattern,
					TimeoutSeconds: DefaultAskTimeoutSeconds,
					OnTimeout:      ActionDeny,
				}
				if actionRank(cand.Action) > actionRank(best.Action) {
					best = cand
				}
				break
			}
		}
	}

	// Built-in 23step secret rules (reuses contract.RedactTracePII).
	if cfg.UseBuiltinSecretRules {
		for idx, text := range payloads {
			scrubbed, redacted, _ := contract.RedactTracePII(text, false)
			if redacted {
				note := "Built-in secret pattern detected in " + direction
				if idx > 0 {
					note += " (inside base64 payload)"
				}
				cand := EvalMatch{
					Matched:        true,
					Action:         nonEmpty(cfg.BuiltinSecretAction, ActionDeny),
					Source:         SourceNetwork,
					ConfigFile:     file,
					RuleID:         "wt-dlp-builtin-secret",
					RuleName:       "Credential or API key detected",
					EventType:      evType,
					Target:         target,
					Severity:       SeverityCritical,
					Category:       "secrets",
					Message:        note,
					MatchPreview:   SafeMatchPreview(scrubbed, 160),
					TimeoutSeconds: DefaultAskTimeoutSeconds,
					OnTimeout:      ActionDeny,
				}
				if direction == "response" && cfg.RedactResponses && idx == 0 {
					cand.RedactedBody = scrubbed
				}
				if actionRank(cand.Action) > actionRank(best.Action) {
					best = cand
				} else if direction == "response" && cfg.RedactResponses && idx == 0 && best.RedactedBody == "" {
					best.RedactedBody = scrubbed
				}
				break
			}
		}
	}

	// Shannon entropy check for unknown high-entropy secrets.
	if cfg.EntropyEnabled && actionRank(cfg.EntropyAction) > actionRank(best.Action) {
		if masked, ent, ok := FindHighEntropyToken(body, cfg.EntropyThreshold, cfg.EntropyMinLength); ok {
			best = EvalMatch{
				Matched:        true,
				Action:         cfg.EntropyAction,
				Source:         SourceNetwork,
				ConfigFile:     file,
				RuleID:         "wt-dlp-high-entropy",
				RuleName:       "High-entropy token detected",
				EventType:      evType,
				Target:         target,
				Severity:       SeverityMedium,
				Category:       "secrets",
				Message:        fmt.Sprintf("Token %s has Shannon entropy %.2f (>= %.2f).", masked, ent, cfg.EntropyThreshold),
				MatchPreview:   masked,
				TimeoutSeconds: DefaultAskTimeoutSeconds,
				OnTimeout:      ActionDeny,
			}
		}
	}

	if best.Matched {
		return best
	}
	return EvalMatch{Action: ActionAllow}
}

// AddSessionTaint manually records a taint tag for a session (used by proxy & daemon).
func (e *Engine) AddSessionTaint(sessionID, tag string) {
	if sessionID == "" || tag == "" {
		return
	}
	e.mu.RLock()
	ttlMin := e.taint.TTLMinutes
	e.mu.RUnlock()
	if ttlMin <= 0 {
		ttlMin = 60
	}
	e.addTaintTag(sessionID, tag, time.Now().UTC(), time.Duration(ttlMin)*time.Minute)
}

func (e *Engine) addTaintTag(sessionID, tag string, now time.Time, ttl time.Duration) {
	e.taintMu.Lock()
	defer e.taintMu.Unlock()
	st := e.sessionTaints[sessionID]
	if st == nil {
		st = &sessionTaintState{tags: make(map[string]time.Time)}
		e.sessionTaints[sessionID] = st
	}
	st.tags[tag] = now.Add(ttl)
	// Bound memory for long-running daemons.
	if len(e.sessionTaints) > 512 {
		for k, v := range e.sessionTaints {
			expired := true
			for _, exp := range v.tags {
				if exp.After(now) {
					expired = false
					break
				}
			}
			if expired {
				delete(e.sessionTaints, k)
			}
		}
	}
}

func (e *Engine) activeTaintTags(sessionID string, now time.Time) map[string]bool {
	e.taintMu.Lock()
	defer e.taintMu.Unlock()
	st := e.sessionTaints[sessionID]
	if st == nil {
		return nil
	}
	out := make(map[string]bool, len(st.tags))
	for tag, exp := range st.tags {
		if exp.After(now) {
			out[tag] = true
		} else {
			delete(st.tags, tag)
		}
	}
	return out
}

func (e *Engine) setPendingGate(sessionID string, m EvalMatch) {
	e.taintMu.Lock()
	defer e.taintMu.Unlock()
	e.pendingGates[sessionID] = m
}

func (e *Engine) consumePendingGate(sessionID string) (EvalMatch, bool) {
	e.taintMu.Lock()
	defer e.taintMu.Unlock()
	m, ok := e.pendingGates[sessionID]
	if ok {
		delete(e.pendingGates, sessionID)
	}
	return m, ok
}

func matchesAnyRe(list []*regexp.Regexp, s string) bool {
	for _, re := range list {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func matchesAnyType(set map[string]bool, expanded []string) bool {
	if set[TypeAll] {
		return true
	}
	for _, t := range expanded {
		if set[t] {
			return true
		}
	}
	return false
}

func hasAllTags(active map[string]bool, req []string) bool {
	if len(req) == 0 {
		return false
	}
	for _, r := range req {
		if !active[r] {
			return false
		}
	}
	return true
}

func sortedTags(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func isPreToolType(t string) bool {
	switch t {
	case TypeToolCalls, TypeShellCommands, TypeFileReads, TypeFileEdits, TypeMCPCalls:
		return true
	default:
		return false
	}
}

func isPostOnlyType(t string) bool {
	switch t {
	case TypeThoughts, TypeToolResults, TypeMCPResults:
		return true
	default:
		return false
	}
}

func extractContextWindow(s string, start, end, pad int) string {
	lo := start - pad
	if lo < 0 {
		lo = 0
	}
	hi := end + pad
	if hi > len(s) {
		hi = len(s)
	}
	return s[lo:hi]
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// EvaluateInventoryPosture computes how the currently compiled Watchtower bundle
// treats a discovered inventory item (MCP server, MCP tool, or built-in tool)
// without mutating any session taint state.
func (e *Engine) EvaluateInventoryPosture(kind, serverName, name, schemaHash string) InventoryPosture {
	e.mu.RLock()
	pol := e.policy
	pRules := e.policyRules
	mcpCfg := e.mcp
	mcpFile := e.mcpFile
	allowRe := e.mcpAllowRe
	denyRe := e.mcpDenyRe
	mcpRules := e.mcpRules
	e.mu.RUnlock()

	k := strings.ToLower(strings.TrimSpace(kind))
	srv := strings.TrimSpace(serverName)
	nm := strings.TrimSpace(name)
	pinned := strings.TrimSpace(schemaHash) != ""

	switch k {
	case InvMCPServer, InvMCPTool:
		if k == InvMCPServer && srv == "" {
			srv = nm
		}
		posture := InventoryPosture{
			Status:     PresetOff,
			ConfigFile: nonEmpty(mcpFile, NetworkFileMCP),
			Pinned:     k == InvMCPTool && pinned,
			Enforced:   mcpCfg.Enabled,
		}
		if !mcpCfg.Enabled {
			return posture
		}
		for _, re := range denyRe {
			if re.MatchString(srv) {
				posture.Status = ActionDeny
				posture.RuleID = "wt-mcp-denied-server"
				posture.RuleName = "Denied MCP server"
				return posture
			}
		}

		// Evaluate unconditional rules (without args/response patterns) matching this server/tool.
		var bestAction, bestID, bestName string
		for _, cr := range mcpRules {
			if cr.argsRe != nil || cr.responseRe != nil {
				continue
			}
			if cr.serverRe != nil && !cr.serverRe.MatchString(srv) {
				continue
			}
			if k == InvMCPServer {
				// Server-level rules only apply to server rows when tool_pattern is unset.
				if cr.toolRe != nil {
					continue
				}
			} else {
				if cr.toolRe != nil && !cr.toolRe.MatchString(nm) {
					continue
				}
			}
			if cr.rule.Action == ActionAllow {
				if bestAction == "" {
					posture.Status = "allowed"
					posture.RuleID = cr.rule.ID
					posture.RuleName = nonEmpty(cr.rule.Name, cr.rule.ID)
					return posture
				}
				continue
			}
			if actionRank(cr.rule.Action) > actionRank(bestAction) {
				bestAction = cr.rule.Action
				bestID = cr.rule.ID
				bestName = nonEmpty(cr.rule.Name, cr.rule.ID)
			}
		}
		if bestAction != "" {
			posture.Status = bestAction
			posture.RuleID = bestID
			posture.RuleName = bestName
			return posture
		}

		if len(allowRe) > 0 {
			for _, re := range allowRe {
				if re.MatchString(srv) {
					posture.Status = "allowed"
					posture.RuleID = "wt-mcp-allowed-server"
					posture.RuleName = "Allowed MCP server"
					return posture
				}
			}
			posture.Status = "unlisted"
			posture.RuleID = "wt-mcp-unlisted-server"
			defAct := mcpCfg.DefaultAction
			if defAct == "" || defAct == ActionAllow {
				defAct = ActionAsk
			}
			posture.RuleName = "Unlisted server (" + strings.ToUpper(defAct) + ")"
			return posture
		}

		switch mcpCfg.DefaultAction {
		case ActionDeny:
			posture.Status = ActionDeny
			posture.RuleID = "wt-mcp-default"
			posture.RuleName = "Default DENY"
		case ActionAsk:
			posture.Status = ActionAsk
			posture.RuleID = "wt-mcp-default"
			posture.RuleName = "Default ASK"
		default:
			posture.Status = "allowed"
			posture.RuleID = "wt-mcp-default"
			posture.RuleName = "Default allow"
		}
		return posture

	case InvTool:
		if pol.Mode == PresetOff {
			return InventoryPosture{Status: PresetOff, ConfigFile: "policy.yaml", Enforced: false}
		}
		var bestAction, bestID, bestName string
		for _, cr := range pRules {
			if cr.toolRe == nil || !cr.toolRe.MatchString(nm) {
				continue
			}
			if actionRank(cr.rule.Action) > actionRank(bestAction) {
				bestAction = cr.rule.Action
				bestID = cr.rule.ID
				bestName = nonEmpty(cr.rule.Name, cr.rule.ID)
			}
		}
		if bestAction != "" {
			return InventoryPosture{
				Status:     bestAction,
				RuleID:     bestID,
				RuleName:   bestName,
				ConfigFile: "policy.yaml",
				Enforced:   true,
			}
		}
		return InventoryPosture{Status: "allowed", ConfigFile: "policy.yaml", Enforced: true}

	default:
		return InventoryPosture{Status: PresetOff}
	}
}
