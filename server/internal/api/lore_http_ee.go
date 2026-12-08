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
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/ee/lore"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/reviewkit"
	"github.com/23Step/23step/server/internal/tenant"
)

const adrBasePath = "/app/marketplace/adr"

type adrFilterState struct {
	View            string
	Repo            string
	Query           string
	Visibility      string
	Discoverability string
	Author          string
}

func (f adrFilterState) Href() string {
	v := url.Values{}
	if f.View != "" && f.View != "all" {
		v.Set("view", f.View)
	}
	if f.Repo != "" {
		v.Set("repo", f.Repo)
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
		return adrBasePath
	}
	return adrBasePath + "?" + v.Encode()
}

func (f adrFilterState) WithView(view string) string {
	f.View = view
	return f.Href()
}

func (f adrFilterState) WithRepo(repo string) string {
	f.Repo = repo
	return f.Href()
}

type adrFeedItem struct {
	tenant.LoreSync
	Href           string
	ShareHref      string
	ShareURL       string
	DownloadHref   string
	SessionHref    string
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
	ADRStatus      string
	ADRStatusClass string
	Filename       string
	OptionCount    int
	HasDiagram     bool
	QuestionCount  int
	NoMajor        bool
}

type adrDocView struct {
	Record         *lore.ADRRecord
	RepoKey        string
	StatusClass    string
	DiagramSVG     template.HTML
	DiagramMermaid string
	VisualProof    []lastlook.VisualProofItem
	HasDualVisual  bool
	Evidence       []lore.LoreEvidenceItem
	Runs           []lore.LoreRunSummary
	Markdown       string
	Handoff        string
	DownloadName   string
	UpdatedShort   string
	SessionHref    string
	HasChosenOpt   bool
	RejectedCount  int
	IsLegacyPage   bool
	LegacySections []lore.LorePageSection
}

func adrStatusBadgeClass(status string) string {
	switch lore.NormalizeADRStatus(status, lore.ADRStatusProposed) {
	case lore.ADRStatusAccepted:
		return "is-accepted"
	case lore.ADRStatusNeedsVerification:
		return "is-verify"
	case lore.ADRStatusSuperseded:
		return "is-superseded"
	case lore.ADRStatusDeprecated:
		return "is-deprecated"
	default:
		return "is-proposed"
	}
}

func loreSharePath(doc tenant.LoreSync) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/l/" + strings.TrimSpace(doc.ShareID)
	}
	return adrBasePath + "/" + url.PathEscape(doc.SessionID)
}

func rewriteLoreMediaURLs(shareOrSessionKey string, isPublicShort bool, vp []lastlook.VisualProofItem, ev []lore.LoreEvidenceItem) {
	key := url.PathEscape(strings.TrimSpace(shareOrSessionKey))
	if key == "" {
		return
	}
	prefix := adrBasePath + "/"
	if isPublicShort {
		prefix = "/l/"
	}
	for i := range vp {
		if vp[i].RunID != "" && vp[i].Seq > 0 {
			r := url.PathEscape(vp[i].RunID)
			vp[i].ThumbPath = fmt.Sprintf("%s%s/thumb/%s/%d", prefix, key, r, vp[i].Seq)
			vp[i].FullPath = fmt.Sprintf("%s%s/frames/%s/%d", prefix, key, r, vp[i].Seq)
		}
	}
	for i := range ev {
		if ev[i].Kind == "frame" && ev[i].RunID != "" && ev[i].Seq > 0 {
			r := url.PathEscape(ev[i].RunID)
			ev[i].ThumbPath = fmt.Sprintf("%s%s/thumb/%s/%d", prefix, key, r, ev[i].Seq)
			ev[i].FullPath = fmt.Sprintf("%s%s/frames/%s/%d", prefix, key, r, ev[i].Seq)
		}
		if ev[i].StepHref != "" {
			ev[i].StepHref = reviewkit.SafeInternalHref(ev[i].StepHref, "/app/", "/s/")
		}
	}
}

func buildADRDocView(doc tenant.LoreSync, sl lore.StructuredLoreSync) *adrDocView {
	repoKey := nonEmptyStr(sl.RepoKey, doc.RepoKey)
	rec := lore.ExtractEffectiveADR(sl, doc.Title, repoKey, doc.GitBranch, doc.OwnerEmail, doc.UpdatedAt)
	if rec == nil {
		return nil
	}
	diag := rec.Diagram
	var diagSVG template.HTML
	if len(diag.Nodes) > 0 || strings.TrimSpace(diag.Mermaid) != "" {
		if rendered := lastlook.RenderDiagramSVG(diag); rendered != "" {
			diagSVG = template.HTML(rendered)
		}
	}
	md := strings.TrimSpace(doc.Markdown)
	if md == "" || sl.ADR != nil {
		if compiled := strings.TrimSpace(lore.CompileADRMarkdown(repoKey, rec, sl.Evidence, sl.Runs)); compiled != "" && (md == "" || strings.HasPrefix(md, "# ADR:")) {
			md = compiled
		}
	}
	dlName := path.Base(nonEmptyStr(rec.Filename, lore.BuildADRFilename(rec.Date, rec.Slug)))
	if !strings.HasSuffix(dlName, ".md") {
		dlName += ".md"
	}
	rejected := 0
	hasChosen := false
	for _, o := range rec.Options {
		if o.Chosen {
			hasChosen = true
		} else {
			rejected++
		}
	}
	var evCopy []lore.LoreEvidenceItem
	for _, e := range sl.Evidence {
		e.StepHref = reviewkit.SafeInternalHref(e.StepHref, "/app/", "/s/")
		evCopy = append(evCopy, e)
	}
	return &adrDocView{
		Record:         rec,
		RepoKey:        repoKey,
		StatusClass:    adrStatusBadgeClass(rec.Status),
		DiagramSVG:     diagSVG,
		DiagramMermaid: strings.TrimSpace(diag.Mermaid),
		VisualProof:    sl.VisualProof,
		HasDualVisual:  len(sl.VisualProof) >= 2,
		Evidence:       evCopy,
		Runs:           sl.Runs,
		Markdown:       md,
		Handoff:        lore.CompileADRHandoff(repoKey, rec),
		DownloadName:   dlName,
		UpdatedShort:   formatShortDate(doc.UpdatedAt),
		SessionHref:    tenant.SessionHrefForID(doc.SessionID),
		HasChosenOpt:   hasChosen,
		RejectedCount:  rejected,
	}
}

