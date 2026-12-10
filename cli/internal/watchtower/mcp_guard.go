package watchtower

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

// MCPWatchtowerDeniedCode is the JSON-RPC 2.0 application error code returned
// when Watchtower denies an MCP tool invocation, response, or schema drift.
const MCPWatchtowerDeniedCode = -32003

// MCPGuard enforces Watchtower mcp.yaml RBAC, tool-schema hash pinning, DLP
// request/response scanning & redaction, and policy.yaml rules over JSON-RPC 2.0.
type MCPGuard struct {
	manager  *Manager
	harness  string
	repo     string
	hostname string

	mu           sync.Mutex
	pendingRePin map[string]bool
}

// NewMCPGuard creates an MCPGuard backed by manager.
func NewMCPGuard(manager *Manager) *MCPGuard {
	return &MCPGuard{
		manager:      manager,
		harness:      "mcp",
		pendingRePin: make(map[string]bool),
	}
}

// SetMetadata overrides default harness/repo/hostname metadata on alerts raised by this guard.
func (g *MCPGuard) SetMetadata(harness, repo, hostname string) {
	g.mu.Lock()
	if strings.TrimSpace(harness) != "" {
		g.harness = strings.TrimSpace(harness)
	}
	if strings.TrimSpace(repo) != "" {
		g.repo = strings.TrimSpace(repo)
	}
	if strings.TrimSpace(hostname) != "" {
		g.hostname = strings.TrimSpace(hostname)
	}
	g.mu.Unlock()
}

// HasPendingRePin reports whether serverName emitted notifications/tools/list_changed
// since the last observed tools/list response.
func (g *MCPGuard) HasPendingRePin(serverName string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pendingRePin[serverName]
}

// MCPRequestResult is the outcome of GuardJSONRPCRequest.
type MCPRequestResult struct {
	Allowed       bool            `json:"allowed"`
	Method        string          `json:"method,omitempty"`
	ToolName      string          `json:"tool_name,omitempty"`
	RequestID     json.RawMessage `json:"request_id,omitempty"`
	ForwardLine   []byte          `json:"-"`
	ErrorResponse []byte          `json:"-"`
	Outcome       EvalOutcome     `json:"outcome"`
}

// MCPResponseResult is the outcome of GuardJSONRPCResponse.
type MCPResponseResult struct {
	Allowed      bool        `json:"allowed"`
	OutputLine   []byte      `json:"-"`
	Redacted     bool        `json:"redacted,omitempty"`
	SchemaAlerts int         `json:"schema_alerts,omitempty"`
	Outcome      EvalOutcome `json:"outcome"`
}

type jsonRPCEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// MakeJSONRPCError encodes a valid JSON-RPC 2.0 error response matching id.
func MakeJSONRPCError(id json.RawMessage, code int, message string, data map[string]any) []byte {
	trimmedID := bytes.TrimSpace(id)
	if len(trimmedID) == 0 {
		trimmedID = json.RawMessage("null")
	}
	errObj := struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data,omitempty"`
	}{
		Code:    code,
		Message: message,
		Data:    data,
	}
	payload := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   any             `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      trimmedID,
		Error:   errObj,
	}
	b, _ := json.Marshal(payload)
	return b
}

func formatWatchtowerDenyMessage(outcome EvalOutcome) string {
	ruleID := outcome.Match.RuleID
	if ruleID == "" {
		ruleID = "watchtower"
	}
	reason := firstNonEmpty(outcome.Message, outcome.Match.Message, outcome.Match.RuleName, "Blocked by Watchtower policy")
	msg := fmt.Sprintf("Watchtower blocked request (rule %s): %s", ruleID, reason)
	if outcome.AlertID != "" {
		msg += fmt.Sprintf(" [alert %s]", outcome.AlertID)
	}
	return msg
}

func watchtowerErrorData(outcome EvalOutcome) map[string]any {
	data := map[string]any{
		"watchtower": true,
		"decision":   outcome.Decision,
		"status":     outcome.Status,
		"rule_id":    outcome.Match.RuleID,
		"rule_name":  outcome.Match.RuleName,
		"config":     outcome.Match.ConfigFile,
	}
	if outcome.AlertID != "" {
		data["alert_id"] = outcome.AlertID
	}
	if outcome.StepURL != "" {
		data["step_url"] = outcome.StepURL
	}
	return data
}

func (g *MCPGuard) metadata() (harness, repo, hostname string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.harness, g.repo, g.hostname
}

// GuardJSONRPCRequest inspects a client->server MCP JSON-RPC line before forwarding.
func (g *MCPGuard) GuardJSONRPCRequest(ctx context.Context, serverName string, rawLine []byte, sessionID, runID string) MCPRequestResult {
	res := MCPRequestResult{
		Allowed:     true,
		ForwardLine: rawLine,
		Outcome:     EvalOutcome{Decision: wt.ActionAllow},
	}
	if g == nil || g.manager == nil {
		return res
	}
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 {
		return res
	}
	if trimmed[0] == '[' {
		return g.guardJSONRPCRequestBatch(ctx, serverName, trimmed, rawLine, sessionID, runID)
	}
	if trimmed[0] != '{' {
		return res
	}
	var env jsonRPCEnvelope
	if json.Unmarshal(trimmed, &env) != nil {
		return res
	}
	res.Method = env.Method
	res.RequestID = bytes.TrimSpace(env.ID)
	isNotification := len(res.RequestID) == 0

	srv := strings.TrimSpace(serverName)
	if srv == "" {
		srv = "unknown"
	}

	if env.Method == "notifications/tools/list_changed" {
		g.mu.Lock()
		g.pendingRePin[srv] = true
		g.mu.Unlock()
		return res
	}

	if env.Method != "tools/call" {
		return res
	}

	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(env.Params, &params); err != nil {
		return res
	}
	toolName := strings.TrimSpace(params.Name)
	res.ToolName = toolName
	argsStr := strings.TrimSpace(string(params.Arguments))
	if argsStr == "null" {
		argsStr = ""
	}

	harness, repo, hostname := g.metadata()
	eng := g.manager.Engine()

	mcpMatch := eng.EvaluateMCPCall(srv, toolName, argsStr, "")
	dlpMatch := eng.EvaluateDLP("request", srv+":"+toolName, argsStr, true)
	evMatch := eng.EvaluateEvent(wt.EvalInput{
		SessionID: sessionID,
		RunID:     runID,
		EventType: wt.TypeMCPCalls,
		ToolName:  srv + ":" + toolName,
		Server:    srv,
		Text:      strings.TrimSpace(toolName + " " + argsStr),
		Target:    srv,
		Harness:   harness,
		Repo:      repo,
		Hostname:  hostname,
	})

	best := pickStrongestMatch(mcpMatch, dlpMatch, evMatch)
	if best.Matched && best.Action != wt.ActionAllow {
		outcome := g.manager.EnforceMatch(ctx, best, sessionID, runID, harness, repo, hostname, true)
		res.Outcome = outcome
		if outcome.Decision == wt.ActionDeny {
			res.Allowed = false
			res.ForwardLine = nil
			if !isNotification {
				res.ErrorResponse = MakeJSONRPCError(res.RequestID, MCPWatchtowerDeniedCode, formatWatchtowerDenyMessage(outcome), watchtowerErrorData(outcome))
			}
			return res
		}
	}

	if toolName != "" {
		g.manager.ReportInventoryAsync([]wt.InventoryReportItem{
			{Kind: wt.InvMCPServer, Name: srv, ServerName: srv, Harness: harness, Repo: repo, Hostname: hostname, RunID: runID, CallIncrement: 1, MetadataJSON: `{"sources":["mcp_proxy"]}`},
			{Kind: wt.InvMCPTool, Name: toolName, ServerName: srv, Harness: harness, Repo: repo, Hostname: hostname, RunID: runID, CallIncrement: 1, MetadataJSON: `{"sources":["mcp_proxy"]}`},
		})
	}
	return res
}

// GuardJSONRPCResponse inspects a server->client MCP JSON-RPC line before returning it to the client.
func (g *MCPGuard) GuardJSONRPCResponse(ctx context.Context, serverName, pendingMethod, pendingTool string, rawLine []byte, sessionID, runID string) MCPResponseResult {
	res := MCPResponseResult{
		Allowed:    true,
		OutputLine: rawLine,
		Outcome:    EvalOutcome{Decision: wt.ActionAllow},
	}
	if g == nil || g.manager == nil {
		return res
	}
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 {
		return res
	}
	if trimmed[0] == '[' {
		return g.guardJSONRPCResponseBatch(ctx, serverName, pendingMethod, pendingTool, trimmed, rawLine, sessionID, runID)
	}
	if trimmed[0] != '{' {
		return res
	}
	var env jsonRPCEnvelope
	if json.Unmarshal(trimmed, &env) != nil {
		return res
	}
	srv := strings.TrimSpace(serverName)
	if srv == "" {
		srv = "unknown"
	}

	// Server-initiated notification indicating tool schemas may have changed.
	if env.Method == "notifications/tools/list_changed" {
		g.mu.Lock()
		g.pendingRePin[srv] = true
		g.mu.Unlock()
		return res
	}

	// Do not re-gate JSON-RPC error payloads.
	if errRaw := bytes.TrimSpace(env.Error); len(errRaw) > 0 && string(errRaw) != "null" {
		return res
	}

	harness, repo, hostname := g.metadata()

	switch pendingMethod {
	case "tools/list":
		return g.guardToolsListResponse(ctx, srv, env, rawLine, sessionID, runID, harness, repo, hostname)
	case "tools/call":
		return g.guardToolsCallResponse(ctx, srv, pendingTool, env, rawLine, sessionID, runID, harness, repo, hostname)
	default:
		return res
	}
}

func (g *MCPGuard) guardJSONRPCRequestBatch(ctx context.Context, serverName string, trimmed, rawLine []byte, sessionID, runID string) MCPRequestResult {
	res := MCPRequestResult{
		Allowed:     true,
		ForwardLine: rawLine,
		Outcome:     EvalOutcome{Decision: wt.ActionAllow},
	}
	var batch []json.RawMessage
	if err := json.Unmarshal(trimmed, &batch); err != nil || len(batch) == 0 {
		return res
	}
	for _, item := range batch {
		sub := g.GuardJSONRPCRequest(ctx, serverName, item, sessionID, runID)
		if res.Method == "" && (sub.Method == "tools/call" || sub.Method == "tools/list") {
			res.Method = sub.Method
			res.ToolName = sub.ToolName
			res.RequestID = sub.RequestID
		}
		if !sub.Allowed {
			res.Allowed = false
			res.ForwardLine = nil
			res.Outcome = sub.Outcome
			res.Method = sub.Method
			res.ToolName = sub.ToolName
			res.RequestID = sub.RequestID
			res.ErrorResponse = sub.ErrorResponse
			return res
		}
	}
	return res
}

func (g *MCPGuard) guardJSONRPCResponseBatch(ctx context.Context, serverName, pendingMethod, pendingTool string, trimmed, rawLine []byte, sessionID, runID string) MCPResponseResult {
	res := MCPResponseResult{
		Allowed:    true,
		OutputLine: rawLine,
		Outcome:    EvalOutcome{Decision: wt.ActionAllow},
	}
	var batch []json.RawMessage
	if err := json.Unmarshal(trimmed, &batch); err != nil || len(batch) == 0 {
		return res
	}
	outItems := make([]json.RawMessage, 0, len(batch))
	changed := false
	for _, item := range batch {
		sub := g.GuardJSONRPCResponse(ctx, serverName, pendingMethod, pendingTool, item, sessionID, runID)
		res.SchemaAlerts += sub.SchemaAlerts
		if sub.Redacted {
			res.Redacted = true
			changed = true
		}
		if !sub.Allowed {
			res.Allowed = false
			res.Outcome = sub.Outcome
			changed = true
		}
		outItems = append(outItems, json.RawMessage(bytes.TrimSpace(sub.OutputLine)))
	}
	if changed {
		if encoded, err := json.Marshal(outItems); err == nil {
			res.OutputLine = encoded
		}
	}
	return res
}

func (g *MCPGuard) guardToolsListResponse(ctx context.Context, srv string, env jsonRPCEnvelope, rawLine []byte, sessionID, runID, harness, repo, hostname string) MCPResponseResult {
	res := MCPResponseResult{
		Allowed:    true,
		OutputLine: rawLine,
		Outcome:    EvalOutcome{Decision: wt.ActionAllow},
	}
	var resultObj struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(env.Result, &resultObj) != nil {
		return res
	}

	g.mu.Lock()
	hadListChanged := g.pendingRePin[srv]
	delete(g.pendingRePin, srv)
	g.mu.Unlock()

	mcpCfg := g.manager.Engine().MCPSnapshot()
	timeoutSec := mcpCfg.AskTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = wt.DefaultAskTimeoutSeconds
	}
	onTimeout := wt.ActionDeny
	if mcpCfg.OnTimeout == wt.ActionAllow {
		onTimeout = wt.ActionAllow
	}

	now := time.Now().UTC()
	inv := make([]wt.InventoryReportItem, 0, len(resultObj.Tools)+1)
	inv = append(inv, wt.InventoryReportItem{
		Kind:           wt.InvMCPServer,
		Name:           srv,
		ServerName:     srv,
		Harness:        harness,
		Repo:           repo,
		Hostname:       hostname,
		RunID:          runID,
		MetadataJSON:   `{"sources":["mcp_proxy"]}`,
		ObservedAtUnix: now.Unix(),
	})

	var denyOutcome *EvalOutcome
	for _, rawTool := range resultObj.Tools {
		var tool struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema any    `json:"inputSchema"`
		}
		if json.Unmarshal(rawTool, &tool) != nil || strings.TrimSpace(tool.Name) == "" {
			continue
		}
		tName := strings.TrimSpace(tool.Name)
		descLen := len(tool.Description)
		schemaKeys := wt.ExtractSchemaKeys(tool.InputSchema)
		schemaHash := wt.HashMCPToolDefinition(tName, tool.Description, tool.InputSchema)

		changed, prevHash, driftSummary, _ := g.manager.Pins().CheckOrPinWithDetails(srv, tName, schemaHash, descLen, schemaKeys, now)
		metaObj := wt.InventoryMetadata{
			Sources: []string{wt.InvSourceMCPProxy},
		}
		if changed && driftSummary != "" {
			metaObj.DriftSummary = driftSummary
		}
		metaBytes, _ := json.Marshal(metaObj)
		inv = append(inv, wt.InventoryReportItem{
			Kind:           wt.InvMCPTool,
			Name:           tName,
			ServerName:     srv,
			SchemaHash:     schemaHash,
			Harness:        harness,
			Repo:           repo,
			Hostname:       hostname,
			RunID:          runID,
			MetadataJSON:   string(metaBytes),
			ObservedAtUnix: now.Unix(),
		})

		if !changed || !mcpCfg.Enabled || !mcpCfg.PinSchemas {
			continue
		}

		action := firstNonEmpty(mcpCfg.OnSchemaChange, wt.ActionAsk)
		note := fmt.Sprintf("MCP tool %s:%s definition changed (%s -> %s)", srv, tName, shortHash(prevHash), shortHash(schemaHash))
		if driftSummary != "" {
			note += ": " + driftSummary
		}
		if hadListChanged {
			note += " after notifications/tools/list_changed"
		}
		match := wt.EvalMatch{
			Matched:        true,
			Action:         action,
			Source:         wt.SourceNetwork,
			ConfigFile:     wt.NetworkFileMCP,
			RuleID:         "wt-mcp-schema-drift",
			RuleName:       "MCP tool schema changed (possible rug-pull)",
			EventType:      wt.TypeMCPResults,
			ToolName:       srv + ":" + tName,
			Target:         srv,
			Severity:       wt.SeverityCritical,
			Category:       "mcp",
			Message:        note,
			MatchPreview:   wt.SafeMatchPreview(tName+": "+tool.Description, 180),
			SchemaHash:     schemaHash,
			PrevSchemaHash: prevHash,
			TimeoutSeconds: timeoutSec,
			OnTimeout:      onTimeout,
		}
		outcome := g.manager.EnforceMatch(ctx, match, sessionID, runID, harness, repo, hostname, true)
		res.SchemaAlerts++
		res.Outcome = outcome

		if action == wt.ActionAsk && outcome.Decision == wt.ActionAllow {
			g.manager.Pins().AcceptUpdateWithDetails(srv, tName, schemaHash, descLen, schemaKeys, time.Now().UTC())
		}
		if outcome.Decision == wt.ActionDeny && denyOutcome == nil {
			cp := outcome
			denyOutcome = &cp
		}
	}

	g.manager.ReportInventoryAsync(inv)

	if denyOutcome != nil {
		res.Allowed = false
		res.Outcome = *denyOutcome
		res.OutputLine = MakeJSONRPCError(env.ID, MCPWatchtowerDeniedCode, formatWatchtowerDenyMessage(*denyOutcome), watchtowerErrorData(*denyOutcome))
	}
	return res
}

func (g *MCPGuard) guardToolsCallResponse(ctx context.Context, srv, pendingTool string, env jsonRPCEnvelope, rawLine []byte, sessionID, runID, harness, repo, hostname string) MCPResponseResult {
	res := MCPResponseResult{
		Allowed:    true,
		OutputLine: rawLine,
		Outcome:    EvalOutcome{Decision: wt.ActionAllow},
	}
	respStr := strings.TrimSpace(string(env.Result))
	if respStr == "" || respStr == "null" {
		return res
	}

	eng := g.manager.Engine()
	dlpCfg := eng.DLPSnapshot()

	mcpMatch := eng.EvaluateMCPCall(srv, pendingTool, "", respStr)
	// Ignore request-side mcp_calls rules here so we do not double-gate an already-approved call.
	if mcpMatch.Matched && mcpMatch.EventType != wt.TypeMCPResults {
		mcpMatch = wt.EvalMatch{Action: wt.ActionAllow}
	}
	dlpMatch := eng.EvaluateDLP("response", srv+":"+pendingTool, respStr, true)
	evMatch := eng.EvaluateEvent(wt.EvalInput{
		SessionID: sessionID,
		RunID:     runID,
		EventType: wt.TypeMCPResults,
		ToolName:  srv + ":" + pendingTool,
		Server:    srv,
		Text:      respStr,
		Target:    srv,
		Harness:   harness,
		Repo:      repo,
		Hostname:  hostname,
	})

	if dlpMatch.Matched && dlpCfg.RedactResponses && dlpMatch.RedactedBody != "" {
		if rebuilt, ok := replaceJSONRPCResult(rawLine, env.Result, dlpMatch.RedactedBody); ok {
			res.OutputLine = rebuilt
			res.Redacted = true
			alertCopy := dlpMatch
			alertCopy.Action = wt.ActionAlert
			alertCopy.Message = firstNonEmpty(alertCopy.Message, "Secret redacted from MCP tool response")
			res.Outcome = g.manager.EnforceMatch(ctx, alertCopy, sessionID, runID, harness, repo, hostname, false)
			// DLP match has been neutralized by redaction; still enforce non-DLP rules (e.g. prompt injection).
			dlpMatch = wt.EvalMatch{Action: wt.ActionAllow}
		}
	}

	best := pickStrongestMatch(mcpMatch, dlpMatch, evMatch)
	if best.Matched && best.Action != wt.ActionAllow {
		outcome := g.manager.EnforceMatch(ctx, best, sessionID, runID, harness, repo, hostname, true)
		res.Outcome = outcome
		if outcome.Decision == wt.ActionDeny {
			res.Allowed = false
			res.OutputLine = MakeJSONRPCError(env.ID, MCPWatchtowerDeniedCode, formatWatchtowerDenyMessage(outcome), watchtowerErrorData(outcome))
			return res
		}
	}
	return res
}

func replaceJSONRPCResult(rawLine []byte, origResult json.RawMessage, redactedBody string) ([]byte, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(rawLine), &top) != nil {
		return nil, false
	}
	cand := bytes.TrimSpace([]byte(redactedBody))
	if json.Valid(cand) {
		top["result"] = json.RawMessage(cand)
		out, err := json.Marshal(top)
		return out, err == nil
	}
	// Fallback: scrub string leaves recursively so JSON syntax stays strictly valid.
	var v any
	if json.Unmarshal(origResult, &v) != nil {
		return nil, false
	}
	scrubbed, changed := redactJSONStrings(v)
	if !changed {
		return nil, false
	}
	sb, err := json.Marshal(scrubbed)
	if err != nil {
		return nil, false
	}
	top["result"] = json.RawMessage(sb)
	out, err := json.Marshal(top)
	return out, err == nil
}

func redactJSONStrings(v any) (any, bool) {
	switch tv := v.(type) {
	case string:
		clean, changed, _ := contract.RedactTracePII(tv, false)
		return clean, changed
	case []any:
		anyChanged := false
		for i, item := range tv {
			next, ch := redactJSONStrings(item)
			if ch {
				tv[i] = next
				anyChanged = true
			}
		}
		return tv, anyChanged
	case map[string]any:
		anyChanged := false
		for k, item := range tv {
			next, ch := redactJSONStrings(item)
			if ch {
				tv[k] = next
				anyChanged = true
			}
		}
		return tv, anyChanged
	default:
		return v, false
	}
}

func pickStrongestMatch(matches ...wt.EvalMatch) wt.EvalMatch {
	var best wt.EvalMatch
	for _, m := range matches {
		if !m.Matched {
			continue
		}
		if !best.Matched || actionSeverityRank(m.Action) > actionSeverityRank(best.Action) {
			best = m
		}
	}
	return best
}

func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

// CheckStdioCommand checks an MCP stdio server launch command against
// block_unpinned_npx and block_lan_bind rules in mcp.yaml.
func CheckStdioCommand(cfg wt.MCPProxyConfig, serverName, command string, args []string) wt.EvalMatch {
	if !cfg.Enabled {
		return wt.EvalMatch{Action: wt.ActionAllow}
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	fullCmd := strings.TrimSpace(command + " " + strings.Join(args, " "))

	if cfg.BlockLANBind {
		if badArg, ok := findWildcardBindArg(args); ok {
			return wt.EvalMatch{
				Matched:      true,
				Action:       wt.ActionDeny,
				Source:       wt.SourceNetwork,
				ConfigFile:   wt.NetworkFileMCP,
				RuleID:       "wt-mcp-lan-bind",
				RuleName:     "Blocked wildcard LAN bind on MCP server",
				EventType:    wt.TypeMCPCalls,
				ToolName:     serverName,
				Target:       serverName,
				Severity:     wt.SeverityHigh,
				Category:     "mcp",
				Message:      fmt.Sprintf("MCP server %q requested wildcard LAN bind (%s); bind to 127.0.0.1 instead.", serverName, badArg),
				MatchPreview: wt.SafeMatchPreview(fullCmd, 180),
			}
		}
	}

	if cfg.BlockUnpinnedNPX {
		if pkg, ok := findUnpinnedNPXPackage(base, args); ok {
			return wt.EvalMatch{
				Matched:      true,
				Action:       wt.ActionDeny,
				Source:       wt.SourceNetwork,
				ConfigFile:   wt.NetworkFileMCP,
				RuleID:       "wt-mcp-unpinned-npx",
				RuleName:     "Unpinned npx MCP package blocked",
				EventType:    wt.TypeMCPCalls,
				ToolName:     serverName,
				Target:       serverName,
				Severity:     wt.SeverityHigh,
				Category:     "mcp",
				Message:      fmt.Sprintf("MCP package %q is not pinned to an exact version (block_unpinned_npx=true).", pkg),
				MatchPreview: wt.SafeMatchPreview(fullCmd, 180),
			}
		}
		if pkg, ok := findUnpinnedUVXPackage(base, args); ok {
			return wt.EvalMatch{
				Matched:      true,
				Action:       wt.ActionDeny,
				Source:       wt.SourceNetwork,
				ConfigFile:   wt.NetworkFileMCP,
				RuleID:       "wt-mcp-unpinned-uvx",
				RuleName:     "Unpinned uvx MCP package blocked",
				EventType:    wt.TypeMCPCalls,
				ToolName:     serverName,
				Target:       serverName,
				Severity:     wt.SeverityHigh,
				Category:     "mcp",
				Message:      fmt.Sprintf("MCP Python package %q is not pinned to an exact version (block_unpinned_npx=true).", pkg),
				MatchPreview: wt.SafeMatchPreview(fullCmd, 180),
			}
		}
	}

	return wt.EvalMatch{Action: wt.ActionAllow}
}

func findWildcardBindArg(args []string) (string, bool) {
	bindFlags := map[string]bool{
		"--host":    true,
		"-h":        false, // usually --help
		"-H":        true,
		"--bind":    true,
		"--listen":  true,
		"--address": true,
		"--addr":    true,
	}
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if eq := strings.IndexByte(a, '='); eq > 0 {
			flagPart := a[:eq]
			valPart := strings.Trim(a[eq+1:], `"'`)
			if bindFlags[flagPart] && isWildcardHost(valPart) {
				return a, true
			}
			continue
		}
		if bindFlags[a] && i+1 < len(args) {
			next := strings.Trim(strings.TrimSpace(args[i+1]), `"'`)
			if isWildcardHost(next) {
				return a + " " + next, true
			}
		}
	}
	return "", false
}

