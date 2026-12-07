package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

func marshalSafeScriptJSON(v any) template.JS {
	raw, err := json.Marshal(v)
	if err != nil {
		return template.JS("null")
	}
	// Escape closing script tags safely for inline <script type="application/json">.
	safe := strings.ReplaceAll(string(raw), "</", "<\\/")
	return template.JS(safe)
}

type stepPluginsCreditsView struct {
	Remaining int    `json:"remaining"`
	Limit     int    `json:"limit"`
	Used      int    `json:"used"`
	Extra     int    `json:"extra"`
	Unlimited bool   `json:"unlimited"`
	PlanName  string `json:"plan_name,omitempty"`
	ResetDate string `json:"reset_date,omitempty"`
	BYOKFree  bool   `json:"byok_free,omitempty"`
}

type stepPluginView struct {
	ID                  string `json:"id"`
	Slug                string `json:"slug"`
	Name                string `json:"name"`
	Icon                string `json:"icon"`
	Tagline             string `json:"tagline"`
	Category            string `json:"category"`
	CreditCost          int    `json:"credit_cost"`
	DeepCreditCost      int    `json:"deep_credit_cost,omitempty"`
	SupportsDeep        bool   `json:"supports_deep,omitempty"`
	SessionID           string `json:"session_id,omitempty"`
	Status              string `json:"status,omitempty"`
	Verdict             string `json:"verdict,omitempty"`
	Tone                string `json:"tone,omitempty"` // "safe" | "warn" | "danger" | "info"
	Score               int    `json:"score,omitempty"`
	HasScore            bool   `json:"has_score,omitempty"`
	ErrorMessage        string `json:"error_message,omitempty"`
	URL                 string `json:"url,omitempty"`
	Source              string `json:"source,omitempty"` // "own" | "author_public" | ""
	AuthorPublicURL     string `json:"author_public_url,omitempty"`
	AuthorPublicVerdict string `json:"author_public_verdict,omitempty"`
	AuthorPublicScore   int    `json:"author_public_score,omitempty"`
	AuthorPublicHasScr  bool   `json:"author_public_has_score,omitempty"`
	CanRun              bool   `json:"can_run"`
	BlockedReason       string `json:"blocked_reason,omitempty"`
	OutOfCredits        bool   `json:"out_of_credits,omitempty"`
	RequiresEnterprise  bool   `json:"requires_enterprise,omitempty"`
	UsesOwnCredits      bool   `json:"uses_own_credits,omitempty"`
}

type stepPluginsBootstrap struct {
	ShareID         string                  `json:"share_id"`
	RunID           string                  `json:"run_id"`
	Finalized       bool                    `json:"finalized"`
	SourcePublic    bool                    `json:"source_public"`
	IsExternal      bool                    `json:"is_external"`
	SignedIn        bool                    `json:"signed_in"`
	SignInURL       string                  `json:"sign_in_url,omitempty"`
	BillingURL      string                  `json:"billing_url,omitempty"`
	TargetSessionID string                  `json:"target_session_id,omitempty"`
	Credits         *stepPluginsCreditsView `json:"credits,omitempty"`
	Plugins         []stepPluginView        `json:"plugins"`
}

type stepPluginLookupResult struct {
	Found        bool
	SessionID    string
	Status       string
	Verdict      string
	Score        int
	HasScore     bool
	ErrorMessage string
	URL          string
}

func lastlookDocScore(sectionsJSON string) (int, bool) {
	if strings.TrimSpace(sectionsJSON) == "" {
		return 0, false
	}
	var sc struct {
		Score int `json:"score"`
	}
	if err := json.Unmarshal([]byte(sectionsJSON), &sc); err != nil || sc.Score <= 0 {
		return 0, false
	}
	return sc.Score, true
}

func stepPluginReadyTone(pluginID, verdict string, score int, hasScore bool) string {
	vl := strings.ToLower(strings.TrimSpace(verdict))
	switch {
	case strings.Contains(vl, "block") || strings.Contains(vl, "fail") || strings.Contains(vl, "sabotage") || strings.Contains(vl, "hold") || strings.Contains(vl, "breaking") || strings.Contains(vl, "non-compliant") || strings.Contains(vl, "loop"):
		return "danger"
	case strings.Contains(vl, "review") || strings.Contains(vl, "verif") || strings.Contains(vl, "advisories") || strings.Contains(vl, "conditional") || strings.Contains(vl, "drift") || strings.Contains(vl, "migration") || strings.Contains(vl, "action") || strings.Contains(vl, "tighten") || strings.Contains(vl, "anomal"):
		return "warn"
	case strings.Contains(vl, "safe") || vl == "pass" || vl == "compliant" || strings.Contains(vl, "clean") || strings.Contains(vl, "faithful") || strings.Contains(vl, "compatible") || strings.Contains(vl, "peak") || strings.Contains(vl, "ready"):
		return "safe"
	}
	if hasScore {
		if score < 55 {
			return "danger"
		}
		if score < 80 {
			return "warn"
		}
		return "safe"
	}
	if pluginID == tenant.PluginShipLog || pluginID == tenant.PluginLore || pluginID == tenant.PluginTechRadar || pluginID == tenant.PluginGuideCraft {
		return "info"
	}
	return "safe"
}

