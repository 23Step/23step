//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/23Step/23step/server/internal/reviewkit"
	"github.com/23Step/23step/server/internal/tenant"
	"golang.org/x/oauth2/google"
)

const (
	// DefaultEmbedModel is Vertex AI's low-cost code+English embedding model ($0.10/1M tokens, 768 dims).
	DefaultEmbedModel = "text-embedding-005"
	// DefaultAskModel is the fast synthesis model for grounded Team Brain Q&A.
	DefaultAskModel = "gemini-4-hydrogen"
	// DefaultEmbedLocation is used when VertexLocation is "global", because Vertex
	// text embedding models serve from regional endpoints.
	DefaultEmbedLocation = "us-central1"
	// LocalEmbedModelLabel identifies the deterministic zero-config fallback embedder.
	LocalEmbedModelLabel = "local-semantic-768"
)

// VertexConfig configures Vertex AI embedding generation and grounded RAG synthesis.
type VertexConfig struct {
	ProjectID          string
	Location           string // for Gemini :generateContent ("global" default)
	EmbedLocation      string // for Vertex :predict embeddings ("us-central1" default when Location is "global")
	EmbedModel         string // defaults to text-embedding-005 (also supports gemini-embedding-001)
	AskModel           string // defaults to gemini-4-hydrogen
	Endpoint           string // optional override for Gemini :generateContent (tests / proxy)
	EmbedEndpoint      string // optional override for Vertex :predict embeddings (defaults to Endpoint if set)
	DisableRemoteEmbed bool   // force deterministic local embeddings even when ProjectID/Endpoint are set
	APIKey             string // optional bearer token override (tests)
	HTTPClient         *http.Client
}

// Embedder handles Vertex AI vector embeddings (with deterministic local fallback)
// and grounded RAG answer synthesis.
type Embedder struct {
	cfg VertexConfig
}

func NewEmbedder(cfg VertexConfig) *Embedder {
	if strings.TrimSpace(cfg.Location) == "" {
		cfg.Location = "global"
	}
	if strings.TrimSpace(cfg.EmbedLocation) == "" {
		if strings.EqualFold(cfg.Location, "global") {
			cfg.EmbedLocation = DefaultEmbedLocation
		} else {
			cfg.EmbedLocation = cfg.Location
		}
	}
	if strings.TrimSpace(cfg.EmbedModel) == "" {
		cfg.EmbedModel = DefaultEmbedModel
	}
	if strings.TrimSpace(cfg.AskModel) == "" {
		cfg.AskModel = DefaultAskModel
	}
	return &Embedder{cfg: cfg}
}

func (e *Embedder) remoteEmbedEnabled() bool {
	if e == nil || e.cfg.DisableRemoteEmbed {
		return false
	}
	return strings.TrimSpace(e.cfg.ProjectID) != "" ||
		strings.TrimSpace(e.cfg.EmbedEndpoint) != "" ||
		strings.TrimSpace(e.cfg.Endpoint) != ""
}

// ModelID returns the active embedding model identifier used for cache/hash keying.
func (e *Embedder) ModelID() string {
	if e.remoteEmbedEnabled() {
		return e.cfg.EmbedModel
	}
	return LocalEmbedModelLabel
}

// Embed returns normalized 768-dim vectors for texts along with the model name used.
// taskType should be "RETRIEVAL_DOCUMENT" when indexing or "RETRIEVAL_QUERY" when searching.
func (e *Embedder) Embed(ctx context.Context, taskType string, texts []string) ([][]float32, string, error) {
	if len(texts) == 0 {
		return nil, e.ModelID(), nil
	}
	if taskType == "" {
		taskType = "RETRIEVAL_DOCUMENT"
	}
	if e.remoteEmbedEnabled() {
		vecs, err := e.callVertexEmbed(ctx, taskType, texts)
		if err == nil && len(vecs) == len(texts) {
			return vecs, e.cfg.EmbedModel, nil
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = LocalEmbed(t)
	}
	return out, LocalEmbedModelLabel, nil
}

func (e *Embedder) authHeader(ctx context.Context, endpoint string) (string, error) {
	if tok := strings.TrimSpace(e.cfg.APIKey); tok != "" {
		return "Bearer " + tok, nil
	}
	if strings.HasPrefix(endpoint, "https://") {
		ts, err := google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return "", err
		}
		tok, err := ts.Token()
		if err != nil {
			return "", err
		}
		return "Bearer " + tok.AccessToken, nil
	}
	return "", nil
}

func (e *Embedder) httpClient(timeout time.Duration) *http.Client {
	if e != nil && e.cfg.HTTPClient != nil {
		return e.cfg.HTTPClient
	}
	return &http.Client{Timeout: timeout}
}

