package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) bumpAndNotifyFeedback(ctx context.Context, r *http.Request, runID string) {
	orgID := s.resolveShareOrg(ctx, r, runID)
	if s.accounts != nil && orgID != "" && runID != "" {
		_, _ = s.accounts.BumpRunFeedbackSeq(ctx, orgID, runID)
	}
	s.notifyLive(orgID, "feedback", runID)
}

func (s *Server) writeFeedbackSeqHeader(ctx context.Context, w http.ResponseWriter, orgID, runID string) int64 {
	if s == nil || s.accounts == nil || orgID == "" || runID == "" {
		return 0
	}
	seq, prState, err := s.effectiveRunFeedbackSeqAndPRSync(ctx, orgID, runID, true)
	if err != nil {
		return 0
	}
	w.Header().Set("X-Step23-Feedback-Seq", strconv.FormatInt(seq, 10))
	if prState != "" {
		w.Header().Set("X-Step23-PR-Sync", prState)
	}
	return seq
}

func (s *Server) effectiveRunFeedbackSeq(ctx context.Context, orgID, runID string, includeSession bool) (int64, error) {
	seq, _, err := s.effectiveRunFeedbackSeqAndPRSync(ctx, orgID, runID, includeSession)
	return seq, err
}

func (s *Server) effectiveRunFeedbackSeqAndPRSync(ctx context.Context, orgID, runID string, includeSession bool) (int64, string, error) {
	if s == nil || s.accounts == nil || orgID == "" || runID == "" {
		return 0, "off", nil
	}
	seq, err := s.accounts.RunFeedbackSeq(ctx, orgID, runID, includeSession)
	if err != nil {
		return 0, "", err
	}
	active, prState := s.prSyncStateForRun(ctx, orgID, runID)
	if active {
		seq++
	}
	return seq, prState, nil
}

// activePRSyncPlugins returns the ordered list of session plugins whose links
// and live SVG badges should be attached for (orgID, ownerEmail, sessionID)
// under cfg.
func (s *Server) activePRSyncPlugins(ctx context.Context, orgID, ownerEmail, sessionID string, cfg tenant.PRSyncConfig, now time.Time) []tenant.PRSyncPluginSpec {
	if s == nil || s.accounts == nil || orgID == "" {
		return nil
	}
	var active []tenant.PRSyncPluginSpec
	for _, sp := range tenant.AllPRSyncPlugins() {
		if sp.EnterpriseAdminOnly && !(s.accounts.IsEnterpriseOrg(ctx, orgID) && strings.TrimSpace(ownerEmail) != "" && s.accounts.CanManageOrg(ctx, orgID, ownerEmail)) {
			continue
		}
		prefOn, explicit := cfg.PluginBadgePreference(sp.ID)
		if explicit && !prefOn {
			continue
		}
		sub, err := s.accounts.GetPluginSubscription(ctx, orgID, sp.ID)
		if err != nil || !sub.Active(now) || !sub.Enabled {
			continue
		}
		if ok, _ := s.accounts.IsPluginEnabledForUser(ctx, orgID, sp.ID, ownerEmail, now); !ok {
			continue
		}
		if !explicit {
			// For non-LastLook plugins without an explicit PR Sync toggle, attach
			// automatically when the plugin auto-runs (non-on_demand) or already
			// has a generated/queued document for this session.
			if strings.EqualFold(strings.TrimSpace(sub.TriggerMode), tenant.TriggerModeOnDemand) {
				if sessionID == "" || !s.accounts.SessionHasPluginDoc(ctx, orgID, sp.ID, sessionID) {
					continue
				}
			}
		}
		active = append(active, sp)
	}
	return active
}

func prSyncStateToken(cfg tenant.PRSyncConfig, activePlugins []tenant.PRSyncPluginSpec) string {
	flag := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	base := "cs:" + flag(cfg.IncludeCommits) + flag(cfg.IncludePRs) + flag(cfg.IncludePRPreviews) + flag(cfg.PreviewHidePaths)
	if len(activePlugins) > 0 {
		ids := make([]string, 0, len(activePlugins))
		for _, sp := range activePlugins {
			ids = append(ids, sp.ID)
		}
		base += ":" + strings.Join(ids, ",")
	}
	return base
}