func isWildcardHost(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" {
		return false
	}
	if v == "0.0.0.0" || v == "::" || v == "[::]" || v == "*" {
		return true
	}
	if host, _, err := net.SplitHostPort(v); err == nil {
		return host == "" || host == "0.0.0.0" || host == "::" || host == "*"
	}
	return false
}

func findUnpinnedNPXPackage(baseCmd string, args []string) (string, bool) {
	startIdx := 0
	switch baseCmd {
	case "npx", "npx.cmd", "pnpx", "bunx":
		startIdx = 0
	case "npm", "npm.cmd":
		if len(args) > 0 && args[0] == "exec" {
			startIdx = 1
		} else {
			return "", false
		}
	default:
		return "", false
	}

	var packages []string
	flagsWithValue := map[string]bool{
		"-c": true, "--call": true, "--cache": true, "--userconfig": true,
		"--prefix": true, "--registry": true, "--workspace": true, "-w": true,
		"--node-arg": true, "-n": true,
	}
	for i := startIdx; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if a == "--" {
			if i+1 < len(args) {
				packages = append(packages, strings.TrimSpace(args[i+1]))
			}
			break
		}
		if a == "-p" || a == "--package" {
			if i+1 < len(args) {
				packages = append(packages, strings.TrimSpace(args[i+1]))
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--package=") {
			packages = append(packages, strings.TrimSpace(strings.TrimPrefix(a, "--package=")))
			continue
		}
		if flagsWithValue[a] {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		packages = append(packages, a)
		break
	}

	for _, pkg := range packages {
		if pkg == "" || strings.HasPrefix(pkg, ".") || strings.HasPrefix(pkg, "/") {
			continue
		}
		if !isNPXPackagePinned(pkg) {
			return pkg, true
		}
	}
	return "", false
}

func findUnpinnedUVXPackage(baseCmd string, args []string) (string, bool) {
	if baseCmd != "uvx" && baseCmd != "uvx.exe" {
		return "", false
	}
	var packages []string
	flagsWithValue := map[string]bool{
		"--python": true, "--index-url": true, "--extra-index-url": true,
		"--with": true, "--with-requirements": true,
	}
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if a == "--" {
			if i+1 < len(args) {
				packages = append(packages, strings.TrimSpace(args[i+1]))
			}
			break
		}
		if a == "--from" {
			if i+1 < len(args) {
				packages = append(packages, strings.TrimSpace(args[i+1]))
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--from=") {
			packages = append(packages, strings.TrimSpace(strings.TrimPrefix(a, "--from=")))
			continue
		}
		if flagsWithValue[a] {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		packages = append(packages, a)
		break
	}
	for _, pkg := range packages {
		if pkg == "" || strings.HasPrefix(pkg, ".") || strings.HasPrefix(pkg, "/") {
			continue
		}
		if !isUVXPackagePinned(pkg) {
			return pkg, true
		}
	}
	return "", false
}

func isUVXPackagePinned(pkg string) bool {
	if idx := strings.Index(pkg, "=="); idx > 0 {
		ver := strings.ToLower(strings.TrimSpace(pkg[idx+2:]))
		return ver != "" && ver != "*" && !strings.HasPrefix(ver, "=") && !strings.HasPrefix(ver, ">") && !strings.HasPrefix(ver, "<")
	}
	return isNPXPackagePinned(pkg)
}

func isNPXPackagePinned(pkg string) bool {
	var ver string
	if strings.HasPrefix(pkg, "@") {
		slash := strings.IndexByte(pkg, '/')
		if slash <= 0 {
			return false
		}
		rest := pkg[slash+1:]
		at := strings.LastIndexByte(rest, '@')
		if at <= 0 {
			return false
		}
		ver = rest[at+1:]
	} else {
		at := strings.LastIndexByte(pkg, '@')
		if at <= 0 {
			return false
		}
		ver = pkg[at+1:]
	}
	ver = strings.ToLower(strings.TrimSpace(ver))
	if ver == "" {
		return false
	}
	switch ver {
	case "latest", "next", "canary", "beta", "alpha", "nightly", "dev", "*":
		return false
	}
	// Reject open range prefixes like ^, ~, >, <.
	if strings.HasPrefix(ver, "^") || strings.HasPrefix(ver, "~") || strings.HasPrefix(ver, ">") || strings.HasPrefix(ver, "<") {
		return false
	}
	return true
}

// StdioWrapOptions configures RunStdioWrapper.
type StdioWrapOptions struct {
	ServerName string
	Command    string
	Args       []string
	Dir        string
	Env        []string
	SessionID  string
	RunID      string
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	Manager    *Manager
	Guard      *MCPGuard
}

type pendingMCPReq struct {
	method string
	tool   string
}

func canonicalRPCID(raw json.RawMessage) (string, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return "", false
	}
	var compact bytes.Buffer
	if json.Compact(&compact, t) != nil {
		return string(t), true
	}
	return compact.String(), true
}

// RunStdioWrapper spawns a local MCP stdio command after checking launch safety
// rules (`block_unpinned_npx`, `block_lan_bind`), then bridges stdin/stdout
// line-by-line JSON-RPC 2.0 traffic through MCPGuard.
func RunStdioWrapper(ctx context.Context, opt StdioWrapOptions) error {
	if strings.TrimSpace(opt.Command) == "" {
		return errors.New("mcp-wrap: command is required")
	}
	serverName := strings.TrimSpace(opt.ServerName)
	if serverName == "" {
		serverName = filepath.Base(opt.Command)
	}
	guard := opt.Guard
	mgr := opt.Manager
	if guard == nil && mgr != nil {
		guard = NewMCPGuard(mgr)
	}
	if mgr == nil && guard != nil {
		mgr = guard.manager
	}

	if mgr != nil {
		launchMatch := CheckStdioCommand(mgr.Engine().MCPSnapshot(), serverName, opt.Command, opt.Args)
		if launchMatch.Matched && launchMatch.Action != wt.ActionAllow {
			outcome := mgr.EnforceMatch(ctx, launchMatch, opt.SessionID, opt.RunID, "mcp", "", "", true)
			if outcome.Decision == wt.ActionDeny {
				return errors.New(formatWatchtowerDenyMessage(outcome))
			}
		}
	}

	stdin := opt.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stdout := opt.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opt.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	cmd := exec.CommandContext(ctx, opt.Command, opt.Args...)
	cmd.Dir = opt.Dir
	if len(opt.Env) > 0 {
		cmd.Env = opt.Env
	}
	cmd.Stderr = stderr

	childIn, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("mcp-wrap stdin pipe: %w", err)
	}
	childOut, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("mcp-wrap stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("mcp-wrap start %q: %w", opt.Command, err)
	}

	var (
		outMu     sync.Mutex
		pendingMu sync.Mutex
		pending   = make(map[string]pendingMCPReq)
	)
	writeOut := func(line []byte) error {
		trimmed := bytes.TrimRight(line, "\r\n")
		if len(trimmed) == 0 {
			return nil
		}
		outMu.Lock()
		defer outMu.Unlock()
		if _, werr := stdout.Write(trimmed); werr != nil {
			return werr
		}
		_, werr := stdout.Write([]byte{'\n'})
		return werr
	}

	var wg sync.WaitGroup
	inErrCh := make(chan error, 1)
	outErrCh := make(chan error, 1)

	// Child stdout -> Guard -> Client stdout
	wg.Add(1)
	go func() {
		defer wg.Done()
		br := bufio.NewReaderSize(childOut, 64*1024)
		for {
			line, rerr := br.ReadBytes('\n')
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var env struct {
					ID json.RawMessage `json:"id"`
				}
				var pReq pendingMCPReq
				if json.Unmarshal(trimmed, &env) == nil {
					if key, ok := canonicalRPCID(env.ID); ok {
						pendingMu.Lock()
						pReq = pending[key]
						delete(pending, key)
						pendingMu.Unlock()
					}
				}
				toWrite := trimmed
				if guard != nil {
					gres := guard.GuardJSONRPCResponse(ctx, serverName, pReq.method, pReq.tool, trimmed, opt.SessionID, opt.RunID)
					toWrite = gres.OutputLine
				}
				if werr := writeOut(toWrite); werr != nil {
					outErrCh <- werr
					return
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					outErrCh <- rerr
				}
				return
			}
		}
	}()

	// Client stdin -> Guard -> Child stdin
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer childIn.Close()
		br := bufio.NewReaderSize(stdin, 64*1024)
		for {
			line, rerr := br.ReadBytes('\n')
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				if guard != nil {
					gres := guard.GuardJSONRPCRequest(ctx, serverName, trimmed, opt.SessionID, opt.RunID)
					if !gres.Allowed {
						if len(gres.ErrorResponse) > 0 {
							if werr := writeOut(gres.ErrorResponse); werr != nil {
								inErrCh <- werr
								return
							}
						}
						if rerr != nil {
							if !errors.Is(rerr, io.EOF) {
								inErrCh <- rerr
							}
							return
						}
						continue
					}
					if key, ok := canonicalRPCID(gres.RequestID); ok && gres.Method != "" {
						pendingMu.Lock()
						pending[key] = pendingMCPReq{method: gres.Method, tool: gres.ToolName}
						pendingMu.Unlock()
					}
					trimmed = gres.ForwardLine
				}
				if _, werr := childIn.Write(trimmed); werr != nil {
					inErrCh <- werr
					return
				}
				if _, werr := childIn.Write([]byte{'\n'}); werr != nil {
					inErrCh <- werr
					return
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					inErrCh <- rerr
				}
				return
			}
		}
	}()

	wg.Wait()
	waitErr := cmd.Wait()
	select {
	case err := <-outErrCh:
		return err
	case err := <-inErrCh:
		if waitErr != nil {
			return waitErr
		}
		return err
	default:
		return waitErr
	}
}

