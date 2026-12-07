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

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

type loreFilterState struct {
	Tab             string
	View            string
	Repo            string
	Page            string
	Query           string
	Visibility      string
	Discoverability string
	Author          string
}

func (f loreFilterState) Href() string {
	v := url.Values{}
	if f.Tab != "" && f.Tab != "wiki" {
		v.Set("tab", f.Tab)
	}
	if f.View != "" && f.View != "all" {
		v.Set("view", f.View)
	}
	if f.Repo != "" {
		v.Set("repo", f.Repo)
	}
	if f.Page != "" {
		v.Set("page", f.Page)
	}
	if f.Query != "" {
		v.Set("q", f.Query)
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
		return "/app/marketplace/lore"
	}
	return "/app/marketplace/lore?" + v.Encode()
}

func (f loreFilterState) WithTab(tab string) string {
	f.Tab = tab
	if tab == "syncs" {
		f.Page = ""
	}
	return f.Href()
}

func (f loreFilterState) WithView(v string) string {
	f.View = v
	f.Page = ""
	return f.Href()
}

func (f loreFilterState) WithRepo(rk string) string {
	f.Repo = rk
	f.Page = ""
	return f.Href()
}

func (f loreFilterState) WithPage(slug string) string {
	f.Tab = "wiki"
	f.Page = slug
	return f.Href()
}

type loreTreeCategory struct {
	Name  string         `json:"name"`
	Items []lorePageView `json:"items"`
}

type loreSectionView struct {
	ID           string     `json:"id"`
	Heading      string     `json:"heading"`
	Body         string     `json:"body"`
	Bullets      []string   `json:"bullets,omitempty"`
	Callout      string     `json:"callout,omitempty"`
	CodeTitle    string     `json:"code_title,omitempty"`
	CodeBlock    string     `json:"code_block,omitempty"`
	TableHeaders []string   `json:"table_headers,omitempty"`
	TableRows    [][]string `json:"table_rows,omitempty"`
}

type lorePageView struct {
	tenant.LorePage
	Href           string                  `json:"href"`
	ShareHref      string                  `json:"share_href"`
	ShareURL       string                  `json:"share_url"`
	SessionHref    string                  `json:"session_href"`
	OpBadge        string                  `json:"op_badge"`
	OpLabel        string                  `json:"op_label"`
	OpClass        string                  `json:"op_class"`
	UpdatedShort   string                  `json:"updated_short"`
	CanManage      bool                    `json:"can_manage"`
	Overview       string                  `json:"overview,omitempty"`
	DiagramSVG     template.HTML           `json:"diagram_svg,omitempty"`
	DiagramTitle   string                  `json:"diagram_title,omitempty"`
	DiagramCap     string                  `json:"diagram_caption,omitempty"`
	DiagramMermaid string                  `json:"diagram_mermaid,omitempty"`
	Fixes          []lore.LoreFix          `json:"fixes,omitempty"`
	Decisions      []lore.LoreDecision     `json:"decisions,omitempty"`
	Onboarding     *lore.LoreOnboarding    `json:"onboarding,omitempty"`
	Gaps           []lore.LoreGap          `json:"gaps,omitempty"`
	GapCount       int                     `json:"gap_count"`
	Sections       []loreSectionView       `json:"sections,omitempty"`
	VisualProof    []lastlook.VisualProofItem `json:"visual_proof,omitempty"`
	HasDualVisual  bool                    `json:"has_dual_visual"`
	AgentHandoff   string                  `json:"-"`
}

type loreSyncFeedItem struct {
	tenant.LoreSync
	Href           string
	ShareHref      string
	ShareURL       string
	SessionHref    string
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

func loreSharePath(doc tenant.LoreSync) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/l/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/lore/" + url.PathEscape(doc.SessionID)
}

func rewriteLoreMediaURLs(shareOrSessionKey string, isPublicShort bool, vp []lastlook.VisualProofItem, ev []lore.LoreEvidenceItem) {
	key := strings.TrimSpace(shareOrSessionKey)
	if key == "" {
		return
	}
	prefix := "/app/marketplace/lore/"
	if isPublicShort {
		prefix = "/l/"
	} else {
		key = url.PathEscape(key)
	}
	for i := range vp {
		item := &vp[i]
		if !contract.ValidRunID(item.RunID) || item.Seq < 1 {
			continue
		}
		bq := extractBranchQuery(item.ThumbPath)
		if bq == "" {
			bq = extractBranchQuery(item.FullPath)
		}
		item.ThumbPath = fmt.Sprintf("%s%s/thumb/%s/%d%s", prefix, key, item.RunID, item.Seq, bq)
		item.FullPath = fmt.Sprintf("%s%s/frames/%s/%d%s", prefix, key, item.RunID, item.Seq, bq)
	}
	for i := range ev {
		item := &ev[i]
		if item.Kind != "frame" || !contract.ValidRunID(item.RunID) || item.Seq < 1 {
			continue
		}
		bq := extractBranchQuery(item.ThumbPath)
		if bq == "" {
			bq = extractBranchQuery(item.FullPath)
		}
		item.ThumbPath = fmt.Sprintf("%s%s/thumb/%s/%d%s", prefix, key, item.RunID, item.Seq, bq)
		item.FullPath = fmt.Sprintf("%s%s/frames/%s/%d%s", prefix, key, item.RunID, item.Seq, bq)
	}
}

func buildLorePageView(pg tenant.LorePage, f loreFilterState, baseURL string, canManage bool, isPublicShort bool) lorePageView {
	var payload lore.StoredPagePayload
	_ = json.Unmarshal([]byte(pg.PageJSON), &payload)

	mediaKey := pg.LastSessionID
	if isPublicShort && pg.ShareID != "" {
		mediaKey = pg.ShareID
	} else if mediaKey == "" {
		mediaKey = pg.ShareID
	}
	rewriteLoreMediaURLs(mediaKey, isPublicShort, payload.VisualProof, payload.Evidence)

	secs := make([]loreSectionView, 0, len(payload.Sections))
	for _, s := range payload.Sections {
		secs = append(secs, loreSectionView{
			ID:           s.ID,
			Heading:      s.Heading,
			Body:         s.Body,
			Bullets:      s.Bullets,
			Callout:      s.Callout,
			CodeTitle:    s.CodeTitle,
			CodeBlock:    s.CodeBlock,
			TableHeaders: s.TableHeaders,
			TableRows:    s.TableRows,
		})
	}

	opBadge := "NEW"
	opLabel := fmt.Sprintf("Created · r%d", pg.Revision)
	opClass := "is-new"
	if pg.Operation == "updated" {
		opBadge = "UPD"
		opLabel = fmt.Sprintf("Updated · r%d (%d sessions)", pg.Revision, pg.SessionCount)
		opClass = "is-upd"
	}

	shHref := "/app/marketplace/lore/" + url.PathEscape(pg.LastSessionID)
	if pg.ShareID != "" {
		shHref = "/l/" + pg.ShareID
	}
	sessHref := "/app/sessions"
	if pg.LastSessionID != "" {
		sessHref = "/app/sessions/" + url.PathEscape(pg.LastSessionID)
	}

	var onb *lore.LoreOnboarding
	if payload.Onboarding != nil && !payload.Onboarding.IsEmpty() {
		onb = payload.Onboarding
	}

	return lorePageView{
		LorePage:       pg,
		Href:           f.WithPage(pg.Slug),
		ShareHref:      shHref,
		ShareURL:       baseURL + shHref,
		SessionHref:    sessHref,
		OpBadge:        opBadge,
		OpLabel:        opLabel,
		OpClass:        opClass,
		UpdatedShort:   formatShortDate(pg.UpdatedAt),
		CanManage:      canManage,
		Overview:       strings.TrimSpace(payload.Overview),
		DiagramSVG:     template.HTML(lastlook.RenderDiagramSVG(payload.Diagram)),
		DiagramTitle:   strings.TrimSpace(payload.Diagram.Title),
		DiagramCap:     strings.TrimSpace(payload.Diagram.Caption),
		DiagramMermaid: strings.TrimSpace(payload.Diagram.Mermaid),
		Fixes:          payload.Fixes,
		Decisions:      payload.Decisions,
		Onboarding:     onb,
		Gaps:           payload.Gaps,
		GapCount:       len(payload.Gaps),
		Sections:       secs,
		VisualProof:    payload.VisualProof,
		HasDualVisual:  len(payload.VisualProof) >= 2,
		AgentHandoff:   lore.CompileAgentHandoff(pg.RepoKey, pg.Title, pg.Summary, payload),
	}
}