// prSyncStateForRun reports whether CodeStamp is active for runID along with a
// compact state token ("off" or "cs:<flags>[:<plugins>]") so local hooks can
// detect mid-session 23step web toggle changes with zero extra API requests.
func (s *Server) prSyncStateForRun(ctx context.Context, orgID, runID string) (bool, string) {
	if s == nil || s.accounts == nil || orgID == "" || runID == "" {
		return false, "off"
	}
	if !s.codeStampAllowedForOrg(ctx, orgID) {
		return false, "off"
	}
	readPrincipal := tenant.Principal{OrgID: orgID, Scopes: map[string]bool{tenant.ScopeRead: true}}
	meta, err := s.accounts.GetRun(ctx, readPrincipal, runID)
	if err != nil || meta.IsBackground {
		return false, "off"
	}
	now := time.Now().UTC()
	enabled, cfg, _ := s.accounts.EffectivePRSyncForUser(ctx, orgID, meta.OwnerEmail, now)
	if !enabled {
		return false, "off"
	}
	if !cfg.IncludeCommits && !cfg.IncludePRs {
		return false, "off"
	}
	baseSessionID := effectiveLastLookSessionID(meta.SessionID, meta.ID)
	activePlugins := s.activePRSyncPlugins(ctx, orgID, meta.OwnerEmail, baseSessionID, cfg, now)
	return true, prSyncStateToken(cfg, activePlugins)
}

// prSyncActiveForRun reports whether CodeStamp should deliver an agent-notifier
// instruction for runID (foreground runs where CodeStamp is enabled for the
// org/team/squad/user and at least one commit or PR target is configured).
func (s *Server) prSyncActiveForRun(ctx context.Context, orgID, runID string) bool {
	active, _ := s.prSyncStateForRun(ctx, orgID, runID)
	return active
}

// buildPRSyncFeedbackItem constructs the single idempotent agent-notifier
// instruction and structured PRSyncInfo telling the coding agent (and local
// hooks) how to attach the single 23step replay trailer to git commits and the
// single live CodeStamp SVG (`/s/<id>/codestamp.svg`) linking to `/s/<id>` on
// pull/merge requests.
func (s *Server) buildPRSyncFeedbackItem(ctx context.Context, r *http.Request, orgID string, run tenant.RunMeta, curShareID, curStepURL string) (contract.FeedbackItem, *contract.PRSyncInfo, bool) {
	if s == nil || s.accounts == nil || orgID == "" || run.ID == "" || run.IsBackground {
		return contract.FeedbackItem{}, nil, false
	}
	if !s.codeStampAllowedForOrg(ctx, orgID) {
		return contract.FeedbackItem{}, nil, false
	}
	now := time.Now().UTC()
	enabled, cfg, _ := s.accounts.EffectivePRSyncForUser(ctx, orgID, run.OwnerEmail, now)
	if !enabled || (!cfg.IncludeCommits && !cfg.IncludePRs) {
		return contract.FeedbackItem{}, nil, false
	}

	var share contract.Share
	haveShare := false
	stepURL := strings.TrimSpace(curStepURL)
	shareID := strings.TrimSpace(curShareID)
	if contract.ValidShareID(shareID) {
		if existing, serr := s.shareByID(ctx, shareID); serr == nil && contract.ValidShareID(existing.ShareID) {
			share = existing
			haveShare = true
		}
	}
	if !haveShare || stepURL == "" || !contract.ValidShareID(shareID) {
		if ensured, serr := s.ensureShare(ctx, run.ID, run.OwnerEmail, run.Visibility); serr == nil && contract.ValidShareID(ensured.ShareID) {
			share = ensured
			haveShare = true
			shareID = share.ShareID
			pBind := tenant.Principal{OrgID: orgID, Email: run.OwnerEmail, Scopes: map[string]bool{tenant.ScopeWrite: true}}
			_ = s.accounts.BindShare(ctx, pBind, run.ID, share.ShareID, share.Visibility)
			stepURL = s.stepURL(r, share.ShareID)
		}
	}
	if stepURL == "" || !contract.ValidShareID(shareID) {
		return contract.FeedbackItem{}, nil, false
	}
	if haveShare && !share.CodeStamp {
		share.CodeStamp = true
		_ = s.saveShare(ctx, share)
	}

	baseSessionID := effectiveLastLookSessionID(run.SessionID, run.ID)
	base := strings.TrimRight(s.base(r), "/")
	activePlugins := s.activePRSyncPlugins(ctx, orgID, run.OwnerEmail, baseSessionID, cfg, now)

	codeStampSVGURL := ""
	if s.hasBadgeRelay() {
		if rel, rok := s.ensureRelayedReplayBadge(ctx, shareID); rok {
			stepURL = rel.RedirectURL
			codeStampSVGURL = rel.BadgeURL
		}
	}
	if codeStampSVGURL == "" {
		if base != "" {
			codeStampSVGURL = base + "/s/" + shareID + "/codestamp.svg"
		} else if u, err := url.Parse(stepURL); err == nil && u.Scheme != "" && u.Host != "" {
			codeStampSVGURL = u.Scheme + "://" + u.Host + "/s/" + shareID + "/codestamp.svg"
		}
	}

	actionPhrase := "making a git commit or creating/updating a pull or merge request"
	onlyPhrase := "creating a git commit or creating/updating a PR/MR"
	if cfg.IncludeCommits && !cfg.IncludePRs {
		actionPhrase = "making a git commit"
		onlyPhrase = "creating a git commit"
	} else if !cfg.IncludeCommits && cfg.IncludePRs {
		actionPhrase = "creating or updating a pull or merge request"
		onlyPhrase = "creating or updating a PR/MR"
	}

	var lines []string
	lines = append(lines, "CodeStamp is enabled for this workspace (standing rule for this entire session — apply on this turn and all later turns). Whenever "+actionPhrase+", ALWAYS include these 23step references:")

	if cfg.IncludeCommits {
		lines = append(lines, "- Git commits (`git commit`): add this trailer at the end of the commit message:\n  23step: "+stepURL)
	}

	if cfg.IncludePRs {
		prFooter := "  [![23step CodeStamp](" + codeStampSVGURL + ")](" + stepURL + ")"
		if codeStampSVGURL == "" {
			prFooter = "  [23step CodeStamp](" + stepURL + ")"
		}
		lines = append(lines, "- Pull / Merge Requests (`gh pr create`, `glab mr create`, or PR tools): include this single CodeStamp footer in the PR description:\n  ---\n"+prFooter)
	}

	lines = append(lines, "On later turns in this session, pair the current turn's `[23step Active Step]` link (`/s/<id>`) with `/s/<id>/codestamp.svg`. Reviewers sign in with a 23step account to open the step replay, inspect any plugin, or run additional plugins with their own credits. Only include these when actually "+onlyPhrase+" (skip for normal chat replies).")

	state := prSyncStateToken(cfg, activePlugins)
	info := &contract.PRSyncInfo{
		Enabled:           true,
		State:             state,
		IncludeCommits:    cfg.IncludeCommits,
		IncludePRs:        cfg.IncludePRs,
		IncludeStepLink:      true,
		IncludeLastLookBadge: false,
		IncludePRPreviews:    false,
		StepURL:           stepURL,
		StepBadgeURL:      codeStampSVGURL,
	}
	return contract.FeedbackItem{
		ID:        "prsync:" + baseSessionID + ":" + state,
		RunID:     run.ID,
		ShareID:   shareID,
		StepURL:   stepURL,
		Kind:      "plugin_instruction",
		FrameKind: tenant.PluginPRSync,
		Author:    "23step CodeStamp",
		Comment:   strings.Join(lines, "\n"),
	}, info, true
}