// resolveSourceOrgForRun returns the actual owning org ID of runID (never substituting the viewer's org).
func (s *Server) resolveSourceOrgForRun(ctx context.Context, runID string) string {
	if storedRun, err := s.cachedStoredRun(ctx, runID); err == nil && strings.TrimSpace(storedRun.OrgID) != "" {
		return strings.TrimSpace(storedRun.OrgID)
	}
	if orgID, _, exists, err := s.lookupRunOwnerState(ctx, runID); err == nil && exists && strings.TrimSpace(orgID) != "" {
		return strings.TrimSpace(orgID)
	}
	return ""
}

// isExternalRunStillPublic verifies that runID still exists and its effective share visibility is public.
func (s *Server) isExternalRunStillPublic(ctx context.Context, runID string) bool {
	if s == nil || s.accounts == nil || strings.TrimSpace(runID) == "" {
		return false
	}
	sourceOrg := s.resolveSourceOrgForRun(ctx, runID)
	if sourceOrg == "" {
		return false
	}
	rm, err := s.accounts.GetRun(ctx, tenant.Principal{OrgID: sourceOrg, Scopes: map[string]bool{tenant.ScopeRead: true}}, runID)
	if err != nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(rm.Visibility), contract.VisPublic) {
		return true
	}
	if strings.TrimSpace(rm.Visibility) == "" && strings.TrimSpace(rm.ShareID) != "" {
		if sh, serr := s.shareByID(ctx, rm.ShareID); serr == nil {
			sh = s.effectiveShare(ctx, sh)
			return strings.EqualFold(strings.TrimSpace(sh.Visibility), contract.VisPublic)
		}
	}
	return false
}

// resolveExternalPublicRuns resolves the strictly public runs visible from public share.
// Non-public sibling runs in the author's org are NEVER included.
func (s *Server) resolveExternalPublicRuns(ctx context.Context, share contract.Share) (sourceOrgID string, canonicalShareID string, publicRuns []tenant.RunMeta, err error) {
	share = s.effectiveShare(ctx, share)
	if !strings.EqualFold(strings.TrimSpace(share.Visibility), contract.VisPublic) {
		return "", "", nil, tenant.ErrForbidden
	}
	sourceOrgID = s.resolveSourceOrgForRun(ctx, share.RunID)
	if sourceOrgID == "" {
		return "", "", nil, tenant.ErrNotFound
	}
	runMeta, rerr := s.accounts.GetRun(ctx, tenant.Principal{OrgID: sourceOrgID, Scopes: map[string]bool{tenant.ScopeRead: true}}, share.RunID)
	if rerr != nil {
		return "", "", nil, rerr
	}
	if strings.TrimSpace(runMeta.Visibility) == "" {
		runMeta.Visibility = contract.VisPublic
	}
	if strings.TrimSpace(runMeta.ShareID) == "" {
		runMeta.ShareID = share.ShareID
	}

	chain, cerr := s.accounts.PromptChain(ctx, runMeta)
	if cerr == nil && len(chain) > 0 {
		for _, step := range chain {
			vis := strings.TrimSpace(step.Visibility)
			if vis == "" && step.ID == runMeta.ID {
				vis = contract.VisPublic
			}
			if !strings.EqualFold(vis, contract.VisPublic) {
				continue
			}
			step.Visibility = contract.VisPublic
			if step.ID == runMeta.ID && strings.TrimSpace(step.ShareID) == "" {
				step.ShareID = share.ShareID
			}
			publicRuns = append(publicRuns, step)
		}
	}
	if len(publicRuns) == 0 {
		if !strings.EqualFold(strings.TrimSpace(runMeta.Visibility), contract.VisPublic) {
			return "", "", nil, tenant.ErrForbidden
		}
		publicRuns = []tenant.RunMeta{runMeta}
	}

	// Ensure every included public run carries a ShareID so links & visual frames reference /s/<share_id>.
	s.backfillShares(ctx, tenant.Principal{
		OrgID:  sourceOrgID,
		Email:  runMeta.OwnerEmail,
		Scopes: map[string]bool{tenant.ScopeWrite: true},
	}, publicRuns)

	canonicalShareID = share.ShareID
	for _, rm := range publicRuns {
		if contract.ValidShareID(strings.TrimSpace(rm.ShareID)) {
			canonicalShareID = strings.TrimSpace(rm.ShareID)
			break
		}
	}
	return sourceOrgID, canonicalShareID, publicRuns, nil
}

