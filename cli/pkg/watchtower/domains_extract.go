package watchtower

import (
	"encoding/json"
	"net"
	"net/url"
	"regexp"
	"strings"
)

type extractedDomainTarget struct {
	method string
	host   string
	path   string
}

var (
	explicitURLRe = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'` + "`" + `<>()\[\]{},;\\]+`)
	jsNavCallRe   = regexp.MustCompile(`(?i)(?:\.(?:goto|navigate)|window\.open|location\.assign|location\.replace|\bfetch)\(\s*['"]([^'"\s]+)['"]`)
	jsLocHrefRe   = regexp.MustCompile(`(?i)location(?:\.href)?\s*=\s*['"]([^'"\s]+)['"]`)
	bareHostTokRe = regexp.MustCompile(`(?i)(?:^|[\s"'` + "`" + `(\[{=:,])((?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}(?::\d{1,5})?(?:/[^\s"'` + "`" + `<>()\[\]{},;]*)?|\d{1,3}(?:\.\d{1,3}){3}(?::\d{1,5})?(?:/[^\s"'` + "`" + `<>()\[\]{},;]*)?)`)
)

// nonNetworkToolNames are internal harness/UI/coordination tools that never perform
// outbound network requests directly even if their message/notes mention a URL.
var nonNetworkToolNames = map[string]bool{
	"send_message":          true,
	"ask_question":          true,
	"ask_user_in_23step":    true,
	"ask_user":              true,
	"askuser":               true,
	"ask_user_question":     true,
	"askuserquestion":       true,
	"ask_followup_question": true,
	"request_user_input":    true,
	"update_focus":          true,
	"update_steps":          true,
	"annotate_run":          true,
	"record_command":        true,
	"manage_task":           true,
	"manage_subagents":      true,
	"define_subagent":       true,
	"schedule":              true,
	"list_plugin_accounts":  true,
	"todowrite":             true,
	"todoread":              true,
	"grep_search":           true,
	"find_by_name":          true,
	"list_dir":              true,
	"glob":                  true,
	"grep":                  true,
	"ls":                    true,
	"search_marketplace":    true,
	"run_workflow":          true,
}

// urlArgKeys are JSON argument field names that explicitly carry a target URL or host.
var urlArgKeys = []string{
	"url", "Url", "URL",
	"uri", "Uri", "URI",
	"href", "endpoint",
	"target_url", "targetUrl",
	"page_url", "pageUrl",
	"domain", "host", "hostname",
}

// shellNetworkCmds are shell executables that initiate outbound HTTP/browser/socket connections.
var shellNetworkCmds = map[string]bool{
	"curl":                  true,
	"wget":                  true,
	"http":                  true,
	"https":                 true,
	"xh":                    true,
	"httpie":                true,
	"fetch":                 true,
	"lynx":                  true,
	"w3m":                   true,
	"links":                 true,
	"aria2c":                true,
	"axel":                  true,
	"open":                  true,
	"xdg-open":              true,
	"google-chrome":         true,
	"google-chrome-stable":  true,
	"chromium":              true,
	"chromium-browser":      true,
	"chrome":                true,
	"chrome-headless-shell": true,
	"firefox":               true,
	"safari":                true,
	"playwright":            true,
	"puppeteer":             true,
	"nc":                    true,
	"ncat":                  true,
	"netcat":                true,
	"socat":                 true,
	"telnet":                true,
	"ftp":                   true,
	"sftp":                  true,
	"scp":                   true,
	"rsync":                 true,
	"ssh":                   true,
	"dig":                   true,
	"nslookup":              true,
	"host":                  true,
	"ping":                  true,
	"ping6":                 true,
	"invoke-webrequest":     true,
	"invoke-restmethod":     true,
	"iwr":                   true,
	"irm":                   true,
}