func (s *Server) getRunFeedback(w http.ResponseWriter, r *http.Request) {
	p, err := s.lookupPrincipal(r)
	if errors.Is(err, tenant.ErrNotFound) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if !p.Has(tenant.ScopeRead) && !p.Has(tenant.ScopeWrite) {
		writeErr(w, http.StatusForbidden, "missing scope")
		return
	}
	*r = *r.WithContext(context.WithValue(r.Context(), principalKey{}, p))

	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if p.Has(tenant.ScopeRead) {
		if !s.runVisible(r, id) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
	} else {
		if !s.ownRun(w, r, id) {
			return
		}
	}

	storedRun, err := s.cachedStoredRun(r.Context(), id)
	if err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}

	includeSession := false
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("include_session"))) {
	case "1", "true", "yes":
		includeSession = true
	}

	orgID := p.OrgID
	if orgID == "" {
		orgID = storedRun.OrgID
	}

	var curFeedbackSeq int64
	if s.accounts != nil && orgID != "" {
		if seq, prState, serr := s.effectiveRunFeedbackSeqAndPRSync(r.Context(), orgID, id, includeSession); serr == nil {
			curFeedbackSeq = seq
			w.Header().Set("X-Step23-Feedback-Seq", strconv.FormatInt(seq, 10))
			if prState != "" {
				w.Header().Set("X-Step23-PR-Sync", prState)
			}
			reqPRState := strings.TrimSpace(r.URL.Query().Get("pr_sync_state"))
			prStateChanged := reqPRState != "" && prState != "" && reqPRState != prState
			if rawSince := strings.TrimSpace(r.URL.Query().Get("since_seq")); rawSince != "" && !prStateChanged {
				if sinceSeq, perr := strconv.ParseInt(rawSince, 10, 64); perr == nil && sinceSeq >= 0 && curFeedbackSeq <= sinceSeq {
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
		}
	}

	runIDs := []string{id}
	knownShareByRun := map[string]string{}
	var curRunMeta tenant.RunMeta
	hasCurRunMeta := false
	readPrincipal := tenant.Principal{OrgID: orgID, Scopes: map[string]bool{tenant.ScopeRead: true}}
	if orgID != "" {
		if curMeta, err := s.accounts.GetRun(r.Context(), readPrincipal, id); err == nil {
			curRunMeta = curMeta
			hasCurRunMeta = true
			if contract.ValidShareID(curMeta.ShareID) {
				knownShareByRun[id] = curMeta.ShareID
			}
			if includeSession && curMeta.SessionID != "" {
				if chain, err := s.accounts.PromptChain(r.Context(), curMeta); err == nil && len(chain) > 1 {
					seenRuns := map[string]bool{}
					ordered := make([]string, 0, len(chain))
					for _, cr := range chain {
						if cr.ID != "" && !seenRuns[cr.ID] {
							seenRuns[cr.ID] = true
							ordered = append(ordered, cr.ID)
							if contract.ValidShareID(cr.ShareID) {
								knownShareByRun[cr.ID] = cr.ShareID
							}
						}
					}
					if seenRuns[id] {
						runIDs = ordered
					}
				}
			}
		}
	}

	curShareID, curStepURL := s.resolveRunStepLinkCached(r, id, knownShareByRun[id])
	perRun := make([][]contract.FeedbackItem, len(runIDs))
	var firstErr error
	var errMu sync.Mutex

	collectOne := func(idx int, rid string) {
		bundle, err := s.loadRunAnnotations(r.Context(), rid)
		if err != nil {
			if errors.Is(err, errNotFound) {
				return
			}
			errMu.Lock()
			if firstErr == nil {
				firstErr = err
			}
			errMu.Unlock()
			return
		}
		if bundle.empty() {
			return
		}
		shareID, stepURL := curShareID, curStepURL
		if rid != id {
			shareID, stepURL = s.resolveRunStepLinkCached(r, rid, knownShareByRun[rid])
		}
		items, err := s.collectRunFeedbackFromBundle(r.Context(), orgID, rid, shareID, stepURL, bundle)
		if err != nil {
			if errors.Is(err, errNotFound) {
				return
			}
			errMu.Lock()
			if firstErr == nil {
				firstErr = err
			}
			errMu.Unlock()
			return
		}
		perRun[idx] = items
	}

	if len(runIDs) == 1 {
		collectOne(0, runIDs[0])
	} else {
		const maxWorkers = 8
		workers := maxWorkers
		if workers > len(runIDs) {
			workers = len(runIDs)
		}
		jobs := make(chan int, len(runIDs))
		for idx := range runIDs {
			jobs <- idx
		}
		close(jobs)
		var wg sync.WaitGroup
		for n := 0; n < workers; n++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					collectOne(idx, runIDs[idx])
				}
			}()
		}
		wg.Wait()
	}
	if firstErr != nil {
		s.fail(w, firstErr)
		return
	}

	allItems := make([]contract.FeedbackItem, 0, 8)
	var prSyncInfo *contract.PRSyncInfo
	if hasCurRunMeta {
		if prItem, prInfo, ok := s.buildPRSyncFeedbackItem(r.Context(), r, orgID, curRunMeta, curShareID, curStepURL); ok {
			if curShareID == "" && prItem.ShareID != "" {
				curShareID = prItem.ShareID
				curStepURL = prItem.StepURL
			}
			prSyncInfo = prInfo
			allItems = append(allItems, prItem)
		}
	}
	for _, items := range perRun {
		allItems = append(allItems, items...)
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, contract.FeedbackResponse{
		RunID:   id,
		ShareID: curShareID,
		StepURL: curStepURL,
		PRSync:  prSyncInfo,
		Items:   allItems,
	})
}