func loreCategoryRank(cat string) int {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "features":
		return 1
	case "architecture":
		return 2
	case "onboarding":
		return 3
	case "fixes & runbooks":
		return 4
	default:
		return 10
	}
}

func groupLorePagesIntoTree(pages []lorePageView) []loreTreeCategory {
	var groups []loreTreeCategory
	idxByCat := map[string]int{}
	for _, p := range pages {
		cat := strings.TrimSpace(p.Category)
		if cat == "" {
			cat = "Features"
		}
		if idx, ok := idxByCat[cat]; ok {
			groups[idx].Items = append(groups[idx].Items, p)
		} else {
			idxByCat[cat] = len(groups)
			groups = append(groups, loreTreeCategory{Name: cat, Items: []lorePageView{p}})
		}
	}
	for i := 1; i < len(groups); i++ {
		for j := i; j > 0 && loreCategoryRank(groups[j].Name) < loreCategoryRank(groups[j-1].Name); j-- {
			groups[j], groups[j-1] = groups[j-1], groups[j]
		}
	}
	return groups
}

func (s *Server) loreHomePage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/lore")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginLore)
	loreSub, hasSub := subMap[tenant.PluginLore]
	if !hasSub || !loreSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to Lore in Session Marketplace to access this plugin")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	if s.mpEngine != nil {
		s.mpEngine.TriggerOrgScan(r.Context(), p.OrgID)
	}

	q := r.URL.Query()
	tab := strings.ToLower(strings.TrimSpace(q.Get("tab")))
	if tab != "syncs" {
		tab = "wiki"
	}
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	switch view {
	case "all", "mine", "squad", "team", "org":
	default:
		if tab == "syncs" {
			view = "mine"
		} else {
			view = "all"
		}
	}
	repoFilter := strings.TrimSpace(q.Get("repo"))
	pageSlug := strings.ToLower(strings.TrimSpace(q.Get("page")))
	query := strings.TrimSpace(q.Get("q"))
	visibility := normalizeStepVisibilityFilter(q.Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(q.Get("discoverability"))
	author := strings.TrimSpace(q.Get("author"))
	isJSON := wantsJSON(r)
	wantCandidates := query == "" && visibility == "" && discoverability == "" && author == ""
	syncView := view
	if syncView == "all" {
		syncView = "mine"
	}

	var allVisiblePages []tenant.LorePage
	var syncDocs []tenant.LoreSync
	syncPreloaded := repoFilter != ""
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, "", wantCandidates, !isJSON, func() error {
		var perr error
		if syncPreloaded {
			runConcurrent(
				func() {
					allVisiblePages, perr = s.accounts.ListLorePages(r.Context(), p, tenant.LoreFilter{
						View:            view,
						Query:           query,
						Visibility:      visibility,
						Discoverability: discoverability,
						Author:          author,
						Limit:           160,
					})
				},
				func() {
					syncDocs, _ = s.accounts.ListLoreSyncs(r.Context(), p, tenant.LoreFilter{
						View:            syncView,
						RepoKey:         repoFilter,
						Query:           query,
						Visibility:      visibility,
						Discoverability: discoverability,
						Author:          author,
						Limit:           60,
						SummaryOnly:     !isJSON,
					})
				},
			)
			return perr
		}
		allVisiblePages, perr = s.accounts.ListLorePages(r.Context(), p, tenant.LoreFilter{
			View:            view,
			Query:           query,
			Visibility:      visibility,
			Discoverability: discoverability,
			Author:          author,
			Limit:           160,
		})
		return perr
	})
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	var repoKeys []string
	seenRepo := map[string]bool{}
	for _, pg := range allVisiblePages {
		if pg.RepoKey != "" && !seenRepo[pg.RepoKey] {
			seenRepo[pg.RepoKey] = true
			repoKeys = append(repoKeys, pg.RepoKey)
		}
	}
	if repoFilter == "" && len(repoKeys) > 0 {
		repoFilter = repoKeys[0]
	}

	filter := loreFilterState{
		Tab:             tab,
		View:            view,
		Repo:            repoFilter,
		Page:            pageSlug,
		Query:           query,
		Visibility:      visibility,
		Discoverability: discoverability,
		Author:          author,
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	canManageOrg := subbar.CanManageOrg
	baseURL := strings.TrimRight(s.base(r), "/")

	var pageViews []lorePageView
	newCount, updCount := 0, 0
	for _, pg := range allVisiblePages {
		if repoFilter != "" && !strings.EqualFold(pg.RepoKey, repoFilter) {
			continue
		}
		canManage := callerEmail != "" && (strings.EqualFold(callerEmail, pg.OwnerEmail) || canManageOrg)
		pv := buildLorePageView(pg, filter, baseURL, canManage, false)
		pageViews = append(pageViews, pv)
		if pg.Operation == "updated" {
			updCount++
		} else {
			newCount++
		}
	}

	activeIdx := 0
	if pageSlug != "" {
		for i, pv := range pageViews {
			if pv.Slug == pageSlug {
				activeIdx = i
				break
			}
		}
	}
	var activePage *lorePageView
	if len(pageViews) > 0 {
		activePage = &pageViews[activeIdx]
	}
	tree := groupLorePagesIntoTree(pageViews)

	if !syncPreloaded {
		syncDocs, _ = s.accounts.ListLoreSyncs(r.Context(), p, tenant.LoreFilter{
			View:            syncView,
			RepoKey:         repoFilter,
			Query:           query,
			Visibility:      visibility,
			Discoverability: discoverability,
			Author:          author,
			Limit:           60,
			SummaryOnly:     !isJSON,
		})
	}
	syncItems := make([]loreSyncFeedItem, 0, len(syncDocs))
	syncedSet := make(map[string]bool, len(syncDocs))
	for _, d := range syncDocs {
		syncedSet[d.SessionID] = true
		shPath := loreSharePath(d)
		syncItems = append(syncItems, loreSyncFeedItem{
			LoreSync:       d,
			Href:           "/app/marketplace/lore/" + url.PathEscape(d.SessionID),
			ShareHref:      shPath,
			ShareURL:       baseURL + shPath,
			SessionHref:    tenant.SessionHrefForID(d.SessionID),
			RepoDisplay:    nonEmptyStr(formatRepoBranch(d.GitRepo, d.GitBranch), d.RepoKey),
			UpdatedDisplay: formatShortDate(d.UpdatedAt),
			CanManage:      callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, syncedSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription": loreSub,
			"tab":          tab,
			"view":         view,
			"repo":         repoFilter,
			"repos":        repoKeys,
			"pages":        allVisiblePages,
			"syncs":        syncDocs,
			"candidates":   candidates,
		})
		return
	}

	org := extras.org
	var homeCollab pluginCollabView
	if activePage != nil {
		for _, pg := range allVisiblePages {
			if strings.EqualFold(pg.Slug, activePage.Slug) && (activePage.RepoKey == "" || strings.EqualFold(pg.RepoKey, activePage.RepoKey)) {
				homeCollab, _ = s.collabForLorePage(r, p, true, true, pg)
				break
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := loreWikiTmpl.Execute(w, map[string]any{
		"SEOHead":        renderShareSEOHead(shareSEOMeta{Public: false}),
		"Org":            org,
		"PlanName":       s.effectivePlan(org).Name,
		"Subbar":         subbar,
		"Collab":         homeCollab,
		"ShowSubbar":     true,
		"InSameOrg":      true,
		"IsSingleSync":   false,
		"Tab":            tab,
		"View":           view,
		"Query":          query,
		"ActiveRepo":     nonEmptyStr(repoFilter, org.Name),
		"RepoKeys":       repoKeys,
		"Filter":         filter,
		"Tree":           tree,
		"Pages":          pageViews,
		"ActivePage":     activePage,
		"ActiveIdx":      activeIdx,
		"NewCount":       newCount,
		"UpdCount":       updCount,
		"SyncItems":      syncItems,
		"Candidates":     candidates,
		"Notice":         marketplaceNoticeText(q.Get("sub")),
		"Header":         s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("lore home page: %v", err)
	}
}

func (s *Server) loreSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/lore/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "lore_settings")
	loreSub, hasSub := subMap[tenant.PluginLore]
	if !hasSub || !loreSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to Lore in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginLore, loreSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginLore, p.Email, now)

	if wantsJSON(r) {
		effDepth := loreSub.EffectiveAnalysisDepth()
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     loreSub,
			"org_enabled":      loreSub.Enabled,
			"trigger_mode":     loreSub.TriggerMode,
			"analysis_depth":   effDepth,
			"credit_cost":      tenant.PluginCreditCostForDepth(tenant.PluginLore, effDepth),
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
	effDepth := loreSub.EffectiveAnalysisDepth()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := loreSettingsTmpl.Execute(w, map[string]any{
		"Org":                org,
		"PlanName":           s.effectivePlan(org).Name,
		"Subbar":             subbar,
		"Sub":                loreSub,
		"TriggerModeLabel":   triggerModeLabel(loreSub.TriggerMode),
		"AnalysisDepth":      effDepth,
		"AnalysisDepthLabel": analysisDepthLabel(effDepth),
		"StandardCredits":    tenant.PluginCreditCost(tenant.PluginLore),
		"DeepCredits":        tenant.PluginCreditCostForDepth(tenant.PluginLore, tenant.AnalysisDepthDeep),
		"CanManageOrg":       canManageOrg,
		"IsTeamAdmin":        isTeamAdmin,
		"Teams":              teamsView,
		"Squads":             squadsView,
		"EffectiveForMe":     effMe,
		"BlockedReason":      blockedReason,
		"Notice":             marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":             s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("lore settings page: %v", err)
	}
}

func (s *Server) resolveLoreSyncForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.LoreSync, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.LoreSync{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.LoreSync{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetLoreSync(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginLore)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to Lore in Session Marketplace")
				}
				return tenant.LoreSync{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This Lore wiki sync is not shared with you")
			}
			return tenant.LoreSync{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicLoreSync(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginLore); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This Lore wiki sync is not shared with you")
			}
			return tenant.LoreSync{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.LoreSync{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this Lore wiki")
			return tenant.LoreSync{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.LoreSync{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginLore)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to Lore in Session Marketplace")
		}
		return tenant.LoreSync{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.LoreSyncExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This Lore wiki sync is not shared with you")
		}
		return tenant.LoreSync{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginLore, id, now); lazyOK {
		if got, gerr := s.accounts.GetLoreSync(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginLore, quotaMsg)
		return tenant.LoreSync{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.LoreSync{}, tenant.Principal{}, false, false, false
}

func (s *Server) loreDocPage(w http.ResponseWriter, r *http.Request) {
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

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveLoreSyncForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sl lore.StructuredLoreSync
	_ = json.Unmarshal([]byte(doc.SyncJSON), &sl)

	isShort := strings.HasPrefix(r.URL.Path, "/l/")
	mediaKey := doc.SessionID
	if doc.ShareID != "" && isShort {
		mediaKey = doc.ShareID
	} else if doc.ShareID != "" {
		mediaKey = doc.ShareID
		isShort = true
	}
	rewriteLoreMediaURLs(mediaKey, isShort, sl.VisualProof, sl.Evidence)

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := loreSharePath(doc)
	baseURL := strings.TrimRight(s.base(r), "/")
	shareURL := baseURL + shPath
	collab, hyd := s.collabForLoreSync(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"sync":            doc,
			"structured":      sl,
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

	pageSlug := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("page")))
	var pageViews []lorePageView
	for i, draft := range sl.Pages {
		diag := draft.Diagram
		if i == 0 && len(diag.Nodes) == 0 && strings.TrimSpace(diag.Mermaid) == "" {
			diag = sl.Diagram
		}
		var vp []lastlook.VisualProofItem
		if i == 0 {
			vp = sl.VisualProof
		}
		payloadBytes, _ := json.Marshal(lore.StoredPagePayload{
			Overview:      draft.Overview,
			Diagram:       diag,
			Fixes:         draft.Fixes,
			Decisions:     draft.Decisions,
			Onboarding:    draft.Onboarding,
			Gaps:          draft.Gaps,
			Sections:      draft.Sections,
			VisualProof:   vp,
			Evidence:      sl.Evidence,
			LastSessionID: doc.SessionID,
			Runs:          sl.Runs,
		})
		synthPg := tenant.LorePage{
			OrgID:           doc.OrgID,
			RepoKey:         nonEmptyStr(sl.RepoKey, doc.RepoKey),
			Slug:            draft.Slug,
			ShareID:         doc.ShareID,
			Revision:        doc.SessionRevision,
			Operation:       draft.Operation,
			Category:        draft.Category,
			Title:           draft.Title,
			Summary:         draft.Summary,
			ReadTime:        draft.ReadTime,
			OwnerEmail:      doc.OwnerEmail,
			Visibility:      doc.Visibility,
			Discoverability: doc.Discoverability,
			LastSessionID:   doc.SessionID,
			SessionCount:    1,
			PageJSON:        string(payloadBytes),
			Markdown:        draft.Markdown,
			UpdatedAt:       doc.UpdatedAt,
		}
		pv := buildLorePageView(synthPg, loreFilterState{}, baseURL, canManage, isShort)
		pv.Href = r.URL.Path + "?page=" + url.QueryEscape(draft.Slug)
		pageViews = append(pageViews, pv)
	}

	activeIdx := 0
	if pageSlug != "" {
		for i, pv := range pageViews {
			if pv.Slug == pageSlug {
				activeIdx = i
				break
			}
		}
	}
	var activePage *lorePageView
	if len(pageViews) > 0 {
		activePage = &pageViews[activeIdx]
	}
	tree := groupLorePagesIntoTree(pageViews)

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginLore)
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
	if err := loreWikiTmpl.Execute(w, map[string]any{
		"SEOHead":             buildPluginDocSEO(w, doc.Visibility, doc.Title, "Lore", nonEmptyStr(doc.RepoKey, "Engineering wiki generated on 23step."), shareURL),
		"Org":                 org,
		"PlanName":            planName,
		"Subbar":              subbar,
		"Collab":              collab,
		"ShowSubbar":          inSameOrg && sameOrgSub,
		"InSameOrg":           inSameOrg,
		"IsSingleSync":        true,
		"SyncDoc":             doc,
		"DocIsDeep":           s.isDeepVertexModel(doc.VertexModel),
		"DefaultDepth":        defaultDepth,
		"DefaultDepthCredits": tenant.PluginCreditCostForDepth(tenant.PluginLore, defaultDepth),
		"AltDepth":            altDepth,
		"AltDepthCredits":     tenant.PluginCreditCostForDepth(tenant.PluginLore, altDepth),
		"StructuredSync":      sl,
		"ShareURL":            shareURL,
		"SessionHref":         tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":        "/app/marketplace/lore/" + url.PathEscape(doc.SessionID) + "/generate",
		"CanManage":           canManage,
		"Tab":                 "wiki",
		"View":                "all",
		"ActiveRepo":          nonEmptyStr(doc.RepoKey, doc.Title),
		"RepoKeys":            []string{},
		"Tree":                tree,
		"Pages":               pageViews,
		"ActivePage":          activePage,
		"ActiveIdx":           activeIdx,
		"NewCount":            doc.PagesCreated,
		"UpdCount":            doc.PagesUpdated,
		"Header":              s.publicPluginHeader(r, headerSection, tenant.PluginLore, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("lore doc page: %v", err)
	}
}

func (s *Server) patchLoreDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetLoreSyncAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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

	s.notifyLive(p.OrgID, "lore_updated", updated.SessionID)
	shPath := loreSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"lore_url":        baseURL + "/app/marketplace/lore/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func loreSyncAllowsFrame(syncJSON, runID string, seq int) bool {
	if !contract.ValidRunID(runID) || seq < 1 {
		return false
	}
	var sl lore.StructuredLoreSync
	if err := json.Unmarshal([]byte(syncJSON), &sl); err != nil {
		return false
	}
	for _, vp := range sl.VisualProof {
		if vp.RunID == runID && vp.Seq == seq {
			return true
		}
	}
	for _, ev := range sl.Evidence {
		if ev.Kind == "frame" && ev.RunID == runID && ev.Seq == seq {
			return true
		}
	}
	return false
}

func (s *Server) loreDocThumb(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveLoreSyncForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !loreSyncAllowsFrame(doc.SyncJSON, runID, seq) {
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

func (s *Server) loreDocFrame(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveLoreSyncForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !loreSyncAllowsFrame(doc.SyncJSON, runID, seq) {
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

func (s *Server) checkLoreRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLore, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLore, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) loreRequestOnDemand(w http.ResponseWriter, r *http.Request) {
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginLore)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "Lore subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginLore, reqDepth, sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginLore, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginLore, creditMsg)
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
	if allowed, reason := s.checkLoreRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertLoreSync(r.Context(), tenant.LoreSync{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.LoreStatusQueued,
		Title:           sg.Title,
		OwnerEmail:      sg.OwnerEmail,
		Visibility:      sg.Visibility,
		Discoverability: sg.Discoverability,
		RepoKey:         tenant.NormalizeLoreRepoKey(sg.GitRepo, sg.Workspace),
		GitRepo:         sg.GitRepo,
		GitBranch:       sg.GitBranch,
		Harness:         sg.Harness,
		ModelName:       sg.Model,
		RunCount:        len(runs),
	})
	s.notifyLive(p.OrgID, "lore_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	depthCopy := effectiveDepth
	go func() {
		time.Sleep(100 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionWithDepth(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginLore, depthCopy, true)
		}
	}()

	targetHref := "/app/marketplace/lore/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.LoreStatusQueued,
			"url":        targetHref,
			"message":    "Lore wiki sync queued — pages will update automatically.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) loreGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginLore, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginLore)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "Lore subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginLore, parseRequestedAnalysisDepth(r), sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginLore, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginLore, creditMsg)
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
	if allowed, reason := s.checkLoreRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	if s.mpEngine != nil {
		if _, _, perr := s.mpEngine.DispatchSessionWithDepth(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginLore, effectiveDepth, true); perr != nil {
			s.fail(w, perr)
			return
		}
	}

	// Wait briefly for in-memory worker completion so browser redirect lands directly on ready wiki pages.
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if doc, gerr := s.accounts.GetLoreSync(r.Context(), p, sessionID); gerr == nil && (doc.Status == tenant.LoreStatusReady || doc.Status == tenant.LoreStatusFailed) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	target := "/app/marketplace/lore/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetLoreSync(r.Context(), p, sessionID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": target, "sync": doc})
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

var loreClientScript = `<script>
(function () {
  function copyClip(txt, btn, doneText) {
    if (!txt) return;
    var orig = btn ? (btn.getAttribute("data-orig") || btn.textContent) : "";
    if (btn) btn.setAttribute("data-orig", orig);
    function finish() {
      if (!btn) return;
      btn.textContent = doneText || "Copied!";
      setTimeout(function () { btn.textContent = orig; }, 1800);
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(txt).then(finish).catch(function () {});
      return;
    }
    var ta = document.createElement("textarea");
    ta.value = txt;
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand("copy"); finish(); } catch (e) {}
    document.body.removeChild(ta);
  }

  // Copy for Agent Handoff, Copy Markdown & Copy Share Link
  var copyHandoffBtn = document.getElementById("lore-copy-handoff");
  if (copyHandoffBtn) {
    copyHandoffBtn.addEventListener("click", function () {
      var el = document.getElementById("lore-agent-handoff");
      copyClip(el ? el.value : "", copyHandoffBtn, "Copied Handoff!");
    });
  }
  var copyMdBtn = document.getElementById("lore-copy-md");
  if (copyMdBtn) {
    copyMdBtn.addEventListener("click", function () {
      var mdEl = document.getElementById("lore-raw-markdown");
      copyClip(mdEl ? mdEl.value : "", copyMdBtn, "Copied Markdown!");
    });
  }
  document.querySelectorAll(".js-copy-lore-link").forEach(function (btn) {
    btn.addEventListener("click", function () {
      copyClip(btn.getAttribute("data-share-url") || window.location.href, btn, "Copied Link!");
    });
  });

  // Visibility & Discoverability PATCH
  document.querySelectorAll("[data-lore-access]").forEach(function (box) {
    var sid = box.getAttribute("data-lore-access") || "";
    var vSel = box.querySelector(".js-lore-vis");
    var dSel = box.querySelector(".js-lore-disc");
    var note = box.querySelector("[data-lore-access-note]");
    function rankV(v) { return v === "public" ? 4 : v === "org" ? 3 : v === "team" ? 2 : v === "squad" ? 1 : 0; }
    function rankD(d) { return d === "org" ? 3 : d === "team" ? 2 : d === "squad" ? 1 : 0; }
    function syncOpts() {
      if (!vSel || !dSel) return;
      var vr = rankV(vSel.value);
      for (var i = 0; i < dSel.options.length; i++) {
        dSel.options[i].disabled = rankD(dSel.options[i].value) > vr;
      }
      if (rankD(dSel.value) > vr) dSel.value = vr === 2 ? "team" : vr === 1 ? "squad" : "hidden";
    }
    syncOpts();
    function patch(payload) {
      fetch("/app/marketplace/lore/" + encodeURIComponent(sid), {
        method: "PATCH",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify(payload)
      }).then(function (r) {
        if (!r.ok) throw new Error("http " + r.status);
        return r.json();
      }).then(function (resp) {
        if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
          window.__step23SoftNav.clearCache();
        }
        if (vSel && resp.visibility) vSel.value = resp.visibility;
        if (dSel && resp.discoverability) dSel.value = resp.discoverability;
        syncOpts();
        if (note) {
          note.textContent = "Saved";
          note.hidden = false;
          setTimeout(function () { note.hidden = true; }, 1800);
        }
      }).catch(function () {
        if (note) {
          note.textContent = "Failed";
          note.hidden = false;
        }
      });
    }
    if (vSel) vSel.addEventListener("change", function () { syncOpts(); patch({visibility: vSel.value}); });
    if (dSel) dSel.addEventListener("change", function () { patch({discoverability: dSel.value}); });
  });

  // Auto-poll when sync is queued or processing
  if (window.__step23LorePollTimer) {
    clearTimeout(window.__step23LorePollTimer);
    window.__step23LorePollTimer = null;
  }
  var pollEl = document.querySelector("[data-lore-poll-status]");
  if (pollEl) {
    var st = pollEl.getAttribute("data-lore-poll-status");
    if (st === "queued" || st === "processing") {
      window.__step23LorePollTimer = setTimeout(function () {
        if (!pollEl.isConnected) return;
        if (window.__step23SoftNav && typeof window.__step23SoftNav.navigate === "function") {
          window.__step23SoftNav.navigate(window.location.href, {push: false, bypassCache: true});
        } else {
          window.location.reload();
        }
      }, 2200);
    }
  }

  // Visual comparison toggle (Side-by-Side vs Slider) & Lightbox
  var dualPane = document.getElementById("lore-visual-dual");
  var splitPane = document.getElementById("lore-visual-split");
  document.querySelectorAll("[data-lore-cmp-mode]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var m = btn.getAttribute("data-lore-cmp-mode");
      document.querySelectorAll("[data-lore-cmp-mode]").forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      if (dualPane) dualPane.hidden = m !== "dual";
      if (splitPane) splitPane.hidden = m === "dual";
    });
  });
  var splitRange = document.getElementById("lore-split-range");
  if (splitRange && splitPane) {
    splitRange.addEventListener("input", function () {
      splitPane.style.setProperty("--split", splitRange.value + "%");
    });
  }

  var lbDlg = document.getElementById("lore-lightbox");
  var lbImg = document.getElementById("lore-lb-img");
  var lbTitle = document.getElementById("lore-lb-title");
  function openLoreLightbox(src, title) {
    if (!lbDlg || !lbImg || !src) return;
    lbImg.src = src;
    if (lbTitle) lbTitle.textContent = title || "Visual Reference";
    if (typeof lbDlg.showModal === "function") lbDlg.showModal();
    else lbDlg.setAttribute("open", "open");
  }
  document.querySelectorAll("[data-lore-zoom-src]").forEach(function (el) {
    el.addEventListener("click", function () {
      openLoreLightbox(el.getAttribute("data-lore-zoom-src"), el.getAttribute("data-lore-zoom-label") || "");
    });
  });
  var lbClose = document.getElementById("lore-lb-close");
  if (lbClose && lbDlg) {
    lbClose.addEventListener("click", function () {
      if (typeof lbDlg.close === "function") lbDlg.close();
      else lbDlg.removeAttribute("open");
    });
    lbDlg.addEventListener("click", function (e) {
      if (e.target === lbDlg) {
        if (typeof lbDlg.close === "function") lbDlg.close();
        else lbDlg.removeAttribute("open");
      }
    });
  }

  // Client-side instant sidebar search & keyboard shortcut
  var searchIn = document.getElementById("lore-tree-search");
  if (searchIn) {
    searchIn.addEventListener("input", function () {
      var q = searchIn.value.trim().toLowerCase();
      document.querySelectorAll("[data-lore-tree-item]").forEach(function (item) {
        var hay = (item.getAttribute("data-search-text") || "").toLowerCase();
        item.hidden = !!(q && hay.indexOf(q) === -1);
      });
    });
  }

  if (window.__step23LoreKeyHandler) {
    document.removeEventListener("keydown", window.__step23LoreKeyHandler);
  }
  window.__step23LoreKeyHandler = function (ev) {
    if (!searchIn || !searchIn.isConnected) return;
    if (ev.target && /INPUT|SELECT|TEXTAREA/.test(ev.target.tagName)) {
      if (ev.key === "Escape") ev.target.blur();
      return;
    }
    if (ev.key === "/") {
      ev.preventDefault();
      searchIn.focus();
    }
  };
  document.addEventListener("keydown", window.__step23LoreKeyHandler);
})();
</script>`

var loreWikiTmpl = template.Must(template.New("lore_wiki").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{if .IsSingleSync}}{{.SyncDoc.Title}} · Lore{{else}}Lore · Engineering Docs &amp; Handoff{{end}}</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack"{{if .IsSingleSync}} data-lore-poll-status="{{.SyncDoc.Status}}"{{end}}>
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card lore-hero">
  <div class="lore-hero-top">
    <div>
      {{if .IsSingleSync}}
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/lore">← All Lore Docs</a> · {{else}}<span>✦ 23step Lore · </span>{{end}}<span>{{.ActiveRepo}}</span> · r{{.SyncDoc.SessionRevision}}</p>
      {{end}}
      <div class="lore-title-row">
        <span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span>
        <h1>{{if .IsSingleSync}}{{.SyncDoc.Title}}{{else}}{{.ActiveRepo}} · Lore{{end}}</h1>
        <span class="chip chip-new">{{.NewCount}} created</span>
        {{if gt .UpdCount 0}}<span class="chip chip-upd">{{.UpdCount}} updated</span>{{end}}
      </div>
      <p class="muted" style="margin:4px 0 0;font-size:0.86rem">
        {{if .IsSingleSync}}
          {{if .SyncDoc.Summary}}{{.SyncDoc.Summary}}{{else}}Feature documentation, fixes, design diagrams, decisions, onboarding, and open gaps for continuing work.{{end}}
        {{else}}
          Simple feature docs, fixes, design diagrams, decisions, onboarding, and open gaps—ready for the next developer or agent.
        {{end}}
      </p>
    </div>

    <div class="row lore-hero-actions">
      {{if not .IsSingleSync}}
      <div class="seg" role="group" aria-label="Lore workspace mode">
        <a class="seg-btn{{if eq .Tab "wiki"}} is-on{{end}}" href="{{.Filter.WithTab "wiki"}}" title="Docs — Browse evergreen feature docs, architecture diagrams, onboarding, and open gaps" data-plugin-tip="Docs — Browse evergreen feature docs, architecture diagrams, onboarding, and open gaps">Docs</a>
        <a class="seg-btn{{if eq .Tab "syncs"}} is-on{{end}}" href="{{.Filter.WithTab "syncs"}}" title="Syncs — View recent session updates synced into Lore" data-plugin-tip="Syncs — View recent session updates synced into Lore">Updates ({{len .SyncItems}})</a>
      </div>
      <div class="seg" role="group" aria-label="Lore scope">
        <a class="seg-btn{{if eq .View "all"}} is-on{{end}}" href="{{.Filter.WithView "all"}}">All</a>
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
      {{else}}
        {{if .CanManage}}
        <div class="session-access-controls" data-lore-access="{{.SyncDoc.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="Lore link access (Visibility)">
            <span class="ctrl-label">Visibility</span>
            <select class="js-lore-vis" aria-label="Lore visibility">
              <option value="private"{{if eq .SyncDoc.Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .SyncDoc.Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .SyncDoc.Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .SyncDoc.Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .SyncDoc.Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="Lore feed discoverability">
            <span class="ctrl-label">Listed in</span>
            <select class="js-lore-disc" aria-label="Lore discoverability">
              <option value="hidden"{{if eq .SyncDoc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .SyncDoc.Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .SyncDoc.Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .SyncDoc.Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-lore-access-note hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-sm js-copy-lore-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable Lore link to clipboard" data-plugin-tip="Copy Link — Copy shareable Lore link to clipboard">Copy Link</button>
        {{if .DocIsDeep}}<span class="badge" title="Generated with Deep analysis mode">✦ Deep</span>{{end}}
        {{if .InSameOrg}}
        <form method="POST" action="{{.GenerateHref}}" style="display:inline">
          <button type="submit" class="ghost btn btn-sm" title="Re-sync — Regenerate Lore docs from the latest session data ({{.DefaultDepthCredits}} cr)" data-plugin-tip="Re-sync — Regenerate Lore docs from the latest session data ({{.DefaultDepthCredits}} cr)">↻ Re-sync</button>
        </form>
        <form method="POST" action="{{.GenerateHref}}" style="display:inline">
          <input type="hidden" name="analysis_depth" value="{{.AltDepth}}">
          {{if eq .AltDepth "deep"}}
          <button type="submit" class="ghost btn btn-sm" title="Deep re-sync — Synthesize Lore docs with deeper architectural reasoning ({{.AltDepthCredits}} credits)" data-plugin-tip="Deep re-sync — Synthesize Lore docs with deeper architectural reasoning ({{.AltDepthCredits}} credits)">✦ Deep re-sync ({{.AltDepthCredits}} cr)</button>
          {{else}}
          <button type="submit" class="ghost btn btn-sm" title="Standard re-sync — Re-sync Lore in fast Standard mode ({{.AltDepthCredits}} credits)" data-plugin-tip="Standard re-sync — Re-sync Lore in fast Standard mode ({{.AltDepthCredits}} credits)">Standard re-sync ({{.AltDepthCredits}} cr)</button>
          {{end}}
        </form>
        <a class="ghost btn btn-sm" href="{{.SessionHref}}" title="Source Session — Open the source 23step session replay" data-plugin-tip="Source Session — Open the source 23step session replay">Source Session →</a>
        {{end}}
      {{end}}
      {{if .ActivePage}}
      <button type="button" id="lore-copy-handoff" class="btn btn-sm" title="Copy for Agent — Copy a concise continuation brief (overview, entry points, commands, decisions, and open gaps) ready to paste into a coding agent" data-plugin-tip="Copy for Agent — Copy a concise continuation brief (overview, entry points, commands, decisions, and open gaps) ready to paste into a coding agent">Copy for Agent</button>
      <button type="button" id="lore-copy-md" class="ghost btn btn-sm" title="Copy Markdown — Copy this Lore documentation page as Markdown" data-plugin-tip="Copy Markdown — Copy this Lore documentation page as Markdown">Copy Markdown</button>
      {{end}}
    </div>
  </div>

  {{if and .RepoKeys (gt (len .RepoKeys) 1)}}
  <div class="lore-repo-strip">
    <span class="muted" style="font-size:0.75rem;font-weight:600">Repository:</span>
    {{range .RepoKeys}}
      <a class="chip{{if eq . $.ActiveRepo}} is-selected-repo{{end}}" href="{{$.Filter.WithRepo .}}">{{.}}</a>
    {{end}}
  </div>
  {{end}}
</section>

{{if .Candidates}}
<section class="card mp-candidates-card">
  <div class="mp-candidates-head">
    <strong>Completed sessions ready to document in Lore</strong>
    <span class="muted">Generate or update feature docs, design diagrams, decisions, onboarding, and gaps</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/lore/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs" type="submit" title="Lore — Document the feature, fixes, design diagram, decisions, onboarding, and open gaps from this session" data-plugin-tip="Lore — Document the feature, fixes, design diagram, decisions, onboarding, and open gaps from this session">✦ Sync to Lore</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if and .IsSingleSync (ne .SyncDoc.Status "ready")}}
<section class="card empty">
  {{if eq .SyncDoc.Status "failed"}}
    <h2>Lore synthesis failed</h2>
    <p class="muted">{{.SyncDoc.ErrorMessage}}</p>
  {{else}}
    <h2>Writing Lore documentation…</h2>
    <p class="muted">Synthesizing feature docs, design diagrams, decisions, onboarding, and open gaps. This page refreshes automatically.</p>
  {{end}}
</section>
{{else if eq .Tab "syncs"}}
  {{if not .SyncItems}}
  <section class="card empty">
    <h2>No sessions documented in Lore yet</h2>
    <p class="muted">Completed sessions sync automatically based on your trigger mode, or click <strong>✦ Sync to Lore</strong> above.</p>
  </section>
  {{else}}
  <ul class="mp-lastlook-list">
    {{range .SyncItems}}
    <li class="card mp-lastlook-card">
      <div class="mp-lastlook-card-head">
        <div>
          <div class="mp-lastlook-badges">
            <span class="lastlook-verdict-pill {{if eq .Status "ready"}}is-safe{{else if eq .Status "failed"}}is-blocked{{else}}is-pending{{end}}">{{if eq .Status "ready"}}+{{.PagesCreated}} new · {{.PagesUpdated}} updated{{else if eq .Status "failed"}}Sync failed{{else}}⟳ Syncing…{{end}}</span>
            {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
            <span class="chip chip-vis chip-vis-{{.Visibility}}">{{.Visibility}}</span>
            <span class="chip chip-disc">{{.Discoverability}}</span>
          </div>
          <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
        </div>
        <div class="row lastlook-card-actions">
          <button type="button" class="ghost btn btn-xs js-copy-lore-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable Lore link to clipboard" data-plugin-tip="Copy Link — Copy shareable Lore link to clipboard">Copy Link</button>
          <a class="btn btn-xs" href="{{.Href}}" title="Open Lore — View feature docs, diagrams, decisions, onboarding, and gaps" data-plugin-tip="Open Lore — View feature docs, diagrams, decisions, onboarding, and gaps">Open Docs →</a>
          <a class="ghost btn btn-xs" href="{{.SessionHref}}" title="Source Session — Open recorded 23step session replay" data-plugin-tip="Source Session — Open recorded 23step session replay">Session</a>
        </div>
      </div>
      {{if .Summary}}<p class="mp-lastlook-tldr">{{.Summary}}</p>{{end}}
      <p class="muted mp-lastlook-meta">{{.OwnerEmail}} · {{.UpdatedDisplay}}</p>
    </li>
    {{end}}
  </ul>
  {{end}}
{{else if not .ActivePage}}
  <section class="card empty">
    <h2>No Lore documentation yet</h2>
    <p class="muted">Completed coding sessions appear here as clean feature docs, design diagrams, decisions, onboarding, and open gaps.</p>
  </section>
{{else}}
  <div class="lore-workspace-grid">
    <!-- Left Column: Simple Categorized Docs Tree + On This Page -->
    <aside class="card lore-sidebar" aria-label="Documentation pages">
      <div class="lore-search-wrap">
        <input type="search" id="lore-tree-search" class="lore-search-input" placeholder="Filter docs… (/)" autocomplete="off">
      </div>
      <div class="lore-tree-groups">
        {{range .Tree}}
        <div class="lore-tree-group">
          <div class="lore-tree-kicker">{{.Name}}</div>
          {{range .Items}}
          <a class="lore-tree-link{{if eq .Slug $.ActivePage.Slug}} is-active{{end}}" href="{{.Href}}" data-lore-tree-item data-search-text="{{.Title}} {{.Summary}} {{.Category}}">
            <span class="lore-tree-title">{{.Title}}</span>
            <span class="lore-tree-badges">
              {{if gt .GapCount 0}}<span class="lore-gap-pill" title="{{.GapCount}} open gap(s)">{{.GapCount}}</span>{{end}}
              <span class="lore-op-badge {{.OpClass}}">{{.OpBadge}}</span>
            </span>
          </a>
          {{end}}
        </div>
        {{end}}
      </div>

      <div class="lore-sidebar-toc">
        <div class="lore-tree-kicker">On This Page</div>
        <nav class="lore-toc-nav" aria-label="Page sections">
          {{if .ActivePage.Overview}}<a href="#sec-lore-overview">Overview</a>{{end}}
          {{if .ActivePage.DiagramSVG}}<a href="#sec-lore-diagram">Design Diagram</a>{{end}}
          {{if .ActivePage.Fixes}}<a href="#sec-lore-fixes">Fixes Made ({{len .ActivePage.Fixes}})</a>{{end}}
          {{if .ActivePage.Decisions}}<a href="#sec-lore-decisions">Decisions ({{len .ActivePage.Decisions}})</a>{{end}}
          {{if .ActivePage.Onboarding}}<a href="#sec-lore-onboarding">Onboarding</a>{{end}}
          {{if .ActivePage.Gaps}}<a href="#sec-lore-gaps">Open Gaps ({{len .ActivePage.Gaps}})</a>{{end}}
          {{range .ActivePage.Sections}}<a href="#{{.ID}}">{{.Heading}}</a>{{end}}
          {{if .ActivePage.VisualProof}}<a href="#sec-lore-visual">Visual Reference</a>{{end}}
        </nav>
      </div>
    </aside>

    <!-- Main Column: Focused Feature & Handoff Documentation -->
    <article class="card lore-article" id="lore-article-root">
      <header class="lore-article-head">
        <div class="lore-breadcrumb">
          <span>{{.ActivePage.RepoKey}} &nbsp;/&nbsp; {{.ActivePage.Category}}</span>
          <span class="lore-op-badge {{.ActivePage.OpClass}}">{{.ActivePage.OpLabel}}</span>
        </div>
        <h2>{{.ActivePage.Title}}</h2>
        {{if and .ActivePage.Summary (ne .ActivePage.Summary .ActivePage.Overview)}}<p class="lore-article-lead">{{.ActivePage.Summary}}</p>{{end}}
        <div class="lore-article-meta">
          <span>{{.ActivePage.ReadTime}}</span>
          <span>·</span>
          <span>Updated {{.ActivePage.UpdatedShort}}</span>
          {{if gt .ActivePage.GapCount 0}}
          <span>·</span>
          <a href="#sec-lore-gaps" class="lore-meta-gaps">{{.ActivePage.GapCount}} open gap{{if ne .ActivePage.GapCount 1}}s{{end}}</a>
          {{end}}
          {{if .ActivePage.LastSessionID}}
          <span>·</span>
          <a href="{{.ActivePage.SessionHref}}">Source session</a>
          {{end}}
        </div>
      </header>

      {{if .ActivePage.Overview}}
      <section class="lore-sec" id="sec-lore-overview">
        <div class="lore-sec-head">
          <h3>Overview</h3>
        </div>
        <p class="lore-sec-body">{{.ActivePage.Overview}}</p>
      </section>
      {{end}}

      {{if .ActivePage.DiagramSVG}}
      <section class="lore-sec" id="sec-lore-diagram">
        <div class="lore-sec-head">
          <h3>{{if .ActivePage.DiagramTitle}}{{.ActivePage.DiagramTitle}}{{else}}Design Diagram{{end}}</h3>
        </div>
        {{if .ActivePage.DiagramCap}}<p class="muted" style="margin:0 0 10px;font-size:0.84rem">{{.ActivePage.DiagramCap}}</p>{{end}}
        <div class="lastlook-diagram-wrap"><div class="lastlook-diagram-inner">{{.ActivePage.DiagramSVG}}</div></div>
        {{if .ActivePage.DiagramMermaid}}
        <details class="lore-mermaid-details">
          <summary>Mermaid source</summary>
          <pre><code>{{.ActivePage.DiagramMermaid}}</code></pre>
        </details>
        {{end}}
      </section>
      {{end}}

      {{if .ActivePage.Fixes}}
      <section class="lore-sec" id="sec-lore-fixes">
        <div class="lore-sec-head">
          <h3>Fixes Made</h3>
        </div>
        <div class="lore-card-list">
          {{range .ActivePage.Fixes}}
          <div class="lore-item-card is-fix">
            <div class="lore-item-title">{{.Title}}</div>
            <p class="lore-item-body">{{.Fix}}</p>
            {{if .RootCause}}<p class="lore-item-sub"><strong>Root cause:</strong> {{.RootCause}}</p>{{end}}
            {{if .Files}}
            <div class="lore-file-chips">
              {{range .Files}}<code>{{.}}</code>{{end}}
            </div>
            {{end}}
          </div>
          {{end}}
        </div>
      </section>
      {{end}}

      {{if .ActivePage.Decisions}}
      <section class="lore-sec" id="sec-lore-decisions">
        <div class="lore-sec-head">
          <h3>Decisions</h3>
        </div>
        <div class="lore-card-list">
          {{range .ActivePage.Decisions}}
          <div class="lore-item-card is-decision">
            <div class="lore-item-title">{{.Decision}}</div>
            {{if and .Rationale (ne .Rationale .Decision)}}<p class="lore-item-body">{{.Rationale}}</p>{{end}}
            {{if .Alternative}}<p class="lore-item-sub"><strong>Alternative / trade-off:</strong> {{.Alternative}}</p>{{end}}
          </div>
          {{end}}
        </div>
      </section>
      {{end}}

      {{if .ActivePage.Onboarding}}
      <section class="lore-sec" id="sec-lore-onboarding">
        <div class="lore-sec-head">
          <h3>Onboarding &amp; Continuation</h3>
        </div>
        <div class="lore-onboard-grid">
          {{if .ActivePage.Onboarding.EntryPoints}}
          <div class="lore-onboard-box">
            <div class="lore-onboard-kicker">Entry Points</div>
            <ul class="lore-bullets">
              {{range .ActivePage.Onboarding.EntryPoints}}<li><code>{{.}}</code></li>{{end}}
            </ul>
          </div>
          {{end}}
          {{if .ActivePage.Onboarding.ConfigAndEnv}}
          <div class="lore-onboard-box">
            <div class="lore-onboard-kicker">Config &amp; Interfaces</div>
            <ul class="lore-bullets">
              {{range .ActivePage.Onboarding.ConfigAndEnv}}<li>{{.}}</li>{{end}}
            </ul>
          </div>
          {{end}}
          {{if .ActivePage.Onboarding.SetupAndRun}}
          <div class="lore-onboard-box lore-onboard-wide">
            <div class="lore-onboard-kicker">Run &amp; Verify</div>
            <div class="lore-code-panel">
              <pre><code>{{range $i, $cmd := .ActivePage.Onboarding.SetupAndRun}}{{if gt $i 0}}
{{end}}{{$cmd}}{{end}}</code></pre>
            </div>
          </div>
          {{end}}
          {{if .ActivePage.Onboarding.Gotchas}}
          <div class="lore-onboard-box lore-onboard-wide">
            <div class="lore-onboard-kicker">Gotchas &amp; Invariants</div>
            <ul class="lore-bullets">
              {{range .ActivePage.Onboarding.Gotchas}}<li>{{.}}</li>{{end}}
            </ul>
          </div>
          {{end}}
        </div>
      </section>
      {{end}}

      {{if .ActivePage.Gaps}}
      <section class="lore-sec" id="sec-lore-gaps">
        <div class="lore-sec-head">
          <h3>Open Gaps &amp; Next Steps</h3>
        </div>
        <div class="lore-card-list">
          {{range .ActivePage.Gaps}}
          <div class="lore-item-card is-gap is-sev-{{.Severity}}">
            <div class="lore-gap-head">
              <span class="lore-sev-pill is-{{.Severity}}">{{.Severity}}</span>
              <span class="lore-item-title">{{.Title}}</span>
              {{if .TargetFile}}<code class="lore-gap-file">{{.TargetFile}}</code>{{end}}
            </div>
            <p class="lore-item-body">{{.Detail}}</p>
            {{if .NextStep}}<p class="lore-gap-next"><strong>Next step:</strong> {{.NextStep}}</p>{{end}}
          </div>
          {{end}}
        </div>
      </section>
      {{end}}

      {{range .ActivePage.Sections}}
      <section class="lore-sec" id="{{.ID}}">
        <div class="lore-sec-head">
          <h3>{{.Heading}}</h3>
        </div>
        {{if .Body}}
        <p class="lore-sec-body">{{.Body}}</p>
        {{end}}
        {{if .Bullets}}
        <ul class="lore-bullets">
          {{range .Bullets}}<li>{{.}}</li>{{end}}
        </ul>
        {{end}}
        {{if .Callout}}
        <div class="lore-callout">{{.Callout}}</div>
        {{end}}
        {{if and .TableHeaders .TableRows}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr>{{range .TableHeaders}}<th>{{.}}</th>{{end}}</tr></thead>
            <tbody>
              {{range .TableRows}}<tr>{{range .}}<td>{{.}}</td>{{end}}</tr>{{end}}
            </tbody>
          </table>
        </div>
        {{end}}
        {{if .CodeBlock}}
        <div class="lore-code-panel">
          {{if .CodeTitle}}<div class="lore-code-head"><span>{{.CodeTitle}}</span></div>{{end}}
          <pre><code>{{.CodeBlock}}</code></pre>
        </div>
        {{end}}
      </section>
      {{end}}

      {{if .ActivePage.VisualProof}}
      <section class="lore-sec" id="sec-lore-visual">
        <div class="lore-sec-head">
          <h3>Visual Reference</h3>
          {{if .ActivePage.HasDualVisual}}
          <div class="seg" role="group" aria-label="Visual comparison layout">
            <button type="button" class="seg-btn is-on" data-lore-cmp-mode="dual">Side-by-Side</button>
            <button type="button" class="seg-btn" data-lore-cmp-mode="split">Split Slider</button>
          </div>
          {{end}}
        </div>

        <div class="lore-visual-grid" id="lore-visual-dual">
          {{range .ActivePage.VisualProof}}
          <figure class="lore-shot-card">
            <img src="{{.ThumbPath}}" alt="{{.Label}}" loading="lazy" data-lore-zoom-src="{{.FullPath}}" data-lore-zoom-label="{{.Label}}">
            <figcaption>
              <strong>{{.Label}}</strong>
              {{if .Observation}}<span>{{.Observation}}</span>{{end}}
            </figcaption>
          </figure>
          {{end}}
        </div>

        {{if .ActivePage.HasDualVisual}}
        {{$vp0 := index .ActivePage.VisualProof 0}}
        {{$vp1 := index .ActivePage.VisualProof 1}}
        <div class="lastlook-compare-stage" id="lore-visual-split" style="--split:50%;margin-top:10px" hidden>
          <img class="lastlook-compare-after-img" src="{{$vp1.ThumbPath}}" alt="{{$vp1.Label}}">
          <div class="lastlook-compare-before-clip">
            <img class="lastlook-compare-before-img" src="{{$vp0.ThumbPath}}" alt="{{$vp0.Label}}">
          </div>
          <div class="lastlook-compare-divider" aria-hidden="true"><span class="lastlook-compare-knob">‹ ›</span></div>
          <span class="lastlook-compare-tag is-before">{{$vp0.Label}}</span>
          <span class="lastlook-compare-tag is-after">{{$vp1.Label}}</span>
          <input type="range" id="lore-split-range" class="lastlook-compare-range" min="5" max="95" value="50" aria-label="Compare visual states">
        </div>
        {{end}}
      </section>
      {{end}}
    </article>
  </div>
  `+pluginCollabSectionPartial+`
  <textarea id="lore-raw-markdown" hidden readonly>{{.ActivePage.Markdown}}</textarea>
  <textarea id="lore-agent-handoff" hidden readonly>{{.ActivePage.AgentHandoff}}</textarea>
{{end}}

<dialog class="lastlook-lightbox" id="lore-lightbox">
  <div class="lastlook-lightbox-box">
    <div class="lastlook-lightbox-head">
      <strong id="lore-lb-title">Visual Reference</strong>
      <button type="button" class="ghost btn btn-xs" id="lore-lb-close">Close ✕</button>
    </div>
    <div class="lastlook-lightbox-stage">
      <img id="lore-lb-img" src="" alt="">
    </div>
  </div>
</dialog>
</main>
`+marketplaceModalScript+loreClientScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var loreSettingsTmpl = template.Must(template.New("lore_settings").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Lore Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/lore">← Back to Lore Docs</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>Lore Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Tune when Lore automatically updates feature docs, fixes, design diagrams, decisions, onboarding, and gaps from completed sessions. Organization admins control org, team, and squad enablement; team admins can manage squads in their team.</p>
</section>

<section class="card stack-sm" id="lore-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/lore/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically create and update Lore wiki pages for substantive completed sessions.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-sync Lore when a completed session pushes commits or creates/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Sync sessions into Lore only when explicitly requested via <strong>✦ Sync to Lore</strong>.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Automatically sync every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently set to <strong>{{.TriggerModeLabel}}</strong>. Only an organization admin can change the organization-wide trigger mode.</p>
  {{end}}
</section>

<section class="card stack-sm" id="lore-depth-settings">
  <div class="subgroup-head">
    <h2>Analysis Depth</h2>
    <span class="badge">Current: {{.AnalysisDepthLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/lore/settings" class="stack-sm">
    <input type="hidden" name="action" value="analysis_depth">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if ne .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="standard"{{if ne .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Standard ({{.StandardCredits}} credits / sync)</strong>
          <span>Fast, evergreen repository wiki updates for everyday sessions.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="deep"{{if eq .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Deep ({{.DeepCredits}} credits / sync · 2× credits)</strong>
          <span>Deeper cross-file architectural synthesis, sharper design diagrams, and richer trade-off documentation.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save analysis depth</button></div>
  </form>
  {{else}}
  <p class="muted">Analysis depth is currently set to <strong>{{.AnalysisDepthLabel}}</strong>. Only an organization admin can change the organization-wide default depth.</p>
  {{end}}
</section>

<section class="card stack-sm" id="lore-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    <span class="muted" style="font-size:0.8rem">Hierarchical rules (Org → Team → Squad)</span>
  </div>
  <div class="mp-scope-row">
    <div>
      <strong>Organization-wide Lore</strong>
      <p class="muted" style="margin:2px 0 0;font-size:0.82rem">Master switch for {{.Org.Name}} without canceling your subscription.</p>
    </div>
    {{if .CanManageOrg}}
    <form method="POST" action="/app/marketplace/plugins/lore/settings">
      <input type="hidden" name="action" value="org_toggle">
      <input type="hidden" name="return_to" value="settings">
      <input type="hidden" name="enabled" value="{{if .Sub.Enabled}}0{{else}}1{{end}}">
      <button type="submit" class="ghost btn btn-xs">{{if .Sub.Enabled}}Disable for org{{else}}Enable for org{{end}}</button>
    </form>
    {{else}}
      <span class="badge">{{if .Sub.Enabled}}Enabled{{else}}Disabled{{end}}</span>
    {{end}}
  </div>
  {{range .Teams}}
  <div class="mp-scope-row">
    <div>
      <strong>Team: {{.Name}}</strong>
      <p class="muted" style="margin:2px 0 0;font-size:0.8rem">{{if .InheritedDisabled}}Disabled at organization level{{else if .EffectiveEnabled}}Active for team members{{else}}Disabled for this team{{end}}</p>
    </div>
    {{if .CanToggle}}
    <form method="POST" action="/app/marketplace/plugins/lore/settings">
      <input type="hidden" name="action" value="team_toggle">
      <input type="hidden" name="team_id" value="{{.ID}}">
      <input type="hidden" name="return_to" value="settings">
      <input type="hidden" name="enabled" value="{{if .LastLookEnabled}}0{{else}}1{{end}}">
      <button type="submit" class="ghost btn btn-xs">{{if .LastLookEnabled}}Disable team{{else}}Enable team{{end}}</button>
    </form>
    {{end}}
  </div>
  {{end}}
  {{range .Squads}}
  <div class="mp-scope-row">
    <div>
      <strong>Squad: {{.Name}}</strong> <span class="muted">({{.TeamName}})</span>
      <p class="muted" style="margin:2px 0 0;font-size:0.8rem">{{if .InheritedDisabled}}{{.InheritedReason}}{{else if .EffectiveEnabled}}Active for squad members{{else}}Disabled for this squad{{end}}</p>
    </div>
    {{if .CanToggle}}
    <form method="POST" action="/app/marketplace/plugins/lore/settings">
      <input type="hidden" name="action" value="squad_toggle">
      <input type="hidden" name="squad_id" value="{{.ID}}">
      <input type="hidden" name="return_to" value="settings">
      <input type="hidden" name="enabled" value="{{if .LastLookEnabled}}0{{else}}1{{end}}">
      <button type="submit" class="ghost btn btn-xs">{{if .LastLookEnabled}}Disable squad{{else}}Enable squad{{end}}</button>
    </form>
    {{end}}
  </div>
  {{end}}
</section>
</main>
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

func (s *Server) populateListedSessionsLore(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	loreSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginLore)
	if err != nil || !loreSub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	lMap := s.accounts.LoreStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLore, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginLore, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].LoreSubscribed = true
		sessions[i].LoreEnabled = ownerEn && callerAllowed
		sessions[i].LoreHref = "/app/marketplace/lore/" + url.PathEscape(sid)
		sessions[i].LoreGenerateHref = "/app/marketplace/lore/" + url.PathEscape(sid) + "/generate"
		if doc, found := lMap[sid]; found {
			sessions[i].LoreStatus = doc.Status
		}
	}
}