// shellBareHostCmds are network/browser CLIs that frequently accept bare hostnames
// (e.g. `curl google.com` or `open google.com`) without an explicit `https://` scheme.
var shellBareHostCmds = map[string]bool{
	"curl":                  true,
	"wget":                  true,
	"http":                  true,
	"https":                 true,
	"xh":                    true,
	"open":                  true,
	"xdg-open":              true,
	"google-chrome":         true,
	"google-chrome-stable":  true,
	"chromium":              true,
	"chromium-browser":      true,
	"chrome":                true,
	"chrome-headless-shell": true,
	"nc":                    true,
	"ncat":                  true,
	"netcat":                true,
	"telnet":                true,
	"dig":                   true,
	"nslookup":              true,
	"host":                  true,
	"ping":                  true,
	"ping6":                 true,
}

// shellScriptNetworkCmds are runtimes/wrappers checked only when explicit URLs appear in the segment.
var shellScriptNetworkCmds = map[string]bool{
	"python":     true,
	"python3":    true,
	"node":       true,
	"deno":       true,
	"bun":        true,
	"ruby":       true,
	"perl":       true,
	"php":        true,
	"go":         true,
	"pwsh":       true,
	"powershell": true,
	"npx":        true,
	"uvx":        true,
}

var shellFlagTakesValue = map[string]bool{
	"-H": true, "--header": true,
	"-o": true, "--output": true,
	"-O": false,
	"-d": true, "--data": true, "--data-raw": true, "--data-binary": true, "--data-urlencode": true,
	"-u": true, "--user": true,
	"-A": true, "--user-agent": true,
	"-x": true, "--proxy": true,
	"-X": true, "--request": true,
	"-F": true, "--form": true,
	"-b": true, "--cookie": true,
	"-c": true, "--cookie-jar": true,
	"-e": true, "--referer": true,
	"-m": true, "--max-time": true,
	"--connect-timeout": true,
	"-w":                true, "--write-out": true,
	"--resolve": true,
	"--cacert":  true, "--cert": true, "--key": true,
	"-T": true, "--upload-file": true,
	"-D": true, "--dump-header": true,
	"-K": true, "--config": true,
	"-p": true, "--port": true,
}

var shellWrapperCmds = map[string]bool{
	"sudo":    true,
	"env":     true,
	"time":    true,
	"nohup":   true,
	"command": true,
	"exec":    true,
	"timeout": true,
}

// nonDomainFileExts filters out common source/config/asset file extensions when parsing
// bare hostnames (without an explicit scheme) so filenames are never misread as domains.
var nonDomainFileExts = map[string]bool{
	"py": true, "pyc": true, "pyo": true, "go": true, "js": true, "mjs": true, "cjs": true,
	"ts": true, "tsx": true, "jsx": true, "json": true, "jsonl": true, "yaml": true, "yml": true,
	"toml": true, "ini": true, "cfg": true, "conf": true, "md": true, "txt": true, "log": true,
	"csv": true, "tsv": true, "xml": true, "html": true, "htm": true, "css": true, "scss": true,
	"less": true, "png": true, "jpg": true, "jpeg": true, "gif": true, "svg": true, "webp": true,
	"ico": true, "pdf": true, "zip": true, "tar": true, "gz": true, "tgz": true, "bz2": true,
	"xz": true, "dmg": true, "pkg": true, "exe": true, "dll": true, "so": true, "dylib": true,
	"wasm": true, "db": true, "sqlite": true, "sql": true, "bak": true, "tmp": true, "lock": true,
	"sock": true, "pid": true, "env": true, "local": true, "example": true, "test": true,
	"spec": true, "map": true, "min": true, "class": true, "jar": true, "rs": true, "rb": true,
	"php": true, "java": true, "kt": true, "swift": true, "c": true, "h": true, "cpp": true,
	"hpp": true, "cc": true, "cs": true, "lua": true, "pl": true, "r": true, "m": true,
	"vue": true, "svelte": true, "astro": true, "proto": true, "pb": true, "pbtxt": true,
	"bat": true, "cmd": true, "ps1": true, "pem": true, "crt": true, "key": true, "pub": true,
}