func canonicalPublicShareFromVisible(share contract.Share, visible []tenant.RunMeta) string {
	for _, rm := range visible {
		if strings.EqualFold(strings.TrimSpace(rm.Visibility), contract.VisPublic) && contract.ValidShareID(strings.TrimSpace(rm.ShareID)) {
			return strings.TrimSpace(rm.ShareID)
		}
	}
	return share.ShareID
}

func (s *Server) lookupLastLookStepPluginDoc(
	ctx context.Context,
	p tenant.Principal,
	hasPrincipal bool,
	lookupIDs []string,
	authorSessionID string,
	checkAuthorPublic bool,
	now time.Time,
) (own stepPluginLookupResult, authorPub stepPluginLookupResult) {
	if hasPrincipal && p.OrgID != "" {
		for _, sid := range lookupIDs {
			if sid == "" {
				continue
			}
			if d, err := s.accounts.GetLastLookDocument(ctx, p, sid); err == nil {
				d = s.failStalePendingLastLookDoc(ctx, d, now)
				sc, hasSc := lastlookDocScore(d.SectionsJSON)
				own = stepPluginLookupResult{
					Found:        true,
					SessionID:    d.SessionID,
					Status:       d.Status,
					Verdict:      d.Verdict,
					Score:        sc,
					HasScore:     d.Status == tenant.LastLookStatusReady && hasSc,
					ErrorMessage: d.ErrorMessage,
					URL:          "/app/marketplace/lastlook/" + url.PathEscape(d.SessionID),
				}
				break
			}
		}
	}
	if checkAuthorPublic && authorSessionID != "" {
		if pub, err := s.accounts.GetPublicLastLookDocument(ctx, authorSessionID); err == nil && pub.Status == tenant.LastLookStatusReady {
			sc, hasSc := lastlookDocScore(pub.SectionsJSON)
			authorPub = stepPluginLookupResult{
				Found:     true,
				SessionID: pub.SessionID,
				Status:    pub.Status,
				Verdict:   pub.Verdict,
				Score:     sc,
				HasScore:  hasSc,
				URL:       lastlookSharePath(pub),
			}
		}
	}
	return own, authorPub
}

func (s *Server) lookupStepPluginDoc(
	ctx context.Context,
	p tenant.Principal,
	hasPrincipal bool,
	pluginID string,
	lookupIDs []string,
	authorSessionID string,
	checkAuthorPublic bool,
	now time.Time,
) (own stepPluginLookupResult, authorPub stepPluginLookupResult) {
	if pluginID == tenant.PluginLastLook {
		return s.lookupLastLookStepPluginDoc(ctx, p, hasPrincipal, lookupIDs, authorSessionID, checkAuthorPublic, now)
	}
	return s.lookupCommercialStepPluginDoc(ctx, p, hasPrincipal, pluginID, lookupIDs, authorSessionID, checkAuthorPublic, now)
}

