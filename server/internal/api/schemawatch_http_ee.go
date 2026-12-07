//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/ee/schemawatch"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) populateListedSessionsSchemaWatch(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	swSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginSchemaWatch)
	if err != nil || !swSub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	swMap := s.accounts.SchemaWatchStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginSchemaWatch, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginSchemaWatch, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].SchemaWatchSubscribed = true
		sessions[i].SchemaWatchEnabled = ownerEn && callerAllowed
		sessions[i].SchemaWatchHref = "/app/marketplace/schemawatch/" + url.PathEscape(sid)
		if doc, found := swMap[sid]; found {
			sessions[i].SchemaWatchStatus = doc.Status
			sessions[i].SchemaWatchScore = doc.Score
			sessions[i].SchemaWatchBreaking = doc.BreakingCount
			sessions[i].SchemaWatchVerdict = doc.Verdict
		}
	}
}

func (s *Server) populateListedStepsSchemaWatch(ctx context.Context, p tenant.Principal, rows []listedStep, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(rows) == 0 {
		return
	}
	swSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginSchemaWatch)
	if err != nil || !swSub.Active(now) {
		return
	}
	sids := make([]string, 0, len(rows))
	for i := range rows {
		swid := effectiveLastLookSessionID(rows[i].SessionID, rows[i].ID)
		rows[i].SchemaWatchSessionID = swid
		if swid != "" {
			sids = append(sids, swid)
		}
	}
	swMap := s.accounts.SchemaWatchStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginSchemaWatch, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range rows {
		swid := rows[i].SchemaWatchSessionID
		if swid == "" {
			continue
		}
		owner := strings.ToLower(strings.TrimSpace(rows[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginSchemaWatch, owner, now)
			ownerCache[owner] = ownerEn
		}
		rows[i].SchemaWatchSubscribed = true
		rows[i].SchemaWatchEnabled = ownerEn && callerAllowed
		rows[i].SchemaWatchHref = "/app/marketplace/schemawatch/" + url.PathEscape(swid)
		if doc, found := swMap[swid]; found {
			rows[i].SchemaWatchStatus = doc.Status
			rows[i].SchemaWatchScore = doc.Score
			rows[i].SchemaWatchBreaking = doc.BreakingCount
			rows[i].SchemaWatchVerdict = doc.Verdict
		}
	}
}

func schemaWatchVerdictClass(verdict, status string) string {
	if status != tenant.SchemaWatchStatusReady {
		if status == tenant.SchemaWatchStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case strings.ToLower(schemawatch.VerdictBackwardCompatible):
		return "is-safe"
	case strings.ToLower(schemawatch.VerdictBreakingChange):
		return "is-blocked"
	default:
		return "is-warn"
	}
}

func schemaWatchScoreTierClass(score, breaking int) string {
	if breaking > 0 || score < 60 {
		return "is-blocked"
	}
	if score >= 85 {
		return "is-safe"
	}
	return "is-warn"
}

func schemaWatchSharePath(doc tenant.SchemaWatchDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/w/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/schemawatch/" + url.PathEscape(doc.SessionID)
}

type schemaWatchFeedItem struct {
	tenant.SchemaWatchDocument
	Href           string
	ShareHref      string
	ShareURL       string
	SessionHref    string
	VerdictClass   string
	ScoreTierClass string
	SurfaceCount   int
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

type schemaWatchFilterState struct {
	View            string
	Query           string
	Verdict         string
	Visibility      string
	Discoverability string
	Author          string
}

func (f schemaWatchFilterState) Href() string {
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
		return "/app/marketplace/schemawatch"
	}
	return "/app/marketplace/schemawatch?" + v.Encode()
}

func (f schemaWatchFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f schemaWatchFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f schemaWatchFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f schemaWatchFilterState) WithoutQuery() string {
	f.Query = ""
	return f.Href()
}

func (f schemaWatchFilterState) WithoutVerdict() string {
	f.Verdict = ""
	return f.Href()
}

func (f schemaWatchFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f schemaWatchFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Verdict != "" || f.Visibility != "" || f.Discoverability != "" || f.Author != ""
}

func (f schemaWatchFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (schemaWatchFilterState{View: nextView}).Href()
}

