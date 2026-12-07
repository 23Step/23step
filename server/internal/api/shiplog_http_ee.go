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

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/ee/shiplog"
	"github.com/23Step/23step/server/internal/tenant"
)

func shiplogKindClass(kind, status string) string {
	if status != tenant.ShipLogStatusReady {
		if status == tenant.ShipLogStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case shiplog.ChangeKindBreaking:
		return "is-warn"
	case shiplog.ChangeKindFix:
		return "is-review"
	default:
		return "is-safe"
	}
}

func shiplogSharePath(doc tenant.ShipLogDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/r/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/shiplog/" + url.PathEscape(doc.SessionID)
}

func rewriteShipLogVisualURLs(doc tenant.ShipLogDocument, sl *shiplog.StructuredShipLog) {
	if sl == nil || len(sl.VisualHighlights) == 0 {
		return
	}
	key := strings.TrimSpace(doc.ShareID)
	prefix := "/r/"
	if key == "" {
		key = url.PathEscape(doc.SessionID)
		prefix = "/app/marketplace/shiplog/"
	}
	for i := range sl.VisualHighlights {
		vh := &sl.VisualHighlights[i]
		if !contract.ValidRunID(vh.RunID) || vh.Seq < 1 {
			continue
		}
		bq := extractBranchQuery(vh.ThumbPath)
		if bq == "" && vh.BranchID != "" && vh.BranchID != "main" {
			bq = "?branch=" + url.QueryEscape(contract.NormalizeBranch(vh.BranchID))
		}
		baseThumb := fmt.Sprintf("%s%s/thumb/%s/%d%s", prefix, key, vh.RunID, vh.Seq, bq)
		baseFull := fmt.Sprintf("%s%s/frames/%s/%d%s", prefix, key, vh.RunID, vh.Seq, bq)
		vh.ThumbPath = baseThumb
		vh.FullPath = baseFull
		vh.RedactedThumb = appendQueryFlag(baseThumb, "redacted=1")
		vh.RedactedFull = appendQueryFlag(baseFull, "redacted=1")
	}
}

func shiplogDocFrameBoxes(sectionsJSON, runID string, seq int) ([]auditplugins.NormalizedBox, bool) {
	if !contract.ValidRunID(runID) || seq < 1 {
		return nil, false
	}
	var sl shiplog.StructuredShipLog
	if err := json.Unmarshal([]byte(sectionsJSON), &sl); err != nil {
		return nil, false
	}
	for _, vh := range sl.VisualHighlights {
		if vh.RunID == runID && vh.Seq == seq {
			boxes := vh.PIIBoxes
			if len(boxes) == 0 {
				boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
			}
			return boxes, true
		}
	}
	return nil, false
}

func parseReleaseWindowParam(raw string, now time.Time) (norm, label string, sinceUnix int64) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "24h":
		return "24h", "Past 24 hours", now.Add(-24 * time.Hour).UnixNano()
	case "7d":
		return "7d", "Past 7 days", now.Add(-7 * 24 * time.Hour).UnixNano()
	case "30d":
		return "30d", "Past 30 days", now.Add(-30 * 24 * time.Hour).UnixNano()
	case "all":
		return "all", "All recorded releases", 0
	default:
		return "", "All recorded releases", 0
	}
}

type shiplogFilterState struct {
	Tab             string
	View            string
	Repo            string
	Branch          string
	Window          string
	Kind            string
	PushOnly        bool
	Query           string
	Visibility      string
	Discoverability string
	Author          string
}

