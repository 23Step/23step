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
	"github.com/23Step/23step/server/ee/debtradar"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) populateListedSessionsDebtRadar(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	drSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginDebtRadar)
	if err != nil || !drSub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	dMap := s.accounts.DebtRadarStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginDebtRadar, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginDebtRadar, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].DebtRadarSubscribed = true
		sessions[i].DebtRadarEnabled = ownerEn && callerAllowed
		sessions[i].DebtRadarHref = "/app/marketplace/debtradar/" + url.PathEscape(sid)
		if doc, found := dMap[sid]; found {
			sessions[i].DebtRadarStatus = doc.Status
			sessions[i].DebtRadarScore = doc.Score
			sessions[i].DebtRadarShortcuts = doc.ShortcutCount
			sessions[i].DebtRadarVerdict = doc.Verdict
		}
	}
}

func (s *Server) populateListedStepsDebtRadar(ctx context.Context, p tenant.Principal, rows []listedStep, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(rows) == 0 {
		return
	}
	drSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginDebtRadar)
	if err != nil || !drSub.Active(now) {
		return
	}
	sids := make([]string, 0, len(rows))
	for i := range rows {
		ssid := effectiveLastLookSessionID(rows[i].SessionID, rows[i].ID)
		rows[i].DebtRadarSessionID = ssid
		if ssid != "" {
			sids = append(sids, ssid)
		}
	}
	dMap := s.accounts.DebtRadarStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginDebtRadar, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range rows {
		ssid := rows[i].DebtRadarSessionID
		if ssid == "" {
			continue
		}
		owner := strings.ToLower(strings.TrimSpace(rows[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginDebtRadar, owner, now)
			ownerCache[owner] = ownerEn
		}
		rows[i].DebtRadarSubscribed = true
		rows[i].DebtRadarEnabled = ownerEn && callerAllowed
		rows[i].DebtRadarHref = "/app/marketplace/debtradar/" + url.PathEscape(ssid)
		if doc, found := dMap[ssid]; found {
			rows[i].DebtRadarStatus = doc.Status
			rows[i].DebtRadarScore = doc.Score
			rows[i].DebtRadarShortcuts = doc.ShortcutCount
			rows[i].DebtRadarVerdict = doc.Verdict
		}
	}
}

func debtRadarVerdictClass(verdict, status string) string {
	if status != tenant.DebtRadarStatusReady {
		if status == tenant.DebtRadarStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case strings.ToLower(debtradar.VerdictClean):
		return "is-safe"
	case strings.ToLower(debtradar.VerdictHold):
		return "is-blocked"
	default:
		return "is-warn"
	}
}

func debtRadarScoreTierClass(score int) string {
	if score >= 85 {
		return "is-safe"
	}
	if score >= 60 {
		return "is-warn"
	}
	return "is-blocked"
}

func formatDebtRadarMins(mins int) string {
	if mins <= 0 {
		return "0m"
	}
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	h := mins / 60
	rem := mins % 60
	if rem == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, rem)
}

func debtRadarSharePath(doc tenant.DebtRadarDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/d/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/debtradar/" + url.PathEscape(doc.SessionID)
}

type debtRadarFeedItem struct {
	tenant.DebtRadarDocument
	Href           string
	ShareHref      string
	ShareURL       string
	SessionHref    string
	VerdictClass   string
	ScoreTierClass string
	PaydownLabel   string
	MustFixCount   int
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

type debtRadarFilterState struct {
	View            string
	Query           string
	Verdict         string
	Visibility      string
	Discoverability string
	Author          string
}

func (f debtRadarFilterState) Href() string {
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
		return "/app/marketplace/debtradar"
	}
	return "/app/marketplace/debtradar?" + v.Encode()
}

func (f debtRadarFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f debtRadarFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f debtRadarFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f debtRadarFilterState) WithoutQuery() string {
	f.Query = ""
	return f.Href()
}

func (f debtRadarFilterState) WithoutVerdict() string {
	f.Verdict = ""
	return f.Href()
}

func (f debtRadarFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f debtRadarFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Verdict != "" || f.Visibility != "" || f.Discoverability != "" || f.Author != ""
}

func (f debtRadarFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (debtRadarFilterState{View: nextView}).Href()
}