func (s *Server) buildStepPluginsState(
	ctx context.Context,
	r *http.Request,
	share contract.Share,
	doc contract.StepDocument,
	hasPrincipal bool,
	principal tenant.Principal,
	sourceOrgID string,
	visible []tenant.RunMeta,
) stepPluginsBootstrap {
	now := time.Now().UTC()
	sourcePublic := strings.EqualFold(strings.TrimSpace(doc.Visibility), contract.VisPublic)
	sameOrg := hasPrincipal && principal.OrgID != "" && sourceOrgID != "" && principal.OrgID == sourceOrgID
	isExternal := !sameOrg

	authorSessionID := effectiveLastLookSessionID(doc.SessionID, doc.RunID)
	canonicalShareID := share.ShareID
	if isExternal && sourcePublic {
		canonicalShareID = canonicalPublicShareFromVisible(share, visible)
	}

	targetSessionID := authorSessionID
	var lookupIDs []string
	if isExternal {
		if sourcePublic {
			targetSessionID = tenant.ExternalSessionID(canonicalShareID)
			lookupIDs = append(lookupIDs, targetSessionID)
			if share.ShareID != canonicalShareID {
				lookupIDs = append(lookupIDs, tenant.ExternalSessionID(share.ShareID))
			}
		} else {
			targetSessionID = ""
		}
	} else {
		lookupIDs = []string{authorSessionID}
	}

	out := stepPluginsBootstrap{
		ShareID:         share.ShareID,
		RunID:           doc.RunID,
		Finalized:       doc.Finalized,
		SourcePublic:    sourcePublic,
		IsExternal:      isExternal,
		SignedIn:        hasPrincipal && principal.OrgID != "",
		BillingURL:      "/app/billing",
		TargetSessionID: targetSessionID,
	}
	if !out.SignedIn && sourcePublic {
		returnPath := "/s/" + url.PathEscape(share.ShareID) + "?open_plugins=1"
		out.SignInURL = "/auth/start?next=" + url.QueryEscape(returnPath)
	}

	var org tenant.Org
	hasOrg := false
	isEnterprise := false
	var subMap map[string]tenant.PluginSubscription
	if out.SignedIn && s.accounts != nil {
		if o, oerr := s.accounts.Org(ctx, principal.OrgID); oerr == nil {
			org = o
			hasOrg = true
			isEnterprise = org.EffectivePlanID() == "enterprise"
		}
		if subs, serr := s.accounts.ListOrgPluginSubscriptions(ctx, principal.OrgID); serr == nil {
			subMap = make(map[string]tenant.PluginSubscription, len(subs))
			for _, sb := range subs {
				subMap[strings.ToLower(strings.TrimSpace(sb.PluginID))] = sb
			}
		}
		if hasOrg {
			limit := org.PlanAICreditLimit()
			used := org.EffectiveAICreditsUsed(now)
			extra := org.ExtraAICredits()
			unlimited := limit == 0
			rem := 0
			if !unlimited {
				rem = org.TotalAICreditsRemaining(now)
			}
			out.Credits = &stepPluginsCreditsView{
				Remaining: rem,
				Limit:     limit,
				Used:      used,
				Extra:     extra,
				Unlimited: unlimited,
				PlanName:  s.effectivePlan(org).Name,
				ResetDate: nextAICreditResetDate(now),
				BYOKFree:  s.edition == "oss",
			}
		}
	}

	// Only expose step plugins when same-org signed in OR when step is public.
	if !sameOrg && !sourcePublic {
		return out
	}

	pluginIDs := s.stepPluginCatalogIDs()
	out.Plugins = make([]stepPluginView, 0, len(pluginIDs))

	for _, pid := range pluginIDs {
		spec, ok := s.plugins.Resolve(pid)
		if !ok || !spec.Available {
			continue
		}
		stdCost := tenant.PluginCreditCost(pid)
		if stdCost <= 0 {
			stdCost = 1
		}
		supportsDeep := tenant.SupportsDeepAnalysis(pid)
		deepCost := 0
		if supportsDeep {
			deepCost = tenant.PluginCreditCostForDepth(pid, tenant.AnalysisDepthDeep)
		}

		own, authorPub := s.lookupStepPluginDoc(
			ctx,
			principal,
			out.SignedIn,
			pid,
			lookupIDs,
			authorSessionID,
			isExternal && sourcePublic,
			now,
		)

		pv := stepPluginView{
			ID:             pid,
			Slug:           billing.PluginSlug(pid),
			Name:           spec.Name,
			Icon:           spec.Icon,
			Tagline:        spec.Tagline,
			Category:       spec.Category,
			CreditCost:     stdCost,
			DeepCreditCost: deepCost,
			SupportsDeep:   supportsDeep,
			SessionID:      targetSessionID,
			UsesOwnCredits: isExternal,
		}
		if own.Found {
			pv.SessionID = own.SessionID
			pv.Status = own.Status
			pv.Verdict = own.Verdict
			pv.Score = own.Score
			pv.HasScore = own.HasScore
			pv.ErrorMessage = own.ErrorMessage
			pv.URL = own.URL
			pv.Source = "own"
		}
		if authorPub.Found {
			pv.AuthorPublicURL = authorPub.URL
			pv.AuthorPublicVerdict = authorPub.Verdict
			pv.AuthorPublicScore = authorPub.Score
			pv.AuthorPublicHasScr = authorPub.HasScore
			if !own.Found {
				pv.Status = authorPub.Status
				pv.Verdict = authorPub.Verdict
				pv.Score = authorPub.Score
				pv.HasScore = authorPub.HasScore
				pv.URL = authorPub.URL
				pv.Source = "author_public"
			}
		}

		if pv.Status == tenant.LastLookStatusReady {
			pv.Tone = stepPluginReadyTone(pid, pv.Verdict, pv.Score, pv.HasScore)
		}

		if !out.SignedIn {
			pv.CanRun = false
			if !doc.Finalized {
				pv.BlockedReason = "Wait for this step to finish before running plugins."
			}
		} else if !doc.Finalized {
			pv.CanRun = false
			pv.BlockedReason = "Step is still running."
		} else if spec.EnterpriseOnly && !isEnterprise {
			pv.CanRun = false
			pv.RequiresEnterprise = true
			pv.BlockedReason = spec.Name + " requires an Enterprise Governance plan."
		} else {
			allowed := true
			reason := ""
			if isExternal {
				allowed, reason = s.accounts.IsExternalPluginReviewAllowed(ctx, principal.OrgID, pid, principal.Email, now)
			} else {
				// For same-org step viewer: respect org/team/squad disablement if a subscription row exists,
				// and allow running on-demand for first-party plugins even if not yet subscribed.
				if sub, exists := subMap[pid]; exists && sub.Active(now) {
					ownerEmail := doc.Owner
					if ownerEmail == "" {
						ownerEmail = principal.Email
					}
					allowed, reason = s.accounts.IsPluginEnabledForUser(ctx, principal.OrgID, pid, ownerEmail, now)
					if allowed && principal.Email != "" && !strings.EqualFold(principal.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, principal.OrgID, principal.Email) {
						allowed, reason = s.accounts.IsPluginEnabledForUser(ctx, principal.OrgID, pid, principal.Email, now)
					}
				} else {
					allowed, reason = s.accounts.IsExternalPluginReviewAllowed(ctx, principal.OrgID, pid, principal.Email, now)
				}
			}
			if !allowed {
				pv.CanRun = false
				pv.BlockedReason = nonEmptyStr(reason, "Disabled by your organization admin.")
			} else if s.edition != "oss" && hasOrg && org.AICreditsExhausted(now, stdCost) {
				pv.CanRun = false
				pv.OutOfCredits = true
				pv.BlockedReason = fmt.Sprintf("Out of AI credits (%d / %d used).", org.EffectiveAICreditsUsed(now), org.PlanAICreditLimit())
			} else {
				pv.CanRun = true
			}
		}

		out.Plugins = append(out.Plugins, pv)
	}
	return out
}