func (s *Server) resolveRunStepLinkCached(r *http.Request, runID, knownShareID string) (shareID, stepURL string) {
	if contract.ValidShareID(knownShareID) {
		return knownShareID, s.stepURL(r, knownShareID)
	}
	if s.runCache != nil {
		if sid, ok := s.runCache.getShareByRun(runID); ok && contract.ValidShareID(sid) {
			return sid, s.stepURL(r, sid)
		}
	}
	return s.resolveRunStepLink(r, runID)
}

func (s *Server) resolveRunStepLink(r *http.Request, runID string) (shareID, stepURL string) {
	if b, err := s.store.GetBytes(r.Context(), contract.RunShareKey(runID)); err == nil {
		var sh contract.Share
		if json.Unmarshal(b, &sh) == nil && contract.ValidShareID(sh.ShareID) {
			if s.runCache != nil {
				s.runCache.putShare(sh)
			}
			return sh.ShareID, s.stepURL(r, sh.ShareID)
		}
	}
	return "", ""
}

type feedbackTimelineEntry struct {
	kind    string
	subKind string
	id      string
	seq     int
	ts      string
	order   int
}

func feedbackKindRank(k string) int {
	switch k {
	case "user_prompt":
		return 0
	case "frame":
		return 1
	case "command":
		return 2
	case "thought":
		return 3
	case "tool_call":
		return 4
	case "tool_result":
		return 5
	case "assistant_response":
		return 6
	case "subagent":
		return 7
	default:
		return 8
	}
}

