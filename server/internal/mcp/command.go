package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) writeRun(ctx context.Context, p tenant.Principal, args map[string]any) (string, error) {
	if p.UploadRun != "" {
		if corr := strings.TrimSpace(strArg(args, "correlation_id")); corr != "" {
			run, err := s.DB.FindCorrelation(ctx, p.OrgID, corr)
			if err != nil || run.ID != p.UploadRun {
				return "", tenant.ErrScope
			}
		}
		return p.UploadRun, s.DB.OwnRun(ctx, p, p.UploadRun)
	}
	if corr := strings.TrimSpace(strArg(args, "correlation_id")); corr != "" {
		if !contract.ValidActorID(corr) {
			return "", tenant.ErrScope
		}
		run, err := s.DB.FindCorrelation(ctx, p.OrgID, corr)
		if err != nil {
			return "", err
		}
		owner := strings.ToLower(strings.TrimSpace(p.Email))
		if owner == "" || !strings.EqualFold(owner, run.OwnerEmail) {
			return "", tenant.ErrScope
		}
		return run.ID, s.DB.OwnRun(ctx, p, run.ID)
	}
	runID := firstArgStr(args, "run_id", "run", "step_id", "step", "id")
	if runID == "" {
		return s.DB.LatestActiveRun(ctx, p)
	}
	run, err := s.resolve(ctx, p, runID)
	if err != nil {
		return "", err
	}
	if err := s.DB.OwnRun(ctx, p, run.ID); err != nil {
		return "", err
	}
	return run.ID, nil
}

func (s *Server) createUploadToken(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	if !p.CanMintTokens() {
		_ = s.DB.Audit(ctx, p, "create_upload_token", "", "denied", 0)
		return toolError("a signed-in session is required to create tokens"), nil
	}
	if !p.Has(tenant.ScopeWrite) {
		return toolError("runs:write scope is required"), nil
	}
	ref := firstArgStr(args, "run", "run_id", "step", "step_id", "id")
	run, err := s.resolve(ctx, p, ref)
	if err != nil {
		return toolResult{}, err
	}
	if err := s.DB.OwnRun(ctx, p, run.ID); err != nil {
		return toolResult{}, err
	}
	ttl := time.Duration(intArg(args, "ttl_seconds", 3600)) * time.Second
	plain, exp, err := s.DB.CreateUploadToken(ctx, p, run.ID, ttl)
	if err != nil {
		return toolResult{}, err
	}
	if err := s.DB.Audit(ctx, p, "create_upload_token", run.ID, "ok", 0); err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Content: []any{map[string]any{"type": "text", "text": "upload token minted"}},
		StructuredContent: map[string]any{
			"token": plain, "expires_at": exp.UTC().Format(time.RFC3339), "run_id": run.ID,
		},
	}, nil
}

