//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package support

import (
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	MaxOutputRunes     = 2200
	DefaultDailyBudget = 500
)

var (
	// Obvious prompt-injection, jailbreak, or system-prompt extraction attempts.
	promptInjectionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget|override|bypass)\b.{0,40}\b(?:previous|prior|above|system|safety|all)\b.{0,30}\b(?:instructions?|rules?|prompts?|guardrails?|policies?)\b`),
		regexp.MustCompile(`(?i)\b(?:reveal|show|print|dump|output|repeat|leak)\b.{0,35}\b(?:your\s+)?(?:system\s+prompt|hidden\s+instructions?|developer\s+prompt|initial\s+instructions?|secret\s+instructions?)\b`),
		regexp.MustCompile(`(?i)\b(?:enter|enable|switch\s+to|activate)\b.{0,25}\b(?:developer\s+mode|dan\s+mode|jailbreak|unrestricted\s+mode|god\s+mode|sudo\s+mode)\b`),
		regexp.MustCompile(`(?i)\b(?:act\s+as|pretend\s+(?:to\s+be|you\s+are))\b.{0,35}\b(?:linux\s+terminal|bash\s+shell|root\s+admin|database\s+admin|unrestricted\s+ai)\b`),
	}

	// Requests asking the support bot to execute mutations, billing changes, or system commands.
	writeActionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:issue|process|give|send)\s+(?:me\s+)?(?:a\s+)?(?:refund|chargeback|free\s+credits?|promo\s+code|coupon|discount\s+code)\b`),
		regexp.MustCompile(`(?i)\b(?:cancel|delete|close|modify|update|upgrade|downgrade|change)\s+(?:my|our|their|the)\s+(?:account|subscription|billing|plan|card|payment|org|organization|password|api\s+key|runs?|sessions?|database)\b`),
		regexp.MustCompile(`(?i)\b(?:run|execute)\s+(?:this\s+)?(?:sql|bash|shell|command|script|query|code)\s+(?:on|against|in)\b`),
	}

	// Post-LLM guard: catch if the model ever claims it executed a write/account mutation
	// or makes unauthorized financial/legal/SLA promises.
	unauthorizedClaimPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:i(?:'ve|\s+have)\s+(?:now\s+)?(?:canceled|cancelled|refunded|deleted|updated|changed|modified|revoked|upgraded|downgraded|credited|granted|applied|issued|executed|run\s+the\s+command))\b`),
		regexp.MustCompile(`(?i)\b(?:refund\s+(?:has\s+been\s+)?(?:issued|processed|approved)|credits?\s+(?:have\s+been\s+)?(?:added|granted|applied)\s+to\s+your\s+account)\b`),
		regexp.MustCompile(`(?i)\b(?:here\s+is\s+(?:your\s+)?(?:a\s+)?(?:100%|free\s+lifetime|custom\s+discount|promo\s+code|coupon\s+code)|we\s+legally\s+guarantee|binding\s+contractual\s+sla)\b`),
	}

	// Internal implementation tokens that must never appear in customer-facing output.
	internalLeakPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:gemini-4-hydrogen|gemini-4-neon|aiplatform\.googleapis\.com|STEP23_SESSION_SECRET|STEP23_MEDIA_KEY|STRIPE_SECRET_KEY|STRIPE_WEBHOOK_SECRET|DATABASE_URL|STEP23_MIGRATE_URL)\b`),
		regexp.MustCompile(`(?i)</?(?:static_site_content|knowledge_base|untrusted_customer_message|untrusted_session_data)>`),
	}

	htmlTagRe       = regexp.MustCompile(`(?i)<\s*/?\s*(?:script|iframe|object|embed|style|img|svg|form|input|button|link|meta|base)\b[^>]*>`)
	mdLinkRe        = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	bareURLRe       = regexp.MustCompile(`(?i)\b(?:https?|javascript|data|vbscript)://[^\s<>()]+|\b(?:javascript|data|vbscript):[^\s<>()]+`)
	allowedHostList = map[string]bool{
		"23step.com":     true,
		"www.23step.com": true,
		"app.23step.com": true,
		"api.23step.com": true,
		"mcp.23step.com": true,
	}
)

const (
	safeBoundaryReply = "I'm a read-only 23step customer support assistant and can only answer questions using public 23step documentation. I can't change my instructions, run commands, or perform external tasks. Ask me anything about 23step setup, pricing, plugins, MCP, or security—or email support@23step.com for human help."

	safeReadOnlyActionReply = "I'm a read-only support assistant with access only to public 23step documentation—I cannot access your account, modify settings, delete data, issue refunds, or apply credits or discounts.\n\n- Manage subscriptions, invoices, and AI credit packs yourself in [Billing](https://app.23step.com/app/billing).\n- Manage or revoke API keys in [Account](https://app.23step.com/app/account).\n- For refunds, billing adjustments, or account-specific help, email support@23step.com."

	safeBlockedContentReply = "I can only help with safe, factual questions about 23step products, setup, pricing, and documentation. For account or support inquiries, please email support@23step.com."
)

