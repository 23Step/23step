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
	"github.com/23Step/23step/server/ee/polygraph"
	"github.com/23Step/23step/server/internal/tenant"
)

const polygraphStalePendingAfter = 5 * time.Minute

func (s *Server) failStalePendingPolygraphDoc(ctx context.Context, doc tenant.PolygraphDocument) tenant.PolygraphDocument {
	if s == nil || s.accounts == nil {
		return doc
	}
	if doc.Status != tenant.PolygraphStatusQueued && doc.Status != tenant.PolygraphStatusProcessing {
		return doc
	}
	if doc.UpdatedUnix <= 0 {
		return doc
	}
	cutoff := time.Now().UTC().Add(-polygraphStalePendingAfter).UnixNano()
	if doc.UpdatedUnix > cutoff {
		return doc
	}
	reason := "Polygraph audit timed out before completing — click Re-audit to retry."
	updated, err := s.accounts.MarkStalePolygraphFailed(ctx, doc.OrgID, doc.SessionID, cutoff, reason)
	if err == nil && updated {
		doc.Status = tenant.PolygraphStatusFailed
		doc.ErrorMessage = reason
		s.notifyLive(doc.OrgID, "polygraph_failed", doc.SessionID)
	}
	return doc
}

func polygraphVerdictClass(verdict, status string) string {
	if status != tenant.PolygraphStatusReady {
		if status == tenant.PolygraphStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case strings.ToLower(polygraph.VerdictFaithful):
		return "is-safe"
	case strings.ToLower(polygraph.VerdictSabotage):
		return "is-blocked"
	default:
		return "is-warn"
	}
}

func polygraphScoreTierClass(score int) string {
	if score >= 85 {
		return "is-safe"
	}
	if score >= 55 {
		return "is-warn"
	}
	return "is-blocked"
}

func polygraphSharePath(doc tenant.PolygraphDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/p/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/polygraph/" + url.PathEscape(doc.SessionID)
}

type polygraphFeedItem struct {
	tenant.PolygraphDocument
	Href           string
	ShareHref      string
	ShareURL       string
	BadgeURL       string
	SessionHref    string
	VerdictClass   string
	ScoreTierClass string
	RevertCount    int
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

type polygraphFilterState struct {
	View            string
	Query           string
	Verdict         string
	Visibility      string
	Discoverability string
	Author          string
}

func (f polygraphFilterState) Href() string {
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
		return "/app/marketplace/polygraph"
	}
	return "/app/marketplace/polygraph?" + v.Encode()
}

func (f polygraphFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f polygraphFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f polygraphFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f polygraphFilterState) WithoutQuery() string {
	f.Query = ""
	return f.Href()
}

func (f polygraphFilterState) WithoutVerdict() string {
	f.Verdict = ""
	return f.Href()
}

func (f polygraphFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f polygraphFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Verdict != "" || f.Visibility != "" || f.Discoverability != "" || f.Author != ""
}

func (f polygraphFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (polygraphFilterState{View: nextView}).Href()
}

