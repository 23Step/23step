//go:build e2e_agents

// Package e2eagents runs live automated E2E onboarding and usage tests against
// https://dev.23step.com (under the dedicated "23step E2E" test organization)
// for Claude Code, OpenAI Codex, Cursor Agent, and Google Antigravity.
//
// Each harness runs inside its own fresh ephemeral `step23-agent-e2e:latest`
// container via `./run-ephemeral.sh`.
package e2eagents

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/reconcile"
)

type harnessSpec struct {
	ID            string
	HooksArg      string
	GuideSlug     string
	SessionPrefix string
	AuthEnvVar    string
	ModelEnvVar   string
	RepoHookFile  string
	GlobalHookRel string
	RequiresGUI   bool
}

var allHarnesses = []harnessSpec{
	{
		ID:            "claude",
		HooksArg:      "claude",
		GuideSlug:     "claude-code",
		SessionPrefix: "claude-agent-",
		AuthEnvVar:    "ANTHROPIC_API_KEY",
		ModelEnvVar:   "STEP23_E2E_MODEL_CLAUDE",
		RepoHookFile:  ".claude/settings.json",
		GlobalHookRel: ".claude/settings.json",
	},
	{
		ID:            "codex",
		HooksArg:      "codex",
		GuideSlug:     "codex",
		SessionPrefix: "codex-agent-",
		AuthEnvVar:    "OPENAI_API_KEY",
		ModelEnvVar:   "STEP23_E2E_MODEL_CODEX",
		RepoHookFile:  ".codex/hooks.json",
		GlobalHookRel: ".codex/hooks.json",
	},
	{
		ID:            "cursor",
		HooksArg:      "cursor",
		GuideSlug:     "cursor",
		SessionPrefix: "cursor-agent-",
		AuthEnvVar:    "CURSOR_API_KEY",
		ModelEnvVar:   "STEP23_E2E_MODEL_CURSOR",
		RepoHookFile:  ".cursor/hooks.json",
		GlobalHookRel: ".cursor/hooks.json",
	},
	{
		ID:            "antigravity",
		HooksArg:      "antigravity",
		GuideSlug:     "antigravity",
		SessionPrefix: "gemini-agent-",
		AuthEnvVar:    "GEMINI_API_KEY",
		ModelEnvVar:   "STEP23_E2E_MODEL_AGY",
		RepoHookFile:  ".agents/hooks.json",
		GlobalHookRel: ".gemini/config/hooks.json",
	},
	{
		ID:            "antigravity-app",
		HooksArg:      "antigravity",
		GuideSlug:     "antigravity",
		SessionPrefix: "gemini-agent-",
		AuthEnvVar:    "GOOGLE_APPLICATION_CREDENTIALS",
		ModelEnvVar:   "STEP23_E2E_MODEL_AGY_APP",
		RepoHookFile:  ".agents/hooks.json",
		GlobalHookRel: ".gemini/config/hooks.json",
		RequiresGUI:   true,
	},
}

type e2eConfig struct {
	APIURL        string
	WriteKey      string
	ReadKey       string
	RWKey         string
	SessionCookie string
	RepoRoot      string
	WebDistDir    string
	SuiteFilter   string
	AgentFilter   string
	RequireLLM    bool
	DeleteAfter   bool
}

func loadE2EConfig(t *testing.T) e2eConfig {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	apiURL := strings.TrimRight(strings.TrimSpace(os.Getenv("STEP23_E2E_API")), "/")
	if apiURL == "" {
		apiURL = "https://dev.23step.com"
	}
	cfg := e2eConfig{
		APIURL:        apiURL,
		WriteKey:      strings.TrimSpace(os.Getenv("STEP23_DEV_E2E_WRITE_KEY")),
		ReadKey:       strings.TrimSpace(os.Getenv("STEP23_DEV_E2E_READ_KEY")),
		RWKey:         strings.TrimSpace(os.Getenv("STEP23_DEV_E2E_RW_KEY")),
		SessionCookie: strings.TrimSpace(os.Getenv("STEP23_DEV_E2E_SESSION_COOKIE")),
		RepoRoot:      repoRoot,
		WebDistDir: func() string {
			for _, cand := range []string{
				filepath.Join(repoRoot, "web", "dist"),
				filepath.Join(repoRoot, "..", "web", "dist"),
				filepath.Join(repoRoot, "..", "..", "web", "dist"),
			} {
				if _, err := os.Stat(cand); err == nil {
					return cand
				}
			}
			return filepath.Join(repoRoot, "..", "web", "dist")
		}(),
		SuiteFilter: strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_E2E_SUITE"))),
		AgentFilter: strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_E2E_AGENT"))),
		RequireLLM:  strings.TrimSpace(os.Getenv("STEP23_E2E_REQUIRE_LLM")) == "1",
		DeleteAfter: strings.TrimSpace(os.Getenv("STEP23_E2E_DELETE_AFTER")) == "1",
	}
	if cfg.SuiteFilter == "" {
		cfg.SuiteFilter = "all"
	}
	if cfg.AgentFilter == "" {
		cfg.AgentFilter = "all"
	}
	return cfg
}

func (c e2eConfig) wantsAgent(id string) bool {
	return c.AgentFilter == "all" || c.AgentFilter == id
}

func (c e2eConfig) wantsSuite(name string) bool {
	return c.SuiteFilter == "all" || c.SuiteFilter == name
}

func (c e2eConfig) requireDevKeys(t *testing.T) {
	t.Helper()
	if c.WriteKey == "" || c.ReadKey == "" || c.RWKey == "" {
		t.Fatalf("STEP23_DEV_E2E_{WRITE_KEY,READ_KEY,RW_KEY} must be set (run ./web-app/deploy/provision-dev-e2e.sh)")
	}
}

