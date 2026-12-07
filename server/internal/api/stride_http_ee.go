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
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/ee/stride"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) populateListedSessionsStride(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	strideSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginStride)
	if err != nil || !strideSub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	sMap := s.accounts.StrideStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginStride, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginStride, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].StrideSubscribed = true
		sessions[i].StrideEnabled = ownerEn && callerAllowed
		sessions[i].StrideHref = "/app/marketplace/stride/" + url.PathEscape(sid)
		if doc, found := sMap[sid]; found {
			sessions[i].StrideStatus = doc.Status
			sessions[i].StrideScore = doc.Score
			sessions[i].StrideVerdict = doc.Verdict
		}
	}
}

func (s *Server) populateListedStepsStride(ctx context.Context, p tenant.Principal, rows []listedStep, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(rows) == 0 {
		return
	}
	strideSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginStride)
	if err != nil || !strideSub.Active(now) {
		return
	}
	sids := make([]string, 0, len(rows))
	for i := range rows {
		ssid := effectiveLastLookSessionID(rows[i].SessionID, rows[i].ID)
		rows[i].StrideSessionID = ssid
		if ssid != "" {
			sids = append(sids, ssid)
		}
	}
	sMap := s.accounts.StrideStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginStride, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range rows {
		ssid := rows[i].StrideSessionID
		if ssid == "" {
			continue
		}
		owner := strings.ToLower(strings.TrimSpace(rows[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginStride, owner, now)
			ownerCache[owner] = ownerEn
		}
		rows[i].StrideSubscribed = true
		rows[i].StrideEnabled = ownerEn && callerAllowed
		rows[i].StrideHref = "/app/marketplace/stride/" + url.PathEscape(ssid)
		if doc, found := sMap[ssid]; found {
			rows[i].StrideStatus = doc.Status
			rows[i].StrideScore = doc.Score
			rows[i].StrideVerdict = doc.Verdict
		}
	}
}

func strideVerdictClass(verdict, status string) string {
	if status != tenant.StrideStatusReady {
		if status == tenant.StrideStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case strings.ToLower(stride.VerdictPeakStride):
		return "is-safe"
	case strings.ToLower(stride.VerdictLoopHeavy):
		return "is-blocked"
	default:
		return "is-warn"
	}
}

func strideScoreTierClass(score int) string {
	if score >= 85 {
		return "is-safe"
	}
	if score >= 60 {
		return "is-warn"
	}
	return "is-blocked"
}

func formatStrideSec(sec int) string {
	if sec <= 0 {
		return "0s"
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	m := sec / 60
	rem := sec % 60
	if rem == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm %ds", m, rem)
}

func strideSharePath(doc tenant.StrideDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/e/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/stride/" + url.PathEscape(doc.SessionID)
}

type strideFeedItem struct {
	tenant.StrideDocument
	Href             string
	ShareHref        string
	ShareURL         string
	SessionHref      string
	VerdictClass     string
	ScoreTierClass   string
	RecoverableLabel string
	HighChurnCount   int
	RepoDisplay      string
	UpdatedDisplay   string
	CanManage        bool
}

type strideFilterState struct {
	View            string
	Query           string
	Verdict         string
	Visibility      string
	Discoverability string
	Author          string
}

func (f strideFilterState) Href() string {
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
		return "/app/marketplace/stride"
	}
	return "/app/marketplace/stride?" + v.Encode()
}

func (f strideFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f strideFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f strideFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f strideFilterState) WithoutQuery() string {
	f.Query = ""
	return f.Href()
}

func (f strideFilterState) WithoutVerdict() string {
	f.Verdict = ""
	return f.Href()
}

func (f strideFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f strideFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Verdict != "" || f.Visibility != "" || f.Discoverability != "" || f.Author != ""
}

func (f strideFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (strideFilterState{View: nextView}).Href()
}

