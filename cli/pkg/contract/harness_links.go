package contract

import (
	"net/url"
	"strings"
)

var allowedHarnessSchemes = map[string]bool{
	"cursor":          true,
	"codex":           true,
	"claude":          true,
	"claude-cli":      true,
	"antigravity":     true,
	"antigravity-ide": true,
	"vscode":          true,
	"vscode-insiders": true,
	"vscodium":        true,
	"windsurf":        true,
	"zed":             true,
	"grokbot":         true,
}

const (
	// MaxHarnessURLBytes caps standard harness deep links.
	MaxHarnessURLBytes = 2048
	// MaxPromptHarnessURLBytes caps prompt-bearing deep links (claude://code/new and claude-cli://open).
	MaxPromptHarnessURLBytes = 8192
	// MaxClaudeDesktopLaunchURLBytes caps encoded claude://code/new?q=... URLs before falling back to clipboard copy.
	MaxClaudeDesktopLaunchURLBytes = 6000
)

func isPromptHarnessDeepLink(scheme string, u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Host))
	path := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Path)), "/")
	if scheme == "claude" && host == "code" && path == "/new" {
		return true
	}
	if scheme == "claude-cli" && host == "open" && path == "" {
		return true
	}
	return false
}

// BuildClaudeDesktopLaunchURL constructs a Claude Desktop Code-tab deep link with an
// optional URL-encoded prompt (?q=...). Claude Desktop pre-fills the prompt and never
// auto-submits it. When the encoded URL exceeds MaxClaudeDesktopLaunchURLBytes, it
// returns ("claude://code/new", true) so callers can copy the prompt to the clipboard.
func BuildClaudeDesktopLaunchURL(prompt string) (deepLink string, tooLong bool) {
	p := strings.ReplaceAll(prompt, "\x00", "")
	p = strings.ReplaceAll(p, "\r\n", "\n")
	p = strings.ReplaceAll(p, "\r", "\n")
	p = strings.TrimSpace(p)
	if p == "" {
		return "claude://code/new", false
	}
	encoded := strings.ReplaceAll(url.QueryEscape(p), "+", "%20")
	full := "claude://code/new?q=" + encoded
	if len(full) > MaxClaudeDesktopLaunchURLBytes {
		return "claude://code/new", true
	}
	return full, false
}

// IsAllowedHarnessURL validates that raw is a vetted harness custom URI scheme
// or allowed cloud harness URL (cursor.com/agents/* or claude.ai/code/*) with
// no control characters. Returns the trimmed valid URL or "" if rejected.
func IsAllowedHarnessURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > MaxPromptHarnessURLBytes {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if len(s) > MaxHarnessURLBytes && !isPromptHarnessDeepLink(scheme, u) {
		return ""
	}
	if allowedHarnessSchemes[scheme] {
		return s
	}
	if scheme == "https" {
		host := strings.ToLower(u.Hostname())
		if host == "cursor.com" && strings.HasPrefix(u.Path, "/agents/") {
			return u.String()
		}
		if host == "claude.ai" && strings.HasPrefix(u.Path, "/code/") {
			return u.String()
		}
	}
	return ""
}

// LiveHarnessLink describes a safe, harness-native deep link (and optional CLI
// resume command) for jumping from a live widget directly into the user's
// coding harness.
type LiveHarnessLink struct {
	ID     string // canonical harness id: cursor, codex, claude, antigravity, gemini-cli, grokbot, cline, vscode, vscode-insiders, vscodium, windsurf, zed, opencode
	Label  string // short human-facing name shown in buttons (e.g. "Cursor", "Codex", "Claude Code")
	URL    string // native URI scheme link (e.g. cursor://file/..., codex://threads/...)
	WebURL string // optional https:// cloud harness URL (e.g. https://cursor.com/agents/bc-...)
	CLI    string // optional safe CLI resume command for terminal harnesses or desktop fallback
	Scope  string // "cloud" (works from any machine/teammate) or "local" (owner's machine only)
}

