//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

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
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
	"github.com/23Step/23step/server/ee/testforge"
)

func (s *Server) populateListedSessionsTestForge(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	tfSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginTestForge)
	if err != nil || !tfSub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	tfMap := s.accounts.TestForgeStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTestForge, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTestForge, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].TestForgeSubscribed = true
		sessions[i].TestForgeEnabled = ownerEn && callerAllowed
		sessions[i].TestForgeHref = "/app/marketplace/testforge/" + url.PathEscape(sid)
		if doc, found := tfMap[sid]; found {
			sessions[i].TestForgeStatus = doc.Status
			sessions[i].TestForgeScore = doc.Score
			sessions[i].TestForgeVerdict = doc.Verdict
			sessions[i].TestForgeE2ECount = doc.E2ECount
			sessions[i].TestForgeUnitCount = doc.UnitCount
		}
	}
}

func (s *Server) populateListedStepsTestForge(ctx context.Context, p tenant.Principal, rows []listedStep, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(rows) == 0 {
		return
	}
	tfSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginTestForge)
	if err != nil || !tfSub.Active(now) {
		return
	}
	sids := make([]string, 0, len(rows))
	for i := range rows {
		ssid := effectiveLastLookSessionID(rows[i].SessionID, rows[i].ID)
		rows[i].TestForgeSessionID = ssid
		if ssid != "" {
			sids = append(sids, ssid)
		}
	}
	tfMap := s.accounts.TestForgeStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTestForge, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range rows {
		ssid := rows[i].TestForgeSessionID
		if ssid == "" {
			continue
		}
		owner := strings.ToLower(strings.TrimSpace(rows[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTestForge, owner, now)
			ownerCache[owner] = ownerEn
		}
		rows[i].TestForgeSubscribed = true
		rows[i].TestForgeEnabled = ownerEn && callerAllowed
		rows[i].TestForgeHref = "/app/marketplace/testforge/" + url.PathEscape(ssid)
		if doc, found := tfMap[ssid]; found {
			rows[i].TestForgeStatus = doc.Status
			rows[i].TestForgeScore = doc.Score
			rows[i].TestForgeVerdict = doc.Verdict
		}
	}
}

func testforgeVerdictClass(verdict, status string) string {
	if status != tenant.TestForgeStatusReady {
		if status == tenant.TestForgeStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case strings.ToLower(testforge.VerdictReadyToCommit):
		return "is-safe"
	case strings.ToLower(testforge.VerdictManualGapsRemain):
		return "is-blocked"
	default:
		return "is-warn"
	}
}

func testforgeScoreTierClass(score int) string {
	if score >= 85 {
		return "is-safe"
	}
	if score >= 60 {
		return "is-warn"
	}
	return "is-blocked"
}

func testforgeSharePath(doc tenant.TestForgeDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/f/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/testforge/" + url.PathEscape(doc.SessionID)
}

func testforgeDocAllowsFrame(sectionsJSON, runID string, seq int) bool {
	if strings.TrimSpace(runID) == "" || seq < 1 {
		return false
	}
	var payload struct {
		VisualFlows []testforge.VisualFlowItem `json:"visual_flows"`
	}
	if err := json.Unmarshal([]byte(sectionsJSON), &payload); err != nil {
		return false
	}
	for _, vf := range payload.VisualFlows {
		if vf.RunID == runID && vf.Seq == seq {
			return true
		}
	}
	return false
}

func rewriteTestForgeVisualFlowURLs(tf *testforge.StructuredTestForge, doc tenant.TestForgeDocument, useShortShare bool) {
	if tf == nil || len(tf.VisualFlows) == 0 {
		return
	}
	prefix := "/app/marketplace/testforge/" + url.PathEscape(doc.SessionID)
	if useShortShare && strings.TrimSpace(doc.ShareID) != "" {
		prefix = "/f/" + url.PathEscape(strings.TrimSpace(doc.ShareID))
	}
	for i := range tf.VisualFlows {
		vf := &tf.VisualFlows[i]
		if vf.RunID == "" || vf.Seq < 1 {
			continue
		}
		vf.ThumbPath = fmt.Sprintf("%s/thumb/%s/%d", prefix, url.PathEscape(vf.RunID), vf.Seq)
		vf.FullPath = fmt.Sprintf("%s/frames/%s/%d", prefix, url.PathEscape(vf.RunID), vf.Seq)
	}
}

type testforgeFeedItem struct {
	tenant.TestForgeDocument
	Href           string
	ShareHref      string
	ShareURL       string
	SessionHref    string
	VerdictClass   string
	ScoreTierClass string
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

type testforgeFilterState struct {
	View            string
	Query           string
	Verdict         string
	Visibility      string
	Discoverability string
	Author          string
}

func (f testforgeFilterState) Href() string {
	v := url.Values{}
	if f.View != "" {
		v.Set("view", f.View)
	}
	if f.Query != "" {
		v.Set("q", f.Query)
	}
	if f.Verdict != "" {
		v.Set("verdict", f.Verdict)
	}
	if f.Visibility != "" {
		v.Set("visibility", f.Visibility)
	}
	if f.Discoverability != "" {
		v.Set("discoverability", f.Discoverability)
	}
	if f.Author != "" {
		v.Set("author", f.Author)
	}
	if len(v) == 0 {
		return "/app/marketplace/testforge"
	}
	return "/app/marketplace/testforge?" + v.Encode()
}

func (f testforgeFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f testforgeFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f testforgeFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f testforgeFilterState) WithoutQuery() string {
	f.Query = ""
	return f.Href()
}

func (f testforgeFilterState) WithoutVerdict() string {
	f.Verdict = ""
	return f.Href()
}

func (f testforgeFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f testforgeFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Verdict != "" || f.Visibility != "" || f.Discoverability != "" || f.Author != ""
}

func (f testforgeFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (testforgeFilterState{View: nextView}).Href()
}

func (s *Server) testforgeFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/testforge")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginTestForge)
	tfSub, hasSub := subMap[tenant.PluginTestForge]
	if !hasSub || !tfSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to TestForge in Session Marketplace to access this plugin")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	if s.mpEngine != nil {
		s.mpEngine.TriggerOrgScan(r.Context(), p.OrgID)
	}

	q := r.URL.Query()
	author := strings.TrimSpace(q.Get("author"))
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	switch view {
	case "squad", "team", "org", "mine":
	default:
		if author != "" && !strings.EqualFold(author, strings.TrimSpace(p.Email)) {
			view = "shared"
		} else {
			view = "mine"
		}
	}
	query := strings.TrimSpace(q.Get("q"))
	verdict := strings.TrimSpace(q.Get("verdict"))
	visibility := normalizeStepVisibilityFilter(q.Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(q.Get("discoverability"))
	isJSON := wantsJSON(r)
	wantCandidates := view == "mine" && query == "" && verdict == "" && visibility == "" && discoverability == "" && author == ""

	var docs []tenant.TestForgeDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, tenant.PluginTestForge, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListTestForgeDocuments(r.Context(), p, tenant.TestForgeFilter{
			View:            view,
			Query:           query,
			Verdict:         verdict,
			Visibility:      visibility,
			Discoverability: discoverability,
			Author:          author,
			Limit:           80,
			SummaryOnly:     !isJSON,
		})
		return lerr
	})
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	canManageOrg := subbar.CanManageOrg
	baseURL := strings.TrimRight(s.base(r), "/")

	items := make([]testforgeFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		shPath := testforgeSharePath(d)
		items = append(items, testforgeFeedItem{
			TestForgeDocument: d,
			Href:              "/app/marketplace/testforge/" + url.PathEscape(d.SessionID),
			ShareHref:         shPath,
			ShareURL:          baseURL + shPath,
			SessionHref:       tenant.SessionHrefForID(d.SessionID),
			VerdictClass:      testforgeVerdictClass(d.Verdict, d.Status),
			ScoreTierClass:    testforgeScoreTierClass(d.Score),
			RepoDisplay:       formatRepoBranch(d.GitRepo, d.GitBranch),
			UpdatedDisplay:    formatShortDate(d.UpdatedAt),
			CanManage:         callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, docSessionSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":    tfSub,
			"view":            view,
			"verdict":         verdict,
			"visibility":      visibility,
			"discoverability": discoverability,
			"documents":       docs,
			"candidates":      candidates,
		})
		return
	}

	authors := extras.authors
	filter := testforgeFilterState{
		View:            view,
		Query:           query,
		Verdict:         verdict,
		Visibility:      visibility,
		Discoverability: discoverability,
		Author:          author,
	}

	org := extras.org
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := testforgeFeedTmpl.Execute(w, map[string]any{
		"Org":             org,
		"PlanName":        s.effectivePlan(org).Name,
		"Subbar":          subbar,
		"View":            view,
		"Query":           query,
		"Verdict":         verdict,
		"Visibility":      visibility,
		"Discoverability": discoverability,
		"Author":          author,
		"Authors":         authors,
		"Filter":          filter,
		"Items":           items,
		"Candidates":      candidates,
		"Notice":          marketplaceNoticeText(q.Get("sub")),
		"Header":          s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("testforge feed page: %v", err)
	}
}

