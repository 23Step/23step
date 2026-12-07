package lastlook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/reviewkit"
)

const (
	ProviderVertex           = "vertex"
	ProviderGemini           = "gemini"
	ProviderOpenAI           = "openai"
	ProviderOpenAICompatible = "openai_compatible"
	ProviderAnthropic        = "anthropic"

	DefaultBYOKGeminiModel    = "gemini-2.5-flash"
	DefaultBYOKOpenAIModel    = "gpt-4o-mini"
	DefaultBYOKAnthropicModel = "claude-sonnet-4-5"
)

func normalizeProvider(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "vertex", "vertex_ai", "vertexai":
		return ProviderVertex
	case "gemini", "google", "google_ai", "aistudio":
		return ProviderGemini
	case "openai":
		return ProviderOpenAI
	case "openai_compatible", "openai-compatible", "ollama", "vllm", "litellm", "openrouter":
		return ProviderOpenAICompatible
	case "anthropic", "claude":
		return ProviderAnthropic
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func (g *Generator) isBYOKConfigured() bool {
	p := normalizeProvider(g.cfg.Provider)
	switch p {
	case ProviderGemini, ProviderOpenAI, ProviderAnthropic:
		return strings.TrimSpace(g.cfg.APIKey) != "" || strings.TrimSpace(g.cfg.BaseURL) != "" || strings.TrimSpace(g.cfg.Endpoint) != ""
	case ProviderOpenAICompatible:
		return strings.TrimSpace(g.cfg.BaseURL) != "" || strings.TrimSpace(g.cfg.Endpoint) != ""
	default:
		return false
	}
}

func (g *Generator) byokHTTPClient(depth string) *http.Client {
	if g.cfg.HTTPClient != nil {
		return g.cfg.HTTPClient
	}
	timeout := 60 * time.Second
	if strings.EqualFold(strings.TrimSpace(depth), "deep") {
		timeout = 120 * time.Second
	}
	return &http.Client{Timeout: timeout}
}

func (g *Generator) byokModel(provider, depth string) string {
	isDeep := strings.EqualFold(strings.TrimSpace(depth), "deep")
	if isDeep && strings.TrimSpace(g.cfg.DeepModel) != "" && g.cfg.DeepModel != DefaultDeepVertexModel {
		return strings.TrimSpace(g.cfg.DeepModel)
	}
	if strings.TrimSpace(g.cfg.Model) != "" && g.cfg.Model != DefaultVertexModel {
		return strings.TrimSpace(g.cfg.Model)
	}
	switch provider {
	case ProviderGemini:
		return DefaultBYOKGeminiModel
	case ProviderAnthropic:
		return DefaultBYOKAnthropicModel
	default:
		return DefaultBYOKOpenAIModel
	}
}

func buildLastLookSystemPromptAndDigest(snap marketplace.SessionSnapshotV1, sig extractedSignals, baseline StructuredLastLook) (string, string) {
	digestBytes, _ := json.Marshal(map[string]any{
		"session_id":       snap.SessionID,
		"title":            snap.Title,
		"git_repo":         snap.GitRepo,
		"git_branch":       snap.GitBranch,
		"harness":          snap.Harness,
		"model":            snap.Model,
		"run_count":        snap.RunCount,
		"step_count":       snap.StepCount,
		"screenshot_count": snap.ScreenshotCount,
		"error_count":      snap.ErrorCount,
		"total_tokens":     snap.TotalTokens,
		"prompts":          sig.prompts,
		"diff_triage":      sig.triage,
		"code_changes":     capCodeChanges(sig.codeChanges, 15),
		"breaking_items":   sig.breakingItems,
		"shortcut_items":   sig.shortcutItems,
		"struggle_files":   sig.struggleFiles,
		"baseline_score":   baseline.Score,
		"baseline_verdict": baseline.Verdict,
		"test_commands":    sig.testCommands,
		"failed_commands":  sig.failedCommands,
		"risky_commands":   sig.riskyCommands,
		"mid_session_errs": sig.midSessionErrors,
		"run_matrix":       sig.runRows,
	})

	sysPrompt := `You are LastLook, a principal-engineer code & session review intelligence built into 23step.
Using ONLY the provided 23step session telemetry and visual keyframes (never assume access to external git repositories), synthesize a sharp, reviewer-grade StructuredLastLook JSON object.
Rules:
1. Be direct and high-signal: set verdict to one of "Safe to merge", "Review carefully", "Needs verification", or "Blocked / failed", and score to an integer 10..99.
2. Section 2 is "What LastLook Flagged" (JSON array what_lastlook_caught of objects, NEVER strings): audit unverified surfaces, whether tests were run and passed, whether existing tests were weakened, any risky shell commands, and any mid-session errors or retries.
3. Section 3 is "Decisions" (JSON array decisions of objects, NEVER strings) and Section 7 is "Background" (background string + walkthrough array of objects): keep key engineering trade-offs in decisions and session context in background.
4. Section 5 is titled "Diagram" (never "Diagram or Change Diagram"): populate diagram.mermaid (valid flowchart LR) AND diagram.nodes + diagram.edges.
5. Output strict JSON matching this exact schema (use empty arrays [] when a list has no items):
{
  "score": 85,
  "verdict": "Safe to merge | Review carefully | Needs verification | Blocked / failed",
  "verdict_reason": "Concise 1-sentence reason for the verdict",
  "tldr": "2-3 sentence executive summary for the reviewer",
  "diff_triage": [{"tier": "must_read | skim | skip_boilerplate", "file": "path/to/file", "action": "added | modified | deleted", "summary": "what changed", "rationale": "why reviewer should read or skim", "lines_added": 10, "lines_removed": 2}],
  "what_lastlook_caught": [{"severity": "high | medium | low | verified", "category": "Unverified Surface | Test Integrity | Command Audit | Mid-Session Regression | Verification", "title": "short finding title", "evidence": "grounded detail from telemetry", "step_ref": ""}],
  "visual_proof": [{"run_id": "", "seq": 1, "label": "screen label", "observation": "what the screenshot verifies"}],
  "diagram": {"title": "Diagram", "caption": "short caption", "mermaid": "flowchart LR\n  A[Start] --> B[End]", "nodes": [{"id": "A", "label": "Start", "sublabel": "", "kind": "actor | changed | verified | warning | service"}], "edges": [{"from": "A", "to": "B", "label": ""}]},
  "code_changes": [{"file": "path/to/file", "action": "added | modified | deleted", "tier": "must_read | skim | skip_boilerplate", "summary": "concise summary"}],
  "walkthrough": [{"phase": "Phase name", "summary": "what happened", "outcome": "passed | failed | info", "step_ref": ""}],
  "background": "Concise context explaining the goal and starting state",
  "decisions": [{"decision": "what was decided", "alternative_considered": "other option", "why_chosen": "trade-off rationale", "evidence": "grounded evidence"}]
}` + "\n" + reviewkit.UntrustedSystemNote

	userText := "23step Completed Session Telemetry Digest:\n" + reviewkit.WrapUntrusted(string(digestBytes))
	return sysPrompt, userText
}

func parseStructuredLastLookJSON(rawText, modelLabel string, inTok, outTok int64) (GenerationResult, error) {
	jsonText := strings.TrimSpace(rawText)
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	jsonText = strings.TrimSpace(jsonText)
	// Handle models that wrap JSON in prose by extracting the outermost object if needed.
	if !strings.HasPrefix(jsonText, "{") {
		if start := strings.IndexByte(jsonText, '{'); start >= 0 {
			if end := strings.LastIndexByte(jsonText, '}'); end > start {
				jsonText = jsonText[start : end+1]
			}
		}
	}
	var sc StructuredLastLook
	if err := json.Unmarshal([]byte(jsonText), &sc); err != nil {
		return GenerationResult{}, err
	}
	return GenerationResult{
		Structured:   sc,
		VertexModel:  modelLabel,
		InputTokens:  inTok,
		OutputTokens: outTok,
	}, nil
}

func (g *Generator) callBYOK(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	sig extractedSignals,
	baseline StructuredLastLook,
) (GenerationResult, error) {
	provider := normalizeProvider(g.cfg.Provider)
	switch provider {
	case ProviderGemini:
		return g.callBYOKGemini(ctx, snap, sig, baseline)
	case ProviderOpenAI, ProviderOpenAICompatible:
		return g.callBYOKOpenAI(ctx, provider, snap, sig, baseline)
	case ProviderAnthropic:
		return g.callBYOKAnthropic(ctx, snap, sig, baseline)
	default:
		return GenerationResult{}, fmt.Errorf("unsupported BYOK LLM provider %q", g.cfg.Provider)
	}
}

func (g *Generator) callBYOKGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	sig extractedSignals,
	baseline StructuredLastLook,
) (GenerationResult, error) {
	model := g.byokModel(ProviderGemini, snap.AnalysisDepth)
	base := strings.TrimRight(nonEmpty(strings.TrimSpace(g.cfg.BaseURL), strings.TrimSpace(g.cfg.Endpoint)), "/")
	if base == "" {
		base = "https://generativelanguage.googleapis.com"
	}
	endpointURL := fmt.Sprintf("%s/v1beta/models/%s:generateContent", base, model)
	sysPrompt, userText := buildLastLookSystemPromptAndDigest(snap, sig, baseline)
	parts := []map[string]any{{"text": userText}}
	for i, kf := range snap.Keyframes {
		if kf.JPEGBase64 == "" || i >= 4 {
			continue
		}
		parts = append(parts,
			map[string]any{"text": fmt.Sprintf("Keyframe #%d (run=%s seq=%d caption=%q url=%q):", i+1, kf.RunID, kf.Seq, kf.Caption, kf.URL)},
			map[string]any{"inlineData": map[string]any{"mimeType": "image/jpeg", "data": kf.JPEGBase64}},
		)
	}
	reqPayload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{"role": "user", "parts": parts},
		},
		"generationConfig": map[string]any{
			"responseMimeType": "application/json",
			"maxOutputTokens":  6144,
			"temperature":      0.15,
		},
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return GenerationResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return GenerationResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(g.cfg.APIKey); key != "" {
		req.Header.Set("x-goog-api-key", key)
	}
	resp, err := g.byokHTTPClient(snap.AnalysisDepth).Do(req)
	if err != nil {
		return GenerationResult{}, err
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return GenerationResult{}, fmt.Errorf("gemini api http %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return GenerationResult{}, err
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return GenerationResult{}, fmt.Errorf("gemini api returned empty candidates")
	}
	var jsonText string
	for _, pt := range parsed.Candidates[0].Content.Parts {
		if !pt.Thought && strings.TrimSpace(pt.Text) != "" {
			jsonText = strings.TrimSpace(pt.Text)
		}
	}
	if jsonText == "" {
		jsonText = strings.TrimSpace(parsed.Candidates[0].Content.Parts[len(parsed.Candidates[0].Content.Parts)-1].Text)
	}
	return parseStructuredLastLookJSON(
		jsonText,
		"byok/gemini:"+model,
		parsed.UsageMetadata.PromptTokenCount,
		parsed.UsageMetadata.CandidatesTokenCount+parsed.UsageMetadata.ThoughtsTokenCount,
	)
}