func (e *Embedder) callVertexEmbed(ctx context.Context, taskType string, texts []string) ([][]float32, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(e.cfg.EmbedEndpoint), "/")
	if endpoint == "" {
		endpoint = strings.TrimRight(strings.TrimSpace(e.cfg.Endpoint), "/")
	}
	if endpoint == "" {
		endpoint = fmt.Sprintf("https://%s-aiplatform.googleapis.com", e.cfg.EmbedLocation)
	}
	project := strings.TrimSpace(e.cfg.ProjectID)
	if project == "" {
		project = "step23-local"
	}
	url := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:predict",
		endpoint, project, e.cfg.EmbedLocation, e.cfg.EmbedModel)

	authHdr, err := e.authHeader(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	client := e.httpClient(25 * time.Second)

	const maxBatch = 16
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += maxBatch {
		end := start + maxBatch
		if end > len(texts) {
			end = len(texts)
		}
		batch := texts[start:end]
		instances := make([]map[string]any, len(batch))
		for i, txt := range batch {
			instances[i] = map[string]any{
				"content":   trimRunes(txt, 6000),
				"task_type": taskType,
			}
		}
		payload := map[string]any{
			"instances": instances,
			"parameters": map[string]any{
				"outputDimensionality": tenant.MemoryEmbedDim,
				"autoTruncate":         true,
			},
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if authHdr != "" {
			req.Header.Set("Authorization", authHdr)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("vertex embed http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var parsed struct {
			Predictions []struct {
				Embeddings struct {
					Values []float32 `json:"values"`
				} `json:"embeddings"`
			} `json:"predictions"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, err
		}
		if len(parsed.Predictions) != len(batch) {
			return nil, fmt.Errorf("vertex embed returned %d predictions for %d inputs", len(parsed.Predictions), len(batch))
		}
		for _, pred := range parsed.Predictions {
			vec := pred.Embeddings.Values
			if len(vec) > tenant.MemoryEmbedDim {
				vec = vec[:tenant.MemoryEmbedDim]
			}
			if len(vec) != tenant.MemoryEmbedDim {
				return nil, fmt.Errorf("vertex embed dim %d != %d", len(vec), tenant.MemoryEmbedDim)
			}
			normalizeL2(vec)
			out = append(out, vec)
		}
	}
	return out, nil
}

// SynthesizeAnswer produces a concise, citation-grounded answer over recalled memory chunks.
func (e *Embedder) SynthesizeAnswer(ctx context.Context, question string, hits []RecallHit) (answer, model string, inTok, outTok int64, err error) {
	if len(hits) == 0 {
		return "No matching sessions, runs, or plugin docs were found in the Shared Team Brain for this question. Try broadening your query or clicking Sync memory to index recent sessions.", "extractive", 0, 0, nil
	}
	if e != nil && (strings.TrimSpace(e.cfg.ProjectID) != "" || strings.TrimSpace(e.cfg.Endpoint) != "") {
		ans, usedModel, iTok, oTok, verr := e.callVertexAsk(ctx, question, hits)
		if verr == nil && strings.TrimSpace(ans) != "" {
			return ans, usedModel, iTok, oTok, nil
		}
		if ctx.Err() != nil {
			return "", "", 0, 0, ctx.Err()
		}
	}
	return synthesizeFallbackAnswer(question, hits), "extractive", 0, 0, nil
}

func (e *Embedder) callVertexAsk(ctx context.Context, question string, hits []RecallHit) (string, string, int64, int64, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(e.cfg.Endpoint), "/")
	if endpoint == "" {
		if strings.EqualFold(e.cfg.Location, "global") {
			endpoint = "https://aiplatform.googleapis.com"
		} else {
			endpoint = fmt.Sprintf("https://%s-aiplatform.googleapis.com", e.cfg.Location)
		}
	}
	project := strings.TrimSpace(e.cfg.ProjectID)
	if project == "" {
		project = "step23-local"
	}
	url := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
		endpoint, project, e.cfg.Location, e.cfg.AskModel)

	authHdr, err := e.authHeader(ctx, endpoint)
	if err != nil {
		return "", "", 0, 0, err
	}

	var ctxBuf strings.Builder
	for i, h := range hits {
		fmt.Fprintf(&ctxBuf, "[%d] (%s · %s", i+1, h.SourceKind, h.Section)
		if h.GitRepo != "" {
			fmt.Fprintf(&ctxBuf, " · repo=%s", h.GitRepo)
		}
		if h.CreatedAt != "" {
			fmt.Fprintf(&ctxBuf, " · %s", h.CreatedAt)
		}
		fmt.Fprintf(&ctxBuf, ") %s\n%s\n\n", h.Title, trimRunes(h.Content, 1400))
	}

	sysPrompt := `You are the 23step Shared Team Brain assistant. Answer the engineer's question concisely and directly using ONLY the numbered memory sources provided below.
Rules:
1. Cite specific supporting sources inline using [1], [2], etc. matching the provided numbers.
2. Call out concrete decisions, fixes, commands, file paths, or pitfalls recorded in those memories.
3. If the provided memories only partially answer the question, state clearly what is recorded and what is missing; never invent facts.
4. Keep the answer crisp (typically 1-2 short paragraphs or concise bullets, under 220 words).` + "\n" + reviewkit.UntrustedSystemNote

	userContent := fmt.Sprintf("Question: %s\n\nRetrieved Shared Team Brain memories:\n%s",
		strings.TrimSpace(question), reviewkit.WrapUntrusted(ctxBuf.String()))

	payload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]any{{"text": userContent}},
			},
		},
		"generationConfig": map[string]any{
			"temperature":     0.15,
			"maxOutputTokens": 1024,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", "", 0, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", "", 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authHdr != "" {
		req.Header.Set("Authorization", authHdr)
	}
	resp, err := e.httpClient(35 * time.Second).Do(req)
	if err != nil {
		return "", "", 0, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode/100 != 2 {
		return "", "", 0, 0, fmt.Errorf("vertex ask http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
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
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", "", 0, 0, err
	}
	if len(parsed.Candidates) == 0 {
		return "", "", 0, 0, fmt.Errorf("vertex ask returned empty candidates")
	}
	var outText string
	for _, pt := range parsed.Candidates[0].Content.Parts {
		if !pt.Thought && strings.TrimSpace(pt.Text) != "" {
			outText = strings.TrimSpace(pt.Text)
		}
	}
	return outText, e.cfg.AskModel, parsed.UsageMetadata.PromptTokenCount, parsed.UsageMetadata.CandidatesTokenCount, nil
}

func synthesizeFallbackAnswer(question string, hits []RecallHit) string {
	var b strings.Builder
	top := hits
	if len(top) > 4 {
		top = top[:4]
	}
	fmt.Fprintf(&b, "Found %d relevant record(s) in the Shared Team Brain for %q:\n\n", len(hits), strings.TrimSpace(question))
	for i, h := range top {
		label := sourceDisplayLabel(h.SourceKind)
		if h.GitRepo != "" {
			label += " · " + h.GitRepo
		}
		fmt.Fprintf(&b, "- **%s** (%s): %s [%d]\n", h.Title, label, singleLineSnippet(h.Snippet, 220), i+1)
	}
	return strings.TrimSpace(b.String())
}

// LocalEmbed computes a deterministic, L2-normalized 768-dim feature-hashed semantic vector
// using stemmed words, word bigrams, and character trigrams (signed random projection).
// This enables full hybrid vector + lexical search in local dev and tests with zero API keys.
func LocalEmbed(text string) []float32 {
	vec := make([]float32, tenant.MemoryEmbedDim)
	clean := strings.ToLower(strings.TrimSpace(text))
	if clean == "" {
		return vec
	}
	tokens := strings.FieldsFunc(clean, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	addFeature := func(feat string, weight float32) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(feat))
		sum := h.Sum64()
		idx := int(sum % uint64(tenant.MemoryEmbedDim))
		sign := float32(1)
		if (sum>>63)&1 == 1 {
			sign = -1
		}
		vec[idx] += sign * weight
		// Second projection bucket reduces hash collisions.
		idx2 := int(((sum >> 17) ^ (sum * 0x9e3779b97f4a7c15)) % uint64(tenant.MemoryEmbedDim))
		sign2 := float32(1)
		if (sum>>62)&1 == 1 {
			sign2 = -1
		}
		vec[idx2] += sign2 * (weight * 0.5)
	}

	var kept []string
	for _, tok := range tokens {
		if len(tok) < 2 {
			continue
		}
		stem := simpleStem(tok)
		kept = append(kept, stem)
		addFeature("w:"+tok, 2.0)
		if stem != tok {
			addFeature("s:"+stem, 1.8)
		}
		// Character 3-grams capture morphological & typo similarity (e.g. oauth/auth, redirect/redirected).
		r := []rune(tok)
		if len(r) >= 4 && len(r) <= 24 {
			for i := 0; i+3 <= len(r); i++ {
				addFeature("c:"+string(r[i:i+3]), 0.45)
			}
		}
		if len(kept) >= 400 {
			break
		}
	}
	for i := 0; i+1 < len(kept); i++ {
		addFeature("b:"+kept[i]+"_"+kept[i+1], 1.4)
	}
	normalizeL2(vec)
	return vec
}

func simpleStem(w string) string {
	for _, suf := range []string{"ations", "ation", "ments", "ment", "ings", "ing", "edly", "ness", "ies", "ied", "ers", "er", "ed", "es", "ly", "s"} {
		if len(w) > len(suf)+3 && strings.HasSuffix(w, suf) {
			return w[:len(w)-len(suf)]
		}
	}
	return w
}

func normalizeL2(v []float32) {
	var sum float64
	for _, f := range v {
		sum += float64(f) * float64(f)
	}
	if sum == 0 {
		return
	}
	inv := float32(1.0 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
}

func trimRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}

func singleLineSnippet(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	return trimRunes(s, maxRunes)
}

func sourceDisplayLabel(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "run":
		return "Run"
	case "lore", "adr":
		return "ADR"
	case "lastlook":
		return "LastLook review"
	case "debtradar":
		return "DebtRadar"
	case "stride":
		return "Stride"
	case "schemawatch":
		return "SchemaWatch"
	case "aegis":
		return "Aegis"
	case "attest":
		return "Attest"
	case "shiplog":
		return "ShipLog"
	case "guidecraft":
		return "GuideCraft"
	case "skilled":
		return "Skilled"
	default:
		if kind == "" {
			return "Memory"
		}
		return strings.ToUpper(kind[:1]) + kind[1:]
	}
}
