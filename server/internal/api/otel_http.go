package api

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	colllog "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/server/internal/tenant"
)

const otelMaxBody = 1 << 20

func (s *Server) otelTraces(w http.ResponseWriter, r *http.Request) {
	s.otelExport(w, r, true)
}

func (s *Server) otelLogs(w http.ResponseWriter, r *http.Request) {
	s.otelExport(w, r, false)
}

func (s *Server) otelExport(w http.ResponseWriter, r *http.Request, traces bool) {
	p, ok := s.otelPrincipal(w, r)
	if !ok {
		return
	}
	if s.otelLimit != nil && !s.otelLimit.allow(p.OrgID, time.Now()) {
		s.writeOTLP(w, r, traces, 1, "rate limit exceeded")
		return
	}
	body, tooBig, err := readOTLP(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if tooBig {
		s.writeOTLP(w, r, traces, 1, "request exceeds 1 MiB")
		return
	}
	redactPII := s.redactPII(r.Context(), p.OrgID)
	var events []otelmap.Event
	var rejected int64
	jsonBody := otelJSON(r)
	if traces {
		req := &colltrace.ExportTraceServiceRequest{}
		if err := unmarshalOTLP(body, jsonBody, req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid otlp")
			return
		}
		events, rejected = otelmap.FromSpansPII(req.GetResourceSpans(), redactPII)
	} else {
		req := &colllog.ExportLogsServiceRequest{}
		if err := unmarshalOTLP(body, jsonBody, req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid otlp")
			return
		}
		events, rejected = otelmap.FromLogsPII(req.GetResourceLogs(), redactPII)
	}
	stored, dropped, planLimited, runID, shareID, err := s.storeTraceEvents(r.Context(), p, events, redactPII)
	if err != nil {
		s.fail(w, err)
		return
	}
	if runID != "" {
		w.Header().Set("X-Step23-Run-Id", runID)
		if shareID != "" {
			w.Header().Set("X-Step23-Step-Url", s.stepURL(r, shareID))
		}
		s.writeFeedbackSeqHeader(r.Context(), w, p.OrgID, runID)
	}
	rejected += dropped
	msg := ""
	if planLimited > 0 && stored == 0 {
		msg = "plan limit exceeded"
	} else if planLimited > 0 {
		msg = "some events exceeded plan limit"
	} else if rejected > 0 {
		msg = "some events were rejected"
		if stored == 0 {
			msg = "no events stored"
		}
	}
	s.writeOTLP(w, r, traces, rejected, msg)
}

func (s *Server) otelPrincipal(w http.ResponseWriter, r *http.Request) (tenant.Principal, bool) {
	header := r.Header.Get("Authorization")
	if len(header) < 8 || !strings.EqualFold(header[:7], "bearer ") || strings.TrimSpace(header[7:]) == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return tenant.Principal{}, false
	}
	p, err := s.lookupPrincipal(r)
	if errors.Is(err, tenant.ErrAPIKeysDisabled) {
		writeErr(w, http.StatusForbidden, "API keys are disabled by organization policy; run `23step login` to authenticate with OAuth")
		return tenant.Principal{}, false
	}
	if err != nil || p.OrgID == "" || !p.Has(tenant.ScopeWrite) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return tenant.Principal{}, false
	}
	return p, true
}

var errSkipEmptySession = errors.New("skip empty session heartbeat without active run")

func isEmptySessionTraceEvent(ev otelmap.Event) bool {
	if ev.Kind != "session" {
		return false
	}
	if strings.TrimSpace(ev.Text) != "" || strings.TrimSpace(ev.Args) != "" || strings.TrimSpace(ev.Result) != "" || strings.TrimSpace(ev.ToolName) != "" {
		return false
	}
	if ev.InputTokens > 0 || ev.OutputTokens > 0 || ev.CacheReadTokens > 0 || ev.TotalTokens > 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(ev.Status)) {
	case "", "ok", "unset", "status_code_unset", "status_code_ok":
		return true
	default:
		return false
	}
}