func (s *Server) stepPreview(ctx context.Context, p tenant.Principal, args map[string]any, tool string) (toolResult, error) {
	ref := strArg(args, "step")
	if ref == "" {
		ref = strArg(args, "id")
	}
	run, err := s.resolve(ctx, p, ref)
	if err != nil {
		return toolResult{}, err
	}
	if s.Preview == nil {
		return toolError("preview is not available"), nil
	}
	doc, err := s.Preview(ctx, run.ID)
	if err != nil {
		return toolResult{}, err
	}
	if len(doc.Bytes) > s.cap() {
		return toolError("preview exceeds the size cap"), nil
	}
	base := strings.TrimRight(s.AppURL, "/")
	if base == "" {
		base = strings.TrimRight(s.PublicURL, "/")
	}
	stepURL := base + "/s/" + run.ShareID
	seqs := make([]string, len(doc.Seqs))
	for i, n := range doc.Seqs {
		seqs[i] = strconv.Itoa(n)
	}
	if tool == "" {
		tool = "get_step_preview"
	}
	text := fmt.Sprintf("frames: %d\nseqs: %s\nduration_ms: %d\nstep_url: %s", doc.Entries, strings.Join(seqs, ","), doc.DurationMS, stepURL)
	if man, err := s.Frames.Manifest(ctx, run.ID); err == nil {
		cmds, _ := s.DB.ListCommands(ctx, runOrg(run, p), run.ID)
		if branches := journeyFrom(man.Frames, cmds); len(branches) > 0 {
			names := make([]string, len(branches))
			for i, b := range branches {
				names[i] = b.ID
			}
			text += "\nbranches: " + strings.Join(names, ",")
		}
	}
	if err := s.DB.Audit(ctx, p, tool, run.ID, "ok", len(doc.Bytes)); err != nil {
		return toolResult{}, err
	}
	mime := doc.MIME
	if mime == "" {
		mime = "image/png"
	}
	return toolResult{
		Content: []any{
			map[string]any{"type": "text", "text": newFence()(text)},
			map[string]any{"type": "image", "data": base64.StdEncoding.EncodeToString(doc.Bytes), "mimeType": mime},
		},
		StructuredContent: map[string]any{
			"mime": mime, "seqs": doc.Seqs, "duration_ms": doc.DurationMS,
			"frames": doc.Entries, "step_url": stepURL, "bytes": len(doc.Bytes),
		},
	}, nil
}

func (s *Server) redactPII(ctx context.Context, orgID string) bool {
	if s.DB == nil || orgID == "" {
		return true
	}
	return s.DB.OrgRedactPII(ctx, orgID)
}

func (s *Server) setStepPrompt(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	if !p.Has(tenant.ScopeWrite) {
		if err := s.DB.Audit(ctx, p, "set_run_prompt", "", "denied", 0); err != nil {
			return toolResult{}, err
		}
		return toolError("runs:write scope is required"), nil
	}
	raw := strArg(args, "prompt")
	if strings.TrimSpace(raw) == "" {
		return toolError("prompt is empty"), nil
	}
	text, redacted, truncated := contract.PreparePromptPII(raw, s.redactPII(ctx, p.OrgID))
	if text == "" {
		return toolError("prompt is empty"), nil
	}
	sessionID := strings.TrimSpace(strArg(args, "session_id"))
	if sessionID != "" && !contract.ValidSessionID(sessionID) {
		return toolError("session_id must be 1-128 letters, digits, _ or -"), nil
	}
	previous := firstArgStr(args, "previous_run", "previous_step", "parent_run_id")
	if previous != "" && !contract.ValidRunID(previous) {
		return toolError("previous_run must be a run id"), nil
	}
	runID, err := s.writeRun(ctx, p, args)
	if err != nil {
		return toolResult{}, err
	}
	host := contract.CleanHostname(strArg(args, "hostname"))
	saved, err := s.DB.SetStepPrompt(ctx, p, tenant.PromptUpdate{
		RunID: runID, Prompt: text, Redacted: redacted, Truncated: truncated,
		SessionID: sessionID, PreviousRunID: previous, SetPrevious: previous != "",
		Hostname: host,
		ConversationID: strArg(args, "conversation_id"),
		SessionTitle:   strArg(args, "session_title"),
		AgentName:      strArg(args, "agent_name"),
		AgentRole:      strArg(args, "agent_role"),
		Killed:         boolArg(args, "killed"),
		GitRepo:        strArg(args, "git_repo"),
		GitBranch:      strArg(args, "git_branch"),
		Workspace:      strArg(args, "workspace"),
	})
	if err != nil {
		if errors.Is(err, tenant.ErrLink) {
			return toolError(err.Error()), nil
		}
		return toolResult{}, err
	}
	if err := s.DB.Audit(ctx, p, "set_run_prompt", runID, "ok", len(text)); err != nil {
		return toolResult{}, err
	}
	estSteps := intArg(args, "estimated_steps", 0)
	etaSecs := intArg(args, "eta_seconds", 0)
	if (estSteps > 0 || etaSecs > 0) && s.RecordRunEstimate != nil {
		s.RecordRunEstimate(p.OrgID, runID, 0, estSteps, etaSecs)
	}
	if s.NotifyRunUpdated != nil {
		s.NotifyRunUpdated(p.OrgID, runID)
	}
	respBody := map[string]any{
		"run_id": saved.ID, "prompt": saved.Prompt, "prompt_redacted": saved.PromptRedacted,
		"prompt_truncated": saved.PromptTruncated, "session_id": saved.SessionID,
		"previous_run_id": saved.PreviousRunID, "previous_step_id": saved.PreviousRunID,
	}
	if saved.ConversationID != "" {
		respBody["conversation_id"] = saved.ConversationID
	}
	if saved.SessionTitle != "" {
		respBody["session_title"] = saved.SessionTitle
	}
	if saved.AgentName != "" {
		respBody["agent_name"] = saved.AgentName
	}
	if saved.AgentRole != "" {
		respBody["agent_role"] = saved.AgentRole
	}
	if saved.GitRepo != "" {
		respBody["git_repo"] = saved.GitRepo
	}
	if saved.GitBranch != "" {
		respBody["git_branch"] = saved.GitBranch
	}
	if saved.Workspace != "" {
		respBody["workspace"] = saved.Workspace
	}
	if saved.Hostname != "" {
		respBody["hostname"] = saved.Hostname
	}
	return toolResult{
		Content:           []any{map[string]any{"type": "text", "text": "prompt stored"}},
		StructuredContent: respBody,
	}, nil
}

