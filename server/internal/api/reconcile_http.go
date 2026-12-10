package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	reconcileMaxBody     = 4 << 20
	reconcileMaxSessions = 100
	reconcileMaxRuns     = 100
	reconcileMaxSteps    = 500
	// Minimum age before an unmatched open run in an idle session is auto-finalized,
	// avoiding races with a brand-new turn whose hook fired milliseconds ago.
	reconcileIdleMinRunAge = 5 * time.Second
	// Grok Bot turns are matched to an existing OTel run only when the prompt
	// and the run start are this close. A later identical prompt stays its own turn.
	grokPromptMatchWindow = 15 * time.Minute
)

func (s *Server) getOpenReconcileRuns(w http.ResponseWriter, r *http.Request) {
	if !s.require(w, r, tenant.ScopeWrite) {
		return
	}
	caller := s.caller(r)
	if caller.UploadRun != "" {
		writeErr(w, http.StatusForbidden, "upload token is limited to its run")
		return
	}
	ownerEmail := s.reconcileOwnerEmail(r.Context(), caller)
	if ownerEmail == "" {
		writeJSON(w, http.StatusOK, contract.OpenReconcileRunsResponse{Runs: []contract.OpenReconcileRun{}})
		return
	}
	hostname := contract.CleanHostname(r.URL.Query().Get("hostname"))
	openRuns, err := s.accounts.OpenRunsForOwner(r.Context(), caller, ownerEmail, hostname, 150)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]contract.OpenReconcileRun, 0, len(openRuns))
	for _, run := range openRuns {
		out = append(out, contract.OpenReconcileRun{
			RunID:          run.ID,
			SessionID:      run.SessionID,
			ConversationID: run.ConversationID,
			Harness:        run.Harness,
			Hostname:       run.Hostname,
			CreatedAt:      run.CreatedAt,
			IsBackground:   run.IsBackground,
		})
	}
	writeJSON(w, http.StatusOK, contract.OpenReconcileRunsResponse{Runs: out})
}

