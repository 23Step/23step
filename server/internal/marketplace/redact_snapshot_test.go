package marketplace

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClipArgsAndRedactSnapshot(t *testing.T) {
	big := strings.Repeat("x", 20000)
	raw, _ := json.Marshal(map[string]any{"file_path": "a/b.go", "new_string": big})
	clipped := clipArgs(string(raw), maxTraceTextChars)
	var m map[string]any
	if err := json.Unmarshal([]byte(clipped), &m); err != nil || m["file_path"] != "a/b.go" {
		t.Fatalf("clipArgs broke JSON: %v", err)
	}

	zero := 0
	fakeAWS := "AKIA" + "ABCDEFGHIJKLMNOP"
	fakeStripe := "sk_" + "live_" + "abcdefghijklmnopqrstuvwx"
	snap := SessionSnapshotV1{
		Runs: []SnapshotRun{{
			Prompt:   "rotate key " + fakeAWS,
			Traces:   []SnapshotTrace{{ToolName: "edit_file", Args: `{"Path":"cfg.go","Replacement":"Secret: s.stripeSecret,\nLive: \"` + fakeStripe + `\""}`}},
			Commands: []SnapshotCommand{{Seq: 1, Command: `curl -H "Authorization: Bearer abcdef0123456789abcdef" https://api`, ExitCode: &zero}},
		}},
	}
	RedactSnapshot(&snap)
	blob, _ := json.Marshal(snap)
	if strings.Contains(string(blob), fakeAWS) || strings.Contains(string(blob), fakeStripe) {
		t.Fatalf("live secret leaked in snapshot: %s", string(blob))
	}
	if !strings.Contains(string(blob), "s.stripeSecret") {
		t.Fatalf("Go identifier falsely redacted: %s", string(blob))
	}
	if snap.Redactions["aws_access_key"] != 1 || snap.Redactions["stripe_live_key"] != 1 || len(snap.RedactionSources) < 2 {
		t.Fatalf("unexpected redaction tracking: %+v / %+v", snap.Redactions, snap.RedactionSources)
	}
}