func isTrailingPostTurnTraceEvent(ev otelmap.Event) bool {
	switch ev.Kind {
	case "assistant_response", "thought", "tool_result", "session":
		return true
	default:
		return false
	}
}

func (s *Server) storeTraceEvents(ctx context.Context, p tenant.Principal, events []otelmap.Event, redactPII bool) (stored int, rejected int64, planLimited int64, runID string, shareID string, err error) {
	owner := strings.ToLower(strings.TrimSpace(p.Email))
	if owner == "" {
		if org, oerr := s.accounts.Org(ctx, p.OrgID); oerr == nil {
			owner = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	batchHasStarter := map[string]bool{}
	for _, ev := range events {
		if ev.SessionID != "" && !isTrailingPostTurnTraceEvent(ev) {
			batchHasStarter[ev.SessionID] = true
		}
	}
	type estHint struct {
		pct, estSteps, etaSecs, curWork int
	}
	type group struct {
		run            tenant.RunMeta
		created        bool
		reopen         bool
		hasStopSession bool
		finUnix        int64
		thinkingLevel  string
		est            *estHint
		launchID       string
		launchBg       bool
		evs            []tenant.TraceEvent
	}
	groups := map[string]*group{}
	var groupOrder []string
	var blockedLabel string
	for _, ev := range events {
		run, created, rerr := s.traceRun(ctx, p, owner, ev, batchHasStarter[ev.SessionID], redactPII)
		if rerr != nil {
			if errors.Is(rerr, errSkipEmptySession) {
				continue
			}
			if errors.Is(rerr, errPlanLimited) {
				rejected++
				planLimited++
				if blockedLabel == "" {
					blockedLabel = contract.PromptTitle(ev.Text)
					if blockedLabel == "" && ev.ToolName != "" {
						blockedLabel = contract.PromptTitle(ev.ToolName)
					}
				}
				continue
			}
			if errors.Is(rerr, errNotFound) || errors.Is(rerr, tenant.ErrNotFound) {
				rejected++
				continue
			}
			return stored, rejected, planLimited, runID, shareID, rerr
		}
		if runID == "" {
			runID = run.ID
		}
		g := groups[run.ID]
		if g == nil {
			var finUnix int64
			if run.Finalized {
				if ft, ok := contract.ParseStepTime(run.FinalizedAt); ok {
					finUnix = ft.UnixNano()
				}
			}
			g = &group{run: run, created: created, finUnix: finUnix}
			groups[run.ID] = g
			groupOrder = append(groupOrder, run.ID)
		} else if created {
			g.created = true
		}
		if ev.Kind == "session" {
			stLow := strings.ToLower(strings.TrimSpace(ev.Status))
			if strings.TrimSpace(ev.Text) != "" || (stLow != "" && stLow != "ok" && stLow != "unset" && stLow != "status_code_unset" && stLow != "status_code_ok") {
				g.hasStopSession = true
			}
		} else if g.run.Finalized && !g.run.Killed && !ev.Killed && !isManualCompletedOutcome(g.run.Outcome, g.run.OutcomeDetail) && ev.RunID == g.run.ID && (ev.Kind == "tool_call" || ev.Kind == "subagent") {
			if g.finUnix == 0 || ev.TsUnix > g.finUnix {
				g.reopen = true
			}
		}
		text, redP, truncP := contract.PreparePromptPII(ev.Text, redactPII)
		if (g.run.Prompt == "" || tenant.PrefersPromptText(text, g.run.Prompt)) && (ev.Kind == "user_prompt" || (ev.IsBackground && ev.Kind == "subagent")) && text != "" {
			if updated, err := s.accounts.SetStepPrompt(ctx, p, tenant.PromptUpdate{
				RunID: run.ID, Prompt: text, Redacted: ev.Redacted || redP, Truncated: ev.Truncated || truncP,
				SessionID: run.SessionID,
				PreviousRunID: ev.PreviousRunID, SetPrevious: g.run.PreviousRunID == "" && ev.PreviousRunID != "",
				IsBackground: ev.IsBackground, SetBackground: ev.IsBackground, BackgroundKind: ev.BackgroundKind,
				Hostname: ev.Hostname,
				ConversationID: ev.ConversationID, SessionTitle: ev.SessionTitle,
				AgentName: ev.AgentName, AgentRole: ev.AgentRole, Killed: ev.Killed,
				GitRepo: ev.GitRepo, GitBranch: ev.GitBranch, Workspace: ev.Workspace,
			}); err == nil {
				g.run = updated
			}
		} else {
			if (ev.IsBackground && !g.run.IsBackground) || (ev.PreviousRunID != "" && g.run.PreviousRunID == "") {
				if updated, err := s.accounts.SetRunBackground(ctx, p, run.ID, ev.IsBackground, ev.BackgroundKind, ev.PreviousRunID); err == nil {
					g.run = updated
				}
			}
			needMeta := (ev.ConversationID != "" && g.run.ConversationID == "") ||
				(ev.SessionTitle != "" && ev.SessionTitle != g.run.SessionTitle) ||
				(ev.AgentName != "" && g.run.AgentName == "") ||
				(ev.AgentRole != "" && g.run.AgentRole == "") ||
				(ev.Killed && !g.run.Killed) ||
				(ev.GitRepo != "" && g.run.GitRepo == "") ||
				(ev.GitBranch != "" && g.run.GitBranch == "") ||
				(ev.Workspace != "" && g.run.Workspace == "")
			if needMeta {
				if err := s.accounts.UpdateRunSessionMeta(ctx, p, run.ID, tenant.RunSessionMetaUpdate{
					ConversationID: ev.ConversationID,
					SessionTitle:   ev.SessionTitle,
					AgentName:      ev.AgentName,
					AgentRole:      ev.AgentRole,
					Killed:         ev.Killed,
					GitRepo:        ev.GitRepo,
					GitBranch:      ev.GitBranch,
					Workspace:      ev.Workspace,
				}); err == nil {
					if refreshed, gerr := s.accounts.GetRun(ctx, p, run.ID); gerr == nil {
						g.run = refreshed
					}
				}
			}
		}
		if g.run.Hostname == "" && ev.Hostname != "" {
			s.backfillRunHostname(ctx, p, run.ID, ev.Hostname)
			g.run.Hostname = ev.Hostname
		}
		if ev.ThinkingLevel != "" {
			g.thinkingLevel = ev.ThinkingLevel
		}
		if ev.LaunchID != "" {
			isBg := ev.IsBackground || g.run.IsBackground
			if g.launchID == "" || (g.launchBg && !isBg) {
				g.launchID = ev.LaunchID
				g.launchBg = isBg
			}
		}
		if ev.ProgressPct > 0 || ev.EstimatedSteps > 0 || ev.ETASeconds > 0 {
			curWork := (g.run.EventCount+len(g.evs)+1)/2 + g.run.CommandCount + g.run.FrameCount
			g.est = &estHint{pct: ev.ProgressPct, estSteps: ev.EstimatedSteps, etaSecs: ev.ETASeconds, curWork: curWork}
		}
		g.evs = append(g.evs, tenant.TraceEvent{
			ID: otelmap.EventID(run.ID, ev.SpanID, ev.Kind, ev.Ts), OrgID: p.OrgID, RunID: run.ID,
			Kind: ev.Kind, Ts: ev.Ts, TsUnix: ev.TsUnix, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Hostname: ev.Hostname, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
			InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
			CacheReadTokens: ev.CacheReadTokens, TotalTokens: ev.TotalTokens,
			Truncated: ev.Truncated, Redacted: ev.Redacted, SpanID: ev.SpanID,
		})
	}
	for _, id := range groupOrder {
		g := groups[id]
		if err := s.accounts.InsertTraceEvents(ctx, p, g.evs); err != nil {
			return stored, rejected, planLimited, runID, shareID, err
		}
		if g.launchID != "" && owner != "" {
			_ = s.accounts.LinkSessionLaunchRun(ctx, p, owner, g.launchID, g.run.SessionID, g.run.ID, g.launchBg)
		}
		s.recordPassiveInventoryFromTraceEvents(ctx, p.OrgID, p.Email, g.run, g.evs)
		if s.live != nil {
			if g.thinkingLevel != "" {
				s.live.setThinkingLevel(g.run.ID, g.thinkingLevel)
			}
			if g.est != nil {
				s.live.setRunEstimate(g.run.ID, g.est.pct, g.est.estSteps, g.est.etaSecs, g.est.curWork)
			}
		}
		reopened := false
		if g.run.Finalized {
			if g.reopen && !g.hasStopSession && s.reopenFinalizedRun(ctx, p, g.run.ID) {
				g.run.Finalized = false
				g.run.FinalizedAt = ""
				g.run.Outcome = ""
				g.run.OutcomeDetail = ""
				reopened = true
			} else {
				s.invalidateRunCache(g.run.ID)
			}
		}
		stored += len(g.evs)
		if !reopened {
			sigKind := "run_updated"
			if g.created {
				sigKind = "run_started"
			}
			s.notifyLive(p.OrgID, sigKind, g.run.ID)
		}
	}
	if runID != "" {
		if g := groups[runID]; g != nil {
			shareID = g.run.ShareID
			if shareID == "" {
				if sh, serr := s.ensureShare(ctx, runID, g.run.OwnerEmail, s.runDefaultVisibility(ctx, p, runID)); serr == nil {
					_ = s.accounts.BindShare(ctx, p, runID, sh.ShareID, sh.Visibility)
					shareID = sh.ShareID
				}
			}
		}
	}
	if planLimited > 0 {
		s.recordQuotaBlock(p.OrgID, blockedLabel)
	}
	return stored, rejected, planLimited, runID, shareID, nil
}

func (s *Server) traceRun(ctx context.Context, p tenant.Principal, owner string, ev otelmap.Event, batchHasStarter, redactPII bool) (tenant.RunMeta, bool, error) {
	if ev.RunID != "" {
		if err := s.accounts.OwnRun(ctx, p, ev.RunID); err == nil {
			run, err := s.accounts.GetRun(ctx, p, ev.RunID)
			return run, false, err
		} else if !errors.Is(err, tenant.ErrNotFound) || ev.SessionID == "" {
			return tenant.RunMeta{}, false, err
		}
	}
	if ev.SessionID == "" || owner == "" {
		return tenant.RunMeta{}, false, tenant.ErrNotFound
	}
	now := time.Now().UTC()
	if run, err := s.accounts.LatestSessionRun(ctx, p.OrgID, owner, ev.SessionID); err == nil {
		if batchHasStarter && s.staleRunTimeout > 0 && run.CreatedUnix > 0 && now.Add(-s.staleRunTimeout).UnixNano() > run.CreatedUnix {
			if _, reaped := s.maybeReapSingleRun(ctx, p.OrgID, run.ID, now); reaped {
				if ev.PreviousRunID == "" && !ev.IsBackground && !run.IsBackground {
					ev.PreviousRunID = run.ID
				}
				goto createNew
			}
		}
		if ev.Kind == "user_prompt" && !ev.IsBackground && (!run.IsBackground || strings.EqualFold(run.BackgroundKind, "background")) &&
			strings.TrimSpace(ev.Text) != "" && strings.TrimSpace(run.Prompt) != "" &&
			!tenant.SameUserPromptText(ev.Text, run.Prompt) {
			s.autoFinalizeSessionRun(ctx, p, owner, run)
			if ev.PreviousRunID == "" {
				ev.PreviousRunID = run.ID
			}
		} else if ev.Kind == "user_prompt" && !ev.IsBackground && contract.HasHumanPrompt(ev.Text) &&
			run.IsBackground && run.BackgroundKind == "" && !contract.HasHumanPrompt(run.Prompt) &&
			run.CreatedUnix > 0 && now.UnixNano()-run.CreatedUnix > int64(15*time.Second) {
			s.autoFinalizeSessionRun(ctx, p, owner, run)
		} else if ev.Kind == "user_prompt" && ev.IsBackground && !run.IsBackground &&
			strings.TrimSpace(run.Prompt) != "" {
			s.autoFinalizeSessionRun(ctx, p, owner, run)
			if ev.PreviousRunID == "" {
				ev.PreviousRunID = run.ID
			}
		} else {
			return run, false, nil
		}
	} else if !errors.Is(err, tenant.ErrNotFound) {
		return tenant.RunMeta{}, false, err
	}
createNew:
	if isEmptySessionTraceEvent(ev) {
		return tenant.RunMeta{}, false, errSkipEmptySession
	}
	if !batchHasStarter && isTrailingPostTurnTraceEvent(ev) {
		if prev, perr := s.accounts.LatestAnySessionRun(ctx, p.OrgID, owner, ev.SessionID); perr == nil && prev.Finalized {
			if ev.Kind != "session" {
				prevEndUnix := prev.CreatedUnix
				if teEnd := s.accounts.LatestRunTraceEndUnix(ctx, p.OrgID, prev.ID); teEnd > prevEndUnix {
					prevEndUnix = teEnd
				}
				if prevEndUnix > 0 && now.UnixNano()-prevEndUnix <= int64(30*time.Second) {
					return prev, false, nil
				}
			}
			return tenant.RunMeta{}, false, errSkipEmptySession
		}
	}
	run, err := s.createTraceRun(ctx, p, owner, ev, redactPII)
	if err != nil {
		return tenant.RunMeta{}, false, err
	}
	return run, true, nil
}

func (s *Server) autoFinalizeSessionRun(ctx context.Context, p tenant.Principal, owner string, run tenant.RunMeta) {
	if p.Email == "" && owner != "" {
		p.Email = owner
	}
	now := time.Now().UTC()
	man, _ := s.manifest(ctx, run.ID)
	cmds, _ := s.accounts.ListCommands(ctx, p.OrgID, run.ID)
	traces, _ := s.accounts.ListTraceEvents(ctx, p.OrgID, run.ID)
	outcome, status, reason := inferAutoFinalizeOutcome(run, man, traces, "USER_CANCELED", "Stopped by user")
	finReq := contract.FinalizeRequest{
		Outcome: outcome,
		Status:  status,
		Reason:  reason,
		Killed:  run.Killed || man.Killed,
	}
	if lastAct := lastRunActivityTime(run, man, cmds, traces, now); !lastAct.IsZero() && now.Sub(lastAct) > time.Minute {
		finReq.FinalizedAt = lastAct.UTC().Format(time.RFC3339Nano)
	}
	_, _ = s.finalizeRunWithMeta(ctx, p, run.ID, finReq)
}

func (s *Server) createTraceRun(ctx context.Context, p tenant.Principal, owner string, ev otelmap.Event, redactPII bool) (tenant.RunMeta, error) {
	if err := s.withinPlan(ctx, p.OrgID); err != nil {
		return tenant.RunMeta{}, err
	}
	id, err := contract.NewRunID()
	if err != nil {
		return tenant.RunMeta{}, err
	}
	now := time.Now().UTC()
	created := now.Format(time.RFC3339Nano)
	pr, redP, truncP := contract.PreparePromptPII(ev.Text, redactPII)
	name := contract.PromptTitle(pr)
	if ev.Kind != "user_prompt" && !(ev.IsBackground && ev.Kind == "subagent") {
		if ev.IsBackground && ev.ToolName != "" {
			name = contract.PromptTitle(ev.ToolName)
		} else {
			name = ""
		}
	}
	run := contract.Run{
		RunID: id, RunName: name, Hostname: ev.Hostname, ScreenW: 0, ScreenH: 0, Scale: 1,
		CreatedAt: created, Source: "otel", OrgID: p.OrgID,
	}
	if err := s.store.CreateRun(ctx, run); err != nil {
		return tenant.RunMeta{}, err
	}
	vis := s.defaultVisibility(ctx, p.OrgID)
	meta := tenant.RunMeta{
		ID: id, OwnerEmail: owner, Name: name, Hostname: ev.Hostname, Source: "otel", Visibility: vis,
		ScreenW: 0, ScreenH: 0, CreatedAt: created, SessionID: ev.SessionID,
		PreviousRunID: ev.PreviousRunID, IsBackground: ev.IsBackground, BackgroundKind: ev.BackgroundKind,
		Prompt: pr, PromptRedacted: ev.Redacted || redP, PromptTruncated: ev.Truncated || truncP,
		ConversationID: ev.ConversationID, SessionTitle: ev.SessionTitle,
		AgentName: ev.AgentName, AgentRole: ev.AgentRole, Killed: ev.Killed,
		GitRepo: ev.GitRepo, GitBranch: ev.GitBranch, Workspace: ev.Workspace,
	}
	if ev.Kind != "user_prompt" && !(ev.IsBackground && ev.Kind == "subagent") {
		meta.Prompt = ""
		meta.PromptRedacted = false
		meta.PromptTruncated = false
	}
	if err := s.accounts.InsertRun(ctx, p, meta); err != nil {
		// If the explicit previous_run_id could not be linked (e.g. parent deleted), still record the run cleanly.
		if errors.Is(err, tenant.ErrLink) && meta.PreviousRunID != "" {
			meta.PreviousRunID = ""
			err = s.accounts.InsertRun(ctx, p, meta)
		}
		if err != nil {
			return tenant.RunMeta{}, err
		}
	}
	s.attachShare(ctx, p, id, owner, s.runDefaultVisibility(ctx, p, id))
	if s.mpEngine != nil && strings.TrimSpace(ev.SessionID) != "" {
		s.mpEngine.NotifySessionActivity(ctx, p.OrgID, ev.SessionID, id, false)
	}
	return s.accounts.GetRun(ctx, p, id)
}

func unmarshalOTLP(body []byte, asJSON bool, msg proto.Message) error {
	if asJSON {
		body = otelmap.NormalizeOTLPJSON(body)
		return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, msg)
	}
	return proto.Unmarshal(body, msg)
}

func otelJSON(r *http.Request) bool {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	return strings.Contains(ct, "json")
}

func readOTLP(r *http.Request) ([]byte, bool, error) {
	var reader io.Reader = http.MaxBytesReader(nil, r.Body, otelMaxBody+1)
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return nil, false, err
		}
		defer gz.Close()
		reader = gz
	}
	body, err := io.ReadAll(io.LimitReader(reader, otelMaxBody+1))
	if err != nil {
		var max *http.MaxBytesError
		if errors.As(err, &max) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if len(body) > otelMaxBody {
		return nil, true, nil
	}
	return body, false, nil
}

func (s *Server) writeOTLP(w http.ResponseWriter, r *http.Request, traces bool, rejected int64, msg string) {
	var resp proto.Message
	if traces {
		out := &colltrace.ExportTraceServiceResponse{}
		if rejected > 0 {
			out.PartialSuccess = &colltrace.ExportTracePartialSuccess{RejectedSpans: rejected, ErrorMessage: msg}
		}
		resp = out
	} else {
		out := &colllog.ExportLogsServiceResponse{}
		if rejected > 0 {
			out.PartialSuccess = &colllog.ExportLogsPartialSuccess{RejectedLogRecords: rejected, ErrorMessage: msg}
		}
		resp = out
	}
	if otelJSON(r) {
		raw, err := protojson.MarshalOptions{EmitUnpopulated: false}.Marshal(resp)
		if err != nil {
			s.fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusOf(rejected, msg))
		_, _ = w.Write(raw)
		return
	}
	raw, err := proto.Marshal(resp)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(statusOf(rejected, msg))
	_, _ = w.Write(raw)
}

func statusOf(rejected int64, msg string) int {
	if rejected > 0 && (strings.Contains(msg, "rate limit") || msg == "plan limit exceeded") {
		return http.StatusTooManyRequests
	}
	return http.StatusOK
}
