package api

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestNormalizeAndResolveThinkingLevelAcrossHarnesses(t *testing.T) {
	normCases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"xhigh", "high"},
		{"XHIGH", "high"},
		{"extra-high", "high"},
		{"Extra High", "high"},
		{"REASONING_EFFORT_XHIGH", "high"},
		{"max", "high"},
		{"ultrathink", "high"},
		{"high", "high"},
		{"medium", "medium"},
		{"med", "medium"},
		{"auto", "medium"},
		{"adaptive", "medium"},
		{"low", "low"},
		{"minimal", "low"},
		{"min", "low"},
		{"none", "low"},
		{"off", "low"},
		{"disabled", "low"},
		{"no-thinking", "low"},
		{"thinking_off", "low"},
		{"0", "low"},
		{"1", "low"},
		{"2", "medium"},
		{"3", "high"},
		{"4", "high"},
		{"gemini", ""},
		{"allow", ""},
		{"gpt-4", ""},
	}
	for _, tc := range normCases {
		if got := normalizeThinkingLevel(tc.raw); got != tc.want {
			t.Errorf("normalizeThinkingLevel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	resolveCases := []struct {
		name         string
		explicit     string
		model        string
		thoughtCount int
		thoughtRunes int
		outTokens    int64
		wantLevel    string
		wantLabel    string
	}{
		{"agy neon xhigh", "", "gemini-4-neon-xhigh", 0, 0, 0, "high", "High"},
		{"agy neon display extra high", "", "Gemini 4 Neon Extra High", 0, 0, 0, "high", "High"},
		{"agy neon display parens xhigh", "", "Gemini 4 Neon (XHigh)", 0, 0, 0, "high", "High"},
		{"agy hydrogen tiered high", "", "gemini-4-hydrogen-tiered-high", 0, 0, 0, "high", "High"},
		{"agy carbon medium stays medium", "", "gemini-4-carbon-medium", 12, 9000, 9000, "medium", "Medium"},
		{"agy carbon low stays low", "", "gemini-4-carbon-low", 12, 9000, 9000, "low", "Low"},
		{"agy carbon minimal", "", "gemini-4-carbon-minimal", 0, 0, 0, "low", "Low"},
		{"agy carbon none", "", "gemini-4-carbon-none", 0, 0, 0, "low", "Low"},
		{"claude opus default high", "", "claude-opus-5-5", 0, 0, 0, "high", "High"},
		{"claude opus explicit medium", "medium", "claude-opus-5-5", 8, 5000, 6000, "medium", "Medium"},
		{"claude opus explicit low", "low", "claude-opus-5-5", 8, 5000, 6000, "low", "Low"},
		{"claude opus explicit max", "max", "claude-opus-5-5", 0, 0, 0, "high", "High"},
		{"claude opus slug medium", "", "claude-opus-5-5-medium", 0, 0, 0, "medium", "Medium"},
		{"claude opus slug low", "", "Claude Opus 4.6 (Low)", 0, 0, 0, "low", "Low"},
		{"claude sonnet explicit xhigh", "xhigh", "claude-sonnet-4-6", 0, 0, 0, "high", "High"},
		{"claude sonnet slug max", "", "claude-sonnet-4-6-max", 0, 0, 0, "high", "High"},
		{"codex gpt-6-luna explicit xhigh", "xhigh", "gpt-6-luna", 0, 0, 0, "high", "High"},
		{"codex gpt-6-luna explicit low", "low", "gpt-6-luna", 10, 5000, 5000, "low", "Low"},
		{"codex gpt-6-luna explicit minimal", "minimal", "gpt-6-luna", 0, 0, 0, "low", "Low"},
		{"codex slug xhigh", "", "gpt-5.2-codex-xhigh", 0, 0, 0, "high", "High"},
		{"codex slug max-medium", "", "gpt-5.1-codex-max-medium", 0, 0, 0, "medium", "Medium"},
		{"codex slug max-low", "", "gpt-5.1-codex-max-low", 0, 0, 0, "low", "Low"},
		{"codex mini-high", "", "gpt-5.1-codex-mini-high", 0, 0, 0, "high", "High"},
		{"o3-mini-low", "", "o3-mini-low", 0, 0, 0, "low", "Low"},
		{"o4-mini-medium", "", "o4-mini-medium", 0, 0, 0, "medium", "Medium"},
		{"grok xhigh fast", "", "grok-4.7-xhigh-fast", 0, 0, 0, "high", "High"},
		{"deepseek-chat medium", "", "deepseek-chat", 0, 0, 0, "medium", "Medium"},
		{"deepseek-r1 high", "", "deepseek-r1", 0, 0, 0, "high", "High"},
		{"prefix med-palm ignored", "", "med-palm-2", 6, 3000, 5000, "high", "High"},
		{"no-thinking low", "", "qwen-3-no-thinking", 0, 0, 0, "low", "Low"},
	}
	for _, tc := range resolveCases {
		t.Run(tc.name, func(t *testing.T) {
			gotLvl, gotLbl := resolveThinkingLevel(tc.explicit, tc.model, tc.thoughtCount, tc.thoughtRunes, tc.outTokens)
			if gotLvl != tc.wantLevel || gotLbl != tc.wantLabel {
				t.Fatalf("resolveThinkingLevel(%q, %q, %d, %d, %d) = (%q, %q), want (%q, %q)",
					tc.explicit, tc.model, tc.thoughtCount, tc.thoughtRunes, tc.outTokens,
					gotLvl, gotLbl, tc.wantLevel, tc.wantLabel)
			}
		})
	}
}

func TestLiveSnapshotThinkingLevelOTLPReconcileAndBundledHook(t *testing.T) {
	ts := newTestServer(t)

	getAgent := func(runID string) LiveAgent {
		t.Helper()
		res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
		var snap struct {
			Agents []LiveAgent `json:"agents"`
		}
		if err := decodeJSON(t, res, &snap); err != nil {
			t.Fatal(err)
		}
		for _, a := range snap.Agents {
			if a.RunID == runID {
				return a
			}
		}
		t.Fatalf("run %s not found in live snapshot (%d agents)", runID, len(snap.Agents))
		return LiveAgent{}
	}

	// 1. OTLP span with model=gemini-4-neon-xhigh and NO explicit effort attribute -> high/High.
	var neonCreated contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Neon XHigh","prompt":"Check thinking"}`), &neonCreated); err != nil {
		t.Fatal(err)
	}
	nowNS := uint64(time.Now().UnixNano())
	otlpReq := &colltrace.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "step23.run_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: neonCreated.RunID}}},
				},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					SpanId:            []byte{9, 8, 7, 6, 5, 4, 3, 2},
					Name:              "gen_ai.client.hook.UserPromptSubmit",
					StartTimeUnixNano: nowNS,
					EndTimeUnixNano:   nowNS + 1000,
					Attributes: []*commonpb.KeyValue{
						{Key: "gen_ai.client.hook.event", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "UserPromptSubmit"}}},
						{Key: "gen_ai.request.model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-4-neon-xhigh"}}},
						{Key: "gen_ai.input.messages", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Check thinking"}}},
					},
				}},
			}},
		}},
	}
	rawOTLP, err := protojson.Marshal(otlpReq)
	if err != nil {
		t.Fatal(err)
	}
	otlpRes := authed(t, ts, http.MethodPost, "/v1/traces", string(rawOTLP))
	readBody(t, otlpRes)
	if otlpRes.StatusCode != http.StatusOK {
		t.Fatalf("otlp %d", otlpRes.StatusCode)
	}
	if a := getAgent(neonCreated.RunID); a.ThinkingLevel != "high" || a.ThinkingLabel != "High" {
		t.Fatalf("expected gemini-4-neon-xhigh -> high/High, got %q/%q", a.ThinkingLevel, a.ThinkingLabel)
	}

	// 2. Reconcile endpoint captures thinking_level for Claude Opus medium and Codex xhigh.
	nowISO := time.Now().UTC().Format(time.RFC3339)
	const claudeRecID = "11111111-1111-4111-8111-111111111111"
	const codexRecID = "22222222-2222-4222-8222-222222222222"
	recBody := `{
		"hostname": "devbox",
		"sessions": [
			{
				"harness": "claude",
				"session_id": "claude-agent-rec-think-1",
				"conversation_id": "rec-think-1",
				"create_missing_runs": true,
				"runs": [{
					"run_id": "` + claudeRecID + `",
					"prompt": "Claude medium reconcile",
					"created_at": "` + nowISO + `",
					"model": "claude-opus-5-5",
					"thinking_level": "medium",
					"create_if_missing": true
				}]
			},
			{
				"harness": "codex",
				"session_id": "codex-agent-rec-think-2",
				"conversation_id": "rec-think-2",
				"create_missing_runs": true,
				"runs": [{
					"run_id": "` + codexRecID + `",
					"prompt": "Codex xhigh reconcile",
					"created_at": "` + nowISO + `",
					"model": "gpt-6-luna",
					"thinking_level": "xhigh",
					"create_if_missing": true
				}]
			}
		]
	}`
	recRes := authed(t, ts, http.MethodPost, "/runs/reconcile", recBody)
	recOut := readBody(t, recRes)
	if recRes.StatusCode != http.StatusOK {
		t.Fatalf("reconcile %d: %s", recRes.StatusCode, recOut)
	}
	getAgentBySession := func(sessionID string) LiveAgent {
		t.Helper()
		res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", testOwner)
		var snap struct {
			Agents []LiveAgent `json:"agents"`
		}
		if err := decodeJSON(t, res, &snap); err != nil {
			t.Fatal(err)
		}
		for _, a := range snap.Agents {
			if a.SessionID == sessionID {
				return a
			}
		}
		t.Fatalf("session %s not found in live snapshot (%d agents)", sessionID, len(snap.Agents))
		return LiveAgent{}
	}
	if a := getAgentBySession("claude-agent-rec-think-1"); a.ThinkingLevel != "medium" || a.ThinkingLabel != "Medium" {
		t.Fatalf("expected reconciled claude-opus-5-5 medium -> medium/Medium, got %q/%q", a.ThinkingLevel, a.ThinkingLabel)
	}
	if a := getAgentBySession("codex-agent-rec-think-2"); a.ThinkingLevel != "high" || a.ThinkingLabel != "High" {
		t.Fatalf("expected reconciled codex gpt-6-luna xhigh -> high/High, got %q/%q", a.ThinkingLevel, a.ThinkingLabel)
	}

	// 3. Bundled .agents/hooks/step23_otel.py emits effort for Antigravity, Claude, and Codex.
	hookScript, err := filepath.Abs(filepath.Join("..", "..", "..", ".agents", "hooks", "step23_otel.py"))
	if err != nil {
		t.Fatal(err)
	}
	td := t.TempDir()
	claudeTP := filepath.Join(td, "claude.jsonl")
	claudeLines := strings.Join([]string{
		`{"type":"user","timestamp":"` + nowISO + `","message":{"role":"user","content":"Check claude effort"}}`,
		`{"type":"assistant","timestamp":"` + nowISO + `","effort":"medium","perTurnEffort":"medium","message":{"id":"cm1","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"Checking"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(claudeTP, []byte(claudeLines), 0o600); err != nil {
		t.Fatal(err)
	}
	codexTP := filepath.Join(td, "codex.jsonl")
	codexLines := strings.Join([]string{
		`{"type":"turn_context","timestamp":"` + nowISO + `","payload":{"model":"gpt-6-luna","effort":"xhigh"}}`,
		`{"type":"event_msg","timestamp":"` + nowISO + `","payload":{"type":"user_message","message":"Check codex effort"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(codexTP, []byte(codexLines), 0o600); err != nil {
		t.Fatal(err)
	}

	runHook := func(harnessFlag string, payload map[string]any) {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		args := []string{hookScript}
		if harnessFlag != "" {
			args = append(args, harnessFlag)
		}
		cmd := exec.Command("python3", args...)
		cmd.Stdin = strings.NewReader(string(b))
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + td,
			"STEP23_STATE_ROOT=" + td,
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=3",
			"STEP23_BATCH_WINDOW_SEC=0",
			"STEP23_DISABLE_BG_WATCHER=1",
			"STEP23_DISABLE_RECONCILER=1",
			"STEP23_EAGER_DAEMON=0",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}

	var clHookRun, cxHookRun contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"CL Hook","prompt":"Check claude effort"}`), &clHookRun); err != nil {
		t.Fatal(err)
	}
	runHook("--claude", map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      "cl-hook-s1",
		"run_id":          clHookRun.RunID,
		"transcript_path": claudeTP,
		"tool_name":       "Read",
		"tool_input":      map[string]any{"file_path": "main.go"},
	})
	if a := getAgent(clHookRun.RunID); a.ThinkingLevel != "medium" || a.ThinkingLabel != "Medium" {
		t.Fatalf("bundled hook claude opus perTurnEffort=medium: got %q/%q", a.ThinkingLevel, a.ThinkingLabel)
	}

	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"CX Hook","prompt":"Check codex effort"}`), &cxHookRun); err != nil {
		t.Fatal(err)
	}
	runHook("--codex", map[string]any{
		"hook_event_name": "UserPromptSubmit",
		"session_id":      "cx-hook-s1",
		"run_id":          cxHookRun.RunID,
		"transcript_path": codexTP,
		"prompt":          "Check codex effort",
	})
	if a := getAgent(cxHookRun.RunID); a.ThinkingLevel != "high" || a.ThinkingLabel != "High" {
		t.Fatalf("bundled hook codex turn_context effort=xhigh: got %q/%q", a.ThinkingLevel, a.ThinkingLabel)
	}
}