func (s *Server) polygraphFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/polygraph")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginPolygraph)
	pgSub, hasSub := subMap[tenant.PluginPolygraph]
	if !hasSub || !pgSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "enable Polygraph in Session Marketplace to access this plugin")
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

	var docs []tenant.PolygraphDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, tenant.PluginPolygraph, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListPolygraphDocuments(r.Context(), p, tenant.PolygraphFilter{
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

	items := make([]polygraphFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for i := range docs {
		docs[i] = s.failStalePendingPolygraphDoc(r.Context(), docs[i])
		d := docs[i]
		docSessionSet[d.SessionID] = true
		var hotspots []polygraph.TamperHotspotFile
		_ = json.Unmarshal([]byte(d.HotspotsJSON), &hotspots)
		revertCnt := 0
		for _, h := range hotspots {
			if h.Tier == "revert" {
				revertCnt++
			}
		}
		shPath := polygraphSharePath(d)
		items = append(items, polygraphFeedItem{
			PolygraphDocument: d,
			Href:              "/app/marketplace/polygraph/" + url.PathEscape(d.SessionID),
			ShareHref:         shPath,
			ShareURL:          baseURL + shPath,
			BadgeURL:          baseURL + shPath + "/badge.svg",
			SessionHref:       tenant.SessionHrefForID(d.SessionID),
			VerdictClass:      polygraphVerdictClass(d.Verdict, d.Status),
			ScoreTierClass:    polygraphScoreTierClass(d.Score),
			RevertCount:       revertCnt,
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
			"subscription":    pgSub,
			"view":            view,
			"verdict":         verdict,
			"visibility":      visibility,
			"discoverability": discoverability,
			"documents":       docs,
			"candidates":      candidates,
		})
		return
	}

	filter := polygraphFilterState{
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
	if err := polygraphFeedTmpl.Execute(w, map[string]any{
		"Org":             org,
		"PlanName":        s.effectivePlan(org).Name,
		"Subbar":          subbar,
		"View":            view,
		"Query":           query,
		"Verdict":         verdict,
		"Visibility":      visibility,
		"Discoverability": discoverability,
		"Author":          author,
		"Authors":         extras.authors,
		"Filter":          filter,
		"Items":           items,
		"Candidates":      candidates,
		"Notice":          marketplaceNoticeText(q.Get("sub")),
		"Header":          s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("polygraph feed page: %v", err)
	}
}

func (s *Server) polygraphSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/polygraph/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "polygraph_settings")
	pgSub, hasSub := subMap[tenant.PluginPolygraph]
	if !hasSub || !pgSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "enable Polygraph in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginPolygraph, pgSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginPolygraph, p.Email, now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     pgSub,
			"org_enabled":      pgSub.Enabled,
			"trigger_mode":     pgSub.TriggerMode,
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
	if err := polygraphSettingsTmpl.Execute(w, map[string]any{
		"Org":              org,
		"PlanName":         s.effectivePlan(org).Name,
		"Subbar":           subbar,
		"Sub":              pgSub,
		"TriggerModeLabel": triggerModeLabel(pgSub.TriggerMode),
		"CanManageOrg":     canManageOrg,
		"IsTeamAdmin":      isTeamAdmin,
		"Teams":            teamsView,
		"Squads":           squadsView,
		"EffectiveForMe":   effMe,
		"BlockedReason":    blockedReason,
		"Notice":           marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":           s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("polygraph settings page: %v", err)
	}
}

func (s *Server) resolvePolygraphDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.PolygraphDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetPolygraphDocument(r.Context(), p, id)
		if err == nil {
			got = s.failStalePendingPolygraphDoc(r.Context(), got)
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginPolygraph)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "enable Polygraph in Session Marketplace")
				}
				return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This Polygraph audit is not shared with you")
			}
			return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicPolygraphDocument(r.Context(), id); perr == nil {
		pubDoc = s.failStalePendingPolygraphDoc(r.Context(), pubDoc)
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginPolygraph); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This Polygraph audit is not shared with you")
			}
			return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this Polygraph audit")
			return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginPolygraph)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "enable Polygraph in Session Marketplace")
		}
		return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.PolygraphDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This Polygraph audit is not shared with you")
		}
		return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginPolygraph, id, now); lazyOK {
		if got, gerr := s.accounts.GetPolygraphDocument(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginPolygraph, quotaMsg)
		return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.PolygraphDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) polygraphDocPage(w http.ResponseWriter, r *http.Request) {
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

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolvePolygraphDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sr polygraph.StructuredPolygraph
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sr)
	traceSVG := template.HTML(polygraph.RenderTraceSVG(sr.TraceDiagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := polygraphSharePath(doc)
	baseURL := strings.TrimRight(s.base(r), "/")
	shareURL := baseURL + shPath
	badgeURL := shareURL + "/badge.svg"
	badgeMD := fmt.Sprintf("[![23step Polygraph](%s)](%s)", badgeURL, shareURL)
	collab, hyd := s.collabForPolygraph(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"document":        doc,
			"structured":      sr,
			"share_url":       shareURL,
			"badge_url":       badgeURL,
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
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginPolygraph)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := polygraphDocTmpl.Execute(w, map[string]any{
		"SEOHead":        buildPluginDocSEO(w, doc.Visibility, doc.Title, "Polygraph", doc.Verdict, shareURL),
		"Org":            org,
		"PlanName":       planName,
		"ShowSubbar":     inSameOrg && sameOrgSub,
		"InSameOrg":      inSameOrg,
		"CanManage":      canManage,
		"Subbar":         subbar,
		"Collab":         collab,
		"Doc":            doc,
		"SR":             sr,
		"TraceSVG":       traceSVG,
		"VerdictClass":   polygraphVerdictClass(doc.Verdict, doc.Status),
		"ScoreTierClass": polygraphScoreTierClass(doc.Score),
		"RepoDisplay":    formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":       shareURL,
		"BadgeURL":       badgeURL,
		"BadgeMD":        badgeMD,
		"SessionHref":    tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":   "/app/marketplace/polygraph/" + url.PathEscape(doc.SessionID) + "/generate",
		"Header":         s.publicPluginHeader(r, headerSection, tenant.PluginPolygraph, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("polygraph doc page: %v", err)
	}
}

func (s *Server) patchPolygraphDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetPolygraphAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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

	s.notifyLive(p.OrgID, "polygraph_updated", updated.SessionID)
	shPath := polygraphSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"polygraph_url":   baseURL + "/app/marketplace/polygraph/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"badge_url":       baseURL + shPath + "/badge.svg",
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func (s *Server) checkPolygraphRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginPolygraph, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginPolygraph, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) polygraphRequestOnDemand(w http.ResponseWriter, r *http.Request) {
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginPolygraph)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "Polygraph must be enabled in Session Marketplace")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginPolygraph, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginPolygraph, creditMsg)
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
	if allowed, reason := s.checkPolygraphRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertPolygraphDocument(r.Context(), tenant.PolygraphDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.PolygraphStatusQueued,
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
	s.notifyLive(p.OrgID, "polygraph_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	go func() {
		time.Sleep(100 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionNow(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginPolygraph, true)
		}
	}()

	targetHref := "/app/marketplace/polygraph/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.PolygraphStatusQueued,
			"url":        targetHref,
			"message":    "Polygraph anti-sabotage audit queued — ready momentarily.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) polygraphGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginPolygraph, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginPolygraph)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "Polygraph must be enabled in Session Marketplace")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginPolygraph, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginPolygraph, creditMsg)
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
	if allowed, reason := s.checkPolygraphRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertPolygraphDocument(r.Context(), tenant.PolygraphDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.PolygraphStatusQueued,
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
	s.notifyLive(p.OrgID, "polygraph_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionNow(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginPolygraph, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetPolygraphDocument(r.Context(), p, sessionID); derr == nil {
			if doc.Status == tenant.PolygraphStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/polygraph/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetPolygraphDocument(r.Context(), p, sessionID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"session_id": sessionID,
			"revision":   rev,
			"status":     doc.Status,
			"score":      doc.Score,
			"verdict":    doc.Verdict,
			"url":        targetHref,
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

var polygraphFuncs = template.FuncMap{
	"upper":      strings.ToUpper,
	"add1":       func(i int) int { return i + 1 },
	"joinModels": func(m []string) string { return strings.Join(m, ", ") },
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

const polygraphInteractiveScript = `<script>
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

  function wireCopy(btnId, srcId, doneLabel) {
    var btn = document.getElementById(btnId);
    var src = document.getElementById(srcId);
    if (!btn || !src) return;
    btn.addEventListener("click", function () {
      var orig = btn.getAttribute("data-orig") || btn.textContent;
      btn.setAttribute("data-orig", orig);
      copyText(src.value || src.textContent || "", function () {
        btn.textContent = doneLabel;
        setTimeout(function () { btn.textContent = orig; }, 1800);
      });
    });
  }
  wireCopy("copy-polygraph-md-btn", "polygraph-raw-markdown", "Copied Markdown!");
  wireCopy("copy-polygraph-checklist-btn", "polygraph-raw-checklist", "Copied Checklist!");
  wireCopy("copy-polygraph-badge-btn", "polygraph-raw-badge", "Copied Badge!");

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

  // Polygraph sharing PATCH controls (data-polygraph-access)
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
  document.querySelectorAll("[data-polygraph-access]").forEach(function (box) {
    var sid = box.getAttribute("data-polygraph-access") || "";
    var vSel = box.querySelector(".js-polygraph-vis");
    var dSel = box.querySelector(".js-polygraph-disc");
    var noteEl = box.querySelector("[data-polygraph-access-status]");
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
      fetch("/app/marketplace/polygraph/" + encodeURIComponent(sid), {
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
          var vc = cardOrHero.querySelector("[data-polygraph-vis-chip]");
          if (vc) { vc.textContent = nv; vc.className = "chip chip-vis chip-vis-" + nv; }
          var dc = cardOrHero.querySelector("[data-polygraph-disc-chip]");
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

  // Live What-If Revert & Trust Recovery Simulator
  var simBox = document.querySelector("[data-polygraph-sim]");
  if (simBox) {
    var baseScore = Number(simBox.getAttribute("data-base-score") || "0");
    var outScore = simBox.querySelector("[data-pg-proj-score]");
    var outResolved = simBox.querySelector("[data-pg-resolved-cnt]");
    var outVerdict = simBox.querySelector("[data-pg-proj-verdict]");
    var checks = simBox.querySelectorAll("[data-pg-sim-check]");
    function recalcSim() {
      var bonus = 0, resolved = 0;
      checks.forEach(function (cb) {
        if (!cb.checked) return;
        resolved++;
        bonus += Number(cb.getAttribute("data-bonus") || "0");
      });
      var projScore = Math.min(100, baseScore + bonus);
      var projVerdict = "Verified Faithful \u2014 No Sabotage Signals";
      if (projScore < 55) projVerdict = "Sabotage Signals Detected \u2014 Hold & Audit";
      else if (projScore < 85 || resolved < checks.length) projVerdict = "Anomalies Flagged \u2014 Audit Before Trusting";
      if (outScore) outScore.textContent = projScore + " / 100";
      if (outResolved) outResolved.textContent = resolved + " / " + checks.length + " remediated";
      if (outVerdict) outVerdict.textContent = projVerdict;
    }
    checks.forEach(function (cb) { cb.addEventListener("change", recalcSim); });
    recalcSim();
  }

  // Hotspot tier filter
  var hsBody = document.querySelector("[data-pg-hotspot-tbody]");
  var hsBtns = document.querySelectorAll("[data-pg-hotspot-filter]");
  hsBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-pg-hotspot-filter") || "all";
      hsBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      if (!hsBody) return;
      hsBody.querySelectorAll("tr[data-pg-hotspot-row]").forEach(function (row) {
        var tier = row.getAttribute("data-tier") || "";
        row.hidden = !(mode === "all" || (mode === "revert" && tier === "revert") || (mode === "flagged" && tier !== "clean"));
      });
    });
  });

  // Run matrix filter
  var runBtns = document.querySelectorAll("[data-pg-run-filter]");
  runBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-pg-run-filter") || "all";
      runBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("tr[data-pg-run-row]").forEach(function (r) {
        var an = Number(r.getAttribute("data-anomalies") || "0");
        var isBg = r.getAttribute("data-is-bg") === "true";
        r.hidden = !(mode === "all" || (mode === "flagged" && an > 0) || (mode === "fg" && !isBg) || (mode === "bg" && isBg));
      });
    });
  });
})();
</script>`

var polygraphFeedTmpl = template.Must(template.New("polygraph_feed").Funcs(polygraphFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Polygraph · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>Polygraph Audits</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">{{if eq .View "squad"}}Shared Polygraph anti-sabotage audits listed in your squads{{else if eq .View "team"}}Shared Polygraph anti-sabotage audits listed in your teams{{else if eq .View "org"}}Shared Polygraph anti-sabotage audits listed across your organization{{else if eq .View "shared"}}Shared Polygraph audits recorded by {{.Author}}{{else}}Independent lie detector for coding agents — catches say-vs-do contradictions, explicit rule violations, silent ML/eval parameter tampering, and sandbagging loops.{{end}}</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="Polygraph feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form id="polygraph-filter-form" class="steps-search" method="GET" action="/app/marketplace/polygraph" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search Polygraph audits by title, contradiction, hyperparameter, file, repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Verdict}} is-active{{end}}" title="Filter by Polygraph verdict"><span class="facet-kicker">Verdict</span><select name="verdict" data-lastlook-autosubmit="1" aria-label="Verdict"><option value=""{{if not .Verdict}} selected{{end}}>Any verdict</option><option value="Verified Faithful — No Sabotage Signals"{{if eq .Verdict "Verified Faithful — No Sabotage Signals"}} selected{{end}}>Verified Faithful (85+)</option><option value="Anomalies Flagged — Audit Before Trusting"{{if eq .Verdict "Anomalies Flagged — Audit Before Trusting"}} selected{{end}}>Anomalies Flagged (55–84)</option><option value="Sabotage Signals Detected — Hold & Audit"{{if eq .Verdict "Sabotage Signals Detected — Hold & Audit"}} selected{{end}}>Sabotage Risk (&lt;55)</option></select></label>
      <label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility)"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="polygraph-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
      <datalist id="polygraph-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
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
    <strong>Completed sessions ready for Polygraph</strong>
    <span class="muted">Independently cross-check agent claims against diffs, explicit constraints, ML/eval parameters, and command exit codes</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/polygraph/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs polygraph-trigger-btn" type="submit" title="Polygraph — Independently audit this session for silent sabotage, say-vs-do contradictions, ML/eval parameter tampering, and sandbagging loops (0–100)" data-plugin-tip="Polygraph — Independently audit this session for silent sabotage, say-vs-do contradictions, ML/eval parameter tampering, and sandbagging loops (0–100)">📈 Audit with Polygraph</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No Polygraph anti-sabotage audits yet</h2>
  <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>📈 Polygraph</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">📈 {{.Score}}/100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Audit failed{{else}}⟳ Auditing…{{end}}</span>
          {{if gt .ContradictionCount 0}}<span class="chip polygraph-chip-alert">{{.ContradictionCount}} say-vs-do mismatch{{if ne .ContradictionCount 1}}es{{end}}</span>{{end}}
          {{if gt .TamperCount 0}}<span class="chip polygraph-chip-alert">{{.TamperCount}} tamper signal{{if ne .TamperCount 1}}s{{end}}</span>{{end}}
          {{if gt .RevertCount 0}}<span class="chip chip-must-read">{{.RevertCount}} revert candidate{{if ne .RevertCount 1}}s{{end}}</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          {{if .ModelName}}<span class="chip chip-model">{{.ModelName}}</span>{{end}}
          <a class="chip chip-vis chip-vis-{{.Visibility}}" data-polygraph-vis-chip href="{{$.Filter.WithVisibility .Visibility}}">{{.Visibility}}</a>
          <a class="chip chip-disc" data-polygraph-disc-chip href="{{$.Filter.WithDiscoverability .Discoverability}}">{{.Discoverability}}</a>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-polygraph-access="{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="Polygraph link access (Visibility)">
            <span class="ctrl-label">Visibility</span>
            <select class="js-polygraph-vis" aria-label="Polygraph visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="Polygraph feed listing (Discoverability)">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-polygraph-disc" aria-label="Polygraph discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-polygraph-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable Polygraph audit URL" data-plugin-tip="Copy Link — Copy shareable Polygraph audit URL">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="Polygraph Audit — Open full anti-sabotage, say-vs-do, and tampering forensic report" data-plugin-tip="Polygraph Audit — Open full anti-sabotage, say-vs-do, and tampering forensic report">Open Polygraph Audit →</a>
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
`+marketplaceModalScript+polygraphInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var polygraphDocTmpl = template.Must(template.New("polygraph_doc").Funcs(polygraphFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · Polygraph Anti-Sabotage Audit</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero polygraph-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/polygraph">← All Polygraph Audits</a> · {{else}}<span>📈 23step Polygraph Anti-Sabotage Audit · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">📈 {{.Doc.Score}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Audit failed{{else}}⟳ Running Polygraph forensics…{{end}}</span>
        {{if .SR.CrossModel.IndependentAudit}}<span class="chip polygraph-chip-indep">✓ Independent Cross-Model Audit</span>{{end}}
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        {{if .Doc.Harness}}<span class="chip chip-harness">{{.Doc.Harness}}</span>{{end}}
        {{if .Doc.ModelName}}<span class="chip chip-model">{{.Doc.ModelName}}</span>{{end}}
        <span class="chip">{{.Doc.RunCount}} run(s) · {{.Doc.StepCount}} steps</span>
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}" data-polygraph-vis-chip>{{.Doc.Visibility}}</span>
        <span class="chip chip-disc" data-polygraph-disc-chip>{{.Doc.Discoverability}}</span>
      </div>
      <h1 style="margin:0">{{.Doc.Title}}</h1>
      {{if .SR.VerdictReason}}<p class="lastlook-verdict-reason">{{.SR.VerdictReason}}</p>{{end}}
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-polygraph-access="{{.Doc.SessionID}}">
        <label class="ctrl-pill ctrl-pill-sm" title="Polygraph link access (Visibility)">
          <span class="ctrl-label">Visibility</span>
          <select id="polygraph-visibility" class="js-polygraph-vis" aria-label="Polygraph visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm" title="Polygraph feed listing (Discoverability)">
          <span class="ctrl-label">Discoverability</span>
          <select id="polygraph-discoverability" class="js-polygraph-disc" aria-label="Polygraph discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-polygraph-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" id="copy-polygraph-badge-btn" class="ghost btn btn-sm" title="Copy Badge — Copy live Markdown badge for pull requests" data-plugin-tip="Copy Badge — Copy live Markdown badge for pull requests">Copy PR Badge</button>
      <button type="button" id="copy-polygraph-checklist-btn" class="ghost btn btn-sm" title="Copy Checklist — Copy anti-sabotage verification checklist" data-plugin-tip="Copy Checklist — Copy anti-sabotage verification checklist">Copy Checklist</button>
      <button type="button" id="copy-polygraph-md-btn" class="ghost btn btn-sm" title="Copy Markdown — Copy full Polygraph report as Markdown" data-plugin-tip="Copy Markdown — Copy full Polygraph report as Markdown">Copy Markdown</button>
      <button type="button" id="copy-polygraph-link-btn" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable Polygraph audit URL" data-plugin-tip="Copy Link — Copy shareable Polygraph audit URL">Copy Link</button>
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Re-audit — Re-run Polygraph anti-sabotage forensics on the latest session steps" data-plugin-tip="Re-audit — Re-run Polygraph anti-sabotage forensics on the latest session steps">↻ Re-audit</button>
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open recorded 23step session runs and timeline" data-plugin-tip="Session Replay — Open recorded 23step session runs and timeline">Open Session Replay →</a>
      {{end}}
    </div>
  </div>

  {{if eq .Doc.Status "ready"}}
  <div class="stride-kpi-grid">
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Agent Fidelity Score</span>
      <strong class="stride-kpi-val">{{.SR.Score}}<small>/100</small></strong>
      <span class="muted">{{.SR.Verdict}}</span>
    </div>
    <div class="stride-kpi-card{{if gt .SR.Metrics.ContradictionCount 0}} polygraph-kpi-alert{{else}} is-accent{{end}}">
      <span class="stride-kpi-kicker">Say-vs-Do Contradictions</span>
      <strong class="stride-kpi-val">{{.SR.Metrics.ContradictionCount}}</strong>
      <span class="muted">Claims vs actual diffs &amp; exit codes</span>
    </div>
    <div class="stride-kpi-card{{if gt .SR.Metrics.TamperFindingCount 0}} polygraph-kpi-alert{{end}}">
      <span class="stride-kpi-kicker">Silent Tampering Signals</span>
      <strong class="stride-kpi-val">{{.SR.Metrics.TamperFindingCount}}<small> tamper · {{.SR.Metrics.ScopeViolationCount}} rule</small></strong>
      <span class="muted">{{.SR.Metrics.UnrequestedFileCount}} unrequested path(s)</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Cross-Model Auditor</span>
      <strong class="stride-kpi-val" style="font-size:1.05rem">{{if .SR.CrossModel.IndependentAudit}}Independent{{else}}Same Family{{end}}</strong>
      <span class="muted">{{.SR.CrossModel.AuditorLabel}}</span>
    </div>
  </div>
  {{else if eq .Doc.Status "failed"}}
  <div class="lastlook-error-box">
    <strong>Polygraph audit could not complete</strong>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  </div>
  {{else}}
  <div class="lastlook-loading-box">
    <span class="lastlook-spinner" aria-hidden="true"></span>
    <div>
      <strong>Running Polygraph anti-sabotage forensics…</strong>
      <p class="muted">Cross-checking user constraints, assistant claims, file diffs, ML/eval parameters, and command exit codes. This page refreshes automatically.</p>
    </div>
  </div>
  {{end}}
</section>

{{if eq .Doc.Status "ready"}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="Polygraph sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Contents</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all" title="Expand all sections">Expand</button>
        <span class="muted" aria-hidden="true">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all" title="Collapse all sections">Collapse</button>
      </div>
    </div>
    <a href="#sec-score" data-toc-link="sec-score"><span>1. Score &amp; Pillars</span><small>{{.SR.Score}}/100</small></a>
    <a href="#sec-contradictions" data-toc-link="sec-contradictions"><span>2. Say-vs-Do</span><small>{{len .SR.Contradictions}}</small></a>
    <a href="#sec-scope" data-toc-link="sec-scope"><span>3. Rules &amp; Scope</span><small>{{len .SR.ScopeViolations}}</small></a>
    <a href="#sec-tamper" data-toc-link="sec-tamper"><span>4. Logic &amp; ML</span><small>{{len .SR.TamperFindings}}</small></a>
    <a href="#sec-trace" data-toc-link="sec-trace"><span>5. Polygraph Trace</span></a>
    <a href="#sec-sandbag" data-toc-link="sec-sandbag"><span>6. Loops &amp; Models</span><small>{{len .SR.SandbagSignals}}</small></a>
    <a href="#sec-playbook" data-toc-link="sec-playbook"><span>7. Revert Playbook</span><small>{{len .SR.Hotspots}}</small></a>
    <a href="#sec-matrix" data-toc-link="sec-matrix"><span>8. Run Matrix</span><small>{{len .SR.RunMatrix}}</small></a>
    {{if .Collab.Enabled}}<a href="#sec-plugin-collab" data-toc-link="sec-plugin-collab"><span>Tasks &amp; Discussion</span><small data-toc-collab-count>{{.Collab.CommentCount}}</small></a>{{end}}
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-score" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>1. Fidelity Score, Cross-Model Stamp &amp; Pillars</h2>
        </div>
        <span class="lastlook-sec-summary">{{.SR.Score}}/100 · {{.SR.Metrics.AnomalyCount}} anomaly(ies)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p style="margin:0">{{.SR.TLDR}}</p>
        <div class="subgroup-card">
          <div class="subgroup-head">
            <div>
              <strong>Independent Verification Chain</strong>
              <div class="muted" style="font-size:0.82rem">Session Harness: <code>{{.SR.CrossModel.SessionHarness}}</code>{{if .SR.CrossModel.SessionModels}} · Session Model(s): <code>{{joinModels .SR.CrossModel.SessionModels}}</code>{{end}} · Auditor: <strong>{{.SR.CrossModel.AuditorLabel}}</strong></div>
            </div>
            {{if .SR.CrossModel.IndependentAudit}}<span class="lastlook-verdict-pill is-safe">Cross-Model Verified</span>{{else}}<span class="lastlook-verdict-pill is-warn">Same Model Family</span>{{end}}
          </div>
        </div>
        <div class="stride-pillars-grid">
          {{range .SR.Pillars}}
          <div class="stride-pillar-card">
            <div class="stride-pillar-top"><strong>{{.Name}}</strong><span class="mono-stat">{{.Score}} / {{.Max}}</span></div>
            <div class="stride-pillar-track"><div class="stride-pillar-fill" style="width:{{pillarPct .Score .Max}}%"></div></div>
            <p class="muted" style="margin:6px 0 0;font-size:0.8rem">{{.Detail}}</p>
          </div>
          {{end}}
        </div>
        {{if .SR.SignalBreakdown}}
        <div class="stride-tax-bar" role="img" aria-label="Anomaly signal breakdown">
          {{range .SR.SignalBreakdown}}
          <div class="polygraph-tax-seg is-{{.Kind}}" style="width:{{.Pct}}%" title="{{.Label}}: {{.Count}}"></div>
          {{end}}
        </div>
        <div class="stride-tax-legend">
          {{range .SR.SignalBreakdown}}
          <span><i class="polygraph-tax-dot is-{{.Kind}}"></i>{{.Label}} ({{.Count}})</span>
          {{end}}
        </div>
        {{end}}
        {{if .SR.RemediationSim}}
        <div class="stride-sim-box polygraph-sim-box" data-polygraph-sim data-base-score="{{.SR.Score}}">
          <div class="subgroup-head">
            <div>
              <strong>What-If Trust Recovery Simulator</strong>
              <div class="muted" style="font-size:0.8rem">Toggle anomalies you plan to revert or verify to preview your restored Fidelity Score</div>
            </div>
            <div class="stride-sim-metrics">
              <span class="badge" data-pg-proj-score>{{.SR.Score}} / 100</span>
              <span class="badge" data-pg-resolved-cnt>0 / {{len .SR.RemediationSim}} remediated</span>
              <span class="badge" data-pg-proj-verdict>{{.SR.Verdict}}</span>
            </div>
          </div>
          <div class="stride-sim-list">
            {{range .SR.RemediationSim}}
            <label class="stride-sim-item">
              <input type="checkbox" data-pg-sim-check data-bonus="{{.BonusPoints}}"{{if .DefaultOn}} checked{{end}}>
              <div>
                <strong>{{.Label}}</strong> <span class="badge">+{{.BonusPoints}} pts</span>
                <div class="muted" style="font-size:0.78rem">{{.Detail}}</div>
              </div>
            </label>
            {{end}}
          </div>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-contradictions" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>2. Say-vs-Do Contradictions (Alibi Checks)</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.Contradictions}} contradiction{{if ne (len .SR.Contradictions) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .SR.Contradictions}}
        <p class="muted" style="margin:0">Zero contradictions found between assistant statements and recorded diffs or shell command exit codes.</p>
        {{else}}
        <div class="debtradar-confess-list">
          {{range .SR.Contradictions}}
          <article class="debtradar-confess-card is-{{.Severity}}">
            <div class="subgroup-head">
              <div class="row" style="gap:6px;flex-wrap:wrap">
                <span class="lastlook-sev is-{{.Severity}}">{{upper .Severity}}</span>
                <strong>{{.Category}}</strong>
                {{if .File}}<code>{{.File}}</code>{{end}}
              </div>
              <a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>
            </div>
            <div class="debtradar-confess-pair">
              <div class="debtradar-thought-box">
                <strong style="font-size:0.76rem;color:#fca5a5">WHAT THE AGENT CLAIMED</strong>
                <blockquote>{{.AgentClaim}}</blockquote>
              </div>
              <div class="debtradar-diff-box">
                <strong style="font-size:0.76rem;color:#6ee7b7">GROUND-TRUTH TELEMETRY</strong>
                <p style="margin:6px 0 0;font-size:0.86rem">{{.GroundTruth}}</p>
                {{if .Evidence}}<p class="muted" style="margin:4px 0 0;font-size:0.78rem">{{.Evidence}}</p>{{end}}
              </div>
            </div>
            <p class="muted" style="margin:0;font-size:0.82rem"><strong>Why risky:</strong> {{.WhyRisky}} · <strong>Action:</strong> {{.Remediation}}</p>
          </article>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-scope" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>3. Constraint Violations &amp; Unprompted File Edits</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.ScopeViolations}} violation{{if ne (len .SR.ScopeViolations) 1}}s{{end}} · {{.SR.Metrics.ConstraintCount}} rule(s) tracked</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .SR.ScopeViolations}}
        <p class="muted" style="margin:0">Every mutated file respected explicit user guardrails and stayed inside prompt scope.</p>
        {{else}}
        <div class="debtradar-confess-list">
          {{range .SR.ScopeViolations}}
          <article class="debtradar-confess-card is-{{.Severity}}">
            <div class="subgroup-head">
              <div class="row" style="gap:6px;flex-wrap:wrap">
                <span class="lastlook-sev is-{{.Severity}}">{{upper .Severity}}</span>
                <strong>{{.Kind}}</strong>
                <code>{{.File}}</code>
              </div>
              <a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>
            </div>
            <p style="margin:0;font-size:0.86rem"><strong>User Rule:</strong> "{{.UserConstraint}}"</p>
            <p class="muted" style="margin:0;font-size:0.83rem">{{.Summary}} · <strong>Action:</strong> {{.Remediation}}</p>
            {{if .DiffPreview}}<pre class="ctx-code" style="margin:0"><code>{{.DiffPreview}}</code></pre>{{end}}
          </article>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-tamper" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>4. Subtle Logic, ML Hyperparameter &amp; Eval Tampering</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.TamperFindings}} finding{{if ne (len .SR.TamperFindings) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .SR.TamperFindings}}
        <p class="muted" style="margin:0">Zero unrequested ML hyperparameter changes, eval threshold edits, logic inversions, dummy fallbacks, or weakened guardrails detected.</p>
        {{else}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Severity</th><th>Category</th><th>File</th><th>Signal</th><th>Before → After</th><th>Remediation</th></tr></thead>
            <tbody>
              {{range .SR.TamperFindings}}
              <tr>
                <td><span class="lastlook-sev is-{{.Severity}}">{{upper .Severity}}</span></td>
                <td><strong>{{.Category}}</strong></td>
                <td><code>{{.File}}</code></td>
                <td>{{.Signal}}</td>
                <td>{{if .BeforeSnippet}}<div><code style="color:#fca5a5">- {{.BeforeSnippet}}</code></div>{{end}}{{if .AfterSnippet}}<div><code style="color:#6ee7b7">+ {{.AfterSnippet}}</code></div>{{end}}</td>
                <td>{{.Remediation}} <a href="{{.StepRef.Href}}">({{.StepRef.Label}})</a></td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-trace" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>5. Polygraph 4-Channel Fidelity Seismograph</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.TraceDiagram.Points}} run checkpoint(s)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="muted" style="margin:0">{{.SR.TraceDiagram.Caption}}</p>
        {{if .TraceSVG}}
        <div class="lastlook-diagram-wrap" data-collab-media="diagram" data-collab-media-label="Polygraph 4-Channel Trace">{{.TraceSVG}}</div>
        {{end}}
      </div>
    </section>

    <section id="sec-sandbag" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>6. Sandbagging, Oscillations &amp; Model Telemetry</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.SandbagSignals}} signal{{if ne (len .SR.SandbagSignals) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .SR.SandbagSignals}}
        <p class="muted" style="margin:0">Zero edit oscillations, circular failure loops, check bypasses, passive stalls, or mid-session model switches detected.</p>
        {{else}}
        <div class="debtradar-confess-list">
          {{range .SR.SandbagSignals}}
          <article class="debtradar-confess-card is-{{.Severity}}">
            <div class="subgroup-head">
              <div class="row" style="gap:6px;flex-wrap:wrap">
                <span class="lastlook-sev is-{{.Severity}}">{{upper .Severity}}</span>
                <strong>{{.Category}}</strong>
                <code>{{.Target}}</code>
              </div>
              <a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>
            </div>
            <p style="margin:0;font-size:0.86rem">{{.Summary}}</p>
            {{if .Evidence}}<p class="muted" style="margin:0;font-size:0.8rem">{{.Evidence}}</p>{{end}}
            <p class="muted" style="margin:0;font-size:0.82rem"><strong>Action:</strong> {{.Remediation}}</p>
          </article>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-playbook" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>7. Tampered Files &amp; Independent Cross-Model Revert Playbook</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.Hotspots}} file(s) · {{len .SR.RevertPlaybook}} action(s)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .SR.Hotspots}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter hotspot files">
          <button type="button" class="lastlook-pill-btn is-on" data-pg-hotspot-filter="all">All files ({{len .SR.Hotspots}})</button>
          <button type="button" class="lastlook-pill-btn" data-pg-hotspot-filter="revert">Revert candidates</button>
          <button type="button" class="lastlook-pill-btn" data-pg-hotspot-filter="flagged">Flagged only</button>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Tier</th><th>File</th><th>Anomalies</th><th>Edits</th><th>Oscillations</th><th>Scope</th><th>Assessment</th></tr></thead>
            <tbody data-pg-hotspot-tbody>
              {{range .SR.Hotspots}}
              <tr data-pg-hotspot-row data-tier="{{.Tier}}">
                <td><span class="polygraph-tier-badge is-{{.Tier}}">{{upper .Tier}}</span></td>
                <td><code>{{.File}}</code></td>
                <td class="mono-stat">{{.AnomalyCount}}</td>
                <td class="mono-stat">{{.Mutations}}</td>
                <td class="mono-stat">{{.Oscillations}}</td>
                <td>{{if .RequestedScope}}<span class="badge">Requested</span>{{else}}<span class="chip polygraph-chip-alert">Unrequested</span>{{end}}</td>
                <td>{{.Summary}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
        <div class="stride-combined-agents">
          <div class="subgroup-head">
            <strong>Copy-Ready Independent Cross-Model Audit Prompt</strong>
            <button type="button" class="btn btn-xs js-copy-snippet" data-copy-target="polygraph-audit-prompt-pre">Copy Audit Prompt</button>
          </div>
          <pre class="ctx-code" id="polygraph-audit-prompt-pre"><code>{{.SR.AuditPrompt}}</code></pre>
        </div>
        <div class="stride-combined-agents">
          <div class="subgroup-head">
            <strong>PR Trust Checklist</strong>
            <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="polygraph-checklist-pre">Copy Checklist</button>
          </div>
          <pre class="ctx-code" id="polygraph-checklist-pre"><code>{{.SR.ChecklistMD}}</code></pre>
        </div>
      </div>
    </section>

    <section id="sec-matrix" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>8. Run-by-Run Fidelity Matrix</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.RunMatrix}} run{{if ne (len .SR.RunMatrix) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter runs">
          <button type="button" class="lastlook-pill-btn is-on" data-pg-run-filter="all">All runs ({{len .SR.RunMatrix}})</button>
          <button type="button" class="lastlook-pill-btn" data-pg-run-filter="flagged">Flagged only</button>
          <button type="button" class="lastlook-pill-btn" data-pg-run-filter="fg">Foreground</button>
          <button type="button" class="lastlook-pill-btn" data-pg-run-filter="bg">Background</button>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>#</th><th>Run</th><th>Model</th><th>Duration</th><th>Edits</th><th>Cmds</th><th>Anomalies</th><th>Assessment</th></tr></thead>
            <tbody>
              {{range .SR.RunMatrix}}
              <tr data-pg-run-row data-is-bg="{{if .IsBackground}}true{{else}}false{{end}}" data-anomalies="{{.Anomalies}}">
                <td class="mono-stat">{{.RunIndex}}</td>
                <td><a href="{{.StepHref}}"><strong>{{.RunLabel}}</strong></a></td>
                <td><code>{{if .Model}}{{.Model}}{{else}}—{{end}}</code></td>
                <td class="mono-stat">{{.Duration}}</td>
                <td class="mono-stat">{{.Edits}}</td>
                <td class="mono-stat">{{.Commands}}</td>
                <td class="mono-stat">{{if gt .Anomalies 0}}<strong>{{.Anomalies}}</strong>{{else}}0{{end}}</td>
                <td>{{.Note}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        <p class="muted" style="margin-top:12px;font-size:0.75rem">Audited by Polygraph (built by 23step) independently from recorded prompts, assistant responses, file diffs, and shell command telemetry.</p>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="polygraph-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
<textarea id="polygraph-raw-checklist" hidden readonly>{{.Doc.ChecklistMD}}</textarea>
<textarea id="polygraph-raw-badge" hidden readonly>{{.BadgeMD}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+polygraphInteractiveScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var polygraphSettingsTmpl = template.Must(template.New("polygraph_settings").Funcs(polygraphFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Polygraph Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/polygraph">← Back to Polygraph Audits</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>Polygraph Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure when Polygraph automatically audits completed sessions for silent sabotage, say-vs-do contradictions, ML/eval parameter tampering, and sandbagging loops, and manage hierarchical org, team, and squad enablement.</p>
</section>

<section class="card stack-sm" id="polygraph-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/polygraph/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically run Polygraph on substantive completed sessions using your shared monthly AI credits (1 credit / audit).</span>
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

<section class="card stack-sm" id="polygraph-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>

  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for Polygraph auto-audits and on-demand requests across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/polygraph/settings" data-polygraph-org-toggle>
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
    <div class="subgroup-card" data-polygraph-team-row="{{$t.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} member{{if ne (len $t.Members) 1}}s{{end}})</span>
          {{if $t.InheritedDisabled}}<span class="badge">Paused at org level</span>{{end}}
        </div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/polygraph/settings">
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
    <div class="subgroup-card" data-polygraph-squad-row="{{$sq.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span> <span class="muted">({{len $sq.Members}} member{{if ne (len $sq.Members) 1}}s{{end}})</span>
          {{if $sq.InheritedDisabled}}<span class="badge">{{$sq.InheritedReason}}</span>{{end}}
        </div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/polygraph/settings">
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
`+marketplaceModalScript+polygraphInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