func (s *Server) testforgeSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/testforge/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "testforge_settings")
	tfSub, hasSub := subMap[tenant.PluginTestForge]
	if !hasSub || !tfSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to TestForge in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginTestForge, tfSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginTestForge, p.Email, now)

	if wantsJSON(r) {
		effDepth := tfSub.EffectiveAnalysisDepth()
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     tfSub,
			"org_enabled":      tfSub.Enabled,
			"trigger_mode":     tfSub.TriggerMode,
			"analysis_depth":   effDepth,
			"credit_cost":      tenant.PluginCreditCostForDepth(tenant.PluginTestForge, effDepth),
			"can_manage_org":   canManageOrg,
			"is_team_admin":    isTeamAdmin,
			"teams":            teamsView,
			"squads":           squadsView,
			"effective_for_me": effMe,
			"blocked_reason":   blockedReason,
		})
		return
	}

	org, _ := s.accounts.Org(r.Context(), p.OrgID)
	effDepth := tfSub.EffectiveAnalysisDepth()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := testforgeSettingsTmpl.Execute(w, map[string]any{
		"Org":                org,
		"PlanName":           s.effectivePlan(org).Name,
		"Subbar":             subbar,
		"Sub":                tfSub,
		"TriggerModeLabel":   triggerModeLabel(tfSub.TriggerMode),
		"AnalysisDepth":      effDepth,
		"AnalysisDepthLabel": analysisDepthLabel(effDepth),
		"StandardCredits":    tenant.PluginCreditCost(tenant.PluginTestForge),
		"DeepCredits":        tenant.PluginCreditCostForDepth(tenant.PluginTestForge, tenant.AnalysisDepthDeep),
		"CanManageOrg":       canManageOrg,
		"IsTeamAdmin":        isTeamAdmin,
		"Teams":              teamsView,
		"Squads":             squadsView,
		"EffectiveForMe":     effMe,
		"BlockedReason":      blockedReason,
		"Notice":             marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":             s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("testforge settings page: %v", err)
	}
}