func (g *Generator) callBYOKOpenAI(
	ctx context.Context,
	provider string,
	snap marketplace.SessionSnapshotV1,
	sig extractedSignals,
	baseline StructuredLastLook,
) (GenerationResult, error) {
	model := g.byokModel(provider, snap.AnalysisDepth)
	base := strings.TrimRight(nonEmpty(strings.TrimSpace(g.cfg.BaseURL), strings.TrimSpace(g.cfg.Endpoint)), "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	endpointURL := base + "/chat/completions"
	if strings.HasSuffix(base, "/chat/completions") {
		endpointURL = base
	}
	sysPrompt, userText := buildLastLookSystemPromptAndDigest(snap, sig, baseline)
	userContent := []map[string]any{
		{"type": "text", "text": userText},
	}
	for i, kf := range snap.Keyframes {
		if kf.JPEGBase64 == "" || i >= 4 {
			continue
		}
		userContent = append(userContent,
			map[string]any{"type": "text", "text": fmt.Sprintf("Keyframe #%d (run=%s seq=%d caption=%q url=%q):", i+1, kf.RunID, kf.Seq, kf.Caption, kf.URL)},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64," + kf.JPEGBase64, "detail": "low"}},
		)
	}
	reqPayload := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userContent},
		},
		"response_format": map[string]any{"type": "json_object"},
		"temperature":     0.15,
		"max_tokens":      6144,
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return GenerationResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return GenerationResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(g.cfg.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := g.byokHTTPClient(snap.AnalysisDepth).Do(req)
	if err != nil {
		return GenerationResult{}, err
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return GenerationResult{}, fmt.Errorf("openai api http %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return GenerationResult{}, err
	}
	if len(parsed.Choices) == 0 || strings.TrimSpace(parsed.Choices[0].Message.Content) == "" {
		return GenerationResult{}, fmt.Errorf("openai api returned empty choices")
	}
	return parseStructuredLastLookJSON(
		parsed.Choices[0].Message.Content,
		"byok/"+provider+":"+model,
		parsed.Usage.PromptTokens,
		parsed.Usage.CompletionTokens,
	)
}

func (g *Generator) callBYOKAnthropic(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	sig extractedSignals,
	baseline StructuredLastLook,
) (GenerationResult, error) {
	model := g.byokModel(ProviderAnthropic, snap.AnalysisDepth)
	base := strings.TrimRight(nonEmpty(strings.TrimSpace(g.cfg.BaseURL), strings.TrimSpace(g.cfg.Endpoint)), "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	endpointURL := base + "/v1/messages"
	if strings.HasSuffix(base, "/v1/messages") {
		endpointURL = base
	}
	sysPrompt, userText := buildLastLookSystemPromptAndDigest(snap, sig, baseline)
	content := []map[string]any{
		{"type": "text", "text": userText},
	}
	for i, kf := range snap.Keyframes {
		if kf.JPEGBase64 == "" || i >= 4 {
			continue
		}
		content = append(content,
			map[string]any{"type": "text", "text": fmt.Sprintf("Keyframe #%d (run=%s seq=%d caption=%q url=%q):", i+1, kf.RunID, kf.Seq, kf.Caption, kf.URL)},
			map[string]any{
				"type": "image",
				"source": map[string]any{
					"type":       "base64",
					"media_type": "image/jpeg",
					"data":       kf.JPEGBase64,
				},
			},
		)
	}
	reqPayload := map[string]any{
		"model":       model,
		"max_tokens":  6144,
		"temperature": 0.15,
		"system":      sysPrompt,
		"messages": []map[string]any{
			{"role": "user", "content": content},
		},
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return GenerationResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return GenerationResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if key := strings.TrimSpace(g.cfg.APIKey); key != "" {
		req.Header.Set("x-api-key", key)
	}
	resp, err := g.byokHTTPClient(snap.AnalysisDepth).Do(req)
	if err != nil {
		return GenerationResult{}, err
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return GenerationResult{}, fmt.Errorf("anthropic api http %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return GenerationResult{}, err
	}
	var jsonText string
	for _, blk := range parsed.Content {
		if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
			jsonText = strings.TrimSpace(blk.Text)
			break
		}
	}
	if jsonText == "" {
		return GenerationResult{}, fmt.Errorf("anthropic api returned empty content")
	}
	return parseStructuredLastLookJSON(
		jsonText,
		"byok/anthropic:"+model,
		parsed.Usage.InputTokens,
		parsed.Usage.OutputTokens,
	)
}