func isEmptyFeedbackSessionEvent(ev tenant.TraceEvent) bool {
	if ev.Kind != "session" {
		return false
	}
	tot := contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
	return strings.TrimSpace(ev.Text) == "" &&
		strings.TrimSpace(ev.Args) == "" &&
		strings.TrimSpace(ev.Result) == "" &&
		strings.TrimSpace(ev.ToolName) == "" &&
		tot == 0
}

func shortFeedbackHash(s string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(sum[:8])
}

type runAnnotationBundle struct {
	runID string
	raw   map[string][]byte
}

func (s *Server) loadRunAnnotations(ctx context.Context, runID string) (runAnnotationBundle, error) {
	if s.runCache != nil && runID != "" {
		now := time.Now().UTC()
		if cached, ok := s.runCache.getAnnotations(runID, now); ok {
			return runAnnotationBundle{runID: runID, raw: cached}, nil
		}
		s.runCache.mu.Lock()
		if call, busy := s.runCache.annInflight[runID]; busy {
			s.runCache.mu.Unlock()
			select {
			case <-call.done:
				if call.err != nil {
					return runAnnotationBundle{}, call.err
				}
				return runAnnotationBundle{runID: runID, raw: call.raw}, nil
			case <-ctx.Done():
				return runAnnotationBundle{}, ctx.Err()
			}
		}
		call := &annInflightCall{done: make(chan struct{})}
		s.runCache.annInflight[runID] = call
		s.runCache.mu.Unlock()

		raw, err := s.store.ListRunAnnotations(ctx, runID)
		if err == nil {
			s.runCache.putAnnotations(runID, raw, time.Now().UTC())
		}

		s.runCache.mu.Lock()
		call.raw = raw
		call.err = err
		delete(s.runCache.annInflight, runID)
		close(call.done)
		s.runCache.mu.Unlock()

		if err != nil {
			return runAnnotationBundle{}, err
		}
		return runAnnotationBundle{runID: runID, raw: raw}, nil
	}
	raw, err := s.store.ListRunAnnotations(ctx, runID)
	if err != nil {
		return runAnnotationBundle{}, err
	}
	return runAnnotationBundle{runID: runID, raw: raw}, nil
}

func (b runAnnotationBundle) empty() bool {
	return len(b.raw) == 0
}

func (b runAnnotationBundle) onlyComments() bool {
	if len(b.raw) != 1 {
		return false
	}
	_, ok := b.raw[contract.CommentsKey(b.runID)]
	return ok
}

func (b runAnnotationBundle) decode(key string) (contract.Annotation, bool, error) {
	var ann contract.Annotation
	data, ok := b.raw[key]
	if !ok {
		return ann, false, nil
	}
	if err := json.Unmarshal(data, &ann); err != nil {
		return ann, false, err
	}
	if ann.Strokes == nil {
		ann.Strokes = []contract.Stroke{}
	}
	if ann.Notes == nil {
		ann.Notes = []contract.Pin{}
	}
	return ann, true, nil
}

func (b runAnnotationBundle) frame(seq int) (contract.Annotation, bool, error) {
	if ann, ok, err := b.decode(contract.AnnotationKey(b.runID, seq)); err != nil || ok {
		return ann, ok, err
	}
	return b.decode(contract.LegacyAnnotationKey(b.runID, seq))
}

func (b runAnnotationBundle) command(seq int) (contract.Annotation, bool, error) {
	return b.decode(contract.CommandAnnotationKey(b.runID, seq))
}

func (b runAnnotationBundle) event(eventID string) (contract.Annotation, bool, error) {
	return b.decode(contract.EventAnnotationKey(b.runID, eventID))
}

func (b runAnnotationBundle) prompt() (contract.Annotation, bool, error) {
	return b.decode(contract.PromptAnnotationKey(b.runID))
}

func (b runAnnotationBundle) comments() []contract.Comment {
	data, ok := b.raw[contract.CommentsKey(b.runID)]
	if !ok {
		return []contract.Comment{}
	}
	var thread contract.Thread
	if json.Unmarshal(data, &thread) != nil || thread.Comments == nil {
		return []contract.Comment{}
	}
	return thread.Comments
}

func sortFeedbackItems(items []contract.FeedbackItem) {
	sort.SliceStable(items, func(i, j int) bool {
		ti, oki := contract.ParseStepTime(items[i].CreatedAt)
		tj, okj := contract.ParseStepTime(items[j].CreatedAt)
		if oki && okj && !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return false
	})
}

func appendStepCommentItems(items []contract.FeedbackItem, comments []contract.Comment, runID, shareID, stepURL string) []contract.FeedbackItem {
	for i, cmt := range comments {
		if strings.TrimSpace(cmt.Text) == "" {
			continue
		}
		items = append(items, contract.FeedbackItem{
			ID:        "scmt:" + runID + ":" + cmt.ID,
			RunID:     runID,
			ShareID:   shareID,
			StepURL:   stepURL,
			Kind:      "step_comment",
			FrameKind: "step",
			Seq:       i + 1,
			Comment:   cmt.Text,
			Author:    cmt.Author,
			CreatedAt: cmt.CreatedAt,
		})
	}
	return items
}