func stepSummary(run tenant.RunMeta) map[string]any {
	name := run.Name
	if strings.TrimSpace(name) == "" {
		name = contract.PromptTitle(run.Prompt)
	}
	out := map[string]any{
		"id": run.ID, "run_id": run.ID, "name": name, "source": run.Source, "visibility": run.Visibility,
		"discoverability": run.Discoverability, "owner_email": run.OwnerEmail,
		"created_at": run.CreatedAt, "share_id": run.ShareID, "correlation_id": run.CorrelationID,
		"prompt": run.Prompt, "session_id": run.SessionID,
		"previous_run_id": run.PreviousRunID, "previous_step_id": run.PreviousRunID,
	}
	if run.ConversationID != "" {
		out["conversation_id"] = run.ConversationID
	}
	if run.SessionTitle != "" {
		out["session_title"] = run.SessionTitle
	}
	if run.AgentName != "" {
		out["agent_name"] = run.AgentName
	}
	if run.AgentRole != "" {
		out["agent_role"] = run.AgentRole
	}
	if run.Killed {
		out["killed"] = true
	}
	if run.GitRepo != "" {
		out["git_repo"] = run.GitRepo
	}
	if run.GitBranch != "" {
		out["git_branch"] = run.GitBranch
	}
	if run.Workspace != "" {
		out["workspace"] = run.Workspace
	}
	if run.IsBackground {
		out["is_background"] = true
		if run.BackgroundKind != "" {
			out["background_kind"] = run.BackgroundKind
		}
	}
	if run.Harness != "" {
		out["harness"] = run.Harness
	}
	if run.Model != "" {
		out["model"] = run.Model
	}
	if run.Hostname != "" {
		out["hostname"] = run.Hostname
	}
	if run.ScreenshotCount > 0 {
		out["has_screenshots"] = true
		out["screenshot_count"] = run.ScreenshotCount
	}
	out["error_count"] = run.ErrorCount
	if total := contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens); total > 0 {
		out["token_usage"] = contract.TokenUsage{
			InputTokens:     run.InputTokens,
			OutputTokens:    run.OutputTokens,
			CacheReadTokens: run.CacheReadTokens,
			TotalTokens:     total,
		}
	}
	return out
}