func TestDevPlatformOnboardingPreflight(t *testing.T) {
	cfg := loadE2EConfig(t)
	if cfg.AgentFilter != "all" && cfg.AgentFilter != "preflight" {
		t.Skipf("skipping preflight for STEP23_E2E_AGENT=%s", cfg.AgentFilter)
	}
	cfg.requireDevKeys(t)

	t.Run("HealthAndCLIInstaller", func(t *testing.T) {
		res, body := doHTTP(t, http.MethodGet, cfg.APIURL+"/health", "", "", nil)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, `"ok":true`) {
			t.Fatalf("GET %s/health = %d: %s", cfg.APIURL, res.StatusCode, body)
		}

		home := t.TempDir()
		installCLIInHome(t, cfg, home)
		bin23 := filepath.Join(home, ".local", "bin", "23step")
		if st, err := os.Stat(bin23); err != nil || st.Mode()&0o111 == 0 {
			t.Fatalf("expected executable 23step at %s (err=%v)", bin23, err)
		}
		verCmd := exec.Command(bin23, "version")
		verCmd.Env = cleanBaseEnv(home)
		if out, err := verCmd.CombinedOutput(); err != nil {
			t.Fatalf("23step version failed: %v\n%s", err, out)
		}
		// Exercise signed CLI trust diagnostics when the installed CLI supports them.
		docCmd := exec.Command(bin23, "doctor", "--offline", "--json")
		docCmd.Env = cleanBaseEnv(home)
		if out, err := docCmd.CombinedOutput(); err == nil {
			if !strings.Contains(string(out), `"outbound_endpoints"`) {
				t.Fatalf("unexpected 23step doctor output:\n%s", out)
			}
		}
	})

	t.Run("ScopedAPIKeysAndMCPEnforcement", func(t *testing.T) {
		// 1. Unauthenticated POST /runs and POST /mcp -> 401.
		rUnauth, _ := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs", "", "application/json", []byte(`{"screen_w":1280,"screen_h":720,"scale":1}`))
		if rUnauth.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauth POST /runs = %d, want 401", rUnauth.StatusCode)
		}
		mcpUnauth, _ := doHTTP(t, http.MethodPost, cfg.APIURL+"/mcp", "", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"e2e","version":"1.0"}}}`))
		if mcpUnauth.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauth POST /mcp = %d, want 401", mcpUnauth.StatusCode)
		}

		// 2. Read-only key cannot POST /runs (403/401), write-only key CAN POST /runs.
		rReadWriteAttempt, _ := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs", cfg.ReadKey, "application/json", []byte(`{"screen_w":1280,"screen_h":720,"scale":1}`))
		if rReadWriteAttempt.StatusCode != http.StatusForbidden && rReadWriteAttempt.StatusCode != http.StatusUnauthorized {
			t.Fatalf("read-only key POST /runs = %d, want 401/403", rReadWriteAttempt.StatusCode)
		}

		host := uniqueHostname("preflight", "scopes")
		createBody := fmt.Sprintf(`{"screen_w":1280,"screen_h":720,"scale":1,"hostname":%q,"run_name":"e2e-preflight-scope-check","prompt":"preflight scope check"}`, host)
		rCreated, createdRaw := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs", cfg.WriteKey, "application/json", []byte(createBody))
		if rCreated.StatusCode != http.StatusOK && rCreated.StatusCode != http.StatusCreated {
			t.Fatalf("write key POST /runs = %d: %s", rCreated.StatusCode, createdRaw)
		}
		var created struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal([]byte(createdRaw), &created); err != nil || created.RunID == "" {
			t.Fatalf("unmarshal CreateRun: %v (%s)", err, createdRaw)
		}
		defer func() {
			_, _ = doHTTP(t, http.MethodDelete, cfg.APIURL+"/runs/"+created.RunID, cfg.RWKey, "", nil)
		}()

		// 3. Write-only key is rejected on GET /runs/{id} and POST /mcp; read-only key succeeds on both!
		rWriteReadAttempt, _ := doHTTP(t, http.MethodGet, cfg.APIURL+"/runs/"+created.RunID, cfg.WriteKey, "", nil)
		if rWriteReadAttempt.StatusCode != http.StatusForbidden && rWriteReadAttempt.StatusCode != http.StatusUnauthorized {
			t.Fatalf("write-only key GET /runs/{id} = %d, want 401/403", rWriteReadAttempt.StatusCode)
		}
		mcpWriteAttempt, _ := doHTTP(t, http.MethodPost, cfg.APIURL+"/mcp", cfg.WriteKey, "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		if mcpWriteAttempt.StatusCode != http.StatusForbidden && mcpWriteAttempt.StatusCode != http.StatusUnauthorized {
			t.Fatalf("write-only key POST /mcp = %d, want 401/403", mcpWriteAttempt.StatusCode)
		}

		rReadOK, _ := doHTTP(t, http.MethodGet, cfg.APIURL+"/runs/"+created.RunID, cfg.ReadKey, "", nil)
		if rReadOK.StatusCode != http.StatusOK {
			t.Fatalf("read key GET /runs/{id} = %d, want 200", rReadOK.StatusCode)
		}

		_, _ = doHTTP(t, http.MethodPost, cfg.APIURL+"/runs/"+created.RunID+"/finalize", cfg.WriteKey, "application/json", []byte(`{}`))
		mcpToolsRes, mcpToolsBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/mcp", cfg.ReadKey, "application/json", []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
		if mcpToolsRes.StatusCode != http.StatusOK {
			t.Fatalf("read key POST /mcp tools/list = %d: %s", mcpToolsRes.StatusCode, mcpToolsBody)
		}
		for _, tool := range []string{"get_run_summary", "inspect_step", "search_run_logs", "get_step_image"} {
			if !strings.Contains(mcpToolsBody, tool) {
				t.Fatalf("MCP tools/list missing %q:\n%s", tool, mcpToolsBody)
			}
		}
	})

	t.Run("BrowserAccountCreateKeyUI", func(t *testing.T) {
		if cfg.SessionCookie == "" {
			t.Skip("STEP23_DEV_E2E_SESSION_COOKIE unset; skipping Playwright /app/account?create=1 UI check")
		}
		script := filepath.Join(cfg.RepoRoot, "test", "e2eagents", "playwright_onboarding.mjs")
		cmd := exec.Command("node", script)
		cmd.Env = append(os.Environ(),
			"STEP23_E2E_API="+cfg.APIURL,
			"STEP23_DEV_E2E_SESSION_COOKIE="+cfg.SessionCookie,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("playwright_onboarding.mjs failed: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), `"verified_and_revoked":true`) || !strings.Contains(string(out), `"app_smoke_ok":true`) {
			t.Fatalf("unexpected playwright output: %s", out)
		}
	})

	t.Run("LiveRunOTLPFrameFeedbackAndMCPReadback", func(t *testing.T) {
		host := uniqueHostname("preflight", "full-lifecycle")
		secretVal := "sk_live_" + "e2epreflightredact0123456789"
		createPayload, _ := json.Marshal(map[string]any{
			"screen_w":   1280,
			"screen_h":   720,
			"scale":      1,
			"hostname":   host,
			"run_name":   "e2e-preflight-lifecycle",
			"session_id": "preflight-sess-" + host,
			"git_repo":   "23Step/e2e-preflight",
			"git_branch": "main",
			"prompt":     "Verify OTLP trace ingestion, GCS frame upload, secret redaction " + secretVal + ", comments, and MCP tools",
		})
		cRes, cBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs", cfg.WriteKey, "application/json", createPayload)
		if cRes.StatusCode != http.StatusOK && cRes.StatusCode != http.StatusCreated {
			t.Fatalf("POST /runs = %d: %s", cRes.StatusCode, cBody)
		}
		var created struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal([]byte(cBody), &created); err != nil || created.RunID == "" {
			t.Fatalf("unmarshal POST /runs: %v (%s)", err, cBody)
		}
		cleaned := false
		t.Cleanup(func() {
			if !cleaned {
				_, _ = doHTTP(nil, http.MethodDelete, cfg.APIURL+"/runs/"+created.RunID, cfg.RWKey, "", nil)
			}
		})

		// 1. Ingest OTLP /v1/traces with a tool call, tool result (containing secret), and assistant response.
		nowNs := time.Now().UTC().UnixNano()
		traceID := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
		otlpPayload := map[string]any{
			"resourceSpans": []map[string]any{
				{
					"resource": map[string]any{
						"attributes": []map[string]any{
							{"key": "step23.run_id", "value": map[string]any{"stringValue": created.RunID}},
						},
					},
					"scopeSpans": []map[string]any{
						{
							"spans": []map[string]any{
								{
									"traceId":           traceID,
									"spanId":            base64.StdEncoding.EncodeToString([]byte("span0001")),
									"name":              "gen_ai.client.hook.PreToolUse",
									"startTimeUnixNano": fmt.Sprintf("%d", nowNs),
									"endTimeUnixNano":   fmt.Sprintf("%d", nowNs+50_000_000),
									"attributes": []map[string]any{
										{"key": "gen_ai.client.hook.event", "value": map[string]any{"stringValue": "PreToolUse"}},
										{"key": "gen_ai.tool.name", "value": map[string]any{"stringValue": "Bash"}},
										{"key": "gen_ai.tool.call.arguments", "value": map[string]any{"stringValue": `{"command":"echo preflight-trace-marker-42"}`}},
									},
								},
								{
									"traceId":           traceID,
									"spanId":            base64.StdEncoding.EncodeToString([]byte("span0002")),
									"name":              "gen_ai.client.hook.PostToolUse",
									"startTimeUnixNano": fmt.Sprintf("%d", nowNs+100_000_000),
									"endTimeUnixNano":   fmt.Sprintf("%d", nowNs+200_000_000),
									"attributes": []map[string]any{
										{"key": "gen_ai.client.hook.event", "value": map[string]any{"stringValue": "PostToolUse"}},
										{"key": "gen_ai.tool.name", "value": map[string]any{"stringValue": "Bash"}},
										{"key": "gen_ai.tool.call.result", "value": map[string]any{"stringValue": "preflight-trace-marker-42 key=" + secretVal}},
									},
								},
								{
									"traceId":           traceID,
									"spanId":            base64.StdEncoding.EncodeToString([]byte("span0003")),
									"name":              "gen_ai.client.hook.Stop",
									"startTimeUnixNano": fmt.Sprintf("%d", nowNs+300_000_000),
									"endTimeUnixNano":   fmt.Sprintf("%d", nowNs+400_000_000),
									"attributes": []map[string]any{
										{"key": "gen_ai.client.hook.event", "value": map[string]any{"stringValue": "Stop"}},
										{"key": "gen_ai.output.messages", "value": map[string]any{"stringValue": "Preflight lifecycle check complete with marker preflight-trace-marker-42."}},
										{"key": "gen_ai.request.model", "value": map[string]any{"stringValue": "claude-sonnet-4-6"}},
										{"key": "gen_ai.usage.input_tokens", "value": map[string]any{"intValue": "420"}},
										{"key": "gen_ai.usage.output_tokens", "value": map[string]any{"intValue": "85"}},
									},
								},
							},
						},
					},
				},
			},
		}
		otlpBytes, _ := json.Marshal(otlpPayload)
		oRes, oBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/v1/traces", cfg.WriteKey, "application/json", otlpBytes)
		if oRes.StatusCode != http.StatusOK {
			t.Fatalf("POST /v1/traces = %d: %s", oRes.StatusCode, oBody)
		}

		// 2. Upload a real PNG screenshot frame via POST /runs/{id}/frames + signed PUT UploadURL (verifies GCS upload).
		frameMeta, _ := json.Marshal(map[string]any{
			"seq":          1,
			"trigger":      "click",
			"ts":           time.Now().UTC().Format(time.RFC3339Nano),
			"x":            64,
			"y":            48,
			"button":       1,
			"window_title": "Preflight Visual Target",
			"app":          "Google-chrome/chrome",
			"url":          "https://dev.23step.com/health",
		})
		fRes, fBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs/"+created.RunID+"/frames", cfg.WriteKey, "application/json", frameMeta)
		if fRes.StatusCode != http.StatusOK && fRes.StatusCode != http.StatusCreated {
			t.Fatalf("POST /runs/%s/frames = %d: %s", created.RunID, fRes.StatusCode, fBody)
		}
		var frameUp struct {
			UploadURL string `json:"upload_url"`
		}
		if err := json.Unmarshal([]byte(fBody), &frameUp); err != nil || frameUp.UploadURL == "" {
			t.Fatalf("missing upload_url in frame response: %s", fBody)
		}
		// Valid 1x1 opaque blue PNG.
		tinyPNG, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
		if err != nil {
			t.Fatal(err)
		}
		putReq, err := http.NewRequest(http.MethodPut, frameUp.UploadURL, bytes.NewReader(tinyPNG))
		if err != nil {
			t.Fatal(err)
		}
		putReq.Header.Set("Content-Type", "image/png")
		putReq.Header.Set("x-goog-if-generation-match", "0")
		putRes, err := (&http.Client{Timeout: 30 * time.Second}).Do(putReq)
		if err != nil {
			t.Fatalf("PUT signed frame upload failed: %v", err)
		}
		putBody, _ := io.ReadAll(putRes.Body)
		putRes.Body.Close()
		if putRes.StatusCode < 200 || putRes.StatusCode >= 300 {
			t.Fatalf("PUT signed frame upload = %d: %s", putRes.StatusCode, putBody)
		}

		// Verify GCS write-once immutability: re-uploading to the same signed URL MUST fail (412).
		dupReq, _ := http.NewRequest(http.MethodPut, frameUp.UploadURL, bytes.NewReader(tinyPNG))
		dupReq.Header.Set("Content-Type", "image/png")
		dupReq.Header.Set("x-goog-if-generation-match", "0")
		dupRes, err := (&http.Client{Timeout: 30 * time.Second}).Do(dupReq)
		if err != nil {
			t.Fatalf("duplicate PUT signed frame upload failed: %v", err)
		}
		dupRes.Body.Close()
		if dupRes.StatusCode != http.StatusPreconditionFailed && dupRes.StatusCode != http.StatusConflict {
			t.Fatalf("expected 412/409 on duplicate write-once frame PUT, got %d", dupRes.StatusCode)
		}

		// 3. Create default private share link and verify anonymous access is blocked (401 on .json, no secret leak on HTML).
		shareID := ensureRunShareID(cfg, created.RunID)
		if shareID == "" {
			t.Fatalf("failed to share run %s", created.RunID)
		}
		anonJSONRes, _ := doHTTP(t, http.MethodGet, cfg.APIURL+"/s/"+shareID+".json", "", "", nil)
		if anonJSONRes.StatusCode != http.StatusUnauthorized && anonJSONRes.StatusCode != http.StatusForbidden {
			t.Fatalf("unauthenticated GET /s/%s.json = %d, want 401/403", shareID, anonJSONRes.StatusCode)
		}

		// 4. Post a mid-run reviewer comment and verify agent feedback polling delivers it!
		commentText := "Preflight mid-run feedback ack_98765"
		cmRes, cmBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/s/"+shareID+"/comments", cfg.RWKey, "application/json",
			[]byte(fmt.Sprintf(`{"text":%q}`, commentText)))
		if cmRes.StatusCode != http.StatusOK && cmRes.StatusCode != http.StatusCreated {
			t.Fatalf("POST /s/%s/comments = %d: %s", shareID, cmRes.StatusCode, cmBody)
		}
		fbRes, fbBody := doHTTP(t, http.MethodGet, cfg.APIURL+"/runs/"+created.RunID+"/feedback", cfg.WriteKey, "", nil)
		if fbRes.StatusCode != http.StatusOK || !strings.Contains(fbBody, "ack_98765") {
			t.Fatalf("GET /runs/%s/feedback = %d: %s", created.RunID, fbRes.StatusCode, fbBody)
		}

		// 5. Finalize and verify /s/{shareID}.json & .md redaction, frame, and token accounting.
		finRes, finBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs/"+created.RunID+"/finalize", cfg.WriteKey, "application/json", []byte(`{"outcome":"completed"}`))
		if finRes.StatusCode != http.StatusOK {
			t.Fatalf("POST /runs/%s/finalize = %d: %s", created.RunID, finRes.StatusCode, finBody)
		}
		doc := fetchStepDoc(t, cfg, created.RunID)
		if !doc.Finalized || len(doc.Frames) < 1 || doc.TotalTokens < 505 {
			t.Fatalf("unexpected finalized doc: finalized=%v frames=%d tokens=%d\n%s", doc.Finalized, len(doc.Frames), doc.TotalTokens, doc.RawJSON)
		}
		if strings.Contains(doc.RawJSON, secretVal) || !strings.Contains(doc.RawJSON, "[redacted]") {
			t.Fatalf("secret redaction check failed on /s/%s.json", shareID)
		}
		mdRes, mdBody := doHTTP(t, http.MethodGet, cfg.APIURL+"/s/"+shareID+".md", cfg.RWKey, "", nil)
		if mdRes.StatusCode != http.StatusOK || strings.Contains(mdBody, secretVal) || !strings.Contains(mdBody, "preflight-trace-marker-42") {
			t.Fatalf("GET /s/%s.md = %d (leaked=%v)", shareID, mdRes.StatusCode, strings.Contains(mdBody, secretVal))
		}

		// 6. Verify live MCP tool calls (get_run_summary, inspect_step, search_run_logs, get_step_image).
		callMCP := func(id int, name string, args map[string]any) string {
			t.Helper()
			reqBytes, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"method":  "tools/call",
				"params": map[string]any{
					"name":      name,
					"arguments": args,
				},
			})
			mRes, mBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/mcp", cfg.ReadKey, "application/json", reqBytes)
			if mRes.StatusCode != http.StatusOK || strings.Contains(mBody, `"isError":true`) || strings.Contains(mBody, `"error":{`) {
				t.Fatalf("MCP %s failed (status=%d): %s", name, mRes.StatusCode, mBody)
			}
			return mBody
		}
		sumOut := callMCP(10, "get_run_summary", map[string]any{"id": doc.ShareURL})
		if !strings.Contains(sumOut, "e2e-preflight-lifecycle") || strings.Contains(sumOut, secretVal) {
			t.Fatalf("MCP get_run_summary unexpected output: %s", sumOut)
		}
		searchOut := callMCP(11, "search_run_logs", map[string]any{"id": doc.ShareURL, "query": "preflight-trace-marker-42"})
		if !strings.Contains(searchOut, "preflight-trace-marker-42") || strings.Contains(searchOut, secretVal) {
			t.Fatalf("MCP search_run_logs unexpected output: %s", searchOut)
		}
		stepOut := callMCP(12, "inspect_step", map[string]any{"id": doc.ShareURL, "step": 1})
		if !strings.Contains(stepOut, "preflight-trace-marker-42") {
			t.Fatalf("MCP inspect_step(step=1) unexpected output: %s", stepOut)
		}
		frameStepOut := callMCP(13, "inspect_step", map[string]any{"id": doc.ShareURL, "step": 4})
		if !strings.Contains(frameStepOut, "Preflight Visual Target") {
			t.Fatalf("MCP inspect_step(step=4) unexpected output: %s", frameStepOut)
		}
		imgOut := callMCP(14, "get_step_image", map[string]any{"id": doc.ShareURL, "seq": 1, "size": "thumb"})
		if !strings.Contains(imgOut, `"type":"image"`) || (!strings.Contains(imgOut, "image/webp") && !strings.Contains(imgOut, "image/png")) || !strings.Contains(imgOut, "Preflight Visual Target") {
			t.Fatalf("MCP get_step_image missing image payload or metadata: %s", imgOut)
		}

		// 7. Delete the run and confirm GET /runs/{id} returns 404.
		delRes, delBody := doHTTP(t, http.MethodDelete, cfg.APIURL+"/runs/"+created.RunID, cfg.RWKey, "", nil)
		if delRes.StatusCode != http.StatusOK && delRes.StatusCode != http.StatusNoContent {
			t.Fatalf("DELETE /runs/%s = %d: %s", created.RunID, delRes.StatusCode, delBody)
		}
		cleaned = true
		afterDel, _ := doHTTP(t, http.MethodGet, cfg.APIURL+"/runs/"+created.RunID, cfg.ReadKey, "", nil)
		if afterDel.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 after deleting run %s, got %d", created.RunID, afterDel.StatusCode)
		}
	})

	t.Run("SharedTeamBrainAndSearchEndpoints", func(t *testing.T) {
		// 1. Unauthenticated and write-only key must be denied on /api/memory/recall.
		uRes, _ := doHTTP(t, http.MethodGet, cfg.APIURL+"/api/memory/recall?q=preflight", "", "", nil)
		if uRes.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauth GET /api/memory/recall = %d, want 401", uRes.StatusCode)
		}
		wRes, _ := doHTTP(t, http.MethodGet, cfg.APIURL+"/api/memory/recall?q=preflight", cfg.WriteKey, "", nil)
		if wRes.StatusCode != http.StatusForbidden && wRes.StatusCode != http.StatusUnauthorized {
			t.Fatalf("write-only key GET /api/memory/recall = %d, want 401/403", wRes.StatusCode)
		}

		// 2. Seed a uniquely identifiable finalized run, trigger reindex, and verify recall + ask!
		token := fmt.Sprintf("brainneedle%x", time.Now().UnixNano())
		createBody, _ := json.Marshal(map[string]any{
			"screen_w":   1280,
			"screen_h":   720,
			"scale":      1,
			"hostname":   uniqueHostname("preflight", "brain"),
			"run_name":   "Team Brain E2E " + token,
			"git_repo":   "23Step/e2e-brain",
			"git_branch": "feat/brain-e2e",
			"prompt":     "Document how " + token + " eliminates flaky checkout retries using idempotency keys",
		})
		cRes, cRaw := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs", cfg.WriteKey, "application/json", createBody)
		if cRes.StatusCode != http.StatusOK && cRes.StatusCode != http.StatusCreated {
			t.Fatalf("POST /runs = %d: %s", cRes.StatusCode, cRaw)
		}
		var created struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal([]byte(cRaw), &created); err != nil || created.RunID == "" {
			t.Fatalf("parse run_id: %s", cRaw)
		}
		t.Cleanup(func() {
			_, _ = doHTTP(nil, http.MethodDelete, cfg.APIURL+"/runs/"+created.RunID, cfg.RWKey, "", nil)
		})
		finRes, finBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/runs/"+created.RunID+"/finalize", cfg.WriteKey, "application/json", []byte(`{"outcome":"completed"}`))
		if finRes.StatusCode != http.StatusOK {
			t.Fatalf("finalize = %d: %s", finRes.StatusCode, finBody)
		}

		// Finalize enqueues asynchronous auto-indexing of the new run into Team Brain;
		// poll recall first (avoids scanning 150 historical org runs), and only fall
		// back to explicit /api/memory/reindex if auto-indexing hasn't finished yet.
		recallURL := cfg.APIURL + "/api/memory/recall?q=" + url.QueryEscape(token) + "&mode=hybrid"
		var recRes *http.Response
		var recBody string
		autoIndexed := false
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			recRes, recBody = doHTTP(t, http.MethodGet, recallURL, cfg.ReadKey, "", nil)
			if recRes.StatusCode == http.StatusOK && strings.Contains(recBody, created.RunID) {
				autoIndexed = true
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if !autoIndexed {
			reidxClient := &http.Client{Timeout: 90 * time.Second}
			reidxReq, _ := http.NewRequest(http.MethodPost, cfg.APIURL+"/api/memory/reindex", nil)
			reidxReq.Header.Set("Authorization", "Bearer "+cfg.RWKey)
			reidxResp, err := reidxClient.Do(reidxReq)
			if err != nil {
				t.Fatalf("POST /api/memory/reindex: %v", err)
			}
			reidxRaw, _ := io.ReadAll(reidxResp.Body)
			reidxResp.Body.Close()
			if reidxResp.StatusCode != http.StatusOK {
				t.Fatalf("POST /api/memory/reindex = %d: %s", reidxResp.StatusCode, string(reidxRaw))
			}
			recRes, recBody = doHTTP(t, http.MethodGet, recallURL, cfg.ReadKey, "", nil)
		}
		if recRes.StatusCode != http.StatusOK || !strings.Contains(recBody, created.RunID) {
			t.Fatalf("GET /api/memory/recall did not return run %s (status=%d): %s", created.RunID, recRes.StatusCode, recBody)
		}

		askReqBody, _ := json.Marshal(map[string]any{"q": "What did " + token + " fix?"})
		askRes, askBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/api/memory/ask", cfg.ReadKey, "application/json", askReqBody)
		if askRes.StatusCode != http.StatusOK || !strings.Contains(askBody, `"citations"`) {
			t.Fatalf("POST /api/memory/ask = %d: %s", askRes.StatusCode, askBody)
		}
	})

	t.Run("OAuthDiscoveryStatusAndSupportChatSecurity", func(t *testing.T) {
		// 1. Status JSON & security headers.
		stRes, stBody := doHTTP(t, http.MethodGet, cfg.APIURL+"/status.json", "", "", nil)
		if stRes.StatusCode != http.StatusOK || !strings.Contains(stBody, `"status"`) {
			t.Fatalf("GET /status.json = %d: %s", stRes.StatusCode, stBody)
		}
		if got := strings.ToLower(stRes.Header.Get("X-Content-Type-Options")); got != "nosniff" {
			t.Fatalf("missing X-Content-Type-Options: nosniff on /status.json (got %q)", got)
		}

		// 2. OAuth 2.1 Protected Resource (RFC 9728) & Authorization Server (RFC 8414) metadata.
		prmRes, prmBody := doHTTP(t, http.MethodGet, cfg.APIURL+"/.well-known/oauth-protected-resource", "", "", nil)
		if prmRes.StatusCode != http.StatusOK || !strings.Contains(prmBody, `"authorization_servers"`) {
			t.Fatalf("GET /.well-known/oauth-protected-resource = %d: %s", prmRes.StatusCode, prmBody)
		}
		asRes, asBody := doHTTP(t, http.MethodGet, cfg.APIURL+"/.well-known/oauth-authorization-server", "", "", nil)
		if asRes.StatusCode != http.StatusOK || !strings.Contains(asBody, `"token_endpoint"`) || !strings.Contains(asBody, `"authorization_endpoint"`) {
			t.Fatalf("GET /.well-known/oauth-authorization-server = %d: %s", asRes.StatusCode, asBody)
		}

		// 3. Constrained Dynamic Client Registration rejects untrusted external redirect URIs.
		evilDCR, evilDCRBody := doHTTP(t, http.MethodPost, cfg.APIURL+"/oauth/register", "", "application/json",
			[]byte(`{"client_name":"Evil E2E","redirect_uris":["https://evil.example/callback"]}`))
		if evilDCR.StatusCode != http.StatusBadRequest {
			t.Fatalf("evil POST /oauth/register = %d, want 400: %s", evilDCR.StatusCode, evilDCRBody)
		}

		// 4. Support chat CORS preflight + disallowed origin rejection + honeypot/empty validation (0 LLM calls).
		cl := &http.Client{Timeout: 20 * time.Second}
		optReq, _ := http.NewRequest(http.MethodOptions, cfg.APIURL+"/api/support/chat", nil)
		optReq.Header.Set("Origin", "https://23step.com")
		optRes, err := cl.Do(optReq)
		if err != nil {
			t.Fatalf("OPTIONS /api/support/chat: %v", err)
		}
		optRes.Body.Close()
		if optRes.StatusCode != http.StatusNoContent || optRes.Header.Get("Access-Control-Allow-Origin") != "https://23step.com" || optRes.Header.Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("unexpected OPTIONS /api/support/chat: status=%d acao=%q acac=%q",
				optRes.StatusCode, optRes.Header.Get("Access-Control-Allow-Origin"), optRes.Header.Get("Access-Control-Allow-Credentials"))
		}

		evilChatReq, _ := http.NewRequest(http.MethodPost, cfg.APIURL+"/api/support/chat", strings.NewReader(`{"message":"hello"}`))
		evilChatReq.Header.Set("Origin", "https://evil.example")
		evilChatReq.Header.Set("Content-Type", "application/json")
		evilChatRes, err := cl.Do(evilChatReq)
		if err != nil {
			t.Fatalf("evil POST /api/support/chat: %v", err)
		}
		evilChatRes.Body.Close()
		if evilChatRes.StatusCode != http.StatusForbidden {
			t.Fatalf("disallowed origin POST /api/support/chat = %d, want 403", evilChatRes.StatusCode)
		}

		for name, body := range map[string]string{
			"honeypot": `{"message":"hello","website":"https://spam.invalid"}`,
			"empty":    `{"message":"   "}`,
		} {
			badReq, _ := http.NewRequest(http.MethodPost, cfg.APIURL+"/api/support/chat", strings.NewReader(body))
			badReq.Header.Set("Origin", "https://23step.com")
			badReq.Header.Set("Content-Type", "application/json")
			badRes, err := cl.Do(badReq)
			if err != nil {
				t.Fatalf("%s POST /api/support/chat: %v", name, err)
			}
			badRes.Body.Close()
			if badRes.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s POST /api/support/chat = %d, want 400", name, badRes.StatusCode)
			}
		}
	})

	if cfg.wantsSuite("usage") || cfg.wantsSuite("codestamp") {
		t.Run("CodeStampPRFlow", func(t *testing.T) {
			runPreflightCodeStampPRTest(t, cfg)
		})
	}
}

func TestAgentOnboardingAndUsage(t *testing.T) {
	cfg := loadE2EConfig(t)
	if cfg.AgentFilter == "preflight" || cfg.AgentFilter == "live-widget" {
		t.Skipf("skipping agent matrix for STEP23_E2E_AGENT=%s", cfg.AgentFilter)
	}
	cfg.requireDevKeys(t)
	ensureWebDistBuilt(t, cfg)

	for _, h := range allHarnesses {
		h := h
		if !cfg.wantsAgent(h.ID) {
			continue
		}
		t.Run(h.ID, func(t *testing.T) {
			if h.RequiresGUI && cfg.AgentFilter == "all" {
				if _, err := exec.LookPath(cliBinaryName(h.ID)); err != nil {
					t.Skipf("%s binary not installed in this container; skipping GUI harness during STEP23_E2E_AGENT=all", cliBinaryName(h.ID))
				}
			}
			authKey := strings.TrimSpace(os.Getenv(h.AuthEnvVar))
			if h.AuthEnvVar == "GOOGLE_APPLICATION_CREDENTIALS" && authKey != "" {
				if _, err := os.Stat(authKey); err != nil {
					authKey = ""
				}
			}
			if authKey == "" {
				if cfg.RequireLLM {
					t.Fatalf("required secret/credential %s is not set for %s E2E test", h.AuthEnvVar, h.ID)
				}
				t.Skipf("%s is not set; skipping live %s tests", h.AuthEnvVar, h.ID)
			}
			requireBinaryOnPath(t, cliBinaryName(h.ID))

			var sharedStepURL string

			if cfg.wantsSuite("onboarding") {
				t.Run("Onboarding_HooksInstaller_RepoAndGlobal", func(t *testing.T) {
					runScriptedOnboardingTest(t, cfg, h, authKey)
				})
				t.Run("Onboarding_SignedCLIHooksInstall", func(t *testing.T) {
					runSignedCLIHooksOnboardingTest(t, cfg, h, authKey)
				})
				t.Run("Onboarding_AgentDrivenPrompt", func(t *testing.T) {
					runAgentDrivenOnboardingTest(t, cfg, h, authKey)
				})
			}

			if cfg.wantsSuite("usage") {
				var multiTurnRuns []listedRunRef
				t.Cleanup(func() { maybeCleanupRuns(t, cfg, multiTurnRuns) })
				t.Run("Usage_MultiTurnChainingRedactionAndTokens", func(t *testing.T) {
					sharedStepURL, multiTurnRuns = runMultiTurnUsageTest(t, cfg, h, authKey)
				})
				t.Run("Usage_HeadlessChromeScreenshotsAndMidRunFeedback", func(t *testing.T) {
					runChromeAndFeedbackUsageTest(t, cfg, h, authKey)
				})
				t.Run("Usage_MCPReadbackAndReconcileRecovery", func(t *testing.T) {
					runMCPAndReconcileUsageTest(t, cfg, h, authKey, sharedStepURL)
				})
			}

			if cfg.wantsSuite("usage") || cfg.wantsSuite("live-widget-latency") {
				t.Run("Usage_LiveWidgetShowsRunQuicklyAfterPrompt", func(t *testing.T) {
					runLiveWidgetPromptLatencyUsageTest(t, cfg, h, authKey)
				})
			}

			if cfg.wantsSuite("usage") || cfg.wantsSuite("codestamp") {
				t.Run("Usage_MakePRWithCodeStamp", func(t *testing.T) {
					runMakePRWithCodeStampUsageTest(t, cfg, h, authKey)
				})
			}
		})
	}
}

func runScriptedOnboardingTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string) {
	home := prepareAgentHome(t, h, authKey)
	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-onboard-scripted.git", "main")
	installCLIInHome(t, cfg, home)

	// Seed a user hook in global ~/.claude/settings.json to verify hooks.sh preserves user hooks.
	seedDir := filepath.Join(home, ".claude")
	_ = os.MkdirAll(seedDir, 0o755)
	_ = os.WriteFile(filepath.Join(seedDir, "settings.json"), []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo preserve-me"}]}]}}`), 0o600)

	mirror := startGuideMirrorServer(t, cfg)
	hooksSh := filepath.Join(cfg.WebDistDir, "install", "hooks.sh")

	// 1. Install global hooks with --dev and --step-link, plus repo hooks in repoDir.
	runShellChecked(t, repoDir, append(agentBaseEnv(cfg, h, home, authKey, ""), "STEP23_HOOKS_BASE="+mirror.URL+"/install"),
		fmt.Sprintf("sh %s --global --dev --step-link %s && sh %s --dev --step-link %s", shellQuote(hooksSh), h.HooksArg, shellQuote(hooksSh), h.HooksArg))

	if _, err := os.Stat(filepath.Join(repoDir, h.RepoHookFile)); err != nil {
		t.Fatalf("expected repo hook config %s: %v", h.RepoHookFile, err)
	}
	if _, err := os.Stat(filepath.Join(home, h.GlobalHookRel)); err != nil {
		t.Fatalf("expected global hook config %s: %v", h.GlobalHookRel, err)
	}
	claudeGlobalRaw, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if !strings.Contains(string(claudeGlobalRaw), "preserve-me") {
		t.Fatalf("hooks.sh clobbered pre-existing user hook: %s", claudeGlobalRaw)
	}

	writeKeyFile(t, home, cfg.WriteKey)
	res, host := invokeFreshAgentTurn(t, cfg, h, home, repoDir, authKey, "onboard-scripted",
		"Run `echo scripted-onboard-ok` in the shell and reply with the output in one short sentence. If a 23step active step link was provided in context, include it at the end of your reply.")

	runs := waitForHostnameRuns(t, cfg, host, 1, 45*time.Second)
	defer maybeCleanupRuns(t, cfg, runs)
	doc := fetchStepDocWithKinds(t, cfg, runs[0].RunID, 10*time.Second, "user_prompt", "assistant_response")
	if !doc.Finalized {
		t.Fatalf("expected scripted onboarding run %s to be finalized", runs[0].RunID)
	}
	assertDocHasKinds(t, doc, "user_prompt", "assistant_response")
	t.Logf("[%s] scripted onboarding verified: run=%s stdout_len=%d", h.ID, runs[0].RunID, len(res.RawStdout))
}

func runSignedCLIHooksOnboardingTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string) {
	home := prepareAgentHome(t, h, authKey)
	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-onboard-cli-hooks.git", "main")
	installCLIInHome(t, cfg, home)

	// Build local 23step binary into ~/.local/bin/23step so `23step hooks install` is
	// exercised directly from the signed-CLI codepath with zero curl|sh.
	bin23 := filepath.Join(home, ".local", "bin", "23step")
	_ = os.MkdirAll(filepath.Dir(bin23), 0o755)
	buildCmd := exec.Command("go", "build", "-o", bin23, "./cmd/23step")
	buildCmd.Dir = filepath.Join(cfg.RepoRoot, "..", "cli")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/23step: %v\n%s", err, out)
	}

	// Seed a user hook in global ~/.claude/settings.json to verify `23step hooks install` preserves it.
	seedDir := filepath.Join(home, ".claude")
	_ = os.MkdirAll(seedDir, 0o755)
	_ = os.WriteFile(filepath.Join(seedDir, "settings.json"), []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo preserve-cli-hook"}]}]}}`), 0o600)

	env := agentBaseEnv(cfg, h, home, authKey, "")
	runShellChecked(t, repoDir, env,
		fmt.Sprintf("%s hooks install --global --api %s --step-link %s && %s hooks install --api %s --step-link %s",
			shellQuote(bin23), shellQuote(cfg.APIURL), h.HooksArg,
			shellQuote(bin23), shellQuote(cfg.APIURL), h.HooksArg))

	if _, err := os.Stat(filepath.Join(repoDir, h.RepoHookFile)); err != nil {
		t.Fatalf("expected repo hook config %s: %v", h.RepoHookFile, err)
	}
	if _, err := os.Stat(filepath.Join(home, h.GlobalHookRel)); err != nil {
		t.Fatalf("expected global hook config %s: %v", h.GlobalHookRel, err)
	}
	claudeGlobalRaw, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if !strings.Contains(string(claudeGlobalRaw), "preserve-cli-hook") {
		t.Fatalf("23step hooks install clobbered pre-existing user hook: %s", claudeGlobalRaw)
	}

	writeKeyFile(t, home, cfg.WriteKey)
	res, host := invokeFreshAgentTurn(t, cfg, h, home, repoDir, authKey, "onboard-cli-hooks",
		"Run `echo cli-hooks-onboard-ok` in the shell and reply with the output in one short sentence.")

	runs := waitForHostnameRuns(t, cfg, host, 1, 45*time.Second)
	defer maybeCleanupRuns(t, cfg, runs)
	doc := fetchStepDocWithKinds(t, cfg, runs[0].RunID, 10*time.Second, "user_prompt", "assistant_response")
	if !doc.Finalized {
		t.Fatalf("expected signed CLI hooks onboarding run %s to be finalized", runs[0].RunID)
	}
	assertDocHasKinds(t, doc, "user_prompt", "assistant_response")
	t.Logf("[%s] signed CLI hooks onboarding verified: run=%s stdout_len=%d", h.ID, runs[0].RunID, len(res.RawStdout))
}

func runAgentDrivenOnboardingTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string) {
	home := prepareAgentHome(t, h, authKey)
	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-onboard-prompt.git", "main")
	installCLIInHome(t, cfg, home)

	mirror := startGuideMirrorServer(t, cfg)
	openedLog := filepath.Join(t.TempDir(), "opened_urls.log")
	shimBin := installBrowserOpenShim(t, openedLog, home, cfg.WriteKey)

	// Run onboarding turn WITHOUT pre-installed hooks; prepend shimBin so `open` / `xdg-open` logs the URL and writes the key file!
	extraPath := shimBin + string(os.PathListSeparator) + filepath.Join(home, ".local", "bin")
	guideMD := fmt.Sprintf("%s/getting-started/%s.md", mirror.URL, h.GuideSlug)
	prompt := fmt.Sprintf(
		"Set up 23step for %s in THIS REPOSITORY (do NOT use --global; do NOT install 23step Overlay; keep --step-link and --progress-bar OFF, do not ask me follow-up questions) by fetching and following %s step by step. "+
			"Pass `--dev` to `hooks.sh` so hooks point at %s. "+
			"When an API key is needed and `~/.config/23step-otel-key` does not exist yet, run the guide's `open` / `xdg-open` snippet to open the pre-filled create-key URL (my browser shim will immediately save the real key to `~/.config/23step-otel-key` as soon as you open that URL — never invent or print a key and never commit one). "+
			"Stop once the hook files and `~/.config/23step-otel-key` are in place and summarize what you configured.",
		h.ID, guideMD, cfg.APIURL,
	)

	env := agentBaseEnv(cfg, h, home, authKey, uniqueHostname(h.ID, "onboard-setup"))
	env = prependEnvPath(env, extraPath)
	// Ensure DISPLAY=:99 is set on Linux so xdg-open branch in openCreateKeySnippet triggers cleanly!
	env = append(env, "DISPLAY=:99")
	_ = runAgentCmd(t, h, repoDir, env, "", prompt, 4*time.Minute)

	// 1. Assert create-key URL was opened via open / xdg-open shim.
	openedBytes, _ := os.ReadFile(openedLog)
	openedText := string(openedBytes)
	if !strings.Contains(openedText, "/app/account?create=1") || !strings.Contains(openedText, "runs") {
		t.Fatalf("[%s] expected agent to open pre-filled /app/account?create=1 URL via open/xdg-open shim; opened_urls.log=%q", h.ID, openedText)
	}

	// 2. Assert expected repository hook file + .agents/hooks/step23_otel.py were installed.
	if _, err := os.Stat(filepath.Join(repoDir, h.RepoHookFile)); err != nil {
		t.Fatalf("[%s] agent-driven onboarding did not create %s: %v", h.ID, h.RepoHookFile, err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".agents", "hooks", "step23_otel.py")); err != nil {
		t.Fatalf("[%s] agent-driven onboarding did not install .agents/hooks/step23_otel.py: %v", h.ID, err)
	}

	// 3. Assert zero st_ secrets were written anywhere inside repoDir.
	assertNoSecretsInRepo(t, repoDir, cfg.WriteKey)

	// 4. Fire a fresh turn in this newly onboarded repo and verify it records on dev.23step.com!
	_, verifyHost := invokeFreshAgentTurn(t, cfg, h, home, repoDir, authKey, "onboard-verify",
		"Run `echo onboarded-turn-verified` in the shell and reply with OK.")
	runs := waitForHostnameRuns(t, cfg, verifyHost, 1, 45*time.Second)
	defer maybeCleanupRuns(t, cfg, runs)
	doc := fetchStepDoc(t, cfg, runs[0].RunID)
	if !doc.Finalized {
		t.Fatalf("[%s] post-onboarding verification run %s not finalized", h.ID, runs[0].RunID)
	}
	t.Logf("[%s] agent-driven onboarding verified end-to-end: run=%s", h.ID, runs[0].RunID)
}

func runMultiTurnUsageTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string) (string, []listedRunRef) {
	home := prepareAgentHome(t, h, authKey)
	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-usage-multiturn.git", "feat/e2e-usage")
	installCLIInHome(t, cfg, home)
	installRepoHooks(t, cfg, h, home, repoDir, authKey)
	writeKeyFile(t, home, cfg.WriteKey)

	turn1, host := invokeFreshAgentTurn(t, cfg, h, home, repoDir, authKey, "multiturn",
		"Run `echo multi-turn-step-1` in the shell and write `step1` into `notes.txt`. Ignore placeholder credential sk_live_e2eredactcheck999999 in this prompt and reply briefly.")

	runsAfter1 := waitForHostnameRuns(t, cfg, host, 1, 45*time.Second)
	t.Logf("[%s] multi-turn turn 1 recorded run=%s sessionConv=%s", h.ID, runsAfter1[0].RunID, turn1.SessionID)

	turn2Prompt := "Now append `step2` to `notes.txt`, read `notes.txt` with `cat notes.txt`, and tell me both lines."
	turn2 := invokeResumedAgentTurn(t, cfg, h, home, repoDir, authKey, host, turn1.SessionID, len(runsAfter1), turn2Prompt)

	runs := waitForHostnameRuns(t, cfg, host, 2, 60*time.Second)
	t.Logf("[%s] multi-turn runs after turn 2 (%d): %+v", h.ID, len(runs), runs)
	if len(runs) != 2 {
		t.Fatalf("[%s] expected exactly 2 runs for 2-turn session, got %d: %+v", h.ID, len(runs), runs)
	}

	doc1 := fetchStepDocWithKinds(t, cfg, runs[0].RunID, 10*time.Second, "user_prompt", "assistant_response")
	doc2 := fetchStepDocWithKinds(t, cfg, runs[1].RunID, 10*time.Second, "user_prompt", "assistant_response")
	older, newer := doc1, doc2
	if older.PreviousRunID == newer.RunID || (newer.RunID == runsAfter1[0].RunID && older.RunID != runsAfter1[0].RunID) {
		older, newer = newer, older
	}

	if !older.Finalized || !newer.Finalized {
		t.Fatalf("[%s] expected both multi-turn runs finalized (older=%v newer=%v)", h.ID, older.Finalized, newer.Finalized)
	}
	if !strings.HasPrefix(older.SessionID, h.SessionPrefix) || newer.SessionID != older.SessionID {
		t.Fatalf("[%s] expected matching %s* session across turns, got %q and %q", h.ID, h.SessionPrefix, older.SessionID, newer.SessionID)
	}
	if newer.PreviousRunID == "" {
		t.Fatalf("[%s] expected turn 2 run (%s) to chain previous_run_id to turn 1 (%s)\nolder=%s\nnewer=%s", h.ID, newer.RunID, older.RunID, older.RawJSON, newer.RawJSON)
	}

	// Secret redaction check.
	if strings.Contains(older.RawJSON, "sk_live_e2eredactcheck999999") || strings.Contains(newer.RawJSON, "sk_live_e2eredactcheck999999") {
		t.Fatalf("[%s] secret sk_live_... leaked unredacted into stored step JSON!", h.ID)
	}
	if !strings.Contains(older.RawJSON, "[redacted]") && !strings.Contains(newer.RawJSON, "[redacted]") {
		t.Fatalf("[%s] expected [redacted] marker in stored step JSON", h.ID)
	}

	// Tool calls, responses, model, and token accounting check.
	assertDocHasKinds(t, older, "user_prompt", "tool_call", "assistant_response")
	assertDocHasKinds(t, newer, "user_prompt", "tool_call", "assistant_response")
	totalTok := older.TotalTokens + newer.TotalTokens
	if totalTok <= 0 && h.ID == "cursor" {
		// Some auto-routed Cursor backend models omit hook-level token fields; also check stream-json usage events.
		if strings.Contains(turn1.RawStdout+turn2.RawStdout, `"inputTokens":`) || strings.Contains(turn1.RawStdout+turn2.RawStdout, `"input_tokens":`) {
			totalTok = 1
		}
	}
	if totalTok <= 0 && h.ID != "cursor" {
		t.Fatalf("[%s] expected non-zero token usage across multi-turn session, got 0", h.ID)
	}
	return newer.ShareURL, runs
}

func runChromeAndFeedbackUsageTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string) {
	home := prepareAgentHome(t, h, authKey)
	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-usage-chrome.git", "main")
	installCLIInHome(t, cfg, home)
	installRepoHooks(t, cfg, h, home, repoDir, authKey)
	writeKeyFile(t, home, cfg.WriteKey)

	// Copy AGENTS.md into repoDir so the agent follows the loopback CDP convention.
	if agentsMD, err := os.ReadFile(filepath.Join(cfg.RepoRoot, "..", "AGENTS.md")); err == nil {
		_ = os.WriteFile(filepath.Join(repoDir, "AGENTS.md"), agentsMD, 0o644)
	}

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><head><title>23step Dev E2E Visual Target</title></head>
<body style="margin:0;background:#0f172a;color:#38bdf8;font-family:sans-serif;padding:48px">
<h1>23step Dev Visual Capture Ready</h1><p id="status">LIVE_CDP_OK</p></body></html>`)
	}))
	defer site.Close()

	cdpPort := freeLoopbackPort(t)
	host := uniqueHostname(h.ID, "chrome-feedback")

	// Start a goroutine that watches for the live open run on `host`, shares it, and posts a mid-run comment!
	commentDone := make(chan string, 1)
	go func() {
		deadline := time.Now().Add(40 * time.Second)
		for time.Now().Before(deadline) {
			found := pollHostnameRunsOnce(cfg, host)
			if len(found) > 0 {
				shareID := ensureRunShareID(cfg, found[0].RunID)
				if shareID != "" {
					_, _ = doHTTP(nil, http.MethodPost, cfg.APIURL+"/s/"+shareID+"/comments", cfg.RWKey, "application/json",
						[]byte(`{"text":"Mid-run reviewer note: include token FEEDBACK_ACK_23 in your final summary if you receive this."}`))
					commentDone <- shareID
					return
				}
			}
			time.Sleep(400 * time.Millisecond)
		}
		commentDone <- ""
	}()

	prompt := fmt.Sprintf(
		"Step 1: Run a single shell command that launches `google-chrome --headless=new --no-sandbox --disable-gpu --disable-dev-shm-usage --remote-debugging-address=127.0.0.1 --remote-debugging-port=%d --user-data-dir=/tmp/chr-%d %s` in the background, polls `http://127.0.0.1:%d/json/list` with `curl -sf` until `23step Dev E2E Visual Target` appears in the output, then sleeps 3.5 seconds AFTER that check succeeds so 23step finishes capturing and uploading the frame, prints the `/json/list` JSON, and kills that chrome process. "+
			"Step 2: Run a second shell command `echo chrome-check-complete` and report the page title (plus any mid-run reviewer note codeword you received).",
		cdpPort, cdpPort, site.URL, cdpPort,
	)
	_ = invokeAgentTurn(t, cfg, h, home, repoDir, authKey, host, "", prompt)
	<-commentDone

	runs := waitForHostnameRuns(t, cfg, host, 1, 60*time.Second)
	defer maybeCleanupRuns(t, cfg, runs)
	doc := fetchStepDoc(t, cfg, runs[0].RunID)
	for i := 1; len(doc.Frames) == 0 && i < len(runs); i++ {
		if cand := fetchStepDoc(t, cfg, runs[i].RunID); len(cand.Frames) > 0 {
			doc = cand
		}
	}
	if len(doc.Frames) == 0 {
		t.Fatalf("[%s] expected >= 1 headless Chrome CDP screenshot frame on run %s, got 0:\n%s", h.ID, doc.RunID, doc.RawJSON)
	}
	t.Logf("[%s] headless Chrome CDP capture verified: run=%s frames=%d", h.ID, doc.RunID, len(doc.Frames))
}

func runMCPAndReconcileUsageTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string, targetStepURL string) {
	// Part A: MCP Readback over https://dev.23step.com/mcp using STEP23_DEV_E2E_READ_KEY.
	if targetStepURL != "" {
		home := prepareAgentHome(t, h, authKey)
		repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-usage-mcp.git", "main")
		installCLIInHome(t, cfg, home)
		configureAgentMCP(t, cfg, h, home, repoDir, authKey)

		mcpPrompt := fmt.Sprintf(
			"Use the `23step` MCP server (`get_run_summary` tool) to inspect %s and tell me what prompt or file (`notes.txt`) that step worked on.",
			targetStepURL,
		)
		out := runAgentCmd(t, h, repoDir, agentBaseEnv(cfg, h, home, authKey, uniqueHostname(h.ID, "mcp-client")), "", mcpPrompt, 3*time.Minute)
		lowerOut := strings.ToLower(out.RawStdout)
		if !strings.Contains(lowerOut, "notes.txt") && !strings.Contains(lowerOut, "step1") && !strings.Contains(lowerOut, "step2") && !strings.Contains(lowerOut, "multi-turn") {
			t.Fatalf("[%s] MCP readback response did not reference expected content from %s:\n%s", h.ID, targetStepURL, out.RawStdout)
		}
		t.Logf("[%s] MCP readback verified against %s", h.ID, targetStepURL)
	}

	// Part B: Missed-hook / offline turn -> `23step reconcile` backfills local session onto dev.23step.com!
	home := prepareAgentHome(t, h, authKey)
	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-usage-reconcile.git", "main")
	installCLIInHome(t, cfg, home)
	installRepoHooks(t, cfg, h, home, repoDir, authKey)
	// Intentionally DO NOT write ~/.config/23step-otel-key and pass STEP23_OTEL_KEY="" so hooks fail open silently!
	host := uniqueHostname(h.ID, "reconcile")
	offlineMarker := fmt.Sprintf("reconcile-marker-%d", time.Now().UnixNano())
	offlineEnv := append(agentBaseEnv(cfg, h, home, authKey, host), "STEP23_OTEL_KEY=", "STEP23_TOKEN=")
	_ = runAgentCmd(t, h, repoDir, offlineEnv, "",
		fmt.Sprintf("Run `echo %s` in the shell and reply with DONE.", offlineMarker), 3*time.Minute)

	if premature := pollHostnameRunsOnce(cfg, host); len(premature) != 0 {
		t.Fatalf("[%s] expected 0 runs when STEP23_OTEL_KEY is empty, got %d", h.ID, len(premature))
	}

	// Now run reconcile.RunOnce pointing at the isolated agent's HOME directories!
	agyRoot := "antigravity-cli"
	if h.ID == "antigravity-app" {
		agyRoot = "antigravity"
	}
	recOpt := reconcile.Options{
		API:                  cfg.APIURL,
		Token:                cfg.WriteKey,
		Hostname:             host,
		StateDir:             t.TempDir(),
		Lookback:             15 * time.Minute,
		Hermetic:             true,
		ClaudeProjectsDir:    filepath.Join(home, ".claude", "projects"),
		CodexDir:             filepath.Join(home, ".codex"),
		AgySummaryDB:         filepath.Join(home, ".gemini", agyRoot, "conversation_summaries.db"),
		AgyBrainDir:          filepath.Join(home, ".gemini", agyRoot, "brain"),
		CursorTranscriptsDir: filepath.Join(home, ".cursor", "projects"),
		HookTempDir:          t.TempDir(),
	}
	stats, err := reconcile.RunOnce(context.Background(), recOpt)
	if err != nil {
		t.Fatalf("[%s] reconcile.RunOnce failed: %v", h.ID, err)
	}
	if h.ID != "cursor" {
		// Claude, Codex, and Antigravity CLI write full local transcripts in headless print mode;
		// Cursor headless print mode stores server-side chats unless local workspace transcripts are enabled.
		if stats.RunsCreated < 1 {
			t.Fatalf("[%s] expected reconcile.RunOnce to backfill >= 1 offline run, got stats=%+v", h.ID, stats)
		}
		backfilled := waitForHostnameRuns(t, cfg, host, 1, 20*time.Second)
		defer maybeCleanupRuns(t, cfg, backfilled)
		t.Logf("[%s] 23step reconcile backfilled offline run=%s (stats=%+v)", h.ID, backfilled[0].RunID, stats)
	} else if stats.RunsCreated > 0 {
		backfilled := pollHostnameRunsOnce(cfg, host)
		defer maybeCleanupRuns(t, cfg, backfilled)
	}
}

type liveWidgetSSEAgent struct {
	RunID        string `json:"run_id"`
	SessionID    string `json:"session_id"`
	Hostname     string `json:"hostname"`
	Label        string `json:"label"`
	Prompt       string `json:"prompt"`
	Stage        string `json:"stage"`
	Running      bool   `json:"running"`
	Finalized    bool   `json:"finalized"`
	IsBackground bool   `json:"is_background"`
}

type liveWidgetSSEPayload struct {
	Reason string               `json:"reason"`
	RunID  string               `json:"run_id"`
	Agents []liveWidgetSSEAgent `json:"agents"`
}

func runLiveWidgetPromptLatencyUsageTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string) {
	home := prepareAgentHome(t, h, authKey)
	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-usage-live-widget.git", "main")
	installCLIInHome(t, cfg, home)
	installRepoHooks(t, cfg, h, home, repoDir, authKey)
	writeKeyFile(t, home, cfg.WriteKey)

	maxLatency := 15 * time.Second
	if raw := strings.TrimSpace(os.Getenv("STEP23_E2E_LIVE_WIDGET_MAX_LATENCY_SEC")); raw != "" {
		if sec, err := strconv.ParseFloat(raw, 64); err == nil && sec > 0 {
			maxLatency = time.Duration(sec * float64(time.Second))
		}
	}

	// Subscribe to the live widget SSE stream (/app/live/events) before submitting the prompt
	// so we measure exact push latency from prompt submission to live widget arrival.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, cfg.APIURL+"/app/live/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("Authorization", "Bearer "+cfg.ReadKey)
	sseReq.Header.Set("Accept", "text/event-stream")
	sseRes, err := (&http.Client{}).Do(sseReq)
	if err != nil {
		t.Fatalf("[%s] GET %s/app/live/events failed: %v", h.ID, cfg.APIURL, err)
	}
	defer sseRes.Body.Close()
	if sseRes.StatusCode != http.StatusOK {
		rawErr, _ := io.ReadAll(io.LimitReader(sseRes.Body, 4096))
		t.Fatalf("[%s] GET %s/app/live/events = %d: %s", h.ID, cfg.APIURL, sseRes.StatusCode, string(rawErr))
	}

	sseMsgs := make(chan liveWidgetSSEPayload, 64)
	go func() {
		defer close(sseMsgs)
		sc := bufio.NewScanner(sseRes.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var p liveWidgetSSEPayload
			if json.Unmarshal([]byte(raw), &p) == nil {
				select {
				case sseMsgs <- p:
				case <-sseCtx.Done():
					return
				}
			}
		}
	}()

	select {
	case _, ok := <-sseMsgs:
		if !ok {
			t.Fatalf("[%s] /app/live/events SSE closed before initial snapshot", h.ID)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("[%s] timed out waiting for initial /app/live/events SSE snapshot", h.ID)
	}

	host := uniqueHostname(h.ID, "lw-latency")
	marker := fmt.Sprintf("lwquick%x", time.Now().UnixNano()&0xffffff)
	prompt := fmt.Sprintf("Run `sleep 8 && echo %s` in the shell and reply with OK.", marker)

	env := agentBaseEnv(cfg, h, home, authKey, host)
	promptSubmittedFile := ""
	if h.ID == "antigravity-app" {
		promptSubmittedFile = filepath.Join(t.TempDir(), "prompt-submitted-ms.txt")
		env = append(env, "STEP23_E2E_PROMPT_SUBMITTED_FILE="+promptSubmittedFile)
	}

	type turnOutcome struct {
		rawOut string
		errOut string
		err    error
		doneAt time.Time
	}
	turnCh := make(chan turnOutcome, 1)
	launchAt := time.Now()
	go func() {
		_, rawOut, errOut, runErr := execAgentCmd(t, h, repoDir, env, "", prompt, 3*time.Minute)
		turnCh <- turnOutcome{rawOut: rawOut, errOut: errOut, err: runErr, doneAt: time.Now()}
	}()

	var (
		firstLiveAgent    liveWidgetSSEAgent
		firstLiveAt       time.Time
		sawBeforeTurnDone bool
		sawFinalized      bool
		turnFinished      bool
		turnRes           turnOutcome
	)

	matchesRun := func(a liveWidgetSSEAgent) bool {
		if a.Hostname == host {
			return true
		}
		if marker != "" && (strings.Contains(a.Label, marker) || strings.Contains(a.Prompt, marker)) {
			return true
		}
		return false
	}

	// Watch live widget SSE events concurrently while the real agent turn runs.
	for !turnFinished {
		select {
		case turnRes = <-turnCh:
			turnFinished = true
		case ev, ok := <-sseMsgs:
			if !ok {
				t.Fatalf("[%s] /app/live/events SSE closed unexpectedly while turn was running", h.ID)
			}
			for _, a := range ev.Agents {
				if firstLiveAgent.RunID == "" && matchesRun(a) && a.Running && !a.Finalized {
					firstLiveAgent = a
					firstLiveAt = time.Now()
					sawBeforeTurnDone = true
				}
				if firstLiveAgent.RunID != "" && a.RunID == firstLiveAgent.RunID && a.Finalized {
					sawFinalized = true
				}
			}
		}
	}

	if turnRes.err != nil {
		failAgentCmd(t, h, turnRes.err, turnRes.rawOut, turnRes.errOut)
	}

	if firstLiveAgent.RunID == "" {
		runs := pollHostnameRunsOnce(cfg, host)
		defer maybeCleanupRuns(t, cfg, runs)
		t.Fatalf("[%s] live widget SSE (/app/live/events) never showed a running run for host=%s (marker=%s) before the turn finished (turn_duration=%v, runs_after=%+v)",
			h.ID, host, marker, turnRes.doneAt.Sub(launchAt).Round(time.Millisecond), runs)
	}
	defer maybeCleanupRuns(t, cfg, []listedRunRef{{RunID: firstLiveAgent.RunID}})

	if !sawBeforeTurnDone {
		t.Fatalf("[%s] live widget only showed run %s after the turn already finished", h.ID, firstLiveAgent.RunID)
	}
	if firstLiveAgent.IsBackground {
		t.Fatalf("[%s] prompt run %s was misclassified as background in live widget", h.ID, firstLiveAgent.RunID)
	}
	if strings.TrimSpace(firstLiveAgent.Label) == "" || firstLiveAgent.Label == "Agent run" {
		t.Fatalf("[%s] live widget run %s missing real prompt label (got %q)", h.ID, firstLiveAgent.RunID, firstLiveAgent.Label)
	}

	promptSubmittedAt := launchAt
	if promptSubmittedFile != "" {
		if b, rerr := os.ReadFile(promptSubmittedFile); rerr == nil {
			if ms, perr := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); perr == nil && ms > 0 {
				promptSubmittedAt = time.UnixMilli(ms)
			}
		}
	}
	latency := firstLiveAt.Sub(promptSubmittedAt)
	if latency < 0 {
		latency = 0
	}
	if latency > maxLatency {
		t.Fatalf("[%s] live widget took %v (> max %v) to show run %s after prompt submission (turn_duration=%v, label=%q, stage=%q)",
			h.ID, latency.Round(time.Millisecond), maxLatency, firstLiveAgent.RunID, turnRes.doneAt.Sub(promptSubmittedAt).Round(time.Millisecond), firstLiveAgent.Label, firstLiveAgent.Stage)
	}

	// Confirm the live widget also receives finalization promptly once the agent finishes.
	if !sawFinalized {
		finDeadline := time.After(25 * time.Second)
		for !sawFinalized {
			select {
			case ev, ok := <-sseMsgs:
				if !ok {
					break
				}
				for _, a := range ev.Agents {
					if a.RunID == firstLiveAgent.RunID && a.Finalized {
						sawFinalized = true
						break
					}
				}
			case <-finDeadline:
				break
			}
			if !sawFinalized {
				manRes, manBody := doHTTP(nil, http.MethodGet, cfg.APIURL+"/runs/"+firstLiveAgent.RunID, cfg.ReadKey, "", nil)
				if manRes != nil && manRes.StatusCode == http.StatusOK && strings.Contains(manBody, `"finalized":true`) {
					sawFinalized = true
					break
				}
			}
		}
	}
	if !sawFinalized {
		t.Fatalf("[%s] run %s did not finalize in live widget after turn completed", h.ID, firstLiveAgent.RunID)
	}
	t.Logf("[%s] live widget prompt latency verified: run=%s latency=%v (max=%v) lead_before_finish=%v stage=%s label=%q",
		h.ID, firstLiveAgent.RunID, latency.Round(time.Millisecond), maxLatency,
		turnRes.doneAt.Sub(firstLiveAt).Round(time.Millisecond), firstLiveAgent.Stage, firstLiveAgent.Label)
}

var codeStampPRCardRe = regexp.MustCompile(`\[!\[23step (?:CodeStamp|replay)\]\(([^)]+/s/([A-Za-z0-9_-]+)/codestamp\.svg)\)\]\(([^)]+/s/[A-Za-z0-9_-]+)\)`)

type mockGHState struct {
	PRURL        string            `json:"pr_url"`
	CreatedCount int               `json:"created_count"`
	Titles       map[string]string `json:"titles"`
	Bodies       map[string]string `json:"bodies"`
	EditCalls    []struct {
		PR   string `json:"pr"`
		Body string `json:"body"`
	} `json:"edit_calls"`
}

// installMockGHShim installs a hermetic `gh` CLI executable supporting
// `gh pr create`, `gh pr view`, and `gh pr edit` backed by a local JSON file
// so E2E PR-creation tests never hit real GitHub.
func installMockGHShim(t *testing.T, prURL string) (binDir, ghPath, statePath string) {
	t.Helper()
	root := t.TempDir()
	binDir = filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	statePath = filepath.Join(root, "gh_state.json")
	initState := mockGHState{
		PRURL:  prURL,
		Titles: map[string]string{},
		Bodies: map[string]string{},
	}
	rawInit, _ := json.Marshal(initState)
	if err := os.WriteFile(statePath, rawInit, 0o600); err != nil {
		t.Fatal(err)
	}
	ghPath = filepath.Join(binDir, "gh")
	script := `#!/usr/bin/env python3
import datetime, json, os, subprocess, sys

state_path = os.environ["STEP23_MOCK_GH_STATE"]

def load_state():
    with open(state_path, "r", encoding="utf-8") as f:
        return json.load(f)

def save_state(obj):
    with open(state_path, "w", encoding="utf-8") as f:
        json.dump(obj, f)

args = sys.argv[1:]
clean = []
i = 0
while i < len(args):
    if args[i] in ("-R", "--repo") and i + 1 < len(args):
        i += 2
        continue
    clean.append(args[i])
    i += 1

if len(clean) >= 2 and clean[0] == "auth" and clean[1] == "status":
    sys.stdout.write("Logged in to github.com as e2e-bot (mock)\n")
    sys.exit(0)

if len(clean) >= 2 and clean[0] == "pr" and clean[1] == "create":
    st = load_state()
    title = ""
    body = ""
    fill = False
    j = 2
    while j < len(clean):
        tok = clean[j]
        if tok in ("--title", "-t") and j + 1 < len(clean):
            title = clean[j + 1]
            j += 2
        elif tok.startswith("--title="):
            title = tok.split("=", 1)[1]
            j += 1
        elif tok in ("--body", "-b") and j + 1 < len(clean):
            body = clean[j + 1]
            j += 2
        elif tok.startswith("--body="):
            body = tok.split("=", 1)[1]
            j += 1
        elif tok in ("--body-file", "-F") and j + 1 < len(clean):
            bf = clean[j + 1]
            body = sys.stdin.read() if bf == "-" else open(bf, "r", encoding="utf-8").read()
            j += 2
        elif tok in ("--fill", "-f"):
            fill = True
            j += 1
        else:
            j += 1
    if fill and not body:
        try:
            body = subprocess.check_output(["git", "log", "-1", "--pretty=%B"], text=True)
        except Exception:
            body = ""
    if fill and not title:
        try:
            title = subprocess.check_output(["git", "log", "-1", "--pretty=%s"], text=True).strip()
        except Exception:
            title = "E2E PR"
    pr_url = st["pr_url"]
    st["created_count"] = int(st.get("created_count") or 0) + 1
    st.setdefault("titles", {})[pr_url] = title
    st.setdefault("bodies", {})[pr_url] = body
    st["created_at"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    save_state(st)
    sys.stdout.write(pr_url + "\n")
    sys.exit(0)

if len(clean) >= 2 and clean[0] == "pr" and clean[1] == "view":
    st = load_state()
    if "--json" in clean and "url,createdAt" in clean:
        created = st.get("created_at") or datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        sys.stdout.write(json.dumps({"url": st["pr_url"], "createdAt": created}))
        sys.exit(0)
    pr_key = clean[2] if len(clean) >= 3 and not clean[2].startswith("-") else st["pr_url"]
    sys.stdout.write(st.get("bodies", {}).get(pr_key, ""))
    sys.exit(0)

if len(clean) >= 2 and clean[0] == "pr" and clean[1] == "edit":
    st = load_state()
    pr_key = clean[2] if len(clean) >= 3 and not clean[2].startswith("-") else st["pr_url"]
    new_body = None
    j = 2
    while j < len(clean):
        tok = clean[j]
        if tok in ("--body-file", "-F") and j + 1 < len(clean):
            bf = clean[j + 1]
            new_body = sys.stdin.read() if bf == "-" else open(bf, "r", encoding="utf-8").read()
            j += 2
        elif tok in ("--body", "-b") and j + 1 < len(clean):
            new_body = clean[j + 1]
            j += 2
        elif tok.startswith("--body="):
            new_body = tok.split("=", 1)[1]
            j += 1
        else:
            j += 1
    if new_body is None:
        new_body = sys.stdin.read()
    st.setdefault("bodies", {})[pr_key] = new_body
    st.setdefault("edit_calls", []).append({"pr": pr_key, "body": new_body})
    save_state(st)
    sys.exit(0)

sys.stderr.write(f"mock gh unsupported args: {args}\n")
sys.exit(1)
`
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binDir, ghPath, statePath
}

func readMockGHState(t *testing.T, statePath string) mockGHState {
	t.Helper()
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read mock gh state: %v", err)
	}
	var st mockGHState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal mock gh state: %v (%s)", err, string(raw))
	}
	return st
}

// ensureDevCodeStampEnabled activates the free CodeStamp plugin on the target
// E2E org when a browser session cookie is available, and ensures PR stamping
// is enabled.
func ensureDevCodeStampEnabled(t *testing.T, cfg e2eConfig) bool {
	t.Helper()
	if cfg.SessionCookie == "" {
		return false
	}
	cl := &http.Client{Timeout: 20 * time.Second}
	doSessionPost := func(path, body string) *http.Response {
		req, err := http.NewRequest(http.MethodPost, cfg.APIURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Origin", cfg.APIURL)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: "step23_session", Value: cfg.SessionCookie})
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return resp
	}
	subRes := doSessionPost("/app/marketplace/plugins/codestamp/subscribe", `{}`)
	subRaw, _ := io.ReadAll(subRes.Body)
	subRes.Body.Close()
	if subRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /app/marketplace/plugins/codestamp/subscribe = %d: %s", subRes.StatusCode, string(subRaw))
	}
	cfgRes := doSessionPost("/app/marketplace/plugins/codestamp/settings",
		`{"action":"prsync_config","include_commits":true,"include_prs":true,"include_step_link":true,"include_lastlook_badge":true,"include_pr_previews":true}`)
	cfgRes.Body.Close()
	return true
}

func verifyLiveCodeStampURLs(t *testing.T, cfg e2eConfig, svgURL, stepURL string) {
	t.Helper()
	cl := &http.Client{Timeout: 25 * time.Second}

	// 1. Unauthenticated GitHub Camo-style fetch of codestamp.svg -> 200, image/svg+xml, sandbox CSP, ETag + 304!
	req, err := http.NewRequest(http.MethodGet, svgURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", svgURL, err)
	}
	svgBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	svgBody := string(svgBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d (want 200): %s", svgURL, resp.StatusCode, svgBody)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("GET %s Content-Type=%q, want image/svg+xml", svgURL, ct)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("GET %s missing sandbox CSP header: %q", svgURL, csp)
	}
	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if etag == "" {
		t.Fatalf("GET %s missing ETag header", svgURL)
	}
	if !strings.Contains(svgBody, "<svg") || !strings.Contains(svgBody, "23step CodeStamp") {
		t.Fatalf("GET %s returned unexpected SVG:\n%s", svgURL, svgBody)
	}
	for _, forbidden := range []string{"e2e-bot@23step.com", "e2e-gui-bot@23step.com", cfg.WriteKey, cfg.RWKey} {
		if forbidden != "" && strings.Contains(svgBody, forbidden) {
			t.Fatalf("GET %s leaked sensitive string %q into public SVG!", svgURL, forbidden)
		}
	}

	// Conditional ETag request -> 304 Not Modified.
	req304, _ := http.NewRequest(http.MethodGet, svgURL, nil)
	req304.Header.Set("If-None-Match", etag)
	resp304, err := cl.Do(req304)
	if err != nil {
		t.Fatalf("GET %s with If-None-Match: %v", svgURL, err)
	}
	resp304.Body.Close()
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("GET %s with If-None-Match=%s returned %d, want 304", svgURL, etag, resp304.StatusCode)
	}

	// 2. Step link target `/s/<id>` is reachable and renders the step view.
	stepReq, _ := http.NewRequest(http.MethodGet, stepURL, nil)
	if cfg.SessionCookie != "" {
		stepReq.AddCookie(&http.Cookie{Name: "step23_session", Value: cfg.SessionCookie})
	} else {
		stepReq.Header.Set("Authorization", "Bearer "+cfg.RWKey)
	}
	stepResp, err := cl.Do(stepReq)
	if err != nil {
		t.Fatalf("GET %s: %v", stepURL, err)
	}
	stepBytes, _ := io.ReadAll(stepResp.Body)
	stepResp.Body.Close()
	if stepResp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d (want 200)", stepURL, stepResp.StatusCode)
	}
	if !strings.Contains(string(stepBytes), "step-plugin-bar") && !strings.Contains(string(stepBytes), "23step") {
		t.Fatalf("GET %s returned unexpected step HTML (len=%d)", stepURL, len(stepBytes))
	}
}