// stepPluginsStatus handles GET /s/{id}/plugins, returning plugin statuses and runnable
// options for step {id} from the caller's perspective (including cross-org external runs).
func (s *Server) stepPluginsStatus(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	share, email, canWrite, canManage, ok := s.permitWithAccess(w, r, id, false, false)
	if !ok {
		return
	}
	doc, err := s.stepDocumentResolvedWithOptions(r, share, email, canWrite, canManage, false)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	principal, hasPrincipal := s.optionalPrincipal(r)
	if hasPrincipal && !principal.Session && !principal.Has(tenant.ScopeUI) && !principal.Has(tenant.ScopeRead) {
		hasPrincipal = false
		principal = tenant.Principal{}
	}
	sourceOrgID := s.resolveSourceOrgForRun(r.Context(), share.RunID)
	var visible []tenant.RunMeta
	if !hasPrincipal || principal.OrgID != sourceOrgID {
		if strings.EqualFold(strings.TrimSpace(doc.Visibility), contract.VisPublic) {
			_, _, pubRuns, perr := s.resolveExternalPublicRuns(r.Context(), share)
			if perr == nil {
				visible = pubRuns
			}
		}
	}
	state := s.buildStepPluginsState(r.Context(), r, share, doc, hasPrincipal, principal, sourceOrgID, visible)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, state)
}