func (s *Server) loreHomePage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, adrBasePath)
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginLore)
	adrSub, hasSub := subMap[tenant.PluginLore]
	if !hasSub || !adrSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "enable ADR in Session Marketplace to access this plugin")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	q := r.URL.Query()
	repoFilter := strings.TrimSpace(q.Get("repo"))
	legacyPageSlug := strings.ToLower(strings.TrimSpace(q.Get("page")))

	// Preserve direct links to archived legacy Lore pages (?repo=...&page=...).
	if legacyPageSlug != "" && !wantsJSON(r) {
		if pg, perr := s.accounts.GetLorePage(r.Context(), p, legacyPageSlug, repoFilter); perr == nil {
			var payload lore.StoredPagePayload
			_ = json.Unmarshal([]byte(pg.PageJSON), &payload)
			synth := lore.StructuredLoreSync{
				RepoKey:     pg.RepoKey,
				Summary:     pg.Summary,
				Diagram:     payload.Diagram,
				VisualProof: payload.VisualProof,
				Evidence:    payload.Evidence,
				Runs:        payload.Runs,
				Pages: []lore.LorePageDraft{{
					Slug:       pg.Slug,
					Category:   pg.Category,
					Title:      pg.Title,
					Operation:  pg.Operation,
					Summary:    pg.Summary,
					ReadTime:   pg.ReadTime,
					Overview:   payload.Overview,
					Diagram:    payload.Diagram,
					Fixes:      payload.Fixes,
					Decisions:  payload.Decisions,
					Onboarding: payload.Onboarding,
					Gaps:       payload.Gaps,
					Sections:   payload.Sections,
					Markdown:   pg.Markdown,
				}},
			}
			synthDoc := tenant.LoreSync{
				OrgID:           pg.OrgID,
				SessionID:       nonEmptyStr(pg.LastSessionID, pg.Slug),
				ShareID:         pg.ShareID,
				SessionRevision: pg.Revision,
				Status:          tenant.LoreStatusReady,
				Title:           pg.Title,
				OwnerEmail:      pg.OwnerEmail,
				Visibility:      pg.Visibility,
				Discoverability: pg.Discoverability,
				RepoKey:         pg.RepoKey,
				Summary:         pg.Summary,
				Markdown:        pg.Markdown,
				UpdatedAt:       pg.UpdatedAt,
			}
			view := buildADRDocView(synthDoc, synth)
			if view != nil {
				view.IsLegacyPage = true
				view.LegacySections = payload.Sections
			}
			collab, _ := s.collabForLorePage(r, p, true, true, pg)
			org, _ := s.accounts.Org(r.Context(), p.OrgID)
			baseURL := strings.TrimRight(s.base(r), "/")
			shareURL := baseURL + adrBasePath + "?repo=" + url.QueryEscape(pg.RepoKey) + "&page=" + url.QueryEscape(pg.Slug)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", accountPageCSP())
			compressHTML(w)
			_ = adrDocTmpl.Execute(w, map[string]any{
				"SEOHead":             buildPluginDocSEO(w, pg.Visibility, pg.Title, "ADR", nonEmptyStr(pg.RepoKey, "Architecture Decision Record on 23step."), shareURL),
				"Org":                 org,
				"PlanName":            s.effectivePlan(org).Name,
				"Subbar":              subbar,
				"Collab":              collab,
				"ShowSubbar":          true,
				"InSameOrg":           true,
				"SyncDoc":             synthDoc,
				"ADR":                 view,
				"ShareURL":            shareURL,
				"PatchHref":           "",
				"DeleteHref":          "",
				"DownloadHref":        "",
				"GenerateHref":        "",
				"SessionHref":         tenant.SessionHrefForID(pg.LastSessionID),
				"CanManage":           false,
				"DefaultDepth":        adrSub.EffectiveAnalysisDepth(),
				"DefaultDepthCredits": tenant.PluginCreditCostForDepth(tenant.PluginLore, adrSub.EffectiveAnalysisDepth()),
				"AltDepth":            tenant.AnalysisDepthDeep,
				"AltDepthCredits":     tenant.PluginCreditCostForDepth(tenant.PluginLore, tenant.AnalysisDepthDeep),
				"Notice":              "Viewing an archived legacy Lore page. New records are drafted on demand as Architecture Decision Records.",
				"Header":              s.pageHeader(r, "plugins"),
			})
			return
		}
	}

	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	switch view {
	case "all", "mine", "squad", "team", "org":
	default:
		view = "all"
	}
	query := strings.TrimSpace(q.Get("q"))
	visibility := normalizeStepVisibilityFilter(q.Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(q.Get("discoverability"))
	author := strings.TrimSpace(q.Get("author"))
	isJSON := wantsJSON(r)
	wantCandidates := query == "" && visibility == "" && discoverability == "" && author == ""

	var allSyncDocs []tenant.LoreSync
	var effMe bool
	var blockedReason string
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, "", wantCandidates, !isJSON, func() error {
		var lerr error
		runConcurrent(
			func() {
				allSyncDocs, lerr = s.accounts.ListLoreSyncs(r.Context(), p, tenant.LoreFilter{
					View:            view,
					Query:           query,
					Visibility:      visibility,
					Discoverability: discoverability,
					Author:          author,
					Limit:           100,
					SummaryOnly:     false,
				})
			},
			func() {
				effMe, blockedReason = s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginLore, p.Email, now)
			},
		)
		return lerr
	})
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	var repoKeys []string
	seenRepo := map[string]bool{}
	syncedSet := make(map[string]bool, len(allSyncDocs))
	for _, d := range allSyncDocs {
		syncedSet[d.SessionID] = true
		if d.RepoKey != "" && !seenRepo[d.RepoKey] {
			seenRepo[d.RepoKey] = true
			repoKeys = append(repoKeys, d.RepoKey)
		}
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	canManageOrg := subbar.CanManageOrg
	baseURL := strings.TrimRight(s.base(r), "/")

	items := make([]adrFeedItem, 0, len(allSyncDocs))
	filteredRaw := make([]tenant.LoreSync, 0, len(allSyncDocs))
	for _, d := range allSyncDocs {
		if repoFilter != "" && !strings.EqualFold(d.RepoKey, repoFilter) {
			continue
		}
		filteredRaw = append(filteredRaw, d)
		shPath := loreSharePath(d)
		it := adrFeedItem{
			LoreSync:       d,
			Href:           adrBasePath + "/" + url.PathEscape(d.SessionID),
			ShareHref:      shPath,
			ShareURL:       baseURL + shPath,
			DownloadHref:   adrBasePath + "/" + url.PathEscape(d.SessionID) + "/download",
			SessionHref:    tenant.SessionHrefForID(d.SessionID),
			RepoDisplay:    nonEmptyStr(formatRepoBranch(d.GitRepo, d.GitBranch), d.RepoKey),
			UpdatedDisplay: formatShortDate(d.UpdatedAt),
			CanManage:      callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
			ADRStatus:      lore.ADRStatusProposed,
			ADRStatusClass: adrStatusBadgeClass(lore.ADRStatusProposed),
		}
		if d.Status == tenant.LoreStatusReady && d.SyncJSON != "" && d.SyncJSON != "{}" {
			var sl lore.StructuredLoreSync
			if uerr := json.Unmarshal([]byte(d.SyncJSON), &sl); uerr == nil {
				if rec := lore.ExtractEffectiveADR(sl, d.Title, d.RepoKey, d.GitBranch, d.OwnerEmail, d.UpdatedAt); rec != nil {
					it.ADRStatus = lore.NormalizeADRStatus(rec.Status, lore.ADRStatusProposed)
					it.ADRStatusClass = adrStatusBadgeClass(it.ADRStatus)
					it.Filename = rec.Filename
					it.OptionCount = len(rec.Options)
					it.HasDiagram = len(rec.Diagram.Nodes) > 0 || strings.TrimSpace(rec.Diagram.Mermaid) != ""
					it.QuestionCount = len(rec.OpenQuestions)
					it.NoMajor = rec.NoMajorDecision
					if strings.TrimSpace(it.Summary) == "" && rec.TLDR != "" {
						it.Summary = rec.TLDR
					}
				}
			}
		}
		items = append(items, it)
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, syncedSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription": adrSub,
			"view":         view,
			"repo":         repoFilter,
			"repos":        repoKeys,
			"records":      filteredRaw,
			"syncs":        filteredRaw,
			"candidates":   candidates,
		})
		return
	}

	defaultDepth := adrSub.EffectiveAnalysisDepth()
	stdCredits := tenant.PluginCreditCost(tenant.PluginLore)
	deepCredits := tenant.PluginCreditCostForDepth(tenant.PluginLore, tenant.AnalysisDepthDeep)
	defaultCredits := stdCredits
	if defaultDepth == tenant.AnalysisDepthDeep {
		defaultCredits = deepCredits
	}
	filter := adrFilterState{
		View:            view,
		Repo:            repoFilter,
		Query:           query,
		Visibility:      visibility,
		Discoverability: discoverability,
		Author:          author,
	}

	org := extras.org
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := adrHomeTmpl.Execute(w, map[string]any{
		"Org":             org,
		"PlanName":        s.effectivePlan(org).Name,
		"Subbar":          subbar,
		"Filter":          filter,
		"View":            view,
		"ActiveRepo":      repoFilter,
		"RepoKeys":        repoKeys,
		"Items":           items,
		"TotalCount":      len(allSyncDocs),
		"Candidates":      candidates,
		"EffectiveForMe":  effMe,
		"BlockedReason":   blockedReason,
		"DefaultDepth":    defaultDepth,
		"DefaultCredits":  defaultCredits,
		"StandardCredits": stdCredits,
		"DeepCredits":     deepCredits,
		"Notice":          marketplaceNoticeText(q.Get("sub")),
		"Header":          s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("adr home page: %v", err)
	}
}