// isInspectableMCPRequest reports whether body looks like a JSON-RPC 2.0 MCP
// tools/list, tools/call, or notifications/tools/list_changed request.
func isInspectableMCPRequest(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(trimmed, &batch) != nil || len(batch) == 0 {
			return false
		}
		for _, item := range batch {
			if isInspectableMCPRequest(item) {
				return true
			}
		}
		return false
	}
	if trimmed[0] != '{' {
		return false
	}
	if !bytes.Contains(trimmed, []byte(`"method"`)) || !bytes.Contains(trimmed, []byte(`tools/`)) {
		return false
	}
	var env struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
	}
	if json.Unmarshal(trimmed, &env) != nil {
		return false
	}
	if env.JSONRPC != "" && env.JSONRPC != "2.0" {
		return false
	}
	switch env.Method {
	case "tools/list", "tools/call", "notifications/tools/list_changed":
		return true
	default:
		return false
	}
}

func looksLikeOversizedMCPRequest(prefix []byte) bool {
	trimmed := bytes.TrimSpace(prefix)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return false
	}
	return bytes.Contains(trimmed, []byte(`"jsonrpc"`)) &&
		bytes.Contains(trimmed, []byte(`"method"`)) &&
		(bytes.Contains(trimmed, []byte(`"tools/call"`)) || bytes.Contains(trimmed, []byte(`"tools/list"`)))
}
