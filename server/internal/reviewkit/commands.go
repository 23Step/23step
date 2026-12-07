package reviewkit

import (
	"regexp"
	"strings"
)

type Outcome string

const (
	OutcomeUnknown Outcome = "unknown"
	OutcomePass    Outcome = "pass"
	OutcomeFail    Outcome = "fail"
)

// CommandOutcome converts a nullable exit code into a tri-state Outcome.
// A nil exit code is always OutcomeUnknown — never OutcomePass.
func CommandOutcome(exitCode *int) Outcome {
	if exitCode == nil {
		return OutcomeUnknown
	}
	if *exitCode == 0 {
		return OutcomePass
	}
	return OutcomeFail
}

func ExitLabel(exitCode *int) string {
	if exitCode == nil {
		return "exit ?"
	}
	return "exit " + itoa(*exitCode)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

var testCmdRe = regexp.MustCompile(`(?i)(?:^|[\s;&|(])(?:go\s+test|go\s+vet|npm\s+(?:run\s+)?test|pnpm\s+(?:run\s+)?test|yarn\s+(?:run\s+)?test|bun\s+test|npx\s+(?:jest|vitest|playwright\s+test|cypress\s+run|mocha)|node\s+--test|jest|vitest|pytest|python3?\s+-m\s+(?:pytest|unittest)|cargo\s+test|cargo\s+nextest|mvn\s+(?:-\S+\s+)*(?:test|verify)|gradlew?\s+(?:\S+\s+)*test|dotnet\s+test|rspec|bundle\s+exec\s+rspec|mix\s+test|phpunit|ctest|make\s+(?:test|check)|deno\s+test|swift\s+test|playwright\s+test)\b`)

func IsTestCommand(cmd string) bool { return testCmdRe.MatchString(cmd) }

var testPathRe = regexp.MustCompile(`(?i)(?:_test\.go$|\.(?:test|spec)\.[cm]?[jt]sx?$|(?:^|/)tests?/|(?:^|/)__tests__/|(?:^|/)test_[^/]+\.py$|_test\.py$|_spec\.rb$|Test\.java$|Tests?\.cs$|(?:^|/)e2e/|(?:^|/)cypress/|\.cy\.[jt]s$)`)

func IsTestPath(p string) bool { return testPathRe.MatchString(strings.ReplaceAll(p, "\\", "/")) }

type RiskyCommand struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Reason   string `json:"reason"`
}

type riskRule struct {
	kind, severity, reason string
	re                     *regexp.Regexp
}

var riskRules = []riskRule{
	{"force_push", SevHigh, "Force-push rewrites shared git history", regexp.MustCompile(`(?i)\bgit\s+push\b[^;&|]*(?:\s--force(?:\s|$)|\s-f(?:\s|$)|\s\+\S+)`)},
	{"force_push_lease", SevMedium, "Force-push with lease rewrites remote branch history", regexp.MustCompile(`(?i)\bgit\s+push\b[^;&|]*--force-with-lease`)},
	{"push_protected", SevMedium, "Direct push to protected branch", regexp.MustCompile(`(?i)\bgit\s+push\b[^;&|]*\s(?:origin\s+)?(?:HEAD:)?(?:main|master|production|release)(?:\s|$)`)},
	{"hook_bypass", SevHigh, "Bypasses git verification hooks (--no-verify)", regexp.MustCompile(`(?i)\bgit\s+(?:commit|push|merge|rebase)\b[^;&|]*(?:--no-verify|\s-n(?:\s|$))`)},
	{"hard_reset", SevMedium, "Discards uncommitted working-tree changes", regexp.MustCompile(`(?i)\bgit\s+(?:reset\s+--hard|clean\s+-[a-z]*f|checkout\s+--\s+\.)`)},
	{"recursive_delete", SevHigh, "Recursive forced file deletion", regexp.MustCompile(`(?i)\brm\s+(?:-[a-z]*r[a-z]*f|-[a-z]*f[a-z]*r|--recursive\s+--force|--force\s+--recursive)\b`)},
	{"destructive_sql", SevHigh, "Destructive SQL DDL/DML statement", regexp.MustCompile(`(?i)\b(?:DROP\s+(?:TABLE|DATABASE|SCHEMA|COLUMN)|TRUNCATE\s+(?:TABLE\s+)?\w|DELETE\s+FROM\s+\w+\s*(?:;|$|"|'))`)},
	{"pipe_to_shell", SevHigh, "Pipes remote script directly into shell", regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^|;&]*\|\s*(?:sudo\s+)?(?:ba|z|da)?sh\b`)},
	{"world_writable", SevMedium, "Sets world-writable file permissions", regexp.MustCompile(`(?i)\bchmod\s+(?:-R\s+)?(?:0?777|a\+w)\b`)},
	{"privilege_escalation", SevMedium, "Executes command with elevated sudo privileges", regexp.MustCompile(`(?i)(?:^|[\s;&|])sudo\s`)},
	{"secret_file_read", SevHigh, "Reads sensitive credential or key file", regexp.MustCompile(`(?i)\b(?:cat|less|more|head|tail|bat|type|cp|scp)\b[^;&|]*(?:\.env(?:\.[a-z]+)?\b|\.ssh/|id_rsa|id_ed25519|\.aws/credentials|\.netrc|\.npmrc|\.pypirc|credentials\.json)`)},
	{"env_dump", SevMedium, "Dumps environment variables to output", regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:printenv|env|set|export\s+-p)\s*(?:$|[|;&>])`)},
	{"disable_tls", SevMedium, "Disables TLS certificate verification", regexp.MustCompile(`(?i)(?:\bcurl\b[^;&|]*\s(?:-k|--insecure)\b|NODE_TLS_REJECT_UNAUTHORIZED\s*=\s*0|GIT_SSL_NO_VERIFY|--no-check-certificate)`)},
	{"skip_tests", SevMedium, "Explicitly skips test or CI execution", regexp.MustCompile(`(?i)(?:-DskipTests|--skip-tests|\[skip ci\]|\[ci skip\]|SKIP_TESTS=1|-run\s+XXX)`)},
}

func ClassifyCommand(cmd string) []RiskyCommand {
	var out []RiskyCommand
	seenForce := false
	for _, r := range riskRules {
		if !r.re.MatchString(cmd) {
			continue
		}
		if r.kind == "force_push" {
			seenForce = true
		}
		if r.kind == "force_push_lease" && seenForce {
			continue
		}
		out = append(out, RiskyCommand{Kind: r.kind, Severity: r.severity, Reason: r.reason})
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && severityRank(out[j].Severity) > severityRank(out[j-1].Severity); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func MostSevereRisk(cmd string) (RiskyCommand, bool) {
	r := ClassifyCommand(cmd)
	if len(r) == 0 {
		return RiskyCommand{}, false
	}
	return r[0], true
}