func (s *Server) resolveTestForgeDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.TestForgeDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetTestForgeDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginTestForge)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to TestForge in Session Marketplace")
				}
				return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This TestForge suite is not shared with you")
			}
			return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicTestForgeDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginTestForge); serr == nil && sub.Active(now) {
				sameOrg = true
			}
		}
		return pubDoc, p, hasPrincipal, sameOrg, true
	}

	if !hasPrincipal {
		if s.sessionEmail(r) != "" {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This TestForge suite is not shared with you")
			}
			return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this TestForge suite")
			return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginTestForge)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to TestForge in Session Marketplace")
		}
		return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.TestForgeDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This TestForge suite is not shared with you")
		}
		return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginTestForge, id, now); lazyOK {
		if got, gerr := s.accounts.GetTestForgeDocument(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginTestForge, quotaMsg)
		return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.TestForgeDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) testforgeDocPage(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.PathValue("id"))
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".spec.ts"):
		format = "playwright"
		id = strings.TrimSuffix(raw, ".spec.ts")
	case strings.HasSuffix(raw, ".cy.ts"):
		format = "cypress"
		id = strings.TrimSuffix(raw, ".cy.ts")
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveTestForgeDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var tf testforge.StructuredTestForge
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &tf)
	useShort := strings.HasPrefix(r.URL.Path, "/f/")
	rewriteTestForgeVisualFlowURLs(&tf, doc, useShort)
	diagramSVG := template.HTML(testforge.RenderDiagramSVG(tf.Diagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := testforgeSharePath(doc)
	shareURL := strings.TrimRight(s.base(r), "/") + shPath
	collab, hyd := s.collabForTestForge(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"document":        doc,
			"structured":      tf,
			"share_url":       shareURL,
			"can_manage":      canManage,
			"tasks":           hyd.Tasks,
			"open_task_count": hyd.OpenTaskCount,
			"done_task_count": hyd.DoneTaskCount,
			"comments":        hyd.Comments,
		})
		return
	case "md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, doc.Markdown)
		return
	case "playwright":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, doc.PlaywrightSpec)
		return
	case "cypress":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, doc.CypressSpec)
		return
	}

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginTestForge)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	defaultDepth := tenant.AnalysisDepthStandard
	if subbar.CurrentPlugin != nil {
		defaultDepth = subbar.CurrentPlugin.EffectiveAnalysisDepth()
	}
	altDepth := tenant.AnalysisDepthDeep
	if defaultDepth == tenant.AnalysisDepthDeep {
		altDepth = tenant.AnalysisDepthStandard
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := testforgeDocTmpl.Execute(w, map[string]any{
		"SEOHead":             buildPluginDocSEO(w, doc.Visibility, doc.Title, "TestForge", doc.Verdict, shareURL),
		"Org":                 org,
		"PlanName":            planName,
		"ShowSubbar":          inSameOrg && sameOrgSub,
		"InSameOrg":           inSameOrg,
		"CanManage":           canManage,
		"Subbar":              subbar,
		"Collab":              collab,
		"Doc":                 doc,
		"DocIsDeep":           s.isDeepVertexModel(doc.VertexModel),
		"DefaultDepth":        defaultDepth,
		"DefaultDepthCredits": tenant.PluginCreditCostForDepth(tenant.PluginTestForge, defaultDepth),
		"AltDepth":            altDepth,
		"AltDepthCredits":     tenant.PluginCreditCostForDepth(tenant.PluginTestForge, altDepth),
		"TF":                  tf,
		"DiagramSVG":          diagramSVG,
		"VerdictClass":        testforgeVerdictClass(doc.Verdict, doc.Status),
		"ScoreTierClass":      testforgeScoreTierClass(doc.Score),
		"RepoDisplay":         formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":            shareURL,
		"SessionHref":         tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":        "/app/marketplace/testforge/" + url.PathEscape(doc.SessionID) + "/generate",
		"Header":              s.publicPluginHeader(r, headerSection, tenant.PluginTestForge, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("testforge doc page: %v", err)
	}
}

func (s *Server) patchTestForgeDoc(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	email := s.uiEmail(r)
	p, ok := s.optionalPrincipal(r)
	if email == "" && !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	var body struct {
		Visibility      string `json:"visibility"`
		Discoverability string `json:"discoverability"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Visibility = strings.ToLower(strings.TrimSpace(body.Visibility))
	body.Discoverability = strings.ToLower(strings.TrimSpace(body.Discoverability))
	if body.Visibility == "" && body.Discoverability == "" {
		writeErr(w, http.StatusBadRequest, "visibility or discoverability is required")
		return
	}
	if body.Visibility != "" && !contract.ValidVisibility(body.Visibility) {
		writeErr(w, http.StatusBadRequest, "visibility must be private, squad, team, org, or public")
		return
	}
	if body.Discoverability != "" && !contract.ValidDiscoverability(body.Discoverability) {
		writeErr(w, http.StatusBadRequest, "discoverability must be hidden, squad, team, or org")
		return
	}

	updated, err := s.accounts.SetTestForgeAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrScope):
			writeErr(w, http.StatusBadRequest, "discoverability cannot exceed visibility")
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, tenant.ErrNotFound):
			writeErr(w, http.StatusNotFound, "not found")
		default:
			s.fail(w, err)
		}
		return
	}

	s.notifyLive(p.OrgID, "testforge_updated", updated.SessionID)
	shPath := testforgeSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"testforge_url":   baseURL + "/app/marketplace/testforge/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func (s *Server) testforgeDocThumb(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveTestForgeDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !testforgeDocAllowsFrame(doc.SectionsJSON, runID, seq) {
		http.NotFound(w, r)
		return
	}
	if tenant.IsExternalSessionID(doc.SessionID) && !s.isExternalRunStillPublic(r.Context(), runID) {
		http.NotFound(w, r)
		return
	}
	body, mimeType, err := s.ensureFrameThumb(r.Context(), runID, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if mimeType == "" {
		mimeType = contract.ThumbContentType
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = w.Write(body)
}

func (s *Server) testforgeDocFrame(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveTestForgeDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !testforgeDocAllowsFrame(doc.SectionsJSON, runID, seq) {
		http.NotFound(w, r)
		return
	}
	if tenant.IsExternalSessionID(doc.SessionID) && !s.isExternalRunStillPublic(r.Context(), runID) {
		http.NotFound(w, r)
		return
	}
	rc, err := s.openFrameResolved(r.Context(), runID, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", contract.ImageContentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = io.Copy(w, rc)
}

func (s *Server) checkTestForgeRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTestForge, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTestForge, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) testforgeRequestOnDemand(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	var sessionID, runID, reqDepth string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			SessionID     string `json:"session_id"`
			RunID         string `json:"run_id"`
			AnalysisDepth string `json:"analysis_depth"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		sessionID = strings.TrimSpace(body.SessionID)
		runID = strings.TrimSpace(body.RunID)
		reqDepth = strings.TrimSpace(body.AnalysisDepth)
	} else {
		_ = r.ParseForm()
		sessionID = strings.TrimSpace(r.FormValue("session_id"))
		runID = strings.TrimSpace(r.FormValue("run_id"))
		reqDepth = strings.TrimSpace(r.FormValue("analysis_depth"))
	}
	if reqDepth == "" {
		reqDepth = strings.TrimSpace(r.URL.Query().Get("analysis_depth"))
	}

	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginTestForge)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "TestForge subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginTestForge, reqDepth, sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginTestForge, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginTestForge, creditMsg)
		return
	}

	if sessionID == "" && runID != "" {
		rm, rerr := s.accounts.GetRun(r.Context(), p, runID)
		if rerr != nil {
			writeErr(w, http.StatusNotFound, "run not found")
			return
		}
		sessionID = effectiveLastLookSessionID(rm.SessionID, rm.ID)
	} else {
		sessionID = effectiveLastLookSessionID(sessionID, runID)
	}
	if sessionID == "" {
		writeErr(w, http.StatusBadRequest, "session_id or run_id is required")
		return
	}

	runs, err := s.accounts.SessionRuns(r.Context(), p, sessionID)
	if err != nil || len(runs) == 0 {
		writeErr(w, http.StatusNotFound, "session not found")
		return
	}
	grouped := tenant.GroupRunsIntoSessions(runs)
	var sg tenant.SessionGroup
	if len(grouped) > 0 {
		sg = grouped[0]
	}
	if allowed, reason := s.checkTestForgeRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertTestForgeDocument(r.Context(), tenant.TestForgeDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.TestForgeStatusQueued,
		Title:           sg.Title,
		OwnerEmail:      sg.OwnerEmail,
		Visibility:      sg.Visibility,
		Discoverability: sg.Discoverability,
		GitRepo:         sg.GitRepo,
		GitBranch:       sg.GitBranch,
		Harness:         sg.Harness,
		ModelName:       sg.Model,
		RunCount:        len(runs),
	})
	s.notifyLive(p.OrgID, "testforge_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	depthCopy := effectiveDepth
	go func() {
		time.Sleep(100 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionWithDepth(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginTestForge, depthCopy, true)
		}
	}()

	targetHref := "/app/marketplace/testforge/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.TestForgeStatusQueued,
			"url":        targetHref,
			"message":    "TestForge suite synthesis requested — ready momentarily.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) testforgeGenerateNow(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginTestForge, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginTestForge)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "TestForge subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginTestForge, parseRequestedAnalysisDepth(r), sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginTestForge, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginTestForge, creditMsg)
		return
	}

	runs, err := s.accounts.SessionRuns(r.Context(), p, sessionID)
	if err != nil || len(runs) == 0 {
		writeErr(w, http.StatusNotFound, "session not found")
		return
	}
	grouped := tenant.GroupRunsIntoSessions(runs)
	var sg tenant.SessionGroup
	if len(grouped) > 0 {
		sg = grouped[0]
	}
	if allowed, reason := s.checkTestForgeRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertTestForgeDocument(r.Context(), tenant.TestForgeDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.TestForgeStatusQueued,
		Title:           sg.Title,
		OwnerEmail:      sg.OwnerEmail,
		Visibility:      sg.Visibility,
		Discoverability: sg.Discoverability,
		GitRepo:         sg.GitRepo,
		GitBranch:       sg.GitBranch,
		Harness:         sg.Harness,
		ModelName:       sg.Model,
		RunCount:        len(runs),
	})
	s.notifyLive(p.OrgID, "testforge_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionWithDepth(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginTestForge, effectiveDepth, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetTestForgeDocument(r.Context(), p, sessionID); derr == nil {
			if doc.Status == tenant.TestForgeStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/testforge/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetTestForgeDocument(r.Context(), p, sessionID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"session_id": sessionID,
			"revision":   rev,
			"status":     doc.Status,
			"score":      doc.Score,
			"url":        targetHref,
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

var testforgeFuncs = template.FuncMap{
	"upper": strings.ToUpper,
	"add1":  func(i int) int { return i + 1 },
	"pillarPct": func(score, max int) int {
		if max <= 0 {
			return 0
		}
		pct := (score * 100) / max
		if pct > 100 {
			return 100
		}
		if pct < 0 {
			return 0
		}
		return pct
	},
}

const testforgeInteractiveScript = `<script>
(function () {
  function copyText(txt, onDone) {
    if (!txt) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(txt).then(onDone).catch(function () {});
      return;
    }
    var ta = document.createElement("textarea");
    ta.value = txt;
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand("copy"); onDone(); } catch (e) {}
    document.body.removeChild(ta);
  }

  function wireCopyRaw(btnId, srcId, label) {
    var btn = document.getElementById(btnId);
    var src = document.getElementById(srcId);
    if (!btn || !src) return;
    btn.addEventListener("click", function () {
      var orig = btn.getAttribute("data-orig") || btn.textContent || label;
      btn.setAttribute("data-orig", orig);
      copyText(src.value || src.textContent || "", function () {
        btn.textContent = "Copied!";
        setTimeout(function () { btn.textContent = orig; }, 1700);
      });
    });
  }
  wireCopyRaw("copy-tf-playwright-btn", "tf-raw-playwright", "Copy Playwright");
  wireCopyRaw("copy-tf-cypress-btn", "tf-raw-cypress", "Copy Cypress");
  wireCopyRaw("copy-tf-unit-btn", "tf-raw-unit", "Copy Unit Suite");
  wireCopyRaw("copy-tf-md-btn", "tf-raw-markdown", "Copy Markdown");

  document.querySelectorAll(".js-copy-snippet").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var targetId = btn.getAttribute("data-copy-target");
      var el = targetId ? document.getElementById(targetId) : null;
      var txt = el ? (el.value || el.textContent || "") : (btn.getAttribute("data-copy-text") || "");
      var orig = btn.getAttribute("data-orig") || btn.textContent;
      btn.setAttribute("data-orig", orig);
      copyText(txt.trim(), function () {
        btn.textContent = "Copied!";
        setTimeout(function () { btn.textContent = orig; }, 1600);
      });
    });
  });

  // Visibility & Discoverability PATCH controls (data-testforge-access)
  function visRank(v) {
    if (v === "squad") return 1;
    if (v === "team") return 2;
    if (v === "org") return 3;
    if (v === "public") return 4;
    return 0;
  }
  function discRank(d) {
    if (d === "squad") return 1;
    if (d === "team") return 2;
    if (d === "org") return 3;
    return 0;
  }
  function clampDisc(v, d) {
    var vr = visRank(v);
    if (discRank(d) <= vr) return d || "hidden";
    if (vr === 2) return "team";
    if (vr === 1) return "squad";
    return "hidden";
  }
  function syncDiscOptions(v, dSel) {
    if (!dSel) return;
    var vr = visRank(v);
    for (var i = 0; i < dSel.options.length; i++) {
      dSel.options[i].disabled = discRank(dSel.options[i].value) > vr;
    }
    var clamped = clampDisc(v, dSel.value);
    if (dSel.value !== clamped) dSel.value = clamped;
  }
  document.querySelectorAll("[data-testforge-access]").forEach(function (box) {
    var sid = box.getAttribute("data-testforge-access") || "";
    var vSel = box.querySelector(".js-testforge-vis");
    var dSel = box.querySelector(".js-testforge-disc");
    var noteEl = box.querySelector("[data-testforge-access-status]");
    var cardOrHero = box.closest ? (box.closest(".mp-lastlook-card") || box.closest(".lastlook-hero") || box.parentElement) : box.parentElement;
    if (vSel) vSel.setAttribute("data-prev", vSel.value);
    if (dSel) {
      syncDiscOptions(vSel ? vSel.value : "private", dSel);
      dSel.setAttribute("data-prev", dSel.value);
    }
    function flash(text, isErr) {
      if (!noteEl) return;
      noteEl.textContent = text;
      noteEl.hidden = false;
      noteEl.classList.toggle("is-err", !!isErr);
      clearTimeout(noteEl._t);
      noteEl._t = setTimeout(function () { noteEl.hidden = true; }, 2000);
    }
    function sendPatch(payload) {
      fetch("/app/marketplace/testforge/" + encodeURIComponent(sid), {
        method: "PATCH",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify(payload)
      }).then(function (r) {
        if (!r.ok) throw new Error("status " + r.status);
        return r.json();
      }).then(function (resp) {
        if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
          window.__step23SoftNav.clearCache();
        }
        var nv = resp.visibility || (vSel ? vSel.value : "private");
        var nd = resp.discoverability || (dSel ? dSel.value : "hidden");
        if (vSel) { vSel.value = nv; vSel.setAttribute("data-prev", nv); }
        if (dSel) { syncDiscOptions(nv, dSel); dSel.value = nd; dSel.setAttribute("data-prev", nd); }
        if (cardOrHero) {
          var vc = cardOrHero.querySelector("[data-testforge-vis-chip]");
          if (vc) { vc.textContent = nv; vc.className = "chip chip-vis chip-vis-" + nv; }
          var dc = cardOrHero.querySelector("[data-testforge-disc-chip]");
          if (dc) { dc.textContent = nd; }
          if (resp.share_url) {
            cardOrHero.querySelectorAll(".js-copy-lastlook-link").forEach(function (b) {
              b.setAttribute("data-share-url", resp.share_url);
            });
          }
        }
        flash("Saved", false);
      }).catch(function () {
        var pv = vSel ? (vSel.getAttribute("data-prev") || "private") : "private";
        if (vSel) vSel.value = pv;
        if (dSel) { dSel.value = dSel.getAttribute("data-prev") || "hidden"; syncDiscOptions(pv, dSel); }
        flash("Failed", true);
      });
    }
    if (vSel) vSel.addEventListener("change", function () { syncDiscOptions(vSel.value, dSel); sendPatch({visibility: vSel.value}); });
    if (dSel) dSel.addEventListener("change", function () { sendPatch({discoverability: dSel.value}); });
  });

  // Section 1: Interactive Coverage Readiness Simulator
  var simBox = document.querySelector("[data-tf-sim]");
  if (simBox) {
    var baseScore = Number(simBox.getAttribute("data-base-score") || "0");
    var outAssertions = simBox.querySelector("[data-sim-assertions]");
    var outFiles = simBox.querySelector("[data-sim-files]");
    var outScore = simBox.querySelector("[data-sim-score]");
    var checks = simBox.querySelectorAll("[data-tf-sim-check]");
    function recalcTFSim() {
      var assertions = 0, files = 0, bonus = 0, uncheckedPenalty = 0;
      checks.forEach(function (cb) {
        var a = Number(cb.getAttribute("data-assertions") || "0");
        var f = Number(cb.getAttribute("data-files") || "0");
        var b = Number(cb.getAttribute("data-bonus") || "0");
        var defOn = cb.getAttribute("data-default-on") === "true";
        if (cb.checked) {
          assertions += a;
          files += f;
          if (!defOn) bonus += b;
        } else if (defOn) {
          uncheckedPenalty += b;
        }
      });
      var projScore = Math.max(15, Math.min(100, baseScore + bonus - uncheckedPenalty));
      if (outAssertions) outAssertions.textContent = assertions + " assertions";
      if (outFiles) outFiles.textContent = files + " target(s)";
      if (outScore) outScore.textContent = projScore + " / 100";
    }
    checks.forEach(function (cb) { cb.addEventListener("change", recalcTFSim); });
    recalcTFSim();
  }

  // Section 2: Playwright <-> Cypress live E2E framework switcher
  var fwBtns = document.querySelectorAll("[data-tf-fw-btn]");
  fwBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var fw = btn.getAttribute("data-tf-fw-btn") || "playwright";
      fwBtns.forEach(function (b) {
        var on = b === btn;
        b.classList.toggle("is-on", on);
        b.setAttribute("aria-selected", on ? "true" : "false");
      });
      document.querySelectorAll("[data-tf-fw-pane]").forEach(function (pane) {
        pane.hidden = pane.getAttribute("data-tf-fw-pane") !== fw;
      });
    });
  });

  // Section 3: Unit test category filter
  var unitBtns = document.querySelectorAll("[data-tf-unit-filter]");
  unitBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var cat = btn.getAttribute("data-tf-unit-filter") || "all";
      unitBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-tf-unit-card]").forEach(function (card) {
        var c = card.getAttribute("data-tf-unit-card") || "";
        card.hidden = !(cat === "all" || c === cat);
      });
    });
  });

  // Section 5: Visual flow lightbox preview
  var lb = document.getElementById("tf-visual-lightbox");
  var lbImg = document.getElementById("tf-visual-lightbox-img");
  var lbCap = document.getElementById("tf-visual-lightbox-cap");
  document.querySelectorAll("[data-tf-open-frame]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      if (!lb || !lbImg) return;
      lbImg.src = btn.getAttribute("data-tf-open-frame") || "";
      if (lbCap) lbCap.textContent = btn.getAttribute("data-tf-caption") || "";
      lb.hidden = false;
    });
  });
  if (lb) {
    lb.addEventListener("click", function (ev) {
      if (ev.target === lb || ev.target.hasAttribute("data-tf-close-lb")) {
        lb.hidden = true;
      }
    });
  }

  // Section 6: Diagram zoom controls
  var diagWrap = document.querySelector("[data-tf-diagram-wrap]");
  var zoomBtns = document.querySelectorAll("[data-tf-zoom]");
  zoomBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var scale = btn.getAttribute("data-tf-zoom") || "1";
      zoomBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      if (diagWrap) {
        var svg = diagWrap.querySelector("svg");
        if (svg) svg.style.transform = scale === "1" ? "" : ("scale(" + scale + ")");
      }
    });
  });

  // Section 8: Mutated file coverage filter
  var covBtns = document.querySelectorAll("[data-tf-cov-filter]");
  covBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var tier = btn.getAttribute("data-tf-cov-filter") || "all";
      covBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("tr[data-tf-cov-row]").forEach(function (row) {
        var t = row.getAttribute("data-tf-cov-row") || "";
        row.hidden = !(tier === "all" || t === tier);
      });
    });
  });
})();
</script>`

var testforgeFeedTmpl = template.Must(template.New("testforge_feed").Funcs(testforgeFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>TestForge · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>TestForge Suites</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">{{if eq .View "squad"}}Shared TestForge E2E and regression suites listed in your squads{{else if eq .View "team"}}Shared TestForge E2E and regression suites listed in your teams{{else if eq .View "org"}}Shared TestForge E2E and regression suites listed across your organization{{else if eq .View "shared"}}Shared TestForge suites recorded by {{.Author}}{{else}}Runnable Playwright &amp; Cypress E2E specs plus targeted unit and failure-grounded regression suites synthesized from completed 23step sessions.{{end}}</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="TestForge feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form id="testforge-filter-form" class="steps-search" method="GET" action="/app/marketplace/testforge" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search TestForge suites by title, Playwright/Cypress route, unit test, stack, repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Verdict}} is-active{{end}}" title="Filter by TestForge coverage readiness verdict"><span class="facet-kicker">Verdict</span><select name="verdict" data-lastlook-autosubmit="1" aria-label="Verdict"><option value=""{{if not .Verdict}} selected{{end}}>Any verdict</option><option value="Ready to Commit"{{if eq .Verdict "Ready to Commit"}} selected{{end}}>Ready to Commit (85+)</option><option value="Needs Edge Assertions"{{if eq .Verdict "Needs Edge Assertions"}} selected{{end}}>Needs Edge Assertions (60–84)</option><option value="Manual Gaps Remain"{{if eq .Verdict "Manual Gaps Remain"}} selected{{end}}>Manual Gaps Remain (&lt;60)</option></select></label>
      <label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility)"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="testforge-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
      <datalist id="testforge-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
    </div>
  </form>
  {{if .Filter.HasActiveFilters}}
  <div class="active-filter-strip">
    <div class="active-filter-pills">
      {{if .Query}}<a class="active-pill" href="{{.Filter.WithoutQuery}}"><span>Query: {{.Query}}</span><i aria-hidden="true">×</i></a>{{end}}
      {{if .Verdict}}<a class="active-pill" href="{{.Filter.WithoutVerdict}}"><span>Verdict: {{.Verdict}}</span><i aria-hidden="true">×</i></a>{{end}}
      {{if .Visibility}}<a class="active-pill" href="{{.Filter.WithVisibility .Visibility}}"><span>Access: {{.Visibility}}</span><i aria-hidden="true">×</i></a>{{end}}
      {{if .Discoverability}}<a class="active-pill" href="{{.Filter.WithDiscoverability .Discoverability}}"><span>Listed: {{.Discoverability}}</span><i aria-hidden="true">×</i></a>{{end}}
      {{if .Author}}<a class="active-pill" href="{{.Filter.WithoutAuthor}}"><span>Author: {{.Author}}</span><i aria-hidden="true">×</i></a>{{end}}
    </div>
  </div>
  {{end}}
</section>

{{if .Candidates}}
<section class="card mp-candidates-card">
  <div class="mp-candidates-head">
    <strong>Completed sessions ready for TestForge</strong>
    <span class="muted">Synthesize runnable Playwright, Cypress, and unit regression suites on demand from your 7-day completed-session stream</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/testforge/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs testforge-trigger-btn" type="submit" title="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)" data-plugin-tip="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs plus unit and failure-grounded regression tests (0–100)">🧪 Forge Tests</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No TestForge suites generated yet</h2>
  <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>🧪 TestForge</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">🧪 {{.Score}}/100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Synthesis failed{{else}}⟳ Forging tests…{{end}}</span>
          {{if gt .E2ECount 0}}<span class="chip testforge-chip-e2e">{{.E2ECount}} E2E spec{{if ne .E2ECount 1}}s{{end}}</span>{{end}}
          {{if gt .UnitCount 0}}<span class="chip">{{.UnitCount}} unit/reg case{{if ne .UnitCount 1}}s{{end}}</span>{{end}}
          {{if gt .RegressionCount 0}}<span class="chip chip-must-read">{{.RegressionCount}} failure regression{{if ne .RegressionCount 1}}s{{end}}</span>{{end}}
          {{if .PrimaryStack}}<span class="chip">{{.PrimaryStack}}</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <a class="chip chip-vis chip-vis-{{.Visibility}}" data-testforge-vis-chip href="{{$.Filter.WithVisibility .Visibility}}">{{.Visibility}}</a>
          <a class="chip chip-disc" data-testforge-disc-chip href="{{$.Filter.WithDiscoverability .Discoverability}}">{{.Discoverability}}</a>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-testforge-access="{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="TestForge link access (Visibility)">
            <span class="ctrl-label">Visibility</span>
            <select class="js-testforge-vis" aria-label="TestForge visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="TestForge feed listing (Discoverability)">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-testforge-disc" aria-label="TestForge discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-testforge-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable TestForge suite URL" data-plugin-tip="Copy Link — Copy shareable TestForge suite URL">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="TestForge Suite — Open runnable Playwright &amp; Cypress E2E specs plus unit and failure regression tests" data-plugin-tip="TestForge Suite — Open runnable Playwright &amp; Cypress E2E specs plus unit and failure regression tests">Open Test Suite →</a>
        <a class="ghost btn btn-xs" href="{{.SessionHref}}" title="Source Session — Open recorded 23step session runs and timeline" data-plugin-tip="Source Session — Open recorded 23step session runs and timeline">Session</a>
      </div>
    </div>
    {{if .TLDR}}<p class="mp-lastlook-tldr">{{.TLDR}}</p>{{end}}
    <p class="muted mp-lastlook-meta"><code>{{.SessionID}}</code> · {{.OwnerEmail}} · r{{.SessionRevision}} · {{.RunCount}} run(s) · {{.StepCount}} steps · {{.UpdatedDisplay}}</p>
  </li>
  {{end}}
