package contract

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxCommandBytes is the stored cap for one shell command. Longer input is
// truncated after redaction and flagged.
const MaxCommandBytes = 8 << 10

// MaxPromptBytes is the stored cap for the user prompt that started a run.
const MaxPromptBytes = 16 << 10

const redactedMark = "[redacted]"

// secretName matches the end of a field, flag, or variable name that holds a
// credential. Plain "key" and plurals such as "max_tokens" are left out on purpose.
const secretName = `(?:(?:api|access|private|secret|signing|encryption|account|auth)[_-]?key|secret|password|passwd|passphrase|token|credential)`

// tokStart is the left edge of a token. Payloads are often JSON text, where a
// token can follow a literal \n and so has no word boundary before it.
const tokStart = `(^|[^A-Za-z0-9_]|\\[nrtbf])`

var (
	reJWT    = regexp.MustCompile(tokStart + `eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	reTok    = regexp.MustCompile(tokStart + `(?:(?:st|sk|up|ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_\-]{8,}|(?:sk|rk|pk)_(?:live|test)_[A-Za-z0-9]{8,})`)
	reVendor = regexp.MustCompile(tokStart + `(?:` + strings.Join([]string{
		`crsr_[A-Za-z0-9_-]{16,}`,                                 // Cursor
		`sk-(?:ant|proj|or|svcacct|admin)-[A-Za-z0-9_-]{16,}`,     // Anthropic, OpenAI, OpenRouter
		`sk-[A-Za-z0-9]{32,}`,                                     // OpenAI legacy
		`xai-[A-Za-z0-9]{32,}`,                                    // xAI
		`gsk_[A-Za-z0-9]{32,}`,                                    // Groq
		`gl(?:pat|dt|ptt|rt)-[A-Za-z0-9_-]{16,}`,                  // GitLab
		`xox[abeprs]-[A-Za-z0-9-]{10,}`, `xapp-[A-Za-z0-9-]{16,}`, // Slack
		`npm_[A-Za-z0-9]{30,}`, `pypi-[A-Za-z0-9_-]{32,}`, // registries
		`hf_[A-Za-z0-9]{30,}`,                                   // Hugging Face
		`do[opr]_v1_[a-f0-9]{32,}`,                              // DigitalOcean
		`shp(?:at|ca|pa|ss)_[A-Fa-f0-9]{32}`,                    // Shopify
		`SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`,            // SendGrid
		`whsec_[A-Za-z0-9+/=]{16,}`,                             // webhook signing
		`GOCSPX-[A-Za-z0-9_-]{20,}`, `ya29\.[A-Za-z0-9_-]{20,}`, // Google OAuth
	}, "|") + `)`)
	reAWS    = regexp.MustCompile(tokStart + `(?:AKIA|ASIA)[0-9A-Z]{16}`)
	reGCP    = regexp.MustCompile(tokStart + `AIza[0-9A-Za-z\-_]{20,}`)
	reBearer = regexp.MustCompile(`(?i)\bbearer\s+[^\s"'\\]+`)
	reAuthz  = regexp.MustCompile(`(?i)(authorization\\*["']?\s*:\s*\\*["']?)(?:(?:bearer|basic|token|digest)\s+)?[^\s"'\\]+`)
	reHeader = regexp.MustCompile(`(?i)((?:x-api-key|x-auth-token|x-goog-api-key|private-token)\\*["']?\s*:\s*\\*["']?)[^\s"'\\]+`)
	reCookie = regexp.MustCompile(`(?i)((?:set-)?cookie\\*["']?\s*:\s*\\*["']?)[^\s=;"'\\]+=[^\r\n"'\\]+`)

	// --api-key VALUE, --token=VALUE, and the argv form ["--api-key", "VALUE"].
	// A value starting with $, <, [ or { is a reference or placeholder.
	reFlag = regexp.MustCompile(`(?i)(--(?:[a-z0-9]+-){0,4}` + secretName + `(?:\s*=\s*|\s+|\\*["']\s*,\s*))(?:(\\*)"[^"\\]+\\*"|(\\*)'[^'\\]+\\*'|[^\s"'\\$<\[{-][^\s"'\\]*)`)

	// "api_key": "VALUE", apiKey: 'VALUE', and the same inside escaped JSON.
	reFieldD = regexp.MustCompile(`(?i)(` + secretName + `\\*["']?\s*:\s*\\*")(?:[^"\\\r\n]|\\[^"\\])+`)
	reFieldS = regexp.MustCompile(`(?i)(` + secretName + `\\*["']?\s*:\s*\\*')(?:[^'\\\r\n]|\\[^'\\])+`)
	// password: VALUE at the start of a line. The value must contain a digit so
	// prose and type declarations such as "token: string" are kept.
	reYAML = regexp.MustCompile(`(?im)(^[ \t]*(?:- )?[a-z0-9_.-]{0,40}` + secretName + `:[ \t]+)[^\s"',;\[]*[0-9][^\s"',;]*`)

	rePassEq = regexp.MustCompile(`(?i)((?:--password|password)\s*=\s*)\S+`)
	rePassSp = regexp.MustCompile(`(?i)(--password\s+)\S+`)
	reDashP  = regexp.MustCompile(`(^|[\t\n\v\f\r ])(-p[\t =]+)\S+`)
	reUser   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^\s/:@"'\\]*:[^\s/@"'\\]+@`)
	reEnv    = regexp.MustCompile(`(?i)((?:KEY|TOKEN|SECRET|PASSWORD|PASSWD|PASSPHRASE)[A-Za-z0-9_]*)(\s*=\s*)(?:"[^"]*"|'[^']*'|\S+)`)
	reEmail  = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}\b`)
	// A block with no END line was cut off; redact what is there.
	rePEM  = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----(?:.*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|(?:[A-Za-z0-9+/=\s]|\\[nr])*)`)
	reANSI = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)
)

