package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

const askUserInstructionsSuffix = "Interactive questions (opted in): call ask_user_in_23step(questions=[...], run_id=...) first when you need clarifying input from the user so they can answer directly in the 23step Web UI or Desktop Overlay; if it returns fallback_to_harness=true (dismissed or timed out), immediately re-ask the exact same question in your native harness question tool or chat without calling ask_user_in_23step again."

func askUserIn23stepToolDef() map[string]any {
	return map[string]any{
		"name":        "ask_user_in_23step",
		"description": "Ask the user one or more questions directly in the 23step Web UI and Desktop Overlay and wait for their clicked selection or custom answer (opt-in; requires runs:write). If dismissed or timed out, closes the card and returns fallback_to_harness=true so you can immediately re-ask in the user's harness. Supports resuming a pending question via question_id when keep_pending=true.",
		"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false},
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title": map[string]any{"type": "string", "description": "Optional short heading for the question card."},
				"questions": map[string]any{
					"type":        "array",
					"description": "One or more questions to display in 23step UI / Overlay.",
					"items": map[string]any{
						"type":     "object",
						"required": []string{"question"},
						"properties": map[string]any{
							"id":           map[string]any{"type": "string", "description": "Optional stable question ID (defaults to q1, q2, ...)."},
							"header":       map[string]any{"type": "string", "description": "Optional short category/header pill."},
							"question":     map[string]any{"type": "string", "description": "The question to ask the user."},
							"options":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional selectable choices shown as clickable buttons."},
							"multi_select": map[string]any{"type": "boolean", "description": "Allow selecting multiple options (default false)."},
							"allow_other":  map[string]any{"type": "boolean", "description": "Allow typing a custom free-text response (default true)."},
							"placeholder":  map[string]any{"type": "string", "description": "Optional placeholder text for custom free-text input."},
						},
					},
				},
				"question":        map[string]any{"type": "string", "description": "Shorthand for a single question when questions[] is omitted."},
				"options":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Shorthand choices for a single question."},
				"multi_select":    map[string]any{"type": "boolean", "description": "Shorthand multi_select for a single question."},
				"allow_other":     map[string]any{"type": "boolean", "description": "Shorthand allow_other for a single question (default true)."},
				"run_id":          map[string]any{"type": "string", "description": "Optional active 23step run ID or /s/<id> URL to link this question to."},
				"session_id":      map[string]any{"type": "string", "description": "Optional active session ID."},
				"question_id":     map[string]any{"type": "string", "description": "Resume waiting on an existing pending question ID instead of creating a new one."},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": contract.MinUserQuestionWaitSeconds, "maximum": contract.MaxUserQuestionWaitSeconds, "description": "Seconds to wait for the user's answer in 23step UI before closing and falling back to the harness (defaults to the user's Settings timeout, 60s by default)."},
				"keep_pending":    map[string]any{"type": "boolean", "description": "Keep the question open in 23step UI on timeout instead of closing it for harness fallback (default false)."},
			},
		},
	}
}