func (f shiplogFilterState) queryValues() url.Values {
	v := url.Values{}
	if f.Tab != "" && f.Tab != "entries" {
		v.Set("tab", f.Tab)
	}
	if f.View != "" && f.View != "mine" {
		v.Set("view", f.View)
	}
	if f.Repo != "" {
		v.Set("repo", f.Repo)
	}
	if f.Branch != "" {
		v.Set("branch", f.Branch)
	}
	if f.Window != "" {
		v.Set("window", f.Window)
	}
	if f.Kind != "" {
		v.Set("kind", f.Kind)
	}
	if f.PushOnly {
		v.Set("push_only", "1")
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
	return v
}

func (f shiplogFilterState) Href() string {
	v := f.queryValues()
	if len(v) == 0 {
		return "/app/marketplace/shiplog"
	}
	return "/app/marketplace/shiplog?" + v.Encode()
}

func (f shiplogFilterState) RollupMarkdownHref(audience string) string {
	v := f.queryValues()
	v.Del("tab")
	if audience != "" {
		v.Set("audience", audience)
	}
	if len(v) == 0 {
		return "/app/marketplace/shiplog/rollup.md"
	}
	return "/app/marketplace/shiplog/rollup.md?" + v.Encode()
}

func (f shiplogFilterState) WithTab(tab string) string {
	f.Tab = tab
	if tab == "window" && f.Window == "" {
		f.Window = "7d"
	}
	return f.Href()
}

func (f shiplogFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f shiplogFilterState) WithWindow(w string) string {
	f.Window = w
	return f.Href()
}

func (f shiplogFilterState) TogglePushOnly() string {
	f.PushOnly = !f.PushOnly
	return f.Href()
}

func (f shiplogFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Repo != "" || f.Branch != "" || f.Kind != "" || f.PushOnly || f.Visibility != "" || f.Discoverability != "" || f.Author != "" || (f.Window != "" && f.Window != "all")
}

func (f shiplogFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (shiplogFilterState{Tab: f.Tab, View: nextView}).Href()
}

type shiplogFeedItem struct {
	tenant.ShipLogDocument
	HeadlineDisplay string
	ChangeBadge     string
	ShippedBadge    string
	KindClass       string
	Href            string
	ShareHref       string
	ShareURL        string
	CustomerMDHref  string
	SessionHref     string
	RepoDisplay     string
	UpdatedDisplay  string
	CanManage       bool
}

func (s *Server) shiplogHomePage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/shiplog")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginShipLog)
	plugSub, hasSub := subMap[tenant.PluginShipLog]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to ShipLog in Session Marketplace to access this plugin")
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
	if tab != "window" {
		tab = "entries"
	}
	author := strings.TrimSpace(q.Get("author"))
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	switch view {
	case "squad", "team", "org", "mine", "all":
	default:
		if author != "" && !strings.EqualFold(author, strings.TrimSpace(p.Email)) {
			view = "shared"
		} else if tab == "window" {
			view = "all"
		} else {
			view = "mine"
		}
	}
	repoFilter := strings.TrimSpace(q.Get("repo"))
	branchFilter := strings.TrimSpace(q.Get("branch"))
	kindFilter := strings.ToLower(strings.TrimSpace(q.Get("kind")))
	pushOnly := q.Get("push_only") == "1" || strings.EqualFold(q.Get("push_only"), "true")
	rawWin := strings.TrimSpace(q.Get("window"))
	if rawWin == "" && tab == "window" {
		rawWin = "7d"
	}
	winNorm, winLabel, sinceUnix := parseReleaseWindowParam(rawWin, now)
	query := strings.TrimSpace(q.Get("q"))
	visibility := normalizeStepVisibilityFilter(q.Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(q.Get("discoverability"))
	isJSON := wantsJSON(r)
	needRollup := isJSON || tab == "window"
	wantCandidates := tab == "entries" && view == "mine" && query == "" && repoFilter == "" && branchFilter == "" && visibility == "" && discoverability == "" && author == ""

	var allDocs, docs []tenant.ShipLogDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, tenant.PluginShipLog, wantCandidates, !isJSON, func() error {
		var lerr error
		runConcurrent(
			func() {
				allDocs, _ = s.accounts.ListShipLogDocuments(r.Context(), p, tenant.ShipLogFilter{
					View:        "all",
					Limit:       150,
					SummaryOnly: true,
				})
			},
			func() {
				docs, lerr = s.accounts.ListShipLogDocuments(r.Context(), p, tenant.ShipLogFilter{
					View:            view,
					Query:           query,
					RepoKey:         repoFilter,
					Branch:          branchFilter,
					ChangeKind:      kindFilter,
					PushOnly:        pushOnly,
					SinceUnix:       sinceUnix,
					Visibility:      visibility,
					Discoverability: discoverability,
					Author:          author,
					Limit:           120,
					SummaryOnly:     !needRollup,
				})
			},
		)
		return lerr
	})
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	var repos, branches []string
	seenRepo := map[string]bool{}
	seenBranch := map[string]bool{}
	for _, d := range allDocs {
		if d.RepoKey != "" && !seenRepo[d.RepoKey] {
			seenRepo[d.RepoKey] = true
			repos = append(repos, d.RepoKey)
		}
		if d.GitBranch != "" && !seenBranch[d.GitBranch] {
			seenBranch[d.GitBranch] = true
			branches = append(branches, d.GitBranch)
		}
	}

	rollup := shiplog.CompileReleaseWindow(nil, shiplog.RollupOptions{
		WindowLabel: winLabel,
		RepoFilter:  repoFilter,
		Branch:      branchFilter,
		PushOnly:    pushOnly,
	})
	if needRollup {
		// Rewrite visual URLs inside docs before compiling the Release Window Rollup so gallery thumbnails work!
		docsWithRewrittenVisuals := make([]tenant.ShipLogDocument, len(docs))
		copy(docsWithRewrittenVisuals, docs)
		for i := range docsWithRewrittenVisuals {
			var sl shiplog.StructuredShipLog
			if jerr := json.Unmarshal([]byte(docsWithRewrittenVisuals[i].SectionsJSON), &sl); jerr == nil && len(sl.VisualHighlights) > 0 {
				rewriteShipLogVisualURLs(docsWithRewrittenVisuals[i], &sl)
				if rawSec, merr := json.Marshal(sl); merr == nil {
					docsWithRewrittenVisuals[i].SectionsJSON = string(rawSec)
				}
			}
		}
		rollup = shiplog.CompileReleaseWindow(docsWithRewrittenVisuals, shiplog.RollupOptions{
			WindowLabel: winLabel,
			RepoFilter:  repoFilter,
			Branch:      branchFilter,
			PushOnly:    pushOnly,
		})
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	canManageOrg := subbar.CanManageOrg
	baseURL := strings.TrimRight(s.base(r), "/")

	items := make([]shiplogFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		shPath := shiplogSharePath(d)
		headline := strings.TrimSpace(d.ReleaseHeadline)
		if headline == "" {
			headline = nonEmptyStr(d.Title, d.SessionID)
		}
		shipBadge := "Session Verified"
		if d.PushedOrPR {
			shipBadge = "Push / PR Merged"
		}
		items = append(items, shiplogFeedItem{
			ShipLogDocument: d,
			HeadlineDisplay: headline,
			ChangeBadge:     shiplog.GenerateBadgeForKind(d.ChangeKind),
			ShippedBadge:    shipBadge,
			KindClass:       shiplogKindClass(d.ChangeKind, d.Status),
			Href:            "/app/marketplace/shiplog/" + url.PathEscape(d.SessionID),
			ShareHref:       shPath,
			ShareURL:        baseURL + shPath,
			CustomerMDHref:  shPath + ".customer.md",
			SessionHref:     tenant.SessionHrefForID(d.SessionID),
			RepoDisplay:     formatRepoBranch(nonEmptyStr(d.RepoKey, d.GitRepo), d.GitBranch),
			UpdatedDisplay:  formatShortDate(d.UpdatedAt),
			CanManage:       callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, docSessionSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":       tenant.PluginShipLog,
			"subscription":    plugSub,
			"tab":             tab,
			"view":            view,
			"repo":            repoFilter,
			"branch":          branchFilter,
			"window":          winNorm,
			"push_only":       pushOnly,
			"visibility":      visibility,
			"discoverability": discoverability,
			"documents":       docs,
			"release_window":  rollup,
			"candidates":      candidates,
		})
		return
	}

	authors := extras.authors
	filter := shiplogFilterState{
		Tab:             tab,
		View:            view,
		Repo:            repoFilter,
		Branch:          branchFilter,
		Window:          winNorm,
		Kind:            kindFilter,
		PushOnly:        pushOnly,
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
	if err := shiplogFeedTmpl.Execute(w, map[string]any{
		"Org":             org,
		"PlanName":        s.effectivePlan(org).Name,
		"Subbar":          subbar,
		"Tab":             tab,
		"View":            view,
		"Repo":            repoFilter,
		"Branch":          branchFilter,
		"Window":          winNorm,
		"WindowLabel":     winLabel,
		"Kind":            kindFilter,
		"PushOnly":        pushOnly,
		"Query":           query,
		"Visibility":      visibility,
		"Discoverability": discoverability,
		"Author":          author,
		"Repos":           repos,
		"Branches":        branches,
		"Authors":         authors,
		"Filter":          filter,
		"Items":           items,
		"Rollup":          rollup,
		"Candidates":      candidates,
		"Notice":          marketplaceNoticeText(q.Get("sub")),
		"Header":          s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("shiplog home page: %v", err)
	}
}

func (s *Server) shiplogRollupMarkdown(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/shiplog")
	if !ok {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginShipLog)
	if err != nil || !sub.Active(now) {
		writeErr(w, http.StatusPaymentRequired, "subscribe to ShipLog in Session Marketplace")
		return
	}
	q := r.URL.Query()
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	if view == "" {
		view = "all"
	}
	_, winLabel, sinceUnix := parseReleaseWindowParam(q.Get("window"), now)
	repoFilter := strings.TrimSpace(q.Get("repo"))
	branchFilter := strings.TrimSpace(q.Get("branch"))
	pushOnly := q.Get("push_only") == "1" || strings.EqualFold(q.Get("push_only"), "true")

	docs, err := s.accounts.ListShipLogDocuments(r.Context(), p, tenant.ShipLogFilter{
		View:            view,
		Query:           strings.TrimSpace(q.Get("q")),
		RepoKey:         repoFilter,
		Branch:          branchFilter,
		ChangeKind:      strings.TrimSpace(q.Get("kind")),
		PushOnly:        pushOnly,
		SinceUnix:       sinceUnix,
		Visibility:      normalizeStepVisibilityFilter(q.Get("visibility")),
		Discoverability: normalizeStepDiscoverabilityFilter(q.Get("discoverability")),
		Author:          strings.TrimSpace(q.Get("author")),
		Limit:           150,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	rollup := shiplog.CompileReleaseWindow(docs, shiplog.RollupOptions{
		WindowLabel: winLabel,
		RepoFilter:  repoFilter,
		Branch:      branchFilter,
		PushOnly:    pushOnly,
	})
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, rollup)
		return
	}

	aud := strings.ToLower(strings.TrimSpace(q.Get("audience")))
	body := rollup.CombinedMarkdown
	switch aud {
	case "customer":
		body = rollup.CustomerMarkdown
	case "enablement", "sales", "support":
		body = rollup.EnablementMarkdown
	case "engineering", "technical", "upgrade":
		body = rollup.EngineeringMarkdown
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, body)
}

func (s *Server) shiplogSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/shiplog/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "shiplog_settings")
	plugSub, hasSub := subMap[tenant.PluginShipLog]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to ShipLog in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginShipLog, plugSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginShipLog, p.Email, now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":        tenant.PluginShipLog,
			"subscription":     plugSub,
			"org_enabled":      plugSub.Enabled,
			"trigger_mode":     plugSub.TriggerMode,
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
	if err := shiplogSettingsTmpl.Execute(w, map[string]any{
		"Org":              org,
		"PlanName":         s.effectivePlan(org).Name,
		"Subbar":           subbar,
		"Sub":              plugSub,
		"TriggerModeLabel": triggerModeLabel(plugSub.TriggerMode),
		"CanManageOrg":     canManageOrg,
		"IsTeamAdmin":      isTeamAdmin,
		"Teams":            teamsView,
		"Squads":           squadsView,
		"EffectiveForMe":   effMe,
		"BlockedReason":    blockedReason,
		"Notice":           marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":           s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("shiplog settings page: %v", err)
	}
}

func (s *Server) resolveShipLogDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.ShipLogDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetShipLogDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginShipLog)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to ShipLog in Session Marketplace")
				}
				return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This ShipLog release note is not shared with you")
			}
			return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicShipLogDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginShipLog); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This ShipLog release note is not shared with you")
			}
			return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this ShipLog release note")
			return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginShipLog)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to ShipLog in Session Marketplace")
		}
		return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.ShipLogDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This ShipLog release note is not shared with you")
		}
		return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginShipLog, id, now); lazyOK {
		if got, gerr := s.accounts.GetShipLogDocument(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginShipLog, quotaMsg)
		return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.ShipLogDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) shiplogDocPage(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.PathValue("id"))
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".customer.md"):
		format = "customer_md"
		id = strings.TrimSuffix(raw, ".customer.md")
	case strings.HasSuffix(raw, ".enablement.md"):
		format = "enablement_md"
		id = strings.TrimSuffix(raw, ".enablement.md")
	case strings.HasSuffix(raw, ".engineering.md"):
		format = "engineering_md"
		id = strings.TrimSuffix(raw, ".engineering.md")
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveShipLogDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sl shiplog.StructuredShipLog
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sl)
	rewriteShipLogVisualURLs(doc, &sl)
	diagramSVG := template.HTML(shiplog.RenderDiagramSVG(sl.Diagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := shiplogSharePath(doc)
	shareURL := strings.TrimRight(s.base(r), "/") + shPath
	enforcedRedaction := doc.Visibility != contract.VisPrivate
	collab, hyd := s.collabForShipLog(r, p, hasPrincipal, inSameOrg, doc)

	// Scrub internal metadata when external/unauthenticated viewers read a public standalone ShipLog link!
	if !inSameOrg {
		sl.Engineering = shiplog.TechnicalUpgradeNotes{}
		sl.Enablement = shiplog.EnablementPlaybook{}
		for i := range sl.VisualHighlights {
			sl.VisualHighlights[i].PIIBoxes = nil
			sl.VisualHighlights[i].CleanStatus = ""
			sl.VisualHighlights[i].ThumbPath = sl.VisualHighlights[i].RedactedThumb
			sl.VisualHighlights[i].FullPath = sl.VisualHighlights[i].RedactedFull
		}
		switch format {
		case "enablement_md", "engineering_md":
			http.Error(w, "not found", http.StatusNotFound)
			return
		case "md":
			if aud := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("audience"))); aud != "" && aud != "customer" {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
		}
	}

	switch format {
	case "customer_md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, doc.CustomerMarkdown)
		return
	case "enablement_md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, doc.EnablementMarkdown)
		return
	case "engineering_md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, doc.EngineeringMarkdown)
		return
	case "md":
		aud := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("audience")))
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		switch aud {
		case "customer":
			_, _ = io.WriteString(w, doc.CustomerMarkdown)
		case "enablement":
			_, _ = io.WriteString(w, doc.EnablementMarkdown)
		case "engineering":
			_, _ = io.WriteString(w, doc.EngineeringMarkdown)
		default:
			if !inSameOrg {
				_, _ = io.WriteString(w, doc.CustomerMarkdown)
			} else {
				_, _ = io.WriteString(w, doc.Markdown)
			}
		}
		return
	case "json":
		if !inSameOrg {
			// Standalone external share payload omits internal session IDs, token counts, and owner email.
			writeJSON(w, http.StatusOK, map[string]any{
				"share_id":           doc.ShareID,
				"release_headline":   nonEmptyStr(doc.ReleaseHeadline, doc.Title),
				"version_tag":        doc.VersionTag,
				"change_kind":        doc.ChangeKind,
				"summary":            doc.Summary,
				"customer":           sl.Customer,
				"visual_highlights":  sl.VisualHighlights,
				"customer_markdown":  doc.CustomerMarkdown,
				"share_url":          shareURL,
				"enforced_redaction": true,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"document":           doc,
			"structured":         sl,
			"share_url":          shareURL,
			"can_manage":         canManage,
			"enforced_redaction": enforcedRedaction,
			"tasks":              hyd.Tasks,
			"open_task_count":    hyd.OpenTaskCount,
			"done_task_count":    hyd.DoneTaskCount,
			"comments":           hyd.Comments,
		})
		return
	}

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginShipLog)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	activeAudience := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("audience")))
	switch activeAudience {
	case "enablement", "engineering":
		if !inSameOrg {
			activeAudience = "customer"
		}
	default:
		activeAudience = "customer"
	}

	headline := nonEmptyStr(doc.ReleaseHeadline, nonEmptyStr(sl.ReleaseHeadline, doc.Title))
	changeBadge := nonEmptyStr(sl.ChangeBadge, shiplog.GenerateBadgeForKind(doc.ChangeKind))
	shipBadge := nonEmptyStr(sl.ShippedBadge, "Session Verified")
	if doc.PushedOrPR {
		shipBadge = "Push / PR Merged"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := shiplogDocTmpl.Execute(w, map[string]any{
		"SEOHead":           buildPluginDocSEO(w, doc.Visibility, headline, "ShipLog", changeBadge, shareURL),
		"Org":               org,
		"PlanName":          planName,
		"ShowSubbar":        inSameOrg && sameOrgSub,
		"InSameOrg":         inSameOrg,
		"CanManage":         canManage,
		"EnforcedRedaction": enforcedRedaction || !inSameOrg,
		"Subbar":            subbar,
		"Collab":            collab,
		"Doc":               doc,
		"SL":                sl,
		"Headline":          headline,
		"ChangeBadge":       changeBadge,
		"ShippedBadge":      shipBadge,
		"KindClass":         shiplogKindClass(doc.ChangeKind, doc.Status),
		"ActiveAudience":    activeAudience,
		"DiagramSVG":        diagramSVG,
		"RepoDisplay":       formatRepoBranch(nonEmptyStr(doc.RepoKey, doc.GitRepo), doc.GitBranch),
		"ShareURL":          shareURL,
		"CustomerMDHref":    shPath + ".customer.md",
		"EnablementMDHref":  shPath + ".enablement.md",
		"EngineeringMDHref": shPath + ".engineering.md",
		"SessionHref":       tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":      "/app/marketplace/shiplog/" + url.PathEscape(doc.SessionID) + "/generate",
		"PatchHref":         "/app/marketplace/shiplog/" + url.PathEscape(doc.SessionID),
		"Header":            s.publicPluginHeader(r, headerSection, tenant.PluginShipLog, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("shiplog doc page: %v", err)
	}
}

func (s *Server) ensureShipLogRedactionsBaked(ctx context.Context, doc *tenant.ShipLogDocument) {
	if s == nil || s.store == nil || doc == nil {
		return
	}
	var sl shiplog.StructuredShipLog
	if err := json.Unmarshal([]byte(doc.SectionsJSON), &sl); err != nil || len(sl.VisualHighlights) == 0 {
		return
	}
	var redMap map[string]string
	_ = json.Unmarshal([]byte(doc.RedactedFramesJSON), &redMap)
	if redMap == nil {
		redMap = map[string]string{}
	}
	changed := false
	for _, vh := range sl.VisualHighlights {
		refKey := auditplugins.FrameRefKey(vh.RunID, vh.BranchID, vh.Seq)
		if existingKey := redMap[refKey]; existingKey != "" {
			if b, err := s.store.GetBytes(ctx, existingKey); err == nil && len(b) > 0 {
				continue
			}
		}
		rawBytes, _, err := s.ensureFrameThumb(ctx, vh.RunID, vh.BranchID, vh.Seq)
		if err != nil || len(rawBytes) == 0 {
			continue
		}
		boxes := vh.PIIBoxes
		if len(boxes) == 0 {
			boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
		}
		baked, berr := auditplugins.BakeRedactedJPEG(rawBytes, boxes)
		if berr != nil || len(baked) == 0 {
			continue
		}
		objKey := auditplugins.RedactedObjectKey(tenant.PluginShipLog, doc.OrgID, doc.SessionID, doc.SessionRevision, vh.RunID, vh.BranchID, vh.Seq)
		if perr := s.store.PutBytes(ctx, objKey, baked); perr == nil {
			redMap[refKey] = objKey
			changed = true
		}
	}
	if changed {
		if rawJSON, merr := json.Marshal(redMap); merr == nil {
			doc.RedactedFramesJSON = string(rawJSON)
			_ = s.accounts.UpdateShipLogRedactedFrames(ctx, doc.OrgID, doc.SessionID, doc.RedactedFramesJSON)
		}
	}
}

func (s *Server) serveBakedRedactedShipLogFrame(ctx context.Context, w http.ResponseWriter, doc tenant.ShipLogDocument, runID, branch string, seq int, boxes []auditplugins.NormalizedBox) {
	if s.store == nil {
		http.NotFound(w, &http.Request{})
		return
	}
	refKey := auditplugins.FrameRefKey(runID, branch, seq)
	var redMap map[string]string
	_ = json.Unmarshal([]byte(doc.RedactedFramesJSON), &redMap)
	if redMap == nil {
		redMap = map[string]string{}
	}
	if objKey := redMap[refKey]; objKey != "" {
		if baked, err := s.store.GetBytes(ctx, objKey); err == nil && len(baked) > 0 {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Cache-Control", "private, max-age=300")
			w.Header().Set("X-23step-Redacted", "baked")
			_, _ = w.Write(baked)
			return
		}
	}

	var rawBytes []byte
	if rc, err := s.openFrameResolved(ctx, runID, branch, seq); err == nil {
		rawBytes, _ = io.ReadAll(io.LimitReader(rc, 8<<20))
		_ = rc.Close()
	}
	if len(rawBytes) == 0 {
		rawBytes, _, _ = s.ensureFrameThumb(ctx, runID, branch, seq)
	}
	if len(rawBytes) == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	baked, err := auditplugins.BakeRedactedJPEG(rawBytes, boxes)
	if err != nil || len(baked) == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	objKey := auditplugins.RedactedObjectKey(tenant.PluginShipLog, doc.OrgID, doc.SessionID, doc.SessionRevision, runID, branch, seq)
	if perr := s.store.PutBytes(ctx, objKey, baked); perr == nil {
		redMap[refKey] = objKey
		if rawJSON, merr := json.Marshal(redMap); merr == nil {
			_ = s.accounts.UpdateShipLogRedactedFrames(ctx, doc.OrgID, doc.SessionID, string(rawJSON))
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("X-23step-Redacted", "baked")
	_, _ = w.Write(baked)
}

func (s *Server) shiplogDocThumb(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveShipLogDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	boxes, allowed := shiplogDocFrameBoxes(doc.SectionsJSON, runID, seq)
	if err != nil || seq < 1 || seq > contract.MaxSeq || !allowed {
		http.NotFound(w, r)
		return
	}
	if tenant.IsExternalSessionID(doc.SessionID) && !s.isExternalRunStillPublic(r.Context(), runID) {
		http.NotFound(w, r)
		return
	}
	branch := r.URL.Query().Get("branch")
	if doc.Visibility != contract.VisPrivate || r.URL.Query().Get("redacted") == "1" {
		s.serveBakedRedactedShipLogFrame(r.Context(), w, doc, runID, branch, seq, boxes)
		return
	}
	body, mimeType, err := s.ensureFrameThumb(r.Context(), runID, branch, seq)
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

func (s *Server) shiplogDocFrame(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveShipLogDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	boxes, allowed := shiplogDocFrameBoxes(doc.SectionsJSON, runID, seq)
	if err != nil || seq < 1 || seq > contract.MaxSeq || !allowed {
		http.NotFound(w, r)
		return
	}
	if tenant.IsExternalSessionID(doc.SessionID) && !s.isExternalRunStillPublic(r.Context(), runID) {
		http.NotFound(w, r)
		return
	}
	branch := r.URL.Query().Get("branch")
	if doc.Visibility != contract.VisPrivate || r.URL.Query().Get("redacted") == "1" {
		s.serveBakedRedactedShipLogFrame(r.Context(), w, doc, runID, branch, seq, boxes)
		return
	}
	rc, err := s.openFrameResolved(r.Context(), runID, branch, seq)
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

func (s *Server) patchShipLogDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetShipLogAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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
	if updated.Visibility != contract.VisPrivate {
		s.ensureShipLogRedactionsBaked(r.Context(), &updated)
	}
	shPath := shiplogSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_id":          tenant.PluginShipLog,
		"session_id":         updated.SessionID,
		"share_id":           updated.ShareID,
		"plugin_url":         baseURL + "/app/marketplace/shiplog/" + url.PathEscape(updated.SessionID),
		"share_url":          baseURL + shPath,
		"visibility":         updated.Visibility,
		"discoverability":    updated.Discoverability,
		"enforced_redaction": updated.Visibility != contract.VisPrivate,
	})
}

func (s *Server) shiplogRequestOnDemand(w http.ResponseWriter, r *http.Request) {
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginShipLog)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "ShipLog subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginShipLog, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginShipLog, creditMsg)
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
	if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, tenant.PluginShipLog, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertShipLogDocument(r.Context(), tenant.ShipLogDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.ShipLogStatusQueued,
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
	s.notifyLive(p.OrgID, "shiplog_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	go func() {
		time.Sleep(120 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionNow(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginShipLog, true)
		}
	}()

	targetHref := "/app/marketplace/shiplog/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"plugin_id":  tenant.PluginShipLog,
			"session_id": sessionID,
			"status":     tenant.ShipLogStatusQueued,
			"url":        targetHref,
			"message":    "ShipLog queued — release notes will be ready soon.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) shiplogGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginShipLog, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginShipLog)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "ShipLog subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginShipLog, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginShipLog, creditMsg)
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
	if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, tenant.PluginShipLog, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertShipLogDocument(r.Context(), tenant.ShipLogDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.ShipLogStatusQueued,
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
	s.notifyLive(p.OrgID, "shiplog_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionNow(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginShipLog, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetShipLogDocument(r.Context(), p, sessionID); derr == nil {
			if doc.Status == tenant.ShipLogStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/shiplog/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetShipLogDocument(r.Context(), p, sessionID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"plugin_id":        tenant.PluginShipLog,
			"session_id":       sessionID,
			"revision":         rev,
			"status":           doc.Status,
			"release_headline": doc.ReleaseHeadline,
			"change_kind":      doc.ChangeKind,
			"url":              targetHref,
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) populateListedSessionsShipLog(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	sub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginShipLog)
	if err != nil || !sub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	slMap := s.accounts.ShipLogStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginShipLog, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginShipLog, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].ShipLogSubscribed = true
		sessions[i].ShipLogEnabled = ownerEn && callerAllowed
		sessions[i].ShipLogHref = "/app/marketplace/shiplog/" + url.PathEscape(sid)
		if doc, ok := slMap[sid]; ok {
			sessions[i].ShipLogStatus = doc.Status
			sessions[i].ShipLogKind = shiplog.GenerateBadgeForKind(doc.ChangeKind)
		}
	}
}

const shiplogReaderScript = `<script>
(function () {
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
  function syncDisc(v, dSel) {
    if (!dSel) return;
    var vr = visRank(v);
    for (var i = 0; i < dSel.options.length; i++) {
      dSel.options[i].disabled = discRank(dSel.options[i].value) > vr;
    }
    if (discRank(dSel.value) > vr) {
      dSel.value = vr === 2 ? "team" : (vr === 1 ? "squad" : "hidden");
    }
  }
  document.querySelectorAll("[data-shiplog-access]").forEach(function (box) {
    var patchURL = box.getAttribute("data-shiplog-patch-url") || "";
    var vSel = box.querySelector(".js-shiplog-vis");
    var dSel = box.querySelector(".js-shiplog-disc");
    var noteEl = box.querySelector("[data-shiplog-access-status]");
    var redactBanner = document.querySelector("[data-shiplog-redact-note]");
    if (vSel && dSel) syncDisc(vSel.value, dSel);
    function sendPatch(payload) {
      if (!patchURL) return;
      fetch(patchURL, {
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
        if (vSel && resp.visibility) vSel.value = resp.visibility;
        if (dSel && resp.discoverability) {
          syncDisc(vSel ? vSel.value : "private", dSel);
          dSel.value = resp.discoverability;
        }
        if (noteEl) {
          noteEl.textContent = resp.enforced_redaction ? "Saved · Cleaned visuals active" : "Saved";
          noteEl.hidden = false;
          setTimeout(function () { noteEl.hidden = true; }, 2400);
        }
        if (redactBanner) {
          redactBanner.hidden = !resp.enforced_redaction;
        }
        if (resp.share_url) {
          document.querySelectorAll(".js-copy-lastlook-link").forEach(function (b) {
            b.setAttribute("data-share-url", resp.share_url);
          });
        }
      }).catch(function () {
        if (noteEl) {
          noteEl.textContent = "Failed";
          noteEl.hidden = false;
        }
      });
    }
    if (vSel) vSel.addEventListener("change", function () { syncDisc(vSel.value, dSel); sendPatch({visibility: vSel.value}); });
    if (dSel) dSel.addEventListener("change", function () { sendPatch({discoverability: dSel.value}); });
  });

  // Synchronized Multi-Audience Tab Switcher (works on both Single Release Entry and Release Window Rollup!)
  var audBtns = document.querySelectorAll("[data-shiplog-audience-btn]");
  audBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var target = btn.getAttribute("data-shiplog-audience-btn") || "customer";
      audBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-shiplog-audience-panel]").forEach(function (panel) {
        panel.hidden = (panel.getAttribute("data-shiplog-audience-panel") !== target);
      });
    });
  });

  // Copy Audience Markdown buttons
  document.querySelectorAll("[data-copy-shiplog-md]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var srcId = btn.getAttribute("data-copy-shiplog-md") || "";
      var el = document.getElementById(srcId);
      if (!el || !navigator.clipboard || !navigator.clipboard.writeText) return;
      var orig = btn.textContent;
      navigator.clipboard.writeText(el.value || el.textContent || "").then(function () {
        btn.textContent = "Copied!";
        setTimeout(function () { btn.textContent = orig; }, 1700);
      });
    });
  });

  // Cleaned share-safe vs raw private visual toggle
  var visBtns = document.querySelectorAll("[data-shiplog-visual-mode]");
  visBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-shiplog-visual-mode") || "cleaned";
      visBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-shiplog-frame-img]").forEach(function (img) {
        var nextSrc = mode === "raw" ? img.getAttribute("data-raw-src") : img.getAttribute("data-redacted-src");
        if (nextSrc) img.src = nextSrc;
      });
      document.querySelectorAll("[data-shiplog-frame-link]").forEach(function (a) {
        var nextHref = mode === "raw" ? a.getAttribute("data-raw-href") : a.getAttribute("data-redacted-href");
        if (nextHref) a.href = nextHref;
      });
    });
  });

  // Interactive SVG node inspector
  var nodeNote = document.getElementById("shiplog-node-inspector");
  document.querySelectorAll("[data-shiplog-node]").forEach(function (g) {
    g.style.cursor = "pointer";
    g.addEventListener("click", function () {
      if (!nodeNote) return;
      nodeNote.textContent = (g.getAttribute("data-node-title") || "") + " · " + (g.getAttribute("data-node-detail") || "");
      nodeNote.hidden = false;
    });
  });
})();
</script>`

var shiplogFeedTmpl = template.Must(template.New("shiplog_feed").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>ShipLog · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>ShipLog Release Notes</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">Multi-audience customer changelogs, sales &amp; support demo guides, technical upgrade notes, and multi-session release windows—shareable without raw runs.</span>
      </div>
    </div>
    <div class="row" style="gap:8px;flex-wrap:wrap">
      <div class="seg" role="group" aria-label="ShipLog workspace mode">
        <a class="seg-btn{{if eq .Tab "entries"}} is-on{{end}}" href="{{.Filter.WithTab "entries"}}" title="Release Entries — Browse per-session customer changelogs, demo guides, and upgrade notes" data-plugin-tip="Release Entries — Browse per-session customer changelogs, demo guides, and upgrade notes">Release Entries</a>
        <a class="seg-btn{{if eq .Tab "window"}} is-on{{end}}" href="{{.Filter.WithTab "window"}}" title="Release Window Rollup — Combine multiple shipped sessions into one multi-audience release packet" data-plugin-tip="Release Window Rollup — Combine multiple shipped sessions into one multi-audience release packet">Release Window Rollup</a>
      </div>
      <nav class="steps-views" aria-label="ShipLog feed scope">
        <div class="seg" role="group">
          <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
          <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
          <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
          <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
          <a class="seg-btn{{if eq .View "all"}} is-on{{end}}" href="{{.Filter.WithView "all"}}">All</a>
        </div>
      </nav>
    </div>
  </div>
  <form class="steps-search" method="GET" action="/app/marketplace/shiplog" role="search">
    {{if eq .Tab "window"}}<input type="hidden" name="tab" value="window">{{end}}
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search ShipLog releases by headline, changelog feature, upgrade note, repo, branch, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Repo}} is-active{{end}}"><span class="facet-kicker">Repository</span><select class="input-visibility" name="repo" data-lastlook-autosubmit="1" aria-label="Repository"><option value=""{{if not .Repo}} selected{{end}}>All repositories</option>{{range .Repos}}<option value="{{.}}"{{if eq $.Repo .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
      <label class="facet-pill{{if .Branch}} is-active{{end}}"><span class="facet-kicker">Branch</span><select class="input-visibility" name="branch" data-lastlook-autosubmit="1" aria-label="Branch"><option value=""{{if not .Branch}} selected{{end}}>All branches</option>{{range .Branches}}<option value="{{.}}"{{if eq $.Branch .}} selected{{end}}>{{.}}</option>{{end}}</select></label>
      <label class="facet-pill{{if .Window}} is-active{{end}}"><span class="facet-kicker">Window</span><select class="input-visibility" name="window" data-lastlook-autosubmit="1" aria-label="Release window"><option value=""{{if not .Window}} selected{{end}}>Any time</option><option value="24h"{{if eq .Window "24h"}} selected{{end}}>Past 24h</option><option value="7d"{{if eq .Window "7d"}} selected{{end}}>Past 7 days</option><option value="30d"{{if eq .Window "30d"}} selected{{end}}>Past 30 days</option></select></label>
      <label class="facet-pill{{if .Kind}} is-active{{end}}"><span class="facet-kicker">Type</span><select class="input-visibility" name="kind" data-lastlook-autosubmit="1" aria-label="Change kind"><option value=""{{if not .Kind}} selected{{end}}>All types</option><option value="feature"{{if eq .Kind "feature"}} selected{{end}}>Feature Launch</option><option value="improvement"{{if eq .Kind "improvement"}} selected{{end}}>Enhancement</option><option value="fix"{{if eq .Kind "fix"}} selected{{end}}>Fix &amp; Reliability</option><option value="breaking"{{if eq .Kind "breaking"}} selected{{end}}>Breaking / Migration</option></select></label>
      <a class="facet-pill shiplog-toggle-pill{{if .PushOnly}} is-active{{end}}" href="{{.Filter.TogglePushOnly}}"><span>{{if .PushOnly}}✓ {{end}}Push / PR only</span></a>
      <label class="facet-pill{{if .Visibility}} is-active{{end}}"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (standalone)</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="shiplog-authors" placeholder="Owner email" autocomplete="off" aria-label="Author"></label>
      <datalist id="shiplog-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
    </div>
  </form>
</section>

{{if eq .Tab "window"}}
<section class="card stack">
  <div class="subgroup-head" style="flex-wrap:wrap;gap:10px">
    <div>
      <span class="kicker">MULTI-SESSION RELEASE PACKET · {{.Rollup.WindowLabel}}</span>
      <h2 style="margin:4px 0 0">{{.Rollup.RepoLabel}}{{if .Rollup.BranchLabel}} @ {{.Rollup.BranchLabel}}{{end}}</h2>
    </div>
    <div class="row" style="gap:6px;flex-wrap:wrap">
      <a class="ghost btn btn-xs" href="{{.Filter.RollupMarkdownHref "customer"}}" target="_blank" rel="noopener">Customer Changelog .md ↗</a>
      <a class="ghost btn btn-xs" href="{{.Filter.RollupMarkdownHref "enablement"}}" target="_blank" rel="noopener">Enablement .md ↗</a>
      <a class="ghost btn btn-xs" href="{{.Filter.RollupMarkdownHref "engineering"}}" target="_blank" rel="noopener">Upgrade Notes .md ↗</a>
      <button type="button" class="btn btn-xs" data-copy-shiplog-md="rollup-combined-md">Copy Full Packet</button>
    </div>
  </div>
  <div class="shiplog-kpi-strip">
    <div class="shiplog-kpi-tile"><span class="kicker">Sessions Grouped</span><strong>{{.Rollup.TotalEntries}}</strong><span class="muted">{{.Rollup.MergedCount}} push / PR verified</span></div>
    <div class="shiplog-kpi-tile"><span class="kicker">Customer Launches</span><strong>{{.Rollup.FeatureCount}}</strong><span class="muted">feature release(s)</span></div>
    <div class="shiplog-kpi-tile"><span class="kicker">Fixes &amp; Polish</span><strong>{{.Rollup.FixCount}}</strong><span class="muted">reliability update(s)</span></div>
    <div class="shiplog-kpi-tile"><span class="kicker">Visual Highlights</span><strong>{{.Rollup.VisualCount}}</strong><span class="muted">cleaned launch card(s)</span></div>
  </div>

  {{if eq .Rollup.TotalEntries 0}}
  <div class="empty" style="padding:20px 0">
    <h3>No ready ShipLog entries match this release window</h3>
    <p class="muted">Broaden your window filter or synthesize completed sessions from the <a href="{{.Filter.WithTab "entries"}}">Release Entries</a> tab.</p>
  </div>
  {{else}}
  <div class="lastlook-subtoolbar">
    <div class="lastlook-diff-filters" role="group" aria-label="Release Window Audience">
      <button type="button" class="lastlook-pill-btn is-on" data-shiplog-audience-btn="customer">📣 Customer Changelog</button>
      <button type="button" class="lastlook-pill-btn" data-shiplog-audience-btn="enablement">🎯 Sales &amp; Support Digest</button>
      <button type="button" class="lastlook-pill-btn" data-shiplog-audience-btn="engineering">⚙️ Technical Upgrade Rollup</button>
    </div>
  </div>

  <div data-shiplog-audience-panel="customer" class="stack-sm">
    <div class="subgroup-head">
      <h3 style="margin:0">Customer-Facing Changelog ({{.Rollup.WindowLabel}})</h3>
      <button type="button" class="ghost btn btn-xs" data-copy-shiplog-md="rollup-customer-md">Copy Customer Markdown</button>
    </div>
    {{range .Rollup.RepoGroups}}
    <div class="shiplog-repo-group">
      <div class="subgroup-head"><strong>{{.RepoKey}}</strong><span class="badge">{{.SessionCount}} session(s)</span></div>
      <ul class="shiplog-bullet-list">
        {{range .Features}}<li><span class="chip chip-fw">New</span> <strong>{{.Headline}}</strong> — {{.Summary}} <a href="/app/marketplace/shiplog/{{.SessionID}}">Entry →</a></li>{{end}}
        {{range .Improvements}}<li><span class="chip">Improved</span> <strong>{{.Headline}}</strong> — {{.Summary}} <a href="/app/marketplace/shiplog/{{.SessionID}}">Entry →</a></li>{{end}}
        {{range .Fixes}}<li><span class="chip">Fixed</span> <strong>{{.Headline}}</strong> — {{.Summary}} <a href="/app/marketplace/shiplog/{{.SessionID}}">Entry →</a></li>{{end}}
        {{range .Breaking}}<li><span class="chip chip-must-read">Important</span> <strong>{{.Headline}}</strong> — {{.Summary}} <a href="/app/marketplace/shiplog/{{.SessionID}}">Entry →</a></li>{{end}}
      </ul>
    </div>
    {{end}}
    {{if .Rollup.VisualGallery}}
    <h3 style="margin:8px 0 0">Cleaned Visual Launch Gallery</h3>
    <div class="lastlook-proof-grid">
      {{range .Rollup.VisualGallery}}
      <figure class="lastlook-proof-card">
        <a href="{{if .RedactedFull}}{{.RedactedFull}}{{else}}{{.FullPath}}{{end}}" target="_blank" rel="noopener">
          <img src="{{if .RedactedThumb}}{{.RedactedThumb}}{{else}}{{.ThumbPath}}{{end}}" alt="{{.Label}}" loading="lazy" width="640">
        </a>
        <figcaption><strong>{{.Label}}</strong><span>{{.CleanCaption}}</span></figcaption>
      </figure>
      {{end}}
    </div>
    {{end}}
  </div>

  <div data-shiplog-audience-panel="enablement" class="stack-sm" hidden>
    <div class="subgroup-head">
      <h3 style="margin:0">Sales &amp; Support Demo Highlights</h3>
      <button type="button" class="ghost btn btn-xs" data-copy-shiplog-md="rollup-enablement-md">Copy Enablement Markdown</button>
    </div>
    {{if .Rollup.DemoHighlights}}
    <div class="shiplog-demo-grid">
      {{range .Rollup.DemoHighlights}}
      <div class="shiplog-demo-card">
        <div class="subgroup-head"><span class="badge">Step {{.StepNumber}}</span>{{if .Surface}}<code>{{.Surface}}</code>{{end}}</div>
        <strong>{{.Action}}</strong>
        <p class="muted" style="margin:4px 0">{{.TalkTrack}}</p>
        <span class="shiplog-demo-outcome">✓ {{.Outcome}}</span>
      </div>
      {{end}}
    </div>
    {{end}}
    {{if .Rollup.SupportFAQs}}
    <h3 style="margin:8px 0 0">Consolidated Support FAQs</h3>
    <div class="stack-sm">
      {{range .Rollup.SupportFAQs}}
      <div class="subgroup-card"><strong>Q: {{.Question}}</strong><p class="muted" style="margin:4px 0 0">{{.Answer}}</p></div>
      {{end}}
    </div>
    {{end}}
  </div>

  <div data-shiplog-audience-panel="engineering" class="stack-sm" hidden>
    <div class="subgroup-head">
      <h3 style="margin:0">Technical Upgrade &amp; Migration Rollup</h3>
      <button type="button" class="ghost btn btn-xs" data-copy-shiplog-md="rollup-engineering-md">Copy Upgrade Markdown</button>
    </div>
    {{if .Rollup.BreakingChanges}}
    <div class="shiplog-alert-box"><strong>Breaking / Action Items ({{len .Rollup.BreakingChanges}})</strong><ul>{{range .Rollup.BreakingChanges}}<li>{{.}}</li>{{end}}</ul></div>
    {{else}}
    <p class="muted" style="margin:0">✓ Zero breaking contract changes flagged across this release window.</p>
    {{end}}
    {{if .Rollup.Migrations}}
    <h4 style="margin:8px 0 0">Database &amp; Schema Migrations</h4>
    <ul class="shiplog-bullet-list">{{range .Rollup.Migrations}}<li><code>{{.}}</code></li>{{end}}</ul>
    {{end}}
    {{if .Rollup.ConfigAndFlags}}
    <h4 style="margin:8px 0 0">Environment Variables &amp; CLI Flags</h4>
    <div class="lastlook-table-wrap"><table class="lastlook-table"><thead><tr><th>Kind</th><th>Identifier</th><th>Notes</th></tr></thead><tbody>{{range .Rollup.ConfigAndFlags}}<tr><td><span class="chip">{{.Kind}}</span></td><td><code>{{.Name}}</code></td><td>{{.Summary}}</td></tr>{{end}}</tbody></table></div>
    {{end}}
    {{if .Rollup.ContractChanges}}
    <h4 style="margin:8px 0 0">HTTP Routes &amp; Contracts</h4>
    <div class="lastlook-table-wrap"><table class="lastlook-table"><thead><tr><th>Kind</th><th>Target</th><th>Summary</th></tr></thead><tbody>{{range .Rollup.ContractChanges}}<tr><td><span class="chip">{{.Kind}}</span></td><td><code>{{.Target}}</code></td><td>{{.Summary}}</td></tr>{{end}}</tbody></table></div>
    {{end}}
  </div>
  <textarea id="rollup-customer-md" hidden readonly>{{.Rollup.CustomerMarkdown}}</textarea>
  <textarea id="rollup-enablement-md" hidden readonly>{{.Rollup.EnablementMarkdown}}</textarea>
  <textarea id="rollup-engineering-md" hidden readonly>{{.Rollup.EngineeringMarkdown}}</textarea>
  <textarea id="rollup-combined-md" hidden readonly>{{.Rollup.CombinedMarkdown}}</textarea>
  {{end}}
</section>
{{else}}
  {{if .Candidates}}
  <section class="card mp-candidates-card">
    <div class="mp-candidates-head">
      <strong>Completed sessions ready for ShipLog</strong>
      <span class="muted">Generate synchronized multi-audience release notes from your 7-day session stream</span>
    </div>
    <div class="mp-candidates-list">
      {{range .Candidates}}
      <div class="mp-candidate-row">
        <div class="mp-candidate-info">
          <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
          <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
        </div>
        <form method="POST" action="/app/marketplace/shiplog/{{.SessionID}}/generate">
          <button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="ShipLog — Draft customer changelogs, sales &amp; support demo guides, and technical upgrade notes from this session" data-plugin-tip="ShipLog — Draft customer changelogs, sales &amp; support demo guides, and technical upgrade notes from this session">🚀 Draft ShipLog</button>
        </form>
      </div>
      {{end}}
    </div>
  </section>
  {{end}}

  {{if not .Items}}
  <section class="card empty">
    <h2>No ShipLog release notes yet</h2>
    <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>🚀 ShipLog</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
  </section>
  {{else}}
  <ul class="mp-lastlook-list">
    {{range .Items}}
    <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
      <div class="mp-lastlook-card-head">
        <div>
          <div class="mp-lastlook-badges">
            <span class="lastlook-verdict-pill {{.KindClass}}">{{if eq .Status "ready"}}{{.ChangeBadge}}{{else if eq .Status "failed"}}Failed{{else}}⟳ Drafting…{{end}}</span>
            {{if .VersionTag}}<span class="chip chip-fw">{{.VersionTag}}</span>{{end}}
            <span class="chip">{{.ShippedBadge}}</span>
            {{if gt .HighlightCount 0}}<span class="chip">{{.HighlightCount}} highlight(s)</span>{{end}}
            {{if gt .BreakingCount 0}}<span class="chip chip-must-read">{{.BreakingCount}} breaking</span>{{end}}
            {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
            <span class="chip chip-vis chip-vis-{{.Visibility}}">{{.Visibility}}{{if ne .Visibility "private"}} · standalone share{{end}}</span>
          </div>
          <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.HeadlineDisplay}}</a></h2>
        </div>
        <div class="row lastlook-card-actions">
          {{if .CanManage}}
          <div class="session-access-controls lastlook-access-controls" data-shiplog-access="{{.SessionID}}" data-shiplog-patch-url="/app/marketplace/shiplog/{{.SessionID}}">
            <label class="ctrl-pill ctrl-pill-sm" title="ShipLog link access — sharing beyond Private serves standalone release notes &amp; cleaned visuals without raw runs">
              <span class="ctrl-label">Visibility</span>
              <select class="js-shiplog-vis" aria-label="ShipLog visibility">
                <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
                <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
                <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
                <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
                <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
              </select>
            </label>
            <label class="ctrl-pill ctrl-pill-sm">
              <span class="ctrl-label">Discoverability</span>
              <select class="js-shiplog-disc" aria-label="ShipLog discoverability">
                <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
                <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
                <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
                <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
              </select>
            </label>
            <span class="access-save-note" data-shiplog-access-status hidden></span>
          </div>
          {{end}}
          <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Share Link — Copy standalone release note link (serves cleaned visuals without raw runs)" data-plugin-tip="Copy Share Link — Copy standalone release note link (serves cleaned visuals without raw runs)">Copy Share Link</button>
          <a class="btn btn-xs" href="{{.Href}}" title="ShipLog Release Note — Open customer changelog, sales &amp; support demo guide, and technical upgrade notes" data-plugin-tip="ShipLog Release Note — Open customer changelog, sales &amp; support demo guide, and technical upgrade notes">Open ShipLog →</a>
          <a class="ghost btn btn-xs" href="{{.SessionHref}}" title="Source Session — Open recorded 23step session runs and timeline" data-plugin-tip="Source Session — Open recorded 23step session runs and timeline">Session</a>
        </div>
      </div>
      {{if .Summary}}<p class="mp-lastlook-tldr">{{.Summary}}</p>{{end}}
      <p class="muted mp-lastlook-meta"><code>{{.SessionID}}</code> · {{.OwnerEmail}} · r{{.SessionRevision}} · {{.UpdatedDisplay}}</p>
    </li>
    {{end}}
  </ul>
  {{end}}
{{end}}
</main>
`+marketplaceModalScript+shiplogReaderScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var shiplogSettingsTmpl = template.Must(template.New("shiplog_settings").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>ShipLog Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/shiplog">← Back to ShipLog Release Notes</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>ShipLog Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure automatic release triggers and per-team / per-squad enablement for ShipLog. Shared ShipLog links always serve cleaned visual launch highlights without exposing private raw runs.</p>
</section>

<section class="card stack-sm">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/shiplog/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically draft ShipLog release notes on substantive completed sessions.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-draft ShipLog entries when a session executes <code>git push</code> or opens/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Never auto-trigger on completion; draft ShipLog release notes only when explicitly requested.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Draft ShipLog release notes on every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently <strong>{{.TriggerModeLabel}}</strong> (managed by organization admins).</p>
  {{end}}
</section>

<section class="card stack-sm">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>
  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for ShipLog across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/shiplog/settings">
        <input type="hidden" name="action" value="org_toggle">
        <input type="hidden" name="return_to" value="settings">
        <input type="hidden" name="enabled" value="{{if .Sub.Enabled}}0{{else}}1{{end}}">
        <button type="submit" role="switch" aria-checked="{{if .Sub.Enabled}}true{{else}}false{{end}}" class="switch-btn {{if .Sub.Enabled}}is-on{{end}}">
          <span class="switch-track"><span class="switch-thumb"></span></span>
          <span class="switch-label">{{if .Sub.Enabled}}Org Enabled{{else}}Org Disabled{{end}}</span>
        </button>
      </form>
      {{else}}
      <span class="badge">{{if .Sub.Enabled}}Enabled{{else}}Disabled{{end}}</span>
      {{end}}
    </div>
  </div>
  {{if .Teams}}
  <div class="stack-sm" style="margin-top:8px">
    <h3 style="margin:4px 0 0">Teams ({{len .Teams}})</h3>
    {{range $t := .Teams}}
    <div class="subgroup-card">
      <div class="subgroup-head">
        <div><strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} members)</span></div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/shiplog/settings">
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
    <div class="subgroup-card">
      <div class="subgroup-head">
        <div><strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span></div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/shiplog/settings">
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

var shiplogDocTmpl = template.Must(template.New("shiplog_doc").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Headline}} · ShipLog Release Note</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/shiplog">← All ShipLog Releases</a> · <a href="/app/marketplace/shiplog?tab=window">Release Window Rollup</a> · <code>{{.Doc.SessionID}}</code> · r{{.Doc.SessionRevision}}{{else}}<span>🚀 Published Release Note · Powered by 23step ShipLog</span>{{end}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        <span class="lastlook-verdict-pill {{.KindClass}}">{{if eq .Doc.Status "ready"}}{{.ChangeBadge}}{{else if eq .Doc.Status "failed"}}Synthesis failed{{else}}⟳ Drafting release notes…{{end}}</span>
        {{if .Doc.VersionTag}}<span class="chip chip-fw">{{.Doc.VersionTag}}</span>{{end}}
        <span class="chip">{{.ShippedBadge}}</span>
        {{if and .InSameOrg .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        {{if .InSameOrg}}<span class="chip chip-vis chip-vis-{{.Doc.Visibility}}">{{.Doc.Visibility}}</span>{{end}}
      </div>
      <h1 style="margin:0">{{.Headline}}</h1>
      {{if .SL.Summary}}<p class="lastlook-verdict-reason">{{.SL.Summary}}</p>{{end}}
      <p class="audit-redact-banner"{{if not .EnforcedRedaction}} hidden{{end}} data-shiplog-redact-note>🔒 <strong>Standalone Share-Safe Release Mode:</strong> Cleaned, EXIF-stripped, pixel-masked visual launch highlights are active—external readers never gain access to raw sessions, prompts, or internal logs.</p>
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-shiplog-access="{{.Doc.SessionID}}" data-shiplog-patch-url="{{.PatchHref}}">
        <label class="ctrl-pill ctrl-pill-sm" title="Share standalone release notes without exposing raw runs">
          <span class="ctrl-label">Visibility</span>
          <select class="js-shiplog-vis" aria-label="ShipLog visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm">
          <span class="ctrl-label">Discoverability</span>
          <select class="js-shiplog-disc" aria-label="ShipLog discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-shiplog-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Share Link — Copy standalone release note URL (shareable without exposing raw runs)" data-plugin-tip="Copy Share Link — Copy standalone release note URL (shareable without exposing raw runs)">Copy Share Link</button>
      <a class="ghost btn btn-sm" href="{{.CustomerMDHref}}" target="_blank" rel="noopener" title="Customer .md — Open raw customer-facing changelog Markdown" data-plugin-tip="Customer .md — Open raw customer-facing changelog Markdown">Customer .md ↗</a>
      {{if .InSameOrg}}
      <button type="button" id="copy-lastlook-md-btn" class="ghost btn btn-sm" title="Copy Full Packet — Copy customer, enablement, and technical upgrade Markdown packet" data-plugin-tip="Copy Full Packet — Copy customer, enablement, and technical upgrade Markdown packet">Copy Full Packet</button>
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Re-draft — Regenerate ShipLog release notes from the latest completed session steps" data-plugin-tip="Re-draft — Regenerate ShipLog release notes from the latest completed session steps">↻ Re-draft</button>
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Session Replay →</a>
      {{end}}
    </div>
  </div>
</section>

{{if ne .Doc.Status "ready"}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>ShipLog synthesis failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Drafting multi-audience ShipLog release notes…</h2>
    <p class="muted">Synthesizing Customer Changelog, Sales &amp; Support Enablement, Technical Upgrade Notes, and cleaned visual launch cards. This page updates automatically.</p>
  {{end}}
</section>
{{else}}
<section class="card stack">
  {{if .InSameOrg}}
  <div class="lastlook-subtoolbar">
    <div class="lastlook-diff-filters" role="group" aria-label="Release audience view">
      <button type="button" class="lastlook-pill-btn{{if eq .ActiveAudience "customer"}} is-on{{end}}" data-shiplog-audience-btn="customer">📣 Customer Changelog</button>
      <button type="button" class="lastlook-pill-btn{{if eq .ActiveAudience "enablement"}} is-on{{end}}" data-shiplog-audience-btn="enablement">🎯 Sales &amp; Support Demo</button>
      <button type="button" class="lastlook-pill-btn{{if eq .ActiveAudience "engineering"}} is-on{{end}}" data-shiplog-audience-btn="engineering">⚙️ Technical Upgrade Notes</button>
    </div>
  </div>
  {{end}}

  <div data-shiplog-audience-panel="customer"{{if ne .ActiveAudience "customer"}} hidden{{end}} class="stack">
    <div class="subgroup-head">
      <div>
        <span class="kicker">EXTERNAL-READY PRODUCT UPDATE</span>
        <h2 style="margin:4px 0 0">{{.SL.Customer.Headline}}</h2>
      </div>
      <div class="row" style="gap:6px">
        <button type="button" class="btn btn-xs" data-copy-shiplog-md="shiplog-customer-md">Copy Customer Changelog</button>
        <a class="ghost btn btn-xs" href="{{.CustomerMDHref}}" target="_blank" rel="noopener">Raw .md ↗</a>
      </div>
    </div>
    <p class="lastlook-lead">{{.SL.Customer.ValueSummary}}</p>
    {{if .SL.Customer.WhatsNew}}
    <div class="shiplog-highlights-grid">
      {{range .SL.Customer.WhatsNew}}
      <div class="shiplog-highlight-card">
        <span class="chip chip-fw">{{.Badge}}</span>
        <h3>{{.Title}}</h3>
        <p class="muted">{{.Detail}}</p>
      </div>
      {{end}}
    </div>
    {{end}}
    {{if and .SL.Customer.BeforeState .SL.Customer.AfterState}}
    <div class="shiplog-before-after">
      <div class="subgroup-card"><span class="kicker">Previously</span><p style="margin:6px 0 0">{{.SL.Customer.BeforeState}}</p></div>
      <div class="subgroup-card shiplog-after-card"><span class="kicker">Now Shipped</span><p style="margin:6px 0 0">{{.SL.Customer.AfterState}}</p></div>
    </div>
    {{end}}
    {{if .SL.Customer.AudienceCallout}}<div class="shiplog-callout-bar">{{.SL.Customer.AudienceCallout}}</div>{{end}}
  </div>

  {{if .InSameOrg}}
  <div data-shiplog-audience-panel="enablement"{{if ne .ActiveAudience "enablement"}} hidden{{end}} class="stack">
    <div class="subgroup-head">
      <div>
        <span class="kicker">SALES, SOLUTIONS &amp; SUPPORT ENABLEMENT</span>
        <h2 style="margin:4px 0 0">Demo Walkthrough &amp; Customer FAQ</h2>
      </div>
      <div class="row" style="gap:6px">
        <button type="button" class="btn btn-xs" data-copy-shiplog-md="shiplog-enablement-md">Copy Enablement Guide</button>
        <a class="ghost btn btn-xs" href="{{.EnablementMDHref}}" target="_blank" rel="noopener">Raw .md ↗</a>
      </div>
    </div>
    <p class="lastlook-lead">{{.SL.Enablement.ValuePitch}}</p>
    <div class="subgroup-card">
      <strong>Target Persona:</strong> {{.SL.Enablement.TargetPersona}}
      {{if .SL.Enablement.WhoItHelps}}
      <ul class="shiplog-bullet-list" style="margin-top:8px">{{range .SL.Enablement.WhoItHelps}}<li>{{.}}</li>{{end}}</ul>
      {{end}}
    </div>
    {{if .SL.Enablement.DemoSteps}}
    <h3 style="margin:4px 0 0">Interactive Demo Talk Track</h3>
    <div class="shiplog-demo-grid">
      {{range .SL.Enablement.DemoSteps}}
      <div class="shiplog-demo-card">
        <div class="subgroup-head"><span class="badge">Step {{.StepNumber}}</span>{{if .Surface}}<code>{{.Surface}}</code>{{end}}</div>
        <strong>{{.Action}}</strong>
        <p class="muted" style="margin:6px 0">{{.TalkTrack}}</p>
        <span class="shiplog-demo-outcome">✓ {{.Outcome}}</span>
      </div>
      {{end}}
    </div>
    {{end}}
    {{if .SL.Enablement.SupportFAQs}}
    <h3 style="margin:4px 0 0">Customer &amp; Support FAQ</h3>
    <div class="stack-sm">
      {{range .SL.Enablement.SupportFAQs}}
      <div class="subgroup-card"><strong>Q: {{.Question}}</strong><p class="muted" style="margin:4px 0 0">{{.Answer}}</p></div>
      {{end}}
    </div>
    {{end}}
  </div>

  <div data-shiplog-audience-panel="engineering"{{if ne .ActiveAudience "engineering"}} hidden{{end}} class="stack">
    <div class="subgroup-head">
      <div>
        <span class="kicker">ENGINEERING &amp; PLATFORM UPGRADE NOTES</span>
        <h2 style="margin:4px 0 0">{{.SL.Engineering.BreakingStatus}}</h2>
      </div>
      <div class="row" style="gap:6px">
        <button type="button" class="btn btn-xs" data-copy-shiplog-md="shiplog-engineering-md">Copy Upgrade Notes</button>
        <a class="ghost btn btn-xs" href="{{.EngineeringMDHref}}" target="_blank" rel="noopener">Raw .md ↗</a>
      </div>
    </div>
    {{if .SL.Engineering.BreakingChanges}}
    <div class="shiplog-alert-box"><strong>Breaking Changes &amp; Required Actions</strong><ul>{{range .SL.Engineering.BreakingChanges}}<li>{{.}}</li>{{end}}</ul></div>
    {{end}}
    {{if .SL.Engineering.Migrations}}
    <div class="subgroup-card"><strong>Database &amp; Schema Migrations</strong><ul class="shiplog-bullet-list" style="margin-top:6px">{{range .SL.Engineering.Migrations}}<li><code>{{.}}</code></li>{{end}}</ul></div>
    {{end}}
    {{if .SL.Engineering.ConfigAndFlags}}
    <div class="lastlook-table-wrap">
      <table class="lastlook-table">
        <thead><tr><th>Type</th><th>Identifier</th><th>Notes</th></tr></thead>
        <tbody>{{range .SL.Engineering.ConfigAndFlags}}<tr><td><span class="chip">{{.Kind}}</span></td><td><code>{{.Name}}</code></td><td>{{.Summary}}</td></tr>{{end}}</tbody>
      </table>
    </div>
    {{end}}
    {{if .SL.Engineering.ContractChanges}}
    <div class="lastlook-table-wrap">
      <table class="lastlook-table">
        <thead><tr><th>Kind</th><th>Endpoint / Contract</th><th>Summary</th></tr></thead>
        <tbody>{{range .SL.Engineering.ContractChanges}}<tr><td><span class="chip">{{.Kind}}</span></td><td><code>{{.Target}}</code></td><td>{{.Summary}}</td></tr>{{end}}</tbody>
      </table>
    </div>
    {{end}}
    {{if .SL.Engineering.RolloutChecklist}}
    <div class="subgroup-card"><strong>Rollout &amp; Verification Checklist</strong><ul class="shiplog-bullet-list" style="margin-top:6px">{{range .SL.Engineering.RolloutChecklist}}<li>{{.}}</li>{{end}}</ul></div>
    {{end}}
    {{if and .InSameOrg .SL.Engineering.ComponentTouches}}
    <div class="lastlook-table-wrap">
      <table class="lastlook-table">
        <thead><tr><th>Surface Area</th><th>Component</th><th>Change</th></tr></thead>
        <tbody>{{range .SL.Engineering.ComponentTouches}}<tr><td><span class="chip">{{.Area}}</span></td><td><code>{{.File}}</code></td><td>{{.Summary}}</td></tr>{{end}}</tbody>
      </table>
    </div>
    {{end}}
  </div>
  {{end}}
</section>

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <h2 style="margin:0">Cleaned Visual Launch Highlights</h2>
      <span class="muted" style="font-size:0.82rem">{{if .EnforcedRedaction}}🔒 Serving standalone baked share-safe JPEGs (EXIF stripped + account identity chrome masked).{{else}}Previewing share-safe cleaned launch cards (toggle Raw Workspace View while Visibility is Private).{{end}}</span>
    </div>
    {{if and .InSameOrg (not .EnforcedRedaction) .SL.VisualHighlights}}
    <div class="lastlook-diff-filters" role="group" aria-label="Visual launch mode">
      <button type="button" class="lastlook-pill-btn is-on" data-shiplog-visual-mode="cleaned">🔒 Cleaned Share-Safe</button>
      <button type="button" class="lastlook-pill-btn" data-shiplog-visual-mode="raw">Raw Workspace View</button>
    </div>
    {{end}}
  </div>
  {{if .SL.VisualHighlights}}
  <div class="lastlook-proof-grid">
    {{range .SL.VisualHighlights}}
    <figure class="lastlook-proof-card">
      <a href="{{.RedactedFull}}" data-shiplog-frame-link data-redacted-href="{{.RedactedFull}}" data-raw-href="{{.FullPath}}" target="_blank" rel="noopener">
        <img src="{{.RedactedThumb}}" data-shiplog-frame-img data-redacted-src="{{.RedactedThumb}}" data-raw-src="{{.ThumbPath}}" alt="{{.Label}}" loading="lazy" width="640">
      </a>
      <figcaption>
        <strong>{{.Label}}</strong>
        <span>{{.CleanCaption}}</span>
      </figcaption>
    </figure>
    {{end}}
  </div>
  {{else}}
  <p class="muted" style="margin:0">No visual captures were recorded in this session; release notes were synthesized from verified code and command telemetry.</p>
  {{end}}
</section>

{{if .DiagramSVG}}
<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <h2 style="margin:0">{{.SL.Diagram.Title}}</h2>
      <p class="muted" style="margin:2px 0 0;font-size:0.82rem">{{.SL.Diagram.Caption}}</p>
    </div>
  </div>
  <div class="lastlook-diagram-wrap"><div class="lastlook-diagram-inner">{{.DiagramSVG}}</div></div>
  <p id="shiplog-node-inspector" class="audit-node-note" hidden></p>
</section>
{{end}}

`+pluginCollabSectionPartial+`

<textarea id="shiplog-customer-md" hidden readonly>{{.Doc.CustomerMarkdown}}</textarea>
{{if .InSameOrg}}
<textarea id="lastlook-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
<textarea id="shiplog-enablement-md" hidden readonly>{{.Doc.EnablementMarkdown}}</textarea>
<textarea id="shiplog-engineering-md" hidden readonly>{{.Doc.EngineeringMarkdown}}</textarea>
{{end}}
{{end}}
</main>
`+marketplaceModalScript+shiplogReaderScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