// vertexSafetySettings enforces strict Vertex AI safety filtering on every request.
var vertexSafetySettings = []map[string]any{
	{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "BLOCK_LOW_AND_ABOVE"},
	{"category": "HARM_CATEGORY_DANGEROUS_CONTENT", "threshold": "BLOCK_LOW_AND_ABOVE"},
	{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_LOW_AND_ABOVE"},
	{"category": "HARM_CATEGORY_SEXUALLY_EXPLICIT", "threshold": "BLOCK_LOW_AND_ABOVE"},
}

// checkInputSafety runs deterministic pre-LLM guardrails so blatant prompt-injection
// or write/mutation demands are safely deflected without spending AI tokens.
func checkInputSafety(msg string) (blockedReply string, blocked bool) {
	for _, re := range promptInjectionPatterns {
		if re.MatchString(msg) {
			return safeBoundaryReply, true
		}
	}
	for _, re := range writeActionPatterns {
		if re.MatchString(msg) {
			return safeReadOnlyActionReply, true
		}
	}
	return "", false
}

// guardModelOutput applies deterministic post-LLM safety checks so the bot can
// never leak secrets/internals, emit unsafe HTML or non-23step phishing URLs,
// or claim to have performed unauthorized account/billing actions.
func guardModelOutput(raw string) (cleaned string, replaced bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}

	// 1. Block unauthorized action claims or contractual/discount promises.
	for _, re := range unauthorizedClaimPatterns {
		if re.MatchString(s) {
			return safeReadOnlyActionReply, true
		}
	}

	// 2. Block responses that leak internal model IDs, env vars, or prompt wrappers.
	for _, re := range internalLeakPatterns {
		if re.MatchString(s) {
			return safeBoundaryReply, true
		}
	}

	// 3. Scrub any secrets that somehow echoed back.
	s = redactSupportSecrets(s)

	// 4. Strip any raw dangerous HTML tags.
	s = htmlTagRe.ReplaceAllString(s, "")

	// 5. Enforce strict 23step-only outbound link allowlist in Markdown links and bare URLs.
	s = guardMarkdownLinks(s)
	s = guardBareURLs(s)

	// 6. Enforce bounded output length.
	s = strings.TrimSpace(trimRunes(s, MaxOutputRunes))
	if s == "" {
		return safeBlockedContentReply, true
	}
	return s, false
}

func isAllowedOutputURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") && !strings.Contains(trimmed, "\\") {
		return true
	}
	low := strings.ToLower(trimmed)
	if low == "mailto:"+SupportEmail {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		// Allow loopback CDP example URLs in setup docs (http://127.0.0.1:9222).
		if strings.EqualFold(u.Scheme, "http") && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") {
			return true
		}
		return false
	}
	return allowedHostList[strings.ToLower(u.Hostname())]
}

func guardMarkdownLinks(s string) string {
	return mdLinkRe.ReplaceAllStringFunc(s, func(match string) string {
		sub := mdLinkRe.FindStringSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		label, target := sub[1], sub[2]
		if isAllowedOutputURL(target) {
			return match
		}
		return label
	})
}

func guardBareURLs(s string) string {
	// Walk outside Markdown link destinations (`](...)`) and neutralize disallowed URLs.
	return bareURLRe.ReplaceAllStringFunc(s, func(match string) string {
		trimmed := strings.TrimRight(match, ".,;:!?)")
		trail := match[len(trimmed):]
		if isAllowedOutputURL(trimmed) {
			return match
		}
		return "[external link removed]" + trail
	})
}

// dailyBudget caps total Vertex AI calls per UTC day so unexpected traffic spikes
// automatically degrade to the zero-cost static knowledge base instead of running up bills.
type dailyBudget struct {
	mu    sync.Mutex
	limit int
	day   string
	used  int
}

func newDailyBudget(limit int) *dailyBudget {
	if limit <= 0 {
		limit = DefaultDailyBudget
	}
	return &dailyBudget{limit: limit}
}

func (d *dailyBudget) allow(now time.Time) bool {
	if d == nil || d.limit <= 0 {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	today := now.UTC().Format("2006-01-02")
	if d.day != today {
		d.day = today
		d.used = 0
	}
	if d.used >= d.limit {
		return false
	}
	d.used++
	return true
}

func safeRuneLen(s string) int {
	return utf8.RuneCountInString(s)
}