// commonWebTLDs is used only when scanning free-text browser prompts for bare domains
// (without an explicit http(s):// scheme) so method chains like `page.goto` never match.
var commonWebTLDs = map[string]bool{
	"com": true, "org": true, "net": true, "io": true, "dev": true, "app": true, "ai": true,
	"co": true, "gov": true, "edu": true, "mil": true, "info": true, "biz": true, "me": true,
	"tv": true, "gg": true, "xyz": true, "site": true, "online": true, "tech": true,
	"cloud": true, "store": true, "shop": true, "news": true, "blog": true, "page": true,
	"link": true, "run": true, "uk": true, "de": true, "fr": true, "pl": true,
	"es": true, "it": true, "nl": true, "se": true, "no": true, "fi": true, "dk": true,
	"ch": true, "at": true, "be": true, "cz": true, "eu": true, "ca": true, "au": true,
	"nz": true, "jp": true, "kr": true, "cn": true, "in": true, "br": true, "mx": true,
	"sg": true, "hk": true, "tw": true, "il": true, "ie": true, "pt": true, "ro": true,
	"hu": true, "gr": true, "tr": true, "ua": true, "za": true, "ar": true, "cl": true,
	"internal": true, "arpa": true,
}

// extractOutboundDomainTargets extracts outbound (method, host, path) targets from
// pre-execution tool/shell/MCP events so Watchtower's domains.yaml policy is enforced
// even when traffic does not traverse the explicit HTTP_PROXY forward proxy (e.g.
// built-in Electron webviews, WebFetch, MCP browser tools, or direct curl/wget).
func extractOutboundDomainTargets(in EvalInput, evType string) []extractedDomainTarget {
	if !isPreToolType(evType) || evType == TypeFileReads || evType == TypeFileEdits {
		return nil
	}

	var out []extractedDomainTarget
	seen := make(map[string]bool)
	add := func(method, host, p string) {
		h := normalizeExtractedHost(host)
		if h == "" {
			return
		}
		m := strings.ToUpper(strings.TrimSpace(method))
		if m == "" {
			m = "GET"
		}
		if p == "" {
			p = "/"
		}
		key := m + "\x00" + h + "\x00" + p
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, extractedDomainTarget{method: m, host: h, path: p})
	}

	switch evType {
	case TypeShellCommands:
		extractShellDomainTargets(in.Text, add)
		return out
	case TypeMCPCalls:
		extractMCPDomainTargets(in, add)
		return out
	case TypeToolCalls:
		extractToolCallDomainTargets(in, add)
		return out
	default:
		return nil
	}
}

func extractToolCallDomainTargets(in EvalInput, add func(method, host, p string)) {
	toolLow := strings.ToLower(strings.TrimSpace(in.ToolName))
	toolLow = strings.TrimPrefix(toolLow, "default_api:")
	if nonNetworkToolNames[toolLow] {
		return
	}

	if host, p, ok := parseExplicitURL(in.Target); ok {
		add("GET", host, p)
	}

	argsMap := parseJSONObject(in.Text)

	// Built-in browser tools (e.g. Antigravity `webview_browser`): inspect `script` and
	// explicit URL fields, intentionally skipping `observation` so subsequent clicks on
	// an already-approved page do not re-trigger on past URLs mentioned in observations.
	if toolLow == "webview_browser" || strings.Contains(toolLow, "webview") {
		if argsMap != nil {
			for _, k := range urlArgKeys {
				if v, ok := argsMap[k].(string); ok && strings.TrimSpace(v) != "" {
					extractURLOrBareHost(v, "GET", true, add)
				}
			}
			if script, ok := argsMap["script"].(string); ok && strings.TrimSpace(script) != "" {
				extractExplicitURLs(script, "GET", add)
				extractJSNavigationHosts(script, add)
			}
			if urls, ok := argsMap["urls"].([]any); ok {
				for _, item := range urls {
					if s, ok := item.(string); ok {
						extractURLOrBareHost(s, "GET", true, add)
					}
				}
			}
			return
		}
		extractExplicitURLs(in.Text, "GET", add)
		extractJSNavigationHosts(in.Text, add)
		return
	}

	// Subagent delegation targeting a browser subagent (e.g. Antigravity `invoke_subagent`
	// with `TypeName: "browser"`): enforce domains.yaml before even spawning the browser tab.
	if isBrowserSubagentInvocation(toolLow, argsMap, in.Text) {
		promptText := ""
		if argsMap != nil {
			for _, pk := range []string{"Prompt", "prompt", "task", "Task", "instructions", "Instructions"} {
				if s, ok := argsMap[pk].(string); ok && strings.TrimSpace(s) != "" {
					promptText = s
					break
				}
			}
		}
		if promptText == "" {
			promptText = in.Text
		}
		extractExplicitURLs(promptText, "GET", add)
		extractBareDomainsFromProse(promptText, add)
		return
	}

	// Non-browser subagents (e.g. research/self): do not block merely for mentioning a URL
	// in delegation prose; their actual network/browser tool calls are gated directly.
	if toolLow == "invoke_subagent" || toolLow == "task" || toolLow == "agent" {
		return
	}

	// Any tool call with explicit URL arguments (`url`, `Url`, `uri`, `endpoint`, etc.).
	if argsMap != nil {
		method := "GET"
		if m, ok := argsMap["method"].(string); ok && strings.TrimSpace(m) != "" {
			method = strings.ToUpper(strings.TrimSpace(m))
		}
		for _, k := range urlArgKeys {
			if v, ok := argsMap[k].(string); ok && strings.TrimSpace(v) != "" {
				extractURLOrBareHost(v, method, true, add)
			}
		}
	}

	if isBrowserOrWebToolName(toolLow) {
		if in.Target != "" && !strings.EqualFold(strings.TrimSpace(in.Target), toolLow) {
			extractURLOrBareHost(in.Target, "GET", true, add)
		}
		if argsMap != nil {
			for k, v := range argsMap {
				kl := strings.ToLower(k)
				if kl == "observation" || kl == "reasoning" || kl == "thought" {
					continue
				}
				if s, ok := v.(string); ok {
					extractExplicitURLs(s, "GET", add)
				}
			}
		} else {
			extractExplicitURLs(in.Text, "GET", add)
		}
		if strings.Contains(toolLow, "browser") || strings.Contains(toolLow, "navigate") || strings.Contains(toolLow, "open_url") || strings.Contains(toolLow, "goto") {
			extractJSNavigationHosts(in.Text, add)
		}
	}
}