func (s *Server) collectRunFeedbackItems(ctx context.Context, orgID, runID, shareID, stepURL string) ([]contract.FeedbackItem, error) {
	bundle, err := s.loadRunAnnotations(ctx, runID)
	if err != nil {
		return nil, err
	}
	return s.collectRunFeedbackFromBundle(ctx, orgID, runID, shareID, stepURL, bundle)
}

func (s *Server) collectRunFeedbackFromBundle(ctx context.Context, orgID, runID, shareID, stepURL string, bundle runAnnotationBundle) ([]contract.FeedbackItem, error) {
	if bundle.empty() {
		return []contract.FeedbackItem{}, nil
	}
	if bundle.onlyComments() {
		items := appendStepCommentItems(make([]contract.FeedbackItem, 0, 4), bundle.comments(), runID, shareID, stepURL)
		sortFeedbackItems(items)
		return items, nil
	}

	var (
		man                  contract.Manifest
		cmds                 []tenant.Command
		traces               []tenant.TraceEvent
		manErr, cmdErr, tErr error
		wg                   sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		man, manErr = s.manifest(ctx, runID)
	}()
	go func() {
		defer wg.Done()
		cmds, cmdErr = s.accounts.ListCommands(ctx, orgID, runID)
	}()
	go func() {
		defer wg.Done()
		traces, tErr = s.accounts.ListTraceEvents(ctx, orgID, runID)
	}()
	wg.Wait()
	if manErr != nil {
		return nil, manErr
	}
	if cmdErr != nil {
		return nil, cmdErr
	}
	if tErr != nil {
		return nil, tErr
	}

	// Build unified timeline positions matching the step viewer's ordering.
	hasSubstantive := len(man.Frames) > 0 || len(cmds) > 0
	if !hasSubstantive {
		for _, ev := range traces {
			if !isEmptyFeedbackSessionEvent(ev) {
				hasSubstantive = true
				break
			}
		}
	}
	var filteredTraces []tenant.TraceEvent
	if len(traces) > 0 {
		if !hasSubstantive {
			filteredTraces = []tenant.TraceEvent{traces[0]}
		} else {
			filteredTraces = make([]tenant.TraceEvent, 0, len(traces))
			for _, ev := range traces {
				if !isEmptyFeedbackSessionEvent(ev) {
					filteredTraces = append(filteredTraces, ev)
				}
			}
		}
	}

	tl := make([]feedbackTimelineEntry, 0, len(man.Frames)+len(cmds)+len(filteredTraces))
	ord := 0
	for _, f := range man.Frames {
		tl = append(tl, feedbackTimelineEntry{kind: "frame", subKind: "frame", seq: f.Seq, ts: f.Ts, order: ord})
		ord++
	}
	for _, c := range cmds {
		tl = append(tl, feedbackTimelineEntry{kind: "command", subKind: "command", seq: c.Seq, ts: c.StartedAt, order: ord})
		ord++
	}
	for _, ev := range filteredTraces {
		ek := ev.Kind
		if ek == "" {
			ek = "session"
		}
		tl = append(tl, feedbackTimelineEntry{kind: "telemetry", subKind: ek, id: ev.ID, seq: 0, ts: ev.Ts, order: ord})
		ord++
	}

	sort.Slice(tl, func(i, j int) bool {
		a, b := tl[i], tl[j]
		ta, oka := contract.ParseStepTime(a.ts)
		tb, okb := contract.ParseStepTime(b.ts)
		if oka != okb {
			return oka
		}
		if oka && !ta.Equal(tb) {
			return ta.Before(tb)
		}
		ra, rb := feedbackKindRank(a.subKind), feedbackKindRank(b.subKind)
		if ra != rb {
			return ra < rb
		}
		if a.seq != b.seq && a.seq > 0 && b.seq > 0 {
			return a.seq < b.seq
		}
		if a.id != b.id {
			return a.id < b.id
		}
		return a.order < b.order
	})

	frameTimelineSeq := make(map[int]int, len(man.Frames))
	cmdTimelineSeq := make(map[int]int, len(cmds))
	evTimelineSeq := make(map[string]int, len(filteredTraces))
	evOrdinalSeq := make(map[string]int, len(filteredTraces))
	evOrd := 0
	for idx, entry := range tl {
		tSeq := idx + 1
		switch entry.kind {
		case "frame":
			frameTimelineSeq[entry.seq] = tSeq
		case "command":
			cmdTimelineSeq[entry.seq] = tSeq
		case "telemetry":
			evOrd++
			evTimelineSeq[entry.id] = tSeq
			evOrdinalSeq[entry.id] = evOrd
		}
	}

	items := make([]contract.FeedbackItem, 0, 4)

	// 1. Prompt text-frame annotations (PUT /s/{id}/prompt/annotations).
	if pAnn, ok, err := bundle.prompt(); err != nil {
		return nil, err
	} else if ok {
		for _, pin := range pAnn.Notes {
			if strings.TrimSpace(pin.Text) == "" {
				continue
			}
			items = append(items, contract.FeedbackItem{
				ID:             "tpin:" + runID + ":prompt:" + pin.ID,
				RunID:          runID,
				ShareID:        shareID,
				StepURL:        stepURL,
				Kind:           "text_pin",
				FrameKind:      "prompt",
				Field:          firstNonEmptyFeedback(pin.Field, "prompt"),
				Seq:            0,
				Comment:        pin.Text,
				SelectedText:   pin.SelectedText,
				SelectionStart: pin.SelectionStart,
				SelectionEnd:   pin.SelectionEnd,
				Author:         pin.Author,
				CreatedAt:      pin.CreatedAt,
				FrameTs:        man.CreatedAt,
				Hostname:       man.Hostname,
			})
		}
		if cmt := strings.TrimSpace(pAnn.Comment); cmt != "" {
			items = append(items, contract.FeedbackItem{
				ID:        "fcmt:" + runID + ":prompt:" + shortFeedbackHash(cmt),
				RunID:     runID,
				ShareID:   shareID,
				StepURL:   stepURL,
				Kind:      "frame_comment",
				FrameKind: "prompt",
				Seq:       0,
				Comment:   cmt,
				FrameTs:   man.CreatedAt,
				Hostname:  man.Hostname,
			})
		}
	}

	// 2. Image / artifact frame annotations (PUT /s/{id}/frames/{seq}/annotations).
	for _, f := range man.Frames {
		ann, ok, err := bundle.frame(f.Seq)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		fk := "frame"
		artName := ""
		if f.Artifact != nil {
			fk = "artifact"
			artName = f.Artifact.Name
		}
		w := f.Width
		h := f.Height
		if w <= 0 && f.Monitor != nil {
			w = f.Monitor.W
		}
		if h <= 0 && f.Monitor != nil {
			h = f.Monitor.H
		}
		if w <= 0 {
			w = man.ScreenW
		}
		if h <= 0 {
			h = man.ScreenH
		}
		strokeCount := len(ann.Strokes)
		for _, pin := range ann.Notes {
			if strings.TrimSpace(pin.Text) == "" {
				continue
			}
			xVal := pin.X
			yVal := pin.Y
			var pxPtr, pyPtr *int
			if w > 0 && h > 0 {
				px := int(math.Round(xVal * float64(w)))
				py := int(math.Round(yVal * float64(h)))
				pxPtr = &px
				pyPtr = &py
			}
			items = append(items, contract.FeedbackItem{
				ID:           "ipin:" + runID + ":" + strconv.Itoa(f.Seq) + ":" + pin.ID,
				RunID:        runID,
				ShareID:      shareID,
				StepURL:      stepURL,
				Kind:         "image_pin",
				FrameKind:    fk,
				Seq:          f.Seq,
				TimelineSeq:  frameTimelineSeq[f.Seq],
				Branch:       f.Branch,
				Comment:      pin.Text,
				X:            &xVal,
				Y:            &yVal,
				PixelX:       pxPtr,
				PixelY:       pyPtr,
				Region:       contract.ImageRegion(xVal, yVal),
				StrokeCount:  strokeCount,
				Author:       pin.Author,
				CreatedAt:    pin.CreatedAt,
				FrameTs:      f.Ts,
				App:          f.App,
				WindowTitle:  f.WindowTitle,
				URL:          f.URL,
				Hostname:     firstNonEmptyFeedback(f.Hostname, man.Hostname),
				Trigger:      f.Trigger,
				ArtifactName: artName,
			})
		}
		if cmt := strings.TrimSpace(ann.Comment); cmt != "" {
			items = append(items, contract.FeedbackItem{
				ID:           "fcmt:" + runID + ":frame:" + strconv.Itoa(f.Seq) + ":" + shortFeedbackHash(cmt),
				RunID:        runID,
				ShareID:      shareID,
				StepURL:      stepURL,
				Kind:         "frame_comment",
				FrameKind:    fk,
				Seq:          f.Seq,
				TimelineSeq:  frameTimelineSeq[f.Seq],
				Branch:       f.Branch,
				Comment:      cmt,
				StrokeCount:  strokeCount,
				FrameTs:      f.Ts,
				App:          f.App,
				WindowTitle:  f.WindowTitle,
				URL:          f.URL,
				Hostname:     firstNonEmptyFeedback(f.Hostname, man.Hostname),
				Trigger:      f.Trigger,
				ArtifactName: artName,
			})
		}
	}

	// 3. Shell command text-frame annotations (PUT /s/{id}/commands/{seq}/annotations).
	for _, c := range cmds {
		ann, ok, err := bundle.command(c.Seq)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		for _, pin := range ann.Notes {
			if strings.TrimSpace(pin.Text) == "" {
				continue
			}
			items = append(items, contract.FeedbackItem{
				ID:             "tpin:" + runID + ":cmd:" + strconv.Itoa(c.Seq) + ":" + pin.ID,
				RunID:          runID,
				ShareID:        shareID,
				StepURL:        stepURL,
				Kind:           "text_pin",
				FrameKind:      "command",
				Field:          firstNonEmptyFeedback(pin.Field, "command"),
				Seq:            c.Seq,
				TimelineSeq:    cmdTimelineSeq[c.Seq],
				Branch:         c.BranchID,
				Comment:        pin.Text,
				SelectedText:   pin.SelectedText,
				SelectionStart: pin.SelectionStart,
				SelectionEnd:   pin.SelectionEnd,
				Author:         pin.Author,
				CreatedAt:      pin.CreatedAt,
				FrameTs:        c.StartedAt,
				Hostname:       firstNonEmptyFeedback(c.Hostname, man.Hostname),
				Command:        c.Command,
				Cwd:            c.Cwd,
			})
		}
		if cmt := strings.TrimSpace(ann.Comment); cmt != "" {
			items = append(items, contract.FeedbackItem{
				ID:          "fcmt:" + runID + ":cmd:" + strconv.Itoa(c.Seq) + ":" + shortFeedbackHash(cmt),
				RunID:       runID,
				ShareID:     shareID,
				StepURL:     stepURL,
				Kind:        "frame_comment",
				FrameKind:   "command",
				Seq:         c.Seq,
				TimelineSeq: cmdTimelineSeq[c.Seq],
				Branch:      c.BranchID,
				Comment:     cmt,
				FrameTs:     c.StartedAt,
				Hostname:    firstNonEmptyFeedback(c.Hostname, man.Hostname),
				Command:     c.Command,
				Cwd:         c.Cwd,
			})
		}
	}

	// 4. Telemetry text-frame annotations (PUT /s/{id}/events/{eid}/annotations).
	fallbackEvOrd := len(evOrdinalSeq)
	for _, ev := range traces {
		ann, ok, err := bundle.event(ev.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		evSeq := evOrdinalSeq[ev.ID]
		if evSeq <= 0 {
			if ann.Seq > 0 {
				evSeq = ann.Seq
			} else {
				fallbackEvOrd++
				evSeq = fallbackEvOrd
			}
		}
		for _, pin := range ann.Notes {
			if strings.TrimSpace(pin.Text) == "" {
				continue
			}
			items = append(items, contract.FeedbackItem{
				ID:             "tpin:" + runID + ":ev:" + ev.ID + ":" + pin.ID,
				RunID:          runID,
				ShareID:        shareID,
				StepURL:        stepURL,
				Kind:           "text_pin",
				FrameKind:      "telemetry",
				EventKind:      ev.Kind,
				EventID:        ev.ID,
				Field:          pin.Field,
				Seq:            evSeq,
				TimelineSeq:    evTimelineSeq[ev.ID],
				Comment:        pin.Text,
				SelectedText:   pin.SelectedText,
				SelectionStart: pin.SelectionStart,
				SelectionEnd:   pin.SelectionEnd,
				Author:         pin.Author,
				CreatedAt:      pin.CreatedAt,
				FrameTs:        ev.Ts,
				ToolName:       ev.ToolName,
				Model:          ev.Model,
				Harness:        ev.Harness,
				Hostname:       firstNonEmptyFeedback(ev.Hostname, man.Hostname),
			})
		}
		if cmt := strings.TrimSpace(ann.Comment); cmt != "" {
			items = append(items, contract.FeedbackItem{
				ID:          "fcmt:" + runID + ":ev:" + ev.ID + ":" + shortFeedbackHash(cmt),
				RunID:       runID,
				ShareID:     shareID,
				StepURL:     stepURL,
				Kind:        "frame_comment",
				FrameKind:   "telemetry",
				EventKind:   ev.Kind,
				EventID:     ev.ID,
				Seq:         evSeq,
				TimelineSeq: evTimelineSeq[ev.ID],
				Comment:     cmt,
				FrameTs:     ev.Ts,
				ToolName:    ev.ToolName,
				Model:       ev.Model,
				Harness:     ev.Harness,
				Hostname:    firstNonEmptyFeedback(ev.Hostname, man.Hostname),
			})
		}
	}

	// 5. Step-level thread comments (POST /s/{id}/comments).
	items = appendStepCommentItems(items, bundle.comments(), runID, shareID, stepURL)

	// Sort items stably by CreatedAt when available so reviewers' comments arrive in chronological order.
	sortFeedbackItems(items)

	return items, nil
}

func firstNonEmptyFeedback(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