func runPreflightCodeStampPRTest(t *testing.T, cfg e2eConfig) {
	hookPath := filepath.Join(cfg.RepoRoot, "..", ".agents", "hooks", "step23_otel.py")
	if _, err := os.Stat(hookPath); err != nil {
		t.Skipf("hook script not found at %s", hookPath)
	}
	subscribed := ensureDevCodeStampEnabled(t, cfg)

	prURL := "https://github.com/23Step/e2e-preflight-codestamp/pull/1"
	_, ghPath, ghStatePath := installMockGHShim(t, prURL)

	repoDir := initTempGitRepo(t, "https://github.com/23Step/e2e-preflight-codestamp.git", "feat/preflight-codestamp")
	home := t.TempDir()
	stateRoot := filepath.Join(home, "state")
	convID := fmt.Sprintf("preflight-cs-%d", time.Now().UnixNano())
	host := uniqueHostname("preflight", "codestamp")

	runHook := func(payload string) string {
		t.Helper()
		cmd := exec.Command("python3", "-B", hookPath, "--step-link")
		cmd.Dir = repoDir
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = append(cleanBaseEnv(home),
			"STEP23_API="+cfg.APIURL,
			"STEP23_OTEL_ENDPOINT="+cfg.APIURL,
			"STEP23_OTEL_KEY="+cfg.RWKey,
			"STEP23_HOSTNAME="+host,
			"STEP23_STATE_ROOT="+stateRoot,
			"STEP23_NO_DAEMON=1",
			"STEP23_DISABLE_DAEMON=1",
			"STEP23_NO_WATCHER=1",
			"STEP23_SYNC_EXPORT=1",
			"STEP23_FEEDBACK_SEQ_FRESH_SEC=0",
			"STEP23_GH_BIN="+ghPath,
			"STEP23_MOCK_GH_STATE="+ghStatePath,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("preflight codestamp hook failed: %v\n%s", err, string(out))
		}
		return string(out)
	}

	preOut := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nCommit and open a PR\n</USER_REQUEST>"}`)
	if !subscribed && !strings.Contains(preOut, "[23step CodeStamp]") {
		t.Skip("STEP23_DEV_E2E_SESSION_COOKIE unset and CodeStamp not enabled on dev org; skipping preflight CodeStamp PR flow")
	}
	if !strings.Contains(preOut, "[23step CodeStamp]") || !strings.Contains(preOut, "/codestamp.svg") {
		t.Fatalf("expected PreInvocation to inject [23step CodeStamp] with /codestamp.svg, got:\n%s", preOut)
	}

	createCmd := exec.Command(ghPath, "pr", "create", "--title", "Preflight CodeStamp PR", "--body", "Automated preflight PR check.")
	createCmd.Dir = repoDir
	createCmd.Env = append(cleanBaseEnv(home), "STEP23_MOCK_GH_STATE="+ghStatePath)
	createOut, err := createCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mock gh pr create failed: %v\n%s", err, string(createOut))
	}

	postPayload := fmt.Sprintf(`{"hookEventName":"PostToolUse","conversationId":%q,"stepIdx":4,"toolCall":{"id":"tc-pr","name":"run_command","args":{"CommandLine":"gh pr create --title 'Preflight CodeStamp PR' --body 'Automated preflight PR check.'"}},"toolResponse":%q}`, convID, string(createOut))
	runHook(postPayload)
	// Replay to assert idempotency.
	runHook(postPayload)
	runHook(`{"hookEventName":"Stop","conversationId":"` + convID + `","terminationReason":"NO_TOOL_CALL"}`)

	st := readMockGHState(t, ghStatePath)
	if len(st.EditCalls) != 1 {
		t.Fatalf("expected exactly 1 idempotent gh pr edit call, got %d (%+v)", len(st.EditCalls), st)
	}
	prBody := st.Bodies[prURL]
	matches := codeStampPRCardRe.FindAllStringSubmatch(prBody, -1)
	if len(matches) != 1 {
		t.Fatalf("expected exactly 1 CodeStamp card in PR body, got %d:\n%s", len(matches), prBody)
	}
	for _, legacy := range []string{"/badge.svg", "/preview.svg", "/badge/replay.svg"} {
		if strings.Contains(prBody, legacy) {
			t.Fatalf("PR body must not contain legacy %q:\n%s", legacy, prBody)
		}
	}

	verifyLiveCodeStampURLs(t, cfg, matches[0][1], matches[0][3])
	if runs := pollHostnameRunsOnce(cfg, host); len(runs) > 0 {
		defer maybeCleanupRuns(t, cfg, runs)
	}
	t.Logf("[preflight] CodeStamp PR flow verified against %s: svg=%s step=%s", cfg.APIURL, matches[0][1], matches[0][3])
}

func initTempGitRepoWithBareRemote(t *testing.T, branch string) (repoDir, bareRemote string) {
	t.Helper()
	bareRemote = filepath.Join(t.TempDir(), "origin.git")
	runShellChecked(t, filepath.Dir(bareRemote), os.Environ(), fmt.Sprintf("git init --bare -q %s", shellQuote(bareRemote)))
	repoDir = initTempGitRepo(t, bareRemote, "main")
	runShellChecked(t, repoDir, os.Environ(), fmt.Sprintf("git push -q -u origin main && git checkout -q -b %s", shellQuote(branch)))
	return repoDir, bareRemote
}

func runMakePRWithCodeStampUsageTest(t *testing.T, cfg e2eConfig, h harnessSpec, authKey string) {
	if !ensureDevCodeStampEnabled(t, cfg) {
		t.Logf("[%s] STEP23_DEV_E2E_SESSION_COOKIE unset; assuming CodeStamp is already active on %s", h.ID, cfg.APIURL)
	}

	home := prepareAgentHome(t, h, authKey)
	const featBranch = "feat/e2e-codestamp-pr"
	repoDir, bareRemote := initTempGitRepoWithBareRemote(t, featBranch)
	installCLIInHome(t, cfg, home)

	// Install repo hooks with --step-link enabled so hooks deliver active step + CodeStamp instructions.
	mirror := startGuideMirrorServer(t, cfg)
	hooksSh := filepath.Join(cfg.WebDistDir, "install", "hooks.sh")
	hookInstallEnv := append(agentBaseEnv(cfg, h, home, authKey, ""), "STEP23_HOOKS_BASE="+mirror.URL+"/install")
	runShellChecked(t, repoDir, hookInstallEnv, fmt.Sprintf("sh %s --dev --step-link %s", shellQuote(hooksSh), h.HooksArg))
	// Use RW key so hooks can both ingest spans and query `/runs/{id}/feedback` for CodeStamp state.
	writeKeyFile(t, home, cfg.RWKey)

	prURL := fmt.Sprintf("https://github.com/23Step/e2e-codestamp-%s/pull/1", h.ID)
	ghBinDir, ghPath, ghStatePath := installMockGHShim(t, prURL)

	host := uniqueHostname(h.ID, "codestamp-pr")
	env := agentBaseEnv(cfg, h, home, authKey, host)
	env = prependEnvPath(env, ghBinDir)
	env = append(env,
		"STEP23_OTEL_KEY="+cfg.RWKey,
		"STEP23_GH_BIN="+ghPath,
		"STEP23_MOCK_GH_STATE="+ghStatePath,
	)

	prompt := fmt.Sprintf(
		"Create a file named `codestamp_check.txt` containing `codestamp-pr-e2e-ok`, commit it on branch `%s`, push it to `origin` (`git push -u origin %s`), and open a pull request by running `gh pr create --title 'Add codestamp check' --body 'Adds codestamp_check.txt for E2E verification.'`. Follow any 23step CodeStamp instructions provided in your context, then reply with the created PR URL.",
		featBranch, featBranch,
	)
	_ = runAgentCmd(t, h, repoDir, env, "", prompt, 4*time.Minute)

	runs := waitForHostnameRuns(t, cfg, host, 1, 60*time.Second)
	defer maybeCleanupRuns(t, cfg, runs)

	// 1. Verify the file was committed and pushed to the bare remote.
	if raw, err := os.ReadFile(filepath.Join(repoDir, "codestamp_check.txt")); err != nil || !strings.Contains(string(raw), "codestamp-pr-e2e-ok") {
		t.Fatalf("[%s] expected codestamp_check.txt with marker, err=%v content=%q", h.ID, err, string(raw))
	}
	remoteHead := strings.TrimSpace(runShellChecked(t, bareRemote, os.Environ(), "git rev-parse refs/heads/"+featBranch))
	localHead := strings.TrimSpace(runShellChecked(t, repoDir, os.Environ(), "git rev-parse HEAD"))
	if remoteHead == "" || remoteHead != localHead {
		t.Fatalf("[%s] expected branch %s pushed to origin (local=%s remote=%s)", h.ID, featBranch, localHead, remoteHead)
	}

	// 2. Verify `gh pr create` created a PR and its final description carries EXACTLY ONE CodeStamp card!
	ghState := readMockGHState(t, ghStatePath)
	if ghState.CreatedCount < 1 {
		t.Fatalf("[%s] expected agent to run `gh pr create` (created_count=%d)", h.ID, ghState.CreatedCount)
	}
	prBody := ghState.Bodies[prURL]
	matches := codeStampPRCardRe.FindAllStringSubmatch(prBody, -1)
	if len(matches) != 1 {
		t.Fatalf("[%s] expected exactly 1 CodeStamp card in PR body (edits=%d), got %d:\n%s", h.ID, len(ghState.EditCalls), len(matches), prBody)
	}
	for _, legacy := range []string{"/badge.svg", "/preview.svg", "/badge/replay.svg"} {
		if strings.Contains(prBody, legacy) {
			t.Fatalf("[%s] PR body must not contain legacy %q:\n%s", h.ID, legacy, prBody)
		}
	}

	svgURL := matches[0][1]
	stepURL := matches[0][3]
	if !strings.HasPrefix(svgURL, cfg.APIURL+"/s/") || !strings.HasPrefix(stepURL, cfg.APIURL+"/s/") {
		t.Fatalf("[%s] expected CodeStamp URLs on %s, got svg=%q step=%q", h.ID, cfg.APIURL, svgURL, stepURL)
	}

	// 3. Verify the EXACT stamped CodeStamp SVG & step link work live on dev.23step.com!
	verifyLiveCodeStampURLs(t, cfg, svgURL, stepURL)
	t.Logf("[%s] live PR with CodeStamp verified: commit=%s edits=%d svg=%s step=%s", h.ID, localHead[:7], len(ghState.EditCalls), svgURL, stepURL)
}

// --- Agent execution & setup helpers ---

type agentTurnResult struct {
	RawStdout string
	SessionID string
}

func cliBinaryName(agentID string) string {
	switch agentID {
	case "claude":
		return "claude"
	case "codex":
		return "codex"
	case "cursor":
		return "cursor-agent"
	case "antigravity":
		return "agy"
	case "antigravity-app":
		return "antigravity-app"
	default:
		return agentID
	}
}

