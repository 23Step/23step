package reviewkit

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactSecretsHighPrecision(t *testing.T) {
	fakeAWS := "AKIA" + "ABCDEFGHIJKLMNOP"
	fakeStripeLive := "sk_" + "live_" + "abcdefghijklmnopqrstuvwx"
	fakeStripeTest := "sk_" + "test_" + "abcdefghijklmnopqrstuvwx"
	fakeAnthropic := "sk-ant-" + "api03-abcdefghijklmnopqrstuvwxyz0123"
	fakeOpenAI := "sk-proj-" + "abcdefghijklmnopqrstuvwxyz0123456789AB"
	fakeGitHub := "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	fakeSlack := "xoxb-" + "1234567890-abcdefghij"
	cases := []struct {
		name, in, kind, mustNot string
	}{
		{"aws", "key=" + fakeAWS, "aws_access_key", fakeAWS},
		{"stripe", fakeStripeLive, "stripe_live_key", fakeStripeLive},
		{"anthropic", fakeAnthropic, "anthropic_key", "abcdefghijklmnopqrstuvwxyz0123"},
		{"openai", fakeOpenAI, "openai_key", "abcdefghijklmnopqrstuvwxyz0123456789AB"},
		{"github", fakeGitHub, "github_token", fakeGitHub},
		{"slack", fakeSlack, "slack_token", fakeSlack},
		{"jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", "jwt", "dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"},
		{"dburl", "postgres://app:s3cr3tP4ss@db.internal:5432/x", "url_credentials", "s3cr3tP4ss"},
		{"bearer", `curl -H "Authorization: Bearer abcdef0123456789abcdef"`, "bearer_token", "abcdef0123456789abcdef"},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA0123456789\n-----END RSA PRIVATE KEY-----", "private_key", "MIIEowIBAAKCAQEA"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, hits := RedactSecrets(tc.in)
			if strings.Contains(out, tc.mustNot) || !strings.Contains(out, Marker(tc.kind)) || len(hits) == 0 {
				t.Fatalf("failed redaction: %q (%v)", out, hits)
			}
		})
	}

	// Must NOT false-positive on normal Go code identifiers, test keys, or break truncated PEM JSON!
	for _, safe := range []string{
		`Secret: s.stripeSecret,`,
		`APIKey: cfg.VertexAPIKey,`,
		`sessionSecret: cfg.SessionSecret,`,
		`STRIPE=` + fakeStripeTest,
		`GH_TOKEN=gho_**** go test ./...`,
	} {
		out, hits := RedactSecrets(safe)
		if out != safe || len(hits) != 0 {
			t.Fatalf("false positive on %q -> %q (%v)", safe, out, hits)
		}
	}

	truncJSON := `{"file_path":"key.pem","new_string":"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA0123456789"}`
	redJSON, hits := RedactJSONSecrets(truncJSON)
	var m map[string]any
	if err := json.Unmarshal([]byte(redJSON), &m); err != nil {
		t.Fatalf("RedactJSONSecrets broke JSON: %v (%s)", err, redJSON)
	}
	if len(hits) != 1 || m["file_path"] != "key.pem" {
		t.Fatalf("unexpected JSON redaction: %v %v", m, hits)
	}
}

func TestCommandAndLLMHelpers(t *testing.T) {
	zero, two := 0, 2
	if CommandOutcome(nil) != OutcomeUnknown || CommandOutcome(&zero) != OutcomePass || CommandOutcome(&two) != OutcomeFail {
		t.Fatal("bad CommandOutcome")
	}
	if r, ok := MostSevereRisk("git push --force origin main"); !ok || r.Kind != "force_push" {
		t.Fatalf("expected force_push, got %+v", r)
	}
	order := []string{"Safe to merge", "Needs verification", "Review carefully", "Blocked / failed"}
	if Stricter("Blocked / failed", "Safe to merge", order) != "Blocked / failed" {
		t.Fatal("Stricter allowed downgrade")
	}
	if LowerScore(72, 95, 0, 100) != 72 || LowerScore(88, 64, 0, 100) != 64 {
		t.Fatal("LowerScore failed")
	}
	if ModelLabel("gemini-4-hydrogen", false) != HeuristicLabel {
		t.Fatal("ModelLabel should report heuristic when LLM unused")
	}
}