func (s *Server) debtradarFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/debtradar")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginDebtRadar)
	drSub, hasSub := subMap[tenant.PluginDebtRadar]
	if !hasSub || !drSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to DebtRadar in Session Marketplace to access this plugin")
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

	var docs []tenant.DebtRadarDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, tenant.PluginDebtRadar, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListDebtRadarDocuments(r.Context(), p, tenant.DebtRadarFilter{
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

	items := make([]debtRadarFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		var hotspots []debtradar.DebtHotspotFile
		_ = json.Unmarshal([]byte(d.HotspotsJSON), &hotspots)
		mustFixCnt := 0
		for _, h := range hotspots {
			if h.Tier == "must-fix" {
				mustFixCnt++
			}
		}
		shPath := debtRadarSharePath(d)
		items = append(items, debtRadarFeedItem{
			DebtRadarDocument: d,
			Href:              "/app/marketplace/debtradar/" + url.PathEscape(d.SessionID),
			ShareHref:         shPath,
			ShareURL:          baseURL + shPath,
			SessionHref:       tenant.SessionHrefForID(d.SessionID),
			VerdictClass:      debtRadarVerdictClass(d.Verdict, d.Status),
			ScoreTierClass:    debtRadarScoreTierClass(d.Score),
			PaydownLabel:      formatDebtRadarMins(d.PaydownMinutes),
			MustFixCount:      mustFixCnt,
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
			"subscription":    drSub,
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
	filter := debtRadarFilterState{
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
	if err := debtradarFeedTmpl.Execute(w, map[string]any{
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
		log.Printf("debtradar feed page: %v", err)
	}
}

func (s *Server) debtradarSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/debtradar/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "debtradar_settings")
	drSub, hasSub := subMap[tenant.PluginDebtRadar]
	if !hasSub || !drSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to DebtRadar in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginDebtRadar, drSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginDebtRadar, p.Email, now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     drSub,
			"org_enabled":      drSub.Enabled,
			"trigger_mode":     drSub.TriggerMode,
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
	if err := debtradarSettingsTmpl.Execute(w, map[string]any{
		"Org":              org,
		"PlanName":         s.effectivePlan(org).Name,
		"Subbar":           subbar,
		"Sub":              drSub,
		"TriggerModeLabel": triggerModeLabel(drSub.TriggerMode),
		"CanManageOrg":     canManageOrg,
		"IsTeamAdmin":      isTeamAdmin,
		"Teams":            teamsView,
		"Squads":           squadsView,
		"EffectiveForMe":   effMe,
		"BlockedReason":    blockedReason,
		"Notice":           marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":           s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("debtradar settings page: %v", err)
	}
}

func (s *Server) resolveDebtRadarDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.DebtRadarDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetDebtRadarDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginDebtRadar)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to DebtRadar in Session Marketplace")
				}
				return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This DebtRadar scan is not shared with you")
			}
			return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicDebtRadarDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginDebtRadar); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This DebtRadar scan is not shared with you")
			}
			return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this DebtRadar scan")
			return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginDebtRadar)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to DebtRadar in Session Marketplace")
		}
		return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.DebtRadarDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This DebtRadar scan is not shared with you")
		}
		return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginDebtRadar, id, now); lazyOK {
		if got, gerr := s.accounts.GetDebtRadarDocument(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginDebtRadar, quotaMsg)
		return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.DebtRadarDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) debtradarDocPage(w http.ResponseWriter, r *http.Request) {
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

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveDebtRadarDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sr debtradar.StructuredDebtRadar
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sr)
	diagramSVG := template.HTML(debtradar.RenderDiagramSVG(sr.Diagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := debtRadarSharePath(doc)
	shareURL := strings.TrimRight(s.base(r), "/") + shPath
	collab, hyd := s.collabForDebtRadar(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"document":        doc,
			"structured":      sr,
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
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginDebtRadar)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := debtradarDocTmpl.Execute(w, map[string]any{
		"SEOHead":        buildPluginDocSEO(w, doc.Visibility, doc.Title, "DebtRadar", doc.Verdict, shareURL),
		"Org":            org,
		"PlanName":       planName,
		"ShowSubbar":     inSameOrg && sameOrgSub,
		"InSameOrg":      inSameOrg,
		"CanManage":      canManage,
		"Subbar":         subbar,
		"Collab":         collab,
		"Doc":            doc,
		"SR":             sr,
		"DiagramSVG":     diagramSVG,
		"VerdictClass":   debtRadarVerdictClass(doc.Verdict, doc.Status),
		"ScoreTierClass": debtRadarScoreTierClass(doc.Score),
		"RepoDisplay":    formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":       shareURL,
		"SessionHref":    tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":   "/app/marketplace/debtradar/" + url.PathEscape(doc.SessionID) + "/generate",
		"Header":         s.publicPluginHeader(r, headerSection, tenant.PluginDebtRadar, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("debtradar doc page: %v", err)
	}
}

func (s *Server) patchDebtRadarDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetDebtRadarAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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

	s.notifyLive(p.OrgID, "debtradar_updated", updated.SessionID)
	shPath := debtRadarSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"debtradar_url":   baseURL + "/app/marketplace/debtradar/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func (s *Server) checkDebtRadarRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginDebtRadar, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginDebtRadar, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) debtradarRequestOnDemand(w http.ResponseWriter, r *http.Request) {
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginDebtRadar)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "DebtRadar subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginDebtRadar, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginDebtRadar, creditMsg)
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
	if allowed, reason := s.checkDebtRadarRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertDebtRadarDocument(r.Context(), tenant.DebtRadarDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.DebtRadarStatusQueued,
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
	s.notifyLive(p.OrgID, "debtradar_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	go func() {
		time.Sleep(100 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionNow(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginDebtRadar, true)
		}
	}()

	targetHref := "/app/marketplace/debtradar/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.DebtRadarStatusQueued,
			"url":        targetHref,
			"message":    "DebtRadar pre-merge shortcut scan requested — ready momentarily.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) debtradarGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginDebtRadar, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginDebtRadar)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "DebtRadar subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginDebtRadar, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginDebtRadar, creditMsg)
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
	if allowed, reason := s.checkDebtRadarRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertDebtRadarDocument(r.Context(), tenant.DebtRadarDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.DebtRadarStatusQueued,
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
	s.notifyLive(p.OrgID, "debtradar_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionNow(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginDebtRadar, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetDebtRadarDocument(r.Context(), p, sessionID); derr == nil {
			if doc.Status == tenant.DebtRadarStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/debtradar/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetDebtRadarDocument(r.Context(), p, sessionID)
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

var debtRadarFuncs = template.FuncMap{
	"upper":      strings.ToUpper,
	"add1":       func(i int) int { return i + 1 },
	"formatMins": formatDebtRadarMins,
	"joinLabels": func(labels []string) string { return strings.Join(labels, ", ") },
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

const debtRadarInteractiveScript = `<script>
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

  var copyMdBtn = document.getElementById("copy-debtradar-md-btn");
  var mdSrc = document.getElementById("debtradar-raw-markdown");
  if (copyMdBtn && mdSrc) {
    copyMdBtn.addEventListener("click", function () {
      copyText(mdSrc.value || mdSrc.textContent || "", function () {
        copyMdBtn.textContent = "Copied Markdown!";
        setTimeout(function () { copyMdBtn.textContent = "Copy Markdown"; }, 1800);
      });
    });
  }

  var copyChkBtn = document.getElementById("copy-debtradar-checklist-btn");
  var chkSrc = document.getElementById("debtradar-raw-checklist");
  if (copyChkBtn && chkSrc) {
    copyChkBtn.addEventListener("click", function () {
      var orig = copyChkBtn.getAttribute("data-orig") || "Copy PR Checklist";
      copyChkBtn.setAttribute("data-orig", orig);
      copyText(chkSrc.value || chkSrc.textContent || "", function () {
        copyChkBtn.textContent = "Copied PR Checklist!";
        setTimeout(function () { copyChkBtn.textContent = orig; }, 1800);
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

  // DebtRadar sharing PATCH controls (data-debtradar-access)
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
  document.querySelectorAll("[data-debtradar-access]").forEach(function (box) {
    var sid = box.getAttribute("data-debtradar-access") || "";
    var vSel = box.querySelector(".js-debtradar-vis");
    var dSel = box.querySelector(".js-debtradar-disc");
    var noteEl = box.querySelector("[data-debtradar-access-status]");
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
      fetch("/app/marketplace/debtradar/" + encodeURIComponent(sid), {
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
          var vc = cardOrHero.querySelector("[data-debtradar-vis-chip]");
          if (vc) { vc.textContent = nv; vc.className = "chip chip-vis chip-vis-" + nv; }
          var dc = cardOrHero.querySelector("[data-debtradar-disc-chip]");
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

  // Live Pre-Merge Debt Paydown Simulator
  var simBox = document.querySelector("[data-debtradar-sim]");
  if (simBox) {
    var baseScore = Number(simBox.getAttribute("data-base-score") || "0");
    var totalMins = Number(simBox.getAttribute("data-total-mins") || "0");
    var outScore = simBox.querySelector("[data-dr-proj-score]");
    var outRemMins = simBox.querySelector("[data-dr-rem-mins]");
    var outResolved = simBox.querySelector("[data-dr-resolved-cnt]");
    var outVerdict = simBox.querySelector("[data-dr-proj-verdict]");
    var checks = simBox.querySelectorAll("[data-dr-sim-check]");

    function fmtMins(m) {
      m = Math.max(0, Math.round(m));
      if (m <= 0) return "0m";
      if (m < 60) return m + "m";
      var h = Math.floor(m / 60);
      var r = m % 60;
      return r === 0 ? (h + "h") : (h + "h " + r + "m");
    }

    function recalcDebtSim() {
      var paidMins = 0, bonus = 0, resolved = 0;
      checks.forEach(function (cb) {
        if (!cb.checked) return;
        resolved++;
        paidMins += Number(cb.getAttribute("data-mins") || "0");
        bonus += Number(cb.getAttribute("data-bonus") || "0");
      });
      var remMins = Math.max(0, totalMins - paidMins);
      var projScore = Math.min(100, baseScore + bonus);
      var projVerdict = "Clean \u2014 Zero Hidden Debt";
      if (projScore < 60) projVerdict = "High Debt Risk \u2014 Hold Merge";
      else if (projScore < 85 || resolved < checks.length) projVerdict = "Shortcuts Flagged \u2014 Triage Before Merge";
      if (outScore) outScore.textContent = projScore + " / 100";
      if (outRemMins) outRemMins.textContent = fmtMins(remMins);
      if (outResolved) outResolved.textContent = resolved + " / " + checks.length + " addressed";
      if (outVerdict) outVerdict.textContent = projVerdict;
    }
    checks.forEach(function (cb) { cb.addEventListener("change", recalcDebtSim); });
    recalcDebtSim();
  }

  // Section 2: Confession filter (All / Unlogged / Logged)
  var confBtns = document.querySelectorAll("[data-dr-conf-filter]");
  confBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-dr-conf-filter") || "all";
      confBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-dr-conf-card]").forEach(function (c) {
        var logged = c.getAttribute("data-logged") === "true";
        c.hidden = !(mode === "all" || (mode === "unlogged" && !logged) || (mode === "logged" && logged));
      });
    });
  });

  // Section 4: Hygiene filter
  var hygBtns = document.querySelectorAll("[data-dr-hyg-filter]");
  hygBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-dr-hyg-filter") || "all";
      hygBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("tr[data-dr-hyg-row]").forEach(function (row) {
        var cat = row.getAttribute("data-cat") || "";
        var isSuppress = cat === "Linter Suppression" || cat === "Type Escape";
        var isSwallow = cat === "Swallowed Error";
        row.hidden = !(mode === "all" || (mode === "suppress" && isSuppress) || (mode === "swallow" && isSwallow) || (mode === "other" && !isSuppress && !isSwallow));
      });
    });
  });

  // Section 6: Debt Hotspots filter, sort & deep-jump
  var hsBody = document.querySelector("[data-dr-hotspot-tbody]");
  var hsFilterBtns = document.querySelectorAll("[data-dr-hotspot-filter]");
  hsFilterBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-dr-hotspot-filter") || "all";
      hsFilterBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      if (!hsBody) return;
      hsBody.querySelectorAll("tr[data-dr-hotspot-row]").forEach(function (row) {
        var tier = row.getAttribute("data-tier") || "";
        row.hidden = !(mode === "all" || (mode === "must-fix" && tier === "must-fix") || (mode === "flagged" && tier !== "clean"));
      });
    });
  });
  var hsSortSel = document.querySelector("[data-dr-hotspot-sort]");
  if (hsSortSel && hsBody) {
    hsSortSel.addEventListener("change", function () {
      var key = hsSortSel.value || "shortcuts";
      var rows = Array.prototype.slice.call(hsBody.querySelectorAll("tr[data-dr-hotspot-row]"));
      rows.sort(function (a, b) {
        return Number(b.getAttribute("data-" + key) || "0") - Number(a.getAttribute("data-" + key) || "0");
      });
      rows.forEach(function (r) { hsBody.appendChild(r); });
    });
  }
  document.querySelectorAll("[data-jump-debt-file]").forEach(function (pill) {
    pill.addEventListener("click", function (ev) {
      var file = pill.getAttribute("data-jump-debt-file") || "";
      var sec = document.getElementById("sec-hotspots");
      if (sec) sec.classList.remove("is-collapsed");
      if (!hsBody) return;
      var rows = hsBody.querySelectorAll("tr[data-dr-hotspot-row]");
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
  var runFilterBtns = document.querySelectorAll("[data-dr-run-filter]");
  runFilterBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-dr-run-filter") || "all";
      runFilterBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("tr[data-dr-run-row]").forEach(function (r) {
        var isBg = r.getAttribute("data-is-bg") === "true";
        var sc = Number(r.getAttribute("data-shortcuts") || "0");
        r.hidden = !(mode === "all" || (mode === "fg" && !isBg) || (mode === "bg" && isBg) || (mode === "shortcuts" && sc > 0));
      });
    });
  });
})();
</script>`

var debtradarFeedTmpl = template.Must(template.New("debtradar_feed").Funcs(debtRadarFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>DebtRadar · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>DebtRadar Scans</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">{{if eq .View "squad"}}Shared DebtRadar shortcut scans listed in your squads{{else if eq .View "team"}}Shared DebtRadar shortcut scans listed in your teams{{else if eq .View "org"}}Shared DebtRadar shortcut scans listed across your organization{{else if eq .View "shared"}}Shared DebtRadar scans recorded by {{.Author}}{{else}}Pre-merge detection of silent workarounds confessed in agent reasoning, weakened tests, silenced linters, and swallowed errors.{{end}}</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="DebtRadar feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form id="debtradar-filter-form" class="steps-search" method="GET" action="/app/marketplace/debtradar" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search DebtRadar scans by title, confessed workaround, skipped test, linter rule, repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Verdict}} is-active{{end}}" title="Filter by DebtRadar merge verdict"><span class="facet-kicker">Verdict</span><select name="verdict" data-lastlook-autosubmit="1" aria-label="Verdict"><option value=""{{if not .Verdict}} selected{{end}}>Any verdict</option><option value="Clean — Zero Hidden Debt"{{if eq .Verdict "Clean — Zero Hidden Debt"}} selected{{end}}>Clean — Zero Hidden Debt (85+)</option><option value="Shortcuts Flagged — Triage Before Merge"{{if eq .Verdict "Shortcuts Flagged — Triage Before Merge"}} selected{{end}}>Shortcuts Flagged (60–84)</option><option value="High Debt Risk — Hold Merge"{{if eq .Verdict "High Debt Risk — Hold Merge"}} selected{{end}}>High Debt Risk (&lt;60)</option></select></label>
      <label class="facet-pill{{if .Visibility}} is-active{{end}}" title="Link access (Visibility)"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (anyone w/ link)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}" title="Discoverability"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}" title="Filter by owner email"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="debtradar-authors" placeholder="{{if ne .View "mine"}}Any member{{else}}Owner email{{end}}" autocomplete="off" aria-label="Author"></label>
      <datalist id="debtradar-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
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
    <strong>Completed sessions ready for DebtRadar</strong>
    <span class="muted">Scan agent reasoning traces and diffs for silent workarounds, weakened tests, and silenced linters</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/debtradar/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs debtradar-trigger-btn" type="submit" title="DebtRadar — Scan this session for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)" data-plugin-tip="DebtRadar — Scan this session for silent workarounds, weakened tests, and hidden pre-merge shortcuts (0–100)">🎯 Scan with DebtRadar</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No DebtRadar shortcut scans yet</h2>
  <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>🎯 DebtRadar</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">🎯 {{.Score}}/100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Scan failed{{else}}⟳ Scanning…{{end}}</span>
          {{if gt .UnloggedCount 0}}<span class="chip debtradar-chip-confess">{{.UnloggedCount}} unlogged workaround{{if ne .UnloggedCount 1}}s{{end}}</span>{{end}}
          {{if gt .ShortcutCount 0}}<span class="chip">{{.ShortcutCount}} shortcut{{if ne .ShortcutCount 1}}s{{end}}</span>{{end}}
          {{if gt .PaydownMinutes 0}}<span class="chip">~{{.PaydownLabel}} paydown</span>{{end}}
          {{if gt .MustFixCount 0}}<span class="chip chip-must-read">{{.MustFixCount}} must-fix file{{if ne .MustFixCount 1}}s{{end}}</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <a class="chip chip-vis chip-vis-{{.Visibility}}" data-debtradar-vis-chip href="{{$.Filter.WithVisibility .Visibility}}">{{.Visibility}}</a>
          <a class="chip chip-disc" data-debtradar-disc-chip href="{{$.Filter.WithDiscoverability .Discoverability}}">{{.Discoverability}}</a>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-debtradar-access="{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="DebtRadar link access (Visibility)">
            <span class="ctrl-label">Visibility</span>
            <select class="js-debtradar-vis" aria-label="DebtRadar visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="DebtRadar feed listing (Discoverability)">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-debtradar-disc" aria-label="DebtRadar discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-debtradar-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable DebtRadar scan URL" data-plugin-tip="Copy Link — Copy shareable DebtRadar scan URL">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="DebtRadar Scan — Open pre-merge shortcut, weakened-test, and unlogged reasoning confession report" data-plugin-tip="DebtRadar Scan — Open pre-merge shortcut, weakened-test, and unlogged reasoning confession report">Open DebtRadar Scan →</a>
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
`+marketplaceModalScript+debtRadarInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var debtradarDocTmpl = template.Must(template.New("debtradar_doc").Funcs(debtRadarFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · DebtRadar Pre-Merge Scan</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero debtradar-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/debtradar">← All DebtRadar Scans</a> · {{else}}<span>🎯 23step DebtRadar Scan · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="stride-score-pill {{.ScoreTierClass}}">🎯 {{.Doc.Score}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Scan failed{{else}}⟳ Scanning reasoning traces &amp; diffs…{{end}}</span>
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        {{if .Doc.Harness}}<span class="chip chip-harness">{{.Doc.Harness}}</span>{{end}}
        {{if .Doc.ModelName}}<span class="chip chip-model">{{.Doc.ModelName}}</span>{{end}}
        <span class="chip">{{.Doc.RunCount}} run(s) · {{.Doc.StepCount}} steps</span>
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}" data-debtradar-vis-chip>{{.Doc.Visibility}}</span>
        <span class="chip chip-disc" data-debtradar-disc-chip>{{.Doc.Discoverability}}</span>
      </div>
      <h1 style="margin:0">{{.Doc.Title}}</h1>
      {{if .SR.VerdictReason}}<p class="lastlook-verdict-reason">{{.SR.VerdictReason}}</p>{{end}}
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-debtradar-access="{{.Doc.SessionID}}">
        <label class="ctrl-pill ctrl-pill-sm" title="DebtRadar link access (Visibility)">
          <span class="ctrl-label">Visibility</span>
          <select id="debtradar-visibility" class="js-debtradar-vis" aria-label="DebtRadar visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm" title="DebtRadar feed listing (Discoverability)">
          <span class="ctrl-label">Discoverability</span>
          <select id="debtradar-discoverability" class="js-debtradar-disc" aria-label="DebtRadar discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-debtradar-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" id="copy-debtradar-checklist-btn" class="ghost btn btn-sm" title="Copy PR Checklist — Copy pre-merge shortcut &amp; technical debt sign-off checklist" data-plugin-tip="Copy PR Checklist — Copy pre-merge shortcut &amp; technical debt sign-off checklist">Copy PR Checklist</button>
      <button type="button" id="copy-debtradar-md-btn" class="ghost btn btn-sm" title="Copy Markdown — Copy full DebtRadar scan report as Markdown" data-plugin-tip="Copy Markdown — Copy full DebtRadar scan report as Markdown">Copy Markdown</button>
      <button type="button" id="copy-debtradar-link-btn" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable DebtRadar scan URL" data-plugin-tip="Copy Link — Copy shareable DebtRadar scan URL">Copy Link</button>
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Rescan — Re-run DebtRadar shortcut &amp; hidden-debt scan on the latest session steps" data-plugin-tip="Rescan — Re-run DebtRadar shortcut &amp; hidden-debt scan on the latest session steps">↻ Rescan</button>
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Open Session Replay →</a>
      {{end}}
    </div>
  </div>

  {{if eq .Doc.Status "ready"}}
  <div class="stride-kpi-grid">
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Debt-Free Integrity Score</span>
      <strong class="stride-kpi-val">{{.SR.Score}}<small>/100</small></strong>
      <span class="muted">{{.SR.Verdict}}</span>
    </div>
    <div class="stride-kpi-card{{if gt .SR.Metrics.UnloggedConfessionCount 0}} debtradar-kpi-alert{{else}} is-accent{{end}}">
      <span class="stride-kpi-kicker">Unlogged Reasoning Confessions</span>
      <strong class="stride-kpi-val">{{.SR.Metrics.UnloggedConfessionCount}}</strong>
      <span class="muted">From {{.SR.Metrics.ReasoningNoteCount}} reasoning trace(s) scanned</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Tests &amp; Checks Weakened</span>
      <strong class="stride-kpi-val">{{.SR.Metrics.WeakenedTestCount}}<small> test · {{.SR.Metrics.SilencedCheckCount}} lint</small></strong>
      <span class="muted">{{.SR.Metrics.SwallowedErrorCount}} swallowed error(s)</span>
    </div>
    <div class="stride-kpi-card">
      <span class="stride-kpi-kicker">Pre-Merge Paydown Est.</span>
      <strong class="stride-kpi-val">{{.SR.Metrics.EstimatedPaydownLabel}}</strong>
      <span class="muted">{{.SR.Metrics.ShortcutCount}} total shortcut signal(s)</span>
    </div>
  </div>

  {{if .SR.Hotspots}}
  <div class="lastlook-triage-strip">
    <span class="lastlook-triage-kicker">Debt Hotspots</span>
    <div class="lastlook-triage-pills">
      {{range .SR.Hotspots}}
      <a href="#sec-hotspots" class="lastlook-triage-pill debtradar-hotspot-pill is-{{.Tier}}" data-jump-debt-file="{{.File}}" title="{{.Summary}}">
        <span class="triage-tier-tag">{{upper .Tier}}</span>
        <code>{{.File}}</code>
        <span class="muted">{{.ShortcutCount}} flag{{if ne .ShortcutCount 1}}s{{end}}{{if gt .UnloggedCount 0}} · {{.UnloggedCount}} silent{{end}}</span>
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
    <h2>DebtRadar scan failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Scanning session reasoning &amp; diffs with DebtRadar…</h2>
    <p class="muted">Cross-checking agent thoughts against file mutations, test assertions, and linter rules. This page refreshes automatically.</p>
  {{end}}
</section>
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="DebtRadar sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Contents</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all">Expand</button>
        <span class="muted" aria-hidden="true">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all">Collapse</button>
      </div>
    </div>
    <a href="#sec-summary" data-toc-link="sec-summary"><span>1. Score &amp; Paydown Sim</span><small>{{.SR.Score}}/100</small></a>
    <a href="#sec-confessions" data-toc-link="sec-confessions"><span>2. Confessed Shortcuts</span><small>{{len .SR.Confessions}}</small></a>
    <a href="#sec-tests" data-toc-link="sec-tests"><span>3. Test &amp; Assert Guard</span><small>{{len .SR.TestGuards}}</small></a>
    <a href="#sec-hygiene" data-toc-link="sec-hygiene"><span>4. Linter &amp; Error Audit</span><small>{{len .SR.HygieneItems}}</small></a>
    <a href="#sec-diagram" data-toc-link="sec-diagram"><span>5. Shortcut Origin Map</span></a>
    <a href="#sec-hotspots" data-toc-link="sec-hotspots"><span>6. Debt Hotspots &amp; Diffs</span><small>{{len .SR.Hotspots}}</small></a>
    <a href="#sec-checklist" data-toc-link="sec-checklist"><span>7. PR Checklist &amp; Tickets</span><small>{{len .SR.Checklist}}</small></a>
    <a href="#sec-matrix" data-toc-link="sec-matrix"><span>8. Run Debt Matrix</span><small>{{len .SR.RunMatrix}}</small></a>
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-summary" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>1. Integrity Score, Pillars &amp; Pre-Merge Paydown Simulator</h2>
        </div>
        <span class="lastlook-sec-summary">{{.SR.Score}}/100 · {{.SR.Metrics.ShortcutCount}} shortcut(s)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="lastlook-lead">{{.SR.TLDR}}</p>

        <div class="stride-pillar-grid">
          {{range .SR.Pillars}}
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

        {{if .SR.Taxonomy}}
        <div class="stride-budget-wrap">
          <div class="subgroup-head"><strong style="font-size:0.84rem">Debt Signal Distribution</strong></div>
          <div class="stride-budget-bar" role="img" aria-label="Debt signal distribution">
            {{range .SR.Taxonomy}}{{if gt .Pct 0}}<div class="debtradar-tax-seg is-{{.Kind}}" style="width:{{.Pct}}%" title="{{.Label}}: {{.Count}}"></div>{{end}}{{end}}
          </div>
          <div class="stride-budget-legend">
            {{range .SR.Taxonomy}}
            <span class="stride-legend-item"><i class="stride-legend-dot debtradar-tax-dot is-{{.Kind}}"></i><span>{{.Label}}: <strong>{{.Count}}</strong></span></span>
            {{end}}
          </div>
        </div>
        {{end}}

        {{if .SR.PaydownSimulator}}
        <div class="stride-sim-box debtradar-sim-box" data-debtradar-sim data-base-score="{{.SR.Score}}" data-total-mins="{{.SR.Metrics.EstimatedPaydownMins}}">
          <div class="subgroup-head">
            <div>
              <strong>🎯 Interactive Pre-Merge Debt Paydown Simulator</strong>
              <div class="muted" style="font-size:0.78rem">Check off shortcuts below as you fix or verify them before merging to model projected Integrity Score and remaining debt time.</div>
            </div>
          </div>
          <div class="stride-sim-options">
            {{range .SR.PaydownSimulator}}
            <label class="stride-sim-row">
              <input type="checkbox" data-dr-sim-check data-mins="{{.PaydownMins}}" data-bonus="{{.BonusPoints}}"{{if .DefaultOn}} checked{{end}}>
              <div class="stride-sim-copy">
                <strong>{{.Label}}</strong>
                <span class="muted">{{.Category}} — {{.Detail}}</span>
              </div>
              <div class="stride-sim-badges">
                <span class="chip">~{{formatMins .PaydownMins}}</span>
                <span class="chip stride-chip-save">+{{.BonusPoints}} pts</span>
              </div>
            </label>
            {{end}}
          </div>
          <div class="stride-sim-output">
            <div><span class="session-stat-kicker">Shortcuts Addressed</span><strong data-dr-resolved-cnt>0 / {{len .SR.PaydownSimulator}}</strong></div>
            <div><span class="session-stat-kicker">Remaining Debt Time</span><strong data-dr-rem-mins>{{.SR.Metrics.EstimatedPaydownLabel}}</strong></div>
            <div><span class="session-stat-kicker">Projected Integrity Score</span><strong class="stride-accent-text" data-dr-proj-score>{{.SR.Score}} / 100</strong></div>
            <div><span class="session-stat-kicker">Projected Gate Verdict</span><strong data-dr-proj-verdict>{{.SR.Verdict}}</strong></div>
          </div>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-confessions" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>2. Confessed Shortcuts &amp; Reasoning-vs-Diff Divergences</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.Confessions}} confession{{if ne (len .SR.Confessions) 1}}s{{end}} · {{.SR.Metrics.UnloggedConfessionCount}} unlogged</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .SR.Confessions}}
        <p class="muted">Zero hidden workarounds, temporary bypasses, or hardcoded shortcuts were confessed across {{.SR.Metrics.ReasoningNoteCount}} agent reasoning trace(s).</p>
        {{else}}
        {{if gt (len .SR.Confessions) 1}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter confessions">
          <button type="button" class="lastlook-pill-btn is-on" data-dr-conf-filter="all">All ({{len .SR.Confessions}})</button>
          <button type="button" class="lastlook-pill-btn" data-dr-conf-filter="unlogged">Unlogged in Code ({{.SR.Metrics.UnloggedConfessionCount}})</button>
          <button type="button" class="lastlook-pill-btn" data-dr-conf-filter="logged">TODO Logged</button>
        </div>
        {{end}}
        <div class="debtradar-confess-list">
          {{range .SR.Confessions}}
          <article class="debtradar-confess-card is-{{.Severity}}" data-dr-conf-card data-logged="{{if .LoggedInCode}}true{{else}}false{{end}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper .Severity}}</span>
              <span class="lastlook-finding-cat">{{.Category}}</span>
              {{if .LoggedInCode}}<span class="chip">TODO left in diff</span>{{else}}<span class="chip debtradar-chip-confess">SILENT — NO TODO IN CODE</span>{{end}}
              <a class="ghost btn btn-xs" style="margin-left:auto" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>
            </div>
            <div class="debtradar-confess-pair">
              <div class="debtradar-thought-box">
                <span class="kicker">Agent Reasoning Trace ({{.RunLabel}})</span>
                <blockquote>“{{.ThoughtQuote}}”</blockquote>
              </div>
              <div class="debtradar-diff-box">
                <span class="kicker">Committed File Outcome{{if .CodeFile}} · <code>{{.CodeFile}}</code>{{end}}</span>
                <p style="margin:4px 0 6px;font-size:0.84rem">{{.CodeOutcome}}</p>
                {{if .CodeSnippet}}<pre class="ctx-code"><code>{{.CodeSnippet}}</code></pre>{{end}}
              </div>
            </div>
            <p class="stride-shorter-tip"><strong>Pre-merge fix:</strong> {{.Remediation}}</p>
          </article>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-tests" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>3. Test &amp; Assertion Integrity Guard</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.TestGuards}} check{{if ne (len .SR.TestGuards) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-findings-grid">
          {{range .SR.TestGuards}}
          <div class="lastlook-finding-card is-{{.Severity}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper .Severity}}</span>
              <span class="lastlook-finding-cat">{{.Signal}}</span>
              {{if .PostFailure}}<span class="chip debtradar-chip-confess">Edited after test failure</span>{{end}}
            </div>
            <h3><code>{{.File}}</code></h3>
            <p>{{.Summary}}</p>
            {{if .AfterSnippet}}<pre class="ctx-code" style="margin-top:6px"><code>{{.AfterSnippet}}</code></pre>{{end}}
            <p class="audit-remediation"><strong>Remediation:</strong> {{.Remediation}}</p>
            {{if .StepRef.Href}}
            <div class="chips" style="margin-top:6px"><a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a></div>
            {{end}}
          </div>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-hygiene" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>4. Linter, Type &amp; Error-Handling Audit</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.HygieneItems}} item{{if ne (len .SR.HygieneItems) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .SR.HygieneItems}}
        <p class="muted">Zero inline linter disables, compiler type escapes, swallowed errors, or hook bypasses were added in this session.</p>
        {{else}}
        {{if gt (len .SR.HygieneItems) 1}}
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter hygiene items">
          <button type="button" class="lastlook-pill-btn is-on" data-dr-hyg-filter="all">All ({{len .SR.HygieneItems}})</button>
          <button type="button" class="lastlook-pill-btn" data-dr-hyg-filter="suppress">Linter &amp; Type Escapes</button>
          <button type="button" class="lastlook-pill-btn" data-dr-hyg-filter="swallow">Swallowed Errors</button>
          <button type="button" class="lastlook-pill-btn" data-dr-hyg-filter="other">Sleeps, Hooks &amp; TODOs</button>
        </div>
        {{end}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Severity</th><th>Category</th><th>File &amp; Pattern</th><th>Added Snippet</th><th>Clean Fix</th><th>Replay</th></tr></thead>
            <tbody>
              {{range .SR.HygieneItems}}
              <tr data-dr-hyg-row data-cat="{{.Category}}">
                <td><span class="lastlook-sev-badge is-{{.Severity}}">{{upper .Severity}}</span></td>
                <td><strong>{{.Category}}</strong></td>
                <td><code>{{.File}}</code><div class="muted" style="font-size:0.75rem"><code>{{.RuleOrPattern}}</code></div></td>
                <td><code>{{.AddedSnippet}}</code></td>
                <td>{{.CleanFix}}</td>
                <td>{{if .StepRef.Href}}<a class="ghost btn btn-xs" href="{{.StepRef.Href}}">{{.StepRef.Label}} →</a>{{end}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-diagram" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>5. Reasoning-to-Diff Shortcut Origin Map</h2>
        </div>
        <span class="lastlook-sec-summary">Dual-lane correlation</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-diagram-bar">
          {{if .SR.Diagram.Caption}}<p class="muted" style="margin:0">{{.SR.Diagram.Caption}}</p>{{else}}<span></span>{{end}}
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
        {{if .SR.Diagram.Mermaid}}
        <details class="lastlook-mermaid-details">
          <summary>View Mermaid source</summary>
          <pre class="ctx-code"><code>{{.SR.Diagram.Mermaid}}</code></pre>
        </details>
        {{end}}
      </div>
    </section>

    <section id="sec-hotspots" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>6. Triaged Code Diffs &amp; Debt Hotspots</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.Hotspots}} mutated file{{if ne (len .SR.Hotspots) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        {{if not .SR.Hotspots}}
        <p class="muted">No file mutations were recorded in this session.</p>
        {{else}}
        <div class="lastlook-subtoolbar">
          <div class="row" role="group" aria-label="Filter debt hotspots">
            <button type="button" class="lastlook-pill-btn is-on" data-dr-hotspot-filter="all">All files ({{len .SR.Hotspots}})</button>
            <button type="button" class="lastlook-pill-btn" data-dr-hotspot-filter="must-fix">Must-fix</button>
            <button type="button" class="lastlook-pill-btn" data-dr-hotspot-filter="flagged">Flagged only</button>
          </div>
          <label class="ctrl-pill ctrl-pill-sm">
            <span class="ctrl-label">Sort</span>
            <select data-dr-hotspot-sort aria-label="Sort debt hotspots">
              <option value="shortcuts">Most shortcuts</option>
              <option value="unlogged">Most unlogged confessions</option>
              <option value="mutations">Most edits</option>
            </select>
          </label>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table stride-churn-table">
            <thead><tr><th>Tier</th><th>File &amp; Diff Preview</th><th>Shortcuts</th><th>Silent</th><th>Test Flags</th><th>Hygiene</th><th>Assessment &amp; Replays</th></tr></thead>
            <tbody data-dr-hotspot-tbody>
              {{range .SR.Hotspots}}
              <tr data-dr-hotspot-row data-file="{{.File}}" data-tier="{{.Tier}}" data-shortcuts="{{.ShortcutCount}}" data-unlogged="{{.UnloggedCount}}" data-mutations="{{.Mutations}}">
                <td><span class="lastlook-sev-badge debtradar-tier-badge is-{{.Tier}}">{{upper .Tier}}</span></td>
                <td>
                  <code>{{.File}}</code>
                  {{if .AfterHunk}}
                  <details style="margin-top:4px">
                    <summary class="muted" style="cursor:pointer;font-size:0.76rem">Inspect mutated snippet</summary>
                    <pre class="ctx-code" style="margin-top:4px"><code>{{.AfterHunk}}</code></pre>
                  </details>
                  {{end}}
                </td>
                <td class="mono-stat"><strong>{{.ShortcutCount}}</strong></td>
                <td class="mono-stat">{{.UnloggedCount}}</td>
                <td class="mono-stat">{{.TestFlags}}</td>
                <td class="mono-stat">{{.HygieneFlags}}</td>
                <td>
                  <div>{{.Summary}}</div>
                  {{if .StepRefs}}<div class="chips" style="margin-top:4px">{{range .StepRefs}}<a class="ghost btn btn-xs" href="{{.Href}}">{{.Label}} →</a>{{end}}</div>{{end}}
                </td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-checklist" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>7. Pre-Merge Shortcut Checklist &amp; Follow-Up Tickets</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.Checklist}} checklist item{{if ne (len .SR.Checklist) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="stride-combined-agents">
          <div class="subgroup-head">
            <strong>Copy-Ready Pull Request Review Checklist</strong>
            <button type="button" class="btn btn-xs js-copy-snippet" data-copy-target="debtradar-checklist-pre">Copy PR checklist</button>
          </div>
          <pre class="ctx-code" id="debtradar-checklist-pre"><code>{{.SR.ChecklistMD}}</code></pre>
        </div>

        {{if .SR.TicketDrafts}}
        <h3 style="margin:6px 0 0">Follow-Up Debt Ticket Drafts ({{len .SR.TicketDrafts}})</h3>
        <div class="stride-rules-grid">
          {{range $i, $tk := .SR.TicketDrafts}}
          <div class="stride-rule-card">
            <div class="subgroup-head">
              <div>
                <strong>{{$tk.Title}}</strong>
                <div class="muted" style="font-size:0.76rem">Priority: {{$tk.Priority}}{{if $tk.Labels}} · Labels: {{joinLabels $tk.Labels}}{{end}}</div>
              </div>
              <button type="button" class="ghost btn btn-xs js-copy-snippet" data-copy-target="debtradar-ticket-{{$i}}">Copy ticket</button>
            </div>
            <pre class="ctx-code" id="debtradar-ticket-{{$i}}"><code>{{$tk.Body}}</code></pre>
          </div>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-matrix" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap">
          <span class="lastlook-sec-caret" aria-hidden="true">▾</span>
          <h2>8. Run-by-Run Debt &amp; Verification Matrix</h2>
        </div>
        <span class="lastlook-sec-summary">{{len .SR.RunMatrix}} run{{if ne (len .SR.RunMatrix) 1}}s{{end}}</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter runs">
          <button type="button" class="lastlook-pill-btn is-on" data-dr-run-filter="all">All runs ({{len .SR.RunMatrix}})</button>
          <button type="button" class="lastlook-pill-btn" data-dr-run-filter="fg">Foreground</button>
          <button type="button" class="lastlook-pill-btn" data-dr-run-filter="bg">Background</button>
          <button type="button" class="lastlook-pill-btn" data-dr-run-filter="shortcuts">With shortcuts</button>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>#</th><th>Run</th><th>Role</th><th>Duration</th><th>Thoughts</th><th>Edits</th><th>Test Cmds</th><th>Shortcuts</th><th>Assessment</th></tr></thead>
            <tbody>
              {{range .SR.RunMatrix}}
              <tr data-dr-run-row data-is-bg="{{if .IsBackground}}true{{else}}false{{end}}" data-shortcuts="{{.Shortcuts}}">
                <td class="mono-stat">{{.RunIndex}}</td>
                <td><a href="{{.StepHref}}"><strong>{{.RunLabel}}</strong></a></td>
                <td>{{.Role}}</td>
                <td class="mono-stat">{{.Duration}}</td>
                <td class="mono-stat">{{.Thoughts}}</td>
                <td class="mono-stat">{{.Edits}}</td>
                <td class="mono-stat">{{.TestCmds}}</td>
                <td class="mono-stat">{{if gt .Shortcuts 0}}<strong>{{.Shortcuts}}</strong>{{else}}0{{end}}</td>
                <td>{{.Note}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        <p class="muted" style="margin-top:12px;font-size:0.75rem">Scanned by DebtRadar (built by 23step) strictly from 23step session reasoning traces and file diffs.</p>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="debtradar-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
<textarea id="debtradar-raw-checklist" hidden readonly>{{.Doc.ChecklistMD}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+debtRadarInteractiveScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var debtradarSettingsTmpl = template.Must(template.New("debtradar_settings").Funcs(debtRadarFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>DebtRadar Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/debtradar">← Back to DebtRadar Scans</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>DebtRadar Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure when DebtRadar automatically scans completed sessions for silent reasoning workarounds, weakened tests, and silenced linters, and manage hierarchical org, team, and squad enablement.</p>
</section>

<section class="card stack-sm" id="debtradar-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/debtradar/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically run DebtRadar on substantive completed sessions (switches to On-demand automatically if your 150 monthly included scans are reached).</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-scan completed sessions whose concluding run executes a <code>git push</code> or creates/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Never auto-trigger on session completion. Scans run only when requested from Sessions or Runs.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Automatically scan every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently set to <strong>{{.TriggerModeLabel}}</strong>. Only an organization admin can change the organization-wide trigger mode.</p>
  {{end}}
</section>

<section class="card stack-sm" id="debtradar-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>

  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for DebtRadar auto-scans and on-demand requests across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/debtradar/settings" data-debtradar-org-toggle>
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
    <div class="subgroup-card" data-debtradar-team-row="{{$t.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} member{{if ne (len $t.Members) 1}}s{{end}})</span>
          {{if $t.InheritedDisabled}}<span class="badge">Paused at org level</span>{{end}}
        </div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/debtradar/settings">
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
    <div class="subgroup-card" data-debtradar-squad-row="{{$sq.ID}}">
      <div class="subgroup-head">
        <div>
          <strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span> <span class="muted">({{len $sq.Members}} member{{if ne (len $sq.Members) 1}}s{{end}})</span>
          {{if $sq.InheritedDisabled}}<span class="badge">{{$sq.InheritedReason}}</span>{{end}}
        </div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/debtradar/settings">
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
`+marketplaceModalScript+debtRadarInteractiveScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