func (s *Server) postReconcile(w http.ResponseWriter, r *http.Request) {
	if !s.require(w, r, tenant.ScopeWrite) {
		return
	}
	caller := s.caller(r)
	if caller.UploadRun != "" {
		writeErr(w, http.StatusForbidden, "upload token is limited to its run")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, reconcileMaxBody+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if len(raw) > reconcileMaxBody {
		writeErr(w, http.StatusRequestEntityTooLarge, "reconcile payload exceeds 4 MiB")
		return
	}
	var req contract.ReconcileRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(req.Sessions) > reconcileMaxSessions {
		req.Sessions = req.Sessions[:reconcileMaxSessions]
	}

	ownerEmail := s.reconcileOwnerEmail(r.Context(), caller)
	if ownerEmail == "" {
		writeJSON(w, http.StatusOK, contract.ReconcileResponse{OK: true})
		return
	}
	pOwner := caller
	if pOwner.Email == "" {
		pOwner.Email = ownerEmail
	}

	now := time.Now().UTC()
	defaultHost := contract.CleanHostname(req.Hostname)
	redactPII := s.redactPII(r.Context(), caller.OrgID)
	resp := contract.ReconcileResponse{OK: true}

	for _, sess := range req.Sessions {
		if r.Context().Err() != nil {
			break
		}
		s.reconcileOneSession(r.Context(), pOwner, ownerEmail, defaultHost, redactPII, sess, now, &resp)
	}

	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) reconcileOwnerEmail(ctx context.Context, caller tenant.Principal) string {
	owner := strings.ToLower(strings.TrimSpace(caller.Email))
	if owner == "" && caller.OrgID != "" {
		if org, err := s.accounts.Org(ctx, caller.OrgID); err == nil {
			owner = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	return owner
}

func sanitizeReconcileSessionID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if b.Len() >= 128 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == ':' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (s *Server) reconcileOneSession(ctx context.Context, p tenant.Principal, owner, defaultHost string, redactPII bool, sess contract.ReconcileSession, now time.Time, resp *contract.ReconcileResponse) {
	sessionID := sanitizeReconcileSessionID(sess.SessionID)
	convID := contract.CleanMetaText(sess.ConversationID, 128)
	if convID == "unknown" {
		convID = ""
	}
	if sessionID == "" && convID == "" {
		return
	}
	if sessionID == "" {
		harnessPrefix := strings.ToLower(strings.TrimSpace(sess.Harness))
		if harnessPrefix == "" {
			harnessPrefix = "agent"
		}
		sessionID = sanitizeReconcileSessionID(harnessPrefix + "-agent-" + convID)
	}
	host := contract.CleanHostname(sess.Hostname)
	if host == "" {
		host = defaultHost
	}
	harness := contract.CleanMetaText(strings.ToLower(strings.TrimSpace(sess.Harness)), 40)

	runsIn := sess.Runs
	if len(runsIn) > reconcileMaxRuns {
		runsIn = runsIn[len(runsIn)-reconcileMaxRuns:]
	}

	existingRuns, err := s.accounts.RunsForSessionOrConv(ctx, p.OrgID, owner, sessionID, convID)
	if err != nil {
		return
	}

	var parentRunID string
	parentSessID := sanitizeReconcileSessionID(sess.ParentSessionID)
	parentConvID := contract.CleanMetaText(sess.ParentConversationID, 128)
	if parentSessID != "" || parentConvID != "" {
		var refUnix int64
		if len(runsIn) > 0 {
			if t, ok := contract.ParseStepTime(runsIn[0].CreatedAt); ok {
				refUnix = t.UnixNano()
			}
		}
		if refUnix == 0 && len(existingRuns) > 0 {
			refUnix = existingRuns[0].CreatedUnix
		}
		if par, perr := s.accounts.LatestForegroundParentRun(ctx, p.OrgID, owner, parentSessID, parentConvID, refUnix); perr == nil {
			parentRunID = par.ID
		}
	}

	type preppedRun struct {
		in              contract.ReconcileRun
		prompt          string
		promptRedacted  bool
		promptTruncated bool
		createdTime     time.Time
		isBg            bool
		bgKind          string
		matchedIdx      int
		resolvedRun     tenant.RunMeta
		hasRun          bool
	}
	prepped := make([]preppedRun, len(runsIn))
	for i, rr := range runsIn {
		pr, red, trunc := contract.PreparePromptPII(rr.Prompt, redactPII)
		if pr == "" {
			for _, st := range rr.Steps {
				if st.Kind == "user_prompt" && strings.TrimSpace(st.Text) != "" {
					pr, red, trunc = contract.PreparePromptPII(st.Text, redactPII)
					break
				}
			}
		}
		ct, ok := contract.ParseStepTime(rr.CreatedAt)
		if !ok {
			for _, st := range rr.Steps {
				if t, sok := contract.ParseStepTime(st.Ts); sok {
					ct = t
					ok = true
					break
				}
			}
		}
		if !ok {
			ct = now
		}
		isBg := rr.IsBackground || sess.IsBackground || !contract.HasHumanPrompt(pr)
		bgKind := strings.ToLower(strings.TrimSpace(rr.BackgroundKind))
		if bgKind == "" {
			bgKind = strings.ToLower(strings.TrimSpace(sess.BackgroundKind))
		}
		prepped[i] = preppedRun{
			in:              rr,
			prompt:          pr,
			promptRedacted:  red,
			promptTruncated: trunc,
			createdTime:     ct.UTC(),
			isBg:            isBg,
			bgKind:          bgKind,
			matchedIdx:      -1,
		}
	}

	usedExisting := make([]bool, len(existingRuns))

	// Pass A: Exact RunID or CorrelationID match.
	for i := range prepped {
		rid := strings.TrimSpace(prepped[i].in.RunID)
		corr := strings.TrimSpace(prepped[i].in.CorrelationID)
		if rid == "" && corr == "" {
			continue
		}
		for j, er := range existingRuns {
			if usedExisting[j] {
				continue
			}
			if (rid != "" && er.ID == rid) || (corr != "" && er.CorrelationID != "" && er.CorrelationID == corr) {
				usedExisting[j] = true
				prepped[i].matchedIdx = j
				prepped[i].resolvedRun = er
				prepped[i].hasRun = true
				break
			}
		}
	}

	// Pass B: Chronological prompt match.
	for i := range prepped {
		if prepped[i].hasRun || prepped[i].prompt == "" {
			continue
		}
		bestJ := -1
		bestDelta := time.Duration(math.MaxInt64)
		for j, er := range existingRuns {
			if usedExisting[j] {
				continue
			}
			userMovedBg := er.IsBackground && strings.EqualFold(er.BackgroundKind, "background") && !prepped[i].isBg
			grokRepairBg := harness == "grokbot" && !er.IsBackground && prepped[i].isBg
			if len(existingRuns) > 1 && !sess.IsBackground && er.IsBackground != prepped[i].isBg && !userMovedBg && !grokRepairBg {
				continue
			}
			if tenant.SameUserPromptText(er.Prompt, prepped[i].prompt) ||
				tenant.PrefersPromptText(prepped[i].prompt, er.Prompt) ||
				tenant.PrefersPromptText(er.Prompt, prepped[i].prompt) {
				delta := absDuration(time.Unix(0, er.CreatedUnix).Sub(prepped[i].createdTime))
				if harness == "grokbot" && delta > grokPromptMatchWindow {
					continue
				}
				if bestJ == -1 || delta < bestDelta {
					bestJ = j
					bestDelta = delta
				}
				// Prefer the earliest chronological match when timestamps are close or ordered.
				if delta <= 10*time.Minute {
					break
				}
			}
		}
		if bestJ >= 0 {
			usedExisting[bestJ] = true
			prepped[i].matchedIdx = bestJ
			prepped[i].resolvedRun = existingRuns[bestJ]
			prepped[i].hasRun = true
		}
	}

	// Pass C: Match runs started with an empty prompt (or single-run subagent session).
	for i := range prepped {
		if prepped[i].hasRun {
			continue
		}
		for j, er := range existingRuns {
			if usedExisting[j] {
				continue
			}
			emptyPrompt := strings.TrimSpace(er.Prompt) == ""
			singleWildcard := len(prepped) == 1 && len(existingRuns) == 1
			// A Grok Bot run whose prompt is an agent reply must not be reused as
			// the user turn just because it is the only row in the session.
			if harness == "grokbot" {
				singleWildcard = false
			}
			if !emptyPrompt && !singleWildcard {
				continue
			}
			delta := absDuration(time.Unix(0, er.CreatedUnix).Sub(prepped[i].createdTime))
			promptlessAutoBg := emptyPrompt && er.IsBackground && er.BackgroundKind == "" && !prepped[i].isBg && delta <= 2*time.Minute
			userMovedBg := er.IsBackground && strings.EqualFold(er.BackgroundKind, "background") && !prepped[i].isBg
			if len(existingRuns) > 1 && !sess.IsBackground && er.IsBackground != prepped[i].isBg && !promptlessAutoBg && !userMovedBg {
				continue
			}
			if harness == "grokbot" && delta > grokPromptMatchWindow {
				continue
			}
			if promptlessAutoBg || len(existingRuns) == 1 || delta <= 30*time.Minute {
				usedExisting[j] = true
				prepped[i].matchedIdx = j
				prepped[i].resolvedRun = er
				prepped[i].hasRun = true
				break
			}
		}
	}

	// Pass D: Create missing runs when requested (e.g. Grok Bot, Cloud Agents, or missed hooks).
	for i := range prepped {
		if prepped[i].hasRun {
			continue
		}
		if !prepped[i].in.CreateIfMissing && !sess.CreateMissingRuns {
			continue
		}
		createdRun, ok := s.createReconciledRun(ctx, p, owner, sessionID, convID, host, parentRunID, redactPII, sess, prepped[i].in, prepped[i].prompt, prepped[i].promptRedacted, prepped[i].promptTruncated, prepped[i].createdTime, prepped[i].isBg, prepped[i].bgKind, i == len(prepped)-1)
		if ok {
			prepped[i].resolvedRun = createdRun
			prepped[i].hasRun = true
			resp.RunsCreated++
		}
	}

	// Propagate session-level metadata across all runs in the session.
	changedIDs, _ := s.accounts.UpdateSessionRunsMeta(ctx, p, owner, sessionID, convID, tenant.RunSessionMetaUpdate{
		ConversationID: convID,
		SessionTitle:   sess.SessionTitle,
		AgentName:      sess.AgentName,
		AgentRole:      sess.AgentRole,
		Killed:         sess.Killed && len(prepped) <= 1,
		GitRepo:        sess.GitRepo,
		GitBranch:      sess.GitBranch,
		Workspace:      sess.Workspace,
	}, host)
	if host != "" && strings.TrimSpace(sess.Harness) != "" {
		_ = s.accounts.RecordUserHostHarness(ctx, p.OrgID, owner, host, sess.Harness, sess.Workspace, "")
	}
	if len(changedIDs) > 0 {
		resp.SessionsUpdated++
		for _, cid := range changedIDs {
			s.invalidateRunCache(cid)
			s.notifyLive(p.OrgID, "run_updated", cid)
		}
	}

	// Reconcile each matched/created run's prompt, parent link, steps, and finalization state.
	for i := range prepped {
		if !prepped[i].hasRun {
			continue
		}
		cur := prepped[i].resolvedRun
		runChanged := false

		desiredPrev := strings.TrimSpace(prepped[i].in.PreviousRunID)
		if desiredPrev == "" && prepped[i].isBg && parentRunID != "" {
			desiredPrev = parentRunID
		}
		if !contract.ValidRunID(desiredPrev) {
			desiredPrev = ""
		}

		if prepped[i].prompt != "" && (cur.Prompt == "" || tenant.PrefersPromptText(prepped[i].prompt, cur.Prompt)) {
			if updated, perr := s.accounts.SetStepPrompt(ctx, p, tenant.PromptUpdate{
				RunID:          cur.ID,
				Prompt:         prepped[i].prompt,
				Redacted:       prepped[i].promptRedacted,
				Truncated:      prepped[i].promptTruncated,
				SessionID:      sessionID,
				PreviousRunID:  desiredPrev,
				SetPrevious:    cur.PreviousRunID == "" && desiredPrev != "",
				IsBackground:   prepped[i].isBg,
				SetBackground:  prepped[i].isBg,
				BackgroundKind: prepped[i].bgKind,
				Hostname:       host,
				ConversationID: convID,
				SessionTitle:   sess.SessionTitle,
				AgentName:      sess.AgentName,
				AgentRole:      sess.AgentRole,
				Killed:         prepped[i].in.Killed,
				GitRepo:        sess.GitRepo,
				GitBranch:      sess.GitBranch,
				Workspace:      sess.Workspace,
			}); perr == nil {
				if cur.PreviousRunID == "" && updated.PreviousRunID != "" {
					s.invalidateRunCache(updated.PreviousRunID)
				}
				cur = updated
				runChanged = true
			}
		} else if (prepped[i].isBg && !cur.IsBackground) || (desiredPrev != "" && cur.PreviousRunID == "") {
			if updated, berr := s.accounts.SetRunBackground(ctx, p, cur.ID, prepped[i].isBg, prepped[i].bgKind, desiredPrev); berr == nil {
				if cur.PreviousRunID == "" && updated.PreviousRunID != "" {
					s.invalidateRunCache(updated.PreviousRunID)
				}
				cur = updated
				runChanged = true
			}
		}

		if cur.Hostname == "" && host != "" {
			s.backfillRunHostname(ctx, p, cur.ID, host)
			cur.Hostname = host
			runChanged = true
		}
		if s.live != nil {
			if norm := normalizeThinkingLevel(prepped[i].in.ThinkingLevel); norm != "" && s.live.getThinkingLevel(cur.ID) != norm {
				s.live.setThinkingLevel(cur.ID, norm)
				s.notifyLive(p.OrgID, "run_updated", cur.ID)
			}
		}

		insCount, enrCount := s.reconcileRunSteps(ctx, p, cur, harness, host, prepped[i].in.Model, redactPII, prepped[i].in.Steps, prepped[i].createdTime)
		resp.StepsInserted += insCount
		resp.StepsEnriched += enrCount
		if insCount > 0 || enrCount > 0 {
			runChanged = true
		}

		var liveActUnix int64
		if prepped[i].in.LastActivityAt != "" {
			if actT, ok := contract.ParseStepTime(prepped[i].in.LastActivityAt); ok {
				if actT.After(now) {
					actT = now
				}
				liveActUnix = actT.UTC().UnixNano()
			}
		}

		effectiveKilled := prepped[i].in.Killed || (sess.Killed && i == len(prepped)-1)
		if !cur.Finalized && prepped[i].in.Finalized {
			if s.finalizeReconciledRun(ctx, p, cur, prepped[i].in, effectiveKilled, sess, now) {
				resp.RunsFinalized++
				runChanged = false // finalizeRunWithMeta already invalidates cache & notifies live
			}
		} else if cur.Finalized && effectiveKilled && !cur.Killed {
			if s.stampKilledOnFinalizedRun(ctx, p, cur.ID) {
				runChanged = true
			}
		} else if cur.Finalized && !cur.Killed && !effectiveKilled && !isManualCompletedOutcome(cur.Outcome, cur.OutcomeDetail) && !prepped[i].in.Finalized && !sess.Idle && i == len(prepped)-1 && len(prepped[i].in.Steps) > 0 {
			lastAct := cur.LastActivityUnix
			if liveActUnix > lastAct {
				lastAct = liveActUnix
			}
			withinTimeout := insCount > 0 || s.staleRunTimeout <= 0 || lastAct <= 0 || now.UnixNano()-lastAct < int64(s.staleRunTimeout)
			if withinTimeout && s.reopenFinalizedRun(ctx, p, cur.ID) {
				cur.Finalized = false
				cur.FinalizedAt = ""
				cur.Outcome = ""
				cur.OutcomeDetail = ""
				resp.RunsUpdated++
				runChanged = false // reopenFinalizedRun already evicts cache & notifies live
			}
		} else if !cur.Finalized && !prepped[i].in.Finalized && !sess.Idle && i == len(prepped)-1 && liveActUnix > cur.LastActivityUnix {
			s.accounts.TouchRunLastActivity(ctx, p.OrgID, cur.ID, liveActUnix)
			cur.LastActivityUnix = liveActUnix
		}

		if runChanged {
			resp.RunsUpdated++
			s.invalidateRunCache(cur.ID)
			s.notifyLive(p.OrgID, "run_updated", cur.ID)
		}
	}

	var grokSlots []grokReconcilePrep
	if harness == "grokbot" {
		grokSlots = make([]grokReconcilePrep, len(prepped))
		for i := range prepped {
			grokSlots[i] = grokReconcilePrep{
				HasRun:  prepped[i].hasRun,
				Prompt:  prepped[i].prompt,
				Created: prepped[i].createdTime,
				Run:     prepped[i].resolvedRun,
				Steps:   prepped[i].in.Steps,
			}
		}
	}
	retired := s.retireMisfiledGrokRuns(ctx, p, owner, harness, redactPII, existingRuns, grokSlots)

	// Backfill background/parent link on any unmatched runs belonging to a background child session
	// (for example when transcript.jsonl was cleared or older than reconcileMaxRuns).
	if sess.IsBackground {
		fallbackKind := strings.ToLower(strings.TrimSpace(sess.BackgroundKind))
		if fallbackKind == "" {
			fallbackKind = "subagent"
		}
		for j, er := range existingRuns {
			if usedExisting[j] || retired[er.ID] {
				continue
			}
			if !er.IsBackground || (parentRunID != "" && er.PreviousRunID == "") {
				if updated, berr := s.accounts.SetRunBackground(ctx, p, er.ID, true, fallbackKind, parentRunID); berr == nil {
					existingRuns[j] = updated
					resp.RunsUpdated++
					s.invalidateRunCache(er.ID)
					if updated.PreviousRunID != "" {
						s.invalidateRunCache(updated.PreviousRunID)
					}
					s.notifyLive(p.OrgID, "run_updated", er.ID)
				}
			}
		}
	}

	// If the local DB/transcript reports the entire session is currently idle, auto-finalize
	// any leftover unmatched unfinalized runs in this session (older than reconcileIdleMinRunAge).
	if sess.Idle {
		for j, er := range existingRuns {
			if usedExisting[j] || er.Finalized || retired[er.ID] {
				continue
			}
			if er.CreatedUnix > 0 && now.UnixNano()-er.CreatedUnix < int64(reconcileIdleMinRunAge) {
				continue
			}
			finIn := contract.ReconcileRun{
				Finalized:   true,
				FinalizedAt: sess.IdleAt,
				Killed:      er.Killed || sess.Killed,
			}
			if s.finalizeReconciledRun(ctx, p, er, finIn, finIn.Killed, sess, now) {
				resp.RunsFinalized++
			}
		}
	}
}

func (s *Server) createReconciledRun(
	ctx context.Context,
	p tenant.Principal,
	owner, sessionID, convID, host, parentRunID string,
	redactPII bool,
	sess contract.ReconcileSession,
	in contract.ReconcileRun,
	prompt string,
	promptRedacted, promptTruncated bool,
	createdTime time.Time,
	isBg bool,
	bgKind string,
	isLatest bool,
) (tenant.RunMeta, bool) {
	if err := s.withinPlan(ctx, p.OrgID); err != nil {
		if errors.Is(err, errPlanLimited) {
			s.recordQuotaBlock(p.OrgID, contract.PromptTitle(prompt))
		}
		return tenant.RunMeta{}, false
	}
	id, err := contract.NewRunID()
	if err != nil {
		return tenant.RunMeta{}, false
	}
	createdAt := createdTime.UTC().Format(time.RFC3339Nano)
	name := contract.PromptTitle(prompt)
	if name == "" && sess.SessionTitle != "" {
		name = contract.PromptTitle(contract.CleanSessionTitlePII(sess.SessionTitle, redactPII))
	}
	runObj := contract.Run{
		RunID:     id,
		RunName:   name,
		Hostname:  host,
		ScreenW:   0,
		ScreenH:   0,
		Scale:     1,
		CreatedAt: createdAt,
		Source:    "otel",
		OrgID:     p.OrgID,
	}
	if err := s.store.CreateRun(ctx, runObj); err != nil {
		return tenant.RunMeta{}, false
	}
	prevID := strings.TrimSpace(in.PreviousRunID)
	if prevID == "" && isBg && parentRunID != "" {
		prevID = parentRunID
	}
	if !contract.ValidRunID(prevID) {
		prevID = ""
	}
	vis := s.defaultVisibility(ctx, p.OrgID)
	meta := tenant.RunMeta{
		ID:              id,
		OwnerEmail:      owner,
		Name:            name,
		Hostname:        host,
		Source:          "otel",
		Visibility:      vis,
		CreatedAt:       createdAt,
		CorrelationID:   strings.TrimSpace(in.CorrelationID),
		Prompt:          prompt,
		PromptRedacted:  promptRedacted,
		PromptTruncated: promptTruncated,
		SessionID:       sessionID,
		PreviousRunID:   prevID,
		IsBackground:    isBg,
		BackgroundKind:  bgKind,
		ConversationID:  convID,
		SessionTitle:    sess.SessionTitle,
		AgentName:       sess.AgentName,
		AgentRole:       sess.AgentRole,
		Killed:          in.Killed || (sess.Killed && isLatest),
		GitRepo:         sess.GitRepo,
		GitBranch:       sess.GitBranch,
		Workspace:       sess.Workspace,
	}
	if err := s.accounts.InsertRun(ctx, p, meta); err != nil {
		if errors.Is(err, tenant.ErrLink) && meta.PreviousRunID != "" {
			meta.PreviousRunID = ""
			err = s.accounts.InsertRun(ctx, p, meta)
		}
		if err != nil {
			return tenant.RunMeta{}, false
		}
	}
	s.attachShare(ctx, p, id, owner, s.runDefaultVisibility(ctx, p, id))
	s.notifyLive(p.OrgID, "run_started", id)
	saved, err := s.accounts.GetRun(ctx, p, id)
	if err != nil {
		return meta, true
	}
	return saved, true
}

func (s *Server) finalizeReconciledRun(ctx context.Context, p tenant.Principal, run tenant.RunMeta, in contract.ReconcileRun, killed bool, sess contract.ReconcileSession, now time.Time) bool {
	man, err := s.manifest(ctx, run.ID)
	if err != nil {
		return false
	}
	if man.Finalized {
		_ = s.accounts.MarkFinal(ctx, p, run.ID)
		s.syncFinalizedManifest(ctx, p.OrgID, run.ID, man)
		if killed && !run.Killed {
			s.stampKilledOnFinalizedRun(ctx, p, run.ID)
		}
		return true
	}
	cmds, _ := s.accounts.ListCommands(ctx, p.OrgID, run.ID)
	traces, _ := s.accounts.ListTraceEvents(ctx, p.OrgID, run.ID)

	var finAt time.Time
	if t, ok := contract.ParseStepTime(in.FinalizedAt); ok {
		finAt = clampActivityTime(t, time.Time{}, now.Add(5*time.Minute))
	}
	if act := lastRunActivityTime(run, man, cmds, traces, now); !act.IsZero() && (finAt.IsZero() || act.After(finAt)) {
		finAt = act
	}
	if finAt.IsZero() {
		finAt = now
	}

	outcome := strings.TrimSpace(in.Outcome)
	status := strings.TrimSpace(in.Status)
	reason := strings.TrimSpace(in.Reason)
	if killed {
		outcome = contract.StepStatusStoppedByUser
		if status == "" {
			status = "KILLED"
		}
		if reason == "" {
			reason = "Killed"
		}
	} else if outcome == "" && status == "" && reason == "" {
		outcome, status, reason = s.inferReconcileFinalizeOutcome(run, man, traces, finAt, now)
	}

	_, ferr := s.finalizeRunWithMeta(ctx, p, run.ID, contract.FinalizeRequest{
		Outcome:        outcome,
		Status:         status,
		Reason:         reason,
		FinalizedAt:    finAt.UTC().Format(time.RFC3339Nano),
		ConversationID: sess.ConversationID,
		SessionTitle:   sess.SessionTitle,
		AgentName:      sess.AgentName,
		AgentRole:      sess.AgentRole,
		Killed:         killed || run.Killed || man.Killed,
		GitRepo:        sess.GitRepo,
		GitBranch:      sess.GitBranch,
		Workspace:      sess.Workspace,
	})
	return ferr == nil
}

func (s *Server) inferReconcileFinalizeOutcome(run tenant.RunMeta, man contract.Manifest, traces []tenant.TraceEvent, finAt, now time.Time) (outcome, status, reason string) {
	if run.Killed || man.Killed {
		return contract.StepStatusStoppedByUser, "KILLED", "Killed"
	}
	cTraces := make([]contract.TraceEvent, 0, len(traces))
	for _, te := range traces {
		cTraces = append(cTraces, contract.TraceEvent{
			Kind:   te.Kind,
			Status: te.Status,
			Text:   te.Text,
			Result: te.Result,
		})
	}
	if st, _, det := contract.ResolveStepStatus(true, "", "", cTraces); st == contract.StepStatusQuotaExceeded || st == contract.StepStatusError || st == contract.StepStatusStoppedByUser {
		return st, "", det
	}
	for i := len(traces) - 1; i >= 0; i-- {
		if traces[i].Kind == "session" {
			continue
		}
		if traces[i].Kind == "assistant_response" && strings.TrimSpace(traces[i].Text) != "" {
			return contract.StepStatusCompleted, "COMPLETED", ""
		}
		break
	}
	if len(man.Frames) > 0 && !hasHookEvent(traces) {
		return contract.StepStatusInactive, "INACTIVE_TIMEOUT", "Inactive timeout"
	}
	if s.staleRunTimeout > 0 && !finAt.IsZero() && now.Sub(finAt) >= s.staleRunTimeout {
		return contract.StepStatusInactive, "INACTIVE_TIMEOUT", "Inactive timeout"
	}
	return contract.StepStatusCompleted, "COMPLETED", ""
}

func (s *Server) stampKilledOnFinalizedRun(ctx context.Context, p tenant.Principal, runID string) bool {
	updated, err := s.accounts.MarkRunKilled(ctx, p, runID)
	if err != nil {
		return false
	}
	man, merr := s.manifest(ctx, runID)
	if merr == nil && !man.Killed {
		man.Killed = true
		if man.Outcome == "" || man.Outcome == contract.StepStatusCompleted {
			man.Outcome = contract.StepStatusStoppedByUser
			if man.OutcomeDetail == "" {
				man.OutcomeDetail = "Killed"
			}
		}
		if raw, jerr := json.Marshal(man); jerr == nil {
			_ = s.store.PutManifest(ctx, runID, raw)
			s.syncFinalizedManifest(ctx, p.OrgID, runID, man)
		}
		updated = true
	}
	return updated
}

func reconcileSpanID(stepKey, kind string, idx int) string {
	seed := strings.TrimSpace(stepKey)
	if seed == "" {
		seed = kind + "#" + strconvItoa(idx)
	}
	sum := sha256.Sum256([]byte("reconcile:" + seed))
	return hex.EncodeToString(sum[:8])
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// grokReconcilePrep is the slice of a Grok Bot turn the server has already
// matched or created, used to fold misfiled agent-message runs.
type grokReconcilePrep struct {
	HasRun  bool
	Prompt  string
	Created time.Time
	Run     tenant.RunMeta
	Steps   []contract.ReconcileStep
}

// retireMisfiledGrokRuns folds agent replies that an older reconcile stored as
// their own prompt runs back into the preceding user turn, then deletes the
// bogus run. A second reconcile finds nothing left to fold.
func (s *Server) retireMisfiledGrokRuns(ctx context.Context, p tenant.Principal, owner, harness string, redactPII bool, existing []tenant.RunMeta, prepped []grokReconcilePrep) map[string]bool {
	retired := map[string]bool{}
	if harness != "grokbot" {
		return retired
	}
	type slot struct {
		run     tenant.RunMeta
		created time.Time
		replies []string
	}
	var slots []slot
	kept := map[string]bool{}
	for i := range prepped {
		if !prepped[i].HasRun || strings.TrimSpace(prepped[i].Prompt) == "" {
			continue
		}
		sl := slot{run: prepped[i].Run, created: prepped[i].Created}
		kept[sl.run.ID] = true
		for _, st := range prepped[i].Steps {
			k := strings.ToLower(strings.TrimSpace(st.Kind))
			if k != "assistant_response" && k != "subagent" {
				continue
			}
			if text, _, _ := contract.PreparePromptPII(st.Text, redactPII); text != "" {
				sl.replies = append(sl.replies, text)
				if raw := strings.TrimSpace(st.Text); raw != "" && raw != text {
					sl.replies = append(sl.replies, raw)
				}
			}
		}
		// Keep every turn slot (even one with no replies yet) so its timestamp
		// still bounds the preceding turn's window.
		slots = append(slots, sl)
	}
	for _, er := range existing {
		if kept[er.ID] || strings.TrimSpace(er.Prompt) == "" {
			continue
		}
		// Never silently delete a run that already has captured frames or commands.
		if er.FrameCount > 0 || er.ScreenshotCount > 0 || er.CommandCount > 0 {
			continue
		}
		erTime := time.Unix(0, er.CreatedUnix).UTC()
		var host *slot
		for i := range slots {
			if er.CreatedUnix != 0 && erTime.Before(slots[i].created) {
				continue
			}
			if i+1 < len(slots) && !erTime.Before(slots[i+1].created) {
				continue
			}
			host = &slots[i]
			break
		}
		if host == nil || len(host.replies) == 0 {
			continue
		}
		match := false
		for _, reply := range host.replies {
			if tenant.SameUserPromptText(er.Prompt, reply) || normalizeCompareText(er.Prompt) == normalizeCompareText(reply) {
				match = true
				break
			}
		}
		if !match {
			continue
		}
		actor := strings.ToLower(strings.TrimSpace(owner))
		if actor == "" {
			actor = strings.ToLower(strings.TrimSpace(p.Email))
		}
		if err := s.accounts.RetireOwnedRun(ctx, p.OrgID, actor, p.KeyID, er.ID, host.run.ID); err != nil {
			continue
		}
		retired[er.ID] = true
		s.evictRunCache(er.ID)
		s.notifyLive(p.OrgID, "run_updated", host.run.ID)
	}
	return retired
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func normalizeCompareText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func sameOrTruncatedText(a, b string) bool {
	na := normalizeCompareText(a)
	nb := normalizeCompareText(b)
	if na == "" || nb == "" {
		return na == nb
	}
	if na == nb {
		return true
	}
	minLen := len(na)
	if len(nb) < minLen {
		minLen = len(nb)
	}
	if minLen >= 2048 && (strings.HasPrefix(na, nb) || strings.HasPrefix(nb, na)) {
		return true
	}
	return false
}

func canonicalReconcileToolName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "run_command", "bash", "shell", "run_terminal_cmd", "execute_command", "exec_command", "shell_command", "local_shell", "container.exec":
		return "shell"
	case "read_file", "read", "view_file", "readfile":
		return "read_file"
	case "write_file", "write", "write_to_file", "newfilecreated":
		return "write_file"
	case "edit_file", "edit", "str_replace", "replace_file_content", "multi_replace_file_content", "apply_patch", "editedexistingfile":
		return "edit_file"
	case "grep", "grep_search", "ripgrep", "searchfiles":
		return "grep"
	case "glob", "find_by_name", "file_search", "listfilestoplevel", "listfilesrecursive":
		return "glob"
	case "invoke_subagent", "task", "agent", "subagent", "spawn_agent":
		return "subagent"
	default:
		return n
	}
}

func sameReconcileToolName(a, b string) bool {
	ca := canonicalReconcileToolName(a)
	cb := canonicalReconcileToolName(b)
	if ca == "" || cb == "" {
		return ca == cb
	}
	return ca == cb
}

func normalizeJSONOrText(s string) string {
	t := normalizeCompareText(s)
	if t == "" {
		return ""
	}
	if (strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}")) || (strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]")) {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			if norm, err := json.Marshal(v); err == nil {
				return string(norm)
			}
		}
	}
	return t
}