// NormalizeHostname canonicalizes a machine hostname for same-machine comparisons
// across macOS (.local mDNS suffixes), Linux, and Windows.
func NormalizeHostname(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 255 {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	s = strings.ToLower(s)
	s = strings.TrimRight(s, ".")
	s = strings.TrimSuffix(s, ".local")
	return strings.TrimSpace(s)
}

// ResolveLiveHarnessLink maps run metadata to a validated native deep link,
// cloud URL, and/or CLI resume command. Local-only links are omitted when isMine
// is false so teammates never receive private local paths or URI schemes.
func ResolveLiveHarnessLink(rawHarness, sessionID, conversationID, workspace string, isMine bool) LiveHarnessLink {
	h := strings.ToLower(strings.TrimSpace(rawHarness))
	sid := strings.TrimSpace(sessionID)
	sidLow := strings.ToLower(sid)
	convID := extractHarnessConversationID(conversationID, sid)
	ws := CleanLocalWorkspacePath(workspace)
	wsLow := strings.ToLower(ws)

	// 1. Cursor (Cloud Background Agents + Local IDE)
	if strings.Contains(h, "cursor") || strings.HasPrefix(sidLow, "cursor-agent-") {
		if strings.HasPrefix(convID, "bc-") && isSafeHarnessID(convID) {
			return LiveHarnessLink{
				ID:     "cursor",
				Label:  "Cursor",
				URL:    "cursor://anysphere.cursor-deeplink/background-agent?bcId=" + url.QueryEscape(convID),
				WebURL: "https://cursor.com/agents/" + url.PathEscape(convID),
				Scope:  "cloud",
			}
		}
		if !isMine {
			return LiveHarnessLink{}
		}
		target := "cursor://"
		if enc := encodeFileURIPath(ws); enc != "" {
			target = "cursor://file" + enc
		}
		return LiveHarnessLink{
			ID:    "cursor",
			Label: "Cursor",
			URL:   target,
			Scope: "local",
		}
	}

	// 2. OpenAI Codex (Desktop threads deep link + CLI resume fallback)
	if strings.Contains(h, "codex") || strings.HasPrefix(sidLow, "codex-agent-") {
		if !isMine {
			return LiveHarnessLink{}
		}
		out := LiveHarnessLink{
			ID:    "codex",
			Label: "Codex",
			URL:   "codex://",
			Scope: "local",
		}
		if isSafeHarnessID(convID) {
			out.URL = "codex://threads/" + url.PathEscape(convID)
			out.CLI = formatWorkspaceCLICommand(ws, "codex resume "+convID)
		} else if ws != "" {
			out.URL = "codex://threads/new?path=" + url.QueryEscape(ws)
			out.CLI = formatWorkspaceCLICommand(ws, "codex")
		}
		return out
	}

	// 3. Claude Code / Claude Desktop (Cloud sessions + local Desktop / CLI resume)
	if strings.Contains(h, "claude") || strings.HasPrefix(sidLow, "claude-agent-") {
		label := "Claude Code"
		if h == "claude-desktop" {
			label = "Claude"
		}
		if (strings.HasPrefix(convID, "session_") || strings.HasPrefix(convID, "cse_")) && isSafeHarnessID(convID) {
			return LiveHarnessLink{
				ID:     "claude",
				Label:  label,
				URL:    "claude://claude.ai/code/" + url.PathEscape(convID),
				WebURL: "https://claude.ai/code/" + url.PathEscape(convID),
				Scope:  "cloud",
			}
		}
		if !isMine {
			return LiveHarnessLink{}
		}
		out := LiveHarnessLink{
			ID:    "claude",
			Label: label,
			URL:   "claude://",
			Scope: "local",
		}
		if isSafeHarnessID(convID) {
			out.CLI = formatWorkspaceCLICommand(ws, "claude --resume "+convID)
		} else if ws != "" {
			out.CLI = formatWorkspaceCLICommand(ws, "claude")
		}
		return out
	}

	// 4. Grok Bot
	if strings.Contains(h, "grok") || strings.HasPrefix(sidLow, "grok-agent-") || strings.HasPrefix(sidLow, "grok-cloud-") {
		if !isMine {
			return LiveHarnessLink{}
		}
		return LiveHarnessLink{
			ID:    "grokbot",
			Label: "Grok Bot",
			URL:   "grokbot://",
			Scope: "local",
		}
	}

	// 5. Gemini CLI (explicitly identified)
	if strings.Contains(h, "gemini-cli") || strings.Contains(h, "geminicli") {
		if !isMine {
			return LiveHarnessLink{}
		}
		cli := "gemini"
		if isSafeHarnessID(convID) {
			cli = "gemini --resume " + convID
		}
		return LiveHarnessLink{
			ID:    "gemini-cli",
			Label: "Gemini CLI",
			CLI:   formatWorkspaceCLICommand(ws, cli),
			Scope: "local",
		}
	}

	// 6. Antigravity (App, IDE, CLI) and generic Gemini-agent sessions.
	// Note: Antigravity App (~/.gemini/antigravity), Antigravity IDE (~/.gemini/antigravity-ide),
	// and Antigravity CLI (~/.gemini/antigravity-cli) each maintain isolated conversation stores.
	// `agy --conversation <id>` only reads ~/.gemini/antigravity-cli and fails with
	// `not_found: trajectory not found` for App/IDE IDs, so CLI resume commands are only emitted
	// when the session is explicitly identified as Antigravity CLI (or refined locally via brain/db).
	if strings.Contains(h, "antigravity") || h == "agy" || h == "agy-cli" || h == "gemini" || strings.HasPrefix(sidLow, "gemini-agent-") {
		if !isMine {
			return LiveHarnessLink{}
		}
		explicitCLI := strings.Contains(h, "antigravity-cli") || h == "agy-cli" || h == "agy"
		explicitIDE := strings.Contains(h, "antigravity-ide")
		explicitApp := strings.Contains(h, "antigravity-app")
		isCLI := explicitCLI || (!explicitIDE && !explicitApp && strings.Contains(wsLow, "/.gemini/antigravity-cli/"))
		if isCLI {
			cli := "agy"
			if isSafeHarnessID(convID) {
				cli = "agy --conversation " + convID
			}
			return LiveHarnessLink{
				ID:    "antigravity",
				Label: "Antigravity CLI",
				CLI:   formatWorkspaceCLICommand(ws, cli),
				Scope: "local",
			}
		}
		isIDE := explicitIDE || (!explicitApp && strings.Contains(wsLow, "/.gemini/antigravity-ide/"))
		out := LiveHarnessLink{
			ID:    "antigravity",
			Label: "Antigravity",
			URL:   antigravityAppConversationURL(convID),
			Scope: "local",
		}
		if isIDE {
			out.Label = "Antigravity IDE"
			out.URL = antigravityIDEConversationURL(convID, ws)
		}
		return out
	}

	// 7. GitHub Copilot CLI (CLI resume command)
	if strings.Contains(h, "copilot") || strings.HasPrefix(sidLow, "copilot-agent-") {
		if !isMine {
			return LiveHarnessLink{}
		}
		cli := "copilot"
		if isSafeHarnessID(convID) {
			cli = "copilot --resume " + convID
		}
		return LiveHarnessLink{
			ID:    "copilot",
			Label: "GitHub Copilot CLI",
			CLI:   formatWorkspaceCLICommand(ws, cli),
			Scope: "local",
		}
	}

	// 8. Cline / OpenRouter VS Code extension
	if strings.Contains(h, "cline") || strings.Contains(h, "openrouter") || strings.HasPrefix(sidLow, "openrouter-agent-") {
		if !isMine {
			return LiveHarnessLink{}
		}
		target := "vscode://saoudrizwan.claude-dev"
		if enc := encodeFileURIPath(ws); enc != "" {
			target = "vscode://file" + enc
		}
		return LiveHarnessLink{
			ID:    "cline",
			Label: "Cline",
			URL:   target,
			Scope: "local",
		}
	}

	// 8. VS Code Insiders / VS Code / VSCodium / Windsurf / Zed
	if strings.Contains(h, "vscode-insiders") || strings.Contains(h, "code-insiders") {
		if !isMine {
			return LiveHarnessLink{}
		}
		target := "vscode-insiders://"
		if enc := encodeFileURIPath(ws); enc != "" {
			target = "vscode-insiders://file" + enc
		}
		return LiveHarnessLink{ID: "vscode-insiders", Label: "VS Code Insiders", URL: target, Scope: "local"}
	}
	if strings.Contains(h, "vscodium") || h == "codium" {
		if !isMine {
			return LiveHarnessLink{}
		}
		target := "vscodium://"
		if enc := encodeFileURIPath(ws); enc != "" {
			target = "vscodium://file" + enc
		}
		return LiveHarnessLink{ID: "vscodium", Label: "VSCodium", URL: target, Scope: "local"}
	}
	if strings.Contains(h, "vscode") || h == "vs-code" || h == "code" {
		if !isMine {
			return LiveHarnessLink{}
		}
		target := "vscode://"
		if enc := encodeFileURIPath(ws); enc != "" {
			target = "vscode://file" + enc
		}
		return LiveHarnessLink{ID: "vscode", Label: "VS Code", URL: target, Scope: "local"}
	}
	if strings.Contains(h, "windsurf") {
		if !isMine {
			return LiveHarnessLink{}
		}
		target := "windsurf://"
		if enc := encodeFileURIPath(ws); enc != "" {
			target = "windsurf://file" + enc
		}
		return LiveHarnessLink{ID: "windsurf", Label: "Windsurf", URL: target, Scope: "local"}
	}
	if h == "zed" || strings.HasPrefix(h, "zed-") || strings.HasPrefix(h, "zed ") {
		if !isMine {
			return LiveHarnessLink{}
		}
		target := "zed://"
		if enc := encodeFileURIPath(ws); enc != "" {
			target = "zed://file" + enc
		}
		return LiveHarnessLink{ID: "zed", Label: "Zed", URL: target, Scope: "local"}
	}

	// 9. OpenCode CLI
	if strings.Contains(h, "opencode") {
		if !isMine {
			return LiveHarnessLink{}
		}
		return LiveHarnessLink{
			ID:    "opencode",
			Label: "OpenCode",
			CLI:   formatWorkspaceCLICommand(ws, "opencode"),
			Scope: "local",
		}
	}

	return LiveHarnessLink{}
}

// ExtractHarnessConversationID returns the canonical conversation ID from
// either an explicit conversationID or a known harness-prefixed sessionID.
func ExtractHarnessConversationID(conversationID, sessionID string) string {
	return extractHarnessConversationID(conversationID, sessionID)
}

func antigravityIDEConversationURL(convID, ws string) string {
	if isSafeHarnessID(convID) {
		return "antigravity-ide://google.google-antigravity/open-conversation?cascadeId=" +
			url.QueryEscape(convID) +
			"&path=" +
			url.QueryEscape("/c/"+convID)
	}
	if enc := encodeFileURIPath(ws); enc != "" {
		return "antigravity-ide://file" + enc
	}
	return "antigravity-ide://"
}

func antigravityAppConversationURL(convID string) string {
	if isSafeHarnessID(convID) {
		return "antigravity://c/" + url.PathEscape(convID)
	}
	return "antigravity://"
}

func extractHarnessConversationID(conversationID, sessionID string) string {
	cid := strings.TrimSpace(conversationID)
	if cid != "" {
		return cid
	}
	sid := strings.TrimSpace(sessionID)
	low := strings.ToLower(sid)
	for _, pfx := range []string{
		"cursor-agent-",
		"codex-agent-",
		"claude-agent-",
		"gemini-agent-",
		"openrouter-agent-",
		"grok-agent-",
		"grok-cloud-",
	} {
		if strings.HasPrefix(low, pfx) && len(sid) > len(pfx) {
			return strings.TrimSpace(sid[len(pfx):])
		}
	}
	return ""
}

func isSafeHarnessID(id string) bool {
	if len(id) < 3 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// CleanLocalWorkspacePath validates and normalizes a local POSIX or Windows
// workspace path (also unwrapping file:// URIs) while rejecting control chars
// and UNC/network paths.
func CleanLocalWorkspacePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 400 {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil && u.Path != "" {
			s = u.Path
		} else {
			return ""
		}
	}
	// Accept POSIX absolute paths (/Users/...) or Windows drive paths (C:\... or C:/...).
	if strings.HasPrefix(s, "/") {
		if strings.HasPrefix(s, "//") {
			return ""
		}
		if len(s) > 1 {
			s = strings.TrimRight(s, "/")
		}
		return s
	}
	if len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		norm := strings.ReplaceAll(s, "\\", "/")
		if len(norm) > 3 {
			norm = strings.TrimRight(norm, "/")
		}
		return norm
	}
	return ""
}

func encodeFileURIPath(ws string) string {
	if ws == "" {
		return ""
	}
	if strings.HasPrefix(ws, "/") {
		parts := strings.Split(ws[1:], "/")
		for i, seg := range parts {
			parts[i] = url.PathEscape(seg)
		}
		return "/" + strings.Join(parts, "/")
	}
	// Windows drive path (e.g. C:/Users/me/repo -> /C:/Users/me/repo)
	if len(ws) >= 3 && ws[1] == ':' && ws[2] == '/' {
		drive := ws[:2]
		rest := strings.TrimPrefix(ws[2:], "/")
		if rest == "" {
			return "/" + drive + "/"
		}
		parts := strings.Split(rest, "/")
		for i, seg := range parts {
			parts[i] = url.PathEscape(seg)
		}
		return "/" + drive + "/" + strings.Join(parts, "/")
	}
	return ""
}

func formatWorkspaceCLICommand(ws, cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return ""
	}
	if ws == "" {
		return cmd
	}
	return "cd " + posixSingleQuote(ws) + " && " + cmd
}

func posixSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