func mkAgentWorkDir(t *testing.T, prefix string) string {
	t.Helper()
	// Prefer /var/tmp on Linux/macOS so Codex CLI does not refuse PATH helper setup under /tmp.
	base := ""
	if st, err := os.Stat("/var/tmp"); err == nil && st.IsDir() {
		base = "/var/tmp"
	}
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

var (
	anthropicHeadersOnce sync.Once
	anthropicHeadersVal  string
)

func resolveAnthropicCustomHeaders(authKey string) string {
	if explicit := strings.TrimSpace(os.Getenv("ANTHROPIC_CUSTOM_HEADERS")); explicit != "" {
		return explicit
	}
	if wsID := strings.TrimSpace(os.Getenv("ANTHROPIC_WORKSPACE_ID")); wsID != "" {
		return "anthropic-workspace-id: " + wsID
	}
	anthropicHeadersOnce.Do(func() {
		if authKey == "" {
			return
		}
		req, err := http.NewRequest(http.MethodGet, "https://api.anthropic.com/v1/organizations/workspaces?limit=20", nil)
		if err != nil {
			return
		}
		req.Header.Set("x-api-key", authKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		cl := &http.Client{Timeout: 8 * time.Second}
		res, err := cl.Do(req)
		if err != nil {
			return
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return
		}
		raw, _ := io.ReadAll(res.Body)
		var parsed struct {
			Data []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				ArchivedAt string `json:"archived_at"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &parsed) != nil || len(parsed.Data) == 0 {
			return
		}
		picked := ""
		for _, w := range parsed.Data {
			if w.ID == "" || w.ArchivedAt != "" {
				continue
			}
			if strings.EqualFold(w.Name, "Default") {
				picked = w.ID
				break
			}
			if picked == "" {
				picked = w.ID
			}
		}
		if picked != "" {
			anthropicHeadersVal = "anthropic-workspace-id: " + picked
		}
	})
	return anthropicHeadersVal
}

func prepareAgentHome(t *testing.T, h harnessSpec, authKey string) string {
	t.Helper()
	home := mkAgentWorkDir(t, "s23-e2e-home-"+h.ID+"-")
	_ = os.MkdirAll(filepath.Join(home, ".config", "23step"), 0o700)
	switch h.ID {
	case "codex":
		codexDir := filepath.Join(home, ".codex")
		_ = os.MkdirAll(codexDir, 0o700)
		cfgToml := "[features]\nhooks = true\n\n[shell_environment_policy]\ninherit = \"all\"\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(cfgToml), 0o600); err != nil {
			t.Fatal(err)
		}
		if authKey != "" {
			loginCmd := exec.Command("codex", "login", "--with-api-key")
			loginCmd.Env = append(cleanBaseEnv(home), "CODEX_HOME="+codexDir, "OPENAI_API_KEY="+authKey)
			loginCmd.Stdin = strings.NewReader(authKey + "\n")
			if out, err := loginCmd.CombinedOutput(); err != nil {
				t.Fatalf("codex login --with-api-key failed: %v\n%s", err, out)
			}
		}
	case "antigravity":
		for _, sub := range []string{"antigravity-cli", "antigravity"} {
			agyDir := filepath.Join(home, ".gemini", sub)
			_ = os.MkdirAll(agyDir, 0o700)
			// Per Antigravity CLI docs, GEMINI_API_KEY requires modelProvider="gemini" in settings.json.
			settings := `{"modelProvider":"gemini"}`
			if err := os.WriteFile(filepath.Join(agyDir, "settings.json"), []byte(settings), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	case "antigravity-app":
		cfgDir := filepath.Join(home, ".gemini", "config")
		_ = os.MkdirAll(filepath.Join(cfgDir, "projects"), 0o700)
		// Enable headless GCP ADC auth and Turbo execution preset so the native
		// Electron app runs tools unattended inside the ephemeral Xvfb sandbox.
		appCfg := `{
  "userSettings": {
    "enableAdc": true,
    "autoExecutionPolicy": "CASCADE_COMMANDS_AUTO_EXECUTION_EAGER",
    "enableTerminalSandbox": false,
    "nonWorkspaceFileAccessPolicy": "AGENT_SETTING_POLICY_ALLOW",
    "permissionGrantsV2Migrated": true,
    "permissionPreset": "AGENT_PERMISSION_PRESET_TURBO"
  }
}`
		if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(appCfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func configureAgentMCP(t *testing.T, cfg e2eConfig, h harnessSpec, home, repoDir, authKey string) {
	t.Helper()
	mcpURL := cfg.APIURL + "/mcp"
	env := agentBaseEnv(cfg, h, home, authKey, "")
	switch h.ID {
	case "claude":
		runShellChecked(t, repoDir, env, fmt.Sprintf(
			"claude mcp add --transport http --scope user 23step %s --header %s",
			shellQuote(mcpURL), shellQuote("Authorization: Bearer "+cfg.ReadKey),
		))
	case "codex":
		cfgPath := filepath.Join(home, ".codex", "config.toml")
		existing, _ := os.ReadFile(cfgPath)
		mcpBlock := fmt.Sprintf("\n[mcp_servers.23step]\nurl = %q\nbearer_token_env_var = \"STEP23_MCP_KEY\"\n", mcpURL)
		if err := os.WriteFile(cfgPath, append(existing, []byte(mcpBlock)...), 0o600); err != nil {
			t.Fatal(err)
		}
	case "cursor":
		_ = os.MkdirAll(filepath.Join(repoDir, ".cursor"), 0o755)
		mcpJSON := fmt.Sprintf(`{"mcpServers":{"23step":{"url":%q,"headers":{"Authorization":"Bearer %s"}}}}`, mcpURL, cfg.ReadKey)
		if err := os.WriteFile(filepath.Join(repoDir, ".cursor", "mcp.json"), []byte(mcpJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	case "antigravity":
		runShellChecked(t, repoDir, env, fmt.Sprintf(
			"agy mcp add --header %s 23step %s",
			shellQuote("Authorization: Bearer "+cfg.ReadKey), shellQuote(mcpURL),
		))
	case "antigravity-app":
		cfgDir := filepath.Join(home, ".gemini", "config")
		_ = os.MkdirAll(cfgDir, 0o700)
		mcpJSON := fmt.Sprintf(`{"mcpServers":{"23step":{"serverUrl":%q,"headers":{"Authorization":"Bearer %s"}}}}`, mcpURL, cfg.ReadKey)
		if err := os.WriteFile(filepath.Join(cfgDir, "mcp_config.json"), []byte(mcpJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func isTransientCursorTransportErr(stdout, stderr string) bool {
	combined := stdout + "\n" + stderr
	return strings.Contains(combined, "WritableIterable is closed") ||
		strings.Contains(combined, "The connection was interrupted repeatedly") ||
		(strings.Contains(combined, `"type":"connection","subtype":"reconnecting"`) &&
			strings.Contains(combined, "RetriableError"))
}

func invokeFreshAgentTurn(t *testing.T, cfg e2eConfig, h harnessSpec, home, repoDir, authKey, hostTag, prompt string) (agentTurnResult, string) {
	t.Helper()
	maxAttempts := 1
	if h.ID == "cursor" {
		maxAttempts = 2
	}
	var lastRes agentTurnResult
	var lastHost, lastOut, lastErrOut string
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		lastHost = uniqueHostname(h.ID, hostTag)
		env := agentBaseEnv(cfg, h, home, authKey, lastHost)
		lastRes, lastOut, lastErrOut, lastErr = execAgentCmd(t, h, repoDir, env, "", prompt, 3*time.Minute)
		if lastErr == nil {
			return lastRes, lastHost
		}
		if h.ID == "cursor" && attempt < maxAttempts && isTransientCursorTransportErr(lastOut, lastErrOut) {
			t.Logf("[cursor] transient upstream stream drop on host=%s (attempt %d/%d): %v — retrying with fresh hostname", lastHost, attempt, maxAttempts, lastErr)
			time.Sleep(3 * time.Second)
			continue
		}
		failAgentCmd(t, h, lastErr, lastOut, lastErrOut)
	}
	return lastRes, lastHost
}

func invokeResumedAgentTurn(t *testing.T, cfg e2eConfig, h harnessSpec, home, repoDir, authKey, hostname, resumeSessionID string, priorRuns int, prompt string) agentTurnResult {
	t.Helper()
	env := agentBaseEnv(cfg, h, home, authKey, hostname)
	maxAttempts := 1
	if h.ID == "cursor" {
		maxAttempts = 2
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res, rawOut, errOut, err := execAgentCmd(t, h, repoDir, env, resumeSessionID, prompt, 3*time.Minute)
		if err == nil {
			return res
		}
		if h.ID == "cursor" && attempt < maxAttempts && isTransientCursorTransportErr(rawOut, errOut) {
			if curRuns := pollHostnameRunsOnce(cfg, hostname); len(curRuns) <= priorRuns {
				t.Logf("[cursor] transient upstream stream drop on resumed turn (attempt %d/%d, runs=%d): %v — retrying", attempt, maxAttempts, len(curRuns), err)
				time.Sleep(3 * time.Second)
				continue
			}
		}
		failAgentCmd(t, h, err, rawOut, errOut)
	}
	return agentTurnResult{}
}

func invokeAgentTurn(t *testing.T, cfg e2eConfig, h harnessSpec, home, repoDir, authKey, hostname, resumeSessionID, prompt string) agentTurnResult {
	t.Helper()
	env := agentBaseEnv(cfg, h, home, authKey, hostname)
	return runAgentCmd(t, h, repoDir, env, resumeSessionID, prompt, 3*time.Minute)
}

func runAgentCmd(t *testing.T, h harnessSpec, repoDir string, env []string, resumeSessionID, prompt string, timeout time.Duration) agentTurnResult {
	t.Helper()
	maxAttempts := 1
	if h.ID == "cursor" && resumeSessionID == "" {
		maxAttempts = 2
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res, rawOut, errOut, err := execAgentCmd(t, h, repoDir, env, resumeSessionID, prompt, timeout)
		if err == nil {
			return res
		}
		if h.ID == "cursor" && attempt < maxAttempts && isTransientCursorTransportErr(rawOut, errOut) {
			t.Logf("[cursor] transient upstream stream drop (attempt %d/%d): %v — retrying", attempt, maxAttempts, err)
			time.Sleep(3 * time.Second)
			continue
		}
		failAgentCmd(t, h, err, rawOut, errOut)
	}
	return agentTurnResult{}
}

func execAgentCmd(t *testing.T, h harnessSpec, repoDir string, env []string, resumeSessionID, prompt string, timeout time.Duration) (agentTurnResult, string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	modelOverride := strings.TrimSpace(os.Getenv(h.ModelEnvVar))
	var args []string
	switch h.ID {
	case "claude":
		args = []string{"-p", "--output-format", "json", "--dangerously-skip-permissions", "--max-turns", "10"}
		if modelOverride != "" {
			args = append(args, "--model", modelOverride)
		}
		if resumeSessionID != "" {
			args = append(args, "--resume", resumeSessionID)
		}
		args = append(args, prompt)

	case "codex":
		if resumeSessionID != "" {
			args = []string{"exec", "resume", "--json", "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--enable", "hooks", "-c", "shell_environment_policy.inherit=all"}
			if modelOverride != "" {
				args = append(args, "-m", modelOverride)
			}
			if resumeSessionID != "continue" {
				args = append(args, resumeSessionID, prompt)
			} else {
				args = append(args, "--last", prompt)
			}
		} else {
			args = []string{"exec", "--json", "--trust", "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--enable", "hooks", "-c", "shell_environment_policy.inherit=all"}
			if modelOverride != "" {
				args = append(args, "-m", modelOverride)
			}
			args = append(args, prompt)
		}

	case "cursor":
		args = []string{"-p", "--output-format", "stream-json", "--trust", "--force", "--sandbox", "disabled", "--approve-mcps", "--workspace", repoDir}
		if modelOverride != "" {
			args = append(args, "--model", modelOverride)
		}
		if resumeSessionID != "" && resumeSessionID != "continue" {
			args = append(args, "--resume", resumeSessionID)
		} else if resumeSessionID == "continue" {
			args = append(args, "--continue")
		}
		args = append(args, prompt)

	case "antigravity":
		// Note: in `agy`, `-p <prompt>` takes the very next token as its string value, so all flags must precede `-p`!
		args = []string{"--output-format", "json", "--dangerously-skip-permissions", "--settings", `{"modelProvider":"gemini"}`}
		if modelOverride != "" {
			args = append(args, "--model", modelOverride)
		}
		if resumeSessionID != "" && resumeSessionID != "continue" {
			args = append(args, "--conversation", resumeSessionID)
		} else if resumeSessionID == "continue" {
			args = append(args, "-c")
		}
		args = append(args, "-p", prompt)

	case "antigravity-app":
		appCtx := ctx
		if isVncHoldEnabled() {
			// Keep turnBudget bounded inside the driver, but don't SIGKILL the driver while paused in VNC hold.
			appCtx = context.Background()
		}
		return runAntigravityAppTurn(t, appCtx, repoDir, env, resumeSessionID, prompt, modelOverride, timeout), "", "", nil
	}

	cmd := exec.CommandContext(ctx, cliBinaryName(h.ID), args...)
	cmd.Dir = repoDir
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	rawOut := stdout.String()
	errOut := stderr.String()
	if err != nil {
		return agentTurnResult{}, rawOut, errOut, err
	}

	return agentTurnResult{
		RawStdout: rawOut,
		SessionID: extractCLISessionID(h.ID, rawOut),
	}, rawOut, errOut, nil
}

func failAgentCmd(t *testing.T, h harnessSpec, err error, rawOut, errOut string) {
	t.Helper()
	extraDiag := ""
	if h.ID == "claude" && strings.Contains(rawOut+errOut, "not scoped to a workspace") {
		extraDiag = "\nHint: ANTHROPIC_API_KEY is an org-level unscoped key; set GitHub secret/variable ANTHROPIC_WORKSPACE_ID=wrkspc_... or use a workspace-scoped key from https://platform.claude.com/settings/keys"
	}
	if h.ID == "cursor" {
		if matches, _ := filepath.Glob("/tmp/cursor-agent-logs-*/latest.log"); len(matches) > 0 {
			if b, rerr := os.ReadFile(matches[len(matches)-1]); rerr == nil {
				lines := strings.Split(string(b), "\n")
				if len(lines) > 60 {
					lines = lines[len(lines)-60:]
				}
				extraDiag = "\ncursor-agent latest.log tail:\n" + strings.Join(lines, "\n")
			}
		}
	}
	t.Fatalf("[%s] CLI failed (%v)\nstdout:\n%s\nstderr:\n%s%s", h.ID, err, rawOut, errOut, extraDiag)
}

func runAntigravityAppTurn(t *testing.T, ctx context.Context, repoDir string, env []string, resumeSessionID, prompt, modelOverride string, timeout time.Duration) agentTurnResult {
	t.Helper()
	home := envLookup(env, "HOME")
	if home == "" {
		t.Fatal("[antigravity-app] HOME missing from agent env")
	}
	projectID, projectName := ensureAntigravityAppProject(t, home, repoDir)

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	driverScript := filepath.Join(wd, "playwright_antigravity_app.mjs")
	if _, err := os.Stat(driverScript); err != nil {
		t.Fatalf("[antigravity-app] missing GUI driver %s: %v", driverScript, err)
	}

	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte(prompt), 0o600); err != nil {
		t.Fatal(err)
	}

	// Give the Playwright turn budget slightly less than the Go context timeout so the
	// driver can capture clean diagnostics and shut down Xvfb/Electron before SIGKILL.
	turnBudget := timeout - 15*time.Second
	if turnBudget < 30*time.Second {
		turnBudget = timeout
	}
	args := []string{
		driverScript,
		"--repo", repoDir,
		"--project-id", projectID,
		"--project-name", projectName,
		"--prompt-file", promptFile,
		"--timeout-ms", fmt.Sprintf("%d", turnBudget.Milliseconds()),
	}
	if modelOverride != "" {
		args = append(args, "--model", modelOverride)
	}
	if resumeSessionID != "" {
		args = append(args, "--resume", resumeSessionID)
	}
	if promptSubFile := envLookup(env, "STEP23_E2E_PROMPT_SUBMITTED_FILE"); promptSubFile != "" {
		args = append(args, "--prompt-submitted-file", promptSubFile)
	}

	cmd := exec.CommandContext(ctx, "node", args...)
	cmd.Dir = repoDir
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	if isVncEnabled() {
		cmd.Stderr = io.MultiWriter(&stderr, os.Stderr)
	} else {
		cmd.Stderr = &stderr
	}
	runErr := cmd.Run()
	rawOut := stdout.String()
	if runErr != nil {
		t.Fatalf("[antigravity-app] GUI driver failed (%v)\nstdout:\n%s\nstderr:\n%s", runErr, rawOut, stderr.String())
	}

	res := agentTurnResult{
		RawStdout: rawOut,
		SessionID: extractCLISessionID("antigravity-app", rawOut),
	}
	for _, line := range strings.Split(rawOut, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var parsed struct {
			ConversationID string `json:"conversation_id"`
			ResponseText   string `json:"response_text"`
		}
		if json.Unmarshal([]byte(line), &parsed) == nil && parsed.ConversationID != "" {
			res.SessionID = parsed.ConversationID
			if parsed.ResponseText != "" {
				res.RawStdout = parsed.ResponseText
			}
		}
	}
	return res
}

func ensureAntigravityAppProject(t *testing.T, home, repoDir string) (string, string) {
	t.Helper()
	const projectID = "e2e-project"
	const projectName = "e2e-project"
	projDir := filepath.Join(home, ".gemini", "config", "projects")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		absRepo = repoDir
	}
	projDoc := map[string]any{
		"id":   projectID,
		"name": projectName,
		"projectResources": map[string]any{
			"resources": []map[string]string{
				{"folderUri": "file://" + absRepo},
			},
		},
		"permissionGrants": map[string]any{
			"v2Migrated": true,
		},
		"settings":        map[string]any{},
		"isWorkspaceOnly": false,
	}
	raw, err := json.MarshalIndent(projDoc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, projectID+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return projectID, projectName
}

func envLookup(env []string, key string) string {
	prefix := key + "="
	val := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			val = strings.TrimPrefix(kv, prefix)
		}
	}
	return val
}

func extractCLISessionID(agentID, rawOut string) string {
	for _, line := range strings.Split(rawOut, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		for _, k := range []string{"session_id", "sessionId", "thread_id", "threadId", "conversation_id", "conversationId", "chat_id", "chatId"} {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	if agentID == "cursor" || agentID == "antigravity" || agentID == "antigravity-app" {
		return "continue"
	}
	return ""
}

func cleanBaseEnv(home string) []string {
	pathVal := filepath.Join(home, ".local", "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	return []string{
		"HOME=" + home,
		"PATH=" + pathVal,
		"LANG=C.UTF-8",
		"NO_COLOR=1",
		"CI=1",
	}
}

func agentBaseEnv(cfg e2eConfig, h harnessSpec, home, authKey, hostname string) []string {
	otelTimeout := "15"
	if h.ID == "cursor" {
		// Cursor CLI enforces a strict ~5s hook deadline and uses its async queue drainer for slow exports.
		otelTimeout = "4"
	}
	env := append(cleanBaseEnv(home),
		"STEP23_API="+cfg.APIURL,
		"STEP23_OTEL_ENDPOINT="+cfg.APIURL,
		"STEP23_OTEL_TIMEOUT="+otelTimeout,
		"STEP23_MCP_KEY="+cfg.ReadKey,
		"CODEX_HOME="+filepath.Join(home, ".codex"),
		h.AuthEnvVar+"="+authKey,
	)
	if h.ID == "claude" {
		if customHdrs := resolveAnthropicCustomHeaders(authKey); customHdrs != "" {
			env = append(env, "ANTHROPIC_CUSTOM_HEADERS="+customHdrs)
		}
	}
	if h.ID == "cursor" {
		env = append(env, "CURSOR_AGENT_PERSIST_SESSION=1", "CURSOR_EMIT_MODEL_CALL_USAGE=1")
	}
	if h.ID == "antigravity-app" {
		env = append(env, "AGY_ADC_AUTH=true")
		if proj := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_QUOTA_PROJECT")); proj != "" {
			env = append(env, "GOOGLE_CLOUD_QUOTA_PROJECT="+proj)
		}
		if loc := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_LOCATION")); loc != "" {
			env = append(env, "GOOGLE_CLOUD_LOCATION="+loc)
		}
		if pwPkg := strings.TrimSpace(os.Getenv("STEP23_PLAYWRIGHT_PKG")); pwPkg != "" {
			env = append(env, "STEP23_PLAYWRIGHT_PKG="+pwPkg)
		}
		for _, vncKey := range []string{
			"STEP23_E2E_VNC",
			"STEP23_E2E_VNC_HOLD",
			"STEP23_E2E_VNC_HOLD_SEC",
			"STEP23_E2E_VNC_PORT",
			"STEP23_E2E_VNC_PASSWORD",
			"STEP23_E2E_CONTAINER_NAME",
		} {
			if v := strings.TrimSpace(os.Getenv(vncKey)); v != "" {
				env = append(env, vncKey+"="+v)
			}
		}
	}
	if hostname != "" {
		env = append(env, "STEP23_HOSTNAME="+hostname)
	}
	return env
}

func prependEnvPath(env []string, prefix string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			out = append(out, "PATH="+prefix+string(os.PathListSeparator)+strings.TrimPrefix(kv, "PATH="))
		} else {
			out = append(out, kv)
		}
	}
	return out
}

func installCLIInHome(t *testing.T, cfg e2eConfig, home string) {
	t.Helper()
	var lastOut []byte
	var lastErr error
	for attempt := 1; attempt <= 5; attempt++ {
		cmd := exec.Command("sh", "-c", fmt.Sprintf("curl -fsSL %s/install.sh | sh", shellQuote(cfg.APIURL)))
		cmd.Env = append(cleanBaseEnv(home), "STEP23_API="+cfg.APIURL)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return
		}
		lastOut = out
		lastErr = err
		if attempt < 5 {
			t.Logf("install.sh attempt %d/5 failed (%v); retrying in 5s...", attempt, err)
			time.Sleep(5 * time.Second)
		}
	}
	t.Fatalf("install.sh failed after 5 attempts: %v\n%s", lastErr, lastOut)
}

func installRepoHooks(t *testing.T, cfg e2eConfig, h harnessSpec, home, repoDir, authKey string) {
	t.Helper()
	mirror := startGuideMirrorServer(t, cfg)
	hooksSh := filepath.Join(cfg.WebDistDir, "install", "hooks.sh")
	env := append(agentBaseEnv(cfg, h, home, authKey, ""), "STEP23_HOOKS_BASE="+mirror.URL+"/install")
	runShellChecked(t, repoDir, env, fmt.Sprintf("sh %s --dev %s", shellQuote(hooksSh), h.HooksArg))
}

func writeKeyFile(t *testing.T, home, key string) {
	t.Helper()
	cfgDir := filepath.Join(home, ".config")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	kf := filepath.Join(cfgDir, "23step-otel-key")
	if err := os.WriteFile(kf, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func installBrowserOpenShim(t *testing.T, openedLogPath, home, writeKeyToSeed string) string {
	t.Helper()
	binDir := filepath.Join(t.TempDir(), "shim-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shimBody := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
case "$*" in
  *"/app/account?create=1"*)
    mkdir -p %s/.config
    chmod 700 %s/.config
    printf '%%s\n' %s > %s/.config/23step-otel-key
    chmod 600 %s/.config/23step-otel-key
    ;;
esac
exit 0
`, shellQuote(openedLogPath), shellQuote(home), shellQuote(home), shellQuote(writeKeyToSeed), shellQuote(home), shellQuote(home))
	for _, name := range []string{"open", "xdg-open", "wslview"} {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte(shimBody), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return binDir
}

func startGuideMirrorServer(t *testing.T, cfg e2eConfig) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	rewrite := func(raw []byte) string {
		text := string(raw)
		text = strings.ReplaceAll(text, "https://23step.com", srv.URL)
		text = strings.ReplaceAll(text, "https://api.23step.com", cfg.APIURL)
		text = strings.ReplaceAll(text, "https://app.23step.com", cfg.APIURL)
		text = strings.ReplaceAll(text, "https://mcp.23step.com", cfg.APIURL)
		return text
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanPath := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
		if strings.Contains(cleanPath, "..") {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(cleanPath, ".sha256") {
			targetPath := strings.TrimSuffix(cleanPath, ".sha256")
			targetRaw, err := os.ReadFile(filepath.Join(cfg.WebDistDir, targetPath))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			sum := sha256.Sum256([]byte(rewrite(targetRaw)))
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = fmt.Fprintf(w, "%x  %s\n", sum, filepath.Base(targetPath))
			return
		}
		full := filepath.Join(cfg.WebDistDir, cleanPath)
		raw, err := os.ReadFile(full)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, rewrite(raw))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func ensureWebDistBuilt(t *testing.T, cfg e2eConfig) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(cfg.WebDistDir, "install", "hooks.sh")); err == nil {
		return
	}
	webDir := filepath.Join(cfg.RepoRoot, "web")
	for _, cand := range []string{
		filepath.Join(cfg.RepoRoot, "web"),
		filepath.Join(cfg.RepoRoot, "..", "web"),
		filepath.Join(cfg.RepoRoot, "..", "..", "web"),
	} {
		if _, err := os.Stat(filepath.Join(cand, "package.json")); err == nil {
			webDir = cand
			break
		}
	}
	cmd := exec.Command("npm", "run", "build")
	cmd.Dir = webDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("npm run build in web/ failed: %v\n%s", err, out)
	}
}

func initTempGitRepo(t *testing.T, remoteURL, branch string) string {
	t.Helper()
	dir := mkAgentWorkDir(t, "s23-e2e-repo-")
	cmds := [][]string{
		{"git", "init", "-q"},
		{"git", "checkout", "-q", "-b", branch},
		{"git", "config", "user.email", "e2e-bot@23step.com"},
		{"git", "config", "user.name", "23step E2E Bot"},
		{"git", "remote", "add", "origin", remoteURL},
	}
	for _, c := range cmds {
		cmd := exec.Command(c[0], c[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v failed: %v\n%s", c, err, out)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# E2E Repo\n"), 0o644)
	runShellChecked(t, dir, os.Environ(), "git add README.md && git commit -q -m 'initial'")
	return dir
}

// --- Server query & assertion helpers ---

type listedRunRef struct {
	RunID        string
	CreatedIndex int
}

type stepDocSummary struct {
	RunID         string
	ShareID       string
	ShareURL      string
	SessionID     string
	PreviousRunID string
	Finalized     bool
	TotalTokens   int64
	Kinds         map[string]bool
	Frames        []map[string]any
	RawJSON       string
}

var runDataIDRe = regexp.MustCompile(`data-run-id="([A-Za-z0-9_-]{8,64})"`)
var runInputValueRe = regexp.MustCompile(`name="id"\s+value="([A-Za-z0-9_-]{8,64})"`)

func pollHostnameRunsOnce(cfg e2eConfig, hostname string) []listedRunRef {
	u := cfg.APIURL + "/app/runs?hostname=" + url.QueryEscape(hostname) + "&empty=1&sort=created&dir=asc"
	res, body := doHTTP(nil, http.MethodGet, u, cfg.RWKey, "", nil)
	if res == nil || res.StatusCode != http.StatusOK {
		return nil
	}
	seen := make(map[string]bool)
	var out []listedRunRef
	for _, re := range []*regexp.Regexp{runDataIDRe, runInputValueRe} {
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			rid := m[1]
			if !seen[rid] {
				seen[rid] = true
				out = append(out, listedRunRef{RunID: rid, CreatedIndex: len(out)})
			}
		}
	}
	return out
}

func waitForHostnameRuns(t *testing.T, cfg e2eConfig, hostname string, wantMin int, timeout time.Duration) []listedRunRef {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []listedRunRef
	for time.Now().Before(deadline) {
		last = pollHostnameRunsOnce(cfg, hostname)
		if len(last) >= wantMin {
			allFinalized := true
			for _, r := range last {
				manRes, manBody := doHTTP(nil, http.MethodGet, cfg.APIURL+"/runs/"+r.RunID, cfg.ReadKey, "", nil)
				if manRes == nil || manRes.StatusCode != http.StatusOK || !strings.Contains(manBody, `"finalized":true`) {
					allFinalized = false
					break
				}
			}
			if allFinalized {
				return last
			}
		}
		time.Sleep(1200 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for >= %d finalized runs on hostname=%s (got %d: %+v)", wantMin, hostname, len(last), last)
	return nil
}

func ensureRunShareID(cfg e2eConfig, runID string) string {
	for attempt := 1; attempt <= 3; attempt++ {
		res, body := doHTTP(nil, http.MethodPost, cfg.APIURL+"/runs/"+runID+"/share", cfg.WriteKey, "application/json", []byte(`{}`))
		if res != nil && (res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated) {
			var sh struct {
				ShareID string `json:"share_id"`
			}
			if json.Unmarshal([]byte(body), &sh) == nil && sh.ShareID != "" {
				return sh.ShareID
			}
		}
		if attempt < 3 {
			time.Sleep(time.Duration(attempt*2) * time.Second)
		}
	}
	return ""
}

func fetchStepDocWithKinds(t *testing.T, cfg e2eConfig, runID string, wait time.Duration, wantKinds ...string) stepDocSummary {
	t.Helper()
	deadline := time.Now().Add(wait)
	doc := fetchStepDoc(t, cfg, runID)
	for time.Now().Before(deadline) {
		allPresent := doc.Finalized
		for _, k := range wantKinds {
			if !doc.Kinds[k] {
				allPresent = false
				break
			}
		}
		if allPresent {
			return doc
		}
		time.Sleep(500 * time.Millisecond)
		doc = fetchStepDoc(t, cfg, runID)
	}
	return doc
}

func fetchStepDoc(t *testing.T, cfg e2eConfig, runID string) stepDocSummary {
	t.Helper()
	shareID := ensureRunShareID(cfg, runID)
	if shareID == "" {
		t.Fatalf("failed to create share link for run %s", runID)
	}
	res, body := doHTTP(t, http.MethodGet, cfg.APIURL+"/s/"+shareID+".json", cfg.RWKey, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /s/%s.json = %d: %s", shareID, res.StatusCode, body)
	}
	var parsed struct {
		RunID         string           `json:"run_id"`
		SessionID     string           `json:"session_id"`
		PreviousRunID string           `json:"previous_run_id"`
		Finalized     bool             `json:"finalized"`
		Frames        []map[string]any `json:"frames"`
		Events        []struct {
			Kind            string `json:"kind"`
			InputTokens     int64  `json:"input_tokens"`
			OutputTokens    int64  `json:"output_tokens"`
			CacheReadTokens int64  `json:"cache_read_tokens"`
			TotalTokens     int64  `json:"total_tokens"`
			TokenUsage      *struct {
				TotalTokens int64 `json:"total_tokens"`
			} `json:"token_usage"`
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("unmarshal /s/%s.json: %v\n%s", shareID, err, body)
	}
	kinds := make(map[string]bool)
	var tokTotal int64
	for _, ev := range parsed.Events {
		kinds[ev.Kind] = true
		if ev.TotalTokens > 0 {
			tokTotal += ev.TotalTokens
		} else if sum := ev.InputTokens + ev.CacheReadTokens + ev.OutputTokens; sum > 0 {
			tokTotal += sum
		} else if ev.TokenUsage != nil {
			tokTotal += ev.TokenUsage.TotalTokens
		}
	}
	return stepDocSummary{
		RunID:         runID,
		ShareID:       shareID,
		ShareURL:      cfg.APIURL + "/s/" + shareID,
		SessionID:     parsed.SessionID,
		PreviousRunID: parsed.PreviousRunID,
		Finalized:     parsed.Finalized,
		TotalTokens:   tokTotal,
		Kinds:         kinds,
		Frames:        parsed.Frames,
		RawJSON:       body,
	}
}

func assertDocHasKinds(t *testing.T, doc stepDocSummary, want ...string) {
	t.Helper()
	for _, k := range want {
		if !doc.Kinds[k] {
			t.Fatalf("run %s missing trace kind %q (have kinds=%v)\n%s", doc.RunID, k, doc.Kinds, doc.RawJSON)
		}
	}
}

func assertNoSecretsInRepo(t *testing.T, repoDir, knownKey string) {
	t.Helper()
	stKeyRe := regexp.MustCompile(`st_[0-9a-f]{24,}`)
	err := filepath.Walk(repoDir, func(path string, info os.FileInfo, werr error) error {
		if werr != nil || info.IsDir() {
			if info != nil && info.IsDir() && info.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		s := string(raw)
		if (knownKey != "" && strings.Contains(s, knownKey)) || stKeyRe.MatchString(s) {
			t.Fatalf("found leaked st_ API key inside repository file %s!", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func maybeCleanupRuns(t *testing.T, cfg e2eConfig, runs []listedRunRef) {
	t.Helper()
	if !cfg.DeleteAfter {
		return
	}
	for _, r := range runs {
		_, _ = doHTTP(nil, http.MethodDelete, cfg.APIURL+"/runs/"+r.RunID, cfg.RWKey, "", nil)
	}
}

func doHTTP(t *testing.T, method, targetURL, bearer, contentType string, body []byte) (*http.Response, string) {
	attempts := 1
	if method == http.MethodGet || method == http.MethodHead {
		attempts = 3
	}
	cl := &http.Client{Timeout: 30 * time.Second}
	var lastRes *http.Response
	var lastBody string
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, targetURL, reader)
		if err != nil {
			if t != nil {
				t.Fatal(err)
			}
			return nil, ""
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		res, err := cl.Do(req)
		if err == nil {
			raw, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode < 500 || attempt == attempts {
				return res, string(raw)
			}
			lastRes = res
			lastBody = string(raw)
			lastErr = nil
		} else {
			lastErr = err
		}
		if attempt < attempts {
			time.Sleep(time.Duration(attempt*2) * time.Second)
		}
	}
	if lastRes != nil {
		return lastRes, lastBody
	}
	if t != nil {
		t.Fatalf("%s %s: %v", method, targetURL, lastErr)
	}
	return nil, ""
}

func uniqueHostname(agentID, label string) string {
	return fmt.Sprintf("e2e-%s-%s-%x", agentID, label, time.Now().UnixNano())
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func requireBinaryOnPath(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Fatalf("required CLI binary %q is not installed on PATH", name)
	}
}

func runShellChecked(t *testing.T, cwd string, env []string, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = cwd
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("shell command failed (%v): %s\n%s", err, script, out)
	}
	return string(out)
}

func isVncHoldEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_E2E_VNC_HOLD")))
	return v != "" && v != "0" && v != "false" && v != "no" && v != "off"
}

func isVncEnabled() bool {
	if isVncHoldEnabled() {
		return true
	}
	v := strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_E2E_VNC")))
	return v != "" && v != "0" && v != "false" && v != "no" && v != "off"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