func needsTraceEnrichment(te tenant.TraceEvent, runHasModel bool, model, status string, durationMS, inputTok, outputTok, cacheTok, totalTok int64) bool {
	// Only backfill model when the event is a reasoning/response block (not every tool_call)
	// or when the entire run has no model recorded yet.
	if (te.Kind == "thought" || te.Kind == "assistant_response" || !runHasModel) &&
		model != "" && (te.Model == "" || (len(model) > len(te.Model) && strings.HasPrefix(model, te.Model+"-"))) {
		return true
	}
	if status != "" && (te.Status == "" || strings.EqualFold(te.Status, "ok") || strings.EqualFold(te.Status, "status_code_ok")) &&
		(contract.IsTraceErrorStatus(status) || contract.IsWaitingForUserStatus(status)) {
		return true
	}
	if te.Kind == "thought" && durationMS > 0 && te.DurationMS == 0 {
		return true
	}
	if te.InputTokens == 0 && te.OutputTokens == 0 && te.CacheReadTokens == 0 && te.TotalTokens == 0 &&
		(inputTok > 0 || outputTok > 0 || cacheTok > 0 || totalTok > 0) {
		return true
	}
	return false
}

func (s *Server) reconcileRunSteps(
	ctx context.Context,
	p tenant.Principal,
	run tenant.RunMeta,
	harness, host, defaultModel string,
	redactPII bool,
	steps []contract.ReconcileStep,
	fallbackStart time.Time,
) (inserted int, enriched int) {
	if len(steps) == 0 {
		return 0, 0
	}
	if len(steps) > reconcileMaxSteps {
		steps = steps[:reconcileMaxSteps]
	}
	traces, _ := s.accounts.ListTraceEvents(ctx, p.OrgID, run.ID)
	cmds, _ := s.accounts.ListCommands(ctx, p.OrgID, run.ID)

	byEventID := make(map[string]int, len(traces))
	usedTrace := make([]bool, len(traces))
	var existingTotalTokens int64
	runHasModel := strings.TrimSpace(run.Model) != ""
	for i, te := range traces {
		byEventID[te.ID] = i
		if strings.TrimSpace(te.Model) != "" {
			runHasModel = true
		}
		existingTotalTokens += contract.ResolveTotalTokens(te.InputTokens, te.CacheReadTokens, te.OutputTokens, te.TotalTokens)
	}
	usedCmd := make([]bool, len(cmds))

	var toInsert []tenant.TraceEvent
	var toEnrich []tenant.TraceEnrichment

	for idx, st := range steps {
		kind := strings.ToLower(strings.TrimSpace(st.Kind))
		switch kind {
		case "user_prompt", "thought", "tool_call", "tool_result", "assistant_response", "subagent", "command":
		default:
			continue
		}

		stepTime, ok := contract.ParseStepTime(st.Ts)
		if !ok {
			stepTime = fallbackStart.Add(time.Duration(idx) * time.Millisecond)
		}
		tsStr := stepTime.UTC().Format(time.RFC3339Nano)
		tsUnix := stepTime.UTC().UnixNano()

		model := contract.CleanMetaText(st.Model, 120)
		if model == "" {
			model = contract.CleanMetaText(defaultModel, 120)
		}
		status := contract.CleanMetaText(st.Status, 80)

		if kind == "command" {
			cmdText, red := contract.RedactCommandPII(strings.TrimSpace(st.Text), redactPII)
			cmdText, trunc := contract.CapCommand(cmdText)
			if cmdText == "" {
				continue
			}
			dupCmd := false
			for ci, ec := range cmds {
				if !usedCmd[ci] && normalizeCompareText(ec.Command) == normalizeCompareText(cmdText) {
					usedCmd[ci] = true
					dupCmd = true
					break
				}
			}
			if !dupCmd {
				for ti, te := range traces {
					if !usedTrace[ti] && te.Kind == "tool_call" && canonicalReconcileToolName(te.ToolName) == "shell" && strings.Contains(te.Args, cmdText) {
						usedTrace[ti] = true
						dupCmd = true
						break
					}
				}
			}
			if dupCmd {
				continue
			}
			var durPtr *int
			if st.DurationMS > 0 {
				d := int(st.DurationMS)
				durPtr = &d
			}
			if _, cerr := s.accounts.RecordCommand(ctx, p, tenant.CommandInput{
				RunID:      run.ID,
				Command:    cmdText,
				Truncated:  trunc,
				Redacted:   red,
				Cwd:        contract.CleanMetaText(st.Cwd, 300),
				Shell:      contract.CleanMetaText(st.Shell, 80),
				Hostname:   host,
				ExitCode:   st.ExitCode,
				StartedAt:  tsStr,
				DurationMS: durPtr,
			}); cerr == nil {
				inserted++
			}
			continue
		}

		rawStepText := st.Text
		if kind == "user_prompt" {
			rawStepText = contract.CleanUserPrompt(rawStepText)
		}
		text, redT, truncT := contract.RedactTracePII(rawStepText, redactPII)
		args, redA, truncA := contract.RedactTracePII(st.Args, redactPII)
		result, redR, truncR := contract.RedactTracePII(st.Result, redactPII)
		toolName := contract.CleanMetaText(st.ToolName, 120)

		if kind == "user_prompt" && strings.TrimSpace(text) == "" {
			continue
		}
		if kind == "thought" && strings.TrimSpace(text) == "" {
			continue
		}
		if kind == "assistant_response" && strings.TrimSpace(text) == "" {
			continue
		}
		if kind == "tool_call" && toolName == "" && strings.TrimSpace(args) == "" && strings.TrimSpace(text) == "" {
			continue
		}
		if kind == "tool_result" && toolName == "" && strings.TrimSpace(result) == "" && strings.TrimSpace(text) == "" {
			continue
		}

		spanID := reconcileSpanID(st.Key, kind, idx)
		evID := otelmap.EventID(run.ID, spanID, kind, tsStr)

		// 1. Exact deterministic EventID match.
		if ti, exists := byEventID[evID]; exists {
			usedTrace[ti] = true
			if kind == "user_prompt" && tenant.PrefersPromptText(text, traces[ti].Text) {
				if okUp, _ := s.accounts.UpgradeTracePromptText(ctx, p, run.ID, evID, text, redT, truncT); okUp {
					traces[ti].Text = text
					enriched++
				}
			}
			enrIn, enrOut, enrCache, enrTot := st.InputTokens, st.OutputTokens, st.CacheReadTokens, st.TotalTokens
			if existingTotalTokens > 0 && traces[ti].TotalTokens == 0 && traces[ti].InputTokens == 0 && traces[ti].OutputTokens == 0 {
				enrIn, enrOut, enrCache, enrTot = 0, 0, 0, 0
			}
			if needsTraceEnrichment(traces[ti], runHasModel, model, status, st.DurationMS, enrIn, enrOut, enrCache, enrTot) {
				toEnrich = append(toEnrich, tenant.TraceEnrichment{
					EventID:         evID,
					Model:           model,
					Status:          status,
					DurationMS:      st.DurationMS,
					InputTokens:     enrIn,
					OutputTokens:    enrOut,
					CacheReadTokens: enrCache,
					TotalTokens:     enrTot,
				})
				if model != "" {
					runHasModel = true
				}
			}
			continue
		}

		// 2. Semantic match against existing live hook events.
		matchedTI := -1
		for ti, te := range traces {
			if usedTrace[ti] || te.Kind != kind {
				continue
			}
			switch kind {
			case "user_prompt":
				if tenant.SameUserPromptText(te.Text, text) || tenant.PrefersPromptText(text, te.Text) || tenant.PrefersPromptText(te.Text, text) {
					matchedTI = ti
				}
			case "thought", "assistant_response":
				if sameOrTruncatedText(te.Text, text) {
					matchedTI = ti
				}
			case "tool_call":
				if sameReconcileToolName(te.ToolName, toolName) {
					na := normalizeJSONOrText(te.Args)
					nb := normalizeJSONOrText(args)
					if na == nb || sameOrTruncatedText(na, nb) || ((na == "" || nb == "") && absInt64(te.TsUnix-tsUnix) <= int64(30*time.Second)) {
						matchedTI = ti
					}
				}
			case "tool_result":
				if sameReconcileToolName(te.ToolName, toolName) || te.ToolName == "" || toolName == "" {
					ra := normalizeJSONOrText(te.Result)
					rb := normalizeJSONOrText(result)
					if ra == rb || sameOrTruncatedText(ra, rb) || ((ra == "" || rb == "") && absInt64(te.TsUnix-tsUnix) <= int64(30*time.Second)) {
						matchedTI = ti
					}
				}
			case "subagent":
				if sameOrTruncatedText(te.Text, text) || (toolName != "" && sameReconcileToolName(te.ToolName, toolName)) {
					matchedTI = ti
				}
			}
			if matchedTI >= 0 {
				break
			}
		}
		if matchedTI >= 0 {
			usedTrace[matchedTI] = true
			if kind == "user_prompt" && tenant.PrefersPromptText(text, traces[matchedTI].Text) {
				if okUp, _ := s.accounts.UpgradeTracePromptText(ctx, p, run.ID, traces[matchedTI].ID, text, redT, truncT); okUp {
					traces[matchedTI].Text = text
					enriched++
				}
			}
			enrIn, enrOut, enrCache, enrTot := st.InputTokens, st.OutputTokens, st.CacheReadTokens, st.TotalTokens
			// Avoid double-counting tokens if another hook event on the same run already recorded usage.
			if existingTotalTokens > 0 && traces[matchedTI].TotalTokens == 0 && traces[matchedTI].InputTokens == 0 && traces[matchedTI].OutputTokens == 0 {
				enrIn, enrOut, enrCache, enrTot = 0, 0, 0, 0
			}
			if needsTraceEnrichment(traces[matchedTI], runHasModel, model, status, st.DurationMS, enrIn, enrOut, enrCache, enrTot) {
				toEnrich = append(toEnrich, tenant.TraceEnrichment{
					EventID:         traces[matchedTI].ID,
					Model:           model,
					Status:          status,
					DurationMS:      st.DurationMS,
					InputTokens:     enrIn,
					OutputTokens:    enrOut,
					CacheReadTokens: enrCache,
					TotalTokens:     enrTot,
				})
				if model != "" {
					runHasModel = true
				}
			}
			continue
		}

		// Also avoid inserting a duplicate initial user_prompt when run.Prompt already holds it
		// and there are already trace events from live hooks that merely omitted a separate user_prompt span.
		if kind == "user_prompt" && idx == 0 && run.Prompt != "" && tenant.SameUserPromptText(run.Prompt, text) && len(traces) > 0 {
			continue
		}

		// Also avoid duplicating a shell tool_call if `23step` already recorded the exact shell command.
		if kind == "tool_call" && canonicalReconcileToolName(toolName) == "shell" && len(cmds) > 0 {
			dupShellCmd := false
			for ci, ec := range cmds {
				if !usedCmd[ci] && ec.Command != "" && strings.Contains(args, ec.Command) {
					usedCmd[ci] = true
					dupShellCmd = true
					break
				}
			}
			if dupShellCmd {
				continue
			}
		}

		inTok, outTok, cacheTok, totTok := st.InputTokens, st.OutputTokens, st.CacheReadTokens, st.TotalTokens
		if existingTotalTokens > 0 {
			// Live hooks already recorded token usage on sibling spans for this run; do not double-sum.
			inTok, outTok, cacheTok, totTok = 0, 0, 0, 0
		} else if inTok > 0 || outTok > 0 || cacheTok > 0 || totTok > 0 {
			totTok = contract.ResolveTotalTokens(inTok, cacheTok, outTok, totTok)
		}

		toInsert = append(toInsert, tenant.TraceEvent{
			ID:              evID,
			OrgID:           p.OrgID,
			RunID:           run.ID,
			Kind:            kind,
			Ts:              tsStr,
			TsUnix:          tsUnix,
			DurationMS:      st.DurationMS,
			ToolName:        toolName,
			Harness:         harness,
			Model:           model,
			Hostname:        host,
			Status:          status,
			Text:            text,
			Args:            args,
			Result:          result,
			InputTokens:     inTok,
			OutputTokens:    outTok,
			CacheReadTokens: cacheTok,
			TotalTokens:     totTok,
			Truncated:       truncT || truncA || truncR,
			Redacted:        redT || redA || redR,
			SpanID:          spanID,
		})
	}

	if len(toEnrich) > 0 {
		if nEnr, err := s.accounts.EnrichTraceEvents(ctx, p, run.ID, toEnrich); err == nil {
			enriched += nEnr
		}
	}
	if len(toInsert) > 0 {
		if err := s.accounts.InsertTraceEvents(ctx, p, toInsert); err == nil {
			inserted += len(toInsert)
		}
	}
	return inserted, enriched
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