// stepPluginRequest handles POST /s/{id}/plugins/{plugin}/request, allowing either a viewer
// outside the step's organization (on public steps, billed strictly to the viewer's own org
// AI credits) or a same-org member to run any supported plugin on demand.
func (s *Server) stepPluginRequest(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	shareID := strings.TrimSpace(r.PathValue("id"))
	pluginID := billing.CanonicalPluginID(r.PathValue("plugin"))

	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		if !wantsJSON(r) && wantsHTML(r) {
			next := "/s/" + url.PathEscape(shareID) + "?open_plugins=1"
			if pluginID != "" {
				next += "&plugin=" + url.QueryEscape(billing.PluginSlug(pluginID))
			}
			http.Redirect(w, r, "/auth/start?next="+url.QueryEscape(next), http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusUnauthorized, "sign in required to run plugins with your credits")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}

	if !tenant.IsExternalStepPlugin(pluginID) {
		writeErr(w, http.StatusBadRequest, "unsupported plugin for step review")
		return
	}
	if !s.isCompiledStepPlugin(pluginID) {
		writeErr(w, http.StatusNotImplemented, "this plugin is available in 23step Cloud & Enterprise")
		return
	}

	share, _, _, _, permOK := s.permitWithAccess(w, r, shareID, false, false)
	if !permOK {
		return
	}

	var reqDepth string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			AnalysisDepth string `json:"analysis_depth"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		reqDepth = strings.TrimSpace(body.AnalysisDepth)
	} else {
		_ = r.ParseForm()
		reqDepth = strings.TrimSpace(r.FormValue("analysis_depth"))
	}
	if reqDepth == "" {
		reqDepth = strings.TrimSpace(r.URL.Query().Get("analysis_depth"))
	}

	ctx := r.Context()
	now := time.Now().UTC()
	sourceOrgID := s.resolveSourceOrgForRun(ctx, share.RunID)
	if sourceOrgID == "" {
		writeErr(w, http.StatusNotFound, "step not found")
		return
	}
	isExternal := p.OrgID != sourceOrgID

	var (
		targetSessionID string
		runs            []tenant.RunMeta
		ownerEmail      string
		visibility      string
		discoverability string
	)

	if isExternal {
		var canonicalShareID string
		var rerr error
		sourceOrgID, canonicalShareID, runs, rerr = s.resolveExternalPublicRuns(ctx, share)
		if rerr != nil {
			if errors.Is(rerr, tenant.ErrForbidden) {
				writeErr(w, http.StatusForbidden, "only public steps can be analyzed from outside the owning organization")
				return
			}
			writeErr(w, http.StatusNotFound, "step not found")
			return
		}
		allowed, reason := s.accounts.IsExternalPluginReviewAllowed(ctx, p.OrgID, pluginID, p.Email, now)
		if !allowed {
			writeErr(w, http.StatusForbidden, nonEmptyStr(reason, "plugin is not allowed for your organization"))
			return
		}
		targetSessionID = tenant.ExternalSessionID(canonicalShareID)
		ownerEmail = p.Email
		visibility = contract.VisPrivate
		discoverability = contract.DiscHidden
	} else {
		runMeta, rerr := s.accounts.GetRun(ctx, p, share.RunID)
		if rerr != nil {
			writeErr(w, http.StatusNotFound, "step not found")
			return
		}
		targetSessionID = effectiveLastLookSessionID(runMeta.SessionID, runMeta.ID)
		runs, rerr = s.accounts.SessionRuns(ctx, p, targetSessionID)
		if rerr != nil || len(runs) == 0 {
			runs = []tenant.RunMeta{runMeta}
		}
		grouped := tenant.GroupRunsIntoSessions(runs)
		var sg tenant.SessionGroup
		if len(grouped) > 0 {
			sg = grouped[0]
		}
		sub, serr := s.accounts.GetPluginSubscription(ctx, p.OrgID, pluginID)
		if serr == nil && sub.Active(now) {
			if en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pluginID, sg.OwnerEmail, now); !en {
				writeErr(w, http.StatusForbidden, nonEmptyStr(reason, "plugin is disabled"))
				return
			}
			if p.Email != "" && !strings.EqualFold(p.Email, sg.OwnerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
				if en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pluginID, p.Email, now); !en {
					writeErr(w, http.StatusForbidden, nonEmptyStr(reason, "plugin is disabled for your team or squad"))
					return
				}
			}
		} else {
			// Same-org user running an unsubscribed first-party plugin on demand:
			// reuse external-review allow semantics (still honors admin pause & Enterprise gate).
			if allowed, reason := s.accounts.IsExternalPluginReviewAllowed(ctx, p.OrgID, pluginID, p.Email, now); !allowed {
				writeErr(w, http.StatusForbidden, nonEmptyStr(reason, "plugin is disabled"))
				return
			}
		}
		ownerEmail = nonEmptyStr(sg.OwnerEmail, p.Email)
		visibility = nonEmptyStr(sg.Visibility, share.Visibility)
		discoverability = nonEmptyStr(sg.Discoverability, contract.DiscHidden)
	}

	// Resolve depth & verify AI credit balance strictly on the caller's org (p.OrgID).
	fallbackDepth := tenant.AnalysisDepthStandard
	if sub, serr := s.accounts.GetPluginSubscription(ctx, p.OrgID, pluginID); serr == nil && sub.Active(now) {
		fallbackDepth = sub.EffectiveAnalysisDepth()
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(pluginID, reqDepth, fallbackDepth)
	if s.edition != "oss" {
		if okCredits, creditMsg := s.checkOrgAICreditsForDepth(ctx, p.OrgID, pluginID, effectiveDepth, now); !okCredits {
			s.writePluginQuotaExceeded(w, r, pluginID, creditMsg)
			return
		}
	}

	// Ensure step/session is finalized before running.
	anyFinal := false
	for _, rm := range runs {
		if rm.Finalized {
			anyFinal = true
			break
		}
	}
	if !anyFinal {
		if man, okMan := (serverObjectReader{srv: s}).ReadManifest(ctx, share.RunID); !okMan || !man.Finalized {
			writeErr(w, http.StatusConflict, "step is still running; wait for it to finish before running plugins")
			return
		}
	}

	// Use external-review worker mode whenever cross-org OR when caller's org has no active subscription row.
	useExternalMode := isExternal
	if !useExternalMode {
		if sub, serr := s.accounts.GetPluginSubscription(ctx, p.OrgID, pluginID); serr != nil || !sub.Active(now) {
			useExternalMode = true
		}
	}

	s.queueAndDispatchStepPluginAsync(ctx, p, pluginID, effectiveDepth, targetSessionID, sourceOrgID, runs, ownerEmail, visibility, discoverability, useExternalMode)

	slug := billing.PluginSlug(pluginID)
	targetHref := "/app/marketplace/" + slug + "/" + url.PathEscape(targetSessionID)
	spec, _ := s.plugins.Resolve(pluginID)
	name := nonEmptyStr(spec.Name, pluginID)
	cost := tenant.PluginCreditCostForDepth(pluginID, effectiveDepth)
	msg := fmt.Sprintf("%s requested — ready soon. Live widgets will update automatically.", name)
	if isExternal {
		if s.edition == "oss" {
			msg = fmt.Sprintf("Running %s (BYOK) — ready soon.", name)
		} else {
			msg = fmt.Sprintf("Running %s with your credits (%s) — ready soon.", name, formatCreditCost(cost))
		}
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":          true,
			"plugin":      pluginID,
			"session_id":  targetSessionID,
			"status":      tenant.LastLookStatusQueued,
			"url":         targetHref,
			"external":    isExternal,
			"credit_cost": cost,
			"message":     msg,
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) queueAndDispatchStepPluginAsync(
	ctx context.Context,
	p tenant.Principal,
	pluginID, depth, targetSessionID, sourceOrgID string,
	runs []tenant.RunMeta,
	ownerEmail, visibility, discoverability string,
	useExternalDispatch bool,
) {
	now := time.Now().UTC()
	grouped := tenant.GroupRunsIntoSessions(runs)
	var sg tenant.SessionGroup
	if len(grouped) > 0 {
		sg = grouped[0]
	}
	s.upsertQueuedStepPluginDoc(ctx, p.OrgID, pluginID, targetSessionID, sg, len(runs), ownerEmail, visibility, discoverability)
	if s.live != nil {
		s.live.noteExternalPluginActivity(p.OrgID, pluginID, now)
	}
	s.notifyLive(p.OrgID, pluginID+"_queued", targetSessionID)

	orgID := p.OrgID
	requesterEmail := p.Email
	runsCopy := append([]tenant.RunMeta(nil), runs...)
	go func() {
		time.Sleep(80 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if s.mpEngine == nil {
			return
		}
		var (
			dispatched bool
			derr       error
		)
		if useExternalDispatch {
			_, dispatched, derr = s.mpEngine.DispatchExternalSession(bgCtx, marketplace.ExternalDispatchInput{
				SourceOrgID:      sourceOrgID,
				TargetOrgID:      orgID,
				TargetSessionID:  targetSessionID,
				RequestedByEmail: requesterEmail,
				TargetPlugin:     pluginID,
				AnalysisDepth:    depth,
				Runs:             runsCopy,
			})
		} else {
			_, dispatched, derr = s.mpEngine.DispatchSessionWithDepth(bgCtx, orgID, targetSessionID, marketplace.TriggerOnDemand, pluginID, depth, true)
		}
		if derr != nil || !dispatched {
			msg := "Plugin synthesis could not be dispatched."
			if derr != nil {
				log.Printf("step plugin dispatch (%s %s/%s): %v", pluginID, orgID, targetSessionID, derr)
				msg = "Failed to dispatch plugin synthesis: " + derr.Error()
			}
			s.markQueuedStepPluginFailed(bgCtx, orgID, pluginID, targetSessionID, sg, ownerEmail, visibility, discoverability, msg)
			s.notifyLive(orgID, pluginID+"_failed", targetSessionID)
		}
	}()
}

// handleExternalPluginGenerate handles POST /app/marketplace/{plugin}/{id}/generate
// when {id} is an external review key ("ext:<share_id>"), verifying the source step is
// still public, billing caller's org AI credits, and dispatching via DispatchExternalSession.
// Returns true if sessionID was an external review key (response already written).
func (s *Server) handleExternalPluginGenerate(w http.ResponseWriter, r *http.Request, p tenant.Principal, pluginID, sessionID string) bool {
	shareID, isExt := tenant.ParseExternalShareID(sessionID)
	if !isExt {
		return false
	}
	pluginID = billing.CanonicalPluginID(pluginID)
	if !tenant.IsExternalStepPlugin(pluginID) || !s.isCompiledStepPlugin(pluginID) {
		writeErr(w, http.StatusForbidden, "this plugin cannot be run on external shared steps")
		return true
	}
	ctx := r.Context()
	now := time.Now().UTC()

	share, err := s.shareByID(ctx, shareID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "source step not found")
		return true
	}
	sourceOrgID, _, publicRuns, rerr := s.resolveExternalPublicRuns(ctx, share)
	if rerr != nil {
		if errors.Is(rerr, tenant.ErrForbidden) {
			writeErr(w, http.StatusForbidden, "source step is no longer public")
			return true
		}
		writeErr(w, http.StatusNotFound, "source step not found")
		return true
	}
	if allowed, reason := s.accounts.IsExternalPluginReviewAllowed(ctx, p.OrgID, pluginID, p.Email, now); !allowed {
		writeErr(w, http.StatusForbidden, nonEmptyStr(reason, "plugin is disabled for your organization"))
		return true
	}

	fallbackDepth := tenant.AnalysisDepthStandard
	if sub, serr := s.accounts.GetPluginSubscription(ctx, p.OrgID, pluginID); serr == nil && sub.Active(now) {
		fallbackDepth = sub.EffectiveAnalysisDepth()
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(pluginID, parseRequestedAnalysisDepth(r), fallbackDepth)
	if s.edition != "oss" {
		if okCredits, creditMsg := s.checkOrgAICreditsForDepth(ctx, p.OrgID, pluginID, effectiveDepth, now); !okCredits {
			s.writePluginQuotaExceeded(w, r, pluginID, creditMsg)
			return true
		}
	}

	grouped := tenant.GroupRunsIntoSessions(publicRuns)
	var sg tenant.SessionGroup
	if len(grouped) > 0 {
		sg = grouped[0]
	}
	s.upsertQueuedStepPluginDoc(ctx, p.OrgID, pluginID, sessionID, sg, len(publicRuns), p.Email, contract.VisPrivate, contract.DiscHidden)
	if s.live != nil {
		s.live.noteExternalPluginActivity(p.OrgID, pluginID, now)
	}
	s.notifyLive(p.OrgID, pluginID+"_queued", sessionID)

	rev, dispatched, derr := s.mpEngine.DispatchExternalSession(ctx, marketplace.ExternalDispatchInput{
		SourceOrgID:      sourceOrgID,
		TargetOrgID:      p.OrgID,
		TargetSessionID:  sessionID,
		RequestedByEmail: p.Email,
		TargetPlugin:     pluginID,
		AnalysisDepth:    effectiveDepth,
		Runs:             publicRuns,
	})
	if derr != nil {
		s.markQueuedStepPluginFailed(ctx, p.OrgID, pluginID, sessionID, sg, p.Email, contract.VisPrivate, contract.DiscHidden, "Failed to dispatch synthesis: "+derr.Error())
		s.notifyLive(p.OrgID, pluginID+"_failed", sessionID)
		s.fail(w, derr)
		return true
	}
	if !dispatched {
		s.markQueuedStepPluginFailed(ctx, p.OrgID, pluginID, sessionID, sg, p.Email, contract.VisPrivate, contract.DiscHidden, "Synthesis could not be dispatched.")
		s.notifyLive(p.OrgID, pluginID+"_failed", sessionID)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		own, _ := s.lookupStepPluginDoc(ctx, p, true, pluginID, []string{sessionID}, "", false, time.Now().UTC())
		if own.Found && (own.Status == tenant.LastLookStatusReady || own.Status == tenant.LastLookStatusFailed) {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}

	slug := billing.PluginSlug(pluginID)
	targetHref := "/app/marketplace/" + slug + "/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		own, _ := s.lookupStepPluginDoc(ctx, p, true, pluginID, []string{sessionID}, "", false, time.Now().UTC())
		st := own.Status
		if st == "" {
			st = tenant.LastLookStatusQueued
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"session_id": sessionID,
			"revision":   rev,
			"status":     st,
			"url":        targetHref,
			"external":   true,
		})
		return true
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
	return true
}

func (s *Server) upsertQueuedStepPluginDoc(
	ctx context.Context,
	orgID, pluginID, sessionID string,
	sg tenant.SessionGroup,
	runCount int,
	ownerEmail, visibility, discoverability string,
) {
	if pluginID == tenant.PluginLastLook {
		_ = s.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			Status:          tenant.LastLookStatusQueued,
			Title:           sg.Title,
			OwnerEmail:      ownerEmail,
			Visibility:      visibility,
			Discoverability: discoverability,
			GitRepo:         sg.GitRepo,
			GitBranch:       sg.GitBranch,
			Harness:         sg.Harness,
			ModelName:       sg.Model,
			RunCount:        runCount,
		})
		return
	}
	s.upsertQueuedCommercialPluginDoc(ctx, orgID, pluginID, sessionID, sg, runCount, ownerEmail, visibility, discoverability)
}

func (s *Server) markQueuedStepPluginFailed(
	ctx context.Context,
	orgID, pluginID, sessionID string,
	sg tenant.SessionGroup,
	ownerEmail, visibility, discoverability, reason string,
) {
	if pluginID == tenant.PluginLastLook {
		_, _ = s.accounts.MarkQueuedLastLookFailed(ctx, orgID, sessionID, reason)
		return
	}
	s.markQueuedCommercialPluginFailed(ctx, orgID, pluginID, sessionID, sg, ownerEmail, visibility, discoverability, reason)
}