func extractMCPDomainTargets(in EvalInput, add func(method, host, p string)) {
	if host, p, ok := parseExplicitURL(in.Target); ok {
		add("GET", host, p)
	}
	isWebMCP := isBrowserOrWebToolName(strings.ToLower(in.Server)) ||
		isBrowserOrWebToolName(strings.ToLower(in.ToolName)) ||
		isBrowserOrWebToolName(strings.ToLower(in.Target))
	if !isWebMCP {
		return
	}
	argsMap := parseJSONObject(in.Text)
	method := "GET"
	if argsMap != nil {
		if m, ok := argsMap["method"].(string); ok && strings.TrimSpace(m) != "" {
			method = strings.ToUpper(strings.TrimSpace(m))
		}
		for _, k := range urlArgKeys {
			if v, ok := argsMap[k].(string); ok && strings.TrimSpace(v) != "" {
				extractURLOrBareHost(v, method, true, add)
			}
		}
	}
	extractExplicitURLs(in.Text, method, add)
	extractJSNavigationHosts(in.Text, add)
}

func isBrowserSubagentInvocation(toolLow string, argsMap map[string]any, rawText string) bool {
	if toolLow != "invoke_subagent" && toolLow != "task" && toolLow != "agent" {
		return false
	}
	if argsMap != nil {
		for _, k := range []string{"TypeName", "type_name", "typeName", "subagent_type", "subagentType", "agent_type", "agentType"} {
			if v, ok := argsMap[k].(string); ok && strings.Contains(strings.ToLower(v), "browser") {
				return true
			}
		}
		return false
	}
	low := strings.ToLower(rawText)
	return strings.Contains(low, `"typename":"browser"`) || strings.Contains(low, `"typename": "browser"`) ||
		strings.Contains(low, `"subagent_type":"browser"`) || strings.Contains(low, `"subagent_type": "browser"`)
}

func isBrowserOrWebToolName(nameLow string) bool {
	if nameLow == "" {
		return false
	}
	for _, tok := range []string{
		"browser", "webview", "webfetch", "web_fetch", "read_url", "open_url",
		"fetch_url", "http_request", "navigate", "new_page", "goto",
		"playwright", "puppeteer", "chrome", "devtools", "firecrawl", "scrape",
	} {
		if strings.Contains(nameLow, tok) {
			return true
		}
	}
	return nameLow == "fetch" || nameLow == "open" || nameLow == "curl"
}