</ul>
{{end}}
</main>
`+marketplaceModalScript+testforgeInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var testforgeDocTmpl = template.Must(template.New("testforge_doc").Funcs(testforgeFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · TestForge Suite</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero testforge-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/testforge">← All TestForge Suites</a> · {{else}}<span>🧪 23step TestForge Suite · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">🧪 {{.Doc.Score}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Synthesis failed{{else}}⟳ Synthesizing E2E &amp; unit suites…{{end}}</span>
        {{if .Doc.PrimaryStack}}<span class="chip testforge-chip-e2e">{{.Doc.PrimaryStack}}</span>{{end}}
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        {{if .Doc.Harness}}<span class="chip chip-harness">{{.Doc.Harness}}</span>{{end}}
        {{if .Doc.ModelName}}<span class="chip chip-model">{{.Doc.ModelName}}</span>{{end}}
        <span class="chip">{{.Doc.RunCount}} run(s) · {{.Doc.StepCount}} steps</span>
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}" data-testforge-vis-chip>{{.Doc.Visibility}}</span>
        <span class="chip chip-disc" data-testforge-disc-chip>{{.Doc.Discoverability}}</span>
      </div>
      <h1 style="margin:0">{{.Doc.Title}}</h1>
      {{if .TF.VerdictReason}}<p class="lastlook-verdict-reason">{{.TF.VerdictReason}}</p>{{end}}
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-testforge-access="{{.Doc.SessionID}}">
        <label class="ctrl-pill ctrl-pill-sm" title="TestForge link access (Visibility)">
          <span class="ctrl-label">Visibility</span>
          <select id="testforge-visibility" class="js-testforge-vis" aria-label="TestForge visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm" title="TestForge feed listing (Discoverability)">
          <span class="ctrl-label">Discoverability</span>
          <select id="testforge-discoverability" class="js-testforge-disc" aria-label="TestForge discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-testforge-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" id="copy-tf-playwright-btn" class="ghost btn btn-sm" title="Copy Playwright — Copy runnable Playwright (.spec.ts) end-to-end test file" data-plugin-tip="Copy Playwright — Copy runnable Playwright (.spec.ts) end-to-end test file">Copy Playwright</button>
      <button type="button" id="copy-tf-cypress-btn" class="ghost btn btn-sm" title="Copy Cypress — Copy runnable Cypress (.cy.ts) end-to-end test file" data-plugin-tip="Copy Cypress — Copy runnable Cypress (.cy.ts) end-to-end test file">Copy Cypress</button>
      <button type="button" id="copy-tf-unit-btn" class="ghost btn btn-sm" title="Copy Unit Suite — Copy synthesized unit and failure-regression test file" data-plugin-tip="Copy Unit Suite — Copy synthesized unit and failure-regression test file">Copy Unit Suite</button>
      <button type="button" id="copy-tf-md-btn" class="ghost btn btn-sm" title="Copy Markdown — Copy full TestForge suite report as Markdown" data-plugin-tip="Copy Markdown — Copy full TestForge suite report as Markdown">Copy Markdown</button>
      <button type="button" id="copy-tf-link-btn" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable TestForge suite URL" data-plugin-tip="Copy Link — Copy shareable TestForge suite URL">Copy Link</button>
      {{if .DocIsDeep}}<span class="badge" title="Generated with Deep analysis mode">✦ Deep</span>{{end}}
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Regenerate — Re-synthesize Playwright, Cypress, and unit tests from the latest session steps ({{.DefaultDepthCredits}} cr)" data-plugin-tip="Regenerate — Re-synthesize Playwright, Cypress, and unit tests from the latest session steps ({{.DefaultDepthCredits}} cr)">↻ Regenerate</button>
      </form>
      <form method="POST" action="{{.GenerateHref}}">
        <input type="hidden" name="analysis_depth" value="{{.AltDepth}}">
        {{if eq .AltDepth "deep"}}
        <button type="submit" class="ghost btn btn-sm" title="Deep re-run — Synthesize TestForge suites with deeper edge-case &amp; regression coverage ({{.AltDepthCredits}} credits)" data-plugin-tip="Deep re-run — Synthesize TestForge suites with deeper edge-case &amp; regression coverage ({{.AltDepthCredits}} credits)">✦ Deep re-run ({{.AltDepthCredits}} cr)</button>
        {{else}}
        <button type="submit" class="ghost btn btn-sm" title="Standard re-run — Re-synthesize TestForge suites in fast Standard mode ({{.AltDepthCredits}} credits)" data-plugin-tip="Standard re-run — Re-synthesize TestForge suites in fast Standard mode ({{.AltDepthCredits}} credits)">Standard re-run ({{.AltDepthCredits}} cr)</button>
        {{end}}
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Open Session Replay →</a>
      {{end}}
    </div>
  </div>

  {{if eq .Doc.Status "ready"}}
  <div class="stride-kpi-grid">
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Coverage Readiness</span>
      <strong class="stride-kpi-val">{{.TF.Score}}<small>/100</small></strong>
      <span class="muted">{{.TF.Verdict}}</span>
    </div>
    <div class="stride-kpi-card is-accent">
      <span class="stride-kpi-kicker">Runnable E2E Specs</span>
      <strong class="stride-kpi-val">{{.TF.Metrics.E2ESpecCount}}<small> flows</small></strong>
      <span class="muted">Playwright &amp; Cypress · {{.TF.Metrics.RecordedURLCount}} recorded URL(s)</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Unit &amp; Regression Cases</span>
      <strong class="stride-kpi-val">{{.TF.Metrics.UnitTestCount}}<small> cases</small></strong>
      <span class="muted">{{.TF.Metrics.RegressionCaseCount}} failure-grounded · {{.TF.PrimaryStack}}</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Generated Assertions</span>
      <strong class="stride-kpi-val">{{.TF.Metrics.TotalAssertions}}</strong>
      <span class="muted">{{.TF.Metrics.PassingRunnerRuns}}/{{.TF.Metrics.AutomatedRunnerRuns}} runner runs green in session</span>
    </div>
  </div>

  {{if .TF.Regressions}}
  <div class="lastlook-triage-strip">
    <span class="lastlook-triage-kicker">Locked Regressions</span>
    <div class="lastlook-triage-pills">
      {{range .TF.Regressions}}
      <a href="#sec-regressions" class="lastlook-triage-pill is-{{.Severity}}" title="{{.FailureDetail}}">
        <span class="triage-tier-tag">{{upper .Severity}}</span>
        <code>{{.CommandOrTool}}</code>
        <span class="muted">→ {{.GeneratedTestID}}</span>
      </a>
      {{end}}
    </div>
  </div>
  {{end}}
  {{end}}
</section>

{{if ne .Doc.Status "ready"}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>TestForge synthesis failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Forging runnable E2E &amp; unit suites with TestForge…</h2>
    <p class="muted">Extracting recorded browser states, mutated functions, and mid-session failures into Playwright, Cypress, and unit tests. This page refreshes automatically.</p>
  {{end}}
</section>
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="TestForge suite sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Contents</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all">Expand</button>
        <span class="muted" aria-hidden="true">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all">Collapse</button>
      </div>
    </div>
    <a href="#sec-summary" data-toc-link="sec-summary"><span>1. Readiness &amp; Simulator</span><small>{{.TF.Score}}/100</small></a>
    <a href="#sec-e2e" data-toc-link="sec-e2e"><span>2. E2E Specs (PW &amp; Cy)</span><small>{{len .TF.E2ESpecs}}</small></a>
    <a href="#sec-unit" data-toc-link="sec-unit"><span>3. Unit &amp; Edge Suite</span><small>{{len .TF.UnitTests}}</small></a>
    <a href="#sec-regressions" data-toc-link="sec-regressions"><span>4. Failure Regressions</span><small>{{len .TF.Regressions}}</small></a>
    <a href="#sec-visual" data-toc-link="sec-visual"><span>5. Visual UI Flows</span><small>{{len .TF.VisualFlows}}</small></a>
    <a href="#sec-diagram" data-toc-link="sec-diagram"><span>6. Synthesis Diagram</span></a>
    <a href="#sec-commands" data-toc-link="sec-commands"><span>7. Command Audit</span><small>{{len .TF.VerificationAudit}}</small></a>
    <a href="#sec-coverage" data-toc-link="sec-coverage"><span>8. Coverage Matrix</span><small>{{len .TF.FileCoverage}}</small></a>
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-summary" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>1. Coverage Readiness, Pillars &amp; Suite Simulator</h2>
        </div>
        <span class="lastlook-sec-summary">{{.TF.Score}}/100 · {{.TF.Metrics.TotalAssertions}} assertions</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="lastlook-lead">{{.TF.TLDR}}</p>

        <div class="stride-pillar-grid">
          {{range .TF.Pillars}}
          <div class="stride-pillar-card">
            <div class="stride-pillar-top">
              <strong>{{.Name}}</strong>
              <span class="mono-stat">{{.Score}} / {{.Max}}</span>
            </div>
            <div class="stride-pillar-track"><div class="stride-pillar-fill" style="width:{{pillarPct .Score .Max}}%"></div></div>
            <span class="muted" style="font-size:0.77rem">{{.Detail}}</span>
          </div>
          {{end}}
        </div>

        {{if .TF.Simulator}}
        <div class="stride-sim-box" data-tf-sim data-base-score="{{.TF.Score}}">
          <div class="subgroup-head">
            <div>
              <strong>🧪 Interactive Suite Commit Simulator</strong>
              <div class="muted" style="font-size:0.78rem">Toggle synthesized test layers below to preview total assertions, covered targets, and commit readiness score.</div>
            </div>
          </div>
          <div class="stride-sim-options">
            {{range .TF.Simulator}}
            <label class="stride-sim-row">
              <input type="checkbox" data-tf-sim-check data-assertions="{{.AssertionsAdded}}" data-files="{{.FilesCovered}}" data-bonus="{{.BonusPoints}}" data-default-on="{{if .DefaultOn}}true{{else}}false{{end}}"{{if .DefaultOn}} checked{{end}}>
              <div class="stride-sim-copy">
                <strong>{{.Label}}</strong>
                <span class="muted">{{.Detail}}</span>
              </div>
              <div class="stride-sim-badges">
                <span class="chip testforge-chip-e2e">+{{.AssertionsAdded}} assertions</span>
                <span class="chip">{{.FilesCovered}} target(s)</span>
                <span class="chip">+{{.BonusPoints}} pts</span>
              </div>
            </label>
            {{end}}
          </div>
          <div class="stride-sim-output">
            <div><span class="session-stat-kicker">Active Assertions</span><strong class="stride-accent-text" data-sim-assertions>{{.TF.Metrics.TotalAssertions}} assertions</strong></div>
            <div><span class="session-stat-kicker">Covered Targets</span><strong data-sim-files>{{.TF.Metrics.MutatedFileCount}} target(s)</strong></div>
            <div><span class="session-stat-kicker">Primary Stack</span><strong>{{.TF.PrimaryStack}}</strong></div>
            <div><span class="session-stat-kicker">Projected Readiness</span><strong class="stride-accent-text" data-sim-score>{{.TF.Score}} / 100</strong></div>
          </div>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-e2e" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>2. Runnable E2E Suite (Playwright &amp; Cypress)</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .TF.E2ESpecs}} flow{{if ne (len .TF.E2ESpecs) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="testforge-fw-bar" role="tablist" aria-label="E2E test framework">
          <div class="seg" role="group">
            <button type="button" class="seg-btn is-on" role="tab" aria-selected="true" data-tf-fw-btn="playwright">Playwright (<code>.spec.ts</code>)</button>
            <button type="button" class="seg-btn" role="tab" aria-selected="false" data-tf-fw-btn="cypress">Cypress (<code>.cy.ts</code>)</button>
          </div>
          <span class="muted" style="font-size:0.77rem">Switch framework to update full spec file, runner CLI command, and per-flow assertions</span>
        </div>

        <div data-tf-fw-pane="playwright">
          <div class="testforge-file-box">
            <div class="subgroup-head">
              <div>
                <code>{{.TF.PlaywrightFilePath}}</code>
                <span class="muted" style="font-size:0.76rem;margin-left:8px">Run: <code>{{.TF.PlaywrightRunnerCmd}}</code></span>
              </div>
              <div class="row" style="gap:6px">
                <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-text="{{.TF.PlaywrightRunnerCmd}}">Copy Run Cmd</button>
                <button type="button" class="btn btn-xs js-copy-snippet" data-copy-target="tf-pw-full-code">Copy Playwright File</button>
              </div>
            </div>
            <pre class="ctx-code testforge-code-scroll" id="tf-pw-full-code"><code>{{.TF.PlaywrightSpec}}</code></pre>
          </div>
        </div>

        <div data-tf-fw-pane="cypress" hidden>
          <div class="testforge-file-box">
            <div class="subgroup-head">
              <div>
                <code>{{.TF.CypressFilePath}}</code>
                <span class="muted" style="font-size:0.76rem;margin-left:8px">Run: <code>{{.TF.CypressRunnerCmd}}</code></span>
              </div>
              <div class="row" style="gap:6px">
                <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-text="{{.TF.CypressRunnerCmd}}">Copy Run Cmd</button>
                <button type="button" class="btn btn-xs js-copy-snippet" data-copy-target="tf-cy-full-code">Copy Cypress File</button>
              </div>
            </div>
            <pre class="ctx-code testforge-code-scroll" id="tf-cy-full-code"><code>{{.TF.CypressSpec}}</code></pre>
          </div>
        </div>

        <div class="lastlook-findings-grid">
          {{range $idx, $spec := .TF.E2ESpecs}}
          <div class="lastlook-finding-card is-low">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{$spec.ID}}</span>
              {{if $spec.TargetURL}}<code style="font-size:0.76rem">{{$spec.TargetURL}}</code>{{end}}
              {{if $spec.StepRef.Href}}<a class="ghost btn btn-xs" style="margin-left:auto" href="{{$spec.StepRef.Href}}">{{$spec.StepRef.Label}} →</a>{{end}}
            </div>
            <h3>{{$spec.Title}}</h3>
            <p>{{$spec.FlowSummary}}</p>
            {{if $spec.GroundedIn}}<p class="muted" style="font-size:0.76rem;margin:0">Grounded in: {{$spec.GroundedIn}}</p>{{end}}
            {{if $spec.Assertions}}
            <div class="chips" style="margin-top:6px">
              {{range $spec.Assertions}}<span class="chip chip-compact">{{.}}</span>{{end}}
            </div>
            {{end}}
            <div data-tf-fw-pane="playwright" style="margin-top:8px">
              <div class="subgroup-head"><span class="kicker">Playwright Case</span><button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="tf-pw-case-{{$idx}}">Copy</button></div>
              <pre class="ctx-code" id="tf-pw-case-{{$idx}}"><code>{{$spec.PlaywrightCode}}</code></pre>
            </div>
            <div data-tf-fw-pane="cypress" style="margin-top:8px" hidden>
              <div class="subgroup-head"><span class="kicker">Cypress Case</span><button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="tf-cy-case-{{$idx}}">Copy</button></div>
              <pre class="ctx-code" id="tf-cy-case-{{$idx}}"><code>{{$spec.CypressCode}}</code></pre>
            </div>
          </div>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-unit" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>3. Targeted Unit &amp; Edge-Case Suite ({{.TF.PrimaryStack}})</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .TF.UnitTests}} case{{if ne (len .TF.UnitTests) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="testforge-file-box">
          <div class="subgroup-head">
            <div>
              <code>{{.TF.CombinedUnitFilePath}}</code>
              <span class="muted" style="font-size:0.76rem;margin-left:8px">Run: <code>{{.TF.UnitRunnerCmd}}</code></span>
            </div>
            <div class="row" style="gap:6px">
              <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-text="{{.TF.UnitRunnerCmd}}">Copy Run Cmd</button>
              <button type="button" class="btn btn-xs js-copy-snippet" data-copy-target="tf-unit-full-code">Copy Combined Unit File</button>
            </div>
          </div>
          <pre class="ctx-code testforge-code-scroll" id="tf-unit-full-code"><code>{{.TF.CombinedUnitCode}}</code></pre>
        </div>

        {{if gt (len .TF.UnitTests) 1}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter unit test cases">
          <button type="button" class="lastlook-pill-btn is-on" data-tf-unit-filter="all">All cases ({{len .TF.UnitTests}})</button>
          <button type="button" class="lastlook-pill-btn" data-tf-unit-filter="regression">Regression Locks</button>
          <button type="button" class="lastlook-pill-btn" data-tf-unit-filter="unit">Mutated Units</button>
          <button type="button" class="lastlook-pill-btn" data-tf-unit-filter="boundary">Boundary &amp; Edge</button>
        </div>
        {{end}}

        <div class="lastlook-findings-grid">
          {{range $idx, $ut := .TF.UnitTests}}
          <div class="lastlook-finding-card {{if eq $ut.Category "regression"}}is-high{{else if eq $ut.Category "boundary"}}is-medium{{else}}is-low{{end}}" data-tf-unit-card="{{$ut.Category}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper $ut.Category}}</span>
              <code>{{$ut.TargetTestFile}}</code>
              {{if $ut.StepRef.Href}}<a class="ghost btn btn-xs" style="margin-left:auto" href="{{$ut.StepRef.Href}}">{{$ut.StepRef.Label}} →</a>{{end}}
            </div>
            <h3>{{$ut.Title}}</h3>
            <p class="muted" style="margin:0;font-size:0.8rem"><strong>Edge case covered:</strong> {{$ut.EdgeCaseCovered}}{{if $ut.SourceFile}} · Source: <code>{{$ut.SourceFile}}</code>{{end}}</p>
            <div style="margin-top:8px">
              <div class="subgroup-head"><span class="kicker"><code>{{$ut.RunnerCommand}}</code></span><button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="tf-ut-code-{{$idx}}">Copy Test</button></div>
              <pre class="ctx-code" id="tf-ut-code-{{$idx}}"><code>{{$ut.Code}}</code></pre>
            </div>
          </div>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-regressions" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>4. Mid-Session Failures → Regression Matrix</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .TF.Regressions}} failure{{if ne (len .TF.Regressions) 1}}s{{end}} locked</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .TF.Regressions}}
        <p class="muted">Zero mid-session command or tool failures were recorded prior to session completion. Boundary and unit assertions in Section 3 guard the modified code paths directly.</p>
        {{else}}
        <div class="lastlook-findings-grid">
          {{range .TF.Regressions}}
          <div class="lastlook-finding-card is-{{.Severity}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper .Severity}}</span>
              <code>{{.CommandOrTool}}</code>
              <span class="badge">{{.ExitLabel}}</span>
              {{if .StepRef.Href}}<a class="ghost btn btn-xs" style="margin-left:auto" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>{{end}}
            </div>
            <h3>Locked by <code>{{.GeneratedTestID}}</code>: {{.GeneratedTestTitle}}</h3>
            <p><strong>Recorded failure ({{.RunLabel}}):</strong> {{.FailureDetail}}</p>
            <p class="stride-shorter-tip"><strong>Regression guard:</strong> {{.ResolutionSummary}}</p>
          </div>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-visual" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>5. Visual UI State Flows &amp; Derived Assertions</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .TF.VisualFlows}} UI state{{if ne (len .TF.VisualFlows) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .TF.VisualFlows}}
        <p class="muted">No visual browser frames were recorded during this session. E2E specs in Section 2 are grounded in route and endpoint signals from trace/CLI execution.</p>
        {{else}}
        <div class="testforge-visual-grid">
          {{range .TF.VisualFlows}}
          <article class="testforge-visual-card">
            <button type="button" class="testforge-visual-shot" data-tf-open-frame="{{.FullPath}}" data-tf-caption="{{.Label}} — {{.Observation}}" title="Click to inspect full-resolution UI state">
              <img src="{{.ThumbPath}}" alt="{{.Label}}" loading="lazy" decoding="async">
            </button>
            <div class="testforge-visual-body">
              <div class="subgroup-head">
                <strong>{{.Label}}</strong>
                {{if .StepRef.Href}}<a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>{{end}}
              </div>
              {{if .URL}}<code class="testforge-url-pill">{{.URL}}</code>{{else if .WindowTitle}}<span class="muted" style="font-size:0.76rem">{{.WindowTitle}}</span>{{end}}
              <p class="muted" style="margin:4px 0;font-size:0.8rem">{{.Observation}}</p>
              <div class="testforge-assertion-box">
                <span class="kicker">Derived E2E Assertion</span>
                <code>{{.DerivedAssertion}}</code>
              </div>
            </div>
          </article>
          {{end}}
        </div>
        <div id="tf-visual-lightbox" class="testforge-lightbox" hidden>
          <div class="testforge-lightbox-inner">
            <div class="subgroup-head">
              <strong id="tf-visual-lightbox-cap">Recorded UI State</strong>
              <button type="button" class="ghost btn btn-xs" data-tf-close-lb>Close ✕</button>
            </div>
            <img id="tf-visual-lightbox-img" src="" alt="Recorded UI state">
          </div>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-diagram" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>6. Session-to-Suite Synthesis Diagram</h2>
        </div>
        <span class="lastlook-sec-summary">Signals → TestForge → Runnable Suites</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .TF.Diagram.Caption}}<p class="muted" style="margin:0">{{.TF.Diagram.Caption}}</p>{{end}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Diagram zoom">
          <button type="button" class="lastlook-pill-btn is-on" data-tf-zoom="1">100%</button>
          <button type="button" class="lastlook-pill-btn" data-tf-zoom="1.2">120%</button>
          <button type="button" class="lastlook-pill-btn" data-tf-zoom="1.4">140%</button>
          <button type="button" class="ghost btn btn-xs js-copy-snippet" style="margin-left:auto" data-copy-target="tf-mermaid-src">Copy Mermaid</button>
        </div>
        <div class="testforge-diagram-wrap" data-tf-diagram-wrap>{{.DiagramSVG}}</div>
        <details class="schemawatch-diff-card">
          <summary style="cursor:pointer;font-size:0.8rem;font-weight:600">View Mermaid Flowchart Source</summary>
          <pre class="ctx-code" id="tf-mermaid-src" style="margin-top:8px"><code>{{.TF.Diagram.Mermaid}}</code></pre>
        </details>
      </div>
    </section>

    <section id="sec-commands" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>7. Verification Command Audit</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .TF.VerificationAudit}} command{{if ne (len .TF.VerificationAudit) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .TF.VerificationAudit}}
        <p class="muted">No explicit test-runner or CLI probe commands were recorded during this session.</p>
        {{else}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Run</th><th>Kind</th><th>Recorded Command</th><th>Outcome</th><th>Duration</th><th>Codified In Suite As</th><th>Replay</th></tr></thead>
            <tbody>
              {{range .TF.VerificationAudit}}
              <tr>
                <td><strong>{{.RunLabel}}</strong></td>
                <td><span class="badge">{{.Kind}}</span></td>
                <td><code>{{.Command}}</code></td>
                <td><span class="lastlook-verdict-pill {{if .Passed}}is-safe{{else}}is-blocked{{end}}">{{.ExitLabel}}</span></td>
                <td class="mono-stat">{{.DurationLabel}}</td>
                <td>{{.CodifiedAs}}</td>
                <td>{{if .StepRef.Href}}<a href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>{{else}}—{{end}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-coverage" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>8. Mutated File &amp; Run Coverage Matrix</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .TF.FileCoverage}} file{{if ne (len .TF.FileCoverage) 1}}s{{end}} · {{len .TF.RunMatrix}} run{{if ne (len .TF.RunMatrix) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .TF.FileCoverage}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter file coverage">
          <button type="button" class="lastlook-pill-btn is-on" data-tf-cov-filter="all">All mutated files ({{len .TF.FileCoverage}})</button>
          <button type="button" class="lastlook-pill-btn" data-tf-cov-filter="needs_edge">Needs New Test File</button>
          <button type="button" class="lastlook-pill-btn" data-tf-cov-filter="covered">Test File Touched</button>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Mutated File</th><th>Stack</th><th>Edits</th><th>Test Touched</th><th>Synthesized Target</th><th>Cases</th><th>Notes</th></tr></thead>
            <tbody>
              {{range .TF.FileCoverage}}
              <tr data-tf-cov-row="{{.CoverageTier}}">
                <td><code>{{.File}}</code></td>
                <td>{{.Language}}</td>
                <td class="mono-stat">{{.Mutations}}</td>
                <td>{{if .ExistingTestTouched}}<span class="lastlook-verdict-pill is-safe">Yes</span>{{else}}<span class="lastlook-verdict-pill is-warn">Synthesized</span>{{end}}</td>
                <td><code>{{.GeneratedTestFile}}</code></td>
                <td class="mono-stat">{{.GeneratedCases}}</td>
                <td>{{.Summary}} {{if .StepRef.Href}}· <a href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>{{end}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}

        {{if .TF.RunMatrix}}
        <h3 style="margin:10px 0 2px;font-size:0.9rem">Session Run Coverage Breakdown</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>#</th><th>Run</th><th>Role</th><th>Duration</th><th>Edits</th><th>Cmds</th><th>Failures</th><th>URLs</th><th>Synthesized Coverage Note</th></tr></thead>
            <tbody>
              {{range .TF.RunMatrix}}
              <tr>
                <td class="mono-stat">{{.RunIndex}}</td>
                <td><a href="{{.StepHref}}"><strong>{{.RunLabel}}</strong></a></td>
                <td>{{.Role}}</td>
                <td class="mono-stat">{{.Duration}}</td>
                <td class="mono-stat">{{.Edits}}</td>
                <td class="mono-stat">{{.Commands}}</td>
                <td class="mono-stat">{{if gt .Failures 0}}<strong>{{.Failures}}</strong>{{else}}0{{end}}</td>
                <td class="mono-stat">{{.URLsVisited}}</td>
                <td>{{.TestsNote}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
        <p class="muted" style="margin-top:10px;font-size:0.75rem">Synthesized by TestForge (built by 23step) strictly from 23step session data.</p>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="tf-raw-playwright" hidden readonly>{{.Doc.PlaywrightSpec}}</textarea>
<textarea id="tf-raw-cypress" hidden readonly>{{.Doc.CypressSpec}}</textarea>
<textarea id="tf-raw-unit" hidden readonly>{{.Doc.UnitTestCode}}</textarea>
<textarea id="tf-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+testforgeInteractiveScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var testforgeSettingsTmpl = template.Must(template.New("testforge_settings").Funcs(testforgeFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>TestForge Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/testforge">← Back to TestForge Suites</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>TestForge Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure when TestForge automatically synthesizes runnable Playwright, Cypress, and unit/regression test suites from completed sessions, and manage hierarchical org, team, and squad enablement.</p>
</section>

<section class="card stack-sm" id="testforge-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/testforge/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically run TestForge on substantive completed sessions (switches to On-demand automatically if your 150 monthly included suites are reached).</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-forge suites on completed sessions whose concluding run executes a <code>git push</code> or creates/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Never auto-trigger on session completion. Test suites synthesize only when requested from Sessions or Runs.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Automatically synthesize runnable E2E and unit test suites for every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently set to <strong>{{.TriggerModeLabel}}</strong>. Only an organization admin can change the organization-wide trigger mode.</p>
  {{end}}
</section>

<section class="card stack-sm" id="testforge-depth-settings">
  <div class="subgroup-head">
    <h2>Analysis Depth</h2>
    <span class="badge">Current: {{.AnalysisDepthLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/testforge/settings" class="stack-sm">
    <input type="hidden" name="action" value="analysis_depth">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if ne .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="standard"{{if ne .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Standard ({{.StandardCredits}} credits / suite)</strong>
          <span>Fast Playwright, Cypress, and unit regression suite generation for everyday sessions.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="deep"{{if eq .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Deep ({{.DeepCredits}} credits / suite · 2× credits)</strong>
          <span>Deeper multi-file test synthesis for subtle boundary assertions, async races, and edge cases.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save analysis depth</button></div>
  </form>
  {{else}}
  <p class="muted">Analysis depth is currently set to <strong>{{.AnalysisDepthLabel}}</strong>. Only an organization admin can change the organization-wide default depth.</p>
  {{end}}
</section>

<section class="card stack-sm" id="testforge-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>

  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for TestForge auto-synthesis and on-demand suite requests across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/testforge/settings" data-testforge-org-toggle>
        <input type="hidden" name="action" value="org_toggle">
        <input type="hidden" name="return_to" value="settings">
        <input type="hidden" name="enabled" value="{{if .Sub.Enabled}}0{{else}}1{{end}}">
        <button type="submit" role="switch" aria-checked="{{if .Sub.Enabled}}true{{else}}false{{end}}" class="switch-btn {{if .Sub.Enabled}}is-on{{end}}">
          <span class="switch-track"><span class="switch-thumb"></span></span>
          <span class="switch-label">{{if .Sub.Enabled}}Org Enabled{{else}}Org Disabled{{end}}</span>
        </button>
      </form>
      {{else}}
      <span class="badge">{{if .Sub.Enabled}}Enabled{{else}}Disabled by org admin{{end}}</span>
      {{end}}
    </div>
  </div>

  {{if .Teams}}
  <div class="stack-sm" style="margin-top:8px">
    <h3 style="margin:4px 0 0">Teams ({{len .Teams}})</h3>
    {{range $t := .Teams}}
    <div class="subgroup-card" data-testforge-team-row="{{$t.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} member{{if ne (len $t.Members) 1}}s{{end}})</span>
          {{if $t.InheritedDisabled}}<span class="badge">Paused at org level</span>{{end}}
        </div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/testforge/settings">
          <input type="hidden" name="action" value="team_toggle">
          <input type="hidden" name="team_id" value="{{$t.ID}}">
          <input type="hidden" name="return_to" value="settings">
          <input type="hidden" name="enabled" value="{{if $t.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $t.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $t.LastLookEnabled}}is-on{{end}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if $t.LastLookEnabled}}Team Enabled{{else}}Team Disabled{{end}}</span>
          </button>
        </form>
        {{else}}
        <span class="badge">{{if $t.EffectiveEnabled}}Team Enabled{{else}}Team Disabled{{end}}</span>
        {{end}}
      </div>
    </div>
    {{end}}
  </div>
  {{end}}

  {{if .Squads}}
  <div class="stack-sm" style="margin-top:8px">
    <h3 style="margin:4px 0 0">Squads ({{len .Squads}})</h3>
    {{range $sq := .Squads}}
    <div class="subgroup-card" data-testforge-squad-row="{{$sq.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span> <span class="muted">({{len $sq.Members}} member{{if ne (len $sq.Members) 1}}s{{end}})</span>
          {{if $sq.InheritedDisabled}}<span class="badge">{{$sq.InheritedReason}}</span>{{end}}
        </div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/testforge/settings">
          <input type="hidden" name="action" value="squad_toggle">
          <input type="hidden" name="squad_id" value="{{$sq.ID}}">
          <input type="hidden" name="return_to" value="settings">
          <input type="hidden" name="enabled" value="{{if $sq.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $sq.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $sq.LastLookEnabled}}is-on{{end}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if $sq.LastLookEnabled}}Squad Enabled{{else}}Squad Disabled{{end}}</span>
          </button>
        </form>
        {{else}}
        <span class="badge">{{if $sq.EffectiveEnabled}}Squad Enabled{{else}}Squad Disabled{{end}}</span>
        {{end}}
      </div>
    </div>
    {{end}}
  </div>
  {{end}}
</section>
</main>
`+marketplaceModalScript+testforgeInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