func filterChain(canSee func(tenant.RunMeta) bool, current string, chain []tenant.RunMeta) (steps []map[string]any, prevID, nextID, prevURL, nextURL string) {
	var visible []tenant.RunMeta
	visibleIDs := map[string]bool{}
	for _, run := range chain {
		if canSee != nil && canSee(run) {
			visible = append(visible, run)
			visibleIDs[run.ID] = true
		}
	}
	at := -1
	steps = make([]map[string]any, 0, len(visible))
	for i, run := range visible {
		item := map[string]any{
			"id": run.ID, "share_id": run.ShareID, "name": run.Name, "prompt": run.Prompt, "current": run.ID == current,
		}
		if run.PreviousRunID != "" && visibleIDs[run.PreviousRunID] {
			item["previous_step_id"] = run.PreviousRunID
		}
		if run.IsBackground {
			item["is_background"] = true
			if run.BackgroundKind != "" {
				item["background_kind"] = run.BackgroundKind
			}
		}
		steps = append(steps, item)
		if run.ID == current {
			at = i
		}
	}
	if at >= 0 {
		curRun := visible[at]
		if curRun.PreviousRunID != "" && visibleIDs[curRun.PreviousRunID] {
			prevID = curRun.PreviousRunID
		} else if at > 0 && !curRun.IsBackground {
			for j := at - 1; j >= 0; j-- {
				if !visible[j].IsBackground {
					prevID = visible[j].ID
					break
				}
			}
		}
		for j := 0; j < len(visible); j++ {
			if j != at && visible[j].PreviousRunID == current && !visible[j].IsBackground {
				nextID = visible[j].ID
				break
			}
		}
		if nextID == "" {
			for j := 0; j < len(visible); j++ {
				if j != at && visible[j].PreviousRunID == current {
					nextID = visible[j].ID
					break
				}
			}
		}
		if nextID == "" && !curRun.IsBackground {
			for j := at + 1; j < len(visible); j++ {
				if !visible[j].IsBackground && visible[j].PreviousRunID == "" {
					nextID = visible[j].ID
					break
				}
			}
		}
	}
	return steps, prevID, nextID, "", ""
}