// secretRules apply to every stored text: commands, prompts, traces, and notes.
// Whole tokens go first so a later rule cannot cut one in half.
var secretRules = []struct {
	re   *regexp.Regexp
	repl string
}{
	{rePEM, redactedMark},
	{reJWT, "${1}" + redactedMark},
	{reTok, "${1}" + redactedMark},
	{reVendor, "${1}" + redactedMark},
	{reAWS, "${1}" + redactedMark},
	{reGCP, "${1}" + redactedMark},
	{reAuthz, "${1}" + redactedMark},
	{reBearer, "Bearer " + redactedMark},
	{reHeader, "${1}" + redactedMark},
	{reCookie, "${1}" + redactedMark},
	{reFlag, "${1}" + redactedMark},
	{reFieldD, "${1}" + redactedMark},
	{reFieldS, "${1}" + redactedMark},
	{reYAML, "${1}" + redactedMark},
	{reUser, "${1}" + redactedMark + "@"},
	{reEnv, "${1}${2}" + redactedMark},
}

func redactSecrets(s string) string {
	for _, r := range secretRules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

func isGitOrSSHRemoteUserHost(s string, start, end int, cand string) bool {
	prefix := strings.ToLower(s[:start])
	if strings.HasSuffix(prefix, "ssh://") {
		return true
	}
	at := strings.IndexByte(cand, '@')
	if at <= 0 {
		return false
	}
	local := cand[:at]
	domain := strings.ToLower(cand[at+1:])
	if strings.EqualFold(local, "git") {
		if end < len(s) && s[end] == ':' && end+1 < len(s) && s[end+1] > ' ' {
			return true
		}
		switch domain {
		case "github.com", "gitlab.com", "bitbucket.org", "ssh.dev.azure.com", "vs-ssh.visualstudio.com", "codeberg.org", "git.sr.ht":
			return true
		}
	}
	if end+1 < len(s) && s[end] == ':' && (s[end+1] == '/' || (end+2 < len(s) && s[end+1] == '~' && s[end+2] == '/')) && !strings.HasSuffix(prefix, "mailto:") {
		return true
	}
	return false
}

func redactEmails(s string) string {
	if strings.IndexByte(s, '@') < 0 {
		return s
	}
	matches := reEmail.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, m := range matches {
		start, end := m[0], m[1]
		if isGitOrSSHRemoteUserHost(s, start, end, s[start:end]) {
			continue
		}
		if !changed {
			b.Grow(len(s))
			changed = true
		}
		b.WriteString(s[last:start])
		b.WriteString(redactedMark)
		last = end
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func redactText(s string, redactPII bool) string {
	out := redactSecrets(s)
	if redactPII {
		out = redactEmails(out)
	}
	return out
}

// MaxTraceBytes is the stored cap for one agent trace payload.
const MaxTraceBytes = 32 << 10

// RedactCommand replaces secrets and PII (such as email addresses) in a shell
// command. The returned flag is true when any replacement happened. Truncation is separate.
func RedactCommand(s string) (string, bool) {
	return RedactCommandPII(s, true)
}

// RedactCommandPII replaces secrets in a shell command and optionally redacts
// PII (email addresses) when redactPII is true.
func RedactCommandPII(s string, redactPII bool) (string, bool) {
	out := redactSecrets(s)
	out = rePassEq.ReplaceAllString(out, "${1}"+redactedMark)
	out = rePassSp.ReplaceAllString(out, "${1}"+redactedMark)
	out = reDashP.ReplaceAllString(out, "${1}${2}"+redactedMark)
	if redactPII {
		out = redactEmails(out)
	}
	return out, out != s
}

// CapCommand keeps at most MaxCommandBytes without splitting a rune.
func CapCommand(s string) (string, bool) {
	return capBytes(s, MaxCommandBytes)
}

// PreparePrompt strips controls, redacts secrets and PII, and caps the result
// at MaxPromptBytes. Newlines are kept.
func PreparePrompt(s string) (text string, redacted, truncated bool) {
	return PreparePromptPII(s, true)
}

// PreparePromptPII strips controls, redacts secrets (and PII when redactPII is
// true, matching RedactTracePII), and caps the result at MaxPromptBytes.
func PreparePromptPII(s string, redactPII bool) (text string, redacted, truncated bool) {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = CleanUserPrompt(s)
	clean := redactText(s, redactPII)
	redacted = clean != s
	text, truncated = capBytes(clean, MaxPromptBytes)
	return text, redacted, truncated
}

// PromptTitle is the first line of a prompt, capped, for a step that has no name.
func PromptTitle(prompt string) string {
	line := CleanUserPrompt(prompt)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(stripInlineLinksForTitle(line))
	if line == "" {
		return ""
	}
	r := []rune(line)
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return line
}

// HasHumanPrompt reports whether prompt contains an actual human-authored prompt
// rather than being empty or a harness-injected system/task notification wrapper.
func HasHumanPrompt(prompt string) bool {
	s := strings.TrimSpace(prompt)
	if s == "" {
		return false
	}
	if start := strings.Index(s, "<USER_REQUEST>"); start >= 0 {
		rest := s[start+len("<USER_REQUEST>"):]
		if end := strings.Index(rest, "</USER_REQUEST>"); end >= 0 {
			return strings.TrimSpace(rest[:end]) != ""
		}
	}
	if unwrapped, ok := extractCursorUserQuery(s); ok {
		return unwrapped != ""
	}
	if strings.HasPrefix(s, "<SYSTEM_MESSAGE>") ||
		strings.HasPrefix(s, "The following is a <SYSTEM_MESSAGE> not actually sent by the user.") ||
		strings.HasPrefix(s, "<task-notification>") ||
		strings.HasPrefix(s, "<task_notification>") ||
		strings.HasPrefix(s, "<local-command-") ||
		strings.HasPrefix(s, "<command-name>/clear") ||
		strings.HasPrefix(s, "Caveat: The messages below were generated by the user while running local commands") ||
		strings.HasPrefix(s, "# AGENTS.md instructions") ||
		strings.HasPrefix(s, "<INSTRUCTIONS>") ||
		strings.HasPrefix(s, "<environment_context>") ||
		strings.HasPrefix(s, "<environment_details>") ||
		strings.HasPrefix(s, "<permissions instructions>") ||
		strings.HasPrefix(s, "<collaboration_mode>") ||
		strings.HasPrefix(s, "<user_instructions>") ||
		strings.HasPrefix(s, "<subagent_notification>") {
		return false
	}
	if strings.HasPrefix(s, "[Request interrupted by user") && strings.HasSuffix(s, "]") && !strings.Contains(s, "\n") {
		return false
	}
	return true
}

// IsWakeupNotificationPrompt reports whether prompt is a non-human async
// wakeup/notification wrapper (such as Antigravity <SYSTEM_MESSAGE> or Claude
// <task-notification>).
func IsWakeupNotificationPrompt(prompt string) bool {
	s := strings.TrimSpace(prompt)
	if s == "" || HasHumanPrompt(s) {
		return false
	}
	return strings.HasPrefix(s, "<SYSTEM_MESSAGE>") ||
		strings.HasPrefix(s, "The following is a <SYSTEM_MESSAGE> not actually sent by the user.") ||
		strings.HasPrefix(s, "<task-notification>") ||
		strings.HasPrefix(s, "<task_notification>")
}

// StripTerminalNoise removes ANSI escape sequences and resolves carriage-return
// (\r) progress-bar overwrites while keeping normal newlines intact.
func StripTerminalNoise(s string) string {
	if s == "" {
		return ""
	}
	if strings.IndexByte(s, '\x1b') >= 0 {
		s = reANSI.ReplaceAllString(s, "")
	}
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		if strings.IndexByte(s, '\r') >= 0 {
			lines := strings.Split(s, "\n")
			for i, ln := range lines {
				if strings.IndexByte(ln, '\r') < 0 {
					continue
				}
				parts := strings.Split(ln, "\r")
				kept := ""
				for j := len(parts) - 1; j >= 0; j-- {
					if strings.TrimSpace(parts[j]) != "" {
						kept = parts[j]
						break
					}
				}
				lines[i] = kept
			}
			s = strings.Join(lines, "\n")
		}
	}
	return s
}

// RedactTrace strips ANSI/progress-bar noise, removes secrets and PII from an
// agent payload, and caps it at MaxTraceBytes.
func RedactTrace(s string) (text string, redacted, truncated bool) {
	return RedactTracePII(s, true)
}

// RedactTracePII strips ANSI/progress-bar noise, removes secrets (and PII such
// as email addresses when redactPII is true) from an agent payload, and caps it
// at MaxTraceBytes.
func RedactTracePII(s string, redactPII bool) (text string, redacted, truncated bool) {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	out := StripTerminalNoise(s)
	clean := redactText(out, redactPII)
	redacted = clean != out
	text, truncated = capBytes(clean, MaxTraceBytes)
	return text, redacted, truncated
}

func capBytes(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	b := []byte(s)[:max]
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b), true
}
