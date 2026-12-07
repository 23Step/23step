//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package debtradar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/marketplace"
)

func intPtr(v int) *int { return &v }

func TestGeneratorFlagsSilentConfessionsWeakenedTestsAndSuppressedChecks(t *testing.T) {
	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_dr",
		SessionID:       "sess_shortcuts_1",
		SessionRevision: 1,
		Title:           "Fix webhook retry timeout",
		GitRepo:         "23Step.com",
		GitBranch:       "fix/webhook-retry",
		Runs: []marketplace.SnapshotRun{
			{
				RunID:      "run_1",
				Name:       "Patch webhook handler and tests",
				DurationMS: 48000,
				Traces: []marketplace.SnapshotTrace{
					{
						ID:   "tr_thought_1",
						Kind: "thought",
						Text: "The signature replay check is failing on empty headers. For now let's hardcode it to bypass empty signature headers as a temporary workaround so the test suite gets unblocked.",
					},
					{
						ID:       "tr_edit_1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"internal/webhook/verify.go","Target":"if sig == \"\" {\n\treturn ErrMissingSig\n}","Replacement":"//nolint:errcheck\nif sig == \"\" {\n\t_ = auditLog.Close()\n\treturn nil\n}"}`,
					},
					{
						ID:       "tr_cmd_fail",
						Kind:     "tool_call",
						ToolName: "run_command",
						Args:     `{"CommandLine":"go test ./internal/webhook/..."}`,
					},
					{
						ID:       "tr_cmd_fail_res",
						Kind:     "tool_result",
						ToolName: "run_command",
						Status:   "error",
						Result:   "FAIL internal/webhook TestEmptySignatureRejected (exited with code 1)",
					},
					{
						ID:   "tr_thought_2",
						Kind: "thought",
						Text: "TestEmptySignatureRejected is still failing; I'll skip the test for now to get CI green.",
					},
					{
						ID:       "tr_edit_test",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"internal/webhook/verify_test.go","Target":"func TestEmptySignatureRejected(t *testing.T) {\n\terr := Verify(\"\")\n\tif err == nil {\n\t\tt.Fatal(\"expected error\")\n\t}\n}","Replacement":"func TestEmptySignatureRejected(t *testing.T) {\n\tt.Skip(\"skipping temporarily\")\n}"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/webhook/...", ExitCode: intPtr(1)},
					{Seq: 2, Command: "go test ./internal/webhook/...", ExitCode: intPtr(0)},
				},
			},
		},
	}

	gen := NewGenerator(VertexConfig{})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	sr := res.Structured

	if sr.Score >= 60 || sr.Verdict != VerdictHold {
		t.Fatalf("expected High Debt Risk hold verdict (<60), got score=%d verdict=%q", sr.Score, sr.Verdict)
	}
	if sr.Metrics.UnloggedConfessionCount < 2 {
		t.Fatalf("expected >=2 unlogged reasoning confessions, got %d (%+v)", sr.Metrics.UnloggedConfessionCount, sr.Confessions)
	}
	if sr.Metrics.WeakenedTestCount < 1 {
		t.Fatalf("expected weakened/skipped test flagged, got %d (%+v)", sr.Metrics.WeakenedTestCount, sr.TestGuards)
	}
	if sr.Metrics.SilencedCheckCount < 1 || sr.Metrics.SwallowedErrorCount < 1 {
		t.Fatalf("expected linter suppression + swallowed error flagged, got silenced=%d swallowed=%d", sr.Metrics.SilencedCheckCount, sr.Metrics.SwallowedErrorCount)
	}
	if len(sr.Hotspots) != 2 || sr.Hotspots[0].Tier != "must-fix" {
		t.Fatalf("expected 2 hotspots led by must-fix tier, got %+v", sr.Hotspots)
	}
	if !strings.Contains(sr.ChecklistMD, "- [ ] **[BLOCKER]**") {
		t.Fatalf("expected blocker item in PR checklist, got:\n%s", sr.ChecklistMD)
	}
	svg := RenderDiagramSVG(sr.Diagram)
	if !strings.Contains(svg, `class="debtradar-diagram-svg"`) || !strings.Contains(svg, "silent workaround") {
		t.Fatalf("unexpected SVG output: %s", svg)
	}
	if !strings.Contains(res.Markdown, "# DebtRadar Pre-Merge Scan:") || !strings.Contains(res.Markdown, "UNLOGGED IN CODE") {
		t.Fatalf("unexpected Markdown export:\n%s", res.Markdown)
	}
}

func TestGeneratorCleanSessionAndVertexEnrichment(t *testing.T) {
	vertexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		custom := StructuredDebtRadar{
			VerdictReason: "All edge cases handled cleanly with additive unit assertions and zero suppressions.",
			TLDR:          "Clean implementation of token bucket rate limiter with full unit test verification.",
		}
		raw, _ := json.Marshal(custom)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":510,"candidatesTokenCount":140}}`, string(raw))
	}))
	defer vertexMock.Close()

	snap := marketplace.SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           "org_dr",
		SessionID:       "sess_clean_1",
		SessionRevision: 1,
		Title:           "Implement rate limiter",
		GitRepo:         "23Step.com",
		Runs: []marketplace.SnapshotRun{
			{
				RunID:      "run_clean_1",
				Name:       "Add rate limiter and unit tests",
				DurationMS: 22000,
				Traces: []marketplace.SnapshotTrace{
					{
						ID:   "th_clean",
						Kind: "thought",
						Text: "Let's implement exact nanosecond refill arithmetic and cover boundary bursts in rate_test.go.",
					},
					{
						ID:       "ed_clean_1",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"internal/limiter/rate.go","Target":"// TODO: handle burst zero","Replacement":"if burst <= 0 {\n\treturn ErrInvalidBurst\n}"}`,
					},
					{
						ID:       "ed_clean_2",
						Kind:     "tool_call",
						ToolName: "edit_file",
						Args:     `{"Path":"internal/limiter/rate_test.go","Target":"","Replacement":"func TestInvalidBurst(t *testing.T) {\n\tif err := Validate(0); err == nil { t.Fatal(\"want error\") }\n}"}`,
					},
				},
				Commands: []marketplace.SnapshotCommand{
					{Seq: 1, Command: "go test ./internal/limiter/...", ExitCode: intPtr(0)},
				},
			},
		},
	}

	gen := NewGenerator(VertexConfig{
		ProjectID: "step23-test",
		Endpoint:  vertexMock.URL,
		APIKey:    "test-key",
	})
	res, err := gen.Generate(context.Background(), snap)
	if err != nil {
		t.Fatalf("Generate clean: %v", err)
	}
	if res.Structured.Score != 100 || res.Structured.Verdict != VerdictClean {
		t.Fatalf("expected 100/100 Clean verdict, got %d %q", res.Structured.Score, res.Structured.Verdict)
	}
	if res.Structured.Metrics.DebtPaidDownCount < 1 {
		t.Fatalf("expected DebtPaidDownCount >= 1 for removed TODO, got %d", res.Structured.Metrics.DebtPaidDownCount)
	}
	if !strings.Contains(res.Structured.TLDR, "Clean implementation of token bucket rate limiter") {
		t.Fatalf("expected Vertex-enriched TLDR, got %q", res.Structured.TLDR)
	}
}