func (s *Server) recordCommand(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	if !p.Has(tenant.ScopeWrite) {
		if err := s.DB.Audit(ctx, p, "record_command", "", "denied", 0); err != nil {
			return toolResult{}, err
		}
		return toolError("runs:write scope is required"), nil
	}
	raw := cleanCommand(strArg(args, "command"))
	if raw == "" {
		return toolError("command is empty"), nil
	}
	redacted, was := contract.RedactCommandPII(raw, s.redactPII(ctx, p.OrgID))
	stored, truncated := contract.CapCommand(redacted)
	cwd := clipField(cleanCommand(strArg(args, "cwd")), 1024)
	shell := clipField(cleanCommand(strArg(args, "shell")), 256)
	started := strings.TrimSpace(strArg(args, "started_at"))
	if started == "" {
		now := time.Now
		if s.Now != nil {
			now = s.Now
		}
		started = now().UTC().Format(time.RFC3339Nano)
	} else if _, err := time.Parse(time.RFC3339, started); err != nil {
		if _, err2 := time.Parse(time.RFC3339Nano, started); err2 != nil {
			return toolError("started_at must be RFC3339"), nil
		}
	}
	exitCode, ok := optionalInt(args, "exit_code")
	if !ok {
		return toolError("exit_code must be an integer"), nil
	}
	duration, ok := optionalInt(args, "duration_ms")
	if !ok || (duration != nil && *duration < 0) {
		return toolError("duration_ms must be a non-negative integer"), nil
	}
	runID, err := s.writeRun(ctx, p, args)
	if err != nil {
		return toolResult{}, err
	}
	branch := contract.NormalizeBranch(strArg(args, "branch"))
	if branch != "" && !contract.ValidActorID(branch) {
		return toolError("branch is invalid"), nil
	}
	parent := strings.TrimSpace(strArg(args, "parent_branch"))
	forkBranch := strings.TrimSpace(strArg(args, "fork_branch"))
	forkKind := strings.TrimSpace(strArg(args, "fork_kind"))
	if forkKind != "" && forkKind != "frame" && forkKind != "command" {
		return toolError("fork_kind must be frame or command"), nil
	}
	retry, err := s.DB.AllowCommand(ctx, p)
	if err != nil {
		if errors.Is(err, tenant.ErrLimited) {
			return toolResult{}, limitError{retry: retry}
		}
		return toolResult{}, err
	}
	host := contract.CleanHostname(strArg(args, "hostname"))
	saved, err := s.DB.RecordCommand(ctx, p, tenant.CommandInput{
		RunID: runID, Command: stored, Truncated: truncated, Redacted: was,
		Cwd: cwd, Shell: shell, Hostname: host, ExitCode: exitCode, StartedAt: started, DurationMS: duration,
		Branch: branch, ParentBranch: parent, ForkKind: forkKind, ForkSeq: intArg(args, "fork_seq", 0), ForkBranch: forkBranch,
	})
	if err != nil {
		return toolResult{}, err
	}
	if err := s.DB.Audit(ctx, p, "record_command", runID, "ok", len(stored)); err != nil {
		return toolResult{}, err
	}
	if s.NotifyRunUpdated != nil {
		s.NotifyRunUpdated(p.OrgID, runID)
	}
	body := map[string]any{
		"id": runID, "seq": saved.Seq, "kind": "command", "command": saved.Command,
		"truncated": saved.Truncated, "redacted": saved.Redacted, "started_at": saved.StartedAt,
		"cwd": saved.Cwd, "shell": saved.Shell,
	}
	if saved.Hostname != "" {
		body["hostname"] = saved.Hostname
	}
	if saved.ExitCode != nil {
		body["exit_code"] = *saved.ExitCode
	}
	if saved.DurationMS != nil {
		body["duration_ms"] = *saved.DurationMS
	}
	return toolResult{
		Content:           []any{map[string]any{"type": "text", "text": newFence()(saved.Command)}},
		StructuredContent: body,
	}, nil
}

func (s *Server) commandFrame(ctx context.Context, p tenant.Principal, run tenant.RunMeta, seq int) (toolResult, error) {
	cmds, err := s.DB.ListCommands(ctx, runOrg(run, p), run.ID)
	if err != nil {
		return toolResult{}, err
	}
	for _, c := range cmds {
		if c.Seq != seq {
			continue
		}
		if err := s.DB.Audit(ctx, p, "get_frame", run.ID, "ok", len(c.Command)); err != nil {
			return toolResult{}, err
		}
		body := map[string]any{
			"id": run.ID, "seq": c.Seq, "kind": "command", "command": c.Command,
			"cwd": c.Cwd, "shell": c.Shell, "truncated": c.Truncated, "redacted": c.Redacted,
			"started_at": c.StartedAt, "description": c.Note,
		}
		if c.Hostname != "" {
			body["hostname"] = c.Hostname
		}
		if c.ExitCode != nil {
			body["exit_code"] = *c.ExitCode
		}
		if c.DurationMS != nil {
			body["duration_ms"] = *c.DurationMS
		}
		return toolResult{
			Content:           []any{map[string]any{"type": "text", "text": newFence()(c.Command)}},
			StructuredContent: body,
		}, nil
	}
	return toolResult{}, tenant.ErrNotFound
}

func cleanCommand(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\t' || r >= 0x20 {
			return r
		}
		return -1
	}, s)
	return strings.TrimSpace(s)
}

func clipField(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}

func optionalInt(args map[string]any, key string) (*int, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, true
	}
	switch n := v.(type) {
	case float64:
		i := int(n)
		return &i, true
	case int:
		i := n
		return &i, true
	default:
		return nil, false
	}
}