func extractShellDomainTargets(cmd string, add func(method, host, p string)) {
	for _, seg := range splitShellSegments(cmd) {
		tokens := tokenizeShellSegment(seg)
		if len(tokens) == 0 {
			continue
		}
		cmdName, idx := leadingShellCommand(tokens)
		if cmdName == "" {
			continue
		}
		method := inferShellHTTPMethod(tokens[idx:])

		if cmdName == "git" {
			if idx+1 < len(tokens) {
				sub := strings.ToLower(tokens[idx+1])
				if sub == "clone" || sub == "fetch" || sub == "pull" || sub == "push" || sub == "ls-remote" {
					extractExplicitURLs(seg, method, add)
				}
			}
			continue
		}

		if shellNetworkCmds[cmdName] {
			extractExplicitURLs(seg, method, add)
			if shellBareHostCmds[cmdName] {
				extractBareHostArgsFromShellTokens(tokens[idx+1:], method, add)
			}
			continue
		}

		if shellScriptNetworkCmds[cmdName] {
			extractExplicitURLs(seg, method, add)
			continue
		}
	}
}

func splitShellSegments(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && quote != '\'' {
			cur.WriteByte(c)
			escaped = true
			continue
		}
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			cur.WriteByte(c)
			continue
		}
		if c == '\n' || c == ';' || c == '|' || (c == '&' && i+1 < len(s) && s[i+1] == '&') {
			if seg := strings.TrimSpace(cur.String()); seg != "" {
				out = append(out, seg)
			}
			cur.Reset()
			if (c == '&' || c == '|') && i+1 < len(s) && s[i+1] == c {
				i++
			}
			continue
		}
		cur.WriteByte(c)
	}
	if seg := strings.TrimSpace(cur.String()); seg != "" {
		out = append(out, seg)
	}
	return out
}

func tokenizeShellSegment(seg string) []string {
	var tokens []string
	var cur strings.Builder
	var quote byte
	escaped := false
	inTok := false
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			inTok = true
			continue
		}
		if c == '\\' && quote != '\'' {
			escaped = true
			inTok = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			inTok = true
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if inTok {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inTok = false
			}
			continue
		}
		cur.WriteByte(c)
		inTok = true
	}
	if inTok {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func leadingShellCommand(tokens []string) (string, int) {
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		// Skip leading VAR=val assignments.
		if eq := strings.IndexByte(tok, '='); eq > 0 && isShellIdent(tok[:eq]) {
			i++
			continue
		}
		base := strings.ToLower(pathBase(tok))
		if shellWrapperCmds[base] {
			i++
			// Skip wrapper flags (and duration arg for `timeout`).
			for i < len(tokens) && strings.HasPrefix(tokens[i], "-") {
				i++
			}
			if base == "timeout" && i < len(tokens) {
				i++
			}
			continue
		}
		return base, i
	}
	return "", -1
}

func isShellIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9' && i > 0) || c == '_') {
			return false
		}
	}
	return true
}

func pathBase(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if idx := strings.LastIndexByte(p, '/'); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func inferShellHTTPMethod(tokens []string) string {
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if (t == "-X" || t == "--request") && i+1 < len(tokens) {
			return strings.ToUpper(strings.TrimSpace(tokens[i+1]))
		}
		if strings.HasPrefix(t, "--request=") {
			return strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(t, "--request=")))
		}
		if t == "-d" || t == "--data" || t == "--data-raw" || t == "--data-binary" || t == "-F" || t == "--form" {
			return "POST"
		}
	}
	return "GET"
}

func extractBareHostArgsFromShellTokens(args []string, method string, add func(method, host, p string)) {
	skipNext := false
	for _, tok := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if !strings.Contains(tok, "=") && shellFlagTakesValue[tok] {
				skipNext = true
			}
			continue
		}
		if strings.Contains(tok, "://") {
			if host, p, ok := parseExplicitURL(tok); ok {
				add(method, host, p)
			}
			continue
		}
		// Skip filesystem paths or email addresses.
		if strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, ".") || strings.HasPrefix(tok, "~") || strings.Contains(tok, "@") {
			continue
		}
		extractURLOrBareHost(tok, method, false, add)
	}
}

