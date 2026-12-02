package contract

import "strings"
import "testing"

func TestRedactCommandExamples(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			`curl -H "Authorization: Bearer st_live_7f3a91c0example" https://api.23step.com`,
			`curl -H "Authorization: [redacted]" https://api.23step.com`,
		},
		{
			`export AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`,
			`export AWS_SECRET_ACCESS_KEY=[redacted]`,
		},
		{
			`mysql -u root -p hunter2 --password=s3cret`,
			`mysql -u root -p [redacted] --password=[redacted]`,
		},
		{
			`curl https://deploy:s3cret@example.com/hook`,
			`curl https://[redacted]@example.com/hook`,
		},
		{
			`echo eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U`,
			`echo [redacted]`,
		},
		{
			`GH_TOKEN=` + fakeToken("ghp_", "1234567890abcdefghijklmnopqrstuv"),
			`GH_TOKEN=[redacted]`,
		},
		{
			`aws configure set aws_access_key_id ` + fakeToken("AKIA", "IOSFODNN7EXAMPLE"),
			`aws configure set aws_access_key_id [redacted]`,
		},
		{
			`ls -la && git status`,
			`ls -la && git status`,
		},
		{
			`mail ada@example.com`,
			`mail [redacted]`,
		},
	}
	for _, tc := range cases {
		got, redacted := RedactCommand(tc.in)
		if got != tc.want {
			t.Fatalf("redact\n in %s\n got %s\nwant %s", tc.in, got, tc.want)
		}
		if redacted == (tc.in == tc.want) {
			t.Fatalf("redacted flag %v for %s", redacted, tc.in)
		}
	}
}

func TestCapCommand(t *testing.T) {
	long := strings.Repeat("a", MaxCommandBytes+20)
	got, truncated := CapCommand(long)
	if !truncated || len(got) != MaxCommandBytes {
		t.Fatalf("cap %d truncated %v", len(got), truncated)
	}
	short, truncated := CapCommand("ls")
	if truncated || short != "ls" {
		t.Fatalf("short command was truncated: %q %v", short, truncated)
	}
}

// fakeToken joins at run time so no scanner-shaped literal sits in the source.
func fakeToken(prefix, body string) string { return prefix + body }

func TestRedactSecretsInEveryTextPath(t *testing.T) {
	const hex48 = "0123456789abcdef0123456789abcdef0123456789abcdef"
	cursor := fakeToken("crsr_", hex48)
	cases := []struct{ name, in, secret string }{
		{"process listing", "64744 cursor-agent --use-system-ca --api-key " + cursor + " --endpoint https://api2.cursor.sh", cursor},
		{"cursor token alone", "key is " + cursor, cursor},
		{"after escaped newline", `{"stdout":"ok\n` + cursor + `\ndone"}`, cursor},
		{"23step token after escaped newline", `{"stdout":"ok\nst_dev_` + hex48 + `"}`, "st_dev_" + hex48},
		{"upload token", "up_" + hex48, "up_" + hex48},
		{"opaque flag value", "tool --api-key opaquevalue --x", "opaquevalue"},
		{"flag equals", "tool --auth-token=opaquevalue", "opaquevalue"},
		{"flag quoted", `tool --client-secret "two words"`, "two words"},
		{"flag quoted in JSON", `{"command":"tool --token \"opaquevalue\" x"}`, "opaquevalue"},
		{"argv list", `["tool", "--api-key", "opaquevalue"]`, "opaquevalue"},
		{"JSON field", `{"api_key": "opaquevalue", "n": 1}`, "opaquevalue"},
		{"escaped JSON field", `{"stdout":"{\"accessToken\":\"opaquevalue\"}"}`, "opaquevalue"},
		{"JS field", `const c = { clientSecret: 'opaquevalue' }`, "opaquevalue"},
		{"YAML field", "db:\n  password: hunter22\n  port: 1", "hunter22"},
		{"digit in variable", "S3_SECRET_2=opaquevalue", "opaquevalue"},
		{"basic auth", "Authorization: Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"basic auth JSON", `{"Authorization":"Basic dXNlcjpwYXNz"}`, "dXNlcjpwYXNz"},
		{"api key header", "x-api-key: opaquevalue", "opaquevalue"},
		{"cookie", "Set-Cookie: sid=opaquevalue; HttpOnly", "opaquevalue"},
		{"URL password", "postgres://app:opaquevalue@db:5432/x", "opaquevalue"},
		{"anthropic", fakeToken("sk-ant-", "api03-"+hex48), hex48},
		{"openai", fakeToken("sk-proj-", hex48), hex48},
		{"gitlab", fakeToken("glpat-", "abcdefghijklmnopqrst"), "abcdefghijklmnopqrst"},
		{"slack", fakeToken("xoxb-", "1234567890-abcdefghij"), "abcdefghij"},
		{"aws session", fakeToken("ASIA", "IOSFODNN7EXAMPLE"), "IOSFODNN7EXAMPLE"},
		{"private key cut off", fakeToken("-----BEGIN ", "PRIVATE KEY-----\nMIIEvQIBADANBgkq"), "MIIEvQ"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, cmdRed := RedactCommand(tc.in)
			trace, traceRed, _ := RedactTrace(tc.in)
			prompt, promptRed, _ := PreparePrompt(tc.in)
			for path, got := range map[string]string{
				"command": cmd, "trace": trace, "prompt": prompt,
				"note": CleanAgentNote(tc.in), "title": CleanSessionTitle(tc.in),
			} {
				if strings.Contains(got, tc.secret) {
					t.Errorf("%s kept the secret: %s", path, got)
				}
				if !strings.Contains(got, redactedMark) {
					t.Errorf("%s has no mark: %s", path, got)
				}
			}
			if !cmdRed || !traceRed || !promptRed {
				t.Errorf("flags: command %v trace %v prompt %v", cmdRed, traceRed, promptRed)
			}
			// Reconcile compares re-redacted text with stored text, so a second
			// pass must not change anything.
			if again, changed, _ := RedactTrace(trace); changed || again != trace {
				t.Errorf("second pass changed %q to %q", trace, again)
			}
		})
	}
}

