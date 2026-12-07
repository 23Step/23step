// Package reviewkit provides shared, deterministic security and quality helpers
// across Session Marketplace plugins: high-confidence secret redaction,
// tri-state command outcomes, risky-command detection, and LLM prompt-injection
// & verdict monotonicity guards.
package reviewkit

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

const (
	SevCritical = "critical"
	SevHigh     = "high"
	SevMedium   = "medium"
	SevLow      = "low"
)

// Hit records one masked secret or PII value without storing the secret itself.
type Hit struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
}

const MarkerPrefix = "[REDACTED:"

func Marker(kind string) string { return MarkerPrefix + kind + "]" }

type secretRule struct {
	kind     string
	severity string
	re       *regexp.Regexp
	group    int
}

// High-confidence credential patterns only (never greedy identifier rules that
// false-positive on Go/TS source code like s.stripeSecret or cfg.VertexAPIKey).
var secretRules = []secretRule{
	{kind: "private_key", severity: SevCritical, re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----`)},
	{kind: "private_key", severity: SevCritical, re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----(?:\r?\n[A-Za-z0-9+/=]{16,})+`)},
	{kind: "aws_access_key", severity: SevCritical, re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{kind: "stripe_live_key", severity: SevCritical, re: regexp.MustCompile(`\b(?:sk|rk)_live_[0-9a-zA-Z]{16,}\b`)},
	{kind: "anthropic_key", severity: SevCritical, re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{20,}`)},
	{kind: "openai_key", severity: SevCritical, re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-|admin-)[A-Za-z0-9_\-]{24,}|\bsk-[A-Za-z0-9]{40,}\b`)},
	{kind: "github_token", severity: SevCritical, re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{24,}|github_pat_[A-Za-z0-9_]{40,})\b`)},
	{kind: "gitlab_token", severity: SevCritical, re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}\b`)},
	{kind: "slack_token", severity: SevHigh, re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}\b`)},
	{kind: "google_api_key", severity: SevHigh, re: regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35}\b`)},
	{kind: "jwt", severity: SevHigh, re: regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\b`)},
	{kind: "url_credentials", severity: SevHigh, re: regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.\-]{1,20}://[^\s:/@"']{1,64}:([^\s@/"']{4,128})@`), group: 1},
	{kind: "bearer_token", severity: SevHigh, re: regexp.MustCompile(`(?i)\b(?:authorization["']?\s*[:=]\s*["']?)?bearer\s+([A-Za-z0-9_\-.=+/]{20,})`), group: 1},
}