func parseJSONObject(raw string) map[string]any {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

func extractExplicitURLs(text, method string, add func(method, host, p string)) {
	for _, raw := range explicitURLRe.FindAllString(text, -1) {
		if host, p, ok := parseExplicitURL(raw); ok {
			add(method, host, p)
		}
	}
}

func extractJSNavigationHosts(script string, add func(method, host, p string)) {
	for _, re := range []*regexp.Regexp{jsNavCallRe, jsLocHrefRe} {
		for _, m := range re.FindAllStringSubmatch(script, -1) {
			if len(m) >= 2 {
				extractURLOrBareHost(m[1], "GET", true, add)
			}
		}
	}
}

func extractURLOrBareHost(raw, method string, allowLoopbackWord bool, add func(method, host, p string)) {
	s := strings.TrimSpace(strings.Trim(raw, `"'`+"`"+`()[]{}<>,;`))
	if s == "" {
		return
	}
	if strings.Contains(s, "://") {
		if host, p, ok := parseExplicitURL(s); ok {
			add(method, host, p)
		}
		return
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") || strings.Contains(s, "@") {
		return
	}
	if host, p, ok := parseBareHostAndPath(s, false, allowLoopbackWord); ok {
		add(method, host, p)
	}
}

func extractBareDomainsFromProse(text string, add func(method, host, p string)) {
	for _, m := range bareHostTokRe.FindAllStringSubmatchIndex(text, -1) {
		if len(m) < 4 {
			continue
		}
		start, end := m[2], m[3]
		if start > 0 {
			prev := text[start-1]
			if prev == '@' || prev == '/' || prev == '.' || prev == '~' || prev == '\\' {
				continue
			}
		}
		cand := strings.TrimRight(text[start:end], ".,;:!?)")
		if host, p, ok := parseBareHostAndPath(cand, true, false); ok {
			add("GET", host, p)
		}
	}
}

func parseExplicitURL(raw string) (host, urlPath string, ok bool) {
	s := strings.TrimSpace(strings.TrimRight(raw, `"'`+"`"+`.,;:!?)]}>`))
	if !strings.Contains(s, "://") {
		return "", "", false
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "ws" && scheme != "wss" {
		return "", "", false
	}
	h := normalizeExtractedHost(u.Hostname())
	if h == "" {
		return "", "", false
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	return h, p, true
}

func parseBareHostAndPath(cand string, requireCommonTLD bool, allowLocalhost bool) (host, urlPath string, ok bool) {
	s := strings.TrimSpace(cand)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return "", "", false
	}
	hostPort := s
	urlPath = "/"
	if slash := strings.IndexByte(s, '/'); slash >= 0 {
		hostPort = s[:slash]
		urlPath = s[slash:]
	}
	h := hostPort
	if parsedHost, _, err := net.SplitHostPort(hostPort); err == nil {
		h = parsedHost
	}
	h = normalizeExtractedHost(h)
	if h == "" {
		return "", "", false
	}
	if h == "localhost" {
		if allowLocalhost {
			return h, urlPath, true
		}
		return "", "", false
	}
	if ip := net.ParseIP(h); ip != nil {
		return h, urlPath, true
	}
	dot := strings.LastIndexByte(h, '.')
	if dot <= 0 || dot >= len(h)-1 {
		return "", "", false
	}
	tld := h[dot+1:]
	if len(tld) < 2 {
		return "", "", false
	}
	for i := 0; i < len(tld); i++ {
		if tld[i] < 'a' || tld[i] > 'z' {
			return "", "", false
		}
	}
	if requireCommonTLD {
		if !commonWebTLDs[tld] {
			return "", "", false
		}
	} else if nonDomainFileExts[tld] {
		return "", "", false
	}
	return h, urlPath, true
}

func normalizeExtractedHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > 253 {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.String()
	}
	if h == "localhost" {
		return h
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return ""
			}
		}
	}
	return h
}