func (s *Server) loreSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, adrBasePath+"/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "lore_settings")
	adrSub, hasSub := subMap[tenant.PluginLore]
	if !hasSub || !adrSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "enable ADR in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginLore, adrSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginLore, p.Email, now)
	effDepth := adrSub.EffectiveAnalysisDepth()

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     adrSub,
			"org_enabled":      adrSub.Enabled,
			"trigger_mode":     tenant.TriggerModeOnDemand,
			"on_demand_only":   true,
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := adrSettingsTmpl.Execute(w, map[string]any{
		"Org":                org,
		"PlanName":           s.effectivePlan(org).Name,
		"Subbar":             subbar,
		"Sub":                adrSub,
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
		log.Printf("adr settings page: %v", err)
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
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeRead) {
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
					writeErr(w, http.StatusPaymentRequired, "enable ADR in Session Marketplace")
				}
				return tenant.LoreSync{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This ADR is not shared with you")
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
				s.writeGate(w, r, http.StatusForbidden, "This ADR is not shared with you")
			}
			return tenant.LoreSync{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.LoreSync{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this ADR")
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
			writeErr(w, http.StatusPaymentRequired, "enable ADR in Session Marketplace")
		}
		return tenant.LoreSync{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.LoreSyncExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This ADR is not shared with you")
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
	if doc.ShareID != "" {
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
			"record":          doc,
			"sync":            doc,
			"structured":      sl,
			"adr":             lore.ExtractEffectiveADR(sl, doc.Title, nonEmptyStr(sl.RepoKey, doc.RepoKey), doc.GitBranch, doc.OwnerEmail, doc.UpdatedAt),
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

	view := buildADRDocView(doc, sl)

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
	escID := url.PathEscape(doc.SessionID)
	patchHref := adrBasePath + "/" + escID
	if isShort && doc.ShareID != "" {
		patchHref = "/l/" + url.PathEscape(doc.ShareID)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := adrDocTmpl.Execute(w, map[string]any{
		"SEOHead":             buildPluginDocSEO(w, doc.Visibility, doc.Title, "ADR", nonEmptyStr(doc.Summary, nonEmptyStr(doc.RepoKey, "Architecture Decision Record generated on 23step.")), shareURL),
		"Org":                 org,
		"PlanName":            planName,
		"Subbar":              subbar,
		"Collab":              collab,
		"ShowSubbar":          inSameOrg && sameOrgSub,
		"InSameOrg":           inSameOrg,
		"SyncDoc":             doc,
		"ADR":                 view,
		"DocIsDeep":           s.isDeepVertexModel(doc.VertexModel),
		"DefaultDepth":        defaultDepth,
		"DefaultDepthCredits": tenant.PluginCreditCostForDepth(tenant.PluginLore, defaultDepth),
		"AltDepth":            altDepth,
		"AltDepthCredits":     tenant.PluginCreditCostForDepth(tenant.PluginLore, altDepth),
		"ShareURL":            shareURL,
		"PatchHref":           patchHref,
		"DeleteHref":          adrBasePath + "/" + escID,
		"DownloadHref":        adrBasePath + "/" + escID + "/download",
		"SessionHref":         tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":        adrBasePath + "/" + escID + "/generate",
		"CanManage":           canManage,
		"Notice":              marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":              s.pageHeader(r, headerSection),
	}); err != nil {
		log.Printf("adr doc page: %v", err)
	}
}

func (s *Server) loreDownloadMarkdown(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveLoreSyncForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	var sl lore.StructuredLoreSync
	_ = json.Unmarshal([]byte(doc.SyncJSON), &sl)
	rec := lore.ExtractEffectiveADR(sl, doc.Title, nonEmptyStr(sl.RepoKey, doc.RepoKey), doc.GitBranch, doc.OwnerEmail, doc.UpdatedAt)
	filename := "adr-" + lore.NormalizeSlug(nonEmptyStr(doc.Title, doc.SessionID)) + ".md"
	md := doc.Markdown
	if rec != nil {
		if base := path.Base(strings.TrimSpace(rec.Filename)); base != "" && base != "." && base != "/" {
			filename = base
		}
		if strings.TrimSpace(md) == "" {
			md = lore.CompileADRMarkdown(nonEmptyStr(sl.RepoKey, doc.RepoKey), rec, sl.Evidence, sl.Runs)
		}
	}
	safeName := strings.NewReplacer(`"`, "", "\r", "", "\n", "", "/", "-", `\`, "-").Replace(filename)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, md)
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
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) {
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
		ADRStatus       string `json:"adr_status"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Visibility = strings.ToLower(strings.TrimSpace(body.Visibility))
	body.Discoverability = strings.ToLower(strings.TrimSpace(body.Discoverability))
	body.ADRStatus = strings.TrimSpace(body.ADRStatus)
	if body.Visibility == "" && body.Discoverability == "" && body.ADRStatus == "" {
		writeErr(w, http.StatusBadRequest, "visibility, discoverability, or adr_status is required")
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
	if body.ADRStatus != "" && !lore.ValidADRStatus(body.ADRStatus) {
		writeErr(w, http.StatusBadRequest, "adr_status must be Proposed, Accepted, Needs Verification, Superseded, or Deprecated")
		return
	}

	var updated tenant.LoreSync
	var err error
	if body.Visibility != "" || body.Discoverability != "" {
		updated, err = s.accounts.SetLoreSyncAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
		if err != nil {
			writeLoreMutationErr(w, s, err)
			return
		}
	} else {
		updated, err = s.accounts.GetLoreSync(r.Context(), p, id)
		if err != nil {
			writeLoreMutationErr(w, s, err)
			return
		}
	}

	var currentADRStatus string
	if body.ADRStatus != "" {
		normStatus := lore.NormalizeADRStatus(body.ADRStatus, lore.ADRStatusProposed)
		var sl lore.StructuredLoreSync
		_ = json.Unmarshal([]byte(updated.SyncJSON), &sl)
		rec := lore.ExtractEffectiveADR(sl, updated.Title, nonEmptyStr(sl.RepoKey, updated.RepoKey), updated.GitBranch, updated.OwnerEmail, updated.UpdatedAt)
		if rec == nil {
			rec = &lore.ADRRecord{
				Slug:     lore.NormalizeSlug(updated.Title),
				Title:    updated.Title,
				Date:     time.Now().UTC().Format("2006-01-02"),
				TLDR:     updated.Summary,
				Decision: updated.Summary,
			}
		}
		rec.Status = normStatus
		sl.ADR = rec
		newJSON, _ := json.Marshal(sl)
		newMD := lore.CompileADRMarkdown(nonEmptyStr(sl.RepoKey, updated.RepoKey), rec, sl.Evidence, sl.Runs)
		updated, err = s.accounts.UpdateLoreSyncPayload(r.Context(), p, updated.SessionID, rec.Title, updated.Summary, string(newJSON), newMD)
		if err != nil {
			writeLoreMutationErr(w, s, err)
			return
		}
		currentADRStatus = normStatus
	}

	s.notifyLive(p.OrgID, "lore_updated", updated.SessionID)
	shPath := loreSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	adrURL := baseURL + adrBasePath + "/" + url.PathEscape(updated.SessionID)
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"adr_url":         adrURL,
		"lore_url":        adrURL,
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
		"adr_status":      currentADRStatus,
		"markdown":        updated.Markdown,
	})
}

func (s *Server) deleteLoreDoc(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if err := s.accounts.DeleteLoreSync(r.Context(), p, id); err != nil {
		writeLoreMutationErr(w, s, err)
		return
	}
	s.notifyLive(p.OrgID, "lore_deleted", id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "redirect": adrBasePath})
}

func writeLoreMutationErr(w http.ResponseWriter, s *Server, err error) {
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
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) {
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
		writeErr(w, http.StatusPaymentRequired, "ADR must be enabled in Session Marketplace")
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

	targetHref := adrBasePath + "/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.LoreStatusQueued,
			"url":        targetHref,
			"message":    "ADR draft queued — this page will update when ready.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) loreGenerateNow(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite)) {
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
		writeErr(w, http.StatusPaymentRequired, "ADR must be enabled in Session Marketplace")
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

	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if doc, gerr := s.accounts.GetLoreSync(r.Context(), p, sessionID); gerr == nil && (doc.Status == tenant.LoreStatusReady || doc.Status == tenant.LoreStatusFailed) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	target := adrBasePath + "/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetLoreSync(r.Context(), p, sessionID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": target, "record": doc, "sync": doc})
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

var adrClientScript = `<script>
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

  document.querySelectorAll(".js-copy-adr-link").forEach(function (btn) {
    btn.addEventListener("click", function () {
      copyClip(btn.getAttribute("data-share-url") || window.location.href, btn, "Copied Link!");
    });
  });

  document.querySelectorAll("[data-adr-copy-text]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      copyClip(btn.getAttribute("data-adr-copy-text") || "", btn, "Copied!");
    });
  });

  var copyMdBtn = document.getElementById("adr-copy-md");
  if (copyMdBtn) {
    copyMdBtn.addEventListener("click", function () {
      var el = document.getElementById("adr-raw-markdown");
      copyClip(el ? el.value : "", copyMdBtn, "Copied Markdown!");
    });
  }
  var copyHandoffBtn = document.getElementById("adr-copy-handoff");
  if (copyHandoffBtn) {
    copyHandoffBtn.addEventListener("click", function () {
      var el = document.getElementById("adr-agent-handoff");
      copyClip(el ? el.value : "", copyHandoffBtn, "Copied Handoff!");
    });
  }
  var copyMermaidBtn = document.getElementById("adr-copy-mermaid");
  if (copyMermaidBtn) {
    copyMermaidBtn.addEventListener("click", function () {
      var el = document.getElementById("adr-mermaid-src");
      copyClip(el ? el.textContent : "", copyMermaidBtn, "Copied Mermaid!");
    });
  }

  // On-demand session picker search + depth toggle on ADR home page
  var candFilter = document.querySelector("[data-adr-cand-search]");
  if (candFilter) {
    var rows = Array.from(document.querySelectorAll("[data-adr-cand-row]"));
    var emptyMsg = document.querySelector("[data-adr-cand-empty]");
    candFilter.addEventListener("input", function () {
      var q = (candFilter.value || "").trim().toLowerCase();
      var shown = 0;
      rows.forEach(function (row) {
        var hay = (row.getAttribute("data-search") || "").toLowerCase();
        var match = !q || hay.indexOf(q) >= 0;
        row.hidden = !match;
        if (match) shown++;
      });
      if (emptyMsg) emptyMsg.hidden = shown > 0;
    });
  }

  var depthRadios = document.querySelectorAll("input[name='adr_picker_depth']");
  if (depthRadios.length) {
    var pickerRoot = document.querySelector("[data-adr-picker]");
    var stdCr = pickerRoot ? pickerRoot.getAttribute("data-std-credits") || "1" : "1";
    var deepCr = pickerRoot ? pickerRoot.getAttribute("data-deep-credits") || "2" : "2";
    depthRadios.forEach(function (rad) {
      rad.addEventListener("change", function () {
        if (!rad.checked) return;
        var isDeep = rad.value === "deep";
        document.querySelectorAll("[data-adr-cand-depth]").forEach(function (inp) { inp.value = rad.value; });
        document.querySelectorAll("[data-adr-cand-btn]").forEach(function (b) {
          b.textContent = isDeep ? ("✦ Deep ADR (" + deepCr + " cr)") : ("✦ Draft ADR (" + stdCr + " cr)");
        });
      });
    });
  }

  // Live access & ADR lifecycle status PATCH controls
  var accessBox = document.querySelector("[data-adr-access]");
  if (accessBox) {
    var patchURL = accessBox.getAttribute("data-adr-patch-url");
    var visSel = accessBox.querySelector(".js-adr-vis");
    var discSel = accessBox.querySelector(".js-adr-disc");
    var statusSel = document.querySelector(".js-adr-status");
    var note = accessBox.querySelector("[data-adr-access-note]");
    function savePatch(payload) {
      if (!patchURL) return;
      if (note) { note.hidden = false; note.textContent = "Saving…"; }
      fetch(patchURL, {
        method: "PATCH",
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify(payload)
      }).then(function (res) {
        return res.json().then(function (data) { return { ok: res.ok, data: data }; });
      }).then(function (r) {
        if (!r.ok) {
          if (note) note.textContent = (r.data && r.data.error) || "Save failed";
          return;
        }
        if (r.data.visibility && visSel) visSel.value = r.data.visibility;
        if (r.data.discoverability && discSel) discSel.value = r.data.discoverability;
        if (r.data.markdown) {
          var rawMd = document.getElementById("adr-raw-markdown");
          if (rawMd) rawMd.value = r.data.markdown;
        }
        if (r.data.adr_status) {
          var pill = document.getElementById("adr-status-pill");
          if (pill) {
            pill.textContent = r.data.adr_status;
            pill.className = "adr-status-pill is-" + r.data.adr_status.toLowerCase().replace(/[^a-z]+/g, "-").replace("needs-verification", "verify");
          }
          var metaSt = document.getElementById("adr-meta-status");
          if (metaSt) metaSt.textContent = r.data.adr_status;
        }
        if (note) {
          note.textContent = "Saved";
          setTimeout(function () { note.hidden = true; }, 1600);
        }
      }).catch(function () {
        if (note) note.textContent = "Save failed";
      });
    }
    if (visSel) visSel.addEventListener("change", function () { savePatch({ visibility: visSel.value }); });
    if (discSel) discSel.addEventListener("change", function () { savePatch({ discoverability: discSel.value }); });
    if (statusSel) statusSel.addEventListener("change", function () { savePatch({ adr_status: statusSel.value }); });
  }

  // Delete ADR button
  document.querySelectorAll("[data-adr-delete-url]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var u = btn.getAttribute("data-adr-delete-url");
      if (!u || !window.confirm("Delete this Architecture Decision Record? You can regenerate it from the source session anytime.")) return;
      btn.disabled = true;
      fetch(u, { method: "DELETE", headers: { "Accept": "application/json" } })
        .then(function (res) {
          if (res.ok) window.location.href = "` + adrBasePath + `";
          else btn.disabled = false;
        })
        .catch(function () { btn.disabled = false; });
    });
  });

  // Citation pill jump + highlight
  document.querySelectorAll("[data-adr-cite-jump]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var id = btn.getAttribute("data-adr-cite-jump");
      var target = document.getElementById("ev-" + id);
      if (!target) return;
      var det = target.closest("details");
      if (det) det.open = true;
      target.scrollIntoView({ behavior: "smooth", block: "center" });
      target.classList.add("is-flash");
      setTimeout(function () { target.classList.remove("is-flash"); }, 1400);
    });
  });

  // Visual proof side-by-side vs split slider + lightbox
  var cmpBtns = document.querySelectorAll("[data-adr-cmp-mode]");
  var dualEl = document.getElementById("adr-visual-dual");
  var splitEl = document.getElementById("adr-visual-split");
  cmpBtns.forEach(function (b) {
    b.addEventListener("click", function () {
      var mode = b.getAttribute("data-adr-cmp-mode");
      cmpBtns.forEach(function (x) { x.classList.toggle("is-on", x === b); });
      if (dualEl) dualEl.hidden = mode === "split";
      if (splitEl) splitEl.hidden = mode !== "split";
    });
  });
  var rng = document.getElementById("adr-split-range");
  if (rng && splitEl) {
    rng.addEventListener("input", function () { splitEl.style.setProperty("--split", rng.value + "%"); });
  }
  var lb = document.getElementById("adr-lightbox");
  var lbImg = document.getElementById("lore-lb-img");
  var lbTitle = document.getElementById("adr-lb-title");
  var lbClose = document.getElementById("adr-lb-close");
  document.querySelectorAll("[data-adr-zoom-src]").forEach(function (img) {
    img.addEventListener("click", function () {
      if (!lb || !lbImg) return;
      lbImg.src = img.getAttribute("data-adr-zoom-src") || img.src;
      if (lbTitle) lbTitle.textContent = img.getAttribute("data-adr-zoom-label") || "Visual Reference";
      if (lb.showModal) lb.showModal();
    });
  });
  if (lbClose && lb) lbClose.addEventListener("click", function () { lb.close(); });
  if (lb) lb.addEventListener("click", function (ev) { if (ev.target === lb) lb.close(); });

  // Poll while queued/processing
  var mainEl = document.querySelector("main[data-adr-poll-status]");
  var pollStatus = mainEl ? mainEl.getAttribute("data-adr-poll-status") : "";
  if (pollStatus === "queued" || pollStatus === "processing") {
    var timer = setInterval(function () {
      fetch(window.location.pathname, { headers: { "Accept": "application/json" } })
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (d) {
          var st = d && (d.record ? d.record.status : (d.sync ? d.sync.status : ""));
          if (st === "ready" || st === "failed") {
            clearInterval(timer);
            window.location.reload();
          }
        }).catch(function () {});
    }, 2000);
  }
})();
</script>`

var adrHomeTmpl = template.Must(template.New("adr_home").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>ADR · Architecture Decision Records</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card lore-hero">
  <div class="lore-hero-top">
    <div>
      <div class="lore-title-row">
        <span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span>
        <h1>ADR · Architecture Decision Records</h1>
        <span class="chip chip-upd">On-demand · {{.StandardCredits}} cr</span>
        {{if gt .TotalCount 0}}<span class="chip">{{.TotalCount}} record{{if ne .TotalCount 1}}s{{end}}</span>{{end}}
      </div>
      <p class="muted" style="margin:4px 0 0;font-size:0.86rem">
        Draft concise, human-useful Architecture Decision Records on demand—capturing context, illustrative diagrams, rejected options, and honest trade-offs ready for <code>docs/adr/</code>.
      </p>
    </div>

    <div class="row lore-hero-actions">
      <div class="seg" role="group" aria-label="ADR scope">
        <a class="seg-btn{{if eq .View "all"}} is-on{{end}}" href="{{.Filter.WithView "all"}}">All</a>
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </div>
  </div>

  {{if .RepoKeys}}
  <div class="lore-repo-strip">
    <span class="muted" style="font-size:0.75rem;font-weight:600">Repository:</span>
    <a class="chip{{if eq .ActiveRepo ""}} is-selected-repo{{end}}" href="{{.Filter.WithRepo ""}}">All repos</a>
    {{range .RepoKeys}}
      <a class="chip{{if eq . $.ActiveRepo}} is-selected-repo{{end}}" href="{{$.Filter.WithRepo .}}">{{.}}</a>
    {{end}}
  </div>
  {{end}}
</section>

{{if .Candidates}}
<section class="card mp-candidates-card stack-sm" data-adr-picker data-std-credits="{{.StandardCredits}}" data-deep-credits="{{.DeepCredits}}">
  <div class="adr-picker-head">
    <div>
      <strong>Draft an ADR on demand</strong>
      <span class="muted" style="display:block;font-size:0.8rem">Pick a session where a real design choice happened. Never auto-runs or overwrites existing records.</span>
    </div>
    <div class="adr-picker-controls">
      <input type="search" class="lore-search-input adr-picker-search" data-adr-cand-search placeholder="Filter completed sessions…" autocomplete="off" aria-label="Filter completed sessions">
      <div class="seg" role="radiogroup" aria-label="ADR depth">
        <label class="seg-btn"><input type="radio" name="adr_picker_depth" value="standard"{{if ne .DefaultDepth "deep"}} checked{{end}} style="margin-right:4px">Standard ({{.StandardCredits}} cr)</label>
        <label class="seg-btn"><input type="radio" name="adr_picker_depth" value="deep"{{if eq .DefaultDepth "deep"}} checked{{end}} style="margin-right:4px">Deep ({{.DeepCredits}} cr)</label>
      </div>
    </div>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row" data-adr-cand-row data-search="{{.Title}} {{.RepoLabel}} {{.SessionID}}">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.UpdatedAt}}</span>
      </div>
      {{if $.EffectiveForMe}}
      <form method="POST" action="`+adrBasePath+`/{{.SessionID}}/generate">
        <input type="hidden" name="analysis_depth" value="{{$.DefaultDepth}}" data-adr-cand-depth>
        <button class="btn btn-xs" type="submit" data-adr-cand-btn title="ADR — Draft a concise Architecture Decision Record (context, diagram, rejected options, consequences) from this session" data-plugin-tip="ADR — Draft a concise Architecture Decision Record (context, diagram, rejected options, consequences) from this session">✦ {{if eq $.DefaultDepth "deep"}}Deep{{else}}Draft{{end}} ADR ({{$.DefaultCredits}} cr)</button>
      </form>
      {{else}}
      <span class="muted" style="font-size:0.75rem">{{$.BlockedReason}}</span>
      {{end}}
    </div>
    {{end}}
  </div>
  <p class="muted" data-adr-cand-empty hidden style="margin:4px 0 0;font-size:0.82rem">No completed sessions match that filter.</p>
</section>
{{end}}

<form method="GET" action="`+adrBasePath+`" class="adr-search-bar">
  {{if ne .View "all"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
  {{if .ActiveRepo}}<input type="hidden" name="repo" value="{{.ActiveRepo}}">{{end}}
  <input type="search" name="q" value="{{.Filter.Query}}" class="lore-search-input" placeholder="Search saved ADRs by title, decision, repo, or keyword…" aria-label="Search ADRs">
  <button type="submit" class="ghost btn btn-sm">Search</button>
  {{if .Filter.Query}}<a class="ghost btn btn-sm" href="{{.Filter.WithRepo .ActiveRepo}}">Clear</a>{{end}}
</form>

{{if not .Items}}
<section class="card empty">
  <h2>No Architecture Decision Records yet</h2>
  <p class="muted">ADR is strictly on-demand so it never spams docs on small changes. Pick a session above—or click <strong>✦ Draft ADR</strong> on any session—to generate a repo-ready record.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}
            <span class="adr-status-pill {{.ADRStatusClass}}">{{.ADRStatus}}</span>
          {{else if eq .Status "failed"}}
            <span class="lastlook-verdict-pill is-blocked">Draft failed</span>
          {{else}}
            <span class="lastlook-verdict-pill is-pending">⟳ Drafting…</span>
          {{end}}
          {{if .NoMajor}}<span class="chip">Localized</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <span class="chip chip-vis chip-vis-{{.Visibility}}">{{.Visibility}}</span>
          <span class="chip chip-disc">{{.Discoverability}}</span>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if eq .Status "ready"}}
        <a class="ghost btn btn-xs" href="{{.DownloadHref}}" title="Download MADR Markdown file for docs/adr/">↓ .md</a>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-adr-link" data-share-url="{{.ShareURL}}" title="Copy shareable ADR link">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="Open Architecture Decision Record">Open ADR →</a>
        <a class="ghost btn btn-xs" href="{{.SessionHref}}" title="Open source 23step session replay">Session</a>
      </div>
    </div>
    {{if .Summary}}<p class="mp-lastlook-tldr">{{.Summary}}</p>{{end}}
    <p class="muted mp-lastlook-meta">
      {{.OwnerEmail}} · {{.UpdatedDisplay}}
      {{if eq .Status "ready"}}
        {{if gt .OptionCount 0}} · {{.OptionCount}} option{{if ne .OptionCount 1}}s{{end}}{{end}}
        {{if .HasDiagram}} · Diagram{{end}}
        {{if gt .QuestionCount 0}} · {{.QuestionCount}} open question{{if ne .QuestionCount 1}}s{{end}}{{end}}
        {{if .Filename}} · <code>{{.Filename}}</code>{{end}}
      {{end}}
    </p>
  </li>
  {{end}}
</ul>
{{end}}
</main>
`+marketplaceModalScript+adrClientScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var adrDocTmpl = template.Must(template.New("adr_doc").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.SyncDoc.Title}} · ADR</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-adr-poll-status="{{.SyncDoc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card lore-hero">
  <div class="lore-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">
        {{if .InSameOrg}}<a href="`+adrBasePath+`">← All ADRs</a> · {{else}}<span>⚖ 23step ADR · </span>{{end}}
        <span>{{if .ADR}}{{.ADR.RepoKey}}{{else}}{{.SyncDoc.RepoKey}}{{end}}</span>
        {{if .SyncDoc.GitBranch}} · <code>{{.SyncDoc.GitBranch}}</code>{{end}}
        {{if gt .SyncDoc.SessionRevision 0}} · r{{.SyncDoc.SessionRevision}}{{end}}
      </p>
      <div class="lore-title-row">
        <span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span>
        <h1>{{if and .ADR .ADR.Record}}{{.ADR.Record.Title}}{{else}}{{.SyncDoc.Title}}{{end}}</h1>
        {{if and .ADR .ADR.Record}}
          <span id="adr-status-pill" class="adr-status-pill {{.ADR.StatusClass}}">{{.ADR.Record.Status}}</span>
        {{end}}
        {{if .DocIsDeep}}<span class="badge" title="Generated with Deep analysis mode">✦ Deep</span>{{end}}
      </div>
      {{if and .SyncDoc.Summary (or (not .ADR) (not .ADR.Record) (ne .SyncDoc.Summary .ADR.Record.TLDR))}}
      <p class="muted" style="margin:4px 0 0;font-size:0.86rem">{{.SyncDoc.Summary}}</p>
      {{end}}
    </div>

    <div class="row lore-hero-actions">
      {{if and .CanManage .PatchHref}}
      <div class="session-access-controls" data-adr-access="{{.SyncDoc.SessionID}}" data-adr-patch-url="{{.PatchHref}}">
        {{if and .ADR .ADR.Record}}
        <label class="ctrl-pill ctrl-pill-sm" title="ADR lifecycle status">
          <span class="ctrl-label">Status</span>
          <select class="js-adr-status" aria-label="ADR status">
            <option value="Proposed"{{if eq .ADR.Record.Status "Proposed"}} selected{{end}}>Proposed</option>
            <option value="Accepted"{{if eq .ADR.Record.Status "Accepted"}} selected{{end}}>Accepted</option>
            <option value="Needs Verification"{{if eq .ADR.Record.Status "Needs Verification"}} selected{{end}}>Needs Verification</option>
            <option value="Superseded"{{if eq .ADR.Record.Status "Superseded"}} selected{{end}}>Superseded</option>
            <option value="Deprecated"{{if eq .ADR.Record.Status "Deprecated"}} selected{{end}}>Deprecated</option>
          </select>
        </label>
        {{end}}
        <label class="ctrl-pill ctrl-pill-sm" title="ADR link access (Visibility)">
          <span class="ctrl-label">Visibility</span>
          <select class="js-adr-vis" aria-label="ADR visibility">
            <option value="private"{{if eq .SyncDoc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .SyncDoc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .SyncDoc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .SyncDoc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .SyncDoc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm" title="ADR feed discoverability">
          <span class="ctrl-label">Listed in</span>
          <select class="js-adr-disc" aria-label="ADR discoverability">
            <option value="hidden"{{if eq .SyncDoc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .SyncDoc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .SyncDoc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .SyncDoc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-adr-access-note hidden></span>
      </div>
      {{end}}

      {{if .ADR}}
      <button type="button" id="adr-copy-md" class="btn btn-sm" title="Copy repo-ready MADR Markdown">Copy Markdown</button>
      {{if .DownloadHref}}
      <a class="ghost btn btn-sm" href="{{.DownloadHref}}" title="Download {{.ADR.DownloadName}}">↓ Download .md</a>
      {{end}}
      <button type="button" id="adr-copy-handoff" class="ghost btn btn-sm" title="Copy concise continuation brief (decision, invariants, rejected alternatives, open questions) for a teammate or agent">Copy Handoff</button>
      {{end}}
      <button type="button" class="ghost btn btn-sm js-copy-adr-link" data-share-url="{{.ShareURL}}" title="Copy shareable link">Copy Link</button>
      {{if and .InSameOrg .GenerateHref}}
      <form method="POST" action="{{.GenerateHref}}" style="display:inline">
        <button type="submit" class="ghost btn btn-sm" title="Regenerate ADR from latest session data ({{.DefaultDepthCredits}} cr)">↻ Regenerate ({{.DefaultDepthCredits}} cr)</button>
      </form>
      <form method="POST" action="{{.GenerateHref}}" style="display:inline">
        <input type="hidden" name="analysis_depth" value="{{.AltDepth}}">
        {{if eq .AltDepth "deep"}}
        <button type="submit" class="ghost btn btn-sm" title="Deep ADR — deeper trade-off reasoning and sharper architecture diagram ({{.AltDepthCredits}} cr)">✦ Deep ({{.AltDepthCredits}} cr)</button>
        {{else}}
        <button type="submit" class="ghost btn btn-sm" title="Standard ADR — concise fast synthesis ({{.AltDepthCredits}} cr)">Standard ({{.AltDepthCredits}} cr)</button>
        {{end}}
      </form>
      {{end}}
      {{if and .CanManage .DeleteHref}}
      <button type="button" class="ghost btn btn-sm" data-adr-delete-url="{{.DeleteHref}}" title="Delete this ADR">Delete</button>
      {{end}}
      {{if and .InSameOrg .SessionHref}}
      <a class="ghost btn btn-sm" href="{{.SessionHref}}" title="Open source 23step session replay">Source Session →</a>
      {{end}}
    </div>
  </div>
</section>

{{if ne .SyncDoc.Status "ready"}}
<section class="card empty">
  {{if eq .SyncDoc.Status "failed"}}
    <h2>ADR generation failed</h2>
    <p class="muted">{{.SyncDoc.ErrorMessage}}</p>
    <p class="muted" style="font-size:0.82rem">No AI credits were charged for this failed attempt.</p>
  {{else}}
    <h2>Drafting Architecture Decision Record…</h2>
    <p class="muted">Extracting context, rejected alternatives, trade-offs, invariants, and an illustrative architecture diagram. This page refreshes automatically.</p>
  {{end}}
</section>
{{else if not .ADR}}
<section class="card empty">
  <h2>No ADR content recorded</h2>
  <p class="muted">Click <strong>↻ Regenerate</strong> above to draft a fresh Architecture Decision Record from this session.</p>
</section>
{{else}}
<div class="lore-workspace-grid">
  <aside class="card lore-sidebar" aria-label="ADR outline and metadata">
    <div class="adr-meta-card">
      <div class="lore-tree-kicker">Record Metadata</div>
      <dl class="adr-meta-dl">
        <div><dt>Status</dt><dd id="adr-meta-status">{{.ADR.Record.Status}}</dd></div>
        {{if .ADR.Record.Date}}<div><dt>Date</dt><dd>{{.ADR.Record.Date}}</dd></div>{{end}}
        {{if .ADR.Record.ReadTime}}<div><dt>Read</dt><dd>{{.ADR.Record.ReadTime}}</dd></div>{{end}}
        {{if .ADR.Record.Branch}}<div><dt>Branch</dt><dd><code>{{.ADR.Record.Branch}}</code></dd></div>{{end}}
        {{if .ADR.Record.Deciders}}<div><dt>Deciders</dt><dd>{{range $i, $d := .ADR.Record.Deciders}}{{if $i}}, {{end}}{{$d}}{{end}}</dd></div>{{end}}
      </dl>
      {{if .ADR.Record.Filename}}
      <button type="button" class="adr-filename-pill" data-adr-copy-text="{{.ADR.Record.Filename}}" title="Click to copy suggested repository path">
        <code>{{.ADR.Record.Filename}}</code>
      </button>
      {{end}}
    </div>

    <div class="lore-sidebar-toc">
      <div class="lore-tree-kicker">On This Record</div>
      <nav class="lore-toc-nav" aria-label="ADR sections">
        {{if .ADR.Record.Context}}<a href="#sec-adr-context">Context</a>{{end}}
        {{if .ADR.Record.Decision}}<a href="#sec-adr-decision">Decision</a>{{end}}
        {{if .ADR.DiagramSVG}}<a href="#sec-adr-diagram">Diagram</a>{{end}}
        {{if .ADR.Record.Options}}<a href="#sec-adr-options">Options ({{len .ADR.Record.Options}})</a>{{end}}
        {{if not .ADR.Record.Consequences.IsEmpty}}<a href="#sec-adr-consequences">Consequences</a>{{end}}
        {{if .ADR.Record.AffectedFiles}}<a href="#sec-adr-files">Key Files ({{len .ADR.Record.AffectedFiles}})</a>{{end}}
        {{if or .ADR.Record.ConfigAndInterfaces .ADR.Record.VerifyCommands}}<a href="#sec-adr-verify">Interfaces &amp; Verify</a>{{end}}
        {{if .ADR.Record.OpenQuestions}}<a href="#sec-adr-questions">Open Questions ({{len .ADR.Record.OpenQuestions}})</a>{{end}}
        {{if .ADR.VisualProof}}<a href="#sec-adr-visual">Visual Reference</a>{{end}}
        {{if .ADR.Evidence}}<a href="#sec-adr-evidence">Evidence ({{len .ADR.Evidence}})</a>{{end}}
      </nav>
    </div>
  </aside>

  <article class="card lore-article adr-article" id="lore-article-root">
    {{if .ADR.Record.NoMajorDecision}}
    <div class="adr-scope-banner" role="note">
      <strong>Localized change — no major architectural trade-off detected.</strong>
      <span>{{if .ADR.Record.ScopeNote}}{{.ADR.Record.ScopeNote}}{{else}}Kept intentionally short rather than fabricating rejected alternatives.{{end}}</span>
    </div>
    {{end}}

    {{if .ADR.Record.TLDR}}
    <div class="adr-tldr-box">
      <div class="adr-kicker">TL;DR</div>
      <p>{{.ADR.Record.TLDR}}</p>
    </div>
    {{end}}

    {{if or .ADR.Record.Context .ADR.Record.Drivers}}
    <section class="lore-sec" id="sec-adr-context">
      <div class="lore-sec-head"><h3>Context &amp; Problem Statement</h3></div>
      {{if .ADR.Record.Context}}<p class="lore-sec-body">{{.ADR.Record.Context}}</p>{{end}}
      {{if .ADR.Record.Drivers}}
      <div class="adr-subblock">
        <div class="adr-kicker">Decision Drivers</div>
        <ul class="lore-bullets">
          {{range .ADR.Record.Drivers}}<li>{{.}}</li>{{end}}
        </ul>
      </div>
      {{end}}
    </section>
    {{end}}

    {{if or .ADR.Record.Decision .ADR.Record.Invariants}}
    <section class="lore-sec" id="sec-adr-decision">
      <div class="lore-sec-head"><h3>Decision</h3></div>
      {{if .ADR.Record.Decision}}<p class="lore-sec-body">{{.ADR.Record.Decision}}</p>{{end}}
      {{if .ADR.Record.Invariants}}
      <div class="adr-invariants-box">
        <div class="adr-kicker">Invariants to Preserve</div>
        <ul class="lore-bullets">
          {{range .ADR.Record.Invariants}}<li>{{.}}</li>{{end}}
        </ul>
      </div>
      {{end}}
    </section>
    {{end}}

    {{if .ADR.DiagramSVG}}
    <section class="lore-sec" id="sec-adr-diagram">
      <div class="lore-sec-head">
        <h3>{{if .ADR.Record.Diagram.Title}}{{.ADR.Record.Diagram.Title}}{{else}}Architecture Diagram{{end}}</h3>
        {{if .ADR.DiagramMermaid}}
        <button type="button" id="adr-copy-mermaid" class="ghost btn btn-xs">Copy Mermaid</button>
        {{end}}
      </div>
      {{if .ADR.Record.Diagram.Caption}}<p class="muted" style="margin:0 0 10px;font-size:0.84rem">{{.ADR.Record.Diagram.Caption}}</p>{{end}}
      <div class="lastlook-diagram-wrap"><div class="lastlook-diagram-inner">{{.ADR.DiagramSVG}}</div></div>
      {{if .ADR.DiagramMermaid}}
      <details class="lore-mermaid-details">
        <summary>Mermaid source</summary>
        <pre><code id="adr-mermaid-src">{{.ADR.DiagramMermaid}}</code></pre>
      </details>
      {{end}}
    </section>
    {{end}}

    {{if .ADR.Record.Options}}
    <section class="lore-sec" id="sec-adr-options">
      <div class="lore-sec-head">
        <h3>Options Considered</h3>
        {{if gt .ADR.RejectedCount 0}}<span class="muted" style="font-size:0.78rem">{{.ADR.RejectedCount}} rejected alternative{{if ne .ADR.RejectedCount 1}}s{{end}}</span>{{end}}
      </div>
      <div class="adr-options-grid">
        {{range .ADR.Record.Options}}
        <div class="adr-option-card{{if .Chosen}} is-chosen{{else}} is-rejected{{end}}">
          <div class="adr-option-head">
            <strong class="adr-option-title">{{.Name}}</strong>
            {{if .Chosen}}
              <span class="adr-opt-tag is-chosen">✓ Chosen</span>
            {{else}}
              <span class="adr-opt-tag is-rejected">✕ Rejected</span>
            {{end}}
          </div>
          {{if .Summary}}<p class="lore-item-body">{{.Summary}}</p>{{end}}
          {{if .Pros}}
          <ul class="adr-pc-list is-pro">
            {{range .Pros}}<li><span>+</span> {{.}}</li>{{end}}
          </ul>
          {{end}}
          {{if .Cons}}
          <ul class="adr-pc-list is-con">
            {{range .Cons}}<li><span>−</span> {{.}}</li>{{end}}
          </ul>
          {{end}}
          {{if and (not .Chosen) .WhyNot}}
          <p class="adr-whynot"><strong>Why rejected:</strong> {{.WhyNot}}</p>
          {{end}}
          {{if .CiteIDs}}
          <div class="adr-cite-row">
            {{range .CiteIDs}}<button type="button" class="lore-cite-pill is-r1" data-adr-cite-jump="{{.}}">{{.}}</button>{{end}}
          </div>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>
    {{end}}

    {{if not .ADR.Record.Consequences.IsEmpty}}
    <section class="lore-sec" id="sec-adr-consequences">
      <div class="lore-sec-head"><h3>Consequences</h3></div>
      <div class="adr-conseq-grid">
        {{if .ADR.Record.Consequences.Positive}}
        <div class="adr-conseq-box is-pos">
          <div class="adr-kicker">Positive</div>
          <ul class="lore-bullets">{{range .ADR.Record.Consequences.Positive}}<li>{{.}}</li>{{end}}</ul>
        </div>
        {{end}}
        {{if .ADR.Record.Consequences.Negative}}
        <div class="adr-conseq-box is-neg">
          <div class="adr-kicker">Trade-offs</div>
          <ul class="lore-bullets">{{range .ADR.Record.Consequences.Negative}}<li>{{.}}</li>{{end}}</ul>
        </div>
        {{end}}
        {{if .ADR.Record.Consequences.Risks}}
        <div class="adr-conseq-box is-risk">
          <div class="adr-kicker">Risks &amp; Watch Items</div>
          <ul class="lore-bullets">{{range .ADR.Record.Consequences.Risks}}<li>{{.}}</li>{{end}}</ul>
        </div>
        {{end}}
      </div>
    </section>
    {{end}}

    {{if .ADR.Record.AffectedFiles}}
    <section class="lore-sec" id="sec-adr-files">
      <div class="lore-sec-head"><h3>Key Files</h3></div>
      <div class="adr-table-wrap">
        <table class="adr-files-table">
          <thead><tr><th>File</th><th>Layer</th><th>Change</th><th>Role</th></tr></thead>
          <tbody>
            {{range .ADR.Record.AffectedFiles}}
            <tr>
              <td><code>{{.Path}}</code></td>
              <td>{{if .Layer}}{{.Layer}}{{else}}—{{end}}</td>
              <td>{{if .Change}}{{.Change}}{{else}}—{{end}}</td>
              <td>{{if .Role}}{{.Role}}{{else}}—{{end}}</td>
            </tr>
            {{end}}
          </tbody>
        </table>
      </div>
    </section>
    {{end}}

    {{if or .ADR.Record.ConfigAndInterfaces .ADR.Record.VerifyCommands}}
    <section class="lore-sec" id="sec-adr-verify">
      <div class="lore-sec-head"><h3>Interfaces &amp; Verification</h3></div>
      {{if .ADR.Record.ConfigAndInterfaces}}
      <ul class="lore-bullets">{{range .ADR.Record.ConfigAndInterfaces}}<li><code>{{.}}</code></li>{{end}}</ul>
      {{end}}
      {{if .ADR.Record.VerifyCommands}}
      <div class="lore-code-panel">
        <div class="lore-code-head"><span>Verified commands</span></div>
        <pre><code>{{range $i, $c := .ADR.Record.VerifyCommands}}{{if $i}}
{{end}}{{$c}}{{end}}</code></pre>
      </div>
      {{end}}
    </section>
    {{end}}

    {{if .ADR.Record.OpenQuestions}}
    <section class="lore-sec" id="sec-adr-questions">
      <div class="lore-sec-head"><h3>Open Questions &amp; Follow-ups</h3></div>
      <div class="lore-card-list">
        {{range .ADR.Record.OpenQuestions}}
        <div class="lore-item-card is-gap is-sev-{{.Severity}}">
          <div class="lore-gap-head">
            <span class="lore-sev-pill is-{{.Severity}}">{{.Severity}}</span>
            <strong class="lore-item-title">{{.Title}}</strong>
            {{if .TargetFile}}<code class="lore-gap-file">{{.TargetFile}}</code>{{end}}
          </div>
          <p class="lore-item-body">{{.Detail}}</p>
          {{if .NextStep}}<p class="lore-gap-next"><strong>Next:</strong> {{.NextStep}}</p>{{end}}
        </div>
        {{end}}
      </div>
    </section>
    {{end}}

    {{range .ADR.LegacySections}}
    <section class="lore-sec" id="{{.ID}}">
      <div class="lore-sec-head"><h3>{{.Heading}}</h3></div>
      {{if .Body}}<p class="lore-sec-body">{{.Body}}</p>{{end}}
      {{if .Callout}}<blockquote class="lore-callout">{{.Callout}}</blockquote>{{end}}
      {{if .Bullets}}<ul class="lore-bullets">{{range .Bullets}}<li>{{.}}</li>{{end}}</ul>{{end}}
    </section>
    {{end}}

    {{if .ADR.VisualProof}}
    <section class="lore-sec" id="sec-adr-visual">
      <div class="lore-sec-head">
        <h3>Visual Reference</h3>
        {{if .ADR.HasDualVisual}}
        <div class="seg" role="group" aria-label="Visual comparison layout">
          <button type="button" class="seg-btn is-on" data-adr-cmp-mode="dual">Side-by-Side</button>
          <button type="button" class="seg-btn" data-adr-cmp-mode="split">Split Slider</button>
        </div>
        {{end}}
      </div>
      <div class="lore-visual-grid" id="adr-visual-dual">
        {{range .ADR.VisualProof}}
        <figure class="lore-shot-card">
          <img src="{{.ThumbPath}}" alt="{{.Label}}" loading="lazy" data-adr-zoom-src="{{.FullPath}}" data-adr-zoom-label="{{.Label}}">
          <figcaption>
            <strong>{{.Label}}</strong>
            {{if .Observation}}<span>{{.Observation}}</span>{{end}}
          </figcaption>
        </figure>
        {{end}}
      </div>
      {{if .ADR.HasDualVisual}}
      {{$vp0 := index .ADR.VisualProof 0}}
      {{$vp1 := index .ADR.VisualProof 1}}
      <div class="lastlook-compare-stage" id="adr-visual-split" style="--split:50%;margin-top:10px" hidden>
        <img class="lastlook-compare-after-img" src="{{$vp1.ThumbPath}}" alt="{{$vp1.Label}}">
        <div class="lastlook-compare-before-clip">
          <img class="lastlook-compare-before-img" src="{{$vp0.ThumbPath}}" alt="{{$vp0.Label}}">
        </div>
        <div class="lastlook-compare-divider" aria-hidden="true"><span class="lastlook-compare-knob">‹ ›</span></div>
        <span class="lastlook-compare-tag is-before">{{$vp0.Label}}</span>
        <span class="lastlook-compare-tag is-after">{{$vp1.Label}}</span>
        <input type="range" id="adr-split-range" class="lastlook-compare-range" min="5" max="95" value="50" aria-label="Compare visual states">
      </div>
      {{end}}
    </section>
    {{end}}

    {{if .ADR.Evidence}}
    <section class="lore-sec" id="sec-adr-evidence">
      <details class="adr-evidence-details">
        <summary>
          <span>Grounded Session Evidence ({{len .ADR.Evidence}})</span>
          <span class="muted" style="font-size:0.78rem;font-weight:400">Direct links to recorded prompts, reasoning, diffs &amp; commands</span>
        </summary>
        <div class="adr-evidence-list">
          {{range .ADR.Evidence}}
          <div class="adr-ev-row" id="ev-{{.ID}}">
            <div class="adr-ev-head">
              <span class="lore-cite-pill is-r1">{{.ID}}</span>
              <span class="adr-ev-kind">{{.Kind}}</span>
              {{if .StepHref}}
                <a class="adr-ev-link" href="{{.StepHref}}">{{.Title}} →</a>
              {{else}}
                <strong class="adr-ev-link">{{.Title}}</strong>
              {{end}}
              <span class="muted" style="font-size:0.73rem">{{.Meta}}</span>
            </div>
            {{if .Snippet}}<pre class="lore-ev-pre">{{.Snippet}}</pre>{{end}}
          </div>
          {{end}}
        </div>
      </details>
    </section>
    {{end}}
  </article>
</div>
`+pluginCollabSectionPartial+`
<textarea id="adr-raw-markdown" hidden readonly>{{.ADR.Markdown}}</textarea>
<textarea id="adr-agent-handoff" hidden readonly>{{.ADR.Handoff}}</textarea>
{{end}}

<dialog class="lastlook-lightbox" id="adr-lightbox">
  <div class="lastlook-lightbox-box">
    <div class="lastlook-lightbox-head">
      <strong id="adr-lb-title">Visual Reference</strong>
      <button type="button" class="ghost btn btn-xs" id="adr-lb-close">Close ✕</button>
    </div>
    <div class="lastlook-lightbox-stage">
      <img id="lore-lb-img" src="" alt="">
    </div>
  </div>
</dialog>
</main>
`+marketplaceModalScript+adrClientScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var adrSettingsTmpl = template.Must(template.New("adr_settings").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>ADR Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="`+adrBasePath+`">← Back to ADRs</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>ADR Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure default analysis depth and organization, team, and squad access for on-demand Architecture Decision Records.</p>
</section>

<section class="card stack-sm" id="adr-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">On-demand only</span>
  </div>
  <p class="muted" style="margin:0">ADR is strictly <strong>on-demand only</strong> so it never auto-runs on routine commits or overwrites prior docs. Draft a record from the <a href="`+adrBasePath+`">ADR workspace</a> or click <strong>✦ Draft ADR</strong> on any completed session.</p>
</section>

<section class="card stack-sm" id="adr-depth-settings">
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
          <strong>Standard ({{.StandardCredits}} credit / record)</strong>
          <span>Fast, concise MADR synthesis with context, decision, rejected alternatives, diagram, and consequences.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="deep"{{if eq .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Deep ({{.DeepCredits}} credits / record · 2× credits)</strong>
          <span>Deeper cross-file architectural reasoning, sharper boundary diagrams, and richer trade-off analysis.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save analysis depth</button></div>
  </form>
  {{else}}
  <p class="muted">Analysis depth is currently set to <strong>{{.AnalysisDepthLabel}}</strong>. Only an organization admin can change the organization-wide default depth.</p>
  {{end}}
</section>

<section class="card stack-sm" id="adr-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    <span class="muted" style="font-size:0.8rem">Hierarchical rules (Org → Team → Squad)</span>
  </div>
  <div class="mp-scope-row">
    <div>
      <strong>Organization-wide ADR</strong>
      <p class="muted" style="margin:2px 0 0;font-size:0.82rem">Master switch for {{.Org.Name}} without disabling your plugin enrollment.</p>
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
	adrSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginLore)
	if err != nil || !adrSub.Active(now) {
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
		sessions[i].LoreHref = adrBasePath + "/" + url.PathEscape(sid)
		sessions[i].LoreGenerateHref = adrBasePath + "/" + url.PathEscape(sid) + "/generate"
		if doc, found := lMap[sid]; found {
			sessions[i].LoreStatus = doc.Status
		}
	}
}