func requestHasAskOptIn(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, h := range []string{r.Header.Get("X-23step-Ask"), r.Header.Get("X-Step23-Ask")} {
		switch strings.ToLower(strings.TrimSpace(h)) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	if r.URL != nil {
		q := r.URL.Query()
		for _, k := range []string{"ask", "ask_in_23step", "ask_user"} {
			switch strings.ToLower(strings.TrimSpace(q.Get(k))) {
			case "1", "true", "yes", "on":
				return true
			}
		}
	}
	return false
}

func (s *Server) askUserEnabledForPrincipal(ctx context.Context, p tenant.Principal, rm mcpRouteMeta) bool {
	if rm.pluginsOnly || !p.Has(tenant.ScopeWrite) {
		return false
	}
	if rm.askOptIn {
		return true
	}
	email := strings.TrimSpace(p.Email)
	if email == "" && s.DB != nil && p.OrgID != "" {
		if org, err := s.DB.Org(ctx, p.OrgID); err == nil {
			email = strings.TrimSpace(org.OwnerEmail)
		}
	}
	return s.DB != nil && email != "" && s.DB.UserAskIn23stepEnabled(ctx, p.OrgID, email)
}

func (s *Server) askUserTimeoutSecondsForPrincipal(ctx context.Context, p tenant.Principal) int {
	if s.DB == nil || p.OrgID == "" {
		return contract.DefaultUserQuestionWaitSeconds
	}
	email := strings.TrimSpace(p.Email)
	if email == "" {
		if org, err := s.DB.Org(ctx, p.OrgID); err == nil {
			email = strings.TrimSpace(org.OwnerEmail)
		}
	}
	if email == "" {
		return contract.DefaultUserQuestionWaitSeconds
	}
	return s.DB.UserAskIn23stepTimeoutSeconds(ctx, p.OrgID, email)
}

func parseAskWaitDuration(params json.RawMessage, defaultSec, maxSec int) (time.Duration, bool) {
	var in struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(params) == 0 || json.Unmarshal(params, &in) != nil {
		return 0, false
	}
	if in.Name != "ask_user_in_23step" {
		return 0, false
	}
	sec := defaultSec
	if sec <= 0 {
		sec = contract.DefaultUserQuestionWaitSeconds
	}
	if in.Arguments != nil {
		for _, k := range []string{"timeout_seconds", "wait_seconds"} {
			if raw, ok := in.Arguments[k]; ok {
				switch v := raw.(type) {
				case float64:
					sec = int(v)
				case int:
					sec = v
				}
				break
			}
		}
	}
	if sec < contract.MinUserQuestionWaitSeconds {
		sec = contract.MinUserQuestionWaitSeconds
	}
	capSec := contract.MaxUserQuestionWaitSeconds
	if maxSec > 0 && maxSec < capSec {
		capSec = maxSec
	}
	if sec > capSec {
		sec = capSec
	}
	return time.Duration(sec) * time.Second, true
}

func (s *Server) askUserBaseURL() string {
	if app := strings.TrimRight(strings.TrimSpace(s.AppURL), "/"); app != "" {
		return app
	}
	return strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
}

func (s *Server) askUserIn23step(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	if !p.Has(tenant.ScopeWrite) {
		_ = s.DB.Audit(ctx, p, "ask_user_in_23step", "", "denied", 0)
		return toolError("runs:write scope is required"), nil
	}

	waitSec := s.askUserTimeoutSecondsForPrincipal(ctx, p)
	if _, ok := args["timeout_seconds"]; ok {
		waitSec = intArg(args, "timeout_seconds", waitSec)
	} else if _, ok := args["wait_seconds"]; ok {
		waitSec = intArg(args, "wait_seconds", waitSec)
	}
	if waitSec < contract.MinUserQuestionWaitSeconds {
		waitSec = contract.MinUserQuestionWaitSeconds
	}
	capSec := contract.MaxUserQuestionWaitSeconds
	if s.MaxAskWaitSeconds > 0 && s.MaxAskWaitSeconds < capSec {
		capSec = s.MaxAskWaitSeconds
	}
	if waitSec > capSec {
		waitSec = capSec
	}
	waitDur := time.Duration(waitSec) * time.Second
	keepPending := boolArg(args, "keep_pending") || boolArg(args, "keep_pending_on_timeout")

	var (
		rec contract.UserQuestionRecord
		err error
	)
	resumeID := strings.TrimSpace(strArg(args, "question_id"))
	if resumeID != "" {
		if !contract.ValidUserQuestionID(resumeID) {
			return toolError("invalid question_id"), nil
		}
		rec, err = s.DB.GetUserQuestion(ctx, p.OrgID, resumeID)
		if err != nil {
			if errors.Is(err, tenant.ErrUserQuestionNotFound) {
				return toolError("question not found"), nil
			}
			return toolResult{}, err
		}
		if rec.UserEmail != "" && p.Email != "" && !strings.EqualFold(rec.UserEmail, p.Email) && !s.DB.CanManageOrg(ctx, p.OrgID, p.Email) {
			return toolError("question not found"), nil
		}
	} else {
		title, items, perr := contract.ParseUserQuestionArgs(args)
		if perr != nil {
			return toolError(perr.Error()), nil
		}
		var linkedRun tenant.RunMeta
		hasRun := false
		if ref := firstArgStr(args, "run_id", "run", "step_id", "step"); ref != "" {
			if r, rerr := s.resolve(ctx, p, ref); rerr == nil {
				linkedRun = r
				hasRun = true
			}
		} else if activeID, aerr := s.DB.LatestActiveRun(ctx, p); aerr == nil && activeID != "" {
			if r, rerr := s.DB.GetRun(ctx, p, activeID); rerr == nil {
				linkedRun = r
				hasRun = true
			}
		}
		ownerEmail := strings.ToLower(strings.TrimSpace(p.Email))
		if ownerEmail == "" && hasRun && linkedRun.OwnerEmail != "" {
			ownerEmail = strings.ToLower(strings.TrimSpace(linkedRun.OwnerEmail))
		}
		if ownerEmail == "" {
			if org, oerr := s.DB.Org(ctx, p.OrgID); oerr == nil {
				ownerEmail = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
			}
		}
		now := time.Now().UTC()
		expSec := waitSec + 15
		if keepPending {
			expSec = contract.DefaultUserQuestionExpirySeconds
			if waitSec+120 > expSec {
				expSec = waitSec + 120
			}
		}
		expAt := now.Add(time.Duration(expSec) * time.Second)
		inRec := contract.UserQuestionRecord{
			ID:          contract.NewUserQuestionID(),
			OrgID:       p.OrgID,
			SessionID:   strings.TrimSpace(strArg(args, "session_id")),
			UserEmail:   ownerEmail,
			Status:      contract.UserQuestionStatusPending,
			Title:       title,
			Questions:   items,
			CreatedAt:   now.Format(time.RFC3339),
			CreatedUnix: now.Unix(),
			ExpiresAt:   expAt.Format(time.RFC3339),
			ExpiresUnix: expAt.Unix(),
		}
		if hasRun {
			inRec.RunID = linkedRun.ID
			inRec.ShareID = linkedRun.ShareID
			if inRec.SessionID == "" {
				inRec.SessionID = linkedRun.SessionID
			}
			inRec.SessionTitle = linkedRun.SessionTitle
			inRec.Harness = linkedRun.Harness
			inRec.Repo = linkedRun.GitRepo
			inRec.Hostname = linkedRun.Hostname
		}
		rec, err = s.DB.CreateUserQuestion(ctx, inRec)
		if err != nil {
			return toolResult{}, err
		}
		if s.NotifyUserQuestion != nil {
			s.NotifyUserQuestion(p.OrgID, "user_question_created", rec.RunID)
		}
	}

	// Wait until answered, canceled, expired, or waitDur elapses.
	// Use targeted wakeup notifications (filtering by question ID) with an adaptive
	// safety-net poll interval instead of tight DB polling so waiting calls don't
	// hammer Postgres at scale.
	if rec.Status == contract.UserQuestionStatusPending {
		var (
			targetedCh <-chan struct{}
			legacyCh   <-chan string
			unsub      = func() {}
		)
		if s.SubscribeUserQuestion != nil {
			targetedCh, unsub = s.SubscribeUserQuestion(p.OrgID, rec.ID)
		} else if s.SubscribeLive != nil {
			legacyCh, unsub = s.SubscribeLive(p.OrgID)
		}
		defer unsub()

		pollInterval := 2 * time.Second
		if (targetedCh != nil || legacyCh != nil) && (s.LiveNotifyHealthy == nil || s.LiveNotifyHealthy()) {
			pollInterval = 15 * time.Second
		}

		waitCtx, cancel := context.WithTimeout(ctx, waitDur)
		defer cancel()
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()

	waitLoop:
		for {
			latest, gerr := s.DB.GetUserQuestion(waitCtx, p.OrgID, rec.ID)
			if gerr == nil {
				rec = latest
				if rec.Status != contract.UserQuestionStatusPending {
					break waitLoop
				}
			}
			select {
			case <-waitCtx.Done():
				break waitLoop
			case <-targetedCh:
				// Immediately re-check only when this exact question was answered/canceled.
			case kind := <-legacyCh:
				if kind != "" && kind != "user_question_answered" {
					// Ignore unrelated org events (run_updated, screenshots, etc.) to prevent DB fan-out.
					for {
						select {
						case <-waitCtx.Done():
							break waitLoop
						case nextKind := <-legacyCh:
							if nextKind == "" || nextKind == "user_question_answered" {
								continue waitLoop
							}
						case <-ticker.C:
							continue waitLoop
						}
					}
				}
			case <-ticker.C:
			}
		}
	}

	if rec.Status == contract.UserQuestionStatusPending && !keepPending {
		expCtx, expCancel := context.WithTimeout(context.Background(), 3*time.Second)
		latest, transitioned, eerr := s.DB.ExpireUserQuestion(expCtx, p.OrgID, rec.ID)
		expCancel()
		if eerr == nil {
			rec = latest
			if transitioned && s.NotifyUserQuestion != nil {
				s.NotifyUserQuestion(p.OrgID, "user_question_answered", rec.RunID)
			}
		}
	}

	base := s.askUserBaseURL()
	answerURL := base + "/app/runs"
	if rec.OpenURL != "" {
		answerURL = base + rec.OpenURL
	}
	_ = s.DB.Audit(ctx, p, "ask_user_in_23step", rec.RunID, rec.Status, 0)

	structured := map[string]any{
		"question_id": rec.ID,
		"status":      rec.Status,
		"run_id":      rec.RunID,
		"session_id":  rec.SessionID,
		"answer_url":  answerURL,
		"questions":   rec.Questions,
	}

	switch rec.Status {
	case contract.UserQuestionStatusAnswered:
		structured["answered_by"] = rec.AnsweredBy
		structured["answered_at"] = rec.AnsweredAt
		structured["answers"] = rec.Answers
		body := contract.FormatUserQuestionAnswerText(rec)
		return toolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": "User answered in 23step UI:\n" + s.fence("uq:"+rec.ID, body),
			}},
			StructuredContent: structured,
		}, nil
	case contract.UserQuestionStatusCanceled:
		structured["answered_by"] = rec.AnsweredBy
		structured["answered_at"] = rec.AnsweredAt
		structured["fallback_to_harness"] = true
		structured["fallback_reason"] = "dismissed"
		return toolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": contract.FormatUserQuestionFallbackText(rec, "dismissed"),
			}},
			StructuredContent: structured,
		}, nil
	case contract.UserQuestionStatusTimedOut:
		structured["fallback_to_harness"] = true
		structured["fallback_reason"] = "timeout"
		return toolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": contract.FormatUserQuestionFallbackText(rec, "timeout"),
			}},
			StructuredContent: structured,
		}, nil
	default:
		return toolResult{
			Content: []any{map[string]any{
				"type": "text",
				"text": fmt.Sprintf("Still waiting for user answer in 23step UI (%s). Call ask_user_in_23step(question_id=%q) to keep waiting without re-posting the question, or re-ask directly in your harness.", answerURL, rec.ID),
			}},
			StructuredContent: structured,
		}, nil
	}
}
