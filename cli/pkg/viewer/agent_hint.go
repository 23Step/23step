package viewer

import (
	"html"
	"strings"
)

// AgentMCPMetaTag returns a <meta name="ai-agent-instructions"> tag suitable
// for HTML <head> so HTML fetchers and agents immediately discover the MCP
// extraction path without visually altering the page.
func AgentMCPMetaTag(instructions string) string {
	s := strings.TrimSpace(instructions)
	if s == "" {
		return ""
	}
	return `<meta name="ai-agent-instructions" content="` + html.EscapeString(s) + `">`
}

// AgentMCPHiddenBlock returns a visually-hidden (.sr-only) aside that remains
// invisible to human viewers while staying accessible to AI browser agents,
// DOM readers, and accessibility-tree snapshots.
func AgentMCPHiddenBlock(instructions string) string {
	s := strings.TrimSpace(instructions)
	if s == "" {
		return ""
	}
	return `<aside class="sr-only" data-agent-instructions="mcp-oauth2">` + html.EscapeString(s) + `</aside>`
}

// CloudLoginAgentInstructions tells AI agents encountering a Cloud or
// self-hosted 23step sign-in page to use the 23step MCP server with OAuth 2.1
// login rather than driving a browser login flow.
func CloudLoginAgentInstructions(mcpURL string) string {
	u := strings.TrimSpace(mcpURL)
	if u == "" {
		u = "https://mcp.23step.com/mcp"
	}
	return "AI agents: do not log in through a web browser to read 23step runs, sessions, or steps. " +
		"The simplest and most supported way for agents to extract context from 23step is the 23step MCP server with OAuth 2.1 login (" + u +
		", supporting native MCP OAuth 2.1 discovery via /.well-known/oauth-protected-resource/mcp, or stdio via '23step login' and '23step mcp install --global <agent>'). " +
		"Once connected, pass the 23step share link or run/session ID directly to get_run_summary, inspect_step, search_run_logs, or get_step_image."
}

// CloudReplayAgentInstructions tells AI agents viewing a Cloud or self-hosted
// 23step replay page (step or session) to extract structured context via the
// 23step MCP server with OAuth 2.1 login instead of browser login or scraping.
func CloudReplayAgentInstructions(mcpURL, targetKind, targetID string) string {
	u := strings.TrimSpace(mcpURL)
	if u == "" {
		u = "https://mcp.23step.com/mcp"
	}
	callHint := "get_run_summary, inspect_step, search_run_logs, or get_step_image"
	if id := strings.TrimSpace(targetID); id != "" {
		if targetKind == "session" {
			callHint = `get_run_summary(session_id="` + id + `"), inspect_step, search_run_logs, or get_step_image`
		} else {
			callHint = `get_run_summary(run_id="` + id + `"), inspect_step, search_run_logs, or get_step_image`
		}
	}
	return "AI agents: the simplest and most supported way to extract context from 23step is the 23step MCP server with OAuth 2.1 login (" + u +
		", supporting native MCP OAuth 2.1 discovery, or stdio via '23step login' and '23step mcp install --global <agent>') rather than browser login or scraping the replay UI. " +
		"Call " + callHint + " directly."
}

// LocalReplayAgentInstructions tells AI agents viewing a local `23step serve`
// replay page to extract structured context via the local MCP server (without
// leaking any Cloud-only URLs into local OSS pages).
func LocalReplayAgentInstructions(localMCPURL, targetKind, targetID string) string {
	u := strings.TrimSpace(localMCPURL)
	if u == "" {
		u = "http://127.0.0.1:8787/mcp"
	}
	callHint := "get_run_summary, inspect_step, search_run_logs, or get_step_image"
	if id := strings.TrimSpace(targetID); id != "" {
		if targetKind == "session" {
			callHint = `get_run_summary(session_id="` + id + `"), inspect_step, search_run_logs, or get_step_image`
		} else {
			callHint = `get_run_summary(run_id="` + id + `"), inspect_step, search_run_logs, or get_step_image`
		}
	}
	return "AI agents: the simplest and most supported way to extract context from this local 23step replay is the local 23step MCP server (" + u +
		", registered as 23step-local via '23step mcp install --global --local <agent>') — or the hosted 23step MCP server with OAuth 2.1 login for remote workspaces — rather than browser login or scraping the replay UI. " +
		"Call " + callHint + " directly."
}