var emailRe = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]{1,64}@[A-Za-z0-9.\-]{1,253}\.[A-Za-z]{2,24}\b`)

var placeholderRe = regexp.MustCompile(`(?i)^(?:x{4,}|\*{2,}.*|<[^>]*>|\$\{?[A-Za-z_][A-Za-z0-9_]*\}?|changeme|change_me|password|secret|example.*|dummy.*|placeholder.*|your[_\-].*|redacted.*|\[redacted.*|000000.*|null|none|undefined|true|false)$`)

var safeEmailDomains = []string{"example.com", "example.org", "example.net", "test.com", "localhost", "users.noreply.github.com"}

// RedactSecrets masks high-confidence live credentials in s (leaving code
// identifiers, test keys like sk_test_, and email addresses intact).
func RedactSecrets(s string) (string, []Hit) {
	if s == "" {
		return s, nil
	}
	var hits []Hit
	for _, r := range secretRules {
		s = replaceRule(s, r, &hits)
	}
	return s, hits
}

// Redact masks both high-confidence credentials and personal email addresses.
func Redact(s string) (string, []Hit) {
	if s == "" {
		return s, nil
	}
	s, hits := RedactSecrets(s)
	s = emailRe.ReplaceAllStringFunc(s, func(m string) string {
		low := strings.ToLower(m)
		for _, d := range safeEmailDomains {
			if strings.HasSuffix(low, "@"+d) || strings.HasSuffix(low, "."+d) {
				return m
			}
		}
		hits = append(hits, Hit{Kind: "email", Severity: SevLow})
		return Marker("email")
	})
	return s, hits
}

func RedactString(s string) string {
	out, _ := Redact(s)
	return out
}

func RedactSecretsString(s string) string {
	out, _ := RedactSecrets(s)
	return out
}

// RedactJSONSecrets walks parsed JSON values and runs RedactSecrets on string
// leaves so JSON structure can never be broken by multiline replacements.
func RedactJSONSecrets(raw string) (string, []Hit) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw, nil
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return RedactSecrets(raw)
	}
	var hits []Hit
	walked := redactAny(v, &hits)
	if len(hits) == 0 {
		return raw, nil
	}
	enc, err := json.Marshal(walked)
	if err != nil {
		return RedactSecrets(raw)
	}
	return string(enc), hits
}

func redactAny(v any, hits *[]Hit) any {
	switch t := v.(type) {
	case string:
		out, h := RedactSecrets(t)
		*hits = append(*hits, h...)
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = redactAny(val, hits)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = redactAny(val, hits)
		}
		return out
	default:
		return v
	}
}

func replaceRule(s string, rule secretRule, hits *[]Hit) string {
	if rule.group == 0 {
		return rule.re.ReplaceAllStringFunc(s, func(m string) string {
			if isPlaceholder(m) {
				return m
			}
			*hits = append(*hits, Hit{Kind: rule.kind, Severity: rule.severity})
			return Marker(rule.kind)
		})
	}
	idx := rule.re.FindAllStringSubmatchIndex(s, -1)
	if len(idx) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range idx {
		gs, ge := loc[2*rule.group], loc[2*rule.group+1]
		if gs < 0 || ge < 0 {
			continue
		}
		val := s[gs:ge]
		if isPlaceholder(val) {
			continue
		}
		b.WriteString(s[last:gs])
		b.WriteString(Marker(rule.kind))
		last = ge
		*hits = append(*hits, Hit{Kind: rule.kind, Severity: rule.severity})
	}
	b.WriteString(s[last:])
	return b.String()
}

func isPlaceholder(v string) bool {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, MarkerPrefix) {
		return true
	}
	low := strings.ToLower(v)
	if strings.Contains(low, "example") || strings.Contains(low, "dummy") || strings.Contains(low, "000000") || strings.Contains(low, "****") {
		return true
	}
	return placeholderRe.MatchString(v)
}

func HumanKindLabel(kind string) string {
	switch kind {
	case "private_key":
		return "PEM Private Key"
	case "aws_access_key":
		return "AWS Access Key"
	case "stripe_live_key":
		return "Stripe Live Secret Key"
	case "anthropic_key":
		return "Anthropic API Key"
	case "openai_key":
		return "OpenAI API Key"
	case "github_token":
		return "GitHub Personal/App Token"
	case "gitlab_token":
		return "GitLab Personal Token"
	case "slack_token":
		return "Slack Bot/User Token"
	case "google_api_key":
		return "Google API Key"
	case "jwt":
		return "JSON Web Token (JWT)"
	case "url_credentials":
		return "Embedded URL Credentials"
	case "bearer_token":
		return "Unmasked Bearer Token"
	case "email":
		return "Personal Email Address"
	default:
		return kind
	}
}

func IsCredentialKind(kind string) bool { return kind != "" && kind != "email" }

func HighestSeverity(hits []Hit) string {
	best := ""
	for _, h := range hits {
		if severityRank(h.Severity) > severityRank(best) {
			best = h.Severity
		}
	}
	return best
}

func severityRank(s string) int {
	switch s {
	case SevCritical:
		return 4
	case SevHigh:
		return 3
	case SevMedium:
		return 2
	case SevLow:
		return 1
	}
	return 0
}

func SortHits(hits []Hit) {
	sort.SliceStable(hits, func(i, j int) bool { return severityRank(hits[i].Severity) > severityRank(hits[j].Severity) })
}

func CountMarkers(s string) map[string]int {
	out := map[string]int{}
	for {
		i := strings.Index(s, MarkerPrefix)
		if i < 0 {
			return out
		}
		s = s[i+len(MarkerPrefix):]
		j := strings.IndexByte(s, ']')
		if j < 0 {
			return out
		}
		out[s[:j]]++
		s = s[j+1:]
	}
}
