package lastlook

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/server/internal/marketplace"
)

func TestLastLookBYOKProviders(t *testing.T) {
	sampleLastLookJSON := `{
		"score": 92,
		"verdict": "Safe to merge",
		"verdict_reason": "All unit tests ran and passed with clean diff.",
		"tldr": "Added clean self-host auth and verified tests.",
		"diff_triage": [{"tier":"must_read","file":"auth.go","action":"modified","summary":"Added OIDC","rationale":"Core auth","lines_added":20,"lines_removed":2}],
		"what_lastlook_caught": [{"severity":"verified","category":"Verification","title":"Tests passed","evidence":"go test passed","step_ref":""}],
		"visual_proof": [],
		"diagram": {"title":"Diagram","caption":"Auth flow","mermaid":"flowchart LR\n  A[User] --> B[OIDC]","nodes":[{"id":"A","label":"User","kind":"actor"},{"id":"B","label":"OIDC","kind":"verified"}],"edges":[{"from":"A","to":"B"}]},
		"code_changes": [{"file":"auth.go","action":"modified","tier":"must_read","summary":"Added OIDC"}],
		"walkthrough": [{"phase":"Verify","summary":"Ran go test","outcome":"passed"}],
		"background": "Self-hosted login.",
		"decisions": [{"decision":"Use PKCE","alternative_considered":"Implicit","why_chosen":"Safer","evidence":"auth.go"}]
	}`

	snap := marketplace.SessionSnapshotV1{
		SessionID: "sess-byok-1",
		Title:     "Add self-host OIDC",
		GitRepo:   "23Step/23step",
		GitBranch: "feat/oidc",
		RunCount:  1,
		StepCount: 3,
		Runs: []marketplace.SnapshotRun{
			{
				RunID:  "run-1",
				Prompt: "Implement generic OIDC login",
				Commands: []marketplace.SnapshotCommand{
					{Command: "go test ./...", ExitCode: intPtr(0)},
				},
			},
		},
	}

	t.Run("gemini", func(t *testing.T) {
		var gotAPIKey, gotPath string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAPIKey = r.Header.Get("x-goog-api-key")
			gotPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []any{
					map[string]any{
						"content": map[string]any{
							"parts": []any{map[string]any{"text": sampleLastLookJSON}},
						},
					},
				},
				"usageMetadata": map[string]any{"promptTokenCount": 120, "candidatesTokenCount": 80},
			})
		}))
		defer ts.Close()

		gen := NewGenerator(VertexConfig{
			Provider:   ProviderGemini,
			APIKey:     "AIza-test-key",
			Model:      "gemini-2.5-flash",
			BaseURL:    ts.URL,
			HTTPClient: ts.Client(),
		})
		res, err := gen.Generate(context.Background(), snap)
		if err != nil {
			t.Fatalf("Generate gemini: %v", err)
		}
		if gotAPIKey != "AIza-test-key" || !strings.Contains(gotPath, "/v1beta/models/gemini-2.5-flash:generateContent") {
			t.Fatalf("unexpected gemini request: key=%q path=%q", gotAPIKey, gotPath)
		}
		if res.VertexModel != "byok/gemini:gemini-2.5-flash" || res.InputTokens != 120 || res.OutputTokens != 80 {
			t.Fatalf("unexpected gemini result metadata: %+v", res)
		}
		if !strings.Contains(res.Structured.TLDR, "self-host auth") {
			t.Fatalf("expected AI TLDR, got %q", res.Structured.TLDR)
		}
	})

	t.Run("openai", func(t *testing.T) {
		var gotAuth, gotPath string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			gotPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{"content": sampleLastLookJSON},
					},
				},
				"usage": map[string]any{"prompt_tokens": 200, "completion_tokens": 95},
			})
		}))
		defer ts.Close()

		gen := NewGenerator(VertexConfig{
			Provider:   ProviderOpenAI,
			APIKey:     "sk-test-openai",
			Model:      "gpt-4o-mini",
			BaseURL:    ts.URL + "/v1",
			HTTPClient: ts.Client(),
		})
		res, err := gen.Generate(context.Background(), snap)
		if err != nil {
			t.Fatalf("Generate openai: %v", err)
		}
		if gotAuth != "Bearer sk-test-openai" || gotPath != "/v1/chat/completions" {
			t.Fatalf("unexpected openai request: auth=%q path=%q", gotAuth, gotPath)
		}
		if res.VertexModel != "byok/openai:gpt-4o-mini" || res.InputTokens != 200 || res.OutputTokens != 95 {
			t.Fatalf("unexpected openai result: %+v", res)
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		var gotKey, gotVer, gotPath string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotKey = r.Header.Get("x-api-key")
			gotVer = r.Header.Get("anthropic-version")
			gotPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []any{
					map[string]any{"type": "text", "text": "```json\n" + sampleLastLookJSON + "\n```"},
				},
				"usage": map[string]any{"input_tokens": 310, "output_tokens": 140},
			})
		}))
		defer ts.Close()

		gen := NewGenerator(VertexConfig{
			Provider:   ProviderAnthropic,
			APIKey:     "sk-ant-test",
			Model:      "claude-sonnet-4-5",
			BaseURL:    ts.URL,
			HTTPClient: ts.Client(),
		})
		res, err := gen.Generate(context.Background(), snap)
		if err != nil {
			t.Fatalf("Generate anthropic: %v", err)
		}
		if gotKey != "sk-ant-test" || gotVer != "2023-06-01" || gotPath != "/v1/messages" {
			t.Fatalf("unexpected anthropic request: key=%q ver=%q path=%q", gotKey, gotVer, gotPath)
		}
		if res.VertexModel != "byok/anthropic:claude-sonnet-4-5" || res.InputTokens != 310 || res.OutputTokens != 140 {
			t.Fatalf("unexpected anthropic result: %+v", res)
		}
	})
}

func intPtr(v int) *int { return &v }