func (s *Server) strideFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/stride")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginStride)
	strideSub, hasSub := subMap[tenant.PluginStride]
	if !hasSub || !strideSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to Stride in Session Marketplace to access this plugin")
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

	var docs []tenant.StrideDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, tenant.PluginStride, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListStrideDocuments(r.Context(), p, tenant.StrideFilter{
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

	items := make([]strideFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		var hotspots []stride.FileChurnItem
		_ = json.Unmarshal([]byte(d.HotspotsJSON), &hotspots)
		highCnt := 0
		for _, h := range hotspots {
			if h.Severity == "high" {
				highCnt++
			}
		}
		shPath := strideSharePath(d)
		items = append(items, strideFeedItem{
			StrideDocument:   d,
			Href:             "/app/marketplace/stride/" + url.PathEscape(d.SessionID),
			ShareHref:        shPath,
			ShareURL:         baseURL + shPath,
			SessionHref:      tenant.SessionHrefForID(d.SessionID),
			VerdictClass:     strideVerdictClass(d.Verdict, d.Status),
			ScoreTierClass:   strideScoreTierClass(d.Score),
			RecoverableLabel: formatStrideSec(d.RecoverableSeconds),
			HighChurnCount:   highCnt,
			RepoDisplay:      formatRepoBranch(d.GitRepo, d.GitBranch),
			UpdatedDisplay:   formatShortDate(d.UpdatedAt),
			CanManage:        callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, docSessionSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":    strideSub,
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
	filter := strideFilterState{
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
	if err := strideFeedTmpl.Execute(w, map[string]any{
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
		log.Printf("stride feed page: %v", err)
	}
}

func (s *Server) strideSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/stride/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "stride_settings")
	strideSub, hasSub := subMap[tenant.PluginStride]
	if !hasSub || !strideSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to Stride in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginStride, strideSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginStride, p.Email, now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     strideSub,
			"org_enabled":      strideSub.Enabled,
			"trigger_mode":     strideSub.TriggerMode,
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := strideSettingsTmpl.Execute(w, map[string]any{
		"Org":              org,
		"PlanName":         s.effectivePlan(org).Name,
		"Subbar":           subbar,
		"Sub":              strideSub,
		"TriggerModeLabel": triggerModeLabel(strideSub.TriggerMode),
		"CanManageOrg":     canManageOrg,
		"IsTeamAdmin":      isTeamAdmin,
		"Teams":            teamsView,
		"Squads":           squadsView,
		"EffectiveForMe":   effMe,
		"BlockedReason":    blockedReason,
		"Notice":           marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":           s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("stride settings page: %v", err)
	}
}

func (s *Server) resolveStrideDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.StrideDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetStrideDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginStride)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to Stride in Session Marketplace")
				}
				return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This Stride audit is not shared with you")
			}
			return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicStrideDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginStride); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This Stride audit is not shared with you")
			}
			return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this Stride audit")
			return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginStride)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to Stride in Session Marketplace")
		}
		return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.StrideDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This Stride audit is not shared with you")
		}
		return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginStride, id, now); lazyOK {
		if got, gerr := s.accounts.GetStrideDocument(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginStride, quotaMsg)
		return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.StrideDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) strideDocPage(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.PathValue("id"))
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveStrideDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var ss stride.StructuredStride
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &ss)
	diagramSVG := template.HTML(stride.RenderDiagramSVG(ss.Diagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := strideSharePath(doc)
	shareURL := strings.TrimRight(s.base(r), "/") + shPath
	collab, hyd := s.collabForStride(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"document":        doc,
			"structured":      ss,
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
	}

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginStride)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := strideDocTmpl.Execute(w, map[string]any{
		"SEOHead":        buildPluginDocSEO(w, doc.Visibility, doc.Title, "Stride", doc.Verdict, shareURL),
		"Org":            org,
		"PlanName":       planName,
		"ShowSubbar":     inSameOrg && sameOrgSub,
		"InSameOrg":      inSameOrg,
		"CanManage":      canManage,
		"Subbar":         subbar,
		"Collab":         collab,
		"Doc":            doc,
		"SS":             ss,
		"DiagramSVG":     diagramSVG,
		"VerdictClass":   strideVerdictClass(doc.Verdict, doc.Status),
		"ScoreTierClass": strideScoreTierClass(doc.Score),
		"RepoDisplay":    formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":       shareURL,
		"SessionHref":    tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":   "/app/marketplace/stride/" + url.PathEscape(doc.SessionID) + "/generate",
		"Header":         s.publicPluginHeader(r, headerSection, tenant.PluginStride, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("stride doc page: %v", err)
	}
}

func (s *Server) patchStrideDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetStrideAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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

	s.notifyLive(p.OrgID, "stride_updated", updated.SessionID)
	shPath := strideSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"stride_url":      baseURL + "/app/marketplace/stride/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func (s *Server) checkStrideRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginStride, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginStride, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) strideRequestOnDemand(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	var sessionID, runID string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			SessionID string `json:"session_id"`
			RunID     string `json:"run_id"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		sessionID = strings.TrimSpace(body.SessionID)
		runID = strings.TrimSpace(body.RunID)
	} else {
		_ = r.ParseForm()
		sessionID = strings.TrimSpace(r.FormValue("session_id"))
		runID = strings.TrimSpace(r.FormValue("run_id"))
	}

	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginStride)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "Stride subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginStride, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginStride, creditMsg)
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
	if allowed, reason := s.checkStrideRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertStrideDocument(r.Context(), tenant.StrideDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.StrideStatusQueued,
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
	s.notifyLive(p.OrgID, "stride_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	go func() {
		time.Sleep(100 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionNow(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginStride, true)
		}
	}()

	targetHref := "/app/marketplace/stride/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.StrideStatusQueued,
			"url":        targetHref,
			"message":    "Stride efficiency audit requested — ready momentarily.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) strideGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginStride, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginStride)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "Stride subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginStride, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginStride, creditMsg)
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
	if allowed, reason := s.checkStrideRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertStrideDocument(r.Context(), tenant.StrideDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.StrideStatusQueued,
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
	s.notifyLive(p.OrgID, "stride_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionNow(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginStride, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetStrideDocument(r.Context(), p, sessionID); derr == nil {
			if doc.Status == tenant.StrideStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/stride/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetStrideDocument(r.Context(), p, sessionID)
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

var strideFuncs = template.FuncMap{
	"upper":     strings.ToUpper,
	"add1":      func(i int) int { return i + 1 },
	"formatSec": formatStrideSec,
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

const strideInteractiveScript = `<script>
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

  var copyMdBtn = document.getElementById("copy-stride-md-btn");
  var mdSrc = document.getElementById("stride-raw-markdown");
  if (copyMdBtn && mdSrc) {
    copyMdBtn.addEventListener("click", function () {
      copyText(mdSrc.value || mdSrc.textContent || "", function () {
        copyMdBtn.textContent = "Copied Markdown!";
        setTimeout(function () { copyMdBtn.textContent = "Copy Markdown"; }, 1800);
      });
    });
  }

  var copyAgentsBtn = document.getElementById("copy-stride-agents-btn");
  var agentsSrc = document.getElementById("stride-raw-agents");
  if (copyAgentsBtn && agentsSrc) {
    copyAgentsBtn.addEventListener("click", function () {
      copyText(agentsSrc.value || agentsSrc.textContent || "", function () {
        var orig = copyAgentsBtn.getAttribute("data-orig") || "Copy AGENTS.md";
        copyAgentsBtn.setAttribute("data-orig", orig);
        copyAgentsBtn.textContent = "Copied AGENTS.md!";
        setTimeout(function () { copyAgentsBtn.textContent = orig; }, 1800);
      });
    });
  }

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

  // Stride sharing PATCH controls (data-stride-access)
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
  document.querySelectorAll("[data-stride-access]").forEach(function (box) {
    var sid = box.getAttribute("data-stride-access") || "";
    var vSel = box.querySelector(".js-stride-vis");
    var dSel = box.querySelector(".js-stride-disc");
    var noteEl = box.querySelector("[data-stride-access-status]");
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
      fetch("/app/marketplace/stride/" + encodeURIComponent(sid), {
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
          var vc = cardOrHero.querySelector("[data-stride-vis-chip]");
          if (vc) { vc.textContent = nv; vc.className = "chip chip-vis chip-vis-" + nv; }
          var dc = cardOrHero.querySelector("[data-stride-disc-chip]");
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

  // Live What-If Shorter-Path Savings Simulator
  var simBox = document.querySelector("[data-stride-sim]");
  if (simBox) {
    var baseDurS = Number(simBox.getAttribute("data-base-dur") || "0");
    var baseScore = Number(simBox.getAttribute("data-base-score") || "0");
    var baseCalls = Number(simBox.getAttribute("data-base-calls") || "0");
    var outDur = simBox.querySelector("[data-sim-proj-dur]");
    var outSaved = simBox.querySelector("[data-sim-saved-dur]");
    var outCalls = simBox.querySelector("[data-sim-saved-calls]");
    var outScore = simBox.querySelector("[data-sim-proj-score]");
    var checks = simBox.querySelectorAll("[data-sim-check]");

    function fmtSec(sec) {
      sec = Math.max(0, Math.round(sec));
      if (sec <= 0) return "0s";
      if (sec < 60) return sec + "s";
      var m = Math.floor(sec / 60);
      var r = sec % 60;
      return r === 0 ? (m + "m") : (m + "m " + r + "s");
    }

    function recalcSim() {
      var savedS = 0, savedCalls = 0, bonus = 0;
      checks.forEach(function (cb) {
        if (!cb.checked) return;
        savedS += Number(cb.getAttribute("data-saved-s") || "0");
        savedCalls += Number(cb.getAttribute("data-saved-calls") || "0");
        bonus += Number(cb.getAttribute("data-bonus") || "0");
      });
      var capS = Math.round(baseDurS * 0.72);
      if (savedS > capS) savedS = capS;
      var projS = Math.max(0, baseDurS - savedS);
      var pct = baseDurS > 0 ? Math.round((savedS * 100) / baseDurS) : 0;
      var projScore = Math.min(100, baseScore + bonus);
      if (outDur) outDur.textContent = fmtSec(projS);
      if (outSaved) outSaved.textContent = "-" + fmtSec(savedS) + " (" + pct + "%)";
      if (outCalls) outCalls.textContent = "-" + savedCalls + " / " + baseCalls + " calls";
      if (outScore) outScore.textContent = projScore + " / 100";
    }
    checks.forEach(function (cb) { cb.addEventListener("change", recalcSim); });
    recalcSim();
  }

  // Section 2: Findings filter
  var fBtns = document.querySelectorAll("[data-stride-finding-filter]");
  fBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-stride-finding-filter") || "all";
      fBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-stride-finding-card]").forEach(function (c) {
        var sev = c.getAttribute("data-stride-finding-card") || "";
        c.hidden = !(mode === "all" || (mode === "high" && sev === "high") || (mode === "other" && sev !== "high"));
      });
    });
  });

  // Section 3: File Churn Heatmap filter, sort & deep-jump
  var churnBody = document.querySelector("[data-stride-churn-tbody]");
  var churnFilterBtns = document.querySelectorAll("[data-churn-filter]");
  churnFilterBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-churn-filter") || "all";
      churnFilterBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      if (!churnBody) return;
      churnBody.querySelectorAll("tr[data-churn-row]").forEach(function (row) {
        var sev = row.getAttribute("data-sev") || "";
        var mut = Number(row.getAttribute("data-mutations") || "0");
        row.hidden = !(mode === "all" || (mode === "high" && sev === "high") || (mode === "mutated" && mut > 0));
      });
    });
  });
  var churnSortSel = document.querySelector("[data-churn-sort]");
  if (churnSortSel && churnBody) {
    churnSortSel.addEventListener("change", function () {
      var key = churnSortSel.value || "avoidable";
      var rows = Array.prototype.slice.call(churnBody.querySelectorAll("tr[data-churn-row]"));
      rows.sort(function (a, b) {
        return Number(b.getAttribute("data-" + key) || "0") - Number(a.getAttribute("data-" + key) || "0");
      });
      rows.forEach(function (r) { churnBody.appendChild(r); });
    });
  }

  document.querySelectorAll("[data-jump-churn-file]").forEach(function (pill) {
    pill.addEventListener("click", function (ev) {
      var file = pill.getAttribute("data-jump-churn-file") || "";
      var sec = document.getElementById("sec-churn");
      if (sec) sec.classList.remove("is-collapsed");
      if (!churnBody) return;
      var rows = churnBody.querySelectorAll("tr[data-churn-row]");
      for (var i = 0; i < rows.length; i++) {
        if (rows[i].getAttribute("data-file") === file) {
          ev.preventDefault();
          rows[i].hidden = false;
          rows[i].scrollIntoView({behavior: "smooth", block: "center"});
          rows[i].classList.add("is-highlighted");
          (function (el) { setTimeout(function () { el.classList.remove("is-highlighted"); }, 1800); })(rows[i]);
          break;
        }
      }
    });
  });

  // Section 8: Run Matrix filter
  var runFilterBtns = document.querySelectorAll("[data-stride-run-filter]");
  runFilterBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-stride-run-filter") || "all";
      runFilterBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("tr[data-stride-run-row]").forEach(function (r) {
        var isBg = r.getAttribute("data-is-bg") === "true";
        var errs = Number(r.getAttribute("data-errors") || "0");
        r.hidden = !(mode === "all" || (mode === "fg" && !isBg) || (mode === "bg" && isBg) || (mode === "errors" && errs > 0));
      });
    });
  });
})();
</script>`

var strideFeedTmpl = template.Must(template.New("stride_feed").Funcs(strideFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Stride · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>Stride Audits</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">{{if eq .View "squad"}}Shared Stride efficiency audits listed in your squads{{else if eq .View "team"}}Shared Stride efficiency audits listed in your teams{{else if eq .View "org"}}Shared Stride efficiency audits listed across your organization{{else if eq .View "shared"}}Shared Stride audits recorded by {{.Author}}{{else}}Execution efficiency scores, shorter-path simulations, and copy-ready AGENTS.md rules for completed 23step sessions.{{end}}</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="Stride feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form id="stride-filter-form" class="steps-search" method="GET" action="/app/marketplace/stride" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search Stride audits by title, verdict, file churn, AGENTS.md rule, repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Verdict}} is-active{{end}}" title="Filter by Stride efficiency verdict"><span class="facet-kicker">Verdict</span><select name="verdict" data-lastlook-autosubmit="1" aria-label="Verdict"><option value=""{{if not .Verdict}} selected{{end}}>Any verdict</option><option value="Peak Stride"{{if eq .Verdict "Peak Stride"}} selected{{end}}>Peak Stride (85+)</option><option value="Tighten Repo Guidance"{{if eq .Verdict "Tighten Repo Guidance"}} selected{{end}}>Tighten Repo Guidance (60–84)</option><option value="Loop & Retry Heavy"{{if eq .Verdict "Loop & Retry Heavy"}} selected{{end}}>Loop &amp; Retry Heavy (&lt;60)</option></select></label>
      <label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility)"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="stride-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
      <datalist id="stride-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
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
    <strong>Completed sessions ready for Stride</strong>
    <span class="muted">Audit path directness, file churn, and recoverable time on demand from your 7-day completed-session stream</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/stride/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs stride-trigger-btn" type="submit" title="Stride — Audit session execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules" data-plugin-tip="Stride — Audit session execution efficiency (0–100), spot retry loops &amp; file churn, and generate copy-ready AGENTS.md rules">⚡ Audit with Stride</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No Stride efficiency audits yet</h2>
  <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>⚡ Stride</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">⚡ {{.Score}}/100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Audit failed{{else}}⟳ Auditing…{{end}}</span>
          {{if gt .RecoverableSeconds 0}}<span class="chip stride-chip-save">-{{.RecoverableLabel}} recoverable</span>{{end}}
          {{if gt .AvoidableCalls 0}}<span class="chip">-{{.AvoidableCalls}} avoidable calls</span>{{end}}
          {{if gt .HighChurnCount 0}}<span class="chip chip-must-read">{{.HighChurnCount}} high-churn file{{if ne .HighChurnCount 1}}s{{end}}</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <a class="chip chip-vis chip-vis-{{.Visibility}}" data-stride-vis-chip href="{{$.Filter.WithVisibility .Visibility}}">{{.Visibility}}</a>
          <a class="chip chip-disc" data-stride-disc-chip href="{{$.Filter.WithDiscoverability .Discoverability}}">{{.Discoverability}}</a>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-stride-access="{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="Stride link access (Visibility)">
            <span class="ctrl-label">Visibility</span>
            <select class="js-stride-vis" aria-label="Stride visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="Stride feed listing (Discoverability)">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-stride-disc" aria-label="Stride discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-stride-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable Stride efficiency audit link" data-plugin-tip="Copy Link — Copy shareable Stride efficiency audit link">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="Stride Audit — Open execution efficiency score, what-if savings simulator, file churn, and AGENTS.md rules" data-plugin-tip="Stride Audit — Open execution efficiency score, what-if savings simulator, file churn, and AGENTS.md rules">Open Stride Audit →</a>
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
`+marketplaceModalScript+strideInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var strideDocTmpl = template.Must(template.New("stride_doc").Funcs(strideFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · Stride Efficiency Audit</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero stride-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/stride">← All Stride Audits</a> · {{else}}<span>⚡ 23step Stride Audit · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">⚡ {{.Doc.Score}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Audit failed{{else}}⟳ Auditing session trajectory…{{end}}</span>
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        {{if .Doc.Harness}}<span class="chip chip-harness">{{.Doc.Harness}}</span>{{end}}
        {{if .Doc.ModelName}}<span class="chip chip-model">{{.Doc.ModelName}}</span>{{end}}
        <span class="chip">{{.Doc.RunCount}} run(s) · {{.Doc.StepCount}} steps</span>
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}" data-stride-vis-chip>{{.Doc.Visibility}}</span>
        <span class="chip chip-disc" data-stride-disc-chip>{{.Doc.Discoverability}}</span>
      </div>
      <h1 style="margin:0">{{.Doc.Title}}</h1>
      {{if .SS.VerdictReason}}<p class="lastlook-verdict-reason">{{.SS.VerdictReason}}</p>{{end}}
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-stride-access="{{.Doc.SessionID}}">
        <label class="ctrl-pill ctrl-pill-sm" title="Stride link access (Visibility)">
          <span class="ctrl-label">Visibility</span>
          <select id="stride-visibility" class="js-stride-vis" aria-label="Stride visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm" title="Stride feed listing (Discoverability)">
          <span class="ctrl-label">Discoverability</span>
          <select id="stride-discoverability" class="js-stride-disc" aria-label="Stride discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-stride-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" id="copy-stride-agents-btn" class="ghost btn btn-sm" title="Copy AGENTS.md — Copy Stride's recommended repository rules ready to paste into AGENTS.md" data-plugin-tip="Copy AGENTS.md — Copy Stride's recommended repository rules ready to paste into AGENTS.md">Copy AGENTS.md</button>
      <button type="button" id="copy-stride-md-btn" class="ghost btn btn-sm" title="Copy Markdown — Copy full Stride efficiency audit as Markdown" data-plugin-tip="Copy Markdown — Copy full Stride efficiency audit as Markdown">Copy Markdown</button>
      <button type="button" id="copy-stride-link-btn" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable Stride audit URL" data-plugin-tip="Copy Link — Copy shareable Stride audit URL">Copy Link</button>
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Regenerate — Re-run Stride efficiency audit on the latest completed session steps" data-plugin-tip="Regenerate — Re-run Stride efficiency audit on the latest completed session steps">↻ Regenerate</button>
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Open Session Replay →</a>
      {{end}}
    </div>
  </div>

  {{if eq .Doc.Status "ready"}}
  <div class="stride-kpi-grid">
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Stride Efficiency Score</span>
      <strong class="stride-kpi-val">{{.SS.Score}}<small>/100</small></strong>
      <span class="muted">{{.SS.Verdict}}</span>
    </div>
    <div class="stride-kpi-card is-accent">
      <span class="stride-kpi-kicker">Recoverable Wall Time</span>
      <strong class="stride-kpi-val">-{{.SS.Metrics.RecoverableDurationLabel}}</strong>
      <span class="muted">{{.SS.Metrics.RecoverablePct}}% of {{.SS.Metrics.ForegroundDurationLabel}} foreground time</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Avoidable Tool Calls</span>
      <strong class="stride-kpi-val">{{.SS.Metrics.AvoidableToolExecutions}}<small> / {{.SS.Metrics.TotalToolExecutions}}</small></strong>
      <span class="muted">{{.SS.Metrics.AvoidableToolPct}}% reducible via batching &amp; rules</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Shorter-Path Target</span>
      <strong class="stride-kpi-val">{{.SS.Metrics.OptimalDurationLabel}}</strong>
      <span class="muted">Single-pass prompt: {{.SS.Metrics.MergedPromptDurationLabel}}</span>
    </div>
  </div>

  {{if .SS.Hotspots}}
  <div class="lastlook-triage-strip">
    <span class="lastlook-triage-kicker">Churn Hotspots</span>
    <div class="lastlook-triage-pills">
      {{range .SS.Hotspots}}
      {{if or (eq .Severity "high") (eq .Severity "medium")}}
      <a href="#sec-churn" class="lastlook-triage-pill stride-hotspot-pill is-{{.Severity}}" data-jump-churn-file="{{.File}}" title="{{.Note}}">
        <span class="triage-tier-tag">{{upper .Severity}}</span>
        <code>{{.File}}</code>
        <span class="muted">{{.Reads}}R · {{.Mutations}}E (-{{.AvoidableTouches}})</span>
      </a>
      {{end}}
      {{end}}
    </div>
  </div>
  {{end}}
  {{end}}
</section>

{{if ne .Doc.Status "ready"}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>Stride audit failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Auditing session efficiency with Stride…</h2>
    <p class="muted">Measuring read directness, edit cascades, retry loops, and shorter-path savings. This page refreshes automatically.</p>
  {{end}}
</section>
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="Audit sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Contents</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all">Expand</button>
        <span class="muted" aria-hidden="true">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all">Collapse</button>
      </div>
    </div>
    <a href="#sec-summary" data-toc-link="sec-summary"><span>1. Score &amp; Simulator</span><small>{{.SS.Score}}/100</small></a>
    <a href="#sec-findings" data-toc-link="sec-findings"><span>2. Anti-Patterns &amp; Loops</span><small>{{len .SS.Findings}}</small></a>
    <a href="#sec-churn" data-toc-link="sec-churn"><span>3. File Churn Heatmap</span><small>{{len .SS.Hotspots}}</small></a>
    <a href="#sec-diagram" data-toc-link="sec-diagram"><span>4. Trajectory Diagram</span></a>
    <a href="#sec-errors" data-toc-link="sec-errors"><span>5. Errors &amp; Truncations</span><small>{{len .SS.Errors}}</small></a>
    <a href="#sec-agents-md" data-toc-link="sec-agents-md"><span>6. AGENTS.md Rules</span><small>{{len .SS.AgentsMDRules}}</small></a>
    <a href="#sec-playbook" data-toc-link="sec-playbook"><span>7. Prompt Playbook</span></a>
    <a href="#sec-matrix" data-toc-link="sec-matrix"><span>8. Run Matrix</span><small>{{len .SS.RunMatrix}}</small></a>
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-summary" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>1. Score, Time Budget &amp; What-If Simulator</h2>
        </div>
        <span class="lastlook-sec-summary">{{.SS.Score}}/100 · -{{.SS.Metrics.RecoverableDurationLabel}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="lastlook-lead">{{.SS.TLDR}}</p>

        <div class="stride-pillar-grid">
          {{range .SS.Pillars}}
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

        {{if .SS.TimeBudget}}
        <div class="stride-budget-wrap">
          <div class="subgroup-head"><strong style="font-size:0.84rem">Foreground Wall-Clock Time Allocation ({{.SS.Metrics.ForegroundDurationLabel}})</strong></div>
          <div class="stride-budget-bar" role="img" aria-label="Time budget allocation">
            {{range .SS.TimeBudget}}{{if gt .Pct 0}}<div class="stride-budget-seg is-{{.Kind}}" style="width:{{.Pct}}%" title="{{.Label}}: {{formatSec .Seconds}} ({{.Pct}}%)"></div>{{end}}{{end}}
          </div>
          <div class="stride-budget-legend">
            {{range .SS.TimeBudget}}
            <span class="stride-legend-item"><i class="stride-legend-dot is-{{.Kind}}"></i><span>{{.Label}}: <strong>{{formatSec .Seconds}}</strong> ({{.Pct}}%)</span></span>
            {{end}}
          </div>
        </div>
        {{end}}

        {{if .SS.Simulator}}
        <div class="stride-sim-box" data-stride-sim data-base-dur="{{.SS.Metrics.ForegroundDurationS}}" data-base-score="{{.SS.Score}}" data-base-calls="{{.SS.Metrics.TotalToolExecutions}}">
          <div class="subgroup-head">
            <div>
              <strong>⚡ Interactive What-If Shorter-Path Simulator</strong>
              <div class="muted" style="font-size:0.78rem">Toggle optimizations below to model projected duration, tool-call reduction, and Stride score on future sessions.</div>
            </div>
          </div>
          <div class="stride-sim-options">
            {{range .SS.Simulator}}
            <label class="stride-sim-row">
              <input type="checkbox" data-sim-check data-saved-s="{{.SavedSeconds}}" data-saved-calls="{{.SavedCalls}}" data-bonus="{{.BonusPoints}}"{{if .DefaultOn}} checked{{end}}>
              <div class="stride-sim-copy">
                <strong>{{.Label}}</strong>
                <span class="muted">{{.Detail}}</span>
              </div>
              <div class="stride-sim-badges">
                <span class="chip stride-chip-save">-{{formatSec .SavedSeconds}}</span>
                <span class="chip">-{{.SavedCalls}} calls</span>
                <span class="chip">+{{.BonusPoints}} pts</span>
              </div>
            </label>
            {{end}}
          </div>
          <div class="stride-sim-output">
            <div><span class="session-stat-kicker">Projected Duration</span><strong data-sim-proj-dur>{{.SS.Metrics.OptimalDurationLabel}}</strong></div>
            <div><span class="session-stat-kicker">Time Recovered</span><strong class="stride-accent-text" data-sim-saved-dur>-{{.SS.Metrics.RecoverableDurationLabel}}</strong></div>
            <div><span class="session-stat-kicker">Tool Calls Saved</span><strong data-sim-saved-calls>-{{.SS.Metrics.AvoidableToolExecutions}}</strong></div>
            <div><span class="session-stat-kicker">Projected Score</span><strong class="stride-accent-text" data-sim-proj-score>{{.SS.Score}} / 100</strong></div>
          </div>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-findings" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>2. Anti-Patterns &amp; Avoidable Loops</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SS.Findings}} finding{{if ne (len .SS.Findings) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if gt (len .SS.Findings) 1}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter findings">
          <button type="button" class="lastlook-pill-btn is-on" data-stride-finding-filter="all">All ({{len .SS.Findings}})</button>
          <button type="button" class="lastlook-pill-btn" data-stride-finding-filter="high">High Impact</button>
          <button type="button" class="lastlook-pill-btn" data-stride-finding-filter="other">Medium &amp; Low</button>
        </div>
        {{end}}
        <div class="lastlook-findings-grid">
          {{range .SS.Findings}}
          <div class="lastlook-finding-card is-{{.Severity}}" data-stride-finding-card="{{.Severity}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper .Severity}}</span>
              <span class="lastlook-finding-cat">{{.Category}}</span>
              {{if gt .WastedSeconds 0}}<span class="chip stride-chip-save" style="margin-left:auto">-{{formatSec .WastedSeconds}} · -{{.AvoidableCalls}} calls</span>{{end}}
            </div>
            <h3>{{.Title}}</h3>
            <p>{{.Evidence}}</p>
            {{if .ShorterPath}}<p class="stride-shorter-tip"><strong>Shorter path:</strong> {{.ShorterPath}}</p>{{end}}
            {{if .StepRefs}}
            <div class="chips" style="margin-top:6px">
              {{range .StepRefs}}<a class="ghost btn btn-xs" href="{{.Href}}">{{.Label}} →</a>{{end}}
            </div>
            {{end}}
          </div>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-churn" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>3. File Churn Heatmap</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SS.Hotspots}} file{{if ne (len .SS.Hotspots) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SS.Hotspots}}
        <div class="lastlook-subtoolbar">
          <div class="row" role="group" aria-label="Filter file churn">
            <button type="button" class="lastlook-pill-btn is-on" data-churn-filter="all">All files ({{len .SS.Hotspots}})</button>
            <button type="button" class="lastlook-pill-btn" data-churn-filter="high">High churn</button>
            <button type="button" class="lastlook-pill-btn" data-churn-filter="mutated">Mutated only</button>
          </div>
          <label class="ctrl-pill ctrl-pill-sm">
            <span class="ctrl-label">Sort</span>
            <select data-churn-sort aria-label="Sort file churn table">
              <option value="avoidable">Most avoidable touches</option>
              <option value="reads">Most reads</option>
              <option value="mutations">Most mutations</option>
            </select>
          </label>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table stride-churn-table">
            <thead><tr><th>Severity</th><th>File &amp; Read Slices</th><th>Reads</th><th>Edits</th><th>Optimal</th><th>Avoidable</th><th>Assessment &amp; Replays</th></tr></thead>
            <tbody data-stride-churn-tbody>
              {{range .SS.Hotspots}}
              <tr data-churn-row data-file="{{.File}}" data-sev="{{.Severity}}" data-avoidable="{{.AvoidableTouches}}" data-reads="{{.Reads}}" data-mutations="{{.Mutations}}">
                <td><span class="lastlook-sev-badge is-{{.Severity}}">{{upper .Severity}}</span></td>
                <td>
                  <code>{{.File}}</code>
                  {{if .ReadRanges}}<div class="stride-slice-pills">{{range .ReadRanges}}<span class="stride-slice-tag">{{.}}</span>{{end}}</div>{{end}}
                </td>
                <td class="mono-stat">{{.Reads}}</td>
                <td class="mono-stat">{{.Mutations}}</td>
                <td class="mono-stat">{{.OptimalTouches}}</td>
                <td class="mono-stat"><strong>{{.AvoidableTouches}}</strong></td>
                <td>
                  <div>{{.Note}}</div>
                  {{if .StepRefs}}<div class="chips" style="margin-top:4px">{{range .StepRefs}}<a class="ghost btn btn-xs" href="{{.Href}}">{{.Label}} →</a>{{end}}</div>{{end}}
                </td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{else}}
        <p class="muted">No file read or mutation spans were recorded in this session.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-diagram" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>4. Trajectory vs Shorter Path</h2>
        </div>
        <span class="lastlook-sec-summary">Dual-lane comparison</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-diagram-bar">
          {{if .SS.Diagram.Caption}}<p class="muted" style="margin:0">{{.SS.Diagram.Caption}}</p>{{else}}<span></span>{{end}}
          {{if .DiagramSVG}}
          <div class="lastlook-zoom-ctrls" role="group" aria-label="Diagram zoom">
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="-0.2">−</button>
            <button type="button" class="ghost btn btn-xs" data-diag-reset>100%</button>
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="0.2">+</button>
          </div>
          {{end}}
        </div>
        {{if .DiagramSVG}}
        <div class="lastlook-diagram-wrap" data-diagram-viewport><div class="lastlook-diagram-inner" data-diagram-canvas>{{.DiagramSVG}}</div></div>
        {{end}}
        {{if .SS.Diagram.Mermaid}}
        <details class="lastlook-mermaid-details">
          <summary>View Mermaid source</summary>
          <pre class="ctx-code"><code>{{.SS.Diagram.Mermaid}}</code></pre>
        </details>
        {{end}}
      </div>
    </section>

    <section id="sec-errors" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>5. Error &amp; Truncation Forensic Audit</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SS.Errors}} error{{if ne (len .SS.Errors) 1}}s{{end}} · {{len .SS.Truncations}} truncation{{if ne (len .SS.Truncations) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if and (not .SS.Errors) (not .SS.Truncations)}}
          <p class="muted">Zero mid-session tool failures or truncated tool outputs were recorded.</p>
        {{end}}
        {{if .SS.Errors}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Run</th><th>Tool / Shell</th><th>Status</th><th>Invocation / Error</th><th>Prevention</th><th>Replay</th></tr></thead>
            <tbody>
              {{range .SS.Errors}}
              <tr>
                <td><strong>{{.RunLabel}}</strong></td>
                <td><code>{{.ToolOrShell}}</code></td>
                <td><span class="chip chip-errors has-errors">{{.ExitLabel}}</span></td>
                <td><code>{{.Summary}}</code></td>
                <td>{{.Recovery}}</td>
                <td><a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a></td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
        {{if .SS.Truncations}}
        <h3 style="margin:8px 0 0">Truncated Tool Outputs ({{len .SS.Truncations}})</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Run</th><th>Tool</th><th>Target</th><th>Impact</th><th>Replay</th></tr></thead>
            <tbody>
              {{range .SS.Truncations}}
              <tr>
                <td>{{.RunLabel}}</td>
                <td><code>{{.ToolName}}</code></td>
                <td><code>{{.Target}}</code></td>
                <td>{{.Impact}}</td>
                <td><a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a></td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-agents-md" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>6. Copy-Ready AGENTS.md Rules</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SS.AgentsMDRules}} rule{{if ne (len .SS.AgentsMDRules) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="stride-rules-grid">
          {{range $i, $r := .SS.AgentsMDRules}}
          <div class="stride-rule-card">
            <div class="subgroup-head">
              <div>
                <strong>{{$r.Title}}</strong>
                <div class="muted" style="font-size:0.76rem">Triggered by: {{$r.TriggeredBy}} · Saves {{$r.SavedEstimate}}</div>
              </div>
              <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="stride-rule-{{$i}}">Copy rule</button>
            </div>
            <pre class="ctx-code" id="stride-rule-{{$i}}"><code>{{$r.Snippet}}</code></pre>
          </div>
          {{end}}
        </div>
        {{if .SS.CombinedAgentsMD}}
        <div class="stride-combined-agents">
          <div class="subgroup-head">
            <strong>Combined Repository Block (<code>AGENTS.md</code>)</strong>
            <button type="button" class="btn btn-xs js-copy-snippet" data-copy-target="stride-combined-agents-pre">Copy full block</button>
          </div>
          <pre class="ctx-code" id="stride-combined-agents-pre"><code>{{.SS.CombinedAgentsMD}}</code></pre>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-playbook" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>7. Single-Pass Prompt Playbook</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SS.PromptPlaybook.ActualPrompts}} recorded turn{{if ne (len .SS.PromptPlaybook.ActualPrompts) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .SS.PromptPlaybook.WhyFaster}}<p class="muted" style="margin:0">{{.SS.PromptPlaybook.WhyFaster}}</p>{{end}}
        {{if .SS.PromptPlaybook.RepeatedFiles}}
        <div class="chips">
          <span class="muted" style="font-size:0.78rem">Re-edited across multiple turns:</span>
          {{range .SS.PromptPlaybook.RepeatedFiles}}<span class="chip chip-must-read"><code>{{.}}</code></span>{{end}}
        </div>
        {{end}}
        <div class="stride-playbook-grid">
          {{if .SS.PromptPlaybook.ActualPrompts}}
          <div class="stride-playbook-col">
            <span class="kicker">Recorded Multi-Turn Prompts</span>
            <ol class="lastlook-walkthrough">
              {{range .SS.PromptPlaybook.ActualPrompts}}
              <li>
                <strong>Turn {{.TurnNumber}} ({{.Duration}})</strong> · <a href="{{.StepHref}}">{{.RunLabel}} →</a>
                <div class="muted" style="margin-top:3px">{{.Prompt}}</div>
              </li>
              {{end}}
            </ol>
          </div>
          {{end}}
          <div class="stride-playbook-col">
            <div class="subgroup-head">
              <span class="kicker">Sharpened Single-Pass Specification</span>
              <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="stride-sharpened-prompt">Copy prompt</button>
            </div>
            <pre class="ctx-code" id="stride-sharpened-prompt"><code>{{.SS.PromptPlaybook.SharpenedPrompt}}</code></pre>
          </div>
        </div>
      </div>
    </section>

    <section id="sec-matrix" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>8. Run Efficiency Matrix</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SS.RunMatrix}} run{{if ne (len .SS.RunMatrix) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter runs">
          <button type="button" class="lastlook-pill-btn is-on" data-stride-run-filter="all">All runs ({{len .SS.RunMatrix}})</button>
          <button type="button" class="lastlook-pill-btn" data-stride-run-filter="fg">Foreground</button>
          <button type="button" class="lastlook-pill-btn" data-stride-run-filter="bg">Background</button>
          <button type="button" class="lastlook-pill-btn" data-stride-run-filter="errors">With errors</button>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>#</th><th>Run</th><th>Role</th><th>Duration</th><th>Tool Calls</th><th>Avoidable</th><th>Reads</th><th>Edits</th><th>Cmds</th><th>Errors</th><th>Efficiency Note</th></tr></thead>
            <tbody>
              {{range .SS.RunMatrix}}
              <tr data-stride-run-row data-is-bg="{{if .IsBackground}}true{{else}}false{{end}}" data-errors="{{.Errors}}">
                <td class="mono-stat">{{.RunIndex}}</td>
                <td><a href="{{.StepHref}}"><strong>{{.RunLabel}}</strong></a></td>
                <td>{{.Role}}</td>
                <td class="mono-stat">{{.Duration}}</td>
                <td class="mono-stat">{{.ToolCalls}}</td>
                <td class="mono-stat">{{if gt .AvoidableCalls 0}}<strong>{{.AvoidableCalls}}</strong>{{else}}0{{end}}</td>
                <td class="mono-stat">{{.Reads}}</td>
                <td class="mono-stat">{{.Edits}}</td>
                <td class="mono-stat">{{.Commands}}</td>
                <td class="mono-stat">{{.Errors}}</td>
                <td>{{.EfficiencyNote}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        <p class="muted" style="margin-top:12px;font-size:0.75rem">Audited by Stride (built by 23step) strictly from 23step session data.</p>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="stride-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
<textarea id="stride-raw-agents" hidden readonly>{{.Doc.AgentsMD}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+strideInteractiveScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var strideSettingsTmpl = template.Must(template.New("stride_settings").Funcs(strideFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Stride Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/stride">← Back to Stride Audits</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>Stride Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure when Stride automatically audits completed sessions for path directness, file churn, and AGENTS.md guidance, and manage hierarchical org, team, and squad enablement.</p>
</section>

<section class="card stack-sm" id="stride-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/stride/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically run Stride on substantive completed sessions (switches to On-demand automatically if your 200 monthly included audits are reached).</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-audit completed sessions whose concluding run executes a <code>git push</code> or creates/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Never auto-trigger on session completion. Audits run only when requested from Sessions or Runs.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Automatically audit every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently set to <strong>{{.TriggerModeLabel}}</strong>. Only an organization admin can change the organization-wide trigger mode.</p>
  {{end}}
</section>

<section class="card stack-sm" id="stride-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>

  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for Stride auto-audits and on-demand requests across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/stride/settings" data-stride-org-toggle>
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
    <div class="subgroup-card" data-stride-team-row="{{$t.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} member{{if ne (len $t.Members) 1}}s{{end}})</span>
          {{if $t.InheritedDisabled}}<span class="badge">Paused at org level</span>{{end}}
        </div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/stride/settings">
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
    <div class="subgroup-card" data-stride-squad-row="{{$sq.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span> <span class="muted">({{len $sq.Members}} member{{if ne (len $sq.Members) 1}}s{{end}})</span>
          {{if $sq.InheritedDisabled}}<span class="badge">{{$sq.InheritedReason}}</span>{{end}}
        </div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/stride/settings">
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
`+marketplaceModalScript+strideInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
