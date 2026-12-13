package contract

import (
	"fmt"
	"net/url"
	"strings"
)

const (
	// FollowUpTransportSidecar delivers prompts directly into Antigravity App UI via the
	// 23step Antigravity sidecar (`agentapi send-message <conversation_id> <prompt>`).
	FollowUpTransportSidecar = "sidecar"
	// FollowUpTransportLaunch delivers prompts via POST /app/launch (native CLI resume
	// for supported CLI harnesses, or CLI + 23step MCP context otherwise).
	FollowUpTransportLaunch = "launch"
)

// FollowUpAction describes how an inline follow-up prompt from the Live Widget,
// Desktop Overlay, or Replay UI will be delivered for a completed run/session.
type FollowUpAction struct {
	Available      bool   `json:"available,omitempty"`
	Transport      string `json:"transport,omitempty"`       // "sidecar" or "launch"
	NativeResume   bool   `json:"native_resume,omitempty"`   // true for Antigravity App sidecar or native CLI resume
	Badge          string `json:"badge,omitempty"`           // short badge shown beside the inline composer
	Hint           string `json:"hint,omitempty"`            // explanatory tooltip / helper copy
	LaunchHref     string `json:"launch_href,omitempty"`     // escape-hatch link to /app/launch?...
	SessionID      string `json:"session_id,omitempty"`
	RunID          string `json:"run_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	Hostname       string `json:"hostname,omitempty"`
	Harness        string `json:"harness,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
}

// BuildFollowUpAction computes the inline follow-up delivery descriptor for a
// session or run. Only owned Antigravity App UI sessions use the Antigravity
// sidecar transport (`agentapi send-message`); every other harness and shared
// teammate session routes through POST /app/launch.
func BuildFollowUpAction(sessionID, conversationID, runID, harness, hostname, workspace string, isMine bool) FollowUpAction {
	sid := cleanLaunchRef(sessionID)
	rid := cleanLaunchRef(runID)
	conv := cleanLaunchRef(conversationID)
	if strings.HasPrefix(sid, "run:") {
		extracted := cleanLaunchRef(strings.TrimPrefix(sid, "run:"))
		if rid == "" {
			rid = extracted
		}
		sid = ""
	}
	if sid == "" && rid == "" {
		return FollowUpAction{}
	}

	ll := BuildLaunchResumeLink(sid, conv, rid, harness, hostname, isMine)
	info := CanonicalLaunchHarness(harness)
	resolvedConv := ExtractHarnessConversationID(conv, sid)
	cleanHost := ""
	cleanWS := ""
	if isMine {
		cleanHost = CleanHostname(hostname)
		cleanWS = CleanLocalWorkspacePath(workspace)
	}
	harID := info.ID
	if harID == "" {
		harID = strings.TrimSpace(harness)
	}

	// Antigravity App UI conversations use the Antigravity sidecar (`agentapi send-message`).
	if isMine && info.ID == "antigravity-app" && NormalizeHostname(cleanHost) != "" && IsSafeLaunchID(resolvedConv) {
		return FollowUpAction{
			Available:      true,
			Transport:      FollowUpTransportSidecar,
			NativeResume:   true,
			Badge:          "Sends to Antigravity App",
			Hint:           "Delivers your follow-up directly into this Antigravity App conversation via the 23step sidecar.",
			LaunchHref:     ll.Href,
			SessionID:      sid,
			RunID:          rid,
			ConversationID: resolvedConv,
			Hostname:       cleanHost,
			Harness:        "antigravity-app",
			Workspace:      cleanWS,
		}
	}

	// All other harnesses and shared teammate runs use Launch (native CLI resume or CLI + MCP context).
	if ll.Href == "" {
		q := url.Values{}
		if sid != "" {
			q.Set("session", sid)
		} else {
			q.Set("run", rid)
		}
		if cleanHost != "" {
			q.Set("host", cleanHost)
		}
		ll.Href = "/app/launch?" + q.Encode()
	}

	badge := "Continues via CLI + MCP"
	hint := ll.Title
	if ll.NativeResume {
		badge = "Resumes " + labelOrID(info, harness)
		hint = fmt.Sprintf("Resumes this %s conversation natively via Launch.", labelOrID(info, harness))
	} else if !isMine {
		badge = "Continues via CLI + MCP"
		hint = "Starts a new session on your machine with this shared context loaded via 23step MCP."
	} else if strings.HasPrefix(info.ID, "antigravity") {
		badge = "Continues via agy + MCP"
		hint = "Continues via Antigravity CLI (agy) with this session's context loaded via 23step MCP."
	}

	out := FollowUpAction{
		Available:    true,
		Transport:    FollowUpTransportLaunch,
		NativeResume: ll.NativeResume,
		Badge:        badge,
		Hint:         hint,
		LaunchHref:   ll.Href,
		SessionID:    sid,
		RunID:        rid,
		Hostname:     cleanHost,
		Harness:      harID,
		Workspace:    cleanWS,
	}
	if isMine && IsSafeLaunchID(resolvedConv) {
		out.ConversationID = resolvedConv
	}
	return out
}

// FormatSidecarCommandPreview formats a safe display preview for an Antigravity App
// sidecar follow-up delivery command.
func FormatSidecarCommandPreview(convID, prompt string) string {
	return FormatCLICommandPreview("", "agentapi", []string{"send-message", strings.TrimSpace(convID), strings.TrimSpace(prompt)})
}

// ResolveSidecarFollowUpPlan returns a LaunchModeSidecar plan when targetHost and
// items represent a single same-host Antigravity App conversation eligible for
// native sidecar delivery (`agentapi send-message`). All other targets return ok=false
// so callers proceed with standard Launch/CLI planning.
func ResolveSidecarFollowUpPlan(targetHost, userPrompt string, items []SessionLaunchContextItem) (SessionLaunchPlan, bool) {
	prompt := strings.TrimSpace(userPrompt)
	if prompt == "" || len(items) != 1 {
		return SessionLaunchPlan{}, false
	}
	it := items[0]
	srcInfo := CanonicalLaunchHarness(it.Harness)
	if srcInfo.ID != "antigravity-app" {
		return SessionLaunchPlan{}, false
	}
	targetHostKey := NormalizeHostname(targetHost)
	srcHostKey := NormalizeHostname(it.Hostname)
	if targetHostKey == "" || srcHostKey == "" || targetHostKey != srcHostKey {
		return SessionLaunchPlan{}, false
	}
	convID := ExtractHarnessConversationID(it.ConversationID, it.SessionID)
	if convID == "" {
		convID = ExtractHarnessConversationID(it.ConversationID, it.ID)
	}
	if !IsSafeLaunchID(convID) {
		return SessionLaunchPlan{}, false
	}
	sessID := strings.TrimSpace(it.SessionID)
	if sessID == "" && strings.EqualFold(strings.TrimSpace(it.Kind), "session") {
		sessID = strings.TrimSpace(it.ID)
	}
	return SessionLaunchPlan{
		Mode:                 LaunchModeSidecar,
		Reason:               fmt.Sprintf("Delivering follow-up natively into Antigravity App conversation on %s via 23step sidecar.", strings.TrimSpace(targetHost)),
		ResumeSessionID:      sessID,
		ResumeConversationID: convID,
		EffectivePrompt:      prompt,
	}, true
}