func (s *Server) schemaWatchFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/schemawatch")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginSchemaWatch)
	swSub, hasSub := subMap[tenant.PluginSchemaWatch]
	if !hasSub || !swSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to SchemaWatch in Session Marketplace to access this plugin")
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

	var docs []tenant.SchemaWatchDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, tenant.PluginSchemaWatch, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListSchemaWatchDocuments(r.Context(), p, tenant.SchemaWatchFilter{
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

	items := make([]schemaWatchFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		var surfaces []schemawatch.ContractSurfaceItem
		_ = json.Unmarshal([]byte(d.SurfacesJSON), &surfaces)
		shPath := schemaWatchSharePath(d)
		items = append(items, schemaWatchFeedItem{
			SchemaWatchDocument: d,
			Href:                "/app/marketplace/schemawatch/" + url.PathEscape(d.SessionID),
			ShareHref:           shPath,
			ShareURL:            baseURL + shPath,
			SessionHref:         tenant.SessionHrefForID(d.SessionID),
			VerdictClass:        schemaWatchVerdictClass(d.Verdict, d.Status),
			ScoreTierClass:      schemaWatchScoreTierClass(d.Score, d.BreakingCount),
			SurfaceCount:        len(surfaces),
			RepoDisplay:         formatRepoBranch(d.GitRepo, d.GitBranch),
			UpdatedDisplay:      formatShortDate(d.UpdatedAt),
			CanManage:           callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, docSessionSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":    swSub,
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
	filter := schemaWatchFilterState{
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
	if err := schemaWatchFeedTmpl.Execute(w, map[string]any{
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
		log.Printf("schemawatch feed page: %v", err)
	}
}

func (s *Server) schemaWatchSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/schemawatch/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "schemawatch_settings")
	swSub, hasSub := subMap[tenant.PluginSchemaWatch]
	if !hasSub || !swSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to SchemaWatch in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginSchemaWatch, swSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginSchemaWatch, p.Email, now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     swSub,
			"org_enabled":      swSub.Enabled,
			"trigger_mode":     swSub.TriggerMode,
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
	if err := schemaWatchSettingsTmpl.Execute(w, map[string]any{
		"Org":              org,
		"PlanName":         s.effectivePlan(org).Name,
		"Subbar":           subbar,
		"Sub":              swSub,
		"TriggerModeLabel": triggerModeLabel(swSub.TriggerMode),
		"CanManageOrg":     canManageOrg,
		"IsTeamAdmin":      isTeamAdmin,
		"Teams":            teamsView,
		"Squads":           squadsView,
		"EffectiveForMe":   effMe,
		"BlockedReason":    blockedReason,
		"Notice":           marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":           s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("schemawatch settings page: %v", err)
	}
}

func (s *Server) resolveSchemaWatchDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.SchemaWatchDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetSchemaWatchDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginSchemaWatch)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to SchemaWatch in Session Marketplace")
				}
				return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This SchemaWatch check is not shared with you")
			}
			return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicSchemaWatchDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginSchemaWatch); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This SchemaWatch check is not shared with you")
			}
			return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this SchemaWatch check")
			return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginSchemaWatch)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to SchemaWatch in Session Marketplace")
		}
		return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.SchemaWatchDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This SchemaWatch check is not shared with you")
		}
		return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginSchemaWatch, id, now); lazyOK {
		if got, gerr := s.accounts.GetSchemaWatchDocument(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginSchemaWatch, quotaMsg)
		return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.SchemaWatchDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) schemaWatchDocPage(w http.ResponseWriter, r *http.Request) {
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

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveSchemaWatchDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sw schemawatch.StructuredSchemaWatch
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sw)
	diagramSVG := template.HTML(schemawatch.RenderDiagramSVG(sw.Diagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := schemaWatchSharePath(doc)
	shareURL := strings.TrimRight(s.base(r), "/") + shPath
	collab, hyd := s.collabForSchemaWatch(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"document":        doc,
			"structured":      sw,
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
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginSchemaWatch)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := schemaWatchDocTmpl.Execute(w, map[string]any{
		"SEOHead":        buildPluginDocSEO(w, doc.Visibility, doc.Title, "SchemaWatch", doc.Verdict, shareURL),
		"Org":            org,
		"PlanName":       planName,
		"ShowSubbar":     inSameOrg && sameOrgSub,
		"InSameOrg":      inSameOrg,
		"CanManage":      canManage,
		"Subbar":         subbar,
		"Collab":         collab,
		"Doc":            doc,
		"SW":             sw,
		"DiagramSVG":     diagramSVG,
		"VerdictClass":   schemaWatchVerdictClass(doc.Verdict, doc.Status),
		"ScoreTierClass": schemaWatchScoreTierClass(doc.Score, doc.BreakingCount),
		"RepoDisplay":    formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":       shareURL,
		"SessionHref":    tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":   "/app/marketplace/schemawatch/" + url.PathEscape(doc.SessionID) + "/generate",
		"Header":         s.publicPluginHeader(r, headerSection, tenant.PluginSchemaWatch, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("schemawatch doc page: %v", err)
	}
}

func (s *Server) patchSchemaWatchDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetSchemaWatchAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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

	s.notifyLive(p.OrgID, "schemawatch_updated", updated.SessionID)
	shPath := schemaWatchSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"schemawatch_url": baseURL + "/app/marketplace/schemawatch/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func (s *Server) checkSchemaWatchRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginSchemaWatch, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginSchemaWatch, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) schemaWatchRequestOnDemand(w http.ResponseWriter, r *http.Request) {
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginSchemaWatch)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "SchemaWatch subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginSchemaWatch, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginSchemaWatch, creditMsg)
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
	if allowed, reason := s.checkSchemaWatchRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertSchemaWatchDocument(r.Context(), tenant.SchemaWatchDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.SchemaWatchStatusQueued,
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
	s.notifyLive(p.OrgID, "schemawatch_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	go func() {
		time.Sleep(100 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionNow(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginSchemaWatch, true)
		}
	}()

	targetHref := "/app/marketplace/schemawatch/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.SchemaWatchStatusQueued,
			"url":        targetHref,
			"message":    "SchemaWatch contract check requested — ready momentarily.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) schemaWatchGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginSchemaWatch, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginSchemaWatch)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "SchemaWatch subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginSchemaWatch, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginSchemaWatch, creditMsg)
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
	if allowed, reason := s.checkSchemaWatchRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertSchemaWatchDocument(r.Context(), tenant.SchemaWatchDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.SchemaWatchStatusQueued,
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
	s.notifyLive(p.OrgID, "schemawatch_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionNow(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginSchemaWatch, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetSchemaWatchDocument(r.Context(), p, sessionID); derr == nil {
			if doc.Status == tenant.SchemaWatchStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/schemawatch/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetSchemaWatchDocument(r.Context(), p, sessionID)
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

var schemaWatchFuncs = template.FuncMap{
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
	"compatBadgeClass": func(c string) string {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case "breaking", "high", "critical", "missing-down", "missing-rls":
			return "is-high"
		case "review", "medium", "expand-contract", "drift":
			return "is-medium"
		default:
			return "is-verified"
		}
	},
}

const schemaWatchInteractiveScript = `<script>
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

  var copyMdBtn = document.getElementById("copy-sw-md-btn");
  var mdSrc = document.getElementById("sw-raw-markdown");
  if (copyMdBtn && mdSrc) {
    copyMdBtn.addEventListener("click", function () {
      copyText(mdSrc.value || mdSrc.textContent || "", function () {
        copyMdBtn.textContent = "Copied Markdown!";
        setTimeout(function () { copyMdBtn.textContent = "Copy Markdown"; }, 1800);
      });
    });
  }

  var copyUpgradeBtn = document.getElementById("copy-sw-upgrade-btn");
  var upSrc = document.getElementById("sw-raw-upgrade");
  if (copyUpgradeBtn && upSrc) {
    copyUpgradeBtn.addEventListener("click", function () {
      copyText(upSrc.value || upSrc.textContent || "", function () {
        var orig = copyUpgradeBtn.getAttribute("data-orig") || "Copy Upgrade Checklist";
        copyUpgradeBtn.setAttribute("data-orig", orig);
        copyUpgradeBtn.textContent = "Copied Checklist!";
        setTimeout(function () { copyUpgradeBtn.textContent = orig; }, 1800);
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

  // SchemaWatch sharing PATCH controls (data-sw-access)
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
  document.querySelectorAll("[data-sw-access]").forEach(function (box) {
    var sid = box.getAttribute("data-sw-access") || "";
    var vSel = box.querySelector(".js-sw-vis");
    var dSel = box.querySelector(".js-sw-disc");
    var noteEl = box.querySelector("[data-sw-access-status]");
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
      fetch("/app/marketplace/schemawatch/" + encodeURIComponent(sid), {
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
          var vc = cardOrHero.querySelector("[data-sw-vis-chip]");
          if (vc) { vc.textContent = nv; vc.className = "chip chip-vis chip-vis-" + nv; }
          var dc = cardOrHero.querySelector("[data-sw-disc-chip]");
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

  // Section 2: Findings filter
  var fBtns = document.querySelectorAll("[data-sw-finding-filter]");
  fBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-sw-finding-filter") || "all";
      fBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-sw-finding-card]").forEach(function (c) {
        var sev = c.getAttribute("data-sw-finding-card") || "";
        c.hidden = !(
          mode === "all" ||
          (mode === "breaking" && (sev === "critical" || sev === "high")) ||
          (mode === "advisory" && (sev === "medium" || sev === "low")) ||
          (mode === "verified" && sev === "verified")
        );
      });
    });
  });

  // Section 3: Surface Compatibility filter
  var sBtns = document.querySelectorAll("[data-sw-surface-filter]");
  sBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-sw-surface-filter") || "all";
      sBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("tr[data-sw-surface-row]").forEach(function (r) {
        var compat = r.getAttribute("data-compat") || "";
        r.hidden = !(mode === "all" || compat === mode);
      });
    });
  });

  // Section 7: Contract Diff tier filter
  var dBtns = document.querySelectorAll("[data-sw-diff-filter]");
  dBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-sw-diff-filter") || "all";
      dBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-sw-diff-card]").forEach(function (c) {
        var tier = c.getAttribute("data-sw-diff-card") || "";
        c.hidden = !(mode === "all" || tier === mode);
      });
    });
  });
})();
</script>`

var schemaWatchFeedTmpl = template.Must(template.New("schemawatch_feed").Funcs(schemaWatchFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>SchemaWatch · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>SchemaWatch Checks</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">{{if eq .View "squad"}}Shared SchemaWatch contract checks listed in your squads{{else if eq .View "team"}}Shared SchemaWatch contract checks listed in your teams{{else if eq .View "org"}}Shared SchemaWatch contract checks listed across your organization{{else if eq .View "shared"}}Shared SchemaWatch checks recorded by {{.Author}}{{else}}API compatibility scores, database migration safety checks, and config/CLI drift alerts for completed 23step sessions.{{end}}</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="SchemaWatch feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form id="sw-filter-form" class="steps-search" method="GET" action="/app/marketplace/schemawatch" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search SchemaWatch checks by endpoint, table, migration, env var, repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Verdict}} is-active{{end}}" title="Filter by SchemaWatch compatibility verdict"><span class="facet-kicker">Verdict</span><select name="verdict" data-lastlook-autosubmit="1" aria-label="Verdict"><option value=""{{if not .Verdict}} selected{{end}}>Any verdict</option><option value="Backward Compatible"{{if eq .Verdict "Backward Compatible"}} selected{{end}}>Backward Compatible (85+)</option><option value="Migration & Drift Review"{{if eq .Verdict "Migration & Drift Review"}} selected{{end}}>Migration &amp; Drift Review</option><option value="Breaking Contract Change"{{if eq .Verdict "Breaking Contract Change"}} selected{{end}}>Breaking Contract Change</option></select></label>
      <label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility)"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="sw-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
      <datalist id="sw-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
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
    <strong>Completed sessions ready for SchemaWatch</strong>
    <span class="muted">Audit HTTP routes, wire schemas, database migrations, and config drift on demand from your 7-day completed-session stream</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/schemawatch/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs schemawatch-trigger-btn" type="submit" title="SchemaWatch — Check for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)" data-plugin-tip="SchemaWatch — Check for breaking API routes, wire schema changes, unsafe SQL migrations, and config drift (0–100)">◇ Check with SchemaWatch</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No SchemaWatch contract checks yet</h2>
  <p class="muted">Sessions that touch routes, schemas, migrations, or config appear here automatically in Smart Auto mode, or click <strong>◇ SchemaWatch</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">◇ {{.Score}}/100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Check failed{{else}}⟳ Checking contracts…{{end}}</span>
          {{if gt .BreakingCount 0}}<span class="chip chip-errors has-errors">{{.BreakingCount}} breaking</span>{{end}}
          {{if gt .MigrationCount 0}}<span class="chip schemawatch-chip-mig">{{.MigrationCount}} migration{{if ne .MigrationCount 1}}s{{end}}</span>{{end}}
          {{if gt .DriftCount 0}}<span class="chip chip-must-read">{{.DriftCount}} config drift</span>{{end}}
          {{if gt .SurfaceCount 0}}<span class="chip">{{.SurfaceCount}} surface{{if ne .SurfaceCount 1}}s{{end}}</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <a class="chip chip-vis chip-vis-{{.Visibility}}" data-sw-vis-chip href="{{$.Filter.WithVisibility .Visibility}}">{{.Visibility}}</a>
          <a class="chip chip-disc" data-sw-disc-chip href="{{$.Filter.WithDiscoverability .Discoverability}}">{{.Discoverability}}</a>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-sw-access="{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="SchemaWatch link access (Visibility)">
            <span class="ctrl-label">Visibility</span>
            <select class="js-sw-vis" aria-label="SchemaWatch visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="SchemaWatch feed listing (Discoverability)">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-sw-disc" aria-label="SchemaWatch discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-sw-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable SchemaWatch contract report URL" data-plugin-tip="Copy Link — Copy shareable SchemaWatch contract report URL">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="SchemaWatch Report — Open API contract compatibility, SQL migration safety, blast-radius diagram, and config drift check" data-plugin-tip="SchemaWatch Report — Open API contract compatibility, SQL migration safety, blast-radius diagram, and config drift check">Open SchemaWatch →</a>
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
`+marketplaceModalScript+schemaWatchInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var schemaWatchDocTmpl = template.Must(template.New("schemawatch_doc").Funcs(schemaWatchFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · SchemaWatch Contract Report</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero schemawatch-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/schemawatch">← All SchemaWatch Checks</a> · {{else}}<span>◇ 23step SchemaWatch Report · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">◇ {{.Doc.Score}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Check failed{{else}}⟳ Auditing API, schema &amp; migration compatibility…{{end}}</span>
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        {{if .Doc.Harness}}<span class="chip chip-harness">{{.Doc.Harness}}</span>{{end}}
        {{if .Doc.ModelName}}<span class="chip chip-model">{{.Doc.ModelName}}</span>{{end}}
        <span class="chip">{{.Doc.RunCount}} run(s) · {{.Doc.StepCount}} steps</span>
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}" data-sw-vis-chip>{{.Doc.Visibility}}</span>
        <span class="chip chip-disc" data-sw-disc-chip>{{.Doc.Discoverability}}</span>
      </div>
      <h1 style="margin:0">{{.Doc.Title}}</h1>
      {{if .SW.VerdictReason}}<p class="lastlook-verdict-reason">{{.SW.VerdictReason}}</p>{{end}}
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-sw-access="{{.Doc.SessionID}}">
        <label class="ctrl-pill ctrl-pill-sm" title="SchemaWatch link access (Visibility)">
          <span class="ctrl-label">Visibility</span>
          <select id="sw-visibility" class="js-sw-vis" aria-label="SchemaWatch visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm" title="SchemaWatch feed listing (Discoverability)">
          <span class="ctrl-label">Discoverability</span>
          <select id="sw-discoverability" class="js-sw-disc" aria-label="SchemaWatch discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-sw-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" id="copy-sw-upgrade-btn" class="ghost btn btn-sm" title="Copy Upgrade Checklist — Copy PR contract sign-off and expand-contract rollout checklist" data-plugin-tip="Copy Upgrade Checklist — Copy PR contract sign-off and expand-contract rollout checklist">Copy Upgrade Checklist</button>
      <button type="button" id="copy-sw-md-btn" class="ghost btn btn-sm" title="Copy Markdown — Copy full SchemaWatch contract report as Markdown" data-plugin-tip="Copy Markdown — Copy full SchemaWatch contract report as Markdown">Copy Markdown</button>
      <button type="button" id="copy-sw-link-btn" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable SchemaWatch report URL" data-plugin-tip="Copy Link — Copy shareable SchemaWatch report URL">Copy Link</button>
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Re-check — Re-run SchemaWatch contract &amp; migration check on the latest completed session steps" data-plugin-tip="Re-check — Re-run SchemaWatch contract &amp; migration check on the latest completed session steps">↻ Re-check</button>
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Open Session Replay →</a>
      {{end}}
    </div>
  </div>

  {{if eq .Doc.Status "ready"}}
  <div class="stride-kpi-grid">
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Compatibility Score</span>
      <strong class="stride-kpi-val">{{.SW.Score}}<small>/100</small></strong>
      <span class="muted">{{.SW.Verdict}}</span>
    </div>
    <div class="stride-kpi-card{{if eq .SW.Metrics.BreakingChanges 0}} is-accent{{end}}">
      <span class="stride-kpi-kicker">Breaking Changes</span>
      <strong class="stride-kpi-val">{{.SW.Metrics.BreakingChanges}}</strong>
      <span class="muted">{{.SW.Metrics.AdditiveChanges}} additive · {{.SW.Metrics.TotalSurfaces}} total surface(s)</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">DB Migrations &amp; RLS</span>
      <strong class="stride-kpi-val">{{.SW.Metrics.MigrationCount}}</strong>
      <span class="muted">{{.SW.Metrics.DestructiveMigrations}} destructive · {{.SW.Metrics.RLSCoveredTables}} RLS table(s)</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Env &amp; CLI Drift</span>
      <strong class="stride-kpi-val">{{.SW.Metrics.ConfigDriftCount}}</strong>
      <span class="muted">{{.SW.Metrics.VerifiedTestRuns}} passing verification cmd(s)</span>
    </div>
  </div>
  {{end}}
</section>

{{if ne .Doc.Status "ready"}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>SchemaWatch check failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Checking API contracts, schemas &amp; migrations with SchemaWatch…</h2>
    <p class="muted">Inspecting HTTP routes, wire tags, Protobuf/GraphQL/OpenAPI specs, SQL migrations, and env/CLI drift. This page refreshes automatically.</p>
  {{end}}
</section>
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="Report sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Contents</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all">Expand</button>
        <span class="muted" aria-hidden="true">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all">Collapse</button>
      </div>
    </div>
    <a href="#sec-summary" data-toc-link="sec-summary"><span>1. Compatibility Score</span><small>{{.SW.Score}}/100</small></a>
    <a href="#sec-findings" data-toc-link="sec-findings"><span>2. Breaking &amp; Risk Alerts</span><small>{{len .SW.Findings}}</small></a>
    <a href="#sec-surfaces" data-toc-link="sec-surfaces"><span>3. Contract Inventory</span><small>{{len .SW.Surfaces}}</small></a>
    <a href="#sec-migrations" data-toc-link="sec-migrations"><span>4. Migration &amp; Rollback</span><small>{{len .SW.Migrations}}</small></a>
    <a href="#sec-diagram" data-toc-link="sec-diagram"><span>5. Blast-Radius Map</span></a>
    <a href="#sec-drift" data-toc-link="sec-drift"><span>6. Config &amp; CLI Drift</span><small>{{len .SW.DriftItems}}</small></a>
    <a href="#sec-diffs" data-toc-link="sec-diffs"><span>7. Contract Diffs &amp; Tests</span><small>{{len .SW.CodeChanges}}</small></a>
    <a href="#sec-upgrade" data-toc-link="sec-upgrade"><span>8. Upgrade Checklist</span></a>
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-summary" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>1. Compatibility Score &amp; Pillar Breakdown</h2>
        </div>
        <span class="lastlook-sec-summary">{{.SW.Score}}/100 · {{.SW.Verdict}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="lastlook-lead">{{.SW.TLDR}}</p>
        <div class="stride-pillar-grid">
          {{range .SW.Pillars}}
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
      </div>
    </section>

    <section id="sec-findings" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>2. Breaking Changes &amp; Contract Risk Alerts</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SW.Findings}} alert{{if ne (len .SW.Findings) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if gt (len .SW.Findings) 1}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter alerts">
          <button type="button" class="lastlook-pill-btn is-on" data-sw-finding-filter="all">All ({{len .SW.Findings}})</button>
          <button type="button" class="lastlook-pill-btn" data-sw-finding-filter="breaking">Breaking</button>
          <button type="button" class="lastlook-pill-btn" data-sw-finding-filter="advisory">Migration &amp; Drift</button>
          <button type="button" class="lastlook-pill-btn" data-sw-finding-filter="verified">Verified</button>
        </div>
        {{end}}
        <div class="lastlook-findings-grid">
          {{range .SW.Findings}}
          <div class="lastlook-finding-card is-{{.Severity}}" data-sw-finding-card="{{.Severity}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper .Severity}}</span>
              <span class="lastlook-finding-cat">{{.Category}}</span>
              {{if .Surface}}<code class="chip" style="margin-left:auto">{{.Surface}}</code>{{end}}
            </div>
            <h3>{{.Title}}</h3>
            <p>{{.Evidence}}</p>
            {{if .ConsumerImpact}}<p class="muted" style="font-size:0.82rem;margin:4px 0 0"><strong>Consumer / Replica Impact:</strong> {{.ConsumerImpact}}</p>{{end}}
            {{if .SafeRollout}}<p class="stride-shorter-tip"><strong>Safe Rollout:</strong> {{.SafeRollout}}</p>{{end}}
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

    <section id="sec-surfaces" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>3. API, Schema &amp; Wire Contract Inventory</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SW.Surfaces}} surface{{if ne (len .SW.Surfaces) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SW.Surfaces}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter contract surfaces">
          <button type="button" class="lastlook-pill-btn is-on" data-sw-surface-filter="all">All ({{len .SW.Surfaces}})</button>
          <button type="button" class="lastlook-pill-btn" data-sw-surface-filter="breaking">Breaking</button>
          <button type="button" class="lastlook-pill-btn" data-sw-surface-filter="review">Review</button>
          <button type="button" class="lastlook-pill-btn" data-sw-surface-filter="compatible">Backward-compatible</button>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Compatibility</th><th>Kind</th><th>Surface</th><th>Change</th><th>File</th><th>Details &amp; Replay</th></tr></thead>
            <tbody>
              {{range .SW.Surfaces}}
              <tr data-sw-surface-row data-compat="{{.Compatibility}}">
                <td><span class="lastlook-sev-badge {{compatBadgeClass .Compatibility}}">{{upper .Compatibility}}</span></td>
                <td><span class="chip">{{.Kind}}</span></td>
                <td><code>{{.Surface}}</code></td>
                <td><code>{{.Change}}</code></td>
                <td><code>{{.File}}</code></td>
                <td>
                  <div>{{.Detail}}</div>
                  {{if .StepRef.Href}}<div style="margin-top:4px"><a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a></div>{{end}}
                </td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{else}}
        <p class="muted">No HTTP route, JSON struct tag, Protobuf, GraphQL, OpenAPI, SQL DDL, or CLI flag surfaces were modified in this session.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-migrations" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>4. Database Migration &amp; Rollback Safety</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SW.Migrations}} migration{{if ne (len .SW.Migrations) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .SW.Migrations}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Target</th><th>DDL Operation</th><th>Lock Risk</th><th>Rollback</th><th>RLS</th><th>Assessment &amp; Rollback Snippet</th></tr></thead>
            <tbody>
              {{range $idx, $m := .SW.Migrations}}
              <tr>
                <td><strong><code>{{$m.Target}}</code></strong><div class="muted" style="font-size:0.74rem"><code>{{$m.File}}</code></div></td>
                <td><code>{{$m.Operation}}</code></td>
                <td><span class="lastlook-sev-badge {{compatBadgeClass $m.LockRisk}}">{{upper $m.LockRisk}}</span></td>
                <td><span class="lastlook-sev-badge {{compatBadgeClass $m.RollbackStatus}}">{{$m.RollbackStatus}}</span></td>
                <td><span class="lastlook-sev-badge {{compatBadgeClass $m.RLSStatus}}">{{$m.RLSStatus}}</span></td>
                <td>
                  <div>{{$m.Detail}}</div>
                  {{if $m.RollbackSQL}}
                  <div class="schemawatch-sql-box">
                    <pre class="ctx-code" id="sw-mig-sql-{{$idx}}"><code>{{$m.RollbackSQL}}</code></pre>
                    <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="sw-mig-sql-{{$idx}}">Copy SQL</button>
                  </div>
                  {{end}}
                </td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{else}}
        <p class="muted">Zero SQL migrations or database schema alterations recorded in this session.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-diagram" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>5. Contract Dependency &amp; Blast-Radius Diagram</h2>
        </div>
        <span class="lastlook-sec-summary">Surface → Gate → Consumers</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-diagram-bar">
          {{if .SW.Diagram.Caption}}<p class="muted" style="margin:0">{{.SW.Diagram.Caption}}</p>{{else}}<span></span>{{end}}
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
        {{if .SW.Diagram.Mermaid}}
        <details class="lastlook-mermaid-details">
          <summary>View Mermaid source</summary>
          <pre class="ctx-code"><code>{{.SW.Diagram.Mermaid}}</code></pre>
        </details>
        {{end}}
      </div>
    </section>

    <section id="sec-drift" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>6. Config, Environment Variable &amp; CLI Flag Drift</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SW.DriftItems}} config surface{{if ne (len .SW.DriftItems) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SW.DriftItems}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Status</th><th>Kind</th><th>Name</th><th>Change</th><th>Source File</th><th>Deploy / Docs Parity</th></tr></thead>
            <tbody>
              {{range .SW.DriftItems}}
              <tr>
                <td><span class="lastlook-sev-badge {{compatBadgeClass .Status}}">{{upper .Status}}</span></td>
                <td><span class="chip">{{.Kind}}</span></td>
                <td><code>{{.Name}}</code></td>
                <td><code>{{.Change}}</code></td>
                <td><code>{{.CodeFile}}</code></td>
                <td>
                  <div>{{.Note}}</div>
                  {{if .SyncedTargets}}<div class="chips" style="margin-top:4px">{{range .SyncedTargets}}<span class="chip">✓ {{.}}</span>{{end}}</div>{{end}}
                  {{if .MissingTargets}}<div class="chips" style="margin-top:4px">{{range .MissingTargets}}<span class="chip chip-must-read">Missing: {{.}}</span>{{end}}</div>{{end}}
                </td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{else}}
        <p class="muted">No environment variables or CLI flags were added or removed in this session.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-diffs" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>7. Triaged Contract Diffs &amp; Verification Commands</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SW.CodeChanges}} file{{if ne (len .SW.CodeChanges) 1}}s{{end}} · {{len .SW.Commands}} cmd{{if ne (len .SW.Commands) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .SW.CodeChanges}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter diff files">
          <button type="button" class="lastlook-pill-btn is-on" data-sw-diff-filter="all">All files ({{len .SW.CodeChanges}})</button>
          <button type="button" class="lastlook-pill-btn" data-sw-diff-filter="breaking">Breaking</button>
          <button type="button" class="lastlook-pill-btn" data-sw-diff-filter="migration">Migrations</button>
          <button type="button" class="lastlook-pill-btn" data-sw-diff-filter="contract">Contracts</button>
          <button type="button" class="lastlook-pill-btn" data-sw-diff-filter="tests">Tests &amp; Deploy</button>
        </div>
        <div class="stack-sm">
          {{range .SW.CodeChanges}}
          <details class="card schemawatch-diff-card" data-sw-diff-card="{{.Tier}}" {{if or (eq .Tier "breaking") (eq .Tier "migration")}}open{{end}}>
            <summary class="subgroup-head" style="cursor:pointer">
              <div class="row" style="gap:8px">
                <span class="lastlook-sev-badge {{compatBadgeClass .Tier}}">{{.Badge}}</span>
                <code>{{.File}}</code>
                <span class="muted">{{.Summary}}</span>
              </div>
              <a class="ghost btn btn-xs" href="{{.StepHref}}">Replay →</a>
            </summary>
            {{if .DiffHunk}}<pre class="ctx-code" style="margin-top:8px"><code>{{.DiffHunk}}</code></pre>{{end}}
          </details>
          {{end}}
        </div>
        {{end}}

        {{if .SW.Commands}}
        <h3 style="margin:10px 0 0">Verification Commands ({{len .SW.Commands}})</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Run</th><th>Category</th><th>Status</th><th>Command</th><th>Assessment</th><th>Replay</th></tr></thead>
            <tbody>
              {{range .SW.Commands}}
              <tr>
                <td><strong>{{.RunLabel}}</strong></td>
                <td><span class="chip">{{.Category}}</span></td>
                <td><span class="chip {{if .Passed}}is-safe{{else}}chip-errors has-errors{{end}}">{{.ExitLabel}}</span></td>
                <td><code>{{.Command}}</code></td>
                <td>{{.Assessment}}</td>
                <td><a class="ghost btn btn-xs" href="{{.StepHref}}">Open →</a></td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-upgrade" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>8. Copy-Ready PR Contract &amp; Upgrade Checklist</h2>
        </div>
        <span class="lastlook-sec-summary">Markdown export</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="stride-combined-agents">
          <div class="subgroup-head">
            <strong>Pull Request &amp; Release Rollout Checklist</strong>
            <button type="button" class="btn btn-xs js-copy-snippet" data-copy-target="sw-upgrade-notes-pre">Copy checklist</button>
          </div>
          <pre class="ctx-code" id="sw-upgrade-notes-pre"><code>{{.SW.UpgradeNotes}}</code></pre>
        </div>
        <p class="muted" style="margin-top:8px;font-size:0.75rem">Checked by SchemaWatch (built by 23step) strictly from 23step session data.</p>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="sw-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
<textarea id="sw-raw-upgrade" hidden readonly>{{.Doc.UpgradeNotes}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+schemaWatchInteractiveScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var schemaWatchSettingsTmpl = template.Must(template.New("schemawatch_settings").Funcs(schemaWatchFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>SchemaWatch Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/schemawatch">← Back to SchemaWatch Checks</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>SchemaWatch Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure when SchemaWatch automatically audits completed sessions for breaking API, wire schema, database migration, and config/CLI drift changes, and manage hierarchical org, team, and squad enablement.</p>
</section>

<section class="card stack-sm" id="schemawatch-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/schemawatch/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto (Contract Paths)</strong>
          <span>Automatically run SchemaWatch whenever a completed session edits HTTP routes, OpenAPI/GraphQL/Protobuf schemas, JSON wire structs, SQL migrations, or env/CLI flags (switches to On-demand automatically if your 150 monthly included checks are reached).</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-check completed sessions whose concluding run executes a <code>git push</code> or creates/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Never auto-trigger on session completion. Contract checks run only when requested from Sessions or Runs.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Automatically check every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently set to <strong>{{.TriggerModeLabel}}</strong>. Only an organization admin can change the organization-wide trigger mode.</p>
  {{end}}
</section>

<section class="card stack-sm" id="schemawatch-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>

  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for SchemaWatch auto-checks and on-demand requests across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/schemawatch/settings" data-sw-org-toggle>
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
    <div class="subgroup-card" data-sw-team-row="{{$t.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} member{{if ne (len $t.Members) 1}}s{{end}})</span>
          {{if $t.InheritedDisabled}}<span class="badge">Paused at org level</span>{{end}}
        </div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/schemawatch/settings">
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
    <div class="subgroup-card" data-sw-squad-row="{{$sq.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span> <span class="muted">({{len $sq.Members}} member{{if ne (len $sq.Members) 1}}s{{end}})</span>
          {{if $sq.InheritedDisabled}}<span class="badge">{{$sq.InheritedReason}}</span>{{end}}
        </div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/schemawatch/settings">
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
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