func TestRedactTraceKeepsOrdinaryText(t *testing.T) {
	for _, in := range []string{
		`{"input_tokens": 120, "max_tokens": "4096", "total_tokens": 9}`,
		`type T = { token: string; password: string }`,
		"--token-file /etc/step23 --max-tokens 100",
		"export the key via --api-key $CURSOR_API_KEY or --api-key <key>",
		"sk-learn and task-runner-config-for-the-build",
		"desk_configuration and first_configuration",
		"git clone https://github.com/a/b.git at 12:30",
		"git clone git@github.com:KonradJanica/23step.com.git",
		"ssh://deploy@example.com/srv/app",
		"commit 0123456789abcdef0123456789abcdef01234567",
		"------------------------------------------------",
	} {
		if got, red, _ := RedactTrace(in); red || got != in {
			t.Errorf("changed ordinary text\n in %s\ngot %s", in, got)
		}
	}
	const mailIn = "The token: see the docs. mail ada@example.com"
	if got, red, _ := RedactTrace(mailIn); !red || got != "The token: see the docs. mail [redacted]" {
		t.Errorf("RedactTrace default PII redaction failed: got %q red=%v", got, red)
	}
	if got, red, _ := RedactTracePII(mailIn, false); red || got != mailIn {
		t.Errorf("RedactTracePII(false) should keep email: got %q red=%v", got, red)
	}
	if got, red, _ := PreparePromptPII(mailIn+" "+fakeToken("sk_live_", "7f3a91c0example"), false); !red || !strings.Contains(got, "ada@example.com") || strings.Contains(got, "sk_live") {
		t.Errorf("PreparePromptPII(false) should keep email but redact secrets: got %q red=%v", got, red)
	}
}

func TestCleanAgentNoteRedactsBeforeCap(t *testing.T) {
	tok := fakeToken("crsr_", strings.Repeat("a1", 24))
	got := CleanAgentNote(strings.Repeat("x ", MaxAgentNote/2-6) + tok)
	if strings.Contains(got, "crsr_") {
		t.Fatalf("cap left part of a token: %s", got)
	}
}

func TestHasHumanPrompt(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		human  bool
		wakeup bool
	}{
		{"empty", "", false, false},
		{"whitespace", "  \n\t ", false, false},
		{"plain prompt", "Create a gemini branch, push and merge", true, false},
		{"agy user request", "<USER_REQUEST>\nFix background tasks\n</USER_REQUEST>\n<ADDITIONAL_METADATA>...</ADDITIONAL_METADATA>", true, false},
		{"agy empty user request", "<USER_REQUEST>\n   \n</USER_REQUEST>", false, false},
		{"agy system message", "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\nTask finished\n</SYSTEM_MESSAGE>", false, true},
		{"raw system message", "<SYSTEM_MESSAGE>\nTimer: probe\n</SYSTEM_MESSAGE>", false, true},
		{"claude task notification", "<task-notification>\n<task-id>abc</task-id>\n</task-notification>", false, true},
		{"claude local command", "<local-command-stdout>ok</local-command-stdout>", false, false},
		{"claude clear", "<command-name>/clear</command-name>", false, false},
		{"claude interrupt", "[Request interrupted by user for tool use]", false, false},
		{"quoted interrupt in prompt", "Why did it print\n[Request interrupted by user]?", true, false},
	}
	for _, tc := range cases {
		if got := HasHumanPrompt(tc.in); got != tc.human {
			t.Errorf("%s: HasHumanPrompt(%q) = %v, want %v", tc.name, tc.in, got, tc.human)
		}
		if got := IsWakeupNotificationPrompt(tc.in); got != tc.wakeup {
			t.Errorf("%s: IsWakeupNotificationPrompt(%q) = %v, want %v", tc.name, tc.in, got, tc.wakeup)
		}
	}
}
